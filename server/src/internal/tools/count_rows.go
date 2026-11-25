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

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pgedge/ai-workbench/server/internal/database"
	"github.com/pgedge/ai-workbench/server/internal/logging"
	"github.com/pgedge/ai-workbench/server/internal/mcp"
	"github.com/pgedge/ai-workbench/server/internal/sqllex"
)

// CountRowsTool creates the count_rows tool for lightweight row counting
func CountRowsTool(dbClient *database.Client, resolver *ConnectionResolver) Tool {
	return Tool{
		Definition: mcp.Tool{
			Name: "count_rows",
			Description: `Get the row count of a table with optional filtering.

<database_context>
Specify connection_id to target a particular monitored database.
Use list_connections to discover available connection IDs and
their default databases. Optionally provide database_name to
override the default database for the connection. If
connection_id is omitted, the tool uses the currently selected
connection.
</database_context>

<usecase>
Use count_rows to efficiently determine data volume:
- Check total row count before querying large tables
- Verify filter conditions match expected number of rows
- Plan query strategies based on data size
- Validate data existence without fetching rows
</usecase>

<examples>
✓ count_rows(table="orders") → Total orders in database
✓ count_rows(table="orders", schema="sales") → Orders in sales schema
✓ count_rows(table="orders", where="status = 'pending'") → Pending orders only
✓ count_rows(table="users", where="created_at > '2024-01-01'") → Recent users
</examples>

<important>
- Much more efficient than SELECT * with LIMIT for checking data volume
- Use this before query_database to plan appropriate LIMIT values
- WHERE clause is optional - omit for total count
- The WHERE clause must be a simple predicate over the named table's
  columns. Subqueries (SELECT, TABLE, EXISTS (...)), set operations
  (UNION, INTERSECT, EXCEPT), clauses such as ORDER BY, GROUP BY or
  LIMIT, and functions that read other tables or run a query given as
  text are rejected. Use query_database for anything more.
- System catalogs (tables in pg_catalog, information_schema, pg_toast
  or any other pg_ schema) are refused, with or without a WHERE clause.
- Returns a single integer count - minimal token usage
</important>`,
			CompactDescription: `Get the row count of a table with an optional WHERE filter, which must be a simple predicate over that table's columns (no subqueries, set operations or table-reading functions; use query_database for those). System catalogs are refused. Specify connection_id to target a database; use list_connections to discover IDs. Returns a single integer.`,
			InputSchema: mcp.InputSchema{
				Type: "object",
				Properties: map[string]any{
					"connection_id": map[string]any{
						"type":        "integer",
						"description": "ID of the monitored database connection to use. Use list_connections to discover available IDs. If omitted, uses the currently selected connection.",
					},
					"database_name": map[string]any{
						"type":        "string",
						"description": "Database name to connect to. If omitted, uses the connection's default database.",
					},
					"table": map[string]any{
						"type":        "string",
						"description": "Name of the table to count rows from. Tables in system schemas (pg_catalog, information_schema, pg_toast and other pg_ schemas) are refused.",
					},
					"schema": map[string]any{
						"type":        "string",
						"description": "Schema name (default: public)",
						"default":     "public",
					},
					"where": map[string]any{
						"type":        "string",
						"description": "Optional WHERE clause condition (without the WHERE keyword), written as a simple predicate over the named table's columns. Subqueries, set operations, trailing clauses such as ORDER BY or LIMIT, and functions that read other tables or run a query given as text are rejected; use query_database for anything more. Example: \"status = 'active' AND created_at > '2024-01-01'\"",
					},
				},
				Required: []string{"table"},
			},
		},
		Handler: func(args map[string]any) (mcp.ToolResponse, error) {
			table, ok := args["table"].(string)
			if !ok || table == "" {
				return mcp.NewToolError("Missing or invalid 'table' parameter")
			}

			// Validate table name to prevent SQL injection
			if err := ValidateIdentifier(table); err != nil {
				return mcp.NewToolError(fmt.Sprintf("Invalid table name: %v", err))
			}

			// Get schema, default to public
			schema := "public"
			if s, ok := args["schema"].(string); ok && s != "" {
				schema = s
			}

			// Validate schema name to prevent SQL injection
			if err := ValidateIdentifier(schema); err != nil {
				return mcp.NewToolError(fmt.Sprintf("Invalid schema name: %v", err))
			}

			// Get optional WHERE clause
			// Note: the WHERE clause is caller-supplied SQL and cannot be
			// parameterized. The table and schema names are validated and
			// quoted, and validateWhereClause restricts the clause to a
			// simple predicate over that table: count_rows is a separate
			// privilege from query_database, so it must not read any
			// other table.
			whereClause := ""
			if w, ok := args["where"].(string); ok && w != "" {
				if err := validateWhereClause(w); err != nil {
					logging.Warn("count_rows_where_rejected",
						"schema", schema,
						"table", table,
						"reason", err.Error(),
					)
					return mcp.NewToolError(fmt.Sprintf("Invalid WHERE clause: %v", err))
				}
				whereClause = w
			}

			// Extract context from args (injected by registry.Execute)
			ctx, ok := args["__context"].(context.Context)
			if !ok {
				ctx = context.Background()
			}

			// Resolve connection (explicit connection_id or fallback)
			resolved, errResp := resolver.Resolve(ctx, deniedActionConnectionQuery, args, dbClient)
			if errResp != nil {
				return *errResp, nil
			}
			pool := resolved.Pool
			connStr := resolved.ConnStr

			// Build the COUNT query with proper quoting
			var sqlQuery string
			if whereClause != "" {
				sqlQuery = fmt.Sprintf(`SELECT COUNT(*) FROM %s.%s WHERE %s`,
					quoteIdentifier(schema),
					quoteIdentifier(table),
					whereClause)
			} else {
				sqlQuery = fmt.Sprintf(`SELECT COUNT(*) FROM %s.%s`,
					quoteIdentifier(schema),
					quoteIdentifier(table))
			}

			// Execute in a read-only transaction with timeout and panic recovery
			rot, txErrResp, cleanup := BeginReadOnlyTx(ctx, pool)
			if txErrResp != nil {
				return *txErrResp, nil
			}
			defer cleanup()

			// The system catalogs hold other roles' data and the
			// server's own state, which a role may read without being
			// allowed query_database, so count_rows never filters them.
			refused, err := isRefusedRelation(ctx, rot.Tx, schema, table)
			if err != nil {
				return mcp.NewToolError(fmt.Sprintf("Error: %s", countRowsQueryError(err)))
			}
			if refused {
				logging.Warn("count_rows_relation_refused",
					"schema", schema,
					"table", table,
				)
				return mcp.NewToolError(fmt.Sprintf(
					"Table %s.%s does not exist or is a system catalog, which count_rows does not count",
					quoteIdentifier(schema), quoteIdentifier(table)))
			}

			var count int64
			err = rot.Tx.QueryRow(ctx, sqlQuery).Scan(&count)
			if err != nil {
				return mcp.NewToolError(fmt.Sprintf("SQL Query:\n%s\n\nError: %s", sqlQuery, countRowsQueryError(err)))
			}

			// Log execution
			logging.Info("count_rows_executed",
				"schema", schema,
				"table", table,
				"has_where", whereClause != "",
				"count", count,
			)

			// Build response
			var sb strings.Builder
			fmt.Fprintf(&sb, "Database: %s\n\n", database.SanitizeConnStr(connStr))
			fmt.Fprintf(&sb, "SQL Query:\n%s\n\n", sqlQuery)
			fmt.Fprintf(&sb, "Count: %d", count)

			return mcp.NewToolSuccess(sb.String())
		},
	}
}

// rowQuerier is the part of a transaction isRefusedRelation needs.
type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// relationNamespaceQuery returns the schema of the relation its
// parameter, a quoted schema.table, resolves to, and no row when it
// resolves to none. to_regclass returns NULL rather than raising an
// error for a missing schema or relation.
const relationNamespaceQuery = `SELECT n.nspname
FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
WHERE c.oid = pg_catalog.to_regclass($1)`

// isRefusedRelation reports whether count_rows must refuse schema.table:
// when it does not exist, or lives in pg_catalog, information_schema or
// any schema whose name starts with pg_ (pg_toast, and the pg_temp_N and
// pg_toast_temp_N schemas). Both cases give the caller the same answer,
// so the refusal says no more about whether a relation exists than the
// error for a missing table always has.
func isRefusedRelation(ctx context.Context, q rowQuerier, schema, table string) (bool, error) {
	var namespace string
	err := q.QueryRow(ctx, relationNamespaceQuery,
		quoteIdentifier(schema)+"."+quoteIdentifier(table)).Scan(&namespace)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return isSystemNamespace(namespace), nil
}

// isSystemNamespace reports whether namespace is a system schema, in
// the sense isRefusedRelation uses. PostgreSQL reserves the pg_ prefix
// for system schemas, so no application schema can be refused by it.
func isSystemNamespace(namespace string) bool {
	return namespace == "pg_catalog" || namespace == "information_schema" ||
		strings.HasPrefix(namespace, "pg_")
}

// countRowsQueryError describes a count_rows query error for the
// caller. A data exception (SQLSTATE class 22), such as a failed cast,
// can quote the value that failed, which may come from a row the
// predicate never matched, so only its SQLSTATE is returned. Other
// server errors give their message and SQLSTATE but never the detail
// field, which can quote row values too. Anything else goes through
// safeToolQueryError, which hides internal errors.
func countRowsQueryError(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		if strings.HasPrefix(pgErr.Code, "22") {
			return fmt.Sprintf("the query failed with a data exception (SQLSTATE %s); "+
				"the server's message is withheld because it can quote table values. "+
				"Check that each literal and cast matches its column's type", pgErr.Code)
		}
		return fmt.Sprintf("%s (SQLSTATE %s)", pgErr.Message, pgErr.Code)
	}
	return safeToolQueryError("", err)
}

// validateWhereClause checks that a WHERE clause is a simple predicate
// over the table count_rows names. It refuses a statement terminator or
// comment outside a literal, calls to side-effecting functions, and
// anything that reads beyond the named table or delays, disrupts or
// obfuscates: subqueries, set operations, clauses that change the
// query's shape, and the functions sqllex.CheckPredicate lists. Every
// check reads code only, so a literal such as '%;%' or '%copy %' and a
// column such as generate_series_id are allowed. The query already runs
// in a read-only transaction, which stops none of these.
func validateWhereClause(clause string) error {
	if err := checkWhereClauseCode(clause); err != nil {
		return err
	}

	// A read-only transaction does not stop a side-effecting function,
	// so check for such calls as the query endpoint does (issue #646).
	if sqllex.CallsSideEffectingFunctionUnderAnyReading(clause) {
		return fmt.Errorf("WHERE clause calls a function with side effects, which is not allowed")
	}

	// count_rows and query_database are separate privileges, so the
	// clause must not read any table but the named one (see
	// sqllex.CheckPredicate).
	if err := sqllex.CheckPredicateUnderAnyReading(clause); err != nil {
		return fmt.Errorf("WHERE clause must be a simple predicate over the named table (use query_database for anything more): %w", err)
	}

	return nil
}

// checkWhereClauseCode refuses a semicolon, line comment or block
// comment outside a literal under either reading of a plain '...'
// literal (see sqllex.StringReadings). A comment is harmless to the
// token checks, which skip it, but nothing a filter needs, so it is
// refused rather than trusted to end where both readings agree.
func checkWhereClauseCode(clause string) error {
	for _, reading := range sqllex.StringReadings {
		for i := 0; i < len(clause); {
			if j := sqllex.SkipNonCode(clause, i, reading); j != i {
				switch {
				case strings.HasPrefix(clause[i:], "--"):
					return fmt.Errorf("WHERE clause contains disallowed pattern '--' (SQL comments not allowed)")
				case strings.HasPrefix(clause[i:], "/*"):
					return fmt.Errorf("WHERE clause contains disallowed pattern '/*' (SQL block comments not allowed)")
				}
				i = j
				continue
			}
			if clause[i] == ';' {
				return fmt.Errorf("WHERE clause contains disallowed pattern ';' (multiple statements not allowed)")
			}
			i++
		}
	}
	return nil
}
