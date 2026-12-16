/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

import type { AnalysisTool } from './mcpTools';

/**
 * Build a tool-input rewriter that pins every connection-scoping
 * argument a tool's schema declares to one connection.
 *
 * A saved alert analysis is shown to everyone who can see the alert,
 * so it must not carry data from a connection they may not read, and
 * tool arguments come from a model that reads attacker-influenced text
 * such as statement text. The argument is set even when the model
 * omitted it, because omission means all connections or global scope.
 * A filter on connection_id inside query_datastore needs no pinning:
 * filters are ANDed with connection_ids, so they can only narrow it.
 */
export function pinToolConnection(
    tools: AnalysisTool[],
    connectionId: number,
): (
    toolName: string,
    input: Record<string, unknown> | undefined,
) => Record<string, unknown> | undefined {
    const schemas = new Map(
        tools.map(tool => [tool.name, tool.inputSchema.properties]),
    );

    return (toolName, input) => {
        const properties = schemas.get(toolName);
        const hasId = properties !== undefined && 'connection_id' in properties;
        const hasIds = properties !== undefined
            && 'connection_ids' in properties;
        if (!hasId && !hasIds) {
            return input;
        }
        const pinned: Record<string, unknown> = { ...input };
        if (hasId) {
            pinned.connection_id = connectionId;
        }
        if (hasIds) {
            pinned.connection_ids = [connectionId];
        }
        return pinned;
    };
}
