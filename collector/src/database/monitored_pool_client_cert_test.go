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
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/binary"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgedge/ai-workbench/pkg/connstring"
)

// homeClientCert puts a client certificate and key at the paths pgx
// uses by default, ~/.postgresql/postgresql.crt and postgresql.key,
// under a temporary HOME, and returns the certificate's DER bytes. It
// also checks that pgx really picks them up, so the tests using it
// cannot pass merely because the defaults were never in play.
func homeClientCert(t *testing.T) []byte {
	t.Helper()
	clearPGEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".postgresql")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	der := writeClientCert(t,
		filepath.Join(dir, "postgresql.crt"), filepath.Join(dir, "postgresql.key"))

	control, err := pgconn.ParseConfig("host=db.example.com sslmode=require")
	if err != nil {
		t.Fatalf("pgconn.ParseConfig: %v", err)
	}
	if len(control.TLSConfig.Certificates) != 1 ||
		!bytes.Equal(control.TLSConfig.Certificates[0].Certificate[0], der) {
		t.Fatal("pgx did not load the certificate from the temporary HOME; the test no longer shows the risk")
	}
	return der
}

// clientCertConnection returns a monitored connection to host:port with
// sslmode=require and the given stored client certificate paths.
func clientCertConnection(host string, port int, certPath, keyPath string) MonitoredConnection {
	conn := MonitoredConnection{
		ID:           1,
		Name:         "n",
		Host:         host,
		Port:         port,
		DatabaseName: "d",
		Username:     "monitor",
		SSLMode:      sql.NullString{String: "require", Valid: true},
	}
	if certPath != "" {
		conn.SSLCert = sql.NullString{String: certPath, Valid: true}
	}
	if keyPath != "" {
		conn.SSLKey = sql.NullString{String: keyPath, Valid: true}
	}
	return conn
}

// presentedCerts returns the client certificates every TLS
// configuration in cfg would offer.
func presentedCerts(cfg *pgxpool.Config) []tls.Certificate {
	var certs []tls.Certificate
	if cfg.ConnConfig.TLSConfig != nil {
		certs = append(certs, cfg.ConnConfig.TLSConfig.Certificates...)
	}
	for _, fb := range cfg.ConnConfig.Fallbacks {
		if fb.TLSConfig != nil {
			certs = append(certs, fb.TLSConfig.Certificates...)
		}
	}
	return certs
}

// TestMonitoredConnIgnoresDefaultClientCert checks that a monitored
// connection uses a client certificate only when it names both the
// certificate and the key itself, and never the service account's
// ~/.postgresql files or PGSSLCERT and PGSSLKEY.
func TestMonitoredConnIgnoresDefaultClientCert(t *testing.T) {
	certDir := t.TempDir()
	ownCert := filepath.Join(certDir, "own.crt")
	ownKey := filepath.Join(certDir, "own.key")

	tests := []struct {
		name     string
		certPath string
		keyPath  string
		envVars  bool
		wantMode string
		wantOwn  bool
	}{
		{name: "no client certificate", wantMode: "disable"},
		{name: "environment variables", envVars: true, wantMode: "disable"},
		{name: "certificate only", certPath: ownCert, wantMode: "disable"},
		{name: "key only", keyPath: ownKey, wantMode: "disable"},
		{name: "both named", certPath: ownCert, keyPath: ownKey, wantMode: "allow", wantOwn: true},
		{name: "both named with environment variables", certPath: ownCert, keyPath: ownKey,
			envVars: true, wantMode: "allow", wantOwn: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			homeDER := homeClientCert(t)
			ownDER := writeClientCert(t, ownCert, ownKey)
			if tt.envVars {
				home := os.Getenv("HOME")
				t.Setenv("PGSSLCERT", filepath.Join(home, ".postgresql", "postgresql.crt"))
				t.Setenv("PGSSLKEY", filepath.Join(home, ".postgresql", "postgresql.key"))
				t.Setenv("PGSSLCERTMODE", "require")
			}

			params, err := buildMonitoredConnectionParams(
				clientCertConnection("db.example.com", 5432, tt.certPath, tt.keyPath), "", "", certDir)
			if err != nil {
				t.Fatalf("buildMonitoredConnectionParams: %v", err)
			}
			if tt.wantMode == "disable" && params["sslcertmode"] != "disable" {
				t.Errorf("sslcertmode = %q, want disable", params["sslcertmode"])
			}
			if tt.wantMode != "disable" {
				if _, ok := params["sslcertmode"]; ok {
					t.Errorf("sslcertmode = %q, want unset", params["sslcertmode"])
				}
			}

			cfg, err := monitoredPoolConfig(connstring.Build(params), 1, 0)
			if err != nil {
				t.Fatalf("monitoredPoolConfig: %v", err)
			}
			if tt.envVars && tt.wantOwn {
				// The connection's own setting wins over PGSSLCERTMODE.
				if cfg.ConnConfig.SSLCertMode != "require" {
					t.Errorf("SSLCertMode = %q, want require from PGSSLCERTMODE", cfg.ConnConfig.SSLCertMode)
				}
			} else if cfg.ConnConfig.SSLCertMode != tt.wantMode {
				t.Errorf("SSLCertMode = %q, want %q", cfg.ConnConfig.SSLCertMode, tt.wantMode)
			}
			certs := presentedCerts(cfg)
			for _, c := range certs {
				if bytes.Equal(c.Certificate[0], homeDER) {
					t.Fatal("the connection would present the certificate from ~/.postgresql")
				}
			}
			if tt.wantOwn {
				if len(certs) != 1 || !bytes.Equal(certs[0].Certificate[0], ownDER) {
					t.Errorf("connection does not carry its own client certificate")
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
	dir := t.TempDir()
	certPath := filepath.Join(dir, "server.crt")
	keyPath := filepath.Join(dir, "server.key")
	writeClientCert(t, certPath, keyPath)
	serverCert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		t.Fatalf("load server cert: %v", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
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
		switch binary.BigEndian.Uint32(msg[4:]) {
		case gssEncRequestCode:
			if _, err := c.Write([]byte{'N'}); err != nil {
				return
			}
			continue
		case sslRequestCode:
			if _, err := c.Write([]byte{'S'}); err != nil {
				return
			}
		default:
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

// TestMonitoredPoolSendsNoDefaultClientCert connects a monitored pool
// to a server that asks for a client certificate, and checks on the
// wire that the certificate from ~/.postgresql is never sent, whilst a
// certificate the connection names itself still is.
func TestMonitoredPoolSendsNoDefaultClientCert(t *testing.T) {
	certDir := t.TempDir()
	ownCert := filepath.Join(certDir, "own.crt")
	ownKey := filepath.Join(certDir, "own.key")

	for _, tc := range []struct {
		name    string
		named   bool
		wantOwn bool
	}{
		{name: "no client certificate"},
		{name: "own client certificate", named: true, wantOwn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			homeClientCert(t)
			ownDER := writeClientCert(t, ownCert, ownKey)
			port, seen := startCertRecorder(t)

			certPath, keyPath := "", ""
			if tc.named {
				certPath, keyPath = ownCert, ownKey
			}
			params, err := buildMonitoredConnectionParams(
				clientCertConnection("127.0.0.1", port, certPath, keyPath), "", "", certDir)
			if err != nil {
				t.Fatalf("buildMonitoredConnectionParams: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			pool, err := createMonitoredPool(ctx, connstring.Build(params), 1, 0)
			if err == nil {
				pool.Close()
				t.Fatal("createMonitoredPool succeeded against a server that closes after TLS")
			}

			select {
			case chain := <-seen:
				switch {
				case tc.wantOwn && (len(chain) != 1 || !bytes.Equal(chain[0], ownDER)):
					t.Errorf("server received %d certificates, want the connection's own", len(chain))
				case !tc.wantOwn && len(chain) != 0:
					t.Errorf("server received %d client certificates, want none", len(chain))
				}
			case <-time.After(10 * time.Second):
				t.Fatal("no TLS handshake reached the server")
			}
		})
	}
}
