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
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/pgedge/ai-workbench/pkg/sqlmarker"
	"github.com/pgedge/ai-workbench/server/internal/database"
	"github.com/pgedge/ai-workbench/server/internal/rowcap"
)

// slowAfterCapQuery returns its first 1,000 rows at once and then sleeps
// for a second on every further row, so a reader that does not stop at
// the cap cannot finish it before the endpoint's timeout. The rows are
// wide so that the server's 8 kB send buffer has flushed well over the
// cap's 501 rows before the first sleep. Its LIMIT inside the subquery
// means no LIMIT is appended to it, which is the case the read-side cap
// exists for.
const slowAfterCapQuery = "SELECT g, pad FROM (SELECT g, repeat('x', 100) AS pad, " +
	"CASE WHEN g > 1000 THEN pg_sleep(1) END AS s " +
	"FROM generate_series(1, 1000000) AS g LIMIT 1000000) AS q"

// TestWithRowLimit covers the LIMIT appended to a statement that returns
// rows: it goes on a line of its own, after the statement's terminator
// is dropped, and only where it is valid and not already present.
func TestWithRowLimit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		stmt string
		want string
	}{
		{"select", "SELECT 1", "SELECT 1\nLIMIT 6"},
		{"lower case", "select 1", "select 1\nLIMIT 6"},
		{"trailing comment", "SELECT g FROM t -- c", "SELECT g FROM t -- c\nLIMIT 6"},
		{"terminator", "SELECT 1;", "SELECT 1\nLIMIT 6"},
		{"leading comment", "/* x */ SELECT 1", "/* x */ SELECT 1\nLIMIT 6"},
		{"with", "WITH a AS (SELECT 1) SELECT * FROM a", "WITH a AS (SELECT 1) SELECT * FROM a\nLIMIT 6"},
		{"table", "TABLE big", "TABLE big\nLIMIT 6"},
		{"values", "VALUES (1), (2)", "VALUES (1), (2)\nLIMIT 6"},
		{"existing limit", "SELECT 1 LIMIT 3", "SELECT 1 LIMIT 3"},
		{"limit in a subquery", "SELECT * FROM (SELECT 1 LIMIT 3) s", "SELECT * FROM (SELECT 1 LIMIT 3) s"},
		{"fetch first", "SELECT 1 FETCH FIRST 3 ROWS ONLY", "SELECT 1 FETCH FIRST 3 ROWS ONLY"},
		{"show", "SHOW work_mem", "SHOW work_mem"},
		{"explain", "EXPLAIN SELECT 1", "EXPLAIN SELECT 1"},
		{"parenthesised", "(SELECT 1)", "(SELECT 1)"},
		{"identifier containing limit", "SELECT credit_limit FROM t", "SELECT credit_limit FROM t\nLIMIT 6"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := withRowLimit(tt.stmt, 5); got != tt.want {
				t.Errorf("withRowLimit(%q, 5) = %q, want %q", tt.stmt, got, tt.want)
			}
		})
	}
}

// capFakeRows is an endless result that counts the rows read from it.
// When blockClose is set, Close does not return until the statement's
// context is canceled, as pgx's does for a statement still sending
// rows.
type capFakeRows struct {
	ctx        context.Context
	blockClose bool
	onClose    func()
	next       int
	closed     bool
}

func (r *capFakeRows) Close() {
	if r.onClose != nil {
		r.onClose()
	}
	if r.blockClose && !r.closed {
		<-r.ctx.Done()
	}
	r.closed = true
}
func (r *capFakeRows) Err() error {
	if r.blockClose {
		return r.ctx.Err()
	}
	return nil
}
func (r *capFakeRows) CommandTag() pgconn.CommandTag { return pgconn.CommandTag{} }
func (r *capFakeRows) FieldDescriptions() []pgconn.FieldDescription {
	return []pgconn.FieldDescription{{Name: "g"}}
}
func (r *capFakeRows) Next() bool {
	if r.closed {
		return false
	}
	r.next++
	return true
}
func (r *capFakeRows) Scan(...any) error      { return errors.New("not supported") }
func (r *capFakeRows) Values() ([]any, error) { return []any{int64(r.next)}, nil }
func (r *capFakeRows) RawValues() [][]byte    { return nil }
func (r *capFakeRows) TypeMap() *pgtype.Map   { return nil }
func (r *capFakeRows) Conn() *pgx.Conn        { return nil }

// capFakeQueryable records the statement it is given and returns a
// capFakeRows bound to the statement's context.
type capFakeQueryable struct {
	sql        string
	blockClose bool
	onClose    func()
	rows       *capFakeRows
}

func (q *capFakeQueryable) Query(ctx context.Context, sql string, _ ...any) (pgx.Rows, error) {
	q.sql = sql
	q.rows = &capFakeRows{ctx: ctx, blockClose: q.blockClose, onClose: q.onClose}
	return q.rows, nil
}

// TestRunStatement_StopsReadingAtCap checks that runStatement reads one
// row past the cap and no more, whatever the statement, and that a
// result still sending rows is stopped by canceling its statement.
func TestRunStatement_StopsReadingAtCap(t *testing.T) {
	saved := rowcap.DrainGrace
	rowcap.DrainGrace = time.Millisecond
	defer func() { rowcap.DrainGrace = saved }()

	for _, block := range []bool{false, true} {
		t.Run(fmt.Sprintf("blockClose=%v", block), func(t *testing.T) {
			q := &capFakeQueryable{blockClose: block}
			result := runStatement(context.Background(), q,
				"SELECT * FROM (SELECT 1 LIMIT 9) s -- c", 5, 0)

			if result.Error != "" {
				t.Fatalf("unexpected error: %s", result.Error)
			}
			if len(result.Rows) != 5 || result.RowCount != 5 || !result.Truncated {
				t.Errorf("rows=%d row_count=%d truncated=%v, want 5, 5, true",
					len(result.Rows), result.RowCount, result.Truncated)
			}
			if q.rows.next != 6 {
				t.Errorf("rows read = %d, want 6 (the cap plus one)", q.rows.next)
			}
			if block && q.rows.ctx.Err() == nil {
				t.Error("the statement still sending rows was not canceled")
			}
		})
	}
}

// TestRunStatement_CallerCanceledWhileDraining checks that a caller's
// own cancellation, rather than the cap's, is still reported as an
// error.
func TestRunStatement_CallerCanceledWhileDraining(t *testing.T) {
	saved := rowcap.DrainGrace
	rowcap.DrainGrace = time.Hour
	defer func() { rowcap.DrainGrace = saved }()

	// The caller is canceled as the capped result starts to close, so
	// it is the caller's cancellation that ends the drain.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	q := &capFakeQueryable{blockClose: true, onClose: cancel}
	result := runStatement(ctx, q, "SELECT 1", 2, 0)
	if result.Error == "" {
		t.Fatal("expected an error for a caller canceled while draining")
	}
}

// runCapQuery posts query to the handler and returns its results,
// failing the test on a non-200 response.
func runCapQuery(t *testing.T, h *ConnectionHandler, connID int, query string, confirmed bool) []statementResult {
	t.Helper()
	body, err := json.Marshal(queryRequest{Query: query, Confirmed: confirmed})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	rec := postQuery(t, h, connID, string(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body %q)", rec.Code, http.StatusOK, rec.Body.String())
	}
	return decodeMultiQuery(t, rec).Results
}

// assertCapped checks that result holds exactly the cap's rows and is
// marked truncated.
func assertCapped(t *testing.T, result statementResult) {
	t.Helper()
	if result.Error != "" {
		t.Fatalf("unexpected error: %s", result.Error)
	}
	if len(result.Rows) != defaultRowLimit || result.RowCount != defaultRowLimit || !result.Truncated {
		t.Errorf("rows=%d row_count=%d truncated=%v, want %d, %d, true",
			len(result.Rows), result.RowCount, result.Truncated,
			defaultRowLimit, defaultRowLimit)
	}
}

// TestExecuteQuery_RowCapHoldsForEveryStatementForm covers GHSA-hp5h:
// however a statement that returns rows is written, the endpoint returns
// the cap's rows marked truncated. The forms that get an appended LIMIT
// finish with the connection kept, so the statement after them still
// runs; the form that does not is stopped, which closes the connection,
// so the statement after it is reported as not run.
func TestExecuteQuery_RowCapHoldsForEveryStatementForm(t *testing.T) {
	h, pool, target, cleanup := newQueryExecTestHandler(t)
	defer cleanup()

	ctx := context.Background()
	if _, err := pool.Exec(ctx, "CREATE TABLE query_row_cap_big AS "+
		"SELECT g FROM generate_series(1, 2000) AS g"); err != nil {
		t.Fatalf("create fixture table: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DROP TABLE IF EXISTS query_row_cap_big")
	})

	connID := seedQueryExecConnection(t, pool, target, target.host, target.port)

	// A top-level VALUES is classified as a write, so the endpoint runs
	// it without reading rows; TestRunStatement_KeepsConnectionWhenLimited
	// covers it.
	kept := []struct {
		name string
		stmt string
	}{
		{"trailing comment", "SELECT g FROM generate_series(1, 2000000) AS g -- c\n"},
		{"table", "TABLE query_row_cap_big"},
	}
	for _, tt := range kept {
		t.Run(tt.name, func(t *testing.T) {
			results := runCapQuery(t, h, connID, tt.stmt+"; SELECT 'after' AS a", false)
			if len(results) != 2 {
				t.Fatalf("results = %d, want 2", len(results))
			}
			assertCapped(t, results[0])
			if results[1].Error != "" || len(results[1].Rows) != 1 || results[1].Rows[0][0] != "after" {
				t.Errorf("following statement = %+v, want the row 'after'", results[1])
			}
		})
	}

	stopped := []struct {
		name      string
		query     string
		confirmed bool
	}{
		{"limit in a subquery", slowAfterCapQuery + "; SELECT 'after'", false},
		{"limit in a subquery, confirmed write batch",
			"CREATE TEMP TABLE query_row_cap_tmp (a int); " +
				slowAfterCapQuery + "; SELECT 'after'", true},
		{"limit in a subquery, simple protocol",
			slowAfterCapQuery + "; EXPLAIN SELECT * FROM connections WHERE id = $1", false},
	}
	for _, tt := range stopped {
		t.Run(tt.name, func(t *testing.T) {
			results := runCapQuery(t, h, connID, tt.query, tt.confirmed)
			if tt.confirmed {
				if len(results) == 0 || results[0].Error != "" {
					t.Fatalf("write statement failed: %+v", results)
				}
				results = results[1:]
			}
			if len(results) != 2 {
				t.Fatalf("results = %d, want 2 (%+v)", len(results), results)
			}
			assertCapped(t, results[0])
			if results[1].Error != stoppedAtCapError {
				t.Errorf("following statement error = %q, want %q",
					results[1].Error, stoppedAtCapError)
			}
		})
	}

	t.Run("last statement stopped", func(t *testing.T) {
		results := runCapQuery(t, h, connID, slowAfterCapQuery, false)
		if len(results) != 1 {
			t.Fatalf("results = %d, want 1", len(results))
		}
		assertCapped(t, results[0])
	})
}

// TestRunStatement_KeepsConnectionWhenLimited checks that statements
// given an appended LIMIT, including VALUES, return the cap's rows and
// end on the server, so their connection stays open.
func TestRunStatement_KeepsConnectionWhenLimited(t *testing.T) {
	_, pool, _, cleanup := newQueryExecTestHandler(t)
	defer cleanup()

	ctx := context.Background()
	poolConn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer poolConn.Release()

	values := make([]string, defaultRowLimit+100)
	for i := range values {
		values[i] = fmt.Sprintf("(%d)", i)
	}
	for _, stmt := range []string{
		"VALUES " + strings.Join(values, ", "),
		"SELECT g FROM generate_series(1, 2000000) AS g -- c",
	} {
		assertCapped(t, runStatement(ctx, poolConn, stmt, defaultRowLimit, 0))
		if poolConn.Conn().PgConn().IsClosed() {
			t.Fatalf("the connection was closed after %.20q", stmt)
		}
	}
}

// TestRunStatement_StopsStatementAtCap checks against a live server that
// a statement still sending rows past the cap is stopped, which closes
// its connection, rather than read to the end.
func TestRunStatement_StopsStatementAtCap(t *testing.T) {
	_, pool, _, cleanup := newQueryExecTestHandler(t)
	defer cleanup()

	ctx := context.Background()
	poolConn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer poolConn.Release()

	result := runStatement(ctx, poolConn, slowAfterCapQuery, defaultRowLimit, 0)
	assertCapped(t, result)
	if !poolConn.Conn().PgConn().IsClosed() {
		t.Error("the connection is still open; want the statement stopped")
	}
}

// TestRunSimpleStatement_StopsStatementAtCap is the simple-protocol
// counterpart of TestRunStatement_StopsStatementAtCap.
func TestRunSimpleStatement_StopsStatementAtCap(t *testing.T) {
	_, pool, _, cleanup := newQueryExecTestHandler(t)
	defer cleanup()

	ctx := context.Background()
	poolConn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer poolConn.Release()
	pgConn := poolConn.Conn().PgConn()

	result := runSimpleStatement(ctx, pgConn, slowAfterCapQuery, defaultRowLimit, 0)
	assertCapped(t, result)
	if !pgConn.IsClosed() {
		t.Error("the connection is still open; want the statement stopped")
	}
}

// TestRunSimpleStatementsWith_StopsAfterClosedConnection checks that the
// simple-protocol batch stops after a statement whose connection was
// closed, reports the next statement as not run, and issues no
// transaction control on the closed connection.
func TestRunSimpleStatementsWith_StopsAfterClosedConnection(t *testing.T) {
	t.Parallel()

	var issued []string
	exec := func(_ context.Context, sql string) error {
		issued = append(issued, sql)
		return nil
	}
	run := func(_ context.Context, stmt string) statementResult {
		return statementResult{Query: stmt, Truncated: true, connClosed: true}
	}

	results := runSimpleStatementsWith(context.Background(), exec, run,
		[]string{"SELECT a", "SELECT b", "SELECT c"}, 0, true)

	if len(results) != 2 {
		t.Fatalf("results = %d, want 2", len(results))
	}
	if results[1].Query != "SELECT b" || results[1].Error != stoppedAtCapError {
		t.Errorf("second result = %+v, want SELECT b reported as not run", results[1])
	}
	want := database.TaggedBegin + "," +
		sqlmarker.Tag("SET TRANSACTION READ ONLY")
	if strings.Join(issued, ",") != want {
		t.Errorf("transaction control = %v, want only BEGIN and SET", issued)
	}
}

// TestRunSimpleStatementsWith_RollsBackAfterCanceledStatement checks
// that a statement the row cap canceled, on a connection that is still
// open, stops the batch, reports the next statement as not run, and
// rolls back the aborted transaction rather than committing it.
func TestRunSimpleStatementsWith_RollsBackAfterCanceledStatement(t *testing.T) {
	t.Parallel()

	var issued []string
	exec := func(_ context.Context, sql string) error {
		issued = append(issued, sql)
		return nil
	}
	run := func(_ context.Context, stmt string) statementResult {
		return statementResult{Query: stmt, Truncated: true, capCanceled: true}
	}

	results := runSimpleStatementsWith(context.Background(), exec, run,
		[]string{"SELECT a", "SELECT b", "SELECT c"}, 0, true)

	if len(results) != 2 {
		t.Fatalf("results = %d, want 2", len(results))
	}
	if results[0].Error != "" || !results[0].Truncated {
		t.Errorf("first result = %+v, want the capped rows", results[0])
	}
	if results[1].Query != "SELECT b" || results[1].Error != stoppedAtCapError {
		t.Errorf("second result = %+v, want SELECT b reported as not run", results[1])
	}
	want := database.TaggedBegin + "," +
		sqlmarker.Tag("SET TRANSACTION READ ONLY") + "," +
		sqlmarker.Tag("ROLLBACK")
	if strings.Join(issued, ",") != want {
		t.Errorf("transaction control = %v, want BEGIN, SET and ROLLBACK", issued)
	}
}
