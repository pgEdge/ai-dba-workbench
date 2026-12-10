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
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Migration 35 replaces any pgx error text an earlier collector stored in
// connections.connection_error, and the alerter copied into connection
// alerts, with StoredConnectionError.

// migrationV35 returns the registered version 35 migration.
func migrationV35(t *testing.T) Migration {
	t.Helper()
	for _, m := range NewSchemaManager().migrations {
		if m.Version == 35 {
			return m
		}
	}
	t.Fatal("migration version 35 is not registered")
	return Migration{}
}

// TestMigrationV35_Registered verifies the migration is wired into the
// schema manager with a description.
func TestMigrationV35_Registered(t *testing.T) {
	if got := NewSchemaManager().LatestVersion(); got < 35 {
		t.Errorf("LatestVersion() = %d, want at least 35", got)
	}
	if desc := migrationV35(t).Description; desc == "" {
		t.Error("migration 35 has an empty description")
	}
}

// TestMigrationV35_ReplacesStoredErrors seeds a connection holding raw
// pgx error text, one already holding the generic message and a healthy
// one, plus connection alerts of every status and a threshold alert, then
// runs the migration twice: only the raw text is replaced, the healthy
// connection keeps its NULL, no updated_at changes, every connection
// alert loses its cached analysis, the threshold alert is untouched, and
// the second run changes nothing.
func TestMigrationV35_ReplacesStoredErrors(t *testing.T) {
	tx, cleanup := beginV23Tx(t)
	defer cleanup()
	if tx == nil {
		return
	}
	ctx := context.Background()

	seed := func(name string, connErr *string) int {
		t.Helper()
		var id int
		if err := tx.QueryRow(ctx, `
			INSERT INTO connections (name, host, port, database_name, username,
			                         owner_username, connection_error, updated_at)
			VALUES ($1, 'db.example.com', 5432, 'postgres', 'postgres', 'tester', $2,
			        TIMESTAMPTZ '2026-01-01 00:00:00+00')
			RETURNING id`, name, connErr).Scan(&id); err != nil {
			t.Fatalf("failed to seed connection %s: %v", name, err)
		}
		return id
	}
	raw := "connection error: failed to connect to `user=postgres database=postgres`: " +
		"192.0.2.10:5432 (db.example.com): dial error: dial tcp 192.0.2.10:5432: connect: connection refused"
	generic := StoredConnectionError
	rawID := seed("v35-raw", &raw)
	genericID := seed("v35-generic", &generic)
	healthyID := seed("v35-healthy", nil)

	// Connection alerts of every status keep the text the alerter copied
	// from connection_error, and may hold an AI analysis generated from
	// it; another type of alert must be left alone.
	analysis := "The server at 192.0.2.10:5432 refused the connection."
	seedAlert := func(alertType, status, description string, aiAnalysis *string) int64 {
		t.Helper()
		var id int64
		if err := tx.QueryRow(ctx, `
			INSERT INTO alerts (alert_type, connection_id, severity, title, description,
			                    status, ai_analysis, ai_analysis_metric_value)
			VALUES ($1, $2, 'critical', 'Connection error: v35', $3, $4, $5,
			        CASE WHEN $5::text IS NULL THEN NULL ELSE 1.0 END)
			RETURNING id`, alertType, rawID, description, status, aiAnalysis).Scan(&id); err != nil {
			t.Fatalf("failed to seed %s %s alert: %v", status, alertType, err)
		}
		return id
	}
	type alertWant struct {
		id          int64
		description string
		analysis    sql.NullString
	}
	alertWants := []alertWant{
		{seedAlert("connection", "active", raw, nil), StoredConnectionError, sql.NullString{}},
		{seedAlert("connection", "acknowledged", raw, &analysis), StoredConnectionError, sql.NullString{}},
		{seedAlert("connection", "cleared", raw, &analysis), StoredConnectionError, sql.NullString{}},
		{seedAlert("connection", "cleared", generic, nil), StoredConnectionError, sql.NullString{}},
		{seedAlert("threshold", "cleared", raw, &analysis), raw, sql.NullString{String: analysis, Valid: true}},
	}

	for run := 1; run <= 2; run++ {
		if err := migrationV35(t).Up(tx); err != nil {
			t.Fatalf("migration 35 run %d failed: %v", run, err)
		}
		for _, tc := range []struct {
			id   int
			want sql.NullString
		}{
			{rawID, sql.NullString{String: StoredConnectionError, Valid: true}},
			{genericID, sql.NullString{String: StoredConnectionError, Valid: true}},
			{healthyID, sql.NullString{}},
		} {
			got, updatedAt := connectionErrorOf(t, tx, tc.id)
			if got != tc.want {
				t.Errorf("run %d: connection %d connection_error = %+v, want %+v", run, tc.id, got, tc.want)
			}
			if want := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC); !updatedAt.Equal(want) {
				t.Errorf("run %d: connection %d updated_at changed to %v", run, tc.id, updatedAt)
			}
		}
		for _, want := range alertWants {
			var description string
			var gotAnalysis sql.NullString
			var metricValue sql.NullFloat64
			if err := tx.QueryRow(ctx, `
				SELECT description, ai_analysis, ai_analysis_metric_value
				FROM alerts WHERE id = $1`, want.id).Scan(&description, &gotAnalysis, &metricValue); err != nil {
				t.Fatalf("failed to read alert %d: %v", want.id, err)
			}
			if description != want.description {
				t.Errorf("run %d: alert %d description = %q, want %q", run, want.id, description, want.description)
			}
			if gotAnalysis != want.analysis || metricValue.Valid != want.analysis.Valid {
				t.Errorf("run %d: alert %d analysis = %+v (metric value %+v), want %+v",
					run, want.id, gotAnalysis, metricValue, want.analysis)
			}
		}
	}

	var comment string
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(col_description('connections'::regclass,
		    (SELECT attnum FROM pg_attribute
		     WHERE attrelid = 'connections'::regclass AND attname = 'connection_error')), '')`).Scan(&comment); err != nil {
		t.Fatalf("failed to read the column comment: %v", err)
	}
	if !strings.Contains(comment, "collector log") {
		t.Errorf("connection_error comment = %q, want it to point at the collector log", comment)
	}
}

// TestMigrationV35_ReportsFailures drives both error paths: a missing
// column fails the COMMENT, and a trigger that refuses updates fails the
// UPDATE that follows it.
func TestMigrationV35_ReportsFailures(t *testing.T) {
	tests := []struct {
		name  string
		setup string
		want  string
	}{
		{
			name:  "comment",
			setup: `ALTER TABLE connections RENAME COLUMN connection_error TO connection_error_moved`,
			want:  "failed to comment on connections.connection_error",
		},
		{
			name: "update",
			setup: `
				CREATE FUNCTION v35_refuse() RETURNS trigger LANGUAGE plpgsql AS
				    $$BEGIN RAISE EXCEPTION 'refused'; END$$;
				CREATE TRIGGER v35_refuse BEFORE UPDATE ON connections
				    FOR EACH ROW EXECUTE FUNCTION v35_refuse();
				INSERT INTO connections (name, host, port, database_name, username,
				                         owner_username, connection_error)
				VALUES ('v35-fail', 'db.example.com', 5432, 'postgres', 'postgres',
				        'tester', 'raw text')`,
			want: "failed to replace stored connection errors",
		},
		{
			name: "alerts",
			setup: `
				CREATE FUNCTION v35_refuse() RETURNS trigger LANGUAGE plpgsql AS
				    $$BEGIN RAISE EXCEPTION 'refused'; END$$;
				CREATE TRIGGER v35_refuse BEFORE UPDATE ON alerts
				    FOR EACH ROW EXECUTE FUNCTION v35_refuse();
				INSERT INTO connections (name, host, port, database_name, username,
				                         owner_username)
				VALUES ('v35-fail', 'db.example.com', 5432, 'postgres', 'postgres',
				        'tester');
				INSERT INTO alerts (alert_type, connection_id, severity, title,
				                    description, status)
				SELECT 'connection', id, 'critical', 'Connection error: v35',
				       'raw text', 'cleared'
				FROM connections WHERE name = 'v35-fail'`,
			want: "failed to replace connection alert descriptions",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tx, cleanup := beginV23Tx(t)
			defer cleanup()
			if tx == nil {
				return
			}
			if _, err := tx.Exec(context.Background(), tc.setup); err != nil {
				t.Fatalf("setup failed: %v", err)
			}
			err := migrationV35(t).Up(tx)
			if err == nil {
				t.Fatal("migration 35 succeeded, want an error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("migration 35 error = %q, want it to contain %q", err.Error(), tc.want)
			}
		})
	}
}

// connectionErrorOf reads connection_error and updated_at for one row.
func connectionErrorOf(t *testing.T, tx pgx.Tx, id int) (sql.NullString, time.Time) {
	t.Helper()
	var v sql.NullString
	var updatedAt time.Time
	if err := tx.QueryRow(context.Background(),
		`SELECT connection_error, updated_at FROM connections WHERE id = $1`, id).Scan(&v, &updatedAt); err != nil {
		t.Fatalf("failed to read connection %d: %v", id, err)
	}
	return v, updatedAt
}
