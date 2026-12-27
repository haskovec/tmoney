package scheduled

import (
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/types"
)

// TestListDue_ExcludesCompleted is the regression guard for the zombie-due bug:
// a naturally-exhausted fixed-occurrence schedule (occurrences_remaining == 0)
// whose next_date is in the past must not surface as due.
func TestListDue_ExcludesCompleted(t *testing.T) {
	svc, accountRepo, _, _ := createTestScheduledTransactionService(t)
	acct := createTestAccountForScheduled(t, accountRepo, "Checking")

	pastDue := types.NewDate(2026, time.June, 1)
	today := types.NewDate(2026, time.June, 15)

	// A one-shot schedule that will exhaust after a single post.
	oneShot := NewTransactionWithAmount(acct.ID, FrequencyMonthly, pastDue, types.MustNewMoney("-50.00"))
	oneShot.SetDayOfMonth(1)
	oneShot.SetOccurrences(1)
	if err := svc.Create(t.Context(), oneShot); err != nil {
		t.Fatalf("create one-shot schedule: %v", err)
	}

	// An ordinary indefinite schedule that is also past-due.
	ongoing := NewTransactionWithAmount(acct.ID, FrequencyMonthly, pastDue, types.MustNewMoney("-25.00"))
	ongoing.SetDayOfMonth(1)
	if err := svc.Create(t.Context(), ongoing); err != nil {
		t.Fatalf("create ongoing schedule: %v", err)
	}

	// Before posting, both are due.
	due, err := svc.ListDue(t.Context(), today)
	if err != nil {
		t.Fatalf("ListDue: %v", err)
	}
	if len(due) != 2 {
		t.Fatalf("expected 2 due before posting, got %d", len(due))
	}

	// Post the one-shot: it exhausts (occurrences_remaining -> 0) but its
	// next_date stays in the past.
	if _, err := svc.Post(t.Context(), oneShot.ID, nil); err != nil {
		t.Fatalf("post one-shot: %v", err)
	}

	completed, err := svc.GetByID(t.Context(), oneShot.ID)
	if err != nil {
		t.Fatalf("reload one-shot: %v", err)
	}
	if !completed.IsCompleted() {
		t.Fatal("one-shot schedule should be completed after its single post")
	}

	due, err = svc.ListDue(t.Context(), today)
	if err != nil {
		t.Fatalf("ListDue after post: %v", err)
	}
	if len(due) != 1 {
		t.Fatalf("expected 1 due after the one-shot completed, got %d", len(due))
	}
	if due[0].ID != ongoing.ID {
		t.Errorf("the remaining due schedule should be the ongoing one, got %s", due[0].ID)
	}
	for _, st := range due {
		if st.ID == oneShot.ID {
			t.Error("a completed schedule must not appear in ListDue (zombie-due regression)")
		}
	}
}

// TestListDue_ExcludesEndDatePassed guards the end_date branch of the
// completion predicate, mirroring Transaction.IsCompleted: a schedule whose
// next_date sits past its end_date is complete and must not be due. The state
// is created directly through the repository (bypassing service validation) to
// exercise the SQL clause in isolation.
func TestListDue_ExcludesEndDatePassed(t *testing.T) {
	svc, accountRepo, _, _ := createTestScheduledTransactionService(t)
	acct := createTestAccountForScheduled(t, accountRepo, "Checking")

	st := NewTransactionWithAmount(acct.ID, FrequencyMonthly, types.NewDate(2026, time.June, 1), types.MustNewMoney("-10.00"))
	st.SetDayOfMonth(1)
	st.EndDate = types.NullableDate{Date: types.NewDate(2026, time.June, 15), Valid: true}
	// next_date already past the end date — the terminal end_date state.
	st.NextDate = types.NewDate(2026, time.July, 1)
	if err := svc.repo.Create(t.Context(), st); err != nil {
		t.Fatalf("create: %v", err)
	}

	got, err := svc.GetByID(t.Context(), st.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if !got.IsCompleted() {
		t.Fatal("a schedule with next_date past its end_date should be completed")
	}

	// A today after the next date: only the end-date clause keeps it out.
	due, err := svc.ListDue(t.Context(), types.NewDate(2026, time.August, 1))
	if err != nil {
		t.Fatalf("ListDue: %v", err)
	}
	for _, d := range due {
		if d.ID == st.ID {
			t.Error("a schedule past its end_date must not appear in ListDue")
		}
	}
}

// TestListDue_Property gives random schedules near a random day and lists the
// schedules due on that day. The list must hold exactly the schedules that are
// not completed (Transaction.IsCompleted) and have a next date on or before
// the day, in next-date order. The day is years from the clock, so a query
// that reads DuckDB's CURRENT_DATE, and not the day that it gets, fails: that
// date is in DuckDB's time zone, and it disagreed with types.Today near
// midnight.
func TestListDue_Property(t *testing.T) {
	svc, accountRepo, _, _ := createTestScheduledTransactionService(t)
	base := types.NewDate(2020, time.January, 1)

	var due, notYet, completed int
	for c := range 40 {
		rng := rand.New(rand.NewPCG(uint64(c), 25))
		acct := createTestAccountForScheduled(t, accountRepo, fmt.Sprintf("Checking %d", c))
		today := base.AddDays(rng.IntN(5000))

		want := map[types.ID]bool{}
		for range 1 + rng.IntN(8) {
			// A next date from 3 days before to 3 days after the day.
			next := today.AddDays(rng.IntN(7) - 3)
			st := NewTransactionWithAmount(acct.ID, FrequencyDaily, next.AddDays(-30), types.MustNewMoney("-25.00"))
			st.NextDate = next
			switch rng.IntN(4) {
			case 0: // A count limit, used up or not.
				st.SetOccurrences(5)
				st.OccurrencesRemaining.Int64 = int64(rng.IntN(3))
			case 1: // An end date from 2 days before to 2 days after the next date.
				st.SetEndDate(next.AddDays(rng.IntN(5) - 2))
			}
			// The repository writes the state as it is, so a completed
			// schedule can be written directly.
			if err := svc.repo.Create(t.Context(), st); err != nil {
				t.Fatalf("case %d: create: %v", c, err)
			}
			switch {
			case st.IsCompleted():
				completed++
			case st.NextDate.After(today):
				notYet++
			default:
				due++
				want[st.ID] = true
			}
		}

		list, err := svc.ListDue(t.Context(), today)
		if err != nil {
			t.Fatalf("case %d: ListDue(%s): %v", c, today, err)
		}
		got := map[types.ID]bool{}
		var last types.Date
		for _, st := range list {
			if st.AccountID != acct.ID {
				continue
			}
			if got[st.ID] {
				t.Errorf("case %d: schedule %s listed twice", c, st.ID)
			}
			got[st.ID] = true
			if !want[st.ID] {
				t.Errorf("case %d: ListDue(%s) lists %s (next %s, completed %v), which is not due",
					c, today, st.ID, st.NextDate, st.IsCompleted())
			}
			if st.NextDate.Before(last) {
				t.Errorf("case %d: next date %s listed after %s", c, st.NextDate, last)
			}
			last = st.NextDate
		}
		for id := range want {
			if !got[id] {
				t.Errorf("case %d: ListDue(%s) does not list due schedule %s", c, today, id)
			}
		}
	}
	if due == 0 || notYet == 0 || completed == 0 {
		t.Fatalf("each outcome must come up: due %d, not yet due %d, completed %d", due, notYet, completed)
	}
}
