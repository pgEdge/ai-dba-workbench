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
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// compactBody builds a request body holding n short messages plus the
// given extra JSON fields.
func compactBody(n int, extra string) string {
	msgs := make([]string, n)
	for i := range msgs {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		msgs[i] = fmt.Sprintf(`{"role":%q,"content":"message %d"}`, role, i)
	}
	body := `{"messages":[` + strings.Join(msgs, ",") + `]`
	if extra != "" {
		body += "," + extra
	}
	return body + "}"
}

func TestHandleCompact(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		method     string
		body       string
		wantStatus int
		wantBody   string
	}{
		{
			name:       "method not allowed",
			method:     http.MethodGet,
			wantStatus: http.StatusMethodNotAllowed,
		},
		{
			name:       "invalid JSON",
			method:     http.MethodPost,
			body:       "{",
			wantStatus: http.StatusBadRequest,
			wantBody:   "Invalid request body",
		},
		{
			name:       "empty messages",
			method:     http.MethodPost,
			body:       `{"messages":[]}`,
			wantStatus: http.StatusBadRequest,
			wantBody:   "Messages array cannot be empty",
		},
		{
			// Before #981 this panicked slicing past the end of messages.
			name:       "negative recent_window",
			method:     http.MethodPost,
			body:       compactBody(15, `"max_tokens":1,"recent_window":-5`),
			wantStatus: http.StatusBadRequest,
			wantBody:   "recent_window cannot be negative",
		},
		{
			name:       "negative max_tokens",
			method:     http.MethodPost,
			body:       compactBody(15, `"max_tokens":-1`),
			wantStatus: http.StatusBadRequest,
			wantBody:   "max_tokens cannot be negative",
		},
		{
			name:       "defaults applied",
			method:     http.MethodPost,
			body:       compactBody(3, ""),
			wantStatus: http.StatusOK,
		},
		{
			name:       "explicit limits compact",
			method:     http.MethodPost,
			body:       compactBody(15, `"max_tokens":1,"recent_window":2`),
			wantStatus: http.StatusOK,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			req := httptest.NewRequest(tt.method, "/api/v1/chat/compact",
				strings.NewReader(tt.body))
			rec := httptest.NewRecorder()

			HandleCompact(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body %q",
					rec.Code, tt.wantStatus, rec.Body.String())
			}
			if tt.wantBody != "" && !strings.Contains(rec.Body.String(), tt.wantBody) {
				t.Errorf("body %q does not contain %q",
					rec.Body.String(), tt.wantBody)
			}
			if rec.Code != http.StatusOK {
				return
			}
			if got := rec.Header().Get("Link"); !strings.Contains(got, "service-desc") {
				t.Errorf("Link header = %q, want a service-desc link", got)
			}
			var resp CompactResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decoding response: %v", err)
			}
			if len(resp.Messages) == 0 {
				t.Error("response holds no messages")
			}
		})
	}
}

// TestNewCompactor_NegativeLimitsUseDefaults covers callers that build a
// Compactor without going through HandleCompact's validation.
func TestNewCompactor_NegativeLimitsUseDefaults(t *testing.T) {
	t.Parallel()

	c := NewCompactor(CompactRequest{MaxTokens: -1, RecentWindow: -5})
	if c.maxTokens != DefaultMaxTokens {
		t.Errorf("maxTokens = %d, want %d", c.maxTokens, DefaultMaxTokens)
	}
	if c.recentWindow != DefaultRecentWindow {
		t.Errorf("recentWindow = %d, want %d", c.recentWindow, DefaultRecentWindow)
	}

	var msgs []Message
	for i := 0; i < 15; i++ {
		msgs = append(msgs, createMessage("user", fmt.Sprintf("message %d", i)))
	}
	// Must not panic with what was a negative recent window.
	resp := c.Compact(context.Background(), msgs)
	if resp.CompactionInfo.OriginalCount != len(msgs) {
		t.Errorf("OriginalCount = %d, want %d",
			resp.CompactionInfo.OriginalCount, len(msgs))
	}
}
