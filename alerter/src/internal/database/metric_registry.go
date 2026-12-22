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
	"fmt"
	"time"

	"github.com/pgedge/ai-workbench/pkg/anomaly"
)

// scanType identifies how to scan metric query results
type scanType int

const (
	scanBasic        scanType = iota // (connection_id, value, collected_at)
	scanWithDB                       // (connection_id, db_name, value, collected_at)
	scanWithDBObject                 // (connection_id, db_name, object_name, value, collected_at)
	scanWithObject                   // (connection_id, object_name, value, collected_at); NULL database, nullable object_name
)

// historicalScanType identifies how to scan historical metric query
// results; the kinds are defined beside the historical queries in
// pkg/anomaly.
type historicalScanType = anomaly.HistoricalScan

const (
	historicalScanBasic            = anomaly.HistoricalScanBasic
	historicalScanWithDB           = anomaly.HistoricalScanWithDB
	historicalScanWithDBAndSamples = anomaly.HistoricalScanWithDBAndSamples
	historicalScanBasicWithSamples = anomaly.HistoricalScanBasicWithSamples
)

// metricQueryConfig holds SQL and scan type for a metric.
//
// Every query here must run unchanged on plain PostgreSQL and on a pgEdge
// ColdFront datastore, where each metrics.* relation is a view over an
// Iceberg table and pg_duckdb hands the whole query to DuckDB (GitHub
// issue #755). The rules, shared with the historical queries, are on
// metricDefs in pkg/anomaly; TestMetricsSQLColdFrontShapes enforces the
// textual rules and TestMetricsSQLResultTypes the result types.
type metricQueryConfig struct {
	latestSQL string
	scan      scanType

	// historicalSQL and historicalScan come from the metric's
	// pkg/anomaly definition via withBaselineQueries; never set them on
	// an entry. An empty historicalSQL means the metric is not
	// baselined.
	historicalSQL  string
	historicalScan historicalScanType

	// clearWhenAbsent tells the alert cleaner what a missing row means.
	//
	// Some latest queries emit a row for every healthy connection (a CPU
	// percentage, a per-hour checkpoint count, a cache hit ratio) so a
	// connection that vanishes from the result set has stopped reporting,
	// not recovered; the cleaner must leave its alert active and let the
	// metric_staleness rule say why. Other queries emit a row only while
	// the condition holds (a disconnected standby, a blocked backend, an
	// inactive slot), or describe an object that can legitimately be
	// dropped (a replication slot, a standby); for those a missing row is
	// the recovery signal and the cleaner must clear the alert. Set this
	// to true only for the second kind, and say why on the entry. See
	// GitHub issue #407.
	clearWhenAbsent bool

	// probeName is the collector probe that fills the metrics table the
	// latest query reads (pg_stat_activity, pg_replication_slots,
	// pg_stat_database and so on). Every entry names one, and it must
	// match a table the query selects from, which the registry audit
	// test checks.
	//
	// The alert cleaner uses it to tell "the condition ended" from "the
	// data stopped arriving" for the clearWhenAbsent entries: those
	// queries all bound collected_at, so once collection stops they go
	// empty and a genuine condition would otherwise be reported as
	// resolved. The cleaner therefore only believes an absent row when
	// this probe is currently reporting for the alert's connection. See
	// GitHub issue #407.
	probeName string

	// absenceWindow is how far back the latest query looks: the interval
	// in its collected_at cutoff, and for a query with more than one
	// cutoff the shortest of them, because that is the bound that
	// decides whether the result is empty.
	//
	// Every clearWhenAbsent entry sets it, and the registry audit test
	// checks the value against the SQL literal so the two cannot drift.
	// The alert cleaner compares it against how long ago the probe last
	// collected: an absent row only means recovery when the probe stored
	// something inside the window the query reads, because outside it
	// the query returns nothing whatever the server is doing.
	//
	// Gating on the window rather than on a multiple of the configured
	// collection interval is what makes the check hold at any interval.
	// An operator may raise probe_configs.collection_interval_seconds,
	// globally or for one connection, and a gate counted in intervals
	// then widens whilst the window stays where it is, leaving the
	// cleaner quiet exactly where ordinary collection starts emptying
	// the query. See GitHub issue #407.
	absenceWindow time.Duration

	// refreshObjectName tells the threshold engine to rewrite an open
	// alert's object_name with each new violating value. Most object
	// names identify the thing the alert is about, and the alert keeps
	// the one it was raised with. The pg_stat_connection_security
	// session counts (GitHub issue #985) instead put a summary of the
	// offending sessions in object_name, one row per connection, and
	// that summary goes stale as sessions come and go whilst the alert
	// stays open, so those entries set this.
	refreshObjectName bool
}

// cpuBusyPercentExpr and pseudoFilesystemExclusion are the SQL
// fragments the latest queries share with the historical queries in
// pkg/anomaly, which documents them; declaring each once keeps the two
// queries of a metric from drifting apart.
const (
	cpuBusyPercentExpr        = anomaly.CPUBusyPercentExpr
	pseudoFilesystemExclusion = anomaly.PseudoFilesystemExclusion
)

// replicationLagBytesExpr is the lag_bytes value expression, shared with
// the historical query in pkg/anomaly. It computes the lag from the text
// LSNs rather than by casting them to pg_lsn, which DuckDB does not have
// (GitHub issue #755).
var replicationLagBytesExpr = anomaly.ReplicationLagBytesExpr

// pgSettingsTLSSQL is the common head of the three pg_settings.tls_*
// latest queries (GitHub issue #950). It leaves a relation named tls
// holding one row per connection with a pg_settings snapshot, pivoted
// from that connection's newest snapshot, with these columns:
//
//   - ssl_on: whether ssl is on.
//   - version_num: server_version_num as an integer, or NULL when the
//     setting is missing or not a plain run of at most nine digits, so
//     that a malformed value can never fail the cast; NULL makes every
//     version comparison false, and the flags then report 0.
//   - groups_known: whether the snapshot holds an ssl_groups row.
//     ssl_groups and ssl_min_protocol_version are superuser-only
//     settings, so a monitoring role without pg_read_all_settings (which
//     pg_monitor includes) sees no row for either, whilst ssl and
//     server_version_num stay visible. A missing row means the value is
//     unknown, not misconfigured, and the flags that read it report 0.
//   - hybrid_group: whether ssl_groups leaves X25519MLKEM768,
//     SecP256r1MLKEM768 or SecP384r1MLKEM1024 in the server's group
//     list. PostgreSQL 18 passes ssl_groups unchanged to
//     SSL_CTX_set1_groups_list (initialize_ecdh in
//     src/backend/libpq/be-secure-openssl.c), and OpenSSL 3.5's gid_cb
//     (ssl/t1_lib.c) applies the tokens in order: a group is appended
//     unless already listed, a '-' token removes the group if it is
//     listed so far and is otherwise ignored, and a later token adds a
//     removed group back. A group is therefore in the final list exactly
//     when its last addition comes after its last removal, which is how
//     each group is judged here. The value is lower-cased and stripped
//     of spaces and of the '*' (send a key share) prefix, and its '/'
//     tuple separators become ':' like the group separators, since a
//     removal applies across tuples; a '?' on a removal is dropped,
//     since OpenSSL ignores the removal of a group it does not know
//     either way. Each group is matched as a whole ':'-delimited token.
//     The string is reversed, so that strpos finds the last occurrence
//     of each token: 'g' becomes ':g:' and its removal ':-g:', and the
//     smaller strpos in the reversed string is the later token.
//     A group with OpenSSL's '?' prefix (ignore if no implementation,
//     added in OpenSSL 3.3) keeps it, and so is neither an addition nor
//     a removal: OpenSSL 3.3 and 3.4, which have no built-in ML-KEM,
//     silently drop an optional hybrid group and leave only classical
//     key exchange. The collector records nothing that shows the
//     server's OpenSSL version or the group negotiated, so an optional
//     hybrid group is unconfirmed and the flag still reports it. A group
//     listed without '?' is confirmed, because OpenSSL rejects an
//     unknown one. A DEFAULT token is an addition of X25519MLKEM768: the
//     DEFAULT pseudo-group, like tuples and the '*', '/' and '-' syntax,
//     arrived in OpenSSL 3.5, and older OpenSSL rejects it; gid_cb
//     expands it to TLS_DEFAULT_GROUP_LIST, whose only hybrid group in
//     OpenSSL 3.5.0 and 3.6.0 is X25519MLKEM768, so a later
//     -X25519MLKEM768 leaves no hybrid group, whilst an earlier one is
//     undone. gid_cb rejects '?DEFAULT' and '-DEFAULT' as syntax errors,
//     so neither token counts; OpenSSL 3.3 and 3.4 would ignore the
//     former.
//   - min_protocol_known: whether the snapshot holds an
//     ssl_min_protocol_version row (see groups_known). An empty value
//     that is present still counts as below TLSv1.3.
//   - min_protocol_13: whether ssl_min_protocol_version is TLSv1.3.
//   - collected_at: the sample time, described below.
//
// The pg_settings probe is change-tracked and writes a snapshot only
// when a setting changes, so the newest snapshot is read with no time
// cutoff, as for pg_settings.max_connections. Its collected_at would
// then never advance on a stable server, and the threshold engine,
// which counts distinct sample times towards trigger_count and
// clear_count (GitHub issue #614), could neither raise nor clear an
// alert on these flags under the default counts. Each run of the probe
// that finds nothing changed re-confirms the snapshot, and records that
// run in probe_availability.last_collected, so the sample time is the
// later of the two; a connection with no probe_availability row falls
// back to the snapshot's own time. The comparison is written as a CASE
// rather than GREATEST so that a NULL last_collected gives the same
// answer on PostgreSQL and on a ColdFront datastore's DuckDB.
//
// Every function used (lower, replace, reverse, strpos, ltrim with a
// character set, length) exists in both PostgreSQL and DuckDB, and the
// probe_availability join is to an ordinary table, which DuckDB reads
// through its postgres scanner (GitHub issue #755).
const pgSettingsTLSSQL = `
			WITH latest AS (
				SELECT connection_id, MAX(collected_at) as collected_at
				FROM metrics.pg_settings
				GROUP BY connection_id
			),
			snap AS (
				SELECT s.connection_id, l.collected_at,
				       MAX(CASE WHEN s.name = 'ssl'
				                THEN lower(s.setting) END) as ssl,
				       MAX(CASE WHEN s.name = 'ssl_groups'
				                THEN reverse(':' || replace(replace(replace(replace(replace(
				                         lower(s.setting), ' ', ''), '*', ''),
				                         '?-', '-'), '-?', '-'), '/', ':') || ':')
				           END) as rgroups,
				       MAX(CASE WHEN s.name = 'ssl_min_protocol_version'
				                THEN lower(s.setting) END) as min_protocol,
				       MAX(CASE WHEN s.name = 'server_version_num'
				                 AND length(s.setting) BETWEEN 1 AND 9
				                 AND ltrim(s.setting, '0123456789') = ''
				                THEN CAST(s.setting AS integer) END) as version_num
				FROM metrics.pg_settings s
				JOIN latest l
				  ON l.connection_id = s.connection_id
				 AND l.collected_at = s.collected_at
				WHERE s.name IN ('ssl', 'ssl_groups',
				                 'ssl_min_protocol_version', 'server_version_num')
				GROUP BY s.connection_id, l.collected_at
			),
			pos AS (
				SELECT snap.*,
				       strpos(COALESCE(snap.rgroups, ''), reverse(':x25519mlkem768:')) as add_x25519,
				       strpos(COALESCE(snap.rgroups, ''), reverse(':default:')) as add_default,
				       strpos(COALESCE(snap.rgroups, ''), reverse(':-x25519mlkem768:')) as del_x25519,
				       strpos(COALESCE(snap.rgroups, ''), reverse(':secp256r1mlkem768:')) as add_p256,
				       strpos(COALESCE(snap.rgroups, ''), reverse(':-secp256r1mlkem768:')) as del_p256,
				       strpos(COALESCE(snap.rgroups, ''), reverse(':secp384r1mlkem1024:')) as add_p384,
				       strpos(COALESCE(snap.rgroups, ''), reverse(':-secp384r1mlkem1024:')) as del_p384
				FROM snap
			),
			tls AS (
				SELECT snap.connection_id,
				       COALESCE(snap.ssl = 'on', FALSE) as ssl_on,
				       snap.version_num,
				       snap.rgroups IS NOT NULL as groups_known,
				       ((snap.add_x25519 > 0
				         AND (snap.del_x25519 = 0 OR snap.add_x25519 < snap.del_x25519))
				        OR (snap.add_default > 0
				            AND (snap.del_x25519 = 0 OR snap.add_default < snap.del_x25519))
				        OR (snap.add_p256 > 0
				            AND (snap.del_p256 = 0 OR snap.add_p256 < snap.del_p256))
				        OR (snap.add_p384 > 0
				            AND (snap.del_p384 = 0 OR snap.add_p384 < snap.del_p384)))
				           as hybrid_group,
				       snap.min_protocol IS NOT NULL as min_protocol_known,
				       COALESCE(snap.min_protocol = 'tlsv1.3', FALSE) as min_protocol_13,
				       CASE WHEN pa.last_collected > snap.collected_at
				            THEN pa.last_collected
				            ELSE snap.collected_at END as collected_at
				FROM pos snap
				LEFT JOIN probe_availability pa
				  ON pa.connection_id = snap.connection_id
				 AND pa.probe_name = 'pg_settings'
				 AND pa.database_name = ''
			)`

// connectionSecurityWindow is the collected_at cutoff of the
// pg_stat_connection_security session counts (GitHub issue #985), for
// both the security snapshots and the pg_stat_activity samples matched
// to them, since only an activity sample taken at or after a snapshot is
// used. The security probe runs every 300 seconds, so the window holds
// three snapshots and survives one or two late collections, as for the
// other 300 second probes above; once the probe stops for longer, or the
// pg_stat_activity probe does, the connection drops out of the result
// and its alert stays open for the metric_staleness rule to explain.
const connectionSecurityWindow = "15 minutes"

// connectionSecurityMaxIdentities is how many session identities the
// pg_stat_connection_security session counts name in an alert's
// object_name before counting the rest as "+N more".
const connectionSecurityMaxIdentities = 5

// tlsBelow13Predicate matches a security row for a session that
// negotiated TLS 1.2 or older. The versions are listed explicitly rather
// than written as ssl_version <> 'TLSv1.3', so that a future TLSv1.4
// session is not reported. pg_stat_ssl.version holds the OpenSSL
// protocol name, and these are every name older than TLSv1.3 that it can
// report.
const tlsBelow13Predicate = `ssl = TRUE
			  AND ssl_version IN ('SSLv2', 'SSLv3', 'TLSv1', 'TLSv1.1', 'TLSv1.2')`

// unencryptedNetworkPredicate matches a security row for a network
// session that could have used TLS but is not encrypted at all: a client
// backend or WAL sender, confirmed by its pg_stat_activity row, with a
// client address that is neither NULL (a Unix-domain socket, which
// cannot use SSL) nor loopback, and with neither SSL nor GSSAPI
// encryption. Background processes appear in pg_stat_ssl with ssl false,
// and a row with no matching pg_stat_activity row cannot be confirmed as
// a network client, so neither counts. The loopback test reads the bare
// address (see sessions in connectionSecuritySQL) and covers 127.0.0.0/8,
// ::1 and 127.0.0.0/8 mapped into IPv6.
const unencryptedNetworkPredicate = `ssl = FALSE
			  AND COALESCE(gss_encrypted, FALSE) = FALSE
			  AND matched
			  AND backend_type IN ('client backend', 'walsender')
			  AND client_addr IS NOT NULL
			  AND client_addr <> ''
			  AND client_addr NOT LIKE '127.%'
			  AND client_addr <> '::1'
			  AND lower(client_addr) NOT LIKE '::ffff:127.%'`

// sessionIdentityExpr names a session in an alert's object_name:
// "user@address (application)", prefixed "replication " for a WAL sender,
// or "pid N" when no pg_stat_activity row matched.
const sessionIdentityExpr = `CASE WHEN NOT matched
			            THEN 'pid ' || CAST(pid AS text)
			            ELSE CASE WHEN backend_type = 'walsender'
			                      THEN 'replication ' ELSE '' END
			                 || COALESCE(NULLIF(usename, ''), '?') || '@'
			                 || COALESCE(NULLIF(client_addr, ''), 'local')
			                 || CASE WHEN COALESCE(application_name, '') <> ''
			                         THEN ' (' || application_name || ')'
			                         ELSE '' END
			       END`

// connectionSecuritySQL builds the latest query of a
// pg_stat_connection_security session count (GitHub issue #985). For
// each connection it evaluates one security snapshot inside
// connectionSecurityWindow, the newest one taken no later than the
// connection's newest pg_stat_activity sample: value is the number of
// sessions in that snapshot that match predicate, object_name a summary
// of their distinct identities (NULL when there are none), and
// collected_at the snapshot's time. A clean connection therefore reports
// 0, and an alert on it clears through the ordinary threshold path, so
// clearWhenAbsent stays false.
//
// The security probe records pg_stat_ssl and pg_stat_gssapi by pid but
// no user, application or address, so each row is matched to the
// pg_stat_activity row of the same connection and pid. The two probes
// run on different schedules (60 and 300 seconds), so the snapshots
// never share a time. An activity row only matches when it was collected
// at or after the security snapshot and its backend_start is no later
// than the snapshot: a backend seen after the snapshot that had already
// started by then is the one that held the pid at the snapshot. A row
// collected before the snapshot proves nothing, since that backend may
// have exited and another reused its pid before the snapshot. Among the
// matching rows the earliest wins.
//
// The newest snapshot usually has no later activity sample for up to a
// minute after it lands, so it is passed over until one arrives, rather
// than evaluated with every session unmatched, which would report 0
// unencrypted sessions and clear a true alert. A connection whose
// snapshots all postdate its newest activity sample in the window (the
// pg_stat_activity probe has stopped) emits no row: the open alert
// neither clears nor is raised afresh, and metric_staleness reports the
// stopped probe. Nothing here uses abs(), EXTRACT, host() or a cast to
// inet, so the query runs unchanged on PostgreSQL and on a ColdFront
// datastore's DuckDB (GitHub issue #755).
//
// identity is the expression naming one offending session; the summary
// lists up to connectionSecurityMaxIdentities distinct identities in
// sorted order, then ", +N more", pivoted with MAX(CASE ...) rather than
// an ordered string_agg so that the result is the same on both engines.
func connectionSecuritySQL(predicate, identity string) string {
	pivot, summary := connectionSecuritySummaryColumns()
	return fmt.Sprintf(connectionSecuritySQLTemplate,
		connectionSecurityWindow, identity, predicate, pivot, summary,
		connectionSecurityMaxIdentities)
}

// connectionSecuritySummaryColumns returns the summary CTE's pivot
// columns, i1 to iN for N = connectionSecurityMaxIdentities, and the
// expression joining them into the object_name list.
func connectionSecuritySummaryColumns() (pivot, summary string) {
	summary = "s.i1"
	for i := 1; i <= connectionSecurityMaxIdentities; i++ {
		pivot += fmt.Sprintf(`
				       MAX(CASE WHEN rn = %d THEN identity END) AS i%d,`, i, i)
		if i > 1 {
			summary += fmt.Sprintf(` || COALESCE(', ' || s.i%d, '')`, i)
		}
	}
	return pivot, summary
}

// connectionSecuritySQLTemplate is the query connectionSecuritySQL
// formats. Its arguments are, in order: the window, the identity
// expression, the predicate, the pivot columns, the summary expression
// and connectionSecurityMaxIdentities.
const connectionSecuritySQLTemplate = `
			WITH act_latest AS (
				SELECT connection_id, MAX(collected_at) AS collected_at
				FROM metrics.pg_stat_activity
				WHERE collected_at > NOW() - INTERVAL '%[1]s'
				GROUP BY connection_id
			),
			latest AS (
				SELECT s.connection_id, MAX(s.collected_at) AS collected_at
				FROM metrics.pg_stat_connection_security s
				JOIN act_latest al
				  ON al.connection_id = s.connection_id
				 AND s.collected_at <= al.collected_at
				WHERE s.collected_at > NOW() - INTERVAL '%[1]s'
				GROUP BY s.connection_id
			),
			sec AS (
				SELECT s.connection_id, s.pid, s.ssl, s.ssl_version,
				       s.gss_encrypted, l.collected_at
				FROM metrics.pg_stat_connection_security s
				JOIN latest l
				  ON l.connection_id = s.connection_id
				 AND l.collected_at = s.collected_at
				WHERE s.collected_at > NOW() - INTERVAL '%[1]s'
			),
			act AS (
				SELECT sec.connection_id, sec.pid, a.usename,
				       a.application_name, a.backend_type,
				       split_part(a.client_addr::text, '/', 1) AS client_addr,
				       ROW_NUMBER() OVER (
				           PARTITION BY sec.connection_id, sec.pid
				           ORDER BY a.collected_at
				       ) AS rn
				FROM sec
				JOIN metrics.pg_stat_activity a
				  ON a.connection_id = sec.connection_id
				 AND a.pid = sec.pid
				 AND a.collected_at >= sec.collected_at
				 AND a.backend_start <= sec.collected_at
				WHERE a.collected_at > NOW() - INTERVAL '%[1]s'
			),
			sessions AS (
				SELECT sec.connection_id, sec.pid, sec.ssl, sec.ssl_version,
				       sec.gss_encrypted, act.usename, act.application_name,
				       act.backend_type, act.client_addr,
				       act.pid IS NOT NULL AS matched
				FROM sec
				LEFT JOIN act
				  ON act.connection_id = sec.connection_id
				 AND act.pid = sec.pid
				 AND act.rn = 1
			),
			offending AS (
				SELECT connection_id, pid,
				       %[2]s AS identity
				FROM sessions
				WHERE %[3]s
			),
			counts AS (
				SELECT connection_id, COUNT(*) AS sessions
				FROM offending
				GROUP BY connection_id
			),
			ranked AS (
				SELECT connection_id, identity,
				       ROW_NUMBER() OVER (
				           PARTITION BY connection_id ORDER BY identity
				       ) AS rn
				FROM (SELECT DISTINCT connection_id, identity FROM offending) d
			),
			summary AS (
				SELECT connection_id,%[4]s
				       COUNT(*) AS identities
				FROM ranked
				GROUP BY connection_id
			)
			SELECT l.connection_id,
			       CASE WHEN s.i1 IS NULL THEN NULL
			            ELSE %[5]s
			                 || CASE WHEN s.identities > %[6]d
			                         THEN ', +' || CAST(s.identities - %[6]d AS text) || ' more'
			                         ELSE '' END
			       END AS object_name,
			       COALESCE(c.sessions, 0)::float AS value,
			       l.collected_at
			FROM latest l
			LEFT JOIN counts c ON c.connection_id = l.connection_id
			LEFT JOIN summary s ON s.connection_id = l.connection_id
		`

// metricRegistry maps metric names to their query configurations.
// Each entry contains the SQL for the latest query and the scan type that
// determines how to parse its rows. The historical query and its scan
// type come from the metric's pkg/anomaly definition, which
// withBaselineQueries copies in; an entry's comment covers both queries.
var metricRegistry = withBaselineQueries(map[string]metricQueryConfig{
	// metrics.pg_settings is written by a change-tracked probe that skips
	// the write whenever the settings hash is unchanged, so a stable server
	// receives one snapshot at onboarding and nothing afterwards. Any
	// max-age predicate on collected_at therefore kills the metric within
	// the hour; the latest query takes the newest row per connection with
	// no time filter. See GitHub issue #406.
	//
	// The entry deliberately has no historical query, so SupportsBaselines
	// is false and the metric is excluded from baselines and anomaly
	// detection. max_connections is a configuration value that serves the
	// high_max_connections threshold rule; it has no workload behavior to
	// baseline, and the change-tracked probe would supply almost no
	// samples anyway. See GitHub issue #576.
	"pg_settings.max_connections": {
		probeName: "pg_settings",
		latestSQL: `
			SELECT DISTINCT ON (connection_id)
			       connection_id, setting::float as value, collected_at
			FROM metrics.pg_settings
			WHERE name = 'max_connections'
			ORDER BY connection_id, collected_at DESC
		`,
		scan: scanBasic,
	},

	// The three TLS flags below follow NSA's December 2026 post-quantum
	// guidance (TLS 1.3 with hybrid post-quantum key exchange such as
	// X25519MLKEM768); see GitHub issue #950 and pgSettingsTLSSQL. Each
	// reports 1 whilst its condition holds and 0 otherwise, for every
	// connection with a pg_settings snapshot, so the seeded "== 1" rules
	// clear through the ordinary threshold path once the configuration
	// is fixed, and clearWhenAbsent stays false. Like max_connections
	// they read the newest snapshot with no freshness cutoff and are
	// threshold-only, with no historical query. All three report 0 when
	// ssl is not on: hardening TLS is moot on a server without it.

	// pg_settings.tls_hybrid_kex_missing is 1 for a PostgreSQL 18 or
	// later server whose ssl_groups names none of the hybrid groups, and
	// 0 when the monitoring role cannot see ssl_groups.
	"pg_settings.tls_hybrid_kex_missing": {
		probeName: "pg_settings",
		latestSQL: pgSettingsTLSSQL + `
			SELECT connection_id,
			       (CASE WHEN ssl_on AND groups_known
			                  AND version_num >= 180000
			                  AND NOT hybrid_group
			             THEN 1 ELSE 0 END)::float as value,
			       collected_at
			FROM tls
		`,
		scan: scanBasic,
	},

	// pg_settings.tls_min_protocol_below_13 is 1 when
	// ssl_min_protocol_version is anything but TLSv1.3, including an
	// empty value, which the server treats as allowing older versions,
	// and 0 when the monitoring role cannot see the setting.
	"pg_settings.tls_min_protocol_below_13": {
		probeName: "pg_settings",
		latestSQL: pgSettingsTLSSQL + `
			SELECT connection_id,
			       (CASE WHEN ssl_on AND min_protocol_known
			                  AND NOT min_protocol_13
			             THEN 1 ELSE 0 END)::float as value,
			       collected_at
			FROM tls
		`,
		scan: scanBasic,
	},

	// pg_settings.tls_hybrid_kex_needs_upgrade is 1 for PostgreSQL 17 and
	// earlier, which have no ssl_groups setting able to select a hybrid
	// group, so the only remedy is an upgrade to PostgreSQL 18.
	"pg_settings.tls_hybrid_kex_needs_upgrade": {
		probeName: "pg_settings",
		latestSQL: pgSettingsTLSSQL + `
			SELECT connection_id,
			       (CASE WHEN ssl_on AND version_num < 180000
			             THEN 1 ELSE 0 END)::float as value,
			       collected_at
			FROM tls
		`,
		scan: scanBasic,
	},

	// The two pg_stat_connection_security session counts report what
	// sessions have actually negotiated, alongside the pg_settings.tls_*
	// flags above, which report what the server is configured to allow
	// (GitHub issue #985). They read the newest security snapshot through
	// connectionSecuritySQL, emit a row, 0 when clean, for every
	// connection with a fresh snapshot, and put the offending sessions in
	// object_name, which refreshObjectName keeps current on an open
	// alert. Neither has a historical query: each is a presence count
	// for a threshold rule, not a series to baseline.
	//
	// PostgreSQL does not report the key-exchange group a session
	// negotiated: pg_stat_ssl has only the protocol version, cipher and
	// key bits, and a TLS 1.3 cipher suite says nothing about key
	// exchange. A TLS 1.3 session therefore cannot be confirmed as
	// hybrid post-quantum from the server, and is counted by neither
	// metric.

	// pg_stat_connection_security.tls_below_13_count counts sessions
	// using TLS 1.2 or older (tlsBelow13Predicate), which certainly use
	// classical key exchange, since hybrid post-quantum groups exist only
	// in TLS 1.3. Every such session counts, including one with no
	// matching pg_stat_activity row, since ssl is only ever true for a
	// client connection; that one is named by pid alone.
	"pg_stat_connection_security.tls_below_13_count": {
		probeName: "pg_stat_connection_security",
		latestSQL: connectionSecuritySQL(tlsBelow13Predicate,
			sessionIdentityExpr+" || ' via ' || ssl_version"),
		scan:              scanWithObject,
		refreshObjectName: true,
	},

	// pg_stat_connection_security.unencrypted_network_count counts
	// network sessions that use neither SSL nor GSSAPI encryption
	// (unencryptedNetworkPredicate).
	"pg_stat_connection_security.unencrypted_network_count": {
		probeName:         "pg_stat_connection_security",
		latestSQL:         connectionSecuritySQL(unencryptedNetworkPredicate, sessionIdentityExpr),
		scan:              scanWithObject,
		refreshObjectName: true,
	},

	// Neither query requires a pg_settings row written within the last
	// hour, for the same reason as pg_settings.max_connections above.
	// Freshness of the metric still comes from metrics.pg_stat_activity,
	// which the 5 minute window on active_counts bounds. See GitHub issue
	// #406.
	//
	// Both queries count client backends only. The historical query once
	// counted every row, background processes included, so baselines sat
	// above anything a live sample could reach and every evaluation scored
	// a negative anomaly (GitHub issue #567).
	//
	// Both queries divide each sample by the max_connections in force when
	// it was collected: the newest pg_settings row at or before the
	// sample, or the earliest row when the sample predates every
	// pg_settings write, as happens at onboarding. The latest query once
	// took the newest pg_settings row outright, so a settings sample
	// written after the newest activity sample (just after a restart that
	// changed max_connections) made it disagree with the baseline for the
	// same snapshot (GitHub issue #596).
	//
	// The latest query reports the pg_stat_activity sample's own
	// collected_at rather than NOW(), so that anomaly recovery (GitHub
	// issue #611) and the threshold engine's trigger_count and clear_count
	// (GitHub issue #614) can tell a new sample from one they have already
	// counted; NOW() would make every evaluation look like a new sample.
	"connection_utilization_percent": {
		probeName: "pg_stat_activity",
		latestSQL: `
			WITH active_counts AS (
				SELECT connection_id, collected_at, COUNT(*) as active
				FROM metrics.pg_stat_activity
				WHERE backend_type = 'client backend'
				  AND (connection_id, collected_at) IN (
				      SELECT connection_id, MAX(collected_at)
				      FROM metrics.pg_stat_activity
				      WHERE collected_at > NOW() - INTERVAL '5 minutes'
				      GROUP BY connection_id
				  )
				GROUP BY connection_id, collected_at
			)
			SELECT a.connection_id,
			       (a.active / NULLIF(m.max_connections, 0)) * 100 as value,
			       a.collected_at
			FROM active_counts a
			JOIN LATERAL (
				-- Rows at or before the sample sort first, newest first;
				-- failing those, the earliest row.
				SELECT ps.setting::float as max_connections
				FROM metrics.pg_settings ps
				WHERE ps.connection_id = a.connection_id
				  AND ps.name = 'max_connections'
				ORDER BY ps.collected_at > a.collected_at,
				         CASE WHEN ps.collected_at <= a.collected_at
				              THEN ps.collected_at END DESC,
				         ps.collected_at
				LIMIT 1
			) m ON true
		`,
		scan: scanBasic,
	},

	"pg_stat_activity.count": {
		probeName: "pg_stat_activity",
		latestSQL: `
			SELECT connection_id,
			       COUNT(*)::float as value,
			       collected_at
			FROM metrics.pg_stat_activity
			WHERE backend_type = 'client backend'
			  AND (connection_id, collected_at) IN (
			      SELECT connection_id, MAX(collected_at)
			      FROM metrics.pg_stat_activity
			      WHERE collected_at > NOW() - INTERVAL '5 minutes'
			      GROUP BY connection_id
			  )
			GROUP BY connection_id, collected_at
		`,
		scan: scanBasic,
	},

	// pg_stat_replication.replay_lag_seconds is the largest replay_lag,
	// in seconds, across the standbys in each connection's newest
	// pg_stat_replication sample: one row per connection, which the
	// threshold hysteresis keys on (GitHub issue #620). replay_lag is
	// PostgreSQL's own measure of how long recent WAL took to be
	// replayed on the standby and acknowledged, so it is what an
	// operator compares with replication lag in other tools.
	//
	// The newest sample is chosen before replay_lag is filtered, never
	// after. PostgreSQL resets the lag columns to NULL a short while
	// after an idle standby has fully caught up, and an older sample
	// with a lag value must not stand in for a newer one without. A
	// sample in which every standby reports NULL therefore yields no
	// row, as do the WAL receiver rows stored on a standby, whose
	// replay_lag is always NULL, and a connection with no sample in the
	// window. Each of those is the recovery signal, so the entry is
	// clearWhenAbsent.
	//
	// When the last standby disconnects the probe stores nothing, so the
	// sample taken before it left stays the newest one, and an alert on
	// its lag stays active, until that sample ages out of the five minute
	// window. See GitHub issues #407 and #625.
	"pg_stat_replication.replay_lag_seconds": {
		probeName: "pg_stat_replication",
		latestSQL: `
			WITH newest_sample AS (
				SELECT connection_id, MAX(collected_at) AS collected_at
				FROM metrics.pg_stat_replication
				WHERE collected_at > NOW() - INTERVAL '5 minutes'
				GROUP BY connection_id
			)
			SELECT r.connection_id,
			       MAX(EXTRACT(EPOCH FROM r.replay_lag))::float as value,
			       r.collected_at
			FROM metrics.pg_stat_replication r
			JOIN newest_sample n
			  ON n.connection_id = r.connection_id
			 AND n.collected_at = r.collected_at
			WHERE r.replay_lag IS NOT NULL
			GROUP BY r.connection_id, r.collected_at
		`,
		scan:            scanBasic,
		clearWhenAbsent: true,
		absenceWindow:   5 * time.Minute,
	},

	// The value is the largest lag in bytes across the connection's
	// standbys. The latest query reads the connection's newest sample
	// and reports the maximum across its rows; the historical query
	// reports the same maximum for every sample, grouping on
	// (connection_id, collected_at) because the probe stamps every
	// standby's row from one run with the same collected_at. Both skip
	// rows whose sent_lsn or replay_lsn is NULL. The latest query picks
	// the newest sample before that filter, as replay_lag_seconds does
	// (GitHub issue #625): taking each pid's newest non-NULL row instead
	// kept a departed standby's lag in the live value for the whole
	// window. A primary with no standby has no row in either query, so
	// the baseline describes lag only while a standby is attached, which
	// is the only time the latest query has a value to score. See GitHub
	// issue #490.
	"pg_stat_replication.lag_bytes": {
		probeName: "pg_stat_replication",
		latestSQL: `
			WITH newest_sample AS (
				SELECT connection_id, MAX(collected_at) AS collected_at
				FROM metrics.pg_stat_replication
				WHERE collected_at > NOW() - INTERVAL '5 minutes'
				GROUP BY connection_id
			)
			SELECT r.connection_id,
			       MAX(` + replicationLagBytesExpr + `) as value,
			       r.collected_at
			FROM metrics.pg_stat_replication r
			JOIN newest_sample n
			  ON n.connection_id = r.connection_id
			 AND n.collected_at = r.collected_at
			WHERE r.sent_lsn IS NOT NULL
			  AND r.replay_lsn IS NOT NULL
			GROUP BY r.connection_id, r.collected_at
		`,
		scan: scanBasic,
		// Same reasoning as replay_lag_seconds: no row means no standby,
		// so the lag alert clears. See GitHub issue #407.
		clearWhenAbsent: true,
		absenceWindow:   5 * time.Minute,
	},

	"pg_replication_slots.retained_bytes": {
		probeName: "pg_replication_slots",
		latestSQL: `
			WITH recent_slots AS (
				SELECT connection_id,
				       slot_name,
				       retained_bytes,
				       collected_at,
				       ROW_NUMBER() OVER (
				           PARTITION BY connection_id, slot_name
				           ORDER BY collected_at DESC
				       ) as rn
				FROM metrics.pg_replication_slots
				WHERE collected_at > NOW() - INTERVAL '15 minutes'
				  AND retained_bytes IS NOT NULL
			)
			SELECT connection_id,
			       COALESCE(MAX(retained_bytes), 0)::float as value,
			       MAX(collected_at) as collected_at
			FROM recent_slots
			WHERE rn = 1
			GROUP BY connection_id
		`,
		scan: scanBasic,
		// Dropping every replication slot is the operator's usual remedy
		// for runaway WAL retention, and it leaves the probe with nothing
		// to store, so a missing row is the recovery signal. See GitHub
		// issue #407.
		clearWhenAbsent: true,
		absenceWindow:   15 * time.Minute,
	},

	// pg_replication_slots.inactive emits a single row per connection with
	// value=1 whenever the most recent sample for at least one replication
	// slot recorded in the last fifteen minutes has active=false. No row is
	// emitted for connections whose slots are all currently active, which
	// clears the matching `==` alert as soon as every slot recovers; that
	// is why the entry is clearWhenAbsent.
	//
	// The window is three times the probe's 300 second interval. It was
	// five minutes, exactly one interval, so a single late collection
	// emptied it, the cleaner read the empty result as recovery, and the
	// critical replication_slot_inactive alert cleared and re-fired on the
	// next sample. See GitHub issue #407.
	//
	// The latest-sample-per-slot reduction is essential: without it, a slot
	// that was inactive at t-4m but active at t-1m would still match the
	// active=false predicate against its older row and keep the alert
	// firing after recovery. DISTINCT ON (connection_id, slot_name) ordered
	// by collected_at DESC inside the freshness window selects exactly the
	// most recent sample for every slot, and a single connection with N
	// slots is reduced to one row regardless of how many of those slots
	// are inactive (the alert engine consumes one row per connection_id).
	//
	// The earlier implementation read from metrics.pg_stat_replication_slots
	// (a table that no migration creates) and inferred inactivity by an
	// application_name join against metrics.pg_stat_replication. That join
	// is unnecessary because metrics.pg_replication_slots.active mirrors
	// the source pg_replication_slots.active column directly, so the query
	// can decide inactivity from a single table.
	"pg_replication_slots.inactive": {
		probeName: "pg_replication_slots",
		latestSQL: `
			WITH latest_per_slot AS (
				SELECT DISTINCT ON (connection_id, slot_name)
				       connection_id, slot_name, active, collected_at
				FROM metrics.pg_replication_slots
				WHERE collected_at > NOW() - INTERVAL '15 minutes'
				ORDER BY connection_id, slot_name, collected_at DESC
			)
			SELECT connection_id,
			       1::float AS value,
			       MAX(collected_at) AS collected_at
			FROM latest_per_slot
			WHERE active = false
			GROUP BY connection_id
		`,
		scan:            scanBasic,
		clearWhenAbsent: true,
		absenceWindow:   15 * time.Minute,
	},

	// pg_replication_slots.inactive_count counts replication slots that
	// have active=false in the latest metrics.pg_replication_slots sample
	// for each connection. The COUNT(*) FILTER aggregate yields zero when
	// every slot is active (the alert clears) and the inactive count when
	// any slot has dropped its WAL receiver.
	//
	// The latest CTE only considers samples from the last fifteen minutes
	// (three 300 second probe intervals). Without the cutoff the newest
	// sample was whatever the table still held, so once the collector
	// stopped, or the connection stopped being monitored, the alert kept
	// firing on days-old data until retention purged the partition. A
	// connection whose slots have all been dropped stores no rows, so the
	// entry is clearWhenAbsent. See GitHub issue #407.
	//
	// The entry deliberately has no historical query, so SupportsBaselines
	// is false and the metric is excluded from baselines and anomaly
	// detection. It is a presence count that is almost always zero, like
	// pg_replication_slots.inactive, and the condition it counts is already
	// alerted on by the replication_slot_inactive rule on that metric. No
	// seeded rule reads inactive_count itself; the latest query stays for
	// user-defined rules. See GitHub issue #576.
	"pg_replication_slots.inactive_count": {
		probeName: "pg_replication_slots",
		latestSQL: `
			WITH latest AS (
				SELECT connection_id, MAX(collected_at) AS collected_at
				  FROM metrics.pg_replication_slots
				 WHERE collected_at > NOW() - INTERVAL '15 minutes'
				 GROUP BY connection_id
			)
			SELECT s.connection_id,
			       COUNT(*) FILTER (WHERE NOT s.active)::float AS value,
			       l.collected_at
			  FROM metrics.pg_replication_slots s
			  JOIN latest l
			    ON s.connection_id = l.connection_id
			   AND s.collected_at  = l.collected_at
			 WHERE s.collected_at > NOW() - INTERVAL '15 minutes'
			 GROUP BY s.connection_id, l.collected_at
		`,
		scan:            scanBasic,
		clearWhenAbsent: true,
		absenceWindow:   15 * time.Minute,
	},

	// pg_replication_slots.max_retained_bytes returns the maximum
	// retained_bytes across all replication slots in the latest sample
	// for each connection. retained_bytes is NUMERIC in the source table
	// to handle WAL retention values larger than int64; the cast to float
	// is safe for the threshold ranges the operator-facing alert rules
	// configure (1 GiB warning, 10 GiB critical).
	//
	// The fifteen minute cutoff on the latest CTE and the clearWhenAbsent
	// flag are there for the reasons given on inactive_count above. See
	// GitHub issue #407.
	"pg_replication_slots.max_retained_bytes": {
		probeName: "pg_replication_slots",
		latestSQL: `
			WITH latest AS (
				SELECT connection_id, MAX(collected_at) AS collected_at
				  FROM metrics.pg_replication_slots
				 WHERE collected_at > NOW() - INTERVAL '15 minutes'
				 GROUP BY connection_id
			)
			SELECT s.connection_id,
			       COALESCE(MAX(s.retained_bytes), 0)::float AS value,
			       l.collected_at
			  FROM metrics.pg_replication_slots s
			  JOIN latest l
			    ON s.connection_id = l.connection_id
			   AND s.collected_at  = l.collected_at
			 WHERE s.collected_at > NOW() - INTERVAL '15 minutes'
			 GROUP BY s.connection_id, l.collected_at
		`,
		scan:            scanBasic,
		clearWhenAbsent: true,
		absenceWindow:   15 * time.Minute,
	},

	// spock_exception_log.recent_count counts rows in the latest
	// metrics.spock_exception_log sample for each connection. The collector
	// re-evaluates a rolling 15-minute source-side window every probe cycle,
	// so the latest-sample count equals the live rolling-window count.
	// Counting only the latest sample (rather than across multiple samples)
	// avoids double-counting rows captured by overlapping cycles.
	//
	// The latest CTE constrains MAX(collected_at) to samples within the past
	// 5 minutes. Without the cutoff a stale-but-still-present sample (for
	// example, the source-side rolling window has drained but the probe
	// short-circuits Store on the empty result) keeps the alert active long
	// after the underlying condition resolves. Five minutes spans five
	// default 60-second probe cycles, which is enough headroom to absorb a
	// missed cycle without flapping but short enough that the alert clears
	// promptly when source rows age out of the rolling window.
	"spock_exception_log.recent_count": {
		probeName: "spock_exception_log",
		latestSQL: `
			WITH latest AS (
				SELECT connection_id, MAX(collected_at) AS collected_at
				  FROM metrics.spock_exception_log
				 WHERE collected_at > NOW() - INTERVAL '5 minutes'
				 GROUP BY connection_id
			)
			SELECT s.connection_id,
			       COUNT(*)::float AS value,
			       l.collected_at
			  FROM metrics.spock_exception_log s
			  JOIN latest l
			    ON s.connection_id = l.connection_id
			   AND s.collected_at  = l.collected_at
			 GROUP BY s.connection_id, l.collected_at
		`,
		scan: scanBasic,
		// The probe short-circuits Store on an empty result, so a connection
		// with no recent exceptions has no fresh sample and the query emits no
		// row: absence is how the alert clears. See GitHub issue #407.
		clearWhenAbsent: true,
		absenceWindow:   5 * time.Minute,
	},

	// spock_resolutions.recent_count mirrors spock_exception_log.recent_count
	// against the metrics.spock_resolutions table. The collector applies the
	// same rolling 15-minute source-side window to spock.resolutions, so the
	// latest-sample count equals the live rolling-window count.
	//
	// As with spock_exception_log.recent_count the latest CTE constrains
	// MAX(collected_at) to samples within the past 5 minutes so a stale
	// non-empty sample cannot keep an otherwise-resolved alert active after
	// the source-side rolling window has drained.
	"spock_resolutions.recent_count": {
		probeName: "spock_resolutions",
		latestSQL: `
			WITH latest AS (
				SELECT connection_id, MAX(collected_at) AS collected_at
				  FROM metrics.spock_resolutions
				 WHERE collected_at > NOW() - INTERVAL '5 minutes'
				 GROUP BY connection_id
			)
			SELECT s.connection_id,
			       COUNT(*)::float AS value,
			       l.collected_at
			  FROM metrics.spock_resolutions s
			  JOIN latest l
			    ON s.connection_id = l.connection_id
			   AND s.collected_at  = l.collected_at
			 GROUP BY s.connection_id, l.collected_at
		`,
		scan: scanBasic,
		// As for spock_exception_log.recent_count: no fresh sample means no
		// recent resolutions, so absence clears the alert. See GitHub issue
		// #407.
		clearWhenAbsent: true,
		absenceWindow:   5 * time.Minute,
	},

	"pg_stat_replication.standby_disconnected": {
		probeName: "pg_stat_replication",
		latestSQL: `
			WITH recent_standby AS (
				SELECT connection_id,
				       receiver_status,
				       collected_at,
				       ROW_NUMBER() OVER (PARTITION BY connection_id ORDER BY collected_at DESC) as rn
				FROM metrics.pg_stat_replication
				WHERE collected_at > NOW() - INTERVAL '5 minutes'
				  AND role = 'standby'
			)
			SELECT connection_id,
			       CASE WHEN receiver_status IS NULL THEN 1 ELSE 0 END::float as value,
			       collected_at
			FROM recent_standby
			WHERE rn = 1
			  AND receiver_status IS NULL
		`,
		scan: scanBasic,
		// The query emits a row only while receiver_status is NULL, so a
		// reconnected standby produces no row and the alert must clear on
		// absence. See GitHub issue #407.
		clearWhenAbsent: true,
		absenceWindow:   5 * time.Minute,
	},

	"pg_node_role.subscription_worker_down": {
		probeName: "pg_node_role",
		latestSQL: `
			WITH recent_node_role AS (
				SELECT connection_id,
				       subscription_count,
				       active_subscription_count,
				       collected_at,
				       ROW_NUMBER() OVER (PARTITION BY connection_id ORDER BY collected_at DESC) as rn
				FROM metrics.pg_node_role
				WHERE collected_at > NOW() - INTERVAL '15 minutes'
				  AND subscription_count > 0
			)
			SELECT connection_id,
			       1::float as value,
			       collected_at
			FROM recent_node_role
			WHERE rn = 1
			  AND active_subscription_count < subscription_count
		`,
		scan: scanBasic,
		// The query emits a row only while a subscription worker is down, so
		// absence is the recovery signal. The window is three times the
		// probe's 300 second interval; at the five minutes it used to be
		// it held a single sample, so one late collection emptied it and
		// the cleaner read that as recovery. See GitHub issue #407.
		clearWhenAbsent: true,
		absenceWindow:   15 * time.Minute,
	},

	"pg_stat_activity.blocked_count": {
		probeName: "pg_stat_activity",
		latestSQL: `
			SELECT connection_id,
			       COUNT(*)::float as value,
			       collected_at
			FROM metrics.pg_stat_activity
			WHERE wait_event_type = 'Lock'
			  AND backend_type = 'client backend'
			  AND (connection_id, collected_at) IN (
			      SELECT connection_id, MAX(collected_at)
			      FROM metrics.pg_stat_activity
			      WHERE collected_at > NOW() - INTERVAL '5 minutes'
			      GROUP BY connection_id
			  )
			GROUP BY connection_id, collected_at
		`,
		scan: scanBasic,
		// The COUNT runs over lock waiters only, so a connection with no
		// blocked backends emits no row; absence means nothing is blocked. See
		// GitHub issue #407.
		clearWhenAbsent: true,
		absenceWindow:   5 * time.Minute,
	},

	"pg_stat_activity.idle_in_transaction_seconds": {
		probeName: "pg_stat_activity",
		latestSQL: `
			SELECT connection_id,
			       COALESCE(MAX(EXTRACT(EPOCH FROM (collected_at - xact_start))), 0)::float as value,
			       collected_at
			FROM metrics.pg_stat_activity
			WHERE state = 'idle in transaction'
			  AND xact_start IS NOT NULL
			  AND backend_type = 'client backend'
			  AND (connection_id, collected_at) IN (
			      SELECT connection_id, MAX(collected_at)
			      FROM metrics.pg_stat_activity
			      WHERE collected_at > NOW() - INTERVAL '5 minutes'
			      GROUP BY connection_id
			  )
			GROUP BY connection_id, collected_at
		`,
		scan: scanBasic,
		// Rows exist only while some backend is idle in transaction, so a
		// connection with none emits no row and the alert clears on absence.
		// See GitHub issue #407.
		clearWhenAbsent: true,
		absenceWindow:   5 * time.Minute,
	},

	// The latest query emits a row only while some client backend waits
	// on a lock, and the historical query emits a row for exactly the
	// same samples with the same value, so the baseline describes the
	// lock waits this server typically sees, as the blocked_count and
	// idle_in_transaction_seconds baselines describe the samples in
	// which they are present. Filling the other samples with 0 would
	// make a wait typical of the server score as an outlier against a
	// baseline the latest query can never produce. See GitHub issue
	// #490.
	"pg_stat_activity.max_lock_wait_seconds": {
		probeName: "pg_stat_activity",
		latestSQL: `
			SELECT connection_id,
			       COALESCE(MAX(EXTRACT(EPOCH FROM (collected_at - query_start))), 0)::float as value,
			       collected_at
			FROM metrics.pg_stat_activity
			WHERE wait_event_type = 'Lock'
			  AND query_start IS NOT NULL
			  AND backend_type = 'client backend'
			  AND (connection_id, collected_at) IN (
			      SELECT connection_id, MAX(collected_at)
			      FROM metrics.pg_stat_activity
			      WHERE collected_at > NOW() - INTERVAL '5 minutes'
			      GROUP BY connection_id
			  )
			GROUP BY connection_id, collected_at
		`,
		scan: scanBasic,
		// Rows exist only while some backend waits on a lock, so absence means
		// nothing is waiting and the alert clears. See GitHub issue #407.
		clearWhenAbsent: true,
		absenceWindow:   5 * time.Minute,
	},

	"pg_stat_activity.max_query_duration_seconds": {
		probeName: "pg_stat_activity",
		latestSQL: `
			SELECT connection_id,
			       COALESCE(MAX(EXTRACT(EPOCH FROM (collected_at - query_start))), 0)::float as value,
			       collected_at
			FROM metrics.pg_stat_activity
			WHERE state = 'active'
			  AND query_start IS NOT NULL
			  AND backend_type = 'client backend'
			  AND (connection_id, collected_at) IN (
			      SELECT connection_id, MAX(collected_at)
			      FROM metrics.pg_stat_activity
			      WHERE collected_at > NOW() - INTERVAL '5 minutes'
			      GROUP BY connection_id
			  )
			GROUP BY connection_id, collected_at
		`,
		scan: scanBasic,
		// Rows exist only while some client backend is running a query, so an
		// idle server emits no row; the long-running query has finished and
		// the alert clears on absence. See GitHub issue #407.
		clearWhenAbsent: true,
		absenceWindow:   5 * time.Minute,
	},

	"pg_stat_activity.max_xact_duration_seconds": {
		probeName: "pg_stat_activity",
		latestSQL: `
			SELECT connection_id,
			       COALESCE(MAX(EXTRACT(EPOCH FROM (collected_at - xact_start))), 0)::float as value,
			       collected_at
			FROM metrics.pg_stat_activity
			WHERE xact_start IS NOT NULL
			  AND backend_type = 'client backend'
			  AND (connection_id, collected_at) IN (
			      SELECT connection_id, MAX(collected_at)
			      FROM metrics.pg_stat_activity
			      WHERE collected_at > NOW() - INTERVAL '5 minutes'
			      GROUP BY connection_id
			  )
			GROUP BY connection_id, collected_at
		`,
		scan: scanBasic,
		// Rows exist only while some client backend has an open transaction,
		// so absence means the long transaction has ended and the alert clears.
		// See GitHub issue #407.
		clearWhenAbsent: true,
		absenceWindow:   5 * time.Minute,
	},

	// Only tables with at least 10000 dead tuples are considered, on top
	// of the older floor of 1000 tuples in all. A percentage on its own
	// fired on small tables where a few thousand dead rows cost nothing
	// and autovacuum would reach them on its next pass anyway, and the
	// shipped threshold of 20 percent was exactly autovacuum's default
	// trigger, so the rule fired whenever autovacuum was about to do its
	// job. See GitHub issue #616.
	//
	// Both floors apply to each table's newest sample, after the
	// ROW_NUMBER, so a table that autovacuum has just cleaned drops out at
	// once instead of reporting an older sample from the window. A
	// database with no table over the floors emits no row, and that
	// absence is the recovery signal: after a vacuum most databases have
	// no qualifying table at all, so without clearWhenAbsent an alert
	// raised before the vacuum would stay active for ever.
	"pg_stat_all_tables.dead_tuple_percent": {
		probeName: "pg_stat_all_tables",
		latestSQL: `
			WITH recent_tables AS (
				SELECT connection_id,
				       database_name,
				       schemaname,
				       relname,
				       n_live_tup,
				       n_dead_tup,
				       collected_at,
				       ROW_NUMBER() OVER (
				           PARTITION BY connection_id, database_name, schemaname, relname
				           ORDER BY collected_at DESC
				       ) as rn
				FROM metrics.pg_stat_all_tables
				WHERE collected_at > NOW() - INTERVAL '15 minutes'
			),
			calculated AS (
				SELECT connection_id,
				       database_name,
				       schemaname,
				       relname,
				       (n_dead_tup::float / NULLIF(n_live_tup + n_dead_tup, 0)) * 100 as dead_pct,
				       collected_at
				FROM recent_tables
				WHERE rn = 1
				  AND (n_live_tup + n_dead_tup) >= 1000
				  AND n_dead_tup >= 10000
			),
			ranked AS (
				SELECT *,
				       ROW_NUMBER() OVER (
				           PARTITION BY connection_id, database_name
				           ORDER BY dead_pct DESC
				       ) as rank
				FROM calculated
			)
			SELECT connection_id,
			       database_name,
			       schemaname || '.' || relname as object_name,
			       dead_pct::float as value,
			       collected_at
			FROM ranked
			WHERE rank = 1
		`,
		scan:            scanWithDBObject,
		clearWhenAbsent: true,
		absenceWindow:   15 * time.Minute,
	},

	// The archiver counters live on metrics.pg_stat_wal, which the
	// collector populates from pg_stat_archiver and pg_stat_wal together;
	// there is no metrics.pg_stat_archiver table, so this query used to
	// fail with SQLSTATE 42P01 on every evaluation.
	//
	// The value is the number of archive failures observed in the last
	// hour, which is six samples at the probe's 600 second interval. Only
	// positive per-sample deltas are summed so a stats reset (failed_count
	// dropping back to zero) does not report a spurious burst of failures,
	// and connections with a single sample in the window report 0 rather
	// than dropping out of the result set entirely. See GitHub issue #406.
	"pg_stat_archiver.failed_count_delta": {
		probeName: "pg_stat_wal",
		latestSQL: `
			WITH archiver_data AS (
				SELECT connection_id,
				       failed_count,
				       collected_at,
				       LAG(failed_count) OVER (PARTITION BY connection_id ORDER BY collected_at) as prev_failed_count
				FROM metrics.pg_stat_wal
				WHERE collected_at > NOW() - INTERVAL '1 hour'
			)
			SELECT connection_id,
			       COALESCE(
			           SUM(GREATEST(failed_count - prev_failed_count, 0))
			               FILTER (WHERE prev_failed_count IS NOT NULL),
			           0)::float as value,
			       MAX(collected_at) as collected_at
			FROM archiver_data
			GROUP BY connection_id
		`,
		scan: scanBasic,
	},

	// The value is the number of requested (as opposed to timed)
	// checkpoints observed in the last hour. The previous query took the
	// largest increase between two consecutive samples inside a 15 minute
	// window, which at the probe's 600 second interval meant "requested
	// checkpoints in a single 10 minute sample" and additionally returned
	// no row at all whenever only one sample fell inside the window.
	//
	// Summing positive per-sample deltas over an hour gives a stable,
	// absolute count; negative deltas from a stats reset contribute zero,
	// and a connection with a single sample reports 0 instead of vanishing
	// from the result set. See GitHub issue #406.
	//
	// Servers in recovery are excluded. A standby replays the primary's
	// WAL, so its requested checkpoint (restartpoint) activity follows
	// the primary's write volume and every standby used to repeat the
	// primary's alert, which nobody can act on at the standby. See
	// GitHub issue #616. The collector fills metrics.pg_stat_checkpointer
	// from pg_stat_checkpointer on PostgreSQL 17 and later, and from
	// pg_stat_bgwriter before that with checkpoints_req aliased to
	// num_requested, so both sources land in this one table and the
	// exclusion, which works per connection, covers both.
	//
	// The recovery state is the newest metrics.pg_node_role sample in the
	// same hour; the pg_node_role probe records pg_is_in_recovery() every
	// 300 seconds by default. A connection with no such sample, because
	// that probe is disabled or has not run yet, is still evaluated, as
	// every connection was before. A standby emits no row, so the entry
	// clears when absent: otherwise a primary demoted to a standby with an
	// alert open would keep that alert for ever. On a primary absence
	// cannot stand for missing data, because one checkpointer sample in
	// the hour is enough to report a row, and the cleaner only trusts an
	// absence while the probe has collected inside the hour.
	//
	// The historical query feeds baselines with the same per-hour figure
	// in UTC hour buckets. Its LAG is partitioned by connection and
	// bucket, so each bucket's first sample has no predecessor, exactly
	// as the latest query's LAG starts inside its one hour window: taking
	// the delta over the whole lookback instead gave every bucket one more
	// delta than the live value (six against five at the probe's 600
	// second interval), and a perfectly steady server scored z = -3.33.
	// The filter sits inside the aggregate so a bucket whose only sample
	// has no predecessor reports 0, and each row
	// carries the number of raw samples it aggregates. It applies the
	// recovery exclusion per bucket, judging each hour by the newest
	// pg_node_role sample inside it, which is what the latest query would
	// have judged at the end of that hour; an hour with no role sample is
	// kept, as the latest query keeps a connection with none. Without the
	// exclusion a standby's restartpoint activity would land in baselines
	// that the latest query never scores against, the mismatch GitHub
	// issue #567 describes. See GitHub issue #490.
	"pg_stat_checkpointer.checkpoints_req_delta": {
		probeName: "pg_stat_checkpointer",
		latestSQL: `
			WITH checkpointer_data AS (
				SELECT connection_id,
				       num_requested,
				       collected_at,
				       LAG(num_requested) OVER (PARTITION BY connection_id ORDER BY collected_at) as prev_num_requested
				FROM metrics.pg_stat_checkpointer
				WHERE collected_at > NOW() - INTERVAL '1 hour'
			),
			latest_role AS (
				SELECT DISTINCT ON (connection_id)
				       connection_id,
				       is_in_recovery
				FROM metrics.pg_node_role
				WHERE collected_at > NOW() - INTERVAL '1 hour'
				ORDER BY connection_id, collected_at DESC
			)
			SELECT cd.connection_id,
			       COALESCE(
			           SUM(GREATEST(cd.num_requested - cd.prev_num_requested, 0))
			               FILTER (WHERE cd.prev_num_requested IS NOT NULL),
			           0)::float as value,
			       MAX(cd.collected_at) as collected_at
			FROM checkpointer_data cd
			WHERE NOT EXISTS (
			    SELECT 1
			    FROM latest_role r
			    WHERE r.connection_id = cd.connection_id
			      AND r.is_in_recovery
			)
			GROUP BY cd.connection_id
		`,
		scan:            scanBasic,
		clearWhenAbsent: true,
		absenceWindow:   time.Hour,
	},

	// The latest query reduces to the newest qualifying delta (at least
	// 10000 blocks moved) per connection and database. It used to return
	// every delta row in the fifteen minute window, about three per
	// database at the 300 second probe interval, with no ORDER BY. The
	// evaluator fires when any row violates whilst the cleaner stops at
	// the first row for the alert, so the same data could fire and clear
	// the alert in one cycle (violation in the newest interval) or latch
	// it (violation in the oldest). DISTINCT ON ... ORDER BY collected_at
	// DESC makes both sides read one value, the most recent. See GitHub
	// issue #407.
	//
	// An interval only qualifies if it also read at least 100 blocks per
	// second from outside shared buffers (blks_read over the time between
	// the two samples). A ratio alone fired on idle databases, where a
	// handful of reads out of a few thousand accesses gives a terrible
	// ratio that costs nothing. 100 blocks per second is about 800 KiB/s
	// at the default 8 KiB block size; blks_read also counts reads the
	// operating system's page cache served, so even in the worst case,
	// where every one reached storage, it is about 100 IOPS, a trivial
	// load for any current disk. Below that rate a low ratio has no
	// material I/O cost to act on. At the 300 second probe interval it
	// means at least 30000 reads, three times the 10000 block floor on
	// total accesses, which stays as a guard for very short intervals.
	// See GitHub issue #616.
	//
	// The newest interval that passes both gates decides the value, as it
	// did with the block floor alone, so one quiet interval on a busy
	// database does not drop it. A database with no qualifying interval in
	// the 15 minute window emits no row, and the entry clears when absent:
	// once the read rate falls, nothing about the cache is costing
	// anything and the alert should go, whereas without clearWhenAbsent
	// it stayed active until the next busy interval, which on a quiet
	// database might never come. The cleaner's probe freshness gate still
	// holds the alert when the collector stops collecting.
	"pg_stat_database.cache_hit_ratio": {
		probeName: "pg_stat_database",
		latestSQL: `
			WITH db_blocks AS (
				SELECT connection_id,
				       database_name,
				       blks_hit,
				       blks_read,
				       collected_at,
				       LAG(blks_hit) OVER (
				           PARTITION BY connection_id, database_name
				           ORDER BY collected_at
				       ) as prev_blks_hit,
				       LAG(blks_read) OVER (
				           PARTITION BY connection_id, database_name
				           ORDER BY collected_at
				       ) as prev_blks_read,
				       LAG(collected_at) OVER (
				           PARTITION BY connection_id, database_name
				           ORDER BY collected_at
				       ) as prev_collected_at
				FROM metrics.pg_stat_database
				WHERE collected_at > NOW() - INTERVAL '15 minutes'
				  AND datname IS NOT NULL
				  AND datname NOT LIKE 'template%'
			),
			deltas AS (
				SELECT connection_id,
				       database_name,
				       (blks_hit - prev_blks_hit) as delta_hit,
				       (blks_read - prev_blks_read) as delta_read,
				       collected_at
				FROM db_blocks
				WHERE prev_blks_hit IS NOT NULL
				  AND collected_at > prev_collected_at
				  AND (blks_hit - prev_blks_hit + blks_read - prev_blks_read) >= 10000
				  AND (blks_read - prev_blks_read) >=
				      100 * EXTRACT(EPOCH FROM (collected_at - prev_collected_at))
			)
			SELECT DISTINCT ON (connection_id, database_name)
			       connection_id,
			       database_name,
			       CASE
			           WHEN (delta_hit + delta_read) > 0
			           THEN (delta_hit::float / (delta_hit + delta_read)) * 100
			           ELSE 100
			       END as value,
			       collected_at
			FROM deltas
			ORDER BY connection_id, database_name, collected_at DESC
		`,
		scan:            scanWithDB,
		clearWhenAbsent: true,
		absenceWindow:   15 * time.Minute,
	},

	// The value is the number of deadlocks detected in the last hour, per
	// connection and database. The previous query took the largest
	// increase between two consecutive samples inside a 15 minute window,
	// so the figure depended on the probe interval and a connection with a
	// single sample in the window returned no row at all.
	//
	// Summing positive per-sample deltas over an hour gives an absolute
	// count that does not change when the probe interval does; negative
	// deltas from a stats reset contribute zero, and a connection with a
	// single sample reports 0 instead of vanishing from the result set.
	// The historical query feeds baselines with the same per-hour figure,
	// one row per connection, database and hour bucket. Its LAG is
	// partitioned by connection, database and bucket for the reason given
	// for checkpoints_req_delta above; differencing across the whole
	// lookback gave every bucket one more delta than the live value
	// (twelve against eleven at the probe's 300 second interval), biasing
	// the baseline upward so a steady server scored low (GitHub issue
	// #639). Both queries filter inside the aggregate rather than in a
	// WHERE clause, so a bucket whose only sample has no predecessor
	// reports 0 instead of disappearing, which matters for a newly
	// onboarded connection. The buckets are cut with date_trunc on the
	// UTC value of collected_at because the collector stores UTC and the
	// alerter's session TimeZone is whatever the server GUC says. Each
	// row also carries the number of raw samples it aggregates, so
	// baseline warmup still counts samples rather than buckets. See
	// GitHub issue #409.
	"pg_stat_database.deadlocks_delta": {
		probeName: "pg_stat_database",
		latestSQL: `
			WITH db_deadlocks AS (
				SELECT connection_id,
				       database_name,
				       deadlocks,
				       collected_at,
				       LAG(deadlocks) OVER (
				           PARTITION BY connection_id, database_name
				           ORDER BY collected_at
				       ) as prev_deadlocks
				FROM metrics.pg_stat_database
				WHERE collected_at > NOW() - INTERVAL '1 hour'
				  AND datname IS NOT NULL
				  AND datname NOT LIKE 'template%'
			)
			SELECT connection_id,
			       database_name,
			       COALESCE(
			           SUM(GREATEST(deadlocks - prev_deadlocks, 0))
			               FILTER (WHERE prev_deadlocks IS NOT NULL),
			           0)::float as value,
			       MAX(collected_at) as collected_at
			FROM db_deadlocks
			GROUP BY connection_id, database_name
		`,
		scan: scanWithDB,
	},

	// The value is the number of temporary files created in the last
	// hour, per connection and database. Same shape and reasoning as the
	// deadlocks entry above, including the hourly historical buckets, the
	// LAG partitioned by bucket, the UTC truncation and the per-bucket
	// sample count: the per-sample MAX() over 15 minutes depended on the
	// probe interval and dropped single-sample connections. See GitHub
	// issue #409.
	"pg_stat_database.temp_files_delta": {
		probeName: "pg_stat_database",
		latestSQL: `
			WITH db_temp_files AS (
				SELECT connection_id,
				       database_name,
				       temp_files,
				       collected_at,
				       LAG(temp_files) OVER (
				           PARTITION BY connection_id, database_name
				           ORDER BY collected_at
				       ) as prev_temp_files
				FROM metrics.pg_stat_database
				WHERE collected_at > NOW() - INTERVAL '1 hour'
				  AND datname IS NOT NULL
				  AND datname NOT LIKE 'template%'
			)
			SELECT connection_id,
			       database_name,
			       COALESCE(
			           SUM(GREATEST(temp_files - prev_temp_files, 0))
			               FILTER (WHERE prev_temp_files IS NOT NULL),
			           0)::float as value,
			       MAX(collected_at) as collected_at
			FROM db_temp_files
			GROUP BY connection_id, database_name
		`,
		scan: scanWithDB,
	},

	// The value is the number of queryids whose mean execution time over
	// the most recent probe interval exceeded 1000 ms, counted once for
	// the whole server. The query used to test
	// pg_stat_statements.mean_exec_time, which is a lifetime average
	// since the last pg_stat_statements_reset(): a query that ran slowly
	// once kept the count elevated for ever, whether or not it ran again,
	// and the alert cleared only on a manual stats reset or eviction.
	//
	// The metric is server-wide because pg_stat_statements is. The view
	// reads one shared hash table for the whole cluster, so collectors
	// before GitHub issue #762 stored the same counters once for every
	// database they probed that has the extension installed, differing
	// only in the database_name they connected through, and such rows
	// stay in retention; the statement's own database is its dbid. The
	// count used to be grouped by that probing name, so every such
	// database reported the cluster's figure and an alert on it fired
	// once per database. The probe cannot simply filter on its own dbid
	// instead, because it only runs where the extension is installed and
	// where the monitoring role may connect: the extension is commonly
	// installed in one database alone, and the statements of every other
	// database would then never be collected at all. See GitHub issue
	// #640.
	//
	// samples therefore keeps one copy of each counter per collection,
	// the one stored under the lowest database_name so that the choice is
	// stable, as the server's Top Queries aggregation does. Its sort
	// order is a prefix-compatible match for the identity window, so the
	// planner sorts the rows once for both.
	//
	// The interval mean is delta(total_exec_time) / delta(calls) between
	// the newest sample in the fifteen minute window (three samples at the
	// 300 second probe interval) and the sample before it. The LEAD runs
	// within each statement identity (queryid plus userid, dbid and
	// toplevel), because each identity is its own counter that a reset
	// can zero independently and differencing across them subtracts one
	// identity's counter from another's. The ROW_NUMBER shares the
	// identity window, so the whole window is sorted once: ordering
	// descending and reading the predecessor with LEAD rather than
	// ordering ascending and reading it with LAG costs one WindowAgg and
	// one sort instead of two. An identity whose calls did not increase
	// contributes nothing, which skips statements that never ran in the
	// interval and statements whose counters were reset (calls fell),
	// and a queryid with no executing identity has a NULL mean that the
	// FILTER does not count. COUNT(*) FILTER over every queryid seen in
	// the newest samples means a server with statements but no slow ones
	// reports 0 rather than disappearing from the result set. See GitHub
	// issue #407.
	//
	// The historical query rebuilds the same figure for every sample from
	// the same one copy per counter: each identity's sample is paired with
	// that identity's previous sample by LAG, the interval means are taken
	// per queryid, and the slow ones are counted per connection and
	// collected_at. The pair only counts when the previous sample is less
	// than fifteen minutes older, which is the bound the latest query's
	// window puts on the pair it can see, so an interval spanning a
	// collection gap feeds the baseline exactly when it could have
	// produced a live value. It scans up to the probe's seven day
	// retention of the table in one window sort, which is acceptable for
	// a query that runs once per baseline cycle. See GitHub issue #490.
	"pg_stat_statements.slow_query_count": {
		probeName: "pg_stat_statements",
		latestSQL: `
			WITH samples AS (
				SELECT DISTINCT ON (connection_id, queryid, userid, dbid,
				                    toplevel, collected_at)
				       connection_id,
				       queryid,
				       userid,
				       dbid,
				       toplevel,
				       calls,
				       total_exec_time,
				       collected_at
				FROM metrics.pg_stat_statements
				WHERE collected_at > NOW() - INTERVAL '15 minutes'
				ORDER BY connection_id, queryid, userid, dbid, toplevel,
				         collected_at DESC, database_name
			),
			ranked AS (
				SELECT connection_id,
				       queryid,
				       calls,
				       total_exec_time,
				       collected_at,
				       ROW_NUMBER() OVER identity as rn,
				       LEAD(calls) OVER identity as prev_calls,
				       LEAD(total_exec_time) OVER identity as prev_total_exec_time
				FROM samples
				WINDOW identity AS (
				    PARTITION BY connection_id, queryid, userid, dbid, toplevel
				    ORDER BY collected_at DESC
				)
			),
			newest AS (
				SELECT connection_id,
				       queryid,
				       collected_at,
				       CASE WHEN calls > prev_calls
				            THEN calls - prev_calls END as delta_calls,
				       CASE WHEN calls > prev_calls
				            THEN total_exec_time - prev_total_exec_time END as delta_exec_time
				FROM ranked
				WHERE rn = 1
			),
			per_query AS (
				SELECT connection_id,
				       queryid,
				       SUM(delta_exec_time) / NULLIF(SUM(delta_calls), 0) as interval_mean_ms,
				       MAX(collected_at) as collected_at
				FROM newest
				GROUP BY connection_id, queryid
			)
			SELECT connection_id,
			       COUNT(*) FILTER (WHERE interval_mean_ms > 1000)::float as value,
			       MAX(collected_at) as collected_at
			FROM per_query
			GROUP BY connection_id
		`,
		scan: scanBasic,
	},

	// The system_stats extension only populates processor_time_percent on
	// Windows; on Linux the column is NULL, so coalescing it to zero made
	// the cpu_usage_high rule read 0% on a fully saturated host and never
	// fire. The value is now the first of three expressions that yields a
	// number: the Windows processor time, the Linux busy percentage
	// derived from idle_mode_percent, or the sum of the individual Linux
	// busy buckets. The result is clamped to 0-100 so a partial row cannot
	// produce a nonsensical percentage. See GitHub issue #406.
	"pg_sys_cpu_usage_info.processor_time_percent": {
		probeName: "pg_sys_cpu_usage_info",
		latestSQL: `
			SELECT connection_id,
			       ` + cpuBusyPercentExpr + ` as value,
			       collected_at
			FROM (
			    SELECT DISTINCT ON (connection_id) *
			    FROM metrics.pg_sys_cpu_usage_info
			    WHERE collected_at > NOW() - INTERVAL '15 minutes'
			    ORDER BY connection_id, collected_at DESC
			) latest
		`,
		scan: scanBasic,
	},

	"pg_sys_disk_info.used_percent": {
		probeName: "pg_sys_disk_info",
		latestSQL: `
			WITH recent_disk AS (
				SELECT connection_id,
				       mount_point,
				       total_space,
				       used_space,
				       collected_at,
				       ROW_NUMBER() OVER (
				           PARTITION BY connection_id, mount_point
				           ORDER BY collected_at DESC
				       ) as rn
				FROM metrics.pg_sys_disk_info
				WHERE collected_at > NOW() - INTERVAL '15 minutes'
				  AND total_space > 0
				  AND ` + pseudoFilesystemExclusion + `
			)
			SELECT connection_id,
			       MAX((used_space::float / total_space) * 100)::float as value,
			       MAX(collected_at) as collected_at
			FROM recent_disk
			WHERE rn = 1
			GROUP BY connection_id
		`,
		scan: scanBasic,
	},

	"pg_sys_load_avg_info.load_avg_fifteen_minutes": {
		probeName: "pg_sys_load_avg_info",
		latestSQL: `
			SELECT connection_id,
			       COALESCE(load_avg_fifteen_minutes, 0)::float as value,
			       collected_at
			FROM (
			    SELECT DISTINCT ON (connection_id)
			           connection_id, load_avg_fifteen_minutes, collected_at
			    FROM metrics.pg_sys_load_avg_info
			    WHERE collected_at > NOW() - INTERVAL '15 minutes'
			    ORDER BY connection_id, collected_at DESC
			) latest
		`,
		scan: scanBasic,
	},

	// system_stats reports used_memory on Linux as MemTotal - MemFree,
	// which counts reclaimable page cache as used (issue #997), so the
	// percentage is total less the collector's available_memory estimate
	// (free plus cache), falling back to used_memory where that is NULL.
	// On Windows, where only total_page_file is non-NULL, free_memory is
	// already the available figure and cache_total overlaps it, so rows
	// stored before the collector learnt that take free_memory instead.
	// The result is clamped to [0, total_memory] as a backstop, and the
	// available figure is clamped before it is subtracted, so that values
	// from a misbehaving monitored server cannot overflow BIGINT and fail
	// the query for every connection. pkg/anomaly's historicalSQL for
	// this metric uses the same rule.
	"pg_sys_memory_info.used_percent": {
		probeName: "pg_sys_memory_info",
		latestSQL: `
			SELECT connection_id,
			       CASE
			           WHEN total_memory > 0
			           THEN (CASE
			                     WHEN avail IS NOT NULL AND total_memory IS NOT NULL THEN CASE
			                         WHEN avail >= total_memory THEN 0
			                         WHEN avail <= 0 THEN total_memory
			                         ELSE total_memory - avail
			                     END
			                     WHEN used_memory < 0 THEN 0
			                     WHEN used_memory > total_memory THEN total_memory
			                     ELSE used_memory
			                 END::float / total_memory) * 100
			           ELSE 0
			       END as value,
			       collected_at
			FROM (
			    SELECT DISTINCT ON (connection_id)
			           connection_id, total_memory,
			           used_memory,
			           CASE
			               WHEN total_page_file IS NOT NULL THEN free_memory
			               ELSE available_memory
			           END AS avail,
			           collected_at
			    FROM metrics.pg_sys_memory_info
			    WHERE collected_at > NOW() - INTERVAL '15 minutes'
			    ORDER BY connection_id, collected_at DESC
			) latest
		`,
		scan: scanBasic,
	},

	// The value is the transaction ID age of the oldest database on the
	// connection, template databases included, expressed as a percentage
	// of the 2^31-1 wraparound limit.
	//
	// Templates must be counted. Wraparound is decided by the oldest
	// datfrozenxid in the cluster, and template0 has datallowconn = false
	// so autovacuum only reaches it on the anti-wraparound path; with
	// autovacuum disabled it is precisely the database that ages while
	// every user database stays fresh. Filtering templates out therefore
	// let the rule stay silent until the server began refusing writes.
	// The dashboard's XID Age tile counts templates for the same reason.
	//
	// The query previously joined metrics.pg_stat_all_tables against
	// pg_settings, discarded both, and returned the literal 50.0, so the
	// transaction_wraparound rule reported a constant regardless of the
	// real age. metrics.pg_stat_all_tables carries no frozen-xid column,
	// so the value is read from metrics.pg_database.age_datfrozenxid,
	// which the pg_database probe collects every 300 seconds. See GitHub
	// issue #406.
	"age_percent": {
		probeName: "pg_database",
		latestSQL: `
			WITH latest_ages AS (
				SELECT DISTINCT ON (connection_id, datname)
				       connection_id,
				       datname,
				       age_datfrozenxid,
				       collected_at
				FROM metrics.pg_database
				WHERE collected_at > NOW() - INTERVAL '1 hour'
				  AND age_datfrozenxid IS NOT NULL
				ORDER BY connection_id, datname, collected_at DESC
			)
			SELECT connection_id,
			       MAX(age_datfrozenxid::float / 2147483647.0 * 100)::float as value,
			       MAX(collected_at) as collected_at
			FROM latest_ages
			GROUP BY connection_id
		`,
		scan: scanBasic,
	},

	// The autovacuum settings are read from the newest pg_settings row per
	// connection and setting name rather than from a one-hour window. The
	// window meant the LEFT JOIN found nothing on any server whose
	// settings had been stable for an hour, so the COALESCE defaults of 50
	// and 0.2 applied and tuned autovacuum_vacuum_threshold and
	// autovacuum_vacuum_scale_factor values were ignored. See GitHub issue
	// #406.
	//
	// A table only counts once it has been past its autovacuum trigger
	// (n_dead_tup over threshold + scale_factor * n_live_tup) in every
	// sample for at least the last 30 minutes. Judging the newest sample
	// alone fired whenever a busy table crossed its trigger in the few
	// minutes before autovacuum's next naptime pass picked it up, which is
	// autovacuum working as designed rather than not running. See GitHub
	// issue #616.
	//
	// The query reads an hour of samples, twelve at the 300 second
	// pg_stat_all_tables interval, so the 30 minute mark is covered for
	// any probe interval up to 30 minutes. Per table it then requires:
	//
	//   - a sample in the last 15 minutes, so dropped or no longer
	//     collected tables fall out;
	//   - every sample after the mark (NOW() - 30 minutes) to be past the
	//     trigger (past_since_mark);
	//   - the newest sample at or before the mark to be past the trigger
	//     as well (past_at_mark). Without it a table first seen past the
	//     trigger ten minutes ago, or one whose history only starts inside
	//     the last 30 minutes, would pass on a short run of samples. A
	//     table with no sample at or before the mark has no evidence that
	//     the condition has lasted 30 minutes, so it is not counted yet.
	//
	// Every sample is judged against the connection's current autovacuum
	// settings, which is the trigger autovacuum itself applies now. The
	// value is still the hours since the newest sample's last_autovacuum.
	"table_last_autovacuum_hours": {
		probeName: "pg_stat_all_tables",
		latestSQL: `
			WITH table_samples AS (
				SELECT connection_id,
				       database_name,
				       schemaname,
				       relname,
				       n_live_tup,
				       n_dead_tup,
				       last_autovacuum,
				       collected_at
				FROM metrics.pg_stat_all_tables
				WHERE collected_at > NOW() - INTERVAL '1 hour'
				  AND schemaname NOT IN ('pg_catalog', 'pg_toast', 'information_schema')
			),
			latest_av_settings AS (
				SELECT DISTINCT ON (connection_id, name)
				       connection_id, name, setting
				FROM metrics.pg_settings
				WHERE name IN ('autovacuum_vacuum_threshold', 'autovacuum_vacuum_scale_factor')
				ORDER BY connection_id, name, collected_at DESC
			),
			av_settings AS (
				SELECT connection_id,
				       MAX(setting::float) FILTER (
				           WHERE name = 'autovacuum_vacuum_threshold') as av_threshold,
				       MAX(setting::float) FILTER (
				           WHERE name = 'autovacuum_vacuum_scale_factor') as av_scale_factor
				FROM latest_av_settings
				GROUP BY connection_id
			),
			judged AS (
				SELECT t.connection_id,
				       t.database_name,
				       t.schemaname,
				       t.relname,
				       t.last_autovacuum,
				       t.collected_at,
				       t.n_dead_tup > (COALESCE(s.av_threshold, 50) + COALESCE(s.av_scale_factor, 0.2) * t.n_live_tup) as past_trigger
				FROM table_samples t
				LEFT JOIN av_settings s ON t.connection_id = s.connection_id
			),
			sustained AS (
				SELECT connection_id,
				       database_name,
				       schemaname,
				       relname,
				       MAX(collected_at) as collected_at,
				       (array_agg(last_autovacuum ORDER BY collected_at DESC))[1] as last_autovacuum,
				       bool_and(past_trigger) FILTER (
				           WHERE collected_at > NOW() - INTERVAL '30 minutes') as past_since_mark,
				       (array_agg(past_trigger ORDER BY collected_at DESC) FILTER (
				           WHERE collected_at <= NOW() - INTERVAL '30 minutes'))[1] as past_at_mark
				FROM judged
				GROUP BY connection_id, database_name, schemaname, relname
			),
			exceeding AS (
				SELECT connection_id,
				       database_name,
				       schemaname,
				       relname,
				       EXTRACT(EPOCH FROM (NOW() - COALESCE(last_autovacuum, '1970-01-01'::timestamptz))) / 3600 as hours_since_vacuum,
				       collected_at
				FROM sustained
				WHERE collected_at > NOW() - INTERVAL '15 minutes'
				  AND past_since_mark
				  AND past_at_mark
			),
			ranked AS (
				SELECT *,
				       ROW_NUMBER() OVER (
				           PARTITION BY connection_id, database_name
				           ORDER BY hours_since_vacuum DESC
				       ) as rank
				FROM exceeding
			)
			SELECT connection_id,
			       database_name,
			       schemaname || '.' || relname as object_name,
			       hours_since_vacuum::float as value,
			       collected_at
			FROM ranked
			WHERE rank = 1
		`,
		scan: scanWithDBObject,
		// The exceeding CTE keeps only tables whose dead tuples have stayed
		// over the autovacuum threshold, so once autovacuum has caught up the
		// database emits no row; absence is the recovery signal. See GitHub
		// issue #407.
		clearWhenAbsent: true,
		absenceWindow:   15 * time.Minute,
	},
})

// withBaselineQueries fills historicalSQL and historicalScan on every
// registry entry that pkg/anomaly defines a historical query for, and
// returns the registry. A definition with no registry entry is ignored
// here; TestRegistryMatchesSharedBaselineDefinitions reports it.
func withBaselineQueries(registry map[string]metricQueryConfig) map[string]metricQueryConfig {
	for _, def := range anomaly.BaselineMetrics() {
		cfg, ok := registry[def.Name]
		if !ok {
			continue
		}
		cfg.historicalSQL = def.HistoricalSQL
		cfg.historicalScan = def.HistoricalScan
		registry[def.Name] = cfg
	}
	return registry
}
