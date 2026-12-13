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
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The pg_stat_connection_security session counts of GitHub issue #985.
const (
	tlsBelow13Metric         = "pg_stat_connection_security.tls_below_13_count"
	unencryptedNetworkMetric = "pg_stat_connection_security.unencrypted_network_count"
)

// secRow is one pg_stat_connection_security row, collected offset from
// the test's reference time.
type secRow struct {
	pid          int
	ssl          bool
	version      string // empty for NULL
	gssEncrypted bool
	offset       time.Duration
}

// actRow is one pg_stat_activity row. offset places collected_at and
// started places backend_start, both relative to the reference time.
type actRow struct {
	pid         int
	user        string
	app         string
	addr        string // empty for NULL, as for a Unix-domain socket
	backendType string
	started     time.Duration
	offset      time.Duration
}

// secClientBackend is an activity row for an ordinary TCP client that
// started an hour before the reference time and was sampled 30 seconds
// after it.
func secClientBackend(pid int, user, app, addr string) actRow {
	return actRow{pid: pid, user: user, app: app, addr: addr,
		backendType: "client backend", started: -time.Hour,
		offset: 30 * time.Second}
}

// activitySample is an activity row for a background process with no
// security row, sampled 30 seconds after the reference time. It gives a
// case whose sessions have no activity rows of their own a
// pg_stat_activity sample after the reference snapshot, which the
// session counts need before they evaluate that snapshot.
func activitySample() actRow {
	return actRow{pid: 1, backendType: "checkpointer", started: -time.Hour,
		offset: 30 * time.Second}
}

// tlsSession is a security row in the reference snapshot.
func tlsSession(pid int, version string) secRow {
	return secRow{pid: pid, ssl: true, version: version}
}

// plainSession is a security row in the reference snapshot for a session
// with no SSL.
func plainSession(pid int) secRow {
	return secRow{pid: pid}
}

// newConnectionSecurityPool returns a pool on the collector's metrics
// schema with default partitions for the two tables the session counts
// read, so rows can be written at any time.
func newConnectionSecurityPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := newColdFrontCompatPool(t)
	for _, stmt := range []string{
		`CREATE TABLE metrics.pg_stat_connection_security_default
		     PARTITION OF metrics.pg_stat_connection_security DEFAULT`,
		`CREATE TABLE metrics.pg_stat_activity_default
		     PARTITION OF metrics.pg_stat_activity DEFAULT`,
	} {
		if _, err := pool.Exec(context.Background(), stmt); err != nil {
			t.Fatalf("failed to create a default partition: %v", err)
		}
	}
	return pool
}

// seedConnectionSecurity writes one connection's rows and returns its id.
func seedConnectionSecurity(t *testing.T, pool *pgxpool.Pool, name string,
	ref time.Time, sec []secRow, act []actRow) int {
	t.Helper()
	ctx := context.Background()

	var connID int
	if err := pool.QueryRow(ctx,
		`INSERT INTO connections (name) VALUES ($1) RETURNING id`,
		name).Scan(&connID); err != nil {
		t.Fatalf("failed to insert connection %s: %v", name, err)
	}
	for _, r := range sec {
		var version *string
		if r.version != "" {
			version = &r.version
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO metrics.pg_stat_connection_security
			    (connection_id, pid, ssl, ssl_version, gss_encrypted,
			     collected_at)
			VALUES ($1, $2, $3, $4, $5, $6)
		`, connID, r.pid, r.ssl, version, r.gssEncrypted,
			ref.Add(r.offset)); err != nil {
			t.Fatalf("%s: failed to insert security row %+v: %v", name, r, err)
		}
	}
	for _, r := range act {
		var addr *string
		if r.addr != "" {
			addr = &r.addr
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO metrics.pg_stat_activity
			    (connection_id, pid, usename, application_name,
			     client_addr, backend_type, backend_start, collected_at)
			VALUES ($1, $2, $3, $4, $5::inet, $6, $7, $8)
		`, connID, r.pid, r.user, r.app, addr, r.backendType,
			ref.Add(r.started), ref.Add(r.offset)); err != nil {
			t.Fatalf("%s: failed to insert activity row %+v: %v", name, r, err)
		}
	}
	return connID
}

// TestConnectionSecuritySessionCounts checks both session counts against
// the collector's real schema, one connection per case, and that every
// connection with a fresh security snapshot reports a row, 0 when clean,
// so that an alert clears through the ordinary threshold path.
func TestConnectionSecuritySessionCounts(t *testing.T) {
	pool := newConnectionSecurityPool(t)
	ds := &Datastore{pool: pool}
	ctx := context.Background()

	var ref time.Time
	if err := pool.QueryRow(ctx,
		`SELECT NOW() - INTERVAL '2 minutes'`).Scan(&ref); err != nil {
		t.Fatalf("failed to read the reference time: %v", err)
	}

	type want struct {
		value  float64
		object string // empty for NULL
	}
	tests := []struct {
		name        string
		sec         []secRow
		act         []actRow
		tls         want
		unencrypted want
		noRow       bool          // no snapshot to evaluate, so no row at all
		at          time.Duration // the evaluated snapshot, from the reference time
	}{
		{
			name: "TLS 1.2 session",
			sec:  []secRow{tlsSession(101, "TLSv1.2")},
			act:  []actRow{secClientBackend(101, "app_user", "billing", "192.0.2.10")},
			tls:  want{1, "app_user@192.0.2.10 (billing) via TLSv1.2"},
		},
		{
			name: "TLS 1.3 session is not counted",
			sec:  []secRow{tlsSession(102, "TLSv1.3")},
			act:  []actRow{secClientBackend(102, "app_user", "billing", "192.0.2.10")},
		},
		{
			name: "future TLS version is not counted",
			sec:  []secRow{tlsSession(103, "TLSv1.4")},
			act:  []actRow{secClientBackend(103, "app_user", "", "192.0.2.10")},
		},
		{
			name: "every version older than TLS 1.2",
			sec: []secRow{tlsSession(104, "SSLv2"), tlsSession(105, "SSLv3"),
				tlsSession(106, "TLSv1"), tlsSession(107, "TLSv1.1")},
			act: []actRow{activitySample()},
			tls: want{4, "pid 104 via SSLv2, pid 105 via SSLv3, " +
				"pid 106 via TLSv1, pid 107 via TLSv1.1"},
		},
		{
			name:        "SSL off over TCP",
			sec:         []secRow{plainSession(110)},
			act:         []actRow{secClientBackend(110, "app_user", "psql", "192.0.2.20")},
			unencrypted: want{1, "app_user@192.0.2.20 (psql)"},
		},
		{
			name:        "SSL off over IPv6 with no application name",
			sec:         []secRow{plainSession(111)},
			act:         []actRow{secClientBackend(111, "app_user", "", "2001:db8::20")},
			unencrypted: want{1, "app_user@2001:db8::20"},
		},
		{
			name: "Unix-domain socket",
			sec:  []secRow{plainSession(120)},
			act:  []actRow{secClientBackend(120, "app_user", "psql", "")},
		},
		{
			name: "loopback addresses",
			sec: []secRow{plainSession(130), plainSession(131),
				plainSession(132), plainSession(133)},
			act: []actRow{
				secClientBackend(130, "app_user", "psql", "127.0.0.1"),
				secClientBackend(131, "app_user", "psql", "127.10.20.30"),
				secClientBackend(132, "app_user", "psql", "::1"),
				secClientBackend(133, "app_user", "psql", "::ffff:127.0.0.1"),
			},
		},
		{
			name: "GSSAPI-encrypted session",
			sec:  []secRow{{pid: 140, gssEncrypted: true}},
			act:  []actRow{secClientBackend(140, "app_user", "psql", "192.0.2.30")},
		},
		{
			name: "background processes",
			sec:  []secRow{plainSession(150), plainSession(151), plainSession(152)},
			act: []actRow{
				{pid: 150, backendType: "checkpointer", started: -time.Hour, offset: 30 * time.Second},
				{pid: 151, backendType: "autovacuum worker", addr: "192.0.2.50",
					started: -time.Minute, offset: 30 * time.Second},
			},
		},
		{
			name: "WAL senders",
			sec:  []secRow{plainSession(160), tlsSession(161, "TLSv1.2")},
			act: []actRow{
				{pid: 160, user: "replicator", app: "walreceiver", addr: "198.51.100.5",
					backendType: "walsender", started: -time.Hour, offset: 30 * time.Second},
				{pid: 161, user: "replicator", app: "standby2", addr: "198.51.100.6",
					backendType: "walsender", started: -time.Hour, offset: 30 * time.Second},
			},
			tls:         want{1, "replication replicator@198.51.100.6 (standby2) via TLSv1.2"},
			unencrypted: want{1, "replication replicator@198.51.100.5 (walreceiver)"},
		},
		{
			name: "no matching activity row",
			sec:  []secRow{tlsSession(170, "TLSv1.2"), plainSession(171)},
			act:  []actRow{activitySample()},
			tls:  want{1, "pid 170 via TLSv1.2"},
		},
		{
			name: "pid reused after the snapshot",
			sec:  []secRow{tlsSession(180, "TLSv1.2"), plainSession(181)},
			act: []actRow{
				{pid: 180, user: "later_user", addr: "192.0.2.60", backendType: "client backend",
					started: 10 * time.Second, offset: 30 * time.Second},
				{pid: 181, user: "later_user", addr: "192.0.2.61", backendType: "client backend",
					started: 10 * time.Second, offset: 30 * time.Second},
			},
			tls: want{1, "pid 180 via TLSv1.2"},
		},
		{
			name: "pid reuse prefers the backend that held the pid",
			sec:  []secRow{plainSession(190)},
			act: []actRow{
				{pid: 190, user: "earlier_user", addr: "192.0.2.70", backendType: "client backend",
					started: -2 * time.Hour, offset: -90 * time.Second},
				{pid: 190, user: "holder_user", addr: "192.0.2.71", backendType: "client backend",
					started: -30 * time.Second, offset: 20 * time.Second},
				{pid: 190, user: "later_user", addr: "192.0.2.72", backendType: "client backend",
					started: 40 * time.Second, offset: 50 * time.Second},
			},
			unencrypted: want{1, "holder_user@192.0.2.71"},
		},
		{
			// A sampled before the snapshot, then exited; B reused the
			// pid before the snapshot and exited before the next sample.
			// A's remote address must not make B count as unencrypted,
			// nor name B.
			name: "activity sampled only before the snapshot is not used",
			sec:  []secRow{plainSession(230), tlsSession(231, "TLSv1.2")},
			act: []actRow{
				{pid: 230, user: "earlier_user", addr: "192.0.2.100", backendType: "client backend",
					started: -time.Hour, offset: -30 * time.Second},
				{pid: 231, user: "earlier_user", addr: "192.0.2.101", backendType: "client backend",
					started: -time.Hour, offset: -30 * time.Second},
				activitySample(),
			},
			tls: want{1, "pid 231 via TLSv1.2"},
		},
		{
			name: "earliest activity sample after the snapshot wins",
			sec:  []secRow{plainSession(200)},
			act: []actRow{
				{pid: 200, user: "app_user", app: "early", addr: "192.0.2.80",
					backendType: "client backend", started: -time.Hour, offset: -50 * time.Second},
				{pid: 200, user: "app_user", app: "near", addr: "192.0.2.80",
					backendType: "client backend", started: -time.Hour, offset: 10 * time.Second},
				{pid: 200, user: "app_user", app: "late", addr: "192.0.2.80",
					backendType: "client backend", started: -time.Hour, offset: 70 * time.Second},
			},
			unencrypted: want{1, "app_user@192.0.2.80 (near)"},
		},
		{
			// The newest activity sample predates the newest security
			// snapshot, so the snapshot before it is evaluated rather
			// than one whose sessions cannot be matched yet.
			name: "newest snapshot with no later activity sample is passed over",
			sec: []secRow{
				{pid: 240, offset: -5 * time.Minute},
				plainSession(241),
			},
			act: []actRow{
				{pid: 240, user: "app_user", addr: "192.0.2.110", backendType: "client backend",
					started: -time.Hour, offset: -4 * time.Minute},
			},
			unencrypted: want{1, "app_user@192.0.2.110"},
			at:          -5 * time.Minute,
		},
		{
			// Every snapshot postdates the newest activity sample, as
			// when the pg_stat_activity probe has stopped: no row, so an
			// open alert neither clears nor is raised afresh.
			name: "no activity sample after any snapshot",
			sec:  []secRow{tlsSession(250, "TLSv1.2"), plainSession(251)},
			act: []actRow{
				{pid: 251, user: "app_user", addr: "192.0.2.120", backendType: "client backend",
					started: -time.Hour, offset: -time.Minute},
			},
			noRow: true,
		},
		{
			name: "summary is truncated after five identities",
			sec: []secRow{tlsSession(301, "TLSv1.2"), tlsSession(302, "TLSv1.2"),
				tlsSession(303, "TLSv1.2"), tlsSession(304, "TLSv1.2"),
				tlsSession(305, "TLSv1.2"), tlsSession(306, "TLSv1.2"),
				tlsSession(307, "TLSv1.2"), tlsSession(308, "TLSv1.2")},
			act: []actRow{
				secClientBackend(301, "user7", "", "192.0.2.1"),
				secClientBackend(302, "user1", "", "192.0.2.1"),
				secClientBackend(303, "user6", "", "192.0.2.1"),
				secClientBackend(304, "user2", "", "192.0.2.1"),
				secClientBackend(305, "user5", "", "192.0.2.1"),
				secClientBackend(306, "user3", "", "192.0.2.1"),
				secClientBackend(307, "user4", "", "192.0.2.1"),
				// A second session with the same identity counts but is
				// named once.
				secClientBackend(308, "user1", "", "192.0.2.1"),
			},
			tls: want{8, "user1@192.0.2.1 via TLSv1.2, user2@192.0.2.1 via TLSv1.2, " +
				"user3@192.0.2.1 via TLSv1.2, user4@192.0.2.1 via TLSv1.2, " +
				"user5@192.0.2.1 via TLSv1.2, +2 more"},
		},
		{
			name: "only the newest snapshot counts",
			sec: []secRow{
				{pid: 210, ssl: true, version: "TLSv1.2", offset: -5 * time.Minute},
				{pid: 211, offset: -5 * time.Minute},
				tlsSession(212, "TLSv1.3"),
			},
			act: []actRow{
				secClientBackend(211, "app_user", "", "192.0.2.90"),
				secClientBackend(212, "app_user", "", "192.0.2.90"),
			},
		},
		{
			name:  "stale security snapshot",
			sec:   []secRow{{pid: 220, ssl: true, version: "TLSv1.2", offset: -20 * time.Minute}},
			noRow: true,
		},
	}

	ids := make([]int, len(tests))
	for i, tt := range tests {
		ids[i] = seedConnectionSecurity(t, pool, fmt.Sprintf("security-%d", i),
			ref, tt.sec, tt.act)
	}

	results := map[string]map[int]MetricValue{}
	for _, metric := range []string{tlsBelow13Metric, unencryptedNetworkMetric} {
		values, err := ds.GetLatestMetricValues(ctx, metric)
		if err != nil {
			t.Fatalf("GetLatestMetricValues(%s): %v", metric, err)
		}
		byConn := map[int]MetricValue{}
		for _, v := range values {
			if _, dup := byConn[v.ConnectionID]; dup {
				t.Errorf("%s: more than one row for connection %d", metric, v.ConnectionID)
			}
			byConn[v.ConnectionID] = v
		}
		results[metric] = byConn
	}

	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for metric, w := range map[string]want{
				tlsBelow13Metric:         tt.tls,
				unencryptedNetworkMetric: tt.unencrypted,
			} {
				got, ok := results[metric][ids[i]]
				if tt.noRow {
					if ok {
						t.Errorf("%s: got row %+v, want none", metric, got)
					}
					continue
				}
				if !ok {
					t.Errorf("%s: no row, want value %v", metric, w.value)
					continue
				}
				if got.Value != w.value {
					t.Errorf("%s: value = %v, want %v", metric, got.Value, w.value)
				}
				var object string
				if got.ObjectName != nil {
					object = *got.ObjectName
					if object == "" {
						t.Errorf("%s: object_name is empty rather than NULL", metric)
					}
				}
				if object != w.object {
					t.Errorf("%s: object_name = %q, want %q", metric, object, w.object)
				}
				if got.DatabaseName != nil {
					t.Errorf("%s: database_name = %q, want NULL", metric, *got.DatabaseName)
				}
				if wantAt := ref.Add(tt.at); !got.CollectedAt.Equal(wantAt) {
					t.Errorf("%s: collected_at = %v, want the snapshot time %v",
						metric, got.CollectedAt, wantAt)
				}
			}
		})
	}
}
