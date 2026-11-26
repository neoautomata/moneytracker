// Package fx fetches, caches, and applies currency exchange rates.
package fx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/neoautomata/moneytracker/internal/model"
	"github.com/neoautomata/moneytracker/internal/money"
)

const (
	// DefaultAPIURL is the default Frankfurter exchange rate endpoint.
	DefaultAPIURL = "https://api.frankfurter.dev/v1/latest"
	// DefaultCacheTTL is the default cache lifetime for fetched exchange rates.
	DefaultCacheTTL = 1 * time.Hour

	defaultHTTPTimeout = 5 * time.Second
	fetchTimeout       = 10 * time.Second
	maxResponseBytes   = 64 << 10
)

var (
	// ErrInvalidRate indicates an invalid or non-positive exchange rate value.
	ErrInvalidRate = errors.New("the exchange rate is invalid")
	// ErrRateUnavailable indicates that the server failed to load an exchange rate.
	ErrRateUnavailable = errors.New("the exchange rate is unavailable")
	// ErrUnsupportedCurrency indicates that the rate provider does not support a currency pair.
	ErrUnsupportedCurrency = errors.New("the currency is not supported")
)

// Rate holds an exchange rate between a source currency and a target currency.
type Rate struct {
	From      string
	To        string
	Value     string
	Date      string
	FetchedAt time.Time
}

// HTTPDoer sends HTTP requests and supports test injection.
type HTTPDoer interface {
	Do(req *http.Request) (*http.Response, error)
}

type rateKey struct {
	from string
	to   string
}

type inflightCall struct {
	done chan struct{}
	rate Rate
	err  error
}

// Client fetches and caches exchange rates from a Frankfurter-compatible HTTP API.
type Client struct {
	baseURL    string
	ttl        time.Duration
	httpClient HTTPDoer
	nowFunc    func() time.Time

	mu       sync.Mutex
	cache    map[rateKey]Rate
	inflight map[rateKey]*inflightCall
}

// NewClient constructs a cached exchange rate client.
func NewClient(baseURL string, ttl time.Duration, httpClient HTTPDoer, nowFunc func() time.Time) *Client {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = DefaultAPIURL
	}
	if ttl <= 0 {
		ttl = DefaultCacheTTL
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultHTTPTimeout}
	}
	if nowFunc == nil {
		nowFunc = time.Now
	}
	return &Client{
		baseURL:    strings.TrimSpace(baseURL),
		ttl:        ttl,
		httpClient: httpClient,
		nowFunc:    nowFunc,
		cache:      make(map[rateKey]Rate),
		inflight:   make(map[rateKey]*inflightCall),
	}
}

// ConvertMinorUnits converts minor currency units using an exact decimal exchange rate.
// It uses half-away-from-zero rounding and returns money.ErrAmountOverflow on 64-bit overflow.
func ConvertMinorUnits(amount int64, rateDecimal string) (int64, error) {
	normalized, err := NormalizeDecimal(rateDecimal)
	if err != nil {
		return 0, err
	}
	rateRat, ok := new(big.Rat).SetString(normalized)
	if !ok || rateRat.Sign() <= 0 {
		return 0, ErrInvalidRate
	}

	if amount == 0 {
		return 0, nil
	}

	amountRat := new(big.Rat).SetInt64(amount)
	prod := new(big.Rat).Mul(amountRat, rateRat)
	sign := prod.Sign()
	absProd := new(big.Rat).Abs(prod)

	num := absProd.Num()
	denom := absProd.Denom()
	q, rem := new(big.Int).QuoRem(num, denom, new(big.Int))
	twiceRem := new(big.Int).Lsh(rem, 1)
	if twiceRem.Cmp(denom) >= 0 {
		q.Add(q, big.NewInt(1))
	}
	if sign < 0 {
		q.Neg(q)
	}
	if !q.IsInt64() {
		return 0, money.ErrAmountOverflow
	}
	return q.Int64(), nil
}

// NormalizeDecimal validates a positive decimal or scientific-notation string and returns a plain decimal string.
func NormalizeDecimal(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", ErrInvalidRate
	}
	if s[0] == '-' {
		return "", ErrInvalidRate
	}
	if s[0] == '+' {
		s = s[1:]
		if s == "" {
			return "", ErrInvalidRate
		}
	}

	mantissa := s
	exp := 0
	if idx := strings.IndexAny(s, "eE"); idx >= 0 {
		mantissa = s[:idx]
		expStr := s[idx+1:]
		if expStr == "" {
			return "", ErrInvalidRate
		}
		parsedExp, err := strconv.Atoi(expStr)
		if err != nil || parsedExp < -30 || parsedExp > 30 {
			return "", ErrInvalidRate
		}
		exp = parsedExp
	}

	parts := strings.Split(mantissa, ".")
	if len(parts) > 2 {
		return "", ErrInvalidRate
	}

	intPart := parts[0]
	fracPart := ""
	if len(parts) == 2 {
		fracPart = parts[1]
	}
	if intPart == "" && fracPart == "" {
		return "", ErrInvalidRate
	}
	if !allDigits(intPart) || !allDigits(fracPart) {
		return "", ErrInvalidRate
	}

	digits := intPart + fracPart
	decimalPos := len(intPart) + exp

	// Remove leading zeros from the digit sequence.
	firstNonZero := -1
	for i := 0; i < len(digits); i++ {
		if digits[i] != '0' {
			firstNonZero = i
			break
		}
	}
	if firstNonZero == -1 {
		return "", ErrInvalidRate
	}

	digits = digits[firstNonZero:]
	decimalPos -= firstNonZero

	var out string
	switch {
	case decimalPos <= 0:
		out = "0." + strings.Repeat("0", -decimalPos) + digits
	case decimalPos >= len(digits):
		out = digits + strings.Repeat("0", decimalPos-len(digits))
	default:
		out = digits[:decimalPos] + "." + digits[decimalPos:]
	}

	// Trim redundant trailing zeros after the decimal point.
	if strings.Contains(out, ".") {
		out = strings.TrimRight(out, "0")
		out = strings.TrimSuffix(out, ".")
	}
	if out == "" || out == "0" {
		return "", ErrInvalidRate
	}
	return out, nil
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// Rate returns the exchange rate from one source currency to the target currency.
func (c *Client) Rate(ctx context.Context, from, to string) (Rate, error) {
	from = strings.ToUpper(strings.TrimSpace(from))
	to = strings.ToUpper(strings.TrimSpace(to))

	if err := model.ValidateCurrencyCode(from); err != nil {
		return Rate{}, fmt.Errorf("%w: %v", ErrUnsupportedCurrency, err)
	}
	if err := model.ValidateCurrencyCode(to); err != nil {
		return Rate{}, fmt.Errorf("%w: %v", ErrUnsupportedCurrency, err)
	}

	now := c.nowFunc()
	if from == to {
		return Rate{
			From:      from,
			To:        to,
			Value:     "1",
			Date:      now.UTC().Format("2006-01-02"),
			FetchedAt: now,
		}, nil
	}

	key := rateKey{from: from, to: to}

	c.mu.Lock()
	if cached, ok := c.cache[key]; ok && now.Sub(cached.FetchedAt) < c.ttl {
		c.mu.Unlock()
		return cached, nil
	}
	if existing, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		select {
		case <-existing.done:
			return existing.rate, existing.err
		case <-ctx.Done():
			return Rate{}, ctx.Err()
		}
	}

	call := &inflightCall{done: make(chan struct{})}
	c.inflight[key] = call
	c.mu.Unlock()

	go func() {
		fetchCtx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
		defer cancel()

		rate, err := c.fetchRate(fetchCtx, from, to)

		c.mu.Lock()
		if err == nil {
			c.cache[key] = rate
		}
		delete(c.inflight, key)
		call.rate = rate
		call.err = err
		close(call.done)
		c.mu.Unlock()
	}()

	select {
	case <-call.done:
		return call.rate, call.err
	case <-ctx.Done():
		return Rate{}, ctx.Err()
	}
}

// Rates loads exchange rates for multiple source currencies into one target currency.
func (c *Client) Rates(ctx context.Context, sources []string, to string) (map[string]Rate, map[string]error) {
	rates := make(map[string]Rate, len(sources))
	errs := make(map[string]error)
	if len(sources) == 0 {
		return rates, errs
	}

	seen := make(map[string]struct{}, len(sources))
	unique := make([]string, 0, len(sources))
	for _, src := range sources {
		code := strings.ToUpper(strings.TrimSpace(src))
		if code == "" {
			continue
		}
		if _, exists := seen[code]; exists {
			continue
		}
		seen[code] = struct{}{}
		unique = append(unique, code)
	}

	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, src := range unique {
		wg.Add(1)
		go func(sourceCode string) {
			defer wg.Done()
			rate, err := c.Rate(ctx, sourceCode, to)
			mu.Lock()
			if err != nil {
				errs[sourceCode] = err
			} else {
				rates[sourceCode] = rate
			}
			mu.Unlock()
		}(src)
	}
	wg.Wait()

	return rates, errs
}

type frankfurterResponse struct {
	Amount json.Number            `json:"amount"`
	Base   string                 `json:"base"`
	Date   string                 `json:"date"`
	Rates  map[string]json.Number `json:"rates"`
}

func (c *Client) fetchRate(ctx context.Context, from, to string) (Rate, error) {
	endpoint, err := url.Parse(c.baseURL)
	if err != nil {
		return Rate{}, fmt.Errorf("%w: invalid endpoint URL", ErrRateUnavailable)
	}
	q := endpoint.Query()
	q.Set("base", from)
	q.Set("symbols", to)
	endpoint.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return Rate{}, fmt.Errorf("%w: %v", ErrRateUnavailable, err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return Rate{}, fmt.Errorf("%w: %v", ErrRateUnavailable, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return Rate{}, fmt.Errorf("%w: read response body: %v", ErrRateUnavailable, err)
	}

	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusUnprocessableEntity {
		return Rate{}, fmt.Errorf("%w: %s to %s", ErrUnsupportedCurrency, from, to)
	}
	if resp.StatusCode != http.StatusOK {
		return Rate{}, fmt.Errorf("%w: upstream status %d", ErrRateUnavailable, resp.StatusCode)
	}

	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var payload frankfurterResponse
	if err := dec.Decode(&payload); err != nil {
		return Rate{}, fmt.Errorf("%w: decode response: %v", ErrRateUnavailable, err)
	}

	if payload.Base != "" && !strings.EqualFold(payload.Base, from) {
		return Rate{}, fmt.Errorf("%w: mismatched base currency %q", ErrRateUnavailable, payload.Base)
	}

	rawRate, ok := payload.Rates[to]
	if !ok {
		return Rate{}, fmt.Errorf("%w: missing rate for %s", ErrUnsupportedCurrency, to)
	}

	value, err := computeUnitRate(rawRate.String(), payload.Amount.String())
	if err != nil {
		return Rate{}, fmt.Errorf("%w: %v", ErrRateUnavailable, err)
	}

	return Rate{
		From:      from,
		To:        to,
		Value:     value,
		Date:      strings.TrimSpace(payload.Date),
		FetchedAt: c.nowFunc(),
	}, nil
}

func computeUnitRate(rawRate string, rawAmount string) (string, error) {
	normRate, err := NormalizeDecimal(rawRate)
	if err != nil {
		return "", err
	}
	if rawAmount == "" {
		return normRate, nil
	}
	normAmount, err := NormalizeDecimal(rawAmount)
	if err != nil {
		return "", err
	}
	if normAmount == "1" {
		return normRate, nil
	}

	rateRat, ok := new(big.Rat).SetString(normRate)
	if !ok {
		return "", ErrInvalidRate
	}
	amtRat, ok := new(big.Rat).SetString(normAmount)
	if !ok || amtRat.Sign() <= 0 {
		return "", ErrInvalidRate
	}
	unit := new(big.Rat).Quo(rateRat, amtRat)
	return NormalizeDecimal(unit.FloatString(8))
}
