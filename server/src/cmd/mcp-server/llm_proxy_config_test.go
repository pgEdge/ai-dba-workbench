/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

package main

import (
	"os"
	"path/filepath"
	"testing"

	pgllm "github.com/pgEdge/pgedge-go-llm-lib/llm"

	"github.com/pgedge/ai-workbench/server/internal/config"
)

// TestNewLLMProxyConfigTemperature guards issue #551 end to end: the
// temperature loaded from the config file must reach the llmproxy
// configuration, with an explicit 0 kept and an unset value left nil so
// that no temperature is sent.
func TestNewLLMProxyConfigTemperature(t *testing.T) {
	zero, point4 := 0.0, 0.4
	tests := []struct {
		name string
		yaml string
		want *float64
	}{
		{name: "unset stays unset", yaml: "llm:\n    provider: ollama\n", want: nil},
		{name: "explicit zero is kept", yaml: "llm:\n    temperature: 0\n", want: &zero},
		{name: "explicit non-zero", yaml: "llm:\n    temperature: 0.4\n", want: &point4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			configPath := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(configPath, []byte(tt.yaml), 0600); err != nil {
				t.Fatalf("failed to write config file: %v", err)
			}
			cfg, err := config.LoadConfig(configPath, config.CLIFlags{ConfigFileSet: true, ConfigFile: configPath})
			if err != nil {
				t.Fatalf("failed to load config: %v", err)
			}
			got := newLLMProxyConfig(&cfg.LLM)
			switch {
			case tt.want == nil && got.Temperature != nil:
				t.Errorf("Temperature = %v, want unset", *got.Temperature)
			case tt.want != nil && (got.Temperature == nil || *got.Temperature != *tt.want):
				t.Errorf("Temperature = %v, want %v", got.Temperature, *tt.want)
			}
		})
	}
}

func TestNewLLMProxyConfigCopiesFields(t *testing.T) {
	llm := &config.LLMConfig{
		Provider:         "anthropic",
		Model:            "test-model",
		AnthropicAPIKey:  "ak",
		AnthropicBaseURL: "https://anthropic.example.com",
		OpenAIAPIKey:     "ok",
		OpenAIBaseURL:    "https://openai.example.com",
		GeminiAPIKey:     "gk",
		GeminiBaseURL:    "https://gemini.example.com",
		OllamaURL:        "http://ollama.example.com",
		MaxTokens:        1234,
	}
	got := newLLMProxyConfig(llm)
	if got.Provider != "anthropic" || got.Model != "test-model" ||
		got.AnthropicAPIKey != "ak" || got.AnthropicBaseURL != "https://anthropic.example.com" ||
		got.OpenAIAPIKey != "ok" || got.OpenAIBaseURL != "https://openai.example.com" ||
		got.GeminiAPIKey != "gk" || got.GeminiBaseURL != "https://gemini.example.com" ||
		got.OllamaURL != "http://ollama.example.com" || got.MaxTokens != 1234 {
		t.Errorf("fields not copied: %+v", got)
	}
	if got.LLMConfig != llm {
		t.Error("LLMConfig must point at the source configuration")
	}
	if got.UseCompactDescriptions != llm.UseCompactDescriptions() {
		t.Error("UseCompactDescriptions not resolved from the source configuration")
	}
	if got.MemoryStore != nil || got.AuthStore != nil || got.CompactDescriptions != nil {
		t.Error("path-specific fields must be left for the caller to set")
	}
}

// TestNewLLMProxyConfigRequestSettings checks that reasoning_effort,
// prompt_caching and extra_body loaded from the llm section reach the
// llmproxy configuration that the chat proxy and the analysis clients
// build their options from (issue #726).
func TestNewLLMProxyConfigRequestSettings(t *testing.T) {
	yaml := "llm:\n    reasoning_effort: high\n    prompt_caching: auto\n" +
		"    extra_body:\n        prompt_cache_key: ellie\n"
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(configPath, []byte(yaml), 0600); err != nil {
		t.Fatalf("failed to write config file: %v", err)
	}
	cfg, err := config.LoadConfig(configPath, config.CLIFlags{ConfigFileSet: true, ConfigFile: configPath})
	if err != nil {
		t.Fatalf("failed to load config: %v", err)
	}
	got := newLLMProxyConfig(&cfg.LLM).RequestSettings
	if got.ReasoningEffort != "high" || got.PromptCaching != "auto" ||
		got.ExtraBody["prompt_cache_key"] != "ellie" {
		t.Errorf("RequestSettings = %+v, want high, auto and prompt_cache_key", got)
	}
}

// TestNewLLMProxyConfigPromptCachingDefault checks that the loaded
// prompt_caching value, auto when unset, reaches both the chat proxy's
// caching markers and the analysis clients' options.
func TestNewLLMProxyConfigPromptCachingDefault(t *testing.T) {
	tests := []struct {
		name        string
		yaml        string
		want        pgllm.PromptCaching
		wantMarkers bool
	}{
		{name: "unset", yaml: "llm:\n    provider: anthropic\n", want: pgllm.PromptCachingAuto, wantMarkers: true},
		{name: "explicit off", yaml: "llm:\n    prompt_caching: off\n", want: pgllm.PromptCachingOff},
		{name: "explicit auto", yaml: "llm:\n    prompt_caching: auto\n", want: pgllm.PromptCachingAuto, wantMarkers: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			configPath := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(configPath, []byte(tt.yaml), 0600); err != nil {
				t.Fatalf("failed to write config file: %v", err)
			}
			cfg, err := config.LoadConfig(configPath, config.CLIFlags{ConfigFileSet: true, ConfigFile: configPath})
			if err != nil {
				t.Fatalf("failed to load config: %v", err)
			}
			proxyCfg := newLLMProxyConfig(&cfg.LLM)
			if got := proxyCfg.RequestSettings.CachingEnabled(); got != tt.wantMarkers {
				t.Errorf("CachingEnabled() = %v, want %v", got, tt.wantMarkers)
			}
			if got := proxyCfg.BuildClientOptions().PromptCaching; got != tt.want {
				t.Errorf("BuildClientOptions().PromptCaching = %q, want %q", got, tt.want)
			}
		})
	}
}
