/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgedge/ai-workbench/pkg/crypto"
	"github.com/pgedge/ai-workbench/server/internal/auth"
	"github.com/pgedge/ai-workbench/server/internal/database"
)

// queryExecTestSchema creates the connections table executeQuery reads to
// find the monitored server it should run the statements against. The
// column list matches the production schema for the columns
// GetConnectionWithPassword scans.
const queryExecTestSchema = `
DROP TABLE IF EXISTS connections CASCADE;

CREATE TABLE connections (
    deleted_at TIMESTAMPTZ,
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    id SERIAL PRIMARY KEY,
    name VARCHAR(255) NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    host VARCHAR(255) NOT NULL DEFAULT '',
    hostaddr VARCHAR(255),
    port INTEGER NOT NULL DEFAULT 5432,
    database_name VARCHAR(255) NOT NULL DEFAULT '',
    username VARCHAR(255) NOT NULL DEFAULT '',
    password_encrypted TEXT,
    sslmode VARCHAR(32),
    sslcert TEXT,
    sslkey TEXT,
    sslrootcert TEXT,
    owner_username VARCHAR(255),
    owner_token VARCHAR(255),
    is_monitored BOOLEAN NOT NULL DEFAULT TRUE,
    is_shared BOOLEAN NOT NULL DEFAULT FALSE,
    membership_source VARCHAR(16) NOT NULL DEFAULT 'auto',
    cluster_id INTEGER,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);
`

const queryExecTestTeardown = `
DROP TABLE IF EXISTS connections CASCADE;
DROP TABLE IF EXISTS query_exec_write_target CASCADE;
`

// queryExecTestSecret is a fixed 32-byte server secret so the stored
// connection password round-trips through the encrypt/decrypt path the
// handler uses.
const queryExecTestSecret = "test-server-secret-32-bytes-long!"

// queryExecTestTarget holds the parsed pieces of the test connection
// string, so the seeded connection row points back at the same instance
// the test itself is using. The password matters: CI authenticates with
// one, whilst a loopback development server may use trust.
type queryExecTestTarget struct {
	host     string
	port     int
	database string
	username string
	password string
}

// newQueryExecTestHandler wires a ConnectionHandler to the
// TEST_AI_WORKBENCH_SERVER Postgres instance. A nil auth store grants
// both read and write access, so the tests exercise the handler body
// rather than the RBAC gate.
func newQueryExecTestHandler(
	t *testing.T,
) (*ConnectionHandler, *pgxpool.Pool, queryExecTestTarget, func()) {
	t.Helper()

	if os.Getenv("SKIP_DB_TESTS") != "" {
		t.Skip("Skipping database test (SKIP_DB_TESTS is set)")
	}
	connStr := os.Getenv("TEST_AI_WORKBENCH_SERVER")
	if connStr == "" {
		t.Skip("TEST_AI_WORKBENCH_SERVER not set, skipping database test")
	}

	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(connStr)
	if err != nil {
		t.Skipf("Could not parse test database connection string: %v", err)
	}
	target := queryExecTestTarget{
		host:     cfg.ConnConfig.Host,
		port:     int(cfg.ConnConfig.Port),
		database: cfg.ConnConfig.Database,
		username: cfg.ConnConfig.User,
		password: cfg.ConnConfig.Password,
	}

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Skipf("Could not connect to test database: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Skipf("Test database ping failed: %v", err)
	}
	if _, err := pool.Exec(ctx, queryExecTestSchema); err != nil {
		pool.Close()
		t.Fatalf("Failed to create query execution test schema: %v", err)
	}

	handler := NewConnectionHandlerWithSecurity(
		database.NewTestDatastoreWithSecret(pool, queryExecTestSecret),
		nil, newTestRBACChecker(t), false, nil, nil)

	cleanup := func() {
		_, _ = pool.Exec(context.Background(), queryExecTestTeardown)
		pool.Close()
	}
	return handler, pool, target, cleanup
}

// seedQueryExecConnection inserts a connection row pointing at the given
// host and port and returns its ID. The target's password is stored
// encrypted, exactly as the production create path stores it, so the
// handler exercises the decrypt step too. A target with no password
// (loopback trust) stores NULL instead.
func seedQueryExecConnection(
	t *testing.T,
	pool *pgxpool.Pool,
	target queryExecTestTarget,
	host string,
	port int,
) int {
	t.Helper()

	var encrypted *string
	if target.password != "" {
		value, err := crypto.EncryptPassword(target.password, queryExecTestSecret)
		if err != nil {
			t.Fatalf("Failed to encrypt the test password: %v", err)
		}
		encrypted = &value
	}

	var id int
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO connections
			(name, host, port, database_name, username, password_encrypted,
			 sslmode)
		VALUES ('query-exec-test', $1, $2, $3, $4, $5, 'disable')
		RETURNING id
	`, host, port, target.database, target.username, encrypted).
		Scan(&id); err != nil {
		t.Fatalf("Failed to insert connection: %v", err)
	}
	return id
}

// postQuery drives executeQuery with the given request body. The request
// is marked superuser, so it passes the RBAC gate on a real test auth
// store.
func postQuery(
	t *testing.T,
	h *ConnectionHandler,
	connID int,
	body string,
) *httptest.ResponseRecorder {
	t.Helper()

	req := withSuperuser(httptest.NewRequest(http.MethodPost,
		"/api/v1/connections/1/query", strings.NewReader(body)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	h.executeQuery(rec, req, connID)
	return rec
}

// decodeMultiQuery decodes an executeQuery response body.
func decodeMultiQuery(t *testing.T, rec *httptest.ResponseRecorder) multiQueryResponse {
	t.Helper()
	var resp multiQueryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to decode query response: %v (body %q)",
			err, rec.Body.String())
	}
	return resp
}

// TestExecuteQuery_ReadOnlyPathCommitsAndReleases covers the read-only
// branch, where the deferred rollback converted for issue #381 lives. The
// statements commit, so the rollback is the no-op case; the assertions
// confirm the handler still answers with the rows and leaves nothing
// behind.
func TestExecuteQuery_ReadOnlyPathCommitsAndReleases(t *testing.T) {
	h, pool, target, cleanup := newQueryExecTestHandler(t)
	defer cleanup()

	connID := seedQueryExecConnection(t, pool, target, target.host, target.port)

	rec := postQuery(t, h, connID,
		`{"query":"SELECT 1 AS one; SELECT 2 AS two;"}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body %q)",
			rec.Code, http.StatusOK, rec.Body.String())
	}

	resp := decodeMultiQuery(t, rec)
	if resp.TotalStatements != 2 {
		t.Errorf("total statements = %d, want 2", resp.TotalStatements)
	}
	if len(resp.Results) != 2 {
		t.Fatalf("results = %d, want 2", len(resp.Results))
	}
	if resp.Results[0].Error != "" {
		t.Errorf("first statement error = %q, want none", resp.Results[0].Error)
	}
	if len(resp.Results[0].Rows) != 1 || resp.Results[0].Rows[0][0] != "1" {
		t.Errorf("first statement rows = %v, want [[1]]", resp.Results[0].Rows)
	}
	if resp.RequiresConfirmation {
		t.Error("a read-only request must not require confirmation")
	}
}

// TestExecuteQuery_ReadOnlyFailureRollsBack covers the aborted read-only
// transaction: the first statement fails, so the handler skips the commit
// and the deferred rollback unwinds the transaction. The pooled
// datastore connection must be unaffected, and a subsequent query on the
// same handler must still succeed.
func TestExecuteQuery_ReadOnlyFailureRollsBack(t *testing.T) {
	h, pool, target, cleanup := newQueryExecTestHandler(t)
	defer cleanup()

	connID := seedQueryExecConnection(t, pool, target, target.host, target.port)

	rec := postQuery(t, h, connID,
		`{"query":"SELECT * FROM no_such_table_for_issue_381; SELECT 1;"}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body %q)",
			rec.Code, http.StatusOK, rec.Body.String())
	}

	resp := decodeMultiQuery(t, rec)
	if len(resp.Results) != 1 {
		t.Fatalf("results = %d, want 1 (execution stops at the first error)",
			len(resp.Results))
	}
	if resp.Results[0].Error == "" {
		t.Error("expected an error for the missing relation")
	}

	// The rollback must leave everything usable: run a clean query after.
	rec = postQuery(t, h, connID, `{"query":"SELECT 1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("follow-up status = %d, want %d (body %q)",
			rec.Code, http.StatusOK, rec.Body.String())
	}
	if acquired := pool.Stat().AcquiredConns(); acquired != 0 {
		t.Errorf("acquired datastore connections = %d, want 0", acquired)
	}
}

// TestExecuteQuery_WriteRequiresConfirmation covers the confirmation
// prompt returned for unconfirmed write statements, before any database
// connection is opened.
func TestExecuteQuery_WriteRequiresConfirmation(t *testing.T) {
	h, pool, target, cleanup := newQueryExecTestHandler(t)
	defer cleanup()

	connID := seedQueryExecConnection(t, pool, target, target.host, target.port)

	rec := postQuery(t, h, connID,
		`{"query":"CREATE TABLE query_exec_write_target (id int)"}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	resp := decodeMultiQuery(t, rec)
	if !resp.RequiresConfirmation {
		t.Fatal("expected requires_confirmation for an unconfirmed write")
	}
	if len(resp.WriteStatements) != 1 {
		t.Errorf("write statements = %v, want 1", resp.WriteStatements)
	}
	if !strings.Contains(resp.ConfirmationMessage, "1 write statement") {
		t.Errorf("confirmation message = %q", resp.ConfirmationMessage)
	}
}

// TestExecuteQuery_ConfirmedWritePath covers the write branch, which runs
// each statement outside a transaction and reports a success row for the
// ones that are not read-only.
func TestExecuteQuery_ConfirmedWritePath(t *testing.T) {
	h, pool, target, cleanup := newQueryExecTestHandler(t)
	defer cleanup()

	connID := seedQueryExecConnection(t, pool, target, target.host, target.port)

	rec := postQuery(t, h, connID, `{"query":"CREATE TABLE `+
		`query_exec_write_target (id int); SELECT count(*) FROM `+
		`query_exec_write_target;","confirmed":true}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body %q)",
			rec.Code, http.StatusOK, rec.Body.String())
	}
	resp := decodeMultiQuery(t, rec)
	if len(resp.Results) != 2 {
		t.Fatalf("results = %d, want 2", len(resp.Results))
	}
	if resp.Results[0].RowCount != 1 ||
		resp.Results[0].Rows[0][0] != "Statement executed successfully" {
		t.Errorf("write result = %+v, want the success row", resp.Results[0])
	}
	if resp.Results[1].Error != "" {
		t.Errorf("read-back error = %q, want none", resp.Results[1].Error)
	}
}

// TestExecuteQuery_ConfirmedWriteFailureReported covers the write branch's
// error path, where a statement fails and execution stops.
func TestExecuteQuery_ConfirmedWriteFailureReported(t *testing.T) {
	h, pool, target, cleanup := newQueryExecTestHandler(t)
	defer cleanup()

	connID := seedQueryExecConnection(t, pool, target, target.host, target.port)

	rec := postQuery(t, h, connID,
		`{"query":"DROP TABLE no_such_table_for_issue_381; SELECT 1;",`+
			`"confirmed":true}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	resp := decodeMultiQuery(t, rec)
	if len(resp.Results) != 1 {
		t.Fatalf("results = %d, want 1 (execution stops at the first error)",
			len(resp.Results))
	}
	if resp.Results[0].Error == "" {
		t.Error("expected an error for dropping a missing table")
	}
}

// TestExecuteQuery_ExplainWithParametersUsesSimpleProtocol covers the
// simple-protocol branch taken by EXPLAIN statements that contain $N
// placeholders, which runs its own read-only transaction rather than
// the pgx one (issue #530).
func TestExecuteQuery_ExplainWithParametersUsesSimpleProtocol(t *testing.T) {
	h, pool, target, cleanup := newQueryExecTestHandler(t)
	defer cleanup()

	connID := seedQueryExecConnection(t, pool, target, target.host, target.port)

	rec := postQuery(t, h, connID,
		`{"query":"EXPLAIN SELECT * FROM connections WHERE id = $1"}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body %q)",
			rec.Code, http.StatusOK, rec.Body.String())
	}
	resp := decodeMultiQuery(t, rec)
	if len(resp.Results) != 1 {
		t.Fatalf("results = %d, want 1", len(resp.Results))
	}
	if resp.Results[0].Error == "" && len(resp.Results[0].Rows) == 0 {
		t.Error("expected either plan rows or an error from the EXPLAIN")
	}
}

// TestExecuteQuery_UnreachableServerReportsError covers the
// begin-transaction failure branch, reached when the monitored server
// cannot be contacted at all. No transaction exists, so the deferred
// rollback is never registered.
func TestExecuteQuery_UnreachableServerReportsError(t *testing.T) {
	h, pool, target, cleanup := newQueryExecTestHandler(t)
	defer cleanup()

	// Port 1 is privileged and unused, so the connection attempt fails
	// promptly rather than hanging.
	connID := seedQueryExecConnection(t, pool, target, "127.0.0.1", 1)

	rec := postQuery(t, h, connID, `{"query":"SELECT 1"}`)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d (body %q)",
			rec.Code, http.StatusInternalServerError, rec.Body.String())
	}
}

// TestExecuteQuery_InvalidConnectionStringReportsError covers the
// connection-string parse failure branch. A host containing a character
// that is illegal in a URL authority makes pgxpool.ParseConfig fail
// before any network activity.
func TestExecuteQuery_InvalidConnectionStringReportsError(t *testing.T) {
	h, pool, target, cleanup := newQueryExecTestHandler(t)
	defer cleanup()

	connID := seedQueryExecConnection(t, pool, target, "bad host[", 5432)

	rec := postQuery(t, h, connID, `{"query":"SELECT 1"}`)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d (body %q)",
			rec.Code, http.StatusInternalServerError, rec.Body.String())
	}
}

// TestExecuteQuery_ClosedPoolReportsError covers the failure to obtain a
// connection from the temporary pool on each execution path: the
// simple-protocol EXPLAIN branch, the read-only transaction's Begin and
// the confirmed write path. openQueryPool connects before it returns, so
// an unreachable server never gets this far; the test hook closes the
// pool once it is open instead.
func TestExecuteQuery_ClosedPoolReportsError(t *testing.T) {
	h, pool, target, cleanup := newQueryExecTestHandler(t)
	defer cleanup()

	connID := seedQueryExecConnection(t, pool, target, target.host, target.port)
	h.queryPoolHook = func(p *pgxpool.Pool) { p.Close() }

	tests := []struct {
		name    string
		body    string
		wantMsg string
	}{
		{
			name:    "explain acquire",
			body:    `{"query":"EXPLAIN SELECT * FROM connections WHERE id = $1"}`,
			wantMsg: "Failed to connect to database",
		},
		{
			name:    "read-only begin",
			body:    `{"query":"SELECT 1"}`,
			wantMsg: "Failed to execute query",
		},
		{
			name:    "write acquire",
			body:    `{"query":"CREATE TEMP TABLE t (id int)","confirmed":true}`,
			wantMsg: "Failed to connect to database",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := postQuery(t, h, connID, tt.body)
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want %d (body %q)",
					rec.Code, http.StatusInternalServerError, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tt.wantMsg) {
				t.Errorf("body = %q, want it to contain %q",
					rec.Body.String(), tt.wantMsg)
			}
		})
	}
}

// TestExecuteQuery_ConfirmedWriteStopsOnReadFailure covers the write
// path's read-only statement error branch, where a SELECT following a
// successful write fails and execution stops.
func TestExecuteQuery_ConfirmedWriteStopsOnReadFailure(t *testing.T) {
	h, pool, target, cleanup := newQueryExecTestHandler(t)
	defer cleanup()

	connID := seedQueryExecConnection(t, pool, target, target.host, target.port)

	rec := postQuery(t, h, connID, `{"query":"CREATE TABLE `+
		`query_exec_write_target (id int); SELECT * FROM `+
		`no_such_table_for_issue_381; SELECT 1;","confirmed":true}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body %q)",
			rec.Code, http.StatusOK, rec.Body.String())
	}
	resp := decodeMultiQuery(t, rec)
	if len(resp.Results) != 2 {
		t.Fatalf("results = %d, want 2 (execution stops after the failure)",
			len(resp.Results))
	}
	if resp.Results[1].Error == "" {
		t.Error("expected an error for the missing relation")
	}
}

// TestExecuteQuery_DeniesUnauthorisedCallers covers the two RBAC gates:
// the read gate that rejects a caller with no access to the connection,
// and the write gate that rejects a read-only caller who confirms a write
// statement. Both must refuse before any database connection is opened.
func TestExecuteQuery_DeniesUnauthorisedCallers(t *testing.T) {
	_, pool, target, cleanup := newQueryExecTestHandler(t)
	defer cleanup()

	connID := seedQueryExecConnection(t, pool, target, target.host, target.port)
	ds := database.NewTestDatastore(pool)

	t.Run("no read access", func(t *testing.T) {
		store, storeCleanup := createTestAuthStoreForAlertOverrides(t)
		defer storeCleanup()

		// An unshared connection owned by somebody else denies an
		// anonymous caller outright.
		checker := auth.NewRBACCheckerWithSharing(store,
			func(context.Context, int) (bool, string, error) {
				return false, "someone-else", nil
			})
		h := NewConnectionHandlerWithSecurity(ds, store, checker, false, nil, nil)

		// An unauthenticated request: postQuery would mark it superuser.
		req := httptest.NewRequest(http.MethodPost,
			"/api/v1/connections/1/query", strings.NewReader(`{"query":"SELECT 1"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		h.executeQuery(rec, req, connID)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want %d (body %q)",
				rec.Code, http.StatusForbidden, rec.Body.String())
		}
	})

	t.Run("no write access", func(t *testing.T) {
		store, storeCleanup := createTestAuthStoreForAlertOverrides(t)
		defer storeCleanup()

		userID := newGroupGrantedUser(t, store, "readonly_user", connID,
			auth.AccessLevelRead)
		h := NewConnectionHandlerWithSecurity(ds, store,
			auth.NewRBACChecker(store), false, nil, nil)

		ctx := context.WithValue(context.Background(),
			auth.UserIDContextKey, userID)
		ctx = context.WithValue(ctx, auth.IsSuperuserContextKey, false)
		ctx = context.WithValue(ctx, auth.UsernameContextKey, "readonly_user")

		req := httptest.NewRequest(http.MethodPost,
			"/api/v1/connections/1/query",
			strings.NewReader(`{"query":"CREATE TABLE nope (id int)",`+
				`"confirmed":true}`)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		h.executeQuery(rec, req, connID)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want %d (body %q)",
				rec.Code, http.StatusForbidden, rec.Body.String())
		}
		want := "Permission denied: you do not have write access to this connection"
		if got := decodeError(t, rec).Error; got != want {
			t.Errorf("error = %q, want %q", got, want)
		}
	})
}

// TestExecuteQuery_RejectsInvalidRequests covers the method guard, the
// body decoding failure, the empty-query guards, and the missing
// connection lookup.
func TestExecuteQuery_RejectsInvalidRequests(t *testing.T) {
	h, pool, target, cleanup := newQueryExecTestHandler(t)
	defer cleanup()

	connID := seedQueryExecConnection(t, pool, target, target.host, target.port)

	t.Run("method not allowed", func(t *testing.T) {
		req := withSuperuser(httptest.NewRequest(http.MethodGet,
			"/api/v1/connections/1/query", nil))
		rec := httptest.NewRecorder()

		h.executeQuery(rec, req, connID)

		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("status = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
		}
		if got := rec.Header().Get("Allow"); got != http.MethodPost {
			t.Errorf("Allow header = %q, want %q", got, http.MethodPost)
		}
	})

	t.Run("malformed body", func(t *testing.T) {
		rec := postQuery(t, h, connID, `{"query":`)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("status = %d, want %d", rec.Code, http.StatusBadRequest)
		}
	})

	t.Run("empty query", func(t *testing.T) {
		rec := postQuery(t, h, connID, `{"query":"   "}`)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
		}
		if got := decodeError(t, rec).Error; got != "Query is required" {
			t.Errorf("error = %q, want \"Query is required\"", got)
		}
	})

	t.Run("comments only", func(t *testing.T) {
		rec := postQuery(t, h, connID, `{"query":"-- nothing to see here"}`)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want %d (body %q)",
				rec.Code, http.StatusBadRequest, rec.Body.String())
		}
	})

	t.Run("connection not found", func(t *testing.T) {
		rec := postQuery(t, h, 999999, `{"query":"SELECT 1"}`)
		if rec.Code != http.StatusNotFound {
			t.Errorf("status = %d, want %d", rec.Code, http.StatusNotFound)
		}
	})
}

// TestRunSimpleStatement_StopsBufferingAtLimit covers the row bound on
// the simple-protocol path, which cannot inject a LIMIT because it sends
// the statement text unaltered. Rows past the limit are read but not
// retained, Truncated says so, and the connection is left in a state
// where the next statement on it still works, which is what draining the
// reader rather than abandoning it buys.
func TestRunSimpleStatement_StopsBufferingAtLimit(t *testing.T) {
	_, pool, _, cleanup := newQueryExecTestHandler(t)
	defer cleanup()

	ctx := context.Background()
	poolConn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("Failed to acquire a connection: %v", err)
	}
	defer poolConn.Release()
	pgConn := poolConn.Conn().PgConn()

	result := runSimpleStatement(ctx, pgConn,
		"SELECT g FROM generate_series(1, 25) AS g", 5, 0)

	if result.Error != "" {
		t.Fatalf("unexpected error: %s", result.Error)
	}
	if len(result.Rows) != 5 {
		t.Errorf("rows = %d, want 5", len(result.Rows))
	}
	if result.RowCount != 5 {
		t.Errorf("row count = %d, want 5", result.RowCount)
	}
	if !result.Truncated {
		t.Error("expected the result to be reported as truncated")
	}
	if len(result.Rows) > 0 && result.Rows[0][0] != "1" {
		t.Errorf("first retained row = %q, want \"1\"", result.Rows[0][0])
	}

	// A result that fits is not marked truncated, and the connection is
	// still usable for it.
	within := runSimpleStatement(ctx, pgConn,
		"SELECT g FROM generate_series(1, 3) AS g", 5, 0)
	if within.Error != "" {
		t.Fatalf("unexpected error on the following statement: %s", within.Error)
	}
	if len(within.Rows) != 3 {
		t.Errorf("rows = %d, want 3", len(within.Rows))
	}
	if within.Truncated {
		t.Error("a result within the limit must not be truncated")
	}
}

// TestRunSimpleStatement_LimitAppliesPerResult confirms the bound is
// applied across a multi-statement simple-protocol batch, where one
// reader yields several results.
func TestRunSimpleStatement_LimitAppliesPerResult(t *testing.T) {
	_, pool, _, cleanup := newQueryExecTestHandler(t)
	defer cleanup()

	ctx := context.Background()
	poolConn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("Failed to acquire a connection: %v", err)
	}
	defer poolConn.Release()

	result := runSimpleStatement(ctx, poolConn.Conn().PgConn(),
		"SELECT 1; SELECT g FROM generate_series(1, 10) AS g", 2, 0)

	if result.Error != "" {
		t.Fatalf("unexpected error: %s", result.Error)
	}
	if len(result.Rows) != 2 {
		t.Errorf("rows = %d, want 2", len(result.Rows))
	}
	if !result.Truncated {
		t.Error("expected the batched result to be reported as truncated")
	}
}

// TestRunSimpleStatement_EmptyResult covers the normalisation of a
// result that returns no rows at all: Rows must be an empty array rather
// than null, so that the JSON the client receives has the same shape as
// a result that did return rows.
func TestRunSimpleStatement_EmptyResult(t *testing.T) {
	_, pool, _, cleanup := newQueryExecTestHandler(t)
	defer cleanup()

	ctx := context.Background()
	poolConn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("Failed to acquire a connection: %v", err)
	}
	defer poolConn.Release()

	result := runSimpleStatement(ctx, poolConn.Conn().PgConn(),
		"SELECT 1 AS g WHERE false", 5, 0)

	if result.Error != "" {
		t.Fatalf("unexpected error: %s", result.Error)
	}
	if result.Rows == nil {
		t.Error("expected an empty row slice rather than nil")
	}
	if len(result.Rows) != 0 || result.RowCount != 0 {
		t.Errorf("rows = %d, row count = %d, want 0 and 0",
			len(result.Rows), result.RowCount)
	}
	if result.Truncated {
		t.Error("an empty result must not be reported as truncated")
	}
	if len(result.Columns) != 1 || result.Columns[0] != "g" {
		t.Errorf("columns = %v, want [g]", result.Columns)
	}
}

// TestSimpleRowValues covers the rendering of one simple-protocol row,
// where a NULL column arrives as a nil byte slice and is reported as the
// text NULL, as it is on the pgx path.
func TestSimpleRowValues(t *testing.T) {
	tests := []struct {
		name string
		row  [][]byte
		want []string
	}{
		{"no columns", [][]byte{}, []string{}},
		{"values", [][]byte{[]byte("a"), []byte("1")}, []string{"a", "1"}},
		{"null column", [][]byte{nil, []byte("x")}, []string{"NULL", "x"}},
		{"empty string", [][]byte{[]byte("")}, []string{""}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := simpleRowValues(tt.row)
			if len(got) != len(tt.want) {
				t.Fatalf("values = %v, want %v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("values[%d] = %q, want %q", i, got[i], tt.want[i])
				}
			}
		})
	}
}

// TestExecuteQuery_WriteAcquireFailure covers the write path when the
// connection the pool opened cannot be acquired: the request context
// ends just after openQueryPool connects, through the connect timing's
// clock, which boundedConnect reads before and after the connect. The
// timing is package state, so the test does not run in parallel.
func TestExecuteQuery_WriteAcquireFailure(t *testing.T) {
	h, pool, target, cleanup := newQueryExecTestHandler(t)
	defer cleanup()
	connID := seedQueryExecConnection(t, pool, target, target.host, target.port)

	reqCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var reads atomic.Int32
	restore := database.SetConnectTiming(database.ConnectTiming{
		Now: func() time.Time {
			if reads.Add(1) == 2 {
				cancel()
			}
			return time.Now()
		},
	})
	defer restore()

	req := withSuperuser(httptest.NewRequestWithContext(reqCtx,
		http.MethodPost, "/api/v1/connections/1/query",
		strings.NewReader(`{"query":"CREATE TABLE issue955_never (c int)",`+
			`"confirmed":true}`)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.executeQuery(rec, req, connID)

	if rec.Code != http.StatusInternalServerError ||
		!strings.Contains(rec.Body.String(), "Failed to connect to database") {
		t.Errorf("status %d, body %q", rec.Code, rec.Body.String())
	}
	if reads.Load() != 2 {
		t.Errorf("connect timing read %d times, want 2", reads.Load())
	}
}
