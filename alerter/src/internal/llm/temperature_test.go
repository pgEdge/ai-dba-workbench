/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	pgllm "github.com/pgEdge/pgedge-go-llm-lib/llm"
	"github.com/pgedge/ai-workbench/alerter/internal/config"
	"github.com/pgedge/ai-workbench/pkg/llmsettings"
)

// decodeStubRequest decodes the JSON body of a request to a stub server.
func decodeStubRequest(t *testing.T, r *http.Request) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		t.Errorf("decode request body: %v", err)
	}
	return payload
}

// writeStubResponse writes a JSON body with the given status from a stub
// server.
func writeStubResponse(t *testing.T, w http.ResponseWriter, status int, body string) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := io.WriteString(w, body); err != nil {
		t.Errorf("write response: %v", err)
	}
}

// TestReasoningTemperatureOnTheWire verifies that llm.temperature
// reaches the request body through NewReasoningProvider: unset sends the
// 0.1 default, an explicit value (0 included) is sent, and "off" leaves
// the key off.
func TestReasoningTemperatureOnTheWire(t *testing.T) {
	tests := []struct {
		name string
		temp config.TemperatureSetting
		want *float64
	}{
		{"unset sends the default", config.TemperatureSetting{}, pgllm.Float(0.1)},
		{"explicit zero is sent", config.TemperatureValue(0), pgllm.Float(0)},
		{"explicit value is sent", config.TemperatureValue(0.4), pgllm.Float(0.4)},
		{"off is omitted", config.TemperatureOff(), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var payload map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				payload = decodeStubRequest(t, r)
				writeStubResponse(t, w, http.StatusOK, `{"choices":[{"message":{"role":"assistant",`+
					`"content":"{\"decision\":\"alert\"}"},"finish_reason":"stop"}]}`)
			}))
			defer srv.Close()

			cfg := config.NewConfig()
			cfg.LLM.ReasoningProvider = "openai"
			cfg.LLM.OpenAI.BaseURL = srv.URL + "/v1"
			cfg.LLM.Temperature = tt.temp
			p, err := NewReasoningProvider(cfg)
			if err != nil {
				t.Fatalf("NewReasoningProvider: %v", err)
			}
			if _, err := p.Classify(context.Background(), "classify"); err != nil {
				t.Fatalf("Classify: %v", err)
			}

			got, present := payload["temperature"]
			switch {
			case tt.want == nil && present:
				t.Errorf("request carried temperature %v, want none", got)
			case tt.want != nil && got != *tt.want:
				t.Errorf("request temperature = %v (present %v), want %v", got, present, *tt.want)
			}
		})
	}
}

// TestReasoningTemperatureRejectionCost counts the HTTP requests that
// ten classifications cost against a model that rejects temperature.
// The default temperature pays one rejected request before the library
// learns to omit it; "off" pays none.
func TestReasoningTemperatureRejectionCost(t *testing.T) {
	const calls = 10
	tests := []struct {
		name string
		temp config.TemperatureSetting
		want int64
	}{
		{"default temperature", config.TemperatureSetting{}, calls + 1},
		{"temperature off", config.TemperatureOff(), calls},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var requests atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if _, ok := decodeStubRequest(t, r)["temperature"]; ok {
					writeStubResponse(t, w, http.StatusBadRequest,
						`{"type":"error","error":{"type":"invalid_request_error",`+
							`"message":"temperature is deprecated for this model."}}`)
					return
				}
				writeStubResponse(t, w, http.StatusOK, `{"id":"msg_1","type":"message","role":"assistant",`+
					`"model":"claude-sonnet-5","content":[{"type":"text","text":"{\"decision\":\"alert\"}"}],`+
					`"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
			}))
			defer srv.Close()

			p, err := newLibReasoning("anthropic", "test-key", "claude-sonnet-5", srv.URL+"/v1", 0,
				tt.temp.Request(), llmsettings.Settings{})
			if err != nil {
				t.Fatalf("newLibReasoning: %v", err)
			}
			for i := 0; i < calls; i++ {
				if _, err := p.Classify(context.Background(), "classify"); err != nil {
					t.Fatalf("Classify %d: %v", i, err)
				}
			}
			if got := requests.Load(); got != tt.want {
				t.Errorf("%d classifications made %d requests, want %d", calls, got, tt.want)
			}
		})
	}
}
