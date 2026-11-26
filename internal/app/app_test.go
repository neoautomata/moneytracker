package app

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neoautomata/moneytracker/internal/config"
	"github.com/neoautomata/moneytracker/internal/model"
	"github.com/neoautomata/moneytracker/internal/store"
)

type testListenerFactory struct {
	mu       sync.Mutex
	addrChan chan string
}

func (f *testListenerFactory) Listen(ctx context.Context, cfg config.Config) (net.Listener, io.Closer, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, nil, err
	}
	f.mu.Lock()
	if f.addrChan != nil {
		f.addrChan <- ln.Addr().String()
	}
	f.mu.Unlock()
	return ln, nil, nil
}

func TestAppRunWithDepsAndGracefulShutdown(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "app_test.db")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	addrChan := make(chan string, 1)
	factory := &testListenerFactory{addrChan: addrChan}

	args := []string{
		"--db_path", dbPath,
		"--listen_mode", "tcp",
		"--add_user", "testadmin",
		"--v", "1",
	}

	var stdout, stderr bytes.Buffer
	errCh := make(chan error, 1)
	go func() {
		errCh <- runWithDeps(ctx, args, func(string) string { return "" }, &stdout, &stderr, factory, nil)
	}()

	var addr string
	select {
	case addr = <-addrChan:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for listener address")
	}

	// Send an HTTP request to check that the server serves requests.
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(fmt.Sprintf("http://%s/", addr))
	if err != nil {
		t.Fatalf("GET / error: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", resp.StatusCode)
	}

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body error: %v", err)
	}
	if !strings.Contains(string(bodyBytes), "Money Tracker") {
		t.Fatal("response does not contain Money Tracker")
	}

	// Cancel the context to stop the server.
	cancel()

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("runWithDeps returned error on server stop: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for application to stop")
	}

	logs := stderr.String()
	if !strings.Contains(logs, "The application starts moneytracker with listen mode tcp.") {
		t.Errorf("stderr missing verbose start log: %s", logs)
	}
	if !strings.Contains(logs, `The application added user account "testadmin".`) {
		t.Errorf("stderr missing add user log: %s", logs)
	}
	if !strings.Contains(logs, "The application received a stop signal. The application stops the server.") {
		t.Errorf("stderr missing verbose stop log: %s", logs)
	}
}

func TestAppRunHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	ctx := context.Background()

	err := Run(ctx, []string{"--help"}, func(string) string { return "" }, &stdout, &stderr)
	if err != nil {
		t.Fatalf("Run(--help) expected nil error, got %v", err)
	}
	if !strings.Contains(stdout.String(), "Usage: moneytracker [flags]") {
		t.Fatalf("stdout does not contain usage: %s", stdout.String())
	}
}

func TestAppRunInvalidConfig(t *testing.T) {
	var stdout, stderr bytes.Buffer
	ctx := context.Background()

	err := Run(ctx, []string{}, func(string) string { return "" }, &stdout, &stderr)
	if err == nil {
		t.Fatal("Run() without db_path expected error, got nil")
	}
	logs := stderr.String()
	if strings.Count(logs, "configuration error:") != 1 {
		t.Fatalf("stderr should print configuration error once, got: %s", logs)
	}
	if strings.Contains(logs, "The application stopped with an error:") {
		t.Fatalf("stderr unexpectedly double-printed fatal log on config error: %s", logs)
	}
}

func TestAppRunAddAdmin(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "admin_test.db")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	addrChan := make(chan string, 1)
	factory := &testListenerFactory{addrChan: addrChan}

	args := []string{
		"--db_path", dbPath,
		"--listen_mode", "tcp",
		"--add_admin", "superadmin",
	}

	var stdout, stderr bytes.Buffer
	errCh := make(chan error, 1)
	go func() {
		errCh <- runWithDeps(ctx, args, func(string) string { return "" }, &stdout, &stderr, factory, time.Now)
	}()

	select {
	case <-addrChan:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for listener address")
	}

	cancel()

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("runWithDeps error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for application to stop")
	}

	if !strings.Contains(stderr.String(), `The application configured administrator account "superadmin".`) {
		t.Errorf("stderr does not contain confirmation log: %s", stderr.String())
	}
}

func TestAppRunFirstRunAdminBootstrapAndStartupFlow(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "first_run.db")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	addrChan := make(chan string, 1)
	factory := &testListenerFactory{addrChan: addrChan}

	args := []string{
		"--db_path", dbPath,
		"--listen_mode", "tcp",
	}

	var stdout, stderr bytes.Buffer
	errCh := make(chan error, 1)
	go func() {
		errCh <- runWithDeps(ctx, args, func(string) string { return "" }, &stdout, &stderr, factory, time.Now)
	}()

	var addr string
	select {
	case addr = <-addrChan:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for listener address")
	}

	client := &http.Client{Timeout: 5 * time.Second}

	// 1. GET / on a database without administrators displays the setup notice.
	resp, err := client.Get(fmt.Sprintf("http://%s/", addr))
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(string(bodyBytes), "No administrator account exists.") {
		t.Errorf("GET / missing setup notice: %s", string(bodyBytes))
	}

	// 2. GET /admin on a database without administrators serves the setup form.
	resp, err = client.Get(fmt.Sprintf("http://%s/admin", addr))
	if err != nil {
		t.Fatalf("GET /admin failed: %v", err)
	}
	bodyBytes, _ = io.ReadAll(resp.Body)
	var csrfCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "moneytracker_csrf" {
			csrfCookie = c
			break
		}
	}
	resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /admin status = %d, want 200", resp.StatusCode)
	}
	if csrfCookie == nil {
		t.Fatal("GET /admin response missing moneytracker_csrf cookie")
	}
	bodyStr := string(bodyBytes)
	if !strings.Contains(bodyStr, "Administrator Setup") || !strings.Contains(bodyStr, `<form action="/admin/setup"`) {
		t.Errorf("unexpected setup form body: %s", bodyStr)
	}

	// 3. POST /admin/setup creates the first administrator.
	form := url.Values{
		"username":   {"initialadmin"},
		"csrf_token": {csrfCookie.Value},
	}
	setupReq, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://%s/admin/setup", addr), strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("create setup POST request failed: %v", err)
	}
	setupReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	setupReq.AddCookie(csrfCookie)

	resp, err = client.Do(setupReq)
	if err != nil {
		t.Fatalf("POST /admin/setup failed: %v", err)
	}
	bodyBytes, _ = io.ReadAll(resp.Body)
	resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /admin/setup status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(string(bodyBytes), "initialadmin") || !strings.Contains(string(bodyBytes), `<a href="/admin">Continue to Administration</a>`) {
		t.Errorf("unexpected setup confirmation body: %s", string(bodyBytes))
	}

	// 4. GET / hides the setup notice after administrator creation.
	resp, err = client.Get(fmt.Sprintf("http://%s/", addr))
	if err != nil {
		t.Fatalf("GET / after setup failed: %v", err)
	}
	bodyBytes, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(bodyBytes), "No administrator account exists.") {
		t.Errorf("GET / still displays setup notice after administrator creation: %s", string(bodyBytes))
	}

	// 5. GET /admin with an authenticated administrator serves the dashboard.
	adminReq, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://%s/admin", addr), nil)
	if err != nil {
		t.Fatalf("create administrator GET request failed: %v", err)
	}
	adminReq.Header.Set("X-Webauth-User", "initialadmin")
	resp, err = client.Do(adminReq)
	if err != nil {
		t.Fatalf("GET /admin as administrator failed: %v", err)
	}
	bodyBytes, _ = io.ReadAll(resp.Body)
	resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /admin as administrator status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(string(bodyBytes), "Administration") || !strings.Contains(string(bodyBytes), "System Settings") {
		t.Errorf("administrator dashboard missing expected content: %s", string(bodyBytes))
	}

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("runWithDeps returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for application to stop")
	}
}

type failingAcceptListener struct {
	err error
}

func (l failingAcceptListener) Accept() (net.Conn, error) {
	return nil, l.err
}

func (l failingAcceptListener) Close() error {
	return nil
}

func (l failingAcceptListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8080}
}

type failingListenerFactory struct {
	ln net.Listener
}

func (f failingListenerFactory) Listen(ctx context.Context, cfg config.Config) (net.Listener, io.Closer, error) {
	return f.ln, nil, nil
}

func TestDefaultListenerFactoryFailures(t *testing.T) {
	factory := defaultListenerFactory{}
	ctx := context.Background()

	// An invalid TCP listen address returns a TCP listener error.
	_, _, err := factory.Listen(ctx, config.Config{
		ListenMode: "tcp",
		ListenAddr: "invalid:port:address",
	})
	if err == nil || !strings.Contains(err.Error(), "the tcp listener failed") {
		t.Fatalf("expected tcp listener failure, got %v", err)
	}

	// A regular file as TailscaleDir returns a tsnet listener error immediately.
	notDir := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(notDir, []byte("x"), 0600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	_, _, err = factory.Listen(ctx, config.Config{
		ListenMode:        "tsnet",
		ListenAddr:        ":80",
		TailscaleDir:      notDir,
		TailscaleHostname: "mt",
	})
	if err == nil || !strings.Contains(err.Error(), "the tsnet listener failed") {
		t.Fatalf("expected tsnet listener failure, got %v", err)
	}
}

func TestAppRunServerErrorPropagation(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "server_err.db")

	acceptErr := errors.New("accept boom")
	factory := failingListenerFactory{ln: failingAcceptListener{err: acceptErr}}

	var stdout, stderr bytes.Buffer
	err := runWithDeps(context.Background(), []string{"--db_path", dbPath}, func(string) string { return "" }, &stdout, &stderr, factory, time.Now)
	if err == nil {
		t.Fatal("expected server failure error, got nil")
	}
	if !strings.Contains(err.Error(), "the server failed") || !errors.Is(err, acceptErr) {
		t.Fatalf("unexpected error: %v", err)
	}
	logs := stderr.String()
	if !strings.Contains(logs, "The application stopped with an error:") || !strings.Contains(logs, err.Error()) {
		t.Fatalf("stderr does not contain server error: %s", logs)
	}
}

func TestAppRunAddUserErrorLogging(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "dup_user.db")

	ctx := context.Background()
	st, err := store.Open(ctx, dbPath, model.Settings{
		PageTitle:        "Money Tracker",
		Currency:         "CHF",
		Timezone:         "Europe/Zurich",
		DefaultNoteCount: 20,
		MaxNoteCount:     500,
		AllowanceAuthor:  "system",
	})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	if _, err := st.CreateUser(ctx, "existinguser", false); err != nil {
		st.Close()
		t.Fatalf("CreateUser failed: %v", err)
	}
	st.Close()

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	addrChan := make(chan string, 1)
	factory := &testListenerFactory{addrChan: addrChan}

	var stdout, stderr bytes.Buffer
	errCh := make(chan error, 1)
	go func() {
		errCh <- runWithDeps(runCtx, []string{"--db_path", dbPath, "--add_user", "existinguser"}, func(string) string { return "" }, &stdout, &stderr, factory, time.Now)
	}()

	select {
	case <-addrChan:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for listener address")
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("runWithDeps returned error: %v", err)
	}

	if !strings.Contains(stderr.String(), `The application failed to add user account "existinguser"`) {
		t.Errorf("stderr missing duplicate add_user error log: %s", stderr.String())
	}
}

func TestAppRunInjectedClockAllowanceProcessing(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "clock_allowance.db")
	ctx := context.Background()

	loc, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatalf("LoadLocation failed: %v", err)
	}

	st, err := store.Open(ctx, dbPath, model.Settings{
		PageTitle:        "Clock Bank",
		Currency:         "CHF",
		Timezone:         "Europe/Zurich",
		DefaultNoteCount: 20,
		MaxNoteCount:     500,
		AllowanceAuthor:  "system",
	})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	jan1 := time.Date(2026, time.January, 1, 0, 0, 0, 0, loc)
	if _, err := st.CreateKid(ctx, "Alice", 1000, 500, jan1, "admin", 0, 0, jan1); err != nil {
		st.Close()
		t.Fatalf("CreateKid failed: %v", err)
	}
	st.Close()

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	addrChan := make(chan string, 1)
	factory := &testListenerFactory{addrChan: addrChan}

	injectedNow := func() time.Time {
		return time.Date(2026, time.March, 15, 12, 0, 0, 0, loc)
	}

	var stdout, stderr bytes.Buffer
	errCh := make(chan error, 1)
	go func() {
		errCh <- runWithDeps(runCtx, []string{"--db_path", dbPath}, func(string) string { return "" }, &stdout, &stderr, factory, injectedNow)
	}()

	var addr string
	select {
	case addr = <-addrChan:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for listener address")
	}

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(fmt.Sprintf("http://%s/", addr))
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	body := string(bodyBytes)
	if !strings.Contains(body, "20.00 CHF") {
		t.Errorf("expected Alice balance updated to 20.00 CHF by injected clock, got:\n%s", body)
	}
	if !strings.Contains(body, "February monthly allowance") || !strings.Contains(body, "March monthly allowance") {
		t.Errorf("expected February and March allowance notes, got:\n%s", body)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("runWithDeps returned error: %v", err)
	}
}

type listenErrorFactory struct {
	err error
}

func (f listenErrorFactory) Listen(ctx context.Context, cfg config.Config) (net.Listener, io.Closer, error) {
	return nil, nil, f.err
}

func TestAppRunListenFailureCancelsTicker(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "listen_err.db")

	listenErr := errors.New("listen failed")
	factory := listenErrorFactory{err: listenErr}

	var stdout, stderr bytes.Buffer
	errCh := make(chan error, 1)
	go func() {
		errCh <- runWithDeps(context.Background(), []string{"--db_path", dbPath}, func(string) string { return "" }, &stdout, &stderr, factory, time.Now)
	}()

	select {
	case err := <-errCh:
		if !errors.Is(err, listenErr) || !strings.Contains(err.Error(), "the server failed to create a listener") {
			t.Fatalf("expected listener failure error, got %v", err)
		}
		logs := stderr.String()
		if !strings.Contains(logs, "The application stopped with an error:") || !strings.Contains(logs, err.Error()) {
			t.Fatalf("stderr does not contain listener error: %s", logs)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("runWithDeps blocked instead of stopping background ticker on Listen error")
	}
}

func TestAppRunStoreOpenFailure(t *testing.T) {
	tempDir := t.TempDir()
	notADir := filepath.Join(tempDir, "regular_file")
	if err := os.WriteFile(notADir, []byte("data"), 0600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	badDBPath := filepath.Join(notADir, "tracker.db")

	var stdout, stderr bytes.Buffer
	err := runWithDeps(context.Background(), []string{"--db_path", badDBPath}, func(string) string { return "" }, &stdout, &stderr, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "the application failed to open the store") {
		t.Fatalf("expected store open error, got %v", err)
	}
	logs := stderr.String()
	if !strings.Contains(logs, "The application stopped with an error:") || !strings.Contains(logs, err.Error()) {
		t.Fatalf("stderr does not contain store open error: %s", logs)
	}
}

func TestAppRunSettingsLoadFailure(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "bad_settings.db")
	ctx := context.Background()

	st, err := store.Open(ctx, dbPath, model.Settings{
		PageTitle:        "Money Tracker",
		Currency:         "CHF",
		Timezone:         "Europe/Zurich",
		DefaultNoteCount: 20,
		MaxNoteCount:     500,
		AllowanceAuthor:  "system",
	})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	st.Close()

	// Corrupt a numeric setting in SQLite to force st.Settings to fail on start.
	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("sql.Open failed: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, `UPDATE settings SET value = 'invalid' WHERE key = 'birthday_allowance_increment';`); err != nil {
		rawDB.Close()
		t.Fatalf("corrupt setting failed: %v", err)
	}
	rawDB.Close()

	var stdout, stderr bytes.Buffer
	err = runWithDeps(ctx, []string{"--db_path", dbPath}, func(string) string { return "" }, &stdout, &stderr, listenErrorFactory{err: errors.New("unused")}, time.Now)
	if err == nil || !strings.Contains(err.Error(), "the application failed to load database settings") {
		t.Fatalf("expected settings error, got %v", err)
	}
	logs := stderr.String()
	if !strings.Contains(logs, "The application stopped with an error:") || !strings.Contains(logs, err.Error()) {
		t.Fatalf("stderr does not contain settings error: %s", logs)
	}
}

func TestAppRunEndToEndCurrencyConversion(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "fx_e2e.db")
	ctx := context.Background()

	loc, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatalf("LoadLocation failed: %v", err)
	}
	now := time.Date(2026, time.November, 26, 12, 0, 0, 0, loc)

	// Start a mock Frankfurter server.
	fxServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("base") == "USD" && r.URL.Query().Get("symbols") == "CHF" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"amount":1.0,"base":"USD","date":"2026-11-26","rates":{"CHF":0.8850}}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer fxServer.Close()

	// Pre-seed user and child account.
	st, err := store.Open(ctx, dbPath, model.Settings{
		PageTitle:        "FX Bank",
		Currency:         "CHF",
		SourceCurrencies: "USD",
		Timezone:         "Europe/Zurich",
		DefaultNoteCount: 20,
		MaxNoteCount:     500,
		AllowanceAuthor:  "system",
	})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	if _, err := st.CreateUser(ctx, "parent", true); err != nil {
		st.Close()
		t.Fatalf("CreateUser failed: %v", err)
	}
	kid, err := st.CreateKid(ctx, "Alice", 1000, 0, now, "parent", 0, 0, now)
	if err != nil {
		st.Close()
		t.Fatalf("CreateKid failed: %v", err)
	}
	st.Close()

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	addrChan := make(chan string, 1)
	factory := &testListenerFactory{addrChan: addrChan}

	var stdout, stderr bytes.Buffer
	errCh := make(chan error, 1)
	go func() {
		errCh <- runWithDeps(runCtx, []string{
			"--db_path", dbPath,
			"--fx_api_url", fxServer.URL,
			"--fx_cache_ttl", "1h",
		}, func(string) string { return "" }, &stdout, &stderr, factory, func() time.Time { return now })
	}()

	var addr string
	select {
	case addr = <-addrChan:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for listener address")
	}

	client := &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 1. Fetch GET / to get a CSRF cookie and verify the currency selector renders.
	homeResp, err := client.Get(fmt.Sprintf("http://%s/", addr))
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	homeBody, _ := io.ReadAll(homeResp.Body)
	var csrfCookie *http.Cookie
	for _, c := range homeResp.Cookies() {
		if c.Name == "moneytracker_csrf" {
			csrfCookie = c
			break
		}
	}
	homeResp.Body.Close()
	if csrfCookie == nil {
		t.Fatal("missing CSRF cookie on GET /")
	}
	if !strings.Contains(string(homeBody), `name="balance_currency_1"`) {
		t.Errorf("GET / missing currency selector")
	}

	// 2. Fetch GET /rates and verify the live rate JSON.
	ratesResp, err := client.Get(fmt.Sprintf("http://%s/rates", addr))
	if err != nil {
		t.Fatalf("GET /rates failed: %v", err)
	}
	ratesBody, _ := io.ReadAll(ratesResp.Body)
	ratesResp.Body.Close()
	if ratesResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /rates status = %d, want 200", ratesResp.StatusCode)
	}
	if !strings.Contains(string(ratesBody), `"USD":{"rate":"0.885","date":"2026-11-26"}`) {
		t.Fatalf("unexpected /rates body: %s", string(ratesBody))
	}

	// 3. Submit POST /update in USD and verify the converted CHF balance and audit note.
	form := url.Values{
		"csrf_token":                             {csrfCookie.Value},
		"note":                                   {"Book purchase"},
		fmt.Sprintf("balance_adjust_%d", kid.ID): {"-10.00"},
		fmt.Sprintf("balance_currency_%d", kid.ID): {"USD"},
	}
	postReq, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://%s/update", addr), strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("create POST request failed: %v", err)
	}
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postReq.Header.Set("X-Webauth-User", "parent")
	postReq.AddCookie(csrfCookie)

	postResp, err := client.Do(postReq)
	if err != nil {
		t.Fatalf("POST /update failed: %v", err)
	}
	postResp.Body.Close()
	if postResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /update status = %d, want 303", postResp.StatusCode)
	}

	// 4. Reload GET / and verify updated CHF balance (10.00 - 8.85 = 1.15 CHF) and conversion note.
	afterResp, err := client.Get(fmt.Sprintf("http://%s/", addr))
	if err != nil {
		t.Fatalf("GET / after update failed: %v", err)
	}
	afterBodyBytes, _ := io.ReadAll(afterResp.Body)
	afterResp.Body.Close()
	afterBody := string(afterBodyBytes)
	if !strings.Contains(afterBody, "1.15 CHF") {
		t.Errorf("expected updated balance 1.15 CHF, got:\n%s", afterBody)
	}
	if !strings.Contains(afterBody, "Alice: - 10.00 USD at 0.885 = - 8.85 CHF") {
		t.Errorf("expected conversion audit note, got:\n%s", afterBody)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("runWithDeps returned error: %v", err)
	}
}
