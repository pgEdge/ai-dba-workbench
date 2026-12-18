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
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgedge/ai-workbench/server/internal/auth"
	"github.com/pgedge/ai-workbench/server/internal/logging"
	"github.com/pgedge/ai-workbench/server/internal/mcp"
	"github.com/pgedge/ai-workbench/server/internal/tsv"
)

// queryDatastoreDescription is the full description of query_datastore.
const queryDatastoreDescription = `Query the DATASTORE (the workbench's own store of collected metrics, alerts and configuration) with a structured request. The tool does not accept SQL: it builds the query itself from the parameters below, so it can only return data about the connections you can access.

<database_context>
The datastore is the workbench's internal PostgreSQL database, not a monitored
database. It holds two kinds of source:
- metric sources: one per probe (pg_stat_database, pg_stat_activity, ...),
  keyed by connection_id and collected_at.
- configuration sources: connections, alerts, blackouts, thresholds, probe
  settings, baselines, clusters and similar tables, limited to the columns
  that are safe to read. Stored passwords and certificates are never
  available. Settings and options that can hold a credential (such as
  primary_conninfo, ldapbindpasswd) and passwords in known forms in SQL
  text and row data are masked, but such text may still hold sensitive
  data.
</database_context>

<workflow>
1. describe_datastore with no arguments lists the sources.
2. describe_datastore with source lists that source's columns.
3. query_datastore with the source and the columns you need.
</workflow>

<parameters>
- source (required): a source name from describe_datastore.
- columns: the columns you need. Omitted, every column is returned and
  text and JSON values over 200 characters are cut.
- connection_ids: limit to these connections; omit for every connection you
  can access. Naming one you cannot access is an error.
- time_start / time_end: a relative duration ("1h", "24h", "7d") counted
  back from time_end, "now", or an RFC 3339 timestamp. Metric sources
  default to the last hour, for every shape. Change-tracked probes
  (pg_settings, pg_hba_file_rules, pg_ident_file_mappings, pg_server_info,
  pg_extension) store a row only on change: use a wide time_start ("30d").
- filters: [{"column": "datname", "op": "=", "value": "app"}]. Operators
  =, !=, <, <=, >, >=, like take value (a string such as "42"); in, not in
  take values (a list); is null, is not null take neither. A time column
  takes an RFC 3339 timestamp or "now". At most 20 filters.
- shape: "rows" (default), "latest" (most recent row per connection and
  entity within the time window; metric sources only) or "aggregate".
- group_by, aggregation (avg, sum, min, max, count) and buckets (time
  buckets): only with shape "aggregate". At most 20 group_by columns.
- order_by: [{"column": "collected_at", "direction": "desc"}]. At most 20
  terms; ties are broken by the row's key columns.
- page / page_size: page_size defaults to 50, at most 200; page *
  page_size at most 100000.
- explain: true returns the query plan, for callers who can access every
  connection.
</parameters>

<when_not_to_use>
- Counter rates and deltas over time: use query_metrics.
- Querying a monitored database: use query_database.
- Formatted views: list_connections, get_alert_history, get_blackouts,
  get_metric_baselines.
</when_not_to_use>

<examples>
- Latest database statistics for connection 3:
  {"source": "pg_stat_database", "connection_ids": [3], "shape": "latest", "columns": ["datname", "numbackends", "xact_commit"]}
- Hourly average backends over a day:
  {"source": "pg_stat_database", "time_start": "24h", "shape": "aggregate", "aggregation": "avg", "columns": ["numbackends"], "group_by": ["connection_id"], "buckets": 24}
- Active alerts, newest first: {"source": "alerts", "columns": ["id", "severity", "title", "triggered_at"], "filters": [{"column": "status", "op": "=", "value": "active"}], "order_by": [{"column": "triggered_at", "direction": "desc"}]}
</examples>

<important>
- Name the columns you need and use filters and order_by so the first
  page answers; for "how many", use aggregation "count", not paging.
- Results are TSV. The line before the rows gives the total row count
  and, when more rows exist, the page to ask for next.
- Queries run in read-only transactions with a statement timeout.
</important>`

// QueryDatastoreTool creates the query_datastore tool, which runs a
// structured, server-built query against one datastore source. Results
// are limited to the connections rbacChecker reports the caller can
// read, and to the columns the source catalog permits. visibilityLister
// may be nil when no datastore is configured. record audits a refused
// connection_ids entry as connection.read on the bare connections
// target, since one call may name several IDs, and may be nil.
func QueryDatastoreTool(pool *pgxpool.Pool, rbacChecker *auth.RBACChecker, visibilityLister auth.ConnectionVisibilityLister, record DenialRecorder) Tool {
	return Tool{
		Definition: mcp.Tool{
			Name:               "query_datastore",
			Description:        queryDatastoreDescription,
			CompactDescription: `Query one DATASTORE source (a metrics probe, or alerts, blackouts, connections and other configuration) with structured parameters; SQL is not accepted. Call describe_datastore first to list sources and columns. Name the columns you need and filter or order_by so page 1 answers; long values are cut unless you name their columns, and the line before the rows gives the total and the next page. Use query_metrics for counter rates.`,
			InputSchema:        queryDatastoreInputSchema(),
		},
		Handler: func(args map[string]any) (mcp.ToolResponse, error) {
			req, err := parseDatastoreRequest(args)
			if err != nil {
				return mcp.NewToolError(err.Error())
			}
			if pool == nil {
				return mcp.NewToolError("Datastore not configured. The query_datastore tool requires a datastore connection.")
			}

			ctx, ok := args["__context"].(context.Context)
			if !ok {
				ctx = context.Background()
			}

			src, err := lookupDatastoreSource(ctx, pool, req.Source)
			if err != nil {
				if errors.Is(err, errUnknownDatastoreSource) {
					return mcp.NewToolError(err.Error())
				}
				logging.Error("query_datastore_lookup_failed", "source", req.Source, "error", err)
				return mcp.NewToolError("Failed to look up the source")
			}

			// The visible set fails closed: without it the query cannot
			// be scoped, so it does not run at all.
			ids, all, err := rbacChecker.VisibleConnectionIDs(ctx, visibilityLister)
			if err != nil {
				logging.Error("query_datastore_visibility_failed", "error", err)
				return mcp.NewToolError("Failed to resolve accessible connections")
			}
			vis := visibleSet{All: all, IDs: ids, SystemAlerts: rbacChecker.CanSeeSystemAlerts(ctx)}
			if err := checkDatastoreExplain(req, vis); err != nil {
				return mcp.NewToolError(err.Error())
			}

			now := time.Now()
			sql, queryArgs, err := buildDatastoreQuery(src, req, vis, now)
			if err != nil {
				if errors.Is(err, errConnectionNotAccessible) {
					record.deny(ctx, deniedActionConnectionRead,
						connectionsTarget, connectionAccessDenied)
					return connectionNotAccessibleResponse(ctx, pool, rbacChecker, visibilityLister), nil
				}
				return mcp.NewToolError(err.Error())
			}

			// A caller who may read every connection is not checked
			// against a visible set, so a connection it names that does
			// not exist gets the same answer as a hidden one would.
			if vis.All && len(req.ConnectionIDs) > 0 {
				exist, err := datastoreConnectionsExist(ctx, pool, req.ConnectionIDs)
				if err != nil {
					logging.Error("query_datastore_connection_check_failed", "error", err)
					return mcp.NewToolError("Failed to resolve accessible connections")
				}
				if !exist {
					record.deny(ctx, deniedActionConnectionRead,
						connectionsTarget, connectionAccessDenied)
					return connectionNotAccessibleResponse(ctx, pool, rbacChecker, visibilityLister), nil
				}
			}

			if req.Explain {
				return explainDatastoreQuery(ctx, pool, src, sql, queryArgs)
			}

			qr, errResp := executeQueryWith(ctx, pool, sql, req.PageSize,
				datastoreQueryErrorFormatter(src.Name), queryArgs...)
			if errResp != nil {
				return *errResp, nil
			}
			redactDatastoreStatements(qr, src)

			// Values are cut only after masking, so a cut cannot leave
			// part of a credential unmasked. The aggregate shape is
			// never cut: its outputs are group_by keys and aggregates
			// of columns the caller named, and a cut key could make
			// two groups read alike.
			cut := 0
			if len(req.Columns) == 0 && req.Shape != datastoreShapeAggregate {
				cut = cutLongValues(qr.Rows, datastoreCellChars)
				if cut > 0 {
					qr.ResultsTSV = tsv.FormatResults(qr.ColumnNames, qr.Rows)
				}
			}

			total := datastorePageTotal(qr, req)
			if total == datastoreTotalUnknown {
				total = countDatastoreRows(ctx, pool, src, req, vis, now)
			}

			var sb strings.Builder
			fmt.Fprintf(&sb, "Datastore Query: %s\n\n", src.Name)
			if len(qr.Rows) == 0 && req.Page == 1 && src.Kind == datastoreKindMetric && req.TimeStart == "" {
				sb.WriteString(datastoreDefaultWindowHint + "\n\n")
			}
			writeDatastoreNotes(&sb, req, cut)
			writeDatastorePage(&sb, qr, req, total)

			logging.Info("query_datastore_executed",
				"source", src.Name,
				"shape", req.Shape,
				"rows_returned", len(qr.Rows),
				"total_rows", total,
				"values_cut", cut,
				"page", req.Page,
				"was_truncated", qr.WasTruncated,
				"estimated_tokens", len(qr.ResultsTSV)/4,
			)

			return mcp.NewToolSuccess(sb.String())
		},
	}
}

// datastoreDefaultWindowHint follows an empty first page from a metric
// source queried over the default window.
const datastoreDefaultWindowHint = "No rows in the default window (the hour before time_end). Change-tracked probes " +
	"(pg_settings, pg_hba_file_rules, pg_ident_file_mappings, pg_server_info, pg_extension) store a row " +
	"only when something changes; set time_start to a wider range such as 30d."

// sqlstateQueryCanceled is PostgreSQL's query_canceled SQLSTATE, which a
// statement timeout raises.
const sqlstateQueryCanceled = "57014"

// On pgEdge ColdFront, a statement timeout that fires while pg_duckdb
// is executing a metrics view read is reported as an internal_error
// (XX000) from DuckDB's executor whose message contains
// duckdbQueryCanceledMarker (DuckDB's own spelling), not as 57014.
const (
	sqlstateInternalError     = "XX000"
	duckdbQueryCanceledMarker = "Query cancelled" //nolint:misspell // DuckDB's message text
)

// isStatementTimeout reports whether err is a statement canceled by a
// timeout: PostgreSQL's 57014, pg_duckdb's canceled-query error, or a
// context deadline.
func isStatementTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	return pgErr.Code == sqlstateQueryCanceled ||
		(pgErr.Code == sqlstateInternalError && strings.Contains(pgErr.Message, duckdbQueryCanceledMarker))
}

// Messages for a datastore statement that fails once it is running.
const (
	datastoreQueryFailedMsg  = "The query failed; check the filter values and column types."
	datastoreQueryTimeoutMsg = "The query ran for too long; narrow the time range or add filters."
)

// datastoreQueryErrorFormatter reports a failure of a running datastore
// statement in general terms and logs the detail. PostgreSQL's own
// message can depend on the rows the statement read, so passing it on
// could tell the caller something about data it may not see. Errors in
// the request itself are caught in Go, before any SQL runs, and keep
// their specific messages.
func datastoreQueryErrorFormatter(source string) queryErrorFormatter {
	return func(stage string, err error) string {
		logging.Error("query_datastore_failed", "source", source, "stage", stage, "error", err)
		if isStatementTimeout(err) {
			return datastoreQueryTimeoutMsg
		}
		return datastoreQueryFailedMsg
	}
}

// datastoreConnectionsExist reports whether every connection in ids
// exists and is not marked deleted (issue #669).
func datastoreConnectionsExist(ctx context.Context, pool *pgxpool.Pool, ids []int) (bool, error) {
	var missing bool
	err := pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM unnest($1::int[]) AS want(id)
		                WHERE NOT EXISTS (SELECT 1 FROM connections c
		                                  WHERE c.id = want.id AND c.deleted_at IS NULL))`,
		ids).Scan(&missing)
	if err != nil {
		return false, err
	}
	return !missing, nil
}

// datastoreTotalUnknown marks a total row count that is not known
// without counting.
const datastoreTotalUnknown = -1

// datastorePageTotal returns the total number of rows the request
// matches when the page itself shows it: a page with rows and none
// beyond it ends the result. It returns datastoreTotalUnknown when more
// rows exist, or when a later page came back empty and so says nothing
// about how many rows the earlier pages hold.
func datastorePageTotal(qr *queryResult, req datastoreRequest) int {
	if qr.WasTruncated || (len(qr.Rows) == 0 && req.Page > 1) {
		return datastoreTotalUnknown
	}
	return (req.Page-1)*req.PageSize + len(qr.Rows)
}

// countDatastoreRows counts the rows req matches, up to
// datastoreMaxRows+1, and returns datastoreTotalUnknown when the count
// cannot be built or fails, such as on a statement timeout: the page is
// still returned, without its total.
func countDatastoreRows(ctx context.Context, pool *pgxpool.Pool, src datastoreSource, req datastoreRequest, vis visibleSet, now time.Time) int {
	sql, args, err := buildDatastoreCountQuery(src, req, vis, now)
	if err != nil {
		logging.Error("query_datastore_count_failed", "source", src.Name, "error", err)
		return datastoreTotalUnknown
	}
	return runDatastoreCount(ctx, pool, src.Name, sql, args)
}

// runDatastoreCount runs a count statement and returns its count, or
// datastoreTotalUnknown when it fails.
func runDatastoreCount(ctx context.Context, pool *pgxpool.Pool, source, sql string, args []any) int {
	qr, errResp := executeQueryWith(ctx, pool, sql, 1, func(stage string, err error) string {
		logging.Error("query_datastore_count_failed", "source", source, "stage", stage, "error", err)
		return ""
	}, args...)
	if errResp != nil || len(qr.Rows) != 1 || len(qr.Rows[0]) != 1 {
		return datastoreTotalUnknown
	}
	n, ok := integerValue(qr.Rows[0][0])
	if !ok {
		return datastoreTotalUnknown
	}
	return int(n)
}

// cutLongValues shortens, in place, every text or JSON value in rows
// longer than limit characters to its first limit characters and a
// marker giving the number of characters left out. It returns the
// number of values cut.
func cutLongValues(rows [][]any, limit int) int {
	cut := 0
	for _, row := range rows {
		for i, v := range row {
			var text string
			switch x := v.(type) {
			case string:
				text = x
			case map[string]any, []any:
				text = tsv.FormatValue(x)
			default:
				continue
			}
			if short, ok := cutText(text, limit); ok {
				row[i] = short
				cut++
			}
		}
	}
	return cut
}

// cutText returns s cut to limit characters with a marker, and whether
// it was cut.
func cutText(s string, limit int) (string, bool) {
	if len(s) <= limit {
		return s, false
	}
	runes := []rune(s)
	if len(runes) <= limit {
		return s, false
	}
	return fmt.Sprintf("%s…[+%d chars]", string(runes[:limit]), len(runes)-limit), true
}

// writeDatastoreNotes writes the notes that come before the results:
// that page_size was lowered, and that long values were cut.
func writeDatastoreNotes(sb *strings.Builder, req datastoreRequest, cut int) {
	if req.RequestedPageSize > 0 {
		fmt.Fprintf(sb, "page_size %d is above the maximum of %d; pages hold %d rows.\n",
			req.RequestedPageSize, datastoreMaxPageSize, datastoreMaxPageSize)
	}
	if cut > 0 {
		fmt.Fprintf(sb, "%d values longer than %d characters are cut, marked …[+N chars]; "+
			"name the columns you need in columns to read them whole.\n", cut, datastoreCellChars)
	}
}

// writeDatastorePage writes one page of results under a line giving its
// row range, the total row count when known and, when more rows exist,
// the page to ask for next.
func writeDatastorePage(sb *strings.Builder, qr *queryResult, req datastoreRequest, total int) {
	if len(qr.Rows) == 0 {
		if req.Page > 1 && total > 0 {
			lastPage := (min(total, datastoreMaxRows) + req.PageSize - 1) / req.PageSize
			fmt.Fprintf(sb, "Results (0 rows; page %d is past the end: %s rows match, so the last page is %d):\n%s",
				req.Page, datastoreTotalText(total), lastPage, qr.ResultsTSV)
			return
		}
		fmt.Fprintf(sb, "Results (0 rows):\n%s", qr.ResultsTSV)
		return
	}
	first := (req.Page-1)*req.PageSize + 1
	last := first + len(qr.Rows) - 1
	of := ""
	// The count runs in its own transaction, so rows changing between
	// the two can leave it short of the rows this page proves exist.
	if total != datastoreTotalUnknown && (!qr.WasTruncated || total > last) {
		of = " of " + datastoreTotalText(total)
	}
	switch {
	case qr.WasTruncated:
		fmt.Fprintf(sb, "Results (rows %d-%d%s, more available - use page=%d for the next page):\n%s",
			first, last, of, req.Page+1, qr.ResultsTSV)
	case req.Page == 1:
		fmt.Fprintf(sb, "Results (all %d rows):\n%s", len(qr.Rows), qr.ResultsTSV)
	default:
		fmt.Fprintf(sb, "Results (rows %d-%d%s):\n%s", first, last, of, qr.ResultsTSV)
	}
}

// datastoreTotalText renders a total row count, which a count stopped
// at datastoreMaxRows+1 cannot give exactly beyond datastoreMaxRows.
func datastoreTotalText(total int) string {
	if total > datastoreMaxRows {
		return fmt.Sprintf("more than %d", datastoreMaxRows)
	}
	return strconv.Itoa(total)
}

// explainDatastoreQuery runs EXPLAIN (never ANALYZE, so the statement is
// planned but not executed) with the statement's own parameters and
// returns the plan text.
func explainDatastoreQuery(ctx context.Context, pool *pgxpool.Pool, src datastoreSource, sql string, queryArgs []any) (mcp.ToolResponse, error) {
	qr, errResp := executeQueryWith(ctx, pool, "EXPLAIN "+sql, 0,
		datastoreQueryErrorFormatter(src.Name), queryArgs...)
	if errResp != nil {
		return *errResp, nil
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "Datastore Query Plan: %s\n\n", src.Name)
	for _, row := range qr.Rows {
		for _, v := range row {
			fmt.Fprintf(&sb, "%v\n", v)
		}
	}
	logging.Info("query_datastore_explained", "source", src.Name)
	return mcp.NewToolSuccess(sb.String())
}

// queryDatastoreInputSchema describes query_datastore's parameters.
//
// The web client keeps its own copy of this schema, and of the tool's
// description, in client/src/hooks/chat/chatConstants.ts; change both
// together.
func queryDatastoreInputSchema() mcp.InputSchema {
	properties := map[string]any{}
	for _, part := range []map[string]any{
		datastoreSelectionProperties(),
		datastoreFilterProperties(),
		datastoreShapeProperties(),
		datastorePagingProperties(),
	} {
		maps.Copy(properties, part)
	}
	return mcp.InputSchema{
		Type:       "object",
		Properties: properties,
		Required:   []string{"source"},
	}
}

// datastoreColumnListSchema describes an array of column names.
func datastoreColumnListSchema(description string) map[string]any {
	return map[string]any{
		"type":        "array",
		"items":       map[string]any{"type": "string"},
		"description": description,
	}
}

// datastoreSelectionProperties describes the parameters that pick the
// source, columns, connections and time range.
func datastoreSelectionProperties() map[string]any {
	return map[string]any{
		"source": map[string]any{
			"type":        "string",
			"description": "Source to query, as listed by describe_datastore.",
		},
		"columns": datastoreColumnListSchema("Columns to return. Defaults to every column of the source, with text and JSON values over 200 characters cut; with shape aggregate, the columns to aggregate."),
		"connection_ids": map[string]any{
			"type":        "array",
			"items":       map[string]any{"type": "integer"},
			"description": "Limit to these connection IDs. Omit to cover every connection you can access.",
		},
		"time_start": map[string]any{
			"type":        "string",
			"description": "Start of the time range: a relative duration such as 1h or 7d counted back from time_end, now, or an RFC 3339 timestamp. Metric sources default to one hour before time_end, for every shape including latest; change-tracked probes (pg_settings, pg_hba_file_rules, pg_ident_file_mappings, pg_server_info, pg_extension) store a row only when something changes, so give them a wide time_start such as 30d.",
		},
		"time_end": map[string]any{
			"type":        "string",
			"description": "End of the time range, in the same forms as time_start. Defaults to now for metric sources.",
		},
	}
}

// datastoreFilterProperties describes the filters parameter.
func datastoreFilterProperties() map[string]any {
	return map[string]any{
		"filters": map[string]any{
			"type":        "array",
			"maxItems":    datastoreMaxListItems,
			"description": "Conditions every returned row must meet.",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"column": map[string]any{"type": "string"},
					"op": map[string]any{
						"type": "string",
						"enum": []string{"=", "!=", "<", "<=", ">", ">=", "in", "not in", "like", "is null", "is not null"},
					},
					"value": map[string]any{
						"type":        "string",
						"description": "The value to compare with, written as a string (for example \"app\", \"42\" or \"true\"), for every operator except in, not in, is null and is not null. A time column takes an RFC 3339 timestamp or now.",
					},
					"values": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "The values to match, for in and not in only.",
					},
				},
				"required": []string{"column", "op"},
			},
		},
	}
}

// datastoreShapeProperties describes the shape parameter and the
// parameters of shape aggregate.
func datastoreShapeProperties() map[string]any {
	groupBy := datastoreColumnListSchema("Columns to group by; shape aggregate only.")
	groupBy["maxItems"] = datastoreMaxListItems
	return map[string]any{
		"shape": map[string]any{
			"type":        "string",
			"enum":        []string{datastoreShapeRows, datastoreShapeLatest, datastoreShapeAggregate},
			"description": "rows (default), latest (most recent row per connection and entity within the time window; metric sources only) or aggregate. The time window applies to every shape.",
		},
		"group_by": groupBy,
		"aggregation": map[string]any{
			"type":        "string",
			"enum":        []string{"avg", "sum", "min", "max", "count"},
			"description": "Aggregate function; shape aggregate only.",
		},
		"buckets": map[string]any{
			"type":        "integer",
			"minimum":     1,
			"maximum":     datastoreMaxBuckets,
			"description": "Divide the time range into this many buckets; shape aggregate on a source with a time column only.",
		},
	}
}

// datastorePagingProperties describes the ordering, paging and explain
// parameters.
func datastorePagingProperties() map[string]any {
	return map[string]any{
		"order_by": map[string]any{
			"type":     "array",
			"maxItems": datastoreMaxListItems,
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"column":    map[string]any{"type": "string"},
					"direction": map[string]any{"type": "string", "enum": []string{"asc", "desc"}},
				},
				"required": []string{"column"},
			},
			"description": "Ordering terms. Ties are broken by the row's key columns.",
		},
		"page": map[string]any{
			"type":        "integer",
			"minimum":     1,
			"maximum":     datastoreMaxPage,
			"default":     1,
			"description": "Page of results to return; page * page_size may be at most 100000.",
		},
		"page_size": map[string]any{
			"type":        "integer",
			"minimum":     1,
			"maximum":     datastoreMaxPageSize,
			"default":     datastoreDefaultPageSize,
			"description": "Rows per page; default 50, at most 200.",
		},
		"explain": map[string]any{
			"type":        "boolean",
			"description": "Return the query plan (EXPLAIN, not ANALYZE) instead of rows. Only for callers who can access every connection.",
		},
	}
}
