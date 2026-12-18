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

// ctxRecordingResources lists whatever the caller's context selects, so
// a test can see which context resources/list handed to the provider.
type ctxRecordingResources struct {
	byCaller map[string][]Resource
}

func (p *ctxRecordingResources) ListForContext(ctx context.Context) []Resource {
	caller, _ := ctx.Value(listCtxKey{}).(string)
	return p.byCaller[caller]
}

func (p *ctxRecordingResources) Read(_ context.Context, uri string) (ResourceContent, error) {
	return NewResourceSuccess(uri, "text/plain", "content")
}

func TestHandleRequestHTTPResourcesListUsesRequestContext(t *testing.T) {
	server := NewServer(&mockToolProvider{})
	server.SetResourceProvider(&ctxRecordingResources{byCaller: map[string][]Resource{
		"alice": {{URI: "pg://alpha"}, {URI: "pg://bravo"}},
	}})

	tests := []struct {
		name   string
		caller string
		want   []string
	}{
		{"caller with resources", "alice", []string{"pg://alpha", "pg://bravo"}},
		{"caller with none", "bob", []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.WithValue(context.Background(), listCtxKey{}, tt.caller)
			resp := server.handleRequestHTTP(ctx, JSONRPCRequest{
				JSONRPC: "2.0", ID: 1, Method: "resources/list",
			})
			if resp.Error != nil {
				t.Fatalf("unexpected error: %+v", resp.Error)
			}
			result, ok := resp.Result.(ResourcesListResult)
			if !ok {
				t.Fatalf("result type = %T, want ResourcesListResult", resp.Result)
			}
			if result.Resources == nil {
				t.Fatal("resources is nil; an empty list must encode as []")
			}
			got := make([]string, 0, len(result.Resources))
			for _, r := range result.Resources {
				got = append(got, r.URI)
			}
			if strings.Join(got, ",") != strings.Join(tt.want, ",") {
				t.Errorf("resources = %v, want %v", got, tt.want)
			}
		})
	}
}
