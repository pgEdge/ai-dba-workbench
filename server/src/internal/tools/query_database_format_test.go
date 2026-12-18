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
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncateValue(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		max     int
		want    string
		wantCut bool
	}{
		{"empty", "", 5, "", false},
		{"shorter", "abc", 5, "abc", false},
		{"exact", "abcde", 5, "abcde", false},
		{"longer", "abcdefg", 5, "abcde…[truncated, 7 chars]", true},
		{"multibyte kept whole", "ééééééé", 3, "ééé…[truncated, 7 chars]", true},
		{"zero cap", "ab", 0, "…[truncated, 2 chars]", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, cut := truncateValue(tt.in, tt.max)
			if got != tt.want || cut != tt.wantCut {
				t.Errorf("truncateValue(%q, %d) = %q, %v; want %q, %v",
					tt.in, tt.max, got, cut, tt.want, tt.wantCut)
			}
			if !utf8.ValidString(got) {
				t.Errorf("result is not valid UTF-8: %q", got)
			}
		})
	}
}

func TestBuildQueryDatabasePage(t *testing.T) {
	long := strings.Repeat("x", 500)
	huge := strings.Repeat("y", queryDatabaseSingleColumnValueChars+10)
	// Each wide row is 99 values of 200 characters plus the id, over
	// the budget on its own.
	wideRow := func(id int) []any {
		row := []any{id}
		for range 99 {
			row = append(row, long)
		}
		return row
	}
	wideCols := make([]string, 100)
	for i := range wideCols {
		wideCols[i] = "c"
	}
	// Rows of 1,000 characters: 20 fit the budget.
	medium := strings.Repeat("m", 199)
	mediumRow := []any{medium, medium, medium, medium, medium}
	mediumRows := make([][]any, 30)
	for i := range mediumRows {
		mediumRows[i] = mediumRow
	}

	tests := []struct {
		name           string
		cols           []string
		rows           [][]any
		wantShown      int
		wantCut        int
		wantValueChars int
		wantOverBudget bool
		wantTSVPrefix  string
	}{
		{
			name: "no columns", cols: nil, rows: nil,
			wantValueChars: queryDatabaseValueChars,
		},
		{
			name: "no rows", cols: []string{"a", "b"}, rows: nil,
			wantValueChars: queryDatabaseValueChars, wantTSVPrefix: "a\tb",
		},
		{
			name: "short values untouched", cols: []string{"a", "b"},
			rows:      [][]any{{1, "x"}, {2, nil}},
			wantShown: 2, wantValueChars: queryDatabaseValueChars,
			wantTSVPrefix: "a\tb\n1\tx\n2\t",
		},
		{
			name: "long value cut in a multi-column result", cols: []string{"id", "body"},
			rows:      [][]any{{1, long}},
			wantShown: 1, wantCut: 1, wantValueChars: queryDatabaseValueChars,
			wantTSVPrefix: "id\tbody\n1\t" + long[:200] + "…[truncated, 500 chars]",
		},
		{
			// Newlines near the cap: the cut counts raw characters, so
			// 199 x and a newline fit and the newline is escaped whole.
			name: "escapes counted after the cut", cols: []string{"id", "body"},
			rows:      [][]any{{1, strings.Repeat("x", 199) + "\n\tz"}},
			wantShown: 1, wantCut: 1, wantValueChars: queryDatabaseValueChars,
			wantTSVPrefix: "id\tbody\n1\t" + strings.Repeat("x", 199) + "\\n…[truncated, 202 chars]",
		},
		{
			name: "tab at the cap is not split", cols: []string{"id", "body"},
			rows:      [][]any{{1, strings.Repeat("x", 200) + "\tz"}},
			wantShown: 1, wantCut: 1, wantValueChars: queryDatabaseValueChars,
			wantTSVPrefix: "id\tbody\n1\t" + strings.Repeat("x", 200) + "…[truncated, 202 chars]",
		},
		{
			name: "escaped value of 200 raw characters is not cut", cols: []string{"id", "body"},
			rows:      [][]any{{1, strings.Repeat("\n", 200)}},
			wantShown: 1, wantValueChars: queryDatabaseValueChars,
			wantTSVPrefix: "id\tbody\n1\t" + strings.Repeat("\\n", 200),
		},
		{
			name: "literal backslash at the cap is data, not a split escape", cols: []string{"id", "body"},
			rows:      [][]any{{1, strings.Repeat("x", 199) + `\` + "n" + strings.Repeat("y", 10)}},
			wantShown: 1, wantCut: 1, wantValueChars: queryDatabaseValueChars,
			wantTSVPrefix: "id\tbody\n1\t" + strings.Repeat("x", 199) + `\` + "…[truncated, 211 chars]",
		},
		{
			name: "single column keeps a long value", cols: []string{"body"},
			rows:      [][]any{{long}},
			wantShown: 1, wantValueChars: queryDatabaseSingleColumnValueChars,
			wantTSVPrefix: "body\n" + long,
		},
		{
			name: "single column cuts past its own cap", cols: []string{"body"},
			rows:      [][]any{{huge}},
			wantShown: 1, wantCut: 1, wantValueChars: queryDatabaseSingleColumnValueChars,
			wantTSVPrefix: "body\n" + huge[:queryDatabaseSingleColumnValueChars] + "…[truncated, 20010 chars]",
		},
		{
			name: "budget stops later rows", cols: []string{"a", "b", "c", "d", "e"},
			rows:      mediumRows,
			wantShown: 20, wantValueChars: queryDatabaseValueChars, wantOverBudget: true,
			wantTSVPrefix: "a\tb\tc\td\te\n" + medium,
		},
		{
			name: "first row shown even over budget", cols: wideCols,
			rows:      [][]any{wideRow(1), wideRow(2)},
			wantShown: 1, wantCut: 99, wantValueChars: queryDatabaseValueChars, wantOverBudget: true,
			wantTSVPrefix: strings.Join(wideCols, "\t") + "\n1\t",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			page := buildQueryDatabasePage(tt.cols, tt.rows)
			if page.Shown != tt.wantShown || page.CutValues != tt.wantCut ||
				page.ValueChars != tt.wantValueChars || page.OverBudget != tt.wantOverBudget {
				t.Errorf("page = shown %d cut %d cap %d over %v; want %d %d %d %v",
					page.Shown, page.CutValues, page.ValueChars, page.OverBudget,
					tt.wantShown, tt.wantCut, tt.wantValueChars, tt.wantOverBudget)
			}
			if !strings.HasPrefix(page.TSV, tt.wantTSVPrefix) {
				t.Errorf("TSV starts %q, want prefix %q", qdHead(page.TSV, 80), qdHead(tt.wantTSVPrefix, 80))
			}
			if got := strings.Count(page.TSV, "\n"); len(tt.cols) > 0 && got != page.Shown {
				t.Errorf("TSV has %d data rows, page says %d", got, page.Shown)
			}
			if page.Shown > 1 && utf8.RuneCountInString(page.TSV) > queryDatabaseResultBudget+1000 {
				t.Errorf("TSV of %d characters is over the budget", utf8.RuneCountInString(page.TSV))
			}
		})
	}
}

// qdHead returns the first n bytes of s, for error messages.
func qdHead(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func TestQueryDatabaseSummary(t *testing.T) {
	tests := []struct {
		name      string
		page      queryDatabasePage
		offset    int
		rowCapHit bool
		ownOffset bool
		want      string
	}{
		{
			name: "empty", page: queryDatabasePage{ValueChars: 200},
			want: "Result: 0 rows.",
		},
		{
			name: "complete", page: queryDatabasePage{Shown: 12, ValueChars: 200},
			want: "Result: rows 1-12; no more rows.",
		},
		{
			name: "complete later page", page: queryDatabasePage{Shown: 3, ValueChars: 200},
			offset: 100,
			want:   "Result: rows 101-103; no more rows.",
		},
		{
			name: "row cap", page: queryDatabasePage{Shown: 100, ValueChars: 200},
			rowCapHit: true,
			want:      "Result: rows 1-100; more rows exist. Next page: offset=100. Use count_rows for a user table's total, or SELECT count(*) for a system catalog or extension relation.",
		},
		{
			name: "budget with cut values", page: queryDatabasePage{Shown: 37, CutValues: 74, ValueChars: 200, OverBudget: true},
			offset: 10, rowCapHit: true,
			want: "Result: rows 11-47; more rows exist (output stopped at 20000 characters; " +
				"select fewer columns to fit more rows). Next page: offset=47. Use count_rows for a user table's total, or SELECT count(*) for a system catalog or extension relation. " +
				"74 values longer than 200 characters were truncated, marked …[truncated, N chars]; " +
				"select that column alone to read values up to 20000 characters.",
		},
		{
			name: "own offset", page: queryDatabasePage{Shown: 5, ValueChars: 200},
			rowCapHit: true, ownOffset: true,
			want: "Result: rows 1-5; more rows exist. The query sets its own OFFSET; change it to page. " +
				"Use count_rows for a user table's total, or SELECT count(*) for a system catalog or extension relation.",
		},
		{
			name: "single column cut", page: queryDatabasePage{Shown: 1, CutValues: 1, ValueChars: 20000},
			want: "Result: row 1; no more rows. 1 value longer than 20000 characters was truncated, " +
				"marked …[truncated, N chars]; use substr() to read the rest.",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := queryDatabaseSummary(tt.page, tt.offset, tt.rowCapHit, tt.ownOffset)
			if got != tt.want {
				t.Errorf("summary =\n%q\nwant\n%q", got, tt.want)
			}
		})
	}
}

func TestFormatQueryDatabaseResult(t *testing.T) {
	var sb strings.Builder
	page := queryDatabasePage{TSV: "n\n1\n2", Shown: 2, ValueChars: 200}
	formatQueryDatabaseResult(&sb, page, "SELECT 1", 0, false, false)
	want := "Result: rows 1-2; no more rows.\n\nSQL Query:\nSELECT 1\n\nResults:\nn\n1\n2"
	if got := sb.String(); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
