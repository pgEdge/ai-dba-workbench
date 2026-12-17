/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/mail"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
	_ "modernc.org/sqlite"

	"github.com/pgedge/ai-workbench/server/internal/logging"
)

const (
	// DefaultBcryptCost is the cost factor for bcrypt password hashing
	// used in production. It applies to every AuthStore constructed via
	// NewAuthStore; only tests may lower it via SetBcryptCostForTesting.
	DefaultBcryptCost = 12

	// sessionTokenBytes is the size of generated session tokens in bytes.
	sessionTokenBytes = 32

	// maxSessionsPerUser is the maximum number of concurrent sessions
	// allowed per user. When this limit is reached, the oldest session
	// is evicted to make room for the new one.
	maxSessionsPerUser = 10
)

// timingEqualizerInput is the fixed input hashed into every
// timing-equalizer hash. It is not a secret.
const timingEqualizerInput = "dummy-timing-equalizer"

// defaultDummyHash returns the bcrypt hash, at DefaultBcryptCost, used
// during authentication to prevent timing side-channel attacks that
// could reveal whether a username exists. When a user lookup returns no
// rows, the AuthStore compares against this hash so the response time
// is consistent with a real comparison. Production AuthStores share
// this one hash rather than recomputing it on every NewAuthStore call.
//
// It is computed on first use rather than at package initialisation,
// because an initialiser runs in every binary that imports this
// package, and each server test binary would then pay a cost-12 hash
// (about five seconds under the race detector) before any test ran.
// NewAuthStore calls it while opening a production store, so the cost
// still lands at startup there and never on a login request.
func defaultDummyHash() []byte {
	//nolint:errcheck // DefaultBcryptCost is a valid cost, so this never fails
	hash, _ := dummyHashAtCost(DefaultBcryptCost)
	return hash
}

// dummyHashes caches the timing-equalizer hash for each bcrypt cost
// this process has needed, so that it is generated once per cost
// rather than once per store. In production the only cost is
// DefaultBcryptCost; test binaries add the lowered cost.
var dummyHashes struct {
	sync.Mutex
	byCost map[int][]byte
}

// dummyHashAtCost returns the timing-equalizer hash at the given cost,
// generating it on first use. An invalid cost returns an error and is
// not cached. The hash is generated under the lock, so concurrent first
// callers wait for one generation rather than each paying for their own.
func dummyHashAtCost(cost int) ([]byte, error) {
	dummyHashes.Lock()
	defer dummyHashes.Unlock()
	if hash, ok := dummyHashes.byCost[cost]; ok {
		return hash, nil
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(timingEqualizerInput), cost)
	if err != nil {
		return nil, err
	}
	if dummyHashes.byCost == nil {
		dummyHashes.byCost = make(map[int][]byte)
	}
	dummyHashes.byCost[cost] = hash
	return hash, nil
}

// compareHashAndPassword is the bcrypt comparison AuthenticateUser
// makes on every path that reaches the user lookup. It is a variable
// only so that tests can confirm each failure path pays for exactly one
// comparison, which is what keeps their response times alike; nothing
// outside tests replaces it.
var compareHashAndPassword = bcrypt.CompareHashAndPassword

// generateFromPassword is the bcrypt hashing prepareHash performs. It is a
// variable only so that tests can confirm the store lock is free whilst a
// password is hashed; nothing outside tests replaces it.
var generateFromPassword = bcrypt.GenerateFromPassword

// loginLockedHook, when a test sets it, runs inside each step of
// AuthenticateUser that holds s.mu for writing (counting a failure, and
// re-checking the account before creating its session), so that the test
// can confirm the lock is held there. Nothing outside tests sets it.
var loginLockedHook func()

// testBcryptCost, when non-zero, is the bcrypt cost NewAuthStore gives
// each new store in place of DefaultBcryptCost. It exists only so that
// this package's TestMain can lower the cost for the whole test binary
// without every test having to call SetBcryptCostForTesting. It is
// test-only by construction: it is unexported, so no configuration
// value, flag or environment variable can reach it, nothing outside
// this package's test files writes it, and newAuthStore honors it only
// in a test binary (inTestBinary, below); setBcryptCost, which applies
// it, also panics unless testing.Testing() reports one.
var testBcryptCost int

// inTestBinary is testing.Testing, held in a variable only so that a
// test can check what newAuthStore does in the server: there it must
// compute the shared timing-equalizer hash at start-up. Overriding it
// can only force that production path. Nothing outside this package's
// tests changes it, and setBcryptCost's guard calls testing.Testing
// directly, so it cannot be used to lower the cost.
var inTestBinary = testing.Testing

const (
	// DefaultSessionExpiry is the default duration for session tokens
	DefaultSessionExpiry = 24 * time.Hour

	// Schema version for migrations
	schemaVersion = 7

	// minAuditKeyBytes is the shortest audit chain key NewAuthStore
	// accepts. DeriveAuditKey returns 32 bytes, so this rejects only a
	// caller that passed something else; an HMAC key shorter than the
	// hash output adds nothing over one that length.
	minAuditKeyBytes = 32
)

// Authentication sources recorded in users.auth_source. A local account
// authenticates with a password held in this store; every other value means
// the identity is established elsewhere and the password path is refused.
const (
	AuthSourceLocal = "local"
	AuthSourceOIDC  = "oidc"
)

// AuthStore manages users and tokens in SQLite
type AuthStore struct {
	db                 *sql.DB
	mu                 sync.RWMutex
	path               string
	maxUserTokenDays   int           // Maximum lifetime for user-created tokens (0 = unlimited)
	maxFailedAttempts  int           // Max failed login attempts before lockout (0 = disabled)
	sessions           sync.Map      // In-memory session store: token -> SessionInfo
	sessionCleanupStop chan struct{} // Signals the session cleanup goroutine to stop
	// auditKey keys the audit chain's HMAC (hash versions 2 and 3) and
	// the tail anchor's. Every store that writes or verifies audit rows
	// needs it, and every
	// process sharing one auth.db must derive the same one, so it comes
	// from the server secret via DeriveAuditKey rather than from
	// anything local to a process. It is set once at construction and
	// never written again, so it needs no lock.
	auditKey []byte
	// bcryptCost is the per-store bcrypt cost factor used for every
	// password hash generated by this AuthStore. Production callers
	// leave this at DefaultBcryptCost; tests may lower it via
	// SetBcryptCostForTesting to avoid dominating suite runtime with
	// hashing work. Reads of this field are guarded by s.mu.
	bcryptCost int
	// dummyHash is the timing-equalizer hash this AuthStore compares
	// against when a user lookup returns no rows; read it through
	// timingDummyHash. Production stores share the package-level
	// defaultDummyHash (computed once at cost DefaultBcryptCost), and a
	// nil value means that shared hash; SetBcryptCostForTesting replaces it
	// with the cached hash at the lowered cost so the "nonexistent user" path
	// runs in microseconds rather than the ~250 ms a cost-12 compare
	// takes under the race detector. Guarded by s.mu.
	dummyHash []byte
	// Created indicates whether this AuthStore instance created a new
	// auth.db file (true) or opened an existing one (false). Callers
	// can use this to provide appropriate startup messages.
	Created bool
	// allowUnkeyedAuditRows lifts the refusal to open a database that
	// still holds audit rows hashed under the unkeyed version 1
	// rendering. It is set only by RechainAuditLog, which exists to
	// remove them; every other open leaves it false and so fails
	// closed. Opening such a database grants nothing on its own, since
	// the re-chain writes only after its confirmation callback agrees.
	// Set once at construction.
	allowUnkeyedAuditRows bool
	// superuserCountSQL, when set, replaces the query with which a
	// federated superuser revocation counts the enabled superusers left.
	// Only in-package tests set it, to make that count fail, since no
	// state of the database fails it whilst the reads before it succeed.
	superuserCountSQL string
	// failures coalesces repeated failure events; see
	// audit_failures.go. It guards itself.
	failures failureCoalescer
	// denials coalesces repeated denial events; see audit_denials.go.
	// It guards itself.
	denials denialCoalescer
	// refresher redeems a federated session's refresh token when the
	// session reaches its ID token's expiry; see federated_session.go.
	// It is nil until federated login registers one, and an expired
	// federated session then simply ends.
	refresher atomic.Pointer[refresherBox]
	// federatedAPITokens reports whether accounts that sign in through an
	// identity provider may own API tokens; see federated_tokens.go. It
	// is nil until the server wires the setting in, which refuses them.
	federatedAPITokens atomic.Pointer[func() bool]
}

// SessionInfo holds session information (in-memory only)
type SessionInfo struct {
	Username  string
	ExpiresAt time.Time

	// federated is set on a session minted by a federated login, and is
	// nil on a local one. It carries the provider's refresh token, which
	// must never leave memory; see federated_session.go.
	federated *federatedSession
}

// ConnectionSession represents a selected database connection for a token
type ConnectionSession struct {
	TokenHash    string  // The token hash this session belongs to
	ConnectionID int     // The selected connection ID from the datastore
	DatabaseName *string // The selected database name (nil = use connection default)
}

// StoredUser represents a user in the database
type StoredUser struct {
	ID               int64
	Username         string
	PasswordHash     string
	CreatedAt        time.Time
	LastLogin        *time.Time
	Enabled          bool
	Annotation       string
	DisplayName      string
	Email            string
	FailedAttempts   int
	IsSuperuser      bool
	IsServiceAccount bool
	AuthSource       string
	ExternalSubject  string
}

// StoredToken represents a token in the database
type StoredToken struct {
	ID         int64
	TokenHash  string     // SHA256 hash of the actual token
	OwnerID    int64      // User ID of the token owner
	ExpiresAt  *time.Time // NULL for never expires
	Annotation string
	CreatedAt  time.Time
	Database   string // Bound database name (empty = first configured database)
}

// NewAuthStore creates a new SQLite-based auth store.
//
// auditKey keys the audit chain and is required: every mutation this
// store makes writes an audit row, and a row written without the key
// would either fail late or, worse, be hashed under nothing. Production
// callers derive it from the server secret with DeriveAuditKey; tests
// use AuditKeyForTesting. It is a positional parameter rather than an
// option so that the compiler, not a reviewer, catches a caller that
// forgets it.
func NewAuthStore(dataDir string, maxUserTokenDays, maxFailedAttempts int,
	auditKey []byte) (*AuthStore, error) {

	return newAuthStore(dataDir, maxUserTokenDays, maxFailedAttempts,
		auditKey, false)
}

// newAuthStore is NewAuthStore with the one switch no ordinary caller
// may set. allowUnkeyedAuditRows is passed true only by
// RechainAuditLog; see the field of the same name on AuthStore for why
// nothing else may.
func newAuthStore(dataDir string, maxUserTokenDays, maxFailedAttempts int,
	auditKey []byte, allowUnkeyedAuditRows bool) (*AuthStore, error) {

	if len(auditKey) == 0 {
		return nil, errors.New("audit hash key is required: derive it " +
			"from the server secret with auth.DeriveAuditKey")
	}
	if len(auditKey) < minAuditKeyBytes {
		return nil, fmt.Errorf("audit hash key is too short at %d bytes: "+
			"at least %d are required, which is what auth.DeriveAuditKey "+
			"produces", len(auditKey), minAuditKeyBytes)
	}

	// Create data directory if it doesn't exist
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return nil, fmt.Errorf("failed to create data directory: %w", err)
	}

	dbPath := filepath.Join(dataDir, "auth.db")

	// Check if the database file already exists before opening it
	_, statErr := os.Stat(dbPath)
	dbExisted := statErr == nil
	// Enable foreign key enforcement via DSN pragma. SQLite ships with
	// foreign keys disabled by default for historical compatibility
	// reasons, so every ON DELETE CASCADE declared in the schema is a
	// silent no-op until this pragma is set. The modernc.org/sqlite
	// driver applies each "_pragma=NAME(VALUE)" parameter as a PRAGMA
	// statement on every new connection in the pool, so the setting is
	// applied consistently regardless of connection churn.
	//
	// _txlock=immediate makes every transaction begin with BEGIN
	// IMMEDIATE, taking the write lock up front rather than on the
	// first write. The audit chain depends on it: recordAudit reads the
	// newest row's hash and then inserts the row that links to it, and
	// under the default deferred locking two processes sharing the data
	// directory can both take that read before either writes, so the
	// second insert links to a row that is no longer the newest and the
	// chain forks. s.mu serializes writers within one process only, so
	// the DSN option is what makes the chain safe across processes.
	dsn := dbPath + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)" +
		"&_pragma=foreign_keys(1)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("failed to open auth database: %w", err)
	}

	// Verify that the foreign_keys pragma is actually active. SQLite
	// silently ignores the pragma if it was compiled without foreign key
	// support (SQLITE_OMIT_FOREIGN_KEY) or if the DSN parameter was not
	// parsed. We want to fail loudly in that case because several
	// delete paths in this package rely on ON DELETE CASCADE for
	// defense in depth and a future regression would silently leave
	// orphan rows behind.
	//
	// This QueryRow is also the first statement that forces the
	// modernc.org/sqlite driver to open a real connection, which is
	// what actually creates auth.db on disk for a fresh data directory.
	// sql.Open is lazy and does not touch the filesystem, so the chmod
	// below must come after this QueryRow rather than before it;
	// otherwise the chmod fires against a non-existent path and logs a
	// spurious "no such file or directory" warning while leaving the
	// eventual database file at the user's default umask (typically
	// 0644, which exposes password hashes to other local users).
	var fkEnabled int
	if err := db.QueryRow("PRAGMA foreign_keys").Scan(&fkEnabled); err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to verify foreign_keys pragma: %w", err)
	}
	if fkEnabled != 1 {
		db.Close()
		return nil, fmt.Errorf("foreign_keys pragma is not active (value=%d); SQLite build must support foreign keys", fkEnabled)
	}

	// Restrict database file permissions to owner-only (0600) so that
	// other users on the system cannot read password hashes or tokens.
	// The QueryRow above guaranteed that the file now exists, so any
	// chmod failure here reflects a real platform issue (for example a
	// networked filesystem that refuses chmod) rather than a transient
	// "file not yet created" race.
	//
	// The helper logs at WARNING (and returns nil) for the cases where
	// chmod or the post-chmod stat themselves fail; those reflect
	// platform/operator constraints that should not block startup. It
	// returns a non-nil error only when chmod returned nil but the
	// filesystem still reports a mode wider than 0600 - the FAT/NTFS/
	// fuse "silent ignore" scenario that issue #249 was filed to
	// prevent. In that case we must fail closed: serving auth out of a
	// world-readable bcrypt-hash store is the exact regression we are
	// guarding against, so we close the database handle and abort
	// startup with a wrapped error.
	if err := restrictAuthDBPermissions(dbPath); err != nil {
		db.Close()
		return nil, fmt.Errorf("auth.db has unsafe file permissions: %w", err)
	}

	store := &AuthStore{
		db:                db,
		path:              dbPath,
		maxUserTokenDays:  maxUserTokenDays,
		maxFailedAttempts: maxFailedAttempts,
		auditKey:          auditKey,
		bcryptCost:        DefaultBcryptCost,
		Created:           !dbExisted,

		allowUnkeyedAuditRows: allowUnkeyedAuditRows,
	}

	if !inTestBinary() {
		// Compute the shared timing-equalizer hash now, while the
		// server starts, so the first failed login for an unknown
		// user does not take measurably longer than later ones.
		store.dummyHash = defaultDummyHash()
	} else if testBcryptCost != 0 {
		store.setBcryptCost(testBcryptCost)
	}

	// Defense-in-depth: confirm that the embedded common-password
	// dictionary loaded with a plausible number of entries. A broken
	// build that fails to embed the file would silently weaken the
	// password policy, so log a warning when the count drops below the
	// expected floor.
	const minCommonPasswordEntries = 5000
	if n := commonPasswordCount(); n < minCommonPasswordEntries {
		log.Printf(
			"[AUTH] WARNING: common-password dictionary loaded with only %d entries (expected at least %d); password policy may be weakened",
			n, minCommonPasswordEntries,
		)
	}

	if err := store.initSchema(); err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to initialize schema: %w", err)
	}

	return store, nil
}

// authDBChmod and authDBStat indirect through package-level function
// variables so that the failure branches inside
// restrictAuthDBPermissions (chmod error, post-chmod stat error,
// chmod silently ignored) can be exercised in unit tests on
// filesystems where the real syscalls would always succeed. Production
// code uses os.Chmod and os.Stat unchanged; only the test file
// overrides these variables, and even then it must restore them in
// t.Cleanup. They are intentionally not exported.
var (
	authDBChmod = os.Chmod
	authDBStat  = os.Stat
)

// restrictAuthDBPermissions tightens the on-disk permissions of the
// auth database file to at most 0600 so that other users on the
// system cannot read password hashes or tokens. The function is
// split out from NewAuthStore so that the chmod-failed, stat-failed,
// and mode-wider-than-0600 branches are unit-testable; the caller is
// expected to invoke this only after the SQLite driver has created
// the file on disk (a fresh data directory needs at least one real
// query before the file exists, since modernc.org/sqlite opens
// lazily).
//
// The chmod-failed and stat-failed branches log at WARNING and return
// nil because some filesystems (FAT, NTFS, certain fuse mounts,
// network shares that strip permission bits) reject chmod outright or
// fail intermittently on stat for transient reasons. Hard-failing
// startup in those environments would refuse to boot on legitimate
// operator setups, so we preserve visibility via the log without that
// cost.
//
// The mode-mismatch branch - chmod returned nil but the filesystem
// reports a mode wider than 0600 - is the FAT/NTFS/fuse "silent
// ignore" scenario that issue #249 was filed to prevent. We must fail
// closed there: continuing would serve auth from a world-readable
// bcrypt-hash store, exactly the regression we are guarding against.
// The check uses a mask (perm &^ 0600 != 0) rather than strict
// equality with 0600 because the property we actually require is "no
// bits outside the owner-rw mask are set"; an operator who has
// tightened the file further to 0400 (or 0000) is at least as safe
// as 0600 and must not be rejected. The function returns a non-nil
// error in the wider-than-0600 case so NewAuthStore can abort
// startup, and it also keeps the WARNING log line so operators see
// both a log entry and the startup failure.
//
// On Windows the mask check is skipped entirely. os.Chmod on Windows
// only toggles the FILE_ATTRIBUTE_READONLY bit, so even a successful
// chmod(0600) is followed by an os.Stat that reports approximately
// 0666 (writable) or 0444 (read-only). The mask check has no useful
// meaning under those semantics, and enforcing it would refuse boot
// on every Windows build. Windows operators are expected to secure
// confidentiality through ACLs on the data directory (which is
// already created with mode 0700 and inherits whatever ACL semantics
// the host applies); we still call chmod above to preserve the
// cross-platform contract that auth.db is at minimum not writable by
// other users where the OS honors POSIX-style modes at all.
func restrictAuthDBPermissions(dbPath string) error {
	if chmodErr := authDBChmod(dbPath, 0600); chmodErr != nil {
		log.Printf("[AUTH] WARNING: Failed to set permissions on %s: %v", dbPath, chmodErr)
		return nil
	}

	// Belt-and-braces: re-stat the file and warn if the effective
	// permissions are wider than 0600. A chmod that returns nil but
	// does not actually narrow the mode would otherwise leave
	// auth.db world-readable with no observable signal until an
	// operator noticed the file mode by hand. The mask form
	// "perm &^ 0600 != 0" accepts any mode no wider than 0600
	// (including narrower modes such as 0400) and rejects any mode
	// that has bits set outside the owner-rw pair.
	info, statErr := authDBStat(dbPath)
	if statErr != nil {
		log.Printf("[AUTH] WARNING: Failed to set permissions on %s: post-chmod stat failed: %v", dbPath, statErr)
		return nil
	}
	if runtime.GOOS != "windows" {
		if perm := info.Mode().Perm(); perm&^0600 != 0 {
			log.Printf("[AUTH] WARNING: Failed to set permissions on %s: filesystem reported mode %#o after chmod (expected at most 0600)", dbPath, perm)
			return fmt.Errorf("file mode %#o on %s is wider than 0600 after chmod", perm, dbPath)
		}
	}
	return nil
}

// migrateV1ToV2 adds the is_public column to mcp_privilege_identifiers table
func (s *AuthStore) migrateV1ToV2() error {
	// Add is_public column to mcp_privilege_identifiers
	_, err := s.db.Exec(`
		ALTER TABLE mcp_privilege_identifiers ADD COLUMN is_public BOOLEAN NOT NULL DEFAULT FALSE
	`)
	if err != nil {
		// Column might already exist if migration was partially completed
		if !strings.Contains(err.Error(), "duplicate column") {
			return fmt.Errorf("failed to add is_public column: %w", err)
		}
	}

	// Update schema version
	_, err = s.db.Exec("DELETE FROM schema_version")
	if err != nil {
		return fmt.Errorf("failed to clear schema version: %w", err)
	}
	_, err = s.db.Exec("INSERT INTO schema_version (version) VALUES (?)", 2)
	if err != nil {
		return fmt.Errorf("failed to set schema version: %w", err)
	}

	return nil
}

// migrateV2ToV3 rebuilds group_mcp_privileges and token_mcp_scope without
// the FOREIGN KEY constraint on privilege_identifier_id. The FK was
// incompatible with the wildcard sentinel (privilege_identifier_id = 0)
// that represents "all MCP privileges"; once PRAGMA foreign_keys = ON is
// enabled every wildcard INSERT would fail. We rebuild the tables in a
// transaction so the upgrade is atomic.
//
// The FK target table (mcp_privilege_identifiers) is never deleted from
// in this codebase, so removing the CASCADE behavior changes nothing in
// practice.
func (s *AuthStore) migrateV2ToV3() error {
	// Temporarily disable foreign_keys for the duration of the migration
	// so the ALTER-via-rebuild pattern below does not trip on any
	// transient inconsistencies. The DSN sets foreign_keys(1) on every
	// new connection, so the effect is scoped to this migration.
	if _, err := s.db.Exec("PRAGMA foreign_keys = OFF"); err != nil {
		return fmt.Errorf("failed to disable foreign_keys during migration: %w", err)
	}
	defer func() {
		//nolint:errcheck // Best effort; the DSN pragma re-enables FKs
		// on every new connection anyway, so a failure here only
		// affects the current connection's residual state.
		s.db.Exec("PRAGMA foreign_keys = ON")
	}()

	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("failed to begin migration transaction: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			//nolint:errcheck // Rollback error is not critical; the
			// outer error is already being returned.
			tx.Rollback()
		}
	}()

	// Rebuild group_mcp_privileges without the FK on privilege_identifier_id.
	rebuildGroupMCP := []string{
		`CREATE TABLE group_mcp_privileges_new (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            group_id INTEGER NOT NULL REFERENCES user_groups(id) ON DELETE CASCADE,
            privilege_identifier_id INTEGER NOT NULL,
            created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
            UNIQUE(group_id, privilege_identifier_id)
        )`,
		`INSERT INTO group_mcp_privileges_new (id, group_id, privilege_identifier_id, created_at)
         SELECT id, group_id, privilege_identifier_id, created_at
         FROM group_mcp_privileges`,
		`DROP TABLE group_mcp_privileges`,
		`ALTER TABLE group_mcp_privileges_new RENAME TO group_mcp_privileges`,
		`CREATE INDEX IF NOT EXISTS idx_group_mcp_privs_group ON group_mcp_privileges(group_id)`,
		`CREATE INDEX IF NOT EXISTS idx_group_mcp_privs_priv ON group_mcp_privileges(privilege_identifier_id)`,
	}
	for _, stmt := range rebuildGroupMCP {
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("failed to rebuild group_mcp_privileges: %w", err)
		}
	}

	// Rebuild token_mcp_scope without the FK on privilege_identifier_id.
	rebuildTokenMCP := []string{
		`CREATE TABLE token_mcp_scope_new (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            token_id INTEGER NOT NULL REFERENCES tokens(id) ON DELETE CASCADE,
            privilege_identifier_id INTEGER NOT NULL,
            created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
            UNIQUE(token_id, privilege_identifier_id)
        )`,
		`INSERT INTO token_mcp_scope_new (id, token_id, privilege_identifier_id, created_at)
         SELECT id, token_id, privilege_identifier_id, created_at
         FROM token_mcp_scope`,
		`DROP TABLE token_mcp_scope`,
		`ALTER TABLE token_mcp_scope_new RENAME TO token_mcp_scope`,
		`CREATE INDEX IF NOT EXISTS idx_token_mcp_scope_token ON token_mcp_scope(token_id)`,
	}
	for _, stmt := range rebuildTokenMCP {
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("failed to rebuild token_mcp_scope: %w", err)
		}
	}

	// Bump schema version inside the same transaction.
	if _, err := tx.Exec("DELETE FROM schema_version"); err != nil {
		return fmt.Errorf("failed to clear schema version: %w", err)
	}
	if _, err := tx.Exec("INSERT INTO schema_version (version) VALUES (?)", 3); err != nil {
		return fmt.Errorf("failed to set schema version: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit migration: %w", err)
	}
	committed = true

	return nil
}

// migrateV3ToV4 records the origin of each account's identity so that
// federated accounts can be refused at the password endpoint. Existing rows
// predate federation and are therefore local.
func (s *AuthStore) migrateV3ToV4() error {
	statements := []string{
		"ALTER TABLE users ADD COLUMN auth_source TEXT NOT NULL DEFAULT 'local'",
		// The CHECK keeps the empty string out of the column, which is
		// neither a subject nor an absent one: the link path reads it as
		// "not linked" and the unlink path reads it as "linked", so the
		// two would disagree about the same row. Nothing writes it
		// today, and the constraint is what keeps that true.
		"ALTER TABLE users ADD COLUMN external_subject TEXT " +
			"CHECK (external_subject IS NULL OR external_subject <> '')",
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_users_external_subject
			ON users(external_subject) WHERE external_subject IS NOT NULL`,
	}
	for _, stmt := range statements {
		if _, err := s.db.Exec(stmt); err != nil &&
			!strings.Contains(err.Error(), "duplicate column") {
			return fmt.Errorf("migrating auth schema to v4: %w", err)
		}
	}

	if _, err := s.db.Exec("DELETE FROM schema_version"); err != nil {
		return fmt.Errorf("clearing schema version: %w", err)
	}
	if _, err := s.db.Exec("INSERT INTO schema_version (version) VALUES (?)", 4); err != nil {
		return fmt.Errorf("recording schema version 4: %w", err)
	}
	return nil
}

// ensureAuditSchema creates whatever part of the audit schema is
// missing: the table with its lookup indexes and append-only trigger,
// then the unique index that keeps the chain linear. Every statement is
// IF NOT EXISTS, and it runs on every open regardless of the recorded
// schema version, because the version gate alone left a gap: a database
// stamped with the current version but created before one of these
// objects existed, or one from which an object has since been dropped,
// would otherwise run without it for good, and the chain's guarantees
// rest on those objects rather than on the version number.
//
// The unique index runs as its own statement because it is the one
// part of this schema that existing rows can refuse: a database written
// by a pre-merge build of the audit log may already hold two events
// claiming the same predecessor, and an operator who hits that needs to
// be told which index failed and why rather than being shown a bare
// constraint violation.
func (s *AuthStore) ensureAuditSchema() error {
	if _, err := s.db.Exec(auditTableDDL); err != nil {
		return fmt.Errorf("failed to create audit_events table: %w", err)
	}
	if _, err := s.db.Exec(auditTailDDL); err != nil {
		return fmt.Errorf("failed to create audit_tail table: %w", err)
	}
	// A trigger on audit_tail is refused before the migration, whose
	// rename and drop would remove it, and the definition after it.
	// Both are tampering, so they carry the tampering sentinel, and the
	// server refuses to open rather than run with anchors it cannot
	// rely on.
	if err := s.verifyAuditTailNoTrigger(); err != nil {
		return fmt.Errorf("%w: %w", ErrAuditChainBroken, err)
	}
	if err := s.migrateAuditTailSchema(); err != nil {
		return err
	}
	if err := s.verifyAuditTailSchema(); err != nil {
		return fmt.Errorf("%w: %w", ErrAuditChainBroken, err)
	}

	if _, err := s.db.Exec(auditChainIndexDDL); err != nil {
		return fmt.Errorf(
			"failed to create the unique index idx_audit_prev_hash on "+
				"audit_events(prev_hash): the existing audit log holds more "+
				"than one event with the same prev_hash, so its chain has "+
				"forked and cannot be made linear automatically; inspect the "+
				"duplicates with SELECT prev_hash, COUNT(*) FROM audit_events "+
				"GROUP BY prev_hash HAVING COUNT(*) > 1 before retrying: %w",
			err)
	}

	return nil
}

// setSchemaVersion records version as the only row of schema_version.
func (s *AuthStore) setSchemaVersion(version int) error {
	if _, err := s.db.Exec("DELETE FROM schema_version"); err != nil {
		return fmt.Errorf("failed to clear schema version: %w", err)
	}
	if _, err := s.db.Exec(
		"INSERT INTO schema_version (version) VALUES (?)", version); err != nil {
		return fmt.Errorf("failed to set schema version: %w", err)
	}

	return nil
}

// migrateV4ToV5 adds the append-only audit_events table, its indexes
// and the trigger that rejects updates. The DDL is shared with the
// fresh-install schema below and is idempotent, so a partially applied
// migration is safe to re-run.
func (s *AuthStore) migrateV4ToV5() error {
	if err := s.ensureAuditSchema(); err != nil {
		return err
	}

	return s.setSchemaVersion(5)
}

// migrateV5ToV6 adds the hash_version column to audit_events, which
// records the rendering each row's hash was computed under so that a
// later change to the format leaves older rows verifiable. Every row
// written before the column existed used the version 1 rendering, which
// the column's default records. The column is added only when the table
// exists without it, so a migration interrupted after the ALTER is safe
// to re-run, and a v5 database that somehow lacks the table altogether
// is given it, column included, by ensureAuditSchema.
func (s *AuthStore) migrateV5ToV6() error {
	var columns, present int
	if err := s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(name = 'hash_version'), 0)
         FROM pragma_table_info('audit_events')`).Scan(&columns, &present); err != nil {
		return fmt.Errorf("failed to inspect audit_events columns: %w", err)
	}
	if columns > 0 && present == 0 {
		if _, err := s.db.Exec(`ALTER TABLE audit_events
             ADD COLUMN hash_version INTEGER NOT NULL DEFAULT 1`); err != nil {
			return fmt.Errorf("failed to add audit_events.hash_version: %w", err)
		}
	}

	if err := s.ensureAuditSchema(); err != nil {
		return err
	}

	return s.setSchemaVersion(6)
}

// initSchema creates the database tables if they don't exist.
//
// Moving the audit log to the keyed hash added no schema version of its
// own, because it changed no table: whether a database needs the
// one-time re-chain is decided by reading hash_version off the rows
// themselves, in ensureNoUnkeyedAuditRows. That is deliberate.
// schema_version is a value inside the file, so anyone who can rewrite
// the log can set it, whereas the rows are the thing being judged.
func (s *AuthStore) initSchema() error {
	// Check current schema version
	var currentVersion int
	err := s.db.QueryRow("SELECT COALESCE(MAX(version), 0) FROM schema_version").Scan(&currentVersion)
	if err != nil {
		// Table might not exist yet, that's fine
		currentVersion = 0
	}

	// Run migrations for existing databases
	if currentVersion == 1 {
		if err := s.migrateV1ToV2(); err != nil {
			return fmt.Errorf("failed to migrate from v1 to v2: %w", err)
		}
		currentVersion = 2
	}
	if currentVersion == 2 {
		if err := s.migrateV2ToV3(); err != nil {
			return fmt.Errorf("failed to migrate from v2 to v3: %w", err)
		}
		currentVersion = 3
	}
	if currentVersion == 3 {
		if err := s.migrateV3ToV4(); err != nil {
			return fmt.Errorf("failed to migrate from v3 to v4: %w", err)
		}
		currentVersion = 4
	}
	if currentVersion == 4 {
		if err := s.migrateV4ToV5(); err != nil {
			return fmt.Errorf("failed to migrate from v4 to v5: %w", err)
		}
		currentVersion = 5
	}
	if currentVersion == 5 {
		if err := s.migrateV5ToV6(); err != nil {
			return fmt.Errorf("failed to migrate from v5 to v6: %w", err)
		}
		currentVersion = 6
	}
	// The v6 to v7 step writes audit events, so it waits for the audit
	// gates below; until it commits the database stays at version 6.
	convertLegacyWildcard := currentVersion == 6
	if convertLegacyWildcard {
		currentVersion = 7
	}

	if currentVersion < schemaVersion {
		schema := `
    -- Schema version tracking
    CREATE TABLE IF NOT EXISTS schema_version (
        version INTEGER PRIMARY KEY
    );

    -- Users table
    CREATE TABLE IF NOT EXISTS users (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        username TEXT UNIQUE NOT NULL,
        password_hash TEXT NOT NULL,
        created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
        last_login TIMESTAMP,
        enabled BOOLEAN DEFAULT TRUE,
        annotation TEXT DEFAULT '',
        failed_attempts INTEGER DEFAULT 0,
        is_superuser BOOLEAN DEFAULT FALSE,
        display_name TEXT DEFAULT '',
        email TEXT DEFAULT '',
        is_service_account BOOLEAN DEFAULT FALSE,
        auth_source TEXT NOT NULL DEFAULT 'local',
        -- Never the empty string: it is neither a subject nor the absence
        -- of one, and the link and unlink paths would read it differently.
        external_subject TEXT
            CHECK (external_subject IS NULL OR external_subject <> '')
    );
    CREATE INDEX IF NOT EXISTS idx_users_username ON users(username);
    CREATE UNIQUE INDEX IF NOT EXISTS idx_users_external_subject
        ON users(external_subject) WHERE external_subject IS NOT NULL;

    -- Tokens table
    CREATE TABLE IF NOT EXISTS tokens (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        token_hash TEXT UNIQUE NOT NULL,
        owner_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
        expires_at TIMESTAMP,
        annotation TEXT DEFAULT '',
        created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
        database TEXT DEFAULT ''
    );
    CREATE INDEX IF NOT EXISTS idx_tokens_hash ON tokens(token_hash);
    CREATE INDEX IF NOT EXISTS idx_tokens_owner ON tokens(owner_id);

    -- Connection sessions table (tracks selected database connection per token)
    CREATE TABLE IF NOT EXISTS connection_sessions (
        token_hash TEXT PRIMARY KEY NOT NULL,
        connection_id INTEGER NOT NULL,
        database_name TEXT,
        created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
        updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
    );
    CREATE INDEX IF NOT EXISTS idx_conn_sessions_hash ON connection_sessions(token_hash);

    -- Hierarchical user groups
    CREATE TABLE IF NOT EXISTS user_groups (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        name TEXT UNIQUE NOT NULL,
        description TEXT DEFAULT '',
        created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
    );
    CREATE INDEX IF NOT EXISTS idx_user_groups_name ON user_groups(name);

    -- Group memberships (users and nested groups)
    CREATE TABLE IF NOT EXISTS group_memberships (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        parent_group_id INTEGER NOT NULL REFERENCES user_groups(id) ON DELETE CASCADE,
        member_user_id INTEGER REFERENCES users(id) ON DELETE CASCADE,
        member_group_id INTEGER REFERENCES user_groups(id) ON DELETE CASCADE,
        created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
        UNIQUE(parent_group_id, member_user_id),
        UNIQUE(parent_group_id, member_group_id),
        CHECK (
            (member_user_id IS NOT NULL AND member_group_id IS NULL) OR
            (member_user_id IS NULL AND member_group_id IS NOT NULL)
        ),
        CHECK (parent_group_id != member_group_id)
    );
    CREATE INDEX IF NOT EXISTS idx_group_memberships_parent ON group_memberships(parent_group_id);
    CREATE INDEX IF NOT EXISTS idx_group_memberships_user ON group_memberships(member_user_id);
    CREATE INDEX IF NOT EXISTS idx_group_memberships_group ON group_memberships(member_group_id);

    -- MCP privilege identifiers (tools, resources, prompts)
    CREATE TABLE IF NOT EXISTS mcp_privilege_identifiers (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        identifier TEXT UNIQUE NOT NULL,
        item_type TEXT NOT NULL CHECK (item_type IN ('tool', 'resource', 'prompt')),
        description TEXT DEFAULT '',
        is_public BOOLEAN NOT NULL DEFAULT FALSE,
        created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
    );
    CREATE INDEX IF NOT EXISTS idx_mcp_privileges_identifier ON mcp_privilege_identifiers(identifier);
    CREATE INDEX IF NOT EXISTS idx_mcp_privileges_type ON mcp_privilege_identifiers(item_type);

    -- Group-to-MCP privilege mappings.
    -- privilege_identifier_id intentionally has no FOREIGN KEY declaration
    -- because the value 0 is used as a "wildcard / all MCP privileges"
    -- sentinel and will never match a real row in
    -- mcp_privilege_identifiers. With PRAGMA foreign_keys = ON an FK on
    -- this column would reject every wildcard grant, and nothing ever
    -- deletes from mcp_privilege_identifiers so the CASCADE behavior is
    -- not needed in practice.
    CREATE TABLE IF NOT EXISTS group_mcp_privileges (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        group_id INTEGER NOT NULL REFERENCES user_groups(id) ON DELETE CASCADE,
        privilege_identifier_id INTEGER NOT NULL,
        created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
        UNIQUE(group_id, privilege_identifier_id)
    );
    CREATE INDEX IF NOT EXISTS idx_group_mcp_privs_group ON group_mcp_privileges(group_id);
    CREATE INDEX IF NOT EXISTS idx_group_mcp_privs_priv ON group_mcp_privileges(privilege_identifier_id);

    -- Group-to-connection privilege mappings
    CREATE TABLE IF NOT EXISTS connection_privileges (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        group_id INTEGER NOT NULL REFERENCES user_groups(id) ON DELETE CASCADE,
        connection_id INTEGER NOT NULL,
        access_level TEXT NOT NULL DEFAULT 'read'
            CHECK (access_level IN ('read', 'read_write')),
        created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
        UNIQUE(group_id, connection_id)
    );
    CREATE INDEX IF NOT EXISTS idx_conn_privs_group ON connection_privileges(group_id);
    CREATE INDEX IF NOT EXISTS idx_conn_privs_conn ON connection_privileges(connection_id);

    -- Token-to-connection scope restrictions
    CREATE TABLE IF NOT EXISTS token_connection_scope (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        token_id INTEGER NOT NULL REFERENCES tokens(id) ON DELETE CASCADE,
        connection_id INTEGER NOT NULL,
        access_level TEXT NOT NULL DEFAULT 'read_write'
            CHECK (access_level IN ('read', 'read_write')),
        created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
        UNIQUE(token_id, connection_id)
    );
    CREATE INDEX IF NOT EXISTS idx_token_conn_scope_token ON token_connection_scope(token_id);

    -- Token-to-MCP privilege scope restrictions.
    -- privilege_identifier_id intentionally has no FOREIGN KEY declaration
    -- for the same reason as group_mcp_privileges above: 0 is used as a
    -- wildcard sentinel that will never match a real privilege row.
    CREATE TABLE IF NOT EXISTS token_mcp_scope (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        token_id INTEGER NOT NULL REFERENCES tokens(id) ON DELETE CASCADE,
        privilege_identifier_id INTEGER NOT NULL,
        created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
        UNIQUE(token_id, privilege_identifier_id)
    );
    CREATE INDEX IF NOT EXISTS idx_token_mcp_scope_token ON token_mcp_scope(token_id);

    -- Token admin permission scope
    CREATE TABLE IF NOT EXISTS token_admin_scope (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        token_id INTEGER NOT NULL REFERENCES tokens(id) ON DELETE CASCADE,
        permission TEXT NOT NULL,
        created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
        UNIQUE(token_id, permission)
    );
    CREATE INDEX IF NOT EXISTS idx_token_admin_scope_token ON token_admin_scope(token_id);

    -- Group admin permissions
    CREATE TABLE IF NOT EXISTS group_admin_permissions (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        group_id INTEGER NOT NULL
            REFERENCES user_groups(id) ON DELETE CASCADE,
        permission TEXT NOT NULL CHECK (permission IN (
            'manage_connections', 'manage_groups',
            'manage_permissions', 'manage_users',
            'manage_token_scopes', 'manage_blackouts',
            'manage_probes', 'manage_alert_rules',
            'manage_notification_channels', 'store_system_memory', '*'
        )),
        created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
        UNIQUE(group_id, permission)
    );
    CREATE INDEX IF NOT EXISTS idx_admin_perms_group ON group_admin_permissions(group_id);
    CREATE INDEX IF NOT EXISTS idx_admin_perms_perm ON group_admin_permissions(permission);
    `

		_, err = s.db.Exec(schema)
		if err != nil {
			return fmt.Errorf("failed to create schema: %w", err)
		}

		// The audit schema runs as its own batch rather than being
		// concatenated onto the DDL above: static analysis reports any
		// concatenated string passed to Exec as possible SQL injection,
		// even when, as here, every part is a constant.
		_, err = s.db.Exec(auditSchemaDDL)
		if err != nil {
			return fmt.Errorf("failed to create audit schema: %w", err)
		}

		// Set schema version
		_, err = s.db.Exec("DELETE FROM schema_version")
		if err != nil {
			return fmt.Errorf("failed to clean schema version: %w", err)
		}
		_, err = s.db.Exec("INSERT INTO schema_version (version) VALUES (?)", schemaVersion)
		if err != nil {
			return fmt.Errorf("failed to set schema version: %w", err)
		}
	}

	// The audit schema is re-asserted on every open, not only when the
	// version moves: the chain's anti-fork index and append-only
	// trigger have to be present on every database this store runs
	// against, including one already stamped with the current version.
	if err := s.ensureAuditSchema(); err != nil {
		return err
	}

	if !s.allowUnkeyedAuditRows {
		if err := s.ensureNoUnkeyedAuditRows(); err != nil {
			return err
		}
	}

	if err := s.seedAuditTail(); err != nil {
		return err
	}

	// A store opened to re-chain an unkeyed log must not add keyed rows
	// to it; the conversion runs on the next ordinary open instead.
	if !s.allowUnkeyedAuditRows {
		if convertLegacyWildcard {
			if err := s.migrateV6ToV7(); err != nil {
				return fmt.Errorf("failed to migrate from v6 to v7: %w", err)
			}
		}
		if err := s.pruneLegacyWildcardRow(); err != nil {
			return err
		}
	}

	return nil
}

// Close stops the session cleanup goroutine (if running), writes a
// summary row for every coalesced failure and denial that still holds
// suppressed repeats, so that a clean shutdown does not discard their
// counts, and closes the database connection.
func (s *AuthStore) Close() error {
	s.StopSessionCleanup()
	s.FlushCoalescedAudit()
	return s.db.Close()
}

// Path returns the filesystem path to the auth.db file.
func (s *AuthStore) Path() string {
	return s.path
}

// SetBcryptCostForTesting overrides the bcrypt cost used by this
// AuthStore for password hashing. It is intended for test suites that
// create hundreds of throwaway users and would otherwise pay the full
// production cost (DefaultBcryptCost) on every CreateUser/UpdateUser
// call. The *testing.T argument is the documented gate that prevents
// production code from calling this helper: a nil t panics so that any
// accidental use outside a test reports immediately rather than
// silently weakening password hashing. The cost is validated by
// bcrypt.GenerateFromPassword at the next hashing call.
func (s *AuthStore) SetBcryptCostForTesting(t interface{ Helper() }, cost int) {
	if t == nil {
		panic("SetBcryptCostForTesting called with nil *testing.T; " +
			"this hook is test-only and must never run in production")
	}
	t.Helper()
	s.setBcryptCost(cost)
}

// setBcryptCost sets the store's bcrypt cost and points its
// timing-equalizer hash at one of that cost, so the "nonexistent user" code
// path in AuthenticateUser matches the cost of a real comparison
// rather than paying a cost-12 compare on every call. Only the two
// test-only routes reach it: SetBcryptCostForTesting and newAuthStore
// under testBcryptCost. It panics outside a test binary.
func (s *AuthStore) setBcryptCost(cost int) {
	// Never lower the cost in a shipped binary, whoever the caller.
	if !testing.Testing() {
		panic("bcrypt cost may only be changed in a test binary")
	}
	// Fetch outside the store lock; the cost is validated by the
	// GenerateFromPassword call behind dummyHashAtCost.
	dummy, err := dummyHashAtCost(cost)
	if err != nil {
		// An invalid cost is a programmer error in the test; surface
		// it loudly rather than silently leaving the production
		// dummy hash in place.
		panic(fmt.Sprintf("SetBcryptCostForTesting: invalid bcrypt cost %d: %v", cost, err))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bcryptCost = cost
	s.dummyHash = dummy
}

// timingDummyHash returns the hash the timing equalizer compares
// against: the store's own when a test has lowered its cost, otherwise
// the shared production-cost hash. s.mu must be held, at least for
// reading, because setBcryptCost writes s.dummyHash under it.
func (s *AuthStore) timingDummyHash() []byte {
	if s.dummyHash != nil {
		return s.dummyHash
	}
	return defaultDummyHash()
}

// preparedHash is a password hashed before the caller takes s.mu for
// writing, so that bcrypt, which is deliberately slow, never runs under the
// store lock and holds up every other request. A hashing failure is kept in
// err rather than returned at once, so that the caller can report it inside
// its transaction and audit it as a failed change, as it did when the hash
// was computed there.
type preparedHash struct {
	hash []byte
	err  error
}

// prepareHash hashes password at the store's bcrypt cost. It takes the read
// lock only to read the cost, and must not be called with s.mu held.
func (s *AuthStore) prepareHash(password string) preparedHash {
	s.mu.RLock()
	cost := s.bcryptCost
	s.mu.RUnlock()

	hash, err := generateFromPassword([]byte(password), cost)
	return preparedHash{hash: hash, err: err}
}

// =============================================================================
// Password Validation
// =============================================================================

// MinPasswordLength is the minimum number of characters required for a
// password. The value follows the NIST SP 800-63B guidance that favors
// longer length over composition rules.
const MinPasswordLength = 12

// MaxPasswordLength is the maximum number of bytes allowed for a password.
// The limit is dictated by bcrypt, which silently truncates inputs beyond
// 72 bytes; allowing longer passwords would create surprising behavior.
const MaxPasswordLength = 72

// ValidatePassword enforces a NIST SP 800-63B-aligned password policy. The
// policy requires a minimum length and rejects passwords that appear in an
// embedded common-password dictionary; it deliberately omits composition
// rules (uppercase, lowercase, digit) which NIST recommends against.
//
// Length is measured in runes for the minimum to give Unicode passphrases
// a fair count, and in bytes for the maximum so bcrypt truncation never
// silently discards user input.
//
// Control characters (including NUL) are not rejected. NIST SP 800-63B
// explicitly recommends accepting any printable character a user can type,
// and bcrypt safely accepts arbitrary bytes within its 72-byte limit; the
// dictionary check normalizes its input separately so it does not depend
// on character class filtering here.
func ValidatePassword(password string) error {
	var failures []string
	if utf8.RuneCountInString(password) < MinPasswordLength {
		failures = append(failures, fmt.Sprintf("must be at least %d characters", MinPasswordLength))
	}
	if len(password) > MaxPasswordLength {
		failures = append(failures, fmt.Sprintf("must be at most %d bytes", MaxPasswordLength))
	}
	if len(failures) > 0 {
		return fmt.Errorf("password does not meet length requirements: %s", strings.Join(failures, "; "))
	}
	if isCommonPassword(password) {
		return fmt.Errorf("password is too common; choose a less predictable password")
	}
	return nil
}

// ValidateUsername checks that a username meets format requirements.
func ValidateUsername(username string) error {
	n := utf8.RuneCountInString(username)
	if n == 0 {
		return fmt.Errorf("username must not be empty")
	}
	if n > 128 {
		return fmt.Errorf("username must be at most 128 characters")
	}
	first := true
	for _, r := range username {
		if first {
			if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
				return fmt.Errorf("username must start with a letter or digit")
			}
			first = false
			continue
		}
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '.' && r != '@' && r != '-' {
			return fmt.Errorf("username contains invalid character: %c", r)
		}
	}
	return nil
}

// ValidateEmail checks that an email address is syntactically valid. It uses
// net/mail.ParseAddress for RFC 5322 compliance and additionally requires the
// domain to contain a dot, so bare hostnames (for example "test@") and inputs
// with no "@" at all (for example "notanemail") are rejected.
//
// To stay in parity with the client validator
// (/^[^\s@]+@[^\s@]+\.[^\s@]+$/), it also rejects the RFC 5322 name-addr form
// ("User <user@example.com>") and any surrounding whitespace, since the
// handlers store the raw input. Only a bare, untrimmed local@domain address
// is accepted.
func ValidateEmail(email string) error {
	addr, err := mail.ParseAddress(email)
	if err != nil {
		return fmt.Errorf("invalid email address")
	}
	// Reject the name-addr form ("User <user@example.com>") and any leading
	// or trailing whitespace: the input must be exactly the parsed address.
	if addr.Name != "" || email != addr.Address {
		return fmt.Errorf("invalid email address")
	}
	// mail.ParseAddress guarantees a local@domain form on success, so the
	// substring after the final "@" is the domain. Require a dot in the
	// domain so bare hostnames (for example "test@") are rejected.
	domain := addr.Address[strings.LastIndex(addr.Address, "@")+1:]
	if !strings.Contains(domain, ".") {
		return fmt.Errorf("invalid email address")
	}
	return nil
}

// =============================================================================
// User Management
// =============================================================================

// scannable is an interface satisfied by both *sql.Row and *sql.Rows,
// allowing a single helper to scan user rows from either source.
type scannable interface {
	Scan(dest ...any) error
}

// scanUser scans a user row into a StoredUser. It handles the NullString
// conversion for display_name and email columns.
func scanUser(row scannable) (*StoredUser, error) {
	var user StoredUser
	var displayName sql.NullString
	var email sql.NullString
	var externalSubject sql.NullString
	err := row.Scan(&user.ID, &user.Username, &user.PasswordHash, &user.CreatedAt,
		&user.LastLogin, &user.Enabled, &user.Annotation, &displayName, &email,
		&user.FailedAttempts, &user.IsSuperuser, &user.IsServiceAccount,
		&user.AuthSource, &externalSubject)
	if err != nil {
		return nil, err
	}
	if displayName.Valid {
		user.DisplayName = displayName.String
	}
	if email.Valid {
		user.Email = email.String
	}
	if externalSubject.Valid {
		user.ExternalSubject = externalSubject.String
	}
	return &user, nil
}

// GetUser retrieves a user by username
func (s *AuthStore) GetUser(username string) (*StoredUser, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	row := s.db.QueryRow(
		`SELECT id, username, password_hash, created_at, last_login, enabled, annotation, display_name, email, failed_attempts, is_superuser, is_service_account, auth_source, external_subject
         FROM users WHERE username = ?`,
		username,
	)
	user, err := scanUser(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get user: %w", err)
	}

	return user, nil
}

// GetUserByID retrieves a user by their ID
func (s *AuthStore) GetUserByID(id int64) (*StoredUser, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	row := s.db.QueryRow(
		`SELECT id, username, password_hash, created_at, last_login, enabled, annotation, display_name, email, failed_attempts, is_superuser, is_service_account, auth_source, external_subject
         FROM users WHERE id = ?`,
		id,
	)
	user, err := scanUser(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get user by ID: %w", err)
	}

	return user, nil
}

// writePasswordHashLocked stores a new password hash, refusing the write
// to an account whose identity is not managed by this store. Without the
// refusal a chosen hash can be written onto a federated account, where it
// lies dormant until UnlinkFederatedIdentity with -restore-password puts
// auth_source back to local and makes it live. The invariant that only a
// local account has a usable password already governs AuthenticateUser,
// so it belongs at the store boundary rather than in each caller.
//
// The auth_source condition is on the UPDATE itself, not on a SELECT that
// ran beforehand, which is the technique LinkFederatedIdentity uses. The
// alternative, checking first and writing afterwards, leaves a window
// spanning the bcrypt computation at cost 12, which is hundreds of
// milliseconds, during which the CLI in another process sharing auth.db
// can link the account; the hash would then land on a federated account
// after all. s.mu does not help, because the CLI is another process.
//
// A missing user is not an error here: the update matches no row, which
// is the behavior callers already rely on. A reason for a refused write
// is therefore looked up only after the write has matched nothing.
//
// s.mu must be held by the caller.
func (s *AuthStore) writePasswordHashLocked(exec sqlExecer, username string, hash []byte) error {
	result, err := exec.Exec(
		"UPDATE users SET password_hash = ? WHERE username = ? AND auth_source = ?",
		string(hash), username, AuthSourceLocal)
	if err != nil {
		return fmt.Errorf("failed to update password: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to confirm the password update for %s: %w", username, err)
	}
	if affected > 0 {
		return nil
	}

	// Nothing matched: either there is no such user, which callers treat
	// as no change rather than an error, or the account is not local.
	var authSource string
	err = exec.QueryRow("SELECT auth_source FROM users WHERE username = ?", username).Scan(&authSource)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to check authentication source: %w", err)
	}
	return invalidInput(fmt.Errorf(
		"cannot set a password for %s: the account signs in through an identity provider "+
			"(auth source %q), so it has no password to set; unlink the account first",
		username, authSource))
}

// sqlExecer is the slice of *sql.DB and *sql.Tx that writePasswordHashLocked
// needs, so the same guarded write serves both the plain and the
// transactional update paths.
type sqlExecer interface {
	Exec(query string, args ...any) (sql.Result, error)
	QueryRow(query string, args ...any) *sql.Row
}

// UserUpdate contains all fields that can be updated atomically for a user.
// Pointer fields are used to distinguish between "not provided" (nil) and
// "set to empty/zero value".
type UserUpdate struct {
	Password    *string // New password (will be hashed), nil = no change
	Annotation  *string // New annotation, nil = no change
	DisplayName *string // New display name, nil = no change
	Email       *string // New email, nil = no change
	Enabled     *bool   // New enabled status, nil = no change
	IsSuperuser *bool   // New superuser status, nil = no change
}

// ListUsers returns all users
func (s *AuthStore) ListUsers() ([]*StoredUser, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.db.Query(
		`SELECT id, username, password_hash, created_at, last_login, enabled, annotation, display_name, email, failed_attempts, is_superuser, is_service_account, auth_source, external_subject
         FROM users ORDER BY username`,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to list users: %w", err)
	}
	defer rows.Close()

	var users []*StoredUser
	for rows.Next() {
		user, err := scanUser(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to scan user: %w", err)
		}
		users = append(users, user)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating users: %w", err)
	}

	return users, nil
}

// ResetFailedAttempts resets the failed login attempts counter
func (s *AuthStore) ResetFailedAttempts(username string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	_, err := s.db.Exec("UPDATE users SET failed_attempts = 0 WHERE username = ?", username)
	return err
}

// =============================================================================
// User Authentication
// =============================================================================

// AuthenticateUser verifies credentials and returns a session token.
//
// The bcrypt comparison runs with no store lock held. It takes hundreds of
// milliseconds at the production cost and every login attempt pays for one,
// including attempts for unknown usernames, so holding s.mu across it would
// let a stream of unauthenticated login attempts stall every authenticated
// request, each of which takes s.mu to look up its user. The account is read
// under the read lock and compared unlocked, and the write lock is taken
// again only to count a failure and apply lockout, or to re-check the
// account and create the session.
func (s *AuthStore) AuthenticateUser(username, password string) (string, time.Time, error) {
	user, dummy, err := s.readLoginUser(username)

	if err == sql.ErrNoRows {
		// Perform a dummy bcrypt comparison to ensure consistent response
		// timing regardless of whether the username exists, preventing
		// user enumeration via timing side-channel. The dummy hash is at
		// production cost unless a test lowered it.
		//nolint:errcheck // Result is intentionally ignored
		compareHashAndPassword(dummy, []byte(password))
		return "", time.Time{}, errInvalidCredentials
	}
	if err != nil {
		return "", time.Time{}, fmt.Errorf("authentication error: %w", err)
	}

	// Service accounts cannot authenticate with password, and federated
	// accounts authenticate via their identity provider rather than a
	// password held in this store. Both are rejected with the same
	// opaque error the other failure paths use, so the endpoint does not
	// disclose which accounts are service accounts or federated, and both
	// burn a dummy bcrypt comparison before returning so that this path
	// takes the same time as the real password check below and the
	// ErrNoRows path above; without it, a federated or service-account
	// username would return measurably faster and be enumerable via
	// timing.
	if user.IsServiceAccount || user.AuthSource != AuthSourceLocal {
		if user.IsServiceAccount {
			log.Printf("[AUTH] Authentication failed for user %s: service account cannot use password login", username)
		} else {
			log.Printf("[AUTH] Authentication failed for user %s: identity is managed by %s", username, user.AuthSource)
		}
		//nolint:errcheck // Result is intentionally ignored
		compareHashAndPassword(dummy, []byte(password))
		return "", time.Time{}, errInvalidCredentials
	}

	if !user.Enabled {
		// Log the actual reason for audit purposes, but return generic error
		// to prevent user enumeration attacks
		log.Printf("[AUTH] Authentication failed for user %s: account is disabled", username)
		// Compare against the user's own hash and ignore the result, so
		// that a disabled account, including one locked out after too
		// many failed attempts, costs the same comparison as a wrong
		// password and cannot be told apart from it by timing.
		//nolint:errcheck // Result is intentionally ignored
		compareHashAndPassword([]byte(user.PasswordHash), []byte(password))
		return "", time.Time{}, errInvalidCredentials
	}

	// Verify password
	if err := compareHashAndPassword([]byte(user.PasswordHash), []byte(password)); err != nil {
		s.recordFailedLogin(user.ID, username)
		return "", time.Time{}, errInvalidCredentials
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// The account may have changed whilst bcrypt ran unlocked. Issue a
	// session only if it is still the same enabled local account holding
	// the hash the password was verified against, so a disable, delete,
	// lockout, password change or federation link in between refuses the
	// login.
	if !s.loginStillValidLocked(user) {
		log.Printf("[AUTH] Authentication failed for user %s: account changed during sign-in", username)
		return "", time.Time{}, errInvalidCredentials
	}
	if loginLockedHook != nil {
		loginLockedHook()
	}

	return s.createSessionForUserLocked(user.Username, user.ID)
}

// errInvalidCredentials is the one error every rejected login returns, so
// that the response does not reveal why the login failed.
var errInvalidCredentials = errors.New("invalid username or password")

// readLoginUser reads the account a login names, together with the
// timing-equalizer hash, under the read lock. The lock is released before
// it returns, so the caller's bcrypt comparison runs unlocked.
func (s *AuthStore) readLoginUser(username string) (StoredUser, []byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var user StoredUser
	err := s.db.QueryRow(
		`SELECT id, username, password_hash, enabled, failed_attempts, is_service_account, auth_source FROM users WHERE username = ?`,
		username,
	).Scan(&user.ID, &user.Username, &user.PasswordHash, &user.Enabled, &user.FailedAttempts, &user.IsServiceAccount, &user.AuthSource)
	return user, s.timingDummyHash(), err
}

// recordFailedLogin counts a wrong password against an enabled account and
// locks the account out once the count reaches the threshold. The increment
// is a single UPDATE that returns its own result, so concurrent wrong
// passwords for one account are all counted, and it matches only an
// enabled account, so once one attempt has locked the account out the
// attempts still in flight neither count nor lock it out again. The count
// is best effort, because authentication has already failed.
func (s *AuthStore) recordFailedLogin(userID int64, username string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if loginLockedHook != nil {
		loginLockedHook()
	}

	var attempts int
	err := s.db.QueryRow(
		"UPDATE users SET failed_attempts = failed_attempts + 1 WHERE id = ? AND enabled = TRUE RETURNING failed_attempts",
		userID,
	).Scan(&attempts)
	if err != nil {
		if err != sql.ErrNoRows {
			log.Printf("[AUTH] Failed to record a failed login for user %s: %v", username, err)
		}
		return
	}

	if s.maxFailedAttempts > 0 && attempts >= s.maxFailedAttempts {
		if s.disableForLockout(userID, username) {
			log.Printf("[AUTH] Account locked for user %s after %d failed attempts; invalidating sessions", username, attempts)
			s.InvalidateUserSessions(username)
		}
	}
}

// loginStillValidLocked re-reads the account a login verified and reports
// whether it may still be given a session: it must exist under the same id
// and username, be an enabled local account that is not a service account,
// and still hold the password hash the login was checked against. A read
// error refuses the login. s.mu must be held.
func (s *AuthStore) loginStillValidLocked(verified StoredUser) bool {
	var current StoredUser
	err := s.db.QueryRow(
		`SELECT username, password_hash, enabled, is_service_account, auth_source FROM users WHERE id = ?`,
		verified.ID,
	).Scan(&current.Username, &current.PasswordHash, &current.Enabled, &current.IsServiceAccount, &current.AuthSource)
	if err != nil {
		if err != sql.ErrNoRows {
			log.Printf("[AUTH] Failed to re-read user %s before creating a session: %v", verified.Username, err)
		}
		return false
	}
	return current.Username == verified.Username &&
		current.PasswordHash == verified.PasswordHash &&
		current.Enabled &&
		!current.IsServiceAccount &&
		current.AuthSource == AuthSourceLocal
}

// ValidateSessionToken checks if a session token is valid.
// Uses token hashing to prevent timing attacks - the hash lookup has
// consistent timing regardless of whether the token exists.
func (s *AuthStore) ValidateSessionToken(token string) (string, error) {
	// Hash the token first for constant-time lookup
	tokenHash := GetTokenHashByRawToken(token)

	value, ok := s.sessions.Load(tokenHash)
	if !ok {
		return "", fmt.Errorf("invalid session token")
	}

	session, ok := value.(*SessionInfo)
	if !ok {
		return "", fmt.Errorf("invalid session data")
	}
	if session.ExpiresAt.Before(time.Now()) {
		// A federated session that has reached its ID token's expiry is
		// extended only by the identity provider agreeing to refresh it;
		// every other expired session simply ends.
		refreshed, err := s.refreshFederatedSession(tokenHash, session)
		if err != nil {
			return "", err
		}
		session = refreshed
	}

	// Verify user is still enabled. The session is dropped on either
	// failure below, so that a caller whose privileges cannot be verified
	// is refused; the two are logged differently, because an account that
	// has gone is expected and a database that cannot be read is an
	// incident, and the latter also carries ErrAuthStoreUnavailable.
	user, err := s.GetUser(session.Username)
	if err != nil {
		//nolint:gosec // G706: both values passed through logging.SanitizeForLog
		log.Printf("[AUTH] Session validation failed for user %s: the authentication database could not be read: %s",
			logging.SanitizeForLog(session.Username), logging.SanitizeForLog(err.Error()))
		s.sessions.Delete(tokenHash)
		return "", fmt.Errorf("invalid session token: %w", ErrAuthStoreUnavailable)
	}
	if user == nil {
		//nolint:gosec // G706: username passed through logging.SanitizeForLog
		log.Printf("[AUTH] Session validation failed for user %s: account no longer exists",
			logging.SanitizeForLog(session.Username))
		s.sessions.Delete(tokenHash)
		return "", fmt.Errorf("invalid session token")
	}
	if !user.Enabled {
		// Log the actual reason for audit purposes, but return generic error
		// to prevent user enumeration attacks
		log.Printf("[AUTH] Session validation failed for user %s: account is disabled", logging.SanitizeForLog(session.Username)) //nolint:gosec // G706: username passed through logging.SanitizeForLog
		s.sessions.Delete(tokenHash)
		return "", fmt.Errorf("invalid session token")
	}

	return session.Username, nil
}

// InvalidateSession removes a session token
func (s *AuthStore) InvalidateSession(token string) {
	s.sessions.Delete(GetTokenHashByRawToken(token))
}

// InvalidateUserSessions removes all active sessions for a given username.
// It is called after every change to how an account authenticates: a password
// change, a lockout, a disable or delete, and the linking or unlinking of a
// federated identity. A session outlives all of those on its own, because
// ValidateSessionToken re-reads only enabled, so nothing but this stops a
// session minted under the old credential from running to its expiry.
func (s *AuthStore) InvalidateUserSessions(username string) {
	count := 0
	s.sessions.Range(func(key, value any) bool {
		session, ok := value.(*SessionInfo)
		if ok && session.Username == username {
			s.sessions.Delete(key)
			count++
		}
		return true
	})
	if count > 0 {
		log.Printf("[AUTH] Invalidated %d active session(s) for user %s due to a credential change", count, username)
	}
}

// StartSessionCleanup starts a background goroutine that periodically
// sweeps expired sessions from the in-memory session store. Call
// StopSessionCleanup (or Close) to terminate the goroutine.
func (s *AuthStore) StartSessionCleanup(interval time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Prevent double-start
	if s.sessionCleanupStop != nil {
		return
	}
	stop := make(chan struct{})
	s.sessionCleanupStop = stop

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				s.sweepExpiredSessions(time.Now())
			case <-stop:
				return
			}
		}
	}()
}

// StopSessionCleanup terminates the background session cleanup goroutine
// started by StartSessionCleanup. It is safe to call multiple times.
func (s *AuthStore) StopSessionCleanup() {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.sessionCleanupStop != nil {
		close(s.sessionCleanupStop)
		s.sessionCleanupStop = nil
	}
}

// =============================================================================
// Token Management
// =============================================================================

// createToken creates a token owned by the specified user, returning the
// raw token (only shown once) and the stored token info. If
// requestedExpiry is nil, superusers get no expiry while non-superusers
// are subject to the configured maxUserTokenDays limit.
//
// It records the token.create event in the
// same transaction. The event names the owner, the expiry and the
// annotation; it never carries the raw token, its hash or any prefix of
// either, because the audit log is readable by anyone who can read the
// log and a token is a bearer credential.
//
// When callerIsSuperuser is false it refuses, with
// ErrSuperuserTargetForbidden, to mint a token for an owner who is a
// superuser when the transaction reads the owner. A superuser's unscoped
// token carries the role, so reading the flag here rather than before
// the call means an owner promoted in between is still refused (issue
// #607), and the expiry cap below is decided on the same row.
//
// owner refuses, with ErrTokenNotOwned, an owner whose id, read in the
// same transaction, is not the guard's own user (issue #522). A handler
// checks the owner's name first, but a user deleted and recreated under
// that name in between would otherwise receive the token.
//
// Last it refuses, with ErrFederatedAPITokensDisabled, an owner who
// signs in through an identity provider while allow_api_tokens is off
// (issue #742), whoever the caller is.
func (s *AuthStore) createToken(actor Actor, ownerUsername, annotation string,
	requestedExpiry *time.Time, callerIsSuperuser bool,
	owner TokenOwnerGuard) (raw string, stored *StoredToken, err error) {

	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return "", nil, fmt.Errorf("failed to begin transaction: %w", err)
	}
	target := &auditTarget{
		action:     "token.create",
		targetType: "token",
		targetName: annotation,
	}
	defer func() {
		if err != nil {
			s.failAudit(tx, actor, target, err)
		}
	}()

	// Look up the user to get their ID and superuser status
	var userID int64
	var isSuperuser bool
	var authSource string
	lookupErr := tx.QueryRow(
		"SELECT id, is_superuser, auth_source FROM users WHERE username = ?",
		ownerUsername,
	).Scan(&userID, &isSuperuser, &authSource)
	if errors.Is(lookupErr, sql.ErrNoRows) {
		err = fmt.Errorf("user '%s' not found", ownerUsername)
		return "", nil, err
	}
	if lookupErr != nil {
		err = fmt.Errorf("failed to get user: %w", lookupErr)
		return "", nil, err
	}
	if isSuperuser && !callerIsSuperuser {
		err = ErrSuperuserTargetForbidden
		return "", nil, err
	}
	if !owner.anyOwner && userID != owner.callerUserID {
		err = ErrTokenNotOwned
		return "", nil, err
	}
	if !s.APITokensAllowedFor(authSource) {
		err = ErrFederatedAPITokensDisabled
		return "", nil, err
	}

	// Calculate expiry
	var expiry *time.Time
	if requestedExpiry != nil {
		expiry = requestedExpiry
	} else if !isSuperuser && s.maxUserTokenDays > 0 {
		// Non-superuser with no explicit expiry: enforce max token lifetime
		exp := time.Now().AddDate(0, 0, s.maxUserTokenDays)
		expiry = &exp
	}
	// else: superuser with no explicit expiry gets no expiry (unlimited)

	// Generate random token
	tokenBytes := make([]byte, sessionTokenBytes)
	if _, randErr := rand.Read(tokenBytes); randErr != nil {
		err = fmt.Errorf("failed to generate token: %w", randErr)
		return "", nil, err
	}
	rawToken := base64.URLEncoding.EncodeToString(tokenBytes)

	// Hash the token for storage
	hash := sha256.Sum256([]byte(rawToken))
	tokenHash := hex.EncodeToString(hash[:])

	// Insert into database
	result, execErr := tx.Exec(
		`INSERT INTO tokens (token_hash, owner_id, expires_at, annotation)
         VALUES (?, ?, ?, ?)`,
		tokenHash, userID, expiry, annotation,
	)
	if execErr != nil {
		err = fmt.Errorf("failed to create token: %w", execErr)
		return "", nil, err
	}

	//nolint:errcheck // SQLite always supports LastInsertId
	id, _ := result.LastInsertId()
	target.targetID = &id

	if auditErr := s.recordAudit(tx, newEvent(actor, "token.create", "token",
		&id, annotation, map[string]any{
			"owner":      ownerUsername,
			"expires_at": expiry,
			"annotation": annotation,
		})); auditErr != nil {
		err = auditErr
		return "", nil, err
	}

	if err = tx.Commit(); err != nil {
		err = fmt.Errorf("failed to commit transaction: %w", err)
		return "", nil, err
	}

	token := &StoredToken{
		ID:         id,
		TokenHash:  tokenHash,
		OwnerID:    userID,
		ExpiresAt:  expiry,
		Annotation: annotation,
		CreatedAt:  time.Now(),
	}

	return rawToken, token, nil
}

// ListUserTokens lists all tokens owned by a user
func (s *AuthStore) ListUserTokens(username string) ([]*StoredToken, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.db.Query(
		`SELECT t.id, t.token_hash, t.owner_id, t.expires_at, t.annotation, t.created_at, t.database
         FROM tokens t
         JOIN users u ON t.owner_id = u.id
         WHERE u.username = ?
         ORDER BY t.created_at DESC`,
		username,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to list user tokens: %w", err)
	}
	defer rows.Close()

	return s.scanTokens(rows)
}

// =============================================================================
// Token Validation (all token types)
// =============================================================================

// validateToken does ValidateToken's work under the store's read lock,
// returning, for a token refused because its owner is federated, what
// ValidateToken needs to audit the refusal once the lock is released.
func (s *AuthStore) validateToken(rawToken string) (*StoredToken,
	*federatedTokenRefusal, error) {

	s.mu.RLock()
	defer s.mu.RUnlock()

	// Hash the provided token
	hash := sha256.Sum256([]byte(rawToken))
	tokenHash := hex.EncodeToString(hash[:])

	var token StoredToken
	var annotation sql.NullString
	var database sql.NullString
	err := s.db.QueryRow(
		`SELECT id, token_hash, owner_id, expires_at, annotation, created_at, database
         FROM tokens WHERE token_hash = ?`,
		tokenHash,
	).Scan(&token.ID, &token.TokenHash, &token.OwnerID,
		&token.ExpiresAt, &annotation, &token.CreatedAt, &database)

	if err == sql.ErrNoRows {
		return nil, nil, fmt.Errorf("invalid token")
	}
	if err != nil {
		// A database failure is not a bad token. It is logged, because
		// every caller answers 401 either way and a run of refused
		// requests needs something to correlate with, and it carries
		// ErrAuthStoreUnavailable so that AuthenticateRequest can tell
		// the two apart.
		//nolint:gosec // G706: error text passed through logging.SanitizeForLog
		log.Printf("[AUTH] Token validation failed: the authentication database could not be read: %s",
			logging.SanitizeForLog(err.Error()))
		return nil, nil, fmt.Errorf("token validation error: %w: %w", ErrAuthStoreUnavailable, err)
	}
	if annotation.Valid {
		token.Annotation = annotation.String
	}
	if database.Valid {
		token.Database = database.String
	}

	// Check expiration
	if token.ExpiresAt != nil && token.ExpiresAt.Before(time.Now()) {
		return nil, nil, fmt.Errorf("token has expired")
	}

	// Verify the owning user is still enabled, and may own tokens. An
	// owner row that cannot be read is a database failure, reported and
	// logged as such; an owner that is missing or disabled is a refused
	// token.
	refusal, err := s.checkTokenOwner(&token)
	if err != nil {
		return nil, refusal, err
	}

	return &token, nil, nil
}

// =============================================================================
// Token Management (for CLI commands)
// =============================================================================

// ListAllTokens lists all tokens
func (s *AuthStore) ListAllTokens() ([]*StoredToken, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.db.Query(
		`SELECT id, token_hash, owner_id, expires_at, annotation, created_at, database
         FROM tokens ORDER BY created_at DESC`,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to list tokens: %w", err)
	}
	defer rows.Close()

	return s.scanTokens(rows)
}

// deleteToken deletes a token by ID or hash prefix (no owner check) and
// removes every row that references that token in a single atomic
// transaction: its connection scope, MCP scope, admin scope, and the
// connection_sessions row keyed on its token_hash.
//
// With PRAGMA foreign_keys = ON enabled in NewAuthStore, the scope rows
// would cascade via ON DELETE CASCADE. These explicit deletes are
// intentionally kept as defense in depth and also clean up
// connection_sessions, which references token_hash without an FK.
//
// When
// superuserOwnerAllowed is false it refuses, with
// ErrSuperuserTargetForbidden, to delete a token whose owner is a
// superuser when the delete's transaction reads the owner (see
// guardSuperuserOwnedTokenTx).
func (s *AuthStore) deleteToken(actor Actor, identifier string,
	superuserOwnerAllowed bool) error {

	s.mu.Lock()
	defer s.mu.Unlock()

	// Try by exact ID first. The callers pass strings, and the tokens
	// table id column is INTEGER, so SQLite will coerce the string
	// safely. A non-numeric identifier matches nothing here and falls
	// through to the hash-prefix branch below. Only a miss falls through.
	// Any other outcome is final, a refusal or a failure after the token
	// matched included: trying the identifier as a hash prefix as well
	// could only delete something the caller did not name, and would end
	// in a "token not found" that hides the real failure.
	err := s.deleteTokensByFilter(actor, "id = ?", []any{identifier},
		superuserOwnerAllowed)
	if !errors.Is(err, errTokenFilterNoMatch) {
		return err
	}

	// Try by hash prefix. Require at least 8 characters to avoid
	// matching a huge swath of tokens on short inputs.
	if len(identifier) >= 8 {
		err = s.deleteTokensByFilter(
			actor, "token_hash LIKE ?", []any{identifier + "%"},
			superuserOwnerAllowed,
		)
		if !errors.Is(err, errTokenFilterNoMatch) {
			return err
		}
	}

	// Both probes missed. A numeric identifier names a token id the
	// caller believed in, so the miss is recorded against that id; a
	// hash-prefix identifier names no id to attribute the failure to
	// and so leaves no event.
	err = fmt.Errorf("token not found")
	if id, parseErr := strconv.ParseInt(identifier, 10, 64); parseErr == nil {
		s.recordFailure(actor, "token.delete", "token", &id, "", err)
	}

	return err
}

// deleteTokensByFilter deletes every token matched by the supplied
// WHERE clause along with every row that references those tokens,
// atomically, recording one token.delete event per matched token in the
// same transaction. The whereClause is embedded in "SELECT id FROM
// tokens WHERE <clause>", so it must not contain user-supplied text;
// all dynamic values belong in the args slice. A filter that matches no
// rows returns errTokenFilterNoMatch, so callers can chain filters, and
// records no failure event, because DeleteToken chains two filters of
// which the first routinely matches nothing and a failure event for
// each probe would be noise. When
// superuserOwnerAllowed is false, a match owned by a superuser refuses
// the whole delete with ErrSuperuserTargetForbidden.
func (s *AuthStore) deleteTokensByFilter(actor Actor, whereClause string,
	args []any, superuserOwnerAllowed bool) (err error) {

	tx, beginErr := s.db.Begin()
	if beginErr != nil {
		return fmt.Errorf("failed to begin transaction: %w", beginErr)
	}

	// Until a token matches, a failure has no target to be recorded
	// against.
	var target *auditTarget
	defer func() {
		if err != nil {
			s.failAudit(tx, actor, target, err)
		}
	}()

	matches, matchErr := matchedTokenRefsTx(tx, whereClause, args)
	if matchErr != nil {
		err = matchErr
		return err
	}

	if len(matches) == 0 {
		err = errTokenFilterNoMatch
		return err
	}

	// Attribute any failure from here on to the first matched token.
	target = firstMatchTarget(tx, matches[0].id)

	for _, match := range matches {
		if guardErr := guardSuperuserOwnedTokenTx(tx, match.id,
			superuserOwnerAllowed); guardErr != nil {
			err = guardErr
			return err
		}
	}

	// Capture the before state of every matched token, scopes included,
	// while the rows are still there to read.
	snapshots, snapErr := tokenDeleteSnapshotsTx(tx, matches)
	if snapErr != nil {
		err = snapErr
		return err
	}

	if depErr := deleteTokenDependentsTx(tx, matches); depErr != nil {
		err = depErr
		return err
	}

	// Delete the token rows themselves.
	//nolint:gosec // whereClause is a static SQL fragment from callers in this package
	deleteStmt := "DELETE FROM tokens WHERE " + whereClause
	if _, execErr := tx.Exec(deleteStmt, args...); execErr != nil {
		err = fmt.Errorf("failed to delete tokens: %w", execErr)
		return err
	}

	if auditErr := s.recordTokenDeletions(tx, actor, snapshots); auditErr != nil {
		err = auditErr
		return err
	}

	if commitErr := tx.Commit(); commitErr != nil {
		err = fmt.Errorf("failed to commit token deletion: %w", commitErr)
		return err
	}

	return nil
}

// tokenRef identifies one matched token by id and by the raw hash the
// connection_sessions rows are keyed on.
type tokenRef struct {
	id   int64
	hash string
}

// matchedTokenRefsTx collects the set of (id, token_hash) pairs matched
// by the filter. We need token_hash so we can clean up
// connection_sessions rows, which are keyed on the raw hash and have no
// declared FK. The whereClause carries the same no-user-text contract
// as deleteTokensByFilter's.
func matchedTokenRefsTx(tx *sql.Tx, whereClause string, args []any) ([]tokenRef,
	error) {

	//nolint:gosec // whereClause is a static SQL fragment from callers in this package
	selectStmt := "SELECT id, token_hash FROM tokens WHERE " + whereClause
	rows, queryErr := tx.Query(selectStmt, args...)
	if queryErr != nil {
		return nil, fmt.Errorf("failed to query tokens: %w", queryErr)
	}
	defer rows.Close()

	var matches []tokenRef
	for rows.Next() {
		var ref tokenRef
		if scanErr := rows.Scan(&ref.id, &ref.hash); scanErr != nil {
			return nil, fmt.Errorf("failed to scan token row: %w", scanErr)
		}
		matches = append(matches, ref)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return nil, fmt.Errorf("error iterating tokens: %w", rowsErr)
	}

	return matches, nil
}

// errTokenFilterNoMatch is the error deleteTokensByFilter returns when
// its filter matches no token. Callers test for it with errors.Is, so an
// unrelated error with the same text does not count as a miss.
var errTokenFilterNoMatch = errors.New("token not found")

// firstMatchTarget builds the audit target a failure is attributed to
// once at least one token has matched the filter.
func firstMatchTarget(tx *sql.Tx, id int64) *auditTarget {
	target := &auditTarget{
		action:     "token.delete",
		targetType: "token",
		targetID:   &id,
	}
	if annotation, ok := tokenAnnotationTx(tx, id); ok {
		target.targetName = annotation
	}

	return target
}

// tokenDeleteSnapshotsTx captures the before state of every matched
// token, scopes included, while the rows are still there to read.
func tokenDeleteSnapshotsTx(tx *sql.Tx, matches []tokenRef) (
	[]tokenDeleteSnapshot, error) {

	snapshots := make([]tokenDeleteSnapshot, 0, len(matches))
	for _, ref := range matches {
		snap, snapErr := tokenSnapshotTx(tx, ref.id)
		if snapErr != nil {
			return nil, fmt.Errorf("failed to read token: %w", snapErr)
		}
		scopes, scopeErr := tokenScopesTx(tx, ref.id)
		if scopeErr != nil {
			return nil, scopeErr
		}
		snapshots = append(snapshots, tokenDeleteSnapshot{
			tokenSnapshot: snap,
			tokenScopes:   scopes,
		})
	}

	return snapshots, nil
}

// deleteTokenDependentsTx removes the per-token scope rows explicitly
// (defense in depth; FK cascades would handle this when the pragma is
// on) along with the connection_sessions row keyed on each token hash.
func deleteTokenDependentsTx(tx *sql.Tx, matches []tokenRef) error {
	scopeTables := []string{
		"token_connection_scope",
		"token_mcp_scope",
		"token_admin_scope",
	}
	for _, ref := range matches {
		for _, table := range scopeTables {
			//nolint:gosec // table name is from a static allow-list above
			stmt := "DELETE FROM " + table + " WHERE token_id = ?"
			if _, err := tx.Exec(stmt, ref.id); err != nil {
				return fmt.Errorf("failed to delete %s rows: %w", table, err)
			}
		}
		// Clear the connection_sessions row keyed on this hash.
		if _, err := tx.Exec(
			"DELETE FROM connection_sessions WHERE token_hash = ?", ref.hash,
		); err != nil {
			return fmt.Errorf("failed to delete connection session: %w", err)
		}
	}

	return nil
}

// recordTokenDeletions records one event per deleted token, so that a
// hash-prefix filter matching several tokens leaves a row for each of
// them.
func (s *AuthStore) recordTokenDeletions(tx *sql.Tx, actor Actor,
	snapshots []tokenDeleteSnapshot) error {

	for i := range snapshots {
		snap := snapshots[i]
		if auditErr := s.recordAudit(tx, newEvent(actor, "token.delete", "token",
			&snap.ID, snap.Annotation,
			map[string]any{"before": snap})); auditErr != nil {
			return auditErr
		}
	}

	return nil
}

// CleanupExpiredTokens removes all expired tokens
// Returns the number of tokens removed and their hashes
func (s *AuthStore) CleanupExpiredTokens() (int, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Get hashes of expired tokens before deletion (for connection cleanup)
	rows, err := s.db.Query(
		"SELECT token_hash FROM tokens WHERE expires_at IS NOT NULL AND expires_at < ?",
		time.Now(),
	)
	if err != nil {
		return 0, nil
	}

	var hashes []string
	for rows.Next() {
		var hash string
		if err := rows.Scan(&hash); err == nil {
			hashes = append(hashes, hash)
		}
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		log.Printf("[AUTH] Error iterating expired token rows: %v", rowsErr)
	}
	rows.Close()

	// Delete expired tokens
	result, err := s.db.Exec(
		"DELETE FROM tokens WHERE expires_at IS NOT NULL AND expires_at < ?",
		time.Now(),
	)
	if err != nil {
		log.Printf("[AUTH] Failed to delete expired tokens: %v", err)
		return 0, nil
	}

	//nolint:errcheck // RowsAffected error non-critical for cleanup count
	count, _ := result.RowsAffected()
	return int(count), hashes
}

// scanTokens is a helper to scan token rows
func (s *AuthStore) scanTokens(rows *sql.Rows) ([]*StoredToken, error) {
	var tokens []*StoredToken
	for rows.Next() {
		var token StoredToken
		var annotation sql.NullString
		var database sql.NullString
		if err := rows.Scan(&token.ID, &token.TokenHash, &token.OwnerID,
			&token.ExpiresAt, &annotation, &token.CreatedAt, &database); err != nil {
			return nil, fmt.Errorf("failed to scan token: %w", err)
		}
		if annotation.Valid {
			token.Annotation = annotation.String
		}
		if database.Valid {
			token.Database = database.String
		}
		tokens = append(tokens, &token)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating tokens: %w", err)
	}

	return tokens, nil
}

// GetTokenHashByRawToken returns the hash for a raw token (for connection lookup)
func GetTokenHashByRawToken(rawToken string) string {
	hash := sha256.Sum256([]byte(rawToken))
	return hex.EncodeToString(hash[:])
}

// UserCount returns the number of users in the store
func (s *AuthStore) UserCount() int {
	var count int
	//nolint:errcheck // Returns 0 on error, which is acceptable
	s.db.QueryRow("SELECT COUNT(*) FROM users").Scan(&count)
	return count
}

// TokenCount returns the number of tokens in the store
func (s *AuthStore) TokenCount() int {
	var count int
	//nolint:errcheck // Returns 0 on error, which is acceptable
	s.db.QueryRow("SELECT COUNT(*) FROM tokens").Scan(&count)
	return count
}

// GetCounts returns the number of users and tokens
func (s *AuthStore) GetCounts() (int, int) {
	return s.UserCount(), s.TokenCount()
}

// =============================================================================
// Connection Session Management
// =============================================================================

// SetConnectionSession sets the selected database connection for a token
func (s *AuthStore) SetConnectionSession(tokenHash string, connectionID int, databaseName *string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	_, err := s.db.Exec(`
        INSERT INTO connection_sessions (token_hash, connection_id, database_name, updated_at)
        VALUES (?, ?, ?, CURRENT_TIMESTAMP)
        ON CONFLICT(token_hash) DO UPDATE SET
            connection_id = excluded.connection_id,
            database_name = excluded.database_name,
            updated_at = CURRENT_TIMESTAMP
    `, tokenHash, connectionID, databaseName)

	if err != nil {
		return fmt.Errorf("failed to set connection session: %w", err)
	}

	return nil
}

// GetConnectionSession returns the selected database connection for a token
func (s *AuthStore) GetConnectionSession(tokenHash string) (*ConnectionSession, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var session ConnectionSession
	session.TokenHash = tokenHash

	err := s.db.QueryRow(`
        SELECT connection_id, database_name
        FROM connection_sessions
        WHERE token_hash = ?
    `, tokenHash).Scan(&session.ConnectionID, &session.DatabaseName)

	if err == sql.ErrNoRows {
		return nil, nil // No session set
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get connection session: %w", err)
	}

	return &session, nil
}

// ClearConnectionSession clears the selected database connection for a token
func (s *AuthStore) ClearConnectionSession(tokenHash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	_, err := s.db.Exec("DELETE FROM connection_sessions WHERE token_hash = ?", tokenHash)
	if err != nil {
		return fmt.Errorf("failed to clear connection session: %w", err)
	}

	return nil
}

// ClearAllConnectionSessions clears all connection sessions (for cleanup)
func (s *AuthStore) ClearAllConnectionSessions() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	_, err := s.db.Exec("DELETE FROM connection_sessions")
	if err != nil {
		return fmt.Errorf("failed to clear all connection sessions: %w", err)
	}

	return nil
}
