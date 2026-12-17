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
 * Drop arguments a tool does not declare, then pin each declared
 * connection argument, injecting it when omitted: a saved alert
 * analysis is shown to everyone who can see the alert. A declared
 * database_name is set to databaseName, or removed when there is none.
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
        if (properties === undefined) {
            return input;
        }
        const hasId = 'connection_id' in properties;
        const hasIds = 'connection_ids' in properties;
        const hasDb = 'database_name' in properties;
        const declared = (key: string): boolean =>
            Object.prototype.hasOwnProperty.call(properties, key);
        const undeclared = Object.keys(input ?? {})
            .some(key => !declared(key));
        if (!hasId && !hasIds && !hasDb && !undeclared) {
            return input;
        }
        const pinned: Record<string, unknown> = Object.fromEntries(
            Object.entries(input ?? {})
                .filter(([key]) => declared(key)),
        );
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
