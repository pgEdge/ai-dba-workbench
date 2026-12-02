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
	"github.com/pgedge/ai-workbench/server/internal/tsv"
)

// GetAlertHistoryTool creates the get_alert_history tool for querying historic alerts.
//
// The visibilityLister argument is used to resolve the set of connections
// the caller may see. It may be nil in unit tests or when no datastore is
// configured; auth.RBACChecker.VisibleConnectionIDs tolerates a nil lister
// by falling back to group/token-granted IDs only.
func GetAlertHistoryTool(pool *pgxpool.Pool, rbacChecker *auth.RBACChecker, visibilityLister auth.ConnectionVisibilityLister, record DenialRecorder) Tool {
	return Tool{
		Definition: mcp.Tool{
			Name: "get_alert_history",
			Description: `Query alerts for monitored connections.

<database_context>
This tool queries the DATASTORE to retrieve alerts that have been triggered
for monitored PostgreSQL servers. Use this to check current alert status or
analyze historical alert patterns.
</database_context>

<important_behavior>
ALWAYS check pg://connection_info first to find the current connection.

If a connection IS selected (connected: true):
- Specify connection_id to filter alerts for that connection
- "My database" or "the database" means the currently selected connection

If NO connection is selected (connected: false):
- Omit connection_id to see alerts across ALL accessible connections
- The user can also specify a connection_id to filter to one connection

When connection_id is omitted, returns alerts across all connections the
user has access to. Each row includes connection_id and connection_name
so you can identify which connection each alert belongs to.

System alerts concern the Workbench itself rather than a monitored server,
for example anomaly detection running degraded because an embedding or
reasoning LLM provider keeps failing. They appear only when connection_id
is omitted, with an empty connection_id and the connection_name
"AI DBA Workbench alerter".
</important_behavior>

<critical_status_behavior>
When the user asks about "active alerts", "current alerts", or "alerting servers":
- ALWAYS use status="active" - this returns ALL active alerts regardless of age
- Do NOT apply a time filter for active alerts

When the user asks about "alert history", "past alerts", or "recent alerts":
- Use status="all" or omit status to see all alerts
- Apply time_start filter as needed (default: 7 days)

When the user asks about a specific moment or period, bound it with both
time_start and time_end (e.g. an hour either side) rather than paging back
from now.

time_start and time_end are IGNORED when status="active" because active
alerts should always be shown regardless of when they were triggered.
</critical_status_behavior>

<parameters>
- connection_id: (optional) ID of a monitored connection. Omit to return alerts across all accessible connections.
- status: Filter by alert status. Values: "active", "cleared", "acknowledged", "all". Default: "all". IMPORTANT: Use "active" when checking for current/active alerts.
- rule_id: (optional) Filter to alerts from a specific alert rule
- metric_name: (optional) Filter to alerts for a specific metric
- time_start: Start of time range: a relative duration (24h, 7d) counted back from time_end, or from now without one, or ISO 8601 (default: 7d). IGNORED when status="active".
- time_end: (optional) End of time range, RFC 3339 (default: now). IGNORED when status="active".
- limit: Maximum results to return (default: 50, max: 100)
- offset: Number of matching alerts to skip, for paging (default: 0). Use the offset the summary line gives.
</parameters>

<output>
The second line summarizes the page: "Showing all N matching alerts" when
every match is shown, otherwise "Showing alerts A-B of N matching" with
"more available - use offset=B for next page" while more remain. Alerts
are newest first, so if the alert you want is older than the last row
shown, fetch the next page rather than concluding it did not fire.

Returns TSV data with:
- connection_id: Connection ID (included when querying across all connections; empty for a system alert)
- connection_name: Connection name (included when querying across all connections; "AI DBA Workbench alerter" for a system alert)
- id: Alert ID
- triggered_at: When the alert was triggered
- severity: Alert severity (info, warning, critical)
- title: Alert title
- metric_value: The metric value that triggered the alert
- threshold_value: The threshold that was exceeded
- status: Current status (active, cleared, acknowledged)
- cleared_at: When the alert was cleared (if applicable)
- false_positive: Whether the alert was marked as a false positive (true/false, empty if not acknowledged)
- acknowledged_by: Username of who acknowledged the alert (empty if not acknowledged)
- notes: Acknowledgment notes/message (empty if not acknowledged)
</output>

<examples>
- get_alert_history(status="active") - ALL active alerts across all connections (no time filter)
- get_alert_history() - all alerts across all connections from last 7 days
- get_alert_history(time_start="24h") - all alerts from last 24 hours across all connections
- get_alert_history(status="active", connection_id=33) - active alerts for specific connection
- get_alert_history(rule_id=5, time_start="30d") - specific rule, last 30 days
- get_alert_history(time_start="2026-11-21T17:00:00Z", time_end="2026-11-21T19:00:00Z") - alerts around a specific moment
</examples>`,
			CompactDescription: `Query alert history for monitored connections. Omit connection_id to see alerts across all accessible connections. Filter by status (active/cleared/acknowledged), time range (time_start/time_end), metric name, or rule ID. Defaults to last 7 days; a relative time_start counts back from time_end. Bound both ends to check a specific moment.`,
			InputSchema: mcp.InputSchema{
				Type: "object",
				Properties: map[string]any{
					"connection_id": map[string]any{
						"type":        "integer",
						"description": "ID of a monitored connection. Omit to return alerts across all accessible connections.",
					},
					"status": map[string]any{
						"type":        "string",
						"description": "Filter by alert status. Use 'active' to see all currently active alerts (ignores time_start). Values: active, cleared, acknowledged, all. Default: all",
						"enum":        []string{"active", "cleared", "acknowledged", "all"},
						"default":     "all",
					},
					"rule_id": map[string]any{
						"type":        "integer",
						"description": "Filter to alerts from a specific alert rule ID.",
					},
					"metric_name": map[string]any{
						"type":        "string",
						"description": "Filter to alerts for a specific metric name.",
					},
					"time_start": map[string]any{
						"type":        "string",
						"description": "Start of time range. Relative duration (24h, 7d, 30d), counted back from time_end or from now without one, or ISO 8601 format. Default: 7d. IGNORED when status='active'.",
						"default":     "7d",
					},
					"time_end": map[string]any{
						"type":        "string",
						"description": "End of time range, RFC 3339 (e.g. 2026-11-21T19:00:00Z). Default: now. Set with time_start to check a specific moment. IGNORED when status='active'.",
					},
					"limit": map[string]any{
						"type":        "integer",
						"description": "Maximum number of results to return (1-100). Default: 50",
						"default":     50,
						"minimum":     1,
						"maximum":     100,
					},
					"offset": map[string]any{
						"type":        "integer",
						"description": "Number of matching alerts to skip, for paging. The summary line gives the offset of the next page. Default: 0",
						"default":     0,
						"minimum":     0,
					},
				},
				Required: []string{},
			},
		},
		Handler: func(args map[string]any) (mcp.ToolResponse, error) {
			if pool == nil {
				return mcp.NewToolError("Datastore not configured. The get_alert_history tool requires a datastore connection.")
			}

			// Extract context from args (injected by registry.Execute)
			ctx, ok := args["__context"].(context.Context)
			if !ok {
				ctx = context.Background()
			}

			// Determine whether we are querying a single connection or all accessible connections
			singleConnection := false
			var connectionID int
			var connName string
			if hasConnectionID(args) {
				var valid bool
				connectionID, valid = connectionIDValue(args["connection_id"])
				if !valid {
					return mcp.NewToolError("Invalid 'connection_id' parameter: must be a positive integer. Use list_connections to find available connection IDs.")
				}
				singleConnection = true

				// RBAC: check access before looking the connection up, so
				// missing and forbidden IDs give the same response.
				name, resp := resolveAccessibleConnection(ctx, pool, rbacChecker, visibilityLister, record, deniedActionConnectionRead, connectionID)
				if resp != nil {
					return *resp, nil
				}
				connName = name
			}

			// Build accessible connection filter for multi-connection mode.
			// VisibleConnectionIDs honors ownership and sharing in addition
			// to group/token grants, and returns an explicit
			// allConnections flag so callers cannot confuse "full access"
			// with "no grants".
			//
			// System alerts belong to no connection, so connection grants
			// do not govern them; CanSeeSystemAlerts does, failing closed
			// (GitHub issue #582). A nil checker denies both, as every
			// RBACChecker method does.
			var accessibleIDs []int
			allConnections := true
			includeSystem := !singleConnection
			if !singleConnection {
				ids, all, err := rbacChecker.VisibleConnectionIDs(ctx, visibilityLister)
				if err != nil {
					return mcp.NewToolError(fmt.Sprintf("Failed to resolve accessible connections: %v", err))
				}
				accessibleIDs = ids
				allConnections = all
				includeSystem = rbacChecker.CanSeeSystemAlerts(ctx)
				if !allConnections && len(accessibleIDs) == 0 && !includeSystem {
					return mcp.NewToolSuccess("No alerts found. You do not have access to any connections.")
				}
			}

			// Parse optional rule_id
			var ruleID *int
			if _, ok := args["rule_id"]; ok {
				rid, err := parseIntArg(args, "rule_id")
				if err != nil {
					return mcp.NewToolError("Invalid 'rule_id' parameter: must be an integer")
				}
				ruleID = &rid
			}

			// Parse optional metric_name
			var metricName *string
			if mn, ok := args["metric_name"].(string); ok && mn != "" {
				metricName = &mn
			}

			// Parse status filter (default: "all")
			statusFilter := "all"
			if s, ok := args["status"].(string); ok && s != "" {
				s = strings.ToLower(s)
				validStatuses := map[string]bool{"active": true, "cleared": true, "acknowledged": true, "all": true}
				if !validStatuses[s] {
					return mcp.NewToolError("Invalid 'status' parameter: must be one of 'active', 'cleared', 'acknowledged', or 'all'")
				}
				statusFilter = s
			}

			// Parse time_start and time_end - both IGNORED when status="active"
			var timeStart, timeEnd *time.Time
			if statusFilter != "active" {
				var resp *mcp.ToolResponse
				var err error
				timeStart, timeEnd, resp, err = parseAlertHistoryWindow(args, time.Now().UTC())
				if resp != nil {
					return *resp, err
				}
			}

			// Parse limit (default: 50, max: 100)
			limit := 50
			if limitVal, ok := args["limit"]; ok {
				l, err := parseIntArg(args, "limit")
				if err == nil && l > 0 && l <= 100 {
					limit = l
				} else if limitVal != nil {
					return mcp.NewToolError("Invalid 'limit' parameter: must be between 1 and 100")
				}
			}

			// Parse offset (default: 0)
			offset := 0
			if offsetVal, ok := args["offset"]; ok {
				o, err := parseIntArg(args, "offset")
				if err == nil && o >= 0 {
					offset = o
				} else if offsetVal != nil {
					return mcp.NewToolError("Invalid 'offset' parameter: must be a non-negative integer")
				}
			}

			// Convert statusFilter for query - use nil for "all" to skip status check
			var statusParam *string
			if statusFilter != "all" {
				statusParam = &statusFilter
			}

			if singleConnection {
				return alertHistorySingleConnection(ctx, pool, connectionID, connName,
					timeStart, timeEnd, statusParam, statusFilter, ruleID, metricName, limit, offset)
			}
			return alertHistoryAllConnections(ctx, pool, allConnections, accessibleIDs, includeSystem,
				timeStart, timeEnd, statusParam, statusFilter, ruleID, metricName, limit, offset)
		},
	}
}

// alertHistorySingleWhere filters the single-connection query and its
// count alike, so the total matches the rows the query pages through.
const alertHistorySingleWhere = `
        WHERE a.connection_id = $1
          AND ($2::timestamptz IS NULL OR a.triggered_at >= $2)
          AND ($3::text IS NULL OR $3 = 'all' OR a.status = $3)
          AND ($4::bigint IS NULL OR a.rule_id = $4)
          AND ($5::text IS NULL OR a.metric_name = $5)
          AND ($6::timestamptz IS NULL OR a.triggered_at <= $6)`

// alertHistorySingleConnection queries alerts for a single connection (original behavior)
func alertHistorySingleConnection(
	ctx context.Context, pool *pgxpool.Pool,
	connectionID int, connName string,
	timeStart, timeEnd *time.Time, statusParam *string, statusFilter string,
	ruleID *int, metricName *string, limit, offset int,
) (mcp.ToolResponse, error) {
	query := `
        SELECT a.id, a.triggered_at, a.severity, a.title, a.description, a.metric_name,
               a.metric_value, a.threshold_value, a.operator, a.status, a.cleared_at,
               ack.false_positive, ack.acknowledged_by, ack.message
        FROM alerts a
        LEFT JOIN LATERAL (
            SELECT acknowledged_at, acknowledged_by, message, false_positive
            FROM alert_acknowledgments
            WHERE alert_id = a.id
            ORDER BY acknowledged_at DESC
            LIMIT 1
        ) ack ON true
` + alertHistorySingleWhere + `
        ORDER BY a.triggered_at DESC, a.id DESC
        LIMIT $7 OFFSET $8
    `
	countQuery := `SELECT count(*) FROM alerts a` + alertHistorySingleWhere

	rows, err := pool.Query(ctx, query, connectionID, timeStart, statusParam, ruleID, metricName, timeEnd, limit, offset)
	if err != nil {
		return mcp.NewToolError(fmt.Sprintf("Failed to query alerts: %v", err))
	}
	defer rows.Close()

	var head, sb strings.Builder
	timeInfo := alertHistoryTimeInfo(timeStart, timeEnd)
	fmt.Fprintf(&head, "Alerts | Connection: %d (%s) | Status: %s | Time: %s | Limit: %d\n",
		connectionID, connName, statusFilter, timeInfo, limit)

	// Header
	sb.WriteString("id\ttriggered_at\tseverity\ttitle\tmetric_value\tthreshold_value\tstatus\tcleared_at\tfalse_positive\tacknowledged_by\tnotes\n")

	// Data rows
	rowCount := 0
	for rows.Next() {
		var (
			id             int64
			triggeredAt    time.Time
			severity       string
			title          string
			description    string
			metricNameVal  *string
			metricValue    *float64
			thresholdValue *float64
			operator       *string
			status         string
			clearedAt      *time.Time
			falsePositive  *bool
			acknowledgedBy *string
			ackMessage     *string
		)

		if err := rows.Scan(&id, &triggeredAt, &severity, &title, &description,
			&metricNameVal, &metricValue, &thresholdValue, &operator, &status, &clearedAt,
			&falsePositive, &acknowledgedBy, &ackMessage); err != nil {
			return mcp.NewToolError(fmt.Sprintf("Failed to scan row: %v", err))
		}

		// Format row
		fmt.Fprintf(&sb, "%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			id,
			triggeredAt.Format(time.RFC3339),
			severity,
			tsv.FormatValue(title),
			formatOptionalFloat(metricValue),
			formatOptionalFloat(thresholdValue),
			status,
			formatOptionalTime(clearedAt),
			formatOptionalBool(falsePositive),
			formatOptionalString(acknowledgedBy),
			formatOptionalStringEscaped(ackMessage))
		rowCount++
	}

	if err := rows.Err(); err != nil {
		return mcp.NewToolError(fmt.Sprintf("Error iterating results: %v", err))
	}

	rows.Close()

	noneMsg := fmt.Sprintf("No alerts found for connection %d (%s) with status='%s' in the specified time range.", connectionID, connName, statusFilter)
	if statusFilter == "active" {
		noneMsg = fmt.Sprintf("No active alerts for connection %d (%s).", connectionID, connName)
	}
	return finishAlertHistory(ctx, pool, countQuery,
		[]any{connectionID, timeStart, statusParam, ruleID, metricName, timeEnd},
		&head, &sb, rowCount, limit, offset, noneMsg)
}

// systemAlertConnectionName labels a system alert, which belongs to no
// connection, in the connection_name column. It matches the server name
// the alerter gives system alerts in notifications.
const systemAlertConnectionName = "AI DBA Workbench alerter"

// alertHistoryAllConnections queries alerts across all accessible
// connections, and the system alerts too when includeSystem is set.
func alertHistoryAllConnections(
	ctx context.Context, pool *pgxpool.Pool,
	allConnections bool, accessibleIDs []int, includeSystem bool,
	timeStart, timeEnd *time.Time, statusParam *string, statusFilter string,
	ruleID *int, metricName *string, limit, offset int,
) (mcp.ToolResponse, error) {
	// Build connection filter clause
	connFilter, connArgs := buildConnectionFilter("a.connection_id", allConnections, accessibleIDs)

	// Build the parameterised query; the system alert switch follows the
	// connection args, and the other parameters follow it. A connection
	// alert still needs its connection row, as under the inner join this
	// query used before system alerts existed.
	systemIdx := len(connArgs) + 1
	paramIdx := systemIdx + 1
	const fromConnections = `
        FROM alerts a
        LEFT JOIN connections c ON c.id = a.connection_id AND c.deleted_at IS NULL`
	where := fmt.Sprintf(`
        WHERE ((c.id IS NOT NULL AND %s)
               OR ($%d::boolean AND a.alert_type = 'system' AND a.connection_id IS NULL))
          AND ($%d::timestamptz IS NULL OR a.triggered_at >= $%d)
          AND ($%d::text IS NULL OR $%d = 'all' OR a.status = $%d)
          AND ($%d::bigint IS NULL OR a.rule_id = $%d)
          AND ($%d::text IS NULL OR a.metric_name = $%d)
          AND ($%d::timestamptz IS NULL OR a.triggered_at <= $%d)`,
		connFilter, systemIdx,
		paramIdx, paramIdx,
		paramIdx+1, paramIdx+1, paramIdx+1,
		paramIdx+2, paramIdx+2,
		paramIdx+3, paramIdx+3,
		paramIdx+4, paramIdx+4,
	)
	// The count needs no acknowledgement, so it skips the lateral join.
	countQuery := "SELECT count(*)" + fromConnections + where
	query := `
        SELECT a.id, a.connection_id, c.name AS connection_name,
               a.triggered_at, a.severity, a.title, a.description, a.metric_name,
               a.metric_value, a.threshold_value, a.operator, a.status, a.cleared_at,
               ack.false_positive, ack.acknowledged_by, ack.message` +
		fromConnections + `
        LEFT JOIN LATERAL (
            SELECT acknowledged_at, acknowledged_by, message, false_positive
            FROM alert_acknowledgments
            WHERE alert_id = a.id
            ORDER BY acknowledged_at DESC
            LIMIT 1
        ) ack ON true` + where + fmt.Sprintf(`
        ORDER BY a.triggered_at DESC, a.id DESC
        LIMIT $%d OFFSET $%d
    `, paramIdx+5, paramIdx+6)

	queryArgs := make([]any, 0, len(connArgs)+8)
	queryArgs = append(queryArgs, connArgs...)
	queryArgs = append(queryArgs, includeSystem)
	queryArgs = append(queryArgs, timeStart, statusParam, ruleID, metricName, timeEnd, limit, offset)

	rows, err := pool.Query(ctx, query, queryArgs...)
	if err != nil {
		return mcp.NewToolError(fmt.Sprintf("Failed to query alerts: %v", err))
	}
	defer rows.Close()

	var head, sb strings.Builder
	timeInfo := alertHistoryTimeInfo(timeStart, timeEnd)
	fmt.Fprintf(&head, "Alerts | All accessible connections | Status: %s | Time: %s | Limit: %d\n",
		statusFilter, timeInfo, limit)

	// Header - includes connection_id and connection_name columns
	sb.WriteString("connection_id\tconnection_name\tid\ttriggered_at\tseverity\ttitle\tmetric_value\tthreshold_value\tstatus\tcleared_at\tfalse_positive\tacknowledged_by\tnotes\n")

	// Data rows
	rowCount := 0
	for rows.Next() {
		var (
			id             int64
			connID         *int
			connNameVal    *string
			triggeredAt    time.Time
			severity       string
			title          string
			description    string
			metricNameVal  *string
			metricValue    *float64
			thresholdValue *float64
			operator       *string
			status         string
			clearedAt      *time.Time
			falsePositive  *bool
			acknowledgedBy *string
			ackMessage     *string
		)

		if err := rows.Scan(&id, &connID, &connNameVal, &triggeredAt, &severity, &title, &description,
			&metricNameVal, &metricValue, &thresholdValue, &operator, &status, &clearedAt,
			&falsePositive, &acknowledgedBy, &ackMessage); err != nil {
			return mcp.NewToolError(fmt.Sprintf("Failed to scan row: %v", err))
		}

		connIDText, connNameText := "", systemAlertConnectionName
		if connID != nil {
			connIDText = fmt.Sprintf("%d", *connID)
			connNameText = formatOptionalString(connNameVal)
		}
		fmt.Fprintf(&sb, "%s\t%s\t%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			connIDText,
			tsv.FormatValue(connNameText),
			id,
			triggeredAt.Format(time.RFC3339),
			severity,
			tsv.FormatValue(title),
			formatOptionalFloat(metricValue),
			formatOptionalFloat(thresholdValue),
			status,
			formatOptionalTime(clearedAt),
			formatOptionalBool(falsePositive),
			formatOptionalString(acknowledgedBy),
			formatOptionalStringEscaped(ackMessage))
		rowCount++
	}

	if err := rows.Err(); err != nil {
		return mcp.NewToolError(fmt.Sprintf("Error iterating results: %v", err))
	}

	rows.Close()

	noneMsg := fmt.Sprintf("No alerts found across accessible connections with status='%s' in the specified time range.", statusFilter)
	if statusFilter == "active" {
		noneMsg = "No active alerts across accessible connections."
	}
	return finishAlertHistory(ctx, pool, countQuery, queryArgs[:len(queryArgs)-2],
		&head, &sb, rowCount, limit, offset, noneMsg)
}

// parseAlertHistoryWindow reads time_start and time_end. A relative or
// default time_start counts back from time_end when one is given, so a
// window set by its end still covers that moment.
func parseAlertHistoryWindow(args map[string]any, now time.Time) (start, end *time.Time, resp *mcp.ToolResponse, err error) {
	fail := func(msg string) (*time.Time, *time.Time, *mcp.ToolResponse, error) {
		r, rerr := mcp.NewToolError(msg)
		return nil, nil, &r, rerr
	}
	reference := now
	if raw, ok := args["time_end"]; ok && raw != nil && raw != "" {
		endStr, isString := raw.(string)
		parsed, err := time.Parse(time.RFC3339, endStr)
		if !isString || err != nil {
			return fail("Invalid 'time_end' parameter: use RFC 3339, e.g. '2026-11-21T19:00:00Z'")
		}
		parsed = parsed.UTC()
		end, reference = &parsed, parsed
	}

	t := reference.Add(-7 * 24 * time.Hour)
	if startStr, ok := args["time_start"].(string); ok && startStr != "" {
		if dur, err := parseRelativeDuration(startStr); err == nil {
			t = reference.Add(-dur)
		} else if parsed, err := parseTimeArg(startStr); err == nil {
			t = parsed
		} else {
			return fail("Invalid 'time_start' parameter: use relative duration (e.g., '24h', '7d') or ISO 8601 format")
		}
	}
	if end != nil && end.Before(t) {
		return fail(fmt.Sprintf("Invalid time range: time_end must not be before time_start (%s); "+
			"give both, e.g. time_start='2026-11-21T17:00:00Z', time_end='2026-11-21T19:00:00Z'",
			t.Format(time.RFC3339)))
	}
	return &t, end, nil, nil
}

// alertHistoryTimeInfo describes the time window for the output head.
func alertHistoryTimeInfo(start, end *time.Time) string {
	switch {
	case start == nil:
		return "all time"
	case end == nil:
		return "since " + start.Format(time.RFC3339)
	default:
		return start.Format(time.RFC3339) + " to " + end.Format(time.RFC3339)
	}
}

// finishAlertHistory assembles the tool output. The page summary goes in
// the head because a model may read no further, and the count query runs
// only when the page alone cannot give the total: when it is full, or
// empty past offset zero.
func finishAlertHistory(
	ctx context.Context, pool *pgxpool.Pool,
	countQuery string, countArgs []any,
	head, body *strings.Builder, shown, limit, offset int, noneMsg string,
) (mcp.ToolResponse, error) {
	total := offset + shown
	if shown == limit || (shown == 0 && offset > 0) {
		var n int64
		if err := pool.QueryRow(ctx, countQuery, countArgs...).Scan(&n); err != nil {
			return mcp.NewToolError(fmt.Sprintf("Failed to count alerts: %v", err))
		}
		total = int(n)
	}

	if shown == 0 {
		if total > 0 {
			return mcp.NewToolSuccess(fmt.Sprintf("No alerts at offset %d: %d alerts matched; use an offset below %d.", offset, total, total))
		}
		return mcp.NewToolSuccess(noneMsg)
	}

	head.WriteString(alertPageSummary(shown, offset, total))
	head.WriteString("\n\n")
	head.WriteString(body.String())
	fmt.Fprintf(head, "\n(%d rows)\n", shown)
	return mcp.NewToolSuccess(head.String())
}

// alertPageSummary states which of the matching alerts a page shows and,
// in the wording of formatPaginatedResults, the offset of the next page.
func alertPageSummary(shown, offset, total int) string {
	if offset == 0 && shown >= total {
		return fmt.Sprintf("Showing all %d matching alerts (newest first).", shown)
	}
	first, last := offset+1, offset+shown
	if last < total {
		return fmt.Sprintf("Showing alerts %d-%d of %d matching (newest first); more available - use offset=%d for next page.",
			first, last, total, last)
	}
	return fmt.Sprintf("Showing alerts %d-%d of %d matching (newest first); no more matching alerts.",
		first, last, max(total, last))
}

// formatOptionalFloat formats an optional float64 pointer for TSV output,
// in plain decimal rather than %v's 1.48897792e+08 for a byte count.
func formatOptionalFloat(f *float64) string {
	if f == nil {
		return ""
	}
	return tsv.FormatValue(*f)
}

// formatOptionalTime formats an optional time pointer for TSV output
func formatOptionalTime(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.Format(time.RFC3339)
}

// formatOptionalBool formats an optional bool pointer for TSV output
func formatOptionalBool(b *bool) string {
	if b == nil {
		return ""
	}
	if *b {
		return "true"
	}
	return "false"
}

// formatOptionalString formats an optional string pointer for TSV output
func formatOptionalString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// formatOptionalStringEscaped formats an optional string pointer for TSV output,
// escaping tabs and newlines using tsv.FormatValue
func formatOptionalStringEscaped(s *string) string {
	if s == nil {
		return ""
	}
	return tsv.FormatValue(*s)
}
