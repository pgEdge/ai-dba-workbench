/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package auth

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"strings"
)

// contextKey is a custom type for context keys to avoid collisions
type contextKey string

const (
	// TokenHashContextKey is the context key for storing the authenticated token hash
	TokenHashContextKey contextKey = "token_hash"

	// IPAddressContextKey is the context key for storing the client IP address
	IPAddressContextKey contextKey = "ip_address"

	// UsernameContextKey is the context key for storing the session username
	UsernameContextKey contextKey = "username"

	// IsAPITokenContextKey is the context key for indicating if auth was via API token
	IsAPITokenContextKey contextKey = "is_api_token"

	// UserIDContextKey is the context key for storing the user ID (for RBAC)
	UserIDContextKey contextKey = "user_id"

	// TokenIDContextKey is the context key for storing the token ID (for scoping)
	TokenIDContextKey contextKey = "token_id"

	// IsSuperuserContextKey is the context key for storing superuser status
	IsSuperuserContextKey contextKey = "is_superuser"

	// HealthCheckPath is the path for the health check endpoint (bypasses authentication)
	HealthCheckPath = "/health"

	// UserInfoPath is the path for the user info endpoint (bypasses auth to return auth status)
	UserInfoPath = "/api/v1/user/info"

	// LoginPath is the local login endpoint, which issues the session cookie
	LoginPath = "/api/v1/auth/login"

	// LLM provider endpoints (bypasses auth to allow login page to show provider options)
	LLMProvidersPath = "/api/v1/llm/providers"
	LLMModelsPath    = "/api/v1/llm/models"
)

// publicPaths are served without authentication. The OIDC endpoints join
// the list because they are how an unauthenticated browser obtains a
// session in the first place, and capabilities because the login screen
// reads it to decide which sign-in affordances to render.
var publicPaths = map[string]struct{}{
	HealthCheckPath:              {},
	UserInfoPath:                 {},
	LoginPath:                    {},
	"/api/v1/auth/logout":        {},
	"/api/v1/auth/oidc/start":    {},
	"/api/v1/auth/oidc/callback": {},
	"/api/v1/capabilities":       {},
	LLMProvidersPath:             {},
	LLMModelsPath:                {},
}

// IsPublicPath reports whether a request path is served without credentials.
func IsPublicPath(path string) bool {
	_, ok := publicPaths[path]
	return ok
}

// GetTokenHashFromContext retrieves the token hash from the request context
// Returns empty string if no token hash is found (e.g., unauthenticated request)
func GetTokenHashFromContext(ctx context.Context) string {
	if hash, ok := ctx.Value(TokenHashContextKey).(string); ok {
		return hash
	}
	return ""
}

// GetUsernameFromContext retrieves the caller's username from the request
// context. AuthenticateRequest sets it for session tokens and, as the
// owner's username, for API tokens; it is empty only for an
// unauthenticated request.
func GetUsernameFromContext(ctx context.Context) string {
	if username, ok := ctx.Value(UsernameContextKey).(string); ok {
		return username
	}
	return ""
}

// IsAPITokenFromContext checks if the request was authenticated via API token
// Returns false if not set (e.g., session token or unauthenticated request)
func IsAPITokenFromContext(ctx context.Context) bool {
	if isAPIToken, ok := ctx.Value(IsAPITokenContextKey).(bool); ok {
		return isAPIToken
	}
	return false
}

// GetUserIDFromContext retrieves the user ID from the request context
// Returns 0 if no user ID is found (e.g., API token or unauthenticated request)
func GetUserIDFromContext(ctx context.Context) int64 {
	if userID, ok := ctx.Value(UserIDContextKey).(int64); ok {
		return userID
	}
	return 0
}

// GetTokenIDFromContext retrieves the token ID from the request context
// Returns 0 if no token ID is found (e.g., session-based auth)
func GetTokenIDFromContext(ctx context.Context) int64 {
	if tokenID, ok := ctx.Value(TokenIDContextKey).(int64); ok {
		return tokenID
	}
	return 0
}

// IsSuperuserFromContext checks if the authenticated user/token has superuser privileges
// Returns false if not set (e.g., unauthenticated request or non-superuser)
func IsSuperuserFromContext(ctx context.Context) bool {
	if isSuperuser, ok := ctx.Value(IsSuperuserContextKey).(bool); ok {
		return isSuperuser
	}
	return false
}

// IPExtractor securely extracts client IP addresses from HTTP requests.
// It only trusts X-Forwarded-For and X-Real-IP headers when the direct
// connection comes from a configured trusted proxy.
//
// Security considerations:
//   - X-Forwarded-For headers can be easily spoofed by clients
//   - Only trust these headers when the request comes from a known proxy
//   - When trusting the header, use the rightmost untrusted IP (not leftmost)
//     because attackers can prepend fake IPs to the header
type IPExtractor struct {
	// TrustedProxies contains CIDR ranges of trusted reverse proxies.
	// Only requests from these IPs will have their X-Forwarded-For headers trusted.
	TrustedProxies []*net.IPNet
}

// NewIPExtractor creates a new IPExtractor with the given trusted proxy CIDR ranges.
// Invalid CIDR strings that cannot be parsed as CIDR or IP addresses are
// logged as warnings and skipped.
func NewIPExtractor(trustedProxyCIDRs []string) *IPExtractor {
	extractor := &IPExtractor{
		TrustedProxies: make([]*net.IPNet, 0, len(trustedProxyCIDRs)),
	}

	for _, cidr := range trustedProxyCIDRs {
		_, ipNet, err := net.ParseCIDR(cidr)
		if err != nil {
			// Try parsing as a single IP address. The single-host network
			// is built directly rather than by appending "/32" to the text,
			// because an IPv4-mapped entry such as "::ffff:127.0.0.1" would
			// then parse as the IPv6 network ::/32.
			ip := net.ParseIP(cidr)
			if v4 := ip.To4(); v4 != nil {
				ipNet = &net.IPNet{IP: v4, Mask: net.CIDRMask(32, 32)}
			} else if ip != nil {
				ipNet = &net.IPNet{IP: ip, Mask: net.CIDRMask(128, 128)}
			} else {
				log.Printf("[WARN] Ignoring invalid trusted proxy CIDR: %q", cidr)
			}
		}
		if ipNet != nil {
			extractor.TrustedProxies = append(extractor.TrustedProxies, ipNet)
		}
	}

	extractor.TrustedProxies = pairLoopbackProxies(extractor.TrustedProxies)

	return extractor
}

// pairLoopbackProxies treats the IPv4 and IPv6 loopback host addresses
// as one proxy: if the trusted networks contain one of 127.0.0.1 and ::1
// but not the other, it appends the missing one as a single-host network.
//
// A reverse proxy on the same host is usually pointed at
// "http://localhost:PORT", and localhost commonly resolves to both
// 127.0.0.1 and ::1. nginx, for one, then alternates between the two
// addresses, so with only 127.0.0.1 trusted some requests arrive from an
// untrusted address. That changes TrustsRequest, and with it whether the
// OIDC state cookie carries the "__Host-" name prefix, between the login
// and callback requests, so the callback cannot find its cookie and the
// login fails intermittently; the client address used for rate limiting
// flips in the same way.
//
// Only the two exact host addresses are ever added, and nothing at all
// is added when neither loopback address is trusted.
func pairLoopbackProxies(trusted []*net.IPNet) []*net.IPNet {
	contains := func(ip net.IP) bool {
		for _, ipNet := range trusted {
			if ipNet.Contains(ip) {
				return true
			}
		}
		return false
	}

	hasV4 := contains(net.IPv4(127, 0, 0, 1))
	hasV6 := contains(net.IPv6loopback)

	var missing *net.IPNet
	switch {
	case hasV4 && !hasV6:
		missing = &net.IPNet{IP: net.IPv6loopback, Mask: net.CIDRMask(128, 128)}
	case hasV6 && !hasV4:
		missing = &net.IPNet{IP: net.IPv4(127, 0, 0, 1).To4(), Mask: net.CIDRMask(32, 32)}
	default:
		return trusted
	}

	log.Printf("[INFO] Also trusting %s as a proxy, since the other loopback address is trusted and localhost may resolve to either", missing)
	return append(trusted, missing)
}

// isTrustedProxy checks if the given IP is within any trusted proxy range.
func (e *IPExtractor) isTrustedProxy(ip net.IP) bool {
	if ip == nil {
		return false
	}
	for _, trustedNet := range e.TrustedProxies {
		if trustedNet.Contains(ip) {
			return true
		}
	}
	return false
}

// TrustsRequest reports whether this request arrived from a configured
// trusted proxy, and therefore whether the forwarded headers it carries
// mean anything.
//
// It exists so that callers which read a forwarded header other than
// X-Forwarded-For (X-Forwarded-Proto, in particular, where it decides
// whether the OIDC state cookie may use the "__Host-" name prefix) make
// exactly the decision ExtractIP makes, rather than an approximation of
// it. Approximating it is a real hazard: an extractor is built on every
// deployment and is therefore never nil, so "an extractor exists" is
// not the same question as "this request came through a proxy we
// trust", and answering the former lets any client set the header and
// choose the answer.
//
// It returns false whenever no trusted proxies are configured, which is
// the same safe default ExtractIP applies.
func (e *IPExtractor) TrustsRequest(r *http.Request) bool {
	if e == nil || len(e.TrustedProxies) == 0 || r == nil {
		return false
	}

	directIP := extractIPFromRemoteAddr(r.RemoteAddr)
	if directIP == "" {
		return false
	}
	return e.isTrustedProxy(net.ParseIP(directIP))
}

// ExtractIP securely extracts the client IP address from an HTTP request.
//
// Algorithm:
//  1. Extract the direct connection IP from RemoteAddr
//  2. If no trusted proxies are configured, return the direct connection IP
//  3. If the direct connection is not from a trusted proxy, return it directly
//     (do not trust X-Forwarded-For from untrusted sources)
//  4. If behind a trusted proxy, parse X-Forwarded-For and find the rightmost
//     IP that is not a trusted proxy (this is the actual client IP)
func (e *IPExtractor) ExtractIP(r *http.Request) string {
	// Extract direct connection IP from RemoteAddr
	directIP := extractIPFromRemoteAddr(r.RemoteAddr)
	if directIP == "" {
		return r.RemoteAddr // Fallback to raw RemoteAddr if parsing fails
	}

	// If no trusted proxies configured, always use direct connection IP
	// This is the safe default - don't trust any forwarded headers
	if len(e.TrustedProxies) == 0 {
		return directIP
	}

	// Parse the direct connection IP
	parsedDirectIP := net.ParseIP(directIP)
	if parsedDirectIP == nil {
		return directIP
	}

	// Only trust X-Forwarded-For if request comes from a trusted proxy
	if !e.isTrustedProxy(parsedDirectIP) {
		return directIP
	}

	// Request is from a trusted proxy - parse X-Forwarded-For header
	// Format: X-Forwarded-For: client, proxy1, proxy2
	xff := r.Header.Get("X-Forwarded-For")
	if xff == "" {
		// No X-Forwarded-For header, try X-Real-IP. The value is only
		// used when it parses as an IP address: it reaches the audit
		// log and the session records, so a proxy sending a hostname,
		// an empty value or arbitrary text must not be stored as
		// though it were a client address.
		if xri := parseForwardedIP(r.Header.Get("X-Real-IP")); xri != "" {
			return xri
		}
		return directIP
	}

	// Split the X-Forwarded-For header and find the rightmost untrusted IP
	// Working from right to left is more secure because attackers can only
	// prepend IPs to the left side of the header
	parts := strings.Split(xff, ",")
	for i := len(parts) - 1; i >= 0; i-- {
		ip := parseForwardedIP(parts[i])
		if ip == "" {
			continue
		}
		parsedIP := net.ParseIP(ip)

		// Return the first (rightmost) IP that is not a trusted proxy
		if !e.isTrustedProxy(parsedIP) {
			return ip
		}
	}

	// All IPs in the chain are trusted proxies, return the leftmost
	// (This shouldn't normally happen in a properly configured setup).
	// As with X-Real-IP above, the entry is only used when it parses as
	// an IP address: it reaches the audit log, the denial grouping key
	// and the login rate limiter, so arbitrary header text must not be
	// stored or keyed on as though it were a client address (issue
	// #589).
	if ip := parseForwardedIP(parts[0]); ip != "" {
		return ip
	}

	return directIP
}

// parseForwardedIP returns the IP address in one forwarded header
// entry, in canonical form, or "" when the entry holds none. Some
// proxies append the client's port, as "203.0.113.7:51234" or
// "[2001:db8::1]:443", so a port is stripped first: discarding such an
// entry would attribute every client behind that proxy to the proxy
// itself, sharing one login rate-limit bucket and one audit address
// between them.
func parseForwardedIP(entry string) string {
	entry = strings.TrimSpace(entry)
	if host, _, err := net.SplitHostPort(entry); err == nil {
		entry = host
	}
	entry = strings.TrimSuffix(strings.TrimPrefix(entry, "["), "]")
	ip := net.ParseIP(entry)
	if ip == nil {
		return ""
	}
	// The canonical form is returned so that one client spelt several
	// ways ("2001:DB8::1", "2001:db8:0:0:0:0:0:1") shares one audit
	// address, denial key and rate-limit bucket.
	return ip.String()
}

// extractIPFromRemoteAddr extracts the IP address from a RemoteAddr string.
// RemoteAddr format is typically "IP:port" for IPv4 or "[IP]:port" for IPv6.
func extractIPFromRemoteAddr(remoteAddr string) string {
	// Try to parse as host:port
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		// If SplitHostPort fails, it might be an IP without port
		// Check if it's a valid IP
		if ip := net.ParseIP(remoteAddr); ip != nil {
			return remoteAddr
		}
		// Last resort: strip port manually for simple cases
		if idx := strings.LastIndex(remoteAddr, ":"); idx != -1 {
			return remoteAddr[:idx]
		}
		return remoteAddr
	}
	return host
}

// ExtractBearerToken extracts a bearer token from the request.  It checks the
// Authorization header for a "Bearer " prefix first, then falls back to the
// session_token cookie.  Returns an empty string if neither source provides a
// token.
func ExtractBearerToken(r *http.Request) string {
	if authHeader := r.Header.Get("Authorization"); authHeader != "" {
		if strings.HasPrefix(authHeader, "Bearer ") {
			return authHeader[len("Bearer "):]
		}
		return ""
	}
	return sessionCookieValue(r)
}

// CredentialFromCookie reports whether ExtractBearerToken takes the
// request's credential from the session cookie, which a browser attaches
// on its own, rather than from a header the caller had to set.
func CredentialFromCookie(r *http.Request) bool {
	return r.Header.Get("Authorization") == "" && sessionCookieValue(r) != ""
}

// sessionCookieValue returns the session_token cookie's value, or "".
func sessionCookieValue(r *http.Request) string {
	if cookie, err := r.Cookie("session_token"); err == nil {
		return cookie.Value
	}
	return ""
}

// AuthMiddleware creates an HTTP middleware that validates API tokens and session tokens
// Uses the new AuthStore for all authentication
func AuthMiddleware(authStore *AuthStore, enabled bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Skip authentication if disabled or no auth store
			if !enabled || authStore == nil {
				next.ServeHTTP(w, r)
				return
			}

			// Skip authentication for public endpoints (needed before login)
			if IsPublicPath(r.URL.Path) {
				next.ServeHTTP(w, r)
				return
			}

			// Delegate credential validation to the single shared
			// implementation so this middleware, the REST wrapper and
			// the LLM proxy all derive an identical context.
			ctx, err := AuthenticateRequest(r, authStore)
			switch {
			case errors.Is(err, ErrMissingCredentials):
				http.Error(w, "Missing or invalid authentication credentials", http.StatusUnauthorized)
				return
			case err != nil:
				// Neither API token nor session token is valid
				http.Error(w, "Invalid or unknown token", http.StatusUnauthorized)
				return
			}

			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
