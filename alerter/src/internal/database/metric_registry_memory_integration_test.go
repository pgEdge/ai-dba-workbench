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
	"math"
	"testing"
	"time"
)

// TestMemoryUsedPercent_ExcludesPageCache is the regression test for
// GitHub issue #997. system_stats reports used_memory on Linux as
// MemTotal - MemFree, so page cache counted as used and an idle host
// with a warm cache tripped memory_usage_high. Both the latest and the
// historical query must take the percentage from available_memory, and
// fall back to used_memory only where available_memory is NULL.
//
// On Windows free_memory is already the available figure and
// cache_total overlaps it, so a row with total_page_file takes
// free_memory as available rather than the stored estimate, and every
// result is clamped to [0, 100].
func TestMemoryUsedPercent_ExcludesPageCache(t *testing.T) {
	ds, pool, cleanup := newHistoricalMetricsTestDatastore(t)
	defer cleanup()

	ctx := context.Background()
	at := time.Now().UTC().Add(-2 * time.Minute)
	const gib = int64(1) << 30
	i64 := func(v int64) *int64 { return &v }

	type memoryRow struct {
		used, total, free, pageFile, available *int64
	}
	rows := []struct {
		name string
		row  memoryRow
		want float64
	}{
		// 95% used by MemTotal - MemFree, but 80 of 100 available: 20%.
		{"memory-warm-cache", memoryRow{
			used: i64(95), total: i64(100), available: i64(80)}, 20},
		// No available estimate (an older row, or no cache figure): 60%.
		{"memory-no-estimate", memoryRow{
			used: i64(60), total: i64(100)}, 60},
		// A Windows host of 32 GiB with AvailPhys of 22 GiB (18 GiB of it
		// standby list) and a SystemCache of 19 GiB. The stored estimate
		// double-counts the standby list as 41 GiB, which would give
		// -28.1%; free_memory alone gives 10 of 32 GiB in use.
		{"memory-windows", memoryRow{
			used: i64(10 * gib), total: i64(32 * gib), free: i64(22 * gib),
			pageFile: i64(48 * gib), available: i64(41 * gib)}, 31.25},
		// Nonsensical readings are clamped rather than reported as
		// negative or above 100%.
		{"memory-over-available", memoryRow{
			used: i64(50), total: i64(100), available: i64(120)}, 0},
		{"memory-over-used", memoryRow{
			used: i64(150), total: i64(100)}, 100},
		{"memory-negative-used", memoryRow{
			used: i64(-5), total: i64(100)}, 0},
		// Values no real host reports, which would overflow BIGINT if
		// available memory were subtracted before being clamped.
		{"memory-extreme", memoryRow{
			used: i64(1), total: i64(math.MaxInt64), available: i64(math.MinInt64)}, 100},
	}
	want := map[int]float64{}
	for _, r := range rows {
		connID := insertConnection(t, pool, r.name)
		want[connID] = r.want
		if _, err := pool.Exec(ctx, `
			INSERT INTO metrics.pg_sys_memory_info
			    (connection_id, used_memory, total_memory, free_memory,
			     total_page_file, available_memory, collected_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
		`, connID, r.row.used, r.row.total, r.row.free, r.row.pageFile,
			r.row.available, at); err != nil {
			t.Fatalf("failed to insert pg_sys_memory_info row: %v", err)
		}
	}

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
