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
	"strings"
	"testing"
)

// Where a statement guard test expects a query to end up.
const (
	guardAccepts = "accepted"
	guardRefuses = "refused by the guard"
	dbRefuses    = "refused by the database"
)

// guardProbeTable holds guardProbeRows rows that no tool call may change.
const (
	guardProbeTable = resolverTestSchemaName + ".guard_probe"
	guardProbeRows  = 3
)

// guardCase is one query and where each tool should stop it.
type guardCase struct {
	name    string
	query   string
	explain string
	queryDB string
}

// guardCases lists the inputs both tools' statement guards are tested
// with: ordinary reads, the forms execute_explain used to refuse, and
// the multi-statement and data-modifying WITH forms query_database used
// to leave to the database.
var guardCases = []guardCase{
	{"plain select", "SELECT id FROM " + guardProbeTable, guardAccepts, guardAccepts},
	{"mixed case and whitespace", " \n\tsElEcT  count(*)  FrOm " + guardProbeTable + "  ",
		guardAccepts, guardAccepts},
	{"cte select", "WITH x AS (SELECT id FROM " + guardProbeTable + ") SELECT * FROM x",
		guardAccepts, guardAccepts},
	{"trailing semicolon", "SELECT id FROM " + guardProbeTable + ";", guardAccepts, guardAccepts},
	{"block comment first", "/* c */ SELECT 1", guardAccepts, guardAccepts},
	{"line comment first", "-- x\nSELECT 1", guardAccepts, guardAccepts},
	{"keyword in a string", "WITH x AS (SELECT 'delete me' AS v) SELECT * FROM x",
		guardAccepts, guardAccepts},
	{"values", "VALUES (1)", guardAccepts, guardAccepts},
	{"table", "TABLE " + guardProbeTable, guardAccepts, guardAccepts},
	{"select then delete", "SELECT 1; DELETE FROM " + guardProbeTable, guardRefuses, guardRefuses},
	{"delete cte", "WITH d AS (DELETE FROM " + guardProbeTable + " RETURNING *) SELECT * FROM d",
		guardRefuses, guardRefuses},
	{"cte then delete", "WITH x AS (SELECT 1) DELETE FROM " + guardProbeTable,
		guardRefuses, guardRefuses},
	{"delete", "DELETE FROM " + guardProbeTable, guardRefuses, guardRefuses},
	{"select for update", "SELECT * FROM " + guardProbeTable + " FOR UPDATE", dbRefuses, dbRefuses},
}

// TestStatementGuards_Database runs every guardCase through
// execute_explain (with analyze) and query_database against the test
// database, checking where each is stopped and that the probe table's
// row count never changes.
func TestStatementGuards_Database(t *testing.T) {
	env := newResolverTestEnv(t)
	ctx := superuserContext()
	if _, err := env.pool.Exec(ctx, "CREATE TABLE "+guardProbeTable+
		" AS SELECT generate_series(1, 3) AS id"); err != nil {
		t.Fatalf("create probe table: %v", err)
	}

	rowCount := func(t *testing.T) {
		t.Helper()
		var n int
		if err := env.pool.QueryRow(context.Background(),
			"SELECT count(*) FROM "+guardProbeTable).Scan(&n); err != nil {
			t.Fatalf("count probe rows: %v", err)
		}
		if n != guardProbeRows {
			t.Fatalf("probe table has %d rows, want %d", n, guardProbeRows)
		}
	}

	check := func(t *testing.T, tool Tool, query, want, guardMsg string) {
		t.Helper()
		resp := callTool(t, tool, ctx, map[string]any{
			"connection_id": float64(env.connID),
			"query":         query,
		})
		text := responseText(resp)
		switch want {
		case guardAccepts:
			if resp.IsError {
				t.Errorf("got error %q, want the query to run", text)
			}
		case guardRefuses:
			if !resp.IsError || guardMsg == "" || text != guardMsg {
				t.Errorf("got %q (error %v), want the guard refusal %q", text, resp.IsError, guardMsg)
			}
		case dbRefuses:
			if guardMsg != "" {
				t.Errorf("guard refused with %q, want the database to refuse", guardMsg)
			}
			if !resp.IsError || !strings.Contains(text, "read-only transaction") {
				t.Errorf("got %q (error %v), want the read-only transaction error", text, resp.IsError)
			}
		}
		rowCount(t)
	}

	explain := ExecuteExplainTool(nil, env.resolver)
	queryDB := QueryDatabaseTool(nil, env.resolver)
	for _, tc := range guardCases {
		t.Run("execute_explain/"+tc.name, func(t *testing.T) {
			check(t, explain, tc.query, tc.explain, explainGuardError(tc.query))
		})
		t.Run("query_database/"+tc.name, func(t *testing.T) {
			check(t, queryDB, tc.query, tc.queryDB, queryDatabaseGuardError(tc.query))
		})
	}
}

// TestStatementGuards_MultiStatementNoConnection checks that the guards
// refuse multi-statement input before a connection is resolved. Under
// the extended protocol the server refuses such input too, but under
// the simple protocol it would run every statement; with no resolver and
// no client the handler would panic if it got past the guard, so the
// refusal cannot depend on the exec mode.
func TestStatementGuards_MultiStatementNoConnection(t *testing.T) {
	inputs := []string{
		"SELECT 1; DELETE FROM t",
		"SELECT 1;\nSELECT 2;",
		"/* lead */ VALUES (1); TRUNCATE t",
		"WITH x AS (SELECT 1) SELECT * FROM x; DROP TABLE t",
		`SELECT 'a\'; DELETE FROM t; --'`,
	}
	tools := []struct {
		name string
		tool Tool
		want string
	}{
		{"execute_explain", ExecuteExplainTool(nil, nil),
			explainGuardError("SELECT 1; SELECT 2")},
		{"query_database", QueryDatabaseTool(nil, nil), queryDatabaseMultiStatementError},
	}
	for _, tt := range tools {
		for _, in := range inputs {
			t.Run(tt.name+"/"+in, func(t *testing.T) {
				resp, err := tt.tool.Handler(map[string]any{"query": in, "analyze": false})
				if err != nil {
					t.Fatalf("Handler returned a Go error: %v", err)
				}
				if !resp.IsError || responseText(resp) != tt.want {
					t.Fatalf("got %+v, want the multi-statement refusal %q", resp, tt.want)
				}
			})
		}
	}
}

// TestStatementGuardMessages checks that each refusal names the form the
// tool accepts.
func TestStatementGuardMessages(t *testing.T) {
	tests := []struct {
		name  string
		got   string
		wants []string
	}{
		{"explain leading keyword", explainGuardError("SHOW work_mem"),
			[]string{"Only SELECT, WITH, VALUES and TABLE queries"}},
		{"explain multi", explainGuardError("SELECT 1; SELECT 2"),
			[]string{"exactly one statement", "trailing semicolon"}},
		{"explain modifying with", explainGuardError("WITH x AS (SELECT 1) MERGE INTO t USING x ON true WHEN NOT MATCHED THEN DO NOTHING"),
			[]string{"MERGE", "all SELECT queries"}},
		{"explain accepted", explainGuardError("TABLE t"), nil},
		{"query_database leading keyword", queryDatabaseGuardError("DELETE FROM t"),
			[]string{queryDatabaseReadOnlyError}},
		{"query_database multi", queryDatabaseGuardError("SELECT 1; SELECT 2"),
			[]string{"exactly one statement", "trailing semicolon"}},
		{"query_database modifying with", queryDatabaseGuardError("WITH x AS (SELECT 1) UPDATE t SET a = 1"),
			[]string{"UPDATE", "only read"}},
		{"query_database side effect", queryDatabaseGuardError("SELECT pg_reload_conf()"),
			[]string{queryDatabaseReadOnlyError}},
		{"query_database accepted", queryDatabaseGuardError("EXPLAIN SELECT 1"), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.wants == nil {
				if tt.got != "" {
					t.Fatalf("got refusal %q, want none", tt.got)
				}
				return
			}
			for _, w := range tt.wants {
				if !strings.Contains(tt.got, w) {
					t.Errorf("refusal %q does not contain %q", tt.got, w)
				}
			}
		})
	}
}
