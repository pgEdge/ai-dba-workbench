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
  columns: comparisons, AND/OR/NOT, IN, BETWEEN, LIKE, IS NULL, CASE,
  COLLATE, literals, JSON and array operators, casts to built-in
  scalar types (numeric, text, date/time, boolean, JSON, UUID, network,
  text search, range and bit string types, and their arrays), and a
  fixed set of string, numeric, date/time, network, text search,
  range, array and JSON functions (lower, upper, length, substring,
  trim, regexp_like, abs, round, now, date_trunc, extract, age,
  to_char, coalesce, nullif, host, to_tsvector, int4range,
  array_length, jsonb_typeof, jsonb_path_exists and similar). A
  qualified name must be a column of the named table, qualified with
  that table. Use query_database for anything more, such as
  subqueries, other functions or other types.
- System catalogs (tables in pg_catalog, information_schema, pg_toast
  or any other pg_ schema) and tables or views that belong to an
  extension are refused, with or without a WHERE clause.
- If the query fails, only its SQLSTATE and a general hint are
  returned, never the server's message.
- Returns a single integer count - minimal token usage
</important>`,
			CompactDescription: `Get the row count of a table with an optional WHERE filter, which must be a simple predicate over that table's columns using comparisons, casts to built-in scalar types and common string, numeric, date/time, network, text search, range, array and JSON functions (use query_database for anything more). System catalogs and extension-owned tables are refused. Specify connection_id to target a database; use list_connections to discover IDs. Returns a single integer.`,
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
						"description": "Name of the table to count rows from. Tables in system schemas (pg_catalog, information_schema, pg_toast and other pg_ schemas) and tables or views that belong to an extension are refused.",
					},
					"schema": map[string]any{
						"type":        "string",
						"description": "Schema name (default: public)",
						"default":     "public",
					},
					"where": map[string]any{
						"type":        "string",
						"description": "Optional WHERE clause condition (without the WHERE keyword), written as a simple predicate over the named table's columns: comparisons, AND/OR/NOT, IN, BETWEEN, LIKE, IS NULL, CASE, COLLATE, casts to built-in scalar types, and common string, numeric, date/time, network, text search, range, array and JSON functions such as lower, length, substring, round, now, date_trunc, extract, coalesce, host, to_tsvector, int4range and jsonb_typeof. Any other function or type, a subquery, or a qualified name that is not a column of the named table is rejected; use query_database for anything more. Example: \"status = 'active' AND created_at > '2024-01-01'\"",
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
				if err := validateWhereClause(w, schema, table); err != nil {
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

			// The system catalogs and extensions' relations hold other
			// roles' data and the server's own state, which a role may
			// read without being allowed query_database, so count_rows
			// never filters them.
			relOID, refused, err := lookupRelation(ctx, rot.Tx, schema, table)
			if err != nil {
				return mcp.NewToolError(fmt.Sprintf("Error: %s", countRowsQueryError(err)))
			}
			if refused {
				logging.Warn("count_rows_relation_refused",
					"schema", schema,
					"table", table,
				)
				return mcp.NewToolError(fmt.Sprintf(
					"Table %s.%s does not exist or is a system or extension relation, which count_rows does not count",
					quoteIdentifier(schema), quoteIdentifier(table)))
			}

			// PostgreSQL reads t.f, for an f that is not a column of t,
			// as the call f(t), which the allow-list cannot see without
			// the table's columns, so check a qualified name against them.
			if whereClause != "" {
				columns, err := relationColumns(ctx, rot.Tx, relOID)
				if err != nil {
					return mcp.NewToolError(fmt.Sprintf("Error: %s", countRowsQueryError(err)))
				}
				if err := checkWhereClauseColumns(whereClause, schema, table, columns); err != nil {
					logging.Warn("count_rows_where_rejected",
						"schema", schema,
						"table", table,
						"reason", err.Error(),
					)
					return mcp.NewToolError(fmt.Sprintf("Invalid WHERE clause: %v", err))
				}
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

// rowQuerier is the part of a transaction lookupRelation and
// relationColumns need.
type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// relationNamespaceQuery returns the OID and schema of the relation its
// parameter, a quoted schema.table, resolves to, and whether the
// relation or its schema is a member of an extension (a pg_depend entry
// of type 'e'), and no row when it resolves to none. to_regclass returns
// NULL rather than raising an error for a missing schema or relation.
// Every operator is qualified with pg_catalog, so that no operator in a
// schema on the search path can stand in for it.
const relationNamespaceQuery = `SELECT c.oid, n.nspname,
    EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend d
        WHERE d.deptype OPERATOR(pg_catalog.=) 'e'
          AND ((d.classid OPERATOR(pg_catalog.=) 'pg_catalog.pg_class'::pg_catalog.regclass
                AND d.objid OPERATOR(pg_catalog.=) c.oid)
            OR (d.classid OPERATOR(pg_catalog.=) 'pg_catalog.pg_namespace'::pg_catalog.regclass
                AND d.objid OPERATOR(pg_catalog.=) n.oid)))
FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) c.relnamespace
WHERE c.oid OPERATOR(pg_catalog.=) pg_catalog.to_regclass($1)`

// lookupRelation returns the OID of schema.table, and reports whether
// count_rows must refuse it:
// when it does not exist; lives in pg_catalog, information_schema or
// any schema whose name starts with pg_ (pg_toast, and the pg_temp_N and
// pg_toast_temp_N schemas); or belongs to an extension, directly or
// through its schema, since an extension's views (pg_stat_statements,
// pg_buffercache and the like) show server state as the catalogs do.
// Every case gives the caller the same answer, so the refusal says no
// more about whether a relation exists than the error for a missing
// table always has.
func lookupRelation(ctx context.Context, q rowQuerier, schema, table string) (oid uint32, refused bool, err error) {
	var namespace string
	var extensionMember bool
	err = q.QueryRow(ctx, relationNamespaceQuery,
		quoteIdentifier(schema)+"."+quoteIdentifier(table)).Scan(&oid, &namespace, &extensionMember)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, true, nil
	}
	if err != nil {
		return 0, false, err
	}
	return oid, extensionMember || isSystemNamespace(namespace), nil
}

// relationColumnsQuery returns the names of the user columns of the
// relation whose OID is its parameter, leaving out system columns
// (attnum below 1) and dropped ones. Every operator is qualified with
// pg_catalog, as in relationNamespaceQuery.
const relationColumnsQuery = `SELECT ARRAY(
    SELECT a.attname::pg_catalog.text
    FROM pg_catalog.pg_attribute a
    WHERE a.attrelid OPERATOR(pg_catalog.=) $1
      AND a.attnum OPERATOR(pg_catalog.>) 0
      AND NOT a.attisdropped)`

// relationColumns returns the set of the user columns of the relation
// with the given OID, by the names PostgreSQL stores.
func relationColumns(ctx context.Context, q rowQuerier, oid uint32) (map[string]bool, error) {
	var names []string
	if err := q.QueryRow(ctx, relationColumnsQuery, oid).Scan(&names); err != nil {
		return nil, err
	}
	columns := make(map[string]bool, len(names))
	for _, name := range names {
		columns[name] = true
	}
	return columns, nil
}

// isSystemNamespace reports whether namespace is a system schema, in
// the sense lookupRelation uses. PostgreSQL reserves the pg_ prefix
// for system schemas, so no application schema can be refused by it.
func isSystemNamespace(namespace string) bool {
	return namespace == "pg_catalog" || namespace == "information_schema" ||
		strings.HasPrefix(namespace, "pg_")
}

// countRowsErrorHints holds a fixed hint for each SQLSTATE, or class of
// SQLSTATE when the key has two characters, that a mistyped filter
// commonly raises. None quotes anything from the server.
var countRowsErrorHints = map[string]string{
	"42703": "a column named in the where clause does not exist",
	"42883": "a function or operator in the where clause does not exist for the argument types given",
	"42804": "a value in the where clause does not match the type it is compared with or assigned to",
	"42601": "the where clause, or a value it converts to another type, has a syntax error",
	"42501": "the connection's role lacks permission to read the table",
	"22":    "a literal or cast in the where clause does not suit the values it is applied to",
	"57":    "the query was canceled or timed out",
}

// countRowsQueryError describes a count_rows query error for the
// caller. A server error gives its SQLSTATE and a fixed hint, never the
// server's message, detail, hint or context, because each of those can
// quote a value from a row the predicate never matched: a failed cast
// names the value (SQLSTATE 22P02), and so does a syntax error in a
// value converted to tsquery or jsonpath (SQLSTATE 42601), which is the
// class a parse error in the clause itself shares. Anything else goes
// through safeToolQueryError, which hides internal errors.
func countRowsQueryError(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		msg := fmt.Sprintf("the query failed (SQLSTATE %s); the server's message is "+
			"withheld because it can quote table values", pgErr.Code)
		hint, ok := countRowsErrorHints[pgErr.Code]
		if !ok && len(pgErr.Code) >= 2 {
			hint, ok = countRowsErrorHints[pgErr.Code[:2]]
		}
		if ok {
			msg += ". Hint: " + hint
		}
		return msg
	}
	return safeToolQueryError("", err)
}

// validateWhereClause checks that a WHERE clause is a simple predicate
// over schema.table, the table count_rows names. It refuses a statement
// terminator or comment outside a literal, calls to side-effecting
// functions, and anything sqllex.CheckPredicate refuses: subqueries, set
// operations, clauses that change the query's shape, calls to functions
// or types off its allow-lists, the OID alias types, and names qualified
// with anything but the named table. Whether a qualified name is one of
// the table's columns is checked later, by checkWhereClauseColumns, once
// the table has been looked up. Every check reads code only, so a
// literal such as '%;%' or '%copy %' and a column such as
// generate_series_id are allowed. The query already runs in a read-only
// transaction, which stops none of these.
func validateWhereClause(clause, schema, table string) error {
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
	// sqllex.CheckPredicate). The side-effect check above stays as a
	// second guard, should a function ever reach the allow-list in
	// error.
	rel := sqllex.PredicateRelation{Schema: schema, Table: table}
	if err := sqllex.CheckPredicateUnderAnyReading(clause, rel); err != nil {
		return fmt.Errorf("WHERE clause must be a simple predicate over the named table (use query_database for anything more): %w", err)
	}

	return nil
}

// checkWhereClauseColumns checks a clause that validateWhereClause has
// accepted again, now with the named table's columns, so that a
// qualified name must be one of them (see sqllex.PredicateRelation).
func checkWhereClauseColumns(clause, schema, table string, columns map[string]bool) error {
	rel := sqllex.PredicateRelation{Schema: schema, Table: table, Columns: columns}
	if err := sqllex.CheckPredicateUnderAnyReading(clause, rel); err != nil {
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
