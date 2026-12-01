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
	"slices"
	"testing"

	"github.com/pgedge/ai-workbench/server/internal/config"
	"github.com/pgedge/ai-workbench/server/internal/mcp"
)

// TestProviderListsToolsInStableOrder covers the provider's full tool
// set on both listing paths: List feeds MCP tools/list, and
// ListForContext feeds the web client, which sends the list to the LLM.
func TestProviderListsToolsInStableOrder(t *testing.T) {
	provider := newExecuteProvider(t, &config.Config{})

	tests := []struct {
		name string
		list func() []mcp.Tool
	}{
		{name: "List", list: provider.List},
		{name: "ListForContext superuser", list: func() []mcp.Tool {
			return provider.ListForContext(superuserContext())
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			first := toolNameList(tt.list())
			if len(first) < 2 {
				t.Fatalf("expected at least two tools to order, got %v", first)
			}
			if !slices.IsSorted(first) {
				t.Fatalf("tools not sorted by name: %v", first)
			}
			for i := 0; i < 20; i++ {
				if got := toolNameList(tt.list()); !slices.Equal(got, first) {
					t.Fatalf("call %d: order changed: %v, first call %v", i, got, first)
				}
			}
		})
	}
}

func toolNameList(tools []mcp.Tool) []string {
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	return names
}
