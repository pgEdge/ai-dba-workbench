/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

import { describe, it, expect } from 'vitest';
import {
    TOOL_TEST_QUERY,
    TOOL_QUERY_METRICS,
    TOOL_GET_METRIC_BASELINES,
    TOOL_GET_ALERT_HISTORY,
    TOOL_GET_ALERT_RULES,
    TOOL_QUERY_DATABASE,
    TOOL_QUERY_DATASTORE,
    TOOL_GET_SCHEMA_INFO,
    TOOL_LIST_PROBES,
    TOOL_DESCRIBE_PROBE,
    TOOL_GET_BLACKOUTS,
    SERVER_ANALYSIS_TOOLS,
    ALERT_ANALYSIS_TOOLS,
} from '../analysisTools';

// ---------------------------------------------------------------------------
// Individual tool constants
// ---------------------------------------------------------------------------

describe('TOOL_TEST_QUERY', () => {
    it('has the name "test_query"', () => {
        expect(TOOL_TEST_QUERY.name).toBe('test_query');
    });

    it('requires connection_id and query', () => {
        expect(TOOL_TEST_QUERY.inputSchema.required).toEqual(
            expect.arrayContaining(['connection_id', 'query']),
        );
    });
});

// ---------------------------------------------------------------------------
// SERVER_ANALYSIS_TOOLS
// ---------------------------------------------------------------------------

describe('SERVER_ANALYSIS_TOOLS', () => {
    it('contains TOOL_TEST_QUERY', () => {
        expect(SERVER_ANALYSIS_TOOLS).toContain(TOOL_TEST_QUERY);
    });

    it('contains core query and metrics tools', () => {
        expect(SERVER_ANALYSIS_TOOLS).toContain(TOOL_QUERY_METRICS);
        expect(SERVER_ANALYSIS_TOOLS).toContain(TOOL_GET_METRIC_BASELINES);
        expect(SERVER_ANALYSIS_TOOLS).toContain(TOOL_QUERY_DATABASE);
        expect(SERVER_ANALYSIS_TOOLS).toContain(TOOL_GET_SCHEMA_INFO);
    });

    it('contains alert tools', () => {
        expect(SERVER_ANALYSIS_TOOLS).toContain(TOOL_GET_ALERT_HISTORY);
        expect(SERVER_ANALYSIS_TOOLS).toContain(TOOL_GET_ALERT_RULES);
    });

    it('contains probe and blackout tools', () => {
        expect(SERVER_ANALYSIS_TOOLS).toContain(TOOL_LIST_PROBES);
        expect(SERVER_ANALYSIS_TOOLS).toContain(TOOL_DESCRIBE_PROBE);
        expect(SERVER_ANALYSIS_TOOLS).toContain(TOOL_GET_BLACKOUTS);
    });

    it('includes exactly 10 tools', () => {
        expect(SERVER_ANALYSIS_TOOLS).toHaveLength(10);
    });
});

// ---------------------------------------------------------------------------
// ALERT_ANALYSIS_TOOLS
// ---------------------------------------------------------------------------

describe('ALERT_ANALYSIS_TOOLS', () => {
    it('contains TOOL_TEST_QUERY', () => {
        expect(ALERT_ANALYSIS_TOOLS).toContain(TOOL_TEST_QUERY);
    });

    it('contains alert-specific tools', () => {
        expect(ALERT_ANALYSIS_TOOLS).toContain(TOOL_GET_ALERT_HISTORY);
        expect(ALERT_ANALYSIS_TOOLS).toContain(TOOL_GET_ALERT_RULES);
        expect(ALERT_ANALYSIS_TOOLS).toContain(TOOL_GET_METRIC_BASELINES);
        expect(ALERT_ANALYSIS_TOOLS).toContain(TOOL_QUERY_METRICS);
        expect(ALERT_ANALYSIS_TOOLS).toContain(TOOL_GET_BLACKOUTS);
    });

    // Issue #959: query_metrics cannot name the statement behind a
    // latency alert, so alert analysis reads it from the datastore.
    it('contains query_datastore for per-statement statistics', () => {
        expect(ALERT_ANALYSIS_TOOLS).toContain(TOOL_QUERY_DATASTORE);
        expect(TOOL_QUERY_DATASTORE.inputSchema.required).toEqual(['source']);
    });

    // The server rejects shape aggregate without an aggregation, so the
    // descriptor must offer one alongside that shape.
    it('offers aggregation with shape aggregate', () => {
        const props = TOOL_QUERY_DATASTORE.inputSchema.properties as Record<string, { enum?: string[] }>;
        expect(props.shape.enum).toContain('aggregate');
        expect(props.aggregation.enum).toEqual(['avg', 'sum', 'min', 'max', 'count']);
        expect(props.group_by).toBeDefined();
        expect(props.buckets).toBeDefined();
    });

    // The server allows shape latest on metric sources only.
    it('limits shape latest to metric sources', () => {
        const props = TOOL_QUERY_DATASTORE.inputSchema.properties as Record<string, { description?: string }>;
        expect(props.shape.description).toContain('metric sources');
        expect(props.shape.description).toContain('use rows for change-tracked sources');
    });

    // The description promises a next page, so the descriptor must let
    // the model ask for one.
    it('offers a page parameter', () => {
        const props = TOOL_QUERY_DATASTORE.inputSchema.properties as Record<string, { type?: string; minimum?: number }>;
        expect(props.page).toEqual(expect.objectContaining({ type: 'integer', minimum: 1 }));
        expect(TOOL_QUERY_DATASTORE.description).toContain('the next page');
    });

    it('includes exactly 8 tools', () => {
        expect(ALERT_ANALYSIS_TOOLS).toHaveLength(8);
    });

    it('is, apart from query_datastore, a subset of SERVER_ANALYSIS_TOOLS', () => {
        // Server analysis can query pg_stat_statements directly with
        // query_database, so it does not need the datastore tool.
        for (const tool of ALERT_ANALYSIS_TOOLS) {
            if (tool === TOOL_QUERY_DATASTORE) {
                continue;
            }
            expect(SERVER_ANALYSIS_TOOLS).toContain(tool);
        }
    });
});

// ---------------------------------------------------------------------------
// Schema discovery for alert analysis (issue #532)
// ---------------------------------------------------------------------------

describe('ALERT_ANALYSIS_TOOLS schema discovery', () => {
    it('includes get_schema_info so remediation SQL can be grounded', () => {
        expect(ALERT_ANALYSIS_TOOLS).toContain(TOOL_GET_SCHEMA_INFO);
    });

    it('still includes test_query', () => {
        expect(ALERT_ANALYSIS_TOOLS).toContain(TOOL_TEST_QUERY);
    });
});

// ---------------------------------------------------------------------------
// Database scope (issue #801)
// ---------------------------------------------------------------------------

describe('database_name parameters', () => {
    const tools = [TOOL_QUERY_DATABASE, TOOL_GET_SCHEMA_INFO, TOOL_TEST_QUERY];

    it.each(tools.map(tool => [tool.name, tool] as const))(
        '%s tells the model to omit database_name for the configured database',
        (_name, tool) => {
            const properties = tool.inputSchema.properties as Record<
                string, { description: string }
            >;
            const description = properties.database_name.description;
            expect(description).toContain("connection's configured database");
            expect(description).toContain('Never pass "postgres" as a default');
        },
    );

    it('get_schema_info says it never lists the databases on a server', () => {
        expect(TOOL_GET_SCHEMA_INFO.description).toContain(
            'never lists the databases on a server',
        );
        const properties = TOOL_GET_SCHEMA_INFO.inputSchema.properties as Record<
            string, { description: string }
        >;
        expect(properties.schema_name.description).toContain('all schemas');
    });
});

// ---------------------------------------------------------------------------
// get_schema_info narrowing and paging
// ---------------------------------------------------------------------------

describe('TOOL_GET_SCHEMA_INFO', () => {
    const properties = TOOL_GET_SCHEMA_INFO.inputSchema.properties as Record<
        string, Record<string, unknown>
    >;

    it('still requires only connection_id', () => {
        expect(TOOL_GET_SCHEMA_INFO.inputSchema.required).toEqual(['connection_id']);
    });

    it('declares the name filters the server accepts', () => {
        expect(properties.table_name).toMatchObject({ type: 'string' });
        expect(properties.table_filter).toMatchObject({ type: 'string' });
        expect(properties.detail).toMatchObject({
            type: 'string',
            enum: ['auto', 'tables', 'columns'],
        });
    });

    it('bounds limit and offset as the server does', () => {
        expect(properties.limit).toMatchObject({
            type: 'integer', minimum: 1, maximum: 100,
        });
        expect(properties.offset).toMatchObject({
            type: 'integer', minimum: 0, maximum: 2147483647,
        });
    });

    it('tells the model to narrow rather than page', () => {
        expect(TOOL_GET_SCHEMA_INFO.description).toContain('10 or fewer tables');
        expect(TOOL_GET_SCHEMA_INFO.description).toContain('table_filter');
    });
});

// ---------------------------------------------------------------------------
// get_metric_baselines paging and filtering
// ---------------------------------------------------------------------------

describe('TOOL_GET_METRIC_BASELINES', () => {
    const properties = TOOL_GET_METRIC_BASELINES.inputSchema.properties as Record<
        string, Record<string, unknown>
    >;

    it('still requires only connection_id', () => {
        expect(TOOL_GET_METRIC_BASELINES.inputSchema.required).toEqual(['connection_id']);
    });

    it('declares the period_type and order_by enums the server accepts', () => {
        expect(properties.period_type).toMatchObject({
            type: 'string',
            enum: ['all', 'hourly', 'daily'],
        });
        expect(properties.order_by).toMatchObject({
            type: 'string',
            enum: ['metric', 'mean_desc', 'mean_asc', 'stddev_desc'],
        });
    });

    it('bounds limit and offset as the server does', () => {
        expect(properties.limit).toMatchObject({
            type: 'integer', minimum: 1, maximum: 100,
        });
        expect(properties.offset).toMatchObject({
            type: 'integer', minimum: 0, maximum: 2147483647,
        });
    });

    it('tells the model results are capped per call', () => {
        expect(TOOL_GET_METRIC_BASELINES.description).toContain('at most 100 rows');
    });
});

// ---------------------------------------------------------------------------
// query_database result size
// ---------------------------------------------------------------------------

describe('TOOL_QUERY_DATABASE', () => {
    const properties = TOOL_QUERY_DATABASE.inputSchema.properties as Record<
        string, Record<string, unknown>
    >;

    it('bounds limit and offset as the server does', () => {
        expect(properties.limit).toMatchObject({
            type: 'integer', minimum: 1, maximum: 1000,
        });
        expect(properties.offset).toMatchObject({ type: 'integer', minimum: 0 });
    });

    it('tells the model how results are cut', () => {
        expect(TOOL_QUERY_DATABASE.description).toContain('20,000 characters');
        expect(TOOL_QUERY_DATABASE.description).toContain('select only the columns you need');
    });
});

// ---------------------------------------------------------------------------
// TOOL_QUERY_METRICS
// ---------------------------------------------------------------------------

describe('TOOL_QUERY_METRICS', () => {
    const properties = TOOL_QUERY_METRICS.inputSchema.properties as Record<
        string, Record<string, unknown>
    >;

    it('still requires only probe_name', () => {
        expect(TOOL_QUERY_METRICS.inputSchema.required).toEqual(['probe_name']);
    });

    it('bounds buckets as the server does', () => {
        expect(properties.buckets).toMatchObject({
            type: 'integer', minimum: 1, maximum: 500,
        });
    });

    it('declares the series switch', () => {
        expect(properties.series).toMatchObject({ type: 'boolean' });
    });

    it('tells the model the summary usually answers alone', () => {
        expect(TOOL_QUERY_METRICS.description).toContain('summary per metric');
        expect(TOOL_QUERY_METRICS.description).toContain('metrics names the columns');
    });

    it('points alert metric names at their query_metrics_source', () => {
        const metrics = TOOL_QUERY_METRICS.inputSchema.properties.metrics as {
            description: string;
        };
        expect(metrics.description).toContain('are not columns');
        expect(metrics.description).toContain('query_metrics_source');
    });
});
