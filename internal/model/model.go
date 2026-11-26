// Package model defines domain entities and check rules.
package model

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
)

var (
	errInvalidUsername = errors.New("the username is invalid")
	// ErrInvalidKid indicates invalid child account data.
	ErrInvalidKid       = errors.New("the child account data is invalid")
	errInvalidSettings  = errors.New("the settings are invalid")
	errInvalidNoteCount = errors.New("the note count is invalid")
	// ErrDuplicateKidName indicates that a child account name already exists.
	ErrDuplicateKidName = errors.New("the child account name already exists")
	// ErrDuplicateUsername indicates that a username already exists.
	ErrDuplicateUsername = errors.New("the username already exists")
	errInvalidBirthday   = errors.New("the birthday is invalid")
	// ErrAdminAlreadyExists indicates that an administrator already exists.
	ErrAdminAlreadyExists = errors.New("an administrator already exists")
)

// User represents an authenticated user.
type User struct {
	ID       int64
	Username string
	IsAdmin  bool
}

// Kid represents a child account.
type Kid struct {
	ID               int64
	Name             string
	Balance          int64
	Allowance        int64
	LastAllowance    time.Time
	BirthdayMonth    int
	BirthdayDay      int
	LastBirthdayYear int
}

// LedgerEntry represents one balance change in a note.
type LedgerEntry struct {
	KidID   int64  `json:"KidID"`
	KidName string `json:"KidName,omitempty"`
	Start   int64  `json:"Start"`
	Diff    int64  `json:"Diff"`
	End     int64  `json:"End"`
}

// Note represents an audit log entry.
type Note struct {
	ID      int64
	Value   string
	Ledger  []LedgerEntry
	Created time.Time
	Author  string
}

// Settings stores system configuration values.
type Settings struct {
	PageTitle                  string
	Currency                   string
	SourceCurrencies           string
	Timezone                   string
	DefaultNoteCount           int
	MaxNoteCount               int
	AllowanceAuthor            string
	BirthdayAllowanceIncrement int64
}

// ValidateCurrencyCode checks that code is a 3-letter uppercase ASCII ISO 4217 currency code.
func ValidateCurrencyCode(code string) error {
	if len(code) != 3 {
		return fmt.Errorf("%w: currency code %q must use 3 uppercase letters", errInvalidSettings, code)
	}
	for i := 0; i < len(code); i++ {
		if code[i] < 'A' || code[i] > 'Z' {
			return fmt.Errorf("%w: currency code %q must use 3 uppercase letters", errInvalidSettings, code)
		}
	}
	return nil
}

// ParseSourceCurrencies splits, normalizes, and checks a comma-separated list of source currency codes.
// An empty string returns nil with no error.
func ParseSourceCurrencies(raw string) ([]string, error) {
	if raw == "" {
		return nil, nil
	}
	if strings.TrimSpace(raw) == "" {
		return nil, fmt.Errorf("%w: the source currencies value must not be blank", errInvalidSettings)
	}
	if hasControlOrNul(raw) {
		return nil, fmt.Errorf("%w: the source currencies value contains control characters", errInvalidSettings)
	}

	parts := strings.Split(raw, ",")
	seen := make(map[string]struct{}, len(parts))
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		code := strings.ToUpper(strings.TrimSpace(part))
		if code == "" {
			return nil, fmt.Errorf("%w: the source currencies list contains an empty item", errInvalidSettings)
		}
		if err := ValidateCurrencyCode(code); err != nil {
			return nil, err
		}
		if _, exists := seen[code]; exists {
			return nil, fmt.Errorf("%w: currency code %q appears more than once", errInvalidSettings, code)
		}
		seen[code] = struct{}{}
		result = append(result, code)
	}
	return result, nil
}

// NormalizeSourceCurrencies returns a canonical comma-separated list of uppercase currency codes.
func NormalizeSourceCurrencies(raw string) (string, error) {
	codes, err := ParseSourceCurrencies(raw)
	if err != nil {
		return "", err
	}
	return strings.Join(codes, ","), nil
}

// EffectiveSourceCurrencies returns configured source currencies that differ from the stored currency.
func (s Settings) EffectiveSourceCurrencies() []string {
	codes, err := ParseSourceCurrencies(s.SourceCurrencies)
	if err != nil || len(codes) == 0 {
		return nil
	}
	target := strings.ToUpper(strings.TrimSpace(s.Currency))
	filtered := make([]string, 0, len(codes))
	for _, code := range codes {
		if code != target {
			filtered = append(filtered, code)
		}
	}
	if len(filtered) == 0 {
		return nil
	}
	return filtered
}

// ValidateUsername checks username format rules.
func ValidateUsername(u string) error {
	return validateNonEmptyBoundedName(u, "username", errInvalidUsername)
}

// ValidateKidName checks rules for child account names.
func ValidateKidName(name string) error {
	return validateNonEmptyBoundedName(name, "name", ErrInvalidKid)
}

// validateNonEmptyBoundedName checks length, whitespace, and control-character rules for a named field.
func validateNonEmptyBoundedName(value, field string, sentinel error) error {
	if value == "" {
		return fmt.Errorf("%w: the %s must not be empty", sentinel, field)
	}
	if len(value) > 128 {
		return fmt.Errorf("%w: the %s exceeds 128 bytes", sentinel, field)
	}
	if strings.TrimSpace(value) != value {
		return fmt.Errorf("%w: the %s contains leading or trailing spaces", sentinel, field)
	}
	if hasControlOrNul(value) {
		return fmt.Errorf("%w: the %s contains control characters", sentinel, field)
	}
	return nil
}

// ValidateKid checks child account properties.
func ValidateKid(k Kid) error {
	if err := ValidateKidName(k.Name); err != nil {
		return err
	}
	if k.Allowance < 0 {
		return fmt.Errorf("%w: the allowance must not be negative", ErrInvalidKid)
	}
	if err := ValidateBirthday(k.BirthdayMonth, k.BirthdayDay); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidKid, err)
	}
	return nil
}

// ValidateBirthday checks birthday month and day values.
// Both values at zero denote an unset birthday.
func ValidateBirthday(month, day int) error {
	if month == 0 && day == 0 {
		return nil
	}
	if month == 0 || day == 0 {
		return fmt.Errorf("%w: the month and day must both be non-zero", errInvalidBirthday)
	}
	if month < 1 || month > 12 {
		return fmt.Errorf("%w: the month must be between 1 and 12", errInvalidBirthday)
	}
	if day < 1 {
		return fmt.Errorf("%w: the day must be at least 1", errInvalidBirthday)
	}

	var maxDays int
	switch month {
	case 1, 3, 5, 7, 8, 10, 12:
		maxDays = 31
	case 4, 6, 9, 11:
		maxDays = 30
	case 2:
		maxDays = 29
	}

	if day > maxDays {
		return fmt.Errorf("%w: the day exceeds the maximum days for the month", errInvalidBirthday)
	}
	return nil
}

// ValidateSettings checks system configuration properties.
func ValidateSettings(s Settings) error {
	if err := validateSettingString(s.PageTitle, "page title"); err != nil {
		return err
	}
	if err := validateSettingString(s.Currency, "currency"); err != nil {
		return err
	}
	if s.SourceCurrencies != "" {
		if s.SourceCurrencies != strings.TrimSpace(s.SourceCurrencies) {
			return fmt.Errorf("%w: the source currencies value contains leading or trailing spaces", errInvalidSettings)
		}
		if _, err := ParseSourceCurrencies(s.SourceCurrencies); err != nil {
			return err
		}
		if err := ValidateCurrencyCode(s.Currency); err != nil {
			return fmt.Errorf("%w: the stored currency must use 3 uppercase letters when source currencies exist", errInvalidSettings)
		}
	}
	if err := validateSettingString(s.AllowanceAuthor, "allowance author"); err != nil {
		return err
	}
	if err := validateSettingString(s.Timezone, "timezone"); err != nil {
		return err
	}
	if _, err := time.LoadLocation(s.Timezone); err != nil {
		return fmt.Errorf("%w: the timezone is unknown", errInvalidSettings)
	}
	if s.DefaultNoteCount < 1 {
		return fmt.Errorf("%w: the default note count must be positive", errInvalidSettings)
	}
	if s.MaxNoteCount < s.DefaultNoteCount {
		return fmt.Errorf("%w: the maximum note count must be at least the default note count", errInvalidSettings)
	}
	if s.MaxNoteCount > 10000 {
		return fmt.Errorf("%w: the maximum note count exceeds 10000", errInvalidSettings)
	}
	if s.BirthdayAllowanceIncrement < 0 {
		return fmt.Errorf("%w: the birthday allowance increment must not be negative", errInvalidSettings)
	}
	return nil
}

// validateSettingString checks non-empty, whitespace, and control-character rules for a string setting.
func validateSettingString(value, field string) error {
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("%w: the %s must not be empty", errInvalidSettings, field)
	}
	if value != strings.TrimSpace(value) {
		return fmt.Errorf("%w: the %s contains leading or trailing spaces", errInvalidSettings, field)
	}
	if hasControlOrNul(value) {
		return fmt.Errorf("%w: the %s contains control characters", errInvalidSettings, field)
	}
	return nil
}

// ValidateNoteCount checks and bounds the requested note count.
func ValidateNoteCount(n int, max int) (int, error) {
	if n < 1 {
		return 0, fmt.Errorf("%w: the note count must be at least 1", errInvalidNoteCount)
	}
	if n > max {
		return 0, fmt.Errorf("%w: the note count exceeds the maximum limit", errInvalidNoteCount)
	}
	return n, nil
}

func hasControlOrNul(s string) bool {
	for _, r := range s {
		if r == 0 || unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// StartOfDay returns the earliest instant on the given calendar date in loc.
// When midnight does not exist during a DST transition, StartOfDay advances in 15-minute steps.
func StartOfDay(year int, month time.Month, day int, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	t := time.Date(year, month, day, 0, 0, 0, 0, loc)
	if t.Year() == year && t.Month() == month && t.Day() == day {
		return t
	}
	for i := 0; i < 96; i++ {
		t = t.Add(15 * time.Minute)
		if t.Year() == year && t.Month() == month && t.Day() == day {
			return t
		}
	}
	return time.Date(year, month, day, 0, 0, 0, 0, loc)
}

// ParseCalendarDate parses a YYYY-MM-DD date string and returns the start of that day in loc.
func ParseCalendarDate(value string, loc *time.Location) (time.Time, error) {
	parsed, err := time.ParseInLocation("2006-01-02", value, time.UTC)
	if err != nil {
		return time.Time{}, err
	}
	return StartOfDay(parsed.Year(), parsed.Month(), parsed.Day(), loc), nil
}
