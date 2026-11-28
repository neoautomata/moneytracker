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
	// DefaultAPIURL is the default endpoint for Frankfurter exchange rates.
	DefaultAPIURL = "https://api.frankfurter.dev/v1/latest"
	// DefaultCacheTTL is the default cache lifetime for fetched exchange rates.
	DefaultCacheTTL = 1 * time.Hour

	defaultHTTPTimeout         = 5 * time.Second
	fetchTimeout               = 10 * time.Second
	maxResponseBytes           = 64 << 10
	defaultUnsupportedCacheTTL = 5 * time.Minute
	defaultUnavailableCacheTTL = 30 * time.Second
	maxCacheEntries            = 256
	maxConcurrentFetches       = 4
	maxMantissaDigits          = 64
	unitRatePrecision          = 12
)

var (
	// ErrInvalidRate indicates an invalid or non-positive exchange rate value.
	ErrInvalidRate = errors.New("the exchange rate is invalid")
	// ErrRateUnavailable indicates that the server failed to load an exchange rate.
	ErrRateUnavailable = errors.New("the exchange rate is unavailable")
	// ErrUnsupportedCurrency indicates that the rate provider does not support a currency pair.
	ErrUnsupportedCurrency = errors.New("the rate provider does not support the currency")

	errUnexpectedRedirect = errors.New("the rate provider returned an unexpected redirect")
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

type cacheEntry struct {
	rate      Rate
	err       error
	storedAt  time.Time
	expiresAt time.Time
	seq       uint64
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
	maxEntries int
	httpClient HTTPDoer
	nowFunc    func() time.Time

	mu       sync.Mutex
	cache    map[rateKey]cacheEntry
	cacheSeq uint64
	inflight map[rateKey]*inflightCall
}

// NewClient builds a client that caches exchange rates.
func NewClient(baseURL string, ttl time.Duration, httpClient HTTPDoer, nowFunc func() time.Time) *Client {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = DefaultAPIURL
	}
	if ttl <= 0 {
		ttl = DefaultCacheTTL
	}
	if httpClient == nil {
		httpClient = &http.Client{
			Timeout: defaultHTTPTimeout,
			// Refuse redirects to prevent protocol downgrade and SSRF.
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return errUnexpectedRedirect
			},
		}
	}
	if nowFunc == nil {
		nowFunc = time.Now
	}
	return &Client{
		baseURL:    strings.TrimSpace(baseURL),
		ttl:        ttl,
		maxEntries: maxCacheEntries,
		httpClient: httpClient,
		nowFunc:    nowFunc,
		cache:      make(map[rateKey]cacheEntry),
		inflight:   make(map[rateKey]*inflightCall),
	}
}

// ConvertMinorUnits converts minor currency units with an exact decimal rate.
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

// NormalizeDecimal checks a positive decimal or scientific-notation string and returns a plain decimal string.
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
	if len(intPart)+len(fracPart) > maxMantissaDigits {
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
	digitCount := len(out)
	if strings.Contains(out, ".") {
		digitCount--
	}
	if digitCount > maxMantissaDigits {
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
	if entry, ok := c.cache[key]; ok {
		if now.Before(entry.expiresAt) {
			c.mu.Unlock()
			return entry.rate, entry.err
		}
		delete(c.cache, key)
	}
	if err := ctx.Err(); err != nil {
		c.mu.Unlock()
		return Rate{}, err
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
		completedAt := c.nowFunc()

		c.mu.Lock()
		if entry, ok := c.buildCacheEntry(rate, err, completedAt); ok {
			c.storeCacheLocked(key, entry, completedAt)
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

func (c *Client) buildCacheEntry(rate Rate, err error, completedAt time.Time) (cacheEntry, bool) {
	if err == nil {
		storedAt := rate.FetchedAt
		if storedAt.IsZero() {
			storedAt = completedAt
		}
		return cacheEntry{
			rate:      rate,
			storedAt:  storedAt,
			expiresAt: storedAt.Add(c.ttl),
		}, true
	}

	var negTTL time.Duration
	switch {
	case errors.Is(err, ErrUnsupportedCurrency):
		negTTL = min(defaultUnsupportedCacheTTL, c.ttl)
	case errors.Is(err, ErrRateUnavailable):
		negTTL = min(defaultUnavailableCacheTTL, c.ttl)
	default:
		return cacheEntry{}, false
	}
	return cacheEntry{
		err:       err,
		storedAt:  completedAt,
		expiresAt: completedAt.Add(negTTL),
	}, true
}

func (c *Client) storeCacheLocked(key rateKey, entry cacheEntry, now time.Time) {
	if c.maxEntries <= 0 {
		return
	}
	for k, existing := range c.cache {
		if !now.Before(existing.expiresAt) {
			delete(c.cache, k)
		}
	}

	c.cacheSeq++
	entry.seq = c.cacheSeq

	if _, exists := c.cache[key]; exists {
		c.cache[key] = entry
		return
	}

	for len(c.cache) >= c.maxEntries {
		var oldestKey rateKey
		var oldest cacheEntry
		first := true
		for k, v := range c.cache {
			if first || v.storedAt.Before(oldest.storedAt) || (v.storedAt.Equal(oldest.storedAt) && v.seq < oldest.seq) {
				oldestKey = k
				oldest = v
				first = false
			}
		}
		delete(c.cache, oldestKey)
	}

	c.cache[key] = entry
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

	sem := make(chan struct{}, maxConcurrentFetches)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, src := range unique {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			mu.Lock()
			errs[src] = ctx.Err()
			mu.Unlock()
			continue
		}
		wg.Add(1)
		go func(sourceCode string) {
			defer wg.Done()
			defer func() { <-sem }()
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
	Amount json.RawMessage            `json:"amount"`
	Base   string                     `json:"base"`
	Date   string                     `json:"date"`
	Rates  map[string]json.RawMessage `json:"rates"`
}

func (c *Client) fetchRate(ctx context.Context, from, to string) (Rate, error) {
	endpoint, err := url.Parse(c.baseURL)
	if err != nil {
		return Rate{}, fmt.Errorf("%w: the endpoint URL is invalid", ErrRateUnavailable)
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
	defer func() {
		_ = resp.Body.Close()
	}()

	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusUnprocessableEntity {
		return Rate{}, fmt.Errorf("%w: %s to %s", ErrUnsupportedCurrency, from, to)
	}
	if resp.StatusCode != http.StatusOK {
		return Rate{}, fmt.Errorf("%w: upstream status %d", ErrRateUnavailable, resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return Rate{}, fmt.Errorf("%w: read response body: %v", ErrRateUnavailable, err)
	}
	if len(body) > maxResponseBytes {
		return Rate{}, fmt.Errorf("%w: the response body exceeds the size limit", ErrRateUnavailable)
	}

	dec := json.NewDecoder(bytes.NewReader(body))
	var payload frankfurterResponse
	if err := dec.Decode(&payload); err != nil {
		return Rate{}, fmt.Errorf("%w: decode response: %v", ErrRateUnavailable, err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return Rate{}, fmt.Errorf("%w: the response contains trailing data", ErrRateUnavailable)
	}

	if payload.Base != "" && !strings.EqualFold(payload.Base, from) {
		return Rate{}, fmt.Errorf("%w: mismatched base currency %q", ErrRateUnavailable, payload.Base)
	}

	if payload.Rates == nil {
		return Rate{}, fmt.Errorf("%w: the response does not include a rates object", ErrRateUnavailable)
	}

	rawRate, ok := payload.Rates[to]
	if !ok {
		return Rate{}, fmt.Errorf("%w: missing rate for %s", ErrUnsupportedCurrency, to)
	}

	rawAmount := ""
	if len(payload.Amount) > 0 {
		rawAmount = string(bytes.TrimSpace(payload.Amount))
	}
	value, err := computeUnitRate(string(bytes.TrimSpace(rawRate)), rawAmount)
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

	intPart := new(big.Int).Quo(unit.Num(), unit.Denom())
	maxFracDigits := maxMantissaDigits - 1
	if intPart.Sign() > 0 {
		intDigits := len(intPart.String())
		if intDigits > maxMantissaDigits {
			return "", ErrInvalidRate
		}
		maxFracDigits = maxMantissaDigits - intDigits
	}

	// Use exact decimal output when the reduced denominator has only factors of 2 and 5.
	if exactPrec, ok := exactDecimalPlaces(unit.Denom(), maxFracDigits); ok {
		return NormalizeDecimal(unit.FloatString(exactPrec))
	}

	prec := unitRatePrecision
	if intPart.Sign() == 0 {
		scaled := new(big.Int).Set(unit.Num())
		ten := big.NewInt(10)
		leadingZeros := 0
		for leadingZeros < maxFracDigits {
			scaled.Mul(scaled, ten)
			if scaled.Cmp(unit.Denom()) >= 0 {
				break
			}
			leadingZeros++
		}
		prec = leadingZeros + unitRatePrecision
	}
	if prec > maxFracDigits {
		prec = maxFracDigits
	}
	return NormalizeDecimal(unit.FloatString(prec))
}

func exactDecimalPlaces(denom *big.Int, limit int) (int, bool) {
	d := new(big.Int).Set(denom)
	twos := 0
	for d.Bit(0) == 0 {
		d.Rsh(d, 1)
		twos++
		if twos > limit {
			return 0, false
		}
	}

	fives := 0
	five := big.NewInt(5)
	zero := big.NewInt(0)
	rem := new(big.Int)
	for {
		q, r := new(big.Int).QuoRem(d, five, rem)
		if r.Cmp(zero) != 0 {
			break
		}
		d = q
		fives++
		if fives > limit {
			return 0, false
		}
	}

	if d.Cmp(big.NewInt(1)) != 0 {
		return 0, false
	}
	return max(twos, fives), true
}
