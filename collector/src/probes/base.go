/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
// Package probes provides metrics collection probes for PostgreSQL monitoring
package probes

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pgedge/ai-workbench/pkg/sqlmarker"
)

// WrapQuery wraps a SQL query with a probe marker column so the server
// can identify and filter collector queries from monitoring panels.
// If the query is empty (after trimming whitespace), it returns an
// empty string to prevent generating invalid SQL.
func WrapQuery(probeName, query string) string {
	if strings.TrimSpace(query) == "" {
		return ""
	}
	return fmt.Sprintf(
		"SELECT '%s' AS "+sqlmarker.ProbeAlias+", subq.* FROM (%s) AS subq",
		probeName, query,
	)
}

// featureCacheKey is a typed key for the feature cache that avoids
// the ambiguity of string keys containing colons. The database name is
// part of the key because feature detection is not necessarily
// server-wide: an extension such as pg_stat_statements can be installed
// in one database and absent from another on the same server, so a
// verdict reached in one database must never be reused in another.
type featureCacheKey struct {
	connectionName string
	databaseName   string
	checkName      string
}

// featureCache stores boolean feature-detection results keyed by
// featureCacheKey. View and column existence checks never change
// during the lifetime of a PostgreSQL connection, so caching them
// avoids repeated catalog queries on every collection cycle.
//
// Nothing invalidates the cache today; entries are keyed by connection
// name, database name and check name, and live for the lifetime of the
// process. Should pool recycling ever need to drop cached verdicts, it
// has to clear every entry for the connection, across all databases.
var featureCache sync.Map

// connectionDatabaseName returns the database a pooled connection is
// attached to, taken from the pool's own configuration so no extra
// round trip is needed. Each database gets its own pool, so the value
// is stable for the life of the connection. A nil connection yields an
// empty string rather than panicking.
func connectionDatabaseName(conn *pgxpool.Conn) string {
	if conn == nil {
		return ""
	}
	return conn.Conn().Config().Database
}

// cachedCheck returns a cached boolean result for a feature-detection
// check identified by connectionName, the database conn is attached to,
// and checkName. If no cached value exists, it calls checkFn, caches the
// result, and returns it.
func cachedCheck(connectionName string, conn *pgxpool.Conn, checkName string, checkFn func() (bool, error)) (bool, error) {
	key := featureCacheKey{
		connectionName: connectionName,
		databaseName:   connectionDatabaseName(conn),
		checkName:      checkName,
	}
	if val, ok := featureCache.Load(key); ok {
		boolVal, ok2 := val.(bool)
		if !ok2 {
			return false, fmt.Errorf("cached value for %+v is not a bool", key)
		}
		return boolVal, nil
	}
	result, err := checkFn()
	if err != nil {
		return false, err
	}
	featureCache.Store(key, result)
	return result, nil
}

// ProbeConfig represents the configuration for a probe
type ProbeConfig struct {
	ID                        int
	Name                      string
	Description               string
	CollectionIntervalSeconds int
	RetentionDays             int
	IsEnabled                 bool
	ConnectionID              *int // NULL means global default
}

// MetricsProbe represents a monitoring probe that collects metrics
type MetricsProbe interface {
	// GetName returns the probe name
	GetName() string

	// GetTableName returns the metrics table name (without schema)
	GetTableName() string

	// GetQuery returns the SQL query to execute on the monitored connection
	GetQuery() string

	// Execute runs the probe against a monitored connection and returns metrics
	// pgVersion is the PostgreSQL major version (e.g., 14, 15, 16, 17, 18)
	Execute(ctx context.Context, connectionName string, monitoredConn *pgxpool.Conn, pgVersion int) ([]map[string]any, error)

	// Store stores the collected metrics in the datastore using COPY protocol
	Store(ctx context.Context, datastoreConn *pgxpool.Conn, connectionID int, timestamp time.Time, metrics []map[string]any) error

	// EnsurePartition ensures a partition exists for the given timestamp
	EnsurePartition(ctx context.Context, datastoreConn *pgxpool.Conn, timestamp time.Time) error

	// GetConfig returns the probe configuration
	GetConfig() *ProbeConfig

	// IsDatabaseScoped returns true if the probe should be executed for each database
	IsDatabaseScoped() bool
}

// ExtensionProbe is implemented by probes that require a PostgreSQL
// extension. The scheduler uses this to record why a probe is unavailable.
type ExtensionProbe interface {
	GetExtensionName() string
}

// ServerWideViewProbe is implemented by a database-scoped probe whose
// query reads a view that returns the same server-wide rows whichever
// database it is read from, such as pg_stat_statements. The probe stays
// database-scoped because the extension behind the view is installed per
// database and may be missing from the database the collector connects to
// first, but the scheduler stops at the first database where Execute
// finds the extension and succeeds, so the rows are stored once per
// collection rather than once for each database that has the extension
// (GitHub issue #762).
type ServerWideViewProbe interface {
	ReadsServerWideView() bool
}

// ReadsServerWideView reports whether probe reads a server-wide view, as
// ServerWideViewProbe describes.
func ReadsServerWideView(probe MetricsProbe) bool {
	p, ok := probe.(ServerWideViewProbe)
	return ok && p.ReadsServerWideView()
}

// ErrExtensionNotInstalled is returned by an extension probe's Execute
// when the required extension is not installed in the database being
// probed. It is not a failure: the scheduler treats it as the verdict
// "absent here" and records the probe as unavailable for that reason,
// rather than logging it as an error. Reporting absence explicitly is
// what lets the scheduler tell an absent extension apart from one that
// is installed but currently has nothing to report.
var ErrExtensionNotInstalled = errors.New("extension not installed")

// BaseMetricsProbe provides common probe functionality
type BaseMetricsProbe struct {
	config         *ProbeConfig
	databaseScoped bool
}

// GetName returns the probe name
func (bp *BaseMetricsProbe) GetName() string {
	return bp.config.Name
}

// GetTableName returns the metrics table name (without schema)
func (bp *BaseMetricsProbe) GetTableName() string {
	return bp.config.Name
}

// IsDatabaseScoped returns true if the probe should be executed for each database
func (bp *BaseMetricsProbe) IsDatabaseScoped() bool {
	return bp.databaseScoped
}

// GetConfig returns the probe configuration
func (bp *BaseMetricsProbe) GetConfig() *ProbeConfig {
	return bp.config
}

// CheckViewExists checks whether a view exists in pg_catalog.
func CheckViewExists(
	ctx context.Context,
	conn *pgxpool.Conn,
	viewName string,
) (bool, error) {
	var exists bool
	err := conn.QueryRow(ctx, sqlmarker.Tag(`
        SELECT EXISTS(
            SELECT 1 FROM pg_catalog.pg_views
            WHERE schemaname = 'pg_catalog'
              AND viewname = $1
        )
    `), viewName).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf(
			"failed to check if view %s exists: %w",
			viewName, err)
	}
	return exists, nil
}

// EnsurePartition creates the partition for the given timestamp
// if it does not already exist.
func (bp *BaseMetricsProbe) EnsurePartition(
	ctx context.Context,
	datastoreConn *pgxpool.Conn,
	timestamp time.Time,
) error {
	return EnsurePartition(ctx, datastoreConn, bp.GetTableName(), timestamp)
}
