/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package probes

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Several probes pick a query by which statistics views the monitored
// server has, so a test run against one PostgreSQL version only reaches
// the branches for that version. These tests reach the others on any
// version: a temporary view shadows the system view, since PostgreSQL
// searches the session's temporary schema before pg_catalog when it is
// not named in search_path, and a seeded feature-cache entry stands in
// for the existence check. CI runs the suite against PostgreSQL 15 to 18,
// and without this the coverage measured on the oldest version fell
// below the floor.

// shadowViews acquires a connection, drops its cached prepared
// statements and creates the given temporary views on it. The views are
// discarded before the connection goes back to the pool.
func shadowViews(t *testing.T, views ...string) *pgxpool.Conn {
	t.Helper()
	pool := requireIntegrationPool(t)
	conn := acquireConn(t, pool)
	ctx := context.Background()
	// pgx prepares and caches each statement per connection, and
	// PostgreSQL does not replan a cached statement when a new temporary
	// view shadows a view it already resolved (it only revalidates when
	// the session's temporary schema is first created). A pooled
	// connection that has already run the probe's query against the
	// system view would keep reading it, so drop every cached statement,
	// on the server and in pgx, before shadowing anything.
	if err := conn.Conn().DeallocateAll(ctx); err != nil {
		t.Fatalf("failed to deallocate cached statements: %v", err)
	}
	t.Cleanup(func() {
		if _, err := conn.Exec(context.Background(), "DISCARD TEMP"); err != nil {
			t.Errorf("failed to discard temporary views: %v", err)
		}
	})
	for _, v := range views {
		if _, err := conn.Exec(ctx, v); err != nil {
			t.Fatalf("failed to create temporary view: %v\nSQL: %s", err, v)
		}
	}
	return conn
}

// seedFeature records a feature-detection answer for connName on conn
// and removes it when the test ends.
func seedFeature(t *testing.T, connName string, conn *pgxpool.Conn, check string, value bool) {
	t.Helper()
	key := featureCacheKey{
		connectionName: connName,
		databaseName:   connectionDatabaseName(conn),
		checkName:      check,
	}
	featureCache.Store(key, value)
	t.Cleanup(func() { featureCache.Delete(key) })
}

// requireOneRow fails the test unless Execute returned exactly one row
// whose column col holds want.
func requireOneRow(t *testing.T, rows []map[string]any, err error, col string, want any) {
	t.Helper()
	if err != nil {
		t.Fatalf("Execute() error: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("Execute() returned %d rows, want 1: %v", len(rows), rows)
	}
	if got := rows[0][col]; got != want {
		t.Errorf("%s = %#v, want %#v", col, got, want)
	}
}

func TestPgStatIOProbe_ExecuteVersionBranches(t *testing.T) {
	conn := shadowViews(t, `
        CREATE TEMP VIEW pg_stat_io AS SELECT
            'client backend'::text AS backend_type, 'relation'::text AS object,
            'normal'::text AS context, 7::bigint AS reads,
            0::double precision AS read_time, 0::bigint AS writes,
            0::double precision AS write_time, 0::bigint AS writebacks,
            0::double precision AS writeback_time, 0::bigint AS extends,
            0::double precision AS extend_time, 8192::bigint AS op_bytes,
            0::bigint AS hits, 0::bigint AS evictions, 0::bigint AS reuses,
            0::bigint AS fsyncs, 0::double precision AS fsync_time,
            now() AS stats_reset`)
	p := NewPgStatIOProbe(&ProbeConfig{Name: ProbeNamePgStatIO})

	for _, version := range []int{17, 18} {
		const connName = "io-version-branches"
		seedFeature(t, connName, conn, "pg_stat_io_exists", true)
		seedFeature(t, connName, conn, "pg_stat_slru_exists", false)
		rows, err := p.Execute(context.Background(), connName, conn, version)
		requireOneRow(t, rows, err, "reads", int64(7))
		if version == 18 && rows[0]["op_bytes"] != nil {
			t.Errorf("PG18 op_bytes = %v, want NULL", rows[0]["op_bytes"])
		}
	}
}

func TestPgStatCheckpointerProbe_ExecuteVersionBranches(t *testing.T) {
	conn := shadowViews(t,
		`CREATE TEMP VIEW pg_stat_checkpointer AS SELECT
            3::bigint AS num_timed, 1::bigint AS num_requested,
            0::bigint AS restartpoints_timed, 0::bigint AS restartpoints_req,
            0::bigint AS restartpoints_done, 0::double precision AS write_time,
            0::double precision AS sync_time, 0::bigint AS buffers_written,
            now() AS stats_reset`,
		`CREATE TEMP VIEW pg_stat_bgwriter AS SELECT
            5::bigint AS checkpoints_timed, 1::bigint AS checkpoints_req,
            0::double precision AS checkpoint_write_time,
            0::double precision AS checkpoint_sync_time,
            0::bigint AS buffers_checkpoint, 0::bigint AS buffers_clean,
            0::bigint AS maxwritten_clean, 0::bigint AS buffers_alloc,
            now() AS stats_reset`)
	p := NewPgStatCheckpointerProbe(&ProbeConfig{Name: ProbeNamePgStatCheckpointer})

	tests := []struct {
		connName string
		exists   bool
		want     int64
	}{
		{"checkpointer-view", true, 3},
		{"bgwriter-only", false, 5},
	}
	for _, tt := range tests {
		seedFeature(t, tt.connName, conn, "pg_stat_checkpointer_exists", tt.exists)
		rows, err := p.Execute(context.Background(), tt.connName, conn, 16)
		requireOneRow(t, rows, err, "num_timed", tt.want)
	}
}

func TestPgStatRecoveryPrefetchProbe_ExecuteWithView(t *testing.T) {
	conn := shadowViews(t, `
        CREATE TEMP VIEW pg_stat_recovery_prefetch AS SELECT
            now() AS stats_reset, 11::bigint AS prefetch, 0::bigint AS hit,
            0::bigint AS skip_init, 0::bigint AS skip_new, 0::bigint AS skip_fpw,
            0::bigint AS skip_rep, 0::integer AS wal_distance,
            0::integer AS block_distance, 0::integer AS io_depth`)
	const connName = "recovery-prefetch-view"
	seedFeature(t, connName, conn, "pg_stat_recovery_prefetch_exists", true)

	p := NewPgStatRecoveryPrefetchProbe(&ProbeConfig{Name: ProbeNamePgStatRecoveryPrefetch})
	rows, err := p.Execute(context.Background(), connName, conn, 15)
	requireOneRow(t, rows, err, "prefetch", int64(11))
}

func TestPgIdentFileMappingsProbe_ExecuteWithView(t *testing.T) {
	conn := shadowViews(t, `
        CREATE TEMP VIEW pg_ident_file_mappings AS SELECT
            1::integer AS map_number, '/etc/pg_ident.conf'::text AS file_name,
            4::integer AS line_number, 'map'::text AS map_name,
            'sysuser'::text AS sys_name, 'app'::text AS pg_username,
            NULL::text AS error`)
	const connName = "ident-mappings-view"
	seedFeature(t, connName, conn, "pg_ident_file_mappings_exists", true)

	p := NewPgIdentFileMappingsProbe(&ProbeConfig{Name: ProbeNamePgIdentFileMappings})
	for _, version := range []int{15, 16} {
		rows, err := p.Execute(context.Background(), connName, conn, version)
		requireOneRow(t, rows, err, "pg_username", "app")
	}
}

func TestPgStatWalProbe_ExecuteVersionBranches(t *testing.T) {
	conn := shadowViews(t, `
        CREATE TEMP VIEW pg_stat_wal AS SELECT
            9::bigint AS wal_records, 0::bigint AS wal_fpi,
            0::numeric AS wal_bytes, 0::bigint AS wal_buffers_full,
            0::bigint AS wal_write, 0::bigint AS wal_sync,
            0::double precision AS wal_write_time,
            0::double precision AS wal_sync_time, now() AS stats_reset`)
	p := NewPgStatWalProbe(&ProbeConfig{Name: ProbeNamePgStatWAL})

	for _, version := range []int{17, 18} {
		rows, err := p.Execute(context.Background(), "wal-version-branches", conn, version)
		requireOneRow(t, rows, err, "wal_records", int64(9))
	}
}

// hideView returns a temporary pg_views that lists every view except
// name, so a probe's existence check reports it missing.
func hideView(name string) string {
	return `CREATE TEMP VIEW pg_views AS SELECT * FROM pg_catalog.pg_views
            WHERE viewname <> '` + name + `'`
}

func TestPgStatWalProbe_ExecuteWithoutWalView(t *testing.T) {
	conn := shadowViews(t, hideView("pg_stat_wal"))
	p := NewPgStatWalProbe(&ProbeConfig{Name: ProbeNamePgStatWAL})

	// PostgreSQL 13 has no pg_stat_wal, so only the archiver columns
	// carry values.
	rows, err := p.Execute(context.Background(), "wal-no-view", conn, 13)
	requireOneRow(t, rows, err, "wal_records", nil)
	if _, ok := rows[0]["archived_count"]; !ok {
		t.Error("archived_count missing from the archiver-only row")
	}
}

// subscriptionView stands in for pg_stat_subscription with one apply worker.
const subscriptionView = `
        CREATE TEMP VIEW pg_stat_subscription AS SELECT
            16384::oid AS subid, 'sub1'::name AS subname,
            'apply'::text AS worker_type, 4242::integer AS pid,
            NULL::integer AS leader_pid, NULL::oid AS relid,
            '0/16B3748'::pg_lsn AS received_lsn,
            now() AS last_msg_send_time, now() AS last_msg_receipt_time,
            '0/16B3748'::pg_lsn AS latest_end_lsn, now() AS latest_end_time`

func TestPgStatSubscriptionProbe_ExecuteWithoutStatsView(t *testing.T) {
	conn := shadowViews(t, hideView("pg_stat_subscription_stats"), subscriptionView)
	p := NewPgStatSubscriptionProbe(&ProbeConfig{Name: ProbeNamePgStatSubscription})

	rows, err := p.Execute(context.Background(), "subscription-no-stats", conn, 16)
	requireOneRow(t, rows, err, "subname", "sub1")
	if rows[0]["apply_error_count"] != nil {
		t.Errorf("apply_error_count = %v, want NULL without the stats view",
			rows[0]["apply_error_count"])
	}
	if got, ok := rows[0]["sync_seq_error_count"]; !ok || got != nil {
		t.Errorf("sync_seq_error_count = %v (present %v), want NULL without the stats view",
			got, ok)
	}
}

// PostgreSQL 19 replaced sync_error_count with sync_table_error_count and
// added sync_seq_error_count, so the stats view is simulated in both forms.
func TestPgStatSubscriptionProbe_ExecuteSyncErrorColumn(t *testing.T) {
	tests := []struct {
		name         string
		errorCols    string
		wantColumn   bool
		wantSeqCount any
	}{
		{"PG 15 to 18", "5::bigint AS sync_error_count", false, nil},
		{"PG 19", `9::bigint AS sync_seq_error_count,
            5::bigint AS sync_table_error_count`, true, int64(9)},
	}
	p := NewPgStatSubscriptionProbe(&ProbeConfig{Name: ProbeNamePgStatSubscription})
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conn := shadowViews(t, subscriptionView, `
        CREATE TEMP VIEW pg_stat_subscription_stats AS SELECT
            16384::oid AS subid, 'sub1'::name AS subname,
            3::bigint AS apply_error_count, `+tt.errorCols+`,
            now() AS stats_reset`)
			ctx := context.Background()

			got, err := p.checkHasSyncTableErrorCount(ctx, conn)
			if err != nil || got != tt.wantColumn {
				t.Fatalf("checkHasSyncTableErrorCount() = %v, %v, want %v",
					got, err, tt.wantColumn)
			}
			rows, err := p.Execute(ctx, "subscription-sync-errors", conn,
				detectPgVersion(t, conn))
			requireOneRow(t, rows, err, "sync_error_count", int64(5))
			if rows[0]["apply_error_count"] != int64(3) {
				t.Errorf("apply_error_count = %v, want 3", rows[0]["apply_error_count"])
			}
			if got, ok := rows[0]["sync_seq_error_count"]; !ok || got != tt.wantSeqCount {
				t.Errorf("sync_seq_error_count = %v (present %v), want %v",
					got, ok, tt.wantSeqCount)
			}
		})
	}
}

func TestPgStatSubscriptionProbe_ExecuteErrors(t *testing.T) {
	tests := []struct {
		name string
		view string
		want string
	}{
		{"stats check", `CREATE TEMP VIEW pg_views AS SELECT 1 AS x`,
			"failed to check for pg_stat_subscription_stats view"},
		{"sync error column check", `CREATE TEMP VIEW pg_attribute AS SELECT 1 AS x`,
			"failed to check for sync_table_error_count column"},
		{"query", `CREATE TEMP VIEW pg_stat_subscription AS SELECT 1 AS x`,
			"failed to execute query"},
	}
	p := NewPgStatSubscriptionProbe(&ProbeConfig{Name: ProbeNamePgStatSubscription})
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conn := shadowViews(t, tt.view)
			_, err := p.Execute(context.Background(), "subscription-errors", conn, 16)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Execute() error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestPgReplicationSlotsProbe_ExecuteVersionBranches(t *testing.T) {
	conn := shadowViews(t, `
        CREATE TEMP VIEW pg_replication_slots AS SELECT
            'slot1'::name AS slot_name, 'physical'::text AS slot_type,
            false AS active, 'reserved'::text AS wal_status,
            NULL::bigint AS safe_wal_size, '0/0'::pg_lsn AS restart_lsn`)
	p := NewPgReplicationSlotsProbe(&ProbeConfig{Name: ProbeNamePgReplicationSlots})

	tests := []struct {
		connName      string
		statsView     bool
		hasTotalCount bool
	}{
		{"slots-pg13", false, false},
		{"slots-pg14", true, false},
	}
	for _, tt := range tests {
		seedFeature(t, tt.connName, conn, "stat_replication_slots_available", tt.statsView)
		seedFeature(t, tt.connName, conn, "replication_slots_total_count", tt.hasTotalCount)
		rows, err := p.Execute(context.Background(), tt.connName, conn, 13)
		requireOneRow(t, rows, err, "slot_name", "slot1")
		if rows[0]["total_count"] != nil {
			t.Errorf("%s: total_count = %v, want NULL", tt.connName, rows[0]["total_count"])
		}
	}
}

func TestPgStatConnectionSecurityProbe_ExecuteVersionBranches(t *testing.T) {
	conn := shadowViews(t,
		`CREATE TEMP VIEW pg_stat_ssl AS SELECT
            4242::integer AS pid, true AS ssl, 'TLSv1.3'::text AS version,
            'TLS_AES_256_GCM_SHA384'::text AS cipher, 256::integer AS bits,
            NULL::text AS client_dn, NULL::numeric AS client_serial,
            NULL::text AS issuer_dn`,
		`CREATE TEMP VIEW pg_stat_gssapi AS SELECT
            4242::integer AS pid, false AS gss_authenticated,
            NULL::text AS principal, false AS encrypted`)
	p := NewPgStatConnectionSecurityProbe(&ProbeConfig{Name: ProbeNamePgStatConnectionSecurity})

	tests := []struct {
		connName      string
		gssapi        bool
		credentialsOK bool
	}{
		{"security-no-gssapi", false, false},
		{"security-no-delegation", true, false},
	}
	for _, tt := range tests {
		seedFeature(t, tt.connName, conn, "gssapi_available", tt.gssapi)
		seedFeature(t, tt.connName, conn, "credentials_delegated_column", tt.credentialsOK)
		rows, err := p.Execute(context.Background(), tt.connName, conn, 15)
		requireOneRow(t, rows, err, "pid", int32(4242))
	}
}

func TestPgStatIOProbe_ExecuteWithoutEitherView(t *testing.T) {
	pool := requireIntegrationPool(t)
	conn := acquireConn(t, pool)
	const connName = "io-no-views"
	seedFeature(t, connName, conn, "pg_stat_io_exists", false)
	seedFeature(t, connName, conn, "pg_stat_slru_exists", false)

	p := NewPgStatIOProbe(&ProbeConfig{Name: ProbeNamePgStatIO})
	rows, err := p.Execute(context.Background(), connName, conn, 12)
	if err != nil || len(rows) != 0 {
		t.Errorf("Execute() = %v, %v; want no rows and no error", rows, err)
	}
}

// TestPgStatReplicationProbe_ExecuteStandbyWithoutReceiver runs the
// probe as though on a standby whose WAL receiver is not running.
// pg_is_in_recovery() is a function, which a temporary schema cannot
// shadow, so a stub in an ordinary schema is put ahead of pg_catalog in
// search_path. The schema name is fixed: the database is private to
// this test run and the test is not parallel.
func TestPgStatReplicationProbe_ExecuteStandbyWithoutReceiver(t *testing.T) {
	conn := shadowViews(t)
	ctx := context.Background()
	if _, err := conn.Exec(ctx, `CREATE SCHEMA standby_stub;
		CREATE FUNCTION standby_stub.pg_is_in_recovery() RETURNS boolean
			LANGUAGE sql AS 'SELECT true';
		SET search_path = standby_stub, pg_catalog`); err != nil {
		t.Fatalf("failed to create the recovery stub: %v", err)
	}
	t.Cleanup(func() {
		if _, err := conn.Exec(context.Background(),
			"RESET search_path; DROP SCHEMA standby_stub CASCADE"); err != nil {
			t.Errorf("failed to drop the recovery stub: %v", err)
		}
	})

	p := NewPgStatReplicationProbe(&ProbeConfig{Name: ProbeNamePgStatReplication})
	rows, err := p.Execute(ctx, "standby-no-receiver", conn, 16)
	requireOneRow(t, rows, err, "role", "standby")
	if rows[0]["pid"] != 0 {
		t.Errorf("sentinel pid = %v, want 0", rows[0]["pid"])
	}
}

func TestPgStatReplicationProbe_ExecuteQueryError(t *testing.T) {
	conn := shadowViews(t, `CREATE TEMP VIEW pg_stat_replication AS SELECT 1 AS x`)
	p := NewPgStatReplicationProbe(&ProbeConfig{Name: ProbeNamePgStatReplication})
	_, err := p.Execute(context.Background(), "replication-query-error", conn, 16)
	if err == nil || !strings.Contains(err.Error(), "failed to execute query") {
		t.Errorf("Execute() error = %v, want a query failure", err)
	}
}
