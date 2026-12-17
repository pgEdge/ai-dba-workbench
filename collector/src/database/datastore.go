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
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pgedge/ai-workbench/pkg/connstring"
	"github.com/pgedge/ai-workbench/pkg/datastoreconfig"
	"github.com/pgedge/ai-workbench/pkg/hostvalidation"
	"github.com/pgedge/ai-workbench/pkg/logger"
	"github.com/pgedge/ai-workbench/pkg/sqlmarker"
)

// Config interface defines the minimal configuration needed by Datastore
// This avoids importing the main package
type Config interface {
	Validate() error
	GetPgHost() string
	GetPgHostAddr() string
	GetPgDatabase() string
	GetPgUsername() string
	GetPgPassword() string
	GetPgPort() int
	GetPgSSLMode() string
	GetPgSSLCert() string
	GetPgSSLKey() string
	GetPgSSLRootCert() string
	GetDatastorePoolMaxConnections() int
	GetDatastorePoolMaxIdleSeconds() int

	// GetUseColdFrontForMetrics reports whether the metrics.* tables are
	// stored in pgEdge ColdFront rather than as partitioned tables.
	GetUseColdFrontForMetrics() bool
}

// Datastore represents a connection to the PostgreSQL datastore
type Datastore struct {
	pool   *pgxpool.Pool
	config Config
}

// NewDatastore initializes the datastore connection
func NewDatastore(config Config) (*Datastore, error) {
	if err := config.Validate(); err != nil {
		return nil, fmt.Errorf("invalid configuration: %w", err)
	}

	ds := &Datastore{
		config: config,
	}

	if err := ds.connect(); err != nil {
		return nil, err
	}

	if err := ds.initializeSchema(); err != nil {
		ds.Close()
		return nil, fmt.Errorf("failed to initialize schema: %w", err)
	}

	return ds, nil
}

// connect establishes a connection pool to the PostgreSQL datastore
func (ds *Datastore) connect() error {
	connStr := ds.buildConnectionString()

	// Parse the pgx connection config
	poolConfig, err := pgxpool.ParseConfig(connStr)
	if err != nil {
		return fmt.Errorf("failed to parse connection string: %w", err)
	}

	// pgx would send hostaddr to the server as a startup parameter, which
	// PostgreSQL refuses; dial it in place of resolving the host instead,
	// keeping the host name for TLS verification.
	if lookup, ok, err := hostvalidation.TakeHostAddr(poolConfig.ConnConfig.RuntimeParams); ok {
		if err != nil {
			return fmt.Errorf("invalid datastore hostaddr: %w", err)
		}
		poolConfig.ConnConfig.LookupFunc = lookup
	}

	// Configure pool settings
	maxConns := ds.config.GetDatastorePoolMaxConnections()
	if maxConns > math.MaxInt32 {
		maxConns = math.MaxInt32 // Limit to int32 max value
	}
	poolConfig.MaxConns = int32(maxConns) // #nosec G115 - safe after bounds check
	poolConfig.MaxConnIdleTime = time.Duration(ds.config.GetDatastorePoolMaxIdleSeconds()) * time.Second
	poolConfig.HealthCheckPeriod = 1 * time.Minute

	// Create the pool
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return fmt.Errorf("failed to create connection pool: %w", err)
	}

	// Test the connection pool by pinging
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return fmt.Errorf("failed to ping database: %w", err)
	}

	ds.pool = pool
	return nil
}

// buildConnectionString builds a PostgreSQL connection string from config
func (ds *Datastore) buildConnectionString() string {
	cfg := ds.config

	dsCfg := datastoreconfig.DatastoreConfig{
		Host:        cfg.GetPgHost(),
		HostAddr:    cfg.GetPgHostAddr(),
		Database:    cfg.GetPgDatabase(),
		Username:    cfg.GetPgUsername(),
		Password:    cfg.GetPgPassword(),
		Port:        cfg.GetPgPort(),
		SSLMode:     cfg.GetPgSSLMode(),
		SSLCert:     cfg.GetPgSSLCert(),
		SSLKey:      cfg.GetPgSSLKey(),
		SSLRootCert: cfg.GetPgSSLRootCert(),
	}

	return connstring.BuildFromConfig(dsCfg, "pgEdge AI DBA Workbench - Metric Storage")
}

const (
	// defaultPrepareStorageTimeout bounds PrepareMetricsStorage in the
	// default mode, where it only reads the local datastore's catalog.
	defaultPrepareStorageTimeout = 10 * time.Second

	// coldFrontPrepareStorageTimeout bounds PrepareMetricsStorage under
	// ColdFront, where it also attaches the Iceberg catalog
	// (coldfront.ensure_attached()) and creates the namespace in it, both
	// round trips over the network to the Lakekeeper catalog and object
	// storage, which a cold start can take well over 10 seconds to make.
	coldFrontPrepareStorageTimeout = 60 * time.Second
)

// prepareMetricsStorageTimeout returns the bound on PrepareMetricsStorage
// for the configured storage mode.
func prepareMetricsStorageTimeout(useColdFront bool) time.Duration {
	if useColdFront {
		return coldFrontPrepareStorageTimeout
	}
	return defaultPrepareStorageTimeout
}

// initializeSchema creates the necessary database schema if it doesn't exist
func (ds *Datastore) initializeSchema() error {
	logger.Info("Initializing database schema...")

	conn, err := ds.GetConnection()
	if err != nil {
		return fmt.Errorf("failed to get connection: %w", err)
	}
	defer ds.ReturnConnection(conn)

	// Refuse a datastore that cannot hold metrics in the configured
	// storage mode before any migration touches it.
	useColdFront := ds.config.GetUseColdFrontForMetrics()
	ctx, cancel := context.WithTimeout(context.Background(), prepareMetricsStorageTimeout(useColdFront))
	defer cancel()
	if err := PrepareMetricsStorage(ctx, conn, useColdFront); err != nil {
		return err
	}

	// Use the schema manager to apply migrations
	schemaManager := NewSchemaManager(WithColdFrontMetrics(useColdFront))
	if err := schemaManager.Migrate(conn); err != nil {
		return fmt.Errorf("failed to migrate schema: %w", err)
	}

	ensureEmbeddingsAfterMigrate(conn, useColdFront)

	logger.Info("Database schema initialized")
	return nil
}

// GetConnection retrieves a connection from the pool with a default 5-second timeout
func (ds *Datastore) GetConnection() (*pgxpool.Conn, error) {
	// Create a context with timeout for datastore connections
	// Datastore should be local and fast, so use a shorter timeout
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return ds.pool.Acquire(ctx)
}

// GetConnectionWithContext retrieves a connection from the pool using the provided context
// This allows callers to specify their own timeout when they need to wait longer
// (e.g., when storing probe metrics during high load)
func (ds *Datastore) GetConnectionWithContext(ctx context.Context) (*pgxpool.Conn, error) {
	return ds.pool.Acquire(ctx)
}

// ReturnConnection returns a connection to the pool
// Note: With pgxpool, connections are released rather than returned
func (ds *Datastore) ReturnConnection(conn *pgxpool.Conn) {
	if conn != nil {
		conn.Release()
	}
}

// Close closes the datastore connection pool
func (ds *Datastore) Close() {
	if ds.pool != nil {
		ds.pool.Close()
	}
}

// The collector re-reads its own connections table on every collection
// cycle and writes back connection errors, so those statements are
// tagged as Workbench-internal to keep them out of the server's Top
// Queries panel when monitoring queries are hidden. See sqlmarker.Tag
// for why the marker sits immediately after the leading keyword.
//
// deleted_at IS NULL skips a connection the server is purging after a
// delete (issue #669). Marking it deleted also clears is_monitored, but
// a later update must not be able to bring a deleted connection back
// into collection.
var (
	monitoredConnectionsQuery = sqlmarker.Tag(`
        SELECT id, name, host, hostaddr, port, database_name, username,
               password_encrypted, sslmode, sslcert, sslkey, sslrootcert,
               owner_username, owner_token, updated_at, connection_error
        FROM connections
        WHERE is_monitored = TRUE AND deleted_at IS NULL
    `)

	monitoredConnectionByIDQuery = sqlmarker.Tag(`
        SELECT id, name, host, hostaddr, port, database_name, username,
               password_encrypted, sslmode, sslcert, sslkey, sslrootcert,
               owner_username, owner_token, updated_at, connection_error
        FROM connections
        WHERE id = $1 AND is_monitored = TRUE AND deleted_at IS NULL
    `)

	// setConnectionErrorStatement leaves updated_at alone. That column
	// records when someone last edited the connection, and the collector
	// rebuilds a connection's pool when it changes; stamping it here
	// rebuilt a healthy pool after every recovery and, because the MCP
	// query_datastore tool returns it, recorded when each connect attempt
	// failed or recovered, which tells a quick refusal from a slow
	// timeout. The error path removes the pool itself.
	setConnectionErrorStatement = sqlmarker.Tag(
		"UPDATE connections SET connection_error = $1 " +
			"WHERE id = $2 AND deleted_at IS NULL")
)

// GetMonitoredConnections returns all connections that should be monitored
func (ds *Datastore) GetMonitoredConnections() ([]MonitoredConnection, error) {
	conn, err := ds.GetConnection()
	if err != nil {
		return nil, fmt.Errorf("failed to get connection: %w", err)
	}
	defer ds.ReturnConnection(conn)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rows, err := conn.Query(ctx, monitoredConnectionsQuery)
	if err != nil {
		return nil, fmt.Errorf("failed to query monitored connections: %w", err)
	}
	defer rows.Close()

	var connections []MonitoredConnection
	for rows.Next() {
		var c MonitoredConnection
		if err := rows.Scan(
			&c.ID, &c.Name, &c.Host, &c.HostAddr, &c.Port,
			&c.DatabaseName, &c.Username, &c.PasswordEncrypted,
			&c.SSLMode, &c.SSLCert, &c.SSLKey, &c.SSLRootCert,
			&c.OwnerUsername, &c.OwnerToken, &c.UpdatedAt,
			&c.ConnectionError,
		); err != nil {
			return nil, fmt.Errorf("failed to scan connection row: %w", err)
		}
		connections = append(connections, c)
	}

	return connections, rows.Err()
}

// GetMonitoredConnectionByID returns a single monitored connection by its ID
func (ds *Datastore) GetMonitoredConnectionByID(connectionID int) (MonitoredConnection, error) {
	conn, err := ds.GetConnection()
	if err != nil {
		return MonitoredConnection{}, fmt.Errorf("failed to get connection: %w", err)
	}
	defer ds.ReturnConnection(conn)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var c MonitoredConnection
	err = conn.QueryRow(ctx, monitoredConnectionByIDQuery,
		connectionID).Scan(
		&c.ID, &c.Name, &c.Host, &c.HostAddr, &c.Port,
		&c.DatabaseName, &c.Username, &c.PasswordEncrypted,
		&c.SSLMode, &c.SSLCert, &c.SSLKey, &c.SSLRootCert,
		&c.OwnerUsername, &c.OwnerToken, &c.UpdatedAt,
		&c.ConnectionError,
	)
	if err != nil {
		return MonitoredConnection{}, fmt.Errorf("failed to get monitored connection %d: %w", connectionID, err)
	}

	return c, nil
}

// StoredConnectionError is the only text the scheduler stores in
// connections.connection_error when it cannot connect to a monitored
// server. The server returns that column through its cluster and
// topology views, and the alerter copies it into connection alerts, so
// it must not say why the attempt failed: pgx's error names the dialed
// address and port and tells a refused connection from a timeout, a TLS
// failure or the target's own error, such as a failed password, which
// would let anyone able to save a connection probe the hosts and ports
// the collector can reach. The full error goes to the collector log.
const StoredConnectionError = "unable to connect to the database server"

// SetConnectionError updates the connection_error column for a connection.
// Pass nil to clear the error, or a string pointer to set it.
func SetConnectionError(ctx context.Context, conn *pgxpool.Conn, connectionID int, errorMsg *string) error {
	_, err := conn.Exec(ctx, setConnectionErrorStatement,
		errorMsg, connectionID)
	return err
}
