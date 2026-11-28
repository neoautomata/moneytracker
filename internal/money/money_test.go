package money

import (
	"errors"
	"math"
	"testing"
)

func TestParseAmount(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    int64
		wantErr error
	}{
		{name: "zero", input: "0", want: 0},
		{name: "explicit plus zero", input: "+0", want: 0},
		{name: "explicit minus zero", input: "-0", want: 0},
		{name: "minus zero decimal", input: "-0.00", want: 0},
		{name: "zero dot zero", input: "0.00", want: 0},
		{name: "leading zeros decimal", input: "0001.50", want: 150},
		{name: "positive int", input: "12", want: 1200},
		{name: "explicit positive", input: "+12.34", want: 1234},
		{name: "positive decimal", input: "12.34", want: 1234},
		{name: "single fraction digit", input: "1.5", want: 150},
		{name: "float loss test case", input: "1.15", want: 115},
		{name: "negative int", input: "-50", want: -5000},
		{name: "negative decimal", input: "-0.23", want: -23},
		{name: "whitespace surrounding", input: "   45.67  \t\n", want: 4567},
		{name: "max int64 limit", input: "92233720368547758.07", want: math.MaxInt64},
		{name: "min int64 limit", input: "-92233720368547758.08", want: math.MinInt64},

		// Check invalid inputs.
		{name: "empty string", input: "", wantErr: errEmptyAmount},
		{name: "whitespace only", input: "   ", wantErr: errEmptyAmount},
		{name: "only sign", input: "+", wantErr: errInvalidAmount},
		{name: "only minus", input: "-", wantErr: errInvalidAmount},
		{name: "no integer part", input: ".5", wantErr: errInvalidAmount},
		{name: "negative no integer part", input: "-.50", wantErr: errInvalidAmount},
		{name: "space after sign", input: "- 5", wantErr: errInvalidAmount},
		{name: "trailing dot", input: "12.", wantErr: errInvalidAmount},
		{name: "multiple dots", input: "12.3.4", wantErr: errInvalidAmount},
		{name: "too many fraction digits", input: "1.234", wantErr: errInvalidAmount},
		{name: "non-digit character", input: "12a.34", wantErr: errInvalidAmount},
		{name: "long digits with trailing letters", input: "999999999999999999999abc", wantErr: errInvalidAmount},
		{name: "nan text", input: "NaN", wantErr: errInvalidAmount},
		{name: "inf text", input: "Inf", wantErr: errInvalidAmount},
		{name: "overflow positive", input: "92233720368547758.08", wantErr: ErrAmountOverflow},
		{name: "overflow negative", input: "-92233720368547758.09", wantErr: ErrAmountOverflow},
		{name: "huge digits", input: "999999999999999999999999999", wantErr: ErrAmountOverflow},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseAmount(tc.input)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("ParseAmount(%q) error = %v, want %v", tc.input, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseAmount(%q) unexpected error: %v", tc.input, err)
			}
			if got != tc.want {
				t.Fatalf("ParseAmount(%q) = %d, want %d", tc.input, got, tc.want)
			}
		})
	}
}

func TestFormatBalance(t *testing.T) {
	tests := []struct {
		name string
		bal  int64
		want string
	}{
		{name: "positive", bal: 1234, want: "12.34"},
		{name: "positive cents", bal: 12, want: "0.12"},
		{name: "zero", bal: 0, want: "0.00"},
		{name: "negative", bal: -2345, want: "-23.45"},
		{name: "negative cents", bal: -23, want: "-0.23"},
		{name: "negative single digit cent", bal: -5, want: "-0.05"},
		{name: "max int64", bal: math.MaxInt64, want: "92233720368547758.07"},
		{name: "min int64", bal: math.MinInt64, want: "-92233720368547758.08"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := FormatBalance(tc.bal)
			if got != tc.want {
				t.Fatalf("FormatBalance(%d) = %q, want %q", tc.bal, got, tc.want)
			}
		})
	}
}

func TestFormatDelta(t *testing.T) {
	tests := []struct {
		name  string
		delta int64
		want  string
	}{
		{name: "positive", delta: 1234, want: "+ 12.34"},
		{name: "positive cents", delta: 12, want: "+ 0.12"},
		{name: "zero", delta: 0, want: "+ 0.00"},
		{name: "negative", delta: -2345, want: "- 23.45"},
		{name: "negative cents", delta: -23, want: "- 0.23"},
		{name: "max int64", delta: math.MaxInt64, want: "+ 92233720368547758.07"},
		{name: "min int64", delta: math.MinInt64, want: "- 92233720368547758.08"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := FormatDelta(tc.delta)
			if got != tc.want {
				t.Fatalf("FormatDelta(%d) = %q, want %q", tc.delta, got, tc.want)
			}
		})
	}
}

func TestAddChecked(t *testing.T) {
	tests := []struct {
		name    string
		a       int64
		b       int64
		want    int64
		wantErr bool
	}{
		{name: "simple add", a: 100, b: 200, want: 300},
		{name: "add negative", a: 500, b: -200, want: 300},
		{name: "add zero", a: 500, b: 0, want: 500},
		{name: "zero plus min int64", a: 0, b: math.MinInt64, want: math.MinInt64},
		{name: "max plus min int64", a: math.MaxInt64, b: math.MinInt64, want: -1},
		{name: "near max", a: math.MaxInt64 - 10, b: 10, want: math.MaxInt64},
		{name: "near min", a: math.MinInt64 + 10, b: -10, want: math.MinInt64},
		{name: "overflow positive", a: math.MaxInt64, b: 1, wantErr: true},
		{name: "underflow negative", a: math.MinInt64, b: -1, wantErr: true},
		{name: "overflow positive large", a: math.MaxInt64 / 2, b: math.MaxInt64/2 + 2, wantErr: true},
		{name: "underflow negative large", a: math.MinInt64 / 2, b: math.MinInt64/2 - 2, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := AddChecked(tc.a, tc.b)
			if tc.wantErr {
				if !errors.Is(err, ErrAmountOverflow) {
					t.Fatalf("AddChecked(%d, %d) error = %v, want ErrAmountOverflow", tc.a, tc.b, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("AddChecked(%d, %d) unexpected error: %v", tc.a, tc.b, err)
			}
			if got != tc.want {
				t.Fatalf("AddChecked(%d, %d) = %d, want %d", tc.a, tc.b, got, tc.want)
			}
		})
	}
}
