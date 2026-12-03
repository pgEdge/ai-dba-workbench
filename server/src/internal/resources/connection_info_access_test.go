/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package resources_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgedge/ai-workbench/server/internal/auth"
	"github.com/pgedge/ai-workbench/server/internal/database"
	"github.com/pgedge/ai-workbench/server/internal/mcp"
	"github.com/pgedge/ai-workbench/server/internal/resources"
	"github.com/pgedge/ai-workbench/server/internal/tools"
)

// accessFixture is a reader whose selected connection is readable until
// withdraw runs.
type accessFixture struct {
	ctx          context.Context
	tokenHash    string
	connectionID int
	withdraw     func(t *testing.T)
}

// accessCase builds one way of losing access to a selected connection.
type accessCase struct {
	name  string
	build func(t *testing.T, env *accessEnv, tokenHash string) accessFixture
}

// accessEnv holds the stores the connection_info access tests share.
type accessEnv struct {
	store     *auth.AuthStore
	datastore *database.Datastore
	pool      *pgxpool.Pool
}

// newAccessEnv returns an auth store with a connection owner, and a
// datastore over the minimum connections table.
func newAccessEnv(t *testing.T) *accessEnv {
	t.Helper()
	datastore, cleanup := resources.NewConnectionInfoTestPool(t)
	t.Cleanup(cleanup)
	pool, err := pgxpool.New(context.Background(), os.Getenv("TEST_AI_WORKBENCH_SERVER"))
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(pool.Close)

	store, _ := resources.ReadTestAuthStore(t)
	if err := store.CreateUser("owner", "Password1234", "", "", ""); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if _, err := store.RegisterMCPPrivilege("read_resource",
		auth.MCPPrivilegeTypeTool, "read resource", true); err != nil {
		t.Fatalf("RegisterMCPPrivilege: %v", err)
	}
	return &accessEnv{store: store, datastore: datastore, pool: pool}
}

// createConnection adds a connection owned by "owner".
func (env *accessEnv) createConnection(t *testing.T, name string, shared bool) int {
	t.Helper()
	conn, err := env.datastore.CreateConnection(context.Background(),
		database.ConnectionCreateParams{
			Name: name, Host: "192.0.2.20", Port: 5432, DatabaseName: "appdb",
			Username: "appuser", IsMonitored: true, IsShared: shared,
			OwnerUsername: "owner",
		})
	if err != nil {
		t.Fatalf("CreateConnection: %v", err)
	}
	return conn.ID
}

// newReader creates a user named tokenHash, so that each case's audit
// row is its own rather than coalesced with another case's, and returns
// the user's ID and the context a session token of theirs carries.
func (env *accessEnv) newReader(t *testing.T, tokenHash string) (int64, context.Context) {
	t.Helper()
	if err := env.store.CreateUser(tokenHash, "Password1234", "", "", ""); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	userID, err := env.store.GetUserID(tokenHash)
	if err != nil {
		t.Fatalf("GetUserID: %v", err)
	}
	ctx := context.WithValue(context.Background(), auth.TokenHashContextKey, tokenHash)
	ctx = context.WithValue(ctx, auth.UsernameContextKey, tokenHash)
	ctx = context.WithValue(ctx, auth.IsAPITokenContextKey, false)
	ctx = context.WithValue(ctx, auth.UserIDContextKey, userID)
	return userID, context.WithValue(ctx, auth.IsSuperuserContextKey, false)
}

// accessCases are the three ways a reader loses a selected connection.
var accessCases = []accessCase{
	{"group grant removed", func(t *testing.T, env *accessEnv, tokenHash string) accessFixture {
		connID := env.createConnection(t, "granted", false)
		readerID, ctx := env.newReader(t, tokenHash)
		groupID, err := env.store.CreateGroup("readers-"+tokenHash, "")
		if err != nil {
			t.Fatalf("CreateGroup: %v", err)
		}
		if err := env.store.AddUserToGroup(groupID, readerID); err != nil {
			t.Fatalf("AddUserToGroup: %v", err)
		}
		if err := env.store.GrantConnectionPrivilege(groupID, connID, auth.AccessLevelRead); err != nil {
			t.Fatalf("GrantConnectionPrivilege: %v", err)
		}
		return accessFixture{ctx, tokenHash, connID, func(t *testing.T) {
			if err := env.store.RevokeConnectionPrivilege(groupID, connID); err != nil {
				t.Fatalf("RevokeConnectionPrivilege: %v", err)
			}
		}}
	}},
	{"connection made private", func(t *testing.T, env *accessEnv, tokenHash string) accessFixture {
		connID := env.createConnection(t, "shared", true)
		_, ctx := env.newReader(t, tokenHash)
		return accessFixture{ctx, tokenHash, connID, func(t *testing.T) {
			if _, err := env.pool.Exec(context.Background(),
				"UPDATE connections SET is_shared = false WHERE id = $1", connID); err != nil {
				t.Fatalf("make private: %v", err)
			}
		}}
	}},
	{"token connection scope narrowed", func(t *testing.T, env *accessEnv, tokenHash string) accessFixture {
		connID := env.createConnection(t, "scoped", true)
		otherID := env.createConnection(t, "other", true)
		actor := env.store.AsActor(auth.SystemActor())
		_, ctx := env.newReader(t, tokenHash)
		_, token, err := actor.CreateToken(tokenHash, "scoped", nil, false)
		if err != nil {
			t.Fatalf("CreateToken: %v", err)
		}
		scope := func(id int) {
			if err := actor.SetTokenConnectionScope(token.ID, []auth.ScopedConnection{
				{ConnectionID: id, AccessLevel: auth.AccessLevelRead}}, false); err != nil {
				t.Fatalf("SetTokenConnectionScope: %v", err)
			}
		}
		scope(connID)
		ctx = context.WithValue(ctx, auth.IsAPITokenContextKey, true)
		ctx = context.WithValue(ctx, auth.TokenIDContextKey, token.ID)
		return accessFixture{ctx, tokenHash, connID, func(*testing.T) { scope(otherID) }}
	}},
}

// decodeInfo decodes a connection_info response.
func decodeInfo(t *testing.T, text string) resources.ConnectionInfo {
	t.Helper()
	var info resources.ConnectionInfo
	if err := json.Unmarshal([]byte(text), &info); err != nil {
		t.Fatalf("decode %q: %v", text, err)
	}
	return info
}

// checkWithdrawn runs read before and after access is withdrawn and
// checks that the second read reports nothing about the connection and
// clears the selection.
func checkWithdrawn(t *testing.T, env *accessEnv, f accessFixture,
	read func(ctx context.Context) string) {

	t.Helper()
	if err := env.store.SetConnectionSession(f.tokenHash, f.connectionID, nil); err != nil {
		t.Fatalf("SetConnectionSession: %v", err)
	}
	if info := decodeInfo(t, read(f.ctx)); !info.Connected {
		t.Fatalf("expected the connection before withdrawal, got %q", info.Message)
	}

	f.withdraw(t)

	info := decodeInfo(t, read(f.ctx))
	if info.Connected || info.ConnectionID != nil || info.Host != nil ||
		info.Username != nil || info.DatabaseName != nil {
		t.Errorf("connection details returned after withdrawal: %+v", info)
	}
	if info.Message != resources.ConnectionNoLongerAccessibleMessage {
		t.Errorf("message = %q", info.Message)
	}
	session, err := env.store.GetConnectionSession(f.tokenHash)
	if err != nil || session != nil {
		t.Errorf("selection not cleared: %+v (%v)", session, err)
	}
}

// TestConnectionInfoRechecksAccessIntegration checks resources/read of
// pg://connection_info after each way of losing access: the details
// are withheld, the selection is cleared and the refusal reaches the
// denied hook.
func TestConnectionInfoRechecksAccessIntegration(t *testing.T) {
	env := newAccessEnv(t)
	for i, tc := range accessCases {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.build(t, env, fmt.Sprintf("resources-read-%d", i))
			registry := resources.NewContextAwareRegistry(nil, resources.ReadTestConfig(),
				env.store, env.datastore)
			var denied []int
			registry.SetConnectionDenied(func(_ context.Context, id int) {
				denied = append(denied, id)
			})

			checkWithdrawn(t, env, f, func(ctx context.Context) string {
				content, err := registry.Read(ctx, resources.URIConnectionInfo)
				if err != nil {
					t.Fatalf("Read: %v", err)
				}
				return content.Contents[0].Text
			})
			if len(denied) != 1 || denied[0] != f.connectionID {
				t.Errorf("denied = %v, want [%d]", denied, f.connectionID)
			}
		})
	}
}

// TestReadResourceToolRechecksConnectionAccessIntegration checks the
// read_resource tool the same way, through the provider, which audits
// the refusal as connection.read of the connection.
func TestReadResourceToolRechecksConnectionAccessIntegration(t *testing.T) {
	env := newAccessEnv(t)
	for i, tc := range accessCases {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.build(t, env, fmt.Sprintf("read-resource-%d", i))
			clientManager := database.NewClientManager(nil)
			t.Cleanup(func() { _ = clientManager.CloseAll() }) //nolint:errcheck // test teardown
			cfg := resources.ReadTestConfig()
			provider := tools.NewContextAwareProvider(clientManager,
				resources.NewContextAwareRegistry(clientManager, cfg, env.store, env.datastore),
				nil, cfg, env.store, nil, env.datastore)

			checkWithdrawn(t, env, f, func(ctx context.Context) string {
				resp, err := provider.Execute(ctx, "read_resource",
					map[string]any{"uri": resources.URIConnectionInfo})
				if err != nil {
					t.Fatalf("Execute: %v", err)
				}
				if resp.IsError {
					t.Fatalf("read_resource refused: %+v", resp)
				}
				return firstContent(t, resp)
			})

			events, _, err := env.store.ListAuditEvents(auth.AuditFilter{
				Action: "connection.read", Outcome: string(auth.OutcomeDenied)})
			if err != nil {
				t.Fatalf("ListAuditEvents: %v", err)
			}
			want := fmt.Sprintf("connections/%d", f.connectionID)
			found := false
			for _, event := range events {
				var details struct {
					Target string `json:"target"`
				}
				if json.Unmarshal(event.Details, &details) == nil && details.Target == want {
					found = true
				}
			}
			if !found {
				t.Errorf("no denied connection.read audit row for %s", want)
			}
		})
	}
}

// firstContent returns the text of a tool response's first item.
func firstContent(t *testing.T, resp mcp.ToolResponse) string {
	t.Helper()
	if len(resp.Content) == 0 {
		t.Fatal("empty response")
	}
	return resp.Content[0].Text
}
