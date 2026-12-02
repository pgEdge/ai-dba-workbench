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
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgedge/ai-workbench/server/internal/database"
	"github.com/pgedge/ai-workbench/server/internal/mcp"
)

// runQueryDatabase invokes the query_database handler with args and
// returns the text of the first content item.
func runQueryDatabase(t *testing.T, client *database.Client, args map[string]any) (mcp.ToolResponse, string) {
	t.Helper()

	tool := QueryDatabaseTool(client, nil)
	resp, err := tool.Handler(args)
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	text := ""
	if len(resp.Content) > 0 {
		text = resp.Content[0].Text
	}
	return resp, text
}

// TestQueryDatabase_RejectsMissingQuery checks that a missing, non-string
// or blank query is refused before anything else happens.
func TestQueryDatabase_RejectsMissingQuery(t *testing.T) {
	tests := []struct {
		name string
		args map[string]any
	}{
		{name: "missing", args: map[string]any{}},
		{name: "not a string", args: map[string]any{"query": 42}},
		{name: "blank", args: map[string]any{"query": "  \n\t "}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, text := runQueryDatabase(t, nil, tt.args)
			if !resp.IsError {
				t.Fatal("expected an error response")
			}
			if !strings.Contains(text, "Missing or invalid 'query' parameter") {
				t.Errorf("unexpected message: %q", text)
			}
		})
	}
}

// TestQueryDatabase_RefusesWrites checks that query_database refuses any
// statement that is not a read (issue #663), and does so before it
// resolves a connection: with a connection_id and no resolver, reaching
// resolution would answer "connection resolution is not available"
// instead. A connection command written into the query (issue #662) is
// not a read either, so it is refused the same way.
func TestQueryDatabase_RefusesWrites(t *testing.T) {
	queries := []string{
		"INSERT INTO t VALUES (1)",
		"UPDATE t SET a = 1",
		"DELETE FROM t",
		"MERGE INTO t USING s ON true WHEN MATCHED THEN DELETE",
		"CREATE TABLE t (a int)",
		"DROP TABLE t",
		"TRUNCATE t",
		"ALTER SYSTEM SET work_mem = '1GB'",
		"SET search_path = evil",
		"COPY t FROM PROGRAM 'id'",
		"/* comment */ -- line\n delete from t",
		"set default database to postgres://192.0.2.1:5432/probe",
		"use database postgres://192.0.2.1/probe",
		"database postgres://192.0.2.1/probe SELECT 1",
	}

	for _, q := range queries {
		for _, withConnID := range []bool{false, true} {
			args := map[string]any{"query": q}
			if withConnID {
				args["connection_id"] = float64(7)
			}
			resp, text := runQueryDatabase(t, nil, args)
			if !resp.IsError {
				t.Errorf("%q (connection_id=%v): expected a refusal", q, withConnID)
				continue
			}
			if text != queryDatabaseReadOnlyError {
				t.Errorf("%q (connection_id=%v): got %q, want the read-only refusal",
					q, withConnID, text)
			}
		}
	}
}

// TestQueryDatabase_NoConnectionAvailable checks that a read with no
// connection_id and no selected connection reports that plainly.
func TestQueryDatabase_NoConnectionAvailable(t *testing.T) {
	resp, text := runQueryDatabase(t, nil, map[string]any{"query": "SELECT 1"})
	if !resp.IsError {
		t.Fatal("expected an error response")
	}
	if !strings.Contains(text, "No database connection available") {
		t.Errorf("unexpected message: %q", text)
	}
}

// TestQueryDatabase_ConnectionIDNeedsResolver checks that a read naming
// a connection_id goes through the resolver rather than any fallback.
func TestQueryDatabase_ConnectionIDNeedsResolver(t *testing.T) {
	client := database.NewTestClient("postgres://192.0.2.1/test", nil)
	resp, text := runQueryDatabase(t, client, map[string]any{
		"query":         "SELECT 1",
		"connection_id": float64(3),
	})
	if !resp.IsError {
		t.Fatal("expected an error response")
	}
	if !strings.Contains(text, "connection resolution is not available") {
		t.Errorf("unexpected message: %q", text)
	}
}

// TestQueryDatabase_SelectedConnectionWithoutPool checks that the
// fallback path reports a selected connection with no pool rather than
// connecting anywhere itself.
func TestQueryDatabase_SelectedConnectionWithoutPool(t *testing.T) {
	client := database.NewTestClient("postgres://192.0.2.1/test", nil)
	resp, text := runQueryDatabase(t, client, map[string]any{"query": "SELECT 1"})
	if !resp.IsError {
		t.Fatal("expected an error response")
	}
	if !strings.Contains(text, "Connection pool not found") {
		t.Errorf("unexpected message: %q", text)
	}
	if got := client.ListConnections(); len(got) != 1 {
		t.Errorf("connections = %v, want only the selected one", got)
	}
}

// newQueryDatabaseTestClient connects a client to the test database as
// the caller's selected connection, skipping when no database is set.
func newQueryDatabaseTestClient(t *testing.T, loadMetadata bool) (*database.Client, string) {
	t.Helper()

	if os.Getenv("SKIP_DB_TESTS") != "" {
		t.Skip("Skipping database test (SKIP_DB_TESTS is set)")
	}
	connStr := os.Getenv("TEST_AI_WORKBENCH_SERVER")
	if connStr == "" {
		t.Skip("TEST_AI_WORKBENCH_SERVER not set, skipping integration test")
	}

	client := database.NewClientWithConnectionString(connStr, nil)
	if err := client.Connect(); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(client.Close)
	if loadMetadata {
		if err := client.LoadMetadata(); err != nil {
			t.Fatalf("LoadMetadata: %v", err)
		}
	}
	return client, connStr
}

// TestQueryDatabase_SelectedConnectionIntegration checks the read path
// on the caller's selected connection: the query runs read-only, a
// connection string in the query text is never connected to (issue
// #662), and the selected connection is left unchanged.
func TestQueryDatabase_SelectedConnectionIntegration(t *testing.T) {
	client, connStr := newQueryDatabaseTestClient(t, true)

	t.Run("runs in a read-only transaction", func(t *testing.T) {
		resp, text := runQueryDatabase(t, client, map[string]any{
			"query":     "SELECT current_setting('transaction_read_only') AS ro",
			"__context": context.Background(),
		})
		if resp.IsError {
			t.Fatalf("unexpected error: %q", text)
		}
		if !strings.HasPrefix(text, "Database: ") {
			t.Errorf("expected the database header, got %q", text)
		}
		if !strings.Contains(text, "ro\non") {
			t.Errorf("expected transaction_read_only = on, got %q", text)
		}
	})

	t.Run("ignores a connection string in the query", func(t *testing.T) {
		resp, text := runQueryDatabase(t, client, map[string]any{
			"query": "SELECT 1 AS one -- from postgres://192.0.2.1:5432/probe",
		})
		if resp.IsError {
			t.Fatalf("unexpected error: %q", text)
		}
		if !strings.Contains(text, "one\n1") {
			t.Errorf("expected the query to run on the selected connection, got %q", text)
		}
		wantHeader := "Database: " + database.SanitizeConnStr(connStr) + "\n"
		if !strings.HasPrefix(text, wantHeader) {
			t.Errorf("expected the selected connection's header, got %q", text)
		}
		if got := client.ListConnections(); len(got) != 1 {
			t.Errorf("connections = %v, want only the selected one", got)
		}
		if got := client.GetDefaultConnection(); got != connStr {
			t.Errorf("selected connection changed to %q", database.SanitizeConnStr(got))
		}
	})
}

// TestQueryDatabase_MetadataNotLoadedIntegration checks that a selected
// connection whose metadata has not loaded yet reports that it is not
// ready rather than running the query.
func TestQueryDatabase_MetadataNotLoadedIntegration(t *testing.T) {
	client, _ := newQueryDatabaseTestClient(t, false)

	resp, text := runQueryDatabase(t, client, map[string]any{"query": "SELECT 1"})
	if !resp.IsError {
		t.Fatal("expected an error response")
	}
	if text != mcp.DatabaseNotReadyError {
		t.Errorf("got %q, want the not-ready error", text)
	}
}

// TestQueryDatabase_RefusesMultipleStatementsIntegration checks that a
// read followed by a second statement is refused by the extended
// protocol rather than run, even when the connection string asks for
// the simple protocol, so neither a write nor a COMMIT can follow the
// read inside the read-only transaction.
func TestQueryDatabase_RefusesMultipleStatementsIntegration(t *testing.T) {
	if os.Getenv("SKIP_DB_TESTS") != "" {
		t.Skip("Skipping database test (SKIP_DB_TESTS is set)")
	}
	baseConnStr := os.Getenv("TEST_AI_WORKBENCH_SERVER")
	if baseConnStr == "" {
		t.Skip("TEST_AI_WORKBENCH_SERVER not set, skipping integration test")
	}

	ctx := context.Background()
	setup, err := pgxpool.New(ctx, baseConnStr)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer setup.Close()
	for _, stmt := range []string{
		"CREATE TABLE IF NOT EXISTS qd_multi_stmt_probe (a int)",
		"TRUNCATE qd_multi_stmt_probe",
		"INSERT INTO qd_multi_stmt_probe VALUES (1)",
	} {
		if _, err := setup.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	defer func() {
		if _, err := setup.Exec(context.Background(), "DROP TABLE IF EXISTS qd_multi_stmt_probe"); err != nil {
			t.Logf("drop probe table: %v", err)
		}
	}()

	u, err := url.Parse(baseConnStr)
	if err != nil {
		t.Fatalf("parse connection string: %v", err)
	}
	q := u.Query()
	q.Set("default_query_exec_mode", "simple_protocol")
	u.RawQuery = q.Encode()

	for _, connStr := range []string{baseConnStr, u.String()} {
		client := database.NewClientWithConnectionString(connStr, nil)
		if err := client.Connect(); err != nil {
			t.Fatalf("Connect: %v", err)
		}
		if err := client.LoadMetadata(); err != nil {
			client.Close()
			t.Fatalf("LoadMetadata: %v", err)
		}

		for _, query := range []string{
			// The queries carry their own LIMIT, so that no LIMIT is
			// appended to the final statement.
			"SELECT 1 LIMIT 1; DELETE FROM qd_multi_stmt_probe",
			"SELECT 1 LIMIT 1; COMMIT",
			// Under the simple protocol this would end the read-only
			// transaction and delete the probe row in a new one.
			"SELECT 1 LIMIT 1; COMMIT; BEGIN READ WRITE; " +
				"DELETE FROM qd_multi_stmt_probe; COMMIT",
		} {
			resp, text := runQueryDatabase(t, client, map[string]any{"query": query})
			if !resp.IsError {
				t.Errorf("%q on %q: expected a refusal, got %q",
					query, database.SanitizeConnStr(connStr), text)
			}
		}
		client.Close()

		var n int
		if err := setup.QueryRow(ctx, "SELECT count(*) FROM qd_multi_stmt_probe").Scan(&n); err != nil {
			t.Fatalf("count probe rows: %v", err)
		}
		if n != 1 {
			t.Errorf("probe table has %d rows after queries on %q, want 1",
				n, database.SanitizeConnStr(connStr))
		}
	}
}

// TestQueryDatabase_ResultSizeIntegration checks that a wide result is
// cut to the value cap and the result budget, and that the summary line
// says so and names the next page, while a single-column query reads a
// long value whole.
func TestQueryDatabase_ResultSizeIntegration(t *testing.T) {
	client, connStr := newQueryDatabaseTestClient(t, true)

	ctx := context.Background()
	setup, err := pgxpool.New(ctx, connStr)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer setup.Close()
	for _, stmt := range []string{
		"DROP TABLE IF EXISTS qd_wide_rows",
		"CREATE TABLE qd_wide_rows AS SELECT g AS id, repeat('w', 1000) AS body, " +
			"md5(g::text) AS tag FROM generate_series(1, 150) g",
	} {
		if _, err := setup.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	defer func() {
		if _, err := setup.Exec(context.Background(), "DROP TABLE qd_wide_rows"); err != nil {
			t.Logf("drop wide table: %v", err)
		}
	}()

	tests := []struct {
		name     string
		args     map[string]any
		wantHead string
		want     []string
		deny     []string
		maxChars int
	}{
		{
			name: "default call stops at the budget",
			args: map[string]any{"query": "SELECT * FROM qd_wide_rows ORDER BY id"},
			wantHead: "Result: rows 1-76; more rows exist (output stopped at 20000 characters; " +
				"select fewer columns to fit more rows). Next page: offset=76.",
			want:     []string{"76 values longer than 200 characters were truncated", "…[truncated, 1000 chars]"},
			maxChars: 22000,
		},
		{
			name:     "narrow call is complete",
			args:     map[string]any{"query": "SELECT id, tag FROM qd_wide_rows WHERE id <= 5 ORDER BY id"},
			wantHead: "Result: rows 1-5; no more rows.",
			deny:     []string{"truncated", "more rows exist"},
		},
		{
			name:     "row cap without the budget",
			args:     map[string]any{"query": "SELECT id FROM qd_wide_rows ORDER BY id", "limit": 10, "offset": 20},
			wantHead: "Result: rows 21-30; more rows exist. Next page: offset=30.",
			want:     []string{"Results:\nid\n21\n"},
		},
		{
			name:     "single column reads a long value whole",
			args:     map[string]any{"query": "SELECT body FROM qd_wide_rows WHERE id = 1"},
			wantHead: "Result: row 1; no more rows.",
			want:     []string{"\n" + strings.Repeat("w", 1000)},
			deny:     []string{"truncated"},
		},
		{
			name:     "own offset is not renumbered",
			args:     map[string]any{"query": "SELECT id FROM qd_wide_rows ORDER BY id OFFSET 5", "limit": 3, "offset": 50},
			wantHead: "Result: rows 1-3; more rows exist. The query sets its own OFFSET; change it to page.",
			want:     []string{"Results:\nid\n6\n7\n8"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, text := runQueryDatabase(t, client, tt.args)
			if resp.IsError {
				t.Fatalf("unexpected error: %q", text)
			}
			lines := strings.SplitN(text, "\n", 3)
			if len(lines) < 2 || !strings.HasPrefix(lines[0], "Database: ") ||
				!strings.HasPrefix(lines[1], tt.wantHead) {
				t.Fatalf("summary line = %q, want prefix %q", lines[1], tt.wantHead)
			}
			for _, w := range tt.want {
				if !strings.Contains(text, w) {
					t.Errorf("result lacks %q", w)
				}
			}
			for _, d := range tt.deny {
				if strings.Contains(text, d) {
					t.Errorf("result contains %q", d)
				}
			}
			if tt.maxChars > 0 && len([]rune(text)) > tt.maxChars {
				t.Errorf("result is %d characters, want at most %d", len([]rune(text)), tt.maxChars)
			}
		})
	}
}

// TestQueryDatabase_ShowIntegration checks that SHOW, which is a syntax
// error with a LIMIT, runs and is paged on the rows it returns, while a
// SELECT is still paged by the LIMIT and OFFSET added to its SQL.
func TestQueryDatabase_ShowIntegration(t *testing.T) {
	client, _ := newQueryDatabaseTestClient(t, true)

	// showAllName returns the setting name on result row n (from 1) of
	// SHOW ALL, read from a page that starts there.
	showAllName := func(t *testing.T, n int) string {
		t.Helper()
		resp, text := runQueryDatabase(t, client, map[string]any{
			"query": "SHOW ALL", "limit": 1, "offset": n - 1,
		})
		if resp.IsError {
			t.Fatalf("SHOW ALL offset %d: %q", n-1, text)
		}
		_, rows, ok := strings.Cut(text, "Results:\nname\tsetting\tdescription\n")
		if !ok {
			t.Fatalf("SHOW ALL offset %d lacks the header: %q", n-1, text)
		}
		name, _, _ := strings.Cut(rows, "\t")
		return name
	}

	tests := []struct {
		name     string
		args     map[string]any
		wantHead string
		want     []string
	}{
		{
			name:     "show a setting",
			args:     map[string]any{"query": "SHOW work_mem"},
			wantHead: "Result: row 1; no more rows.",
			want:     []string{"SQL Query:\nSHOW work_mem\n", "Results:\nwork_mem\n"},
		},
		{
			name:     "show a setting after a comment and with a semicolon",
			args:     map[string]any{"query": "-- memory\nSHOW work_mem;"},
			wantHead: "Result: row 1; no more rows.",
			want:     []string{"Results:\nwork_mem\n"},
		},
		{
			name:     "show all first page",
			args:     map[string]any{"query": "SHOW ALL", "limit": 5},
			wantHead: "Result: rows 1-5; more rows exist. Next page: offset=5.",
			want:     []string{"Results:\nname\tsetting\tdescription\n"},
		},
		{
			name:     "show all second page",
			args:     map[string]any{"query": "SHOW ALL", "limit": 5, "offset": 5},
			wantHead: "Result: rows 6-10; more rows exist. Next page: offset=10.",
		},
		{
			name:     "show all past the end",
			args:     map[string]any{"query": "SHOW ALL", "limit": 5, "offset": 100000},
			wantHead: "Result: 0 rows.",
		},
		{
			name:     "select still paged in SQL",
			args:     map[string]any{"query": "SELECT g FROM generate_series(1, 20) g", "limit": 5, "offset": 5},
			wantHead: "Result: rows 6-10; more rows exist. Next page: offset=10.",
			want:     []string{"SQL Query:\nSELECT g FROM generate_series(1, 20) g\nLIMIT 6\nOFFSET 5\n", "Results:\ng\n6\n"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, text := runQueryDatabase(t, client, tt.args)
			if resp.IsError {
				t.Fatalf("unexpected error: %q", text)
			}
			lines := strings.SplitN(text, "\n", 3)
			if len(lines) < 2 || !strings.HasPrefix(lines[1], tt.wantHead) {
				t.Fatalf("result = %q, want summary prefix %q", text, tt.wantHead)
			}
			for _, w := range tt.want {
				if !strings.Contains(text, w) {
					t.Errorf("result lacks %q: %q", w, text)
				}
			}
			if q := tt.args["query"].(string); isShowStatement(q) && strings.Contains(text, "LIMIT") {
				t.Errorf("a LIMIT was added to %q: %q", q, text)
			}
		})
	}

	t.Run("show all pages line up", func(t *testing.T) {
		resp, text := runQueryDatabase(t, client, map[string]any{"query": "SHOW ALL", "limit": 6})
		if resp.IsError {
			t.Fatalf("unexpected error: %q", text)
		}
		_, rows, _ := strings.Cut(text, "Results:\nname\tsetting\tdescription\n")
		lines := strings.Split(rows, "\n")
		if len(lines) < 6 {
			t.Fatalf("want 6 rows, got %q", rows)
		}
		sixth, _, _ := strings.Cut(lines[5], "\t")
		if got := showAllName(t, 6); got != sixth {
			t.Errorf("row 6 read at offset 5 = %q, want %q", got, sixth)
		}
		if first := showAllName(t, 1); first == sixth {
			t.Errorf("offset did not move the page: both rows are %q", first)
		}
	})
}
