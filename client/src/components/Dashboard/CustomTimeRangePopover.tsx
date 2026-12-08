/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

import type React from 'react';
import { useCallback, useEffect, useState } from 'react';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Popover from '@mui/material/Popover';
import Typography from '@mui/material/Typography';
import { DateTimePicker } from '@mui/x-date-pickers/DateTimePicker';
import dayjs, { type Dayjs } from 'dayjs';
import {
    MAX_CUSTOM_WINDOW_DAYS,
    validateCustomWindow,
    type CustomWindowError,
} from '../../utils/timelineRange';
import { getPickerDateTimeFormat } from '../../utils/pickerLocale';
import {
    CUSTOM_RANGE_ACTIONS_SX,
    CUSTOM_RANGE_POPOVER_SX,
} from './styles';

export interface CustomTimeRangePopoverProps {
    /** Whether the popover is visible. */
    open: boolean;
    /** Element the popover anchors to. */
    anchorEl: HTMLElement | null;
    /** Current window start as an ISO string, if one is set. */
    startISO?: string;
    /** Current window end as an ISO string, if one is set. */
    endISO?: string;
    /** Called with the chosen window when the user applies it. */
    onApply: (startISO: string, endISO: string) => void;
    /** Called when the popover should close without applying. */
    onClose: () => void;
}

/**
 * Convert an optional ISO string into a Dayjs value, treating an absent
 * or unparseable string as no selection.
 */
const toDayjs = (iso?: string): Dayjs | null => {
    if (iso === undefined || iso === '') {
        return null;
    }
    const parsed = dayjs(iso);
    return parsed.isValid() ? parsed : null;
};

/**
 * Field format and clock style taken from the browser locale, since the
 * pickers' dayjs adapter would otherwise always use the US format.
 */
const PICKER_FORMAT = getPickerDateTimeFormat();

/** Why the entered window cannot be applied; null when it can. */
type WindowProblem = 'incomplete' | CustomWindowError;

/**
 * Explain each failing rule in the caption beneath the fields, so the
 * user knows which bound to change rather than just that Apply is off.
 */
const WINDOW_PROBLEM_TEXT: Record<WindowProblem, string> = {
    incomplete: 'Choose a start and an end, with the end after the start.',
    'end-not-after-start': 'The end must be after the start.',
    'start-in-future': 'The start must not be in the future.',
    'span-too-long':
        `The range must not span more than ${MAX_CUSTOM_WINDOW_DAYS} days.`,
};

/**
 * A window is applicable only when both bounds are present, both parse,
 * and the pair satisfies the server's custom-window rules: the end
 * strictly after the start, the start not in the future, and the span no
 * longer than MAX_CUSTOM_WINDOW_DAYS. Mirroring the server here keeps
 * Apply disabled for a window that would otherwise be answered with a
 * 400 and an empty chart.
 */
const checkWindow = (
    start: Dayjs | null,
    end: Dayjs | null,
): WindowProblem | null => {
    if (start === null || end === null) {
        return 'incomplete';
    }
    if (!start.isValid() || !end.isValid()) {
        return 'incomplete';
    }
    return validateCustomWindow(start.toDate(), end.toDate());
};

/**
 * A popover offering From and To date-time fields for an arbitrary
 * window, with Cancel and Apply actions. Apply stays disabled whilst the
 * entered window is invalid.
 *
 * The component deliberately reads no context; callers own the range
 * state, so both the dashboard selector and the event timeline can reuse
 * it despite keeping their ranges in different places.
 */
const CustomTimeRangePopover: React.FC<CustomTimeRangePopoverProps> = ({
    open,
    anchorEl,
    startISO,
    endISO,
    onApply,
    onClose,
}) => {
    const [start, setStart] = useState<Dayjs | null>(() => toDayjs(startISO));
    const [end, setEnd] = useState<Dayjs | null>(() => toDayjs(endISO));

    /*
     * Re-seed the fields from the incoming window each time the popover
     * opens, so a cancelled edit does not leak into the next visit.
     */
    useEffect(() => {
        if (open) {
            setStart(toDayjs(startISO));
            setEnd(toDayjs(endISO));
        }
    }, [open, startISO, endISO]);

    const problem = checkWindow(start, end);
    const valid = problem === null;

    const handleApply = useCallback((): void => {
        // The Apply button is disabled unless the window is valid; the
        // null check is here only to narrow the types.
        if (start !== null && end !== null) {
            onApply(start.toISOString(), end.toISOString());
        }
    }, [start, end, onApply]);

    return (
        <Popover
            open={open}
            anchorEl={anchorEl}
            onClose={onClose}
            anchorOrigin={{ vertical: 'bottom', horizontal: 'right' }}
            transformOrigin={{ vertical: 'top', horizontal: 'right' }}
            slotProps={{ paper: { 'aria-label': 'Custom time range' } }}
        >
            <Box sx={CUSTOM_RANGE_POPOVER_SX}>
                <DateTimePicker
                    label="From"
                    format={PICKER_FORMAT.format}
                    ampm={PICKER_FORMAT.ampm}
                    value={start}
                    onChange={setStart}
                    disableFuture
                    slotProps={{ textField: { size: 'small' } }}
                />
                <DateTimePicker
                    label="To"
                    format={PICKER_FORMAT.format}
                    ampm={PICKER_FORMAT.ampm}
                    value={end}
                    onChange={setEnd}
                    disableFuture
                    slotProps={{ textField: { size: 'small' } }}
                />
                {problem !== null && (
                    <Typography variant="caption" color="error">
                        {WINDOW_PROBLEM_TEXT[problem]}
                    </Typography>
                )}
                <Box sx={CUSTOM_RANGE_ACTIONS_SX}>
                    <Button size="small" onClick={onClose}>
                        Cancel
                    </Button>
                    <Button
                        size="small"
                        variant="contained"
                        disabled={!valid}
                        onClick={handleApply}
                    >
                        Apply
                    </Button>
                </Box>
            </Box>
        </Popover>
    );
};

export default CustomTimeRangePopover;
