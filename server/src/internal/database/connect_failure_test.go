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
	"net"
	"syscall"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// connectErrorFrom returns the *pgconn.ConnectError pgx reports when the
// dial for a connect fails with dialErr.
func connectErrorFrom(t *testing.T, dialErr error) error {
	t.Helper()
	cfg, err := pgconn.ParseConfig("postgres://u@192.0.2.1:5432/x?sslmode=disable")
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	cfg.DialFunc = func(context.Context, string, string) (net.Conn, error) { return nil, dialErr }
	conn, err := pgconn.ConnectConfig(context.Background(), cfg)
	if err == nil {
		_ = conn.Close(context.Background())
		t.Fatal("connect succeeded, want it to fail")
	}
	return err
}

func TestIsConnectFailure(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"not a PgError", errors.New("dial tcp 192.0.2.1:5432: connection refused"), false},
		{"context deadline alone", context.DeadlineExceeded, false},
		{"refused connect", connectErrorFrom(t, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}), true},
		{"timed-out connect", connectErrorFrom(t, context.DeadlineExceeded), true},
		{"statement error", &pgconn.PgError{Severity: "ERROR", Code: "42P01"}, false},
		{"FATAL", &pgconn.PgError{Severity: "FATAL", Code: "XX000"}, true},
		{"PANIC", &pgconn.PgError{Severity: "PANIC", Code: "XX000"}, true},
		{"unlocalized FATAL", &pgconn.PgError{Severity: "SCHWERWIEGEND", SeverityUnlocalized: "FATAL", Code: "XX000"}, true},
		{"class 08", &pgconn.PgError{Severity: "ERROR", Code: "08001"}, true},
		{"class 28", fmt.Errorf("wrapped: %w", &pgconn.PgError{Severity: "ERROR", Code: "28P01"}), true},
		{"class 3D", &pgconn.PgError{Severity: "ERROR", Code: "3D000"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := IsConnectFailure(tc.err); got != tc.want {
				t.Errorf("IsConnectFailure(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestResourceQueryError(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		err         error
		wantGeneric bool
	}{
		{"statement error passes through", &pgconn.PgError{Severity: "ERROR", Code: "42501", Message: "permission denied"}, false},
		{"FATAL is replaced", &pgconn.PgError{Severity: "FATAL", Code: "28P01", Message: "secret"}, true},
		{"class 3D is replaced", &pgconn.PgError{Severity: "ERROR", Code: "3D000", Message: "secret"}, true},
		{"dial error is replaced", errors.New("dial tcp 192.0.2.1:5432: secret"), true},
		{"connect error wrapping a statement-class error is replaced",
			connectErrorFrom(t, &pgconn.PgError{Severity: "ERROR", Code: "42501", Message: "secret"}), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := resourceQueryError("test://uri", tc.err)
			if errors.Is(err, ErrConnectFailed) != tc.wantGeneric {
				t.Fatalf("resourceQueryError() = %v, generic = %v", err, tc.wantGeneric)
			}
			if tc.wantGeneric && err.Error() != FailedConnectText {
				t.Errorf("resourceQueryError() text = %q, want %q", err.Error(), FailedConnectText)
			}
			if !tc.wantGeneric && !errors.Is(err, tc.err) {
				t.Errorf("error does not wrap the statement error: %v", err)
			}
		})
	}
}

// TestExecuteResourceQuery_DialFailureIsGeneric checks that a pool which
// has to dial for the query does not put the dialed address in the error.
func TestExecuteResourceQuery_DialFailureIsGeneric(t *testing.T) {
	t.Parallel()
	addr := closedLoopbackAddr(t)
	connStr := fmt.Sprintf("postgres://nobody@%s/nodb?sslmode=disable&connect_timeout=5", addr)
	pool, err := pgxpool.New(context.Background(), connStr)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(pool.Close)

	client := NewTestClient(connStr, map[string]TableInfo{})
	client.connections[connStr].Pool = pool

	_, err = ExecuteResourceQuery(context.Background(), client, "test://uri", "SELECT 1", nil)
	if !errors.Is(err, ErrConnectFailed) || err.Error() != FailedConnectText {
		t.Fatalf("ExecuteResourceQuery() error = %v, want %q", err, FailedConnectText)
	}
}

// closedLoopbackAddr returns a loopback address on which nothing listens,
// so a dial to it is refused at once.
func closedLoopbackAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	return addr
}
