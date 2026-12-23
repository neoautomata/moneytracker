package app

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/tailcfg"

	"github.com/neoautomata/moneytracker/internal/config"
	"github.com/neoautomata/moneytracker/internal/model"
	"github.com/neoautomata/moneytracker/internal/store"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func emptyLookupEnv(string) (string, bool) {
	return "", false
}

func closeBody(t *testing.T, body io.Closer) {
	t.Helper()
	if err := body.Close(); err != nil {
		t.Errorf("close response body: %v", err)
	}
}

func closeResource(t *testing.T, c io.Closer, name string) {
	t.Helper()
	if err := c.Close(); err != nil {
		t.Errorf("close %s: %v", name, err)
	}
}

func defaultTestSettings() model.Settings {
	return model.Settings{
		PageTitle:        "Money Tracker",
		Currency:         "CHF",
		Timezone:         "Europe/Zurich",
		DefaultNoteCount: 20,
		MaxNoteCount:     500,
		AllowanceAuthor:  "system",
	}
}

type testListenerFactory struct {
	mu          sync.Mutex
	addrChan    chan string
	capturedCfg config.Config
	closer      io.Closer
	peerAuth    peerAuthFunc
	whoIs       whoIsClient
}

func (f *testListenerFactory) Listen(ctx context.Context, cfg config.Config, logger *log.Logger) (listenerBundle, error) {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return listenerBundle{}, err
	}
	f.mu.Lock()
	f.capturedCfg = cfg
	addrChan := f.addrChan
	closer := f.closer
	peerAuth := f.peerAuth
	whoIs := f.whoIs
	f.mu.Unlock()
	if peerAuth == nil && whoIs != nil {
		peerAuth = makeWhoIsPeerAuth(whoIs, cfg.TrustedProxyTags, cfg.Verbose, logger)
	}
	if addrChan != nil {
		addrChan <- ln.Addr().String()
	}
	return listenerBundle{
		listener: ln,
		closer:   closer,
		peerAuth: peerAuth,
	}, nil
}

func (f *testListenerFactory) config() config.Config {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.capturedCfg
}

type trackingCloser struct {
	closeCalls atomic.Int32
	err        error
}

func (c *trackingCloser) Close() error {
	c.closeCalls.Add(1)
	return c.err
}

type failingAcceptListener struct {
	err        error
	closeCalls *atomic.Int32
}

func (l failingAcceptListener) Accept() (net.Conn, error) {
	return nil, l.err
}

func (l failingAcceptListener) Close() error {
	if l.closeCalls != nil {
		l.closeCalls.Add(1)
	}
	return nil
}

func (l failingAcceptListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8080}
}

type staticListenerFactory struct {
	bundle listenerBundle
	err    error
}

func (f staticListenerFactory) Listen(ctx context.Context, cfg config.Config, logger *log.Logger) (listenerBundle, error) {
	if f.err != nil {
		return listenerBundle{}, f.err
	}
	return f.bundle, nil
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

	var stdout, stderr syncBuffer
	errCh := make(chan error, 1)
	go func() {
		errCh <- runWithDeps(ctx, args, emptyLookupEnv, &stdout, &stderr, factory, nil, 0)
	}()

	var addr string
	select {
	case addr = <-addrChan:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for listener address")
	}

	if gotAddr := factory.config().ListenAddr; gotAddr != "127.0.0.1:8080" {
		t.Errorf("default TCP ListenAddr = %q, want 127.0.0.1:8080", gotAddr)
	}

	// Send an HTTP request to check that the server serves requests.
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(fmt.Sprintf("http://%s/", addr))
	if err != nil {
		t.Fatalf("GET / error: %v", err)
	}
	bodyBytes, err := io.ReadAll(resp.Body)
	closeBody(t, resp.Body)
	if err != nil {
		t.Fatalf("read body error: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", resp.StatusCode)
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
		t.Fatal("timed out waiting for server to stop")
	}

	logs := stderr.String()
	if !strings.Contains(logs, "The server starts moneytracker with listen mode tcp.") {
		t.Errorf("stderr missing verbose start log: %s", logs)
	}
	if !strings.Contains(logs, "Warning: The server ignores proxy authentication headers in tcp mode until you set --trusted_proxies.") {
		t.Errorf("stderr missing empty trusted_proxies warning: %s", logs)
	}
	if !strings.Contains(logs, `The server added user account "testadmin".`) {
		t.Errorf("stderr missing add user log: %s", logs)
	}
	if !strings.Contains(logs, "The server received a stop signal. The server stops now.") {
		t.Errorf("stderr missing verbose stop log: %s", logs)
	}
}

func TestAppRunHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	ctx := context.Background()

	err := Run(ctx, []string{"--help"}, emptyLookupEnv, &stdout, &stderr)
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

	err := Run(ctx, []string{}, emptyLookupEnv, &stdout, &stderr)
	if err == nil {
		t.Fatal("Run() without db_path expected error, got nil")
	}
	logs := stderr.String()
	if strings.Count(logs, "The server detected a configuration error:") != 1 {
		t.Fatalf("stderr should print configuration error once, got: %s", logs)
	}
	if strings.Contains(logs, "The server stopped with an error:") {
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

	var stdout, stderr syncBuffer
	errCh := make(chan error, 1)
	go func() {
		errCh <- runWithDeps(ctx, args, emptyLookupEnv, &stdout, &stderr, factory, time.Now, time.Hour)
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
		t.Fatal("timed out waiting for server to stop")
	}

	if !strings.Contains(stderr.String(), `The server configured administrator account "superadmin".`) {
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
		"--trusted_proxies", "127.0.0.1/32",
	}

	var stdout, stderr syncBuffer
	errCh := make(chan error, 1)
	go func() {
		errCh <- runWithDeps(ctx, args, emptyLookupEnv, &stdout, &stderr, factory, time.Now, time.Hour)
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
	bodyBytes, err := io.ReadAll(resp.Body)
	closeBody(t, resp.Body)
	if err != nil {
		t.Fatalf("read GET / body failed: %v", err)
	}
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
	bodyBytes, err = io.ReadAll(resp.Body)
	var csrfCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "moneytracker_csrf" {
			csrfCookie = c
			break
		}
	}
	closeBody(t, resp.Body)
	if err != nil {
		t.Fatalf("read GET /admin body failed: %v", err)
	}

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

	// 3. POST /admin/setup creates the first administrator and redirects to home.
	noRedirectClient := &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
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

	resp, err = noRedirectClient.Do(setupReq)
	if err != nil {
		t.Fatalf("POST /admin/setup failed: %v", err)
	}
	var statusCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "moneytracker_status" {
			statusCookie = c
			break
		}
	}
	closeBody(t, resp.Body)

	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /admin/setup status = %d, want 303", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/" {
		t.Errorf("POST /admin/setup Location = %q, want /", loc)
	}
	if statusCookie == nil || statusCookie.Value != "admin_created" {
		t.Errorf("POST /admin/setup status cookie = %v, want admin_created", statusCookie)
	}

	// 4. GET / hides the setup notice after administrator creation.
	resp, err = client.Get(fmt.Sprintf("http://%s/", addr))
	if err != nil {
		t.Fatalf("GET / after setup failed: %v", err)
	}
	bodyBytes, err = io.ReadAll(resp.Body)
	closeBody(t, resp.Body)
	if err != nil {
		t.Fatalf("read GET / after setup body failed: %v", err)
	}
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
	bodyBytes, err = io.ReadAll(resp.Body)
	closeBody(t, resp.Body)
	if err != nil {
		t.Fatalf("read GET /admin dashboard body failed: %v", err)
	}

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
		t.Fatal("timed out waiting for server to stop")
	}

	if strings.Contains(stderr.String(), "ignores proxy authentication headers") {
		t.Errorf("unexpected empty trusted_proxies warning when --trusted_proxies is set: %s", stderr.String())
	}
}

func TestDefaultListenerFactory(t *testing.T) {
	factory := defaultListenerFactory{}
	logger := log.New(io.Discard, "", 0)

	// Canceled context fails before opening any listener.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := factory.Listen(canceledCtx, config.Config{ListenMode: "tcp", ListenAddr: "127.0.0.1:0"}, logger); err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled context error, got %v", err)
	}

	// Valid TCP listen address succeeds.
	bundle, err := factory.Listen(context.Background(), config.Config{
		ListenMode: "tcp",
		ListenAddr: "127.0.0.1:0",
	}, nil)
	if err != nil {
		t.Fatalf("expected tcp listen to succeed, got %v", err)
	}
	if bundle.listener == nil {
		t.Fatal("expected non-nil tcp listener")
	}
	closeResource(t, bundle.listener, "tcp listener")

	// An invalid TCP listen address returns a TCP listener error.
	if _, err := factory.Listen(context.Background(), config.Config{
		ListenMode: "tcp",
		ListenAddr: "invalid:port:address",
	}, logger); err == nil || !strings.Contains(err.Error(), "the tcp listener failed") {
		t.Fatalf("expected tcp listener failure, got %v", err)
	}

	// A regular file as TailscaleDir returns a tsnet listener error immediately.
	notDir := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(notDir, []byte("x"), 0600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	if _, err := factory.Listen(context.Background(), config.Config{
		ListenMode:        "tsnet",
		ListenAddr:        ":80",
		TailscaleDir:      notDir,
		TailscaleHostname: "mt",
		Verbose:           2,
	}, logger); err == nil || !strings.Contains(err.Error(), "the tsnet listener failed") {
		t.Fatalf("expected tsnet listener failure, got %v", err)
	}
}

func TestAppRunServerErrorPropagationAndCleanup(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "server_err.db")

	acceptErr := errors.New("accept boom")
	var lnCloseCalls atomic.Int32
	closer := &trackingCloser{}
	factory := staticListenerFactory{
		bundle: listenerBundle{
			listener: failingAcceptListener{err: acceptErr, closeCalls: &lnCloseCalls},
			closer:   closer,
		},
	}

	var stdout, stderr bytes.Buffer
	err := runWithDeps(context.Background(), []string{"--db_path", dbPath}, emptyLookupEnv, &stdout, &stderr, factory, time.Now, time.Hour)
	if err == nil {
		t.Fatal("expected server failure error, got nil")
	}
	if !strings.Contains(err.Error(), "the server failed") || !errors.Is(err, acceptErr) {
		t.Fatalf("unexpected error: %v", err)
	}
	if lnCloseCalls.Load() < 1 {
		t.Errorf("expected listener Close to be called on serve error, got %d", lnCloseCalls.Load())
	}
	if closer.closeCalls.Load() != 1 {
		t.Errorf("expected closer.Close() called once on serve error, got %d", closer.closeCalls.Load())
	}
	logs := stderr.String()
	if !strings.Contains(logs, "The server stopped with an error:") || !strings.Contains(logs, err.Error()) {
		t.Fatalf("stderr does not contain server error: %s", logs)
	}
}

func TestAppRunAddUserDuplicateSkipsCleanly(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "dup_user.db")

	ctx := context.Background()
	st, err := store.Open(ctx, dbPath, defaultTestSettings())
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	if _, err := st.CreateUser(ctx, "existinguser", false); err != nil {
		closeResource(t, st, "store")
		t.Fatalf("CreateUser failed: %v", err)
	}
	closeResource(t, st, "store")

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	addrChan := make(chan string, 1)
	factory := &testListenerFactory{addrChan: addrChan}

	var stdout, stderr syncBuffer
	errCh := make(chan error, 1)
	go func() {
		errCh <- runWithDeps(runCtx, []string{"--db_path", dbPath, "--add_user", "existinguser"}, emptyLookupEnv, &stdout, &stderr, factory, time.Now, time.Hour)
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

	if !strings.Contains(stderr.String(), `The server skipped user account "existinguser" because it already exists.`) {
		t.Errorf("stderr missing duplicate add_user informational log: %s", stderr.String())
	}
}

func TestAppRunFailClosedStartupErrors(t *testing.T) {
	t.Run("add_admin_db_failure", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "fail_admin.db")
		ctx := context.Background()

		st, err := store.Open(ctx, dbPath, defaultTestSettings())
		if err != nil {
			t.Fatalf("Open failed: %v", err)
		}
		closeResource(t, st, "store")

		rawDB, err := sql.Open("sqlite3", dbPath)
		if err != nil {
			t.Fatalf("sql.Open failed: %v", err)
		}
		if _, err := rawDB.ExecContext(ctx, `CREATE TRIGGER block_user_insert BEFORE INSERT ON users BEGIN SELECT RAISE(ABORT, 'injected admin insert error'); END;`); err != nil {
			closeResource(t, rawDB, "rawDB")
			t.Fatalf("create trigger failed: %v", err)
		}
		closeResource(t, rawDB, "rawDB")

		var stdout, stderr bytes.Buffer
		err = runWithDeps(ctx, []string{"--db_path", dbPath, "--add_admin", "superadmin"}, emptyLookupEnv, &stdout, &stderr, staticListenerFactory{err: errors.New("unused")}, time.Now, time.Hour)
		if err == nil || !strings.Contains(err.Error(), `the server failed to configure administrator account "superadmin"`) {
			t.Fatalf("expected fail-closed add_admin error, got %v", err)
		}
	})

	t.Run("add_user_non_duplicate_db_failure", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "fail_user.db")
		ctx := context.Background()

		st, err := store.Open(ctx, dbPath, defaultTestSettings())
		if err != nil {
			t.Fatalf("Open failed: %v", err)
		}
		closeResource(t, st, "store")

		rawDB, err := sql.Open("sqlite3", dbPath)
		if err != nil {
			t.Fatalf("sql.Open failed: %v", err)
		}
		if _, err := rawDB.ExecContext(ctx, `CREATE TRIGGER block_user_insert BEFORE INSERT ON users BEGIN SELECT RAISE(ABORT, 'injected user insert error'); END;`); err != nil {
			closeResource(t, rawDB, "rawDB")
			t.Fatalf("create trigger failed: %v", err)
		}
		closeResource(t, rawDB, "rawDB")

		var stdout, stderr bytes.Buffer
		err = runWithDeps(ctx, []string{"--db_path", dbPath, "--add_user", "newuser"}, emptyLookupEnv, &stdout, &stderr, staticListenerFactory{err: errors.New("unused")}, time.Now, time.Hour)
		if err == nil || !strings.Contains(err.Error(), `the server failed to add user account "newuser"`) {
			t.Fatalf("expected fail-closed add_user error, got %v", err)
		}
	})

	t.Run("initial_allowance_db_failure", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "fail_allowance.db")
		ctx := context.Background()

		loc, err := time.LoadLocation("Europe/Zurich")
		if err != nil {
			t.Fatalf("LoadLocation failed: %v", err)
		}
		jan1 := time.Date(2026, time.January, 1, 0, 0, 0, 0, loc)
		feb15 := time.Date(2026, time.February, 15, 12, 0, 0, 0, loc)

		st, err := store.Open(ctx, dbPath, defaultTestSettings())
		if err != nil {
			t.Fatalf("Open failed: %v", err)
		}
		if _, err := st.CreateKid(ctx, "Alice", 1000, 500, jan1, "admin", 0, 0, jan1); err != nil {
			closeResource(t, st, "store")
			t.Fatalf("CreateKid failed: %v", err)
		}
		closeResource(t, st, "store")

		rawDB, err := sql.Open("sqlite3", dbPath)
		if err != nil {
			t.Fatalf("sql.Open failed: %v", err)
		}
		if _, err := rawDB.ExecContext(ctx, `CREATE TRIGGER block_kid_update BEFORE UPDATE ON kids BEGIN SELECT RAISE(ABORT, 'injected allowance update error'); END;`); err != nil {
			closeResource(t, rawDB, "rawDB")
			t.Fatalf("create trigger failed: %v", err)
		}
		closeResource(t, rawDB, "rawDB")

		var stdout, stderr bytes.Buffer
		err = runWithDeps(ctx, []string{"--db_path", dbPath}, emptyLookupEnv, &stdout, &stderr, staticListenerFactory{err: errors.New("unused")}, func() time.Time { return feb15 }, time.Hour)
		if err == nil || !strings.Contains(err.Error(), "the server failed the initial allowance check") {
			t.Fatalf("expected fail-closed initial allowance error, got %v", err)
		}
	})
}

func TestAppRunInjectedClockAllowanceProcessing(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "clock_allowance.db")
	ctx := context.Background()

	loc, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatalf("LoadLocation failed: %v", err)
	}

	settings := defaultTestSettings()
	settings.PageTitle = "Clock Bank"
	st, err := store.Open(ctx, dbPath, settings)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	jan1 := time.Date(2026, time.January, 1, 0, 0, 0, 0, loc)
	if _, err := st.CreateKid(ctx, "Alice", 1000, 500, jan1, "admin", 0, 0, jan1); err != nil {
		closeResource(t, st, "store")
		t.Fatalf("CreateKid failed: %v", err)
	}
	closeResource(t, st, "store")

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	addrChan := make(chan string, 1)
	factory := &testListenerFactory{addrChan: addrChan}

	injectedNow := func() time.Time {
		return time.Date(2026, time.March, 15, 12, 0, 0, 0, loc)
	}

	var stdout, stderr syncBuffer
	errCh := make(chan error, 1)
	go func() {
		errCh <- runWithDeps(runCtx, []string{"--db_path", dbPath}, emptyLookupEnv, &stdout, &stderr, factory, injectedNow, time.Hour)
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
	bodyBytes, err := io.ReadAll(resp.Body)
	closeBody(t, resp.Body)
	if err != nil {
		t.Fatalf("read GET / body failed: %v", err)
	}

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

func TestAppRunBackgroundAllowanceTicker(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "ticker_allowance.db")
	ctx := context.Background()

	loc, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatalf("LoadLocation failed: %v", err)
	}

	jan1 := time.Date(2026, time.January, 1, 0, 0, 0, 0, loc)
	jan15 := time.Date(2026, time.January, 15, 12, 0, 0, 0, loc)
	feb15 := time.Date(2026, time.February, 15, 12, 0, 0, 0, loc)

	st, err := store.Open(ctx, dbPath, defaultTestSettings())
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	if _, err := st.CreateKid(ctx, "Alice", 1000, 500, jan1, "admin", 0, 0, jan1); err != nil {
		closeResource(t, st, "store")
		t.Fatalf("CreateKid failed: %v", err)
	}
	closeResource(t, st, "store")

	var clockMu sync.Mutex
	currentNow := jan15
	febTicks := 0
	injectedNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		if currentNow.Equal(feb15) {
			febTicks++
		}
		return currentNow
	}

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	addrChan := make(chan string, 1)
	factory := &testListenerFactory{addrChan: addrChan}

	var stdout, stderr syncBuffer
	errCh := make(chan error, 1)
	go func() {
		errCh <- runWithDeps(runCtx, []string{"--db_path", dbPath, "--v", "2"}, emptyLookupEnv, &stdout, &stderr, factory, injectedNow, 25*time.Millisecond)
	}()

	select {
	case <-addrChan:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for listener address")
	}

	// Advance the clock after initial startup so only the background ticker can apply February allowance.
	clockMu.Lock()
	currentNow = feb15
	clockMu.Unlock()

	deadline := time.Now().Add(5 * time.Second)
	for {
		clockMu.Lock()
		seenFebTicks := febTicks
		clockMu.Unlock()
		// Wait for at least two ticks at feb15 so the first feb15 ApplyAllowance transaction has committed.
		if seenFebTicks >= 2 && strings.Contains(stderr.String(), "The server completed the periodic allowance check.") {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("timed out waiting for background ticker; febTicks=%d stderr=%s", seenFebTicks, stderr.String())
		}
		time.Sleep(15 * time.Millisecond)
	}

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("runWithDeps returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for server to stop")
	}

	// Inspect the database directly without any HTTP request to prove the ticker applied the allowance.
	verifyStore, err := store.Open(ctx, dbPath, defaultTestSettings())
	if err != nil {
		t.Fatalf("reopen store failed: %v", err)
	}
	defer closeResource(t, verifyStore, "verifyStore")

	kids, err := verifyStore.ListKids(ctx, loc)
	if err != nil {
		t.Fatalf("ListKids failed: %v", err)
	}
	if len(kids) != 1 {
		t.Fatalf("expected 1 kid, got %d", len(kids))
	}
	if kids[0].Balance != 1500 {
		t.Fatalf("Alice balance = %d, want 1500 after background ticker", kids[0].Balance)
	}
}

func TestAppRunListenFailureDoesNotBlock(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "listen_err.db")

	listenErr := errors.New("listen failed")
	factory := staticListenerFactory{err: listenErr}

	var stdout, stderr bytes.Buffer
	errCh := make(chan error, 1)
	go func() {
		errCh <- runWithDeps(context.Background(), []string{"--db_path", dbPath}, emptyLookupEnv, &stdout, &stderr, factory, time.Now, time.Hour)
	}()

	select {
	case err := <-errCh:
		if !errors.Is(err, listenErr) || !strings.Contains(err.Error(), "the server failed to create a listener") {
			t.Fatalf("expected listener failure error, got %v", err)
		}
		logs := stderr.String()
		if !strings.Contains(logs, "The server stopped with an error:") || !strings.Contains(logs, err.Error()) {
			t.Fatalf("stderr does not contain listener error: %s", logs)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("runWithDeps blocked on Listen error")
	}
}

func TestAppRunCloserAndCloseErrors(t *testing.T) {
	t.Run("closer_called_on_clean_shutdown", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "closer_ok.db")
		closer := &trackingCloser{}
		addrChan := make(chan string, 1)
		factory := &testListenerFactory{addrChan: addrChan, closer: closer}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var stdout, stderr syncBuffer
		errCh := make(chan error, 1)
		go func() {
			errCh <- runWithDeps(ctx, []string{"--db_path", dbPath}, emptyLookupEnv, &stdout, &stderr, factory, time.Now, time.Hour)
		}()

		select {
		case <-addrChan:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for listener")
		}

		cancel()
		if err := <-errCh; err != nil {
			t.Fatalf("runWithDeps returned error: %v", err)
		}
		if closer.closeCalls.Load() != 1 {
			t.Fatalf("expected closer.Close() called once, got %d", closer.closeCalls.Load())
		}
	})

	t.Run("closer_error_propagates_on_clean_shutdown", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "closer_err.db")
		closeErr := errors.New("backend close boom")
		closer := &trackingCloser{err: closeErr}
		addrChan := make(chan string, 1)
		factory := &testListenerFactory{addrChan: addrChan, closer: closer}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var stdout, stderr syncBuffer
		errCh := make(chan error, 1)
		go func() {
			errCh <- runWithDeps(ctx, []string{"--db_path", dbPath}, emptyLookupEnv, &stdout, &stderr, factory, time.Now, time.Hour)
		}()

		select {
		case <-addrChan:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for listener")
		}

		cancel()
		err := <-errCh
		if !errors.Is(err, closeErr) || !strings.Contains(err.Error(), "the server failed to close the listener backend") {
			t.Fatalf("expected closer error propagation, got %v", err)
		}
		if !strings.Contains(stderr.String(), "The server failed to close the listener backend:") {
			t.Errorf("stderr missing closer error log: %s", stderr.String())
		}
	})

	t.Run("closer_error_does_not_mask_serve_error", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "closer_no_mask.db")
		acceptErr := errors.New("accept failure")
		closeErr := errors.New("backend close failure")
		closer := &trackingCloser{err: closeErr}
		factory := staticListenerFactory{
			bundle: listenerBundle{
				listener: failingAcceptListener{err: acceptErr},
				closer:   closer,
			},
		}

		var stdout, stderr bytes.Buffer
		err := runWithDeps(context.Background(), []string{"--db_path", dbPath}, emptyLookupEnv, &stdout, &stderr, factory, time.Now, time.Hour)
		if !errors.Is(err, acceptErr) {
			t.Fatalf("expected serve error %v, got %v", acceptErr, err)
		}
		if closer.closeCalls.Load() != 1 {
			t.Errorf("expected closer.Close() called once, got %d", closer.closeCalls.Load())
		}
		if !strings.Contains(stderr.String(), "The server failed to close the listener backend:") {
			t.Errorf("stderr missing closer error log: %s", stderr.String())
		}
	})

	t.Run("nil_listener_closes_backend_and_fails", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "nil_listener.db")
		closer := &trackingCloser{}
		factory := staticListenerFactory{
			bundle: listenerBundle{
				listener: nil,
				closer:   closer,
			},
		}

		var stdout, stderr bytes.Buffer
		err := runWithDeps(context.Background(), []string{"--db_path", dbPath}, emptyLookupEnv, &stdout, &stderr, factory, time.Now, time.Hour)
		if err == nil || !strings.Contains(err.Error(), "the server received a nil listener") {
			t.Fatalf("expected nil listener error, got %v", err)
		}
		if closer.closeCalls.Load() != 1 {
			t.Errorf("expected closer.Close() called once for nil listener, got %d", closer.closeCalls.Load())
		}
	})
}

func TestAppRunGracefulShutdownDrainsInFlightRequest(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "drain.db")
	inFlight := make(chan struct{})
	release := make(chan struct{})
	var fxOnce sync.Once

	fxServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fxOnce.Do(func() { close(inFlight) })
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"amount":1.0,"base":"USD","date":"2026-11-26","rates":{"CHF":0.8850}}`))
	}))
	defer fxServer.Close()

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	addrChan := make(chan string, 1)
	factory := &testListenerFactory{addrChan: addrChan}

	var stdout, stderr syncBuffer
	errCh := make(chan error, 1)
	go func() {
		errCh <- runWithDeps(runCtx, []string{
			"--db_path", dbPath,
			"--fx_api_url", fxServer.URL,
			"--shutdown_timeout", "3s",
		}, emptyLookupEnv, &stdout, &stderr, factory, time.Now, time.Hour)
	}()

	var addr string
	select {
	case addr = <-addrChan:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("timed out waiting for listener address")
	}

	type reqResult struct {
		status int
		body   string
		err    error
	}
	reqCh := make(chan reqResult, 1)
	go func() {
		client := &http.Client{Timeout: 5 * time.Second}
		resp, err := client.Get(fmt.Sprintf("http://%s/rates", addr))
		if err != nil {
			reqCh <- reqResult{err: err}
			return
		}
		b, readErr := io.ReadAll(resp.Body)
		closeErr := resp.Body.Close()
		if readErr != nil {
			reqCh <- reqResult{err: readErr}
			return
		}
		if closeErr != nil {
			reqCh <- reqResult{err: closeErr}
			return
		}
		reqCh <- reqResult{status: resp.StatusCode, body: string(b)}
	}()

	select {
	case <-inFlight:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("timed out waiting for in-flight request")
	}

	// Trigger graceful shutdown while GET /rates is in flight.
	cancel()

	// Verify shutdown waits for the active request instead of terminating early.
	select {
	case err := <-errCh:
		close(release)
		t.Fatalf("server exited before in-flight request finished: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	// Release the mock FX server so the active request completes.
	close(release)

	res := <-reqCh
	if res.err != nil {
		t.Fatalf("in-flight GET /rates failed: %v", res.err)
	}
	if res.status != http.StatusOK || !strings.Contains(res.body, `"USD":{"rate":"0.885","date":"2026-11-26"}`) {
		t.Fatalf("unexpected drained /rates response: status=%d body=%s", res.status, res.body)
	}

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("runWithDeps returned error during graceful drain: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for server to stop after request drained")
	}
}

func TestAppRunShutdownTimeoutForcesClose(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "shutdown_timeout.db")
	inFlight := make(chan struct{})
	release := make(chan struct{})
	var fxOnce sync.Once
	var releaseOnce sync.Once
	unblockFX := func() { releaseOnce.Do(func() { close(release) }) }

	fxServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fxOnce.Do(func() { close(inFlight) })
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer fxServer.Close()
	defer unblockFX()

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	addrChan := make(chan string, 1)
	factory := &testListenerFactory{addrChan: addrChan}

	var stdout, stderr syncBuffer
	errCh := make(chan error, 1)
	go func() {
		errCh <- runWithDeps(runCtx, []string{
			"--db_path", dbPath,
			"--fx_api_url", fxServer.URL,
			"--shutdown_timeout", "150ms",
		}, emptyLookupEnv, &stdout, &stderr, factory, time.Now, time.Hour)
	}()

	var addr string
	select {
	case addr = <-addrChan:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for listener address")
	}

	reqDone := make(chan struct{})
	go func() {
		defer close(reqDone)
		client := &http.Client{Timeout: 5 * time.Second}
		resp, err := client.Get(fmt.Sprintf("http://%s/rates", addr))
		if err == nil {
			_ = resp.Body.Close()
		}
	}()

	select {
	case <-inFlight:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for in-flight request")
	}

	cancel()

	select {
	case err := <-errCh:
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "the server failed to stop") {
			t.Fatalf("expected shutdown timeout error, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for forced shutdown")
	}

	unblockFX()
	select {
	case <-reqDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for client request to unblock after forced close")
	}
}

func TestAppRunStoreOpenFailure(t *testing.T) {
	tempDir := t.TempDir()
	badDBPath := filepath.Join(tempDir, "corrupt.db")
	if err := os.WriteFile(badDBPath, []byte("not a valid sqlite database file"), 0600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	var stdout, stderr bytes.Buffer
	err := runWithDeps(context.Background(), []string{"--db_path", badDBPath}, emptyLookupEnv, &stdout, &stderr, nil, nil, 0)
	if err == nil || !strings.Contains(err.Error(), "the server failed to open the store") {
		t.Fatalf("expected store open error, got %v", err)
	}
	logs := stderr.String()
	if !strings.Contains(logs, "The server stopped with an error:") || !strings.Contains(logs, err.Error()) {
		t.Fatalf("stderr does not contain store open error: %s", logs)
	}
}

func TestAppRunSettingsLoadFailure(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "bad_settings.db")
	ctx := context.Background()

	st, err := store.Open(ctx, dbPath, defaultTestSettings())
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	closeResource(t, st, "store")

	// Corrupt a numeric setting in SQLite so store.Open rejects it during schema initialization.
	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("sql.Open failed: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, `UPDATE settings SET value = 'invalid' WHERE key = 'birthday_allowance_increment';`); err != nil {
		closeResource(t, rawDB, "rawDB")
		t.Fatalf("corrupt setting failed: %v", err)
	}
	closeResource(t, rawDB, "rawDB")

	var stdout, stderr bytes.Buffer
	err = runWithDeps(ctx, []string{"--db_path", dbPath}, emptyLookupEnv, &stdout, &stderr, staticListenerFactory{err: errors.New("unused")}, time.Now, time.Hour)
	if err == nil || !strings.Contains(err.Error(), "the server failed to open the store") || !strings.Contains(err.Error(), "birthday allowance increment") {
		t.Fatalf("expected store open settings validation error, got %v", err)
	}
	logs := stderr.String()
	if !strings.Contains(logs, "The server stopped with an error:") || !strings.Contains(logs, err.Error()) {
		t.Fatalf("stderr does not contain settings error: %s", logs)
	}
}

func TestTrustedTagSet(t *testing.T) {
	if got := trustedTagSet(nil); got != nil {
		t.Fatalf("trustedTagSet(nil) = %v, want nil", got)
	}
	if got := trustedTagSet([]string{"", "   \t "}); got != nil {
		t.Fatalf("trustedTagSet(blank) = %v, want nil", got)
	}
	got := trustedTagSet([]string{"TAG:Proxy", "  tag:Edge ", ""})
	if len(got) != 2 {
		t.Fatalf("len(trustedTagSet) = %d, want 2", len(got))
	}
	for _, want := range []string{"tag:proxy", "tag:edge"} {
		if _, ok := got[want]; !ok {
			t.Errorf("trustedTagSet missing %q: %v", want, got)
		}
	}
}

func TestEvaluateWhoIs(t *testing.T) {
	proxyTags := trustedTagSet([]string{"tag:proxy"})

	tests := []struct {
		name        string
		who         *apitype.WhoIsResponse
		trustedTags map[string]struct{}
		wantRes     peerAuthResult
		wantOK      bool
	}{
		{
			name:        "nil_response",
			who:         nil,
			trustedTags: proxyTags,
			wantOK:      false,
		},
		{
			name: "nil_node",
			who: &apitype.WhoIsResponse{
				UserProfile: &tailcfg.UserProfile{LoginName: "alice@example.com"},
			},
			trustedTags: proxyTags,
			wantOK:      false,
		},
		{
			name: "single_matching_tag_returns_trusted_proxy_without_login",
			who: &apitype.WhoIsResponse{
				Node:        &tailcfg.Node{Tags: []string{"tag:proxy"}},
				UserProfile: &tailcfg.UserProfile{LoginName: "tagged-devices"},
			},
			trustedTags: proxyTags,
			wantRes:     peerAuthResult{trustedProxy: true},
			wantOK:      true,
		},
		{
			name: "multi_tag_node_matching_one_configured_tag",
			who: &apitype.WhoIsResponse{
				Node:        &tailcfg.Node{Tags: []string{"tag:prod", "tag:proxy"}},
				UserProfile: &tailcfg.UserProfile{LoginName: "tagged-devices"},
			},
			trustedTags: proxyTags,
			wantRes:     peerAuthResult{trustedProxy: true},
			wantOK:      true,
		},
		{
			name: "case_insensitive_tag_match",
			who: &apitype.WhoIsResponse{
				Node:        &tailcfg.Node{Tags: []string{"  TAG:Proxy  "}},
				UserProfile: &tailcfg.UserProfile{LoginName: "tagged-devices"},
			},
			trustedTags: proxyTags,
			wantRes:     peerAuthResult{trustedProxy: true},
			wantOK:      true,
		},
		{
			name: "tagged_node_with_non_matching_tag_rejected",
			who: &apitype.WhoIsResponse{
				Node:        &tailcfg.Node{Tags: []string{"tag:other"}},
				UserProfile: &tailcfg.UserProfile{LoginName: "tagged-devices"},
			},
			trustedTags: proxyTags,
			wantOK:      false,
		},
		{
			name: "tagged_node_rejected_when_trusted_tags_empty",
			who: &apitype.WhoIsResponse{
				Node:        &tailcfg.Node{Tags: []string{"tag:proxy"}},
				UserProfile: &tailcfg.UserProfile{LoginName: "alice@example.com"},
			},
			trustedTags: nil,
			wantOK:      false,
		},
		{
			name: "nil_user_profile_for_untagged_node",
			who: &apitype.WhoIsResponse{
				Node: &tailcfg.Node{},
			},
			trustedTags: proxyTags,
			wantOK:      false,
		},
		{
			name: "empty_login_name_for_untagged_node",
			who: &apitype.WhoIsResponse{
				Node:        &tailcfg.Node{},
				UserProfile: &tailcfg.UserProfile{LoginName: ""},
			},
			trustedTags: proxyTags,
			wantOK:      false,
		},
		{
			name: "whitespace_login_name_for_untagged_node",
			who: &apitype.WhoIsResponse{
				Node:        &tailcfg.Node{},
				UserProfile: &tailcfg.UserProfile{LoginName: "   \t "},
			},
			trustedTags: proxyTags,
			wantOK:      false,
		},
		{
			name: "valid_untagged_human_user",
			who: &apitype.WhoIsResponse{
				Node:        &tailcfg.Node{},
				UserProfile: &tailcfg.UserProfile{LoginName: "  alice@example.com  "},
			},
			trustedTags: proxyTags,
			wantRes:     peerAuthResult{loginName: "alice@example.com"},
			wantOK:      true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotRes, gotOK := evaluateWhoIs(tc.who, tc.trustedTags)
			if gotRes != tc.wantRes || gotOK != tc.wantOK {
				t.Fatalf("evaluateWhoIs() = (%+v, %v), want (%+v, %v)", gotRes, gotOK, tc.wantRes, tc.wantOK)
			}
		})
	}
}

type stubWhoIsClient struct {
	resp *apitype.WhoIsResponse
	err  error
}

func (c stubWhoIsClient) WhoIs(ctx context.Context, remoteAddr string) (*apitype.WhoIsResponse, error) {
	return c.resp, c.err
}

type dynamicWhoIsClient struct {
	mu   sync.Mutex
	resp *apitype.WhoIsResponse
	err  error
}

func (c *dynamicWhoIsClient) set(resp *apitype.WhoIsResponse, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resp = resp
	c.err = err
}

func (c *dynamicWhoIsClient) WhoIs(ctx context.Context, remoteAddr string) (*apitype.WhoIsResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.resp, c.err
}

func TestMakeWhoIsPeerAuth(t *testing.T) {
	if fn := makeWhoIsPeerAuth(nil, []string{"tag:proxy"}, 2, nil); fn != nil {
		t.Fatal("expected nil peerAuthFunc for nil client")
	}

	t.Run("lookup_error_logs_at_verbose_2", func(t *testing.T) {
		var logBuf bytes.Buffer
		logger := log.New(&logBuf, "", 0)

		errFn := makeWhoIsPeerAuth(stubWhoIsClient{err: errors.New("peer not found")}, nil, 2, logger)
		if res, ok := errFn(context.Background(), "100.64.0.2:1234"); ok || res != (peerAuthResult{}) {
			t.Fatalf("expected error lookup to fail, got (%+v, %v)", res, ok)
		}
		if !strings.Contains(logBuf.String(), "during Tailscale identity lookup: peer not found") {
			t.Errorf("expected verbose lookup failure log, got: %s", logBuf.String())
		}
	})

	t.Run("trusted_tagged_node_authenticates_as_proxy", func(t *testing.T) {
		var logBuf bytes.Buffer
		logger := log.New(&logBuf, "", 0)

		fn := makeWhoIsPeerAuth(stubWhoIsClient{
			resp: &apitype.WhoIsResponse{
				Node:        &tailcfg.Node{Tags: []string{"tag:prod", "TAG:Proxy"}},
				UserProfile: &tailcfg.UserProfile{LoginName: "tagged-devices"},
			},
		}, []string{"tag:proxy"}, 1, logger)
		res, ok := fn(context.Background(), "100.64.0.9:4321")
		if !ok || !res.trustedProxy || res.loginName != "" {
			t.Fatalf("expected trusted proxy result without login name, got (%+v, %v)", res, ok)
		}
		if logBuf.Len() != 0 {
			t.Errorf("unexpected log output for trusted tagged proxy: %s", logBuf.String())
		}
	})

	t.Run("untrusted_tagged_node_logs_diagnostic_at_verbose_1", func(t *testing.T) {
		var logBuf bytes.Buffer
		logger := log.New(&logBuf, "", 0)

		fn := makeWhoIsPeerAuth(stubWhoIsClient{
			resp: &apitype.WhoIsResponse{
				Node:        &tailcfg.Node{Tags: []string{"tag:other"}},
				UserProfile: &tailcfg.UserProfile{LoginName: "tagged-devices"},
			},
		}, []string{"tag:proxy"}, 1, logger)
		if res, ok := fn(context.Background(), "100.64.0.8:5555"); ok || res != (peerAuthResult{}) {
			t.Fatalf("expected untrusted tagged peer rejection, got (%+v, %v)", res, ok)
		}
		wantLog := `The server rejected Tailscale peer "100.64.0.8:5555" with untrusted tags [tag:other].`
		if !strings.Contains(logBuf.String(), wantLog) {
			t.Errorf("expected diagnostic log %q, got: %s", wantLog, logBuf.String())
		}
	})

	t.Run("untrusted_tagged_node_silent_at_verbose_0", func(t *testing.T) {
		var logBuf bytes.Buffer
		logger := log.New(&logBuf, "", 0)

		fn := makeWhoIsPeerAuth(stubWhoIsClient{
			resp: &apitype.WhoIsResponse{
				Node:        &tailcfg.Node{Tags: []string{"tag:other"}},
				UserProfile: &tailcfg.UserProfile{LoginName: "tagged-devices"},
			},
		}, []string{"tag:proxy"}, 0, logger)
		if res, ok := fn(context.Background(), "100.64.0.8:5555"); ok || res != (peerAuthResult{}) {
			t.Fatalf("expected untrusted tagged peer rejection, got (%+v, %v)", res, ok)
		}
		if logBuf.Len() != 0 {
			t.Errorf("unexpected log output at verbose 0: %s", logBuf.String())
		}
	})

	t.Run("untagged_human_user_returns_login_name", func(t *testing.T) {
		var logBuf bytes.Buffer
		logger := log.New(&logBuf, "", 0)

		okFn := makeWhoIsPeerAuth(stubWhoIsClient{
			resp: &apitype.WhoIsResponse{
				Node:        &tailcfg.Node{},
				UserProfile: &tailcfg.UserProfile{LoginName: "parent@example.com"},
			},
		}, []string{"tag:proxy"}, 1, logger)
		res, ok := okFn(context.Background(), "100.64.0.2:1234")
		if !ok || res.trustedProxy || res.loginName != "parent@example.com" {
			t.Fatalf("expected parent@example.com, got (%+v, %v)", res, ok)
		}
		if logBuf.Len() != 0 {
			t.Errorf("unexpected log output for untagged human user: %s", logBuf.String())
		}
	})
}

func TestAppRunPeerIdentityMiddleware(t *testing.T) {
	setupDB := func(t *testing.T) string {
		t.Helper()
		dbPath := filepath.Join(t.TempDir(), "peer_auth.db")
		ctx := context.Background()
		st, err := store.Open(ctx, dbPath, defaultTestSettings())
		if err != nil {
			t.Fatalf("Open failed: %v", err)
		}
		if _, err := st.CreateUser(ctx, "admin@example.com", true); err != nil {
			closeResource(t, st, "store")
			t.Fatalf("CreateUser admin failed: %v", err)
		}
		if _, err := st.CreateUser(ctx, "member@example.com", false); err != nil {
			closeResource(t, st, "store")
			t.Fatalf("CreateUser member failed: %v", err)
		}
		closeResource(t, st, "store")
		return dbPath
	}

	t.Run("peer_identity_authenticates_and_rejects_spoofed_header", func(t *testing.T) {
		dbPath := setupDB(t)
		tsDir := t.TempDir()

		var peerMu sync.Mutex
		peerUser := "admin@example.com"
		peerOK := true
		resolvePeer := func(ctx context.Context, remoteAddr string) (peerAuthResult, bool) {
			peerMu.Lock()
			defer peerMu.Unlock()
			return peerAuthResult{loginName: peerUser}, peerOK
		}

		runCtx, cancel := context.WithCancel(context.Background())
		defer cancel()

		addrChan := make(chan string, 1)
		factory := &testListenerFactory{addrChan: addrChan, peerAuth: resolvePeer}

		var stdout, stderr syncBuffer
		errCh := make(chan error, 1)
		go func() {
			errCh <- runWithDeps(runCtx, []string{
				"--db_path", dbPath,
				"--listen_mode", "tsnet",
				"--tailscale_dir", tsDir,
				"--v", "1",
			}, emptyLookupEnv, &stdout, &stderr, factory, time.Now, time.Hour)
		}()

		var addr string
		select {
		case addr = <-addrChan:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for listener address")
		}

		client := &http.Client{Timeout: 5 * time.Second}

		// 1. Admin peer authenticates without X-Webauth-User header.
		resp, err := client.Get(fmt.Sprintf("http://%s/admin", addr))
		if err != nil {
			t.Fatalf("GET /admin as admin peer failed: %v", err)
		}
		closeBody(t, resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /admin as admin peer status = %d, want 200", resp.StatusCode)
		}

		// 2. Non-admin peer spoofing X-Webauth-User: admin@example.com is rejected with 403.
		peerMu.Lock()
		peerUser = "member@example.com"
		peerOK = true
		peerMu.Unlock()

		spoofReq, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://%s/admin", addr), nil)
		if err != nil {
			t.Fatalf("NewRequest failed: %v", err)
		}
		spoofReq.Header.Set("X-Webauth-User", "admin@example.com")
		resp, err = client.Do(spoofReq)
		if err != nil {
			t.Fatalf("GET /admin as member peer with spoofed header failed: %v", err)
		}
		closeBody(t, resp.Body)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("GET /admin as member peer with spoofed header status = %d, want 403", resp.StatusCode)
		}

		// 3. Unknown or tagged peer spoofing X-Webauth-User: admin@example.com is rejected with 401.
		peerMu.Lock()
		peerUser = ""
		peerOK = false
		peerMu.Unlock()

		unknownReq, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://%s/admin", addr), nil)
		if err != nil {
			t.Fatalf("NewRequest failed: %v", err)
		}
		unknownReq.Header.Set("X-Webauth-User", "admin@example.com")
		resp, err = client.Do(unknownReq)
		if err != nil {
			t.Fatalf("GET /admin as unknown peer with spoofed header failed: %v", err)
		}
		closeBody(t, resp.Body)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("GET /admin as unknown peer with spoofed header status = %d, want 401", resp.StatusCode)
		}

		cancel()
		if err := <-errCh; err != nil {
			t.Fatalf("runWithDeps returned error: %v", err)
		}
		if strings.Contains(stderr.String(), "ignores proxy authentication headers") {
			t.Errorf("unexpected TCP warning in tsnet mode: %s", stderr.String())
		}
		if !strings.Contains(stderr.String(), "The server uses Tailscale user authentication in tsnet mode. The server rejects tagged nodes until you set --trusted_proxies or --trusted_proxy_tags.") {
			t.Errorf("stderr missing tsnet user auth info log: %s", stderr.String())
		}
	})

	t.Run("trusted_proxy_prefers_header_over_peer_identity", func(t *testing.T) {
		dbPath := setupDB(t)
		tsDir := t.TempDir()

		var resolveCalls atomic.Int32
		resolvePeer := func(ctx context.Context, remoteAddr string) (peerAuthResult, bool) {
			resolveCalls.Add(1)
			return peerAuthResult{loginName: "member@example.com"}, true
		}

		runCtx, cancel := context.WithCancel(context.Background())
		defer cancel()

		addrChan := make(chan string, 1)
		factory := &testListenerFactory{addrChan: addrChan, peerAuth: resolvePeer}

		var stdout, stderr syncBuffer
		errCh := make(chan error, 1)
		go func() {
			errCh <- runWithDeps(runCtx, []string{
				"--db_path", dbPath,
				"--listen_mode", "tsnet",
				"--tailscale_dir", tsDir,
				"--trusted_proxies", "127.0.0.1/32",
			}, emptyLookupEnv, &stdout, &stderr, factory, time.Now, time.Hour)
		}()

		var addr string
		select {
		case addr = <-addrChan:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for listener address")
		}

		client := &http.Client{Timeout: 5 * time.Second}

		// Trusted proxy supplying X-Webauth-User: admin@example.com succeeds even though peerIdentity would return member.
		req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://%s/admin", addr), nil)
		if err != nil {
			t.Fatalf("NewRequest failed: %v", err)
		}
		req.Header.Set("X-Webauth-User", "admin@example.com")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET /admin via trusted proxy failed: %v", err)
		}
		closeBody(t, resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /admin via trusted proxy status = %d, want 200", resp.StatusCode)
		}

		// Trusted proxy omitting X-Webauth-User fails closed (401) without falling back to peerIdentity.
		resp, err = client.Get(fmt.Sprintf("http://%s/admin", addr))
		if err != nil {
			t.Fatalf("GET /admin via trusted proxy without header failed: %v", err)
		}
		closeBody(t, resp.Body)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("GET /admin via trusted proxy without header status = %d, want 401", resp.StatusCode)
		}
		if resolveCalls.Load() != 0 {
			t.Errorf("expected peerIdentity resolver not to be called for trusted proxy, got %d calls", resolveCalls.Load())
		}

		cancel()
		if err := <-errCh; err != nil {
			t.Fatalf("runWithDeps returned error: %v", err)
		}
	})

	t.Run("tagged_node_rejected_in_zero_admin_tsnet_mode", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "tsnet_zero_admin.db")
		tsDir := t.TempDir()

		taggedWhoIs := stubWhoIsClient{
			resp: &apitype.WhoIsResponse{
				Node:        &tailcfg.Node{Tags: []string{"tag:server"}},
				UserProfile: &tailcfg.UserProfile{LoginName: "alice@example.com"},
			},
		}
		resolvePeer := makeWhoIsPeerAuth(taggedWhoIs, nil, 0, log.New(io.Discard, "", 0))

		runCtx, cancel := context.WithCancel(context.Background())
		defer cancel()

		addrChan := make(chan string, 1)
		factory := &testListenerFactory{addrChan: addrChan, peerAuth: resolvePeer}

		var stdout, stderr syncBuffer
		errCh := make(chan error, 1)
		go func() {
			errCh <- runWithDeps(runCtx, []string{
				"--db_path", dbPath,
				"--listen_mode", "tsnet",
				"--tailscale_dir", tsDir,
			}, emptyLookupEnv, &stdout, &stderr, factory, time.Now, time.Hour)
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

		// Obtain a valid CSRF cookie from GET / to test POST /admin/setup bypass resistance.
		homeResp, err := client.Get(fmt.Sprintf("http://%s/", addr))
		if err != nil {
			t.Fatalf("GET / failed: %v", err)
		}
		var csrfCookie *http.Cookie
		for _, c := range homeResp.Cookies() {
			if c.Name == "moneytracker_csrf" {
				csrfCookie = c
				break
			}
		}
		closeBody(t, homeResp.Body)
		if csrfCookie == nil {
			t.Fatal("missing CSRF cookie on GET /")
		}

		for _, path := range []string{"/admin", "/admin/setup"} {
			req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://%s%s", addr, path), nil)
			if err != nil {
				t.Fatalf("NewRequest(%s) failed: %v", path, err)
			}
			req.Header.Set("X-Webauth-User", "attacker")
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("GET %s failed: %v", path, err)
			}
			closeBody(t, resp.Body)
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("tagged node GET %s status = %d, want 401", path, resp.StatusCode)
			}
		}

		form := url.Values{
			"csrf_token": {csrfCookie.Value},
			"username":   {"attacker"},
		}
		postReq, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://%s/admin/setup", addr), strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatalf("NewRequest POST /admin/setup failed: %v", err)
		}
		postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		postReq.Header.Set("X-Webauth-User", "attacker")
		postReq.AddCookie(csrfCookie)

		postResp, err := client.Do(postReq)
		if err != nil {
			t.Fatalf("POST /admin/setup failed: %v", err)
		}
		closeBody(t, postResp.Body)
		if postResp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("tagged node POST /admin/setup status = %d, want 401", postResp.StatusCode)
		}

		cancel()
		if err := <-errCh; err != nil {
			t.Fatalf("runWithDeps returned error: %v", err)
		}

		st, err := store.Open(context.Background(), dbPath, defaultTestSettings())
		if err != nil {
			t.Fatalf("store.Open failed: %v", err)
		}
		defer closeResource(t, st, "store")

		adminCount, err := st.CountAdmins(context.Background())
		if err != nil {
			t.Fatalf("CountAdmins failed: %v", err)
		}
		if adminCount != 0 {
			t.Fatalf("adminCount = %d, want 0 after tagged node requests", adminCount)
		}
	})
}

func TestAppRunVerboseLevel2Logging(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "verbose2.db")

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	addrChan := make(chan string, 1)
	factory := &testListenerFactory{addrChan: addrChan}

	var stdout, stderr syncBuffer
	errCh := make(chan error, 1)
	go func() {
		errCh <- runWithDeps(runCtx, []string{
			"--db_path", dbPath,
			"--v", "2",
		}, emptyLookupEnv, &stdout, &stderr, factory, time.Now, time.Hour)
	}()

	var addr string
	select {
	case addr = <-addrChan:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for listener address")
	}

	// Wait briefly until the listener log line is written before stopping.
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(stderr.String(), "The server listens on "+addr+".") {
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("runWithDeps returned error: %v", err)
	}

	logs := stderr.String()
	wantSnippets := []string{
		"The server starts moneytracker with listen mode tcp.",
		"The server uses address 127.0.0.1:8080, database ",
		"0 trusted proxy prefixes, and 0 trusted proxy tags.",
		"Warning: The server ignores proxy authentication headers in tcp mode until you set --trusted_proxies.",
		"The server completed the initial allowance check.",
		"The server listens on " + addr + ".",
		"The server received a stop signal. The server stops now.",
	}
	for _, want := range wantSnippets {
		if !strings.Contains(logs, want) {
			t.Errorf("stderr missing %q\nfull logs:\n%s", want, logs)
		}
	}
}

func TestNewHTTPServerHardening(t *testing.T) {
	logger := log.New(io.Discard, "", 0)
	baseCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tests := []struct {
		name                  string
		readTimeout           time.Duration
		wantReadHeaderTimeout time.Duration
	}{
		{
			name:                  "caps_read_header_timeout_at_5s",
			readTimeout:           15 * time.Second,
			wantReadHeaderTimeout: 5 * time.Second,
		},
		{
			name:                  "uses_smaller_read_timeout",
			readTimeout:           2 * time.Second,
			wantReadHeaderTimeout: 2 * time.Second,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Config{
				ReadTimeout:  tc.readTimeout,
				WriteTimeout: 12 * time.Second,
			}
			srv := newHTTPServer(cfg, http.NotFoundHandler(), logger, baseCtx)
			if srv.ReadTimeout != tc.readTimeout {
				t.Errorf("ReadTimeout = %v, want %v", srv.ReadTimeout, tc.readTimeout)
			}
			if srv.ReadHeaderTimeout != tc.wantReadHeaderTimeout {
				t.Errorf("ReadHeaderTimeout = %v, want %v", srv.ReadHeaderTimeout, tc.wantReadHeaderTimeout)
			}
			if srv.WriteTimeout != 12*time.Second {
				t.Errorf("WriteTimeout = %v, want 12s", srv.WriteTimeout)
			}
			if srv.IdleTimeout != 60*time.Second {
				t.Errorf("IdleTimeout = %v, want 60s", srv.IdleTimeout)
			}
			if srv.MaxHeaderBytes != 64<<10 {
				t.Errorf("MaxHeaderBytes = %d, want %d", srv.MaxHeaderBytes, 64<<10)
			}
			if srv.ErrorLog != logger {
				t.Error("ErrorLog does not match injected logger")
			}
			if srv.BaseContext == nil || srv.BaseContext(nil) != baseCtx {
				t.Error("BaseContext does not return injected base context")
			}
		})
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
	settings := defaultTestSettings()
	settings.PageTitle = "FX Bank"
	settings.SourceCurrencies = "USD"
	st, err := store.Open(ctx, dbPath, settings)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	if _, err := st.CreateUser(ctx, "parent", true); err != nil {
		closeResource(t, st, "store")
		t.Fatalf("CreateUser failed: %v", err)
	}
	kid, err := st.CreateKid(ctx, "Alice", 1000, 0, now, "parent", 0, 0, now)
	if err != nil {
		closeResource(t, st, "store")
		t.Fatalf("CreateKid failed: %v", err)
	}
	closeResource(t, st, "store")

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	addrChan := make(chan string, 1)
	factory := &testListenerFactory{addrChan: addrChan}

	var stdout, stderr syncBuffer
	errCh := make(chan error, 1)
	go func() {
		errCh <- runWithDeps(runCtx, []string{
			"--db_path", dbPath,
			"--fx_api_url", fxServer.URL,
			"--fx_cache_ttl", "1h",
			"--trusted_proxies", "127.0.0.1/32",
		}, emptyLookupEnv, &stdout, &stderr, factory, func() time.Time { return now }, time.Hour)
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
	homeBody, err := io.ReadAll(homeResp.Body)
	var csrfCookie *http.Cookie
	for _, c := range homeResp.Cookies() {
		if c.Name == "moneytracker_csrf" {
			csrfCookie = c
			break
		}
	}
	closeBody(t, homeResp.Body)
	if err != nil {
		t.Fatalf("read GET / body failed: %v", err)
	}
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
	ratesBody, err := io.ReadAll(ratesResp.Body)
	closeBody(t, ratesResp.Body)
	if err != nil {
		t.Fatalf("read GET /rates body failed: %v", err)
	}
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
	closeBody(t, postResp.Body)
	if postResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /update status = %d, want 303", postResp.StatusCode)
	}

	// 4. Reload GET / and verify updated CHF balance (10.00 - 8.85 = 1.15 CHF) and conversion note.
	afterResp, err := client.Get(fmt.Sprintf("http://%s/", addr))
	if err != nil {
		t.Fatalf("GET / after update failed: %v", err)
	}
	afterBodyBytes, err := io.ReadAll(afterResp.Body)
	closeBody(t, afterResp.Body)
	if err != nil {
		t.Fatalf("read GET / after update body failed: %v", err)
	}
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

func TestAppRunTrustedProxyTagsEndToEnd(t *testing.T) {
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "trusted_proxy_tags.db")
	tsDir := t.TempDir()

	whoIs := &dynamicWhoIsClient{}
	whoIs.set(&apitype.WhoIsResponse{
		Node:        &tailcfg.Node{Tags: []string{"tag:proxy"}},
		UserProfile: &tailcfg.UserProfile{LoginName: "tagged-devices"},
	}, nil)

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	addrChan := make(chan string, 1)
	factory := &testListenerFactory{
		addrChan: addrChan,
		whoIs:    whoIs,
	}

	fixedNow := time.Date(2026, time.January, 15, 12, 0, 0, 0, time.UTC)

	var stdout, stderr syncBuffer
	errCh := make(chan error, 1)
	go func() {
		errCh <- runWithDeps(runCtx, []string{
			"--db_path", dbPath,
			"--listen_mode", "tsnet",
			"--tailscale_dir", tsDir,
			"--trusted_proxy_tags", "tag:proxy",
			"--v", "2",
		}, emptyLookupEnv, &stdout, &stderr, factory, func() time.Time { return fixedNow }, time.Hour)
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

	newProxyReq := func(method, path string, body io.Reader, user string) *http.Request {
		t.Helper()
		req, err := http.NewRequest(method, fmt.Sprintf("http://%s%s", addr, path), body)
		if err != nil {
			t.Fatalf("NewRequest(%s %s) failed: %v", method, path, err)
		}
		req.Host = "money.example.com"
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("Origin", "https://money.example.com")
		if user != "" {
			req.Header.Set("X-Webauth-User", user)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		return req
	}

	// 1. Tagged proxy node completes zero-admin setup and updates balances over forwarded HTTPS.
	setupGetResp, err := client.Do(newProxyReq(http.MethodGet, "/admin", nil, "parent"))
	if err != nil {
		t.Fatalf("GET /admin via trusted proxy tag failed: %v", err)
	}
	setupGetBody, err := io.ReadAll(setupGetResp.Body)
	var csrfCookie *http.Cookie
	for _, c := range setupGetResp.Cookies() {
		if c.Name == "moneytracker_csrf" {
			csrfCookie = c
			break
		}
	}
	closeBody(t, setupGetResp.Body)
	if err != nil {
		t.Fatalf("read GET /admin setup body failed: %v", err)
	}
	if setupGetResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /admin setup status = %d, want 200 (body=%s)", setupGetResp.StatusCode, string(setupGetBody))
	}
	if csrfCookie == nil {
		t.Fatal("GET /admin setup missing moneytracker_csrf cookie")
	}
	if !csrfCookie.Secure {
		t.Error("moneytracker_csrf cookie Secure = false, want true for forwarded HTTPS proxy")
	}
	if !strings.Contains(string(setupGetBody), `value="parent"`) || !strings.Contains(string(setupGetBody), "readonly") {
		t.Errorf("GET /admin setup did not lock username to parent: %s", string(setupGetBody))
	}

	setupForm := url.Values{
		"csrf_token": {csrfCookie.Value},
		"username":   {"tampered"},
	}
	setupPostReq := newProxyReq(http.MethodPost, "/admin/setup", strings.NewReader(setupForm.Encode()), "parent")
	setupPostReq.AddCookie(csrfCookie)
	setupPostResp, err := client.Do(setupPostReq)
	if err != nil {
		t.Fatalf("POST /admin/setup via trusted proxy tag failed: %v", err)
	}
	closeBody(t, setupPostResp.Body)
	if setupPostResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /admin/setup status = %d, want 303", setupPostResp.StatusCode)
	}
	if loc := setupPostResp.Header.Get("Location"); loc != "/admin" {
		t.Fatalf("POST /admin/setup Location = %q, want /admin", loc)
	}

	adminGetReq := newProxyReq(http.MethodGet, "/admin", nil, "parent")
	adminGetReq.AddCookie(csrfCookie)
	adminGetResp, err := client.Do(adminGetReq)
	if err != nil {
		t.Fatalf("GET /admin after setup failed: %v", err)
	}
	adminGetBody, err := io.ReadAll(adminGetResp.Body)
	closeBody(t, adminGetResp.Body)
	if err != nil {
		t.Fatalf("read GET /admin body failed: %v", err)
	}
	if adminGetResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /admin after setup status = %d, want 200", adminGetResp.StatusCode)
	}
	if !strings.Contains(string(adminGetBody), "Administration") {
		t.Errorf("GET /admin body missing dashboard heading: %s", string(adminGetBody))
	}

	createKidForm := url.Values{
		"csrf_token":      {csrfCookie.Value},
		"name":            {"Alice"},
		"initial_balance": {"10.00"},
		"allowance":       {"0.00"},
		"last_allowance":  {"2026-01-15"},
	}
	createKidReq := newProxyReq(http.MethodPost, "/admin/kids/create", strings.NewReader(createKidForm.Encode()), "parent")
	createKidReq.AddCookie(csrfCookie)
	createKidResp, err := client.Do(createKidReq)
	if err != nil {
		t.Fatalf("POST /admin/kids/create failed: %v", err)
	}
	closeBody(t, createKidResp.Body)
	if createKidResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /admin/kids/create status = %d, want 303", createKidResp.StatusCode)
	}

	updateForm := url.Values{
		"csrf_token":       {csrfCookie.Value},
		"note":             {"Chores"},
		"balance_adjust_1": {"+5.00"},
	}
	updateReq := newProxyReq(http.MethodPost, "/update", strings.NewReader(updateForm.Encode()), "parent")
	updateReq.AddCookie(csrfCookie)
	updateResp, err := client.Do(updateReq)
	if err != nil {
		t.Fatalf("POST /update via trusted proxy tag failed: %v", err)
	}
	closeBody(t, updateResp.Body)
	if updateResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /update via trusted proxy tag status = %d, want 303", updateResp.StatusCode)
	}

	homeResp, err := client.Get(fmt.Sprintf("http://%s/", addr))
	if err != nil {
		t.Fatalf("GET / after proxy update failed: %v", err)
	}
	homeBody, err := io.ReadAll(homeResp.Body)
	closeBody(t, homeResp.Body)
	if err != nil {
		t.Fatalf("read GET / body failed: %v", err)
	}
	if !strings.Contains(string(homeBody), "15.00 CHF") || !strings.Contains(string(homeBody), "Chores") {
		t.Errorf("GET / missing updated balance or note: %s", string(homeBody))
	}

	// Tagged proxy node omitting X-Webauth-User receives 401 and never authenticates as tagged-devices.
	missingHdrResp, err := client.Do(newProxyReq(http.MethodGet, "/admin", nil, ""))
	if err != nil {
		t.Fatalf("GET /admin without auth header failed: %v", err)
	}
	closeBody(t, missingHdrResp.Body)
	if missingHdrResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("GET /admin without auth header status = %d, want 401", missingHdrResp.StatusCode)
	}

	// 2. Untrusted tagged node fails closed with 401 on admin and update routes.
	whoIs.set(&apitype.WhoIsResponse{
		Node:        &tailcfg.Node{Tags: []string{"tag:other"}},
		UserProfile: &tailcfg.UserProfile{LoginName: "tagged-devices"},
	}, nil)

	for _, path := range []string{"/admin", "/update?check"} {
		resp, err := client.Do(newProxyReq(http.MethodGet, path, nil, "parent"))
		if err != nil {
			t.Fatalf("untrusted tagged GET %s failed: %v", path, err)
		}
		closeBody(t, resp.Body)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("untrusted tagged GET %s status = %d, want 401", path, resp.StatusCode)
		}
	}

	untrustedUpdateReq := newProxyReq(http.MethodPost, "/update", strings.NewReader(updateForm.Encode()), "parent")
	untrustedUpdateReq.AddCookie(csrfCookie)
	untrustedUpdateResp, err := client.Do(untrustedUpdateReq)
	if err != nil {
		t.Fatalf("untrusted tagged POST /update failed: %v", err)
	}
	closeBody(t, untrustedUpdateResp.Body)
	if untrustedUpdateResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("untrusted tagged POST /update status = %d, want 401", untrustedUpdateResp.StatusCode)
	}

	// 3. Untagged human Tailscale user authenticates natively and ignores spoofed headers.
	whoIs.set(&apitype.WhoIsResponse{
		Node:        &tailcfg.Node{},
		UserProfile: &tailcfg.UserProfile{LoginName: "parent"},
	}, nil)

	humanAdminReq, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://%s/admin", addr), nil)
	if err != nil {
		t.Fatalf("NewRequest GET /admin for human peer failed: %v", err)
	}
	humanAdminReq.Header.Set("X-Webauth-User", "someone-else")
	humanAdminResp, err := client.Do(humanAdminReq)
	if err != nil {
		t.Fatalf("human peer GET /admin failed: %v", err)
	}
	closeBody(t, humanAdminResp.Body)
	if humanAdminResp.StatusCode != http.StatusOK {
		t.Fatalf("human peer GET /admin status = %d, want 200", humanAdminResp.StatusCode)
	}

	humanUpdateForm := url.Values{
		"csrf_token":       {csrfCookie.Value},
		"note":             {"Direct peer update"},
		"balance_adjust_1": {"+2.50"},
	}
	humanUpdateReq, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://%s/update", addr), strings.NewReader(humanUpdateForm.Encode()))
	if err != nil {
		t.Fatalf("NewRequest POST /update for human peer failed: %v", err)
	}
	humanUpdateReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	humanUpdateReq.Header.Set("X-Webauth-User", "someone-else")
	humanUpdateReq.AddCookie(csrfCookie)
	humanUpdateResp, err := client.Do(humanUpdateReq)
	if err != nil {
		t.Fatalf("human peer POST /update failed: %v", err)
	}
	closeBody(t, humanUpdateResp.Body)
	if humanUpdateResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("human peer POST /update status = %d, want 303", humanUpdateResp.StatusCode)
	}

	afterHumanResp, err := client.Get(fmt.Sprintf("http://%s/", addr))
	if err != nil {
		t.Fatalf("GET / after human update failed: %v", err)
	}
	afterHumanBody, err := io.ReadAll(afterHumanResp.Body)
	closeBody(t, afterHumanResp.Body)
	if err != nil {
		t.Fatalf("read GET / after human update failed: %v", err)
	}
	if !strings.Contains(string(afterHumanBody), "17.50 CHF") || !strings.Contains(string(afterHumanBody), "Direct peer update") {
		t.Errorf("GET / missing direct human peer update: %s", string(afterHumanBody))
	}
	if strings.Contains(string(afterHumanBody), "someone-else") {
		t.Errorf("GET / unexpectedly used spoofed X-Webauth-User header: %s", string(afterHumanBody))
	}

	// Unknown untagged human peer cannot spoof an administrator via X-Webauth-User.
	whoIs.set(&apitype.WhoIsResponse{
		Node:        &tailcfg.Node{},
		UserProfile: &tailcfg.UserProfile{LoginName: "other@example.com"},
	}, nil)
	spoofHumanReq, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://%s/admin", addr), nil)
	if err != nil {
		t.Fatalf("NewRequest GET /admin for unknown human peer failed: %v", err)
	}
	spoofHumanReq.Header.Set("X-Webauth-User", "parent")
	spoofHumanResp, err := client.Do(spoofHumanReq)
	if err != nil {
		t.Fatalf("unknown human peer GET /admin failed: %v", err)
	}
	closeBody(t, spoofHumanResp.Body)
	if spoofHumanResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unknown human peer GET /admin status = %d, want 401", spoofHumanResp.StatusCode)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("runWithDeps returned error: %v", err)
	}

	logs := stderr.String()
	if !strings.Contains(logs, "0 trusted proxy prefixes, and 1 trusted proxy tags.") {
		t.Errorf("stderr missing trusted proxy tag count log:\n%s", logs)
	}
	if !strings.Contains(logs, "with untrusted tags [tag:other].") {
		t.Errorf("stderr missing untrusted tag diagnostic log:\n%s", logs)
	}
	if strings.Contains(logs, "The server rejects tagged nodes until you set --trusted_proxies or --trusted_proxy_tags.") {
		t.Errorf("stderr unexpectedly logged empty trusted proxy tsnet info message:\n%s", logs)
	}
}

func TestVersionFlagAndWebFooter(t *testing.T) {
	t.Run("version flag prints embedded version", func(t *testing.T) {
		var stdout, stderr syncBuffer
		err := runWithVersion(
			context.Background(),
			[]string{"--version"},
			emptyLookupEnv,
			&stdout,
			&stderr,
			nil,
			time.Now,
			time.Hour,
			"2026.12.20_1326-abc1234",
		)
		if err != nil {
			t.Fatalf("runWithVersion(--version) error = %v, want nil", err)
		}
		if got := stdout.String(); got != "2026.12.20_1326-abc1234\n" {
			t.Fatalf("stdout = %q, want %q", got, "2026.12.20_1326-abc1234\n")
		}
		if stderr.String() != "" {
			t.Errorf("stderr = %q, want empty", stderr.String())
		}
	})

	t.Run("version flag prints unknown when version is empty", func(t *testing.T) {
		var stdout, stderr syncBuffer
		err := runWithVersion(
			context.Background(),
			[]string{"--version"},
			emptyLookupEnv,
			&stdout,
			&stderr,
			nil,
			time.Now,
			time.Hour,
			"",
		)
		if err != nil {
			t.Fatalf("runWithVersion(--version) error = %v, want nil", err)
		}
		if got := stdout.String(); got != "unknown\n" {
			t.Fatalf("stdout = %q, want %q", got, "unknown\n")
		}
	})

	t.Run("web interface displays injected version in footer", func(t *testing.T) {
		tempDir := t.TempDir()
		dbPath := filepath.Join(tempDir, "version_footer.db")
		addrChan := make(chan string, 1)
		factory := &testListenerFactory{addrChan: addrChan}

		runCtx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var stdout, stderr syncBuffer
		errCh := make(chan error, 1)
		go func() {
			errCh <- runWithVersion(
				runCtx,
				[]string{"--db_path", dbPath},
				emptyLookupEnv,
				&stdout,
				&stderr,
				factory,
				time.Now,
				time.Hour,
				"2026.12.20_1326-deadbee",
			)
		}()

		var addr string
		select {
		case addr = <-addrChan:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for listener address")
		}

		resp, err := http.Get(fmt.Sprintf("http://%s/", addr))
		if err != nil {
			t.Fatalf("GET / failed: %v", err)
		}
		body, err := io.ReadAll(resp.Body)
		closeBody(t, resp.Body)
		if err != nil {
			t.Fatalf("read GET / body failed: %v", err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET / status = %d, want 200", resp.StatusCode)
		}
		if !strings.Contains(string(body), `<footer class="page-footer">Version 2026.12.20_1326-deadbee</footer>`) {
			t.Errorf("GET / body missing version footer:\n%s", string(body))
		}

		cancel()
		if err := <-errCh; err != nil {
			t.Fatalf("runWithVersion returned error: %v", err)
		}
	})
}

func TestNewHealthHandler(t *testing.T) {
	tests := []struct {
		name       string
		method     string
		path       string
		pingErr    error
		wantStatus int
		wantBody   string
		wantAllow  string
	}{
		{
			name:       "get_healthy",
			method:     http.MethodGet,
			path:       "/healthz",
			wantStatus: http.StatusOK,
			wantBody:   "ok\n",
		},
		{
			name:       "head_healthy",
			method:     http.MethodHead,
			path:       "/healthz",
			wantStatus: http.StatusOK,
			wantBody:   "",
		},
		{
			name:       "get_unhealthy",
			method:     http.MethodGet,
			path:       "/healthz",
			pingErr:    errors.New("db down"),
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   "unhealthy\n",
		},
		{
			name:       "post_method_not_allowed",
			method:     http.MethodPost,
			path:       "/healthz",
			wantStatus: http.StatusMethodNotAllowed,
			wantAllow:  "GET, HEAD",
		},
		{
			name:       "unknown_path_not_found",
			method:     http.MethodGet,
			path:       "/other",
			wantStatus: http.StatusNotFound,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHealthHandler(func(context.Context) error { return tc.pingErr })
			req := httptest.NewRequest(tc.method, tc.path, nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tc.wantStatus)
			}
			if tc.wantAllow != "" && rec.Header().Get("Allow") != tc.wantAllow {
				t.Fatalf("Allow = %q, want %q", rec.Header().Get("Allow"), tc.wantAllow)
			}
			if tc.wantBody != "" && rec.Body.String() != tc.wantBody {
				t.Fatalf("body = %q, want %q", rec.Body.String(), tc.wantBody)
			}
			if tc.method == http.MethodHead && rec.Body.Len() != 0 {
				t.Fatalf("HEAD body = %q, want empty", rec.Body.String())
			}
		})
	}
}

func TestRunWithHealthListenAddr(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "health_run.db")
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var stdout syncBuffer
	var stderr syncBuffer
	errCh := make(chan error, 1)
	go func() {
		errCh <- runWithDeps(runCtx, []string{
			"--db_path", dbPath,
			"--listen_addr", "127.0.0.1:0",
			"--health_listen_addr", "127.0.0.1:0",
			"--v", "2",
		}, emptyLookupEnv, &stdout, &stderr, defaultListenerFactory{}, time.Now, time.Hour)
	}()

	const prefix = "The health server listens on "
	var healthAddr string
	deadline := time.Now().Add(5 * time.Second)
	for {
		logs := stderr.String()
		if idx := strings.Index(logs, prefix); idx >= 0 {
			rest := logs[idx+len(prefix):]
			if nl := strings.IndexByte(rest, '\n'); nl > 0 {
				healthAddr = strings.TrimSuffix(strings.TrimSpace(rest[:nl]), ".")
				break
			}
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("timed out waiting for health listener; stderr=%s", logs)
		}
		time.Sleep(10 * time.Millisecond)
	}

	resp, err := http.Get(fmt.Sprintf("http://%s/healthz", healthAddr))
	if err != nil {
		cancel()
		t.Fatalf("GET /healthz failed: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	closeBody(t, resp.Body)
	if err != nil {
		cancel()
		t.Fatalf("read /healthz body failed: %v", err)
	}
	if resp.StatusCode != http.StatusOK || string(body) != "ok\n" {
		cancel()
		t.Fatalf("GET /healthz = (%d, %q), want (200, \"ok\\n\")", resp.StatusCode, string(body))
	}

	headResp, err := http.Head(fmt.Sprintf("http://%s/healthz", healthAddr))
	if err != nil {
		cancel()
		t.Fatalf("HEAD /healthz failed: %v", err)
	}
	closeBody(t, headResp.Body)
	if headResp.StatusCode != http.StatusOK {
		cancel()
		t.Fatalf("HEAD /healthz status = %d, want 200", headResp.StatusCode)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("runWithDeps returned error: %v", err)
	}
}
