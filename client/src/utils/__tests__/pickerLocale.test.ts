/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

import { describe, it, expect, vi, afterEach } from 'vitest';
import dayjs from 'dayjs';
import { getPickerDateTimeFormat } from '../pickerLocale';

describe('getPickerDateTimeFormat', () => {
    afterEach(() => {
        vi.restoreAllMocks();
    });

    it.each([
        ['en-US', 'MM/DD/YYYY, hh:mm A', true],
        ['en-GB', 'DD/MM/YYYY, HH:mm', false],
        ['de-DE', 'DD.MM.YYYY, HH:mm', false],
        ['ja-JP', 'YYYY/MM/DD HH:mm', false],
        ['en-GB-u-hc-h12', 'DD/MM/YYYY, hh:mm A', true],
    ])('derives the %s format', (locale, format, ampm) => {
        expect(getPickerDateTimeFormat(locale)).toEqual({ format, ampm });
    });

    it('formats a date the way Intl does for the locale', () => {
        const { format } = getPickerDateTimeFormat('en-GB');
        const date = new Date(2026, 11, 8, 14, 30);

        expect(dayjs(date).format(format)).toBe(
            date.toLocaleString('en-GB', {
                year: 'numeric',
                month: '2-digit',
                day: '2-digit',
                hour: '2-digit',
                minute: '2-digit',
            }),
        );
    });

    it('escapes literal text that dayjs would read as tokens', () => {
        vi.spyOn(Intl.DateTimeFormat.prototype, 'formatToParts')
            .mockReturnValue([
                { type: 'day', value: '03' },
                { type: 'literal', value: ' at ' },
                { type: 'hour', value: '16' },
                { type: 'timeZoneName', value: 'UTC' },
            ]);

        expect(getPickerDateTimeFormat('en-GB').format).toBe('DD[ at ]HH');
    });

    it('falls back to the default locale for an invalid tag', () => {
        expect(getPickerDateTimeFormat('not a locale')).toEqual(
            getPickerDateTimeFormat(),
        );
    });
});
