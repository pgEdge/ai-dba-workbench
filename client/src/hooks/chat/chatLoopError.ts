/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

import type { ContentBlock } from '../../components/ChatPanel/ChatMessage';
import type { ToolActivity } from '../../components/ChatPanel/ToolStatus';

/**
 * Error thrown when a request to the model fails after the model has
 * already written text in earlier turns of the reply, so the caller can
 * show that text with the error rather than lose it.
 */
export class ChatLoopError extends Error {
    constructor(
        message: string,
        /** Text the model wrote before the failure, joined. */
        readonly interimText: string,
        /** Tool calls run before the failure; they target its SQL. */
        readonly activity?: ToolActivity[],
    ) {
        super(message);
        this.name = 'ChatLoopError';
    }
}

/**
 * Content of an error reply. Text the model wrote first is kept in its
 * own block, ahead of the error, so it can be shown as a normal reply;
 * ChatMessage treats the last text block of an error reply as the error.
 */
export function errorReplyContent(
    modelText: string,
    errorText: string,
): string | ContentBlock[] {
    return modelText
        ? [
            { type: 'text', text: modelText },
            { type: 'text', text: errorText },
        ]
        : errorText;
}
