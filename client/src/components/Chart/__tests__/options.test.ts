/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

/* eslint-disable @typescript-eslint/no-explicit-any */

import { describe, it, expect } from 'vitest';
import { buildLineOptions } from '../options/line';
import { buildBarOptions } from '../options/bar';
import { buildPieOptions } from '../options/pie';
import type { ChartData } from '../types';

const sampleData: ChartData = {
    categories: ['Jan', 'Feb', 'Mar'],
    series: [
        { name: 'Sales', data: [100, 200, 300] },
        { name: 'Profit', data: [50, 80, 120] },
    ],
};

describe('buildLineOptions', () => {
    it('returns object with tooltip, legend, grid, xAxis, yAxis, dataZoom, and series', () => {
        const result = buildLineOptions(sampleData, {}) as any;
        expect(result).toHaveProperty('tooltip');
        expect(result).toHaveProperty('legend');
        expect(result).toHaveProperty('grid');
        expect(result).toHaveProperty('xAxis');
        expect(result).toHaveProperty('yAxis');
        expect(result).toHaveProperty('dataZoom');
        expect(result).toHaveProperty('series');
    });

    it('produces the correct number of series', () => {
        const result = buildLineOptions(sampleData, {}) as any;
        expect(result.series).toHaveLength(2);
    });

    it('sets each series type to line', () => {
        const result = buildLineOptions(sampleData, {}) as any;
        result.series.forEach((s: any) => {
            expect(s.type).toBe('line');
        });
    });

    it('applies smooth when smooth option is true', () => {
        const result = buildLineOptions(sampleData, { smooth: true }) as any;
        result.series.forEach((s: any) => {
            expect(s.smooth).toBe(true);
        });
    });

    it('does not apply smooth by default', () => {
        const result = buildLineOptions(sampleData, {}) as any;
        result.series.forEach((s: any) => {
            expect(s.smooth).toBe(false);
        });
    });

    it('sets stack to total when stacked is true', () => {
        const result = buildLineOptions(sampleData, { stacked: true }) as any;
        result.series.forEach((s: any) => {
            expect(s.stack).toBe('total');
        });
    });

    it('does not set stack when stacked is not provided', () => {
        const result = buildLineOptions(sampleData, {}) as any;
        result.series.forEach((s: any) => {
            expect(s.stack).toBeUndefined();
        });
    });

    it('sets areaStyle when areaFill is true', () => {
        const result = buildLineOptions(sampleData, { areaFill: true }) as any;
        result.series.forEach((s: any) => {
            expect(s.areaStyle).toBeDefined();
        });
    });

    it('does not set areaStyle when areaFill is not provided', () => {
        const result = buildLineOptions(sampleData, {}) as any;
        result.series.forEach((s: any) => {
            expect(s.areaStyle).toBeUndefined();
        });
    });

    it('sets symbol to a visible marker when showMarkers is true', () => {
        const result = buildLineOptions(sampleData, {
            showMarkers: true,
        }) as any;
        result.series.forEach((s: any) => {
            expect(s.symbol).not.toBe('none');
        });
    });

    it('sets symbol to none when showMarkers is not provided', () => {
        const result = buildLineOptions(sampleData, {}) as any;
        result.series.forEach((s: any) => {
            expect(s.symbol).toBe('none');
        });
    });

    it('uses custom markerSymbol when provided with showMarkers', () => {
        const result = buildLineOptions(sampleData, {
            showMarkers: true,
            markerSymbol: 'diamond',
        }) as any;
        result.series.forEach((s: any) => {
            expect(s.symbol).toBe('diamond');
        });
    });

    it('passes category data to xAxis', () => {
        const result = buildLineOptions(sampleData, {}) as any;
        expect(result.xAxis.data).toEqual(['Jan', 'Feb', 'Mar']);
    });

    it('keeps a flat plain line in a tight degenerate window', () => {
        // A plain line (no stack, no area fill) is not zero-anchored,
        // so a flat 100 keeps the tight [90, 110] window. This mirrors
        // the CacheHitTile use case from issue #336.
        const flat: ChartData = {
            categories: ['a', 'b', 'c'],
            series: [{ name: 'Cache Hit %', data: [100, 100, 100] }],
        };
        const result = buildLineOptions(flat, {}) as any;
        expect(result.yAxis.min).toBeCloseTo(90);
        expect(result.yAxis.max).toBeCloseTo(110);
    });

    it('anchors a flat area-fill line to the zero baseline', () => {
        // An area fill makes the line zero-anchored even when it is not
        // stacked, so a flat 100 pads to a baseline-inclusive [0, 110].
        const flat: ChartData = {
            categories: ['a', 'b', 'c'],
            series: [{ name: 'v', data: [100, 100, 100] }],
        };
        const result = buildLineOptions(flat, { areaFill: true }) as any;
        expect(result.yAxis.min).toBe(0);
        expect(result.yAxis.max).toBeCloseTo(110);
    });

    it('anchors a flat stacked line to the zero baseline', () => {
        // A stacked line fills from the baseline, so its flat total is
        // padded to include zero.
        const flat: ChartData = {
            categories: ['a', 'b', 'c'],
            series: [{ name: 'v', data: [100, 100, 100] }],
        };
        const result = buildLineOptions(flat, { stacked: true }) as any;
        expect(result.yAxis.min).toBe(0);
        expect(result.yAxis.max).toBeCloseTo(110);
    });
});

describe('null gaps', () => {
    it('passes null entries through to the line series untouched', () => {
        const gapped: ChartData = {
            categories: ['a', 'b', 'c'],
            series: [{ name: 'v', data: [95, null, 97] }],
        };
        const result = buildLineOptions(gapped, {}) as any;
        expect(result.series[0].data).toEqual([95, null, 97]);
    });

    it('ignores null entries when sizing a flat plain line', () => {
        const gapped: ChartData = {
            categories: ['a', 'b', 'c'],
            series: [{ name: 'v', data: [100, null, 100] }],
        };
        const result = buildLineOptions(gapped, {}) as any;
        expect(result.yAxis.min).toBeCloseTo(90);
        expect(result.yAxis.max).toBeCloseTo(110);
    });

    it('ignores null entries when sizing a flat stacked line', () => {
        const gapped: ChartData = {
            categories: ['a', 'b', 'c'],
            series: [
                { name: 'v', data: [100, null, 100] },
                { name: 'w', data: [null, null, null] },
            ],
        };
        const result = buildLineOptions(gapped, { stacked: true }) as any;
        expect(result.yAxis.min).toBe(0);
        expect(result.yAxis.max).toBeCloseTo(110);
    });

    it('leaves auto-scaling alone for an all-null series', () => {
        const empty: ChartData = {
            categories: ['a', 'b'],
            series: [{ name: 'v', data: [null, null] }],
        };
        const result = buildLineOptions(empty, {}) as any;
        expect(result.yAxis.min).toBeUndefined();
        expect(result.yAxis.max).toBeUndefined();
    });

    it('treats a null pie slice as zero', () => {
        const gapped: ChartData = {
            categories: ['a', 'b'],
            series: [{ name: 'v', data: [null, 5] }],
        };
        const result = buildPieOptions(gapped, {}) as any;
        expect(result.series[0].data).toEqual([
            { name: 'a', value: 0 },
            { name: 'b', value: 5 },
        ]);
    });
});

describe('buildBarOptions', () => {
    it('returns object with the expected structure', () => {
        const result = buildBarOptions(sampleData, {}) as any;
        expect(result).toHaveProperty('tooltip');
        expect(result).toHaveProperty('legend');
        expect(result).toHaveProperty('grid');
        expect(result).toHaveProperty('xAxis');
        expect(result).toHaveProperty('yAxis');
        expect(result).toHaveProperty('dataZoom');
        expect(result).toHaveProperty('series');
    });

    it('sets each series type to bar', () => {
        const result = buildBarOptions(sampleData, {}) as any;
        result.series.forEach((s: any) => {
            expect(s.type).toBe('bar');
        });
    });

    it('swaps axes when horizontal is true', () => {
        const result = buildBarOptions(sampleData, {
            horizontal: true,
        }) as any;
        expect(result.xAxis.type).toBe('value');
        expect(result.yAxis.type).toBe('category');
    });

    it('uses category xAxis and value yAxis by default', () => {
        const result = buildBarOptions(sampleData, {}) as any;
        expect(result.xAxis.type).toBe('category');
        expect(result.yAxis.type).toBe('value');
    });

    it('labels every named category without a time formatter', () => {
        const servers: ChartData = {
            categories: ['pg-1', 'pg-2', 'pg-3', 'pg-4'],
            series: [{ name: 'Commits/sec', data: [1, 2, 3, 4] }],
        };
        const result = buildBarOptions(servers, {}) as any;
        expect(result.xAxis.data).toEqual(servers.categories);
        expect(result.xAxis.axisLabel.interval).toBe(0);
        expect(result.xAxis.axisLabel.rotate).toBe(30);
        // Names pass through unchanged rather than being read as times.
        expect(result.xAxis.axisLabel.formatter('pg-1')).toBe('pg-1');
    });

    it('labels every named category on a horizontal bar chart', () => {
        const servers: ChartData = {
            categories: ['pg-1', 'pg-2', 'pg-3', 'pg-4'],
            series: [{ name: 'Commits/sec', data: [1, 2, 3, 4] }],
        };
        const result = buildBarOptions(servers, { horizontal: true }) as any;
        expect(result.yAxis.axisLabel.interval).toBe(0);
        expect(result.yAxis.axisLabel.rotate).toBe(0);
        expect(result.grid.outerBoundsContain).toBe('axisLabel');
        expect(result.grid.containLabel).toBeUndefined();
    });

    it('keeps the time-series axis for timestamp categories', () => {
        const buckets: ChartData = {
            categories: ['2026-04-20T14:00:00Z', '2026-04-20T14:05:00Z'],
            series: [{ name: 'Checkpoints', data: [1, 2] }],
        };
        const result = buildBarOptions(buckets, {}) as any;
        expect(result.xAxis.axisLabel.hideOverlap).toBe(true);
        expect(result.xAxis.axisLabel.interval).toBeUndefined();
        expect(typeof result.xAxis.axisLabel.formatter).toBe('function');
        expect(result.grid.containLabel).toBe(true);
    });

    it('sets stack to total when stacked is true', () => {
        const result = buildBarOptions(sampleData, { stacked: true }) as any;
        result.series.forEach((s: any) => {
            expect(s.stack).toBe('total');
        });
    });

    it('does not set stack when stacked is not provided', () => {
        const result = buildBarOptions(sampleData, {}) as any;
        result.series.forEach((s: any) => {
            expect(s.stack).toBeUndefined();
        });
    });

    it('sets barMaxWidth to 50 on each series', () => {
        const result = buildBarOptions(sampleData, {}) as any;
        result.series.forEach((s: any) => {
            expect(s.barMaxWidth).toBe(50);
        });
    });

    it('keeps an all-zero stacked bar chart on or above the baseline', () => {
        // Regression: the Checkpoints Over Time chart over a window with
        // no checkpoints holds two all-zero series, and the y-axis ran
        // to -1 for a count that cannot be negative.
        const zeros: ChartData = {
            categories: ['a', 'b', 'c'],
            series: [
                { name: 'timed', data: [0, 0, 0] },
                { name: 'requested', data: [0, 0, 0] },
            ],
        };
        const result = buildBarOptions(zeros, { stacked: true }) as any;
        expect(result.yAxis.min).toBe(0);
        expect(result.yAxis.max).toBe(1);
    });

    it('anchors a flat unstacked bar chart to the zero baseline', () => {
        // Bars always grow from zero, so a flat 100 pads to a
        // baseline-inclusive [0, 110] even when the bars are not
        // stacked.
        const flat: ChartData = {
            categories: ['a', 'b', 'c'],
            series: [{ name: 'v', data: [100, 100, 100] }],
        };
        const result = buildBarOptions(flat, {}) as any;
        expect(result.yAxis.min).toBe(0);
        expect(result.yAxis.max).toBeCloseTo(110);
    });
});

describe('buildPieOptions', () => {
    it('returns object with tooltip, legend, and series', () => {
        const result = buildPieOptions(sampleData, {}) as any;
        expect(result).toHaveProperty('tooltip');
        expect(result).toHaveProperty('legend');
        expect(result).toHaveProperty('series');
    });

    it('does not include xAxis or yAxis', () => {
        const result = buildPieOptions(sampleData, {}) as any;
        expect(result).not.toHaveProperty('xAxis');
        expect(result).not.toHaveProperty('yAxis');
    });

    it('sets tooltip trigger to item', () => {
        const result = buildPieOptions(sampleData, {}) as any;
        expect(result.tooltip.trigger).toBe('item');
    });

    it('sets series[0] type to pie', () => {
        const result = buildPieOptions(sampleData, {}) as any;
        expect(result.series[0].type).toBe('pie');
    });

    it('transforms categories and first series data into pie data', () => {
        const result = buildPieOptions(sampleData, {}) as any;
        const pieData = result.series[0].data;
        expect(pieData).toEqual([
            { name: 'Jan', value: 100 },
            { name: 'Feb', value: 200 },
            { name: 'Mar', value: 300 },
        ]);
    });

    it('uses donut radius when isDonut is true', () => {
        const result = buildPieOptions(sampleData, {
            isDonut: true,
        }) as any;
        expect(result.series[0].radius).toEqual(['40%', '70%']);
    });

    it('uses full pie radius when isDonut is not set', () => {
        const result = buildPieOptions(sampleData, {}) as any;
        expect(result.series[0].radius).toBe('70%');
    });

    it('includes percentage in label formatter when showPercentage is true', () => {
        const result = buildPieOptions(sampleData, {
            showPercentage: true,
        }) as any;
        expect(result.series[0].label.formatter).toContain('{d}%');
    });

    it('does not include percentage in label formatter by default', () => {
        const result = buildPieOptions(sampleData, {}) as any;
        expect(result.series[0].label.formatter).not.toContain('{d}%');
    });
});

describe('carried-forward stretches', () => {
    const filledData: ChartData = {
        categories: ['Jan', 'Feb', 'Mar'],
        series: [
            { name: 'Sales', data: [1, 1, 3], filled: [false, true, false] },
            { name: 'Profit', data: [4, 5, 6], filled: [false, false, false] },
        ],
    };

    it('marks the carried-forward point of a line series', () => {
        const result = buildLineOptions(filledData, {}) as any;
        expect(result.series[0].data[0]).toBe(1);
        expect(result.series[0].data[1]).toMatchObject({
            value: 1,
            filled: true,
            symbol: 'emptyCircle',
        });
    });

    it('shades the stretch once, from the first series only', () => {
        const result = buildLineOptions(filledData, {}) as any;
        expect(result.series[0].markArea.data).toEqual([
            [{ xAxis: 'Feb' }, { xAxis: 'Feb' }],
        ]);
        expect(result.series[1].markArea).toBeUndefined();
    });

    it('leaves a chart with no carried-forward data unshaded', () => {
        const result = buildLineOptions(sampleData, {}) as any;
        expect(result.series[0].markArea).toBeUndefined();
        expect(result.series[0].data).toEqual([100, 200, 300]);
    });

    it('marks carried-forward bars the same way', () => {
        const result = buildBarOptions(filledData, {}) as any;
        expect(result.series[0].data[1]).toMatchObject({ filled: true });
        expect(result.series[1].data).toEqual([4, 5, 6]);
    });

    it('still sizes the y-axis from the raw values', () => {
        const result = buildLineOptions({
            categories: ['Jan', 'Feb'],
            series: [{ name: 'Flat', data: [5, 5], filled: [false, true] }],
        }, {}) as any;
        expect(result.yAxis.min).toBeCloseTo(4.5);
        expect(result.yAxis.max).toBeCloseTo(5.5);
    });
});

describe('value units', () => {
    const GB = 1024 ** 3;
    const bytesData: ChartData = {
        categories: ['a', 'b'],
        series: [{ name: 'Used', data: [GB, 2 * GB] }],
    };
    const tooltipText = (result: any): string => result.tooltip.formatter([{
        axisValue: 'a', marker: '', seriesName: 'Used', value: GB,
    }]);

    it('formats a byte line chart axis and tooltip in byte units', () => {
        const result = buildLineOptions(bytesData, { valueUnit: 'bytes' }) as any;
        expect(result.yAxis.axisLabel.formatter(GB)).toBe('1 GB');
        expect(result.yAxis.interval).toBeDefined();
        expect(tooltipText(result)).toContain('Used: 1.0 GB');
    });

    it('formats a byte bar chart value axis and tooltip in byte units', () => {
        const result = buildBarOptions(bytesData, {
            valueUnit: 'bytesPerSecond',
            horizontal: true,
        }) as any;
        expect(result.xAxis.axisLabel.formatter(GB)).toBe('1 GB/s');
        expect(tooltipText(result)).toContain('Used: 1.0 GB/s');
    });

    it('keeps count abbreviations when no unit is given', () => {
        const result = buildLineOptions(bytesData, {}) as any;
        expect(result.yAxis.axisLabel.formatter(2e9)).toBe('2B');
    });
});

describe('per-series value units', () => {
    const MB = 1024 ** 2;
    const walData: ChartData = {
        categories: ['a', 'b'],
        series: [
            { name: 'WAL Bytes/s', data: [MB, 2 * MB], valueUnit: 'bytesPerSecond' },
            { name: 'WAL Records/s', data: [1500, 3000], valueUnit: 'count' },
        ],
    };
    const tooltipFor = (result: any, seriesIndex: number, value: number) =>
        result.tooltip.formatter([{
            axisValue: 'a', marker: '', seriesName: 'S', value, seriesIndex,
        }]);

    it('draws one value axis per unit, each formatted in its own unit', () => {
        const result = buildLineOptions(walData, { areaFill: true }) as any;
        expect(Array.isArray(result.yAxis)).toBe(true);
        expect(result.yAxis).toHaveLength(2);
        const [bytesAxis, countAxis] = result.yAxis;
        expect(bytesAxis.position).toBe('left');
        expect(countAxis.position).toBe('right');
        expect(bytesAxis.offset).toBe(0);
        expect(bytesAxis.splitLine.show).toBe(true);
        expect(countAxis.splitLine.show).toBe(false);
        expect(bytesAxis.axisLabel.formatter(MB)).toBe('1 MB/s');
        expect(countAxis.axisLabel.formatter(1500)).toBe('1.5K');
        // Each axis is ranged over its own series only.
        expect(bytesAxis.max).toBe(2 * MB);
        expect(countAxis.interval).toBeUndefined();
        expect(result.series.map((s: any) => s.yAxisIndex)).toEqual([0, 1]);
    });

    it('formats each tooltip value in its series unit', () => {
        const result = buildLineOptions(walData, {}) as any;
        expect(tooltipFor(result, 0, 1.5 * MB)).toContain('S: 1.5 MB/s');
        expect(tooltipFor(result, 1, 1500)).toContain('S: 1.5K');
    });

    it('falls back to the chart unit when a series names none', () => {
        const result = buildLineOptions({
            categories: ['a'],
            series: [
                { name: 'Used', data: [MB] },
                { name: 'Rate', data: [MB], valueUnit: 'bytesPerSecond' },
            ],
        }, { valueUnit: 'bytes' }) as any;
        expect(result.yAxis[0].axisLabel.formatter(MB)).toBe('1 MB');
        expect(result.yAxis[1].axisLabel.formatter(MB)).toBe('1 MB/s');
        expect(tooltipFor(result, 0, MB)).toContain('S: 1.0 MB');
    });

    it('keeps a single axis when every series shares a unit', () => {
        const result = buildLineOptions(sampleData, {}) as any;
        expect(Array.isArray(result.yAxis)).toBe(false);
        expect(result.yAxis.position).toBeUndefined();
        expect(result.series.every((s: any) => s.yAxisIndex === undefined))
            .toBe(true);
    });

    it('builds a value axis for a chart with no series', () => {
        const result = buildLineOptions({ series: [] }, { valueUnit: 'bytes' }) as any;
        expect(result.yAxis.type).toBe('value');
        expect(result.yAxis.axisLabel.formatter(MB)).toBe('1 MB');
    });

    it('stacks series separately on each unit axis', () => {
        const result = buildLineOptions({
            categories: ['a'],
            series: [
                { name: 'A', data: [MB], valueUnit: 'bytes' },
                { name: 'B', data: [MB], valueUnit: 'bytes' },
                { name: 'C', data: [100], valueUnit: 'count' },
            ],
        }, { stacked: true }) as any;
        expect(result.series.map((s: any) => s.stack))
            .toEqual(['total-bytes', 'total-bytes', 'total-count']);
        const single = buildLineOptions(sampleData, { stacked: true }) as any;
        expect(single.series.every((s: any) => s.stack === 'total')).toBe(true);
    });

    it('pushes a third axis outwards on the left', () => {
        const result = buildLineOptions({
            categories: ['a'],
            series: [
                { name: 'A', data: [1], valueUnit: 'bytes' },
                { name: 'B', data: [1], valueUnit: 'count' },
                { name: 'C', data: [1], valueUnit: 'bytesPerSecond' },
            ],
        }, {}) as any;
        expect(result.yAxis[2].position).toBe('left');
        expect(result.yAxis[2].offset).toBe(60);
    });
});

describe('series hidden from the legend', () => {
    const GB = 1024 ** 3;
    const memory: ChartData = {
        categories: ['a', 'b'],
        series: [
            { name: 'Total', data: [80 * GB, 80 * GB] },
            { name: 'Used', data: [8 * GB, 10 * GB] },
        ],
    };

    it('ranges a line chart byte axis over the series still shown', () => {
        const all = buildLineOptions(memory, { valueUnit: 'bytes' }) as any;
        expect(all.yAxis.max).toBe(80 * GB);

        const shown = buildLineOptions(memory, {
            valueUnit: 'bytes',
            hiddenSeries: ['Total'],
        }) as any;
        expect(shown.yAxis.max).toBe(10 * GB);
        expect(shown.yAxis.interval).toBe(2 * GB);
        // The hidden series is still drawn data, for when it is shown.
        expect(shown.series).toHaveLength(2);
    });

    it('returns a line axis to automatic when every series is hidden', () => {
        const result = buildLineOptions(memory, {
            valueUnit: 'bytes',
            hiddenSeries: ['Total', 'Used'],
        }) as any;
        expect(result.yAxis).toHaveProperty('min', undefined);
        expect(result.yAxis).toHaveProperty('max', undefined);
        expect(result.yAxis).toHaveProperty('interval', undefined);
    });

    it('ranges each unit axis over its own shown series', () => {
        const wal: ChartData = {
            categories: ['a', 'b'],
            series: [
                { name: 'Big', data: [0, 40 * GB], valueUnit: 'bytesPerSecond' },
                { name: 'Small', data: [0, GB], valueUnit: 'bytesPerSecond' },
                { name: 'Records', data: [500, 600], valueUnit: 'count' },
            ],
        };
        const result = buildLineOptions(wal, { hiddenSeries: ['Big'] }) as any;
        expect(result.yAxis[0].max).toBe(GB);
        expect(result.yAxis[1].max).toBeUndefined();
    });

    it('ranges a stacked bar byte axis over the series still shown', () => {
        const all = buildBarOptions(memory, {
            stacked: true,
            valueUnit: 'bytes',
        }) as any;
        expect(all.yAxis.max).toBe(100 * GB);

        const shown = buildBarOptions(memory, {
            stacked: true,
            horizontal: true,
            valueUnit: 'bytes',
            hiddenSeries: ['Total'],
        }) as any;
        expect(shown.xAxis.max).toBe(10 * GB);
    });
});
