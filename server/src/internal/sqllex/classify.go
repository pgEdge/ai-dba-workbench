/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

package sqllex

import (
	"slices"
	"strings"
)

// Refusal says why ClassifyReadStatement refused a statement, or
// Accepted when it did not.
type Refusal int

const (
	// Accepted means the statement passed every check.
	Accepted Refusal = iota
	// RefusedMultipleStatements means the input holds more than one
	// statement under some reading of a plain '...' literal.
	RefusedMultipleStatements
	// RefusedLeadingKeyword means the first keyword, after leading
	// comments, is not in the caller's allowed set; that includes input
	// with no code at all.
	RefusedLeadingKeyword
	// RefusedModifyingWith means a WITH statement holds a data-modifying
	// or DDL keyword in its code.
	RefusedModifyingWith
)

// Classification is the result of ClassifyReadStatement.
type Classification struct {
	Refusal Refusal
	// Keyword is the first keyword for RefusedLeadingKeyword (empty when
	// there is none) and the keyword found for RefusedModifyingWith.
	Keyword string
}

// withModifyingKeywords are the words that refuse a WITH statement.
// INSERT, UPDATE, DELETE and MERGE can each be a CTE body or the main
// statement and change data; the DDL words cannot appear in a valid WITH
// statement, so refusing them costs nothing.
var withModifyingKeywords = []string{
	"INSERT", "UPDATE", "DELETE", "MERGE",
	"DROP", "ALTER", "TRUNCATE", "CREATE",
}

// ClassifyReadStatement checks that sql is exactly one statement whose
// first keyword, after leading comments, is one of allowed (upper case),
// and that a WITH statement has none of withModifyingKeywords in its
// code. A trailing semicolon and comments after it are not a statement.
//
// Every check runs under each reading of a plain '...' literal (see
// StringReadings) and fails closed: input that splits into several
// statements, or shows a keyword outside a literal, under either reading
// is refused. Keywords inside comments, literals and quoted identifiers
// do not count. The check is lexical, so an unquoted column named, say,
// update inside a WITH statement is refused too.
//
// It does not look for side-effecting function calls; callers apply
// CallsSideEffectingFunctionUnderAnyReading as their tool requires.
func ClassifyReadStatement(sql string, allowed ...string) Classification {
	for _, reading := range StringReadings {
		if len(SplitStatements(sql, reading)) > 1 {
			return Classification{Refusal: RefusedMultipleStatements}
		}
	}

	keyword := FirstKeyword(sql)
	if keyword == "" || !slices.Contains(allowed, keyword) {
		return Classification{Refusal: RefusedLeadingKeyword, Keyword: keyword}
	}

	if keyword == "WITH" {
		for _, reading := range StringReadings {
			code := strings.ToUpper(MaskNonCode(sql, reading))
			for _, kw := range withModifyingKeywords {
				if containsWord(code, kw) {
					return Classification{Refusal: RefusedModifyingWith, Keyword: kw}
				}
			}
		}
	}
	return Classification{Refusal: Accepted}
}

// containsWord reports whether word appears in s as a word of its own
// rather than inside an identifier. PostgreSQL identifiers continue
// through $, so foo$delete and delete$foo are single names.
func containsWord(s, word string) bool {
	for from := 0; ; {
		pos := strings.Index(s[from:], word)
		if pos < 0 {
			return false
		}
		start := from + pos
		end := start + len(word)
		if !ContinuesIdentifier(s, start) &&
			(end == len(s) || (!IsIdentChar(s[end]) && s[end] != '$')) {
			return true
		}
		from = start + 1
	}
}
