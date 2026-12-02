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
	"strings"
	"testing"
)

func TestAlertMetricSource(t *testing.T) {
	tests := []struct {
		name   string
		metric string
		want   string
	}{
		{"computed from a counter", "pg_stat_database.deadlocks_delta",
			"pg_stat_database:deadlocks (hourly increase)"},
		{"not queryable", "pg_stat_activity.count",
			"~pg_stat_database:numbackends (count of pg_stat_activity client backends)"},
		{"user-defined", "my_metric", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := alertMetricSource(tt.metric); got != tt.want {
				t.Errorf("alertMetricSource(%q) = %q, want %q", tt.metric, got, tt.want)
			}
		})
	}
}

func TestAlertMetricSourcesSection(t *testing.T) {
	tests := []struct {
		name  string
		names []string
		want  string
	}{
		{"none", nil, ""},
		{"only user-defined", []string{"my_metric", "my_metric"}, ""},
		{"each metric once, in order",
			[]string{"pg_stat_replication.lag_bytes", "my_metric", "pg_stat_replication.lag_bytes",
				"pg_stat_activity.max_query_duration_seconds"},
			"\n" + alertMetricSourceLegend + "\n" +
				"pg_stat_replication.lag_bytes\t~pg_stat_replication:replay_lag (sent_lsn - replay_lsn, not stored)\n" +
				"pg_stat_activity.max_query_duration_seconds\tnone (pg_stat_activity query_start)\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := alertMetricSourcesSection(tt.names); got != tt.want {
				t.Errorf("alertMetricSourcesSection(%q) =\n%q\nwant\n%q", tt.names, got, tt.want)
			}
		})
	}
}

// TestQueryMetricsDescriptionsNameTheSource checks that the metrics
// parameter says where an alert metric's columns are listed, since the
// model reads it before any tool output.
func TestQueryMetricsDescriptionsNameTheSource(t *testing.T) {
	def := QueryMetricsTool(nil, nil, nil).Definition
	param, ok := def.InputSchema.Properties["metrics"].(map[string]any)
	if !ok {
		t.Fatal("query_metrics has no metrics parameter")
	}
	for where, text := range map[string]string{
		"description":       def.Description,
		"metrics parameter": param["description"].(string),
	} {
		if !strings.Contains(text, "query_metrics_source") {
			t.Errorf("query_metrics %s does not mention query_metrics_source: %q", where, text)
		}
	}
}
