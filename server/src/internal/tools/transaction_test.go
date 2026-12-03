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
	"testing"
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
