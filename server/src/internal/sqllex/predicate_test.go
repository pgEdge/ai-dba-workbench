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
	"context"
	"errors"
	"strings"
	"testing"
)

func TestCheckPredicate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		sql  string
		// want is a substring of the error, or "" for a predicate that
		// must be accepted.
		want string
	}{
		// Simple predicates.
		{"equality", "status = 'active'", ""},
		{"keyword in a literal", "status = 'select'", ""},
		{"keyword in an ILIKE pattern", "name ILIKE '%union%'", ""},
		{"date comparison", "created_at > '2024-01-01'", ""},
		{"IN list", "id IN (1,2,3)", ""},
		{"IS NOT NULL and BETWEEN", "col IS NOT NULL AND x BETWEEN 1 AND 5", ""},
		{"keyword as a column prefix", "selected_at = true", ""},
		{"keyword as a column suffix", "pre_select = 1 AND tablespace_ok", ""},
		{"quoted keyword column", `"select" = 1 AND "order" > 2`, ""},
		{"Unicode quoted keyword column", `U&"t\0061ble" = 1`, ""},
		{"keyword as a qualified column", "t.order = 1 AND t.select IS NULL", ""},
		{"keyword in a dollar quote", "note = $$union select$$", ""},
		{"keyword in an escape string", `note = E'it\'s a table'`, ""},
		{"FOR inside SUBSTRING", "substring(name FROM 1 FOR 3) = 'abc'", ""},
		{"nested parentheses", "((a = 1) OR (b = 2)) AND c", ""},
		{"listed name as a column", "lo_get_count > 0", ""},

		// Subqueries.
		{"subquery", "id = (SELECT max(id) FROM other)", "subquery (SELECT)"},
		{"EXISTS subquery", "EXISTS (SELECT 1 FROM pg_authid)", "subquery (SELECT)"},
		{"IN TABLE", "id IN (TABLE t)", "subquery (TABLE)"},
		{"mixed case", "id = (sElEcT 1)", "subquery (SELECT)"},
		{"newline and tab", "id = 1\nAND\tx IN (\nselect\n1)", "subquery (SELECT)"},
		{"after a number before 15", "id = 1select", "subquery (SELECT)"},
		{"after a decimal point", "id = 1.union", "set operation (UNION)"},
		{"after a parenthesised field", "(t).select = 1", "subquery (SELECT)"},

		// Set operations and trailing clauses.
		{
			"UNION read",
			"false UNION ALL SELECT length(rolname)::bigint FROM pg_authid ORDER BY 1 DESC LIMIT 1",
			"set operation (UNION)",
		},
		{"INTERSECT", "true INTERSECT VALUES (1)", "set operation (INTERSECT)"},
		{"EXCEPT", "true EXCEPT VALUES (1)", "set operation (EXCEPT)"},
		{"GROUP BY", "true GROUP BY 1", "GROUP BY"},
		{"HAVING", "true HAVING count(*) > 1", "HAVING"},
		{"ORDER BY", "true ORDER BY 1", "ORDER BY"},
		{"LIMIT", "true LIMIT 1", "LIMIT"},
		{"OFFSET", "true OFFSET 1", "OFFSET"},
		{"FETCH", "true FETCH FIRST 1 ROW ONLY", "FETCH"},
		{"FOR UPDATE", "true FOR UPDATE", "locking clause (FOR)"},
		{"WINDOW", "true WINDOW w AS ()", "WINDOW"},
		{"INTO", "true INTO t", "INTO"},

		// Functions that read other tables or run a query.
		{
			"query_to_xml oracle",
			"query_to_xml('select rolpassword from pg_authid',true,false,'')::text like '%SCRAM%'",
			"calls query_to_xml",
		},
		{"qualified", "pg_catalog.query_to_xml('x', true, false, '') IS NULL", "calls query_to_xml"},
		{"quoted", `"query_to_xml"('x', true, false, '') IS NULL`, "calls query_to_xml"},
		{"quoted and qualified", `"pg_catalog"."TABLE_TO_XML"('t', true, false, '') IS NULL`, "calls table_to_xml"},
		{"upper case", "TABLE_TO_XML('pg_authid', true, false, '') IS NULL", "calls table_to_xml"},
		{"space before parenthesis", "schema_to_xml ('public', true, false, '') IS NULL", "calls schema_to_xml"},
		{"database dump", "database_to_xml(true, false, '') IS NULL", "calls database_to_xml"},
		{"text search", "ts_rewrite('a'::tsquery, 'x') IS NULL", "calls ts_rewrite"},
		{"large object", "lo_get(16385) IS NULL", "calls lo_get"},
		{"field-selected large object", "(16385::oid).lo_get IS NULL", "calls lo_get"},
		{"logical decoding", "pg_logical_slot_peek_changes('s', NULL, NULL) IS NULL", "calls pg_logical_slot_peek_changes"},
		{"logical decoding prefix", "pg_logical_slot_peek_future('s') IS NULL", "calls pg_logical_slot_*"},
		{"dblink prefix", "dblink_exec('x') IS NULL", "calls dblink*"},
		{"after a number before 15", "1table_to_xml('t', true, false, '') IS NULL", "calls table_to_xml"},

		// Functions that read files, pages or configuration, or that
		// delay, disrupt or obfuscate, matched by token however written.
		{"file reader", "pg_read_file('PG_VERSION') IS NOT NULL", "calls pg_read_file"},
		{"Unicode escaped file reader", `U&"pg_r\0065ad_file"('PG_VERSION') IS NOT NULL`, "calls pg_read_file"},
		{"Unicode binary file reader", `U&"pg_read_binary_file"('PG_VERSION') IS NOT NULL`, "calls pg_read_binary_file"},
		{"Unicode file stat", `U&"pg_stat_fil\0065"('PG_VERSION') IS NOT NULL`, "calls pg_stat_file"},
		{"Unicode sleep", `U&"pg_sl\0065ep"(1) IS NOT NULL`, "calls pg_sleep*"},
		{"Unicode setting", `U&"current_s\0065tting"('data_directory') IS NOT NULL`, "calls current_setting"},
		{"qualified sleep_for", "pg_catalog.pg_sleep_for('1s') IS NOT NULL", "calls pg_sleep*"},
		{"log file", "pg_current_logfile() IS NOT NULL", "calls pg_current_logfile"},
		{"directory listing", `"pg_ls_waldir"() IS NOT NULL`, "calls pg_ls_*"},
		{"advisory lock", "pg_try_advisory_lock(1)", "calls pg_try_advisory_*"},
		{"large object import", "lo_import('/etc/hostname') > 0", "calls lo_import"},
		{"terminate", "pg_terminate_backend(1)", "calls pg_terminate_backend"},
		{"series", "id = ANY(array(generate_series(1, 3)))", "calls generate_series"},
		{"chr", "name = chr(65)", "calls chr"},
		{"convert_from", "name = convert_from('\\x41', 'UTF8')", "calls convert_from"},
		{"raw page", "get_raw_page('pg_authid', 0) IS NOT NULL", "calls get_raw_page"},
		{"heap page items", "heap_page_items('\\x00') IS NOT NULL", "calls heap_page_items"},
		{"field-selected setting", "('data_directory'::text).current_setting IS NOT NULL", "calls current_setting"},
		{"LSN function is not a listing", "pg_lsn_cmp('0/0', '0/0') = 0", ""},

		// Filters that a substring match would have refused.
		{"semicolon in a literal", "note LIKE '%;%'", ""},
		{"dashes in a literal", "url LIKE '%--%'", ""},
		{"comment opener in a literal", "path LIKE '/*%'", ""},
		{"copy in a literal", "body ILIKE '%copy %'", ""},
		{"listed name as a column prefix", "generate_series_id = 1 AND chr_count > 0", ""},

		// Numbers glued to a keyword, as PostgreSQL before 15 lexes them.
		{"after an exponent", "x = 1.e0union all values (1)", "set operation (UNION)"},
		{"after a leading-dot decimal", "x BETWEEN 0 AND.5union all values (1)", "set operation (UNION)"},
		{"after a leading-dot decimal and FROM", "x IS DISTINCT FROM.5union all values (1)", "set operation (UNION)"},
		{"ORDER BY after an exponent", "x = 1.e0order by 1", "ORDER BY"},
		{"GROUP BY after an exponent", "x = 1.e0group by 1.e0having true", "GROUP BY"},
		{"after a signed exponent", "x = 1e+5union all values (1)", "set operation (UNION)"},
		{"after a negative exponent", "x = 2.5E-3union all values (1)", "set operation (UNION)"},
		{"after an exponent with no digits", "x = 1eunion", "set operation (UNION)"},
		{"after a dot after a number", "x = 1 .union", "set operation (UNION)"},
		{"after a dot after a glued word", "x = 1abc.union", "set operation (UNION)"},
		{"call after an exponent", "x = 1.e0table_to_xml('t', true, false, '') IS NULL", "calls table_to_xml"},
		{"decimal comparisons", "x > 1.5e3 AND y < .25 AND z BETWEEN 1. AND 2", ""},
		{"range of numbers", "x::text = '1..2'", ""},

		// Unreadable input fails closed.
		{"UESCAPE", `U&"d!0061ta" UESCAPE '!' = 1`, ErrPredicateUnreadable.Error()},
		{"undecodable Unicode identifier", `U&"\zzzz" = 1`, ErrPredicateUnreadable.Error()},
		{"extra closing parenthesis", "a = 1) OR (b = 2", ErrPredicateUnreadable.Error()},
		{"unclosed parenthesis", "(a = 1", ErrPredicateUnreadable.Error()},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := CheckPredicateUnderAnyReading(tt.sql)
			switch {
			case tt.want == "" && err != nil:
				t.Errorf("CheckPredicateUnderAnyReading(%q) = %v, want nil", tt.sql, err)
			case tt.want != "" && err == nil:
				t.Errorf("CheckPredicateUnderAnyReading(%q) = nil, want an error containing %q", tt.sql, tt.want)
			case tt.want != "" && !strings.Contains(err.Error(), tt.want):
				t.Errorf("CheckPredicateUnderAnyReading(%q) = %v, want an error containing %q", tt.sql, err, tt.want)
			}
		})
	}
}

// TestCheckPredicate_Readings covers a keyword that one reading of a
// plain literal hides and the other exposes: with
// standard_conforming_strings off, \' escapes the quote, so the literal
// runs on and the UNION is inside it; with it on, the literal ends at
// the backslash and the UNION is code.
func TestCheckPredicate_Readings(t *testing.T) {
	t.Parallel()
	sql := `a = '\' UNION SELECT 1 --'`
	if err := CheckPredicate(sql, StandardStrings); err == nil {
		t.Error("standard strings: want the UNION found")
	}
	if err := CheckPredicate(`a = 'x\' OR b = '`, EscapeStrings); err != nil {
		t.Errorf("escape strings: want a predicate, got %v", err)
	}
	if err := CheckPredicateUnderAnyReading(sql); err == nil {
		t.Error("any reading: want the UNION found")
	}
	// Under escape strings the UNION here is code, whilst under
	// standard strings it is inside the second literal.
	sql = `a = 'x\' UNION SELECT 1 '`
	if err := CheckPredicate(sql, EscapeStrings); err != nil {
		t.Errorf("escape strings: want the text hidden, got %v", err)
	}
	if err := CheckPredicate(sql, StandardStrings); err == nil {
		t.Error("standard strings: want the UNION found")
	}
}

func TestCheckPredicate_ErrorDoesNotEchoInput(t *testing.T) {
	t.Parallel()
	err := CheckPredicateUnderAnyReading("dblink_secret_name('x') IS NULL")
	if err == nil {
		t.Fatal("want an error")
	}
	if strings.Contains(err.Error(), "secret") {
		t.Errorf("error %q echoes the caller's function name", err)
	}
	if !errors.Is(CheckPredicate("(", StandardStrings), ErrPredicateUnreadable) {
		t.Error("want ErrPredicateUnreadable for an unbalanced parenthesis")
	}
}

// rejectedFunctionMinVersion holds the server_version_num of the
// first release to ship each listed core function added after
// PostgreSQL 14, the oldest release CI tests against.
var rejectedFunctionMinVersion = map[string]int{
	"pg_get_sequence_data": 180000,
}

// TestRejectedFunctions_CoreNamesExist checks every name in a core
// family against pg_proc on the test server, so that a misspelled name,
// which would never match a real call, fails here.
func TestRejectedFunctions_CoreNamesExist(t *testing.T) {
	conn := connectSideEffectTestDB(t)
	ctx := context.Background()

	var serverVersion int
	if err := conn.QueryRow(ctx,
		"SELECT current_setting('server_version_num')::int").Scan(&serverVersion); err != nil {
		t.Fatalf("failed to read server_version_num: %v", err)
	}

	for name := range rejectedFunctionMinVersion {
		if _, ok := rejectedFunctions[name]; !ok {
			t.Errorf("rejectedFunctionMinVersion names %q, which no family lists", name)
		}
	}
	for _, family := range rejectedFunctionFamilies {
		if !family.core {
			continue
		}
		for _, name := range family.names {
			if minVersion, ok := rejectedFunctionMinVersion[name]; ok && serverVersion < minVersion {
				t.Logf("skipping %q: needs server_version_num %d, server is %d",
					name, minVersion, serverVersion)
				continue
			}
			var exists bool
			if err := conn.QueryRow(ctx,
				"SELECT EXISTS (SELECT 1 FROM pg_proc WHERE proname = $1)",
				name).Scan(&exists); err != nil {
				t.Fatalf("failed to look up %q: %v", name, err)
			}
			if !exists {
				t.Errorf("%s function %q is not in pg_proc", family.family, name)
			}
		}
	}
}

// TestRejectedFunctions_PageinspectNamesExist checks the pageinspect
// family against that extension's functions, created inside a
// transaction that is rolled back so the test database is left as it
// was. It skips when the server does not ship pageinspect.
func TestRejectedFunctions_PageinspectNamesExist(t *testing.T) {
	conn := connectSideEffectTestDB(t)
	ctx := context.Background()

	var available bool
	if err := conn.QueryRow(ctx,
		"SELECT EXISTS (SELECT 1 FROM pg_available_extensions WHERE name = 'pageinspect')").
		Scan(&available); err != nil {
		t.Fatalf("failed to read pg_available_extensions: %v", err)
	}
	if !available {
		t.Skip("pageinspect is not available on the test server")
	}

	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("failed to begin: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx,
		"CREATE SCHEMA ai_wb_pageinspect_check; "+
			"CREATE EXTENSION pageinspect SCHEMA ai_wb_pageinspect_check"); err != nil {
		t.Skipf("could not create pageinspect (it may already exist): %v", err)
	}

	for _, family := range rejectedFunctionFamilies {
		if family.family != "raw page readers in pageinspect" {
			continue
		}
		for _, name := range family.names {
			var exists bool
			if err := tx.QueryRow(ctx,
				"SELECT EXISTS (SELECT 1 FROM pg_proc WHERE proname = $1)",
				name).Scan(&exists); err != nil {
				t.Fatalf("failed to look up %q: %v", name, err)
			}
			if !exists {
				t.Errorf("pageinspect function %q is not in pg_proc", name)
			}
		}
		return
	}
	t.Fatal("no pageinspect family found")
}
