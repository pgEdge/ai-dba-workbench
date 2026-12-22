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
 * has both total_memory and the collector's available_memory estimate
 * (free plus cache) therefore takes total less available; any other
 * bucket keeps the reported used_memory. The alerter's
 * pg_sys_memory_info.used_percent and the server information API use
 * the same rule. Buckets are matched by time.
 *
 * Data lacking any of the three series is returned unchanged.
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

    const totalAt = new Map(total.data.map(p => [p.time, p.value]));
    const availableAt = new Map(
        available.data.map(p => [p.time, p] as const)
    );
    const derived: MetricDataPoint[] = used.data.map(point => {
        const totalValue = totalAt.get(point.time) ?? null;
        const availablePoint = availableAt.get(point.time);
        const availableValue = availablePoint?.value ?? null;
        if (totalValue !== null && availableValue !== null) {
            const inUse: MetricDataPoint = {
                time: point.time,
                value: totalValue - availableValue,
            };
            if (availablePoint?.filled) { inUse.filled = true; }
            return inUse;
        }
        return point;
    });

    return data.map(s => (s === used ? { ...used, data: derived } : s));
};
