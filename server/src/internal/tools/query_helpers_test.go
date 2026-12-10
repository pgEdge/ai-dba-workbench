/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package tools

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestInjectLimitOffset_SelectQueries(t *testing.T) {
	tests := []struct {
		name          string
		query         string
		limit         int
		offset        int
		wantModified  string
		wantHadLimit  bool
		wantHadOffset bool
	}{
		{
			name:         "select with limit injection",
			query:        "SELECT * FROM users",
			limit:        100,
			offset:       0,
			wantModified: "SELECT * FROM users\nLIMIT 101",
			wantHadLimit: false,
		},
		{
			name:         "select with existing limit",
			query:        "SELECT * FROM users LIMIT 10",
			limit:        100,
			offset:       0,
			wantModified: "SELECT * FROM users LIMIT 10",
			wantHadLimit: true,
		},
		{
			name:          "select with offset injection",
			query:         "SELECT * FROM users",
			limit:         100,
			offset:        50,
			wantModified:  "SELECT * FROM users\nLIMIT 101\nOFFSET 50",
			wantHadLimit:  false,
			wantHadOffset: false,
		},
		{
			name:          "select with existing offset",
			query:         "SELECT * FROM users OFFSET 10",
			limit:         100,
			offset:        50,
			wantModified:  "SELECT * FROM users OFFSET 10\nLIMIT 101",
			wantHadLimit:  false,
			wantHadOffset: true,
		},
		{
			name:         "with cte gets limit",
			query:        "WITH cte AS (SELECT 1) SELECT * FROM cte",
			limit:        100,
			offset:       0,
			wantModified: "WITH cte AS (SELECT 1) SELECT * FROM cte\nLIMIT 101",
			wantHadLimit: false,
		},
		{
			name:         "explain is left unchanged",
			query:        "-- plan\nEXPLAIN ANALYZE SELECT * FROM users",
			limit:        100,
			offset:       20,
			wantModified: "-- plan\nEXPLAIN ANALYZE SELECT * FROM users",
			wantHadLimit: false,
		},
		{
			name:         "show gets no limit",
			query:        "SHOW work_mem;",
			limit:        100,
			offset:       10,
			wantModified: "SHOW work_mem;",
		},
		{
			name:         "values gets limit",
			query:        "VALUES (1), (2)",
			limit:        100,
			offset:       0,
			wantModified: "VALUES (1), (2)\nLIMIT 101",
		},
		{
			name:         "table gets limit and offset",
			query:        "TABLE users",
			limit:        100,
			offset:       5,
			wantModified: "TABLE users\nLIMIT 101\nOFFSET 5",
		},
		{
			name:         "trailing line comment",
			query:        "SELECT * FROM users -- every user",
			limit:        100,
			offset:       50,
			wantModified: "SELECT * FROM users -- every user\nLIMIT 101\nOFFSET 50",
			wantHadLimit: false,
		},
		{
			name:         "trailing semicolon dropped before limit",
			query:        "SELECT 1;",
			limit:        100,
			offset:       0,
			wantModified: "SELECT 1\nLIMIT 101",
		},
		{
			name:         "trailing semicolons and whitespace dropped",
			query:        "SELECT * FROM users ; ;\n\t ",
			limit:        100,
			offset:       50,
			wantModified: "SELECT * FROM users\nLIMIT 101\nOFFSET 50",
		},
		{
			name:          "trailing semicolon dropped before offset alone",
			query:         "SELECT * FROM users LIMIT 10;",
			limit:         100,
			offset:        5,
			wantModified:  "SELECT * FROM users LIMIT 10\nOFFSET 5",
			wantHadLimit:  true,
			wantHadOffset: false,
		},
		{
			name:          "trailing semicolon kept when nothing is injected",
			query:         "SELECT * FROM users LIMIT 10 OFFSET 2;",
			limit:         100,
			offset:        5,
			wantModified:  "SELECT * FROM users LIMIT 10 OFFSET 2;",
			wantHadLimit:  true,
			wantHadOffset: true,
		},
		{
			name:         "semicolon inside a string literal kept",
			query:        "SELECT ';'",
			limit:        100,
			offset:       0,
			wantModified: "SELECT ';'\nLIMIT 101",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			modified, hadLimit, hadOffset := injectLimitOffset(tt.query, tt.limit, tt.offset)
			if modified != tt.wantModified {
				t.Errorf("injectLimitOffset() modified = %q, want %q", modified, tt.wantModified)
			}
			if hadLimit != tt.wantHadLimit {
				t.Errorf("injectLimitOffset() hadLimit = %v, want %v", hadLimit, tt.wantHadLimit)
			}
			if hadOffset != tt.wantHadOffset {
				t.Errorf("injectLimitOffset() hadOffset = %v, want %v", hadOffset, tt.wantHadOffset)
			}
		})
	}
}

func TestInjectLimitOffset_NonSelectQueries(t *testing.T) {
	tests := []struct {
		name  string
		query string
	}{
		{"insert", "INSERT INTO users (name) VALUES ('test')"},
		{"update", "UPDATE users SET name = 'test' WHERE id = 1"},
		{"delete", "DELETE FROM users WHERE id = 1"},
		{"create table", "CREATE TABLE test_rbac (id INT)"},
		{"alter table", "ALTER TABLE users ADD COLUMN email TEXT"},
		{"drop table", "DROP TABLE test_rbac"},
		{"truncate", "TRUNCATE users"},
		{"grant", "GRANT SELECT ON users TO reader"},
		{"create index", "CREATE INDEX idx_name ON users(name)"},
		{"comment leading insert", "-- comment\nINSERT INTO t VALUES (1)"},
		{"block comment leading create", "/* comment */ CREATE TABLE t (id INT)"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			modified, hadLimit, hadOffset := injectLimitOffset(tt.query, 100, 50)
			if modified != tt.query {
				t.Errorf("injectLimitOffset() should not modify non-SELECT query, got %q, want %q", modified, tt.query)
			}
			if hadLimit {
				t.Error("injectLimitOffset() hadLimit should be false for non-SELECT query")
			}
			if hadOffset {
				t.Error("injectLimitOffset() hadOffset should be false for non-SELECT query")
			}
		})
	}
}

func TestIsShowStatement(t *testing.T) {
	tests := []struct {
		query string
		want  bool
	}{
		{"SHOW work_mem", true},
		{"show all", true},
		{"/* setting */ SHOW ALL", true},
		{"-- note\nSHOW work_mem;", true},
		{"SELECT 1", false},
		{"WITH c AS (SELECT 1) SELECT * FROM c", false},
		{"VALUES (1), (2)", false},
		{"TABLE pg_class", false},
		{"SELECT 'SHOW'", false},
		{"showx", false},
		{"", false},
	}
	for _, tt := range tests {
		t.Run(tt.query, func(t *testing.T) {
			if got := isShowStatement(tt.query); got != tt.want {
				t.Errorf("isShowStatement(%q) = %v, want %v", tt.query, got, tt.want)
			}
		})
	}
}

func TestReadCapWithOffset(t *testing.T) {
	tests := []struct {
		name          string
		limit, offset int
		want          int
	}{
		{"no offset", 100, 0, 100},
		{"offset adds to the cap", 10, 20, 30},
		{"saturates instead of overflowing", 10, math.MaxInt - 5, math.MaxInt},
		{"largest offset that fits", 10, math.MaxInt - 10, math.MaxInt},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := readCapWithOffset(tt.limit, tt.offset); got != tt.want {
				t.Errorf("readCapWithOffset(%d, %d) = %d, want %d", tt.limit, tt.offset, got, tt.want)
			}
		})
	}
}

func TestSkipRows(t *testing.T) {
	rows := [][]any{{1}, {2}, {3}}
	tests := []struct {
		name   string
		offset int
		want   int
		first  any
	}{
		{"no offset", 0, 3, 1},
		{"skips to the page", 2, 1, 3},
		{"offset at the end", 3, 0, nil},
		{"offset past the end", 10, 0, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := skipRows(rows, tt.offset)
			if len(got) != tt.want {
				t.Fatalf("skipRows(rows, %d) has %d rows, want %d", tt.offset, len(got), tt.want)
			}
			if tt.want > 0 && got[0][0] != tt.first {
				t.Errorf("first row = %v, want %v", got[0][0], tt.first)
			}
		})
	}
}

func TestParseLimitOffset(t *testing.T) {
	tests := []struct {
		name       string
		args       map[string]any
		wantLimit  int
		wantOffset int
	}{
		{
			name:       "defaults",
			args:       map[string]any{},
			wantLimit:  100,
			wantOffset: 0,
		},
		{
			name:       "float64 limit",
			args:       map[string]any{"limit": float64(50)},
			wantLimit:  50,
			wantOffset: 0,
		},
		{
			name:       "int limit",
			args:       map[string]any{"limit": 50},
			wantLimit:  50,
			wantOffset: 0,
		},
		{
			name:       "limit below minimum",
			args:       map[string]any{"limit": float64(-5)},
			wantLimit:  1,
			wantOffset: 0,
		},
		{
			name:       "limit above maximum",
			args:       map[string]any{"limit": float64(5000)},
			wantLimit:  1000,
			wantOffset: 0,
		},
		{
			name:       "with offset",
			args:       map[string]any{"offset": float64(200)},
			wantLimit:  100,
			wantOffset: 200,
		},
		{
			name:       "negative offset clamped to zero",
			args:       map[string]any{"offset": float64(-10)},
			wantLimit:  100,
			wantOffset: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			limit, offset := parseLimitOffset(tt.args)
			if limit != tt.wantLimit {
				t.Errorf("parseLimitOffset() limit = %d, want %d", limit, tt.wantLimit)
			}
			if offset != tt.wantOffset {
				t.Errorf("parseLimitOffset() offset = %d, want %d", offset, tt.wantOffset)
			}
		})
	}
}

// timedOutConnectError returns the *pgconn.ConnectError pgx reports when
// the dial for a connect fails because its context deadline expired.
func timedOutConnectError(t *testing.T) error {
	t.Helper()
	cfg, err := pgconn.ParseConfig("postgres://u@192.0.2.1:5432/x?sslmode=disable")
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	cfg.DialFunc = func(context.Context, string, string) (net.Conn, error) {
		return nil, context.DeadlineExceeded
	}
	conn, err := pgconn.ConnectConfig(context.Background(), cfg)
	if err == nil {
		_ = conn.Close(context.Background())
		t.Fatal("connect succeeded, want it to fail")
	}
	return err
}

func TestSafeToolQueryError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"pg error", &pgconn.PgError{Message: "relation missing"}, "p: relation missing"},
		{"pg error with detail", &pgconn.PgError{Message: "bad", Detail: "why"}, "p: bad (why)"},
		{"wrapped pg error", fmt.Errorf("wrap: %w", &pgconn.PgError{Message: "inner"}), "p: inner"},
		{"fatal pg error", &pgconn.PgError{Severity: "FATAL", Code: "XX000", Message: "secret"},
			"p: connection error; the database may be unreachable"},
		{"unlocalized panic", &pgconn.PgError{Severity: "PANIK", SeverityUnlocalized: "PANIC", Message: "secret"},
			"p: connection error; the database may be unreachable"},
		{"class 28 pg error", fmt.Errorf("connect: %w", &pgconn.PgError{Code: "28000", Message: "no pg_hba.conf entry for host 192.0.2.1, secret"}),
			"p: connection error; the database may be unreachable"},
		{"class 08 pg error", &pgconn.PgError{Code: "08006", Message: "secret"},
			"p: connection error; the database may be unreachable"},
		{"class 3D pg error", &pgconn.PgError{Code: "3D000", Message: "database \"secret\" does not exist"},
			"p: connection error; the database may be unreachable"},
		{"timed-out connect", timedOutConnectError(t),
			"p: connection error; the database may be unreachable"},
		{"deadline", context.DeadlineExceeded, "p: query timed out"},
		{"canceled", fmt.Errorf("x: %w", context.Canceled), "p: query was canceled"},
		{"connection", errors.New("dial tcp 192.0.2.1:5432: Connection Refused"),
			"p: connection error; the database may be unreachable"},
		{"placeholders", errors.New("expected 1 arguments, got 0"), "p: query contains parameter placeholders"},
		{"other", errors.New("secret internal detail"), "p: an internal error occurred"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := safeToolQueryError("p: ", tc.err)
			if !strings.HasPrefix(got, tc.want) {
				t.Errorf("got %q, want prefix %q", got, tc.want)
			}
			if strings.Contains(got, "secret") || strings.Contains(got, "192.0.2.1") {
				t.Errorf("message leaks the underlying error: %q", got)
			}
		})
	}
}

func TestExecuteQueryIntegration(t *testing.T) {
	pool, _, cleanup := newToolsTestPool(t)
	t.Cleanup(cleanup)
	ctx := context.Background()
	series := "SELECT g AS n FROM generate_series(1, $1::int) AS g"

	qr, errResp := executeReadOnlyQuery(ctx, pool, series+" LIMIT 4", 3, "", 5)
	if errResp != nil {
		t.Fatalf("query failed: %+v", errResp)
	}
	if !qr.WasTruncated || len(qr.Rows) != 3 || qr.ColumnNames[0] != "n" {
		t.Errorf("expected three rows and truncation, got %+v", qr)
	}

	qr, errResp = executeReadOnlyQuery(ctx, pool, series, 3, "", 5)
	if errResp != nil || !qr.WasTruncated || len(qr.Rows) != 3 {
		t.Errorf("the cap should apply without an injected limit: %+v %+v", qr, errResp)
	}

	qr, errResp = executeReadOnlyQuery(ctx, pool, series, 0, "", 5)
	if errResp != nil || qr.WasTruncated || len(qr.Rows) != 5 {
		t.Errorf("a zero limit should not cap rows: %+v %+v", qr, errResp)
	}

	_, errResp = executeReadOnlyQuery(ctx, pool, "SELECT * FROM no_such_table_566", 0, "Query failed: ")
	if errResp == nil || !strings.Contains(errResp.Content[0].Text, "Query failed: ") ||
		!strings.Contains(errResp.Content[0].Text, "no_such_table_566") {
		t.Errorf("expected the server's error message, got %+v", errResp)
	}

	_, errResp = executeReadOnlyQuery(ctx, pool, "CREATE TABLE ro_test_566 (id int)", 0, "")
	if errResp == nil || !strings.Contains(errResp.Content[0].Text, "read-only") {
		t.Errorf("a read-only transaction should refuse a write, got %+v", errResp)
	}

	_, errResp = executeReadOnlyQuery(ctx, pool, "SELECT 1/(n - 3) FROM generate_series(1, 5) AS n", 0, "")
	if errResp == nil || !strings.Contains(errResp.Content[0].Text, "Error iterating rows") {
		t.Errorf("an error mid-result should be reported, got %+v", errResp)
	}
}
