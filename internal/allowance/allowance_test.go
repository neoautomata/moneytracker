package allowance

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/neoautomata/moneytracker/internal/model"
	"github.com/neoautomata/moneytracker/internal/money"
)

func TestAddMonthClamped(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name   string
		start  time.Time
		months int
		want   time.Time
	}{
		{
			name:   "standard mid-month",
			start:  time.Date(2026, time.March, 15, 0, 0, 0, 0, loc),
			months: 1,
			want:   time.Date(2026, time.April, 15, 0, 0, 0, 0, loc),
		},
		{
			name:   "jan 31 to non-leap feb",
			start:  time.Date(2025, time.January, 31, 0, 0, 0, 0, loc),
			months: 1,
			want:   time.Date(2025, time.February, 28, 0, 0, 0, 0, loc),
		},
		{
			name:   "jan 31 to leap feb",
			start:  time.Date(2024, time.January, 31, 0, 0, 0, 0, loc),
			months: 1,
			want:   time.Date(2024, time.February, 29, 0, 0, 0, 0, loc),
		},
		{
			name:   "march 31 to april 30",
			start:  time.Date(2026, time.March, 31, 0, 0, 0, 0, loc),
			months: 1,
			want:   time.Date(2026, time.April, 30, 0, 0, 0, 0, loc),
		},
		{
			name:   "across year boundary",
			start:  time.Date(2025, time.December, 10, 0, 0, 0, 0, loc),
			months: 2,
			want:   time.Date(2026, time.February, 10, 0, 0, 0, 0, loc),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := addMonthClamped(tc.start, tc.months, loc)
			if !got.Equal(tc.want) {
				t.Fatalf("addMonthClamped(%v, %d) = %v, want %v", tc.start, tc.months, got, tc.want)
			}
		})
	}
}

func TestEffectiveBirthdayDate(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name  string
		year  int
		month int
		day   int
		want  time.Time
	}{
		{
			name:  "leap year 2028 feb 29",
			year:  2028,
			month: 2,
			day:   29,
			want:  time.Date(2028, time.February, 29, 0, 0, 0, 0, loc),
		},
		{
			name:  "non-leap year 2026 feb 29 clamped to feb 28",
			year:  2026,
			month: 2,
			day:   29,
			want:  time.Date(2026, time.February, 28, 0, 0, 0, 0, loc),
		},
		{
			name:  "non-leap year 2027 feb 29 clamped to feb 28",
			year:  2027,
			month: 2,
			day:   29,
			want:  time.Date(2027, time.February, 28, 0, 0, 0, 0, loc),
		},
		{
			name:  "century leap year 2000 feb 29",
			year:  2000,
			month: 2,
			day:   29,
			want:  time.Date(2000, time.February, 29, 0, 0, 0, 0, loc),
		},
		{
			name:  "century non-leap year 1900 feb 29 clamped to feb 28",
			year:  1900,
			month: 2,
			day:   29,
			want:  time.Date(1900, time.February, 28, 0, 0, 0, 0, loc),
		},
		{
			name:  "standard date march 15",
			year:  2026,
			month: 3,
			day:   15,
			want:  time.Date(2026, time.March, 15, 0, 0, 0, 0, loc),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := effectiveBirthdayDate(tc.year, tc.month, tc.day, loc)
			if !got.Equal(tc.want) {
				t.Fatalf("effectiveBirthdayDate(%d, %d, %d) = %v, want %v", tc.year, tc.month, tc.day, got, tc.want)
			}
		})
	}
}

func TestInitialLastBirthdayYear(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name  string
		today time.Time
		month int
		day   int
		want  int
	}{
		{
			name:  "unset birthday zero",
			today: time.Date(2026, time.May, 15, 0, 0, 0, 0, loc),
			month: 0,
			day:   0,
			want:  0,
		},
		{
			name:  "unset birthday negative",
			today: time.Date(2026, time.May, 15, 0, 0, 0, 0, loc),
			month: -1,
			day:   10,
			want:  0,
		},
		{
			name:  "birthday earlier this year",
			today: time.Date(2026, time.May, 15, 14, 0, 0, 0, loc),
			month: 3,
			day:   10,
			want:  2026,
		},
		{
			name:  "birthday today exactly",
			today: time.Date(2026, time.May, 15, 10, 30, 0, 0, loc),
			month: 5,
			day:   15,
			want:  2026,
		},
		{
			name:  "birthday later this year",
			today: time.Date(2026, time.May, 15, 0, 0, 0, 0, loc),
			month: 7,
			day:   20,
			want:  2025,
		},
		{
			name:  "leap birthday in non-leap year today feb 28",
			today: time.Date(2026, time.February, 28, 12, 0, 0, 0, loc),
			month: 2,
			day:   29,
			want:  2026,
		},
		{
			name:  "leap birthday in non-leap year today feb 27",
			today: time.Date(2026, time.February, 27, 23, 59, 0, 0, loc),
			month: 2,
			day:   29,
			want:  2025,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := InitialLastBirthdayYear(tc.today, tc.month, tc.day, loc)
			if got != tc.want {
				t.Fatalf("InitialLastBirthdayYear(%v, %d, %d) = %d, want %d", tc.today, tc.month, tc.day, got, tc.want)
			}
		})
	}
}

func TestHasDueUpdates(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, time.March, 15, 12, 0, 0, 0, loc)

	if HasDueUpdates(nil, now, loc) {
		t.Fatal("HasDueUpdates(nil) want false, got true")
	}
	if HasDueUpdates([]*model.Kid{}, now, loc) {
		t.Fatal("HasDueUpdates([]) want false, got true")
	}

	kidUpToDate := &model.Kid{
		ID:            1,
		Name:          "Alice",
		LastAllowance: time.Date(2026, time.March, 1, 0, 0, 0, 0, loc),
	}
	if HasDueUpdates([]*model.Kid{kidUpToDate}, now, loc) {
		t.Fatal("HasDueUpdates up-to-date kid want false, got true")
	}

	kidDueAllowance := &model.Kid{
		ID:            2,
		Name:          "Bob",
		LastAllowance: time.Date(2026, time.February, 1, 0, 0, 0, 0, loc),
	}
	if !HasDueUpdates([]*model.Kid{kidDueAllowance}, now, loc) {
		t.Fatal("HasDueUpdates due allowance kid want true, got false")
	}

	kidDueBirthday := &model.Kid{
		ID:               3,
		Name:             "Charlie",
		LastAllowance:    time.Date(2026, time.March, 1, 0, 0, 0, 0, loc),
		BirthdayMonth:    3,
		BirthdayDay:      10,
		LastBirthdayYear: 2025,
	}
	if !HasDueUpdates([]*model.Kid{kidDueBirthday}, now, loc) {
		t.Fatal("HasDueUpdates due birthday kid want true, got false")
	}

	kidFutureBirthday := &model.Kid{
		ID:               4,
		Name:             "Diana",
		LastAllowance:    time.Date(2026, time.March, 1, 0, 0, 0, 0, loc),
		BirthdayMonth:    4,
		BirthdayDay:      1,
		LastBirthdayYear: 2025,
	}
	if HasDueUpdates([]*model.Kid{kidFutureBirthday}, now, loc) {
		t.Fatal("HasDueUpdates future birthday kid want false, got true")
	}
}

func TestProcessScheduledUpdates(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("empty kids no error", func(t *testing.T) {
		now := time.Date(2026, time.May, 1, 0, 0, 0, 0, loc)
		notes, updated, err := ProcessScheduledUpdates(nil, now, loc, 500, "system")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(notes) != 0 || len(updated) != 0 {
			t.Fatalf("expected 0 notes and 0 updated, got %d notes and %d updated", len(notes), len(updated))
		}
	})

	t.Run("negative birthday increment error", func(t *testing.T) {
		now := time.Date(2026, time.May, 1, 0, 0, 0, 0, loc)
		kid := &model.Kid{ID: 1, Name: "Alice"}
		_, _, err := ProcessScheduledUpdates([]*model.Kid{kid}, now, loc, -100, "system")
		if err == nil {
			t.Fatal("expected error for negative birthday allowance increment, got nil")
		}
	})

	t.Run("staggered kids and grouping", func(t *testing.T) {
		alice := &model.Kid{
			ID:            1,
			Name:          "Alice",
			Balance:       1000,
			Allowance:     500,
			LastAllowance: time.Date(2026, time.January, 1, 0, 0, 0, 0, loc),
		}
		bob := &model.Kid{
			ID:            2,
			Name:          "Bob",
			Balance:       2000,
			Allowance:     700,
			LastAllowance: time.Date(2026, time.February, 1, 0, 0, 0, 0, loc),
		}
		charlie := &model.Kid{
			ID:            3,
			Name:          "Charlie",
			Balance:       50,
			Allowance:     0,
			LastAllowance: time.Date(2026, time.January, 1, 0, 0, 0, 0, loc),
		}

		now := time.Date(2026, time.March, 15, 0, 0, 0, 0, loc)
		kids := []*model.Kid{alice, bob, charlie}

		notes, updated, err := ProcessScheduledUpdates(kids, now, loc, 0, "cron")
		if err != nil {
			t.Fatalf("ProcessScheduledUpdates error: %v", err)
		}
		if len(updated) != 3 {
			t.Fatalf("expected 3 updated kids, got %d", len(updated))
		}

		if len(notes) != 2 {
			t.Fatalf("expected 2 notes, got %d", len(notes))
		}

		if notes[0].Value != "February monthly allowance" {
			t.Errorf("note[0].Value = %q, want February monthly allowance", notes[0].Value)
		}
		if notes[1].Value != "March monthly allowance" {
			t.Errorf("note[1].Value = %q, want March monthly allowance", notes[1].Value)
		}

		if alice.Balance != 2000 {
			t.Errorf("alice final balance = %d, want 2000", alice.Balance)
		}
		if bob.Balance != 2700 {
			t.Errorf("bob final balance = %d, want 2700", bob.Balance)
		}
	})

	t.Run("same-day birthday and monthly allowance rule", func(t *testing.T) {
		// Alice has a birthday on March 1 and a monthly allowance due on March 1.
		// The birthday allowance increment applies first so the March allowance uses the increased amount.
		alice := &model.Kid{
			ID:               1,
			Name:             "Alice",
			Balance:          1000,
			Allowance:        500,
			LastAllowance:    time.Date(2026, time.February, 1, 0, 0, 0, 0, loc),
			BirthdayMonth:    3,
			BirthdayDay:      1,
			LastBirthdayYear: 2025,
		}

		now := time.Date(2026, time.March, 15, 0, 0, 0, 0, loc)
		notes, _, err := ProcessScheduledUpdates([]*model.Kid{alice}, now, loc, 200, "system")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if len(notes) != 2 {
			t.Fatalf("expected 2 notes, got %d", len(notes))
		}

		// Note 0 records the birthday allowance increase.
		if notes[0].Value != "Birthday allowance increase for Alice: 5.00 to 7.00" {
			t.Errorf("note[0].Value = %q", notes[0].Value)
		}
		if !notes[0].Created.Equal(time.Date(2026, time.March, 1, 0, 0, 0, 0, loc)) {
			t.Errorf("note[0].Created = %v", notes[0].Created)
		}

		// Note 1 records the March allowance at the new rate of 700.
		if notes[1].Value != "March monthly allowance" {
			t.Errorf("note[1].Value = %q", notes[1].Value)
		}
		if len(notes[1].Ledger) != 1 || notes[1].Ledger[0].Diff != 700 {
			t.Errorf("note[1].Ledger Diff = %v, want 700", notes[1].Ledger)
		}

		if alice.Allowance != 700 {
			t.Errorf("alice.Allowance = %d, want 700", alice.Allowance)
		}
		if alice.Balance != 1700 {
			t.Errorf("alice.Balance = %d, want 1700 (1000 + 700)", alice.Balance)
		}
		if alice.LastBirthdayYear != 2026 {
			t.Errorf("alice.LastBirthdayYear = %d, want 2026", alice.LastBirthdayYear)
		}
	})

	t.Run("feb 29 leap and non-leap years", func(t *testing.T) {
		// Non-leap year 2026: Feb 29 clamps to Feb 28.
		alice := &model.Kid{
			ID:               1,
			Name:             "Alice",
			Balance:          1000,
			Allowance:        500,
			LastAllowance:    time.Date(2026, time.February, 28, 0, 0, 0, 0, loc),
			BirthdayMonth:    2,
			BirthdayDay:      29,
			LastBirthdayYear: 2025,
		}

		now2026 := time.Date(2026, time.March, 1, 0, 0, 0, 0, loc)
		notes, _, err := ProcessScheduledUpdates([]*model.Kid{alice}, now2026, loc, 100, "system")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(notes) != 1 {
			t.Fatalf("expected 1 note, got %d", len(notes))
		}
		if !notes[0].Created.Equal(time.Date(2026, time.February, 28, 0, 0, 0, 0, loc)) {
			t.Errorf("note date = %v, want Feb 28 2026", notes[0].Created)
		}
		if alice.LastBirthdayYear != 2026 {
			t.Errorf("alice.LastBirthdayYear = %d, want 2026", alice.LastBirthdayYear)
		}

		// Leap year 2028: Feb 29 triggers on Feb 29.
		bob := &model.Kid{
			ID:               2,
			Name:             "Bob",
			Balance:          1000,
			Allowance:        500,
			LastAllowance:    time.Date(2028, time.February, 29, 0, 0, 0, 0, loc),
			BirthdayMonth:    2,
			BirthdayDay:      29,
			LastBirthdayYear: 2027,
		}
		now2028 := time.Date(2028, time.March, 1, 0, 0, 0, 0, loc)
		notes2028, _, err := ProcessScheduledUpdates([]*model.Kid{bob}, now2028, loc, 150, "system")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(notes2028) != 1 {
			t.Fatalf("expected 1 note, got %d", len(notes2028))
		}
		if !notes2028[0].Created.Equal(time.Date(2028, time.February, 29, 0, 0, 0, 0, loc)) {
			t.Errorf("note date = %v, want Feb 29 2028", notes2028[0].Created)
		}
	})

	t.Run("mid-month birthday during offline catch-up", func(t *testing.T) {
		// Alice starts on Jan 1, 2026 with an allowance of 10.00.
		// The birthday is Feb 15.
		// The server catches up on April 5, 2026.
		// The four expected events occur in order:
		// 1. Feb 1 monthly allowance (+10.00).
		// 2. Feb 15 birthday increase (10.00 -> 15.00).
		// 3. Mar 1 monthly allowance (+15.00).
		// 4. Apr 1 monthly allowance (+15.00).
		alice := &model.Kid{
			ID:               1,
			Name:             "Alice",
			Balance:          0,
			Allowance:        1000,
			LastAllowance:    time.Date(2026, time.January, 1, 0, 0, 0, 0, loc),
			BirthdayMonth:    2,
			BirthdayDay:      15,
			LastBirthdayYear: 2025,
		}

		now := time.Date(2026, time.April, 5, 0, 0, 0, 0, loc)
		notes, _, err := ProcessScheduledUpdates([]*model.Kid{alice}, now, loc, 500, "system")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if len(notes) != 4 {
			t.Fatalf("expected 4 notes, got %d", len(notes))
		}

		// Check event order and amounts.
		if notes[0].Value != "February monthly allowance" {
			t.Errorf("note 0 = %q", notes[0].Value)
		}
		if notes[0].Ledger[0].Diff != 1000 {
			t.Errorf("note 0 Diff = %d, want 1000", notes[0].Ledger[0].Diff)
		}

		if notes[1].Value != "Birthday allowance increase for Alice: 10.00 to 15.00" {
			t.Errorf("note 1 = %q", notes[1].Value)
		}

		if notes[2].Value != "March monthly allowance" {
			t.Errorf("note 2 = %q", notes[2].Value)
		}
		if notes[2].Ledger[0].Diff != 1500 {
			t.Errorf("note 2 Diff = %d, want 1500", notes[2].Ledger[0].Diff)
		}

		if notes[3].Value != "April monthly allowance" {
			t.Errorf("note 3 = %q", notes[3].Value)
		}
		if notes[3].Ledger[0].Diff != 1500 {
			t.Errorf("note 3 Diff = %d, want 1500", notes[3].Ledger[0].Diff)
		}

		if alice.Balance != 4000 {
			t.Errorf("alice.Balance = %d, want 4000 (1000 + 1500 + 1500)", alice.Balance)
		}
		if alice.Allowance != 1500 {
			t.Errorf("alice.Allowance = %d, want 1500", alice.Allowance)
		}
	})

	t.Run("multi-year catch-up", func(t *testing.T) {
		// The last birthday for Alice was in 2023. The birthday is May 10.
		// The current date is June 1, 2025.
		// Two birthdays trigger: 2024 and 2025.
		alice := &model.Kid{
			ID:               1,
			Name:             "Alice",
			Balance:          0,
			Allowance:        1000,
			LastAllowance:    time.Date(2025, time.June, 1, 0, 0, 0, 0, loc),
			BirthdayMonth:    5,
			BirthdayDay:      10,
			LastBirthdayYear: 2023,
		}

		now := time.Date(2025, time.June, 1, 0, 0, 0, 0, loc)
		notes, _, err := ProcessScheduledUpdates([]*model.Kid{alice}, now, loc, 200, "system")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if len(notes) != 2 {
			t.Fatalf("expected 2 notes, got %d", len(notes))
		}
		if notes[0].Value != "Birthday allowance increase for Alice: 10.00 to 12.00" {
			t.Errorf("note 0 = %q", notes[0].Value)
		}
		if notes[1].Value != "Birthday allowance increase for Alice: 12.00 to 14.00" {
			t.Errorf("note 1 = %q", notes[1].Value)
		}
		if alice.Allowance != 1400 {
			t.Errorf("alice.Allowance = %d, want 1400", alice.Allowance)
		}
		if alice.LastBirthdayYear != 2025 {
			t.Errorf("alice.LastBirthdayYear = %d, want 2025", alice.LastBirthdayYear)
		}
	})

	t.Run("zero birthday increment advances year without note", func(t *testing.T) {
		alice := &model.Kid{
			ID:               1,
			Name:             "Alice",
			Balance:          0,
			Allowance:        1000,
			LastAllowance:    time.Date(2026, time.June, 1, 0, 0, 0, 0, loc),
			BirthdayMonth:    5,
			BirthdayDay:      10,
			LastBirthdayYear: 2025,
		}

		now := time.Date(2026, time.June, 1, 0, 0, 0, 0, loc)
		notes, updated, err := ProcessScheduledUpdates([]*model.Kid{alice}, now, loc, 0, "system")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if len(notes) != 0 {
			t.Fatalf("expected 0 notes, got %d", len(notes))
		}
		if len(updated) != 1 {
			t.Fatalf("expected 1 updated kid, got %d", len(updated))
		}
		if alice.LastBirthdayYear != 2026 {
			t.Errorf("alice.LastBirthdayYear = %d, want 2026", alice.LastBirthdayYear)
		}
		if alice.Allowance != 1000 {
			t.Errorf("alice.Allowance = %d, want 1000", alice.Allowance)
		}
	})

	t.Run("unset birthday does not trigger birthday update", func(t *testing.T) {
		alice := &model.Kid{
			ID:               1,
			Name:             "Alice",
			Balance:          0,
			Allowance:        1000,
			LastAllowance:    time.Date(2026, time.January, 1, 0, 0, 0, 0, loc),
			BirthdayMonth:    0,
			BirthdayDay:      0,
			LastBirthdayYear: 0,
		}

		now := time.Date(2026, time.February, 15, 0, 0, 0, 0, loc)
		notes, _, err := ProcessScheduledUpdates([]*model.Kid{alice}, now, loc, 500, "system")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if len(notes) != 1 {
			t.Fatalf("expected 1 note, got %d", len(notes))
		}
		if notes[0].Value != "February monthly allowance" {
			t.Errorf("note = %q", notes[0].Value)
		}
		if alice.LastBirthdayYear != 0 {
			t.Errorf("alice.LastBirthdayYear = %d, want 0", alice.LastBirthdayYear)
		}
	})

	t.Run("zero LastBirthdayYear safety guard", func(t *testing.T) {
		// The child account has a birthday on March 10 with LastBirthdayYear at 0.
		// Today is March 15, 2026.
		// The guard initializes LastBirthdayYear to 2026 to prevent year loops.
		alice := &model.Kid{
			ID:               1,
			Name:             "Alice",
			Balance:          0,
			Allowance:        1000,
			LastAllowance:    time.Date(2026, time.March, 15, 0, 0, 0, 0, loc),
			BirthdayMonth:    3,
			BirthdayDay:      10,
			LastBirthdayYear: 0,
		}

		now := time.Date(2026, time.March, 15, 0, 0, 0, 0, loc)
		notes, updated, err := ProcessScheduledUpdates([]*model.Kid{alice}, now, loc, 500, "system")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if len(notes) != 0 {
			t.Fatalf("expected 0 notes, got %d", len(notes))
		}
		if len(updated) != 1 {
			t.Fatalf("expected 1 updated kid, got %d", len(updated))
		}
		if alice.LastBirthdayYear != 2026 {
			t.Errorf("alice.LastBirthdayYear = %d, want 2026", alice.LastBirthdayYear)
		}
	})

	t.Run("allowance addition overflow error", func(t *testing.T) {
		// A birthday allowance increment causes allowance overflow.
		alice := &model.Kid{
			ID:               1,
			Name:             "Alice",
			Balance:          0,
			Allowance:        math.MaxInt64 - 10,
			LastAllowance:    time.Date(2026, time.June, 1, 0, 0, 0, 0, loc),
			BirthdayMonth:    5,
			BirthdayDay:      10,
			LastBirthdayYear: 2025,
		}

		now := time.Date(2026, time.June, 1, 0, 0, 0, 0, loc)
		notes, updated, err := ProcessScheduledUpdates([]*model.Kid{alice}, now, loc, 20, "system")
		if err == nil {
			t.Fatal("expected overflow error, got nil")
		}
		if !errors.Is(err, money.ErrAmountOverflow) {
			t.Errorf("expected ErrAmountOverflow, got %v", err)
		}
		if len(notes) != 0 || len(updated) != 0 {
			t.Errorf("expected 0 notes and 0 updated on error, got %d notes and %d updated", len(notes), len(updated))
		}
		if alice.Allowance != math.MaxInt64-10 || alice.LastBirthdayYear != 2025 {
			t.Errorf("overflowing kid was mutated: %+v", alice)
		}
	})

	t.Run("balance addition overflow error", func(t *testing.T) {
		k := &model.Kid{
			ID:            1,
			Name:          "Alice",
			Balance:       math.MaxInt64 - 10,
			Allowance:     20,
			LastAllowance: time.Date(2026, time.January, 1, 0, 0, 0, 0, loc),
		}
		now := time.Date(2026, time.February, 15, 0, 0, 0, 0, loc)
		notes, updated, err := ProcessScheduledUpdates([]*model.Kid{k}, now, loc, 0, "system")
		if err == nil {
			t.Fatal("expected overflow error, got nil")
		}
		if !errors.Is(err, money.ErrAmountOverflow) {
			t.Errorf("expected ErrAmountOverflow, got %v", err)
		}
		if len(notes) != 0 || len(updated) != 0 {
			t.Errorf("expected 0 notes and 0 updated, got %d and %d", len(notes), len(updated))
		}
		if k.Balance != math.MaxInt64-10 {
			t.Errorf("overflowing kid balance mutated: %d", k.Balance)
		}
	})
}

func TestDSTSpringForwardPaydayPreservation(t *testing.T) {
	havana, err := time.LoadLocation("America/Havana")
	if err != nil {
		t.Fatalf("LoadLocation America/Havana failed: %v", err)
	}

	tests := []struct {
		name          string
		now           time.Time
		birthdayMonth int
		birthdayDay   int
		lastBdayYear  int
		bdayIncrement int64
		wantDue       bool
		wantBalance   int64
		wantAllowance int64
		wantLastDay   int
		wantLastMonth time.Month
		wantNotes     int
	}{
		{
			name:          "March 7 23:00 does not fire March 8 payday early",
			now:           time.Date(2026, time.March, 7, 23, 0, 0, 0, havana),
			wantDue:       false,
			wantBalance:   1000,
			wantAllowance: 500,
			wantLastDay:   8,
			wantLastMonth: time.February,
			wantNotes:     0,
		},
		{
			name:          "March 8 01:00 fires March 8 payday and preserves day 8",
			now:           time.Date(2026, time.March, 8, 1, 0, 0, 0, havana),
			wantDue:       true,
			wantBalance:   1500,
			wantAllowance: 500,
			wantLastDay:   8,
			wantLastMonth: time.March,
			wantNotes:     1,
		},
		{
			name:          "April 7 23:00 does not fire April 8 payday early",
			now:           time.Date(2026, time.April, 7, 23, 0, 0, 0, havana),
			wantDue:       true,
			wantBalance:   1500,
			wantAllowance: 500,
			wantLastDay:   8,
			wantLastMonth: time.March,
			wantNotes:     1,
		},
		{
			name:          "April 8 00:00 fires both March and April on day 8",
			now:           time.Date(2026, time.April, 8, 0, 0, 0, 0, havana),
			wantDue:       true,
			wantBalance:   2000,
			wantAllowance: 500,
			wantLastDay:   8,
			wantLastMonth: time.April,
			wantNotes:     2,
		},
		{
			name:          "March 7 23:00 does not fire March 8 birthday early",
			now:           time.Date(2026, time.March, 7, 23, 0, 0, 0, havana),
			birthdayMonth: 3,
			birthdayDay:   8,
			lastBdayYear:  2025,
			bdayIncrement: 200,
			wantDue:       false,
			wantBalance:   1000,
			wantAllowance: 500,
			wantLastDay:   8,
			wantLastMonth: time.February,
			wantNotes:     0,
		},
		{
			name:          "March 8 01:00 applies March 8 birthday before March 8 allowance",
			now:           time.Date(2026, time.March, 8, 1, 0, 0, 0, havana),
			birthdayMonth: 3,
			birthdayDay:   8,
			lastBdayYear:  2025,
			bdayIncrement: 200,
			wantDue:       true,
			wantBalance:   1700,
			wantAllowance: 700,
			wantLastDay:   8,
			wantLastMonth: time.March,
			wantNotes:     2,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			kid := &model.Kid{
				ID:               1,
				Name:             "Elena",
				Balance:          1000,
				Allowance:        500,
				LastAllowance:    model.StartOfDay(2026, time.February, 8, havana),
				BirthdayMonth:    tc.birthdayMonth,
				BirthdayDay:      tc.birthdayDay,
				LastBirthdayYear: tc.lastBdayYear,
			}

			gotDue := HasDueUpdates([]*model.Kid{kid}, tc.now, havana)
			if gotDue != tc.wantDue {
				t.Fatalf("HasDueUpdates = %v, want %v", gotDue, tc.wantDue)
			}

			notes, _, err := ProcessScheduledUpdates([]*model.Kid{kid}, tc.now, havana, tc.bdayIncrement, "system")
			if err != nil {
				t.Fatalf("ProcessScheduledUpdates unexpected error: %v", err)
			}
			if len(notes) != tc.wantNotes {
				t.Fatalf("got %d notes, want %d", len(notes), tc.wantNotes)
			}
			if kid.Balance != tc.wantBalance {
				t.Errorf("Balance = %d, want %d", kid.Balance, tc.wantBalance)
			}
			if kid.Allowance != tc.wantAllowance {
				t.Errorf("Allowance = %d, want %d", kid.Allowance, tc.wantAllowance)
			}
			if kid.LastAllowance.Month() != tc.wantLastMonth || kid.LastAllowance.Day() != tc.wantLastDay {
				t.Errorf("LastAllowance = %v, want %v day %d", kid.LastAllowance, tc.wantLastMonth, tc.wantLastDay)
			}
		})
	}
}

func TestNilLocationDefaultsToUTC(t *testing.T) {
	now := time.Date(2026, time.March, 15, 12, 0, 0, 0, time.UTC)

	if got := InitialLastBirthdayYear(now, 3, 10, nil); got != 2026 {
		t.Fatalf("InitialLastBirthdayYear with nil location = %d, want 2026", got)
	}

	kid := &model.Kid{
		ID:            1,
		Name:          "Alice",
		Balance:       1000,
		Allowance:     500,
		LastAllowance: time.Date(2026, time.February, 1, 0, 0, 0, 0, time.UTC),
	}

	if !HasDueUpdates([]*model.Kid{kid}, now, nil) {
		t.Fatal("HasDueUpdates with nil location returned false, want true")
	}

	notes, _, err := ProcessScheduledUpdates([]*model.Kid{kid}, now, nil, 0, "system")
	if err != nil {
		t.Fatalf("ProcessScheduledUpdates with nil location failed: %v", err)
	}
	if len(notes) != 1 || notes[0].Value != "March monthly allowance" {
		t.Fatalf("unexpected notes with nil location: %+v", notes)
	}
	if kid.Balance != 1500 {
		t.Errorf("Balance = %d, want 1500", kid.Balance)
	}
	if !kid.LastAllowance.Equal(time.Date(2026, time.March, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("LastAllowance = %v, want 2026-03-01 UTC", kid.LastAllowance)
	}
}

func TestMonthlyPaydayAnchorPreservation(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatal(err)
	}

	kid := &model.Kid{
		ID:            1,
		Name:          "Alice",
		Balance:       0,
		Allowance:     500,
		LastAllowance: time.Date(2025, time.January, 31, 0, 0, 0, 0, loc),
		AllowanceDay:  31,
	}

	now := time.Date(2025, time.June, 5, 0, 0, 0, 0, loc)
	notes, updated, err := ProcessScheduledUpdates([]*model.Kid{kid}, now, loc, 0, "system")
	if err != nil {
		t.Fatalf("ProcessScheduledUpdates error: %v", err)
	}
	if len(updated) != 1 {
		t.Fatalf("len(updated) = %d, want 1", len(updated))
	}

	wantDates := []time.Time{
		time.Date(2025, time.February, 28, 0, 0, 0, 0, loc),
		time.Date(2025, time.March, 31, 0, 0, 0, 0, loc),
		time.Date(2025, time.April, 30, 0, 0, 0, 0, loc),
		time.Date(2025, time.May, 31, 0, 0, 0, 0, loc),
	}
	if len(notes) != len(wantDates) {
		t.Fatalf("len(notes) = %d, want %d", len(notes), len(wantDates))
	}
	for i, wantDate := range wantDates {
		if !notes[i].Created.Equal(wantDate) {
			t.Errorf("notes[%d].Created = %v, want %v", i, notes[i].Created, wantDate)
		}
	}
	if !kid.LastAllowance.Equal(wantDates[len(wantDates)-1]) {
		t.Errorf("kid.LastAllowance = %v, want %v", kid.LastAllowance, wantDates[len(wantDates)-1])
	}
	if kid.AllowanceDay != 31 {
		t.Errorf("kid.AllowanceDay = %d, want 31", kid.AllowanceDay)
	}
	if kid.Balance != 2000 {
		t.Errorf("kid.Balance = %d, want 2000", kid.Balance)
	}

	// Verify step-by-step progression when AllowanceDay starts at 0 (backfilled from Jan 31).
	stepKid := &model.Kid{
		ID:            2,
		Name:          "Bob",
		Balance:       0,
		Allowance:     500,
		LastAllowance: time.Date(2025, time.January, 31, 0, 0, 0, 0, loc),
		AllowanceDay:  0,
	}
	for _, step := range []struct {
		now      time.Time
		wantDate time.Time
	}{
		{now: time.Date(2025, time.March, 1, 0, 0, 0, 0, loc), wantDate: time.Date(2025, time.February, 28, 0, 0, 0, 0, loc)},
		{now: time.Date(2025, time.April, 1, 0, 0, 0, 0, loc), wantDate: time.Date(2025, time.March, 31, 0, 0, 0, 0, loc)},
		{now: time.Date(2025, time.May, 1, 0, 0, 0, 0, loc), wantDate: time.Date(2025, time.April, 30, 0, 0, 0, 0, loc)},
		{now: time.Date(2025, time.June, 1, 0, 0, 0, 0, loc), wantDate: time.Date(2025, time.May, 31, 0, 0, 0, 0, loc)},
	} {
		stepNotes, _, err := ProcessScheduledUpdates([]*model.Kid{stepKid}, step.now, loc, 0, "system")
		if err != nil {
			t.Fatalf("step %v error: %v", step.now, err)
		}
		if len(stepNotes) != 1 || !stepNotes[0].Created.Equal(step.wantDate) {
			t.Fatalf("step %v notes = %+v, want single note on %v", step.now, stepNotes, step.wantDate)
		}
		if stepKid.AllowanceDay != 31 {
			t.Fatalf("step %v AllowanceDay = %d, want 31", step.now, stepKid.AllowanceDay)
		}
	}
}

func TestHasDueUpdatesEdgeCases(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.March, 15, 12, 0, 0, 0, loc)

	t.Run("zero LastBirthdayYear on exact birthday returns true", func(t *testing.T) {
		kid := &model.Kid{
			ID:               1,
			Name:             "Alice",
			LastAllowance:    time.Date(2026, time.March, 1, 0, 0, 0, 0, loc),
			BirthdayMonth:    3,
			BirthdayDay:      15,
			LastBirthdayYear: 0,
		}
		if !HasDueUpdates([]*model.Kid{kid}, now, loc) {
			t.Fatal("HasDueUpdates with LastBirthdayYear == 0 on exact birthday = false, want true")
		}
	})

	t.Run("zero LastAllowance returns false", func(t *testing.T) {
		kid := &model.Kid{
			ID:            1,
			Name:          "ZeroDate",
			LastAllowance: time.Time{},
		}
		if HasDueUpdates([]*model.Kid{kid}, now, loc) {
			t.Fatal("HasDueUpdates with zero LastAllowance = true, want false")
		}
	})

	t.Run("future LastAllowance returns false", func(t *testing.T) {
		kid := &model.Kid{
			ID:            1,
			Name:          "FutureKid",
			LastAllowance: time.Date(2027, time.January, 1, 0, 0, 0, 0, loc),
		}
		if HasDueUpdates([]*model.Kid{kid}, now, loc) {
			t.Fatal("HasDueUpdates with future LastAllowance = true, want false")
		}
	})
}

func TestProcessScheduledUpdatesGuardsAndIsolation(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.March, 15, 12, 0, 0, 0, loc)

	t.Run("zero LastAllowance returns error", func(t *testing.T) {
		kid := &model.Kid{ID: 1, Name: "ZeroDate", Allowance: 500}
		notes, updated, err := ProcessScheduledUpdates([]*model.Kid{kid}, now, loc, 0, "system")
		if !errors.Is(err, model.ErrInvalidKid) {
			t.Fatalf("error = %v, want ErrInvalidKid", err)
		}
		if len(notes) != 0 || len(updated) != 0 {
			t.Fatalf("expected 0 notes and 0 updated, got %d and %d", len(notes), len(updated))
		}
	})

	t.Run("historical catch-up exceeds schedule limit", func(t *testing.T) {
		kid := &model.Kid{
			ID:            7,
			Name:          "Ancient",
			Balance:       100,
			Allowance:     10,
			LastAllowance: time.Date(1900, time.January, 1, 0, 0, 0, 0, loc),
		}
		orig := *kid
		notes, updated, err := ProcessScheduledUpdates([]*model.Kid{kid}, now, loc, 0, "system")
		if !errors.Is(err, ErrScheduleLimitExceeded) {
			t.Fatalf("error = %v, want ErrScheduleLimitExceeded", err)
		}
		if len(notes) != 0 || len(updated) != 0 {
			t.Fatalf("expected 0 notes and 0 updated, got %d and %d", len(notes), len(updated))
		}
		if *kid != orig {
			t.Fatalf("kid mutated after limit error: got %+v, want %+v", *kid, orig)
		}
	})

	t.Run("future LastAllowance makes no changes", func(t *testing.T) {
		kid := &model.Kid{
			ID:            2,
			Name:          "Future",
			Balance:       1000,
			Allowance:     500,
			LastAllowance: time.Date(2027, time.January, 1, 0, 0, 0, 0, loc),
		}
		orig := *kid
		notes, updated, err := ProcessScheduledUpdates([]*model.Kid{kid}, now, loc, 0, "system")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(notes) != 0 || len(updated) != 0 {
			t.Fatalf("expected 0 notes and 0 updated, got %d and %d", len(notes), len(updated))
		}
		if *kid != orig {
			t.Fatalf("future kid mutated: got %+v, want %+v", *kid, orig)
		}
	})

	t.Run("negative kid allowance returns error and leaves kid untouched", func(t *testing.T) {
		kid := &model.Kid{
			ID:            3,
			Name:          "Negative",
			Balance:       1000,
			Allowance:     -500,
			LastAllowance: time.Date(2026, time.January, 1, 0, 0, 0, 0, loc),
		}
		orig := *kid
		notes, updated, err := ProcessScheduledUpdates([]*model.Kid{kid}, now, loc, 0, "system")
		if !errors.Is(err, model.ErrInvalidKid) {
			t.Fatalf("error = %v, want ErrInvalidKid", err)
		}
		if len(notes) != 0 || len(updated) != 0 {
			t.Fatalf("expected 0 notes and 0 updated, got %d and %d", len(notes), len(updated))
		}
		if *kid != orig {
			t.Fatalf("negative-allowance kid mutated: got %+v, want %+v", *kid, orig)
		}
	})

	t.Run("one kid overflowing does not mutate it or block another kid", func(t *testing.T) {
		overflowKid := &model.Kid{
			ID:            10,
			Name:          "OverflowKid",
			Balance:       math.MaxInt64 - 100,
			Allowance:     500,
			LastAllowance: time.Date(2026, time.January, 1, 0, 0, 0, 0, loc),
		}
		overflowOrig := *overflowKid

		healthyKid := &model.Kid{
			ID:            11,
			Name:          "HealthyKid",
			Balance:       1000,
			Allowance:     500,
			LastAllowance: time.Date(2026, time.January, 1, 0, 0, 0, 0, loc),
		}

		notes, updated, err := ProcessScheduledUpdates([]*model.Kid{overflowKid, healthyKid}, now, loc, 0, "system")
		if !errors.Is(err, money.ErrAmountOverflow) {
			t.Fatalf("error = %v, want ErrAmountOverflow", err)
		}
		if *overflowKid != overflowOrig {
			t.Fatalf("overflowKid mutated: got %+v, want %+v", *overflowKid, overflowOrig)
		}
		if len(updated) != 1 || updated[0].ID != healthyKid.ID {
			t.Fatalf("updated = %+v, want only healthyKid", updated)
		}
		if healthyKid.Balance != 2000 {
			t.Fatalf("healthyKid.Balance = %d, want 2000", healthyKid.Balance)
		}
		if len(notes) != 2 {
			t.Fatalf("len(notes) = %d, want 2", len(notes))
		}
		for _, n := range notes {
			if len(n.Ledger) != 1 || n.Ledger[0].KidID != healthyKid.ID {
				t.Fatalf("unexpected ledger entry in note %q: %+v", n.Value, n.Ledger)
			}
		}
	})
}
