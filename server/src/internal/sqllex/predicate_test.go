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

// testRelation is the table the predicates in these tests filter.
var testRelation = PredicateRelation{Schema: "public", Table: "t"}

// Fragments of the errors CheckPredicate returns.
const (
	notAllowed     = "count_rows does not allow"
	gluedNumber    = "number with a letter"
	fieldSelection = "field selection"
	otherQualifier = "something other than the named table"
	otherSchema    = "schema other than pg_catalog"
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

		// Filters a caller needs, which the allow-list must accept.
		{"CAST with a type modifier", "CAST(x AS numeric(10,2)) > 1", ""},
		{"cast with a type modifier", "x::varchar(20) = 'a'", ""},
		{"cast to a type of several words", "x::character varying(20) = 'a'", ""},
		{"cast to a national type", "x::national character varying(2) = 'a'", ""},
		{"CAST to a type of several words", "CAST(x AS bit varying(5)) IS NULL", ""},
		{"cast to a qualified type", "x::pg_catalog.numeric(10,2) > 1", ""},
		{"cast to an array type", "x::int[] = '{1}'", ""},
		{"IN with parentheses", "x IN (1,2)", ""},
		{"ANY of an array", "x = ANY (ARRAY[1,2])", ""},
		{"ALL and SOME", "x > ALL ('{1}') AND x < SOME ('{9}')", ""},
		{"NOT of a conjunction", "NOT (a AND b)", ""},
		{"OR of parentheses", "a OR (b)", ""},
		{"lower and LIKE", "lower(name) LIKE 'x%'", ""},
		{"date_trunc", "date_trunc('day', ts) = '2024-01-01'", ""},
		{"coalesce", "coalesce(x,0) > 1", ""},
		{"EXTRACT", "EXTRACT(year FROM ts) = 2024", ""},
		{"JSON operator", "jsonb_col ->> 'k' = 'v'", ""},
		{"interval arithmetic", "ts > now() - interval '1 day'", ""},
		{"interval with a precision", "x > interval(0) '1 day'", ""},
		{"AT TIME ZONE", "ts AT TIME ZONE ('UTC') > '2024-01-01'", ""},
		{"row constructors", "ROW(a, b) = ROW(1, 2)", ""},
		{"BETWEEN parentheses", "x BETWEEN SYMMETRIC (1) AND (2)", ""},
		{"IS DISTINCT FROM", "x IS DISTINCT FROM (1)", ""},
		{"CASE", "CASE WHEN (a) THEN (b) ELSE (c) END", ""},
		{"qualified allowed function", "pg_catalog.lower(name) = 'x'", ""},
		{"quoted allowed function", `"lower"(name) = 'x'`, ""},
		{"Unicode allowed function", `U&"\006Cower"(name) = 'x'`, ""},
		{"digit separators", "x = 1_000 AND y = 1_0.5_0e1_0", ""},
		{"CURRENT_TIMESTAMP with a precision", "x > current_timestamp(3)", ""},
		{"TRIM", "trim(both 'x' from name) = 'y'", ""},
		{"POSITION", "position('a' in name) > 0", ""},
		{"OVERLAPS", "(a, b) OVERLAPS (c, d)", ""},
		{"qualified columns", "t.a = 1 AND public.t.b = 2", ""},
		{"quoted qualified column", `"t"."a" = 1`, ""},
		{"cast to a quoted catalog type", `x::"int4" = 1 AND y::"_int4" = '{1}'`, ""},
		{"cast to an array type by name", "x::_text = '{a}' AND y::pg_catalog._int8 IS NULL", ""},
		{"cast to an array of arrays", "x::int[][] IS NULL AND y::integer ARRAY IS NULL", ""},
		{"cast to a time zone type", "x::time with time zone IS NULL AND y::timestamp without time zone > now()", ""},
		{"CAST to a time zone type", "CAST(x AS timestamp with time zone) > now()", ""},
		{"cast to double precision", "x::double precision > 1", ""},
		{"cast to an interval with fields", "x::interval second(3) > '1 s' AND y::interval day to second IS NULL", ""},
		{"interval literal with fields", "x > interval '1' day AND y < interval '1:00' hour to minute", ""},
		{"interval literal with seconds", "x > interval '1.5' second(3)", ""},
		{"typed literals", "x = date '2024-01-01' AND y > timestamptz '2024-01-01' AND z = int4 '1'", ""},
		{"typed literal of several words", "x = character varying '1' AND y = double precision '1.5'", ""},
		{"qualified typed literal", "x = pg_catalog.date '2024-01-01'", ""},
		{"typed literal with a dollar quote", "x = text $$a$$", ""},
		{"cast to a range and a multirange", "x::int4range @> 1 AND y::datemultirange IS NULL", ""},
		{"cast to network and text search types", "x::inet << '10.0.0.0/8' AND y::tsvector @@ 'a'::tsquery", ""},
		{"text search functions", "to_tsvector('english', x) @@ plainto_tsquery(y) AND " +
			"to_tsvector(x) @@ websearch_to_tsquery('a') OR phraseto_tsquery('a') @@ to_tsquery('a')", ""},
		{"range constructors", "n <@ int4range(1, 5) AND ts <@ tstzrange(now(), null) AND " +
			"d <@ daterange('2024-01-01', null) AND m <@ numrange(1, 2) AND b <@ int8range(1, 2) " +
			"AND l <@ tsrange(null, null)", ""},
		{"date and time zone functions", "date(ts) = '2024-01-01' AND timezone('UTC', ts) IS NOT NULL", ""},
		{"network functions", "host(ip) = '10.0.0.1' AND masklen(ip) = 8 AND family(ip) = 4 AND " +
			"network(ip) IS NOT NULL AND broadcast(ip) IS NOT NULL", ""},
		{"LIKE of a parenthesised pattern", "x LIKE ('a' || '%')", ""},
		{"NOT LIKE of a parenthesised pattern", "x NOT LIKE ('a' || '%') AND y ILIKE (z)", ""},
		{"LIKE after a call", "lower(x) LIKE ('a%') ESCAPE ('!')", ""},
		{"SIMILAR TO a parenthesised pattern", "x SIMILAR TO ('a%')", ""},
		{"LIKE after a literal", "'a' LIKE (x)", ""},
		{"LIKE after a quoted name", `"x" LIKE (y)`, ""},
		{"LIKE after a cast", "x::text LIKE (y)", ""},
		{"COLLATE", `x COLLATE "C" = 'a' AND y COLLATE pg_catalog."default" < 'b'`, ""},
		{"COLLATE unquoted", "x COLLATE ucs_basic = 'a'", ""},
		{"hexadecimal, octal and binary integers", "x = 0x1F AND y = 0X1f AND z = 0o17 AND w = 0b101", ""},
		{"radix integer with an underscore", "x = 0x_1F AND y = 0b_1 AND z = 0o_7 AND w = 0x1_F", ""},
		{"radix integer in parentheses", "x IN (0x1F,0b1)", ""},
		{"growth-bounded string functions", "translate(x, 'a', 'b') = 'c' AND overlay(x placing 'a' from 1) " +
			"= 'b' AND concat_ws(',', x, y) = 'c'", ""},

		// Subqueries.
		{"subquery", "id = (SELECT max(id) FROM other)", "subquery (SELECT)"},
		{"EXISTS subquery", "EXISTS (SELECT 1 FROM pg_authid)", "subquery (EXISTS)"},
		{"IN TABLE", "id IN (TABLE t)", "subquery (TABLE)"},
		{"mixed case", "id = (sElEcT 1)", "subquery (SELECT)"},
		{"newline and tab", "id = 1\nAND\tx IN (\nselect\n1)", "subquery (SELECT)"},
		{"after a parenthesised field", "(t).select = 1", fieldSelection},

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

		// Calls to functions not on the list, however written.
		{
			"query_to_xml oracle",
			"query_to_xml('select rolpassword from pg_authid',true,false,'')::text like '%SCRAM%'",
			notAllowed,
		},
		{"qualified", "pg_catalog.query_to_xml('x', true, false, '') IS NULL", notAllowed},
		{"quoted", `"query_to_xml"('x', true, false, '') IS NULL`, notAllowed},
		{"quoted and qualified", `"pg_catalog"."TABLE_TO_XML"('t', true, false, '') IS NULL`, notAllowed},
		{"upper case", "TABLE_TO_XML('pg_authid', true, false, '') IS NULL", notAllowed},
		{"space before parenthesis", "schema_to_xml ('public', true, false, '') IS NULL", notAllowed},
		{"Unicode escaped file reader", `U&"pg_r\0065ad_file"('PG_VERSION') IS NOT NULL`, notAllowed},
		{"quoted allowed name in another case", `"LOWER"(name) = 'x'`, notAllowed},
		{"quoted grammar function", `"coalesce"(x, 0) > 1`, notAllowed},
		{"qualified grammar function", "pg_catalog.coalesce(x, 0) > 1", notAllowed},
		{"non-ASCII letter that folds to ASCII", "maKe_date(2024, 1, 1) IS NULL", notAllowed},
		{"another schema", "public.lower(name) = 'x'", otherSchema},
		{"catalog and schema", "db.pg_catalog.lower(name) = 'x'", otherSchema},
		{"ZONE without TIME", "zone(x) = 1", notAllowed},
		{"LIKE as a function", "like(a, b)", notAllowed},
		{"OPERATOR syntax", "a OPERATOR(pg_catalog.=) 1", notAllowed},
		{"format", "format('%I', name) = 'x'", notAllowed},
		{"EXISTS with parentheses", "exists(1)", "subquery (EXISTS)"},
		{"pg_get_functiondef", "pg_get_functiondef(1) IS NULL", notAllowed},
		{"pg_get_viewdef", "pg_get_viewdef(1) IS NULL", notAllowed},
		{"pg_get_triggerdef", "pg_get_triggerdef(1) IS NULL", notAllowed},
		{"pg_get_ruledef", "pg_get_ruledef(1) IS NULL", notAllowed},
		{"pg_get_indexdef", "pg_get_indexdef(1) IS NULL", notAllowed},
		{"pg_get_constraintdef", "pg_get_constraintdef(1) IS NULL", notAllowed},
		{"obj_description", "obj_description(1) IS NULL", notAllowed},
		{"col_description", "col_description(1, 1) IS NULL", notAllowed},
		{"shobj_description", "shobj_description(1, 'pg_authid') IS NULL", notAllowed},
		{"pg_identify_object", "pg_identify_object(1, 1, 0) IS NULL", notAllowed},
		{"pg_identify_object_as_address", "pg_identify_object_as_address(1, 1, 0) IS NULL", notAllowed},
		{"pg_describe_object", "pg_describe_object(1, 1, 0) IS NULL", notAllowed},
		{"pg_stat_get_live_tuples", "pg_stat_get_live_tuples(1) > 0", notAllowed},
		{"version", "version() LIKE '%'", notAllowed},
		{"inet_server_addr", "inet_server_addr() IS NULL", notAllowed},
		{"to_regclass", "to_regclass(name) IS NULL", notAllowed},

		// OID alias types, anywhere.
		{"cast to regclass", "name::regclass IS NULL", "regclass type"},
		{"CAST to regclass", "CAST(name AS regclass) IS NULL", "regclass type"},
		{"regclass literal", "regclass 'pg_authid' IS NULL", "regclass type"},
		{"quoted regclass", `name::"regclass" IS NULL`, "regclass type"},
		{"Unicode regclass", `name::U&"reg\0063lass" IS NULL`, "regclass type"},
		{"qualified regclass", "name::pg_catalog.regclass IS NULL", "regclass type"},
		{"upper case regrole", "oid::REGROLE IS NULL", "regrole type"},
		{"regprocedure", "x::regprocedure IS NULL", "regprocedure type"},
		{"aclitem", "'x=r/y'::aclitem IS NULL", "aclitem type"},
		{"regtype called", "regtype(x) IS NULL", "regtype type"},
		{"cast to an array of regclass", "'{1260}'::_regclass::text LIKE '{pg%'", "regclass type"},
		{"cast to an array of regrole", "'{10}'::_regrole::text LIKE '{p%'", "regrole type"},
		{"CAST to a qualified array of regrole", "CAST('{10}' AS pg_catalog._regrole)::text LIKE '{p%'", "regrole type"},
		{"array of regclass literal", "_regclass '{1260}' IS NULL", "regclass type"},
		{"quoted array of regclass", `'{1260}'::"_regclass" IS NULL`, "regclass type"},
		{"array of aclitem", "'{a=r/b}'::_aclitem IS NULL", "aclitem type"},
		{"array of regclass with brackets", "'{1260}'::regclass[] IS NULL", "regclass type"},
		{"array of regclass as a column", "_regclass = 1", "regclass type"},

		// Types not on the list.
		{"cast to a row type", "NULL::pg_authid IS NULL", notAllowed},
		{"cast to a qualified row type", "NULL::pg_catalog.pg_authid IS NULL", notAllowed},
		{"CAST to a row type", "CAST(NULL AS pg_shadow) IS NULL", notAllowed},
		{"cast to a domain or enum", "x::mood = 'happy'", notAllowed},
		{"cast to oid", "x::oid = 1", notAllowed},
		{"cast to name", "x::name = 'a'", notAllowed},
		{"cast to xml", "x::xml IS NULL", notAllowed},
		{"cast to a quoted grammar type", `x::"integer" = 1`, notAllowed},
		{"cast to a qualified grammar type", "x::pg_catalog.integer = 1", notAllowed},
		{"cast to an array of a grammar type", "x::_integer IS NULL", notAllowed},
		{"cast to double alone", "x::double = 1", notAllowed},
		{"cast to national alone", "x::national = 'a'", notAllowed},
		{"cast with no type", "x:: = 1", "no type name follows"},
		{"cast at the end", "x::", "no type name follows"},
		{"cast to a parenthesis", "x::(int) = 1", "no type name follows"},
		{"typed literal of a row type", "pg_authid '(a)' IS NULL", notAllowed},
		{"typed literal of an unlisted type", "mytype 'x' IS NULL", notAllowed},
		{"typed literal of a quoted grammar type", `"integer" '1' = 1`, notAllowed},
		{"modifier of a cast is checked", "x::numeric(lo_get(1)) IS NULL", notAllowed},
		{"growing string functions", "lpad(x, 1000000) IS NULL", notAllowed},
		{"rpad", "rpad(x, 1000000) IS NULL", notAllowed},
		{"replace", "replace(x, 'a', 'bb') IS NULL", notAllowed},
		{"regexp_replace", "regexp_replace(x, 'a', 'bb', 'g') IS NULL", notAllowed},
		{"repeat", "repeat(x, 1000000) IS NULL", notAllowed},
		{"interval as a function", "interval(x) IS NULL", notAllowed},
		{"LIKE called after an operator word", "x AND like(a, b)", notAllowed},
		{"COLLATE of another schema", "x COLLATE public.c = 'a'", "collation qualified"},
		{"COLLATE then a call", "x COLLATE lo_get(1) = 'a'", notAllowed},
		{"LIKE called after a parenthesis", "(like(a, b))", notAllowed},
		{"double at the end", "x::double", notAllowed},
		{"LIKE after a subscript", "arr[1] LIKE (x)", ""},
		{"COLLATE at the end", "x COLLATE", ""},

		// Types qualified with another schema.
		{"cast to another schema's type", "x::public.mytype IS NULL", notAllowed},
		{"CAST to another schema's type", "CAST(x AS public.mytype) IS NULL", notAllowed},
		{"cast to another schema's copy of a listed type", "x::public.int4 IS NULL", notAllowed},
		{"cast to a type of three names", "x::db.pg_catalog.int4 IS NULL", notAllowed},

		// Qualified names and field selection.
		{"field-selected function of a column", "name.pg_read_file IS NOT NULL", otherQualifier},
		{"field-selected large object", "(16385::int8).lo_get IS NULL", fieldSelection},
		{"field-selected large object by oid", "(16385::oid).lo_get IS NULL", notAllowed},
		{"field after a radix integer", "0x1F.lo_get IS NULL", fieldSelection},
		{"field-selected setting", "('data_directory'::text).current_setting IS NOT NULL", fieldSelection},
		{"another table", "other.a = 1", otherQualifier},
		{"another schema's table", "other.t.a = 1", otherQualifier},
		{"four-part name", "db.public.t.a = 1", otherQualifier},
		{"table in another case", `"T".a = 1`, otherQualifier},
		{"whole-row star", "t.* IS NOT NULL", fieldSelection},
		{"leading dot", ".a = 1", fieldSelection},
		{"field after a subscript", "arr[1].f = 1", fieldSelection},

		// Filters that a substring match would have refused.
		{"semicolon in a literal", "note LIKE '%;%'", ""},
		{"dashes in a literal", "url LIKE '%--%'", ""},
		{"comment opener in a literal", "path LIKE '/*%'", ""},
		{"copy in a literal", "body ILIKE '%copy %'", ""},
		{"listed name as a column prefix", "generate_series_id = 1 AND chr_count > 0", ""},

		// Numbers glued to what follows them fail closed.
		{"after a number before 15", "id = 1select", gluedNumber},
		{"after a decimal point", "id = 1.union", gluedNumber},
		{"after an exponent", "x = 1.e0union all values (1)", gluedNumber},
		{"after a leading-dot decimal", "x BETWEEN 0 AND.5union all values (1)", gluedNumber},
		{"after a signed exponent", "x = 1e+5union all values (1)", gluedNumber},
		{"after a negative exponent", "x = 2.5E-3union all values (1)", gluedNumber},
		{"after an exponent with no digits", "x = 1eunion", gluedNumber},
		{"after a dot after a number", "x = 1 .union", fieldSelection},
		{"call after an exponent", "x = 1.e0table_to_xml('t', true, false, '') IS NULL", gluedNumber},
		{"hex string after a number", "x = 1x''", gluedNumber},
		{"bit string after a number", "x = 1b''", gluedNumber},
		{"literal after a number", "x = 1''", gluedNumber},
		{"quoted identifier after a number", `x = 1"a"`, gluedNumber},
		{"dollar after a number", "x = 1$a$ $a$", gluedNumber},
		{"radix prefix alone", "x = 0x", gluedNumber},
		{"hexadecimal integer with a letter", "x = 0x1g", gluedNumber},
		{"binary integer with a digit", "x = 0b102", gluedNumber},
		{"radix integer with a double underscore", "x = 0x1__F", gluedNumber},
		{"radix integer with a trailing underscore", "x = 0x1F_", gluedNumber},
		{"literal after a radix integer", "x = 0x1F'a'", gluedNumber},
		{"radix prefix after a zero", "x = 00x1", gluedNumber},
		{"dollar after a radix integer", "x = 0x1F$a", gluedNumber},
		{"radix prefix after another digit", "x = 1x1", gluedNumber},
		// Releases that do not read radix integers lex 0xab( as 0
		// followed by the call xab(, so a radix integer is refused
		// before a parenthesis, however it is spaced.
		{"call glued to a hexadecimal integer", "x = 0xab(1)", gluedNumber},
		{"call glued to an octal integer", "x = 0o17(1)", gluedNumber},
		{"call glued to a binary integer", "x = 0b101(1)", gluedNumber},
		{"space before a call after a radix integer", "x = 0xface (1)", gluedNumber},
		{"comment before a call after a radix integer", "x = 0xDEAD/* */(1)", gluedNumber},
		{"radix integer before a call in parentheses", "x IN (0x1F(1))", gluedNumber},
		{"underscore that no digit follows", "x = 1_x", gluedNumber},
		{"trailing underscore", "x = 1_", gluedNumber},
		{"double underscore", "x = 1__0", gluedNumber},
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
			err := CheckPredicateUnderAnyReading(tt.sql, testRelation)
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

// TestCheckPredicate_Columns covers a qualified name, which with the
// table's columns known must be one of them: PostgreSQL reads t.f, for
// an f that is not a column of t, as f(t).
func TestCheckPredicate_Columns(t *testing.T) {
	t.Parallel()
	rel := PredicateRelation{Schema: "public", Table: "t",
		Columns: map[string]bool{"a": true, "Mixed": true}}
	tests := []struct {
		sql      string
		accepted bool
	}{
		{"t.a = 1", true},
		{"public.t.a = 1", true},
		{`t."Mixed" = 1`, true},
		{"a = 1 AND row_to_json = 1", true},
		{"t.row_to_json IS NOT NULL", false},
		{"public.t.row_to_json IS NOT NULL", false},
		{"t.mixed = 1", false},
		{"t.ctid IS NOT NULL", false},
	}
	for _, tt := range tests {
		err := CheckPredicateUnderAnyReading(tt.sql, rel)
		switch {
		case tt.accepted && err != nil:
			t.Errorf("with columns, CheckPredicateUnderAnyReading(%q) = %v, want nil", tt.sql, err)
		case !tt.accepted && (err == nil || !strings.Contains(err.Error(), "not a column")):
			t.Errorf("with columns, CheckPredicateUnderAnyReading(%q) = %v, want a column error", tt.sql, err)
		}
		// Without the columns, which a caller that has not looked the
		// table up passes, only the qualifier is checked.
		if strings.HasPrefix(tt.sql, "t.") || strings.HasPrefix(tt.sql, "public.") {
			if err := CheckPredicateUnderAnyReading(tt.sql, testRelation); err != nil {
				t.Errorf("without columns, CheckPredicateUnderAnyReading(%q) = %v, want nil", tt.sql, err)
			}
		}
	}
}

// formerlyRejectedFunctions are the functions an earlier deny-list
// refused by name, kept so that a test shows the allow-list still
// refuses every one of them, called directly or qualified.
var formerlyRejectedFunctions = []string{
	// Functions that run a query given as text.
	"query_to_xml", "query_to_xmlschema", "query_to_xml_and_xmlschema",
	"ts_stat", "ts_rewrite",
	// Cursor readers.
	"cursor_to_xml", "cursor_to_xmlschema",
	// Table, schema and database dumpers.
	"table_to_xml", "table_to_xmlschema", "table_to_xml_and_xmlschema",
	"schema_to_xml", "schema_to_xmlschema", "schema_to_xml_and_xmlschema",
	"database_to_xml", "database_to_xmlschema", "database_to_xml_and_xmlschema",
	// Large objects.
	"lo_get", "loread", "lo_open", "lo_import", "lo_export",
	// Logical decoding.
	"pg_logical_slot_peek_changes", "pg_logical_slot_peek_binary_changes",
	"pg_logical_slot_get_changes", "pg_logical_slot_get_binary_changes",
	// Sequences and other sessions' query text.
	"pg_sequence_last_value", "pg_get_sequence_data",
	"pg_stat_get_backend_activity",
	// Files.
	"pg_read_file", "pg_read_binary_file", "pg_stat_file", "pg_current_logfile",
	// pageinspect.
	"get_raw_page", "page_header", "page_checksum", "fsm_page_contents",
	"heap_page_items", "heap_page_item_attrs", "tuple_data_split",
	"heap_tuple_infomask_flags",
	"bt_metap", "bt_page_stats", "bt_multi_page_stats", "bt_page_items",
	"brin_page_type", "brin_metapage_info", "brin_revmap_data", "brin_page_items",
	"gin_metapage_info", "gin_page_opaque_info", "gin_leafpage_items",
	"gist_page_opaque_info", "gist_page_items", "gist_page_items_bytea",
	"hash_page_type", "hash_page_stats", "hash_page_items",
	"hash_bitmap_info", "hash_metapage_info",
	// Configuration, backend control, large results and obfuscation.
	"current_setting", "pg_cancel_backend", "pg_terminate_backend",
	"generate_series", "chr", "convert_from",
	// Members of the families refused by prefix.
	"dblink", "dblink_exec", "pg_logical_slot_peek_future",
	"pg_ls_dir", "pg_ls_waldir", "pg_ls_tmpdir",
	"pg_sleep", "pg_sleep_for", "pg_sleep_until",
	"pg_advisory_lock", "pg_advisory_xact_lock",
	"pg_try_advisory_lock", "pg_try_advisory_xact_lock",
	// And a function the prefix list deliberately left alone.
	"pg_lsn_cmp",
}

func TestCheckPredicate_FormerlyRejectedFunctions(t *testing.T) {
	t.Parallel()
	for _, name := range formerlyRejectedFunctions {
		if _, ok := allowedPredicateFunctions[name]; ok {
			t.Errorf("%s is on the allow-list", name)
		}
		for _, sql := range []string{
			name + "(1) IS NULL",
			"pg_catalog." + name + "(1) IS NULL",
			`"` + name + `"(1) IS NULL`,
		} {
			err := CheckPredicateUnderAnyReading(sql, testRelation)
			if err == nil || !strings.Contains(err.Error(), notAllowed) {
				t.Errorf("CheckPredicateUnderAnyReading(%q) = %v, want an error containing %q",
					sql, err, notAllowed)
			}
		}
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
	if err := CheckPredicate(sql, StandardStrings, testRelation); err == nil {
		t.Error("standard strings: want the UNION found")
	}
	if err := CheckPredicate(`a = 'x\' OR b = '`, EscapeStrings, testRelation); err != nil {
		t.Errorf("escape strings: want a predicate, got %v", err)
	}
	if err := CheckPredicateUnderAnyReading(sql, testRelation); err == nil {
		t.Error("any reading: want the UNION found")
	}
	// Under escape strings the UNION here is code, whilst under
	// standard strings it is inside the second literal.
	sql = `a = 'x\' UNION SELECT 1 '`
	if err := CheckPredicate(sql, EscapeStrings, testRelation); err != nil {
		t.Errorf("escape strings: want the text hidden, got %v", err)
	}
	if err := CheckPredicate(sql, StandardStrings, testRelation); err == nil {
		t.Error("standard strings: want the UNION found")
	}
}

func TestCheckPredicate_ErrorDoesNotEchoInput(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		"dblink_secret_name('x') IS NULL",
		"secret_schema.lower(x) IS NULL",
		"secret_table.a = 1",
		"x::secret_schema.t IS NULL",
	} {
		err := CheckPredicateUnderAnyReading(sql, testRelation)
		if err == nil {
			t.Fatalf("CheckPredicateUnderAnyReading(%q): want an error", sql)
		}
		if strings.Contains(err.Error(), "secret") {
			t.Errorf("error %q echoes the caller's text", err)
		}
	}
	if !errors.Is(CheckPredicate("(", StandardStrings, testRelation), ErrPredicateUnreadable) {
		t.Error("want ErrPredicateUnreadable for an unbalanced parenthesis")
	}
}

// allowedFunctionMinVersion holds the server_version_num of the first
// release to ship each allowed pg_catalog function added after
// PostgreSQL 14.
var allowedFunctionMinVersion = map[string]int{
	"regexp_like":  150000,
	"regexp_count": 150000,
}

// TestAllowedFunctions_MatchCatalog checks the allow-list against
// pg_proc on the test server: every catalogFunction name must be a
// pg_catalog function, so that a misspelling fails here, and no
// grammarFunction name may be one, since the quoted spelling of such a
// name is refused on the grounds that it can only call a function
// outside pg_catalog.
func TestAllowedFunctions_MatchCatalog(t *testing.T) {
	conn := connectSideEffectTestDB(t)
	ctx := context.Background()

	var serverVersion int
	if err := conn.QueryRow(ctx,
		"SELECT current_setting('server_version_num')::int").Scan(&serverVersion); err != nil {
		t.Fatalf("failed to read server_version_num: %v", err)
	}

	for name := range allowedFunctionMinVersion {
		if allowedPredicateFunctions[name] != catalogFunction {
			t.Errorf("allowedFunctionMinVersion names %q, which is not an allowed pg_catalog function", name)
		}
	}
	for name, kind := range allowedPredicateFunctions {
		if minVersion, ok := allowedFunctionMinVersion[name]; ok && serverVersion < minVersion {
			t.Logf("skipping %q: needs server_version_num %d, server is %d",
				name, minVersion, serverVersion)
			continue
		}
		var exists bool
		if err := conn.QueryRow(ctx,
			"SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_proc "+
				"WHERE proname = $1 AND pronamespace = 'pg_catalog'::regnamespace)",
			name).Scan(&exists); err != nil {
			t.Fatalf("failed to look up %q: %v", name, err)
		}
		switch {
		case kind == catalogFunction && !exists:
			t.Errorf("allowed function %q is not in pg_catalog", name)
		case kind == grammarFunction && exists:
			t.Errorf("grammar function %q is a pg_catalog function; mark it catalogFunction", name)
		}
	}
}

// allowedTypeMinVersion holds the server_version_num of the first
// release to ship each allowed pg_catalog type added after
// PostgreSQL 13.
var allowedTypeMinVersion = map[string]int{
	"int4multirange": 140000, "int8multirange": 140000,
	"nummultirange": 140000, "tsmultirange": 140000,
	"tstzmultirange": 140000, "datemultirange": 140000,
}

// TestAllowedTypes_MatchCatalog checks the type allow-list against
// pg_type on the test server: every catalogType name, and its array
// type with a leading underscore, must be a pg_catalog type, so that a
// misspelling, or a name whose array type is not the underscore form,
// fails here.
func TestAllowedTypes_MatchCatalog(t *testing.T) {
	conn := connectSideEffectTestDB(t)
	ctx := context.Background()

	var serverVersion int
	if err := conn.QueryRow(ctx,
		"SELECT current_setting('server_version_num')::int").Scan(&serverVersion); err != nil {
		t.Fatalf("failed to read server_version_num: %v", err)
	}

	for name := range allowedTypeMinVersion {
		if allowedPredicateTypes[name] != catalogType {
			t.Errorf("allowedTypeMinVersion names %q, which is not an allowed pg_catalog type", name)
		}
	}
	for name, kind := range allowedPredicateTypes {
		if kind != catalogType {
			continue
		}
		if minVersion, ok := allowedTypeMinVersion[name]; ok && serverVersion < minVersion {
			t.Logf("skipping %q: needs server_version_num %d, server is %d",
				name, minVersion, serverVersion)
			continue
		}
		var baseExists, arrayMatches bool
		if err := conn.QueryRow(ctx,
			"SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_type "+
				"WHERE typname = $1 AND typnamespace = 'pg_catalog'::regnamespace), "+
				"EXISTS (SELECT 1 FROM pg_catalog.pg_type a JOIN pg_catalog.pg_type b "+
				"ON a.typelem = b.oid WHERE a.typname = '_' || $1 AND b.typname = $1 "+
				"AND a.typnamespace = 'pg_catalog'::regnamespace)",
			name).Scan(&baseExists, &arrayMatches); err != nil {
			t.Fatalf("failed to look up %q: %v", name, err)
		}
		if !baseExists {
			t.Errorf("allowed type %q is not in pg_catalog", name)
		}
		if !arrayMatches {
			t.Errorf("allowed type %q has no pg_catalog array type _%s", name, name)
		}
	}
	for name := range oidAliasTypes {
		if _, ok := allowedPredicateTypes[name]; ok {
			t.Errorf("OID alias type %q is on the type allow-list", name)
		}
	}
}
