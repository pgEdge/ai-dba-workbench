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
 * Pin each connection argument a tool declares, injecting it when
 * omitted: a saved alert analysis is shown to everyone who can see the
 * alert. connection_id filters in query_datastore are ANDed with
 * connection_ids, so they can only narrow it. A declared database_name
 * is set to databaseName, or removed when there is none.
 */
export function pinToolConnection(
    tools: AnalysisTool[],
    connectionId: number,
    databaseName?: string,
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
        const hasDb = properties !== undefined
            && 'database_name' in properties;
        if (!hasId && !hasIds && !hasDb) {
            return input;
        }
        const pinned: Record<string, unknown> = { ...input };
        if (hasId) {
            pinned.connection_id = connectionId;
        }
        if (hasIds) {
            pinned.connection_ids = [connectionId];
        }
        if (hasDb && databaseName) {
            pinned.database_name = databaseName;
        } else if (hasDb) {
            delete pinned.database_name;
        }
        return pinned;
    };
}
