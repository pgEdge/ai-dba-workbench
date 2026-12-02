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
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sync"

	"github.com/pgedge/ai-workbench/pkg/mcp"
	"github.com/pgedge/ai-workbench/server/internal/auth"
)

// Server-specific constants
const (
	ServerName    = "pgedge-postgres-mcp"
	ServerVersion = "2.0.0-beta1"
)

// ProtocolVersion is re-exported from the shared MCP package
const ProtocolVersion = mcp.ProtocolVersion

// ToolProvider is an interface for listing and executing tools.
// ListForContext takes the same context as Execute so that tools/list
// offers only the tools the caller may run; there is deliberately no
// unfiltered List here.
type ToolProvider interface {
	ListForContext(ctx context.Context) []Tool
	Execute(ctx context.Context, name string, args map[string]any) (ToolResponse, error)
}

// ResourceProvider is an interface for listing and reading resources.
// ListForContext takes the same context as Read so that resources/list
// offers only the resources the caller may read; there is deliberately
// no unfiltered List here.
type ResourceProvider interface {
	ListForContext(ctx context.Context) []Resource
	Read(ctx context.Context, uri string) (ResourceContent, error)
}

// PromptProvider is an interface for listing and executing prompts
type PromptProvider interface {
	List() []Prompt
	Execute(name string, args map[string]string) (PromptResult, error)
}

// Server handles MCP protocol communication
type Server struct {
	tools       ToolProvider
	resources   ResourceProvider
	prompts     PromptProvider
	debug       bool              // Enable debug logging for HTTP mode
	ipExtractor *auth.IPExtractor // Secure IP extraction from requests

	// httpMu guards httpServer so Shutdown and RunHTTP can race safely
	// when a signal arrives during early HTTP startup.
	httpMu       sync.Mutex
	httpServer   *http.Server // Active HTTP server in HTTP mode; nil otherwise
	shuttingDown bool         // Set by Shutdown; stops a later RunHTTP from serving
}

// Shutdown gracefully stops the active HTTP server, if one is running.
// It is safe to call concurrently from a signal handler, and before
// RunHTTP has installed a server, in which case that RunHTTP returns
// nil without serving rather than listening after the shutdown. The
// provided context bounds how long Shutdown will wait for in-flight
// requests to drain before returning. Callers should treat a non-nil error as
// informational; on SIGTERM the server typically exits regardless.
func (s *Server) Shutdown(ctx context.Context) error {
	s.httpMu.Lock()
	s.shuttingDown = true
	srv := s.httpServer
	s.httpMu.Unlock()
	if srv == nil {
		return nil
	}
	return srv.Shutdown(ctx)
}

// setHTTPServer records the active HTTP server so Shutdown can reach
// it, and reports false without recording it once Shutdown has been
// called, so that a signal which arrives before the server is
// published still stops it. Calling with a nil argument clears the
// reference, which RunHTTP does in a defer on its way out.
func (s *Server) setHTTPServer(srv *http.Server) bool {
	s.httpMu.Lock()
	defer s.httpMu.Unlock()
	if srv != nil && s.shuttingDown {
		return false
	}
	s.httpServer = srv
	return true
}

// NewServer creates a new MCP server
func NewServer(tools ToolProvider) *Server {
	return &Server{
		tools: tools,
	}
}

// SetResourceProvider sets the resource provider for the server
func (s *Server) SetResourceProvider(resources ResourceProvider) {
	s.resources = resources
}

// SetPromptProvider sets the prompt provider for the server
func (s *Server) SetPromptProvider(prompts PromptProvider) {
	s.prompts = prompts
}

// Run starts the stdio server loop
func (s *Server) Run() error {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, ScannerInitialBufferSize), ScannerMaxBufferSize)

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}

		var req JSONRPCRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			sendError(nil, -32700, "Parse error", err.Error())
			continue
		}

		s.handleRequest(req)
	}

	if err := scanner.Err(); err != nil {
		return fmt.Errorf("scanner error: %w", err)
	}

	return nil
}

func (s *Server) handleRequest(req JSONRPCRequest) {
	switch req.Method {
	case "initialize":
		s.handleInitialize(req)
	case "notifications/initialized":
		// Client notification - no response needed
	case "tools/list":
		s.handleToolsList(req)
	case "tools/call":
		s.handleToolCall(req)
	case "resources/list":
		s.handleResourcesList(req)
	case "resources/read":
		s.handleResourceRead(req)
	case "prompts/list":
		s.handlePromptsList(req)
	case "prompts/get":
		s.handlePromptsGet(req)
	default:
		if req.ID != nil {
			sendError(req.ID, -32601, "Method not found", nil)
		}
	}
}

func (s *Server) handleInitialize(req JSONRPCRequest) {
	paramsBytes, err := json.Marshal(req.Params)
	if err != nil {
		sendError(req.ID, -32602, "Invalid params", err.Error())
		return
	}
	var params InitializeParams
	if err := json.Unmarshal(paramsBytes, &params); err != nil {
		sendError(req.ID, -32602, "Invalid params", err.Error())
		return
	}

	sendResponse(req.ID, s.initializeResult(params.ProtocolVersion))
}

// initializeResult builds the initialize answer shared by both
// transports, negotiating the protocol version the client requested.
func (s *Server) initializeResult(requestedVersion string) InitializeResult {
	capabilities := map[string]any{
		"tools": map[string]any{},
	}

	// Add resources capability if resource provider is set
	if s.resources != nil {
		capabilities["resources"] = map[string]any{}
	}

	// Add prompts capability if prompt provider is set
	if s.prompts != nil {
		capabilities["prompts"] = map[string]any{}
	}

	return InitializeResult{
		ProtocolVersion: mcp.NegotiateProtocolVersion(requestedVersion),
		Capabilities:    capabilities,
		ServerInfo: Implementation{
			Name:    ServerName,
			Version: ServerVersion,
		},
	}
}

// listTools returns the tools the caller in ctx may run, never nil, so
// that an empty list encodes as [] rather than null.
func (s *Server) listTools(ctx context.Context) []Tool {
	tools := s.tools.ListForContext(ctx)
	if tools == nil {
		return []Tool{}
	}
	return tools
}

func (s *Server) handleToolsList(req JSONRPCRequest) {
	// stdio carries no credentials, and handleToolCall runs every call
	// with a background context, so list under the same one.
	tools := s.listTools(context.Background())

	result := map[string]any{
		"tools": tools,
	}

	sendResponse(req.ID, result)
}

func (s *Server) handleToolCall(req JSONRPCRequest) {
	paramsBytes, err := json.Marshal(req.Params)
	if err != nil {
		sendError(req.ID, -32602, "Invalid params", err.Error())
		return
	}
	var params ToolCallParams
	if err := json.Unmarshal(paramsBytes, &params); err != nil {
		sendError(req.ID, -32602, "Invalid params", err.Error())
		return
	}

	// For stdio mode, use background context (no authentication)
	response, err := s.tools.Execute(context.Background(), params.Name, params.Arguments)
	if err != nil {
		sendError(req.ID, -32603, "Tool execution error", err.Error())
		return
	}

	sendResponse(req.ID, response)
}

// listResources returns the resources the caller in ctx may read, never
// nil, so that an empty list encodes as [] rather than null.
func (s *Server) listResources(ctx context.Context) []Resource {
	resources := s.resources.ListForContext(ctx)
	if resources == nil {
		return []Resource{}
	}
	return resources
}

func (s *Server) handleResourcesList(req JSONRPCRequest) {
	if s.resources == nil {
		sendError(req.ID, -32601, "Resources not supported", nil)
		return
	}

	// handleResourceRead reads under a background context, so list
	// under the same one.
	resources := s.listResources(context.Background())

	result := map[string]any{
		"resources": resources,
	}

	sendResponse(req.ID, result)
}

func (s *Server) handleResourceRead(req JSONRPCRequest) {
	if s.resources == nil {
		sendError(req.ID, -32601, "Resources not supported", nil)
		return
	}

	paramsBytes, err := json.Marshal(req.Params)
	if err != nil {
		sendError(req.ID, -32602, "Invalid params", err.Error())
		return
	}
	var params ResourceReadParams
	if err := json.Unmarshal(paramsBytes, &params); err != nil {
		sendError(req.ID, -32602, "Invalid params", err.Error())
		return
	}

	// Use background context for stdio mode (no HTTP request context available)
	content, err := s.resources.Read(context.Background(), params.URI)
	if err != nil {
		sendError(req.ID, -32603, "Resource read error", err.Error())
		return
	}

	sendResponse(req.ID, content)
}

func (s *Server) handlePromptsList(req JSONRPCRequest) {
	if s.prompts == nil {
		sendError(req.ID, -32601, "Prompts not supported", nil)
		return
	}

	prompts := s.prompts.List()

	result := PromptsListResult{
		Prompts: prompts,
	}

	sendResponse(req.ID, result)
}

func (s *Server) handlePromptsGet(req JSONRPCRequest) {
	if s.prompts == nil {
		sendError(req.ID, -32601, "Prompts not supported", nil)
		return
	}

	paramsBytes, err := json.Marshal(req.Params)
	if err != nil {
		sendError(req.ID, -32602, "Invalid params", err.Error())
		return
	}
	var params PromptGetParams
	if err := json.Unmarshal(paramsBytes, &params); err != nil {
		sendError(req.ID, -32602, "Invalid params", err.Error())
		return
	}

	result, err := s.prompts.Execute(params.Name, params.Arguments)
	if err != nil {
		sendError(req.ID, -32603, "Prompt execution error", err.Error())
		return
	}

	sendResponse(req.ID, result)
}

func sendResponse(id, result any) {
	resp := JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result:  result,
	}

	data, err := json.Marshal(resp)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: Failed to marshal response: %v\n", err)
		return
	}
	fmt.Println(string(data))
	_ = os.Stdout.Sync()
}

func sendError(id any, code int, message string, data any) {
	resp := JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error: &RPCError{
			Code:    code,
			Message: message,
			Data:    data,
		},
	}

	respData, err := json.Marshal(resp)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: Failed to marshal error response: %v\n", err)
		return
	}
	fmt.Println(string(respData))
	_ = os.Stdout.Sync()
}
