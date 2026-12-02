/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

package config

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestLoadFromFileTemperature checks how llm.temperature is read: unset
// and empty fall back to the 0.1 default, an explicit value (0 included)
// is kept, and "off" sends none.
func TestLoadFromFileTemperature(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		want    *float64
		wantOff bool
	}{
		{"unset uses the default", "llm:\n  max_tokens: 4096\n", floatPtr(DefaultLLMTemperature), false},
		{"empty uses the default", "llm:\n  temperature:\n", floatPtr(DefaultLLMTemperature), false},
		{"explicit zero is kept", "llm:\n  temperature: 0\n", floatPtr(0), false},
		{"explicit value", "llm:\n  temperature: 0.4\n", floatPtr(0.4), false},
		{"off", "llm:\n  temperature: off\n", nil, true},
		{"quoted off", "llm:\n  temperature: \"off\"\n", nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := loadTemperatureConfig(t, tt.yaml)
			if got := cfg.LLM.Temperature.Off(); got != tt.wantOff {
				t.Errorf("Off() = %v, want %v", got, tt.wantOff)
			}
			got := cfg.LLM.Temperature.Request()
			switch {
			case tt.want == nil && got != nil:
				t.Errorf("Request() = %v, want nil", *got)
			case tt.want != nil && (got == nil || *got != *tt.want):
				t.Errorf("Request() = %v, want %v", got, *tt.want)
			}
		})
	}
}

// TestLoadFromFileTemperatureInvalid checks that a value that is neither
// a number nor "off" is refused when the file is read.
func TestLoadFromFileTemperatureInvalid(t *testing.T) {
	for _, body := range []string{
		"llm:\n  temperature: warm\n",
		"llm:\n  temperature: [0.1]\n",
	} {
		configFile := filepath.Join(t.TempDir(), "alerter.yaml")
		if err := os.WriteFile(configFile, []byte(body), 0600); err != nil {
			t.Fatalf("write config: %v", err)
		}
		err := NewConfig().LoadFromFile(configFile)
		if err == nil || !strings.Contains(err.Error(), "llm.temperature") {
			t.Errorf("LoadFromFile(%q) = %v, want an llm.temperature error", body, err)
		}
	}
}

// TestTemperatureRequestIsACopy checks that the pointer Request returns
// cannot change the configured value.
func TestTemperatureRequestIsACopy(t *testing.T) {
	s := TemperatureValue(0.3)
	*s.Request() = 1.9
	if got := *s.Request(); got != 0.3 {
		t.Fatalf("Request() = %v after writing through an earlier result, want 0.3", got)
	}
}

// loadTemperatureConfig writes body to a file and loads it.
func loadTemperatureConfig(t *testing.T, body string) *Config {
	t.Helper()
	configFile := filepath.Join(t.TempDir(), "alerter.yaml")
	if err := os.WriteFile(configFile, []byte(body), 0600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg := NewConfig()
	if err := cfg.LoadFromFile(configFile); err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}
	return cfg
}

// TestValidateTemperature checks the accepted llm.temperature range,
// including the lower limit when the reasoning provider is Anthropic.
func TestValidateTemperature(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		temp     TemperatureSetting
		wantErr  string
	}{
		{"unset", "ollama", TemperatureSetting{}, ""},
		{"off", "anthropic", TemperatureOff(), ""},
		{"zero", "ollama", TemperatureValue(0), ""},
		{"mid range", "ollama", TemperatureValue(0.7), ""},
		{"maximum", "openai", TemperatureValue(MaxLLMTemperature), ""},
		{"negative", "ollama", TemperatureValue(-0.1), "between 0 and 2"},
		{"above maximum", "openai", TemperatureValue(2.1), "between 0 and 2"},
		{"NaN", "ollama", TemperatureValue(math.NaN()), "between 0 and 2"},
		{"infinity", "ollama", TemperatureValue(math.Inf(1)), "between 0 and 2"},
		{"anthropic at its limit", "anthropic", TemperatureValue(MaxAnthropicTemperature), ""},
		{"anthropic above its limit", "anthropic", TemperatureValue(1.2), "at most 1 when llm.reasoning_provider is anthropic"},
		{"other provider above 1", "gemini", TemperatureValue(1.2), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := NewConfig()
			cfg.Datastore.Database = "db"
			cfg.Datastore.Username = "user"
			cfg.LLM.ReasoningProvider = tt.provider
			cfg.LLM.Temperature = tt.temp
			err := cfg.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "llm.temperature") ||
				!strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Validate() = %v, want an llm.temperature error containing %q", err, tt.wantErr)
			}
		})
	}
}
