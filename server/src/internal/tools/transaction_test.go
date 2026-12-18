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
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pgedge/ai-workbench/server/internal/database"
)

// ---------------------------------------------------------------------------
// ManagedTx tests
// ---------------------------------------------------------------------------

func TestReadOnlyTxTypeAlias(t *testing.T) {
	// Verify ReadOnlyTx is an alias for ManagedTx
	var rot *ReadOnlyTx
	var mt *ManagedTx

	// This should compile successfully since they are aliases
	rot = mt
	mt = rot

	// Avoid unused variable warning
	_ = rot
	_ = mt
}

func TestBeginTxErrorText(t *testing.T) {
	t.Parallel()
	connectErr := fmt.Errorf("pool: %w", &pgconn.ConnectError{Config: &pgconn.Config{}})
	if got := beginTxErrorText(connectErr); got != database.FailedConnectText {
		t.Errorf("connect error: got %q, want %q", got, database.FailedConnectText)
	}
	other := errors.New("dial tcp 192.0.2.1:5432: i/o timeout")
	if got := beginTxErrorText(other); got != "Failed to begin transaction" {
		t.Errorf("other error: got %q, want the fixed text", got)
	}
}
