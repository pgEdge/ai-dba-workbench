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
	"fmt"
	"slices"
	"strings"
	"testing"
)

// Unit tests for the query_datastore handler that need no database. The
// scoping and execution paths are covered against a real datastore in
// query_datastore_integration_test.go.

func TestQueryDatastoreToolDefinition(t *testing.T) {
	tool := QueryDatastoreTool(nil, nil, nil, nil)
	def := tool.Definition

	if def.Name != "query_datastore" {
		t.Errorf("name = %q", def.Name)
	}
	if len(def.InputSchema.Required) != 1 || def.InputSchema.Required[0] != "source" {
		t.Errorf("required = %v, want [source]", def.InputSchema.Required)
	}
	for _, prop := range []string{
		"source", "columns", "connection_ids", "time_start", "time_end",
		"filters", "shape", "group_by", "aggregation", "buckets",
		"order_by", "page", "page_size", "explain",
	} {
		if _, ok := def.InputSchema.Properties[prop]; !ok {
			t.Errorf("input schema lacks %q", prop)
		}
		if !datastoreRequestKeys[prop] {
			t.Errorf("schema property %q is not accepted by the parser", prop)
		}
	}
	if len(def.InputSchema.Properties) != len(datastoreRequestKeys) {
		t.Errorf("schema has %d properties, parser accepts %d keys",
			len(def.InputSchema.Properties), len(datastoreRequestKeys))
	}
	for _, removed := range []string{"query", "sql", "limit", "offset"} {
		if _, ok := def.InputSchema.Properties[removed]; ok {
			t.Errorf("input schema still offers %q", removed)
		}
	}

	// The description must send callers to discovery and to
	// query_metrics for rates, and must not invite them to write SQL.
	for _, text := range []string{def.Description, def.CompactDescription} {
		for _, want := range []string{"describe_datastore", "query_metrics"} {
			if !strings.Contains(text, want) {
				t.Errorf("description lacks %q:\n%s", want, text)
			}
		}
		if strings.Contains(text, "SELECT ") {
			t.Errorf("description still carries SQL examples:\n%s", text)
		}
		// Both point the caller at narrow, filtered first pages and at
		// the total the head line gives.
		for _, want := range []string{"columns", "order_by", "total"} {
			if !strings.Contains(text, want) {
				t.Errorf("description lacks %q:\n%s", want, text)
			}
		}
	}

	pageSize := def.InputSchema.Properties["page_size"].(map[string]any)
	if pageSize["maximum"] != datastoreMaxPageSize || pageSize["default"] != datastoreDefaultPageSize {
		t.Errorf("page_size schema = %v", pageSize)
	}
}

func TestQueryDatastoreRejectsSQL(t *testing.T) {
	// The rejection comes before the pool check, so a caller is told the
	// tool changed whether or not a datastore is configured.
	tool := QueryDatastoreTool(nil, nil, nil, nil)
	for _, key := range []string{"sql", "query"} {
		t.Run(key, func(t *testing.T) {
			resp, err := tool.Handler(map[string]any{key: "SELECT * FROM connections"})
			if err != nil {
				t.Fatalf("handler error: %v", err)
			}
			if !resp.IsError {
				t.Fatal("expected an error response")
			}
			text := resp.Content[0].Text
			for _, want := range []string{"no longer accepts SQL", "describe_datastore"} {
				if !strings.Contains(text, want) {
					t.Errorf("response %q lacks %q", text, want)
				}
			}
		})
	}
}

func TestQueryDatastoreValidationBeforePool(t *testing.T) {
	runToolCases(t, QueryDatastoreTool(nil, nil, nil, nil), []toolCase{
		{name: "missing source", raw: true, wantErr: true, want: "source is required"},
		{name: "unknown parameter", raw: true, args: map[string]any{"source": "alerts", "limit": float64(5)},
			wantErr: true, want: `unknown parameter "limit"`},
		{name: "bad page_size", raw: true, args: map[string]any{"source": "alerts", "page_size": float64(5000)},
			wantErr: true, want: "page_size must be"},
		{name: "nil pool", raw: true, args: map[string]any{"source": "alerts"},
			wantErr: true, want: "Datastore not configured"},
	})
}

func TestWriteDatastorePage(t *testing.T) {
	req := datastoreRequest{Page: 3, PageSize: 10}
	first := datastoreRequest{Page: 1, PageSize: 10}
	cases := []struct {
		name  string
		qr    *queryResult
		req   datastoreRequest
		total int
		want  string
	}{
		{"empty", &queryResult{}, first, 0, "Results (0 rows):"},
		{"empty later page, nothing matches", &queryResult{}, req, 0, "Results (0 rows):"},
		{"empty later page, count failed", &queryResult{}, req, datastoreTotalUnknown, "Results (0 rows):"},
		{"past the end", &queryResult{}, req, 15,
			"Results (0 rows; page 3 is past the end: 15 rows match, so the last page is 2):"},
		{"past the end of the cap", &queryResult{}, datastoreRequest{Page: 5000, PageSize: 20}, datastoreMaxRows + 1,
			"Results (0 rows; page 5000 is past the end: more than 100000 rows match, so the last page is 5000):"},
		{"whole result", &queryResult{Rows: [][]any{{1}, {2}}}, first, 2, "Results (all 2 rows):"},
		{"last page", &queryResult{Rows: [][]any{{1}, {2}}}, req, 22, "Results (rows 21-22 of 22):"},
		{"truncated", &queryResult{Rows: make([][]any, 10), WasTruncated: true}, req, 95,
			"Results (rows 21-30 of 95, more available - use page=4 for the next page):"},
		{"truncated past the cap", &queryResult{Rows: make([][]any, 10), WasTruncated: true}, first, datastoreMaxRows + 1,
			"Results (rows 1-10 of more than 100000, more available - use page=2 for the next page):"},
		{"truncated, count failed", &queryResult{Rows: make([][]any, 10), WasTruncated: true}, req, datastoreTotalUnknown,
			"Results (rows 21-30, more available - use page=4 for the next page):"},
		{"truncated, count behind the page", &queryResult{Rows: make([][]any, 10), WasTruncated: true}, req, 30,
			"Results (rows 21-30, more available - use page=4 for the next page):"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var sb strings.Builder
			writeDatastorePage(&sb, tc.qr, tc.req, tc.total)
			if !strings.HasPrefix(sb.String(), tc.want) {
				t.Errorf("got %q, want prefix %q", sb.String(), tc.want)
			}
		})
	}
}

func TestDatastorePageTotal(t *testing.T) {
	cases := []struct {
		name string
		qr   *queryResult
		page int
		want int
	}{
		{"empty first page", &queryResult{}, 1, 0},
		{"whole result", &queryResult{Rows: make([][]any, 4)}, 1, 4},
		{"last page", &queryResult{Rows: make([][]any, 4)}, 3, 24},
		{"more rows", &queryResult{Rows: make([][]any, 10), WasTruncated: true}, 1, datastoreTotalUnknown},
		{"empty later page", &queryResult{}, 2, datastoreTotalUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := datastorePageTotal(tc.qr, datastoreRequest{Page: tc.page, PageSize: 10})
			if got != tc.want {
				t.Errorf("total = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestCutText(t *testing.T) {
	cases := []struct {
		name   string
		in     string
		limit  int
		want   string
		wasCut bool
	}{
		{"short", "abc", 5, "abc", false},
		{"exact", "abcde", 5, "abcde", false},
		{"long", "abcdefgh", 5, "abcde…[+3 chars]", true},
		// Multi-byte text is counted and cut in characters, not bytes,
		// so a cut never splits a character.
		{"multi-byte within the limit", "ééééé", 5, "ééééé", false},
		{"multi-byte over the limit", "éééééé", 5, "ééééé…[+1 chars]", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, cut := cutText(tc.in, tc.limit)
			if got != tc.want || cut != tc.wasCut {
				t.Errorf("cutText(%q, %d) = %q, %v; want %q, %v", tc.in, tc.limit, got, cut, tc.want, tc.wasCut)
			}
		})
	}
}

func TestCutLongValues(t *testing.T) {
	long := strings.Repeat("x", 12)
	rows := [][]any{
		{int64(7), long, "short", nil},
		{map[string]any{"key": long}, []any{long}, 3.5, map[string]any{"k": 1}},
	}
	if n := cutLongValues(rows, 10); n != 3 {
		t.Errorf("cut %d values, want 3", n)
	}
	want := [][]any{
		{int64(7), "xxxxxxxxxx…[+2 chars]", "short", nil},
		{`{"key":"xx…[+12 chars]`, `["xxxxxxxx…[+6 chars]`, 3.5, map[string]any{"k": 1}},
	}
	for r := range rows {
		for c := range rows[r] {
			if fmt.Sprint(rows[r][c]) != fmt.Sprint(want[r][c]) {
				t.Errorf("row %d column %d = %v, want %v", r, c, rows[r][c], want[r][c])
			}
		}
	}
}

func TestWriteDatastoreNotes(t *testing.T) {
	cases := []struct {
		name string
		req  datastoreRequest
		cut  int
		want []string
	}{
		{"none", datastoreRequest{}, 0, nil},
		{"lowered page_size", datastoreRequest{RequestedPageSize: 1000}, 0,
			[]string{"page_size 1000 is above the maximum of 200; pages hold 200 rows."}},
		{"cut values", datastoreRequest{}, 4,
			[]string{"4 values longer than 200 characters are cut, marked …[+N chars]; name the columns you need in columns to read them whole."}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var sb strings.Builder
			writeDatastoreNotes(&sb, tc.req, tc.cut)
			got := strings.Split(strings.TrimSuffix(sb.String(), "\n"), "\n")
			if len(tc.want) == 0 {
				if sb.Len() != 0 {
					t.Errorf("unexpected notes %q", sb.String())
				}
				return
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("notes = %q, want %q", got, tc.want)
			}
		})
	}
}
