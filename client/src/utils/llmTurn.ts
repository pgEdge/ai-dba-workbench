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

/**
 * Return the line that closes a code fence the text leaves open, or ''
 * when every fence is closed. Follows CommonMark: a fence is three or
 * more backticks or tildes indented at most three spaces, and only a
 * run of the same character at least as long closes it.
 */
export function openFenceCloser(text: string): string {
    let open = '';
    let indent = '';
    for (const line of text.split('\n')) {
        const match = /^( {0,3})(`{3,}|~{3,})/.exec(line);
        if (!match) {
            continue;
        }
        const fence = match[2];
        if (!open) {
            // Keep the indent: a column-0 closer would end a list item.
            indent = match[1];
            open = fence;
        } else if (fence[0] === open[0] && fence.length >= open.length
            && line.trim() === fence) {
            open = '';
        }
    }
    return open && indent + open;
}

/**
 * Close any code fence a cut-off reply left open, so text appended
 * after it is not rendered as code.
 */
export function closeOpenFence(text: string): string {
    const closer = openFenceCloser(text);
    if (!closer) {
        return text;
    }
    return `${text}${text.endsWith('\n') ? '' : '\n'}${closer}`;
}
