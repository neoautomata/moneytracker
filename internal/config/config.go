// Package config parses and checks application configuration settings.
package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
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

var (
	// errMissingDBPath indicates an empty database path.
	errMissingDBPath = errors.New("specify a database path")
	// errInvalidConfig indicates an invalid configuration value.
	errInvalidConfig = errors.New("the configuration value is invalid")
)

// Config holds runtime configuration options.
type Config struct {
	DBPath                     string
	ListenMode                 string
	ListenAddr                 string
	TailscaleDir               string
	TailscaleHostname          string
	AuthHeader                 string
	TrustedProxies             []netip.Prefix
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
func Parse(args []string, getenv func(string) string) (Config, error) {
	if getenv == nil {
		getenv = os.Getenv
	}

	fs := flag.NewFlagSet("moneytracker", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	flagDBPath := fs.String("db_path", "", "Path to the SQLite database file")
	flagListenMode := fs.String("listen_mode", "", "Listen mode: tcp or tsnet")
	flagListenAddr := fs.String("listen_addr", "", "Listen address")
	flagTailscaleDir := fs.String("tailscale_dir", "", "Path to the Tailscale state directory")
	flagTailscaleHost := fs.String("tailscale_hostname", "", "Tailscale hostname")
	flagAuthHeader := fs.String("auth_header", "", "Name of the HTTP authentication header")
	flagTrustedProxies := fs.String("trusted_proxies", "", "Comma-separated list of trusted proxy CIDRs")
	flagTimezone := fs.String("timezone", "", "Timezone for initial settings")
	flagCurrency := fs.String("currency", "", "Currency display symbol")
	flagSourceCurrencies := fs.String("source_currencies", "", "Comma-separated list of source currency codes for conversion")
	flagFXAPIURL := fs.String("fx_api_url", "", "Exchange rate API endpoint URL")
	flagFXCacheTTL := fs.String("fx_cache_ttl", "", "Cache duration for exchange rates")
	flagPageTitle := fs.String("page_title", "", "Title for the web page")
	flagDefNotes := fs.String("default_note_count", "", "Default number of notes to display")
	flagMaxNotes := fs.String("max_note_count", "", "Maximum number of notes that a query permits")
	flagAuthor := fs.String("allowance_author", "", "Author name for automated allowance notes")
	flagBdayInc := fs.String("birthday_increment", "", "Birthday allowance increment")
	flagAddUser := fs.String("add_user", "", "Optional username to add on start")
	flagAddAdmin := fs.String("add_admin", "", "Optional administrator username to add or promote on start")
	flagReadTimeout := fs.String("read_timeout", "", "HTTP read timeout")
	flagWriteTimeout := fs.String("write_timeout", "", "HTTP write timeout")
	flagShutdownTimeout := fs.String("shutdown_timeout", "", "Timeout duration for a graceful stop")
	flagVerbose := fs.String("v", "", "Logging verbosity level from 0 to 2")

	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}

	flagSet := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) {
		flagSet[f.Name] = true
	})

	cfg := Config{}

	dbVal := resolveVal(*flagDBPath, getenv("MONEYTRACKER_DB_PATH"), "")
	if strings.TrimSpace(dbVal) == "" {
		return Config{}, errMissingDBPath
	}
	canonicalDB, err := canonicalizePath(dbVal, false)
	if err != nil {
		return Config{}, fmt.Errorf("%w: db_path: %v", errInvalidConfig, err)
	}
	cfg.DBPath = canonicalDB

	tsDirVal := resolveVal(*flagTailscaleDir, getenv("MONEYTRACKER_TAILSCALE_DIR"), "")
	if tsDirVal != "" {
		if strings.TrimSpace(tsDirVal) == "" {
			return Config{}, fmt.Errorf("%w: tailscale_dir must not be blank", errInvalidConfig)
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
	modeVal := resolveVal(*flagListenMode, getenv("MONEYTRACKER_LISTEN_MODE"), defaultMode)
	modeVal = strings.ToLower(strings.TrimSpace(modeVal))
	if modeVal != "tcp" && modeVal != "tsnet" {
		return Config{}, fmt.Errorf("%w: listen_mode must be tcp or tsnet", errInvalidConfig)
	}
	if modeVal == "tsnet" && cfg.TailscaleDir == "" {
		return Config{}, fmt.Errorf("%w: listen_mode tsnet requires tailscale_dir", errInvalidConfig)
	}
	cfg.ListenMode = modeVal

	defaultAddr := ":8080"
	if cfg.ListenMode == "tsnet" {
		defaultAddr = ":80"
	}
	cfg.ListenAddr = resolveVal(*flagListenAddr, getenv("MONEYTRACKER_LISTEN_ADDR"), defaultAddr)

	cfg.TailscaleHostname = resolveVal(*flagTailscaleHost, getenv("MONEYTRACKER_TAILSCALE_HOSTNAME"), "mt")

	authHdr := resolveVal(*flagAuthHeader, getenv("MONEYTRACKER_AUTH_HEADER"), "X-Webauth-User")
	authHdr = strings.TrimSpace(authHdr)
	if authHdr == "" || !isValidHeaderToken(authHdr) {
		return Config{}, fmt.Errorf("%w: auth_header must be a valid HTTP header token", errInvalidConfig)
	}
	cfg.AuthHeader = http.CanonicalHeaderKey(authHdr)

	proxiesVal := resolveVal(*flagTrustedProxies, getenv("MONEYTRACKER_TRUSTED_PROXIES"), "")
	if proxiesVal != "" {
		if strings.TrimSpace(proxiesVal) == "" {
			return Config{}, fmt.Errorf("%w: trusted_proxies must not be blank", errInvalidConfig)
		}
		parts := strings.Split(proxiesVal, ",")
		var prefixes []netip.Prefix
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
		if len(prefixes) == 0 {
			return Config{}, fmt.Errorf("%w: trusted_proxies must contain at least one item", errInvalidConfig)
		}
		cfg.TrustedProxies = prefixes
	}

	cfg.Timezone = resolveVal(*flagTimezone, getenv("MONEYTRACKER_TIMEZONE"), "Europe/Zurich")
	if _, err := time.LoadLocation(cfg.Timezone); err != nil {
		return Config{}, fmt.Errorf("%w: the timezone is unknown", errInvalidConfig)
	}

	cfg.Currency = resolveVal(*flagCurrency, getenv("MONEYTRACKER_CURRENCY"), "CHF")

	var rawSourceCurrencies string
	if flagSet["source_currencies"] {
		rawSourceCurrencies = *flagSourceCurrencies
	} else {
		rawSourceCurrencies = resolveVal("", getenv("MONEYTRACKER_SOURCE_CURRENCIES"), "USD")
	}
	if rawSourceCurrencies != "" {
		normalizedSources, err := model.NormalizeSourceCurrencies(rawSourceCurrencies)
		if err != nil {
			return Config{}, fmt.Errorf("%w: source_currencies: %v", errInvalidConfig, err)
		}
		cfg.SourceCurrencies = normalizedSources
	}

	fxURLVal := resolveVal(*flagFXAPIURL, getenv("MONEYTRACKER_FX_API_URL"), "https://api.frankfurter.dev/v1/latest")
	if err := validateHTTPURL(fxURLVal); err != nil {
		return Config{}, fmt.Errorf("%w: fx_api_url: %v", errInvalidConfig, err)
	}
	cfg.FXAPIURL = strings.TrimSpace(fxURLVal)

	fxCacheTTL, err := parsePositiveDuration(*flagFXCacheTTL, getenv("MONEYTRACKER_FX_CACHE_TTL"), "1h", "fx_cache_ttl")
	if err != nil {
		return Config{}, err
	}
	cfg.FXCacheTTL = fxCacheTTL

	cfg.PageTitle = resolveVal(*flagPageTitle, getenv("MONEYTRACKER_PAGE_TITLE"), "Money Tracker")

	defNoteStr := resolveVal(*flagDefNotes, getenv("MONEYTRACKER_DEFAULT_NOTE_COUNT"), "20")
	defNoteVal, err := strconv.Atoi(defNoteStr)
	if err != nil || defNoteVal < 1 {
		return Config{}, fmt.Errorf("%w: default_note_count must be a positive integer", errInvalidConfig)
	}
	cfg.DefaultNoteCount = defNoteVal

	maxNoteStr := resolveVal(*flagMaxNotes, getenv("MONEYTRACKER_MAX_NOTE_COUNT"), "500")
	maxNoteVal, err := strconv.Atoi(maxNoteStr)
	if err != nil || maxNoteVal < cfg.DefaultNoteCount || maxNoteVal > 10000 {
		return Config{}, fmt.Errorf("%w: max_note_count must be between default_note_count and 10000", errInvalidConfig)
	}
	cfg.MaxNoteCount = maxNoteVal

	cfg.AllowanceAuthor = resolveVal(*flagAuthor, getenv("MONEYTRACKER_ALLOWANCE_AUTHOR"), "system")

	bdayIncStr := resolveVal(*flagBdayInc, getenv("MONEYTRACKER_BIRTHDAY_INCREMENT"), "0.00")
	bdayInc, err := money.ParseAmount(bdayIncStr)
	if err != nil {
		return Config{}, fmt.Errorf("%w: birthday_increment: %v", errInvalidConfig, err)
	}
	if bdayInc < 0 {
		return Config{}, fmt.Errorf("%w: birthday_increment must not be negative", errInvalidConfig)
	}
	cfg.BirthdayAllowanceIncrement = bdayInc

	cfg.AddUser = resolveVal(*flagAddUser, getenv("MONEYTRACKER_ADD_USER"), "")
	if cfg.AddUser != "" {
		if err := model.ValidateUsername(cfg.AddUser); err != nil {
			return Config{}, fmt.Errorf("%w: add_user: %v", errInvalidConfig, err)
		}
	}

	cfg.AddAdmin = resolveVal(*flagAddAdmin, getenv("MONEYTRACKER_ADD_ADMIN"), "")
	if cfg.AddAdmin != "" {
		if err := model.ValidateUsername(cfg.AddAdmin); err != nil {
			return Config{}, fmt.Errorf("%w: add_admin: %v", errInvalidConfig, err)
		}
	}

	rTimeout, err := parsePositiveDuration(*flagReadTimeout, getenv("MONEYTRACKER_READ_TIMEOUT"), "15s", "read_timeout")
	if err != nil {
		return Config{}, err
	}
	cfg.ReadTimeout = rTimeout

	wTimeout, err := parsePositiveDuration(*flagWriteTimeout, getenv("MONEYTRACKER_WRITE_TIMEOUT"), "15s", "write_timeout")
	if err != nil {
		return Config{}, err
	}
	cfg.WriteTimeout = wTimeout

	sTimeout, err := parsePositiveDuration(*flagShutdownTimeout, getenv("MONEYTRACKER_SHUTDOWN_TIMEOUT"), "10s", "shutdown_timeout")
	if err != nil {
		return Config{}, err
	}
	cfg.ShutdownTimeout = sTimeout

	vStr := resolveVal(*flagVerbose, getenv("MONEYTRACKER_VERBOSE"), "0")
	vVal, err := strconv.Atoi(vStr)
	if err != nil || vVal < 0 || vVal > 2 {
		return Config{}, fmt.Errorf("%w: the verbose level must be 0, 1, or 2", errInvalidConfig)
	}
	cfg.Verbose = vVal

	if err := model.ValidateSettings(cfg.DefaultSettings()); err != nil {
		return Config{}, fmt.Errorf("%w: %v", errInvalidConfig, err)
	}

	return cfg, nil
}

// Usage returns the command help text.
func Usage() string {
	return `Usage: moneytracker [flags]

Flags:
  --db_path string              Path to the SQLite database file (required)
  --listen_mode string          Listen mode: tcp or tsnet (default: tcp)
  --listen_addr string          Listen address (default: :8080 for tcp, :80 for tsnet)
  --tailscale_dir string        Path to the Tailscale state directory
  --tailscale_hostname string   Tailscale hostname (default: mt)
  --auth_header string          Name of the HTTP authentication header (default: X-Webauth-User)
  --trusted_proxies string      Comma-separated list of trusted proxy CIDRs
  --timezone string             Timezone for display and scheduling (default: Europe/Zurich)
  --currency string             Currency display symbol (default: CHF)
  --source_currencies string    Comma-separated list of source currency codes (default: USD)
  --fx_api_url string           Exchange rate API endpoint URL (default: https://api.frankfurter.dev/v1/latest)
  --fx_cache_ttl duration       Cache duration for exchange rates (default: 1h)
  --page_title string           Title for the web page (default: Money Tracker)
  --default_note_count int      Default number of notes to display (default: 20)
  --max_note_count int          Maximum number of notes that a query permits (default: 500)
  --allowance_author string     Author name for automated allowance notes (default: system)
  --birthday_increment string   Birthday allowance increment (default: 0.00)
  --add_user string             Optional username to add on start
  --add_admin string            Optional administrator username to add or promote on start
  --read_timeout duration       HTTP read timeout (default: 15s)
  --write_timeout duration      HTTP write timeout (default: 15s)
  --shutdown_timeout duration   Timeout duration for a graceful stop (default: 10s)
  --v int                       Logging verbosity level from 0 to 2 (default: 0)
`
}

func resolveVal(flagVal string, envVal string, defaultVal string) string {
	if flagVal != "" {
		return flagVal
	}
	if envVal != "" {
		return envVal
	}
	return defaultVal
}

func parsePositiveDuration(flagVal, envVal, defaultVal, field string) (time.Duration, error) {
	raw := resolveVal(flagVal, envVal, defaultVal)
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%w: %s must be a positive duration", errInvalidConfig, field)
	}
	return d, nil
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
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return errors.New("the URL must use http or https with a host")
	}
	return nil
}

func canonicalizePath(p string, expectDir bool) (string, error) {
	if strings.ContainsRune(p, 0) {
		return "", errors.New("the path contains a NUL byte")
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	fi, err := os.Stat(abs)
	if err == nil {
		if !expectDir && fi.IsDir() {
			return "", errors.New("the database path points to a directory")
		}
		if expectDir && !fi.IsDir() {
			return "", errors.New("the directory path points to a regular file")
		}
		resolved, err := filepath.EvalSymlinks(abs)
		if err == nil {
			return resolved, nil
		}
	} else if errors.Is(err, os.ErrNotExist) {
		if lfi, lerr := os.Lstat(abs); lerr == nil && lfi.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("the path uses a dangling symlink")
		}
		parent := filepath.Dir(abs)
		if pfi, perr := os.Stat(parent); perr == nil && pfi.IsDir() {
			if rParent, rerr := filepath.EvalSymlinks(parent); rerr == nil {
				return filepath.Join(rParent, filepath.Base(abs)), nil
			}
		} else if errors.Is(perr, os.ErrNotExist) {
			if plfi, plerr := os.Lstat(parent); plerr == nil && plfi.Mode()&os.ModeSymlink != 0 {
				return "", errors.New("the parent path uses a dangling symlink")
			}
		}
	} else if lfi, lerr := os.Lstat(abs); lerr == nil && lfi.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("the path uses an invalid symlink")
	}
	return abs, nil
}

func isValidHeaderToken(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= 32 || c >= 127 || c == ':' {
			return false
		}
	}
	return true
}

func parsePrefixOrIP(s string) (netip.Prefix, error) {
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return netip.Prefix{}, err
		}
		if p.Addr().Is4In6() && p.Bits() >= 96 {
			return netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96), nil
		}
		return p, nil
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	addr = addr.Unmap()
	return netip.PrefixFrom(addr, addr.BitLen()), nil
}
