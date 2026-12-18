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
	"fmt"
	"math"

	"gopkg.in/yaml.v3"
)

// DefaultLLMTemperature is the reasoning temperature sent when
// llm.temperature is not set. It keeps classification decisions stable
// on small local models.
const DefaultLLMTemperature = 0.1

// MaxLLMTemperature is the highest llm.temperature accepted: the top of
// the OpenAI and Gemini range.
const MaxLLMTemperature = 2.0

// MaxAnthropicTemperature is the highest temperature the Anthropic API
// accepts.
const MaxAnthropicTemperature = 1.0

// TemperatureOffValue is the llm.temperature value that leaves the
// temperature off every request, for models that reject one.
const TemperatureOffValue = "off"

// TemperatureSetting is llm.temperature: unset (the default of
// DefaultLLMTemperature), a number, or "off".
type TemperatureSetting struct {
	value *float64
	off   bool
}

// TemperatureValue returns a setting that sends v.
func TemperatureValue(v float64) TemperatureSetting {
	return TemperatureSetting{value: &v}
}

// TemperatureOff returns a setting that sends no temperature.
func TemperatureOff() TemperatureSetting {
	return TemperatureSetting{off: true}
}

// UnmarshalYAML accepts a number or "off". yaml.v3 does not call it for
// an empty value, which leaves the setting unset.
func (t *TemperatureSetting) UnmarshalYAML(node *yaml.Node) error {
	*t = TemperatureSetting{}
	if node.Kind != yaml.ScalarNode {
		return fmt.Errorf("llm.temperature must be a number or %q", TemperatureOffValue)
	}
	if node.Value == TemperatureOffValue {
		t.off = true
		return nil
	}
	var v float64
	if err := node.Decode(&v); err != nil {
		return fmt.Errorf("llm.temperature must be a number or %q, not %q",
			TemperatureOffValue, node.Value)
	}
	t.value = &v
	return nil
}

// Off reports whether the setting is "off".
func (t TemperatureSetting) Off() bool {
	return t.off
}

// Request returns the temperature to send with each reasoning request:
// nil when the setting is "off", otherwise the configured value or
// DefaultLLMTemperature.
func (t TemperatureSetting) Request() *float64 {
	switch {
	case t.off:
		return nil
	case t.value != nil:
		v := *t.value
		return &v
	default:
		v := DefaultLLMTemperature
		return &v
	}
}

// validate checks the configured value against the range every
// provider accepts and, for Anthropic, the lower Anthropic limit: the
// library does not retry a request Anthropic rejects for its
// temperature, so every classification would fail.
func (t TemperatureSetting) validate(reasoningProvider string) error {
	if t.value == nil {
		return nil
	}
	v := *t.value
	if math.IsNaN(v) || v < 0 || v > MaxLLMTemperature {
		return fmt.Errorf("llm.temperature must be between 0 and %g, or %q",
			MaxLLMTemperature, TemperatureOffValue)
	}
	if reasoningProvider == "anthropic" && v > MaxAnthropicTemperature {
		return fmt.Errorf("llm.temperature must be at most %g when llm.reasoning_provider is anthropic",
			MaxAnthropicTemperature)
	}
	return nil
}
