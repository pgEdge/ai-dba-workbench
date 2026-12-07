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
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgedge/ai-workbench/server/internal/auth"
	"github.com/pgedge/ai-workbench/server/internal/mcp"
	"github.com/pgedge/ai-workbench/server/internal/metrics"
	"github.com/pgedge/ai-workbench/server/internal/tsv"
)

// statementsProbe is the probe whose database_name filter query_metrics
// applies to the statement's own database rather than to the database
// the rows were collected through.
const statementsProbe = "pg_stat_statements"

// QueryMetricsTool creates the query_metrics tool for querying collected metrics.
// The rbacChecker is consulted before any datastore read so that callers cannot
// query metrics for connections they are not permitted to see. A nil checker
// denies every connection (issue #561). A denied connection is audited
// through record as metrics.read (issue #706).
func QueryMetricsTool(pool *pgxpool.Pool, rbacChecker *auth.RBACChecker, record DenialRecorder) Tool {
	return Tool{
		Definition: mcp.Tool{
			Name: "query_metrics",
			Description: `Query collected metrics from the datastore with time-based aggregation.

<database_context>
This tool queries the DATASTORE to retrieve historical metrics collected by the
collector from monitored PostgreSQL servers. Data is aggregated into time buckets
for efficient analysis and visualization.
</database_context>

<important_behavior>
ALWAYS check pg://connection_info first to find the current connection.

If a connection IS selected (connected: true):
- Omit connection_id to use the current connection automatically
- "My database" or "the database" means the currently selected connection

If NO connection is selected (connected: false):
- DO NOT arbitrarily pick connections to analyze
- ASK the user which connection they want: "You don't have a database selected. Which would you like me to analyze?"
- Only proceed after the user specifies which connection(s) to query

NEVER silently query multiple connections without explicit user consent.
</important_behavior>

<usecase>
Use this tool to:
- Analyze performance trends over time (CPU, memory, I/O, queries)
- Identify patterns in database activity
- Investigate historical issues (slow queries, resource spikes)
- Compare metrics across time periods
- Monitor replication lag and other operational metrics
</usecase>

<parameters>
- probe_name: (required) Name of the probe (from list_probes)
- connection_id: ID of the monitored connection. OMIT this parameter to use the currently
  selected connection. Only specify explicitly for cross-connection analysis.
- time_start: Start of time range (ISO 8601 format or relative: "1h", "24h", "7d")
- time_end: End of time range (ISO 8601 or "now", default: now)
- buckets: Number of time buckets, 1-500, ending at time_end (exclusive).
  The width is rounded up to whole seconds, so the result can hold fewer
  (1h in 500: 450 of 8s), and when it does not divide the range the
  first bucket starts up to one width before time_start. Default: about
  60 or fewer, of a round width for the range (24h: 30 minutes; 7d:
  3 hours) and never narrower than the probe's collection interval
- metrics: Comma-separated list of metric columns (default: all numeric columns).
  Alert metric names such as pg_stat_database.deadlocks_delta are not columns; get_alert_rules and get_metric_baselines give each one's query_metrics_source.
- series: true or false. Default: true when metrics is given or the probe
  has at most 8 metrics, otherwise false and only the summary is returned
- database_name: Filter by database name (for database-scoped probes). For
  pg_stat_statements it keeps the statements that ran in that database;
  without it the figures cover every database on the server.
- schema_name: Filter by schema name (for table/index probes)
- table_name: Filter by table name (for table/index probes)
- aggregation: "avg", "sum", "min", "max", "last" (default: "avg")
</parameters>

<output>
A header line with the window, bucket count and width, and how many buckets
hold data; then a TSV summary, one row per metric: min, max and the bucket
each occurred in, avg, last, and rise (the largest change between consecutive
buckets, where a counter spikes) with its bucket. These are figures of the
bucket values, so a spike shorter than a bucket shows diluted; unless
aggregation is max, peak and peak_at give the highest single sample and its
bucket. The summary usually answers "was there a spike, when and how big"
alone. Then, when series is on, TSV with bucket_time and one column per
metric. Times are UTC; values have 6 significant digits; interval metrics
are in seconds.
</output>

<examples>
- query_metrics(probe_name="pg_stat_database", time_start="24h") - uses current connection
- query_metrics(probe_name="pg_stat_statements", time_start="1h", metrics="total_exec_time,calls")
- query_metrics(probe_name="pg_sys_cpu_info", connection_id=5, time_start="7d") - specific connection
</examples>

<rate_limit_awareness>
Start with the default call and read the summary. To see the shape around a
peak, name the metrics you need and narrow time_start/time_end to that
window rather than raising buckets.
</rate_limit_awareness>`,
			CompactDescription: `Query time-series metrics from the datastore with time bucketing and aggregation. Requires probe_name (from list_probes). Returns a summary per metric (min, max, avg, last, largest rise, highest single sample, and when) that usually answers alone; the per-bucket series comes with it when metrics names the columns you need (or series is true). Supports avg/sum/min/max/last aggregation; filter by database_name, schema_name, or table_name.`,
			InputSchema: mcp.InputSchema{
				Type: "object",
				Properties: map[string]any{
					"probe_name": map[string]any{
						"type":        "string",
						"description": "Name of the probe to query (from list_probes output)",
					},
					"connection_id": map[string]any{
						"type":        "integer",
						"description": "ID of the monitored connection to query metrics for. If not specified, uses the currently selected connection.",
					},
					"time_start": map[string]any{
						"type":        "string",
						"description": "Start of time range. ISO 8601 format (2024-01-15T10:00:00Z) or relative duration (1h, 24h, 7d, 30d). Default: 1h",
						"default":     "1h",
					},
					"time_end": map[string]any{
						"type":        "string",
						"description": "End of time range. ISO 8601 format or 'now'. Default: now",
						"default":     "now",
					},
					"buckets": map[string]any{
						"type":        "integer",
						"description": "Number of time buckets for aggregation (1-500). Default: at most 60, scaled to the time range and never narrower than the probe's interval",
						"minimum":     1,
						"maximum":     500,
					},
					"metrics": map[string]any{
						"type":        "string",
						"description": "Comma-separated list of metric columns to include. Default: all numeric columns. Alert metric names such as pg_stat_database.deadlocks_delta are not columns; get_alert_rules and get_metric_baselines give each one's query_metrics_source.",
					},
					"series": map[string]any{
						"type":        "boolean",
						"description": "Return the value in each bucket after the summary. Default: true when metrics is given or the probe has at most 8 metrics",
					},
					"database_name": map[string]any{
						"type":        "string",
						"description": "Filter by database name (for database-scoped probes). For pg_stat_statements, the database the statements ran in.",
					},
					"schema_name": map[string]any{
						"type":        "string",
						"description": "Filter by schema name (for table/index probes)",
					},
					"table_name": map[string]any{
						"type":        "string",
						"description": "Filter by table name (for table/index probes)",
					},
					"aggregation": map[string]any{
						"type":        "string",
						"description": "Aggregation function: avg, sum, min, max, last. Default: avg",
						"default":     "avg",
						"enum":        []string{"avg", "sum", "min", "max", "last"},
					},
				},
				Required: []string{"probe_name"},
			},
		},
		Handler: func(args map[string]any) (mcp.ToolResponse, error) {
			if pool == nil {
				return mcp.NewToolError("Datastore not configured. The query_metrics tool requires a datastore connection.")
			}

			// Extract context from args (injected by registry.Execute)
			ctx, ok := args["__context"].(context.Context)
			if !ok {
				ctx = context.Background()
			}

			// Parse required parameters
			probeName, pok := args["probe_name"].(string)
			if !pok || probeName == "" {
				return mcp.NewToolError("Missing or invalid 'probe_name' parameter")
			}

			if !metrics.IsValidIdentifier(probeName) {
				return mcp.NewToolError(invalidProbeNameMessage(probeName))
			}

			connectionID, valid := connectionIDValue(args["connection_id"])
			if !valid {
				return mcp.NewToolError("Missing or invalid 'connection_id' parameter. If you haven't selected a database connection, use list_connections to find available connection IDs, then specify connection_id explicitly.")
			}

			// RBAC: verify the caller may access this connection before any
			// datastore read. Combined with the unified error below, this
			// prevents the tool from being used to enumerate connection IDs
			// or names the caller cannot see.
			canAccess, _ := rbacChecker.CanAccessConnection(ctx, connectionID)
			if !canAccess {
				record.deny(ctx, deniedActionMetricsRead,
					connectionDenialTarget(connectionID), connectionAccessDenied)
				return mcp.NewToolError("connection not found or not accessible")
			}

			// Verify the connection_id exists in the connections table.
			// On missing or error return a generic message; never echo the
			// list of valid IDs/names, which would leak visibility.
			var connName string
			err := pool.QueryRow(ctx, "SELECT name FROM connections WHERE id = $1 AND deleted_at IS NULL", connectionID).Scan(&connName)
			if err != nil {
				return mcp.NewToolError("connection not found or not accessible")
			}

			// Parse time range
			timeStart, timeEnd, err := parseTimeRange(args)
			if err != nil {
				return mcp.NewToolError("Invalid time range: " + err.Error())
			}

			// Parse buckets; zero means the default, chosen once the
			// probe is known.
			buckets := 0
			if bucketsVal, ok := args["buckets"]; ok {
				b, err := parseIntArg(args, "buckets")
				if err == nil && b > 0 && b <= 500 {
					buckets = b
				} else if bucketsVal != nil {
					return mcp.NewToolError("Invalid 'buckets' parameter: must be between 1 and 500")
				}
			}

			series, seriesSet := false, false
			if v, ok := args["series"]; ok && v != nil {
				b, isBool := v.(bool)
				if !isBool {
					return mcp.NewToolError("Invalid 'series' parameter: must be true or false")
				}
				series, seriesSet = b, true
			}

			// Parse aggregation function (default: avg)
			aggregation := "avg"
			if aggVal, ok := args["aggregation"].(string); ok && aggVal != "" {
				aggVal = strings.ToLower(aggVal)
				if !metrics.IsValidAggregation(aggVal) {
					return mcp.NewToolError("Invalid 'aggregation' parameter: must be one of avg, sum, min, max, last")
				}
				aggregation = aggVal
			}

			// Verify probe exists
			exists, err := metrics.ProbeExists(ctx, pool, probeName)
			if err != nil {
				return mcp.NewToolError(fmt.Sprintf("Failed to verify probe: %v", err))
			}
			if !exists {
				// A failed listing only loses the names from the message.
				var names []string
				if rels, lerr := metrics.ListProbeRelations(ctx, pool); lerr == nil {
					for _, rel := range rels {
						names = append(names, rel.Name)
					}
				}
				return mcp.NewToolError(probeNotFoundMessage(probeName, names))
			}

			// Get metric columns from the probe
			metricCols, colTypes, err := metrics.GetProbeMetricColumns(ctx, pool, probeName)
			if err != nil {
				return mcp.NewToolError(fmt.Sprintf("Failed to get probe columns: %v", err))
			}

			// Filter to requested metrics if specified
			metricsArg, isString := args["metrics"].(string)
			namedMetrics := isString && metricsArg != ""
			if namedMetrics {
				requestedMetrics := strings.Split(metricsArg, ",")
				filteredCols := []string{}
				var unknown []string
				for _, m := range requestedMetrics {
					m = strings.TrimSpace(m)
					if !containsName(metricCols, m) {
						unknown = append(unknown, m)
						continue
					}
					filteredCols = append(filteredCols, m)
				}
				if len(unknown) > 0 {
					return mcp.NewToolError(metricNamesError(unknown, probeName, metricCols))
				}
				metricCols = filteredCols
			}

			if len(metricCols) == 0 {
				return mcp.NewToolError(fmt.Sprintf("No numeric metrics found in probe '%s'. Use describe_probe to see available columns.", probeName))
			}

			// Build the aggregated query using shared package
			filters := metrics.MetricFilters{}
			if dbName, fok := args["database_name"].(string); fok && dbName != "" && probeName == statementsProbe {
				// pg_stat_statements is server-wide and its database_name
				// is the database the collector read it through, which can
				// change between collections (GitHub issue #762), so the
				// name selects the statements that ran in that database,
				// resolved from dbid as the Top Queries list resolves it.
				names, err := metrics.LookupStatementDatabases(ctx, pool, connectionID)
				if err != nil {
					return mcp.NewToolError(fmt.Sprintf("Failed to resolve database_name: %v", err))
				}
				filters.StatementDatabase = metrics.NewStatementDatabaseFilter(dbName, names)
			} else if fok && dbName != "" {
				filters.DatabaseName = dbName
				// Resolve which column name this probe uses for database filtering
				dbCol, err := metrics.ResolveDatabaseColumn(ctx, pool, probeName)
				if err != nil {
					return mcp.NewToolError(fmt.Sprintf("Failed to resolve database column: %v", err))
				}
				filters.DatabaseColumn = dbCol
			}
			if schemaName, fok := args["schema_name"].(string); fok && schemaName != "" {
				filters.SchemaName = schemaName
			}
			if tableName, fok := args["table_name"].(string); fok && tableName != "" {
				filters.TableName = tableName
			}
			if !seriesSet {
				series = namedMetrics || len(metricCols) <= queryMetricsSeriesMetrics
			}
			if buckets == 0 {
				// A failed lookup only loses the floor at the probe's
				// interval.
				interval, ierr := queryMetricsProbeInterval(ctx, pool, probeName, []int{connectionID})
				if ierr != nil {
					interval = 0
				}
				buckets = queryMetricsDefaultBucketCount(timeEnd.Sub(timeStart), interval)
			}
			// A bucket's average hides a spike shorter than the bucket,
			// so the summary also gives each metric's highest sample,
			// read in the same query as each bucket's max; with
			// aggregation max the buckets already hold it.
			withPeaks := aggregation != "max"
			build := metrics.BuildMetricsQuery
			if withPeaks {
				build = metrics.BuildMetricsPeakQuery
			}
			query, queryArgs, err := build(probeName, metricCols, colTypes, connectionID, timeStart, timeEnd, buckets, aggregation, filters)
			if err != nil {
				return mcp.NewToolError(fmt.Sprintf("Failed to build query: %v", err))
			}

			columns := len(metricCols)
			if withPeaks {
				columns *= 2
			}
			times, values, err := queryMetricBuckets(ctx, pool, query, queryArgs, columns)
			if err != nil {
				return mcp.NewToolError(fmt.Sprintf("Failed to query metrics: %v", err))
			}
			var peakValues [][]any
			if withPeaks {
				values, peakValues = splitPeakColumns(values, len(metricCols))
			}
			// A bucket's last sample can be NULL when its max is not, so
			// a bucket with only a peak still holds data.
			withData := 0
			for r, row := range values {
				if peakValues != nil {
					row = append(row[:len(row):len(row)], peakValues[r]...)
				}
				for _, v := range row {
					if v != nil {
						withData++
						break
					}
				}
			}
			if withData == 0 {
				return mcp.NewToolSuccess(fmt.Sprintf("No metrics data found for probe '%s' in the specified time range.", probeName))
			}

			var peaks []metricSummary
			if withPeaks {
				peaks = summarizeMetrics(times, peakValues, len(metricCols))
			}

			width := metrics.BucketWidth(timeStart, timeEnd, buckets)
			var sb strings.Builder
			fmt.Fprintf(&sb, "Probe: %s | Connection: %d | Time: %s to %s | Buckets: %d x %s | Aggregation: %s\n",
				probeName, connectionID,
				formatUTC(metrics.AlignedWindowStart(timeStart, timeEnd, buckets)),
				formatUTC(timeEnd),
				len(times), shortDuration(width), aggregation)
			sb.WriteString(metricsSummaryIntro(withData, len(times), width, aggregation,
				peaks != nil, hasIntervalMetric(metricCols, colTypes)))
			writeMetricsSummary(&sb, metricCols, summarizeMetrics(times, values, len(metricCols)), peaks)

			if !series {
				sb.WriteString("\n")
				sb.WriteString(seriesOmittedNote(len(metricCols)))
				return mcp.NewToolSuccess(sb.String())
			}

			sb.WriteString("\nbucket_time")
			for _, col := range metricCols {
				sb.WriteString("\t")
				sb.WriteString(col)
			}
			sb.WriteString("\n")
			for r, row := range values {
				sb.WriteString(formatUTC(times[r]))
				for _, v := range row {
					sb.WriteString("\t")
					sb.WriteString(roundedMetricValue(v))
				}
				sb.WriteString("\n")
			}
			fmt.Fprintf(&sb, "\n(%d rows)\n", len(times))

			return mcp.NewToolSuccess(sb.String())
		},
	}
}

// queryMetricBuckets runs a bucketed metrics query and returns each
// bucket's time and its columns values, nil where the bucket holds
// none.
func queryMetricBuckets(ctx context.Context, pool *pgxpool.Pool, query string, args []any, columns int) ([]time.Time, [][]any, error) {
	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("query: %w", err)
	}
	defer rows.Close()

	var times []time.Time
	var values [][]any
	for rows.Next() {
		var bucketTime time.Time
		row := make([]any, columns)
		ptrs := make([]any, columns+1)
		ptrs[0] = &bucketTime
		for i := range row {
			ptrs[i+1] = &row[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, nil, fmt.Errorf("scan row: %w", err)
		}
		times = append(times, bucketTime)
		values = append(values, row)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate rows: %w", err)
	}
	return times, values, nil
}

// splitPeakColumns splits each row of a peak query into its first
// metricCount values, the aggregated buckets, and the rest, each
// bucket's max.
func splitPeakColumns(rows [][]any, metricCount int) (values, peaks [][]any) {
	values = make([][]any, len(rows))
	peaks = make([][]any, len(rows))
	for i, row := range rows {
		values[i], peaks[i] = row[:metricCount:metricCount], row[metricCount:]
	}
	return values, peaks
}

// queryMetricsProbeInterval resolves a probe's collection interval; a
// variable so that tests can stand in for probe_configs.
var queryMetricsProbeInterval = metrics.ResolveProbeInterval

// parseIntArg parses an integer argument from the args map
func parseIntArg(args map[string]any, name string) (int, error) {
	val, ok := args[name]
	if !ok {
		return 0, fmt.Errorf("parameter not found")
	}

	switch v := val.(type) {
	case float64:
		return int(v), nil
	case int:
		return v, nil
	case int64:
		return int(v), nil
	default:
		return 0, fmt.Errorf("invalid type: expected number")
	}
}

// parseTimeRange parses time_start and time_end from args
func parseTimeRange(args map[string]any) (time.Time, time.Time, error) {
	now := time.Now().UTC()
	timeEnd := now

	// Parse time_end
	if endStr, ok := args["time_end"].(string); ok && endStr != "" && endStr != "now" {
		parsed, err := parseTimeArg(endStr)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("invalid time_end: %w", err)
		}
		timeEnd = parsed
	}

	// Parse time_start (default: 1 hour ago)
	timeStart := timeEnd.Add(-1 * time.Hour)
	if startStr, ok := args["time_start"].(string); ok && startStr != "" {
		// Check for relative duration (e.g., "1h", "24h", "7d")
		if dur, err := parseRelativeDuration(startStr); err == nil {
			timeStart = timeEnd.Add(-dur)
		} else {
			// Try parsing as absolute time
			parsed, err := parseTimeArg(startStr)
			if err != nil {
				return time.Time{}, time.Time{}, fmt.Errorf("invalid time_start: %w", err)
			}
			timeStart = parsed
		}
	}

	if timeStart.After(timeEnd) {
		return time.Time{}, time.Time{}, fmt.Errorf("time_start must be before time_end")
	}

	return timeStart, timeEnd, nil
}

// parseRelativeDuration parses relative duration strings like "1h", "24h", "7d", "30d"
func parseRelativeDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return 0, fmt.Errorf("empty duration")
	}

	// Handle day suffix
	if strings.HasSuffix(s, "d") {
		days := strings.TrimSuffix(s, "d")
		var d int
		if _, err := fmt.Sscanf(days, "%d", &d); err != nil || d <= 0 {
			return 0, fmt.Errorf("invalid duration: %s", s)
		}
		return time.Duration(d) * 24 * time.Hour, nil
	}

	// Use standard Go duration parsing for h, m, s
	return time.ParseDuration(s)
}

// parseTimeArg parses an absolute time argument
func parseTimeArg(s string) (time.Time, error) {
	// Try common formats
	formats := []string{
		time.RFC3339,
		time.RFC3339Nano,
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
		"2006-01-02",
	}

	for _, format := range formats {
		if t, err := time.Parse(format, s); err == nil {
			return t.UTC(), nil
		}
	}

	return time.Time{}, fmt.Errorf("unable to parse time: %s", s)
}

// formatMetricValue formats a metric value for TSV output.
// Handles pointer dereferencing and delegates to tsv.FormatValue for type conversion.
func formatMetricValue(v any) string {
	if v == nil {
		return ""
	}

	// Dereference pointer if needed (common when scanning database rows)
	if ptr, ok := v.(*any); ok {
		if ptr == nil || *ptr == nil {
			return ""
		}
		return formatMetricValue(*ptr)
	}

	// Delegate to the centralized TSV formatting function
	return tsv.FormatValue(v)
}
