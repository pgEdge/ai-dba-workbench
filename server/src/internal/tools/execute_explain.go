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
	"regexp"
	"strings"

	"github.com/pgedge/ai-workbench/pkg/sqlmarker"
	"github.com/pgedge/ai-workbench/server/internal/database"
	"github.com/pgedge/ai-workbench/server/internal/logging"
	"github.com/pgedge/ai-workbench/server/internal/mcp"
	"github.com/pgedge/ai-workbench/server/internal/sqllex"
)

// ExecuteExplainTool creates the execute_explain tool for query performance analysis
func ExecuteExplainTool(dbClient *database.Client, resolver *ConnectionResolver) Tool {
	return Tool{
		Definition: mcp.Tool{
			Name: "execute_explain",
			Description: `Execute EXPLAIN ANALYZE on a query to diagnose performance.

<database_context>
Specify connection_id to target a particular monitored database.
Use list_connections to discover available connection IDs and
their default databases. Optionally provide database_name to
override the default database for the connection. If
connection_id is omitted, the tool uses the currently selected
connection.
</database_context>

<usecase>
Use when:
- Query runs slowly and you need to understand why
- Investigating performance bottlenecks
- Planning index creation to optimize queries
- Understanding query execution strategy
- Analyzing join performance and table scan methods
</usecase>

<what_it_returns>
Returns a detailed execution plan with:
- Query execution time and planning time
- Actual row counts vs estimated row counts
- Buffer usage (shared blocks read/hit)
- Sequential scans vs index scans
- Join methods and sort operations
- Analysis and recommendations for optimization
</what_it_returns>

<when_not_to_use>
DO NOT use for:
- Queries with side effects (INSERT, UPDATE, DELETE, DDL)
  → EXPLAIN ANALYZE will actually execute the query!
- Production workload analysis during peak hours
  → Can add overhead to the database
</when_not_to_use>

<examples>
✓ "Analyze why SELECT * FROM orders WHERE user_id = 123 is slow"
✓ "Explain the execution plan for my join query"
✓ "Why is this aggregation taking so long?"
✗ "Explain my INSERT statement" (will execute the insert!)
</examples>

<safety>
IMPORTANT: This tool executes the query with EXPLAIN ANALYZE within a
READ ONLY transaction, and refuses queries that call functions known to
have side effects, but neither stops every side effect. Be cautious with:
- Queries that lock resources
- Very long-running queries
- Queries on production systems during peak load
</safety>`,
			CompactDescription: `Run EXPLAIN ANALYZE on a SELECT, WITH, VALUES or TABLE query to diagnose performance. Specify connection_id to target a database; use list_connections to discover IDs. Returns execution plan with timing and buffer statistics.`,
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
						"description": "The SQL query to analyze: one SELECT, WITH, VALUES or TABLE statement",
					},
					"analyze": map[string]any{
						"type":        "boolean",
						"description": "Run EXPLAIN ANALYZE (executes query) vs plain EXPLAIN (planning only). Default: true",
						"default":     true,
					},
					"buffers": map[string]any{
						"type":        "boolean",
						"description": "Include buffer usage statistics. Default: true",
						"default":     true,
					},
					"format": map[string]any{
						"type":        "string",
						"enum":        []string{"text", "json"},
						"description": "Output format: 'text' for human-readable (default), 'json' for structured data",
						"default":     "text",
					},
				},
				Required: []string{"query"},
			},
		},
		Handler: func(args map[string]any) (mcp.ToolResponse, error) {
			// Extract and validate parameters
			query, ok := args["query"].(string)
			if !ok || query == "" {
				return mcp.NewToolError("Parameter 'query' is required and must be a non-empty string")
			}

			// Defaults
			analyze := true
			buffers := true
			format := "text"

			if val, ok := args["analyze"].(bool); ok {
				analyze = val
			}
			if val, ok := args["buffers"].(bool); ok {
				buffers = val
			}
			if val, ok := args["format"].(string); ok {
				format = val
			}

			if msg := explainGuardError(query); msg != "" {
				return mcp.NewToolError(msg)
			}

			// EXPLAIN ANALYZE runs the query, and a read-only
			// transaction does not stop a side-effecting function such
			// as pg_terminate_backend, so such a SELECT may only be
			// planned (issue #646).
			if analyze && sqllex.CallsSideEffectingFunctionUnderAnyReading(query) {
				return mcp.NewToolError("The query calls a function with side effects " +
					"(for example pg_terminate_backend, pg_reload_conf, set_config or " +
					"nextval). EXPLAIN ANALYZE executes the query, so it is not " +
					"allowed; set analyze to false to see the plan without running it.")
			}

			explainQuery := buildExplainCommand(query, analyze, buffers, format)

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

			// Execute EXPLAIN in a READ ONLY transaction with timeout
			rot, errResp, cleanup := BeginReadOnlyTx(ctx, pool)
			if errResp != nil {
				return *errResp, nil
			}
			defer cleanup()

			// Execute EXPLAIN, tagged so that Top Queries can hide it (issue #960)
			rows, err := rot.Tx.Query(ctx, sqlmarker.Tag(explainQuery))
			if err != nil {
				return mcp.NewToolError(fmt.Sprintf("Error executing EXPLAIN: %v\n\nQuery: %s", err, explainQuery))
			}
			defer rows.Close()

			// Collect EXPLAIN output
			var explainOutput []string
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					return mcp.NewToolError(fmt.Sprintf("Error reading EXPLAIN output: %v", err))
				}
				explainOutput = append(explainOutput, line)
			}

			if err := rows.Err(); err != nil {
				return mcp.NewToolError(fmt.Sprintf("Error iterating EXPLAIN output: %v", err))
			}

			// Format the output
			var result strings.Builder
			sanitizedConn := database.SanitizeConnStr(connStr)
			fmt.Fprintf(&result, "Database: %s\n\n", sanitizedConn)
			fmt.Fprintf(&result, "Query:\n%s\n\n", query)
			result.WriteString("Execution Plan:\n")
			result.WriteString(strings.Repeat("=", 80))
			result.WriteString("\n")

			explainText := strings.Join(explainOutput, "\n")
			result.WriteString(explainText)
			result.WriteString("\n")
			result.WriteString(strings.Repeat("=", 80))
			result.WriteString("\n\n")

			// Add analysis and recommendations if format is text and we have ANALYZE data
			if format == "text" && analyze {
				analysis := analyzeExplainOutput(explainText)
				if analysis != "" {
					result.WriteString("Analysis:\n")
					result.WriteString(analysis)
				}
			}

			// Log execution metrics
			logging.Info("execute_explain_executed",
				"query_length", len(query),
				"analyze", analyze,
				"buffers", buffers,
				"format", format,
				"output_lines", len(explainOutput),
			)

			return mcp.NewToolSuccess(result.String())
		},
	}
}

// Package-level compiled regexes for analyzeExplainOutput
var (
	reSeqScan    = regexp.MustCompile(`Seq Scan on (\w+)`)
	reActualTime = regexp.MustCompile(`actual time=[\d.]+\.\.([\d.]+)`)
	reBufferRead = regexp.MustCompile(`read=(\d+)`)
	reBufferHit  = regexp.MustCompile(`hit=(\d+)`)
)

// analyzeExplainOutput extracts key metrics and provides recommendations
func analyzeExplainOutput(explainText string) string {
	var analysis strings.Builder
	issues := []string{}
	recommendations := []string{}

	// Check for sequential scans
	if strings.Contains(explainText, "Seq Scan") {
		matches := reSeqScan.FindAllStringSubmatch(explainText, -1)
		if len(matches) > 0 {
			tables := []string{}
			for _, match := range matches {
				if len(match) > 1 {
					tables = append(tables, match[1])
				}
			}
			if len(tables) > 0 {
				issues = append(issues, fmt.Sprintf("⚠️  Sequential scan(s) detected on: %s", strings.Join(tables, ", ")))
				recommendations = append(recommendations, "Consider adding indexes on frequently filtered columns")
			}
		}
	}

	// Check for high actual time
	matches := reActualTime.FindAllStringSubmatch(explainText, -1)
	if len(matches) > 0 {
		for _, match := range matches {
			if len(match) > 1 {
				// Parse the time (simplified check)
				if strings.Contains(match[1], "000.") {
					issues = append(issues, "⚠️  Query execution took over 1 second")
					break
				}
			}
		}
	}

	// Check for hash joins with large memory usage
	if strings.Contains(explainText, "Hash Join") {
		issues = append(issues, "ℹ️  Hash join detected")
		if strings.Contains(explainText, "Batches:") {
			recommendations = append(recommendations, "Consider increasing work_mem if hash join is spilling to disk")
		}
	}

	// Check for sorts
	if strings.Contains(explainText, "Sort") {
		if strings.Contains(explainText, "external") || strings.Contains(explainText, "Disk:") {
			issues = append(issues, "⚠️  Sort operation spilling to disk")
			recommendations = append(recommendations, "Consider increasing work_mem or adding an index to avoid sorting")
		}
	}

	// Check for high buffer reads vs hits
	reads := reBufferRead.FindAllStringSubmatch(explainText, -1)
	hits := reBufferHit.FindAllStringSubmatch(explainText, -1)

	if len(reads) > 0 && len(hits) > 0 {
		// If we have reads and hits, check the ratio
		if strings.Contains(explainText, "read=") {
			issues = append(issues, "ℹ️  Some blocks read from disk (not cached)")
			recommendations = append(recommendations, "Consider increasing shared_buffers or running the query again to warm the cache")
		}
	}

	// Build analysis output
	if len(issues) > 0 {
		analysis.WriteString("<issues>\n")
		for _, issue := range issues {
			fmt.Fprintf(&analysis, "%s\n", issue)
		}
		analysis.WriteString("</issues>\n\n")
	}

	if len(recommendations) > 0 {
		analysis.WriteString("<recommendations>\n")
		for i, rec := range recommendations {
			fmt.Fprintf(&analysis, "%d. %s\n", i+1, rec)
		}
		analysis.WriteString("</recommendations>\n")
	}

	return analysis.String()
}

// explainKeywords are the first keywords execute_explain explains.
var explainKeywords = []string{"SELECT", "WITH", "VALUES", "TABLE"}

// explainGuardError returns the refusal for a query execute_explain must
// not explain, or an empty string for one it may: a single statement
// (sqllex.ClassifyReadStatement) starting with one of explainKeywords
// after any leading comments, and for WITH one that does not modify
// data. EXPLAIN ANALYZE runs the query, so this is the guard in front
// of the read-only transaction.
func explainGuardError(query string) string {
	c := sqllex.ClassifyReadStatement(query, explainKeywords...)
	switch c.Refusal {
	case sqllex.Accepted:
		return ""
	case sqllex.RefusedMultipleStatements:
		return "execute_explain explains exactly one statement per call. Send a single " +
			"SELECT, WITH, VALUES or TABLE statement (a trailing semicolon is allowed)."
	case sqllex.RefusedModifyingWith:
		return fmt.Sprintf("WITH queries containing %s are not allowed. Use a WITH query "+
			"whose common table expressions and main statement are all SELECT queries.", c.Keyword)
	default:
		return "Only SELECT, WITH, VALUES and TABLE queries are supported. EXPLAIN ANALYZE " +
			"executes the query, which could have side effects for INSERT/UPDATE/DELETE/DDL statements."
	}
}

// buildExplainCommand returns the EXPLAIN command for query with the
// requested options. The option list always names COSTS TRUE, which is
// PostgreSQL's default, so that it is never empty: "EXPLAIN () ..." is a
// syntax error. The closed option list also makes a query starting with
// ANALYZE or VERBOSE a syntax error rather than an extra option.
func buildExplainCommand(query string, analyze, buffers bool, format string) string {
	options := []string{"COSTS TRUE"}
	if analyze {
		options = append(options, "ANALYZE TRUE")
	}
	if buffers {
		options = append(options, "BUFFERS TRUE")
	}
	if format == "json" {
		options = append(options, "FORMAT JSON")
	}
	return "EXPLAIN (" + strings.Join(options, ", ") + ") " + query
}
