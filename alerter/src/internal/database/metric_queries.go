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
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/pgedge/ai-workbench/pkg/sqlmarker"
)

// Sentinel errors returned by GetLatestMetricValues. Callers need to tell
// the three failure modes apart, because they have opposite consequences
// for an active alert: a metric that the registry cannot answer at all,
// or a query that failed, says nothing about whether the alerting
// condition still holds, whereas an empty result set means the condition
// genuinely reports nothing for any connection.
var (
	// ErrMetricNotSupported reports that the metric has no entry in
	// metricRegistry, or has an entry whose scan type is unknown. Metrics
	// evaluated by bespoke code paths (probe_staleness_ratio, for example)
	// are deliberately absent from the registry and always fail this way.
	ErrMetricNotSupported = errors.New("metric not implemented")

	// ErrNoMetricData reports that the registry query ran successfully but
	// returned no rows.
	ErrNoMetricData = errors.New("no data found for metric")
)

// rowQuerier is the subset of *pgxpool.Pool that queryTagged needs. It
// exists so the tagging behavior can be asserted without a database:
// the end-to-end proof that the marker survives into
// pg_stat_statements needs a live server with the extension loaded,
// which is not available everywhere, whilst the tagging itself must be
// verified on every run.
type rowQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// queryTagged tags sql as Workbench-internal and runs it on q.
func queryTagged(ctx context.Context, q rowQuerier, sql string,
	args ...any) (pgx.Rows, error) {
	return q.Query(ctx, sqlmarker.Tag(sql), args...)
}

// queryInternal runs a datastore query on behalf of the metric
// registry, tagging the SQL as Workbench-internal first.
//
// Every registry query (latestSQL and historicalSQL alike) funnels
// through this one function, which is deliberate: the registry in
// metric_registry.go holds well over a hundred SQL literals, and
// tagging them individually would guarantee that the next one added
// went untagged. Tagging here means the alerter's metric-evaluation
// traffic against metrics.* never shows up in the server's Top Queries
// panel when monitoring queries are hidden. See sqlmarker.Tag for why
// the marker has to sit after the leading keyword rather than in front
// of the statement.
func (d *Datastore) queryInternal(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return queryTagged(ctx, d.pool, sql, args...)
}

// queryMetricValues executes a SQL query that returns rows with three columns
// (connection_id, value, collected_at) and scans them into MetricValue structs.
func (d *Datastore) queryMetricValues(ctx context.Context, sql string) ([]MetricValue, error) {
	rows, err := d.queryInternal(ctx, sql)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []MetricValue
	for rows.Next() {
		var mv MetricValue
		if err := rows.Scan(&mv.ConnectionID, &mv.Value, &mv.CollectedAt); err != nil {
			return nil, err
		}
		results = append(results, mv)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return results, nil
}

// queryMetricValuesWithDB executes a SQL query that returns rows with four columns
// (connection_id, database_name, value, collected_at) and scans them into MetricValue structs.
func (d *Datastore) queryMetricValuesWithDB(ctx context.Context, sql string) ([]MetricValue, error) {
	rows, err := d.queryInternal(ctx, sql)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []MetricValue
	for rows.Next() {
		var mv MetricValue
		var dbName string
		if err := rows.Scan(&mv.ConnectionID, &dbName, &mv.Value, &mv.CollectedAt); err != nil {
			return nil, err
		}
		mv.DatabaseName = &dbName
		results = append(results, mv)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return results, nil
}

// queryMetricValuesWithDBAndObject executes a SQL query that returns rows with five columns
// (connection_id, database_name, object_name, value, collected_at) and scans them into MetricValue structs.
func (d *Datastore) queryMetricValuesWithDBAndObject(ctx context.Context, sql string) ([]MetricValue, error) {
	rows, err := d.queryInternal(ctx, sql)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []MetricValue
	for rows.Next() {
		var mv MetricValue
		var dbName string
		var objectName string
		if err := rows.Scan(&mv.ConnectionID, &dbName, &objectName, &mv.Value, &mv.CollectedAt); err != nil {
			return nil, err
		}
		mv.DatabaseName = &dbName
		mv.ObjectName = &objectName
		results = append(results, mv)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return results, nil
}

// queryMetricValuesWithObject executes a SQL query that returns rows with
// four columns (connection_id, object_name, value, collected_at) and scans
// them into MetricValue structs with no database. object_name may be NULL,
// which leaves ObjectName nil.
func (d *Datastore) queryMetricValuesWithObject(ctx context.Context, sql string) ([]MetricValue, error) {
	rows, err := d.queryInternal(ctx, sql)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []MetricValue
	for rows.Next() {
		var mv MetricValue
		if err := rows.Scan(&mv.ConnectionID, &mv.ObjectName, &mv.Value, &mv.CollectedAt); err != nil {
			return nil, err
		}
		results = append(results, mv)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return results, nil
}

// GetLatestMetricValues retrieves the most recent values for a metric across all connections.
// This queries the collected data tables to find current metric values.
func (d *Datastore) GetLatestMetricValues(ctx context.Context, metricName string) ([]MetricValue, error) {
	cfg, ok := metricRegistry[metricName]
	if !ok {
		return nil, fmt.Errorf("metric %s: %w", metricName, ErrMetricNotSupported)
	}

	var results []MetricValue
	var err error

	switch cfg.scan {
	case scanBasic:
		results, err = d.queryMetricValues(ctx, cfg.latestSQL)
	case scanWithDB:
		results, err = d.queryMetricValuesWithDB(ctx, cfg.latestSQL)
	case scanWithDBObject:
		results, err = d.queryMetricValuesWithDBAndObject(ctx, cfg.latestSQL)
	case scanWithObject:
		results, err = d.queryMetricValuesWithObject(ctx, cfg.latestSQL)
	default:
		return nil, fmt.Errorf("unknown scan type for metric %s: %w",
			metricName, ErrMetricNotSupported)
	}

	if err != nil {
		return nil, fmt.Errorf("failed to get %s values: %w", metricName, err)
	}

	results, err = d.dropDeletedConnections(ctx, results)
	if err != nil {
		return nil, fmt.Errorf("failed to get %s values: %w", metricName, err)
	}

	if len(results) == 0 {
		return nil, fmt.Errorf("%w: %s", ErrNoMetricData, metricName)
	}

	return results, nil
}

// deletedConnectionIDsQuery lists the connections marked deleted whose
// metrics the server has not purged yet (issue #669).
const deletedConnectionIDsQuery = `SELECT id FROM connections WHERE deleted_at IS NOT NULL`

// dropDeletedConnections removes the values of connections marked
// deleted. Several latestSQL queries read metrics.* without joining
// connections, and some have no time window, so without this a deleted
// connection's last sample could keep raising alerts until the purge
// reaches it. Filtering here covers every caller and every registry
// entry at once.
func (d *Datastore) dropDeletedConnections(ctx context.Context, values []MetricValue) ([]MetricValue, error) {
	if len(values) == 0 {
		return values, nil
	}
	rows, err := d.pool.Query(ctx, deletedConnectionIDsQuery)
	if err != nil {
		return nil, fmt.Errorf("failed to list deleted connections: %w", err)
	}
	defer rows.Close()

	deleted := make(map[int]struct{})
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("failed to scan deleted connection: %w", err)
		}
		deleted[id] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read deleted connections: %w", err)
	}
	if len(deleted) == 0 {
		return values, nil
	}

	kept := values[:0]
	for _, v := range values {
		if _, gone := deleted[v.ConnectionID]; !gone {
			kept = append(kept, v)
		}
	}
	return kept, nil
}

// MetricClearsWhenAbsent reports whether an active alert on metricName
// should be cleared when the latest query returns no row for the alert's
// connection and database (or no rows at all). It is false for metrics
// whose query emits a row for every healthy connection, where a missing
// row means the data has stopped arriving rather than that the condition
// has resolved, and false for any metric the registry does not know. See
// the clearWhenAbsent field on metricQueryConfig and GitHub issue #407.
func (d *Datastore) MetricClearsWhenAbsent(metricName string) bool {
	return metricRegistry[metricName].clearWhenAbsent
}

// MetricRefreshesObjectName reports whether an open alert on metricName
// should take the object_name of each new violating value, rather than
// keep the one it was raised with. It is false for a metric the registry
// does not know. See the refreshObjectName field on metricQueryConfig and
// GitHub issue #985.
func (d *Datastore) MetricRefreshesObjectName(metricName string) bool {
	return metricRegistry[metricName].refreshObjectName
}

// MetricProbeName returns the collector probe that fills the metrics table
// metricName's latest query reads, or the empty string for a metric the
// registry does not know. The alert cleaner uses it to check that the data
// feeding a clearWhenAbsent metric is still current before it treats an
// absent row as a recovery. See the probeName field on metricQueryConfig
// and GitHub issue #407.
func (d *Datastore) MetricProbeName(metricName string) string {
	return metricRegistry[metricName].probeName
}

// MetricAbsenceWindow returns how far back metricName's latest query
// looks, or zero for a metric the registry does not know or that does
// not clear when absent. The alert cleaner treats an absent row as a
// recovery only when the metric's probe collected inside this window,
// which is the only interval over which the query can report anything
// at all. See the absenceWindow field on metricQueryConfig and GitHub
// issue #407.
func (d *Datastore) MetricAbsenceWindow(metricName string) time.Duration {
	return metricRegistry[metricName].absenceWindow
}

// noHistoricalUpperBound is the $2 upper bound the baseline calculator
// passes to every historical query, 9999-12-31 00:00:00 UTC, so the
// lookback alone bounds the scan (GitHub issue #776). Each query reads
// it as collected_at <= $2::timestamptz, which PostgreSQL keeps as an
// index condition and a partition-pruning bound even under a generic
// plan. It is finite because DuckDB on a ColdFront datastore can fail
// with "Cannot subtract infinite timestamps" on an infinite bound, and
// not NULL because the plain comparison matches no row under NULL
// (GitHub issue #755). DuckDB timestamps reach year 294247, and the
// difference between this bound and any sample time, about 2.5e17
// microseconds, fits an int64 interval, so a range join subtracting the
// two cannot overflow.
var noHistoricalUpperBound = pgtype.Timestamptz{
	Time:  time.Date(9999, time.December, 31, 0, 0, 0, 0, time.UTC),
	Valid: true,
}

// queryHistoricalMetricValuesBasic executes a historical SQL query that returns rows with
// (connection_id, database_name, value, collected_at) where database_name is scanned as-is
// (typically NULL for basic metrics).
func (d *Datastore) queryHistoricalMetricValuesBasic(ctx context.Context, sql string, lookbackDays int) ([]HistoricalMetricValue, error) {
	rows, err := d.queryInternal(ctx, sql, lookbackDays, noHistoricalUpperBound)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []HistoricalMetricValue
	for rows.Next() {
		var hv HistoricalMetricValue
		if err := rows.Scan(&hv.ConnectionID, &hv.DatabaseName, &hv.Value, &hv.CollectedAt); err != nil {
			return nil, err
		}
		hv.SampleCount = 1
		results = append(results, hv)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return results, nil
}

// queryHistoricalMetricValuesWithDB executes a historical SQL query that returns rows with
// (connection_id, database_name, value, collected_at) where database_name is a non-null string.
func (d *Datastore) queryHistoricalMetricValuesWithDB(ctx context.Context, sql string, lookbackDays int) ([]HistoricalMetricValue, error) {
	rows, err := d.queryInternal(ctx, sql, lookbackDays, noHistoricalUpperBound)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []HistoricalMetricValue
	for rows.Next() {
		var hv HistoricalMetricValue
		var dbName string
		if err := rows.Scan(&hv.ConnectionID, &dbName, &hv.Value, &hv.CollectedAt); err != nil {
			return nil, err
		}
		hv.SampleCount = 1
		hv.DatabaseName = &dbName
		results = append(results, hv)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return results, nil
}

// queryHistoricalMetricValuesWithSamples executes a historical SQL
// query that returns rows with (connection_id, database_name, value,
// collected_at, sample_count), where sample_count is the number of raw
// samples the row aggregates.
//
// Bucketed queries return one row per hour rather than one per sample, so
// the caller cannot infer the sample count from the number of rows; the
// query reports it instead. See GitHub issue #409.
//
// When requireDB is true every row must name a database, as the
// per-database bucketed queries do, and a NULL database_name is an
// error; when it is false database_name is scanned as-is, which is NULL
// for the per-connection bucketed queries (GitHub issue #490).
func (d *Datastore) queryHistoricalMetricValuesWithSamples(ctx context.Context, sql string, lookbackDays int, requireDB bool) ([]HistoricalMetricValue, error) {
	rows, err := d.queryInternal(ctx, sql, lookbackDays, noHistoricalUpperBound)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []HistoricalMetricValue
	for rows.Next() {
		var hv HistoricalMetricValue
		if err := rows.Scan(&hv.ConnectionID, &hv.DatabaseName, &hv.Value,
			&hv.CollectedAt, &hv.SampleCount); err != nil {
			return nil, err
		}
		if requireDB && hv.DatabaseName == nil {
			return nil, fmt.Errorf("row for connection %d has no database name",
				hv.ConnectionID)
		}
		results = append(results, hv)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return results, nil
}

// GetHistoricalMetricValues retrieves historical metric values for baseline calculation.
// It returns values with timestamps from the specified lookback period to enable
// grouping by hour of day and day of week for time-aware baselines.
//
// Every query branch INNER JOINs against the connections table so rows for
// connections that have been deleted (but whose metric rows have not yet aged
// out of the metrics.* tables) are filtered at query time. Without that
// filter, downstream UpsertMetricBaseline calls would fail with foreign key
// violations on metric_baselines.connection_id. See GitHub issue #56.
func (d *Datastore) GetHistoricalMetricValues(ctx context.Context, metricName string, lookbackDays int) ([]HistoricalMetricValue, error) {
	cfg, ok := metricRegistry[metricName]
	if !ok || cfg.historicalSQL == "" {
		// Callers are expected to check SupportsBaselines first; the
		// error is kept for anything that does not.
		return nil, fmt.Errorf("historical data not implemented for metric %s", metricName)
	}

	var results []HistoricalMetricValue
	var err error

	switch cfg.historicalScan {
	case historicalScanBasic:
		results, err = d.queryHistoricalMetricValuesBasic(ctx, cfg.historicalSQL, lookbackDays)
	case historicalScanWithDB:
		results, err = d.queryHistoricalMetricValuesWithDB(ctx, cfg.historicalSQL, lookbackDays)
	case historicalScanWithDBAndSamples:
		results, err = d.queryHistoricalMetricValuesWithSamples(ctx, cfg.historicalSQL, lookbackDays, true)
	case historicalScanBasicWithSamples:
		results, err = d.queryHistoricalMetricValuesWithSamples(ctx, cfg.historicalSQL, lookbackDays, false)
	default:
		return nil, fmt.Errorf("unknown historical scan type for metric: %s", metricName)
	}

	if err != nil {
		return nil, fmt.Errorf("failed to query historical %s: %w", metricName, err)
	}

	return results, nil
}
