/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package api

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgedge/ai-workbench/pkg/sqlmarker"
	"github.com/pgedge/ai-workbench/server/internal/database"
)

// cancelingTracer records every statement a pool sends and cancels the
// caller's context when a chosen statement starts or completes. It
// reproduces a request canceled part way through setting up the query
// tool's transactions (issue #960), so that the tests can check that
// the transaction is still ended with a tagged statement.
type cancelingTracer struct {
	mu sync.Mutex

	cancelAtStart string
	cancelAfter   string
	cancel        context.CancelFunc

	sent    []string
	lastSQL string
}

// plainSQL drops the Workbench marker, so that matches see plain SQL.
func plainSQL(sql string) string {
	return strings.ToLower(strings.TrimSpace(
		strings.Replace(sql, " "+sqlmarker.Comment, "", 1)))
}

func (tr *cancelingTracer) TraceQueryStart(
	ctx context.Context,
	_ *pgx.Conn,
	data pgx.TraceQueryStartData,
) context.Context {
	tr.mu.Lock()
	tr.sent = append(tr.sent, data.SQL)
	tr.lastSQL = data.SQL
	match := tr.cancelAtStart != "" &&
		strings.Contains(plainSQL(data.SQL), tr.cancelAtStart)
	cancel := tr.cancel
	tr.mu.Unlock()

	if match && cancel != nil {
		cancel()
	}
	return ctx
}

func (tr *cancelingTracer) TraceQueryEnd(
	_ context.Context,
	_ *pgx.Conn,
	_ pgx.TraceQueryEndData,
) {
	tr.mu.Lock()
	match := tr.cancelAfter != "" &&
		strings.Contains(plainSQL(tr.lastSQL), tr.cancelAfter)
	cancel := tr.cancel
	tr.mu.Unlock()

	if match && cancel != nil {
		cancel()
	}
}

// statements returns a copy of every statement sent so far.
func (tr *cancelingTracer) statements() []string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return append([]string(nil), tr.sent...)
}

// newCancelingPool returns a single-connection pool on the test
// database with tr installed, and a context that tr cancels.
func newCancelingPool(
	t *testing.T,
	tr *cancelingTracer,
) (*pgxpool.Pool, context.Context) {
	t.Helper()

	if os.Getenv("SKIP_DB_TESTS") != "" {
		t.Skip("Skipping database test (SKIP_DB_TESTS is set)")
	}
	connStr := os.Getenv("TEST_AI_WORKBENCH_SERVER")
	if connStr == "" {
		t.Skip("TEST_AI_WORKBENCH_SERVER not set, skipping database test")
	}

	cfg, err := pgxpool.ParseConfig(connStr)
	if err != nil {
		t.Fatalf("parse test connection string: %v", err)
	}
	cfg.MaxConns = 1
	cfg.ConnConfig.Tracer = tr

	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("create test pool: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(context.Background()); err != nil {
		t.Skipf("Test database ping failed: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	tr.mu.Lock()
	tr.cancel = cancel
	tr.mu.Unlock()
	return pool, ctx
}

// lastStatement returns the last statement sent, or "" if none was.
func lastStatement(sent []string) string {
	if len(sent) == 0 {
		return ""
	}
	return sent[len(sent)-1]
}

// requireIdleConnection checks that the pool's connection survived and
// is outside any transaction.
func requireIdleConnection(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	conn, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire after the transaction: %v", err)
	}
	defer conn.Release()
	if status := conn.Conn().PgConn().TxStatus(); status != txStatusIdle {
		t.Errorf("transaction status = %q, want idle", status)
	}
}

func TestRunReadOnlyStatements_SetupFailures(t *testing.T) {
	tests := []struct {
		name          string
		cancelAtStart string
		cancelAfter   string
		wantErr       string
		wantLast      string
	}{
		{
			name:          "begin fails",
			cancelAtStart: "begin",
			wantErr:       "begin transaction",
			wantLast:      database.TaggedBegin,
		},
		{
			name:        "set transaction read only fails",
			cancelAfter: "begin",
			wantErr:     "set transaction read-only",
			wantLast:    database.TaggedCommit,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := &cancelingTracer{
				cancelAtStart: tt.cancelAtStart,
				cancelAfter:   tt.cancelAfter,
			}
			pool, ctx := newCancelingPool(t, tr)

			results, err := runReadOnlyStatements(ctx, pool,
				[]string{"SELECT 1"}, defaultRowLimit, 1, queryTimeout)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want one containing %q", err, tt.wantErr)
			}
			if results != nil {
				t.Errorf("results = %v, want none", results)
			}

			sent := tr.statements()
			if got := lastStatement(sent); got != tt.wantLast {
				t.Errorf("last statement = %q, want %q (sent %q)",
					got, tt.wantLast, sent)
			}
			for _, sql := range sent {
				if plainSQL(sql) == "select 1" {
					t.Errorf("the user's statement ran after a failed setup")
				}
			}
			requireIdleConnection(t, pool)
		})
	}
}

func TestRunReadOnlyStatements_CommitFails(t *testing.T) {
	tr := &cancelingTracer{cancelAfter: "select 1"}
	pool, ctx := newCancelingPool(t, tr)

	results, err := runReadOnlyStatements(ctx, pool,
		[]string{"SELECT 1"}, defaultRowLimit, 1, queryTimeout)
	if err == nil || !strings.Contains(err.Error(), "commit read-only transaction") {
		t.Fatalf("error = %v, want a commit failure", err)
	}
	if results != nil {
		t.Errorf("results = %v, want none", results)
	}
	if got := lastStatement(tr.statements()); got != database.TaggedCommit {
		t.Errorf("last statement = %q, want %q", got, database.TaggedCommit)
	}
}

func TestRunReadOnlyStatements_FailedStatementEndsWithTaggedCommit(t *testing.T) {
	tr := &cancelingTracer{}
	pool, ctx := newCancelingPool(t, tr)

	results, err := runReadOnlyStatements(ctx, pool,
		[]string{"SELECT 1/0", "SELECT 2"}, defaultRowLimit, 1, queryTimeout)
	if err != nil {
		t.Fatalf("runReadOnlyStatements: %v", err)
	}
	if len(results) != 1 || results[0].Error == "" {
		t.Fatalf("results = %+v, want one failed statement", results)
	}

	sent := tr.statements()
	if got := lastStatement(sent); got != database.TaggedCommit {
		t.Errorf("last statement = %q, want %q", got, database.TaggedCommit)
	}
	for _, sql := range sent {
		if plain := plainSQL(sql); plain == "rollback" || plain == "select 2" {
			t.Errorf("unexpected statement %q (sent %q)", sql, sent)
		}
	}
	requireIdleConnection(t, pool)
}

func TestRunReadOnlyStatements_LostConnectionAfterFailedStatement(t *testing.T) {
	tr := &cancelingTracer{}
	pool, ctx := newCancelingPool(t, tr)

	// Ending its own backend breaks the connection, so the tagged
	// COMMIT that follows fails with something other than
	// pgx.ErrTxCommitRollback. The statement's own error is still the
	// one reported.
	results, err := runReadOnlyStatements(ctx, pool,
		[]string{"SELECT pg_terminate_backend(pg_backend_pid())"},
		defaultRowLimit, 1, queryTimeout)
	if err != nil {
		t.Fatalf("runReadOnlyStatements: %v", err)
	}
	if len(results) != 1 || results[0].Error == "" {
		t.Fatalf("results = %+v, want one failed statement", results)
	}
}

// TestRunReadOnlyStatements_TimeoutIsDescribed checks that a statement
// cut off by the request deadline reports the limit that applied rather
// than the driver's cancellation error (issue #955).
func TestRunReadOnlyStatements_TimeoutIsDescribed(t *testing.T) {
	tr := &cancelingTracer{}
	pool, ctx := newCancelingPool(t, tr)
	ctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()

	results, err := runReadOnlyStatements(ctx, pool,
		[]string{"SELECT pg_sleep(30)"}, defaultRowLimit, 1, queryTimeout)
	if err != nil {
		t.Fatalf("runReadOnlyStatements: %v", err)
	}
	if len(results) != 1 ||
		!strings.Contains(results[0].Error, "query timed out after 30 seconds.") {
		t.Fatalf("results = %+v, want a described timeout", results)
	}
}

func TestValidateStatements_SetupFailures(t *testing.T) {
	tests := []struct {
		name          string
		cancelAtStart string
		cancelAfter   string
		wantErr       string
		wantLast      string
	}{
		{
			name:          "begin fails",
			cancelAtStart: "begin",
			wantErr:       "begin transaction",
			wantLast:      database.TaggedBegin,
		},
		{
			name:        "set transaction read only fails",
			cancelAfter: "begin",
			wantErr:     "set transaction read-only",
			wantLast:    database.TaggedRollback,
		},
		{
			name:        "set statement timeout fails",
			cancelAfter: "set transaction read only",
			wantErr:     "set statement timeout",
			wantLast:    database.TaggedRollback,
		},
		{
			name:        "server version read fails",
			cancelAfter: "statement_timeout",
			wantErr:     "read server version",
			wantLast:    database.TaggedRollback,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := &cancelingTracer{
				cancelAtStart: tt.cancelAtStart,
				cancelAfter:   tt.cancelAfter,
			}
			pool, ctx := newCancelingPool(t, tr)

			results, err := validateStatements(ctx, pool, []string{"SELECT 1"})
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want one containing %q", err, tt.wantErr)
			}
			if results != nil {
				t.Errorf("results = %v, want none", results)
			}
			sent := tr.statements()
			if got := lastStatement(sent); got != tt.wantLast {
				t.Errorf("last statement = %q, want %q (sent %q)",
					got, tt.wantLast, sent)
			}
			requireIdleConnection(t, pool)
		})
	}
}
