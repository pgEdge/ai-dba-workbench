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
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ---------------------------------------------------------------------------
// count_rows tool definition tests
// ---------------------------------------------------------------------------

func TestCountRowsToolDefinition(t *testing.T) {
	tool := CountRowsTool(nil, nil)

	if tool.Definition.Name != "count_rows" {
		t.Errorf("expected tool name 'count_rows', got %q", tool.Definition.Name)
	}

	if tool.Definition.Description == "" {
		t.Error("expected non-empty description")
	}

	if tool.Definition.CompactDescription == "" {
		t.Error("expected non-empty compact description")
	}

	// Verify required parameters
	required := tool.Definition.InputSchema.Required
	if len(required) != 1 {
		t.Fatalf("expected 1 required parameter, got %d", len(required))
	}
	if required[0] != "table" {
		t.Errorf("expected required parameter 'table', got %q", required[0])
	}

	// Verify all expected properties exist
	for _, prop := range []string{"connection_id", "database_name", "table", "schema", "where"} {
		if _, ok := tool.Definition.InputSchema.Properties[prop]; !ok {
			t.Errorf("expected property %q in input schema", prop)
		}
	}
}

// ---------------------------------------------------------------------------
// count_rows parameter validation tests
// ---------------------------------------------------------------------------

func TestCountRowsMissingTable(t *testing.T) {
	tool := CountRowsTool(nil, nil)

	tests := []struct {
		name string
		args map[string]any
	}{
		{
			name: "table key absent",
			args: map[string]any{},
		},
		{
			name: "table is empty string",
			args: map[string]any{
				"table": "",
			},
		},
		{
			name: "table is wrong type",
			args: map[string]any{
				"table": 123,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			response, err := tool.Handler(tt.args)
			if err != nil {
				t.Fatalf("handler returned unexpected error: %v", err)
			}
			if !response.IsError {
				t.Error("expected an error response for missing/invalid table")
			}
			if len(response.Content) == 0 {
				t.Fatal("expected error message in response content")
			}
			if !strings.Contains(response.Content[0].Text, "table") {
				t.Errorf("error message should mention 'table', got: %s",
					response.Content[0].Text)
			}
		})
	}
}

func TestCountRowsInvalidTableName(t *testing.T) {
	tool := CountRowsTool(nil, nil)

	tests := []struct {
		name  string
		table string
	}{
		{"SQL injection", "users; DROP TABLE users;--"},
		{"starts with number", "1table"},
		{"contains space", "user table"},
		{"too long", strings.Repeat("a", 64)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := map[string]any{
				"table": tt.table,
			}
			response, err := tool.Handler(args)
			if err != nil {
				t.Fatalf("handler returned unexpected error: %v", err)
			}
			if !response.IsError {
				t.Error("expected error response for invalid table name")
			}
			if len(response.Content) == 0 {
				t.Fatal("expected error message in response content")
			}
			if !strings.Contains(response.Content[0].Text, "Invalid table name") {
				t.Errorf("expected 'Invalid table name' error, got: %s",
					response.Content[0].Text)
			}
		})
	}
}

func TestCountRowsInvalidSchemaName(t *testing.T) {
	tool := CountRowsTool(nil, nil)

	tests := []struct {
		name   string
		schema string
	}{
		{"SQL injection", "public; DROP TABLE users;--"},
		{"starts with number", "1schema"},
		{"contains space", "my schema"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := map[string]any{
				"table":  "users",
				"schema": tt.schema,
			}
			response, err := tool.Handler(args)
			if err != nil {
				t.Fatalf("handler returned unexpected error: %v", err)
			}
			if !response.IsError {
				t.Error("expected error response for invalid schema name")
			}
			if len(response.Content) == 0 {
				t.Fatal("expected error message in response content")
			}
			if !strings.Contains(response.Content[0].Text, "Invalid schema name") {
				t.Errorf("expected 'Invalid schema name' error, got: %s",
					response.Content[0].Text)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// validateWhereClause tests
// ---------------------------------------------------------------------------

func TestValidateWhereClause(t *testing.T) {
	tests := []struct {
		name      string
		clause    string
		wantError bool
		errorText string
	}{
		// Valid clauses
		{
			name:      "simple equality",
			clause:    "status = 'active'",
			wantError: false,
		},
		{
			name:      "multiple conditions",
			clause:    "status = 'active' AND created_at > '2024-01-01'",
			wantError: false,
		},
		{
			name:      "numeric comparison",
			clause:    "count > 100 AND count < 1000",
			wantError: false,
		},
		{
			name:      "LIKE clause",
			clause:    "name LIKE '%test%'",
			wantError: false,
		},
		{
			name:      "IN clause",
			clause:    "id IN (1, 2, 3)",
			wantError: false,
		},
		{
			name:      "IS NULL",
			clause:    "deleted_at IS NULL",
			wantError: false,
		},
		{
			name:      "BETWEEN",
			clause:    "age BETWEEN 18 AND 65",
			wantError: false,
		},
		{
			name:      "keyword inside a literal",
			clause:    "status = 'select'",
			wantError: false,
		},
		{
			name:      "keyword inside an ILIKE pattern",
			clause:    "name ILIKE '%union%'",
			wantError: false,
		},
		{
			name:      "date comparison",
			clause:    "created_at > '2024-01-01'",
			wantError: false,
		},
		{
			name:      "IN list without spaces",
			clause:    "id IN (1,2,3)",
			wantError: false,
		},
		{
			name:      "IS NOT NULL and BETWEEN",
			clause:    "col IS NOT NULL AND x BETWEEN 1 AND 5",
			wantError: false,
		},
		{
			name:      "column containing select",
			clause:    "selected_at = true",
			wantError: false,
		},

		{
			name:      "allowed functions and casts",
			clause:    "lower(name) LIKE 'x%' AND CAST(n AS numeric(10,2)) > 1 AND ts > now() - interval '1 day'",
			wantError: false,
		},
		{
			name:      "column qualified with the named table",
			clause:    "t.id = 1 AND public.t.id < 9",
			wantError: false,
		},

		// Catalog readers off the allow-list
		{
			name:      "pg_get_functiondef",
			clause:    "pg_get_functiondef(1) IS NULL",
			wantError: true,
			errorText: "does not allow",
		},
		{
			name:      "obj_description",
			clause:    "obj_description(1) IS NULL",
			wantError: true,
			errorText: "does not allow",
		},
		{
			name:      "regclass literal",
			clause:    "regclass 'pg_authid' IS NOT NULL",
			wantError: true,
			errorText: "regclass type",
		},
		{
			name:      "cast to regclass",
			clause:    "'pg_authid'::regclass IS NOT NULL",
			wantError: true,
			errorText: "regclass type",
		},
		{
			name:      "column of another table",
			clause:    "other.id = 1",
			wantError: true,
			errorText: "something other than the named table",
		},
		{
			name:      "number glued to a literal",
			clause:    "id = 1x''",
			wantError: true,
			errorText: "number with a letter",
		},

		// Reads beyond the named table
		{
			name:      "UNION read of another table",
			clause:    "false UNION ALL SELECT length(rolname)::bigint FROM pg_authid ORDER BY 1 DESC LIMIT 1",
			wantError: true,
			errorText: "set operation (UNION)",
		},
		{
			name:      "query_to_xml oracle",
			clause:    "query_to_xml('select rolpassword from pg_authid',true,false,'')::text like '%SCRAM%'",
			wantError: true,
		},
		{
			name:      "scalar subquery",
			clause:    "id = (SELECT max(id) FROM other)",
			wantError: true,
			errorText: "subquery (SELECT)",
		},
		{
			name:      "EXISTS subquery",
			clause:    "EXISTS (SELECT 1 FROM pg_authid)",
			wantError: true,
			errorText: "subquery (EXISTS)",
		},
		{
			name:      "IN TABLE",
			clause:    "id IN (TABLE t)",
			wantError: true,
			errorText: "subquery (TABLE)",
		},
		{
			name:      "UNION mixed case",
			clause:    "true uNiOn VALUES (1)",
			wantError: true,
			errorText: "set operation (UNION)",
		},
		{
			name:      "subquery across newlines and tabs",
			clause:    "id = 1\nAND\tx IN (\n\tselect\n1)",
			wantError: true,
			errorText: "subquery (SELECT)",
		},
		{
			name:      "qualified table_to_xml",
			clause:    "pg_catalog.table_to_xml('pg_authid', true, false, '') IS NULL",
			wantError: true,
			errorText: "does not allow",
		},
		{
			name:      "quoted table_to_xml",
			clause:    `"table_to_xml"('pg_authid', true, false, '') IS NULL`,
			wantError: true,
			errorText: "does not allow",
		},
		{
			name:      "qualified query_to_xml",
			clause:    "pg_catalog.query_to_xml('x', true, false, '') IS NULL",
			wantError: true,
		},
		{
			name:      "quoted query_to_xml",
			clause:    `"query_to_xml"('x', true, false, '') IS NULL`,
			wantError: true,
		},

		// Dangerous patterns - denial of service
		{
			name:      "pg_sleep",
			clause:    "1=1 AND pg_sleep(10)=''",
			wantError: true,
			errorText: "does not allow",
		},
		{
			name:      "pg_sleep uppercase",
			clause:    "1=1 AND PG_SLEEP(10)=''",
			wantError: true,
			errorText: "does not allow",
		},
		{
			name:      "generate_series",
			clause:    "id IN (SELECT * FROM generate_series(1, 1000000000))",
			wantError: true,
			errorText: "subquery (SELECT)",
		},
		{
			name:      "generate_series called directly",
			clause:    "id = ANY(array(generate_series(1, 1000000000)))",
			wantError: true,
			errorText: "does not allow",
		},

		// Dangerous patterns - backend control
		{
			name:      "pg_cancel_backend",
			clause:    "pg_cancel_backend(123)",
			wantError: true,
			errorText: "side effects",
		},
		{
			name:      "pg_terminate_backend",
			clause:    "pg_terminate_backend(123)",
			wantError: true,
			errorText: "side effects",
		},

		// Dangerous patterns - external access
		{
			name:      "dblink",
			clause:    "dblink('host=evil.com', 'SELECT')",
			wantError: true,
			errorText: "side effects",
		},

		// Dangerous patterns - file system
		{
			name:      "copy inside a literal",
			clause:    "body ILIKE '%copy %'",
			wantError: false,
		},
		{
			name:      "semicolon inside a literal",
			clause:    "note LIKE '%;%'",
			wantError: false,
		},
		{
			name:      "line comment marker inside a literal",
			clause:    "url LIKE '%--%'",
			wantError: false,
		},
		{
			name:      "block comment marker inside a literal",
			clause:    "path LIKE '/*%'",
			wantError: false,
		},
		{
			name:      "listed name as a column prefix",
			clause:    "generate_series_id = 1",
			wantError: false,
		},
		{
			name:      "copy with paren",
			clause:    "copy(SELECT * FROM users)",
			wantError: true,
			errorText: "does not allow",
		},
		{
			name:      "pg_read_file",
			clause:    "pg_read_file('/etc/passwd')",
			wantError: true,
			errorText: "does not allow",
		},
		{
			name:      "pg_read_binary_file",
			clause:    "pg_read_binary_file('/etc/passwd')",
			wantError: true,
			errorText: "does not allow",
		},
		{
			name:      "pg_ls_dir",
			clause:    "pg_ls_dir('/')",
			wantError: true,
			errorText: "does not allow",
		},
		{
			name:      "pg_stat_file",
			clause:    "pg_stat_file('/etc/passwd')",
			wantError: true,
			errorText: "does not allow",
		},

		// Dangerous patterns - large objects
		{
			name:      "lo_import",
			clause:    "lo_import('/etc/passwd')",
			wantError: true,
			errorText: "side effects",
		},
		{
			name:      "lo_export",
			clause:    "lo_export(12345, '/tmp/out')",
			wantError: true,
			errorText: "side effects",
		},

		// Dangerous patterns - character obfuscation
		{
			name:      "chr function",
			clause:    "chr(59)||chr(68)",
			wantError: true,
			errorText: "does not allow",
		},
		{
			name:      "convert_from",
			clause:    "convert_from(decode('test', 'base64'), 'UTF8')",
			wantError: true,
			errorText: "does not allow",
		},

		// Dangerous patterns - lock contention
		{
			name:      "pg_advisory_lock",
			clause:    "pg_advisory_lock(1)",
			wantError: true,
			errorText: "side effects",
		},

		// Dangerous patterns - configuration disclosure
		{
			name:      "current_setting",
			clause:    "current_setting('config_file')",
			wantError: true,
			errorText: "does not allow",
		},
		{
			name:      "Unicode escaped current_setting",
			clause:    `U&"current_s\0065tting"('config_file') IS NOT NULL`,
			wantError: true,
			errorText: "does not allow",
		},
		{
			name:      "Unicode escaped pg_read_file",
			clause:    `U&"pg_r\0065ad_file"('PG_VERSION') IS NOT NULL`,
			wantError: true,
			errorText: "does not allow",
		},
		{
			name:      "Unicode escaped pg_sleep",
			clause:    `U&"pg_sl\0065ep"(10) IS NOT NULL`,
			wantError: true,
			errorText: "does not allow",
		},
		{
			name:      "raw page reader",
			clause:    "get_raw_page('pg_authid', 0) IS NOT NULL",
			wantError: true,
			errorText: "does not allow",
		},

		// Injection patterns
		{
			name:      "semicolon",
			clause:    "id = 1; DROP TABLE users",
			wantError: true,
			errorText: ";",
		},
		{
			name:      "double dash comment",
			clause:    "id = 1 -- comment",
			wantError: true,
			errorText: "--",
		},
		{
			name:      "block comment",
			clause:    "id = 1 /* comment */",
			wantError: true,
			errorText: "/*",
		},
		{
			name:      "semicolon after a literal",
			clause:    "note = 'a;b'; DROP TABLE users",
			wantError: true,
			errorText: ";",
		},
		{
			name:      "comment that only standard strings expose",
			clause:    `a = 'x\' -- '`,
			wantError: true,
			errorText: "--",
		},
		{
			// Under standard_conforming_strings = off the backslashes
			// escape the quotes, so the SELECT is code, not string text.
			name:      "subquery that only escape strings expose",
			clause:    `name = '\'' OR (SELECT 1)=1 OR '\'' = name`,
			wantError: true,
			errorText: "subquery (SELECT)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateWhereClause(tt.clause, "public", "t")
			if (err != nil) != tt.wantError {
				t.Errorf("validateWhereClause(%q) error = %v, wantError %v",
					tt.clause, err, tt.wantError)
			}
			if err != nil && tt.errorText != "" {
				if !strings.Contains(err.Error(), tt.errorText) {
					t.Errorf("error message should contain %q, got: %s",
						tt.errorText, err.Error())
				}
			}
		})
	}
}

func TestCountRowsQueryError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		err     error
		want    string
		notWant []string
	}{
		{
			name: "data exception withholds the message and detail",
			err: &pgconn.PgError{Code: "22P02",
				Message: `invalid input syntax for type integer: "secret-value"`,
				Detail:  "secret-detail"},
			want:    "SQLSTATE 22P02",
			notWant: []string{"secret"},
		},
		{
			name: "wrapped data exception",
			err: fmt.Errorf("scan: %w", &pgconn.PgError{Code: "22012",
				Message: "division by zero"}),
			want:    "SQLSTATE 22012); the server's message is withheld",
			notWant: []string{"division"},
		},
		{
			name: "undefined column gives a fixed hint without the name",
			err: &pgconn.PgError{Code: "42703",
				Message: `column "secret_column" does not exist`,
				Detail:  "secret-detail", Hint: "secret-hint", Where: "secret-where"},
			want:    "(SQLSTATE 42703); the server's message is withheld because it can quote table values. Hint: a column named in the where clause does not exist",
			notWant: []string{"secret"},
		},
		{
			name: "syntax error quoting a converted value",
			err: &pgconn.PgError{Code: "42601",
				Message: `syntax error in tsquery: "secret value"`},
			want:    "SQLSTATE 42601",
			notWant: []string{"secret", "tsquery"},
		},
		{
			name:    "code with no hint",
			err:     &pgconn.PgError{Code: "XX000", Message: "secret internal"},
			want:    "(SQLSTATE XX000); the server's message is withheld because it can quote table values",
			notWant: []string{"secret", "Hint"},
		},
		{
			name: "timeout",
			err:  context.DeadlineExceeded,
			want: "query timed out",
		},
		{
			name:    "internal error is hidden",
			err:     errors.New("secret internal failure"),
			want:    "an internal error occurred",
			notWant: []string{"secret"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := countRowsQueryError(tt.err)
			if !strings.Contains(got, tt.want) {
				t.Errorf("countRowsQueryError() = %q, want it to contain %q", got, tt.want)
			}
			for _, bad := range tt.notWant {
				if strings.Contains(got, bad) {
					t.Errorf("countRowsQueryError() = %q, must not contain %q", got, bad)
				}
			}
		})
	}
}

func TestIsSystemNamespace(t *testing.T) {
	t.Parallel()
	for namespace, want := range map[string]bool{
		"pg_catalog":         true,
		"information_schema": true,
		"pg_toast":           true,
		"pg_temp_3":          true,
		"pg_toast_temp_3":    true,
		"public":             false,
		"sales":              false,
		"Information_Schema": false,
		"my_pg_schema":       false,
	} {
		if got := isSystemNamespace(namespace); got != want {
			t.Errorf("isSystemNamespace(%q) = %v, want %v", namespace, got, want)
		}
	}
}

// errRow is a pgx.Row whose Scan fails with err.
type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }

// errQuerier is a rowQuerier whose every row fails with err.
type errQuerier struct{ err error }

func (q errQuerier) QueryRow(context.Context, string, ...any) pgx.Row {
	return errRow(q)
}

func TestLookupRelation_Errors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	_, refused, err := lookupRelation(ctx, errQuerier{pgx.ErrNoRows}, "public", "t")
	if err != nil || !refused {
		t.Errorf("no row: got refused=%v err=%v, want refused and no error", refused, err)
	}

	lookupErr := errors.New("lookup failed")
	_, refused, err = lookupRelation(ctx, errQuerier{lookupErr}, "public", "t")
	if !errors.Is(err, lookupErr) || refused {
		t.Errorf("lookup error: got refused=%v err=%v, want the error and not refused", refused, err)
	}
}

func TestRelationColumns_Error(t *testing.T) {
	t.Parallel()
	lookupErr := errors.New("lookup failed")
	columns, err := relationColumns(context.Background(), errQuerier{lookupErr}, 1)
	if !errors.Is(err, lookupErr) || columns != nil {
		t.Errorf("got columns=%v err=%v, want the error and no columns", columns, err)
	}
}

func TestCheckWhereClauseColumns(t *testing.T) {
	t.Parallel()
	columns := map[string]bool{"a": true}
	tests := []struct {
		clause  string
		wantErr bool
	}{
		{"t.a = 1", false},
		{"public.t.a = 1 AND a > 0", false},
		{"t.row_to_json IS NOT NULL", true},
		{"public.t.pg_typeof IS NOT NULL", true},
	}
	for _, tt := range tests {
		err := checkWhereClauseColumns(tt.clause, "public", "t", columns)
		if (err != nil) != tt.wantErr {
			t.Errorf("checkWhereClauseColumns(%q) = %v, wantErr %v", tt.clause, err, tt.wantErr)
		}
		if err != nil && !strings.Contains(err.Error(), "not a column") {
			t.Errorf("checkWhereClauseColumns(%q) = %v, want the column error", tt.clause, err)
		}
		// validateWhereClause, which runs before the table is looked
		// up, accepts every one of them.
		if err := validateWhereClause(tt.clause, "public", "t"); err != nil {
			t.Errorf("validateWhereClause(%q) = %v, want nil", tt.clause, err)
		}
	}
}

func TestCountRowsInvalidWhereClause(t *testing.T) {
	tool := CountRowsTool(nil, nil)

	tests := []struct {
		name  string
		where string
	}{
		{"semicolon injection", "id = 1; DROP TABLE users"},
		{"pg_sleep attack", "1=1 AND pg_sleep(10)=''"},
		{"comment injection", "id = 1 -- ignore rest"},
		{"subquery", "EXISTS (SELECT 1 FROM pg_authid)"},
		{"table-reading function", "table_to_xml('pg_authid', true, false, '') IS NULL"},
		{"scalar subquery in a cast", "(SELECT rolpassword FROM pg_authid LIMIT 1)::int = 1"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := map[string]any{
				"table": "users",
				"where": tt.where,
			}
			response, err := tool.Handler(args)
			if err != nil {
				t.Fatalf("handler returned unexpected error: %v", err)
			}
			if !response.IsError {
				t.Error("expected error response for invalid WHERE clause")
			}
			if len(response.Content) == 0 {
				t.Fatal("expected error message in response content")
			}
			if !strings.Contains(response.Content[0].Text, "Invalid WHERE clause") {
				t.Errorf("expected 'Invalid WHERE clause' error, got: %s",
					response.Content[0].Text)
			}
		})
	}
}

func TestCountRowsValidTableAndSchemaPassValidation(t *testing.T) {
	// Even without a resolver, valid table/schema names should pass
	// initial validation. The resolver error will come later.
	tool := CountRowsTool(nil, nil)

	args := map[string]any{
		"table":  "users",
		"schema": "public",
	}

	response, err := tool.Handler(args)
	if err != nil {
		t.Fatalf("handler returned unexpected error: %v", err)
	}

	// Without a resolver, we expect a different error (not about table/schema)
	if response.IsError {
		if len(response.Content) == 0 {
			t.Fatal("expected error message in response content")
		}
		text := response.Content[0].Text
		if strings.Contains(text, "Invalid table name") ||
			strings.Contains(text, "Invalid schema name") {
			t.Errorf("valid table/schema should pass validation: %s", text)
		}
	}
}
