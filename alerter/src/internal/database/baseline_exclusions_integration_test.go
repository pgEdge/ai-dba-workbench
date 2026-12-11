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
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// thresholdOnlyMetrics are registry metrics that are available to
// threshold rules only and are deliberately excluded from baselines and
// anomaly detection (GitHub issue #576): max_connections is a
// configuration value read by the seeded high_max_connections rule, and
// inactive_count is a presence count that is almost always zero, whose
// condition the seeded replication_slot_inactive rule on
// pg_replication_slots.inactive already covers. The pg_settings.tls_*
// metrics are configuration flags read by the seeded TLS rules (GitHub
// issue #950), and the pg_stat_connection_security metrics are session
// counts read by the seeded observed-session rules (GitHub issue #985).
var thresholdOnlyMetrics = []string{
	"pg_replication_slots.inactive_count",
	"pg_settings.max_connections",
	"pg_settings.tls_hybrid_kex_missing",
	"pg_settings.tls_hybrid_kex_needs_upgrade",
	"pg_settings.tls_min_protocol_below_13",
	"pg_stat_connection_security.tls_below_13_count",
	"pg_stat_connection_security.unencrypted_network_count",
}

// TestThresholdOnlyMetrics_NotBaselined pins the exclusion: each metric
// keeps the latest query threshold rules read, has no historical query,
// is rejected by SupportsBaselines and is absent from the list the
// baseline sweep keeps.
func TestThresholdOnlyMetrics_NotBaselined(t *testing.T) {
	ds := &Datastore{}
	supported := BaselineSupportedMetrics()
	for _, name := range thresholdOnlyMetrics {
		cfg, ok := metricRegistry[name]
		if !ok {
			t.Fatalf("%s is missing from the registry", name)
		}
		if strings.TrimSpace(cfg.latestSQL) == "" {
			t.Errorf("%s lost its latest query; threshold rules need it", name)
		}
		if cfg.historicalSQL != "" {
			t.Errorf("%s has a historical query; it must not be baselined", name)
		}
		if SupportsBaselines(name) {
			t.Errorf("SupportsBaselines(%s) = true, want false", name)
		}
		if slices.Contains(supported, name) {
			t.Errorf("BaselineSupportedMetrics lists %s", name)
		}
		if _, err := ds.GetHistoricalMetricValues(context.Background(), name, 1); err == nil {
			t.Errorf("GetHistoricalMetricValues(%s) returned no error", name)
		}
	}
}

// TestThresholdOnlyMetrics_OldBaselinesSwept verifies that baseline rows
// written for these metrics before they were excluded are removed by the
// sweep calculateBaselines runs every cycle, whilst a supported metric's
// row survives.
func TestThresholdOnlyMetrics_OldBaselinesSwept(t *testing.T) {
	ds, pool, cleanup := newAuditDefectsDatastore(t)
	defer cleanup()

	ctx := context.Background()
	connID := insertAuditConnection(t, pool, "threshold-only-sweep")

	for _, metric := range append([]string{"pg_stat_activity.count"}, thresholdOnlyMetrics...) {
		if _, err := pool.Exec(ctx, insertAuditBaselineSQL,
			connID, nil, metric, "all", nil, nil,
			1.0, 0.0, 1.0, 1.0, int64(1), nil); err != nil {
			t.Fatalf("failed to insert %s baseline: %v", metric, err)
		}
	}

	deleted, err := ds.DeleteBaselinesForUnsupportedMetrics(ctx)
	if err != nil {
		t.Fatalf("DeleteBaselinesForUnsupportedMetrics failed: %v", err)
	}
	if deleted != int64(len(thresholdOnlyMetrics)) {
		t.Errorf("deleted = %d, want %d", deleted, len(thresholdOnlyMetrics))
	}

	var remaining []string
	rows, err := pool.Query(ctx,
		`SELECT metric_name FROM metric_baselines WHERE connection_id = $1`, connID)
	if err != nil {
		t.Fatalf("failed to read remaining baselines: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan failed: %v", err)
		}
		remaining = append(remaining, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("row iteration error: %v", err)
	}
	if len(remaining) != 1 || remaining[0] != "pg_stat_activity.count" {
		t.Errorf("remaining baselines = %v, want [pg_stat_activity.count]", remaining)
	}
}

// TestMaxConnectionsLatest_NewestSnapshot verifies that the latest query
// the high_max_connections threshold rule reads still reports the newest
// max_connections snapshot, however old it is, and ignores other
// settings stored in the same snapshot.
func TestMaxConnectionsLatest_NewestSnapshot(t *testing.T) {
	ds, pool, cleanup := newAuditDefectsDatastore(t)
	defer cleanup()

	ctx := context.Background()
	connID := insertAuditConnection(t, pool, "max-connections-latest")

	now := time.Now().UTC()
	for _, s := range []struct {
		setting string
		at      time.Time
	}{
		{"100", now.Add(-72 * time.Hour)},
		{"600", now.Add(-48 * time.Hour)},
	} {
		if _, err := pool.Exec(ctx, `
			INSERT INTO metrics.pg_settings
			    (connection_id, name, setting, collected_at)
			VALUES ($1, 'max_connections', $2, $3),
			       ($1, 'shared_buffers', '16384', $3)
		`, connID, s.setting, s.at); err != nil {
			t.Fatalf("failed to insert pg_settings snapshot: %v", err)
		}
	}

	values, err := ds.GetLatestMetricValues(ctx, "pg_settings.max_connections")
	if err != nil {
		t.Fatalf("GetLatestMetricValues failed: %v", err)
	}
	var found []MetricValue
	for _, v := range values {
		if v.ConnectionID == connID {
			found = append(found, v)
		}
	}
	if len(found) != 1 || found[0].Value != 600 {
		t.Errorf("latest max_connections = %+v, want one row with value 600", found)
	}
}

// tlsFlagMetrics are the three pg_settings TLS flags of GitHub issue
// #950, in the order the expectations below list them.
var tlsFlagMetrics = [3]string{
	"pg_settings.tls_hybrid_kex_missing",
	"pg_settings.tls_min_protocol_below_13",
	"pg_settings.tls_hybrid_kex_needs_upgrade",
}

// insertTLSProbeAvailabilitySQL seeds the TLS sample-time tests; every
// value is bound as a parameter.
const (
	insertTLSProbeAvailabilitySQL = `
        INSERT INTO probe_availability
            (connection_id, database_name, probe_name, is_available,
             last_collected)
        VALUES ($1, $2, 'pg_settings', TRUE, $3)
    `
)

// tlsSnapshot is one pg_settings snapshot: the settings it holds, and
// how long before the test's reference time it was collected.
type tlsSnapshot struct {
	age      time.Duration
	settings map[string]string
}

// pg18Settings returns a PostgreSQL 18 snapshot with ssl on and the given
// ssl_groups and ssl_min_protocol_version, plus an unrelated setting the
// queries must ignore.
func pg18Settings(groups, minProtocol string) map[string]string {
	return map[string]string{
		"server_version_num":       "180001",
		"ssl":                      "on",
		"ssl_groups":               groups,
		"ssl_min_protocol_version": minProtocol,
		"shared_buffers":           "16384",
	}
}

// insertTLSSnapshots writes each snapshot for connID, relative to now.
func insertTLSSnapshots(t *testing.T, pool *pgxpool.Pool, connID int,
	now time.Time, snaps []tlsSnapshot) {
	t.Helper()
	var rows [][]any
	for _, snap := range snaps {
		for name, setting := range snap.settings {
			rows = append(rows, []any{connID, name, setting, now.Add(-snap.age)})
		}
	}
	if _, err := pool.CopyFrom(context.Background(),
		pgx.Identifier{"metrics", "pg_settings"},
		[]string{"connection_id", "name", "setting", "collected_at"},
		pgx.CopyFromRows(rows)); err != nil {
		t.Fatalf("failed to insert pg_settings snapshots: %v", err)
	}
}

// latestByConnection reads metric's latest values keyed by connection,
// failing on a connection that has more than one row.
func latestByConnection(t *testing.T, ds *Datastore, metric string) map[int]MetricValue {
	t.Helper()
	values, err := ds.GetLatestMetricValues(context.Background(), metric)
	if err != nil {
		t.Fatalf("GetLatestMetricValues(%s) failed: %v", metric, err)
	}
	out := make(map[int]MetricValue, len(values))
	for _, v := range values {
		if _, dup := out[v.ConnectionID]; dup {
			t.Errorf("%s returned more than one row for connection %d",
				metric, v.ConnectionID)
		}
		out[v.ConnectionID] = v
	}
	return out
}

// TestTLSSettingsFlagsLatest covers the three TLS flags of GitHub issue
// #950 against each server configuration they must tell apart. Every
// connection with a snapshot gets a row from every flag, 1 whilst its
// condition holds and 0 otherwise, so that the seeded "== 1" rules clear
// once the configuration is fixed.
func TestTLSSettingsFlagsLatest(t *testing.T) {
	ds, pool, cleanup := newAuditDefectsDatastore(t)
	defer cleanup()

	now := time.Now().UTC()
	pg17 := map[string]string{
		"server_version_num":       "170005",
		"ssl":                      "on",
		"ssl_min_protocol_version": "TLSv1.2",
	}

	cases := []struct {
		name  string
		snaps []tlsSnapshot
		// want holds the hybrid-missing, below-1.3 and needs-upgrade
		// flags, in the order of tlsFlagMetrics.
		want [3]float64
	}{
		{"pg18 classical groups", []tlsSnapshot{
			{time.Hour, pg18Settings("X25519:prime256v1", "TLSv1.2")}},
			[3]float64{1, 1, 0}},
		// 18.0 itself is PostgreSQL 18, so it can be missing a hybrid
		// group but never needs an upgrade.
		{"pg18.0 classical groups", []tlsSnapshot{{time.Hour, map[string]string{
			"server_version_num":       "180000",
			"ssl":                      "on",
			"ssl_groups":               "X25519:prime256v1",
			"ssl_min_protocol_version": "TLSv1.2",
		}}}, [3]float64{1, 1, 0}},
		{"pg18 hybrid first", []tlsSnapshot{
			{time.Hour, pg18Settings("X25519MLKEM768:X25519", "TLSv1.3")}},
			[3]float64{0, 0, 0}},
		{"pg18 lower case with key share prefix", []tlsSnapshot{
			{time.Hour, pg18Settings("*x25519mlkem768:X25519", "tlsv1.3")}},
			[3]float64{0, 0, 0}},
		// A '?' group is dropped by OpenSSL 3.3 and 3.4, which have no
		// ML-KEM, so only a group listed without '?' confirms support.
		{"pg18 optional hybrid group", []tlsSnapshot{
			{time.Hour, pg18Settings("?X25519MLKEM768:X25519", "TLSv1.3")}},
			[3]float64{1, 0, 0}},
		{"pg18 optional hybrid group with key share prefix", []tlsSnapshot{
			{time.Hour, pg18Settings("*?x25519mlkem768:?*SecP256r1MLKEM768:X25519", "tlsv1.3")}},
			[3]float64{1, 0, 0}},
		{"pg18 optional and required hybrid groups", []tlsSnapshot{
			{time.Hour, pg18Settings("?X25519MLKEM768:SecP384r1MLKEM1024:X25519", "TLSv1.3")}},
			[3]float64{0, 0, 0}},
		{"pg18 optional DEFAULT", []tlsSnapshot{
			{time.Hour, pg18Settings("?DEFAULT", "TLSv1.3")}},
			[3]float64{1, 0, 0}},
		{"pg18 DEFAULT with the hybrid group removed by ?-", []tlsSnapshot{
			{time.Hour, pg18Settings("DEFAULT:?-X25519MLKEM768", "TLSv1.3")}},
			[3]float64{1, 0, 0}},
		{"pg18 DEFAULT with the hybrid group removed by -?", []tlsSnapshot{
			{time.Hour, pg18Settings("DEFAULT:-?x25519mlkem768", "TLSv1.3")}},
			[3]float64{1, 0, 0}},
		{"pg18 tuple syntax with spaces", []tlsSnapshot{
			{time.Hour, pg18Settings("*X25519 / *SecP256r1MLKEM768:prime256v1", "TLSv1.3")}},
			[3]float64{0, 0, 0}},
		{"pg18 last listed group", []tlsSnapshot{
			{time.Hour, pg18Settings("X25519:secp384r1mlkem1024", "TLSv1.3")}},
			[3]float64{0, 0, 0}},
		{"pg18 hybrid group removed", []tlsSnapshot{
			{time.Hour, pg18Settings("X25519:-X25519MLKEM768", "TLSv1.3")}},
			[3]float64{1, 0, 0}},
		{"pg18 DEFAULT includes the hybrid group", []tlsSnapshot{
			{time.Hour, pg18Settings("default", "TLSv1.3")}},
			[3]float64{0, 0, 0}},
		{"pg18 DEFAULT with classical additions", []tlsSnapshot{
			{time.Hour, pg18Settings("X25519:DEFAULT:-prime256v1", "TLSv1.3")}},
			[3]float64{0, 0, 0}},
		{"pg18 DEFAULT with the hybrid group removed", []tlsSnapshot{
			{time.Hour, pg18Settings("DEFAULT:-x25519mlkem768", "TLSv1.3")}},
			[3]float64{1, 0, 0}},
		// OpenSSL applies ssl_groups in order: a removal takes out only a
		// group added before it, and a later addition restores it.
		{"pg18 hybrid group removed after it was listed", []tlsSnapshot{
			{time.Hour, pg18Settings("X25519MLKEM768:X25519:-X25519MLKEM768", "TLSv1.3")}},
			[3]float64{1, 0, 0}},
		{"pg18 hybrid group removed across a tuple", []tlsSnapshot{
			{time.Hour, pg18Settings("*SecP256r1MLKEM768 / X25519:-secp256r1mlkem768", "TLSv1.3")}},
			[3]float64{1, 0, 0}},
		{"pg18 hybrid group listed again after removal", []tlsSnapshot{
			{time.Hour, pg18Settings("SecP384r1MLKEM1024:-SecP384r1MLKEM1024:SecP384r1MLKEM1024", "TLSv1.3")}},
			[3]float64{0, 0, 0}},
		{"pg18 hybrid group listed optionally after removal", []tlsSnapshot{
			{time.Hour, pg18Settings("X25519MLKEM768:-X25519MLKEM768:?X25519MLKEM768", "TLSv1.3")}},
			[3]float64{1, 0, 0}},
		{"pg18 hybrid group removed before it was listed", []tlsSnapshot{
			{time.Hour, pg18Settings("-X25519MLKEM768:X25519MLKEM768", "TLSv1.3")}},
			[3]float64{0, 0, 0}},
		{"pg18 DEFAULT after the hybrid group was removed", []tlsSnapshot{
			{time.Hour, pg18Settings("-X25519MLKEM768:DEFAULT", "TLSv1.3")}},
			[3]float64{0, 0, 0}},
		{"pg18 DEFAULT removed then listed explicitly", []tlsSnapshot{
			{time.Hour, pg18Settings("DEFAULT:-X25519MLKEM768:X25519MLKEM768", "TLSv1.3")}},
			[3]float64{0, 0, 0}},
		{"pg18 DEFAULT with another hybrid group removed", []tlsSnapshot{
			{time.Hour, pg18Settings("DEFAULT:-SecP256r1MLKEM768", "TLSv1.3")}},
			[3]float64{0, 0, 0}},
		{"pg18 one hybrid group removed and another kept", []tlsSnapshot{
			{time.Hour, pg18Settings("X25519MLKEM768:SecP256r1MLKEM768:-X25519MLKEM768", "TLSv1.3")}},
			[3]float64{0, 0, 0}},
		{"pg18 DEFAULT only inside a longer token", []tlsSnapshot{
			{time.Hour, pg18Settings("X25519:DEFAULTS", "TLSv1.3")}},
			[3]float64{1, 0, 0}},
		{"pg18 settings hidden from the role", []tlsSnapshot{{time.Hour, map[string]string{
			"server_version_num": "180001",
			"ssl":                "on",
		}}}, [3]float64{0, 0, 0}},
		{"pg18 empty groups present", []tlsSnapshot{
			{time.Hour, pg18Settings("", "TLSv1.3")}},
			[3]float64{1, 0, 0}},
		{"pg17 min protocol hidden", []tlsSnapshot{{time.Hour, map[string]string{
			"server_version_num": "170005",
			"ssl":                "on",
		}}}, [3]float64{0, 0, 1}},
		{"pg18 hybrid name inside a longer token", []tlsSnapshot{
			{time.Hour, pg18Settings("X25519MLKEM7680:X25519", "TLSv1.3")}},
			[3]float64{1, 0, 0}},
		{"pg18 empty min protocol", []tlsSnapshot{
			{time.Hour, pg18Settings("X25519MLKEM768", "")}},
			[3]float64{0, 1, 0}},
		{"pg17", []tlsSnapshot{{time.Hour, pg17}}, [3]float64{0, 1, 1}},
		{"pg17 ssl off", []tlsSnapshot{{time.Hour, map[string]string{
			"server_version_num":       "170005",
			"ssl":                      "off",
			"ssl_min_protocol_version": "TLSv1.2",
		}}}, [3]float64{0, 0, 0}},
		{"pg18 ssl off", []tlsSnapshot{{time.Hour, map[string]string{
			"server_version_num":       "180001",
			"ssl":                      "off",
			"ssl_groups":               "X25519:prime256v1",
			"ssl_min_protocol_version": "TLSv1.2",
		}}}, [3]float64{0, 0, 0}},
		{"malformed version", []tlsSnapshot{{time.Hour, map[string]string{
			"server_version_num":       "18.1",
			"ssl":                      "on",
			"ssl_groups":               "X25519",
			"ssl_min_protocol_version": "TLSv1.3",
		}}}, [3]float64{0, 0, 0}},
		{"newer good snapshot wins", []tlsSnapshot{
			{72 * time.Hour, pg18Settings("X25519", "TLSv1.2")},
			{48 * time.Hour, pg18Settings("X25519MLKEM768", "TLSv1.3")}},
			[3]float64{0, 0, 0}},
		{"newer bad snapshot wins", []tlsSnapshot{
			{72 * time.Hour, pg18Settings("X25519MLKEM768", "TLSv1.3")},
			{48 * time.Hour, pg18Settings("X25519", "TLSv1.2")}},
			[3]float64{1, 1, 0}},
	}

	ids := make([]int, len(cases))
	for i, tc := range cases {
		ids[i] = insertAuditConnection(t, pool, "tls-"+tc.name)
		insertTLSSnapshots(t, pool, ids[i], now, tc.snaps)
	}
	// A connection with no snapshot must not appear at all.
	bare := insertAuditConnection(t, pool, "tls-no-snapshot")

	for m, metric := range tlsFlagMetrics {
		got := latestByConnection(t, ds, metric)
		if _, ok := got[bare]; ok {
			t.Errorf("%s returned a row for a connection with no snapshot", metric)
		}
		for i, tc := range cases {
			v, ok := got[ids[i]]
			if !ok {
				t.Errorf("%s / %s: no row", metric, tc.name)
				continue
			}
			if v.Value != tc.want[m] {
				t.Errorf("%s / %s: value = %v, want %v",
					metric, tc.name, v.Value, tc.want[m])
			}
		}
	}
}

// TestTLSSettingsFlagsSampleTime verifies the sample time the TLS flags
// report. The change-tracked probe writes no new snapshot on a stable
// server, so the flags report the probe's last run from
// probe_availability whenever it is newer than the snapshot; otherwise
// the threshold engine would count one sample for ever and could neither
// raise nor clear an alert under the default trigger and clear counts.
func TestTLSSettingsFlagsSampleTime(t *testing.T) {
	ds, pool, cleanup := newAuditDefectsDatastore(t)
	defer cleanup()

	ctx := context.Background()
	// Microsecond precision matches what timestamptz stores.
	now := time.Now().UTC().Truncate(time.Microsecond)
	snapAt := now.Add(-48 * time.Hour)
	settings := pg18Settings("X25519", "TLSv1.2")

	confirmed := insertAuditConnection(t, pool, "tls-confirmed")
	unrecorded := insertAuditConnection(t, pool, "tls-unrecorded")
	older := insertAuditConnection(t, pool, "tls-older-run")
	perDB := insertAuditConnection(t, pool, "tls-per-database-row")
	for _, id := range []int{confirmed, unrecorded, older, perDB} {
		insertTLSSnapshots(t, pool, id, now, []tlsSnapshot{{48 * time.Hour, settings}})
	}

	lastRun := now.Add(-time.Minute)
	for _, row := range []struct {
		id     int
		dbName string
		at     time.Time
	}{
		{confirmed, "", lastRun},
		{older, "", now.Add(-72 * time.Hour)},
		// Only the server-level row (database_name '') counts.
		{perDB, "postgres", lastRun},
	} {
		if _, err := pool.Exec(ctx, insertTLSProbeAvailabilitySQL,
			row.id, row.dbName, row.at); err != nil {
			t.Fatalf("failed to insert probe_availability: %v", err)
		}
	}

	want := map[int]time.Time{
		confirmed:  lastRun,
		unrecorded: snapAt,
		older:      snapAt,
		perDB:      snapAt,
	}
	for _, metric := range tlsFlagMetrics {
		got := latestByConnection(t, ds, metric)
		for id, at := range want {
			v, ok := got[id]
			if !ok {
				t.Errorf("%s: no row for connection %d", metric, id)
				continue
			}
			if !v.CollectedAt.Equal(at) {
				t.Errorf("%s: connection %d collected_at = %s, want %s",
					metric, id, v.CollectedAt, at)
			}
		}
	}
}

// TestGetLatestMetricValues_SkipsDeletedConnections verifies that a
// connection marked deleted but not yet purged (issue #669) is never
// handed to the engine, even by a latest query with no time window and
// no join to connections, while a live connection still is.
func TestGetLatestMetricValues_SkipsDeletedConnections(t *testing.T) {
	ds, pool, cleanup := newAuditDefectsDatastore(t)
	defer cleanup()

	ctx := context.Background()
	liveID := insertAuditConnection(t, pool, "latest-live")
	goneID := insertAuditConnection(t, pool, "latest-deleted")

	for _, id := range []int{liveID, goneID} {
		if _, err := pool.Exec(ctx, `
			INSERT INTO metrics.pg_settings
			    (connection_id, name, setting, collected_at)
			VALUES ($1, 'max_connections', '100', NOW())
		`, id); err != nil {
			t.Fatalf("failed to insert pg_settings row: %v", err)
		}
	}
	if _, err := pool.Exec(ctx,
		`UPDATE connections SET deleted_at = NOW() WHERE id = $1`, goneID); err != nil {
		t.Fatalf("failed to mark connection deleted: %v", err)
	}

	values, err := ds.GetLatestMetricValues(ctx, "pg_settings.max_connections")
	if err != nil {
		t.Fatalf("GetLatestMetricValues failed: %v", err)
	}
	sawLive := false
	for _, v := range values {
		if v.ConnectionID == goneID {
			t.Errorf("deleted connection %d returned: %+v", goneID, v)
		}
		if v.ConnectionID == liveID {
			sawLive = true
		}
	}
	if !sawLive {
		t.Errorf("live connection %d missing from %+v", liveID, values)
	}

	// With every connection marked deleted, the metric has no data.
	if _, err := pool.Exec(ctx,
		`UPDATE connections SET deleted_at = NOW() WHERE id = $1`, liveID); err != nil {
		t.Fatalf("failed to mark connection deleted: %v", err)
	}
	_, err = ds.GetLatestMetricValues(ctx, "pg_settings.max_connections")
	if !errors.Is(err, ErrNoMetricData) {
		t.Errorf("err = %v, want ErrNoMetricData", err)
	}

	// A failing deleted-connection lookup is reported, not ignored.
	if _, err := pool.Exec(ctx,
		`ALTER TABLE connections RENAME COLUMN deleted_at TO deleted_at_moved`); err != nil {
		t.Fatalf("failed to rename deleted_at: %v", err)
	}
	_, err = ds.GetLatestMetricValues(ctx, "pg_settings.max_connections")
	if _, rerr := pool.Exec(ctx,
		`ALTER TABLE connections RENAME COLUMN deleted_at_moved TO deleted_at`); rerr != nil {
		t.Fatalf("failed to restore deleted_at: %v", rerr)
	}
	if err == nil || !strings.Contains(err.Error(), "deleted connections") {
		t.Errorf("err = %v, want a deleted-connections lookup failure", err)
	}

	values = []MetricValue{{ConnectionID: liveID}}

	// A lookup that cannot start, here on a canceled context, fails.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := ds.dropDeletedConnections(canceled, values); err == nil ||
		!strings.Contains(err.Error(), "failed to list deleted connections") {
		t.Errorf("err = %v, want a list failure", err)
	}

	// An id that does not scan as an integer fails rather than being
	// skipped, so a value is never kept on a partial deleted set.
	if _, err := pool.Exec(ctx, `
		ALTER TABLE connections RENAME TO connections_moved;
		CREATE VIEW connections AS
		    SELECT 'not-an-id'::text AS id, now() AS deleted_at`); err != nil {
		t.Fatalf("failed to replace connections with a view: %v", err)
	}
	_, err = ds.dropDeletedConnections(ctx, values)
	if _, rerr := pool.Exec(ctx, `
		DROP VIEW connections;
		ALTER TABLE connections_moved RENAME TO connections`); rerr != nil {
		t.Fatalf("failed to restore connections: %v", rerr)
	}
	if err == nil || !strings.Contains(err.Error(), "failed to scan deleted connection") {
		t.Errorf("err = %v, want a scan failure", err)
	}
}
