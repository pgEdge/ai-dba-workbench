/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package tools

import (
	"context"
	"maps"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pgedge/ai-workbench/server/internal/auth"
	"github.com/pgedge/ai-workbench/server/internal/config"
	"github.com/pgedge/ai-workbench/server/internal/mcp"
	"github.com/pgedge/ai-workbench/server/internal/resources"
	"github.com/pgedge/ai-workbench/server/internal/tracing"
)

// Branch coverage for ContextAwareProvider.Execute, whose connection
// injection check changed in issue #561: hidden tools, tools switched off
// in the configuration, the connection_id fallback when no client can be
// resolved, and the result logging done when tracing is enabled.

// newExecuteProvider returns a provider with a real auth store, no client
// manager and no datastore, so getClient always fails.
func newExecuteProvider(t *testing.T, cfg *config.Config) *ContextAwareProvider {
	t.Helper()
	authStore, cleanup := newRBACTestStore(t)
	t.Cleanup(cleanup)
	resourceReg := resources.NewContextAwareRegistry(nil, cfg, authStore, nil)
	return NewContextAwareProvider(nil, resourceReg, nil, cfg, authStore, nil, nil)
}

// superuserTokenContext returns a superuser context carrying a token hash.
func superuserTokenContext() context.Context {
	ctx := context.WithValue(context.Background(), auth.TokenHashContextKey, "execute-token-hash")
	return context.WithValue(ctx, auth.IsSuperuserContextKey, true)
}

// hiddenTool returns a tool whose handler answers with the given content.
func hiddenTool(content ...mcp.ContentItem) Tool {
	return Tool{
		Definition: mcp.Tool{Name: "hidden"},
		Handler: func(map[string]any) (mcp.ToolResponse, error) {
			return mcp.ToolResponse{Content: content}, nil
		},
	}
}

// enableTracing turns on the process-wide tracer, writing to a temporary
// file. The tracer can be initialized only once per process, so the test
// is skipped when an earlier initialization left it disabled.
func enableTracing(t *testing.T) {
	t.Helper()
	if err := tracing.Initialize(filepath.Join(t.TempDir(), "trace.jsonl")); err != nil {
		t.Skipf("tracing unavailable: %v", err)
	}
	if !tracing.IsEnabled() {
		t.Skip("tracing was initialized disabled earlier in this process")
	}
}

// hiddenUserContext returns a token context for a new non-superuser whose
// group holds the given MCP privileges.
func hiddenUserContext(t *testing.T, store *auth.AuthStore, username string,
	grants ...string) context.Context {
	t.Helper()
	actor := store.AsActor(auth.SystemActor())
	if err := store.CreateUser(username, "Password1234", "", "", ""); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	userID, err := store.GetUserID(username)
	if err != nil {
		t.Fatalf("GetUserID: %v", err)
	}
	groupID, err := actor.CreateGroup(username+"_group", "test group")
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	if err := actor.AddUserToGroup(groupID, userID); err != nil {
		t.Fatalf("AddUserToGroup: %v", err)
	}
	for _, name := range grants {
		if err := actor.GrantMCPPrivilegeByName(groupID, name); err != nil {
			t.Fatalf("GrantMCPPrivilegeByName(%s): %v", name, err)
		}
	}
	ctx := context.WithValue(context.Background(), auth.TokenHashContextKey,
		username+"-token-hash")
	ctx = context.WithValue(ctx, auth.IsSuperuserContextKey, false)
	return context.WithValue(ctx, auth.UserIDContextKey, userID)
}

// TestExecute_HiddenToolsFollowToolAuthorization verifies that a hidden
// tool goes through the same token and privilege checks as a listed
// one, and that the listed tool's own answers are unchanged.
func TestExecute_HiddenToolsFollowToolAuthorization(t *testing.T) {
	provider := newExecuteProvider(t, &config.Config{})
	store := provider.authStore

	const (
		gated  = "hidden_gated"
		exempt = "hidden_exempt"
	)
	if _, err := store.RegisterMCPPrivilege(gated, auth.MCPPrivilegeTypeTool,
		gated, false); err != nil {
		t.Fatalf("RegisterMCPPrivilege: %v", err)
	}
	provider.exemptTools = maps.Clone(rbacExemptTools)
	provider.exemptTools[exempt] = true

	calls := map[string]int{}
	for _, name := range []string{gated, exempt} {
		provider.hiddenRegistry.Register(name, Tool{
			Definition: mcp.Tool{Name: name},
			Handler: func(map[string]any) (mcp.ToolResponse, error) {
				calls[name]++
				return mcp.ToolResponse{Content: []mcp.ContentItem{
					{Type: "text", Text: "ran " + name},
				}}, nil
			},
		})
	}

	granted := hiddenUserContext(t, store, "granted", gated)
	ungranted := hiddenUserContext(t, store, "ungranted")

	tests := []struct {
		name    string
		ctx     context.Context
		tool    string
		wantErr bool // refused for want of a token
		denied  bool // refused by the privilege check
		ran     bool // the hidden handler ran
	}{
		{name: "hidden without token", ctx: context.Background(),
			tool: gated, wantErr: true},
		{name: "exempt hidden without token", ctx: context.Background(),
			tool: exempt, wantErr: true},
		{name: "hidden as superuser", ctx: superuserTokenContext(),
			tool: gated, ran: true},
		{name: "hidden with grant", ctx: granted, tool: gated, ran: true},
		{name: "hidden without grant", ctx: ungranted, tool: gated,
			denied: true},
		{name: "exempt hidden without grant", ctx: ungranted, tool: exempt,
			ran: true},
		{name: "listed without token", ctx: context.Background(),
			tool: "read_resource", wantErr: true},
		{name: "listed without grant", ctx: ungranted,
			tool: "read_resource", denied: true},
		{name: "listed as superuser", ctx: superuserTokenContext(),
			tool: "read_resource"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			before := calls[tc.tool]
			resp, err := provider.Execute(tc.ctx, tc.tool, map[string]any{})
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(),
					"no authentication token") {
					t.Fatalf("expected the missing-token error, got %v (%+v)",
						err, resp)
				}
			} else if err != nil {
				t.Fatalf("Execute returned error: %v", err)
			}
			if got := refused(resp); got != tc.denied {
				t.Errorf("refused = %v, want %v (%+v)", got, tc.denied,
					resp.Content)
			}
			if got := calls[tc.tool] > before; got != tc.ran {
				t.Errorf("handler ran = %v, want %v", got, tc.ran)
			}
			if tc.ran && (len(resp.Content) != 1 ||
				resp.Content[0].Text != "ran "+tc.tool) {
				t.Errorf("expected the hidden tool's answer, got %+v",
					resp.Content)
			}
		})
	}
}

// TestToolDenialTargetNamesHiddenTool verifies that a refused hidden tool
// is audited under its own name rather than as an unmatched tool.
func TestToolDenialTargetNamesHiddenTool(t *testing.T) {
	provider := newExecuteProvider(t, &config.Config{})
	provider.hiddenRegistry.Register("hidden_audit",
		Tool{Definition: mcp.Tool{Name: "hidden_audit"}})

	if got := provider.toolDenialTarget("hidden_audit"); got != "tools/hidden_audit" {
		t.Errorf("toolDenialTarget = %q, want tools/hidden_audit", got)
	}
	if got := provider.toolDenialTarget("no_such_tool"); got != unmatchedToolTarget {
		t.Errorf("toolDenialTarget = %q, want %q", got, unmatchedToolTarget)
	}
}

func TestExecute_DisabledTool(t *testing.T) {
	disabled := false
	cfg := &config.Config{}
	cfg.Builtins.Tools.QueryDatabase = &disabled
	provider := newExecuteProvider(t, cfg)

	resp, err := provider.Execute(superuserTokenContext(), "query_database", map[string]any{})
	if err != nil {
		t.Fatalf("Execute returned error: %v", err)
	}
	if !resp.IsError || len(resp.Content) == 0 ||
		!strings.Contains(resp.Content[0].Text, "Tool 'query_database' is not available") {
		t.Fatalf("expected tool-not-available error, got: %+v", resp)
	}
}

func TestExecute_ConnectionIDFallsThroughWithoutClient(t *testing.T) {
	provider := newExecuteProvider(t, &config.Config{})

	// Without connection_id the missing client is reported directly.
	resp, err := provider.Execute(superuserTokenContext(), "query_database",
		map[string]any{"query": "SELECT 1"})
	if err != nil {
		t.Fatalf("Execute returned error: %v", err)
	}
	if !resp.IsError || len(resp.Content) == 0 ||
		!strings.Contains(resp.Content[0].Text, "Database connection error") {
		t.Fatalf("expected database connection error, got: %+v", resp)
	}

	// With connection_id the call reaches the base registry, whose tool
	// resolves the connection itself; it must not report the client error.
	resp, err = provider.Execute(superuserTokenContext(), "query_database",
		map[string]any{"query": "SELECT 1", "connection_id": float64(1)})
	if err != nil {
		t.Fatalf("Execute returned error: %v", err)
	}
	if len(resp.Content) == 0 {
		t.Fatalf("expected a response, got: %+v", resp)
	}
	if strings.Contains(resp.Content[0].Text, "Database connection error") {
		t.Fatalf("connection_id call did not fall through: %s", resp.Content[0].Text)
	}
}

func TestExecute_TracingLogsResults(t *testing.T) {
	enableTracing(t)
	provider := newExecuteProvider(t, &config.Config{})

	tests := []struct {
		name    string
		content []mcp.ContentItem
	}{
		{name: "no content"},
		{name: "one text", content: []mcp.ContentItem{{Type: "text", Text: "one"}}},
		{name: "several texts", content: []mcp.ContentItem{
			{Type: "text", Text: "one"},
			{Type: "image"},
			{Type: "text", Text: "two"},
		}},
		{name: "no text", content: []mcp.ContentItem{{Type: "image"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			provider.hiddenRegistry.Register("hidden_trace", hiddenTool(tc.content...))
			resp, err := provider.Execute(superuserTokenContext(), "hidden_trace", map[string]any{})
			if err != nil {
				t.Fatalf("Execute returned error: %v", err)
			}
			if len(resp.Content) != len(tc.content) {
				t.Fatalf("expected %d content items, got %d", len(tc.content), len(resp.Content))
			}
		})
	}
}
