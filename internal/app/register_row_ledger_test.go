package app

import (
	"errors"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// TestRegisterRow_LedgerRule checks the rule that HIGH-23 added to
// transaction.Service: a register row (a row of the transactions table) is
// not written in an account that keeps its rows on the investment ledger.
// The investment register and every balance of such an account read the
// investment ledger only, so the row showed nowhere; a manual add, an import
// and a posted schedule could write one.
//
// For every account type and each write of a new or edited row (Create,
// CreateWithSplits, and Update and UpdateWithSplits that move a row from a
// checking account), the write is refused with
// *transaction.NotRegularAccountError exactly when the type keeps its rows on
// the investment ledger, and a refusal writes nothing.
func TestRegisterRow_LedgerRule(t *testing.T) {
	for _, typ := range account.AllTypes() {
		for _, write := range []string{"Create", "CreateWithSplits", "Update", "UpdateWithSplits"} {
			t.Run(string(typ)+"/"+write, func(t *testing.T) {
				e := newCurrencyEnv(t)
				target := e.account(t, typ, "USD")
				checking := e.account(t, account.TypeChecking, "USD")

				row := transaction.NewTransaction(target.ID, curDate, types.MustNewMoney("-40.00"))
				splits := []*transaction.Split{transaction.NewSplit(row.ID, e.groceries.ID, types.MustNewMoney("-40.00"))}
				if write == "Update" || write == "UpdateWithSplits" {
					row.AccountID = checking.ID
					var err error
					if write == "Update" {
						row.SetCategory(e.groceries.ID)
						err = e.svc.Transaction.Create(t.Context(), row)
					} else {
						err = e.svc.Transaction.CreateWithSplits(t.Context(), row, splits)
					}
					if err != nil {
						t.Fatalf("setup: %v", err)
					}
					row.AccountID = target.ID
				}

				before := tablesState(t, e.db)
				var err error
				switch write {
				case "Create":
					err = e.svc.Transaction.Create(t.Context(), row)
				case "CreateWithSplits":
					err = e.svc.Transaction.CreateWithSplits(t.Context(), row, splits)
				case "Update":
					err = e.svc.Transaction.Update(t.Context(), row)
				default:
					err = e.svc.Transaction.UpdateWithSplits(t.Context(), row, splits)
				}

				if typ.IsInvestmentType() {
					if _, ok := errors.AsType[*transaction.NotRegularAccountError](err); !ok {
						t.Fatalf("%s in a %s account: error = %v, want *transaction.NotRegularAccountError", write, typ, err)
					}
					if after := tablesState(t, e.db); after != before {
						t.Fatalf("the refused %s wrote:\nbefore:\n%s\nafter:\n%s", write, before, after)
					}
					return
				}
				if err != nil {
					t.Fatalf("%s in a %s account: error = %v, want nil", write, typ, err)
				}
				stored, err := e.svc.Transaction.GetByID(t.Context(), row.ID)
				if err != nil {
					t.Fatalf("GetByID: %v", err)
				}
				if stored.AccountID != target.ID {
					t.Fatalf("the row is in account %s, want %s", stored.AccountID, target.ID)
				}
			})
		}
	}
}

// TestRegisterRow_LegacyRowInInvestmentAccount checks the way out for a
// register row that a file saved before HIGH-23 holds in an investment
// account (account.Service.Close refuses the account while it holds one, and
// says to delete or move the row). An edit that keeps the row there is
// refused; an edit that moves it to a register account is accepted, and so
// is the undo of that edit (Revert), which writes the row back as it was;
// the delete is accepted, and so is its undo (RecreateWithSplits).
func TestRegisterRow_LegacyRowInInvestmentAccount(t *testing.T) {
	e := newCurrencyEnv(t)
	inv := e.account(t, account.TypeInvestment, "USD")
	checking := e.account(t, account.TypeChecking, "USD")

	row := transaction.NewTransaction(inv.ID, curDate, types.MustNewMoney("-40.00"))
	if err := transaction.NewRepository(e.db).Create(t.Context(), row); err != nil {
		t.Fatalf("setup: %v", err)
	}
	read := func() *transaction.Transaction {
		t.Helper()
		got, err := e.svc.Transaction.GetByID(t.Context(), row.ID)
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		return got
	}

	edit := read()
	edit.SetMemo("still here")
	if _, ok := errors.AsType[*transaction.NotRegularAccountError](e.svc.Transaction.Update(t.Context(), edit)); !ok {
		t.Fatal("an edit that keeps the row in the investment account was not refused with *transaction.NotRegularAccountError")
	}

	legacy := read()
	moved := read()
	moved.AccountID = checking.ID
	if err := e.svc.Transaction.Update(t.Context(), moved); err != nil {
		t.Fatalf("an edit that moves the row to a register account: %v", err)
	}
	if err := e.svc.Transaction.Revert(t.Context(), legacy, nil); err != nil {
		t.Fatalf("the undo of the move (Revert): %v", err)
	}
	if got := read(); got.AccountID != inv.ID {
		t.Fatalf("after the undo the row is in %s, want the investment account", got.AccountID)
	}

	if err := e.svc.Transaction.Delete(t.Context(), row.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := e.svc.Transaction.RecreateWithSplits(t.Context(), legacy, nil, nil); err != nil {
		t.Fatalf("the undo of the delete (RecreateWithSplits): %v", err)
	}
	if got := read(); got.AccountID != inv.ID {
		t.Fatalf("after the undo the row is in %s, want the investment account", got.AccountID)
	}
}
