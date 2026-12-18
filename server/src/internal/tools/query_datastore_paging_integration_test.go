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
)

// seedLongAlerts replaces the fixture's alerts with n alerts on the
// visible connection, each with an ai_analysis of 2,000 characters and
// a description whose credential straddles the cut point.
func seedLongAlerts(t *testing.T, f *datastoreFixture, n int) {
	t.Helper()
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `DELETE FROM alert_acknowledgments`); err != nil {
		t.Fatalf("clear acknowledgments: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `DELETE FROM alerts`); err != nil {
		t.Fatalf("clear alerts: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `
        INSERT INTO alerts (id, alert_type, connection_id, title, description, status, triggered_at, ai_analysis)
        SELECT 100 + i, 'threshold', $1, 'alert ' || i,
               repeat('d', 170) || ' ALTER ROLE app PASSWORD ''example-secret''',
               CASE WHEN i % 5 = 0 THEN 'active' ELSE 'cleared' END,
               now() - i * interval '1 minute', repeat('a', 2000)
        FROM generate_series(1, $2) AS i`, f.visible, n); err != nil {
		t.Fatalf("seed alerts: %v", err)
	}
}

func TestQueryDatastoreCutsLongValuesIntegration(t *testing.T) {
	f := newDatastoreFixture(t)
	seedLongAlerts(t, f, 3)
	tool := f.tool()
	admin := superuserContext()

	t.Run("columns omitted", func(t *testing.T) {
		text, isErr := call(t, tool, admin, map[string]any{"source": "alerts"})
		if isErr {
			t.Fatalf("query failed: %s", text)
		}
		if !strings.Contains(text, "6 values longer than 200 characters are cut") {
			t.Errorf("no cut note: %s", text)
		}
		if !strings.Contains(text, "Results (all 3 rows):") {
			t.Errorf("no head line: %s", text)
		}
		rows := parseResultRows(t, text)
		if len(rows) != 3 {
			t.Fatalf("rows = %d, want 3", len(rows))
		}
		for _, r := range rows {
			if want := strings.Repeat("a", 200) + "…[+1800 chars]"; r["ai_analysis"] != want {
				t.Errorf("ai_analysis = %q, want %q", r["ai_analysis"], want)
			}
			// Masking runs before the cut, so the credential that
			// straddles the cut point is masked, not cut in two.
			if strings.Contains(r["description"], "exam") || !strings.Contains(r["description"], "…[+") {
				t.Errorf("description = %q", r["description"])
			}
		}
	})

	t.Run("columns named", func(t *testing.T) {
		text, isErr := call(t, tool, admin, map[string]any{"source": "alerts", "columns": []any{"id", "ai_analysis"}})
		if isErr || strings.Contains(text, "cut") {
			t.Fatalf("named columns should come back whole: %s", text)
		}
		for _, r := range parseResultRows(t, text) {
			if r["ai_analysis"] != strings.Repeat("a", 2000) {
				t.Errorf("ai_analysis cut to %d characters", len(r["ai_analysis"]))
			}
		}
	})
	// The aggregate shape names no columns, but its group keys must
	// stay whole, or two groups could read alike.
	t.Run("aggregate group keys", func(t *testing.T) {
		text, isErr := call(t, tool, admin, map[string]any{"source": "alerts", "shape": "aggregate",
			"aggregation": "count", "group_by": []any{"ai_analysis"}})
		if isErr || strings.Contains(text, "cut") {
			t.Fatalf("group keys should come back whole: %s", text)
		}
		rows := parseResultRows(t, text)
		if len(rows) != 1 || rows[0]["ai_analysis"] != strings.Repeat("a", 2000) || rows[0]["count"] != "3" {
			t.Errorf("rows = %v", rows)
		}
	})
}

func TestQueryDatastoreTotalsIntegration(t *testing.T) {
	f := newDatastoreFixture(t)
	seedLongAlerts(t, f, 120)
	tool := f.tool()
	user := f.userCtx()
	narrow := func(extra map[string]any) map[string]any {
		args := map[string]any{"source": "alerts", "columns": []any{"id", "status"}}
		for k, v := range extra {
			args[k] = v
		}
		return args
	}

	cases := []struct {
		name string
		args map[string]any
		want string
		rows int
		note string
	}{
		{"default page", narrow(nil),
			"Results (rows 1-50 of 120, more available - use page=2 for the next page):", 50, ""},
		{"last page", narrow(map[string]any{"page": float64(3)}), "Results (rows 101-120 of 120):", 20, ""},
		{"past the end", narrow(map[string]any{"page": float64(4)}),
			"Results (0 rows; page 4 is past the end: 120 rows match, so the last page is 3):", 0, ""},
		{"filtered", narrow(map[string]any{"filters": []any{map[string]any{"column": "status", "op": "=", "value": "active"}}}),
			"Results (all 24 rows):", 24, ""},
		// 120 rows fit one lowered page, so the whole result comes back
		// with the note.
		{"lowered page_size", narrow(map[string]any{"page_size": float64(1000)}),
			"Results (all 120 rows):", 120, "page_size 1000 is above the maximum of 200; pages hold 200 rows."},
		{"metric latest", map[string]any{"source": "pg_sys_os_info", "shape": "latest", "page_size": float64(1)},
			"Results (rows 1-1 of 2, more available - use page=2 for the next page):", 1, ""},
		{"aggregate", map[string]any{"source": "alerts", "shape": "aggregate", "aggregation": "count",
			"group_by": []any{"status"}, "page_size": float64(1)},
			"Results (rows 1-1 of 2, more available - use page=2 for the next page):", 1, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text, isErr := call(t, tool, user, tc.args)
			if isErr {
				t.Fatalf("query failed: %s", text)
			}
			if tc.note != "" && !strings.Contains(text, tc.note) {
				t.Errorf("want note %q in:\n%.400s", tc.note, text)
			}
			if !strings.Contains(text, tc.want) {
				t.Errorf("want %q in:\n%.400s", tc.want, text)
			}
			if got := len(parseResultRows(t, text)); got != tc.rows {
				t.Errorf("rows = %d, want %d", got, tc.rows)
			}
		})
	}
}

func TestDatastoreCountFailuresIntegration(t *testing.T) {
	f := newDatastoreFixture(t)
	ctx := context.Background()

	if got := runDatastoreCount(ctx, f.pool, "alerts", "SELECT count(*) FROM no_such_table", nil); got != datastoreTotalUnknown {
		t.Errorf("failed statement: total = %d, want unknown", got)
	}
	if got := runDatastoreCount(ctx, f.pool, "alerts", "SELECT 'many'", nil); got != datastoreTotalUnknown {
		t.Errorf("non-integer count: total = %d, want unknown", got)
	}
	if got := runDatastoreCount(ctx, f.pool, "alerts", "SELECT 1, 2", nil); got != datastoreTotalUnknown {
		t.Errorf("two columns: total = %d, want unknown", got)
	}
	if got := runDatastoreCount(ctx, f.pool, "alerts", "SELECT count(*) FROM alerts", nil); got != 3 {
		t.Errorf("fixture alerts: total = %d, want 3", got)
	}

	src, err := lookupDatastoreSource(ctx, f.pool, "alerts")
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	bad := datastoreRequest{Source: "alerts", Shape: datastoreShapeRows, Page: 1}
	if got := countDatastoreRows(ctx, f.pool, src, bad, visibleSet{All: true}, time.Now()); got != datastoreTotalUnknown {
		t.Errorf("unbuildable count: total = %d, want unknown", got)
	}
}
