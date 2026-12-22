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
	"testing"
	"time"
)

// TestMemoryUsedPercent_ExcludesPageCache is the regression test for
// GitHub issue #997. system_stats reports used_memory on Linux as
// MemTotal - MemFree, so page cache counted as used and an idle host
// with a warm cache tripped memory_usage_high. Both the latest and the
// historical query must take the percentage from available_memory, and
// fall back to used_memory only where available_memory is NULL.
func TestMemoryUsedPercent_ExcludesPageCache(t *testing.T) {
	ds, pool, cleanup := newHistoricalMetricsTestDatastore(t)
	defer cleanup()

	ctx := context.Background()
	at := time.Now().UTC().Add(-2 * time.Minute)
	available := int64(80)

	// 95% used by MemTotal - MemFree, but 80 of 100 available: 20%.
	cached := insertConnection(t, pool, "memory-warm-cache")
	// No available estimate (an older row, or no cache figure): 60%.
	legacy := insertConnection(t, pool, "memory-no-estimate")
	for _, row := range []struct {
		connID    int
		used      int64
		available *int64
	}{
		{cached, 95, &available},
		{legacy, 60, nil},
	} {
		if _, err := pool.Exec(ctx, `
			INSERT INTO metrics.pg_sys_memory_info
			    (connection_id, used_memory, total_memory,
			     available_memory, collected_at)
			VALUES ($1, $2, 100, $3, $4)
		`, row.connID, row.used, row.available, at); err != nil {
			t.Fatalf("failed to insert pg_sys_memory_info row: %v", err)
		}
	}
	want := map[int]float64{cached: 20, legacy: 60}

	latest, err := ds.GetLatestMetricValues(ctx, "pg_sys_memory_info.used_percent")
	if err != nil {
		t.Fatalf("GetLatestMetricValues failed: %v", err)
	}
	historical, err := ds.GetHistoricalMetricValues(ctx, "pg_sys_memory_info.used_percent", 1)
	if err != nil {
		t.Fatalf("GetHistoricalMetricValues failed: %v", err)
	}

	gotLatest := map[int]float64{}
	for _, v := range latest {
		gotLatest[v.ConnectionID] = v.Value
	}
	gotHistorical := map[int]float64{}
	for _, v := range historical {
		gotHistorical[v.ConnectionID] = v.Value
	}
	for id, w := range want {
		if got, ok := gotLatest[id]; !ok || got != w {
			t.Errorf("latest value for connection %d = %v (present %v), want %v",
				id, got, ok, w)
		}
		if got, ok := gotHistorical[id]; !ok || got != w {
			t.Errorf("historical value for connection %d = %v (present %v), want %v",
				id, got, ok, w)
		}
	}
}
