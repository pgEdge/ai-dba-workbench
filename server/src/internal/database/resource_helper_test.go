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
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestExecuteResourceQuery(t *testing.T) {
	t.Run("database not ready", func(t *testing.T) {
		client := NewClient(nil)
		// Don't add any connections - database is not ready

		query := "SELECT * FROM test"
		processor := func(rows pgx.Rows) (any, error) {
			return nil, nil
		}

		content, err := ExecuteResourceQuery(context.Background(), client, "test://uri", query, processor)

		// NewResourceError returns nil error, but includes error message in content
		if err != nil {
			t.Errorf("Expected nil error, got: %v", err)
		}
		if !strings.Contains(content.URI, "test://uri") {
			t.Errorf("Expected URI to be set, got: %s", content.URI)
		}
		if len(content.Contents) == 0 {
			t.Fatal("Expected content in response")
		}
		text := content.Contents[0].Text
		if !strings.Contains(text, "Database not ready") {
			t.Errorf("Expected database not ready message, got: %s", text)
		}
	})

	t.Run("no pool", func(t *testing.T) {
		client := NewTestClient("postgres://test", map[string]TableInfo{})
		_, err := ExecuteResourceQuery(context.Background(), client, "test://uri", "SELECT 1", nil)
		if err == nil || !strings.Contains(err.Error(), "no connection pool") {
			t.Errorf("err = %v, want the missing pool", err)
		}
	})
}

// TestExecuteResourceQuery_Database runs ExecuteResourceQuery against
// the TEST_AI_WORKBENCH_SERVER instance, covering each return after the
// query has been sent.
func TestExecuteResourceQuery_Database(t *testing.T) {
	pool := newListDatabasesTestPool(t)
	client := NewTestClient("postgres://test", map[string]TableInfo{})
	client.connections["postgres://test"].Pool = pool

	// collect reads every row's first column, returning extra as the
	// result when it is set, so that a case can hand back a value JSON
	// cannot encode.
	collect := func(extra any) RowProcessor {
		return func(rows pgx.Rows) (any, error) {
			var values []int
			for rows.Next() {
				var v int
				if err := rows.Scan(&v); err != nil {
					return nil, err
				}
				values = append(values, v)
			}
			if extra != nil {
				return extra, nil
			}
			return map[string]any{"values": values}, nil
		}
	}
	processorErr := errors.New("processor failed")

	for _, tc := range []struct {
		name      string
		query     string
		processor RowProcessor
		wantText  string
		wantErr   string
	}{
		{"success", "SELECT g FROM generate_series(1, 2) g", collect(nil), `"values": [`, ""},
		{"processor error", "SELECT 1", func(pgx.Rows) (any, error) { return nil, processorErr }, "", "failed to process rows: processor failed"},
		{"statement error", "SELECT * FROM resource_helper_no_such_table", collect(nil), "", "failed to query"},
		{"row error", "SELECT 1 / (g - 2) FROM generate_series(1, 3) g", collect(nil), "", "error iterating rows"},
		{"unencodable result", "SELECT 1", collect(make(chan int)), "", "failed to marshal JSON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			content, err := ExecuteResourceQuery(context.Background(), client, "test://uri", tc.query, tc.processor)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want one containing %q", err, tc.wantErr)
				}
				if tc.name == "processor error" && !errors.Is(err, processorErr) {
					t.Errorf("err = %v does not wrap the processor's error", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ExecuteResourceQuery: %v", err)
			}
			if len(content.Contents) != 1 || content.MimeType != "application/json" ||
				!strings.Contains(content.Contents[0].Text, tc.wantText) {
				t.Errorf("content = %+v, want JSON containing %q", content, tc.wantText)
			}
		})
	}
}

func TestRowProcessor(t *testing.T) {
	t.Run("processor function signature", func(t *testing.T) {
		// Verify the RowProcessor type signature is correct
		processor := RowProcessor(func(rows pgx.Rows) (any, error) {
			return map[string]string{"test": "value"}, nil
		})

		if processor == nil {
			t.Error("Processor should not be nil")
		}
	})

	t.Run("processor can return various types", func(t *testing.T) {
		// Test that processor can return different types
		processors := []RowProcessor{
			func(rows pgx.Rows) (any, error) {
				return []map[string]any{{"key": "value"}}, nil
			},
			func(rows pgx.Rows) (any, error) {
				return map[string]any{"count": 42}, nil
			},
			func(rows pgx.Rows) (any, error) {
				return "string result", nil
			},
		}

		for i, proc := range processors {
			result, err := proc(nil)
			if err != nil {
				t.Errorf("Processor %d returned error: %v", i, err)
			}
			if result == nil {
				t.Errorf("Processor %d returned nil result", i)
			}
		}
	})

	t.Run("processor can return errors", func(t *testing.T) {
		processor := func(rows pgx.Rows) (any, error) {
			return nil, errors.New("test error")
		}

		result, err := processor(nil)
		if err == nil {
			t.Error("Expected error from processor")
		}
		if !strings.Contains(err.Error(), "test error") {
			t.Errorf("Expected 'test error', got: %v", err)
		}
		if result != nil {
			t.Error("Expected nil result when error occurs")
		}
	})
}

// Mock tests for resource patterns
func TestResourcePatterns(t *testing.T) {
	t.Run("single row result pattern", func(t *testing.T) {
		// Test pattern used by pg_stat_bgwriter (single row)
		processor := func(rows pgx.Rows) (any, error) {
			// Simulates single-row query like pg_stat_bgwriter
			data := map[string]any{
				"checkpoints_timed": 100,
				"checkpoints_req":   10,
			}
			return data, nil
		}

		result, err := processor(nil)
		if err != nil {
			t.Fatalf("Processor returned error: %v", err)
		}

		resultMap, ok := result.(map[string]any)
		if !ok {
			t.Fatal("Expected map[string]any result")
		}

		if resultMap["checkpoints_timed"] != 100 {
			t.Error("Expected checkpoints_timed to be 100")
		}
	})

	t.Run("multi row result pattern", func(t *testing.T) {
		// Test pattern used by most resources (multiple rows)
		processor := func(rows pgx.Rows) (any, error) {
			// Simulates multi-row query like pg_stat_activity
			activities := []map[string]any{
				{"pid": 123, "state": "active"},
				{"pid": 456, "state": "idle"},
			}
			return map[string]any{
				"activity_count": len(activities),
				"activities":     activities,
			}, nil
		}

		result, err := processor(nil)
		if err != nil {
			t.Fatalf("Processor returned error: %v", err)
		}

		resultMap, ok := result.(map[string]any)
		if !ok {
			t.Fatal("Expected map[string]any result")
		}

		if resultMap["activity_count"] != 2 {
			t.Error("Expected activity_count to be 2")
		}
	})

	t.Run("version checking pattern", func(t *testing.T) {
		// Test pattern used by pg_stat_wal (version-dependent queries)
		checkVersion := func(versionNum int) bool {
			return versionNum >= 140000 // PostgreSQL 14+
		}

		if !checkVersion(150000) {
			t.Error("PostgreSQL 15 should pass version check for 14+")
		}
		if checkVersion(130000) {
			t.Error("PostgreSQL 13 should fail version check for 14+")
		}
	})

	t.Run("enum parsing pattern", func(t *testing.T) {
		// Test pattern used by pg_settings (parsing PostgreSQL arrays)
		enumValsArray := []any{"on", "off", "auto"}
		var enumValues []string

		for _, v := range enumValsArray {
			if str, ok := v.(string); ok {
				enumValues = append(enumValues, str)
			}
		}

		if len(enumValues) != 3 {
			t.Errorf("Expected 3 enum values, got %d", len(enumValues))
		}
		if enumValues[0] != "on" || enumValues[1] != "off" || enumValues[2] != "auto" {
			t.Errorf("Enum values not parsed correctly: %v", enumValues)
		}
	})
}

// Integration-style tests for resource helper framework
func TestResourceHelperIntegration(t *testing.T) {
	t.Run("helper provides consistent error messages", func(t *testing.T) {
		client := NewClient(nil)

		query := "SELECT 1"
		processor := func(rows pgx.Rows) (any, error) {
			return nil, nil
		}

		content, err := ExecuteResourceQuery(context.Background(), client, "test://resource", query, processor)

		// NewResourceError returns nil for error parameter
		if err != nil {
			t.Errorf("Expected nil error, got: %v", err)
		}
		if content.URI != "test://resource" {
			t.Errorf("Expected URI 'test://resource', got: %s", content.URI)
		}
		// Verify error message is in content
		if len(content.Contents) == 0 {
			t.Fatal("Expected content with error message")
		}
		if !strings.Contains(content.Contents[0].Text, "Database not ready") {
			t.Errorf("Expected error message in content, got: %s", content.Contents[0].Text)
		}
	})

	t.Run("helper handles nil processor", func(t *testing.T) {
		client := NewTestClient("postgres://test", make(map[string]TableInfo))

		query := "SELECT 1"

		// Test that calling with nil processor doesn't panic
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("ExecuteResourceQuery panicked with nil processor: %v", r)
			}
		}()

		// This will fail at the metadata check, which is fine for this test
		_, _ = ExecuteResourceQuery(context.Background(), client, "test://resource", query, nil)
	})
}

// Test helper for creating mock connection info
func createMockConnInfo(loaded bool, pool *pgxpool.Pool) *ConnectionInfo {
	return &ConnectionInfo{
		ConnString:     "postgres://test",
		Pool:           pool,
		Metadata:       make(map[string]TableInfo),
		MetadataLoaded: loaded,
	}
}

func TestConnectionInfo(t *testing.T) {
	t.Run("connection info structure", func(t *testing.T) {
		info := createMockConnInfo(true, nil)

		if info.ConnString != "postgres://test" {
			t.Errorf("Expected ConnString 'postgres://test', got: %s", info.ConnString)
		}
		if !info.MetadataLoaded {
			t.Error("Expected MetadataLoaded to be true")
		}
		if info.Metadata == nil {
			t.Error("Expected Metadata to be initialized")
		}
	})
}
