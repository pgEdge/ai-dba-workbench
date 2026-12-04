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
import {
    closeOpenFence,
    dropTruncatedToolUse,
    joinText,
    openFenceCloser,
} from '../llmTurn';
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

describe('openFenceCloser and closeOpenFence', () => {
    it.each([
        ['no fence', 'plain text', '', 'plain text'],
        ['a closed fence', '```sql\nSELECT 1\n```', '', '```sql\nSELECT 1\n```'],
        ['an open backtick fence', '```sql\nSELECT', '```', '```sql\nSELECT\n```'],
        ['an open tilde fence', '~~~\ncode', '~~~', '~~~\ncode\n~~~'],
        ['an open fence ending in a newline', '```\ncode\n', '```', '```\ncode\n```'],
        ['a longer fence a shorter run cannot close', '````\n```\ncode', '````',
            '````\n```\ncode\n````'],
        ['a longer closing run', '```\ncode\n`````', '', '```\ncode\n`````'],
        ['a tilde run inside a backtick fence', '```\n~~~\ncode', '```',
            '```\n~~~\ncode\n```'],
        ['a run with trailing text', '```\ncode\n```sql', '```',
            '```\ncode\n```sql\n```'],
        ['an indented fence', '   ```\ncode', '   ```', '   ```\ncode\n   ```'],
        ['a fence in a numbered list item', '1. Run this:\n\n   ```sql\n   SELECT 1;',
            '   ```', '1. Run this:\n\n   ```sql\n   SELECT 1;\n   ```'],
        ['a fence in a bulleted list item', '- Run this:\n\n  ```sql\n  SELECT 1;\n',
            '  ```', '- Run this:\n\n  ```sql\n  SELECT 1;\n  ```'],
        ['code indented four spaces', '    ```\ncode', '', '    ```\ncode'],
        ['inline backticks', 'use ``` here', '', 'use ``` here'],
        ['a second fence left open', '```\na\n```\n~~~~\nb', '~~~~',
            '```\na\n```\n~~~~\nb\n~~~~'],
    ])('handles %s', (_, text, closer, closed) => {
        expect(openFenceCloser(text)).toBe(closer);
        expect(closeOpenFence(text)).toBe(closed);
    });
});
