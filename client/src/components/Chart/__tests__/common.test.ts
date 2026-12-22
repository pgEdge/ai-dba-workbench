/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

/**
 * Unit coverage for the shared echarts option builders. These helpers
 * are pure functions, so the tests directly assert the structure of the
 * returned options. Particular attention is paid to the formatter
 * closures inside `buildXAxis`, `buildYAxis`, and `buildTooltip`,
 * because those branches encode all the date/time and numeric
 * abbreviation rules used across every chart in the dashboard.
 */

import { describe, it, expect } from 'vitest';
import {
    buildTooltip,
    buildLegend,
    buildGrid,
    buildLabelGrid,
    buildXAxis,
    buildYAxis,
    buildDataZoom,
    buildSeriesData,
    buildFilledMarkArea,
    buildLabelAxis,
    middleEllipsis,
    shortenLabels,
    isTimeCategories,
} from '../options/common';

const isoMinusHours = (h: number) =>
    new Date(Date.now() - h * 3600 * 1000).toISOString();
const isoMinusDays = (d: number) =>
    new Date(Date.now() - d * 86_400_000).toISOString();

describe('buildLegend', () => {
    it('passes show through and pins the legend to the bottom', () => {
        expect(buildLegend(true)).toEqual({ show: true, bottom: 0 });
        expect(buildLegend(false)).toEqual({ show: false, bottom: 0 });
    });
});

describe('buildLabelGrid', () => {
    it('contains the axis labels exactly rather than by estimate', () => {
        expect(buildLabelGrid()).toEqual({
            left: '3%',
            right: '4%',
            bottom: '15%',
            top: '10%',
            outerBoundsMode: 'same',
            outerBoundsContain: 'axisLabel',
        });
    });
});

describe('buildGrid', () => {
    it('returns the canonical grid layout with containLabel set', () => {
        expect(buildGrid()).toEqual({
            left: '3%',
            right: '4%',
            bottom: '15%',
            top: '10%',
            containLabel: true,
        });
    });
});

describe('buildDataZoom', () => {
    it('returns a single slider entry with show toggled by enabled', () => {
        const enabled = buildDataZoom(true) as Record<string, unknown>[];
        expect(enabled).toHaveLength(1);
        expect(enabled[0]).toMatchObject({
            type: 'slider',
            show: true,
            start: 0,
            end: 100,
        });
        const disabled = buildDataZoom(false) as Record<string, unknown>[];
        expect(disabled[0].show).toBe(false);
    });
});

describe('buildXAxis formatter', () => {
    interface AxisOpts {
        axisLabel: { formatter: (value: string) => string };
        data: string[];
    }

    it('uses HH:mm formatter for spans under one day', () => {
        const cats = [isoMinusHours(2), isoMinusHours(1)];
        const xAxis = buildXAxis(cats) as unknown as AxisOpts;
        const formatted = xAxis.axisLabel.formatter('2026-04-20T14:05:00Z');
        // Result is HH:mm with two digits each.
        expect(formatted).toMatch(/^\d{2}:\d{2}$/);
    });

    it('uses "MMM d HH:mm" formatter for spans within a week', () => {
        const cats = [isoMinusDays(3), isoMinusDays(0)];
        const xAxis = buildXAxis(cats) as unknown as AxisOpts;
        const formatted = xAxis.axisLabel.formatter(
            '2026-01-05T14:05:00Z',
        );
        expect(formatted).toMatch(
            /^(Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) \d+ \d{2}:\d{2}$/,
        );
    });

    it('uses "MMM d" formatter for spans longer than a week', () => {
        const cats = [isoMinusDays(30), isoMinusDays(0)];
        const xAxis = buildXAxis(cats) as unknown as AxisOpts;
        const formatted = xAxis.axisLabel.formatter('2026-01-05T00:00:00Z');
        expect(formatted).toMatch(/^[A-Z][a-z]{2} \d+$/);
    });

    it('returns the raw value when the timestamp is unparseable', () => {
        const xAxis = buildXAxis(['not-a-date', 'also-not-a-date']) as unknown as AxisOpts;
        expect(xAxis.axisLabel.formatter('still-bad')).toBe('still-bad');
    });

    it('handles a single-category list without crashing', () => {
        const xAxis = buildXAxis(['2026-01-01T00:00:00Z']) as unknown as AxisOpts;
        // Span is 0 -> falls into the "under a day" branch (HH:mm).
        const formatted = xAxis.axisLabel.formatter('2026-01-01T00:00:00Z');
        expect(formatted).toMatch(/^\d{2}:\d{2}$/);
    });

    it('falls back to an empty category list when categories is omitted', () => {
        const xAxis = buildXAxis() as unknown as AxisOpts;
        expect(xAxis.data).toEqual([]);
    });

    it('treats a NaN-bookended span as zero (HH:mm)', () => {
        const xAxis = buildXAxis(['bad', 'also-bad']) as unknown as AxisOpts;
        // spanMs stays at 0; valid date renders in HH:mm.
        expect(
            xAxis.axisLabel.formatter('2026-04-20T03:07:00Z'),
        ).toMatch(/^\d{2}:\d{2}$/);
    });

    it('leaves names that Date would misread as dates untouched', () => {
        // V8 parses "pg-1" and "replica-12" as dates in 2001, which
        // once turned every server name into "00:00".
        const cats = ['pg-1', 'replica-12'];
        const xAxis = buildXAxis(cats) as unknown as AxisOpts;
        expect(xAxis.axisLabel.formatter('pg-1')).toBe('pg-1');
        expect(xAxis.axisLabel.formatter('replica-12')).toBe('replica-12');
    });

    it('formats RFC 3339 timestamps with an offset or fraction', () => {
        const xAxis = buildXAxis([
            '2026-04-20T14:05:00.123456+00:00',
            '2026-04-20T15:05:00+01:00',
        ]) as unknown as AxisOpts;
        expect(
            xAxis.axisLabel.formatter('2026-04-20T14:05:00.123456+00:00'),
        ).toMatch(/^\d{2}:\d{2}$/);
    });
});

describe('isTimeCategories', () => {
    it('accepts ISO 8601 dates and date-times', () => {
        expect(isTimeCategories([
            '2026-04-20T14:05:00Z',
            '2026-04-20T14:05:00.000Z',
            '2026-04-20T14:05:00+01:00',
            '2026-04-20 14:05',
            '2026-04-20',
        ])).toBe(true);
    });

    it('treats a missing or empty list as a time series', () => {
        expect(isTimeCategories()).toBe(true);
        expect(isTimeCategories([])).toBe(true);
    });

    it('rejects names, including ones Date would misread', () => {
        expect(isTimeCategories(['pg-1', 'pg-2'])).toBe(false);
        expect(isTimeCategories(['server 1'])).toBe(false);
        expect(isTimeCategories(['2026-04-20T14:05:00Z', 'primary']))
            .toBe(false);
    });

    it('rejects a well-formed but impossible date', () => {
        expect(isTimeCategories(['2026-13-45'])).toBe(false);
    });

    it('rejects a day that does not exist in its month', () => {
        // V8 would roll these over into the following month.
        expect(isTimeCategories(['2026-02-30'])).toBe(false);
        expect(isTimeCategories(['2026-02-29'])).toBe(false);
        expect(isTimeCategories(['2026-04-31T10:00:00Z'])).toBe(false);
        expect(isTimeCategories(['2026-00-10'])).toBe(false);
        expect(isTimeCategories(['2026-05-00'])).toBe(false);
    });

    it('accepts real dates, leap days and offsets', () => {
        expect(isTimeCategories(['2024-02-29'])).toBe(true);
        expect(isTimeCategories(['2026-12-31T23:59:59+05:30'])).toBe(true);
        expect(isTimeCategories(['2026-01-31 08:00-08:00'])).toBe(true);
    });
});

describe('buildLabelAxis', () => {
    interface LabelAxisOpts {
        type: string;
        data: string[];
        axisLabel: {
            interval: number;
            hideOverlap: boolean;
            rotate: number;
            width?: number;
            overflow?: string;
            formatter: (value: string) => string;
        };
    }

    it('labels every category without a time formatter', () => {
        const axis = buildLabelAxis(['pg-1', 'pg-2']) as unknown as LabelAxisOpts;
        expect(axis.type).toBe('category');
        expect(axis.data).toEqual(['pg-1', 'pg-2']);
        expect(axis.axisLabel.interval).toBe(0);
        expect(axis.axisLabel.hideOverlap).toBe(false);
        expect(axis.axisLabel.formatter('pg-1')).toBe('pg-1');
        expect(axis.axisLabel.formatter('replica-12')).toBe('replica-12');
    });

    it('keeps names that share a long prefix distinct', () => {
        const names = [
            'production-db-node-1',
            'production-db-node-2',
            'production-db-node-3',
            'production-db-node-4',
        ];
        const axis = buildLabelAxis(names) as unknown as LabelAxisOpts;
        const labels = names.map((n) => axis.axisLabel.formatter(n));
        expect(labels).toEqual([
            'produc\u2026node-1',
            'produc\u2026node-2',
            'produc\u2026node-3',
            'produc\u2026node-4',
        ]);
        expect(new Set(labels).size).toBe(names.length);
        // The axis data, which the tooltip shows, keeps the full names.
        expect(axis.data).toEqual(names);
    });

    it('leaves no ECharts truncation to cut a shortened label again', () => {
        // ECharts truncates a label at the end only when the axis sets
        // both a width and an overflow mode. At 14px Inter the label
        // produc…node-1 is about 102px (PRODUC…NODE-1 about 121px), so
        // any pixel limit near the old 96px cut off the distinguishing
        // tail, and every bar read produc…nod... in the browser.
        const names = [
            'PRODUCTION-DB-NODE-1',
            'PRODUCTION-DB-NODE-2',
        ];
        const axis = buildLabelAxis(names) as unknown as LabelAxisOpts;
        expect(axis.axisLabel.overflow).toBeUndefined();
        expect(axis.axisLabel.width).toBeUndefined();
        expect(names.map((n) => axis.axisLabel.formatter(n))).toEqual([
            'PRODUC\u2026NODE-1',
            'PRODUC\u2026NODE-2',
        ]);
    });

    it('keeps names that differ only in the middle distinct', () => {
        const names = ['cluster-a-node-01', 'cluster-b-node-01'];
        const axis = buildLabelAxis(names) as unknown as LabelAxisOpts;
        expect(names.map((n) => axis.axisLabel.formatter(n))).toEqual([
            'cluster-a\u2026-01',
            'cluster-b\u2026-01',
        ]);
    });

    it('shortens a value outside the categories on its own', () => {
        const axis = buildLabelAxis(['pg-1']) as unknown as LabelAxisOpts;
        expect(axis.axisLabel.formatter('production-db-node-12')).toBe(
            'produc\u2026ode-12',
        );
    });

    it('keeps a few labels level', () => {
        const axis = buildLabelAxis(['a', 'b', 'c']) as unknown as LabelAxisOpts;
        expect(axis.axisLabel.rotate).toBe(0);
    });

    it('rotates labels when there are more than a few', () => {
        const axis = buildLabelAxis(['a', 'b', 'c', 'd']) as unknown as LabelAxisOpts;
        expect(axis.axisLabel.rotate).toBe(30);
    });

    it('never rotates labels on a vertical axis', () => {
        const axis = buildLabelAxis(
            ['a', 'b', 'c', 'd', 'e'],
            true,
        ) as unknown as LabelAxisOpts;
        expect(axis.axisLabel.rotate).toBe(0);
        expect(axis.axisLabel.interval).toBe(0);
    });

    it('falls back to an empty category list when categories is omitted', () => {
        const axis = buildLabelAxis() as unknown as LabelAxisOpts;
        expect(axis.data).toEqual([]);
        expect(axis.axisLabel.rotate).toBe(0);
    });
});

describe('middleEllipsis', () => {
    it('leaves a name that fits untouched', () => {
        expect(middleEllipsis('pg-1')).toBe('pg-1');
        expect(middleEllipsis('')).toBe('');
        expect(middleEllipsis('abcdefghijklm')).toBe('abcdefghijklm');
    });

    it('keeps the start and the end of a long name', () => {
        expect(middleEllipsis('abcdefghijklmn')).toBe('abcdef\u2026ijklmn');
        expect(middleEllipsis('production-db-node-12')).toBe(
            'produc\u2026ode-12',
        );
    });

    it('never exceeds the character budget', () => {
        for (let max = 1; max <= 15; max++) {
            const out = middleEllipsis('production-db-node-12', max);
            expect(Array.from(out).length).toBeLessThanOrEqual(max);
        }
    });

    it('gives the end the extra character for an even budget', () => {
        expect(middleEllipsis('abcdefghij', 6)).toBe('ab\u2026hij');
    });

    it('keeps the requested number of leading characters', () => {
        expect(middleEllipsis('cluster-a-node-01', 13, 9)).toBe(
            'cluster-a\u2026-01',
        );
        expect(middleEllipsis('abcdefghij', 6, 0)).toBe('\u2026fghij');
        expect(middleEllipsis('abcdefghij', 6, 99)).toBe('abcde\u2026');
    });

    it('returns only an ellipsis for a budget below two', () => {
        expect(middleEllipsis('abcdef', 1)).toBe('\u2026');
    });

    it('does not split a surrogate pair', () => {
        const name = '\u{1F600}'.repeat(20);
        const out = middleEllipsis(name, 5);
        expect(out).toBe('\u{1F600}\u{1F600}\u2026\u{1F600}\u{1F600}');
    });
});

describe('shortenLabels', () => {
    it('uses the even split when it keeps every label distinct', () => {
        const labels = shortenLabels([
            'production-db-node-1',
            'production-db-node-2',
            'pg-1',
        ]);
        expect(labels.get('production-db-node-1')).toBe('produc\u2026node-1');
        expect(labels.get('production-db-node-2')).toBe('produc\u2026node-2');
        expect(labels.get('pg-1')).toBe('pg-1');
    });

    it('moves the split to the nearest one that separates the names', () => {
        const labels = shortenLabels([
            'cluster-a-node-01',
            'cluster-b-node-01',
            'cluster-a-node-02',
        ]);
        expect(new Set(labels.values()).size).toBe(3);
        for (const label of labels.values()) {
            expect(Array.from(label).length).toBeLessThanOrEqual(13);
        }
    });

    it('keeps more of the end when the names differ near it', () => {
        // The even split (xxx…zzz) and one more leading character
        // (xxxx…zz) both collide; one fewer keeps the differing letter.
        const labels = shortenLabels(['xxxxxxxxxAzzz', 'xxxxxxxxxBzzz'], 7);
        expect(labels.get('xxxxxxxxxAzzz')).toBe('xx\u2026Azzz');
        expect(labels.get('xxxxxxxxxBzzz')).toBe('xx\u2026Bzzz');
    });

    it('keeps the even split when no split separates the names', () => {
        const a = 'aaaaaaaa' + 'X' + 'aaaaaaaa';
        const b = 'aaaaaaaa' + 'Y' + 'aaaaaaaa';
        const labels = shortenLabels([a, b], 7);
        expect(labels.get(a)).toBe('aaa\u2026aaa');
        expect(labels.get(b)).toBe('aaa\u2026aaa');
    });

    it('treats repeated names as one', () => {
        const labels = shortenLabels([
            'production-db-node-1',
            'production-db-node-1',
        ]);
        expect(labels.size).toBe(1);
        expect(labels.get('production-db-node-1')).toBe('produc\u2026node-1');
    });

    it('returns an empty map for no names', () => {
        expect(shortenLabels([]).size).toBe(0);
    });
});

describe('buildYAxis formatter', () => {
    interface YAxisOpts {
        axisLabel: { formatter: (value: number) => string };
        min?: number;
        max?: number;
    }

    it('formats billions with B suffix', () => {
        const yAxis = buildYAxis() as unknown as YAxisOpts;
        expect(yAxis.axisLabel.formatter(2_500_000_000)).toBe('2.5B');
        expect(yAxis.axisLabel.formatter(-3_000_000_000)).toBe('-3B');
    });

    it('formats millions with M suffix', () => {
        const yAxis = buildYAxis() as unknown as YAxisOpts;
        expect(yAxis.axisLabel.formatter(1_500_000)).toBe('1.5M');
    });

    it('formats thousands with K suffix', () => {
        const yAxis = buildYAxis() as unknown as YAxisOpts;
        expect(yAxis.axisLabel.formatter(2_500)).toBe('2.5K');
    });

    it('returns plain integers for small whole numbers', () => {
        const yAxis = buildYAxis() as unknown as YAxisOpts;
        expect(yAxis.axisLabel.formatter(42)).toBe('42');
        expect(yAxis.axisLabel.formatter(0)).toBe('0');
    });

    it('keeps every digit of a fractional tick', () => {
        const yAxis = buildYAxis() as unknown as YAxisOpts;
        expect(yAxis.axisLabel.formatter(3.14159)).toBe('3.14159');
    });

    it('labels ticks at a fine step distinctly', () => {
        const yAxis = buildYAxis() as unknown as YAxisOpts;
        const ticks = [0.15, 0.2, 0.25, 0.3, 0.35, 0.4];
        const labels = ticks.map(t => yAxis.axisLabel.formatter(t));
        expect(labels).toEqual(['0.15', '0.2', '0.25', '0.3', '0.35', '0.4']);
    });

    it('labels SI-scaled ticks at a fine step distinctly', () => {
        const yAxis = buildYAxis() as unknown as YAxisOpts;
        expect(yAxis.axisLabel.formatter(1_250)).toBe('1.25K');
        expect(yAxis.axisLabel.formatter(1_300)).toBe('1.3K');
        expect(yAxis.axisLabel.formatter(2_000)).toBe('2K');
        expect(yAxis.axisLabel.formatter(1_050_000)).toBe('1.05M');
    });

    it('strips floating-point noise from tick values', () => {
        const yAxis = buildYAxis() as unknown as YAxisOpts;
        expect(yAxis.axisLabel.formatter(0.1 + 0.2)).toBe('0.3');
    });

    it('never uses exponent notation for tiny ticks', () => {
        const yAxis = buildYAxis() as unknown as YAxisOpts;
        expect(yAxis.axisLabel.formatter(0.0000001)).toBe('0.0000001');
    });

    it('shows negative zero as zero', () => {
        const yAxis = buildYAxis() as unknown as YAxisOpts;
        expect(yAxis.axisLabel.formatter(-0)).toBe('0');
    });
});

describe('buildYAxis range padding', () => {
    interface YAxisOpts {
        type: string;
        axisLabel: { formatter: (value: number) => string };
        min?: number;
        max?: number;
    }

    it('omits min/max when no series data is supplied', () => {
        const yAxis = buildYAxis() as unknown as YAxisOpts;
        expect(yAxis).toHaveProperty('min', undefined);
        expect(yAxis).toHaveProperty('max', undefined);
    });

    it('omits min/max when every point is non-finite', () => {
        const yAxis = buildYAxis([
            [NaN, Infinity, -Infinity],
        ]) as unknown as YAxisOpts;
        expect(yAxis).toHaveProperty('min', undefined);
        expect(yAxis).toHaveProperty('max', undefined);
    });

    it('leaves auto-scaling intact for a varied series', () => {
        const yAxis = buildYAxis([
            [10, 20, 30],
            [15, 25],
        ]) as unknown as YAxisOpts;
        expect(yAxis).toHaveProperty('min', undefined);
        expect(yAxis).toHaveProperty('max', undefined);
    });

    it('pads a proportional range around a flat non-zero series', () => {
        // Regression: a brand-new read-only database reports a
        // cache-hit-ratio that is a flat 100.0 for its whole history.
        const yAxis = buildYAxis([
            [100, 100, 100, 100],
        ]) as unknown as YAxisOpts;
        expect(yAxis.min).toBeCloseTo(90);
        expect(yAxis.max).toBeCloseTo(110);
        expect(Number(yAxis.max) - Number(yAxis.min)).toBeGreaterThan(0);
    });

    it('pads a fixed range around a flat zero series', () => {
        // A plain line has no baseline fill, so the window stays
        // centred on the flat value to keep the line off the axis edge.
        const yAxis = buildYAxis([
            [0, 0, 0],
        ]) as unknown as YAxisOpts;
        expect(yAxis.min).toBe(-1);
        expect(yAxis.max).toBe(1);
    });

    it('pads proportionally for a flat large-scale series', () => {
        const yAxis = buildYAxis([
            [1e9, 1e9],
        ]) as unknown as YAxisOpts;
        expect(yAxis.min).toBeCloseTo(9e8);
        expect(yAxis.max).toBeCloseTo(1.1e9);
    });

    it('pads around a flat negative series without collapsing', () => {
        const yAxis = buildYAxis([
            [-50, -50],
        ]) as unknown as YAxisOpts;
        expect(yAxis.min).toBeCloseTo(-55);
        expect(yAxis.max).toBeCloseTo(-45);
    });

    it('ignores non-finite points when computing the range', () => {
        const yAxis = buildYAxis([
            [NaN, 100, Infinity, 100],
        ]) as unknown as YAxisOpts;
        expect(yAxis.min).toBeCloseTo(90);
        expect(yAxis.max).toBeCloseTo(110);
    });
});

describe('buildYAxis stacked range padding', () => {
    interface YAxisOpts {
        type: string;
        axisLabel: { formatter: (value: number) => string };
        min?: number;
        max?: number;
    }

    it('pads a baseline-inclusive range around the cumulative total for flat stacked series', () => {
        // Regression: a stacked checkpoint-write breakdown holds two
        // series each flat at 100. The rendered stacked total is a
        // flat 200, so the padded range must bound ~200 rather than
        // the raw per-point value of 100 (which clipped the top off).
        // A stacked chart is zero-anchored (its fill grows from the
        // zero baseline), so the padded range must also include zero:
        // the window runs from 0 up to ~220 rather than excluding the
        // baseline with a tight [180, 220].
        const yAxis = buildYAxis(
            [
                [100, 100, 100],
                [100, 100, 100],
            ],
            true,
            true,
        ) as unknown as YAxisOpts;
        expect(yAxis.min).toBe(0);
        expect(yAxis.max).toBeCloseTo(220);
    });

    it('uses raw per-point values when stacking is disabled', () => {
        // The same data unstacked stays degenerate at 100, proving the
        // stacking flag is what shifts the range to the cumulative sum.
        const yAxis = buildYAxis([
            [100, 100, 100],
            [100, 100, 100],
        ]) as unknown as YAxisOpts;
        expect(yAxis.min).toBeCloseTo(90);
        expect(yAxis.max).toBeCloseTo(110);
    });

    it('pads a baseline-inclusive range for a single-sign flat stacked series', () => {
        // A single series flat at 100 stacks to a flat total of 100.
        // Because the stacked area fills from the zero baseline, the
        // degenerate range must include zero, giving [0, 110] rather
        // than the tight [90, 110] a plain line would use.
        const stacked = buildYAxis(
            [[100, 100, 100]],
            true,
            true,
        ) as unknown as YAxisOpts;
        expect(stacked.min).toBe(0);
        expect(stacked.max).toBeCloseTo(110);
    });

    it('leaves auto-scaling intact when stacked totals vary', () => {
        // Per-point sums are 100 then 200, a non-degenerate range, so
        // no synthetic min/max is emitted even though each raw series
        // is individually flat.
        const yAxis = buildYAxis(
            [
                [100, 100],
                [0, 100],
            ],
            true,
        ) as unknown as YAxisOpts;
        expect(yAxis).toHaveProperty('min', undefined);
        expect(yAxis).toHaveProperty('max', undefined);
    });

    it('sums only available indices for ragged stacked series', () => {
        // The second series is shorter; the trailing index sums just
        // the first series. Totals are 30, 30, 30 -> flat at 30.
        const yAxis = buildYAxis(
            [
                [10, 10, 30],
                [20, 20],
            ],
            true,
        ) as unknown as YAxisOpts;
        expect(yAxis.min).toBeCloseTo(27);
        expect(yAxis.max).toBeCloseTo(33);
    });

    it('skips stacked points where every series is non-finite', () => {
        // Index 1 is non-finite across both series and is ignored; the
        // remaining totals are a flat 50, so the range pads around 50.
        const yAxis = buildYAxis(
            [
                [30, NaN, 30],
                [20, Infinity, 20],
            ],
            true,
        ) as unknown as YAxisOpts;
        expect(yAxis.min).toBeCloseTo(45);
        expect(yAxis.max).toBeCloseTo(55);
    });

    it('omits min/max when all stacked points are non-finite', () => {
        const yAxis = buildYAxis(
            [
                [NaN, Infinity],
                [-Infinity, NaN],
            ],
            true,
        ) as unknown as YAxisOpts;
        expect(yAxis).toHaveProperty('min', undefined);
        expect(yAxis).toHaveProperty('max', undefined);
    });

    it('preserves the real span for a flat mixed-sign stacked chart', () => {
        // Regression: ECharts stacks a positive series upward from zero
        // and a negative series downward from the same baseline, so a
        // series flat at +100 and another flat at -100 render a real
        // ~200-unit span from -100 to +100. Summing them into one
        // scalar netted the totals to a flat 0 and collapsed the axis to
        // a tiny [-1, 1] window; the positive and negative totals must
        // be tracked separately so the true span survives. The range is
        // non-degenerate (-100 != 100), so no synthetic min/max is
        // emitted and ECharts auto-scales across the full span.
        const yAxis = buildYAxis(
            [
                [100, 100],
                [-100, -100],
            ],
            true,
        ) as unknown as YAxisOpts;
        expect(yAxis).toHaveProperty('min', undefined);
        expect(yAxis).toHaveProperty('max', undefined);
    });

    it('leaves auto-scaling intact for varying mixed-sign stacks', () => {
        // Positive totals climb 50 -> 80 while the negative total holds
        // at -30. The observed range spans -30 to 80, which is already
        // non-degenerate, so no synthetic padding is applied.
        const yAxis = buildYAxis(
            [
                [50, 80],
                [-30, -30],
            ],
            true,
        ) as unknown as YAxisOpts;
        expect(yAxis).toHaveProperty('min', undefined);
        expect(yAxis).toHaveProperty('max', undefined);
    });

    it('pads a baseline-inclusive range down to the negative total for an all-negative stack', () => {
        // No positive value appears, so the observed flat total is the
        // negative sum of -50. A stacked area is zero-anchored, so the
        // padded range must run from the padded negative total up to
        // the zero baseline: [-55, 0] rather than a tight [-55, -45].
        const yAxis = buildYAxis(
            [
                [-20, -20],
                [-30, -30],
            ],
            true,
            true,
        ) as unknown as YAxisOpts;
        expect(yAxis.min).toBeCloseTo(-55);
        expect(yAxis.max).toBe(0);
    });

    it('pads an all-zero stacked series upward from the baseline', () => {
        // Neither sign is present, so the flat zero baseline is observed
        // and padded to a fixed [0, 1] window: a stacked chart is
        // zero-anchored, and an all-zero count (a window with no
        // checkpoints, say) must not draw an axis running down to -1.
        const yAxis = buildYAxis(
            [
                [0, 0, 0],
            ],
            true,
            true,
        ) as unknown as YAxisOpts;
        expect(yAxis.min).toBe(0);
        expect(yAxis.max).toBe(1);
    });
});

describe('buildYAxis zero-anchored range padding', () => {
    interface YAxisOpts {
        type: string;
        axisLabel: { formatter: (value: number) => string };
        min?: number;
        max?: number;
    }

    it('includes the zero baseline for a flat positive zero-anchored series', () => {
        // A zero-anchored chart (bar, stacked line, or area fill) whose
        // marks grow from y = 0 must keep the baseline in view, so a
        // flat 100 pads to [0, 110] rather than the tight [90, 110].
        const yAxis = buildYAxis(
            [[100, 100, 100]],
            false,
            true,
        ) as unknown as YAxisOpts;
        expect(yAxis.min).toBe(0);
        expect(yAxis.max).toBeCloseTo(110);
    });

    it('includes the zero baseline for a flat negative zero-anchored series', () => {
        // A flat -100 fill hangs from the baseline, so the padded range
        // runs from the padded value up to zero: [-110, 0].
        const yAxis = buildYAxis(
            [[-100, -100]],
            false,
            true,
        ) as unknown as YAxisOpts;
        expect(yAxis.min).toBeCloseTo(-110);
        expect(yAxis.max).toBe(0);
    });

    it('pads a flat zero zero-anchored series upward only', () => {
        // Bars and filled lines grow from the baseline and there is
        // nothing below a flat zero to show, so the window is [0, 1]
        // rather than straddling zero; the plain-line case above keeps
        // its centred [-1, 1] window.
        const yAxis = buildYAxis(
            [[0, 0, 0]],
            false,
            true,
        ) as unknown as YAxisOpts;
        expect(yAxis.min).toBe(0);
        expect(yAxis.max).toBe(1);
    });

    it('keeps a plain-line flat positive series in a tight window', () => {
        // Regression guard for issue #336: a plain line (no stack, no
        // area fill) is not zero-anchored, so it keeps the tight
        // centred window and does not waste height down to zero.
        const yAxis = buildYAxis(
            [[100, 100, 100, 100]],
            false,
            false,
        ) as unknown as YAxisOpts;
        expect(yAxis.min).toBeCloseTo(90);
        expect(yAxis.max).toBeCloseTo(110);
    });

    it('leaves auto-scaling intact for non-degenerate zero-anchored data', () => {
        // The zero-anchored flag only reshapes the degenerate padded
        // range; a varied series still emits no synthetic min/max.
        const yAxis = buildYAxis(
            [[10, 20, 30]],
            false,
            true,
        ) as unknown as YAxisOpts;
        expect(yAxis).toHaveProperty('min', undefined);
        expect(yAxis).toHaveProperty('max', undefined);
    });
});

describe('buildTooltip formatter', () => {
    interface TooltipOpts {
        show: boolean;
        formatter: (params: unknown) => string;
    }

    it('honours the show flag', () => {
        expect((buildTooltip(true) as TooltipOpts).show).toBe(true);
        expect((buildTooltip(false) as TooltipOpts).show).toBe(false);
    });

    it('renders a header with the parsed date and one line per series', () => {
        const tooltip = buildTooltip(true) as TooltipOpts;
        const html = tooltip.formatter([
            {
                axisValue: '2026-04-20T14:05:06Z',
                marker: '<span></span>',
                seriesName: 'CPU',
                value: 42,
            },
            {
                axisValue: '2026-04-20T14:05:06Z',
                marker: '<span></span>',
                seriesName: 'IO',
                value: 1500,
            },
        ]);
        expect(html).toContain('<strong>');
        expect(html).toContain('CPU: 42');
        expect(html).toContain('IO: 1.5K');
    });

    it('keeps useful precision for small and fractional values', () => {
        const tooltip = buildTooltip(true) as TooltipOpts;
        const line = (value: number) => tooltip.formatter([{
            axisValue: '2026-04-20T14:05:06Z',
            marker: '*',
            seriesName: 'Rate',
            value,
        }]);
        expect(line(0.04)).toContain('Rate: 0.04');
        expect(line(0.0412345)).toContain('Rate: 0.0412');
        expect(line(-0.0412345)).toContain('Rate: -0.0412');
        expect(line(12.3456)).toContain('Rate: 12.35');
        expect(line(1_234.5678)).toContain('Rate: 1.23K');
        expect(line(1_250)).toContain('Rate: 1.25K');
        expect(line(-0)).toContain('Rate: 0');
        expect(line(-0)).not.toContain('Rate: -0');
    });

    it('shows a server name in the header rather than a misread date', () => {
        const tooltip = buildTooltip(true) as TooltipOpts;
        const html = tooltip.formatter([{
            axisValue: 'replica-12',
            marker: '*',
            seriesName: 'Commits/sec',
            value: 5,
        }]);
        expect(html).toContain('<strong>replica-12</strong>');
    });

    it('falls back to the raw axisValue when the date is unparseable', () => {
        const tooltip = buildTooltip(true) as TooltipOpts;
        const html = tooltip.formatter([
            {
                axisValue: 'badge',
                marker: '*',
                seriesName: 'X',
                value: 1,
            },
        ]);
        expect(html).toContain('<strong>badge</strong>');
    });

    it('returns empty string for an empty params array', () => {
        const tooltip = buildTooltip(true) as TooltipOpts;
        expect(tooltip.formatter([])).toBe('');
    });

    it('accepts a single param object (not an array)', () => {
        const tooltip = buildTooltip(true) as TooltipOpts;
        const html = tooltip.formatter({
            axisValue: '2026-04-20T14:05:06Z',
            marker: '*',
            seriesName: 'CPU',
            value: 5,
        });
        expect(html).toContain('CPU: 5');
    });

    it('coerces non-numeric values to strings', () => {
        const tooltip = buildTooltip(true) as TooltipOpts;
        const html = tooltip.formatter([
            {
                axisValue: '2026-04-20T14:05:06Z',
                marker: '*',
                seriesName: 'Status',
                value: 'online' as unknown as number,
            },
        ]);
        expect(html).toContain('Status: online');
    });

    it('labels a null, undefined or non-finite value as no data', () => {
        const tooltip = buildTooltip(true) as TooltipOpts;
        const html = tooltip.formatter([
            {
                axisValue: '2026-04-20T14:05:06Z',
                marker: '*',
                seriesName: 'Gap',
                value: null,
            },
            {
                axisValue: '2026-04-20T14:05:06Z',
                marker: '*',
                seriesName: 'Missing',
                value: undefined,
            },
            {
                axisValue: '2026-04-20T14:05:06Z',
                marker: '*',
                seriesName: 'Bad',
                value: NaN,
            },
            {
                axisValue: '2026-04-20T14:05:06Z',
                marker: '*',
                seriesName: 'Up',
                value: Infinity,
            },
            {
                axisValue: '2026-04-20T14:05:06Z',
                marker: '*',
                seriesName: 'Down',
                value: -Infinity,
            },
            {
                axisValue: '2026-04-20T14:05:06Z',
                marker: '*',
                seriesName: 'CPU',
                value: 42,
            },
        ]);
        expect(html).toContain('Gap: no data');
        expect(html).toContain('Missing: no data');
        expect(html).toContain('Bad: no data');
        expect(html).toContain('Up: no data');
        expect(html).toContain('Down: no data');
        expect(html).toContain('CPU: 42');
        expect(html).not.toContain('null');
        expect(html).not.toContain('NaN');
        expect(html).not.toContain('Infinity');
        expect(html).not.toContain('undefined');
    });
});

describe('buildYAxis null handling', () => {
    interface YAxisOpts {
        min?: number;
        max?: number;
    }

    it('ignores null gaps when padding a flat plain series', () => {
        const yAxis = buildYAxis([
            [null, 50, null, 50],
        ]) as unknown as YAxisOpts;
        expect(yAxis.min).toBeCloseTo(45);
        expect(yAxis.max).toBeCloseTo(55);
    });

    it('omits min/max when every point is null', () => {
        const yAxis = buildYAxis([[null, null]]) as unknown as YAxisOpts;
        expect(yAxis).toHaveProperty('min', undefined);
        expect(yAxis).toHaveProperty('max', undefined);
    });

    it('skips null points when totalling a stacked series', () => {
        const yAxis = buildYAxis([
            [10, null, 10],
            [null, null, 10],
        ], true, true) as unknown as YAxisOpts;
        // Index 1 has no finite value and is skipped; index 0 totals 10
        // and index 2 totals 20, so the range is left to auto-scale.
        expect(yAxis).toHaveProperty('min', undefined);
        expect(yAxis).toHaveProperty('max', undefined);
    });

    it('pads a flat stacked total when nulls interleave', () => {
        const yAxis = buildYAxis([
            [10, null, 10],
            [null, null, null],
        ], true, true) as unknown as YAxisOpts;
        expect(yAxis.min).toBe(0);
        expect(yAxis.max).toBeCloseTo(11);
    });
});

describe('buildSeriesData', () => {
    it('leaves values untouched when no filled flags are given', () => {
        expect(buildSeriesData([1, null, 3])).toEqual([1, null, 3]);
    });

    it('wraps carried-forward points so they can be told apart', () => {
        const data = buildSeriesData([1, 2, 3], [false, true, false]);
        expect(data[0]).toBe(1);
        expect(data[2]).toBe(3);
        expect(data[1]).toEqual({
            value: 2,
            filled: true,
            symbol: 'emptyCircle',
            symbolSize: 6,
            itemStyle: { opacity: 0.55 },
        });
    });

    it('leaves a gap as a plain null even when flagged', () => {
        expect(buildSeriesData([null], [true])).toEqual([null]);
    });
});

describe('buildFilledMarkArea', () => {
    const cats = ['a', 'b', 'c', 'd', 'e'];

    it('returns nothing when no bucket was carried forward', () => {
        expect(buildFilledMarkArea(cats, [
            { filled: [false, false, false, false, false] },
            {},
        ])).toBeUndefined();
        expect(buildFilledMarkArea(undefined, [])).toBeUndefined();
        expect(buildFilledMarkArea([], [{ filled: [true] }]))
            .toBeUndefined();
    });

    it('bands each contiguous carried-forward stretch', () => {
        const area = buildFilledMarkArea(cats, [
            { filled: [true, true, false, false, true] },
        ]) as { data: { xAxis: string }[][]; silent: boolean };

        expect(area.silent).toBe(true);
        expect(area.data).toEqual([
            [{ xAxis: 'a' }, { xAxis: 'b' }],
            [{ xAxis: 'e' }, { xAxis: 'e' }],
        ]);
    });

    it('unions the flags of every series so bands cannot compound', () => {
        const area = buildFilledMarkArea(cats, [
            { filled: [true, false, false, false, false] },
            { filled: [false, true, false, false, false] },
        ]) as { data: { xAxis: string }[][] };

        expect(area.data).toEqual([[{ xAxis: 'a' }, { xAxis: 'b' }]]);
    });
});

describe('buildTooltip with carried-forward points', () => {
    const format = (params: unknown) => (
        (buildTooltip(true) as {
            formatter: (p: unknown) => string;
        }).formatter(params)
    );

    it('says so when a value was carried forward', () => {
        const html = format([{
            axisValue: '2026-09-16T09:00:00.000Z',
            marker: 'M',
            seriesName: 'CPU',
            value: 42,
            data: { value: 42, filled: true },
        }]);
        expect(html).toContain('CPU: 42 (carried forward)');
    });

    it('says nothing extra for an observed value', () => {
        const html = format([{
            axisValue: '2026-09-16T09:00:00.000Z',
            marker: 'M',
            seriesName: 'CPU',
            value: 42,
            data: 42,
        }]);
        expect(html).toContain('CPU: 42');
        expect(html).not.toContain('carried forward');
    });

    it('reports a gap as no data rather than carried forward', () => {
        const html = format([{
            axisValue: '2026-09-16T09:00:00.000Z',
            marker: 'M',
            seriesName: 'CPU',
            value: null,
            data: { value: null, filled: true },
        }]);
        expect(html).toContain('CPU: no data');
        expect(html).not.toContain('carried forward');
    });
});

describe('byte-valued charts', () => {
    interface YAxisOpts {
        axisLabel: { formatter: (value: number) => string };
        min?: number;
        max?: number;
        interval?: number;
    }
    interface TooltipOpts {
        formatter: (params: unknown) => string;
    }

    const KB = 1024;
    const MB = KB * 1024;
    const GB = MB * 1024;

    const tooltipLine = (
        unit: 'bytes' | 'bytesPerSecond' | undefined,
        value: number | null,
    ): string => (buildTooltip(true, unit) as TooltipOpts).formatter([{
        axisValue: 'pg-1',
        marker: '',
        seriesName: 'Used',
        value,
    }]);

    it('labels byte ticks in 1024-based units, not K/M/B', () => {
        const axis = buildYAxis(undefined, false, false, 'bytes') as unknown as YAxisOpts;
        const format = axis.axisLabel.formatter;
        expect(format(0)).toBe('0 B');
        expect(format(1023)).toBe('1023 B');
        expect(format(KB)).toBe('1 KB');
        expect(format(512 * MB)).toBe('512 MB');
        expect(format(1.5 * GB)).toBe('1.5 GB');
        expect(format(-2 * MB)).toBe('-2 MB');
        expect(format(3 * GB * KB)).toBe('3 TB');
        // Beyond the largest unit the value grows rather than the unit.
        expect(format(2048 * GB * KB * KB)).toBe('2048 PB');
    });

    it('labels byte-rate ticks with a per-second suffix', () => {
        const axis = buildYAxis(undefined, false, false, 'bytesPerSecond') as unknown as YAxisOpts;
        expect(axis.axisLabel.formatter(2.5 * MB)).toBe('2.5 MB/s');
        expect(axis.axisLabel.formatter(0)).toBe('0 B/s');
    });

    it('keeps K/M/B abbreviations for count charts', () => {
        const axis = buildYAxis(undefined, false, false, 'count') as unknown as YAxisOpts;
        expect(axis.axisLabel.formatter(30_820_000_000)).toBe('30.82B');
    });

    it('formats byte tooltips exactly as the KPI tiles do', () => {
        // 23 GiB is what the tile shows as "23.0 GB".
        expect(tooltipLine('bytes', 23 * GB)).toContain('Used: 23.0 GB');
        expect(tooltipLine('bytes', 0)).toContain('Used: 0 B');
        expect(tooltipLine('bytesPerSecond', 1.5 * MB))
            .toContain('Used: 1.5 MB/s');
        expect(tooltipLine('bytes', null)).toContain('Used: no data');
        // formatBytes rounds these to "0 B"; a nonzero rate must not.
        expect(tooltipLine('bytesPerSecond', 0.4)).toContain('Used: 0.4 B/s');
        expect(tooltipLine('bytesPerSecond', -0.0123))
            .toContain('Used: -0.0123 B/s');
        expect(tooltipLine('bytesPerSecond', 512.37))
            .toContain('Used: 512 B/s');
        expect(tooltipLine(undefined, 30_820_000_000))
            .toContain('Used: 30.82B');
        // Without a series index the chart-level unit applies.
        const tooltip = buildTooltip(true, 'bytes', ['count']) as TooltipOpts;
        expect(tooltip.formatter([{
            axisValue: 'pg-1', marker: '', seriesName: 'Used', value: 1024,
        }])).toContain('Used: 1.0 KB');
    });

    it('sets no fixed range on a byte axis without data', () => {
        const axis = buildYAxis([[null]], false, false, 'bytes') as unknown as YAxisOpts;
        expect(axis.min).toBeUndefined();
        expect(axis.max).toBeUndefined();
        expect(axis.interval).toBeUndefined();
    });

    it('sets no fixed range on a count axis', () => {
        const axis = buildYAxis([[0, 30_820_000_000]]) as unknown as YAxisOpts;
        expect(axis.interval).toBeUndefined();
        expect(axis.max).toBeUndefined();
    });

    it.each([
        // [series, expected interval, expected max]
        [[0, 5 * MB], 1 * MB, 5 * MB],
        [[0, 1 * GB], 0.2 * GB, 1 * GB],
        [[0, 1.1 * GB], 0.25 * GB, 1.25 * GB],
        [[0, 2 * GB], 0.5 * GB, 2 * GB],
        [[0, 3 * GB], 1 * GB, 3 * GB],
        [[0, 28.7 * GB], 10 * GB, 30 * GB],
    ])('steps a byte axis over %j by round byte units', (data, interval, max) => {
        const axis = buildYAxis([data], false, true, 'bytes') as unknown as YAxisOpts;
        expect(axis.min).toBe(0);
        expect(axis.interval).toBeCloseTo(interval, 0);
        expect(axis.max).toBeCloseTo(max, 0);
    });

    it('produces round tick labels across the byte axis range', () => {
        const axis = buildYAxis(
            [[4 * GB, 30.82e9]], false, true, 'bytes',
        ) as unknown as YAxisOpts;
        const { min = NaN, max = NaN, interval = NaN } = axis;
        const labels: string[] = [];
        for (let tick = min; tick <= max + interval / 2; tick += interval) {
            labels.push(axis.axisLabel.formatter(tick));
        }
        expect(labels).toEqual(['0 GB', '10 GB', '20 GB', '30 GB']);
    });

    it.each([
        // [series, zero-anchored, expected tick labels]
        [[0, GB], true,
            ['0 GB', '0.2 GB', '0.4 GB', '0.6 GB', '0.8 GB', '1 GB']],
        [[0, 1023 * MB], true,
            ['0 MB', '250 MB', '500 MB', '750 MB', '1000 MB', '1250 MB']],
        [[GB, GB], false,
            ['0.9 GB', '0.95 GB', '1 GB', '1.05 GB', '1.1 GB']],
    ])('labels every tick of a byte axis over %j in one unit', (
        data, zeroAnchored, expected,
    ) => {
        const axis = buildYAxis(
            [data], false, zeroAnchored, 'bytes',
        ) as unknown as YAxisOpts;
        const { min = NaN, max = NaN, interval = NaN } = axis;
        const count = Math.round((max - min) / interval);
        const labels = Array.from(
            { length: count + 1 },
            (_, i) => axis.axisLabel.formatter(min + i * interval),
        );
        expect(labels).toEqual(expected);
    });

    it('extends a byte axis down to cover negative values', () => {
        const axis = buildYAxis(
            [[-3 * MB, 2 * MB]], false, false, 'bytes',
        ) as unknown as YAxisOpts;
        expect(axis.min).toBe(-3 * MB);
        expect(axis.max).toBe(2 * MB);
        expect(axis.interval).toBe(MB);
    });

    it('rounds the padded window of a flat byte series', () => {
        // A flat plain line pads to [90, 110] bytes.
        const flat = buildYAxis(
            [[100, 100]], false, false, 'bytes',
        ) as unknown as YAxisOpts;
        expect(flat.min).toBe(90);
        expect(flat.max).toBe(110);
        expect(flat.interval).toBe(5);

        // A flat zero-anchored GiB pads to [0, 1.1 GiB].
        const anchored = buildYAxis(
            [[GB, GB]], false, true, 'bytes',
        ) as unknown as YAxisOpts;
        expect(anchored.min).toBe(0);
        expect(anchored.max).toBe(1.25 * GB);
        expect(anchored.interval).toBe(0.25 * GB);
    });

    it('ranges a stacked byte axis over the stack total', () => {
        const axis = buildYAxis(
            [[1 * GB, 1 * GB], [1 * GB, 2 * GB]], true, true, 'bytes',
        ) as unknown as YAxisOpts;
        expect(axis.min).toBe(0);
        expect(axis.max).toBe(3 * GB);
        expect(axis.interval).toBe(GB);
    });
});
