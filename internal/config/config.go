// Package config parses and checks application configuration settings.
package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/neoautomata/moneytracker/internal/model"
	"github.com/neoautomata/moneytracker/internal/money"
)

const (
	defaultTCPListenAddr   = "127.0.0.1:8080"
	defaultTSNetListenAddr = ":80"
	minHTTPTimeout         = 100 * time.Millisecond
	maxHTTPTimeout         = time.Hour
	minFXCacheTTL          = time.Second
	maxFXCacheTTL          = 168 * time.Hour
)

var (
	// ErrVersion indicates that the caller requested the build version.
	ErrVersion = errors.New("version requested")
	// errMissingDBPath indicates an empty database path.
	errMissingDBPath = errors.New("specify a database path")
	// errInvalidConfig indicates an invalid configuration value.
	errInvalidConfig = errors.New("the configuration value is invalid")
)

type flagSpec struct {
	name     string
	typeName string
	usage    string
	note     string
}

var flagSpecs = []flagSpec{
	{name: "db_path", typeName: "string", usage: "Path to the SQLite database file", note: "(required)"},
	{name: "listen_mode", typeName: "string", usage: "Listen mode: tcp or tsnet", note: "(default: tcp, or tsnet with --tailscale_dir)"},
	{name: "listen_addr", typeName: "string", usage: "Listen address", note: "(default: 127.0.0.1:8080 for tcp, :80 for tsnet)"},
	{name: "health_listen_addr", typeName: "string", usage: "Optional TCP address for local /healthz checks", note: "(disabled when empty)"},
	{name: "tailscale_dir", typeName: "string", usage: "Path to the Tailscale state directory"},
	{name: "tailscale_hostname", typeName: "string", usage: "Tailscale hostname", note: "(default: mt)"},
	{name: "auth_header", typeName: "string", usage: "Name of the HTTP authentication header", note: "(default: X-Webauth-User)"},
	{name: "trusted_proxies", typeName: "string", usage: "Comma-separated list of trusted proxy IPs or CIDRs"},
	{name: "trusted_proxy_tags", typeName: "string", usage: "Comma-separated Tailscale tags for trusted proxies", note: "(tsnet mode only, env: MONEYTRACKER_TRUSTED_PROXY_TAGS)"},
	{name: "timezone", typeName: "string", usage: "Timezone for display and scheduling", note: "(default: Europe/Zurich)"},
	{name: "currency", typeName: "string", usage: "Currency label. Use a 3-letter uppercase code (ISO 4217) with source currencies", note: "(default: CHF)"},
	{name: "source_currencies", typeName: "string", usage: "Comma-separated list of source currency codes for conversion", note: "(default: USD for ISO 4217 currency)"},
	{name: "fx_api_url", typeName: "string", usage: "URL of the exchange rate API", note: "(default: https://api.frankfurter.dev/v1/latest)"},
	{name: "fx_cache_ttl", typeName: "duration", usage: "Cache duration for exchange rates", note: "(default: 1h)"},
	{name: "page_title", typeName: "string", usage: "Title for the web page", note: "(default: Money Tracker)"},
	{name: "default_note_count", typeName: "int", usage: "Default number of notes to display", note: "(default: 20)"},
	{name: "max_note_count", typeName: "int", usage: "Maximum number of notes that a query permits", note: "(default: 500)"},
	{name: "allowance_author", typeName: "string", usage: "Author name for automated allowance notes", note: "(default: system)"},
	{name: "birthday_increment", typeName: "string", usage: "Birthday allowance increment", note: "(default: 0.00)"},
	{name: "add_user", typeName: "string", usage: "Optional username to add on start"},
	{name: "add_admin", typeName: "string", usage: "Optional administrator username to add or promote on start"},
	{name: "read_timeout", typeName: "duration", usage: "HTTP read timeout", note: "(default: 15s)"},
	{name: "write_timeout", typeName: "duration", usage: "HTTP write timeout", note: "(default: 15s)"},
	{name: "shutdown_timeout", typeName: "duration", usage: "Timeout duration for a graceful stop", note: "(default: 10s)"},
	{name: "v", typeName: "int", usage: "Logging verbosity level from 0 to 2", note: "(default: 0)"},
	{name: "version", typeName: "", usage: "Display the build version and exit"},
}

// forbiddenAuthHeaders blocks standard HTTP headers that must not supply proxy identity.
var forbiddenAuthHeaders = map[string]struct{}{
	"Host":              {},
	"Cookie":            {},
	"User-Agent":        {},
	"Accept":            {},
	"Content-Type":      {},
	"Content-Length":    {},
	"Transfer-Encoding": {},
	"Connection":        {},
	"Origin":            {},
	"Referer":           {},
	"Sec-Fetch-Site":    {},
	"X-Forwarded-For":   {},
	"Authorization":     {},
}

// Config holds runtime configuration options.
type Config struct {
	DBPath                     string
	ListenMode                 string
	ListenAddr                 string
	HealthListenAddr           string
	TailscaleDir               string
	TailscaleHostname          string
	AuthHeader                 string
	TrustedProxies             []netip.Prefix
	TrustedProxyTags           []string
	Timezone                   string
	Currency                   string
	SourceCurrencies           string
	FXAPIURL                   string
	FXCacheTTL                 time.Duration
	PageTitle                  string
	DefaultNoteCount           int
	MaxNoteCount               int
	AllowanceAuthor            string
	BirthdayAllowanceIncrement int64
	AddUser                    string
	AddAdmin                   string
	ReadTimeout                time.Duration
	WriteTimeout               time.Duration
	ShutdownTimeout            time.Duration
	Verbose                    int
}

// DefaultSettings returns initial settings for database initialization.
func (c Config) DefaultSettings() model.Settings {
	return model.Settings{
		PageTitle:                  c.PageTitle,
		Currency:                   c.Currency,
		SourceCurrencies:           c.SourceCurrencies,
		Timezone:                   c.Timezone,
		DefaultNoteCount:           c.DefaultNoteCount,
		MaxNoteCount:               c.MaxNoteCount,
		AllowanceAuthor:            c.AllowanceAuthor,
		BirthdayAllowanceIncrement: c.BirthdayAllowanceIncrement,
	}
}

// Parse reads and checks configuration from CLI flags and environment variables.
// When lookupEnv is nil, Parse treats all environment variables as unset.
func Parse(args []string, lookupEnv func(string) (string, bool)) (Config, error) {
	if lookupEnv == nil {
		lookupEnv = func(string) (string, bool) { return "", false }
	}

	fs := flag.NewFlagSet("moneytracker", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	flagPtrs := make(map[string]*string, len(flagSpecs))
	var showVersion *bool
	for _, spec := range flagSpecs {
		if spec.name == "version" {
			showVersion = fs.Bool(spec.name, false, spec.usage)
			continue
		}
		flagPtrs[spec.name] = fs.String(spec.name, "", spec.usage)
	}

	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	if fs.NArg() > 0 {
		return Config{}, fmt.Errorf("%w: unexpected positional arguments: %q", errInvalidConfig, fs.Args())
	}
	if showVersion != nil && *showVersion {
		return Config{}, ErrVersion
	}

	flagSet := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) {
		flagSet[f.Name] = true
	})

	resolve := func(flagName, envKey, defaultVal string) string {
		if flagSet[flagName] {
			return *flagPtrs[flagName]
		}
		if envVal, ok := lookupEnv(envKey); ok {
			return envVal
		}
		return defaultVal
	}

	cfg := Config{}

	dbVal := resolve("db_path", "MONEYTRACKER_DB_PATH", "")
	if strings.TrimSpace(dbVal) == "" {
		return Config{}, errMissingDBPath
	}
	canonicalDB, err := canonicalizePath(dbVal, false)
	if err != nil {
		return Config{}, fmt.Errorf("%w: db_path: %v", errInvalidConfig, err)
	}
	cfg.DBPath = canonicalDB

	tsDirVal := resolve("tailscale_dir", "MONEYTRACKER_TAILSCALE_DIR", "")
	if tsDirVal != "" {
		if strings.TrimSpace(tsDirVal) == "" {
			return Config{}, fmt.Errorf("%w: tailscale_dir must not contain only spaces", errInvalidConfig)
		}
		canonicalTS, err := canonicalizePath(tsDirVal, true)
		if err != nil {
			return Config{}, fmt.Errorf("%w: tailscale_dir: %v", errInvalidConfig, err)
		}
		cfg.TailscaleDir = canonicalTS
	}

	defaultMode := "tcp"
	if cfg.TailscaleDir != "" {
		defaultMode = "tsnet"
	}
	modeVal := resolve("listen_mode", "MONEYTRACKER_LISTEN_MODE", defaultMode)
	modeVal = strings.ToLower(strings.TrimSpace(modeVal))
	if modeVal != "tcp" && modeVal != "tsnet" {
		return Config{}, fmt.Errorf("%w: listen_mode must be tcp or tsnet", errInvalidConfig)
	}
	if modeVal == "tsnet" && cfg.TailscaleDir == "" {
		return Config{}, fmt.Errorf("%w: listen_mode tsnet requires tailscale_dir", errInvalidConfig)
	}
	cfg.ListenMode = modeVal

	defaultAddr := defaultTCPListenAddr
	if cfg.ListenMode == "tsnet" {
		defaultAddr = defaultTSNetListenAddr
	}
	listenAddrVal := resolve("listen_addr", "MONEYTRACKER_LISTEN_ADDR", defaultAddr)
	if err := validateListenAddr(listenAddrVal); err != nil {
		return Config{}, fmt.Errorf("%w: listen_addr: %v", errInvalidConfig, err)
	}
	cfg.ListenAddr = listenAddrVal

	healthAddrVal := resolve("health_listen_addr", "MONEYTRACKER_HEALTH_LISTEN_ADDR", "")
	if healthAddrVal != "" {
		if err := validateListenAddr(healthAddrVal); err != nil {
			return Config{}, fmt.Errorf("%w: health_listen_addr: %v", errInvalidConfig, err)
		}
		cfg.HealthListenAddr = healthAddrVal
	}

	tsHostVal := resolve("tailscale_hostname", "MONEYTRACKER_TAILSCALE_HOSTNAME", "mt")
	if err := validateTailscaleHostname(tsHostVal); err != nil {
		return Config{}, fmt.Errorf("%w: tailscale_hostname: %v", errInvalidConfig, err)
	}
	cfg.TailscaleHostname = tsHostVal

	authHdr := resolve("auth_header", "MONEYTRACKER_AUTH_HEADER", "X-Webauth-User")
	if !isValidHeaderToken(authHdr) {
		return Config{}, fmt.Errorf("%w: auth_header must be a valid HTTP header token", errInvalidConfig)
	}
	canonicalAuthHdr := http.CanonicalHeaderKey(authHdr)
	if _, forbidden := forbiddenAuthHeaders[canonicalAuthHdr]; forbidden {
		return Config{}, fmt.Errorf("%w: auth_header must not use standard header %q", errInvalidConfig, canonicalAuthHdr)
	}
	cfg.AuthHeader = canonicalAuthHdr

	proxiesVal := resolve("trusted_proxies", "MONEYTRACKER_TRUSTED_PROXIES", "")
	if proxiesVal != "" {
		if strings.TrimSpace(proxiesVal) == "" {
			return Config{}, fmt.Errorf("%w: trusted_proxies must not contain only spaces", errInvalidConfig)
		}
		parts := strings.Split(proxiesVal, ",")
		prefixes := make([]netip.Prefix, 0, len(parts))
		for _, part := range parts {
			part = strings.TrimSpace(part)
			if part == "" {
				return Config{}, fmt.Errorf("%w: trusted_proxies contains an empty item", errInvalidConfig)
			}
			prefix, err := parsePrefixOrIP(part)
			if err != nil {
				return Config{}, fmt.Errorf("%w: trusted_proxies item %q: %v", errInvalidConfig, part, err)
			}
			prefixes = append(prefixes, prefix)
		}
		cfg.TrustedProxies = prefixes
	}

	proxyTagsVal := resolve("trusted_proxy_tags", "MONEYTRACKER_TRUSTED_PROXY_TAGS", "")
	if proxyTagsVal != "" {
		tags, err := parseTrustedProxyTags(proxyTagsVal)
		if err != nil {
			return Config{}, fmt.Errorf("%w: trusted_proxy_tags: %v", errInvalidConfig, err)
		}
		if len(tags) > 0 && cfg.ListenMode != "tsnet" {
			return Config{}, fmt.Errorf("%w: --trusted_proxy_tags requires --listen_mode tsnet", errInvalidConfig)
		}
		cfg.TrustedProxyTags = tags
	}

	cfg.Timezone = resolve("timezone", "MONEYTRACKER_TIMEZONE", "Europe/Zurich")
	if _, err := time.LoadLocation(cfg.Timezone); err != nil {
		return Config{}, fmt.Errorf("%w: the timezone is unknown", errInvalidConfig)
	}

	cfg.Currency = resolve("currency", "MONEYTRACKER_CURRENCY", "CHF")

	// Default source currencies to USD only when the stored currency is a valid ISO 4217 code.
	defaultSourceCurrencies := ""
	if model.ValidateCurrencyCode(cfg.Currency) == nil {
		defaultSourceCurrencies = "USD"
	}
	rawSourceCurrencies := resolve("source_currencies", "MONEYTRACKER_SOURCE_CURRENCIES", defaultSourceCurrencies)
	if rawSourceCurrencies != "" {
		normalizedSources, err := model.NormalizeSourceCurrencies(rawSourceCurrencies)
		if err != nil {
			return Config{}, fmt.Errorf("%w: source_currencies: %v", errInvalidConfig, err)
		}
		cfg.SourceCurrencies = normalizedSources
	}

	fxURLVal := resolve("fx_api_url", "MONEYTRACKER_FX_API_URL", "https://api.frankfurter.dev/v1/latest")
	if err := validateHTTPURL(fxURLVal); err != nil {
		return Config{}, fmt.Errorf("%w: fx_api_url: %v", errInvalidConfig, err)
	}
	cfg.FXAPIURL = fxURLVal

	fxCacheTTL, err := parseBoundedDuration(
		resolve("fx_cache_ttl", "MONEYTRACKER_FX_CACHE_TTL", "1h"),
		"fx_cache_ttl",
		minFXCacheTTL,
		maxFXCacheTTL,
	)
	if err != nil {
		return Config{}, err
	}
	cfg.FXCacheTTL = fxCacheTTL

	cfg.PageTitle = resolve("page_title", "MONEYTRACKER_PAGE_TITLE", "Money Tracker")

	defNoteStr := resolve("default_note_count", "MONEYTRACKER_DEFAULT_NOTE_COUNT", "20")
	defNoteVal, err := strconv.Atoi(defNoteStr)
	if err != nil || defNoteVal < 1 {
		return Config{}, fmt.Errorf("%w: default_note_count must be a positive integer", errInvalidConfig)
	}
	cfg.DefaultNoteCount = defNoteVal

	maxNoteStr := resolve("max_note_count", "MONEYTRACKER_MAX_NOTE_COUNT", "500")
	maxNoteVal, err := strconv.Atoi(maxNoteStr)
	if err != nil || maxNoteVal < cfg.DefaultNoteCount || maxNoteVal > 10000 {
		return Config{}, fmt.Errorf("%w: max_note_count must be between default_note_count and 10000", errInvalidConfig)
	}
	cfg.MaxNoteCount = maxNoteVal

	cfg.AllowanceAuthor = resolve("allowance_author", "MONEYTRACKER_ALLOWANCE_AUTHOR", "system")

	bdayIncStr := resolve("birthday_increment", "MONEYTRACKER_BIRTHDAY_INCREMENT", "0.00")
	bdayInc, err := money.ParseAmount(bdayIncStr)
	if err != nil {
		return Config{}, fmt.Errorf("%w: birthday_increment: %v", errInvalidConfig, err)
	}
	if bdayInc < 0 {
		return Config{}, fmt.Errorf("%w: birthday_increment must not be negative", errInvalidConfig)
	}
	cfg.BirthdayAllowanceIncrement = bdayInc

	cfg.AddUser = resolve("add_user", "MONEYTRACKER_ADD_USER", "")
	if cfg.AddUser != "" {
		if err := model.ValidateUsername(cfg.AddUser); err != nil {
			return Config{}, fmt.Errorf("%w: add_user: %v", errInvalidConfig, err)
		}
	}

	cfg.AddAdmin = resolve("add_admin", "MONEYTRACKER_ADD_ADMIN", "")
	if cfg.AddAdmin != "" {
		if err := model.ValidateUsername(cfg.AddAdmin); err != nil {
			return Config{}, fmt.Errorf("%w: add_admin: %v", errInvalidConfig, err)
		}
	}

	rTimeout, err := parseBoundedDuration(
		resolve("read_timeout", "MONEYTRACKER_READ_TIMEOUT", "15s"),
		"read_timeout",
		minHTTPTimeout,
		maxHTTPTimeout,
	)
	if err != nil {
		return Config{}, err
	}
	cfg.ReadTimeout = rTimeout

	wTimeout, err := parseBoundedDuration(
		resolve("write_timeout", "MONEYTRACKER_WRITE_TIMEOUT", "15s"),
		"write_timeout",
		minHTTPTimeout,
		maxHTTPTimeout,
	)
	if err != nil {
		return Config{}, err
	}
	cfg.WriteTimeout = wTimeout

	sTimeout, err := parseBoundedDuration(
		resolve("shutdown_timeout", "MONEYTRACKER_SHUTDOWN_TIMEOUT", "10s"),
		"shutdown_timeout",
		minHTTPTimeout,
		maxHTTPTimeout,
	)
	if err != nil {
		return Config{}, err
	}
	cfg.ShutdownTimeout = sTimeout

	vStr := resolve("v", "MONEYTRACKER_VERBOSE", "0")
	vVal, err := strconv.Atoi(vStr)
	if err != nil || vVal < 0 || vVal > 2 {
		return Config{}, fmt.Errorf("%w: the verbosity level must be 0, 1, or 2", errInvalidConfig)
	}
	cfg.Verbose = vVal

	if err := model.ValidateSettings(cfg.DefaultSettings()); err != nil {
		return Config{}, fmt.Errorf("%w: %v", errInvalidConfig, err)
	}

	return cfg, nil
}

// Usage returns the command help text.
func Usage() string {
	var b strings.Builder
	b.WriteString("Usage: moneytracker [flags]\n\nFlags:\n")

	maxLeft := 0
	for _, spec := range flagSpecs {
		leftLen := len("--") + len(spec.name)
		if spec.typeName != "" {
			leftLen += 1 + len(spec.typeName)
		}
		if leftLen > maxLeft {
			maxLeft = leftLen
		}
	}

	colWidth := maxLeft + 3
	for _, spec := range flagSpecs {
		left := "--" + spec.name
		if spec.typeName != "" {
			left += " " + spec.typeName
		}
		b.WriteString("  ")
		b.WriteString(left)
		b.WriteString(strings.Repeat(" ", colWidth-len(left)))
		b.WriteString(spec.usage)
		if spec.note != "" {
			b.WriteByte(' ')
			b.WriteString(spec.note)
		}
		b.WriteByte('\n')
	}

	return b.String()
}

func parseBoundedDuration(raw, field string, minVal, maxVal time.Duration) (time.Duration, error) {
	if raw == "" || strings.TrimSpace(raw) != raw {
		return 0, fmt.Errorf("%w: %s must be a duration between %s and %s", errInvalidConfig, field, minVal, maxVal)
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < minVal || d > maxVal {
		return 0, fmt.Errorf("%w: %s must be a duration between %s and %s", errInvalidConfig, field, minVal, maxVal)
	}
	return d, nil
}

func validateListenAddr(addr string) error {
	if addr == "" || strings.TrimSpace(addr) != addr {
		return errors.New("the listen address must not be empty or contain surrounding spaces")
	}
	for i := 0; i < len(addr); i++ {
		if addr[i] <= 32 || addr[i] >= 127 {
			return errors.New("the listen address must not contain spaces or control characters")
		}
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return errors.New("the listen address must use host:port format")
	}
	if port == "" {
		return errors.New("the listen address must include a port")
	}
	if isASCIIUnsignedInt(port) {
		n, err := strconv.Atoi(port)
		if err != nil || n < 0 || n > 65535 {
			return errors.New("the listen address port must be between 0 and 65535")
		}
		return nil
	}
	if port[0] == '+' || port[0] == '-' {
		return errors.New("the listen address port must be a valid TCP port")
	}
	n, err := net.LookupPort("tcp", port)
	if err != nil || n < 0 || n > 65535 {
		return errors.New("the listen address port must be a valid TCP port")
	}
	return nil
}

func isASCIIUnsignedInt(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func validateTailscaleHostname(host string) error {
	if host == "" || strings.TrimSpace(host) != host {
		return errors.New("the Tailscale hostname must not be empty or contain surrounding spaces")
	}
	if len(host) > 63 {
		return errors.New("the Tailscale hostname exceeds 63 characters")
	}
	if host[0] == '-' || host[len(host)-1] == '-' {
		return errors.New("the Tailscale hostname must not start or end with a hyphen")
	}
	for i := 0; i < len(host); i++ {
		c := host[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if !isAlpha && !isDigit && c != '-' {
			return errors.New("the Tailscale hostname must use only ASCII letters, digits, or hyphens")
		}
	}
	return nil
}

func validateHTTPURL(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed != raw {
		return errors.New("the URL must not be empty or contain surrounding spaces")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return err
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return errors.New("the URL must use http or https")
	}
	if parsed.Opaque != "" {
		return errors.New("the URL must not be opaque")
	}
	if parsed.Hostname() == "" {
		return errors.New("the URL must include a host")
	}
	if parsed.User != nil {
		return errors.New("the URL must not include user credentials")
	}
	if parsed.RawQuery != "" || parsed.ForceQuery {
		return errors.New("the URL must not include a query string")
	}
	if parsed.Fragment != "" || strings.Contains(trimmed, "#") {
		return errors.New("the URL must not include a fragment")
	}
	return nil
}

func canonicalizePath(p string, expectDir bool) (string, error) {
	if strings.TrimSpace(p) != p {
		return "", errors.New("the path contains leading or trailing spaces")
	}
	if strings.ContainsRune(p, 0) {
		return "", errors.New("the path contains a NUL byte")
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}

	if !expectDir {
		lfi, lerr := os.Lstat(abs)
		if lerr == nil {
			if lfi.Mode()&os.ModeSymlink != 0 {
				return "", errors.New("the database path cannot use a symlink")
			}
		} else if !errors.Is(lerr, os.ErrNotExist) {
			return "", lerr
		}
	}

	fi, err := os.Stat(abs)
	if err == nil {
		if !expectDir {
			if fi.IsDir() {
				return "", errors.New("the database path points to a directory")
			}
			if !fi.Mode().IsRegular() {
				return "", errors.New("the database path must point to a regular file")
			}
			resolvedDir, rerr := filepath.EvalSymlinks(filepath.Dir(abs))
			if rerr != nil {
				return "", rerr
			}
			return filepath.Join(resolvedDir, filepath.Base(abs)), nil
		}
		if !fi.IsDir() {
			return "", errors.New("the directory path must point to a directory")
		}
		return filepath.EvalSymlinks(abs)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	if lfi, lerr := os.Lstat(abs); lerr == nil {
		if lfi.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("the path uses a dangling symlink")
		}
	} else if !errors.Is(lerr, os.ErrNotExist) {
		return "", lerr
	}

	missingParts := []string{filepath.Base(abs)}
	cur := filepath.Dir(abs)
	for {
		cfi, cerr := os.Stat(cur)
		if cerr == nil {
			if !cfi.IsDir() {
				return "", errors.New("a parent path does not point to a directory")
			}
			resolved, rerr := filepath.EvalSymlinks(cur)
			if rerr != nil {
				return "", rerr
			}
			parts := make([]string, 0, 1+len(missingParts))
			parts = append(parts, resolved)
			for i := len(missingParts) - 1; i >= 0; i-- {
				parts = append(parts, missingParts[i])
			}
			return filepath.Join(parts...), nil
		}
		if !errors.Is(cerr, os.ErrNotExist) {
			return "", cerr
		}
		if lfi, lerr := os.Lstat(cur); lerr == nil {
			if lfi.Mode()&os.ModeSymlink != 0 {
				return "", errors.New("the parent path uses a dangling symlink")
			}
		} else if !errors.Is(lerr, os.ErrNotExist) {
			return "", lerr
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", cerr
		}
		missingParts = append(missingParts, filepath.Base(cur))
		cur = parent
	}
}

// isValidHeaderToken enforces RFC 9110 section 5.6.2 token syntax.
func isValidHeaderToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isHeaderTokenChar(s[i]) {
			return false
		}
	}
	return true
}

func isHeaderTokenChar(c byte) bool {
	if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
		return true
	}
	switch c {
	case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	default:
		return false
	}
}

func parsePrefixOrIP(s string) (netip.Prefix, error) {
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return netip.Prefix{}, err
		}
		// Reject IPv4-mapped IPv6 prefixes shorter than 96 bits because auth unmaps IPv4-mapped peers to IPv4.
		if p.Addr().Is4In6() {
			if p.Bits() < 96 {
				return netip.Prefix{}, errors.New("IPv4-mapped IPv6 prefixes require at least 96 bits")
			}
			return netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96).Masked(), nil
		}
		return p.Masked(), nil
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	if addr.Zone() != "" {
		return netip.Prefix{}, errors.New("IP addresses must not contain an IPv6 zone ID")
	}
	addr = addr.Unmap()
	return netip.PrefixFrom(addr, addr.BitLen()), nil
}

func parseTrustedProxyTags(raw string) ([]string, error) {
	if raw == "" {
		return nil, nil
	}
	if strings.TrimSpace(raw) == "" {
		return nil, errors.New("the list must not contain only spaces")
	}

	parts := strings.Split(raw, ",")
	seen := make(map[string]struct{}, len(parts))
	tags := make([]string, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			return nil, errors.New("the list contains an empty item")
		}
		tag, ok := toLowerASCII(trimmed)
		if !ok {
			return nil, fmt.Errorf("item %q must use only ASCII characters", trimmed)
		}
		if !strings.HasPrefix(tag, "tag:") {
			return nil, fmt.Errorf("item %q must start with the tag: prefix", trimmed)
		}
		name := strings.TrimPrefix(tag, "tag:")
		if err := validateTailscaleTagName(name); err != nil {
			return nil, fmt.Errorf("item %q: %v", trimmed, err)
		}
		if _, exists := seen[tag]; exists {
			continue
		}
		seen[tag] = struct{}{}
		tags = append(tags, tag)
	}
	return tags, nil
}

func toLowerASCII(s string) (string, bool) {
	b := make([]byte, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 128 {
			return "", false
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b[i] = c
	}
	return string(b), true
}

func validateTailscaleTagName(name string) error {
	if name == "" {
		return errors.New("the tag name must not be empty")
	}
	if len(name) > 63 {
		return errors.New("the tag name exceeds 63 characters")
	}
	if name[0] < 'a' || name[0] > 'z' {
		return errors.New("the tag name must start with an ASCII letter")
	}
	if name[len(name)-1] == '-' {
		return errors.New("the tag name must not end with a hyphen")
	}
	for i := 1; i < len(name); i++ {
		c := name[i]
		isLetter := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if !isLetter && !isDigit && c != '-' {
			return errors.New("the tag name must use only ASCII letters, digits, or hyphens")
		}
	}
	return nil
}
