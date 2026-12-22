package tui

import (
	"strconv"
	"strings"

	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/types"
)

// The two days of the month of a semimonthly schedule, as form fields. The
// schedule dialog, the scheduled transfer dialog and the paycheck wizard share
// them: the values that they open with, when they show, and what a save takes
// from them.

const (
	firstDayLabel       = "First Day"
	secondDayLabel      = "Second Day"
	dayOfMonthHint      = "1-31, or -1 for the last day"
	dayOfMonthMissing   = "Enter a day: 1-31, or -1 for the last day"
	defaultFirstDay     = "1"
	defaultSecondDay    = "15"
	semiMonthlyInterval = "Must be 1 for Semi-Monthly"
)

// semiMonthlyDays is the pair of days that a save writes. The zero value (0 is
// not a day) leaves the days of the schedule as they are.
type semiMonthlyDays struct {
	first, second int
}

// semiMonthlyDayValues gives the text that the two fields open with: the days
// of st when it is semimonthly, empty for a day that it does not have, and the
// 1st and the 15th for any other schedule and for a new one (nil), so that a
// change to semimonthly starts from them.
func semiMonthlyDayValues(st *scheduled.Transaction) (first, second string) {
	if st == nil || st.Frequency != scheduled.FrequencySemiMonthly {
		return defaultFirstDay, defaultSecondDay
	}
	text := func(day types.NullableInt) string {
		if !day.Valid {
			return ""
		}
		return strconv.FormatInt(day.Int64, 10)
	}
	return text(st.DayOfMonth), text(st.SecondaryDayOfMonth)
}

// addSemiMonthlyDayFields adds the two fields to a schedule dialog, after its
// Frequency field, filled from st (nil for a new schedule).
func addSemiMonthlyDayFields(d *dialog.Dialog, st *scheduled.Transaction) {
	first, second := semiMonthlyDayValues(st)
	d.AddTextField(firstDayLabel, first, dayOfMonthHint, 0)
	d.AddTextField(secondDayLabel, second, dayOfMonthHint, 0)
	syncSemiMonthlyDayFields(d)
}

// syncSemiMonthlyDayFields shows the two fields of a schedule dialog only while
// its Frequency is semimonthly. The fields keep their text while hidden.
func syncSemiMonthlyDayFields(d *dialog.Dialog) {
	if d == nil {
		return
	}
	frequency, first, second := d.FieldByLabel("Frequency"), d.FieldByLabel(firstDayLabel), d.FieldByLabel(secondDayLabel)
	if frequency == nil || first == nil || second == nil {
		return
	}
	hidden := frequencyFromIndex(frequency.SelectedIndex) != scheduled.FrequencySemiMonthly
	first.Hidden, second.Hidden = hidden, hidden
}

// readSemiMonthlyDays reads the two fields for a save of a semimonthly
// schedule. existing is the schedule under edit, nil for a new one. When it
// reports false, the save must stop: each wrong field has its Error set.
//
// Both fields may be empty only for a schedule that is semimonthly and has no
// days. It steps by 15 days, and an edit of something else must not change its
// dates. The rest of the rules are the service's own (Transaction.Validate),
// asked here because the form closes before the save runs.
func readSemiMonthlyDays(existing *scheduled.Transaction, first, second *dialog.Field) (semiMonthlyDays, bool) {
	firstText, secondText := strings.TrimSpace(first.Value), strings.TrimSpace(second.Value)
	if firstText == "" && secondText == "" && existing != nil &&
		existing.Frequency == scheduled.FrequencySemiMonthly &&
		!existing.DayOfMonth.Valid && !existing.SecondaryDayOfMonth.Valid {
		return semiMonthlyDays{}, true
	}

	ok := true
	read := func(f *dialog.Field, text string) (day int, isNumber bool) {
		day, err := strconv.Atoi(text)
		if err != nil {
			f.Error = dayOfMonthMissing
			ok = false
		}
		return day, err == nil
	}
	var days semiMonthlyDays
	var firstRead, secondRead bool
	days.first, firstRead = read(first, firstText)
	days.second, secondRead = read(second, secondText)
	// Check a day also when the other one is not a number, so that one save
	// shows both errors. A correct day that differs takes the place of the
	// other one, so that no rule on the pair puts an error on this field.
	switch {
	case !firstRead && !secondRead:
		return semiMonthlyDays{}, false
	case !firstRead:
		days.first = dayOtherThan(days.second)
	case !secondRead:
		days.second = dayOtherThan(days.first)
	}

	probe := scheduled.NewTransaction(types.NilID, scheduled.FrequencySemiMonthly, types.Date{})
	probe.SetDayOfMonth(days.first)
	probe.SetSecondaryDayOfMonth(days.second)
	for _, e := range probe.Validate() {
		var f *dialog.Field
		switch e.Field {
		case "day_of_month":
			f = first
		case "secondary_day_of_month":
			f = second
		default:
			continue // a rule on something that the form checks itself
		}
		ok = false
		if f.Error == "" {
			message := strings.ReplaceAll(e.Message, "day_of_month", "the first day")
			f.Error = strings.ToUpper(message[:1]) + message[1:]
		}
	}
	if !ok {
		return semiMonthlyDays{}, false
	}
	return days, true
}

// dayOtherThan gives a correct day of the month that is not day.
func dayOtherThan(day int) int {
	if day == 1 {
		return 2
	}
	return 1
}

// applyTo writes the frequency and, for a semimonthly one, the days onto st. A
// schedule that stops being semimonthly loses both days, not only the second:
// the form no longer shows the first one, and it would pin each later
// occurrence of a monthly schedule to that day in place of the start date's.
func (d semiMonthlyDays) applyTo(st *scheduled.Transaction, frequency scheduled.Frequency) {
	if st.Frequency == scheduled.FrequencySemiMonthly && frequency != scheduled.FrequencySemiMonthly {
		st.ClearDayOfMonth()
	}
	st.SetFrequency(frequency)
	if frequency == scheduled.FrequencySemiMonthly && d != (semiMonthlyDays{}) {
		st.SetDayOfMonth(d.first)
		st.SetSecondaryDayOfMonth(d.second)
	}
}
