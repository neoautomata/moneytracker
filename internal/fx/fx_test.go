package fx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/neoautomata/moneytracker/internal/money"
)

func TestNormalizeDecimal(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "standard decimal", input: "0.885", want: "0.885"},
		{name: "trims trailing zeros", input: "0.8850", want: "0.885"},
		{name: "integer one", input: "1.00", want: "1"},
		{name: "leading zeros", input: "001.250", want: "1.25"},
		{name: "leading dot", input: ".5", want: "0.5"},
		{name: "explicit plus", input: "+1.50", want: "1.5"},
		{name: "scientific negative exp", input: "5.7e-3", want: "0.0057"},
		{name: "scientific positive exp", input: "1.25E+2", want: "125"},
		{name: "scientific large integer", input: "2e3", want: "2000"},
		{name: "empty", input: "", wantErr: true},
		{name: "whitespace", input: "   ", wantErr: true},
		{name: "zero", input: "0", wantErr: true},
		{name: "zero decimal", input: "0.000", wantErr: true},
		{name: "negative", input: "-0.885", wantErr: true},
		{name: "multiple dots", input: "1.2.3", wantErr: true},
		{name: "letters", input: "abc", wantErr: true},
		{name: "nan", input: "NaN", wantErr: true},
		{name: "bad exponent", input: "1e", wantErr: true},
		{name: "huge exponent", input: "1e99", wantErr: true},
		{name: "max mantissa digits integer", input: strings.Repeat("9", maxMantissaDigits), want: strings.Repeat("9", maxMantissaDigits)},
		{name: "max mantissa digits fractional", input: "0." + strings.Repeat("1", maxMantissaDigits-1), want: "0." + strings.Repeat("1", maxMantissaDigits-1)},
		{name: "over max mantissa digits integer", input: strings.Repeat("9", maxMantissaDigits+1), wantErr: true},
		{name: "over max mantissa digits fractional", input: "0." + strings.Repeat("1", maxMantissaDigits), wantErr: true},
		{name: "over max mantissa with leading zeros", input: strings.Repeat("0", maxMantissaDigits) + "1", wantErr: true},
		{name: "exponent expansion over max digits", input: strings.Repeat("9", 40) + "e30", wantErr: true},
		{name: "negative exponent expansion over max digits", input: "0." + strings.Repeat("1", 40) + "e-30", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NormalizeDecimal(tc.input)
			if tc.wantErr {
				if !errors.Is(err, ErrInvalidRate) {
					t.Fatalf("NormalizeDecimal(%q) err = %v, want ErrInvalidRate", tc.input, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("NormalizeDecimal(%q) unexpected error: %v", tc.input, err)
			}
			if got != tc.want {
				t.Fatalf("NormalizeDecimal(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestConvertMinorUnits(t *testing.T) {
	tests := []struct {
		name    string
		amount  int64
		rate    string
		want    int64
		wantErr error
	}{
		{name: "zero amount", amount: 0, rate: "0.885", want: 0},
		{name: "exact positive", amount: 1000, rate: "0.885", want: 885},
		{name: "exact negative", amount: -1000, rate: "0.885", want: -885},
		{name: "half away from zero positive", amount: 100, rate: "0.885", want: 89},
		{name: "half away from zero negative", amount: -100, rate: "0.885", want: -89},
		{name: "round down positive", amount: 100, rate: "0.884", want: 88},
		{name: "round down negative", amount: -100, rate: "0.884", want: -88},
		{name: "jpy small rate", amount: 10000, rate: "0.0057", want: 57},
		{name: "identity rate max int64", amount: math.MaxInt64, rate: "1", want: math.MaxInt64},
		{name: "identity rate min int64", amount: math.MinInt64, rate: "1", want: math.MinInt64},
		{name: "overflow positive", amount: math.MaxInt64, rate: "1.01", wantErr: money.ErrAmountOverflow},
		{name: "overflow negative", amount: math.MinInt64, rate: "1.01", wantErr: money.ErrAmountOverflow},
		{name: "invalid rate zero", amount: 100, rate: "0", wantErr: ErrInvalidRate},
		{name: "invalid rate negative", amount: 100, rate: "-0.5", wantErr: ErrInvalidRate},
		{name: "invalid rate text", amount: 100, rate: "invalid", wantErr: ErrInvalidRate},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ConvertMinorUnits(tc.amount, tc.rate)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("ConvertMinorUnits(%d, %q) err = %v, want %v", tc.amount, tc.rate, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ConvertMinorUnits(%d, %q) unexpected error: %v", tc.amount, tc.rate, err)
			}
			if got != tc.want {
				t.Fatalf("ConvertMinorUnits(%d, %q) = %d, want %d", tc.amount, tc.rate, got, tc.want)
			}
		})
	}
}

func TestClientRateCachingAndExpiry(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count := hits.Add(1)
		if r.URL.Query().Get("base") != "USD" || r.URL.Query().Get("symbols") != "CHF" {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		rate := "0.8850"
		if count > 1 {
			rate = "0.9000"
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"amount":1.0,"base":"USD","date":"2026-11-26","rates":{"CHF":%s}}`, rate)
	}))
	defer srv.Close()

	var mu sync.Mutex
	now := time.Date(2026, time.November, 26, 12, 0, 0, 0, time.UTC)
	nowFunc := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}

	client := NewClient(srv.URL, 1*time.Hour, srv.Client(), nowFunc)
	ctx := context.Background()

	// First request fetches from the server.
	r1, err := client.Rate(ctx, "usd", "chf")
	if err != nil {
		t.Fatalf("first Rate failed: %v", err)
	}
	if r1.From != "USD" || r1.To != "CHF" || r1.Value != "0.885" || r1.Date != "2026-11-26" {
		t.Fatalf("unexpected rate: %+v", r1)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1", hits.Load())
	}

	// Second request within TTL returns cached value.
	mu.Lock()
	now = now.Add(30 * time.Minute)
	mu.Unlock()

	r2, err := client.Rate(ctx, "USD", "CHF")
	if err != nil {
		t.Fatalf("second Rate failed: %v", err)
	}
	if r2.Value != "0.885" {
		t.Fatalf("cached rate = %q, want 0.885", r2.Value)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits after cached call = %d, want 1", hits.Load())
	}

	// Request after TTL refreshes from upstream.
	mu.Lock()
	now = now.Add(31 * time.Minute)
	mu.Unlock()

	r3, err := client.Rate(ctx, "USD", "CHF")
	if err != nil {
		t.Fatalf("third Rate failed: %v", err)
	}
	if r3.Value != "0.9" {
		t.Fatalf("refreshed rate = %q, want 0.9", r3.Value)
	}
	if hits.Load() != 2 {
		t.Fatalf("hits after expiry = %d, want 2", hits.Load())
	}
}

func TestClientRateSameCurrencyAndValidation(t *testing.T) {
	now := time.Date(2026, time.November, 26, 12, 0, 0, 0, time.UTC)
	client := NewClient("http://127.0.0.1:1", 1*time.Hour, nil, func() time.Time { return now })

	r, err := client.Rate(context.Background(), "CHF", "CHF")
	if err != nil {
		t.Fatalf("same currency Rate failed: %v", err)
	}
	if r.Value != "1" || r.From != "CHF" || r.To != "CHF" {
		t.Fatalf("unexpected same-currency rate: %+v", r)
	}

	if _, err := client.Rate(context.Background(), "US", "CHF"); !errors.Is(err, ErrUnsupportedCurrency) {
		t.Fatalf("short source code err = %v, want ErrUnsupportedCurrency", err)
	}
	if _, err := client.Rate(context.Background(), "USD", "CH1"); !errors.Is(err, ErrUnsupportedCurrency) {
		t.Fatalf("invalid target code err = %v, want ErrUnsupportedCurrency", err)
	}
}

func TestClientConcurrentDeduplication(t *testing.T) {
	var hits atomic.Int32
	gate := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		<-gate
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"amount":1,"base":"USD","date":"2026-11-26","rates":{"CHF":0.88}}`))
	}))
	defer srv.Close()

	client := NewClient(srv.URL, 1*time.Hour, srv.Client(), time.Now)

	const workers = 10
	var wg sync.WaitGroup
	wg.Add(workers)
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			r, err := client.Rate(context.Background(), "USD", "CHF")
			if err != nil {
				errs <- err
				return
			}
			if r.Value != "0.88" {
				errs <- fmt.Errorf("got value %q, want 0.88", r.Value)
			}
		}()
	}

	// Wait briefly so goroutines join the inflight call before releasing the server.
	time.Sleep(30 * time.Millisecond)
	close(gate)
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatalf("concurrent Rate error: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("upstream hits = %d, want 1", hits.Load())
	}
}

func TestClientRatesPartialErrorsAndUpstreamFailures(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := r.URL.Query().Get("base")
		switch base {
		case "USD":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"amount":10,"base":"USD","date":"2026-11-26","rates":{"CHF":8.85}}`))
		case "XYZ":
			http.Error(w, "not found", http.StatusNotFound)
		case "ERR":
			http.Error(w, "boom", http.StatusInternalServerError)
		case "BAD":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"amount":1,"base":"EUR","date":"2026-11-26","rates":{"CHF":0.95}}`))
		default:
			http.Error(w, "unexpected", http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	client := NewClient(srv.URL, 1*time.Hour, srv.Client(), time.Now)
	rates, errs := client.Rates(context.Background(), []string{"USD", "XYZ", "ERR", "BAD", "USD"}, "CHF")

	if len(rates) != 1 || rates["USD"].Value != "0.885" {
		t.Fatalf("unexpected rates: %+v", rates)
	}
	if !errors.Is(errs["XYZ"], ErrUnsupportedCurrency) {
		t.Fatalf("XYZ err = %v, want ErrUnsupportedCurrency", errs["XYZ"])
	}
	if !errors.Is(errs["ERR"], ErrRateUnavailable) {
		t.Fatalf("ERR err = %v, want ErrRateUnavailable", errs["ERR"])
	}
	if !errors.Is(errs["BAD"], ErrRateUnavailable) {
		t.Fatalf("BAD err = %v, want ErrRateUnavailable", errs["BAD"])
	}
}

func TestClientPreCancelledContextOnCacheMiss(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"amount":1,"base":"USD","date":"2026-11-26","rates":{"CHF":0.88}}`))
	}))
	defer srv.Close()

	client := NewClient(srv.URL, 1*time.Hour, srv.Client(), time.Now)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := client.Rate(ctx, "USD", "CHF")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Rate with cancelled ctx err = %v, want context.Canceled", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("upstream hits = %d, want 0", hits.Load())
	}
}

func TestClientInflightCallerCancellationPreservesOtherWaiter(t *testing.T) {
	var hits atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		close(started)
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"amount":1,"base":"USD","date":"2026-11-26","rates":{"CHF":0.885}}`))
	}))
	defer srv.Close()

	client := NewClient(srv.URL, 1*time.Hour, srv.Client(), time.Now)

	ctx1, cancel1 := context.WithCancel(context.Background())
	err1Ch := make(chan error, 1)
	go func() {
		_, err := client.Rate(ctx1, "USD", "CHF")
		err1Ch <- err
	}()

	<-started

	type result struct {
		rate Rate
		err  error
	}
	res2Ch := make(chan result, 1)
	go func() {
		r, err := client.Rate(context.Background(), "USD", "CHF")
		res2Ch <- result{rate: r, err: err}
	}()

	// Wait until caller 2 joins the inflight call before cancelling caller 1.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		client.mu.Lock()
		_, hasInflight := client.inflight[rateKey{from: "USD", to: "CHF"}]
		client.mu.Unlock()
		if hasInflight {
			time.Sleep(10 * time.Millisecond)
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	cancel1()
	if err := <-err1Ch; !errors.Is(err, context.Canceled) {
		t.Fatalf("caller 1 err = %v, want context.Canceled", err)
	}

	close(release)
	res2 := <-res2Ch
	if res2.err != nil {
		t.Fatalf("caller 2 unexpected error: %v", res2.err)
	}
	if res2.rate.Value != "0.885" {
		t.Fatalf("caller 2 rate = %q, want 0.885", res2.rate.Value)
	}
	if hits.Load() != 1 {
		t.Fatalf("upstream hits = %d, want 1", hits.Load())
	}
}

func TestClientNegativeCachingAndExpiry(t *testing.T) {
	var hitsUnsupported atomic.Int32
	var hitsUnavailable atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("base") {
		case "XYZ":
			n := hitsUnsupported.Add(1)
			if n == 1 {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"amount":1,"base":"XYZ","date":"2026-11-26","rates":{"CHF":1.25}}`))
		case "ERR":
			n := hitsUnavailable.Add(1)
			if n == 1 {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"amount":1,"base":"ERR","date":"2026-11-26","rates":{"CHF":0.75}}`))
		default:
			http.Error(w, "unexpected", http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	var mu sync.Mutex
	now := time.Date(2026, time.November, 26, 12, 0, 0, 0, time.UTC)
	nowFunc := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}

	client := NewClient(srv.URL, 1*time.Hour, srv.Client(), nowFunc)
	ctx := context.Background()

	// Unsupported currency error caches for 5 minutes.
	if _, err := client.Rate(ctx, "XYZ", "CHF"); !errors.Is(err, ErrUnsupportedCurrency) {
		t.Fatalf("first XYZ err = %v, want ErrUnsupportedCurrency", err)
	}
	if hitsUnsupported.Load() != 1 {
		t.Fatalf("XYZ hits after first call = %d, want 1", hitsUnsupported.Load())
	}

	mu.Lock()
	now = now.Add(4*time.Minute + 59*time.Second)
	mu.Unlock()

	if _, err := client.Rate(ctx, "XYZ", "CHF"); !errors.Is(err, ErrUnsupportedCurrency) {
		t.Fatalf("cached XYZ err = %v, want ErrUnsupportedCurrency", err)
	}
	if hitsUnsupported.Load() != 1 {
		t.Fatalf("XYZ hits within negative TTL = %d, want 1", hitsUnsupported.Load())
	}

	mu.Lock()
	now = now.Add(2 * time.Second)
	mu.Unlock()

	r, err := client.Rate(ctx, "XYZ", "CHF")
	if err != nil {
		t.Fatalf("XYZ retry after negative TTL failed: %v", err)
	}
	if r.Value != "1.25" || hitsUnsupported.Load() != 2 {
		t.Fatalf("XYZ retry got value=%q hits=%d, want 1.25 and 2", r.Value, hitsUnsupported.Load())
	}

	// Transient unavailability caches for 30 seconds.
	if _, err := client.Rate(ctx, "ERR", "CHF"); !errors.Is(err, ErrRateUnavailable) {
		t.Fatalf("first ERR err = %v, want ErrRateUnavailable", err)
	}
	if hitsUnavailable.Load() != 1 {
		t.Fatalf("ERR hits after first call = %d, want 1", hitsUnavailable.Load())
	}

	mu.Lock()
	now = now.Add(29 * time.Second)
	mu.Unlock()

	if _, err := client.Rate(ctx, "ERR", "CHF"); !errors.Is(err, ErrRateUnavailable) {
		t.Fatalf("cached ERR err = %v, want ErrRateUnavailable", err)
	}
	if hitsUnavailable.Load() != 1 {
		t.Fatalf("ERR hits within negative TTL = %d, want 1", hitsUnavailable.Load())
	}

	mu.Lock()
	now = now.Add(2 * time.Second)
	mu.Unlock()

	r2, err := client.Rate(ctx, "ERR", "CHF")
	if err != nil {
		t.Fatalf("ERR retry after negative TTL failed: %v", err)
	}
	if r2.Value != "0.75" || hitsUnavailable.Load() != 2 {
		t.Fatalf("ERR retry got value=%q hits=%d, want 0.75 and 2", r2.Value, hitsUnavailable.Load())
	}
}

func TestClientNegativeCacheRespectsShortClientTTL(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()

	var mu sync.Mutex
	now := time.Date(2026, time.November, 26, 12, 0, 0, 0, time.UTC)
	nowFunc := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}

	client := NewClient(srv.URL, 10*time.Second, srv.Client(), nowFunc)
	ctx := context.Background()

	if _, err := client.Rate(ctx, "XYZ", "CHF"); !errors.Is(err, ErrUnsupportedCurrency) {
		t.Fatalf("first call err = %v, want ErrUnsupportedCurrency", err)
	}
	mu.Lock()
	now = now.Add(9 * time.Second)
	mu.Unlock()
	if _, err := client.Rate(ctx, "XYZ", "CHF"); !errors.Is(err, ErrUnsupportedCurrency) {
		t.Fatalf("second call err = %v, want ErrUnsupportedCurrency", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits within 10s client TTL = %d, want 1", hits.Load())
	}

	mu.Lock()
	now = now.Add(2 * time.Second)
	mu.Unlock()
	if _, err := client.Rate(ctx, "XYZ", "CHF"); !errors.Is(err, ErrUnsupportedCurrency) {
		t.Fatalf("third call err = %v, want ErrUnsupportedCurrency", err)
	}
	if hits.Load() != 2 {
		t.Fatalf("hits after 10s client TTL = %d, want 2", hits.Load())
	}
}

type mockHTTPDoer func(req *http.Request) (*http.Response, error)

func (f mockHTTPDoer) Do(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestClientCachePruningAndEntryCap(t *testing.T) {
	var hits atomic.Int32
	doer := mockHTTPDoer(func(req *http.Request) (*http.Response, error) {
		hits.Add(1)
		base := req.URL.Query().Get("base")
		to := req.URL.Query().Get("symbols")
		body := fmt.Sprintf(`{"amount":1,"base":%q,"date":"2026-11-26","rates":{%q:1.5}}`, base, to)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
		}, nil
	})

	var mu sync.Mutex
	now := time.Date(2026, time.November, 26, 12, 0, 0, 0, time.UTC)
	nowFunc := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}

	client := NewClient("https://example.invalid/latest", 1*time.Hour, doer, nowFunc)
	ctx := context.Background()

	// Generate 260 distinct valid 3-letter currency codes (AAA..AJZ).
	codes := make([]string, 0, maxCacheEntries+4)
	for i := 0; i < maxCacheEntries+4; i++ {
		code := fmt.Sprintf("A%c%c", 'A'+(i/26), 'A'+(i%26))
		codes = append(codes, code)
	}

	for _, code := range codes {
		if _, err := client.Rate(ctx, code, "CHF"); err != nil {
			t.Fatalf("Rate(%s, CHF) failed: %v", code, err)
		}
		mu.Lock()
		now = now.Add(time.Second)
		mu.Unlock()
	}

	client.mu.Lock()
	cacheLen := len(client.cache)
	_, hasOldest := client.cache[rateKey{from: codes[0], to: "CHF"}]
	_, hasNewest := client.cache[rateKey{from: codes[len(codes)-1], to: "CHF"}]
	client.mu.Unlock()

	if cacheLen != maxCacheEntries {
		t.Fatalf("cache length = %d, want %d", cacheLen, maxCacheEntries)
	}
	if hasOldest {
		t.Fatalf("expected oldest entry %s to be evicted", codes[0])
	}
	if !hasNewest {
		t.Fatalf("expected newest entry %s to remain cached", codes[len(codes)-1])
	}

	// Advance past TTL and write one new entry to verify expired entries are pruned.
	mu.Lock()
	now = now.Add(2 * time.Hour)
	mu.Unlock()

	if _, err := client.Rate(ctx, "USD", "CHF"); err != nil {
		t.Fatalf("Rate(USD, CHF) after expiry failed: %v", err)
	}

	client.mu.Lock()
	prunedLen := len(client.cache)
	client.mu.Unlock()
	if prunedLen != 1 {
		t.Fatalf("cache length after pruning expired entries = %d, want 1", prunedLen)
	}
}

func TestClientRatesBoundedConcurrency(t *testing.T) {
	var inFlight atomic.Int32
	var maxSeen atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			prev := maxSeen.Load()
			if cur <= prev || maxSeen.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
		inFlight.Add(-1)

		base := r.URL.Query().Get("base")
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"amount":1,"base":%q,"date":"2026-11-26","rates":{"CHF":0.9}}`, base)
	}))
	defer srv.Close()

	client := NewClient(srv.URL, 1*time.Hour, srv.Client(), time.Now)
	sources := []string{"USD", "EUR", "GBP", "JPY", "CAD", "AUD", "NZD", "SEK", "NOK", "DKK", "PLN", "CZK"}

	rates, errs := client.Rates(context.Background(), sources, "CHF")
	if len(errs) != 0 {
		t.Fatalf("unexpected Rates errors: %v", errs)
	}
	if len(rates) != len(sources) {
		t.Fatalf("got %d rates, want %d", len(rates), len(sources))
	}
	if maxSeen.Load() > maxConcurrentFetches {
		t.Fatalf("max concurrent fetches = %d, want <= %d", maxSeen.Load(), maxConcurrentFetches)
	}
	if maxSeen.Load() < 2 {
		t.Fatalf("expected concurrent fetches >= 2, got %d", maxSeen.Load())
	}
}

func TestClientRejectsOversizedResponseAndTrailingJSON(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantErr bool
		wantVal string
	}{
		{
			name:    "valid with trailing whitespace",
			body:    `{"amount":1,"base":"USD","date":"2026-11-26","rates":{"CHF":0.88}}   ` + "\n\t ",
			wantVal: "0.88",
		},
		{
			name:    "trailing json object",
			body:    `{"amount":1,"base":"USD","date":"2026-11-26","rates":{"CHF":0.88}}{"extra":1}`,
			wantErr: true,
		},
		{
			name:    "trailing garbage",
			body:    `{"amount":1,"base":"USD","date":"2026-11-26","rates":{"CHF":0.88}} garbage`,
			wantErr: true,
		},
		{
			name:    "oversized response body",
			body:    `{"amount":1,"base":"USD","date":"` + strings.Repeat("a", maxResponseBytes+10) + `","rates":{"CHF":0.88}}`,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()

			client := NewClient(srv.URL, 1*time.Hour, srv.Client(), time.Now)
			r, err := client.Rate(context.Background(), "USD", "CHF")
			if tc.wantErr {
				if !errors.Is(err, ErrRateUnavailable) {
					t.Fatalf("Rate err = %v, want ErrRateUnavailable", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if r.Value != tc.wantVal {
				t.Fatalf("Rate value = %q, want %q", r.Value, tc.wantVal)
			}
		})
	}
}

func TestClientRefusesUpstreamRedirects(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"amount":1,"base":"USD","date":"2026-11-26","rates":{"CHF":0.88}}`))
	}))
	defer target.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redirector.Close()

	// Pass nil httpClient to exercise the default hardened client.
	client := NewClient(redirector.URL, 1*time.Hour, nil, time.Now)
	_, err := client.Rate(context.Background(), "USD", "CHF")
	if !errors.Is(err, ErrRateUnavailable) {
		t.Fatalf("redirect err = %v, want ErrRateUnavailable", err)
	}
	if !strings.Contains(err.Error(), errUnexpectedRedirect.Error()) {
		t.Fatalf("redirect err = %q, want to contain %q", err.Error(), errUnexpectedRedirect.Error())
	}
	if targetHits.Load() != 0 {
		t.Fatalf("redirect target hits = %d, want 0", targetHits.Load())
	}
}

func TestClientRejectsInvalidJSONRateAndAmountFields(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantErr error
		wantVal string
	}{
		{
			name:    "omitted amount defaults to one",
			body:    `{"base":"USD","date":"2026-11-26","rates":{"CHF":0.885}}`,
			wantVal: "0.885",
		},
		{
			name:    "null amount",
			body:    `{"amount":null,"base":"USD","date":"2026-11-26","rates":{"CHF":0.885}}`,
			wantErr: ErrRateUnavailable,
		},
		{
			name:    "zero amount",
			body:    `{"amount":0,"base":"USD","date":"2026-11-26","rates":{"CHF":0.885}}`,
			wantErr: ErrRateUnavailable,
		},
		{
			name:    "negative amount",
			body:    `{"amount":-1,"base":"USD","date":"2026-11-26","rates":{"CHF":0.885}}`,
			wantErr: ErrRateUnavailable,
		},
		{
			name:    "null rate",
			body:    `{"amount":1,"base":"USD","date":"2026-11-26","rates":{"CHF":null}}`,
			wantErr: ErrRateUnavailable,
		},
		{
			name:    "zero rate",
			body:    `{"amount":1,"base":"USD","date":"2026-11-26","rates":{"CHF":0}}`,
			wantErr: ErrRateUnavailable,
		},
		{
			name:    "negative rate",
			body:    `{"amount":1,"base":"USD","date":"2026-11-26","rates":{"CHF":-0.885}}`,
			wantErr: ErrRateUnavailable,
		},
		{
			name:    "null rates object",
			body:    `{"amount":1,"base":"USD","date":"2026-11-26","rates":null}`,
			wantErr: ErrRateUnavailable,
		},
		{
			name:    "null body",
			body:    `null`,
			wantErr: ErrRateUnavailable,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()

			client := NewClient(srv.URL, 1*time.Hour, srv.Client(), time.Now)
			r, err := client.Rate(context.Background(), "USD", "CHF")
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("Rate err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if r.Value != tc.wantVal {
				t.Fatalf("Rate value = %q, want %q", r.Value, tc.wantVal)
			}
		})
	}
}

func TestComputeUnitRatePrecisionAndUnderflow(t *testing.T) {
	tests := []struct {
		name    string
		rate    string
		amount  string
		want    string
		wantErr bool
	}{
		{name: "unit amount preserves exact small rate", rate: "1e-9", amount: "1", want: "0.000000001"},
		{name: "empty amount preserves exact rate", rate: "0.8850", amount: "", want: "0.885"},
		{name: "terminating decimal small rate divided by 10", rate: "1e-9", amount: "10", want: "0.0000000001"},
		{name: "terminating decimal power of two denominator", rate: "1", amount: "16", want: "0.0625"},
		{name: "terminating decimal non-unit amount", rate: "8.85", amount: "10", want: "0.885"},
		{name: "repeating fraction uses 12 decimal places", rate: "1", amount: "3", want: "0.333333333333"},
		{name: "tiny repeating fraction avoids underflow", rate: "1e-9", amount: "3", want: "0.000000000333333333333"},
		{name: "repeating fraction above one", rate: "10", amount: "3", want: "3.333333333333"},
		{name: "invalid zero amount", rate: "1", amount: "0", wantErr: true},
		{name: "invalid negative amount", rate: "1", amount: "-5", wantErr: true},
		{name: "invalid null amount", rate: "1", amount: "null", wantErr: true},
		{name: "invalid zero rate", rate: "0", amount: "10", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := computeUnitRate(tc.rate, tc.amount)
			if tc.wantErr {
				if !errors.Is(err, ErrInvalidRate) {
					t.Fatalf("computeUnitRate(%q, %q) err = %v, want ErrInvalidRate", tc.rate, tc.amount, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("computeUnitRate(%q, %q) unexpected error: %v", tc.rate, tc.amount, err)
			}
			if got != tc.want {
				t.Fatalf("computeUnitRate(%q, %q) = %q, want %q", tc.rate, tc.amount, got, tc.want)
			}
		})
	}
}
