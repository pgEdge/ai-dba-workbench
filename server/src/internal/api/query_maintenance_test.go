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
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestIsMaintenanceStatement(t *testing.T) {
	t.Parallel()
	tests := []struct {
		stmt string
		want bool
	}{
		{"CREATE INDEX CONCURRENTLY i ON t (c)", true},
		{"create unique index i on t (c)", true},
		{"/* build */ CREATE INDEX ON t (c)", true},
		{"REINDEX TABLE CONCURRENTLY t", true},
		{"VACUUM (ANALYZE) t", true},
		{"ANALYZE t", true},
		{"ANALYSE t", true}, //nolint:misspell // PostgreSQL spelling
		{"CLUSTER t USING i", true},
		{"REFRESH MATERIALIZED VIEW CONCURRENTLY mv", true},
		{"REFRESH COLLATION VERSION", false},
		{"CREATE TABLE t (id int)", false},
		{"CREATE UNIQUE", false},
		{"CREATE", false},
		{"SELECT 1", false},
		{"-- only a comment", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := isMaintenanceStatement(tt.stmt); got != tt.want {
			t.Errorf("isMaintenanceStatement(%q) = %v, want %v",
				tt.stmt, got, tt.want)
		}
	}
}

func TestIsConcurrentIndexBuild(t *testing.T) {
	t.Parallel()
	tests := []struct {
		stmt string
		want bool
	}{
		{"CREATE INDEX CONCURRENTLY i ON t (c)", true},
		{"create unique index concurrently i on t (c)", true},
		{"REINDEX INDEX CONCURRENTLY i", true},
		{"REINDEX (CONCURRENTLY) TABLE t", true},
		{"CREATE INDEX i ON t (c)", false},
		{"CREATE UNIQUE INDEX", false},
		{"REINDEX TABLE t", false},
		{"VACUUM t", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := isConcurrentIndexBuild(tt.stmt); got != tt.want {
			t.Errorf("isConcurrentIndexBuild(%q) = %v, want %v",
				tt.stmt, got, tt.want)
		}
	}
}

func TestRequestQueryTimeout(t *testing.T) {
	t.Parallel()
	if got := requestQueryTimeout([]string{"SELECT 1", "SHOW work_mem"}); got != queryTimeout {
		t.Errorf("ordinary statements: got %v, want %v", got, queryTimeout)
	}
	if got := requestQueryTimeout([]string{"SELECT 1", "VACUUM t"}); got != maintenanceQueryTimeout {
		t.Errorf("with VACUUM: got %v, want %v", got, maintenanceQueryTimeout)
	}
	// The longest request, with the cancellation grace and the
	// post-failure catalog read, must fit the HTTP server's 300 second
	// WriteTimeout.
	if total := maintenanceQueryTimeout + queryCancelGrace +
		invalidIndexCheckTimeout; total >= 300*time.Second {
		t.Errorf("maintenance request may take %v, beyond the WriteTimeout", total)
	}
}

func TestDescribeTimeout(t *testing.T) {
	t.Parallel()
	expired, cancel := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancel()

	failed := statementResult{Query: "q", Error: "Execution error: " +
		"canceling statement due to user request"}

	got := describeTimeout(expired, failed, queryTimeout)
	if got.Error != "Execution error: query timed out after 30 seconds." {
		t.Errorf("ordinary timeout = %q", got.Error)
	}

	got = describeTimeout(expired, failed, maintenanceQueryTimeout)
	if !strings.HasPrefix(got.Error,
		"Execution error: query timed out after 4 minutes, the limit") ||
		!strings.Contains(got.Error, "psql") {
		t.Errorf("maintenance timeout = %q", got.Error)
	}

	if got := describeTimeout(context.Background(), failed, queryTimeout); got.Error != failed.Error {
		t.Errorf("live context rewrote the error to %q", got.Error)
	}
	ok := statementResult{Query: "q"}
	if got := describeTimeout(expired, ok, queryTimeout); got.Error != "" {
		t.Errorf("successful result gained error %q", got.Error)
	}
}

func TestDescribeBudget(t *testing.T) {
	t.Parallel()
	if got := describeBudget(4 * time.Minute); got != "4 minutes" {
		t.Errorf("4m = %q", got)
	}
	if got := describeBudget(90 * time.Second); got != "90 seconds" {
		t.Errorf("90s = %q", got)
	}
}

// fakeLister returns the given snapshots one call at a time.
func fakeLister(snapshots ...map[string]string) (invalidIndexLister, *int) {
	calls := 0
	return func(context.Context) (map[string]string, error) {
		snap := snapshots[calls]
		calls++
		if snap == nil {
			return nil, errors.New("catalog unavailable")
		}
		return snap, nil
	}, &calls
}

func TestReportInvalidIndexes(t *testing.T) {
	t.Parallel()
	const cic = "CREATE INDEX CONCURRENTLY i ON t (c)"
	failed := func() statementResult {
		return statementResult{Query: cic, Error: "Execution error: boom"}
	}

	t.Run("not a concurrent build", func(t *testing.T) {
		t.Parallel()
		list, calls := fakeLister()
		got := reportInvalidIndexes(context.Background(), "VACUUM t", list,
			failed, 1)
		if *calls != 0 || got.Error != "Execution error: boom" {
			t.Errorf("calls=%d error=%q", *calls, got.Error)
		}
	})

	t.Run("success reads the catalog once", func(t *testing.T) {
		t.Parallel()
		list, calls := fakeLister(map[string]string{})
		got := reportInvalidIndexes(context.Background(), cic, list,
			func() statementResult { return statementResult{Query: cic} }, 1)
		if *calls != 1 || got.Error != "" {
			t.Errorf("calls=%d error=%q", *calls, got.Error)
		}
	})

	t.Run("names only the new invalid indexes", func(t *testing.T) {
		t.Parallel()
		list, _ := fakeLister(
			map[string]string{"1": "old_idx"},
			map[string]string{"1": "old_idx", "3": "b_idx", "2": `"A idx"`})
		got := reportInvalidIndexes(context.Background(), cic, list, failed, 1)
		want := `left the INVALID indexes "A idx", b_idx behind`
		if !strings.Contains(got.Error, want) ||
			!strings.Contains(got.Error,
				`DROP INDEX CONCURRENTLY "A idx"; DROP INDEX CONCURRENTLY b_idx;`) ||
			strings.Contains(got.Error, "old_idx") {
			t.Errorf("error = %q", got.Error)
		}
	})

	t.Run("single invalid index", func(t *testing.T) {
		t.Parallel()
		list, _ := fakeLister(map[string]string{},
			map[string]string{"7": "public.i"})
		got := reportInvalidIndexes(context.Background(), cic, list, failed, 1)
		if !strings.Contains(got.Error, "left the INVALID index public.i behind") {
			t.Errorf("error = %q", got.Error)
		}
	})

	t.Run("no new invalid index", func(t *testing.T) {
		t.Parallel()
		list, _ := fakeLister(map[string]string{}, map[string]string{})
		got := reportInvalidIndexes(context.Background(), cic, list, failed, 1)
		if got.Error != "Execution error: boom" {
			t.Errorf("error = %q", got.Error)
		}
	})

	t.Run("catalog read before fails", func(t *testing.T) {
		t.Parallel()
		list, calls := fakeLister(nil)
		got := reportInvalidIndexes(context.Background(), cic, list, failed, 1)
		if *calls != 1 || !strings.HasSuffix(got.Error, possibleInvalidIndexNote) {
			t.Errorf("calls=%d error=%q", *calls, got.Error)
		}
	})

	t.Run("catalog read after fails", func(t *testing.T) {
		t.Parallel()
		list, _ := fakeLister(map[string]string{}, nil)
		got := reportInvalidIndexes(context.Background(), cic, list, failed, 1)
		if !strings.HasSuffix(got.Error, possibleInvalidIndexNote) {
			t.Errorf("error = %q", got.Error)
		}
	})
}

// TestExecuteQuery_FailedConcurrentIndexBuildReportsInvalidIndex drives
// a CREATE UNIQUE INDEX CONCURRENTLY over duplicate values through
// executeQuery: the build fails after committing the index, and the
// error must name the INVALID index it left and how to drop it.
func TestExecuteQuery_FailedConcurrentIndexBuildReportsInvalidIndex(t *testing.T) {
	h, pool, target, cleanup := newQueryExecTestHandler(t)
	defer cleanup()

	connID := seedQueryExecConnection(t, pool, target, target.host, target.port)
	const index = "issue955_dup_idx"
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `DROP TABLE IF EXISTS issue955_dup;
		CREATE TABLE issue955_dup (c int);
		INSERT INTO issue955_dup VALUES (1), (1)`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	defer func() { _, _ = pool.Exec(ctx, "DROP TABLE IF EXISTS issue955_dup") }()

	rec := postQuery(t, h, connID, `{"query":"CREATE UNIQUE INDEX `+
		`CONCURRENTLY issue955_dup_idx ON issue955_dup (c)","confirmed":true}`)
	resp := decodeMultiQuery(t, rec)
	if len(resp.Results) != 1 {
		t.Fatalf("results = %d, want 1 (body %q)", len(resp.Results),
			rec.Body.String())
	}
	got := resp.Results[0].Error
	if !strings.Contains(got, "left the INVALID index "+index+" behind") ||
		!strings.Contains(got, "DROP INDEX CONCURRENTLY "+index+";") {
		t.Errorf("error = %q", got)
	}
}

// TestExecuteQuery_MaintenanceTimeoutCancelsAndReports covers a
// concurrent index build stopped by its deadline: the statement is
// canceled with a cancel request, so the connection survives to name
// the INVALID index the build left. The build is held at its wait for
// older transactions by an open transaction that has written to the
// table, so it cannot finish before the short deadline.
func TestExecuteQuery_MaintenanceTimeoutCancelsAndReports(t *testing.T) {
	if os.Getenv("SKIP_DB_TESTS") != "" {
		t.Skip("Skipping database test (SKIP_DB_TESTS is set)")
	}
	connStr := os.Getenv("TEST_AI_WORKBENCH_SERVER")
	if connStr == "" {
		t.Skip("TEST_AI_WORKBENCH_SERVER not set, skipping database test")
	}
	ctx := context.Background()
	setup, err := pgxpool.New(ctx, connStr)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer setup.Close()

	const index = "issue955_wait_idx"
	if _, err := setup.Exec(ctx, `DROP TABLE IF EXISTS issue955_wait;
		CREATE TABLE issue955_wait (c int)`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	defer func() { _, _ = setup.Exec(ctx, "DROP TABLE IF EXISTS issue955_wait") }()

	holder, err := setup.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, "INSERT INTO issue955_wait VALUES (1)"); err != nil {
		t.Fatalf("insert: %v", err)
	}

	pool, err := openQueryPool(ctx, connStr, "issue-955-test", nil)
	if err != nil {
		t.Fatalf("openQueryPool: %v", err)
	}
	defer pool.Close()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer conn.Release()
	pgConn := conn.Conn().PgConn()

	const stmt = "CREATE INDEX CONCURRENTLY issue955_wait_idx ON issue955_wait (c)"
	runCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	got := reportInvalidIndexes(runCtx, stmt, listInvalidIndexes(pgConn),
		func() statementResult {
			return describeTimeout(runCtx,
				runWriteBatchStatement(runCtx, conn, stmt, 10, 1),
				maintenanceQueryTimeout)
		}, 1)

	if !strings.Contains(got.Error, "query timed out after 4 minutes") ||
		!strings.Contains(got.Error, "DROP INDEX CONCURRENTLY "+index+";") {
		t.Errorf("error = %q", got.Error)
	}
	if pgConn.IsClosed() {
		t.Error("the connection was closed rather than the statement canceled")
	}
}
