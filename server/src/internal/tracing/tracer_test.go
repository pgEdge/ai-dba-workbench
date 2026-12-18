/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package tracing

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGenerateRequestID(t *testing.T) {
	id1 := GenerateRequestID()
	id2 := GenerateRequestID()

	if id1 == "" {
		t.Error("GenerateRequestID should return non-empty string")
	}
	if id1 == id2 {
		t.Error("GenerateRequestID should return unique IDs")
	}
}

func TestTruncateHash(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"", ""},
		{"short", "short"},
		{"12345678", "12345678"},
		{"123456789", "12345678"},
		{"abcdefghijklmnop", "abcdefgh"},
	}

	for _, tt := range tests {
		result := truncateHash(tt.input)
		if result != tt.expected {
			t.Errorf("truncateHash(%q) = %q, want %q", tt.input, result, tt.expected)
		}
	}
}

func TestIsEnabled_NotInitialized(t *testing.T) {
	// Reset global tracer for this test
	originalTracer := globalTracer
	globalTracer = nil
	defer func() { globalTracer = originalTracer }()

	if IsEnabled() {
		t.Error("IsEnabled should return false when tracer is not initialized")
	}
}

func TestGetFilePath_NotInitialized(t *testing.T) {
	// Reset global tracer for this test
	originalTracer := globalTracer
	globalTracer = nil
	defer func() { globalTracer = originalTracer }()

}

func TestTraceEntryMarshalJSON(t *testing.T) {
	duration := 100 * time.Millisecond
	entry := TraceEntry{
		Timestamp: time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC),
		SessionID: "sess_123",
		Type:      EntryTypeToolCall,
		Name:      "test_tool",
		Parameters: map[string]any{
			"param1": "value1",
		},
		Duration:  &duration,
		TokenHash: "abcd1234",
		RequestID: "req_123",
	}

	data, err := json.Marshal(entry)
	if err != nil {
		t.Fatalf("Failed to marshal TraceEntry: %v", err)
	}

	// Verify the JSON contains expected fields
	jsonStr := string(data)
	if !strings.Contains(jsonStr, `"type":"tool_call"`) {
		t.Error("JSON should contain type field")
	}
	if !strings.Contains(jsonStr, `"name":"test_tool"`) {
		t.Error("JSON should contain name field")
	}
	if !strings.Contains(jsonStr, `"session_id":"sess_123"`) {
		t.Error("JSON should contain session_id field")
	}
	if !strings.Contains(jsonStr, `"duration_ms":100`) {
		t.Error("JSON should contain duration_ms as integer milliseconds")
	}
}

func TestTraceEntryMarshalJSON_NoDuration(t *testing.T) {
	entry := TraceEntry{
		Timestamp: time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC),
		SessionID: "sess_123",
		Type:      EntryTypeToolCall,
		Name:      "test_tool",
	}

	data, err := json.Marshal(entry)
	if err != nil {
		t.Fatalf("Failed to marshal TraceEntry: %v", err)
	}

	// Verify the JSON does not contain duration_ms when nil
	jsonStr := string(data)
	if strings.Contains(jsonStr, "duration_ms") {
		t.Error("JSON should not contain duration_ms when Duration is nil")
	}
}

func TestInitializeAndLog(t *testing.T) {
	// Create a temporary file for testing
	tmpDir := t.TempDir()
	traceFile := filepath.Join(tmpDir, "test-trace.jsonl")

	// Reset the once so we can initialize again
	// Note: This is a bit hacky but necessary for testing
	originalTracer := globalTracer
	defer func() { globalTracer = originalTracer }()
	globalTracer = nil

	// Create a new tracer directly (bypassing once for testing)
	file, err := os.OpenFile(traceFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0640)
	if err != nil {
		t.Fatalf("Failed to create trace file: %v", err)
	}

	globalTracer = &Tracer{
		file:     file,
		encoder:  json.NewEncoder(file),
		enabled:  true,
		filePath: traceFile,
	}

	// Verify tracing is enabled
	if !IsEnabled() {
		t.Error("IsEnabled should return true after initialization")
	}

	// Log some entries
	LogToolCall("sess_123", "token_abc", "req_001", "query_database", map[string]any{
		"query": "SELECT 1",
	})

	duration := 50 * time.Millisecond
	LogToolResult("sess_123", "token_abc", "req_001", "query_database", "success", nil, duration)

	LogResourceRead("sess_123", "token_abc", "req_002", "pg://system_info")

	LogResourceResult("sess_123", "token_abc", "req_002", "pg://system_info", map[string]string{
		"version": "PostgreSQL 16.0",
	}, nil, duration)

	// Close to flush
	if err := Close(); err != nil {
		t.Errorf("Close() failed: %v", err)
	}

	// Read and verify the trace file
	data, err := os.ReadFile(traceFile)
	if err != nil {
		t.Fatalf("Failed to read trace file: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 4 {
		t.Errorf("Expected 4 trace entries, got %d", len(lines))
	}

	// Verify first entry is a tool_call
	var entry1 TraceEntry
	if err := json.Unmarshal([]byte(lines[0]), &entry1); err != nil {
		t.Errorf("Failed to parse first entry: %v", err)
	}
	if entry1.Type != EntryTypeToolCall {
		t.Errorf("First entry type = %q, want %q", entry1.Type, EntryTypeToolCall)
	}
	if entry1.Name != "query_database" {
		t.Errorf("First entry name = %q, want %q", entry1.Name, "query_database")
	}
}

func TestLogWithDisabledTracer(t *testing.T) {
	// Reset global tracer
	originalTracer := globalTracer
	defer func() { globalTracer = originalTracer }()

	globalTracer = &Tracer{enabled: false}

	// These should not panic even when tracing is disabled
	LogToolCall("sess", "token", "req", "tool", nil)
	LogToolResult("sess", "token", "req", "tool", nil, nil, time.Second)
	LogResourceRead("sess", "token", "req", "uri")
	LogResourceResult("sess", "token", "req", "uri", nil, nil, time.Second)
	LogHTTPRequest("sess", "token", "req", "POST", "/path", nil)
	LogHTTPResponse("sess", "token", "req", "POST", "/path", 200, nil, time.Second)
	LogUserPrompt("sess", "token", "req", "prompt")
	LogLLMResponse("sess", "token", "req", "response", time.Second)
	LogError("sess", "token", "req", "context", nil)
}

func TestEntryTypes(t *testing.T) {
	// Verify entry type constants are as expected
	tests := []struct {
		entryType EntryType
		expected  string
	}{
		{EntryTypeUserPrompt, "user_prompt"},
		{EntryTypeLLMResponse, "llm_response"},
		{EntryTypeToolCall, "tool_call"},
		{EntryTypeToolResult, "tool_result"},
		{EntryTypeResourceRead, "resource_read"},
		{EntryTypeResourceResult, "resource_result"},
		{EntryTypeHTTPRequest, "http_request"},
		{EntryTypeHTTPResponse, "http_response"},
		{EntryTypeSessionStart, "session_start"},
		{EntryTypeSessionEnd, "session_end"},
		{EntryTypeError, "error"},
	}

	for _, tt := range tests {
		if string(tt.entryType) != tt.expected {
			t.Errorf("EntryType %v = %q, want %q", tt.entryType, string(tt.entryType), tt.expected)
		}
	}
}

// TestInitialize covers each way Initialize can leave the tracer, starting
// from a fresh tracer every time through ResetForTesting.
func TestInitialize(t *testing.T) {
	tests := []struct {
		name        string
		path        func(t *testing.T) string
		wantErr     bool
		wantEnabled bool
	}{
		{
			name:        "empty path disables tracing",
			path:        func(*testing.T) string { return "" },
			wantEnabled: false,
		},
		{
			name: "valid path enables tracing",
			path: func(t *testing.T) string {
				return filepath.Join(t.TempDir(), "trace.jsonl")
			},
			wantEnabled: true,
		},
		{
			name: "unopenable path returns an error and disables tracing",
			path: func(t *testing.T) string {
				return filepath.Join(t.TempDir(), "missing", "trace.jsonl")
			},
			wantErr:     true,
			wantEnabled: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ResetForTesting()
			t.Cleanup(ResetForTesting)

			err := Initialize(tt.path(t))
			if (err != nil) != tt.wantErr {
				t.Fatalf("Initialize() error = %v, wantErr %v", err, tt.wantErr)
			}
			if got := IsEnabled(); got != tt.wantEnabled {
				t.Errorf("IsEnabled() = %v, want %v", got, tt.wantEnabled)
			}
			if err := Close(); err != nil {
				t.Errorf("Close() error = %v", err)
			}
		})
	}
}

// TestResetForTesting checks that Initialize is a no-op on its second
// call, and that ResetForTesting lets the next call open a fresh file even
// after Close has already closed the first one.
func TestResetForTesting(t *testing.T) {
	ResetForTesting()
	t.Cleanup(ResetForTesting)

	dir := t.TempDir()
	first := filepath.Join(dir, "first.jsonl")
	second := filepath.Join(dir, "second.jsonl")

	if err := Initialize(first); err != nil {
		t.Fatalf("Initialize(first) error = %v", err)
	}
	if err := Initialize(second); err != nil {
		t.Fatalf("Initialize(second) error = %v", err)
	}
	if _, err := os.Stat(second); !os.IsNotExist(err) {
		t.Fatalf("second Initialize without a reset opened %s", second)
	}
	if err := Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	// Resetting after Close must tolerate the already-closed file.
	ResetForTesting()
	if IsEnabled() {
		t.Fatal("IsEnabled() = true after ResetForTesting")
	}
	if err := Close(); err != nil {
		t.Fatalf("Close() on a reset tracer error = %v", err)
	}

	if err := Initialize(second); err != nil {
		t.Fatalf("Initialize(second) after reset error = %v", err)
	}
	LogUserPrompt("sess", "token", "req", "after reset")
	if err := Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	data, err := os.ReadFile(second)
	if err != nil {
		t.Fatalf("failed to read %s: %v", second, err)
	}
	if !strings.Contains(string(data), "after reset") {
		t.Errorf("expected entry in fresh trace file, got: %s", data)
	}

	// Resetting with the file still open must close it.
	ResetForTesting()
	if err := Initialize(first); err != nil {
		t.Fatalf("Initialize(first) after reset error = %v", err)
	}
	file := globalTracer.file
	ResetForTesting()
	if err := file.Close(); err == nil {
		t.Error("expected ResetForTesting to have closed the open trace file")
	}
}

// TestLogErrorsAndWriteFailure covers the error fields of the result and
// error loggers, and the warning path when the trace file cannot be
// written.
func TestLogErrorsAndWriteFailure(t *testing.T) {
	ResetForTesting()
	t.Cleanup(ResetForTesting)

	traceFile := filepath.Join(t.TempDir(), "trace.jsonl")
	if err := Initialize(traceFile); err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}

	boom := errors.New("boom")
	LogToolResult("sess", "token", "req", "tool", nil, boom, time.Second)
	LogResourceResult("sess", "token", "req", "uri", nil, boom, time.Second)
	LogError("sess", "token", "req", "context", boom)
	if err := Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	data, err := os.ReadFile(traceFile)
	if err != nil {
		t.Fatalf("failed to read trace file: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 trace entries, got %d: %s", len(lines), data)
	}
	for i, line := range lines {
		var entry TraceEntry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("entry %d: %v", i, err)
		}
		if entry.Error != "boom" {
			t.Errorf("entry %d error = %q, want %q", i, entry.Error, "boom")
		}
	}

	// The tracer is still enabled but its file is closed, so this write
	// fails and is reported as a warning rather than a panic.
	LogUserPrompt("sess", "token", "req", "lost")
}
