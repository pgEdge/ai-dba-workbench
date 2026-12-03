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
 * Helpers shared by the client's agentic loops for reading one model
 * turn from the LLM chat endpoint.
 */

import type { LLMResponse } from '../types/llm';

/** One model turn, after any cut-off trailing tool call was removed. */
export interface LLMTurn {
    data: LLMResponse;
    /** A cut-off trailing tool call was removed from `data.content`. */
    truncatedCall: boolean;
}

/** Join the text blocks of a response, one per line. */
export function joinText(data: LLMResponse): string {
    return data.content
        ?.filter(c => c.type === 'text')
        .map(c => c.text)
        .join('\n') || '';
}

/**
 * Remove a trailing tool call that `max_tokens` cut off before its
 * arguments were written. It is dropped from the content itself, not
 * just skipped, because every tool_use replayed to the provider needs a
 * matching tool_result. An empty input is only a truncation signal under
 * `max_tokens`: some tools legitimately take no arguments.
 */
export function dropTruncatedToolUse(data: LLMResponse): LLMTurn {
    const content = data.content;
    if (data.stop_reason !== 'max_tokens' || !content) {
        return { data, truncatedCall: false };
    }
    const toolUses = content.filter(c => c.type === 'tool_use');
    const last = toolUses[toolUses.length - 1];
    const input = last?.tool_use?.input;
    if (!last || (input && Object.keys(input).length > 0)) {
        return { data, truncatedCall: false };
    }
    return {
        data: { ...data, content: content.filter(c => c !== last) },
        truncatedCall: true,
    };
}
