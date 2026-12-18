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
	"strings"
	"testing"
	"time"

	"github.com/pgedge/ai-workbench/server/internal/auth"
	"github.com/pgedge/ai-workbench/server/internal/database"
)

// The tools print their windows in UTC, so a time pgx decodes in the
// server's local zone must print in UTC too. These tests pass a time in
// New York's zone, or run where TZ names a zone other than UTC.

func newYork(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("load America/New_York: %v", err)
	}
	return loc
}

func TestToolTimesPrintInUTC(t *testing.T) {
	at := time.Date(2026, 1, 5, 5, 0, 0, 0, newYork(t))
	const want = "2026-01-05T10:00:00Z"

	if got := formatUTC(at); got != want {
		t.Errorf("formatUTC = %q, want %q", got, want)
	}
	if got := formatOptionalTime(&at); got != want {
		t.Errorf("formatOptionalTime = %q, want %q", got, want)
	}
	if got := alertHistoryTimeInfo(&at, &at); got != want+" to "+want {
		t.Errorf("alertHistoryTimeInfo = %q, want %q", got, want+" to "+want)
	}

	result := &database.TimelineResult{TotalCount: 1, Events: []database.TimelineEvent{
		{ConnectionID: 1, EventType: database.EventTypeAlertFired, OccurredAt: at},
	}}
	text := formatTimelineEvents(result, true, 1, "db", at, at.Add(time.Hour), 10)
	for _, w := range []string{"Window: 2026-01-05T10:00:00Z - 2026-01-05T11:00:00Z",
		"\t" + want + "\t" + database.EventTypeAlertFired} {
		if !strings.Contains(text, w) {
			t.Errorf("timeline lacks %q:\n%s", w, text)
		}
	}

	// min_at, max_at, rise_at and peak_at all print in UTC.
	times := []time.Time{at, at.Add(30 * time.Minute)}
	var sb strings.Builder
	writeMetricsSummary(&sb, []string{"n"},
		summarizeMetrics(times, [][]any{{1.0}, {2.0}}, 1),
		summarizeMetrics(times, [][]any{{9.0}, {3.0}}, 1))
	const later = "2026-01-05T10:30:00Z"
	wantRow := "n\t1\t" + want + "\t2\t" + later + "\t1.5\t2\t1\t" + later + "\t9\t" + want + "\n"
	if got := sb.String(); !strings.HasSuffix(got, wantRow) {
		t.Errorf("summary = %q, want row %q", got, wantRow)
	}
}

// TestTimelineEventTimesUTCIntegration reads the times back through pgx,
// which decodes them in the local zone.
func TestTimelineEventTimesUTCIntegration(t *testing.T) {
	pool, ds, cleanup := newTimelineTestEnv(t)
	defer cleanup()
	connID, base := seedTimelineFixtures(t, pool)

	tool := asSuperuser(GetTimelineEventsTool(ds, testRBACChecker(t), nil, nil))
	resp, err := tool.Handler(map[string]any{"connection_id": float64(connID)})
	if err != nil || resp.IsError {
		t.Fatalf("handler: %v %v", err, resp.Content)
	}
	body := resp.Content[0].Text
	fired := base.UTC().Format(time.RFC3339) + "\t" + database.EventTypeAlertFired
	if !strings.Contains(body, fired) {
		t.Errorf("want the fired alert at %q:\n%s", fired, body)
	}
	assertTSVTimesUTC(t, body, "event_time")
}

func TestAlertHistoryTimesUTCIntegration(t *testing.T) {
	f := newAlertHistoryFixture(t)
	triggered := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	if _, err := f.pool.Exec(context.Background(), `
		INSERT INTO alerts (alert_type, connection_id, severity, title,
		                    description, status, triggered_at, cleared_at)
		VALUES ('threshold', $1, 'warning', 'UTC alert', 'test alert',
		        'cleared', $2, $3)`,
		f.sharedConn, triggered, triggered.Add(30*time.Minute)); err != nil {
		t.Fatalf("insert alert: %v", err)
	}
	tool := f.superuserTool(t)

	window := map[string]any{"time_start": "2026-01-05T09:00:00Z", "time_end": "2026-01-05T11:00:00Z"}
	for name, extra := range map[string]map[string]any{
		"single connection": {"connection_id": f.sharedConn},
		"all connections":   {},
	} {
		t.Run(name, func(t *testing.T) {
			args := map[string]any{}
			for k, v := range window {
				args[k] = v
			}
			for k, v := range extra {
				args[k] = v
			}
			body := mustSuccess(t, tool, args)
			for _, w := range []string{"2026-01-05T09:00:00Z to 2026-01-05T11:00:00Z",
				"\t2026-01-05T10:00:00Z\twarning\tUTC alert\t", "\t2026-01-05T10:30:00Z\t"} {
				if !strings.Contains(body, w) {
					t.Errorf("result lacks %q:\n%s", w, body)
				}
			}
		})
	}
}

func TestRecallMemoriesCreatedUTCIntegration(t *testing.T) {
	store, _, cleanup := newMemoryEmbeddingStore(t)
	defer cleanup()

	mem, err := store.Store(context.Background(), "embed-user", "user", "fact",
		"The primary replica lives in eu-west-2.", false,
		[]float32{0.1, 0.2, 0.3}, "gemini-embedding-001")
	if err != nil {
		t.Fatalf("seed memory: %v", err)
	}

	const apiKey = "test-gemini-key"
	srv := newMockGeminiEmbeddingServer(t, apiKey)
	defer srv.Close()
	tool := RecallMemoriesTool(store, geminiEmbeddingConfig(srv.URL, apiKey))
	resp, err := tool.Handler(map[string]any{
		"query":     "where is the primary replica",
		"__context": context.WithValue(context.Background(), auth.UsernameContextKey, "embed-user"),
	})
	if err != nil || resp.IsError {
		t.Fatalf("handler: %v %v", err, resp.Content)
	}
	want := "Created:  " + mem.CreatedAt.UTC().Format("2006-01-02 15:04:05") + " UTC\n"
	if body := resp.Content[0].Text; !strings.Contains(body, want) {
		t.Errorf("want %q:\n%s", want, body)
	}
}

// assertTSVTimesUTC checks that every value in the named TSV column is an
// RFC 3339 time in UTC.
func assertTSVTimesUTC(t *testing.T, body, column string) {
	t.Helper()
	lines := strings.Split(body, "\n")
	col := -1
	for i, line := range lines {
		fields := strings.Split(line, "\t")
		if col < 0 {
			for c, name := range fields {
				if name == column {
					col = c
				}
			}
			continue
		}
		if line == "" {
			break
		}
		if col >= len(fields) {
			t.Fatalf("line %d has no %s column: %q", i, column, line)
		}
		if _, err := time.Parse(time.RFC3339, fields[col]); err != nil || !strings.HasSuffix(fields[col], "Z") {
			t.Errorf("line %d: %s = %q, want an RFC 3339 time in UTC", i, column, fields[col])
		}
	}
	if col < 0 {
		t.Fatalf("no %s column in:\n%s", column, body)
	}
}
