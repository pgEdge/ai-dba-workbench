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
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgedge/ai-workbench/pkg/sqlmarker"
	"github.com/pgedge/ai-workbench/server/internal/database"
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
		// Begin can dial a new connection, so its error may describe the
		// host the pool reached; safeToolQueryError keeps that out of the
		// response.
		resp, _ := mcp.NewToolError(safeToolQueryError("Failed to begin transaction: ", err)) //nolint:errcheck // NewToolError always succeeds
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
		_ = database.EndRollbackOnlyTx(ctx, tx)                                                  //nolint:errcheck // cleanup on setup failure
		resp, _ := mcp.NewToolError(fmt.Sprintf("Failed to set transaction read-only: %v", err)) //nolint:errcheck // NewToolError always succeeds
		return nil, &resp, func() {}
	}

	// Defense-in-depth: limit query execution time
	_, err = tx.Exec(ctx, sqlmarker.Tag("SET LOCAL statement_timeout = '10s'"))
	if err != nil {
		_ = database.EndRollbackOnlyTx(ctx, tx)                                              //nolint:errcheck // cleanup on setup failure
		resp, _ := mcp.NewToolError(fmt.Sprintf("Failed to set statement timeout: %v", err)) //nolint:errcheck // NewToolError always succeeds
		return nil, &resp, func() {}
	}

	return rot, nil, cleanup
}
