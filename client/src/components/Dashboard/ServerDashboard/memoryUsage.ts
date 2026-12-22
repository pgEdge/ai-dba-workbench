/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

import type { MetricDataPoint, MetricSeries } from '../types';

/**
 * Replace the used_memory series with memory that is actually in use.
 *
 * system_stats reports used_memory on Linux as MemTotal - MemFree, which
 * counts reclaimable page cache as used (issue #997). Each bucket that
 * has total_memory and a real reading of the collector's available_memory
 * estimate (free plus cache) therefore takes total less available; any
 * other bucket keeps the reported used_memory. The result is clamped to
 * [0, total_memory]. The alerter's pg_sys_memory_info.used_percent and
 * the server information API use the same rule. Buckets are matched by
 * time.
 *
 * On Windows free_memory is already the available figure (it includes
 * the standby list) and cache_total overlaps it, so the stored estimate
 * double-counts. A bucket with a total_page_file reading, which only
 * Windows reports, takes free_memory as available instead, and the
 * available_memory series is rewritten to match so that the figure shown
 * beside the percentage agrees with it.
 *
 * The metrics API carries a gauge's last value into an empty bucket and
 * marks it filled, so a carried available_memory may come from an earlier
 * bucket than used_memory does. A carried estimate is therefore never
 * subtracted: a bucket whose used_memory is real keeps it, and a bucket
 * where both are carried repeats the previous bucket's result, so a
 * sample without an estimate is never masked by an older one.
 *
 * Data lacking any of used_memory, total_memory or available_memory is
 * returned unchanged.
 */
export const withMemoryInUse = (
    data: MetricSeries[] | null,
): MetricSeries[] | null => {
    if (!data) { return data; }
    const byMetric = new Map(data.map(s => [s.metric, s]));
    const used = byMetric.get('used_memory');
    const total = byMetric.get('total_memory');
    const available = byMetric.get('available_memory');
    if (!used || !total || !available) { return data; }

    const pointsAt = (metric: string) => new Map(
        (byMetric.get(metric)?.data ?? []).map(p => [p.time, p] as const)
    );
    const totalAt = new Map(total.data.map(p => [p.time, p.value]));
    const freeAt = pointsAt('free_memory');
    const pageFileAt = pointsAt('total_page_file');

    const effectiveAvailable: MetricDataPoint[] = available.data.map(
        point => {
            const pageFile = pageFileAt.get(point.time)?.value ?? null;
            const free = freeAt.get(point.time);
            return pageFile !== null && free ? free : point;
        }
    );
    const availableAt = new Map(
        effectiveAvailable.map(p => [p.time, p] as const)
    );

    const clamp = (value: number | null, totalValue: number | null) => (
        value === null || totalValue === null
            ? value
            : Math.min(Math.max(value, 0), totalValue)
    );

    let previous: MetricDataPoint | undefined;
    const derived: MetricDataPoint[] = used.data.map(point => {
        const totalValue = totalAt.get(point.time) ?? null;
        const availablePoint = availableAt.get(point.time);
        const availableValue = availablePoint?.value ?? null;
        let inUse = point;
        if (totalValue !== null && availableValue !== null) {
            if (!availablePoint?.filled) {
                inUse = { time: point.time, value: totalValue - availableValue };
            } else if (point.filled && previous) {
                inUse = { time: point.time, value: previous.value, filled: true };
            }
        }
        const value = clamp(inUse.value, totalValue);
        if (value !== inUse.value) { inUse = { ...inUse, value }; }
        previous = inUse;
        return inUse;
    });

    return data.map(s => {
        if (s === used) { return { ...used, data: derived }; }
        if (s === available) {
            return { ...available, data: effectiveAvailable };
        }
        return s;
    });
};
