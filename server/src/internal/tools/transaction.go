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
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgedge/ai-workbench/pkg/sqlmarker"
	"github.com/pgedge/ai-workbench/server/internal/database"
	"github.com/pgedge/ai-workbench/server/internal/logging"
	"github.com/pgedge/ai-workbench/server/internal/mcp"
)

// ManagedTx wraps the pgx.Tx that BeginReadOnlyTx opens.
type ManagedTx struct {
	Tx pgx.Tx
}

// ReadOnlyTx is a type alias kept for backward compatibility with
// callers that reference the old name.
type ReadOnlyTx = ManagedTx

// BeginReadOnlyTx starts a read-only transaction on the given pool with
// panic recovery and a statement timeout. The caller must defer the
// returned cleanup function, which ends the transaction with a rollback:
// the transaction is never committed, so nothing a statement in it
// manages to create outlives it.
//
// On success the returned ManagedTx has:
//   - A deferred cleanup that rolls back, re-panicking afterwards when
//     it runs during a panic.
//   - SET TRANSACTION READ ONLY already applied.
//   - SET LOCAL statement_timeout = '10s' already applied.
//
// The transaction's own control statements carry sqlmarker.Comment, so
// that the Top Queries panel hides them with the rest of the
// Workbench's traffic (issue #960); see database.BeginRollbackOnlyTx.
//
// When an error occurs during setup, the function returns a non-nil
// errResp containing the MCP error response to return to the caller.
func BeginReadOnlyTx(ctx context.Context, pool *pgxpool.Pool) (rot *ManagedTx, errResp *mcp.ToolResponse, cleanup func()) {
	tx, err := database.BeginRollbackOnlyTx(ctx, pool)
	if err != nil {
		logging.Error("begin_read_only_tx_failed", "error", err.Error())
		resp, _ := mcp.NewToolError(beginTxErrorText(err)) //nolint:errcheck // NewToolError always succeeds
		return nil, &resp, func() {}
	}

	rot = &ManagedTx{Tx: tx}

	cleanup = func() {
		r := recover()
		_ = database.EndRollbackOnlyTx(ctx, tx) //nolint:errcheck // see pkg/rollback
		if r != nil {
			panic(r)
		}
	}

	// Set transaction to read-only
	_, err = tx.Exec(ctx, sqlmarker.Tag("SET TRANSACTION READ ONLY"))
	if err != nil {
		_ = database.EndRollbackOnlyTx(ctx, tx) //nolint:errcheck // cleanup on setup failure
		// The driver's text can echo server detail, so it goes to the
		// log only and the reply is fixed text.
		logging.Error("set_transaction_read_only_failed", "error", err.Error())
		resp, _ := mcp.NewToolError("Failed to set transaction read-only") //nolint:errcheck // NewToolError always succeeds
		return nil, &resp, func() {}
	}

	// Defense-in-depth: limit query execution time
	_, err = tx.Exec(ctx, sqlmarker.Tag("SET LOCAL statement_timeout = '10s'"))
	if err != nil {
		_ = database.EndRollbackOnlyTx(ctx, tx) //nolint:errcheck // cleanup on setup failure
		logging.Error("set_statement_timeout_failed", "error", err.Error())
		resp, _ := mcp.NewToolError("Failed to set statement timeout") //nolint:errcheck // NewToolError always succeeds
		return nil, &resp, func() {}
	}

	return rot, nil, cleanup
}

// beginTxErrorText is the reply when a pool cannot begin a transaction.
// Begin dials a new connection when the pool has no idle one, and a
// failed dial's text tells a refused port from a filtered one, so the
// reply is fixed text in either case (issue #850) and the cause goes to
// the log only.
func beginTxErrorText(err error) string {
	var connectErr *pgconn.ConnectError
	if errors.As(err, &connectErr) {
		return database.FailedConnectText
	}
	return "Failed to begin transaction"
}
