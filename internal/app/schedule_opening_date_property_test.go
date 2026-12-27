package app

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/types"
)

// TestScheduleNextDate_NotBeforeOpening_Property checks the rule on a
// schedule's next date. A post of a schedule writes a row in its own account,
// and in the other side of its transfer or the target of each transfer line;
// a row cannot be dated before its account's opening date, so a schedule whose
// next occurrence is before one of those opening dates could never post.
//
// Each case writes a random schedule (a plain one, a transfer, or a split
// with a transfer line to a bank or an investment account) with random start
// and next dates, accounts with random opening dates around them, and
// sometimes a completed schedule, through one of the four writers. A model
// gives the outcome:
//
//   - Create and Update refuse with *account.DateBeforeOpeningError, naming
//     the first account (own account, then target) that opens after the
//     next date, and write nothing. The next date is the one that the write
//     stores: NextDate for Create, and for Update NextDate moved up to
//     StartDate when that is later.
//   - A completed schedule has no next occurrence, so it is not refused.
//   - Recreate and Revert (the undo) write any of them back.
//   - A write that is not refused stores that next date.
func TestScheduleNextDate_NotBeforeOpening_Property(t *testing.T) {
	seeds, cases := uint64(8), 25
	if testing.Short() {
		seeds = 3
	}
	for seed := range seeds {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			e := newCurrencyEnv(t)
			rng := rand.New(rand.NewPCG(seed, 0x5eed))
			for i := range cases {
				runOpeningDateCase(t, e, rng, i)
			}
		})
	}
}

var (
	openingDateShapes  = []string{"plain", "transfer", "bank line", "investment line"}
	openingDateWriters = []string{"Create", "Recreate", "Update", "Revert"}
)

// runOpeningDateCase draws one case, runs it and checks it against the model.
func runOpeningDateCase(t *testing.T, e *currencyEnv, rng *rand.Rand, i int) {
	t.Helper()
	day := func(spread int) types.Date { return curDate.AddDays(rng.IntN(2*spread+1) - spread) }
	shape := openingDateShapes[rng.IntN(len(openingDateShapes))]
	writer := openingDateWriters[rng.IntN(len(openingDateWriters))]
	start, next := day(2), day(2)
	completed := rng.IntN(5) == 0

	own := e.openingDateAccount(t, account.TypeChecking, day(3))
	accounts := []*account.Account{own}
	st := scheduled.NewTransactionWithAmount(own.ID, scheduled.FrequencyMonthly, start, types.MustNewMoney("-100.00"))
	switch shape {
	case "plain":
		st.SetCategory(e.groceries.ID)
	case "transfer":
		target := e.openingDateAccount(t, account.TypeSavings, day(3))
		accounts = append(accounts, target)
		st.SetTransfer(target.ID)
	default:
		typ := account.TypeSavings
		if shape == "investment line" {
			typ = account.TypeInvestment
		}
		target := e.openingDateAccount(t, typ, day(3))
		accounts = append(accounts, target)
		st.Splits = scheduled.SplitCollection{
			scheduled.NewCategorizedSplit(st.ID, e.groceries.ID, types.MustNewMoney("-60.00")),
			scheduled.NewTransferSplit(st.ID, target.ID, types.MustNewMoney("-40.00")),
		}
	}

	// Update and Revert change a stored schedule: write one first, past
	// the checks, with dates that no account refuses.
	if writer == "Update" || writer == "Revert" {
		base := *st
		base.Splits = st.Splits.Clone()
		base.StartDate, base.NextDate = curDate.AddDays(10), curDate.AddDays(10)
		if err := e.svc.Scheduled.Recreate(t.Context(), &base); err != nil {
			t.Fatalf("case %d: setup: Recreate: %v", i, err)
		}
	}
	st.NextDate = next
	if completed {
		st.MarkCompleted()
	}

	// The model.
	stored := next
	if (writer == "Update" || writer == "Revert") && next.Before(start) {
		stored = start
	}
	var offending *account.Account
	for _, acct := range accounts {
		if stored.Before(acct.OpeningDate) {
			offending = acct
			break
		}
	}
	refused := (writer == "Create" || writer == "Update") && !completed && offending != nil

	desc := fmt.Sprintf("case %d: %s of a %s schedule, start %s, next %s, completed %v, openings",
		i, writer, shape, start, next, completed)
	for _, acct := range accounts {
		desc += " " + acct.OpeningDate.String()
	}

	before := tablesStateNoTimes(t, e.db)
	var err error
	switch writer {
	case "Create":
		err = e.svc.Scheduled.Create(t.Context(), st)
	case "Recreate":
		err = e.svc.Scheduled.Recreate(t.Context(), st)
	case "Update":
		err = e.svc.Scheduled.Update(t.Context(), st)
	case "Revert":
		err = e.svc.Scheduled.Revert(t.Context(), st)
	}

	if refused {
		dateErr, ok := errors.AsType[*account.DateBeforeOpeningError](err)
		if !ok {
			t.Fatalf("%s: error = %v, want *account.DateBeforeOpeningError", desc, err)
		}
		if dateErr.AccountName != offending.Name {
			t.Errorf("%s: the error names %q, want %q", desc, dateErr.AccountName, offending.Name)
		}
		if after := tablesStateNoTimes(t, e.db); after != before {
			t.Fatalf("%s: the refused write wrote:%s", desc, stateDiff(before, after))
		}
		return
	}
	if err != nil {
		t.Fatalf("%s: %v, want no error", desc, err)
	}
	got, err := e.svc.Scheduled.GetByID(t.Context(), st.ID)
	if err != nil {
		t.Fatalf("%s: GetByID: %v", desc, err)
	}
	if !got.NextDate.Equal(stored) {
		t.Errorf("%s: stored next date = %s, want %s", desc, got.NextDate, stored)
	}
}

// openingDateAccount creates an open account of typ, in USD, that opens on
// opening.
func (e *currencyEnv) openingDateAccount(t *testing.T, typ account.Type, opening types.Date) *account.Account {
	t.Helper()
	e.n++
	a := account.NewAccount(fmt.Sprintf("%s %d", typ, e.n), typ, "USD", types.ZeroMoney, opening)
	if err := e.svc.Account.Create(t.Context(), a); err != nil {
		t.Fatalf("setup: create account: %v", err)
	}
	return a
}

// TestSchedule_SkipPastOpeningDate checks the way out for a schedule saved
// with a next date before its account's opening date (before Create checked
// it, or before the opening date moved later). Update refuses an edit of it,
// but Skip runs no such check, so the user can skip the occurrences that
// could never post; once the next date is on or after the opening date, the
// edit is accepted.
func TestSchedule_SkipPastOpeningDate(t *testing.T) {
	e := newCurrencyEnv(t)
	own := e.openingDateAccount(t, account.TypeChecking, curDate)
	st := scheduled.NewTransactionWithAmount(own.ID, scheduled.FrequencyMonthly, curDate.AddDays(-60), types.MustNewMoney("-100.00"))
	st.SetCategory(e.groceries.ID)
	if err := e.svc.Scheduled.Recreate(t.Context(), st); err != nil {
		t.Fatalf("setup: Recreate: %v", err)
	}

	edit := func() error {
		stored, err := e.svc.Scheduled.GetByID(t.Context(), st.ID)
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		stored.SetMemo("rent")
		return e.svc.Scheduled.Update(t.Context(), stored)
	}
	for skips := 0; ; skips++ {
		stored, err := e.svc.Scheduled.GetByID(t.Context(), st.ID)
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		err = edit()
		if !stored.NextDate.Before(own.OpeningDate) {
			if err != nil {
				t.Fatalf("edit with next date %s, on or after the opening date %s: %v", stored.NextDate, own.OpeningDate, err)
			}
			if skips == 0 {
				t.Fatal("the schedule started on or after the opening date: the test checks nothing")
			}
			return
		}
		if _, ok := errors.AsType[*account.DateBeforeOpeningError](err); !ok {
			t.Fatalf("edit with next date %s, before the opening date %s: error = %v, want *account.DateBeforeOpeningError", stored.NextDate, own.OpeningDate, err)
		}
		if err := e.svc.Scheduled.Skip(t.Context(), st.ID); err != nil {
			t.Fatalf("Skip with next date %s: %v", stored.NextDate, err)
		}
		if skips > 5 {
			t.Fatal("Skip did not move the next date past the opening date")
		}
	}
}
