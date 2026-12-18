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
	"strings"
	"unicode/utf8"

	"github.com/pgedge/ai-workbench/server/internal/tsv"
)

// Size limits on a query_database result. The budget holds 100 rows of
// up to 200 characters, so it binds only on wide rows; about 5,000
// tokens, it costs little when resent on every later turn of a chat.
const (
	// queryDatabaseValueChars caps each value in a multi-column result.
	queryDatabaseValueChars = 200
	// queryDatabaseSingleColumnValueChars caps each value when the
	// query selects one column, so a long value can be read in full.
	queryDatabaseSingleColumnValueChars = 20000
	// queryDatabaseResultBudget caps the characters of the TSV rows;
	// the first row is always shown.
	queryDatabaseResultBudget = 20000
)

// queryDatabaseTotalHint ends a partial result's Result line. count_rows
// refuses system catalogs and extension relations, so those need a
// count(*) query instead.
const queryDatabaseTotalHint = "Use count_rows for a user table's total, or SELECT count(*) for a system catalog or extension relation."

// queryDatabasePage is the part of a result query_database shows.
type queryDatabasePage struct {
	TSV        string
	Shown      int
	CutValues  int
	ValueChars int
	OverBudget bool
}

// buildQueryDatabasePage formats rows as TSV, cutting each unescaped
// value to the value cap and stopping before the row that would take
// the rows past the result budget.
func buildQueryDatabasePage(columnNames []string, rows [][]any) queryDatabasePage {
	page := queryDatabasePage{ValueChars: queryDatabaseValueChars}
	if len(columnNames) == 1 {
		page.ValueChars = queryDatabaseSingleColumnValueChars
	}
	if len(columnNames) == 0 {
		return page
	}

	var sb strings.Builder
	sb.WriteString(strings.Join(columnNames, "\t"))
	used := 0
	values := make([]string, len(columnNames))
	for _, row := range rows {
		cut := 0
		rowChars := 0
		for i, v := range row {
			// Cut before escaping, so the length and cut point count
			// the value's own characters, as substr() does.
			s, wasCut := truncateValue(tsv.RawValue(v), page.ValueChars)
			if wasCut {
				cut++
			}
			s = tsv.Escape(s)
			values[i] = s
			rowChars += utf8.RuneCountInString(s) + 1
		}
		if page.Shown > 0 && used+rowChars > queryDatabaseResultBudget {
			page.OverBudget = true
			break
		}
		used += rowChars
		page.Shown++
		page.CutValues += cut
		sb.WriteString("\n")
		sb.WriteString(strings.Join(values[:len(row)], "\t"))
	}
	page.TSV = sb.String()
	return page
}

// truncateValue cuts s to maxChars characters followed by a marker
// giving its full length, and reports whether it cut.
func truncateValue(s string, maxChars int) (string, bool) {
	n := utf8.RuneCountInString(s)
	if n <= maxChars {
		return s, false
	}
	end := 0
	for range maxChars {
		_, size := utf8.DecodeRuneInString(s[end:])
		end += size
	}
	return fmt.Sprintf("%s…[truncated, %d chars]", s[:end], n), true
}

// formatQueryDatabaseResult writes the summary line, the SQL that ran
// and the rows of page. offset is where this page starts, rowCapHit
// says more rows exist beyond those read, and ownOffset says the query
// set its own OFFSET, so the offset argument does not page it.
func formatQueryDatabaseResult(
	sb *strings.Builder,
	page queryDatabasePage,
	sqlQuery string,
	offset int,
	rowCapHit bool,
	ownOffset bool,
) {
	sb.WriteString(queryDatabaseSummary(page, offset, rowCapHit, ownOffset))
	fmt.Fprintf(sb, "\n\nSQL Query:\n%s\n\nResults:\n%s", sqlQuery, page.TSV)
}

// queryDatabaseSummary states how many rows are shown, whether more
// exist and how to reach them, and how many values were cut.
func queryDatabaseSummary(page queryDatabasePage, offset int, rowCapHit, ownOffset bool) string {
	var sb strings.Builder
	switch {
	case page.Shown == 0:
		sb.WriteString("Result: 0 rows.")
	case !page.OverBudget && !rowCapHit:
		fmt.Fprintf(&sb, "Result: %s; no more rows.", rowRange(offset, page.Shown))
	default:
		fmt.Fprintf(&sb, "Result: %s; more rows exist", rowRange(offset, page.Shown))
		if page.OverBudget {
			fmt.Fprintf(&sb, " (output stopped at %d characters; select fewer columns to fit more rows)",
				queryDatabaseResultBudget)
		}
		if ownOffset {
			sb.WriteString(". The query sets its own OFFSET; change it to page. " + queryDatabaseTotalHint)
		} else {
			fmt.Fprintf(&sb, ". Next page: offset=%d. %s", offset+page.Shown, queryDatabaseTotalHint)
		}
	}
	if page.CutValues > 0 {
		noun, verb := "values", "were"
		if page.CutValues == 1 {
			noun, verb = "value", "was"
		}
		fmt.Fprintf(&sb, " %d %s longer than %d characters %s truncated, marked …[truncated, N chars]",
			page.CutValues, noun, page.ValueChars, verb)
		if page.ValueChars < queryDatabaseSingleColumnValueChars {
			fmt.Fprintf(&sb, "; select that column alone to read values up to %d characters.",
				queryDatabaseSingleColumnValueChars)
		} else {
			sb.WriteString("; use substr() to read the rest.")
		}
	}
	return sb.String()
}

// rowRange names the rows of a page of shown rows starting after offset.
func rowRange(offset, shown int) string {
	if shown == 1 {
		return fmt.Sprintf("row %d", offset+1)
	}
	return fmt.Sprintf("rows %d-%d", offset+1, offset+shown)
}
