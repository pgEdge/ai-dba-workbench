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
)

// TestMigrationV36_AddsColumnOnUpgrade checks the column on a fresh
// datastore, then rewinds to the version 35 shape with a partition
// attached and migrates twice more: the first adds the column to parent
// and partition, and the second finds it already there.
func TestMigrationV36_AddsColumnOnUpgrade(t *testing.T) {
	ctx := context.Background()
	pool, conn := getTestConnection(t)
	if pool == nil {
		return
	}
	defer pool.Close()
	defer conn.Release()

	cleanupTestSchema(t, pool)
	defer cleanupTestSchema(t, pool)

	migrate := func(stage string) {
		t.Helper()
		if err := NewSchemaManager().Migrate(conn); err != nil {
			t.Fatalf("%s: migrate: %v", stage, err)
		}
		var comment *string
		if err := pool.QueryRow(ctx, `
			SELECT col_description(attrelid, attnum)
			FROM pg_attribute
			WHERE attrelid = 'metrics.pg_stat_subscription'::regclass
			  AND attname = 'sync_seq_error_count'
			  AND NOT attisdropped`).Scan(&comment); err != nil {
			t.Fatalf("%s: read column comment: %v", stage, err)
		}
		if comment == nil || *comment == "" {
			t.Errorf("%s: sync_seq_error_count has no comment", stage)
		}
	}
	requireBigint := func(stage, table string) {
		t.Helper()
		got, ok := columnType(ctx, t, pool, "metrics", table, "sync_seq_error_count")
		if !ok || got != "bigint" {
			t.Errorf("%s: %s.sync_seq_error_count type = %q (present %v), want bigint",
				stage, table, got, ok)
		}
	}

	migrate("fresh install")
	requireBigint("fresh install", "pg_stat_subscription")

	const partition = "pg_stat_subscription_20260914"
	if _, err := pool.Exec(ctx, `
		ALTER TABLE metrics.pg_stat_subscription DROP COLUMN sync_seq_error_count;
		DELETE FROM schema_version WHERE version >= 36;
		CREATE TABLE metrics.pg_stat_subscription_20260914
			PARTITION OF metrics.pg_stat_subscription
			FOR VALUES FROM ('2026-09-14') TO ('2026-09-21')`); err != nil {
		t.Fatalf("rewind to version 35: %v", err)
	}
	migrate("upgrade")
	requireBigint("upgrade", "pg_stat_subscription")
	requireBigint("upgrade", partition)

	if _, err := pool.Exec(ctx,
		`DELETE FROM schema_version WHERE version >= 36`); err != nil {
		t.Fatalf("rewind the recorded version: %v", err)
	}
	migrate("column already present")
	requireBigint("column already present", partition)
}

// TestMigrationV36_Error checks that a failed ALTER is reported with
// what the migration was doing.
func TestMigrationV36_Error(t *testing.T) {
	boom := errors.New("boom")
	for _, m := range NewSchemaManager().migrations {
		if m.Version != 36 {
			continue
		}
		err := m.Up(&recordingTx{execErr: func(string) error { return boom }})
		if !errors.Is(err, boom) || !strings.Contains(err.Error(), "sync_seq_error_count") {
			t.Errorf("Up() error = %v, want it to wrap boom and name the column", err)
		}
		return
	}
	t.Fatal("migration version 36 is not registered")
}
