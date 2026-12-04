/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

import type { AnalysisTool } from './mcpTools';

/**
 * Parameter schema for the optional database_name override on the
 * monitored-database tools. Left undescribed, models filled it with
 * "postgres" and inspected that database instead of the connection's
 * configured one (issue #801).
 */
const DATABASE_NAME_PARAM = {
    type: "string",
    description: "Database to use instead of the connection's configured database. Omit it to use the configured database; set it only to target a different database that you know exists on the server. Never pass \"postgres\" as a default.",
};

/**
 * Tool definitions shared across analysis hooks. Each constant is a
 * single MCP tool descriptor that can be composed into the tools array
 * for any analysis prompt.
 */

export const TOOL_GET_ALERT_HISTORY: AnalysisTool = {
    name: "get_alert_history",
    description: "Get historical alerts for the same rule or metric on a connection",
    inputSchema: {
        type: "object",
        properties: {
            connection_id: { type: "integer", description: "Connection ID to query" },
            rule_id: { type: "integer", description: "Filter by alert rule ID" },
            metric_name: { type: "string", description: "Filter by metric name" },
            time_start: { type: "string", description: "Start of time range (e.g., '7d', '24h')" },
            limit: { type: "integer", description: "Max results (default 50)" },
        },
        required: ["connection_id"],
    },
};

export const TOOL_GET_ALERT_RULES: AnalysisTool = {
    name: "get_alert_rules",
    description: "Get current alerting rules and thresholds configuration",
    inputSchema: {
        type: "object",
        properties: {
            connection_id: { type: "integer", description: "Connection ID for specific thresholds" },
            category: { type: "string", description: "Filter by category" },
            enabled_only: { type: "boolean", description: "Only enabled rules" },
        },
        required: [],
    },
};

export const TOOL_GET_METRIC_BASELINES: AnalysisTool = {
    name: "get_metric_baselines",
    description: "Get statistical baselines for metrics (mean, stddev, min, max). Returns at most 100 rows per call; filter and sort rather than paging.",
    inputSchema: {
        type: "object",
        properties: {
            connection_id: { type: "integer", description: "Connection ID to query" },
            metric_name: { type: "string", description: "Filter to specific metric" },
            period_type: {
                type: "string",
                description: "Return only baselines of this period.",
                enum: ["all", "hourly", "daily"],
            },
            order_by: {
                type: "string",
                description: "Row order. Default: metric.",
                enum: ["metric", "mean_desc", "mean_asc", "stddev_desc"],
            },
            limit: {
                type: "integer",
                description: "Maximum number of baselines to return. Default: 100, max: 100.",
                minimum: 1,
                maximum: 100,
            },
            offset: {
                type: "integer",
                description: "Number of baselines to skip, for paging. Default: 0.",
                minimum: 0,
                maximum: 2147483647,
            },
        },
        required: ["connection_id"],
    },
};

export const TOOL_QUERY_METRICS: AnalysisTool = {
    name: "query_metrics",
    description: "Query historical metric values with time-based aggregation. Each result starts with a summary per metric (min, max, avg, last, largest rise, highest single sample, and the bucket of each) that usually answers alone; the per-bucket series follows when metrics names the columns you need.",
    inputSchema: {
        type: "object",
        properties: {
            probe_name: { type: "string", description: "Name of the probe to query" },
            connection_id: { type: "integer", description: "Connection ID" },
            time_start: { type: "string", description: "Start of time range" },
            metrics: { type: "string", description: "Comma-separated metric columns. Alert metric names such as pg_stat_database.deadlocks_delta are not columns; get_alert_rules and get_metric_baselines give each one's query_metrics_source." },
            buckets: {
                type: "integer",
                description: "Number of time buckets. Default: at most 60, scaled to the time range.",
                minimum: 1,
                maximum: 500,
            },
            series: {
                type: "boolean",
                description: "Return the value in each bucket after the summary. Default: true when metrics is given or the probe has at most 8 metrics.",
            },
        },
        required: ["probe_name"],
    },
};

export const TOOL_QUERY_DATABASE: AnalysisTool = {
    name: "query_database",
    description: "Execute a read-only SQL query against a PostgreSQL connection. The Result line at the top states the rows shown and whether more exist. Values over 200 characters are truncated and output stops at 20,000 characters, so select only the columns you need.",
    inputSchema: {
        type: "object",
        properties: {
            connection_id: { type: "integer", description: "Connection ID to query" },
            query: { type: "string", description: "SQL query to execute (read-only)" },
            database_name: DATABASE_NAME_PARAM,
            limit: {
                type: "integer",
                description: "Maximum number of rows to return. Default: 100, max: 1000.",
                minimum: 1,
                maximum: 1000,
            },
            offset: {
                type: "integer",
                description: "Number of rows to skip, for paging. Default: 0.",
                minimum: 0,
            },
        },
        required: ["connection_id", "query"],
    },
};

export const TOOL_GET_SCHEMA_INFO: AnalysisTool = {
    name: "get_schema_info",
    description: "List the schemas, tables, views, columns and constraints inside one database: the connection's configured database unless database_name names another. The first line of the result names the database inspected. It never lists the databases on a server. Columns are returned only when 10 or fewer tables match; otherwise tables are listed, 100 per page. Narrow with table_filter or schema_name plus table_name rather than paging.",
    inputSchema: {
        type: "object",
        properties: {
            connection_id: { type: "integer", description: "Connection ID to query" },
            database_name: DATABASE_NAME_PARAM,
            schema_name: { type: "string", description: "Schema to restrict the result to (default: all schemas)" },
            table_name: { type: "string", description: "Exact table whose columns to return. Requires schema_name." },
            table_filter: { type: "string", description: "Case-insensitive part of a table name; returns only tables whose name contains it." },
            detail: {
                type: "string",
                description: "auto (default): columns when 10 or fewer tables match, otherwise a table listing. tables: listing only. columns: columns, at most 10 tables per page.",
                enum: ["auto", "tables", "columns"],
            },
            limit: {
                type: "integer",
                description: "Maximum number of tables to return. Default and max: 100 when listing tables; 10 with columns.",
                minimum: 1,
                maximum: 100,
            },
            offset: {
                type: "integer",
                description: "Number of tables to skip, for paging. Default: 0.",
                minimum: 0,
                maximum: 2147483647,
            },
        },
        required: ["connection_id"],
    },
};

export const TOOL_LIST_PROBES: AnalysisTool = {
    name: "list_probes",
    description: "List available monitoring probes and their descriptions",
    inputSchema: {
        type: "object",
        properties: {
            connection_id: { type: "integer", description: "Connection ID (optional, for connection-specific probes)" },
        },
        required: [],
    },
};

export const TOOL_DESCRIBE_PROBE: AnalysisTool = {
    name: "describe_probe",
    description: "Get detailed information about a specific monitoring probe including its metrics",
    inputSchema: {
        type: "object",
        properties: {
            probe_name: { type: "string", description: "Name of the probe to describe" },
        },
        required: ["probe_name"],
    },
};

export const TOOL_TEST_QUERY: AnalysisTool = {
    name: "test_query",
    description: "Validate SQL query correctness without executing it. Uses EXPLAIN in a read-only transaction.",
    inputSchema: {
        type: "object",
        properties: {
            connection_id: { type: "integer", description: "Connection ID to validate against" },
            query: { type: "string", description: "SQL query to validate" },
            database_name: DATABASE_NAME_PARAM,
        },
        required: ["connection_id", "query"],
    },
};

export const TOOL_GET_BLACKOUTS: AnalysisTool = {
    name: "get_blackouts",
    description: "Get active and recent blackout (maintenance window) periods for a connection",
    inputSchema: {
        type: "object",
        properties: {
            connection_id: { type: "integer", description: "Connection ID to query" },
            active_only: { type: "boolean", description: "Only return currently active blackouts" },
            include_schedules: { type: "boolean", description: "Also return recurring blackout schedules" },
        },
        required: [],
    },
};

/** Tools used by the server analysis hook. */
export const SERVER_ANALYSIS_TOOLS: AnalysisTool[] = [
    TOOL_QUERY_METRICS,
    TOOL_GET_METRIC_BASELINES,
    TOOL_GET_ALERT_HISTORY,
    TOOL_GET_ALERT_RULES,
    TOOL_QUERY_DATABASE,
    TOOL_GET_SCHEMA_INFO,
    TOOL_LIST_PROBES,
    TOOL_DESCRIBE_PROBE,
    TOOL_GET_BLACKOUTS,
    TOOL_TEST_QUERY,
];

/** Tools used by the alert analysis hook. */
export const ALERT_ANALYSIS_TOOLS: AnalysisTool[] = [
    TOOL_GET_ALERT_HISTORY,
    TOOL_GET_ALERT_RULES,
    TOOL_GET_METRIC_BASELINES,
    TOOL_QUERY_METRICS,
    TOOL_GET_BLACKOUTS,
    // Alert analysis emits remediation SQL, so it needs a way to
    // confirm real object and column names rather than guessing them.
    TOOL_GET_SCHEMA_INFO,
    TOOL_TEST_QUERY,
];

/** Tools used by the query analysis hook. */
export const QUERY_ANALYSIS_TOOLS: AnalysisTool[] = [
    TOOL_QUERY_METRICS,
    TOOL_GET_METRIC_BASELINES,
    TOOL_QUERY_DATABASE,
    TOOL_GET_SCHEMA_INFO,
    TOOL_TEST_QUERY,
];
