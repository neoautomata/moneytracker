package config

import (
	"errors"
	"flag"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func noEnv(string) (string, bool) {
	return "", false
}

func mapEnv(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func TestParseConfigSuccess(t *testing.T) {
	tempDir := t.TempDir()
	dbFile := filepath.Join(tempDir, "test.db")
	tsDir := filepath.Join(tempDir, "tsstate")
	if err := os.Mkdir(tsDir, 0755); err != nil {
		t.Fatal(err)
	}

	args := []string{
		"--db_path", dbFile,
		"--listen_mode", "tsnet",
		"--tailscale_dir", tsDir,
		"--tailscale_hostname", "custom-host",
		"--auth_header", "X-Custom-Auth",
		"--trusted_proxies", "127.0.0.1,10.0.0.0/8,::1",
		"--trusted_proxy_tags", "tag:proxy,TAG:Edge-01",
		"--timezone", "America/New_York",
		"--currency", "USD",
		"--page_title", "Family Bank",
		"--default_note_count", "30",
		"--max_note_count", "300",
		"--allowance_author", "admin",
		"--birthday_increment", "2.50",
		"--add_user", "charlie",
		"--add_admin", "diana",
		"--read_timeout", "20s",
		"--write_timeout", "25s",
		"--shutdown_timeout", "5s",
		"--v", "1",
	}

	cfg, err := Parse(args, noEnv)
	if err != nil {
		t.Fatalf("Parse unexpected error: %v", err)
	}

	if cfg.DBPath != dbFile {
		t.Errorf("DBPath = %q, want %q", cfg.DBPath, dbFile)
	}
	if cfg.ListenMode != "tsnet" {
		t.Errorf("ListenMode = %q, want %q", cfg.ListenMode, "tsnet")
	}
	if cfg.ListenAddr != ":80" {
		t.Errorf("ListenAddr = %q, want %q", cfg.ListenAddr, ":80")
	}
	if cfg.TailscaleHostname != "custom-host" {
		t.Errorf("TailscaleHostname = %q, want %q", cfg.TailscaleHostname, "custom-host")
	}
	if cfg.AuthHeader != "X-Custom-Auth" {
		t.Errorf("AuthHeader = %q, want %q", cfg.AuthHeader, "X-Custom-Auth")
	}
	if len(cfg.TrustedProxies) != 3 {
		t.Fatalf("TrustedProxies length = %d, want 3", len(cfg.TrustedProxies))
	}
	if cfg.TrustedProxies[0] != netip.MustParsePrefix("127.0.0.1/32") {
		t.Errorf("Prefix 0 = %v, want 127.0.0.1/32", cfg.TrustedProxies[0])
	}
	wantTags := []string{"tag:proxy", "tag:edge-01"}
	if !slices.Equal(cfg.TrustedProxyTags, wantTags) {
		t.Errorf("TrustedProxyTags = %v, want %v", cfg.TrustedProxyTags, wantTags)
	}
	if cfg.Timezone != "America/New_York" {
		t.Errorf("Timezone = %q, want America/New_York", cfg.Timezone)
	}
	if cfg.Currency != "USD" {
		t.Errorf("Currency = %q, want USD", cfg.Currency)
	}
	if cfg.PageTitle != "Family Bank" {
		t.Errorf("PageTitle = %q, want Family Bank", cfg.PageTitle)
	}
	if cfg.DefaultNoteCount != 30 {
		t.Errorf("DefaultNoteCount = %d, want 30", cfg.DefaultNoteCount)
	}
	if cfg.MaxNoteCount != 300 {
		t.Errorf("MaxNoteCount = %d, want 300", cfg.MaxNoteCount)
	}
	if cfg.AllowanceAuthor != "admin" {
		t.Errorf("AllowanceAuthor = %q, want admin", cfg.AllowanceAuthor)
	}
	if cfg.BirthdayAllowanceIncrement != 250 {
		t.Errorf("BirthdayAllowanceIncrement = %d, want 250", cfg.BirthdayAllowanceIncrement)
	}
	if cfg.AddUser != "charlie" {
		t.Errorf("AddUser = %q, want charlie", cfg.AddUser)
	}
	if cfg.AddAdmin != "diana" {
		t.Errorf("AddAdmin = %q, want diana", cfg.AddAdmin)
	}
	if cfg.ReadTimeout != 20*time.Second {
		t.Errorf("ReadTimeout = %v, want 20s", cfg.ReadTimeout)
	}
	if cfg.WriteTimeout != 25*time.Second {
		t.Errorf("WriteTimeout = %v, want 25s", cfg.WriteTimeout)
	}
	if cfg.ShutdownTimeout != 5*time.Second {
		t.Errorf("ShutdownTimeout = %v, want 5s", cfg.ShutdownTimeout)
	}
	if cfg.Verbose != 1 {
		t.Errorf("Verbose = %d, want 1", cfg.Verbose)
	}
}

func TestParseDefaultsAndNilLookupEnv(t *testing.T) {
	dbFile := filepath.Join(t.TempDir(), "defaults.db")

	// Set a process environment variable to verify nil lookupEnv treats all variables as unset.
	t.Setenv("MONEYTRACKER_CURRENCY", "JPY")
	t.Setenv("MONEYTRACKER_LISTEN_ADDR", "0.0.0.0:9999")

	cfg, err := Parse([]string{"--db_path", dbFile}, nil)
	if err != nil {
		t.Fatalf("Parse with nil lookupEnv failed: %v", err)
	}

	if cfg.ListenMode != "tcp" {
		t.Errorf("ListenMode = %q, want tcp", cfg.ListenMode)
	}
	if cfg.ListenAddr != "127.0.0.1:8080" {
		t.Errorf("ListenAddr = %q, want 127.0.0.1:8080", cfg.ListenAddr)
	}
	if cfg.TailscaleHostname != "mt" {
		t.Errorf("TailscaleHostname = %q, want mt", cfg.TailscaleHostname)
	}
	if cfg.AuthHeader != "X-Webauth-User" {
		t.Errorf("AuthHeader = %q, want X-Webauth-User", cfg.AuthHeader)
	}
	if cfg.Currency != "CHF" {
		t.Errorf("Currency = %q, want CHF", cfg.Currency)
	}
	if cfg.SourceCurrencies != "USD" {
		t.Errorf("SourceCurrencies = %q, want USD", cfg.SourceCurrencies)
	}
	if cfg.ReadTimeout != 15*time.Second {
		t.Errorf("ReadTimeout = %v, want 15s", cfg.ReadTimeout)
	}
	if cfg.WriteTimeout != 15*time.Second {
		t.Errorf("WriteTimeout = %v, want 15s", cfg.WriteTimeout)
	}
	if cfg.ShutdownTimeout != 10*time.Second {
		t.Errorf("ShutdownTimeout = %v, want 10s", cfg.ShutdownTimeout)
	}
}

func TestEnvPrecedence(t *testing.T) {
	tempDir := t.TempDir()
	dbFromEnv := filepath.Join(tempDir, "env.db")
	dbFromFlag := filepath.Join(tempDir, "flag.db")

	envMap := map[string]string{
		"MONEYTRACKER_DB_PATH":            dbFromEnv,
		"MONEYTRACKER_CURRENCY":           "EUR",
		"MONEYTRACKER_PAGE_TITLE":         "Env Bank",
		"MONEYTRACKER_ADD_ADMIN":          "eve",
		"MONEYTRACKER_BIRTHDAY_INCREMENT": "15.00",
	}
	lookupEnv := mapEnv(envMap)

	// CLI flags override environment variables.
	cfg, err := Parse([]string{"--db_path", dbFromFlag, "--currency", "GBP"}, lookupEnv)
	if err != nil {
		t.Fatalf("Parse error: %v", err)
	}
	if cfg.DBPath != dbFromFlag {
		t.Errorf("DBPath = %q, want flag value %q", cfg.DBPath, dbFromFlag)
	}
	if cfg.Currency != "GBP" {
		t.Errorf("Currency = %q, want flag value GBP", cfg.Currency)
	}
	if cfg.PageTitle != "Env Bank" {
		t.Errorf("PageTitle = %q, want env value Env Bank", cfg.PageTitle)
	}

	// Without flags, the parser uses environment variables.
	cfg2, err := Parse([]string{}, lookupEnv)
	if err != nil {
		t.Fatalf("Parse error: %v", err)
	}
	if cfg2.DBPath != dbFromEnv {
		t.Errorf("DBPath = %q, want env value %q", cfg2.DBPath, dbFromEnv)
	}
	if cfg2.Currency != "EUR" {
		t.Errorf("Currency = %q, want env value EUR", cfg2.Currency)
	}
	if cfg2.AddAdmin != "eve" {
		t.Errorf("AddAdmin = %q, want env value eve", cfg2.AddAdmin)
	}
	if cfg2.BirthdayAllowanceIncrement != 1500 {
		t.Errorf("BirthdayAllowanceIncrement = %d, want env value 1500", cfg2.BirthdayAllowanceIncrement)
	}
}

func TestEmptyCLIFlagOverridesEnv(t *testing.T) {
	tempDir := t.TempDir()
	validDB := filepath.Join(tempDir, "override.db")
	tsDir := filepath.Join(tempDir, "ts")
	if err := os.Mkdir(tsDir, 0750); err != nil {
		t.Fatal(err)
	}

	env := map[string]string{
		"MONEYTRACKER_DB_PATH":            validDB,
		"MONEYTRACKER_ADD_USER":           "alice",
		"MONEYTRACKER_ADD_ADMIN":          "bob",
		"MONEYTRACKER_TRUSTED_PROXIES":    "127.0.0.1,10.0.0.0/8",
		"MONEYTRACKER_TRUSTED_PROXY_TAGS": "tag:proxy,tag:edge",
		"MONEYTRACKER_SOURCE_CURRENCIES":  "USD,EUR",
		"MONEYTRACKER_TAILSCALE_DIR":      tsDir,
	}

	cfg, err := Parse([]string{
		"--add_user", "",
		"--add_admin", "",
		"--trusted_proxies", "",
		"--trusted_proxy_tags", "",
		"--source_currencies", "",
		"--tailscale_dir", "",
	}, mapEnv(env))
	if err != nil {
		t.Fatalf("Parse with empty CLI overrides failed: %v", err)
	}

	if cfg.AddUser != "" {
		t.Errorf("AddUser = %q, want empty", cfg.AddUser)
	}
	if cfg.AddAdmin != "" {
		t.Errorf("AddAdmin = %q, want empty", cfg.AddAdmin)
	}
	if len(cfg.TrustedProxies) != 0 {
		t.Errorf("TrustedProxies = %v, want empty", cfg.TrustedProxies)
	}
	if len(cfg.TrustedProxyTags) != 0 {
		t.Errorf("TrustedProxyTags = %v, want empty", cfg.TrustedProxyTags)
	}
	if cfg.SourceCurrencies != "" {
		t.Errorf("SourceCurrencies = %q, want empty", cfg.SourceCurrencies)
	}
	if cfg.TailscaleDir != "" {
		t.Errorf("TailscaleDir = %q, want empty", cfg.TailscaleDir)
	}
	if cfg.ListenMode != "tcp" {
		t.Errorf("ListenMode = %q, want tcp when tailscale_dir cleared", cfg.ListenMode)
	}

	// Empty --db_path CLI flag overrides MONEYTRACKER_DB_PATH and fails with errMissingDBPath.
	_, err = Parse([]string{"--db_path", ""}, mapEnv(env))
	if !errors.Is(err, errMissingDBPath) {
		t.Fatalf("Parse(--db_path '') err = %v, want errMissingDBPath", err)
	}
}

func TestUnexpectedPositionalArguments(t *testing.T) {
	validDB := filepath.Join(t.TempDir(), "pos.db")

	tests := []struct {
		name         string
		args         []string
		wantContains string
	}{
		{
			name:         "stray positional before flag",
			args:         []string{"--db_path", validDB, "stray", "--trusted_proxies", "127.0.0.1"},
			wantContains: "stray",
		},
		{
			name:         "trailing positional argument",
			args:         []string{"--db_path", validDB, "unexpected"},
			wantContains: "unexpected",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(tc.args, noEnv)
			if !errors.Is(err, errInvalidConfig) {
				t.Fatalf("Parse(%v) err = %v, want errInvalidConfig", tc.args, err)
			}
			if !strings.Contains(err.Error(), tc.wantContains) {
				t.Errorf("error %q does not list %q", err.Error(), tc.wantContains)
			}
		})
	}
}

func TestValidationErrors(t *testing.T) {
	tempDir := t.TempDir()
	validDB := filepath.Join(tempDir, "valid.db")
	regularTSFile := filepath.Join(tempDir, "ts_regular_file")
	if err := os.WriteFile(regularTSFile, []byte("x"), 0600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	tests := []struct {
		name    string
		args    []string
		wantErr bool
	}{
		{name: "missing db path", args: []string{}, wantErr: true},
		{name: "whitespace db path", args: []string{"--db_path", "   "}, wantErr: true},
		{name: "padded db path", args: []string{"--db_path", " " + validDB + " "}, wantErr: true},
		{name: "db path is a directory", args: []string{"--db_path", tempDir}, wantErr: true},
		{name: "db path has nul byte", args: []string{"--db_path", "test\x00.db"}, wantErr: true},
		{name: "tsnet without tailscale_dir", args: []string{"--db_path", validDB, "--listen_mode", "tsnet"}, wantErr: true},
		{name: "whitespace tailscale_dir", args: []string{"--db_path", validDB, "--tailscale_dir", "   "}, wantErr: true},
		{name: "padded tailscale_dir", args: []string{"--db_path", validDB, "--tailscale_dir", " " + tempDir + " "}, wantErr: true},
		{name: "tailscale_dir is regular file", args: []string{"--db_path", validDB, "--listen_mode", "tsnet", "--tailscale_dir", regularTSFile}, wantErr: true},
		{name: "invalid listen mode", args: []string{"--db_path", validDB, "--listen_mode", "udp"}, wantErr: true},
		{name: "invalid auth header", args: []string{"--db_path", validDB, "--auth_header", "Bad Header:"}, wantErr: true},
		{name: "invalid trusted proxy", args: []string{"--db_path", validDB, "--trusted_proxies", "not-an-ip"}, wantErr: true},
		{name: "whitespace trusted proxies", args: []string{"--db_path", validDB, "--trusted_proxies", "   "}, wantErr: true},
		{name: "comma only trusted proxies", args: []string{"--db_path", validDB, "--trusted_proxies", ","}, wantErr: true},
		{name: "spaces and comma trusted proxies", args: []string{"--db_path", validDB, "--trusted_proxies", " , "}, wantErr: true},
		{name: "trailing comma trusted proxies", args: []string{"--db_path", validDB, "--trusted_proxies", "127.0.0.1,"}, wantErr: true},
		{name: "empty middle item trusted proxies", args: []string{"--db_path", validDB, "--trusted_proxies", "127.0.0.1,,10.0.0.0/8"}, wantErr: true},
		{name: "invalid timezone", args: []string{"--db_path", validDB, "--timezone", "Mars/Crater"}, wantErr: true},
		{name: "whitespace timezone", args: []string{"--db_path", validDB, "--timezone", "   "}, wantErr: true},
		{name: "whitespace currency", args: []string{"--db_path", validDB, "--currency", "   "}, wantErr: true},
		{name: "whitespace page_title", args: []string{"--db_path", validDB, "--page_title", "   "}, wantErr: true},
		{name: "whitespace allowance_author", args: []string{"--db_path", validDB, "--allowance_author", "   "}, wantErr: true},
		{name: "padded currency", args: []string{"--db_path", validDB, "--currency", " CHF "}, wantErr: true},
		{name: "padded page_title", args: []string{"--db_path", validDB, "--page_title", " Money Tracker "}, wantErr: true},
		{name: "padded allowance_author", args: []string{"--db_path", validDB, "--allowance_author", " system "}, wantErr: true},
		{name: "zero default note count", args: []string{"--db_path", validDB, "--default_note_count", "0"}, wantErr: true},
		{name: "max less than default", args: []string{"--db_path", validDB, "--default_note_count", "50", "--max_note_count", "20"}, wantErr: true},
		{name: "max exceeds 10000", args: []string{"--db_path", validDB, "--max_note_count", "10001"}, wantErr: true},
		{name: "invalid add_user", args: []string{"--db_path", validDB, "--add_user", " bad_user "}, wantErr: true},
		{name: "invalid add_admin", args: []string{"--db_path", validDB, "--add_admin", " bad_admin "}, wantErr: true},
		{name: "zero read timeout", args: []string{"--db_path", validDB, "--read_timeout", "0s"}, wantErr: true},
		{name: "invalid read timeout", args: []string{"--db_path", validDB, "--read_timeout", "not-a-duration"}, wantErr: true},
		{name: "zero write timeout", args: []string{"--db_path", validDB, "--write_timeout", "0s"}, wantErr: true},
		{name: "negative write timeout", args: []string{"--db_path", validDB, "--write_timeout", "-5s"}, wantErr: true},
		{name: "zero shutdown timeout", args: []string{"--db_path", validDB, "--shutdown_timeout", "0s"}, wantErr: true},
		{name: "negative shutdown timeout", args: []string{"--db_path", validDB, "--shutdown_timeout", "-1s"}, wantErr: true},
		{name: "negative verbose", args: []string{"--db_path", validDB, "--v", "-1"}, wantErr: true},
		{name: "verbose above 2", args: []string{"--db_path", validDB, "--v", "3"}, wantErr: true},
		{name: "negative birthday increment", args: []string{"--db_path", validDB, "--birthday_increment", "-1.00"}, wantErr: true},
		{name: "invalid birthday increment format", args: []string{"--db_path", validDB, "--birthday_increment", "abc"}, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(tc.args, noEnv)
			if tc.wantErr && err == nil {
				t.Fatalf("Parse(%v) expected error, got nil", tc.args)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("Parse(%v) unexpected error: %v", tc.args, err)
			}
		})
	}

	// Check consistent verbosity level wording in error message.
	_, err := Parse([]string{"--db_path", validDB, "--v", "3"}, noEnv)
	if err == nil || !strings.Contains(err.Error(), "verbosity level") {
		t.Errorf("invalid --v error = %v, want verbosity level", err)
	}
}

func TestListenAddrValidation(t *testing.T) {
	validDB := filepath.Join(t.TempDir(), "listen.db")

	validCases := []string{
		"127.0.0.1:8080",
		":80",
		":0",
		"127.0.0.1:65535",
		"[::1]:8080",
		"localhost:http",
	}
	for _, addr := range validCases {
		t.Run("valid_"+addr, func(t *testing.T) {
			cfg, err := Parse([]string{"--db_path", validDB, "--listen_addr", addr}, noEnv)
			if err != nil {
				t.Fatalf("Parse(--listen_addr %q) unexpected error: %v", addr, err)
			}
			if cfg.ListenAddr != addr {
				t.Errorf("ListenAddr = %q, want %q", cfg.ListenAddr, addr)
			}
		})
	}

	invalidCases := []struct {
		name string
		addr string
	}{
		{name: "empty", addr: ""},
		{name: "spaces only", addr: "   "},
		{name: "leading space", addr: " 127.0.0.1:8080"},
		{name: "trailing space", addr: "127.0.0.1:8080 "},
		{name: "space in port", addr: "127.0.0.1: 8080"},
		{name: "space in host", addr: "bad host:8080"},
		{name: "missing port", addr: "127.0.0.1"},
		{name: "empty port", addr: "127.0.0.1:"},
		{name: "port above 65535", addr: ":65536"},
		{name: "negative port", addr: ":-1"},
		{name: "plus sign port", addr: ":+80"},
		{name: "unknown service port", addr: ":not-a-valid-port"},
		{name: "unbracketed ipv6", addr: "::1:8080"},
	}
	for _, tc := range invalidCases {
		t.Run("invalid_"+tc.name, func(t *testing.T) {
			_, err := Parse([]string{"--db_path", validDB, "--listen_addr", tc.addr}, noEnv)
			if !errors.Is(err, errInvalidConfig) {
				t.Fatalf("Parse(--listen_addr %q) err = %v, want errInvalidConfig", tc.addr, err)
			}
		})
	}
}

func TestTailscaleHostnameValidation(t *testing.T) {
	validDB := filepath.Join(t.TempDir(), "tshost.db")

	validCases := []string{
		"mt",
		"a",
		"1",
		"my-host-01",
		strings.Repeat("a", 63),
	}
	for _, host := range validCases {
		t.Run("valid_"+host, func(t *testing.T) {
			cfg, err := Parse([]string{"--db_path", validDB, "--tailscale_hostname", host}, noEnv)
			if err != nil {
				t.Fatalf("Parse(--tailscale_hostname %q) unexpected error: %v", host, err)
			}
			if cfg.TailscaleHostname != host {
				t.Errorf("TailscaleHostname = %q, want %q", cfg.TailscaleHostname, host)
			}
		})
	}

	invalidCases := []struct {
		name string
		host string
	}{
		{name: "empty", host: ""},
		{name: "spaces only", host: "   "},
		{name: "leading space", host: " mt"},
		{name: "trailing space", host: "mt "},
		{name: "internal space", host: "my host"},
		{name: "leading hyphen", host: "-mt"},
		{name: "trailing hyphen", host: "mt-"},
		{name: "single hyphen", host: "-"},
		{name: "exceeds 63 chars", host: strings.Repeat("a", 64)},
		{name: "contains dot", host: "mt.local"},
		{name: "contains underscore", host: "mt_1"},
		{name: "non-ascii", host: "mü"},
	}
	for _, tc := range invalidCases {
		t.Run("invalid_"+tc.name, func(t *testing.T) {
			_, err := Parse([]string{"--db_path", validDB, "--tailscale_hostname", tc.host}, noEnv)
			if !errors.Is(err, errInvalidConfig) {
				t.Fatalf("Parse(--tailscale_hostname %q) err = %v, want errInvalidConfig", tc.host, err)
			}
		})
	}
}

func TestAuthHeaderValidation(t *testing.T) {
	validDB := filepath.Join(t.TempDir(), "auth.db")

	// Valid RFC 9110 tokens canonicalize and succeed.
	validHeaders := []struct {
		raw  string
		want string
	}{
		{raw: "x-webauth-user", want: "X-Webauth-User"},
		{raw: "Remote-User", want: "Remote-User"},
		{raw: "X-Auth_User.1", want: "X-Auth_user.1"},
		{raw: "X-Token!#$%&'*+-.^_`|~", want: "X-Token!#$%&'*+-.^_`|~"},
	}
	for _, tc := range validHeaders {
		t.Run("valid_"+tc.raw, func(t *testing.T) {
			cfg, err := Parse([]string{"--db_path", validDB, "--auth_header", tc.raw}, noEnv)
			if err != nil {
				t.Fatalf("Parse(--auth_header %q) unexpected error: %v", tc.raw, err)
			}
			if cfg.AuthHeader != tc.want {
				t.Errorf("AuthHeader = %q, want %q", cfg.AuthHeader, tc.want)
			}
		})
	}

	// Reject empty, padded, control/non-ASCII, and every RFC 9110 delimiter.
	delimiters := `()<>@,;:\"/[]?={}`
	invalidTokens := []string{
		"",
		"   ",
		" X-Webauth-User",
		"X-Webauth-User ",
		" X-Webauth-User ",
		"X-Auth User",
		"X-Auth\tUser",
		"X-Auth\nUser",
		"X-Auth\x7fUser",
		"X-Üser",
	}
	for i := 0; i < len(delimiters); i++ {
		invalidTokens = append(invalidTokens, "X-Auth"+string(delimiters[i])+"User")
	}
	for _, hdr := range invalidTokens {
		t.Run("invalid_token_"+hdr, func(t *testing.T) {
			_, err := Parse([]string{"--db_path", validDB, "--auth_header", hdr}, noEnv)
			if !errors.Is(err, errInvalidConfig) {
				t.Fatalf("Parse(--auth_header %q) err = %v, want errInvalidConfig", hdr, err)
			}
		})
	}

	// Reject all forbidden standard non-identity HTTP headers (case-insensitive).
	forbiddenCases := []string{
		"Host", "host", "HOST",
		"Cookie", "cookie",
		"User-Agent", "user-agent",
		"Accept", "ACCEPT",
		"Content-Type", "content-type",
		"Content-Length", "content-length",
		"Transfer-Encoding", "transfer-encoding",
		"Connection", "connection",
		"Origin", "origin",
		"Referer", "referer",
		"Sec-Fetch-Site", "sec-fetch-site",
		"X-Forwarded-For", "x-forwarded-for",
		"Authorization", "authorization",
	}
	for _, hdr := range forbiddenCases {
		t.Run("forbidden_"+hdr, func(t *testing.T) {
			_, err := Parse([]string{"--db_path", validDB, "--auth_header", hdr}, noEnv)
			if !errors.Is(err, errInvalidConfig) {
				t.Fatalf("Parse(--auth_header %q) err = %v, want errInvalidConfig", hdr, err)
			}
		})
	}
}

func TestDurationBounds(t *testing.T) {
	validDB := filepath.Join(t.TempDir(), "dur.db")

	validCases := []struct {
		flag string
		val  string
		want time.Duration
	}{
		{flag: "--read_timeout", val: "100ms", want: 100 * time.Millisecond},
		{flag: "--read_timeout", val: "1h", want: time.Hour},
		{flag: "--write_timeout", val: "100ms", want: 100 * time.Millisecond},
		{flag: "--write_timeout", val: "1h", want: time.Hour},
		{flag: "--shutdown_timeout", val: "100ms", want: 100 * time.Millisecond},
		{flag: "--shutdown_timeout", val: "1h", want: time.Hour},
		{flag: "--fx_cache_ttl", val: "1s", want: time.Second},
		{flag: "--fx_cache_ttl", val: "168h", want: 168 * time.Hour},
	}
	for _, tc := range validCases {
		t.Run("valid_"+tc.flag+"_"+tc.val, func(t *testing.T) {
			cfg, err := Parse([]string{"--db_path", validDB, tc.flag, tc.val}, noEnv)
			if err != nil {
				t.Fatalf("Parse(%s %s) unexpected error: %v", tc.flag, tc.val, err)
			}
			var got time.Duration
			switch tc.flag {
			case "--read_timeout":
				got = cfg.ReadTimeout
			case "--write_timeout":
				got = cfg.WriteTimeout
			case "--shutdown_timeout":
				got = cfg.ShutdownTimeout
			case "--fx_cache_ttl":
				got = cfg.FXCacheTTL
			}
			if got != tc.want {
				t.Errorf("%s = %v, want %v", tc.flag, got, tc.want)
			}
		})
	}

	invalidCases := []struct {
		flag string
		val  string
	}{
		{flag: "--read_timeout", val: "99ms"},
		{flag: "--read_timeout", val: "1h1ns"},
		{flag: "--read_timeout", val: " 15s "},
		{flag: "--read_timeout", val: ""},
		{flag: "--write_timeout", val: "99ms"},
		{flag: "--write_timeout", val: "1h1s"},
		{flag: "--shutdown_timeout", val: "99ms"},
		{flag: "--shutdown_timeout", val: "1h1s"},
		{flag: "--fx_cache_ttl", val: "999ms"},
		{flag: "--fx_cache_ttl", val: "168h1s"},
		{flag: "--fx_cache_ttl", val: " 1h"},
		{flag: "--fx_cache_ttl", val: ""},
	}
	for _, tc := range invalidCases {
		t.Run("invalid_"+tc.flag+"_"+tc.val, func(t *testing.T) {
			_, err := Parse([]string{"--db_path", validDB, tc.flag, tc.val}, noEnv)
			if !errors.Is(err, errInvalidConfig) {
				t.Fatalf("Parse(%s %q) err = %v, want errInvalidConfig", tc.flag, tc.val, err)
			}
		})
	}
}

func TestHelpFlag(t *testing.T) {
	_, err := Parse([]string{"--help"}, noEnv)
	if !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("Parse(--help) expected flag.ErrHelp, got %v", err)
	}

	usage := Usage()
	if len(usage) == 0 {
		t.Fatal("Usage() returned empty string")
	}

	wantSubstrings := []string{
		"(default: tcp, or tsnet with --tailscale_dir)",
		"127.0.0.1:8080 for tcp, :80 for tsnet",
		"URL of the exchange rate API",
		"trusted proxy IPs or CIDRs",
		"--trusted_proxy_tags",
		"MONEYTRACKER_TRUSTED_PROXY_TAGS",
		"ISO 4217",
		"Birthday allowance increment (default: 0.00)",
		"Name of the HTTP authentication header (default: X-Webauth-User)",
		"Maximum number of notes that a query permits (default: 500)",
		"Logging verbosity level from 0 to 2 (default: 0)",
	}
	for _, want := range wantSubstrings {
		if !strings.Contains(usage, want) {
			t.Errorf("Usage() missing %q:\n%s", want, usage)
		}
	}

	if strings.Contains(usage, "Birthday allowance increment amount") {
		t.Errorf("Usage() still contains noun cluster amount: %s", usage)
	}
	if strings.Contains(usage, "Exchange rate API endpoint URL") {
		t.Errorf("Usage() still contains old FX API phrasing: %s", usage)
	}

	// Ensure every defined flag in flagSpecs appears in Usage().
	for _, spec := range flagSpecs {
		if !strings.Contains(usage, "--"+spec.name+" "+spec.typeName) {
			t.Errorf("Usage() missing flag --%s %s", spec.name, spec.typeName)
		}
	}
}

func TestMissingDBPathError(t *testing.T) {
	_, err := Parse([]string{}, noEnv)
	if !errors.Is(err, errMissingDBPath) {
		t.Fatalf("Parse expected errMissingDBPath, got %v", err)
	}
	if errMissingDBPath.Error() != "specify a database path" {
		t.Fatalf("errMissingDBPath = %q, want specify a database path", errMissingDBPath.Error())
	}
}

func TestCanonicalizePathSymlinksAndEdgeCases(t *testing.T) {
	tempDir := t.TempDir()
	realTempDir, err := filepath.EvalSymlinks(tempDir)
	if err != nil {
		t.Fatalf("EvalSymlinks failed: %v", err)
	}

	// Create a valid file target and a symlink for db_path.
	realDB := filepath.Join(realTempDir, "real.db")
	if err := os.WriteFile(realDB, []byte{}, 0600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	dbLink := filepath.Join(realTempDir, "link.db")
	if err := os.Symlink(realDB, dbLink); err != nil {
		t.Fatalf("Symlink failed: %v", err)
	}

	// Create a valid directory target and a symlink for tailscale_dir.
	realTSDir := filepath.Join(realTempDir, "real_ts")
	if err := os.Mkdir(realTSDir, 0750); err != nil {
		t.Fatalf("Mkdir failed: %v", err)
	}
	tsLink := filepath.Join(realTempDir, "link_ts")
	if err := os.Symlink(realTSDir, tsLink); err != nil {
		t.Fatalf("Symlink failed: %v", err)
	}

	// Reject a symlink on --db_path even when it points to a regular file.
	_, err = Parse([]string{"--db_path", dbLink}, noEnv)
	if !errors.Is(err, errInvalidConfig) || !strings.Contains(err.Error(), "the database path cannot use a symlink") {
		t.Fatalf("expected symlink rejection error for db_path, got %v", err)
	}

	// Resolve a symlinked parent directory containing a regular database file.
	realSubDB := filepath.Join(realTSDir, "existing.db")
	if err := os.WriteFile(realSubDB, []byte{}, 0600); err != nil {
		t.Fatalf("WriteFile realSubDB failed: %v", err)
	}
	dbUnderSymlinkParent := filepath.Join(tsLink, "existing.db")
	cfg, err := Parse([]string{"--db_path", dbUnderSymlinkParent, "--tailscale_dir", tsLink}, noEnv)
	if err != nil {
		t.Fatalf("Parse with symlinked parent directory failed: %v", err)
	}
	if cfg.DBPath != realSubDB {
		t.Errorf("DBPath = %q, want %q", cfg.DBPath, realSubDB)
	}
	if cfg.TailscaleDir != realTSDir {
		t.Errorf("TailscaleDir = %q, want %q", cfg.TailscaleDir, realTSDir)
	}

	// Reject a symlinked database file inside a symlinked parent directory.
	subDBLink := filepath.Join(realTSDir, "sub_link.db")
	if err := os.Symlink(realSubDB, subDBLink); err != nil {
		t.Fatalf("Symlink subDBLink failed: %v", err)
	}
	_, err = Parse([]string{"--db_path", filepath.Join(tsLink, "sub_link.db")}, noEnv)
	if !errors.Is(err, errInvalidConfig) || !strings.Contains(err.Error(), "the database path cannot use a symlink") {
		t.Fatalf("expected symlink rejection error for symlinked db under symlinked parent, got %v", err)
	}

	// Single-level nonexistent child under a symlinked parent resolves cleanly.
	newUnderSymlink := filepath.Join(tsLink, "child.db")
	resolvedParentPath, err := canonicalizePath(newUnderSymlink, false)
	if err != nil {
		t.Fatalf("canonicalizePath under symlinked parent failed: %v", err)
	}
	wantParentResolved := filepath.Join(realTSDir, "child.db")
	if resolvedParentPath != wantParentResolved {
		t.Errorf("resolvedParentPath = %q, want %q", resolvedParentPath, wantParentResolved)
	}

	// Multi-level nonexistent child under a symlinked ancestor resolves cleanly.
	multiLevelPath := filepath.Join(tsLink, "nested", "deeper", "app.db")
	resolvedMulti, err := canonicalizePath(multiLevelPath, false)
	if err != nil {
		t.Fatalf("canonicalizePath multi-level under symlink failed: %v", err)
	}
	wantMulti := filepath.Join(realTSDir, "nested", "deeper", "app.db")
	if resolvedMulti != wantMulti {
		t.Errorf("resolvedMulti = %q, want %q", resolvedMulti, wantMulti)
	}

	// A dangling symlink for db_path fails immediately.
	danglingDB := filepath.Join(realTempDir, "dangling.db")
	if err := os.Symlink(filepath.Join(realTempDir, "missing.db"), danglingDB); err != nil {
		t.Fatalf("Symlink dangling db failed: %v", err)
	}
	_, err = Parse([]string{"--db_path", danglingDB}, noEnv)
	if !errors.Is(err, errInvalidConfig) || !strings.Contains(err.Error(), "the database path cannot use a symlink") {
		t.Fatalf("expected symlink rejection error for dangling db_path, got %v", err)
	}

	// A dangling symlink for tailscale_dir fails immediately.
	danglingTS := filepath.Join(realTempDir, "dangling_ts")
	if err := os.Symlink(filepath.Join(realTempDir, "missing_ts"), danglingTS); err != nil {
		t.Fatalf("Symlink dangling ts failed: %v", err)
	}
	_, err = Parse([]string{"--db_path", realDB, "--tailscale_dir", danglingTS}, noEnv)
	if !errors.Is(err, errInvalidConfig) || !strings.Contains(err.Error(), "dangling symlink") {
		t.Fatalf("expected dangling symlink error for tailscale_dir, got %v", err)
	}

	// Multi-level dangling symlink ancestor fails immediately.
	multiDangling := filepath.Join(danglingTS, "a", "b", "app.db")
	_, err = Parse([]string{"--db_path", multiDangling}, noEnv)
	if !errors.Is(err, errInvalidConfig) || !strings.Contains(err.Error(), "dangling symlink") {
		t.Fatalf("expected dangling symlink error for multi-level ancestor, got %v", err)
	}

	// Non-directory ancestor (regular file used as parent directory) fails instead of succeeding.
	fileAncestor := filepath.Join(realDB, "app.db")
	_, err = Parse([]string{"--db_path", fileAncestor}, noEnv)
	if !errors.Is(err, errInvalidConfig) {
		t.Fatalf("expected errInvalidConfig for non-directory ancestor %q, got %v", fileAncestor, err)
	}
	deepFileAncestor := filepath.Join(realDB, "sub", "app.db")
	_, err = Parse([]string{"--db_path", deepFileAncestor}, noEnv)
	if !errors.Is(err, errInvalidConfig) {
		t.Fatalf("expected errInvalidConfig for deep non-directory ancestor %q, got %v", deepFileAncestor, err)
	}

	// Symlink loop returns an error instead of being swallowed.
	loopA := filepath.Join(realTempDir, "loop_a")
	loopB := filepath.Join(realTempDir, "loop_b")
	if err := os.Symlink(loopB, loopA); err != nil {
		t.Fatalf("Symlink loopA failed: %v", err)
	}
	if err := os.Symlink(loopA, loopB); err != nil {
		t.Fatalf("Symlink loopB failed: %v", err)
	}
	_, err = Parse([]string{"--db_path", loopA}, noEnv)
	if !errors.Is(err, errInvalidConfig) {
		t.Fatalf("expected errInvalidConfig for symlink loop, got %v", err)
	}

	// Non-regular file (FIFO) is rejected for both db_path and tailscale_dir.
	fifoPath := filepath.Join(realTempDir, "test.fifo")
	if err := syscall.Mkfifo(fifoPath, 0600); err != nil {
		t.Fatalf("Mkfifo failed: %v", err)
	}
	_, err = Parse([]string{"--db_path", fifoPath}, noEnv)
	if !errors.Is(err, errInvalidConfig) || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("expected regular file error for FIFO db_path, got %v", err)
	}
	_, err = Parse([]string{"--db_path", realDB, "--tailscale_dir", fifoPath}, noEnv)
	if !errors.Is(err, errInvalidConfig) || !strings.Contains(err.Error(), "directory") {
		t.Fatalf("expected directory error for FIFO tailscale_dir, got %v", err)
	}

	// Unreadable parent directory (EACCES) fails closed when running as non-root.
	if os.Geteuid() != 0 {
		noAccessDir := filepath.Join(realTempDir, "noaccess")
		if err := os.Mkdir(noAccessDir, 0700); err != nil {
			t.Fatalf("Mkdir noaccess failed: %v", err)
		}
		if err := os.Chmod(noAccessDir, 0000); err != nil {
			t.Fatalf("Chmod 0000 failed: %v", err)
		}
		t.Cleanup(func() {
			_ = os.Chmod(noAccessDir, 0700)
		})
		_, err = Parse([]string{"--db_path", filepath.Join(noAccessDir, "app.db")}, noEnv)
		if !errors.Is(err, errInvalidConfig) {
			t.Fatalf("expected errInvalidConfig for EACCES parent, got %v", err)
		}
	}
}

func TestTrustedProxiesNormalizationAndRejection(t *testing.T) {
	tempDir := t.TempDir()
	dbFile := filepath.Join(tempDir, "proxies.db")

	// Parse single IPv4-mapped IPv6 addresses, unmasked CIDRs, and >=96-bit IPv4-mapped CIDRs.
	args := []string{
		"--db_path", dbFile,
		"--trusted_proxies", "::ffff:127.0.0.1,::ffff:10.0.0.5/104,::ffff:192.168.1.5/128,::ffff:0.0.0.0/96,10.0.0.5/8,2001:db8::1/32",
	}
	cfg, err := Parse(args, noEnv)
	if err != nil {
		t.Fatalf("Parse unexpected error: %v", err)
	}
	if len(cfg.TrustedProxies) != 6 {
		t.Fatalf("TrustedProxies length = %d, want 6", len(cfg.TrustedProxies))
	}

	wantPrefixes := []netip.Prefix{
		netip.MustParsePrefix("127.0.0.1/32"),
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("192.168.1.5/32"),
		netip.MustParsePrefix("0.0.0.0/0"),
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("2001:db8::/32"),
	}
	for i, want := range wantPrefixes {
		if cfg.TrustedProxies[i] != want {
			t.Errorf("TrustedProxies[%d] = %v, want %v", i, cfg.TrustedProxies[i], want)
		}
	}

	// Check that unmapped IPv4 client addresses match the parsed prefixes.
	if !cfg.TrustedProxies[0].Contains(netip.MustParseAddr("127.0.0.1")) {
		t.Errorf("%v does not contain 127.0.0.1", cfg.TrustedProxies[0])
	}
	if cfg.TrustedProxies[0].Contains(netip.MustParseAddr("127.0.0.2")) {
		t.Errorf("%v unexpectedly contains 127.0.0.2", cfg.TrustedProxies[0])
	}
	if !cfg.TrustedProxies[1].Contains(netip.MustParseAddr("10.42.0.1")) {
		t.Errorf("%v does not contain 10.42.0.1", cfg.TrustedProxies[1])
	}
	if cfg.TrustedProxies[1].Contains(netip.MustParseAddr("11.0.0.1")) {
		t.Errorf("%v unexpectedly contains 11.0.0.1", cfg.TrustedProxies[1])
	}

	// Reject IPv6 zone IDs, <96-bit IPv4-mapped IPv6 prefixes, and malformed CIDR masks.
	invalidProxies := []string{
		"fe80::1%eth0",
		"fe80::1%eth0/64",
		"::ffff:0.0.0.0/64",
		"::ffff:0.0.0.0/95",
		"::ffff:127.0.0.1/0",
		"::ffff:10.0.0.0/129",
	}
	for _, proxy := range invalidProxies {
		t.Run("reject_"+proxy, func(t *testing.T) {
			if _, err := Parse([]string{"--db_path", dbFile, "--trusted_proxies", proxy}, noEnv); !errors.Is(err, errInvalidConfig) {
				t.Fatalf("Parse(--trusted_proxies %q) err = %v, want errInvalidConfig", proxy, err)
			}
		})
	}
}

func TestWhitespaceConfigRejectionFromEnvAndFlags(t *testing.T) {
	validDB := filepath.Join(t.TempDir(), "valid.db")

	tests := []struct {
		name    string
		args    []string
		env     map[string]string
		wantErr error
	}{
		{
			name:    "whitespace db_path flag returns errMissingDBPath",
			args:    []string{"--db_path", "   "},
			wantErr: errMissingDBPath,
		},
		{
			name:    "whitespace db_path env returns errMissingDBPath",
			args:    []string{},
			env:     map[string]string{"MONEYTRACKER_DB_PATH": "\t \n"},
			wantErr: errMissingDBPath,
		},
		{
			name:    "whitespace tailscale_dir flag returns errInvalidConfig",
			args:    []string{"--db_path", validDB, "--tailscale_dir", "   "},
			wantErr: errInvalidConfig,
		},
		{
			name:    "whitespace tailscale_dir env returns errInvalidConfig",
			args:    []string{"--db_path", validDB},
			env:     map[string]string{"MONEYTRACKER_TAILSCALE_DIR": "   "},
			wantErr: errInvalidConfig,
		},
		{
			name:    "whitespace trusted_proxies env returns errInvalidConfig",
			args:    []string{"--db_path", validDB},
			env:     map[string]string{"MONEYTRACKER_TRUSTED_PROXIES": "   "},
			wantErr: errInvalidConfig,
		},
		{
			name:    "comma-only trusted_proxies flag returns errInvalidConfig",
			args:    []string{"--db_path", validDB, "--trusted_proxies", " , "},
			wantErr: errInvalidConfig,
		},
		{
			name:    "trailing-comma trusted_proxies flag returns errInvalidConfig",
			args:    []string{"--db_path", validDB, "--trusted_proxies", "127.0.0.1,"},
			wantErr: errInvalidConfig,
		},
		{
			name:    "whitespace currency flag returns errInvalidConfig",
			args:    []string{"--db_path", validDB, "--currency", "   "},
			wantErr: errInvalidConfig,
		},
		{
			name:    "whitespace page_title flag returns errInvalidConfig",
			args:    []string{"--db_path", validDB, "--page_title", "   "},
			wantErr: errInvalidConfig,
		},
		{
			name:    "whitespace allowance_author flag returns errInvalidConfig",
			args:    []string{"--db_path", validDB, "--allowance_author", "   "},
			wantErr: errInvalidConfig,
		},
		{
			name:    "whitespace currency env returns errInvalidConfig",
			args:    []string{"--db_path", validDB},
			env:     map[string]string{"MONEYTRACKER_CURRENCY": "   "},
			wantErr: errInvalidConfig,
		},
		{
			name:    "whitespace page_title env returns errInvalidConfig",
			args:    []string{"--db_path", validDB},
			env:     map[string]string{"MONEYTRACKER_PAGE_TITLE": "   "},
			wantErr: errInvalidConfig,
		},
		{
			name:    "whitespace allowance_author env returns errInvalidConfig",
			args:    []string{"--db_path", validDB},
			env:     map[string]string{"MONEYTRACKER_ALLOWANCE_AUTHOR": "   "},
			wantErr: errInvalidConfig,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(tc.args, mapEnv(tc.env))
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Parse(%v) err = %v, want %v", tc.args, err, tc.wantErr)
			}
		})
	}
}

func TestSourceCurrenciesAndFXConfig(t *testing.T) {
	validDB := filepath.Join(t.TempDir(), "fx.db")

	// Defaults enable USD conversion with Frankfurter API and 1h TTL for ISO 4217 currency.
	cfg, err := Parse([]string{"--db_path", validDB}, noEnv)
	if err != nil {
		t.Fatalf("Parse defaults error: %v", err)
	}
	if cfg.SourceCurrencies != "USD" {
		t.Errorf("default SourceCurrencies = %q, want USD", cfg.SourceCurrencies)
	}
	if cfg.FXAPIURL != "https://api.frankfurter.dev/v1/latest" {
		t.Errorf("default FXAPIURL = %q, want Frankfurter URL", cfg.FXAPIURL)
	}
	if cfg.FXCacheTTL != time.Hour {
		t.Errorf("default FXCacheTTL = %v, want 1h", cfg.FXCacheTTL)
	}

	// Explicit empty CLI flag disables source currencies.
	cfgDisabled, err := Parse([]string{"--db_path", validDB, "--source_currencies", ""}, noEnv)
	if err != nil {
		t.Fatalf("Parse disabled source_currencies error: %v", err)
	}
	if cfgDisabled.SourceCurrencies != "" {
		t.Errorf("disabled SourceCurrencies = %q, want empty", cfgDisabled.SourceCurrencies)
	}

	// Explicit empty MONEYTRACKER_SOURCE_CURRENCIES env var disables source currencies.
	cfgEnvDisabled, err := Parse([]string{"--db_path", validDB}, mapEnv(map[string]string{
		"MONEYTRACKER_SOURCE_CURRENCIES": "",
	}))
	if err != nil {
		t.Fatalf("Parse env disabled source_currencies error: %v", err)
	}
	if cfgEnvDisabled.SourceCurrencies != "" {
		t.Errorf("env disabled SourceCurrencies = %q, want empty", cfgEnvDisabled.SourceCurrencies)
	}

	// Non-ISO currency symbol succeeds with smart default (empty source currencies).
	cfgSymbol, err := Parse([]string{"--db_path", validDB, "--currency", "$"}, noEnv)
	if err != nil {
		t.Fatalf("Parse --currency $ failed: %v", err)
	}
	if cfgSymbol.Currency != "$" {
		t.Errorf("Currency = %q, want $", cfgSymbol.Currency)
	}
	if cfgSymbol.SourceCurrencies != "" {
		t.Errorf("SourceCurrencies for $ = %q, want empty", cfgSymbol.SourceCurrencies)
	}

	// Non-ISO currency symbol fails when source_currencies is explicitly passed via CLI or env.
	if _, err := Parse([]string{"--db_path", validDB, "--currency", "$", "--source_currencies", "USD"}, noEnv); !errors.Is(err, errInvalidConfig) {
		t.Errorf("Parse(--currency $, --source_currencies USD) err = %v, want errInvalidConfig", err)
	}
	if _, err := Parse([]string{"--db_path", validDB, "--currency", "$"}, mapEnv(map[string]string{
		"MONEYTRACKER_SOURCE_CURRENCIES": "USD",
	})); !errors.Is(err, errInvalidConfig) {
		t.Errorf("Parse(--currency $ with env USD) err = %v, want errInvalidConfig", err)
	}

	// Environment variables configure multiple source currencies and FX options.
	env := map[string]string{
		"MONEYTRACKER_DB_PATH":           validDB,
		"MONEYTRACKER_SOURCE_CURRENCIES": "usd, eur, gbp",
		"MONEYTRACKER_FX_API_URL":        "http://127.0.0.1:9000/latest",
		"MONEYTRACKER_FX_CACHE_TTL":      "30m",
	}
	cfgEnv, err := Parse([]string{}, mapEnv(env))
	if err != nil {
		t.Fatalf("Parse env FX error: %v", err)
	}
	if cfgEnv.SourceCurrencies != "USD,EUR,GBP" {
		t.Errorf("env SourceCurrencies = %q, want USD,EUR,GBP", cfgEnv.SourceCurrencies)
	}
	if cfgEnv.FXAPIURL != "http://127.0.0.1:9000/latest" {
		t.Errorf("env FXAPIURL = %q, want http://127.0.0.1:9000/latest", cfgEnv.FXAPIURL)
	}
	if cfgEnv.FXCacheTTL != 30*time.Minute {
		t.Errorf("env FXCacheTTL = %v, want 30m", cfgEnv.FXCacheTTL)
	}

	// Reject invalid source currencies and FX options.
	invalidCases := [][]string{
		{"--db_path", validDB, "--source_currencies", "   "},
		{"--db_path", validDB, "--source_currencies", "US"},
		{"--db_path", validDB, "--source_currencies", "USD,USD"},
		{"--db_path", validDB, "--fx_api_url", "ftp://example.com/rates"},
		{"--db_path", validDB, "--fx_api_url", "not-a-url"},
		{"--db_path", validDB, "--fx_api_url", "http://:8080/latest"},
		{"--db_path", validDB, "--fx_api_url", "https:///v1/latest"},
		{"--db_path", validDB, "--fx_api_url", "https://user:pass@example.com/v1"},
		{"--db_path", validDB, "--fx_api_url", "https://user@example.com/v1"},
		{"--db_path", validDB, "--fx_api_url", "https://example.com/v1#frag"},
		{"--db_path", validDB, "--fx_api_url", "https://example.com/v1#"},
		{"--db_path", validDB, "--fx_api_url", "https://example.com/v1?base=USD"},
		{"--db_path", validDB, "--fx_api_url", "https://example.com/v1?"},
		{"--db_path", validDB, "--fx_api_url", "http:opaque/path"},
		{"--db_path", validDB, "--fx_api_url", " https://example.com/v1"},
		{"--db_path", validDB, "--fx_api_url", "https://example.com/v1 "},
		{"--db_path", validDB, "--fx_cache_ttl", "0s"},
		{"--db_path", validDB, "--fx_cache_ttl", "-5m"},
	}
	for _, args := range invalidCases {
		if _, err := Parse(args, noEnv); !errors.Is(err, errInvalidConfig) {
			t.Errorf("Parse(%v) err = %v, want errInvalidConfig", args, err)
		}
	}
}

func TestTrustedProxyTagsValidation(t *testing.T) {
	tempDir := t.TempDir()
	validDB := filepath.Join(tempDir, "tags.db")
	tsDir := filepath.Join(tempDir, "tsstate")
	if err := os.Mkdir(tsDir, 0750); err != nil {
		t.Fatalf("Mkdir failed: %v", err)
	}

	maxValidName := "tag:" + strings.Repeat("a", 63)

	// Valid configurations in tsnet mode (CLI flags, env var, normalization, deduplication, and empty CLI override).
	validCases := []struct {
		name     string
		args     []string
		env      map[string]string
		wantTags []string
	}{
		{
			name:     "single tag via CLI in explicit tsnet mode",
			args:     []string{"--db_path", validDB, "--listen_mode", "tsnet", "--tailscale_dir", tsDir, "--trusted_proxy_tags", "tag:proxy"},
			wantTags: []string{"tag:proxy"},
		},
		{
			name:     "multiple tags via CLI in implicit tsnet mode",
			args:     []string{"--db_path", validDB, "--tailscale_dir", tsDir, "--trusted_proxy_tags", "tag:proxy,tag:edge-01,tag:a"},
			wantTags: []string{"tag:proxy", "tag:edge-01", "tag:a"},
		},
		{
			name:     "63 character tag name boundary",
			args:     []string{"--db_path", validDB, "--tailscale_dir", tsDir, "--trusted_proxy_tags", maxValidName},
			wantTags: []string{maxValidName},
		},
		{
			name:     "uppercase normalization whitespace trimming and order-preserving deduplication",
			args:     []string{"--db_path", validDB, "--tailscale_dir", tsDir, "--trusted_proxy_tags", " TAG:Proxy , tag:edge-1 , tag:PROXY , TAG:Edge-1 , tag:web "},
			wantTags: []string{"tag:proxy", "tag:edge-1", "tag:web"},
		},
		{
			name: "tags from environment variable in tsnet mode",
			args: []string{"--db_path", validDB, "--tailscale_dir", tsDir},
			env: map[string]string{
				"MONEYTRACKER_TRUSTED_PROXY_TAGS": "TAG:Reverse-Proxy, tag:edge",
			},
			wantTags: []string{"tag:reverse-proxy", "tag:edge"},
		},
		{
			name: "CLI flag overrides environment variable",
			args: []string{"--db_path", validDB, "--tailscale_dir", tsDir, "--trusted_proxy_tags", "tag:cli-only"},
			env: map[string]string{
				"MONEYTRACKER_TRUSTED_PROXY_TAGS": "tag:env-only",
			},
			wantTags: []string{"tag:cli-only"},
		},
		{
			name: "explicit empty CLI flag overrides environment variable in tsnet mode",
			args: []string{"--db_path", validDB, "--tailscale_dir", tsDir, "--trusted_proxy_tags", ""},
			env: map[string]string{
				"MONEYTRACKER_TRUSTED_PROXY_TAGS": "tag:env-only",
			},
			wantTags: nil,
		},
		{
			name: "explicit empty CLI flag overrides environment variable in tcp mode",
			args: []string{"--db_path", validDB, "--trusted_proxy_tags", ""},
			env: map[string]string{
				"MONEYTRACKER_TRUSTED_PROXY_TAGS": "tag:env-only",
			},
			wantTags: nil,
		},
	}

	for _, tc := range validCases {
		t.Run("valid_"+tc.name, func(t *testing.T) {
			cfg, err := Parse(tc.args, mapEnv(tc.env))
			if err != nil {
				t.Fatalf("Parse(%v) unexpected error: %v", tc.args, err)
			}
			if !slices.Equal(cfg.TrustedProxyTags, tc.wantTags) {
				t.Errorf("TrustedProxyTags = %v, want %v", cfg.TrustedProxyTags, tc.wantTags)
			}
		})
	}

	// Reject trusted_proxy_tags in tcp mode (default tcp and explicit --listen_mode tcp).
	tcpModeCases := []struct {
		name string
		args []string
		env  map[string]string
	}{
		{
			name: "default tcp mode via CLI",
			args: []string{"--db_path", validDB, "--trusted_proxy_tags", "tag:proxy"},
		},
		{
			name: "explicit tcp mode via CLI",
			args: []string{"--db_path", validDB, "--listen_mode", "tcp", "--trusted_proxy_tags", "tag:proxy"},
		},
		{
			name: "explicit tcp mode even with tailscale_dir set",
			args: []string{"--db_path", validDB, "--listen_mode", "tcp", "--tailscale_dir", tsDir, "--trusted_proxy_tags", "tag:proxy"},
		},
		{
			name: "default tcp mode via env",
			args: []string{"--db_path", validDB},
			env:  map[string]string{"MONEYTRACKER_TRUSTED_PROXY_TAGS": "tag:proxy"},
		},
	}

	for _, tc := range tcpModeCases {
		t.Run("tcp_reject_"+tc.name, func(t *testing.T) {
			_, err := Parse(tc.args, mapEnv(tc.env))
			if !errors.Is(err, errInvalidConfig) {
				t.Fatalf("Parse(%v) err = %v, want errInvalidConfig", tc.args, err)
			}
			if !strings.Contains(err.Error(), "--trusted_proxy_tags requires --listen_mode tsnet") {
				t.Errorf("error %q does not explain tsnet mode requirement", err.Error())
			}
		})
	}

	// Reject malformed tags in tsnet mode.
	invalidTagCases := []struct {
		name string
		raw  string
	}{
		{name: "spaces only", raw: "   "},
		{name: "comma only", raw: ","},
		{name: "spaces and comma", raw: " , "},
		{name: "trailing comma", raw: "tag:proxy,"},
		{name: "leading comma", raw: ",tag:proxy"},
		{name: "double comma", raw: "tag:a,,tag:b"},
		{name: "missing tag prefix", raw: "proxy"},
		{name: "wrong prefix", raw: "group:proxy"},
		{name: "empty tag name", raw: "tag:"},
		{name: "uppercase empty tag name", raw: "TAG:"},
		{name: "digit start", raw: "tag:1proxy"},
		{name: "leading hyphen", raw: "tag:-proxy"},
		{name: "trailing hyphen", raw: "tag:proxy-"},
		{name: "single hyphen", raw: "tag:-"},
		{name: "underscore character", raw: "tag:bad_tag"},
		{name: "slash character", raw: "tag:bad/tag"},
		{name: "space inside tag", raw: "tag:bad tag"},
		{name: "wildcard character", raw: "tag:bad*tag"},
		{name: "dot character", raw: "tag:bad.tag"},
		{name: "colon inside name", raw: "tag:bad:tag"},
		{name: "non-ascii character", raw: "tag:pröxy"},
		{name: "unicode kelvin sign", raw: "tag:\u212aproxy"},
		{name: "exceeds 63 chars", raw: "tag:" + strings.Repeat("a", 64)},
		{name: "invalid second entry", raw: "tag:proxy,tag:bad_tag"},
	}

	for _, tc := range invalidTagCases {
		t.Run("invalid_"+tc.name, func(t *testing.T) {
			args := []string{"--db_path", validDB, "--tailscale_dir", tsDir, "--trusted_proxy_tags", tc.raw}
			_, err := Parse(args, noEnv)
			if !errors.Is(err, errInvalidConfig) {
				t.Fatalf("Parse(--trusted_proxy_tags %q) err = %v, want errInvalidConfig", tc.raw, err)
			}
		})
	}

	// Verify pure helper behavior on empty input.
	emptyTags, err := parseTrustedProxyTags("")
	if err != nil || len(emptyTags) != 0 {
		t.Fatalf("parseTrustedProxyTags(\"\") = (%v, %v), want (nil, nil)", emptyTags, err)
	}
}

func TestVersionFlag(t *testing.T) {
	noEnv := func(string) (string, bool) { return "", false }

	if _, err := Parse([]string{"--version"}, noEnv); !errors.Is(err, ErrVersion) {
		t.Fatalf("Parse(--version) err = %v, want ErrVersion", err)
	}
	if _, err := Parse([]string{"--version", "extra"}, noEnv); !errors.Is(err, errInvalidConfig) {
		t.Fatalf("Parse(--version extra) err = %v, want errInvalidConfig", err)
	}
	if !strings.Contains(Usage(), "--version") {
		t.Errorf("Usage() missing --version flag:\n%s", Usage())
	}
}

func TestHealthListenAddrParsing(t *testing.T) {
	dbFile := filepath.Join(t.TempDir(), "health.db")
	noEnv := func(string) (string, bool) { return "", false }

	cfg, err := Parse([]string{"--db_path", dbFile}, noEnv)
	if err != nil {
		t.Fatalf("Parse default failed: %v", err)
	}
	if cfg.HealthListenAddr != "" {
		t.Fatalf("default HealthListenAddr = %q, want empty", cfg.HealthListenAddr)
	}

	env := func(key string) (string, bool) {
		if key == "MONEYTRACKER_HEALTH_LISTEN_ADDR" {
			return "127.0.0.1:8081", true
		}
		return "", false
	}
	cfg, err = Parse([]string{"--db_path", dbFile}, env)
	if err != nil {
		t.Fatalf("Parse env failed: %v", err)
	}
	if cfg.HealthListenAddr != "127.0.0.1:8081" {
		t.Fatalf("env HealthListenAddr = %q, want 127.0.0.1:8081", cfg.HealthListenAddr)
	}

	cfg, err = Parse([]string{"--db_path", dbFile, "--health_listen_addr", "127.0.0.1:9090"}, env)
	if err != nil {
		t.Fatalf("Parse flag override failed: %v", err)
	}
	if cfg.HealthListenAddr != "127.0.0.1:9090" {
		t.Fatalf("flag HealthListenAddr = %q, want 127.0.0.1:9090", cfg.HealthListenAddr)
	}

	if _, err := Parse([]string{"--db_path", dbFile, "--health_listen_addr", "not-a-host-port"}, noEnv); !errors.Is(err, errInvalidConfig) {
		t.Fatalf("expected errInvalidConfig for invalid health_listen_addr, got %v", err)
	}
	if !strings.Contains(Usage(), "--health_listen_addr") {
		t.Errorf("Usage() missing --health_listen_addr:\n%s", Usage())
	}
}
