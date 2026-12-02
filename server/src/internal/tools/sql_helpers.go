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
	"regexp"

	"github.com/pgedge/ai-workbench/server/internal/sqllex"
)

// Precompiled regexes for SQL clause detection. These match LIMIT and
// OFFSET as standalone SQL keywords followed by a numeric value, avoiding
// false positives from column names such as "credit_limit".
var (
	limitClauseRe  = regexp.MustCompile(`(?i)\bLIMIT\s+\d+`)
	offsetClauseRe = regexp.MustCompile(`(?i)\bOFFSET\s+\d+`)
)

// hasLimitClause reports whether sql already contains a LIMIT clause
// as a standalone keyword (not as part of a column or table name).
func hasLimitClause(sql string) bool {
	return limitClauseRe.MatchString(sql)
}

// hasOffsetClause reports whether sql already contains an OFFSET clause
// as a standalone keyword (not as part of a column or table name).
func hasOffsetClause(sql string) bool {
	return offsetClauseRe.MatchString(sql)
}

// queryDatabaseKeywords are the first keywords query_database runs.
var queryDatabaseKeywords = []string{"SELECT", "SHOW", "VALUES", "TABLE", "EXPLAIN", "WITH"}

// queryDatabaseGuardError returns the refusal for a statement
// query_database must not run, or an empty string for one it may. A
// statement must be a single statement (sqllex.ClassifyReadStatement)
// starting with one of queryDatabaseKeywords after any leading comments,
// a WITH statement must not modify data, and no statement may call a
// known side-effecting function: a read-only transaction stops none of
// those (issue #646). The call is looked for under both readings of a
// plain '...' literal, because the tool does not know the server's
// standard_conforming_strings setting. This is a guardrail, not a
// security boundary; see package sqllex.
func queryDatabaseGuardError(sql string) string {
	c := sqllex.ClassifyReadStatement(sql, queryDatabaseKeywords...)
	switch c.Refusal {
	case sqllex.RefusedMultipleStatements:
		return queryDatabaseMultiStatementError
	case sqllex.RefusedModifyingWith:
		return fmt.Sprintf(queryDatabaseModifyingWithError, c.Keyword)
	case sqllex.Accepted:
		if !sqllex.CallsSideEffectingFunctionUnderAnyReading(sql) {
			return ""
		}
	}
	return queryDatabaseReadOnlyError
}

// isSelectQuery reports whether query_database may run sql (see
// queryDatabaseGuardError), which is also when it can, except for SHOW
// and EXPLAIN (isPagedInGo), receive LIMIT/OFFSET injection. A
// statement that calls a side-effecting function gets no injected
// LIMIT, which would silently cap how many rows the function acts on.
func isSelectQuery(sql string) bool {
	return queryDatabaseGuardError(sql) == ""
}

// explainOnlyPlans reports whether EXPLAIN in front of stmt only plans
// stmt rather than running it. That holds when stmt starts, after any
// leading comments, with a keyword that begins a statement EXPLAIN can
// plan. Anything else, such as ANALYZE, VERBOSE or an option list in
// parentheses, could turn a bare "EXPLAIN " into an EXPLAIN ANALYZE that
// runs the statement, so it is reported as running. Callers also use
// sqllex.PlainExplainPrefix, which makes those a syntax error, so this
// check is a second guard rather than the only one.
func explainOnlyPlans(stmt string) bool {
	switch sqllex.FirstKeyword(stmt) {
	case "SELECT", "WITH", "INSERT", "UPDATE", "DELETE", "MERGE", "VALUES", "TABLE":
		return true
	default:
		return false
	}
}
