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
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// relationCreatingStatements are statements that create a relation
// inside the transaction they run in, keyed by the relation each
// creates.
var relationCreatingStatements = map[string]string{
	"zz_ro_ctas": "EXPLAIN ANALYZE CREATE TABLE zz_ro_ctas AS SELECT 1 AS a",
	"zz_ro_into": "EXPLAIN ANALYZE SELECT 1 AS a INTO zz_ro_into",
	"zz_ro_mv":   "EXPLAIN ANALYZE CREATE MATERIALIZED VIEW zz_ro_mv AS SELECT 1 AS a",
}

// requireNoRelation fails the test when name exists, and drops whatever
// relation of that name a failure left behind.
func requireNoRelation(t *testing.T, pool *pgxpool.Pool, name string) {
	t.Helper()
	ctx := context.Background()
	var kind *string
	err := pool.QueryRow(ctx,
		"SELECT relkind::text FROM pg_class WHERE oid = to_regclass($1)",
		name).Scan(&kind)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return
	case err != nil:
		t.Fatalf("checking relation %s: %v", name, err)
	default:
		t.Errorf("relation %s (relkind %s) outlived the read-only transaction", name, *kind)
		for _, drop := range []string{"DROP MATERIALIZED VIEW IF EXISTS ", "DROP TABLE IF EXISTS "} {
			if _, err := pool.Exec(ctx, drop+name); err == nil {
				break
			}
		}
	}
}

// requireAborted fails the test unless the transaction with ID xid
// ended in a rollback.
func requireAborted(t *testing.T, pool *pgxpool.Pool, xid string) {
	t.Helper()
	var status string
	if err := pool.QueryRow(context.Background(),
		"SELECT pg_xact_status($1::xid8)", xid).Scan(&status); err != nil {
		t.Fatalf("pg_xact_status(%s): %v", xid, err)
	}
	if status != "aborted" {
		t.Errorf("transaction %s is %q, want aborted", xid, status)
	}
}

// TestBeginReadOnlyTxRollsBackIntegration runs each relation-creating
// statement inside BeginReadOnlyTx, which all five read-only tools use
// for their SQL, and checks that the transaction ends in a rollback
// and nothing created in it outlives it.
func TestBeginReadOnlyTxRollsBackIntegration(t *testing.T) {
	pool := newHelperTestPool(t)
	ctx := context.Background()

	for name, stmt := range relationCreatingStatements {
		t.Run(name, func(t *testing.T) {
			requireNoRelation(t, pool, name)
			rot, errResp, cleanup := BeginReadOnlyTx(ctx, pool)
			if errResp != nil {
				t.Fatalf("BeginReadOnlyTx: %v", errResp.Content)
			}
			var xid string
			if err := rot.Tx.QueryRow(ctx,
				"SELECT pg_current_xact_id()::text").Scan(&xid); err != nil {
				cleanup()
				t.Fatalf("pg_current_xact_id: %v", err)
			}
			rows, err := rot.Tx.Query(ctx, stmt)
			if err != nil {
				cleanup()
				t.Fatalf("%s: %v", stmt, err)
			}
			for rows.Next() {
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				cleanup()
				t.Fatalf("%s: %v", stmt, err)
			}
			var inTx bool
			if err := rot.Tx.QueryRow(ctx,
				"SELECT to_regclass($1) IS NOT NULL", name).Scan(&inTx); err != nil || !inTx {
				cleanup()
				t.Fatalf("%s did not create %s inside the transaction (%v)", stmt, name, err)
			}
			cleanup()
			requireAborted(t, pool, xid)
			requireNoRelation(t, pool, name)
		})
	}
}

// TestReadOnlyToolsLeaveNothingBehindIntegration runs relation-creating
// statements through the tool handlers on a real connection and checks
// that no relation exists after each call.
func TestReadOnlyToolsLeaveNothingBehindIntegration(t *testing.T) {
	client, _ := newQueryDatabaseTestClient(t, true)
	pool := newHelperTestPool(t)

	for _, tc := range []struct {
		tool     Tool
		args     map[string]any
		relation string
	}{
		{QueryDatabaseTool(client, nil),
			map[string]any{"query": relationCreatingStatements["zz_ro_ctas"]}, "zz_ro_ctas"},
		{QueryDatabaseTool(client, nil),
			map[string]any{"query": relationCreatingStatements["zz_ro_into"]}, "zz_ro_into"},
		{QueryDatabaseTool(client, nil),
			map[string]any{"query": relationCreatingStatements["zz_ro_mv"]}, "zz_ro_mv"},
		{ExecuteExplainTool(client, nil),
			map[string]any{"query": "SELECT 1 AS a INTO zz_ro_into"}, "zz_ro_into"},
		{TestQueryTool(client, nil),
			map[string]any{"query": "CREATE TABLE zz_ro_ctas AS SELECT 1 AS a"}, "zz_ro_ctas"},
	} {
		t.Run(tc.tool.Definition.Name+": "+tc.args["query"].(string), func(t *testing.T) {
			requireNoRelation(t, pool, tc.relation)
			tc.args["__context"] = context.Background()
			resp, err := tc.tool.Handler(tc.args)
			if err != nil {
				t.Fatalf("handler returned error: %v", err)
			}
			if resp.IsError {
				t.Fatalf("unexpected error response: %q", resp.Content[0].Text)
			}
			requireNoRelation(t, pool, tc.relation)
		})
	}

}

// TestQueryDatastoreRollsBackIntegration checks that query_datastore
// ends its transaction with a rollback and never commits.
func TestQueryDatastoreRollsBackIntegration(t *testing.T) {
	newDatastoreFixture(t)
	tracer := &txRollbackTracer{}
	pool, closePool := newTracedToolsPool(t, tracer)
	defer closePool()

	text, isErr := call(t, QueryDatastoreTool(pool, nil, nil, nil), superuserContext(),
		map[string]any{"source": "connections"})
	if isErr || !strings.Contains(text, "Results (0 rows)") {
		t.Fatalf("query_datastore: %s", text)
	}
	tracer.mu.Lock()
	defer tracer.mu.Unlock()
	if tracer.rollbacks != 1 || tracer.commits != 0 {
		t.Errorf("rollbacks = %d, commits = %d; want one rollback and no commit",
			tracer.rollbacks, tracer.commits)
	}
}

// TestReadOnlyToolsStillReadIntegration checks that SELECT, EXPLAIN and
// EXPLAIN ANALYZE SELECT still return their usual results now that the
// transaction ends with a rollback.
func TestReadOnlyToolsStillReadIntegration(t *testing.T) {
	client, connStr := newQueryDatabaseTestClient(t, true)
	ctx := context.Background()

	run := func(t *testing.T, tool Tool, args map[string]any) string {
		t.Helper()
		args["__context"] = ctx
		resp, err := tool.Handler(args)
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
		if resp.IsError {
			t.Fatalf("unexpected error response: %q", resp.Content[0].Text)
		}
		return resp.Content[0].Text
	}

	queryDatabase := QueryDatabaseTool(client, nil)
	executeExplain := ExecuteExplainTool(client, nil)

	t.Run("query_database SELECT", func(t *testing.T) {
		text := run(t, queryDatabase, map[string]any{
			"query": "SELECT g AS n FROM generate_series(1, 3) AS g ORDER BY g",
		})
		if !strings.Contains(text, "Result: rows 1-3; no more rows.") ||
			!strings.Contains(text, "Results:\nn\n1\n2\n3") {
			t.Errorf("unexpected result: %q", text)
		}
	})

	t.Run("query_database EXPLAIN", func(t *testing.T) {
		text := run(t, queryDatabase, map[string]any{"query": "EXPLAIN SELECT 1"})
		if !strings.Contains(text, "Result  (cost=") || strings.Contains(text, "actual") {
			t.Errorf("expected a plan without run-time figures, got %q", text)
		}
	})

	t.Run("query_database EXPLAIN ANALYZE", func(t *testing.T) {
		text := run(t, queryDatabase, map[string]any{"query": "EXPLAIN ANALYZE SELECT 1"})
		if !strings.Contains(text, "actual") {
			t.Errorf("expected run-time figures, got %q", text)
		}
	})

	t.Run("execute_explain plan only", func(t *testing.T) {
		text := run(t, executeExplain, map[string]any{"query": "SELECT 1", "analyze": false})
		if !strings.Contains(text, "Result") || strings.Contains(text, "actual") {
			t.Errorf("expected a plan without run-time figures, got %q", text)
		}
	})

	t.Run("execute_explain analyze", func(t *testing.T) {
		text := run(t, executeExplain, map[string]any{"query": "SELECT 1"})
		if !strings.Contains(text, "actual") {
			t.Errorf("expected run-time figures, got %q", text)
		}
	})

	t.Run("count_rows", func(t *testing.T) {
		// count_rows refuses system catalogs, so count a table of this
		// test's own, in a schema unique to the run.
		schema := fmt.Sprintf("zz_ro_count_%d", time.Now().UnixNano())
		conn, err := pgx.Connect(ctx, connStr)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		defer conn.Close(ctx)
		if _, err := conn.Exec(ctx, "CREATE SCHEMA "+schema+
			"; CREATE TABLE "+schema+".methods (name text)"+
			"; INSERT INTO "+schema+".methods VALUES ('btree'), ('hash')"); err != nil {
			t.Fatalf("create fixture: %v", err)
		}
		defer func() {
			if _, err := conn.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
				t.Errorf("drop fixture: %v", err)
			}
		}()

		text := run(t, CountRowsTool(client, nil), map[string]any{
			"schema": schema, "table": "methods", "where": "name = 'btree'",
		})
		if !strings.HasSuffix(text, "Count: 1") {
			t.Errorf("unexpected result: %q", text)
		}
	})

	t.Run("test_query", func(t *testing.T) {
		text := run(t, TestQueryTool(client, nil), map[string]any{"query": "SELECT 1"})
		if !strings.Contains(strings.ToLower(text), "valid") {
			t.Errorf("unexpected result: %q", text)
		}
	})
}
