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
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pgedge/ai-workbench/server/internal/auth"
	"github.com/pgedge/ai-workbench/server/internal/config"
	"github.com/pgedge/ai-workbench/server/internal/database"
	"github.com/pgedge/ai-workbench/server/internal/tools"
)

// newRegistrationProvider returns a provider with every tool enabled,
// sharing store with the privileges registerMCPPrivileges wrote.
func newRegistrationProvider(store *auth.AuthStore) *tools.ContextAwareProvider {
	return tools.NewContextAwareProvider(nil, nil, nil, &config.Config{}, store, nil, nil)
}

// allProviderToolNames returns every tool name the provider can expose:
// those registered without a datastore, plus those registered with one,
// memory enabled (the default) and a knowledgebase file present.
func allProviderToolNames(t *testing.T, store *auth.AuthStore) map[string]bool {
	t.Helper()
	kbPath := filepath.Join(t.TempDir(), "kb.db")
	if err := os.WriteFile(kbPath, nil, 0o600); err != nil {
		t.Fatalf("write knowledgebase file: %v", err)
	}
	cfg := &config.Config{Knowledgebase: config.KnowledgebaseConfig{Enabled: true, DatabasePath: kbPath}}
	full := tools.NewContextAwareProvider(nil, nil, nil, cfg, store, nil, database.NewTestDatastore(nil))

	names := map[string]bool{}
	for _, p := range []*tools.ContextAwareProvider{newRegistrationProvider(store), full} {
		for _, tool := range p.AllToolsUnfiltered() {
			names[tool.Name] = true
		}
	}
	for _, want := range []string{"get_blackouts", "store_memory", "recall_memories", "delete_memory", "search_knowledgebase"} {
		if !names[want] {
			t.Fatalf("provider did not register %q; the tool set is incomplete", want)
		}
	}
	return names
}

// TestRegisteredToolsHaveMCPPrivileges fails for any tool the provider
// can expose without a registered privilege: CanAccessMCPItem denies an
// unregistered tool to every non-superuser, whatever their grants.
func TestRegisteredToolsHaveMCPPrivileges(t *testing.T) {
	_, store := newCLITestStore(t)
	defer store.Close()
	registerMCPPrivileges(store)

	for name := range allProviderToolNames(t, store) {
		if tools.IsRBACExempt(name) {
			continue
		}
		if _, registered, err := store.IsPrivilegePublic(name); err != nil || !registered {
			t.Errorf("tool %q has no registered MCP privilege (err=%v)", name, err)
		}
	}
}

// TestGetBlackoutsGrantedToNonSuperuser checks that a non-superuser
// granted get_blackouts, by name or through the wildcard, can both run
// and list it, and that one holding only a sibling read tool can do
// neither.
func TestGetBlackoutsGrantedToNonSuperuser(t *testing.T) {
	tests := []struct {
		name   string
		grants []string
		want   bool
	}{
		{"wildcard grant", []string{"*"}, true},
		{"named grant", []string{"get_alert_history", "get_blackouts"}, true},
		{"sibling read tool only", []string{"get_alert_history"}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, store := newCLITestStore(t)
			defer store.Close()
			registerMCPPrivileges(store)

			groupID, err := store.CreateGroup("readers", "Read-only tools")
			if err != nil {
				t.Fatalf("CreateGroup: %v", err)
			}
			for _, g := range tc.grants {
				if err := store.GrantMCPPrivilegeByName(groupID, g); err != nil {
					t.Fatalf("grant %q: %v", g, err)
				}
			}
			if err := store.CreateUser("reader", "Password1234", "", "", ""); err != nil {
				t.Fatalf("CreateUser: %v", err)
			}
			userID, err := store.GetUserID("reader")
			if err != nil {
				t.Fatalf("GetUserID: %v", err)
			}
			if err := store.AddUserToGroup(groupID, userID); err != nil {
				t.Fatalf("AddUserToGroup: %v", err)
			}

			ctx := context.WithValue(context.Background(), auth.IsSuperuserContextKey, false)
			ctx = context.WithValue(ctx, auth.UserIDContextKey, userID)
			ctx = context.WithValue(ctx, auth.UsernameContextKey, "reader")

			if got := auth.NewRBACChecker(store).CanAccessMCPItem(ctx, "get_blackouts"); got != tc.want {
				t.Errorf("CanAccessMCPItem(get_blackouts) = %v, want %v", got, tc.want)
			}
			listed := false
			for _, tool := range newRegistrationProvider(store).ListForContext(ctx) {
				listed = listed || tool.Name == "get_blackouts"
			}
			if listed != tc.want {
				t.Errorf("ListForContext lists get_blackouts = %v, want %v", listed, tc.want)
			}
		})
	}
}

// TestRegisterMCPPrivilegesWarnsOnFailure checks that a store which
// cannot register privileges produces a warning per privilege rather
// than stopping the server.
func TestRegisterMCPPrivilegesWarnsOnFailure(t *testing.T) {
	_, store := newCLITestStore(t)
	store.Close()

	out := captureStderr(t, func() { registerMCPPrivileges(store) })
	if !strings.Contains(out, "Warning: Failed to register privilege 'get_blackouts'") {
		t.Errorf("missing get_blackouts warning in:\n%s", out)
	}
	if !strings.Contains(out, "RBAC: 0 MCP privileges registered") {
		t.Errorf("missing zero count in:\n%s", out)
	}
}
