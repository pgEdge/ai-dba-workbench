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
	"context"
	"strings"
	"testing"
)

// TestQueryMetricsNameErrorsIntegration checks that query_metrics' name
// errors carry the valid names from the datastore, so that one error is
// enough to correct the call.
func TestQueryMetricsNameErrorsIntegration(t *testing.T) {
	f := newMarkedFixture(t)
	ctx := context.Background()
	for _, tbl := range collectorShapeTables {
		if _, err := f.pool.Exec(ctx, tbl.drop); err != nil {
			t.Fatalf("%s: %v", tbl.drop, err)
		}
		if _, err := f.pool.Exec(ctx, tbl.create); err != nil {
			t.Fatalf("%s: %v", tbl.create, err)
		}
		drop := tbl.drop
		t.Cleanup(func() {
			if _, err := f.pool.Exec(context.Background(), drop); err != nil {
				t.Logf("%s: %v", drop, err)
			}
		})
	}

	tool := asSuperuser(QueryMetricsTool(f.pool, testRBACChecker(t), nil))
	tests := []struct {
		name    string
		probe   string
		metrics string
		want    []string
	}{
		{"unknown probe lists the probes, closest first", "statements", "",
			[]string{"Probe 'statements' not found. Valid probe names, closest first: pg_stat_statements, "}},
		{"dotted probe name", "pg_stat_statements.calls", "",
			[]string{`e.g. probe_name="pg_stat_statements", metrics="calls"`}},
		{"every unknown metric at once", "pg_stat_statements", "calls,exec_time,slow_query_count",
			[]string{
				"Metrics 'exec_time', 'slow_query_count' not found in probe 'pg_stat_statements'.",
				"pg_stat_statements.slow_query_count is an alert metric",
				"Valid metrics for pg_stat_statements, closest first: max_exec_time, mean_exec_time, min_exec_time, total_exec_time, ",
			}},
		{"prefixed metric", "pg_stat_statements", "pg_stat_statements.calls",
			[]string{`without a probe prefix (e.g. probe_name="pg_stat_statements", metrics="calls")`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := map[string]any{"connection_id": float64(f.live), "probe_name": tt.probe, "time_start": "1h"}
			if tt.metrics != "" {
				args["metrics"] = tt.metrics
			}
			text, isErr := toolText(t, tool, args)
			if !isErr {
				t.Fatalf("query_metrics = %q, want an error", text)
			}
			for _, w := range tt.want {
				if !strings.Contains(text, w) {
					t.Errorf("query_metrics = %q\nwant it to contain %q", text, w)
				}
			}
		})
	}
}
