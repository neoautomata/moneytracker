// Package web provides HTTP routing, handlers, templates, and security headers.
package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	htmltmpl "html/template"
	"log"
	"net/http"
	"net/netip"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/neoautomata/moneytracker/internal/auth"
	"github.com/neoautomata/moneytracker/internal/fx"
	"github.com/neoautomata/moneytracker/internal/model"
	"github.com/neoautomata/moneytracker/internal/money"
	"github.com/neoautomata/moneytracker/internal/store"
)

//go:embed templates/*.html
var templatesFS embed.FS

var (
	tmplFuncs = htmltmpl.FuncMap{
		"renderBal": money.FormatBalance,
		"plusMinus": money.FormatDelta,
		"formatDate": func(t time.Time) string {
			return t.Format("Mon. Jan. _2, 2006 15:04")
		},
	}
	pageTemplate      = htmltmpl.Must(htmltmpl.New("page.html").Funcs(tmplFuncs).ParseFS(templatesFS, "templates/styles.html", "templates/page.html"))
	authCheckTemplate = htmltmpl.Must(htmltmpl.New("auth_check.html").ParseFS(templatesFS, "templates/auth_check.html"))
	adminTemplate     = htmltmpl.Must(htmltmpl.New("admin.html").Funcs(tmplFuncs).ParseFS(templatesFS, "templates/styles.html", "templates/admin.html"))
	setupTemplate     = htmltmpl.Must(htmltmpl.New("setup.html").Funcs(tmplFuncs).ParseFS(templatesFS, "templates/styles.html", "templates/setup.html"))

	homeStatusMessages = map[string]string{
		"updated":       "The server saved the balance adjustment.",
		"admin_created": "The server created the first administrator account.",
	}

	adminStatusMessages = map[string]string{
		"settings_saved": "The server saved the settings.",
		"kid_created":    "The server created the child account.",
		"kid_updated":    "The server updated the child account.",
		"kid_deleted":    "The server deleted the child account.",
		"user_created":   "The server created the user account.",
		"user_updated":   "The server updated the user account.",
		"user_deleted":   "The server deleted the user account.",
	}
)

const (
	homeStatusCookieName = "moneytracker_status"
	maxNoteBytes         = 4096
)

type cspNonceContextKey struct{}

// DataStore specifies the storage operations that the web handlers require.
type DataStore interface {
	LoadHomeData(ctx context.Context, noteCount int, now time.Time) (store.HomeData, error)
	RecordAdjustment(ctx context.Context, author string, noteText string, adjustments map[int64]int64, now time.Time) error
	GetUserByUsername(ctx context.Context, username string) (model.User, error)

	Settings(ctx context.Context) (model.Settings, error)
	UpdateSettings(ctx context.Context, set model.Settings) error
	ListKids(ctx context.Context, loc *time.Location) ([]model.Kid, error)
	CreateKid(ctx context.Context, name string, initialBalance int64, allowance int64, lastAllowance time.Time, author string, birthdayMonth int, birthdayDay int, now time.Time) (model.Kid, error)
	UpdateKid(ctx context.Context, id int64, name string, allowance int64, lastAllowance time.Time, birthdayMonth int, birthdayDay int, now time.Time) error
	DeleteKid(ctx context.Context, id int64) error
	ListUsers(ctx context.Context) ([]model.User, error)
	CreateUser(ctx context.Context, username string, isAdmin bool) (model.User, error)
	SetUserAdmin(ctx context.Context, id int64, isAdmin bool) error
	DeleteUser(ctx context.Context, id int64) error
	CountAdmins(ctx context.Context) (int, error)
	BootstrapFirstAdmin(ctx context.Context, username string) (bool, error)
}

// RateProvider fetches exchange rates for currency conversion.
type RateProvider interface {
	Rate(ctx context.Context, from, to string) (fx.Rate, error)
	Rates(ctx context.Context, sources []string, to string) (map[string]fx.Rate, map[string]error)
}

type pageData struct {
	CSPNonce         string
	PageTitle        string
	Currency         string
	SourceCurrencies []string
	NoteCount        int
	MaxNoteCount     int
	KidCount         int
	Kids             []model.Kid
	Notes            []model.Note
	CSRFToken        string
	NeedsAdminSetup  bool
	IsAdmin          bool
	AllowanceWarning string
	StatusMessage    string
	ErrorMessage     string
	NoteValue        string
	AdjustValues     map[int64]string
	AdjustCurrencies map[int64]string
	Version          string
}

type setupPageData struct {
	CSPNonce       string
	CSRFToken      string
	LockedUsername string
	Username       string
	ErrorMessage   string
	Version        string
}

type authCheckPageData struct {
	CSPNonce string
}

type settingsFormValues struct {
	PageTitle                  string
	Currency                   string
	SourceCurrencies           string
	Timezone                   string
	DefaultNoteCount           string
	MaxNoteCount               string
	AllowanceAuthor            string
	BirthdayAllowanceIncrement string
}

type addKidFormValues struct {
	Name           string
	BirthdayMonth  string
	BirthdayDay    string
	InitialBalance string
	Allowance      string
	LastAllowance  string
}

type addUserFormValues struct {
	Username string
	IsAdmin  bool
}

type adminFormState struct {
	SettingsForm *settingsFormValues
	AddKid       *addKidFormValues
	EditKidID    int64
	EditKid      *addKidFormValues
	AddUser      *addUserFormValues
}

type adminPageData struct {
	CSPNonce      string
	PageTitle     string
	Settings      model.Settings
	SettingsForm  settingsFormValues
	Kids          []adminKidItem
	Users         []model.User
	OpenAddKid    bool
	AddKid        addKidFormValues
	OpenAddUser   bool
	AddUser       addUserFormValues
	StatusMessage string
	ErrorMessage  string
	CSRFToken     string
	Version       string
}

type adminKidItem struct {
	ID                int64
	Name              string
	Birthday          string
	BirthdayMonth     int
	BirthdayDay       int
	Balance           string
	Allowance         string
	LastAllowance     string
	EditName          string
	EditBirthdayMonth string
	EditBirthdayDay   string
	EditAllowance     string
	EditLastAllowance string
}

type webServer struct {
	store          DataStore
	authHeader     string
	trustedProxies []netip.Prefix
	nowFunc        func() time.Time
	logger         *log.Logger
	rates          RateProvider
	version        string
	adminMux       *http.ServeMux
	adminHandler   http.Handler
}

// NewHandler constructs an HTTP handler with registered application routes.
func NewHandler(ds DataStore, authHeader string, trustedProxies []netip.Prefix, nowFunc func() time.Time, logger *log.Logger, rates RateProvider, appVersion string) http.Handler {
	if nowFunc == nil {
		nowFunc = time.Now
	}
	if logger == nil {
		logger = log.New(os.Stderr, "", log.LstdFlags)
	}
	ws := &webServer{
		store:          ds,
		authHeader:     authHeader,
		trustedProxies: trustedProxies,
		nowFunc:        nowFunc,
		logger:         logger,
		rates:          rates,
		version:        strings.TrimSpace(appVersion),
		adminMux:       http.NewServeMux(),
	}

	ws.adminMux.HandleFunc("GET /admin", ws.handleAdminDashboard)
	ws.adminMux.HandleFunc("GET /admin/{$}", ws.handleAdminDashboard)
	ws.adminMux.HandleFunc("GET /admin/check", ws.handleAdminCheck)
	ws.adminMux.HandleFunc("HEAD /admin/check", ws.handleAdminCheck)
	ws.adminMux.HandleFunc("POST /admin/settings", ws.handleAdminSettingsPost)
	ws.adminMux.HandleFunc("POST /admin/kids/create", ws.handleAdminKidsCreatePost)
	ws.adminMux.HandleFunc("POST /admin/kids/update", ws.handleAdminKidsUpdatePost)
	ws.adminMux.HandleFunc("POST /admin/kids/delete", ws.handleAdminKidsDeletePost)
	ws.adminMux.HandleFunc("POST /admin/users/create", ws.handleAdminUsersCreatePost)
	ws.adminMux.HandleFunc("POST /admin/users/update", ws.handleAdminUsersUpdatePost)
	ws.adminMux.HandleFunc("POST /admin/users/delete", ws.handleAdminUsersDeletePost)

	ws.adminHandler = auth.RequireAdmin(ws.store, ws.authHeader, ws.trustedProxies)(ws.adminMux)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", ws.handleHome)
	mux.HandleFunc("GET /rates", ws.handleRates)
	mux.HandleFunc("GET /update", ws.handleUpdateAuthCheck)
	mux.HandleFunc("HEAD /update", ws.handleUpdateAuthCheck)
	mux.HandleFunc("POST /update", ws.handleUpdatePost)

	mux.HandleFunc("/admin", ws.handleAdmin)
	mux.HandleFunc("/admin/", ws.handleAdmin)

	return ws.securityHeaders(mux)
}

func generateCSPNonce() string {
	raw := make([]byte, 16)
	_, _ = rand.Read(raw)
	return hex.EncodeToString(raw)
}

func cspNonceFromContext(ctx context.Context) string {
	nonce, _ := ctx.Value(cspNonceContextKey{}).(string)
	return nonce
}

func (ws *webServer) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nonce := generateCSPNonce()

		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Cache-Control", "no-store")

		varyHeader := "Cookie"
		if ws.authHeader != "" && !strings.EqualFold(ws.authHeader, "Cookie") {
			varyHeader = "Cookie, " + ws.authHeader
		}
		w.Header().Set("Vary", varyHeader)

		w.Header().Set(
			"Content-Security-Policy",
			fmt.Sprintf("default-src 'none'; script-src 'nonce-%s'; style-src 'nonce-%s'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'", nonce, nonce),
		)

		ctx := context.WithValue(r.Context(), cspNonceContextKey{}, nonce)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (ws *webServer) handleHome(w http.ResponseWriter, r *http.Request) {
	noteCount := 0
	if rawCount := r.URL.Query().Get("note_count"); rawCount != "" {
		if parsed, err := strconv.Atoi(rawCount); err == nil && parsed > 0 {
			noteCount = parsed
		}
	}

	var statusMsg string
	if r.Method != http.MethodHead {
		statusMsg = ws.consumeHomeStatusCookie(w, r)
	}
	ws.renderHome(w, r, http.StatusOK, noteCount, statusMsg, "", "", nil, nil)
}

func (ws *webServer) renderHome(w http.ResponseWriter, r *http.Request, statusCode int, noteCount int, statusMsg string, errMsg string, noteVal string, adjustVals map[int64]string, adjustCurrencies map[int64]string) {
	data, err := ws.store.LoadHomeData(r.Context(), noteCount, ws.nowFunc())
	if err != nil {
		http.Error(w, "The server failed to load tracker data.", http.StatusInternalServerError)
		return
	}

	var allowanceWarning string
	if data.AllowanceError != nil {
		ws.logger.Printf("The server failed to apply scheduled allowances: %v", data.AllowanceError)
		allowanceWarning = "The server could not apply some scheduled allowances. Check the server logs."
	}

	csrfToken := auth.EnsureCSRFToken(w, r, ws.trustedProxies)

	effectiveNoteCount := data.EffectiveNoteCount
	if effectiveNoteCount <= 0 {
		if data.Settings.MaxNoteCount > 0 {
			if validated, err := model.ValidateNoteCount(noteCount, data.Settings.MaxNoteCount); err == nil {
				effectiveNoteCount = validated
			} else {
				effectiveNoteCount = data.Settings.DefaultNoteCount
			}
		} else if noteCount > 0 {
			effectiveNoteCount = noteCount
		} else {
			effectiveNoteCount = data.Settings.DefaultNoteCount
		}
	}

	viewData := pageData{
		CSPNonce:         cspNonceFromContext(r.Context()),
		PageTitle:        data.Settings.PageTitle,
		Currency:         data.Settings.Currency,
		SourceCurrencies: data.Settings.EffectiveSourceCurrencies(),
		NoteCount:        effectiveNoteCount,
		MaxNoteCount:     data.Settings.MaxNoteCount,
		KidCount:         len(data.Kids),
		Kids:             data.Kids,
		Notes:            data.Notes,
		CSRFToken:        csrfToken,
		NeedsAdminSetup:  data.NeedsAdminSetup,
		IsAdmin:          ws.isRequestAdmin(r),
		AllowanceWarning: allowanceWarning,
		StatusMessage:    statusMsg,
		ErrorMessage:     errMsg,
		NoteValue:        noteVal,
		AdjustValues:     adjustVals,
		AdjustCurrencies: adjustCurrencies,
		Version:          ws.version,
	}

	var buf bytes.Buffer
	if err := pageTemplate.Execute(&buf, viewData); err != nil {
		http.Error(w, "The server failed to render the page template.", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(statusCode)
	_, _ = w.Write(buf.Bytes())
}

func (ws *webServer) respondHomeError(w http.ResponseWriter, r *http.Request, statusCode int, msg string, noteCount int, noteVal string, adjustVals map[int64]string, adjustCurrencies map[int64]string) {
	if wantsHTML(r) {
		ws.renderHome(w, r, statusCode, noteCount, "", msg, noteVal, adjustVals, adjustCurrencies)
		return
	}
	http.Error(w, msg, statusCode)
}

type rateEntryJSON struct {
	Rate string `json:"rate"`
	Date string `json:"date"`
}

type ratesResponseJSON struct {
	Target string                   `json:"target"`
	Rates  map[string]rateEntryJSON `json:"rates"`
	Errors map[string]string        `json:"errors,omitempty"`
}

func (ws *webServer) handleRates(w http.ResponseWriter, r *http.Request) {
	settings, err := ws.store.Settings(r.Context())
	if err != nil {
		http.Error(w, "The server failed to load system settings.", http.StatusInternalServerError)
		return
	}

	sources := settings.EffectiveSourceCurrencies()
	resp := ratesResponseJSON{
		Target: settings.Currency,
		Rates:  make(map[string]rateEntryJSON, len(sources)),
	}

	if len(sources) > 0 {
		if ws.rates == nil {
			resp.Errors = make(map[string]string, len(sources))
			for _, src := range sources {
				resp.Errors[src] = fmt.Sprintf("The exchange rate for %s to %s is unavailable.", src, settings.Currency)
			}
		} else {
			ratesMap, errsMap := ws.rates.Rates(r.Context(), sources, settings.Currency)
			for code, rate := range ratesMap {
				resp.Rates[code] = rateEntryJSON{
					Rate: rate.Value,
					Date: rate.Date,
				}
			}
			if len(errsMap) > 0 {
				resp.Errors = make(map[string]string, len(errsMap))
				for code, rateErr := range errsMap {
					if errors.Is(rateErr, fx.ErrUnsupportedCurrency) {
						resp.Errors[code] = fmt.Sprintf("The rate provider does not support %s to %s.", code, settings.Currency)
					} else {
						resp.Errors[code] = fmt.Sprintf("The exchange rate for %s to %s is unavailable.", code, settings.Currency)
					}
				}
			}
		}
	}

	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(resp); err != nil {
		http.Error(w, "The server failed to encode exchange rates.", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

// isRequestAdmin checks whether the request authenticates as an administrator.
func (ws *webServer) isRequestAdmin(r *http.Request) bool {
	username, ok := auth.IdentityFromRequest(r, ws.authHeader, ws.trustedProxies)
	if !ok {
		return false
	}
	user, err := ws.store.GetUserByUsername(r.Context(), username)
	if err != nil {
		return false
	}
	return user.IsAdmin
}

func hasVerifiedPeer(ctx context.Context) bool {
	peer, ok := auth.PeerIdentityFromContext(ctx)
	if !ok {
		return false
	}
	return model.ValidateUsername(strings.TrimSpace(peer)) == nil
}

func (ws *webServer) renderAuthCheck(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	var buf bytes.Buffer
	if err := authCheckTemplate.Execute(&buf, authCheckPageData{
		CSPNonce: cspNonceFromContext(r.Context()),
	}); err != nil {
		http.Error(w, "The server failed to render the authentication check.", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

func (ws *webServer) handleUpdateAuthCheck(w http.ResponseWriter, r *http.Request) {
	if !r.URL.Query().Has("check") {
		w.Header().Set("Allow", "POST")
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	auth.RequireUser(ws.store, ws.authHeader, ws.trustedProxies)(http.HandlerFunc(ws.renderAuthCheck)).ServeHTTP(w, r)
}

func validateNoteText(note string) (string, bool) {
	if len(note) > maxNoteBytes {
		return fmt.Sprintf("The note exceeds %d bytes.", maxNoteBytes), false
	}
	for _, r := range note {
		if r == 0 || (unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t') {
			return "The note contains invalid control characters.", false
		}
	}
	return "", true
}

func (ws *webServer) handleUpdatePost(w http.ResponseWriter, r *http.Request) {
	auth.RequireUser(ws.store, ws.authHeader, ws.trustedProxies)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ws.parseCSRFForm(w, r) {
			return
		}

		user, ok := auth.UserFromContext(r.Context())
		if !ok {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}

		if len(r.PostForm["note"]) > 1 || len(r.PostForm["note_count"]) > 1 {
			ws.respondHomeError(w, r, http.StatusBadRequest, "The request contains duplicate form fields.", 0, "", nil, nil)
			return
		}

		noteCount := 0
		if rawCount := strings.TrimSpace(r.PostFormValue("note_count")); rawCount != "" {
			if count, err := strconv.Atoi(rawCount); err == nil && count > 0 {
				noteCount = count
			}
		}

		rawNoteText := strings.TrimSpace(r.PostFormValue("note"))
		rawAdjustments := make(map[int64]string)
		rawCurrencies := make(map[int64]string)
		var invalidID bool
		var duplicateField bool

		for key, values := range r.PostForm {
			if len(values) == 0 {
				continue
			}
			if strings.HasPrefix(key, "balance_currency_") {
				if len(values) > 1 {
					duplicateField = true
					continue
				}
				idStr := strings.TrimPrefix(key, "balance_currency_")
				kidID, err := strconv.ParseInt(idStr, 10, 64)
				if err != nil || kidID <= 0 {
					invalidID = true
					continue
				}
				val := strings.TrimSpace(values[0])
				if val != "" {
					rawCurrencies[kidID] = strings.ToUpper(val)
				}
				continue
			}
			if !strings.HasPrefix(key, "balance_adjust_") {
				continue
			}
			if len(values) > 1 {
				duplicateField = true
				continue
			}
			idStr := strings.TrimPrefix(key, "balance_adjust_")
			kidID, err := strconv.ParseInt(idStr, 10, 64)
			if err != nil || kidID <= 0 {
				invalidID = true
				continue
			}
			val := strings.TrimSpace(values[0])
			if val == "" {
				continue
			}
			rawAdjustments[kidID] = val
		}

		if duplicateField {
			ws.respondHomeError(w, r, http.StatusBadRequest, "The request contains duplicate form fields.", noteCount, rawNoteText, rawAdjustments, rawCurrencies)
			return
		}
		if invalidID {
			ws.respondHomeError(w, r, http.StatusBadRequest, "The request contains an invalid child account identifier.", noteCount, rawNoteText, rawAdjustments, rawCurrencies)
			return
		}
		if msg, ok := validateNoteText(rawNoteText); !ok {
			ws.respondHomeError(w, r, http.StatusBadRequest, msg, noteCount, rawNoteText, rawAdjustments, rawCurrencies)
			return
		}

		kidIDs := make([]int64, 0, len(rawAdjustments))
		for kidID := range rawAdjustments {
			kidIDs = append(kidIDs, kidID)
		}
		sort.Slice(kidIDs, func(i, j int) bool { return kidIDs[i] < kidIDs[j] })

		nonZeroKidIDs := make([]int64, 0, len(kidIDs))
		parsedRaw := make(map[int64]int64, len(kidIDs))
		hasCurrencyField := false
		for _, kidID := range kidIDs {
			diff, err := money.ParseAmount(rawAdjustments[kidID])
			if err != nil {
				ws.respondHomeError(w, r, http.StatusBadRequest, fmt.Sprintf("The request contains an invalid adjustment amount: %v", err), noteCount, rawNoteText, rawAdjustments, rawCurrencies)
				return
			}
			if diff == 0 {
				continue
			}
			nonZeroKidIDs = append(nonZeroKidIDs, kidID)
			parsedRaw[kidID] = diff
			if rawCurrencies[kidID] != "" {
				hasCurrencyField = true
			}
		}

		if len(nonZeroKidIDs) == 0 && rawNoteText == "" {
			ws.respondHomeError(w, r, http.StatusBadRequest, store.ErrNoChanges.Error(), noteCount, rawNoteText, rawAdjustments, rawCurrencies)
			return
		}

		type conversionRecord struct {
			kidID          int64
			rawMinor       int64
			sourceCurrency string
			convertedMinor int64
			targetCurrency string
			rateValue      string
		}

		adjustments := make(map[int64]int64, len(parsedRaw))
		var conversions []conversionRecord
		var settings model.Settings
		var settingsLoaded bool
		var kidNames map[int64]string

		if hasCurrencyField {
			var err error
			settings, err = ws.store.Settings(r.Context())
			if err != nil {
				http.Error(w, "The server failed to load system settings.", http.StatusInternalServerError)
				return
			}
			settingsLoaded = true

			allowedSources := make(map[string]struct{})
			for _, src := range settings.EffectiveSourceCurrencies() {
				allowedSources[src] = struct{}{}
			}
			targetCurrency := strings.ToUpper(strings.TrimSpace(settings.Currency))

			needsForeignRate := false
			for _, kidID := range nonZeroKidIDs {
				selectedCurrency := rawCurrencies[kidID]
				if selectedCurrency == "" || selectedCurrency == targetCurrency {
					continue
				}
				if _, ok := allowedSources[selectedCurrency]; !ok {
					ws.respondHomeError(w, r, http.StatusBadRequest, fmt.Sprintf("System settings do not include currency %s for conversion.", selectedCurrency), noteCount, rawNoteText, rawAdjustments, rawCurrencies)
					return
				}
				needsForeignRate = true
			}

			if needsForeignRate {
				loc, err := time.LoadLocation(settings.Timezone)
				if err != nil {
					loc = time.UTC
				}
				kids, err := ws.store.ListKids(r.Context(), loc)
				if err != nil {
					http.Error(w, "The server failed to load child accounts.", http.StatusInternalServerError)
					return
				}
				kidNames = make(map[int64]string, len(kids))
				for _, k := range kids {
					kidNames[k.ID] = k.Name
				}
				for _, kidID := range nonZeroKidIDs {
					if _, exists := kidNames[kidID]; !exists {
						ws.respondHomeError(w, r, http.StatusBadRequest, store.ErrChildNotFound.Error(), noteCount, rawNoteText, rawAdjustments, rawCurrencies)
						return
					}
				}
			}

			fetchedRates := make(map[string]fx.Rate)
			for _, kidID := range nonZeroKidIDs {
				rawDiff := parsedRaw[kidID]
				selectedCurrency := rawCurrencies[kidID]
				if selectedCurrency == "" || selectedCurrency == targetCurrency {
					adjustments[kidID] = rawDiff
					continue
				}
				rate, ok := fetchedRates[selectedCurrency]
				if !ok {
					if ws.rates == nil {
						ws.respondHomeError(w, r, http.StatusServiceUnavailable, fmt.Sprintf("The exchange rate for %s to %s is unavailable.", selectedCurrency, settings.Currency), noteCount, rawNoteText, rawAdjustments, rawCurrencies)
						return
					}
					var rateErr error
					rate, rateErr = ws.rates.Rate(r.Context(), selectedCurrency, settings.Currency)
					if rateErr != nil {
						if errors.Is(rateErr, fx.ErrUnsupportedCurrency) {
							ws.respondHomeError(w, r, http.StatusBadRequest, fmt.Sprintf("The rate provider does not support %s to %s.", selectedCurrency, settings.Currency), noteCount, rawNoteText, rawAdjustments, rawCurrencies)
							return
						}
						ws.respondHomeError(w, r, http.StatusServiceUnavailable, fmt.Sprintf("The exchange rate for %s to %s is unavailable.", selectedCurrency, settings.Currency), noteCount, rawNoteText, rawAdjustments, rawCurrencies)
						return
					}
					fetchedRates[selectedCurrency] = rate
				}

				convertedDiff, err := fx.ConvertMinorUnits(rawDiff, rate.Value)
				if err != nil {
					if errors.Is(err, money.ErrAmountOverflow) {
						ws.respondHomeError(w, r, http.StatusBadRequest, "The balance adjustment exceeds integer limits.", noteCount, rawNoteText, rawAdjustments, rawCurrencies)
						return
					}
					ws.respondHomeError(w, r, http.StatusServiceUnavailable, fmt.Sprintf("The exchange rate for %s to %s is unavailable.", selectedCurrency, settings.Currency), noteCount, rawNoteText, rawAdjustments, rawCurrencies)
					return
				}
				if rawDiff != 0 && convertedDiff == 0 {
					ws.respondHomeError(w, r, http.StatusBadRequest, "The converted amount rounds to zero.", noteCount, rawNoteText, rawAdjustments, rawCurrencies)
					return
				}

				adjustments[kidID] = convertedDiff
				conversions = append(conversions, conversionRecord{
					kidID:          kidID,
					rawMinor:       rawDiff,
					sourceCurrency: selectedCurrency,
					convertedMinor: convertedDiff,
					targetCurrency: settings.Currency,
					rateValue:      rate.Value,
				})
			}
		} else {
			for kidID, diff := range parsedRaw {
				adjustments[kidID] = diff
			}
		}

		noteText := rawNoteText
		if len(conversions) > 0 {
			lines := make([]string, 0, len(conversions))
			for _, c := range conversions {
				kidName := kidNames[c.kidID]
				if kidName == "" {
					kidName = fmt.Sprintf("Child %d", c.kidID)
				}
				lines = append(lines, fmt.Sprintf("%s: %s %s at %s = %s %s", kidName, money.FormatDelta(c.rawMinor), c.sourceCurrency, c.rateValue, money.FormatDelta(c.convertedMinor), c.targetCurrency))
			}
			conversionNote := strings.Join(lines, "\n")
			if noteText == "" {
				noteText = conversionNote
			} else {
				noteText = noteText + "\n" + conversionNote
			}
		}

		if err := ws.store.RecordAdjustment(r.Context(), user.Username, noteText, adjustments, ws.nowFunc()); err != nil {
			if errors.Is(err, store.ErrChildNotFound) || errors.Is(err, store.ErrNoChanges) {
				ws.respondHomeError(w, r, http.StatusBadRequest, err.Error(), noteCount, rawNoteText, rawAdjustments, rawCurrencies)
				return
			}
			if errors.Is(err, money.ErrAmountOverflow) {
				ws.respondHomeError(w, r, http.StatusBadRequest, "The balance adjustment exceeds integer limits.", noteCount, rawNoteText, rawAdjustments, rawCurrencies)
				return
			}
			http.Error(w, "The server failed to record the adjustment.", http.StatusInternalServerError)
			return
		}

		redirectTarget := "/"
		if noteCount > 0 {
			if !settingsLoaded {
				if loaded, err := ws.store.Settings(r.Context()); err == nil {
					settings = loaded
				}
			}
			if settings.MaxNoteCount > 0 {
				if validated, err := model.ValidateNoteCount(noteCount, settings.MaxNoteCount); err == nil {
					redirectTarget = fmt.Sprintf("/?note_count=%d", validated)
				}
			} else if noteCount <= 10000 {
				redirectTarget = fmt.Sprintf("/?note_count=%d", noteCount)
			}
		}

		ws.setHomeStatusCookie(w, r, "updated")
		http.Redirect(w, r, redirectTarget, http.StatusSeeOther)
	})).ServeHTTP(w, r)
}

func (ws *webServer) handleAdmin(w http.ResponseWriter, r *http.Request) {
	count, err := ws.store.CountAdmins(r.Context())
	if err != nil {
		http.Error(w, "The server failed to count administrators.", http.StatusInternalServerError)
		return
	}

	if count == 0 {
		if (len(ws.trustedProxies) > 0 || auth.IsPeerAuthRequired(r.Context())) && !auth.IsTrustedProxy(r, ws.trustedProxies) && !hasVerifiedPeer(r.Context()) {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}

		switch r.URL.Path {
		case "/admin/setup", "/admin/setup/":
			switch r.Method {
			case http.MethodGet, http.MethodHead:
				ws.handleSetupGet(w, r)
			case http.MethodPost:
				ws.handleAdminSetupPost(w, r)
			default:
				w.Header().Set("Allow", "GET, HEAD, POST")
				http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			}
		case "/admin", "/admin/":
			switch r.Method {
			case http.MethodGet, http.MethodHead:
				ws.handleSetupGet(w, r)
			case http.MethodPost:
				http.Error(w, "Forbidden", http.StatusForbidden)
			default:
				w.Header().Set("Allow", "GET, HEAD")
				http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			}
		default:
			http.Error(w, "Forbidden", http.StatusForbidden)
		}
		return
	}

	if r.URL.Path == "/admin/setup" || r.URL.Path == "/admin/setup/" {
		http.Error(w, "The server already has an administrator account.", http.StatusForbidden)
		return
	}

	ws.adminHandler.ServeHTTP(w, r)
}

func (ws *webServer) handleSetupGet(w http.ResponseWriter, r *http.Request) {
	lockedUser, _ := auth.IdentityFromRequest(r, ws.authHeader, ws.trustedProxies)
	ws.renderSetup(w, r, http.StatusOK, lockedUser, "", "")
}

func (ws *webServer) renderSetup(w http.ResponseWriter, r *http.Request, statusCode int, lockedUsername string, username string, errMsg string) {
	csrfToken := auth.EnsureCSRFToken(w, r, ws.trustedProxies)
	data := setupPageData{
		CSPNonce:       cspNonceFromContext(r.Context()),
		CSRFToken:      csrfToken,
		LockedUsername: lockedUsername,
		Username:       username,
		ErrorMessage:   errMsg,
		Version:        ws.version,
	}

	var buf bytes.Buffer
	if err := setupTemplate.Execute(&buf, data); err != nil {
		http.Error(w, "The server failed to render the setup template.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(statusCode)
	_, _ = w.Write(buf.Bytes())
}

func (ws *webServer) handleAdminSetupPost(w http.ResponseWriter, r *http.Request) {
	if !ws.parseCSRFForm(w, r) {
		return
	}

	verifiedUser, hasVerifiedUser := auth.IdentityFromRequest(r, ws.authHeader, ws.trustedProxies)
	username := strings.TrimSpace(r.PostFormValue("username"))
	if hasVerifiedUser {
		username = verifiedUser
	}

	if err := model.ValidateUsername(username); err != nil {
		if wantsHTML(r) {
			ws.renderSetup(w, r, http.StatusBadRequest, verifiedUser, username, err.Error())
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	created, err := ws.store.BootstrapFirstAdmin(r.Context(), username)
	if err != nil {
		if errors.Is(err, model.ErrAdminAlreadyExists) {
			http.Error(w, "The server already has an administrator account.", http.StatusForbidden)
			return
		}
		http.Error(w, "The server failed to initialize the administrator account.", http.StatusInternalServerError)
		return
	}
	if !created {
		http.Error(w, "The server already has an administrator account.", http.StatusForbidden)
		return
	}

	ws.logger.Printf("The server initialized the first administrator account %q.", username)

	if hasVerifiedUser {
		http.Redirect(w, r, "/admin", http.StatusSeeOther)
		return
	}

	ws.setHomeStatusCookie(w, r, "admin_created")
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (ws *webServer) handleAdminDashboard(w http.ResponseWriter, r *http.Request) {
	rawStatus := r.URL.Query().Get("status")
	statusMsg := adminStatusMessages[rawStatus]
	ws.renderAdminDashboard(w, r, http.StatusOK, statusMsg, "", nil)
}

func (ws *webServer) renderAdminDashboard(w http.ResponseWriter, r *http.Request, statusCode int, statusMsg string, errMsg string, formState *adminFormState) {
	settings, err := ws.store.Settings(r.Context())
	if err != nil {
		http.Error(w, "The server failed to load system settings.", http.StatusInternalServerError)
		return
	}

	loc, err := time.LoadLocation(settings.Timezone)
	if err != nil {
		loc = time.UTC
	}

	kids, err := ws.store.ListKids(r.Context(), loc)
	if err != nil {
		http.Error(w, "The server failed to load child accounts.", http.StatusInternalServerError)
		return
	}

	users, err := ws.store.ListUsers(r.Context())
	if err != nil {
		http.Error(w, "The server failed to load user accounts.", http.StatusInternalServerError)
		return
	}

	kidItems := make([]adminKidItem, len(kids))
	for i, k := range kids {
		bdayStr := "Unset"
		var bdayMonthStr, bdayDayStr string
		if k.BirthdayMonth > 0 && k.BirthdayDay > 0 {
			bdayStr = fmt.Sprintf("%02d-%02d", k.BirthdayMonth, k.BirthdayDay)
			bdayMonthStr = strconv.Itoa(k.BirthdayMonth)
			bdayDayStr = strconv.Itoa(k.BirthdayDay)
		}
		allowanceFmt := money.FormatBalance(k.Allowance)
		lastAllowanceFmt := k.LastAllowance.In(loc).Format("2006-01-02")

		item := adminKidItem{
			ID:                k.ID,
			Name:              k.Name,
			Birthday:          bdayStr,
			BirthdayMonth:     k.BirthdayMonth,
			BirthdayDay:       k.BirthdayDay,
			Balance:           money.FormatBalance(k.Balance),
			Allowance:         allowanceFmt,
			LastAllowance:     lastAllowanceFmt,
			EditName:          k.Name,
			EditBirthdayMonth: bdayMonthStr,
			EditBirthdayDay:   bdayDayStr,
			EditAllowance:     allowanceFmt,
			EditLastAllowance: lastAllowanceFmt,
		}
		if formState != nil && formState.EditKid != nil && formState.EditKidID == k.ID {
			item.EditName = formState.EditKid.Name
			item.EditBirthdayMonth = formState.EditKid.BirthdayMonth
			item.EditBirthdayDay = formState.EditKid.BirthdayDay
			item.EditAllowance = formState.EditKid.Allowance
			item.EditLastAllowance = formState.EditKid.LastAllowance
		}
		kidItems[i] = item
	}

	csrfToken := auth.EnsureCSRFToken(w, r, ws.trustedProxies)

	sourceCodes, _ := model.ParseSourceCurrencies(settings.SourceCurrencies)
	settingsForm := settingsFormValues{
		PageTitle:                  settings.PageTitle,
		Currency:                   settings.Currency,
		SourceCurrencies:           strings.Join(sourceCodes, ", "),
		Timezone:                   settings.Timezone,
		DefaultNoteCount:           strconv.Itoa(settings.DefaultNoteCount),
		MaxNoteCount:               strconv.Itoa(settings.MaxNoteCount),
		AllowanceAuthor:            settings.AllowanceAuthor,
		BirthdayAllowanceIncrement: money.FormatBalance(settings.BirthdayAllowanceIncrement),
	}
	if formState != nil && formState.SettingsForm != nil {
		settingsForm = *formState.SettingsForm
	}

	openAddKid := len(kidItems) == 0
	addKid := addKidFormValues{
		InitialBalance: "0.00",
		Allowance:      "0.00",
	}
	if formState != nil && formState.AddKid != nil {
		openAddKid = true
		addKid = *formState.AddKid
	}

	openAddUser := false
	var addUser addUserFormValues
	if formState != nil && formState.AddUser != nil {
		openAddUser = true
		addUser = *formState.AddUser
	}

	data := adminPageData{
		CSPNonce:      cspNonceFromContext(r.Context()),
		PageTitle:     settings.PageTitle,
		Settings:      settings,
		SettingsForm:  settingsForm,
		Kids:          kidItems,
		Users:         users,
		OpenAddKid:    openAddKid,
		AddKid:        addKid,
		OpenAddUser:   openAddUser,
		AddUser:       addUser,
		StatusMessage: statusMsg,
		ErrorMessage:  errMsg,
		CSRFToken:     csrfToken,
		Version:       ws.version,
	}

	var buf bytes.Buffer
	if err := adminTemplate.Execute(&buf, data); err != nil {
		http.Error(w, "The server failed to render the administration template.", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(statusCode)
	_, _ = w.Write(buf.Bytes())
}

func (ws *webServer) respondAdminError(w http.ResponseWriter, r *http.Request, statusCode int, msg string, formState *adminFormState) {
	if wantsHTML(r) {
		ws.renderAdminDashboard(w, r, statusCode, "", msg, formState)
		return
	}
	http.Error(w, msg, statusCode)
}

func (ws *webServer) handleAdminCheck(w http.ResponseWriter, r *http.Request) {
	ws.renderAuthCheck(w, r)
}

func (ws *webServer) handleAdminSettingsPost(w http.ResponseWriter, r *http.Request) {
	if !ws.parseCSRFForm(w, r) {
		return
	}

	rawPageTitle := strings.TrimSpace(r.PostFormValue("page_title"))
	rawCurrency := strings.TrimSpace(r.PostFormValue("currency"))
	rawSources := strings.TrimSpace(r.PostFormValue("source_currencies"))
	rawTimezone := strings.TrimSpace(r.PostFormValue("timezone"))
	rawDefNotes := strings.TrimSpace(r.PostFormValue("default_note_count"))
	rawMaxNotes := strings.TrimSpace(r.PostFormValue("max_note_count"))
	rawAllowanceAuthor := strings.TrimSpace(r.PostFormValue("allowance_author"))
	rawBdayInc := strings.TrimSpace(r.PostFormValue("birthday_allowance_increment"))

	formState := &adminFormState{
		SettingsForm: &settingsFormValues{
			PageTitle:                  rawPageTitle,
			Currency:                   rawCurrency,
			SourceCurrencies:           rawSources,
			Timezone:                   rawTimezone,
			DefaultNoteCount:           rawDefNotes,
			MaxNoteCount:               rawMaxNotes,
			AllowanceAuthor:            rawAllowanceAuthor,
			BirthdayAllowanceIncrement: rawBdayInc,
		},
	}

	defNotes, err := strconv.Atoi(rawDefNotes)
	if err != nil {
		ws.respondAdminError(w, r, http.StatusBadRequest, "The request contains an invalid default note count.", formState)
		return
	}

	maxNotes, err := strconv.Atoi(rawMaxNotes)
	if err != nil {
		ws.respondAdminError(w, r, http.StatusBadRequest, "The request contains an invalid maximum note count.", formState)
		return
	}

	bdayIncStr := rawBdayInc
	if bdayIncStr == "" {
		bdayIncStr = "0.00"
	}
	bdayInc, err := money.ParseAmount(bdayIncStr)
	if err != nil {
		ws.respondAdminError(w, r, http.StatusBadRequest, "The request contains an invalid birthday allowance increment.", formState)
		return
	}
	if bdayInc < 0 {
		ws.respondAdminError(w, r, http.StatusBadRequest, "The birthday allowance increment must not be negative.", formState)
		return
	}

	normalizedSources, err := model.NormalizeSourceCurrencies(rawSources)
	if err != nil {
		ws.respondAdminError(w, r, http.StatusBadRequest, err.Error(), formState)
		return
	}

	newSettings := model.Settings{
		PageTitle:                  rawPageTitle,
		Currency:                   rawCurrency,
		SourceCurrencies:           normalizedSources,
		Timezone:                   rawTimezone,
		DefaultNoteCount:           defNotes,
		MaxNoteCount:               maxNotes,
		AllowanceAuthor:            rawAllowanceAuthor,
		BirthdayAllowanceIncrement: bdayInc,
	}

	if err := model.ValidateSettings(newSettings); err != nil {
		ws.respondAdminError(w, r, http.StatusBadRequest, err.Error(), formState)
		return
	}

	if err := ws.store.UpdateSettings(r.Context(), newSettings); err != nil {
		http.Error(w, "The server failed to update settings.", http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, "/admin?status=settings_saved", http.StatusSeeOther)
}

func (ws *webServer) handleAdminKidsCreatePost(w http.ResponseWriter, r *http.Request) {
	if !ws.parseCSRFForm(w, r) {
		return
	}

	name := strings.TrimSpace(r.PostFormValue("name"))
	rawInitBal := strings.TrimSpace(r.PostFormValue("initial_balance"))
	rawAllowance := strings.TrimSpace(r.PostFormValue("allowance"))
	rawLastAllowance := strings.TrimSpace(r.PostFormValue("last_allowance"))
	rawBdayMonth := strings.TrimSpace(r.PostFormValue("birthday_month"))
	rawBdayDay := strings.TrimSpace(r.PostFormValue("birthday_day"))

	formState := &adminFormState{
		AddKid: &addKidFormValues{
			Name:           name,
			BirthdayMonth:  rawBdayMonth,
			BirthdayDay:    rawBdayDay,
			InitialBalance: rawInitBal,
			Allowance:      rawAllowance,
			LastAllowance:  rawLastAllowance,
		},
	}

	if err := model.ValidateKidName(name); err != nil {
		ws.respondAdminError(w, r, http.StatusBadRequest, err.Error(), formState)
		return
	}

	initBalStr := rawInitBal
	if initBalStr == "" {
		initBalStr = "0"
	}
	initBal, err := money.ParseAmount(initBalStr)
	if err != nil {
		ws.respondAdminError(w, r, http.StatusBadRequest, fmt.Sprintf("The request contains an invalid initial balance: %v", err), formState)
		return
	}

	allowanceStr := rawAllowance
	if allowanceStr == "" {
		allowanceStr = "0"
	}
	allowance, err := money.ParseAmount(allowanceStr)
	if err != nil {
		ws.respondAdminError(w, r, http.StatusBadRequest, fmt.Sprintf("The request contains an invalid allowance: %v", err), formState)
		return
	}
	if allowance < 0 {
		ws.respondAdminError(w, r, http.StatusBadRequest, "The allowance must not be negative.", formState)
		return
	}

	lastDate, bdayMonth, bdayDay, ok := ws.parseKidScheduleForm(w, r, formState)
	if !ok {
		return
	}

	adminUser, _ := auth.UserFromContext(r.Context())
	author := adminUser.Username
	if author == "" {
		settings, err := ws.store.Settings(r.Context())
		if err != nil {
			http.Error(w, "The server failed to load system settings.", http.StatusInternalServerError)
			return
		}
		author = settings.AllowanceAuthor
	}

	_, err = ws.store.CreateKid(r.Context(), name, initBal, allowance, lastDate, author, bdayMonth, bdayDay, ws.nowFunc())
	if err != nil {
		if errors.Is(err, model.ErrDuplicateKidName) {
			ws.respondAdminError(w, r, http.StatusConflict, "A child account with that name already exists.", formState)
			return
		}
		if errors.Is(err, model.ErrInvalidKid) {
			ws.respondAdminError(w, r, http.StatusBadRequest, err.Error(), formState)
			return
		}
		http.Error(w, "The server failed to create the child account.", http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, "/admin?status=kid_created", http.StatusSeeOther)
}

func (ws *webServer) handleAdminKidsUpdatePost(w http.ResponseWriter, r *http.Request) {
	if !ws.parseCSRFForm(w, r) {
		return
	}

	id, ok := ws.parseAdminPositiveID(w, r, "The request contains an invalid child account identifier.")
	if !ok {
		return
	}

	name := strings.TrimSpace(r.PostFormValue("name"))
	rawAllowance := strings.TrimSpace(r.PostFormValue("allowance"))
	rawLastAllowance := strings.TrimSpace(r.PostFormValue("last_allowance"))
	rawBdayMonth := strings.TrimSpace(r.PostFormValue("birthday_month"))
	rawBdayDay := strings.TrimSpace(r.PostFormValue("birthday_day"))

	formState := &adminFormState{
		EditKidID: id,
		EditKid: &addKidFormValues{
			Name:          name,
			BirthdayMonth: rawBdayMonth,
			BirthdayDay:   rawBdayDay,
			Allowance:     rawAllowance,
			LastAllowance: rawLastAllowance,
		},
	}

	if err := model.ValidateKidName(name); err != nil {
		ws.respondAdminError(w, r, http.StatusBadRequest, err.Error(), formState)
		return
	}

	allowance, err := money.ParseAmount(rawAllowance)
	if err != nil {
		ws.respondAdminError(w, r, http.StatusBadRequest, fmt.Sprintf("The request contains an invalid allowance: %v", err), formState)
		return
	}
	if allowance < 0 {
		ws.respondAdminError(w, r, http.StatusBadRequest, "The allowance must not be negative.", formState)
		return
	}

	lastDate, bdayMonth, bdayDay, ok := ws.parseKidScheduleForm(w, r, formState)
	if !ok {
		return
	}

	err = ws.store.UpdateKid(r.Context(), id, name, allowance, lastDate, bdayMonth, bdayDay, ws.nowFunc())
	if err != nil {
		if errors.Is(err, store.ErrChildNotFound) {
			ws.respondAdminError(w, r, http.StatusNotFound, "The server did not find the child account.", nil)
			return
		}
		if errors.Is(err, model.ErrDuplicateKidName) {
			ws.respondAdminError(w, r, http.StatusConflict, "A child account with that name already exists.", formState)
			return
		}
		if errors.Is(err, model.ErrInvalidKid) {
			ws.respondAdminError(w, r, http.StatusBadRequest, err.Error(), formState)
			return
		}
		http.Error(w, "The server failed to update the child account.", http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, "/admin?status=kid_updated", http.StatusSeeOther)
}

func (ws *webServer) handleAdminKidsDeletePost(w http.ResponseWriter, r *http.Request) {
	if !ws.parseCSRFForm(w, r) {
		return
	}

	id, ok := ws.parseAdminPositiveID(w, r, "The request contains an invalid child account identifier.")
	if !ok {
		return
	}

	if err := ws.store.DeleteKid(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrChildNotFound) {
			ws.respondAdminError(w, r, http.StatusNotFound, "The server did not find the child account.", nil)
			return
		}
		http.Error(w, "The server failed to delete the child account.", http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, "/admin?status=kid_deleted", http.StatusSeeOther)
}

func (ws *webServer) handleAdminUsersCreatePost(w http.ResponseWriter, r *http.Request) {
	if !ws.parseCSRFForm(w, r) {
		return
	}

	username := strings.TrimSpace(r.PostFormValue("username"))
	isAdmin := parseFormBool(r.PostFormValue("is_admin"))
	formState := &adminFormState{
		AddUser: &addUserFormValues{
			Username: username,
			IsAdmin:  isAdmin,
		},
	}

	if err := model.ValidateUsername(username); err != nil {
		ws.respondAdminError(w, r, http.StatusBadRequest, err.Error(), formState)
		return
	}

	if _, err := ws.store.CreateUser(r.Context(), username, isAdmin); err != nil {
		if errors.Is(err, model.ErrDuplicateUsername) {
			ws.respondAdminError(w, r, http.StatusConflict, "A user account with that name already exists.", formState)
			return
		}
		http.Error(w, "The server failed to create the user account.", http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, "/admin?status=user_created", http.StatusSeeOther)
}

func (ws *webServer) handleAdminUsersUpdatePost(w http.ResponseWriter, r *http.Request) {
	if !ws.parseCSRFForm(w, r) {
		return
	}

	id, ok := ws.parseAdminPositiveID(w, r, "The request contains an invalid user account identifier.")
	if !ok {
		return
	}

	isAdmin := parseFormBool(r.PostFormValue("is_admin"))

	if err := ws.store.SetUserAdmin(r.Context(), id, isAdmin); err != nil {
		if errors.Is(err, store.ErrLastAdmin) {
			ws.respondAdminError(w, r, http.StatusConflict, "The server cannot demote the last administrator.", nil)
			return
		}
		if errors.Is(err, store.ErrUserNotFound) {
			ws.respondAdminError(w, r, http.StatusNotFound, "The server did not find the user account.", nil)
			return
		}
		http.Error(w, "The server failed to update the user account.", http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, "/admin?status=user_updated", http.StatusSeeOther)
}

func (ws *webServer) handleAdminUsersDeletePost(w http.ResponseWriter, r *http.Request) {
	if !ws.parseCSRFForm(w, r) {
		return
	}

	id, ok := ws.parseAdminPositiveID(w, r, "The request contains an invalid user account identifier.")
	if !ok {
		return
	}

	if err := ws.store.DeleteUser(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrLastAdmin) {
			ws.respondAdminError(w, r, http.StatusConflict, "The server cannot delete the last administrator.", nil)
			return
		}
		if errors.Is(err, store.ErrUserNotFound) {
			ws.respondAdminError(w, r, http.StatusNotFound, "The server did not find the user account.", nil)
			return
		}
		http.Error(w, "The server failed to delete the user account.", http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, "/admin?status=user_deleted", http.StatusSeeOther)
}

// parseCSRFForm reads the submitted form and checks the CSRF token.
func (ws *webServer) parseCSRFForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			http.Error(w, "The request body exceeds the maximum size.", http.StatusRequestEntityTooLarge)
			return false
		}
		http.Error(w, "The request contains an invalid form.", http.StatusBadRequest)
		return false
	}

	csrfValues := r.PostForm["csrf_token"]
	if len(csrfValues) != 1 || !auth.ValidateCSRF(r, csrfValues[0], ws.trustedProxies) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return false
	}
	return true
}

// parseAdminPositiveID reads a positive integer identifier from the id form field.
func (ws *webServer) parseAdminPositiveID(w http.ResponseWriter, r *http.Request, invalidMsg string) (int64, bool) {
	id, err := strconv.ParseInt(strings.TrimSpace(r.PostFormValue("id")), 10, 64)
	if err != nil || id <= 0 {
		ws.respondAdminError(w, r, http.StatusBadRequest, invalidMsg, nil)
		return 0, false
	}
	return id, true
}

func wantsHTML(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "text/html")
}

func (ws *webServer) setHomeStatusCookie(w http.ResponseWriter, r *http.Request, code string) {
	http.SetCookie(w, &http.Cookie{
		Name:     homeStatusCookieName,
		Value:    code,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   auth.IsRequestHTTPS(r, ws.trustedProxies),
		MaxAge:   60,
	})
}

func (ws *webServer) consumeHomeStatusCookie(w http.ResponseWriter, r *http.Request) string {
	cookie, err := r.Cookie(homeStatusCookieName)
	if err != nil || cookie.Value == "" {
		return ""
	}
	http.SetCookie(w, &http.Cookie{
		Name:     homeStatusCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   auth.IsRequestHTTPS(r, ws.trustedProxies),
		MaxAge:   -1,
	})
	return homeStatusMessages[cookie.Value]
}

func parseFormBool(raw string) bool {
	return raw == "1" || raw == "true" || raw == "on"
}

func parseOptionalInt(raw string) (int, bool) {
	if raw == "" || raw == "0" {
		return 0, true
	}
	parsed, err := strconv.Atoi(raw)
	if err != nil {
		return 0, false
	}
	return parsed, true
}

// parseKidScheduleForm parses the last allowance date and birthday fields for a child account.
func (ws *webServer) parseKidScheduleForm(w http.ResponseWriter, r *http.Request, formState *adminFormState) (time.Time, int, int, bool) {
	settings, err := ws.store.Settings(r.Context())
	if err != nil {
		http.Error(w, "The server failed to load system settings.", http.StatusInternalServerError)
		return time.Time{}, 0, 0, false
	}
	loc, err := time.LoadLocation(settings.Timezone)
	if err != nil {
		loc = time.UTC
	}

	lastAllowanceStr := strings.TrimSpace(r.PostFormValue("last_allowance"))
	lastDate, err := model.ParseCalendarDate(lastAllowanceStr, loc)
	if err != nil {
		ws.respondAdminError(w, r, http.StatusBadRequest, "The last allowance date must use the YYYY-MM-DD format.", formState)
		return time.Time{}, 0, 0, false
	}
	if err := model.ValidateLastAllowance(lastDate); err != nil {
		ws.respondAdminError(w, r, http.StatusBadRequest, err.Error(), formState)
		return time.Time{}, 0, 0, false
	}

	bdayMonth, ok := parseOptionalInt(strings.TrimSpace(r.PostFormValue("birthday_month")))
	if !ok {
		ws.respondAdminError(w, r, http.StatusBadRequest, "The request contains an invalid birthday month.", formState)
		return time.Time{}, 0, 0, false
	}
	bdayDay, ok := parseOptionalInt(strings.TrimSpace(r.PostFormValue("birthday_day")))
	if !ok {
		ws.respondAdminError(w, r, http.StatusBadRequest, "The request contains an invalid birthday day.", formState)
		return time.Time{}, 0, 0, false
	}
	if err := model.ValidateBirthday(bdayMonth, bdayDay); err != nil {
		ws.respondAdminError(w, r, http.StatusBadRequest, err.Error(), formState)
		return time.Time{}, 0, 0, false
	}

	return lastDate, bdayMonth, bdayDay, true
}
