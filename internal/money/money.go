// Package money provides pure integer functions for minor-unit currency values.
package money

import (
	"errors"
	"fmt"
	"math"
	"strings"
)

var (
	errEmptyAmount   = errors.New("the amount is empty")
	errInvalidAmount = errors.New("the amount has an invalid format")
	// ErrAmountOverflow indicates an amount that exceeds 64-bit integer limits.
	ErrAmountOverflow = errors.New("the amount exceeds integer limits")
)

// ParseAmount parses a decimal currency string into integer minor units.
// It trims whitespace. It accepts an optional sign and up to two decimal digits.
func ParseAmount(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errEmptyAmount
	}

	negative := false
	switch s[0] {
	case '-':
		negative = true
		s = s[1:]
	case '+':
		s = s[1:]
	}

	if s == "" {
		return 0, errInvalidAmount
	}

	parts := strings.Split(s, ".")
	if len(parts) > 2 {
		return 0, errInvalidAmount
	}

	intPart := parts[0]
	if intPart == "" {
		return 0, errInvalidAmount
	}

	var fracUnits uint64
	if len(parts) == 2 {
		fracPart := parts[1]
		if len(fracPart) == 0 || len(fracPart) > 2 {
			return 0, errInvalidAmount
		}
		for i := 0; i < len(fracPart); i++ {
			c := fracPart[i]
			if c < '0' || c > '9' {
				return 0, errInvalidAmount
			}
		}
		if len(fracPart) == 1 {
			fracUnits = uint64(fracPart[0]-'0') * 10
		} else {
			fracUnits = uint64(fracPart[0]-'0')*10 + uint64(fracPart[1]-'0')
		}
	}

	for i := 0; i < len(intPart); i++ {
		c := intPart[i]
		if c < '0' || c > '9' {
			return 0, errInvalidAmount
		}
	}

	var intUnits uint64
	const maxUint64 = ^uint64(0)
	for i := 0; i < len(intPart); i++ {
		digit := uint64(intPart[i] - '0')
		if intUnits > (maxUint64-digit)/10 {
			return 0, ErrAmountOverflow
		}
		intUnits = intUnits*10 + digit
	}

	const maxBefore100 = maxUint64 / 100
	if intUnits > maxBefore100 {
		return 0, ErrAmountOverflow
	}
	cents := intUnits * 100
	if cents > maxUint64-fracUnits {
		return 0, ErrAmountOverflow
	}
	cents += fracUnits

	const minIntMagnitude = uint64(1) << 63
	const maxIntMagnitude = (uint64(1) << 63) - 1

	if negative {
		if cents > minIntMagnitude {
			return 0, ErrAmountOverflow
		}
		if cents == minIntMagnitude {
			return math.MinInt64, nil
		}
		return -int64(cents), nil
	}

	if cents > maxIntMagnitude {
		return 0, ErrAmountOverflow
	}
	return int64(cents), nil
}

// FormatBalance formats minor currency units into a decimal balance string.
func FormatBalance(bal int64) string {
	return formatMinorUnits(bal, "", "-")
}

// FormatDelta formats minor currency units into a signed decimal string that shows the difference.
func FormatDelta(delta int64) string {
	return formatMinorUnits(delta, "+ ", "- ")
}

func formatMinorUnits(amount int64, posPrefix, negPrefix string) string {
	prefix := posPrefix
	var mag uint64
	if amount < 0 {
		prefix = negPrefix
		mag = uint64(-(amount + 1)) + 1
	} else {
		mag = uint64(amount)
	}
	whole := mag / 100
	cents := mag % 100
	return fmt.Sprintf("%s%d.%02d", prefix, whole, cents)
}

// AddChecked adds two amounts in minor currency units.
// It returns an error when adding the amounts overflows 64-bit signed integers.
func AddChecked(a, b int64) (int64, error) {
	if b > 0 && a > math.MaxInt64-b {
		return 0, ErrAmountOverflow
	}
	if b < 0 && a < math.MinInt64-b {
		return 0, ErrAmountOverflow
	}
	return a + b, nil
}
