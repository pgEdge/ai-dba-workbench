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
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"
)

// TestLoadMetadataFor_UnknownConnectionHidesConnString checks that the
// not-found error does not echo the connection string, which carries the
// password.
func TestLoadMetadataFor_UnknownConnectionHidesConnString(t *testing.T) {
	c := NewClient(nil)
	err := c.LoadMetadataFor("postgres://app:s3cret@db.example.com/x")
	if err == nil {
		t.Fatal("expected an error for an unknown connection")
	}
	if err.Error() != "connection not found" {
		t.Errorf("err = %q, want %q", err, "connection not found")
	}
	if strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "example") {
		t.Errorf("error %q names the connection string", err)
	}
}

func TestNewClient(t *testing.T) {
	client := NewClient(nil)

	if client == nil {
		t.Fatal("NewClient(nil) returned nil")
	}

	if client.connections == nil {
		t.Error("connections map is nil")
	}

	if len(client.connections) != 0 {
		t.Errorf("connections map should be empty, got %d entries", len(client.connections))
	}
}

func TestGetDefaultConnection(t *testing.T) {
	client := NewClient(nil)

	// Test initial state
	defaultConn := client.GetDefaultConnection()
	if defaultConn != "" {
		t.Errorf("GetDefaultConnection() = %q, want empty string", defaultConn)
	}

	// Test after setting default manually
	client.defaultConnStr = "postgres://localhost/test"
	defaultConn = client.GetDefaultConnection()
	if defaultConn != "postgres://localhost/test" {
		t.Errorf("GetDefaultConnection() = %q, want %q", defaultConn, "postgres://localhost/test")
	}
}

func TestListConnections(t *testing.T) {
	client := NewClient(nil)

	// Test with no connections
	connections := client.ListConnections()
	if len(connections) != 0 {
		t.Errorf("ListConnections() returned %d connections, want 0", len(connections))
	}

	// Add some mock connection info (without actual pools)
	client.connections["postgres://localhost/db1"] = &ConnectionInfo{
		ConnString:     "postgres://localhost/db1",
		Metadata:       make(map[string]TableInfo),
		MetadataLoaded: false,
	}
	client.connections["postgres://localhost/db2"] = &ConnectionInfo{
		ConnString:     "postgres://localhost/db2",
		Metadata:       make(map[string]TableInfo),
		MetadataLoaded: false,
	}

	connections = client.ListConnections()
	if len(connections) != 2 {
		t.Errorf("ListConnections() returned %d connections, want 2", len(connections))
	}

	// Verify both connection strings are in the list
	connMap := make(map[string]bool)
	for _, conn := range connections {
		connMap[conn] = true
	}

	if !connMap["postgres://localhost/db1"] {
		t.Error("ListConnections() missing postgres://localhost/db1")
	}
	if !connMap["postgres://localhost/db2"] {
		t.Error("ListConnections() missing postgres://localhost/db2")
	}
}

func TestGetConnectionInfo(t *testing.T) {
	client := NewClient(nil)

	// Test with non-existent connection
	info, exists := client.GetConnectionInfo("postgres://localhost/nonexistent")
	if exists {
		t.Error("GetConnectionInfo() returned exists=true for non-existent connection")
	}
	if info != nil {
		t.Error("GetConnectionInfo() returned non-nil info for non-existent connection")
	}

	// Add a mock connection
	mockInfo := &ConnectionInfo{
		ConnString:     "postgres://localhost/test",
		Metadata:       make(map[string]TableInfo),
		MetadataLoaded: true,
	}
	client.connections["postgres://localhost/test"] = mockInfo

	// Test with existing connection
	info, exists = client.GetConnectionInfo("postgres://localhost/test")
	if !exists {
		t.Error("GetConnectionInfo() returned exists=false for existing connection")
	}
	if info == nil {
		t.Fatal("GetConnectionInfo() returned nil info for existing connection")
	}
	if info.ConnString != "postgres://localhost/test" {
		t.Errorf("GetConnectionInfo() returned wrong ConnString: got %q, want %q", info.ConnString, "postgres://localhost/test")
	}
	if !info.MetadataLoaded {
		t.Error("GetConnectionInfo() returned MetadataLoaded=false, want true")
	}
}

func TestIsMetadataLoadedFor(t *testing.T) {
	client := NewClient(nil)

	// Test with non-existent connection
	loaded := client.IsMetadataLoadedFor("postgres://localhost/nonexistent")
	if loaded {
		t.Error("IsMetadataLoadedFor() returned true for non-existent connection")
	}

	// Add connection with metadata not loaded
	client.connections["postgres://localhost/test1"] = &ConnectionInfo{
		ConnString:     "postgres://localhost/test1",
		Metadata:       make(map[string]TableInfo),
		MetadataLoaded: false,
	}

	loaded = client.IsMetadataLoadedFor("postgres://localhost/test1")
	if loaded {
		t.Error("IsMetadataLoadedFor() returned true when metadata not loaded")
	}

	// Add connection with metadata loaded
	client.connections["postgres://localhost/test2"] = &ConnectionInfo{
		ConnString:     "postgres://localhost/test2",
		Metadata:       make(map[string]TableInfo),
		MetadataLoaded: true,
	}

	loaded = client.IsMetadataLoadedFor("postgres://localhost/test2")
	if !loaded {
		t.Error("IsMetadataLoadedFor() returned false when metadata is loaded")
	}
}

func TestGetMetadataFor(t *testing.T) {
	client := NewClient(nil)

	// Test with non-existent connection
	metadata := client.GetMetadataFor("postgres://localhost/nonexistent")
	if metadata == nil {
		t.Fatal("GetMetadataFor() returned nil for non-existent connection")
	}
	if len(metadata) != 0 {
		t.Errorf("GetMetadataFor() returned %d entries for non-existent connection, want 0", len(metadata))
	}

	// Add connection with metadata
	mockMetadata := map[string]TableInfo{
		"public.users": {
			SchemaName: "public",
			TableName:  "users",
			TableType:  "TABLE",
			Columns: []ColumnInfo{
				{
					ColumnName: "id",
					DataType:   "integer",
					IsNullable: "NO",
				},
				{
					ColumnName: "name",
					DataType:   "text",
					IsNullable: "YES",
				},
			},
		},
		"public.orders": {
			SchemaName: "public",
			TableName:  "orders",
			TableType:  "TABLE",
			Columns: []ColumnInfo{
				{
					ColumnName: "id",
					DataType:   "integer",
					IsNullable: "NO",
				},
			},
		},
	}

	client.connections["postgres://localhost/test"] = &ConnectionInfo{
		ConnString:     "postgres://localhost/test",
		Metadata:       mockMetadata,
		MetadataLoaded: true,
	}

	metadata = client.GetMetadataFor("postgres://localhost/test")
	if len(metadata) != 2 {
		t.Errorf("GetMetadataFor() returned %d entries, want 2", len(metadata))
	}

	// Verify it's a copy (modifications shouldn't affect original)
	metadata["public.newTable"] = TableInfo{
		SchemaName: "public",
		TableName:  "newTable",
	}

	originalMetadata := client.GetMetadataFor("postgres://localhost/test")
	if len(originalMetadata) != 2 {
		t.Error("GetMetadataFor() returned a reference instead of a copy")
	}
}

func TestGetPoolFor(t *testing.T) {
	client := NewClient(nil)

	// Test with non-existent connection
	pool := client.GetPoolFor("postgres://localhost/nonexistent")
	if pool != nil {
		t.Error("GetPoolFor() returned non-nil pool for non-existent connection")
	}

	// Test with existing connection but nil pool
	client.connections["postgres://localhost/test"] = &ConnectionInfo{
		ConnString: "postgres://localhost/test",
		Pool:       nil,
	}

	pool = client.GetPoolFor("postgres://localhost/test")
	if pool != nil {
		t.Error("GetPoolFor() returned non-nil pool when Pool is nil")
	}
}

func TestClose(t *testing.T) {
	client := NewClient(nil)

	// Add some mock connections (without actual pools that need closing)
	client.connections["postgres://localhost/db1"] = &ConnectionInfo{
		ConnString: "postgres://localhost/db1",
		Pool:       nil,
	}
	client.connections["postgres://localhost/db2"] = &ConnectionInfo{
		ConnString: "postgres://localhost/db2",
		Pool:       nil,
	}

	// Close should clear all connections
	client.Close()

	if len(client.connections) != 0 {
		t.Errorf("After Close(), connections map has %d entries, want 0", len(client.connections))
	}
}

func TestVectorColumnInfo(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		typeName sql.NullString
		dataType string
		isVector bool
		dims     int
	}{
		{"not vector", sql.NullString{String: "int4", Valid: true}, "integer", false, 0},
		{"null type name", sql.NullString{}, "vector(3)", false, 0},
		{"vector with dimensions", sql.NullString{String: "vector", Valid: true}, "vector(1536)", true, 1536},
		{"vector without dimensions", sql.NullString{String: "vector", Valid: true}, "vector", true, 0},
		{"dimensions overflow int", sql.NullString{String: "vector", Valid: true}, "vector(99999999999999999999)", true, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			isVector, dims := vectorColumnInfo(tt.typeName, tt.dataType)
			if isVector != tt.isVector || dims != tt.dims {
				t.Errorf("vectorColumnInfo(%v, %q) = (%v, %d), want (%v, %d)",
					tt.typeName, tt.dataType, isVector, dims, tt.isVector, tt.dims)
			}
		})
	}
}

func TestMetadataLoadFailedReturnsErr(t *testing.T) {
	t.Parallel()
	want := errors.New("boom")
	if got := metadataLoadFailed("postgres://u@192.0.2.1/x", time.Now(), want); got != want {
		t.Errorf("metadataLoadFailed returned %v, want %v", got, want)
	}
}

// TestAddMetadataRow checks that a row with NULL column fields, as the
// metadata query returns for a relation with no columns, lists the
// relation without a column, and that column rows accumulate.
func TestAddMetadataRow(t *testing.T) {
	md := make(map[string]TableInfo)

	if addMetadataRow(md, metadataRow{schemaName: "s", tableName: "empty", tableType: "TABLE"}) {
		t.Error("NULL column row: reported a column")
	}
	if e, ok := md["s.empty"]; !ok || e.TableType != "TABLE" || e.Columns == nil || len(e.Columns) != 0 {
		t.Errorf("s.empty = %+v, %v; want a TABLE with an empty column list", e, ok)
	}

	vec := metadataRow{
		schemaName:   "s",
		tableName:    "t",
		tableType:    "TABLE",
		tableDesc:    "d",
		columnName:   sql.NullString{String: "embedding", Valid: true},
		dataType:     sql.NullString{String: "vector(3)", Valid: true},
		isNullable:   sql.NullString{String: "YES", Valid: true},
		typeName:     sql.NullString{String: "vector", Valid: true},
		isPrimaryKey: true,
	}
	if !addMetadataRow(md, vec) {
		t.Error("column row: reported no column")
	}
	idRow := metadataRow{
		schemaName: "s",
		tableName:  "t",
		tableType:  "TABLE",
		columnName: sql.NullString{String: "id", Valid: true},
		dataType:   sql.NullString{String: "integer", Valid: true},
	}
	if !addMetadataRow(md, idRow) {
		t.Error("second column row: reported no column")
	}

	tbl := md["s.t"]
	if tbl.Description != "d" || len(tbl.Columns) != 2 {
		t.Fatalf("s.t = %+v, want description d and two columns", tbl)
	}
	if c := tbl.Columns[0]; c.ColumnName != "embedding" || !c.IsVectorColumn || c.VectorDimensions != 3 || !c.IsPrimaryKey {
		t.Errorf("first column = %+v", c)
	}
	if c := tbl.Columns[1]; c.ColumnName != "id" || c.DataType != "integer" || c.IsVectorColumn {
		t.Errorf("second column = %+v", c)
	}
}
