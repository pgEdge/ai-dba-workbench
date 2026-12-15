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
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgedge/ai-workbench/pkg/sqlmarker"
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
		{"CREATE /* build */ INDEX ON t (c)", true},
		{"CREATE -- build\n UNIQUE INDEX ON t (c)", true},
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
		{"CREATE INDEX /* build */ CONCURRENTLY i ON t (c)", true},
		{"CREATE UNIQUE /* x */ INDEX -- y\n CONCURRENTLY i ON t (c)", true},
		{`REINDEX TABLE "CONCURRENTLY"`, false},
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

// TestInvalidIndexesQueryIsTagged checks that both catalog reads carry
// the marker that lets the Top Queries panel hide them (issue #960).
func TestInvalidIndexesQueryIsTagged(t *testing.T) {
	t.Parallel()
	for _, settledOnly := range []bool{false, true} {
		got := invalidIndexesQuery(settledOnly)
		if !strings.HasPrefix(got, "SELECT "+sqlmarker.Comment+" ") {
			t.Errorf("invalidIndexesQuery(%v) = %q, want it tagged after SELECT",
				settledOnly, got)
		}
	}
	if invalidIndexesQuery(false) == invalidIndexesQuery(true) {
		t.Error("invalidIndexesQuery returned the same SQL for both reads")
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

// fakeLister returns the given snapshots, of index names by OID, one
// call at a time; see fakeIndexLister.
func fakeLister(snapshots ...map[string]string) (invalidIndexLister, *int) {
	indexes := make([]map[string]invalidIndex, len(snapshots))
	for i, snap := range snapshots {
		if snap == nil {
			continue
		}
		indexes[i] = make(map[string]invalidIndex, len(snap))
		for oid, name := range snap {
			indexes[i][oid] = invalidIndex{name: name}
		}
	}
	return fakeIndexLister(indexes...)
}

// fakeIndexLister returns the given snapshots one call at a time, failing
// the call for a nil one. The read before the statement must take every
// INVALID index and the read after only the settled ones, so a call with
// the wrong settledOnly fails.
func fakeIndexLister(snapshots ...map[string]invalidIndex) (invalidIndexLister, *int) {
	calls := 0
	return func(_ context.Context, settledOnly bool) (map[string]invalidIndex, error) {
		if settledOnly != (calls > 0) {
			return nil, errors.New("unexpected settledOnly")
		}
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
		want := `The indexes "A idx", b_idx were left INVALID while this statement ran`
		if !strings.Contains(got.Error, want) ||
			!strings.Contains(got.Error,
				`DROP INDEX CONCURRENTLY "A idx"; DROP INDEX CONCURRENTLY b_idx;`) ||
			strings.Contains(got.Error, "old_idx") {
			t.Errorf("error = %q", got.Error)
		}
	})

	t.Run("another session's build failing meanwhile is not named", func(t *testing.T) {
		t.Parallel()
		list, _ := fakeLister(
			map[string]string{"5": "public.busy_idx"},
			map[string]string{"5": "public.busy_idx", "6": "public.i"})
		got := reportInvalidIndexes(context.Background(), cic, list, failed, 1)
		if !strings.Contains(got.Error, "The index public.i was left INVALID while this statement ran") ||
			strings.Contains(got.Error, "busy_idx") {
			t.Errorf("error = %q", got.Error)
		}
	})

	t.Run("single invalid index", func(t *testing.T) {
		t.Parallel()
		list, _ := fakeLister(map[string]string{},
			map[string]string{"7": "public.i"})
		got := reportInvalidIndexes(context.Background(), cic, list, failed, 1)
		if !strings.Contains(got.Error, "The index public.i was left INVALID while this statement ran") ||
			!strings.Contains(got.Error, "Another session could have created one concurrently") ||
			!strings.Contains(got.Error, "confirm that each belongs to this operation") {
			t.Errorf("error = %q", got.Error)
		}
	})

	t.Run("index another build could have left is not named", func(t *testing.T) {
		t.Parallel()
		list, _ := fakeIndexLister(map[string]invalidIndex{},
			map[string]invalidIndex{
				"8": {name: "public.t_ccnew", unattributable: true},
			})
		got := reportInvalidIndexes(context.Background(), cic, list, failed, 1)
		if got.Error != "Execution error: boom "+unattributedInvalidIndexNote {
			t.Errorf("error = %q", got.Error)
		}
	})

	t.Run("named and unattributable indexes together", func(t *testing.T) {
		t.Parallel()
		list, _ := fakeIndexLister(map[string]invalidIndex{},
			map[string]invalidIndex{
				"8": {name: "public.t_ccnew", unattributable: true},
				"9": {name: "public.i"},
			})
		got := reportInvalidIndexes(context.Background(), cic, list, failed, 1)
		if !strings.Contains(got.Error, "The index public.i was left INVALID") ||
			!strings.HasSuffix(got.Error, unattributedInvalidIndexNote) ||
			strings.Contains(got.Error, "DROP INDEX CONCURRENTLY public.t_ccnew") {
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
	const index = "public.issue955_dup_idx"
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
	if !strings.Contains(got, "The index "+index+" was left INVALID while this statement ran") ||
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

	const index = "public.issue955_wait_idx"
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

// invalidIndexNames returns the names of indexes, sorted.
func invalidIndexNames(indexes map[string]invalidIndex) []string {
	names := make([]string, 0, len(indexes))
	for _, index := range indexes {
		names = append(names, index.name)
	}
	slices.Sort(names)
	return names
}

// TestListInvalidIndexes_QualifiedAndSkipsBuildsInProgress reads the
// catalog with the search_path set to the schema of a failed concurrent
// index build, where an unqualified name could match a different index
// once the path changes, and whilst another session's CREATE INDEX
// CONCURRENTLY and REINDEX TABLE CONCURRENTLY are still waiting. The
// failed index must come back qualified by its schema and, in the
// settled read, attributable. The index still being created must come
// back for the read taken before a statement but not for the settled
// read taken after it, and the REINDEX's new index, whose progress row
// names the index it replaces, must not be attributable in the settled
// read, even though the progress row names the TOAST table, which the
// REINDEX also rebuilds, whilst it waits; nor may the TOAST table's new
// index. A role that cannot read the progress of other roles' builds
// must get every index in its settled read marked as not attributable.
func TestListInvalidIndexes_QualifiedAndSkipsBuildsInProgress(t *testing.T) {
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

	const reader = "issue955_reader"
	if _, err := setup.Exec(ctx, `DROP SCHEMA IF EXISTS issue955_s CASCADE;
		DROP ROLE IF EXISTS `+reader+`;
		CREATE ROLE `+reader+`;
		CREATE SCHEMA issue955_s;
		CREATE TABLE issue955_s.issue955_sdup (c int);
		INSERT INTO issue955_s.issue955_sdup VALUES (1), (1);
		CREATE TABLE issue955_s.issue955_busy (c int);
		CREATE TABLE issue955_s.issue955_re (c int, d text);
		CREATE INDEX issue955_re_idx ON issue955_s.issue955_re (c)`); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	defer func() {
		_, _ = setup.Exec(ctx, "DROP SCHEMA IF EXISTS issue955_s CASCADE")
		_, _ = setup.Exec(ctx, "DROP ROLE IF EXISTS "+reader)
	}()
	if _, err := setup.Exec(ctx, `CREATE UNIQUE INDEX CONCURRENTLY `+
		`issue955_sdup_idx ON issue955_s.issue955_sdup (c)`); err == nil {
		t.Fatal("unique index build over duplicates succeeded")
	}

	// Hold both builds at their wait for the table's writers.
	holder, err := setup.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `INSERT INTO issue955_s.issue955_busy
		VALUES (1); INSERT INTO issue955_s.issue955_re VALUES (1)`); err != nil {
		t.Fatalf("insert: %v", err)
	}
	built := make(chan error, 2)
	for _, sql := range []string{
		`CREATE INDEX CONCURRENTLY issue955_busy_idx ON issue955_s.issue955_busy (c)`,
		`REINDEX TABLE CONCURRENTLY issue955_s.issue955_re`,
	} {
		go func() {
			_, err := setup.Exec(ctx, sql)
			built <- err
		}()
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		var waiting int
		if err := setup.QueryRow(ctx, `SELECT count(*) `+
			`FROM pg_catalog.pg_index i `+
			`JOIN pg_catalog.pg_class c ON c.oid = i.indexrelid `+
			`WHERE c.relname IN ('issue955_busy_idx', 'issue955_re_idx_ccnew') `+
			`AND NOT i.indisvalid`).Scan(&waiting); err == nil && waiting == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the index builds never started waiting")
		}
		time.Sleep(20 * time.Millisecond)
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
	if _, err := conn.Exec(ctx, "SET search_path = issue955_s"); err != nil {
		t.Fatalf("set search_path: %v", err)
	}

	const (
		failed = "issue955_s.issue955_sdup_idx"
		busy   = "issue955_s.issue955_busy_idx"
		ccnew  = "issue955_s.issue955_re_idx_ccnew"
	)
	list := listInvalidIndexes(conn.Conn().PgConn())
	for _, settledOnly := range []bool{false, true} {
		indexes, err := list(ctx, settledOnly)
		if err != nil {
			t.Fatalf("listInvalidIndexes(settledOnly=%v): %v", settledOnly, err)
		}
		byName := make(map[string]invalidIndex, len(indexes))
		for _, index := range indexes {
			byName[index.name] = index
		}
		names := invalidIndexNames(indexes)
		if index, ok := byName[failed]; !ok || index.unattributable {
			t.Errorf("settledOnly=%v: %s listed=%v unattributable=%v: %v",
				settledOnly, failed, ok, index.unattributable, names)
		}
		if _, listed := byName[busy]; listed == settledOnly {
			t.Errorf("settledOnly=%v: index still being built listed=%v: %v",
				settledOnly, listed, names)
		}
		if index, ok := byName[ccnew]; !ok || index.unattributable != settledOnly {
			t.Errorf("settledOnly=%v: %s listed=%v unattributable=%v: %v",
				settledOnly, ccnew, ok, index.unattributable, names)
		}
		// The REINDEX also rebuilds the TOAST table's index, and its
		// progress row names the TOAST table whilst it waits, so neither
		// that index nor the main table's may be attributed to it.
		for _, index := range indexes {
			if settledOnly && strings.Contains(index.name, "_ccnew") &&
				!index.unattributable {
				t.Errorf("settled read: %s attributable: %v", index.name, names)
			}
		}
	}

	// As a role without pg_read_all_stats, set on the same connection so
	// that no password is needed, the other builds' progress rows hide
	// their tables, so nothing in the settled read can be attributed.
	if _, err := conn.Exec(ctx, "SET ROLE "+reader); err != nil {
		t.Fatalf("set role: %v", err)
	}
	indexes, err := list(ctx, true)
	if err != nil {
		t.Fatalf("listInvalidIndexes as %s: %v", reader, err)
	}
	if _, err := conn.Exec(ctx, "RESET ROLE"); err != nil {
		t.Fatalf("reset role: %v", err)
	}
	for _, name := range []string{failed, busy, ccnew} {
		found := false
		for _, index := range indexes {
			if index.name == name {
				found = true
				if !index.unattributable {
					t.Errorf("as %s: %s attributable", reader, name)
				}
			}
		}
		if !found {
			t.Errorf("as %s: %s not listed: %v", reader, name,
				invalidIndexNames(indexes))
		}
	}

	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	for range 2 {
		select {
		case err := <-built:
			if err != nil {
				t.Errorf("index build: %v", err)
			}
		case <-time.After(30 * time.Second):
			t.Error("an index build did not finish")
		}
	}
}

// TestListInvalidIndexes_ReindexWaitingForSnapshotsNamesMainTable holds
// another session's REINDEX TABLE CONCURRENTLY at its wait for older
// snapshots, where its progress row names the main table whilst the
// TOAST table's new index is still INVALID. The settled read must not
// attribute that TOAST index, which only the test of an index on the
// TOAST table of the progress row's table catches.
func TestListInvalidIndexes_ReindexWaitingForSnapshotsNamesMainTable(t *testing.T) {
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

	if _, err := setup.Exec(ctx, `DROP SCHEMA IF EXISTS issue955_t CASCADE;
		CREATE SCHEMA issue955_t;
		CREATE TABLE issue955_t.issue955_snap (c int, d text);
		CREATE INDEX issue955_snap_idx ON issue955_t.issue955_snap (c)`); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	defer func() {
		_, _ = setup.Exec(ctx, "DROP SCHEMA IF EXISTS issue955_t CASCADE")
	}()

	// A repeatable read transaction's snapshot holds the REINDEX once
	// it has built its new indexes and before it marks them valid.
	holder, err := setup.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, "SELECT 1"); err != nil {
		t.Fatalf("take a snapshot: %v", err)
	}
	built := make(chan error, 1)
	go func() {
		_, err := setup.Exec(ctx,
			"REINDEX TABLE CONCURRENTLY issue955_t.issue955_snap")
		built <- err
	}()

	var toastCCNew string
	deadline := time.Now().Add(10 * time.Second)
	for {
		err := setup.QueryRow(ctx, `SELECT format('%I.%I', n.nspname, c.relname) `+
			`FROM pg_catalog.pg_stat_progress_create_index p, `+
			`pg_catalog.pg_index i `+
			`JOIN pg_catalog.pg_class c ON c.oid = i.indexrelid `+
			`JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace `+
			`WHERE p.relid = 'issue955_t.issue955_snap'::regclass `+
			`AND p.phase = 'waiting for old snapshots' `+
			`AND i.indrelid = (SELECT t.reltoastrelid FROM pg_catalog.pg_class t `+
			`WHERE t.oid = p.relid) `+
			`AND NOT i.indisvalid`).Scan(&toastCCNew)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the REINDEX never waited for old snapshots: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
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

	indexes, err := listInvalidIndexes(conn.Conn().PgConn())(ctx, true)
	if err != nil {
		t.Fatalf("listInvalidIndexes: %v", err)
	}
	found := false
	for _, index := range indexes {
		if index.name == toastCCNew {
			found = true
			if !index.unattributable {
				t.Errorf("%s attributable: %v", toastCCNew,
					invalidIndexNames(indexes))
			}
		}
	}
	if !found {
		t.Errorf("%s not listed: %v", toastCCNew, invalidIndexNames(indexes))
	}

	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	select {
	case err := <-built:
		if err != nil {
			t.Errorf("REINDEX: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Error("the REINDEX did not finish")
	}
}
