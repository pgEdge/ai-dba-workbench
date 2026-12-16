/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

import { apiFetch } from './apiClient';
import type { AnalysisTool } from './mcpTools';
import { getToolDisplayName } from './toolDisplayNames';
import { stripPreamble } from './textHelpers';
import type {
    LLMContentBlock,
    LLMResponse,
    Message,
    ToolCallResponse,
    ToolResult,
} from '../types/llm';
import { LLM_CHAT_PATH, buildChatRequestInit } from './llmChat';
import { extractSqlCodeBlocks } from './sqlValidation';
import { dropTruncatedToolUse, joinText } from './llmTurn';
import type { LLMTurn } from './llmTurn';
import type { SqlBlockValidator } from './sqlValidation';

export interface AgenticLoopOptions {
    /** Initial messages (typically a single user message). */
    messages: Message[];
    /** Tool definitions available to the LLM. */
    tools: AnalysisTool[];
    /** System prompt sent with every LLM call. */
    systemPrompt: string;
    /** Maximum number of LLM round-trips before aborting. */
    maxIterations: number;
    /** Called when the set of active tools changes. */
    onActiveTools?: (toolNames: string[]) => void;
    /** Called with a human-readable progress message. */
    onProgress?: (message: string) => void;
    /**
     * Optional validator used for a single SQL self-repair round once
     * the loop has produced its final text. Omitting it, or having it
     * resolve to null, leaves the text untouched.
     */
    validateSqlBlocks?: SqlBlockValidator;
    /**
     * Rewrites a tool call's arguments before it is executed; the
     * model's own tool_use block is replayed to it unchanged.
     */
    prepareToolInput?: (
        toolName: string,
        input: Record<string, unknown> | undefined,
    ) => Record<string, unknown> | undefined;
    /** Refuse, without calling the server, tools not in `tools`. */
    onlyOfferedTools?: boolean;
}

/**
 * Name the arguments prepareToolInput changed, since the model is
 * replayed its own input beside the result.
 */
function describeChangedInput(
    raw: Record<string, unknown> | undefined,
    sent: Record<string, unknown> | undefined,
): string {
    const changed = Object.entries(sent ?? {})
        .filter(([key, value]) =>
            JSON.stringify(value) !== JSON.stringify(raw?.[key]))
        .map(([key, value]) => `${key}=${JSON.stringify(value)}`);
    const removed = Object.keys(raw ?? {})
        .filter(key => !(key in (sent ?? {})))
        .map(key => `${key} removed`);
    changed.push(...removed);
    return changed.length > 0
        ? `Note: this call ran with ${changed.join(', ')}.\n\n`
        : '';
}

/** The report an agentic loop produced. */
export interface AgenticLoopResult {
    /** The report, ending with {@link REPORT_CUT_OFF_NOTICE} if cut off. */
    text: string;
    /**
     * False when the output budget cut the report off, so a caller
     * shows it but does not cache it as a finished analysis.
     */
    complete: boolean;
}

/**
 * Prompt used for the single SQL self-repair round.
 */
export const SQL_REPAIR_INSTRUCTION =
    'Some of the SQL in your report failed validation against the target '
    + 'database. PostgreSQL reported the errors below when planning it '
    + 'with EXPLAIN. Correct every failing statement, verifying object '
    + 'and column names with get_schema_info where one is needed, and '
    + 'reply with the COMPLETE corrected report in the same format. Do '
    + 'not comment on the corrections or apologise; return the report '
    + 'only.';

/**
 * Validate the SQL blocks in `text` and, when any fail, ask the model
 * once for a corrected report.
 *
 * Exactly one extra LLM round-trip is made, deliberately outside the
 * `maxIterations` budget: that budget bounds the tool-calling loop, and
 * a repair round that could be starved by it would leave the user with
 * the broken SQL the feature exists to prevent. If the model answers
 * with tool calls instead of text, or with nothing at all, the original
 * text is returned unchanged.
 */
async function repairInvalidSql(
    text: string,
    options: AgenticLoopOptions,
): Promise<string> {
    const { validateSqlBlocks, messages, tools, systemPrompt, onProgress } =
        options;

    if (!validateSqlBlocks || !text.trim()) {
        return text;
    }

    const blocks = extractSqlCodeBlocks(text);
    if (blocks.length === 0) {
        return text;
    }

    const results = await Promise.all(
        blocks.map(block =>
            Promise.resolve()
                .then(() => validateSqlBlocks(block))
                .catch(() => null),
        ),
    );

    const failures: string[] = [];
    results.forEach((result, index) => {
        if (!result) {
            return;
        }
        const errors = result.statements
            .filter(statement => statement.status === 'invalid')
            .map(statement =>
                `  ${statement.query}\n    ERROR: ${statement.error}`);
        if (errors.length > 0) {
            failures.push(
                `Block ${index + 1}:\n${errors.join('\n')}`,
            );
        }
    });

    if (failures.length === 0) {
        return text;
    }

    onProgress?.('Correcting SQL...');

    const repairMessages: Message[] = [
        ...messages,
        { role: 'assistant', content: text },
        {
            role: 'user',
            content: `${SQL_REPAIR_INSTRUCTION}\n\n${failures.join('\n\n')}`,
        },
    ];

    try {
        const response = await apiFetch(
            LLM_CHAT_PATH,
            buildChatRequestInit({
                messages: repairMessages,
                tools,
                systemPrompt,
            }),
        );
        if (!response.ok) {
            return text;
        }

        const data: LLMResponse = await response.json();
        const usedTools = data.content?.some(c => c.type === 'tool_use');
        // A cut-off correction would replace a whole report with part of one.
        if (usedTools || data.stop_reason === 'max_tokens') {
            return text;
        }

        const repaired = data.content
            ?.filter(c => c.type === 'text')
            .map(c => c.text)
            .join('\n') || '';

        return repaired.trim() ? stripPreamble(repaired) : text;
    } catch {
        // A failing repair round must never lose the analysis.
        return text;
    }
}

/** Error raised when the model spent its output budget on reasoning. */
export const NO_REPORT_TOKEN_BUDGET_ERROR =
    'The model used its entire output token budget on reasoning and '
    + 'returned no report. Try the analysis again; if it keeps failing, '
    + 'raise llm.max_tokens or choose a model that reasons less.';

/** Appended to a report the output budget still cut off. */
export const REPORT_CUT_OFF_NOTICE =
    '\n\n---\n\n**This report is incomplete.** The model reached its '
    + 'output token budget before finishing it. Try the analysis again; '
    + 'if it keeps happening, raise llm.max_tokens.';

/** Asks the model to carry on a report the output budget cut off. */
export const CONTINUE_REPORT_INSTRUCTION =
    'Your previous reply was cut off by the output token limit. Continue '
    + 'the report from exactly where it stopped, starting with the next '
    + 'character. Do not repeat any text you already wrote, do not add a '
    + 'preamble or comment, and do not call tools.';

/**
 * Return the line that closes a code fence the report leaves open, or
 * '' when every fence is closed. Follows CommonMark: a fence is three or
 * more backticks or tildes indented at most three spaces, and only a
 * run of the same character at least as long closes it.
 */
export function openFenceCloser(report: string): string {
    let open = '';
    for (const line of report.split('\n')) {
        const fence = /^ {0,3}(`{3,}|~{3,})/.exec(line)?.[1];
        if (!fence) {
            continue;
        }
        if (!open) {
            open = fence;
        } else if (fence[0] === open[0] && fence.length >= open.length
            && line.trim() === fence) {
            open = '';
        }
    }
    return open;
}

/**
 * Append {@link REPORT_CUT_OFF_NOTICE}, first closing any code fence the
 * cut left open so the notice is not rendered as code.
 */
export function appendCutOffNotice(report: string): string {
    const closer = openFenceCloser(report);
    if (!closer) {
        return report + REPORT_CUT_OFF_NOTICE;
    }
    const newline = report.endsWith('\n') ? '' : '\n';
    return report + newline + closer + REPORT_CUT_OFF_NOTICE;
}

/** Continuation requests allowed for one cut-off report. */
export const MAX_REPORT_CONTINUATIONS = 2;

/** Error raised when the model returned no report text at all. */
export const NO_REPORT_ERROR =
    'The analysis returned no report. Try the analysis again.';

/** The analysis prompts require `## ` section headings. */
const REPORT_HEADING = /^##\s/m;

/**
 * The turn ran out of output tokens before producing anything usable: no
 * complete tool call, and either no text or, before a truncated tool
 * call, only lead-in text without a report heading.
 */
function isThinkingOnlyCutoff({ data, truncatedCall }: LLMTurn): boolean {
    const text = joinText(data);
    return data.stop_reason === 'max_tokens'
        && !data.content?.some(c => c.type === 'tool_use')
        && (truncatedCall ? !REPORT_HEADING.test(text) : !text.trim());
}

async function requestTurn(options: AgenticLoopOptions): Promise<LLMTurn> {
    const { messages, tools, systemPrompt } = options;
    const response = await apiFetch(
        LLM_CHAT_PATH,
        buildChatRequestInit({ messages, tools, systemPrompt }),
    );

    if (!response.ok) {
        const errorText = await response.text();
        throw new Error(`Analysis request failed: ${errorText}`);
    }

    return dropTruncatedToolUse(await response.json());
}

/** Shortest repeated join that is taken to be an overlap, not chance. */
const MIN_OVERLAP = 16;
const MAX_OVERLAP = 2000;

/**
 * Append a continuation, dropping any text it repeats from the end of
 * the report despite being told not to.
 */
export function joinContinuation(report: string, more: string): string {
    const longest = Math.min(report.length, more.length, MAX_OVERLAP);
    for (let k = longest; k >= MIN_OVERLAP; k--) {
        if (report.endsWith(more.slice(0, k))) {
            return report + more.slice(k);
        }
    }
    return report + more;
}

/**
 * Furthest a cut-off report is trimmed back to a word boundary: longer
 * than any real word or identifier, so a longer unbroken tail (a URL or
 * hash) is kept rather than rewritten.
 */
const MAX_WORD_TRIM = 200;

/**
 * Trim a cut-off report back to just after its last whitespace, dropping
 * the partial word, so the continuation starts a word and the seam needs
 * no guess about a missing space. The text is kept as it is when there
 * is no whitespace within {@link MAX_WORD_TRIM} characters of the end.
 */
export function trimToWordBoundary(report: string): string {
    const stop = Math.max(0, report.length - MAX_WORD_TRIM);
    for (let i = report.length - 1; i >= stop; i--) {
        if (/[ \t\r\n]/.test(report[i])) {
            return report.slice(0, i + 1);
        }
    }
    return report;
}

/**
 * Ask the model to finish a report the output budget cut off, at most
 * {@link MAX_REPORT_CONTINUATIONS} times and outside `maxIterations`,
 * like the SQL repair round. The partial report is replayed as a plain
 * assistant turn followed by a user instruction, rather than as a
 * trailing assistant prefill, because providers and models that reason
 * before answering reject prefill. Each request replays the report
 * trimmed to a word boundary; until a usable reply arrives, the untrimmed
 * text is what is returned, so no text the model wrote is lost.
 */
async function continueReport(
    report: string,
    options: AgenticLoopOptions,
): Promise<{ text: string; complete: boolean }> {
    const { messages, tools, systemPrompt, onProgress } = options;
    let text = report;

    for (let i = 0; i < MAX_REPORT_CONTINUATIONS; i++) {
        onProgress?.('Continuing report...');
        const base = trimToWordBoundary(text);
        let data: LLMResponse;
        try {
            const response = await apiFetch(
                LLM_CHAT_PATH,
                buildChatRequestInit({
                    messages: [
                        ...messages,
                        { role: 'assistant', content: base },
                        { role: 'user', content: CONTINUE_REPORT_INSTRUCTION },
                    ],
                    tools,
                    systemPrompt,
                }),
            );
            if (!response.ok) {
                break;
            }
            data = await response.json();
        } catch {
            break;
        }
        const more = joinText(data);
        if (!more.trim() || data.content?.some(c => c.type === 'tool_use')) {
            break;
        }
        text = joinContinuation(base, more);
        if (data.stop_reason !== 'max_tokens') {
            return { text, complete: true };
        }
    }
    return { text, complete: false };
}

/**
 * Run an agentic tool loop: repeatedly call the LLM, execute any
 * requested tools, feed results back, and repeat until the LLM
 * returns a final text response or the iteration limit is reached.
 *
 * Returns the report with any conversational preamble stripped: the
 * final turn's text when it is a report, otherwise the latest report
 * the model wrote alongside tool calls, and whether it is complete.
 * Throws rather than returning an empty report.
 */
export async function runAgenticLoop(
    options: AgenticLoopOptions,
): Promise<AgenticLoopResult> {
    const {
        messages, maxIterations, onActiveTools, onProgress, prepareToolInput,
        onlyOfferedTools, tools,
    } = options;
    const offered = new Set(tools.map(tool => tool.name));

    let iterations = 0;
    let earlierReport = '';

    while (iterations < maxIterations) {
        iterations++;

        let turn = await requestTurn(options);
        // Outside the iteration budget, like the SQL repair round.
        if (isThinkingOnlyCutoff(turn)) {
            turn = await requestTurn(options);
        }
        const { data } = turn;

        const toolUses = data.content?.filter(
            c => c.type === 'tool_use',
        ) || [];

        if (toolUses.length === 0) {
            // Lead-in text before a call cut off on the retry is not a report.
            const finalText = isThinkingOnlyCutoff(turn) ? '' : joinText(data);
            let reportText = finalText;
            if (earlierReport && !REPORT_HEADING.test(finalText)) {
                reportText = earlierReport;
            }
            if (!reportText.trim()) {
                throw new Error(data.stop_reason === 'max_tokens'
                    ? NO_REPORT_TOKEN_BUDGET_ERROR
                    : NO_REPORT_ERROR);
            }
            // Only the final turn's own text can be continued; a report
            // written before a tool call, cut off or not, was finished.
            const cutOff = data.stop_reason === 'max_tokens'
                && !turn.truncatedCall && reportText === finalText;
            const { text: report, complete } = cutOff
                ? await continueReport(stripPreamble(reportText), options)
                : { text: stripPreamble(reportText), complete: true };
            const repaired = await repairInvalidSql(report, options);
            onActiveTools?.([]);
            // Never show a report the output budget cut off as finished.
            // The repair round only replaces the report with a reply that
            // ended normally, so a replaced report is no longer cut off.
            return complete || repaired !== report
                ? { text: repaired, complete: true }
                : { text: appendCutOffNotice(repaired), complete: false };
        }

        const turnText = joinText(data);
        if (REPORT_HEADING.test(turnText)) {
            earlierReport = turnText;
        }

        // Add assistant message with tool-use blocks
        messages.push({
            role: 'assistant',
            content: data.content as LLMContentBlock[],
        });

        // Update progress with tool names
        const toolNames = toolUses.map(
            t => getToolDisplayName(t.tool_use?.name || '') || 'unknown tool',
        );
        const uniqueNames = [...new Set(toolNames)];
        onActiveTools?.(uniqueNames);
        onProgress?.(
            uniqueNames.length === 1
                ? `${uniqueNames[0]}...`
                : `Running ${uniqueNames.length} tools...`,
        );

        // Execute each tool call
        const toolResults: ToolResult[] = [];
        for (const toolUse of toolUses) {
            const toolName = toolUse.tool_use?.name;
            if (onlyOfferedTools && !offered.has(toolName ?? '')) {
                toolResults.push({
                    type: 'tool_result',
                    tool_use_id: toolUse.tool_use?.id ?? '',
                    text: `Tool "${toolName ?? ''}" is not available here.`,
                    is_error: true,
                });
                continue;
            }
            try {
                const rawInput = toolUse.tool_use?.input;
                const toolInput = prepareToolInput
                    ? prepareToolInput(toolName ?? '', rawInput)
                    : rawInput;
                const toolResponse = await apiFetch('/api/v1/mcp/tools/call', {
                    method: 'POST',
                    headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify({
                        name: toolName,
                        arguments: toolInput,
                    }),
                });

                const toolData: ToolCallResponse =
                    await toolResponse.json();
                const resultText =
                    toolData.content?.[0]?.text ||
                    (toolData.isError
                        ? `Error: ${toolData.content?.[0]?.text}`
                        : 'No data returned');

                toolResults.push({
                    type: 'tool_result',
                    tool_use_id: toolUse.tool_use?.id ?? '',
                    text: describeChangedInput(rawInput, toolInput)
                        + resultText,
                });
            } catch (toolErr) {
                toolResults.push({
                    type: 'tool_result',
                    tool_use_id: toolUse.tool_use?.id ?? '',
                    text: `Tool execution error: ${(toolErr as Error).message}`,
                    is_error: true,
                });
            }
        }

        messages.push({ role: 'user', content: toolResults });
        onProgress?.('Analyzing results...');
    }

    throw new Error('Analysis exceeded maximum iterations');
}
