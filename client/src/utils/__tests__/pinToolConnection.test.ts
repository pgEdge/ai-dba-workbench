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
import { pinToolConnection } from '../pinToolConnection';
import { ALERT_ANALYSIS_TOOLS } from '../analysisTools';
import type { AnalysisTool } from '../mcpTools';

const ALERT_CONNECTION = 7;

const KB_TOOL: AnalysisTool = {
    name: 'search_knowledgebase',
    description: 'Search the knowledgebase',
    inputSchema: {
        type: 'object',
        properties: { query: { type: 'string' } },
        required: ['query'],
    },
};

const pin = pinToolConnection(
    [...ALERT_ANALYSIS_TOOLS, KB_TOOL],
    ALERT_CONNECTION,
);

describe('pinToolConnection', () => {
    it.each([
        ['get_alert_history', { connection_id: 99, metric_name: 'm' },
            { connection_id: 7, metric_name: 'm' }],
        ['get_alert_rules', { connection_id: 99 }, { connection_id: 7 }],
        ['get_alert_rules', { category: 'c' },
            { category: 'c', connection_id: 7 }],
        ['get_metric_baselines', { connection_id: 99 }, { connection_id: 7 }],
        ['query_metrics', { probe_name: 'p', connection_id: 99 },
            { probe_name: 'p', connection_id: 7 }],
        ['query_metrics', { probe_name: 'p' },
            { probe_name: 'p', connection_id: 7 }],
        ['get_blackouts', {}, { connection_id: 7 }],
        ['get_blackouts', { connection_id: '99' }, { connection_id: 7 }],
        ['get_schema_info', { connection_id: 99, database_name: 'app' },
            { connection_id: 7 }],
        ['test_query', { query: 'SELECT 1', database_name: 'other' },
            { connection_id: 7, query: 'SELECT 1' }],
        ['test_query', { connection_id: 99, query: 'SELECT 1' },
            { connection_id: 7, query: 'SELECT 1' }],
        ['query_datastore',
            { source: 'pg_stat_statements', connection_ids: [99, 7, 12] },
            { source: 'pg_stat_statements', connection_ids: [7] }],
        ['query_datastore', { source: 'pg_stat_statements' },
            { source: 'pg_stat_statements', connection_ids: [7] }],
    ])('pins %s %j to the alert connection', (name, input, expected) => {
        expect(pin(name, input)).toEqual(expected);
    });

    describe('with the alert database', () => {
        const pinDb = pinToolConnection(
            [...ALERT_ANALYSIS_TOOLS, KB_TOOL],
            ALERT_CONNECTION,
            'appdb',
        );

        it.each([
            ['get_schema_info', { database_name: 'other' },
                { connection_id: 7, database_name: 'appdb' }],
            ['get_schema_info', {},
                { connection_id: 7, database_name: 'appdb' }],
            ['test_query', { query: 'SELECT 1', database_name: 'postgres' },
                { connection_id: 7, query: 'SELECT 1',
                    database_name: 'appdb' }],
            ['get_alert_rules', { connection_id: 99 }, { connection_id: 7 }],
        ])('pins %s %j to the alert database', (name, input, expected) => {
            expect(pinDb(name, input)).toEqual(expected);
        });

        it('drops database_name from a tool that does not take one', () => {
            expect(pinDb('search_knowledgebase',
                { query: 'vacuum', database_name: 'other' }))
                .toEqual({ query: 'vacuum' });
        });

        it('drops the database_name query_metrics does not declare', () => {
            expect(pinDb('query_metrics',
                { probe_name: 'p', database_name: 'other' }))
                .toEqual({ probe_name: 'p', connection_id: 7 });
        });

        it('treats an empty database name as none', () => {
            const pinEmpty = pinToolConnection(
                ALERT_ANALYSIS_TOOLS, ALERT_CONNECTION, '',
            );
            expect(pinEmpty('get_schema_info', { database_name: 'other' }))
                .toEqual({ connection_id: 7 });
        });
    });

    it('drops arguments a tool does not declare', () => {
        expect(pin('search_knowledgebase', { query: 'vacuum', limit: 5 }))
            .toEqual({ query: 'vacuum' });
        expect(pin('query_metrics',
            { probe_name: 'p', database_name: 'other', extra: 1 }))
            .toEqual({ probe_name: 'p', connection_id: 7 });
    });

    it('keeps every declared argument', () => {
        const input = {
            probe_name: 'p', time_start: '1h', metrics: 'a,b',
            buckets: 10, series: false,
        };
        expect(pin('query_metrics', input))
            .toEqual({ ...input, connection_id: 7 });
    });

    it('does not treat inherited names as declared', () => {
        expect(pin('search_knowledgebase',
            { query: 'vacuum', toString: 'x' }))
            .toEqual({ query: 'vacuum' });
    });

    it('leaves a tool not offered unchanged', () => {
        const input = { connection_id: 99, anything: true };
        expect(pin('not_offered', input)).toBe(input);
    });

    it('pins a tool call with no arguments', () => {
        expect(pin('get_metric_baselines', undefined))
            .toEqual({ connection_id: 7 });
    });

    it('does not change the model input object', () => {
        const input = { connection_id: 99 };
        pin('get_alert_history', input);
        expect(input).toEqual({ connection_id: 99 });
    });

    it.each([
        ['search_knowledgebase', { query: 'vacuum' }],
        ['search_knowledgebase', undefined],
    ])('leaves %s %j unchanged', (name, input) => {
        expect(pin(name, input)).toBe(input);
    });

    it('covers every connection-scoped alert analysis tool', () => {
        const scoped = ALERT_ANALYSIS_TOOLS
            .filter(tool => Object.keys(tool.inputSchema.properties)
                .some(key => key.startsWith('connection')))
            .map(tool => tool.name);
        for (const name of scoped) {
            const out = pin(name, {}) ?? {};
            expect('connection_id' in out || 'connection_ids' in out)
                .toBe(true);
        }
        expect(scoped).toContain('query_datastore');
    });
});
