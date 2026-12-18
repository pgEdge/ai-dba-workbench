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
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/pgedge/ai-workbench/server/internal/auth"
	"github.com/pgedge/ai-workbench/server/internal/config"
	"github.com/pgedge/ai-workbench/server/internal/resources"
	"github.com/pgedge/ai-workbench/server/internal/tools"
)

// TestMCPToolHandler_ListToolsStableOrder lists the real tool set
// through GET /api/v1/mcp/tools, the list the web client sends to the
// LLM, and requires the same name-sorted order on every request.
func TestMCPToolHandler_ListToolsStableOrder(t *testing.T) {
	store, err := auth.NewAuthStore(t.TempDir(), 0, 0, auth.AuditKeyForTesting())
	if err != nil {
		t.Fatalf("creating auth store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cfg := &config.Config{}
	resourceReg := resources.NewContextAwareRegistry(nil, cfg, store, nil)
	provider := tools.NewContextAwareProvider(nil, resourceReg, nil, cfg, store, nil, nil)

	mux := http.NewServeMux()
	asSuperuser := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			ctx := context.WithValue(r.Context(), auth.IsSuperuserContextKey, true)
			h(w, r.WithContext(ctx))
		}
	}
	NewMCPToolHandler(provider).RegisterRoutes(mux, asSuperuser)

	listNames := func() []string {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/mcp/tools", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
		}
		var resp toolListResponse
		if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		names := make([]string, 0, len(resp.Tools))
		for _, tool := range resp.Tools {
			names = append(names, tool.Name)
		}
		return names
	}

	first := listNames()
	if len(first) < 2 {
		t.Fatalf("expected the full tool set, got %v", first)
	}
	if !slices.IsSorted(first) {
		t.Fatalf("tools not sorted by name: %v", first)
	}
	for i := 0; i < 20; i++ {
		if got := listNames(); !slices.Equal(got, first) {
			t.Fatalf("request %d: order changed: %v, first request %v", i, got, first)
		}
	}
}
