package app

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// closeAccount closes a through the repository, past the zero-balance check.
func (e *currencyEnv) closeAccount(t *testing.T, a *account.Account) {
	t.Helper()
	a.Close(curDate)
	if err := account.NewRepository(e.db).Update(t.Context(), a); err != nil {
		t.Fatalf("setup: close account: %v", err)
	}
}

// TestScheduleUpdate_ClosedAccount checks which edits of a schedule a closed
// account refuses. It walks the role that the account has in the edited
// schedule by the role that it had in the stored one, for a plain schedule, a
// transfer and a split with a transfer line. An edit that keeps the closed
// account in its role is saved, so that the user can edit or redirect the
// schedule; an edit that puts the schedule on it is refused with a
// *scheduled.ClosedAccountError and writes nothing. The undo (Revert) writes
// back each of them.
func TestScheduleUpdate_ClosedAccount(t *testing.T) {
	// build makes a schedule of the shape with closed in the role, open
	// accounts in every other role.
	build := func(e *currencyEnv, role string, closed, a, b *account.Account) *scheduled.Transaction {
		switch role {
		case "plain own":
			return scheduled.NewTransactionWithAmount(closed.ID, scheduled.FrequencyMonthly, curDate, types.MustNewMoney("-50.00"))
		case "transfer from":
			return transferSchedule(closed, b)
		case "transfer to":
			return transferSchedule(a, closed)
		case "split own":
			return e.lineSchedule(closed, b)
		case "split line":
			return e.lineSchedule(a, closed)
		default: // not used
			return transferSchedule(a, b)
		}
	}
	// place is the role as the check sees it: own account, transfer
	// destination or line target.
	place := map[string]string{
		"plain own": "own", "transfer from": "own", "split own": "own",
		"transfer to": "to", "split line": "line", "none": "none",
	}

	// The cases share one database; each has its own accounts.
	e := newCurrencyEnv(t)
	for was, wasPlace := range place {
		for is, isPlace := range place {
			for _, writer := range []string{"Update", "Revert"} {
				t.Run(fmt.Sprintf("%s to %s/%s", was, is, writer), func(t *testing.T) {
					old := e.account(t, account.TypeChecking, "USD")
					a := e.account(t, account.TypeChecking, "USD")
					b := e.account(t, account.TypeSavings, "USD")

					stored := build(e, was, old, a, b)
					if err := e.svc.Scheduled.Create(t.Context(), stored); err != nil {
						t.Fatalf("setup: Create: %v", err)
					}
					e.closeAccount(t, old)

					edited := build(e, is, old, a, b)
					edited.ID = stored.ID
					edited.SetMemo("edited")
					before := tablesState(t, e.db)
					var err error
					if writer == "Update" {
						err = e.svc.Scheduled.Update(t.Context(), edited)
					} else {
						err = e.svc.Scheduled.Revert(t.Context(), edited)
					}

					if writer == "Update" && isPlace != "none" && isPlace != wasPlace {
						if _, ok := errors.AsType[*scheduled.ClosedAccountError](err); !ok {
							t.Fatalf("Update error = %v, want *scheduled.ClosedAccountError", err)
						}
						if after := tablesState(t, e.db); after != before {
							t.Fatalf("the refused Update wrote:\nbefore:\n%s\nafter:\n%s", before, after)
						}
						return
					}
					if err != nil {
						t.Fatalf("%s error = %v, want nil", writer, err)
					}
					got, err := e.svc.Scheduled.GetByID(t.Context(), stored.ID)
					if err != nil {
						t.Fatalf("GetByID: %v", err)
					}
					if got.Memo.String != "edited" || got.AccountID != edited.AccountID {
						t.Errorf("stored %+v, want the edit saved", got)
					}
				})
			}
		}
	}
}

// TestScheduleSave_AccountClosesDuringSave starts a save while another
// transaction, not yet committed, closes the account. The save must see the
// closed account: it checks in its own transaction, after the other commits.
func TestScheduleSave_AccountClosesDuringSave(t *testing.T) {
	for _, writer := range []string{"Create", "Update"} {
		t.Run(writer, func(t *testing.T) {
			e := newCurrencyEnv(t)
			from, to, closing := e.account(t, account.TypeChecking, "USD"),
				e.account(t, account.TypeSavings, "USD"), e.account(t, account.TypeSavings, "USD")
			st := transferSchedule(from, closing)
			save := e.svc.Scheduled.Create
			if writer == "Update" {
				stored := transferSchedule(from, to)
				if err := e.svc.Scheduled.Create(t.Context(), stored); err != nil {
					t.Fatalf("setup: Create: %v", err)
				}
				st.ID = stored.ID
				save = e.svc.Scheduled.Update
			}

			done := make(chan error, 1)
			if err := e.db.WithTx(t.Context(), func(tx db.Queryer) error {
				closing.Close(curDate)
				if err := account.NewRepository(e.db).WithTx(tx).Update(t.Context(), closing); err != nil {
					return err
				}
				go func() { done <- save(t.Context(), st) }()
				// Time for a check outside the save's transaction to read the
				// account as it was, still open.
				time.Sleep(300 * time.Millisecond)
				return nil
			}); err != nil {
				t.Fatalf("close the account: %v", err)
			}
			err := <-done
			if _, ok := errors.AsType[*scheduled.ClosedAccountError](err); !ok {
				t.Fatalf("%s error = %v, want *scheduled.ClosedAccountError", writer, err)
			}
		})
	}
}

// TestScheduleSave_UnsupportedTransferCategory checks that Create and Update
// refuse a category on a transfer schedule between two investment accounts,
// which no post can write, and accept it on each other pair.
func TestScheduleSave_UnsupportedTransferCategory(t *testing.T) {
	kinds := []account.Type{account.TypeChecking, account.TypeInvestment}
	e := newCurrencyEnv(t)
	for _, fromType := range kinds {
		for _, toType := range kinds {
			for _, categorized := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s to %s/category=%v", fromType, toType, categorized), func(t *testing.T) {
					from, to := e.account(t, fromType, "USD"), e.account(t, toType, "USD")
					build := func() *scheduled.Transaction {
						st := transferSchedule(from, to)
						if categorized {
							st.SetCategory(e.groceries.ID)
						}
						return st
					}
					refused := categorized && fromType == account.TypeInvestment && toType == account.TypeInvestment
					check := func(writer string, err error) {
						t.Helper()
						_, ok := errors.AsType[*scheduled.TransferCategoryUnsupportedError](err)
						if ok != refused || (!refused && err != nil) {
							t.Errorf("%s error = %v, want refused = %v", writer, err, refused)
						}
					}

					created := build()
					check("Create", e.svc.Scheduled.Create(t.Context(), created))
					if !refused {
						if _, err := e.svc.Scheduled.Post(t.Context(), created.ID, nil); err != nil {
							t.Errorf("Post of an accepted schedule: %v", err)
						}
					}

					plain := transferSchedule(from, to)
					if err := e.svc.Scheduled.Create(t.Context(), plain); err != nil {
						t.Fatalf("setup: Create: %v", err)
					}
					edited := build()
					edited.ID = plain.ID
					check("Update", e.svc.Scheduled.Update(t.Context(), edited))
				})
			}
		}
	}
}

// TestOldScheduleRow_StaysUsable checks a schedule that a file can hold from
// before the MED-13 checks (or on an account closed later), and that a save now
// refuses. The file still opens (Prepare), the row reads back, and a delete, a
// skip and an edit that repairs it each run and undo to the row as it was.
func TestOldScheduleRow_StaysUsable(t *testing.T) {
	semi := func(e *currencyEnv, t *testing.T) *scheduled.Transaction {
		a := e.account(t, account.TypeChecking, "USD")
		return scheduled.NewTransactionWithAmount(a.ID, scheduled.FrequencySemiMonthly, curDate, types.MustNewMoney("-50.00"))
	}
	cases := []struct {
		name      string
		completed bool // it cannot be skipped
		closes    bool // its own account is closed after the save
		keeps     bool // an edit may leave it as it is
		build     func(e *currencyEnv, t *testing.T) *scheduled.Transaction
		repair    func(st *scheduled.Transaction)
	}{
		{name: "one day", build: func(e *currencyEnv, t *testing.T) *scheduled.Transaction {
			st := semi(e, t)
			st.SetDayOfMonth(15)
			return st
		}, repair: func(st *scheduled.Transaction) { st.SetSecondaryDayOfMonth(-1) }},
		{name: "interval 2", build: func(e *currencyEnv, t *testing.T) *scheduled.Transaction {
			st := semi(e, t)
			st.SetInterval(2)
			return st
		}, repair: func(st *scheduled.Transaction) { st.SetInterval(1) }},
		{name: "zero end date", completed: true, build: func(e *currencyEnv, t *testing.T) *scheduled.Transaction {
			st := semi(e, t)
			st.SetEndDate(types.ZeroDate)
			return st
		}, repair: func(st *scheduled.Transaction) { st.ClearEndDate() }},
		{name: "closed account", closes: true, keeps: true, build: semi,
			repair: func(st *scheduled.Transaction) { st.SetMemo("still here") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newCurrencyEnv(t)
			st := tc.build(e, t)
			if err := e.svc.Scheduled.Recreate(t.Context(), st); err != nil {
				t.Fatalf("setup: Recreate: %v", err)
			}
			if tc.closes {
				a, err := e.svc.Account.GetByID(t.Context(), st.AccountID)
				if err != nil {
					t.Fatalf("GetByID: %v", err)
				}
				e.closeAccount(t, a)
			}
			if err := e.svc.Prepare(t.Context()); err != nil {
				t.Fatalf("Prepare: %v", err)
			}
			read, err := e.svc.Scheduled.GetByID(t.Context(), st.ID)
			if err != nil {
				t.Fatalf("GetByID: %v", err)
			}
			if err := e.svc.Scheduled.Update(t.Context(), read.Clone()); (err == nil) != tc.keeps {
				t.Fatalf("Update of the row as it is: error = %v, want accepted = %v", err, tc.keeps)
			}

			repaired := read.Clone()
			tc.repair(repaired)
			cmds := []undo.Command{
				undo.NewEditScheduledTransactionCommand(e.svc.Scheduled, repaired),
				undo.NewDeleteScheduledTransactionCommand(e.svc.Scheduled, st.ID),
			}
			if !tc.completed {
				cmds = append(cmds, undo.NewSkipScheduledTransactionCommand(e.svc.Scheduled, st.ID))
			}
			before := tablesStateNoTimes(t, e.db)
			for _, cmd := range cmds {
				if err := cmd.Execute(t.Context()); err != nil {
					t.Fatalf("%T.Execute: %v", cmd, err)
				}
				if err := cmd.Undo(t.Context()); err != nil {
					t.Fatalf("%T.Undo: %v", cmd, err)
				}
				if after := tablesStateNoTimes(t, e.db); after != before {
					t.Fatalf("%T: the undo did not restore the row:\nbefore:\n%s\nafter:\n%s", cmd, before, after)
				}
			}
		})
	}
}
