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

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// seedPagedAlerts adds n alerts to connID, triggered 1..n minutes ago and
// titled "Paged alert 1".."Paged alert n", so they sort after the
// fixture's alerts in that order.
func (f *alertHistoryFixture) seedPagedAlerts(t *testing.T, connID, n int) {
	t.Helper()
	for i := 1; i <= n; i++ {
		title := fmt.Sprintf("Paged alert %d", i)
		if _, err := f.pool.Exec(context.Background(), `
			INSERT INTO alerts (alert_type, connection_id, severity, title,
			                    description, status, triggered_at)
			VALUES ('threshold', $1, 'warning', $2, 'test alert', 'active',
			        now() - make_interval(mins => $3))`,
			connID, title, i); err != nil {
			t.Fatalf("insert paged alert %d: %v", i, err)
		}
	}
}

// alertHistoryHead returns the output before its first blank line: the
// part a model reading only the head of a long result still sees.
func alertHistoryHead(body string) string {
	head, _, _ := strings.Cut(body, "\n\n")
	return head
}

// TestGetAlertHistoryPagingMarkerIntegration proves the head of the
// output says whether more alerts matched than are shown, and with what
// offset to fetch them, in both query modes.
func TestGetAlertHistoryPagingMarkerIntegration(t *testing.T) {
	f := newAlertHistoryFixture(t)
	// The shared connection now has five alerts: the fixture's, newest,
	// then Paged alert 1..4. A superuser sees seven across all
	// connections: those five, the private one and the system alert.
	f.seedPagedAlerts(t, f.sharedConn, 4)
	tool := f.superuserTool(t)

	tests := []struct {
		name     string
		args     map[string]any
		wantHead []string
		denyHead []string
		wantRows []string
		denyRows []string
	}{
		{
			name: "single connection, more than limit",
			args: map[string]any{"connection_id": f.sharedConn, "limit": 2},
			wantHead: []string{
				"Showing alerts 1-2 of 5 matching",
				"more available - use offset=2 for next page",
			},
			wantRows: []string{"Shared connection alert", "Paged alert 1"},
			denyRows: []string{"Paged alert 2"},
		},
		{
			name: "single connection, middle page",
			args: map[string]any{"connection_id": f.sharedConn, "limit": 2, "offset": 2},
			wantHead: []string{
				"Showing alerts 3-4 of 5 matching",
				"more available - use offset=4 for next page",
			},
			wantRows: []string{"Paged alert 2", "Paged alert 3"},
			denyRows: []string{"Shared connection alert", "Paged alert 1\t", "Paged alert 4"},
		},
		{
			name:     "single connection, last page",
			args:     map[string]any{"connection_id": f.sharedConn, "limit": 2, "offset": 4},
			wantHead: []string{"Showing alerts 5-5 of 5 matching", "no more matching alerts"},
			denyHead: []string{"more available"},
			wantRows: []string{"Paged alert 4"},
			denyRows: []string{"Paged alert 3"},
		},
		{
			name:     "single connection, page exactly full",
			args:     map[string]any{"connection_id": f.sharedConn, "limit": 5},
			wantHead: []string{"Showing all 5 matching alerts"},
			denyHead: []string{"more available"},
		},
		{
			name:     "single connection, all shown",
			args:     map[string]any{"connection_id": f.sharedConn},
			wantHead: []string{"Showing all 5 matching alerts"},
			denyHead: []string{"more available"},
			wantRows: []string{"Shared connection alert", "Paged alert 4"},
		},
		{
			name: "all connections, more than limit",
			args: map[string]any{"limit": 3},
			wantHead: []string{
				"Showing alerts 1-3 of 7 matching",
				"more available - use offset=3 for next page",
			},
		},
		{
			name:     "all connections, all shown",
			args:     map[string]any{"limit": 100},
			wantHead: []string{"Showing all 7 matching alerts"},
			denyHead: []string{"more available"},
		},
		{
			name:     "all connections, last page",
			args:     map[string]any{"limit": 3, "offset": 6},
			wantHead: []string{"Showing alerts 7-7 of 7 matching", "no more matching alerts"},
			denyHead: []string{"more available"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := mustSuccess(t, tool, tt.args)
			head := alertHistoryHead(body)
			for _, want := range tt.wantHead {
				if !strings.Contains(head, want) {
					t.Errorf("head lacks %q:\n%s", want, body)
				}
			}
			for _, deny := range tt.denyHead {
				if strings.Contains(head, deny) {
					t.Errorf("head has %q:\n%s", deny, body)
				}
			}
			for _, want := range tt.wantRows {
				if !strings.Contains(body, want) {
					t.Errorf("rows lack %q:\n%s", want, body)
				}
			}
			for _, deny := range tt.denyRows {
				if strings.Contains(body, deny) {
					t.Errorf("rows have %q:\n%s", deny, body)
				}
			}
		})
	}
}

// TestGetAlertHistoryOffsetPastEndIntegration proves an offset beyond
// the last match says how many alerts matched, rather than reporting
// that none did.
func TestGetAlertHistoryOffsetPastEndIntegration(t *testing.T) {
	f := newAlertHistoryFixture(t)
	f.seedPagedAlerts(t, f.sharedConn, 4)
	tool := f.superuserTool(t)

	tests := []struct {
		name string
		args map[string]any
		want string
	}{
		{"single connection", map[string]any{"connection_id": f.sharedConn, "offset": 10},
			"No alerts at offset 10: 5 alerts matched; use an offset below 5."},
		{"all connections", map[string]any{"offset": 10},
			"No alerts at offset 10: 7 alerts matched; use an offset below 7."},
		{"single connection, nothing matched", map[string]any{"connection_id": f.sharedConn, "offset": 10, "status": "cleared"},
			"No alerts found for connection"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if body := mustSuccess(t, tool, tt.args); !strings.Contains(body, tt.want) {
				t.Errorf("want %q, got:\n%s", tt.want, body)
			}
		})
	}
}
