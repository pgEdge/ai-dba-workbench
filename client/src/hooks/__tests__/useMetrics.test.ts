/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { renderHook, waitFor, act } from '@testing-library/react';
import { useMetrics, useBaselines } from '../useMetrics';
import type { MetricQueryParams } from '../../components/Dashboard/types';
import { MAX_CONNECTION_IDS_PER_REQUEST } from '../../utils/connectionIdBatches';

// ---------------------------------------------------------------------------
// Mocks
// ---------------------------------------------------------------------------

const mockApiGet = vi.fn();

vi.mock('../../utils/apiClient', () => ({
    apiGet: (...args: unknown[]) => mockApiGet(...args),
}));

const mockUser = { id: 1, username: 'testuser' };
let mockRefreshTrigger = 0;
let mockTimeRange: {
    range: string;
    customStart?: string;
    customEnd?: string;
} = { range: '24h' };

vi.mock('../../contexts/useAuth', () => ({
    useAuth: () => ({ user: mockUser }),
}));

vi.mock('../../contexts/useDashboard', () => ({
    useDashboard: () => ({
        refreshTrigger: mockRefreshTrigger,
        timeRange: mockTimeRange,
    }),
}));

const CUSTOM_START = '2026-05-01T00:00:00.000Z';
const CUSTOM_END = '2026-05-01T06:00:00.000Z';

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

function makeMetricSeries() {
    return [
        {
            name: 'cpu_usage',
            data: [10, 20, 30, 40, 50],
            timestamps: ['2024-01-01T00:00:00Z', '2024-01-01T01:00:00Z'],
        },
    ];
}

function makeBaselines() {
    return [
        {
            metric_name: 'cpu_usage',
            mean: 30.5,
            stddev: 10.2,
            p50: 30,
            p95: 48,
            p99: 50,
        },
    ];
}

// ---------------------------------------------------------------------------
// Tests - useMetrics
// ---------------------------------------------------------------------------

describe('useMetrics', () => {
    beforeEach(() => {
        vi.clearAllMocks();
        mockRefreshTrigger = 0;
        mockTimeRange = { range: '24h' };
    });

    afterEach(() => {
        vi.resetAllMocks();
    });

    it('returns initial state when params is null', () => {
        const { result } = renderHook(() => useMetrics(null));

        expect(result.current.data).toBeNull();
        expect(result.current.loading).toBe(false);
        expect(result.current.error).toBeNull();
        expect(typeof result.current.refetch).toBe('function');
    });

    it('fetches data when params are provided', async () => {
        mockApiGet.mockResolvedValueOnce(makeMetricSeries());

        const params: MetricQueryParams = {
            probeName: 'pg_stat_activity',
            timeRange: '24h',
            connectionId: 1,
        };

        const { result } = renderHook(() => useMetrics(params));

        await waitFor(() => {
            expect(result.current.data).not.toBeNull();
        });

        expect(mockApiGet).toHaveBeenCalledTimes(1);
        expect(mockApiGet).toHaveBeenCalledWith(
            expect.stringContaining('/api/v1/metrics/query?'),
        );
        expect(result.current.data).toEqual(makeMetricSeries());
    });

    it('builds URL with all parameters', async () => {
        mockApiGet.mockResolvedValueOnce(makeMetricSeries());

        const params: MetricQueryParams = {
            probeName: 'pg_stat_user_tables',
            timeRange: '7d',
            connectionId: 5,
            databaseName: 'mydb',
            schemaName: 'public',
            tableName: 'users',
            buckets: 60,
            aggregation: 'avg',
            metrics: ['seq_scan', 'idx_scan'],
        };

        renderHook(() => useMetrics(params));

        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalled();
        });

        const url = mockApiGet.mock.calls[0][0];
        expect(url).toContain('probe_name=pg_stat_user_tables');
        expect(url).toContain('time_range=7d');
        expect(url).toContain('connection_id=5');
        expect(url).toContain('database_name=mydb');
        expect(url).toContain('schema_name=public');
        expect(url).toContain('table_name=users');
        expect(url).toContain('buckets=60');
        expect(url).toContain('aggregation=avg');
        expect(url).toContain('metrics=seq_scan%2Cidx_scan');
    });

    it('builds URL with connection_ids array', async () => {
        mockApiGet.mockResolvedValueOnce(makeMetricSeries());

        const params: MetricQueryParams = {
            probeName: 'pg_stat_activity',
            timeRange: '24h',
            connectionIds: [1, 2, 3],
        };

        renderHook(() => useMetrics(params));

        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalled();
        });

        const url = mockApiGet.mock.calls[0][0];
        expect(url).toContain('connection_ids=1%2C2%2C3');
    });

    it('builds URL with index_name when indexName is set', async () => {
        mockApiGet.mockResolvedValueOnce(makeMetricSeries());

        const params: MetricQueryParams = {
            probeName: 'pg_stat_all_indexes',
            timeRange: '24h',
            connectionId: 5,
            databaseName: 'mydb',
            schemaName: 'public',
            indexName: 'pk_orders',
            metrics: ['idx_scan_per_sec'],
        };

        renderHook(() => useMetrics(params));

        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalled();
        });

        const url = mockApiGet.mock.calls[0][0];
        expect(url).toContain('index_name=pk_orders');
        // The index name must not leak into table_name.
        expect(url).not.toContain('table_name');
    });

    it('omits index_name when indexName is not set', async () => {
        mockApiGet.mockResolvedValueOnce(makeMetricSeries());

        const params: MetricQueryParams = {
            probeName: 'pg_stat_user_tables',
            timeRange: '24h',
            connectionId: 5,
            tableName: 'orders',
        };

        renderHook(() => useMetrics(params));

        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalled();
        });

        const url = mockApiGet.mock.calls[0][0];
        expect(url).not.toContain('index_name');
        expect(url).toContain('table_name=orders');
    });

    it('builds URL with mount_point when mountPoint is set', async () => {
        mockApiGet.mockResolvedValueOnce(makeMetricSeries());

        const params: MetricQueryParams = {
            probeName: 'pg_sys_disk_info',
            timeRange: '24h',
            connectionId: 5,
            mountPoint: '/var/lib/postgresql',
            metrics: ['used_space', 'free_space', 'total_space'],
        };

        renderHook(() => useMetrics(params));

        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalled();
        });

        const url = mockApiGet.mock.calls[0][0];
        expect(url).toContain('mount_point=%2Fvar%2Flib%2Fpostgresql');
    });

    it('builds URL with exclude_system_schemas when set', async () => {
        mockApiGet.mockResolvedValueOnce(makeMetricSeries());

        const params: MetricQueryParams = {
            probeName: 'pg_stat_all_tables',
            timeRange: '1h',
            connectionId: 5,
            databaseName: 'appdb',
            excludeSystemSchemas: true,
            metrics: ['dead_tuple_ratio'],
        };

        renderHook(() => useMetrics(params));

        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalled();
        });

        const url = mockApiGet.mock.calls[0][0];
        expect(url).toContain('exclude_system_schemas=true');
    });

    it('omits exclude_system_schemas when not set', async () => {
        mockApiGet.mockResolvedValueOnce(makeMetricSeries());

        const params: MetricQueryParams = {
            probeName: 'pg_stat_all_tables',
            timeRange: '1h',
            connectionId: 5,
            excludeSystemSchemas: false,
        };

        renderHook(() => useMetrics(params));

        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalled();
        });

        const url = mockApiGet.mock.calls[0][0];
        expect(url).not.toContain('exclude_system_schemas');
    });

    it('omits mount_point when mountPoint is not set', async () => {
        mockApiGet.mockResolvedValueOnce(makeMetricSeries());

        const params: MetricQueryParams = {
            probeName: 'pg_sys_disk_info',
            timeRange: '24h',
            connectionId: 5,
        };

        renderHook(() => useMetrics(params));

        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalled();
        });

        const url = mockApiGet.mock.calls[0][0];
        expect(url).not.toContain('mount_point');
    });

    it('builds URL with queryid when queryId is set', async () => {
        mockApiGet.mockResolvedValueOnce(makeMetricSeries());

        const params: MetricQueryParams = {
            probeName: 'pg_stat_statements',
            timeRange: '24h',
            connectionId: 5,
            databaseName: 'mydb',
            queryId: '-1234567890123456789',
            metrics: ['calls'],
        };

        renderHook(() => useMetrics(params));

        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalled();
        });

        const url = mockApiGet.mock.calls[0][0];
        expect(url).toContain('queryid=-1234567890123456789');
    });

    it('omits queryid when queryId is not set', async () => {
        mockApiGet.mockResolvedValueOnce(makeMetricSeries());

        const params: MetricQueryParams = {
            probeName: 'pg_stat_statements',
            timeRange: '24h',
            connectionId: 5,
        };

        renderHook(() => useMetrics(params));

        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalled();
        });

        const url = mockApiGet.mock.calls[0][0];
        expect(url).not.toContain('queryid');
        expect(url).not.toContain('statement_database_name');
    });

    it('builds URL with statement_database_name when set', async () => {
        mockApiGet.mockResolvedValueOnce(makeMetricSeries());

        const params: MetricQueryParams = {
            probeName: 'pg_stat_statements',
            timeRange: '24h',
            connectionId: 5,
            databaseName: 'postgres',
            queryId: '42',
            statementDatabaseName: 'my db',
            metrics: ['calls'],
        };

        renderHook(() => useMetrics(params));

        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalled();
        });

        const url = mockApiGet.mock.calls[0][0];
        expect(url).toContain('database_name=postgres');
        expect(url).toContain('statement_database_name=my+db');
    });

    it('sets loading to true during initial fetch', async () => {
        let resolvePromise: (value: unknown) => void;
        mockApiGet.mockImplementationOnce(() =>
            new Promise(resolve => {
                resolvePromise = resolve;
            }),
        );

        const params: MetricQueryParams = {
            probeName: 'pg_stat_activity',
            timeRange: '24h',
        };

        const { result } = renderHook(() => useMetrics(params));

        expect(result.current.loading).toBe(true);

        await act(async () => {
            resolvePromise!(makeMetricSeries());
        });

        await waitFor(() => {
            expect(result.current.loading).toBe(false);
        });
    });

    it('sets error on API failure', async () => {
        mockApiGet.mockRejectedValueOnce(new Error('Network error'));

        const params: MetricQueryParams = {
            probeName: 'pg_stat_activity',
            timeRange: '24h',
        };

        const { result } = renderHook(() => useMetrics(params));

        await waitFor(() => {
            expect(result.current.error).toBe('Network error');
        });

        expect(result.current.data).toBeNull();
        expect(result.current.loading).toBe(false);
    });

    it('refetch triggers a new API call', async () => {
        mockApiGet.mockResolvedValue(makeMetricSeries());

        const params: MetricQueryParams = {
            probeName: 'pg_stat_activity',
            timeRange: '24h',
        };

        const { result } = renderHook(() => useMetrics(params));

        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalledTimes(1);
        });

        await act(async () => {
            result.current.refetch();
        });

        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalledTimes(2);
        });
    });

    it('refetches when params change', async () => {
        mockApiGet.mockResolvedValue(makeMetricSeries());

        const { rerender } = renderHook(
            ({ params }: { params: MetricQueryParams }) => useMetrics(params),
            {
                initialProps: {
                    params: {
                        probeName: 'probe1',
                        timeRange: '24h',
                    },
                },
            },
        );

        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalledTimes(1);
        });

        rerender({
            params: {
                probeName: 'probe2',
                timeRange: '24h',
            },
        });

        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalledTimes(2);
        });
    });

    /*
     * A response for a superseded query must not land on the current
     * one: the effect cleanup used to clear a mounted flag that the next
     * run set straight back, so the older response passed the guard.
     */
    it('discards a superseded response that settles late', async () => {
        let resolveFirst: (value: unknown) => void = () => undefined;
        let resolveSecond: (value: unknown) => void = () => undefined;
        mockApiGet
            .mockImplementationOnce(() => new Promise((resolve) => {
                resolveFirst = resolve;
            }))
            .mockImplementationOnce(() => new Promise((resolve) => {
                resolveSecond = resolve;
            }));
        const series = (metric: string) => [{
            name: metric, metric, data: [{ time: 't', value: 1 }],
        }];

        const { result, rerender } = renderHook(
            ({ params }: { params: MetricQueryParams }) => useMetrics(params),
            { initialProps: { params: { probeName: 'old', timeRange: '24h' } } },
        );
        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalledTimes(1);
        });

        rerender({ params: { probeName: 'new', timeRange: '24h' } });
        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalledTimes(2);
        });

        await act(async () => {
            resolveSecond(series('new_metric'));
        });
        await waitFor(() => {
            expect(result.current.data?.[0].metric).toBe('new_metric');
        });

        await act(async () => {
            resolveFirst(series('old_metric'));
        });
        expect(result.current.data?.[0].metric).toBe('new_metric');
        expect(result.current.loading).toBe(false);
    });

    it('keeps loading while the current request is pending after a superseded one settles', async () => {
        let resolveFirst: (value: unknown) => void = () => undefined;
        mockApiGet
            .mockImplementationOnce(() => new Promise((resolve) => {
                resolveFirst = resolve;
            }))
            .mockImplementationOnce(() => new Promise(() => undefined));

        const { result, rerender } = renderHook(
            ({ params }: { params: MetricQueryParams }) => useMetrics(params),
            { initialProps: { params: { probeName: 'old', timeRange: '24h' } } },
        );
        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalledTimes(1);
        });
        rerender({ params: { probeName: 'new', timeRange: '24h' } });
        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalledTimes(2);
        });

        await act(async () => {
            resolveFirst(makeMetricSeries());
        });
        expect(result.current.loading).toBe(true);
        expect(result.current.data).toBeNull();
    });

    it('clears loading when params become null during the initial fetch', async () => {
        let resolveFirst: (value: unknown) => void = () => undefined;
        mockApiGet.mockImplementationOnce(() => new Promise((resolve) => {
            resolveFirst = resolve;
        }));

        const { result, rerender } = renderHook(
            ({ params }: { params: MetricQueryParams | null }) =>
                useMetrics(params),
            {
                initialProps: {
                    params: { probeName: 'old', timeRange: '24h' } as
                        MetricQueryParams | null,
                },
            },
        );
        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalledTimes(1);
        });
        expect(result.current.loading).toBe(true);

        rerender({ params: null });
        await waitFor(() => {
            expect(result.current.loading).toBe(false);
        });

        // The abandoned response must still not land.
        await act(async () => {
            resolveFirst(makeMetricSeries());
        });
        expect(result.current.loading).toBe(false);
        expect(result.current.data).toBeNull();
        expect(mockApiGet).toHaveBeenCalledTimes(1);
    });

    it('resets initial load state when indexName changes so loading flashes again', async () => {
        // Initial index resolves immediately.
        mockApiGet.mockResolvedValueOnce(makeMetricSeries());

        const { result, rerender } = renderHook(
            ({ params }: { params: MetricQueryParams }) => useMetrics(params),
            {
                initialProps: {
                    params: {
                        probeName: 'pg_stat_all_indexes',
                        timeRange: '24h',
                        connectionId: 5,
                        indexName: 'pk_orders',
                    },
                },
            },
        );

        // Wait for initial load to complete.
        await waitFor(() => {
            expect(result.current.data).not.toBeNull();
        });
        expect(result.current.loading).toBe(false);

        // Switching to a different index should reset initialLoadDoneRef,
        // so the next fetch flashes loading to true (no stale data shown).
        let resolvePromise: (value: unknown) => void;
        mockApiGet.mockImplementationOnce(() =>
            new Promise(resolve => {
                resolvePromise = resolve;
            }),
        );

        rerender({
            params: {
                probeName: 'pg_stat_all_indexes',
                timeRange: '24h',
                connectionId: 5,
                indexName: 'idx_customers_email',
            },
        });

        await waitFor(() => {
            expect(result.current.loading).toBe(true);
        });

        await act(async () => {
            resolvePromise!(makeMetricSeries());
        });

        await waitFor(() => {
            expect(result.current.loading).toBe(false);
        });

        const url = mockApiGet.mock.calls[1][0];
        expect(url).toContain('index_name=idx_customers_email');
    });

    it('does not flash loading on auto-refresh after initial load', async () => {
        mockApiGet.mockResolvedValue(makeMetricSeries());

        const params: MetricQueryParams = {
            probeName: 'pg_stat_activity',
            timeRange: '24h',
        };

        const { result, rerender } = renderHook(() => useMetrics(params));

        // Wait for initial load
        await waitFor(() => {
            expect(result.current.data).not.toBeNull();
        });

        expect(result.current.loading).toBe(false);

        // Simulate refetch (after initial load)
        await act(async () => {
            result.current.refetch();
        });

        // Loading should not flash to true after initial load
        // (due to initialLoadDoneRef pattern)
        rerender();
        expect(result.current.loading).toBe(false);
    });
});

// ---------------------------------------------------------------------------
// Tests - useMetrics with a custom time range
// ---------------------------------------------------------------------------

describe('useMetrics with a custom time range', () => {
    beforeEach(() => {
        vi.clearAllMocks();
        mockRefreshTrigger = 0;
        mockTimeRange = { range: '24h' };
    });

    afterEach(() => {
        vi.resetAllMocks();
    });

    /** Decode a captured request URL so ISO timestamps read plainly. */
    const decodedUrl = (index: number): string =>
        decodeURIComponent(mockApiGet.mock.calls[index][0] as string);

    it('emits the window bounds when the range is custom', async () => {
        mockApiGet.mockResolvedValue(makeMetricSeries());
        mockTimeRange = {
            range: 'custom',
            customStart: CUSTOM_START,
            customEnd: CUSTOM_END,
        };

        renderHook(() =>
            useMetrics({ probeName: 'pg_stat_activity', timeRange: 'custom' }),
        );

        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalled();
        });

        const url = decodedUrl(0);
        expect(url).toContain('time_range=custom');
        expect(url).toContain(`time_start=${CUSTOM_START}`);
        expect(url).toContain(`time_end=${CUSTOM_END}`);
    });

    it('omits the bounds for a preset range even when a window is held', async () => {
        mockApiGet.mockResolvedValue(makeMetricSeries());
        mockTimeRange = {
            range: '24h',
            customStart: CUSTOM_START,
            customEnd: CUSTOM_END,
        };

        renderHook(() =>
            useMetrics({ probeName: 'pg_stat_activity', timeRange: '24h' }),
        );

        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalled();
        });

        const url = decodedUrl(0);
        expect(url).toContain('time_range=24h');
        expect(url).not.toContain('time_start');
        expect(url).not.toContain('time_end');
    });

    it('refetches when the custom window changes', async () => {
        mockApiGet.mockResolvedValue(makeMetricSeries());
        mockTimeRange = {
            range: 'custom',
            customStart: CUSTOM_START,
            customEnd: CUSTOM_END,
        };
        const params = {
            probeName: 'pg_stat_activity',
            timeRange: 'custom' as const,
        };

        const { rerender } = renderHook(() => useMetrics(params));

        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalledTimes(1);
        });

        const newEnd = '2026-05-01T12:00:00.000Z';
        mockTimeRange = {
            range: 'custom',
            customStart: CUSTOM_START,
            customEnd: newEnd,
        };
        rerender();

        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalledTimes(2);
        });

        expect(decodedUrl(1)).toContain(`time_end=${newEnd}`);
    });

    it('flashes loading again when the custom window changes', async () => {
        mockApiGet.mockResolvedValueOnce(makeMetricSeries());
        mockTimeRange = {
            range: 'custom',
            customStart: CUSTOM_START,
            customEnd: CUSTOM_END,
        };
        const params = {
            probeName: 'pg_stat_activity',
            timeRange: 'custom' as const,
        };

        const { result, rerender } = renderHook(() => useMetrics(params));

        await waitFor(() => {
            expect(result.current.data).not.toBeNull();
        });
        expect(result.current.loading).toBe(false);

        // The next window's fetch is held open so the loading state that
        // the initialLoadDoneRef reset produces is observable.
        let resolvePromise: ((value: unknown) => void) | undefined;
        mockApiGet.mockImplementationOnce(() =>
            new Promise(resolve => {
                resolvePromise = resolve;
            }),
        );

        mockTimeRange = {
            range: 'custom',
            customStart: '2026-04-01T00:00:00.000Z',
            customEnd: '2026-04-01T06:00:00.000Z',
        };
        rerender();

        await waitFor(() => {
            expect(result.current.loading).toBe(true);
        });

        await act(async () => {
            resolvePromise?.(makeMetricSeries());
        });

        await waitFor(() => {
            expect(result.current.loading).toBe(false);
        });
    });

    it('skips the request when a custom range has no bounds', async () => {
        mockApiGet.mockResolvedValue(makeMetricSeries());
        mockTimeRange = { range: 'custom' };

        const { result } = renderHook(() =>
            useMetrics({ probeName: 'pg_stat_activity', timeRange: 'custom' }),
        );

        await waitFor(() => {
            expect(result.current.loading).toBe(false);
        });

        // The server would answer 400, so no request is made at all.
        expect(mockApiGet).not.toHaveBeenCalled();
        expect(result.current.data).toBeNull();
        expect(result.current.error).toBeNull();
    });

    it('skips the request when only one bound is present', async () => {
        mockApiGet.mockResolvedValue(makeMetricSeries());
        mockTimeRange = { range: 'custom', customStart: CUSTOM_START };

        renderHook(() =>
            useMetrics({ probeName: 'pg_stat_activity', timeRange: 'custom' }),
        );

        await waitFor(() => {
            expect(mockApiGet).not.toHaveBeenCalled();
        });
    });

    it('retains loaded data when the window is cleared mid-session', async () => {
        mockApiGet.mockResolvedValue(makeMetricSeries());
        mockTimeRange = {
            range: 'custom',
            customStart: CUSTOM_START,
            customEnd: CUSTOM_END,
        };
        const params = {
            probeName: 'pg_stat_activity',
            timeRange: 'custom' as const,
        };

        const { result, rerender } = renderHook(() => useMetrics(params));

        await waitFor(() => {
            expect(result.current.data).not.toBeNull();
        });

        mockTimeRange = { range: 'custom' };
        rerender();

        expect(mockApiGet).toHaveBeenCalledTimes(1);
        expect(result.current.data).toEqual(makeMetricSeries());
        expect(result.current.error).toBeNull();

    });
    // -----------------------------------------------------------------
    // The envelope returned by the metrics query endpoint
    // -----------------------------------------------------------------

    describe('envelope', () => {
        const params: MetricQueryParams = {
            probeName: 'pg_sys_cpu',
            timeRange: '7d',
            connectionId: 1,
        };

        const envelope = (
            overrides: Record<string, unknown> = {},
        ): Record<string, unknown> => ({
            probe_name: 'pg_sys_cpu',
            connection_ids: [1],
            time_range: '7d',
            time_start: '2026-09-09T10:00:00Z',
            time_end: '2026-09-16T10:00:00Z',
            bucket_seconds: 4032,
            buckets: 150,
            aggregation: 'avg',
            series: [
                {
                    name: 'cpu',
                    metric: 'cpu',
                    unit: '',
                    data: [
                        { time: '2026-09-09T10:00:00Z', value: 42.1 },
                        { time: '2026-09-09T11:07:12Z', value: null },
                        {
                            time: '2026-09-09T12:14:24Z',
                            value: 42.1,
                            filled: true,
                        },
                    ],
                },
            ],
            ...overrides,
        });

        it('exposes the series and the queried window', async () => {
            mockApiGet.mockResolvedValueOnce(envelope());

            const { result } = renderHook(() => useMetrics(params));

            await waitFor(() => {
                expect(result.current.data).not.toBeNull();
            });

            expect(result.current.data).toHaveLength(1);
            expect(result.current.data?.[0].data[1].value).toBeNull();
            expect(result.current.data?.[0].data[2].filled).toBe(true);
            expect(result.current.window).toEqual({
                start: '2026-09-09T10:00:00Z',
                end: '2026-09-16T10:00:00Z',
                bucketSeconds: 4032,
                buckets: 150,
            });
        });

        it('omits the bucket count when the envelope has none', async () => {
            mockApiGet.mockResolvedValueOnce(envelope({ buckets: undefined }));

            const { result } = renderHook(() => useMetrics(params));

            await waitFor(() => {
                expect(result.current.window).not.toBeNull();
            });

            expect(result.current.window).not.toHaveProperty('buckets');
        });

        it('reports no window when the envelope omits one', async () => {
            mockApiGet.mockResolvedValueOnce(envelope({
                time_start: undefined,
                bucket_seconds: 0,
            }));

            const { result } = renderHook(() => useMetrics(params));

            await waitFor(() => {
                expect(result.current.data).not.toBeNull();
            });

            expect(result.current.window).toBeNull();
        });

        it('treats a null series list as no data', async () => {
            mockApiGet.mockResolvedValueOnce(envelope({ series: null }));

            const { result } = renderHook(() => useMetrics(params));

            await waitFor(() => {
                expect(result.current.window).not.toBeNull();
            });

            expect(result.current.data).toBeNull();
        });

        it('accepts a bare array from a server without the envelope',
            async () => {
                mockApiGet.mockResolvedValueOnce(makeMetricSeries());

                const { result } = renderHook(() => useMetrics(params));

                await waitFor(() => {
                    expect(result.current.data).not.toBeNull();
                });

                expect(result.current.window).toBeNull();
            });

        it('yields no data for an empty response body', async () => {
            mockApiGet.mockResolvedValueOnce(null);

            const { result } = renderHook(() => useMetrics(params));

            await waitFor(() => {
                expect(mockApiGet).toHaveBeenCalledTimes(1);
            });

            expect(result.current.data).toBeNull();
            expect(result.current.window).toBeNull();
        });

        it('clears the window when the request fails', async () => {
            mockApiGet.mockResolvedValueOnce(envelope());
            const { result, rerender } = renderHook(
                () => useMetrics(params),
            );

            await waitFor(() => {
                expect(result.current.window).not.toBeNull();
            });

            mockApiGet.mockRejectedValueOnce(new Error('boom'));
            mockRefreshTrigger = 1;
            rerender();

            await waitFor(() => {
                expect(result.current.error).toBe('boom');
            });

            expect(result.current.window).toBeNull();
        });
    });

});

// ---------------------------------------------------------------------------
// Tests - useBaselines
// ---------------------------------------------------------------------------

describe('useBaselines', () => {
    beforeEach(() => {
        vi.clearAllMocks();
    });

    it('returns initial state when probeName is null', () => {
        const { result } = renderHook(() =>
            useBaselines(null, 1),
        );

        expect(result.current.baselines).toBeNull();
        expect(result.current.loading).toBe(false);
        expect(result.current.error).toBeNull();
    });

    it('returns initial state when connectionId is null', () => {
        const { result } = renderHook(() =>
            useBaselines('pg_stat_activity', null),
        );

        expect(result.current.baselines).toBeNull();
        expect(result.current.loading).toBe(false);
        expect(result.current.error).toBeNull();
    });

    it('fetches baselines when probeName and connectionId are provided', async () => {
        mockApiGet.mockResolvedValueOnce(makeBaselines());

        const { result } = renderHook(() =>
            useBaselines('pg_stat_activity', 1),
        );

        await waitFor(() => {
            expect(result.current.baselines).not.toBeNull();
        });

        expect(mockApiGet).toHaveBeenCalledTimes(1);
        expect(mockApiGet).toHaveBeenCalledWith(
            expect.stringContaining('/api/v1/metrics/baselines?'),
        );
        expect(result.current.baselines).toEqual(makeBaselines());
    });

    it('builds URL with metrics parameter', async () => {
        mockApiGet.mockResolvedValueOnce(makeBaselines());

        renderHook(() =>
            useBaselines('pg_stat_activity', 1, ['cpu_usage', 'memory']),
        );

        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalled();
        });

        const url = mockApiGet.mock.calls[0][0];
        expect(url).toContain('probe_name=pg_stat_activity');
        expect(url).toContain('connection_id=1');
        expect(url).toContain('metrics=cpu_usage%2Cmemory');
    });

    it('sets loading to true during fetch', async () => {
        let resolvePromise: (value: unknown) => void;
        mockApiGet.mockImplementationOnce(() =>
            new Promise(resolve => {
                resolvePromise = resolve;
            }),
        );

        const { result } = renderHook(() =>
            useBaselines('pg_stat_activity', 1),
        );

        expect(result.current.loading).toBe(true);

        await act(async () => {
            resolvePromise!(makeBaselines());
        });

        await waitFor(() => {
            expect(result.current.loading).toBe(false);
        });
    });

    it('sets error on API failure', async () => {
        mockApiGet.mockRejectedValueOnce(new Error('Baseline fetch failed'));

        const { result } = renderHook(() =>
            useBaselines('pg_stat_activity', 1),
        );

        await waitFor(() => {
            expect(result.current.error).toBe('Baseline fetch failed');
        });

        expect(result.current.baselines).toBeNull();
        expect(result.current.loading).toBe(false);
    });

    it('refetches when connectionId changes', async () => {
        mockApiGet.mockResolvedValue(makeBaselines());

        const { rerender } = renderHook(
            ({ connectionId }) => useBaselines('pg_stat_activity', connectionId),
            { initialProps: { connectionId: 1 } },
        );

        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalledTimes(1);
        });

        rerender({ connectionId: 2 });

        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalledTimes(2);
        });

        const url = mockApiGet.mock.calls[1][0];
        expect(url).toContain('connection_id=2');
    });

    it('refetches when probeName changes', async () => {
        mockApiGet.mockResolvedValue(makeBaselines());

        const { rerender } = renderHook(
            ({ probeName }) => useBaselines(probeName, 1),
            { initialProps: { probeName: 'probe1' } },
        );

        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalledTimes(1);
        });

        rerender({ probeName: 'probe2' });

        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalledTimes(2);
        });

        const url = mockApiGet.mock.calls[1][0];
        expect(url).toContain('probe_name=probe2');
    });
});

describe('useMetrics connection_ids batching', () => {
    beforeEach(() => {
        vi.clearAllMocks();
        mockRefreshTrigger = 0;
        mockTimeRange = { range: '24h' };
    });

    afterEach(() => {
        vi.resetAllMocks();
    });

    const ids = (count: number): number[] =>
        Array.from({ length: count }, (_, i) => i + 1);

    const requestedIds = (url: string): number[] =>
        (new URLSearchParams(url.split('?')[1]).get('connection_ids') ?? '')
            .split(',')
            .map(Number);

    it('sends one request for a list within the cap', async () => {
        mockApiGet.mockResolvedValue({ series: makeMetricSeries() });

        const params: MetricQueryParams = {
            probeName: 'pg_stat_activity',
            timeRange: '24h',
            connectionIds: ids(MAX_CONNECTION_IDS_PER_REQUEST),
        };

        renderHook(() => useMetrics(params));

        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalledTimes(1);
        });
    });

    it('batches an over-cap list and concatenates the series', async () => {
        // One series per batch, named after its first connection id, so
        // the merge order is visible in the result.
        mockApiGet.mockImplementation((url: string) => Promise.resolve({
            series: [{ name: `batch-${requestedIds(url)[0]}`, data: [1] }],
            time_start: '2026-05-01T00:00:00.000Z',
            time_end: '2026-05-02T00:00:00.000Z',
            bucket_seconds: 60,
        }));

        const params: MetricQueryParams = {
            probeName: 'pg_stat_activity',
            timeRange: '24h',
            connectionIds: ids(250),
        };

        const { result } = renderHook(() => useMetrics(params));

        await waitFor(() => {
            expect(result.current.data).not.toBeNull();
        });

        const urls = mockApiGet.mock.calls.map(call => call[0] as string);
        expect(urls).toHaveLength(3);
        expect(requestedIds(urls[0])).toEqual(ids(250).slice(0, 100));
        expect(requestedIds(urls[1])).toEqual(ids(250).slice(100, 200));
        expect(requestedIds(urls[2])).toEqual(ids(250).slice(200));

        expect(result.current.data?.map(s => s.name)).toEqual([
            'batch-1', 'batch-101', 'batch-201',
        ]);
        // The window is taken from the first batch that reported one.
        expect(result.current.window?.bucketSeconds).toBe(60);
    });

    it('reports an error when one batch fails', async () => {
        mockApiGet.mockImplementation((url: string) =>
            requestedIds(url)[0] === 101
                ? Promise.reject(new Error('batch failed'))
                : Promise.resolve({ series: makeMetricSeries() }),
        );

        const params: MetricQueryParams = {
            probeName: 'pg_stat_activity',
            timeRange: '24h',
            connectionIds: ids(250),
        };

        const { result } = renderHook(() => useMetrics(params));

        await waitFor(() => {
            expect(result.current.error).toBe('batch failed');
        });
        expect(result.current.data).toBeNull();
        expect(result.current.window).toBeNull();
    });

    it('returns a null series when no batch carried one', async () => {
        mockApiGet.mockResolvedValue(null);

        const params: MetricQueryParams = {
            probeName: 'pg_stat_activity',
            timeRange: '24h',
            connectionIds: ids(150),
        };

        const { result } = renderHook(() => useMetrics(params));

        await waitFor(() => {
            expect(mockApiGet).toHaveBeenCalledTimes(2);
        });
        expect(result.current.data).toBeNull();
        expect(result.current.window).toBeNull();
    });
});
