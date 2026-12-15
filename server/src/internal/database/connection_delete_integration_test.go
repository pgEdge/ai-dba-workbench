/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package database

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// insertConnectionDeleteTestConnection inserts a connection row with
// the given name and (optional) cluster_id and returns its id. A nil
// clusterID inserts NULL for cluster_id, matching the production
// behavior where unattached connections have no cluster.
func insertConnectionDeleteTestConnection(
	t *testing.T,
	pool *pgxpool.Pool,
	name string,
	clusterID *int,
) int {
	t.Helper()
	var id int
	err := pool.QueryRow(context.Background(), `
        INSERT INTO connections (name, cluster_id, membership_source)
        VALUES ($1, $2, 'auto')
        RETURNING id
    `, name, clusterID).Scan(&id)
	if err != nil {
		t.Fatalf("Failed to insert connection %q: %v", name, err)
	}
	return id
}

// insertConnectionDeleteTestCluster inserts a clusters row with the
// supplied auto_cluster_key (which may be nil for user-created
// clusters) and returns its id.
func insertConnectionDeleteTestCluster(
	t *testing.T,
	pool *pgxpool.Pool,
	name string,
	autoKey *string,
	groupID int,
) int {
	t.Helper()
	var id int
	err := pool.QueryRow(context.Background(), `
        INSERT INTO clusters (name, auto_cluster_key, group_id, dismissed)
        VALUES ($1, $2, $3, FALSE)
        RETURNING id
    `, name, autoKey, groupID).Scan(&id)
	if err != nil {
		t.Fatalf("Failed to insert cluster %q: %v", name, err)
	}
	return id
}

// readClusterDismissed returns the dismissed flag for the cluster
// with the given id, failing the test if the row is missing.
func readClusterDismissed(t *testing.T, pool *pgxpool.Pool, id int) bool {
	t.Helper()
	var dismissed bool
	err := pool.QueryRow(context.Background(),
		`SELECT dismissed FROM clusters WHERE id = $1`, id,
	).Scan(&dismissed)
	if err != nil {
		t.Fatalf("Failed to read dismissed flag for cluster %d: %v", id, err)
	}
	return dismissed
}

// clusterRowExists reports whether a clusters row with the given id
// exists.
func clusterRowExists(t *testing.T, pool *pgxpool.Pool, id int) bool {
	t.Helper()
	var exists bool
	err := pool.QueryRow(context.Background(),
		`SELECT EXISTS (SELECT 1 FROM clusters WHERE id = $1)`, id,
	).Scan(&exists)
	if err != nil {
		t.Fatalf("Failed to check for cluster %d: %v", id, err)
	}
	return exists
}

// connectionMarkedDeleted reports whether the connection row with the
// given id carries a deleted_at mark, failing the test if the row is
// missing. DeleteConnection only marks the row (issue #669); the
// ConnectionPurger removes it later.
func connectionMarkedDeleted(t *testing.T, pool *pgxpool.Pool, id int) bool {
	t.Helper()
	var marked bool
	err := pool.QueryRow(context.Background(),
		`SELECT deleted_at IS NOT NULL FROM connections WHERE id = $1`, id,
	).Scan(&marked)
	if err != nil {
		t.Fatalf("Failed to read deleted_at for connection %d: %v", id, err)
	}
	return marked
}

// TestDeleteConnection_LastInAutoClusterDeletes verifies the fixes
// for issues #238 and #963. When the final connection attached to an
// auto-detected cluster is deleted, the cluster is deleted in the
// same transaction, so it no longer appears in autocomplete results
// and leaves no row behind to hold its name.
func TestDeleteConnection_LastInAutoClusterDeletes(t *testing.T) {
	ds, pool, cleanup := newClusterDismissTestDatastore(t)
	defer cleanup()

	ctx := context.Background()
	groupID := insertClusterDismissTestGroup(t, pool)
	autoKey := "spock:issue238-last"
	clusterID := insertConnectionDeleteTestCluster(
		t, pool, "auto-cluster-1", &autoKey, groupID,
	)
	connID := insertConnectionDeleteTestConnection(
		t, pool, "only-conn", &clusterID,
	)

	// Sanity: cluster appears in the autocomplete dropdown.
	summaries, err := ds.ListClustersForAutocomplete(ctx)
	if err != nil {
		t.Fatalf("ListClustersForAutocomplete failed: %v", err)
	}
	if !containsClusterID(summaries, clusterID) {
		t.Fatalf("dropdown missing freshly-inserted cluster %d", clusterID)
	}

	// Delete the only connection in the cluster.
	if err := ds.DeleteConnection(ctx, connID); err != nil {
		t.Fatalf("DeleteConnection failed: %v", err)
	}

	// The connection row must be marked, out of monitoring and out of
	// its cluster.
	if !connectionMarkedDeleted(t, pool, connID) {
		t.Fatalf("expected connection %d to be marked deleted", connID)
	}
	var monitored, enabled bool
	var cluster *int
	if err := pool.QueryRow(ctx,
		`SELECT is_monitored, enabled, cluster_id FROM connections WHERE id = $1`, connID,
	).Scan(&monitored, &enabled, &cluster); err != nil {
		t.Fatalf("reading marked connection failed: %v", err)
	}
	if monitored || enabled || cluster != nil {
		t.Fatalf("marked connection: is_monitored=%v enabled=%v cluster_id=%v, want false/false/nil",
			monitored, enabled, cluster)
	}

	// A second delete of the same id answers as for a missing row.
	if err := ds.DeleteConnection(ctx, connID); !errors.Is(err, ErrConnectionNotFound) {
		t.Fatalf("repeat DeleteConnection error = %v, want ErrConnectionNotFound", err)
	}

	// The auto-detected cluster must now be gone.
	if clusterRowExists(t, pool, clusterID) {
		t.Fatalf("expected cluster %d to be deleted after losing its last connection", clusterID)
	}

	// Dropdown must no longer return the now-empty cluster.
	summaries, err = ds.ListClustersForAutocomplete(ctx)
	if err != nil {
		t.Fatalf("ListClustersForAutocomplete (after delete) failed: %v", err)
	}
	if containsClusterID(summaries, clusterID) {
		t.Fatalf("dropdown still returns empty auto-detected cluster %d (issue #238)", clusterID)
	}
}

// TestDeleteConnection_AutoClusterStillHasMembers verifies that
// deleting one of several connections in an auto-detected cluster
// leaves the cluster active. Only the last departure should delete
// it.
func TestDeleteConnection_AutoClusterStillHasMembers(t *testing.T) {
	ds, pool, cleanup := newClusterDismissTestDatastore(t)
	defer cleanup()

	ctx := context.Background()
	groupID := insertClusterDismissTestGroup(t, pool)
	autoKey := "binary:issue238-multi"
	clusterID := insertConnectionDeleteTestCluster(
		t, pool, "auto-cluster-2", &autoKey, groupID,
	)
	connA := insertConnectionDeleteTestConnection(t, pool, "conn-a", &clusterID)
	_ = insertConnectionDeleteTestConnection(t, pool, "conn-b", &clusterID)

	if err := ds.DeleteConnection(ctx, connA); err != nil {
		t.Fatalf("DeleteConnection failed: %v", err)
	}

	// Cluster must remain visible because another connection still
	// references it.
	if readClusterDismissed(t, pool, clusterID) {
		t.Fatalf("cluster %d was dismissed despite still having one connection", clusterID)
	}
	summaries, err := ds.ListClustersForAutocomplete(ctx)
	if err != nil {
		t.Fatalf("ListClustersForAutocomplete failed: %v", err)
	}
	if !containsClusterID(summaries, clusterID) {
		t.Fatalf("dropdown unexpectedly hid still-occupied cluster %d", clusterID)
	}
}

// TestDeleteConnection_LastInUserClusterPreserved verifies that the
// delete path is reserved for auto-detected clusters. Deleting the
// last connection in a user-created cluster (auto_cluster_key IS
// NULL) must NOT change the cluster's dismissed flag; the user
// owns those rows and removes them explicitly via DeleteCluster.
func TestDeleteConnection_LastInUserClusterPreserved(t *testing.T) {
	ds, pool, cleanup := newClusterDismissTestDatastore(t)
	defer cleanup()

	ctx := context.Background()
	groupID := insertClusterDismissTestGroup(t, pool)
	clusterID := insertConnectionDeleteTestCluster(
		t, pool, "user-cluster", nil, groupID,
	)
	connID := insertConnectionDeleteTestConnection(
		t, pool, "user-conn", &clusterID,
	)

	if err := ds.DeleteConnection(ctx, connID); err != nil {
		t.Fatalf("DeleteConnection failed: %v", err)
	}

	if !clusterRowExists(t, pool, clusterID) {
		t.Fatalf("user-created cluster %d should not be deleted", clusterID)
	}
	if readClusterDismissed(t, pool, clusterID) {
		t.Fatalf("user-created cluster %d should not be auto-dismissed", clusterID)
	}
	summaries, err := ds.ListClustersForAutocomplete(ctx)
	if err != nil {
		t.Fatalf("ListClustersForAutocomplete failed: %v", err)
	}
	if !containsClusterID(summaries, clusterID) {
		t.Fatalf("dropdown unexpectedly hid empty user-created cluster %d", clusterID)
	}
}

// TestDeleteConnection_LastInDismissedAutoClusterKept verifies that
// a cluster the user dismissed keeps its row when its last member is
// deleted, because that row is what stops auto-detection recreating
// it.
func TestDeleteConnection_LastInDismissedAutoClusterKept(t *testing.T) {
	ds, pool, cleanup := newClusterDismissTestDatastore(t)
	defer cleanup()

	ctx := context.Background()
	groupID := insertClusterDismissTestGroup(t, pool)
	autoKey := "spock:issue963-dismissed"
	clusterID := insertConnectionDeleteTestCluster(
		t, pool, "dismissed-cluster", &autoKey, groupID,
	)
	if _, err := pool.Exec(ctx,
		`UPDATE clusters SET dismissed = TRUE WHERE id = $1`, clusterID,
	); err != nil {
		t.Fatalf("failed to dismiss cluster: %v", err)
	}
	connID := insertConnectionDeleteTestConnection(
		t, pool, "dismissed-conn", &clusterID,
	)

	if err := ds.DeleteConnection(ctx, connID); err != nil {
		t.Fatalf("DeleteConnection failed: %v", err)
	}

	if !clusterRowExists(t, pool, clusterID) {
		t.Fatalf("dismissed cluster %d was deleted", clusterID)
	}
	if !readClusterDismissed(t, pool, clusterID) {
		t.Fatalf("dismissed cluster %d lost its dismissed flag", clusterID)
	}
}

// TestDeleteConnection_NullClusterID verifies that deleting a
// connection with no parent cluster (cluster_id IS NULL) succeeds
// and leaves every clusters row untouched.
func TestDeleteConnection_NullClusterID(t *testing.T) {
	ds, pool, cleanup := newClusterDismissTestDatastore(t)
	defer cleanup()

	ctx := context.Background()
	groupID := insertClusterDismissTestGroup(t, pool)
	autoKey := "binary:bystander"
	bystander := insertConnectionDeleteTestCluster(
		t, pool, "bystander", &autoKey, groupID,
	)

	// Connection has no parent cluster.
	connID := insertConnectionDeleteTestConnection(t, pool, "orphan", nil)

	if err := ds.DeleteConnection(ctx, connID); err != nil {
		t.Fatalf("DeleteConnection failed: %v", err)
	}

	// The unrelated cluster must remain untouched.
	if !clusterRowExists(t, pool, bystander) {
		t.Fatalf("unrelated cluster %d was deleted by NULL-clusterID delete", bystander)
	}
	if readClusterDismissed(t, pool, bystander) {
		t.Fatalf("unrelated cluster %d was dismissed by NULL-clusterID delete", bystander)
	}
}

// TestDeleteConnection_NotFoundReturnsError verifies that deleting
// an id that does not exist returns ErrConnectionNotFound and does
// not perturb any cluster rows.
func TestDeleteConnection_NotFoundReturnsError(t *testing.T) {
	ds, pool, cleanup := newClusterDismissTestDatastore(t)
	defer cleanup()

	ctx := context.Background()
	groupID := insertClusterDismissTestGroup(t, pool)
	autoKey := "spock:not-found"
	clusterID := insertConnectionDeleteTestCluster(
		t, pool, "bystander", &autoKey, groupID,
	)

	err := ds.DeleteConnection(ctx, 999999)
	if !errors.Is(err, ErrConnectionNotFound) {
		t.Fatalf("DeleteConnection(999999) error = %v, want ErrConnectionNotFound", err)
	}

	// Cluster row must remain visible.
	if readClusterDismissed(t, pool, clusterID) {
		t.Fatalf("cluster %d was dismissed by a no-op delete", clusterID)
	}
}

// TestDeleteConnection_CanceledContext exercises the non-ErrNoRows
// error branch of the combined UPDATE ... RETURNING that marks the row. A context that
// is canceled before the call enters DeleteConnection causes the
// QueryRow scan to fail with a wrapped context.Canceled, not with
// pgx.ErrNoRows, so the function must surface a wrapped delete
// error rather than ErrConnectionNotFound.
func TestDeleteConnection_CanceledContext(t *testing.T) {
	ds, pool, cleanup := newClusterDismissTestDatastore(t)
	defer cleanup()

	groupID := insertClusterDismissTestGroup(t, pool)
	autoKey := "binary:cancel-lookup"
	clusterID := insertConnectionDeleteTestCluster(
		t, pool, "cancel-target", &autoKey, groupID,
	)
	connID := insertConnectionDeleteTestConnection(
		t, pool, "cancel-conn", &clusterID,
	)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := ds.DeleteConnection(ctx, connID)
	if err == nil {
		t.Fatal("DeleteConnection with canceled context returned nil error")
	}
	if errors.Is(err, ErrConnectionNotFound) {
		t.Fatalf("DeleteConnection with canceled context returned ErrConnectionNotFound; "+
			"expected wrapped context error, got %v", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("DeleteConnection error = %v, expected wrapped context.Canceled", err)
	}

	// Side effects must be confined to the transaction; the
	// connection row and cluster should be untouched.
	if connectionMarkedDeleted(t, pool, connID) {
		t.Fatalf("expected connection %d to stay unmarked after a canceled delete", connID)
	}
	if readClusterDismissed(t, pool, clusterID) {
		t.Fatalf("cluster %d was dismissed despite canceled delete", clusterID)
	}
}

// TestDeleteConnection_ClosedPoolReturnsError exercises the Begin
// failure branch. A pool whose underlying connections have been
// closed cannot start a new transaction, so DeleteConnection must
// return a wrapped "failed to begin" error rather than silently
// succeeding.
func TestDeleteConnection_ClosedPoolReturnsError(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping closed-pool test in -short mode")
	}
	_, pool, cleanup := newClusterDismissTestDatastore(t)
	defer cleanup()

	// Build a second pool we can close without disturbing the
	// shared teardown pool above. The cluster_dismiss schema is
	// already in place from newClusterDismissTestDatastore.
	connStr := pool.Config().ConnString()
	scratchPool, err := pgxpool.New(context.Background(), connStr)
	if err != nil {
		t.Fatalf("scratch pool creation failed: %v", err)
	}
	scratch := NewTestDatastore(scratchPool)
	scratchPool.Close()

	err = scratch.DeleteConnection(context.Background(), 1)
	if err == nil {
		t.Fatal("DeleteConnection against closed pool returned nil error")
	}
	if errors.Is(err, ErrConnectionNotFound) {
		t.Fatalf("DeleteConnection against closed pool returned ErrConnectionNotFound; "+
			"expected a Begin-failure wrap, got %v", err)
	}
}

// TestDeleteConnection_DeleteStepFails exercises the non-ErrNoRows
// error branch of the combined UPDATE ... RETURNING that marks the row. We install a
// BEFORE UPDATE trigger that unconditionally raises an exception so
// the QueryRow scan fails with a SQL error (not pgx.ErrNoRows), and
// DeleteConnection must surface a wrapped delete error.
func TestDeleteConnection_DeleteStepFails(t *testing.T) {
	ds, pool, cleanup := newClusterDismissTestDatastore(t)
	defer cleanup()

	ctx := context.Background()
	_ = insertClusterDismissTestGroup(t, pool)
	connID := insertConnectionDeleteTestConnection(t, pool, "trigger-target", nil)

	if _, err := pool.Exec(ctx, `
        CREATE OR REPLACE FUNCTION block_connection_delete()
        RETURNS trigger LANGUAGE plpgsql AS $$
        BEGIN
            RAISE EXCEPTION 'connection delete blocked by test trigger';
        END;
        $$;
        DROP TRIGGER IF EXISTS block_conn_delete ON connections;
        CREATE TRIGGER block_conn_delete
        BEFORE UPDATE ON connections
        FOR EACH ROW EXECUTE FUNCTION block_connection_delete();
    `); err != nil {
		t.Fatalf("failed to install delete-blocking trigger: %v", err)
	}

	err := ds.DeleteConnection(ctx, connID)
	if err == nil {
		t.Fatal("DeleteConnection returned nil error despite blocking trigger")
	}
	if errors.Is(err, ErrConnectionNotFound) {
		t.Fatalf("DeleteConnection returned ErrConnectionNotFound; "+
			"expected delete-failure wrap, got %v", err)
	}

	// The transaction must roll back; the row should stay unmarked.
	if connectionMarkedDeleted(t, pool, connID) {
		t.Fatal("expected connection to stay unmarked after a trigger-failed delete")
	}
}

// TestDeleteConnection_StatementFails exercises the error branches
// after the transaction has started. Each case breaks one statement
// DeleteConnection runs against an auto-detected cluster's only
// member; the error must carry that statement's wrap, and the rollback
// must leave the connection unmarked.
func TestDeleteConnection_StatementFails(t *testing.T) {
	cases := []struct {
		name  string
		setup string
		want  string
	}{
		{
			name:  "read cluster",
			setup: `ALTER TABLE connections DROP COLUMN cluster_id`,
			want:  "failed to read connection cluster",
		},
		{
			name:  "lock cluster",
			setup: `ALTER TABLE clusters DROP COLUMN dismissed`,
			want:  "failed to lock auto-detected cluster",
		},
		{
			name: "delete cluster",
			setup: `
                CREATE FUNCTION block_cluster_delete()
                RETURNS trigger LANGUAGE plpgsql AS $$
                BEGIN
                    RAISE EXCEPTION 'cluster delete blocked by test trigger';
                END;
                $$;
                CREATE TRIGGER block_cluster_delete
                BEFORE DELETE ON clusters
                FOR EACH ROW EXECUTE FUNCTION block_cluster_delete();
            `,
			want: "failed to delete empty auto-detected cluster",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ds, pool, cleanup := newClusterDismissTestDatastore(t)
			defer cleanup()
			defer func() {
				if _, err := pool.Exec(context.Background(),
					`DROP FUNCTION IF EXISTS block_cluster_delete() CASCADE`,
				); err != nil {
					t.Logf("trigger teardown failed: %v", err)
				}
			}()

			ctx := context.Background()
			groupID := insertClusterDismissTestGroup(t, pool)
			autoKey := "binary:statement-fails"
			clusterID := insertConnectionDeleteTestCluster(
				t, pool, "doomed-cluster", &autoKey, groupID,
			)
			connID := insertConnectionDeleteTestConnection(
				t, pool, "doomed-conn", &clusterID,
			)
			if _, err := pool.Exec(ctx, tc.setup); err != nil {
				t.Fatalf("setup failed: %v", err)
			}

			err := ds.DeleteConnection(ctx, connID)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("DeleteConnection error = %v, want %q", err, tc.want)
			}
			if connectionMarkedDeleted(t, pool, connID) {
				t.Fatal("expected connection to stay unmarked after a rolled-back delete")
			}
		})
	}
}

// waitForBlockedBy polls until a backend running a statement on the
// clusters table is blocked by the backend holderPID, failing the test
// if done delivers first (the operation finished without blocking) or
// the wait passes ten seconds. Matching on the holder's PID keeps an
// unrelated session from satisfying the wait.
func waitForBlockedBy(t *testing.T, pool *pgxpool.Pool, holderPID uint32, done <-chan error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		var blocked bool
		if err := pool.QueryRow(ctx, `
            SELECT EXISTS (
                SELECT 1 FROM pg_stat_activity
                WHERE datname = current_database()
                  AND query LIKE '%clusters%'
                  AND $1 = ANY(pg_blocking_pids(pid))
            )
        `, int32(holderPID)).Scan(&blocked); err != nil {
			t.Fatalf("waiting for the operation to block: %v", err)
		}
		if blocked {
			return
		}
		select {
		case err := <-done:
			t.Fatalf("operation finished (err = %v) before it was seen blocking", err)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// TestDeleteConnection_ConcurrentAssignmentKeepsCluster covers the
// race in which another transaction adds a connection to an
// auto-detected cluster whilst DeleteConnection removes the cluster's
// last member. The delete must wait for that transaction and then
// keep the cluster, rather than deleting it on a stale emptiness
// check and letting ON DELETE SET NULL undo the assignment.
func TestDeleteConnection_ConcurrentAssignmentKeepsCluster(t *testing.T) {
	ds, pool, cleanup := newClusterDismissTestDatastore(t)
	defer cleanup()

	ctx := context.Background()
	groupID := insertClusterDismissTestGroup(t, pool)
	autoKey := "binary:concurrent-assign"
	clusterID := insertConnectionDeleteTestCluster(
		t, pool, "contested-cluster", &autoKey, groupID,
	)
	leaverID := insertConnectionDeleteTestConnection(
		t, pool, "leaver", &clusterID,
	)
	newcomerID := insertConnectionDeleteTestConnection(
		t, pool, "newcomer", nil,
	)

	// Assign the newcomer in a transaction left open, so its foreign
	// key check holds a lock on the cluster row.
	assignTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin assignment transaction: %v", err)
	}
	defer assignTx.Rollback(ctx) //nolint:errcheck // no-op after commit
	if _, err := assignTx.Exec(ctx,
		`UPDATE connections SET cluster_id = $1 WHERE id = $2`,
		clusterID, newcomerID,
	); err != nil {
		t.Fatalf("assign newcomer: %v", err)
	}

	deleteDone := make(chan error, 1)
	go func() {
		deleteDone <- ds.DeleteConnection(context.Background(), leaverID)
	}()

	// Wait until the delete is blocked on the cluster row lock.
	waitForBlockedBy(t, pool, assignTx.Conn().PgConn().PID(), deleteDone)

	if err := assignTx.Commit(ctx); err != nil {
		t.Fatalf("commit assignment transaction: %v", err)
	}
	if err := <-deleteDone; err != nil {
		t.Fatalf("DeleteConnection failed: %v", err)
	}

	if !clusterRowExists(t, pool, clusterID) {
		t.Fatalf("cluster %d was deleted although a connection joined it", clusterID)
	}
	var newcomerCluster *int
	if err := pool.QueryRow(ctx,
		`SELECT cluster_id FROM connections WHERE id = $1`, newcomerID,
	).Scan(&newcomerCluster); err != nil {
		t.Fatalf("read newcomer cluster_id: %v", err)
	}
	if newcomerCluster == nil || *newcomerCluster != clusterID {
		t.Fatalf("newcomer cluster_id = %v, want %d", newcomerCluster, clusterID)
	}
}

// TestDeleteConnection_ConnectionChangedBeforeLock covers another
// transaction changing the connection after DeleteConnection read its
// cluster but before it locked it. A connection moved to another
// cluster makes the delete start again, or on its last attempt lock the
// new cluster late, and either way deletes that cluster once empty,
// leaving the cluster it left alone; a connection deleted meanwhile
// answers as missing.
func TestDeleteConnection_ConnectionChangedBeforeLock(t *testing.T) {
	cases := []struct {
		name    string
		change  string
		wantErr error
		// attempts overrides deleteConnectionAttempts when non-zero.
		attempts int
		// wantOld and wantNew say whether each cluster row survives.
		wantOld, wantNew bool
	}{
		{
			name:    "moved to another cluster",
			change:  `UPDATE connections SET cluster_id = $2 WHERE id = $1`,
			wantOld: true,
			wantNew: false,
		},
		{
			name:     "moved to another cluster on the last attempt",
			change:   `UPDATE connections SET cluster_id = $2 WHERE id = $1`,
			attempts: 1,
			wantOld:  true,
			wantNew:  false,
		},
		{
			name: "deleted concurrently",
			change: `UPDATE connections SET deleted_at = CURRENT_TIMESTAMP
                     WHERE id = $1 AND $2::int IS NOT NULL`,
			wantErr: ErrConnectionNotFound,
			wantOld: true,
			wantNew: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.attempts != 0 {
				saved := deleteConnectionAttempts
				deleteConnectionAttempts = tc.attempts
				defer func() { deleteConnectionAttempts = saved }()
			}
			ds, pool, cleanup := newClusterDismissTestDatastore(t)
			defer cleanup()

			ctx := context.Background()
			groupID := insertClusterDismissTestGroup(t, pool)
			oldKey := "binary:changed-from"
			newKey := "binary:changed-to"
			oldClusterID := insertConnectionDeleteTestCluster(
				t, pool, "changed-from", &oldKey, groupID,
			)
			newClusterID := insertConnectionDeleteTestCluster(
				t, pool, "changed-to", &newKey, groupID,
			)
			connID := insertConnectionDeleteTestConnection(
				t, pool, "changer", &oldClusterID,
			)

			// Hold the old cluster's row so the delete stops after
			// reading the connection's cluster and before marking it.
			holdTx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin lock-holding transaction: %v", err)
			}
			defer holdTx.Rollback(ctx) //nolint:errcheck // no-op after commit
			if _, err := holdTx.Exec(ctx,
				`SELECT 1 FROM clusters WHERE id = $1 FOR UPDATE`, oldClusterID,
			); err != nil {
				t.Fatalf("lock old cluster: %v", err)
			}

			deleteDone := make(chan error, 1)
			go func() {
				deleteDone <- ds.DeleteConnection(context.Background(), connID)
			}()
			waitForBlockedBy(t, pool, holdTx.Conn().PgConn().PID(), deleteDone)

			if _, err := pool.Exec(ctx, tc.change, connID, newClusterID); err != nil {
				t.Fatalf("change connection: %v", err)
			}
			if err := holdTx.Commit(ctx); err != nil {
				t.Fatalf("release old cluster: %v", err)
			}
			if err := <-deleteDone; !errors.Is(err, tc.wantErr) {
				t.Fatalf("DeleteConnection error = %v, want %v", err, tc.wantErr)
			}

			if got := clusterRowExists(t, pool, oldClusterID); got != tc.wantOld {
				t.Fatalf("old cluster exists = %v, want %v", got, tc.wantOld)
			}
			if got := clusterRowExists(t, pool, newClusterID); got != tc.wantNew {
				t.Fatalf("new cluster exists = %v, want %v", got, tc.wantNew)
			}
		})
	}
}

// TestDeleteConnection_OverridesPoolStatementTimeout is the regression
// test for issue #480. The pool's statement_timeout is set far below
// the time the DELETE takes (a BEFORE UPDATE trigger stands in for a
// cascade through a long metrics history), and a control query proves
// that the pool timeout is live. The delete must still succeed, the
// trigger must observe ConnectionDeleteTimeout as the effective
// setting, and the override must not leak into the pool connection
// once the transaction ends.
func TestDeleteConnection_OverridesPoolStatementTimeout(t *testing.T) {
	_, setupPool, cleanup := newClusterDismissTestDatastore(t)
	defer cleanup()

	ctx := context.Background()
	if _, err := setupPool.Exec(ctx, `
        CREATE TABLE IF NOT EXISTS delete_timeout_probe (setting TEXT);
        CREATE OR REPLACE FUNCTION slow_connection_delete()
        RETURNS trigger LANGUAGE plpgsql AS $$
        BEGIN
            INSERT INTO delete_timeout_probe
            VALUES (current_setting('statement_timeout'));
            PERFORM pg_sleep(0.5);
            RETURN NEW;
        END;
        $$;
        DROP TRIGGER IF EXISTS slow_conn_delete ON connections;
        CREATE TRIGGER slow_conn_delete
        BEFORE UPDATE ON connections
        FOR EACH ROW EXECUTE FUNCTION slow_connection_delete();
    `); err != nil {
		t.Fatalf("failed to install slow delete trigger: %v", err)
	}
	defer func() {
		if _, err := setupPool.Exec(context.Background(), `
            DROP TABLE IF EXISTS delete_timeout_probe;
            DROP TRIGGER IF EXISTS slow_conn_delete ON connections;
            DROP FUNCTION IF EXISTS slow_connection_delete();
        `); err != nil {
			t.Logf("slow delete trigger teardown failed: %v", err)
		}
	}()

	connID := insertConnectionDeleteTestConnection(t, setupPool, "slow-delete", nil)

	// A single-connection pool built the production way, so the
	// connection that runs the delete is the one checked afterwards.
	cfg := testDatastoreConfig(t)
	cfg.StatementTimeout = "200ms"
	cfg.PoolMaxConns = 1
	ds, err := NewDatastore(cfg, "test-secret")
	if err != nil {
		t.Skipf("Could not connect to test database: %v", err)
	}
	defer ds.Close()

	// Control: the pool timeout cancels anything slower than 200ms.
	_, err = ds.GetPool().Exec(ctx, "SELECT pg_sleep(0.5)")
	if err == nil || !strings.Contains(err.Error(), "statement timeout") {
		t.Fatalf("control pg_sleep(0.5) error = %v, want a statement timeout", err)
	}

	if err := ds.DeleteConnection(ctx, connID); err != nil {
		t.Fatalf("DeleteConnection under a 200ms pool timeout failed: %v", err)
	}

	if !connectionMarkedDeleted(t, setupPool, connID) {
		t.Fatalf("expected connection %d to be marked deleted", connID)
	}

	// Let Postgres render the expected value, so the comparison does
	// not depend on how SHOW formats a millisecond count.
	var observed, want string
	if err := setupPool.QueryRow(ctx,
		`SELECT setting FROM delete_timeout_probe`,
	).Scan(&observed); err != nil {
		t.Fatalf("reading observed statement_timeout failed: %v", err)
	}
	if err := setupPool.QueryRow(ctx,
		`SELECT set_config('statement_timeout', $1, true)`,
		strconv.FormatInt(ConnectionDeleteTimeout.Milliseconds(), 10),
	).Scan(&want); err != nil {
		t.Fatalf("formatting expected statement_timeout failed: %v", err)
	}
	if observed != want {
		t.Fatalf("statement_timeout inside the delete = %q, want %q", observed, want)
	}

	if got := showStatementTimeout(t, ds); got != "200ms" {
		t.Fatalf("statement_timeout after the delete = %q, want the pool's \"200ms\"", got)
	}
}

// TestDeleteConnection_CommitFails covers the commit error path. A
// deferred constraint trigger only fires at COMMIT, so every statement
// inside the transaction succeeds and the failure surfaces from Commit.
func TestDeleteConnection_CommitFails(t *testing.T) {
	ds, pool, cleanup := newClusterDismissTestDatastore(t)
	defer cleanup()

	ctx := context.Background()
	_ = insertClusterDismissTestGroup(t, pool)
	connID := insertConnectionDeleteTestConnection(t, pool, "commit-target", nil)

	if _, err := pool.Exec(ctx, `
        CREATE OR REPLACE FUNCTION block_connection_commit()
        RETURNS trigger LANGUAGE plpgsql AS $$
        BEGIN
            RAISE EXCEPTION 'connection delete commit blocked by test trigger';
        END;
        $$;
        DROP TRIGGER IF EXISTS block_conn_commit ON connections;
        CREATE CONSTRAINT TRIGGER block_conn_commit
        AFTER UPDATE ON connections
        DEFERRABLE INITIALLY DEFERRED
        FOR EACH ROW EXECUTE FUNCTION block_connection_commit();
    `); err != nil {
		t.Fatalf("failed to install commit-blocking trigger: %v", err)
	}
	defer func() {
		_, _ = pool.Exec(context.Background(),
			`DROP FUNCTION IF EXISTS block_connection_commit() CASCADE`)
	}()

	err := ds.DeleteConnection(ctx, connID)
	if err == nil || !strings.Contains(err.Error(), "failed to commit") {
		t.Fatalf("DeleteConnection error = %v, want a commit failure", err)
	}

	if connectionMarkedDeleted(t, pool, connID) {
		t.Fatal("expected connection to stay unmarked after a failed commit")
	}
}

// TestDeleteConnection_DoesNotBlockDatastoreReaders locks in that
// DeleteConnection does not take d.mu. A BEFORE UPDATE trigger holds the
// delete inside Postgres for several seconds, standing in for a long
// cascade through metrics.*; once that delete is visibly sleeping in
// pg_stat_activity, GetConnection (which takes d.mu.RLock) must return
// for a different row whilst the delete is still running. Were
// DeleteConnection to hold d.mu.Lock for the length of its transaction,
// the reader would wait out the whole sleep.
func TestDeleteConnection_DoesNotBlockDatastoreReaders(t *testing.T) {
	ds, pool, cleanup := newConnUpdatePasswordTestDatastore(t)
	defer cleanup()

	// deleteSleep must match the pg_sleep(4) in the trigger below.
	const deleteSleep = 4 * time.Second
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
        CREATE OR REPLACE FUNCTION slow_connection_delete_mu()
        RETURNS trigger LANGUAGE plpgsql AS $$
        BEGIN
            PERFORM pg_sleep(4);
            RETURN NEW;
        END;
        $$;
        DROP TRIGGER IF EXISTS slow_conn_delete_mu ON connections;
        CREATE TRIGGER slow_conn_delete_mu
        BEFORE UPDATE ON connections
        FOR EACH ROW EXECUTE FUNCTION slow_connection_delete_mu();
    `); err != nil {
		t.Fatalf("failed to install slow delete trigger: %v", err)
	}
	defer func() {
		if _, err := pool.Exec(context.Background(),
			`DROP FUNCTION IF EXISTS slow_connection_delete_mu() CASCADE`,
		); err != nil {
			t.Logf("slow delete trigger teardown failed: %v", err)
		}
	}()

	var victimID, bystanderID int
	if err := pool.QueryRow(ctx,
		`INSERT INTO connections (name) VALUES ('mu-victim') RETURNING id`,
	).Scan(&victimID); err != nil {
		t.Fatalf("insert victim connection: %v", err)
	}
	if err := pool.QueryRow(ctx,
		`INSERT INTO connections (name) VALUES ('mu-bystander') RETURNING id`,
	).Scan(&bystanderID); err != nil {
		t.Fatalf("insert bystander connection: %v", err)
	}

	deleteDone := make(chan error, 1)
	go func() {
		deleteDone <- ds.DeleteConnection(context.Background(), victimID)
	}()

	// Wait until the delete's backend is inside the trigger's sleep, so
	// the reader below is known to overlap the running delete.
	waitCtx, cancelWait := context.WithTimeout(ctx, 10*time.Second)
	defer cancelWait()
	for {
		var sleeping bool
		if err := pool.QueryRow(waitCtx, `
            SELECT EXISTS (
                SELECT 1 FROM pg_stat_activity
                WHERE datname = current_database()
                  AND wait_event = 'PgSleep'
                  AND query LIKE '%UPDATE connections c%'
            )
        `).Scan(&sleeping); err != nil {
			t.Fatalf("waiting for the delete to start sleeping: %v", err)
		}
		if sleeping {
			break
		}
		select {
		case err := <-deleteDone:
			t.Fatalf("DeleteConnection finished (err = %v) before it was seen sleeping", err)
		case <-time.After(20 * time.Millisecond):
		}
	}

	readCtx, cancelRead := context.WithTimeout(ctx, 2*deleteSleep)
	defer cancelRead()
	start := time.Now()
	conn, err := ds.GetConnection(readCtx, bystanderID)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("GetConnection during a running delete failed: %v", err)
	}
	if conn.Name != "mu-bystander" {
		t.Fatalf("GetConnection returned %q, want %q", conn.Name, "mu-bystander")
	}

	select {
	case err := <-deleteDone:
		t.Fatalf("GetConnection waited %v, until DeleteConnection had finished "+
			"(err = %v); the delete must not hold d.mu", elapsed, err)
	default:
	}
	if elapsed > deleteSleep/2 {
		t.Fatalf("GetConnection took %v during a %v delete; the delete must not hold d.mu",
			elapsed, deleteSleep)
	}

	if err := <-deleteDone; err != nil {
		t.Fatalf("DeleteConnection failed: %v", err)
	}
}

// TestDeleteEmptyAutoDetectedCluster_LockFails covers the lock failing
// when the helper is the first to lock the cluster, as the topology
// refresh's call is.
func TestDeleteEmptyAutoDetectedCluster_LockFails(t *testing.T) {
	_, pool, cleanup := newClusterDismissTestDatastore(t)
	defer cleanup()

	ctx := context.Background()
	if _, err := pool.Exec(ctx, `ALTER TABLE clusters DROP COLUMN dismissed`); err != nil {
		t.Fatalf("drop column: %v", err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // test cleanup

	removed, err := deleteEmptyAutoDetectedCluster(ctx, tx, 1, nil)
	if err == nil || !strings.Contains(err.Error(), "failed to lock auto-detected cluster") {
		t.Fatalf("err = %v, want a lock failure", err)
	}
	if removed {
		t.Error("removed = true on failure")
	}
}
