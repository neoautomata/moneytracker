package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neoautomata/moneytracker/internal/auth"
	"github.com/neoautomata/moneytracker/internal/fx"
	"github.com/neoautomata/moneytracker/internal/model"
	"github.com/neoautomata/moneytracker/internal/money"
	"github.com/neoautomata/moneytracker/internal/store"
)

type mockStore struct {
	homeData          store.HomeData
	recordedNoteCount int
	user              model.User
	recordedAuthor    string
	recordedNote      string
	recordedAdjust    map[int64]int64
	recordedNow       time.Time
	recordErr         error

	settings        model.Settings
	settingsErr     error
	kids            []model.Kid
	users           []model.User
	createKidErr    error
	updateKidErr    error
	deleteKidErr    error
	createUserErr   error
	setUserAdminErr error
	deleteUserErr   error
	countAdminsErr  error
	bootstrapErr    error
}

func (m *mockStore) LoadHomeData(ctx context.Context, noteCount int, now time.Time) (store.HomeData, error) {
	m.recordedNoteCount = noteCount
	return m.homeData, nil
}

func (m *mockStore) RecordAdjustment(ctx context.Context, author string, noteText string, adjustments map[int64]int64, now time.Time) error {
	m.recordedAuthor = author
	m.recordedNote = noteText
	m.recordedAdjust = adjustments
	m.recordedNow = now
	return m.recordErr
}

func (m *mockStore) GetUserByUsername(ctx context.Context, username string) (model.User, error) {
	if username == m.user.Username {
		return m.user, nil
	}
	for _, u := range m.users {
		if u.Username == username {
			return u, nil
		}
	}
	return model.User{}, store.ErrUserNotFound
}

func (m *mockStore) Settings(ctx context.Context) (model.Settings, error) {
	if m.settingsErr != nil {
		return model.Settings{}, m.settingsErr
	}
	if m.settings.PageTitle != "" {
		return m.settings, nil
	}
	return m.homeData.Settings, nil
}

func (m *mockStore) UpdateSettings(ctx context.Context, set model.Settings) error {
	m.settings = set
	return m.settingsErr
}

func (m *mockStore) ListKids(ctx context.Context, loc *time.Location) ([]model.Kid, error) {
	return m.kids, nil
}

func (m *mockStore) CreateKid(ctx context.Context, name string, initialBalance int64, allowance int64, lastAllowance time.Time, author string, birthdayMonth int, birthdayDay int, now time.Time) (model.Kid, error) {
	if m.createKidErr != nil {
		return model.Kid{}, m.createKidErr
	}
	kid := model.Kid{
		ID:            int64(len(m.kids) + 1),
		Name:          name,
		Balance:       initialBalance,
		Allowance:     allowance,
		LastAllowance: lastAllowance,
		BirthdayMonth: birthdayMonth,
		BirthdayDay:   birthdayDay,
	}
	m.kids = append(m.kids, kid)
	return kid, nil
}

func (m *mockStore) UpdateKid(ctx context.Context, id int64, name string, allowance int64, lastAllowance time.Time, birthdayMonth int, birthdayDay int, now time.Time) error {
	if m.updateKidErr != nil {
		return m.updateKidErr
	}
	for i, k := range m.kids {
		if k.ID == id {
			m.kids[i].Name = name
			m.kids[i].Allowance = allowance
			m.kids[i].LastAllowance = lastAllowance
			m.kids[i].BirthdayMonth = birthdayMonth
			m.kids[i].BirthdayDay = birthdayDay
			return nil
		}
	}
	return store.ErrChildNotFound
}

func (m *mockStore) DeleteKid(ctx context.Context, id int64) error {
	if m.deleteKidErr != nil {
		return m.deleteKidErr
	}
	for i, k := range m.kids {
		if k.ID == id {
			m.kids = append(m.kids[:i], m.kids[i+1:]...)
			return nil
		}
	}
	return store.ErrChildNotFound
}

func (m *mockStore) ListUsers(ctx context.Context) ([]model.User, error) {
	return m.users, nil
}

func (m *mockStore) CreateUser(ctx context.Context, username string, isAdmin bool) (model.User, error) {
	if m.createUserErr != nil {
		return model.User{}, m.createUserErr
	}
	u := model.User{ID: int64(len(m.users) + 1), Username: username, IsAdmin: isAdmin}
	m.users = append(m.users, u)
	return u, nil
}

func (m *mockStore) SetUserAdmin(ctx context.Context, id int64, isAdmin bool) error {
	if m.setUserAdminErr != nil {
		return m.setUserAdminErr
	}
	for i, u := range m.users {
		if u.ID == id {
			m.users[i].IsAdmin = isAdmin
			return nil
		}
	}
	return store.ErrUserNotFound
}

func (m *mockStore) DeleteUser(ctx context.Context, id int64) error {
	if m.deleteUserErr != nil {
		return m.deleteUserErr
	}
	for i, u := range m.users {
		if u.ID == id {
			m.users = append(m.users[:i], m.users[i+1:]...)
			return nil
		}
	}
	return store.ErrUserNotFound
}

func (m *mockStore) CountAdmins(ctx context.Context) (int, error) {
	if m.countAdminsErr != nil {
		return 0, m.countAdminsErr
	}
	if m.user.IsAdmin {
		return 1, nil
	}
	count := 0
	for _, u := range m.users {
		if u.IsAdmin {
			count++
		}
	}
	return count, nil
}

func (m *mockStore) BootstrapFirstAdmin(ctx context.Context, username string) (bool, error) {
	if m.bootstrapErr != nil {
		return false, m.bootstrapErr
	}
	count, _ := m.CountAdmins(ctx)
	if count > 0 {
		return false, model.ErrAdminAlreadyExists
	}
	if err := model.ValidateUsername(username); err != nil {
		return false, err
	}
	u := model.User{
		ID:       int64(len(m.users) + 1),
		Username: username,
		IsAdmin:  true,
	}
	m.users = append(m.users, u)
	return true, nil
}

func newTestHandler(ds DataStore, authHeader string, trustedProxies []netip.Prefix) http.Handler {
	return NewHandler(ds, authHeader, trustedProxies, nil, nil, nil)
}

func newTestWeb(ms *mockStore) http.Handler {
	return NewHandler(ms, "X-Webauth-User", nil, func() time.Time {
		return time.Date(2026, time.April, 1, 12, 0, 0, 0, time.UTC)
	}, log.New(&bytes.Buffer{}, "", 0), nil)
}

// postAdminForm sends a POST form as an authenticated administrator with a CSRF token.
func postAdminForm(t *testing.T, handler http.Handler, endpoint string, form url.Values, token string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Webauth-User", "admin")
	req.Host = "localhost:8080"
	req.AddCookie(&http.Cookie{Name: auth.CSRFCookieName, Value: token})
	handler.ServeHTTP(rec, req)
	return rec
}

func TestSecurityHeadersAndUnknownPath(t *testing.T) {
	ms := &mockStore{
		homeData: store.HomeData{
			Settings: model.Settings{
				PageTitle:        "Money Tracker",
				Currency:         "CHF",
				Timezone:         "Europe/Zurich",
				DefaultNoteCount: 20,
				MaxNoteCount:     500,
				AllowanceAuthor:  "system",
			},
		},
	}
	handler := newTestWeb(ms)

	// An unknown request path returns HTTP 404.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/unknown/path", nil)
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status for /unknown/path = %d, want 404", rec.Code)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Error("missing X-Content-Type-Options")
	}
	if rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Error("missing X-Frame-Options")
	}
	if rec.Header().Get("Referrer-Policy") != "same-origin" {
		t.Error("missing Referrer-Policy")
	}
}

func TestXSSProtection(t *testing.T) {
	xssPayload := "<script>alert('xss')</script>"
	ms := &mockStore{
		homeData: store.HomeData{
			Settings: model.Settings{
				PageTitle:        xssPayload,
				Currency:         xssPayload,
				Timezone:         "Europe/Zurich",
				DefaultNoteCount: 20,
				MaxNoteCount:     500,
				AllowanceAuthor:  "system",
			},
			Kids: []model.Kid{
				{
					ID:            1,
					Name:          xssPayload,
					Balance:       1000,
					Allowance:     100,
					LastAllowance: time.Now(),
				},
			},
			Notes: []model.Note{
				{
					ID:      1,
					Value:   xssPayload,
					Author:  xssPayload,
					Created: time.Now(),
				},
			},
		},
	}
	handler := newTestWeb(ms)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()

	if strings.Contains(body, "<script>alert('xss')</script>") {
		t.Fatal("HTML contains unescaped script tag")
	}
	if !strings.Contains(body, "&lt;script&gt;alert(&#39;xss&#39;)&lt;/script&gt;") && !strings.Contains(body, "&lt;script&gt;alert(&#34;xss&#34;)&lt;/script&gt;") {
		t.Errorf("expected HTML-escaped script tag, got:\n%s", body)
	}
}

func TestUpdateCheckHandler(t *testing.T) {
	ms := &mockStore{
		user: model.User{ID: 1, Username: "alice", IsAdmin: true},
	}
	handler := newTestWeb(ms)

	// A GET request to /update without the check parameter returns HTTP 405.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/update", nil)
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /update status = %d, want 405", rec.Code)
	}

	// A HEAD request to /update without authentication returns HTTP 401.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodHead, "/update?check", nil)
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("HEAD /update?check unauthenticated status = %d, want 401", rec.Code)
	}

	// An authenticated GET request to /update with the check parameter returns HTTP 200.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/update?check", nil)
	req.Header.Set("X-Webauth-User", "alice")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /update?check status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "auth_complete") {
		t.Error("response does not contain auth_complete signal")
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Error("missing Cache-Control: no-store header on /update")
	}
}

func TestUpdatePostValidationAndCSRF(t *testing.T) {
	ms := &mockStore{
		user: model.User{ID: 1, Username: "alice", IsAdmin: true},
	}
	handler := newTestWeb(ms)

	token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	makeRequest := func(form url.Values, cookieToken string, headerUser string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/update", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Host = "localhost:8080"
		if headerUser != "" {
			req.Header.Set("X-Webauth-User", headerUser)
		}
		if cookieToken != "" {
			req.AddCookie(&http.Cookie{Name: auth.CSRFCookieName, Value: cookieToken})
		}
		handler.ServeHTTP(rec, req)
		return rec
	}

	// Reject unauthenticated requests with HTTP 401.
	form := url.Values{"note": {"Test note"}, "csrf_token": {token}}
	rec := makeRequest(form, token, "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", rec.Code)
	}

	// Reject requests without a CSRF token with HTTP 403.
	rec = makeRequest(form, "", "alice")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF cookie status = %d, want 403", rec.Code)
	}

	// Reject adjustments with an invalid amount format.
	badForm := url.Values{
		"csrf_token":       {token},
		"balance_adjust_1": {"not-a-number"},
	}
	rec = makeRequest(badForm, token, "alice")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid amount status = %d, want 400", rec.Code)
	}

	// Reject adjustments for an unknown child account.
	ms.recordErr = store.ErrChildNotFound
	validAdjustForm := url.Values{
		"csrf_token":        {token},
		"balance_adjust_99": {"10.50"},
	}
	rec = makeRequest(validAdjustForm, token, "alice")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown child ID status = %d, want 400", rec.Code)
	}

	// Reject update requests with no changes.
	ms.recordErr = store.ErrNoChanges
	emptyUpdateForm := url.Values{
		"csrf_token": {token},
	}
	rec = makeRequest(emptyUpdateForm, token, "alice")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("no changes status = %d, want 400", rec.Code)
	}
	if strings.TrimSpace(rec.Body.String()) != store.ErrNoChanges.Error() {
		t.Errorf("no changes body = %q, want %q", strings.TrimSpace(rec.Body.String()), store.ErrNoChanges.Error())
	}

	// Reject adjustments with a malformed child account identifier.
	badIDAdjustForm := url.Values{
		"csrf_token":         {token},
		"balance_adjust_abc": {"10.50"},
	}
	rec = makeRequest(badIDAdjustForm, token, "alice")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed child ID status = %d, want 400", rec.Code)
	}
	wantInvalidChildID := "The request contains an invalid child account identifier."
	if strings.TrimSpace(rec.Body.String()) != wantInvalidChildID {
		t.Errorf("malformed child ID body = %q, want %q", strings.TrimSpace(rec.Body.String()), wantInvalidChildID)
	}

	// Process valid balance adjustments successfully.
	ms.recordErr = nil
	happyForm := url.Values{
		"csrf_token":       {token},
		"balance_adjust_1": {"12.34"},
		"note":             {"Allowance advance"},
		"note_count":       {"50"},
	}
	rec = makeRequest(happyForm, token, "alice")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("happy path status = %d, want 303", rec.Code)
	}
	if rec.Header().Get("Location") != "/?note_count=50" {
		t.Fatalf("redirect Location = %q, want /?note_count=50", rec.Header().Get("Location"))
	}
	if ms.recordedAuthor != "alice" {
		t.Errorf("recorded author = %q, want alice", ms.recordedAuthor)
	}
	if ms.recordedNote != "Allowance advance" {
		t.Errorf("recorded note = %q, want Allowance advance", ms.recordedNote)
	}
	if ms.recordedAdjust[1] != 1234 {
		t.Errorf("recorded diff for kid 1 = %d, want 1234", ms.recordedAdjust[1])
	}
	wantNow := time.Date(2026, time.April, 1, 12, 0, 0, 0, time.UTC)
	if !ms.recordedNow.Equal(wantNow) {
		t.Errorf("recorded now = %v, want %v", ms.recordedNow, wantNow)
	}
}

func TestEmptyKidsRendering(t *testing.T) {
	ms := &mockStore{
		homeData: store.HomeData{
			Settings: model.Settings{
				PageTitle:        "Empty Tracker",
				Currency:         "CHF",
				Timezone:         "Europe/Zurich",
				DefaultNoteCount: 20,
				MaxNoteCount:     500,
				AllowanceAuthor:  "system",
			},
			Kids:  nil,
			Notes: nil,
		},
	}
	handler := newTestWeb(ms)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, `colspan="0"`) {
		t.Error("HTML contains invalid colspan=\"0\"")
	}
	if !strings.Contains(body, "No child accounts exist.") {
		t.Error("HTML missing empty state notice")
	}
}

func TestAdminAuthenticationAndAuthorization(t *testing.T) {
	ms := &mockStore{
		user: model.User{ID: 1, Username: "regular", IsAdmin: false},
		users: []model.User{
			{ID: 1, Username: "regular", IsAdmin: false},
			{ID: 2, Username: "admin", IsAdmin: true},
		},
		homeData: store.HomeData{
			Settings: model.Settings{
				PageTitle:        "Money Tracker",
				Currency:         "CHF",
				Timezone:         "Europe/Zurich",
				DefaultNoteCount: 20,
				MaxNoteCount:     500,
				AllowanceAuthor:  "system",
			},
		},
	}
	handler := newTestWeb(ms)

	routes := []struct {
		method string
		path   string
	}{
		{"GET", "/admin"},
		{"GET", "/admin/"},
		{"GET", "/admin/check"},
		{"HEAD", "/admin/check"},
		{"POST", "/admin/settings"},
		{"POST", "/admin/kids/create"},
		{"POST", "/admin/kids/update"},
		{"POST", "/admin/kids/delete"},
		{"POST", "/admin/users/create"},
		{"POST", "/admin/users/update"},
		{"POST", "/admin/users/delete"},
	}

	for _, rt := range routes {
		t.Run("unauthenticated "+rt.method+" "+rt.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(rt.method, rt.path, nil)
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("%s %s unauthenticated status = %d, want 401", rt.method, rt.path, rec.Code)
			}
		})

		t.Run("forbidden non-admin "+rt.method+" "+rt.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(rt.method, rt.path, nil)
			req.Header.Set("X-Webauth-User", "regular")
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s %s non-administrator status = %d, want 403", rt.method, rt.path, rec.Code)
			}
		})
	}
}

func TestAdminCSRFValidation(t *testing.T) {
	ms := &mockStore{
		user: model.User{ID: 2, Username: "admin", IsAdmin: true},
		users: []model.User{
			{ID: 2, Username: "admin", IsAdmin: true},
		},
	}
	handler := newTestWeb(ms)

	endpoints := []string{
		"/admin/settings",
		"/admin/kids/create",
		"/admin/kids/update",
		"/admin/kids/delete",
		"/admin/users/create",
		"/admin/users/update",
		"/admin/users/delete",
	}

	for _, ep := range endpoints {
		t.Run("missing csrf "+ep, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, ep, strings.NewReader("name=test"))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("X-Webauth-User", "admin")
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s missing csrf status = %d, want 403", ep, rec.Code)
			}
		})

		t.Run("cross-site csrf "+ep, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, ep, strings.NewReader("csrf_token=123"))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("X-Webauth-User", "admin")
			req.Header.Set("Sec-Fetch-Site", "cross-site")
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s cross-site csrf status = %d, want 403", ep, rec.Code)
			}
		})
	}
}

func TestAdminUnknownSubpath(t *testing.T) {
	ms := &mockStore{
		user: model.User{ID: 1, Username: "admin", IsAdmin: true},
	}
	handler := newTestWeb(ms)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/unknown/subpath", nil)
	req.Header.Set("X-Webauth-User", "admin")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown subpath status = %d, want 404", rec.Code)
	}
}

func TestAdminGetAndStatusBanner(t *testing.T) {
	ms := &mockStore{
		user: model.User{ID: 1, Username: "admin", IsAdmin: true},
		homeData: store.HomeData{
			Settings: model.Settings{
				PageTitle:        "Admin Test Bank",
				Currency:         "USD",
				Timezone:         "America/New_York",
				DefaultNoteCount: 25,
				MaxNoteCount:     250,
				AllowanceAuthor:  "admin",
			},
		},
		kids: []model.Kid{
			{ID: 1, Name: "Alice", Balance: 1500, Allowance: 200, LastAllowance: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
		},
		users: []model.User{
			{ID: 1, Username: "admin", IsAdmin: true},
			{ID: 2, Username: "bob", IsAdmin: false},
		},
	}
	handler := newTestWeb(ms)

	// Test a GET request as an administrator.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin?status=settings_saved", nil)
	req.Header.Set("X-Webauth-User", "admin")
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin status = %d, want 200", rec.Code)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
	}
	body := rec.Body.String()
	if !strings.Contains(body, "The server saved the settings.") {
		t.Error("body does not contain whitelisted status message")
	}
	if !strings.Contains(body, "Admin Test Bank") {
		t.Error("body does not contain page title")
	}
	if !strings.Contains(body, "Alice") {
		t.Error("body does not contain child account name")
	}
	if !strings.Contains(body, "Back to Tracker") {
		t.Error("body does not contain link back to /")
	}
	if !strings.Contains(body, "Promote to Administrator") {
		t.Error("body does not contain Promote to Administrator button")
	}
	if !strings.Contains(body, "Demote to Standard User") {
		t.Error("body does not contain Demote to Standard User button")
	}
	if !strings.Contains(body, "Delete this user account?") {
		t.Error("body does not contain Delete this user account confirmation")
	}
	if strings.Contains(body, "Promote to Admin<") {
		t.Error("body contains unexpanded Promote to Admin button")
	}

	// The response must not reflect arbitrary status parameters.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/admin?status=arbitrary_text_injection", nil)
	req.Header.Set("X-Webauth-User", "admin")
	handler.ServeHTTP(rec, req)
	if strings.Contains(rec.Body.String(), "arbitrary_text_injection") {
		t.Error("body reflected unwhitelisted status parameter")
	}

	// Test GET and HEAD requests on /admin/check.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/admin/check", nil)
	req.Header.Set("X-Webauth-User", "admin")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin/check status = %d, want 200", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodHead, "/admin/check", nil)
	req.Header.Set("X-Webauth-User", "admin")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HEAD /admin/check status = %d, want 200", rec.Code)
	}
}

func TestAdminSettingsPost(t *testing.T) {
	ms := &mockStore{
		user: model.User{ID: 1, Username: "admin", IsAdmin: true},
	}
	handler := newTestWeb(ms)
	token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	// Reject settings updates with an empty page title.
	form := url.Values{
		"csrf_token":                   {token},
		"page_title":                   {""},
		"currency":                     {"CHF"},
		"timezone":                     {"Europe/Zurich"},
		"default_note_count":           {"20"},
		"max_note_count":               {"500"},
		"allowance_author":             {"system"},
		"birthday_allowance_increment": {"0.00"},
	}
	rec := postAdminForm(t, handler, "/admin/settings", form, token)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for empty title", rec.Code)
	}

	// Reject settings updates with a negative birthday allowance increment.
	form.Set("page_title", "Valid Title")
	form.Set("birthday_allowance_increment", "-2.50")
	rec = postAdminForm(t, handler, "/admin/settings", form, token)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for negative birthday increment", rec.Code)
	}

	// Reject settings updates with an invalid birthday increment format.
	form.Set("birthday_allowance_increment", "abc")
	rec = postAdminForm(t, handler, "/admin/settings", form, token)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for invalid birthday increment format", rec.Code)
	}

	// Reject settings updates with an empty or whitespace-only timezone.
	form.Set("birthday_allowance_increment", "0.00")
	for _, badTZ := range []string{"", "   "} {
		form.Set("timezone", badTZ)
		rec = postAdminForm(t, handler, "/admin/settings", form, token)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 for timezone %q", rec.Code, badTZ)
		}
	}
	form.Set("timezone", "Europe/Zurich")

	// Update system settings successfully.
	form.Set("page_title", "New Title")
	form.Set("birthday_allowance_increment", "5.00")
	rec = postAdminForm(t, handler, "/admin/settings", form, token)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303 for settings update", rec.Code)
	}
	if rec.Header().Get("Location") != "/admin?status=settings_saved" {
		t.Fatalf("Location = %q, want /admin?status=settings_saved", rec.Header().Get("Location"))
	}
	if ms.settings.PageTitle != "New Title" {
		t.Errorf("saved settings PageTitle = %q, want New Title", ms.settings.PageTitle)
	}
	if ms.settings.BirthdayAllowanceIncrement != 500 {
		t.Errorf("saved settings BirthdayAllowanceIncrement = %d, want 500", ms.settings.BirthdayAllowanceIncrement)
	}
}

func TestAdminKidsManagement(t *testing.T) {
	ms := &mockStore{
		user: model.User{ID: 1, Username: "admin", IsAdmin: true},
		homeData: store.HomeData{
			Settings: model.Settings{Timezone: "Europe/Zurich", AllowanceAuthor: "system"},
		},
		kids: []model.Kid{
			{ID: 1, Name: "Alice", Balance: 1000, Allowance: 100, LastAllowance: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
		},
	}
	handler := newTestWeb(ms)
	token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	// Create a child account with an invalid balance.
	form := url.Values{
		"csrf_token":      {token},
		"name":            {"Bob"},
		"initial_balance": {"not-amount"},
		"allowance":       {"5.00"},
		"last_allowance":  {"2026-02-01"},
	}
	rec := postAdminForm(t, handler, "/admin/kids/create", form, token)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("create bad balance status = %d, want 400", rec.Code)
	}

	// Create a child account with an invalid date format.
	form.Set("initial_balance", "10.00")
	form.Set("last_allowance", "01/02/2026")
	rec = postAdminForm(t, handler, "/admin/kids/create", form, token)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("create bad date status = %d, want 400", rec.Code)
	}

	// Create a child account with an invalid birthday day.
	form.Set("last_allowance", "2026-02-01")
	form.Set("birthday_month", "2")
	form.Set("birthday_day", "30")
	rec = postAdminForm(t, handler, "/admin/kids/create", form, token)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("create bad birthday status = %d, want 400", rec.Code)
	}

	// Create a child account with a partial birthday.
	form.Set("birthday_day", "")
	rec = postAdminForm(t, handler, "/admin/kids/create", form, token)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("create partial birthday status = %d, want 400", rec.Code)
	}

	// Create a child account with a valid birthday.
	form.Set("birthday_day", "15")

	// Create a child account with a duplicate name.
	ms.createKidErr = model.ErrDuplicateKidName
	form.Set("last_allowance", "2026-02-01")
	rec = postAdminForm(t, handler, "/admin/kids/create", form, token)
	if rec.Code != http.StatusConflict {
		t.Errorf("create duplicate status = %d, want 409", rec.Code)
	}

	// Create a child account successfully.
	ms.createKidErr = nil
	rec = postAdminForm(t, handler, "/admin/kids/create", form, token)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create happy path status = %d, want 303", rec.Code)
	}
	if rec.Header().Get("Location") != "/admin?status=kid_created" {
		t.Errorf("create Location = %q, want /admin?status=kid_created", rec.Header().Get("Location"))
	}

	// Update a child account with an invalid child account identifier.
	badUpdateIDForm := url.Values{"csrf_token": {token}, "id": {"not-an-id"}}
	rec = postAdminForm(t, handler, "/admin/kids/update", badUpdateIDForm, token)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("update invalid child ID status = %d, want 400", rec.Code)
	}
	wantInvalidChildID := "The request contains an invalid child account identifier."
	if strings.TrimSpace(rec.Body.String()) != wantInvalidChildID {
		t.Errorf("update invalid child ID body = %q, want %q", strings.TrimSpace(rec.Body.String()), wantInvalidChildID)
	}

	// Update a missing child account.
	ms.updateKidErr = store.ErrChildNotFound
	uForm := url.Values{
		"csrf_token":     {token},
		"id":             {"999"},
		"name":           {"Alice"},
		"allowance":      {"15.00"},
		"last_allowance": {"2026-03-01"},
	}
	rec = postAdminForm(t, handler, "/admin/kids/update", uForm, token)
	if rec.Code != http.StatusNotFound {
		t.Errorf("update not found status = %d, want 404", rec.Code)
	}
	if strings.TrimSpace(rec.Body.String()) != "The server did not find the child account." {
		t.Errorf("update not found body = %q", strings.TrimSpace(rec.Body.String()))
	}

	// Update a child account with a duplicate name.
	ms.updateKidErr = model.ErrDuplicateKidName
	rec = postAdminForm(t, handler, "/admin/kids/update", uForm, token)
	if rec.Code != http.StatusConflict {
		t.Errorf("update duplicate status = %d, want 409", rec.Code)
	}

	// Update a child account with an invalid birthday day.
	ms.updateKidErr = nil
	uForm.Set("id", "1")
	uForm.Set("birthday_month", "4")
	uForm.Set("birthday_day", "31")
	rec = postAdminForm(t, handler, "/admin/kids/update", uForm, token)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("update bad birthday status = %d, want 400", rec.Code)
	}

	// Update a child account successfully.
	uForm.Set("birthday_day", "20")
	rec = postAdminForm(t, handler, "/admin/kids/update", uForm, token)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("update happy path status = %d, want 303", rec.Code)
	}
	if rec.Header().Get("Location") != "/admin?status=kid_updated" {
		t.Errorf("update Location = %q, want /admin?status=kid_updated", rec.Header().Get("Location"))
	}

	// Delete a child account with an invalid child account identifier.
	badDeleteIDForm := url.Values{"csrf_token": {token}, "id": {"not-an-id"}}
	rec = postAdminForm(t, handler, "/admin/kids/delete", badDeleteIDForm, token)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("delete invalid child ID status = %d, want 400", rec.Code)
	}
	if strings.TrimSpace(rec.Body.String()) != wantInvalidChildID {
		t.Errorf("delete invalid child ID body = %q, want %q", strings.TrimSpace(rec.Body.String()), wantInvalidChildID)
	}

	// Delete a missing child account.
	ms.deleteKidErr = store.ErrChildNotFound
	dForm := url.Values{"csrf_token": {token}, "id": {"999"}}
	rec = postAdminForm(t, handler, "/admin/kids/delete", dForm, token)
	if rec.Code != http.StatusNotFound {
		t.Errorf("delete not found status = %d, want 404", rec.Code)
	}
	if strings.TrimSpace(rec.Body.String()) != "The server did not find the child account." {
		t.Errorf("delete not found body = %q", strings.TrimSpace(rec.Body.String()))
	}

	// Delete a child account successfully.
	ms.deleteKidErr = nil
	dForm.Set("id", "1")
	rec = postAdminForm(t, handler, "/admin/kids/delete", dForm, token)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("delete happy path status = %d, want 303", rec.Code)
	}
	if rec.Header().Get("Location") != "/admin?status=kid_deleted" {
		t.Errorf("delete Location = %q, want /admin?status=kid_deleted", rec.Header().Get("Location"))
	}
}

func TestAdminUsersManagement(t *testing.T) {
	ms := &mockStore{
		user: model.User{ID: 1, Username: "admin", IsAdmin: true},
		users: []model.User{
			{ID: 1, Username: "admin", IsAdmin: true},
		},
	}
	handler := newTestWeb(ms)
	token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	// Create a user with an invalid username.
	form := url.Values{"csrf_token": {token}, "username": {" invalid "}}
	rec := postAdminForm(t, handler, "/admin/users/create", form, token)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("create bad username status = %d, want 400", rec.Code)
	}

	// Create a user with a duplicate username.
	ms.createUserErr = model.ErrDuplicateUsername
	form.Set("username", "admin")
	rec = postAdminForm(t, handler, "/admin/users/create", form, token)
	if rec.Code != http.StatusConflict {
		t.Errorf("create duplicate user status = %d, want 409", rec.Code)
	}

	// Create a user successfully.
	ms.createUserErr = nil
	form.Set("username", "newuser")
	form.Set("is_admin", "1")
	rec = postAdminForm(t, handler, "/admin/users/create", form, token)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create user happy path status = %d, want 303", rec.Code)
	}
	if rec.Header().Get("Location") != "/admin?status=user_created" {
		t.Errorf("create user Location = %q, want /admin?status=user_created", rec.Header().Get("Location"))
	}

	// Reject demoting the last administrator.
	ms.setUserAdminErr = store.ErrLastAdmin
	uForm := url.Values{"csrf_token": {token}, "id": {"1"}, "is_admin": {"0"}}
	rec = postAdminForm(t, handler, "/admin/users/update", uForm, token)
	if rec.Code != http.StatusConflict {
		t.Errorf("demote last administrator status = %d, want 409", rec.Code)
	}

	// Update a user successfully.
	ms.setUserAdminErr = nil
	uForm.Set("id", "2")
	uForm.Set("is_admin", "1")
	rec = postAdminForm(t, handler, "/admin/users/update", uForm, token)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("update user status = %d, want 303", rec.Code)
	}
	if rec.Header().Get("Location") != "/admin?status=user_updated" {
		t.Errorf("update user Location = %q, want /admin?status=user_updated", rec.Header().Get("Location"))
	}

	// Reject deleting the last administrator.
	ms.deleteUserErr = store.ErrLastAdmin
	dForm := url.Values{"csrf_token": {token}, "id": {"1"}}
	rec = postAdminForm(t, handler, "/admin/users/delete", dForm, token)
	if rec.Code != http.StatusConflict {
		t.Errorf("delete last administrator status = %d, want 409", rec.Code)
	}
	if strings.TrimSpace(rec.Body.String()) != "The server cannot delete the last administrator." {
		t.Errorf("delete last administrator body = %q", strings.TrimSpace(rec.Body.String()))
	}

	// Delete a missing user.
	ms.deleteUserErr = store.ErrUserNotFound
	dForm.Set("id", "999")
	rec = postAdminForm(t, handler, "/admin/users/delete", dForm, token)
	if rec.Code != http.StatusNotFound {
		t.Errorf("delete missing user status = %d, want 404", rec.Code)
	}

	// Delete a user successfully.
	ms.deleteUserErr = nil
	dForm.Set("id", "2")
	rec = postAdminForm(t, handler, "/admin/users/delete", dForm, token)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("delete user status = %d, want 303", rec.Code)
	}
	if rec.Header().Get("Location") != "/admin?status=user_deleted" {
		t.Errorf("delete user Location = %q, want /admin?status=user_deleted", rec.Header().Get("Location"))
	}
}

func TestAdminXSSProtection(t *testing.T) {
	xssPayload := "<script>alert('xss')</script>"
	ms := &mockStore{
		user: model.User{ID: 1, Username: "admin", IsAdmin: true},
		homeData: store.HomeData{
			Settings: model.Settings{
				PageTitle:        xssPayload,
				Currency:         xssPayload,
				Timezone:         "Europe/Zurich",
				DefaultNoteCount: 20,
				MaxNoteCount:     500,
				AllowanceAuthor:  xssPayload,
			},
		},
		kids: []model.Kid{
			{
				ID:            1,
				Name:          xssPayload,
				Balance:       1000,
				Allowance:     100,
				LastAllowance: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
			},
		},
		users: []model.User{
			{
				ID:       1,
				Username: xssPayload,
				IsAdmin:  true,
			},
		},
	}
	handler := newTestWeb(ms)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin", nil)
	req.Header.Set("X-Webauth-User", "admin")
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "<script>alert('xss')</script>") {
		t.Fatal("administration HTML contains raw unescaped script tag")
	}
}

func TestAdminIntegrationRealStore(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "integration.db")
	ctx := context.Background()

	defSettings := model.Settings{
		PageTitle:        "Family Bank",
		Currency:         "CHF",
		Timezone:         "Europe/Zurich",
		DefaultNoteCount: 20,
		MaxNoteCount:     500,
		AllowanceAuthor:  "system",
	}

	st, err := store.Open(ctx, dbPath, defSettings)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer st.Close()

	// Create the initial administrator.
	adminUser, err := st.CreateUser(ctx, "admin", true)
	if err != nil {
		t.Fatalf("CreateUser admin failed: %v", err)
	}

	handler := newTestHandler(st, "X-Webauth-User", nil)

	token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	// 1. Update settings via POST /admin/settings.
	setForm := url.Values{
		"csrf_token":         {token},
		"page_title":         {"Updated Bank"},
		"currency":           {"EUR"},
		"timezone":           {"Europe/Zurich"},
		"default_note_count": {"10"},
		"max_note_count":     {"100"},
		"allowance_author":   {"banker"},
	}
	rec := postAdminForm(t, handler, "/admin/settings", setForm, token)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("settings update status = %d, want 303", rec.Code)
	}

	// Check that GET / reflects the updated title immediately.
	getHome := httptest.NewRecorder()
	reqHome := httptest.NewRequest(http.MethodGet, "/", nil)
	handler.ServeHTTP(getHome, reqHome)
	if getHome.Code != http.StatusOK {
		t.Fatalf("GET / status = %d", getHome.Code)
	}
	if !strings.Contains(getHome.Body.String(), "Updated Bank") {
		t.Error("home page does not reflect updated title")
	}

	// 2. Create a child account with an initial balance via POST /admin/kids/create.
	kidForm := url.Values{
		"csrf_token":      {token},
		"name":            {"Sam"},
		"initial_balance": {"25.50"},
		"allowance":       {"5.00"},
		"last_allowance":  {"2026-01-01"},
	}
	rec = postAdminForm(t, handler, "/admin/kids/create", kidForm, token)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("kid create status = %d, want 303", rec.Code)
	}

	// Check the child account on GET /.
	getHome = httptest.NewRecorder()
	reqHome = httptest.NewRequest(http.MethodGet, "/", nil)
	handler.ServeHTTP(getHome, reqHome)
	body := getHome.Body.String()
	if !strings.Contains(body, "Sam") || !strings.Contains(body, "25.50") {
		t.Errorf("home page missing Sam or initial balance: %s", body)
	}
	if !strings.Contains(body, "Initial balance") {
		t.Error("home page missing initial balance audit note")
	}

	// 3. Add a second administrator account.
	userForm := url.Values{
		"csrf_token": {token},
		"username":   {"admin2"},
		"is_admin":   {"1"},
	}
	rec = postAdminForm(t, handler, "/admin/users/create", userForm, token)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("user create status = %d, want 303", rec.Code)
	}

	// Check that two administrators exist.
	users, err := st.ListUsers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 2 || !users[0].IsAdmin || !users[1].IsAdmin {
		t.Fatalf("unexpected users: %+v", users)
	}

	// Deleting the second administrator succeeds.
	delUserForm := url.Values{"csrf_token": {token}, "id": {fmt.Sprintf("%d", users[1].ID)}}
	rec = postAdminForm(t, handler, "/admin/users/delete", delUserForm, token)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("delete second administrator status = %d, want 303", rec.Code)
	}

	// Deleting the last remaining administrator returns HTTP 409.
	delSoleAdminForm := url.Values{"csrf_token": {token}, "id": {fmt.Sprintf("%d", adminUser.ID)}}
	rec = postAdminForm(t, handler, "/admin/users/delete", delSoleAdminForm, token)
	if rec.Code != http.StatusConflict {
		t.Fatalf("delete sole administrator status = %d, want 409", rec.Code)
	}
}

func TestRealSQLiteBirthdayAllowanceIntegration(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "birthday_test.db")
	ctx := context.Background()

	loc, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(ctx, dbPath, model.Settings{
		PageTitle:                  "Birthday Tracker",
		Currency:                   "CHF",
		Timezone:                   "Europe/Zurich",
		DefaultNoteCount:           20,
		MaxNoteCount:               500,
		AllowanceAuthor:            "system",
		BirthdayAllowanceIncrement: 0,
	})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer st.Close()

	if _, err := st.CreateUser(ctx, "admin", true); err != nil {
		t.Fatalf("CreateUser admin failed: %v", err)
	}

	simulatedTime := time.Date(2026, time.March, 1, 10, 0, 0, 0, loc)
	var clockMutex sync.Mutex
	nowFunc := func() time.Time {
		clockMutex.Lock()
		defer clockMutex.Unlock()
		return simulatedTime
	}

	handler := NewHandler(st, "X-Webauth-User", nil, nowFunc, nil, nil)
	token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	// 1. Update settings with a birthday allowance increment.
	setForm := url.Values{
		"csrf_token":                   {token},
		"page_title":                   {"Birthday Tracker"},
		"currency":                     {"CHF"},
		"timezone":                     {"Europe/Zurich"},
		"default_note_count":           {"20"},
		"max_note_count":               {"500"},
		"allowance_author":             {"system"},
		"birthday_allowance_increment": {"3.00"},
	}
	rec := postAdminForm(t, handler, "/admin/settings", setForm, token)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("settings update status = %d, want 303", rec.Code)
	}

	// Reject a negative birthday allowance increment.
	setForm.Set("birthday_allowance_increment", "-1.00")
	rec = postAdminForm(t, handler, "/admin/settings", setForm, token)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("negative increment status = %d, want 400", rec.Code)
	}

	// 2. Reject invalid birthday dates on CreateKid.
	kidForm := url.Values{
		"csrf_token":      {token},
		"name":            {"Mia"},
		"initial_balance": {"0.00"},
		"allowance":       {"10.00"},
		"last_allowance":  {"2026-03-01"},
		"birthday_month":  {"2"},
		"birthday_day":    {"30"},
	}
	rec = postAdminForm(t, handler, "/admin/kids/create", kidForm, token)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("create invalid birthday Feb 30 status = %d, want 400", rec.Code)
	}

	// Reject partial birthday values.
	kidForm.Set("birthday_day", "")
	rec = postAdminForm(t, handler, "/admin/kids/create", kidForm, token)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("create partial birthday status = %d, want 400", rec.Code)
	}

	// Provide valid birthday values for March 15.
	kidForm.Set("birthday_month", "3")
	kidForm.Set("birthday_day", "15")
	rec = postAdminForm(t, handler, "/admin/kids/create", kidForm, token)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create kid status = %d, want 303", rec.Code)
	}

	kids, err := st.ListKids(ctx, loc)
	if err != nil {
		t.Fatal(err)
	}
	if len(kids) != 1 {
		t.Fatalf("expected 1 kid, got %d", len(kids))
	}
	miaID := kids[0].ID
	if kids[0].LastBirthdayYear != 2025 {
		t.Errorf("LastBirthdayYear = %d, want 2025", kids[0].LastBirthdayYear)
	}

	// 3. Edit name and allowance only. Check that the store preserves LastBirthdayYear.
	uForm := url.Values{
		"csrf_token":     {token},
		"id":             {fmt.Sprintf("%d", miaID)},
		"name":           {"Mia Updated"},
		"allowance":      {"10.00"},
		"last_allowance": {"2026-03-01"},
		"birthday_month": {"3"},
		"birthday_day":   {"15"},
	}
	rec = postAdminForm(t, handler, "/admin/kids/update", uForm, token)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("update kid status = %d, want 303", rec.Code)
	}
	kids, _ = st.ListKids(ctx, loc)
	if kids[0].LastBirthdayYear != 2025 {
		t.Errorf("LastBirthdayYear after name edit = %d, want 2025", kids[0].LastBirthdayYear)
	}

	// 4. Advance the clock past the birthday to March 20.
	clockMutex.Lock()
	simulatedTime = time.Date(2026, time.March, 20, 10, 0, 0, 0, loc)
	clockMutex.Unlock()

	// GET / triggers the allowance check.
	getHome := httptest.NewRecorder()
	reqHome := httptest.NewRequest(http.MethodGet, "/", nil)
	handler.ServeHTTP(getHome, reqHome)
	if getHome.Code != http.StatusOK {
		t.Fatalf("GET / on March 20 status = %d", getHome.Code)
	}

	kids, _ = st.ListKids(ctx, loc)
	if kids[0].Allowance != 1300 {
		t.Errorf("allowance after birthday = %d, want 1300 (10.00 + 3.00)", kids[0].Allowance)
	}
	if kids[0].LastBirthdayYear != 2026 {
		t.Errorf("LastBirthdayYear after birthday = %d, want 2026", kids[0].LastBirthdayYear)
	}

	body := getHome.Body.String()
	if !strings.Contains(body, "Birthday allowance increase for Mia Updated: 10.00 to 13.00") {
		t.Errorf("home page missing birthday note: %s", body)
	}

	// 5. Advance the clock to April 1.
	clockMutex.Lock()
	simulatedTime = time.Date(2026, time.April, 1, 10, 0, 0, 0, loc)
	clockMutex.Unlock()

	getHome = httptest.NewRecorder()
	reqHome = httptest.NewRequest(http.MethodGet, "/", nil)
	handler.ServeHTTP(getHome, reqHome)
	if getHome.Code != http.StatusOK {
		t.Fatalf("GET / on April 1 status = %d", getHome.Code)
	}

	kids, _ = st.ListKids(ctx, loc)
	if kids[0].Balance != 1300 {
		t.Errorf("balance after April 1 payout = %d, want 1300", kids[0].Balance)
	}

	// 6. Clear the birthday (0, 0) on the child account via POST /admin/kids/update.
	uForm.Set("birthday_month", "")
	uForm.Set("birthday_day", "")
	rec = postAdminForm(t, handler, "/admin/kids/update", uForm, token)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("clear birthday status = %d, want 303", rec.Code)
	}
	kids, _ = st.ListKids(ctx, loc)
	if kids[0].BirthdayMonth != 0 || kids[0].BirthdayDay != 0 || kids[0].LastBirthdayYear != 0 {
		t.Errorf("expected cleared birthday fields, got %+v", kids[0])
	}
}

func TestHomeSetupNotice(t *testing.T) {
	// Case 1: The home page displays the setup notice when no administrator exists.
	ms := &mockStore{
		homeData: store.HomeData{
			Settings: model.Settings{
				PageTitle:        "Money Tracker",
				Currency:         "CHF",
				DefaultNoteCount: 20,
			},
			NeedsAdminSetup: true,
		},
	}
	handler := newTestWeb(ms)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "No administrator account exists.") {
		t.Error("home page missing zero-administrator setup notice")
	}
	if !strings.Contains(body, `<a href="/admin">Open the administration page to create one.</a>`) {
		t.Error("home page missing link to /admin in setup notice")
	}

	// Case 2: The home page hides the setup notice when an administrator exists.
	ms2 := &mockStore{
		user: model.User{ID: 1, Username: "admin", IsAdmin: true},
		homeData: store.HomeData{
			Settings: model.Settings{
				PageTitle:        "Money Tracker",
				Currency:         "CHF",
				DefaultNoteCount: 20,
			},
			NeedsAdminSetup: false,
		},
	}
	handler2 := newTestWeb(ms2)

	rec2 := httptest.NewRecorder()
	handler2.ServeHTTP(rec2, req)

	if rec2.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", rec2.Code)
	}
	body2 := rec2.Body.String()
	if strings.Contains(body2, "No administrator account exists.") {
		t.Error("home page displays setup notice when administrator exists")
	}
}

func TestHomeAdminBanner(t *testing.T) {
	trustedProxy := netip.MustParsePrefix("10.0.0.0/8")

	tests := []struct {
		name            string
		needsAdminSetup bool
		trustedProxies  []netip.Prefix
		remoteAddr      string
		headerValues    []string
		wantAdminBanner bool
		wantSetupBanner bool
	}{
		{
			name:            "unauthenticated user",
			wantAdminBanner: false,
		},
		{
			name:            "authenticated standard user",
			headerValues:    []string{"regular"},
			wantAdminBanner: false,
		},
		{
			name:            "authenticated unknown user",
			headerValues:    []string{"ghost"},
			wantAdminBanner: false,
		},
		{
			name:            "authenticated administrator",
			headerValues:    []string{"admin"},
			wantAdminBanner: true,
		},
		{
			name:            "administrator from trusted proxy",
			trustedProxies:  []netip.Prefix{trustedProxy},
			remoteAddr:      "10.1.2.3:4567",
			headerValues:    []string{"admin"},
			wantAdminBanner: true,
		},
		{
			name:            "administrator from untrusted proxy",
			trustedProxies:  []netip.Prefix{trustedProxy},
			remoteAddr:      "192.168.1.50:4567",
			headerValues:    []string{"admin"},
			wantAdminBanner: false,
		},
		{
			name:            "duplicate auth headers rejected",
			headerValues:    []string{"admin", "regular"},
			wantAdminBanner: false,
		},
		{
			name:            "invalid username rejected",
			headerValues:    []string{"bad user!"},
			wantAdminBanner: false,
		},
		{
			name:            "setup banner takes precedence when no admin exists",
			needsAdminSetup: true,
			headerValues:    []string{"admin"},
			wantAdminBanner: false,
			wantSetupBanner: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ms := &mockStore{
				users: []model.User{
					{ID: 1, Username: "regular", IsAdmin: false},
					{ID: 2, Username: "admin", IsAdmin: true},
				},
				homeData: store.HomeData{
					Settings: model.Settings{
						PageTitle:        "Money Tracker",
						Currency:         "CHF",
						DefaultNoteCount: 20,
					},
					NeedsAdminSetup: tc.needsAdminSetup,
				},
			}
			handler := newTestHandler(ms, "X-Webauth-User", tc.trustedProxies)

			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if tc.remoteAddr != "" {
				req.RemoteAddr = tc.remoteAddr
			}
			for _, v := range tc.headerValues {
				req.Header.Add("X-Webauth-User", v)
			}

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("GET / status = %d, want 200", rec.Code)
			}

			body := rec.Body.String()
			bannerMarker := `<div class="admin-banner">`
			linkMarker := `<a href="/admin">Open the administration page</a>`
			hasAdminBanner := strings.Contains(body, bannerMarker)
			hasAdminLink := strings.Contains(body, linkMarker)

			if hasAdminBanner != tc.wantAdminBanner {
				t.Errorf("admin banner present = %v, want %v", hasAdminBanner, tc.wantAdminBanner)
			}
			if hasAdminLink != tc.wantAdminBanner {
				t.Errorf("admin link present = %v, want %v", hasAdminLink, tc.wantAdminBanner)
			}
			if tc.wantAdminBanner {
				bannerIdx := strings.Index(body, bannerMarker)
				formIdx := strings.Index(body, `<form id="updateForm"`)
				if formIdx < 0 || bannerIdx > formIdx {
					t.Errorf("admin banner index = %d, want before updateForm index = %d", bannerIdx, formIdx)
				}
			}

			hasSetupBanner := strings.Contains(body, `class="setup-banner"`)
			if hasSetupBanner != tc.wantSetupBanner {
				t.Errorf("setup banner present = %v, want %v", hasSetupBanner, tc.wantSetupBanner)
			}

			wantClientCheck := !tc.needsAdminSetup && !tc.wantAdminBanner
			hasClientCheck := strings.Contains(body, `fetch('/admin/check'`)
			if hasClientCheck != wantClientCheck {
				t.Errorf("client /admin/check script present = %v, want %v", hasClientCheck, wantClientCheck)
			}
		})
	}
}

func TestHomeFlashStatusAndInlineHTMLValidation(t *testing.T) {
	ms := &mockStore{
		user: model.User{ID: 1, Username: "alice", IsAdmin: true},
		homeData: store.HomeData{
			Settings: model.Settings{
				PageTitle:        "Family Bank",
				Currency:         "CHF",
				Timezone:         "UTC",
				DefaultNoteCount: 20,
				MaxNoteCount:     500,
				AllowanceAuthor:  "system",
			},
			Kids: []model.Kid{
				{ID: 1, Name: "Leo", Balance: 1500, Allowance: 500, LastAllowance: time.Now()},
			},
			Notes: []model.Note{
				{
					ID:      1,
					Value:   "Chores",
					Author:  "alice",
					Created: time.Now(),
					Ledger: []model.LedgerEntry{
						{KidID: 1, KidName: "Leo", Start: 1000, Diff: 500, End: 1500},
						{KidID: 1, KidName: "Leo", Start: 1500, Diff: -200, End: 1300},
					},
				},
			},
		},
	}
	handler := newTestWeb(ms)
	token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	// 1. Successful POST /update sets the flash status cookie and preserves redirect Location.
	form := url.Values{
		"csrf_token":       {token},
		"balance_adjust_1": {"5.00"},
		"note":             {"Bonus"},
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/update", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Webauth-User", "alice")
	req.Host = "localhost:8080"
	req.AddCookie(&http.Cookie{Name: auth.CSRFCookieName, Value: token})
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /update status = %d, want 303", rec.Code)
	}
	var statusCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == homeStatusCookieName {
			statusCookie = c
		}
	}
	if statusCookie == nil || statusCookie.Value != "updated" {
		t.Fatalf("expected %s=updated cookie, got %+v", homeStatusCookieName, statusCookie)
	}

	// 2. GET / consumes the flash cookie, shows confirmation banner, and clears cookie.
	recHome := httptest.NewRecorder()
	reqHome := httptest.NewRequest(http.MethodGet, "/", nil)
	reqHome.AddCookie(statusCookie)
	handler.ServeHTTP(recHome, reqHome)

	if recHome.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", recHome.Code)
	}
	body := recHome.Body.String()
	if !strings.Contains(body, `role="status"`) || !strings.Contains(body, "The server saved the balance adjustment.") {
		t.Error("home page missing confirmation banner after update")
	}
	if !strings.Contains(body, `class="delta-pos"`) || !strings.Contains(body, `class="delta-neg"`) {
		t.Error("home page missing signed delta classes")
	}
	if !strings.Contains(body, `aria-label="Adjust balance for Leo"`) || !strings.Contains(body, `inputmode="decimal"`) {
		t.Error("home page missing accessible adjustment input attributes")
	}
	cleared := false
	for _, c := range recHome.Result().Cookies() {
		if c.Name == homeStatusCookieName && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Error("home page did not clear flash status cookie")
	}

	// 3. Unknown flash cookie value is ignored.
	recBadCookie := httptest.NewRecorder()
	reqBadCookie := httptest.NewRequest(http.MethodGet, "/", nil)
	reqBadCookie.AddCookie(&http.Cookie{Name: homeStatusCookieName, Value: "<script>bad</script>"})
	handler.ServeHTTP(recBadCookie, reqBadCookie)
	if strings.Contains(recBadCookie.Body.String(), "<script>bad</script>") {
		t.Error("home page reflected unknown flash status cookie")
	}

	// 4. POST /update with Accept: text/html renders inline HTML error and preserves values.
	badForm := url.Values{
		"csrf_token":       {token},
		"balance_adjust_1": {"not-a-num"},
		"note":             {"Keep my note"},
	}
	recErr := httptest.NewRecorder()
	reqErr := httptest.NewRequest(http.MethodPost, "/update", strings.NewReader(badForm.Encode()))
	reqErr.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqErr.Header.Set("Accept", "text/html,application/xhtml+xml")
	reqErr.Header.Set("X-Webauth-User", "alice")
	reqErr.Host = "localhost:8080"
	reqErr.AddCookie(&http.Cookie{Name: auth.CSRFCookieName, Value: token})
	handler.ServeHTTP(recErr, reqErr)

	if recErr.Code != http.StatusBadRequest {
		t.Fatalf("POST /update HTML error status = %d, want 400", recErr.Code)
	}
	if ct := recErr.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("Content-Type = %q, want text/html", ct)
	}
	errBody := recErr.Body.String()
	if !strings.Contains(errBody, `role="alert"`) || !strings.Contains(errBody, "invalid adjustment amount") {
		t.Error("HTML error response missing inline alert message")
	}
	if !strings.Contains(errBody, "Keep my note") || !strings.Contains(errBody, `value="not-a-num"`) {
		t.Error("HTML error response did not preserve submitted form values")
	}

	// 5. POST /admin/settings with Accept: text/html renders inline HTML error.
	badSettings := url.Values{
		"csrf_token":         {token},
		"page_title":         {""},
		"currency":           {"CHF"},
		"timezone":           {"UTC"},
		"default_note_count": {"20"},
		"max_note_count":     {"500"},
		"allowance_author":   {"system"},
	}
	recAdminErr := httptest.NewRecorder()
	reqAdminErr := httptest.NewRequest(http.MethodPost, "/admin/settings", strings.NewReader(badSettings.Encode()))
	reqAdminErr.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqAdminErr.Header.Set("Accept", "text/html")
	reqAdminErr.Header.Set("X-Webauth-User", "alice")
	reqAdminErr.Host = "localhost:8080"
	reqAdminErr.AddCookie(&http.Cookie{Name: auth.CSRFCookieName, Value: token})
	handler.ServeHTTP(recAdminErr, reqAdminErr)

	if recAdminErr.Code != http.StatusBadRequest {
		t.Fatalf("POST /admin/settings HTML error status = %d, want 400", recAdminErr.Code)
	}
	adminErrBody := recAdminErr.Body.String()
	if !strings.Contains(adminErrBody, `role="alert"`) || !strings.Contains(adminErrBody, `<dialog id="confirmDialog"`) {
		t.Error("admin HTML error response missing alert banner or confirmation dialog markup")
	}
}

func TestInteractiveZeroAdminFlow(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "interactive_admin.db")
	ctx := context.Background()

	defSettings := model.Settings{
		PageTitle:                  "Interactive Bank",
		Currency:                   "CHF",
		Timezone:                   "Europe/Zurich",
		DefaultNoteCount:           20,
		MaxNoteCount:               500,
		AllowanceAuthor:            "system",
		BirthdayAllowanceIncrement: 0,
	}

	st, err := store.Open(ctx, dbPath, defSettings)
	if err != nil {
		t.Fatalf("Open store failed: %v", err)
	}
	defer st.Close()

	handler := newTestHandler(st, "X-Webauth-User", nil)

	// Step 1: GET /admin renders the setup form without exposing sensitive data.
	req := httptest.NewRequest(http.MethodGet, "/admin", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin on zero-administrator database status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Administrator Setup") || !strings.Contains(body, `<form action="/admin/setup"`) {
		t.Errorf("unexpected setup page body: %s", body)
	}
	if strings.Contains(body, "Interactive Bank") {
		t.Error("setup page must not render system settings")
	}

	cookies := rec.Result().Cookies()
	var csrfCookie *http.Cookie
	for _, c := range cookies {
		if c.Name == auth.CSRFCookieName {
			csrfCookie = c
			break
		}
	}
	if csrfCookie == nil {
		t.Fatal("missing CSRF cookie in setup response")
	}
	csrfToken := csrfCookie.Value

	// Step 2: GET /admin/check redirects 303 to /admin.
	req = httptest.NewRequest(http.MethodGet, "/admin/check", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("GET /admin/check status = %d, want 303", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/admin" {
		t.Errorf("GET /admin/check redirect location = %q, want /admin", loc)
	}

	// Step 3: POST /admin/settings returns 403 Forbidden.
	setForm := url.Values{
		"csrf_token": {csrfToken},
		"page_title": {"Hacked"},
	}
	req = httptest.NewRequest(http.MethodPost, "/admin/settings", strings.NewReader(setForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(csrfCookie)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("POST /admin/settings on zero-administrator database status = %d, want 403", rec.Code)
	}

	// Step 4: POST /admin/setup without CSRF returns 403 Forbidden.
	setupForm := url.Values{
		"username": {"firstadmin"},
	}
	req = httptest.NewRequest(http.MethodPost, "/admin/setup", strings.NewReader(setupForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("POST /admin/setup without CSRF status = %d, want 403", rec.Code)
	}

	// Step 5: POST /admin/setup with a bad username returns 400 Bad Request.
	badForm := url.Values{
		"username":   {"   "},
		"csrf_token": {csrfToken},
	}
	req = httptest.NewRequest(http.MethodPost, "/admin/setup", strings.NewReader(badForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(csrfCookie)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /admin/setup invalid username status = %d, want 400", rec.Code)
	}

	// Step 6: A valid POST /admin/setup request returns HTTP 200 OK.
	validForm := url.Values{
		"username":   {"firstadmin"},
		"csrf_token": {csrfToken},
	}
	req = httptest.NewRequest(http.MethodPost, "/admin/setup", strings.NewReader(validForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(csrfCookie)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("POST /admin/setup valid status = %d, want 200", rec.Code)
	}
	body = rec.Body.String()
	if !strings.Contains(body, "firstadmin") || !strings.Contains(body, `<a href="/admin">Continue to Administration</a>`) {
		t.Errorf("unexpected confirmation body: %s", body)
	}

	// Step 7: A repeated POST /admin/setup request returns 403 Forbidden.
	req = httptest.NewRequest(http.MethodPost, "/admin/setup", strings.NewReader(validForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(csrfCookie)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("repeated POST /admin/setup status = %d, want 403", rec.Code)
	}

	// Step 8: GET /admin without a header returns 401 Unauthorized.
	req = httptest.NewRequest(http.MethodGet, "/admin", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET /admin without header status = %d, want 401", rec.Code)
	}

	// Step 9: GET /admin with a non-administrator user returns 403 Forbidden.
	if _, err := st.CreateUser(ctx, "regular", false); err != nil {
		t.Fatalf("CreateUser regular failed: %v", err)
	}
	req = httptest.NewRequest(http.MethodGet, "/admin", nil)
	req.Header.Set("X-Webauth-User", "regular")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("GET /admin non-administrator user status = %d, want 403", rec.Code)
	}

	// Step 10: GET /admin with the created administrator returns the 200 dashboard.
	req = httptest.NewRequest(http.MethodGet, "/admin", nil)
	req.Header.Set("X-Webauth-User", "firstadmin")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin created administrator status = %d, want 200", rec.Code)
	}
	body = rec.Body.String()
	if !strings.Contains(body, "Interactive Bank") || !strings.Contains(body, "Administration") {
		t.Errorf("dashboard body missing expected text: %s", body)
	}
}

func TestAutomaticProxyHeaderZeroAdminFlow(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "proxy_admin.db")
	ctx := context.Background()

	defSettings := model.Settings{
		PageTitle:                  "Proxy Bank",
		Currency:                   "CHF",
		Timezone:                   "Europe/Zurich",
		DefaultNoteCount:           20,
		MaxNoteCount:               500,
		AllowanceAuthor:            "system",
		BirthdayAllowanceIncrement: 0,
	}

	st, err := store.Open(ctx, dbPath, defSettings)
	if err != nil {
		t.Fatalf("Open store failed: %v", err)
	}
	defer st.Close()

	trustedPrefix, err := netip.ParsePrefix("10.0.0.0/8")
	if err != nil {
		t.Fatalf("ParsePrefix failed: %v", err)
	}

	var logBuf bytes.Buffer
	handler := NewHandler(st, "X-Webauth-User", []netip.Prefix{trustedPrefix}, nil, log.New(&logBuf, "", 0), nil)

	req := httptest.NewRequest(http.MethodGet, "/admin", nil)
	req.Header.Set("X-Webauth-User", "proxyadmin")
	req.RemoteAddr = "10.1.2.3:54321"

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin with proxy header status = %d, want 200", rec.Code)
	}
	if !strings.Contains(logBuf.String(), "The server initialized the first administrator account.") {
		t.Errorf("expected injected logger message, got %q", logBuf.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Proxy Bank") || !strings.Contains(body, "Administration") {
		t.Errorf("expected dashboard body, got: %s", body)
	}

	adminCount, err := st.CountAdmins(ctx)
	if err != nil {
		t.Fatalf("CountAdmins failed: %v", err)
	}
	if adminCount != 1 {
		t.Fatalf("adminCount = %d, want 1", adminCount)
	}

	user, err := st.GetUserByUsername(ctx, "proxyadmin")
	if err != nil {
		t.Fatalf("GetUserByUsername failed: %v", err)
	}
	if !user.IsAdmin {
		t.Error("proxyadmin user IsAdmin = false, want true")
	}
}

func TestUntrustedProxySpoofZeroAdmin(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "untrusted_proxy.db")
	ctx := context.Background()

	defSettings := model.Settings{
		PageTitle:                  "Secure Bank",
		Currency:                   "CHF",
		Timezone:                   "Europe/Zurich",
		DefaultNoteCount:           20,
		MaxNoteCount:               500,
		AllowanceAuthor:            "system",
		BirthdayAllowanceIncrement: 0,
	}

	st, err := store.Open(ctx, dbPath, defSettings)
	if err != nil {
		t.Fatalf("Open store failed: %v", err)
	}
	defer st.Close()

	trustedPrefix, err := netip.ParsePrefix("10.0.0.0/8")
	if err != nil {
		t.Fatalf("ParsePrefix failed: %v", err)
	}

	handler := newTestHandler(st, "X-Webauth-User", []netip.Prefix{trustedPrefix})

	// The request comes from an untrusted remote address with a spoofed administrator header.
	req := httptest.NewRequest(http.MethodGet, "/admin", nil)
	req.Header.Set("X-Webauth-User", "spoofed_admin")
	req.RemoteAddr = "192.168.1.100:54321"

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin from untrusted IP status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Administrator Setup") || !strings.Contains(body, `<form action="/admin/setup"`) {
		t.Errorf("expected setup form from untrusted IP, got: %s", body)
	}
	if strings.Contains(body, "Secure Bank") {
		t.Error("setup form must not expose system settings to untrusted clients")
	}

	adminCount, err := st.CountAdmins(ctx)
	if err != nil {
		t.Fatalf("CountAdmins failed: %v", err)
	}
	if adminCount != 0 {
		t.Errorf("adminCount = %d, want 0", adminCount)
	}

	_, err = st.GetUserByUsername(ctx, "spoofed_admin")
	if !errors.Is(err, store.ErrUserNotFound) {
		t.Errorf("expected spoofed_admin not found, got err = %v", err)
	}
}

func TestConcurrentFirstRunZeroAdminRace(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "concurrent_race.db")
	ctx := context.Background()

	defSettings := model.Settings{
		PageTitle:                  "Race Bank",
		Currency:                   "CHF",
		Timezone:                   "Europe/Zurich",
		DefaultNoteCount:           20,
		MaxNoteCount:               500,
		AllowanceAuthor:            "system",
		BirthdayAllowanceIncrement: 0,
	}

	st, err := store.Open(ctx, dbPath, defSettings)
	if err != nil {
		t.Fatalf("Open store failed: %v", err)
	}
	defer st.Close()

	trustedPrefix, err := netip.ParsePrefix("127.0.0.1/32")
	if err != nil {
		t.Fatalf("ParsePrefix failed: %v", err)
	}

	handler := newTestHandler(st, "X-Webauth-User", []netip.Prefix{trustedPrefix})

	// Create token and cookie values for interactive setup forms.
	token := "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
	csrfCookie := &http.Cookie{
		Name:  auth.CSRFCookieName,
		Value: token,
	}

	const concurrency = 20
	var wg sync.WaitGroup
	startSignal := make(chan struct{})

	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startSignal

			if idx%2 == 0 {
				// Dispatch a proxy auto-bootstrap request.
				username := fmt.Sprintf("proxy_user_%d", idx)
				req := httptest.NewRequest(http.MethodGet, "/admin", nil)
				req.Header.Set("X-Webauth-User", username)
				req.RemoteAddr = "127.0.0.1:40000"
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
			} else {
				// Dispatch an interactive setup request.
				username := fmt.Sprintf("setup_user_%d", idx)
				form := url.Values{
					"username":   {username},
					"csrf_token": {token},
				}
				req := httptest.NewRequest(http.MethodPost, "/admin/setup", strings.NewReader(form.Encode()))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				req.RemoteAddr = "127.0.0.1:40000"
				req.AddCookie(csrfCookie)
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
			}
		}(i)
	}

	close(startSignal)
	wg.Wait()

	adminCount, err := st.CountAdmins(ctx)
	if err != nil {
		t.Fatalf("CountAdmins failed: %v", err)
	}
	if adminCount != 1 {
		t.Fatalf("adminCount = %d, want exactly 1", adminCount)
	}
}

func TestAdminMethodNotAllowed(t *testing.T) {
	// Zero-administrator state: non-GET/HEAD/POST returns 405 on /admin/setup and /admin/*.
	zeroAdminStore := &mockStore{}
	handler := newTestWeb(zeroAdminStore)

	disallowedMethods := []string{http.MethodPut, http.MethodDelete, http.MethodPatch}
	paths := []string{"/admin/setup", "/admin/setup/", "/admin", "/admin/", "/admin/settings"}

	for _, path := range paths {
		for _, method := range disallowedMethods {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(method, path, nil)
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusMethodNotAllowed {
				t.Errorf("zero-admin %s %s status = %d, want 405", method, path, rec.Code)
			}
		}
	}

	// Configured-administrator state: disallowed methods return 405 on /admin/setup and /admin/* routes.
	adminStore := &mockStore{
		user: model.User{ID: 1, Username: "admin", IsAdmin: true},
	}
	adminHandler := newTestWeb(adminStore)
	adminPaths := []string{"/admin/setup", "/admin", "/admin/check", "/admin/settings"}
	for _, path := range adminPaths {
		for _, method := range disallowedMethods {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(method, path, nil)
			req.Header.Set("X-Webauth-User", "admin")
			adminHandler.ServeHTTP(rec, req)
			if rec.Code != http.StatusMethodNotAllowed {
				t.Errorf("admin-exists %s %s status = %d, want 405", method, path, rec.Code)
			}
		}
	}
}

func TestHomeNoteCountBoundaries(t *testing.T) {
	// Check handleHome query parsing with mockStore.
	ms := &mockStore{
		homeData: store.HomeData{
			Settings: model.Settings{
				PageTitle:        "Boundary Bank",
				Currency:         "CHF",
				Timezone:         "Europe/Zurich",
				DefaultNoteCount: 3,
				MaxNoteCount:     10,
				AllowanceAuthor:  "system",
			},
		},
	}
	mockHandler := newTestWeb(ms)

	cases := []struct {
		query         string
		wantStoreArg  int
		wantInputAttr string
	}{
		{query: "", wantStoreArg: 0, wantInputAttr: `value="3"`},
		{query: "?note_count=0", wantStoreArg: 0, wantInputAttr: `value="3"`},
		{query: "?note_count=-5", wantStoreArg: 0, wantInputAttr: `value="3"`},
		{query: "?note_count=abc", wantStoreArg: 0, wantInputAttr: `value="3"`},
		{query: "?note_count=5", wantStoreArg: 5, wantInputAttr: `value="5"`},
		{query: "?note_count=99", wantStoreArg: 99, wantInputAttr: `value="99"`},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/"+tc.query, nil)
		mockHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /%s status = %d, want 200", tc.query, rec.Code)
		}
		if ms.recordedNoteCount != tc.wantStoreArg {
			t.Errorf("GET /%s passed noteCount=%d to store, want %d", tc.query, ms.recordedNoteCount, tc.wantStoreArg)
		}
		if !strings.Contains(rec.Body.String(), tc.wantInputAttr) {
			t.Errorf("GET /%s body missing %s", tc.query, tc.wantInputAttr)
		}
	}

	// Check end-to-end note count limits with a real SQLite store (Default=3, Max=8).
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "notecount_test.db")
	ctx := context.Background()
	st, err := store.Open(ctx, dbPath, model.Settings{
		PageTitle:        "Real Note Count Bank",
		Currency:         "CHF",
		Timezone:         "Europe/Zurich",
		DefaultNoteCount: 3,
		MaxNoteCount:     8,
		AllowanceAuthor:  "system",
	})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer st.Close()

	baseTime := time.Date(2026, time.March, 1, 10, 0, 0, 0, time.UTC)
	for i := 1; i <= 12; i++ {
		noteText := fmt.Sprintf("AuditEntry-%02d", i)
		if err := st.RecordAdjustment(ctx, "admin", noteText, nil, baseTime.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatalf("RecordAdjustment %d failed: %v", i, err)
		}
	}

	realHandler := newTestHandler(st, "X-Webauth-User", nil)
	realCases := []struct {
		name      string
		query     string
		wantCount int
	}{
		{name: "zero reverts to default 3", query: "?note_count=0", wantCount: 3},
		{name: "negative reverts to default 3", query: "?note_count=-4", wantCount: 3},
		{name: "above max 8 reverts to default 3", query: "?note_count=20", wantCount: 3},
		{name: "valid 6 returns 6", query: "?note_count=6", wantCount: 6},
	}

	for _, tc := range realCases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/"+tc.query, nil)
			realHandler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /%s status = %d, want 200", tc.query, rec.Code)
			}
			gotCount := strings.Count(rec.Body.String(), "AuditEntry-")
			if gotCount != tc.wantCount {
				t.Errorf("GET /%s rendered %d notes, want %d", tc.query, gotCount, tc.wantCount)
			}
		})
	}
}

func TestUpdatePostOverflowReturnsBadRequest(t *testing.T) {
	token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	wantMsg := "The balance adjustment overflows integer limits."

	t.Run("mock store overflow", func(t *testing.T) {
		// The mock store returns a wrapped ErrAmountOverflow.
		ms := &mockStore{
			user:      model.User{ID: 1, Username: "alice", IsAdmin: true},
			recordErr: fmt.Errorf("add balance amounts: %w", money.ErrAmountOverflow),
		}
		handler := newTestWeb(ms)

		form := url.Values{
			"csrf_token":       {token},
			"balance_adjust_1": {"10.00"},
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/update", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Host = "localhost:8080"
		req.Header.Set("X-Webauth-User", "alice")
		req.AddCookie(&http.Cookie{Name: auth.CSRFCookieName, Value: token})
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
		if strings.TrimSpace(rec.Body.String()) != wantMsg {
			t.Errorf("body = %q, want %q", strings.TrimSpace(rec.Body.String()), wantMsg)
		}
	})

	t.Run("real SQLite store overflow", func(t *testing.T) {
		// The real SQLite store rejects a balance adjustment that overflows int64.
		tempDir := t.TempDir()
		dbPath := filepath.Join(tempDir, "overflow.db")
		ctx := context.Background()

		st, err := store.Open(ctx, dbPath, model.Settings{
			PageTitle:        "Overflow Bank",
			Currency:         "CHF",
			Timezone:         "Europe/Zurich",
			DefaultNoteCount: 20,
			MaxNoteCount:     500,
			AllowanceAuthor:  "system",
		})
		if err != nil {
			t.Fatalf("Open failed: %v", err)
		}
		defer st.Close()

		if _, err := st.CreateUser(ctx, "alice", true); err != nil {
			t.Fatalf("CreateUser failed: %v", err)
		}
		now := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
		kid, err := st.CreateKid(ctx, "MaxKid", math.MaxInt64-50, 0, now, "alice", 0, 0, now)
		if err != nil {
			t.Fatalf("CreateKid failed: %v", err)
		}

		handler := newTestHandler(st, "X-Webauth-User", nil)
		field := fmt.Sprintf("balance_adjust_%d", kid.ID)
		form := url.Values{
			"csrf_token": {token},
			field:        {"1.00"},
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/update", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Host = "localhost:8080"
		req.Header.Set("X-Webauth-User", "alice")
		req.AddCookie(&http.Cookie{Name: auth.CSRFCookieName, Value: token})
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
		if strings.TrimSpace(rec.Body.String()) != wantMsg {
			t.Errorf("body = %q, want %q", strings.TrimSpace(rec.Body.String()), wantMsg)
		}

		// Check that the balance did not change after the overflow failure.
		kids, err := st.ListKids(ctx, time.UTC)
		if err != nil {
			t.Fatalf("ListKids failed: %v", err)
		}
		if len(kids) != 1 || kids[0].Balance != math.MaxInt64-50 {
			t.Errorf("kids = %+v, want unchanged balance %d", kids, math.MaxInt64-50)
		}
	})
}

func TestAdminKidsDSTSpringForward(t *testing.T) {
	havana, err := time.LoadLocation("America/Havana")
	if err != nil {
		t.Fatalf("LoadLocation America/Havana failed: %v", err)
	}

	tests := []struct {
		name           string
		lastAllowance  string
		checkNow       time.Time
		wantBalance    int64
		wantDateString string
	}{
		{
			name:           "create on March 8 spring-forward preserves day 8",
			lastAllowance:  "2026-03-08",
			checkNow:       time.Date(2026, time.March, 8, 12, 0, 0, 0, havana),
			wantBalance:    1000,
			wantDateString: "2026-03-08",
		},
		{
			name:           "create on Feb 8 does not pay early on March 7 at 23:00",
			lastAllowance:  "2026-02-08",
			checkNow:       time.Date(2026, time.March, 7, 23, 0, 0, 0, havana),
			wantBalance:    1000,
			wantDateString: "2026-02-08",
		},
		{
			name:           "create on Feb 8 pays March allowance on March 8 at 01:00",
			lastAllowance:  "2026-02-08",
			checkNow:       time.Date(2026, time.March, 8, 1, 0, 0, 0, havana),
			wantBalance:    1500,
			wantDateString: "2026-03-08",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tempDir := t.TempDir()
			dbPath := filepath.Join(tempDir, "dst_web.db")
			ctx := context.Background()

			st, err := store.Open(ctx, dbPath, model.Settings{
				PageTitle:        "Havana Bank",
				Currency:         "CUP",
				Timezone:         "America/Havana",
				DefaultNoteCount: 20,
				MaxNoteCount:     500,
				AllowanceAuthor:  "system",
			})
			if err != nil {
				t.Fatalf("Open failed: %v", err)
			}
			defer st.Close()

			if _, err := st.CreateUser(ctx, "admin", true); err != nil {
				t.Fatalf("CreateUser failed: %v", err)
			}

			currentNow := tc.checkNow
			handler := NewHandler(st, "X-Webauth-User", nil, func() time.Time {
				return currentNow
			}, log.New(&bytes.Buffer{}, "", 0), nil)

			token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
			form := url.Values{
				"csrf_token":      {token},
				"name":            {"Mateo"},
				"initial_balance": {"10.00"},
				"allowance":       {"5.00"},
				"last_allowance":  {tc.lastAllowance},
			}

			rec := postAdminForm(t, handler, "/admin/kids/create", form, token)
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("POST /admin/kids/create status = %d, want 303 (body=%s)", rec.Code, rec.Body.String())
			}

			// Trigger a scheduled allowance check via GET /.
			homeRec := httptest.NewRecorder()
			homeReq := httptest.NewRequest(http.MethodGet, "/", nil)
			handler.ServeHTTP(homeRec, homeReq)
			if homeRec.Code != http.StatusOK {
				t.Fatalf("GET / status = %d, want 200", homeRec.Code)
			}

			kids, err := st.ListKids(ctx, havana)
			if err != nil {
				t.Fatalf("ListKids failed: %v", err)
			}
			if len(kids) != 1 {
				t.Fatalf("got %d child accounts, want 1", len(kids))
			}
			if kids[0].Balance != tc.wantBalance {
				t.Errorf("Balance = %d, want %d", kids[0].Balance, tc.wantBalance)
			}
			if gotDate := kids[0].LastAllowance.In(havana).Format("2006-01-02"); gotDate != tc.wantDateString {
				t.Errorf("LastAllowance = %s, want %s", gotDate, tc.wantDateString)
			}

			// Check that GET /admin renders the preserved date.
			adminRec := httptest.NewRecorder()
			adminReq := httptest.NewRequest(http.MethodGet, "/admin", nil)
			adminReq.Header.Set("X-Webauth-User", "admin")
			handler.ServeHTTP(adminRec, adminReq)
			if adminRec.Code != http.StatusOK {
				t.Fatalf("GET /admin status = %d, want 200", adminRec.Code)
			}
			if !strings.Contains(adminRec.Body.String(), tc.wantDateString) {
				t.Errorf("GET /admin missing expected date %q", tc.wantDateString)
			}
		})
	}

	t.Run("update on March 8 spring-forward preserves day 8", func(t *testing.T) {
		tempDir := t.TempDir()
		dbPath := filepath.Join(tempDir, "dst_web_update.db")
		ctx := context.Background()

		st, err := store.Open(ctx, dbPath, model.Settings{
			PageTitle:        "Havana Bank",
			Currency:         "CUP",
			Timezone:         "America/Havana",
			DefaultNoteCount: 20,
			MaxNoteCount:     500,
			AllowanceAuthor:  "system",
		})
		if err != nil {
			t.Fatalf("Open failed: %v", err)
		}
		defer st.Close()

		if _, err := st.CreateUser(ctx, "admin", true); err != nil {
			t.Fatalf("CreateUser failed: %v", err)
		}

		now := time.Date(2026, time.March, 8, 12, 0, 0, 0, havana)
		kid, err := st.CreateKid(ctx, "Mateo", 1000, 500, model.StartOfDay(2026, time.February, 8, havana), "admin", 0, 0, now)
		if err != nil {
			t.Fatalf("CreateKid failed: %v", err)
		}

		handler := NewHandler(st, "X-Webauth-User", nil, func() time.Time { return now }, log.New(&bytes.Buffer{}, "", 0), nil)
		token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		form := url.Values{
			"csrf_token":     {token},
			"id":             {fmt.Sprintf("%d", kid.ID)},
			"name":           {"Mateo"},
			"allowance":      {"5.00"},
			"last_allowance": {"2026-03-08"},
		}
		rec := postAdminForm(t, handler, "/admin/kids/update", form, token)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("POST /admin/kids/update status = %d, want 303", rec.Code)
		}

		kids, err := st.ListKids(ctx, havana)
		if err != nil {
			t.Fatalf("ListKids failed: %v", err)
		}
		if len(kids) != 1 || kids[0].LastAllowance.In(havana).Format("2006-01-02") != "2026-03-08" {
			t.Fatalf("unexpected updated child accounts: %+v", kids)
		}
	})
}

type mockRateProvider struct {
	rates map[string]fx.Rate
	errs  map[string]error
}

func (m *mockRateProvider) Rate(ctx context.Context, from, to string) (fx.Rate, error) {
	key := strings.ToUpper(from) + "->" + strings.ToUpper(to)
	if err, ok := m.errs[key]; ok {
		return fx.Rate{}, err
	}
	if r, ok := m.rates[key]; ok {
		return r, nil
	}
	return fx.Rate{}, fx.ErrRateUnavailable
}

func (m *mockRateProvider) Rates(ctx context.Context, sources []string, to string) (map[string]fx.Rate, map[string]error) {
	rates := make(map[string]fx.Rate)
	errs := make(map[string]error)
	for _, src := range sources {
		r, err := m.Rate(ctx, src, to)
		if err != nil {
			errs[src] = err
		} else {
			rates[src] = r
		}
	}
	return rates, errs
}

func TestHomeRendersPerChildCurrencySelectorAndLivePreview(t *testing.T) {
	ms := &mockStore{
		homeData: store.HomeData{
			Settings: model.Settings{
				PageTitle:        "Money Tracker",
				Currency:         "CHF",
				SourceCurrencies: "USD,EUR",
				Timezone:         "Europe/Zurich",
				DefaultNoteCount: 20,
				MaxNoteCount:     500,
				AllowanceAuthor:  "system",
			},
			Kids: []model.Kid{
				{ID: 1, Name: "Alice", Balance: 1000},
				{ID: 2, Name: "Bob", Balance: 2000},
			},
		},
	}

	handler := newTestWeb(ms)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`name="balance_currency_1"`,
		`name="balance_currency_2"`,
		`id="conversion_preview_1"`,
		`id="conversion_preview_2"`,
		`<option value="CHF" selected>CHF</option>`,
		`<option value="USD">USD</option>`,
		`<option value="EUR">EUR</option>`,
		`fetch('/rates'`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET / body missing %q", want)
		}
	}

	// Hide currency selector when source currencies are empty.
	ms.homeData.Settings.SourceCurrencies = ""
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/", nil))
	if strings.Contains(rec2.Body.String(), "balance_currency_") {
		t.Errorf("GET / unexpectedly rendered currency selector when source currencies are empty")
	}
}

func TestRatesEndpoint(t *testing.T) {
	ms := &mockStore{
		homeData: store.HomeData{
			Settings: model.Settings{
				PageTitle:        "Money Tracker",
				Currency:         "CHF",
				SourceCurrencies: "USD,EUR,XYZ",
				Timezone:         "Europe/Zurich",
				DefaultNoteCount: 20,
				MaxNoteCount:     500,
				AllowanceAuthor:  "system",
			},
		},
	}
	provider := &mockRateProvider{
		rates: map[string]fx.Rate{
			"USD->CHF": {From: "USD", To: "CHF", Value: "0.885", Date: "2026-11-26"},
		},
		errs: map[string]error{
			"EUR->CHF": fx.ErrRateUnavailable,
			"XYZ->CHF": fx.ErrUnsupportedCurrency,
		},
	}

	handler := NewHandler(ms, "X-Webauth-User", nil, nil, log.New(&bytes.Buffer{}, "", 0), provider)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/rates", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /rates status = %d, want 200", rec.Code)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
	}

	var payload ratesResponseJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode /rates JSON failed: %v", err)
	}
	if payload.Target != "CHF" {
		t.Errorf("target = %q, want CHF", payload.Target)
	}
	if payload.Rates["USD"].Rate != "0.885" || payload.Rates["USD"].Date != "2026-11-26" {
		t.Errorf("USD rate = %+v, want 0.885 on 2026-11-26", payload.Rates["USD"])
	}
	if !strings.Contains(payload.Errors["EUR"], "unavailable") {
		t.Errorf("EUR error = %q, want unavailable message", payload.Errors["EUR"])
	}
	if !strings.Contains(payload.Errors["XYZ"], "does not support") {
		t.Errorf("XYZ error = %q, want unsupported message", payload.Errors["XYZ"])
	}
}

func TestUpdatePostCurrencyConversionAndAuditNote(t *testing.T) {
	ms := &mockStore{
		user: model.User{ID: 1, Username: "parent", IsAdmin: false},
		homeData: store.HomeData{
			Settings: model.Settings{
				PageTitle:        "Money Tracker",
				Currency:         "CHF",
				SourceCurrencies: "USD,EUR",
				Timezone:         "Europe/Zurich",
				DefaultNoteCount: 20,
				MaxNoteCount:     500,
				AllowanceAuthor:  "system",
			},
			Kids: []model.Kid{
				{ID: 1, Name: "Alice", Balance: 1000},
				{ID: 2, Name: "Bob", Balance: 2000},
				{ID: 3, Name: "Charlie", Balance: 500},
			},
		},
		kids: []model.Kid{
			{ID: 1, Name: "Alice", Balance: 1000},
			{ID: 2, Name: "Bob", Balance: 2000},
			{ID: 3, Name: "Charlie", Balance: 500},
		},
	}
	provider := &mockRateProvider{
		rates: map[string]fx.Rate{
			"USD->CHF": {From: "USD", To: "CHF", Value: "0.885", Date: "2026-11-26"},
			"EUR->CHF": {From: "EUR", To: "CHF", Value: "0.94", Date: "2026-11-26"},
		},
	}

	handler := NewHandler(ms, "X-Webauth-User", nil, func() time.Time {
		return time.Date(2026, time.November, 26, 12, 0, 0, 0, time.UTC)
	}, log.New(&bytes.Buffer{}, "", 0), provider)

	token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	// Mixed currencies: Alice in USD, Bob in CHF, Charlie empty input with EUR selected (ignored).
	form := url.Values{
		"csrf_token":         {token},
		"note":               {"Vacation gift"},
		"balance_adjust_1":   {"10.00"},
		"balance_currency_1": {"USD"},
		"balance_adjust_2":   {"-5.00"},
		"balance_currency_2": {"CHF"},
		"balance_adjust_3":   {""},
		"balance_currency_3": {"EUR"},
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/update", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Webauth-User", "parent")
	req.Host = "localhost:8080"
	req.AddCookie(&http.Cookie{Name: auth.CSRFCookieName, Value: token})
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /update status = %d, want 303 (body=%s)", rec.Code, rec.Body.String())
	}
	if ms.recordedAdjust[1] != 885 {
		t.Errorf("Alice converted adjustment = %d, want 885", ms.recordedAdjust[1])
	}
	if ms.recordedAdjust[2] != -500 {
		t.Errorf("Bob CHF adjustment = %d, want -500", ms.recordedAdjust[2])
	}
	if _, exists := ms.recordedAdjust[3]; exists {
		t.Errorf("Charlie empty adjustment should not be recorded")
	}
	wantNote := "Vacation gift\nAlice: + 10.00 USD at 0.885 = + 8.85 CHF"
	if ms.recordedNote != wantNote {
		t.Errorf("recorded note = %q, want %q", ms.recordedNote, wantNote)
	}

	// Empty user note still records conversion details for multiple converted children.
	form2 := url.Values{
		"csrf_token":         {token},
		"note":               {""},
		"balance_adjust_1":   {"-1.00"},
		"balance_currency_1": {"USD"},
		"balance_adjust_2":   {"20.00"},
		"balance_currency_2": {"EUR"},
	}
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodPost, "/update", strings.NewReader(form2.Encode()))
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req2.Header.Set("X-Webauth-User", "parent")
	req2.Host = "localhost:8080"
	req2.AddCookie(&http.Cookie{Name: auth.CSRFCookieName, Value: token})
	handler.ServeHTTP(rec2, req2)

	if rec2.Code != http.StatusSeeOther {
		t.Fatalf("POST /update multi-currency status = %d, want 303", rec2.Code)
	}
	if ms.recordedAdjust[1] != -89 {
		t.Errorf("Alice rounded -1.00 USD = %d, want -89", ms.recordedAdjust[1])
	}
	if ms.recordedAdjust[2] != 1880 {
		t.Errorf("Bob 20.00 EUR = %d, want 1880", ms.recordedAdjust[2])
	}
	wantNote2 := "Alice: - 1.00 USD at 0.885 = - 0.89 CHF\nBob: + 20.00 EUR at 0.94 = + 18.80 CHF"
	if ms.recordedNote != wantNote2 {
		t.Errorf("recorded note2 = %q, want %q", ms.recordedNote, wantNote2)
	}

	// Reject unconfigured currency and preserve selected currencies on HTML error re-render.
	badForm := url.Values{
		"csrf_token":         {token},
		"note":               {"Unconfigured"},
		"balance_adjust_1":   {"10.00"},
		"balance_currency_1": {"GBP"},
		"balance_adjust_2":   {"5.00"},
		"balance_currency_2": {"USD"},
	}
	recBad := httptest.NewRecorder()
	reqBad := httptest.NewRequest(http.MethodPost, "/update", strings.NewReader(badForm.Encode()))
	reqBad.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqBad.Header.Set("Accept", "text/html")
	reqBad.Header.Set("X-Webauth-User", "parent")
	reqBad.Host = "localhost:8080"
	reqBad.AddCookie(&http.Cookie{Name: auth.CSRFCookieName, Value: token})
	handler.ServeHTTP(recBad, reqBad)

	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("POST /update unconfigured currency status = %d, want 400", recBad.Code)
	}
	if !strings.Contains(recBad.Body.String(), "The currency GBP is not configured for conversion.") {
		t.Errorf("error body missing unconfigured currency message")
	}
	if !strings.Contains(recBad.Body.String(), `<option value="USD" selected>USD</option>`) {
		t.Errorf("error body did not preserve Bob's USD currency selection")
	}
}

func TestAdminSettingsSourceCurrencies(t *testing.T) {
	ms := &mockStore{
		user: model.User{ID: 1, Username: "admin", IsAdmin: true},
	}
	handler := newTestWeb(ms)
	token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	form := url.Values{
		"csrf_token":                   {token},
		"page_title":                   {"Money Tracker"},
		"currency":                     {"CHF"},
		"source_currencies":            {"usd, eur"},
		"timezone":                     {"Europe/Zurich"},
		"default_note_count":           {"20"},
		"max_note_count":               {"500"},
		"allowance_author":             {"system"},
		"birthday_allowance_increment": {"0.00"},
	}
	rec := postAdminForm(t, handler, "/admin/settings", form, token)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /admin/settings valid sources status = %d, want 303", rec.Code)
	}
	if ms.settings.SourceCurrencies != "USD,EUR" {
		t.Fatalf("saved SourceCurrencies = %q, want USD,EUR", ms.settings.SourceCurrencies)
	}

	// Reject invalid source currency list.
	form.Set("source_currencies", "USD,invalid")
	recBad := postAdminForm(t, handler, "/admin/settings", form, token)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("POST /admin/settings invalid source status = %d, want 400", recBad.Code)
	}

	// Reject non-ISO stored currency when source currencies exist.
	form.Set("source_currencies", "USD")
	form.Set("currency", "Fr.")
	recNonISO := postAdminForm(t, handler, "/admin/settings", form, token)
	if recNonISO.Code != http.StatusBadRequest {
		t.Fatalf("POST /admin/settings non-ISO target status = %d, want 400", recNonISO.Code)
	}
}
