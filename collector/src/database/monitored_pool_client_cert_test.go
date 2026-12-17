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
	"encoding/pem"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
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
	if !bytes.Equal(sentClientCert(t, control), der) {
		t.Fatal("pgx did not present the certificate from the temporary HOME; the test no longer shows the risk")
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

// certFileDER returns the DER bytes of the PEM certificate at path.
func certFileDER(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read certificate: %v", err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		t.Fatalf("%s holds no PEM block", path)
	}
	return block.Bytes
}

// useHomeCertService writes a connection service file that names the
// certificate and key from ~/.postgresql under the temporary HOME, and
// asks for them with sslcertmode=require, then points PGSERVICEFILE and
// PGSERVICE at it, as the service account's environment could.
func useHomeCertService(t *testing.T) {
	t.Helper()
	home := os.Getenv("HOME")
	path := filepath.Join(t.TempDir(), "pg_service.conf")
	data := "[monitor]\nsslcert=" + filepath.Join(home, ".postgresql", "postgresql.crt") +
		"\nsslkey=" + filepath.Join(home, ".postgresql", "postgresql.key") +
		"\nsslcertmode=require\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatalf("write service file: %v", err)
	}
	t.Setenv("PGSERVICEFILE", path)
	t.Setenv("PGSERVICE", "monitor")

	// Only the service file sets sslcertmode, so this shows pgx reads it.
	control, err := pgconn.ParseConfig("host=db.example.com sslmode=require")
	if err != nil {
		t.Fatalf("pgconn.ParseConfig: %v", err)
	}
	homeDER := certFileDER(t, filepath.Join(home, ".postgresql", "postgresql.crt"))
	if control.SSLCertMode != "require" || !bytes.Equal(sentClientCert(t, control), homeDER) {
		t.Fatal("pgx did not apply the service file; the test no longer shows the risk")
	}
}

// TestMonitoredConnIgnoresDefaultClientCert checks that a monitored
// connection uses a client certificate only when it names both the
// certificate and the key itself, and never the service account's
// ~/.postgresql files, PGSSLCERT and PGSSLKEY, or a service file named
// by PGSERVICE.
func TestMonitoredConnIgnoresDefaultClientCert(t *testing.T) {
	certDir := t.TempDir()
	ownCert := filepath.Join(certDir, "own.crt")
	ownKey := filepath.Join(certDir, "own.key")

	tests := []struct {
		name     string
		certPath string
		keyPath  string
		envVars  bool
		service  bool
		wantMode string
		wantOwn  bool
	}{
		{name: "no client certificate", wantMode: "disable"},
		{name: "environment variables", envVars: true, wantMode: "disable"},
		{name: "service file", service: true, wantMode: "disable"},
		{name: "both named", certPath: ownCert, keyPath: ownKey, wantMode: "allow", wantOwn: true},
		// The connection names no sslcertmode, so PGSSLCERTMODE and the
		// service file still set it, but the certificate is its own.
		{name: "both named with environment variables", certPath: ownCert, keyPath: ownKey,
			envVars: true, wantMode: "require", wantOwn: true},
		{name: "both named with service file", certPath: ownCert, keyPath: ownKey,
			service: true, wantMode: "require", wantOwn: true},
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
			if tt.service {
				useHomeCertService(t)
			}

			params, err := buildMonitoredConnectionParams(
				clientCertConnection("db.example.com", 5432, tt.certPath, tt.keyPath), "", "", certDir)
			if err != nil {
				t.Fatalf("buildMonitoredConnectionParams: %v", err)
			}
			if tt.wantOwn {
				if _, ok := params["sslcertmode"]; ok {
					t.Errorf("sslcertmode = %q, want unset", params["sslcertmode"])
				}
			} else if params["sslcertmode"] != "disable" {
				t.Errorf("sslcertmode = %q, want disable", params["sslcertmode"])
			}

			cfg, err := monitoredPoolConfig(connstring.Build(params), 1, 0)
			if err != nil {
				t.Fatalf("monitoredPoolConfig: %v", err)
			}
			if cfg.ConnConfig.SSLCertMode != tt.wantMode {
				t.Errorf("SSLCertMode = %q, want %q", cfg.ConnConfig.SSLCertMode, tt.wantMode)
			}
			// sslmode=require leaves a single TLS attempt, so the
			// handshake below covers every certificate pgx could send.
			if cfg.ConnConfig.TLSConfig == nil || len(cfg.ConnConfig.Fallbacks) != 0 {
				t.Fatalf("want one TLS attempt, got TLSConfig %v and %d fallbacks",
					cfg.ConnConfig.TLSConfig != nil, len(cfg.ConnConfig.Fallbacks))
			}
			sent := sentClientCert(t, &cfg.ConnConfig.Config)
			if bytes.Equal(sent, homeDER) {
				t.Fatal("the connection presented the certificate from ~/.postgresql")
			}
			if tt.wantOwn {
				if !bytes.Equal(sent, ownDER) {
					t.Errorf("connection does not present its own client certificate")
				}
			} else if sent != nil {
				t.Errorf("connection presented a client certificate, want none")
			}
		})
	}
}

// TestMonitoredConnRefusesHalfClientCert checks that a stored
// connection naming only one of sslcert and sslkey is refused, rather
// than connecting without the certificate the user chose, with an error
// that names no path.
func TestMonitoredConnRefusesHalfClientCert(t *testing.T) {
	certDir := t.TempDir()
	ownCert := filepath.Join(certDir, "own.crt")
	ownKey := filepath.Join(certDir, "own.key")

	for _, tc := range []struct{ name, cert, key string }{
		{"certificate only", ownCert, ""},
		{"key only", "", ownKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params, err := buildMonitoredConnectionParams(
				clientCertConnection("db.example.com", 5432, tc.cert, tc.key), "", "", certDir)
			if !errors.Is(err, ErrInvalidMonitoredConnString) ||
				!errors.Is(err, connstring.ErrIncompleteClientCert) {
				t.Fatalf("buildMonitoredConnectionParams() = %v, %v; want ErrIncompleteClientCert", params, err)
			}
			if strings.Contains(err.Error(), certDir) {
				t.Errorf("error %q names a path", err)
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
