/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import {
    CONTINUE_REPORT_INSTRUCTION,
    MAX_REPORT_CONTINUATIONS,
    REPORT_CUT_OFF_NOTICE,
    appendCutOffNotice,
    joinContinuation,
    openFenceCloser,
    runAgenticLoop,
    trimToWordBoundary,
    type AgenticLoopOptions,
} from '../agenticLoop';
import type { LLMContentBlock, ToolResult } from '../../types/llm';
import { pinToolConnection } from '../pinToolConnection';

// Mock dependencies
vi.mock('../apiClient', () => ({
    apiFetch: vi.fn(),
}));

vi.mock('../toolDisplayNames', () => ({
    getToolDisplayName: vi.fn((name: string) => {
        const displayNames: Record<string, string> = {
            query_database: 'Querying database',
            get_schema_info: 'Inspecting schema',
        };
        return displayNames[name] || name;
    }),
}));

vi.mock('../textHelpers', () => ({
    stripPreamble: vi.fn((text: string) => text),
}));

import { apiFetch } from '../apiClient';
import { stripPreamble } from '../textHelpers';

const mockApiFetch = apiFetch as ReturnType<typeof vi.fn>;
const mockStripPreamble = stripPreamble as ReturnType<typeof vi.fn>;

describe('runAgenticLoop', () => {
    const createMockResponse = (
        data: unknown,
        ok = true,
    ): Partial<Response> => ({
        ok,
        json: vi.fn().mockResolvedValue(data),
        text: vi.fn().mockResolvedValue(JSON.stringify(data)),
    });

    const baseOptions: AgenticLoopOptions = {
        messages: [{ role: 'user', content: 'Test query' }],
        tools: [],
        systemPrompt: 'You are a helpful assistant.',
        maxIterations: 5,
    };

    beforeEach(() => {
        vi.clearAllMocks();
        mockStripPreamble.mockImplementation((text: string) => text);
    });

    afterEach(() => {
        vi.restoreAllMocks();
    });

    describe('simple text responses', () => {
        it('returns final text response when no tools are requested', async () => {
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [{ type: 'text', text: 'Hello, how can I help?' }],
                }),
            );

            const { text: result } = await runAgenticLoop(baseOptions);

            expect(result).toBe('Hello, how can I help?');
        });

        it('joins multiple text blocks', async () => {
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [
                        { type: 'text', text: 'First part.' },
                        { type: 'text', text: 'Second part.' },
                    ],
                }),
            );

            const { text: result } = await runAgenticLoop(baseOptions);

            expect(result).toBe('First part.\nSecond part.');
        });

        it('rejects when there is no text content', async () => {
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({ content: [] }),
            );

            await expect(runAgenticLoop(baseOptions)).rejects.toThrow(
                'returned no report',
            );
        });

        it('rejects undefined content without crashing', async () => {
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({}),
            );

            await expect(runAgenticLoop(baseOptions)).rejects.toThrow(
                'returned no report',
            );
        });

        it('strips preamble from final response', async () => {
            mockStripPreamble.mockReturnValue('## Stripped content');
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [{ type: 'text', text: 'Preamble here\n## Stripped content' }],
                }),
            );

            const { text: result } = await runAgenticLoop(baseOptions);

            expect(mockStripPreamble).toHaveBeenCalledWith('Preamble here\n## Stripped content');
            expect(result).toBe('## Stripped content');
        });
    });

    describe('tool execution loop', () => {
        it('executes tool and continues loop', async () => {
            // First call: LLM requests a tool
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [
                        {
                            type: 'tool_use',
                            tool_use: {
                                id: 'tool-1',
                                name: 'query_database',
                                input: { query: 'SELECT 1' },
                            },
                        },
                    ],
                }),
            );

            // Tool execution
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [{ text: 'Query result: 1' }],
                }),
            );

            // Second call: LLM returns final response
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [{ type: 'text', text: 'The result is 1.' }],
                }),
            );

            const { text: result } = await runAgenticLoop(baseOptions);

            expect(result).toBe('The result is 1.');
            expect(mockApiFetch).toHaveBeenCalledTimes(3);
        });

        it('handles multiple tool calls in one response', async () => {
            // First call: LLM requests multiple tools
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [
                        { type: 'tool_use', tool_use: { id: 'tool-1', name: 'query_database', input: {} } },
                        { type: 'tool_use', tool_use: { id: 'tool-2', name: 'get_schema_info', input: {} } },
                    ],
                }),
            );

            // Tool executions
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({ content: [{ text: 'Result 1' }] }),
            );
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({ content: [{ text: 'Result 2' }] }),
            );

            // Final response
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [{ type: 'text', text: 'Combined analysis.' }],
                }),
            );

            const { text: result } = await runAgenticLoop(baseOptions);

            expect(result).toBe('Combined analysis.');
            expect(mockApiFetch).toHaveBeenCalledTimes(4);
        });

        it('replays the provider signature on a tool_use block unchanged', async () => {
            // Gemini rejects the next request unless the opaque signature on
            // a function call is echoed back verbatim (#425).
            const signature = 'opaque-thought-signature-abc123';
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [
                        {
                            type: 'tool_use',
                            tool_use: {
                                id: 'tool-1',
                                name: 'query_database',
                                input: {},
                                signature,
                            },
                        },
                    ],
                }),
            );
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({ content: [{ type: 'text', text: '1' }] }),
            );
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [{ type: 'text', text: 'Done.' }],
                }),
            );

            // Fresh history: baseOptions.messages is mutated in place by
            // the loop, so earlier tests leave assistant turns behind.
            await runAgenticLoop({
                ...baseOptions,
                messages: [{ role: 'user', content: 'Test query' }],
            });

            const secondChat = mockApiFetch.mock.calls[2];
            expect(secondChat[0]).toBe('/api/v1/llm/chat');
            const body = JSON.parse(secondChat[1].body as string);
            const assistantMsg = body.messages.find(
                (m: { role: string }) => m.role === 'assistant',
            );
            const toolUseBlock = (
                assistantMsg.content as Array<{ type: string; tool_use?: { signature?: string } }>
            ).find(b => b.type === 'tool_use');
            expect(toolUseBlock?.tool_use?.signature).toBe(signature);
        });

        it('handles tool execution errors gracefully', async () => {
            // First call: LLM requests a tool
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [
                        { type: 'tool_use', tool_use: { id: 'tool-1', name: 'query_database', input: {} } },
                    ],
                }),
            );

            // Tool execution fails
            mockApiFetch.mockRejectedValueOnce(new Error('Tool failed'));

            // LLM handles error and returns response
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [{ type: 'text', text: 'Error occurred.' }],
                }),
            );

            const { text: result } = await runAgenticLoop(baseOptions);

            expect(result).toBe('Error occurred.');
        });

        it('handles tool returning isError flag', async () => {
            // First call: LLM requests a tool
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [
                        { type: 'tool_use', tool_use: { id: 'tool-1', name: 'query_database', input: {} } },
                    ],
                }),
            );

            // Tool returns with isError
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    isError: true,
                    content: [{ text: 'Database connection failed' }],
                }),
            );

            // Final response
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [{ type: 'text', text: 'I encountered an error.' }],
                }),
            );

            const { text: result } = await runAgenticLoop(baseOptions);

            expect(result).toBe('I encountered an error.');
        });

        it('handles tool with no data returned', async () => {
            // First call: LLM requests a tool
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [
                        { type: 'tool_use', tool_use: { id: 'tool-1', name: 'query_database', input: {} } },
                    ],
                }),
            );

            // Tool returns empty content
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({ content: [] }),
            );

            // Final response
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [{ type: 'text', text: 'No data was returned.' }],
                }),
            );

            const { text: result } = await runAgenticLoop(baseOptions);

            expect(result).toBe('No data was returned.');
        });

        const runOneToolCall = async (
            options: AgenticLoopOptions,
            executes = true,
        ) => {
            const input = { connection_id: 99, query: 'SELECT 1' };
            mockApiFetch.mockResolvedValueOnce(createMockResponse({
                content: [{
                    type: 'tool_use',
                    tool_use: { id: 't1', name: 'query_database', input },
                }],
            }));
            if (executes) {
                mockApiFetch.mockResolvedValueOnce(createMockResponse({
                    content: [{ text: 'ok' }],
                }));
            }
            mockApiFetch.mockResolvedValueOnce(createMockResponse({
                content: [{ type: 'text', text: 'Done.' }],
            }));
            const messages: AgenticLoopOptions['messages'] = [
                { role: 'user', content: 'Test query' },
            ];
            await runAgenticLoop({ ...options, messages });
            const call = mockApiFetch.mock.calls.find(
                ([path]) => path === '/api/v1/mcp/tools/call',
            );
            return {
                sent: call
                    ? JSON.parse((call[1] as { body: string }).body)
                    : undefined,
                replayed: messages[1].content as LLMContentBlock[],
                result: (messages[2].content as ToolResult[])[0],
            };
        };

        it('sends the arguments prepareToolInput returns', async () => {
            const prepareToolInput = vi.fn(
                (_name: string, input?: Record<string, unknown>) =>
                    ({ ...input, connection_id: 7 }),
            );
            const { sent, replayed, result } = await runOneToolCall({
                ...baseOptions,
                prepareToolInput,
            });

            expect(prepareToolInput).toHaveBeenCalledWith(
                'query_database',
                { connection_id: 99, query: 'SELECT 1' },
            );
            expect(sent).toEqual({
                name: 'query_database',
                arguments: { connection_id: 7, query: 'SELECT 1' },
            });
            // The model's own block is replayed unaltered.
            expect(replayed[0].tool_use?.input)
                .toEqual({ connection_id: 99, query: 'SELECT 1' });
            expect(result.text)
                .toBe('Note: this call ran with connection_id=7.\n\nok');
        });

        it('notes an argument prepareToolInput removed', async () => {
            const { sent, result } = await runOneToolCall({
                ...baseOptions,
                prepareToolInput: (_name, input) => {
                    const { query, ...rest } = input ?? {};
                    return { ...rest, connection_id: 7, other: query };
                },
            });

            expect(sent.arguments)
                .toEqual({ connection_id: 7, other: 'SELECT 1' });
            expect(result.text).toBe('Note: this call ran with '
                + 'connection_id=7, other="SELECT 1", query removed.\n\nok');
        });

        it('notes an argument pinToolConnection drops', async () => {
            const { sent, result } = await runOneToolCall({
                ...baseOptions,
                prepareToolInput: pinToolConnection([{
                    name: 'query_database',
                    description: 'Run a query',
                    inputSchema: {
                        type: 'object',
                        properties: { connection_id: { type: 'integer' } },
                        required: [],
                    },
                }], 7),
            });

            expect(sent.arguments).toEqual({ connection_id: 7 });
            expect(result.text).toBe('Note: this call ran with '
                + 'connection_id=7, query removed.\n\nok');
        });

        it('adds no note when prepareToolInput changes nothing', async () => {
            const { result } = await runOneToolCall({
                ...baseOptions,
                prepareToolInput: (_name, input) => input,
            });

            expect(result.text).toBe('ok');
        });

        it('refuses a tool that was not offered with onlyOfferedTools',
            async () => {
                const { sent, result } = await runOneToolCall({
                    ...baseOptions,
                    tools: [{
                        name: 'get_schema_info',
                        description: '',
                        inputSchema: {
                            type: 'object', properties: {}, required: [],
                        },
                    }],
                    onlyOfferedTools: true,
                }, false);

                expect(sent).toBeUndefined();
                expect(result.is_error).toBe(true);
                expect(result.text).toContain('not available');
            });

        it('sends the model arguments unchanged without prepareToolInput',
            async () => {
                const { sent } = await runOneToolCall(baseOptions);

                expect(sent).toEqual({
                    name: 'query_database',
                    arguments: { connection_id: 99, query: 'SELECT 1' },
                });
            });
    });

    describe('iteration limit', () => {
        it('throws error when max iterations exceeded', async () => {
            const options: AgenticLoopOptions = {
                ...baseOptions,
                maxIterations: 2,
            };

            // Both iterations return tool requests
            mockApiFetch.mockResolvedValue(
                createMockResponse({
                    content: [
                        { type: 'tool_use', tool_use: { id: 'tool-1', name: 'query_database', input: {} } },
                    ],
                }),
            );

            await expect(runAgenticLoop(options)).rejects.toThrow(
                'Analysis exceeded maximum iterations',
            );
        });
    });

    describe('API error handling', () => {
        it('throws error when LLM API returns non-ok response', async () => {
            mockApiFetch.mockResolvedValueOnce({
                ok: false,
                text: vi.fn().mockResolvedValue('Internal server error'),
            });

            await expect(runAgenticLoop(baseOptions)).rejects.toThrow(
                'Analysis request failed: Internal server error',
            );
        });
    });

    describe('callbacks', () => {
        it('calls onActiveTools with tool names during execution', async () => {
            const onActiveTools = vi.fn();

            // First call: LLM requests a tool
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [
                        { type: 'tool_use', tool_use: { id: 'tool-1', name: 'query_database', input: {} } },
                    ],
                }),
            );

            // Tool execution
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({ content: [{ text: 'Result' }] }),
            );

            // Final response
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [{ type: 'text', text: 'Done.' }],
                }),
            );

            await runAgenticLoop({ ...baseOptions, onActiveTools });

            expect(onActiveTools).toHaveBeenCalledWith(['Querying database']);
            expect(onActiveTools).toHaveBeenCalledWith([]);
        });

        it('calls onActiveTools with empty array on final response', async () => {
            const onActiveTools = vi.fn();

            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [{ type: 'text', text: 'Hello' }],
                }),
            );

            await runAgenticLoop({ ...baseOptions, onActiveTools });

            expect(onActiveTools).toHaveBeenCalledWith([]);
        });

        it('calls onProgress with single tool message', async () => {
            const onProgress = vi.fn();

            // First call: LLM requests a tool
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [
                        { type: 'tool_use', tool_use: { id: 'tool-1', name: 'query_database', input: {} } },
                    ],
                }),
            );

            // Tool execution
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({ content: [{ text: 'Result' }] }),
            );

            // Final response
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [{ type: 'text', text: 'Done.' }],
                }),
            );

            await runAgenticLoop({ ...baseOptions, onProgress });

            expect(onProgress).toHaveBeenCalledWith('Querying database...');
            expect(onProgress).toHaveBeenCalledWith('Analyzing results...');
        });

        it('calls onProgress with multiple tools message', async () => {
            const onProgress = vi.fn();

            // First call: LLM requests multiple tools
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [
                        { type: 'tool_use', tool_use: { id: 'tool-1', name: 'query_database', input: {} } },
                        { type: 'tool_use', tool_use: { id: 'tool-2', name: 'get_schema_info', input: {} } },
                    ],
                }),
            );

            // Tool executions
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({ content: [{ text: 'Result 1' }] }),
            );
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({ content: [{ text: 'Result 2' }] }),
            );

            // Final response
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [{ type: 'text', text: 'Done.' }],
                }),
            );

            await runAgenticLoop({ ...baseOptions, onProgress });

            expect(onProgress).toHaveBeenCalledWith('Running 2 tools...');
        });

        it('deduplicates tool names in onActiveTools', async () => {
            const onActiveTools = vi.fn();

            // LLM requests same tool twice
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [
                        { type: 'tool_use', tool_use: { id: 'tool-1', name: 'query_database', input: {} } },
                        { type: 'tool_use', tool_use: { id: 'tool-2', name: 'query_database', input: {} } },
                    ],
                }),
            );

            // Tool executions
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({ content: [{ text: 'Result 1' }] }),
            );
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({ content: [{ text: 'Result 2' }] }),
            );

            // Final response
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [{ type: 'text', text: 'Done.' }],
                }),
            );

            await runAgenticLoop({ ...baseOptions, onActiveTools });

            // Should only have one unique tool name
            expect(onActiveTools).toHaveBeenCalledWith(['Querying database']);
        });
    });

    describe('message building', () => {
        it('sends correct initial request body', async () => {
            const tools = [
                {
                    name: 'test_tool',
                    description: 'A test tool',
                    inputSchema: { type: 'object', properties: {}, required: [] },
                },
            ];

            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [{ type: 'text', text: 'Response' }],
                }),
            );

            // Use a fresh messages array so the assertion is not affected
            // by mutation from other tests that share baseOptions.messages
            // (the loop pushes assistant/tool turns onto the array).
            await runAgenticLoop({
                ...baseOptions,
                messages: [{ role: 'user', content: 'Test query' }],
                tools,
            });

            expect(mockApiFetch).toHaveBeenCalledWith('/api/v1/llm/chat', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({
                    messages: [
                        {
                            role: 'user',
                            content: [
                                { type: 'text', text: 'Test query' },
                            ],
                        },
                    ],
                    tools: [
                        {
                            name: 'test_tool',
                            description: 'A test tool',
                            input_schema: {
                                type: 'object',
                                properties: {},
                                required: [],
                            },
                        },
                    ],
                    system_prompt: baseOptions.systemPrompt,
                }),
            });
        });

        it('sends tools with a snake_case input_schema key, not the internal camelCase inputSchema (issue #370)', async () => {
            // Regression guard: the library `llm/proxy` chat endpoint
            // decodes tools into a struct tagged `json:"input_schema"`.
            // Sending the app's internal camelCase `inputSchema` field
            // verbatim causes the schema to silently unmarshal to nil, and
            // Anthropic rejects the resulting empty schema. This exercises
            // the Server/Query/Alert analysis call site. See issue #370.
            const tools = [
                {
                    name: 'test_tool',
                    description: 'A test tool',
                    inputSchema: { type: 'object', properties: {}, required: [] },
                },
            ];

            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [{ type: 'text', text: 'Response' }],
                }),
            );

            await runAgenticLoop({
                ...baseOptions,
                messages: [{ role: 'user', content: 'Test query' }],
                tools,
            });

            const call = mockApiFetch.mock.calls[0];
            const body = JSON.parse(call[1].body as string);

            expect(body.tools.length).toBe(1);
            expect(body.tools[0].input_schema).toBeDefined();
            expect(body.tools[0].inputSchema).toBeUndefined();
        });

        it('omits tools from request when tools array is empty', async () => {
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [{ type: 'text', text: 'Response' }],
                }),
            );

            await runAgenticLoop({ ...baseOptions, tools: [] });

            const call = mockApiFetch.mock.calls[0];
            const body = JSON.parse(call[1].body as string);

            expect(body.tools).toBeUndefined();
        });

        it('handles tool_use with missing id', async () => {
            // First call: LLM requests a tool without id
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [
                        { type: 'tool_use', tool_use: { name: 'query_database', input: {} } },
                    ],
                }),
            );

            // Tool execution
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({ content: [{ text: 'Result' }] }),
            );

            // Final response
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [{ type: 'text', text: 'Done.' }],
                }),
            );

            const { text: result } = await runAgenticLoop(baseOptions);

            expect(result).toBe('Done.');
        });

        it('handles tool_use with missing name', async () => {
            // First call: LLM requests a tool without name
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [
                        { type: 'tool_use', tool_use: { id: 'tool-1', input: {} } },
                    ],
                }),
            );

            // Tool execution
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({ content: [{ text: 'Result' }] }),
            );

            // Final response
            mockApiFetch.mockResolvedValueOnce(
                createMockResponse({
                    content: [{ type: 'text', text: 'Done.' }],
                }),
            );

            const { text: result } = await runAgenticLoop(baseOptions);

            expect(result).toBe('Done.');
        });
    });
});

// ---------------------------------------------------------------------------
// One-shot SQL self-repair (issue #532)
// ---------------------------------------------------------------------------

describe('runAgenticLoop SQL self-repair', () => {
    const textResponse = (text: string) => ({
        ok: true,
        json: vi.fn().mockResolvedValue({
            content: [{ type: 'text', text }],
        }),
        text: vi.fn().mockResolvedValue(''),
    });

    const report = '## Findings\n\n```sql\nSELECT total_ram FROM t;\n```';

    const invalidResult = {
        valid: false,
        total_statements: 1,
        statements: [{
            query: 'SELECT total_ram FROM t;',
            status: 'invalid' as const,
            error: 'column "total_ram" does not exist',
        }],
    };

    const validResult = {
        valid: true,
        total_statements: 1,
        statements: [{
            query: 'SELECT 1;',
            status: 'valid' as const,
            error: '',
        }],
    };

    const options = (extra: Partial<AgenticLoopOptions> = {}) => ({
        messages: [{ role: 'user', content: 'Analyse' }],
        tools: [],
        systemPrompt: 'prompt',
        maxIterations: 5,
        ...extra,
    });

    beforeEach(() => {
        vi.clearAllMocks();
        mockStripPreamble.mockImplementation((text: string) => text);
    });

    it('returns the text unchanged when no validator is supplied', async () => {
        mockApiFetch.mockResolvedValueOnce(textResponse(report));

        expect((await runAgenticLoop(options())).text).toBe(report);
        expect(mockApiFetch).toHaveBeenCalledTimes(1);
    });

    it('returns the text unchanged when there are no SQL blocks', async () => {
        const validator = vi.fn();
        mockApiFetch.mockResolvedValueOnce(textResponse('No SQL here'));

        const { text: result } = await runAgenticLoop(
            options({ validateSqlBlocks: validator }),
        );

        expect(result).toBe('No SQL here');
        expect(validator).not.toHaveBeenCalled();
    });

    it('returns the text unchanged when every block validates', async () => {
        const validator = vi.fn().mockResolvedValue(validResult);
        mockApiFetch.mockResolvedValueOnce(textResponse(report));

        const { text: result } = await runAgenticLoop(
            options({ validateSqlBlocks: validator }),
        );

        expect(result).toBe(report);
        expect(validator).toHaveBeenCalledWith('SELECT total_ram FROM t;');
        expect(mockApiFetch).toHaveBeenCalledTimes(1);
    });

    it('returns the text unchanged when validation is unavailable', async () => {
        const validator = vi.fn().mockResolvedValue(null);
        mockApiFetch.mockResolvedValueOnce(textResponse(report));

        expect((await runAgenticLoop(
            options({ validateSqlBlocks: validator }),
        )).text).toBe(report);
        expect(mockApiFetch).toHaveBeenCalledTimes(1);
    });

    it('returns the text unchanged when the validator throws', async () => {
        const validator = vi.fn().mockRejectedValue(new Error('offline'));
        mockApiFetch.mockResolvedValueOnce(textResponse(report));

        expect((await runAgenticLoop(
            options({ validateSqlBlocks: validator }),
        )).text).toBe(report);
    });

    it('asks the model once for a correction and returns it', async () => {
        const validator = vi.fn().mockResolvedValue(invalidResult);
        const corrected = '## Findings\n\n```sql\nSELECT 1;\n```';
        mockApiFetch
            .mockResolvedValueOnce(textResponse(report))
            .mockResolvedValueOnce(textResponse(corrected));

        const onProgress = vi.fn();
        const { text: result } = await runAgenticLoop(
            options({ validateSqlBlocks: validator, onProgress }),
        );

        expect(result).toBe(corrected);
        expect(mockApiFetch).toHaveBeenCalledTimes(2);
        expect(onProgress).toHaveBeenCalledWith('Correcting SQL...');

        const body = JSON.parse(
            (mockApiFetch.mock.calls[1][1] as { body: string }).body,
        );
        const lastMessage = body.messages[body.messages.length - 1];
        expect(lastMessage.role).toBe('user');
        expect(lastMessage.content[0].text).toContain(
            'column "total_ram" does not exist',
        );
        expect(lastMessage.content[0].text).toContain(
            'failed validation',
        );
    });

    it('only attempts one repair round', async () => {
        const validator = vi.fn().mockResolvedValue(invalidResult);
        mockApiFetch
            .mockResolvedValueOnce(textResponse(report))
            .mockResolvedValueOnce(textResponse(report));

        await runAgenticLoop(options({ validateSqlBlocks: validator }));

        expect(mockApiFetch).toHaveBeenCalledTimes(2);
    });

    it('keeps the original text when the repair request fails', async () => {
        const validator = vi.fn().mockResolvedValue(invalidResult);
        mockApiFetch
            .mockResolvedValueOnce(textResponse(report))
            .mockResolvedValueOnce({
                ok: false,
                json: vi.fn(),
                text: vi.fn().mockResolvedValue('boom'),
            });

        expect((await runAgenticLoop(
            options({ validateSqlBlocks: validator }),
        )).text).toBe(report);
    });

    it('keeps the original text when the repair request throws', async () => {
        const validator = vi.fn().mockResolvedValue(invalidResult);
        mockApiFetch
            .mockResolvedValueOnce(textResponse(report))
            .mockRejectedValueOnce(new Error('network'));

        expect((await runAgenticLoop(
            options({ validateSqlBlocks: validator }),
        )).text).toBe(report);
    });

    it('keeps the original text when the repair answers with a tool call', async () => {
        const validator = vi.fn().mockResolvedValue(invalidResult);
        mockApiFetch
            .mockResolvedValueOnce(textResponse(report))
            .mockResolvedValueOnce({
                ok: true,
                json: vi.fn().mockResolvedValue({
                    content: [{
                        type: 'tool_use',
                        tool_use: { id: 't1', name: 'get_schema_info' },
                    }],
                }),
                text: vi.fn().mockResolvedValue(''),
            });

        expect((await runAgenticLoop(
            options({ validateSqlBlocks: validator }),
        )).text).toBe(report);
    });

    it('keeps the original text when the repair answers with nothing', async () => {
        const validator = vi.fn().mockResolvedValue(invalidResult);
        mockApiFetch
            .mockResolvedValueOnce(textResponse(report))
            .mockResolvedValueOnce(textResponse('   '));

        expect((await runAgenticLoop(
            options({ validateSqlBlocks: validator }),
        )).text).toBe(report);
    });
});

describe('runAgenticLoop report selection', () => {
    type Block = Record<string, unknown>;

    const llm = (content: Block[], stopReason = 'end_turn') => ({
        ok: true,
        json: vi.fn().mockResolvedValue({
            content,
            stop_reason: stopReason,
        }),
        text: vi.fn().mockResolvedValue(''),
    });

    const toolResult = () => ({
        ok: true,
        json: vi.fn().mockResolvedValue({ content: [{ text: 'rows' }] }),
        text: vi.fn().mockResolvedValue(''),
    });

    const text = (value: string): Block => ({ type: 'text', text: value });
    const thinking: Block = { type: 'thinking', thinking: 'Reasoning...' };
    const toolUse: Block = {
        type: 'tool_use',
        tool_use: {
            id: 'tool-1',
            name: 'test_query',
            input: { query: 'SELECT 1' },
        },
    };

    const thinkingOnlyCutoff = () => llm([thinking], 'max_tokens');
    const report = '## Summary\n\nThe full, correct report.';
    const laterReport = '## Summary\n\nA revised report.';
    const boilerplate = '```sql\nSELECT 1;\n```';

    const options = (): AgenticLoopOptions => ({
        messages: [{ role: 'user', content: 'Analyse' }],
        tools: [],
        systemPrompt: 'prompt',
        maxIterations: 5,
    });

    beforeEach(() => {
        vi.clearAllMocks();
        mockApiFetch.mockReset();
        mockStripPreamble.mockImplementation((value: string) => value);
    });

    it.each([
        {
            name: 'retries a thinking-only max_tokens response once',
            responses: [thinkingOnlyCutoff(), llm([text(report)])],
            expected: report,
        },
        {
            name: 'keeps an earlier report when the final turn is boilerplate',
            responses: [
                llm([text(report), toolUse], 'tool_use'),
                toolResult(),
                llm([text(boilerplate)]),
            ],
            expected: report,
        },
        {
            name: 'keeps an earlier report when the final turn is empty at max_tokens',
            responses: [
                llm([text(report), toolUse], 'tool_use'),
                toolResult(),
                thinkingOnlyCutoff(),
                thinkingOnlyCutoff(),
            ],
            expected: report,
        },
        {
            name: 'prefers the final report over an earlier one',
            responses: [
                llm([text(report), toolUse], 'tool_use'),
                toolResult(),
                llm([text(laterReport)]),
            ],
            expected: laterReport,
        },
        {
            name: 'uses the latest of several earlier reports',
            responses: [
                llm([text(report), toolUse], 'tool_use'),
                toolResult(),
                llm([text(laterReport), toolUse], 'tool_use'),
                toolResult(),
                llm([text(boilerplate)]),
            ],
            expected: laterReport,
        },
        {
            name: 'ignores earlier narration that is not a report',
            responses: [
                llm([text('Let me check the plan.'), toolUse], 'tool_use'),
                toolResult(),
                llm([text('No headings here.')]),
            ],
            expected: 'No headings here.',
        },
    ])('$name', async ({ responses, expected }) => {
        responses.forEach(response => {
            mockApiFetch.mockResolvedValueOnce(response);
        });

        const { text: result } = await runAgenticLoop(options());

        expect(result).toBe(expected);
        expect(mockApiFetch).toHaveBeenCalledTimes(responses.length);
    });

    it.each([
        {
            name: 'a thinking-only max_tokens response that repeats',
            responses: [thinkingOnlyCutoff(), thinkingOnlyCutoff()],
            error: /output token budget/,
        },
        {
            name: 'an empty end_turn response',
            responses: [llm([])],
            error: /returned no report/,
        },
    ])('rejects $name instead of returning a blank report', async ({
        responses,
        error,
    }) => {
        responses.forEach(response => {
            mockApiFetch.mockResolvedValueOnce(response);
        });

        await expect(runAgenticLoop(options())).rejects.toThrow(error);
        expect(mockApiFetch).toHaveBeenCalledTimes(responses.length);
    });

    it('does not replay the discarded thinking-only turn on retry', async () => {
        mockApiFetch
            .mockResolvedValueOnce(thinkingOnlyCutoff())
            .mockResolvedValueOnce(llm([text(report)]));

        const opts = options();
        await runAgenticLoop(opts);

        const first = mockApiFetch.mock.calls[0][1] as { body: string };
        const second = mockApiFetch.mock.calls[1][1] as { body: string };
        expect(second.body).toBe(first.body);
        expect(opts.messages).toHaveLength(1);
    });

    it('strips the preamble from and repairs the earlier report', async () => {
        const sqlReport = '## Summary\n\n```sql\nSELECT bad FROM t;\n```';
        const corrected = '## Summary\n\n```sql\nSELECT 1;\n```';
        const validator = vi.fn().mockResolvedValue({
            valid: false,
            total_statements: 1,
            statements: [{
                query: 'SELECT bad FROM t;',
                status: 'invalid' as const,
                error: 'column "bad" does not exist',
            }],
        });
        mockApiFetch
            .mockResolvedValueOnce(
                llm([text(`Preamble\n${sqlReport}`), toolUse], 'tool_use'),
            )
            .mockResolvedValueOnce(toolResult())
            .mockResolvedValueOnce(llm([text(boilerplate)]))
            .mockResolvedValueOnce(llm([text(corrected)]));
        mockStripPreamble.mockImplementation((value: string) =>
            value.replace(/^Preamble\n/, ''));

        const { text: result } = await runAgenticLoop({
            ...options(),
            validateSqlBlocks: validator,
        });

        expect(result).toBe(corrected);
        expect(validator).toHaveBeenCalledWith('SELECT bad FROM t;');
    });
});

describe('runAgenticLoop truncated tool calls', () => {
    type Block = Record<string, unknown>;

    const llm = (content: Block[], stopReason: string) => ({
        ok: true,
        json: vi.fn().mockResolvedValue({ content, stop_reason: stopReason }),
        text: vi.fn().mockResolvedValue(''),
    });

    const toolResult = () => ({
        ok: true,
        json: vi.fn().mockResolvedValue({ content: [{ text: 'rows' }] }),
        text: vi.fn().mockResolvedValue(''),
    });

    const call = (id: string, input?: Record<string, unknown>): Block => ({
        type: 'tool_use',
        tool_use: { id, name: 'get_metric_baselines', input },
    });

    const report = '## Summary\n\nDone.';

    const options = (): AgenticLoopOptions => ({
        messages: [{ role: 'user', content: 'Analyse' }],
        tools: [],
        systemPrompt: 'prompt',
        maxIterations: 5,
    });

    const executedCalls = () => mockApiFetch.mock.calls
        .filter(([path]) => path === '/api/v1/mcp/tools/call')
        .map(([, init]) => JSON.parse((init as { body: string }).body));

    beforeEach(() => {
        vi.clearAllMocks();
        mockApiFetch.mockReset();
        mockStripPreamble.mockImplementation((value: string) => value);
    });

    it.each([
        { name: 'an empty input', truncated: call('t3', {}) },
        { name: 'a missing input', truncated: call('t3') },
    ])('drops a trailing call with $name at max_tokens', async ({
        truncated,
    }) => {
        mockApiFetch
            .mockResolvedValueOnce(llm([
                call('t1', { metric: 'a' }),
                call('t2', { metric: 'b' }),
                truncated,
            ], 'max_tokens'))
            .mockResolvedValueOnce(toolResult())
            .mockResolvedValueOnce(toolResult())
            .mockResolvedValueOnce(llm([{ type: 'text', text: report }],
                'end_turn'));

        const opts = options();
        const { text: result } = await runAgenticLoop(opts);

        expect(result).toBe(report);
        expect(executedCalls().map(c => c.arguments)).toEqual([
            { metric: 'a' },
            { metric: 'b' },
        ]);
        const assistant = opts.messages[1].content as LLMContentBlock[];
        const results = opts.messages[2].content as ToolResult[];
        expect(assistant.map(b => b.tool_use?.id)).toEqual(['t1', 't2']);
        expect(results.map(b => b.tool_use_id)).toEqual(['t1', 't2']);
    });

    it('executes an empty-input call when the turn ended for tool use',
        async () => {
            mockApiFetch
                .mockResolvedValueOnce(llm([call('t1', {})], 'tool_use'))
                .mockResolvedValueOnce(toolResult())
                .mockResolvedValueOnce(llm([{ type: 'text', text: report }],
                    'end_turn'));

            const { text: result } = await runAgenticLoop(options());

            expect(result).toBe(report);
            expect(executedCalls()).toEqual([
                { name: 'get_metric_baselines', arguments: {} },
            ]);
        });

    it.each([
        { name: 'alone', lead: [] as Block[] },
        {
            name: 'after narration',
            lead: [{ type: 'text', text: 'Checking baselines.' }],
        },
    ])('retries once when the only call is truncated $name', async ({
        lead,
    }) => {
        mockApiFetch
            .mockResolvedValueOnce(llm([...lead, call('t1', {})],
                'max_tokens'))
            .mockResolvedValueOnce(llm([{ type: 'text', text: report }],
                'end_turn'));

        const opts = options();
        const { text: result } = await runAgenticLoop(opts);

        expect(result).toBe(report);
        expect(mockApiFetch).toHaveBeenCalledTimes(2);
        expect(executedCalls()).toEqual([]);
        expect(opts.messages).toHaveLength(1);
    });

    const leadIn = { type: 'text', text: 'Now I will check the schema.' };

    it('rejects a retry that is only lead-in and a truncated call',
        async () => {
            mockApiFetch
                .mockResolvedValueOnce(llm([], 'max_tokens'))
                .mockResolvedValueOnce(llm([leadIn, call('t1', {})],
                    'max_tokens'));

            await expect(runAgenticLoop(options()))
                .rejects.toThrow(/output token budget/);
            expect(executedCalls()).toEqual([]);
        });

    it('keeps an earlier report when the retry is lead-in and a truncated call',
        async () => {
            mockApiFetch
                .mockResolvedValueOnce(llm([
                    { type: 'text', text: report },
                    call('t1', { metric: 'a' }),
                ], 'tool_use'))
                .mockResolvedValueOnce(toolResult())
                .mockResolvedValueOnce(llm([], 'max_tokens'))
                .mockResolvedValueOnce(llm([leadIn, call('t2')],
                    'max_tokens'));

            const { text: result } = await runAgenticLoop(options());

            expect(result).toBe(report);
            expect(mockApiFetch).toHaveBeenCalledTimes(4);
        });

    it('returns a headed report written before a truncated call',
        async () => {
            mockApiFetch.mockResolvedValueOnce(llm([
                { type: 'text', text: report },
                call('t1', {}),
            ], 'max_tokens'));

            const { text: result } = await runAgenticLoop(options());

            expect(result).toBe(report);
            expect(mockApiFetch).toHaveBeenCalledTimes(1);
            expect(executedCalls()).toEqual([]);
        });

    it('keeps a headed report beside complete and truncated calls',
        async () => {
            mockApiFetch
                .mockResolvedValueOnce(llm([
                    { type: 'text', text: report },
                    call('t1', { metric: 'a' }),
                    call('t2', {}),
                ], 'max_tokens'))
                .mockResolvedValueOnce(toolResult())
                .mockResolvedValueOnce(llm([
                    { type: 'text', text: '```sql\nSELECT 1;\n```' },
                ], 'end_turn'));

            const { text: result } = await runAgenticLoop(options());

            expect(result).toBe(report);
            expect(executedCalls().map(c => c.arguments)).toEqual([
                { metric: 'a' },
            ]);
        });

    it('rejects when the retry is truncated too', async () => {
        mockApiFetch
            .mockResolvedValueOnce(llm([call('t1', {})], 'max_tokens'))
            .mockResolvedValueOnce(llm([call('t2')], 'max_tokens'));

        await expect(runAgenticLoop(options()))
            .rejects.toThrow(/output token budget/);
        expect(executedCalls()).toEqual([]);
    });
});

describe('joinContinuation', () => {
    it('appends a continuation that repeats nothing', () => {
        expect(joinContinuation('## Summary\nRepli', 'cation lag.'))
            .toBe('## Summary\nReplication lag.');
    });

    it('drops text the continuation repeats from the report end', () => {
        const report = '## Summary\nReplication lag on node n2 is rising';
        const more = 'Replication lag on node n2 is rising steadily.';
        expect(joinContinuation(report, more))
            .toBe('## Summary\nReplication lag on node n2 is rising steadily.');
    });

    it('keeps a short coincidental match', () => {
        expect(joinContinuation('## Summary\nThe lag', 'lag grows.'))
            .toBe('## Summary\nThe laglag grows.');
    });
});

describe('trimToWordBoundary', () => {
    it.each([
        ['a space', 'Replication lag is ris', 'Replication lag is '],
        ['a newline', 'SELECT datname\nFROM', 'SELECT datname\n'],
        ['a tab', 'Lag:\tReplica', 'Lag:\t'],
        ['trailing whitespace', 'Replication lag ', 'Replication lag '],
    ])('trims back to just after %s', (_name, report, expected) => {
        expect(trimToWordBoundary(report)).toBe(expected);
    });

    it('trims when the last whitespace is 200 characters from the end',
        () => {
            const report = `a ${'b'.repeat(199)}`;
            expect(trimToWordBoundary(report)).toBe('a ');
        });

    it('keeps a tail with no whitespace within 200 characters', () => {
        const report = `See https://example.com/${'a'.repeat(200)}`;
        expect(trimToWordBoundary(report)).toBe(report);
    });

    it('keeps text with no whitespace at all', () => {
        expect(trimToWordBoundary('Replication')).toBe('Replication');
    });
});

describe('runAgenticLoop cut-off reports', () => {
    type Block = Record<string, unknown>;

    const llm = (content: Block[], stopReason = 'end_turn') => ({
        ok: true,
        json: vi.fn().mockResolvedValue({ content, stop_reason: stopReason }),
        text: vi.fn().mockResolvedValue(''),
    });
    const text = (value: string): Block => ({ type: 'text', text: value });
    const thinking: Block = { type: 'thinking', thinking: 'Reasoning...' };
    const call = (id: string, input?: Record<string, unknown>): Block => ({
        type: 'tool_use',
        tool_use: { id, name: 'test_query', input },
    });
    const toolResult = () => ({
        ok: true,
        json: vi.fn().mockResolvedValue({ content: [{ text: 'rows' }] }),
        text: vi.fn().mockResolvedValue(''),
    });

    const partial = '## Summary\nReplication lag on n2 is ris';
    const trimmed = '## Summary\nReplication lag on n2 is ';
    const cutOff = () => llm([thinking, text(partial)], 'max_tokens');

    const options = (
        extra: Partial<AgenticLoopOptions> = {},
    ): AgenticLoopOptions => ({
        messages: [{ role: 'user', content: 'Analyse' }],
        tools: [],
        systemPrompt: 'prompt',
        maxIterations: 5,
        ...extra,
    });

    const chatBodies = () => mockApiFetch.mock.calls
        .filter(([path]) => path === '/api/v1/llm/chat')
        .map(([, init]) => JSON.parse((init as { body: string }).body));

    beforeEach(() => {
        vi.clearAllMocks();
        mockApiFetch.mockReset();
        mockStripPreamble.mockImplementation((value: string) => value);
    });

    it('continues a cut-off report and joins the pieces', async () => {
        mockApiFetch
            .mockResolvedValueOnce(cutOff())
            .mockResolvedValueOnce(llm([thinking, text('rising.')]));
        const onProgress = vi.fn();

        const { text: result } = await runAgenticLoop(options({ onProgress }));

        expect(result).toBe(`${trimmed}rising.`);
        expect(onProgress).toHaveBeenCalledWith('Continuing report...');
        const [, continuation] = chatBodies();
        expect(continuation.messages.slice(-2)).toEqual([
            { role: 'assistant', content: [{ type: 'text', text: trimmed }] },
            {
                role: 'user',
                content: [{ type: 'text', text: CONTINUE_REPORT_INSTRUCTION }],
            },
        ]);
    });

    it('replays the joined report on a second continuation', async () => {
        mockApiFetch
            .mockResolvedValueOnce(cutOff())
            .mockResolvedValueOnce(
                llm([text('rising and the ap')], 'max_tokens'))
            .mockResolvedValueOnce(llm([text('apply queue is growing.')]));

        const { text: result } = await runAgenticLoop(options());

        expect(result)
            .toBe(`${trimmed}rising and the apply queue is growing.`);
        const bodies = chatBodies();
        expect(bodies).toHaveLength(3);
        expect(bodies[2].messages.at(-2).content[0].text)
            .toBe(`${trimmed}rising and the `);
    });

    it('marks the report incomplete once the bound is spent', async () => {
        mockApiFetch.mockResolvedValueOnce(cutOff());
        for (let i = 0; i < MAX_REPORT_CONTINUATIONS; i++) {
            mockApiFetch.mockResolvedValueOnce(
                llm([text(`part ${i + 1} and`)], 'max_tokens'));
        }

        const { text: result, complete } = await runAgenticLoop(options());

        // Each round drops the trailing "and"; the last is kept untrimmed.
        expect(complete).toBe(false);
        expect(result).toBe(
            `${trimmed}part 1 part 2 and${REPORT_CUT_OFF_NOTICE}`);
        expect(chatBodies()).toHaveLength(1 + MAX_REPORT_CONTINUATIONS);
        expect(REPORT_CUT_OFF_NOTICE).toMatch(/llm\.max_tokens/);
    });

    it('continues outside the iteration budget', async () => {
        mockApiFetch
            .mockResolvedValueOnce(cutOff())
            .mockResolvedValueOnce(llm([text('rising.')]));

        const { text: result, complete } =
            await runAgenticLoop(options({ maxIterations: 1 }));

        expect(result).toBe(`${trimmed}rising.`);
        expect(complete).toBe(true);
    });

    it.each([
        {
            name: 'fails',
            reply: () => ({ ok: false, json: vi.fn(), text: vi.fn() }),
        },
        {
            name: 'answers with a tool call',
            reply: () => llm([text('rising'), call('t1', { q: 1 })], 'tool_use'),
        },
        { name: 'answers with no text', reply: () => llm([text('')]) },
        {
            name: 'answers with only whitespace',
            reply: () => llm([text(' \n')], 'max_tokens'),
        },
    ])('marks the report incomplete when continuing $name', async ({
        reply,
    }) => {
        mockApiFetch
            .mockResolvedValueOnce(cutOff())
            .mockResolvedValueOnce(reply());

        const { text: result } = await runAgenticLoop(options());

        expect(result).toBe(`${partial}${REPORT_CUT_OFF_NOTICE}`);
        expect(chatBodies()).toHaveLength(2);
    });

    it('closes a code fence the cut left open before the notice',
        async () => {
            mockApiFetch
                .mockResolvedValueOnce(cutOff())
                .mockResolvedValueOnce(
                    llm([text('rising.\n\n```sql\nSELECT 1')], 'max_tokens'))
                .mockResolvedValueOnce(
                    llm([text('FROM t')], 'max_tokens'));

            const { text: result, complete } = await runAgenticLoop(options());

            expect(complete).toBe(false);
            expect(result).toBe(`${trimmed}rising.\n\n\`\`\`sql\nSELECT `
                + `FROM t\n\`\`\`${REPORT_CUT_OFF_NOTICE}`);
        });

    it('marks the report incomplete when continuing throws', async () => {
        mockApiFetch
            .mockResolvedValueOnce(cutOff())
            .mockRejectedValueOnce(new Error('network down'));

        const { text: result } = await runAgenticLoop(options());

        expect(result).toBe(`${partial}${REPORT_CUT_OFF_NOTICE}`);
    });

    it('keeps the untrimmed report when a second continuation fails',
        async () => {
            mockApiFetch
                .mockResolvedValueOnce(cutOff())
                .mockResolvedValueOnce(
                    llm([text('rising and the ap')], 'max_tokens'))
                .mockRejectedValueOnce(new Error('network down'));

            const { text: result } = await runAgenticLoop(options());

            expect(result).toBe(
                `${trimmed}rising and the ap${REPORT_CUT_OFF_NOTICE}`);
        });

    // Seams from cut-off reports where the next token began with
    // whitespace, which a model continuing the untrimmed text dropped.
    it.each([
        {
            report: '## Summary\nReplication',
            sent: '## Summary\n',
            more: 'Replication lag is 4 s.',
        },
        {
            report: '## Summary\nReplication lag',
            sent: '## Summary\nReplication ',
            more: 'lag is 4 s.\n\n## Actions',
        },
        {
            report: '```sql\nSELECT state, count(*)\nFROM pg_stat_activity',
            sent: '```sql\nSELECT state, count(*)\nFROM ',
            more: 'pg_stat_activity\nGROUP BY state;\n```',
        },
        {
            report: '```sql\nSELECT state FROM pg_stat_activity',
            sent: '```sql\nSELECT state FROM ',
            more: 'pg_stat_activity GROUP BY state;\n```',
        },
        {
            report: '```sql\nSELECT datname, xact_commit\nFROM',
            sent: '```sql\nSELECT datname, xact_commit\n',
            more: 'FROM pg_stat_database;\n```',
        },
        {
            report: '```sql\nSELECT datname FROM',
            sent: '```sql\nSELECT datname ',
            more: 'FROM pg_stat_database;\n```',
        },
        {
            report: '| Node | Lag |\n|\tn2',
            sent: '| Node | Lag |\n|\t',
            more: 'n2 | 4 s |',
        },
    ])('joins the seam after $sent.length characters', async ({
        report, sent, more,
    }) => {
        mockApiFetch
            .mockResolvedValueOnce(llm([text(report)], 'max_tokens'))
            .mockResolvedValueOnce(llm([text(more)]));

        const { text: result } = await runAgenticLoop(options());

        expect(result).toBe(`${sent}${more}`);
        expect(chatBodies()[1].messages.at(-2).content[0].text).toBe(sent);
    });

    it('rejoins a word cut in the middle', async () => {
        const report = '## Risks\nThis needs elevated rights (super';
        mockApiFetch
            .mockResolvedValueOnce(llm([text(report)], 'max_tokens'))
            .mockResolvedValueOnce(
                llm([text('(superuser), with care.')]));

        const { text: result } = await runAgenticLoop(options());

        expect(result)
            .toBe('## Risks\nThis needs elevated rights (superuser), with care.');
    });

    it('continues an untrimmed report with no whitespace near the end',
        async () => {
            const report = `## Links\nSee https://example.com/${'a'.repeat(200)}`;
            mockApiFetch
                .mockResolvedValueOnce(llm([text(report)], 'max_tokens'))
                .mockResolvedValueOnce(llm([text('b for details.')]));

            const { text: result } = await runAgenticLoop(options());

            expect(result).toBe(`${report}b for details.`);
            expect(chatBodies()[1].messages.at(-2).content[0].text)
                .toBe(report);
        });

    it('does not continue a report that ended normally', async () => {
        mockApiFetch.mockResolvedValueOnce(llm([text(partial)]));

        expect((await runAgenticLoop(options())).text).toBe(partial);
        expect(chatBodies()).toHaveLength(1);
    });

    it('does not continue a report written before a truncated call',
        async () => {
            mockApiFetch.mockResolvedValueOnce(
                llm([text(partial), call('t1', {})], 'max_tokens'));

            expect((await runAgenticLoop(options())).text).toBe(partial);
            expect(chatBodies()).toHaveLength(1);
        });

    it('does not continue when an earlier report is kept', async () => {
        const earlier = '## Summary\n\nThe earlier report.';
        mockApiFetch
            .mockResolvedValueOnce(llm([text(earlier), call('t1', { q: 1 })],
                'tool_use'))
            .mockResolvedValueOnce(toolResult())
            .mockResolvedValueOnce(llm([text('```sql\nSELECT 1;')],
                'max_tokens'));

        expect((await runAgenticLoop(options())).text).toBe(earlier);
        expect(chatBodies()).toHaveLength(2);
    });

    describe('with SQL repair', () => {
        const sqlPartial = '## Fix\n\n```sql\nSELECT bad FROM t;\n```\n';
        const invalid = {
            valid: false,
            total_statements: 1,
            statements: [{
                query: 'SELECT bad FROM t;',
                status: 'invalid' as const,
                error: 'column "bad" does not exist',
            }],
        };

        const fixed = '## Fix\n\n```sql\nSELECT good FROM t;\n```\nMore';

        it('drops the notice when the repair of a cut-off report finishes',
            async () => {
                mockApiFetch
                    .mockResolvedValueOnce(
                        llm([text(sqlPartial)], 'max_tokens'))
                    .mockResolvedValueOnce(llm([text('More')], 'max_tokens'))
                    .mockResolvedValueOnce(
                        llm([text('More still')], 'max_tokens'))
                    .mockResolvedValueOnce(llm([text(fixed)]));
                const validateSqlBlocks = vi.fn().mockResolvedValue(invalid);

                const { text: result, complete } = await runAgenticLoop(
                    options({ validateSqlBlocks }));

                expect(result).toBe(fixed);
                expect(complete).toBe(true);
                expect(result).not.toContain(REPORT_CUT_OFF_NOTICE);
                const repair = chatBodies()[3];
                expect(repair.messages.at(-2).content[0].text)
                    .toBe(`${sqlPartial}More still`);
            });

        it('keeps the notice when the repair of a cut-off report is cut off',
            async () => {
                mockApiFetch
                    .mockResolvedValueOnce(
                        llm([text(sqlPartial)], 'max_tokens'))
                    .mockResolvedValueOnce(llm([text('More')], 'max_tokens'))
                    .mockResolvedValueOnce(
                        llm([text('More still')], 'max_tokens'))
                    .mockResolvedValueOnce(llm([text('## Fix\n')], 'max_tokens'));
                const validateSqlBlocks = vi.fn().mockResolvedValue(invalid);

                const { text: result, complete } = await runAgenticLoop(
                    options({ validateSqlBlocks }));

                expect(complete).toBe(false);
                expect(result).toBe(
                    `${sqlPartial}More still${REPORT_CUT_OFF_NOTICE}`);
                expect(chatBodies()).toHaveLength(4);
            });

        it('adds no notice when a finished report is repaired', async () => {
            mockApiFetch
                .mockResolvedValueOnce(llm([text(sqlPartial)]))
                .mockResolvedValueOnce(llm([text(fixed)]));
            const validateSqlBlocks = vi.fn().mockResolvedValue(invalid);

            const { text: result } = await runAgenticLoop(options({ validateSqlBlocks }));

            expect(result).toBe(fixed);
            expect(chatBodies()).toHaveLength(2);
        });

        it('keeps the report when the repair is itself cut off', async () => {
            mockApiFetch
                .mockResolvedValueOnce(llm([text(sqlPartial)], 'max_tokens'))
                .mockResolvedValueOnce(llm([text('Done.')]))
                .mockResolvedValueOnce(llm([text('## Fix\n')], 'max_tokens'));
            const validateSqlBlocks = vi.fn().mockResolvedValue(invalid);

            const { text: result } = await runAgenticLoop(options({ validateSqlBlocks }));

            expect(result).toBe(`${sqlPartial}Done.`);
            expect(chatBodies()).toHaveLength(3);
        });
    });
});

describe('openFenceCloser', () => {
    it.each([
        { name: 'no fence', report: 'Plain text', closer: '' },
        { name: 'a closed fence', report: '```sql\nSELECT 1;\n```\n', closer: '' },
        { name: 'an open backtick fence', report: 'a\n```sql\nSELECT', closer: '```' },
        { name: 'an open tilde fence', report: '~~~~\ncode', closer: '~~~~' },
        { name: 'an indented open fence', report: '   ```\ncode', closer: '```' },
        { name: 'a fence indented as code', report: '    ```\ncode', closer: '' },
        {
            name: 'a shorter run inside a longer fence',
            report: '````\n```\ncode',
            closer: '````',
        },
        {
            name: 'the other fence character inside a fence',
            report: '```\n~~~\ncode',
            closer: '```',
        },
        {
            name: 'an info string on a would-be closer',
            report: '```\ncode\n```sql\n',
            closer: '```',
        },
        {
            name: 'a longer closer',
            report: '```\ncode\n`````\nafter',
            closer: '',
        },
        {
            name: 'a second fence opened after a closed one',
            report: '```\na\n```\n~~~\nb',
            closer: '~~~',
        },
    ])('returns $closer for $name', ({ report, closer }) => {
        expect(openFenceCloser(report)).toBe(closer);
    });
});

describe('appendCutOffNotice', () => {
    it('appends the notice when no fence is open', () => {
        expect(appendCutOffNotice('Text')).toBe(`Text${REPORT_CUT_OFF_NOTICE}`);
    });

    it('closes an open fence on a new line first', () => {
        expect(appendCutOffNotice('```\nSELECT'))
            .toBe(`\`\`\`\nSELECT\n\`\`\`${REPORT_CUT_OFF_NOTICE}`);
    });

    it('does not add a blank line when the report ends a line', () => {
        expect(appendCutOffNotice('~~~\nSELECT\n'))
            .toBe(`~~~\nSELECT\n~~~${REPORT_CUT_OFF_NOTICE}`);
    });
});
