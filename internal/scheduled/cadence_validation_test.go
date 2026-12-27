package scheduled

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/types"
)

// TestValidate_SemiMonthly_Property walks every pair of days (none, -2 to 32)
// of a semimonthly schedule, by the intervals 1 and 2. A schedule that
// Validate accepts with its days set posts on exactly those two days of each
// month, clamped to the month; every other pair is refused, but no day at all.
func TestValidate_SemiMonthly_Property(t *testing.T) {
	const none = 99
	days := []int64{none}
	for d := int64(-2); d <= 32; d++ {
		days = append(days, d)
	}
	inMonth := func(day int64, last int) int {
		if day == -1 || int(day) > last {
			return last
		}
		return int(day)
	}
	inRange := func(d int64) bool { return d == -1 || (d >= 1 && d <= 31) }

	accepted := 0
	for _, first := range days {
		for _, second := range days {
			for _, interval := range []int{1, 2} {
				st := NewTransactionWithAmount(types.NewID(), FrequencySemiMonthly,
					types.NewDate(2024, time.January, 1), types.MustNewMoney("-10.00"))
				st.Interval = interval
				if first != none {
					st.SetDayOfMonth(int(first))
				}
				if second != none {
					st.SetSecondaryDayOfMonth(int(second))
				}

				// Two days are different when they differ in a 31-day month.
				want := interval == 1 && ((first == none && second == none) ||
					(inRange(first) && inRange(second) && inMonth(first, 31) != inMonth(second, 31)))
				if got := !st.Validate().HasErrors(); got != want {
					t.Fatalf("days %d and %d, interval %d: valid = %v, want %v (%v)",
						first, second, interval, got, want, st.Validate())
				}
				if !want || first == none {
					continue
				}
				accepted++

				var wantDates, gotDates []string
				for m := range 14 {
					last := types.LastDayOf(2024, time.January+time.Month(m))
					pair := []int{inMonth(first, last), inMonth(second, last)}
					slices.Sort(pair)
					for _, d := range slices.Compact(pair) {
						if m > 0 || d > 1 {
							wantDates = append(wantDates, types.NewDate(2024, time.January+time.Month(m), d).String())
						}
					}
				}
				for range wantDates {
					st.AdvanceSchedule()
					gotDates = append(gotDates, st.NextDate.String())
				}
				if !slices.Equal(gotDates, wantDates) {
					t.Fatalf("days %d and %d post on %v, want %v", first, second, gotDates, wantDates)
				}
			}
		}
	}
	if accepted == 0 {
		t.Fatal("no pair of days was accepted")
	}
}

func TestValidate_SecondDayAndEndDate(t *testing.T) {
	build := func(f Frequency) *Transaction {
		return NewTransactionWithAmount(types.NewID(), f, types.NewDate(2024, time.January, 1), types.MustNewMoney("-10.00"))
	}
	for _, f := range AllFrequencies() {
		st := build(f)
		st.SetEndDate(types.ZeroDate)
		if errs := st.Validate(); !errs.HasErrors() {
			t.Errorf("%s: a zero end date is accepted: the schedule is completed at once and never posts", f)
		}

		if f == FrequencySemiMonthly {
			continue
		}
		// A second day that an older binary left on the schedule does no harm,
		// and SetFrequency drops it.
		st = build(f)
		st.Interval = 3
		st.SetSecondaryDayOfMonth(-1)
		if errs := st.Validate(); errs.HasErrors() {
			t.Errorf("%s with a left-over second day: %v", f, errs)
		}
		st.SetFrequency(f)
		if st.SecondaryDayOfMonth.Valid {
			t.Errorf("SetFrequency(%s) kept the second day", f)
		}
		st.SetSecondaryDayOfMonth(0)
		if errs := st.Validate(); !errs.HasErrors() {
			t.Errorf("%s: second day 0 is accepted", f)
		}
	}
}

// TestDelete_RefusedDeleteKeepsLines checks that Delete is one transaction.
// The parent row is gone, so the delete fails on it, after the statement that
// deletes the lines: the lines must still be there.
func TestDelete_RefusedDeleteKeepsLines(t *testing.T) {
	f := newLoanShapeFixture(t)
	st := f.buildLoanSchedule(t)
	if err := f.svc.Create(t.Context(), st); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := f.svc.db.Conn().ExecContext(t.Context(), `DELETE FROM scheduled_transactions WHERE CAST(id AS VARCHAR) = ?`, st.ID.String()); err != nil {
		t.Fatalf("setup: delete the parent row: %v", err)
	}

	err := f.svc.Delete(t.Context(), st.ID)
	if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
		t.Fatalf("Delete error = %v, want *dberrors.NotFoundError", err)
	}
	n, err := f.svc.repo.SplitRepo().CountByScheduledTransaction(t.Context(), st.ID)
	if err != nil {
		t.Fatalf("CountByScheduledTransaction: %v", err)
	}
	if n != len(st.Splits) {
		t.Errorf("the refused Delete left %d of %d lines", n, len(st.Splits))
	}
}

// TestFindLoanSchedule_SkipsCompleted checks that a completed schedule of a
// loan is not its live one, whether it ended by its payoff, its occurrences or
// its end date, and that it does not hide the schedule that replaced it.
func TestFindLoanSchedule_SkipsCompleted(t *testing.T) {
	ends := map[string]func(st *Transaction){
		"paid off":    func(st *Transaction) { st.MarkCompleted() },
		"occurrences": func(st *Transaction) { st.SetOccurrences(1); st.AdvanceSchedule() },
		"end date":    func(st *Transaction) { st.SetEndDate(st.StartDate.AddDays(1)); st.AdvanceSchedule() },
	}
	for name, end := range ends {
		t.Run(name, func(t *testing.T) {
			f := newLoanShapeFixture(t)
			old := f.buildLoanSchedule(t)
			end(old)
			if err := f.svc.Create(t.Context(), old); err != nil {
				t.Fatalf("create the completed schedule: %v", err)
			}
			got, err := f.svc.FindLoanSchedule(t.Context(), f.loan.ID)
			if err != nil || got != nil {
				t.Fatalf("FindLoanSchedule = %v, %v; want nil: the schedule posts no more payments", got, err)
			}

			live := f.buildLoanSchedule(t)
			live.NextDate = live.NextDate.AddDays(90) // listed after the completed one
			if err := f.svc.Create(t.Context(), live); err != nil {
				t.Fatalf("create the live schedule: %v", err)
			}
			got, err = f.svc.FindLoanSchedule(t.Context(), f.loan.ID)
			if err != nil {
				t.Fatalf("FindLoanSchedule: %v", err)
			}
			if got == nil || got.ID != live.ID {
				t.Errorf("FindLoanSchedule = %v, want the live schedule", got)
			}
		})
	}
}
