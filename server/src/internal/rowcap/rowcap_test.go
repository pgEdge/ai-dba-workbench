/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

package rowcap

import (
	"context"
	"testing"
	"time"
)

func TestAppendLimit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		query string
		n     int
		want  string
	}{
		{"plain", "SELECT 1", 501, "SELECT 1\nLIMIT 501"},
		{"trailing comment", "SELECT 1 -- c", 501, "SELECT 1 -- c\nLIMIT 501"},
		{"terminator", "SELECT 1;", 3, "SELECT 1\nLIMIT 3"},
		{"terminators and whitespace", "SELECT 1 ; ;\n\t", 3, "SELECT 1\nLIMIT 3"},
		{"comment ending in a semicolon", "TABLE t -- x;", 3, "TABLE t -- x\nLIMIT 3"},
		{"block comment", "VALUES (1) /* c */", 3, "VALUES (1) /* c */\nLIMIT 3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := AppendLimit(tt.query, tt.n); got != tt.want {
				t.Errorf("AppendLimit(%q, %d) = %q, want %q", tt.query, tt.n, got, tt.want)
			}
		})
	}
}

func TestTrimTerminator(t *testing.T) {
	t.Parallel()

	if got := TrimTerminator("SELECT 1;\r\n"); got != "SELECT 1" {
		t.Errorf("TrimTerminator = %q, want %q", got, "SELECT 1")
	}
}

// TestStop covers both outcomes: a close that finishes promptly leaves
// the statement's context alone, and one that does not finish is ended
// by canceling it. Neither test waits on the clock: the first never
// fires the timer, and the second blocks until the cancellation arrives.
func TestStop(t *testing.T) {
	t.Run("a prompt close does not cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		closed := false
		Stop(func() { closed = true }, cancel)

		if !closed {
			t.Error("closeResult was not called")
		}
		if ctx.Err() != nil {
			t.Error("the statement was canceled although closing finished")
		}
	})

	t.Run("a slow close is canceled", func(t *testing.T) {
		saved := DrainGrace
		DrainGrace = time.Millisecond
		defer func() { DrainGrace = saved }()

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		// The close blocks until the cancellation ends it, as pgx's
		// does when the socket deadline interrupts the read.
		Stop(func() { <-ctx.Done() }, cancel)

		if ctx.Err() == nil {
			t.Error("the statement was not canceled")
		}
	})
}
