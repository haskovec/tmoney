package transaction

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/types"
)

// These tests pin CRIT-10: VoidTransaction on the counterpart of a split's
// transfer line used to zero and void that row only. The parent's split line
// still moved the old amount to the counterpart's account, so the pair no
// longer balanced, and a later edit of the parent wrote an amount back onto
// the void row. The void is now refused and writes nothing; the parent's void
// removes the counterpart with its splits.

// splitLedgerSnapshot renders every row of the given accounts and every split
// of the parent, so a test can show that a refused call wrote nothing.
func splitLedgerSnapshot(t *testing.T, svc *Service, parentID types.ID, accountIDs ...types.ID) string {
	t.Helper()
	var b strings.Builder
	for _, acctID := range accountIDs {
		txns, err := svc.ListByAccount(acctID)
		if err != nil {
			t.Fatalf("ListByAccount: %v", err)
		}
		for _, txn := range txns {
			fmt.Fprintf(&b, "txn %s acct=%s amount=%s status=%s memo=%q transfer=%v/%v\n",
				txn.ID, txn.AccountID, txn.Amount.String(), txn.Status, txn.Memo.String,
				txn.TransferID.Valid, txn.TransferID.ID)
		}
	}
	splits, err := svc.GetSplits(parentID)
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
				if err := f.svc.txnRepo.UpdateStatus(f.parentID, StatusReconciled); err != nil {
					t.Fatalf("UpdateStatus(reconciled): %v", err)
				}
			},
		},
		{
			name: "parent account closed",
			prepare: func(t *testing.T, f bankXferFixture) {
				parent, err := f.svc.GetByID(f.parentID)
				if err != nil {
					t.Fatalf("GetByID(parent): %v", err)
				}
				acct, err := f.accountRepo.GetByID(parent.AccountID)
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

			parent, err := f.svc.GetByID(f.parentID)
			if err != nil {
				t.Fatalf("GetByID(parent): %v", err)
			}
			before := splitLedgerSnapshot(t, f.svc, f.parentID, parent.AccountID, f.savingsID)

			err = f.svc.VoidTransaction(f.counterpartID)
			lineErr, ok := errors.AsType[*SplitLineCounterpartError](err)
			if !ok {
				t.Fatalf("VoidTransaction(counterpart) error = %T %v, want *SplitLineCounterpartError", err, err)
			}
			if lineErr.ID != f.counterpartID.String() {
				t.Errorf("error ID = %s, want the counterpart %s", lineErr.ID, f.counterpartID)
			}
			if lineErr.ParentID != f.parentID.String() {
				t.Errorf("error ParentID = %s, want the parent %s", lineErr.ParentID, f.parentID)
			}

			if after := splitLedgerSnapshot(t, f.svc, f.parentID, parent.AccountID, f.savingsID); after != before {
				t.Errorf("refused void changed the ledger\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}

// TestVoidTransaction_SplitLineCounterpart_ParentVoidRemovesIt shows the path
// the refusal names: the parent's void removes the counterpart, so no row is
// left that moves money to the other account.
func TestVoidTransaction_SplitLineCounterpart_ParentVoidRemovesIt(t *testing.T) {
	f := setupBankXfer(t)

	if err := f.svc.VoidTransaction(f.counterpartID); err == nil {
		t.Fatal("VoidTransaction(counterpart) succeeded, want a refusal")
	}
	if err := f.svc.VoidTransaction(f.parentID); err != nil {
		t.Fatalf("VoidTransaction(parent): %v", err)
	}

	parent, err := f.svc.GetByID(f.parentID)
	if err != nil {
		t.Fatalf("GetByID(parent): %v", err)
	}
	if !parent.IsVoid() || !parent.Amount.IsZero() {
		t.Errorf("parent status=%s amount=%s, want void at 0", parent.Status, parent.Amount.String())
	}
	if splits, _ := f.svc.GetSplits(f.parentID); len(splits) != 0 {
		t.Errorf("parent has %d splits after void, want 0", len(splits))
	}
	if n := accountTxnCount(t, f.svc, f.savingsID); n != 0 {
		t.Errorf("savings has %d transactions after the parent's void, want 0", n)
	}
}
