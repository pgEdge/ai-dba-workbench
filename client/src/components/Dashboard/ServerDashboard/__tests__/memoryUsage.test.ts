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
import type { MetricSeries } from '../../types';
import { withMemoryInUse } from '../memoryUsage';

const T0 = '2024-01-01T00:00:00Z';
const T1 = '2024-01-01T00:01:00Z';
const T2 = '2024-01-01T00:02:00Z';

const series = (
    metric: string,
    values: (number | null)[],
    filled: boolean[] = [],
): MetricSeries => ({
    name: metric,
    metric,
    data: [T0, T1, T2].map((time, i) => (
        filled[i] ? { time, value: values[i], filled: true }
            : { time, value: values[i] }
    )),
});

const usedValues = (data: MetricSeries[] | null): (number | null)[] =>
    data?.find(s => s.metric === 'used_memory')?.data.map(p => p.value)
        ?? [];

describe('withMemoryInUse', () => {
    it('takes total less available, keeping used_memory where either is null', () => {
        const data = [
            series('used_memory', [95, 96, 97]),
            series('total_memory', [100, null, 100]),
            series('available_memory', [80, 70, null]),
            series('free_memory', [5, 4, 3]),
        ];

        const result = withMemoryInUse(data);

        expect(usedValues(result)).toEqual([20, 96, 97]);
        // Other series pass through untouched.
        expect(result?.[3]).toBe(data[3]);
        // The input is not mutated.
        expect(usedValues(data)).toEqual([95, 96, 97]);
    });

    it('marks a derived bucket filled when the available reading was carried forward', () => {
        const result = withMemoryInUse([
            series('used_memory', [95, 95, 95]),
            series('total_memory', [100, 100, 100]),
            series('available_memory', [80, 80, 80], [false, true, false]),
        ]);

        const used = result?.find(s => s.metric === 'used_memory');
        expect(used?.data.map(p => p.filled ?? false))
            .toEqual([false, true, false]);
    });

    it.each([
        ['no data', null],
        ['no available_memory series', [
            series('used_memory', [95, 96, 97]),
            series('total_memory', [100, 100, 100]),
        ]],
        ['no total_memory series', [
            series('used_memory', [95, 96, 97]),
            series('available_memory', [80, 80, 80]),
        ]],
        ['no used_memory series', [
            series('total_memory', [100, 100, 100]),
            series('available_memory', [80, 80, 80]),
        ]],
    ])('returns the data unchanged with %s', (_label, data) => {
        expect(withMemoryInUse(data)).toBe(data);
    });
});
