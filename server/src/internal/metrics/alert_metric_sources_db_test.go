/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

package metrics

import (
	"context"
	"slices"
	"testing"

	"github.com/pgedge/ai-workbench/pkg/anomaly"
)

// TestMetricSourcesAreQueryMetricsColumns_Integration checks every probe
// and column an alert metric's source names against the collector's
// schema, as query_metrics resolves them, so a source never sends the
// model to a call that fails.
func TestMetricSourcesAreQueryMetricsColumns_Integration(t *testing.T) {
	pool := newCollectorSchemaPool(t)
	ctx := context.Background()
	for _, name := range anomaly.SourceMetrics() {
		src, _ := anomaly.Source(name)
		for _, ref := range src.Query {
			exists, err := ProbeExists(ctx, pool, ref.Probe)
			if err != nil {
				t.Fatalf("ProbeExists(%s): %v", ref.Probe, err)
			}
			if !exists {
				t.Errorf("%s: probe %s is not one query_metrics reads", name, ref.Probe)
				continue
			}
			cols, _, err := GetProbeMetricColumns(ctx, pool, ref.Probe)
			if err != nil {
				t.Fatalf("GetProbeMetricColumns(%s): %v", ref.Probe, err)
			}
			for _, col := range ref.Columns {
				if !slices.Contains(cols, col) {
					t.Errorf("%s: %s.%s is not a query_metrics column (have %v)", name, ref.Probe, col, cols)
				}
			}
		}
	}
}
