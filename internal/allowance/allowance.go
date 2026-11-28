// Package allowance provides pure scheduling calculations for child allowances.
package allowance

import (
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/neoautomata/moneytracker/internal/model"
	"github.com/neoautomata/moneytracker/internal/money"
)

// ErrScheduleLimitExceeded indicates that a child account exceeds the maximum scheduled event count.
var ErrScheduleLimitExceeded = errors.New("the scheduled update count exceeds the safety limit")

// maxScheduledEventsPerKid caps catch-up iterations per child account at roughly 100 years.
const maxScheduledEventsPerKid = 1200

type birthdayNoteEvent struct {
	date  time.Time
	kidID int64
	note  model.Note
}

type allowanceLedgerEvent struct {
	date  time.Time
	entry model.LedgerEntry
}

// addMonthClamped adds a number of months to a date using the day of d as the anchor.
// It clamps the target day to the last day of the target month when the day exceeds the month length.
func addMonthClamped(d time.Time, months int, loc *time.Location) time.Time {
	return addMonthsAnchored(d, months, 0, loc)
}

// addMonthsAnchored adds a number of months to a date while preserving anchorDay.
// When anchorDay is 0 or negative, it uses the calendar day of d.
// It clamps anchorDay to the last day of the target month when anchorDay exceeds the month length.
func addMonthsAnchored(d time.Time, months int, anchorDay int, loc *time.Location) time.Time {
	d = d.In(loc)
	year, month, day := d.Date()
	if anchorDay <= 0 {
		anchorDay = day
	}

	totalMonths := year*12 + int(month-1) + months
	targetYear := totalMonths / 12
	targetMonth := totalMonths % 12
	if targetMonth < 0 {
		targetMonth += 12
		targetYear--
	}
	tMonth := time.Month(targetMonth + 1)

	// Day 0 of the next month is the last day of the target month.
	lastDayOfMonth := time.Date(targetYear, tMonth+1, 0, 0, 0, 0, 0, time.UTC).Day()
	targetDay := anchorDay
	if targetDay > lastDayOfMonth {
		targetDay = lastDayOfMonth
	}

	return model.StartOfDay(targetYear, tMonth, targetDay, loc)
}

// effectiveBirthdayDate calculates the calendar date of a birthday in a given year.
// February 29 clamps to February 28 in non-leap years.
func effectiveBirthdayDate(year, month, day int, loc *time.Location) time.Time {
	if month == 2 && day == 29 {
		if !isLeapYear(year) {
			day = 28
		}
	}
	return model.StartOfDay(year, time.Month(month), day, loc)
}

// InitialLastBirthdayYear calculates the baseline birthday year for a child account.
// It returns 0 when the birthday is unset.
// It returns todayYear when the birthday in todayYear is on or before today.
// Otherwise it returns todayYear minus one.
func InitialLastBirthdayYear(today time.Time, month, day int, loc *time.Location) int {
	if month <= 0 || day <= 0 {
		return 0
	}
	if loc == nil {
		loc = time.UTC
	}
	todayLoc := today.In(loc)
	todayYear, todayMonth, todayDay := todayLoc.Date()
	todayMidnight := model.StartOfDay(todayYear, todayMonth, todayDay, loc)
	effectiveThisYear := effectiveBirthdayDate(todayYear, month, day, loc)
	if !effectiveThisYear.After(todayMidnight) {
		return todayYear
	}
	return todayYear - 1
}

// HasDueUpdates checks whether any child account has an allowance or birthday update due.
func HasDueUpdates(kids []*model.Kid, now time.Time, loc *time.Location) bool {
	if len(kids) == 0 {
		return false
	}
	if loc == nil {
		loc = time.UTC
	}
	nowLoc := now.In(loc)
	todayMidnight := model.StartOfDay(nowLoc.Year(), nowLoc.Month(), nowLoc.Day(), loc)

	for _, k := range kids {
		if k == nil || k.LastAllowance.IsZero() {
			continue
		}

		anchorDay := k.AllowanceDay
		if anchorDay <= 0 {
			anchorDay = k.LastAllowance.In(loc).Day()
		}
		nextAllow := addMonthsAnchored(k.LastAllowance, 1, anchorDay, loc)
		if !nextAllow.After(nowLoc) {
			return true
		}

		if k.BirthdayMonth > 0 && k.BirthdayDay > 0 {
			if k.LastBirthdayYear <= 0 {
				return true
			}
			nextBday := effectiveBirthdayDate(k.LastBirthdayYear+1, k.BirthdayMonth, k.BirthdayDay, loc)
			if !nextBday.After(todayMidnight) {
				return true
			}
		}
	}
	return false
}

// ProcessScheduledUpdates advances child accounts and builds audit notes.
// It processes each child account on a local copy so one account error does not block others.
// It returns generated notes, modified child accounts, and any joined account errors.
func ProcessScheduledUpdates(kids []*model.Kid, now time.Time, loc *time.Location, birthdayIncrement int64, allowanceAuthor string) ([]model.Note, []*model.Kid, error) {
	if len(kids) == 0 {
		return nil, nil, nil
	}
	if birthdayIncrement < 0 {
		return nil, nil, errors.New("the birthday allowance increment must not be negative")
	}
	if loc == nil {
		loc = time.UTC
	}

	nowLoc := now.In(loc)
	todayMidnight := model.StartOfDay(nowLoc.Year(), nowLoc.Month(), nowLoc.Day(), loc)

	type dayBucket struct {
		date    time.Time
		bdays   []birthdayNoteEvent
		entries []model.LedgerEntry
	}
	buckets := make(map[int64]*dayBucket)
	getBucket := func(d time.Time) *dayBucket {
		key := d.UnixNano()
		b, ok := buckets[key]
		if !ok {
			b = &dayBucket{date: d}
			buckets[key] = b
		}
		return b
	}

	var updated []*model.Kid
	var errs []error

	for _, k := range kids {
		if k == nil {
			continue
		}
		candidate, changed, bdayEvents, allowEvents, err := processKidSchedule(*k, nowLoc, todayMidnight, loc, birthdayIncrement, allowanceAuthor)
		if err != nil {
			errs = append(errs, fmt.Errorf("child account %q (id %d): %w", k.Name, k.ID, err))
			continue
		}
		if !changed {
			continue
		}
		*k = candidate
		updated = append(updated, k)
		for _, ev := range bdayEvents {
			b := getBucket(ev.date)
			b.bdays = append(b.bdays, ev)
		}
		for _, ev := range allowEvents {
			b := getBucket(ev.date)
			b.entries = append(b.entries, ev.entry)
		}
	}

	keys := make([]int64, 0, len(buckets))
	for key := range buckets {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		return keys[i] < keys[j]
	})

	var createdNotes []model.Note
	for _, key := range keys {
		b := buckets[key]
		if len(b.bdays) > 0 {
			sort.Slice(b.bdays, func(i, j int) bool {
				return b.bdays[i].kidID < b.bdays[j].kidID
			})
			for _, ev := range b.bdays {
				createdNotes = append(createdNotes, ev.note)
			}
		}
		if len(b.entries) > 0 {
			sort.Slice(b.entries, func(i, j int) bool {
				return b.entries[i].KidID < b.entries[j].KidID
			})
			noteValue := b.date.In(loc).Format("January") + " monthly allowance"
			createdNotes = append(createdNotes, model.Note{
				Value:   noteValue,
				Ledger:  b.entries,
				Created: b.date,
				Author:  allowanceAuthor,
			})
		}
	}

	return createdNotes, updated, errors.Join(errs...)
}

func processKidSchedule(candidate model.Kid, nowLoc, todayMidnight time.Time, loc *time.Location, birthdayIncrement int64, allowanceAuthor string) (model.Kid, bool, []birthdayNoteEvent, []allowanceLedgerEvent, error) {
	if candidate.LastAllowance.IsZero() {
		return model.Kid{}, false, nil, nil, fmt.Errorf("%w: the child account requires a last allowance date", model.ErrInvalidKid)
	}
	if candidate.Allowance < 0 {
		return model.Kid{}, false, nil, nil, fmt.Errorf("%w: the allowance must not be negative", model.ErrInvalidKid)
	}
	if candidate.AllowanceDay < 0 || candidate.AllowanceDay > 31 {
		return model.Kid{}, false, nil, nil, fmt.Errorf("%w: the allowance day must be between 0 and 31", model.ErrInvalidKid)
	}

	anchorDay := candidate.AllowanceDay
	if anchorDay <= 0 {
		anchorDay = candidate.LastAllowance.In(loc).Day()
	}

	changed := false
	if candidate.BirthdayMonth > 0 && candidate.BirthdayDay > 0 && candidate.LastBirthdayYear <= 0 {
		candidate.LastBirthdayYear = InitialLastBirthdayYear(todayMidnight, candidate.BirthdayMonth, candidate.BirthdayDay, loc)
		changed = true
	}

	var bdayEvents []birthdayNoteEvent
	var allowEvents []allowanceLedgerEvent
	events := 0

	for {
		nextAllow := addMonthsAnchored(candidate.LastAllowance, 1, anchorDay, loc)
		allowDue := !nextAllow.After(nowLoc)

		var nextBday time.Time
		bdayDue := false
		if candidate.BirthdayMonth > 0 && candidate.BirthdayDay > 0 {
			nextBday = effectiveBirthdayDate(candidate.LastBirthdayYear+1, candidate.BirthdayMonth, candidate.BirthdayDay, loc)
			bdayDue = !nextBday.After(todayMidnight)
		}

		if !allowDue && !bdayDue {
			break
		}

		events++
		if events > maxScheduledEventsPerKid {
			return model.Kid{}, false, nil, nil, ErrScheduleLimitExceeded
		}

		// The same-day rule applies birthday allowance increments before monthly allowances.
		if bdayDue && (!allowDue || !nextBday.After(nextAllow)) {
			nextYear := candidate.LastBirthdayYear + 1
			if birthdayIncrement > 0 {
				newAllowance, err := money.AddChecked(candidate.Allowance, birthdayIncrement)
				if err != nil {
					return model.Kid{}, false, nil, nil, err
				}
				noteValue := fmt.Sprintf("Birthday allowance increase for %s: %s to %s", candidate.Name, money.FormatBalance(candidate.Allowance), money.FormatBalance(newAllowance))
				bdayEvents = append(bdayEvents, birthdayNoteEvent{
					date:  nextBday,
					kidID: candidate.ID,
					note: model.Note{
						Value:   noteValue,
						Created: nextBday,
						Author:  allowanceAuthor,
					},
				})
				candidate.Allowance = newAllowance
			}
			candidate.LastBirthdayYear = nextYear
			changed = true
			continue
		}

		if candidate.Allowance > 0 {
			newBalance, err := money.AddChecked(candidate.Balance, candidate.Allowance)
			if err != nil {
				return model.Kid{}, false, nil, nil, err
			}
			allowEvents = append(allowEvents, allowanceLedgerEvent{
				date: nextAllow,
				entry: model.LedgerEntry{
					KidID:   candidate.ID,
					KidName: candidate.Name,
					Start:   candidate.Balance,
					Diff:    candidate.Allowance,
					End:     newBalance,
				},
			})
			candidate.Balance = newBalance
		}
		candidate.LastAllowance = nextAllow
		if candidate.AllowanceDay <= 0 {
			candidate.AllowanceDay = anchorDay
		}
		changed = true
	}

	return candidate, changed, bdayEvents, allowEvents, nil
}

func isLeapYear(year int) bool {
	return (year%4 == 0 && year%100 != 0) || (year%400 == 0)
}
