/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package mcp

import (
	"context"
	"strings"
	"testing"
)

type listCtxKey struct{}

// ctxRecordingProvider lists whatever the caller's context selects, so
// a test can see which context tools/list handed to the provider.
type ctxRecordingProvider struct {
	byCaller map[string][]Tool
}

func (p *ctxRecordingProvider) ListForContext(ctx context.Context) []Tool {
	caller, _ := ctx.Value(listCtxKey{}).(string)
	return p.byCaller[caller]
}

func (p *ctxRecordingProvider) Execute(context.Context, string,
	map[string]any) (ToolResponse, error) {

	return NewToolSuccess("executed")
}

func TestHandleRequestHTTPToolsListUsesRequestContext(t *testing.T) {
	server := NewServer(&ctxRecordingProvider{byCaller: map[string][]Tool{
		"alice": {{Name: "alpha"}, {Name: "bravo"}},
	}})

	tests := []struct {
		name   string
		caller string
		want   []string
	}{
		{"caller with tools", "alice", []string{"alpha", "bravo"}},
		{"caller with none", "bob", []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.WithValue(context.Background(), listCtxKey{}, tt.caller)
			resp := server.handleRequestHTTP(ctx, JSONRPCRequest{
				JSONRPC: "2.0", ID: 1, Method: "tools/list",
			})
			if resp.Error != nil {
				t.Fatalf("unexpected error: %+v", resp.Error)
			}
			result, ok := resp.Result.(ToolsListResult)
			if !ok {
				t.Fatalf("result type = %T, want ToolsListResult", resp.Result)
			}
			if result.Tools == nil {
				t.Fatal("tools is nil; an empty list must encode as []")
			}
			got := make([]string, 0, len(result.Tools))
			for _, tool := range result.Tools {
				got = append(got, tool.Name)
			}
			if strings.Join(got, ",") != strings.Join(tt.want, ",") {
				t.Errorf("tools = %v, want %v", got, tt.want)
			}
		})
	}
}
