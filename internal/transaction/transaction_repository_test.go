package transaction

import (
	"errors"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/types"
)

// TestRepository_UpdateStatus covers the narrow in-place status update used by
// reconcile-finish, the cleared/uncleared toggle, and un-reconcile. It must
// change only the status (and updated_at) and leave every other column intact.
func TestRepository_UpdateStatus(t *testing.T) {
	newTxn := func(t *testing.T) (*Repository, *Transaction) {
		t.Helper()
		database := createTestDB(t)
		accountRepo := account.NewRepository(database)
		txnRepo := NewRepository(database)

		now := time.Now()
		date := types.NewDate(now.Year(), now.Month(), now.Day())
		acct := account.NewAccount("Test Account", account.TypeChecking, "USD", types.ZeroMoney, date)
		if err := accountRepo.Create(t.Context(), acct); err != nil {
			t.Fatalf("Create account error = %v", err)
		}

		txn := NewTransactionFull(acct.ID, date, types.MustNewMoney("-42.50"), types.ID{}, types.ID{}, "grocery run")
		if err := txnRepo.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create transaction error = %v", err)
		}
		return txnRepo, txn
	}

	t.Run("changes status and leaves other fields intact", func(t *testing.T) {
		txnRepo, txn := newTxn(t)

		if err := txnRepo.UpdateStatus(t.Context(), txn.ID, StatusReconciled); err != nil {
			t.Fatalf("UpdateStatus() error = %v", err)
		}

		got, err := txnRepo.GetByID(t.Context(), txn.ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		if got.Status != StatusReconciled {
			t.Errorf("Status = %q, want %q", got.Status, StatusReconciled)
		}
		if !got.Amount.Equal(txn.Amount) {
			t.Errorf("Amount changed: got %s, want %s", got.Amount.String(), txn.Amount.String())
		}
		if got.Memo.String != "grocery run" {
			t.Errorf("Memo changed: got %q", got.Memo.String)
		}
		if !got.Date.Equal(txn.Date) {
			t.Errorf("Date changed: got %s, want %s", got.Date.String(), txn.Date.String())
		}
		if got.AccountID != txn.AccountID {
			t.Errorf("AccountID changed: got %v, want %v", got.AccountID, txn.AccountID)
		}
		if !got.UpdatedAt.Time().After(txn.UpdatedAt.Time()) && !got.UpdatedAt.Time().Equal(txn.UpdatedAt.Time()) {
			t.Errorf("UpdatedAt should advance: got %v, was %v", got.UpdatedAt.Time(), txn.UpdatedAt.Time())
		}
	})

	t.Run("round-trips through every status", func(t *testing.T) {
		txnRepo, txn := newTxn(t)
		for _, st := range []Status{StatusCleared, StatusReconciled, StatusUncleared} {
			if err := txnRepo.UpdateStatus(t.Context(), txn.ID, st); err != nil {
				t.Fatalf("UpdateStatus(%q) error = %v", st, err)
			}
			got, err := txnRepo.GetByID(t.Context(), txn.ID)
			if err != nil {
				t.Fatalf("GetByID() error = %v", err)
			}
			if got.Status != st {
				t.Errorf("Status = %q, want %q", got.Status, st)
			}
		}
	})

	t.Run("missing transaction returns NotFoundError", func(t *testing.T) {
		txnRepo, _ := newTxn(t)
		err := txnRepo.UpdateStatus(t.Context(), types.NewID(), StatusReconciled)
		if err == nil {
			t.Fatal("UpdateStatus() on missing id should error")
		}
		if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
			t.Errorf("error = %v, want NotFoundError", err)
		}
	})
}

// TestRepository_ListByIDs reads several rows in one query. An ID that names
// no row gives no row, an ID given twice gives its row once, and no ID gives
// no row and no error.
func TestRepository_ListByIDs(t *testing.T) {
	database := createTestDB(t)
	accountRepo := account.NewRepository(database)
	txnRepo := NewRepository(database)

	date := types.NewDate(2024, 1, 10)
	acct := account.NewAccount("Contoso Checking", account.TypeChecking, "USD", types.ZeroMoney, date)
	if err := accountRepo.Create(t.Context(), acct); err != nil {
		t.Fatalf("Create account error = %v", err)
	}
	var ids []types.ID
	for _, amount := range []string{"-10.00", "-20.00", "30.00"} {
		txn := NewTransaction(acct.ID, date, types.MustNewMoney(amount))
		if err := txnRepo.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create transaction error = %v", err)
		}
		ids = append(ids, txn.ID)
	}

	got, err := txnRepo.ListByIDs(t.Context(), []types.ID{ids[2], types.NewID(), ids[0], ids[2]})
	if err != nil {
		t.Fatalf("ListByIDs() error = %v", err)
	}
	gotIDs := make(map[types.ID]int)
	for _, txn := range got {
		gotIDs[txn.ID]++
	}
	if len(got) != 2 || gotIDs[ids[0]] != 1 || gotIDs[ids[2]] != 1 {
		t.Errorf("ListByIDs() = %v rows %v, want rows %s and %s once each", len(got), gotIDs, ids[0], ids[2])
	}

	none, err := txnRepo.ListByIDs(t.Context(), nil)
	if err != nil || len(none) != 0 {
		t.Errorf("ListByIDs(nil) = %v, %v; want no rows and no error", none, err)
	}
}
