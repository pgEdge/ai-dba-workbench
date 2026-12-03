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
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

// legacyWildcardFixture is a v6 auth database holding a privilege row
// named "*" (legacyID), granted to groups legacyOnly and legacyMixed;
// legacyMixed also holds tool_a and tool_b, and untouched holds only
// tool_a. member belongs to legacyOnly and tokenID is member's token.
type legacyWildcardFixture struct {
	dir         string
	legacyID    int64
	toolA       int64
	toolB       int64
	legacyOnly  int64
	legacyMixed int64
	untouched   int64
	memberID    int64
	tokenID     int64
	secret      string
}

// openAuthStoreAt opens the auth store in dir with the test key.
func openAuthStoreAt(t *testing.T, dir string) *AuthStore {
	t.Helper()
	store, err := NewAuthStore(dir, 0, 0, AuditKeyForTesting())
	if err != nil {
		t.Fatalf("open auth store: %v", err)
	}
	store.SetBcryptCostForTesting(t, bcrypt.MinCost)
	return store
}

// newLegacyWildcardFixture builds the fixture and leaves the store
// closed at schema version 6. When tokenScoped is set, member's token
// scope names the legacy row as well as tool_a.
func newLegacyWildcardFixture(t *testing.T, tokenScoped bool) *legacyWildcardFixture {
	t.Helper()
	f := &legacyWildcardFixture{dir: t.TempDir()}
	store := openAuthStoreAt(t, f.dir)

	var err error
	if f.toolA, err = store.RegisterMCPPrivilege("tool_a", MCPPrivilegeTypeTool, "A", false); err != nil {
		t.Fatalf("register tool_a: %v", err)
	}
	if f.toolB, err = store.RegisterMCPPrivilege("tool_b", MCPPrivilegeTypeTool, "B", false); err != nil {
		t.Fatalf("register tool_b: %v", err)
	}
	res, err := store.db.Exec(
		`INSERT INTO mcp_privilege_identifiers (identifier, item_type) VALUES ('*', 'tool')`)
	if err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}
	if f.legacyID, err = res.LastInsertId(); err != nil {
		t.Fatalf("legacy row id: %v", err)
	}

	for name, id := range map[string]*int64{
		"legacy-only": &f.legacyOnly, "legacy-mixed": &f.legacyMixed, "untouched": &f.untouched,
	} {
		if *id, err = store.CreateGroup(name, ""); err != nil {
			t.Fatalf("create group %s: %v", name, err)
		}
	}
	for _, grant := range [][2]int64{
		{f.legacyOnly, f.legacyID},
		{f.legacyMixed, f.legacyID}, {f.legacyMixed, f.toolA}, {f.legacyMixed, f.toolB},
		{f.untouched, f.toolA},
	} {
		if _, err := store.db.Exec(
			"INSERT INTO group_mcp_privileges (group_id, privilege_identifier_id) VALUES (?, ?)",
			grant[0], grant[1]); err != nil {
			t.Fatalf("seed grant %v: %v", grant, err)
		}
	}

	if err := store.CreateUser("member", "Password1234", "", "", ""); err != nil {
		t.Fatalf("create user: %v", err)
	}
	if f.memberID, err = store.GetUserID("member"); err != nil {
		t.Fatalf("user id: %v", err)
	}
	if err := store.AddUserToGroup(f.legacyOnly, f.memberID); err != nil {
		t.Fatalf("add member: %v", err)
	}
	secret, token, err := store.AsActor(systemActor).CreateToken("member", "scoped", nil, true)
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	f.tokenID = token.ID
	f.secret = secret
	if tokenScoped {
		if err := store.AsActor(systemActor).SetTokenMCPScopeByNames(
			f.tokenID, []string{"tool_a"}, true); err != nil {
			t.Fatalf("scope token: %v", err)
		}
		if _, err := store.db.Exec(
			"INSERT INTO token_mcp_scope (token_id, privilege_identifier_id) VALUES (?, ?)",
			f.tokenID, f.legacyID); err != nil {
			t.Fatalf("scope token to legacy row: %v", err)
		}
	}

	setSchemaVersion(t, store, 6)
	if err := store.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	return f
}

// groupGrantIDs lists the privilege ids granted to a group, ascending.
func groupGrantIDs(t *testing.T, store *AuthStore, groupID int64) []int64 {
	t.Helper()
	rows, err := store.db.Query(
		`SELECT privilege_identifier_id FROM group_mcp_privileges
         WHERE group_id = ? ORDER BY privilege_identifier_id`, groupID)
	if err != nil {
		t.Fatalf("list grants: %v", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan grant: %v", err)
		}
		ids = append(ids, id)
	}
	return ids
}

// queryInt runs a single-value integer query.
func queryInt(t *testing.T, store *AuthStore, query string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := store.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// conversionEvents lists the group ids of the migration's audit events.
func conversionEvents(t *testing.T, store *AuthStore) []int64 {
	t.Helper()
	rows, err := store.db.Query(
		`SELECT target_id FROM audit_events
         WHERE action = ? AND details LIKE '%legacy_privilege_id%'
         ORDER BY target_id`, auditActionPrivilegeMCPGrant)
	if err != nil {
		t.Fatalf("list audit events: %v", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan audit event: %v", err)
		}
		ids = append(ids, id)
	}
	return ids
}

func equalIDs(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestMigrateV6ToV7ConvertsLegacyWildcardGrants opens a v6 database
// holding a legacy "*" row granted to two groups and checks each group
// ends with only the wildcard grant, one audit event apiece, and the row
// is deleted unless a token scope still names it.
func TestMigrateV6ToV7ConvertsLegacyWildcardGrants(t *testing.T) {
	tests := []struct {
		name        string
		tokenScoped bool
	}{
		{"no token scope names the row", false},
		{"a token scope names the row", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newLegacyWildcardFixture(t, tt.tokenScoped)
			logged := captureLog(t)
			store := openAuthStoreAt(t, f.dir)
			defer store.Close()

			named := fmt.Sprintf("token %d (owner \"member\", annotation \"scoped\")", f.tokenID)
			if got := strings.Contains(logged.String(), named); got != tt.tokenScoped {
				t.Errorf("log names %q = %v, want %v:\n%s", named, got, tt.tokenScoped, logged)
			}
			if strings.Contains(logged.String(), f.secret) {
				t.Error("log holds the token secret")
			}

			if v := queryInt(t, store, "SELECT MAX(version) FROM schema_version"); v != 7 {
				t.Fatalf("schema version = %d, want 7", v)
			}
			wildcardOnly := []int64{MCPPrivilegeIDWildcard}
			for _, g := range []int64{f.legacyOnly, f.legacyMixed} {
				if got := groupGrantIDs(t, store, g); !equalIDs(got, wildcardOnly) {
					t.Errorf("group %d grants = %v, want only the wildcard", g, got)
				}
			}
			if got := groupGrantIDs(t, store, f.untouched); !equalIDs(got, []int64{f.toolA}) {
				t.Errorf("untouched group grants = %v, want [tool_a]", got)
			}

			want := []int64{f.legacyOnly, f.legacyMixed}
			sort.Slice(want, func(i, j int) bool { return want[i] < want[j] })
			if got := conversionEvents(t, store); !equalIDs(got, want) {
				t.Errorf("audited groups = %v, want %v", got, want)
			}
			if rows, firstBad, err := store.VerifyAuditChain(); err != nil || firstBad != 0 {
				t.Errorf("audit chain: rows %d firstBad %d err %v", rows, firstBad, err)
			}

			rowsLeft := queryInt(t, store,
				"SELECT COUNT(*) FROM mcp_privilege_identifiers WHERE identifier = '*'")
			scopeRefs := queryInt(t, store,
				"SELECT COUNT(*) FROM token_mcp_scope WHERE privilege_identifier_id = ?", f.legacyID)
			if tt.tokenScoped {
				if rowsLeft != 1 || scopeRefs != 1 {
					t.Errorf("legacy row %d, scope refs %d; want both kept", rowsLeft, scopeRefs)
				}
			} else if rowsLeft != 0 {
				t.Errorf("legacy row count = %d, want it deleted", rowsLeft)
			}

			privs, err := store.GetUserMCPPrivileges(f.memberID)
			if err != nil || !privs["*"] {
				t.Errorf("member privileges = %v, %v; want the wildcard kept", privs, err)
			}

			// Running the step again changes nothing and audits nothing.
			before := queryInt(t, store, "SELECT COUNT(*) FROM audit_events")
			if err := store.migrateV6ToV7(); err != nil {
				t.Fatalf("repeat migration: %v", err)
			}
			if after := queryInt(t, store, "SELECT COUNT(*) FROM audit_events"); after != before {
				t.Errorf("repeat migration wrote %d audit events", after-before)
			}
			if got := groupGrantIDs(t, store, f.legacyMixed); !equalIDs(got, wildcardOnly) {
				t.Errorf("after repeat, mixed group grants = %v", got)
			}
		})
	}
}

// TestMigrateV6ToV7WaitsForRechain checks a store opened to re-chain
// the audit log leaves the database at version 6 with its grants as
// they were, and the next ordinary open converts them.
func TestMigrateV6ToV7WaitsForRechain(t *testing.T) {
	f := newLegacyWildcardFixture(t, false)

	rechain, err := newAuthStore(f.dir, 0, 0, AuditKeyForTesting(), true)
	if err != nil {
		t.Fatalf("open for re-chain: %v", err)
	}
	if v := queryInt(t, rechain, "SELECT MAX(version) FROM schema_version"); v != 6 {
		t.Errorf("schema version = %d, want 6 while re-chaining", v)
	}
	if got := groupGrantIDs(t, rechain, f.legacyOnly); !equalIDs(got, []int64{f.legacyID}) {
		t.Errorf("grants = %v, want the legacy grant untouched", got)
	}
	if err := rechain.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	store := openAuthStoreAt(t, f.dir)
	defer store.Close()
	if v := queryInt(t, store, "SELECT MAX(version) FROM schema_version"); v != 7 {
		t.Errorf("schema version = %d, want 7", v)
	}
}

// TestNewAuthStoreReportsV7MigrationFailure checks a failed conversion
// is refused at open, names the step and rolls back every grant.
func TestNewAuthStoreReportsV7MigrationFailure(t *testing.T) {
	f := newLegacyWildcardFixture(t, false)
	store := openAuthStoreAtVersionGuard(t, f.dir)
	store.Close()

	reopened, err := NewAuthStore(f.dir, 0, 0, AuditKeyForTesting())
	if err == nil {
		reopened.Close()
		t.Fatal("expected NewAuthStore to fail when the migration fails")
	}
	if !strings.Contains(err.Error(), "v6 to v7") {
		t.Errorf("unexpected error text: %v", err)
	}

	rechain, err := newAuthStore(f.dir, 0, 0, AuditKeyForTesting(), true)
	if err != nil {
		t.Fatalf("open for inspection: %v", err)
	}
	defer rechain.Close()
	if got := groupGrantIDs(t, rechain, f.legacyMixed); !equalIDs(got,
		sortedIDs(f.toolA, f.toolB, f.legacyID)) {
		t.Errorf("mixed group grants = %v, want them rolled back", got)
	}
	if got := conversionEvents(t, rechain); len(got) != 0 {
		t.Errorf("audit events %v survived the rollback", got)
	}
}

// openAuthStoreAtVersionGuard opens the v6 database for re-chain, which
// skips the conversion, and replaces schema_version with a table that
// refuses version 7, so the conversion's version stamp fails.
func openAuthStoreAtVersionGuard(t *testing.T, dir string) *AuthStore {
	t.Helper()
	store, err := newAuthStore(dir, 0, 0, AuditKeyForTesting(), true)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	execAll(t, store,
		"DROP TABLE schema_version",
		"CREATE TABLE schema_version (version INTEGER PRIMARY KEY CHECK (version < 7))",
		"INSERT INTO schema_version (version) VALUES (6)")
	return store
}

func sortedIDs(ids ...int64) []int64 {
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// TestMigrateV6ToV7Errors covers the conversion's failure paths by
// removing the table a step reads or refusing the write it makes.
func TestMigrateV6ToV7Errors(t *testing.T) {
	refuse := func(when, table string) func(*testing.T, *AuthStore) {
		return func(t *testing.T, store *AuthStore) {
			execAll(t, store, "CREATE TRIGGER refuse_"+table+" BEFORE "+when+" ON "+table+
				" BEGIN SELECT RAISE(ABORT, 'refused'); END")
		}
	}
	drop := func(table string) func(*testing.T, *AuthStore) {
		return func(t *testing.T, store *AuthStore) { dropAuthTable(t, store.db, table) }
	}
	tests := []struct {
		name     string
		noGrant  bool
		sabotage func(*testing.T, *AuthStore)
		want     string
	}{
		{"store closed", false, func(t *testing.T, s *AuthStore) { s.db.Close() }, "begin legacy wildcard"},
		{"identifier lookup", false, drop("mcp_privilege_identifiers"), "look up legacy wildcard"},
		{"group listing", false, drop("group_mcp_privileges"), "list groups granted legacy wildcard"},
		{"wildcard insert", false, refuse("INSERT", "group_mcp_privileges"), "grant wildcard to group"},
		{"grant removal", false, refuse("DELETE", "group_mcp_privileges"), "remove individual MCP privileges"},
		{"audit insert", false, refuse("INSERT", "audit_events"), "audit wildcard conversion"},
		{"version clear", true, refuse("DELETE", "schema_version"), "clear schema version"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, cleanup := createTestAuthStoreForPrivileges(t)
			defer cleanup()

			groupID, err := store.CreateGroup("ops", "")
			if err != nil {
				t.Fatalf("create group: %v", err)
			}
			execAll(t, store,
				`INSERT INTO mcp_privilege_identifiers (identifier, item_type) VALUES ('*', 'tool')`)
			if !tt.noGrant {
				if _, err := store.db.Exec(
					`INSERT INTO group_mcp_privileges (group_id, privilege_identifier_id)
                     SELECT ?, id FROM mcp_privilege_identifiers WHERE identifier = '*'`,
					groupID); err != nil {
					t.Fatalf("seed grant: %v", err)
				}
			}
			tt.sabotage(t, store)

			err = store.migrateV6ToV7()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want one containing %q", err, tt.want)
			}
		})
	}
}

// TestRevokeWildcardRemovesLegacyGrant checks revoking "*" removes a
// grant of a legacy row named "*", alone or beside the wildcard grant,
// since both are listed as "*".
func TestRevokeWildcardRemovesLegacyGrant(t *testing.T) {
	tests := []struct {
		name         string
		withWildcard bool
	}{
		{"legacy grant only", false},
		{"legacy grant beside the wildcard", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, cleanup := createTestAuthStoreForPrivileges(t)
			defer cleanup()

			groupID, err := store.CreateGroup("ops", "")
			if err != nil {
				t.Fatalf("create group: %v", err)
			}
			res, err := store.db.Exec(
				`INSERT INTO mcp_privilege_identifiers (identifier, item_type) VALUES ('*', 'tool')`)
			if err != nil {
				t.Fatalf("insert legacy row: %v", err)
			}
			legacyID, _ := res.LastInsertId()
			if err := store.GrantMCPPrivilege(groupID, legacyID); err != nil {
				t.Fatalf("grant legacy row: %v", err)
			}
			if tt.withWildcard {
				if _, err := store.db.Exec(
					"INSERT INTO group_mcp_privileges (group_id, privilege_identifier_id) VALUES (?, 0)",
					groupID); err != nil {
					t.Fatalf("grant wildcard: %v", err)
				}
			}

			if err := store.RevokeMCPPrivilegeByName(groupID, "*"); err != nil {
				t.Fatalf("revoke *: %v", err)
			}
			if got := groupGrantIDs(t, store, groupID); len(got) != 0 {
				t.Errorf("grants after revoke = %v, want none", got)
			}
			if err := store.RevokeMCPPrivilegeByName(groupID, "*"); !errors.Is(err, ErrMCPPrivilegeGrantNotFound) {
				t.Errorf("second revoke err = %v, want ErrMCPPrivilegeGrantNotFound", err)
			}
		})
	}
}

// TestLegacyWildcardGroupGrantConfersNothing checks a group grant of a
// legacy row named "*" no longer reads as the wildcard, so a member
// gains no non-public tool through it.
func TestLegacyWildcardGroupGrantConfersNothing(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	if _, err := store.RegisterMCPPrivilege("tool_a", MCPPrivilegeTypeTool, "A", false); err != nil {
		t.Fatalf("register tool_a: %v", err)
	}
	groupID, err := store.CreateGroup("ops", "")
	if err != nil {
		t.Fatalf("create group: %v", err)
	}
	res, err := store.db.Exec(
		`INSERT INTO mcp_privilege_identifiers (identifier, item_type) VALUES ('*', 'tool')`)
	if err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}
	legacyID, _ := res.LastInsertId()
	if err := store.GrantMCPPrivilege(groupID, legacyID); err != nil {
		t.Fatalf("grant legacy row: %v", err)
	}
	if err := store.CreateUser("member", "Password1234", "", "", ""); err != nil {
		t.Fatalf("create user: %v", err)
	}
	userID, _ := store.GetUserID("member")
	if err := store.AddUserToGroup(groupID, userID); err != nil {
		t.Fatalf("add member: %v", err)
	}

	privs, err := store.GetUserMCPPrivileges(userID)
	if err != nil || privs["*"] {
		t.Fatalf("privileges = %v, %v; want no wildcard", privs, err)
	}
	ctx := context.WithValue(context.Background(), UserIDContextKey, userID)
	if NewRBACChecker(store).CanAccessMCPItem(ctx, "tool_a") {
		t.Error("legacy row granted tool_a")
	}
}

// TestLegacyWildcardTokenScopeEffectiveAccess checks a token scope row
// naming a legacy row called "*", which the v7 migration leaves in
// place, confers nothing on any path: the row admits no MCP item, is not
// listed, and does not make the scope read as unrestricted when the
// token's ceiling is judged, so the token can neither grant "*" nor
// promote a superuser. The fixture token is a superuser's, so an
// unrestricted scope passes both checks.
func TestLegacyWildcardTokenScopeEffectiveAccess(t *testing.T) {
	tests := []struct {
		name      string
		scope     []string
		legacy    bool
		reachesA  bool
		wantNames []string
		holdsAll  bool
	}{
		{"unscoped", nil, false, true, nil, true},
		{"tool_a only", []string{"tool_a"}, false, true, []string{"tool_a"}, false},
		{"tool_a and the legacy row", []string{"tool_a"}, true, true, []string{"tool_a"}, false},
		{"the legacy row only", nil, true, false, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, cleanup := newSuperuserScopeFixture(t)
			defer cleanup()

			if tt.scope != nil {
				f.setMCPScope(t, tt.scope)
			}
			if tt.legacy {
				execAll(t, f.store,
					`INSERT INTO mcp_privilege_identifiers (identifier, item_type) VALUES ('*', 'tool')`)
				if _, err := f.store.db.Exec(
					`INSERT INTO token_mcp_scope (token_id, privilege_identifier_id)
                     SELECT ?, id FROM mcp_privilege_identifiers WHERE identifier = '*'`,
					f.tokenID); err != nil {
					t.Fatalf("scope token to legacy row: %v", err)
				}
			}

			ctx := f.tokenCtx()
			if got := f.checker.CanAccessMCPItem(ctx, "tool_a"); got != tt.reachesA {
				t.Errorf("CanAccessMCPItem(tool_a) = %v, want %v", got, tt.reachesA)
			}
			if got := f.checker.CanAccessMCPItem(ctx, "tool_b"); got != tt.holdsAll {
				t.Errorf("CanAccessMCPItem(tool_b) = %v, want %v", got, tt.holdsAll)
			}
			if inScope, err := f.store.IsMCPItemInTokenScope(f.tokenID, "*"); err != nil ||
				inScope != (tt.scope == nil && !tt.legacy) {
				t.Errorf("IsMCPItemInTokenScope(*) = %v, %v", inScope, err)
			}

			names, err := f.store.GetTokenMCPScope(f.tokenID)
			if err != nil {
				t.Fatalf("read scope: %v", err)
			}
			if !equalStrings(names, tt.wantNames) {
				t.Errorf("GetTokenMCPScope = %v, want %v", names, tt.wantNames)
			}
			tx, err := f.store.db.Begin()
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			audited, err := tokenMCPScopeNamesTx(tx, f.tokenID)
			//nolint:errcheck // Read-only transaction.
			tx.Rollback()
			if err != nil || !equalStrings(audited, tt.wantNames) {
				t.Errorf("tokenMCPScopeNamesTx = %v, %v; want %v", audited, err, tt.wantNames)
			}

			if got := f.checker.CanGrantMCPItem(ctx, "*"); got != tt.holdsAll {
				t.Errorf("CanGrantMCPItem(*) = %v, want %v", got, tt.holdsAll)
			}
			if got := f.checker.TokenHoldsEverything(ctx); got != tt.holdsAll {
				t.Errorf("TokenHoldsEverything (superuser promotion) = %v, want %v", got, tt.holdsAll)
			}
			if eff := f.checker.GetEffectivePrivileges(ctx); eff.MCPPrivileges["*"] && !tt.holdsAll {
				t.Errorf("GetEffectivePrivileges reports * for %v", eff.MCPPrivileges)
			}
		})
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestPruneLegacyWildcardRowErrors covers the cleanup's failure paths.
func TestPruneLegacyWildcardRowErrors(t *testing.T) {
	tests := []struct {
		name     string
		sabotage func(*testing.T, *AuthStore)
		want     string
	}{
		{"store closed", func(t *testing.T, s *AuthStore) { s.db.Close() }, "begin legacy wildcard cleanup"},
		{"identifier lookup", func(t *testing.T, s *AuthStore) {
			dropAuthTable(t, s.db, "mcp_privilege_identifiers")
		}, "look up legacy wildcard"},
		{"group count", func(t *testing.T, s *AuthStore) {
			dropAuthTable(t, s.db, "group_mcp_privileges")
		}, "count group grants of legacy wildcard"},
		{"token listing", func(t *testing.T, s *AuthStore) {
			dropAuthTable(t, s.db, "token_mcp_scope")
		}, "list token scopes naming legacy wildcard"},
		{"identifier delete", func(t *testing.T, s *AuthStore) {
			execAll(t, s, `CREATE TRIGGER refuse_delete BEFORE DELETE ON mcp_privilege_identifiers
                BEGIN SELECT RAISE(ABORT, 'refused'); END`)
		}, "delete legacy wildcard"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, cleanup := createTestAuthStoreForPrivileges(t)
			defer cleanup()

			execAll(t, store,
				`INSERT INTO mcp_privilege_identifiers (identifier, item_type) VALUES ('*', 'tool')`)
			tt.sabotage(t, store)

			err := store.pruneLegacyWildcardRow()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want one containing %q", err, tt.want)
			}
		})
	}
}

// TestPruneLegacyWildcardRowOnEveryOpen checks a kept legacy row is
// reported on each open, naming the token with a bounded annotation,
// and is deleted on the first open after the last reference goes.
func TestPruneLegacyWildcardRowOnEveryOpen(t *testing.T) {
	f := newLegacyWildcardFixture(t, true)
	long := strings.Repeat("a", 200)
	store := openAuthStoreAt(t, f.dir)
	execAll(t, store, "UPDATE tokens SET annotation = '"+long+"'")
	store.Close()

	logged := captureLog(t)
	store = openAuthStoreAt(t, f.dir)
	named := fmt.Sprintf("token %d (owner \"member\", annotation %q)", f.tokenID, long[:maxLoggedAnnotation])
	if !strings.Contains(logged.String(), named) {
		t.Errorf("second open did not log %q:\n%s", named, logged)
	}
	if strings.Contains(logged.String(), long) {
		t.Error("log holds the whole annotation")
	}
	if n := queryInt(t, store, "SELECT COUNT(*) FROM mcp_privilege_identifiers WHERE identifier = '*'"); n != 1 {
		t.Errorf("legacy row count = %d, want it kept", n)
	}
	execAll(t, store, "DELETE FROM token_mcp_scope WHERE privilege_identifier_id <> 0")
	store.Close()

	logged.Reset()
	store = openAuthStoreAt(t, f.dir)
	defer store.Close()
	if n := queryInt(t, store, "SELECT COUNT(*) FROM mcp_privilege_identifiers WHERE identifier = '*'"); n != 0 {
		t.Errorf("legacy row count = %d, want it deleted", n)
	}
	if strings.Contains(logged.String(), "legacy MCP privilege") {
		t.Errorf("open after cleanup still warned:\n%s", logged)
	}
}

// TestLegacyWildcardRowInGroupReaders checks every group reader treats
// only the sentinel as the wildcard: the listings leave a legacy grant
// out and the audit renderings name it as the legacy row.
func TestLegacyWildcardRowInGroupReaders(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	toolA, err := store.RegisterMCPPrivilege("tool_a", MCPPrivilegeTypeTool, "A", false)
	if err != nil {
		t.Fatalf("register tool_a: %v", err)
	}
	groupID, err := store.CreateGroup("ops", "")
	if err != nil {
		t.Fatalf("create group: %v", err)
	}
	child, err := store.CreateGroup("child", "")
	if err != nil {
		t.Fatalf("create child: %v", err)
	}
	if err := store.AddGroupToGroup(groupID, child); err != nil {
		t.Fatalf("nest group: %v", err)
	}
	res, err := store.db.Exec(
		`INSERT INTO mcp_privilege_identifiers (identifier, item_type) VALUES ('*', 'tool')`)
	if err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}
	legacyID, _ := res.LastInsertId()
	for _, id := range []int64{toolA, legacyID} {
		if err := store.GrantMCPPrivilege(groupID, id); err != nil {
			t.Fatalf("grant %d: %v", id, err)
		}
	}

	var granted string
	if err := store.db.QueryRow(
		`SELECT json_extract(details, '$.privilege_name') FROM audit_events
         WHERE action = ? ORDER BY id DESC LIMIT 1`, auditActionPrivilegeMCPGrant).Scan(&granted); err != nil ||
		granted != mcpLegacyWildcardName {
		t.Errorf("grant audit name = %q, %v; want %q", granted, err, mcpLegacyWildcardName)
	}

	listed, err := store.ListGroupMCPPrivileges(groupID)
	if err != nil || len(listed) != 1 || listed[0].Identifier != "tool_a" {
		t.Errorf("ListGroupMCPPrivileges = %v, %v; want only tool_a", listed, err)
	}
	for _, g := range []int64{groupID, child} {
		names, err := store.GetGroupEffectiveMCPPrivileges(g)
		if err != nil || !equalStrings(names, []string{"tool_a"}) {
			t.Errorf("GetGroupEffectiveMCPPrivileges(%d) = %v, %v; want [tool_a]", g, names, err)
		}
	}

	tx, err := store.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	snapshot, err := groupMCPPrivilegesTx(tx, groupID)
	//nolint:errcheck // Read-only transaction.
	tx.Rollback()
	want := []string{mcpLegacyWildcardName, "tool_a"}
	sort.Strings(want)
	if err != nil || !equalStrings(snapshot, want) {
		t.Errorf("groupMCPPrivilegesTx = %v, %v; want %v", snapshot, err, want)
	}
}

// TestRevokeWildcardAuditsLegacyGrant checks revoking "*" names the
// legacy row it removed in the audit event.
func TestRevokeWildcardAuditsLegacyGrant(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	groupID, err := store.CreateGroup("ops", "")
	if err != nil {
		t.Fatalf("create group: %v", err)
	}
	res, err := store.db.Exec(
		`INSERT INTO mcp_privilege_identifiers (identifier, item_type) VALUES ('*', 'tool')`)
	if err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}
	legacyID, _ := res.LastInsertId()
	if err := store.GrantMCPPrivilege(groupID, legacyID); err != nil {
		t.Fatalf("grant legacy row: %v", err)
	}
	if err := store.RevokeMCPPrivilegeByName(groupID, "*"); err != nil {
		t.Fatalf("revoke *: %v", err)
	}
	var recorded int64
	if err := store.db.QueryRow(
		`SELECT json_extract(details, '$.legacy_privilege_id') FROM audit_events
         WHERE action = ? ORDER BY id DESC LIMIT 1`, auditActionPrivilegeMCPRevoke).Scan(&recorded); err != nil ||
		recorded != legacyID {
		t.Errorf("revoke audit legacy_privilege_id = %d, %v; want %d", recorded, err, legacyID)
	}

	t.Run("lookup failure", func(t *testing.T) {
		if err := store.GrantMCPPrivilege(groupID, legacyID); err != nil {
			t.Fatalf("grant legacy row: %v", err)
		}
		execAll(t, store, "ALTER TABLE mcp_privilege_identifiers RENAME TO mpi_gone")
		defer execAll(t, store, "ALTER TABLE mpi_gone RENAME TO mcp_privilege_identifiers")
		if err := store.RevokeMCPPrivilegeByName(groupID, "*"); err == nil {
			t.Error("revoke succeeded without the identifier table")
		}
	})
}

// TestLegacyWildcardScopedTokenOwnerGuard checks the owner rule reads a
// token scoped only to the legacy row as restricted to nothing, not as
// unrestricted, so a non-owner cannot widen it by calling the change a
// narrowing.
func TestLegacyWildcardScopedTokenOwnerGuard(t *testing.T) {
	f, cleanup := newOwnerGuardFixture(t)
	defer cleanup()

	execAll(t, f.store,
		`INSERT INTO mcp_privilege_identifiers (identifier, item_type) VALUES ('*', 'tool')`,
		"DELETE FROM token_mcp_scope")
	if _, err := f.store.db.Exec(
		`INSERT INTO token_mcp_scope (token_id, privilege_identifier_id)
         SELECT ?, id FROM mcp_privilege_identifiers WHERE identifier = '*'`, f.tokenID); err != nil {
		t.Fatalf("scope token to legacy row: %v", err)
	}

	checker := NewRBACChecker(f.store)
	stored, found, err := checker.loadStoredTokenScope(f.tokenID)
	if err != nil || !found || !stored.mcpRestricted || len(stored.mcp) != 0 {
		t.Fatalf("loadStoredTokenScope = %+v, %v, %v; want restricted to nothing", stored, found, err)
	}
	tx, err := f.store.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	inTx, err := storedTokenScopeTx(tx, f.tokenID)
	//nolint:errcheck // Read-only transaction.
	tx.Rollback()
	if err != nil || !inTx.mcpRestricted || len(inTx.mcp) != 0 {
		t.Fatalf("storedTokenScopeTx = %+v, %v; want restricted to nothing", inTx, err)
	}

	// other holds manage_token_scopes through a session; the handler
	// judges a session's change as allowed and leaves the owner rule to
	// the store.
	ctx := context.WithValue(context.Background(), UserIDContextKey, f.otherID)
	for _, mcp := range [][]string{{"tool_a"}, {"*"}} {
		change := restrictedChange()
		change.MCPPrivileges = mcp
		allowed, judged, err := checker.JudgeTokenScopeChange(ctx, f.tokenID, change)
		if err != nil || !allowed {
			t.Fatalf("JudgeTokenScopeChange(%v) = %v, %v", mcp, allowed, err)
		}
		err = f.store.AsActor(systemActor).SetTokenScope(f.tokenID, change, true,
			TokensOwnedBy(f.otherID), judged)
		if !errors.Is(err, ErrTokenNotOwned) {
			t.Errorf("SetTokenScope(%v) by non-owner = %v, want ErrTokenNotOwned", mcp, err)
		}
	}
}

// TestLegacyWildcardTokenScopeEffectivePrivileges checks the reported
// effective privileges of a non-superuser's token scoped to tool_a and
// the legacy row hold tool_a alone, though the owner holds the wildcard.
func TestLegacyWildcardTokenScopeEffectivePrivileges(t *testing.T) {
	f := newLegacyWildcardFixture(t, true)
	store := openAuthStoreAt(t, f.dir)
	defer store.Close()

	ctx := context.WithValue(context.Background(), UserIDContextKey, f.memberID)
	ctx = context.WithValue(ctx, IsAPITokenContextKey, true)
	ctx = context.WithValue(ctx, TokenIDContextKey, f.tokenID)
	got := NewRBACChecker(store).GetEffectivePrivileges(ctx)
	if len(got.MCPPrivileges) != 1 || !got.MCPPrivileges["tool_a"] {
		t.Errorf("effective MCP privileges = %v, want only tool_a", got.MCPPrivileges)
	}
}

// TestListGroupMCPPrivilegesScanError checks a row that cannot be read
// is reported rather than skipped.
func TestListGroupMCPPrivilegesScanError(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	groupID, err := store.CreateGroup("ops", "")
	if err != nil {
		t.Fatalf("create group: %v", err)
	}
	execAll(t, store,
		`INSERT INTO mcp_privilege_identifiers (identifier, item_type, created_at)
         VALUES ('tool_x', 'tool', 'not a time')`)
	if _, err := store.db.Exec(
		`INSERT INTO group_mcp_privileges (group_id, privilege_identifier_id)
         SELECT ?, id FROM mcp_privilege_identifiers WHERE identifier = 'tool_x'`,
		groupID); err != nil {
		t.Fatalf("seed grant: %v", err)
	}
	if _, err := store.ListGroupMCPPrivileges(groupID); err == nil ||
		!strings.Contains(err.Error(), "failed to scan privilege") {
		t.Errorf("err = %v, want a scan failure", err)
	}
}

// TestInitSchemaReportsSchemaCreationFailure checks a database that
// cannot take the schema is refused, naming the step.
func TestInitSchemaReportsSchemaCreationFailure(t *testing.T) {
	store, cleanup := createTestAuthStoreForPrivileges(t)
	defer cleanup()

	// The index statement in the schema then names a column that no
	// longer exists.
	execAll(t, store,
		"DELETE FROM schema_version",
		"DROP INDEX idx_mcp_privileges_type",
		"ALTER TABLE mcp_privilege_identifiers RENAME COLUMN item_type TO kind")
	if err := store.initSchema(); err == nil ||
		!strings.Contains(err.Error(), "failed to create schema") {
		t.Errorf("err = %v, want the schema creation failure", err)
	}
}
