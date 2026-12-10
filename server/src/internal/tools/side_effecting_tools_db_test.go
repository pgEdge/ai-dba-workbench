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
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pgedge/ai-workbench/server/internal/database"
	"github.com/pgedge/ai-workbench/server/internal/mcp"
)

// radixIntegerMinVersionNum is the server_version_num of the first
// release to accept hexadecimal, octal and binary integer literals.
const radixIntegerMinVersionNum = 160000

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
	// which count_rows must refuse before they reach the database. The
	// cast of a scalar subquery would otherwise return the value it
	// read in the failed cast's error message.
	for _, where := range []string{
		"(SELECT rolpassword FROM pg_authid LIMIT 1)::int = 1",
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
				strings.Contains(text, "Count:") || strings.Contains(text, "SCRAM") ||
				strings.Contains(text, "SQLSTATE") {
				t.Fatalf("got %+v, want the WHERE clause refused", resp)
			}
		})
	}

	// Filters a caller needs, which must reach the database and count.
	for _, where := range []string{
		"CAST(port AS numeric(10,2)) > 1",
		"name::varchar(20) = 'resolver-test'",
		"id IN (1,2) OR id > 0",
		"id = ANY (ARRAY[1,2]) OR id > 0",
		"NOT (is_monitored AND is_shared)",
		"lower(name) LIKE 'resolver%'",
		"date_trunc('day', updated_at) > '2000-01-01'",
		"coalesce(hostaddr, '') = ''",
		"EXTRACT(year FROM updated_at) > 2000",
		`('{"k":"' || name || '"}')::jsonb ->> 'k' = 'resolver-test'`,
		"updated_at > now() - interval '1 day'",
		"connections.id > 0 AND " + resolverTestSchemaName + ".connections.id > 0",
		"to_tsvector('simple', name) @@ plainto_tsquery('simple', 'resolver') AND " +
			"to_tsvector('simple', name) @@ websearch_to_tsquery('simple', 'test')",
		"port <@ int4range(1, 65536) AND updated_at <@ tstzrange(null, null)",
		"date(updated_at) <= current_date + 1 AND timezone('UTC', updated_at) IS NOT NULL",
		"host('10.0.0.1/8'::inet) = '10.0.0.1' AND masklen('10.0.0.1/8'::inet) = 8",
		`name COLLATE "C" = 'resolver-test' AND name COLLATE pg_catalog."default" LIKE ('resolver' || '%')`,
		"'1 s'::interval second(3) > '0 s' AND updated_at > date '2000-01-01'",
		"'{1}'::_int4 = '{1}'::int[] AND ('{' || name || '}')::text[] IS NOT NULL AND port::int8 > 0",
	} {
		t.Run("allowed filter: "+where, func(t *testing.T) {
			args := base()
			args["where"] = where
			resp := callTool(t, tool, ctx, args)
			if resp.IsError || !strings.Contains(responseText(resp), "Count: 1") {
				t.Fatalf("got %+v, want a count of 1", resp)
			}
		})
	}

	// Hexadecimal, octal and binary integers are PostgreSQL 16 syntax.
	// Older servers read 0x1F as 0 followed by the name x1F, so the
	// filter must fail there rather than count.
	t.Run("allowed filter: radix integers", func(t *testing.T) {
		var versionNum int
		if err := env.pool.QueryRow(context.Background(),
			"SELECT current_setting('server_version_num')::int").
			Scan(&versionNum); err != nil {
			t.Fatalf("failed to read the server version: %v", err)
		}
		args := base()
		args["where"] = "port > 0x1F AND id >= 0b1 AND port > 0o17"
		resp := callTool(t, tool, ctx, args)
		text := responseText(resp)
		if versionNum >= radixIntegerMinVersionNum {
			if resp.IsError || !strings.Contains(text, "Count: 1") {
				t.Fatalf("got %+v, want a count of 1", resp)
			}
			return
		}
		if !resp.IsError || strings.Contains(text, "Count:") {
			t.Fatalf("got %+v, want an error on a server before PostgreSQL 16", resp)
		}
	})

	// Catalog readers, which PostgreSQL would run for any role, so
	// count_rows must refuse them before they reach the database.
	for _, where := range []string{
		"pg_get_functiondef('pg_catalog.lower(text)'::regprocedure) LIKE '%'",
		"pg_get_functiondef(1) IS NULL",
		"obj_description(1) IS NULL",
		"regclass 'pg_authid' IS NOT NULL",
		"'pg_authid'::regclass IS NOT NULL",
		"(name).pg_read_file IS NOT NULL",
		"'{1260}'::_regclass::text LIKE '{pg%'",
		"'{10}'::_regrole::text LIKE '{p%'",
		"CAST('{10}' AS pg_catalog._regrole)::text LIKE '{p%'",
		`'{1260}'::"_regclass"::text LIKE '{pg%'`,
		"NULL::pg_authid IS NULL",
		"lpad(name, 100000000) IS NULL",
	} {
		t.Run("reads the catalogs: "+where, func(t *testing.T) {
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

	// PostgreSQL reads connections.row_to_json as row_to_json(connections),
	// which only the table's columns tell from a column.
	t.Run("field-selected function of the table", func(t *testing.T) {
		args := base()
		args["where"] = "connections.row_to_json IS NOT NULL"
		resp := callTool(t, tool, ctx, args)
		text := responseText(resp)
		if !resp.IsError || !strings.Contains(text, "not a column of the named table") ||
			strings.Contains(text, "Count:") {
			t.Fatalf("got %+v, want the qualified name refused", resp)
		}
	})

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
				!strings.Contains(text, "does not exist or is a system or extension relation") ||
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

	// A value converted to tsquery raises a syntax error (SQLSTATE
	// 42601) whose message quotes it, so no server message may reach
	// the caller whatever its class.
	t.Run("syntax error withholds the value", func(t *testing.T) {
		args := base()
		args["where"] = "(name || '&')::tsquery IS NULL"
		resp := callTool(t, tool, ctx, args)
		text := queryErrorText(responseText(resp))
		if !resp.IsError || !strings.Contains(text, "SQLSTATE 42601") ||
			strings.Contains(text, "resolver") || strings.Contains(text, "tsquery") {
			t.Fatalf("got %+v, want SQLSTATE 42601 without the row value", resp)
		}
	})

	// The server's message and detail for a failed cast quote the row
	// value, so count_rows replies with the SQLSTATE alone. This runs
	// each condition directly to learn the exact message and detail the
	// server raises, so that a change routing count_rows through
	// safeToolQueryError, which returns both, fails here.
	// The jsonb cast's detail names the token it could not read, which
	// is part of the row value.
	for _, tc := range []struct {
		where, code string
		wantDetail  bool
	}{
		{"name::int = 0", "22P02", false},
		{`('{"a":' || name || '}')::jsonb IS NULL`, "22P02", true},
	} {
		t.Run("server message and detail withheld: "+tc.where, func(t *testing.T) {
			var count int64
			err := env.pool.QueryRow(ctx, "SELECT count(*) FROM "+resolverTestSchemaName+
				".connections WHERE "+tc.where).Scan(&count)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != tc.code || pgErr.Message == "" ||
				(tc.wantDetail && pgErr.Detail == "") {
				t.Fatalf("direct query: got %v, want a server error with SQLSTATE %s", err, tc.code)
			}

			args := base()
			args["where"] = tc.where
			resp := callTool(t, tool, ctx, args)
			text := queryErrorText(responseText(resp))
			want := "the query failed (SQLSTATE " + tc.code + "); the server's message " +
				"is withheld because it can quote table values"
			if !resp.IsError || !strings.HasPrefix(text, want) {
				t.Fatalf("got %q, want it to start with %q", text, want)
			}
			for _, leaked := range []string{pgErr.Message, pgErr.Detail, "resolver-test"} {
				if leaked != "" && strings.Contains(text, leaked) {
					t.Errorf("reply %q carries the server's text %q", text, leaked)
				}
			}
		})
	}

	t.Run("unknown column", func(t *testing.T) {
		args := base()
		args["where"] = "no_such_column = 1"
		resp := callTool(t, tool, ctx, args)
		text := queryErrorText(responseText(resp))
		if !resp.IsError || !strings.Contains(text, "SQLSTATE 42703") ||
			!strings.Contains(text, "a column named in the where clause does not exist") ||
			strings.Contains(text, "no_such_column") {
			t.Fatalf("got %+v, want SQLSTATE 42703 and the fixed hint", resp)
		}
	})

	t.Run("extension relations", func(t *testing.T) {
		testCountRowsExtensionRelations(t, env, tool, ctx)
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

// queryErrorText returns the part of a count_rows error response after
// the query it echoes, which quotes the caller's own WHERE clause.
func queryErrorText(text string) string {
	if _, after, ok := strings.Cut(text, "\n\nError: "); ok {
		return after
	}
	return text
}

// testCountRowsExtensionRelations checks that count_rows refuses a view
// pg_buffercache owns and a table in a schema the extension owns, whilst
// still counting the fixture table. It creates the extension in the
// fixture schema when no other copy exists, and skips when the server
// does not ship it.
func testCountRowsExtensionRelations(t *testing.T, env *resolverTestEnv,
	tool Tool, ctx context.Context) {
	t.Helper()
	bg := context.Background()

	var extSchema string
	err := env.pool.QueryRow(bg, `SELECT n.nspname FROM pg_catalog.pg_extension e
        JOIN pg_catalog.pg_namespace n ON n.oid = e.extnamespace
        WHERE e.extname = 'pg_buffercache'`).Scan(&extSchema)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if _, err := env.pool.Exec(bg,
			"CREATE EXTENSION pg_buffercache SCHEMA "+resolverTestSchemaName); err != nil {
			t.Skipf("pg_buffercache is not available: %v", err)
		}
		extSchema = resolverTestSchemaName
		// Dropping the fixture schema drops the extension with it.
		t.Cleanup(func() {
			_, _ = env.pool.Exec(context.Background(),
				"DROP EXTENSION IF EXISTS pg_buffercache CASCADE")
		})
	case err != nil:
		t.Fatalf("failed to look up pg_buffercache: %v", err)
	}

	count := func(schema, table string) string {
		return responseText(callTool(t, tool, ctx, map[string]any{
			"connection_id": float64(env.connID),
			"schema":        schema,
			"table":         table,
		}))
	}
	const refused = "does not exist or is a system or extension relation"

	if text := count(extSchema, "pg_buffercache"); !strings.Contains(text, refused) ||
		strings.Contains(text, "Count:") {
		t.Errorf("pg_buffercache view: got %q, want it refused", text)
	}
	if text := count(resolverTestSchemaName, "connections"); !strings.Contains(text, "Count: 1") {
		t.Errorf("fixture table beside the extension: got %q, want a count of 1", text)
	}

	// A schema that is a member of the extension makes every relation
	// in it refused, including one the extension did not create. Only
	// an extension this test created may be altered.
	if extSchema != resolverTestSchemaName {
		return
	}
	const ownedSchema = resolverTestSchemaName + "_ext"
	if _, err := env.pool.Exec(bg, "CREATE SCHEMA "+ownedSchema+
		"; CREATE TABLE "+ownedSchema+".plain (id int)"+
		"; ALTER EXTENSION pg_buffercache ADD SCHEMA "+ownedSchema); err != nil {
		t.Fatalf("failed to create an extension-owned schema: %v", err)
	}
	t.Cleanup(func() {
		_, _ = env.pool.Exec(context.Background(),
			"ALTER EXTENSION pg_buffercache DROP SCHEMA "+ownedSchema)
		_, _ = env.pool.Exec(context.Background(),
			"DROP SCHEMA IF EXISTS "+ownedSchema+" CASCADE")
	})
	if text := count(ownedSchema, "plain"); !strings.Contains(text, refused) ||
		strings.Contains(text, "Count:") {
		t.Errorf("table in an extension-owned schema: got %q, want it refused", text)
	}
}
