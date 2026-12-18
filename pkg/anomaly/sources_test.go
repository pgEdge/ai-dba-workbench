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
	"slices"
	"sort"
	"testing"
)

func TestMetricSourceString(t *testing.T) {
	tests := []struct {
		name string
		src  MetricSource
		want string
	}{
		{"no query column", MetricSource{From: "pg_stat_activity rows"},
			"none (pg_stat_activity rows)"},
		{"one column", MetricSource{Query: []QuerySource{q("pg_server_info", "max_connections")}},
			"pg_server_info:max_connections"},
		{"columns with derivation",
			MetricSource{Query: []QuerySource{q("pg_stat_database", "blks_hit", "blks_read")}, From: "ratio"},
			"pg_stat_database:blks_hit,blks_read (ratio)"},
		{"nearest over two probes", MetricSource{Nearest: true,
			Query: []QuerySource{q("a", "x"), q("b", "y")}, From: "x / y"},
			"~a:x + b:y (x / y)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.src.String(); got != tt.want {
				t.Errorf("String() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSource(t *testing.T) {
	tests := []struct {
		name   string
		metric string
		want   string
		ok     bool
	}{
		{"counter delta", "pg_stat_database.deadlocks_delta",
			"pg_stat_database:deadlocks (hourly increase)", true},
		{"stored under another probe", "pg_stat_archiver.failed_count_delta",
			"pg_stat_wal:failed_count (hourly increase)", true},
		{"nearest stand-in", "pg_stat_replication.lag_bytes",
			"~pg_stat_replication:replay_lag (sent_lsn - replay_lsn, not stored)", true},
		{"not queryable", "pg_stat_activity.max_query_duration_seconds",
			"none (pg_stat_activity query_start)", true},
		{"unknown", "custom.metric", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src, ok := Source(tt.metric)
			if ok != tt.ok {
				t.Fatalf("Source(%q) ok = %v, want %v", tt.metric, ok, tt.ok)
			}
			if ok && src.String() != tt.want {
				t.Errorf("Source(%q) = %q, want %q", tt.metric, src.String(), tt.want)
			}
		})
	}
}

// TestMetricSourcesComplete checks every entry is usable and every
// baselined metric has one that names its probe unless it is a stand-in.
func TestMetricSourcesComplete(t *testing.T) {
	names := SourceMetrics()
	if !sort.StringsAreSorted(names) || len(names) != len(metricSources) {
		t.Fatalf("SourceMetrics() = %v, want every name sorted", names)
	}
	for _, name := range names {
		src, _ := Source(name)
		if len(src.Query) == 0 && src.From == "" {
			t.Errorf("%s has neither query columns nor a description", name)
		}
		for _, ref := range src.Query {
			if ref.Probe == "" || len(ref.Columns) == 0 {
				t.Errorf("%s has an incomplete query source %+v", name, ref)
			}
		}
	}
	for _, def := range BaselineMetrics() {
		src, ok := Source(def.Name)
		if !ok {
			t.Errorf("baselined metric %s has no source", def.Name)
			continue
		}
		if len(src.Query) == 0 || src.Nearest {
			continue
		}
		if !slices.ContainsFunc(src.Query, func(r QuerySource) bool { return r.Probe == def.ProbeName }) {
			t.Errorf("%s source %q does not name its probe %s", def.Name, src.String(), def.ProbeName)
		}
	}
}
