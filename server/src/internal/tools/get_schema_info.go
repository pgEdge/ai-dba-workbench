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
	"math"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pgedge/ai-workbench/server/internal/database"
	"github.com/pgedge/ai-workbench/server/internal/mcp"
)

// GetSchemaInfoTool creates the get_schema_info tool
func GetSchemaInfoTool(dbClient *database.Client, resolver *ConnectionResolver) Tool {
	return Tool{
		Definition: mcp.Tool{
			Name: "get_schema_info",
			Description: `Discover the tables, views and columns inside ONE database. Call it before writing SQL against a table whose columns you have not seen.

<database_context>
Specify connection_id to target a particular monitored server.
Use list_connections to discover available connection IDs and
their configured databases. The tool inspects the connection's
configured database unless database_name names another one; omit
database_name unless the user asked about a different database,
and never pass "postgres" just as a default. If connection_id is
omitted, the tool uses the currently selected connection. The
first line of the result names the database that was inspected.
</database_context>

<not_for_listing_databases>
This tool never lists the databases on a server. Every schema,
table and view it returns lives inside the one database it
inspected, and none of them is a database. To list the databases
on a server, call query_database with
"SELECT datname, datistemplate FROM pg_database ORDER BY datname".
</not_for_listing_databases>

<narrow_dont_page>
Columns cost about 1,000 characters per table, so they are returned
only when 10 or fewer tables match; when more match, the result lists
tables (with column counts), 100 per page. The line after the scope
header gives the matching total and the next offset. Narrow so one
small call answers the question:
- table_filter="order": tables whose name contains "order", any schema
- schema_name="public", table_name="orders": one table's columns
- vector_tables_only=true: tables with pgvector columns
With no arguments on a database of more than 10 tables, the result is
a per-schema summary.
</narrow_dont_page>

<parameters>
- schema_name: (optional) exact schema name.
- table_name: (optional) exact table name; requires schema_name; always returns columns.
- table_filter: (optional) case-insensitive part of the table name.
- vector_tables_only: (optional) only tables with a vector column.
- detail: (optional) auto (default), tables, or columns (at most 10 tables per page). compact=true is the same as detail=tables.
- limit: (optional) tables per page (default and max: 100; 10 with columns).
- offset: (optional) tables to skip (default: 0).
</parameters>

<output>
A count line, then TSV. Table listing: schema, table, type, columns,
table_desc. Columns: schema, table, type, table_desc, column, data_type,
nullable, col_desc, is_pk, is_unique, fk_ref (schema.table.column),
is_indexed, identity (a=ALWAYS, d=BY DEFAULT), default, is_vector,
vector_dims.
</output>`,
			CompactDescription: `Discover the schemas, tables, columns, types, and constraints inside one database: the connection's configured database unless database_name names another. It never lists the databases on a server; for that, run SELECT datname FROM pg_database with query_database. Specify connection_id to target a server; use list_connections to discover IDs. Columns are returned only when 10 or fewer tables match; otherwise tables are listed, 100 per page, with the total and next offset on the line after the scope header. Narrow with table_filter (part of a table name) or schema_name plus table_name rather than paging.`,
			InputSchema: mcp.InputSchema{
				Type: "object",
				Properties: map[string]any{
					"connection_id": map[string]any{
						"type":        "integer",
						"description": "ID of the monitored database connection to use. Use list_connections to discover available IDs. If omitted, uses the currently selected connection.",
					},
					"database_name": map[string]any{
						"type":        "string",
						"description": "Database to inspect instead of the connection's configured database. Omit it to inspect the configured database; set it only when the user names a different database.",
					},
					"schema_name": map[string]any{
						"type":        "string",
						"description": "Exact schema to restrict the result to. If not provided, searches all schemas.",
					},
					"table_name": map[string]any{
						"type":        "string",
						"description": "Exact table whose columns to return. Requires schema_name.",
					},
					"table_filter": map[string]any{
						"type":        "string",
						"description": "Case-insensitive part of a table name; returns only tables whose name contains it, in any schema unless schema_name is given.",
					},
					"vector_tables_only": map[string]any{
						"type":        "boolean",
						"description": "If true, only return tables with vector columns (for semantic search).",
						"default":     false,
					},
					"detail": map[string]any{
						"type":        "string",
						"description": "auto (default): columns when 10 or fewer tables match, otherwise a table listing. tables: listing only. columns: columns, at most 10 tables per page.",
						"enum":        schemaDetailValues,
					},
					"compact": map[string]any{
						"type":        "boolean",
						"description": "Same as detail=\"tables\": list tables without columns.",
						"default":     false,
					},
					"limit": map[string]any{
						"type":        "integer",
						"description": "Maximum number of tables to return. Default and max: 100 when listing tables; 10 with columns.",
						"minimum":     1,
						"maximum":     schemaListMaxLimit,
					},
					"offset": map[string]any{
						"type":        "integer",
						"description": "Number of tables to skip, for paging. Default: 0.",
						"minimum":     0,
						"maximum":     math.MaxInt32,
					},
				},
			},
		},
		Handler: func(args map[string]any) (mcp.ToolResponse, error) {
			a, errMsg := parseSchemaInfoArgs(args)
			if errMsg != "" {
				return mcp.NewToolError(errMsg)
			}

			// Extract context from args (injected by registry.Execute)
			ctx, ok := args["__context"].(context.Context)
			if !ok {
				ctx = context.Background()
			}

			// Resolve connection (explicit connection_id or fallback)
			// get_schema_info only needs metadata, not a pool connection.
			// Check if connection_id was explicitly provided.
			ca := parseConnectionArgs(args)
			var activeClient *database.Client
			var connStr string
			var scope schemaScope

			if ca.HasConnID {
				// Explicit connection_id: use full resolver path
				resolved, errResp := resolver.Resolve(ctx, deniedActionConnectionRead, args, dbClient)
				if errResp != nil {
					return *errResp, nil
				}
				connStr = resolved.ConnStr
				activeClient = resolved.Client
				scope = schemaScope{
					dbName:       resolved.DBName,
					configuredDB: resolved.ConfiguredDBName,
				}
			} else {
				// Fallback: use the captured per-token client directly
				activeClient = dbClient
				if activeClient != nil {
					connStr = activeClient.GetDefaultConnection()
				}
				scope = schemaScope{dbName: databaseFromConnStr(connStr)}
			}
			scope.connStr = database.SanitizeConnStr(connStr)

			if activeClient == nil {
				return mcp.NewToolError("No database connection available. Specify connection_id or select a connection first.")
			}

			// Check if metadata is loaded
			if !activeClient.IsMetadataLoaded() {
				return mcp.NewToolError(mcp.DatabaseNotReadyError)
			}

			matched := matchSchemaTables(activeClient.GetMetadata(), a)
			if len(matched) == 0 {
				if a.tableFilter != "" {
					return mcp.NewToolSuccess(scope.header() + emptyFilterResult(a))
				}
				return mcp.NewToolSuccess(emptySchemaResult(scope, a.schemaName, a.tableName, a.vectorOnly))
			}

			var sb strings.Builder
			sb.WriteString(scope.header())
			sb.WriteString("\n")

			// A call without filters on a large database gets a
			// per-schema overview rather than a page of tables.
			if !a.filtered() && !a.paged && a.detail == schemaDetailAuto &&
				len(matched) > schemaDetailThreshold {
				writeSchemaSummary(&sb, matched)
				return mcp.NewToolSuccess(sb.String())
			}

			if a.offset >= len(matched) {
				fmt.Fprintf(&sb, "No tables at offset %d: %d tables match, so use an offset below %d.\n",
					a.offset, len(matched), len(matched))
				return mcp.NewToolSuccess(sb.String())
			}

			columns := showColumns(a, len(matched))
			page := matched[a.offset:min(a.offset+schemaPageLimit(a, columns), len(matched))]

			sb.WriteString(schemaCountLine(len(matched), len(page), a.offset, columns))
			sb.WriteString("\n")
			if !columns && len(matched) > schemaDetailThreshold {
				sb.WriteString(schemaListingHint)
				sb.WriteString("\n")
			}
			if columns {
				writeSchemaColumns(&sb, page)
			} else {
				writeSchemaListing(&sb, page)
			}
			return mcp.NewToolSuccess(sb.String())
		},
	}
}

// schemaStep is one recommended next action in an empty
// get_schema_info result: what to do, and the call that does it.
type schemaStep struct {
	action string
	call   string
}

// emptySchemaResult explains a get_schema_info call that matched no
// tables: which database was inspected, the likely reasons and what to
// try next. The steps are numbered as they are written, so the
// numbering has no gaps whichever filters applied.
func emptySchemaResult(scope schemaScope, schemaName, tableName string, vectorTablesOnly bool) string {
	var b strings.Builder
	b.WriteString("\nNo tables found matching your criteria.\n\n")

	b.WriteString("<current_connection>\n")
	fmt.Fprintf(&b, "Connected to: %s\n", scope.connStr)
	if scope.dbName != "" {
		fmt.Fprintf(&b, "Database inspected: %s\n", scope.dbName)
	}
	b.WriteString(scope.overrideNote())
	b.WriteString("</current_connection>\n\n")

	b.WriteString("<diagnosis>\n")
	b.WriteString(emptySchemaDiagnosis(scope, schemaName, tableName, vectorTablesOnly))
	b.WriteString("</diagnosis>\n\n")

	b.WriteString("<next_steps>\n")
	b.WriteString("Recommended actions:\n")
	for i, step := range emptySchemaNextSteps(scope, schemaName, tableName, vectorTablesOnly) {
		fmt.Fprintf(&b, "\n%d. %s:\n   → %s\n", i+1, step.action, step.call)
	}
	b.WriteString("</next_steps>\n")
	return b.String()
}

// emptySchemaDiagnosis lists the likely reasons that no tables matched.
// When database_name replaced the configured database and no table or
// schema filter narrowed the search, the override is given as the
// reason rather than a wrong connection or missing permissions: an
// analysis that inspected an empty postgres database otherwise reported
// the connection as misconfigured (issue #801).
func emptySchemaDiagnosis(scope schemaScope, schemaName, tableName string, vectorTablesOnly bool) string {
	var b strings.Builder
	overrideReason := ""
	if scope.overridden() {
		overrideReason = fmt.Sprintf("4. It may be in this connection's "+
			"configured database, %q, which database_name %q replaced\n",
			scope.configuredDB, scope.dbName)
	}

	switch {
	case tableName != "":
		fmt.Fprintf(&b, "Table '%s.%s' not found.\n", schemaName, tableName)
		b.WriteString("Possible reasons:\n")
		b.WriteString("1. Table name is misspelled (PostgreSQL is case-sensitive)\n")
		b.WriteString("2. Table exists in a different schema\n")
		b.WriteString("3. You don't have permission to view this table\n")
		b.WriteString(overrideReason)
	case schemaName != "" && vectorTablesOnly:
		fmt.Fprintf(&b, "No tables with vector columns found in schema '%s'.\n", schemaName)
		b.WriteString("Possible reasons:\n")
		b.WriteString("1. Schema name is misspelled or doesn't exist\n")
		b.WriteString("2. Schema exists but has no tables with vector columns\n")
		b.WriteString("3. pgvector extension not installed or not used in this schema\n")
		b.WriteString(overrideReason)
	case schemaName != "":
		fmt.Fprintf(&b, "Schema '%s' not found or has no tables.\n", schemaName)
		b.WriteString("Possible reasons:\n")
		b.WriteString("1. Schema name is misspelled (PostgreSQL is case-sensitive)\n")
		b.WriteString("2. Schema exists but is empty (no tables created yet)\n")
		b.WriteString("3. You don't have permission to view this schema\n")
		b.WriteString(overrideReason)
	case vectorTablesOnly && scope.overridden():
		fmt.Fprintf(&b, "No tables with vector columns found in the %q "+
			"database. database_name %q replaced this connection's "+
			"configured database, %q, so the override is the likely "+
			"reason. Inspect the configured database before concluding "+
			"that pgvector is missing or that the connection is wrong.\n",
			scope.dbName, scope.dbName, scope.configuredDB)
	case vectorTablesOnly:
		b.WriteString("No tables with vector columns found in any schema.\n")
		b.WriteString("Possible reasons:\n")
		b.WriteString("1. pgvector extension not installed: CREATE EXTENSION vector;\n")
		b.WriteString("2. No vector columns exist yet in this database\n")
		b.WriteString("3. Connected to wrong database (vector tables might be elsewhere)\n")
	case scope.overridden():
		fmt.Fprintf(&b, "The %q database has no tables in any schema. "+
			"database_name %q replaced this connection's configured "+
			"database, %q, so the override is why the result is empty. "+
			"This does not show that the connection is misconfigured, "+
			"points at the wrong database or lacks permissions; inspect "+
			"the configured database before drawing any conclusion.\n",
			scope.dbName, scope.dbName, scope.configuredDB)
	default:
		b.WriteString("Database appears to be completely empty (no tables in any schema).\n")
		b.WriteString("Possible reasons:\n")
		b.WriteString("1. New database with no tables created yet\n")
		b.WriteString("2. Connected to wrong database\n")
		b.WriteString("3. Permissions prevent you from viewing any tables\n")
	}
	return b.String()
}

// emptySchemaNextSteps returns the recommended actions for an empty
// get_schema_info result. After a database_name override the first
// step returns to the configured database, and the steps that hunt for
// some other database are left out, since the right one is known.
func emptySchemaNextSteps(scope schemaScope, schemaName, tableName string, vectorTablesOnly bool) []schemaStep {
	var steps []schemaStep
	if scope.overridden() {
		steps = append(steps, schemaStep{
			fmt.Sprintf("Inspect this connection's configured database, %q, "+
				"by repeating the call with the same connection_id and "+
				"no database_name", scope.configuredDB),
			"get_schema_info(connection_id=<the same connection_id>)",
		})
	}
	steps = append(steps, schemaStep{
		"Check current database connection",
		`read_resource(uri="pg://system_info")`,
	})
	if !scope.overridden() {
		steps = append(steps, schemaStep{
			"List all databases to find the right one",
			`query_database(query="SELECT datname FROM pg_database WHERE datistemplate = false", limit=20)`,
		})
	}

	if tableName != "" {
		steps = append(steps, schemaStep{
			"List all tables in the schema to find the correct name",
			fmt.Sprintf("get_schema_info(schema_name=%q, compact=true)", schemaName),
		})
	} else if schemaName != "" {
		steps = append(steps,
			schemaStep{
				"List all available schemas",
				`query_database(query="SELECT schema_name FROM information_schema.schemata ORDER BY schema_name", limit=50)`,
			},
			schemaStep{"Try without schema filter", "get_schema_info()"},
		)
	}

	if vectorTablesOnly {
		withoutVector := "get_schema_info()"
		if schemaName != "" {
			withoutVector = fmt.Sprintf("get_schema_info(schema_name=%q)", schemaName)
		}
		steps = append(steps,
			schemaStep{
				"Check if pgvector extension is installed",
				`query_database(query="SELECT * FROM pg_extension WHERE extname = 'vector'")`,
			},
			schemaStep{"Try without vector filter to see all tables", withoutVector},
		)
	}

	if !scope.overridden() {
		steps = append(steps, schemaStep{
			"Switch to a different database if needed",
			`get_schema_info(connection_id=<id from list_connections>, database_name="other_db")`,
		})
	}
	return steps
}

// schemaScope records which database a get_schema_info call inspected,
// so the result can say so. Without it, a model asked to list the
// databases on a server presented the tables of one database as its
// databases (issue #800), and an analysis that inspected an overridden,
// empty postgres database reported the connection as misconfigured
// (issue #801).
type schemaScope struct {
	// dbName is the database inspected; empty when it is unknown.
	dbName string
	// configuredDB is the connection's stored database, known only
	// when connection_id was given.
	configuredDB string
	// connStr is the connection string with any password masked.
	connStr string
}

// overridden reports whether database_name replaced the connection's
// configured database with a different one.
func (s schemaScope) overridden() bool {
	return s.configuredDB != "" && s.dbName != "" && s.dbName != s.configuredDB
}

// overrideNote tells the model that the inspected database is not the
// connection's configured one, and how to inspect that instead. It is
// empty when no override applied.
func (s schemaScope) overrideNote() string {
	if !s.overridden() {
		return ""
	}
	return fmt.Sprintf("Note: database_name %q replaced this connection's "+
		"configured database, %q. To inspect the configured database, "+
		"call get_schema_info again without database_name.\n",
		s.dbName, s.configuredDB)
}

// header names the inspected database and states that the objects
// listed are inside it rather than being databases themselves.
func (s schemaScope) header() string {
	if s.dbName == "" {
		return fmt.Sprintf("Database: %s\n", s.connStr)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Database: %s\n", s.dbName)
	fmt.Fprintf(&b, "Connection: %s\n", s.connStr)
	fmt.Fprintf(&b, "Scope: every schema, table and view below is inside "+
		"the %q database; none of them is a database. To list the "+
		"databases on this server, run SELECT datname FROM pg_database "+
		"with query_database.\n", s.dbName)
	b.WriteString(s.overrideNote())
	return b.String()
}

// databaseFromConnStr returns the database a connection string names,
// or an empty string when it cannot be parsed or names none.
func databaseFromConnStr(connStr string) string {
	if connStr == "" {
		return ""
	}
	cfg, err := pgconn.ParseConfig(connStr)
	if err != nil {
		return ""
	}
	return cfg.Database
}
