/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package database

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// zeroColumnSchemaSQL builds a schema holding a normal table beside a
// table, a view and a table whose only column was dropped, none of which
// has a column.
const zeroColumnSchemaSQL = `
DROP SCHEMA IF EXISTS ai_wb_zero_col_fixture CASCADE;
CREATE SCHEMA ai_wb_zero_col_fixture;
CREATE TABLE ai_wb_zero_col_fixture.normal (id integer PRIMARY KEY, name text);
CREATE TABLE ai_wb_zero_col_fixture.empty_table ();
CREATE VIEW ai_wb_zero_col_fixture.empty_view AS SELECT;
CREATE TABLE ai_wb_zero_col_fixture.dropped_cols (a integer);
ALTER TABLE ai_wb_zero_col_fixture.dropped_cols DROP COLUMN a;
`

// zeroColumnSchemaDropSQL removes the zeroColumnSchemaSQL schema.
const zeroColumnSchemaDropSQL = `DROP SCHEMA IF EXISTS ai_wb_zero_col_fixture CASCADE`

// TestLoadMetadata_ZeroColumnRelations checks that a table or view with
// no columns does not fail the metadata load: each is listed with no
// columns, and the other tables load intact.
func TestLoadMetadata_ZeroColumnRelations(t *testing.T) {
	connStr := os.Getenv("TEST_AI_WORKBENCH_SERVER")
	if connStr == "" {
		t.Skip("TEST_AI_WORKBENCH_SERVER not set, skipping zero-column metadata integration test")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, connStr)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, zeroColumnSchemaSQL); err != nil {
		t.Fatalf("create zero-column fixture: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), zeroColumnSchemaDropSQL); err != nil {
			t.Errorf("drop zero-column fixture: %v", err)
		}
	})

	client := NewClientWithConnectionString(connStr, nil)
	if err := client.Connect(); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(client.Close)

	if err := LoadMonitoredMetadata(ctx, client, connStr); err != nil {
		t.Fatalf("LoadMonitoredMetadata: %v", err)
	}
	md := client.GetMetadataFor(connStr)

	normal, ok := md["ai_wb_zero_col_fixture.normal"]
	if !ok {
		t.Fatal("metadata has no ai_wb_zero_col_fixture.normal")
	}
	if len(normal.Columns) != 2 || normal.Columns[0].ColumnName != "id" ||
		!normal.Columns[0].IsPrimaryKey || normal.Columns[1].ColumnName != "name" {
		t.Errorf("normal = %+v, want columns id (primary key) and name", normal)
	}

	for key, kind := range map[string]string{
		"ai_wb_zero_col_fixture.empty_table":  "TABLE",
		"ai_wb_zero_col_fixture.empty_view":   "VIEW",
		"ai_wb_zero_col_fixture.dropped_cols": "TABLE",
	} {
		rel, ok := md[key]
		if !ok {
			t.Errorf("metadata has no %s", key)
			continue
		}
		if rel.TableType != kind || len(rel.Columns) != 0 {
			t.Errorf("%s = %+v, want a %s with no columns", key, rel, kind)
		}
	}
}
