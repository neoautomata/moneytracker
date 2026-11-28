// Package auth handles request authentication, proxy identity checks, and CSRF protection.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"github.com/neoautomata/moneytracker/internal/model"
	"github.com/neoautomata/moneytracker/internal/store"
)

type userContextKey struct{}

type peerIdentityContextKey struct{}

type peerAuthRequiredContextKey struct{}

type trustedProxyContextKey struct{}

// CSRFCookieName defines the cookie name for CSRF tokens.
const CSRFCookieName = "moneytracker_csrf"

// UserLookup gets a user account by username for authentication.
type UserLookup interface {
	GetUserByUsername(ctx context.Context, username string) (model.User, error)
}

// UserFromContext gets the authenticated user from the request context.
func UserFromContext(ctx context.Context) (model.User, bool) {
	u, ok := ctx.Value(userContextKey{}).(model.User)
	return u, ok
}

// withUser returns a copy of the context containing the authenticated user.
func withUser(ctx context.Context, u model.User) context.Context {
	return context.WithValue(ctx, userContextKey{}, u)
}

// WithPeerIdentity attaches a verified peer username to the request context.
func WithPeerIdentity(ctx context.Context, username string) context.Context {
	return context.WithValue(ctx, peerIdentityContextKey{}, username)
}

// PeerIdentityFromContext gets the verified peer username from the request context.
func PeerIdentityFromContext(ctx context.Context) (string, bool) {
	u, ok := ctx.Value(peerIdentityContextKey{}).(string)
	return u, ok
}

// WithPeerAuthRequired marks the request context as requiring peer authentication.
func WithPeerAuthRequired(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, peerAuthRequiredContextKey{}, true)
}

// IsPeerAuthRequired checks whether the request context requires peer authentication.
func IsPeerAuthRequired(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	required, ok := ctx.Value(peerAuthRequiredContextKey{}).(bool)
	return ok && required
}

// WithTrustedProxy marks the request context as a trusted proxy connection.
func WithTrustedProxy(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, trustedProxyContextKey{}, true)
}

// IsTrustedProxyContext checks whether the request context marks a trusted proxy connection.
func IsTrustedProxyContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	trusted, ok := ctx.Value(trustedProxyContextKey{}).(bool)
	return ok && trusted
}

// IsTrustedProxy checks whether the request comes from a trusted proxy context or prefix.
func IsTrustedProxy(r *http.Request, trustedProxies []netip.Prefix) bool {
	if r == nil {
		return false
	}
	if IsTrustedProxyContext(r.Context()) {
		return true
	}
	if len(trustedProxies) == 0 {
		return false
	}
	clientIP, err := parseClientIP(r.RemoteAddr)
	if err != nil {
		return false
	}
	for _, prefix := range trustedProxies {
		if prefix.Contains(clientIP) {
			return true
		}
	}
	return false
}

// IsRequestHTTPS checks whether the client reached the server over HTTPS.
func IsRequestHTTPS(r *http.Request, trustedProxies []netip.Prefix) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	if !IsTrustedProxy(r, trustedProxies) {
		return false
	}
	proto := r.Header.Get("X-Forwarded-Proto")
	first, _, _ := strings.Cut(proto, ",")
	return strings.EqualFold(strings.TrimSpace(first), "https")
}

// IdentityFromRequest reads a verified username from a trusted proxy header or peer context.
func IdentityFromRequest(r *http.Request, headerName string, trustedProxies []netip.Prefix) (string, bool) {
	if r == nil {
		return "", false
	}

	if IsTrustedProxy(r, trustedProxies) {
		values := r.Header.Values(headerName)
		if len(values) != 1 {
			return "", false
		}
		username := strings.TrimSpace(values[0])
		if err := model.ValidateUsername(username); err != nil {
			return "", false
		}
		return username, true
	}

	if peer, ok := PeerIdentityFromContext(r.Context()); ok {
		username := strings.TrimSpace(peer)
		if username != "" {
			if err := model.ValidateUsername(username); err != nil {
				return "", false
			}
			return username, true
		}
	}

	return "", false
}

// RequireUser returns middleware that rejects unauthenticated requests with HTTP status 401.
func RequireUser(lookup UserLookup, headerName string, trustedProxies []netip.Prefix) func(http.Handler) http.Handler {
	return requireUser(lookup, headerName, trustedProxies, false)
}

// RequireAdmin returns middleware that requires an authenticated administrator.
func RequireAdmin(lookup UserLookup, headerName string, trustedProxies []netip.Prefix) func(http.Handler) http.Handler {
	return requireUser(lookup, headerName, trustedProxies, true)
}

// requireUser builds authentication middleware and optionally checks administrator status.
func requireUser(lookup UserLookup, headerName string, trustedProxies []netip.Prefix, requireAdmin bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			username, ok := IdentityFromRequest(r, headerName, trustedProxies)
			if !ok {
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}

			user, err := lookup.GetUserByUsername(r.Context(), username)
			if err != nil {
				if errors.Is(err, store.ErrUserNotFound) {
					http.Error(w, "Unauthorized", http.StatusUnauthorized)
					return
				}
				http.Error(w, "The server failed to load the user account.", http.StatusInternalServerError)
				return
			}

			if requireAdmin && !user.IsAdmin {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}

			ctx := withUser(r.Context(), user)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// validateSameOrigin checks same-origin headers on HTTP requests that change state.
func validateSameOrigin(r *http.Request, trustedProxies []netip.Prefix) bool {
	if r == nil {
		return false
	}

	method := strings.ToUpper(r.Method)
	if method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions {
		return true
	}

	expectedScheme := "http"
	if IsRequestHTTPS(r, trustedProxies) {
		expectedScheme = "https"
	}

	sfsValues := r.Header.Values("Sec-Fetch-Site")
	if len(sfsValues) > 1 {
		return false
	}
	hasSecFetchSite := len(sfsValues) == 1
	if hasSecFetchSite {
		sfs := strings.ToLower(strings.TrimSpace(sfsValues[0]))
		if sfs != "same-origin" && sfs != "none" {
			return false
		}
	}

	originValues := r.Header.Values("Origin")
	if len(originValues) > 1 {
		return false
	}
	hasOrigin := len(originValues) == 1
	if hasOrigin {
		origin := strings.TrimSpace(originValues[0])
		if origin == "" || strings.EqualFold(origin, "null") || strings.TrimSpace(r.Host) == "" {
			return false
		}
		parsed, err := url.Parse(origin)
		if err != nil {
			return false
		}
		scheme := strings.ToLower(parsed.Scheme)
		if scheme != "http" && scheme != "https" {
			return false
		}
		if scheme != expectedScheme {
			return false
		}
		if !strings.EqualFold(parsed.Host, r.Host) {
			return false
		}
		if parsed.User != nil || parsed.Opaque != "" || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
			return false
		}
	}

	if !hasSecFetchSite && !hasOrigin {
		refValues := r.Header.Values("Referer")
		if len(refValues) > 1 {
			return false
		}
		if len(refValues) == 1 {
			ref := strings.TrimSpace(refValues[0])
			if ref == "" || strings.TrimSpace(r.Host) == "" {
				return false
			}
			parsed, err := url.Parse(ref)
			if err != nil {
				return false
			}
			scheme := strings.ToLower(parsed.Scheme)
			if scheme != expectedScheme {
				return false
			}
			if !strings.EqualFold(parsed.Host, r.Host) {
				return false
			}
		}
	}

	return true
}

// isValidCSRFToken checks that token contains 64 lowercase hexadecimal characters.
func isValidCSRFToken(token string) bool {
	if len(token) != 64 {
		return false
	}
	for i := 0; i < len(token); i++ {
		c := token[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func csrfCookieValues(r *http.Request) []string {
	var values []string
	for _, c := range r.Cookies() {
		if c.Name == CSRFCookieName {
			values = append(values, c.Value)
		}
	}
	return values
}

// EnsureCSRFToken reads or creates a cookie with a cryptographic CSRF token.
func EnsureCSRFToken(w http.ResponseWriter, r *http.Request, trustedProxies []netip.Prefix) string {
	values := csrfCookieValues(r)
	if len(values) == 1 && isValidCSRFToken(values[0]) {
		return values[0]
	}

	rawBytes := make([]byte, 32)
	_, _ = rand.Read(rawBytes)
	token := hex.EncodeToString(rawBytes)

	http.SetCookie(w, &http.Cookie{
		Name:     CSRFCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   IsRequestHTTPS(r, trustedProxies),
	})

	return token
}

// ValidateCSRF checks same-origin headers and matches the CSRF cookie against the form token.
func ValidateCSRF(r *http.Request, formToken string, trustedProxies []netip.Prefix) bool {
	if !validateSameOrigin(r, trustedProxies) {
		return false
	}

	values := csrfCookieValues(r)
	if len(values) != 1 {
		return false
	}

	cookieToken := values[0]
	if !isValidCSRFToken(cookieToken) || !isValidCSRFToken(formToken) {
		return false
	}

	return subtle.ConstantTimeCompare([]byte(cookieToken), []byte(formToken)) == 1
}

func parseClientIP(remoteAddr string) (netip.Addr, error) {
	if ap, err := netip.ParseAddrPort(remoteAddr); err == nil {
		return ap.Addr().WithZone("").Unmap(), nil
	}
	if host, port, err := net.SplitHostPort(remoteAddr); err == nil {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return netip.Addr{}, err
		}
		addr, err := netip.ParseAddr(host)
		if err != nil {
			return netip.Addr{}, err
		}
		return addr.WithZone("").Unmap(), nil
	}
	addr, err := netip.ParseAddr(remoteAddr)
	if err != nil {
		return netip.Addr{}, err
	}
	return addr.WithZone("").Unmap(), nil
}
