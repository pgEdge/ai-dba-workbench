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
	"fmt"
	"strings"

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
- Returns a single integer count - minimal token usage
</important>`,
			CompactDescription: `Get the row count of a table with an optional WHERE filter, which must be a simple predicate over that table's columns (no subqueries, set operations or table-reading functions; use query_database for those). Specify connection_id to target a database; use list_connections to discover IDs. Returns a single integer.`,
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
						"description": "Name of the table to count rows from",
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

			var count int64
			err := rot.Tx.QueryRow(ctx, sqlQuery).Scan(&count)
			if err != nil {
				return mcp.NewToolError(fmt.Sprintf("SQL Query:\n%s\n\nError: %v", sqlQuery, err))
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

// validateWhereClause checks that a WHERE clause is a simple predicate
// over the table count_rows names. It blocks patterns that could be used
// for denial of service or file access, calls to side-effecting
// functions, and anything that reads beyond the named table: subqueries,
// set operations, clauses that change the query's shape and functions
// that run a query given as text or dump a relation. The query already
// runs in a read-only transaction, which stops none of these.
func validateWhereClause(clause string) error {
	lower := strings.ToLower(clause)

	// Dangerous patterns that could enable attacks even in read-only mode
	dangerousPatterns := []struct {
		pattern string
		reason  string
	}{
		{"pg_sleep", "time-based denial of service"},
		{"pg_cancel_backend", "can cancel other queries"},
		{"pg_terminate_backend", "can terminate connections"},
		{"dblink", "can connect to external databases"},
		{"copy ", "file system access"},
		{"copy(", "file system access"},
		{"chr(", "character obfuscation"},
		{"convert_from(", "character obfuscation"},
		{"lo_import", "large object file import"},
		{"lo_export", "large object file export"},
		{"pg_read_file", "file system read access"},
		{"pg_read_binary_file", "file system read access"},
		{"pg_ls_dir", "directory listing"},
		{"pg_stat_file", "file system stat access"},
		{"generate_series", "denial of service via large result sets"},
		{"pg_advisory_lock", "lock contention"},
		{"current_setting", "configuration disclosure"},
	}

	for _, dp := range dangerousPatterns {
		if strings.Contains(lower, dp.pattern) {
			return fmt.Errorf("WHERE clause contains disallowed pattern '%s' (%s)", dp.pattern, dp.reason)
		}
	}

	// Block statement terminators and comment markers that could enable injection
	// Note: Single statements without these are allowed for legitimate filtering
	injectionPatterns := []struct {
		pattern string
		reason  string
	}{
		{";", "multiple statements not allowed"},
		{"--", "SQL comments not allowed"},
		{"/*", "SQL block comments not allowed"},
	}

	for _, ip := range injectionPatterns {
		if strings.Contains(clause, ip.pattern) {
			return fmt.Errorf("WHERE clause contains disallowed pattern '%s' (%s)", ip.pattern, ip.reason)
		}
	}

	// The substring list above misses quoted, escaped and unlisted
	// spellings, and a read-only transaction does not stop a
	// side-effecting function, so check for such calls as the query
	// endpoint does (issue #646).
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
