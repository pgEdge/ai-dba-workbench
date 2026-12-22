/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package probes

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgedge/ai-workbench/collector/src/utils"
)

// PgSysMemoryInfoProbe collects metrics from pg_sys_memory_info() function
// Note: This function is provided by the system_stats extension
type PgSysMemoryInfoProbe struct {
	BaseMetricsProbe
}

// NewPgSysMemoryInfoProbe creates a new pg_sys_memory_info probe
func NewPgSysMemoryInfoProbe(config *ProbeConfig) *PgSysMemoryInfoProbe {
	return &PgSysMemoryInfoProbe{
		BaseMetricsProbe: BaseMetricsProbe{config: config},
	}
}

// GetExtensionName returns the required extension name
func (p *PgSysMemoryInfoProbe) GetExtensionName() string {
	return "system_stats"
}

// GetQuery returns the SQL query to execute (the PostgreSQL 17+ form)
func (p *PgSysMemoryInfoProbe) GetQuery() string {
	return p.GetQueryForVersion(17)
}

// GetQueryForVersion returns the SQL query for the given PostgreSQL major
// version.
//
// From PostgreSQL 15 the query also reads this instance's shared memory
// size, and whether it lives in huge pages, so that Store can take it out
// of the page cache when estimating available memory (see
// estimateAvailableMemory). shared_memory_size is a read-only GUC added in
// 15, reported in MB; pg_size_bytes converts its text form, unit included,
// to bytes. huge_pages_status (17+) says whether huge pages are actually in
// use; on 15 and 16 only the huge_pages setting is available, and its
// value is reported under the same key. Neither GUC needs any privilege
// to read. Older versions read neither, and the estimate is unadjusted.
func (p *PgSysMemoryInfoProbe) GetQueryForVersion(pgVersion int) string {
	extra := ""
	switch {
	case pgVersion >= 17:
		extra = `,
            pg_size_bytes(current_setting('shared_memory_size')) AS ` + sharedMemoryBytesKey + `,
            current_setting('huge_pages_status') AS ` + hugePagesKey
	case pgVersion >= 15:
		extra = `,
            pg_size_bytes(current_setting('shared_memory_size')) AS ` + sharedMemoryBytesKey + `,
            current_setting('huge_pages') AS ` + hugePagesKey
	}
	return `
        SELECT
            total_memory,
            used_memory,
            free_memory,
            swap_total,
            swap_used,
            swap_free,
            cache_total,
            kernel_total,
            kernel_paged,
            kernel_non_paged,
            total_page_file,
            avail_page_file` + extra + `
        FROM pg_sys_memory_info()
    `
}

// Keys under which GetQueryForVersion returns the monitored instance's
// shared memory size in bytes and its huge pages status (or, before
// PostgreSQL 17, its huge_pages setting). They feed the available-memory
// estimate only and are not stored.
const (
	sharedMemoryBytesKey = "pg_shared_memory_bytes"
	hugePagesKey         = "pg_huge_pages"
)

// Execute runs the probe against a monitored connection
func (p *PgSysMemoryInfoProbe) Execute(ctx context.Context, connectionName string, monitoredConn *pgxpool.Conn, pgVersion int) ([]map[string]any, error) {
	// Check if system_stats extension is installed
	exists, err := CheckExtensionExists(ctx, connectionName, monitoredConn, "system_stats")
	if err != nil {
		return nil, fmt.Errorf("failed to check for system_stats extension: %w", err)
	}
	if !exists {
		// Report the absence explicitly, so the scheduler can tell it
		// apart from an installed extension with no rows to return.
		return nil, ErrExtensionNotInstalled
	}

	query := WrapQuery(ProbeNamePgSysMemoryInfo, p.GetQueryForVersion(pgVersion))
	rows, err := monitoredConn.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to execute query: %w", err)
	}
	defer rows.Close()

	return utils.ScanRowsToMaps(rows)
}

// Store stores the collected metrics in the datastore
func (p *PgSysMemoryInfoProbe) Store(ctx context.Context, datastoreConn *pgxpool.Conn, connectionID int, timestamp time.Time, metrics []map[string]any) error {
	if len(metrics) == 0 {
		return nil // Nothing to store
	}

	// Ensure partition exists for this timestamp
	if err := p.EnsurePartition(ctx, datastoreConn, timestamp); err != nil {
		return fmt.Errorf("failed to ensure partition: %w", err)
	}

	// Define columns in order
	columns := []string{
		"connection_id", "collected_at",
		"total_memory", "used_memory", "free_memory",
		"swap_total", "swap_used", "swap_free",
		"cache_total", "kernel_total", "kernel_paged",
		"kernel_non_paged", "total_page_file", "avail_page_file",
		"available_memory",
	}

	// Build values array
	var values [][]any
	for _, metric := range metrics {
		row := []any{
			connectionID,
			timestamp,
			metric["total_memory"],
			metric["used_memory"],
			metric["free_memory"],
			metric["swap_total"],
			metric["swap_used"],
			metric["swap_free"],
			metric["cache_total"],
			metric["kernel_total"],
			metric["kernel_paged"],
			metric["kernel_non_paged"],
			metric["total_page_file"],
			metric["avail_page_file"],
			estimateAvailableMemory(metric),
		}
		values = append(values, row)
	}

	// Store metrics
	if err := StoreMetrics(ctx, datastoreConn, p.GetTableName(), columns, values); err != nil {
		return fmt.Errorf("failed to store metrics: %w", err)
	}

	return nil
}

// estimateAvailableMemory estimates the memory available for new
// workloads without swapping, from the figures pg_sys_memory_info()
// reports.
//
// The estimate exists because the system_stats extension does not expose
// the kernel's MemAvailable, and the collector reaches the monitored host
// only over SQL, so /proc/meminfo is unreachable. Should system_stats gain
// a real MemAvailable column, only this function and the probe's query
// need to change; the stored column keeps its meaning.
//
// On Windows, the only platform that reports total_page_file, free_memory
// is ullAvailPhys, which already includes the standby list, and
// cache_total (SystemCache) overlaps it, so free_memory alone is the
// estimate.
//
// Elsewhere it is free_memory plus cache_total. On Linux cache_total is
// the Cached line of /proc/meminfo, which includes shared memory, and
// that cannot be reclaimed; so where the row carries this instance's
// shared memory size, and huge pages are not in use, that size is taken
// out of the cache first, never below zero. Before PostgreSQL 17 only the
// huge_pages setting is known: 'try' is assumed to have fallen back to
// ordinary pages, which is what happens unless the host reserves huge
// pages. Other PostgreSQL instances' shared memory on the same host stays
// in the estimate. The estimate still overestimates availability where
// much of the page cache is dirty, and underestimates it by leaving out
// reclaimable slab.
//
// It returns nil, and so stores SQL NULL, whenever a required input is
// absent, is NULL on the monitored server, or is not an integer value.
// A missing input must never be read as zero, because zero is itself a
// meaningful reading.
func estimateAvailableMemory(metric map[string]any) any {
	// Every input comes from the monitored server, so a negative figure,
	// which no real host reports, marks the row as unusable rather than
	// being allowed into the arithmetic below.
	free, ok := metricInt64(metric["free_memory"])
	if !ok || free < 0 {
		return nil
	}
	if metric["total_page_file"] != nil {
		return free
	}
	cache, ok := metricInt64(metric["cache_total"])
	if !ok || cache < 0 {
		return nil
	}
	if shared, ok := metricInt64(metric[sharedMemoryBytesKey]); ok &&
		shared > 0 && metric[hugePagesKey] != "on" {
		cache = max(cache-shared, 0)
	}

	// Guard the addition, so a nonsensical pair cannot wrap around into
	// a negative figure.
	if free > math.MaxInt64-cache {
		return nil
	}

	return free + cache
}

// metricInt64 converts a value scanned out of a metrics row into an
// int64. The rows arrive as map[string]any from utils.ScanRowsToMaps,
// which fills the map from pgx's rows.Values(), so the concrete type is
// whatever codec pgx picked for the column's PostgreSQL type rather
// than anything the caller chose.
//
// For the integer types pgx v5 decodes BIGINT to int64, INTEGER to
// int32 and SMALLINT to int16, and a SQL NULL to an untyped nil. All
// three signed widths are accepted so that a system_stats build
// declaring one of these columns narrower than BIGINT still yields a
// reading. No unsigned width is accepted: the only unsigned type pgx
// produces is uint32 for an OID, which no column here can be. Floats,
// pgtype.Numeric, strings, nil and anything else report false rather
// than being coerced, so the caller stores NULL.
func metricInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case int32:
		return int64(n), true
	case int16:
		return int64(n), true
	default:
		return 0, false
	}
}
