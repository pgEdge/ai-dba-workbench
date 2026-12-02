/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package resources

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/pgedge/ai-workbench/server/internal/auth"
	"github.com/pgedge/ai-workbench/server/internal/config"
	"github.com/pgedge/ai-workbench/server/internal/database"
	"github.com/pgedge/ai-workbench/server/internal/mcp"
	"github.com/pgedge/ai-workbench/server/internal/tracing"
)

// ContextAwareHandler is a function that reads a resource with context and database client
type ContextAwareHandler func(ctx context.Context, dbClient *database.Client) (mcp.ResourceContent, error)

// ContextAwareRegistry wraps a resource registry and provides per-token database clients
// This ensures connection isolation in HTTP/HTTPS mode with authentication
type ContextAwareRegistry struct {
	clientManager   *database.ClientManager
	customResources map[string]customResource
	cfg             *config.Config
	authStore       *auth.AuthStore          // Auth store for connection sessions
	datastore       *database.Datastore      // Datastore for monitored connection info
	rbacChecker     *auth.RBACChecker        // RBAC checker for privilege-based access control
	clientResolver  *database.ClientResolver // Resolver for per-token database clients

	// connectionDenied is called with the selected connection's ID when
	// the caller can no longer access it; see SetConnectionDenied.
	connectionDenied func(context.Context, int)
}

// connectionNoLongerAccessibleMessage is the connection_info message for
// a selected connection the caller can no longer access.
const connectionNoLongerAccessibleMessage = "The selected connection is no longer accessible. " +
	"Please select a permitted connection."

// customResource represents a user-defined resource
type customResource struct {
	definition mcp.Resource
	handler    ContextAwareHandler
}

// authSessionAdapter adapts auth.AuthStore to database.SessionProvider
// This allows the database package to retrieve session data without importing auth
type authSessionAdapter struct {
	store *auth.AuthStore
}

func (a *authSessionAdapter) GetConnectionSession(tokenHash string) (*database.ConnectionSession, error) {
	s, err := a.store.GetConnectionSession(tokenHash)
	if err != nil || s == nil {
		return nil, err
	}
	return &database.ConnectionSession{
		ConnectionID: s.ConnectionID,
		DatabaseName: s.DatabaseName,
	}, nil
}

func (a *authSessionAdapter) ClearConnectionSession(tokenHash string) error {
	return a.store.ClearConnectionSession(tokenHash)
}

// NewContextAwareRegistry creates a new context-aware resource registry
func NewContextAwareRegistry(clientManager *database.ClientManager, cfg *config.Config, authStore *auth.AuthStore, datastore *database.Datastore) *ContextAwareRegistry {
	rbacChecker := auth.NewRBACCheckerForDatastore(authStore, datastore)

	// Build the ClientResolver for per-token database client resolution
	var clientResolver *database.ClientResolver
	if clientManager != nil {
		clientResolver = &database.ClientResolver{
			TokenExtractor: auth.GetTokenHashFromContext,
			ClientManager:  clientManager,
		}
		// Add session-based resolution if authStore and datastore are available
		if authStore != nil && datastore != nil {
			clientResolver.Sessions = &authSessionAdapter{store: authStore}
			clientResolver.Access = rbacChecker
			clientResolver.ConnInfo = datastore
		}
	}

	return &ContextAwareRegistry{
		clientManager:   clientManager,
		customResources: make(map[string]customResource),
		cfg:             cfg,
		authStore:       authStore,
		datastore:       datastore,
		rbacChecker:     rbacChecker,
		clientResolver:  clientResolver,
	}
}

// SetConnectionDenied sets the hook the registry calls when a token's
// selected connection is no longer accessible, both from its client
// resolver and from the connection_info resource, so that resource
// reads audit the refusal as the tools do. Call it while the registry
// is being built, before it serves any request.
func (r *ContextAwareRegistry) SetConnectionDenied(denied func(context.Context, int)) {
	r.connectionDenied = denied
	if r.clientResolver == nil || r.clientResolver.Sessions == nil {
		return
	}
	r.clientResolver.Denied = denied
}

// all returns every enabled resource definition, unfiltered; callers
// outside the package list through ListForContext.
func (r *ContextAwareRegistry) all() []mcp.Resource {
	// Start with static built-in resources (only include enabled ones)
	resources := []mcp.Resource{}

	if r.cfg.Builtins.Resources.IsResourceEnabled(URISystemInfo) {
		resources = append(resources, mcp.Resource{
			URI:         URISystemInfo,
			Name:        "PostgreSQL System Information",
			Description: "Returns PostgreSQL version, operating system, and build architecture information. Provides a quick way to check server version and platform details.",
			MimeType:    "application/json",
		})
	}

	if r.cfg.Builtins.Resources.IsResourceEnabled(URIConnectionInfo) {
		resources = append(resources, ConnectionInfoResourceDefinition())
	}

	// Add custom resources
	for _, customRes := range r.customResources {
		resources = append(resources, customRes.definition)
	}

	return resources
}

// ListForContext returns resource definitions filtered by the user's RBAC privileges
// This is the RBAC-aware version of List() that should be used in authenticated contexts
func (r *ContextAwareRegistry) ListForContext(ctx context.Context) []mcp.Resource {
	allResources := r.all()

	// Every caller goes through the per-resource filter, superuser or
	// not. The old superuser short-circuit read the admin scope, which
	// says nothing about resources, so a token narrowed on its MCP
	// scope alone still listed every resource in the installation and
	// was then refused on read (issue #482). CanAccessMCPItem already
	// returns true for a session, an unscoped token, a wildcard scope
	// and a disabled auth store, which is everything the short-circuit
	// used to cover.

	// Filter resources based on user's privileges
	var filtered []mcp.Resource
	for _, resource := range allResources {
		if r.rbacChecker.CanAccessMCPItem(ctx, resource.URI) {
			filtered = append(filtered, resource)
		}
	}

	return filtered
}

// Read retrieves a resource by URI with the appropriate database client
func (r *ContextAwareRegistry) Read(ctx context.Context, uri string) (mcp.ResourceContent, error) {
	startTime := time.Now()
	tokenHash := auth.GetTokenHashFromContext(ctx)
	requestID := mcp.GetRequestIDFromContext(ctx)
	sessionID := tokenHash // Use token hash as session ID

	// Log resource read if tracing is enabled
	if tracing.IsEnabled() {
		tracing.LogResourceRead(sessionID, tokenHash, requestID, uri)
	}

	// Helper to log result and return
	logAndReturn := func(content mcp.ResourceContent, err error) (mcp.ResourceContent, error) {
		if tracing.IsEnabled() {
			duration := time.Since(startTime)
			var result any
			if len(content.Contents) > 0 {
				// Extract text content for logging
				texts := make([]string, 0, len(content.Contents))
				for _, c := range content.Contents {
					if c.Text != "" {
						texts = append(texts, c.Text)
					}
				}
				if len(texts) == 1 {
					result = texts[0]
				} else if len(texts) > 1 {
					result = texts
				}
			}
			tracing.LogResourceResult(sessionID, tokenHash, requestID, uri, result, err, duration)
		}
		return content, err
	}

	// RBAC check: verify user has access to this resource
	if !r.rbacChecker.CanAccessMCPItem(ctx, uri) {
		return logAndReturn(mcp.ResourceContent{
			URI: uri,
			Contents: []mcp.ContentItem{
				{
					Type: "text",
					Text: fmt.Sprintf("Access denied: you do not have permission to read resource '%s'", uri),
				},
			},
		}, nil)
	}

	// Check if this is a custom resource first
	if customRes, exists := r.customResources[uri]; exists {
		// Get database client for custom resource
		dbClient, err := r.getClient(ctx)
		if err != nil {
			return logAndReturn(mcp.ResourceContent{
				URI: uri,
				Contents: []mcp.ContentItem{
					{
						Type: "text",
						Text: clientErrorText(err),
					},
				},
			}, nil)
		}
		content, err := customRes.handler(ctx, dbClient)
		return logAndReturn(content, err)
	}

	// Check if URI is a known resource before trying to get client
	// This ensures unknown URIs return "Resource not found" instead of connection errors
	switch uri {
	case URISystemInfo, URIConnectionInfo:
		// Valid URI, continue to process
	default:
		return logAndReturn(mcp.ResourceContent{
			URI: uri,
			Contents: []mcp.ContentItem{
				{
					Type: "text",
					Text: "Resource not found: " + uri,
				},
			},
		}, nil)
	}

	// Check if the built-in resource is enabled
	if !r.cfg.Builtins.Resources.IsResourceEnabled(uri) {
		return logAndReturn(mcp.ResourceContent{
			URI: uri,
			Contents: []mcp.ContentItem{
				{
					Type: "text",
					Text: fmt.Sprintf("Resource '%s' is not available", uri),
				},
			},
		}, nil)
	}

	// Handle connection_info resource specially - it doesn't query a database
	if uri == URIConnectionInfo {
		content, err := r.readConnectionInfo(ctx)
		return logAndReturn(content, err)
	}

	// Get the appropriate database client for built-in resources that need it
	dbClient, err := r.getClient(ctx)
	if err != nil {
		return logAndReturn(mcp.ResourceContent{
			URI: uri,
			Contents: []mcp.ContentItem{
				{
					Type: "text",
					Text: clientErrorText(err),
				},
			},
		}, nil)
	}

	// Create resource handler with the correct client
	// Note: At this point URI has already been validated as a known resource
	resource := PGSystemInfoResource(dbClient)
	content, err := resource.Handler()
	return logAndReturn(content, err)
}

// readConnectionInfo returns the current connection context without querying a database
func (r *ContextAwareRegistry) readConnectionInfo(ctx context.Context) (mcp.ResourceContent, error) {
	// Get token hash from context
	tokenHash := auth.GetTokenHashFromContext(ctx)
	if tokenHash == "" {
		info := NewNoConnectionInfo()
		info.Message = "No authentication token found in request context"
		return BuildConnectionInfoResponse(info)
	}

	// Check if authStore and datastore are available
	if r.authStore == nil || r.datastore == nil {
		info := &ConnectionInfo{
			Connected: false,
			Message:   "Connection management not available (datastore not configured)",
		}
		return BuildConnectionInfoResponse(info)
	}

	// Get the connection session for this token
	session, err := r.authStore.GetConnectionSession(tokenHash)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: Failed to get connection session for connection_info: %v\n", err)
		return BuildConnectionInfoResponse(&ConnectionInfo{
			Connected: false,
			Message:   "Error retrieving connection session",
		})
	}

	if session == nil {
		// No connection selected
		return BuildConnectionInfoResponse(NewNoConnectionInfo())
	}

	// Access may have been withdrawn since the connection was selected,
	// so check it again, and clear the selection as the client resolver
	// does when it is gone.
	if canAccess, _ := r.rbacChecker.CanAccessConnection(ctx, session.ConnectionID); !canAccess {
		if r.connectionDenied != nil {
			r.connectionDenied(ctx, session.ConnectionID)
		}
		if err := r.authStore.ClearConnectionSession(tokenHash); err != nil {
			fmt.Fprintf(os.Stderr, "WARNING: Failed to clear connection session: %v\n", err)
		}
		return BuildConnectionInfoResponse(&ConnectionInfo{
			Connected: false,
			Message:   connectionNoLongerAccessibleMessage,
		})
	}

	conn, err := r.datastore.GetConnection(ctx, session.ConnectionID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: Failed to get connection %d for connection_info: %v\n",
			session.ConnectionID, err)
		return BuildConnectionInfoResponse(&ConnectionInfo{
			Connected: false,
			Message:   "Error retrieving connection details",
		})
	}

	// Determine the actual database name (session override or connection default)
	databaseName := conn.DatabaseName
	if session.DatabaseName != nil {
		databaseName = *session.DatabaseName
	}

	// Build the connection info
	info := NewConnectionInfo(
		conn.ID,
		conn.Name,
		conn.Host,
		conn.Port,
		databaseName,
		conn.Username,
		conn.IsMonitored,
	)

	return BuildConnectionInfoResponse(info)
}

// clientErrorText is the reply to a resource read whose database client
// could not be resolved. A failed connect to the selected server gets
// fixed text, since the cause's text tells a refused port from a
// filtered one (issue #850), and its cause goes to the log only; any
// other failure, such as no connection being selected, does not depend
// on the target and is shown as it is.
func clientErrorText(err error) string {
	if errors.Is(err, database.ErrConnectFailed) {
		fmt.Fprintf(os.Stderr, "ERROR: Failed to get database client for resource: %v\n", err)
		return database.FailedConnectText
	}
	return fmt.Sprintf("Error: %v", err)
}

// getClient returns the appropriate database client based on authentication state
func (r *ContextAwareRegistry) getClient(ctx context.Context) (*database.Client, error) {
	return r.clientResolver.ResolveOrError(ctx)
}
