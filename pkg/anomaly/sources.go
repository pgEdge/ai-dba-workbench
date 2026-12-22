/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

package anomaly

import (
	"sort"
	"strings"
)

// QuerySource names a probe and the query_metrics columns of it that an
// alert metric's value comes from.
type QuerySource struct {
	Probe   string
	Columns []string
}

// MetricSource says where an alert metric's value comes from. Alert
// metric names such as pg_stat_database.deadlocks_delta read as a probe
// and one of its columns, but the alerter computes them from probe rows,
// so tools that show them to a model say what to query instead.
type MetricSource struct {
	// Query holds the probe columns query_metrics returns that the
	// value is computed from; empty when query_metrics has none.
	Query []QuerySource

	// Nearest marks Query as a stored stand-in that tracks the metric
	// rather than the columns it is computed from.
	Nearest bool

	// From says briefly how the value is derived, or, with an empty
	// Query, what the alerter computes it from.
	From string
}

// String renders the source in one short phrase, such as
// "pg_stat_database:deadlocks (hourly increase)" or
// "none (pg_stat_activity rows)".
func (s MetricSource) String() string {
	if len(s.Query) == 0 {
		return "none (" + s.From + ")"
	}
	refs := make([]string, len(s.Query))
	for i, q := range s.Query {
		refs[i] = q.Probe + ":" + strings.Join(q.Columns, ",")
	}
	out := strings.Join(refs, " + ")
	if s.Nearest {
		out = "~" + out
	}
	if s.From != "" {
		out += " (" + s.From + ")"
	}
	return out
}

// Source returns where an alert metric's value comes from. ok is false
// for a name the alerter does not compute, such as a user-defined one.
func Source(name string) (MetricSource, bool) {
	s, ok := metricSources[name]
	return s, ok
}

// SourceMetrics returns every alert metric name that has a source,
// sorted.
func SourceMetrics() []string {
	names := make([]string, 0, len(metricSources))
	for name := range metricSources {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// q builds a QuerySource.
func q(probe string, columns ...string) QuerySource {
	return QuerySource{Probe: probe, Columns: columns}
}

// metricSources covers every metric the alerter evaluates: each entry
// of its metric registry (alerter/src/internal/database), which
// TestRegistryMetricsHaveSources enforces, plus the probe health
// metrics its engine computes itself. Every Query column must be one
// query_metrics returns for that probe, which
// TestMetricSourcesAreQueryMetricsColumns_Integration in the server's
// metrics package checks against the collector schema.
var metricSources = map[string]MetricSource{
	"age_percent": {Query: []QuerySource{q("pg_database", "age_datfrozenxid")},
		From: "oldest as % of 2^31"},
	"connection_utilization_percent": {Nearest: true,
		Query: []QuerySource{q("pg_stat_database", "numbackends"), q("pg_server_info", "max_connections")},
		From:  "client backends / max_connections"},
	"pg_node_role.subscription_worker_down": {
		Query: []QuerySource{q("pg_node_role", "subscription_count", "active_subscription_count")},
		From:  "1 when active < total"},
	"pg_replication_slots.inactive": {From: "pg_replication_slots active flag"},
	"pg_replication_slots.inactive_count": {
		From: "pg_replication_slots active flag"},
	"pg_replication_slots.max_retained_bytes": {
		Query: []QuerySource{q("pg_replication_slots", "retained_bytes")}, From: "max over slots"},
	"pg_replication_slots.retained_bytes": {
		Query: []QuerySource{q("pg_replication_slots", "retained_bytes")}},
	"pg_settings.max_connections": {Query: []QuerySource{q("pg_server_info", "max_connections")}},
	"pg_settings.tls_hybrid_kex_missing": {
		From: "pg_settings ssl, ssl_groups and server_version_num; 1 when PG 18 lacks a hybrid group"},
	"pg_settings.tls_hybrid_kex_needs_upgrade": {
		From: "pg_settings ssl and server_version_num; 1 when PG 17 or earlier"},
	"pg_settings.tls_min_protocol_below_13": {
		From: "pg_settings ssl and ssl_min_protocol_version; 1 when below TLSv1.3"},
	"pg_stat_activity.blocked_count": {
		From: "pg_stat_activity rows waiting on a lock"},
	"pg_stat_activity.count": {Nearest: true,
		Query: []QuerySource{q("pg_stat_database", "numbackends")},
		From:  "count of pg_stat_activity client backends"},
	"pg_stat_activity.idle_in_transaction_seconds": {
		From: "pg_stat_activity xact_start"},
	"pg_stat_activity.max_lock_wait_seconds": {
		From: "pg_stat_activity query_start"},
	"pg_stat_activity.max_query_duration_seconds": {
		From: "pg_stat_activity query_start"},
	"pg_stat_activity.max_xact_duration_seconds": {
		From: "pg_stat_activity xact_start"},
	"pg_stat_all_tables.dead_tuple_percent": {
		Query: []QuerySource{q("pg_stat_all_tables", "n_dead_tup", "n_live_tup")}},
	"pg_stat_archiver.failed_count_delta": {
		Query: []QuerySource{q("pg_stat_wal", "failed_count")}, From: "hourly increase"},
	"pg_stat_checkpointer.checkpoints_req_delta": {
		Query: []QuerySource{q("pg_stat_checkpointer", "num_requested")}, From: "hourly increase"},
	"pg_stat_connection_security.tls_below_13_count": {
		From: "pg_stat_connection_security ssl_version; sessions on TLSv1.2 or older"},
	"pg_stat_connection_security.unencrypted_network_count": {
		From: "pg_stat_connection_security ssl and gss_encrypted with pg_stat_activity; non-loopback TCP sessions without encryption"},
	"pg_stat_database.cache_hit_ratio": {
		Query: []QuerySource{q("pg_stat_database", "blks_hit", "blks_read")}},
	"pg_stat_database.deadlocks_delta": {
		Query: []QuerySource{q("pg_stat_database", "deadlocks")}, From: "hourly increase"},
	"pg_stat_database.temp_files_delta": {
		Query: []QuerySource{q("pg_stat_database", "temp_files")}, From: "hourly increase"},
	"pg_stat_replication.lag_bytes": {Nearest: true,
		Query: []QuerySource{q("pg_stat_replication", "replay_lag")},
		From:  "sent_lsn - replay_lsn, not stored"},
	"pg_stat_replication.replay_lag_seconds": {
		Query: []QuerySource{q("pg_stat_replication", "replay_lag")}},
	"pg_stat_replication.standby_disconnected": {
		From: "pg_stat_replication receiver_status"},
	"pg_stat_statements.slow_query_count": {
		Query: []QuerySource{q("pg_stat_statements", "calls", "total_exec_time")},
		From:  "queries with mean > 1s"},
	"pg_sys_cpu_usage_info.processor_time_percent": {
		Query: []QuerySource{q("pg_sys_cpu_usage_info", "processor_time_percent", "idle_mode_percent")}},
	"pg_sys_disk_info.used_percent": {
		Query: []QuerySource{q("pg_sys_disk_info", "used_space", "total_space")}},
	"pg_sys_load_avg_info.load_avg_fifteen_minutes": {
		Query: []QuerySource{q("pg_sys_load_avg_info", "load_avg_fifteen_minutes")}},
	"pg_sys_memory_info.used_percent": {
		Query: []QuerySource{q("pg_sys_memory_info", "available_memory", "free_memory", "total_page_file", "used_memory", "total_memory")}},
	"probe_available":       {From: "collector probe health"},
	"probe_staleness_ratio": {From: "collector probe health"},
	"spock_exception_log.recent_count": {
		From: "spock_exception_log rows"},
	"spock_resolutions.recent_count": {From: "spock_resolutions rows"},
	"table_last_autovacuum_hours": {
		From: "pg_stat_all_tables last_autovacuum"},
}
