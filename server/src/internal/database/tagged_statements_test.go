/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package database

import (
	"strings"
	"testing"

	"github.com/pgedge/ai-workbench/pkg/sqlmarker"
)

// TestMonitoredStatementsTagged checks that the fixed statements the
// server sends to monitored databases outside a user's request carry
// the marker the Top Queries panel hides (issue #960). The integration
// tests for the session reset and the database list run them against
// PostgreSQL, which shows the tagged forms are valid SQL.
func TestMonitoredStatementsTagged(t *testing.T) {
	for name, sql := range map[string]string{
		"discardAllSQL":      discardAllSQL,
		"listDatabasesQuery": listDatabasesQuery,
		"metadataQuery":      metadataQuery,
	} {
		if !strings.Contains(sql, sqlmarker.Comment) {
			t.Errorf("%s lacks %q: %q", name, sqlmarker.Comment, sql)
		}
	}
	if want := "DISCARD " + sqlmarker.Comment + " ALL"; discardAllSQL != want {
		t.Errorf("discardAllSQL = %q, want %q", discardAllSQL, want)
	}
}
