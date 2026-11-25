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

// rejectedFunctionFamilies holds the exact names, lower case, of the
// functions a predicate may not call, grouped by family, each with the
// reason an error gives. Most read data beyond the table the predicate
// filters: they run a query given as text or read the contents of a
// relation, large object, file or replication stream. The rest delay or
// disrupt the server, disclose its configuration, or build text that
// validation cannot see. Every family marked core lists functions
// shipped with current PostgreSQL, which a database test checks against
// pg_proc.
//
// The core lists were built from the PostgreSQL 18 documentation (the
// XML, text search, large object, logical decoding, sequence,
// statistics and system administration function tables) and checked
// against a survey of pg_proc on PostgreSQL 18: every pg_catalog
// function with an argument named like a query, command or cursor, or
// of type regclass or refcursor, or returning xml. The pageinspect list
// is that extension's functions on PostgreSQL 18.
//
// Matching is by token, never by substring, so a name is caught however
// it is written (see CheckPredicate) and a column such as
// generate_series_id is not.
var rejectedFunctionFamilies = []struct {
	family string
	core   bool
	reason string
	names  []string
}{
	{"functions that run a query given as text", true, readsBeyondTable, []string{
		"query_to_xml", "query_to_xmlschema", "query_to_xml_and_xmlschema",
		"ts_stat", "ts_rewrite",
	}},
	{"functions that read an open cursor", true, readsBeyondTable, []string{
		"cursor_to_xml", "cursor_to_xmlschema",
	}},
	{"functions that dump a table, schema or database", true, readsBeyondTable, []string{
		"table_to_xml", "table_to_xmlschema", "table_to_xml_and_xmlschema",
		"schema_to_xml", "schema_to_xmlschema", "schema_to_xml_and_xmlschema",
		"database_to_xml", "database_to_xmlschema",
		"database_to_xml_and_xmlschema",
	}},
	{"large object readers", true, readsBeyondTable, []string{
		"lo_get", "loread", "lo_open",
	}},
	{"large object file transfer", true, "reads or writes the server's file system", []string{
		"lo_import", "lo_export",
	}},
	{"logical decoding readers", true, readsBeyondTable, []string{
		"pg_logical_slot_peek_changes", "pg_logical_slot_peek_binary_changes",
		"pg_logical_slot_get_changes", "pg_logical_slot_get_binary_changes",
	}},
	{"sequence readers", true, readsBeyondTable, []string{
		"pg_sequence_last_value", "pg_get_sequence_data",
	}},
	{"other sessions' query text", true, readsBeyondTable, []string{
		"pg_stat_get_backend_activity",
	}},
	{"file readers", true, "reads the server's file system", []string{
		"pg_read_file", "pg_read_binary_file", "pg_stat_file",
		"pg_current_logfile",
	}},
	{"raw page readers in pageinspect", false, "reads raw relation pages", []string{
		"get_raw_page", "page_header", "page_checksum", "fsm_page_contents",
		"heap_page_items", "heap_page_item_attrs", "tuple_data_split",
		"heap_tuple_infomask_flags",
		"bt_metap", "bt_page_stats", "bt_multi_page_stats", "bt_page_items",
		"brin_page_type", "brin_metapage_info", "brin_revmap_data",
		"brin_page_items",
		"gin_metapage_info", "gin_page_opaque_info", "gin_leafpage_items",
		"gist_page_opaque_info", "gist_page_items", "gist_page_items_bytea",
		"hash_page_type", "hash_page_stats", "hash_page_items",
		"hash_bitmap_info", "hash_metapage_info",
	}},
	{"configuration disclosure", true, "discloses server configuration", []string{
		"current_setting",
	}},
	{"backend control", true, "can cancel or terminate other sessions", []string{
		"pg_cancel_backend", "pg_terminate_backend",
	}},
	{"large result sets", true, "can exhaust resources with a large result set", []string{
		"generate_series",
	}},
	{"character obfuscation", true, "builds text that validation cannot see", []string{
		"chr", "convert_from",
	}},
}

// readsBeyondTable is the reason given for a function that reads data
// beyond the named table.
const readsBeyondTable = "reads data beyond the named table"

// rejectedFunctionPrefixes are the name prefixes of whole families of
// such functions, so that a member added in a later release is caught
// too. pg_ls_ leaves out the pg_lsn type and its functions.
var rejectedFunctionPrefixes = []struct {
	prefix string
	reason string
}{
	{"dblink", "runs SQL on another server"},
	{"pg_logical_slot_", readsBeyondTable},
	{"pg_ls_", "lists the server's file system"},
	{"pg_sleep", "can delay the query"},
	{"pg_advisory_", "takes advisory locks"},
	{"pg_try_advisory_", "takes advisory locks"},
}

// rejectedFunctions maps each listed name to its reason, built once.
var rejectedFunctions = func() map[string]string {
	names := make(map[string]string)
	for _, family := range rejectedFunctionFamilies {
		for _, name := range family.names {
			names[name] = family.reason
		}
	}
	return names
}()

// rejectedFunctionName returns the listed name or prefix that name,
// already folded to lower case, matches, and the reason it is rejected,
// so that an error names the list entry rather than echoing the
// caller's text.
func rejectedFunctionName(name string) (entry, reason string, ok bool) {
	if reason, ok := rejectedFunctions[name]; ok {
		return name, reason, true
	}
	for _, p := range rejectedFunctionPrefixes {
		if strings.HasPrefix(name, p.prefix) {
			return p.prefix + "*", p.reason, true
		}
	}
	return "", "", false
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
// from rejectedFunctionFamilies or rejectedFunctionPrefixes.
//
// Text inside string literals, quoted identifiers, dollar quotes and
// comments is never read as a keyword or a name, so name = 'select' and
// "select" = 1 are predicates. A keyword written after a dot that
// follows a name is a column label (t.order), as PostgreSQL's grammar
// reads it, and is allowed.
//
// Numbers are lexed as PostgreSQL's scanner does (see numberEnd), so
// that a word glued to one is read as the separate word PostgreSQL
// before 15 makes of it: 1union, 1.e0union and .5union are each a
// number followed by UNION there. Such a word is checked for a keyword
// or function name at every suffix, because a later release may lex
// more of it as the number (0x1F, 1_000), and the dot inside a number
// never makes the word after it a column label.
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
		if name, reason, ok := rejectedFunctionName(word); ok {
			return fmt.Errorf("calls %s, which %s", name, reason)
		}
	}
	return nil
}

// isColumnLabel reports whether the name at tokens[k] follows a dot
// that itself follows a name, which makes it a column label even when
// it is spelled like a keyword. A dot after a number is part of the
// number (1.union is 1. followed by UNION), and a dot after a number
// and the word glued to it does not count either (1abc.union), so that
// neither can hide a keyword.
func isColumnLabel(tokens []callToken, k int) bool {
	return k >= 2 && tokens[k-1].kind == dotToken &&
		tokens[k-2].kind == nameToken && !tokens[k-2].numeric
}
