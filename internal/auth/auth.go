// Package auth handles request authentication, proxy identity checks, and CSRF protection.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"net/netip"
	"net/url"
	"strings"

	"github.com/neoautomata/moneytracker/internal/model"
)

type userContextKey struct{}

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

// IdentityFromRequest reads and checks the username from the proxy header.
func IdentityFromRequest(r *http.Request, headerName string, trustedProxies []netip.Prefix) (string, bool) {
	if len(trustedProxies) > 0 {
		remoteAddr := r.RemoteAddr
		clientIP, err := parseClientIP(remoteAddr)
		if err != nil {
			return "", false
		}
		trusted := false
		for _, prefix := range trustedProxies {
			if prefix.Contains(clientIP) {
				trusted = true
				break
			}
		}
		if !trusted {
			return "", false
		}
	}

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
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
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
func validateSameOrigin(r *http.Request) bool {
	method := strings.ToUpper(r.Method)
	if method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions {
		return true
	}

	secFetchSite := r.Header.Get("Sec-Fetch-Site")
	if secFetchSite != "" {
		if secFetchSite == "cross-site" || secFetchSite == "same-site" {
			return false
		}
	}

	origin := r.Header.Get("Origin")
	if origin != "" {
		parsed, err := url.Parse(origin)
		if err != nil {
			return false
		}
		if !strings.EqualFold(parsed.Host, r.Host) {
			return false
		}
	}

	return true
}

// EnsureCSRFToken reads or creates a cookie with a cryptographic CSRF token.
func EnsureCSRFToken(w http.ResponseWriter, r *http.Request) string {
	if cookie, err := r.Cookie(CSRFCookieName); err == nil && len(cookie.Value) == 64 {
		return cookie.Value
	}

	rawBytes := make([]byte, 32)
	_, _ = rand.Read(rawBytes)
	token := hex.EncodeToString(rawBytes)

	secure := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	http.SetCookie(w, &http.Cookie{
		Name:     CSRFCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   secure,
	})

	return token
}

// ValidateCSRF checks same-origin headers and matches the CSRF cookie against the form token.
func ValidateCSRF(r *http.Request, formToken string) bool {
	if !validateSameOrigin(r) {
		return false
	}

	cookie, err := r.Cookie(CSRFCookieName)
	if err != nil || cookie.Value == "" || formToken == "" {
		return false
	}

	if len(cookie.Value) != len(formToken) {
		return false
	}

	return subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(formToken)) == 1
}

func parseClientIP(remoteAddr string) (netip.Addr, error) {
	if ap, err := netip.ParseAddrPort(remoteAddr); err == nil {
		return ap.Addr().Unmap(), nil
	}
	addr, err := netip.ParseAddr(remoteAddr)
	if err != nil {
		return netip.Addr{}, err
	}
	return addr.Unmap(), nil
}
