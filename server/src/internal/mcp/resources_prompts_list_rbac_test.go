/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package mcp_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/pgedge/ai-workbench/server/internal/mcp"
)

// resourceAccessDeniedText is the refusal the resource registry's RBAC
// gate returns.
func resourceAccessDeniedText(uri string) string {
	return fmt.Sprintf("Access denied: you do not have permission to read resource '%s'", uri)
}

// listedResources returns the URIs resources/list offers bearer.
func (f *rbacFixture) listedResources(t *testing.T, bearer string) []string {
	t.Helper()
	var result mcp.ResourcesListResult
	f.rpc(t, bearer, "resources/list", map[string]any{}, &result)
	if result.Resources == nil {
		t.Fatal("resources/list returned null resources")
	}
	uris := make([]string, 0, len(result.Resources))
	for _, r := range result.Resources {
		uris = append(uris, r.URI)
	}
	return uris
}

// readRefused reports whether resources/read refuses uri to bearer at
// the RBAC gate, as opposed to any later failure such as no database.
func (f *rbacFixture) readRefused(t *testing.T, bearer, uri string) bool {
	t.Helper()
	var content mcp.ResourceContent
	f.rpc(t, bearer, "resources/read", map[string]any{"uri": uri}, &content)
	return len(content.Contents) > 0 &&
		content.Contents[0].Text == resourceAccessDeniedText(uri)
}

// readResourceListed returns the URIs read_resource(list=true) offers
// bearer, and false when tools/call refuses read_resource itself.
func (f *rbacFixture) readResourceListed(t *testing.T, bearer string) ([]string, bool) {
	t.Helper()
	if f.callRefused(t, bearer, "read_resource") {
		return nil, false
	}
	var result mcp.ToolResponse
	f.rpc(t, bearer, "tools/call", map[string]any{
		"name": "read_resource", "arguments": map[string]any{"list": true},
	}, &result)
	if result.IsError || len(result.Content) == 0 {
		t.Fatalf("read_resource(list=true) failed: %+v", result)
	}
	uris := []string{}
	for _, line := range strings.Split(result.Content[0].Text, "\n") {
		if uri, ok := strings.CutPrefix(line, "URI: "); ok {
			uris = append(uris, uri)
		}
	}
	return uris, true
}

// listedPrompts returns the names prompts/list offers bearer.
func (f *rbacFixture) listedPrompts(t *testing.T, bearer string) []string {
	t.Helper()
	var result mcp.PromptsListResult
	f.rpc(t, bearer, "prompts/list", map[string]any{}, &result)
	if result.Prompts == nil {
		t.Fatal("prompts/list returned null prompts")
	}
	names := make([]string, 0, len(result.Prompts))
	for _, p := range result.Prompts {
		names = append(names, p.Name)
	}
	return names
}

// promptGetAdmitted reports whether prompts/get answers name to bearer
// with a result rather than an error.
func (f *rbacFixture) promptGetAdmitted(t *testing.T, bearer, name string) bool {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "prompts/get",
		"params": map[string]any{"name": name, "arguments": map[string]string{}},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/mcp/v1", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("prompts/get: status %d, body %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Result json.RawMessage `json:"result"`
		Error  *mcp.RPCError   `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("prompts/get: decode: %v", err)
	}
	return resp.Error == nil && len(resp.Result) > 0
}

// TestResourcesAndPromptsListMatchReadPrivileges covers resources/list,
// read_resource(list=true) and prompts/list on /mcp/v1 for each kind of
// principal: each lists exactly what that principal's resources/read or
// prompts/get admits.
func TestResourcesAndPromptsListMatchReadPrivileges(t *testing.T) {
	f := newRBACFixture(t)
	if len(f.resources) < 2 {
		t.Fatalf("expected the built-in resources, got %v", f.resources)
	}
	const sysInfo, connInfo = "pg://system_info", "pg://connection_info"
	for _, uri := range []string{sysInfo, connInfo} {
		if !slices.Contains(f.resources, uri) {
			t.Fatalf("resource %q is not registered by the server", uri)
		}
	}

	t.Run("no Authorization header", func(t *testing.T) {
		for _, method := range []string{"resources/list", "prompts/list"} {
			body := `{"jsonrpc":"2.0","id":1,"method":"` + method + `","params":{}}`
			req := httptest.NewRequest(http.MethodPost, "/mcp/v1", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			f.handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("%s: status %d, want %d", method, rec.Code, http.StatusUnauthorized)
			}
			for _, item := range append(slices.Clone(f.resources), f.prompts...) {
				if strings.Contains(rec.Body.String(), item) {
					t.Fatalf("%s: unauthenticated response names %q", method, item)
				}
			}
		}
	})

	tests := []struct {
		name   string
		bearer func(t *testing.T) string
		want   []string // resources expected listed; nil means every one
		// refused must be neither listed nor admitted by resources/read.
		refused []string
	}{
		{
			name: "superuser session",
			bearer: func(t *testing.T) string {
				f.userWithGrants(t, "root", true, nil)
				return f.sessionToken(t, "root")
			},
		},
		{
			name: "user granted one resource",
			bearer: func(t *testing.T) string {
				f.userWithGrants(t, "analyst", false,
					[]string{"read_resource", sysInfo})
				return f.sessionToken(t, "analyst")
			},
			want:    []string{sysInfo},
			refused: []string{connInfo},
		},
		{
			name: "user granted the wildcard",
			bearer: func(t *testing.T) string {
				f.userWithGrants(t, "operator", false, []string{"*"})
				return f.sessionToken(t, "operator")
			},
		},
		{
			name: "user with no grants",
			bearer: func(t *testing.T) string {
				f.userWithGrants(t, "visitor", false, nil)
				return f.sessionToken(t, "visitor")
			},
			want:    []string{},
			refused: []string{sysInfo, connInfo},
		},
		{
			name: "scoped API token of a wildcard user",
			bearer: func(t *testing.T) string {
				f.userWithGrants(t, "robot", false, []string{"*"})
				return f.apiToken(t, "robot", []string{"read_resource", connInfo})
			},
			want:    []string{connInfo},
			refused: []string{sysInfo},
		},
		{
			name: "scoped API token of a superuser",
			bearer: func(t *testing.T) string {
				f.userWithGrants(t, "rootbot", true, nil)
				return f.apiToken(t, "rootbot", []string{sysInfo})
			},
			want:    []string{sysInfo},
			refused: []string{connInfo},
		},
		{
			name: "scoped API token naming a resource its owner lacks",
			bearer: func(t *testing.T) string {
				f.userWithGrants(t, "narrowbot", false, []string{sysInfo})
				return f.apiToken(t, "narrowbot", []string{sysInfo, connInfo})
			},
			// A scope narrows the owner's privileges; it never adds one.
			want:    []string{sysInfo},
			refused: []string{connInfo},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bearer := tt.bearer(t)
			want := tt.want
			if want == nil {
				want = f.resources
			}
			want = slices.Sorted(slices.Values(want))

			listed := f.listedResources(t, bearer)
			if !slices.Equal(slices.Sorted(slices.Values(listed)), want) {
				t.Errorf("resources/list = %v, want %v", listed, want)
			}
			for _, uri := range tt.refused {
				if !f.readRefused(t, bearer, uri) {
					t.Errorf("resource %q admitted by resources/read, want it refused", uri)
				}
			}
			for _, uri := range f.resources {
				isListed := slices.Contains(listed, uri)
				if refused := f.readRefused(t, bearer, uri); refused == isListed {
					t.Errorf("resource %q: listed=%v but resources/read refused=%v",
						uri, isListed, refused)
				}
			}

			if viaTool, ok := f.readResourceListed(t, bearer); ok &&
				!slices.Equal(slices.Sorted(slices.Values(viaTool)), want) {
				t.Errorf("read_resource(list=true) = %v, want %v", viaTool, want)
			}

			// prompts/get has no privilege check, so every principal
			// that reaches it is offered every prompt.
			listedPrompts := f.listedPrompts(t, bearer)
			for _, name := range f.prompts {
				isListed := slices.Contains(listedPrompts, name)
				if admitted := f.promptGetAdmitted(t, bearer, name); admitted != isListed {
					t.Errorf("prompt %q: listed=%v but prompts/get admitted=%v",
						name, isListed, admitted)
				}
			}
		})
	}
}
