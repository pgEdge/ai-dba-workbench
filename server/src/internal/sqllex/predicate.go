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
	"errors"
	"fmt"
	"strings"
)

// This file checks that a caller-supplied WHERE condition is a simple
// predicate over the one table a query names, so that a tool which
// interpolates it (count_rows in package tools) cannot be made to read
// another table. A condition that holds a subquery, a set operation or a
// clause that changes the shape of the query can return or test rows
// from any table the connection's role can read, and so can a call to a
// function that runs a query given as text or dumps a relation's
// contents. The query_database tool, a separate privilege, is the place
// for those.
//
// What this cannot see: a user-defined function, view, operator or cast
// that reads another table internally. Those are reached through a name
// that is not on any list, and only the database knows what they do.

// ErrPredicateUnreadable is returned when a condition cannot be read
// reliably enough to check it: a U&"..." identifier that cannot be
// decoded, a UESCAPE clause, or unbalanced parentheses.
var ErrPredicateUnreadable = errors.New("could not be read as a simple predicate")

// predicateRejectedKeywords maps each unquoted keyword that a simple
// predicate never holds to the construct it starts, as the error names
// it. SELECT and TABLE start a subquery, including the (TABLE t) form;
// the others start a set operation or a clause that follows WHERE and
// changes what the query returns. All are reserved words in PostgreSQL
// except FETCH, which a column could be named; such a column has to be
// written quoted, as "fetch".
var predicateRejectedKeywords = map[string]string{
	"select":    "a subquery (SELECT)",
	"table":     "a subquery (TABLE)",
	"union":     "a set operation (UNION)",
	"intersect": "a set operation (INTERSECT)",
	"except":    "a set operation (EXCEPT)",
	"group":     "a GROUP BY clause",
	"having":    "a HAVING clause",
	"order":     "an ORDER BY clause",
	"limit":     "a LIMIT clause",
	"offset":    "an OFFSET clause",
	"fetch":     "a FETCH clause",
	"window":    "a WINDOW clause",
	"into":      "an INTO clause",
}

// predicateTopLevelKeywords are rejected only outside parentheses, where
// they start a clause of the query itself: FOR starts a locking clause
// there, whilst inside parentheses it is part of SUBSTRING(x FOR n) or
// OVERLAY(... FOR n). Every subquery is already rejected, so a locking
// clause can only ever appear at the top level.
var predicateTopLevelKeywords = map[string]string{
	"for": "a locking clause (FOR)",
}

// tableReadingFunctionFamilies holds the exact names, lower case, of
// functions that run a query given as text or read the contents of a
// relation, large object or replication stream other than the table the
// predicate filters. Every family named "core" lists functions shipped
// with current PostgreSQL, which a database test checks against pg_proc.
//
// The core lists were built from the PostgreSQL 18 documentation (the
// XML, text search, large object, logical decoding, sequence and
// statistics function tables) and checked against a survey of pg_proc
// on PostgreSQL 18: every pg_catalog function with an argument named
// like a query, command or cursor, or of type regclass or refcursor, or
// returning xml.
var tableReadingFunctionFamilies = []struct {
	family string
	core   bool
	names  []string
}{
	{"functions that run a query given as text", true, []string{
		"query_to_xml", "query_to_xmlschema", "query_to_xml_and_xmlschema",
		"ts_stat", "ts_rewrite",
	}},
	{"functions that read an open cursor", true, []string{
		"cursor_to_xml", "cursor_to_xmlschema",
	}},
	{"functions that dump a table, schema or database", true, []string{
		"table_to_xml", "table_to_xmlschema", "table_to_xml_and_xmlschema",
		"schema_to_xml", "schema_to_xmlschema", "schema_to_xml_and_xmlschema",
		"database_to_xml", "database_to_xmlschema",
		"database_to_xml_and_xmlschema",
	}},
	{"large object readers", true, []string{"lo_get", "loread", "lo_open"}},
	{"logical decoding readers", true, []string{
		"pg_logical_slot_peek_changes", "pg_logical_slot_peek_binary_changes",
		"pg_logical_slot_get_changes", "pg_logical_slot_get_binary_changes",
	}},
	{"sequence readers", true, []string{
		"pg_sequence_last_value", "pg_get_sequence_data",
	}},
	{"other sessions' query text", true, []string{
		"pg_stat_get_backend_activity",
	}},
}

// tableReadingFunctionPrefixes are the name prefixes of whole families
// of such functions, so that a member added in a later release is caught
// too: dblink, which runs SQL on any server, and logical decoding.
var tableReadingFunctionPrefixes = []string{"dblink", "pg_logical_slot_"}

// tableReadingFunctions is the union of the family lists, built once.
var tableReadingFunctions = func() map[string]bool {
	names := make(map[string]bool)
	for _, family := range tableReadingFunctionFamilies {
		for _, name := range family.names {
			names[name] = true
		}
	}
	return names
}()

// tableReadingFunctionName returns the listed name or prefix that name,
// already folded to lower case, matches, so that an error names the
// list entry rather than echoing the caller's text.
func tableReadingFunctionName(name string) (string, bool) {
	if tableReadingFunctions[name] {
		return name, true
	}
	for _, prefix := range tableReadingFunctionPrefixes {
		if strings.HasPrefix(name, prefix) {
			return prefix + "*", true
		}
	}
	return "", false
}

// CheckPredicateUnderAnyReading checks sql with CheckPredicate under
// both readings of a plain '...' literal (see StringReadings), for a
// caller that does not know the server's standard_conforming_strings
// setting, because a keyword that one reading hides inside a literal is
// code under the other.
func CheckPredicateUnderAnyReading(sql string) error {
	for _, reading := range StringReadings {
		if err := CheckPredicate(sql, reading); err != nil {
			return err
		}
	}
	return nil
}

// CheckPredicate reports whether sql, read under the given reading of a
// plain '...' literal, is a simple predicate over the table the query
// names, returning an error that names the first construct that is not:
// an unquoted keyword from predicateRejectedKeywords anywhere, one from
// predicateTopLevelKeywords outside parentheses, or a call to a function
// from tableReadingFunctionFamilies or tableReadingFunctionPrefixes.
//
// Text inside string literals, quoted identifiers, dollar quotes and
// comments is never read as a keyword or a name, so name = 'select' and
// "select" = 1 are predicates. A keyword written after a dot that
// follows a name is a column label (t.order), as PostgreSQL's grammar
// reads it, and is allowed. A word that starts with a digit is checked
// for a keyword or function name at every suffix, because PostgreSQL
// before 15 lexes 1union as a number followed by UNION.
//
// A function is matched as a call, a name followed by an opening
// parenthesis, however it is written: in any case, with or without a
// schema, and quoted. A listed name written after a dot with no
// parenthesis is a call too, since PostgreSQL reads arg.func as
// func(arg) (field-selection notation).
//
// It fails closed, returning ErrPredicateUnreadable, when it cannot
// tokenise sql (see tokenizeForCalls) or the parentheses do not balance.
func CheckPredicate(sql string, reading StringReading) error {
	tokens, ok := tokenizeForCalls(sql, reading)
	if !ok {
		return ErrPredicateUnreadable
	}
	depth := 0
	for k, tok := range tokens {
		switch tok.kind {
		case openParenToken:
			depth++
			continue
		case closeParenToken:
			depth--
			if depth < 0 {
				return ErrPredicateUnreadable
			}
			continue
		case nameToken:
		default:
			continue
		}
		if err := checkPredicateName(tokens, k, depth); err != nil {
			return err
		}
	}
	if depth != 0 {
		return ErrPredicateUnreadable
	}
	return nil
}

// checkPredicateName checks the name token at tokens[k], at the given
// parenthesis depth, for a rejected keyword or a table-reading call.
func checkPredicateName(tokens []callToken, k, depth int) error {
	tok := tokens[k]
	candidates := []string{tok.text}
	if tok.numeric {
		for i := 1; i < len(tok.text); i++ {
			candidates = append(candidates, tok.text[i:])
		}
	}

	if !tok.quoted && !isColumnLabel(tokens, k) {
		for _, word := range candidates {
			if what, ok := predicateRejectedKeywords[word]; ok {
				return fmt.Errorf("contains %s, which is not allowed", what)
			}
			if what, ok := predicateTopLevelKeywords[word]; ok && depth == 0 {
				return fmt.Errorf("contains %s, which is not allowed", what)
			}
		}
	}

	called := k+1 < len(tokens) && tokens[k+1].kind == openParenToken
	fieldSelected := k >= 1 && tokens[k-1].kind == dotToken
	if !called && !fieldSelected {
		return nil
	}
	for _, word := range candidates {
		if name, ok := tableReadingFunctionName(word); ok {
			return fmt.Errorf("calls %s, which reads data beyond the named table", name)
		}
	}
	return nil
}

// isColumnLabel reports whether the name at tokens[k] follows a dot
// that itself follows a name, which makes it a column label even when
// it is spelled like a keyword. A dot after a word that starts with a
// digit does not count, because 1.union is the number 1. followed by
// UNION to PostgreSQL before 15.
func isColumnLabel(tokens []callToken, k int) bool {
	return k >= 2 && tokens[k-1].kind == dotToken &&
		tokens[k-2].kind == nameToken && !tokens[k-2].numeric
}
