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
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

// newPrivilegeCLIStore returns a data directory holding a group called
// "ops" and a registered describe_datastore tool privilege, with the
// store closed so the CLI commands can open it.
func newPrivilegeCLIStore(t *testing.T) string {
	t.Helper()
	dataDir, store := newCLITestStore(t)
	if _, err := store.CreateGroup("ops", "Operations"); err != nil {
		t.Fatalf("failed to create group: %v", err)
	}
	if _, err := store.RegisterMCPPrivilege("describe_datastore", "tool", "Describe the datastore", false); err != nil {
		t.Fatalf("failed to register privilege: %v", err)
	}
	store.Close()
	return dataDir
}

// expectCLIError runs fn and fails unless it returns an error containing
// want.
func expectCLIError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("err = %v, want one containing %q", err, want)
	}
}

func TestMCPPrivilegeGrantRevokeCommands(t *testing.T) {
	dataDir := newPrivilegeCLIStore(t)

	var err error
	out := captureStdout(t, func() { err = grantMCPPrivilegeCommand(dataDir, "ops", "describe_datastore") })
	if err != nil || !strings.Contains(out, "Granted privilege 'describe_datastore' to group 'ops'") {
		t.Fatalf("grant: err=%v out=%q", err, out)
	}
	out = captureStdout(t, func() { err = showGroupPrivilegesCommand(dataDir, "ops") })
	if err != nil || !strings.Contains(out, "[tool] describe_datastore") {
		t.Fatalf("show after grant: err=%v out=%q", err, out)
	}
	out = captureStdout(t, func() { err = revokeMCPPrivilegeCommand(dataDir, "ops", "describe_datastore") })
	if err != nil || !strings.Contains(out, "Revoked privilege 'describe_datastore' from group 'ops'") {
		t.Fatalf("revoke: err=%v out=%q", err, out)
	}

	for name, cmd := range map[string]func(string, string, string) error{
		"grant":  grantMCPPrivilegeCommand,
		"revoke": revokeMCPPrivilegeCommand,
	} {
		t.Run(name, func(t *testing.T) {
			expectCLIError(t, cmd(dataDir, "", "describe_datastore"), "group name is required")
			expectCLIError(t, cmd(dataDir, "ops", ""), "privilege identifier is required")
			expectCLIError(t, cmd(blockingDataDir(t), "ops", "describe_datastore"), "failed to open auth store")
			expectCLIError(t, cmd(dataDir, "missing", "describe_datastore"), "group 'missing' not found")
		})
	}
}

// TestMCPPrivilegeCommandsIdentifiers drives the CLI grant and revoke
// commands with the wildcard, a registered privilege and an unknown one,
// checking the CLI accepts exactly what the shared store path accepts.
func TestMCPPrivilegeCommandsIdentifiers(t *testing.T) {
	tests := []struct {
		name       string
		identifier string
		// preGrant grants the identifier before the revoke case runs.
		preGrant  bool
		grantErr  string
		grantShow string
		revokeErr string
	}{
		{
			name:       "wildcard",
			identifier: "*",
			preGrant:   true,
			grantShow:  "* (all MCP privileges)",
		},
		{
			name:       "registered",
			identifier: "describe_datastore",
			preGrant:   true,
			grantShow:  "[tool] describe_datastore",
		},
		{
			name:       "unknown",
			identifier: "no_such_tool",
			grantErr:   "privilege 'no_such_tool' not found; run -list-privileges",
			revokeErr:  "group 'ops' does not hold privilege 'no_such_tool'",
		},
		{
			name:       "registered but not held",
			identifier: "describe_datastore",
			revokeErr:  "run -show-group-privileges -group 'ops'",
		},
		{
			name:       "wildcard not held",
			identifier: "*",
			revokeErr:  "group 'ops' does not hold privilege '*'",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := newPrivilegeCLIStore(t)
			var err error

			if tc.preGrant || tc.grantErr != "" {
				out := captureStdout(t, func() {
					err = grantMCPPrivilegeCommand(dataDir, "ops", tc.identifier)
				})
				if tc.grantErr != "" {
					expectCLIError(t, err, tc.grantErr)
				} else {
					want := "Granted privilege '" + tc.identifier + "' to group 'ops'"
					if err != nil || !strings.Contains(out, want) {
						t.Fatalf("grant: err=%v out=%q", err, out)
					}
					out = captureStdout(t, func() { err = showGroupPrivilegesCommand(dataDir, "ops") })
					if err != nil || !strings.Contains(out, tc.grantShow) {
						t.Fatalf("show after grant: err=%v out=%q", err, out)
					}
				}
			}

			out := captureStdout(t, func() {
				err = revokeMCPPrivilegeCommand(dataDir, "ops", tc.identifier)
			})
			if tc.revokeErr != "" {
				expectCLIError(t, err, tc.revokeErr)
				return
			}
			want := "Revoked privilege '" + tc.identifier + "' from group 'ops'"
			if err != nil || !strings.Contains(out, want) {
				t.Fatalf("revoke: err=%v out=%q", err, out)
			}
			out = captureStdout(t, func() { err = showGroupPrivilegesCommand(dataDir, "ops") })
			if err != nil || !strings.Contains(out, "MCP Privileges: None") {
				t.Fatalf("show after revoke: err=%v out=%q", err, out)
			}
		})
	}
}

// TestGrantMCPWildcardReplacesIndividualGrants checks the CLI wildcard
// grant collapses individual grants into the wildcard, as REST does.
func TestGrantMCPWildcardReplacesIndividualGrants(t *testing.T) {
	dataDir := newPrivilegeCLIStore(t)

	var err error
	captureStdout(t, func() { err = grantMCPPrivilegeCommand(dataDir, "ops", "describe_datastore") })
	if err != nil {
		t.Fatalf("grant describe_datastore: %v", err)
	}
	captureStdout(t, func() { err = grantMCPPrivilegeCommand(dataDir, "ops", "*") })
	if err != nil {
		t.Fatalf("grant wildcard: %v", err)
	}

	store, err := openAuthStoreCLI(dataDir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()
	group, err := store.GetGroupByName("ops")
	if err != nil || group == nil {
		t.Fatalf("get group: %v", err)
	}
	privs, err := store.ListGroupMCPPrivileges(group.ID)
	if err != nil {
		t.Fatalf("list group privileges: %v", err)
	}
	if len(privs) != 1 || privs[0].Identifier != "*" {
		t.Fatalf("privileges = %v, want only the wildcard", privs)
	}
}

// TestRevokeMCPPrivilegeHeldThroughWildcard checks that revoking one
// privilege from a group holding '*' says the group still holds it
// through the wildcard, and leaves the wildcard in place.
func TestRevokeMCPPrivilegeHeldThroughWildcard(t *testing.T) {
	dataDir := newPrivilegeCLIStore(t)

	var err error
	captureStdout(t, func() { err = grantMCPPrivilegeCommand(dataDir, "ops", "describe_datastore") })
	if err != nil {
		t.Fatalf("grant describe_datastore: %v", err)
	}
	captureStdout(t, func() { err = grantMCPPrivilegeCommand(dataDir, "ops", "*") })
	if err != nil {
		t.Fatalf("grant wildcard: %v", err)
	}

	err = revokeMCPPrivilegeCommand(dataDir, "ops", "describe_datastore")
	expectCLIError(t, err, "group 'ops' holds privilege 'describe_datastore' through the '*' wildcard")
	expectCLIError(t, err, "-revoke-privilege -group 'ops' -privilege '*' removes every MCP privilege")

	out := captureStdout(t, func() { err = showGroupPrivilegesCommand(dataDir, "ops") })
	if err != nil || !strings.Contains(out, "* (all MCP privileges)") {
		t.Fatalf("show after failed revoke: err=%v out=%q", err, out)
	}
}

// TestGroupHoldsMCPWildcardLookupFailure checks a failed lookup reads as
// no wildcard, so the revoke keeps its plain not-held message.
func TestGroupHoldsMCPWildcardLookupFailure(t *testing.T) {
	dataDir := newPrivilegeCLIStore(t)
	store, err := openAuthStoreCLI(dataDir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	group, err := store.GetGroupByName("ops")
	if err != nil || group == nil {
		t.Fatalf("get group: %v", err)
	}
	store.Close()
	if groupHoldsMCPWildcard(store, group.ID) {
		t.Error("groupHoldsMCPWildcard on a closed store = true, want false")
	}
}

// TestMCPPrivilegeCommandsStoreFailure checks a store failure other than
// a missing privilege or grant is reported as such.
func TestMCPPrivilegeCommandsStoreFailure(t *testing.T) {
	dataDir := newPrivilegeCLIStore(t)
	db, err := sql.Open("sqlite", filepath.Join(dataDir, "auth.db"))
	if err != nil {
		t.Fatalf("open auth.db: %v", err)
	}
	for _, stmt := range []string{
		`INSERT INTO group_mcp_privileges (group_id, privilege_identifier_id)
         SELECT id, 0 FROM user_groups WHERE name = 'ops'`,
		`CREATE TRIGGER fail_grant BEFORE INSERT ON group_mcp_privileges
         BEGIN SELECT RAISE(ABORT, 'grant blocked'); END`,
		`CREATE TRIGGER fail_revoke BEFORE DELETE ON group_mcp_privileges
         BEGIN SELECT RAISE(ABORT, 'revoke blocked'); END`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("exec %q: %v", stmt, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close auth.db: %v", err)
	}

	expectCLIError(t, grantMCPPrivilegeCommand(dataDir, "ops", "*"), "failed to grant privilege")
	expectCLIError(t, revokeMCPPrivilegeCommand(dataDir, "ops", "*"), "failed to revoke privilege")
}

func TestConnectionPrivilegeGrantRevokeCommands(t *testing.T) {
	dataDir := newPrivilegeCLIStore(t)

	var err error
	out := captureStdout(t, func() { err = grantConnectionPrivilegeCommand(dataDir, "ops", 7, "") })
	if err != nil || !strings.Contains(out, "Granted read access to connection 7 for group 'ops'") {
		t.Fatalf("grant with default level: err=%v out=%q", err, out)
	}
	out = captureStdout(t, func() { err = grantConnectionPrivilegeCommand(dataDir, "ops", 8, "read_write") })
	if err != nil || !strings.Contains(out, "Granted read_write access to connection 8") {
		t.Fatalf("grant read_write: err=%v out=%q", err, out)
	}
	out = captureStdout(t, func() { err = revokeConnectionPrivilegeCommand(dataDir, "ops", 7) })
	if err != nil || !strings.Contains(out, "Revoked access to connection 7 from group 'ops'") {
		t.Fatalf("revoke: err=%v out=%q", err, out)
	}

	expectCLIError(t, grantConnectionPrivilegeCommand(dataDir, "", 7, "read"), "group name is required")
	expectCLIError(t, grantConnectionPrivilegeCommand(dataDir, "ops", 0, "read"), "valid connection ID is required")
	expectCLIError(t, grantConnectionPrivilegeCommand(dataDir, "ops", 7, "admin"), "access level must be")
	expectCLIError(t, grantConnectionPrivilegeCommand(blockingDataDir(t), "ops", 7, "read"), "failed to open auth store")
	expectCLIError(t, grantConnectionPrivilegeCommand(dataDir, "missing", 7, "read"), "group 'missing' not found")

	expectCLIError(t, revokeConnectionPrivilegeCommand(dataDir, "", 7), "group name is required")
	expectCLIError(t, revokeConnectionPrivilegeCommand(dataDir, "ops", -1), "valid connection ID is required")
	expectCLIError(t, revokeConnectionPrivilegeCommand(blockingDataDir(t), "ops", 7), "failed to open auth store")
	expectCLIError(t, revokeConnectionPrivilegeCommand(dataDir, "missing", 7), "group 'missing' not found")
}

func TestListAndRegisterPrivilegeCommands(t *testing.T) {
	dataDir, store := newCLITestStore(t)
	store.Close()

	var err error
	out := captureStdout(t, func() { err = listPrivilegesCommand(dataDir) })
	if err != nil || !strings.Contains(out, "No MCP privileges registered.") {
		t.Fatalf("empty list: err=%v out=%q", err, out)
	}

	out = captureStdout(t, func() {
		err = registerPrivilegeCommand(dataDir, "describe_datastore", "tool",
			"List and describe the datastore sources query_datastore can read", true)
	})
	if err != nil || !strings.Contains(out, "Privilege 'describe_datastore' registered") ||
		!strings.Contains(out, "public: true") {
		t.Fatalf("register: err=%v out=%q", err, out)
	}

	out = captureStdout(t, func() { err = listPrivilegesCommand(dataDir) })
	if err != nil || !strings.Contains(out, "describe_datastore") {
		t.Fatalf("list: err=%v out=%q", err, out)
	}
	// Long descriptions are cut to fit the table.
	if !strings.Contains(out, "List and describe the datastore ...") {
		t.Errorf("long description not truncated:\n%s", out)
	}

	expectCLIError(t, listPrivilegesCommand(blockingDataDir(t)), "failed to open auth store")
	expectCLIError(t, registerPrivilegeCommand(dataDir, "", "tool", "", false), "privilege identifier is required")
	expectCLIError(t, registerPrivilegeCommand(dataDir, "x", "", "", false), "item type is required")
	expectCLIError(t, registerPrivilegeCommand(blockingDataDir(t), "x", "tool", "", false), "failed to open auth store")
	expectCLIError(t, registerPrivilegeCommand(dataDir, "x", "not_a_type", "", false), "failed to register privilege")
}

func TestRegisterMCPPrivilegesIncludesDatastoreTools(t *testing.T) {
	_, store := newCLITestStore(t)
	defer store.Close()

	registerMCPPrivileges(store)

	for _, name := range []string{"describe_datastore", "query_datastore"} {
		priv, err := store.GetMCPPrivilege(name)
		if err != nil || priv == nil {
			t.Fatalf("%s not registered: %v", name, err)
		}
		if priv.ItemType != "tool" {
			t.Errorf("%s item type = %q, want tool", name, priv.ItemType)
		}
	}
}

// TestRegisterPrivilegeCommandRefusesWildcard checks -register-privilege
// refuses "*", which grants resolve to all MCP privileges, for every
// item type, and leaves no row behind.
func TestRegisterPrivilegeCommandRefusesWildcard(t *testing.T) {
	tests := []struct {
		name     string
		itemType string
		isPublic bool
	}{
		{"tool", "tool", false},
		{"resource", "resource", false},
		{"prompt", "prompt", false},
		{"public tool", "tool", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dataDir, store := newCLITestStore(t)
			store.Close()

			var err error
			out := captureStdout(t, func() {
				err = registerPrivilegeCommand(dataDir, "*", tt.itemType, "all", tt.isPublic)
			})
			expectCLIError(t, err, `privilege identifier "*" is reserved for all MCP privileges`)
			if strings.Contains(out, "registered") {
				t.Errorf("output reports a registration: %q", out)
			}

			store, err = openAuthStoreCLI(dataDir)
			if err != nil {
				t.Fatalf("open store: %v", err)
			}
			defer store.Close()
			if priv, err := store.GetMCPPrivilege("*"); err != nil || priv != nil {
				t.Errorf("GetMCPPrivilege(*) = %v, %v; want no row", priv, err)
			}
		})
	}
}

// TestRegisterMCPPrivilegesWithLegacyWildcardRow checks startup
// registration completes beside a legacy row named "*" that a token
// scope keeps from being pruned.
func TestRegisterMCPPrivilegesWithLegacyWildcardRow(t *testing.T) {
	dataDir, store := newCLITestStore(t)
	if err := store.CreateUser("alice", cliTestPassword, "", "", ""); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	_, token, err := cliStore(store).CreateToken("alice", "legacy scope", nil, true)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	store.Close()

	db, err := sql.Open("sqlite", filepath.Join(dataDir, "auth.db"))
	if err != nil {
		t.Fatalf("failed to open auth.db: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO mcp_privilege_identifiers (identifier, item_type) VALUES ('*', 'tool')`,
	); err != nil {
		t.Fatalf("failed to insert legacy row: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO token_mcp_scope (token_id, privilege_identifier_id)
         SELECT ?, id FROM mcp_privilege_identifiers WHERE identifier = '*'`,
		token.ID,
	); err != nil {
		t.Fatalf("failed to scope token to legacy row: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("failed to close auth.db: %v", err)
	}

	store, err = openAuthStoreCLI(dataDir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()
	if priv, err := store.GetMCPPrivilege("*"); err != nil || priv == nil {
		t.Fatalf("legacy row pruned before registration: %v", err)
	}

	registerMCPPrivileges(store)

	if priv, err := store.GetMCPPrivilege("query_database"); err != nil || priv == nil {
		t.Fatalf("query_database not registered: %v", err)
	}
}
