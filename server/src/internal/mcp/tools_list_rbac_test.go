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
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pgedge/ai-workbench/server/internal/auth"
	"github.com/pgedge/ai-workbench/server/internal/config"
	"github.com/pgedge/ai-workbench/server/internal/database"
	"github.com/pgedge/ai-workbench/server/internal/mcp"
	"github.com/pgedge/ai-workbench/server/internal/resources"
	"github.com/pgedge/ai-workbench/server/internal/tools"
	"golang.org/x/crypto/bcrypt"
)

const rbacTestPassword = "Password1234"

// publicTools mirrors the memory tools registerMCPPrivileges marks
// public, so the no-grant and scoped-token cases exercise that path.
var publicTools = map[string]bool{
	"store_memory": true, "recall_memories": true, "delete_memory": true,
}

// recoveringProvider runs the real provider but turns a panic into a
// tool error. A handler only runs once the RBAC gate has admitted the
// call, and some panic against this test's pool-less datastore.
type recoveringProvider struct {
	*tools.ContextAwareProvider
}

func (p recoveringProvider) Execute(ctx context.Context, name string,
	args map[string]any) (resp mcp.ToolResponse, err error) {

	defer func() {
		if r := recover(); r != nil {
			resp, err = mcp.NewToolError(fmt.Sprintf("handler panicked: %v", r))
		}
	}()
	return p.ContextAwareProvider.Execute(ctx, name, args)
}

type rbacFixture struct {
	store   *auth.AuthStore
	handler http.Handler
	all     []string
}

// newRBACFixture serves /mcp/v1 behind the real auth middleware with
// every tool the provider can register, each with a privilege
// registered as the server registers them.
func newRBACFixture(t *testing.T) *rbacFixture {
	t.Helper()
	store, err := auth.NewAuthStore(t.TempDir(), 0, 0, auth.AuditKeyForTesting())
	if err != nil {
		t.Fatalf("NewAuthStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	store.SetBcryptCostForTesting(t, bcrypt.MinCost)

	kbPath := filepath.Join(t.TempDir(), "kb.db")
	if err := os.WriteFile(kbPath, nil, 0o600); err != nil {
		t.Fatalf("write knowledgebase file: %v", err)
	}
	cfg := &config.Config{Knowledgebase: config.KnowledgebaseConfig{
		Enabled: true, DatabasePath: kbPath,
	}}
	clientManager := database.NewClientManager(nil)
	t.Cleanup(func() { _ = clientManager.CloseAll() })
	resourceReg := resources.NewContextAwareRegistry(clientManager, cfg, store, nil)
	provider := tools.NewContextAwareProvider(clientManager, resourceReg, nil,
		cfg, store, nil, database.NewTestDatastore(nil))

	f := &rbacFixture{store: store}
	for _, tool := range provider.List() {
		f.all = append(f.all, tool.Name)
		if tools.IsRBACExempt(tool.Name) {
			continue
		}
		if _, err := store.RegisterMCPPrivilege(tool.Name, auth.MCPPrivilegeTypeTool,
			tool.Name, publicTools[tool.Name]); err != nil {
			t.Fatalf("RegisterMCPPrivilege %q: %v", tool.Name, err)
		}
	}
	slices.Sort(f.all)

	server := mcp.NewServer(recoveringProvider{provider})
	f.handler, err = mcp.BuildHTTPHandlerForTest(server, &mcp.HTTPConfig{AuthStore: store})
	if err != nil {
		t.Fatalf("build handler: %v", err)
	}
	return f
}

// userWithGrants creates a user in a group holding grants, which may
// be nil for a user in no group, and returns the user's ID.
func (f *rbacFixture) userWithGrants(t *testing.T, name string, superuser bool,
	grants []string) int64 {

	t.Helper()
	if err := f.store.CreateUser(name, rbacTestPassword, "", "", ""); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if superuser {
		if err := f.store.SetUserSuperuser(name, true); err != nil {
			t.Fatalf("SetUserSuperuser: %v", err)
		}
	}
	userID, err := f.store.GetUserID(name)
	if err != nil {
		t.Fatalf("GetUserID: %v", err)
	}
	if grants == nil {
		return userID
	}
	groupID, err := f.store.CreateGroup(name+"-group", "")
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	for _, g := range grants {
		if err := f.store.GrantMCPPrivilegeByName(groupID, g); err != nil {
			t.Fatalf("grant %q: %v", g, err)
		}
	}
	if err := f.store.AddUserToGroup(groupID, userID); err != nil {
		t.Fatalf("AddUserToGroup: %v", err)
	}
	return userID
}

func (f *rbacFixture) sessionToken(t *testing.T, name string) string {
	t.Helper()
	token, _, err := f.store.AuthenticateUser(name, rbacTestPassword)
	if err != nil {
		t.Fatalf("AuthenticateUser: %v", err)
	}
	return token
}

func (f *rbacFixture) apiToken(t *testing.T, owner string, scope []string) string {
	t.Helper()
	raw, stored, err := f.store.AsActor(auth.SystemActor()).CreateToken(owner,
		owner+" token", nil, true)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	if err := f.store.AsActor(auth.SystemActor()).SetTokenMCPScopeByNames(
		stored.ID, scope, true); err != nil {
		t.Fatalf("SetTokenMCPScopeByNames: %v", err)
	}
	return raw
}

// rpc posts one JSON-RPC request to /mcp/v1 as bearer and decodes the
// result into out.
func (f *rbacFixture) rpc(t *testing.T, bearer, method string, params any, out any) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": method, "params": params,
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
		t.Fatalf("%s: status %d, body %s", method, rec.Code, rec.Body.String())
	}
	var resp struct {
		Result json.RawMessage `json:"result"`
		Error  *mcp.RPCError   `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("%s: decode: %v", method, err)
	}
	if resp.Error != nil {
		t.Fatalf("%s: rpc error %+v", method, resp.Error)
	}
	if err := json.Unmarshal(resp.Result, out); err != nil {
		t.Fatalf("%s: decode result: %v", method, err)
	}
}

func (f *rbacFixture) listedNames(t *testing.T, bearer string) []string {
	t.Helper()
	var result mcp.ToolsListResult
	f.rpc(t, bearer, "tools/list", map[string]any{}, &result)
	if result.Tools == nil {
		t.Fatal("tools/list returned null tools")
	}
	names := make([]string, 0, len(result.Tools))
	for _, tool := range result.Tools {
		names = append(names, tool.Name)
	}
	return names
}

// callRefused reports whether tools/call refuses name to bearer at the
// RBAC gate.
func (f *rbacFixture) callRefused(t *testing.T, bearer, name string) bool {
	t.Helper()
	var result mcp.ToolResponse
	f.rpc(t, bearer, "tools/call", map[string]any{
		"name": name, "arguments": map[string]any{},
	}, &result)
	return result.IsError && len(result.Content) > 0 &&
		strings.HasPrefix(result.Content[0].Text, "Access denied")
}

// TestToolsListMatchesCallPrivileges covers tools/list on /mcp/v1 for
// each kind of principal: it lists exactly the tools that principal's
// tools/call admits.
func TestToolsListMatchesCallPrivileges(t *testing.T) {
	f := newRBACFixture(t)
	if len(f.all) < 10 {
		t.Fatalf("expected the full tool set, got %v", f.all)
	}
	publicPlusExempt := []string{"delete_memory", "recall_memories", "store_memory", "test_query"}

	tests := []struct {
		name   string
		bearer func(t *testing.T) string
		want   []string // nil means every tool
	}{
		{
			name: "superuser session",
			bearer: func(t *testing.T) string {
				f.userWithGrants(t, "root", true, nil)
				return f.sessionToken(t, "root")
			},
		},
		{
			name: "user granted specific tools",
			bearer: func(t *testing.T) string {
				f.userWithGrants(t, "analyst", false,
					[]string{"list_connections", "query_database"})
				return f.sessionToken(t, "analyst")
			},
			want: append([]string{"list_connections", "query_database"},
				publicPlusExempt...),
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
			want: publicPlusExempt,
		},
		{
			name: "scoped API token of a wildcard user",
			bearer: func(t *testing.T) string {
				f.userWithGrants(t, "robot", false, []string{"*"})
				return f.apiToken(t, "robot", []string{"list_connections", "query_datastore"})
			},
			// describe_datastore rides on query_datastore; the scope
			// withholds the public memory tools.
			want: []string{"describe_datastore", "list_connections",
				"query_datastore", "test_query"},
		},
		{
			name: "scoped API token of a superuser",
			bearer: func(t *testing.T) string {
				f.userWithGrants(t, "rootbot", true, nil)
				return f.apiToken(t, "rootbot", []string{"get_alert_history"})
			},
			want: []string{"get_alert_history", "test_query"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bearer := tt.bearer(t)
			want := tt.want
			if want == nil {
				want = f.all
			}
			want = slices.Sorted(slices.Values(want))

			listed := f.listedNames(t, bearer)
			if !slices.Equal(slices.Sorted(slices.Values(listed)), want) {
				t.Fatalf("tools/list = %v, want %v", listed, want)
			}
			for _, name := range f.all {
				isListed := slices.Contains(listed, name)
				if refused := f.callRefused(t, bearer, name); refused == isListed {
					t.Errorf("tool %q: listed=%v but tools/call refused=%v",
						name, isListed, refused)
				}
			}
		})
	}
}
