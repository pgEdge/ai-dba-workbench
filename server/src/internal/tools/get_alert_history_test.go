/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package tools

import (
	"math"
	"strings"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// get_alert_history tool definition tests
// ---------------------------------------------------------------------------

func TestGetAlertHistoryToolDefinition(t *testing.T) {
	tool := GetAlertHistoryTool(nil, nil, nil, nil)

	if tool.Definition.Name != "get_alert_history" {
		t.Errorf("expected tool name 'get_alert_history', got %q", tool.Definition.Name)
	}

	if tool.Definition.Description == "" {
		t.Error("expected non-empty description")
	}

	if tool.Definition.CompactDescription == "" {
		t.Error("expected non-empty compact description")
	}

	// Verify no required parameters
	if len(tool.Definition.InputSchema.Required) != 0 {
		t.Errorf("expected 0 required parameters, got %d",
			len(tool.Definition.InputSchema.Required))
	}

	// Verify all expected properties exist
	for _, prop := range []string{"connection_id", "status", "rule_id", "metric_name", "time_start", "time_end", "limit", "offset"} {
		if _, ok := tool.Definition.InputSchema.Properties[prop]; !ok {
			t.Errorf("expected property %q in input schema", prop)
		}
	}
}

// ---------------------------------------------------------------------------
// get_alert_history nil pool test
// ---------------------------------------------------------------------------

func TestGetAlertHistoryNilPool(t *testing.T) {
	tool := GetAlertHistoryTool(nil, nil, nil, nil)

	response, err := tool.Handler(map[string]any{})
	if err != nil {
		t.Fatalf("handler returned unexpected error: %v", err)
	}
	if !response.IsError {
		t.Error("expected error response when pool is nil")
	}
	if len(response.Content) == 0 {
		t.Fatal("expected error message in response content")
	}
	if !strings.Contains(response.Content[0].Text, "Datastore not configured") {
		t.Errorf("expected 'Datastore not configured' error, got: %s",
			response.Content[0].Text)
	}
}

// ---------------------------------------------------------------------------
// get_alert_history parameter validation tests
// ---------------------------------------------------------------------------

func TestGetAlertHistoryInvalidStatus(t *testing.T) {
	tool := GetAlertHistoryTool(nil, nil, nil, nil)

	args := map[string]any{
		"status": "invalid_status",
	}

	response, err := tool.Handler(args)
	if err != nil {
		t.Fatalf("handler returned unexpected error: %v", err)
	}
	// Should fail on nil pool first
	if !response.IsError {
		t.Error("expected error response")
	}
}

func TestGetAlertHistoryValidStatusValues(t *testing.T) {
	// Verify the schema has the correct enum values
	tool := GetAlertHistoryTool(nil, nil, nil, nil)

	statusProp, ok := tool.Definition.InputSchema.Properties["status"].(map[string]any)
	if !ok {
		t.Fatal("expected 'status' property to be a map")
	}

	enumValues, hasEnum := statusProp["enum"]
	if !hasEnum {
		t.Error("expected 'status' to have enum values")
	}

	expectedValues := []string{"active", "cleared", "acknowledged", "all"}
	enumSlice, ok := enumValues.([]string)
	if !ok {
		t.Fatal("expected enum values to be a string slice")
	}

	if len(enumSlice) != len(expectedValues) {
		t.Errorf("expected %d enum values, got %d", len(expectedValues), len(enumSlice))
	}

	for _, expected := range expectedValues {
		found := false
		for _, actual := range enumSlice {
			if actual == expected {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("expected enum value %q not found", expected)
		}
	}
}

// ---------------------------------------------------------------------------
// helper function tests
// ---------------------------------------------------------------------------

func TestFormatOptionalFloat(t *testing.T) {
	tests := []struct {
		name  string
		input *float64
		want  string
	}{
		{
			name:  "nil",
			input: nil,
			want:  "",
		},
		{
			name:  "zero",
			input: ptrFloat(0),
			want:  "0",
		},
		{
			name:  "positive",
			input: ptrFloat(42.5),
			want:  "42.5",
		},
		{
			name:  "negative",
			input: ptrFloat(-10.25),
			want:  "-10.25",
		},
		{
			name:  "integer value",
			input: ptrFloat(100),
			want:  "100",
		},
		{name: "byte count stays exact", input: ptrFloat(148897792), want: "148897792"},
		{name: "byte threshold stays exact", input: ptrFloat(104857600), want: "104857600"},
		{name: "fraction", input: ptrFloat(0.5), want: "0.5"},
		{name: "tiny value has no exponent", input: ptrFloat(1e-7), want: "0.0000001"},
		{name: "no spurious digits", input: ptrFloat(99.999999), want: "99.999999"},
		{name: "huge value has no exponent", input: ptrFloat(1e21), want: "1000000000000000000000"},
		{name: "NaN", input: ptrFloat(math.NaN()), want: "NaN"},
		{name: "positive infinity", input: ptrFloat(math.Inf(1)), want: "+Inf"},
		{name: "negative infinity", input: ptrFloat(math.Inf(-1)), want: "-Inf"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := formatOptionalFloat(tt.input)
			if got != tt.want {
				t.Errorf("formatOptionalFloat() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestFormatOptionalTime(t *testing.T) {
	fixedTime := time.Date(2024, 6, 15, 14, 30, 45, 0, time.UTC)

	tests := []struct {
		name  string
		input *time.Time
		want  string
	}{
		{
			name:  "nil",
			input: nil,
			want:  "",
		},
		{
			name:  "valid time",
			input: &fixedTime,
			want:  "2024-06-15T14:30:45Z",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := formatOptionalTime(tt.input)
			if got != tt.want {
				t.Errorf("formatOptionalTime() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestFormatOptionalBool(t *testing.T) {
	tests := []struct {
		name  string
		input *bool
		want  string
	}{
		{
			name:  "nil",
			input: nil,
			want:  "",
		},
		{
			name:  "true",
			input: ptrBool(true),
			want:  "true",
		},
		{
			name:  "false",
			input: ptrBool(false),
			want:  "false",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := formatOptionalBool(tt.input)
			if got != tt.want {
				t.Errorf("formatOptionalBool() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestFormatOptionalString(t *testing.T) {
	tests := []struct {
		name  string
		input *string
		want  string
	}{
		{
			name:  "nil",
			input: nil,
			want:  "",
		},
		{
			name:  "empty string",
			input: ptrString(""),
			want:  "",
		},
		{
			name:  "normal string",
			input: ptrString("hello"),
			want:  "hello",
		},
		{
			name:  "string with spaces",
			input: ptrString("hello world"),
			want:  "hello world",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := formatOptionalString(tt.input)
			if got != tt.want {
				t.Errorf("formatOptionalString() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestFormatOptionalStringEscaped(t *testing.T) {
	tests := []struct {
		name  string
		input *string
		want  string
	}{
		{
			name:  "nil",
			input: nil,
			want:  "",
		},
		{
			name:  "normal string",
			input: ptrString("hello"),
			want:  "hello",
		},
		{
			name:  "string with tab",
			input: ptrString("hello\tworld"),
			want:  "hello\\tworld", // TSV format escapes tabs as literal \t
		},
		{
			name:  "string with newline",
			input: ptrString("hello\nworld"),
			want:  "hello\\nworld", // TSV format escapes newlines as literal \n
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := formatOptionalStringEscaped(tt.input)
			if got != tt.want {
				t.Errorf("formatOptionalStringEscaped() = %q, want %q", got, tt.want)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// helper functions for tests
// ---------------------------------------------------------------------------

func ptrFloat(f float64) *float64 {
	return &f
}

func ptrBool(b bool) *bool {
	return &b
}

func ptrString(s string) *string {
	return &s
}

// TestAlertPageSummary covers each wording of the page summary,
// including a total that a concurrent insert left below the page.
func TestAlertPageSummary(t *testing.T) {
	tests := []struct {
		name                 string
		shown, offset, total int
		want                 string
	}{
		{"all shown", 3, 0, 3, "Showing all 3 matching alerts (newest first)."},
		{"first page of more", 100, 0, 250,
			"Showing alerts 1-100 of 250 matching (newest first); more available - use offset=100 for next page."},
		{"middle page", 100, 100, 250,
			"Showing alerts 101-200 of 250 matching (newest first); more available - use offset=200 for next page."},
		{"last page", 50, 200, 250,
			"Showing alerts 201-250 of 250 matching (newest first); no more matching alerts."},
		{"stale total", 5, 10, 12,
			"Showing alerts 11-15 of 15 matching (newest first); no more matching alerts."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := alertPageSummary(tt.shown, tt.offset, tt.total); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// TestParseAlertHistoryWindow proves a relative or default time_start
// counts back from time_end when one is given and from now otherwise,
// that an absolute time_start is taken as given, and that an inverted
// window is refused.
func TestParseAlertHistoryWindow(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	end := time.Date(2026, 11, 21, 19, 0, 0, 0, time.UTC)
	endStr := end.Format(time.RFC3339)

	tests := []struct {
		name      string
		args      map[string]any
		wantStart time.Time
		wantEnd   *time.Time
		wantErr   string
	}{
		{name: "no arguments", args: map[string]any{},
			wantStart: now.Add(-7 * 24 * time.Hour)},
		{name: "relative start without end counts from now",
			args:      map[string]any{"time_start": "24h"},
			wantStart: now.Add(-24 * time.Hour)},
		{name: "relative start with older end counts from end",
			args:      map[string]any{"time_start": "24h", "time_end": endStr},
			wantStart: end.Add(-24 * time.Hour), wantEnd: &end},
		{name: "relative days with end counts from end",
			args:      map[string]any{"time_start": "7d", "time_end": endStr},
			wantStart: end.Add(-7 * 24 * time.Hour), wantEnd: &end},
		{name: "default start with end counts from end",
			args:      map[string]any{"time_end": endStr},
			wantStart: end.Add(-7 * 24 * time.Hour), wantEnd: &end},
		{name: "absolute start with end",
			args:      map[string]any{"time_start": "2026-11-21T17:00:00Z", "time_end": endStr},
			wantStart: time.Date(2026, 11, 21, 17, 0, 0, 0, time.UTC), wantEnd: &end},
		{name: "empty end is no end",
			args:      map[string]any{"time_start": "1h", "time_end": ""},
			wantStart: now.Add(-time.Hour)},
		{name: "absolute end before absolute start",
			args:    map[string]any{"time_start": "2026-11-21T20:00:00Z", "time_end": endStr},
			wantErr: "time_end must not be before time_start (2026-11-21T20:00:00Z)"},
		{name: "negative relative start lands after end",
			args:    map[string]any{"time_start": "-1h", "time_end": endStr},
			wantErr: "time_end must not be before time_start"},
		{name: "malformed start",
			args:    map[string]any{"time_start": "yesterday"},
			wantErr: "Invalid 'time_start' parameter"},
		{name: "malformed end",
			args:    map[string]any{"time_end": "24h"},
			wantErr: "Invalid 'time_end' parameter"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start, gotEnd, resp, err := parseAlertHistoryWindow(tt.args, now)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tt.wantErr != "" {
				if resp == nil || !resp.IsError {
					t.Fatalf("want error %q, got start=%v end=%v", tt.wantErr, start, gotEnd)
				}
				if text := responseText(*resp); !strings.Contains(text, tt.wantErr) {
					t.Errorf("error %q lacks %q", text, tt.wantErr)
				}
				return
			}
			if resp != nil {
				t.Fatalf("unexpected tool error: %s", responseText(*resp))
			}
			if start == nil || !start.Equal(tt.wantStart) {
				t.Errorf("start = %v, want %v", start, tt.wantStart)
			}
			switch {
			case tt.wantEnd == nil && gotEnd != nil:
				t.Errorf("end = %v, want none", gotEnd)
			case tt.wantEnd != nil && (gotEnd == nil || !gotEnd.Equal(*tt.wantEnd)):
				t.Errorf("end = %v, want %v", gotEnd, tt.wantEnd)
			}
		})
	}
}
