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
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/pgedge/ai-workbench/pkg/sqlmarker"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgedge/ai-workbench/pkg/connstring"
	"github.com/pgedge/ai-workbench/pkg/crypto"
	"github.com/pgedge/ai-workbench/pkg/hostvalidation"
	"github.com/pgedge/ai-workbench/pkg/logger"
	"github.com/pgedge/ai-workbench/pkg/sslpaths"
)

// MonitoredConnectionPoolManager manages connection pools for monitored databases
type MonitoredConnectionPoolManager struct {
	pools           map[int]*pgxpool.Pool
	semaphores      map[int]chan struct{} // Per-connection semaphores for limiting concurrent connections
	versions        map[int]int           // Per-connection PostgreSQL major version cache
	poolHashes      map[int]string        // Pool key -> hash of connection params used to create pool
	poolUpdatedAt   map[int]time.Time     // Connection ID -> updated_at when pool was created
	poolKeyToConnID map[int]int           // Pool key -> connection ID (for reverse lookup)
	connLocks       map[int]*sync.Mutex   // Connection ID -> lock guarding pool creation, acquisition and eviction
	maxConnections  int                   // Maximum concurrent connections per monitored server
	maxIdleSeconds  int                   // Maximum idle time (seconds) before closing idle connections
	sslCertDir      string                // Directory stored SSL file paths must resolve inside; guarded by mu
	mu              sync.RWMutex
}

// NewMonitoredConnectionPoolManager creates a new pool manager
func NewMonitoredConnectionPoolManager(maxConnectionsPerServer int, maxIdleSeconds int) *MonitoredConnectionPoolManager {
	return &MonitoredConnectionPoolManager{
		pools:           make(map[int]*pgxpool.Pool),
		semaphores:      make(map[int]chan struct{}),
		versions:        make(map[int]int),
		poolHashes:      make(map[int]string),
		poolUpdatedAt:   make(map[int]time.Time),
		poolKeyToConnID: make(map[int]int),
		connLocks:       make(map[int]*sync.Mutex),
		maxConnections:  maxConnectionsPerServer,
		maxIdleSeconds:  maxIdleSeconds,
	}
}

// SetSSLCertDir sets the directory that a monitored connection's
// sslcert, sslkey and sslrootcert files must live in
// (connection_security.ssl_cert_dir). With none set, a connection that
// names any SSL file other than sslrootcert=system is refused.
func (m *MonitoredConnectionPoolManager) SetSSLCertDir(dir string) {
	m.mu.Lock()
	m.sslCertDir = dir
	m.mu.Unlock()
}

// SSLCertDir returns the directory set by SetSSLCertDir.
func (m *MonitoredConnectionPoolManager) SSLCertDir() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.sslCertDir
}

// DetectAndCacheVersion detects the PostgreSQL major version and caches it
// Returns the major version number (e.g., 14, 15, 16, 17, 18)
func (m *MonitoredConnectionPoolManager) DetectAndCacheVersion(ctx context.Context, connectionID int, conn *pgxpool.Conn) (int, error) {
	// Check if we already have the version cached
	m.mu.RLock()
	version, exists := m.versions[connectionID]
	m.mu.RUnlock()

	if exists && version > 0 {
		return version, nil
	}

	// Query the server version
	var serverVersion int
	err := conn.QueryRow(ctx, sqlmarker.Tag("SELECT current_setting('server_version_num')::int / 10000")).Scan(&serverVersion)
	if err != nil {
		return 0, fmt.Errorf("failed to detect PostgreSQL version: %w", err)
	}

	// Cache the version
	m.mu.Lock()
	m.versions[connectionID] = serverVersion
	m.mu.Unlock()

	logger.Debugf("Detected PostgreSQL version %d for connection %d", serverVersion, connectionID)
	return serverVersion, nil
}

// SetMaxConnections updates the maximum concurrent connections per server.
// Only the stored maxConnections value is updated; existing semaphore
// channels are left intact to avoid orphaning goroutines blocked on them.
// New semaphores created by getSemaphore will use the updated size.
func (m *MonitoredConnectionPoolManager) SetMaxConnections(n int) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if n == m.maxConnections {
		return
	}

	logger.Infof("Updating max connections per server from %d to %d (existing semaphores unchanged)", m.maxConnections, n)
	m.maxConnections = n
}

// getSemaphore gets or creates a semaphore for a connection ID
func (m *MonitoredConnectionPoolManager) getSemaphore(connectionID int) chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()

	sem, exists := m.semaphores[connectionID]
	if !exists {
		// Create a buffered channel as a semaphore with maxConnections slots
		sem = make(chan struct{}, m.maxConnections)
		m.semaphores[connectionID] = sem
		logger.Infof("Created semaphore for connection %d with %d slots", connectionID, m.maxConnections)
	}
	return sem
}

// acquireSlot acquires a slot from the semaphore, blocking if all slots are in use
func (m *MonitoredConnectionPoolManager) acquireSlot(ctx context.Context, connectionID int) error {
	sem := m.getSemaphore(connectionID)
	select {
	case sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// releaseSlot releases a slot back to the semaphore
func (m *MonitoredConnectionPoolManager) releaseSlot(connectionID int) {
	m.mu.RLock()
	sem, exists := m.semaphores[connectionID]
	m.mu.RUnlock()

	if exists {
		<-sem
	}
}

// openConnections returns how many connections the manager's pools
// currently hold open, idle or in use, for a monitored connection.
//
// It holds the connection's lock whilst summing the pools, because the
// sum is read one pool at a time: without the lock, a concurrent
// acquireWithinCap could close an idle connection in a pool already
// counted and then start opening one in a pool not yet counted, so the
// total would include both although they were never open together
// (issue #628). Under the lock no acquisition can evict a connection or
// start opening one, and returning a connection only moves it from in
// use to idle.
func (m *MonitoredConnectionPoolManager) openConnections(connectionID int) int {
	lock := m.connLock(connectionID)
	lock.Lock()
	defer lock.Unlock()

	m.mu.RLock()
	defer m.mu.RUnlock()
	total := 0
	for poolKey, pool := range m.pools {
		if m.poolKeyToConnID[poolKey] == connectionID {
			total += int(pool.Stat().TotalConns())
		}
	}
	return total
}

// ErrNoConnectionSlot is wrapped by the error GetConnection and
// GetConnectionForDatabase return when the context ends whilst they wait
// for one of the connection's pool.max_connections_per_server slots.
// Every slot is then held by another probe on a server the collector has
// already reached, so the failure says nothing about whether that server
// can be reached and must not be recorded as a connection failure.
var ErrNoConnectionSlot = errors.New("no connection slot became free")

// GetConnection retrieves a connection for a monitored database
func (m *MonitoredConnectionPoolManager) GetConnection(ctx context.Context, conn MonitoredConnection, serverSecret string) (*pgxpool.Conn, error) {
	return m.GetConnectionForDatabase(ctx, conn, "", serverSecret)
}

// GetConnectionForDatabase retrieves a connection for a specific database on a monitored server
// If databaseName is empty, uses the database name from the monitored connection
func (m *MonitoredConnectionPoolManager) GetConnectionForDatabase(ctx context.Context, conn MonitoredConnection, databaseName string, serverSecret string) (*pgxpool.Conn, error) {
	// Acquire a slot from the semaphore (blocks if all slots are in use)
	if err := m.acquireSlot(ctx, conn.ID); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNoConnectionSlot, err)
	}

	pgxConn, pending, err := m.acquireWithinCap(ctx, conn, databaseName, serverSecret)
	if err != nil {
		if pending != nil {
			go m.releaseSlotAfterConstruction(conn.ID, pending)
		} else {
			m.releaseSlot(conn.ID)
		}
		return nil, err
	}
	return pgxConn, nil
}

// constructionPollInterval is how often releaseSlotAfterConstruction
// checks whether a pool has finished opening a connection.
const constructionPollInterval = 50 * time.Millisecond

// releaseSlotAfterConstruction releases a semaphore slot once the pool
// has no connection left under construction. When the caller's context
// ends whilst pgxpool is opening a connection, Acquire returns at once
// but the pool finishes opening the connection in the background and
// keeps it as idle, so the slot stays held until then; releasing it
// straight away would let another acquisition open a connection on top
// of the one still being opened, exceeding the cap. The wait is bounded
// by the connect_timeout the connection parameters set, and by the pool
// being closed, which cancels any construction in progress.
func (m *MonitoredConnectionPoolManager) releaseSlotAfterConstruction(connectionID int, pool *pgxpool.Pool) {
	for pool.Stat().ConstructingConns() > 0 {
		time.Sleep(constructionPollInterval)
	}
	m.releaseSlot(connectionID)
}

// monitoredPoolKey returns the key of the pool for one database on a
// monitored connection. Server-level pools use the positive conn.ID.
// Database-specific pools use a deterministic negative key derived from
// conn.ID and databaseName to avoid collisions with server-level keys.
func monitoredPoolKey(connectionID int, databaseName string) int {
	if databaseName == "" {
		return connectionID
	}
	h := fnv.New32a()
	fmt.Fprintf(h, "%d:%s", connectionID, databaseName)
	return -int(h.Sum32())
}

// connLock gets or creates the mutex that guards pool creation,
// connection acquisition and idle eviction for one monitored connection.
func (m *MonitoredConnectionPoolManager) connLock(connectionID int) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()

	lock, exists := m.connLocks[connectionID]
	if !exists {
		lock = &sync.Mutex{}
		m.connLocks[connectionID] = lock
	}
	return lock
}

// acquireWithinCap returns a connection to one database on a monitored
// server, opening the pool for that database if necessary, without
// letting the connections open to the server exceed its semaphore's
// capacity (pool.max_connections_per_server). The caller must already
// hold a semaphore slot for the connection.
//
// A database-scoped probe visits every database through its own pool,
// and each pool keeps its connections open once they are returned, so
// counting only the connections in use would let a server with many
// databases accumulate an idle connection per database however low the
// cap is set (issue #539). When the target pool has no idle connection
// to hand out, and so would have to open one, idle connections held by
// the connection's other pools are closed first to make room.
//
// Everything here runs under the connection's own lock: without it, a
// concurrent acquisition could take the idle connection this one had
// counted on, or two acquisitions could each decide there was room for
// one more connection.
//
// On failure, the returned pool is non-nil when that pool is still
// opening a connection for the failed acquisition, in which case the
// caller must keep its semaphore slot until the construction finishes.
func (m *MonitoredConnectionPoolManager) acquireWithinCap(ctx context.Context, conn MonitoredConnection, databaseName string, serverSecret string) (*pgxpool.Conn, *pgxpool.Pool, error) {
	lock := m.connLock(conn.ID)
	lock.Lock()
	defer lock.Unlock()

	poolKey := monitoredPoolKey(conn.ID, databaseName)

	m.mu.RLock()
	pool, exists := m.pools[poolKey]
	m.mu.RUnlock()

	if !exists || pool.Stat().IdleConns() == 0 {
		m.evictIdleConnections(ctx, conn.ID, poolKey)
	}

	if !exists {
		var err error
		pool, err = m.createPool(ctx, conn, databaseName, serverSecret, poolKey)
		if err != nil {
			return nil, nil, err
		}
	}

	pgxConn, err := pool.Acquire(ctx)
	if err != nil {
		if ctx.Err() != nil && pool.Stat().ConstructingConns() > 0 {
			return nil, pool, err
		}
		return nil, nil, err
	}
	return pgxConn, nil, nil
}

// createPool opens a new pool for one database on a monitored
// connection and records it in the manager's maps. The caller must hold
// the connection's lock, which is what guarantees that no other pool can
// be created for the same key in the meantime.
func (m *MonitoredConnectionPoolManager) createPool(ctx context.Context, conn MonitoredConnection, databaseName string, serverSecret string, poolKey int) (*pgxpool.Pool, error) {
	params, err := buildMonitoredConnectionParams(conn, databaseName, serverSecret, m.SSLCertDir())
	if err != nil {
		return nil, fmt.Errorf("failed to build connection string: %w", err)
	}

	// Record the hash of the connection's own parameters, as
	// InvalidateChangedPools computes it, rather than of this pool's
	// database-specific ones.
	identity := maps.Clone(params)
	identity["dbname"] = conn.DatabaseName
	paramsHash := hashConnectionParams(identity)

	newPool, err := createMonitoredPool(ctx, connstring.Build(params), m.maxConnections, m.maxIdleSeconds)
	if err != nil {
		return nil, fmt.Errorf("failed to create connection pool for monitored connection %d: %w", conn.ID, err)
	}

	m.mu.Lock()
	m.pools[poolKey] = newPool
	m.poolHashes[poolKey] = paramsHash
	m.poolKeyToConnID[poolKey] = conn.ID
	m.poolUpdatedAt[conn.ID] = conn.UpdatedAt
	m.mu.Unlock()

	dbInfo := conn.Name
	if databaseName != "" {
		dbInfo = fmt.Sprintf("%s/%s", conn.Name, databaseName)
	}
	logger.Infof("Created connection pool for monitored connection %d (%s)", conn.ID, dbInfo)

	return newPool, nil
}

// evictIdleConnections closes idle connections held by a monitored
// connection's pools, other than the pool identified by exceptKey, until
// opening one more connection would keep the total within the
// connection's semaphore capacity. The caller must hold the connection's
// lock and a semaphore slot.
//
// Every connection in use belongs to a goroutine holding a semaphore
// slot, including one borrowed from a pool that has since been closed
// and removed from the map, as does one a pool is still opening for an
// acquisition whose context ended (see releaseSlotAfterConstruction),
// so the connections open to the server number at most the idle ones
// plus the slots held by other goroutines. Opening one more therefore
// stays within the cap when the idle count is no greater than the free
// slots.
func (m *MonitoredConnectionPoolManager) evictIdleConnections(ctx context.Context, connectionID int, exceptKey int) {
	m.mu.RLock()
	sem := m.semaphores[connectionID]
	var others []*pgxpool.Pool
	idle := 0
	for poolKey, pool := range m.pools {
		if m.poolKeyToConnID[poolKey] != connectionID {
			continue
		}
		idle += int(pool.Stat().IdleConns())
		if poolKey != exceptKey {
			others = append(others, pool)
		}
	}
	m.mu.RUnlock()

	if sem == nil {
		return
	}
	excess := idle - (cap(sem) - len(sem))

	for _, pool := range others {
		if excess <= 0 {
			return
		}
		for _, c := range pool.AcquireAllIdle(ctx) {
			if excess <= 0 {
				c.Release()
				continue
			}
			closeHijacked(c.Hijack())
			excess--
		}
	}
}

// closeHijacked closes a connection taken out of its pool with Hijack.
// The bounded context stops an unresponsive server from holding the
// connection's lock, and with it every probe on that server, whilst the
// termination message is sent.
func closeHijacked(c *pgx.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Close(ctx); err != nil {
		logger.Debugf("Error closing idle monitored connection: %v", err)
	}
}

// ReturnConnection returns a connection to the pool and releases the semaphore slot
func (m *MonitoredConnectionPoolManager) ReturnConnection(connectionID int, conn *pgxpool.Conn) {
	// Simply release the connection back to its pool
	conn.Release()
	// Release the semaphore slot
	m.releaseSlot(connectionID)
}

// RemovePool removes a pool for a monitored connection
func (m *MonitoredConnectionPoolManager) RemovePool(connectionID int) error {
	m.mu.Lock()

	pool, exists := m.pools[connectionID]
	if !exists {
		m.mu.Unlock()
		return nil // Already removed
	}

	delete(m.pools, connectionID)
	delete(m.poolHashes, connectionID)
	delete(m.poolKeyToConnID, connectionID)
	delete(m.poolUpdatedAt, connectionID)

	m.mu.Unlock()

	// Close pool outside the lock to avoid deadlock with borrowed connections
	pool.Close()
	logger.Infof("Removed connection pool for monitored connection %d", connectionID)

	return nil
}

// CheckConnectionUpdated checks if the connection's updated_at timestamp has
// changed since the pool was created. If so, it closes and removes all pools
// for that connection and returns true. This allows credential or parameter
// changes to take effect within one probe cycle.
func (m *MonitoredConnectionPoolManager) CheckConnectionUpdated(connectionID int, updatedAt time.Time) bool {
	m.mu.Lock()

	stored, exists := m.poolUpdatedAt[connectionID]
	if !exists || stored.Equal(updatedAt) {
		m.mu.Unlock()
		return false
	}

	// Connection was updated, collect pools to close and remove map entries
	var poolsToClose []*pgxpool.Pool
	for poolKey := range m.pools {
		connID := m.poolKeyToConnID[poolKey]
		if connID == connectionID {
			poolsToClose = append(poolsToClose, m.pools[poolKey])
			delete(m.pools, poolKey)
			delete(m.poolHashes, poolKey)
			delete(m.poolKeyToConnID, poolKey)
		}
	}
	delete(m.poolUpdatedAt, connectionID)
	delete(m.versions, connectionID)

	m.mu.Unlock()

	// Close pools outside the lock to avoid deadlock with borrowed connections
	for _, pool := range poolsToClose {
		pool.Close()
	}

	return true
}

// SyncPools synchronizes the pools with the current list of monitored connections
// Closes and removes pools for connections that are no longer monitored
func (m *MonitoredConnectionPoolManager) SyncPools(activeConnectionIDs []int) {
	m.mu.Lock()

	// Build a set of active connection IDs for fast lookup
	activeSet := make(map[int]bool)
	for _, id := range activeConnectionIDs {
		activeSet[id] = true
	}

	// Find pools for connections that are no longer monitored
	var toRemove []int
	for poolKey := range m.pools {
		connID := m.poolKeyToConnID[poolKey]
		if !activeSet[connID] {
			toRemove = append(toRemove, poolKey)
		}
	}

	// Collect pools to close and remove map entries while holding the lock
	type removedPool struct {
		pool   *pgxpool.Pool
		connID int
	}
	var poolsToClose []removedPool
	for _, poolKey := range toRemove {
		pool := m.pools[poolKey]
		connID := m.poolKeyToConnID[poolKey]
		poolsToClose = append(poolsToClose, removedPool{pool: pool, connID: connID})
		delete(m.pools, poolKey)
		delete(m.poolHashes, poolKey)
		delete(m.poolKeyToConnID, poolKey)

		// The semaphore and lock are kept even once the connection has no
		// pools left: a probe may still hold a slot and a connection from
		// a pool just removed, and a replacement semaphore or lock would
		// let a later acquisition open connections beyond the cap
		// alongside it. Each is a few bytes per connection ID.
		hasOtherPools := false
		for pk := range m.pools {
			if m.poolKeyToConnID[pk] == connID {
				hasOtherPools = true
				break
			}
		}
		if !hasOtherPools {
			delete(m.poolUpdatedAt, connID)
		}
	}

	m.mu.Unlock()

	// Close pools outside the lock to avoid deadlock with borrowed connections
	for _, rp := range poolsToClose {
		rp.pool.Close()
		logger.Infof("Removed connection pool for connection %d (no longer monitored)", rp.connID)
	}
}

// monitoredConnectionHash returns a hash of the parameters a monitored
// connection's pools are built from. Every pool derived from the
// connection, whichever database it serves, records this same hash, so a
// per-database pool is not mistaken for a changed one merely because its
// dbname differs from the connection's default. The parameter map is
// hashed directly, in sorted key order, so the hash depends only on the
// parameters and not on how connstring.Build formats or escapes them.
func monitoredConnectionHash(conn MonitoredConnection, serverSecret string, sslCertDir string) (string, error) {
	params, err := buildMonitoredConnectionParams(conn, "", serverSecret, sslCertDir)
	if err != nil {
		return "", err
	}
	return hashConnectionParams(params), nil
}

// hashConnectionParams returns a hex-encoded SHA-256 hash of a set of
// libpq parameters that does not depend on map iteration order.
func hashConnectionParams(params map[string]string) string {
	keys := make([]string, 0, len(params))
	for key := range params {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	h := sha256.New()
	for _, key := range keys {
		// NUL cannot appear in a libpq parameter, so it separates
		// fields unambiguously.
		fmt.Fprintf(h, "%s\x00%s\x00", key, params[key])
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

// InvalidateChangedPools compares current connection parameters against the
// hashes stored when each pool was created. If a connection's parameters have
// changed (e.g. password rotation), every pool derived from that connection is
// closed so the next GetConnection call creates a fresh pool.
func (m *MonitoredConnectionPoolManager) InvalidateChangedPools(connections []MonitoredConnection, serverSecret string) {
	// Build a map of connection ID -> current connection string hash
	currentHashes := make(map[int]string)
	sslCertDir := m.SSLCertDir()
	for _, conn := range connections {
		paramsHash, err := monitoredConnectionHash(conn, serverSecret, sslCertDir)
		if err != nil {
			logger.Errorf("Failed to build connection string for pool invalidation check on connection %d: %v", conn.ID, err)
			continue
		}
		currentHashes[conn.ID] = paramsHash
	}

	m.mu.Lock()

	// Identify pool keys whose connection parameters have changed
	var toRemove []int
	for poolKey, storedHash := range m.poolHashes {
		connID := m.poolKeyToConnID[poolKey]

		currentHash, exists := currentHashes[connID]
		if !exists {
			// Connection no longer active; SyncPools handles removal
			continue
		}

		if currentHash != storedHash {
			toRemove = append(toRemove, poolKey)
		}
	}

	// Collect pools to close and remove map entries while holding the lock
	type removedPool struct {
		pool    *pgxpool.Pool
		poolKey int
		connID  int
	}
	var poolsToClose []removedPool
	for _, poolKey := range toRemove {
		connID := m.poolKeyToConnID[poolKey]

		pool := m.pools[poolKey]
		if pool != nil {
			poolsToClose = append(poolsToClose, removedPool{pool: pool, poolKey: poolKey, connID: connID})
		}
		delete(m.pools, poolKey)
		delete(m.poolHashes, poolKey)
		delete(m.poolKeyToConnID, poolKey)

		// Also clear the cached version for this connection
		delete(m.versions, connID)
	}

	m.mu.Unlock()

	// Close pools outside the lock to avoid deadlock with borrowed connections
	for _, rp := range poolsToClose {
		rp.pool.Close()
		logger.Infof("Invalidated connection pool (key %d) for connection %d due to changed connection parameters", rp.poolKey, rp.connID)
	}
}

// Close closes all pools
func (m *MonitoredConnectionPoolManager) Close() error {
	m.mu.Lock()

	poolCount := len(m.pools)
	if poolCount == 0 {
		m.mu.Unlock()
		logger.Info("No monitored connection pools to close")
		return nil
	}

	logger.Infof("Closing %d monitored connection pool(s)...", poolCount)

	// Collect pools to close
	poolsToClose := make(map[int]*pgxpool.Pool, poolCount)
	for id, pool := range m.pools {
		poolsToClose[id] = pool
	}
	m.pools = make(map[int]*pgxpool.Pool)

	m.mu.Unlock()

	// Close pools outside the lock to avoid deadlock with borrowed connections
	for id, pool := range poolsToClose {
		pool.Close()
		logger.Infof("Closed pool for connection %d", id)
	}

	logger.Infof("Closed %d monitored connection pool(s)", poolCount)

	return nil
}

// ErrInvalidMonitoredConnString is what createMonitoredPool returns when
// pgx cannot parse a monitored connection's connection string. The pgx
// error is logged instead of returned because the scheduler stores the
// error text in the connection's connection_error column, which the
// server's API shows to users, and that text carries what they must not
// see: pgx's ParseConfigError quotes the connection string with the
// password only redacted on a best-effort basis, and pgx reads the
// sslrootcert, sslcert and sslkey files whilst parsing, so its errors
// name those paths and reveal whether a file exists or can be read.
var ErrInvalidMonitoredConnString = errors.New("invalid connection parameters")

// describeParseConfigError returns the text of a pgx ParseConfig error
// for the collector log, with the quoted connection string replaced, so
// the log keeps the reason (including any file path) but not the
// password.
func describeParseConfigError(err error) string {
	var pce *pgconn.ParseConfigError
	if errors.As(err, &pce) {
		redacted := *pce
		redacted.ConnString = "<connection string>"
		return redacted.Error()
	}
	return err.Error()
}

// parseMonitoredConnString parses a monitored connection string into a
// pool configuration, refusing any key the builder does not emit before
// pgx acts on it. pgx honors servicefile and service (whose entries
// supply host, port and sslmode wherever the string omits them), so a
// key slipped in by an escaping bug or a future caller must not get
// that far. passfile is allowed because the builder always names an
// empty one (connstring.EmptyPassfile). pgxpool (v5.12.0) has no
// ParseConfigWithOptions, so pgconn checks the keys first, which it does
// before touching the filesystem; every key pgx or pgxpool handle beyond
// pgconn's is outside the allow-list, so the second parse fails only
// where the first does.
func parseMonitoredConnString(connStr string) (*pgxpool.Config, error) {
	if _, err := pgconn.ParseConfigWithOptions(connStr, pgconn.ParseConfigOptions{
		ConnStringAllowedKeys: monitoredConnStringKeys,
	}); err != nil {
		return nil, err
	}
	return pgxpool.ParseConfig(connStr)
}

// monitoredPoolConfig parses a monitored connection string into the
// pool configuration createMonitoredPool opens, with the pool limits,
// the hostaddr handling and the dial guard applied.
func monitoredPoolConfig(connStr string, maxConns int, maxIdleSeconds int) (*pgxpool.Config, error) {
	config, err := parseMonitoredConnString(connStr)
	if err != nil {
		logger.Errorf("Failed to parse monitored connection string: %s", describeParseConfigError(err))
		return nil, ErrInvalidMonitoredConnString
	}

	// Set MaxConns to match the per-server connection limit
	if maxConns > math.MaxInt32 {
		maxConns = math.MaxInt32
	}
	config.MaxConns = int32(maxConns) // #nosec G115 - bounds checked above
	config.MinConns = 0               // Start with no connections

	// pgx has no hostaddr keyword and would send one to the server as a
	// startup parameter. Take it out and dial that address for the host
	// instead, so that sslmode=verify-full still checks the certificate
	// against the host name (pgx's TLS ServerName) rather than the IP.
	if lookup, ok, err := hostvalidation.TakeHostAddr(config.ConnConfig.RuntimeParams); ok {
		if err != nil {
			logger.Errorf("Monitored connection string carries a hostaddr that is not an IP address")
			return nil, ErrInvalidMonitoredConnString
		}
		config.ConnConfig.LookupFunc = lookup
	}

	// Check the addresses pgx actually dials, not only the host name the
	// server checked when the connection was saved: the name can resolve
	// to something else by the time the collector connects (DNS
	// rebinding). The collector has none of the server's
	// connection_security policy, so it refuses only the ranges no
	// monitored server can legitimately be in (unspecified, link-local
	// and cloud metadata addresses), leaving private and loopback
	// targets, which collectors routinely monitor, to the server's
	// save-time check.
	config.ConnConfig.LookupFunc = firstAddressOnly(hostvalidation.GuardedLookup(
		hostvalidation.CheckAlwaysBlocked, config.ConnConfig.LookupFunc))

	// pgx looks the host up once for each of its attempts, and
	// sslmode=prefer (what an unset sslmode becomes) makes two: TLS,
	// then plain text. A name whose records rotate could give the two
	// attempts different addresses, and pgx starts connect_timeout
	// afresh when the address changes, so give every connect its own
	// lookup that resolves each host name once (see resolveOnce).
	// pgx also runs the lookup before connect_timeout starts, so bound
	// it separately (see lookupWithin). pgxpool hands BeforeConnect a
	// copy of the config for that connect alone, so wrapping its
	// LookupFunc leaves the pool's own untouched.
	config.BeforeConnect = func(_ context.Context, connConfig *pgx.ConnConfig) error {
		connConfig.LookupFunc = resolveOnce(lookupWithin(MonitoredLookupTimeout, connConfig.LookupFunc))
		return nil
	}

	// Set max connection lifetime (use maxIdleSeconds as max conn lifetime)
	// pgxpool will close connections that have been idle for this duration
	if maxIdleSeconds > 0 {
		config.MaxConnIdleTime = time.Duration(maxIdleSeconds) * time.Second
	}
	return config, nil
}

// firstAddressOnly returns a lookup that keeps only the first address
// lookup returns. pgx (v5.12.0) gives every resolved address its own
// connect_timeout, so a name with several addresses could take a
// multiple of MonitoredConnectTimeout to fail, and how long it took
// would tell a refused address from a filtered one however the
// scheduler holds the stored error (see MonitoredConnectTimeout).
// Trying one address bounds every connect failure by that timeout;
// the cost is that a name whose first address does not answer is not
// retried at the next, so a server with several addresses should be
// saved with hostaddr set to the one to use.
func firstAddressOnly(lookup pgconn.LookupFunc) pgconn.LookupFunc {
	return func(ctx context.Context, host string) ([]string, error) {
		addrs, err := lookup(ctx, host)
		if err != nil {
			return nil, err
		}
		if len(addrs) > 1 {
			addrs = addrs[:1]
		}
		return addrs, nil
	}
}

// resolveOnce returns a lookup that calls lookup once for each host
// name and repeats that answer, or error, for every later call with the
// same name. pgx (v5.12.0) calls LookupFunc once for the primary config
// and once for each fallback, and starts a new connect_timeout whenever
// the next attempt's address differs from the last one, so if the name's
// records rotate between those calls, a sslmode=prefer connect to a
// filtered address would take twice MonitoredConnectTimeout to fail
// whilst a refused one fails at once, telling the two apart however the
// scheduler holds the stored error. Repeating the first answer keeps
// every attempt of one connect on the same address under one timeout.
// The result is meant to serve a single connect: monitoredPoolConfig
// installs a fresh one from BeforeConnect, so each new connection
// resolves the name again.
func resolveOnce(lookup pgconn.LookupFunc) pgconn.LookupFunc {
	type answer struct {
		addrs []string
		err   error
	}
	var mu sync.Mutex
	answers := make(map[string]answer)
	return func(ctx context.Context, host string) ([]string, error) {
		mu.Lock()
		defer mu.Unlock()
		if a, ok := answers[host]; ok {
			return slices.Clone(a.addrs), a.err
		}
		addrs, err := lookup(ctx, host)
		answers[host] = answer{addrs: slices.Clone(addrs), err: err}
		return addrs, err
	}
}

// lookupWithin returns a lookup that gives up after timeout, returning
// an error wrapping context.DeadlineExceeded. pgx (v5.12.0) resolves the
// host name on the caller's context before its connect_timeout starts,
// so without this a name whose DNS answers slowly would add its delay
// to a filtered port's connect_timeout but not to a refused port's
// immediate failure, which the scheduler's fixed hold would then not
// hide (see MonitoredLookupTimeout). The lookup runs in its own
// goroutine, so the bound holds even for a resolver that ignores the
// context; such a lookup's late answer is discarded.
func lookupWithin(timeout time.Duration, lookup pgconn.LookupFunc) pgconn.LookupFunc {
	type answer struct {
		addrs []string
		err   error
	}
	return func(ctx context.Context, host string) ([]string, error) {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		done := make(chan answer, 1)
		go func() {
			addrs, err := lookup(ctx, host)
			done <- answer{addrs: addrs, err: err}
		}()
		select {
		case a := <-done:
			return a.addrs, a.err
		case <-ctx.Done():
			return nil, fmt.Errorf("lookup %s: %w", host, ctx.Err())
		}
	}
}

// createMonitoredPool creates a pgxpool.Pool for a monitored connection
func createMonitoredPool(ctx context.Context, connStr string, maxConns int, maxIdleSeconds int) (*pgxpool.Pool, error) {
	config, err := monitoredPoolConfig(connStr, maxConns, maxIdleSeconds)
	if err != nil {
		return nil, err
	}

	// Create the pool
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("failed to create pool: %w", err)
	}

	// Test the pool: Ping acquires a connection, pings it and releases it.
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("failed to ping: %w", err)
	}

	return pool, nil
}

// buildMonitoredConnectionStringForDatabase builds a connection string for a monitored connection
// with an optional database name override
func buildMonitoredConnectionStringForDatabase(conn MonitoredConnection, databaseName string, serverSecret string, sslCertDir string) (string, error) {
	params, err := buildMonitoredConnectionParams(conn, databaseName, serverSecret, sslCertDir)
	if err != nil {
		return "", err
	}
	return connstring.Build(params), nil
}

// monitoredConnStringKeys lists every libpq key that
// buildMonitoredConnectionParams and addMonitoredSSLParams can emit, and
// is the allow-list parseMonitoredConnString checks monitored connection
// strings with. A key added to either builder must be added here too;
// TestMonitoredConnStringKeysMatchBuilder fails until it is.
var monitoredConnStringKeys = []string{
	"host",
	"hostaddr",
	"port",
	"dbname",
	"user",
	"password",
	"passfile",
	"sslmode",
	"sslcert",
	"sslkey",
	"sslrootcert",
	"sslcertmode",
	"application_name",
	"connect_timeout",
}

// MonitoredConnectTimeout is the connect_timeout of every monitored
// connection: the longest a connect attempt to one address of a
// monitored server takes to fail once its host name is resolved and,
// since only one address is tried (see firstAddressOnly), the longest
// any connect takes to fail after its lookup. The scheduler defers
// the write of a failed connect to connections.connection_error until
// MonitoredLookupTimeout plus this long, plus a fixed margin covering
// the probe's setup before it dials, after the probe started, so that a
// refused port and a filtered one are stored at the same time.
const MonitoredConnectTimeout = 10 * time.Second

// MonitoredLookupTimeout bounds the host name lookup of every connect
// to a monitored server (see lookupWithin). pgx resolves the name
// before connect_timeout starts, so this time is added to
// MonitoredConnectTimeout to give the longest any connect takes to
// fail, which is what the scheduler's failed-connect hold must cover.
const MonitoredLookupTimeout = 5 * time.Second

// buildMonitoredConnectionParams returns the libpq parameters for a
// monitored connection, with an optional database name override.
// sslCertDir is connection_security.ssl_cert_dir, which every stored SSL
// file path must resolve inside.
func buildMonitoredConnectionParams(conn MonitoredConnection, databaseName string, serverSecret string, sslCertDir string) (map[string]string, error) {
	params := make(map[string]string)

	// Refuse a stored host or hostaddr that would turn this connection
	// into a multi-host list or carry a port, and a hostaddr that is not
	// a literal IP address. The server validates both on create and
	// update, but a row written before that check existed, or by any
	// other route, must not reach libpq. The value itself is left out of
	// the error, which ends up in connections.connection_error.
	unsafeTarget := fmt.Errorf("connection %d: stored host or hostaddr is not valid", conn.ID)
	hostaddr := ""
	if conn.HostAddr.Valid {
		hostaddr = conn.HostAddr.String
	}
	if err := hostvalidation.CheckStoredTarget(conn.Host, hostaddr); err != nil {
		return nil, unsafeTarget
	}
	// A keyword/value host takes no brackets, so an IPv6 literal stored
	// as "[2001:db8::1]" goes in bare.
	host := hostvalidation.BareHost(conn.Host)

	if hostaddr != "" {
		// As in libpq, hostaddr is the address connected to whilst host stays
		// the name that TLS verifies and sends as SNI. pgx (v5.12.0) has
		// no hostaddr keyword, so createMonitoredPool takes it out of the
		// parsed config and turns it into the pool's address lookup; with
		// no host, the address stands in for one, as libpq does.
		ip, err := hostvalidation.ParseHostAddr(hostaddr)
		if err != nil {
			return nil, unsafeTarget
		}
		params["hostaddr"] = ip.String()
		if host == "" {
			host = ip.String()
		}
	}
	params["host"] = host

	params["port"] = fmt.Sprintf("%d", conn.Port)

	// Use provided database name or fall back to connection's default
	if databaseName != "" {
		params["dbname"] = databaseName
	} else {
		params["dbname"] = conn.DatabaseName
	}

	params["user"] = conn.Username

	// The password is always set, empty when none is stored, and the
	// password file is pinned to an empty one, so that pgx never takes a
	// password from PGPASSWORD, PGSERVICE or the collector's ~/.pgpass
	// (keyed on host, whilst the dial goes to hostaddr); see
	// connstring.EmptyPassfile.
	params[connstring.PasswordKey] = ""
	params[connstring.PassfileKey] = connstring.EmptyPassfile
	if conn.PasswordEncrypted.Valid && conn.PasswordEncrypted.String != "" {
		decryptedPassword, err := crypto.DecryptPassword(conn.PasswordEncrypted.String, serverSecret)
		if err != nil {
			return nil, fmt.Errorf("failed to decrypt password for connection %d: %w", conn.ID, err)
		}
		params[connstring.PasswordKey] = decryptedPassword
	}

	if err := checkMonitoredSSLPaths(conn, sslCertDir); err != nil {
		return nil, err
	}
	// A half pair would connect with no client certificate at all,
	// because addMonitoredSSLParams then sets sslcertmode=disable, so it
	// is refused rather than silently dropping the one the user chose.
	// The error names the fields but no path.
	if err := connstring.CheckClientCertPair(nullString(conn.SSLCert), nullString(conn.SSLKey)); err != nil {
		logger.Errorf("Connection %d: refusing a client certificate without its key, or a key without its certificate", conn.ID)
		return nil, fmt.Errorf("%w: %w", ErrInvalidMonitoredConnString, err)
	}
	addMonitoredSSLParams(params, conn)

	// Set application name to identify monitoring connections
	params["application_name"] = ApplicationName

	// Bound each address's connect attempt; see MonitoredConnectTimeout.
	params["connect_timeout"] = strconv.Itoa(int(MonitoredConnectTimeout / time.Second))

	return params, nil
}

// checkMonitoredSSLPaths refuses a monitored connection whose stored
// sslcert, sslkey or sslrootcert path is not an absolute path that
// resolves, symbolic links included, inside sslCertDir; with sslCertDir
// empty, every path other than sslrootcert=system is refused. pgx reads
// these files as the collector's service account, so without the check
// anyone able to store a connection could have the collector read any
// file it can read, and learn from the error whether that file exists.
// The server applies the same check when a connection is saved; this
// one covers rows written before that check existed, or by any other
// route.
//
// Only the field name is logged, never the path, and the error returned
// is ErrInvalidMonitoredConnString, because the scheduler stores it in
// connections.connection_error, which the API shows to users.
//
// The check assumes that ssl_cert_dir and everything in it are writable
// only by root or the collector's service account: the path is resolved
// here and opened later by pgx, so anyone who could replace a link or
// file in the directory between the two could still point pgx elsewhere.
func checkMonitoredSSLPaths(conn MonitoredConnection, sslCertDir string) error {
	var paths sslpaths.SSLFilePaths
	if conn.SSLCert.Valid && conn.SSLCert.String != "" {
		paths.SSLCert = &conn.SSLCert.String
	}
	if conn.SSLKey.Valid && conn.SSLKey.String != "" {
		paths.SSLKey = &conn.SSLKey.String
	}
	if conn.SSLRootCert.Valid && conn.SSLRootCert.String != "" {
		paths.SSLRootCert = &conn.SSLRootCert.String
	}
	err := sslpaths.ValidateSSLFilePaths(sslCertDir, paths)
	if err == nil {
		return nil
	}
	var pathErr *sslpaths.SSLFilePathError
	if errors.As(err, &pathErr) {
		logger.Errorf("Connection %d: refusing stored SSL file path (field %s)", conn.ID, pathErr.Field)
	} else {
		logger.Errorf("Connection %d: refusing stored SSL file paths because connection_security.ssl_cert_dir is not set", conn.ID)
	}
	return ErrInvalidMonitoredConnString
}

// addMonitoredSSLParams adds a monitored connection's TLS settings to
// params, defaulting sslmode to prefer when none is configured and
// disabling the client certificate unless the connection names its own.
func addMonitoredSSLParams(params map[string]string, conn MonitoredConnection) {
	if conn.SSLMode.Valid && conn.SSLMode.String != "" {
		params["sslmode"] = conn.SSLMode.String
	} else {
		params["sslmode"] = "prefer"
	}

	if conn.SSLCert.Valid && conn.SSLCert.String != "" {
		params["sslcert"] = conn.SSLCert.String
	}

	if conn.SSLKey.Valid && conn.SSLKey.String != "" {
		params["sslkey"] = conn.SSLKey.String
	}

	if conn.SSLRootCert.Valid && conn.SSLRootCert.String != "" {
		params["sslrootcert"] = conn.SSLRootCert.String
	}

	// Without this pgx would complete a missing sslcert or sslkey from
	// the service account's ~/.postgresql or PGSSLCERT/PGSSLKEY and send
	// that certificate to the user-chosen host; see
	// connstring.NeedsSSLCertModeDisable.
	if connstring.NeedsSSLCertModeDisable(params["sslcert"], params["sslkey"]) {
		params[connstring.SSLCertModeKey] = connstring.SSLCertModeDisable
	}
}

// nullString returns the value of v, or "" when it is NULL.
func nullString(v sql.NullString) string {
	if v.Valid {
		return v.String
	}
	return ""
}
