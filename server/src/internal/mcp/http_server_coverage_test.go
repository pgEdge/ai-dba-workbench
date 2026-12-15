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
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pgedge/ai-workbench/server/internal/auth"
	"github.com/pgedge/ai-workbench/server/internal/tracing"
)

// failingResponseWriter accepts headers but fails every body write.
type failingResponseWriter struct {
	header http.Header
	code   int
}

func newFailingResponseWriter() *failingResponseWriter {
	return &failingResponseWriter{header: http.Header{}}
}

func (w *failingResponseWriter) Header() http.Header { return w.header }

func (w *failingResponseWriter) WriteHeader(code int) { w.code = code }

func (w *failingResponseWriter) Write([]byte) (int, error) {
	return 0, errors.New("write failed")
}

// erroringBody fails its read, its close, or both.
type erroringBody struct {
	io.Reader
	readErr  error
	closeErr error
}

func (b *erroringBody) Read(p []byte) (int, error) {
	if b.readErr != nil {
		return 0, b.readErr
	}
	return b.Reader.Read(p)
}

func (b *erroringBody) Close() error { return b.closeErr }

// postMCP sends body to handleHTTPRequest and decodes the response.
func postMCP(t *testing.T, s *Server, body string) JSONRPCResponse {
	t.Helper()

	req := httptest.NewRequest(http.MethodPost, "/mcp/v1", strings.NewReader(body))
	w := httptest.NewRecorder()
	s.handleHTTPRequest(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", w.Code, w.Body.String())
	}
	var resp JSONRPCResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to decode the response %q: %v", w.Body.String(), err)
	}
	return resp
}

// TestRunHTTPRunsTheShutdownHook checks that the OnShutdown hook runs
// once Shutdown starts draining the server RunHTTP is serving.
func TestRunHTTPRunsTheShutdownHook(t *testing.T) {
	server := NewServer(&mockToolProvider{})
	hookRan := make(chan struct{})
	cfg := &HTTPConfig{
		Addr:       "127.0.0.1:0",
		OnShutdown: func() { close(hookRan) },
	}

	runErr := make(chan error, 1)
	go func() {
		runErr <- server.RunHTTP(cfg)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for {
		server.httpMu.Lock()
		ready := server.httpServer != nil
		server.httpMu.Unlock()
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("server did not install httpServer within 2s")
		}
		time.Sleep(10 * time.Millisecond)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		t.Errorf("Shutdown returned error: %v", err)
	}

	select {
	case <-hookRan:
	case <-time.After(2 * time.Second):
		t.Fatal("the OnShutdown hook did not run")
	}
	if err := <-runErr; err != nil {
		t.Errorf("RunHTTP returned %v after Shutdown", err)
	}
}

// TestLoadTLSConfigAppendsTheChain checks that each certificate in the
// chain file not already served is appended to the served certificate,
// that other PEM blocks such as private keys are never appended, and
// that an unreadable, empty or malformed chain file is reported.
func TestLoadTLSConfigAppendsTheChain(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := writeSelfSignedCert(t, dir)
	interFile, _ := writeSelfSignedCert(t, t.TempDir())
	server := NewServer(&mockToolProvider{})

	readPEM := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("failed to read %s: %v", path, err)
		}
		return data
	}
	leafPEM, keyPEM, interPEM := readPEM(certFile), readPEM(keyFile), readPEM(interFile)
	interBlock, _ := pem.Decode(interPEM)

	writeChain := func(name string, parts ...[]byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, bytes.Join(parts, nil), 0600); err != nil {
			t.Fatalf("failed to write %s: %v", name, err)
		}
		return path
	}

	tests := []struct {
		name      string
		certFile  string
		chainFile string
		wantCerts int
		wantErr   string
	}{
		{
			name:      "intermediate is appended",
			chainFile: writeChain("chain.pem", interPEM),
			wantCerts: 2,
		},
		{
			name: "combined file sends no key and no second leaf",
			chainFile: writeChain("combined.pem", leafPEM, interPEM, keyPEM,
				[]byte("trailing text\n")),
			wantCerts: 2,
		},
		{
			name:      "intermediate repeated in the chain file is sent once",
			chainFile: writeChain("twice.pem", interPEM, interPEM),
			wantCerts: 2,
		},
		{
			name:      "intermediate already in the certificate file is sent once",
			certFile:  writeChain("fullchain.pem", leafPEM, interPEM),
			chainFile: writeChain("only-chain.pem", interPEM),
			wantCerts: 2,
		},
		{
			name:      "chain file holding only the leaf adds nothing",
			chainFile: certFile,
			wantCerts: 1,
		},
		{
			name:      "key-only file is refused",
			chainFile: keyFile,
			wantErr:   "no PEM CERTIFICATE blocks found",
		},
		{
			name:      "non-PEM file is refused",
			chainFile: writeChain("garbage.pem", []byte("not a certificate\n")),
			wantErr:   "no PEM CERTIFICATE blocks found",
		},
		{
			name: "malformed certificate is refused",
			chainFile: writeChain("malformed.pem", pem.EncodeToMemory(
				&pem.Block{Type: "CERTIFICATE", Bytes: []byte("junk")})),
			wantErr: "failed to parse certificate",
		},
		{
			name: "undecodable certificate after the leaf is refused",
			chainFile: writeChain("undecodable.pem", leafPEM, []byte(
				"-----BEGIN CERTIFICATE-----\n!!!\n-----END CERTIFICATE-----\n")),
			wantErr: "failed to decode a PEM CERTIFICATE block",
		},
		{
			name:      "missing file is refused",
			chainFile: filepath.Join(dir, "absent-chain.pem"),
			wantErr:   "failed to read certificate chain",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cf := certFile
			if tt.certFile != "" {
				cf = tt.certFile
			}
			tlsConfig, err := server.loadTLSConfig(&HTTPConfig{
				CertFile: cf, KeyFile: keyFile, ChainFile: tt.chainFile,
			})
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("loadTLSConfig returned %v, want an error containing %q",
						err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("loadTLSConfig returned %v", err)
			}
			served := tlsConfig.Certificates[0].Certificate
			if len(served) != tt.wantCerts {
				t.Fatalf("certificate has %d blocks, want %d", len(served), tt.wantCerts)
			}
			for i, der := range served {
				if _, err := x509.ParseCertificate(der); err != nil {
					t.Errorf("served block %d is not a certificate: %v", i, err)
				}
			}
			if tt.wantCerts == 2 && !bytes.Equal(served[1], interBlock.Bytes) {
				t.Error("second served certificate is not the intermediate")
			}
		})
	}

	tlsConfig, err := server.loadTLSConfig(&HTTPConfig{CertFile: certFile, KeyFile: keyFile})
	if err != nil {
		t.Fatalf("loadTLSConfig returned %v", err)
	}
	if tlsConfig.MinVersion != tls.VersionTLS13 {
		t.Errorf("MinVersion = %#x, want TLS 1.3", tlsConfig.MinVersion)
	}
	if tlsConfig.CurvePreferences != nil {
		t.Errorf("CurvePreferences = %v, want nil so Go's post-quantum default applies",
			tlsConfig.CurvePreferences)
	}
}

// TestLoadTLSConfigHandshake checks over an in-memory connection that
// the served configuration refuses a TLS 1.2 client, and that a default
// client negotiates TLS 1.3 with the hybrid X25519MLKEM768 key exchange.
func TestLoadTLSConfigHandshake(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	certFile, keyFile := writeSelfSignedCert(t, dir)
	serverConfig, err := NewServer(&mockToolProvider{}).loadTLSConfig(&HTTPConfig{
		CertFile: certFile, KeyFile: keyFile,
	})
	if err != nil {
		t.Fatalf("loadTLSConfig returned %v", err)
	}
	certPEM, err := os.ReadFile(certFile)
	if err != nil {
		t.Fatalf("failed to read the certificate: %v", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(certPEM) {
		t.Fatal("failed to add the test certificate to the root pool")
	}

	tests := []struct {
		name       string
		maxVersion uint16
		wantErr    bool
	}{
		{name: "TLS 1.2 client is refused", maxVersion: tls.VersionTLS12, wantErr: true},
		{name: "default client uses TLS 1.3 and ML-KEM", wantErr: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			serverConn, clientConn := net.Pipe()
			defer clientConn.Close()
			serverDone := make(chan error, 1)
			go func() {
				tlsServer := tls.Server(serverConn, serverConfig)
				err := tlsServer.Handshake()
				// Closing unblocks a client still waiting on the pipe.
				serverConn.Close()
				serverDone <- err
			}()

			client := tls.Client(clientConn, &tls.Config{
				ServerName: "localhost",
				RootCAs:    roots,
				MinVersion: tls.VersionTLS12,
				MaxVersion: tt.maxVersion,
			})
			clientErr := client.Handshake()
			serverErr := <-serverDone

			if tt.wantErr {
				if clientErr == nil || serverErr == nil {
					t.Fatalf("handshake errors: client %v, server %v; want both to fail",
						clientErr, serverErr)
				}
				return
			}
			if clientErr != nil || serverErr != nil {
				t.Fatalf("handshake errors: client %v, server %v; want none",
					clientErr, serverErr)
			}
			state := client.ConnectionState()
			if state.Version != tls.VersionTLS13 {
				t.Errorf("negotiated version %#x, want TLS 1.3", state.Version)
			}
			if state.CurveID != tls.X25519MLKEM768 {
				t.Errorf("negotiated key exchange %v, want X25519MLKEM768", state.CurveID)
			}
		})
	}
}

// TestHandleHTTPRequestPassesTheRequestContext checks that a tool sees
// the caller's IP address and a request ID, whether the IP comes from
// the configured extractor or from a remote address without a port.
func TestHandleHTTPRequestPassesTheRequestContext(t *testing.T) {
	var gotIP, gotRequestID string
	server := NewServer(&mockToolProvider{
		executeFunc: func(ctx context.Context, _ string, _ map[string]any) (ToolResponse, error) {
			gotIP, _ = ctx.Value(auth.IPAddressContextKey).(string)
			gotRequestID = GetRequestIDFromContext(ctx)
			return NewToolSuccess("ok")
		},
	})
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"query"}}`

	t.Run("remote address without a port", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/mcp/v1", strings.NewReader(body))
		req.RemoteAddr = "192.0.2.1"
		server.handleHTTPRequest(httptest.NewRecorder(), req)
		if gotIP != "192.0.2.1" {
			t.Errorf("IP = %q, want 192.0.2.1", gotIP)
		}
		if gotRequestID == "" {
			t.Error("the tool saw no request ID")
		}
	})

	t.Run("configured extractor", func(t *testing.T) {
		server.ipExtractor = auth.NewIPExtractor(nil)
		defer func() { server.ipExtractor = nil }()
		req := httptest.NewRequest(http.MethodPost, "/mcp/v1", strings.NewReader(body))
		req.RemoteAddr = "192.0.2.2:5555"
		server.handleHTTPRequest(httptest.NewRecorder(), req)
		if gotIP != "192.0.2.2" {
			t.Errorf("IP = %q, want 192.0.2.2", gotIP)
		}
	})

	if id := GetRequestIDFromContext(context.Background()); id != "" {
		t.Errorf("GetRequestIDFromContext on an empty context = %q, want empty", id)
	}
}

// TestHandleHTTPRequestBodyErrors covers a body over the size limit,
// one that fails to read, and one that fails to close.
func TestHandleHTTPRequestBodyErrors(t *testing.T) {
	server := NewServer(&mockToolProvider{})

	t.Run("too large", func(t *testing.T) {
		handler := MaxBytesMiddleware(16)(http.HandlerFunc(server.handleHTTPRequest))
		req := httptest.NewRequest(http.MethodPost, "/mcp/v1",
			strings.NewReader(strings.Repeat("x", 64)))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("status = %d, want 413", w.Code)
		}
	})

	t.Run("read fails", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/mcp/v1", nil)
		req.Body = &erroringBody{readErr: errors.New("connection reset")}
		w := httptest.NewRecorder()
		server.handleHTTPRequest(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("status = %d, want 400", w.Code)
		}
	})

	t.Run("close fails", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/mcp/v1", nil)
		req.Body = &erroringBody{
			Reader:   strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`),
			closeErr: errors.New("close failed"),
		}
		w := httptest.NewRecorder()
		server.handleHTTPRequest(w, req)
		if w.Code != http.StatusOK {
			t.Errorf("status = %d, want 200 despite the close error", w.Code)
		}
	})

	t.Run("no body passes the limit through", func(t *testing.T) {
		called := false
		handler := MaxBytesMiddleware(16)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			called = true
		}))
		req := httptest.NewRequest(http.MethodGet, "/health", nil)
		handler.ServeHTTP(httptest.NewRecorder(), req)
		if !called {
			t.Error("the wrapped handler was not called")
		}
	})
}

// TestHandleHTTPRequestDebugAndTracing runs a successful and a failing
// request and a notification with debug logging and tracing enabled, and
// checks that the trace file records all three. Tracing is process-wide and cannot be
// turned off again, so this enables it for the rest of the package's
// tests, which do not depend on it. The trace file is set up once in
// TestMain, so a repeated run appends to it; only the lines this run
// adds are counted.
func TestHandleHTTPRequestDebugAndTracing(t *testing.T) {
	if err := tracing.Initialize(traceFile); err != nil {
		t.Fatalf("failed to initialize tracing: %v", err)
	}
	if !tracing.IsEnabled() {
		t.Skip("tracing was already initialized without a file in this process")
	}

	before, err := os.ReadFile(traceFile)
	if err != nil {
		t.Fatalf("failed to read the trace file: %v", err)
	}

	server := NewServer(&mockToolProvider{})
	server.debug = true

	if resp := postMCP(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"query"}}`); resp.Error != nil {
		t.Errorf("tools/call failed: %+v", resp.Error)
	}
	if resp := postMCP(t, server, `{"jsonrpc":"2.0","id":2,"method":"no/such/method"}`); resp.Error == nil {
		t.Error("an unknown method succeeded")
	}
	w := httptest.NewRecorder()
	server.handleHTTPRequest(w, httptest.NewRequest(http.MethodPost, "/mcp/v1",
		strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)))
	if w.Code != http.StatusAccepted {
		t.Errorf("notification status = %d, want 202", w.Code)
	}

	data, err := os.ReadFile(traceFile)
	if err != nil {
		t.Fatalf("failed to read the trace file: %v", err)
	}
	added := data[len(before):]
	if got := strings.Count(string(added), "\n"); got < 6 {
		t.Errorf("this run added %d trace entries, want a request and a response for each call:\n%s", got, added)
	}
}

// TestHTTPWriteFailuresAreLogged checks that a failed body write in the
// request, error and health handlers is logged rather than panicking.
func TestHTTPWriteFailuresAreLogged(t *testing.T) {
	server := NewServer(&mockToolProvider{})

	w := newFailingResponseWriter()
	req := httptest.NewRequest(http.MethodPost, "/mcp/v1",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	server.handleHTTPRequest(w, req)
	if w.code != http.StatusOK {
		t.Errorf("request handler status = %d, want 200", w.code)
	}

	w = newFailingResponseWriter()
	sendHTTPError(w, 1, -32603, "Internal error", nil)
	if w.code != http.StatusOK {
		t.Errorf("sendHTTPError status = %d, want 200", w.code)
	}

	w = newFailingResponseWriter()
	server.handleHealthCheck(w, httptest.NewRequest(http.MethodGet, "/health", nil))
	if w.code != http.StatusOK {
		t.Errorf("health check status = %d, want 200", w.code)
	}
}

// TestHTTPHandlersRejectBadParams covers each HTTP handler's params
// failures and the resource and prompt handlers without a provider.
func TestHTTPHandlersRejectBadParams(t *testing.T) {
	full := newStdioTestServer()
	bare := NewServer(&mockToolProvider{})
	ctx := context.Background()

	tests := []struct {
		name    string
		handler func(JSONRPCRequest) JSONRPCResponse
		params  any
		code    int
	}{
		{"tools/call unmarshallable", func(r JSONRPCRequest) JSONRPCResponse { return full.handleToolCallHTTP(ctx, r) }, make(chan int), -32602},
		{"tools/call wrong shape", func(r JSONRPCRequest) JSONRPCResponse { return full.handleToolCallHTTP(ctx, r) }, "text", -32602},
		{"resources/read unmarshallable", func(r JSONRPCRequest) JSONRPCResponse { return full.handleResourceReadHTTP(ctx, r) }, make(chan int), -32602},
		{"resources/read wrong shape", func(r JSONRPCRequest) JSONRPCResponse { return full.handleResourceReadHTTP(ctx, r) }, "text", -32602},
		{"resources/read without a provider", func(r JSONRPCRequest) JSONRPCResponse { return bare.handleResourceReadHTTP(ctx, r) }, nil, -32603},
		{"prompts/get unmarshallable", full.handlePromptGetHTTP, make(chan int), -32602},
		{"prompts/get wrong shape", full.handlePromptGetHTTP, "text", -32602},
		{"prompts/get without a provider", bare.handlePromptGetHTTP, nil, -32601},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := tt.handler(JSONRPCRequest{ID: 1, Params: tt.params})
			if resp.Error == nil || resp.Error.Code != tt.code {
				t.Errorf("error = %+v, want code %d", resp.Error, tt.code)
			}
		})
	}
}
