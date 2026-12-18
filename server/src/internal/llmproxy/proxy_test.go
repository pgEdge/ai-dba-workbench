/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package llmproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	pgllm "github.com/pgEdge/pgedge-go-llm-lib/llm"
	"github.com/pgEdge/pgedge-go-llm-lib/llm/provider/anthropic"
	"github.com/pgEdge/pgedge-go-llm-lib/llm/proxy"
	"golang.org/x/crypto/bcrypt"

	"github.com/pgedge/ai-workbench/pkg/llmsettings"

	"github.com/pgedge/ai-workbench/server/internal/auth"
	"github.com/pgedge/ai-workbench/server/internal/chat"
	"github.com/pgedge/ai-workbench/server/internal/config"
	"github.com/pgedge/ai-workbench/server/internal/memory"
	"github.com/pgedge/ai-workbench/server/internal/tracing"
)

// -----------------------------------------------------------------------
// Fake provider (registered globally, overriding "anthropic") for the
// end-to-end NewHandler round-trip test. It captures the dispatched
// ChatRequest so tests can assert the injected system prompt reached the
// provider layer.
// -----------------------------------------------------------------------

type fakeProvider struct {
	mu      sync.Mutex
	chatReq *pgllm.ChatRequest
}

var (
	fakeMu       sync.Mutex
	fakeInstance *fakeProvider
)

func setFake(f *fakeProvider) {
	fakeMu.Lock()
	defer fakeMu.Unlock()
	fakeInstance = f
}

func init() {
	// Override the "anthropic" provider with a test double so the proxy's
	// per-request constructor returns our capturing fake.
	pgllm.RegisterProvider("anthropic", func(_ pgllm.Options) (pgllm.Client, error) {
		fakeMu.Lock()
		defer fakeMu.Unlock()
		if fakeInstance == nil {
			return nil, errors.New("fake provider not initialized; call setFake() first")
		}
		return fakeInstance, nil
	})
}

func (f *fakeProvider) Chat(_ context.Context, req pgllm.ChatRequest) (*pgllm.ChatResponse, error) {
	f.mu.Lock()
	captured := req
	f.chatReq = &captured
	f.mu.Unlock()
	return &pgllm.ChatResponse{
		Content:    []pgllm.ContentBlock{{Type: pgllm.BlockText, Text: "hi"}},
		StopReason: pgllm.StopReasonEndTurn,
	}, nil
}

func (f *fakeProvider) capturedRequest() *pgllm.ChatRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.chatReq
}

func (f *fakeProvider) ChatStream(context.Context, pgllm.ChatRequest) (*pgllm.Stream, error) {
	return nil, pgllm.ErrNotSupported
}
func (f *fakeProvider) Embed(context.Context, string) ([]float64, error) {
	return nil, pgllm.ErrNotSupported
}
func (f *fakeProvider) EmbedBatch(context.Context, []string) ([][]float64, error) {
	return nil, pgllm.ErrNotSupported
}
func (f *fakeProvider) Rerank(context.Context, pgllm.RerankRequest) (*pgllm.RerankResponse, error) {
	return nil, pgllm.ErrNotSupported
}
func (f *fakeProvider) EmbedMultimodal(context.Context, pgllm.MultimodalEmbedRequest) ([][]float64, error) {
	return nil, pgllm.ErrNotSupported
}
func (f *fakeProvider) Decide(context.Context, pgllm.DecisionRequest) (*pgllm.DecisionResponse, error) {
	return nil, pgllm.ErrNotSupported
}
func (f *fakeProvider) ListModels(context.Context, ...pgllm.ListModelsOption) ([]string, error) {
	return []string{"claude-test"}, nil
}
func (f *fakeProvider) ListModelsWithMetadata(context.Context, ...pgllm.ListModelsOption) ([]pgllm.ModelInfo, error) {
	return []pgllm.ModelInfo{{ID: "claude-test"}}, nil
}
func (f *fakeProvider) Provider() string           { return "anthropic" }
func (f *fakeProvider) Model() string              { return "claude-test" }
func (f *fakeProvider) Usage() pgllm.TokenUsage    { return pgllm.TokenUsage{} }
func (f *fakeProvider) ResetUsage()                {}
func (f *fakeProvider) Ping(context.Context) error { return nil }

// -----------------------------------------------------------------------
// Auth store helper
// -----------------------------------------------------------------------

func newTestAuthStore(t *testing.T) *auth.AuthStore {
	t.Helper()
	tmpDir, err := os.MkdirTemp("", "llmproxy-authn-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	store, err := auth.NewAuthStore(tmpDir, 0, 0, auth.AuditKeyForTesting())
	if err != nil {
		os.RemoveAll(tmpDir)
		t.Fatalf("failed to create auth store: %v", err)
	}
	store.SetBcryptCostForTesting(t, bcrypt.MinCost)
	t.Cleanup(func() {
		store.Close()
		os.RemoveAll(tmpDir)
	})
	return store
}

// sessionTokenFor creates a user and returns a valid session token.
func sessionTokenFor(t *testing.T, store *auth.AuthStore, username string) string {
	t.Helper()
	if err := store.CreateUser(username, "Testpass1234", "test note", "Test User", ""); err != nil {
		t.Fatalf("failed to create user %q: %v", username, err)
	}
	token, _, err := store.AuthenticateUser(username, "Testpass1234")
	if err != nil {
		t.Fatalf("failed to authenticate %q: %v", username, err)
	}
	return token
}

// -----------------------------------------------------------------------
// buildProviders gating
// -----------------------------------------------------------------------

func TestBuildProviders_Gating(t *testing.T) {
	tests := []struct {
		name string
		cfg  *Config
		want []string
	}{
		{"none", &Config{}, nil},
		{"anthropic key", &Config{AnthropicAPIKey: "k"}, []string{"anthropic"}},
		{"openai key", &Config{OpenAIAPIKey: "k"}, []string{"openai"}},
		{"openai baseurl only", &Config{OpenAIBaseURL: "http://x"}, []string{"openai"}},
		{"gemini key", &Config{GeminiAPIKey: "k"}, []string{"gemini"}},
		{"ollama url", &Config{OllamaURL: "http://x"}, []string{"ollama"}},
		{
			"all",
			&Config{AnthropicAPIKey: "k", OpenAIAPIKey: "k", GeminiAPIKey: "k", OllamaURL: "http://x"},
			[]string{"anthropic", "gemini", "ollama", "openai"},
		},
		{
			"anthropic key empty but baseurl set is not enough",
			&Config{AnthropicBaseURL: "http://x"},
			nil,
		},
		{
			"gemini baseurl alone is not enough",
			&Config{GeminiBaseURL: "http://x"},
			nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.cfg.buildProviders()
			if len(got) != len(tt.want) {
				t.Fatalf("expected providers %v, got keys %v", tt.want, keys(got))
			}
			for _, name := range tt.want {
				if _, ok := got[name]; !ok {
					t.Errorf("expected provider %q to be configured", name)
				}
			}
		})
	}
}

func keys(m map[string]pgllm.Options) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestProviderOptions_DefaultsAndHeaders(t *testing.T) {
	cfg := &Config{
		Model:       "claude-test",
		MaxTokens:   2048,
		Temperature: pgllm.Float(0.5),
		LLMConfig:   &config.LLMConfig{TimeoutSeconds: 30},
	}
	opts := cfg.providerOptions("anthropic", "key", "http://base")
	if opts.APIKey != "key" {
		t.Errorf("expected APIKey 'key', got %q", opts.APIKey)
	}
	if opts.Model != "claude-test" {
		t.Errorf("expected Model 'claude-test', got %q", opts.Model)
	}
	if opts.BaseURL != "http://base" {
		t.Errorf("expected BaseURL 'http://base', got %q", opts.BaseURL)
	}
	if opts.MaxTokens == nil || *opts.MaxTokens != 2048 {
		t.Errorf("expected MaxTokens 2048, got %v", opts.MaxTokens)
	}
	if opts.Temperature == nil || *opts.Temperature != 0.5 {
		t.Errorf("expected Temperature 0.5, got %v", opts.Temperature)
	}
	if opts.RequestTimeout.Seconds() != 30 {
		t.Errorf("expected 30s timeout, got %v", opts.RequestTimeout)
	}
}

// TestProviderOptions_Temperature guards issue #551: an explicit
// temperature of 0 must reach the provider options, whilst a nil
// temperature leaves the provider default in place.
func TestProviderOptions_Temperature(t *testing.T) {
	tests := []struct {
		name string
		temp *float64
		want *float64
	}{
		{name: "nil leaves provider default", temp: nil, want: nil},
		{name: "explicit zero is sent", temp: pgllm.Float(0), want: pgllm.Float(0)},
		{name: "non-zero is sent", temp: pgllm.Float(0.7), want: pgllm.Float(0.7)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &Config{Model: "m", Temperature: tt.temp}
			opts := cfg.providerOptions("anthropic", "key", "http://base")
			switch {
			case tt.want == nil && opts.Temperature != nil:
				t.Errorf("expected nil Temperature, got %v", *opts.Temperature)
			case tt.want != nil && (opts.Temperature == nil || *opts.Temperature != *tt.want):
				t.Errorf("expected Temperature %v, got %v", *tt.want, opts.Temperature)
			}
		})
	}
}

// -----------------------------------------------------------------------
// authorize
// -----------------------------------------------------------------------

func TestAuthorize_PublicPaths(t *testing.T) {
	cfg := &Config{} // no auth store needed for public paths
	for _, path := range []string{
		"/api/v1/llm/providers",
		"/api/v1/llm/models",
		"/api/v1/llm/health",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if err := cfg.authorize(req); err != nil {
			t.Errorf("expected public path %q to be allowed, got %v", path, err)
		}
	}
}

func TestAuthorize_MissingToken(t *testing.T) {
	store := newTestAuthStore(t)
	cfg := &Config{AuthStore: store}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/llm/chat", nil)
	err := cfg.authorize(req)
	if err == nil {
		t.Fatal("expected error for missing token")
	}
	var ae *proxy.AuthError
	if !errors.As(err, &ae) {
		t.Fatalf("expected *proxy.AuthError, got %T", err)
	}
	if ae.HTTPStatus() != http.StatusUnauthorized {
		t.Errorf("expected 401, got %d", ae.HTTPStatus())
	}
}

func TestAuthorize_InvalidToken(t *testing.T) {
	store := newTestAuthStore(t)
	cfg := &Config{AuthStore: store}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/llm/chat", nil)
	req.Header.Set("Authorization", "Bearer bogus")
	err := cfg.authorize(req)
	var ae *proxy.AuthError
	if !errors.As(err, &ae) {
		t.Fatalf("expected *proxy.AuthError, got %T (%v)", err, err)
	}
	if ae.HTTPStatus() != http.StatusUnauthorized {
		t.Errorf("expected 401, got %d", ae.HTTPStatus())
	}
}

func TestAuthorize_ValidTokenAttachesContext(t *testing.T) {
	store := newTestAuthStore(t)
	token := sessionTokenFor(t, store, "alice")
	cfg := &Config{AuthStore: store}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/llm/chat", nil)
	req.Header.Set("Authorization", "Bearer "+token)

	if err := cfg.authorize(req); err != nil {
		t.Fatalf("expected success, got %v", err)
	}
	// The attached context must be readable on the same request object,
	// since the proxy reuses it for TransformRequest.
	if got := auth.GetUsernameFromContext(req.Context()); got != "alice" {
		t.Errorf("expected username 'alice' on request context, got %q", got)
	}
	if got := auth.GetUserIDFromContext(req.Context()); got <= 0 {
		t.Errorf("expected positive user ID on request context, got %d", got)
	}
}

// authorizeAttacksChatPath confirms that a /chat path is never matched by
// the public-suffix checks (no auth bypass).
func TestAuthorize_ChatRequiresAuth(t *testing.T) {
	store := newTestAuthStore(t)
	cfg := &Config{AuthStore: store}
	for _, path := range []string{
		"/api/v1/llm/chat",
		"/api/v1/llm/chat/stream",
		"/api/v1/llm/embed",
		"/api/v1/llm/rerank",
	} {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		if err := cfg.authorize(req); err == nil {
			t.Errorf("expected auth required for %q, got nil error", path)
		}
	}
}

// -----------------------------------------------------------------------
// transformRequest
// -----------------------------------------------------------------------

// withIdentity returns a request whose context carries the given user
// identity, simulating a successful authorize.
func withIdentity(username string, userID int64) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/llm/chat", nil)
	ctx := context.WithValue(req.Context(), auth.UsernameContextKey, username)
	ctx = context.WithValue(ctx, auth.UserIDContextKey, userID)
	return req.WithContext(ctx)
}

func TestTransformRequest_DefaultSystemPromptApplied(t *testing.T) {
	cfg := &Config{} // no stores
	req := httptest.NewRequest(http.MethodPost, "/api/v1/llm/chat", nil)
	llmReq := &pgllm.ChatRequest{}
	if err := cfg.transformRequest(req, llmReq); err != nil {
		t.Fatalf("transformRequest error: %v", err)
	}
	if llmReq.SystemPrompt != chat.SystemPrompt {
		t.Errorf("expected default Ellie system prompt to be applied")
	}
}

func TestTransformRequest_PreservesProvidedSystemPrompt(t *testing.T) {
	cfg := &Config{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/llm/chat", nil)
	llmReq := &pgllm.ChatRequest{SystemPrompt: "custom prompt"}
	if err := cfg.transformRequest(req, llmReq); err != nil {
		t.Fatalf("transformRequest error: %v", err)
	}
	if !strings.HasPrefix(llmReq.SystemPrompt, "custom prompt") {
		t.Errorf("expected provided prompt to be preserved as the base, got %q", llmReq.SystemPrompt)
	}
}

func TestTransformRequest_CompactDescriptions(t *testing.T) {
	cfg := &Config{
		UseCompactDescriptions: true,
		CompactDescriptions:    map[string]string{"query": "compact desc"},
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/llm/chat", nil)
	llmReq := &pgllm.ChatRequest{
		Tools: []pgllm.Tool{
			{Name: "query", Description: "full desc"},
			{Name: "other", Description: "other desc"},
		},
	}
	if err := cfg.transformRequest(req, llmReq); err != nil {
		t.Fatalf("transformRequest error: %v", err)
	}
	if llmReq.Tools[0].CompactDescription != "compact desc" {
		t.Errorf("expected compact description set on 'query', got %q", llmReq.Tools[0].CompactDescription)
	}
	if llmReq.Tools[1].CompactDescription != "" {
		t.Errorf("expected no compact description for unmapped tool, got %q", llmReq.Tools[1].CompactDescription)
	}
	if llmReq.ToolDescriptions != pgllm.ToolDescriptionCompact {
		t.Errorf("expected ToolDescriptionCompact mode, got %q", llmReq.ToolDescriptions)
	}
}

func TestTransformRequest_UserContextInjection(t *testing.T) {
	store := newTestAuthStore(t)
	// Create user and resolve its ID.
	if err := store.CreateUser("bob", "Testpass1234", "bob note", "Bob", ""); err != nil {
		t.Fatalf("failed to create user: %v", err)
	}
	user, err := store.GetUser("bob")
	if err != nil || user == nil {
		t.Fatalf("failed to fetch user: %v", err)
	}

	cfg := &Config{AuthStore: store}
	req := withIdentity("bob", user.ID)
	llmReq := &pgllm.ChatRequest{}
	if err := cfg.transformRequest(req, llmReq); err != nil {
		t.Fatalf("transformRequest error: %v", err)
	}
	if !strings.Contains(llmReq.SystemPrompt, "<current-user>") {
		t.Errorf("expected user-context block in system prompt, got %q", llmReq.SystemPrompt)
	}
	if !strings.Contains(llmReq.SystemPrompt, "Username: bob") {
		t.Errorf("expected username in user-context block, got %q", llmReq.SystemPrompt)
	}
	// Default Ellie prompt should be the base.
	if !strings.HasPrefix(llmReq.SystemPrompt, chat.SystemPrompt) {
		t.Errorf("expected Ellie prompt as base before user context")
	}
}

// TestTransformRequest_MemoryThenUserContextOrder verifies that pinned
// memory wraps the base BEFORE the user-context block, matching the old
// HandleChat ordering. Requires a local Postgres via
// TEST_AI_WORKBENCH_SERVER; skipped when unset.
func TestTransformRequest_MemoryThenUserContextOrder(t *testing.T) {
	dsn := os.Getenv("TEST_AI_WORKBENCH_SERVER")
	if dsn == "" {
		t.Skip("TEST_AI_WORKBENCH_SERVER not set; skipping memory-injection DB test")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("failed to connect to test DB: %v", err)
	}
	defer pool.Close()

	// Minimal chat_memories table scoped to this test.
	if _, err := pool.Exec(ctx, `DROP TABLE IF EXISTS chat_memories`); err != nil {
		t.Fatalf("failed to drop table: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		CREATE TABLE chat_memories (
			id          BIGSERIAL PRIMARY KEY,
			username    TEXT NOT NULL,
			scope       TEXT NOT NULL,
			category    TEXT NOT NULL,
			content     TEXT NOT NULL,
			pinned      BOOLEAN NOT NULL DEFAULT FALSE,
			model_name  TEXT NOT NULL DEFAULT '',
			created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
			updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
		)`); err != nil {
		t.Fatalf("failed to create table: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DROP TABLE IF EXISTS chat_memories`)
	})
	if _, err := pool.Exec(ctx,
		`INSERT INTO chat_memories (username, scope, category, content, pinned)
		 VALUES ($1, 'user', 'pref', 'prefers concise answers', TRUE)`,
		"carol"); err != nil {
		t.Fatalf("failed to insert memory: %v", err)
	}

	store := newTestAuthStore(t)
	if err := store.CreateUser("carol", "Testpass1234", "", "Carol", ""); err != nil {
		t.Fatalf("failed to create user: %v", err)
	}
	user, err := store.GetUser("carol")
	if err != nil || user == nil {
		t.Fatalf("failed to fetch user: %v", err)
	}

	cfg := &Config{
		AuthStore:   store,
		MemoryStore: memory.NewStore(pool),
	}
	req := withIdentity("carol", user.ID)
	llmReq := &pgllm.ChatRequest{}
	if err := cfg.transformRequest(req, llmReq); err != nil {
		t.Fatalf("transformRequest error: %v", err)
	}

	sp := llmReq.SystemPrompt
	memIdx := strings.Index(sp, "<user-stored-memories>")
	userIdx := strings.Index(sp, "<current-user>")
	if memIdx < 0 {
		t.Fatalf("expected memory block in system prompt, got %q", sp)
	}
	if userIdx < 0 {
		t.Fatalf("expected user-context block in system prompt, got %q", sp)
	}
	if memIdx > userIdx {
		t.Errorf("expected memory block BEFORE user-context block (memIdx=%d userIdx=%d)", memIdx, userIdx)
	}
	if !strings.Contains(sp, "prefers concise answers") {
		t.Errorf("expected memory content in prompt, got %q", sp)
	}
}

// -----------------------------------------------------------------------
// applyMemoryContext / applyUserContext guard branches
//
// These exercise the early-return guards in the two injection helpers that
// the happy-path transformRequest tests above do not reach, keeping each
// helper at or above the project's 90% line-coverage floor.
// -----------------------------------------------------------------------

func TestApplyMemoryContext_NilStore(t *testing.T) {
	cfg := &Config{} // MemoryStore is nil
	out := cfg.applyMemoryContext(context.Background(), "base")
	if out != "base" {
		t.Errorf("expected base unchanged when MemoryStore is nil, got %q", out)
	}
}

func TestApplyMemoryContext_NoUsername(t *testing.T) {
	// A non-nil store but no username in context must return base without
	// touching the store (GetPinned is never called).
	cfg := &Config{MemoryStore: memory.NewStore(nil)}
	out := cfg.applyMemoryContext(context.Background(), "base")
	if out != "base" {
		t.Errorf("expected base unchanged when context carries no username, got %q", out)
	}
}

// TestApplyMemoryContext_DBPaths covers the GetPinned error path and the
// empty-result path. It needs a live Postgres via TEST_AI_WORKBENCH_SERVER
// and is skipped when that is unset.
func TestApplyMemoryContext_DBPaths(t *testing.T) {
	dsn := os.Getenv("TEST_AI_WORKBENCH_SERVER")
	if dsn == "" {
		t.Skip("TEST_AI_WORKBENCH_SERVER not set; skipping memory-context DB test")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("failed to connect to test DB: %v", err)
	}
	defer pool.Close()

	cfg := &Config{MemoryStore: memory.NewStore(pool)}
	userCtx := context.WithValue(ctx, auth.UsernameContextKey, "nobody")

	// Error path: with no chat_memories table present, GetPinned fails and
	// the helper logs a warning and returns base unchanged.
	if _, err := pool.Exec(ctx, `DROP TABLE IF EXISTS chat_memories`); err != nil {
		t.Fatalf("failed to drop table: %v", err)
	}
	if out := cfg.applyMemoryContext(userCtx, "base"); out != "base" {
		t.Errorf("expected base unchanged on GetPinned error, got %q", out)
	}

	// Empty-result path: table exists but the user has no pinned memories.
	if _, err := pool.Exec(ctx, `
		CREATE TABLE chat_memories (
			id          BIGSERIAL PRIMARY KEY,
			username    TEXT NOT NULL,
			scope       TEXT NOT NULL,
			category    TEXT NOT NULL,
			content     TEXT NOT NULL,
			pinned      BOOLEAN NOT NULL DEFAULT FALSE,
			model_name  TEXT NOT NULL DEFAULT '',
			created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
			updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
		)`); err != nil {
		t.Fatalf("failed to create table: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DROP TABLE IF EXISTS chat_memories`)
	})
	if out := cfg.applyMemoryContext(userCtx, "base"); out != "base" {
		t.Errorf("expected base unchanged when no pinned memories, got %q", out)
	}
}

func TestApplyUserContext_NilStore(t *testing.T) {
	cfg := &Config{} // AuthStore is nil
	out := cfg.applyUserContext(context.Background(), "base")
	if out != "base" {
		t.Errorf("expected base unchanged when AuthStore is nil, got %q", out)
	}
}

func TestApplyUserContext_NoIdentity(t *testing.T) {
	// AuthStore present but the context carries no identity: userID is 0,
	// so the helper returns base without a lookup.
	cfg := &Config{AuthStore: newTestAuthStore(t)}
	out := cfg.applyUserContext(context.Background(), "base")
	if out != "base" {
		t.Errorf("expected base unchanged when context carries no identity, got %q", out)
	}
}

func TestApplyUserContext_UserNotFound(t *testing.T) {
	// A positive userID and a username that does not exist in the store:
	// buildUserInfo returns nil, so the helper returns base unchanged.
	cfg := &Config{AuthStore: newTestAuthStore(t)}
	out := cfg.applyUserContext(withIdentity("ghost", 999).Context(), "base")
	if out != "base" {
		t.Errorf("expected base unchanged when user cannot be looked up, got %q", out)
	}
}

// -----------------------------------------------------------------------
// NewHandler end-to-end
// -----------------------------------------------------------------------

func TestNewHandler_ProvidersEndpointPublic(t *testing.T) {
	cfg := &Config{
		Provider:        "anthropic",
		Model:           "claude-test",
		AnthropicAPIKey: "test-key",
		OpenAIAPIKey:    "test-key",
	}
	h, err := NewHandler(cfg)
	if err != nil {
		t.Fatalf("NewHandler error: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/llm/providers", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 from public providers endpoint, got %d (%s)", w.Code, w.Body.String())
	}
	var resp proxy.ProvidersResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("failed to decode providers response: %v", err)
	}
	if len(resp.Providers) != 2 {
		t.Errorf("expected 2 configured providers, got %d", len(resp.Providers))
	}
}

func TestNewHandler_ChatRequiresAuth(t *testing.T) {
	store := newTestAuthStore(t)
	cfg := &Config{
		Provider:        "anthropic",
		Model:           "claude-test",
		AnthropicAPIKey: "test-key",
		AuthStore:       store,
	}
	h, err := NewHandler(cfg)
	if err != nil {
		t.Fatalf("NewHandler error: %v", err)
	}

	body, _ := json.Marshal(proxy.ChatRequest{
		Messages: []pgllm.Message{pgllm.UserText("hello")},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/llm/chat", bytes.NewReader(body))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated chat, got %d", w.Code)
	}
}

func TestNewHandler_ChatInjectsSystemPrompt(t *testing.T) {
	fake := &fakeProvider{}
	setFake(fake)
	t.Cleanup(func() { setFake(nil) })

	store := newTestAuthStore(t)
	token := sessionTokenFor(t, store, "dave")

	cfg := &Config{
		Provider:        "anthropic",
		Model:           "claude-test",
		AnthropicAPIKey: "test-key",
		AuthStore:       store,
	}
	h, err := NewHandler(cfg)
	if err != nil {
		t.Fatalf("NewHandler error: %v", err)
	}

	body, _ := json.Marshal(proxy.ChatRequest{
		Messages: []pgllm.Message{pgllm.UserText("hello")},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/llm/chat", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 from authed chat, got %d (%s)", w.Code, w.Body.String())
	}

	captured := fake.capturedRequest()
	if captured == nil {
		t.Fatal("provider never received a chat request")
	}
	// The injected Ellie prompt plus user-context must have reached the
	// provider, proving the authorize -> transformRequest context attach
	// propagated to the dispatched request.
	if !strings.HasPrefix(captured.SystemPrompt, chat.SystemPrompt) {
		t.Errorf("expected Ellie system prompt to reach provider, got %q", captured.SystemPrompt)
	}
	if !strings.Contains(captured.SystemPrompt, "Username: dave") {
		t.Errorf("expected user-context (Username: dave) to reach provider, got %q", captured.SystemPrompt)
	}

	// The response should carry the library wire contract.
	var resp proxy.ChatResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("failed to decode chat response: %v", err)
	}
	if len(resp.Content) != 1 || resp.Content[0].Text != "hi" {
		t.Errorf("unexpected response content: %+v", resp.Content)
	}
}

// -----------------------------------------------------------------------
// Tracing hooks
// -----------------------------------------------------------------------

// TestTracingHooks_DisabledNoPanic exercises the early-return guard in
// each hook when tracing is disabled. This is the default process state
// unless a prior test initialized the global tracer.
func TestTracingHooks_DisabledNoPanic(t *testing.T) {
	cfg := &Config{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/llm/chat", nil)

	cfg.onRequest(req, proxy.RequestInfo{
		RequestID: "rid",
		Request: &pgllm.ChatRequest{
			Messages: []pgllm.Message{pgllm.UserText("hi")},
		},
	})
	cfg.onResponse(req, proxy.ResponseInfo{
		RequestID: "rid",
		Response: &pgllm.ChatResponse{
			Content: []pgllm.ContentBlock{{Type: pgllm.BlockText, Text: "ok"}},
		},
	})
	cfg.onError(req, proxy.ErrorInfo{RequestID: "rid", Err: errors.New("boom")})

	// Nil-info branches must also be safe.
	cfg.onRequest(req, proxy.RequestInfo{})
	cfg.onResponse(req, proxy.ResponseInfo{})
	cfg.onError(req, proxy.ErrorInfo{})
}

// TestTracingHooks_Enabled drives the logging bodies of the hooks with
// tracing turned on. tracing.Initialize is sync.Once-gated, so the test
// resets the tracer before and after itself: each run then writes to its
// own trace file, including under go test -count=N.
func TestTracingHooks_Enabled(t *testing.T) {
	tracing.ResetForTesting()
	t.Cleanup(tracing.ResetForTesting)

	traceFile := t.TempDir() + "/trace.jsonl"
	if err := tracing.Initialize(traceFile); err != nil {
		t.Fatalf("failed to initialize tracer: %v", err)
	}
	if !tracing.IsEnabled() {
		t.Fatal("expected tracing to be enabled after Initialize")
	}

	cfg := &Config{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/llm/chat", nil)
	ctx := context.WithValue(req.Context(), auth.TokenHashContextKey, "hash123")
	req = req.WithContext(ctx)

	cfg.onRequest(req, proxy.RequestInfo{
		RequestID: "rid",
		Request: &pgllm.ChatRequest{
			Messages: []pgllm.Message{
				pgllm.UserText("a user prompt"),
				pgllm.AssistantText("ignored assistant text"),
			},
		},
	})
	// A non-zero upstream Duration must be threaded from ResponseInfo
	// into the tracer. The tracer records it as duration_ms, so a
	// 1500ms upstream call is expected to appear as "duration_ms":1500.
	cfg.onResponse(req, proxy.ResponseInfo{
		RequestID: "rid",
		Response: &pgllm.ChatResponse{
			Content: []pgllm.ContentBlock{{Type: pgllm.BlockText, Text: "the answer"}},
		},
		Duration: 1500 * time.Millisecond,
	})
	cfg.onError(req, proxy.ErrorInfo{RequestID: "rid", Err: errors.New("kaboom")})

	if err := tracing.Close(); err != nil {
		t.Fatalf("failed to close tracer: %v", err)
	}
	data, err := os.ReadFile(traceFile)
	if err != nil {
		t.Fatalf("failed to read trace file: %v", err)
	}
	out := string(data)
	if !strings.Contains(out, "a user prompt") {
		t.Errorf("expected user prompt in trace output")
	}
	if !strings.Contains(out, "the answer") {
		t.Errorf("expected LLM response in trace output")
	}
	if !strings.Contains(out, "kaboom") {
		t.Errorf("expected error in trace output")
	}
	// Prove the LLM-response duration was forwarded rather than the old
	// hardcoded zero: the response entry must carry the 1500ms value.
	if !strings.Contains(out, `"duration_ms":1500`) {
		t.Errorf("expected forwarded response duration_ms:1500 in trace output, got: %s", out)
	}
}

// -----------------------------------------------------------------------
// buildUserInfo with groups and admin permissions
// -----------------------------------------------------------------------

func TestBuildUserInfo_GroupsAndPermissions(t *testing.T) {
	store := newTestAuthStore(t)
	if err := store.CreateUser("erin", "Testpass1234", "erin note", "Erin", ""); err != nil {
		t.Fatalf("failed to create user: %v", err)
	}
	user, err := store.GetUser("erin")
	if err != nil || user == nil {
		t.Fatalf("failed to fetch user: %v", err)
	}

	groupID, err := store.CreateGroup("dbas", "Database admins")
	if err != nil {
		t.Fatalf("failed to create group: %v", err)
	}
	if err := store.AddUserToGroup(groupID, user.ID); err != nil {
		t.Fatalf("failed to add user to group: %v", err)
	}
	if err := store.GrantAdminPermission(groupID, "manage_users"); err != nil {
		t.Fatalf("failed to grant admin permission: %v", err)
	}

	info := buildUserInfo(store, user.ID, "erin")
	if info == nil {
		t.Fatal("expected non-nil UserInfo")
	}
	if info.Username != "erin" || info.DisplayName != "Erin" || info.Notes != "erin note" {
		t.Errorf("unexpected user fields: %+v", info)
	}
	if len(info.Groups) != 1 || info.Groups[0] != "dbas" {
		t.Errorf("expected group 'dbas', got %v", info.Groups)
	}
	if len(info.AdminPerms) != 1 || info.AdminPerms[0] != "manage_users" {
		t.Errorf("expected admin perm 'manage_users', got %v", info.AdminPerms)
	}
}

func TestBuildUserInfo_UnknownUser(t *testing.T) {
	store := newTestAuthStore(t)
	if info := buildUserInfo(store, 999, "nobody"); info != nil {
		t.Errorf("expected nil UserInfo for unknown user, got %+v", info)
	}
}

// -----------------------------------------------------------------------
// Model-name validation
// -----------------------------------------------------------------------

func TestIsValidModelName(t *testing.T) {
	longName := strings.Repeat("a", 257)
	tests := []struct {
		name  string
		model string
		want  bool
	}{
		// Valid model names: charset and length within bounds, no ".." substring.
		{"typical gemini name", "gemini-2.5-flash", true},
		{"typical anthropic name", "claude-sonnet-4-6", true},
		{"colon and slash allowed", "library/model:tag", true},
		{"single slash vendor/model", "vendor/model", true},
		{"single dot voyage", "voyage-3.5", true},
		{"single dot text-embedding", "text-embedding-3-small", true},
		{"single char", "a", true},
		{"exactly 256 chars", strings.Repeat("a", 256), true},

		// Invalid: empty or too long.
		{"empty is rejected by helper", "", false},
		{"exactly 257 chars", longName, false},

		// SECURITY: percent-encoded traversal is rejected because '%' is
		// outside the allowed charset; this is the vector that would decode
		// to a path separator at the upstream provider.
		{"percent-encoded traversal", "..%2f..%2fadmin", false},

		// SECURITY: literal ".." traversal is now rejected (VULN-001). The
		// characters '.' and '/' individually pass the charset check, but
		// any name containing the substring ".." is rejected to prevent
		// path-manipulation when the value is interpolated into a provider
		// URL (e.g. "/v1beta/models/{model}:generateContent").
		{"literal path traversal", "../../../../v1/admin", false},
		{"dotdot at start", "..%2f..%2fadmin", false},
		{"dotdot interior", "a..b", false},

		// Invalid: characters outside the allowed set.
		{"space", "gemini pro", false},
		{"control char", "gemini\n", false},
		{"backslash", "gemini\\pro", false},
		{"question mark", "model?foo=bar", false},
		{"unicode", "modèle", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isValidModelName(tt.model); got != tt.want {
				t.Errorf("isValidModelName(%q) = %v, want %v", tt.model, got, tt.want)
			}
		})
	}
}

// TestValidateModelMiddleware_RejectsUnsafeModel drives the middleware
// directly: an unsafe per-request model on a model-bearing endpoint is
// rejected with 400 before the wrapped handler ever runs.
func TestValidateModelMiddleware_RejectsUnsafeModel(t *testing.T) {
	var reached bool
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		w.WriteHeader(http.StatusOK)
	})
	h := validateModelMiddleware(next)

	body, _ := json.Marshal(proxy.ChatRequest{
		Model:    "..%2f..%2fadmin",
		Messages: []pgllm.Message{pgllm.UserText("hi")},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/llm/chat", bytes.NewReader(body))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if reached {
		t.Fatal("expected middleware to reject before reaching the wrapped handler")
	}
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unsafe model, got %d (%s)", w.Code, w.Body.String())
	}
	var resp proxy.ErrorResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("failed to decode error response: %v", err)
	}
	if !strings.Contains(resp.Error, "invalid model name") {
		t.Errorf("expected invalid-model-name error, got %q", resp.Error)
	}
}

// TestValidateModelMiddleware_RejectsOversizedBody verifies that a request
// body larger than maxChatBodySize is rejected with 413 rather than being
// silently truncated to the cap and processed. A LimitReader at exactly the
// cap would have truncated the body and let the wrapped handler run on the
// prefix; reading cap+1 bytes detects the overflow and rejects it.
func TestValidateModelMiddleware_RejectsOversizedBody(t *testing.T) {
	var reached bool
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		w.WriteHeader(http.StatusOK)
	})
	h := validateModelMiddleware(next)

	// Build a body that is comfortably larger than the cap. The model field
	// is valid; the rejection must be driven purely by the body size, not by
	// model validation.
	padding := strings.Repeat("a", maxChatBodySize+1024)
	body, _ := json.Marshal(proxy.ChatRequest{
		Model:    "gemini-1.5-pro",
		Messages: []pgllm.Message{pgllm.UserText(padding)},
	})
	if int64(len(body)) <= maxChatBodySize {
		t.Fatalf("test setup: body %d bytes is not over the cap %d", len(body), maxChatBodySize)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/llm/chat", bytes.NewReader(body))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if reached {
		t.Fatal("expected oversized body to be rejected before reaching the wrapped handler")
	}
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized body, got %d (%s)", w.Code, w.Body.String())
	}
	var resp proxy.ErrorResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("failed to decode error response: %v", err)
	}
	if !strings.Contains(resp.Error, "maximum allowed size") {
		t.Errorf("expected size-limit error, got %q", resp.Error)
	}
}

// TestValidateModelMiddleware_AcceptsBodyAtCap verifies that a body whose
// size is just under the cap is NOT rejected: the cap+1 read must not flag a
// within-limit body as oversized.
func TestValidateModelMiddleware_AcceptsBodyAtCap(t *testing.T) {
	var reached bool
	var gotBody []byte
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	})
	h := validateModelMiddleware(next)

	body, _ := json.Marshal(proxy.ChatRequest{
		Model:    "gemini-1.5-pro",
		Messages: []pgllm.Message{pgllm.UserText("hello")},
	})
	if int64(len(body)) > maxChatBodySize {
		t.Fatalf("test setup: body %d bytes unexpectedly exceeds cap %d", len(body), maxChatBodySize)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/llm/chat", bytes.NewReader(body))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if !reached {
		t.Fatal("expected within-cap body to reach the wrapped handler")
	}
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for within-cap body, got %d (%s)", w.Code, w.Body.String())
	}
	if !bytes.Equal(gotBody, body) {
		t.Errorf("body not restored intact for downstream handler")
	}
}

// TestValidateModelMiddleware_PassesValidAndEmptyModel confirms that a
// valid model and an omitted model (the operator default) both flow
// through to the wrapped handler with the body intact and re-readable.
func TestValidateModelMiddleware_PassesValidAndEmptyModel(t *testing.T) {
	cases := []struct {
		name  string
		model string
	}{
		{"valid model", "gemini-1.5-pro"},
		{"empty model uses default", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotBody []byte
			next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				gotBody = b
				w.WriteHeader(http.StatusOK)
			})
			h := validateModelMiddleware(next)

			body, _ := json.Marshal(proxy.ChatRequest{
				Model:    tc.model,
				Messages: []pgllm.Message{pgllm.UserText("hi")},
			})
			req := httptest.NewRequest(http.MethodPost, "/api/v1/llm/chat", bytes.NewReader(body))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)

			if w.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d (%s)", w.Code, w.Body.String())
			}
			// The wrapped handler must still see the original, intact body.
			if !bytes.Equal(gotBody, body) {
				t.Errorf("body not restored for downstream handler:\n got %s\nwant %s", gotBody, body)
			}
		})
	}
}

// TestValidateModelMiddleware_NonModelRoutesPassThrough verifies that GET
// discovery endpoints and unknown paths bypass model validation entirely,
// body untouched.
func TestValidateModelMiddleware_NonModelRoutesPassThrough(t *testing.T) {
	tests := []struct {
		name   string
		method string
		path   string
	}{
		{"GET providers", http.MethodGet, "/api/v1/llm/providers"},
		{"GET models", http.MethodGet, "/api/v1/llm/models"},
		{"POST unknown path", http.MethodPost, "/api/v1/llm/unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var reached bool
			next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				reached = true
				w.WriteHeader(http.StatusOK)
			})
			h := validateModelMiddleware(next)

			// A body with an unsafe model must NOT be inspected on these
			// routes, so the request still reaches the wrapped handler.
			body, _ := json.Marshal(modelEnvelope{Model: "..%2f..%2fadmin"})
			req := httptest.NewRequest(tt.method, tt.path, bytes.NewReader(body))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)

			if !reached {
				t.Fatal("expected non-model route to pass through to wrapped handler")
			}
			if w.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d", w.Code)
			}
		})
	}
}

// TestValidateModelMiddleware_MalformedBodyDeferredToProxy confirms a body
// that is not valid JSON is passed through (the proxy reports its own
// parse error) rather than being rejected as an invalid model.
func TestValidateModelMiddleware_MalformedBodyDeferredToProxy(t *testing.T) {
	var reached bool
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		// The proxy would re-read and reject; emulate a pass-through read.
		_, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	})
	h := validateModelMiddleware(next)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/llm/chat",
		bytes.NewReader([]byte("{not json")))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if !reached {
		t.Fatal("expected malformed body to be deferred to the wrapped handler")
	}
}

// errReadCloser is a request body whose Read always fails, used to drive
// the middleware's body-read error path.
type errReadCloser struct{}

func (errReadCloser) Read([]byte) (int, error) { return 0, errors.New("boom") }
func (errReadCloser) Close() error             { return nil }

// TestValidateModelMiddleware_BodyReadError confirms a body that fails to
// read is rejected with 400 and never reaches the wrapped handler.
func TestValidateModelMiddleware_BodyReadError(t *testing.T) {
	var reached bool
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		w.WriteHeader(http.StatusOK)
	})
	h := validateModelMiddleware(next)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/llm/chat", nil)
	req.Body = errReadCloser{}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if reached {
		t.Fatal("expected body-read failure to reject before the wrapped handler")
	}
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on body-read error, got %d", w.Code)
	}
}

// TestNewHandler_ChatRejectsUnsafeModel exercises the full round-trip: an
// authenticated chat request carrying a path-manipulating model is
// rejected with 400 by the wrapped handler before any provider call.
func TestNewHandler_ChatRejectsUnsafeModel(t *testing.T) {
	fake := &fakeProvider{}
	setFake(fake)
	t.Cleanup(func() { setFake(nil) })

	store := newTestAuthStore(t)
	token := sessionTokenFor(t, store, "frank")

	cfg := &Config{
		Provider:        "anthropic",
		Model:           "claude-test",
		AnthropicAPIKey: "test-key",
		AuthStore:       store,
	}
	h, err := NewHandler(cfg)
	if err != nil {
		t.Fatalf("NewHandler error: %v", err)
	}

	body, _ := json.Marshal(proxy.ChatRequest{
		Model:    "..%2f..%2fadmin",
		Messages: []pgllm.Message{pgllm.UserText("hello")},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/llm/chat", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unsafe model, got %d (%s)", w.Code, w.Body.String())
	}
	if fake.capturedRequest() != nil {
		t.Fatal("provider must not be reached for an unsafe model")
	}
}

func TestProviderOptions_NoLLMConfig(t *testing.T) {
	cfg := &Config{Model: "m"} // no LLMConfig -> no headers, no timeout
	opts := cfg.providerOptions("anthropic", "k", "")
	if opts.CustomHeaders != nil {
		t.Errorf("expected nil headers with no LLMConfig, got %v", opts.CustomHeaders)
	}
	if opts.RequestTimeout != 0 {
		t.Errorf("expected zero timeout with no LLMConfig, got %v", opts.RequestTimeout)
	}
	if opts.MaxTokens != nil {
		t.Errorf("expected nil MaxTokens when unset, got %v", opts.MaxTokens)
	}
}

// -----------------------------------------------------------------------
// BuildClientOptions — shared credential/options builder for the direct
// (non-proxy) analysis clients used by overview and server-info.
// -----------------------------------------------------------------------

// TestBuildClientOptions_ProviderCredentialSelection verifies that each
// provider branch selects the matching API key and base URL, that unknown
// providers select neither, and that the configured max-tokens is always
// applied along with the shared model.
func TestBuildClientOptions_ProviderCredentialSelection(t *testing.T) {
	cfg := &Config{
		Model:            "shared-model",
		AnthropicAPIKey:  "anthropic-key",
		AnthropicBaseURL: "http://anthropic",
		OpenAIAPIKey:     "openai-key",
		OpenAIBaseURL:    "http://openai",
		GeminiAPIKey:     "gemini-key",
		GeminiBaseURL:    "http://gemini",
		OllamaURL:        "http://ollama",
	}

	tests := []struct {
		provider    string
		wantAPIKey  string
		wantBaseURL string
	}{
		{"anthropic", "anthropic-key", "http://anthropic"},
		{"openai", "openai-key", "http://openai"},
		{"gemini", "gemini-key", "http://gemini"},
		{"ollama", "", "http://ollama"},
		{"unknown", "", ""},
	}

	for _, tc := range tests {
		t.Run(tc.provider, func(t *testing.T) {
			cfg.Provider = tc.provider
			cfg.MaxTokens = 1234
			opts := cfg.BuildClientOptions()
			if opts.APIKey != tc.wantAPIKey {
				t.Errorf("APIKey: got %q, want %q", opts.APIKey, tc.wantAPIKey)
			}
			if opts.BaseURL != tc.wantBaseURL {
				t.Errorf("BaseURL: got %q, want %q", opts.BaseURL, tc.wantBaseURL)
			}
			if opts.Model != "shared-model" {
				t.Errorf("Model: got %q, want %q", opts.Model, "shared-model")
			}
			if opts.MaxTokens == nil || *opts.MaxTokens != 1234 {
				t.Errorf("MaxTokens: got %v, want 1234", opts.MaxTokens)
			}
		})
	}
}

// TestBuildClientOptions_Temperature verifies that the analysis clients
// send a temperature only when one is configured, an explicit 0
// included, so models that reject temperature are not sent one.
func TestBuildClientOptions_Temperature(t *testing.T) {
	tests := []struct {
		name string
		temp *float64
		want *float64
	}{
		{name: "unset is omitted", temp: nil, want: nil},
		{name: "explicit zero is sent", temp: pgllm.Float(0), want: pgllm.Float(0)},
		{name: "non-zero is sent", temp: pgllm.Float(0.4), want: pgllm.Float(0.4)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &Config{Provider: "anthropic", Model: "m", Temperature: tt.temp}
			opts := cfg.BuildClientOptions()
			switch {
			case tt.want == nil && opts.Temperature != nil:
				t.Errorf("expected nil Temperature, got %v", *opts.Temperature)
			case tt.want != nil && (opts.Temperature == nil || *opts.Temperature != *tt.want):
				t.Errorf("expected Temperature %v, got %v", *tt.want, opts.Temperature)
			}
		})
	}
}

// TestBuildClientOptions_TimeoutAndHeaders verifies that a positive
// configured timeout is applied and that provider-specific custom headers
// are wired into the returned Options.
func TestBuildClientOptions_TimeoutAndHeaders(t *testing.T) {
	cfg := &Config{
		Provider:        "anthropic",
		Model:           "m",
		AnthropicAPIKey: "k",
		LLMConfig: &config.LLMConfig{
			TimeoutSeconds:         45,
			AnthropicCustomHeaders: map[string]string{"X-Test": "value"},
		},
	}
	opts := cfg.BuildClientOptions()
	if opts.RequestTimeout.Seconds() != 45 {
		t.Errorf("RequestTimeout: got %v, want 45s", opts.RequestTimeout)
	}
	if opts.CustomHeaders["X-Test"] != "value" {
		t.Errorf("CustomHeaders: got %v, want X-Test=value", opts.CustomHeaders)
	}
}

// TestBuildClientOptions_HeadersFromConfigFile loads a real YAML file
// through config.LoadConfig and checks that every custom header key in
// the llm section reaches the client options, for each provider. Before
// issue #754 was fixed, mergeConfig dropped all six header keys, so the
// file parsed cleanly and no header was ever sent.
func TestBuildClientOptions_HeadersFromConfigFile(t *testing.T) {
	for _, name := range []string{"LLM_CUSTOM_HEADERS", "LLM_ANTHROPIC_CUSTOM_HEADERS",
		"LLM_OPENAI_CUSTOM_HEADERS", "LLM_GEMINI_CUSTOM_HEADERS", "LLM_OLLAMA_CUSTOM_HEADERS"} {
		t.Setenv(name, "")
	}

	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "gateway-token")
	if err := os.WriteFile(tokenPath, []byte("token-from-file\n"), 0o600); err != nil {
		t.Fatalf("failed to write header file: %v", err)
	}

	configPath := filepath.Join(dir, "server.yaml")
	yamlContent := `
llm:
  custom_headers:
    X-Global: global-value
    X-Overridden: global-value
  custom_headers_files:
    X-Gateway-Token: ` + tokenPath + `
  anthropic_custom_headers:
    X-Provider: anthropic-value
    X-Overridden: anthropic-value
  openai_custom_headers:
    X-Provider: openai-value
    X-Overridden: openai-value
  gemini_custom_headers:
    X-Provider: gemini-value
    X-Overridden: gemini-value
  ollama_custom_headers:
    X-Provider: ollama-value
    X-Overridden: ollama-value
`
	if err := os.WriteFile(configPath, []byte(yamlContent), 0o600); err != nil {
		t.Fatalf("failed to write config file: %v", err)
	}

	cfg, err := config.LoadConfig(configPath, config.CLIFlags{ConfigFileSet: true, ConfigFile: configPath})
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}

	for _, provider := range []string{"anthropic", "openai", "gemini", "ollama"} {
		t.Run(provider, func(t *testing.T) {
			llmCfg := &Config{Provider: provider, Model: "m", LLMConfig: &cfg.LLM}
			got := llmCfg.BuildClientOptions().CustomHeaders
			want := map[string]string{
				"X-Global":        "global-value",
				"X-Gateway-Token": "token-from-file",
				"X-Provider":      provider + "-value",
				"X-Overridden":    provider + "-value",
			}
			if len(got) != len(want) {
				t.Errorf("CustomHeaders: got %v, want %v", got, want)
			}
			for k, v := range want {
				if got[k] != v {
					t.Errorf("CustomHeaders[%q]: got %q, want %q", k, got[k], v)
				}
			}
		})
	}
}

// TestBuildClientOptions_NoLLMConfig verifies the nil-LLMConfig guard: no
// headers are loaded and no timeout is applied, while the fallback
// max-tokens is still set and no temperature is.
func TestBuildClientOptions_NoLLMConfig(t *testing.T) {
	cfg := &Config{Provider: "openai", Model: "m", OpenAIAPIKey: "k"}
	opts := cfg.BuildClientOptions()
	if opts.CustomHeaders != nil {
		t.Errorf("expected nil headers with no LLMConfig, got %v", opts.CustomHeaders)
	}
	if opts.RequestTimeout != 0 {
		t.Errorf("expected zero timeout with no LLMConfig, got %v", opts.RequestTimeout)
	}
	if opts.MaxTokens == nil || *opts.MaxTokens != DefaultAnalysisMaxTokens {
		t.Errorf("MaxTokens: got %v, want %d", opts.MaxTokens, DefaultAnalysisMaxTokens)
	}
	if opts.Temperature != nil {
		t.Errorf("Temperature: got %v, want unset", *opts.Temperature)
	}
}

// TestBuildClientOptions_HeaderLoadErrorTreatedAsNoHeaders verifies that a
// header-loading failure (here, a header sourced from an unreadable file)
// is logged and treated as no headers so it never blocks analysis.
func TestBuildClientOptions_HeaderLoadErrorTreatedAsNoHeaders(t *testing.T) {
	cfg := &Config{
		Provider:        "anthropic",
		Model:           "m",
		AnthropicAPIKey: "k",
		LLMConfig: &config.LLMConfig{
			CustomHeadersFiles: map[string]string{
				"X-From-File": "/nonexistent/does/not/exist/header",
			},
		},
	}
	opts := cfg.BuildClientOptions()
	if opts.CustomHeaders != nil {
		t.Errorf("expected nil headers when header loading fails, got %v", opts.CustomHeaders)
	}
	if opts.APIKey != "k" {
		t.Errorf("APIKey: got %q, want %q", opts.APIKey, "k")
	}
}

// TestBuildClientOptions_ZeroTimeoutNotApplied verifies that a zero or
// unset TimeoutSeconds leaves RequestTimeout at the library default (0),
// matching the timeout-only-when-positive rule.
func TestBuildClientOptions_ZeroTimeoutNotApplied(t *testing.T) {
	cfg := &Config{
		Provider:        "anthropic",
		Model:           "m",
		AnthropicAPIKey: "k",
		LLMConfig:       &config.LLMConfig{TimeoutSeconds: 0},
	}
	opts := cfg.BuildClientOptions()
	if opts.RequestTimeout != 0 {
		t.Errorf("expected zero timeout when TimeoutSeconds=0, got %v", opts.RequestTimeout)
	}
}

// -----------------------------------------------------------------------
// AnalysisMaxTokens — output-token budget resolution for the analysis
// paths (see issue #399: a hardcoded 512-token cap starved reasoning
// models of the budget needed to emit a text block).
// -----------------------------------------------------------------------

// TestAnalysisMaxTokens verifies that a positive configured budget is
// honored and that an unset, zero, or negative budget falls back to
// DefaultAnalysisMaxTokens. A nil receiver is also exercised because the
// overview generator may hold a nil config when AI is disabled.
func TestAnalysisMaxTokens(t *testing.T) {
	tests := []struct {
		name string
		cfg  *Config
		want int
	}{
		{"configured value used", &Config{MaxTokens: 8192}, 8192},
		{"configured default value used", &Config{MaxTokens: 4096}, 4096},
		{"small configured value still honored", &Config{MaxTokens: 16}, 16},
		{"unset falls back", &Config{}, DefaultAnalysisMaxTokens},
		{"zero falls back", &Config{MaxTokens: 0}, DefaultAnalysisMaxTokens},
		{"negative falls back", &Config{MaxTokens: -1}, DefaultAnalysisMaxTokens},
		{"nil config falls back", nil, DefaultAnalysisMaxTokens},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.AnalysisMaxTokens(); got != tc.want {
				t.Errorf("AnalysisMaxTokens() = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestAnalysisMaxTokens_DefaultIsGenerousEnoughForReasoning guards the
// regression in issue #399: the fallback must leave a reasoning model room
// for both its thinking block and the answer, so it must be far above the
// old 512-token cap.
func TestAnalysisMaxTokens_DefaultIsGenerousEnoughForReasoning(t *testing.T) {
	const oldCap = 512
	if DefaultAnalysisMaxTokens <= oldCap {
		t.Fatalf("DefaultAnalysisMaxTokens = %d, want > %d",
			DefaultAnalysisMaxTokens, oldCap)
	}
}

// TestBuildClientOptions_MaxTokensResolution verifies that
// BuildClientOptions stamps the resolved budget onto the returned Options
// for both the configured and fallback cases, keeping the two analysis
// call sites in lock-step.
func TestBuildClientOptions_MaxTokensResolution(t *testing.T) {
	tests := []struct {
		name      string
		maxTokens int
		want      int
	}{
		{"configured", 2048, 2048},
		{"unset", 0, DefaultAnalysisMaxTokens},
		{"negative", -7, DefaultAnalysisMaxTokens},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{
				Provider:     "openai",
				Model:        "m",
				OpenAIAPIKey: "k",
				MaxTokens:    tc.maxTokens,
			}
			opts := cfg.BuildClientOptions()
			if opts.MaxTokens == nil || *opts.MaxTokens != tc.want {
				t.Errorf("MaxTokens: got %v, want %d", opts.MaxTokens, tc.want)
			}
		})
	}
}

// TestErrNoTextContentMessage verifies that the shared sentinel names the
// actionable cause so operators see why a summary is missing.
func TestErrNoTextContentMessage(t *testing.T) {
	msg := ErrNoTextContent.Error()
	for _, want := range []string{"no text content", "reasoning tokens", "llm.max_tokens"} {
		if !strings.Contains(msg, want) {
			t.Errorf("ErrNoTextContent message %q does not mention %q", msg, want)
		}
	}
}

// -----------------------------------------------------------------------
// Tool-result role normalization (issue #686)
// -----------------------------------------------------------------------

func TestNormalizeToolResultRoles(t *testing.T) {
	toolUse := pgllm.ContentBlock{
		Type:    pgllm.BlockToolUse,
		ToolUse: &pgllm.ToolUse{ID: "call_1", Name: "query_database", Input: json.RawMessage(`{}`)},
	}
	result1 := pgllm.ContentBlock{Type: pgllm.BlockToolResult, ToolUseID: "call_1", Text: "1"}
	result2 := pgllm.ContentBlock{Type: pgllm.BlockToolResult, ToolUseID: "call_2", Text: "err", IsError: true}
	text := pgllm.TextBlock("and also this")

	tests := []struct {
		name string
		in   []pgllm.Message
		want []pgllm.Message
	}{
		{
			name: "nil messages",
			in:   nil,
			want: []pgllm.Message{},
		},
		{
			name: "plain conversation unchanged",
			in:   []pgllm.Message{pgllm.UserText("hi"), pgllm.AssistantText("hello")},
			want: []pgllm.Message{pgllm.UserText("hi"), pgllm.AssistantText("hello")},
		},
		{
			name: "user message of tool results becomes tool role",
			in: []pgllm.Message{
				pgllm.UserText("run SELECT 1"),
				pgllm.AssistantBlocks(toolUse),
				pgllm.UserBlocks(result1, result2),
			},
			want: []pgllm.Message{
				pgllm.UserText("run SELECT 1"),
				pgllm.AssistantBlocks(toolUse),
				{Role: pgllm.RoleTool, Content: []pgllm.ContentBlock{result1, result2}},
			},
		},
		{
			name: "mixed user message is split with tool results first",
			in:   []pgllm.Message{pgllm.UserBlocks(text, result1)},
			want: []pgllm.Message{
				{Role: pgllm.RoleTool, Content: []pgllm.ContentBlock{result1}},
				pgllm.UserBlocks(text),
			},
		},
		{
			name: "existing tool role message unchanged",
			in:   []pgllm.Message{pgllm.ToolResultMessage("call_1", "1", false)},
			want: []pgllm.Message{pgllm.ToolResultMessage("call_1", "1", false)},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := normalizeToolResultRoles(tt.in)
			gotJSON, err := json.Marshal(got)
			if err != nil {
				t.Fatalf("marshal got: %v", err)
			}
			wantJSON, err := json.Marshal(tt.want)
			if err != nil {
				t.Fatalf("marshal want: %v", err)
			}
			if !bytes.Equal(gotJSON, wantJSON) {
				t.Errorf("normalizeToolResultRoles:\n got  %s\n want %s", gotJSON, wantJSON)
			}
		})
	}
}

// TestNewHandler_ToolResultsReachProviderAsToolRole posts the exact wire
// shape the web client's agentic loop sends (tool results in a user
// message) and asserts the provider receives them as a tool-role message,
// which the OpenAI provider requires (issue #686).
func TestNewHandler_ToolResultsReachProviderAsToolRole(t *testing.T) {
	fake := &fakeProvider{}
	setFake(fake)
	t.Cleanup(func() { setFake(nil) })

	store := newTestAuthStore(t)
	token := sessionTokenFor(t, store, "dave")

	h, err := NewHandler(&Config{
		Provider:        "anthropic",
		Model:           "claude-test",
		AnthropicAPIKey: "test-key",
		AuthStore:       store,
	})
	if err != nil {
		t.Fatalf("NewHandler error: %v", err)
	}

	body := `{"messages":[
		{"role":"user","content":[{"type":"text","text":"run SELECT 1"}]},
		{"role":"assistant","content":[{"type":"tool_use","tool_use":{"id":"call_1","name":"query_database","input":{}}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","text":"1"}]}
	]}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/llm/chat", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 from authed chat, got %d (%s)", w.Code, w.Body.String())
	}
	captured := fake.capturedRequest()
	if captured == nil {
		t.Fatal("provider never received a chat request")
	}
	if len(captured.Messages) != 3 {
		t.Fatalf("expected 3 messages at the provider, got %d", len(captured.Messages))
	}
	last := captured.Messages[2]
	if last.Role != pgllm.RoleTool {
		t.Errorf("expected tool results to reach the provider as role %q, got %q", pgllm.RoleTool, last.Role)
	}
	if len(last.Content) != 1 || last.Content[0].ToolUseID != "call_1" {
		t.Errorf("expected the call_1 tool result to be preserved, got %+v", last.Content)
	}
}

// -----------------------------------------------------------------------
// Request settings: reasoning effort, prompt caching and extra body
// (issue #726).
// -----------------------------------------------------------------------

func testRequestSettings() llmsettings.Settings {
	return llmsettings.Settings{
		ReasoningEffort: "medium",
		PromptCaching:   "auto",
		ExtraBody:       map[string]any{"prompt_cache_key": "ellie"},
	}
}

func assertRequestSettingsApplied(t *testing.T, opts pgllm.Options) {
	t.Helper()
	if opts.ReasoningEffort != pgllm.ReasoningEffortMedium {
		t.Errorf("ReasoningEffort: got %q, want medium", opts.ReasoningEffort)
	}
	if opts.PromptCaching != pgllm.PromptCachingAuto {
		t.Errorf("PromptCaching: got %q, want auto", opts.PromptCaching)
	}
	if opts.ExtraBody["prompt_cache_key"] != "ellie" {
		t.Errorf("ExtraBody: got %v, want prompt_cache_key=ellie", opts.ExtraBody)
	}
}

// TestProviderOptions_RequestSettings verifies that the operator's
// request settings become the client defaults of every proxy provider.
func TestProviderOptions_RequestSettings(t *testing.T) {
	for _, provider := range []string{"anthropic", "openai", "gemini", "ollama"} {
		t.Run(provider, func(t *testing.T) {
			cfg := &Config{Model: "m", RequestSettings: testRequestSettings()}
			assertRequestSettingsApplied(t, cfg.providerOptions(provider, "k", ""))
		})
	}
}

// TestBuildClientOptions_RequestSettings verifies that the analysis
// clients get the same request settings as the chat proxy.
func TestBuildClientOptions_RequestSettings(t *testing.T) {
	cfg := &Config{Provider: "openai", Model: "m", OpenAIAPIKey: "k", RequestSettings: testRequestSettings()}
	assertRequestSettingsApplied(t, cfg.BuildClientOptions())
}

// TestBuildClientOptions_NoRequestSettings verifies that an unset
// configuration leaves the request settings at the library's defaults.
func TestBuildClientOptions_NoRequestSettings(t *testing.T) {
	cfg := &Config{Provider: "openai", Model: "m", OpenAIAPIKey: "k"}
	opts := cfg.BuildClientOptions()
	if opts.ReasoningEffort != "" || opts.PromptCaching != "" || opts.ExtraBody != nil {
		t.Errorf("expected unset request settings, got effort=%q caching=%q extra=%v",
			opts.ReasoningEffort, opts.PromptCaching, opts.ExtraBody)
	}
}

// TestTransformRequest_PromptCaching verifies that the tool list and the
// system prompt are marked for Anthropic prompt caching only when
// prompt_caching is auto.
func TestTransformRequest_PromptCaching(t *testing.T) {
	tests := []struct {
		name      string
		caching   string
		tools     []pgllm.Tool
		wantExt   bool
		wantTools int
	}{
		{name: "auto with tools", caching: "auto", tools: []pgllm.Tool{{Name: "a"}, {Name: "b"}}, wantExt: true, wantTools: 1},
		{name: "auto without tools", caching: "auto", wantExt: true, wantTools: -1},
		{name: "off", caching: "off", tools: []pgllm.Tool{{Name: "a"}}},
		{name: "unset", tools: []pgllm.Tool{{Name: "a"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &Config{RequestSettings: llmsettings.Settings{PromptCaching: tt.caching}}
			req := httptest.NewRequest(http.MethodPost, "/api/v1/llm/chat", nil)
			llmReq := &pgllm.ChatRequest{Tools: tt.tools}
			if err := cfg.transformRequest(req, llmReq); err != nil {
				t.Fatalf("transformRequest error: %v", err)
			}
			if !tt.wantExt {
				if len(llmReq.Extensions) != 0 {
					t.Fatalf("expected no extensions, got %v", llmReq.Extensions)
				}
				return
			}
			if len(llmReq.Extensions) != 1 {
				t.Fatalf("expected one extension, got %v", llmReq.Extensions)
			}
			ext, ok := llmReq.Extensions[0].(anthropic.Extension)
			if !ok {
				t.Fatalf("expected an Anthropic extension, got %T", llmReq.Extensions[0])
			}
			if !ext.CacheSystem {
				t.Error("expected the system prompt to be marked for caching")
			}
			if ext.CacheToolsThrough != tt.wantTools {
				t.Errorf("CacheToolsThrough: got %d, want %d", ext.CacheToolsThrough, tt.wantTools)
			}
			if llmReq.SystemPrompt != chat.SystemPrompt {
				t.Error("expected the system prompt to be unchanged by caching")
			}
		})
	}
}

// TestProviderOptions_HeaderLoadErrorTreatedAsNoHeaders verifies that a
// header-loading failure in the proxy path is logged and treated as no
// headers, so the request settings and credentials still apply.
func TestProviderOptions_HeaderLoadErrorTreatedAsNoHeaders(t *testing.T) {
	cfg := &Config{
		Model: "m",
		LLMConfig: &config.LLMConfig{
			CustomHeadersFiles: map[string]string{
				"X-From-File": "/nonexistent/does/not/exist/header",
			},
		},
		RequestSettings: llmsettings.Settings{ReasoningEffort: "low"},
	}
	opts := cfg.providerOptions("anthropic", "k", "")
	if opts.CustomHeaders != nil {
		t.Errorf("expected nil headers when header loading fails, got %v", opts.CustomHeaders)
	}
	if opts.APIKey != "k" {
		t.Errorf("APIKey: got %q, want %q", opts.APIKey, "k")
	}
	if opts.ReasoningEffort != "low" {
		t.Errorf("ReasoningEffort: got %q, want low", opts.ReasoningEffort)
	}
}
