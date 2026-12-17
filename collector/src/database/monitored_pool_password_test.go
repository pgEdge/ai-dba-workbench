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
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/pgedge/ai-workbench/pkg/connstring"
	"github.com/pgedge/ai-workbench/pkg/crypto"
)

// pgpassHost is the host name a monitored connection names in the
// password fallback tests. It never resolves: the connection dials its
// hostaddr, 127.0.0.1, whilst pgx keys the password file on this name.
const pgpassHost = "db.internal.example"

// startPasswordRecorder listens on 127.0.0.1 as a PostgreSQL server that
// refuses TLS, asks every client for a cleartext password and closes the
// connection once one arrives. It sends each password received on the
// returned channel.
func startPasswordRecorder(t *testing.T) (int, <-chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	seen := make(chan string, 4)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go recordPassword(c, seen)
		}
	}()
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("listener address %v is not TCP", ln.Addr())
	}
	return addr.Port, seen
}

// recordPassword handles one connection for startPasswordRecorder.
func recordPassword(c net.Conn, seen chan<- string) {
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return
	}
	backend := pgproto3.NewBackend(c, c)
	for {
		msg, err := backend.ReceiveStartupMessage()
		if err != nil {
			return
		}
		if _, ok := msg.(*pgproto3.StartupMessage); ok {
			break
		}
		// An SSLRequest or GSSEncRequest: refuse it.
		if _, err := c.Write([]byte{'N'}); err != nil {
			return
		}
	}
	backend.Send(&pgproto3.AuthenticationCleartextPassword{})
	if err := backend.Flush(); err != nil {
		return
	}
	if err := backend.SetAuthType(pgproto3.AuthTypeCleartextPassword); err != nil {
		return
	}
	msg, err := backend.Receive()
	if err != nil {
		return
	}
	if pw, ok := msg.(*pgproto3.PasswordMessage); ok {
		seen <- pw.Password
	}
}

// writePgpass writes a password file with the permissions libpq
// requires.
func writePgpass(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestMonitoredPoolIgnoresServiceAccountPassword is the regression test
// for a monitored connection picking up a password from the collector's
// own environment. The connection names a host that the service
// account's ~/.pgpass, PGPASSWORD or PGSERVICE has a password for, but
// dials a hostaddr of the user's choosing; that address must receive the
// stored password, or an empty one when none is stored, and never the
// service account's.
func TestMonitoredPoolIgnoresServiceAccountPassword(t *testing.T) {
	const leaked = "ServiceAccountSecret"
	const serverSecret = "server-secret"
	for _, tc := range []struct {
		name   string
		stored string
		setup  func(t *testing.T, home string, port int)
	}{
		{
			name: ".pgpass entry for the host",
			setup: func(t *testing.T, home string, port int) {
				writePgpass(t, filepath.Join(home, ".pgpass"),
					fmt.Sprintf("%s:%d:*:victim:%s\n", pgpassHost, port, leaked))
			},
		},
		{
			name: "wildcard .pgpass entry",
			setup: func(t *testing.T, home string, _ int) {
				writePgpass(t, filepath.Join(home, ".pgpass"), "*:*:*:*:"+leaked+"\n")
			},
		},
		{
			name: "PGPASSFILE",
			setup: func(t *testing.T, home string, _ int) {
				path := filepath.Join(home, "elsewhere.pgpass")
				writePgpass(t, path, "*:*:*:*:"+leaked+"\n")
				t.Setenv("PGPASSFILE", path)
			},
		},
		{
			name: "PGPASSWORD",
			setup: func(t *testing.T, _ string, _ int) {
				t.Setenv("PGPASSWORD", leaked)
			},
		},
		{
			name: "PGSERVICE",
			setup: func(t *testing.T, home string, _ int) {
				path := filepath.Join(home, "pg_service.conf")
				if err := os.WriteFile(path, []byte("[monitor]\npassword="+leaked+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PGSERVICEFILE", path)
				t.Setenv("PGSERVICE", "monitor")
			},
		},
		{
			name:   "stored password wins over .pgpass",
			stored: "StoredPw",
			setup: func(t *testing.T, home string, _ int) {
				writePgpass(t, filepath.Join(home, ".pgpass"), "*:*:*:*:"+leaked+"\n")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearPGEnv(t)
			home := t.TempDir()
			t.Setenv("HOME", home)
			port, seen := startPasswordRecorder(t)
			tc.setup(t, home, port)

			// Without the pinned password pgx takes the service
			// account's, which is what the test exists to stop.
			control, err := pgconn.ParseConfig(fmt.Sprintf(
				"host=%s port=%d user=victim dbname=d", pgpassHost, port))
			if err != nil {
				t.Fatal(err)
			}
			if control.Password != leaked {
				t.Fatalf("pgx did not pick up the password (got %q); the test no longer shows the risk", control.Password)
			}

			conn := MonitoredConnection{
				ID:           1,
				Host:         pgpassHost,
				HostAddr:     sql.NullString{String: "127.0.0.1", Valid: true},
				Port:         port,
				DatabaseName: "d",
				Username:     "victim",
				SSLMode:      sql.NullString{String: "disable", Valid: true},
			}
			if tc.stored != "" {
				enc, err := crypto.EncryptPassword(tc.stored, serverSecret)
				if err != nil {
					t.Fatal(err)
				}
				conn.PasswordEncrypted = sql.NullString{String: enc, Valid: true}
			}
			params, err := buildMonitoredConnectionParams(conn, "", serverSecret, "")
			if err != nil {
				t.Fatalf("buildMonitoredConnectionParams: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			pool, err := createMonitoredPool(ctx, connstring.Build(params), 1, 0)
			if err == nil {
				pool.Close()
				t.Fatal("createMonitoredPool succeeded against a server that closes after the password")
			}

			select {
			case got := <-seen:
				if got != tc.stored {
					t.Errorf("server received password %q, want %q", got, tc.stored)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("no password message reached the server")
			}
		})
	}
}
