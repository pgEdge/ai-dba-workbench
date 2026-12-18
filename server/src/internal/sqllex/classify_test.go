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

import "testing"

func TestClassifyReadStatement(t *testing.T) {
	explain := []string{"SELECT", "WITH", "VALUES", "TABLE"}
	query := []string{"SELECT", "SHOW", "VALUES", "TABLE", "EXPLAIN", "WITH"}

	tests := []struct {
		name    string
		sql     string
		allowed []string
		want    Classification
	}{
		// Accepted
		{"plain select", "SELECT 1", explain, Classification{}},
		{"mixed case and whitespace", " \n\tsElEcT  1 ", explain, Classification{}},
		{"block comment first", "/* c */ SELECT 1", explain, Classification{}},
		{"line comment first", "-- x\nSELECT 1", explain, Classification{}},
		{"values", "VALUES (1)", explain, Classification{}},
		{"table", "TABLE t", explain, Classification{}},
		{"cte select", "WITH x AS (SELECT 1) SELECT * FROM x", explain, Classification{}},
		{"keyword inside a string", "WITH x AS (SELECT 'delete me' AS v) SELECT * FROM x",
			explain, Classification{}},
		{"keyword inside an escape string", `WITH x AS (SELECT E'\'update' AS v) SELECT * FROM x`,
			explain, Classification{}},
		{"keyword inside a dollar quote", "WITH x AS (SELECT $$insert$$ AS v) SELECT * FROM x",
			explain, Classification{}},
		{"keyword inside a quoted identifier", `WITH x AS (SELECT 1 AS "delete") SELECT * FROM x`,
			explain, Classification{}},
		{"keyword inside a comment", "WITH x AS (SELECT 1 /* merge */) SELECT * FROM x -- drop",
			explain, Classification{}},
		{"keyword as part of a name", "WITH x AS (SELECT 1 AS updated_at) SELECT * FROM x",
			explain, Classification{}},
		{"keyword after a dollar in a name", "WITH x AS (SELECT 1 AS foo$delete) SELECT * FROM x",
			explain, Classification{}},
		{"keyword before a dollar in a name", "WITH x AS (SELECT 1 AS delete$foo) SELECT * FROM x",
			explain, Classification{}},
		{"trailing semicolon", "SELECT 1;", explain, Classification{}},
		{"trailing semicolon and comment", "SELECT 1; -- done\n/* end */", explain, Classification{}},
		{"repeated semicolons", "SELECT 1;;", explain, Classification{}},
		{"semicolon in a string", "SELECT ';DELETE FROM t'", explain, Classification{}},
		{"show for query_database", "SHOW work_mem", query, Classification{}},
		{"explain for query_database", "EXPLAIN SELECT 1", query, Classification{}},

		// Several statements
		{"select then delete", "SELECT 1; DELETE FROM t", explain,
			Classification{Refusal: RefusedMultipleStatements}},
		{"two selects", "SELECT 1; SELECT 2", query,
			Classification{Refusal: RefusedMultipleStatements}},
		{"split under one reading only", `SELECT 'a\'; DELETE FROM t; --'`, query,
			Classification{Refusal: RefusedMultipleStatements}},
		{"split after a comment", "SELECT 1 /* ; */; DELETE FROM t", explain,
			Classification{Refusal: RefusedMultipleStatements}},

		// Leading keyword
		{"delete", "DELETE FROM t", explain,
			Classification{Refusal: RefusedLeadingKeyword, Keyword: "DELETE"}},
		{"show for execute_explain", "SHOW work_mem", explain,
			Classification{Refusal: RefusedLeadingKeyword, Keyword: "SHOW"}},
		{"empty", "", explain, Classification{Refusal: RefusedLeadingKeyword}},
		{"only comments", "-- x\n/* y */", explain, Classification{Refusal: RefusedLeadingKeyword}},
		{"parenthesis first", "(SELECT 1)", explain, Classification{Refusal: RefusedLeadingKeyword}},
		{"comment then insert", "/* c */ INSERT INTO t VALUES (1)", query,
			Classification{Refusal: RefusedLeadingKeyword, Keyword: "INSERT"}},

		// Data-modifying WITH
		{"delete cte", "WITH d AS (DELETE FROM t RETURNING *) SELECT * FROM d", query,
			Classification{Refusal: RefusedModifyingWith, Keyword: "DELETE"}},
		{"delete main statement", "WITH x AS (SELECT 1) DELETE FROM t", query,
			Classification{Refusal: RefusedModifyingWith, Keyword: "DELETE"}},
		{"insert cte", "with i as (insert into t values (1) returning *) select * from i", explain,
			Classification{Refusal: RefusedModifyingWith, Keyword: "INSERT"}},
		{"update cte", "WITH u AS (UPDATE t SET a = 1 RETURNING *) SELECT * FROM u", explain,
			Classification{Refusal: RefusedModifyingWith, Keyword: "UPDATE"}},
		{"merge main statement", "WITH s AS (SELECT 1 AS id) MERGE INTO t USING s ON t.id = s.id " +
			"WHEN MATCHED THEN DELETE", query,
			Classification{Refusal: RefusedModifyingWith, Keyword: "DELETE"}},
		{"merge alone", "WITH s AS (SELECT 1 AS id) MERGE INTO t USING s ON true " +
			"WHEN NOT MATCHED THEN DO NOTHING", explain,
			Classification{Refusal: RefusedModifyingWith, Keyword: "MERGE"}},
		{"cte with a trailing semicolon", "WITH x AS (SELECT 1) SELECT * FROM x; ", explain, Classification{}},
		{"truncate word", "WITH x AS (SELECT 1) TRUNCATE t", explain,
			Classification{Refusal: RefusedModifyingWith, Keyword: "TRUNCATE"}},
		{"keyword after a comment ends", "WITH x AS (SELECT 1 /* c */DELETE FROM t) SELECT 1", explain,
			Classification{Refusal: RefusedModifyingWith, Keyword: "DELETE"}},
		{"keyword code under one reading only", `WITH x AS (SELECT 'a\' AS v, ' DELETE FROM t --' AS w) SELECT 1`,
			explain, Classification{Refusal: RefusedModifyingWith, Keyword: "DELETE"}},
		{"keyword code under standard strings only", `WITH x AS (SELECT 'a\' AS v) DELETE FROM t --' AS v) SELECT 1`,
			query, Classification{Refusal: RefusedModifyingWith, Keyword: "DELETE"}},

		// Lexer edge cases, each expected result following scan.l
		{"dollar quote holding another tag", "WITH x AS (SELECT $a$ $b$ DELETE $a$) SELECT 1",
			query, Classification{}},
		{"dollar quote holding another tag and a semicolon", "SELECT $a$ $b$; DELETE FROM t; $a$",
			query, Classification{}},
		{"keyword inside a nested comment", "WITH x AS (SELECT 1 /* /* */ DELETE */) SELECT 1",
			query, Classification{}},
		{"semicolon inside a nested comment", "SELECT 1 /* /* */ ; DELETE FROM t; */",
			query, Classification{}},
		{"keyword after a nested comment", "/* /* */ */ DELETE FROM t", query,
			Classification{Refusal: RefusedLeadingKeyword, Keyword: "DELETE"}},
		{"statement after a nested comment", "SELECT 1 /* /* */ */; DELETE FROM t", query,
			Classification{Refusal: RefusedMultipleStatements}},
		{"backslash does not escape in a U& string", `WITH x AS (SELECT U&'a\' AS v) DELETE FROM t`,
			query, Classification{Refusal: RefusedModifyingWith, Keyword: "DELETE"}},
		{"backslash does not escape in a U& string before a semicolon", `SELECT U&'a\'; DELETE FROM t; --'`,
			query, Classification{Refusal: RefusedMultipleStatements}},
		{"keyword inside a continued escape string", "WITH x AS (SELECT E'a'\n'\\' DELETE FROM t --' AS v) SELECT 1",
			query, Classification{}},
		{"continuation across a line comment", "WITH x AS (SELECT E'a' -- c\n'\\' DELETE FROM t --' AS v) SELECT 1",
			query, Classification{}},
		{"semicolon inside a continued escape string", "SELECT E'a'\n'\\'; DELETE FROM t; --'",
			query, Classification{}},
		{"block comment ends a continuation", "WITH x AS (SELECT E'a' /* c */\n'\\' DELETE FROM t --' AS v) SELECT 1",
			query, Classification{Refusal: RefusedModifyingWith, Keyword: "DELETE"}},
		{"no continuation without a newline", `WITH x AS (SELECT E'a' '\' DELETE FROM t --' AS v) SELECT 1`,
			query, Classification{Refusal: RefusedModifyingWith, Keyword: "DELETE"}},
		{"keyword inside a national string", "WITH x AS (SELECT N' DELETE ' AS v) SELECT 1",
			query, Classification{}},
		{"keyword inside a bit string", "WITH x AS (SELECT B'1 DELETE' AS v) SELECT 1",
			query, Classification{}},
		{"keyword inside a hex string", "WITH x AS (SELECT X'DELETE' AS v) SELECT 1",
			query, Classification{}},
		{"backslash does not escape in a bit string", `WITH x AS (SELECT B'1\' AS v) DELETE FROM t --'`,
			query, Classification{Refusal: RefusedModifyingWith, Keyword: "DELETE"}},
		{"split under escape strings only", `SELECT 'a\''; DELETE FROM t; --'`,
			query, Classification{Refusal: RefusedMultipleStatements}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ClassifyReadStatement(tt.sql, tt.allowed...); got != tt.want {
				t.Errorf("ClassifyReadStatement(%q) = %+v, want %+v", tt.sql, got, tt.want)
			}
		})
	}
}

func TestContainsWord(t *testing.T) {
	tests := []struct {
		s    string
		want bool
	}{
		{"DELETE", true},
		{"X DELETE Y", true},
		{"(DELETE)", true},
		{"DELETED", false},
		{"UNDELETE", false},
		{"UNDELETE DELETE", true},
		{"_DELETE", false},
		{"FOO$DELETE", false},
		{"DELETE$FOO", false},
		{"$DELETE", false},
		{"FOO$DELETE DELETE", true},
		{"", false},
	}
	for _, tt := range tests {
		if got := containsWord(tt.s, "DELETE"); got != tt.want {
			t.Errorf("containsWord(%q) = %v, want %v", tt.s, got, tt.want)
		}
	}
}
