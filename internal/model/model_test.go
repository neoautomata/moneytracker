package model

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestValidateUsername(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{name: "valid standard", input: "alice", wantErr: false},
		{name: "valid with email", input: "alice@example.com", wantErr: false},
		{name: "valid max length", input: strings.Repeat("a", 128), wantErr: false},
		{name: "empty", input: "", wantErr: true},
		{name: "leading space", input: " alice", wantErr: true},
		{name: "trailing space", input: "alice ", wantErr: true},
		{name: "internal tab", input: "ali\tce", wantErr: true},
		{name: "internal newline", input: "ali\nce", wantErr: true},
		{name: "contains nul byte", input: "ali\x00ce", wantErr: true},
		{name: "too long", input: strings.Repeat("a", 129), wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateUsername(tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ValidateUsername(%q) expected error, got nil", tc.input)
				}
				if !errors.Is(err, errInvalidUsername) {
					t.Fatalf("ValidateUsername(%q) error %v does not wrap errInvalidUsername", tc.input, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ValidateUsername(%q) unexpected error: %v", tc.input, err)
			}
		})
	}
}

func TestValidateKid(t *testing.T) {
	tests := []struct {
		name    string
		kid     Kid
		wantErr bool
	}{
		{name: "valid kid", kid: Kid{Name: "Bob", Allowance: 1000}, wantErr: false},
		{name: "zero allowance", kid: Kid{Name: "Bob", Allowance: 0}, wantErr: false},
		{name: "empty name", kid: Kid{Name: "", Allowance: 1000}, wantErr: true},
		{name: "spaces around name", kid: Kid{Name: " Bob ", Allowance: 1000}, wantErr: true},
		{name: "control character in name", kid: Kid{Name: "Bob\n", Allowance: 1000}, wantErr: true},
		{name: "name too long", kid: Kid{Name: strings.Repeat("k", 129), Allowance: 1000}, wantErr: true},
		{name: "negative allowance", kid: Kid{Name: "Bob", Allowance: -100}, wantErr: true},
		{name: "valid allowance day zero", kid: Kid{Name: "Bob", Allowance: 100, AllowanceDay: 0}, wantErr: false},
		{name: "valid allowance day 1", kid: Kid{Name: "Bob", Allowance: 100, AllowanceDay: 1}, wantErr: false},
		{name: "valid allowance day 31", kid: Kid{Name: "Bob", Allowance: 100, AllowanceDay: 31}, wantErr: false},
		{name: "negative allowance day", kid: Kid{Name: "Bob", Allowance: 100, AllowanceDay: -1}, wantErr: true},
		{name: "allowance day above 31", kid: Kid{Name: "Bob", Allowance: 100, AllowanceDay: 32}, wantErr: true},
		{name: "valid birthday unset", kid: Kid{Name: "Bob", Allowance: 100, BirthdayMonth: 0, BirthdayDay: 0}, wantErr: false},
		{name: "valid birthday set", kid: Kid{Name: "Bob", Allowance: 100, BirthdayMonth: 5, BirthdayDay: 20}, wantErr: false},
		{name: "invalid birthday month only", kid: Kid{Name: "Bob", Allowance: 100, BirthdayMonth: 5, BirthdayDay: 0}, wantErr: true},
		{name: "invalid birthday day out of range", kid: Kid{Name: "Bob", Allowance: 100, BirthdayMonth: 2, BirthdayDay: 30}, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateKid(tc.kid)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ValidateKid(%+v) expected error, got nil", tc.kid)
				}
				if !errors.Is(err, ErrInvalidKid) {
					t.Fatalf("ValidateKid(%+v) error %v does not wrap ErrInvalidKid", tc.kid, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ValidateKid(%+v) unexpected error: %v", tc.kid, err)
			}
		})
	}
}

func TestValidateSettings(t *testing.T) {
	valid := Settings{
		PageTitle:        "Money Tracker",
		Currency:         "CHF",
		Timezone:         "Europe/Zurich",
		DefaultNoteCount: 20,
		MaxNoteCount:     500,
		AllowanceAuthor:  "system",
	}

	tests := []struct {
		name    string
		modify  func(s *Settings)
		wantErr bool
	}{
		{name: "valid base", modify: func(s *Settings) {}, wantErr: false},
		{name: "empty title", modify: func(s *Settings) { s.PageTitle = "" }, wantErr: true},
		{name: "whitespace title", modify: func(s *Settings) { s.PageTitle = "   " }, wantErr: true},
		{name: "leading space title", modify: func(s *Settings) { s.PageTitle = " Money Tracker" }, wantErr: true},
		{name: "trailing space title", modify: func(s *Settings) { s.PageTitle = "Money Tracker " }, wantErr: true},
		{name: "title control char", modify: func(s *Settings) { s.PageTitle = "Title\x00" }, wantErr: true},
		{name: "title max length", modify: func(s *Settings) { s.PageTitle = strings.Repeat("t", 128) }, wantErr: false},
		{name: "title exceeds max length", modify: func(s *Settings) { s.PageTitle = strings.Repeat("t", 129) }, wantErr: true},
		{name: "empty currency", modify: func(s *Settings) { s.Currency = "" }, wantErr: true},
		{name: "whitespace currency", modify: func(s *Settings) { s.Currency = "   " }, wantErr: true},
		{name: "leading space currency", modify: func(s *Settings) { s.Currency = " CHF" }, wantErr: true},
		{name: "trailing space currency", modify: func(s *Settings) { s.Currency = "CHF " }, wantErr: true},
		{name: "currency control char", modify: func(s *Settings) { s.Currency = "CH\nF" }, wantErr: true},
		{name: "currency max length", modify: func(s *Settings) { s.Currency = strings.Repeat("C", 16) }, wantErr: false},
		{name: "currency exceeds max length", modify: func(s *Settings) { s.Currency = strings.Repeat("C", 17) }, wantErr: true},
		{name: "empty author", modify: func(s *Settings) { s.AllowanceAuthor = "" }, wantErr: true},
		{name: "whitespace author", modify: func(s *Settings) { s.AllowanceAuthor = "   " }, wantErr: true},
		{name: "leading space author", modify: func(s *Settings) { s.AllowanceAuthor = " system" }, wantErr: true},
		{name: "trailing space author", modify: func(s *Settings) { s.AllowanceAuthor = "system " }, wantErr: true},
		{name: "author control char", modify: func(s *Settings) { s.AllowanceAuthor = "sys\x01" }, wantErr: true},
		{name: "author max length", modify: func(s *Settings) { s.AllowanceAuthor = strings.Repeat("a", 128) }, wantErr: false},
		{name: "author exceeds max length", modify: func(s *Settings) { s.AllowanceAuthor = strings.Repeat("a", 129) }, wantErr: true},
		{name: "empty timezone", modify: func(s *Settings) { s.Timezone = "" }, wantErr: true},
		{name: "whitespace timezone", modify: func(s *Settings) { s.Timezone = "   " }, wantErr: true},
		{name: "padded timezone", modify: func(s *Settings) { s.Timezone = " Europe/Zurich " }, wantErr: true},
		{name: "timezone exceeds max length", modify: func(s *Settings) { s.Timezone = strings.Repeat("Z", 129) }, wantErr: true},
		{name: "invalid timezone", modify: func(s *Settings) { s.Timezone = "Invalid/Zone" }, wantErr: true},
		{name: "zero default count", modify: func(s *Settings) { s.DefaultNoteCount = 0 }, wantErr: true},
		{name: "max less than default", modify: func(s *Settings) { s.MaxNoteCount = 10; s.DefaultNoteCount = 20 }, wantErr: true},
		{name: "max exceeds 10000", modify: func(s *Settings) { s.MaxNoteCount = 10001 }, wantErr: true},
		{name: "negative birthday increment", modify: func(s *Settings) { s.BirthdayAllowanceIncrement = -1 }, wantErr: true},
		{name: "zero birthday increment", modify: func(s *Settings) { s.BirthdayAllowanceIncrement = 0 }, wantErr: false},
		{name: "positive birthday increment", modify: func(s *Settings) { s.BirthdayAllowanceIncrement = 500 }, wantErr: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := valid
			tc.modify(&s)
			err := ValidateSettings(s)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ValidateSettings(%+v) expected error, got nil", s)
				}
				if !errors.Is(err, errInvalidSettings) {
					t.Fatalf("ValidateSettings(%+v) error %v does not wrap errInvalidSettings", s, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ValidateSettings(%+v) unexpected error: %v", s, err)
			}
		})
	}
}

func TestValidateNoteCount(t *testing.T) {
	tests := []struct {
		name    string
		count   int
		max     int
		want    int
		wantErr bool
	}{
		{name: "valid normal", count: 20, max: 100, want: 20, wantErr: false},
		{name: "valid boundary lower", count: 1, max: 100, want: 1, wantErr: false},
		{name: "valid boundary upper", count: 100, max: 100, want: 100, wantErr: false},
		{name: "zero count", count: 0, max: 100, wantErr: true},
		{name: "negative count", count: -5, max: 100, wantErr: true},
		{name: "exceeds max", count: 101, max: 100, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ValidateNoteCount(tc.count, tc.max)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ValidateNoteCount(%d, %d) expected error, got nil", tc.count, tc.max)
				}
				if !errors.Is(err, errInvalidNoteCount) {
					t.Fatalf("ValidateNoteCount(%d, %d) error %v does not wrap errInvalidNoteCount", tc.count, tc.max, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ValidateNoteCount(%d, %d) unexpected error: %v", tc.count, tc.max, err)
			}
			if got != tc.want {
				t.Fatalf("ValidateNoteCount(%d, %d) = %d, want %d", tc.count, tc.max, got, tc.want)
			}
		})
	}
}

func TestValidateKidName(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{name: "valid name", input: "Bob", wantErr: false},
		{name: "valid full name", input: "Bob Smith", wantErr: false},
		{name: "valid max length", input: strings.Repeat("a", 128), wantErr: false},
		{name: "empty name", input: "", wantErr: true},
		{name: "leading space", input: " Bob", wantErr: true},
		{name: "trailing space", input: "Bob ", wantErr: true},
		{name: "control character", input: "Bob\n", wantErr: true},
		{name: "nul character", input: "Bob\x00", wantErr: true},
		{name: "too long", input: strings.Repeat("a", 129), wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateKidName(tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ValidateKidName(%q) expected error, got nil", tc.input)
				}
				if !errors.Is(err, ErrInvalidKid) {
					t.Fatalf("ValidateKidName(%q) error %v does not wrap ErrInvalidKid", tc.input, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ValidateKidName(%q) unexpected error: %v", tc.input, err)
			}
		})
	}
}

func TestValidateBirthday(t *testing.T) {
	tests := []struct {
		name    string
		month   int
		day     int
		wantErr bool
	}{
		{name: "both zero unset", month: 0, day: 0, wantErr: false},
		{name: "month only", month: 5, day: 0, wantErr: true},
		{name: "day only", month: 0, day: 15, wantErr: true},
		{name: "negative month", month: -1, day: 10, wantErr: true},
		{name: "month above 12", month: 13, day: 10, wantErr: true},
		{name: "day below 1", month: 3, day: 0, wantErr: true},
		{name: "day negative", month: 3, day: -5, wantErr: true},
		{name: "january 31", month: 1, day: 31, wantErr: false},
		{name: "january 32", month: 1, day: 32, wantErr: true},
		{name: "march 31", month: 3, day: 31, wantErr: false},
		{name: "may 31", month: 5, day: 31, wantErr: false},
		{name: "july 31", month: 7, day: 31, wantErr: false},
		{name: "august 31", month: 8, day: 31, wantErr: false},
		{name: "october 31", month: 10, day: 31, wantErr: false},
		{name: "december 31", month: 12, day: 31, wantErr: false},
		{name: "april 30", month: 4, day: 30, wantErr: false},
		{name: "april 31", month: 4, day: 31, wantErr: true},
		{name: "june 30", month: 6, day: 30, wantErr: false},
		{name: "june 31", month: 6, day: 31, wantErr: true},
		{name: "september 30", month: 9, day: 30, wantErr: false},
		{name: "september 31", month: 9, day: 31, wantErr: true},
		{name: "november 30", month: 11, day: 30, wantErr: false},
		{name: "november 31", month: 11, day: 31, wantErr: true},
		{name: "february 1", month: 2, day: 1, wantErr: false},
		{name: "february 28", month: 2, day: 28, wantErr: false},
		{name: "february 29", month: 2, day: 29, wantErr: false},
		{name: "february 30", month: 2, day: 30, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateBirthday(tc.month, tc.day)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ValidateBirthday(%d, %d) expected error, got nil", tc.month, tc.day)
				}
				if !errors.Is(err, errInvalidBirthday) {
					t.Fatalf("ValidateBirthday(%d, %d) error %v does not wrap errInvalidBirthday", tc.month, tc.day, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ValidateBirthday(%d, %d) unexpected error: %v", tc.month, tc.day, err)
			}
		})
	}
}

func TestModelErrors(t *testing.T) {
	if ErrAdminAlreadyExists == nil {
		t.Fatal("ErrAdminAlreadyExists is nil")
	}
	if ErrAdminAlreadyExists.Error() != "an administrator already exists" {
		t.Fatalf("unexpected error string: %s", ErrAdminAlreadyExists.Error())
	}
	if ErrInvalidKid.Error() != "the child account data is invalid" {
		t.Fatalf("unexpected error string: %s", ErrInvalidKid.Error())
	}
	if ErrDuplicateKidName.Error() != "the child account name already exists" {
		t.Fatalf("unexpected error string: %s", ErrDuplicateKidName.Error())
	}
}

func TestValidateSettingsEmptyTimezoneMessage(t *testing.T) {
	for _, tz := range []string{"", "   ", "\t\n"} {
		s := Settings{
			PageTitle:        "Money Tracker",
			Currency:         "CHF",
			Timezone:         tz,
			DefaultNoteCount: 20,
			MaxNoteCount:     500,
			AllowanceAuthor:  "system",
		}
		err := ValidateSettings(s)
		if !errors.Is(err, errInvalidSettings) {
			t.Fatalf("ValidateSettings(%q) error = %v, want errInvalidSettings", tz, err)
		}
		if !strings.Contains(err.Error(), "the timezone must not be empty") {
			t.Fatalf("ValidateSettings(%q) error = %q, want empty timezone message", tz, err.Error())
		}
	}
}

func TestStartOfDayDSTSpringForward(t *testing.T) {
	havana, err := time.LoadLocation("America/Havana")
	if err != nil {
		t.Fatalf("LoadLocation America/Havana failed: %v", err)
	}
	saoPaulo, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		t.Fatalf("LoadLocation America/Sao_Paulo failed: %v", err)
	}
	zurich, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatalf("LoadLocation Europe/Zurich failed: %v", err)
	}

	tests := []struct {
		name     string
		year     int
		month    time.Month
		day      int
		loc      *time.Location
		wantHour int
	}{
		{
			name:     "Havana midnight spring-forward preserves day 8",
			year:     2026,
			month:    time.March,
			day:      8,
			loc:      havana,
			wantHour: 1,
		},
		{
			name:     "Havana day before spring-forward starts at midnight",
			year:     2026,
			month:    time.March,
			day:      7,
			loc:      havana,
			wantHour: 0,
		},
		{
			name:     "Havana day after spring-forward starts at midnight",
			year:     2026,
			month:    time.March,
			day:      9,
			loc:      havana,
			wantHour: 0,
		},
		{
			name:     "Sao Paulo midnight spring-forward preserves day 4",
			year:     2018,
			month:    time.November,
			day:      4,
			loc:      saoPaulo,
			wantHour: 1,
		},
		{
			name:     "Zurich 2am spring-forward starts at midnight",
			year:     2026,
			month:    time.March,
			day:      29,
			loc:      zurich,
			wantHour: 0,
		},
		{
			name:     "nil location defaults to UTC midnight",
			year:     2026,
			month:    time.March,
			day:      8,
			loc:      nil,
			wantHour: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := StartOfDay(tc.year, tc.month, tc.day, tc.loc)
			if got.Year() != tc.year || got.Month() != tc.month || got.Day() != tc.day {
				t.Fatalf("StartOfDay(%d-%02d-%02d) = %v, want same calendar date", tc.year, tc.month, tc.day, got)
			}
			if got.Hour() != tc.wantHour || got.Minute() != 0 || got.Second() != 0 {
				t.Fatalf("StartOfDay(%d-%02d-%02d) = %v, want hour %d", tc.year, tc.month, tc.day, got, tc.wantHour)
			}
		})
	}
}

func TestParseCalendarDateDSTSpringForward(t *testing.T) {
	havana, err := time.LoadLocation("America/Havana")
	if err != nil {
		t.Fatalf("LoadLocation America/Havana failed: %v", err)
	}
	saoPaulo, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		t.Fatalf("LoadLocation America/Sao_Paulo failed: %v", err)
	}

	tests := []struct {
		name     string
		value    string
		loc      *time.Location
		wantDate string
		wantHour int
		wantErr  bool
	}{
		{
			name:     "Havana spring-forward date preserves 2026-03-08",
			value:    "2026-03-08",
			loc:      havana,
			wantDate: "2026-03-08",
			wantHour: 1,
		},
		{
			name:     "Havana day before spring-forward",
			value:    "2026-03-07",
			loc:      havana,
			wantDate: "2026-03-07",
			wantHour: 0,
		},
		{
			name:     "Sao Paulo spring-forward date preserves 2018-11-04",
			value:    "2018-11-04",
			loc:      saoPaulo,
			wantDate: "2018-11-04",
			wantHour: 1,
		},
		{
			name:     "UTC calendar date",
			value:    "2026-03-08",
			loc:      time.UTC,
			wantDate: "2026-03-08",
			wantHour: 0,
		},
		{
			name:    "empty string fails",
			value:   "",
			loc:     havana,
			wantErr: true,
		},
		{
			name:    "slash format fails",
			value:   "08/03/2026",
			loc:     havana,
			wantErr: true,
		},
		{
			name:    "nonexistent calendar date fails",
			value:   "2026-02-30",
			loc:     havana,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseCalendarDate(tc.value, tc.loc)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParseCalendarDate(%q) expected error, got %v", tc.value, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseCalendarDate(%q) unexpected error: %v", tc.value, err)
			}
			if got.Format("2006-01-02") != tc.wantDate {
				t.Fatalf("ParseCalendarDate(%q) = %s, want %s", tc.value, got.Format("2006-01-02"), tc.wantDate)
			}
			if got.Hour() != tc.wantHour {
				t.Fatalf("ParseCalendarDate(%q) hour = %d, want %d", tc.value, got.Hour(), tc.wantHour)
			}
		})
	}
}

func TestSourceCurrenciesParsingAndValidation(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "empty disables conversion", raw: "", want: ""},
		{name: "single uppercase", raw: "USD", want: "USD"},
		{name: "single lowercase normalized", raw: "usd", want: "USD"},
		{name: "multiple with spaces", raw: " usd , eur , GBP ", want: "USD,EUR,GBP"},
		{name: "blank spaces rejected", raw: "   ", wantErr: true},
		{name: "trailing comma rejected", raw: "USD,", wantErr: true},
		{name: "empty middle item rejected", raw: "USD,,EUR", wantErr: true},
		{name: "too short rejected", raw: "US", wantErr: true},
		{name: "too long rejected", raw: "USDD", wantErr: true},
		{name: "digit rejected", raw: "US1", wantErr: true},
		{name: "duplicate rejected", raw: "USD,eur,usd", wantErr: true},
		{name: "control char rejected", raw: "USD\n", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NormalizeSourceCurrencies(tc.raw)
			if tc.wantErr {
				if !errors.Is(err, errInvalidSettings) {
					t.Fatalf("NormalizeSourceCurrencies(%q) err = %v, want errInvalidSettings", tc.raw, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("NormalizeSourceCurrencies(%q) unexpected error: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("NormalizeSourceCurrencies(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestSettingsEffectiveSourceCurrenciesAndValidation(t *testing.T) {
	base := Settings{
		PageTitle:        "Money Tracker",
		Currency:         "CHF",
		SourceCurrencies: "USD,EUR,CHF",
		Timezone:         "Europe/Zurich",
		DefaultNoteCount: 20,
		MaxNoteCount:     500,
		AllowanceAuthor:  "system",
	}

	if err := ValidateSettings(base); err != nil {
		t.Fatalf("ValidateSettings unexpected error: %v", err)
	}

	got := base.EffectiveSourceCurrencies()
	if len(got) != 2 || got[0] != "USD" || got[1] != "EUR" {
		t.Fatalf("EffectiveSourceCurrencies = %v, want [USD EUR]", got)
	}

	onlySame := base
	onlySame.Currency = "USD"
	onlySame.SourceCurrencies = "USD"
	if eff := onlySame.EffectiveSourceCurrencies(); eff != nil {
		t.Fatalf("EffectiveSourceCurrencies when source equals target = %v, want nil", eff)
	}

	nonISOTarget := base
	nonISOTarget.Currency = "Fr."
	nonISOTarget.SourceCurrencies = "USD"
	if err := ValidateSettings(nonISOTarget); !errors.Is(err, errInvalidSettings) {
		t.Fatalf("ValidateSettings with non-ISO target and sources err = %v, want errInvalidSettings", err)
	}

	nonISOTargetNoSources := base
	nonISOTargetNoSources.Currency = "Fr."
	nonISOTargetNoSources.SourceCurrencies = ""
	if err := ValidateSettings(nonISOTargetNoSources); err != nil {
		t.Fatalf("ValidateSettings with non-ISO target and empty sources unexpected error: %v", err)
	}

	paddedSources := base
	paddedSources.SourceCurrencies = " USD "
	if err := ValidateSettings(paddedSources); !errors.Is(err, errInvalidSettings) {
		t.Fatalf("ValidateSettings with padded source currencies err = %v, want errInvalidSettings", err)
	}
}

func TestValidateLastAllowance(t *testing.T) {
	tests := []struct {
		name    string
		input   time.Time
		wantErr bool
	}{
		{name: "zero time", input: time.Time{}, wantErr: true},
		{name: "year 0001", input: time.Date(1, time.January, 2, 0, 0, 0, 0, time.UTC), wantErr: true},
		{name: "year 0026", input: time.Date(26, time.March, 1, 0, 0, 0, 0, time.UTC), wantErr: true},
		{name: "year 1969", input: time.Date(1969, time.December, 31, 0, 0, 0, 0, time.UTC), wantErr: true},
		{name: "year 1970 lower bound", input: time.Date(1970, time.January, 1, 0, 0, 0, 0, time.UTC), wantErr: false},
		{name: "year 2026 normal", input: time.Date(2026, time.March, 15, 0, 0, 0, 0, time.UTC), wantErr: false},
		{name: "year 9999 upper bound", input: time.Date(9999, time.December, 31, 0, 0, 0, 0, time.UTC), wantErr: false},
		{name: "year 10000 above upper bound", input: time.Date(10000, time.January, 1, 0, 0, 0, 0, time.UTC), wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateLastAllowance(tc.input)
			if tc.wantErr {
				if !errors.Is(err, ErrInvalidKid) {
					t.Fatalf("ValidateLastAllowance(%v) error = %v, want ErrInvalidKid", tc.input, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ValidateLastAllowance(%v) unexpected error: %v", tc.input, err)
			}
		})
	}
}

func TestParseSourceCurrenciesMaxBoundary(t *testing.T) {
	twentyCodes := []string{
		"AUD", "BRL", "CAD", "CHF", "CNY",
		"CZK", "DKK", "EUR", "GBP", "HKD",
		"HUF", "INR", "JPY", "KRW", "MXN",
		"NOK", "NZD", "PLN", "SEK", "USD",
	}
	if len(twentyCodes) != MaxSourceCurrencies {
		t.Fatalf("test fixture has %d codes, want %d", len(twentyCodes), MaxSourceCurrencies)
	}

	got, err := ParseSourceCurrencies(strings.Join(twentyCodes, ","))
	if err != nil {
		t.Fatalf("ParseSourceCurrencies with %d items failed: %v", MaxSourceCurrencies, err)
	}
	if len(got) != MaxSourceCurrencies {
		t.Fatalf("len(got) = %d, want %d", len(got), MaxSourceCurrencies)
	}

	twentyOneCodes := append(append([]string(nil), twentyCodes...), "ZAR")
	_, err = ParseSourceCurrencies(strings.Join(twentyOneCodes, ","))
	if !errors.Is(err, errInvalidSettings) {
		t.Fatalf("ParseSourceCurrencies with %d items err = %v, want errInvalidSettings", len(twentyOneCodes), err)
	}
}

func TestStartOfDayDSTFallBackAndPositiveSpringForward(t *testing.T) {
	t.Run("fall-back ambiguous midnights return earliest instant", func(t *testing.T) {
		tests := []struct {
			name   string
			tz     string
			year   int
			month  time.Month
			day    int
			wantTZ bool
		}{
			{name: "Asia/Amman 2021-10-29", tz: "Asia/Amman", year: 2021, month: time.October, day: 29},
			{name: "America/Havana 2025-11-02", tz: "America/Havana", year: 2025, month: time.November, day: 2},
			{name: "Atlantic/Azores 2025-10-26", tz: "Atlantic/Azores", year: 2025, month: time.October, day: 26},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				loc, err := time.LoadLocation(tc.tz)
				if err != nil {
					t.Fatalf("LoadLocation(%q) failed: %v", tc.tz, err)
				}

				got := StartOfDay(tc.year, tc.month, tc.day, loc)
				if got.Year() != tc.year || got.Month() != tc.month || got.Day() != tc.day {
					t.Fatalf("StartOfDay = %v, want %d-%02d-%02d", got, tc.year, tc.month, tc.day)
				}
				if got.Hour() != 0 || got.Minute() != 0 || got.Second() != 0 {
					t.Fatalf("StartOfDay = %v, want 00:00:00", got)
				}

				prev := got.Add(-time.Second)
				if prev.Year() == tc.year && prev.Month() == tc.month && prev.Day() == tc.day {
					t.Fatalf("StartOfDay = %v is not the earliest instant on date; %v is still on same date", got, prev)
				}

				later := got.Add(time.Hour)
				if later.Year() != tc.year || later.Month() != tc.month || later.Day() != tc.day || later.Hour() != 0 {
					t.Fatalf("expected ambiguous midnight 1h later, got %v", later)
				}
			})
		}
	})

	t.Run("positive-offset spring-forward and non-15-minute jumps", func(t *testing.T) {
		tests := []struct {
			name       string
			tz         string
			year       int
			month      time.Month
			day        int
			wantHour   int
			wantMinute int
			wantSecond int
		}{
			{
				name:       "Asia/Beirut midnight spring-forward",
				tz:         "Asia/Beirut",
				year:       2025,
				month:      time.March,
				day:        30,
				wantHour:   1,
				wantMinute: 0,
				wantSecond: 0,
			},
			{
				name:       "Africa/Cairo midnight spring-forward",
				tz:         "Africa/Cairo",
				year:       2025,
				month:      time.April,
				day:        25,
				wantHour:   1,
				wantMinute: 0,
				wantSecond: 0,
			},
			{
				name:       "Africa/Monrovia 1972 non-15-minute midnight jump",
				tz:         "Africa/Monrovia",
				year:       1972,
				month:      time.January,
				day:        7,
				wantHour:   0,
				wantMinute: 44,
				wantSecond: 30,
			},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				loc, err := time.LoadLocation(tc.tz)
				if err != nil {
					t.Fatalf("LoadLocation(%q) failed: %v", tc.tz, err)
				}

				got := StartOfDay(tc.year, tc.month, tc.day, loc)
				if got.Year() != tc.year || got.Month() != tc.month || got.Day() != tc.day {
					t.Fatalf("StartOfDay = %v, want %d-%02d-%02d", got, tc.year, tc.month, tc.day)
				}
				if got.Hour() != tc.wantHour || got.Minute() != tc.wantMinute || got.Second() != tc.wantSecond {
					t.Fatalf("StartOfDay = %v, want %02d:%02d:%02d", got, tc.wantHour, tc.wantMinute, tc.wantSecond)
				}

				prev := got.Add(-time.Second)
				if prev.Year() == tc.year && prev.Month() == tc.month && prev.Day() == tc.day {
					t.Fatalf("StartOfDay = %v is not the earliest instant on date; %v is still on same date", got, prev)
				}
			})
		}
	})
}
