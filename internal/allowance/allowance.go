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

// addMonthClamped adds a number of months to a date.
// It clamps the target day to the last day of the target month when the day exceeds the month length.
// For example, January 31 plus one month becomes February 28, or February 29 in a leap year.
func addMonthClamped(d time.Time, months int, loc *time.Location) time.Time {
	d = d.In(loc)
	year, month, day := d.Date()

	totalMonths := int(year)*12 + int(month-1) + months
	targetYear := totalMonths / 12
	targetMonth := totalMonths % 12
	if targetMonth < 0 {
		targetMonth += 12
		targetYear--
	}
	tMonth := time.Month(targetMonth + 1)

	// Day 0 of the next month is the last day of the target month.
	lastDayOfMonth := time.Date(targetYear, tMonth+1, 0, 0, 0, 0, 0, time.UTC).Day()
	targetDay := day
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

// InitialLastBirthdayYear computes the baseline birthday year for a child account.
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
		nextAllow := addMonthClamped(k.LastAllowance, 1, loc)
		if !nextAllow.After(nowLoc) {
			return true
		}

		if k.BirthdayMonth > 0 && k.BirthdayDay > 0 {
			lastYear := k.LastBirthdayYear
			if lastYear <= 0 {
				lastYear = InitialLastBirthdayYear(todayMidnight, k.BirthdayMonth, k.BirthdayDay, loc)
			}
			nextBday := effectiveBirthdayDate(lastYear+1, k.BirthdayMonth, k.BirthdayDay, loc)
			if !nextBday.After(todayMidnight) {
				return true
			}
		}
	}
	return false
}

// ProcessScheduledUpdates advances child accounts and generates audit notes.
// It interleaves pending birthday increases and monthly allowances chronologically.
func ProcessScheduledUpdates(kids []*model.Kid, now time.Time, loc *time.Location, birthdayIncrement int64, allowanceAuthor string) ([]model.Note, error) {
	if len(kids) == 0 {
		return nil, nil
	}
	if birthdayIncrement < 0 {
		return nil, errors.New("the birthday increment must not be negative")
	}
	if loc == nil {
		loc = time.UTC
	}

	nowLoc := now.In(loc)
	todayMidnight := model.StartOfDay(nowLoc.Year(), nowLoc.Month(), nowLoc.Day(), loc)

	for _, k := range kids {
		if k.BirthdayMonth > 0 && k.BirthdayDay > 0 && k.LastBirthdayYear <= 0 {
			k.LastBirthdayYear = InitialLastBirthdayYear(todayMidnight, k.BirthdayMonth, k.BirthdayDay, loc)
		}
	}

	var createdNotes []model.Note

	for {
		var hasDue bool
		var minDate time.Time

		// Check next allowance dates.
		for _, k := range kids {
			nextAllow := addMonthClamped(k.LastAllowance, 1, loc)
			if nextAllow.After(nowLoc) {
				continue
			}
			if !hasDue || nextAllow.Before(minDate) {
				hasDue = true
				minDate = nextAllow
			}
		}

		// Check next birthday dates.
		for _, k := range kids {
			if k.BirthdayMonth > 0 && k.BirthdayDay > 0 {
				nextBday := effectiveBirthdayDate(k.LastBirthdayYear+1, k.BirthdayMonth, k.BirthdayDay, loc)
				if nextBday.After(todayMidnight) {
					continue
				}
				if !hasDue || nextBday.Before(minDate) {
					hasDue = true
					minDate = nextBday
				}
			}
		}

		if !hasDue {
			break
		}

		// Check whether any birthdays occur on minDate.
		// The same-day rule processes birthdays before allowances on the same date.
		var bdayKids []*model.Kid
		for _, k := range kids {
			if k.BirthdayMonth > 0 && k.BirthdayDay > 0 {
				nextBday := effectiveBirthdayDate(k.LastBirthdayYear+1, k.BirthdayMonth, k.BirthdayDay, loc)
				if nextBday.Equal(minDate) {
					bdayKids = append(bdayKids, k)
				}
			}
		}

		if len(bdayKids) > 0 {
			sort.Slice(bdayKids, func(i, j int) bool {
				return bdayKids[i].ID < bdayKids[j].ID
			})
			for _, k := range bdayKids {
				nextYear := k.LastBirthdayYear + 1
				if birthdayIncrement > 0 {
					newAllowance, err := money.AddChecked(k.Allowance, birthdayIncrement)
					if err != nil {
						return nil, err
					}
					noteValue := fmt.Sprintf("Birthday allowance increase for %s: %s to %s", k.Name, money.FormatBalance(k.Allowance), money.FormatBalance(newAllowance))
					createdNotes = append(createdNotes, model.Note{
						Value:   noteValue,
						Created: minDate,
						Author:  allowanceAuthor,
					})
					k.Allowance = newAllowance
				}
				k.LastBirthdayYear = nextYear
			}
			continue
		}

		// Process all child accounts whose next allowance matches minDate.
		var entries []model.LedgerEntry
		for _, k := range kids {
			nextAllow := addMonthClamped(k.LastAllowance, 1, loc)
			if !nextAllow.Equal(minDate) {
				continue
			}

			if k.Allowance > 0 {
				newBalance, err := money.AddChecked(k.Balance, k.Allowance)
				if err != nil {
					return nil, err
				}
				entries = append(entries, model.LedgerEntry{
					KidID:   k.ID,
					KidName: k.Name,
					Start:   k.Balance,
					Diff:    k.Allowance,
					End:     newBalance,
				})
				k.Balance = newBalance
			}

			k.LastAllowance = minDate
		}

		if len(entries) > 0 {
			sort.Slice(entries, func(i, j int) bool {
				return entries[i].KidID < entries[j].KidID
			})
			noteValue := minDate.In(loc).Format("January") + " monthly allowance"
			createdNotes = append(createdNotes, model.Note{
				Value:   noteValue,
				Ledger:  entries,
				Created: minDate,
				Author:  allowanceAuthor,
			})
		}
	}

	return createdNotes, nil
}

func isLeapYear(year int) bool {
	return (year%4 == 0 && year%100 != 0) || (year%400 == 0)
}
