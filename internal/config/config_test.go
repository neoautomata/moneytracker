package config

import (
	"errors"
	"flag"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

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

	cfg, err := Parse(args, func(string) string { return "" })
	if err != nil {
		t.Fatalf("Parse unexpected error: %v", err)
	}

	if cfg.DBPath != dbFile {
		t.Errorf("DBPath = %q, want %q", cfg.DBPath, dbFile)
	}
	if cfg.ListenMode != "tsnet" {
		t.Errorf("ListenMode = %q, want %q", cfg.ListenMode, "tsnet")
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
	getenv := func(k string) string { return envMap[k] }

	// CLI flags override environment variables.
	cfg, err := Parse([]string{"--db_path", dbFromFlag, "--currency", "GBP"}, getenv)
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
	cfg2, err := Parse([]string{}, getenv)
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
		{name: "db path is a directory", args: []string{"--db_path", tempDir}, wantErr: true},
		{name: "db path has nul byte", args: []string{"--db_path", "test\x00.db"}, wantErr: true},
		{name: "tsnet without tailscale_dir", args: []string{"--db_path", validDB, "--listen_mode", "tsnet"}, wantErr: true},
		{name: "whitespace tailscale_dir", args: []string{"--db_path", validDB, "--tailscale_dir", "   "}, wantErr: true},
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
			_, err := Parse(tc.args, func(string) string { return "" })
			if tc.wantErr && err == nil {
				t.Fatalf("Parse(%v) expected error, got nil", tc.args)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("Parse(%v) unexpected error: %v", tc.args, err)
			}
		})
	}
}

func TestHelpFlag(t *testing.T) {
	_, err := Parse([]string{"--help"}, func(string) string { return "" })
	if !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("Parse(--help) expected flag.ErrHelp, got %v", err)
	}

	usage := Usage()
	if len(usage) == 0 {
		t.Fatal("Usage() returned empty string")
	}
	if !strings.Contains(usage, "Birthday allowance increment (default: 0.00)") {
		t.Errorf("Usage() missing updated birthday increment text: %s", usage)
	}
	if !strings.Contains(usage, "Name of the HTTP authentication header (default: X-Webauth-User)") {
		t.Errorf("Usage() missing updated auth header text: %s", usage)
	}
	if !strings.Contains(usage, "Maximum number of notes that a query permits (default: 500)") {
		t.Errorf("Usage() missing updated max note count text: %s", usage)
	}
	if strings.Contains(usage, "Birthday allowance increment amount") {
		t.Errorf("Usage() still contains noun cluster amount: %s", usage)
	}
}

func TestMissingDBPathError(t *testing.T) {
	_, err := Parse([]string{}, func(string) string { return "" })
	if !errors.Is(err, errMissingDBPath) {
		t.Fatalf("Parse expected errMissingDBPath, got %v", err)
	}
	if errMissingDBPath.Error() != "specify a database path" {
		t.Fatalf("errMissingDBPath = %q, want specify a database path", errMissingDBPath.Error())
	}
}

func TestCanonicalizePathSymlinks(t *testing.T) {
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

	// Valid symlinks resolve to their canonical targets.
	cfg, err := Parse([]string{"--db_path", dbLink, "--tailscale_dir", tsLink}, func(string) string { return "" })
	if err != nil {
		t.Fatalf("Parse with valid symlinks failed: %v", err)
	}
	if cfg.DBPath != realDB {
		t.Errorf("DBPath = %q, want %q", cfg.DBPath, realDB)
	}
	if cfg.TailscaleDir != realTSDir {
		t.Errorf("TailscaleDir = %q, want %q", cfg.TailscaleDir, realTSDir)
	}

	// canonicalizePath resolves the parent directory for a nonexistent database file under a symlink.
	newUnderSymlink := filepath.Join(tsLink, "child.db")
	resolvedParentPath, err := canonicalizePath(newUnderSymlink, false)
	if err != nil {
		t.Fatalf("canonicalizePath under symlinked parent failed: %v", err)
	}
	wantParentResolved := filepath.Join(realTSDir, "child.db")
	if resolvedParentPath != wantParentResolved {
		t.Errorf("resolvedParentPath = %q, want %q", resolvedParentPath, wantParentResolved)
	}

	// A dangling symlink for db_path fails immediately.
	danglingDB := filepath.Join(realTempDir, "dangling.db")
	if err := os.Symlink(filepath.Join(realTempDir, "missing.db"), danglingDB); err != nil {
		t.Fatalf("Symlink dangling db failed: %v", err)
	}
	_, err = Parse([]string{"--db_path", danglingDB}, func(string) string { return "" })
	if !errors.Is(err, errInvalidConfig) || !strings.Contains(err.Error(), "dangling symlink") {
		t.Fatalf("expected dangling symlink error for db_path, got %v", err)
	}

	// A dangling symlink for tailscale_dir fails immediately.
	danglingTS := filepath.Join(realTempDir, "dangling_ts")
	if err := os.Symlink(filepath.Join(realTempDir, "missing_ts"), danglingTS); err != nil {
		t.Fatalf("Symlink dangling ts failed: %v", err)
	}
	_, err = Parse([]string{"--db_path", realDB, "--tailscale_dir", danglingTS}, func(string) string { return "" })
	if !errors.Is(err, errInvalidConfig) || !strings.Contains(err.Error(), "dangling symlink") {
		t.Fatalf("expected dangling symlink error for tailscale_dir, got %v", err)
	}
}

func TestTrustedProxiesIPv4MappedIPv6(t *testing.T) {
	tempDir := t.TempDir()
	dbFile := filepath.Join(tempDir, "proxies.db")

	// Parse single IPv4-mapped IPv6 addresses and CIDR prefixes.
	args := []string{
		"--db_path", dbFile,
		"--trusted_proxies", "::ffff:127.0.0.1,::ffff:10.0.0.0/104,::ffff:192.168.1.5/128,::ffff:0.0.0.0/64",
	}
	cfg, err := Parse(args, func(string) string { return "" })
	if err != nil {
		t.Fatalf("Parse unexpected error: %v", err)
	}
	if len(cfg.TrustedProxies) != 4 {
		t.Fatalf("TrustedProxies length = %d, want 4", len(cfg.TrustedProxies))
	}

	wantPrefixes := []netip.Prefix{
		netip.MustParsePrefix("127.0.0.1/32"),
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("192.168.1.5/32"),
		netip.MustParsePrefix("::ffff:0.0.0.0/64"),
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
	if !cfg.TrustedProxies[2].Contains(netip.MustParseAddr("192.168.1.5")) {
		t.Errorf("%v does not contain 192.168.1.5", cfg.TrustedProxies[2])
	}

	// Check that IPv4-mapped prefixes shorter than 96 bits do not underflow.
	if !cfg.TrustedProxies[3].IsValid() {
		t.Errorf("TrustedProxies[3] = %v is invalid", cfg.TrustedProxies[3])
	}

	// Reject malformed CIDR masks on IPv4-mapped IPv6 strings.
	if _, err := parsePrefixOrIP("::ffff:10.0.0.0/129"); err == nil {
		t.Fatal("parsePrefixOrIP(::ffff:10.0.0.0/129) expected error, got nil")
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
			getenv := func(k string) string {
				return tc.env[k]
			}
			_, err := Parse(tc.args, getenv)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Parse(%v) err = %v, want %v", tc.args, err, tc.wantErr)
			}
		})
	}
}

func TestSourceCurrenciesAndFXConfig(t *testing.T) {
	validDB := filepath.Join(t.TempDir(), "fx.db")

	// Defaults enable USD conversion with Frankfurter API and 1h TTL.
	cfg, err := Parse([]string{"--db_path", validDB}, func(string) string { return "" })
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

	// Explicit empty flag disables source currencies.
	cfgDisabled, err := Parse([]string{"--db_path", validDB, "--source_currencies", ""}, func(string) string { return "" })
	if err != nil {
		t.Fatalf("Parse disabled source_currencies error: %v", err)
	}
	if cfgDisabled.SourceCurrencies != "" {
		t.Errorf("disabled SourceCurrencies = %q, want empty", cfgDisabled.SourceCurrencies)
	}

	// Environment variables configure multiple source currencies and FX options.
	env := map[string]string{
		"MONEYTRACKER_DB_PATH":           validDB,
		"MONEYTRACKER_SOURCE_CURRENCIES": "usd, eur, gbp",
		"MONEYTRACKER_FX_API_URL":        "http://127.0.0.1:9000/latest",
		"MONEYTRACKER_FX_CACHE_TTL":      "30m",
	}
	cfgEnv, err := Parse([]string{}, func(k string) string { return env[k] })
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
		{"--db_path", validDB, "--fx_cache_ttl", "0s"},
		{"--db_path", validDB, "--fx_cache_ttl", "-5m"},
	}
	for _, args := range invalidCases {
		if _, err := Parse(args, func(string) string { return "" }); !errors.Is(err, errInvalidConfig) {
			t.Errorf("Parse(%v) err = %v, want errInvalidConfig", args, err)
		}
	}
}
