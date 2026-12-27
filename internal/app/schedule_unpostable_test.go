package app

import (
	"errors"
	"fmt"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// TestScheduleSave_UnpostableRefused checks the two save checks that came
// with HIGH-23. A post of a plain or a multi-line schedule writes a register
// row in the schedule's own account, which transaction.Service refuses in an
// investment account, and no post can write an amount of $0. So Create and
// Update refuse a schedule that is not a transfer in an investment account
// (*transaction.NotRegularAccountError), and a schedule with a fixed amount
// of $0 (*scheduled.ZeroAmountError), and write nothing. A transfer schedule
// from an investment account posts through the transfer owner, so it is
// accepted. Recreate and Revert (the undo) write any of them back.
//
// It walks each shape (plain, split with a bank line, transfer) by the own
// account's type (checking, investment), the fixed amount (-100, $0) and the
// writer.
func TestScheduleSave_UnpostableRefused(t *testing.T) {
	for _, shape := range []string{"plain", "split", "transfer"} {
		for _, ownType := range []account.Type{account.TypeChecking, account.TypeInvestment} {
			for _, amt := range []string{"-100.00", "0"} {
				for _, writer := range []string{"Create", "Recreate", "Update", "Revert"} {
					name := fmt.Sprintf("%s/%s/%s/%s", shape, ownType, amt, writer)
					t.Run(name, func(t *testing.T) {
						runUnpostableSave(t, shape, ownType, types.MustNewMoney(amt), writer)
					})
				}
			}
		}
	}
}

func runUnpostableSave(t *testing.T, shape string, ownType account.Type, amount types.Money, writer string) {
	e := newCurrencyEnv(t)
	own := e.account(t, ownType, "USD")
	other := e.account(t, account.TypeSavings, "USD")

	build := func(amt types.Money) *scheduled.Transaction {
		st := scheduled.NewTransactionWithAmount(own.ID, scheduled.FrequencyMonthly, curDate, amt)
		switch shape {
		case "plain":
			st.SetCategory(e.groceries.ID)
		case "split":
			// Two lines that add up to the amount: -60 and a transfer line of
			// the rest (for $0, +60).
			st.Splits = scheduled.SplitCollection{
				scheduled.NewCategorizedSplit(st.ID, e.groceries.ID, types.MustNewMoney("-60.00")),
				scheduled.NewTransferSplit(st.ID, other.ID, amt.Sub(types.MustNewMoney("-60.00"))),
			}
		default:
			st.SetTransfer(other.ID)
		}
		return st
	}

	st := build(amount)
	if writer == "Update" || writer == "Revert" {
		// Store a schedule that every check accepts (in the savings account,
		// to own), then change it.
		base := build(types.MustNewMoney("-100.00"))
		base.AccountID = other.ID
		if shape == "transfer" {
			base.TransferAccountID = types.NullableID{ID: own.ID, Valid: true}
		} else {
			for _, sp := range base.Splits {
				if sp.TransferAccountID.Valid {
					sp.TransferAccountID.ID = own.ID
				}
			}
		}
		base.ID = st.ID
		for _, sp := range base.Splits {
			sp.ScheduledTransactionID = st.ID
		}
		if err := e.svc.Scheduled.Create(t.Context(), base); err != nil {
			t.Fatalf("setup: Create: %v", err)
		}
	}

	var wantErr error
	if writer == "Create" || writer == "Update" {
		switch {
		case ownType.IsInvestmentType() && shape != "transfer":
			wantErr = &transaction.NotRegularAccountError{}
		case amount.IsZero():
			wantErr = &scheduled.ZeroAmountError{}
		}
	}

	before := tablesState(t, e.db)
	var err error
	switch writer {
	case "Create":
		err = e.svc.Scheduled.Create(t.Context(), st)
	case "Recreate":
		err = e.svc.Scheduled.Recreate(t.Context(), st)
	case "Update":
		err = e.svc.Scheduled.Update(t.Context(), st)
	default:
		err = e.svc.Scheduled.Revert(t.Context(), st)
	}

	switch wantErr.(type) { //nolint:errorlint // wantErr is made above, not wrapped
	case nil:
		if err != nil {
			t.Fatalf("%s error = %v, want nil", writer, err)
		}
		stored, gerr := e.svc.Scheduled.GetByID(t.Context(), st.ID)
		if gerr != nil {
			t.Fatalf("GetByID: %v", gerr)
		}
		if stored.AccountID != own.ID || !stored.Amount.Money.Equal(amount) {
			t.Fatalf("stored account %s, amount %s; want %s, %s", stored.AccountID, stored.Amount.Money, own.ID, amount)
		}
	case *transaction.NotRegularAccountError:
		if _, ok := errors.AsType[*transaction.NotRegularAccountError](err); !ok {
			t.Fatalf("%s error = %v, want *transaction.NotRegularAccountError", writer, err)
		}
	case *scheduled.ZeroAmountError:
		if _, ok := errors.AsType[*scheduled.ZeroAmountError](err); !ok {
			t.Fatalf("%s error = %v, want *scheduled.ZeroAmountError", writer, err)
		}
	}
	if wantErr != nil {
		if after := tablesState(t, e.db); after != before {
			t.Fatalf("the refused %s wrote:\nbefore:\n%s\nafter:\n%s", writer, before, after)
		}
	}
}

// TestAutoPost_SkipsUnpostableSchedule checks that AutoPost skips, with a
// reason, a schedule saved before the HIGH-23 checks that no post can write,
// and does not stop the batch: a split in an investment account (each post of
// it wrote register rows there), and a transfer or a split of $0 (each post of
// it was refused, and the refusal aborted every other schedule's post). The
// schedule is not moved on and posts nothing; the other schedule posts.
func TestAutoPost_SkipsUnpostableSchedule(t *testing.T) {
	cases := []struct {
		name   string
		reason string
		build  func(e *currencyEnv, inv, from, to *account.Account) *scheduled.Transaction
	}{
		{
			name:   "split in an investment account",
			reason: "register row in an investment account",
			build: func(e *currencyEnv, inv, _, to *account.Account) *scheduled.Transaction {
				return e.lineSchedule(inv, to)
			},
		},
		{
			name:   "transfer of $0",
			reason: "amount of $0",
			build: func(_ *currencyEnv, _, from, to *account.Account) *scheduled.Transaction {
				st := transferSchedule(from, to)
				st.SetAmount(types.ZeroMoney)
				return st
			},
		},
		{
			name:   "split of $0",
			reason: "amount of $0",
			build: func(e *currencyEnv, _, from, to *account.Account) *scheduled.Transaction {
				st := scheduled.NewTransactionWithAmount(from.ID, scheduled.FrequencyMonthly, curDate, types.ZeroMoney)
				st.Splits = scheduled.SplitCollection{
					scheduled.NewCategorizedSplit(st.ID, e.groceries.ID, types.MustNewMoney("-60.00")),
					scheduled.NewTransferSplit(st.ID, to.ID, types.MustNewMoney("60.00")),
				}
				return st
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newCurrencyEnv(t)
			inv := e.account(t, account.TypeInvestment, "USD")
			from := e.account(t, account.TypeChecking, "USD")
			to := e.account(t, account.TypeSavings, "USD")

			bad := tc.build(e, inv, from, to)
			good := transferSchedule(from, to)
			for _, st := range []*scheduled.Transaction{bad, good} {
				st.SetOccurrences(1)
				st.SetAutoPost(true)
				st.SetPostLeadDays(0)
			}
			// Create refuses the bad schedule now. Recreate writes it as a
			// file saved before that check can hold it.
			if err := e.svc.Scheduled.Recreate(t.Context(), bad); err != nil {
				t.Fatalf("setup: bad schedule: %v", err)
			}
			if err := e.svc.Scheduled.Create(t.Context(), good); err != nil {
				t.Fatalf("setup: schedule: %v", err)
			}
			rowsBefore := map[types.ID]int{}
			for _, a := range []*account.Account{inv, from, to} {
				rowsBefore[a.ID] = len(accountRows(t, e, a.ID))
			}

			if n, err := e.svc.Scheduled.CountAutoPostDue(t.Context()); err != nil || n != 1 {
				t.Errorf("CountAutoPostDue() = %d, error %v; want 1", n, err)
			}
			summary, err := e.svc.Scheduled.AutoPost(t.Context())
			if err != nil {
				t.Fatalf("AutoPost error = %v, want nil: the schedule is a skip", err)
			}
			var skipped, posted bool
			for _, r := range summary.Results {
				switch r.ScheduledTransactionID {
				case bad.ID:
					skipped = r.Skipped && r.SkipReason == tc.reason
				case good.ID:
					posted = !r.Skipped && len(r.TransferIDs) == 1
				}
			}
			if !skipped {
				t.Errorf("the schedule was not skipped with reason %q: %+v", tc.reason, summary.Results)
			}
			if !posted {
				t.Errorf("the other schedule did not post: %+v", summary.Results)
			}
			// The other schedule writes one leg in from and one in to.
			for _, a := range []*account.Account{inv, from, to} {
				want := rowsBefore[a.ID]
				if a == from || a == to {
					want++
				}
				if got := len(accountRows(t, e, a.ID)); got != want {
					t.Errorf("account %s holds %d register rows, want %d", a.Name, got, want)
				}
			}
			assertScheduleKept(t, e, tc.name, bad)
		})
	}
}
