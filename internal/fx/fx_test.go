package fx

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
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
