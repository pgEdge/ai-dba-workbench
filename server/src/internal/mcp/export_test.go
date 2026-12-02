/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package mcp

// BuildHTTPHandlerForTest lets the external mcp_test package, which
// can import the tools provider without an import cycle, serve
// /mcp/v1 behind the real auth middleware.
var BuildHTTPHandlerForTest = (*Server).buildHTTPHandler
