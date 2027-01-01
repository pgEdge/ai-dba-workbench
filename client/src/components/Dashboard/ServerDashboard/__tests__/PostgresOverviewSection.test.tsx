/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

import { render, screen, waitFor, within } from '@testing-library/react';
import { describe, it, expect, vi, beforeEach } from 'vitest';
import PostgresOverviewSection from '../PostgresOverviewSection';
import type { UseMetricsReturn } from '../../../../hooks/useMetrics';
import type { UseServerCacheHitResult } from '../../../../hooks/useServerCacheHit';
import type { MetricQueryParams, MetricSeries, SparklinePoint, TimeRangeState } from '../../types';
import type { ChartData } from '../../../Chart/types';

// ---------------------------------------------------------------------------
// Mocks
// ---------------------------------------------------------------------------

type UseMetricsFn = (params: MetricQueryParams | null) => UseMetricsReturn;

const mockUseMetrics = vi.fn<UseMetricsFn>();
vi.mock('../../../../hooks/useMetrics', () => ({
    useMetrics: (params: MetricQueryParams | null) => mockUseMetrics(params),
}));

type UseServerCacheHitFn = (
    connectionId: number,
    timeRange: TimeRangeState,
    refreshKey?: number,
) => UseServerCacheHitResult;

const mockUseServerCacheHit = vi.fn<UseServerCacheHitFn>();
vi.mock('../../../../hooks/useServerCacheHit', () => ({
    useServerCacheHit: (
        connectionId: number,
        timeRange: TimeRangeState,
        refreshKey?: number,
    ) => mockUseServerCacheHit(connectionId, timeRange, refreshKey),
}));

const DASHBOARD_TIME_RANGE: TimeRangeState = { range: '1h' };
const DASHBOARD_REFRESH_TRIGGER = 3;

vi.mock('../../../../contexts/useDashboard', () => ({
    useDashboard: () => ({
        timeRange: DASHBOARD_TIME_RANGE,
        refreshTrigger: DASHBOARD_REFRESH_TRIGGER,
    }),
}));

vi.mock('../../../../contexts/useAICapabilities', () => ({
    useAICapabilities: () => ({
        capabilities: null,
        isLoading: false,
        error: null,
        refetch: vi.fn(),
        isAIEnabled: false,
    }),
}));

const mockApiGet = vi.fn();
vi.mock('../../../../utils/apiClient', () => ({
    apiGet: (url: string, options?: { signal?: AbortSignal }) =>
        mockApiGet(url, options) as unknown,
}));

const mockLoggerError = vi.fn();
vi.mock('../../../../utils/logger', () => ({
    logger: {
        error: (...args: unknown[]) => mockLoggerError(...args),
        warn: vi.fn(),
        info: vi.fn(),
        debug: vi.fn(),
    },
}));

/*
 * The Chart mock renders the title plus a serialised description of
 * every series so the tests can assert exactly which metric ends up on
 * which chart, which is the whole point of the split.
 */
vi.mock('../../../Chart', () => ({
    Chart: ({ title, data, valueUnit }: {
        title: string;
        data: ChartData;
        valueUnit?: string;
    }) => (
        <div
            data-testid="chart"
            data-title={title}
            data-categories={(data.categories ?? []).join(',')}
            data-value-unit={valueUnit ?? ''}
        >
            <span>{title}</span>
            {data.series.map((s) => (
                <span
                    key={s.name}
                    data-testid="chart-series"
                    data-chart={title}
                    data-series={s.name}
                    data-values={s.data.join(',')}
                    data-json={JSON.stringify(s.data)}
                    data-filled={(s.filled ?? []).join(',')}
                >
                    {s.name}
                </span>
            ))}
        </div>
    ),
}));

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

/** Rates requested by the Block I/O chart (issue #400). */
const CACHE_KEY = 'blks_hit_per_sec,blks_read_per_sec';

const CONNECTIONS_TITLE = 'Connections (Monitored Database)';
const SESSIONS_TITLE = 'Sessions Established (Monitored Database)';

/** Build the cache hit series the performance summary would return. */
const cachePoints = (values: (number | null)[]): SparklinePoint[] =>
    values.map((value, idx) => ({
        time: `2024-01-01T00:0${idx}:00Z`,
        value,
    }));

/** A resolved useServerCacheHit result for the given ratios. */
const cacheReady = (values: (number | null)[]): UseServerCacheHitResult => ({
    points: cachePoints(values),
    loading: false,
    error: null,
});

/** Build a MetricSeries for the given metric and values. */
const series = (
    metric: string,
    values: (number | null)[],
): MetricSeries => ({
    name: metric,
    metric,
    data: values.map((value, idx) => ({
        time: `2024-01-01T00:0${idx}:00Z`,
        value,
    })),
}) as MetricSeries;

/** Wrap metric series in a resolved UseMetricsReturn. */
const ready = (data: MetricSeries[] | null): UseMetricsReturn => ({
    data,
    window: null,
    loading: false,
    error: null,
    refetch: vi.fn(),
});

/** A UseMetricsReturn that is still loading with no data yet. */
const loading = (): UseMetricsReturn => ({
    data: null,
    window: null,
    loading: true,
    error: null,
    refetch: vi.fn(),
});

/** A UseMetricsReturn that failed, as an older server would. */
const failed = (message: string): UseMetricsReturn => ({
    data: null,
    window: null,
    loading: false,
    error: message,
    refetch: vi.fn(),
});

/**
 * Route each useMetrics call to a response based on the metrics it
 * requests, mirroring how the component issues one query per concern.
 */
const routeMetrics = (
    overrides: Partial<Record<string, UseMetricsReturn>> = {},
): void => {
    mockUseMetrics.mockImplementation((params) => {
        const key = (params?.metrics ?? []).join(',');
        const override = overrides[key];
        if (override) { return override; }

        switch (key) {
            case 'numbackends':
                return ready([series('numbackends', [10, 12])]);
            case 'numbackends,sessions':
                return ready([
                    series('numbackends', [10, 12]),
                    series('sessions', [8000, 8100]),
                ]);
            case 'xact_commit_per_sec':
                return ready([series('xact_commit_per_sec', [12, 25.5])]);
            case 'xact_commit_per_sec,xact_rollback_per_sec':
                return ready([
                    series('xact_commit_per_sec', [100, 200]),
                    series('xact_rollback_per_sec', [1, 2]),
                ]);
            case CACHE_KEY:
                return ready([
                    series('blks_hit_per_sec', [90, 95]),
                    series('blks_read_per_sec', [10, 5]),
                ]);
            case 'temp_bytes_delta':
                return ready([series('temp_bytes_delta', [1024, 2048])]);
            default:
                return ready([
                    series('tup_fetched_per_sec', [1, 2]),
                    series('tup_inserted_per_sec', [3, 4]),
                    series('tup_updated_per_sec', [5, 6]),
                    series('tup_deleted_per_sec', [7, 8]),
                ]);
        }
    });
};

/** Find the rendered series names for a given chart title. */
const seriesNamesFor = (title: string): string[] =>
    screen.getAllByTestId('chart-series')
        .filter(el => el.getAttribute('data-chart') === title)
        .map(el => el.getAttribute('data-series') ?? '');

/** Find the rendered series values for a chart/series pair. */
const seriesValuesFor = (title: string, name: string): string =>
    screen.getAllByTestId('chart-series')
        .filter(el => el.getAttribute('data-chart') === title
            && el.getAttribute('data-series') === name)
        .map(el => el.getAttribute('data-values') ?? '')[0];

const renderSection = (connectionId = 7) => render(
    <PostgresOverviewSection
        connectionId={connectionId}
        connectionName="Test Server"
    />,
);

/** Deferred settlement handles for each queued apiGet call. */
interface Deferred {
    resolve: (value: unknown) => void;
    reject: (reason: unknown) => void;
}

/**
 * Make apiGet return promises that the test settles by hand, so that
 * every assertion about the reference series follows an observed state
 * transition rather than the initial pre-fetch render.
 */
const deferApiGet = (): Deferred[] => {
    const deferrals: Deferred[] = [];
    mockApiGet.mockImplementation(() => new Promise((resolve, reject) => {
        deferrals.push({ resolve, reject });
    }));
    return deferrals;
};

/**
 * Render, settle the first lookup with a usable limit, and wait for the
 * reference series to appear. Returns the rerender helper and the
 * deferred queue so the caller can drive a connection change.
 */
const renderWithLimit = async (deferrals: Deferred[]) => {
    const view = renderSection(7);
    await waitFor(() => { expect(deferrals).toHaveLength(1); });
    deferrals[0].resolve([{ max_connections: 100 }]);
    await waitFor(() => {
        expect(seriesNamesFor(CONNECTIONS_TITLE))
            .toEqual(['Backends', 'Max Connections']);
    });
    return view;
};

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

describe('PostgresOverviewSection', () => {
    beforeEach(() => {
        vi.clearAllMocks();
        vi.mocked(localStorage.getItem).mockReturnValue(null);
        routeMetrics();
        mockUseServerCacheHit.mockReturnValue(cacheReady([90, 95]));
        mockApiGet.mockResolvedValue([{ max_connections: 100 }]);
    });

    describe('connection charts', () => {
        it('renders backends and sessions as two separate charts', async () => {
            renderSection();

            await waitFor(() => {
                expect(screen.getByText(CONNECTIONS_TITLE)).toBeInTheDocument();
            });
            expect(screen.getByText(SESSIONS_TITLE)).toBeInTheDocument();

            // The gauge and the counter must never share a chart.
            expect(seriesNamesFor(CONNECTIONS_TITLE))
                .not.toContain('Cumulative Sessions');
            expect(seriesNamesFor(SESSIONS_TITLE))
                .toEqual(['Cumulative Sessions']);
        });

        it('plots numbackends with a max_connections reference series', async () => {
            renderSection();

            await waitFor(() => {
                expect(seriesNamesFor(CONNECTIONS_TITLE))
                    .toEqual(['Backends', 'Max Connections']);
            });

            expect(seriesValuesFor(CONNECTIONS_TITLE, 'Backends'))
                .toBe('10,12');
            // One reference point per category, at the configured limit.
            expect(seriesValuesFor(CONNECTIONS_TITLE, 'Max Connections'))
                .toBe('100,100');
        });

        it('queries the latest pg_server_info row for max_connections', async () => {
            renderSection();

            await waitFor(() => {
                expect(mockApiGet).toHaveBeenCalled();
            });
            const url = mockApiGet.mock.calls[0][0] as string;
            expect(url).toContain('probe_name=pg_server_info');
            expect(url).toContain('connection_id=7');
            expect(url).toContain('limit=1');
            expect(url).toContain('order_by=collected_at');
        });

        it('drops the previous limit as soon as the connection changes', async () => {
            const deferrals = deferApiGet();
            const { rerender } = await renderWithLimit(deferrals);

            // Switching connection must not leave the old server's limit
            // drawn over the new server's backend count whilst the
            // second lookup is still in flight.
            rerender(
                <PostgresOverviewSection
                    connectionId={8}
                    connectionName="Other Server"
                />,
            );
            expect(seriesNamesFor(CONNECTIONS_TITLE)).toEqual(['Backends']);

            await waitFor(() => { expect(deferrals).toHaveLength(2); });
            deferrals[1].resolve([{ max_connections: 250 }]);
            await waitFor(() => {
                expect(seriesValuesFor(CONNECTIONS_TITLE, 'Max Connections'))
                    .toBe('250,250');
            });
        });

        /**
         * Drive a connection change whose lookup settles with an
         * unusable response, and assert the reference series is dropped
         * rather than merely absent from the outset.
         */
        const expectOmittedAfter = async (
            settle: (deferred: Deferred) => void,
        ) => {
            const deferrals = deferApiGet();
            const { rerender } = await renderWithLimit(deferrals);

            rerender(
                <PostgresOverviewSection
                    connectionId={8}
                    connectionName="Other Server"
                />,
            );
            await waitFor(() => { expect(deferrals).toHaveLength(2); });
            settle(deferrals[1]);

            await waitFor(() => {
                expect(mockApiGet).toHaveBeenCalledTimes(2);
            });
            expect(seriesNamesFor(CONNECTIONS_TITLE)).toEqual(['Backends']);
        };

        it('omits the reference series when max_connections is unavailable', async () => {
            await expectOmittedAfter(d => { d.resolve([]); });
        });

        it('omits the reference series when max_connections is not positive', async () => {
            await expectOmittedAfter(d => { d.resolve([{ max_connections: 0 }]); });
        });

        it('omits the reference series when the response is not an array', async () => {
            await expectOmittedAfter(d => { d.resolve(null); });
        });

        it('logs and degrades gracefully when the lookup fails', async () => {
            const deferrals = deferApiGet();
            const { rerender } = await renderWithLimit(deferrals);

            rerender(
                <PostgresOverviewSection
                    connectionId={8}
                    connectionName="Other Server"
                />,
            );
            await waitFor(() => { expect(deferrals).toHaveLength(2); });
            deferrals[1].reject(new Error('boom'));

            await waitFor(() => {
                expect(mockLoggerError).toHaveBeenCalledWith(
                    'Error fetching max_connections:',
                    expect.any(Error),
                );
            });
            expect(seriesNamesFor(CONNECTIONS_TITLE)).toEqual(['Backends']);
        });

        it('aborts the in-flight lookup and ignores a late resolution', async () => {
            const deferrals = deferApiGet();
            const { unmount } = renderSection();
            await waitFor(() => { expect(deferrals).toHaveLength(1); });

            const signal = (mockApiGet.mock.calls[0][1] as {
                signal: AbortSignal;
            }).signal;
            expect(signal.aborted).toBe(false);

            unmount();
            expect(signal.aborted).toBe(true);

            // A late success is discarded by the aborted guard, so no
            // state update is attempted after teardown.
            deferrals[0].resolve([{ max_connections: 100 }]);
            await waitFor(() => {
                expect(screen.queryByTestId('chart')).not.toBeInTheDocument();
            });
            expect(mockLoggerError).not.toHaveBeenCalled();
        });

        it('aborts the in-flight lookup and ignores a late rejection', async () => {
            const deferrals = deferApiGet();
            const { unmount } = renderSection();
            await waitFor(() => { expect(deferrals).toHaveLength(1); });

            const signal = (mockApiGet.mock.calls[0][1] as {
                signal: AbortSignal;
            }).signal;

            unmount();
            expect(signal.aborted).toBe(true);

            // A late failure is swallowed rather than logged, because
            // the abort is the cause rather than a real lookup error.
            deferrals[0].reject(new Error('aborted'));
            await waitFor(() => {
                expect(mockLoggerError).not.toHaveBeenCalled();
            });
        });

        it('shows empty messages when no connection data is returned', async () => {
            routeMetrics({ 'numbackends,sessions': ready([]) });
            renderSection();

            await waitFor(() => {
                expect(screen.getByText('No connection data available'))
                    .toBeInTheDocument();
            });
            expect(screen.getByText('No session data available'))
                .toBeInTheDocument();
        });

        it('shows chart loading indicators while the query is in flight', async () => {
            routeMetrics({ 'numbackends,sessions': loading() });
            renderSection();

            await waitFor(() => {
                expect(screen.getAllByLabelText('Loading chart').length)
                    .toBeGreaterThanOrEqual(2);
            });
        });
    });

    describe('other charts', () => {
        it('renders the transaction, block I/O and tuple charts', async () => {
            renderSection();

            await waitFor(() => {
                expect(screen.getByText('Transactions')).toBeInTheDocument();
            });
            expect(seriesNamesFor('Transactions'))
                .toEqual(['Commits/s', 'Rollbacks/s']);
            expect(seriesNamesFor('Block I/O'))
                .toEqual(['Blocks Hit/s', 'Blocks Read/s']);
            expect(seriesNamesFor('Tuple Operations'))
                .toEqual([
                    'Fetched/s', 'Inserted/s', 'Updated/s', 'Deleted/s',
                ]);
        });

        it('requests rate metrics rather than raw counters', async () => {
            renderSection();

            await waitFor(() => {
                expect(screen.getByText('Transactions')).toBeInTheDocument();
            });
            const requested = mockUseMetrics.mock.calls
                .map(([params]) => (params?.metrics ?? []).join(','));
            expect(requested).toContain(
                'xact_commit_per_sec,xact_rollback_per_sec'
            );
            expect(requested).toContain(
                'blks_hit_per_sec,blks_read_per_sec'
            );
            expect(requested).toContain(
                'tup_fetched_per_sec,tup_inserted_per_sec,'
                + 'tup_updated_per_sec,tup_deleted_per_sec'
            );
            expect(requested).toContain('temp_bytes_delta');
        });

        it('reports a query error in place of the empty message', async () => {
            routeMetrics({
                'xact_commit_per_sec,xact_rollback_per_sec':
                    failed('metric not found in probe'),
            });
            renderSection();

            await waitFor(() => {
                expect(screen.getByText('metric not found in probe'))
                    .toBeInTheDocument();
            });
            expect(screen.queryByText('No transaction data available'))
                .not.toBeInTheDocument();
        });
    });

    describe('KPI tiles', () => {
        it('renders the KPI values derived from the metric series', async () => {
            renderSection();

            await waitFor(() => {
                expect(screen.getByText('Cache Hit Ratio')).toBeInTheDocument();
            });
            // 'Backends' and 'Commits' are both KPI labels and chart
            // series names, so each appears more than once.
            expect(screen.getAllByText('Backends').length)
                .toBeGreaterThanOrEqual(2);
            expect(screen.getAllByText('Commits').length)
                .toBeGreaterThanOrEqual(1);
            expect(screen.getByText('12')).toBeInTheDocument();
            // The latest bucket of the performance summary series.
            expect(screen.getByText('95.0')).toBeInTheDocument();
            expect(screen.getByText('Temp Bytes')).toBeInTheDocument();
        });

        it('shows the latest commit rate per second', async () => {
            renderSection();

            await waitFor(() => {
                expect(screen.getAllByText('Commits').length)
                    .toBeGreaterThanOrEqual(1);
            });
            expect(screen.getByText('25.5')).toBeInTheDocument();
            expect(screen.getAllByText('/s').length)
                .toBeGreaterThanOrEqual(1);
        });

        it('shows an idle commit rate as zero', async () => {
            routeMetrics({
                'xact_commit_per_sec': ready([
                    series('xact_commit_per_sec', [12, 0]),
                ]),
            });
            renderSection();

            await waitFor(() => {
                expect(screen.getAllByText('Commits').length)
                    .toBeGreaterThanOrEqual(1);
            });
            // A quiet bucket is a real 0/s, not a stale 12/s.
            expect(screen.getByText('0.0')).toBeInTheDocument();
            expect(screen.queryByText('12.0')).not.toBeInTheDocument();
        });

        it('sums the temp byte deltas across the window', async () => {
            renderSection();

            await waitFor(() => {
                expect(screen.getByText('Temp Bytes')).toBeInTheDocument();
            });
            // 1024 plus 2048 bytes spilled over the two buckets.
            expect(screen.getByText('3.0 KB')).toBeInTheDocument();
        });

        it('measures only the temp bytes sparkline in bytes', async () => {
            renderSection();

            await waitFor(() => {
                expect(screen.getByText('Temp Bytes')).toBeInTheDocument();
            });
            const unitOf = (label: RegExp) => within(
                screen.getByLabelText(label),
            ).getByTestId('chart').getAttribute('data-value-unit');
            expect(unitOf(/^Temp Bytes:/)).toBe('bytes');
            expect(unitOf(/^Backends:/)).toBe('');
            expect(unitOf(/^Commits:/)).toBe('');
            expect(unitOf(/^Cache Hit Ratio:/)).toBe('');
        });

        it('shows a placeholder when no temp byte data is returned', async () => {
            routeMetrics({ 'temp_bytes_delta': ready([]) });
            renderSection();

            await waitFor(() => {
                expect(screen.getByText('Temp Bytes')).toBeInTheDocument();
            });
            expect(screen.getAllByText('--').length)
                .toBeGreaterThanOrEqual(1);
        });

        it('renders placeholders when the KPI queries return nothing', async () => {
            mockUseMetrics.mockImplementation(() => ready([]));
            mockUseServerCacheHit.mockReturnValue(cacheReady([]));
            renderSection();

            await waitFor(() => {
                expect(screen.getByText('Backends')).toBeInTheDocument();
            });
            expect(screen.getByText('Temp Bytes')).toBeInTheDocument();
            expect(screen.getAllByText('--').length).toBeGreaterThanOrEqual(3);
        });

        it('shows the section spinner during the initial KPI load', () => {
            mockUseMetrics.mockImplementation(() => loading());
            renderSection();

            expect(screen.getByLabelText('Loading')).toBeInTheDocument();
        });

        it('shows the section spinner whilst only the cache summary is loading', () => {
            mockUseServerCacheHit.mockReturnValue({
                points: [],
                loading: true,
                error: null,
            });
            // The spinner is gated on the connections KPI having no data
            // yet, so hold that query in flight too.
            routeMetrics({ numbackends: loading() });
            renderSection();

            expect(screen.getByLabelText('Loading')).toBeInTheDocument();
        });

        it('reads the cache hit ratio from the performance summary', async () => {
            renderSection();

            await waitFor(() => {
                expect(screen.getByText('Cache Hit Ratio')).toBeInTheDocument();
            });
            // The hook follows the dashboard range and refresh cycle.
            expect(mockUseServerCacheHit).toHaveBeenCalledWith(
                7, DASHBOARD_TIME_RANGE, DASHBOARD_REFRESH_TRIGGER,
            );
            // The cache KPI no longer queries the metrics endpoint at
            // all; the Block I/O chart still requests the per-second
            // rates at chart resolution (issue #400).
            const cacheCalls = mockUseMetrics.mock.calls
                .map(([p]) => p)
                .filter(p => (p?.metrics ?? []).join(',') === CACHE_KEY);
            expect(cacheCalls.length).toBeGreaterThanOrEqual(1);
            cacheCalls.forEach(p => expect(p?.buckets).toBe(150));
            expect(seriesValuesFor('Block I/O', 'Blocks Hit/s')).toBe('90,95');
        });

        it('shows the placeholder when every cache bucket is idle', async () => {
            mockUseServerCacheHit.mockReturnValue(cacheReady([null, null]));
            renderSection();

            await waitFor(() => {
                expect(screen.getByText('Cache Hit Ratio')).toBeInTheDocument();
            });
            const tile = screen.getByLabelText('Cache Hit Ratio: --');
            // An idle bucket is a gap, not 0% and not 100%, so every
            // sparkline point is null and Sparkline draws nothing at
            // all (a 0% series would have drawn a flat line).
            expect(tile.querySelector('[data-testid="chart-series"]'))
                .toBeNull();
        });

        it('draws an idle bucket as a gap and headlines the latest ratio', async () => {
            mockUseServerCacheHit.mockReturnValue(cacheReady([90, null, 60]));
            renderSection();

            await waitFor(() => {
                expect(screen.getByText('60.0')).toBeInTheDocument();
            });
            const tile = screen.getByLabelText('Cache Hit Ratio: 60.0 %');
            const spark = tile.querySelector('[data-testid="chart-series"]');
            expect(spark?.getAttribute('data-json')).toBe('[90,null,60]');
        });

        it('keeps the previous ratio when the newest bucket is idle', async () => {
            mockUseServerCacheHit.mockReturnValue(cacheReady([80, null]));
            renderSection();

            await waitFor(() => {
                expect(screen.getByText('80.0')).toBeInTheDocument();
            });
        });

        it('reports a genuine 0% rather than skipping it', async () => {
            mockUseServerCacheHit.mockReturnValue(cacheReady([80, 0]));
            renderSection();

            await waitFor(() => {
                expect(screen.getByLabelText('Cache Hit Ratio: 0.0 %'))
                    .toBeInTheDocument();
            });
        });

        it('shows the placeholder when the summary has no series', async () => {
            mockUseServerCacheHit.mockReturnValue(cacheReady([]));
            renderSection();

            await waitFor(() => {
                expect(screen.getByText('Cache Hit Ratio')).toBeInTheDocument();
            });
            expect(screen.getByLabelText('Cache Hit Ratio: --')).toBeInTheDocument();
        });
    });

    describe('null buckets', () => {
        it('sums only the temp byte buckets that carry a reading', async () => {
            routeMetrics({
                'temp_bytes_delta': ready([
                    series('temp_bytes_delta', [1024, null, 2048]),
                ]),
            });
            renderSection();

            await waitFor(() => {
                expect(screen.getByText('Temp Bytes')).toBeInTheDocument();
            });
            expect(screen.getByText('3.0 KB')).toBeInTheDocument();
        });

        it('shows a placeholder when every temp byte bucket is null', async () => {
            routeMetrics({
                'temp_bytes_delta': ready([
                    series('temp_bytes_delta', [null, null]),
                ]),
            });
            renderSection();

            await waitFor(() => {
                expect(screen.getByText('Temp Bytes')).toBeInTheDocument();
            });
            expect(screen.getAllByText('--').length)
                .toBeGreaterThanOrEqual(1);
        });
    });
    describe('window-anchored axis (issue #430)', () => {
        /**
         * The server reports a six-bucket window whilst the probe has
         * only the last two buckets of history, which is the state an
         * instance younger than the selected range is in.
         */
        const WINDOW = {
            start: '2026-09-16T09:00:00.000Z',
            end: '2026-09-16T09:30:00.000Z',
            bucketSeconds: 300,
        };

        const lateSeries = (metric: string): MetricSeries => ({
            name: metric,
            metric,
            data: [
                { time: '2026-09-16T09:20:00.000Z', value: 10 },
                {
                    time: '2026-09-16T09:25:00.000Z',
                    value: 10,
                    filled: true,
                },
            ],
        });

        const readyInWindow = (
            data: MetricSeries[],
        ): UseMetricsReturn => ({
            data,
            window: WINDOW,
            loading: false,
            error: null,
            refetch: vi.fn(),
        });

        const chartFor = (title: string): HTMLElement =>
            screen.getAllByTestId('chart')
                .filter(el => el.getAttribute('data-title') === title)[0];

        const seriesFor = (title: string, name: string): HTMLElement =>
            screen.getAllByTestId('chart-series')
                .filter(el => el.getAttribute('data-chart') === title
                    && el.getAttribute('data-series') === name)[0];

        it('spans the queried window rather than the data', async () => {
            routeMetrics({
                'numbackends,sessions': readyInWindow([
                    lateSeries('numbackends'),
                    lateSeries('sessions'),
                ]),
            });
            renderSection();

            await waitFor(() => {
                expect(chartFor(CONNECTIONS_TITLE)).toBeInTheDocument();
            });

            const categories = chartFor(CONNECTIONS_TITLE)
                .getAttribute('data-categories')?.split(',') ?? [];
            expect(categories).toHaveLength(6);
            expect(categories[0]).toBe('2026-09-16T09:00:00.000Z');
            expect(categories[5]).toBe('2026-09-16T09:25:00.000Z');
        });

        it('draws the missing history as gaps, not as zeroes', async () => {
            routeMetrics({
                'numbackends,sessions': readyInWindow([
                    lateSeries('numbackends'),
                    lateSeries('sessions'),
                ]),
            });
            renderSection();

            await waitFor(() => {
                expect(chartFor(CONNECTIONS_TITLE)).toBeInTheDocument();
            });

            const values = JSON.parse(
                seriesFor(CONNECTIONS_TITLE, 'Backends')
                    .getAttribute('data-json') ?? '[]',
            ) as (number | null)[];
            expect(values).toEqual([null, null, null, null, 10, 10]);
        });

        it('flags the carried-forward bucket for the chart to shade',
            async () => {
                routeMetrics({
                    'numbackends,sessions': readyInWindow([
                        lateSeries('numbackends'),
                        lateSeries('sessions'),
                    ]),
                });
                renderSection();

                await waitFor(() => {
                    expect(chartFor(CONNECTIONS_TITLE)).toBeInTheDocument();
                });

                expect(
                    seriesFor(CONNECTIONS_TITLE, 'Backends')
                        .getAttribute('data-filled'),
                ).toBe('false,false,false,false,false,true');
            });
    });
});
