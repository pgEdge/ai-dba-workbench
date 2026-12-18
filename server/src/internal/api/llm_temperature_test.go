/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pgedge/ai-workbench/server/internal/llmproxy"
)

// temperatureCases are the configured temperatures each analysis path
// must forward unchanged: unset is omitted from the request, and an
// explicit value, 0 included, is sent.
func temperatureCases() []struct {
	name string
	temp *float64
} {
	zero, point4 := 0.0, 0.4
	return []struct {
		name string
		temp *float64
	}{
		{name: "unset is omitted", temp: nil},
		{name: "explicit zero is sent", temp: &zero},
		{name: "explicit value is sent", temp: &point4},
	}
}

// newTemperatureCaptureServer starts an OpenAI-compatible stub that
// answers every chat request with reply and records the decoded body of
// the last one in *got.
func newTemperatureCaptureServer(t *testing.T, reply string, got *map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		payload := map[string]any{}
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Errorf("failed to decode request body: %v", err)
		}
		*got = payload
		w.Header().Set("Content-Type", "application/json")
		resp, _ := json.Marshal(map[string]any{
			"choices": []any{map[string]any{
				"message":       map[string]any{"role": "assistant", "content": reply},
				"finish_reason": "stop",
			}},
		})
		_, _ = w.Write(resp)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// assertRequestTemperature fails t unless payload carries want as its
// temperature, or carries no temperature key when want is nil.
func assertRequestTemperature(t *testing.T, payload map[string]any, want *float64) {
	t.Helper()
	got, present := payload["temperature"]
	switch {
	case want == nil && present:
		t.Errorf("request carried temperature %v, want none", got)
	case want != nil && !present:
		t.Errorf("request carried no temperature, want %v", *want)
	case want != nil && got != *want:
		t.Errorf("request temperature = %v, want %v", got, *want)
	}
}

// TestGetAIAnalysisTemperature verifies that the server info analysis
// sends the configured temperature and omits it when none is set.
func TestGetAIAnalysisTemperature(t *testing.T) {
	for _, tc := range temperatureCases() {
		t.Run(tc.name, func(t *testing.T) {
			var payload map[string]any
			srv := newTemperatureCaptureServer(t, "mydb: A primary application store.\n", &payload)
			h := &ServerInfoHandler{
				llmConfig: &llmproxy.Config{
					Provider:      "openai",
					Model:         "gpt-4o",
					OpenAIAPIKey:  "test-key",
					OpenAIBaseURL: srv.URL,
					Temperature:   tc.temp,
				},
				cache: make(map[int]*aiCacheEntry),
			}
			if _, err := h.getAIAnalysis(context.Background(), 7,
				[]DatabaseInfo{{Name: "mydb"}}, nil); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			assertRequestTemperature(t, payload, tc.temp)
		})
	}
}

// TestGenerateAlertReasoningTemperature verifies that alert reasoning
// sends the configured temperature and omits it when none is set.
func TestGenerateAlertReasoningTemperature(t *testing.T) {
	for _, tc := range temperatureCases() {
		t.Run(tc.name, func(t *testing.T) {
			var payload map[string]any
			srv := newTemperatureCaptureServer(t, "The value is far above its baseline.", &payload)
			if _, err := generateAlertReasoning(context.Background(), &llmproxy.Config{
				Provider:      "openai",
				Model:         "gpt-4o",
				OpenAIAPIKey:  "test-key",
				OpenAIBaseURL: srv.URL,
				Temperature:   tc.temp,
			}, "explain"); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			assertRequestTemperature(t, payload, tc.temp)
		})
	}
}
