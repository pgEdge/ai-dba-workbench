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
	"time"
)

// seedWindowAlerts adds one alert to connID per hour offset, triggered
// that many hours before base and titled "Window alert -<h>h".
func (f *alertHistoryFixture) seedWindowAlerts(t *testing.T, connID int, base time.Time, hours ...int) {
	t.Helper()
	for _, h := range hours {
		if _, err := f.pool.Exec(context.Background(), `
			INSERT INTO alerts (alert_type, connection_id, severity, title,
			                    description, status, triggered_at)
			VALUES ('threshold', $1, 'warning', $2, 'test alert', 'cleared', $3)`,
			connID, fmt.Sprintf("Window alert -%dh", h), base.Add(-time.Duration(h)*time.Hour)); err != nil {
			t.Fatalf("insert window alert -%dh: %v", h, err)
		}
	}
}

// TestGetAlertHistoryTimeEndIntegration proves time_end bounds the
// window, in the rows and in the count line alike, in both query modes,
// and that a malformed or inverted window is rejected.
func TestGetAlertHistoryTimeEndIntegration(t *testing.T) {
	f := newAlertHistoryFixture(t)
	// Ten days back is outside the default seven-day start, so a window
	// there proves time_start defaults relative to time_end.
	base := time.Now().UTC().Truncate(time.Hour).Add(-96 * time.Hour)
	f.seedWindowAlerts(t, f.sharedConn, base, 0, 1, 2, 3, 5, 48)
	f.seedWindowAlerts(t, f.privConn, base, 1, 240)
	tool := f.superuserTool(t)

	rfc := func(t time.Time) string { return t.Format(time.RFC3339) }
	start, end := rfc(base.Add(-3*time.Hour)), rfc(base.Add(-1*time.Hour))
	window := "Time: " + start + " to " + end

	tests := []struct {
		name     string
		args     map[string]any
		wantHead []string
		wantRows []string
		denyRows []string
	}{
		{
			name:     "single connection, bounded window",
			args:     map[string]any{"connection_id": f.sharedConn, "time_start": start, "time_end": end},
			wantHead: []string{window, "Showing all 3 matching alerts"},
			wantRows: []string{"Window alert -1h", "Window alert -2h", "Window alert -3h"},
			denyRows: []string{"Window alert -0h", "Window alert -5h", "Shared connection alert"},
		},
		{
			name: "single connection, count covers window only",
			args: map[string]any{"connection_id": f.sharedConn, "time_start": start, "time_end": end, "limit": 2},
			wantHead: []string{window, "Showing alerts 1-2 of 3 matching",
				"more available - use offset=2 for next page"},
			wantRows: []string{"Window alert -1h", "Window alert -2h"},
			denyRows: []string{"Window alert -3h", "Window alert -0h"},
		},
		{
			name:     "all connections, bounded window",
			args:     map[string]any{"time_start": start, "time_end": end},
			wantHead: []string{window, "Showing all 4 matching alerts"},
			wantRows: []string{"Window alert -1h", "Window alert -2h", "Window alert -3h", "alice-private"},
			denyRows: []string{"Window alert -0h", "Window alert -5h", "Tier 2 embedding", "Shared connection alert"},
		},
		{
			name: "all connections, count covers window only",
			args: map[string]any{"time_start": start, "time_end": end, "limit": 3},
			wantHead: []string{window, "Showing alerts 1-3 of 4 matching",
				"more available - use offset=3 for next page"},
		},
		{
			name:     "time_end alone starts seven days before it",
			args:     map[string]any{"connection_id": f.privConn, "time_end": rfc(base.Add(-239 * time.Hour))},
			wantHead: []string{"Time: " + rfc(base.Add(-239*time.Hour-7*24*time.Hour)) + " to ", "Showing all 1 matching alerts"},
			wantRows: []string{"Window alert -240h"},
			denyRows: []string{"Window alert -1h"},
		},
		{
			name: "relative time_start counts back from an older time_end",
			args: map[string]any{"connection_id": f.sharedConn, "time_start": "3h", "time_end": end},
			wantHead: []string{"Time: " + rfc(base.Add(-4*time.Hour)) + " to " + end,
				"Showing all 3 matching alerts"},
			wantRows: []string{"Window alert -1h", "Window alert -2h", "Window alert -3h"},
			denyRows: []string{"Window alert -0h", "Window alert -5h", "Shared connection alert"},
		},
		{
			name:     "without time_end the window is open-ended",
			args:     map[string]any{"connection_id": f.sharedConn, "time_start": start, "time_end": ""},
			wantHead: []string{"Time: since " + start},
			wantRows: []string{"Window alert -0h", "Shared connection alert"},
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

	bad := []struct {
		name string
		args map[string]any
		want string
	}{
		{"single connection, malformed time_end",
			map[string]any{"connection_id": f.sharedConn, "time_end": "yesterday"},
			"Invalid 'time_end' parameter: use RFC 3339"},
		{"all connections, malformed time_end",
			map[string]any{"time_end": "2026-11-21 17:48"},
			"Invalid 'time_end' parameter: use RFC 3339"},
		{"relative time_end",
			map[string]any{"time_end": "24h"},
			"Invalid 'time_end' parameter: use RFC 3339"},
		{"non-string time_end",
			map[string]any{"time_end": 42},
			"Invalid 'time_end' parameter: use RFC 3339"},
		{"single connection, time_end before time_start",
			map[string]any{"connection_id": f.sharedConn, "time_start": end, "time_end": start},
			"time_end must not be before time_start"},
		{"all connections, time_end before time_start",
			map[string]any{"time_start": end, "time_end": start},
			"time_end must not be before time_start"},
	}
	for _, tt := range bad {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := tool.Handler(tt.args)
			if err != nil {
				t.Fatalf("handler error: %v", err)
			}
			text := responseText(resp)
			if !resp.IsError || !strings.Contains(text, tt.want) {
				t.Errorf("want error %q, got (IsError=%v):\n%s", tt.want, resp.IsError, text)
			}
		})
	}
}
