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
import { dropTruncatedToolUse, joinText } from '../llmTurn';
import type { LLMContentBlock, LLMResponse } from '../../types/llm';

function call(id: string, input?: Record<string, unknown>): LLMContentBlock {
    return { type: 'tool_use', tool_use: { id, name: 'query_database', input } };
}

describe('joinText', () => {
    it('joins text blocks one per line and skips other blocks', () => {
        expect(joinText({
            content: [
                { type: 'text', text: 'a' },
                call('t1', { query: 'x' }),
                { type: 'text', text: 'b' },
            ],
        })).toBe('a\nb');
    });

    it('returns an empty string when there is no content', () => {
        expect(joinText({})).toBe('');
    });
});

describe('dropTruncatedToolUse', () => {
    it.each([
        ['an empty input', {}],
        ['a missing input', undefined],
    ])('drops a trailing call with %s under max_tokens', (_, input) => {
        const data: LLMResponse = {
            content: [call('t1', { query: 'x' }), call('t2', input)],
            stop_reason: 'max_tokens',
        };

        const turn = dropTruncatedToolUse(data);

        expect(turn.truncatedCall).toBe(true);
        expect(turn.data.content).toEqual([call('t1', { query: 'x' })]);
        expect(turn.data.stop_reason).toBe('max_tokens');
    });

    it('keeps an empty-input call when the turn was not cut off', () => {
        const data: LLMResponse = {
            content: [call('t1', {})],
            stop_reason: 'tool_use',
        };

        expect(dropTruncatedToolUse(data)).toEqual({
            data,
            truncatedCall: false,
        });
    });

    it('keeps a trailing call whose input was written', () => {
        const data: LLMResponse = {
            content: [call('t1', { query: 'x' })],
            stop_reason: 'max_tokens',
        };

        expect(dropTruncatedToolUse(data).truncatedCall).toBe(false);
    });

    it('leaves a cut-off turn with no tool call unchanged', () => {
        const data: LLMResponse = {
            content: [{ type: 'text', text: 'partial' }],
            stop_reason: 'max_tokens',
        };

        expect(dropTruncatedToolUse(data).data).toBe(data);
        expect(dropTruncatedToolUse({ stop_reason: 'max_tokens' }))
            .toEqual({ data: { stop_reason: 'max_tokens' }, truncatedCall: false });
    });
});
