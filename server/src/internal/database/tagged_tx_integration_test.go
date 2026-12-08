/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

package database

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgedge/ai-workbench/pkg/rollback"
	"github.com/pgedge/ai-workbench/pkg/sqlmarker"
)

// sqlRecorder is a pgx.QueryTracer that records every statement sent.
type sqlRecorder struct {
	mu  sync.Mutex
	sql []string
}

func (r *sqlRecorder) TraceQueryStart(ctx context.Context, _ *pgx.Conn,
	data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sql = append(r.sql, data.SQL)
	return ctx
}

func (r *sqlRecorder) TraceQueryEnd(context.Context, *pgx.Conn,
	pgx.TraceQueryEndData) {
}

func (r *sqlRecorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.sql
	r.sql = nil
	return out
}

// newTaggedTxPool returns a single-connection pool on the test database
// with rec installed, so that a temporary table created in one call is
// visible, or not, to the next.
func newTaggedTxPool(t *testing.T, rec *sqlRecorder) *pgxpool.Pool {
	t.Helper()
	if os.Getenv("SKIP_DB_TESTS") != "" {
		t.Skip("Skipping database test (SKIP_DB_TESTS is set)")
	}
	connStr := os.Getenv("TEST_AI_WORKBENCH_SERVER")
	if connStr == "" {
		t.Skip("TEST_AI_WORKBENCH_SERVER not set, skipping tagged transaction test")
	}
	cfg, err := pgxpool.ParseConfig(connStr)
	if err != nil {
		t.Fatalf("parse test connection string: %v", err)
	}
	cfg.MaxConns = 1
	cfg.ConnConfig.Tracer = rec
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("connect to test database: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// tempTableExists reports whether the session's temporary table t960
// exists, which shows whether the transaction that created it ended in
// a commit or a rollback.
func tempTableExists(t *testing.T, pool *pgxpool.Pool) bool {
	t.Helper()
	var exists bool
	if err := pool.QueryRow(context.Background(),
		"SELECT to_regclass('pg_temp.t960') IS NOT NULL").Scan(&exists); err != nil {
		t.Fatalf("check temporary table: %v", err)
	}
	return exists
}

// TestTaggedTransactionControl covers the tagged transaction helpers
// (issue #960): each sends its control statements with the Workbench
// marker, and a rollback-only transaction is rolled back however it is
// ended.
func TestTaggedTransactionControl(t *testing.T) {
	t.Parallel()

	for _, sql := range []string{TaggedBegin, TaggedCommit, TaggedRollback} {
		if !strings.Contains(sql, sqlmarker.Comment) {
			t.Errorf("%q lacks %q", sql, sqlmarker.Comment)
		}
	}

	tests := []struct {
		name       string
		begin      func(context.Context, TxBeginner) (pgx.Tx, error)
		end        func(context.Context, pgx.Tx) error
		wantEndErr bool
		wantSQL    []string
		wantKept   bool
	}{
		{
			name:     "rollback-only transaction ends in a tagged rollback",
			begin:    BeginRollbackOnlyTx,
			end:      EndRollbackOnlyTx,
			wantSQL:  []string{TaggedBegin, TaggedRollback},
			wantKept: false,
		},
		{
			name:  "commit on a rollback-only transaction still rolls back",
			begin: BeginRollbackOnlyTx,
			end: func(ctx context.Context, tx pgx.Tx) error {
				return tx.Commit(ctx)
			},
			wantEndErr: true,
			wantSQL:    []string{TaggedBegin, TaggedRollback},
			wantKept:   false,
		},
		{
			name:  "tagged transaction commits with a tagged commit",
			begin: BeginTaggedTx,
			end: func(ctx context.Context, tx pgx.Tx) error {
				return tx.Commit(ctx)
			},
			wantSQL:  []string{TaggedBegin, TaggedCommit},
			wantKept: true,
		},
		{
			name:       "ending a committing transaction as rollback-only is an error",
			begin:      BeginTaggedTx,
			end:        EndRollbackOnlyTx,
			wantEndErr: true,
			wantSQL:    []string{TaggedBegin, TaggedCommit},
			wantKept:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := &sqlRecorder{}
			pool := newTaggedTxPool(t, rec)
			ctx := context.Background()

			tx, err := tt.begin(ctx, pool)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			// Release the connection if the test stops early, before
			// pool.Close waits for it; after tt.end this is a no-op.
			t.Cleanup(func() {
				_ = rollback.Tx(ctx, tx) //nolint:errcheck // see pkg/rollback
			})
			const create = "CREATE TEMP TABLE t960 (id int)"
			if _, err := tx.Exec(ctx, create); err != nil {
				t.Fatalf("create temporary table: %v", err)
			}
			if err := tt.end(ctx, tx); (err != nil) != tt.wantEndErr {
				t.Fatalf("end error = %v, want error %v", err, tt.wantEndErr)
			}

			want := []string{tt.wantSQL[0], create, tt.wantSQL[1]}
			if got := rec.take(); strings.Join(got, ";") != strings.Join(want, ";") {
				t.Errorf("statements = %q, want %q", got, want)
			}
			if kept := tempTableExists(t, pool); kept != tt.wantKept {
				t.Errorf("temporary table kept = %v, want %v", kept, tt.wantKept)
			}
		})
	}
}

// TestEndRollbackOnlyTxTwice covers ending a transaction that has
// already ended, which a deferred cleanup after an explicit end does.
func TestEndRollbackOnlyTxTwice(t *testing.T) {
	t.Parallel()
	pool := newTaggedTxPool(t, &sqlRecorder{})
	ctx := context.Background()

	tx, err := BeginRollbackOnlyTx(ctx, pool)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := EndRollbackOnlyTx(ctx, tx); err != nil {
		t.Fatalf("first end: %v", err)
	}
	if err := EndRollbackOnlyTx(ctx, tx); !errors.Is(err, pgx.ErrTxClosed) {
		t.Errorf("second end = %v, want pgx.ErrTxClosed", err)
	}
}
