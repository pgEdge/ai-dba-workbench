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
	"strings"
	"testing"

	"github.com/pgedge/ai-workbench/server/internal/auth"
	"github.com/pgedge/ai-workbench/server/internal/config"
)

// TestRecallMemoriesTextSearchIntegration covers recall_memories without
// an embedding provider: text search with its query, category and scope
// filters, pinned memories, no results, a missing store and a failed
// search.
func TestRecallMemoriesTextSearchIntegration(t *testing.T) {
	store, pool, cleanup := newMemoryEmbeddingStore(t)
	defer cleanup()

	ctx := context.Background()
	// The pinned memory always returns; the others reach the result only
	// through Search and its query, category and scope filters.
	for _, m := range []struct {
		scope, category, content string
		pinned                   bool
	}{
		{"user", "fact", "Vacuum runs nightly at 02:00.", true},
		{"user", "fact", "Autovacuum is tuned for the orders table.", false},
		{"user", "fact", "Backups run weekly on Sunday.", false},
		{"user", "preference", "Prefer vacuum reports in tables.", false},
		{"system", "fact", "Vacuum freeze runs monthly.", false},
	} {
		if _, err := store.Store(ctx, "recall-user", m.scope, m.category,
			m.content, m.pinned, nil, ""); err != nil {
			t.Fatalf("seed memory %q: %v", m.content, err)
		}
	}
	cfg := &config.Config{}
	call := func(tool Tool, user string, extra map[string]any) (string, bool) {
		args := map[string]any{"query": "vacuum",
			"__context": context.WithValue(ctx, auth.UsernameContextKey, user)}
		for k, v := range extra {
			args[k] = v
		}
		resp, err := tool.Handler(args)
		if err != nil {
			t.Fatalf("handler: %v", err)
		}
		return resp.Content[0].Text, resp.IsError
	}

	t.Run("filters and pinned memory", func(t *testing.T) {
		text, isErr := call(RecallMemoriesTool(store, cfg), "recall-user",
			map[string]any{"category": "fact", "scope": "user", "limit": float64(5)})
		for _, w := range []string{"Category Filter: fact", "Scope Filter: user",
			"Search Mode: text matching", "Total Results: 2", "Pinned:   yes",
			"Autovacuum is tuned for the orders table."} {
			if isErr || !strings.Contains(text, w) {
				t.Errorf("result lacks %q (error %v):\n%s", w, isErr, text)
			}
		}
		for _, w := range []string{"Backups run weekly on Sunday.",
			"Prefer vacuum reports in tables.", "Vacuum freeze runs monthly."} {
			if strings.Contains(text, w) {
				t.Errorf("result includes filtered-out %q:\n%s", w, text)
			}
		}
	})

	t.Run("no memories", func(t *testing.T) {
		// The user scope hides the system memory every user can see.
		text, isErr := call(RecallMemoriesTool(store, cfg), "other-user",
			map[string]any{"scope": "user"})
		if isErr || !strings.Contains(text, "No memories found matching the query.") {
			t.Errorf("want no memories (error %v):\n%s", isErr, text)
		}
	})

	t.Run("no store", func(t *testing.T) {
		text, isErr := call(RecallMemoriesTool(nil, cfg), "recall-user", nil)
		if !isErr || !strings.Contains(text, "not configured") {
			t.Errorf("want a store error (error %v): %s", isErr, text)
		}
	})

	t.Run("search fails", func(t *testing.T) {
		if _, err := pool.Exec(ctx, `DROP TABLE chat_memories`); err != nil {
			t.Fatalf("drop chat_memories: %v", err)
		}
		text, isErr := call(RecallMemoriesTool(store, cfg), "recall-user", nil)
		if !isErr || !strings.Contains(text, "Failed to search memories") {
			t.Errorf("want a search error (error %v): %s", isErr, text)
		}
	})
}
