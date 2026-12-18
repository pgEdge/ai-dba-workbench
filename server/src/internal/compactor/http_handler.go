/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package compactor

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/pgedge/ai-workbench/server/internal/apiconst"
)

// HandleCompact is the HTTP handler for the /api/v1/chat/compact endpoint.
func HandleCompact(w http.ResponseWriter, r *http.Request) {
	// Only accept POST requests
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Parse request
	var req CompactRequest
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(&req); err != nil {
		http.Error(w, fmt.Sprintf("Invalid request body: %v", err), http.StatusBadRequest)
		return
	}

	// Validate request
	if len(req.Messages) == 0 {
		http.Error(w, "Messages array cannot be empty", http.StatusBadRequest)
		return
	}
	if req.MaxTokens < 0 {
		http.Error(w, "max_tokens cannot be negative", http.StatusBadRequest)
		return
	}
	if req.RecentWindow < 0 {
		http.Error(w, "recent_window cannot be negative", http.StatusBadRequest)
		return
	}

	// Set defaults for optional fields
	if req.MaxTokens == 0 {
		req.MaxTokens = DefaultMaxTokens
	}
	if req.RecentWindow == 0 {
		req.RecentWindow = DefaultRecentWindow
	}

	// Create compactor and perform compaction
	// Pass request context for proper cancellation support
	compactor := NewCompactor(req)
	response := compactor.Compact(r.Context(), req.Messages)

	// Send response with RFC 8631 Link header
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Link", fmt.Sprintf("<%s>; rel=\"service-desc\"", apiconst.OpenAPISpecPath))
	encoder := json.NewEncoder(w)
	if err := encoder.Encode(response); err != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
		return
	}
}
