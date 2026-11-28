package auth

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/neoautomata/moneytracker/internal/model"
	"github.com/neoautomata/moneytracker/internal/store"
)

type mockLookup struct {
	users map[string]model.User
	err   error
}

func (m *mockLookup) GetUserByUsername(ctx context.Context, username string) (model.User, error) {
	if m.err != nil {
		return model.User{}, m.err
	}
	u, ok := m.users[username]
	if !ok {
		return model.User{}, store.ErrUserNotFound
	}
	return u, nil
}

func TestIdentityFromRequest(t *testing.T) {
	proxies := []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("127.0.0.1/32"),
		netip.MustParsePrefix("fe80::/10"),
	}

	tests := []struct {
		name       string
		remoteAddr string
		headerName string
		headerVal  string
		peerUser   string
		hasPeer    bool
		proxies    []netip.Prefix
		wantUser   string
		wantOK     bool
	}{
		{
			name:       "valid trusted proxy",
			remoteAddr: "10.1.2.3:54321",
			headerName: "X-Webauth-User",
			headerVal:  "alice",
			proxies:    proxies,
			wantUser:   "alice",
			wantOK:     true,
		},
		{
			name:       "ipv4 mapped ipv6 trusted proxy",
			remoteAddr: "[::ffff:127.0.0.1]:12345",
			headerName: "X-Webauth-User",
			headerVal:  "alice",
			proxies:    proxies,
			wantUser:   "alice",
			wantOK:     true,
		},
		{
			name:       "ipv4 mapped ipv6 subnet trusted proxy",
			remoteAddr: "[::ffff:10.5.6.7]:54321",
			headerName: "X-Webauth-User",
			headerVal:  "alice",
			proxies:    proxies,
			wantUser:   "alice",
			wantOK:     true,
		},
		{
			name:       "ipv6 with zone trusted proxy",
			remoteAddr: "[fe80::1%eth0]:54321",
			headerName: "X-Webauth-User",
			headerVal:  "alice",
			proxies:    proxies,
			wantUser:   "alice",
			wantOK:     true,
		},
		{
			name:       "ipv4 mapped ipv6 untrusted proxy",
			remoteAddr: "[::ffff:192.168.1.1]:8080",
			headerName: "X-Webauth-User",
			headerVal:  "alice",
			proxies:    proxies,
			wantUser:   "",
			wantOK:     false,
		},
		{
			name:       "untrusted proxy ip",
			remoteAddr: "192.168.1.50:12345",
			headerName: "X-Webauth-User",
			headerVal:  "alice",
			proxies:    proxies,
			wantUser:   "",
			wantOK:     false,
		},
		{
			name:       "empty proxies fails closed and rejects spoofed header",
			remoteAddr: "192.168.1.50:12345",
			headerName: "X-Webauth-User",
			headerVal:  "alice",
			proxies:    nil,
			wantUser:   "",
			wantOK:     false,
		},
		{
			name:       "peer identity succeeds when proxies empty",
			remoteAddr: "100.64.0.1:4321",
			headerName: "X-Webauth-User",
			headerVal:  "spoofed",
			peerUser:   "tailscale-user",
			hasPeer:    true,
			proxies:    nil,
			wantUser:   "tailscale-user",
			wantOK:     true,
		},
		{
			name:       "peer identity trimmed",
			remoteAddr: "100.64.0.1:4321",
			headerName: "X-Webauth-User",
			peerUser:   "  bob  ",
			hasPeer:    true,
			proxies:    nil,
			wantUser:   "bob",
			wantOK:     true,
		},
		{
			name:       "peer identity whitespace only rejected",
			remoteAddr: "100.64.0.1:4321",
			headerName: "X-Webauth-User",
			peerUser:   "   ",
			hasPeer:    true,
			proxies:    nil,
			wantUser:   "",
			wantOK:     false,
		},
		{
			name:       "peer identity invalid control char rejected",
			remoteAddr: "100.64.0.1:4321",
			headerName: "X-Webauth-User",
			peerUser:   "bob\x00",
			hasPeer:    true,
			proxies:    nil,
			wantUser:   "",
			wantOK:     false,
		},
		{
			name:       "trusted proxy header takes precedence over peer identity",
			remoteAddr: "10.1.2.3:54321",
			headerName: "X-Webauth-User",
			headerVal:  "proxy-alice",
			peerUser:   "peer-bob",
			hasPeer:    true,
			proxies:    proxies,
			wantUser:   "proxy-alice",
			wantOK:     true,
		},
		{
			name:       "trusted proxy without header does not fall back to peer identity",
			remoteAddr: "10.1.2.3:54321",
			headerName: "X-Webauth-User",
			headerVal:  "",
			peerUser:   "peer-bob",
			hasPeer:    true,
			proxies:    proxies,
			wantUser:   "",
			wantOK:     false,
		},
		{
			name:       "peer identity used when remote address outside trusted proxies",
			remoteAddr: "100.64.0.1:54321",
			headerName: "X-Webauth-User",
			headerVal:  "spoofed",
			peerUser:   "peer-bob",
			hasPeer:    true,
			proxies:    proxies,
			wantUser:   "peer-bob",
			wantOK:     true,
		},
		{
			name:       "empty username header",
			remoteAddr: "127.0.0.1:8080",
			headerName: "X-Webauth-User",
			headerVal:  "",
			proxies:    proxies,
			wantUser:   "",
			wantOK:     false,
		},
		{
			name:       "whitespace username header",
			remoteAddr: "127.0.0.1:8080",
			headerName: "X-Webauth-User",
			headerVal:  "   ",
			proxies:    proxies,
			wantUser:   "",
			wantOK:     false,
		},
		{
			name:       "valid bare ipv4 trusted proxy",
			remoteAddr: "10.1.2.3",
			headerName: "X-Webauth-User",
			headerVal:  "alice",
			proxies:    proxies,
			wantUser:   "alice",
			wantOK:     true,
		},
		{
			name:       "bare ipv4 untrusted proxy",
			remoteAddr: "192.168.1.50",
			headerName: "X-Webauth-User",
			headerVal:  "alice",
			proxies:    proxies,
			wantUser:   "",
			wantOK:     false,
		},
		{
			name:       "malformed remote address",
			remoteAddr: "not-an-ip",
			headerName: "X-Webauth-User",
			headerVal:  "alice",
			proxies:    proxies,
			wantUser:   "",
			wantOK:     false,
		},
		{
			name:       "invalid username with control char",
			remoteAddr: "127.0.0.1:8080",
			headerName: "X-Webauth-User",
			headerVal:  "alice\x00",
			proxies:    proxies,
			wantUser:   "",
			wantOK:     false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = tc.remoteAddr
			if tc.headerVal != "" {
				req.Header.Set(tc.headerName, tc.headerVal)
			}
			if tc.hasPeer {
				req = req.WithContext(WithPeerIdentity(req.Context(), tc.peerUser))
			}

			user, ok := IdentityFromRequest(req, tc.headerName, tc.proxies)
			if ok != tc.wantOK {
				t.Fatalf("IdentityFromRequest ok = %v, want %v", ok, tc.wantOK)
			}
			if user != tc.wantUser {
				t.Fatalf("IdentityFromRequest user = %q, want %q", user, tc.wantUser)
			}
		})
	}
}

func TestIsTrustedProxyAndIsRequestHTTPS(t *testing.T) {
	proxies := []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("127.0.0.1/32"),
	}

	if IsTrustedProxy(nil, proxies) {
		t.Fatal("IsTrustedProxy(nil) expected false")
	}
	if IsRequestHTTPS(nil, proxies) {
		t.Fatal("IsRequestHTTPS(nil) expected false")
	}

	tests := []struct {
		name           string
		remoteAddr     string
		tls            bool
		xForwarded     string
		proxies        []netip.Prefix
		wantTrusted    bool
		wantRequestTLS bool
	}{
		{
			name:           "empty proxies never trusted and ignores x-forwarded-proto",
			remoteAddr:     "127.0.0.1:8080",
			xForwarded:     "https",
			proxies:        nil,
			wantTrusted:    false,
			wantRequestTLS: false,
		},
		{
			name:           "direct tls without proxies",
			remoteAddr:     "192.168.1.50:8080",
			tls:            true,
			proxies:        nil,
			wantTrusted:    false,
			wantRequestTLS: true,
		},
		{
			name:           "untrusted peer x-forwarded-proto ignored",
			remoteAddr:     "192.168.1.50:8080",
			xForwarded:     "https",
			proxies:        proxies,
			wantTrusted:    false,
			wantRequestTLS: false,
		},
		{
			name:           "trusted proxy https header",
			remoteAddr:     "10.1.2.3:8080",
			xForwarded:     "https",
			proxies:        proxies,
			wantTrusted:    true,
			wantRequestTLS: true,
		},
		{
			name:           "trusted proxy multi-hop https then http",
			remoteAddr:     "10.1.2.3:8080",
			xForwarded:     " https , http ",
			proxies:        proxies,
			wantTrusted:    true,
			wantRequestTLS: true,
		},
		{
			name:           "trusted proxy multi-hop http then https",
			remoteAddr:     "10.1.2.3:8080",
			xForwarded:     "http, https",
			proxies:        proxies,
			wantTrusted:    true,
			wantRequestTLS: false,
		},
		{
			name:           "trusted proxy uppercase HTTPS",
			remoteAddr:     "127.0.0.1:8080",
			xForwarded:     "HTTPS",
			proxies:        proxies,
			wantTrusted:    true,
			wantRequestTLS: true,
		},
		{
			name:           "trusted proxy empty x-forwarded-proto",
			remoteAddr:     "127.0.0.1:8080",
			xForwarded:     "",
			proxies:        proxies,
			wantTrusted:    true,
			wantRequestTLS: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = tc.remoteAddr
			if tc.tls {
				req.TLS = &tls.ConnectionState{}
			}
			if tc.xForwarded != "" {
				req.Header.Set("X-Forwarded-Proto", tc.xForwarded)
			}

			if got := IsTrustedProxy(req, tc.proxies); got != tc.wantTrusted {
				t.Fatalf("IsTrustedProxy = %v, want %v", got, tc.wantTrusted)
			}
			if got := IsRequestHTTPS(req, tc.proxies); got != tc.wantRequestTLS {
				t.Fatalf("IsRequestHTTPS = %v, want %v", got, tc.wantRequestTLS)
			}
		})
	}
}

func TestRequireUserMiddleware(t *testing.T) {
	proxies := []netip.Prefix{
		netip.MustParsePrefix("127.0.0.1/32"),
	}
	lookup := &mockLookup{
		users: map[string]model.User{
			"alice": {ID: 1, Username: "alice", IsAdmin: true},
		},
	}

	var calledWithUser model.User
	handler := RequireUser(lookup, "X-Webauth-User", proxies)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, ok := UserFromContext(r.Context())
		if !ok {
			t.Fatal("UserFromContext returned false")
		}
		calledWithUser = u
		w.WriteHeader(http.StatusOK)
	}))

	// A missing header returns HTTP 401.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", rec.Code)
	}

	// An unknown user returns HTTP 401.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Webauth-User", "bob")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", rec.Code)
	}

	// A valid user returns HTTP 200.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Webauth-User", "alice")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
	if calledWithUser.Username != "alice" || !calledWithUser.IsAdmin {
		t.Errorf("unexpected context user: %+v", calledWithUser)
	}

	// A database error returns HTTP 500.
	lookup.err = errors.New("database locked")
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Webauth-User", "alice")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("database error status = %d, want 500", rec.Code)
	}
	if strings.TrimSpace(rec.Body.String()) != "The server failed to load the user account." {
		t.Errorf("database error body = %q", rec.Body.String())
	}
}

func TestRequireAdminMiddleware(t *testing.T) {
	lookup := &mockLookup{
		users: map[string]model.User{
			"alice": {ID: 1, Username: "alice", IsAdmin: true},
			"bob":   {ID: 2, Username: "bob", IsAdmin: false},
		},
	}

	proxies := []netip.Prefix{
		netip.MustParsePrefix("127.0.0.1/32"),
	}

	var calledWithUser model.User
	handler := RequireAdmin(lookup, "X-Webauth-User", proxies)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, ok := UserFromContext(r.Context())
		if !ok {
			t.Fatal("UserFromContext returned false")
		}
		calledWithUser = u
		w.WriteHeader(http.StatusOK)
	}))

	// A missing header returns HTTP 401.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("missing header status = %d, want 401", rec.Code)
	}

	// An untrusted proxy returns HTTP 401.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/admin", nil)
	req.RemoteAddr = "192.168.1.1:1234"
	req.Header.Set("X-Webauth-User", "alice")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("untrusted proxy status = %d, want 401", rec.Code)
	}

	// An unknown user returns HTTP 401.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/admin", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Webauth-User", "charlie")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("unknown user status = %d, want 401", rec.Code)
	}

	// A non-administrator user receives HTTP 403.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/admin", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Webauth-User", "bob")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("non-administrator status = %d, want 403", rec.Code)
	}

	// An administrator user receives HTTP 200.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/admin", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Webauth-User", "alice")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("administrator status = %d, want 200", rec.Code)
	}
	if calledWithUser.Username != "alice" || !calledWithUser.IsAdmin {
		t.Errorf("unexpected context user: %+v", calledWithUser)
	}

	// Peer identity without trusted proxy succeeds for an administrator.
	peerHandler := RequireAdmin(lookup, "X-Webauth-User", nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/admin", nil)
	req = req.WithContext(WithPeerIdentity(req.Context(), "alice"))
	peerHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("peer administrator status = %d, want 200", rec.Code)
	}
}

func TestValidateSameOrigin(t *testing.T) {
	proxies := []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}

	tests := []struct {
		name          string
		method        string
		host          string
		remoteAddr    string
		tls           bool
		xForwarded    string
		secFetchSites []string
		origins       []string
		referers      []string
		want          bool
	}{
		{name: "safe get", method: http.MethodGet, want: true},
		{name: "safe head", method: http.MethodHead, want: true},
		{name: "safe options", method: http.MethodOptions, want: true},
		{name: "post same-origin header", method: http.MethodPost, host: "example.com", secFetchSites: []string{"same-origin"}, want: true},
		{name: "post uppercase same-origin header", method: http.MethodPost, host: "example.com", secFetchSites: []string{" SAME-ORIGIN "}, want: true},
		{name: "post none header", method: http.MethodPost, host: "example.com", secFetchSites: []string{"none"}, want: true},
		{name: "post uppercase none header", method: http.MethodPost, host: "example.com", secFetchSites: []string{"NONE"}, want: true},
		{name: "post cross-site header", method: http.MethodPost, host: "example.com", secFetchSites: []string{"cross-site"}, want: false},
		{name: "post same-site header", method: http.MethodPost, host: "example.com", secFetchSites: []string{"same-site"}, want: false},
		{name: "post unknown sec-fetch-site header", method: http.MethodPost, host: "example.com", secFetchSites: []string{"unknown"}, want: false},
		{name: "post empty sec-fetch-site header", method: http.MethodPost, host: "example.com", secFetchSites: []string{""}, want: false},
		{name: "post duplicate sec-fetch-site headers", method: http.MethodPost, host: "example.com", secFetchSites: []string{"same-origin", "cross-site"}, want: false},
		{name: "post origin match http", method: http.MethodPost, host: "example.com:8080", origins: []string{"http://example.com:8080"}, want: true},
		{name: "post origin case insensitive", method: http.MethodPost, host: "example.com:8080", origins: []string{"HTTP://EXAMPLE.COM:8080"}, want: true},
		{name: "post origin match https via tls", method: http.MethodPost, host: "example.com", tls: true, origins: []string{"https://example.com"}, want: true},
		{name: "post origin match https via trusted proxy", method: http.MethodPost, host: "example.com", remoteAddr: "127.0.0.1:443", xForwarded: "https, http", origins: []string{"https://example.com"}, want: true},
		{name: "post http origin to https tls server rejected", method: http.MethodPost, host: "example.com", tls: true, origins: []string{"http://example.com"}, want: false},
		{name: "post https origin to http server rejected", method: http.MethodPost, host: "example.com", origins: []string{"https://example.com"}, want: false},
		{name: "post untrusted x-forwarded-proto does not switch expected scheme", method: http.MethodPost, host: "example.com", remoteAddr: "192.168.1.1:443", xForwarded: "https", origins: []string{"https://example.com"}, want: false},
		{name: "post origin null rejected", method: http.MethodPost, host: "example.com", origins: []string{"null"}, want: false},
		{name: "post origin NULL rejected", method: http.MethodPost, host: "example.com", origins: []string{"NULL"}, want: false},
		{name: "post origin with empty host rejected", method: http.MethodPost, host: "", origins: []string{"http://example.com"}, want: false},
		{name: "post origin with userinfo rejected", method: http.MethodPost, host: "example.com", origins: []string{"http://user@example.com"}, want: false},
		{name: "post origin with path rejected", method: http.MethodPost, host: "example.com", origins: []string{"http://example.com/path"}, want: false},
		{name: "post origin with query rejected", method: http.MethodPost, host: "example.com", origins: []string{"http://example.com?x=1"}, want: false},
		{name: "post origin with fragment rejected", method: http.MethodPost, host: "example.com", origins: []string{"http://example.com#frag"}, want: false},
		{name: "post duplicate origins rejected", method: http.MethodPost, host: "example.com", origins: []string{"http://example.com", "http://evil.com"}, want: false},
		{name: "post origin mismatch", method: http.MethodPost, host: "example.com:8080", origins: []string{"http://evil.com"}, want: false},
		{name: "post malformed origin", method: http.MethodPost, host: "example.com:8080", origins: []string{"://bad-origin"}, want: false},
		{name: "post malformed bracket origin", method: http.MethodPost, host: "example.com:8080", origins: []string{"http://[::1"}, want: false},
		{name: "post referer fallback valid http", method: http.MethodPost, host: "example.com", referers: []string{"http://example.com/form?a=1"}, want: true},
		{name: "post referer fallback valid https", method: http.MethodPost, host: "example.com", tls: true, referers: []string{"https://example.com/form"}, want: true},
		{name: "post referer fallback host mismatch", method: http.MethodPost, host: "example.com", referers: []string{"http://evil.com/form"}, want: false},
		{name: "post referer fallback scheme mismatch", method: http.MethodPost, host: "example.com", tls: true, referers: []string{"http://example.com/form"}, want: false},
		{name: "post referer fallback duplicate rejected", method: http.MethodPost, host: "example.com", referers: []string{"http://example.com/a", "http://example.com/b"}, want: false},
		{name: "post referer fallback empty host rejected", method: http.MethodPost, host: "", referers: []string{"http://example.com/a"}, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "/", nil)
			req.Host = tc.host
			if tc.remoteAddr != "" {
				req.RemoteAddr = tc.remoteAddr
			}
			if tc.tls {
				req.TLS = &tls.ConnectionState{}
			}
			if tc.xForwarded != "" {
				req.Header.Set("X-Forwarded-Proto", tc.xForwarded)
			}
			for _, v := range tc.secFetchSites {
				req.Header.Add("Sec-Fetch-Site", v)
			}
			for _, v := range tc.origins {
				req.Header.Add("Origin", v)
			}
			for _, v := range tc.referers {
				req.Header.Add("Referer", v)
			}

			got := validateSameOrigin(req, proxies)
			if got != tc.want {
				t.Fatalf("validateSameOrigin() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCSRFToken(t *testing.T) {
	proxies := []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}

	// Trusted proxy HTTPS sets Secure flag on the CSRF cookie.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:443"
	req.Header.Set("X-Forwarded-Proto", "https, http")

	token := EnsureCSRFToken(rec, req, proxies)
	if !isValidCSRFToken(token) {
		t.Fatalf("token %q is not 64 lowercase hex chars", token)
	}

	cookie := rec.Result().Cookies()[0]
	if cookie.Name != CSRFCookieName || cookie.Value != token {
		t.Errorf("unexpected cookie: %+v", cookie)
	}
	if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode {
		t.Errorf("cookie flags invalid: %+v", cookie)
	}

	// Untrusted peer X-Forwarded-Proto must not set Secure flag.
	recUntrusted := httptest.NewRecorder()
	reqUntrusted := httptest.NewRequest(http.MethodGet, "/", nil)
	reqUntrusted.RemoteAddr = "192.168.1.9:443"
	reqUntrusted.Header.Set("X-Forwarded-Proto", "https")

	EnsureCSRFToken(recUntrusted, reqUntrusted, proxies)
	untrustedCookie := recUntrusted.Result().Cookies()[0]
	if untrustedCookie.Secure {
		t.Error("cookie Secure expected false for untrusted X-Forwarded-Proto")
	}

	// Check CSRF token matching.
	postReq := httptest.NewRequest(http.MethodPost, "/update", nil)
	postReq.Host = "localhost:8080"
	postReq.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: token})

	if !ValidateCSRF(postReq, token, proxies) {
		t.Fatal("ValidateCSRF matching tokens expected true, got false")
	}

	if ValidateCSRF(postReq, "mismatched_token", proxies) {
		t.Fatal("ValidateCSRF mismatched tokens expected false, got true")
	}

	if ValidateCSRF(postReq, "", proxies) {
		t.Fatal("ValidateCSRF empty form token expected false, got true")
	}

	reqNoCookie := httptest.NewRequest(http.MethodPost, "/update", nil)
	if ValidateCSRF(reqNoCookie, token, proxies) {
		t.Fatal("ValidateCSRF without cookie expected false, got true")
	}

	// Reject short, non-hex, uppercase, and duplicate CSRF cookies.
	badTokens := []string{
		"short",
		strings.Repeat("g", 64),
		strings.ToUpper(token),
	}
	for _, bad := range badTokens {
		reqBad := httptest.NewRequest(http.MethodPost, "/update", nil)
		reqBad.Host = "localhost:8080"
		reqBad.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: bad})
		if ValidateCSRF(reqBad, bad, proxies) {
			t.Fatalf("ValidateCSRF accepted invalid token %q", bad)
		}
	}

	reqDup := httptest.NewRequest(http.MethodPost, "/update", nil)
	reqDup.Host = "localhost:8080"
	reqDup.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: token})
	reqDup.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: token})
	if ValidateCSRF(reqDup, token, proxies) {
		t.Fatal("ValidateCSRF accepted duplicate CSRF cookies")
	}
}

func TestEnsureCSRFTokenTLS(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.TLS = &tls.ConnectionState{}

	token := EnsureCSRFToken(rec, req, nil)
	if !isValidCSRFToken(token) {
		t.Fatalf("token %q is not 64 lowercase hex chars", token)
	}
	cookie := rec.Result().Cookies()[0]
	if !cookie.Secure {
		t.Error("cookie Secure expected true with TLS")
	}
}

func TestParseClientIP(t *testing.T) {
	tests := []struct {
		name       string
		remoteAddr string
		wantIP     string
		wantErr    bool
	}{
		{name: "ipv4 with port", remoteAddr: "10.1.2.3:8080", wantIP: "10.1.2.3"},
		{name: "bare ipv4 without port", remoteAddr: "10.1.2.3", wantIP: "10.1.2.3"},
		{name: "bare ipv6 without port", remoteAddr: "::1", wantIP: "::1"},
		{name: "ipv6 with zone and port", remoteAddr: "[fe80::1%eth0]:8080", wantIP: "fe80::1"},
		{name: "bare ipv6 with zone", remoteAddr: "fe80::1%eth0", wantIP: "fe80::1"},
		{name: "mapped ipv4 without port", remoteAddr: "::ffff:127.0.0.1", wantIP: "127.0.0.1"},
		{name: "malformed empty", remoteAddr: "", wantErr: true},
		{name: "malformed text", remoteAddr: "invalid-remote-addr", wantErr: true},
		{name: "malformed port", remoteAddr: "10.1.2.3:notaport", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			addr, err := parseClientIP(tc.remoteAddr)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseClientIP(%q) expected error, got %v", tc.remoteAddr, addr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseClientIP(%q) unexpected error: %v", tc.remoteAddr, err)
			}
			if addr.String() != tc.wantIP {
				t.Fatalf("parseClientIP(%q) = %s, want %s", tc.remoteAddr, addr.String(), tc.wantIP)
			}
		})
	}
}

func TestEnsureCSRFTokenReuseAndRegeneration(t *testing.T) {
	existingToken := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: existingToken})

	got := EnsureCSRFToken(rec, req, nil)
	if got != existingToken {
		t.Fatalf("EnsureCSRFToken() = %q, want %q", got, existingToken)
	}
	if cookies := rec.Result().Cookies(); len(cookies) != 0 {
		t.Fatalf("expected no Set-Cookie when reusing valid cookie, got %d", len(cookies))
	}

	// Short, non-hex, uppercase, and duplicate cookies generate a fresh 64-character hex token.
	invalidCases := []struct {
		name    string
		cookies []string
	}{
		{name: "short cookie", cookies: []string{"short"}},
		{name: "non-hex 64 char cookie", cookies: []string{strings.Repeat("z", 64)}},
		{name: "uppercase hex cookie", cookies: []string{strings.ToUpper(existingToken)}},
		{name: "duplicate valid cookies", cookies: []string{existingToken, existingToken}},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			recInvalid := httptest.NewRecorder()
			reqInvalid := httptest.NewRequest(http.MethodGet, "/", nil)
			for _, v := range tc.cookies {
				reqInvalid.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: v})
			}

			gotNew := EnsureCSRFToken(recInvalid, reqInvalid, nil)
			if !isValidCSRFToken(gotNew) {
				t.Fatalf("expected valid 64-character hex token, got %q", gotNew)
			}
			cookies := recInvalid.Result().Cookies()
			if len(cookies) != 1 || cookies[0].Value != gotNew {
				t.Fatalf("expected new Set-Cookie header, got %+v", cookies)
			}
		})
	}
}

func TestIdentityFromRequestDuplicateHeaders(t *testing.T) {
	proxies := []netip.Prefix{
		netip.MustParsePrefix("127.0.0.1/32"),
	}
	lookup := &mockLookup{
		users: map[string]model.User{
			"alice":    {ID: 1, Username: "alice", IsAdmin: true},
			"attacker": {ID: 2, Username: "attacker", IsAdmin: false},
		},
	}

	tests := []struct {
		name   string
		values []string
	}{
		{name: "attacker then alice", values: []string{"attacker", "alice"}},
		{name: "alice then attacker", values: []string{"alice", "attacker"}},
		{name: "duplicate alice", values: []string{"alice", "alice"}},
		{name: "empty then alice", values: []string{"", "alice"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/admin", nil)
			req.RemoteAddr = "127.0.0.1:8080"
			for _, v := range tc.values {
				req.Header.Add("X-Webauth-User", v)
			}

			user, ok := IdentityFromRequest(req, "X-Webauth-User", proxies)
			if ok || user != "" {
				t.Fatalf("IdentityFromRequest(%v) = (%q, %v), want empty and false", tc.values, user, ok)
			}

			rec := httptest.NewRecorder()
			RequireAdmin(lookup, "X-Webauth-User", proxies)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Fatal("handler must not execute for duplicate headers")
			})).ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("RequireAdmin status = %d, want 401", rec.Code)
			}
		})
	}
}

func TestPeerAuthRequiredContext(t *testing.T) {
	var nilCtx context.Context
	if IsPeerAuthRequired(nilCtx) {
		t.Fatal("IsPeerAuthRequired(nil) = true, want false")
	}

	if IsPeerAuthRequired(context.Background()) {
		t.Fatal("IsPeerAuthRequired(context.Background()) = true, want false")
	}

	ctx := WithPeerAuthRequired(context.Background())
	if !IsPeerAuthRequired(ctx) {
		t.Fatal("IsPeerAuthRequired(WithPeerAuthRequired(ctx)) = false, want true")
	}

	fromNil := WithPeerAuthRequired(nilCtx)
	if !IsPeerAuthRequired(fromNil) {
		t.Fatal("IsPeerAuthRequired(WithPeerAuthRequired(nil)) = false, want true")
	}
}

func TestTrustedProxyContextAndRequestHandling(t *testing.T) {
	var nilCtx context.Context
	if IsTrustedProxyContext(nilCtx) {
		t.Fatal("IsTrustedProxyContext(nil) = true, want false")
	}
	if IsTrustedProxyContext(context.Background()) {
		t.Fatal("IsTrustedProxyContext(context.Background()) = true, want false")
	}
	if !IsTrustedProxyContext(WithTrustedProxy(context.Background())) {
		t.Fatal("IsTrustedProxyContext(WithTrustedProxy(ctx)) = false, want true")
	}
	if !IsTrustedProxyContext(WithTrustedProxy(nilCtx)) {
		t.Fatal("IsTrustedProxyContext(WithTrustedProxy(nil)) = false, want true")
	}

	// IsTrustedProxy returns true when WithTrustedProxy is set even with empty prefixes and arbitrary RemoteAddr.
	remoteAddrs := []string{"192.0.2.99:54321", "100.64.1.2:443", "not-an-ip", ""}
	for _, addr := range remoteAddrs {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = addr
		req = req.WithContext(WithTrustedProxy(req.Context()))
		if !IsTrustedProxy(req, nil) {
			t.Fatalf("IsTrustedProxy(remoteAddr=%q, nil) = false, want true", addr)
		}
	}

	// IdentityFromRequest with trusted proxy context and empty trustedProxies.
	identityTests := []struct {
		name       string
		headerVals []string
		peerUser   string
		hasPeer    bool
		wantUser   string
		wantOK     bool
	}{
		{
			name:       "accepts valid header with empty trusted proxies",
			headerVals: []string{"alice"},
			wantUser:   "alice",
			wantOK:     true,
		},
		{
			name:       "trims valid header value",
			headerVals: []string{"  alice  "},
			wantUser:   "alice",
			wantOK:     true,
		},
		{
			name:       "header takes precedence over peer identity",
			headerVals: []string{"alice"},
			peerUser:   "peer-bob",
			hasPeer:    true,
			wantUser:   "alice",
			wantOK:     true,
		},
		{
			name:       "missing header fails closed without peer fallback",
			headerVals: nil,
			peerUser:   "peer-bob",
			hasPeer:    true,
			wantUser:   "",
			wantOK:     false,
		},
		{
			name:       "empty header fails closed",
			headerVals: []string{""},
			wantUser:   "",
			wantOK:     false,
		},
		{
			name:       "whitespace header fails closed",
			headerVals: []string{"   "},
			wantUser:   "",
			wantOK:     false,
		},
		{
			name:       "duplicate headers fail closed",
			headerVals: []string{"alice", "bob"},
			peerUser:   "peer-bob",
			hasPeer:    true,
			wantUser:   "",
			wantOK:     false,
		},
		{
			name:       "invalid header value fails closed",
			headerVals: []string{"alice\x00"},
			peerUser:   "peer-bob",
			hasPeer:    true,
			wantUser:   "",
			wantOK:     false,
		},
	}

	for _, tc := range identityTests {
		t.Run("identity_"+tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = "198.51.100.7:12345"
			ctx := WithTrustedProxy(req.Context())
			if tc.hasPeer {
				ctx = WithPeerIdentity(ctx, tc.peerUser)
			}
			req = req.WithContext(ctx)
			for _, v := range tc.headerVals {
				req.Header.Add("X-Webauth-User", v)
			}

			user, ok := IdentityFromRequest(req, "X-Webauth-User", nil)
			if ok != tc.wantOK || user != tc.wantUser {
				t.Fatalf("IdentityFromRequest() = (%q, %v), want (%q, %v)", user, ok, tc.wantUser, tc.wantOK)
			}
		})
	}

	// IsRequestHTTPS, EnsureCSRFToken, and ValidateCSRF work with WithTrustedProxy and empty trustedProxies.
	httpsTests := []struct {
		name       string
		xForwarded string
		wantHTTPS  bool
	}{
		{name: "https", xForwarded: "https", wantHTTPS: true},
		{name: "uppercase HTTPS", xForwarded: "HTTPS", wantHTTPS: true},
		{name: "multi-hop https first", xForwarded: " https , http ", wantHTTPS: true},
		{name: "http", xForwarded: "http", wantHTTPS: false},
		{name: "missing header", xForwarded: "", wantHTTPS: false},
	}

	for _, tc := range httpsTests {
		t.Run("https_"+tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = "198.51.100.7:443"
			req = req.WithContext(WithTrustedProxy(req.Context()))
			if tc.xForwarded != "" {
				req.Header.Set("X-Forwarded-Proto", tc.xForwarded)
			}

			if got := IsRequestHTTPS(req, nil); got != tc.wantHTTPS {
				t.Fatalf("IsRequestHTTPS() = %v, want %v", got, tc.wantHTTPS)
			}

			rec := httptest.NewRecorder()
			token := EnsureCSRFToken(rec, req, nil)
			if !isValidCSRFToken(token) {
				t.Fatalf("EnsureCSRFToken() returned invalid token %q", token)
			}
			cookies := rec.Result().Cookies()
			if len(cookies) != 1 {
				t.Fatalf("Set-Cookie count = %d, want 1", len(cookies))
			}
			if cookies[0].Secure != tc.wantHTTPS {
				t.Fatalf("CSRF cookie Secure = %v, want %v", cookies[0].Secure, tc.wantHTTPS)
			}
		})
	}

	// ValidateCSRF accepts matching https Origin with X-Forwarded-Proto: https and rejects http Origin.
	rec := httptest.NewRecorder()
	getReq := httptest.NewRequest(http.MethodGet, "/", nil)
	getReq.RemoteAddr = "198.51.100.7:443"
	getReq = getReq.WithContext(WithTrustedProxy(getReq.Context()))
	getReq.Header.Set("X-Forwarded-Proto", "https")
	csrfToken := EnsureCSRFToken(rec, getReq, nil)

	postHTTPS := httptest.NewRequest(http.MethodPost, "/update", nil)
	postHTTPS.Host = "mt.example.ts.net"
	postHTTPS.RemoteAddr = "198.51.100.7:443"
	postHTTPS = postHTTPS.WithContext(WithTrustedProxy(postHTTPS.Context()))
	postHTTPS.Header.Set("X-Forwarded-Proto", "https")
	postHTTPS.Header.Set("Origin", "https://mt.example.ts.net")
	postHTTPS.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: csrfToken})
	if !ValidateCSRF(postHTTPS, csrfToken, nil) {
		t.Fatal("ValidateCSRF() = false for matching https Origin with trusted proxy context, want true")
	}

	postHTTPOrigin := httptest.NewRequest(http.MethodPost, "/update", nil)
	postHTTPOrigin.Host = "mt.example.ts.net"
	postHTTPOrigin.RemoteAddr = "198.51.100.7:443"
	postHTTPOrigin = postHTTPOrigin.WithContext(WithTrustedProxy(postHTTPOrigin.Context()))
	postHTTPOrigin.Header.Set("X-Forwarded-Proto", "https")
	postHTTPOrigin.Header.Set("Origin", "http://mt.example.ts.net")
	postHTTPOrigin.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: csrfToken})
	if ValidateCSRF(postHTTPOrigin, csrfToken, nil) {
		t.Fatal("ValidateCSRF() = true for http Origin over https trusted proxy context, want false")
	}

	// RequireAdmin succeeds via X-Webauth-User when WithTrustedProxy is set with empty trustedProxies.
	lookup := &mockLookup{
		users: map[string]model.User{
			"alice": {ID: 1, Username: "alice", IsAdmin: true},
		},
	}
	adminHandler := RequireAdmin(lookup, "X-Webauth-User", nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	adminRec := httptest.NewRecorder()
	adminReq := httptest.NewRequest(http.MethodGet, "/admin", nil)
	adminReq.RemoteAddr = "198.51.100.7:443"
	adminReq = adminReq.WithContext(WithTrustedProxy(adminReq.Context()))
	adminReq.Header.Set("X-Webauth-User", "alice")
	adminHandler.ServeHTTP(adminRec, adminReq)
	if adminRec.Code != http.StatusOK {
		t.Fatalf("RequireAdmin status = %d, want 200", adminRec.Code)
	}
}
