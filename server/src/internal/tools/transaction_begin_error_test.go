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
	"net"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgedge/ai-workbench/server/internal/database"
)

// TestBeginReadOnlyTx_DialFailureIsGeneric checks that when Begin has to
// dial and the dial fails, the tool response does not name the address.
func TestBeginReadOnlyTx_DialFailureIsGeneric(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}

	pool, err := pgxpool.New(context.Background(),
		fmt.Sprintf("postgres://nobody@%s/nodb?sslmode=disable&connect_timeout=5", addr))
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(pool.Close)

	rot, errResp, cleanup := BeginReadOnlyTx(context.Background(), pool)
	defer cleanup()
	if rot != nil || errResp == nil {
		t.Fatalf("BeginReadOnlyTx() = %v, %v; want an error response", rot, errResp)
	}
	if len(errResp.Content) == 0 {
		t.Fatal("error response has no content")
	}
	text := errResp.Content[0].Text
	if text != database.FailedConnectText {
		t.Errorf("response = %q, want %q", text, database.FailedConnectText)
	}
	if strings.Contains(text, "127.0.0.1") {
		t.Errorf("response names the dialed address: %q", text)
	}
}
