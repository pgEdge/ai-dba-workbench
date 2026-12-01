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
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pgedge/ai-workbench/server/internal/auth"
	"github.com/pgedge/ai-workbench/server/internal/mcp"
)

// TestSessionWriteGuardThroughServerChain sends user-creation requests
// with a superuser's session cookie through the handler chain the server
// serves, and checks that a body a page could send without a preflight,
// or a request a browser marks as from another origin, creates nobody.
func TestSessionWriteGuardThroughServerChain(t *testing.T) {
	rbac, store, cleanup := createTestRBACHandler(t)
	defer cleanup()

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

	wrap := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			ctx, err := auth.AuthenticateRequest(r, store)
			if err != nil {
				http.Error(w, "unauthenticated", http.StatusUnauthorized)
				return
			}
			h(w, r.WithContext(ctx))
		}
	}
	chain, err := mcp.NewServer(nil).HTTPHandlerForTesting(&mcp.HTTPConfig{
		AuthStore: store,
		SetupHandlers: func(mux *http.ServeMux) error {
			rbac.RegisterRoutes(mux, wrap)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("HTTPHandlerForTesting: %v", err)
	}

	tests := []struct {
		name        string
		contentType string
		headers     map[string]string
		want        int
	}{
		{
			name:        "text/plain from a sibling origin",
			contentType: "text/plain;charset=UTF-8",
			headers: map[string]string{
				"Sec-Fetch-Site": "same-site",
				"Origin":         "http://example.com:8080",
			},
			want: http.StatusForbidden,
		},
		{
			name:        "text/plain without fetch metadata",
			contentType: "text/plain;charset=UTF-8",
			want:        http.StatusUnsupportedMediaType,
		},
		{
			name:        "text/plain from the same origin",
			contentType: "text/plain",
			headers:     map[string]string{"Sec-Fetch-Site": "same-origin"},
			want:        http.StatusUnsupportedMediaType,
		},
		{
			name:        "JSON from the same origin",
			contentType: "application/json",
			headers:     map[string]string{"Sec-Fetch-Site": "same-origin"},
			want:        http.StatusCreated,
		},
	}

	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			username := fmt.Sprintf("guarded%d", i)
			body := fmt.Sprintf(`{"username":%q,"password":"Password1234","is_superuser":true}`, username)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/rbac/users", strings.NewReader(body))
			req.Header.Set("Content-Type", tt.contentType)
			for k, v := range tt.headers {
				req.Header.Set(k, v)
			}
			req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: session})
			rec := httptest.NewRecorder()

			chain.ServeHTTP(rec, req)

			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d; body %q", rec.Code, tt.want, rec.Body.String())
			}
			_, lookupErr := store.GetUserID(username)
			if created := lookupErr == nil; created != (tt.want == http.StatusCreated) {
				t.Errorf("user created = %v with status %d", created, rec.Code)
			}
		})
	}
}
