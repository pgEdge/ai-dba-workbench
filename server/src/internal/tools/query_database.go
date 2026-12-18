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
)

// queryDatabaseReadOnlyError is returned for a statement that does not
// start with a keyword query_database runs, or that calls a
// side-effecting function.
const queryDatabaseReadOnlyError = "query_database is read-only: it does not run statements " +
	"that modify the database or server state, such as INSERT, UPDATE, DELETE or DDL. " +
	"Use a SELECT, WITH, SHOW, VALUES, TABLE or EXPLAIN statement instead."

// queryDatabaseMultiStatementError is returned for input holding more
// than one statement.
const queryDatabaseMultiStatementError = "query_database runs exactly one statement per call. " +
	"Send a single SELECT, WITH, SHOW, VALUES, TABLE or EXPLAIN statement " +
	"(a trailing semicolon is allowed), and make a separate call for each further statement."

// queryDatabaseModifyingWithError is returned, with the keyword found,
// for a WITH statement that can modify data.
const queryDatabaseModifyingWithError = "query_database is read-only: a WITH query containing %s " +
	"is not allowed. Use a WITH query whose common table expressions and main statement " +
	"only read, such as WITH t AS (SELECT ...) SELECT ... FROM t."

// QueryDatabaseTool creates the query_database tool. The tool is
// read-only: write statements are refused before any connection is
// resolved, and reads run in a read-only transaction. Both are
// guardrails, not a security boundary: SQL built at runtime, such as a
// user-defined function using PL/pgSQL EXECUTE, cannot be caught from
// the statement text, so the monitored role's privileges are the real
// control (see package sqllex).
func QueryDatabaseTool(dbClient *database.Client, resolver *ConnectionResolver) Tool {
	return Tool{
		Definition: mcp.Tool{
			Name: "query_database",
			Description: `Execute SQL queries for STRUCTURED, EXACT data retrieval.

<database_context>
Specify connection_id to target a particular monitored database.
Use list_connections to discover available connection IDs and
their default databases. Optionally provide database_name to
override the default database for the connection. If
connection_id is omitted, the tool uses the currently selected
connection.
</database_context>

<usecase>
Use query_database when you need:
- Exact matches by ID, status, date ranges, or specific column values
- Aggregations: COUNT, SUM, AVG, GROUP BY, HAVING
- Joins across tables using foreign keys
- Sorting or filtering by structured columns
- Transaction data, user records, system logs with known schema
- Checking existence, counts, or specific field values
</usecase>

<when_not_to_use>
DO NOT use for:
- Natural language content search → use similarity_search instead
- Finding topics, themes, or concepts in text → use similarity_search
- "Documents about X" queries → use similarity_search
- Semantic similarity or meaning-based queries → use similarity_search
</when_not_to_use>

<examples>
✓ "How many orders were placed last week?"
✓ "Show all users with status = 'active' and created_at > '2024-01-01'"
✓ "Average order value grouped by region"
✓ "Get user details for ID 12345"
✗ "Find documents about database performance" → use similarity_search
✗ "Show tickets related to connection issues" → use similarity_search
</examples>

<important>
- SELECT queries run in READ-ONLY transactions for safety
- This tool is read-only: write operations (INSERT, UPDATE, DELETE, DDL) are refused, whatever access you hold on the connection
- A SELECT that calls a side-effecting function (for example pg_terminate_backend, pg_cancel_backend, pg_reload_conf, set_config or nextval) counts as a write operation and is refused
</important>

<result_size>
Results are TSV. The Result line at the top states the rows shown,
whether more exist and the offset of the next page. Values over 200
characters are truncated, marked with their full length; a query
selecting one column reads values up to 20,000 characters. Output
stops at 20,000 characters, so name the columns you need rather than
SELECT *, and filter or aggregate in SQL rather than paging. Use
count_rows for a user table's total, or SELECT count(*) for a system
catalog or extension relation, which count_rows refuses.
</result_size>`,
			CompactDescription: `Execute read-only SQL against a monitored database; write operations are refused. Use list_connections for connection_id values. Returns TSV after a Result line stating the rows shown and whether more exist; values over 200 characters are truncated and output stops at 20,000 characters, so select only the columns you need.`,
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
					"query": map[string]any{
						"type":        "string",
						"description": "SQL query to execute against the database. SELECT queries run in read-only transactions; write operations are refused.",
					},
					"limit": map[string]any{
						"type":        "integer",
						"description": "Maximum number of rows to return (default: 100, max: 1000). Output also stops at 20,000 characters, whichever comes first. An EXPLAIN statement is run unchanged and its output rows are paged.",
						"default":     100,
						"minimum":     1,
						"maximum":     1000,
					},
					"offset": map[string]any{
						"type":        "integer",
						"description": "Number of rows to skip before returning results (for pagination). Use with limit to page through large result sets. Example: offset=100 with limit=100 returns rows 101-200.",
						"default":     0,
						"minimum":     0,
					},
				},
				Required: []string{"query"},
			},
		},
		Handler: func(args map[string]any) (mcp.ToolResponse, error) {
			query, ok := args["query"].(string)
			if !ok {
				return mcp.NewToolError("Missing or invalid 'query' parameter")
			}

			// Extract context from args (injected by registry.Execute)
			ctx, ok := args["__context"].(context.Context)
			if !ok {
				ctx = context.Background()
			}

			sqlQuery := strings.TrimSpace(query)
			if sqlQuery == "" {
				return mcp.NewToolError("Missing or invalid 'query' parameter")
			}

			// query_database is read-only by design (issue #663): refuse
			// anything that is not a single read before resolving or
			// opening a connection, whatever access the caller holds on
			// the target, so no exec mode or server setting decides it.
			if msg := queryDatabaseGuardError(sqlQuery); msg != "" {
				return mcp.NewToolError(msg)
			}

			// The target is the explicit connection_id, resolved with its
			// RBAC check, or else the caller's selected connection. The
			// query text never chooses the target (issue #662).
			resolved, errResp := resolver.Resolve(ctx, deniedActionConnectionQuery, args, dbClient)
			if errResp != nil {
				return *errResp, nil
			}
			connStr := resolved.ConnStr

			// Check if metadata is loaded for the target connection
			if !resolved.Client.IsMetadataLoadedFor(connStr) {
				return mcp.NewToolError(mcp.DatabaseNotReadyError)
			}

			limit, offset := parseLimitOffset(args)
			sqlQuery, _, ownOffset := injectLimitOffset(sqlQuery, limit, offset)

			// SHOW cannot take a LIMIT, and one appended to EXPLAIN would
			// change the plan, so both are paged here: read up to the end
			// of the page, then skip to it.
			pagedInGo := isPagedInGo(sqlQuery)
			readCap := limit
			if pagedInGo {
				readCap = readCapWithOffset(limit, offset)
			}
			qr, errResp := executeReadOnlyQuery(ctx, resolved.Pool, sqlQuery, readCap, "")
			if errResp != nil {
				return *errResp, nil
			}
			if pagedInGo {
				qr.Rows = skipRows(qr.Rows, offset)
			}

			var sb strings.Builder
			fmt.Fprintf(&sb, "Database: %s\n", database.SanitizeConnStr(connStr))

			// A query with its own OFFSET ignores the offset argument, so
			// its rows are numbered from 1.
			start := offset
			if ownOffset {
				start = 0
			}
			page := buildQueryDatabasePage(qr.ColumnNames, qr.Rows)
			formatQueryDatabaseResult(&sb, page, sqlQuery, start, qr.WasTruncated, ownOffset)

			// Log execution metrics
			logging.Info("query_database_executed",
				"query_length", len(sqlQuery),
				"rows_returned", page.Shown,
				"over_budget", page.OverBudget,
				"truncated_values", page.CutValues,
				"offset", offset,
				"was_truncated", qr.WasTruncated,
				"estimated_tokens", len(page.TSV)/4,
			)

			return mcp.NewToolSuccess(sb.String())
		},
	}
}
