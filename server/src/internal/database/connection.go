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
	"errors"
	"fmt"
	"log"
	"math"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/pgedge/ai-workbench/pkg/connstring"
	"github.com/pgedge/ai-workbench/pkg/sqlmarker"
	"github.com/pgedge/ai-workbench/server/internal/config"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// reVectorDimensions matches vector column type with dimensions, e.g. "vector(1536)"
var reVectorDimensions = regexp.MustCompile(`vector\((\d+)\)`)

// ConnectionInfo holds a connection pool and its metadata
type ConnectionInfo struct {
	ConnString     string
	Pool           *pgxpool.Pool
	Metadata       map[string]TableInfo
	MetadataLoaded bool
}

// Client manages PostgreSQL connections and metadata
type Client struct {
	connections    map[string]*ConnectionInfo // keyed by connection string
	defaultConnStr string                     // current default connection string
	initialConnStr string                     // original connection string from env
	dbConfig       *config.DatabaseConfig     // database configuration for pool settings
	dialGuard      DialGuard                  // applied to every pool this client opens; nil for the datastore
	flightGen      uint64                     // ClientManager connect that made it; 0 if none
	mu             sync.RWMutex
}

// NewClient creates a new database client with optional database configuration
func NewClient(dbConfig *config.DatabaseConfig) *Client {
	return &Client{
		connections: make(map[string]*ConnectionInfo),
		dbConfig:    dbConfig,
	}
}

// NewClientWithConnectionString creates a new client with a specific connection string and database configuration
func NewClientWithConnectionString(connStr string, dbConfig *config.DatabaseConfig) *Client {
	c := &Client{
		connections:    make(map[string]*ConnectionInfo),
		initialConnStr: connStr,
		defaultConnStr: connStr,
		dbConfig:       dbConfig,
	}
	return c
}

// Connect establishes a connection to the default PostgreSQL database
func (c *Client) Connect() error {
	return c.connect(context.Background())
}

// connect is Connect with the first connection opened under ctx.
func (c *Client) connect(ctx context.Context) error {
	// If a connection string was already set (e.g., via NewClientWithConnectionString),
	// use that instead of reading from the environment
	c.mu.RLock()
	existingConnStr := c.defaultConnStr
	dbConfig := c.dbConfig
	c.mu.RUnlock()

	connStr := existingConnStr
	if connStr == "" {
		// Priority order for connection string:
		// 1. DatabaseConfig (if provided)
		// 2. PGEDGE_POSTGRES_CONNECTION_STRING environment variable
		// 3. Default fallback
		if dbConfig != nil && dbConfig.User != "" {
			// Build connection string from DatabaseConfig
			connStr = dbConfig.BuildConnectionString()
		} else {
			// No connection string set yet, read from environment
			connStr = os.Getenv("PGEDGE_POSTGRES_CONNECTION_STRING")
			if connStr == "" {
				connStr = "postgres://localhost/postgres?sslmode=prefer"
				log.Printf("[WARN] No database connection string configured, using fallback: %s", SanitizeConnStr(connStr))
			}
		}

		c.mu.Lock()
		c.initialConnStr = connStr
		c.defaultConnStr = connStr
		c.mu.Unlock()
	}

	return c.connectTo(ctx, connStr)
}

// ConnectTo establishes a connection to a specific PostgreSQL database
func (c *Client) ConnectTo(connStr string) error {
	return c.connectTo(context.Background(), connStr)
}

// connectTo is ConnectTo with the first connection opened under ctx, so
// that a caller can bound how long connecting may take.
func (c *Client) connectTo(ctx context.Context, connStr string) error {
	startTime := time.Now()

	c.mu.Lock()
	defer c.mu.Unlock()

	// Check if connection already exists
	if _, exists := c.connections[connStr]; exists {
		return nil // Already connected
	}

	// Add application_name to connection string if not already present.
	// The url.Parse error quotes the whole string, password included, so
	// neither it nor the pgx error below is returned: callers pass these
	// errors on to API and MCP responses (see ErrInvalidConnectionString).
	enhancedConnStr, err := addApplicationName(connStr, "pgEdge AI DBA Workbench")
	if err != nil {
		log.Printf("[ERROR] Connection string is not a valid URL")
		return fmt.Errorf("unable to enhance connection string: %w", ErrInvalidConnectionString)
	}

	// Parse connection string into pgxpool.Config
	poolConfig, err := pgxpool.ParseConfig(enhancedConnStr)
	if err != nil {
		log.Printf("[ERROR] Unable to parse connection string: %s",
			strconv.Quote(describeParseConfigError(err)))
		return fmt.Errorf("unable to parse connection string: %w", ErrInvalidConnectionString)
	}

	// A client for a monitored database restricts the addresses pgx
	// dials; one for the server's own datastore has no guard.
	if c.dialGuard != nil {
		c.dialGuard(&poolConfig.ConnConfig.Config)
	}

	// Log connection details if debug logging is enabled
	if GetLogLevel() >= LogLevelDebug {
		poolConfigMap := make(map[string]any)
		poolConfigMap["max_conns"] = poolConfig.MaxConns
		poolConfigMap["min_conns"] = poolConfig.MinConns
		poolConfigMap["max_conn_lifetime"] = poolConfig.MaxConnLifetime
		poolConfigMap["max_conn_idle_time"] = poolConfig.MaxConnIdleTime
		LogConnectionDetails(connStr, poolConfigMap)
	}

	if err := applyPoolSettings(poolConfig, c.dbConfig); err != nil {
		return err
	}

	// Set read-only transaction mode for all connections
	// This is enforced at the session level via default_transaction_read_only
	if poolConfig.ConnConfig.RuntimeParams == nil {
		poolConfig.ConnConfig.RuntimeParams = make(map[string]string)
	}
	poolConfig.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"

	// Reset each connection's session state before it rejoins the pool,
	// so nothing one caller sets is seen by the next (issue #709).
	poolConfig.AfterRelease = resetSessionOnRelease

	// The extended protocol refuses a query holding several statements,
	// so "SELECT 1; COMMIT" cannot escape the read-only transaction; set
	// it here so a default_query_exec_mode in the connection string
	// cannot switch it off.
	poolConfig.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeCacheStatement

	// Create pool with configured settings
	pool, err := pgxpool.NewWithConfig(context.Background(), poolConfig)
	if err != nil {
		duration := time.Since(startTime)
		LogConnection(connStr, duration, err)
		return fmt.Errorf("unable to create connection pool: %w", err)
	}

	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		duration := time.Since(startTime)
		LogConnection(connStr, duration, err)
		return fmt.Errorf("unable to ping database: %w", err)
	}

	c.connections[connStr] = &ConnectionInfo{
		ConnString:     connStr,
		Pool:           pool,
		Metadata:       make(map[string]TableInfo),
		MetadataLoaded: false,
	}

	duration := time.Since(startTime)
	LogConnection(connStr, duration, nil)

	return nil
}

// applyPoolSettings copies the configured pool size limits and idle
// timeout, where set, onto poolConfig. A nil dbConfig changes nothing.
func applyPoolSettings(poolConfig *pgxpool.Config, dbConfig *config.DatabaseConfig) error {
	if dbConfig == nil {
		return nil
	}
	// Set pool size limits with bounds checking to prevent overflow
	if dbConfig.PoolMaxConns > 0 && dbConfig.PoolMaxConns <= math.MaxInt32 {
		poolConfig.MaxConns = int32(dbConfig.PoolMaxConns) //nolint:gosec // G115: bounds checked above
	}
	if dbConfig.PoolMinConns > 0 && dbConfig.PoolMinConns <= math.MaxInt32 {
		poolConfig.MinConns = int32(dbConfig.PoolMinConns) //nolint:gosec // G115: bounds checked above
	}
	if dbConfig.PoolMaxConnIdleTime != "" {
		idleTime, err := time.ParseDuration(dbConfig.PoolMaxConnIdleTime)
		if err != nil {
			return fmt.Errorf("invalid pool_max_conn_idle_time: %w", err)
		}
		poolConfig.MaxConnIdleTime = idleTime
	}
	return nil
}

// ErrInvalidConnectionString is what ConnectTo returns when a
// connection string cannot be parsed. The underlying errors are logged
// rather than returned because their text reaches API and MCP responses
// (the MCP tool and resource providers report "Database connection
// error: %v"), and they carry what a caller must not see: pgx's
// ParseConfigError quotes the connection string with the password only
// redacted on a best-effort basis, and pgx reads the sslrootcert, sslcert
// and sslkey files whilst parsing, so its errors name those paths and
// reveal whether a file exists or can be read.
var ErrInvalidConnectionString = errors.New("invalid connection string")

// describeParseConfigError returns the text of a pgx ParseConfig error
// for the server log, with the quoted connection string replaced, so
// the log keeps the reason (including any file path) but never the
// password. The reason can repeat values from the connection string, so
// callers pass the result through strconv.Quote before logging it, where
// a newline in one could otherwise start a forged log line (gosec G706
// does not follow the taint into this function's return value).
func describeParseConfigError(err error) string {
	var pce *pgconn.ParseConfigError
	if errors.As(err, &pce) {
		redacted := *pce
		redacted.ConnString = "<connection string>"
		return redacted.Error()
	}
	return err.Error()
}

// addApplicationName adds an application_name parameter to a
// PostgreSQL connection URI unless it already carries one. The new
// parameter is appended to the raw query instead of decoding and
// re-encoding the whole query: url.Values decodes '+' as a space,
// whereas libpq and pgx read it as a literal plus, so a round trip
// would silently rewrite a value such as sslrootcert=/a+b.crt. The
// caller must not pass the error on, since url.Parse quotes its input.
func addApplicationName(connStr, appName string) (string, error) {
	u, err := url.Parse(connStr)
	if err != nil {
		return "", fmt.Errorf("invalid connection string: %w", err)
	}

	if u.Query().Has("application_name") {
		return connStr, nil
	}

	param := connstring.EncodeURIQuery(url.Values{"application_name": {appName}})
	if u.RawQuery == "" {
		u.RawQuery = param
	} else {
		u.RawQuery += "&" + param
	}

	return u.String(), nil
}

// GetDefaultConnection returns the current default connection string
func (c *Client) GetDefaultConnection() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.defaultConnStr
}

// Close closes all database connections
func (c *Client) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()

	for _, conn := range c.connections {
		if conn.Pool != nil {
			conn.Pool.Close()
		}
	}
	c.connections = make(map[string]*ConnectionInfo)
}

// LoadMetadata loads table and column metadata for the default database
func (c *Client) LoadMetadata() error {
	c.mu.RLock()
	connStr := c.defaultConnStr
	c.mu.RUnlock()

	return c.LoadMetadataFor(connStr)
}

// errClientConnectionNotFound reports that a Client holds no pool for
// the requested connection string; it deliberately does not name it.
var errClientConnectionNotFound = errors.New("connection not found")

// LoadMetadataFor loads table and column metadata for a specific connection
func (c *Client) LoadMetadataFor(connStr string) error {
	return c.LoadMetadataForContext(context.Background(), connStr)
}

// metadataLoadFailed logs a failed metadata load and returns err.
func metadataLoadFailed(connStr string, startTime time.Time, err error) error {
	LogMetadataLoad(connStr, 0, time.Since(startTime), err)
	return err
}

// vectorColumnInfo reports whether a column is a pgvector "vector" and,
// when its formatted type carries one (e.g. "vector(1536)"), its
// dimension count.
func vectorColumnInfo(typeName sql.NullString, dataType string) (isVector bool, dimensions int) {
	if !typeName.Valid || typeName.String != "vector" {
		return false, 0
	}
	if matches := reVectorDimensions.FindStringSubmatch(dataType); len(matches) > 1 {
		if dim, err := strconv.Atoi(matches[1]); err == nil {
			dimensions = dim
		}
	}
	return true, dimensions
}

// metadataQuery lists every table and view a monitored connection can see,
// one row per column, for LoadMetadataForContext. It carries
// sqlmarker.Comment so that the Top Queries panel can hide it (issue
// #960).
var metadataQuery = sqlmarker.Tag(`
		WITH table_comments AS (
			SELECT
				n.nspname AS schema_name,
				c.relname AS table_name,
				CASE c.relkind
					WHEN 'r' THEN 'TABLE'
					WHEN 'v' THEN 'VIEW'
					WHEN 'm' THEN 'MATERIALIZED VIEW'
				END AS table_type,
				obj_description(c.oid) AS table_description
			FROM pg_class c
			JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE c.relkind IN ('r', 'v', 'm')
				AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast')
			ORDER BY n.nspname, c.relname
		),
		column_info AS (
			SELECT
				n.nspname AS schema_name,
				c.relname AS table_name,
				a.attname AS column_name,
				pg_catalog.format_type(a.atttypid, a.atttypmod) AS data_type,
				CASE WHEN a.attnotnull THEN 'NO' ELSE 'YES' END AS is_nullable,
				col_description(c.oid, a.attnum) AS column_description,
				t.typname AS type_name,
				a.atttypmod AS type_modifier,
				a.attnum AS column_num,
				c.oid AS table_oid,
				a.attidentity::text AS identity_type
			FROM pg_class c
			JOIN pg_namespace n ON n.oid = c.relnamespace
			JOIN pg_attribute a ON a.attrelid = c.oid
			JOIN pg_type t ON t.oid = a.atttypid
			WHERE c.relkind IN ('r', 'v', 'm')
				AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast')
				AND a.attnum > 0
				AND NOT a.attisdropped
			ORDER BY n.nspname, c.relname, a.attnum
		),
		pk_columns AS (
			SELECT
				n.nspname AS schema_name,
				c.relname AS table_name,
				a.attname AS column_name
			FROM pg_constraint con
			JOIN pg_class c ON c.oid = con.conrelid
			JOIN pg_namespace n ON n.oid = c.relnamespace
			JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum = ANY(con.conkey)
			WHERE con.contype = 'p'
		),
		unique_columns AS (
			SELECT DISTINCT
				n.nspname AS schema_name,
				c.relname AS table_name,
				a.attname AS column_name
			FROM pg_constraint con
			JOIN pg_class c ON c.oid = con.conrelid
			JOIN pg_namespace n ON n.oid = c.relnamespace
			JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum = ANY(con.conkey)
			WHERE con.contype = 'u'
		),
		fk_columns AS (
			SELECT
				n.nspname AS schema_name,
				c.relname AS table_name,
				a.attname AS column_name,
				fn.nspname || '.' || fc.relname || '.' || fa.attname AS fk_reference
			FROM pg_constraint con
			JOIN pg_class c ON c.oid = con.conrelid
			JOIN pg_namespace n ON n.oid = c.relnamespace
			JOIN pg_class fc ON fc.oid = con.confrelid
			JOIN pg_namespace fn ON fn.oid = fc.relnamespace
			JOIN LATERAL unnest(con.conkey, con.confkey) WITH ORDINALITY AS cols(col_num, ref_num, ord) ON true
			JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum = cols.col_num
			JOIN pg_attribute fa ON fa.attrelid = fc.oid AND fa.attnum = cols.ref_num
			WHERE con.contype = 'f'
		),
		indexed_columns AS (
			SELECT DISTINCT
				n.nspname AS schema_name,
				c.relname AS table_name,
				a.attname AS column_name
			FROM pg_index i
			JOIN pg_class c ON c.oid = i.indrelid
			JOIN pg_namespace n ON n.oid = c.relnamespace
			JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum = ANY(i.indkey)
			WHERE n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast')
		),
		column_defaults AS (
			SELECT
				n.nspname AS schema_name,
				c.relname AS table_name,
				a.attname AS column_name,
				pg_get_expr(d.adbin, d.adrelid) AS default_value
			FROM pg_attrdef d
			JOIN pg_class c ON c.oid = d.adrelid
			JOIN pg_namespace n ON n.oid = c.relnamespace
			JOIN pg_attribute a ON a.attrelid = d.adrelid AND a.attnum = d.adnum
			WHERE n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast')
				AND NOT a.attisdropped
		)
		SELECT
			tc.schema_name,
			tc.table_name,
			tc.table_type,
			COALESCE(tc.table_description, '') AS table_description,
			ci.column_name,
			ci.data_type,
			ci.is_nullable,
			COALESCE(ci.column_description, '') AS column_description,
			ci.type_name,
			ci.type_modifier,
			CASE WHEN pk.column_name IS NOT NULL THEN true ELSE false END AS is_primary_key,
			CASE WHEN uq.column_name IS NOT NULL THEN true ELSE false END AS is_unique,
			COALESCE(fk.fk_reference, '') AS fk_reference,
			CASE WHEN ix.column_name IS NOT NULL THEN true ELSE false END AS is_indexed,
			COALESCE(ci.identity_type, '') AS identity_type,
			COALESCE(cd.default_value, '') AS default_value
		FROM table_comments tc
		LEFT JOIN column_info ci ON tc.schema_name = ci.schema_name AND tc.table_name = ci.table_name
		LEFT JOIN pk_columns pk ON ci.schema_name = pk.schema_name AND ci.table_name = pk.table_name AND ci.column_name = pk.column_name
		LEFT JOIN unique_columns uq ON ci.schema_name = uq.schema_name AND ci.table_name = uq.table_name AND ci.column_name = uq.column_name
		LEFT JOIN fk_columns fk ON ci.schema_name = fk.schema_name AND ci.table_name = fk.table_name AND ci.column_name = fk.column_name
		LEFT JOIN indexed_columns ix ON ci.schema_name = ix.schema_name AND ci.table_name = ix.table_name AND ci.column_name = ix.column_name
		LEFT JOIN column_defaults cd ON ci.schema_name = cd.schema_name AND ci.table_name = cd.table_name AND ci.column_name = cd.column_name
		ORDER BY tc.schema_name, tc.table_name, ci.column_name
`)

// metadataRow is one row of metadataQuery. A relation with no columns
// comes back as a single row whose column fields are NULL.
type metadataRow struct {
	schemaName, tableName, tableType, tableDesc string
	columnName, dataType, isNullable            sql.NullString
	columnDesc                                  string
	typeName                                    sql.NullString
	typeModifier                                sql.NullInt32
	isPrimaryKey, isUnique, isIndexed           bool
	fkReference, identityType, defaultValue     string
}

// addMetadataRow records r in metadata, creating the relation's entry if
// needed, and reports whether r carried a column.
func addMetadataRow(metadata map[string]TableInfo, r metadataRow) bool {
	key := r.schemaName + "." + r.tableName
	table, exists := metadata[key]
	if !exists {
		table = TableInfo{
			SchemaName:  r.schemaName,
			TableName:   r.tableName,
			TableType:   r.tableType,
			Description: r.tableDesc,
			Columns:     []ColumnInfo{},
		}
	}

	added := r.columnName.Valid && r.columnName.String != ""
	if added {
		isVector, dimensions := vectorColumnInfo(r.typeName, r.dataType.String)
		table.Columns = append(table.Columns, ColumnInfo{
			ColumnName:       r.columnName.String,
			DataType:         r.dataType.String,
			IsNullable:       r.isNullable.String,
			Description:      r.columnDesc,
			IsPrimaryKey:     r.isPrimaryKey,
			IsUnique:         r.isUnique,
			ForeignKeyRef:    r.fkReference,
			IsIndexed:        r.isIndexed,
			IsIdentity:       r.identityType,
			DefaultValue:     r.defaultValue,
			IsVectorColumn:   isVector,
			VectorDimensions: dimensions,
		})
	}

	metadata[key] = table
	return added
}

// LoadMetadataForContext loads table and column metadata for a specific
// connection under ctx, so that a caller can bound how long a monitored
// server may take to answer.
func (c *Client) LoadMetadataForContext(ctx context.Context, connStr string) error {
	startTime := time.Now()

	c.mu.RLock()
	conn, exists := c.connections[connStr]
	c.mu.RUnlock()

	if !exists {
		// The connection string carries the password, so it must not
		// appear in an error that can reach a caller or a log.
		return errClientConnectionNotFound
	}

	rows, err := conn.Pool.Query(ctx, metadataQuery)
	if err != nil {
		return metadataLoadFailed(connStr, startTime, fmt.Errorf("failed to query metadata: %w", err))
	}
	defer rows.Close()

	newMetadata := make(map[string]TableInfo)
	schemaSet := make(map[string]bool)
	columnCount := 0

	for rows.Next() {
		var r metadataRow
		err := rows.Scan(&r.schemaName, &r.tableName, &r.tableType, &r.tableDesc, &r.columnName, &r.dataType, &r.isNullable, &r.columnDesc, &r.typeName, &r.typeModifier, &r.isPrimaryKey, &r.isUnique, &r.fkReference, &r.isIndexed, &r.identityType, &r.defaultValue)
		if err != nil {
			return metadataLoadFailed(connStr, startTime, fmt.Errorf("failed to scan row: %w", err))
		}

		schemaSet[r.schemaName] = true
		if addMetadataRow(newMetadata, r) {
			columnCount++
		}
	}

	if err := rows.Err(); err != nil {
		return metadataLoadFailed(connStr, startTime, err)
	}

	// Update metadata atomically
	c.mu.Lock()
	conn.Metadata = newMetadata
	conn.MetadataLoaded = true
	c.mu.Unlock()

	duration := time.Since(startTime)
	LogMetadataLoad(connStr, len(newMetadata), duration, nil)

	// Log detailed metadata info if debug logging is enabled
	if GetLogLevel() >= LogLevelDebug {
		LogMetadataDetails(connStr, len(schemaSet), len(newMetadata), columnCount)
	}

	return nil
}

// GetMetadata returns a copy of the metadata map for the default connection
func (c *Client) GetMetadata() map[string]TableInfo {
	c.mu.RLock()
	connStr := c.defaultConnStr
	c.mu.RUnlock()

	return c.GetMetadataFor(connStr)
}

// GetMetadataFor returns a copy of the metadata map for a specific connection
func (c *Client) GetMetadataFor(connStr string) map[string]TableInfo {
	c.mu.RLock()
	defer c.mu.RUnlock()

	conn, exists := c.connections[connStr]
	if !exists {
		return make(map[string]TableInfo)
	}

	result := make(map[string]TableInfo, len(conn.Metadata))
	for k, v := range conn.Metadata {
		result[k] = v
	}
	return result
}

// IsMetadataLoaded returns whether metadata has been loaded for the default connection
func (c *Client) IsMetadataLoaded() bool {
	c.mu.RLock()
	connStr := c.defaultConnStr
	c.mu.RUnlock()

	return c.IsMetadataLoadedFor(connStr)
}

// IsMetadataLoadedFor returns whether metadata has been loaded for a specific connection
func (c *Client) IsMetadataLoadedFor(connStr string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()

	conn, exists := c.connections[connStr]
	if !exists {
		return false
	}
	return conn.MetadataLoaded
}

// GetPool returns the connection pool for the default connection
func (c *Client) GetPool() *pgxpool.Pool {
	c.mu.RLock()
	connStr := c.defaultConnStr
	c.mu.RUnlock()

	return c.GetPoolFor(connStr)
}

// GetPoolFor returns the connection pool for a specific connection
func (c *Client) GetPoolFor(connStr string) *pgxpool.Pool {
	c.mu.RLock()
	defer c.mu.RUnlock()

	conn, exists := c.connections[connStr]
	if !exists {
		return nil
	}
	return conn.Pool
}

// GetConnectionInfo returns information about a specific connection
func (c *Client) GetConnectionInfo(connStr string) (*ConnectionInfo, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	conn, exists := c.connections[connStr]
	return conn, exists
}

// ListConnections returns a list of all connection strings
func (c *Client) ListConnections() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()

	var result []string
	for connStr := range c.connections {
		result = append(result, connStr)
	}
	return result
}
