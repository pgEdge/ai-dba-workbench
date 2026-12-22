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

    it('keeps a real used_memory reading over a carried-forward available reading', () => {
        // T1's sample had no available_memory, so the API carried T0's
        // estimate forward; it must not mask T1's own used_memory.
        const result = withMemoryInUse([
            series('used_memory', [95, 95, 95]),
            series('total_memory', [100, 100, 100]),
            series('available_memory', [80, 80, 70], [false, true, false]),
        ]);

        const used = result?.find(s => s.metric === 'used_memory');
        expect(used?.data.map(p => p.value)).toEqual([20, 95, 30]);
        expect(used?.data.map(p => p.filled ?? false))
            .toEqual([false, false, false]);
    });

    it('repeats the previous result when both readings were carried forward', () => {
        // T1 had a sample without an estimate; T2 had no sample at all, so
        // used_memory carries T1's value and available_memory T0's.
        const result = withMemoryInUse([
            series('used_memory', [90, 95, 95], [false, false, true]),
            series('total_memory', [100, 100, 100], [false, false, true]),
            series('available_memory', [80, 80, 80], [false, true, true]),
        ]);

        const used = result?.find(s => s.metric === 'used_memory');
        expect(used?.data.map(p => p.value)).toEqual([20, 95, 95]);
        expect(used?.data.map(p => p.filled ?? false))
            .toEqual([false, false, true]);
    });

    it('keeps used_memory when the first bucket holds only carried readings', () => {
        const result = withMemoryInUse([
            series('used_memory', [95, 96, 97], [true, false, false]),
            series('total_memory', [100, 100, 100]),
            series('available_memory', [80, 70, 60], [true, false, false]),
        ]);

        expect(usedValues(result)).toEqual([95, 30, 40]);
    });

    it('takes free_memory as available where total_page_file marks a Windows host', () => {
        // Reviewer's 32 GiB Windows example, in GiB: AvailPhys 22 including
        // the standby list, SystemCache 19, so the stored estimate is 41.
        // T2 has no page-file reading, so it is treated as Linux.
        const data = [
            series('used_memory', [10, 10, 10]),
            series('total_memory', [32, 32, 32]),
            series('free_memory', [22, 22, 22], [false, true, false]),
            series('available_memory', [41, 41, 30]),
            series('total_page_file', [48, 48, null]),
        ];

        const result = withMemoryInUse(data);

        // T1's free_memory was carried forward, so its real used_memory
        // is kept rather than a carried estimate being subtracted.
        expect(usedValues(result)).toEqual([10, 10, 2]);
        const available = result?.find(s => s.metric === 'available_memory');
        expect(available?.data.map(p => p.value)).toEqual([22, 22, 30]);
        expect(available?.data.map(p => p.filled ?? false))
            .toEqual([false, true, false]);
        // The input is not mutated.
        expect(data[3].data.map(p => p.value)).toEqual([41, 41, 30]);
    });

    it('clamps memory in use to the range [0, total_memory]', () => {
        const result = withMemoryInUse([
            series('used_memory', [50, 150, null]),
            series('total_memory', [100, 100, 100]),
            series('available_memory', [120, null, null]),
        ]);

        expect(usedValues(result)).toEqual([0, 100, null]);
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
