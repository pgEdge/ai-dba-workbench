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
	"log"
	"net/http"
	"time"

	"github.com/pgedge/ai-workbench/server/internal/auth"
)

// SessionCookieName is the name of the httpOnly cookie used for session tokens.
// Using httpOnly cookies prevents XSS attacks from accessing the token.
const SessionCookieName = "session_token"

// AuthHandler handles authentication-related HTTP requests
type AuthHandler struct {
	authStore        *auth.AuthStore
	rateLimiter      *auth.RateLimiter // Tracks failed login attempts per IP
	totalRateLimiter *auth.RateLimiter // Tracks total login requests per IP (20/min)
	ipExtractor      *auth.IPExtractor
	tlsEnabled       bool // Whether the server itself has TLS enabled
	// localEnabled is the effective value of http.auth.local.enabled.
	// When false the operator has switched username and password login
	// off, and handleLogin refuses every request regardless of whether
	// the credentials would otherwise verify. The check lives here
	// rather than in AuthStore.AuthenticateUser so that the store keeps
	// its single meaning of "does this password verify".
	localEnabled bool
}

// NewAuthHandler creates a new authentication handler.
// The ipExtractor parameter is optional; if nil, RemoteAddr will be used directly.
// The tlsEnabled parameter indicates whether the server itself has TLS enabled.
// When behind a reverse proxy that terminates TLS, set tlsEnabled to false but ensure
// the proxy passes X-Forwarded-Proto header, which will be used to auto-detect HTTPS;
// that header is honored only on a request the ipExtractor's trusted proxy list
// actually covers, which is decided per request rather than once here.
// The localEnabled parameter carries the effective value of
// http.auth.local.enabled; pass false to refuse password login outright.
func NewAuthHandler(authStore *auth.AuthStore, rateLimiter *auth.RateLimiter, ipExtractor *auth.IPExtractor, tlsEnabled, localEnabled bool) *AuthHandler {
	return &AuthHandler{
		authStore:        authStore,
		rateLimiter:      rateLimiter,
		totalRateLimiter: auth.NewRateLimiter(1, 20), // 20 total login requests per minute per IP
		ipExtractor:      ipExtractor,
		tlsEnabled:       tlsEnabled,
		localEnabled:     localEnabled,
	}
}

// Close releases background resources owned by the handler. In
// particular it stops the internally owned totalRateLimiter goroutine
// created in NewAuthHandler. The caller-supplied rateLimiter is NOT
// stopped here because the caller retains ownership and may share it
// with other handlers. Callers must invoke Close when the handler is
// torn down (notably in tests) to avoid leaking the cleanup goroutine.
func (h *AuthHandler) Close() {
	if h.totalRateLimiter != nil {
		h.totalRateLimiter.Stop()
	}
}

// isSecureRequest determines if a request came over a secure (HTTPS)
// connection, so that cookies are marked Secure when appropriate, even
// behind a reverse proxy. The rule itself lives in requestIsSecure,
// which the OIDC handler shares: the X-Forwarded-Proto trust decision
// must exist in exactly one place.
func (h *AuthHandler) isSecureRequest(r *http.Request) bool {
	return requestIsSecure(r, h.tlsEnabled, h.ipExtractor)
}

// LoginRequest is the request body for the login endpoint
type LoginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// LoginResponse is the response body for successful login.
// Note: The session token is transmitted ONLY via httpOnly cookie, never in the
// response body. This prevents XSS attacks from stealing the token.
type LoginResponse struct {
	Success   bool   `json:"success"`
	ExpiresAt string `json:"expires_at"`
	Message   string `json:"message"`
}

// RegisterRoutes registers authentication routes on the mux
// Note: These routes should NOT be wrapped with auth middleware
func (h *AuthHandler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/v1/auth/login", h.handleLogin)
	mux.HandleFunc("/api/v1/auth/logout", h.handleLogout)
}

// respondLoginFailed writes the single opaque login failure response.
// Every path that declines a login - a bad password, a disabled account,
// a federated account, or local login being switched off entirely -
// answers with exactly these bytes, so that none of them says anything
// about the credential that was presented or about whether the account
// exists.
func respondLoginFailed(w http.ResponseWriter) {
	RespondError(w, http.StatusUnauthorized,
		"Authentication failed: invalid username or password")
}

// applyLoginRateLimits consults both login rate limiters and charges the
// total-request limiter for this attempt. It reports whether the request
// may proceed; when it returns false it has already written the
// too-many-requests response.
func (h *AuthHandler) applyLoginRateLimits(w http.ResponseWriter, ipAddress string) bool {
	// Check total request rate limit before checking failed-attempt limiter.
	// This prevents enumeration attacks that succeed on every attempt.
	if h.totalRateLimiter != nil && ipAddress != "" {
		if !h.totalRateLimiter.IsAllowed(ipAddress) {
			RespondError(w, http.StatusTooManyRequests,
				"Too many login requests, please try again later")
			return false
		}
		h.totalRateLimiter.RecordFailedAttempt(ipAddress)
	}

	// Check rate limit if rate limiter is configured
	if h.rateLimiter != nil && ipAddress != "" {
		if !h.rateLimiter.IsAllowed(ipAddress) {
			RespondError(w, http.StatusTooManyRequests,
				"Too many failed authentication attempts, please try again later")
			return false
		}
	}

	return true
}

// handleLogin handles POST /api/v1/auth/login
func (h *AuthHandler) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Check if auth store is available
	if h.authStore == nil {
		RespondError(w, http.StatusServiceUnavailable, "User authentication is not configured")
		return
	}

	// Local login disabled: refuse before the body is read. The body,
	// status and headers are the wrong-password answer exactly, and the
	// rate limiters are consulted and charged exactly as they are on
	// that path below, so the refusal says no more about any particular
	// credential, or about whether an account exists, than a failed
	// password attempt does. The real reason goes to the server log.
	//
	// It is deliberately NOT a claim that the two are indistinguishable:
	// this path never reaches AuthenticateUser, so it skips the bcrypt
	// comparison and answers far faster, and a malformed or incomplete
	// body is answered 401 here where it would be answered 400 below.
	// Neither matters, because the flag is not a secret - the public
	// capabilities endpoint publishes local_enabled so the login screen
	// can decide whether to draw the password form - and the thing worth
	// protecting is which credentials are valid, not whether the
	// operator has switched local login off.
	if !h.localEnabled {
		ipAddress := h.extractIPFromRequest(r)
		if !h.applyLoginRateLimits(w, ipAddress) {
			return
		}
		if h.rateLimiter != nil && ipAddress != "" {
			h.rateLimiter.RecordFailedAttempt(ipAddress)
		}
		log.Printf("[AUTH] Login request refused: local password login is disabled (http.auth.local.enabled=false)")
		respondLoginFailed(w)
		return
	}

	// Parse request body
	var req LoginRequest
	if !DecodeJSONBody(w, r, &req) {
		return
	}

	// Validate required fields
	if req.Username == "" {
		RespondError(w, http.StatusBadRequest, "Username is required")
		return
	}

	if req.Password == "" {
		RespondError(w, http.StatusBadRequest, "Password is required")
		return
	}

	// Get IP address for rate limiting using secure IP extraction
	// Uses the IPExtractor which only trusts X-Forwarded-For from configured trusted proxies
	ipAddress := h.extractIPFromRequest(r)

	if !h.applyLoginRateLimits(w, ipAddress) {
		return
	}

	// Authenticate user
	token, expiration, err := h.authStore.AuthenticateUser(req.Username, req.Password)
	if err != nil {
		// Record failed attempt for rate limiting
		if h.rateLimiter != nil && ipAddress != "" {
			h.rateLimiter.RecordFailedAttempt(ipAddress)
		}
		respondLoginFailed(w)
		return
	}

	// A successful login deliberately leaves the address's failure count
	// alone: the failures expire only when the window passes. Clearing it
	// here would let anyone holding one valid account interleave their
	// own logins with guesses against other accounts and never trip the
	// limit. There is nothing to refund either, because this limiter is
	// charged only for failures.

	// Set httpOnly cookie for secure session management.
	// This prevents XSS attacks from accessing the session token.
	secureCookie := h.isSecureRequest(r)
	// #nosec G124 -- Secure is intentionally conditional on
	// isSecureRequest so local HTTP development still works. It
	// evaluates to true when this server terminates TLS, when Go
	// reports the connection as TLS, or when any request carries
	// X-Forwarded-Proto: https and an IP extractor exists, which
	// SetupHandlers makes true on every deployment; the proxy does
	// not have to be on http.trusted_proxies for this, because a
	// forged header can only cost the forger their own cookie (see
	// requestIsSecure). HttpOnly and SameSite are unconditional.
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Path:     "/",
		Expires:  expiration,
		HttpOnly: true,         // Prevents JavaScript access (XSS protection)
		Secure:   secureCookie, // Auto-detected: only send over HTTPS
		// NOTE: SameSite=Lax is appropriate for same-origin and proxied
		// setups. For cross-origin deployments, use a reverse proxy to
		// serve frontend and backend from the same origin.
		SameSite: http.SameSiteLaxMode,
	})

	// Return success response (session token is in httpOnly cookie only)
	RespondJSON(w, http.StatusOK, LoginResponse{
		Success:   true,
		ExpiresAt: expiration.Format(time.RFC3339),
		Message:   "Authentication successful",
	})
}

// handleLogout handles POST /api/v1/auth/logout
// Clears the session cookie to log the user out
func (h *AuthHandler) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Invalidate the server-side session before clearing the cookie
	cookie, err := r.Cookie(SessionCookieName)
	if err == nil && cookie.Value != "" {
		h.authStore.InvalidateSession(cookie.Value)
	}

	// Clear the session cookie by setting it to expire immediately
	// Auto-detect if this is a secure request (HTTPS or behind TLS-terminating proxy)
	secureCookie := h.isSecureRequest(r)
	// #nosec G124 -- Secure is intentionally conditional on
	// isSecureRequest so local HTTP development still works; it
	// is true when TLS is enabled or the request itself arrived
	// over TLS, and otherwise whenever a trusted proxy list is
	// configured and X-Forwarded-Proto says https, from any
	// address (see requestIsSecure, and the note there on why a
	// forged header only costs the forger their own cookie).
	// HttpOnly and SameSite are unconditional. The clear-cookie
	// flags must mirror the set-cookie flags above so browsers
	// match and overwrite the original cookie on logout.
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1, // Expire immediately
		HttpOnly: true,
		Secure:   secureCookie,
		// NOTE: SameSite=Lax is appropriate for same-origin and proxied
		// setups. For cross-origin deployments, use a reverse proxy to
		// serve frontend and backend from the same origin.
		SameSite: http.SameSiteLaxMode,
	})

	RespondJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"message": "Logged out successfully",
	})
}

// extractIPFromRequest securely extracts the client IP from an HTTP request.
// It uses the configured IPExtractor which only trusts X-Forwarded-For headers
// from known trusted proxies, preventing IP spoofing attacks on rate limiting.
func (h *AuthHandler) extractIPFromRequest(r *http.Request) string {
	if h.ipExtractor != nil {
		return h.ipExtractor.ExtractIP(r)
	}
	// Fallback to RemoteAddr if no IPExtractor is configured
	// This is the safe default - don't trust any forwarded headers
	return r.RemoteAddr
}
