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
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/pgedge/ai-workbench/pkg/crypto"
	"github.com/pgedge/ai-workbench/pkg/fileutil"
	"github.com/pgedge/ai-workbench/server/internal/api"
	"github.com/pgedge/ai-workbench/server/internal/auth"
	"github.com/pgedge/ai-workbench/server/internal/config"
	"github.com/pgedge/ai-workbench/server/internal/conversations"
	"github.com/pgedge/ai-workbench/server/internal/database"
	"github.com/pgedge/ai-workbench/server/internal/mcp"
	"github.com/pgedge/ai-workbench/server/internal/oidc"
	"github.com/pgedge/ai-workbench/server/internal/overview"
	"github.com/pgedge/ai-workbench/server/internal/prompts"
	"github.com/pgedge/ai-workbench/server/internal/resources"
	"github.com/pgedge/ai-workbench/server/internal/tools"
	"github.com/pgedge/ai-workbench/server/internal/tracing"
)

const (
	// Token cleanup configuration
	tokenCleanupInterval = 5 * time.Minute  // How often to check for expired tokens
	tokenCleanupTimeout  = 30 * time.Second // Max time allowed for cleanup operations
)

// Server holds all server components and manages their lifecycle
type Server struct {
	cfg           *config.Config
	authStore     *auth.AuthStore
	rateLimiter   *auth.RateLimiter
	datastore     *database.Datastore
	clientManager *database.ClientManager
	convStore     *conversations.Store
	mcpServer     *mcp.Server
	overviewGen   *overview.Generator
	overviewHub   *overview.Hub
	connPurger    *database.ConnectionPurger
	toolProvider  *tools.ContextAwareProvider
	ctx           context.Context
	cancel        context.CancelFunc
	dataDir       string
	debug         bool
	aiEnabled     bool

	// oidcProvider is nil whenever federated login is switched off. When
	// it is non-nil, oidcStateKey holds the 32-byte key the login state
	// cookie is sealed with.
	oidcProvider *oidc.Provider
	oidcStateKey []byte

	// handlerClosers holds cleanup functions for background resources
	// created while wiring HTTP handlers. SetupHandlers runs on the
	// HTTP server's goroutine, whereas Close may run from the signal
	// handler, so access is guarded by closersMu.
	closersMu      sync.Mutex
	handlerClosers []func()
	closersDrained bool
}

// registerHandlerCloser records a cleanup function to be run by Close.
// It is passed to SetupHandlers so that handlers owning background
// goroutines can hand that ownership back to the server, which is the
// only component that knows when the process is shutting down.
// A closer registered after Close has already drained the list runs
// immediately, because nothing else will ever run it; that ordering is
// possible because SetupHandlers runs lazily on the HTTP server's
// goroutine and can therefore still be wiring handlers when the signal
// handler calls Close.
func (s *Server) registerHandlerCloser(closer func()) {
	if closer == nil {
		return
	}

	s.closersMu.Lock()
	drained := s.closersDrained
	if !drained {
		s.handlerClosers = append(s.handlerClosers, closer)
	}
	s.closersMu.Unlock()

	// Run outside the lock, so a closer that itself registers another
	// closer cannot deadlock against closersMu.
	if drained {
		closer()
	}
}

// runHandlerClosers invokes every registered handler cleanup function
// and then clears the list, so a second Close is a no-op rather than a
// double stop. It also marks the list drained, so a closer arriving
// afterwards is run by registerHandlerCloser rather than dropped.
func (s *Server) runHandlerClosers() {
	s.closersMu.Lock()
	closers := s.handlerClosers
	s.handlerClosers = nil
	s.closersDrained = true
	s.closersMu.Unlock()

	for _, closer := range closers {
		closer()
	}
}

// ServerConfig holds configuration for creating a new server
type ServerConfig struct {
	Config        *config.Config
	DataDir       string
	ExecPath      string
	DefaultSecret string
	Debug         bool
}

// NewServer creates and initializes a new Server instance
func NewServer(sc *ServerConfig) (*Server, error) {
	s := &Server{
		cfg:     sc.Config,
		dataDir: sc.DataDir,
		debug:   sc.Debug,
	}

	// Create cancellable context for graceful shutdown
	s.ctx, s.cancel = context.WithCancel(context.Background())

	// Initialize all components
	if err := s.initTracing(); err != nil {
		return nil, err
	}

	if err := s.validateTLS(); err != nil {
		return nil, err
	}

	// The secret is loaded before the auth store rather than after it,
	// because the store hashes every audit row it writes under a key
	// derived from the secret and so cannot be opened without it.
	serverSecret, err := s.loadServerSecret()
	if err != nil {
		return nil, err
	}

	if err := s.initAuthStore(serverSecret); err != nil {
		return nil, err
	}

	if err := s.initRateLimiter(); err != nil {
		return nil, err
	}

	if err := s.initOIDC(serverSecret); err != nil {
		return nil, err
	}

	if err := s.initDatastore(serverSecret); err != nil {
		return nil, err
	}

	if err := s.initClientManager(); err != nil {
		return nil, err
	}

	if err := s.initMCPServer(); err != nil {
		return nil, err
	}

	if err := s.initConversationStore(); err != nil {
		// Non-fatal - just log warning
		fmt.Fprintf(os.Stderr, "WARNING: %v\n", err)
		fmt.Fprintf(os.Stderr, "         Conversation history will not be available\n")
	}

	s.startTokenCleanup()
	s.startOverviewGenerator()

	return s, nil
}

// initTracing initializes tracing if configured
func (s *Server) initTracing() error {
	if s.cfg.TraceFile != "" {
		if err := tracing.Initialize(s.cfg.TraceFile); err != nil {
			fmt.Fprintf(os.Stderr, "WARNING: Failed to initialize tracing: %v\n", err)
		} else {
			fmt.Fprintf(os.Stderr, "Tracing: ENABLED (file: %s)\n", s.cfg.TraceFile)
		}
	}
	return nil
}

// validateTLS verifies TLS files exist if HTTPS is enabled
func (s *Server) validateTLS() error {
	if !s.cfg.HTTP.TLS.Enabled {
		return nil
	}

	if _, err := os.Stat(s.cfg.HTTP.TLS.CertFile); err != nil {
		return fmt.Errorf("certificate file not found: %s", s.cfg.HTTP.TLS.CertFile)
	}
	if _, err := os.Stat(s.cfg.HTTP.TLS.KeyFile); err != nil {
		return fmt.Errorf("key file not found: %s", s.cfg.HTTP.TLS.KeyFile)
	}
	if s.cfg.HTTP.TLS.ChainFile != "" {
		if _, err := os.Stat(s.cfg.HTTP.TLS.ChainFile); err != nil {
			return fmt.Errorf("chain file not found: %s", s.cfg.HTTP.TLS.ChainFile)
		}
	}
	return nil
}

// initAuthStore initializes the authentication store. serverSecret is
// the secret loadServerSecret found; the audit chain key is derived
// from it, so an empty secret is refused here rather than allowed to
// produce a store whose first mutation fails.
func (s *Server) initAuthStore(serverSecret string) error {
	// Create data directory if it doesn't exist
	if err := os.MkdirAll(s.dataDir, 0750); err != nil {
		return fmt.Errorf("failed to create data directory: %w", err)
	}

	auditKey := auth.DeriveAuditKey(serverSecret)
	if len(auditKey) == 0 {
		return fmt.Errorf("cannot derive the audit chain key: the server secret is empty")
	}

	// Initialize auth store (SQLite database)
	var err error
	s.authStore, err = auth.NewAuthStore(
		s.dataDir,
		s.cfg.HTTP.Auth.MaxUserTokenDays,
		s.cfg.HTTP.Auth.MaxFailedAttemptsBeforeLockout(),
		auditKey,
	)
	if err != nil {
		return fmt.Errorf("failed to initialize auth store: %w", err)
	}

	// Log auth store status with creation indicator
	if s.authStore.Created {
		fmt.Fprintf(os.Stderr, "Auth store: %s (new database created)\n", s.authStore.Path())
	} else {
		userCount, tokenCount := s.authStore.GetCounts()
		fmt.Fprintf(os.Stderr, "Auth store: %s (%d user(s), %d token(s))\n",
			s.authStore.Path(), userCount, tokenCount)
	}

	userCount, tokenCount := s.authStore.GetCounts()
	if tokenCount == 0 && userCount == 0 {
		fmt.Fprintf(os.Stderr, "Note: No users or tokens configured. Create with:\n")
		fmt.Fprintf(os.Stderr, "  %s -add-user -username <name>\n", os.Args[0])
		fmt.Fprintf(os.Stderr, "  %s -add-token\n", os.Args[0])
	}

	// Register MCP privilege identifiers for RBAC
	registerMCPPrivileges(s.authStore)

	return nil
}

// initRateLimiter initializes the rate limiter for authentication
func (s *Server) initRateLimiter() error {
	s.rateLimiter = auth.NewRateLimiter(
		s.cfg.HTTP.Auth.RateLimitWindowMinutes,
		s.cfg.HTTP.Auth.RateLimitMaxAttempts,
	)
	fmt.Fprintf(os.Stderr, "Rate limiting enabled: %d attempts per %d minutes per IP\n",
		s.cfg.HTTP.Auth.RateLimitMaxAttempts, s.cfg.HTTP.Auth.RateLimitWindowMinutes)
	// Lockout is the only per-account protection against password guessing:
	// the rate limiter above is keyed on the client address, so it does
	// not stop guesses spread across many addresses, and is not shared
	// between replicas.
	// A deployment that has switched lockout off should say so out loud
	// at every start, in the same way an empty trusted proxy list does,
	// rather than leaving the operator to infer it from a line that is
	// simply absent.
	if maxFailed := s.cfg.HTTP.Auth.MaxFailedAttemptsBeforeLockout(); maxFailed > 0 {
		fmt.Fprintf(os.Stderr, "Account lockout enabled: %d failed attempts before lockout\n",
			maxFailed)
	} else {
		fmt.Fprintf(os.Stderr,
			"WARNING: http.auth.max_failed_attempts_before_lockout is 0, so account lockout is\n"+
				"         disabled and repeated password guesses against a single account are\n"+
				"         limited only per client address. Set it to a positive number of\n"+
				"         attempts unless lockout is deliberately switched off.\n")
	}
	// Without a trusted proxy list, every password login behind a reverse
	// proxy arrives with the proxy's address, so all clients share one
	// failure count; a successful login does not clear it, so a handful of
	// typos by anyone blocks password login for everyone until the window
	// passes. The OIDC warnings cover the federated endpoints, so this one
	// is printed whenever password login is enabled.
	if s.cfg.HTTP.Auth.LocalEnabled() && len(s.cfg.HTTP.TrustedProxies) == 0 {
		fmt.Fprintf(os.Stderr,
			"WARNING: http.trusted_proxies is empty. Behind a reverse proxy every client\n"+
				"         shares one count of failed password logins, so %d failures by anyone\n"+
				"         within %d minutes block password login for everyone until they expire.\n"+
				"         Set http.trusted_proxies to the reverse proxy's address.\n",
			s.cfg.HTTP.Auth.RateLimitMaxAttempts, s.cfg.HTTP.Auth.RateLimitWindowMinutes)
	}
	return nil
}

// loadServerSecret loads the server secret for password decryption and
// for the keys derived from it. Falling out of the search order is a
// fatal error because the server can neither decrypt stored passwords
// nor extend the audit chain without it.
func (s *Server) loadServerSecret() (string, error) {
	return loadServerSecretFile(s.cfg.SecretFile)
}

// loadServerSecretFile resolves and reads the server secret. Search
// order: an explicit secret_file from the configuration, then the
// per-user config directory (e.g. ~/.config/pgedge/
// ai-dba-server.secret), then /etc/pgedge/ai-dba-server.secret.
//
// It is a plain function rather than a method so that the command line,
// which runs before the configuration is loaded and so has no *Server
// to hang it off, resolves the secret by exactly the same rules the
// server does. The two must agree: a command that failed to find the
// secret the server uses would write audit rows the server cannot
// verify.
func loadServerSecretFile(configuredPath string) (string, error) {
	secretPath := configuredPath
	if secretPath == "" {
		secretPath = config.GetDefaultSecretPath()
	}

	if secretPath == "" {
		return "", fmt.Errorf("server secret file not found in any " +
			"default search path (per-user config dir, " +
			"/etc/pgedge/ai-dba-server.secret); set secret_file in " +
			"the config or place the file in one of those locations")
	}

	serverSecret, err := fileutil.ReadSecretFile(secretPath)
	if err != nil {
		return "", fmt.Errorf("failed to read secret file '%s': %w\n"+
			"       The secret file must match the collector's secret for password decryption", secretPath, err)
	}

	fmt.Fprintf(os.Stderr, "Server secret: loaded from %s\n", secretPath)
	return serverSecret, nil
}

// oidcStateKeySalt is the fixed PBKDF2 salt separating the OIDC login
// state key from every other key derived from the same server secret,
// most importantly the one that encrypts stored database passwords. It
// is a constant rather than a random value because the key has to be
// reproducible across restarts and across two servers sharing one
// secret; the salt is not a secret, the server secret is. Never reuse a
// salt from another subsystem here, and never change this string: doing
// so invalidates every login in flight at that moment.
const oidcStateKeySalt = "pgedge-ai-workbench/oidc-login-state/v1"

// oidcDiscoveryTimeout bounds OpenID Connect discovery at start-up.
// go-oidc issues that request through http.DefaultClient, which has no
// timeout, so without this an identity provider that accepts the
// connection and then says nothing would hang start-up forever, which
// looks exactly like a hung server rather than a misconfigured provider.
const oidcDiscoveryTimeout = 15 * time.Second

// initOIDC performs OpenID Connect discovery and derives the login state
// key, when federated login is enabled. It does nothing at all when it
// is not, leaving s.oidcProvider nil, which is what makes the endpoints
// answer 404.
//
// A discovery failure is fatal, deliberately and in the same spirit as
// an unusable TLS certificate: if the provider cannot be reached at
// start-up then nobody can log in through it, and a server that starts
// anyway serves a login page whose button silently does not work.
func (s *Server) initOIDC(serverSecret string) error {
	if s.cfg == nil || !s.cfg.HTTP.Auth.OIDC.IsEnabled() {
		return nil
	}

	stateKey := crypto.DeriveKey(serverSecret, []byte(oidcStateKeySalt))
	if len(stateKey) == 0 {
		return fmt.Errorf("cannot derive the OIDC login state key: the server secret is empty")
	}

	ctx, cancel := context.WithTimeout(s.ctx, oidcDiscoveryTimeout)
	defer cancel()

	provider, err := oidc.NewProvider(ctx, s.cfg.HTTP.Auth.OIDC)
	if err != nil {
		return fmt.Errorf("failed to initialize OIDC login: %w", err)
	}

	s.oidcProvider = provider
	s.oidcStateKey = stateKey

	fmt.Fprintf(os.Stderr, "OIDC login: ENABLED (issuer: %s)\n", s.cfg.HTTP.Auth.OIDC.Issuer)
	logOIDCStartupWarnings(os.Stderr, s.cfg)

	return nil
}

// logOIDCStartupWarnings prints the start-up notices for a configuration
// with federated login enabled. Each of them names a consequence of the
// configuration that is correct as far as validation can tell but that
// an operator may not have intended, and nothing later in the life of
// the process will say any of it.
func logOIDCStartupWarnings(w io.Writer, cfg *config.Config) {
	oidcCfg := cfg.HTTP.Auth.OIDC

	// redirect_url is validated for shape, not pinned to this server's
	// own origin, because the server cannot know the address the browser
	// reaches it at. It is the address the identity provider delivers
	// every authorization code to, so a typo here starts cleanly and
	// sends every code to the wrong host; naming the host at start-up
	// is what catches the typo. PKCE means a leaked code cannot be
	// redeemed without the verifier, so the failure is broken login,
	// not account takeover.
	if redirect, err := url.Parse(oidcCfg.RedirectURL); err == nil && redirect.Host != "" {
		fmt.Fprintf(w,
			"OIDC login: the identity provider will deliver authorization codes to %s\n"+
				"           (http.auth.oidc.redirect_url); confirm that this is the address the\n"+
				"           browser reaches this server at.\n", redirect.Host)
	}

	// Without a trusted proxy list, every request behind a reverse proxy
	// arrives with that proxy's address, so the start and callback rate
	// limits have one key for the whole deployment rather than one per
	// client: they stop nothing an attacker does and can be spent
	// deliberately to deny everyone else a login. The same list decides
	// whether the OIDC state cookie may use the "__Host-" name prefix
	// when TLS terminates at the proxy, so without it (and without
	// tls.enabled) the cookie is written under its plain name, and a host
	// that can set cookies for a sibling subdomain can plant its own
	// login state over a user's and have that user's browser finish the
	// attacker's login (login CSRF, issue #506). Validation refuses that
	// for an https redirect_url unless allow_unprefixed_state_cookie is
	// set, so reaching the second notice means the operator accepted the
	// risk or is on plain-HTTP loopback. With tls.enabled every request
	// is provably HTTPS and the prefix is used, so that notice is not
	// printed. The warning names each consequence so that an operator
	// reads the list as required behind a proxy, not optional.
	if len(cfg.HTTP.TrustedProxies) == 0 {
		fmt.Fprintf(w,
			"WARNING: http.trusted_proxies is empty. Behind a reverse proxy this is unsafe for\n"+
				"         OIDC login: every request shares one rate-limit allowance for the OIDC\n"+
				"         start and callback endpoints, so any client can spend it and block\n"+
				"         federated login for everyone. Set http.trusted_proxies to the reverse\n"+
				"         proxy's address; it is required for production deployments behind one.\n")
		if !cfg.HTTP.TLS.Enabled {
			fmt.Fprintf(w,
				"WARNING: the OIDC login state cookie cannot use the __Host- prefix behind a\n"+
					"         reverse proxy, so a host that can set cookies for a sibling subdomain\n"+
					"         can log a user in to the attacker's own account (login CSRF).\n")
		}
	}

	// superuser_group hands the Workbench superuser flag to whoever can
	// add a member to one provider group, and superuser bypasses every
	// group grant and every API token connection scope (the pre-existing
	// short-circuit issue #482 tracks). Revocation takes effect at the
	// person's next login and not before, so a live session or an
	// existing token keeps full privilege until then.
	if oidcCfg.SuperuserGroup != "" {
		fmt.Fprintf(w,
			"WARNING: http.auth.oidc.superuser_group is set (%q): every member of that identity\n"+
				"         provider group holds Workbench superuser, which bypasses all group grants\n"+
				"         and all API token connection scopes. Removal at the provider takes effect\n"+
				"         at the member's next login; disable the account to revoke it sooner.\n",
			oidcCfg.SuperuserGroup)
	}
}

// initDatastore initializes the datastore connection
func (s *Server) initDatastore(serverSecret string) error {
	if s.cfg.Database == nil || s.cfg.Database.User == "" {
		return fmt.Errorf("database configuration is required")
	}

	var err error
	s.datastore, err = database.NewDatastore(s.cfg.Database, serverSecret)
	if err != nil {
		return fmt.Errorf("failed to connect to datastore: %w", err)
	}
	// The connect-time check on stored SSL file paths reads the
	// directory from the datastore, and so does the connection handler
	// that checks them on create and update, so both use this one value.
	// Like the rest of connection_security, it takes effect at start-up.
	s.datastore.SetSSLCertDir(s.cfg.ConnectionSecurity.SSLCertDir)
	// Every connection to a monitored database re-checks, at dial time,
	// the addresses its host resolves to against the same rules the
	// connection handler applies on save, so a name re-pointed after it
	// was saved (DNS rebinding) cannot reach an address the rules
	// refuse. The datastore's own connection is not affected.
	cs := s.cfg.ConnectionSecurity
	s.datastore.SetDialPolicy(api.NewHostValidator(
		cs.AllowInternalNetworks, cs.AllowedHosts, cs.BlockedHosts).CheckDialAddr)

	fmt.Fprintf(os.Stderr, "Datastore: connected to %s@%s:%d/%s\n",
		s.cfg.Database.User, s.cfg.Database.Host, s.cfg.Database.Port, s.cfg.Database.Database)
	return nil
}

// initClientManager initializes the client manager for database connections
func (s *Server) initClientManager() error {
	s.clientManager = database.NewClientManager(s.cfg.Database)
	// The datastore may be nil here, in which case the guard applies
	// only the always-blocked floor.
	s.clientManager.SetMonitoredDialGuard(s.datastore.GuardMonitoredConnConfig)

	if s.cfg.Database != nil && s.cfg.Database.User != "" {
		fmt.Fprintf(os.Stderr, "Database configured: %s@%s:%d/%s (per-session connections)\n",
			s.cfg.Database.User, s.cfg.Database.Host, s.cfg.Database.Port, s.cfg.Database.Database)
	} else {
		fmt.Fprintf(os.Stderr, "Database: Not configured\n")
	}
	return nil
}

// initMCPServer initializes the MCP server with providers
func (s *Server) initMCPServer() error {
	// Create fallback client
	fallbackClient := database.NewClient(s.cfg.Database)

	// Context-aware resource provider
	contextAwareResourceProvider := resources.NewContextAwareRegistry(
		s.clientManager, s.cfg, s.authStore, s.datastore,
	)

	// Context-aware tool provider
	contextAwareToolProvider := tools.NewContextAwareProvider(
		s.clientManager, contextAwareResourceProvider,
		fallbackClient, s.cfg, s.authStore, s.rateLimiter, s.datastore,
	)
	if err := contextAwareToolProvider.RegisterTools(s.ctx); err != nil {
		return fmt.Errorf("failed to register tools: %w", err)
	}
	s.toolProvider = contextAwareToolProvider

	// Create MCP server with context-aware providers
	s.mcpServer = mcp.NewServer(contextAwareToolProvider)
	s.mcpServer.SetResourceProvider(contextAwareResourceProvider)

	s.mcpServer.SetPromptProvider(newPromptRegistry())

	return nil
}

// newPromptRegistry builds the MCP prompt registry, where production
// prompts are registered. It registers none: prompts/list and
// prompts/get carry no privilege check, which
// TestProductionRegistersNoUngatedPrompts enforces.
func newPromptRegistry() *prompts.Registry {
	return prompts.NewRegistry()
}

// initConversationStore initializes the conversation store
func (s *Server) initConversationStore() error {
	if s.authStore == nil {
		return nil
	}

	if s.datastore == nil {
		return fmt.Errorf("datastore required for conversation storage")
	}

	s.convStore = conversations.NewStore(s.datastore.GetPool())

	fmt.Fprintf(os.Stderr, "Conversation store: PostgreSQL datastore\n")
	return nil
}

// startTokenCleanup starts the periodic token cleanup goroutine
func (s *Server) startTokenCleanup() {
	if s.authStore == nil {
		return
	}

	// Clean up expired tokens on startup
	if removed, _ := s.authStore.CleanupExpiredTokens(); removed > 0 {
		fmt.Fprintf(os.Stderr, "Removed %d expired token(s)\n", removed)
	}
	s.purgeAuditEvents()

	// Start periodic cleanup goroutine
	go func() {
		ticker := time.NewTicker(tokenCleanupInterval)
		defer ticker.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-ticker.C:
				s.runCleanupTick()
			}
		}
	}()
}

// runCleanupTick does one round of the periodic cleanup: it removes
// expired tokens and the connections they owned, purges audit events
// past their retention, and writes the counts of coalesced audit
// failures and denials whose window has closed.
func (s *Server) runCleanupTick() {
	if removed, hashes := s.authStore.CleanupExpiredTokens(); removed > 0 {
		fmt.Fprintf(os.Stderr, "Removed %d expired token(s)\n", removed)
		s.cleanupExpiredConnections(hashes)
	}
	s.purgeAuditEvents()
	s.authStore.SweepCoalescedAudit()
}

// purgeAuditEvents deletes RBAC audit events older than the
// configured retention period (http.auth.audit_retention_days). It
// runs once at startup and again on every token cleanup tick. A
// retention of zero disables the purge, keeping audit events forever.
func (s *Server) purgeAuditEvents() {
	if s.authStore == nil {
		return
	}

	days := s.cfg.HTTP.Auth.AuditRetentionDays()
	if days <= 0 {
		return
	}

	cutoff := time.Now().UTC().AddDate(0, 0, -days)
	if removed, err := s.authStore.PurgeAuditEvents(cutoff); err != nil {
		log.Print(auditPurgeFailureMessage(err))
	} else if removed > 0 {
		fmt.Fprintf(os.Stderr, "Removed %d audit event(s) older than %d days\n", removed, days)
	}
}

// auditPurgeFailureMessage is the log line for a failed purge. A purge
// that refuses because the log does not verify repeats at every tick
// until an operator acts, so the line names the commands that diagnose
// and recover from it.
func auditPurgeFailureMessage(err error) string {
	msg := fmt.Sprintf("[ERROR] Failed to purge audit events: %v", err)
	if errors.Is(err, auth.ErrAuditKeyMismatch) ||
		errors.Is(err, auth.ErrAuditChainBroken) {

		msg += "; the purge will keep refusing until this is resolved. " +
			"Run 'ai-dba-server -verify-audit-log' to see why, and " +
			"'ai-dba-server -rechain-audit-log' to record a new starting " +
			"point once you have accounted for it"
	}

	return msg
}

// hasValidLLMConfig returns true when the configured LLM provider has the
// credentials required to make API calls.  Ollama is always considered
// valid when selected because it uses a local URL with a compiled-in
// default.  OpenAI is valid with either an API key or a custom base URL
// (for local servers like LM Studio that do not require auth).  The
// remaining providers require an explicit API key.
func (s *Server) hasValidLLMConfig() bool {
	switch s.cfg.LLM.Provider {
	case "anthropic":
		return s.cfg.LLM.AnthropicAPIKey != ""
	case "openai":
		return s.cfg.LLM.OpenAIAPIKey != "" || s.cfg.LLM.OpenAIBaseURL != ""
	case "gemini":
		return s.cfg.LLM.GeminiAPIKey != ""
	case "ollama":
		return s.cfg.LLM.OllamaURL != ""
	default:
		return false
	}
}

// startOverviewGenerator initializes and starts the AI overview generator
// if both the datastore and LLM configuration are available.
func (s *Server) startOverviewGenerator() {
	if s.datastore == nil || !s.hasValidLLMConfig() {
		fmt.Fprintf(os.Stderr, "AI Overview: DISABLED (requires datastore and LLM configuration)\n")
		return
	}

	s.buildOverviewGenerator()
	s.overviewGen.Start(s.ctx)
	fmt.Fprintf(os.Stderr, "AI Overview: ENABLED\n")
	s.aiEnabled = true
}

// buildOverviewGenerator creates the overview generator and its SSE hub
// from the LLM configuration without starting it. It is separate from
// startOverviewGenerator so that the wiring can be tested without a
// background goroutine that calls out to the configured provider.
func (s *Server) buildOverviewGenerator() {
	llmConfig := newLLMProxyConfig(&s.cfg.LLM)

	s.overviewHub = overview.NewHub()
	s.overviewGen = overview.NewGenerator(s.datastore, llmConfig)
	s.overviewGen.SetHub(s.overviewHub)
}

// cleanupExpiredConnections cleans up database connections for expired tokens
func (s *Server) cleanupExpiredConnections(hashes []string) {
	// Create a timeout context for cleanup operations
	cleanupCtx, cancel := context.WithTimeout(context.Background(), tokenCleanupTimeout)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- s.clientManager.RemoveClients(hashes)
	}()

	select {
	case err := <-done:
		if err != nil {
			fmt.Fprintf(os.Stderr, "WARNING: Failed to cleanup connections: %v\n", err)
		}
	case <-cleanupCtx.Done():
		fmt.Fprintf(os.Stderr, "WARNING: Connection cleanup timed out\n")
	}
}

// Run starts the HTTP server and blocks until shutdown
func (s *Server) Run(flags *Flags, configPath string) error {
	// The reloadable configuration is created before the handlers so
	// that those which apply a reload live can read through it; the
	// SIGHUP listener below is what drives it.
	reloadableCfg := config.NewReloadableConfig(s.cfg, configPath, flags.ToReloadCLIFlags())

	// Start purging deleted connections. It starts here rather than in
	// NewServer because main verifies the schema in between, and the
	// purge needs connections.deleted_at. It must start before the
	// handlers are built, so that the delete handler gets its nudge.
	s.startConnectionPurger()

	httpConfig := s.newHTTPConfig(reloadableCfg)

	// Log startup information
	s.logStartupInfo()

	// Setup SIGHUP handler for configuration reload; Close stops it.
	s.registerHandlerCloser(s.setupSIGHUP(reloadableCfg))

	// Setup SIGTERM/SIGINT handler for graceful shutdown and Go
	// coverage-counter flush.
	shutdown := s.setupShutdownHandler()

	// Run the server
	return s.serveHTTP(httpConfig, shutdown)
}

// newHTTPConfig builds the HTTP server configuration Run serves,
// including the handlers and the hook that ends the open overview SSE
// streams when the drain starts. It is separate from Run so that tests
// can check the wiring without starting a listener.
func (s *Server) newHTTPConfig(reloadableCfg *config.ReloadableConfig) *mcp.HTTPConfig {
	// Create secure IP extractor for rate limiting
	// This ensures X-Forwarded-For headers are only trusted from configured proxies
	ipExtractor := auth.NewIPExtractor(s.cfg.HTTP.TrustedProxies)

	return &mcp.HTTPConfig{
		Addr:           s.cfg.HTTP.Address,
		TLSEnable:      s.cfg.HTTP.TLS.Enabled,
		CertFile:       s.cfg.HTTP.TLS.CertFile,
		KeyFile:        s.cfg.HTTP.TLS.KeyFile,
		ChainFile:      s.cfg.HTTP.TLS.ChainFile,
		AuthStore:      s.authStore,
		Debug:          s.debug,
		TrustedProxies: s.cfg.HTTP.TrustedProxies,
		CORSOrigin:     s.cfg.HTTP.CORSOrigin,
		HSTSEnabled:    s.cfg.HTTP.HSTSEnabled,
		SetupHandlers:  SetupHandlers(s.handlerDependencies(ipExtractor, reloadableCfg)),
		// End the open overview SSE streams when the drain starts.
		OnShutdown: s.overviewStreamCloser(),
	}
}

// serveHTTP runs the HTTP server until it stops, and returns only once
// a shutdown requested through h has finished draining. RunHTTP
// returns as soon as a signal starts the drain, but main's deferred
// Close writes the coalesced audit counts, so it must not run while a
// handler can still record one (issue #650).
func (s *Server) serveHTTP(httpConfig *mcp.HTTPConfig, h *shutdownHandle) error {
	err := s.mcpServer.RunHTTP(httpConfig)
	h.waitForDrain()
	return err
}

// overviewStreamCloser returns the function that ends every open
// overview SSE stream, or nil when the overview generator is not
// running. An SSE handler returns only when its client leaves or its
// subscription closes, and http.Server.Shutdown cancels neither, so
// without this one open AI Overview panel holds every shutdown to the
// full grace period.
func (s *Server) overviewStreamCloser() func() {
	if s.overviewHub == nil {
		return nil
	}
	return s.overviewHub.CloseAll
}

// startConnectionPurger starts the background purge of connections
// marked deleted (issue #669), which stops when s.ctx is canceled. It
// does nothing without a datastore or when already started.
func (s *Server) startConnectionPurger() {
	if s.datastore == nil || s.connPurger != nil {
		return
	}
	s.connPurger = database.NewConnectionPurger(s.datastore)
	go s.connPurger.Run(s.ctx)
}

// connectionPurgeNudge returns the function the connection delete
// handler calls to start a purge straight away, or nil when no purger
// is running.
func (s *Server) connectionPurgeNudge() func() {
	if s.connPurger == nil {
		return nil
	}
	return s.connPurger.Nudge
}

// handlerDependencies builds the HTTP handlers' dependencies. The
// handlers that apply a reload without a restart read the configuration
// through reloadableCfg, so that a SIGHUP reaches them (issue #484).
func (s *Server) handlerDependencies(ipExtractor *auth.IPExtractor, reloadableCfg *config.ReloadableConfig) *HandlerDependencies {
	return &HandlerDependencies{
		AuthStore:    s.authStore,
		RateLimiter:  s.rateLimiter,
		IPExtractor:  ipExtractor,
		ConvStore:    s.convStore,
		Datastore:    s.datastore,
		Config:       s.cfg,
		OverviewGen:  s.overviewGen,
		OverviewHub:  s.overviewHub,
		ToolProvider: s.toolProvider,
		AIEnabled:    s.aiEnabled,

		OIDCProvider: s.oidcProvider,
		OIDCStateKey: s.oidcStateKey,
		LiveConfig:   reloadableCfg.Get,

		RegisterCloser:       s.registerHandlerCloser,
		ConnectionPurgeNudge: s.connectionPurgeNudge(),
	}
}

// logStartupInfo logs server startup information
func (s *Server) logStartupInfo() {
	if s.cfg.HTTP.TLS.Enabled {
		fmt.Fprintf(os.Stderr, "Starting MCP server in HTTPS mode on %s\n", s.cfg.HTTP.Address)
		fmt.Fprintf(os.Stderr, "Certificate: %s\n", s.cfg.HTTP.TLS.CertFile)
		fmt.Fprintf(os.Stderr, "Key: %s\n", s.cfg.HTTP.TLS.KeyFile)
		if s.cfg.HTTP.TLS.ChainFile != "" {
			fmt.Fprintf(os.Stderr, "Chain: %s\n", s.cfg.HTTP.TLS.ChainFile)
		}
	} else {
		fmt.Fprintf(os.Stderr, "Starting MCP server in HTTP mode on %s\n", s.cfg.HTTP.Address)
	}

	fmt.Fprintf(os.Stderr, "LLM Proxy: ENABLED (provider: %s, model: %s)\n",
		s.cfg.LLM.Provider, s.cfg.LLM.Model)

	if s.cfg.Knowledgebase.Enabled {
		apiKeyStatus := "not set"
		if s.cfg.Knowledgebase.EmbeddingVoyageAPIKey != "" {
			apiKeyStatus = "loaded"
		} else if s.cfg.Knowledgebase.EmbeddingOpenAIAPIKey != "" {
			apiKeyStatus = "loaded"
		} else if s.cfg.Knowledgebase.EmbeddingGeminiAPIKey != "" {
			apiKeyStatus = "loaded"
		}
		fmt.Fprintf(os.Stderr, "Knowledgebase: ENABLED (provider: %s, model: %s, API key: %s)\n",
			s.cfg.Knowledgebase.EmbeddingProvider, s.cfg.Knowledgebase.EmbeddingModel, apiKeyStatus)
	} else {
		fmt.Fprintf(os.Stderr, "Knowledgebase: DISABLED\n")
	}

	if s.debug {
		fmt.Fprintf(os.Stderr, "Debug logging: ENABLED\n")
	}
}

// setupShutdownHandler registers a SIGTERM/SIGINT handler that drains
// the active HTTP server so that main can return normally, which
// writes coverage counters to $GOCOVERDIR when the binary was built
// with -cover; the handler's own fallback exit flushes them itself.
//
// Without this, the Go runtime kills the process on SIGTERM without
// running the -cover atexit hook, so E2E coverage reports come back
// empty for the long-running server. The CLI subcommand path does
// not call this helper; its short-lived os.Exit(0) already triggers
// the runtime's normal counter flush.
//
// RunHTTP returns as soon as Shutdown starts, so Run waits on the
// returned handle until the drain has finished, or its grace period
// has lapsed, before returning; main then returns through its deferred
// s.Close, whose AuthStore.Close writes the suppressed counts of
// coalesced audit failures and denials after the last in-flight
// handler has recorded its own.
//
// The closer is deliberately not s.Close: racing main's deferred
// Close against a goroutine-driven one has caused double-close panics
// in past graceful-shutdown implementations. The handler runs its
// closer, which only writes the coalesced audit counts, if main has
// not returned within shutdownCleanupGrace of the drain or a further
// signal arrives, and then exits; both flushes take the auth store's
// lock, so whichever runs second finds nothing to write.
func (s *Server) setupShutdownHandler() *shutdownHandle {
	return installShutdownHandler(s.shutdownDeps())
}

// shutdownDeps returns the production dependencies for the
// SIGTERM/SIGINT handler; it is split out so that tests can drive
// runShutdown with them.
func (s *Server) shutdownDeps() shutdownDeps {
	return shutdownDeps{
		server:      s.mcpServer,
		closer:      s.flushCoalescedAudit,
		gocoverdir:  os.Getenv("GOCOVERDIR"),
		writeCounts: realCoverageWriter,
	}
}

// flushCoalescedAudit writes a summary row for every coalesced audit
// failure and denial that still holds suppressed repeats.
func (s *Server) flushCoalescedAudit() {
	if s.authStore != nil {
		s.authStore.FlushCoalescedAudit()
	}
}

// setupSIGHUP sets up the SIGHUP handler for configuration reload. It
// returns a function that unregisters the handler and waits for its
// goroutine to exit, so no reload can write to os.Stderr afterwards;
// the function is safe to call more than once.
func (s *Server) setupSIGHUP(reloadableCfg *config.ReloadableConfig) func() {
	// Register callback to update client manager when database config changes
	reloadableCfg.OnReload(func(newCfg *config.Config) {
		s.clientManager.UpdateDatabaseConfig(newCfg.Database)
	})

	// Start SIGHUP listener
	sighup := make(chan os.Signal, 1)
	signal.Notify(sighup, syscall.SIGHUP)
	done := make(chan struct{})
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		for {
			select {
			case <-done:
				return
			case <-sighup:
				fmt.Fprintf(os.Stderr, "Received SIGHUP, reloading configuration...\n")
				if err := reloadableCfg.Reload(); err != nil {
					fmt.Fprintf(os.Stderr, "ERROR: Failed to reload config: %v\n", err)
				}
			}
		}
	}()

	var once sync.Once
	return func() {
		once.Do(func() {
			signal.Stop(sighup)
			close(done)
			<-exited
		})
	}
}

// VerifySchemaHealth delegates to the underlying datastore's schema
// health check. The caller (main) is expected to log the returned
// error and exit non-zero so a server with a missing, partial, or
// out-of-date collector schema never comes up.
//
// The method returns nil immediately when the datastore is not
// configured, because the rest of NewServer would already have
// failed in that case; this keeps the helper safe to call
// unconditionally from main.
func (s *Server) VerifySchemaHealth(ctx context.Context) error {
	if s == nil || s.datastore == nil {
		return nil
	}
	return s.datastore.VerifySchemaHealth(ctx)
}

// Close cleans up all server resources
func (s *Server) Close() {
	// Stop background goroutines
	s.cancel()

	// Close tracing
	tracing.Close()

	// Stop overview generator
	if s.overviewGen != nil {
		s.overviewGen.Stop()
	}

	// Stop rate limiter cleanup
	if s.rateLimiter != nil {
		s.rateLimiter.Stop()
	}

	// Stop background resources owned by the HTTP handlers, such as the
	// AuthHandler's internal login rate limiter.
	s.runHandlerClosers()

	// Close auth store
	if s.authStore != nil {
		s.authStore.Close()
	}

	// Close datastore
	if s.datastore != nil {
		s.datastore.Close()
	}

	// Close all database connections
	if s.clientManager != nil {
		if err := s.clientManager.CloseAll(); err != nil {
			fmt.Fprintf(os.Stderr, "WARNING: Error closing database connections: %v\n", err)
		}
	}
}
