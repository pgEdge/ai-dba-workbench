/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package resources

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// connectSystemInfoTestDB connects to the TEST_AI_WORKBENCH_SERVER
// database, or skips the test when none is configured.
func connectSystemInfoTestDB(t *testing.T) *pgx.Conn {
	t.Helper()

	if os.Getenv("SKIP_DB_TESTS") != "" {
		t.Skip("Skipping database test (SKIP_DB_TESTS is set)")
	}
	connStr := os.Getenv("TEST_AI_WORKBENCH_SERVER")
	if connStr == "" {
		t.Skip("TEST_AI_WORKBENCH_SERVER not set, skipping database test")
	}
	conn, err := pgx.Connect(context.Background(), connStr)
	if err != nil {
		t.Skipf("Could not connect to test database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func TestScanSystemInfo(t *testing.T) {
	conn := connectSystemInfoTestDB(t)
	ctx := context.Background()

	t.Run("tagged query", func(t *testing.T) {
		rows, err := conn.Query(ctx, systemInfoQuery)
		if err != nil {
			t.Fatalf("query: %v", err)
		}
		defer rows.Close()

		got, err := scanSystemInfo(rows)
		if err != nil {
			t.Fatalf("scanSystemInfo: %v", err)
		}
		info, ok := got.(SystemInfo)
		if !ok {
			t.Fatalf("scanSystemInfo returned %T, want SystemInfo", got)
		}
		if !strings.HasPrefix(info.FullVersion, "PostgreSQL ") ||
			info.VersionNumber == "" || info.Database == "" || info.User == "" {
			t.Errorf("incomplete system information: %+v", info)
		}
	})

	t.Run("no rows", func(t *testing.T) {
		rows, err := conn.Query(ctx, "SELECT 1 WHERE false")
		if err != nil {
			t.Fatalf("query: %v", err)
		}
		defer rows.Close()

		if _, err := scanSystemInfo(rows); err == nil ||
			!strings.Contains(err.Error(), "no system information") {
			t.Errorf("error = %v, want no system information", err)
		}
	})

	t.Run("wrong columns", func(t *testing.T) {
		rows, err := conn.Query(ctx, "SELECT 1")
		if err != nil {
			t.Fatalf("query: %v", err)
		}
		defer rows.Close()

		if _, err := scanSystemInfo(rows); err == nil ||
			!strings.Contains(err.Error(), "failed to scan system info") {
			t.Errorf("error = %v, want a scan failure", err)
		}
	})
}

func TestParseVersionStringCompilerEdgeCases(t *testing.T) {
	tests := []struct {
		name         string
		fullVersion  string
		wantCompiler string
		wantBits     string
	}{
		{
			name:         "no comma after the compiler",
			fullVersion:  "PostgreSQL 17.2 on x86_64-pc-linux-gnu, compiled by clang 18.1",
			wantCompiler: "clang 18.1",
			wantBits:     "Unknown",
		},
		{
			name:         "bit width straight after the comma",
			fullVersion:  "PostgreSQL 17.2 on x86_64-pc-linux-gnu, compiled by gcc 13.2,64-bit",
			wantCompiler: "gcc 13.2",
			wantBits:     "64-bit",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			info := parseVersionString(tt.fullVersion, "17.2", "170002")
			if info.Compiler != tt.wantCompiler {
				t.Errorf("Compiler = %q, want %q", info.Compiler, tt.wantCompiler)
			}
			if info.BitVersion != tt.wantBits {
				t.Errorf("BitVersion = %q, want %q", info.BitVersion, tt.wantBits)
			}
		})
	}
}
