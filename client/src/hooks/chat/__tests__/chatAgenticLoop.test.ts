/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

import { describe, it, expect, vi, beforeEach, afterEach, type Mock } from 'vitest';
import {
    runAgenticLoop,
    type AgenticLoopParams,
    type FetchFunction,
    ITERATION_LIMIT_MESSAGE,
    NO_MCP_PRIVILEGES_MESSAGE,
    UNKNOWN_TOOL_MESSAGE,
    MAX_REPEATED_TOOL_FAILURES,
    NO_REPLY_MESSAGE,
    NO_REPLY_TOKEN_BUDGET_MESSAGE,
    REPLY_CUT_OFF_NOTE,
    buildRepeatedToolFailureMessage,
} from '../chatAgenticLoop';
import { ChatLoopError } from '../chatLoopError';
import type { APIMessage, ToolDefinition } from '../chatTypes';
import type {
    LLMContentBlock,
    LLMResponse,
    ToolCallResponse,
} from '../../../types/llm';
import { buildChatRequestInit } from '../../../utils/llmChat';

// ---------------------------------------------------------------------------
// Test helpers
// ---------------------------------------------------------------------------

/**
 * Create sample tools for testing.
 */
function createSampleTools(): ToolDefinition[] {
    return [
        {
            name: 'list_connections',
            description: 'List database connections',
            inputSchema: {
                type: 'object',
                properties: {},
                required: [],
            },
        },
        {
            name: 'query_database',
            description: 'Execute SQL query',
            inputSchema: {
                type: 'object',
                properties: {
                    query: { type: 'string', description: 'SQL query' },
                },
                required: ['query'],
            },
        },
    ];
}

/**
 * Create default loop params for testing.
 */
function createLoopParams(
    overrides: Partial<AgenticLoopParams> = {},
): AgenticLoopParams {
    return {
        apiMessages: [{ role: 'user', content: 'Hello' }],
        availableTools: createSampleTools(),
        systemPrompt: 'You are a helpful assistant.',
        maxIterations: 10,
        abortSignal: new AbortController().signal,
        fetchFn: vi.fn(),
        onToolActivity: vi.fn(),
        ...overrides,
    };
}

/**
 * Create an LLM response with only text content (no tool calls).
 */
function createTextResponse(text: string): LLMResponse {
    return {
        content: [{ type: 'text', text }],
        stop_reason: 'end_turn',
    };
}

/**
 * Create an LLM response with tool use requests.
 */
function createToolUseResponse(
    tools: { id: string; name: string; input: Record<string, unknown> }[],
    text?: string,
): LLMResponse {
    const content: LLMContentBlock[] = tools.map(t => ({
        type: 'tool_use',
        tool_use: { id: t.id, name: t.name, input: t.input },
    }));
    if (text) {
        content.unshift({ type: 'text', text });
    }
    return { content };
}

/**
 * Create a tool call response.
 */
function createToolCallResponse(
    text: string,
    isError = false,
): ToolCallResponse {
    return {
        content: [{ text }],
        isError,
    };
}

/**
 * Create a mock fetch function that returns different responses
 * based on the URL.
 */
/*
 * The chat modules read only `ok`, `json()` and `text()` from the fetch
 * result, so the stubs below are partial `Response` objects. Widening
 * happens once, here, rather than at every call site.
 */
function stubResponse(parts: {
    ok: boolean;
    json: () => Promise<unknown>;
    text: () => Promise<string>;
}): Response {
    return parts as unknown as Response;
}

function createMockFetch(
    llmResponses: LLMResponse[],
    toolResponses = new Map<string, ToolCallResponse>(),
): Mock<FetchFunction> {
    let llmCallIndex = 0;

    return vi.fn<FetchFunction>().mockImplementation(async (url: string, init?: RequestInit) => {
        if (url === '/api/v1/llm/chat') {
            const response = llmResponses[llmCallIndex] ?? createTextResponse('');
            llmCallIndex++;
            return stubResponse({
                ok: true,
                json: () => Promise.resolve(response),
                text: () => Promise.resolve(''),
            });
        }

        if (url === '/api/v1/mcp/tools/call') {
            const body = JSON.parse(init?.body as string);
            const toolResponse =
                toolResponses.get(body.name) ??
                createToolCallResponse('Tool result');
            return stubResponse({
                ok: true,
                json: () => Promise.resolve(toolResponse),
                text: () => Promise.resolve(''),
            });
        }

        return stubResponse({
            ok: false,
            json: () => Promise.reject(new Error('Unknown endpoint')),
            text: () => Promise.resolve('Unknown endpoint'),
        });
    });
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

describe('chatAgenticLoop', () => {
    beforeEach(() => {
        vi.clearAllMocks();
        vi.useFakeTimers();
        vi.setSystemTime(new Date('2024-01-15T12:00:00Z'));
    });

    afterEach(() => {
        vi.restoreAllMocks();
        vi.useRealTimers();
    });

    describe('runAgenticLoop', () => {
        describe('simple text responses (no tool calls)', () => {
            it('returns final message when LLM responds with text only', async () => {
                const mockFetch = createMockFetch([
                    createTextResponse('Hello! How can I help?'),
                ]);
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);

                expect(result.finalMessage.role).toBe('assistant');
                expect(result.finalMessage.content).toBe('Hello! How can I help?');
                expect(result.finalMessage.timestamp).toBe('2024-01-15T12:00:00.000Z');
                expect(result.finalMessage.activity).toBeUndefined();
            });

            it('updates API messages with assistant response', async () => {
                const initialMessages: APIMessage[] = [
                    { role: 'user', content: 'Hi' },
                ];
                const mockFetch = createMockFetch([
                    createTextResponse('Hello!'),
                ]);
                const params = createLoopParams({
                    apiMessages: initialMessages,
                    fetchFn: mockFetch,
                });

                const result = await runAgenticLoop(params);

                expect(result.updatedApiMessages).toHaveLength(2);
                expect(result.updatedApiMessages[0]).toEqual({
                    role: 'user',
                    content: 'Hi',
                });
                expect(result.updatedApiMessages[1]).toEqual({
                    role: 'assistant',
                    content: 'Hello!',
                });
            });

            it('joins multiple text blocks with newlines', async () => {
                const mockFetch = createMockFetch([
                    {
                        content: [
                            { type: 'text', text: 'First line' },
                            { type: 'text', text: 'Second line' },
                        ],
                    },
                ]);
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);

                expect(result.finalMessage.content).toBe('First line\nSecond line');
            });

            it('shows an error rather than an empty reply', async () => {
                const mockFetch = createMockFetch([{ content: [] }]);
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);

                expect(result.finalMessage.content).toBe(NO_REPLY_MESSAGE);
                expect(result.finalMessage.isError).toBe(true);
                expect(result.updatedApiMessages.at(-1)).toEqual({
                    role: 'assistant',
                    content: NO_REPLY_MESSAGE,
                });
            });
        });

        describe('tool execution', () => {
            it('executes single tool and returns final response', async () => {
                const toolResponses = new Map([
                    ['list_connections', createToolCallResponse('Connection 1, Connection 2')],
                ]);
                const mockFetch = createMockFetch(
                    [
                        createToolUseResponse([
                            { id: 'tool-1', name: 'list_connections', input: {} },
                        ]),
                        createTextResponse('Here are your connections: Connection 1, Connection 2'),
                    ],
                    toolResponses,
                );
                const onToolActivity = vi.fn();
                const params = createLoopParams({
                    fetchFn: mockFetch,
                    onToolActivity,
                });

                const result = await runAgenticLoop(params);

                expect(result.finalMessage.content).toContain('Here are your connections');
                expect(result.finalMessage.activity).toHaveLength(1);
                const activity = result.finalMessage.activity;
                if (!activity) {
                    throw new Error('expected activity');
                }
                expect(activity[0].name).toBe('list_connections');
                expect(activity[0].status).toBe('completed');
            });

            it('records the connection and database each tool call targeted', async () => {
                const toolResponses = new Map([
                    ['query_database', createToolCallResponse('ok')],
                    ['list_connections', createToolCallResponse('Conn 1')],
                ]);
                const mockFetch = createMockFetch(
                    [
                        createToolUseResponse([
                            {
                                id: 'tool-1',
                                name: 'query_database',
                                input: {
                                    query: 'SELECT 1',
                                    connection_id: 3,
                                    database_name: 'app',
                                },
                            },
                            { id: 'tool-2', name: 'list_connections', input: {} },
                        ]),
                        createTextResponse('Done'),
                    ],
                    toolResponses,
                );
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);

                const activity = result.finalMessage.activity ?? [];
                expect(activity[0]).toMatchObject({
                    name: 'query_database',
                    connectionId: 3,
                    databaseName: 'app',
                });
                expect(activity[1].connectionId).toBeUndefined();
                expect(activity[1].databaseName).toBeUndefined();
            });

            it('executes multiple tools sequentially', async () => {
                const toolResponses = new Map([
                    ['list_connections', createToolCallResponse('Conn 1')],
                    ['query_database', createToolCallResponse('Query result')],
                ]);
                const mockFetch = createMockFetch(
                    [
                        createToolUseResponse([
                            { id: 'tool-1', name: 'list_connections', input: {} },
                            { id: 'tool-2', name: 'query_database', input: { query: 'SELECT 1' } },
                        ]),
                        createTextResponse('Done'),
                    ],
                    toolResponses,
                );
                const onToolActivity = vi.fn();
                const params = createLoopParams({
                    fetchFn: mockFetch,
                    onToolActivity,
                });

                const result = await runAgenticLoop(params);

                expect(result.finalMessage.activity).toHaveLength(2);
                expect(onToolActivity).toHaveBeenCalled();
            });

            it('handles tool error and continues', async () => {
                const toolResponses = new Map([
                    ['list_connections', createToolCallResponse('Error: permission denied', true)],
                ]);
                const mockFetch = createMockFetch(
                    [
                        createToolUseResponse([
                            { id: 'tool-1', name: 'list_connections', input: {} },
                        ]),
                        createTextResponse('Sorry, I could not list connections.'),
                    ],
                    toolResponses,
                );
                const onToolActivity = vi.fn();
                const params = createLoopParams({
                    fetchFn: mockFetch,
                    onToolActivity,
                });

                const result = await runAgenticLoop(params);

                const activity = result.finalMessage.activity;
                if (!activity) {
                    throw new Error('expected activity');
                }
                expect(activity[0].status).toBe('error');
            });

            it('handles tool call network failure', async () => {
                let llmCallCount = 0;
                const mockFetch = vi.fn().mockImplementation(async (url: string) => {
                    if (url === '/api/v1/llm/chat') {
                        llmCallCount++;
                        if (llmCallCount === 1) {
                            return {
                                ok: true,
                                json: () =>
                                    Promise.resolve(
                                        createToolUseResponse([
                                            { id: 'tool-1', name: 'list_connections', input: {} },
                                        ]),
                                    ),
                            };
                        }
                        return {
                            ok: true,
                            json: () => Promise.resolve(createTextResponse('Error handled')),
                        };
                    }
                    if (url === '/api/v1/mcp/tools/call') {
                        return {
                            ok: false,
                            status: 500,
                            text: () => Promise.resolve('Internal Server Error'),
                        };
                    }
                    return { ok: false, text: () => Promise.resolve('') };
                });

                const onToolActivity = vi.fn();
                const params = createLoopParams({
                    fetchFn: mockFetch,
                    onToolActivity,
                });

                const result = await runAgenticLoop(params);

                const activity = result.finalMessage.activity;
                if (!activity) {
                    throw new Error('expected activity');
                }
                expect(activity[0].status).toBe('error');
            });

            it('appends tool results to API messages', async () => {
                const toolResponses = new Map([
                    ['list_connections', createToolCallResponse('Result data')],
                ]);
                const mockFetch = createMockFetch(
                    [
                        createToolUseResponse([
                            { id: 'tool-abc', name: 'list_connections', input: {} },
                        ]),
                        createTextResponse('Done'),
                    ],
                    toolResponses,
                );
                const params = createLoopParams({
                    apiMessages: [{ role: 'user', content: 'List connections' }],
                    fetchFn: mockFetch,
                });

                const result = await runAgenticLoop(params);

                // Messages: user, assistant (tool_use), user (tool_result), assistant (text)
                expect(result.updatedApiMessages.length).toBeGreaterThanOrEqual(4);

                // Find the tool result message
                const toolResultMsg = result.updatedApiMessages.find(
                    m => m.role === 'user' && Array.isArray(m.content),
                );
                expect(toolResultMsg).toBeDefined();
            });

            it('handles tool with missing id', async () => {
                const mockFetch = createMockFetch(
                    [
                        {
                            content: [
                                {
                                    type: 'tool_use',
                                    tool_use: {
                                        name: 'list_connections',
                                        input: {},
                                        // No id field
                                    },
                                } as LLMContentBlock,
                            ],
                        },
                        createTextResponse('Done'),
                    ],
                    new Map([
                        ['list_connections', createToolCallResponse('Result')],
                    ]),
                );
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);

                // Should complete without error, using empty string for id
                expect(result.finalMessage.content).toBe('Done');
            });

            it('bails out when tool_use omits name', async () => {
                // A tool_use without a name cannot match any entry in
                // availableTools, so the loop bails out with the
                // unknown-tool message rather than attempting an
                // unnamed call (the old behaviour). See issue #188.
                const mockFetch = createMockFetch(
                    [
                        {
                            content: [
                                {
                                    type: 'tool_use',
                                    tool_use: {
                                        id: 'tool-1',
                                        input: {},
                                        // No name field
                                    },
                                } as LLMContentBlock,
                            ],
                        },
                        createTextResponse('Done'),
                    ],
                    new Map(),
                );
                const onToolActivity = vi.fn();
                const params = createLoopParams({
                    fetchFn: mockFetch,
                    onToolActivity,
                });

                const result = await runAgenticLoop(params);

                expect(result.finalMessage.isError).toBe(true);
                expect(result.finalMessage.content).toBe(
                    UNKNOWN_TOOL_MESSAGE,
                );
                expect(result.finalMessage.activity).toBeUndefined();
            });

            it('handles tool response with no content', async () => {
                const mockFetch = createMockFetch(
                    [
                        createToolUseResponse([
                            { id: 'tool-1', name: 'list_connections', input: {} },
                        ]),
                        createTextResponse('Done'),
                    ],
                    new Map([
                        ['list_connections', { isError: false }],
                    ]),
                );
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);

                expect(result.finalMessage.content).toBe('Done');
            });

            it('handles tool response isError with no content text', async () => {
                const mockFetch = createMockFetch(
                    [
                        createToolUseResponse([
                            { id: 'tool-1', name: 'list_connections', input: {} },
                        ]),
                        createTextResponse('Error handled'),
                    ],
                    new Map([
                        ['list_connections', { content: [], isError: true }],
                    ]),
                );
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);

                const activity = result.finalMessage.activity;
                if (!activity) {
                    throw new Error('expected activity');
                }
                expect(activity[0].status).toBe('error');
            });
        });

        describe('multi-iteration scenarios', () => {
            it('handles multiple iterations with different tools', async () => {
                const toolResponses = new Map([
                    ['list_connections', createToolCallResponse('Connections: A, B')],
                    ['query_database', createToolCallResponse('Query result: 42')],
                ]);
                const mockFetch = createMockFetch(
                    [
                        createToolUseResponse([
                            { id: 't1', name: 'list_connections', input: {} },
                        ]),
                        createToolUseResponse([
                            { id: 't2', name: 'query_database', input: { query: 'SELECT 1' } },
                        ]),
                        createTextResponse('Final answer: 42'),
                    ],
                    toolResponses,
                );
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);

                expect(result.finalMessage.content).toBe('Final answer: 42');
                expect(result.finalMessage.activity).toHaveLength(2);
            });
        });

        describe('iteration limit', () => {
            it('returns error when max iterations exceeded', async () => {
                // Always return tool use, never text
                const mockFetch = createMockFetch(
                    Array(10).fill(
                        createToolUseResponse([
                            { id: 'tool-1', name: 'list_connections', input: {} },
                        ]),
                    ),
                    new Map([['list_connections', createToolCallResponse('Result')]]),
                );
                const params = createLoopParams({
                    maxIterations: 3,
                    fetchFn: mockFetch,
                });

                const result = await runAgenticLoop(params);

                expect(result.finalMessage.content).toBe(ITERATION_LIMIT_MESSAGE);
                expect(result.finalMessage.isError).toBe(true);
            });

            it('includes tool activity in error message when limit exceeded', async () => {
                const mockFetch = createMockFetch(
                    Array(5).fill(
                        createToolUseResponse([
                            { id: 'tool-1', name: 'list_connections', input: {} },
                        ]),
                    ),
                    new Map([['list_connections', createToolCallResponse('Result')]]),
                );
                const params = createLoopParams({
                    maxIterations: 2,
                    fetchFn: mockFetch,
                });

                const result = await runAgenticLoop(params);

                expect(result.finalMessage.activity).toHaveLength(2);
            });

            it('appends error message to API messages when limit exceeded', async () => {
                const mockFetch = createMockFetch(
                    Array(5).fill(
                        createToolUseResponse([
                            { id: 'tool-1', name: 'list_connections', input: {} },
                        ]),
                    ),
                    new Map([['list_connections', createToolCallResponse('Result')]]),
                );
                const params = createLoopParams({
                    maxIterations: 1,
                    fetchFn: mockFetch,
                });

                const result = await runAgenticLoop(params);

                const lastMessage =
                    result.updatedApiMessages[result.updatedApiMessages.length - 1];
                expect(lastMessage.role).toBe('assistant');
                expect(lastMessage.content).toBe(ITERATION_LIMIT_MESSAGE);
            });
        });

        describe('abort handling', () => {
            it('throws AbortError when signal is already aborted', async () => {
                const abortController = new AbortController();
                abortController.abort();
                const params = createLoopParams({
                    abortSignal: abortController.signal,
                });

                await expect(runAgenticLoop(params)).rejects.toThrow('Aborted');
            });

            it('throws AbortError when aborted during LLM call', async () => {
                const abortController = new AbortController();
                const mockFetch = vi.fn().mockImplementation(async () => {
                    abortController.abort();
                    const error = new Error('Aborted');
                    error.name = 'AbortError';
                    throw error;
                });
                const params = createLoopParams({
                    fetchFn: mockFetch,
                    abortSignal: abortController.signal,
                });

                await expect(runAgenticLoop(params)).rejects.toThrow('Aborted');
            });

            it('throws AbortError when aborted during tool call', async () => {
                const abortController = new AbortController();
                const mockFetch = vi.fn().mockImplementation(async (url: string) => {
                    if (url === '/api/v1/llm/chat') {
                        return {
                            ok: true,
                            json: () =>
                                Promise.resolve(
                                    createToolUseResponse([
                                        { id: 't1', name: 'list_connections', input: {} },
                                    ]),
                                ),
                        };
                    }
                    if (url === '/api/v1/mcp/tools/call') {
                        abortController.abort();
                        const error = new Error('Aborted');
                        error.name = 'AbortError';
                        throw error;
                    }
                    return { ok: false, text: () => Promise.resolve('') };
                });
                const params = createLoopParams({
                    fetchFn: mockFetch,
                    abortSignal: abortController.signal,
                });

                await expect(runAgenticLoop(params)).rejects.toThrow('Aborted');
            });
        });

        describe('error handling', () => {
            it('throws error when LLM request fails', async () => {
                const mockFetch = vi.fn().mockResolvedValue({
                    ok: false,
                    text: () => Promise.resolve('Rate limit exceeded'),
                });
                const params = createLoopParams({ fetchFn: mockFetch });

                await expect(runAgenticLoop(params)).rejects.toThrow(
                    'LLM request failed: Rate limit exceeded',
                );
            });

            it('throws error when LLM returns invalid JSON', async () => {
                const mockFetch = vi.fn().mockResolvedValue({
                    ok: true,
                    json: () => Promise.reject(new Error('Invalid JSON')),
                });
                const params = createLoopParams({ fetchFn: mockFetch });

                await expect(runAgenticLoop(params)).rejects.toThrow('Invalid JSON');
            });

            it('handles network error during LLM call', async () => {
                const mockFetch = vi.fn().mockRejectedValue(new Error('Network error'));
                const params = createLoopParams({ fetchFn: mockFetch });

                await expect(runAgenticLoop(params)).rejects.toThrow('Network error');
            });

            it('records tool execution error in results', async () => {
                let callCount = 0;
                const mockFetch = vi.fn().mockImplementation(async (url: string) => {
                    if (url === '/api/v1/llm/chat') {
                        callCount++;
                        if (callCount === 1) {
                            return {
                                ok: true,
                                json: () =>
                                    Promise.resolve(
                                        createToolUseResponse([
                                            { id: 't1', name: 'list_connections', input: {} },
                                        ]),
                                    ),
                            };
                        }
                        return {
                            ok: true,
                            json: () => Promise.resolve(createTextResponse('Done')),
                        };
                    }
                    if (url === '/api/v1/mcp/tools/call') {
                        throw new Error('Connection refused');
                    }
                    return { ok: false, text: () => Promise.resolve('') };
                });
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);

                // Tool error should be recorded and loop should continue
                const activity = result.finalMessage.activity;
                if (!activity) {
                    throw new Error('expected activity');
                }
                expect(activity[0].status).toBe('error');
            });
        });

        describe('API message formatting', () => {
            it('sends correct request body to LLM endpoint', async () => {
                const mockFetch = createMockFetch([createTextResponse('Hi')]);
                const params = createLoopParams({
                    apiMessages: [{ role: 'user', content: 'Hello' }],
                    systemPrompt: 'Be helpful',
                    fetchFn: mockFetch,
                });

                await runAgenticLoop(params);

                expect(mockFetch).toHaveBeenCalledWith(
                    '/api/v1/llm/chat',
                    expect.objectContaining({
                        method: 'POST',
                        headers: { 'Content-Type': 'application/json' },
                    }),
                );

                const call = mockFetch.mock.calls[0];
                const body = JSON.parse(call[1]?.body as string);
                expect(body.messages).toEqual([
                    {
                        role: 'user',
                        content: [{ type: 'text', text: 'Hello' }],
                    },
                ]);
                expect(body.system_prompt).toBe('Be helpful');
                expect(body.system).toBeUndefined();
                expect(body.tools).toEqual(
                    params.availableTools.map(t => ({
                        name: t.name,
                        description: t.description,
                        input_schema: t.inputSchema,
                    })),
                );
            });

            it('sends tools with a snake_case input_schema key, not the internal camelCase inputSchema (issue #370)', async () => {
                // Regression guard: the library `llm/proxy` chat endpoint
                // decodes tools into a struct tagged `json:"input_schema"`.
                // Sending the app's internal camelCase `inputSchema` field
                // verbatim causes the schema to silently unmarshal to nil,
                // and Anthropic rejects the resulting empty schema. See
                // issue #370.
                const mockFetch = createMockFetch([createTextResponse('Hi')]);
                const params = createLoopParams({ fetchFn: mockFetch });

                await runAgenticLoop(params);

                const call = mockFetch.mock.calls[0];
                const body = JSON.parse(call[1]?.body as string);

                expect(body.tools.length).toBeGreaterThan(0);
                for (const tool of body.tools) {
                    expect(tool.input_schema).toBeDefined();
                    expect(tool.inputSchema).toBeUndefined();
                }
            });

            it('sends correct request body to tool call endpoint', async () => {
                const mockFetch = createMockFetch(
                    [
                        createToolUseResponse([
                            { id: 't1', name: 'query_database', input: { query: 'SELECT 1' } },
                        ]),
                        createTextResponse('Done'),
                    ],
                    new Map([['query_database', createToolCallResponse('1')]]),
                );
                const params = createLoopParams({ fetchFn: mockFetch });

                await runAgenticLoop(params);

                // Find the tool call
                const toolCall = mockFetch.mock.calls.find(
                    c => c[0] === '/api/v1/mcp/tools/call',
                );
                if (!toolCall) {
                    throw new Error('expected toolCall');
                }

                const body = JSON.parse(toolCall[1]?.body as string);
                expect(body.name).toBe('query_database');
                expect(body.arguments).toEqual({ query: 'SELECT 1' });
            });

            it('replays the provider signature on a tool_use block unchanged', async () => {
                // Gemini's thinking models attach an opaque signature to each
                // function call and reject the next request with a 400 unless
                // it is echoed back verbatim (#425). The loop must pass the
                // response block through intact rather than rebuilding it.
                const signature = 'opaque-thought-signature-abc123';
                const toolName = 'query_database';
                const firstResponse: LLMResponse = {
                    content: [
                        {
                            type: 'tool_use',
                            tool_use: {
                                id: 'sig-tool-1',
                                name: toolName,
                                input: { query: 'SELECT 1' },
                                signature,
                            },
                        },
                    ],
                };
                const mockFetch = createMockFetch(
                    [firstResponse, createTextResponse('Done.')],
                    new Map([[toolName, createToolCallResponse('1')]]),
                );
                const params = createLoopParams({
                    apiMessages: [{ role: 'user', content: 'Ping' }],
                    fetchFn: mockFetch,
                });

                const result = await runAgenticLoop(params);
                expect(result.finalMessage.content).toBe('Done.');

                const llmCalls = (mockFetch as ReturnType<typeof vi.fn>).mock.calls
                    .filter(c => c[0] === '/api/v1/llm/chat');
                expect(llmCalls).toHaveLength(2);
                const body = JSON.parse(llmCalls[1][1]?.body as string);
                const assistantMsg = body.messages.find(
                    (m: { role: string }) => m.role === 'assistant',
                );
                const toolUseBlock = (
                    assistantMsg.content as Array<{ type: string; tool_use?: { signature?: string } }>
                ).find(b => b.type === 'tool_use');
                expect(toolUseBlock?.tool_use?.signature).toBe(signature);
            });

            it('second LLM request carries tool_result text + nested tool_use on round-trip', async () => {
                // Drive the loop: first LLM response returns a tool_use block
                // (nested shape); the tool executes; second LLM response returns
                // a final text block. Asserts the SECOND /api/v1/llm/chat body
                // locks down the Phase E normaliseMessages wire contract.
                const toolId = 'round-trip-tool-1';
                const toolName = 'query_database';
                const toolInput = { query: 'SELECT version()' };
                const toolResultStr = 'PostgreSQL 18.0';

                const mockFetch = createMockFetch(
                    [
                        createToolUseResponse([
                            { id: toolId, name: toolName, input: toolInput },
                        ]),
                        createTextResponse('Done.'),
                    ],
                    new Map([[toolName, createToolCallResponse(toolResultStr)]]),
                );
                const params = createLoopParams({
                    apiMessages: [{ role: 'user', content: 'What version?' }],
                    systemPrompt: 'Be helpful',
                    fetchFn: mockFetch,
                });

                const result = await runAgenticLoop(params);
                expect(result.finalMessage.content).toBe('Done.');

                // Identify the second /api/v1/llm/chat call (index 1 in
                // mockFetch.mock.calls; call 0 is the first LLM request and
                // call 1 is the /mcp/tools/call, so filter by URL to be safe).
                const llmCalls = (mockFetch as ReturnType<typeof vi.fn>).mock.calls
                    .filter(c => c[0] === '/api/v1/llm/chat');
                expect(llmCalls).toHaveLength(2);

                const body = JSON.parse(llmCalls[1][1]?.body as string);

                // 1. system_prompt is set; the deprecated `system` key must be absent.
                expect(body.system_prompt).toBe('Be helpful');
                expect(body.system).toBeUndefined();

                // 2. Every message must carry block-array content, never a bare string.
                for (const msg of body.messages) {
                    expect(Array.isArray(msg.content)).toBe(true);
                }

                // 3. The echoed assistant turn must preserve the nested tool_use shape.
                const assistantMsg = body.messages.find(
                    (m: { role: string }) => m.role === 'assistant',
                );
                expect(assistantMsg).toBeDefined();
                const toolUseBlock = (
                    assistantMsg.content as Array<{ type: string; tool_use?: { id: string; name: string; input: Record<string, unknown> } }>
                ).find(b => b.type === 'tool_use');
                expect(toolUseBlock).toBeDefined();
                expect(toolUseBlock?.tool_use?.id).toBe(toolId);
                expect(toolUseBlock?.tool_use?.name).toBe(toolName);
                expect(toolUseBlock?.tool_use?.input).toEqual(toolInput);

                // 4. The follow-up tool_result message must use `text` (not `content`)
                //    and carry the correct tool_use_id. Search all user messages
                //    for one whose content contains a tool_result block, since the
                //    first user message ('What version?') is also an array after
                //    normaliseMessages runs.
                type WireBlock = { type: string; tool_use_id?: string; text?: string; content?: unknown };
                type WireMsg = { role: string; content: WireBlock[] };
                const toolResultMsg = (body.messages as WireMsg[]).find(
                    m =>
                        m.role === 'user' &&
                        Array.isArray(m.content) &&
                        (m.content as WireBlock[]).some(b => b.type === 'tool_result'),
                );
                expect(toolResultMsg).toBeDefined();
                if (!toolResultMsg) {
                    throw new Error('expected toolResultMsg');
                }
                const trBlock = toolResultMsg.content.find(b => b.type === 'tool_result');
                expect(trBlock).toBeDefined();
                expect(trBlock?.tool_use_id).toBe(toolId);
                expect(trBlock?.text).toBe(toolResultStr);
                expect(trBlock?.content).toBeUndefined();
            });

            it('passes abort signal to fetch calls', async () => {
                const abortController = new AbortController();
                const mockFetch = createMockFetch([createTextResponse('Hi')]);
                const params = createLoopParams({
                    fetchFn: mockFetch,
                    abortSignal: abortController.signal,
                });

                await runAgenticLoop(params);

                expect(mockFetch).toHaveBeenCalledWith(
                    '/api/v1/llm/chat',
                    expect.objectContaining({
                        signal: abortController.signal,
                    }),
                );
            });
        });

        describe('tool activity callbacks', () => {
            it('calls onToolActivity when tool starts running', async () => {
                const mockFetch = createMockFetch(
                    [
                        createToolUseResponse([
                            { id: 't1', name: 'list_connections', input: {} },
                        ]),
                        createTextResponse('Done'),
                    ],
                    new Map([['list_connections', createToolCallResponse('Result')]]),
                );
                const activityHistory: Array<{ status: string }>[] = [];
                const onToolActivity = vi.fn().mockImplementation(activities => {
                    // Capture a copy of each activity state
                    activityHistory.push(activities.map((a: { status: string }) => ({ ...a })));
                });
                const params = createLoopParams({
                    fetchFn: mockFetch,
                    onToolActivity,
                });

                await runAgenticLoop(params);

                // Should be called at least twice: once for running, once for completed
                expect(onToolActivity).toHaveBeenCalled();
                // First call should have status 'running'
                expect(activityHistory[0][0].status).toBe('running');
            });

            it('calls onToolActivity when tool completes', async () => {
                const mockFetch = createMockFetch(
                    [
                        createToolUseResponse([
                            { id: 't1', name: 'list_connections', input: {} },
                        ]),
                        createTextResponse('Done'),
                    ],
                    new Map([['list_connections', createToolCallResponse('Result')]]),
                );
                const onToolActivity = vi.fn();
                const params = createLoopParams({
                    fetchFn: mockFetch,
                    onToolActivity,
                });

                await runAgenticLoop(params);

                const lastCall = onToolActivity.mock.calls[onToolActivity.mock.calls.length - 1][0];
                expect(lastCall[0].status).toBe('completed');
            });

            it('calls onToolActivity when tool errors', async () => {
                const mockFetch = createMockFetch(
                    [
                        createToolUseResponse([
                            { id: 't1', name: 'list_connections', input: {} },
                        ]),
                        createTextResponse('Error handled'),
                    ],
                    new Map([['list_connections', createToolCallResponse('Error', true)]]),
                );
                const onToolActivity = vi.fn();
                const params = createLoopParams({
                    fetchFn: mockFetch,
                    onToolActivity,
                });

                await runAgenticLoop(params);

                const lastCall = onToolActivity.mock.calls[onToolActivity.mock.calls.length - 1][0];
                expect(lastCall[0].status).toBe('error');
            });
        });

        // ---------------------------------------------------------------
        // Unknown-tool bail-out (issue #188)
        //
        // Defensive guard: if the LLM proposes only tool calls that
        // are not in availableTools, exit with a single, clear error
        // rather than feeding "Tool execution failed" results back to
        // the LLM N times.
        // ---------------------------------------------------------------

        describe('unknown-tool bail-out', () => {
            it('bails out when LLM calls a tool not in availableTools', async () => {
                const mockFetch = createMockFetch([
                    createToolUseResponse([
                        {
                            id: 'tool-1',
                            name: 'forbidden_tool',
                            input: {},
                        },
                    ]),
                    createTextResponse('Should not reach here'),
                ]);
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);

                expect(result.finalMessage.isError).toBe(true);
                expect(result.finalMessage.content).toBe(
                    UNKNOWN_TOOL_MESSAGE,
                );
            });

            it('does not call /mcp/tools/call for unknown tools', async () => {
                const mockFetch = createMockFetch([
                    createToolUseResponse([
                        {
                            id: 'tool-1',
                            name: 'forbidden_tool',
                            input: {},
                        },
                    ]),
                ]);
                const params = createLoopParams({ fetchFn: mockFetch });

                await runAgenticLoop(params);

                const toolCalls = (
                    mockFetch as ReturnType<typeof vi.fn>
                ).mock.calls.filter(c => c[0] === '/api/v1/mcp/tools/call');
                expect(toolCalls).toHaveLength(0);
            });

            it('exits in a single LLM iteration', async () => {
                // The loop must not keep calling the LLM after
                // detecting unknown tools. Provide only one LLM
                // response; if the loop iterates past it, the test
                // helper would supply an empty fallback response.
                const mockFetch = createMockFetch([
                    createToolUseResponse([
                        { id: 't1', name: 'unknown_a', input: {} },
                        { id: 't2', name: 'unknown_b', input: {} },
                    ]),
                ]);
                const params = createLoopParams({
                    maxIterations: 50,
                    fetchFn: mockFetch,
                });

                const result = await runAgenticLoop(params);

                const llmCalls = (
                    mockFetch as ReturnType<typeof vi.fn>
                ).mock.calls.filter(c => c[0] === '/api/v1/llm/chat');
                expect(llmCalls).toHaveLength(1);
                expect(result.finalMessage.content).toBe(
                    UNKNOWN_TOOL_MESSAGE,
                );
            });

            it('does not bail out when at least one tool is known', async () => {
                // If the LLM proposes a mix of known and unknown
                // tools, the loop should proceed normally; the
                // unknown call falls through to /mcp/tools/call and
                // the server returns its own error. This preserves
                // existing behaviour for partial mismatches.
                const mockFetch = createMockFetch(
                    [
                        createToolUseResponse([
                            { id: 't1', name: 'list_connections', input: {} },
                            { id: 't2', name: 'forbidden_tool', input: {} },
                        ]),
                        createTextResponse('Done'),
                    ],
                    new Map([
                        [
                            'list_connections',
                            createToolCallResponse('OK'),
                        ],
                        [
                            'forbidden_tool',
                            createToolCallResponse('Denied', true),
                        ],
                    ]),
                );
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);

                expect(result.finalMessage.content).toBe('Done');
                expect(result.finalMessage.isError).toBeUndefined();
                expect(result.finalMessage.activity).toHaveLength(2);
            });

            it('appends the bail-out message to API history', async () => {
                const mockFetch = createMockFetch([
                    createToolUseResponse([
                        {
                            id: 'tool-1',
                            name: 'forbidden_tool',
                            input: {},
                        },
                    ]),
                ]);
                const params = createLoopParams({
                    apiMessages: [{ role: 'user', content: 'Hi' }],
                    fetchFn: mockFetch,
                });

                const result = await runAgenticLoop(params);

                const last =
                    result.updatedApiMessages[
                        result.updatedApiMessages.length - 1
                    ];
                expect(last.role).toBe('assistant');
                expect(last.content).toBe(UNKNOWN_TOOL_MESSAGE);
            });
        });

        // ---------------------------------------------------------------
        // Repeated-failure circuit breaker (issue #268)
        //
        // Some tools pass the LLM's test_query validation but fail at
        // execution time with an "Access denied"-style error. Without a
        // breaker, the LLM retries indefinitely until the iteration
        // limit. The breaker trips after MAX_REPEATED_TOOL_FAILURES
        // identical (tool + error) failures.
        // ---------------------------------------------------------------

        describe('repeated-failure circuit breaker', () => {
            it('trips after MAX_REPEATED_TOOL_FAILURES identical failures', async () => {
                const accessDenied = 'Access denied for connection 7';
                // Always ask for query_database; the tool always fails
                // with the same error.
                const mockFetch = createMockFetch(
                    Array(50).fill(
                        createToolUseResponse([
                            {
                                id: 'q1',
                                name: 'query_database',
                                input: { query: 'SELECT 1' },
                            },
                        ]),
                    ),
                    new Map([
                        [
                            'query_database',
                            createToolCallResponse(accessDenied, true),
                        ],
                    ]),
                );
                const params = createLoopParams({
                    maxIterations: 50,
                    fetchFn: mockFetch,
                });

                const result = await runAgenticLoop(params);

                expect(result.finalMessage.isError).toBe(true);
                expect(result.finalMessage.content).toBe(
                    buildRepeatedToolFailureMessage(
                        'query_database',
                        accessDenied,
                    ),
                );
                expect(result.finalMessage.content).toContain(accessDenied);
            });

            it('stops the loop early, well before maxIterations', async () => {
                const accessDenied = 'Access denied';
                const mockFetch = createMockFetch(
                    Array(50).fill(
                        createToolUseResponse([
                            {
                                id: 'q1',
                                name: 'query_database',
                                input: { query: 'SELECT 1' },
                            },
                        ]),
                    ),
                    new Map([
                        [
                            'query_database',
                            createToolCallResponse(accessDenied, true),
                        ],
                    ]),
                );
                const params = createLoopParams({
                    maxIterations: 50,
                    fetchFn: mockFetch,
                });

                await runAgenticLoop(params);

                const llmCalls = (
                    mockFetch as ReturnType<typeof vi.fn>
                ).mock.calls.filter(c => c[0] === '/api/v1/llm/chat');
                // The breaker trips on the 3rd identical failure, so the
                // LLM is called exactly MAX_REPEATED_TOOL_FAILURES times,
                // far fewer than maxIterations would allow.
                expect(llmCalls).toHaveLength(MAX_REPEATED_TOOL_FAILURES);
                expect(llmCalls.length).toBeLessThan(50);
            });

            it('appends the breaker message to API history', async () => {
                const accessDenied = 'Access denied';
                const mockFetch = createMockFetch(
                    Array(50).fill(
                        createToolUseResponse([
                            {
                                id: 'q1',
                                name: 'query_database',
                                input: { query: 'SELECT 1' },
                            },
                        ]),
                    ),
                    new Map([
                        [
                            'query_database',
                            createToolCallResponse(accessDenied, true),
                        ],
                    ]),
                );
                const params = createLoopParams({
                    maxIterations: 50,
                    fetchFn: mockFetch,
                });

                const result = await runAgenticLoop(params);

                const last =
                    result.updatedApiMessages[
                        result.updatedApiMessages.length - 1
                    ];
                expect(last.role).toBe('assistant');
                expect(last.content).toBe(
                    buildRepeatedToolFailureMessage(
                        'query_database',
                        accessDenied,
                    ),
                );
            });

            it('trips via the catch path on repeated network failures', async () => {
                // The tool call endpoint always throws; the catch path
                // records identical errors that trip the breaker.
                const mockFetch = vi
                    .fn()
                    .mockImplementation(async (url: string) => {
                        if (url === '/api/v1/llm/chat') {
                            return {
                                ok: true,
                                json: () =>
                                    Promise.resolve(
                                        createToolUseResponse([
                                            {
                                                id: 'q1',
                                                name: 'query_database',
                                                input: { query: 'SELECT 1' },
                                            },
                                        ]),
                                    ),
                            };
                        }
                        if (url === '/api/v1/mcp/tools/call') {
                            throw new Error('Connection refused');
                        }
                        return { ok: false, text: () => Promise.resolve('') };
                    });
                const params = createLoopParams({
                    maxIterations: 50,
                    fetchFn: mockFetch,
                });

                const result = await runAgenticLoop(params);

                expect(result.finalMessage.isError).toBe(true);
                expect(result.finalMessage.content).toContain(
                    'Connection refused',
                );
                const llmCalls = (
                    mockFetch as ReturnType<typeof vi.fn>
                ).mock.calls.filter(c => c[0] === '/api/v1/llm/chat');
                expect(llmCalls).toHaveLength(MAX_REPEATED_TOOL_FAILURES);
            });

            it('does not trip when the same tool fails with different errors then succeeds', async () => {
                // query_database fails with two distinct errors, then
                // succeeds. No single (tool + error) signature reaches
                // the threshold, so the breaker must not trip.
                let toolCall = 0;
                let llmCall = 0;
                const mockFetch = vi
                    .fn()
                    .mockImplementation(async (url: string) => {
                        if (url === '/api/v1/llm/chat') {
                            llmCall++;
                            // The first three iterations request the
                            // tool; after the tool succeeds the LLM
                            // returns a final text response.
                            if (llmCall >= 4) {
                                return {
                                    ok: true,
                                    json: () =>
                                        Promise.resolve(
                                            createTextResponse('All good'),
                                        ),
                                };
                            }
                            return {
                                ok: true,
                                json: () =>
                                    Promise.resolve(
                                        createToolUseResponse([
                                            {
                                                id: 'q1',
                                                name: 'query_database',
                                                input: { query: 'SELECT 1' },
                                            },
                                        ]),
                                    ),
                            };
                        }
                        if (url === '/api/v1/mcp/tools/call') {
                            toolCall++;
                            if (toolCall === 1) {
                                return {
                                    ok: true,
                                    json: () =>
                                        Promise.resolve(
                                            createToolCallResponse(
                                                'Error A',
                                                true,
                                            ),
                                        ),
                                };
                            }
                            if (toolCall === 2) {
                                return {
                                    ok: true,
                                    json: () =>
                                        Promise.resolve(
                                            createToolCallResponse(
                                                'Error B',
                                                true,
                                            ),
                                        ),
                                };
                            }
                            return {
                                ok: true,
                                json: () =>
                                    Promise.resolve(
                                        createToolCallResponse('OK'),
                                    ),
                            };
                        }
                        return { ok: false, text: () => Promise.resolve('') };
                    });
                const params = createLoopParams({
                    maxIterations: 50,
                    fetchFn: mockFetch,
                });

                const result = await runAgenticLoop(params);

                expect(result.finalMessage.isError).toBeUndefined();
                expect(result.finalMessage.content).toBe('All good');
            });

            it('trips on a tool even when another tool succeeds in between', async () => {
                // test_query-style success interleaves with repeated
                // query_database failures. The interleaved success must
                // not reset the failing tool's counter.
                let llmCall = 0;
                const mockFetch = vi
                    .fn()
                    .mockImplementation(async (url: string, init?: RequestInit) => {
                        if (url === '/api/v1/llm/chat') {
                            llmCall++;
                            // Each iteration requests both a successful
                            // list_connections call and a failing
                            // query_database call.
                            return {
                                ok: true,
                                json: () =>
                                    Promise.resolve(
                                        createToolUseResponse([
                                            {
                                                id: `lc-${llmCall}`,
                                                name: 'list_connections',
                                                input: {},
                                            },
                                            {
                                                id: `qd-${llmCall}`,
                                                name: 'query_database',
                                                input: { query: 'SELECT 1' },
                                            },
                                        ]),
                                    ),
                            };
                        }
                        if (url === '/api/v1/mcp/tools/call') {
                            const body = JSON.parse(init?.body as string);
                            if (body.name === 'list_connections') {
                                return {
                                    ok: true,
                                    json: () =>
                                        Promise.resolve(
                                            createToolCallResponse('Conn A'),
                                        ),
                                };
                            }
                            return {
                                ok: true,
                                json: () =>
                                    Promise.resolve(
                                        createToolCallResponse(
                                            'Access denied',
                                            true,
                                        ),
                                    ),
                            };
                        }
                        return { ok: false, text: () => Promise.resolve('') };
                    });
                const params = createLoopParams({
                    maxIterations: 50,
                    fetchFn: mockFetch,
                });

                const result = await runAgenticLoop(params);

                expect(result.finalMessage.isError).toBe(true);
                expect(result.finalMessage.content).toBe(
                    buildRepeatedToolFailureMessage(
                        'query_database',
                        'Access denied',
                    ),
                );
                const llmCalls = (
                    mockFetch as ReturnType<typeof vi.fn>
                ).mock.calls.filter(c => c[0] === '/api/v1/llm/chat');
                expect(llmCalls).toHaveLength(MAX_REPEATED_TOOL_FAILURES);
            });
        });

        // ---------------------------------------------------------------
        // Module-level constants exposed for the orchestrator (issue #188)
        // ---------------------------------------------------------------

        // ---------------------------------------------------------------
        // Replies that would otherwise be lost or blank
        // ---------------------------------------------------------------

        describe('replies that would otherwise be lost or blank', () => {
            const thinkingOnly: LLMResponse = {
                content: [{ type: 'thinking' }],
                stop_reason: 'max_tokens',
            };

            /** A turn whose trailing query_database call was cut off. */
            function cutOffCall(text?: string, complete = false): LLMResponse {
                const content: LLMContentBlock[] = [];
                if (text) {
                    content.push({ type: 'text', text });
                }
                if (complete) {
                    content.push({
                        type: 'tool_use',
                        tool_use: {
                            id: 'done',
                            name: 'query_database',
                            input: { query: 'SELECT 1' },
                        },
                    });
                }
                content.push({
                    type: 'tool_use',
                    tool_use: { id: 'cut', name: 'query_database', input: {} },
                });
                return { content, stop_reason: 'max_tokens' };
            }

            function toolCalls(mockFetch: Mock<FetchFunction>): unknown[] {
                return mockFetch.mock.calls
                    .filter(([url]) => url === '/api/v1/mcp/tools/call')
                    .map(([, init]) => JSON.parse(init?.body as string));
            }

            function llmCallCount(mockFetch: Mock<FetchFunction>): number {
                return mockFetch.mock.calls
                    .filter(([url]) => url === '/api/v1/llm/chat').length;
            }

            /** Text blocks the next request would send, as the server sees them. */
            function nextRequestTexts(history: APIMessage[]): string[] {
                const init = buildChatRequestInit({
                    messages: [...history, { role: 'user', content: 'Next' }],
                    tools: createSampleTools(),
                    systemPrompt: 'system',
                });
                const body = JSON.parse(init.body as string) as {
                    messages: { content: { type: string; text?: string }[] }[];
                };
                return body.messages.flatMap(m => m.content)
                    .filter(b => b.type === 'text')
                    .map(b => b.text ?? '');
            }

            it('retries a turn that spent its whole budget thinking', async () => {
                const mockFetch = createMockFetch([
                    thinkingOnly,
                    createTextResponse('The answer.'),
                ]);
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);

                expect(llmCallCount(mockFetch)).toBe(2);
                expect(result.finalMessage.content).toBe('The answer.');
                expect(result.finalMessage.isError).toBeUndefined();
            });

            it('shows an error, not a blank reply, when the retry is cut off too', async () => {
                const mockFetch = createMockFetch([thinkingOnly, thinkingOnly]);
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);

                expect(llmCallCount(mockFetch)).toBe(2);
                expect(result.finalMessage.content).toBe(
                    NO_REPLY_TOKEN_BUDGET_MESSAGE,
                );
                expect(result.finalMessage.isError).toBe(true);
            });

            it('never sends an empty text block on the next message', async () => {
                const mockFetch = createMockFetch([thinkingOnly, thinkingOnly]);
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);
                const texts = nextRequestTexts(result.updatedApiMessages);

                expect(texts).toHaveLength(3);
                expect(texts.every(t => t.trim() !== '')).toBe(true);
            });

            it('shows text written alongside tool calls in the reply', async () => {
                const mockFetch = createMockFetch([
                    createToolUseResponse(
                        [{ id: 't1', name: 'list_connections', input: {} }],
                        'Found the outlier: hour 14.',
                    ),
                    createTextResponse('No alerts fired for it.'),
                ]);
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);

                expect(result.finalMessage.content).toBe(
                    'Found the outlier: hour 14.\n\nNo alerts fired for it.',
                );
                // The history already holds the earlier turn's blocks.
                expect(result.updatedApiMessages.at(-1)).toEqual({
                    role: 'assistant',
                    content: 'No alerts fired for it.',
                });
            });

            it('shows the earlier text when the last turn has none', async () => {
                const mockFetch = createMockFetch([
                    createToolUseResponse(
                        [{ id: 't1', name: 'list_connections', input: {} }],
                        'The write-up.',
                    ),
                    { content: [], stop_reason: 'end_turn' },
                ]);
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);

                expect(result.finalMessage.content).toBe('The write-up.');
                expect(result.finalMessage.isError).toBeUndefined();
                expect(result.updatedApiMessages.at(-1)).toEqual({
                    role: 'assistant',
                    content: 'The write-up.',
                });
            });

            it('marks earlier text as unfinished when the last turn is cut off', async () => {
                const mockFetch = createMockFetch([
                    createToolUseResponse(
                        [{ id: 't1', name: 'list_connections', input: {} }],
                        'The write-up.',
                    ),
                    thinkingOnly,
                    thinkingOnly,
                ]);
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);

                expect(result.finalMessage.content).toBe(
                    `The write-up.\n\n${REPLY_CUT_OFF_NOTE}`,
                );
                expect(result.finalMessage.isError).toBeUndefined();
            });

            it('keeps the cut-off note out of the history sent to the model', async () => {
                const mockFetch = createMockFetch([
                    createToolUseResponse(
                        [{ id: 't1', name: 'list_connections', input: {} }],
                        'The write-up.',
                    ),
                    thinkingOnly,
                    thinkingOnly,
                ]);
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);
                const texts = nextRequestTexts(result.updatedApiMessages);

                expect(result.finalMessage.content)
                    .toContain(REPLY_CUT_OFF_NOTE);
                expect(result.updatedApiMessages.at(-1)).toEqual({
                    role: 'assistant',
                    content: 'The write-up.',
                });
                expect(texts.some(t => t.includes(REPLY_CUT_OFF_NOTE)))
                    .toBe(false);
            });

            it('notes a reply the output limit stopped mid-text', async () => {
                const mockFetch = createMockFetch([{
                    content: [{ type: 'text', text: 'The cause is the' }],
                    stop_reason: 'max_tokens',
                }]);
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);

                // The text is kept, not retried away.
                expect(llmCallCount(mockFetch)).toBe(1);
                expect(result.finalMessage.content).toBe(
                    `The cause is the\n\n${REPLY_CUT_OFF_NOTE}`,
                );
                expect(result.finalMessage.isError).toBeUndefined();
                expect(result.updatedApiMessages.at(-1)).toEqual({
                    role: 'assistant',
                    content: 'The cause is the',
                });
            });

            it('closes an open sql fence before the cut-off note', async () => {
                const cut = 'Run this:\n\n```sql\nSELECT relname\nFROM';
                const mockFetch = createMockFetch([{
                    content: [{ type: 'text', text: cut }],
                    stop_reason: 'max_tokens',
                }]);
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);

                expect(result.finalMessage.content).toBe(
                    `${cut}\n\`\`\`\n\n${REPLY_CUT_OFF_NOTE}`,
                );
                // The model's own text goes back unchanged.
                expect(result.updatedApiMessages.at(-1)).toEqual({
                    role: 'assistant',
                    content: cut,
                });
            });

            it('notes mid-text cut-off after text from earlier turns', async () => {
                const mockFetch = createMockFetch([
                    createToolUseResponse(
                        [{ id: 't1', name: 'list_connections', input: {} }],
                        'Found the outlier.',
                    ),
                    {
                        content: [{ type: 'text', text: 'It started at' }],
                        stop_reason: 'max_tokens',
                    },
                ]);
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);

                expect(result.finalMessage.content).toBe(
                    'Found the outlier.\n\nIt started at\n\n'
                        + REPLY_CUT_OFF_NOTE,
                );
                expect(result.updatedApiMessages.at(-1)).toEqual({
                    role: 'assistant',
                    content: 'It started at',
                });
            });

            it('adds no note to a reply that ended normally', async () => {
                const mockFetch = createMockFetch([
                    createToolUseResponse(
                        [{ id: 't1', name: 'list_connections', input: {} }],
                        'Found the outlier.',
                    ),
                    createTextResponse('It started at 14:00.'),
                ]);
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);

                expect(result.finalMessage.content).toBe(
                    'Found the outlier.\n\nIt started at 14:00.',
                );
                expect(result.finalMessage.content)
                    .not.toContain(REPLY_CUT_OFF_NOTE);
            });

            it('skips a trailing tool call cut off by max_tokens', async () => {
                const mockFetch = createMockFetch([
                    cutOffCall('Checking.', true),
                    createTextResponse('Done.'),
                ]);
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);

                expect(toolCalls(mockFetch)).toEqual([
                    { name: 'query_database', arguments: { query: 'SELECT 1' } },
                ]);
                expect(result.finalMessage.content).toBe('Checking.\n\nDone.');
                expect(result.finalMessage.activity).toHaveLength(1);
                const assistantTurn = result.updatedApiMessages[1]
                    .content as LLMContentBlock[];
                expect(assistantTurn.map(b => b.tool_use?.id ?? b.type))
                    .toEqual(['text', 'done']);
            });

            it('retries when a cut-off call leaves only lead-in text', async () => {
                const mockFetch = createMockFetch([
                    cutOffCall('Let me check.'),
                    createTextResponse('The answer.'),
                ]);
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);

                expect(toolCalls(mockFetch)).toEqual([]);
                expect(llmCallCount(mockFetch)).toBe(2);
                expect(result.finalMessage.content).toBe('The answer.');
            });

            it('keeps lead-in text and notes the cut-off when the retry fails too', async () => {
                const mockFetch = createMockFetch([
                    cutOffCall('Let me check.'),
                    cutOffCall('Let me check.'),
                ]);
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);

                expect(toolCalls(mockFetch)).toEqual([]);
                expect(result.finalMessage.content).toBe(
                    `Let me check.\n\n${REPLY_CUT_OFF_NOTE}`,
                );
                expect(result.updatedApiMessages.at(-1)).toEqual({
                    role: 'assistant',
                    content: 'Let me check.',
                });
            });

            it('does not count cut-off calls toward the repeated-failure breaker', async () => {
                const llmFetch = createMockFetch([
                    cutOffCall(undefined, true),
                    cutOffCall(undefined, true),
                    cutOffCall(undefined, true),
                    createTextResponse('All done.'),
                ]);
                // An empty query is what the server rejects.
                const mockFetch = vi.fn<FetchFunction>(async (url, init) => {
                    if (url === '/api/v1/mcp/tools/call') {
                        const body = JSON.parse(init?.body as string);
                        const failed = !body.arguments?.query;
                        return stubResponse({
                            ok: true,
                            json: () => Promise.resolve(createToolCallResponse(
                                failed ? 'query is required' : 'ok', failed,
                            )),
                            text: () => Promise.resolve(''),
                        });
                    }
                    return llmFetch(url, init);
                });
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);

                expect(toolCalls(mockFetch)).toHaveLength(3);
                expect(result.finalMessage.isError).toBeUndefined();
                expect(result.finalMessage.content).toBe('All done.');
            });
        });

        describe('error replies keep text from earlier turns', () => {
            const finding = 'Found the outlier: hour 14.';

            /** A turn that writes a finding and calls a tool. */
            function findingTurn(
                name = 'list_connections',
                input: Record<string, unknown> = {},
            ): LLMResponse {
                return createToolUseResponse(
                    [{ id: 't1', name, input }],
                    finding,
                );
            }

            /** Fetch that serves the given LLM turns, then `rest`. */
            function fetchThen(
                turns: LLMResponse[],
                rest: () => Promise<Response>,
            ): Mock<FetchFunction> {
                const served = createMockFetch(turns);
                let llmCalls = 0;
                return vi.fn<FetchFunction>(async (url, init) => {
                    if (url === '/api/v1/llm/chat' && llmCalls++ >= turns.length) {
                        return rest();
                    }
                    return served(url, init);
                });
            }

            it('keeps the text before the unknown-tool message', async () => {
                const mockFetch = createMockFetch([
                    findingTurn(),
                    createToolUseResponse(
                        [{ id: 't2', name: 'drop_database', input: {} }],
                        'Let me fix it.',
                    ),
                ]);
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);

                expect(result.finalMessage.isError).toBe(true);
                expect(result.finalMessage.content).toEqual([
                    { type: 'text', text: `${finding}\n\nLet me fix it.` },
                    { type: 'text', text: UNKNOWN_TOOL_MESSAGE },
                ]);
                expect(result.updatedApiMessages.at(-1)).toEqual({
                    role: 'assistant',
                    content: UNKNOWN_TOOL_MESSAGE,
                });
            });

            it('shows only the unknown-tool message when there is no text', async () => {
                const mockFetch = createMockFetch([
                    createToolUseResponse([
                        { id: 't1', name: 'drop_database', input: {} },
                    ]),
                ]);
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);

                expect(result.finalMessage.content).toBe(UNKNOWN_TOOL_MESSAGE);
            });

            it('keeps the text before the repeated-failure message', async () => {
                const denied = 'Access denied';
                const mockFetch = createMockFetch(
                    Array(MAX_REPEATED_TOOL_FAILURES).fill(findingTurn(
                        'query_database',
                        { query: 'SELECT 1' },
                    )),
                    new Map([
                        ['query_database', createToolCallResponse(denied, true)],
                    ]),
                );
                const params = createLoopParams({ fetchFn: mockFetch });

                const result = await runAgenticLoop(params);
                const breaker = buildRepeatedToolFailureMessage(
                    'query_database',
                    denied,
                );

                expect(result.finalMessage.isError).toBe(true);
                expect(result.finalMessage.content).toEqual([
                    {
                        type: 'text',
                        text: [finding, finding, finding].join('\n\n'),
                    },
                    { type: 'text', text: breaker },
                ]);
                expect(result.updatedApiMessages.at(-1)).toEqual({
                    role: 'assistant',
                    content: breaker,
                });
            });

            it('keeps the text before the iteration-limit message', async () => {
                const mockFetch = createMockFetch(
                    [findingTurn(), createToolUseResponse([
                        { id: 't2', name: 'list_connections', input: {} },
                    ])],
                );
                const params = createLoopParams({
                    maxIterations: 2,
                    fetchFn: mockFetch,
                });

                const result = await runAgenticLoop(params);

                expect(result.finalMessage.isError).toBe(true);
                expect(result.finalMessage.content).toEqual([
                    { type: 'text', text: finding },
                    { type: 'text', text: ITERATION_LIMIT_MESSAGE },
                ]);
                expect(result.updatedApiMessages.at(-1)).toEqual({
                    role: 'assistant',
                    content: ITERATION_LIMIT_MESSAGE,
                });
            });

            it('attaches the text to a failed LLM request', async () => {
                const mockFetch = fetchThen([findingTurn()], async () =>
                    stubResponse({
                        ok: false,
                        json: () => Promise.reject(new Error('unused')),
                        text: () => Promise.resolve('Rate limit exceeded'),
                    }));
                const params = createLoopParams({ fetchFn: mockFetch });

                const error = await runAgenticLoop(params).catch(e => e);

                expect(error).toBeInstanceOf(ChatLoopError);
                expect(error.message).toBe(
                    'LLM request failed: Rate limit exceeded',
                );
                expect(error.interimText).toBe(finding);
            });

            it('attaches the tool targets to a failed request', async () => {
                const mockFetch = fetchThen(
                    [findingTurn('query_database', {
                        query: 'SELECT 1',
                        connection_id: 3,
                        database_name: 'app',
                    })],
                    () => Promise.reject(new Error('Network down')),
                );
                const params = createLoopParams({ fetchFn: mockFetch });

                const error = await runAgenticLoop(params).catch(e => e);

                expect(error).toBeInstanceOf(ChatLoopError);
                expect(error.activity).toHaveLength(1);
                expect(error.activity[0]).toMatchObject({
                    name: 'query_database',
                    connectionId: 3,
                    databaseName: 'app',
                });
            });

            it('attaches the text to a network failure', async () => {
                const mockFetch = fetchThen([findingTurn()], () =>
                    Promise.reject(new Error('Network down')));
                const params = createLoopParams({ fetchFn: mockFetch });

                const error = await runAgenticLoop(params).catch(e => e);

                expect(error).toBeInstanceOf(ChatLoopError);
                expect(error.message).toBe('Network down');
                expect(error.interimText).toBe(finding);
            });

            it('throws a plain error when no text was written yet', async () => {
                const mockFetch = vi.fn<FetchFunction>(() =>
                    Promise.reject(new Error('Network down')));
                const params = createLoopParams({ fetchFn: mockFetch });

                const error = await runAgenticLoop(params).catch(e => e);

                expect(error).not.toBeInstanceOf(ChatLoopError);
                expect(error.message).toBe('Network down');
            });

            it('still throws AbortError when cancelled after text', async () => {
                const mockFetch = fetchThen([findingTurn()], () => {
                    const abort = new Error('Aborted');
                    abort.name = 'AbortError';
                    return Promise.reject(abort);
                });
                const params = createLoopParams({ fetchFn: mockFetch });

                const error = await runAgenticLoop(params).catch(e => e);

                expect(error).not.toBeInstanceOf(ChatLoopError);
                expect(error.name).toBe('AbortError');
            });
        });

        describe('exported constants', () => {
            it('exports a non-empty NO_MCP_PRIVILEGES_MESSAGE', () => {
                expect(NO_MCP_PRIVILEGES_MESSAGE.length).toBeGreaterThan(0);
                expect(NO_MCP_PRIVILEGES_MESSAGE).toContain('permission');
            });

            it('exports a non-empty UNKNOWN_TOOL_MESSAGE', () => {
                expect(UNKNOWN_TOOL_MESSAGE.length).toBeGreaterThan(0);
                expect(UNKNOWN_TOOL_MESSAGE).toContain('tools');
            });

            it('exports MAX_REPEATED_TOOL_FAILURES as a positive integer', () => {
                expect(MAX_REPEATED_TOOL_FAILURES).toBe(3);
                expect(Number.isInteger(MAX_REPEATED_TOOL_FAILURES)).toBe(true);
            });

            it('buildRepeatedToolFailureMessage names the tool and includes the error', () => {
                const msg = buildRepeatedToolFailureMessage(
                    'query_database',
                    'Access denied',
                );
                expect(msg).toContain('query_database');
                expect(msg).toContain('Access denied');
                expect(msg).toContain('administrator');
            });
        });
    });
});
