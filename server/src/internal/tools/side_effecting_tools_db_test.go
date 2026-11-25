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
	"os"
	"strings"
	"testing"

	"github.com/pgedge/ai-workbench/server/internal/database"
	"github.com/pgedge/ai-workbench/server/internal/mcp"
)

// callTool runs a tool handler with ctx injected as the registry would,
// failing the test on a Go error.
func callTool(t *testing.T, tool Tool, ctx context.Context, args map[string]any) mcp.ToolResponse {
	t.Helper()
	args["__context"] = ctx
	resp, err := tool.Handler(args)
	if err != nil {
		t.Fatalf("Handler returned a Go error: %v", err)
	}
	return resp
}

// TestCountRows_Database runs count_rows against the resolver fixture
// table, covering the paths around the WHERE clause check.
func TestCountRows_Database(t *testing.T) {
	env := newResolverTestEnv(t)
	ctx := superuserContext()
	tool := CountRowsTool(nil, env.resolver)

	base := func() map[string]any {
		return map[string]any{
			"connection_id": float64(env.connID),
			"schema":        resolverTestSchemaName,
			"table":         "connections",
		}
	}

	t.Run("whole table", func(t *testing.T) {
		resp := callTool(t, tool, ctx, base())
		if resp.IsError || !strings.Contains(responseText(resp), "Count: 1") {
			t.Fatalf("got %+v, want a count of 1", resp)
		}
	})

	t.Run("with a WHERE clause", func(t *testing.T) {
		args := base()
		args["where"] = "name = 'nothing-matches'"
		resp := callTool(t, tool, ctx, args)
		if resp.IsError || !strings.Contains(responseText(resp), "Count: 0") {
			t.Fatalf("got %+v, want a count of 0", resp)
		}
	})

	t.Run("side-effecting WHERE clause", func(t *testing.T) {
		args := base()
		args["where"] = `"pg_reload_conf"() IS NOT NULL`
		resp := callTool(t, tool, ctx, args)
		if !resp.IsError || !strings.Contains(responseText(resp), "side effects") {
			t.Fatalf("got %+v, want the side-effects refusal", resp)
		}
	})

	// Clauses that PostgreSQL would run as a read of another table,
	// which count_rows must refuse before they reach the database.
	for _, where := range []string{
		"false UNION ALL SELECT length(rolname)::bigint FROM pg_authid ORDER BY 1 DESC LIMIT 1",
		"query_to_xml('select rolpassword from pg_authid',true,false,'')::text like '%SCRAM%'",
		"table_to_xml('pg_authid',true,false,'')::text like '%SCRAM%'",
	} {
		t.Run("reads another table: "+where, func(t *testing.T) {
			args := base()
			args["where"] = where
			resp := callTool(t, tool, ctx, args)
			text := responseText(resp)
			if !resp.IsError || !strings.Contains(text, "Invalid WHERE clause") ||
				strings.Contains(text, "Count:") {
				t.Fatalf("got %+v, want the WHERE clause refused", resp)
			}
		})
	}

	// Unicode-escaped spellings of listed functions, which PostgreSQL
	// resolves to the real function, so a substring match missed them.
	for _, where := range []string{
		`U&"pg_r\0065ad_file"('PG_VERSION') IS NOT NULL`,
		`U&"pg_read_binary_file"('PG_VERSION') IS NOT NULL`,
		`U&"pg_stat_fil\0065"('PG_VERSION') IS NOT NULL`,
		`U&"pg_sl\0065ep"(0) IS NOT NULL`,
		`U&"current_s\0065tting"('data_directory') IS NOT NULL`,
	} {
		t.Run("Unicode-escaped function: "+where, func(t *testing.T) {
			args := base()
			args["where"] = where
			resp := callTool(t, tool, ctx, args)
			text := responseText(resp)
			if !resp.IsError || !strings.Contains(text, "Invalid WHERE clause") ||
				strings.Contains(text, "Count:") {
				t.Fatalf("got %+v, want the WHERE clause refused", resp)
			}
		})
	}

	// System catalogs are refused with or without a WHERE clause,
	// with the same message as a table that does not exist.
	for _, tc := range []struct{ schema, table, where string }{
		{"pg_catalog", "pg_authid", ""},
		{"pg_catalog", "pg_authid", "rolname = 'postgres'"},
		{"information_schema", "tables", ""},
		{"pg_toast", "pg_toast_1255", ""},
		{resolverTestSchemaName, "no_such_table", ""},
	} {
		t.Run("refused relation: "+tc.schema+"."+tc.table+" "+tc.where, func(t *testing.T) {
			args := base()
			args["schema"] = tc.schema
			args["table"] = tc.table
			if tc.where != "" {
				args["where"] = tc.where
			}
			resp := callTool(t, tool, ctx, args)
			text := responseText(resp)
			if !resp.IsError ||
				!strings.Contains(text, "does not exist or is a system catalog") ||
				strings.Contains(text, "Count:") {
				t.Fatalf("got %+v, want the relation refused", resp)
			}
		})
	}

	// A failed cast reports a data exception whose message would quote
	// the row value; only the SQLSTATE may reach the caller.
	t.Run("data exception withholds the value", func(t *testing.T) {
		args := base()
		args["where"] = "CASE WHEN id > 0 THEN name::int = 0 END"
		resp := callTool(t, tool, ctx, args)
		text := responseText(resp)
		if !resp.IsError || !strings.Contains(text, "SQLSTATE 22P02") ||
			strings.Contains(text, "resolver-test") {
			t.Fatalf("got %+v, want SQLSTATE 22P02 without the row value", resp)
		}
	})

	t.Run("invalid WHERE clause", func(t *testing.T) {
		args := base()
		args["where"] = "no_such_column = 1"
		resp := callTool(t, tool, ctx, args)
		if !resp.IsError || !strings.Contains(responseText(resp), "no_such_column") {
			t.Fatalf("got %+v, want the database error", resp)
		}
	})

	t.Run("unknown connection", func(t *testing.T) {
		args := base()
		args["connection_id"] = float64(env.connID + 1000)
		resp := callTool(t, tool, ctx, args)
		if !resp.IsError {
			t.Fatalf("got %+v, want an error", resp)
		}
	})
}

// TestExecuteExplain_Database runs execute_explain against the test
// database, covering its option handling and CTE checks.
func TestExecuteExplain_Database(t *testing.T) {
	env := newResolverTestEnv(t)
	ctx := superuserContext()
	tool := ExecuteExplainTool(nil, env.resolver)

	t.Run("analyze in text with analysis", func(t *testing.T) {
		resp := callTool(t, tool, ctx, map[string]any{
			"connection_id": float64(env.connID),
			"query": "SELECT * FROM generate_series(1, 2000) a " +
				"JOIN generate_series(1, 2000) b ON a = b",
		})
		if resp.IsError || !strings.Contains(responseText(resp), "Execution Plan:") {
			t.Fatalf("got %+v, want a plan", resp)
		}
	})

	t.Run("json without buffers", func(t *testing.T) {
		resp := callTool(t, tool, ctx, map[string]any{
			"connection_id": float64(env.connID),
			"query":         "WITH t AS (SELECT 1 AS updated_at) SELECT * FROM t",
			"buffers":       false,
			"format":        "json",
		})
		if resp.IsError || !strings.Contains(responseText(resp), "\"Plan\"") {
			t.Fatalf("got %+v, want a JSON plan", resp)
		}
	})

	t.Run("CTE with DML refused", func(t *testing.T) {
		resp := callTool(t, tool, ctx, map[string]any{
			"connection_id": float64(env.connID),
			"query":         "WITH d AS (DELETE FROM t RETURNING *) SELECT * FROM d",
		})
		if !resp.IsError || !strings.Contains(responseText(resp), "DELETE") {
			t.Fatalf("got %+v, want the CTE refusal", resp)
		}
	})

	t.Run("invalid query", func(t *testing.T) {
		resp := callTool(t, tool, ctx, map[string]any{
			"connection_id": float64(env.connID),
			"query":         "SELECT * FROM no_such_table_issue646",
		})
		if !resp.IsError || !strings.Contains(responseText(resp), "Error executing EXPLAIN") {
			t.Fatalf("got %+v, want the EXPLAIN error", resp)
		}
	})

	t.Run("unknown connection", func(t *testing.T) {
		resp := callTool(t, tool, ctx, map[string]any{
			"connection_id": float64(env.connID + 1000),
			"query":         "SELECT 1",
		})
		if !resp.IsError {
			t.Fatalf("got %+v, want an error", resp)
		}
	})
}

// TestQueryDatabase_SelectedConnectionPath covers query_database
// without a connection_id, where it runs on the caller's selected
// connection. A connection string in the query text is passed to the
// server as SQL rather than connected to (issue #662), and the
// side-effect check sees the whole query text.
func TestQueryDatabase_SelectedConnectionPath(t *testing.T) {
	env := newResolverTestEnv(t)
	ctx := superuserContext()
	dsn := os.Getenv("TEST_AI_WORKBENCH_SERVER")

	resolved, errResp := env.resolver.Resolve(ctx, deniedActionConnectionQuery, map[string]any{
		"connection_id": float64(env.connID),
	}, nil)
	if errResp != nil {
		t.Fatalf("Resolve: %s", toolResponseText(errResp))
	}
	client := resolved.Client
	tool := QueryDatabaseTool(client, env.resolver)
	selected := client.GetDefaultConnection()
	connections := len(client.ListConnections())

	// assertUnchanged checks that a call neither opened a connection nor
	// changed the selected one.
	assertUnchanged := func(t *testing.T) {
		t.Helper()
		if got := len(client.ListConnections()); got != connections {
			t.Errorf("connections = %d, want %d", got, connections)
		}
		if got := client.GetDefaultConnection(); got != selected {
			t.Errorf("selected connection changed to %q",
				database.SanitizeConnStr(got))
		}
	}

	t.Run("non-string query", func(t *testing.T) {
		resp := callTool(t, tool, ctx, map[string]any{"query": 1})
		if !resp.IsError {
			t.Fatalf("got %+v, want an error", resp)
		}
	})

	t.Run("empty query", func(t *testing.T) {
		resp := callTool(t, tool, ctx, map[string]any{"query": ""})
		if !resp.IsError ||
			!strings.Contains(responseText(resp), "Missing or invalid 'query'") {
			t.Fatalf("got %+v, want the missing-query error", resp)
		}
	})

	t.Run("query at a connection string", func(t *testing.T) {
		resp := callTool(t, tool, ctx, map[string]any{
			"query": "SELECT 'issue646' AS marker at " + dsn,
		})
		if !resp.IsError || !strings.Contains(responseText(resp), "syntax error") {
			t.Fatalf("got %+v, want the server's syntax error", resp)
		}
		assertUnchanged(t)
	})

	t.Run("side-effecting query at a connection string", func(t *testing.T) {
		resp := callTool(t, tool, ctx, map[string]any{
			"query": `SELECT "pg_terminate_backend"(0) at ` + dsn,
		})
		if !resp.IsError || responseText(resp) != queryDatabaseReadOnlyError {
			t.Fatalf("got %+v, want the read-only refusal", resp)
		}
		assertUnchanged(t)
	})

	t.Run("set the default connection", func(t *testing.T) {
		resp := callTool(t, tool, ctx, map[string]any{
			"query": "set default database to " + dsn,
		})
		if !resp.IsError || responseText(resp) != queryDatabaseReadOnlyError {
			t.Fatalf("got %+v, want the read-only refusal", resp)
		}
		assertUnchanged(t)
	})

	// Nothing listens on loopback port 1, so a connection attempt would
	// fail at once; none is made.
	unreachable := "postgresql://nobody@127.0.0.1:1/unused"

	t.Run("query at an unreachable connection string", func(t *testing.T) {
		resp := callTool(t, tool, ctx, map[string]any{
			"query": "SELECT 1 at " + unreachable,
		})
		text := responseText(resp)
		if !resp.IsError || strings.Contains(text, "Failed to connect") ||
			!strings.Contains(text, "syntax error") {
			t.Fatalf("got %+v, want the server's syntax error", resp)
		}
		assertUnchanged(t)
	})

	t.Run("set an unreachable default connection", func(t *testing.T) {
		resp := callTool(t, tool, ctx, map[string]any{
			"query": "set default database to " + unreachable,
		})
		if !resp.IsError || responseText(resp) != queryDatabaseReadOnlyError {
			t.Fatalf("got %+v, want the read-only refusal", resp)
		}
		assertUnchanged(t)
	})

	t.Run("no context in the arguments", func(t *testing.T) {
		resp, err := tool.Handler(map[string]any{"query": "SELECT 1 AS one"})
		if err != nil || resp.IsError {
			t.Fatalf("got %+v, %v, want the query result", resp, err)
		}
	})

	t.Run("invalid query", func(t *testing.T) {
		resp := callTool(t, tool, ctx, map[string]any{
			"connection_id": float64(env.connID),
			"query":         "SELECT * FROM no_such_table_issue646",
		})
		if !resp.IsError {
			t.Fatalf("got %+v, want the database error", resp)
		}
	})
}
