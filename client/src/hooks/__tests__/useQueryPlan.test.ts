/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

import { describe, it, expect, vi, beforeEach } from 'vitest';
import { renderHook, act, waitFor } from '@testing-library/react';
import {
    useQueryPlan,
    fetchTextPlan,
    classifyExplainSupport,
    NON_EXPLAINABLE_PLAN_MESSAGE,
    PLANLESS_STATEMENT_MESSAGE,
    TRUNCATED_PLAN_NOTICE,
} from '../useQueryPlan';

// ---------------------------------------------------------------------------
// Mocks
// ---------------------------------------------------------------------------

const mockApiFetch = vi.fn();

vi.mock('../../utils/apiClient', () => ({
    apiFetch: (...args: unknown[]) => mockApiFetch(...args),
}));

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

/** Counter to generate unique cache keys per test. */
let testCounter = 0;

/**
 * Build a mock response matching the QueryResponse shape
 * returned by POST /api/v1/connections/:id/query.
 */
function makeQueryResponse(
    rows: string[][],
    query = 'EXPLAIN SELECT 1',
) {
    return {
        ok: true,
        text: vi.fn().mockResolvedValue(''),
        json: vi.fn().mockResolvedValue({
            results: [
                {
                    columns: ['QUERY PLAN'],
                    rows,
                    row_count: rows.length,
                    truncated: false,
                    query,
                },
            ],
            total_statements: 1,
        }),
    };
}

function makeErrorResponse(
    errorText = 'Internal Server Error',
) {
    return {
        ok: false,
        text: vi.fn().mockResolvedValue(errorText),
        json: vi.fn(),
    };
}

function makeQueryErrorResponse(errorMessage: string) {
    return {
        ok: true,
        text: vi.fn().mockResolvedValue(''),
        json: vi.fn().mockResolvedValue({
            results: [
                {
                    columns: [],
                    rows: [],
                    row_count: 0,
                    truncated: false,
                    query: 'EXPLAIN SELECT 1',
                    error: errorMessage,
                },
            ],
            total_statements: 1,
        }),
    };
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

describe('useQueryPlan', () => {
    beforeEach(() => {
        vi.clearAllMocks();
        testCounter++;
    });

    it('returns null plans and no error initially', () => {
        const { result } = renderHook(() =>
            useQueryPlan(`SELECT ${testCounter}`, 1, 'testdb'),
        );

        expect(result.current.textPlan).toBeNull();
        expect(result.current.jsonPlan).toBeNull();
        expect(result.current.loading).toBe(false);
        expect(result.current.error).toBeNull();
        expect(typeof result.current.fetch).toBe('function');
    });

    it('fetch triggers two parallel API calls', async () => {
        const textResponse = makeQueryResponse(
            [['Seq Scan on users']],
            'EXPLAIN SELECT 1',
        );
        const jsonStr = JSON.stringify(
            [{ Plan: { 'Node Type': 'Seq Scan' } }],
        );
        const jsonResponse = makeQueryResponse(
            [[jsonStr]],
            'EXPLAIN (FORMAT JSON) SELECT 1',
        );

        mockApiFetch
            .mockResolvedValueOnce(textResponse)
            .mockResolvedValueOnce(jsonResponse);

        const { result } = renderHook(() =>
            useQueryPlan(`SELECT ${testCounter}`, 1, 'testdb'),
        );

        await act(async () => {
            result.current.fetch();
        });

        await waitFor(() => {
            expect(mockApiFetch).toHaveBeenCalledTimes(2);
        });

        // Verify the URLs contain the connection ID
        const urls = mockApiFetch.mock.calls.map(
            (call: unknown[]) => call[0],
        );
        expect(urls[0]).toBe('/api/v1/connections/1/query');
        expect(urls[1]).toBe('/api/v1/connections/1/query');

        // Verify request bodies contain EXPLAIN queries
        const bodies = mockApiFetch.mock.calls.map(
            (call: unknown[]) =>
                JSON.parse(
                    (call[1] as { body: string }).body,
                ),
        );
        const queries = bodies.map(
            (b: { query: string }) => b.query,
        );
        expect(queries).toContain(
            `EXPLAIN /* ai_dba_wb_internal */ SELECT ${testCounter}`,
        );
        expect(queries).toContain(
            `EXPLAIN /* ai_dba_wb_internal */ (VERBOSE, FORMAT JSON) SELECT ${testCounter}`,
        );
    });

    it('successfully parses text plan from response', async () => {
        const planText =
            'Seq Scan on users  (cost=0.00..35.50'
            + ' rows=2550 width=4)';
        const textResponse = makeQueryResponse(
            [[planText]],
        );
        const jsonStr = JSON.stringify(
            [{ Plan: { 'Node Type': 'Seq Scan' } }],
        );
        const jsonResponse = makeQueryResponse(
            [[jsonStr]],
        );

        mockApiFetch
            .mockResolvedValueOnce(textResponse)
            .mockResolvedValueOnce(jsonResponse);

        const { result } = renderHook(() =>
            useQueryPlan(`SELECT ${testCounter}`, 1, 'testdb'),
        );

        await act(async () => {
            result.current.fetch();
        });

        await waitFor(() => {
            expect(result.current.textPlan).toBe(planText);
        });
    });

    it('marks a text plan the server truncated', async () => {
        const textResponse = makeQueryResponse(
            [['Append'], ['  ->  Result']],
        );
        const body = await textResponse.json();
        body.results[0].truncated = true;
        textResponse.json.mockResolvedValue(body);
        const jsonResponse = makeQueryResponse(
            [[JSON.stringify([{ Plan: { 'Node Type': 'Append' } }])]],
        );

        mockApiFetch
            .mockResolvedValueOnce(textResponse)
            .mockResolvedValueOnce(jsonResponse);

        const { result } = renderHook(() =>
            useQueryPlan(`SELECT ${testCounter}`, 1, 'testdb'),
        );

        await act(async () => {
            result.current.fetch();
        });

        await waitFor(() => {
            expect(result.current.textPlan).toBe(
                `Append\n  ->  Result\n${TRUNCATED_PLAN_NOTICE}`,
            );
        });
    });

    it('successfully parses JSON plan and unwraps Plan nodes', async () => {
        const planNode = {
            'Node Type': 'Seq Scan',
            'Total Cost': 35.5,
            'Startup Cost': 0.0,
            'Plan Rows': 2550,
            'Plan Width': 4,
        };
        const textResponse = makeQueryResponse(
            [['Seq Scan on users']],
        );
        const jsonResponse = makeQueryResponse(
            [[JSON.stringify([{ Plan: planNode }])]],
        );

        mockApiFetch
            .mockResolvedValueOnce(textResponse)
            .mockResolvedValueOnce(jsonResponse);

        const { result } = renderHook(() =>
            useQueryPlan(`SELECT ${testCounter}`, 1, 'testdb'),
        );

        await act(async () => {
            result.current.fetch();
        });

        await waitFor(() => {
            expect(result.current.jsonPlan).not.toBeNull();
        });

        expect(result.current.jsonPlan).toHaveLength(1);
        expect(
            result.current.jsonPlan![0]['Node Type'],
        ).toBe('Seq Scan');
        expect(
            result.current.jsonPlan?.[0]['Total Cost'],
        ).toBe(35.5);
    });

    it('sets error when both requests fail', async () => {
        mockApiFetch
            .mockResolvedValueOnce(
                makeErrorResponse('text error'),
            )
            .mockResolvedValueOnce(
                makeErrorResponse('json error'),
            );

        const { result } = renderHook(() =>
            useQueryPlan(`SELECT ${testCounter}`, 1, 'testdb'),
        );

        await act(async () => {
            result.current.fetch();
        });

        await waitFor(() => {
            expect(result.current.error).not.toBeNull();
        });

        expect(result.current.textPlan).toBeNull();
        expect(result.current.jsonPlan).toBeNull();
        expect(result.current.error).toContain('Text plan');
        expect(result.current.error).toContain('JSON plan');
    });

    it('provides partial results when text succeeds but JSON fails', async () => {
        const planText = 'Seq Scan on users';
        const textResponse = makeQueryResponse(
            [[planText]],
        );

        mockApiFetch
            .mockResolvedValueOnce(textResponse)
            .mockResolvedValueOnce(
                makeErrorResponse('json error'),
            );

        const { result } = renderHook(() =>
            useQueryPlan(`SELECT ${testCounter}`, 1, 'testdb'),
        );

        await act(async () => {
            result.current.fetch();
        });

        await waitFor(() => {
            expect(result.current.textPlan).toBe(planText);
        });

        expect(result.current.jsonPlan).toBeNull();
        expect(result.current.error).toBeNull();
    });

    it('serves from cache on second fetch', async () => {
        const planText = 'Seq Scan on users';
        const textResponse = makeQueryResponse(
            [[planText]],
        );
        const jsonStr = JSON.stringify(
            [{ Plan: { 'Node Type': 'Seq Scan' } }],
        );
        const jsonResponse = makeQueryResponse(
            [[jsonStr]],
        );

        mockApiFetch
            .mockResolvedValueOnce(textResponse)
            .mockResolvedValueOnce(jsonResponse);

        const query = `SELECT cache_${testCounter}`;
        const { result } = renderHook(() =>
            useQueryPlan(query, 1, 'testdb'),
        );

        await act(async () => {
            result.current.fetch();
        });

        await waitFor(() => {
            expect(result.current.textPlan).toBe(planText);
        });

        expect(mockApiFetch).toHaveBeenCalledTimes(2);

        // Second fetch should serve from cache
        await act(async () => {
            result.current.fetch();
        });

        // No new API calls
        expect(mockApiFetch).toHaveBeenCalledTimes(2);
        expect(result.current.textPlan).toBe(planText);
    });

    it('handles empty response rows gracefully', async () => {
        const emptyResponse = makeQueryResponse([]);
        mockApiFetch
            .mockResolvedValueOnce(emptyResponse)
            .mockResolvedValueOnce(emptyResponse);

        const { result } = renderHook(() =>
            useQueryPlan(`SELECT ${testCounter}`, 1, 'testdb'),
        );

        await act(async () => {
            result.current.fetch();
        });

        await waitFor(() => {
            expect(result.current.loading).toBe(false);
        });

        // Empty rows join to empty string for text plan;
        // the hook treats it as a valid (albeit empty) result.
        // JSON parse of empty string fails, so jsonPlan is null.
        expect(result.current.textPlan).toBe('');
        expect(result.current.jsonPlan).toBeNull();
        // No error because text plan succeeded (partial result)
        expect(result.current.error).toBeNull();
    });

    it('throws when results contain an error field', async () => {
        mockApiFetch
            .mockResolvedValueOnce(
                makeQueryErrorResponse('relation "foo" does not exist'),
            )
            .mockResolvedValueOnce(
                makeQueryErrorResponse('relation "foo" does not exist'),
            );

        const { result } = renderHook(() =>
            useQueryPlan(`SELECT ${testCounter}`, 1, 'testdb'),
        );

        await act(async () => {
            result.current.fetch();
        });

        await waitFor(() => {
            expect(result.current.error).not.toBeNull();
        });

        expect(result.current.textPlan).toBeNull();
        expect(result.current.jsonPlan).toBeNull();
        expect(result.current.error).toContain(
            'relation "foo" does not exist',
        );
    });

    it('uses GENERIC_PLAN with VERBOSE for parameterized queries', async () => {
        const query = `SELECT $1 AS val_${testCounter}`;
        const textResponse = makeQueryResponse(
            [['Seq Scan']],
        );
        const jsonStr = JSON.stringify(
            [{ Plan: { 'Node Type': 'Seq Scan' } }],
        );
        const jsonResponse = makeQueryResponse(
            [[jsonStr]],
        );

        mockApiFetch
            .mockResolvedValueOnce(textResponse)
            .mockResolvedValueOnce(jsonResponse);

        const { result } = renderHook(() =>
            useQueryPlan(query, 1, 'testdb'),
        );

        await act(async () => {
            result.current.fetch();
        });

        await waitFor(() => {
            expect(mockApiFetch).toHaveBeenCalledTimes(2);
        });

        const bodies = mockApiFetch.mock.calls.map(
            (call: unknown[]) =>
                JSON.parse(
                    (call[1] as { body: string }).body,
                ),
        );
        const queries = bodies.map(
            (b: { query: string }) => b.query,
        );

        // The JSON query should contain both VERBOSE and
        // GENERIC_PLAN options.
        expect(queries).toContain(
            `EXPLAIN /* ai_dba_wb_internal */ (VERBOSE, GENERIC_PLAN, FORMAT JSON) ${query}`,
        );

        // The text query should contain GENERIC_PLAN.
        expect(queries).toContain(
            `EXPLAIN /* ai_dba_wb_internal */ (GENERIC_PLAN) ${query}`,
        );
    });

    it('sends database_name in the request body', async () => {
        const textResponse = makeQueryResponse(
            [['Seq Scan']],
        );
        const jsonStr = JSON.stringify(
            [{ Plan: { 'Node Type': 'Seq Scan' } }],
        );
        const jsonResponse = makeQueryResponse(
            [[jsonStr]],
        );

        mockApiFetch
            .mockResolvedValueOnce(textResponse)
            .mockResolvedValueOnce(jsonResponse);

        const { result } = renderHook(() =>
            useQueryPlan(
                `SELECT ${testCounter}`, 1, 'my_database',
            ),
        );

        await act(async () => {
            result.current.fetch();
        });

        await waitFor(() => {
            expect(mockApiFetch).toHaveBeenCalledTimes(2);
        });

        const bodies = mockApiFetch.mock.calls.map(
            (call: unknown[]) =>
                JSON.parse(
                    (call[1] as { body: string }).body,
                ),
        );
        for (const body of bodies) {
            expect(body.database_name).toBe('my_database');
        }
    });

    it('short-circuits non-explainable statements without an API call', async () => {
        const { result } = renderHook(() =>
            useQueryPlan(
                `VACUUM (ANALYZE, VERBOSE) t_${testCounter}`,
                1,
                'testdb',
            ),
        );

        await act(async () => {
            result.current.fetch();
        });

        expect(mockApiFetch).not.toHaveBeenCalled();
        expect(result.current.textPlan).toBeNull();
        expect(result.current.jsonPlan).toBeNull();
        expect(result.current.loading).toBe(false);
        expect(result.current.error).toBe(
            NON_EXPLAINABLE_PLAN_MESSAGE,
        );
    });

    it('short-circuits an empty query without an API call', async () => {
        const { result } = renderHook(() =>
            useQueryPlan('   \n  ', 1, 'testdb'),
        );

        await act(async () => {
            result.current.fetch();
        });

        expect(mockApiFetch).not.toHaveBeenCalled();
        expect(result.current.error).toBe(
            NON_EXPLAINABLE_PLAN_MESSAGE,
        );
    });

    it.each([
        'REFRESH MATERIALIZED VIEW mv',
        'refresh materialized view mv',
        'REFRESH   MATERIALIZED  VIEW CONCURRENTLY mv',
    ])(
        'short-circuits planless statement %j without an API call',
        async (query: string) => {
            const { result } = renderHook(() =>
                useQueryPlan(
                    `${query}_${testCounter}`, 1, 'testdb',
                ),
            );

            await act(async () => {
                result.current.fetch();
            });

            expect(mockApiFetch).not.toHaveBeenCalled();
            expect(result.current.textPlan).toBeNull();
            expect(result.current.jsonPlan).toBeNull();
            expect(result.current.loading).toBe(false);
            expect(result.current.error).toBe(
                PLANLESS_STATEMENT_MESSAGE,
            );
        },
    );

    it('explains a bare TABLE statement', async () => {
        const planText = 'Seq Scan on foo';
        const jsonStr = JSON.stringify(
            [{ Plan: { 'Node Type': 'Seq Scan' } }],
        );

        mockApiFetch
            .mockResolvedValueOnce(
                makeQueryResponse([[planText]]),
            )
            .mockResolvedValueOnce(
                makeQueryResponse([[jsonStr]]),
            );

        const { result } = renderHook(() =>
            useQueryPlan(`TABLE foo_${testCounter}`, 1, 'testdb'),
        );

        await act(async () => {
            result.current.fetch();
        });

        await waitFor(() => {
            expect(result.current.textPlan).toBe(planText);
        });

        expect(mockApiFetch).toHaveBeenCalledTimes(2);
        expect(result.current.error).toBeNull();
    });

    it('reports no plan structure for a utility JSON response', async () => {
        const planText = 'Utility statements have no plan structure';

        mockApiFetch
            .mockResolvedValueOnce(
                makeQueryResponse([[planText]]),
            )
            .mockResolvedValueOnce(
                makeQueryResponse(
                    [[JSON.stringify(['Utility Statement'])]],
                ),
            );

        const { result } = renderHook(() =>
            useQueryPlan(`SELECT ${testCounter}`, 1, 'testdb'),
        );

        await act(async () => {
            result.current.fetch();
        });

        await waitFor(() => {
            expect(result.current.loading).toBe(false);
        });

        // The JSON plan is rejected rather than being handed to
        // the tree renderer as an array of bare strings.
        expect(result.current.jsonPlan).toBeNull();
        expect(result.current.textPlan).toBe(planText);
    });

    it('rejects a JSON response that is not an array', async () => {
        mockApiFetch
            .mockResolvedValueOnce(
                makeErrorResponse('text error'),
            )
            .mockResolvedValueOnce(
                makeQueryResponse([['{"Plan": {}}']]),
            );

        const { result } = renderHook(() =>
            useQueryPlan(`SELECT ${testCounter}`, 1, 'testdb'),
        );

        await act(async () => {
            result.current.fetch();
        });

        await waitFor(() => {
            expect(result.current.error).not.toBeNull();
        });

        expect(result.current.jsonPlan).toBeNull();
        expect(result.current.error).toContain(
            'no plan structure',
        );
    });

    it('accepts a JSON array of bare plan objects', async () => {
        const bare = [{ 'Node Type': 'Result' }];

        mockApiFetch
            .mockResolvedValueOnce(
                makeErrorResponse('text error'),
            )
            .mockResolvedValueOnce(
                makeQueryResponse([[JSON.stringify(bare)]]),
            );

        const { result } = renderHook(() =>
            useQueryPlan(`SELECT ${testCounter}`, 1, 'testdb'),
        );

        await act(async () => {
            result.current.fetch();
        });

        await waitFor(() => {
            expect(result.current.jsonPlan).not.toBeNull();
        });

        expect(
            result.current.jsonPlan?.[0]['Node Type'],
        ).toBe('Result');
    });
});

describe('fetchTextPlan', () => {
    beforeEach(() => {
        vi.clearAllMocks();
        testCounter++;
    });

    it('returns the text plan, using GENERIC_PLAN for parameters', async () => {
        mockApiFetch.mockResolvedValue(makeQueryResponse([
            ['Index Scan using customers_pkey on customers'],
            ['  Index Cond: (id = $1)'],
        ]));

        const plan = await fetchTextPlan(
            `SELECT * FROM customers_${testCounter} WHERE id = $1`,
            1,
            'testdb',
        );

        expect(plan).toBe(
            'Index Scan using customers_pkey on customers\n'
            + '  Index Cond: (id = $1)',
        );
        expect(mockApiFetch).toHaveBeenCalledTimes(1);
        const body = JSON.parse(mockApiFetch.mock.calls[0][1].body);
        expect(body.query).toMatch(
            /^EXPLAIN \/\* ai_dba_wb_internal \*\/ \(GENERIC_PLAN\) SELECT/,
        );
        expect(body.database_name).toBe('testdb');
    });

    it('returns null without a request for a non-explainable statement', async () => {
        const plan = await fetchTextPlan('VACUUM foo', 1, 'testdb');

        expect(plan).toBeNull();
        expect(mockApiFetch).not.toHaveBeenCalled();
    });

    it('returns null when the request fails', async () => {
        mockApiFetch.mockResolvedValue(makeErrorResponse('boom'));

        const plan = await fetchTextPlan(
            `SELECT ${testCounter}`, 1, 'testdb',
        );

        expect(plan).toBeNull();
    });

    it('returns null for an empty plan', async () => {
        mockApiFetch.mockResolvedValue(makeQueryResponse([]));

        const plan = await fetchTextPlan(
            `SELECT ${testCounter}`, 1, 'testdb',
        );

        expect(plan).toBeNull();
    });

    it('reuses a text plan cached by useQueryPlan', async () => {
        const query = `SELECT ${testCounter} FROM cached`;
        mockApiFetch.mockImplementation(
            (_url: string, init: { body: string }) => Promise.resolve(
                JSON.parse(init.body).query.includes('FORMAT JSON')
                    ? makeQueryResponse([['[{"Plan": {}}]']])
                    : makeQueryResponse([['Seq Scan on cached']]),
            ),
        );
        const { result } = renderHook(
            () => useQueryPlan(query, 1, 'testdb'),
        );
        act(() => {
            result.current.fetch();
        });
        await waitFor(() => {
            expect(result.current.textPlan).toBe('Seq Scan on cached');
        });
        mockApiFetch.mockClear();

        const plan = await fetchTextPlan(query, 1, 'testdb');

        expect(plan).toBe('Seq Scan on cached');
        expect(mockApiFetch).not.toHaveBeenCalled();
    });
});

describe('classifyExplainSupport', () => {
    const explainable = [
        'SELECT 1',
        'select 1',
        '  \n\t SELECT 1',
        'SELECT 1  \n ',
        '(SELECT 1)',
        '( SELECT 1 UNION SELECT 2 )',
        'INSERT INTO t VALUES (1)',
        'UPDATE t SET a = 1',
        'DELETE FROM t',
        'MERGE INTO t USING s ON t.id = s.id',
        'VALUES (1), (2)',
        'EXECUTE my_plan(1)',
        'DECLARE c CURSOR FOR SELECT 1',
        'WITH cte AS (SELECT 1) SELECT * FROM cte',
        'TABLE foo',
        'table  foo',
        '  ( TABLE foo )',
        '/* tag */ TABLE public.foo',
        '-- app: reports\nSELECT 1',
        '--comment\n-- another\n  SELECT 1',
        '-- app: reports\rSELECT 1',
        '-- app: reports\r\nSELECT 1',
        '--a\r--b\rSELECT 1',
        'CREATE TABLE t AS -- c\rSELECT 1',
        '/* tag: worker */ SELECT 1',
        '/* multi\nline */\nSELECT 1',
        '/* a */ -- b\n (SELECT 1)',
        '/* a /* b */ VACUUM */ SELECT 1',
        '/* a /* b /* c */ */ VACUUM */ SELECT 1',
        '/*/* a */*/ SELECT 1',
        'CREATE TABLE t AS SELECT 1',
        'create table t as select 1',
        'CREATE TABLE t (a, b) AS SELECT 1, 2',
        'CREATE TEMP TABLE t AS SELECT 1',
        'CREATE TEMPORARY TABLE t AS VALUES (1)',
        'CREATE UNLOGGED TABLE t AS SELECT 1',
        'CREATE GLOBAL TEMPORARY TABLE t AS SELECT 1',
        'CREATE TABLE t AS (SELECT 1)',
        'CREATE TABLE t AS WITH c AS (SELECT 1) SELECT * FROM c',
        'CREATE TABLE t AS EXECUTE p',
        'CREATE TABLE t AS /* c */ SELECT 1',
        'CREATE TABLE t AS -- c\nSELECT 1',
        'CREATE TABLE t AS /* a /* b */ VACUUM */ (SELECT 1)',
        'CREATE TABLE t (a, b) AS /* c */ VALUES (1, 2)',
        'CREATE MATERIALIZED VIEW mv AS SELECT 1',
        'create materialized view if not exists mv as select 1',
    ];

    for (const stmt of explainable) {
        it(`treats as planned: ${JSON.stringify(stmt)}`, () => {
            expect(classifyExplainSupport(stmt)).toBe('plan');
        });
    }

    const planless = [
        'REFRESH MATERIALIZED VIEW mv',
        'refresh materialized view mv',
        'REFRESH   MATERIALIZED\n  VIEW CONCURRENTLY public.mv',
        '/* tag */ REFRESH MATERIALIZED VIEW mv',
    ];

    for (const stmt of planless) {
        it(`treats as planless: ${JSON.stringify(stmt)}`, () => {
            expect(classifyExplainSupport(stmt)).toBe(
                'planless',
            );
        });
    }

    const nonExplainable = [
        '',
        '   ',
        '\n\t ',
        '-- only a comment',
        '-- only a comment\r',
        '-- note\rVACUUM\nSELECT 1',
        '/* only a comment */',
        '/* unterminated comment',
        '/* outer /* inner */ SELECT 1 */ VACUUM',
        '/* outer /* inner */ SELECT 1',
        '/* a /* b */ VACUUM */ /* c',
        'VACUUM',
        'vacuum',
        'VACUUM (ANALYZE, VERBOSE)',
        'VACUUM FULL public.users',
        'ANALYZE',
        'ANALYZE public.users',
        'REINDEX INDEX users_pkey',
        'CLUSTER users USING users_pkey',
        'CHECKPOINT',
        'TRUNCATE users',
        'COPY users TO STDOUT',
        'SET work_mem = \'64MB\'',
        'SHOW all',
        'BEGIN',
        'COMMIT',
        'GRANT SELECT ON users TO bob',
        'CREATE INDEX idx ON users (id)',
        'CREATE UNIQUE INDEX idx ON users (id)',
        'CREATE TABLE t (a int, b int)',
        'CREATE TABLE t (a int GENERATED ALWAYS AS (1) STORED)',
        'CREATE TABLE t (a int GENERATED BY DEFAULT AS IDENTITY)',
        'CREATE TABLE t (a int GENERATED ALWAYS AS /* c */ (1) STORED)',
        'CREATE TABLE t AS /* unterminated SELECT 1',
        'CREATE TABLE t AS -- SELECT 1',
        'CREATE VIEW v AS SELECT 1',
        'DROP TABLE t',
        'ALTER TABLE t ADD COLUMN a int',
        'SELECTIVE_FUNCTION()',
        'LISTEN channel',
        '-- SELECT 1',
        '/* SELECT 1 */',
        'TABLES',
        'TABLESAMPLE bernoulli (10)',
        'REFRESH MATERIALIZED VIEWS_LIST',
        'REFRESHING something',
    ];

    for (const stmt of nonExplainable) {
        it(`treats as unsupported: ${JSON.stringify(stmt)}`, () => {
            expect(classifyExplainSupport(stmt)).toBe(
                'unsupported',
            );
        });
    }

    it('tolerates a null-ish query', () => {
        expect(
            classifyExplainSupport(
                undefined as unknown as string,
            ),
        ).toBe('unsupported');
    });
});
