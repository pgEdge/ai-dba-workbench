/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

package tools

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

// replicationCols are the metric columns of metrics.pg_stat_replication.
var replicationCols = []string{"write_lag", "flush_lag", "replay_lag", "sync_priority",
	"receiver_pid", "receive_start_tli", "received_tli"}

// databaseCols are the metric columns of metrics.pg_stat_database.
var databaseCols = []string{"numbackends", "xact_commit", "xact_rollback", "blks_read",
	"blks_hit", "tup_returned", "tup_fetched", "tup_inserted", "tup_updated", "tup_deleted",
	"conflicts", "temp_files", "temp_bytes", "deadlocks", "checksum_failures",
	"blk_read_time", "blk_write_time", "session_time", "active_time",
	"idle_in_transaction_time", "sessions", "sessions_abandoned", "sessions_fatal",
	"sessions_killed"}

// probeNames is a subset of the probe catalog.
var probeNames = []string{"pg_database", "pg_replication_slots", "pg_settings",
	"pg_stat_activity", "pg_stat_database", "pg_stat_replication", "pg_stat_wal"}

// manyNames returns n names, more than validNamesListAll when n is.
func manyNames(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("col_%02d", i)
	}
	return out
}

func TestClosestNames(t *testing.T) {
	tests := []struct {
		name  string
		given []string
		valid []string
		n     int
		want  []string
	}{
		{"containing name first", []string{"deadlocks_delta"}, []string{"blks_hit", "deadlocks", "conflicts"}, 3,
			[]string{"deadlocks", "blks_hit", "conflicts"}},
		{"contained name first", []string{"replication"}, probeNames, 2,
			[]string{"pg_stat_replication", "pg_replication_slots"}},
		{"shared word before distance", []string{"cache_hit_ratio"}, []string{"active_time", "blks_hit", "blks_read"}, 3,
			[]string{"blks_hit", "active_time", "blks_read"}},
		{"shared word ties broken by suffix distance", []string{"lag_bytes"}, replicationCols, 3,
			[]string{"flush_lag", "replay_lag", "write_lag"}},
		{"prefix does not count against a match", []string{"replication_lag"}, []string{"pg_wal_replication", "pg_replication_zzzzzz"}, 1,
			[]string{"pg_wal_replication"}},
		{"name order breaks a full tie", []string{"zzz"}, []string{"b_qqq", "a_qqq"}, 2,
			[]string{"a_qqq", "b_qqq"}},
		{"case-insensitive", []string{"DEADLOCKS"}, []string{"blks_hit", "deadlocks"}, 1,
			[]string{"deadlocks"}},
		{"short names never count as contained", []string{"x"}, []string{"b_lag", "a_lag"}, 2,
			[]string{"a_lag", "b_lag"}},
		{"several given names take turns", []string{"cache_hit_ratio", "deadlocks_delta"}, databaseCols, 3,
			[]string{"blks_hit", "deadlocks", "active_time"}},
		{"a name two given names share is listed once", []string{"deadlocks_delta", "deadlocks_total"}, []string{"deadlocks", "conflicts"}, 2,
			[]string{"deadlocks", "conflicts"}},
		{"n above the count returns every name", []string{"lag"}, []string{"b_lag", "a_lag"}, 5,
			[]string{"a_lag", "b_lag"}},
		{"no given name ranks by name", nil, []string{"b", "a"}, 2, []string{"a", "b"}},
		{"no valid names", []string{"lag"}, nil, 3, []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := closestNames(tt.given, tt.valid, tt.n)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("closestNames(%q, %d) = %q, want %q", tt.given, tt.n, got, tt.want)
			}
		})
	}
}

func TestValidNamesSentence(t *testing.T) {
	full := manyNames(validNamesListAll)
	over := append(manyNames(validNamesListAll+4), "deadlocks")
	tests := []struct {
		name  string
		given []string
		valid []string
		want  []string
		not   []string
	}{
		{"short list in full, closest first", []string{"lag_bytes"}, replicationCols,
			[]string{"Valid metrics for p, closest first: flush_lag, replay_lag, write_lag, ", "receiver_pid."}, nil},
		{"exactly the limit is listed in full", []string{"col_39"}, full,
			[]string{"Valid metrics for p, closest first: col_39, ", "col_00"}, []string{"closest of"}},
		{"over the limit lists the closest with the total", []string{"deadlocks_delta"}, over,
			[]string{fmt.Sprintf("The %d closest of %d valid metrics for p: deadlocks, col_00, ", validNamesClosest, len(over)), "(see the rest)."},
			[]string{"col_43"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := validNamesSentence(tt.given, tt.valid, "metrics for p", "see the rest")
			for _, w := range tt.want {
				if !strings.Contains(got, w) {
					t.Errorf("validNamesSentence = %q, want it to contain %q", got, w)
				}
			}
			for _, w := range tt.not {
				if strings.Contains(got, w) {
					t.Errorf("validNamesSentence = %q, want it not to contain %q", got, w)
				}
			}
		})
	}
	got := validNamesSentence([]string{"col_43"}, over, "x", "y")
	if n := strings.Count(got, ", ") + 1; n != validNamesClosest {
		t.Errorf("truncated sentence names %d values, want %d: %q", n, validNamesClosest, got)
	}
}

func TestMetricNamesError(t *testing.T) {
	tests := []struct {
		name  string
		bad   []string
		probe string
		cols  []string
		want  []string
		not   []string
	}{
		{"derived alert metric", []string{"lag_bytes"}, "pg_stat_replication", replicationCols,
			[]string{
				"Metric 'lag_bytes' not found in probe 'pg_stat_replication'. ",
				"pg_stat_replication.lag_bytes is an alert metric the alerter computes, not a stored column; query its source ~pg_stat_replication:replay_lag (sent_lsn - replay_lsn, not stored) instead (~ a stand-in, not the same value). ",
				"Valid metrics for pg_stat_replication, closest first: flush_lag, replay_lag, write_lag, ",
				"Omit metrics to query every column.",
			}, []string{"prefix"}},
		{"baselined alert metric with a source", []string{"deadlocks_delta"}, "pg_stat_database", databaseCols,
			[]string{"pg_stat_database.deadlocks_delta is an alert metric the alerter computes, not a stored column; " +
				"query its source pg_stat_database:deadlocks (hourly increase) instead. "},
			[]string{"cannot return", "stand-in"}},
		{"alert metric whose source has no query", []string{"max_query_duration_seconds"}, "pg_stat_activity", []string{"leader_pid"},
			[]string{"pg_stat_activity.max_query_duration_seconds is an alert metric the alerter computes from probe rows, " +
				"not a stored column, so query_metrics cannot return it; use get_metric_baselines or get_alert_history."},
			[]string{"query its source"}},
		{"non-baselined alert metric with a source", []string{"dead_tuple_percent"}, "pg_stat_all_tables", []string{"n_dead_tup", "n_live_tup"},
			[]string{"pg_stat_all_tables.dead_tuple_percent is an alert metric", "query its source pg_stat_all_tables:n_dead_tup,n_live_tup instead."},
			nil},
		{"non-baselined alert metric with no source", []string{"standby_disconnected"}, "pg_stat_replication", replicationCols,
			[]string{"pg_stat_replication.standby_disconnected is an alert metric", "cannot return it"}, nil},
		{"several alert metrics with sources", []string{"deadlocks_delta", "temp_files_delta"}, "pg_stat_database", databaseCols,
			[]string{"These are alert metrics the alerter computes, not stored columns; query their sources instead: " +
				"pg_stat_database.deadlocks_delta from pg_stat_database:deadlocks (hourly increase); " +
				"pg_stat_database.temp_files_delta from pg_stat_database:temp_files (hourly increase)."},
			[]string{"stand-in"}},
		{"several alert metrics with no source", []string{"blocked_count", "max_lock_wait_seconds"}, "pg_stat_activity", []string{"leader_pid"},
			[]string{"pg_stat_activity.blocked_count, pg_stat_activity.max_lock_wait_seconds are alert metrics the alerter computes " +
				"from probe rows, not stored columns, so query_metrics cannot return them; use get_metric_baselines or get_alert_history."},
			nil},
		{"plain unknown column", []string{"lag_seconds"}, "pg_stat_replication", replicationCols,
			[]string{"Metric 'lag_seconds' not found", "closest first: flush_lag, replay_lag, write_lag"},
			[]string{"alert metric"}},
		{"every unknown column at once", []string{"count", "blocked_count"}, "pg_stat_activity", []string{"leader_pid", "query_id"},
			[]string{
				"Metrics 'count', 'blocked_count' not found in probe 'pg_stat_activity'. ",
				"pg_stat_activity.count is an alert metric the alerter computes, not a stored column; query its source ~pg_stat_database:numbackends (count of pg_stat_activity client backends) instead (~ a stand-in, not the same value). ",
				"pg_stat_activity.blocked_count is an alert metric the alerter computes from probe rows, not a stored column, so query_metrics cannot return it; use get_metric_baselines or get_alert_history. ",
				"Valid metrics for pg_stat_activity, closest first: ",
			}, nil},
		{"prefixed name whose column exists", []string{"pg_stat_database.deadlocks"}, "pg_stat_database", databaseCols,
			[]string{`metrics takes the probe's column names alone, without a probe prefix (e.g. probe_name="pg_stat_database", metrics="deadlocks").`},
			[]string{"Valid metrics", "alert metric"}},
		{"prefixed derived name", []string{"pg_stat_replication.lag_bytes"}, "pg_stat_replication", replicationCols,
			[]string{
				"Metric 'pg_stat_replication.lag_bytes' not found",
				`(e.g. probe_name="pg_stat_replication", metrics="flush_lag,replay_lag")`,
				"pg_stat_replication.lag_bytes is an alert metric",
				"closest first: flush_lag, replay_lag, write_lag",
			}, nil},
		{"prefix naming another probe", []string{"pg_stat_database.lag_bytes"}, "pg_stat_replication", replicationCols,
			[]string{"pg_stat_replication.lag_bytes is an alert metric", "without a probe prefix"}, nil},
		{"malformed name", []string{"lag bytes"}, "pg_stat_replication", replicationCols,
			[]string{"Metric 'lag bytes' not found", "Invalid metric name 'lag bytes': column names contain only letters, numbers, and underscores.", "closest first: "},
			nil},
		{"empty name", []string{""}, "pg_stat_replication", replicationCols,
			[]string{"Metric '' not found", "Invalid metric name '': column names contain only letters"}, nil},
		{"probe with no metric columns", []string{"setting"}, "pg_settings", nil,
			[]string{"Metric 'setting' not found in probe 'pg_settings'. Probe 'pg_settings' has no numeric metric columns."},
			[]string{"Valid metrics", "Omit metrics"}},
		{"long names are shortened", []string{strings.Repeat("a", 200)}, "pg_stat_replication", replicationCols,
			[]string{"'" + strings.Repeat("a", maxEchoedNameLen) + "...'"}, []string{strings.Repeat("a", maxEchoedNameLen+1)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := metricNamesError(tt.bad, tt.probe, tt.cols)
			for _, w := range tt.want {
				if !strings.Contains(got, w) {
					t.Errorf("metricNamesError = %q\nwant it to contain %q", got, w)
				}
			}
			for _, w := range tt.not {
				if strings.Contains(got, w) {
					t.Errorf("metricNamesError = %q\nwant it not to contain %q", got, w)
				}
			}
		})
	}
}

func TestMetricNamesErrorDedupesAndCaps(t *testing.T) {
	t.Run("repeated name counts once", func(t *testing.T) {
		got := metricNamesError([]string{"lag_seconds", "lag_seconds", "lag_seconds"}, "pg_stat_replication", replicationCols)
		if !strings.HasPrefix(got, "Metric 'lag_seconds' not found in probe 'pg_stat_replication'. Valid") {
			t.Errorf("metricNamesError = %q, want the name reported once", got)
		}
	})
	t.Run("names past the cap are counted", func(t *testing.T) {
		bad := make([]string, 0, 3*(maxReportedMetrics+5))
		for i := range maxReportedMetrics + 5 {
			name := fmt.Sprintf("pg_stat_replication.missing_%d", i)
			bad = append(bad, name, name, name)
		}
		got := metricNamesError(bad, "pg_stat_replication", replicationCols)
		if n := strings.Count(got, "'pg_stat_replication.missing_"); n != maxReportedMetrics {
			t.Errorf("metricNamesError names %d metrics, want %d: %q", n, maxReportedMetrics, got)
		}
		for _, w := range []string{"'pg_stat_replication.missing_9'", "5 more requested metrics were also not found.", "closest first: "} {
			if !strings.Contains(got, w) {
				t.Errorf("metricNamesError = %q\nwant it to contain %q", got, w)
			}
		}
		if strings.Contains(got, "missing_10") {
			t.Errorf("metricNamesError = %q, want names past the cap left out", got)
		}
	})
	t.Run("prefix hint still lists columns when names were cut", func(t *testing.T) {
		// Every reported name exists without its prefix; the one cut does not.
		cols := make([]string, maxReportedMetrics)
		bad := make([]string, 0, maxReportedMetrics+1)
		for i := range cols {
			cols[i] = fmt.Sprintf("col_%d", i)
			bad = append(bad, "pg_stat_replication."+cols[i])
		}
		bad = append(bad, "pg_stat_replication.missing")
		got := metricNamesError(bad, "pg_stat_replication", cols)
		for _, w := range []string{"1 more requested metric was also not found.", "without a probe prefix", "Valid metrics for pg_stat_replication"} {
			if !strings.Contains(got, w) {
				t.Errorf("metricNamesError = %q\nwant it to contain %q", got, w)
			}
		}
	})
}

func TestDistinctCapped(t *testing.T) {
	tests := []struct {
		names   []string
		n       int
		want    []string
		omitted int
	}{
		{nil, 3, []string{}, 0},
		{[]string{"a", "b", "a"}, 3, []string{"a", "b"}, 0},
		{[]string{"a", "b", "c", "b", "d"}, 2, []string{"a", "b"}, 2},
	}
	for _, tt := range tests {
		got, omitted := distinctCapped(tt.names, tt.n)
		if !reflect.DeepEqual(got, tt.want) || omitted != tt.omitted {
			t.Errorf("distinctCapped(%v, %d) = %v, %d; want %v, %d", tt.names, tt.n, got, omitted, tt.want, tt.omitted)
		}
	}
}

func TestProbeNotFoundMessage(t *testing.T) {
	tests := []struct {
		name  string
		probe string
		valid []string
		want  string
	}{
		{"no names to offer", "replication", nil,
			"Probe 'replication' not found. Use list_probes to see available probes."},
		{"closest first", "replication", probeNames,
			"Probe 'replication' not found. Valid probe names, closest first: pg_stat_replication, pg_replication_slots, pg_settings, "},
		{"many probes are truncated", "replication", append(manyNames(validNamesListAll), "pg_stat_replication"),
			fmt.Sprintf("Probe 'replication' not found. The %d closest of %d valid probe names: pg_stat_replication, ", validNamesClosest, validNamesListAll+1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := probeNotFoundMessage(tt.probe, tt.valid)
			if !strings.HasPrefix(got, tt.want) {
				t.Errorf("probeNotFoundMessage = %q, want prefix %q", got, tt.want)
			}
		})
	}
	if got := probeNotFoundMessage("x", manyNames(validNamesListAll+1)); !strings.HasSuffix(got, "(list_probes lists them all).") {
		t.Errorf("truncated probe message = %q, want the list_probes pointer", got)
	}
}

func TestInvalidProbeNameMessage(t *testing.T) {
	tests := []struct {
		probe string
		want  string
	}{
		{"pg_stat_replication.lag_bytes",
			`Invalid probe name "pg_stat_replication.lag_bytes". Probe names must contain only letters, numbers, and underscores. ` +
				`pg_stat_replication.lag_bytes is an alert metric the alerter computes, not a stored column; ` +
				`query its source ~pg_stat_replication:replay_lag (sent_lsn - replay_lsn, not stored) instead (~ a stand-in, not the same value).`},
		{"pg_stat_statements.calls",
			`Invalid probe name "pg_stat_statements.calls". Probe names must contain only letters, numbers, and underscores: pass the probe and the column separately, e.g. probe_name="pg_stat_statements", metrics="calls".`},
		{"pg stat",
			`Invalid probe name "pg stat". Probe names must contain only letters, numbers, and underscores.`},
		{"a.b.c",
			`Invalid probe name "a.b.c". Probe names must contain only letters, numbers, and underscores.`},
		{strings.Repeat("p", 100) + "." + strings.Repeat("m", 100),
			`Invalid probe name "` + strings.Repeat("p", 80) + `...". Probe names must contain only letters, numbers, and underscores: ` +
				`pass the probe and the column separately, e.g. probe_name="` + strings.Repeat("p", 80) + `...", metrics="` +
				strings.Repeat("m", 80) + `...".`},
	}
	for _, tt := range tests {
		if got := invalidProbeNameMessage(tt.probe); got != tt.want {
			t.Errorf("invalidProbeNameMessage(%q) = %q, want %q", tt.probe, got, tt.want)
		}
	}
}

// TestLongNamesRankQuickly pins that a name far longer than any
// identifier costs no more to rank than a short one and is not echoed
// in full.
func TestLongNamesRankQuickly(t *testing.T) {
	long := strings.Repeat("x", 800000)
	tests := []struct {
		name string
		msg  func() string
	}{
		{"metric", func() string {
			return metricNamesError([]string{"pg_stat_database." + long}, "pg_stat_database", databaseCols)
		}},
		{"probe", func() string { return probeNotFoundMessage(long, probeNames) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start := time.Now()
			got := tt.msg()
			if d := time.Since(start); d > 250*time.Millisecond {
				t.Errorf("message took %v, want under 250ms", d)
			}
			if len(got) > 4096 {
				t.Errorf("message is %d bytes, want it bounded", len(got))
			}
		})
	}
}

func TestRankByClosenessLongName(t *testing.T) {
	cols := []string{"tup_fetched", "tup_returned", "xact_commit"}
	short := rankByCloseness("tup_fetch", cols)
	if got := rankByCloseness("tup_fetch"+strings.Repeat("_", 1000), cols); !reflect.DeepEqual(got, short) {
		t.Errorf("rankByCloseness(long) = %v, want %v", got, short)
	}
	long := "a" + strings.Repeat("b", maxRankedNameLen+10)
	if got := rankByCloseness("x", []string{long}); !reflect.DeepEqual(got, []string{long}) {
		t.Errorf("rankByCloseness kept %v, want the full valid name", got)
	}
}

func TestSuffixDistance(t *testing.T) {
	tests := []struct {
		given, name string
		want        int
	}{
		{"replication", "pg_stat_replication", 0},
		{"replication_lag", "pg_stat_replication", 4},
		{"abc", "abc", 0},
		{"", "abc", 3},
		{"abc", "", 3},
		{"kitten", "sitting", 3},
	}
	for _, tt := range tests {
		if got := suffixDistance(tt.given, tt.name); got != tt.want {
			t.Errorf("suffixDistance(%q, %q) = %d, want %d", tt.given, tt.name, got, tt.want)
		}
	}
}
