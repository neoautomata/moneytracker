package auth

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/neoautomata/moneytracker/internal/model"
)

type mockLookup struct {
	users map[string]model.User
}

func (m *mockLookup) GetUserByUsername(ctx context.Context, username string) (model.User, error) {
	u, ok := m.users[username]
	if !ok {
		return model.User{}, errors.New("user does not exist")
	}
	return u, nil
}

func TestIdentityFromRequest(t *testing.T) {
	proxies := []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("127.0.0.1/32"),
	}

	tests := []struct {
		name       string
		remoteAddr string
		headerName string
		headerVal  string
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
			name:       "no proxies specified accepts any ip",
			remoteAddr: "192.168.1.50:12345",
			headerName: "X-Webauth-User",
			headerVal:  "alice",
			proxies:    nil,
			wantUser:   "alice",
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

func TestRequireUserMiddleware(t *testing.T) {
	lookup := &mockLookup{
		users: map[string]model.User{
			"alice": {ID: 1, Username: "alice", IsAdmin: true},
		},
	}

	var calledWithUser model.User
	handler := RequireUser(lookup, "X-Webauth-User", nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", rec.Code)
	}

	// An unknown user returns HTTP 401.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Webauth-User", "bob")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", rec.Code)
	}

	// A valid user returns HTTP 200.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Webauth-User", "alice")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
	if calledWithUser.Username != "alice" || !calledWithUser.IsAdmin {
		t.Errorf("unexpected context user: %+v", calledWithUser)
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
}

func TestValidateSameOrigin(t *testing.T) {
	tests := []struct {
		name         string
		method       string
		host         string
		secFetchSite string
		origin       string
		want         bool
	}{
		{name: "safe get", method: http.MethodGet, want: true},
		{name: "safe head", method: http.MethodHead, want: true},
		{name: "safe options", method: http.MethodOptions, want: true},
		{name: "post same-origin header", method: http.MethodPost, host: "example.com", secFetchSite: "same-origin", want: true},
		{name: "post none header", method: http.MethodPost, host: "example.com", secFetchSite: "none", want: true},
		{name: "post cross-site header", method: http.MethodPost, host: "example.com", secFetchSite: "cross-site", want: false},
		{name: "post same-site header", method: http.MethodPost, host: "example.com", secFetchSite: "same-site", want: false},
		{name: "post origin match", method: http.MethodPost, host: "example.com:8080", origin: "http://example.com:8080", want: true},
		{name: "post origin case insensitive", method: http.MethodPost, host: "example.com:8080", origin: "HTTP://EXAMPLE.COM:8080", want: true},
		{name: "post origin mismatch", method: http.MethodPost, host: "example.com:8080", origin: "http://evil.com", want: false},
		{name: "post malformed origin", method: http.MethodPost, host: "example.com:8080", origin: "://bad-origin", want: false},
		{name: "post malformed bracket origin", method: http.MethodPost, host: "example.com:8080", origin: "http://[::1", want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "/", nil)
			req.Host = tc.host
			if tc.secFetchSite != "" {
				req.Header.Set("Sec-Fetch-Site", tc.secFetchSite)
			}
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}

			got := validateSameOrigin(req)
			if got != tc.want {
				t.Fatalf("validateSameOrigin() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCSRFToken(t *testing.T) {
	// Check CSRF token generation.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Forwarded-Proto", "https")

	token := EnsureCSRFToken(rec, req)
	if len(token) != 64 {
		t.Fatalf("token length = %d, want 64", len(token))
	}

	cookie := rec.Result().Cookies()[0]
	if cookie.Name != CSRFCookieName || cookie.Value != token {
		t.Errorf("unexpected cookie: %+v", cookie)
	}
	if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode {
		t.Errorf("cookie flags invalid: %+v", cookie)
	}

	// Check CSRF token matching.
	postReq := httptest.NewRequest(http.MethodPost, "/update", nil)
	postReq.Host = "localhost:8080"
	postReq.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: token})

	if !ValidateCSRF(postReq, token) {
		t.Fatal("ValidateCSRF matching tokens expected true, got false")
	}

	if ValidateCSRF(postReq, "mismatched_token") {
		t.Fatal("ValidateCSRF mismatched tokens expected false, got true")
	}

	if ValidateCSRF(postReq, "") {
		t.Fatal("ValidateCSRF empty form token expected false, got true")
	}

	reqNoCookie := httptest.NewRequest(http.MethodPost, "/update", nil)
	if ValidateCSRF(reqNoCookie, token) {
		t.Fatal("ValidateCSRF without cookie expected false, got true")
	}
}

func TestEnsureCSRFTokenTLS(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.TLS = &tls.ConnectionState{}

	token := EnsureCSRFToken(rec, req)
	if len(token) != 64 {
		t.Fatalf("token length = %d, want 64", len(token))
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

func TestEnsureCSRFTokenReuse(t *testing.T) {
	existingToken := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: existingToken})

	got := EnsureCSRFToken(rec, req)
	if got != existingToken {
		t.Fatalf("EnsureCSRFToken() = %q, want %q", got, existingToken)
	}
	if cookies := rec.Result().Cookies(); len(cookies) != 0 {
		t.Fatalf("expected no Set-Cookie when reusing valid cookie, got %d", len(cookies))
	}

	// An invalid-length cookie generates a new 64-character token.
	recInvalid := httptest.NewRecorder()
	reqInvalid := httptest.NewRequest(http.MethodGet, "/", nil)
	reqInvalid.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: "short"})

	gotNew := EnsureCSRFToken(recInvalid, reqInvalid)
	if len(gotNew) != 64 || gotNew == "short" {
		t.Fatalf("expected new 64-character token, got %q", gotNew)
	}
	if cookies := recInvalid.Result().Cookies(); len(cookies) != 1 || cookies[0].Value != gotNew {
		t.Fatalf("expected new Set-Cookie header, got %+v", cookies)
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
