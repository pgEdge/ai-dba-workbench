/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"strings"

	"github.com/pgedge/ai-workbench/server/internal/auth"
)

// sessionWriteGuard refuses a state-changing request whose credential is
// the session cookie, or which asks for one at the login endpoint, unless
// the browser places it on the client's own origin and any body it
// carries is JSON. A browser attaches the cookie to a same-site request
// another page starts, and only a non-JSON Content-Type lets that page
// skip the CORS preflight, so both checks are needed. Requests
// authenticated by an Authorization header, which no page can add
// without a preflight, pass untouched.
func sessionWriteGuard(allowedOrigin string) func(http.Handler) http.Handler {
	allowed := normalizeOrigin(allowedOrigin)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isSafeMethod(r.Method) || (!auth.CredentialFromCookie(r) &&
				path.Clean(r.URL.Path) != auth.LoginPath) {
				next.ServeHTTP(w, r)
				return
			}
			if !sameOriginRequest(r, allowedOrigin, allowed) {
				writeRESTError(w, http.StatusForbidden,
					"Cross-origin request refused")
				return
			}
			if requestHasBody(r) && !isJSONContentType(r.Header) {
				writeRESTError(w, http.StatusUnsupportedMediaType,
					"Content-Type must be application/json")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// isSafeMethod reports whether a method is one that must not change
// state.
func isSafeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	return false
}

// sameOriginRequest reports whether a request comes from the server's
// own origin or the configured CORS origin. Sec-Fetch-Site, which a page
// cannot set, decides when present. Without it, a present Origin must
// match; a request with neither is from a non-browser client.
func sameOriginRequest(r *http.Request, configured, normalized string) bool {
	site := r.Header.Values("Sec-Fetch-Site")
	if len(site) > 1 {
		return false
	}
	if len(site) == 1 {
		switch site[0] {
		case "same-origin", "none":
			return true
		case "same-site", "cross-site":
			return originConfigured(r.Header, configured, normalized)
		}
		return false
	}
	// Neither header: a non-browser client, since every browser since
	// 2020 sends Origin on a POST.
	if _, present := r.Header["Origin"]; !present {
		return true
	}
	return originConfigured(r.Header, configured, normalized) ||
		originIsRequestOwn(r)
}

// originConfigured reports whether the request carries an Origin that
// matches the configured CORS origin. A wildcard matches nothing here:
// it is accepted only with authentication off, where there is no
// session to protect.
func originConfigured(h http.Header, configured, normalized string) bool {
	_, present := h["Origin"]
	return present && configured != "*" && originAllowed(h, configured, normalized)
}

// originIsRequestOwn reports whether the Origin header names the origin
// the request was sent to. Behind a proxy that origin is taken from
// X-Forwarded-Proto and X-Forwarded-Host when present: a page cannot add
// either to a request without a preflight, so they cannot widen what
// passes here.
func originIsRequestOwn(r *http.Request) bool {
	values := r.Header["Origin"]
	if len(values) != 1 {
		return false
	}
	origin := normalizeOrigin(values[0])
	if origin == "" {
		return false
	}

	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if proto := strings.ToLower(firstHeaderValue(r.Header, "X-Forwarded-Proto")); proto == "http" || proto == "https" {
		scheme = proto
	}
	for _, host := range []string{r.Host, firstHeaderValue(r.Header, "X-Forwarded-Host")} {
		if host != "" && normalizeOrigin(scheme+"://"+host) == origin {
			return true
		}
	}
	return false
}

// firstHeaderValue returns the first comma-separated element of a
// header, as a proxy chain appends its own entries after it.
func firstHeaderValue(h http.Header, key string) string {
	first, _, _ := strings.Cut(h.Get(key), ",")
	return strings.TrimSpace(first)
}

// requestHasBody reports whether a request carries a body. A body of
// unknown length is peeked at and restored; a read error counts as a
// body so that the Content-Type check still applies.
func requestHasBody(r *http.Request) bool {
	if r.ContentLength > 0 {
		return true
	}
	if r.ContentLength == 0 || r.Body == nil || r.Body == http.NoBody {
		return false
	}
	var first [1]byte
	n, err := io.ReadFull(r.Body, first[:])
	r.Body = peekedBody{io.MultiReader(bytes.NewReader(first[:n]), r.Body), r.Body}
	return n > 0 || !errors.Is(err, io.EOF)
}

// peekedBody replays the bytes requestHasBody read ahead of the rest of
// the original body, which it still closes.
type peekedBody struct {
	io.Reader
	io.Closer
}

// isJSONContentType reports whether the request declares exactly one
// Content-Type whose media type is application/json.
func isJSONContentType(h http.Header) bool {
	values := h.Values("Content-Type")
	if len(values) != 1 {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(values[0])
	return err == nil && mediaType == "application/json"
}

// writeRESTError writes the REST API's {"error": message} body.
func writeRESTError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(map[string]string{"error": message}); err != nil {
		fmt.Fprintf(os.Stderr, "WARNING: Failed to encode error response: %v\n", err)
	}
}
