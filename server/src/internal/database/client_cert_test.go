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
	"bytes"
	"crypto/tls"
	"database/sql"
	"encoding/binary"
	"encoding/pem"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// certDER returns the DER bytes of the PEM certificate at path.
func certDER(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		t.Fatalf("%s holds no PEM block", path)
	}
	return block.Bytes
}

// homeClientCert clears the libpq environment variables, puts a client
// certificate and key at pgx's default paths under a temporary HOME
// (~/.postgresql/postgresql.crt and postgresql.key) and returns the
// certificate's DER bytes. It checks that pgx really loads them, so a
// test using it cannot pass merely because the defaults never applied.
func homeClientCert(t *testing.T) []byte {
	t.Helper()
	for _, name := range []string{"PGSSLCERT", "PGSSLKEY", "PGSSLCERTMODE",
		"PGSSLROOTCERT", "PGSSLMODE", "PGSERVICE", "PGSERVICEFILE"} {
		// t.Setenv records the value for restoration; pgx rejects an
		// empty PGSSLCERTMODE, so the variable is then unset.
		t.Setenv(name, os.Getenv(name))
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	home := sslTestDir(t)
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".postgresql")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	certPath := filepath.Join(dir, "postgresql.crt")
	writeTestCertPair(t, certPath, filepath.Join(dir, "postgresql.key"))
	der := certDER(t, certPath)

	control, err := pgconn.ParseConfig("host=db.example.com sslmode=require")
	if err != nil {
		t.Fatal(err)
	}
	if len(control.TLSConfig.Certificates) != 1 ||
		!bytes.Equal(control.TLSConfig.Certificates[0].Certificate[0], der) {
		t.Fatal("pgx did not load the certificate from the temporary HOME; the test no longer shows the risk")
	}
	return der
}

// clientCertConn returns a monitored connection to host:port with
// sslmode=require and the given stored client certificate paths.
func clientCertConn(host string, port int, certPath, keyPath string) *MonitoredConnection {
	conn := &MonitoredConnection{
		Host: host, Port: port, DatabaseName: "d", Username: "monitor",
		SSLMode: sql.NullString{String: "require", Valid: true},
	}
	if certPath != "" {
		conn.SSLCert = sql.NullString{String: certPath, Valid: true}
	}
	if keyPath != "" {
		conn.SSLKey = sql.NullString{String: keyPath, Valid: true}
	}
	return conn
}

// TestBuildConnectionStringIgnoresDefaultClientCert checks that a
// monitored connection string uses a client certificate only when the
// connection names both the certificate and the key, and never the
// service account's ~/.postgresql files or PGSSLCERT and PGSSLKEY. Every
// server path to a monitored database (MCP clients, the query and
// validate endpoints, ListDatabases) parses this string with pgx.
func TestBuildConnectionStringIgnoresDefaultClientCert(t *testing.T) {
	certDir := sslTestDir(t)
	ownCert := filepath.Join(certDir, "own.crt")
	ownKey := filepath.Join(certDir, "own.key")

	tests := []struct {
		name     string
		certPath string
		keyPath  string
		envVars  bool
		wantOwn  bool
	}{
		{name: "no client certificate"},
		{name: "environment variables", envVars: true},
		{name: "certificate only", certPath: ownCert},
		{name: "key only", keyPath: ownKey},
		{name: "both named", certPath: ownCert, keyPath: ownKey, wantOwn: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			homeDER := homeClientCert(t)
			writeTestCertPair(t, ownCert, ownKey)
			ownDER := certDER(t, ownCert)
			if tt.envVars {
				home := os.Getenv("HOME")
				t.Setenv("PGSSLCERT", filepath.Join(home, ".postgresql", "postgresql.crt"))
				t.Setenv("PGSSLKEY", filepath.Join(home, ".postgresql", "postgresql.key"))
				t.Setenv("PGSSLCERTMODE", "require")
			}

			ds := &Datastore{}
			ds.SetSSLCertDir(certDir)
			dsn := mustBuildConnString(t, ds,
				clientCertConn("db.example.com", 5432, tt.certPath, tt.keyPath), "", "")
			cfg, err := pgxpool.ParseConfig(dsn)
			if err != nil {
				t.Fatalf("ParseConfig: %v", err)
			}

			wantMode := "disable"
			if tt.wantOwn {
				wantMode = "allow"
			}
			if cfg.ConnConfig.SSLCertMode != wantMode {
				t.Errorf("SSLCertMode = %q, want %q", cfg.ConnConfig.SSLCertMode, wantMode)
			}
			var certs []tls.Certificate
			if cfg.ConnConfig.TLSConfig != nil {
				certs = cfg.ConnConfig.TLSConfig.Certificates
			}
			for _, c := range certs {
				if bytes.Equal(c.Certificate[0], homeDER) {
					t.Fatal("the connection would present the certificate from ~/.postgresql")
				}
			}
			if tt.wantOwn {
				if len(certs) != 1 || !bytes.Equal(certs[0].Certificate[0], ownDER) {
					t.Error("connection does not carry its own client certificate")
				}
			} else if len(certs) != 0 {
				t.Errorf("connection carries %d client certificates, want none", len(certs))
			}
		})
	}
}

// startCertRecorder listens on loopback and answers each PostgreSQL
// SSLRequest by completing a TLS handshake that asks for, but does not
// require, a client certificate, then closes the connection. It sends
// the certificate chain the client presented (nil for none) on the
// returned channel.
func startCertRecorder(t *testing.T) (int, <-chan [][]byte) {
	t.Helper()
	dir := sslTestDir(t)
	certPath := filepath.Join(dir, "server.crt")
	keyPath := filepath.Join(dir, "server.key")
	writeTestCertPair(t, certPath, keyPath)
	serverCert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	seen := make(chan [][]byte, 4)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go recordClientCert(c, serverCert, seen)
		}
	}()
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("listener address %v is not TCP", ln.Addr())
	}
	return addr.Port, seen
}

// recordClientCert handles one connection for startCertRecorder.
func recordClientCert(c net.Conn, serverCert tls.Certificate, seen chan<- [][]byte) {
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return
	}
	const sslRequestCode = 80877103
	const gssEncRequestCode = 80877104
	for {
		var msg [8]byte
		if _, err := io.ReadFull(c, msg[:]); err != nil {
			return
		}
		code := binary.BigEndian.Uint32(msg[4:])
		if code == gssEncRequestCode {
			if _, err := c.Write([]byte{'N'}); err != nil {
				return
			}
			continue
		}
		if code != sslRequestCode {
			return
		}
		if _, err := c.Write([]byte{'S'}); err != nil {
			return
		}
		break
	}
	tc := tls.Server(c, &tls.Config{
		Certificates: []tls.Certificate{serverCert},
		ClientAuth:   tls.RequestClientCert,
		MinVersion:   tls.VersionTLS12,
	})
	if err := tc.Handshake(); err != nil {
		return
	}
	var chain [][]byte
	for _, pc := range tc.ConnectionState().PeerCertificates {
		chain = append(chain, pc.Raw)
	}
	seen <- chain
}

// TestMonitoredClientSendsNoDefaultClientCert connects a monitored
// client, as the MCP tools do, to a server that asks for a client
// certificate, and checks on the wire that the certificate from
// ~/.postgresql is never sent, whilst one the connection names itself
// still is.
func TestMonitoredClientSendsNoDefaultClientCert(t *testing.T) {
	certDir := sslTestDir(t)
	ownCert := filepath.Join(certDir, "own.crt")
	ownKey := filepath.Join(certDir, "own.key")

	for _, tc := range []struct {
		name  string
		named bool
	}{
		{name: "no client certificate"},
		{name: "own client certificate", named: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			homeClientCert(t)
			writeTestCertPair(t, ownCert, ownKey)
			ownDER := certDER(t, ownCert)
			port, seen := startCertRecorder(t)

			certPath, keyPath := "", ""
			if tc.named {
				certPath, keyPath = ownCert, ownKey
			}
			ds := &Datastore{}
			ds.SetSSLCertDir(certDir)
			dsn := mustBuildConnString(t, ds, clientCertConn("127.0.0.1", port, certPath, keyPath), "", "")

			client := NewClientWithConnectionString(dsn, nil)
			client.dialGuard = ds.GuardMonitoredConnConfig
			if err := client.Connect(); err == nil {
				client.Close()
				t.Fatal("Connect succeeded against a server that closes after TLS")
			}

			select {
			case chain := <-seen:
				switch {
				case tc.named && (len(chain) != 1 || !bytes.Equal(chain[0], ownDER)):
					t.Errorf("server received %d certificates, want the connection's own", len(chain))
				case !tc.named && len(chain) != 0:
					t.Errorf("server received %d client certificates, want none", len(chain))
				}
			case <-time.After(10 * time.Second):
				t.Fatal("no TLS handshake reached the server")
			}
		})
	}
}
