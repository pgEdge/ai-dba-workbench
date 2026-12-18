/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package auth

import (
	"errors"
	"os"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

// createTestAuthStoreForPrivileges creates a temporary auth store for testing
func createTestAuthStoreForPrivileges(t *testing.T) (*AuthStore, func()) {
	t.Helper()

	tmpDir, err := os.MkdirTemp("", "auth-privileges-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}

	store, err := NewAuthStore(tmpDir, 0, 0, AuditKeyForTesting())
	if err != nil {
		os.RemoveAll(tmpDir)
		t.Fatalf("Failed to create auth store: %v", err)
	}
	store.SetBcryptCostForTesting(t, bcrypt.MinCost)

	cleanup := func() {
		store.Close()
		os.RemoveAll(tmpDir)
	}

	return store, cleanup
}

// =============================================================================
// MCP Privilege Registration Tests
// =============================================================================

func TestRegisterMCPPrivilege(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	// Register a tool privilege
	id, err := store.RegisterMCPPrivilege("query_database", MCPPrivilegeTypeTool, "Execute read-only SQL queries", false)
	if err != nil {
		t.Fatalf("Failed to register MCP privilege: %v", err)
	}

	if id <= 0 {
		t.Errorf("Expected positive privilege ID, got %d", id)
	}

	// Verify the privilege exists
	priv, err := store.GetMCPPrivilege("query_database")
	if err != nil {
		t.Fatalf("Failed to get privilege: %v", err)
	}

	if priv == nil {
		t.Fatal("Expected privilege to exist")
	}

	if priv.Identifier != "query_database" {
		t.Errorf("Expected identifier 'query_database', got %q", priv.Identifier)
	}

	if priv.ItemType != MCPPrivilegeTypeTool {
		t.Errorf("Expected item_type 'tool', got %q", priv.ItemType)
	}

	if priv.Description != "Execute read-only SQL queries" {
		t.Errorf("Expected description 'Execute read-only SQL queries', got %q", priv.Description)
	}

	if priv.IsPublic {
		t.Error("Expected privilege to not be public")
	}
}

func TestRegisterMCPPrivilegePublic(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	// Register a public tool privilege
	id, err := store.RegisterMCPPrivilege("store_memory", MCPPrivilegeTypeTool, "Store persistent memory", true)
	if err != nil {
		t.Fatalf("Failed to register MCP privilege: %v", err)
	}

	if id <= 0 {
		t.Errorf("Expected positive privilege ID, got %d", id)
	}

	// Verify the privilege is marked as public
	priv, err := store.GetMCPPrivilege("store_memory")
	if err != nil {
		t.Fatalf("Failed to get privilege: %v", err)
	}

	if priv == nil {
		t.Fatal("Expected privilege to exist")
	}

	if !priv.IsPublic {
		t.Error("Expected privilege to be public")
	}
}

func TestRegisterMCPPrivilegeDuplicate(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	// Register first privilege
	id1, err := store.RegisterMCPPrivilege("test_tool", MCPPrivilegeTypeTool, "First description", false)
	if err != nil {
		t.Fatalf("Failed to register first privilege: %v", err)
	}

	// Register duplicate (should return existing ID)
	id2, err := store.RegisterMCPPrivilege("test_tool", MCPPrivilegeTypeTool, "Second description", false)
	if err != nil {
		t.Fatalf("Failed to register duplicate privilege: %v", err)
	}

	if id1 != id2 {
		t.Errorf("Expected same ID for duplicate, got %d and %d", id1, id2)
	}
}

func TestRegisterMCPPrivilegeUpdatePublicFlag(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	// Register as non-public
	id1, err := store.RegisterMCPPrivilege("test_tool", MCPPrivilegeTypeTool, "Test", false)
	if err != nil {
		t.Fatalf("Failed to register privilege: %v", err)
	}

	// Verify it's not public
	priv, _ := store.GetMCPPrivilege("test_tool")
	if priv.IsPublic {
		t.Error("Expected privilege to not be public initially")
	}

	// Re-register as public (should update the flag)
	id2, err := store.RegisterMCPPrivilege("test_tool", MCPPrivilegeTypeTool, "Test", true)
	if err != nil {
		t.Fatalf("Failed to re-register privilege: %v", err)
	}

	if id1 != id2 {
		t.Errorf("Expected same ID, got %d and %d", id1, id2)
	}

	// Verify it's now public
	priv, _ = store.GetMCPPrivilege("test_tool")
	if !priv.IsPublic {
		t.Error("Expected privilege to be public after update")
	}
}

func TestRegisterMCPPrivilegeInvalidType(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	_, err := store.RegisterMCPPrivilege("test", "invalid", "Description", false)
	if err == nil {
		t.Error("Expected error for invalid item type")
	}
}

// TestRegisterMCPPrivilegeReservedWildcard checks "*" is refused for
// every item type and creates no row, while names that merely contain
// "*" are still ordinary identifiers.
func TestRegisterMCPPrivilegeReservedWildcard(t *testing.T) {
	tests := []struct {
		name       string
		identifier string
		itemType   string
		reserved   bool
	}{
		{"wildcard tool", "*", MCPPrivilegeTypeTool, true},
		{"wildcard resource", "*", MCPPrivilegeTypeResource, true},
		{"wildcard prompt", "*", MCPPrivilegeTypePrompt, true},
		{"wildcard invalid type", "*", "invalid", true},
		{"double star", "**", MCPPrivilegeTypeTool, false},
		{"star suffix", "tool_*", MCPPrivilegeTypeTool, false},
		{"padded star", " * ", MCPPrivilegeTypeTool, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, cleanup := createTestAuthStoreForPrivileges(t)
			defer cleanup()

			id, err := store.RegisterMCPPrivilege(tt.identifier, tt.itemType, "desc", false)
			if !tt.reserved {
				if err != nil || id == 0 {
					t.Fatalf("RegisterMCPPrivilege(%q) = %d, %v; want a new row", tt.identifier, id, err)
				}
				return
			}
			if !errors.Is(err, ErrMCPPrivilegeReserved) || id != 0 {
				t.Fatalf("RegisterMCPPrivilege(%q) = %d, %v; want ErrMCPPrivilegeReserved", tt.identifier, id, err)
			}
			if !strings.Contains(err.Error(), "reserved for all MCP privileges") {
				t.Errorf("error %q does not name the reservation", err)
			}
			priv, err := store.GetMCPPrivilege(tt.identifier)
			if err != nil || priv != nil {
				t.Errorf("GetMCPPrivilege(%q) = %v, %v; want no row", tt.identifier, priv, err)
			}
		})
	}
}

// TestRegisterMCPPrivilegeWithLegacyWildcardRow checks a store that
// already holds a row named "*", written before the name was reserved,
// still registers other privileges, refuses to re-register "*" and
// grants "*" by name as the wildcard sentinel rather than that row.
func TestRegisterMCPPrivilegeWithLegacyWildcardRow(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	if _, err := store.db.Exec(
		`INSERT INTO mcp_privilege_identifiers (identifier, item_type) VALUES ('*', 'tool')`,
	); err != nil {
		t.Fatalf("failed to insert legacy row: %v", err)
	}

	if _, err := store.RegisterMCPPrivilege("query_database", MCPPrivilegeTypeTool, "Query", false); err != nil {
		t.Fatalf("register beside legacy row: %v", err)
	}
	if _, err := store.RegisterMCPPrivilege("*", MCPPrivilegeTypeTool, "", true); !errors.Is(err, ErrMCPPrivilegeReserved) {
		t.Fatalf("re-register legacy row: err = %v, want ErrMCPPrivilegeReserved", err)
	}
	var isPublic bool
	if err := store.db.QueryRow(
		"SELECT is_public FROM mcp_privilege_identifiers WHERE identifier = '*'",
	).Scan(&isPublic); err != nil || isPublic {
		t.Errorf("legacy row is_public = %v, %v; want it left unchanged", isPublic, err)
	}

	groupID, err := store.CreateGroup("ops", "Operations")
	if err != nil {
		t.Fatalf("create group: %v", err)
	}
	if err := store.GrantMCPPrivilegeByName(groupID, "*"); err != nil {
		t.Fatalf("grant wildcard: %v", err)
	}
	var privID int64
	if err := store.db.QueryRow(
		"SELECT privilege_identifier_id FROM group_mcp_privileges WHERE group_id = ?", groupID,
	).Scan(&privID); err != nil || privID != MCPPrivilegeIDWildcard {
		t.Errorf("granted id = %d, %v; want the wildcard sentinel", privID, err)
	}
}

func TestGetMCPPrivilegeByID(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	// Register a privilege
	id, _ := store.RegisterMCPPrivilege("test_resource", MCPPrivilegeTypeResource, "Test resource", false)

	// Get by ID
	priv, err := store.GetMCPPrivilegeByID(id)
	if err != nil {
		t.Fatalf("Failed to get privilege by ID: %v", err)
	}

	if priv == nil {
		t.Fatal("Expected privilege to exist")
	}

	if priv.Identifier != "test_resource" {
		t.Errorf("Expected identifier 'test_resource', got %q", priv.Identifier)
	}

	// Get non-existent ID
	priv, err = store.GetMCPPrivilegeByID(99999)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if priv != nil {
		t.Error("Expected nil for non-existent privilege")
	}
}

func TestListMCPPrivileges(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	// Register multiple privileges
	store.RegisterMCPPrivilege("tool_a", MCPPrivilegeTypeTool, "Tool A", false)
	store.RegisterMCPPrivilege("resource_b", MCPPrivilegeTypeResource, "Resource B", false)
	store.RegisterMCPPrivilege("prompt_c", MCPPrivilegeTypePrompt, "Prompt C", false)

	// List all privileges
	privileges, err := store.ListMCPPrivileges()
	if err != nil {
		t.Fatalf("Failed to list privileges: %v", err)
	}

	if len(privileges) != 3 {
		t.Errorf("Expected 3 privileges, got %d", len(privileges))
	}
}

func TestListMCPPrivilegesByType(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	// Register multiple privileges
	store.RegisterMCPPrivilege("tool_a", MCPPrivilegeTypeTool, "Tool A", false)
	store.RegisterMCPPrivilege("tool_b", MCPPrivilegeTypeTool, "Tool B", false)
	store.RegisterMCPPrivilege("resource_c", MCPPrivilegeTypeResource, "Resource C", false)

	// List only tools
	tools, err := store.ListMCPPrivilegesByType(MCPPrivilegeTypeTool)
	if err != nil {
		t.Fatalf("Failed to list tools: %v", err)
	}

	if len(tools) != 2 {
		t.Errorf("Expected 2 tools, got %d", len(tools))
	}

	// List resources
	resources, err := store.ListMCPPrivilegesByType(MCPPrivilegeTypeResource)
	if err != nil {
		t.Fatalf("Failed to list resources: %v", err)
	}

	if len(resources) != 1 {
		t.Errorf("Expected 1 resource, got %d", len(resources))
	}
}

// =============================================================================
// MCP Privilege Grant Tests
// =============================================================================

func TestGrantMCPPrivilege(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	// Create group and privilege
	groupID, _ := store.CreateGroup("test-group", "Test group")
	privID, _ := store.RegisterMCPPrivilege("test_tool", MCPPrivilegeTypeTool, "Test tool", false)

	// Grant privilege
	err := store.GrantMCPPrivilege(groupID, privID)
	if err != nil {
		t.Fatalf("Failed to grant privilege: %v", err)
	}

	// Verify grant
	privileges, err := store.ListGroupMCPPrivileges(groupID)
	if err != nil {
		t.Fatalf("Failed to list group privileges: %v", err)
	}

	if len(privileges) != 1 {
		t.Errorf("Expected 1 privilege, got %d", len(privileges))
	}

	if privileges[0].Identifier != "test_tool" {
		t.Errorf("Expected 'test_tool', got %q", privileges[0].Identifier)
	}
}

func TestGrantMCPPrivilegeByName(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	// Create group and privilege
	groupID, _ := store.CreateGroup("test-group", "Test group")
	store.RegisterMCPPrivilege("test_tool", MCPPrivilegeTypeTool, "Test tool", false)

	// Grant by name
	err := store.GrantMCPPrivilegeByName(groupID, "test_tool")
	if err != nil {
		t.Fatalf("Failed to grant privilege by name: %v", err)
	}

	// Verify grant
	privileges, err := store.ListGroupMCPPrivileges(groupID)
	if err != nil {
		t.Fatalf("Failed to list group privileges: %v", err)
	}

	if len(privileges) != 1 {
		t.Errorf("Expected 1 privilege, got %d", len(privileges))
	}
}

func TestGrantMCPPrivilegeByNameNotFound(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	groupID, _ := store.CreateGroup("test-group", "Test group")

	err := store.GrantMCPPrivilegeByName(groupID, "nonexistent")
	if err == nil {
		t.Error("Expected error for non-existent privilege")
	}
}

func TestRevokeMCPPrivilege(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	// Setup
	groupID, _ := store.CreateGroup("test-group", "Test group")
	privID, _ := store.RegisterMCPPrivilege("test_tool", MCPPrivilegeTypeTool, "Test tool", false)
	store.GrantMCPPrivilege(groupID, privID)

	// Revoke privilege
	err := store.RevokeMCPPrivilege(groupID, privID)
	if err != nil {
		t.Fatalf("Failed to revoke privilege: %v", err)
	}

	// Verify revocation
	privileges, _ := store.ListGroupMCPPrivileges(groupID)
	if len(privileges) != 0 {
		t.Errorf("Expected 0 privileges after revocation, got %d", len(privileges))
	}
}

func TestRevokeMCPPrivilegeNotFound(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	groupID, _ := store.CreateGroup("test-group", "Test group")
	privID, _ := store.RegisterMCPPrivilege("test_tool", MCPPrivilegeTypeTool, "Test tool", false)

	// Try to revoke non-existent grant
	err := store.RevokeMCPPrivilege(groupID, privID)
	if err == nil {
		t.Error("Expected error when revoking non-existent grant")
	}
}

func TestRevokeMCPPrivilegeByName(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	// Setup
	groupID, _ := store.CreateGroup("test-group", "Test group")
	store.RegisterMCPPrivilege("test_tool", MCPPrivilegeTypeTool, "Test tool", false)
	store.GrantMCPPrivilegeByName(groupID, "test_tool")

	// Revoke by name
	err := store.RevokeMCPPrivilegeByName(groupID, "test_tool")
	if err != nil {
		t.Fatalf("Failed to revoke privilege by name: %v", err)
	}

	// Verify revocation
	privileges, _ := store.ListGroupMCPPrivileges(groupID)
	if len(privileges) != 0 {
		t.Errorf("Expected 0 privileges after revocation, got %d", len(privileges))
	}
}

// =============================================================================
// Connection Privilege Tests
// =============================================================================

func TestGrantConnectionPrivilege(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	groupID, _ := store.CreateGroup("test-group", "Test group")

	// Grant read access
	err := store.GrantConnectionPrivilege(groupID, 1, AccessLevelRead)
	if err != nil {
		t.Fatalf("Failed to grant connection privilege: %v", err)
	}

	// Verify grant
	priv, err := store.GetConnectionPrivilege(groupID, 1)
	if err != nil {
		t.Fatalf("Failed to get connection privilege: %v", err)
	}

	if priv == nil {
		t.Fatal("Expected connection privilege to exist")
	}

	if priv.AccessLevel != AccessLevelRead {
		t.Errorf("Expected access level 'read', got %q", priv.AccessLevel)
	}
}

func TestGrantConnectionPrivilegeUpgrade(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	groupID, _ := store.CreateGroup("test-group", "Test group")

	// Grant read access
	store.GrantConnectionPrivilege(groupID, 1, AccessLevelRead)

	// Upgrade to read_write
	err := store.GrantConnectionPrivilege(groupID, 1, AccessLevelReadWrite)
	if err != nil {
		t.Fatalf("Failed to upgrade connection privilege: %v", err)
	}

	// Verify upgrade
	priv, _ := store.GetConnectionPrivilege(groupID, 1)
	if priv.AccessLevel != AccessLevelReadWrite {
		t.Errorf("Expected access level 'read_write', got %q", priv.AccessLevel)
	}
}

// TestGrantConnectionPrivilegeAllConnectionsPreservesSpecific reproduces
// issue #302: granting "All Connections" must not delete pre-existing
// per-connection grants. The specific grants (read on A, read_write on B)
// must survive a subsequent wildcard read grant.
func TestGrantConnectionPrivilegeAllConnectionsPreservesSpecific(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	groupID, _ := store.CreateGroup("test-group", "Test group")

	const (
		connA = 1
		connB = 2
	)

	// Specific grants first: read on A, read_write on B.
	if err := store.GrantConnectionPrivilege(groupID, connA, AccessLevelRead); err != nil {
		t.Fatalf("Failed to grant read on connection A: %v", err)
	}
	if err := store.GrantConnectionPrivilege(groupID, connB, AccessLevelReadWrite); err != nil {
		t.Fatalf("Failed to grant read_write on connection B: %v", err)
	}

	// Then grant "All Connections / READ".
	if err := store.GrantConnectionPrivilege(groupID, ConnectionIDAll, AccessLevelRead); err != nil {
		t.Fatalf("Failed to grant All Connections read: %v", err)
	}

	// All three rows must still exist with their original access levels.
	privA, err := store.GetConnectionPrivilege(groupID, connA)
	if err != nil {
		t.Fatalf("Failed to get connection A privilege: %v", err)
	}
	if privA == nil || privA.AccessLevel != AccessLevelRead {
		t.Errorf("Expected connection A = read, got %+v", privA)
	}

	privB, err := store.GetConnectionPrivilege(groupID, connB)
	if err != nil {
		t.Fatalf("Failed to get connection B privilege: %v", err)
	}
	if privB == nil || privB.AccessLevel != AccessLevelReadWrite {
		t.Errorf("Expected connection B = read_write, got %+v", privB)
	}

	privAll, err := store.GetConnectionPrivilege(groupID, ConnectionIDAll)
	if err != nil {
		t.Fatalf("Failed to get All Connections privilege: %v", err)
	}
	if privAll == nil || privAll.AccessLevel != AccessLevelRead {
		t.Errorf("Expected All Connections = read, got %+v", privAll)
	}

	// The full listing should contain exactly the three grants.
	privileges, err := store.ListGroupConnectionPrivileges(groupID)
	if err != nil {
		t.Fatalf("Failed to list connection privileges: %v", err)
	}
	if len(privileges) != 3 {
		t.Errorf("Expected 3 connection privileges after wildcard grant, got %d", len(privileges))
	}
}

// TestGrantConnectionPrivilegeExecError exercises the error path when the
// underlying upsert fails. Closing the database makes Exec return an error.
func TestGrantConnectionPrivilegeExecError(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	groupID, _ := store.CreateGroup("test-group", "Test group")

	// Close the underlying DB so the upsert Exec fails.
	if err := store.db.Close(); err != nil {
		t.Fatalf("Failed to close store db: %v", err)
	}

	err := store.GrantConnectionPrivilege(groupID, 1, AccessLevelRead)
	if err == nil {
		t.Error("Expected error when granting against a closed database")
	}
}

func TestGrantConnectionPrivilegeInvalidLevel(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	groupID, _ := store.CreateGroup("test-group", "Test group")

	err := store.GrantConnectionPrivilege(groupID, 1, "invalid")
	if err == nil {
		t.Error("Expected error for invalid access level")
	}
}

func TestRevokeConnectionPrivilege(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	groupID, _ := store.CreateGroup("test-group", "Test group")
	store.GrantConnectionPrivilege(groupID, 1, AccessLevelRead)

	// Revoke
	err := store.RevokeConnectionPrivilege(groupID, 1)
	if err != nil {
		t.Fatalf("Failed to revoke connection privilege: %v", err)
	}

	// Verify revocation
	priv, _ := store.GetConnectionPrivilege(groupID, 1)
	if priv != nil {
		t.Error("Expected connection privilege to be revoked")
	}
}

func TestRevokeConnectionPrivilegeNotFound(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	groupID, _ := store.CreateGroup("test-group", "Test group")

	err := store.RevokeConnectionPrivilege(groupID, 99)
	if err == nil {
		t.Error("Expected error when revoking non-existent privilege")
	}
}

func TestListGroupConnectionPrivileges(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	groupID, _ := store.CreateGroup("test-group", "Test group")

	// Grant multiple connections
	store.GrantConnectionPrivilege(groupID, 1, AccessLevelRead)
	store.GrantConnectionPrivilege(groupID, 2, AccessLevelReadWrite)
	store.GrantConnectionPrivilege(groupID, 3, AccessLevelRead)

	// List privileges
	privileges, err := store.ListGroupConnectionPrivileges(groupID)
	if err != nil {
		t.Fatalf("Failed to list connection privileges: %v", err)
	}

	if len(privileges) != 3 {
		t.Errorf("Expected 3 privileges, got %d", len(privileges))
	}
}

// =============================================================================
// Group With Privileges Tests
// =============================================================================

func TestGetGroupWithPrivileges(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	// Create group
	groupID, _ := store.CreateGroup("test-group", "Test group")

	// Add MCP privileges
	privID, _ := store.RegisterMCPPrivilege("tool_a", MCPPrivilegeTypeTool, "Tool A", false)
	store.GrantMCPPrivilege(groupID, privID)

	// Add connection privileges
	store.GrantConnectionPrivilege(groupID, 1, AccessLevelRead)
	store.GrantConnectionPrivilege(groupID, 2, AccessLevelReadWrite)

	// Get group with privileges
	result, err := store.GetGroupWithPrivileges(groupID)
	if err != nil {
		t.Fatalf("Failed to get group with privileges: %v", err)
	}

	if result.Group.Name != "test-group" {
		t.Errorf("Expected group name 'test-group', got %q", result.Group.Name)
	}

	if len(result.MCPPrivileges) != 1 {
		t.Errorf("Expected 1 MCP privilege, got %d", len(result.MCPPrivileges))
	}

	if len(result.ConnectionPrivileges) != 2 {
		t.Errorf("Expected 2 connection privileges, got %d", len(result.ConnectionPrivileges))
	}
}

func TestGetGroupWithPrivilegesNotFound(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	_, err := store.GetGroupWithPrivileges(99999)
	if err == nil {
		t.Error("Expected error for non-existent group")
	}
}

// =============================================================================
// User Privilege Lookup Tests
// =============================================================================

func TestGetUserMCPPrivileges(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	// Create user and group
	store.CreateUser("testuser", "Password1234", "Test user", "", "")
	userID, _ := store.GetUserID("testuser")
	groupID, _ := store.CreateGroup("test-group", "Test group")

	// Add user to group
	store.AddUserToGroup(groupID, userID)

	// Grant privileges to group
	priv1ID, _ := store.RegisterMCPPrivilege("tool_a", MCPPrivilegeTypeTool, "Tool A", false)
	priv2ID, _ := store.RegisterMCPPrivilege("tool_b", MCPPrivilegeTypeTool, "Tool B", false)
	store.GrantMCPPrivilege(groupID, priv1ID)
	store.GrantMCPPrivilege(groupID, priv2ID)

	// Get user privileges
	privileges, err := store.GetUserMCPPrivileges(userID)
	if err != nil {
		t.Fatalf("Failed to get user MCP privileges: %v", err)
	}

	if len(privileges) != 2 {
		t.Errorf("Expected 2 privileges, got %d", len(privileges))
	}

	if !privileges["tool_a"] {
		t.Error("Expected user to have 'tool_a' privilege")
	}

	if !privileges["tool_b"] {
		t.Error("Expected user to have 'tool_b' privilege")
	}
}

func TestGetUserMCPPrivilegesInherited(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	// Create user and groups (parent -> child)
	store.CreateUser("testuser", "Password1234", "Test user", "", "")
	userID, _ := store.GetUserID("testuser")
	parentID, _ := store.CreateGroup("parent-group", "Parent")
	childID, _ := store.CreateGroup("child-group", "Child")

	// Add child to parent, user to child
	store.AddGroupToGroup(parentID, childID)
	store.AddUserToGroup(childID, userID)

	// Grant privilege to parent only
	privID, _ := store.RegisterMCPPrivilege("parent_tool", MCPPrivilegeTypeTool, "Parent Tool", false)
	store.GrantMCPPrivilege(parentID, privID)

	// User should inherit privilege through group hierarchy
	privileges, err := store.GetUserMCPPrivileges(userID)
	if err != nil {
		t.Fatalf("Failed to get user MCP privileges: %v", err)
	}

	if !privileges["parent_tool"] {
		t.Error("Expected user to inherit 'parent_tool' privilege from parent group")
	}
}

func TestGetUserMCPPrivilegesNoGroups(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	store.CreateUser("testuser", "Password1234", "Test user", "", "")
	userID, _ := store.GetUserID("testuser")

	// User not in any groups
	privileges, err := store.GetUserMCPPrivileges(userID)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	if len(privileges) != 0 {
		t.Errorf("Expected 0 privileges, got %d", len(privileges))
	}
}

func TestGetUserConnectionPrivileges(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	// Create user and group
	store.CreateUser("testuser", "Password1234", "Test user", "", "")
	userID, _ := store.GetUserID("testuser")
	groupID, _ := store.CreateGroup("test-group", "Test group")

	// Add user to group
	store.AddUserToGroup(groupID, userID)

	// Grant connection privileges to group
	store.GrantConnectionPrivilege(groupID, 1, AccessLevelRead)
	store.GrantConnectionPrivilege(groupID, 2, AccessLevelReadWrite)

	// Get user connection privileges
	privileges, err := store.GetUserConnectionPrivileges(userID)
	if err != nil {
		t.Fatalf("Failed to get user connection privileges: %v", err)
	}

	if len(privileges) != 2 {
		t.Errorf("Expected 2 privileges, got %d", len(privileges))
	}

	if privileges[1] != AccessLevelRead {
		t.Errorf("Expected 'read' for connection 1, got %q", privileges[1])
	}

	if privileges[2] != AccessLevelReadWrite {
		t.Errorf("Expected 'read_write' for connection 2, got %q", privileges[2])
	}
}

func TestGetUserConnectionPrivilegesHighestWins(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	// Create user and two groups
	store.CreateUser("testuser", "Password1234", "Test user", "", "")
	userID, _ := store.GetUserID("testuser")
	group1ID, _ := store.CreateGroup("group1", "Group 1")
	group2ID, _ := store.CreateGroup("group2", "Group 2")

	// Add user to both groups
	store.AddUserToGroup(group1ID, userID)
	store.AddUserToGroup(group2ID, userID)

	// Grant read to group1, read_write to group2 for same connection
	store.GrantConnectionPrivilege(group1ID, 1, AccessLevelRead)
	store.GrantConnectionPrivilege(group2ID, 1, AccessLevelReadWrite)

	// Get user connection privileges - should have read_write (highest)
	privileges, err := store.GetUserConnectionPrivileges(userID)
	if err != nil {
		t.Fatalf("Failed to get user connection privileges: %v", err)
	}

	if privileges[1] != AccessLevelReadWrite {
		t.Errorf("Expected 'read_write' (highest level), got %q", privileges[1])
	}
}

// =============================================================================
// Privilege Assignment Check Tests
// =============================================================================

func TestIsPrivilegeAssignedToAnyGroup(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	// Register privilege but don't assign
	store.RegisterMCPPrivilege("unassigned_tool", MCPPrivilegeTypeTool, "Unassigned", false)

	// Check - should not be assigned
	assigned, err := store.IsPrivilegeAssignedToAnyGroup("unassigned_tool")
	if err != nil {
		t.Fatalf("Failed to check assignment: %v", err)
	}
	if assigned {
		t.Error("Expected privilege to not be assigned")
	}

	// Now assign it
	groupID, _ := store.CreateGroup("test-group", "Test")
	store.GrantMCPPrivilegeByName(groupID, "unassigned_tool")

	// Check again - should be assigned
	assigned, err = store.IsPrivilegeAssignedToAnyGroup("unassigned_tool")
	if err != nil {
		t.Fatalf("Failed to check assignment: %v", err)
	}
	if !assigned {
		t.Error("Expected privilege to be assigned after grant")
	}
}

func TestIsConnectionAssignedToAnyGroup(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	// Check unassigned connection
	assigned, err := store.IsConnectionAssignedToAnyGroup(1)
	if err != nil {
		t.Fatalf("Failed to check assignment: %v", err)
	}
	if assigned {
		t.Error("Expected connection 1 to not be assigned")
	}

	// Assign it
	groupID, _ := store.CreateGroup("test-group", "Test")
	store.GrantConnectionPrivilege(groupID, 1, AccessLevelRead)

	// Check again
	assigned, err = store.IsConnectionAssignedToAnyGroup(1)
	if err != nil {
		t.Fatalf("Failed to check assignment: %v", err)
	}
	if !assigned {
		t.Error("Expected connection 1 to be assigned after grant")
	}
}

// =============================================================================
// Helper Tests
// =============================================================================

// =============================================================================
// Admin Permission Tests
// =============================================================================

func TestGrantAdminPermission(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	groupID, _ := store.CreateGroup("test-group", "Test group")

	err := store.GrantAdminPermission(groupID, PermManageConnections)
	if err != nil {
		t.Fatalf("Failed to grant admin permission: %v", err)
	}

	// Verify it's listed
	perms, err := store.ListGroupAdminPermissions(groupID)
	if err != nil {
		t.Fatalf("Failed to list permissions: %v", err)
	}

	if len(perms) != 1 {
		t.Fatalf("Expected 1 permission, got %d", len(perms))
	}

	if perms[0] != PermManageConnections {
		t.Errorf("Expected %q, got %q", PermManageConnections, perms[0])
	}
}

func TestGrantAdminPermissionDuplicate(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	groupID, _ := store.CreateGroup("test-group", "Test group")

	// Grant same permission twice (INSERT OR IGNORE)
	err := store.GrantAdminPermission(groupID, PermManageGroups)
	if err != nil {
		t.Fatalf("First grant failed: %v", err)
	}

	err = store.GrantAdminPermission(groupID, PermManageGroups)
	if err != nil {
		t.Fatalf("Duplicate grant should not error: %v", err)
	}

	// Verify only one entry
	perms, _ := store.ListGroupAdminPermissions(groupID)
	if len(perms) != 1 {
		t.Errorf("Expected 1 permission after duplicate grant, got %d", len(perms))
	}
}

func TestGrantAdminPermissionInvalid(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	groupID, _ := store.CreateGroup("test-group", "Test group")

	// Invalid permission string is silently ignored by INSERT OR IGNORE
	// with the CHECK constraint; verify no row was inserted
	_ = store.GrantAdminPermission(groupID, "invalid_permission")

	perms, err := store.ListGroupAdminPermissions(groupID)
	if err != nil {
		t.Fatalf("Failed to list permissions: %v", err)
	}

	if len(perms) != 0 {
		t.Errorf("Expected 0 permissions for invalid grant, got %d", len(perms))
	}
}

func TestRevokeAdminPermission(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	groupID, _ := store.CreateGroup("test-group", "Test group")
	store.GrantAdminPermission(groupID, PermManageUsers)

	err := store.RevokeAdminPermission(groupID, PermManageUsers)
	if err != nil {
		t.Fatalf("Failed to revoke admin permission: %v", err)
	}

	perms, _ := store.ListGroupAdminPermissions(groupID)
	if len(perms) != 0 {
		t.Errorf("Expected 0 permissions after revocation, got %d", len(perms))
	}
}

func TestRevokeAdminPermissionNotFound(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	groupID, _ := store.CreateGroup("test-group", "Test group")

	err := store.RevokeAdminPermission(groupID, PermManageUsers)
	if err == nil {
		t.Error("Expected error when revoking non-existent permission")
	}
}

func TestListGroupAdminPermissions(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	groupID, _ := store.CreateGroup("test-group", "Test group")

	store.GrantAdminPermission(groupID, PermManageConnections)
	store.GrantAdminPermission(groupID, PermManageGroups)
	store.GrantAdminPermission(groupID, PermManageUsers)

	perms, err := store.ListGroupAdminPermissions(groupID)
	if err != nil {
		t.Fatalf("Failed to list permissions: %v", err)
	}

	if len(perms) != 3 {
		t.Errorf("Expected 3 permissions, got %d", len(perms))
	}
}

func TestListGroupAdminPermissionsEmpty(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	groupID, _ := store.CreateGroup("test-group", "Test group")

	perms, err := store.ListGroupAdminPermissions(groupID)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	if len(perms) != 0 {
		t.Errorf("Expected 0 permissions, got %d", len(perms))
	}
}

func TestGetUserAdminPermissions(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	store.CreateUser("testuser", "Password1234", "Test user", "", "")
	userID, _ := store.GetUserID("testuser")
	groupID, _ := store.CreateGroup("test-group", "Test group")
	store.AddUserToGroup(groupID, userID)

	store.GrantAdminPermission(groupID, PermManageConnections)
	store.GrantAdminPermission(groupID, PermManageUsers)

	perms, err := store.GetUserAdminPermissions(userID)
	if err != nil {
		t.Fatalf("Failed to get user admin permissions: %v", err)
	}

	if len(perms) != 2 {
		t.Errorf("Expected 2 permissions, got %d", len(perms))
	}

	if !perms[PermManageConnections] {
		t.Error("Expected user to have manage_connections permission")
	}

	if !perms[PermManageUsers] {
		t.Error("Expected user to have manage_users permission")
	}
}

func TestGetUserAdminPermissionsMultipleGroups(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	store.CreateUser("testuser", "Password1234", "Test user", "", "")
	userID, _ := store.GetUserID("testuser")
	group1ID, _ := store.CreateGroup("group1", "Group 1")
	group2ID, _ := store.CreateGroup("group2", "Group 2")
	store.AddUserToGroup(group1ID, userID)
	store.AddUserToGroup(group2ID, userID)

	store.GrantAdminPermission(group1ID, PermManageConnections)
	store.GrantAdminPermission(group2ID, PermManageUsers)

	perms, err := store.GetUserAdminPermissions(userID)
	if err != nil {
		t.Fatalf("Failed to get user admin permissions: %v", err)
	}

	if len(perms) != 2 {
		t.Errorf("Expected 2 permissions (unioned), got %d", len(perms))
	}

	if !perms[PermManageConnections] {
		t.Error("Expected manage_connections from group1")
	}

	if !perms[PermManageUsers] {
		t.Error("Expected manage_users from group2")
	}
}

func TestGetUserAdminPermissionsNestedGroups(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	store.CreateUser("testuser", "Password1234", "Test user", "", "")
	userID, _ := store.GetUserID("testuser")
	parentID, _ := store.CreateGroup("parent-group", "Parent")
	childID, _ := store.CreateGroup("child-group", "Child")

	// Add child to parent, user to child
	store.AddGroupToGroup(parentID, childID)
	store.AddUserToGroup(childID, userID)

	// Grant permission to parent only
	store.GrantAdminPermission(parentID, PermManagePermissions)

	perms, err := store.GetUserAdminPermissions(userID)
	if err != nil {
		t.Fatalf("Failed to get user admin permissions: %v", err)
	}

	if !perms[PermManagePermissions] {
		t.Error("Expected user to inherit manage_permissions from parent group")
	}
}

// =============================================================================
// Group Effective (Inherited) Privilege Tests
// =============================================================================

func TestGetGroupEffectiveMCPPrivileges(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	// Create group hierarchy: GroupA (parent) -> GroupB (child) -> GroupC (grandchild)
	groupA, _ := store.CreateGroup("group-a", "Group A")
	groupB, _ := store.CreateGroup("group-b", "Group B")
	groupC, _ := store.CreateGroup("group-c", "Group C")
	store.AddGroupToGroup(groupA, groupB)
	store.AddGroupToGroup(groupB, groupC)

	// Assign MCP privileges to GroupA and GroupC
	privA, _ := store.RegisterMCPPrivilege("tool_a", MCPPrivilegeTypeTool, "Tool A", false)
	privC, _ := store.RegisterMCPPrivilege("tool_c", MCPPrivilegeTypeTool, "Tool C", false)
	store.GrantMCPPrivilege(groupA, privA)
	store.GrantMCPPrivilege(groupC, privC)

	// GroupC's effective privileges should include both its own and GroupA's
	effectiveC, err := store.GetGroupEffectiveMCPPrivileges(groupC)
	if err != nil {
		t.Fatalf("Failed to get effective MCP privileges for GroupC: %v", err)
	}

	effectiveCSet := make(map[string]bool)
	for _, p := range effectiveC {
		effectiveCSet[p] = true
	}

	if !effectiveCSet["tool_a"] {
		t.Error("Expected GroupC to inherit 'tool_a' from GroupA")
	}
	if !effectiveCSet["tool_c"] {
		t.Error("Expected GroupC to have its own 'tool_c'")
	}

	// GroupA's effective privileges should include only its own
	effectiveA, err := store.GetGroupEffectiveMCPPrivileges(groupA)
	if err != nil {
		t.Fatalf("Failed to get effective MCP privileges for GroupA: %v", err)
	}

	if len(effectiveA) != 1 {
		t.Errorf("Expected 1 effective privilege for GroupA, got %d", len(effectiveA))
	}
	if len(effectiveA) > 0 && effectiveA[0] != "tool_a" {
		t.Errorf("Expected 'tool_a' for GroupA, got %q", effectiveA[0])
	}
}

func TestGetGroupEffectiveConnectionPrivileges(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	// Create group hierarchy: GroupA -> GroupB -> GroupC
	groupA, _ := store.CreateGroup("group-a", "Group A")
	groupB, _ := store.CreateGroup("group-b", "Group B")
	groupC, _ := store.CreateGroup("group-c", "Group C")
	store.AddGroupToGroup(groupA, groupB)
	store.AddGroupToGroup(groupB, groupC)

	// GroupA gets connection 1 with "read", GroupC gets connection 1 with "read_write"
	store.GrantConnectionPrivilege(groupA, 1, AccessLevelRead)
	store.GrantConnectionPrivilege(groupC, 1, AccessLevelReadWrite)

	// GroupA also gets connection 2 with "read"
	store.GrantConnectionPrivilege(groupA, 2, AccessLevelRead)

	// GroupC's effective privileges should show "read_write" for connection 1
	effectiveC, err := store.GetGroupEffectiveConnectionPrivileges(groupC)
	if err != nil {
		t.Fatalf("Failed to get effective connection privileges for GroupC: %v", err)
	}

	connMap := make(map[int]string)
	for _, p := range effectiveC {
		connMap[p.ConnectionID] = p.AccessLevel
	}

	if connMap[1] != AccessLevelReadWrite {
		t.Errorf("Expected 'read_write' for connection 1 (highest wins), got %q", connMap[1])
	}

	// GroupC should inherit connection 2 from GroupA
	if connMap[2] != AccessLevelRead {
		t.Errorf("Expected 'read' for connection 2 (inherited from GroupA), got %q", connMap[2])
	}

	if len(connMap) != 2 {
		t.Errorf("Expected 2 effective connection privileges for GroupC, got %d", len(connMap))
	}
}

func TestGetGroupEffectiveAdminPermissions(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	// Create group hierarchy: GroupA -> GroupB -> GroupC
	groupA, _ := store.CreateGroup("group-a", "Group A")
	groupB, _ := store.CreateGroup("group-b", "Group B")
	groupC, _ := store.CreateGroup("group-c", "Group C")
	store.AddGroupToGroup(groupA, groupB)
	store.AddGroupToGroup(groupB, groupC)

	// Assign "manage_users" to GroupA, "manage_groups" to GroupC
	store.GrantAdminPermission(groupA, PermManageUsers)
	store.GrantAdminPermission(groupC, PermManageGroups)

	// GroupC's effective permissions should include both
	effectiveC, err := store.GetGroupEffectiveAdminPermissions(groupC)
	if err != nil {
		t.Fatalf("Failed to get effective admin permissions for GroupC: %v", err)
	}

	effectiveCSet := make(map[string]bool)
	for _, p := range effectiveC {
		effectiveCSet[p] = true
	}

	if !effectiveCSet[PermManageUsers] {
		t.Error("Expected GroupC to inherit 'manage_users' from GroupA")
	}
	if !effectiveCSet[PermManageGroups] {
		t.Error("Expected GroupC to have its own 'manage_groups'")
	}
	if len(effectiveC) != 2 {
		t.Errorf("Expected 2 effective permissions for GroupC, got %d", len(effectiveC))
	}

	// GroupA's effective permissions should include only "manage_users"
	effectiveA, err := store.GetGroupEffectiveAdminPermissions(groupA)
	if err != nil {
		t.Fatalf("Failed to get effective admin permissions for GroupA: %v", err)
	}

	if len(effectiveA) != 1 {
		t.Errorf("Expected 1 effective permission for GroupA, got %d", len(effectiveA))
	}
	if len(effectiveA) > 0 && effectiveA[0] != PermManageUsers {
		t.Errorf("Expected 'manage_users' for GroupA, got %q", effectiveA[0])
	}
}

func TestMCPPrivilegeCount(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	if count := store.MCPPrivilegeCount(); count != 0 {
		t.Errorf("Expected 0 privileges initially, got %d", count)
	}

	store.RegisterMCPPrivilege("tool1", MCPPrivilegeTypeTool, "", false)
	store.RegisterMCPPrivilege("tool2", MCPPrivilegeTypeTool, "", false)

	if count := store.MCPPrivilegeCount(); count != 2 {
		t.Errorf("Expected 2 privileges, got %d", count)
	}
}

// =============================================================================
// IsPrivilegeAssignedToAnyGroup Wildcard Tests
// =============================================================================

func TestIsPrivilegeAssignedToAnyGroupWildcard(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	// Register a tool and leave another unregistered
	store.RegisterMCPPrivilege("registered_tool", MCPPrivilegeTypeTool, "Registered", false)

	// Create a group with wildcard MCP privilege
	groupID, _ := store.CreateGroup("wildcard-group", "Wildcard group")
	store.GrantMCPPrivilegeByName(groupID, "*")

	// Registered tool should be considered restricted (wildcard grant exists)
	assigned, err := store.IsPrivilegeAssignedToAnyGroup("registered_tool")
	if err != nil {
		t.Fatalf("Failed to check assignment: %v", err)
	}
	if !assigned {
		t.Error("Expected registered tool to be restricted when wildcard grant exists")
	}

	// Unregistered tool should also be considered restricted (wildcard grant exists)
	assigned, err = store.IsPrivilegeAssignedToAnyGroup("unregistered_tool")
	if err != nil {
		t.Fatalf("Failed to check assignment: %v", err)
	}
	if !assigned {
		t.Error("Expected unregistered tool to be restricted when wildcard grant exists")
	}
}

func TestIsPrivilegeAssignedToAnyGroupNoGrants(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	// No groups have any MCP grants at all
	assigned, err := store.IsPrivilegeAssignedToAnyGroup("some_tool")
	if err != nil {
		t.Fatalf("Failed to check assignment: %v", err)
	}
	if assigned {
		t.Error("Expected tool to NOT be restricted when no grants exist at all")
	}
}

func TestIsPrivilegeAssignedToAnyGroupSpecificOnly(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	// Register and assign only a specific tool (no wildcard)
	store.RegisterMCPPrivilege("specific_tool", MCPPrivilegeTypeTool, "Specific", false)
	groupID, _ := store.CreateGroup("specific-group", "Specific group")
	store.GrantMCPPrivilegeByName(groupID, "specific_tool")

	// The assigned tool should be restricted
	assigned, err := store.IsPrivilegeAssignedToAnyGroup("specific_tool")
	if err != nil {
		t.Fatalf("Failed to check assignment: %v", err)
	}
	if !assigned {
		t.Error("Expected specific_tool to be restricted")
	}

	// An unregistered tool should NOT be restricted (no wildcard grant)
	assigned, err = store.IsPrivilegeAssignedToAnyGroup("other_tool")
	if err != nil {
		t.Fatalf("Failed to check assignment: %v", err)
	}
	if assigned {
		t.Error("Expected other_tool to NOT be restricted when only specific grants exist")
	}
}

// =============================================================================
// IsPrivilegePublic Tests
// =============================================================================

func TestIsPrivilegePublic(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	// Test unregistered privilege
	isPublic, isRegistered, err := store.IsPrivilegePublic("unregistered_tool")
	if err != nil {
		t.Fatalf("Failed to check public status: %v", err)
	}
	if isRegistered {
		t.Error("Expected unregistered tool to not be registered")
	}
	if isPublic {
		t.Error("Expected unregistered tool to not be public")
	}

	// Register a non-public tool
	store.RegisterMCPPrivilege("private_tool", MCPPrivilegeTypeTool, "Private", false)
	isPublic, isRegistered, err = store.IsPrivilegePublic("private_tool")
	if err != nil {
		t.Fatalf("Failed to check public status: %v", err)
	}
	if !isRegistered {
		t.Error("Expected private_tool to be registered")
	}
	if isPublic {
		t.Error("Expected private_tool to not be public")
	}

	// Register a public tool
	store.RegisterMCPPrivilege("public_tool", MCPPrivilegeTypeTool, "Public", true)
	isPublic, isRegistered, err = store.IsPrivilegePublic("public_tool")
	if err != nil {
		t.Fatalf("Failed to check public status: %v", err)
	}
	if !isRegistered {
		t.Error("Expected public_tool to be registered")
	}
	if !isPublic {
		t.Error("Expected public_tool to be public")
	}
}
