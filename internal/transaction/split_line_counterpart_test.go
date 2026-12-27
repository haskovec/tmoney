package transaction

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/types"
)

// These tests pin CRIT-10 and CRIT-15.
//
// CRIT-10: VoidTransaction on the counterpart of a split's transfer line used
// to zero and void that row only. The parent's split line still moved the old
// amount to the counterpart's account, so the pair no longer balanced, and a
// later edit of the parent wrote an amount back onto the void row.
//
// CRIT-15: Delete on such a counterpart removed the row and the parent's line,
// which left the parent's splits short of its amount. The undo of that delete
// wrote back the row but not the line, so the row had no other side.
//
// Both verbs now refuse the counterpart and write nothing; the parent's void or
// delete removes the counterpart with its splits.

// splitLedgerSnapshot renders every row of the given accounts and every split
// of the parent, so a test can show that a refused call wrote nothing.
func splitLedgerSnapshot(t *testing.T, svc *Service, parentID types.ID, accountIDs ...types.ID) string {
	t.Helper()
	var b strings.Builder
	for _, acctID := range accountIDs {
		txns, err := svc.ListByAccount(t.Context(), acctID)
		if err != nil {
			t.Fatalf("ListByAccount: %v", err)
		}
		for _, txn := range txns {
			fmt.Fprintf(&b, "txn %s acct=%s amount=%s status=%s memo=%q transfer=%v/%v\n",
				txn.ID, txn.AccountID, txn.Amount.String(), txn.Status, txn.Memo.String,
				txn.TransferID.Valid, txn.TransferID.ID)
		}
	}
	splits, err := svc.GetSplits(t.Context(), parentID)
	if err != nil {
		t.Fatalf("GetSplits: %v", err)
	}
	for _, s := range splits {
		fmt.Fprintf(&b, "split %s amount=%s category=%s target=%v/%v transfer=%v/%v\n",
			s.ID, s.Amount.String(), s.CategoryID,
			s.TransferAccountID.Valid, s.TransferAccountID.ID,
			s.TransferID.Valid, s.TransferID.ID)
	}
	return b.String()
}

func TestVoidTransaction_SplitLineCounterpart_Refused(t *testing.T) {
	assertSplitLineCounterpartRefused(t, "VoidTransaction", (*Service).VoidTransaction)
}

func TestDelete_SplitLineCounterpart_Refused(t *testing.T) {
	assertSplitLineCounterpartRefused(t, "Delete", (*Service).Delete)
}

// assertSplitLineCounterpartRefused gives verb the counterpart of a split's
// transfer line, with the parent open, reconciled, and in a closed account. The
// verb must refuse with SplitLineCounterpartError, which names the row and the
// parent, and must write nothing.
func assertSplitLineCounterpartRefused(t *testing.T, name string, verb func(*Service, context.Context, types.ID) error) {
	t.Helper()
	tests := []struct {
		name string
		// prepare puts the parent in the state under test.
		prepare func(t *testing.T, f bankXferFixture)
	}{
		{
			name:    "open parent",
			prepare: func(*testing.T, bankXferFixture) {},
		},
		{
			name: "reconciled parent",
			prepare: func(t *testing.T, f bankXferFixture) {
				if err := f.svc.txnRepo.UpdateStatus(t.Context(), f.parentID, StatusReconciled); err != nil {
					t.Fatalf("UpdateStatus(reconciled): %v", err)
				}
			},
		},
		{
			name: "parent account closed",
			prepare: func(t *testing.T, f bankXferFixture) {
				parent, err := f.svc.GetByID(t.Context(), f.parentID)
				if err != nil {
					t.Fatalf("GetByID(parent): %v", err)
				}
				acct, err := f.accountRepo.GetByID(t.Context(), parent.AccountID)
				if err != nil {
					t.Fatalf("GetByID(parent account): %v", err)
				}
				closeTestAccount(t, f.accountRepo, acct)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := setupBankXfer(t)
			tt.prepare(t, f)

			parent, err := f.svc.GetByID(t.Context(), f.parentID)
			if err != nil {
				t.Fatalf("GetByID(parent): %v", err)
			}
			before := splitLedgerSnapshot(t, f.svc, f.parentID, parent.AccountID, f.savingsID)

			err = verb(f.svc, t.Context(), f.counterpartID)
			lineErr, ok := errors.AsType[*SplitLineCounterpartError](err)
			if !ok {
				t.Fatalf("%s(counterpart) error = %T %v, want *SplitLineCounterpartError", name, err, err)
			}
			if lineErr.ID != f.counterpartID.String() {
				t.Errorf("error ID = %s, want the counterpart %s", lineErr.ID, f.counterpartID)
			}
			if lineErr.ParentID != f.parentID.String() {
				t.Errorf("error ParentID = %s, want the parent %s", lineErr.ParentID, f.parentID)
			}

			if after := splitLedgerSnapshot(t, f.svc, f.parentID, parent.AccountID, f.savingsID); after != before {
				t.Errorf("refused %s changed the ledger\nbefore:\n%s\nafter:\n%s", name, before, after)
			}
		})
	}
}

// TestVoidTransaction_SplitLineCounterpart_ParentVoidRemovesIt shows the path
// the refusal names: the parent's void removes the counterpart, so no row is
// left that moves money to the other account.
func TestVoidTransaction_SplitLineCounterpart_ParentVoidRemovesIt(t *testing.T) {
	f := setupBankXfer(t)

	if err := f.svc.VoidTransaction(t.Context(), f.counterpartID); err == nil {
		t.Fatal("VoidTransaction(counterpart) succeeded, want a refusal")
	}
	if err := f.svc.VoidTransaction(t.Context(), f.parentID); err != nil {
		t.Fatalf("VoidTransaction(parent): %v", err)
	}

	parent, err := f.svc.GetByID(t.Context(), f.parentID)
	if err != nil {
		t.Fatalf("GetByID(parent): %v", err)
	}
	if !parent.IsVoid() || !parent.Amount.IsZero() {
		t.Errorf("parent status=%s amount=%s, want void at 0", parent.Status, parent.Amount.String())
	}
	if splits, _ := f.svc.GetSplits(t.Context(), f.parentID); len(splits) != 0 {
		t.Errorf("parent has %d splits after void, want 0", len(splits))
	}
	if n := accountTxnCount(t, f.svc, f.savingsID); n != 0 {
		t.Errorf("savings has %d transactions after the parent's void, want 0", n)
	}
}

// TestDelete_SplitLineCounterpart_ParentDeleteRemovesIt shows the delete the
// refusal names: the parent's delete removes its splits and the counterpart, so
// no row is left that moves money to the other account.
func TestDelete_SplitLineCounterpart_ParentDeleteRemovesIt(t *testing.T) {
	f := setupBankXfer(t)

	if err := f.svc.Delete(t.Context(), f.counterpartID); err == nil {
		t.Fatal("Delete(counterpart) succeeded, want a refusal")
	}
	if err := f.svc.Delete(t.Context(), f.parentID); err != nil {
		t.Fatalf("Delete(parent): %v", err)
	}

	if _, err := f.svc.GetByID(t.Context(), f.parentID); err == nil {
		t.Error("GetByID(parent) succeeded after the delete, want not found")
	}
	if splits, _ := f.svc.GetSplits(t.Context(), f.parentID); len(splits) != 0 {
		t.Errorf("parent has %d splits after delete, want 0", len(splits))
	}
	if n := accountTxnCount(t, f.svc, f.savingsID); n != 0 {
		t.Errorf("savings has %d transactions after the parent's delete, want 0", n)
	}
}

// TestSplitLineParents pins the read a register uses to refuse a void or a
// delete of a counterpart before it asks: each transfer line is listed under
// the account that holds its counterpart, keyed by its transfer_id, on either
// ledger, and nowhere else.
func TestSplitLineParents(t *testing.T) {
	svc, accountRepo, _, categoryRepo := createTestServiceWithAdapter(t)
	checking := createTestAccount(t, accountRepo, "Checking")
	savings := createTestAccount(t, accountRepo, "Savings")
	ira := createTestAccountOfType(t, accountRepo, "Rollover IRA", account.TypeInvestment)

	salary := category.NewCategory("Salary", category.TypeIncome)
	if err := categoryRepo.Create(t.Context(), salary); err != nil {
		t.Fatalf("create category: %v", err)
	}

	date := types.NewDate(2026, time.March, 13)
	parent := NewTransaction(checking.ID, date, types.MustNewMoney("700.00"))
	splits := []*Split{
		NewSplit(parent.ID, salary.ID, types.MustNewMoney("1000.00")),
		makeTransferLineSplit(parent.ID, savings.ID, types.MustNewMoney("-100.00")),
		makeTransferLineSplit(parent.ID, ira.ID, types.MustNewMoney("-200.00")),
	}
	if err := svc.CreateWithSplits(t.Context(), parent, splits); err != nil {
		t.Fatalf("CreateWithSplits: %v", err)
	}

	saved, err := svc.GetSplits(t.Context(), parent.ID)
	if err != nil {
		t.Fatalf("GetSplits: %v", err)
	}
	lineTo := map[types.ID]types.ID{} // target account -> transfer_id
	for _, s := range saved {
		if s.TransferAccountID.Valid {
			lineTo[s.TransferAccountID.ID] = s.TransferID.ID
		}
	}

	want := SplitLineParent{TransactionID: parent.ID, AccountID: checking.ID, AccountName: "Checking", Date: date}
	for _, target := range []*account.Account{savings, ira} {
		got, err := svc.SplitLineParents(t.Context(), target.ID)
		if err != nil {
			t.Fatalf("SplitLineParents(%s): %v", target.Name, err)
		}
		if len(got) != 1 {
			t.Fatalf("SplitLineParents(%s) has %d entries, want 1: %v", target.Name, len(got), got)
		}
		if p, ok := got[lineTo[target.ID]]; !ok || p != want {
			t.Errorf("SplitLineParents(%s)[line] = %+v, %v; want %+v", target.Name, p, ok, want)
		}
	}

	// The parent's own account holds no counterpart.
	got, err := svc.SplitLineParents(t.Context(), checking.ID)
	if err != nil {
		t.Fatalf("SplitLineParents(Checking): %v", err)
	}
	if len(got) != 0 {
		t.Errorf("SplitLineParents(Checking) = %v, want none", got)
	}
}
