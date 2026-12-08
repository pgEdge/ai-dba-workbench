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
import type { ToolInputProperty } from '../../../types/llm';
import {
    SYSTEM_PROMPT,
    CHAT_TOOLS,
    COMPACTION_TOKEN_THRESHOLD,
    COMPACTION_MAX_TOKENS,
    COMPACTION_RECENT_WINDOW,
    INPUT_HISTORY_KEY,
    INPUT_HISTORY_MAX,
} from '../chatConstants';
import { DIAGNOSIS_GUIDANCE } from '../../../utils/analysisPrompts';

describe('chatConstants', () => {
    describe('SYSTEM_PROMPT', () => {
        it('matches the server datastore guidance', () => {
            expect(SYSTEM_PROMPT).not.toContain('notification channels');
            expect(SYSTEM_PROMPT).toContain(
                '[{"column": "end_time", "op": ">", "value": "now"}]'
            );
            expect(SYSTEM_PROMPT).toContain(
                "A 'system' alert concerns the Workbench itself"
            );
        });

        it('is a non-empty string', () => {
            expect(typeof SYSTEM_PROMPT).toBe('string');
            expect(SYSTEM_PROMPT.length).toBeGreaterThan(0);
        });

        it('contains the expected persona name', () => {
            expect(SYSTEM_PROMPT).toContain('Ellie');
        });

        it('contains key instructions about tool usage', () => {
            expect(SYSTEM_PROMPT).toContain('TOOL USAGE GUIDELINES');
            expect(SYSTEM_PROMPT).toContain('list_connections');
            expect(SYSTEM_PROMPT).toContain('query_database');
        });

        // Issue #800: Ellie sometimes answered "list the databases" with
        // get_schema_info and presented one database's tables as its
        // databases.
        it('says how to list databases and that get_schema_info does not', () => {
            expect(SYSTEM_PROMPT).toContain(
                'To list the databases on a server, run SELECT datname, datistemplate FROM pg_database',
            );
            expect(SYSTEM_PROMPT).toContain('never present those tables as databases');
            expect(SYSTEM_PROMPT).not.toContain(
                'Use list_connections to discover available databases',
            );
            const schemaTool = CHAT_TOOLS.find(t => t.name === 'get_schema_info');
            expect(schemaTool?.description).toContain(
                'never lists the databases on a server',
            );
        });

        // Issue #959: Ellie blamed a missing index on pool exhaustion,
        // named a pooler not in the estate and miscomputed a speed-up.
        it('includes the slowness, software and ratio guidance', () => {
            expect(SYSTEM_PROMPT).toContain(DIAGNOSIS_GUIDANCE);
        });

        it('contains security instructions', () => {
            expect(SYSTEM_PROMPT).toContain('CRITICAL - Security and identity');
        });

        // Regression guard for issue #329: a user asked Ellie how to
        // restart the Workbench Collector and she hallucinated pgwatch
        // commands, a separate, competing product that appears nowhere
        // in this codebase. The original fix only updated the server's
        // default prompt (server/src/internal/chat/llm.go's
        // SystemPrompt), but the web client always sends this constant
        // explicitly, so that default never applied to real chat
        // traffic and the bug was still live for real users. This
        // mirrors the equivalent Go test, TestSystemPromptRestartGuidance
        // in server/src/internal/chat/llm_test.go.
        it('references the Workbench component identifiers', () => {
            for (const id of [
                'ai-dba-server',
                'ai-dba-collector',
                'ai-dba-alerter',
                'ai-dba-client',
                'pgedge-ai-dba-server',
                'pgedge-ai-dba-collector',
                'pgedge-ai-dba-alerter',
            ]) {
                expect(SYSTEM_PROMPT).toContain(id);
            }
        });

        it('explains that restart steps depend on the deployment method', () => {
            expect(SYSTEM_PROMPT).toContain('deployment method');
        });

        it('gives the correct restart command shape for systemd, Docker Compose, and manual/binary deployments', () => {
            // There is no single universal "restart" command for an
            // arbitrarily-supervised manual process, so the guidance must
            // give a concrete first step (finding the process) rather than
            // a fabricated command.
            expect(SYSTEM_PROMPT).toContain(
                'systemctl restart pgedge-ai-dba-collector',
            );
            expect(SYSTEM_PROMPT).toContain('docker compose restart collector');
            expect(SYSTEM_PROMPT).toContain('ps aux | grep ai-dba-collector');
        });

        it('hard-prohibits suggesting pgwatch commands', () => {
            expect(SYSTEM_PROMPT).toContain('pgwatch');
            expect(SYSTEM_PROMPT).toContain(
                'NEVER suggest, reference, or generate commands for pgwatch',
            );
        });
    });

    describe('CHAT_TOOLS', () => {
        it('query_database describes its result cuts and paging', () => {
            const tool = CHAT_TOOLS.find(t => t.name === 'query_database');
            expect(tool?.description).toContain('20,000 characters');
            expect(tool?.inputSchema.properties.offset).toMatchObject({ type: 'integer' });
        });

        it('is an array with the expected number of tools', () => {
            expect(Array.isArray(CHAT_TOOLS)).toBe(true);
            expect(CHAT_TOOLS.length).toBe(12);
        });

        it('each tool has required properties', () => {
            for (const tool of CHAT_TOOLS) {
                expect(tool).toHaveProperty('name');
                expect(tool).toHaveProperty('description');
                expect(tool).toHaveProperty('inputSchema');

                expect(typeof tool.name).toBe('string');
                expect(tool.name.length).toBeGreaterThan(0);

                expect(typeof tool.description).toBe('string');
                expect(tool.description.length).toBeGreaterThan(0);

                expect(typeof tool.inputSchema).toBe('object');
                expect(tool.inputSchema).toHaveProperty('type');
                expect(tool.inputSchema).toHaveProperty('properties');
                expect(tool.inputSchema).toHaveProperty('required');
            }
        });

        it('contains the list_connections tool', () => {
            const listConnections = CHAT_TOOLS.find(
                t => t.name === 'list_connections'
            );
            expect(listConnections).toBeDefined();
            expect(listConnections?.description).toContain('database connections');
            expect(listConnections?.inputSchema.required).toEqual([]);
        });

        it('contains the query_database tool with required query parameter', () => {
            const queryDb = CHAT_TOOLS.find(t => t.name === 'query_database');
            expect(queryDb).toBeDefined();
            expect(queryDb?.inputSchema.required).toContain('query');
            expect(queryDb?.inputSchema.properties).toHaveProperty('query');
            expect(queryDb?.inputSchema.properties).toHaveProperty('limit');
            expect(queryDb?.inputSchema.properties).toHaveProperty('connection_id');
        });

        it('contains the query_metrics tool', () => {
            const queryMetrics = CHAT_TOOLS.find(t => t.name === 'query_metrics');
            expect(queryMetrics).toBeDefined();
            expect(queryMetrics?.inputSchema.required).toContain('probe_name');
        });

        it('contains the search_knowledgebase tool', () => {
            const searchKb = CHAT_TOOLS.find(
                t => t.name === 'search_knowledgebase'
            );
            expect(searchKb).toBeDefined();
            expect(searchKb?.inputSchema.required).toContain('query');
        });

        it('contains the get_schema_info tool', () => {
            const schemaInfo = CHAT_TOOLS.find(t => t.name === 'get_schema_info');
            expect(schemaInfo).toBeDefined();
            expect(schemaInfo?.inputSchema.required).toEqual([]);
        });

        it('contains the execute_explain tool', () => {
            const explain = CHAT_TOOLS.find(t => t.name === 'execute_explain');
            expect(explain).toBeDefined();
            expect(explain?.inputSchema.required).toContain('query');
        });

        it('contains the list_probes tool', () => {
            const listProbes = CHAT_TOOLS.find(t => t.name === 'list_probes');
            expect(listProbes).toBeDefined();
            expect(listProbes?.inputSchema.required).toEqual([]);
        });

        it('contains the describe_probe tool', () => {
            const describeProbe = CHAT_TOOLS.find(t => t.name === 'describe_probe');
            expect(describeProbe).toBeDefined();
            expect(describeProbe?.inputSchema.required).toContain('probe_name');
        });

        it('contains the get_alert_history tool', () => {
            const alertHistory = CHAT_TOOLS.find(
                t => t.name === 'get_alert_history'
            );
            expect(alertHistory).toBeDefined();
            expect(alertHistory?.inputSchema.required).toContain('connection_id');
        });

        it('contains the get_alert_rules tool', () => {
            const alertRules = CHAT_TOOLS.find(t => t.name === 'get_alert_rules');
            expect(alertRules).toBeDefined();
            expect(alertRules?.inputSchema.required).toEqual([]);
        });

        it('contains the query_datastore tool', () => {
            const queryDatastore = CHAT_TOOLS.find(
                t => t.name === 'query_datastore'
            );
            expect(queryDatastore).toBeDefined();
            expect(queryDatastore?.inputSchema.required).toEqual(['source']);
            expect(queryDatastore?.inputSchema.properties).not.toHaveProperty(
                'query'
            );
            expect(queryDatastore?.description).toContain(
                'the line before the rows gives the total and the next page'
            );
        });

        it('declares a type on every property of every tool schema', () => {
            const missing: string[] = [];
            const walk = (node: ToolInputProperty, path: string) => {
                if (!node.type) {
                    missing.push(path);
                }
                if (node.items) {
                    walk(node.items, `${path}[]`);
                }
                for (const [k, v] of Object.entries(node.properties ?? {})) {
                    walk(v, `${path}.${k}`);
                }
            };
            for (const tool of CHAT_TOOLS) {
                for (const [k, v] of Object.entries(
                    tool.inputSchema.properties
                )) {
                    walk(v, `${tool.name}.${k}`);
                }
            }
            expect(missing).toEqual([]);
        });

        it('declares the query_datastore enums and bounds', () => {
            const props = CHAT_TOOLS.find(t => t.name === 'query_datastore')
                ?.inputSchema.properties as Record<string, ToolInputProperty>;
            const filterProps = props.filters.items?.properties ?? {};
            expect(filterProps.op.enum).toEqual([
                '=', '!=', '<', '<=', '>', '>=', 'in', 'not in', 'like',
                'is null', 'is not null',
            ]);
            expect(filterProps.value.type).toBe('string');
            expect(filterProps.values.items?.type).toBe('string');
            expect(props.shape.enum).toEqual(['rows', 'latest', 'aggregate']);
            expect(props.aggregation.enum).toEqual([
                'avg', 'sum', 'min', 'max', 'count',
            ]);
            expect(
                props.order_by.items?.properties?.direction.enum
            ).toEqual(['asc', 'desc']);
            expect(props.buckets.maximum).toBe(500);
            expect(props.page.default).toBe(1);
            expect(props.page.maximum).toBe(100000);
            expect(props.filters.maxItems).toBe(20);
            expect(props.group_by.maxItems).toBe(20);
            expect(props.order_by.maxItems).toBe(20);
            expect(props.page_size.maximum).toBe(200);
            expect(props.page_size.default).toBe(50);
        });

        it('describes the time window for every shape', () => {
            const props = CHAT_TOOLS.find(t => t.name === 'query_datastore')
                ?.inputSchema.properties as Record<string, ToolInputProperty>;
            expect(props.shape.description).toContain(
                'The time window applies to every shape.'
            );
            expect(props.time_start.description).toContain('30d');
        });

        it('contains the describe_datastore tool', () => {
            const describeDatastore = CHAT_TOOLS.find(
                t => t.name === 'describe_datastore'
            );
            expect(describeDatastore).toBeDefined();
            expect(describeDatastore?.inputSchema.required).toEqual([]);
            expect(describeDatastore?.inputSchema.properties).toHaveProperty(
                'source'
            );
        });

        it('each tool inputSchema has type "object"', () => {
            for (const tool of CHAT_TOOLS) {
                expect(tool.inputSchema.type).toBe('object');
            }
        });
    });

    describe('compaction thresholds', () => {
        it('COMPACTION_TOKEN_THRESHOLD is a positive number', () => {
            expect(typeof COMPACTION_TOKEN_THRESHOLD).toBe('number');
            expect(COMPACTION_TOKEN_THRESHOLD).toBeGreaterThan(0);
        });

        it('COMPACTION_MAX_TOKENS is a positive number', () => {
            expect(typeof COMPACTION_MAX_TOKENS).toBe('number');
            expect(COMPACTION_MAX_TOKENS).toBeGreaterThan(0);
        });

        it('COMPACTION_MAX_TOKENS is greater than COMPACTION_TOKEN_THRESHOLD', () => {
            expect(COMPACTION_MAX_TOKENS).toBeGreaterThan(
                COMPACTION_TOKEN_THRESHOLD
            );
        });

        it('COMPACTION_RECENT_WINDOW is a positive number', () => {
            expect(typeof COMPACTION_RECENT_WINDOW).toBe('number');
            expect(COMPACTION_RECENT_WINDOW).toBeGreaterThan(0);
        });
    });

    describe('input history configuration', () => {
        it('INPUT_HISTORY_KEY is defined as expected string', () => {
            expect(typeof INPUT_HISTORY_KEY).toBe('string');
            expect(INPUT_HISTORY_KEY).toBe('chat-input-history');
        });

        it('INPUT_HISTORY_MAX is a positive number', () => {
            expect(typeof INPUT_HISTORY_MAX).toBe('number');
            expect(INPUT_HISTORY_MAX).toBeGreaterThan(0);
        });

        it('INPUT_HISTORY_MAX has a reasonable limit', () => {
            expect(INPUT_HISTORY_MAX).toBe(50);
        });
    });
});
