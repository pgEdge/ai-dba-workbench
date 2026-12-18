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

	"github.com/jackc/pgx/v5/pgxpool"
)

// The v33 migration seeds the three TLS post-quantum built-in alert
// rules of GitHub issue #950. These tests cover the fresh-install path,
// the upgrade path over an installation that already carries an
// operator-edited rule of one of those names, and the migration's error
// path.

// v33Rules maps each seeded rule to the alerter metric it reads, a
// phrase its description must contain, and whether it is enabled by
// default.
var v33Rules = []struct {
	name, metric, phrase string
	enabled              bool
}{
	{"tls_hybrid_key_exchange_missing", "pg_settings.tls_hybrid_kex_missing",
		"X25519MLKEM768", true},
	{"tls_min_protocol_below_1_3", "pg_settings.tls_min_protocol_below_13",
		"TLSv1.3", true},
	{"tls_hybrid_key_exchange_needs_upgrade", "pg_settings.tls_hybrid_kex_needs_upgrade",
		"upgrade to PostgreSQL 18", false},
}

// migrationV33 returns the registered version 33 migration.
func migrationV33(t *testing.T) Migration {
	t.Helper()
	for _, m := range NewSchemaManager().migrations {
		if m.Version == 33 {
			return m
		}
	}
	t.Fatal("migration version 33 is not registered")
	return Migration{}
}

// readSeededRule reads the named alert_rules row with the columns the
// seed sets, failing the test when it is absent.
func readSeededRule(t *testing.T, pool *pgxpool.Pool, name string) v16Rule {
	t.Helper()

	var got v16Rule
	err := pool.QueryRow(context.Background(), probeUnavailableRuleSelectSQL,
		name).Scan(&got.description, &got.category, &got.metricName,
		&got.unit, &got.operator, &got.threshold, &got.severity, &got.enabled,
		&got.extension, &got.builtIn)
	if err != nil {
		t.Fatalf("alert_rules row for %s missing: %v", name, err)
	}
	return got
}

// TestMigrationV33_Registered verifies the migration is wired into the
// schema manager and will be reached by an upgrade.
func TestMigrationV33_Registered(t *testing.T) {
	sm := NewSchemaManager()
	if got := sm.LatestVersion(); got < 33 {
		t.Errorf("LatestVersion() = %d, want at least 33", got)
	}
	if desc := migrationV33(t).Description; desc == "" {
		t.Error("migration 33 has an empty description")
	}
}

// TestMigrationV33_SeedsTLSRules verifies that a freshly migrated
// datastore carries each rule with the values the alerter depends on:
// the flag metric it reads, and an operator and threshold under which a
// flag of 1 violates and 0 does not.
func TestMigrationV33_SeedsTLSRules(t *testing.T) {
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

	for _, want := range v33Rules {
		got := readSeededRule(t, pool, want.name)
		if got.category != "connections" {
			t.Errorf("%s: category = %q, want connections", want.name, got.category)
		}
		if got.metricName != want.metric {
			t.Errorf("%s: metric_name = %q, want %q", want.name, got.metricName, want.metric)
		}
		if got.unit != nil {
			t.Errorf("%s: metric_unit = %q, want NULL", want.name, *got.unit)
		}
		if got.operator != "==" || got.threshold != 1 {
			t.Errorf("%s: condition = %s %v, want == 1", want.name, got.operator, got.threshold)
		}
		if got.severity != "info" {
			t.Errorf("%s: default_severity = %q, want info", want.name, got.severity)
		}
		if got.enabled != want.enabled {
			t.Errorf("%s: default_enabled = %v, want %v", want.name, got.enabled, want.enabled)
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

// TestMigrationV33_PreservesOperatorEdits replays the migration over an
// installation that already carries a rule with operator edits, the way
// an interrupted upgrade would, and checks the edits survive and no rule
// is duplicated.
func TestMigrationV33_PreservesOperatorEdits(t *testing.T) {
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
		WHERE name = 'tls_min_protocol_below_1_3';

		DELETE FROM schema_version WHERE version >= 33;
	`); err != nil {
		t.Fatalf("rewind to a pre-v33 state: %v", err)
	}

	if err := sm.Migrate(conn); err != nil {
		t.Fatalf("re-apply migrate: %v", err)
	}

	got := readSeededRule(t, pool, "tls_min_protocol_below_1_3")
	if got.severity != "warning" {
		t.Errorf("default_severity = %q, want the operator's warning", got.severity)
	}
	if got.enabled {
		t.Error("default_enabled = true, want the operator's false")
	}

	for _, rule := range v33Rules {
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

// TestMigrationV33_ReportsStatementFailure drives the migration's error
// path by renaming the table it seeds into, inside a transaction that is
// rolled back afterwards.
func TestMigrationV33_ReportsStatementFailure(t *testing.T) {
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

	err = migrationV33(t).Up(tx)
	if err == nil {
		t.Fatal("migration 33 succeeded without an alert_rules table")
	}
	if !strings.Contains(err.Error(), "TLS post-quantum alert rules") {
		t.Errorf("migration 33 error = %q, want it to name the failure", err.Error())
	}
}
