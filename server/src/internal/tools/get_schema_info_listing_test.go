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
	"testing"

	"github.com/pgedge/ai-workbench/server/internal/database"
)

// schemaListingMetadata returns 25 three-column tables in "sales"
// (Orders_00 to Orders_04 and item_05 to item_24), two in "ops", and
// one vector table in "search".
func schemaListingMetadata() map[string]database.TableInfo {
	cols := []database.ColumnInfo{
		{ColumnName: "id", DataType: "integer", IsNullable: "NO", IsPrimaryKey: true},
		{ColumnName: "name", DataType: "text", IsNullable: "YES"},
		{ColumnName: "created_at", DataType: "timestamptz", IsNullable: "NO"},
	}
	md := make(map[string]database.TableInfo)
	add := func(schema, name string, c []database.ColumnInfo) {
		md[schema+"."+name] = database.TableInfo{SchemaName: schema,
			TableName: name, TableType: "TABLE", Description: "d " + name, Columns: c}
	}
	for i := 0; i < 25; i++ {
		prefix := "item"
		if i < 5 {
			prefix = "Orders"
		}
		add("sales", fmt.Sprintf("%s_%02d", prefix, i), cols)
	}
	add("ops", "jobs", cols)
	add("ops", "order_audit", cols)
	add("search", "docs", []database.ColumnInfo{
		{ColumnName: "embedding", DataType: "vector(3)", IsVectorColumn: true, VectorDimensions: 3},
	})
	return md
}

// TestGetSchemaInfoListing covers the table listing, column detail,
// paging and name filter of get_schema_info.
func TestGetSchemaInfoListing(t *testing.T) {
	tests := []struct {
		name    string
		args    map[string]any
		isError bool
		want    []string
		notWant []string
		// rows is the number of TSV data rows expected, or -1 to skip.
		rows int
	}{
		{
			name: "schema over the threshold lists tables",
			args: map[string]any{"schema_name": "sales"},
			want: []string{
				"Showing all 25 matching tables\n",
				"Columns are omitted because more than 10 tables match",
				"schema\ttable\ttype\tcolumns\ttable_desc\n",
				"sales\tOrders_00\tTABLE\t3\td Orders_00\n",
			},
			notWant: []string{"\tcreated_at\t", "ops\t"},
			rows:    25,
		},
		{
			name: "listing page with a next offset",
			args: map[string]any{"schema_name": "sales", "limit": float64(10)},
			want: []string{
				"Showing tables 1-10 of 25 matching (more available - use offset=10 for next page)",
				"sales\titem_09\t",
			},
			notWant: []string{"sales\titem_10\t"},
			rows:    10,
		},
		{
			name: "listing last page",
			args: map[string]any{"schema_name": "sales", "limit": float64(10), "offset": float64(20)},
			want: []string{
				"Showing tables 21-25 of 25 matching (last page)",
				"sales\titem_24\t",
			},
			notWant: []string{"sales\titem_19\t"},
			rows:    5,
		},
		{
			name: "named table returns columns",
			args: map[string]any{"schema_name": "sales", "table_name": "item_07"},
			want: []string{
				"Showing all 1 matching tables with their columns",
				"sales\titem_07\tTABLE\td item_07\tcreated_at\ttimestamptz\tNO",
			},
			notWant: []string{"Columns are omitted"},
			rows:    3,
		},
		{
			name: "table filter is case-insensitive and spans schemas",
			args: map[string]any{"table_filter": "ORDER"},
			want: []string{
				"Showing all 6 matching tables with their columns",
				"ops\torder_audit\t",
				"sales\tOrders_04\t",
			},
			notWant: []string{"item_", "jobs"},
			rows:    18,
		},
		{
			name:    "table filter within a schema",
			args:    map[string]any{"schema_name": "ops", "table_filter": "order"},
			want:    []string{"ops\torder_audit\t"},
			notWant: []string{"Orders_"},
			rows:    3,
		},
		{
			name: "table filter matching nothing",
			args: map[string]any{"schema_name": "sales", "table_filter": "nope"},
			want: []string{
				`No table name contains "nope" in schema 'sales'`,
				`get_schema_info(schema_name="sales", detail="tables")`,
			},
			rows: -1,
		},
		{
			name: "table filter matching no vector table",
			args: map[string]any{"table_filter": "order", "vector_tables_only": true},
			want: []string{
				`No table name contains "order" among tables with vector columns`,
				`get_schema_info(detail="tables")`,
			},
			rows: -1,
		},
		{
			name: "detail columns caps the page at ten tables",
			args: map[string]any{"schema_name": "sales", "detail": "columns", "limit": float64(50)},
			want: []string{
				"Showing tables with their columns 1-10 of 25 matching (more available - use offset=10 for next page)",
			},
			notWant: []string{"sales\titem_10\t"},
			rows:    30,
		},
		{
			name:    "detail tables lists a small match",
			args:    map[string]any{"schema_name": "ops", "detail": "tables"},
			want:    []string{"Showing all 2 matching tables\n", "ops\tjobs\tTABLE\t3\t"},
			notWant: []string{"Columns are omitted"},
			rows:    2,
		},
		{
			name: "compact pages a large match",
			args: map[string]any{"compact": true, "limit": float64(5)},
			want: []string{"Showing tables 1-5 of 28 matching (more available - use offset=5 for next page)",
				"ops\tjobs\t"},
			rows: 5,
		},
		{
			name:    "paging without filters skips the summary",
			args:    map[string]any{"offset": float64(27)},
			want:    []string{"Showing tables 28-28 of 28 matching (last page)", "search\tdocs\tTABLE\t1\t"},
			notWant: []string{"Database Schema Summary"},
			rows:    1,
		},
		{
			name: "offset past the end",
			args: map[string]any{"schema_name": "sales", "offset": float64(25)},
			want: []string{"No tables at offset 25: 25 tables match, so use an offset below 25."},
			rows: -1,
		},
		{
			name: "summary is sorted",
			args: map[string]any{},
			want: []string{
				"Found 28 tables across 3 schemas.",
				"Schema 'ops': 2 tables\n  Tables: jobs, order_audit\n",
				"Tables: Orders_00, Orders_01, Orders_02, Orders_03, Orders_04, ... (+20 more)",
				`get_schema_info(table_filter="<part of the name>")`,
			},
			rows: -1,
		},
		{name: "unknown detail", args: map[string]any{"detail": "everything"}, isError: true,
			want: []string{"Invalid 'detail' parameter: must be one of auto, tables, columns"}, rows: -1},
		{name: "detail not a string", args: map[string]any{"detail": true}, isError: true,
			want: []string{"Invalid 'detail' parameter"}, rows: -1},
		{name: "compact conflicts with columns", args: map[string]any{"compact": true, "detail": "columns"},
			isError: true, want: []string{"compact=true conflicts with detail"}, rows: -1},
		{name: "limit zero", args: map[string]any{"limit": float64(0)}, isError: true,
			want: []string{"Invalid 'limit' parameter: must be an integer between 1 and 100"}, rows: -1},
		{name: "limit too large", args: map[string]any{"limit": float64(101)}, isError: true,
			want: []string{"Invalid 'limit' parameter"}, rows: -1},
		{name: "limit fractional", args: map[string]any{"limit": 2.5}, isError: true,
			want: []string{"Invalid 'limit' parameter"}, rows: -1},
		{name: "offset negative", args: map[string]any{"offset": float64(-1)}, isError: true,
			want: []string{"Invalid 'offset' parameter"}, rows: -1},
		{name: "offset not a number", args: map[string]any{"offset": "10"}, isError: true,
			want: []string{"Invalid 'offset' parameter"}, rows: -1},
	}

	tool := GetSchemaInfoTool(createMockClient(schemaListingMetadata()), nil)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := tool.Handler(tt.args)
			if err != nil {
				t.Fatalf("handler returned error: %v", err)
			}
			if resp.IsError != tt.isError {
				t.Fatalf("IsError = %v, want %v: %+v", resp.IsError, tt.isError, resp.Content)
			}
			text := resp.Content[0].Text
			for _, w := range tt.want {
				if !strings.Contains(text, w) {
					t.Errorf("expected %q in:\n%s", w, text)
				}
			}
			for _, w := range tt.notWant {
				if strings.Contains(text, w) {
					t.Errorf("did not expect %q in:\n%s", w, text)
				}
			}
			if tt.rows >= 0 {
				if got := tsvDataRows(text); got != tt.rows {
					t.Errorf("got %d data rows, want %d:\n%s", got, tt.rows, text)
				}
			}
		})
	}
}

// tsvDataRows counts the lines after the TSV header of a result.
func tsvDataRows(text string) int {
	_, body, found := strings.Cut(text, "\nschema\ttable\t")
	if !found {
		return 0
	}
	lines := strings.Split(strings.TrimRight(body, "\n"), "\n")
	return len(lines) - 1
}

// TestSchemaPageLimit covers the page size for each mode.
func TestSchemaPageLimit(t *testing.T) {
	tests := []struct {
		limit   int
		columns bool
		want    int
	}{
		{0, false, schemaListDefaultLimit},
		{40, false, 40},
		{0, true, schemaColumnsMaxLimit},
		{3, true, 3},
		{50, true, schemaColumnsMaxLimit},
	}
	for _, tt := range tests {
		got := schemaPageLimit(schemaInfoArgs{limit: tt.limit}, tt.columns)
		if got != tt.want {
			t.Errorf("schemaPageLimit(limit=%d, columns=%v) = %d, want %d",
				tt.limit, tt.columns, got, tt.want)
		}
	}
}
