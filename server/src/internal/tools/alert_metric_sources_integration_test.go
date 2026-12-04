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

// TestGetAlertRulesShowsMetricSourceIntegration checks that each rule's
// alert metric carries its query_metrics source, and a user-defined
// metric an empty one.
func TestGetAlertRulesShowsMetricSourceIntegration(t *testing.T) {
	pool := newCoverageToolsPool(t)
	if _, err := pool.Exec(context.Background(), `
        INSERT INTO alert_rules (name, category, metric_name, description,
            default_operator, default_threshold, default_severity)
        VALUES ('Deadlocks high', 'locks', 'pg_stat_database.deadlocks_delta', 'Deadlocks',
                '>', 5, 'warning'),
               ('Custom', 'locks', 'my_metric', 'Custom metric', '>', 1, 'info')`); err != nil {
		t.Fatalf("failed to seed alert rules: %v", err)
	}
	text := mustSuccess(t, asSuperuser(GetAlertRulesTool(pool, testRBACChecker(t), nil)), map[string]any{})
	for _, want := range []string{
		alertMetricSourceLegend,
		"\tmetric_name\tquery_metrics_source\toperator\t",
		"\tpg_stat_database.deadlocks_delta\tpg_stat_database:deadlocks (hourly increase)\t>\t5\t",
		"\tmy_metric\t\t>\t1\t",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("get_alert_rules = %q\nwant it to contain %q", text, want)
		}
	}
}

// TestGetMetricBaselinesShowsMetricSourceIntegration checks that both
// output modes list each alert metric's query_metrics source once,
// after the data rows.
func TestGetMetricBaselinesShowsMetricSourceIntegration(t *testing.T) {
	pool, _, cleanup := newToolsTestPool(t)
	defer cleanup()

	connID := seedBaselineConnection(t, pool, "sources-conn", true, "")
	seedBaseline(t, pool, connID, "pg_stat_replication.lag_bytes")
	seedBaseline(t, pool, connID, "pg_stat_replication.lag_bytes")
	seedBaseline(t, pool, connID, "my_metric")

	tool := asSuperuser(GetMetricBaselinesTool(pool, testRBACChecker(t), nil, nil))
	const line = "pg_stat_replication.lag_bytes\t~pg_stat_replication:replay_lag (sent_lsn - replay_lsn, not stored)\n"
	for name, args := range map[string]map[string]any{
		"single connection": {"connection_id": connID},
		"all connections":   {},
	} {
		t.Run(name, func(t *testing.T) {
			text := mustSuccess(t, tool, args)
			_, rows := baselineOutput(t, text)
			if len(rows) != 3 {
				t.Errorf("got %d data rows, want 3: %q", len(rows), text)
			}
			if !strings.HasSuffix(text, "\n\n"+alertMetricSourceLegend+"\n"+line) {
				t.Errorf("get_metric_baselines = %q\nwant it to end with the legend and %q", text, line)
			}
			if strings.Count(text, line) != 1 {
				t.Errorf("source line appears %d times, want once", strings.Count(text, line))
			}
		})
		t.Run(name+", no match", func(t *testing.T) {
			noMatch := map[string]any{"metric_name": "replication_lag"}
			for k, v := range args {
				noMatch[k] = v
			}
			text := mustSuccess(t, tool, noMatch)
			if !strings.Contains(text, "pg_stat_replication.lag_bytes") ||
				!strings.HasSuffix(text, alertMetricNamesNote) {
				t.Errorf("get_metric_baselines = %q\nwant the available names then %q", text, alertMetricNamesNote)
			}
		})
	}
}
