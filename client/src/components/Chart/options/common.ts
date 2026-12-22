/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

import { formatBytes } from '../../../utils/formatters';
import type { ChartValueUnit } from '../types';

const MONTHS_SHORT = [
    'Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun',
    'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec',
];

const MS_PER_DAY = 86_400_000;

function pad2(n: number): string {
    return n < 10 ? `0${n}` : String(n);
}

/**
 * Formats a Date as a short time string "HH:mm".
 */
function formatTime(d: Date): string {
    return `${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
}

/**
 * Formats a Date as "MMM d HH:mm" (e.g. "Jan 5 14:30").
 */
function formatDateTimeShort(d: Date): string {
    return MONTHS_SHORT[d.getMonth()] + ' ' + d.getDate()
        + ' ' + formatTime(d);
}

/**
 * Formats a Date as "MMM d" (e.g. "Jan 5").
 */
function formatDateOnly(d: Date): string {
    return `${MONTHS_SHORT[d.getMonth()]} ${d.getDate()}`;
}

/**
 * Formats a Date as a full readable string for tooltips,
 * e.g. "Jan 5, 2025 14:30:05".
 */
function formatDateTimeFull(d: Date): string {
    return MONTHS_SHORT[d.getMonth()] + ' ' + d.getDate()
        + ', ' + d.getFullYear()
        + ' ' + pad2(d.getHours())
        + ':' + pad2(d.getMinutes())
        + ':' + pad2(d.getSeconds());
}

/**
 * Matches an ISO 8601 date or date-time: the format of every timestamp
 * category the client builds (`toISOString`) or receives from the
 * server (RFC 3339). Anything else is a plain label. `Date` parsing on
 * its own is far too lenient for that test, since V8 reads server
 * names such as "pg-1" or "replica-12" as dates in 2001.
 */
const ISO_TIMESTAMP_RE =
    /^\d{4}-\d{2}-\d{2}(?:[T ]\d{2}:\d{2}(?::\d{2}(?:\.\d+)?)?(?:Z|[+-]\d{2}(?::?\d{2})?)?)?$/i;

/**
 * Parses a category as a timestamp, returning null for anything that
 * is not an ISO 8601 date or date-time. The calendar date is checked
 * first, because V8 rolls an impossible day over into the next month
 * (`2026-02-30` becomes 2 March) rather than rejecting it.
 */
function parseTimestamp(value: string): Date | null {
    if (!ISO_TIMESTAMP_RE.test(value)) {return null;}
    const year = Number(value.slice(0, 4));
    const month = Number(value.slice(5, 7));
    const day = Number(value.slice(8, 10));
    const daysInMonth = new Date(Date.UTC(year, month, 0)).getUTCDate();
    if (month < 1 || month > 12 || day < 1 || day > daysInMonth) {
        return null;
    }
    const d = new Date(value);
    return Number.isNaN(d.getTime()) ? null : d;
}

/**
 * True when every category is a timestamp, so the axis is a time
 * series rather than a set of named items such as servers. An empty
 * list counts as a time series, which keeps the axis that every chart
 * without categories has always drawn.
 */
export function isTimeCategories(categories?: string[]): boolean {
    return (categories ?? []).every(c => parseTimestamp(c) !== null);
}

/**
 * Detects the time span of the categories array and returns an
 * appropriate formatter for axis labels.
 */
function buildTimeLabelFormatter(
    categories: string[],
): (value: string) => string {
    let spanMs = 0;
    if (categories.length >= 2) {
        const first = parseTimestamp(categories[0]);
        const last = parseTimestamp(categories[categories.length - 1]);
        if (first && last) {
            spanMs = Math.abs(last.getTime() - first.getTime());
        }
    }

    return (value: string) => {
        const d = parseTimestamp(value);
        if (!d) {return value;}

        if (spanMs < MS_PER_DAY) {
            return formatTime(d);
        }
        if (spanMs <= 7 * MS_PER_DAY) {
            return formatDateTimeShort(d);
        }
        return formatDateOnly(d);
    };
}

/**
 * SI-style abbreviations, largest first, applied to values whose
 * magnitude reaches the threshold.
 */
const SI_SCALES: readonly [number, string][] = [
    [1e9, 'B'],
    [1e6, 'M'],
    [1e3, 'K'],
];

/**
 * Splits a value into its SI-scaled magnitude and suffix, so 1250 is
 * returned as 1.25 with the suffix "K".
 */
function scaleValue(value: number): { scaled: number; suffix: string } {
    const abs = Math.abs(value);
    for (const [threshold, suffix] of SI_SCALES) {
        if (abs >= threshold) {
            return { scaled: value / threshold, suffix };
        }
    }
    return { scaled: value, suffix: '' };
}

/**
 * Number formats for chart values. They are pinned to en-US without
 * grouping so the output matches the previous fixed-point formatting
 * (a "." decimal separator and no thousands separator) whatever the
 * browser locale, and none of them ever produces exponent notation.
 *
 * Axis ticks are already rounded to the step ECharts chose, so they
 * keep every significant digit bar floating-point noise
 * (0.30000000000000004 shows as 0.3). Tooltip values are raw samples,
 * so they are shown to two decimal places, or three significant
 * figures when they are smaller than one, so that 0.04 stays 0.04.
 */
const AXIS_FORMAT = new Intl.NumberFormat('en-US', {
    maximumSignificantDigits: 12,
    useGrouping: false,
});
const TOOLTIP_FORMAT = new Intl.NumberFormat('en-US', {
    maximumFractionDigits: 2,
    useGrouping: false,
});
const TOOLTIP_SMALL_FORMAT = new Intl.NumberFormat('en-US', {
    maximumSignificantDigits: 3,
    useGrouping: false,
});

/**
 * Applies a number format, folding the negative zero that rounding a
 * small negative value produces ("-0") back to "0".
 */
function applyFormat(format: Intl.NumberFormat, value: number): string {
    const text = format.format(value);
    return text === '-0' ? '0' : text;
}

/**
 * Byte units, in the same 1024-based steps as `formatBytes`, so that a
 * byte-valued chart and the KPI tile beside it name the same quantity
 * the same way.
 */
const BYTE_UNITS = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'] as const;
const BYTE_BASE = 1024;

/** Suffix appended to a byte rate, matching the tiles' '/s'. */
const PER_SECOND_SUFFIX = '/s';

/** True when the unit is a byte count or a byte rate. */
function isByteUnit(unit?: ChartValueUnit): boolean {
    return unit === 'bytes' || unit === 'bytesPerSecond';
}

/**
 * Index into `BYTE_UNITS` of the largest unit no bigger than the
 * magnitude, found by multiplication rather than a logarithm so that
 * an exact power of 1024 is never misplaced by rounding.
 */
function byteUnitIndex(magnitude: number): number {
    let index = 0;
    while (index < BYTE_UNITS.length - 1
        && magnitude >= BYTE_BASE ** (index + 1)) {
        index++;
    }
    return index;
}

/**
 * Formats a y-axis tick value with SI-style abbreviations, or with
 * 1024-based byte units for a byte-valued chart. Every digit of the
 * tick is kept, so ticks at a fine step (0.15, 0.2, 0.25 or 1.2K,
 * 1.25K) stay distinct rather than rounding to repeats. A byte axis
 * passes `byteIndex`, the unit its range was chosen in, so that every
 * tick reads in that one unit (0.2 GB to 1 GB, not 204.8 MB to 1 GB);
 * without it each tick picks its own unit.
 */
function formatAxisValue(
    value: number,
    unit?: ChartValueUnit,
    byteIndex?: number,
): string {
    if (isByteUnit(unit)) {
        const index = byteIndex ?? byteUnitIndex(Math.abs(value));
        const scaled = value / BYTE_BASE ** index;
        const rate = unit === 'bytesPerSecond' ? PER_SECOND_SUFFIX : '';
        return `${applyFormat(AXIS_FORMAT, scaled)} ${BYTE_UNITS[index]}${rate}`;
    }
    const { scaled, suffix } = scaleValue(value);
    return applyFormat(AXIS_FORMAT, scaled) + suffix;
}

/**
 * Formats a sampled value for the tooltip with SI-style abbreviations,
 * at a precision that keeps small values readable. A byte-valued chart
 * uses `formatBytes` itself, so its tooltip reads exactly as the tile,
 * except that a nonzero value below one byte (a quiet byte rate), which
 * `formatBytes` rounds to '0 B', keeps three significant figures so
 * that it never reads as zero.
 */
function formatTooltipValue(value: number, unit?: ChartValueUnit): string {
    if (isByteUnit(unit)) {
        const rate = unit === 'bytesPerSecond' ? PER_SECOND_SUFFIX : '';
        const text = value !== 0 && Math.abs(value) < 1
            ? `${applyFormat(TOOLTIP_SMALL_FORMAT, value)} B`
            : formatBytes(value);
        return text + rate;
    }
    const { scaled, suffix } = scaleValue(value);
    const format = Math.abs(scaled) < 1
        ? TOOLTIP_SMALL_FORMAT
        : TOOLTIP_FORMAT;
    return applyFormat(format, scaled) + suffix;
}

/** Number of intervals a byte axis aims to divide its range into. */
const BYTE_AXIS_TARGET_INTERVALS = 5;

/**
 * Rounds a raw tick step up to 1, 2, 2.5 or 5 times a power of ten,
 * the steps ECharts itself picks for a value axis.
 */
function niceStep(raw: number): number {
    const base = 10 ** Math.floor(Math.log10(raw));
    const fraction = raw / base;
    let nice = 10;
    if (fraction <= 1) {nice = 1;}
    else if (fraction <= 2) {nice = 2;}
    else if (fraction <= 2.5) {nice = 2.5;}
    else if (fraction <= 5) {nice = 5;}
    return nice * base;
}

/**
 * Chooses a byte axis range and tick interval that are round in
 * 1024-based units. ECharts picks round decimal ticks (5,000,000,000),
 * which in gigabytes are 4.6566... GB; stepping in whole fractions of
 * the axis's largest byte unit gives ticks such as 0.5 GB and 1 GB
 * instead. `low` must be below `high`.
 */
function byteAxisRange(
    low: number,
    high: number,
): { min: number; max: number; interval: number; unitIndex: number } {
    const unitIndex = byteUnitIndex(Math.max(Math.abs(low), Math.abs(high)));
    const unit = BYTE_BASE ** unitIndex;
    const interval = niceStep(
        (high - low) / unit / BYTE_AXIS_TARGET_INTERVALS,
    ) * unit;
    return {
        min: Math.floor(low / interval) * interval,
        max: Math.ceil(high / interval) * interval,
        interval,
        unitIndex,
    };
}

interface TooltipParam {
    axisValue: string;
    marker: string;
    seriesName: string;
    value: number | null | undefined;
    /** Index of the series in the chart's options. */
    seriesIndex?: number;
    /**
     * The raw data item. A carried-forward point is an object rather
     * than a bare number, so the tooltip can say the value was not
     * observed in that bucket.
     */
    data?: unknown;
}

/**
 * Text shown in the tooltip for a bucket that carries no value: the
 * server emits `null` for a collector gap, a counter reset or a rate it
 * cannot derive, and ECharts hands the formatter that null (or nothing
 * at all for a `'-'` placeholder).
 */
const NO_VALUE_LABEL = 'no data';

/**
 * Suffix shown in the tooltip for a bucket whose value is the last
 * observation carried forward rather than a sample collected in that
 * bucket. Carried-forward stretches are also drawn with hollow markers
 * and a shaded band, so the distinction never rests on colour alone.
 */
const CARRIED_FORWARD_LABEL = ' (carried forward)';

/** True when an ECharts data item is a carried-forward point. */
function isCarriedForward(item: unknown): boolean {
    return typeof item === 'object' && item !== null
        && (item as { filled?: unknown }).filled === true;
}

/**
 * Type guard for a usable data point value. Null marks a bucket with
 * no value (the server emits it for a collector gap, a counter reset or
 * a rate it cannot derive) and is drawn as a gap; undefined entries
 * from ragged series and non-finite numbers are skipped the same way,
 * both in the tooltip and when sizing the y-axis.
 */
function isFiniteNumber(value: unknown): value is number {
    return typeof value === 'number' && Number.isFinite(value);
}

/**
 * Builds the axis tooltip. Each value is formatted in `valueUnit`, or,
 * for a chart whose series measure different things, in the unit
 * `seriesUnits` gives for that series' index.
 */
export function buildTooltip(
    show: boolean,
    valueUnit?: ChartValueUnit,
    seriesUnits?: (ChartValueUnit | undefined)[],
): object {
    return {
        show,
        trigger: 'axis',
        confine: false,
        appendToBody: true,
        formatter: (params: TooltipParam | TooltipParam[]) => {
            const list = Array.isArray(params) ? params : [params];
            if (list.length === 0) {return '';}

            const d = parseTimestamp(list[0].axisValue);
            const header = d ? formatDateTimeFull(d) : list[0].axisValue;

            const lines = list.map((p) => {
                let val: string;
                if (p.value === null || p.value === undefined) {
                    val = NO_VALUE_LABEL;
                } else if (typeof p.value === 'number') {
                    // NaN and +/-Infinity carry no reading either.
                    val = isFiniteNumber(p.value)
                        ? formatTooltipValue(
                            p.value,
                            seriesUnits?.[p.seriesIndex ?? -1] ?? valueUnit,
                        )
                        : NO_VALUE_LABEL;
                } else {
                    val = String(p.value);
                }
                const note = val !== NO_VALUE_LABEL && isCarriedForward(p.data)
                    ? CARRIED_FORWARD_LABEL
                    : '';
                return `${p.marker} ${p.seriesName}: ${val}${note}`;
            });

            return '<strong>' + header + '</strong><br/>'
                + lines.join('<br/>');
        },
    };
}

export function buildLegend(show: boolean): object {
    return {
        show,
        bottom: 0,
    };
}

export function buildGrid(): object {
    return {
        left: '3%',
        right: '4%',
        bottom: '15%',
        top: '10%',
        containLabel: true,
    };
}

/**
 * Builds the grid for a chart whose category axis labels named items
 * (`buildLabelAxis`). `containLabel` only estimates the label size from
 * sample labels and lets the first of a set of long rotated labels run
 * off the left edge of the chart, so this grid uses ECharts' exact
 * label bounds (`outerBoundsContain: 'axisLabel'`) instead.
 */
export function buildLabelGrid(): object {
    return {
        left: '3%',
        right: '4%',
        bottom: '15%',
        top: '10%',
        outerBoundsMode: 'same',
        outerBoundsContain: 'axisLabel',
    };
}

export function buildXAxis(categories?: string[]): object {
    const cats = categories ?? [];
    const formatter = buildTimeLabelFormatter(cats);

    return {
        type: 'category',
        data: cats,
        boundaryGap: true,
        axisLabel: {
            formatter,
            hideOverlap: true,
        },
    };
}

/**
 * Most characters, ellipsis included, that a named category label
 * keeps. At the 14px axis font (`CHART_AXIS_LABEL_FONTSIZE`) 13
 * lowercase characters in Inter take about 100px, and 13 upper-case
 * ones about 120px. This budget is the only limit on a label: the axis
 * sets no ECharts `width` or `overflow`, because ECharts truncates at
 * the end, which would cut the distinguishing tail off again.
 */
const LABEL_MAX_CHARS = 13;

/**
 * Shortens a name to at most `maxChars` characters by replacing its
 * middle with an ellipsis, keeping the first `head` characters and as
 * many of the last as the budget allows. `head` defaults to half of
 * what is kept, so names sharing a long prefix (`production-db-node-1`,
 * `production-db-node-2`) stay distinct (`produc…node-1`,
 * `produc…node-2`). A name that already fits is returned unchanged.
 * Characters are counted by code point, so a surrogate pair is never
 * split.
 */
export function middleEllipsis(
    name: string,
    maxChars: number = LABEL_MAX_CHARS,
    head?: number,
): string {
    const chars = Array.from(name);
    if (chars.length <= maxChars) {
        return name;
    }
    if (maxChars < 2) {
        return '\u2026';
    }
    const keep = maxChars - 1;
    const start = Math.min(Math.max(head ?? Math.floor(keep / 2), 0), keep);
    const tail = keep - start;
    return chars.slice(0, start).join('') + '\u2026'
        + chars.slice(chars.length - tail).join('');
}

/**
 * Shortens every name of an axis with `middleEllipsis`, using one split
 * point for all of them. The even split is tried first; if it gives two
 * different names the same label (`cluster-a-node-01` and
 * `cluster-b-node-01` both become `cluste…ode-01`), the split nearest
 * to it that keeps every label distinct is used instead
 * (`cluster-a…-01`, `cluster-b…-01`). When no split separates them all,
 * the even split is kept and the tooltip tells the names apart.
 */
export function shortenLabels(
    names: string[],
    maxChars: number = LABEL_MAX_CHARS,
): Map<string, string> {
    const unique = Array.from(new Set(names));
    const keep = Math.max(maxChars - 1, 0);
    const even = Math.floor(keep / 2);
    const label = (head: number) => new Map(
        unique.map((n) => [n, middleEllipsis(n, maxChars, head)]),
    );
    for (let offset = 0; offset <= keep; offset++) {
        for (const head of offset === 0 ? [even] : [even + offset, even - offset]) {
            if (head < 0 || head > keep) {
                continue;
            }
            const labels = label(head);
            if (new Set(labels.values()).size === unique.length) {
                return labels;
            }
        }
    }
    return label(even);
}

/**
 * Number of named categories above which a horizontal axis rotates its
 * labels so that each can still be shown.
 */
const LABEL_ROTATE_THRESHOLD = 3;

/** Rotation, in degrees, of crowded named category labels. */
const LABEL_ROTATION = 30;

/**
 * Builds a category axis for named items, such as the servers of a
 * comparative bar chart. Unlike the time-series axis from `buildXAxis`,
 * which thins its labels to the ones that fit, every item is labelled
 * (`interval: 0`): long names are shortened in the middle
 * (`shortenLabels`) so that distinct names keep distinct labels, whilst
 * the tooltip shows the full name, and when there are more than a few
 * items on a horizontal axis the labels are rotated so that they do
 * not collide. A vertical axis (a horizontal bar chart) stacks its
 * labels, so it shortens them but never rotates them.
 */
export function buildLabelAxis(
    categories?: string[],
    vertical?: boolean,
): object {
    const cats = categories ?? [];
    const rotate = !vertical && cats.length > LABEL_ROTATE_THRESHOLD
        ? LABEL_ROTATION
        : 0;
    const labels = shortenLabels(cats);

    return {
        type: 'category',
        data: cats,
        boundaryGap: true,
        axisTick: { alignWithLabel: true },
        axisLabel: {
            interval: 0,
            hideOverlap: false,
            rotate,
            formatter: (value: string) =>
                labels.get(value) ?? middleEllipsis(value),
        },
    };
}

/**
 * Builds the numeric value axis. When `seriesData` is supplied the
 * range of the data is inspected; if every finite point shares the
 * same value the axis would otherwise collapse to a zero-height range
 * (`min === max`), leaving ECharts nothing to interpolate against so
 * the line/area renders as blank. In that degenerate case a synthetic
 * range is padded around the flat value so the series stays visible.
 * For any non-degenerate range no `min`/`max` is emitted, so ECharts
 * auto-scaling is preserved exactly as before.
 *
 * The shape of that synthetic degenerate range depends on whether the
 * chart is `zeroAnchored`. A chart is zero-anchored when its marks fill
 * from the `y = 0` baseline: bars always grow from zero, and lines do so
 * when they are stacked or carry an area fill. ECharts clips series to
 * the axis extent, so for a zero-anchored chart the padded range must
 * still include zero (a flat +100 pads to `[0, 110]`, a flat -100 to
 * `[-110, 0]`, and a flat 0 to `[-1, 1]`); otherwise the fill or bar
 * would be lopped off at the baseline. For a plain line (no fill, no
 * stack) the range stays a tight window centred on the flat value
 * (a flat 100 pads to `[90, 110]`), which keeps a bare line visible
 * without wasting vertical space down to an irrelevant zero baseline.
 *
 * When `stacked` is true the series are drawn on top of one another,
 * so the rendered height at each x-index is the cumulative total across
 * all series at that index rather than any single raw value. ECharts
 * stacks positive values upward from the zero baseline and negative
 * values downward from that same baseline, so the two signs do not net
 * against one another. The per-index positive and negative totals are
 * therefore accumulated separately: the positive total is the top of
 * the rendered stack and the negative total is the bottom. A sign that
 * never appears anywhere in the data is not folded into the observed
 * range, so a single-sign stacked chart (e.g. one series flat at 100)
 * still pads tightly around its real total rather than being anchored
 * to a spurious zero baseline. A mixed-sign stacked chart (e.g. one
 * series flat at +100 and another at -100) is bounded by both the
 * positive and negative totals, preserving its true ~200-unit span
 * instead of collapsing to a tiny window around a netted zero.
 *
 * A `valueUnit` of 'bytes' or 'bytesPerSecond' labels ticks in
 * 1024-based byte units (KB, MB, GB) rather than K, M and B, and, when
 * there is data, sets the axis `min`, `max` and `interval` so the
 * ticks fall on round values in one of those units, which every tick
 * label then uses.
 *
 * The returned axis always carries `min` and `max` keys, and a byte
 * axis an `interval` key, left undefined when not fixed. ECharts merges
 * each update into the previous option, so an absent key would keep a
 * range fixed by an earlier update, for example before a series was
 * hidden from the legend; an explicit undefined returns it to automatic.
 */
export function buildYAxis(
    seriesData?: (number | null)[][],
    stacked?: boolean,
    zeroAnchored?: boolean,
    valueUnit?: ChartValueUnit,
): object {
    // The byte unit the axis range is chosen in, once there is one.
    let byteIndex: number | undefined;
    const axis: {
        type: string;
        axisLabel: { formatter: (value: number) => string };
        min: number | undefined;
        max: number | undefined;
        interval?: number;
    } = {
        type: 'value',
        axisLabel: {
            formatter: (value: number) =>
                formatAxisValue(value, valueUnit, byteIndex),
        },
        min: undefined,
        max: undefined,
        ...(isByteUnit(valueUnit) ? { interval: undefined } : {}),
    };

    let min = Infinity;
    let max = -Infinity;
    let hasValue = false;
    const observe = (value: number) => {
        hasValue = true;
        if (value < min) {min = value;}
        if (value > max) {max = value;}
    };

    const series = seriesData ?? [];
    if (stacked) {
        // Stacked series render as a cumulative total at each x-index.
        // ECharts stacks positive values upward and negative values
        // downward from a shared zero baseline, so the two signs are
        // accumulated separately: the positive total is the top of the
        // stack and the negative total is the bottom. A first pass
        // records the longest series and whether either sign occurs
        // anywhere; a sign that never appears is not folded into the
        // observed range, keeping single-sign stacks padded tightly
        // around their real total rather than anchored to a spurious
        // zero baseline.
        let maxLen = 0;
        let hasPositive = false;
        let hasNegative = false;
        for (const s of series) {
            if (s.length > maxLen) {maxLen = s.length;}
            for (const value of s) {
                if (!isFiniteNumber(value)) {continue;}
                if (value > 0) {hasPositive = true;}
                else if (value < 0) {hasNegative = true;}
            }
        }
        for (let i = 0; i < maxLen; i++) {
            let posSum = 0;
            let negSum = 0;
            let finiteAtIndex = false;
            for (const s of series) {
                const value = s[i];
                if (!isFiniteNumber(value)) {continue;}
                finiteAtIndex = true;
                if (value > 0) {posSum += value;}
                else if (value < 0) {negSum += value;}
            }
            if (!finiteAtIndex) {continue;}
            // Observe each sign's total only when that sign is present
            // somewhere in the data. When neither sign occurs the index
            // holds only finite zeros, so observe the flat zero baseline
            // so an all-zero stacked series still pads to a visible range.
            if (hasPositive) {observe(posSum);}
            if (hasNegative) {observe(negSum);}
            if (!hasPositive && !hasNegative) {observe(0);}
        }
    } else {
        for (const s of series) {
            for (const value of s) {
                if (!isFiniteNumber(value)) {continue;}
                observe(value);
            }
        }
    }

    if (hasValue && min === max) {
        const flat = min;
        const padding = flat === 0 ? 1 : Math.abs(flat) * 0.1;
        if (zeroAnchored) {
            // The chart's marks fill from the zero baseline, so the
            // padded range must span zero to avoid clipping the fill or
            // bar at that baseline. A flat zero is the baseline itself:
            // there is nothing below it to show, and a count or rate
            // that cannot be negative (an all-zero bar chart of
            // checkpoints, say) must not draw an axis running to -1, so
            // it pads upward only.
            axis.min = flat === 0 ? 0 : Math.min(0, flat - padding);
            axis.max = Math.max(0, flat + padding);
        } else {
            // A plain line has no baseline fill, so a tight window
            // centred on the flat value keeps it visible.
            axis.min = flat - padding;
            axis.max = flat + padding;
        }
    }

    if (hasValue && isByteUnit(valueUnit)) {
        // The range ECharts would choose: the padded window for a flat
        // series, otherwise the data extended to zero, since the axis
        // is not in `scale` mode and so always includes the baseline.
        // Either way the window is never empty: a flat series is
        // padded above.
        const range = byteAxisRange(
            axis.min ?? Math.min(0, min),
            axis.max ?? Math.max(0, max),
        );
        axis.min = range.min;
        axis.max = range.max;
        axis.interval = range.interval;
        byteIndex = range.unitIndex;
    }

    return axis;
}

export function buildDataZoom(enabled: boolean): object[] {
    return [
        {
            type: 'slider',
            show: enabled,
            start: 0,
            end: 100,
        },
    ];
}

/**
 * One ECharts data item. A carried-forward point is emitted as an
 * object so that it can carry the `filled` flag (read back by the
 * tooltip formatter) alongside a hollow marker that distinguishes it
 * from an observed sample by shape rather than by colour.
 */
export type SeriesDataItem = number | null | {
    value: number | null;
    filled: true;
    symbol: string;
    symbolSize: number;
    itemStyle: { opacity: number };
};

/**
 * Build a series' ECharts data from its values and, where the source
 * reports them, its carried-forward flags. Observed points stay bare
 * numbers (or nulls, which ECharts draws as gaps), so a chart with no
 * notion of carried-forward data is unchanged.
 */
export function buildSeriesData(
    values: (number | null)[],
    filled?: boolean[],
): SeriesDataItem[] {
    if (!filled) {return values;}

    return values.map((value, i) => {
        if (!filled[i] || value === null) {return value;}
        return {
            value,
            filled: true as const,
            symbol: 'emptyCircle',
            symbolSize: 6,
            itemStyle: { opacity: 0.55 },
        };
    });
}

interface MarkAreaBound {
    xAxis: string;
}

/**
 * Build the shaded bands that mark stretches of carried-forward data.
 *
 * The flags of every series are unioned, because all series in a
 * metrics response share one set of buckets and overlapping bands would
 * otherwise compound into an arbitrary shade. Returns undefined when
 * nothing was carried forward, which leaves the option untouched.
 */
export function buildFilledMarkArea(
    categories: string[] | undefined,
    series: { filled?: boolean[] }[],
): object | undefined {
    const cats = categories ?? [];
    if (cats.length === 0) {return undefined;}

    const anyFilled = cats.map((_, i) =>
        series.some(s => s.filled?.[i] === true));
    if (!anyFilled.some(Boolean)) {return undefined;}

    const bands: [MarkAreaBound, MarkAreaBound][] = [];
    let runStart = -1;
    for (let i = 0; i <= anyFilled.length; i++) {
        if (i < anyFilled.length && anyFilled[i]) {
            if (runStart < 0) {runStart = i;}
            continue;
        }
        if (runStart >= 0) {
            bands.push([
                { xAxis: cats[runStart] },
                { xAxis: cats[i - 1] },
            ]);
            runStart = -1;
        }
    }

    return {
        silent: true,
        itemStyle: { color: 'rgba(128, 128, 128, 0.14)' },
        data: bands,
    };
}
