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
 * Locale-aware settings for the MUI date-time pickers.
 *
 * The pickers' dayjs adapter formats dates with dayjs's own locale,
 * which defaults to US English whatever the browser's language is, so
 * left alone every user sees MM/DD/YYYY and a 12-hour clock. The rest
 * of the UI formats dates with Intl and the browser locale, so the
 * pickers take their field format and clock from Intl too, rather
 * than bundling a dayjs locale for every language.
 */

/** The field format and clock style for a DateTimePicker. */
export interface PickerDateTimeFormat {
    /** dayjs format string for the picker's text field. */
    format: string;
    /** True when the locale uses a 12-hour clock with AM/PM. */
    ampm: boolean;
}

const INTL_OPTIONS: Intl.DateTimeFormatOptions = {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    calendar: 'gregory',
    numberingSystem: 'latn',
};

/**
 * Build the Intl formatter for a locale, falling back to the runtime's
 * default locale when the tag is not a valid BCP 47 language tag.
 */
const createFormatter = (locale?: string): Intl.DateTimeFormat => {
    try {
        return new Intl.DateTimeFormat(locale, INTL_OPTIONS);
    } catch {
        return new Intl.DateTimeFormat(undefined, INTL_OPTIONS);
    }
};

/**
 * Prepare a literal for a dayjs format string: Unicode spaces (ICU puts
 * a narrow no-break space before AM/PM) become plain spaces so that
 * typing into the field behaves predictably, and text that dayjs would
 * otherwise read as format tokens is escaped. Plain separators such as
 * '/', '.' and ':' pass through.
 */
const escapeLiteral = (literal: string): string => {
    const spaced = literal.replace(/\s/gu, ' ');
    return /[A-Za-z]/.test(spaced) ? `[${spaced}]` : spaced;
};

/**
 * Derive the picker's field format and clock style from a locale, by
 * default the browser's, so that, for example, en-US shows
 * 'MM/DD/YYYY, hh:mm A' and en-GB shows 'DD/MM/YYYY, HH:mm'.
 */
export const getPickerDateTimeFormat = (
    locale?: string,
): PickerDateTimeFormat => {
    const parts = createFormatter(locale).formatToParts(
        new Date(2001, 1, 3, 16, 5),
    );
    // A locale with a 12-hour clock marks the time with AM/PM.
    const ampm = parts.some((part) => part.type === 'dayPeriod');

    const format = parts
        .map((part) => {
            switch (part.type) {
                case 'year':
                    return 'YYYY';
                case 'month':
                    return 'MM';
                case 'day':
                    return 'DD';
                case 'hour':
                    return ampm ? 'hh' : 'HH';
                case 'minute':
                    return 'mm';
                case 'dayPeriod':
                    return 'A';
                case 'literal':
                    return escapeLiteral(part.value);
                default:
                    return '';
            }
        })
        .join('');

    return { format, ampm };
};
