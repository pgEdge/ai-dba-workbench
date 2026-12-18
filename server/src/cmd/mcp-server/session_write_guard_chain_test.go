/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pgedge/ai-workbench/server/internal/api"
	"github.com/pgedge/ai-workbench/server/internal/auth"
	"github.com/pgedge/ai-workbench/server/internal/config"
	"github.com/pgedge/ai-workbench/server/internal/mcp"
)

// guardChain returns the handler chain the server serves, with the
// production routes and authentication wrapper, and a superuser's
// session token.
func guardChain(t *testing.T) (http.Handler, *auth.AuthStore, string) {
	t.Helper()
	store := newUserInfoTestStore(t)
	if err := store.CreateUser("chainadmin", "Password1234", "", "", ""); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := store.SetUserSuperuser("chainadmin", true); err != nil {
		t.Fatalf("SetUserSuperuser: %v", err)
	}
	session, _, err := store.AuthenticateUser("chainadmin", "Password1234")
	if err != nil {
		t.Fatalf("AuthenticateUser: %v", err)
	}

	limiter := auth.NewRateLimiter(15, 100)
	t.Cleanup(limiter.Stop)
	deps := &HandlerDependencies{
		Config:         &config.Config{},
		AuthStore:      store,
		RateLimiter:    limiter,
		IPExtractor:    auth.NewIPExtractor(nil),
		RegisterCloser: func(f func()) { t.Cleanup(f) },
	}
	chain, err := mcp.NewServer(&shutdownTestToolStub{}).HTTPHandlerForTesting(&mcp.HTTPConfig{
		AuthStore:     store,
		SetupHandlers: SetupHandlers(deps),
	})
	if err != nil {
		t.Fatalf("HTTPHandlerForTesting: %v", err)
	}
	return chain, store, session
}

type chainRequest struct {
	name        string
	path        string
	cookie      bool
	auth        string
	contentType string
	body        string
	headers     map[string]string
	want        int
}

func serveChain(t *testing.T, chain http.Handler, session string, tt chainRequest) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, tt.path, strings.NewReader(tt.body))
	if tt.contentType != "" {
		req.Header.Set("Content-Type", tt.contentType)
	}
	if tt.auth != "" {
		req.Header.Set("Authorization", tt.auth)
	}
	for k, v := range tt.headers {
		req.Header.Set(k, v)
	}
	if tt.cookie {
		req.AddCookie(&http.Cookie{Name: api.SessionCookieName, Value: session, Secure: true, HttpOnly: true})
	}
	rec := httptest.NewRecorder()
	chain.ServeHTTP(rec, req)
	if rec.Code != tt.want {
		t.Fatalf("status = %d, want %d; body %q", rec.Code, tt.want, rec.Body.String())
	}
	return rec
}

// TestSessionWriteGuardCreateUser sends user-creation requests with a
// superuser's session cookie, and checks that a body a page could send
// without a preflight, or a request a browser marks as from another
// origin, creates nobody.
func TestSessionWriteGuardCreateUser(t *testing.T) {
	chain, store, session := guardChain(t)
	sibling := map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "http://example.com:8080"}
	sameOrigin := map[string]string{"Sec-Fetch-Site": "same-origin"}

	tests := []chainRequest{
		{name: "text/plain from a sibling origin", cookie: true, contentType: "text/plain;charset=UTF-8", headers: sibling, want: http.StatusForbidden},
		{name: "text/plain without fetch metadata", cookie: true, contentType: "text/plain;charset=UTF-8", want: http.StatusUnsupportedMediaType},
		{name: "text/plain from the same origin", cookie: true, contentType: "text/plain", headers: sameOrigin, want: http.StatusUnsupportedMediaType},
		{name: "plain HTTP, Host without its port", cookie: true, contentType: "application/json", headers: map[string]string{"Origin": "http://example.com:8080"}, want: http.StatusForbidden},
		{name: "cookie with a bogus Authorization header", cookie: true, auth: "Basic Zm9vOmJhcg==", contentType: "text/plain", headers: sibling, want: http.StatusUnauthorized},
		{name: "JSON from the same origin", cookie: true, contentType: "application/json", headers: sameOrigin, want: http.StatusCreated},
		{name: "plain HTTP, forwarded host with its port", cookie: true, contentType: "application/json", headers: map[string]string{"Origin": "http://example.com:8080", "X-Forwarded-Host": "example.com:8080"}, want: http.StatusCreated},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			username := fmt.Sprintf("guarded%d", i)
			tt.path = "/api/v1/rbac/users"
			tt.body = fmt.Sprintf(`{"username":%q,"password":"Password1234","is_superuser":true}`, username)
			serveChain(t, chain, session, tt)

			_, lookupErr := store.GetUserID(username)
			if created := lookupErr == nil; created != (tt.want == http.StatusCreated) {
				t.Errorf("user created = %v with status %d", created, tt.want)
			}
		})
	}
}

// TestSessionWriteGuardLogin checks that a page cannot sign a browser in
// to an account of its choosing.
func TestSessionWriteGuardLogin(t *testing.T) {
	chain, _, session := guardChain(t)
	const creds = `{"username":"chainadmin","password":"Password1234"}`

	tests := []chainRequest{
		{name: "same-site text/plain", contentType: "text/plain", headers: map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "http://example.com:8080"}, want: http.StatusForbidden},
		{name: "same-origin text/plain", contentType: "text/plain", headers: map[string]string{"Sec-Fetch-Site": "same-origin"}, want: http.StatusUnsupportedMediaType},
		{name: "same-origin JSON", contentType: "application/json", headers: map[string]string{"Sec-Fetch-Site": "same-origin"}, want: http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.path = auth.LoginPath
			tt.body = creds
			rec := serveChain(t, chain, session, tt)

			issued := strings.Contains(rec.Header().Get("Set-Cookie"), api.SessionCookieName+"=")
			if issued != (tt.want == http.StatusOK) {
				t.Errorf("session cookie issued = %v with status %d", issued, tt.want)
			}
		})
	}
}

// TestSessionWriteGuardMCPEndpoint checks that the MCP endpoint, whose
// clients use bearer tokens, gets the same guard for the cookie.
func TestSessionWriteGuardMCPEndpoint(t *testing.T) {
	chain, _, session := guardChain(t)
	const toolsList = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`

	tests := []chainRequest{
		{name: "cookie, foreign Origin", cookie: true, contentType: "application/json", headers: map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example.net"}, want: http.StatusForbidden},
		{name: "cookie, text/plain without Origin", cookie: true, contentType: "text/plain", headers: map[string]string{"Sec-Fetch-Site": "same-origin"}, want: http.StatusUnsupportedMediaType},
		{name: "cookie, same-origin JSON", cookie: true, contentType: "application/json", headers: map[string]string{"Sec-Fetch-Site": "same-origin"}, want: http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.path = "/mcp/v1"
			tt.body = toolsList
			serveChain(t, chain, session, tt)
		})
	}
}
