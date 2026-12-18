/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

package mcp

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// writeSelfSignedCert writes a throwaway self-signed certificate and
// key for localhost into dir and returns their paths.
func writeSelfSignedCert(t *testing.T, dir string) (string, string) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("failed to generate a key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		DNSNames:     []string{"localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("failed to create a certificate: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("failed to marshal the key: %v", err)
	}

	certFile := filepath.Join(dir, "server.crt")
	keyFile := filepath.Join(dir, "server.key")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(
		&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatalf("failed to write the certificate: %v", err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(
		&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0600); err != nil {
		t.Fatalf("failed to write the key: %v", err)
	}
	return certFile, keyFile
}

// TestRunHTTPReportsStartUpErrors covers the ways RunHTTP fails before
// or as it starts listening, each of which returns an error rather
// than serving.
func TestRunHTTPReportsStartUpErrors(t *testing.T) {
	certFile, keyFile := writeSelfSignedCert(t, t.TempDir())
	setupErr := errors.New("handler setup failed")

	tests := []struct {
		name   string
		config *HTTPConfig
		want   string
	}{
		{
			name: "handler setup fails",
			config: &HTTPConfig{
				Addr: "127.0.0.1:0",
				SetupHandlers: func(*http.ServeMux) error {
					return setupErr
				},
			},
			want: "failed to setup custom handlers",
		},
		{
			name: "CORS origin with an unusable address",
			config: &HTTPConfig{
				Addr:          "127.0.0.1:-1",
				CORSOrigin:    "https://dba.example.com",
				SetupHandlers: func(*http.ServeMux) error { return nil },
			},
			want: "invalid port",
		},
		{
			name: "TLS certificate missing",
			config: &HTTPConfig{
				Addr:      "127.0.0.1:0",
				TLSEnable: true,
				CertFile:  filepath.Join(t.TempDir(), "absent.crt"),
				KeyFile:   filepath.Join(t.TempDir(), "absent.key"),
			},
			want: "failed to load TLS config",
		},
		{
			name: "TLS with an unusable address",
			config: &HTTPConfig{
				Addr:      "127.0.0.1:-1",
				TLSEnable: true,
				CertFile:  certFile,
				KeyFile:   keyFile,
			},
			want: "invalid port",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := NewServer(&mockToolProvider{})
			err := server.RunHTTP(tt.config)
			if err == nil {
				t.Fatal("RunHTTP returned nil, want an error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("RunHTTP error = %q, want it to contain %q", err, tt.want)
			}
		})
	}
}

// freeLoopbackAddr returns a loopback address whose port was free a
// moment ago. RunHTTP binds its own listener and does not report the
// port it got, so port 0 cannot be used directly; callers retry if the
// port is taken before RunHTTP binds it.
func freeLoopbackAddr(t *testing.T) string {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to reserve a loopback port: %v", err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("failed to release the loopback port: %v", err)
	}
	return addr
}

// startTLSServer runs RunHTTP with TLS enabled on a loopback port and
// waits until a default client completes a handshake that verifies
// against the test certificate, so a foreign listener that took the
// port cannot pass for the server. It returns the address, the server,
// the channel RunHTTP's result arrives on, and the client's connection
// state from the readiness handshake. chainFile may be empty.
func startTLSServer(t *testing.T, certFile, keyFile, chainFile string,
	roots *x509.CertPool) (
	string, *Server, <-chan error, tls.ConnectionState) {
	t.Helper()

	clientConfig := &tls.Config{
		RootCAs:    roots,
		ServerName: "localhost",
		MinVersion: tls.VersionTLS12,
	}
attempts:
	for attempt := 0; attempt < 5; attempt++ {
		addr := freeLoopbackAddr(t)
		server := NewServer(&mockToolProvider{})
		runErr := make(chan error, 1)
		go func() {
			runErr <- server.RunHTTP(&HTTPConfig{
				Addr:      addr,
				TLSEnable: true,
				CertFile:  certFile,
				KeyFile:   keyFile,
				ChainFile: chainFile,
			})
		}()

		deadline := time.Now().Add(5 * time.Second)
		for {
			select {
			case err := <-runErr:
				if errors.Is(err, syscall.EADDRINUSE) {
					continue attempts
				}
				t.Fatalf("RunHTTP returned %v before serving", err)
			default:
			}
			dialer := &net.Dialer{Timeout: time.Second}
			conn, err := tls.DialWithDialer(dialer, "tcp", addr, clientConfig)
			if err == nil {
				state := conn.ConnectionState()
				if closeErr := conn.Close(); closeErr != nil {
					t.Errorf("failed to close the readiness connection: %v", closeErr)
				}
				return addr, server, runErr, state
			}
			if time.Now().After(deadline) {
				t.Fatalf("RunHTTP did not accept a TLS handshake on %s within 5s: %v",
					addr, err)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	t.Fatal("could not find a free loopback port for RunHTTP in 5 attempts")
	return "", nil, nil, tls.ConnectionState{}
}

// TestRunHTTPServesOnlyTLS13 checks that the listener RunHTTP starts
// uses the TLS configuration from loadTLSConfig: without it,
// ListenAndServeTLS falls back to Go's TLS 1.2 minimum and the TLS 1.2
// client below would connect.
func TestRunHTTPServesOnlyTLS13(t *testing.T) {
	t.Parallel()

	certFile, keyFile := writeSelfSignedCert(t, t.TempDir())
	certPEM, err := os.ReadFile(certFile)
	if err != nil {
		t.Fatalf("failed to read the certificate: %v", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(certPEM) {
		t.Fatal("failed to add the test certificate to the root pool")
	}

	addr, server, runErr, state := startTLSServer(t, certFile, keyFile, "", roots)

	if state.Version != tls.VersionTLS13 {
		t.Errorf("default client negotiated %s, want TLS 1.3",
			tls.VersionName(state.Version))
	}

	dialer := &net.Dialer{Timeout: 2 * time.Second}
	conn, err := tls.DialWithDialer(dialer, "tcp", addr, &tls.Config{
		RootCAs:    roots,
		ServerName: "localhost",
		MinVersion: tls.VersionTLS12,
		MaxVersion: tls.VersionTLS12,
	})
	if err == nil {
		t.Errorf("TLS 1.2 client connected with %s, want the handshake refused",
			tls.VersionName(conn.ConnectionState().Version))
		_ = conn.Close()
	}

	stopTLSServer(t, server, runErr)
}

// TestRunHTTPServesTheChain checks that the listener RunHTTP starts
// sends the chain file's certificates after the server certificate:
// ListenAndServeTLS reloads the key pair when given file names, which
// drops the chain and serves one certificate.
func TestRunHTTPServesTheChain(t *testing.T) {
	t.Parallel()

	certFile, keyFile := writeSelfSignedCert(t, t.TempDir())
	certPEM, err := os.ReadFile(certFile)
	if err != nil {
		t.Fatalf("failed to read the certificate: %v", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(certPEM) {
		t.Fatal("failed to add the test certificate to the root pool")
	}

	// A second self-signed certificate stands in for an intermediate.
	interFile, _ := writeSelfSignedCert(t, t.TempDir())
	_, server, runErr, state := startTLSServer(t, certFile, keyFile, interFile, roots)

	if n := len(state.PeerCertificates); n != 2 {
		t.Errorf("server sent %d certificates, want 2 with the chain", n)
	}

	stopTLSServer(t, server, runErr)
}

// stopTLSServer shuts down a server started by startTLSServer and
// checks that RunHTTP then returns nil.
func stopTLSServer(t *testing.T, server *Server, runErr <-chan error) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		t.Errorf("Shutdown returned %v", err)
	}
	select {
	case err := <-runErr:
		if err != nil {
			t.Errorf("RunHTTP returned %v after Shutdown", err)
		}
	case <-ctx.Done():
		t.Fatal("RunHTTP did not return after Shutdown")
	}
}
