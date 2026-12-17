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
	"context"
	"crypto/subtle"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/pgedge/ai-workbench/server/internal/auth"
	"github.com/pgedge/ai-workbench/server/internal/config"
	"github.com/pgedge/ai-workbench/server/internal/logging"
	"github.com/pgedge/ai-workbench/server/internal/oidc"
)

// OIDCStartPath and OIDCCallbackPath are the two endpoints a federated
// login touches: the browser is sent to the first by the login page, and
// the identity provider sends it back to the second. Both are in the
// unauthenticated path list in internal/auth/middleware.go, for the
// obvious reason that a user starting a login does not yet have a
// session.
//
// The values come from internal/config, which is where configuration
// validation needs them in order to check redirect_url against the
// callback path; these names exist so that the handlers below read as
// handlers rather than as configuration.
const (
	OIDCStartPath    = config.OIDCStartPath
	OIDCCallbackPath = config.OIDCCallbackPath
)

// loginErrorProvider and loginErrorFailed are the only two values that
// ever appear in the login_error query parameter the browser is sent
// back to.
//
// There are deliberately two and not more. loginErrorProvider says the
// identity provider itself declined (the user canceled at the consent
// screen, most often), which is worth distinguishing because the login
// page can then say "the provider refused" rather than implying the
// Workbench did. loginErrorFailed covers everything on this side of the
// redirect without distinguishing any of it: a rejected email domain, an
// unknown subject, a disabled account, a username collision, an account
// that is not federated, a failed group reconciliation and a failed
// session all produce exactly this, byte for byte, because the
// difference between them is precisely what an attacker holding a
// self-registered identity at a permissive provider would use to
// enumerate local accounts. The real reason goes to the server log.
const (
	loginErrorProvider = "provider"
	loginErrorFailed   = "login"
)

// loginFailedTarget and providerFailedTarget are the fixed redirect
// targets for the two cases above. They are constants rather than
// anything built per request, so that no provider-supplied text can
// reach a Location header.
const (
	loginFailedTarget    = "/?" + loginErrorParam + "=" + loginErrorFailed
	providerFailedTarget = "/?" + loginErrorParam + "=" + loginErrorProvider
)

// loginErrorParam is the query parameter carrying the outcome marker.
const loginErrorParam = "login_error"

// genericCallbackError is the body of every 400 this handler returns. It
// says nothing about which check failed, since the checks it covers
// (absent state cookie, unsealable state cookie, state mismatch, absent
// code) tell an attacker probing the callback how far their forgery got.
const genericCallbackError = "The login request could not be completed"

// exchangeTimeout bounds the authorization code exchange, which reaches
// out to the identity provider's token endpoint and possibly its JWKS
// endpoint. Both go through http.DefaultClient inside the underlying
// libraries, and that client has no timeout of its own, so without this
// a provider that accepts the connection and then stalls would pin this
// callback's goroutine (and the browser behind it) open indefinitely.
const exchangeTimeout = 15 * time.Second

// callbackRateWindowMinutes and callbackRateMaxAttempts bound how often
// one rate-limit key may call the callback. The endpoint drives an
// outbound request to the identity provider on every call that gets as
// far as the exchange, so leaving it unbounded would make it a
// convenient way to have the Workbench hammer someone else's provider.
//
// The ceiling is deliberately far above the twenty per minute
// handleLogin allows, because the key is usually not a client at all.
// Without http.trusted_proxies configured, every request behind a
// reverse proxy shares that proxy's address, so the allowance is one
// per deployment and a low ceiling would let any unauthenticated party
// spend it and take federated login down for everybody. On a deployment
// where local login is switched off, that is the whole way in. A
// completed login returns its allowance (see completeLogin), so the
// figure bounds failures rather than logins, and initOIDC warns at
// start-up when no trusted proxy list makes the key per client.
const (
	callbackRateWindowMinutes = 1
	callbackRateMaxAttempts   = 240
)

// startRateWindowMinutes and startRateMaxAttempts bound how often one
// rate-limit key may call the start endpoint, which is where every login
// state is minted. A state can be spent at the callback once and only
// once (see OIDCHandler.usedStates), so without a bound here the
// single-use rule would be no bound at all: a caller could mint states as
// fast as it could ask for them. The ceiling matches the callback's, so
// that states cannot be minted faster than they can be spent, and for the
// same reason as the callback's it is high: without http.trusted_proxies
// the key is shared by everyone behind the reverse proxy. A completed
// login returns this allowance too.
const (
	startRateWindowMinutes = callbackRateWindowMinutes
	startRateMaxAttempts   = callbackRateMaxAttempts
)

// OIDCHandler serves the two endpoints of a federated login.
//
// It owns no session logic of its own: the state cookie comes from
// internal/oidc, the protocol from oidc.Provider, and the user
// resolution, group reconciliation and session creation from
// auth.AuthStore. What lives here is the composition of those, and the
// rule that the browser learns nothing from a failure beyond the fact of
// it.
type OIDCHandler struct {
	authStore federationStore
	provider  *oidc.Provider
	stateKey  []byte

	// cfg is the configuration the handler was constructed with, and
	// configSource, when set, supplies the live configuration in its
	// place; currentConfig chooses between them. Every request reads the
	// configuration once, through currentConfig, so that a SIGHUP reload
	// narrowing allowed_email_domains or remapping a Workbench group in
	// group_map applies to the next login rather than at the next
	// restart. (Removing a group from group_map instead leaves its
	// members in place, since only mapped groups are reconciled.)
	//
	// Only the policy settings can change this way. The issuer, client
	// credentials, redirect URL, scopes and claim names were baked into
	// provider when it was built at start-up, so changing them still
	// needs a restart, and config.ReloadableConfig says so.
	cfg          config.OIDCConfig
	configSource func() config.OIDCConfig

	// rateLimiter is owned by this handler and stopped by Close; it is
	// not the shared failed-login limiter, because a federated callback
	// failing is not a password guess.
	rateLimiter *auth.RateLimiter

	// startRateLimiter bounds the start endpoint, and is likewise owned
	// by this handler and stopped by Close.
	startRateLimiter *auth.RateLimiter

	// usedStates records the login states the callback has accepted, so
	// that each sealed state cookie is good for one callback only. The
	// cookie is stateless, so without this record one cookie could be
	// replayed with any number of codes for as long as it stays valid.
	usedStates *oidc.UsedStates

	ipExtractor *auth.IPExtractor
	tlsEnabled  bool
}

// federationStore is the slice of auth.AuthStore a federated login and
// a federated session refresh actually use: resolve or read the account,
// reconcile its groups, mint the session. It is an interface rather than
// the concrete store so that a test can drive the failure of each, including the
// session failure, which on the real store needs the account to change
// between two calls inside one request and is therefore not reachable
// otherwise.
//
// The exported constructor still takes *auth.AuthStore: nothing outside
// this package has any business supplying a different implementation,
// and narrowing the public signature would invite one.
type federationStore interface {
	ResolveFederatedUser(identity auth.FederatedIdentity,
		opts auth.FederationOptions) (*auth.StoredUser, error)
	ReconcileFederatedGroups(userID int64, identity auth.FederatedIdentity,
		opts auth.FederationOptions) error
	CreateFederatedSession(username, refreshToken string,
		expiresAt time.Time) (string, time.Time, error)
	GetUser(username string) (*auth.StoredUser, error)
}

// NewOIDCHandler creates the federated login handler.
//
// provider may be nil, and cfg.IsEnabled may be false; either makes both
// endpoints answer 404, so that a Workbench with OIDC switched off is
// indistinguishable from one built without it. stateKey must be the
// 32-byte key the state cookie is sealed with; a wrong-length key is not
// rejected here because oidc.SealState rejects it on the first login,
// which fails closed.
//
// The ipExtractor parameter is optional, matching NewAuthHandler: when
// it is nil, RemoteAddr is used directly and no forwarded header is
// trusted. With an extractor, X-Forwarded-Proto decides the Secure
// attribute of every cookie set here; whether it may also select the
// "__Host-" state cookie name is decided per request against the
// extractor's trusted proxy list, not by the extractor merely existing.
func NewOIDCHandler(authStore *auth.AuthStore, provider *oidc.Provider,
	cfg config.OIDCConfig, stateKey []byte, tlsEnabled bool,
	ipExtractor *auth.IPExtractor) *OIDCHandler {

	handler := newOIDCHandler(nil, provider, cfg, stateKey, tlsEnabled, ipExtractor)
	// Assigned only when non-nil, so that a nil *auth.AuthStore does not
	// become a non-nil interface holding a nil pointer, which enabled()
	// would then read as a usable store.
	if authStore != nil {
		handler.authStore = authStore
	}
	return handler
}

// newOIDCHandler is the constructor the tests use to supply a stand-in
// store. Production code goes through NewOIDCHandler.
func newOIDCHandler(authStore federationStore, provider *oidc.Provider,
	cfg config.OIDCConfig, stateKey []byte, tlsEnabled bool,
	ipExtractor *auth.IPExtractor) *OIDCHandler {

	return &OIDCHandler{
		authStore:        authStore,
		provider:         provider,
		cfg:              cfg,
		stateKey:         stateKey,
		rateLimiter:      auth.NewRateLimiter(callbackRateWindowMinutes, callbackRateMaxAttempts),
		startRateLimiter: auth.NewRateLimiter(startRateWindowMinutes, startRateMaxAttempts),
		usedStates:       oidc.NewUsedStates(),
		ipExtractor:      ipExtractor,
		tlsEnabled:       tlsEnabled,
	}
}

// SetConfigSource makes the handler read its configuration from source
// on every request instead of from the copy it was constructed with,
// which is what lets a SIGHUP reload change the login policy of a
// running server. It must be called before RegisterRoutes, since the
// field is not guarded against concurrent requests; a nil source
// restores the construction-time copy.
func (h *OIDCHandler) SetConfigSource(source func() config.OIDCConfig) {
	h.configSource = source
}

// currentConfig returns the configuration the current request should
// apply. Callers read it once per request and pass the result along, so
// that a reload landing part-way through a login cannot have one check
// apply the old policy and the next the new.
func (h *OIDCHandler) currentConfig() config.OIDCConfig {
	if h.configSource != nil {
		return h.configSource()
	}
	return h.cfg
}

// RegisterRoutes registers the two federated login endpoints. They are
// deliberately registered without the authentication wrapper: a user
// starting a login has no session yet, and the callback is how they get
// one.
func (h *OIDCHandler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc(OIDCStartPath, h.handleStart)
	mux.HandleFunc(OIDCCallbackPath, h.handleCallback)
}

// RegisterDisabledStartRoute registers the start endpoint, and only the
// start endpoint, on a deployment that has no federated login to offer.
//
// The start endpoint exists in every configuration because the login
// screen offers the provider button whenever it cannot reach the
// capabilities endpoint and so cannot know whether the button applies.
// Following it is a full-page navigation, so a bare 404 from the mux
// costs the user the login screen itself; this hands them back to it
// with a marker instead. Nothing sends a user to the callback by hand,
// so the callback stays unregistered and keeps answering 404.
func RegisterDisabledStartRoute(mux *http.ServeMux) {
	mux.HandleFunc(OIDCStartPath, handleStartUnavailable)
}

// handleStartUnavailable is the start endpoint on a deployment where
// federated login is not available, whether because the wiring never
// built a handler or because a handler was built without a usable
// provider.
func handleStartUnavailable(w http.ResponseWriter, _ *http.Request) {
	redirectTo(w, providerFailedTarget)
}

// Close stops the background cleanup goroutines belonging to the rate
// limiters this handler created, mirroring AuthHandler.Close. Callers
// must invoke it when the handler is torn down, notably in tests, or the
// goroutines outlive it.
func (h *OIDCHandler) Close() {
	if h.rateLimiter != nil {
		h.rateLimiter.Stop()
	}
	if h.startRateLimiter != nil {
		h.startRateLimiter.Stop()
	}
}

// enabled reports whether federated login is actually available. Both
// conditions matter: an operator can switch OIDC off in the
// configuration, which a reload applies at once, and a handler can be
// constructed without a provider, which no reload can supply.
func (h *OIDCHandler) enabled() bool {
	return h.enabledUnder(h.currentConfig())
}

// enabledUnder is enabled against a configuration the caller has already
// read, for the checks that must agree with the rest of one request.
func (h *OIDCHandler) enabledUnder(cfg config.OIDCConfig) bool {
	return cfg.IsEnabled() && h.provider != nil && h.authStore != nil
}

// handleStart handles GET /api/v1/auth/oidc/start, the endpoint the
// login page's federated login button points at. It mints a fresh login
// state, seals it into a short-lived cookie and redirects the browser to
// the identity provider.
func (h *OIDCHandler) handleStart(w http.ResponseWriter, r *http.Request) {
	// Federated login switched off sends the browser back to the login
	// screen with a marker, rather than answering 404, and it does so
	// before the method check so that every method answers the same way.
	// This is the same answer RegisterDisabledStartRoute gives, and for
	// the same reason: see the comment there.
	//
	// The 404 this replaced was there to make a deployment with OIDC off
	// look like one that never had the endpoint, but that secrecy does
	// not exist, because GET /api/v1/capabilities is public and reports
	// oidc_enabled to anyone who asks.
	if !h.enabled() {
		handleStartUnavailable(w, r)
		return
	}
	if !h.methodIsGET(w, r) {
		return
	}

	// Charged on every call, as handleLogin charges its total-request
	// limiter: minting a state costs nothing but this allowance, and each
	// state is worth one call to the identity provider's token endpoint.
	if !allowOn(w, h.startRateLimiter, h.extractIPFromRequest(r)) {
		return
	}

	// The raw "return" parameter is attacker-controlled; NewLoginState
	// puts it through oidc.SanitiseReturnPath, which is the open-redirect
	// guard, before it is ever stored.
	state, err := oidc.NewLoginState(r.URL.Query().Get("return"))
	if err != nil {
		// Sanitized like every other log call in this file. This one
		// carries no attacker-controlled text today, but uniformity is
		// what stops the next edit being the exception.
		//nolint:gosec // G706: error text passed through logging.SanitizeForLog
		log.Printf("[OIDC] Failed to create login state: %s",
			logging.SanitizeForLog(err.Error()))
		RespondError(w, http.StatusInternalServerError, genericCallbackError)
		return
	}

	sealed, err := oidc.SealState(h.stateKey, state)
	if err != nil {
		//nolint:gosec // G706: error text passed through logging.SanitizeForLog
		log.Printf("[OIDC] Failed to seal login state: %s",
			logging.SanitizeForLog(err.Error()))
		RespondError(w, http.StatusInternalServerError, genericCallbackError)
		return
	}

	attrs := h.stateCookieAttributes(r)
	// #nosec G124 -- Secure is conditional on requestIsSecure so that
	// local HTTP development still works; in production behind TLS
	// (direct, or via a proxy supplying X-Forwarded-Proto) it evaluates
	// to true. The "__Host-" name prefix is the stricter decision: it is
	// used only when the request provably came over HTTPS, either
	// terminated here or reported by a proxy on the configured trusted
	// list, because a browser refuses the prefix without Secure and the
	// prefix is what stops a sibling subdomain overwriting the cookie.
	// HttpOnly and SameSite are unconditional.
	http.SetCookie(w, &http.Cookie{
		Name:     attrs.name(),
		Value:    sealed,
		Path:     "/",
		MaxAge:   int(oidc.StateTTL.Seconds()),
		HttpOnly: true,
		Secure:   attrs.secure,
		// SameSite=Lax, not Strict: the callback arrives as a top-level
		// navigation from the identity provider's origin, and Strict
		// would suppress the cookie on exactly that request, making
		// every login fail with a missing state cookie.
		SameSite: http.SameSiteLaxMode,
		// No Domain attribute, deliberately: a host-only cookie cannot
		// be read or overwritten by a sibling subdomain, and the
		// "__Host-" prefix requires its absence.
	})

	redirectTo(w, h.provider.AuthCodeURL(state, h.currentConfig().AuthParams))
}

// handleCallback handles GET /api/v1/auth/oidc/callback, the endpoint
// the identity provider returns the browser to.
//
// Every failure below answers with a fixed response and logs the real
// reason. Nothing derived from the provider's response, the claims or
// the user store reaches the browser, in the body or in a header: the
// error text from internal/oidc quotes claim values and raw HTTP
// response bodies, and the error text from auth.ResolveFederatedUser
// names local accounts and their exact stored spelling.
func (h *OIDCHandler) handleCallback(w http.ResponseWriter, r *http.Request) {
	// The 404 comes first, before the method check, so that a disabled
	// endpoint answers exactly as an absent one does for every method.
	if !h.enabled() {
		http.NotFound(w, r)
		return
	}
	if !h.methodIsGET(w, r) {
		return
	}

	// Clear the state cookie before anything else can fail, so that the
	// browser drops it on every path out of this function, whether the
	// state was accepted, refused or never looked at. Server-side, a
	// state is refused a second time only once it has matched and been
	// recorded by openPresentedState.
	attrs := h.stateCookieAttributes(r)
	h.clearStateCookie(w, attrs)

	state, ok := h.openPresentedState(w, r, attrs)
	if !ok {
		return
	}

	// The rate limit is applied inside exchange, immediately before the
	// call to the identity provider, and nowhere earlier. A request that
	// fails the checks above never reaches it, so an unauthenticated
	// caller sending bare callbacks with no cookie, no state and no code
	// spends nothing: every such request is refused by openPresentedState
	// at the cost of one HMAC at most, and the allowance is charged only
	// for what the limiter exists to bound, which is calls out to the
	// provider. Charging earlier would let those free failures exhaust
	// the allowance, which without a trusted proxy list is shared by
	// everyone behind the reverse proxy, and lock federated login for
	// the whole deployment.
	ipAddress := h.extractIPFromRequest(r)
	tokens, ok := h.exchange(w, r, state, ipAddress)
	if !ok {
		return
	}

	h.completeLogin(w, r, state, tokens, ipAddress)
}

// openPresentedState performs every check that can be made before the
// authorization code is touched: that the provider did not report a
// failure, that a state cookie was presented, that it opens with this
// server's key and has not expired, and that the state query parameter
// matches the one sealed inside it.
func (h *OIDCHandler) openPresentedState(w http.ResponseWriter, r *http.Request,
	attrs stateCookieAttributes) (*oidc.LoginState, bool) {

	query := r.URL.Query()

	// The provider reporting a failure is handled before the state is
	// opened, because there is no code to exchange in that case and the
	// user most likely just canceled at the consent screen.
	if providerError := query.Get("error"); providerError != "" {
		//nolint:gosec // G706: provider-supplied text passed through logging.SanitizeForLog
		log.Printf("[OIDC] Identity provider reported an error: %s (description: %s)",
			logging.SanitizeForLog(providerError),
			logging.SanitizeForLog(query.Get("error_description")))
		redirectTo(w, providerFailedTarget)
		return nil, false
	}

	cookie, err := r.Cookie(attrs.name())
	if err != nil || cookie.Value == "" {
		log.Printf("[OIDC] Callback carried no login state cookie")
		RespondError(w, http.StatusBadRequest, genericCallbackError)
		return nil, false
	}

	state, err := oidc.OpenState(h.stateKey, cookie.Value)
	if err != nil {
		// cookie.Value is wholly attacker-controlled, and whether any of
		// it reaches this error is a decision made in another package;
		// sanitize rather than depend on that package's error strings
		// staying the shape they are today.
		//nolint:gosec // G706: error text passed through logging.SanitizeForLog
		log.Printf("[OIDC] Failed to open the login state cookie: %s",
			logging.SanitizeForLog(err.Error()))
		RespondError(w, http.StatusBadRequest, genericCallbackError)
		return nil, false
	}

	// Constant time, not "==": the state value is a secret this server
	// issued, and an early-exit comparison tells anyone who can time the
	// response how much of a guess was right. The comparison happens
	// before the authorization code is read at all, so a forged callback
	// never reaches the token endpoint.
	if subtle.ConstantTimeCompare([]byte(query.Get("state")), []byte(state.State)) != 1 {
		log.Printf("[OIDC] Callback state parameter did not match the login state cookie")
		RespondError(w, http.StatusBadRequest, genericCallbackError)
		return nil, false
	}

	// A state is good for one callback. Clearing the cookie above only
	// asks the browser to forget it; a caller replaying the cookie by
	// hand ignores that, so the refusal has to be made here. It comes
	// after the checks above, so that only a genuine, matching state is
	// recorded, and before the authorization code is looked at, so that
	// a replay never reaches the token endpoint or the rate limit.
	if !h.usedStates.MarkUsed(state.State) {
		log.Printf("[OIDC] Callback presented a login state that has already been used")
		RespondError(w, http.StatusBadRequest, genericCallbackError)
		return nil, false
	}

	return state, true
}

// exchange redeems the authorization code and returns the verified
// identity, with the refresh token and expiry that came with it, having
// reported any failure to the browser itself. It is also where the
// per-client rate limit is charged, immediately before the call to the
// provider, so that the limit bounds exactly what it claims to bound;
// see the comment in handleCallback.
func (h *OIDCHandler) exchange(w http.ResponseWriter, r *http.Request,
	state *oidc.LoginState, ipAddress string) (*oidc.Tokens, bool) {

	code := r.URL.Query().Get("code")
	if code == "" {
		log.Printf("[OIDC] Callback carried no authorization code")
		RespondError(w, http.StatusBadRequest, genericCallbackError)
		return nil, false
	}

	if !h.allowRequest(w, ipAddress) {
		return nil, false
	}

	// An explicit timeout, on a context derived from the request so that
	// a browser going away still cancels the exchange. Without the
	// timeout, the libraries beneath Exchange use http.DefaultClient,
	// which waits forever.
	ctx, cancel := context.WithTimeout(r.Context(), exchangeTimeout)
	defer cancel()

	tokens, err := h.provider.Exchange(ctx, code, state)
	if err != nil {
		// This error can embed the token endpoint's raw response body
		// and claim values from the ID token, so it goes to the log and
		// nowhere else.
		//nolint:gosec // G706: provider-supplied text passed through logging.SanitizeForLog
		log.Printf("[OIDC] Authorization code exchange failed: %s",
			logging.SanitizeForLog(err.Error()))
		redirectTo(w, loginFailedTarget)
		return nil, false
	}

	return tokens, true
}

// completeLogin turns a verified identity into a session, applying the
// operator's email domain policy, resolving the Workbench account and
// reconciling its group membership on the way. The session expires with
// the ID token, and keeps the refresh token, if the provider issued one,
// in memory so that the session can be extended (issue #742).
func (h *OIDCHandler) completeLogin(w http.ResponseWriter, r *http.Request,
	state *oidc.LoginState, tokens *oidc.Tokens, ipAddress string) {

	identity := tokens.Identity
	logIdentityDiagnostics(identity)

	// One read of the configuration serves every policy decision below.
	// It is checked for enabled again because a reload switching
	// federated login off may have landed whilst the code exchange was
	// in flight, and a login that started before the switch must not be
	// the one that gets through after it.
	cfg := h.currentConfig()
	if !h.enabledUnder(cfg) {
		log.Printf("[OIDC] Refusing federated login: federated login was switched off during the login")
		redirectTo(w, loginFailedTarget)
		return
	}

	if !emailDomainAllowed(cfg, identity) {
		//nolint:gosec // G706: subject passed through logging.SanitizeForLog
		log.Printf("[OIDC] Refusing subject %s: its email address is not in an allowed domain",
			logging.SanitizeForLog(identity.Subject))
		redirectTo(w, loginFailedTarget)
		return
	}

	federated := federatedIdentity(identity)
	opts := federationOptions(cfg)

	user, err := h.authStore.ResolveFederatedUser(federated, opts)
	if err != nil {
		// Never switch on this error. Its text distinguishes an unknown
		// subject from a disabled account from a username collision, and
		// the collision case quotes the stored spelling of the local
		// account it collided with.
		//nolint:gosec // G706: error text passed through logging.SanitizeForLog
		log.Printf("[OIDC] Refusing federated login: %s", logging.SanitizeForLog(err.Error()))
		redirectTo(w, loginFailedTarget)
		return
	}

	// A reconciliation failure fails the login. A user whose group
	// membership was only partly applied must not be handed a session:
	// the steps run revocations first, so a partial application can only
	// be missing grants, but a login that silently confers the wrong
	// privileges is worse than one that does not happen.
	if err := h.authStore.ReconcileFederatedGroups(user.ID, federated, opts); err != nil {
		//nolint:gosec // G706: error text passed through logging.SanitizeForLog
		log.Printf("[OIDC] Refusing federated login: %s", logging.SanitizeForLog(err.Error()))
		redirectTo(w, loginFailedTarget)
		return
	}

	token, expiration, err := h.authStore.CreateFederatedSession(user.Username,
		tokens.RefreshToken, tokens.Expiry)
	if err != nil {
		//nolint:gosec // G706: error text passed through logging.SanitizeForLog
		log.Printf("[OIDC] Refusing federated login: %s", logging.SanitizeForLog(err.Error()))
		redirectTo(w, loginFailedTarget)
		return
	}

	// A session that a refresh can extend outlives the expiry it starts
	// with, so its cookie is left without one and lasts for the browser
	// session; the server decides when the session ends. A session with
	// no refresh token ends at that expiry, and its cookie says so.
	cookieExpiry := expiration
	if tokens.RefreshToken != "" {
		cookieExpiry = time.Time{}
	}

	secure := requestIsSecure(r, h.tlsEnabled, h.ipExtractor)
	// #nosec G124 -- Secure is conditional on requestIsSecure for the
	// same reason as in handleLogin, whose cookie attributes this
	// deliberately matches, bar the expiry, so that a federated session
	// is otherwise indistinguishable from a local one to the browser.
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Path:     "/",
		Expires:  cookieExpiry,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})

	// A login that worked gives back the unit it spent on each limiter.
	// Without this, the budget is spent by success as readily as by
	// abuse, and on a deployment with no trusted proxy list configured
	// that budget is shared by everyone behind the reverse proxy. It is a
	// refund of one unit, not a reset of the address's count, so that a
	// user who can complete a login cannot use it to wipe the allowance
	// clean and so lift the bound on calls to the provider's token
	// endpoint.
	if ipAddress != "" {
		if h.rateLimiter != nil {
			h.rateLimiter.Refund(ipAddress)
		}
		if h.startRateLimiter != nil {
			h.startRateLimiter.Refund(ipAddress)
		}
	}

	//nolint:gosec // G706: username passed through logging.SanitizeForLog
	log.Printf("[OIDC] Federated login succeeded for %s", logging.SanitizeForLog(user.Username))

	// state.ReturnPath went through oidc.SanitiseReturnPath when the
	// state was created, and its result is safe only when used exactly
	// as returned: decoding it here, with url.PathUnescape or anything
	// else, would reintroduce the percent-encoded open redirects that
	// function exists to reject.
	redirectTo(w, state.ReturnPath)
}

// logIdentityDiagnostics reports, once per login, what the claim
// extraction had to drop. None of it fails a login, and all of it means
// the operator's provider is sending something the Workbench cannot use,
// which is invisible without this.
func logIdentityDiagnostics(identity *oidc.Identity) {
	if identity.SkippedGroups > 0 {
		//nolint:gosec // G706: subject passed through logging.SanitizeForLog
		log.Printf("[OIDC] Skipped %d unusable value(s) in the groups claim for subject %s",
			identity.SkippedGroups, logging.SanitizeForLog(identity.Subject))
	}
	if identity.UnexpectedGroupsClaimShape != "" {
		//nolint:gosec // G706: both values passed through logging.SanitizeForLog
		log.Printf("[OIDC] Groups claim for subject %s had unexpected shape %s; no groups were read",
			logging.SanitizeForLog(identity.Subject),
			logging.SanitizeForLog(identity.UnexpectedGroupsClaimShape))
	}
	if len(identity.DroppedClaims) > 0 {
		// Names only. DroppedClaims never holds the values, which are
		// the untrusted part, and this must not start logging them.
		//nolint:gosec // G706: both values passed through logging.SanitizeForLog
		log.Printf("[OIDC] Dropped unusable claim(s) %s for subject %s",
			logging.SanitizeForLog(strings.Join(identity.DroppedClaims, ", ")),
			logging.SanitizeForLog(identity.Subject))
	}
}

// emailDomainAllowed applies the operator's allowed_email_domains list.
//
// An empty list means no restriction. A non-empty one means the address
// must be present, must have been verified by the provider, and must sit
// in a listed domain. Absent and rejected addresses are refused rather
// than waved through: Identity.Email is empty both when the provider
// sent nothing and when it sent something unusable, and on a provider
// where users edit their own profile, emptying the field would otherwise
// be a way past the check. An unverified address is refused for the
// same reason in a different costume: it is the user's assertion about
// themselves, not the provider's.
func emailDomainAllowed(cfg config.OIDCConfig, identity *oidc.Identity) bool {
	if len(cfg.AllowedEmailDomains) == 0 {
		return true
	}
	if identity.Email == "" || identity.EmailRejected || !identity.EmailVerified {
		return false
	}

	at := strings.LastIndex(identity.Email, "@")
	if at < 0 || at == len(identity.Email)-1 {
		return false
	}
	domain := identity.Email[at+1:]

	for _, allowed := range cfg.AllowedEmailDomains {
		// A leading "@" is trimmed so that an operator who wrote
		// "@example.com" gets what they plainly meant rather than a
		// silent lockout. Comparison is case-insensitive because a
		// domain name is.
		trimmed := strings.TrimPrefix(strings.TrimSpace(allowed), "@")
		if trimmed != "" && strings.EqualFold(trimmed, domain) {
			return true
		}
	}
	return false
}

// federationOptions translates the operator's OIDC configuration into
// the federation policy auth.AuthStore applies. It is the only place the
// two vocabularies meet.
func federationOptions(cfg config.OIDCConfig) auth.FederationOptions {
	return auth.FederationOptions{
		ProvisionUsers: cfg.ProvisionUsersEnabled(),
		GroupMap:       cfg.GroupMap,
		SuperuserGroup: cfg.SuperuserGroup,
	}
}

// federatedIdentity converts the protocol package's Identity into the
// auth package's FederatedIdentity. The two packages deliberately do not
// import one another, so the conversion lives here, in the one place
// that knows about both.
//
// The diagnostic fields (SkippedGroups, UnexpectedGroupsClaimShape,
// DroppedClaims, EmailRejected) are deliberately not carried across:
// they are for the log, and nothing in the auth store may make a
// decision on them.
func federatedIdentity(identity *oidc.Identity) auth.FederatedIdentity {
	return auth.FederatedIdentity{
		Issuer:      identity.Issuer,
		Subject:     identity.Subject,
		Username:    identity.Username,
		DisplayName: identity.DisplayName,
		Email:       identity.Email,
		Groups:      identity.Groups,
	}
}

// clearStateCookie expires the state cookie. It repeats the Path,
// HttpOnly, Secure and SameSite attributes the cookie was set with,
// because a browser matches on name, domain and path when deciding
// whether one Set-Cookie replaces another, and a mismatch leaves the
// original in place.
func (h *OIDCHandler) clearStateCookie(w http.ResponseWriter, attrs stateCookieAttributes) {
	// #nosec G124 -- mirrors the flags handleStart set the cookie with;
	// a clear-cookie whose flags differ does not clear anything.
	http.SetCookie(w, &http.Cookie{
		Name:     attrs.name(),
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   attrs.secure,
		SameSite: http.SameSiteLaxMode,
	})
}

// allowRequest spends one unit of the caller's per-IP allowance,
// answering 429 and returning false when none is left.
//
// It is called from exchange, immediately before the call to the
// identity provider, and from nowhere else, because the point is to
// bound how often this endpoint can be made to call out to the provider
// and nothing that fails before that call costs anything worth bounding.
// The check and the record are one operation under one lock, so
// concurrent callers cannot all pass the check and then all record. A
// login that completes hands its allowance back again, in
// completeLogin, so that working logins do not spend a budget that,
// without a trusted proxy list, is shared by everyone behind the
// reverse proxy.
func (h *OIDCHandler) allowRequest(w http.ResponseWriter, ipAddress string) bool {
	return allowOn(w, h.rateLimiter, ipAddress)
}

// allowOn spends one unit of ipAddress's allowance on limiter, answering
// 429 and returning false when none is left. A nil limiter, or a request
// whose IP cannot be determined, is let through, as in AuthHandler.
func allowOn(w http.ResponseWriter, limiter *auth.RateLimiter, ipAddress string) bool {
	if limiter == nil || ipAddress == "" {
		return true
	}

	if !limiter.CheckAndRecord(ipAddress) {
		RespondError(w, http.StatusTooManyRequests,
			"Too many login requests, please try again later")
		return false
	}
	return true
}

// extractIPFromRequest returns the client IP for rate limiting, trusting
// forwarded headers only through the configured IPExtractor, which in
// turn trusts them only from configured proxies.
func (h *OIDCHandler) extractIPFromRequest(r *http.Request) string {
	if h.ipExtractor != nil {
		return h.ipExtractor.ExtractIP(r)
	}
	return r.RemoteAddr
}

// stateCookieAttributes holds the two per-request decisions the state
// cookie depends on. They are made by two different rules, in
// request_security.go: the Secure attribute follows requestIsSecure,
// which believes X-Forwarded-Proto from any proxy, and the "__Host-"
// name prefix follows requestIsProvablySecure, which believes it only
// from a proxy on the configured trusted list. The second implies the
// first, so a prefixed cookie always carries the attribute the prefix
// requires. The two are read together and carried together so that the
// cookie is set, read and cleared under one name with one set of flags.
type stateCookieAttributes struct {
	secure   bool
	prefixed bool
}

// name returns the cookie name the attributes select.
func (a stateCookieAttributes) name() string {
	return oidc.StateCookieNameFor(a.prefixed)
}

// stateCookieAttributes decides the state cookie's name and Secure
// attribute for this request, using the shared rules so that the
// X-Forwarded-Proto trust decision matches AuthHandler's exactly.
func (h *OIDCHandler) stateCookieAttributes(r *http.Request) stateCookieAttributes {
	return stateCookieAttributes{
		secure:   requestIsSecure(r, h.tlsEnabled, h.ipExtractor),
		prefixed: requestIsProvablySecure(r, h.tlsEnabled, h.ipExtractor),
	}
}

// methodIsGET rejects anything but GET, which is all either endpoint
// ever sees: the browser is redirected to both.
func (h *OIDCHandler) methodIsGET(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return false
	}
	return true
}

// redirectTo sends a 302 with an empty body.
//
// It does the redirect by hand rather than through http.Redirect because
// the target must reach the Location header exactly as it was computed:
// state.ReturnPath is the output of oidc.SanitiseReturnPath, which is
// safe only when it is neither decoded nor re-encoded, and an empty body
// removes any question of provider-influenced text being reflected into
// one.
func redirectTo(w http.ResponseWriter, target string) {
	w.Header().Set("Location", target)
	w.WriteHeader(http.StatusFound)
}
