/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

package tools

import "time"

// formatUTC formats t as RFC 3339 in UTC. pgx decodes a timestamptz in
// the server process's zone, and the tools give their windows in UTC.
func formatUTC(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}
