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
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/pgedge/ai-workbench/server/internal/mcp"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// RowProcessor is a function that processes query rows and returns the result data
type RowProcessor func(rows pgx.Rows) (any, error)

// ExecuteResourceQuery executes a SQL query and returns a formatted ResourceContent
// This helper abstracts the common pattern used by all resource implementations:
// - Check if database is ready
// - Get connection pool
// - Execute query
// - Process rows with custom processor
// - Marshal to JSON
// - Return formatted ResourceContent
func ExecuteResourceQuery(ctx context.Context, client *Client, uri string, query string, processor RowProcessor) (mcp.ResourceContent, error) {
	// Check if metadata is loaded
	if !client.IsMetadataLoaded() {
		return mcp.NewResourceError(uri, mcp.DatabaseNotReadyErrorShort)
	}

	// Get connection pool
	pool := client.GetPool()
	if pool == nil {
		return mcp.ResourceContent{}, fmt.Errorf("no connection pool available")
	}

	// Execute query
	rows, err := pool.Query(ctx, query)
	if err != nil {
		return mcp.ResourceContent{}, resourceQueryError(uri, err)
	}
	defer rows.Close()

	// Process rows with custom processor
	data, err := processor(rows)
	if err != nil {
		return mcp.ResourceContent{}, fmt.Errorf("failed to process rows: %w", err)
	}

	// Check for row iteration errors
	if err := rows.Err(); err != nil {
		return mcp.ResourceContent{}, fmt.Errorf("error iterating rows: %w", err)
	}

	// Marshal to JSON
	jsonData, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return mcp.ResourceContent{}, fmt.Errorf("failed to marshal JSON: %w", err)
	}

	// Return formatted resource
	return mcp.NewResourceSuccess(uri, "application/json", string(jsonData))
}

// resourceQueryError builds the error ExecuteResourceQuery returns when the
// query cannot start. The MCP resources/read handler sends the error text
// to the caller, and Query may dial a new connection whose error names
// the dialed address or carries the target's FATAL message, so only a
// PostgreSQL error raised by the statement itself is passed through. Any
// other failure is logged and replaced with errFailedConnectReply.
func resourceQueryError(uri string, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && !IsConnectFailure(err) {
		return fmt.Errorf("failed to query: %w", err)
	}
	fmt.Fprintf(os.Stderr, "ERROR: Query for resource %s failed: %v\n", uri, err)
	return errFailedConnectReply
}

// errFailedConnectReply stands in for a failed connect in a resource
// reply. Its text is FailedConnectText, the reply the MCP tools and
// resources give for any failed connect, and it matches ErrConnectFailed.
var errFailedConnectReply error = failedConnectReply{}

// failedConnectReply is the type of errFailedConnectReply. It carries no
// cause, so nothing from the failure can be unwrapped from the reply.
type failedConnectReply struct{}

func (failedConnectReply) Error() string        { return FailedConnectText }
func (failedConnectReply) Is(target error) bool { return target == ErrConnectFailed }
