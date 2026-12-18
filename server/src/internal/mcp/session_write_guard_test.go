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
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const guardCORSOrigin = "https://dba.example.com"

type guardCase struct {
	name        string
	corsOrigin  string
	method      string
	path        string
	cookie      bool
	bearer      bool
	contentType string
	body        string
	headers     map[string]string
	host        string
	tls         bool
	want        int
}

func TestSessionWriteGuard(t *testing.T) {
	const jsonBody = `{"username":"x"}`
	sameOrigin := map[string]string{"Sec-Fetch-Site": "same-origin"}

	tests := []guardCase{
		// Content-Type layer.
		{name: "cookie, text/plain body", cookie: true, contentType: "text/plain", body: jsonBody, headers: sameOrigin, want: http.StatusUnsupportedMediaType},
		{name: "cookie, form body", cookie: true, contentType: "application/x-www-form-urlencoded", body: "a=b", headers: sameOrigin, want: http.StatusUnsupportedMediaType},
		{name: "cookie, multipart body", cookie: true, contentType: "multipart/form-data; boundary=x", body: "--x--", headers: sameOrigin, want: http.StatusUnsupportedMediaType},
		{name: "cookie, body without Content-Type", cookie: true, body: jsonBody, headers: sameOrigin, want: http.StatusUnsupportedMediaType},
		{name: "cookie, malformed Content-Type", cookie: true, contentType: "application/json; =", body: jsonBody, headers: sameOrigin, want: http.StatusUnsupportedMediaType},
		{name: "cookie, application/json", cookie: true, contentType: "application/json", body: jsonBody, headers: sameOrigin, want: http.StatusOK},
		{name: "cookie, application/json with charset", cookie: true, contentType: "Application/JSON; charset=utf-8", body: jsonBody, headers: sameOrigin, want: http.StatusOK},
		{name: "cookie, bodyless POST same-origin", cookie: true, headers: sameOrigin, want: http.StatusOK},
		{name: "cookie, bodyless DELETE no metadata", method: http.MethodDelete, cookie: true, want: http.StatusOK},
		{name: "cookie, PUT text/plain", method: http.MethodPut, cookie: true, contentType: "text/plain", body: jsonBody, headers: sameOrigin, want: http.StatusUnsupportedMediaType},
		{name: "cookie, PATCH text/plain", method: http.MethodPatch, cookie: true, contentType: "text/plain", body: jsonBody, headers: sameOrigin, want: http.StatusUnsupportedMediaType},

		// Fetch Metadata layer.
		{name: "same-site without Origin", cookie: true, headers: map[string]string{"Sec-Fetch-Site": "same-site"}, corsOrigin: guardCORSOrigin, want: http.StatusForbidden},
		{name: "same-site with foreign Origin", cookie: true, headers: map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "http://localhost:9999"}, corsOrigin: guardCORSOrigin, want: http.StatusForbidden},
		{name: "same-site with Origin equal to cors_origin", cookie: true, contentType: "application/json", body: jsonBody, headers: map[string]string{"Sec-Fetch-Site": "same-site", "Origin": guardCORSOrigin}, corsOrigin: guardCORSOrigin, want: http.StatusOK},
		{name: "cross-site with Origin equal to cors_origin", cookie: true, headers: map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": guardCORSOrigin}, corsOrigin: guardCORSOrigin, want: http.StatusOK},
		{name: "cross-site", cookie: true, headers: map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example.net"}, corsOrigin: guardCORSOrigin, want: http.StatusForbidden},
		{name: "cross-site, no cors_origin", cookie: true, headers: map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example.net"}, want: http.StatusForbidden},
		{name: "same-site, wildcard cors_origin matches nothing", cookie: true, headers: map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "https://any.example.net"}, corsOrigin: "*", want: http.StatusForbidden},
		{name: "no metadata, wildcard cors_origin matches nothing", cookie: true, host: "dba.internal:8080", headers: map[string]string{"Origin": "https://any.example.net"}, corsOrigin: "*", want: http.StatusForbidden},
		{name: "Sec-Fetch-Site none", cookie: true, headers: map[string]string{"Sec-Fetch-Site": "none"}, want: http.StatusOK},
		{name: "same-origin wins over a foreign Origin", cookie: true, headers: map[string]string{"Sec-Fetch-Site": "same-origin", "Origin": "http://proxy.internal:5173"}, want: http.StatusOK},
		{name: "unknown Sec-Fetch-Site", cookie: true, headers: map[string]string{"Sec-Fetch-Site": "Same-Origin"}, want: http.StatusForbidden},
		{name: "cross-site refused before Content-Type", cookie: true, contentType: "text/plain", body: jsonBody, headers: map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "http://dba.example.com:8080"}, corsOrigin: guardCORSOrigin, want: http.StatusForbidden},

		// No Fetch Metadata: Origin decides.
		{name: "no metadata, foreign Origin", cookie: true, headers: map[string]string{"Origin": "http://localhost:9999"}, want: http.StatusForbidden},
		{name: "no metadata, null Origin", cookie: true, headers: map[string]string{"Origin": "null"}, want: http.StatusForbidden},
		{name: "no metadata, no Origin", cookie: true, contentType: "application/json", body: jsonBody, want: http.StatusOK},
		{name: "no metadata, Origin equal to cors_origin", cookie: true, headers: map[string]string{"Origin": guardCORSOrigin}, corsOrigin: guardCORSOrigin, want: http.StatusOK},
		{name: "no metadata, Origin equal to Host", cookie: true, host: "dba.internal:8080", headers: map[string]string{"Origin": "http://dba.internal:8080"}, want: http.StatusOK},
		{name: "no metadata, Origin on another port of Host", cookie: true, host: "dba.internal:8080", headers: map[string]string{"Origin": "http://dba.internal:9999"}, want: http.StatusForbidden},
		{name: "no metadata, Origin with other scheme than TLS", cookie: true, host: "dba.internal", tls: true, headers: map[string]string{"Origin": "http://dba.internal"}, want: http.StatusForbidden},
		{name: "no metadata, Origin matches TLS Host", cookie: true, host: "dba.internal", tls: true, headers: map[string]string{"Origin": "https://dba.internal"}, want: http.StatusOK},
		{name: "no metadata, Origin matches forwarded host and proto", cookie: true, host: "backend:8080", headers: map[string]string{"Origin": "https://dba.example.com", "X-Forwarded-Proto": "https", "X-Forwarded-Host": "dba.example.com, backend"}, want: http.StatusOK},
		{name: "no metadata, proxy drops the port from Host", cookie: true, host: "dba.internal", headers: map[string]string{"Origin": "http://dba.internal:8080"}, want: http.StatusForbidden},
		{name: "no metadata, proxy forwards the host with its port", cookie: true, host: "dba.internal", headers: map[string]string{"Origin": "http://dba.internal:8080", "X-Forwarded-Host": "dba.internal:8080"}, want: http.StatusOK},
		{name: "no metadata, Origin scheme differs from forwarded proto", cookie: true, host: "dba.example.com", headers: map[string]string{"Origin": "http://dba.example.com", "X-Forwarded-Proto": "https"}, want: http.StatusForbidden},

		// Requests the guard leaves alone.
		{name: "bearer, text/plain cross-site", bearer: true, contentType: "text/plain", body: jsonBody, headers: map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example.net"}, want: http.StatusOK},
		{name: "bearer and cookie, text/plain", bearer: true, cookie: true, contentType: "text/plain", body: jsonBody, want: http.StatusOK},
		{name: "no credential, text/plain", contentType: "text/plain", body: jsonBody, want: http.StatusOK},
		{name: "GET with cookie cross-site", method: http.MethodGet, cookie: true, headers: map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example.net"}, want: http.StatusOK},
		{name: "HEAD with cookie cross-site", method: http.MethodHead, cookie: true, headers: map[string]string{"Sec-Fetch-Site": "cross-site"}, want: http.StatusOK},
		{name: "OPTIONS with cookie cross-site", method: http.MethodOptions, cookie: true, headers: map[string]string{"Sec-Fetch-Site": "cross-site"}, want: http.StatusOK},

		// Every path is guarded; none can be spelt to slip past.
		{name: "MCP endpoint, cookie cross-site", path: mcpEndpointPath, cookie: true, contentType: "application/json", body: jsonBody, headers: map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example.net"}, want: http.StatusForbidden},
		{name: "MCP endpoint with trailing slash", path: "/mcp/v1/", cookie: true, headers: map[string]string{"Sec-Fetch-Site": "same-site"}, want: http.StatusForbidden},
		{name: "MCP endpoint with encoded slash", path: "/mcp%2Fv1", cookie: true, contentType: "text/plain", body: jsonBody, headers: sameOrigin, want: http.StatusUnsupportedMediaType},
		{name: "uncleaned API path", path: "/api/v1//rbac/../rbac/users", cookie: true, headers: map[string]string{"Sec-Fetch-Site": "cross-site"}, want: http.StatusForbidden},
		{name: "MCP endpoint, bearer cross-site", path: mcpEndpointPath, bearer: true, contentType: "application/json", body: jsonBody, headers: map[string]string{"Sec-Fetch-Site": "cross-site"}, want: http.StatusOK},

		// The login endpoint is guarded without a credential.
		{name: "login, same-site text/plain", path: "/api/v1/auth/login", contentType: "text/plain", body: jsonBody, headers: map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "http://dba.example.com:8080"}, corsOrigin: guardCORSOrigin, want: http.StatusForbidden},
		{name: "login, same-origin text/plain", path: "/api/v1/auth/login", contentType: "text/plain", body: jsonBody, headers: sameOrigin, want: http.StatusUnsupportedMediaType},
		{name: "login, curl without Content-Type", path: "/api/v1/auth/login", body: jsonBody, want: http.StatusUnsupportedMediaType},
		{name: "login, same-origin JSON", path: "/api/v1/auth/login", contentType: "application/json", body: jsonBody, headers: sameOrigin, want: http.StatusOK},
		{name: "login, curl JSON", path: "/api/v1/auth/login", contentType: "application/json", body: jsonBody, want: http.StatusOK},
		{name: "login, uncleaned path", path: "/api/v1//auth/login/", headers: map[string]string{"Sec-Fetch-Site": "cross-site"}, want: http.StatusForbidden},
		{name: "login, bearer header", path: "/api/v1/auth/login", bearer: true, contentType: "text/plain", body: jsonBody, want: http.StatusUnsupportedMediaType},
		{name: "logout without cookie is left alone", path: "/api/v1/auth/logout", headers: map[string]string{"Sec-Fetch-Site": "cross-site"}, want: http.StatusOK},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotBody string
			next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("reading the body: %v", err)
				}
				gotBody = string(b)
				w.WriteHeader(http.StatusOK)
			})
			rec := httptest.NewRecorder()
			sessionWriteGuard(tt.corsOrigin)(next).ServeHTTP(rec, newGuardRequest(tt))

			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d; body %q", rec.Code, tt.want, rec.Body.String())
			}
			if tt.want == http.StatusOK {
				if gotBody != tt.body {
					t.Errorf("handler read body %q, want %q", gotBody, tt.body)
				}
				return
			}
			var resp map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp["error"] == "" {
				t.Errorf("body %q is not a JSON error (%v)", rec.Body.String(), err)
			}
		})
	}
}

func newGuardRequest(tt guardCase) *http.Request {
	method := tt.method
	if method == "" {
		method = http.MethodPost
	}
	path := tt.path
	if path == "" {
		path = "/api/v1/rbac/users"
	}
	var body io.Reader
	if tt.body != "" {
		body = strings.NewReader(tt.body)
	}
	req := httptest.NewRequest(method, path, body)
	if tt.host != "" {
		req.Host = tt.host
	}
	if tt.tls {
		req.TLS = &tls.ConnectionState{}
	} else {
		req.TLS = nil
	}
	if tt.cookie {
		req.AddCookie(&http.Cookie{Name: "session_token", Value: "session", Secure: true, HttpOnly: true})
	}
	if tt.bearer {
		req.Header.Set("Authorization", "Bearer token")
	}
	if tt.contentType != "" {
		req.Header.Set("Content-Type", tt.contentType)
	}
	for k, v := range tt.headers {
		req.Header.Set(k, v)
	}
	return req
}

// TestSessionWriteGuardRefusesRepeatedHeaders checks that a header a
// browser sends once is not trusted when it arrives twice.
func TestSessionWriteGuardRefusesRepeatedHeaders(t *testing.T) {
	tests := []struct {
		name   string
		header string
		values []string
		body   string
		want   int
	}{
		{"Sec-Fetch-Site", "Sec-Fetch-Site", []string{"same-origin", "cross-site"}, "", http.StatusForbidden},
		{"Origin", "Origin", []string{"http://example.com", "http://example.com"}, "", http.StatusForbidden},
		{"Content-Type", "Content-Type", []string{"application/json", "text/plain"}, "{}", http.StatusUnsupportedMediaType},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/memories", strings.NewReader(tt.body))
			req.Host = "example.com"
			req.AddCookie(&http.Cookie{Name: "session_token", Value: "session", Secure: true, HttpOnly: true})
			req.Header[tt.header] = tt.values
			rec := httptest.NewRecorder()
			sessionWriteGuard("")(http.NotFoundHandler()).ServeHTTP(rec, req)
			if rec.Code != tt.want {
				t.Errorf("status = %d, want %d", rec.Code, tt.want)
			}
		})
	}
}

// errReader fails every read.
type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

func TestRequestHasBody(t *testing.T) {
	tests := []struct {
		name     string
		length   int64
		body     io.ReadCloser
		want     bool
		wantRest string
	}{
		{"known length", 3, io.NopCloser(strings.NewReader("abc")), true, "abc"},
		{"zero length", 0, io.NopCloser(strings.NewReader("")), false, ""},
		{"nil body", -1, nil, false, ""},
		{"NoBody", -1, http.NoBody, false, ""},
		{"unknown length, empty", -1, io.NopCloser(strings.NewReader("")), false, ""},
		{"unknown length, content", -1, io.NopCloser(strings.NewReader("chunked")), true, "chunked"},
		{"unknown length, read error", -1, io.NopCloser(errReader{}), true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := &http.Request{ContentLength: tt.length, Body: tt.body}
			if got := requestHasBody(req); got != tt.want {
				t.Errorf("requestHasBody = %v, want %v", got, tt.want)
			}
			if req.Body == nil || req.Body == http.NoBody || tt.name == "unknown length, read error" {
				return
			}
			rest, err := io.ReadAll(req.Body)
			if err != nil {
				t.Fatalf("reading the restored body: %v", err)
			}
			if string(rest) != tt.wantRest {
				t.Errorf("restored body = %q, want %q", rest, tt.wantRest)
			}
			if err := req.Body.Close(); err != nil {
				t.Errorf("closing the restored body: %v", err)
			}
		})
	}
}

// failingWriter fails every body write, so writeRESTError's encode
// error path runs.
type failingWriter struct{ *httptest.ResponseRecorder }

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func TestWriteRESTErrorToleratesWriteFailure(t *testing.T) {
	rec := httptest.NewRecorder()
	writeRESTError(failingWriter{rec}, http.StatusForbidden, "refused")
	if rec.Code != http.StatusForbidden {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusForbidden)
	}
}

// TestBuildHTTPHandlerSkipsSessionGuardWithoutAuth checks that a server
// with authentication disabled, where the cookie is no credential, does
// not apply the guard.
func TestBuildHTTPHandlerSkipsSessionGuardWithoutAuth(t *testing.T) {
	handler, err := NewServer(&mockToolProvider{}).HTTPHandlerForTesting(&HTTPConfig{})
	if err != nil {
		t.Fatalf("HTTPHandlerForTesting returned %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/rbac/users", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.AddCookie(&http.Cookie{Name: "session_token", Value: "session", Secure: true, HttpOnly: true})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want %d from the unrouted path", rec.Code, http.StatusNotFound)
	}
}
