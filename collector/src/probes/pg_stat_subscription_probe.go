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
	"time"

	"github.com/pgedge/ai-workbench/pkg/sqlmarker"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgedge/ai-workbench/collector/src/utils"
)

// PgStatSubscriptionProbe collects metrics from pg_stat_subscription view
// and joins with pg_stat_subscription_stats (PG15+) for cumulative statistics
type PgStatSubscriptionProbe struct {
	BaseMetricsProbe
}

// NewPgStatSubscriptionProbe creates a new pg_stat_subscription probe
func NewPgStatSubscriptionProbe(config *ProbeConfig) *PgStatSubscriptionProbe {
	return &PgStatSubscriptionProbe{
		BaseMetricsProbe: BaseMetricsProbe{config: config},
	}
}

// GetQuery returns the SQL query to execute
func (p *PgStatSubscriptionProbe) GetQuery() string {
	return ""
}

// checkHasWorkerType checks if the pg_stat_subscription view has worker_type column (PG 16+)
func (p *PgStatSubscriptionProbe) checkHasWorkerType(ctx context.Context, conn *pgxpool.Conn) (bool, error) {
	var hasColumn bool
	err := conn.QueryRow(ctx, sqlmarker.Tag(`
        SELECT EXISTS (
            SELECT 1
            FROM information_schema.columns
            WHERE table_schema = 'pg_catalog'
              AND table_name = 'pg_stat_subscription'
              AND column_name = 'worker_type'
        )
    `)).Scan(&hasColumn)

	if err != nil {
		return false, fmt.Errorf("failed to check for worker_type column: %w", err)
	}

	return hasColumn, nil
}

// checkStatSubscriptionStatsAvailable checks if pg_stat_subscription_stats view exists (PG15+)
func (p *PgStatSubscriptionProbe) checkStatSubscriptionStatsAvailable(ctx context.Context, conn *pgxpool.Conn) (bool, error) {
	var exists bool
	err := conn.QueryRow(ctx, sqlmarker.Tag(`
        SELECT EXISTS(
            SELECT 1
            FROM pg_views
            WHERE schemaname = 'pg_catalog'
            AND viewname = 'pg_stat_subscription_stats'
        )
    `)).Scan(&exists)

	if err != nil {
		return false, fmt.Errorf("failed to check for pg_stat_subscription_stats view: %w", err)
	}

	return exists, nil
}

// checkHasSyncTableErrorCount checks if the pg_stat_subscription_stats view
// has the sync_table_error_count column, which replaced sync_error_count in
// PG 19, the release that also added sync_seq_error_count. The view name is
// left unqualified so that the check resolves it exactly as the collection
// query does.
func (p *PgStatSubscriptionProbe) checkHasSyncTableErrorCount(ctx context.Context, conn *pgxpool.Conn) (bool, error) {
	var hasColumn bool
	err := conn.QueryRow(ctx, sqlmarker.Tag(`
        SELECT EXISTS (
            SELECT 1
            FROM pg_attribute
            WHERE attrelid = to_regclass('pg_stat_subscription_stats')
              AND attname = 'sync_table_error_count'
              AND NOT attisdropped
        )
    `)).Scan(&hasColumn)

	if err != nil {
		return false, fmt.Errorf("failed to check for sync_table_error_count column: %w", err)
	}

	return hasColumn, nil
}

// Execute runs the probe against a monitored connection
func (p *PgStatSubscriptionProbe) Execute(ctx context.Context, connectionName string, monitoredConn *pgxpool.Conn, pgVersion int) ([]map[string]any, error) {
	// Check if we have worker_type column (PG 16+)
	hasWorkerType, err := p.checkHasWorkerType(ctx, monitoredConn)
	if err != nil {
		return nil, err
	}

	// Check if pg_stat_subscription_stats is available (PG15+)
	statsAvailable, err := p.checkStatSubscriptionStatsAvailable(ctx, monitoredConn)
	if err != nil {
		return nil, err
	}

	// PG 19 renamed sync_error_count to sync_table_error_count, which keeps
	// its original metric name here, and added sync_seq_error_count, which
	// is NULL on earlier versions
	syncErrorColumns := `ss.sync_error_count,
                    NULL::bigint AS sync_seq_error_count`
	if statsAvailable {
		hasSyncTableErrorCount, err := p.checkHasSyncTableErrorCount(ctx, monitoredConn)
		if err != nil {
			return nil, err
		}
		if hasSyncTableErrorCount {
			syncErrorColumns = `ss.sync_table_error_count AS sync_error_count,
                    ss.sync_seq_error_count`
		}
	}

	var query string
	if hasWorkerType {
		// PostgreSQL 16+ with worker_type and leader_pid columns
		if statsAvailable {
			query = `
                SELECT
                    s.subid,
                    s.subname,
                    s.worker_type,
                    s.pid,
                    s.leader_pid,
                    s.relid,
                    s.received_lsn::text,
                    s.last_msg_send_time,
                    s.last_msg_receipt_time,
                    s.latest_end_lsn::text,
                    s.latest_end_time,
                    ss.apply_error_count,
                    ` + syncErrorColumns + `,
                    ss.stats_reset
                FROM pg_stat_subscription s
                LEFT JOIN pg_stat_subscription_stats ss ON s.subid = ss.subid
            `
		} else {
			query = `
                SELECT
                    subid,
                    subname,
                    worker_type,
                    pid,
                    leader_pid,
                    relid,
                    received_lsn::text,
                    last_msg_send_time,
                    last_msg_receipt_time,
                    latest_end_lsn::text,
                    latest_end_time,
                    NULL::bigint AS apply_error_count,
                    NULL::bigint AS sync_error_count,
                    NULL::bigint AS sync_seq_error_count,
                    NULL::timestamptz AS stats_reset
                FROM pg_stat_subscription
            `
		}
	} else {
		// PostgreSQL < 16 without worker_type and leader_pid columns
		if statsAvailable {
			// PG15 with stats but without worker_type
			query = `
                SELECT
                    s.subid,
                    s.subname,
                    NULL::text AS worker_type,
                    s.pid,
                    NULL::integer AS leader_pid,
                    s.relid,
                    s.received_lsn::text,
                    s.last_msg_send_time,
                    s.last_msg_receipt_time,
                    s.latest_end_lsn::text,
                    s.latest_end_time,
                    ss.apply_error_count,
                    ` + syncErrorColumns + `,
                    ss.stats_reset
                FROM pg_stat_subscription s
                LEFT JOIN pg_stat_subscription_stats ss ON s.subid = ss.subid
            `
		} else {
			// PG14 and earlier
			query = `
                SELECT
                    subid,
                    subname,
                    NULL::text AS worker_type,
                    pid,
                    NULL::integer AS leader_pid,
                    relid,
                    received_lsn::text,
                    last_msg_send_time,
                    last_msg_receipt_time,
                    latest_end_lsn::text,
                    latest_end_time,
                    NULL::bigint AS apply_error_count,
                    NULL::bigint AS sync_error_count,
                    NULL::bigint AS sync_seq_error_count,
                    NULL::timestamptz AS stats_reset
                FROM pg_stat_subscription
            `
		}
	}

	wrappedQuery := WrapQuery(ProbeNamePgStatSubscription, query)
	rows, err := monitoredConn.Query(ctx, wrappedQuery)
	if err != nil {
		return nil, fmt.Errorf("failed to execute query: %w", err)
	}
	defer rows.Close()

	return utils.ScanRowsToMaps(rows)
}

// Store stores the collected metrics in the datastore
func (p *PgStatSubscriptionProbe) Store(ctx context.Context, datastoreConn *pgxpool.Conn, connectionID int, timestamp time.Time, metrics []map[string]any) error {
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
		"subid", "subname", "worker_type", "pid", "leader_pid", "relid",
		"received_lsn", "last_msg_send_time", "last_msg_receipt_time",
		"latest_end_lsn", "latest_end_time",
		"apply_error_count", "sync_error_count",
		"sync_seq_error_count", "stats_reset",
	}

	// Build values array
	var values [][]any
	for _, metric := range metrics {
		row := []any{
			connectionID,
			timestamp,
			metric["subid"],
			metric["subname"],
			metric["worker_type"],
			metric["pid"],
			metric["leader_pid"],
			metric["relid"],
			metric["received_lsn"],
			metric["last_msg_send_time"],
			metric["last_msg_receipt_time"],
			metric["latest_end_lsn"],
			metric["latest_end_time"],
			metric["apply_error_count"],
			metric["sync_error_count"],
			metric["sync_seq_error_count"],
			metric["stats_reset"],
		}
		values = append(values, row)
	}

	// Store metrics
	if err := StoreMetrics(ctx, datastoreConn, p.GetTableName(), columns, values); err != nil {
		return fmt.Errorf("failed to store metrics: %w", err)
	}

	return nil
}
