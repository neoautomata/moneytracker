// Package web provides HTTP routing, handlers, templates, and security headers.
package web

import (
	"bytes"
	"context"
	"embed"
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
		"updated": "The server saved the balance adjustment.",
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

const homeStatusCookieName = "moneytracker_status"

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
	PageTitle        string
	Currency         string
	SourceCurrencies []string
	NoteCount        int
	KidCount         int
	Kids             []model.Kid
	Notes            []model.Note
	CSRFToken        string
	NeedsAdminSetup  bool
	IsAdmin          bool
	StatusMessage    string
	ErrorMessage     string
	NoteValue        string
	AdjustValues     map[int64]string
	AdjustCurrencies map[int64]string
}

type setupPageData struct {
	CSRFToken       string
	CreatedUsername string
	Username        string
	ErrorMessage    string
}

type adminPageData struct {
	PageTitle             string
	Settings              model.Settings
	SourceCurrenciesValue string
	Kids                  []adminKidItem
	Users                 []model.User
	StatusMessage         string
	ErrorMessage          string
	CSRFToken             string
}

type adminKidItem struct {
	ID            int64
	Name          string
	Birthday      string
	BirthdayMonth int
	BirthdayDay   int
	Balance       string
	Allowance     string
	LastAllowance string
}

type webServer struct {
	store          DataStore
	authHeader     string
	trustedProxies []netip.Prefix
	nowFunc        func() time.Time
	logger         *log.Logger
	rates          RateProvider
	adminMux       *http.ServeMux
}

// NewHandler constructs an HTTP handler with registered application routes.
func NewHandler(ds DataStore, authHeader string, trustedProxies []netip.Prefix, nowFunc func() time.Time, logger *log.Logger, rates RateProvider) http.Handler {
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
		adminMux:       http.NewServeMux(),
	}

	ws.adminMux.HandleFunc("GET /admin", ws.handleAdminDashboard)
	ws.adminMux.HandleFunc("GET /admin/", ws.handleAdminDashboard)
	ws.adminMux.HandleFunc("GET /admin/check", ws.handleAdminCheck)
	ws.adminMux.HandleFunc("HEAD /admin/check", ws.handleAdminCheck)
	ws.adminMux.HandleFunc("POST /admin/settings", ws.handleAdminSettingsPost)
	ws.adminMux.HandleFunc("POST /admin/kids/create", ws.handleAdminKidsCreatePost)
	ws.adminMux.HandleFunc("POST /admin/kids/update", ws.handleAdminKidsUpdatePost)
	ws.adminMux.HandleFunc("POST /admin/kids/delete", ws.handleAdminKidsDeletePost)
	ws.adminMux.HandleFunc("POST /admin/users/create", ws.handleAdminUsersCreatePost)
	ws.adminMux.HandleFunc("POST /admin/users/update", ws.handleAdminUsersUpdatePost)
	ws.adminMux.HandleFunc("POST /admin/users/delete", ws.handleAdminUsersDeletePost)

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

func (ws *webServer) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")

		if strings.HasPrefix(r.URL.Path, "/update") || strings.HasPrefix(r.URL.Path, "/admin") || r.URL.Path == "/rates" {
			w.Header().Set("Cache-Control", "no-store")
		}

		next.ServeHTTP(w, r)
	})
}

func (ws *webServer) handleHome(w http.ResponseWriter, r *http.Request) {
	noteCount := 0
	if rawCount := r.URL.Query().Get("note_count"); rawCount != "" {
		if parsed, err := strconv.Atoi(rawCount); err == nil && parsed > 0 {
			noteCount = parsed
		}
	}

	statusMsg := consumeHomeStatusCookie(w, r)
	ws.renderHome(w, r, http.StatusOK, noteCount, statusMsg, "", "", nil, nil)
}

func (ws *webServer) renderHome(w http.ResponseWriter, r *http.Request, statusCode int, noteCount int, statusMsg string, errMsg string, noteVal string, adjustVals map[int64]string, adjustCurrencies map[int64]string) {
	data, err := ws.store.LoadHomeData(r.Context(), noteCount, ws.nowFunc())
	if err != nil {
		http.Error(w, "The server failed to load tracker data.", http.StatusInternalServerError)
		return
	}

	csrfToken := auth.EnsureCSRFToken(w, r)

	viewData := pageData{
		PageTitle:        data.Settings.PageTitle,
		Currency:         data.Settings.Currency,
		SourceCurrencies: data.Settings.EffectiveSourceCurrencies(),
		NoteCount:        noteCount,
		KidCount:         len(data.Kids),
		Kids:             data.Kids,
		Notes:            data.Notes,
		CSRFToken:        csrfToken,
		NeedsAdminSetup:  data.NeedsAdminSetup,
		IsAdmin:          ws.isRequestAdmin(r),
		StatusMessage:    statusMsg,
		ErrorMessage:     errMsg,
		NoteValue:        noteVal,
		AdjustValues:     adjustVals,
		AdjustCurrencies: adjustCurrencies,
	}
	if viewData.NoteCount <= 0 {
		viewData.NoteCount = data.Settings.DefaultNoteCount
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

func (ws *webServer) handleUpdateAuthCheck(w http.ResponseWriter, r *http.Request) {
	if !r.URL.Query().Has("check") {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	auth.RequireUser(ws.store, ws.authHeader, ws.trustedProxies)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := authCheckTemplate.Execute(w, nil); err != nil {
			http.Error(w, "The server failed to render the authentication check.", http.StatusInternalServerError)
		}
	})).ServeHTTP(w, r)
}

func (ws *webServer) handleUpdatePost(w http.ResponseWriter, r *http.Request) {
	auth.RequireUser(ws.store, ws.authHeader, ws.trustedProxies)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !parseCSRFForm(w, r) {
			return
		}

		user, ok := auth.UserFromContext(r.Context())
		if !ok {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}

		noteCount := 0
		if rawCount := r.PostFormValue("note_count"); rawCount != "" {
			if count, err := strconv.Atoi(rawCount); err == nil && count > 0 {
				noteCount = count
			}
		}

		rawNoteText := strings.TrimSpace(r.PostFormValue("note"))
		rawAdjustments := make(map[int64]string)
		rawCurrencies := make(map[int64]string)
		var invalidID bool

		for key, values := range r.PostForm {
			if len(values) == 0 {
				continue
			}
			if strings.HasPrefix(key, "balance_currency_") {
				val := strings.TrimSpace(values[0])
				if val == "" {
					continue
				}
				idStr := strings.TrimPrefix(key, "balance_currency_")
				if kidID, err := strconv.ParseInt(idStr, 10, 64); err == nil {
					rawCurrencies[kidID] = strings.ToUpper(val)
				}
				continue
			}
			if !strings.HasPrefix(key, "balance_adjust_") {
				continue
			}
			val := strings.TrimSpace(values[0])
			if val == "" {
				continue
			}
			idStr := strings.TrimPrefix(key, "balance_adjust_")
			kidID, err := strconv.ParseInt(idStr, 10, 64)
			if err != nil {
				invalidID = true
				continue
			}
			rawAdjustments[kidID] = val
		}

		if invalidID {
			ws.respondHomeError(w, r, http.StatusBadRequest, "The request contains an invalid child account identifier.", noteCount, rawNoteText, rawAdjustments, rawCurrencies)
			return
		}

		kidIDs := make([]int64, 0, len(rawAdjustments))
		for kidID := range rawAdjustments {
			kidIDs = append(kidIDs, kidID)
		}
		sort.Slice(kidIDs, func(i, j int) bool { return kidIDs[i] < kidIDs[j] })

		parsedRaw := make(map[int64]int64, len(rawAdjustments))
		hasCurrencyField := false
		for _, kidID := range kidIDs {
			diff, err := money.ParseAmount(rawAdjustments[kidID])
			if err != nil {
				ws.respondHomeError(w, r, http.StatusBadRequest, fmt.Sprintf("The request contains an invalid adjustment amount: %v", err), noteCount, rawNoteText, rawAdjustments, rawCurrencies)
				return
			}
			parsedRaw[kidID] = diff
			if rawCurrencies[kidID] != "" {
				hasCurrencyField = true
			}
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
		if hasCurrencyField {
			var err error
			settings, err = ws.store.Settings(r.Context())
			if err != nil {
				http.Error(w, "The server failed to load system settings.", http.StatusInternalServerError)
				return
			}
			allowedSources := make(map[string]struct{})
			for _, src := range settings.EffectiveSourceCurrencies() {
				allowedSources[src] = struct{}{}
			}
			targetCurrency := strings.ToUpper(strings.TrimSpace(settings.Currency))
			fetchedRates := make(map[string]fx.Rate)

			for _, kidID := range kidIDs {
				rawDiff := parsedRaw[kidID]
				selectedCurrency := rawCurrencies[kidID]
				if selectedCurrency == "" || selectedCurrency == targetCurrency {
					adjustments[kidID] = rawDiff
					continue
				}
				if _, ok := allowedSources[selectedCurrency]; !ok {
					ws.respondHomeError(w, r, http.StatusBadRequest, fmt.Sprintf("The currency %s is not configured for conversion.", selectedCurrency), noteCount, rawNoteText, rawAdjustments, rawCurrencies)
					return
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
						ws.respondHomeError(w, r, http.StatusBadRequest, "The balance adjustment overflows integer limits.", noteCount, rawNoteText, rawAdjustments, rawCurrencies)
						return
					}
					ws.respondHomeError(w, r, http.StatusServiceUnavailable, fmt.Sprintf("The exchange rate for %s to %s is unavailable.", selectedCurrency, settings.Currency), noteCount, rawNoteText, rawAdjustments, rawCurrencies)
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
			loc, err := time.LoadLocation(settings.Timezone)
			if err != nil {
				loc = time.UTC
			}
			kids, err := ws.store.ListKids(r.Context(), loc)
			if err != nil {
				http.Error(w, "The server failed to load child accounts.", http.StatusInternalServerError)
				return
			}
			kidNames := make(map[int64]string, len(kids))
			for _, k := range kids {
				kidNames[k.ID] = k.Name
			}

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
				ws.respondHomeError(w, r, http.StatusBadRequest, "The balance adjustment overflows integer limits.", noteCount, rawNoteText, rawAdjustments, rawCurrencies)
				return
			}
			http.Error(w, "The server failed to record the adjustment.", http.StatusInternalServerError)
			return
		}

		redirectTarget := "/"
		if noteCount > 0 {
			redirectTarget = fmt.Sprintf("/?note_count=%d", noteCount)
		}

		setHomeStatusCookie(w, r, "updated")
		http.Redirect(w, r, redirectTarget, http.StatusSeeOther)
	})).ServeHTTP(w, r)
}

func (ws *webServer) handleAdmin(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/admin/setup" || r.URL.Path == "/admin/setup/" {
		if r.Method == http.MethodPost {
			count, err := ws.store.CountAdmins(r.Context())
			if err != nil {
				http.Error(w, "The server failed to count administrators.", http.StatusInternalServerError)
				return
			}
			if count > 0 {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
			ws.handleAdminSetupPost(w, r)
			return
		}
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			http.Redirect(w, r, "/admin", http.StatusSeeOther)
			return
		}
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	count, err := ws.store.CountAdmins(r.Context())
	if err != nil {
		http.Error(w, "The server failed to count administrators.", http.StatusInternalServerError)
		return
	}

	if count == 0 {
		if username, ok := auth.IdentityFromRequest(r, ws.authHeader, ws.trustedProxies); ok {
			created, err := ws.store.BootstrapFirstAdmin(r.Context(), username)
			if err != nil && !errors.Is(err, model.ErrAdminAlreadyExists) {
				http.Error(w, "The server failed to initialize the administrator account.", http.StatusInternalServerError)
				return
			}
			if created {
				ws.logger.Print("The server initialized the first administrator account.")
			}
			ws.adminMux.ServeHTTP(w, r)
			return
		}

		if r.Method == http.MethodPost {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			if r.URL.Path == "/admin" || r.URL.Path == "/admin/" {
				ws.handleSetupGet(w, r)
				return
			}
			http.Redirect(w, r, "/admin", http.StatusSeeOther)
			return
		}
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	ws.adminMux.ServeHTTP(w, r)
}

func (ws *webServer) handleSetupGet(w http.ResponseWriter, r *http.Request) {
	ws.renderSetup(w, r, http.StatusOK, "", "")
}

func (ws *webServer) renderSetup(w http.ResponseWriter, r *http.Request, statusCode int, username string, errMsg string) {
	csrfToken := auth.EnsureCSRFToken(w, r)
	data := setupPageData{
		CSRFToken:    csrfToken,
		Username:     username,
		ErrorMessage: errMsg,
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
	if !parseCSRFForm(w, r) {
		return
	}

	username := strings.TrimSpace(r.PostFormValue("username"))
	if err := model.ValidateUsername(username); err != nil {
		if wantsHTML(r) {
			ws.renderSetup(w, r, http.StatusBadRequest, username, err.Error())
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	created, err := ws.store.BootstrapFirstAdmin(r.Context(), username)
	if err != nil {
		if errors.Is(err, model.ErrAdminAlreadyExists) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		http.Error(w, "The server failed to initialize the administrator account.", http.StatusInternalServerError)
		return
	}
	if !created {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var buf bytes.Buffer
	data := setupPageData{
		CreatedUsername: username,
	}
	if err := setupTemplate.Execute(&buf, data); err != nil {
		http.Error(w, "The server failed to render the setup template.", http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(buf.Bytes())
}

func (ws *webServer) handleAdminDashboard(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/admin" && r.URL.Path != "/admin/" {
		http.NotFound(w, r)
		return
	}

	auth.RequireAdmin(ws.store, ws.authHeader, ws.trustedProxies)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawStatus := r.URL.Query().Get("status")
		statusMsg := adminStatusMessages[rawStatus]
		ws.renderAdminDashboard(w, r, http.StatusOK, statusMsg, "")
	})).ServeHTTP(w, r)
}

func (ws *webServer) renderAdminDashboard(w http.ResponseWriter, r *http.Request, statusCode int, statusMsg string, errMsg string) {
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
		if k.BirthdayMonth > 0 && k.BirthdayDay > 0 {
			bdayStr = fmt.Sprintf("%02d-%02d", k.BirthdayMonth, k.BirthdayDay)
		}
		kidItems[i] = adminKidItem{
			ID:            k.ID,
			Name:          k.Name,
			Birthday:      bdayStr,
			BirthdayMonth: k.BirthdayMonth,
			BirthdayDay:   k.BirthdayDay,
			Balance:       money.FormatBalance(k.Balance),
			Allowance:     money.FormatBalance(k.Allowance),
			LastAllowance: k.LastAllowance.In(loc).Format("2006-01-02"),
		}
	}

	csrfToken := auth.EnsureCSRFToken(w, r)

	sourceCodes, _ := model.ParseSourceCurrencies(settings.SourceCurrencies)

	data := adminPageData{
		PageTitle:             settings.PageTitle,
		Settings:              settings,
		SourceCurrenciesValue: strings.Join(sourceCodes, ", "),
		Kids:                  kidItems,
		Users:                 users,
		StatusMessage:         statusMsg,
		ErrorMessage:          errMsg,
		CSRFToken:             csrfToken,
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

func (ws *webServer) respondAdminError(w http.ResponseWriter, r *http.Request, statusCode int, msg string) {
	if wantsHTML(r) {
		ws.renderAdminDashboard(w, r, statusCode, "", msg)
		return
	}
	http.Error(w, msg, statusCode)
}

func (ws *webServer) handleAdminCheck(w http.ResponseWriter, r *http.Request) {
	auth.RequireAdmin(ws.store, ws.authHeader, ws.trustedProxies)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := authCheckTemplate.Execute(w, nil); err != nil {
			http.Error(w, "The server failed to render the authentication check.", http.StatusInternalServerError)
		}
	})).ServeHTTP(w, r)
}

func (ws *webServer) handleAdminSettingsPost(w http.ResponseWriter, r *http.Request) {
	auth.RequireAdmin(ws.store, ws.authHeader, ws.trustedProxies)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !parseCSRFForm(w, r) {
			return
		}

		defNotes, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("default_note_count")))
		if err != nil {
			ws.respondAdminError(w, r, http.StatusBadRequest, "The request contains an invalid default note count.")
			return
		}

		maxNotes, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("max_note_count")))
		if err != nil {
			ws.respondAdminError(w, r, http.StatusBadRequest, "The request contains an invalid maximum note count.")
			return
		}

		bdayIncStr := strings.TrimSpace(r.PostFormValue("birthday_allowance_increment"))
		if bdayIncStr == "" {
			bdayIncStr = "0.00"
		}
		bdayInc, err := money.ParseAmount(bdayIncStr)
		if err != nil {
			ws.respondAdminError(w, r, http.StatusBadRequest, "The request contains an invalid birthday allowance increment.")
			return
		}
		if bdayInc < 0 {
			ws.respondAdminError(w, r, http.StatusBadRequest, "The birthday allowance increment must not be negative.")
			return
		}

		rawSources := strings.TrimSpace(r.PostFormValue("source_currencies"))
		normalizedSources, err := model.NormalizeSourceCurrencies(rawSources)
		if err != nil {
			ws.respondAdminError(w, r, http.StatusBadRequest, err.Error())
			return
		}

		newSettings := model.Settings{
			PageTitle:                  strings.TrimSpace(r.PostFormValue("page_title")),
			Currency:                   strings.TrimSpace(r.PostFormValue("currency")),
			SourceCurrencies:           normalizedSources,
			Timezone:                   strings.TrimSpace(r.PostFormValue("timezone")),
			DefaultNoteCount:           defNotes,
			MaxNoteCount:               maxNotes,
			AllowanceAuthor:            strings.TrimSpace(r.PostFormValue("allowance_author")),
			BirthdayAllowanceIncrement: bdayInc,
		}

		if err := model.ValidateSettings(newSettings); err != nil {
			ws.respondAdminError(w, r, http.StatusBadRequest, err.Error())
			return
		}

		if err := ws.store.UpdateSettings(r.Context(), newSettings); err != nil {
			http.Error(w, "The server failed to update settings.", http.StatusInternalServerError)
			return
		}

		http.Redirect(w, r, "/admin?status=settings_saved", http.StatusSeeOther)
	})).ServeHTTP(w, r)
}

func (ws *webServer) handleAdminKidsCreatePost(w http.ResponseWriter, r *http.Request) {
	auth.RequireAdmin(ws.store, ws.authHeader, ws.trustedProxies)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !parseCSRFForm(w, r) {
			return
		}

		name := r.PostFormValue("name")
		if err := model.ValidateKidName(name); err != nil {
			ws.respondAdminError(w, r, http.StatusBadRequest, err.Error())
			return
		}

		initBalStr := strings.TrimSpace(r.PostFormValue("initial_balance"))
		if initBalStr == "" {
			initBalStr = "0"
		}
		initBal, err := money.ParseAmount(initBalStr)
		if err != nil {
			ws.respondAdminError(w, r, http.StatusBadRequest, fmt.Sprintf("The request contains an invalid initial balance: %v", err))
			return
		}

		allowanceStr := strings.TrimSpace(r.PostFormValue("allowance"))
		if allowanceStr == "" {
			allowanceStr = "0"
		}
		allowance, err := money.ParseAmount(allowanceStr)
		if err != nil {
			ws.respondAdminError(w, r, http.StatusBadRequest, fmt.Sprintf("The request contains an invalid allowance: %v", err))
			return
		}
		if allowance < 0 {
			ws.respondAdminError(w, r, http.StatusBadRequest, "The allowance must not be negative.")
			return
		}

		lastDate, bdayMonth, bdayDay, ok := ws.parseKidScheduleForm(w, r)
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
				ws.respondAdminError(w, r, http.StatusConflict, "A child account with that name already exists.")
				return
			}
			if errors.Is(err, model.ErrInvalidKid) {
				ws.respondAdminError(w, r, http.StatusBadRequest, err.Error())
				return
			}
			http.Error(w, "The server failed to create the child account.", http.StatusInternalServerError)
			return
		}

		http.Redirect(w, r, "/admin?status=kid_created", http.StatusSeeOther)
	})).ServeHTTP(w, r)
}

func (ws *webServer) handleAdminKidsUpdatePost(w http.ResponseWriter, r *http.Request) {
	auth.RequireAdmin(ws.store, ws.authHeader, ws.trustedProxies)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !parseCSRFForm(w, r) {
			return
		}

		id, ok := ws.parseAdminPositiveID(w, r, "The request contains an invalid child account identifier.")
		if !ok {
			return
		}

		name := r.PostFormValue("name")
		if err := model.ValidateKidName(name); err != nil {
			ws.respondAdminError(w, r, http.StatusBadRequest, err.Error())
			return
		}

		allowance, err := money.ParseAmount(strings.TrimSpace(r.PostFormValue("allowance")))
		if err != nil {
			ws.respondAdminError(w, r, http.StatusBadRequest, fmt.Sprintf("The request contains an invalid allowance: %v", err))
			return
		}
		if allowance < 0 {
			ws.respondAdminError(w, r, http.StatusBadRequest, "The allowance must not be negative.")
			return
		}

		lastDate, bdayMonth, bdayDay, ok := ws.parseKidScheduleForm(w, r)
		if !ok {
			return
		}

		err = ws.store.UpdateKid(r.Context(), id, name, allowance, lastDate, bdayMonth, bdayDay, ws.nowFunc())
		if err != nil {
			if errors.Is(err, store.ErrChildNotFound) {
				ws.respondAdminError(w, r, http.StatusNotFound, "The server did not find the child account.")
				return
			}
			if errors.Is(err, model.ErrDuplicateKidName) {
				ws.respondAdminError(w, r, http.StatusConflict, "A child account with that name already exists.")
				return
			}
			if errors.Is(err, model.ErrInvalidKid) {
				ws.respondAdminError(w, r, http.StatusBadRequest, err.Error())
				return
			}
			http.Error(w, "The server failed to update the child account.", http.StatusInternalServerError)
			return
		}

		http.Redirect(w, r, "/admin?status=kid_updated", http.StatusSeeOther)
	})).ServeHTTP(w, r)
}

func (ws *webServer) handleAdminKidsDeletePost(w http.ResponseWriter, r *http.Request) {
	auth.RequireAdmin(ws.store, ws.authHeader, ws.trustedProxies)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !parseCSRFForm(w, r) {
			return
		}

		id, ok := ws.parseAdminPositiveID(w, r, "The request contains an invalid child account identifier.")
		if !ok {
			return
		}

		if err := ws.store.DeleteKid(r.Context(), id); err != nil {
			if errors.Is(err, store.ErrChildNotFound) {
				ws.respondAdminError(w, r, http.StatusNotFound, "The server did not find the child account.")
				return
			}
			http.Error(w, "The server failed to delete the child account.", http.StatusInternalServerError)
			return
		}

		http.Redirect(w, r, "/admin?status=kid_deleted", http.StatusSeeOther)
	})).ServeHTTP(w, r)
}

func (ws *webServer) handleAdminUsersCreatePost(w http.ResponseWriter, r *http.Request) {
	auth.RequireAdmin(ws.store, ws.authHeader, ws.trustedProxies)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !parseCSRFForm(w, r) {
			return
		}

		username := r.PostFormValue("username")
		if err := model.ValidateUsername(username); err != nil {
			ws.respondAdminError(w, r, http.StatusBadRequest, err.Error())
			return
		}

		isAdmin := parseFormBool(r.PostFormValue("is_admin"))

		if _, err := ws.store.CreateUser(r.Context(), username, isAdmin); err != nil {
			if errors.Is(err, model.ErrDuplicateUsername) {
				ws.respondAdminError(w, r, http.StatusConflict, "A user account with that name already exists.")
				return
			}
			http.Error(w, "The server failed to create the user account.", http.StatusInternalServerError)
			return
		}

		http.Redirect(w, r, "/admin?status=user_created", http.StatusSeeOther)
	})).ServeHTTP(w, r)
}

func (ws *webServer) handleAdminUsersUpdatePost(w http.ResponseWriter, r *http.Request) {
	auth.RequireAdmin(ws.store, ws.authHeader, ws.trustedProxies)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !parseCSRFForm(w, r) {
			return
		}

		id, ok := ws.parseAdminPositiveID(w, r, "The request contains an invalid user account identifier.")
		if !ok {
			return
		}

		isAdmin := parseFormBool(r.PostFormValue("is_admin"))

		if err := ws.store.SetUserAdmin(r.Context(), id, isAdmin); err != nil {
			if errors.Is(err, store.ErrLastAdmin) {
				ws.respondAdminError(w, r, http.StatusConflict, "The server cannot demote the last administrator.")
				return
			}
			if errors.Is(err, store.ErrUserNotFound) {
				ws.respondAdminError(w, r, http.StatusNotFound, "The server did not find the user account.")
				return
			}
			http.Error(w, "The server failed to update the user account.", http.StatusInternalServerError)
			return
		}

		http.Redirect(w, r, "/admin?status=user_updated", http.StatusSeeOther)
	})).ServeHTTP(w, r)
}

func (ws *webServer) handleAdminUsersDeletePost(w http.ResponseWriter, r *http.Request) {
	auth.RequireAdmin(ws.store, ws.authHeader, ws.trustedProxies)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !parseCSRFForm(w, r) {
			return
		}

		id, ok := ws.parseAdminPositiveID(w, r, "The request contains an invalid user account identifier.")
		if !ok {
			return
		}

		if err := ws.store.DeleteUser(r.Context(), id); err != nil {
			if errors.Is(err, store.ErrLastAdmin) {
				ws.respondAdminError(w, r, http.StatusConflict, "The server cannot delete the last administrator.")
				return
			}
			if errors.Is(err, store.ErrUserNotFound) {
				ws.respondAdminError(w, r, http.StatusNotFound, "The server did not find the user account.")
				return
			}
			http.Error(w, "The server failed to delete the user account.", http.StatusInternalServerError)
			return
		}

		http.Redirect(w, r, "/admin?status=user_deleted", http.StatusSeeOther)
	})).ServeHTTP(w, r)
}

// parseCSRFForm reads the submitted form and checks the CSRF token.
func parseCSRFForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "The request contains an invalid form.", http.StatusBadRequest)
		return false
	}

	csrfToken := r.PostFormValue("csrf_token")
	if !auth.ValidateCSRF(r, csrfToken) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return false
	}
	return true
}

// parseAdminPositiveID reads a positive integer identifier from the id form field.
func (ws *webServer) parseAdminPositiveID(w http.ResponseWriter, r *http.Request, invalidMsg string) (int64, bool) {
	id, err := strconv.ParseInt(strings.TrimSpace(r.PostFormValue("id")), 10, 64)
	if err != nil || id <= 0 {
		ws.respondAdminError(w, r, http.StatusBadRequest, invalidMsg)
		return 0, false
	}
	return id, true
}

func wantsHTML(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "text/html")
}

func setHomeStatusCookie(w http.ResponseWriter, r *http.Request, code string) {
	secure := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	http.SetCookie(w, &http.Cookie{
		Name:     homeStatusCookieName,
		Value:    code,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   secure,
		MaxAge:   60,
	})
}

func consumeHomeStatusCookie(w http.ResponseWriter, r *http.Request) string {
	cookie, err := r.Cookie(homeStatusCookieName)
	if err != nil || cookie.Value == "" {
		return ""
	}
	secure := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	http.SetCookie(w, &http.Cookie{
		Name:     homeStatusCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   secure,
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
func (ws *webServer) parseKidScheduleForm(w http.ResponseWriter, r *http.Request) (time.Time, int, int, bool) {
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
		ws.respondAdminError(w, r, http.StatusBadRequest, "The last allowance date must use the YYYY-MM-DD format.")
		return time.Time{}, 0, 0, false
	}

	bdayMonth, ok := parseOptionalInt(strings.TrimSpace(r.PostFormValue("birthday_month")))
	if !ok {
		ws.respondAdminError(w, r, http.StatusBadRequest, "The request contains an invalid birthday month.")
		return time.Time{}, 0, 0, false
	}
	bdayDay, ok := parseOptionalInt(strings.TrimSpace(r.PostFormValue("birthday_day")))
	if !ok {
		ws.respondAdminError(w, r, http.StatusBadRequest, "The request contains an invalid birthday day.")
		return time.Time{}, 0, 0, false
	}
	if err := model.ValidateBirthday(bdayMonth, bdayDay); err != nil {
		ws.respondAdminError(w, r, http.StatusBadRequest, err.Error())
		return time.Time{}, 0, 0, false
	}

	return lastDate, bdayMonth, bdayDay, true
}
