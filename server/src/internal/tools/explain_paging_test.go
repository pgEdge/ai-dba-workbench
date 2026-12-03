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
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestIsExplainStatement(t *testing.T) {
	for sql, want := range map[string]bool{
		"EXPLAIN SELECT 1":              true,
		"  /* c */ explain (ANALYZE) x": true,
		"SELECT 'EXPLAIN'":              false,
		"EXPLAINX":                      false,
		"":                              false,
	} {
		if got := isExplainStatement(sql); got != want {
			t.Errorf("isExplainStatement(%q) = %v, want %v", sql, got, want)
		}
	}
}

// TestQueryDatabaseExplainsUnmodifiedQueryIntegration checks that
// query_database explains the caller's statement as written: a plan
// that depends on a LIMIT shows no Limit node when the query has none,
// for both EXPLAIN and EXPLAIN ANALYZE, and the plan's rows are paged
// by limit and offset.
func TestQueryDatabaseExplainsUnmodifiedQueryIntegration(t *testing.T) {
	client, _ := newQueryDatabaseTestClient(t, true)

	run := func(t *testing.T, args map[string]any) string {
		t.Helper()
		args["__context"] = context.Background()
		resp, text := runQueryDatabase(t, client, args)
		if resp.IsError {
			t.Fatalf("unexpected error: %q", text)
		}
		return text
	}

	const query = "SELECT g FROM generate_series(1, 100000) AS g ORDER BY g DESC"
	for _, prefix := range []string{"EXPLAIN ", "EXPLAIN ANALYZE "} {
		t.Run(prefix+"without a LIMIT", func(t *testing.T) {
			text := run(t, map[string]any{"query": prefix + query, "limit": 50})
			if strings.Contains(text, "Limit") {
				t.Errorf("plan has a Limit node the query does not: %q", text)
			}
			if !strings.Contains(text, "Sort") {
				t.Errorf("expected a Sort node: %q", text)
			}
			if strings.Contains(text, "\nLIMIT") || strings.Contains(text, "\nOFFSET") {
				t.Errorf("the statement shown was modified: %q", text)
			}
		})

		t.Run(prefix+"with the caller's LIMIT", func(t *testing.T) {
			text := run(t, map[string]any{"query": prefix + query + " LIMIT 5"})
			if !strings.Contains(text, "Limit") {
				t.Errorf("expected the caller's Limit node: %q", text)
			}
		})
	}

	t.Run("plan rows are paged", func(t *testing.T) {
		// The plan's row count depends on server settings: VERBOSE adds a
		// Query Identifier row only when compute_query_id is on.
		full := run(t, map[string]any{"query": "EXPLAIN (VERBOSE) " + query})
		m := regexp.MustCompile(`Result: rows 1-(\d+); no more rows\.`).FindStringSubmatch(full)
		if m == nil {
			t.Fatalf("expected the whole plan on one page: %q", full)
		}
		n, err := strconv.Atoi(m[1])
		if err != nil || n < 3 {
			t.Fatalf("expected a plan of at least 3 rows to page through, got %q: %q", m[1], full)
		}

		first := run(t, map[string]any{"query": "EXPLAIN (VERBOSE) " + query, "limit": 1})
		if !strings.Contains(first, "Result: row 1; more rows exist. Next page: offset=1.") {
			t.Errorf("expected a truncated first page: %q", first)
		}

		second := run(t, map[string]any{"query": "EXPLAIN (VERBOSE) " + query,
			"limit": 1, "offset": 1})
		if !strings.Contains(second, "Result: row 2; more rows exist. Next page: offset=2.") {
			t.Errorf("expected the second plan row: %q", second)
		}
		line := func(text string) string {
			lines := strings.Split(strings.TrimSpace(text), "\n")
			return lines[len(lines)-1]
		}
		if line(first) == line(second) {
			t.Errorf("pages repeat the same row %q", line(first))
		}

		tail := run(t, map[string]any{"query": "EXPLAIN (VERBOSE) " + query,
			"limit": 3, "offset": n - 2})
		if want := fmt.Sprintf("Result: rows %d-%d; no more rows.", n-1, n); !strings.Contains(tail, want) {
			t.Errorf("expected the last two plan rows: %q", tail)
		}

		beyond := run(t, map[string]any{"query": "EXPLAIN " + query, "offset": 1000})
		if !strings.Contains(beyond, "Result: 0 rows.") {
			t.Errorf("expected no plan rows past the end: %q", beyond)
		}
	})
}
