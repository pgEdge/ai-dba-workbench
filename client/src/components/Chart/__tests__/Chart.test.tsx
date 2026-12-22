/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

import React from 'react';
import { act, render, screen, waitFor, fireEvent } from '@testing-library/react';
import { describe, it, expect, vi, beforeEach } from 'vitest';
import { ThemeProvider, createTheme, type PaletteOptions } from '@mui/material/styles';
import { Chart } from '../Chart';
import type { ChartData } from '../types';

// Chart.tsx imports ReactEChartsCore from `echarts-for-react/lib/core`
// (switched in commit aa28aa8 to align with Vite's ESM resolution).
// The mock must target that exact path so the test environment short
// circuits before the real component reaches `echarts.init()` on the
// mocked `echarts/core` module below.
/*
 * The options the component hands to ECharts, captured so that the
 * tests can assert what was actually rendered rather than only that
 * something was.
 */
// eslint-disable-next-line @typescript-eslint/no-explicit-any
const captured = vi.hoisted(() => ({ option: null as any, events: null as any, replaceMerge: null as any, instance: null as any, mounts: 0 }));

vi.mock('echarts-for-react/lib/core', () => ({
    // eslint-disable-next-line @typescript-eslint/no-explicit-any
    default: vi.fn(({ style, onChartReady, option, onEvents, replaceMerge }: { style: React.CSSProperties; onChartReady?: (instance: any) => void; option?: unknown; onEvents?: unknown; replaceMerge?: unknown }) => {
        captured.option = option;
        captured.events = onEvents;
        captured.replaceMerge = replaceMerge;
        React.useEffect(() => { captured.mounts += 1; }, []);
        if (onChartReady) {
            setTimeout(() => {
                captured.instance = {
                    getDataURL: vi.fn(() => 'data:image/png;base64,test'),
                    dispatchAction: vi.fn(),
                    dispose: vi.fn(),
                    isDisposed: vi.fn(() => false),
                };
                onChartReady(captured.instance);
            }, 0);
        }
        return React.createElement('div', {
            'data-testid': 'echarts-mock',
            style,
        });
    }),
}));

const mockLoggerError = vi.fn();
vi.mock('../../../utils/logger', () => ({
    logger: {
        error: (...args: unknown[]) => mockLoggerError(...args),
        warn: vi.fn(),
        info: vi.fn(),
        debug: vi.fn(),
    },
}));

vi.mock('../../ChartAnalysisDialog', () => ({
    ChartAnalysisDialog: ({ open, onClose }: {
        open: boolean;
        onClose: () => void;
    }) => (
        open
            ? React.createElement(
                'button',
                { 'data-testid': 'analysis-dialog', onClick: onClose },
                'close analysis',
            )
            : null
    ),
}));

vi.mock('echarts/core', () => ({
    use: vi.fn(),
    registerTheme: vi.fn(),
}));
vi.mock('echarts/charts', () => ({
    LineChart: {},
    BarChart: {},
    PieChart: {},
}));
vi.mock('echarts/components', () => ({
    TitleComponent: {},
    TooltipComponent: {},
    LegendComponent: {},
    GridComponent: {},
    DataZoomComponent: {},
}));
vi.mock('echarts/renderers', () => ({
    CanvasRenderer: {},
}));

// Mock AICapabilitiesContext so ChartToolbar can render without the provider
vi.mock('../../../contexts/useAICapabilities', () => ({
    useAICapabilities: () => ({ aiEnabled: true, loading: false }),
}));

const theme = createTheme({
    palette: {
        mode: 'light',
        custom: {
            status: {
                purple: '#8B5CF6',
                cyan: '#06B6D4',
                sky: '#0EA5E9',
            },
        },
    } as PaletteOptions,
});

const sampleData: ChartData = {
    categories: ['Jan', 'Feb', 'Mar'],
    series: [
        { name: 'Sales', data: [100, 200, 300] },
    ],
};

function renderChart(props: Partial<React.ComponentProps<typeof Chart>> = {}) {
    const defaultProps = {
        type: 'line',
        data: sampleData,
        ...props,
        // eslint-disable-next-line @typescript-eslint/no-explicit-any
    } as any;

    return render(
        React.createElement(
            ThemeProvider,
            { theme },
            React.createElement(Chart, defaultProps)
        )
    );
}

describe('Chart component', () => {
    beforeEach(() => {
        vi.clearAllMocks();
        captured.instance = null;
    });

    it('renders without crashing for type line', () => {
        renderChart({ type: 'line' });
        expect(screen.getByTestId('echarts-mock')).toBeDefined();
    });

    it('renders without crashing for type bar', () => {
        // eslint-disable-next-line @typescript-eslint/no-explicit-any
        renderChart({ type: 'bar' } as any);
        expect(screen.getByTestId('echarts-mock')).toBeDefined();
    });

    it('renders without crashing for type pie', () => {
        // eslint-disable-next-line @typescript-eslint/no-explicit-any
        renderChart({ type: 'pie' } as any);
        expect(screen.getByTestId('echarts-mock')).toBeDefined();
    });

    it('renders title when title prop is provided', () => {
        renderChart({ title: 'Monthly Sales' });
        expect(screen.getByText('Monthly Sales')).toBeDefined();
    });

    it('does not render title when title prop is omitted', () => {
        renderChart();
        expect(screen.queryByText('Monthly Sales')).toBeNull();
    });

    it('hides the tooltip when any container scrolls, until unmount', async () => {
        const { unmount } = renderChart();

        await waitFor(() => {
            expect(captured.instance).not.toBeNull();
        });
        const instance = captured.instance;

        // An inner scroll container's scroll event does not bubble, so
        // this only reaches the chart through the capturing listener.
        const scroller = document.createElement('div');
        document.body.appendChild(scroller);
        fireEvent.scroll(scroller);

        expect(instance.dispatchAction).toHaveBeenCalledWith({ type: 'hideTip' });

        unmount();
        instance.dispatchAction.mockClear();
        fireEvent.scroll(scroller);
        scroller.remove();

        expect(instance.dispatchAction).not.toHaveBeenCalled();
    });

    it('renders toolbar with export button when showToolbar and enableExport are true', () => {
        renderChart({ showToolbar: true, enableExport: true });
        expect(screen.getByLabelText('Export as PNG')).toBeDefined();
    });

    it('does not render toolbar when showToolbar is false', () => {
        renderChart({ showToolbar: false });
        expect(screen.queryByLabelText('Export as PNG')).toBeNull();
    });

    it('applies custom width and height to the chart style', () => {
        renderChart({ width: '800px', height: 600 });
        const chartEl = screen.getByTestId('echarts-mock');
        expect(chartEl.style.width).toBe('800px');
        expect(chartEl.style.height).toBe('600px');
    });

    it('renders with default dimensions when width and height are not specified', () => {
        renderChart();
        const chartEl = screen.getByTestId('echarts-mock');
        expect(chartEl.style.width).toBe('100%');
        expect(chartEl.style.height).toBe('400px');
    });
});

describe('Chart option plumbing', () => {
    beforeEach(() => {
        vi.clearAllMocks();
        captured.option = null;
        captured.events = null;
    });

    it('passes the value unit to line and bar charts', () => {
        const scaled = (scale: number): ChartData => ({
            categories: ['a', 'b'],
            series: [{ name: 'S', data: [0, 2 * scale] }],
        });
        renderChart({ type: 'line', valueUnit: 'bytes', data: scaled(1024 ** 3) });
        expect(captured.option.yAxis.axisLabel.formatter(1024 ** 3))
            .toBe('1 GB');

        renderChart({
            type: 'bar',
            valueUnit: 'bytesPerSecond',
            data: scaled(1024 ** 2),
            // eslint-disable-next-line @typescript-eslint/no-explicit-any
        } as any);
        expect(captured.option.yAxis.axisLabel.formatter(1024 ** 2))
            .toBe('1 MB/s');
    });

    it('rescales a byte axis to the series left shown in the legend', () => {
        const GB = 1024 ** 3;
        renderChart({
            valueUnit: 'bytes',
            data: {
                categories: ['a', 'b'],
                series: [
                    { name: 'Total', data: [80 * GB, 80 * GB] },
                    { name: 'Used', data: [8 * GB, 10 * GB] },
                ],
            },
        });
        const mounted = captured.mounts;
        expect(captured.option.yAxis.max).toBe(80 * GB);

        act(() => {
            captured.events.legendselectchanged({
                selected: { Total: false, Used: true },
            });
        });
        expect(captured.option.yAxis.max).toBe(10 * GB);
        expect(captured.option.yAxis.axisLabel.formatter(2 * GB))
            .toBe('2 GB');

        // Repeating the selection changes nothing.
        const option = captured.option;
        act(() => {
            captured.events.legendselectall({
                selected: { Total: false, Used: true },
            });
        });
        expect(captured.option).toBe(option);

        // An event without a selection shows every series again.
        act(() => { captured.events.legendinverseselect({}); });
        expect(captured.option.yAxis.max).toBe(80 * GB);
        expect(captured.mounts).toBe(mounted);
    });

    it('forgets the legend selection when the chart remounts', () => {
        const GB = 1024 ** 3;
        const wrap = (valueUnit: 'bytes' | 'bytesPerSecond') =>
            React.createElement(
                ThemeProvider,
                { theme },
                React.createElement(Chart, {
                    type: 'line',
                    valueUnit,
                    data: {
                        categories: ['a', 'b'],
                        series: [
                            { name: 'Total', data: [80 * GB, 80 * GB] },
                            { name: 'Used', data: [8 * GB, 10 * GB] },
                        ],
                    },
                }),
            );
        const { rerender } = render(wrap('bytes'));
        act(() => {
            captured.events.legendselectchanged({
                selected: { Total: false },
            });
        });
        expect(captured.option.yAxis.max).toBe(10 * GB);

        // The remounted chart shows every series, so its axis must too.
        rerender(wrap('bytesPerSecond'));
        expect(captured.option.yAxis.max).toBe(80 * GB);
    });

    it('updates series in place by id, dropping any that leave', () => {
        const wrap = (names: string[]) => React.createElement(
            ThemeProvider,
            { theme },
            React.createElement(Chart, {
                type: 'line',
                data: {
                    categories: ['a'],
                    series: names.map((name) => ({ name, data: [1] })),
                },
            }),
        );
        const { rerender } = render(wrap(['Primary', 'Standby', 'Standby']));
        const mounted = captured.mounts;
        expect(captured.replaceMerge).toEqual(['series']);
        expect(captured.option.series.map((s: { id: string }) => s.id))
            .toEqual(['Primary', 'Standby', 'Standby\u00001']);

        // A standby leaving neither remounts the chart (which would
        // reset the legend) nor leaves its series behind.
        rerender(wrap(['Primary']));
        expect(captured.mounts).toBe(mounted);
        expect(captured.option.series.map((s: { id: string }) => s.id))
            .toEqual(['Primary']);
    });

    it('keeps caller series ids and names unnamed series by position', () => {
        renderChart({
            echartsOptions: {
                series: [
                    { type: 'line', data: [1] },
                    { type: 'line', id: 'mine', name: 'Other', data: [2] },
                ],
            },
        });
        expect(captured.option.series.map((s: { id: string }) => s.id))
            .toEqual(['series-0', 'mine']);

        renderChart({
            echartsOptions: { series: { type: 'line', data: [1] } },
        });
        // A series option that is not a list is left as the caller set it.
        expect(Array.isArray(captured.option.series)).toBe(false);
        expect(captured.option.series).not.toHaveProperty('id');
    });

    it('remounts the chart only when its value-axis units change', () => {
        const mixed = (bytes: number): ChartData => ({
            categories: ['a'],
            series: [
                { name: 'Bytes', data: [bytes], valueUnit: 'bytesPerSecond' },
                { name: 'Records', data: [10], valueUnit: 'count' },
            ],
        });
        const wrap = (data: ChartData) => React.createElement(
            ThemeProvider,
            { theme },
            React.createElement(Chart, { type: 'line', data }),
        );
        const { rerender } = render(wrap(mixed(1024)));
        const mounted = captured.mounts;
        expect(captured.option.yAxis).toHaveLength(2);

        // New values on the same axes merge into the mounted chart.
        rerender(wrap(mixed(2048)));
        expect(captured.mounts).toBe(mounted);

        // Dropping to one unit starts afresh, so no second axis lingers.
        rerender(wrap({
            categories: ['a'],
            series: [{ name: 'Records', data: [10], valueUnit: 'count' }],
        }));
        expect(captured.mounts).toBe(mounted + 1);
        expect(Array.isArray(captured.option.yAxis)).toBe(false);
    });

    it('remounts a line chart whose series swap units', () => {
        const wrap = (units: ['bytes' | 'count', 'bytes' | 'count']) =>
            React.createElement(
                ThemeProvider,
                { theme },
                React.createElement(Chart, {
                    type: 'line',
                    data: {
                        categories: ['a'],
                        series: [
                            { name: 'A', data: [1], valueUnit: units[0] },
                            { name: 'B', data: [2], valueUnit: units[1] },
                        ],
                    },
                }),
            );
        const { rerender } = render(wrap(['bytes', 'count']));
        const mounted = captured.mounts;
        rerender(wrap(['count', 'bytes']));
        expect(captured.mounts).toBe(mounted + 1);
    });

    it.each(['vertical', 'horizontal'] as const)(
        'remounts a %s bar chart only when its value unit changes',
        (orientation) => {
            const wrap = (valueUnit: 'bytes' | 'count', scale: number) =>
                React.createElement(
                    ThemeProvider,
                    { theme },
                    React.createElement(Chart, {
                        type: 'bar',
                        horizontal: orientation === 'horizontal',
                        valueUnit,
                        data: {
                            categories: ['a', 'b'],
                            series: [{ name: 'S', data: [scale, 2 * scale] }],
                        },
                    }),
                );
            const { rerender } = render(wrap('bytes', 1024 ** 2));
            const mounted = captured.mounts;
            rerender(wrap('bytes', 2 * 1024 ** 2));
            expect(captured.mounts).toBe(mounted);
            rerender(wrap('count', 10));
            expect(captured.mounts).toBe(mounted + 1);
            const valueAxis = orientation === 'horizontal'
                ? captured.option.xAxis
                : captured.option.yAxis;
            expect(valueAxis.interval).toBeUndefined();
        },
    );

    it('merges caller-supplied options over the built ones', () => {
        const formatter = (v: number) => `${v} s`;
        renderChart({
            echartsOptions: {
                yAxis: { axisLabel: { formatter } },
                animation: false,
            },
        });

        expect(captured.option.yAxis.type).toBe('value');
        expect(captured.option.yAxis.axisLabel.formatter).toBe(formatter);
        expect(captured.option.animation).toBe(false);
        expect(captured.option.grid).toBeDefined();
    });

    it('applies a caller-supplied colour palette', () => {
        renderChart({ colorPalette: ['#123456'] });
        expect(captured.option.color).toEqual(['#123456']);
    });

    it('passes carried-forward markers and bands through to ECharts', () => {
        renderChart({
            data: {
                categories: ['Jan', 'Feb', 'Mar'],
                series: [{
                    name: 'Sales',
                    data: [1, 1, 3],
                    filled: [false, true, false],
                }],
            },
        });

        expect(captured.option.series[0].data[1]).toMatchObject({
            value: 1,
            filled: true,
            symbol: 'emptyCircle',
        });
        expect(captured.option.series[0].markArea.data).toEqual([
            [{ xAxis: 'Feb' }, { xAxis: 'Feb' }],
        ]);
    });

    it('wires a click handler into the chart events', () => {
        const onChartClick = vi.fn();
        renderChart({ onChartClick });
        expect(captured.events.click).toBe(onChartClick);
    });

    it('binds only the legend events when no click handler is given', () => {
        renderChart();
        expect(Object.keys(captured.events).sort()).toEqual([
            'legendinverseselect',
            'legendselectall',
            'legendselectchanged',
        ]);
    });
});

describe('Chart toolbar actions', () => {
    const freshData: ChartData = {
        categories: ['Apr'],
        series: [{ name: 'Sales', data: [999] }],
    };

    beforeEach(() => {
        vi.clearAllMocks();
        captured.option = null;
    });

    it('exports the chart as a PNG when asked', async () => {
        const click = vi.spyOn(HTMLAnchorElement.prototype, 'click')
            .mockImplementation(() => {});
        renderChart({
            showToolbar: true,
            enableExport: true,
            exportFilename: 'sales',
        });

        // The export needs the chart instance, which the mocked
        // ECharts component hands back asynchronously.
        await waitFor(() => {
            expect(screen.getByLabelText('Export as PNG')).toBeDefined();
        });
        await new Promise((resolve) => setTimeout(resolve, 0));
        fireEvent.click(screen.getByLabelText('Export as PNG'));

        expect(click).toHaveBeenCalled();
        click.mockRestore();
    });

    it('does nothing on export before the chart is ready', () => {
        const click = vi.spyOn(HTMLAnchorElement.prototype, 'click')
            .mockImplementation(() => {});
        renderChart({ showToolbar: true, enableExport: true });
        fireEvent.click(screen.getByLabelText('Export as PNG'));
        expect(click).not.toHaveBeenCalled();
        click.mockRestore();
    });

    it('ignores a disposed instance on export and scroll', async () => {
        const click = vi.spyOn(HTMLAnchorElement.prototype, 'click')
            .mockImplementation(() => {});
        renderChart({ showToolbar: true, enableExport: true });
        await waitFor(() => {
            expect(captured.instance).not.toBeNull();
        });
        await new Promise((resolve) => setTimeout(resolve, 0));
        const instance = captured.instance;
        // A remount disposes the old instance before the new one is
        // ready, leaving the ref briefly pointing at it.
        instance.isDisposed.mockReturnValue(true);

        fireEvent.click(screen.getByLabelText('Export as PNG'));
        fireEvent.scroll(document);

        expect(instance.getDataURL).not.toHaveBeenCalled();
        expect(instance.dispatchAction).not.toHaveBeenCalled();
        expect(click).not.toHaveBeenCalled();
        click.mockRestore();
    });

    it('redraws with the data a refresh returns', async () => {
        const onDataRefresh = vi.fn().mockResolvedValue(freshData);
        renderChart({ showToolbar: true, liveUpdate: true, onDataRefresh });

        fireEvent.click(screen.getByLabelText('Refresh data'));

        await waitFor(() => {
            expect(captured.option.series[0].data).toEqual([999]);
        });
    });

    it('logs a failed refresh and keeps the previous data', async () => {
        const onDataRefresh = vi.fn().mockRejectedValue(new Error('boom'));
        renderChart({ showToolbar: true, liveUpdate: true, onDataRefresh });

        fireEvent.click(screen.getByLabelText('Refresh data'));

        await waitFor(() => {
            expect(mockLoggerError).toHaveBeenCalledWith(
                'Chart refresh failed:', expect.any(Error),
            );
        });
        expect(captured.option.series[0].data).toEqual([100, 200, 300]);
    });

    it('ignores a refresh when no refresh callback is given', () => {
        renderChart({ showToolbar: true, liveUpdate: true });
        // The button is rendered, but pressing it must not throw.
        fireEvent.click(screen.getByLabelText('Refresh data'));
        expect(captured.option.series[0].data).toEqual([100, 200, 300]);
    });

    it('refreshes on the live-update interval and stops on unmount',
        async () => {
            vi.useFakeTimers();
            const onDataRefresh = vi.fn().mockResolvedValue(freshData);
            const { unmount } = renderChart({
                liveUpdate: true,
                updateInterval: 1000,
                onDataRefresh,
            });

            await vi.advanceTimersByTimeAsync(2000);
            expect(onDataRefresh).toHaveBeenCalledTimes(2);

            unmount();
            await vi.advanceTimersByTimeAsync(2000);
            expect(onDataRefresh).toHaveBeenCalledTimes(2);
            vi.useRealTimers();
        });

    it('opens and closes the analysis dialog', () => {
        renderChart({
            showToolbar: true,
            analysisContext: { metricDescription: 'Sales over time' },
        });

        expect(screen.queryByTestId('analysis-dialog')).toBeNull();
        fireEvent.click(screen.getByLabelText('AI Analysis'));
        fireEvent.click(screen.getByTestId('analysis-dialog'));
        expect(screen.queryByTestId('analysis-dialog')).toBeNull();
    });
});
