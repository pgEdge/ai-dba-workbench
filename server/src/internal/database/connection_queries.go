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
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgedge/ai-workbench/pkg/connstring"
	"github.com/pgedge/ai-workbench/pkg/crypto"
	"github.com/pgedge/ai-workbench/pkg/hostvalidation"
	"github.com/pgedge/ai-workbench/pkg/rollback"
	"github.com/pgedge/ai-workbench/pkg/sqlmarker"
	"github.com/pgedge/ai-workbench/server/internal/config"
)

// MonitoredConnection represents a connection stored in the datastore.
// The MarshalJSON method controls API serialization; sql.NullString
// fields that should appear in JSON responses are converted to plain
// strings (or omitted when NULL).
type MonitoredConnection struct {
	ID                int            `json:"-"`
	Name              string         `json:"-"`
	Description       string         `json:"-"`
	Host              string         `json:"-"`
	HostAddr          sql.NullString `json:"-"`
	Port              int            `json:"-"`
	DatabaseName      string         `json:"-"`
	Username          string         `json:"-"`
	PasswordEncrypted sql.NullString `json:"-"`
	SSLMode           sql.NullString `json:"-"`
	SSLCert           sql.NullString `json:"-"`
	SSLKey            sql.NullString `json:"-"`
	SSLRootCert       sql.NullString `json:"-"`
	OwnerUsername     sql.NullString `json:"-"`
	OwnerToken        sql.NullString `json:"-"`
	IsMonitored       bool           `json:"-"`
	IsShared          bool           `json:"-"`
	MembershipSource  string         `json:"-"`
}

// MarshalJSON serializes MonitoredConnection for API responses.
// Nullable string fields are emitted as plain JSON strings when valid
// and omitted when NULL, so the client receives flat values instead of
// the nested {"String":"...","Valid":true} representation that
// sql.NullString produces by default.
func (mc MonitoredConnection) MarshalJSON() ([]byte, error) {
	type jsonConn struct {
		ID               int     `json:"id"`
		Name             string  `json:"name"`
		Description      string  `json:"description"`
		Host             string  `json:"host"`
		Port             int     `json:"port"`
		DatabaseName     string  `json:"database_name"`
		Username         string  `json:"username"`
		SSLMode          *string `json:"ssl_mode,omitempty"`
		SSLCert          *string `json:"ssl_cert_path,omitempty"`
		SSLKey           *string `json:"ssl_key_path,omitempty"`
		SSLRootCert      *string `json:"ssl_root_cert_path,omitempty"`
		IsMonitored      bool    `json:"is_monitored"`
		IsShared         bool    `json:"is_shared"`
		MembershipSource string  `json:"membership_source,omitempty"`
	}

	out := jsonConn{
		ID:               mc.ID,
		Name:             mc.Name,
		Description:      mc.Description,
		Host:             mc.Host,
		Port:             mc.Port,
		DatabaseName:     mc.DatabaseName,
		Username:         mc.Username,
		IsMonitored:      mc.IsMonitored,
		IsShared:         mc.IsShared,
		MembershipSource: mc.MembershipSource,
	}

	if mc.SSLMode.Valid && mc.SSLMode.String != "" {
		s := mc.SSLMode.String
		out.SSLMode = &s
	}
	if mc.SSLCert.Valid && mc.SSLCert.String != "" {
		s := mc.SSLCert.String
		out.SSLCert = &s
	}
	if mc.SSLKey.Valid && mc.SSLKey.String != "" {
		s := mc.SSLKey.String
		out.SSLKey = &s
	}
	if mc.SSLRootCert.Valid && mc.SSLRootCert.String != "" {
		s := mc.SSLRootCert.String
		out.SSLRootCert = &s
	}

	return json.Marshal(out)
}

// ConnectionListItem is a simplified connection for API responses
type ConnectionListItem struct {
	ID               int    `json:"id"`
	Name             string `json:"name"`
	Description      string `json:"description"`
	Host             string `json:"host"`
	Port             int    `json:"port"`
	DatabaseName     string `json:"database_name"`
	IsMonitored      bool   `json:"is_monitored"`
	IsShared         bool   `json:"is_shared"`
	OwnerUsername    string `json:"owner_username"`
	ClusterID        *int   `json:"cluster_id"`
	MembershipSource string `json:"membership_source"`
}

// DatabaseInfo represents a database on a PostgreSQL server
type DatabaseInfo struct {
	Name     string `json:"name"`
	Owner    string `json:"owner"`
	Encoding string `json:"encoding"`
	Size     string `json:"size"`
}

// ConnectionCreateParams contains parameters for creating a new connection
type ConnectionCreateParams struct {
	Name          string
	Description   *string
	Host          string
	HostAddr      *string
	Port          int
	DatabaseName  string
	Username      string
	Password      string // Will be encrypted
	SSLMode       *string
	SSLCert       *string
	SSLKey        *string
	SSLRootCert   *string
	IsShared      bool
	IsMonitored   bool
	OwnerUsername string // Set from authenticated user
}

// ConnectionUpdateParams contains parameters for updating a connection
// Only non-nil fields will be updated
type ConnectionUpdateParams struct {
	Name         *string
	Description  *string
	Host         *string
	HostAddr     *string
	Port         *int
	DatabaseName *string
	Username     *string
	Password     *string // Will be encrypted if provided
	SSLMode      *string
	SSLCert      *string
	SSLKey       *string
	SSLRootCert  *string
	IsShared     *bool
	IsMonitored  *bool
}

// scanFullConnection scans a row into a MonitoredConnection struct.
// The row must contain columns in this order:
// id, name, description, host, hostaddr, port, database_name, username,
// password_encrypted, sslmode, sslcert, sslkey, sslrootcert,
// owner_username, owner_token, is_monitored, is_shared, membership_source
//
// description is scanned through a sql.NullString because the column
// was nullable before collector schema migration #17, so a row written
// by an older server may still hold NULL; a NULL reads back as the
// empty string rather than failing the whole scan.
func scanFullConnection(scanner interface{ Scan(...any) error }) (*MonitoredConnection, error) {
	var conn MonitoredConnection
	var description sql.NullString
	err := scanner.Scan(
		&conn.ID, &conn.Name, &description, &conn.Host, &conn.HostAddr, &conn.Port,
		&conn.DatabaseName, &conn.Username, &conn.PasswordEncrypted,
		&conn.SSLMode, &conn.SSLCert, &conn.SSLKey, &conn.SSLRootCert,
		&conn.OwnerUsername, &conn.OwnerToken, &conn.IsMonitored, &conn.IsShared,
		&conn.MembershipSource,
	)
	if err != nil {
		return nil, err
	}
	conn.Description = description.String
	return &conn, nil
}

// scanConnectionListItem scans a row into the supplied ConnectionListItem
// in place. The caller owns the destination struct so the helper does
// no heap allocation per row; this matters in the scanAll callback used
// by GetAllConnections where the closure is invoked once per scanned
// row. The row must contain columns in this order: id, name, description,
// host, port, database_name, is_monitored, is_shared, owner_username,
// cluster_id, membership_source. A NULL description reads back as the
// empty string, for the reason given on scanFullConnection.
func scanConnectionListItem(conn *ConnectionListItem, scanner interface{ Scan(...any) error }) error {
	var description sql.NullString
	if err := scanner.Scan(
		&conn.ID, &conn.Name, &description, &conn.Host, &conn.Port,
		&conn.DatabaseName, &conn.IsMonitored, &conn.IsShared, &conn.OwnerUsername,
		&conn.ClusterID, &conn.MembershipSource,
	); err != nil {
		return err
	}
	conn.Description = description.String
	return nil
}

// DefaultDatastoreStatementTimeout is the server-side statement timeout
// applied to every connection in the datastore pool when the
// configuration does not name one, on a datastore with no query timeout
// floor. It matches LongQueryTimeout, the longest context deadline an
// ordinary handler grants a datastore query, so no query that completes
// in time starts failing; what it adds is a bound that survives a lost
// cancel request, which a client-side context cancellation does not.
// Without it a runaway query keeps holding one of the pool's
// connections (config.DefaultPoolMaxConns unless configured) long after
// the HTTP request is gone. Where QueryTimeout raises request deadlines
// (a configured query_timeout, or a ColdFront datastore), the default
// statement timeout rises with them; see defaultStatementTimeout.
const DefaultDatastoreStatementTimeout = 30 * time.Second

// ConnectionDeleteTimeout is the budget for marking a connection
// deleted. The mark also deletes the connection's rows from every
// non-metrics table that cascades from it (alerts, history and the
// like), which DefaultDatastoreStatementTimeout and the ten seconds the
// other connection handlers allow may not cover (issue #480); the
// metrics themselves are purged later by ConnectionPurger. The
// longest budget the server grants any request is the HTTP server's 300
// second WriteTimeout (internal/mcp/http_server.go), which exists for LLM
// agentic loops; four minutes is the most the delete can take and still
// leave time to write its response within that limit. DeleteConnection
// applies it as a transaction-local statement_timeout, overriding the
// pool-wide one, and deleteConnection uses it as the request deadline.
const ConnectionDeleteTimeout = 4 * time.Minute

// defaultStatementTimeout is the statement timeout used when
// statement_timeout is unset: DefaultDatastoreStatementTimeout, raised
// to the query timeout floor so that PostgreSQL does not cancel a
// statement the request would still have waited for.
func defaultStatementTimeout(queryTimeoutFloor time.Duration) time.Duration {
	return max(DefaultDatastoreStatementTimeout, queryTimeoutFloor)
}

// statementTimeoutParam formats timeout as the statement_timeout
// startup parameter: a bare count of milliseconds (see
// resolveStatementTimeout).
func statementTimeoutParam(timeout time.Duration) string {
	return strconv.FormatInt(timeout.Milliseconds(), 10)
}

// resolveStatementTimeout turns the configured statement_timeout into
// the value to send as a startup runtime parameter. An empty string
// selects DefaultDatastoreStatementTimeout; NewDatastore replaces that
// with defaultStatementTimeout once it knows the datastore kind. The
// result is always a plain integer count of milliseconds, which is the
// unit Postgres assumes for a bare statement_timeout number, so neither the Go
// duration syntax nor a locale-dependent unit suffix ever reaches the
// server. A zero duration disables the timeout (Postgres treats 0 as
// "no limit"); a negative duration is rejected because Postgres would
// reject it at connection time, and failing here names the offending
// configuration key instead.
func resolveStatementTimeout(value string) (string, error) {
	timeout, err := parseStatementTimeout(value)
	if err != nil {
		return "", err
	}
	return statementTimeoutParam(timeout), nil
}

// parseStatementTimeout parses and validates the configured
// statement_timeout as resolveStatementTimeout describes, returning the
// duration rather than the startup parameter.
func parseStatementTimeout(value string) (time.Duration, error) {
	timeout := DefaultDatastoreStatementTimeout
	if value != "" {
		parsed, err := time.ParseDuration(value)
		if err != nil {
			return 0, fmt.Errorf("invalid statement_timeout: %w", err)
		}
		timeout = parsed
	}

	if timeout < 0 {
		return 0, fmt.Errorf("invalid statement_timeout: %s is negative", value)
	}

	return timeout, nil
}

// settleStatementTimeout returns the statement timeout for a datastore
// whose request deadlines are raised to queryTimeoutFloor. An unset
// statement_timeout (explicit false) takes defaultStatementTimeout. An
// explicit non-zero value below the floor is raised to the floor, and
// raised reports it, because PostgreSQL would otherwise cancel
// statements that the request is still waiting for: installs upgraded
// from an example configuration that set "30s" would keep failing on
// ColdFront (issue #891). Zero, which disables the timeout, and values
// at or above the floor are kept as given.
func settleStatementTimeout(configured time.Duration, explicit bool, queryTimeoutFloor time.Duration) (timeout time.Duration, raised bool) {
	if !explicit {
		return defaultStatementTimeout(queryTimeoutFloor), false
	}
	if configured > 0 && configured < queryTimeoutFloor {
		return queryTimeoutFloor, true
	}
	return configured, false
}

// coldFrontDatastoreQuery reports whether the datastore stores metrics in
// pgEdge ColdFront: the coldfront extension is installed, or a relation
// in the metrics schema is a view, as every one is there (issue #755).
// It reads the catalog only. The extension is checked as well as the
// views because it is installed before the collector's migrations
// create them, so a server started first still detects ColdFront.
const coldFrontDatastoreQuery = `
    SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'coldfront')
        OR EXISTS (SELECT 1 FROM pg_class c
                   JOIN pg_namespace n ON n.oid = c.relnamespace
                   WHERE n.nspname = 'metrics' AND c.relkind = 'v')
`

// datastoreExecMode returns the query execution mode for the datastore
// pool. On plain PostgreSQL it is pgx's default, which caches a named
// prepared statement per query on each connection.
//
// On a pgEdge ColdFront datastore that cache is unsafe. ColdFront
// attaches its Iceberg catalog ("ice") inside the transaction that first
// plans a statement over a metrics view; when that transaction rolls
// back, as every statement timeout, cancellation and read-only
// rollback.Tx does, the attach is undone, and executing the cached
// statement again on that pooled connection fails with 'Binder Error:
// Catalog "ice" does not exist!'. QueryExecModeDescribeExec never
// creates a named prepared statement: each execution parses the
// statement afresh on the unnamed statement, in its own transaction,
// while parameter and result types still come from the server's
// description, as in the default mode. It costs one extra round trip
// per query.
func datastoreExecMode(coldFront bool) pgx.QueryExecMode {
	if coldFront {
		return pgx.QueryExecModeDescribeExec
	}
	return pgx.QueryExecModeCacheStatement
}

// detectColdFrontDatastore opens one connection with connConfig and
// reports whether the datastore is a pgEdge ColdFront one
// (coldFrontDatastoreQuery).
func detectColdFrontDatastore(ctx context.Context, connConfig *pgx.ConnConfig) (bool, error) {
	conn, err := pgx.ConnectConfig(ctx, connConfig.Copy())
	if err != nil {
		return false, fmt.Errorf("failed to connect to datastore: %w", err)
	}
	defer conn.Close(context.WithoutCancel(ctx)) //nolint:errcheck // best-effort close of a probe connection
	var coldFront bool
	if err := conn.QueryRow(ctx, coldFrontDatastoreQuery).Scan(&coldFront); err != nil {
		return false, fmt.Errorf("failed to detect the datastore kind: %w", err)
	}
	return coldFront, nil
}

// NewDatastore creates a new datastore connection
func NewDatastore(cfg *config.DatabaseConfig, serverSecret string) (*Datastore, error) {
	if cfg == nil {
		return nil, fmt.Errorf("database configuration is required")
	}

	connStr := cfg.BuildConnectionString()

	// Parse and configure pool
	poolConfig, err := pgxpool.ParseConfig(connStr)
	if err != nil {
		return nil, fmt.Errorf("failed to parse connection string: %w", err)
	}

	// Set application name. ParseConfig always allocates RuntimeParams,
	// so the map needs no nil check.
	poolConfig.ConnConfig.RuntimeParams["application_name"] = "pgEdge AI DBA Workbench - Server"

	// Validate the timeouts before connecting, so a bad value names its
	// configuration key rather than surfacing as a connection error.
	configuredQueryTimeout, err := resolveQueryTimeout(cfg.QueryTimeout)
	if err != nil {
		return nil, err
	}
	configuredStatementTimeout, err := parseStatementTimeout(cfg.StatementTimeout)
	if err != nil {
		return nil, err
	}

	// Apply pool settings with bounds checking to prevent overflow. An
	// unset pool_max_conns selects config.DefaultPoolMaxConns rather
	// than pgxpool's own default of max(4, NumCPU), which is far too
	// small for the API's dashboard fan-out (issue #478).
	poolConfig.MaxConns = config.DefaultPoolMaxConns
	if cfg.PoolMaxConns > 0 && cfg.PoolMaxConns <= math.MaxInt32 {
		poolConfig.MaxConns = int32(cfg.PoolMaxConns) //nolint:gosec // G115: bounds checked above
	}
	if cfg.PoolMinConns > 0 && cfg.PoolMinConns <= math.MaxInt32 {
		poolConfig.MinConns = int32(cfg.PoolMinConns) //nolint:gosec // G115: bounds checked above
	}
	if cfg.PoolMaxConnIdleTime != "" {
		idleTime, err := time.ParseDuration(cfg.PoolMaxConnIdleTime)
		if err != nil {
			return nil, fmt.Errorf("invalid pool_max_conn_idle_time: %w", err)
		}
		poolConfig.MaxConnIdleTime = idleTime
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Bound every statement server-side. See
	// DefaultDatastoreStatementTimeout for why the handlers' own
	// context deadlines are not enough on their own. The detection
	// probe runs with the configured value, or the plain default, so a
	// shorter role or database default cannot cancel it.
	poolConfig.ConnConfig.RuntimeParams["statement_timeout"] = statementTimeoutParam(configuredStatementTimeout)

	coldFront, err := detectColdFrontDatastore(ctx, poolConfig.ConnConfig)
	if err != nil {
		return nil, err
	}
	poolConfig.ConnConfig.DefaultQueryExecMode = datastoreExecMode(coldFront)

	// The statement timeout depends on the datastore kind, so it is
	// settled only now that detection has run.
	floor := effectiveQueryTimeoutFloor(configuredQueryTimeout, coldFront)
	statementTimeout, raised := settleStatementTimeout(configuredStatementTimeout, cfg.StatementTimeout != "", floor)
	if raised {
		log.Printf("[WARN] database.statement_timeout %s is shorter than the %s query timeout; using %s",
			cfg.StatementTimeout, floor, statementTimeout)
	}
	poolConfig.ConnConfig.RuntimeParams["statement_timeout"] = statementTimeoutParam(statementTimeout)

	// Create pool
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to create connection pool: %w", err)
	}

	// Verify connection
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("failed to connect to datastore: %w", err)
	}

	return &Datastore{
		pool:              pool,
		serverSecret:      serverSecret,
		queryTimeoutFloor: floor,
	}, nil
}

// Close closes the datastore connection pool
func (d *Datastore) Close() {
	if d.pool != nil {
		d.pool.Close()
	}
}

// GetAllConnections returns all connections from the datastore
func (d *Datastore) GetAllConnections(ctx context.Context) ([]ConnectionListItem, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	query := `
        SELECT id, name, description, host, port, database_name,
               is_monitored, is_shared, COALESCE(owner_username, ''),
               cluster_id, membership_source
        FROM connections
        WHERE deleted_at IS NULL
        ORDER BY name
    `

	rows, err := d.pool.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to query connections: %w", err)
	}
	connections, err := scanAll(rows, func(r pgx.Rows, conn *ConnectionListItem) error {
		// Scan directly into the destination scanAll provides; this
		// avoids the per-row *ConnectionListItem heap allocation the
		// old (*ConnectionListItem, error) signature required.
		return scanConnectionListItem(conn, r)
	})
	if err != nil {
		return nil, fmt.Errorf("failed to read connections: %w", err)
	}
	return connections, nil
}

// GetConnectionSharingInfo returns the sharing status and owner of a connection
func (d *Datastore) GetConnectionSharingInfo(ctx context.Context, id int) (isShared bool, ownerUsername string, err error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	query := `SELECT is_shared, COALESCE(owner_username, '') FROM connections WHERE id = $1 AND deleted_at IS NULL`
	err = d.pool.QueryRow(ctx, query, id).Scan(&isShared, &ownerUsername)
	if err != nil {
		return false, "", fmt.Errorf("failed to get connection sharing info: %w", err)
	}
	return isShared, ownerUsername, nil
}

// GetConnection returns a single connection by ID with decrypted password
func (d *Datastore) GetConnection(ctx context.Context, id int) (*MonitoredConnection, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	query := `
        SELECT id, name, description, host, hostaddr, port, database_name, username,
               password_encrypted, sslmode, sslcert, sslkey, sslrootcert,
               owner_username, owner_token, is_monitored, is_shared,
               membership_source
        FROM connections
        WHERE id = $1 AND deleted_at IS NULL
    `

	conn, err := scanFullConnection(d.pool.QueryRow(ctx, query, id))
	if err != nil {
		return nil, fmt.Errorf("failed to get connection: %w", err)
	}

	return conn, nil
}

// GetConnectionWithPassword returns a connection with the password decrypted
func (d *Datastore) GetConnectionWithPassword(ctx context.Context, id int) (*MonitoredConnection, string, error) {
	conn, err := d.GetConnection(ctx, id)
	if err != nil {
		return nil, "", err
	}

	// Decrypt password if present
	var password string
	if conn.PasswordEncrypted.Valid && conn.PasswordEncrypted.String != "" {
		if d.serverSecret == "" {
			return nil, "", fmt.Errorf("server secret is required to decrypt password")
		}
		password, err = crypto.DecryptPassword(conn.PasswordEncrypted.String, d.serverSecret)
		if err != nil {
			return nil, "", fmt.Errorf("failed to decrypt password: %w", err)
		}
	}

	return conn, password, nil
}

// UpdateConnectionName updates a connection's name
func (d *Datastore) UpdateConnectionName(ctx context.Context, id int, name string) (*MonitoredConnection, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	query := `
        UPDATE connections
        SET name = $2
        WHERE id = $1 AND deleted_at IS NULL
        RETURNING id, name, description, host, hostaddr, port, database_name, username,
                  password_encrypted, sslmode, sslcert, sslkey, sslrootcert,
                  owner_username, owner_token, is_monitored, is_shared,
                  membership_source
    `

	conn, err := scanFullConnection(d.pool.QueryRow(ctx, query, id, name))
	if err != nil {
		return nil, fmt.Errorf("failed to update connection: %w", err)
	}

	return conn, nil
}

// CreateConnection creates a new connection in the datastore
func (d *Datastore) CreateConnection(ctx context.Context, params ConnectionCreateParams) (*MonitoredConnection, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	// Encrypt password using shared crypto package
	var encryptedPassword *string
	if params.Password != "" {
		if d.serverSecret == "" {
			return nil, fmt.Errorf("server secret is required to encrypt password")
		}
		encrypted, err := crypto.EncryptPassword(params.Password, d.serverSecret)
		if err != nil {
			return nil, fmt.Errorf("failed to encrypt password: %w", err)
		}
		encryptedPassword = &encrypted
	}

	// An omitted description arrives as a nil pointer, which pgx binds
	// as NULL; naming the column in the INSERT stops its DEFAULT ''
	// from applying, so COALESCE supplies the empty string instead.
	query := `
        INSERT INTO connections (
            name, description, host, hostaddr, port, database_name, username,
            password_encrypted, sslmode, sslcert, sslkey, sslrootcert,
            owner_username, is_shared, is_monitored
        ) VALUES ($1, COALESCE($2, ''), $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
        RETURNING id, name, description, host, hostaddr, port, database_name, username,
                  password_encrypted, sslmode, sslcert, sslkey, sslrootcert,
                  owner_username, owner_token, is_monitored, is_shared,
                  membership_source
    `

	conn, err := scanFullConnection(d.pool.QueryRow(ctx, query,
		params.Name, params.Description, params.Host, params.HostAddr, params.Port,
		params.DatabaseName, params.Username, encryptedPassword, params.SSLMode,
		params.SSLCert, params.SSLKey, params.SSLRootCert, params.OwnerUsername,
		params.IsShared, params.IsMonitored,
	))
	if err != nil {
		return nil, fmt.Errorf("failed to create connection: %w", err)
	}

	return conn, nil
}

// DeleteConnection deletes a connection by ID. It is the first half of
// a two-step delete (issue #669): it marks the row deleted and removes
// everything that makes the connection visible or active, and the
// ConnectionPurger then removes the connection's metrics in bounded
// batches and finally the row itself. Callers see the connection gone
// as soon as this returns, because every reader filters on deleted_at
// IS NULL, whilst the metrics history, which can run to gigabytes, no
// longer has to go in one statement inside the request.
//
// In one transaction it sets deleted_at, switches monitoring and
// alerting off, detaches the connection from its cluster, and deletes
// the rows of every table outside the metrics schema that would cascade
// from the row (alerts, blackouts, thresholds, relationships and so
// on). When the connection was the last member of an auto-detected
// cluster, that cluster is deleted, so it stops appearing in
// autocomplete results (issue #238) and does not linger as an orphan
// (issue #963). Dismissing it instead left a row that still held its
// name in its group, so re-adding the server, which gives a binary or
// logical cluster a new auto_cluster_key, failed on
// clusters_group_name_unique, and the dismissal hid a Spock cluster,
// whose key does not change, for good. A cluster the user dismissed
// keeps its row, since that row is what stops auto-detection
// recreating it, and user-created clusters (auto_cluster_key IS NULL)
// are left alone.
//
// The transaction runs under a local statement_timeout of
// ConnectionDeleteTimeout, overriding the pool-wide one, so that a
// connection with a long alert history still completes. It does not
// take d.mu: the mutex guards no Go state here (d.pool never changes
// after construction), and consistency with concurrent writers rests on
// the transaction, as it must anyway, since the collector and alerter
// write to the same tables without the mutex.
func (d *Datastore) DeleteConnection(ctx context.Context, id int) error {
	for attempt := 1; ; attempt++ {
		retry, err := d.deleteConnectionOnce(ctx, id, attempt < deleteConnectionAttempts)
		if !retry {
			return err
		}
	}
}

// deleteConnectionAttempts bounds how many times DeleteConnection
// starts again because the connection moved to another cluster between
// reading its cluster and marking it. The last attempt locks the new
// cluster late rather than starting again. It is a variable so that
// tests can reach that last-attempt path.
var deleteConnectionAttempts = 3

// deleteConnectionOnce runs one DeleteConnection transaction. When
// mayRetry is true and the mark finds the connection in a cluster other
// than the one it locked, it rolls back and reports retry, since
// locking that cluster now, whilst holding the connection row, takes
// the locks in the opposite order to lockClusterMembers and can
// deadlock with a relationship edit in that cluster.
func (d *Datastore) deleteConnectionOnce(ctx context.Context, id int, mayRetry bool) (retry bool, err error) {
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("failed to begin delete connection transaction: %w", err)
	}
	defer rollback.Tx(ctx, tx) //nolint:errcheck // no-op after commit

	// set_config with is_local = true is the function form of SET
	// LOCAL, which takes the value as a bind parameter.
	if _, err := tx.Exec(ctx,
		`SELECT set_config('statement_timeout', $1, true)`,
		strconv.FormatInt(ConnectionDeleteTimeout.Milliseconds(), 10),
	); err != nil {
		return false, fmt.Errorf("failed to set delete connection statement timeout: %w", err)
	}

	// Lock the connection's auto-detected cluster before the
	// connection itself, the order lockClusterMembers uses, so that a
	// concurrent relationship edit in the cluster waits here rather
	// than deadlocking. The cluster is read without a lock; the mark
	// below returns the cluster the row was actually in, and the rare
	// connection moved in between makes the transaction start again.
	var currentCluster sql.NullInt64
	err = tx.QueryRow(ctx,
		`SELECT cluster_id FROM connections WHERE id = $1 AND deleted_at IS NULL`,
		id,
	).Scan(&currentCluster)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, ErrConnectionNotFound
		}
		return false, fmt.Errorf("failed to read connection cluster: %w", err)
	}
	if currentCluster.Valid {
		if err := lockAutoDetectedCluster(ctx, tx, currentCluster.Int64); err != nil {
			return false, err
		}
	}

	// Mark the row and capture the cluster it belonged to in one
	// statement. The locked subquery reads cluster_id before the UPDATE
	// clears it; doing both atomically avoids a window in which a
	// concurrent transaction could move the connection to another
	// cluster between a separate SELECT and UPDATE, causing us to
	// delete the wrong cluster. A row already marked counts as
	// missing, so a repeated DELETE answers 404.
	var clusterID sql.NullInt64
	err = tx.QueryRow(ctx, `
        UPDATE connections c
        SET deleted_at = CURRENT_TIMESTAMP,
            is_monitored = FALSE,
            enabled = FALSE,
            cluster_id = NULL,
            updated_at = CURRENT_TIMESTAMP
        FROM (
            SELECT id, cluster_id FROM connections
            WHERE id = $1 AND deleted_at IS NULL
            FOR UPDATE
        ) old
        WHERE c.id = old.id
        RETURNING old.cluster_id
    `, id).Scan(&clusterID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, ErrConnectionNotFound
		}
		return false, fmt.Errorf("failed to mark connection deleted: %w", err)
	}

	if mayRetry && clusterID.Valid &&
		(!currentCluster.Valid || clusterID.Int64 != currentCluster.Int64) {
		return true, nil
	}

	if err := deleteConnectionDependents(ctx, tx, id); err != nil {
		return false, err
	}

	// If the connection belonged to an auto-detected cluster and
	// that cluster is now empty, delete it.
	if clusterID.Valid {
		if _, err := deleteEmptyAutoDetectedCluster(ctx, tx, clusterID.Int64, nil); err != nil {
			return false, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("failed to commit delete connection transaction: %w", err)
	}
	return false, nil
}

// lockAutoDetectedCluster takes a FOR UPDATE lock on the cluster row
// when it is an auto-detected cluster the user has not dismissed, the
// only kind DeleteConnection may delete. The lock waits for any
// transaction adding a connection to the cluster, whose foreign key
// check holds a FOR KEY SHARE lock on the row; testing emptiness inside
// the DELETE alone would use a snapshot taken before that wait, delete
// the cluster and let ON DELETE SET NULL silently undo the assignment.
func lockAutoDetectedCluster(ctx context.Context, tx pgx.Tx, clusterID int64) error {
	if _, err := tx.Exec(ctx, `
        SELECT 1 FROM clusters
        WHERE id = $1
          AND auto_cluster_key IS NOT NULL
          AND dismissed = FALSE
        FOR UPDATE
    `, clusterID); err != nil {
		return fmt.Errorf("failed to lock auto-detected cluster: %w", err)
	}
	return nil
}

// deleteEmptyAutoDetectedCluster deletes the cluster when it is an
// auto-detected cluster the user has not dismissed and no connection
// belongs to it, and, when detectedIDs is not nil, none of those
// connections is still live. It locks the row first in its own
// statement (a no-op when the transaction already holds the lock), so
// the DELETE takes a fresh snapshot under READ COMMITTED and sees a
// connection another transaction added to the cluster before the lock
// was granted. It reports whether the row was deleted.
func deleteEmptyAutoDetectedCluster(ctx context.Context, tx pgx.Tx, clusterID int64, detectedIDs []int) (bool, error) {
	if err := lockAutoDetectedCluster(ctx, tx, clusterID); err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `
        DELETE FROM clusters
        WHERE id = $1
          AND auto_cluster_key IS NOT NULL
          AND dismissed = FALSE
          AND NOT EXISTS (
              SELECT 1 FROM connections WHERE cluster_id = $1
          )
          AND NOT EXISTS (
              SELECT 1 FROM connections
              WHERE id = ANY($2) AND deleted_at IS NULL
          )
    `, clusterID, detectedIDs)
	if err != nil {
		return false, fmt.Errorf("failed to delete empty auto-detected cluster: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// UpdateConnectionFull updates a connection with the provided parameters
// Only non-nil fields are updated
func (d *Datastore) UpdateConnectionFull(ctx context.Context, id int, params ConnectionUpdateParams) (*MonitoredConnection, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	// Build dynamic update query
	setClauses := []string{"updated_at = CURRENT_TIMESTAMP"}
	args := []any{}
	argNum := 1

	if params.Name != nil {
		setClauses = append(setClauses, fmt.Sprintf("name = $%d", argNum))
		args = append(args, *params.Name)
		argNum++
	}
	if params.Description != nil {
		setClauses = append(setClauses, fmt.Sprintf("description = $%d", argNum))
		args = append(args, *params.Description)
		argNum++
	}
	if params.Host != nil {
		setClauses = append(setClauses, fmt.Sprintf("host = $%d", argNum))
		args = append(args, *params.Host)
		argNum++
	}
	if params.HostAddr != nil {
		setClauses = append(setClauses, fmt.Sprintf("hostaddr = $%d", argNum))
		args = append(args, *params.HostAddr)
		argNum++
	}
	if params.Port != nil {
		setClauses = append(setClauses, fmt.Sprintf("port = $%d", argNum))
		args = append(args, *params.Port)
		argNum++
	}
	if params.DatabaseName != nil {
		setClauses = append(setClauses, fmt.Sprintf("database_name = $%d", argNum))
		args = append(args, *params.DatabaseName)
		argNum++
	}
	if params.Username != nil {
		setClauses = append(setClauses, fmt.Sprintf("username = $%d", argNum))
		args = append(args, *params.Username)
		argNum++
	}
	// On update, a nil, empty, or whitespace-only password means "keep the
	// existing password unchanged"; we silently skip the password_encrypted
	// column rather than overwriting it with an encrypted blank value. This
	// mirrors the documented "leave blank to keep unchanged" client behavior,
	// but is enforced here at the datastore layer as defense-in-depth so a
	// direct API call with a blank password can never clobber the stored
	// credential. A genuinely all-whitespace Postgres password is not a
	// credible real-world case, so treating it as "keep unchanged" is the
	// safer default.
	if params.Password != nil && strings.TrimSpace(*params.Password) != "" {
		if d.serverSecret == "" {
			return nil, fmt.Errorf("server secret is required to encrypt password")
		}
		encrypted, err := crypto.EncryptPassword(*params.Password, d.serverSecret)
		if err != nil {
			return nil, fmt.Errorf("failed to encrypt password: %w", err)
		}
		setClauses = append(setClauses, fmt.Sprintf("password_encrypted = $%d", argNum))
		args = append(args, encrypted)
		argNum++
	}
	if params.SSLMode != nil {
		setClauses = append(setClauses, fmt.Sprintf("sslmode = $%d", argNum))
		args = append(args, *params.SSLMode)
		argNum++
	}
	if params.SSLCert != nil {
		setClauses = append(setClauses, fmt.Sprintf("sslcert = $%d", argNum))
		args = append(args, *params.SSLCert)
		argNum++
	}
	if params.SSLKey != nil {
		setClauses = append(setClauses, fmt.Sprintf("sslkey = $%d", argNum))
		args = append(args, *params.SSLKey)
		argNum++
	}
	if params.SSLRootCert != nil {
		setClauses = append(setClauses, fmt.Sprintf("sslrootcert = $%d", argNum))
		args = append(args, *params.SSLRootCert)
		argNum++
	}
	if params.IsShared != nil {
		setClauses = append(setClauses, fmt.Sprintf("is_shared = $%d", argNum))
		args = append(args, *params.IsShared)
		argNum++
	}
	if params.IsMonitored != nil {
		setClauses = append(setClauses, fmt.Sprintf("is_monitored = $%d", argNum))
		args = append(args, *params.IsMonitored)
		argNum++
	}

	// Add the ID parameter
	args = append(args, id)

	query := fmt.Sprintf(`
        UPDATE connections
        SET %s
        WHERE id = $%d AND deleted_at IS NULL
        RETURNING id, name, description, host, hostaddr, port, database_name, username,
                  password_encrypted, sslmode, sslcert, sslkey, sslrootcert,
                  owner_username, owner_token, is_monitored, is_shared,
                  membership_source
    `, strings.Join(setClauses, ", "), argNum)

	conn, err := scanFullConnection(d.pool.QueryRow(ctx, query, args...))
	if err != nil {
		// No row means the connection does not exist or was marked for
		// deletion after the caller looked it up (issue #669).
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrConnectionNotFound
		}
		return nil, fmt.Errorf("failed to update connection: %w", err)
	}

	// Clear connection error so it shows as initializing until the collector re-probes
	_, _ = d.pool.Exec(ctx, "UPDATE connections SET connection_error = NULL WHERE id = $1 AND deleted_at IS NULL", id) //nolint:errcheck // best-effort cleanup

	return conn, nil
}

// BuildConnectionString creates a PostgreSQL connection string from a
// MonitoredConnection.
//
// The URL is assembled with net/url rather than by concatenation, so
// every component is escaped by construction. That matters most for the
// database name, which a caller may override: interpolating it directly
// let a name such as "mydb?host=evil.example.com&sslmode=disable" open
// the libpq query string and redirect the connection, sending the
// stored password to a host of the caller's choosing. url.URL escapes
// the '?' into the path, where pgx reads it back as part of the name.
//
// The stored host and hostaddr are checked before use
// (hostvalidation.CheckStoredTarget), so a row written before the API
// validated them, or by any other route, still cannot turn one target
// into a multi-host list or carry an injected port. A refused row
// returns ErrUnsafeConnectionTarget.
//
// The stored sslcert, sslkey and sslrootcert paths are checked against
// connection_security.ssl_cert_dir (SetSSLCertDir) for the same reason,
// because pgx reads those files as soon as it parses the string. A
// refused path returns ErrUnsafeSSLPath, whose text names no path.
//
// A row naming only one of sslcert and sslkey returns
// connstring.ErrIncompleteClientCert. The string always carries
// sslcertmode=disable unless both are named, so that pgx never completes
// the pair from the service account's defaults, and a half pair would
// otherwise connect silently without the certificate the user chose.
//
// The string always sets the password, empty when none is stored, and
// passfile=/dev/null, so that pgx never supplies a password from the
// service account's environment, service file or ~/.pgpass.
func (d *Datastore) BuildConnectionString(conn *MonitoredConnection, password string, databaseOverride string) (string, error) {
	hostaddr := ""
	if conn.HostAddr.Valid {
		hostaddr = conn.HostAddr.String
	}
	if err := hostvalidation.CheckStoredTarget(conn.Host, hostaddr); err != nil {
		return "", fmt.Errorf("connection %d: %w", conn.ID, ErrUnsafeConnectionTarget)
	}
	if err := d.checkStoredSSLPaths(conn); err != nil {
		log.Printf("[WARN] connection %d: refusing stored SSL file path: %v", conn.ID, err)
		return "", fmt.Errorf("connection %d: %w", conn.ID, ErrUnsafeSSLPath)
	}
	if err := connstring.CheckClientCertPair(validString(conn.SSLCert), validString(conn.SSLKey)); err != nil {
		return "", fmt.Errorf("connection %d: %w", conn.ID, err)
	}

	// Use override database if specified, otherwise use connection's default
	database := conn.DatabaseName
	if databaseOverride != "" {
		database = databaseOverride
	}

	// Build the userinfo component using net/url's userinfo encoders so
	// that characters with special meaning in the userinfo (notably ':'
	// and '@') are correctly percent-encoded. url.QueryEscape must NOT be
	// used here: it follows application/x-www-form-urlencoded rules and
	// encodes a space ' ' as '+', but '+' is a literal plus in a URL
	// userinfo component, so a password containing a space would round-trip
	// incorrectly. url.User/url.UserPassword apply the correct userinfo
	// encoding instead.
	//
	// When no password is stored, the password goes in the query string
	// instead, as an empty password= parameter, because pgx's URL parser
	// drops an empty userinfo password (user:@). Together with the empty
	// passfile, that stops pgx taking a password from PGPASSWORD,
	// PGSERVICE or the service account's ~/.pgpass, which is keyed on
	// host whilst the dial goes to hostaddr; see connstring.EmptyPassfile.
	params := url.Values{}
	var userinfo *url.Userinfo
	if password != "" {
		userinfo = url.UserPassword(conn.Username, password)
	} else {
		userinfo = url.User(conn.Username)
		params.Set(connstring.PasswordKey, "")
	}
	params.Set(connstring.PassfileKey, connstring.EmptyPassfile)

	// net.JoinHostPort brackets an IPv6 literal, so strip any brackets
	// the stored value already carries rather than nesting them.
	host := hostvalidation.BareHost(conn.Host)

	// The query parameters also carry the per-connection SSL settings
	// through to the pgx driver (e.g., verify-full with a custom CA).

	// As in libpq, hostaddr is the address connected to whilst host
	// stays the name TLS verifies the certificate against. pgx has no hostaddr keyword, so the dial
	// guard (GuardConnConfig) takes it out of the parsed runtime
	// parameters and pins the dial to it. With no host, the address
	// stands in for one, as libpq does. CheckStoredTarget has already
	// refused a hostaddr that is not an IP address.
	if hostaddr != "" {
		addr := hostvalidation.BareHost(hostaddr)
		params.Set(hostvalidation.HostAddrParam, addr)
		if host == "" {
			host = addr
		}
	}
	addParam := func(key string, value sql.NullString) {
		if value.Valid && value.String != "" {
			params.Set(key, value.String)
		}
	}
	addParam("sslmode", conn.SSLMode)
	addParam("sslrootcert", conn.SSLRootCert)
	addParam("sslcert", conn.SSLCert)
	addParam("sslkey", conn.SSLKey)
	// Without this pgx would complete a missing sslcert or sslkey from
	// the service account's ~/.postgresql or PGSSLCERT/PGSSLKEY and send
	// that certificate to the user-chosen host; see
	// connstring.NeedsSSLCertModeDisable.
	if connstring.NeedsSSLCertModeDisable(params.Get("sslcert"), params.Get("sslkey")) {
		params.Set(connstring.SSLCertModeKey, connstring.SSLCertModeDisable)
	}

	// pgx v5.12.0 (pgconn/parse_url.go) strips exactly one leading '/'
	// from the URL path, as libpq does, so "//name" would already reach
	// the server as "/name". Earlier pgx releases trimmed every leading
	// '/', though, and a name that begins with '/' (which PostgreSQL
	// allows) would then connect to a different database. Such a name
	// therefore travels in the dbname query parameter, which pgx applies
	// after the path, so it does not depend on how a given parser treats
	// the path; every other name keeps the conventional path form.
	path := "/" + database
	if strings.HasPrefix(database, "/") {
		path = "/"
		params.Set("dbname", database)
	}

	dsn := url.URL{
		Scheme:   "postgres",
		User:     userinfo,
		Host:     net.JoinHostPort(host, strconv.Itoa(conn.Port)),
		Path:     path,
		RawQuery: connstring.EncodeURIQuery(params),
	}

	return dsn.String(), nil
}

// ListDatabases returns a list of databases on a monitored server
func (d *Datastore) ListDatabases(ctx context.Context, connectionID int) ([]DatabaseInfo, error) {
	// First get the connection info
	conn, password, err := d.GetConnectionWithPassword(ctx, connectionID)
	if err != nil {
		return nil, fmt.Errorf("failed to get connection: %w", err)
	}

	// Build connection string to template1 (always exists)
	connStr, err := d.BuildConnectionString(conn, password, "template1")
	if err != nil {
		return nil, err
	}

	// Connect temporarily, connecting only to the addresses the policy permits
	poolConfig, err := pgxpool.ParseConfig(connStr)
	if err != nil {
		log.Printf("[ERROR] Unable to parse connection string for connection %d: %s",
			connectionID, strconv.Quote(describeParseConfigError(err)))
		return nil, fmt.Errorf("failed to connect to server: %w", ErrInvalidConnectionString)
	}
	d.GuardMonitoredConnConfig(&poolConfig.ConnConfig.Config)
	tempPool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to server: %w", err)
	}
	defer tempPool.Close()

	// Connect under ConnectMonitored, so that a failed connect takes the
	// same time to report whatever its cause (issue #850).
	if err := ConnectMonitored(ctx, tempPool.Ping); err != nil {
		return nil, fmt.Errorf("failed to connect to server: %w", err)
	}

	return queryDatabases(ctx, tempPool)
}

// listDatabasesQuery lists the databases a user can connect to. When a
// database is dropped part way through, pg_database_size returns NULL for
// it while the drop is still in progress, or raises invalid_catalog_name
// once the drop has committed; queryDatabases handles both. It carries
// sqlmarker.Comment so that the Top Queries panel can hide it (issue
// #960).
var listDatabasesQuery = sqlmarker.Tag(`
        SELECT
            d.datname AS name,
            pg_catalog.pg_get_userbyid(d.datdba) AS owner,
            pg_catalog.pg_encoding_to_char(d.encoding) AS encoding,
            pg_catalog.pg_size_pretty(pg_catalog.pg_database_size(d.datname)) AS size
        FROM pg_catalog.pg_database d
        WHERE d.datallowconn = true
          AND d.datname NOT IN ('template0', 'template1')
        ORDER BY d.datname
    `)

// listDatabasesAttempts bounds how many times queryDatabases runs the
// query when a database disappears between the catalog scan and the size
// calculation. Each retry takes a fresh snapshot that no longer sees the
// dropped database, so one retry normally suffices.
const listDatabasesAttempts = 3

// sqlStateInvalidCatalogName is the SQLSTATE PostgreSQL raises when a
// database named or identified in a query does not exist.
const sqlStateInvalidCatalogName = "3D000"

// rowQuerier is the subset of pgxpool.Pool and pgx.Tx that queryDatabases
// needs.
type rowQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// queryDatabases runs listDatabasesQuery, retrying when a database is
// dropped while it runs so that a concurrent DROP DATABASE does not fail
// the whole listing.
func queryDatabases(ctx context.Context, q rowQuerier) ([]DatabaseInfo, error) {
	var err error
	for attempt := 0; attempt < listDatabasesAttempts; attempt++ {
		var databases []DatabaseInfo
		databases, err = queryDatabasesOnce(ctx, q)
		if !isDatabaseDroppedError(err) {
			return databases, err
		}
	}
	return nil, err
}

// queryDatabasesOnce runs listDatabasesQuery a single time.
func queryDatabasesOnce(ctx context.Context, q rowQuerier) ([]DatabaseInfo, error) {
	rows, err := q.Query(ctx, listDatabasesQuery)
	if err != nil {
		return nil, fmt.Errorf("failed to query databases: %w", err)
	}
	databases, err := scanDatabases(rows)
	if err != nil {
		return nil, fmt.Errorf("failed to read databases: %w", err)
	}
	return databases, nil
}

// databaseRow is one row of listDatabasesQuery, with the size kept
// nullable so that a database dropped mid-query can be recognized.
type databaseRow struct {
	info DatabaseInfo
	size *string
}

// scanDatabases reads the rows of listDatabasesQuery, leaving out any
// database whose size is NULL because it was dropped while being listed.
func scanDatabases(rows pgx.Rows) ([]DatabaseInfo, error) {
	scanned, err := scanAll(rows, func(r pgx.Rows, row *databaseRow) error {
		return r.Scan(&row.info.Name, &row.info.Owner, &row.info.Encoding, &row.size)
	})
	if err != nil {
		return nil, err
	}
	databases := make([]DatabaseInfo, 0, len(scanned))
	for _, row := range scanned {
		if row.size == nil {
			continue
		}
		row.info.Size = *row.size
		databases = append(databases, row.info)
	}
	return databases, nil
}

// isDatabaseDroppedError reports whether err is PostgreSQL saying that a
// database does not exist.
func isDatabaseDroppedError(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == sqlStateInvalidCatalogName
}

// GetPool returns the underlying connection pool (for future metrics access)
func (d *Datastore) GetPool() *pgxpool.Pool {
	return d.pool
}

// validString returns the value of v, or "" when it is NULL.
func validString(v sql.NullString) string {
	if v.Valid {
		return v.String
	}
	return ""
}
