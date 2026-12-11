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
	"strings"
	"testing"
)

// The v34 migration seeds the two observed session encryption built-in
// alert rules of GitHub issue #985. These tests cover the fresh-install
// path, the upgrade path over an installation that already carries an
// operator-edited rule of one of those names, and the migration's error
// path.

// v34Rules maps each seeded rule to the alerter metric it reads and a
// phrase its description must contain.
var v34Rules = []struct{ name, metric, phrase string }{
	{"tls_sessions_below_1_3", "pg_stat_connection_security.tls_below_13_count",
		"TLS 1.3 session cannot be confirmed as hybrid"},
	{"unencrypted_network_sessions", "pg_stat_connection_security.unencrypted_network_count",
		"neither SSL nor GSSAPI"},
}

// migrationV34 returns the registered version 34 migration.
func migrationV34(t *testing.T) Migration {
	t.Helper()
	for _, m := range NewSchemaManager().migrations {
		if m.Version == 34 {
			return m
		}
	}
	t.Fatal("migration version 34 is not registered")
	return Migration{}
}

// TestMigrationV34_Registered verifies the migration is wired into the
// schema manager and will be reached by an upgrade.
func TestMigrationV34_Registered(t *testing.T) {
	sm := NewSchemaManager()
	if got := sm.LatestVersion(); got < 34 {
		t.Errorf("LatestVersion() = %d, want at least 34", got)
	}
	if desc := migrationV34(t).Description; desc == "" {
		t.Error("migration 34 has an empty description")
	}
}

// TestMigrationV34_SeedsSessionRules verifies that a freshly migrated
// datastore carries each rule with the values the alerter depends on:
// the session count it reads, and "> 0", under which any offending
// session violates and a clean server's 0 does not.
func TestMigrationV34_SeedsSessionRules(t *testing.T) {
	pool, conn := getTestConnection(t)
	if pool == nil {
		return
	}
	defer pool.Close()
	defer conn.Release()

	cleanupTestSchema(t, pool)
	defer cleanupTestSchema(t, pool)

	if err := NewSchemaManager().Migrate(conn); err != nil {
		t.Fatalf("Failed to migrate: %v", err)
	}

	for _, want := range v34Rules {
		got := readSeededRule(t, pool, want.name)
		if got.category != "connections" {
			t.Errorf("%s: category = %q, want connections", want.name, got.category)
		}
		if got.metricName != want.metric {
			t.Errorf("%s: metric_name = %q, want %q", want.name, got.metricName, want.metric)
		}
		if got.unit == nil || *got.unit != "sessions" {
			t.Errorf("%s: metric_unit = %v, want sessions", want.name, got.unit)
		}
		if got.operator != ">" || got.threshold != 0 {
			t.Errorf("%s: condition = %s %v, want > 0", want.name, got.operator, got.threshold)
		}
		if got.severity != "info" {
			t.Errorf("%s: default_severity = %q, want info", want.name, got.severity)
		}
		if !got.enabled {
			t.Errorf("%s: default_enabled = false, want true", want.name)
		}
		if got.extension != nil {
			t.Errorf("%s: required_extension = %q, want NULL", want.name, *got.extension)
		}
		if !got.builtIn {
			t.Errorf("%s: is_built_in = false, want true", want.name)
		}
		if !strings.Contains(got.description, want.phrase) {
			t.Errorf("%s: description = %q, want it to mention %q",
				want.name, got.description, want.phrase)
		}
	}
}

// TestMigrationV34_PreservesOperatorEdits replays the migration over an
// installation that already carries a rule with operator edits, the way
// an interrupted upgrade would, and checks the edits survive and no rule
// is duplicated.
func TestMigrationV34_PreservesOperatorEdits(t *testing.T) {
	ctx := context.Background()
	pool, conn := getTestConnection(t)
	if pool == nil {
		return
	}
	defer pool.Close()
	defer conn.Release()

	cleanupTestSchema(t, pool)
	defer cleanupTestSchema(t, pool)

	sm := NewSchemaManager()
	if err := sm.Migrate(conn); err != nil {
		t.Fatalf("baseline migrate: %v", err)
	}

	if _, err := pool.Exec(ctx, `
		UPDATE alert_rules
		SET default_severity = 'warning',
		    default_enabled = FALSE
		WHERE name = 'unencrypted_network_sessions';

		DELETE FROM schema_version WHERE version >= 34;
	`); err != nil {
		t.Fatalf("rewind to a pre-v34 state: %v", err)
	}

	if err := sm.Migrate(conn); err != nil {
		t.Fatalf("re-apply migrate: %v", err)
	}

	got := readSeededRule(t, pool, "unencrypted_network_sessions")
	if got.severity != "warning" {
		t.Errorf("default_severity = %q, want the operator's warning", got.severity)
	}
	if got.enabled {
		t.Error("default_enabled = true, want the operator's false")
	}

	for _, rule := range v34Rules {
		var count int
		if err := pool.QueryRow(ctx,
			`SELECT COUNT(*) FROM alert_rules WHERE name = $1`,
			rule.name).Scan(&count); err != nil {
			t.Fatalf("count %s rules: %v", rule.name, err)
		}
		if count != 1 {
			t.Errorf("%s rows = %d, want 1", rule.name, count)
		}
	}
}

// TestMigrationV34_ReportsStatementFailure drives the migration's error
// path by renaming the table it seeds into, inside a transaction that is
// rolled back afterwards.
func TestMigrationV34_ReportsStatementFailure(t *testing.T) {
	ctx := context.Background()
	pool, conn := getTestConnection(t)
	if pool == nil {
		return
	}
	defer pool.Close()
	defer conn.Release()

	cleanupTestSchema(t, pool)
	defer cleanupTestSchema(t, pool)

	if err := NewSchemaManager().Migrate(conn); err != nil {
		t.Fatalf("Failed to migrate: %v", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("failed to begin transaction: %v", err)
	}
	defer func() {
		if err := tx.Rollback(ctx); err != nil {
			t.Logf("rollback failed: %v", err)
		}
	}()

	if _, err := tx.Exec(ctx,
		`ALTER TABLE alert_rules RENAME TO alert_rules_hidden`); err != nil {
		t.Fatalf("failed to hide alert_rules: %v", err)
	}

	err = migrationV34(t).Up(tx)
	if err == nil {
		t.Fatal("migration 34 succeeded without an alert_rules table")
	}
	if !strings.Contains(err.Error(), "observed session encryption alert rules") {
		t.Errorf("migration 34 error = %q, want it to name the failure", err.Error())
	}
}
