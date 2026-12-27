package transaction

import (
	"errors"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/types"
)

// =============================================================================
// Split CRUD Tests
// =============================================================================

// readSplit reads a split back through ListByTransaction, the read the service
// uses, and fails the test when the split is not stored.
func readSplit(t *testing.T, repo *SplitRepository, split *Split) *Split {
	t.Helper()
	splits, err := repo.ListByTransaction(t.Context(), split.TransactionID)
	if err != nil {
		t.Fatalf("ListByTransaction() error = %v", err)
	}
	for _, s := range splits {
		if s.ID == split.ID {
			return s
		}
	}
	t.Fatalf("split %s is not stored", split.ID)
	return nil
}

// splitsSumTo reports whether the stored splits of txn sum to its amount.
func splitsSumTo(t *testing.T, repo *SplitRepository, txn *Transaction) bool {
	t.Helper()
	splits, err := repo.ListByTransaction(t.Context(), txn.ID)
	if err != nil {
		t.Fatalf("ListByTransaction() error = %v", err)
	}
	total := types.ZeroMoney
	for _, s := range splits {
		total = total.Add(s.Amount)
	}
	return total.Equal(txn.Amount)
}

func TestSplitRepository_Create(t *testing.T) {
	t.Run("creates valid split", func(t *testing.T) {
		database := createTestDB(t)
		splitRepo := NewSplitRepository(database)
		accountRepo := account.NewRepository(database)
		txnRepo := NewRepository(database)
		categoryRepo := category.NewRepository(database)

		// Create account
		now := time.Now()
		acct := account.NewAccount("Test Account", account.TypeChecking, "USD",
			types.ZeroMoney, types.NewDate(now.Year(), now.Month(), now.Day()))
		if err := accountRepo.Create(t.Context(), acct); err != nil {
			t.Fatalf("Create account error = %v", err)
		}

		// Create category
		cat := category.NewCategory("Groceries", category.TypeExpense)
		if err := categoryRepo.Create(t.Context(), cat); err != nil {
			t.Fatalf("Create category error = %v", err)
		}

		// Create transaction
		txn := NewTransaction(acct.ID, types.NewDate(now.Year(), now.Month(), now.Day()), types.MustNewMoney("-100.00"))
		if err := txnRepo.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create transaction error = %v", err)
		}

		// Create split
		split := NewSplit(txn.ID, cat.ID, types.MustNewMoney("-100.00"))
		err := splitRepo.Create(t.Context(), split)
		if err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		// Verify it was created
		retrieved := readSplit(t, splitRepo, split)
		if retrieved.TransactionID != txn.ID {
			t.Errorf("Expected transaction ID %v, got %v", txn.ID, retrieved.TransactionID)
		}
		if retrieved.CategoryID != cat.ID {
			t.Errorf("Expected category ID %v, got %v", cat.ID, retrieved.CategoryID)
		}
		if !retrieved.Amount.Equal(types.MustNewMoney("-100.00")) {
			t.Errorf("Expected amount -100.00, got %s", retrieved.Amount.String())
		}
	})

	t.Run("creates split with memo", func(t *testing.T) {
		database := createTestDB(t)
		splitRepo := NewSplitRepository(database)
		accountRepo := account.NewRepository(database)
		txnRepo := NewRepository(database)
		categoryRepo := category.NewRepository(database)

		// Create dependencies
		now := time.Now()
		acct := account.NewAccount("Test Account", account.TypeChecking, "USD",
			types.ZeroMoney, types.NewDate(now.Year(), now.Month(), now.Day()))
		if err := accountRepo.Create(t.Context(), acct); err != nil {
			t.Fatalf("Create account error = %v", err)
		}

		cat := category.NewCategory("Food", category.TypeExpense)
		if err := categoryRepo.Create(t.Context(), cat); err != nil {
			t.Fatalf("Create category error = %v", err)
		}

		txn := NewTransaction(acct.ID, types.NewDate(now.Year(), now.Month(), now.Day()), types.MustNewMoney("-50.00"))
		if err := txnRepo.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create transaction error = %v", err)
		}

		// Create split with memo
		split := NewSplitWithMemo(txn.ID, cat.ID, types.MustNewMoney("-50.00"), "Lunch items")
		err := splitRepo.Create(t.Context(), split)
		if err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		retrieved := readSplit(t, splitRepo, split)
		if !retrieved.Memo.Valid || retrieved.Memo.String != "Lunch items" {
			t.Error("Expected memo to be set")
		}
	})

	t.Run("rejects split for non-existent transaction", func(t *testing.T) {
		database := createTestDB(t)
		splitRepo := NewSplitRepository(database)
		categoryRepo := category.NewRepository(database)

		// Create category
		cat := category.NewCategory("Test", category.TypeExpense)
		if err := categoryRepo.Create(t.Context(), cat); err != nil {
			t.Fatalf("Create category error = %v", err)
		}

		fakeTransactionID := types.NewID()
		split := NewSplit(fakeTransactionID, cat.ID, types.MustNewMoney("-50.00"))
		err := splitRepo.Create(t.Context(), split)
		if err == nil {
			t.Error("Create() expected error for non-existent transaction")
		}
		if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
			t.Errorf("Expected NotFoundError, got %T: %v", err, err)
		}
	})

	t.Run("rejects split for non-existent category", func(t *testing.T) {
		database := createTestDB(t)
		splitRepo := NewSplitRepository(database)
		accountRepo := account.NewRepository(database)
		txnRepo := NewRepository(database)

		// Create account and transaction
		now := time.Now()
		acct := account.NewAccount("Test Account", account.TypeChecking, "USD",
			types.ZeroMoney, types.NewDate(now.Year(), now.Month(), now.Day()))
		if err := accountRepo.Create(t.Context(), acct); err != nil {
			t.Fatalf("Create account error = %v", err)
		}

		txn := NewTransaction(acct.ID, types.NewDate(now.Year(), now.Month(), now.Day()), types.MustNewMoney("-50.00"))
		if err := txnRepo.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create transaction error = %v", err)
		}

		fakeCategoryID := types.NewID()
		split := NewSplit(txn.ID, fakeCategoryID, types.MustNewMoney("-50.00"))
		err := splitRepo.Create(t.Context(), split)
		if err == nil {
			t.Error("Create() expected error for non-existent category")
		}
		if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
			t.Errorf("Expected NotFoundError, got %T: %v", err, err)
		}
	})

	t.Run("creates a categorized transfer split (both category and transfer set)", func(t *testing.T) {
		database := createTestDB(t)
		splitRepo := NewSplitRepository(database)
		accountRepo := account.NewRepository(database)
		txnRepo := NewRepository(database)
		categoryRepo := category.NewRepository(database)

		now := time.Now()
		today := types.NewDate(now.Year(), now.Month(), now.Day())
		acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.ZeroMoney, today)
		if err := accountRepo.Create(t.Context(), acct); err != nil {
			t.Fatalf("Create account error = %v", err)
		}
		target := account.NewAccount("Savings", account.TypeSavings, "USD", types.ZeroMoney, today)
		if err := accountRepo.Create(t.Context(), target); err != nil {
			t.Fatalf("Create target account error = %v", err)
		}
		cat := category.NewCategory("Loan Principal", category.TypeExpense)
		if err := categoryRepo.Create(t.Context(), cat); err != nil {
			t.Fatalf("Create category error = %v", err)
		}
		txn := NewTransaction(acct.ID, today, types.MustNewMoney("-100.00"))
		if err := txnRepo.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create transaction error = %v", err)
		}

		split := NewSplit(txn.ID, cat.ID, types.MustNewMoney("-100.00"))
		split.TransferAccountID = types.NullableID{ID: target.ID, Valid: true}
		split.TransferID = types.NullableID{ID: types.NewID(), Valid: true}
		if err := splitRepo.Create(t.Context(), split); err != nil {
			t.Fatalf("Create() categorized transfer split error = %v", err)
		}

		retrieved := readSplit(t, splitRepo, split)
		if retrieved.CategoryID != cat.ID {
			t.Errorf("Expected category ID %v, got %v", cat.ID, retrieved.CategoryID)
		}
		if !retrieved.TransferAccountID.Valid || retrieved.TransferAccountID.ID != target.ID {
			t.Errorf("Expected transfer account %v, got %+v", target.ID, retrieved.TransferAccountID)
		}
	})

	t.Run("rejects a categorized transfer split whose category does not exist", func(t *testing.T) {
		// Pins the migration-029 verifyReferences fall-through: with the
		// transfer account set, the category check must still run (the old
		// code short-circuited past it, letting a bad category_id reach the DB
		// FK as a raw error instead of a clean NotFoundError).
		database := createTestDB(t)
		splitRepo := NewSplitRepository(database)
		accountRepo := account.NewRepository(database)
		txnRepo := NewRepository(database)

		now := time.Now()
		today := types.NewDate(now.Year(), now.Month(), now.Day())
		acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.ZeroMoney, today)
		if err := accountRepo.Create(t.Context(), acct); err != nil {
			t.Fatalf("Create account error = %v", err)
		}
		target := account.NewAccount("Savings", account.TypeSavings, "USD", types.ZeroMoney, today)
		if err := accountRepo.Create(t.Context(), target); err != nil {
			t.Fatalf("Create target account error = %v", err)
		}
		txn := NewTransaction(acct.ID, today, types.MustNewMoney("-100.00"))
		if err := txnRepo.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create transaction error = %v", err)
		}

		split := NewSplit(txn.ID, types.NewID(), types.MustNewMoney("-100.00"))
		split.TransferAccountID = types.NullableID{ID: target.ID, Valid: true}
		split.TransferID = types.NullableID{ID: types.NewID(), Valid: true}
		err := splitRepo.Create(t.Context(), split)
		if err == nil {
			t.Fatal("Create() expected error for categorized transfer with non-existent category")
		}
		if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
			t.Errorf("Expected NotFoundError (category), got %T: %v", err, err)
		}
	})
}

func TestSplitRepository_ListByTransaction(t *testing.T) {
	t.Run("returns empty list for transaction without splits", func(t *testing.T) {
		database := createTestDB(t)
		splitRepo := NewSplitRepository(database)
		accountRepo := account.NewRepository(database)
		txnRepo := NewRepository(database)

		// Create account and transaction
		now := time.Now()
		acct := account.NewAccount("Test Account", account.TypeChecking, "USD",
			types.ZeroMoney, types.NewDate(now.Year(), now.Month(), now.Day()))
		if err := accountRepo.Create(t.Context(), acct); err != nil {
			t.Fatalf("Create account error = %v", err)
		}

		txn := NewTransaction(acct.ID, types.NewDate(now.Year(), now.Month(), now.Day()), types.MustNewMoney("-100.00"))
		if err := txnRepo.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create transaction error = %v", err)
		}

		splits, err := splitRepo.ListByTransaction(t.Context(), txn.ID)
		if err != nil {
			t.Fatalf("ListByTransaction() error = %v", err)
		}
		if len(splits) != 0 {
			t.Errorf("Expected 0 splits, got %d", len(splits))
		}
	})

	t.Run("returns all splits for transaction", func(t *testing.T) {
		database := createTestDB(t)
		splitRepo := NewSplitRepository(database)
		accountRepo := account.NewRepository(database)
		txnRepo := NewRepository(database)
		categoryRepo := category.NewRepository(database)

		// Create dependencies
		now := time.Now()
		acct := account.NewAccount("Test Account", account.TypeChecking, "USD",
			types.ZeroMoney, types.NewDate(now.Year(), now.Month(), now.Day()))
		if err := accountRepo.Create(t.Context(), acct); err != nil {
			t.Fatalf("Create account error = %v", err)
		}

		category1 := category.NewCategory("Groceries", category.TypeExpense)
		category2 := category.NewCategory("Household", category.TypeExpense)
		if err := categoryRepo.Create(t.Context(), category1); err != nil {
			t.Fatalf("Create category1 error = %v", err)
		}
		if err := categoryRepo.Create(t.Context(), category2); err != nil {
			t.Fatalf("Create category2 error = %v", err)
		}

		txn := NewTransaction(acct.ID, types.NewDate(now.Year(), now.Month(), now.Day()), types.MustNewMoney("-150.00"))
		if err := txnRepo.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create transaction error = %v", err)
		}

		// Create splits
		split1 := NewSplit(txn.ID, category1.ID, types.MustNewMoney("-120.00"))
		split2 := NewSplit(txn.ID, category2.ID, types.MustNewMoney("-30.00"))
		if err := splitRepo.Create(t.Context(), split1); err != nil {
			t.Fatalf("Create split1 error = %v", err)
		}
		if err := splitRepo.Create(t.Context(), split2); err != nil {
			t.Fatalf("Create split2 error = %v", err)
		}

		splits, err := splitRepo.ListByTransaction(t.Context(), txn.ID)
		if err != nil {
			t.Fatalf("ListByTransaction() error = %v", err)
		}
		if len(splits) != 2 {
			t.Errorf("Expected 2 splits, got %d", len(splits))
		}
	})

	t.Run("does not return splits from other transactions", func(t *testing.T) {
		database := createTestDB(t)
		splitRepo := NewSplitRepository(database)
		accountRepo := account.NewRepository(database)
		txnRepo := NewRepository(database)
		categoryRepo := category.NewRepository(database)

		// Create dependencies
		now := time.Now()
		acct := account.NewAccount("Test Account", account.TypeChecking, "USD",
			types.ZeroMoney, types.NewDate(now.Year(), now.Month(), now.Day()))
		if err := accountRepo.Create(t.Context(), acct); err != nil {
			t.Fatalf("Create account error = %v", err)
		}

		cat := category.NewCategory("Test", category.TypeExpense)
		if err := categoryRepo.Create(t.Context(), cat); err != nil {
			t.Fatalf("Create category error = %v", err)
		}

		txn1 := NewTransaction(acct.ID, types.NewDate(now.Year(), now.Month(), now.Day()), types.MustNewMoney("-100.00"))
		txn2 := NewTransaction(acct.ID, types.NewDate(now.Year(), now.Month(), now.Day()), types.MustNewMoney("-200.00"))
		if err := txnRepo.Create(t.Context(), txn1); err != nil {
			t.Fatalf("Create txn1 error = %v", err)
		}
		if err := txnRepo.Create(t.Context(), txn2); err != nil {
			t.Fatalf("Create txn2 error = %v", err)
		}

		// Create splits for both transactions
		split1 := NewSplit(txn1.ID, cat.ID, types.MustNewMoney("-100.00"))
		split2 := NewSplit(txn2.ID, cat.ID, types.MustNewMoney("-200.00"))
		if err := splitRepo.Create(t.Context(), split1); err != nil {
			t.Fatalf("Create split1 error = %v", err)
		}
		if err := splitRepo.Create(t.Context(), split2); err != nil {
			t.Fatalf("Create split2 error = %v", err)
		}

		// List splits for txn1 only
		splits, err := splitRepo.ListByTransaction(t.Context(), txn1.ID)
		if err != nil {
			t.Fatalf("ListByTransaction() error = %v", err)
		}
		if len(splits) != 1 {
			t.Errorf("Expected 1 split, got %d", len(splits))
		}
		if splits[0].TransactionID != txn1.ID {
			t.Errorf("Expected transaction ID %v, got %v", txn1.ID, splits[0].TransactionID)
		}
	})
}

func TestSplitRepository_Update(t *testing.T) {
	t.Run("updates existing split", func(t *testing.T) {
		database := createTestDB(t)
		splitRepo := NewSplitRepository(database)
		accountRepo := account.NewRepository(database)
		txnRepo := NewRepository(database)
		categoryRepo := category.NewRepository(database)

		// Create dependencies
		now := time.Now()
		acct := account.NewAccount("Test Account", account.TypeChecking, "USD",
			types.ZeroMoney, types.NewDate(now.Year(), now.Month(), now.Day()))
		if err := accountRepo.Create(t.Context(), acct); err != nil {
			t.Fatalf("Create account error = %v", err)
		}

		category1 := category.NewCategory("Original", category.TypeExpense)
		category2 := category.NewCategory("Updated", category.TypeExpense)
		if err := categoryRepo.Create(t.Context(), category1); err != nil {
			t.Fatalf("Create category1 error = %v", err)
		}
		if err := categoryRepo.Create(t.Context(), category2); err != nil {
			t.Fatalf("Create category2 error = %v", err)
		}

		txn := NewTransaction(acct.ID, types.NewDate(now.Year(), now.Month(), now.Day()), types.MustNewMoney("-100.00"))
		if err := txnRepo.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create transaction error = %v", err)
		}

		split := NewSplit(txn.ID, category1.ID, types.MustNewMoney("-100.00"))
		if err := splitRepo.Create(t.Context(), split); err != nil {
			t.Fatalf("Create split error = %v", err)
		}

		// Update split
		split.CategoryID = category2.ID
		split.Amount = types.MustNewMoney("-80.00")
		split.SetMemo("Updated memo")
		if err := splitRepo.Update(t.Context(), split); err != nil {
			t.Fatalf("Update() error = %v", err)
		}

		retrieved := readSplit(t, splitRepo, split)
		if retrieved.CategoryID != category2.ID {
			t.Errorf("Expected category ID %v, got %v", category2.ID, retrieved.CategoryID)
		}
		if !retrieved.Amount.Equal(types.MustNewMoney("-80.00")) {
			t.Errorf("Expected amount -80.00, got %s", retrieved.Amount.String())
		}
		if !retrieved.Memo.Valid || retrieved.Memo.String != "Updated memo" {
			t.Error("Expected memo to be updated")
		}
	})

	t.Run("returns NotFoundError for non-existent split", func(t *testing.T) {
		database := createTestDB(t)
		splitRepo := NewSplitRepository(database)
		accountRepo := account.NewRepository(database)
		txnRepo := NewRepository(database)
		categoryRepo := category.NewRepository(database)

		// Create dependencies for valid transaction and category references
		now := time.Now()
		acct := account.NewAccount("Test Account", account.TypeChecking, "USD",
			types.ZeroMoney, types.NewDate(now.Year(), now.Month(), now.Day()))
		if err := accountRepo.Create(t.Context(), acct); err != nil {
			t.Fatalf("Create account error = %v", err)
		}

		cat := category.NewCategory("Test", category.TypeExpense)
		if err := categoryRepo.Create(t.Context(), cat); err != nil {
			t.Fatalf("Create category error = %v", err)
		}

		txn := NewTransaction(acct.ID, types.NewDate(now.Year(), now.Month(), now.Day()), types.MustNewMoney("-50.00"))
		if err := txnRepo.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create transaction error = %v", err)
		}

		split := NewSplit(txn.ID, cat.ID, types.MustNewMoney("-50.00"))
		// Don't create the split, just try to update it
		err := splitRepo.Update(t.Context(), split)
		if err == nil {
			t.Error("Update() expected error for non-existent split")
		}
		if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
			t.Errorf("Expected NotFoundError, got %T: %v", err, err)
		}
	})

	t.Run("rejects update with non-existent category", func(t *testing.T) {
		database := createTestDB(t)
		splitRepo := NewSplitRepository(database)
		accountRepo := account.NewRepository(database)
		txnRepo := NewRepository(database)
		categoryRepo := category.NewRepository(database)

		// Create dependencies
		now := time.Now()
		acct := account.NewAccount("Test Account", account.TypeChecking, "USD",
			types.ZeroMoney, types.NewDate(now.Year(), now.Month(), now.Day()))
		if err := accountRepo.Create(t.Context(), acct); err != nil {
			t.Fatalf("Create account error = %v", err)
		}

		cat := category.NewCategory("Test", category.TypeExpense)
		if err := categoryRepo.Create(t.Context(), cat); err != nil {
			t.Fatalf("Create category error = %v", err)
		}

		txn := NewTransaction(acct.ID, types.NewDate(now.Year(), now.Month(), now.Day()), types.MustNewMoney("-50.00"))
		if err := txnRepo.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create transaction error = %v", err)
		}

		split := NewSplit(txn.ID, cat.ID, types.MustNewMoney("-50.00"))
		if err := splitRepo.Create(t.Context(), split); err != nil {
			t.Fatalf("Create split error = %v", err)
		}

		// Try to update with non-existent category
		split.CategoryID = types.NewID()
		err := splitRepo.Update(t.Context(), split)
		if err == nil {
			t.Error("Update() expected error for non-existent category")
		}
		if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
			t.Errorf("Expected NotFoundError, got %T: %v", err, err)
		}
	})
}

func TestSplitRepository_Delete(t *testing.T) {
	t.Run("deletes existing split", func(t *testing.T) {
		database := createTestDB(t)
		splitRepo := NewSplitRepository(database)
		accountRepo := account.NewRepository(database)
		txnRepo := NewRepository(database)
		categoryRepo := category.NewRepository(database)

		// Create dependencies
		now := time.Now()
		acct := account.NewAccount("Test Account", account.TypeChecking, "USD",
			types.ZeroMoney, types.NewDate(now.Year(), now.Month(), now.Day()))
		if err := accountRepo.Create(t.Context(), acct); err != nil {
			t.Fatalf("Create account error = %v", err)
		}

		cat := category.NewCategory("Test", category.TypeExpense)
		if err := categoryRepo.Create(t.Context(), cat); err != nil {
			t.Fatalf("Create category error = %v", err)
		}

		txn := NewTransaction(acct.ID, types.NewDate(now.Year(), now.Month(), now.Day()), types.MustNewMoney("-100.00"))
		if err := txnRepo.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create transaction error = %v", err)
		}

		split := NewSplit(txn.ID, cat.ID, types.MustNewMoney("-100.00"))
		if err := splitRepo.Create(t.Context(), split); err != nil {
			t.Fatalf("Create split error = %v", err)
		}

		if err := splitRepo.Delete(t.Context(), split.ID); err != nil {
			t.Fatalf("Delete() error = %v", err)
		}

		remaining, err := splitRepo.ListByTransaction(t.Context(), split.TransactionID)
		if err != nil {
			t.Fatalf("ListByTransaction() error = %v", err)
		}
		for _, r := range remaining {
			if r.ID == split.ID {
				t.Error("split still stored after delete")
			}
		}
	})

	t.Run("returns NotFoundError for non-existent split", func(t *testing.T) {
		database := createTestDB(t)
		splitRepo := NewSplitRepository(database)

		fakeID := types.NewID()
		err := splitRepo.Delete(t.Context(), fakeID)
		if err == nil {
			t.Error("Delete() expected error for non-existent split")
		}
		if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
			t.Errorf("Expected NotFoundError, got %T: %v", err, err)
		}
	})
}

func TestSplitRepository_DeleteByTransaction(t *testing.T) {
	t.Run("deletes all splits for transaction", func(t *testing.T) {
		database := createTestDB(t)
		splitRepo := NewSplitRepository(database)
		accountRepo := account.NewRepository(database)
		txnRepo := NewRepository(database)
		categoryRepo := category.NewRepository(database)

		// Create dependencies
		now := time.Now()
		acct := account.NewAccount("Test Account", account.TypeChecking, "USD",
			types.ZeroMoney, types.NewDate(now.Year(), now.Month(), now.Day()))
		if err := accountRepo.Create(t.Context(), acct); err != nil {
			t.Fatalf("Create account error = %v", err)
		}

		category1 := category.NewCategory("Cat1", category.TypeExpense)
		category2 := category.NewCategory("Cat2", category.TypeExpense)
		if err := categoryRepo.Create(t.Context(), category1); err != nil {
			t.Fatalf("Create category1 error = %v", err)
		}
		if err := categoryRepo.Create(t.Context(), category2); err != nil {
			t.Fatalf("Create category2 error = %v", err)
		}

		txn := NewTransaction(acct.ID, types.NewDate(now.Year(), now.Month(), now.Day()), types.MustNewMoney("-150.00"))
		if err := txnRepo.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create transaction error = %v", err)
		}

		// Create multiple splits
		split1 := NewSplit(txn.ID, category1.ID, types.MustNewMoney("-100.00"))
		split2 := NewSplit(txn.ID, category2.ID, types.MustNewMoney("-50.00"))
		if err := splitRepo.Create(t.Context(), split1); err != nil {
			t.Fatalf("Create split1 error = %v", err)
		}
		if err := splitRepo.Create(t.Context(), split2); err != nil {
			t.Fatalf("Create split2 error = %v", err)
		}

		count, err := splitRepo.DeleteByTransaction(t.Context(), txn.ID)
		if err != nil {
			t.Fatalf("DeleteByTransaction() error = %v", err)
		}
		if count != 2 {
			t.Errorf("Expected 2 deleted, got %d", count)
		}

		// Verify splits are deleted
		splits, err := splitRepo.ListByTransaction(t.Context(), txn.ID)
		if err != nil {
			t.Fatalf("ListByTransaction() error = %v", err)
		}
		if len(splits) != 0 {
			t.Errorf("Expected 0 splits after delete, got %d", len(splits))
		}
	})

	t.Run("returns zero for transaction without splits", func(t *testing.T) {
		database := createTestDB(t)
		splitRepo := NewSplitRepository(database)
		accountRepo := account.NewRepository(database)
		txnRepo := NewRepository(database)

		// Create account and transaction
		now := time.Now()
		acct := account.NewAccount("Test Account", account.TypeChecking, "USD",
			types.ZeroMoney, types.NewDate(now.Year(), now.Month(), now.Day()))
		if err := accountRepo.Create(t.Context(), acct); err != nil {
			t.Fatalf("Create account error = %v", err)
		}

		txn := NewTransaction(acct.ID, types.NewDate(now.Year(), now.Month(), now.Day()), types.MustNewMoney("-100.00"))
		if err := txnRepo.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create transaction error = %v", err)
		}

		count, err := splitRepo.DeleteByTransaction(t.Context(), txn.ID)
		if err != nil {
			t.Fatalf("DeleteByTransaction() error = %v", err)
		}
		if count != 0 {
			t.Errorf("Expected 0 deleted, got %d", count)
		}
	})
}

// =============================================================================
// Count and Total Tests
// =============================================================================

func TestSplitRepository_CountByTransaction(t *testing.T) {
	t.Run("counts splits for transaction", func(t *testing.T) {
		database := createTestDB(t)
		splitRepo := NewSplitRepository(database)
		accountRepo := account.NewRepository(database)
		txnRepo := NewRepository(database)
		categoryRepo := category.NewRepository(database)

		// Create dependencies
		now := time.Now()
		acct := account.NewAccount("Test Account", account.TypeChecking, "USD",
			types.ZeroMoney, types.NewDate(now.Year(), now.Month(), now.Day()))
		if err := accountRepo.Create(t.Context(), acct); err != nil {
			t.Fatalf("Create account error = %v", err)
		}

		cat := category.NewCategory("Test", category.TypeExpense)
		if err := categoryRepo.Create(t.Context(), cat); err != nil {
			t.Fatalf("Create category error = %v", err)
		}

		txn := NewTransaction(acct.ID, types.NewDate(now.Year(), now.Month(), now.Day()), types.MustNewMoney("-100.00"))
		if err := txnRepo.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create transaction error = %v", err)
		}

		// Create splits
		for range 3 {
			split := NewSplit(txn.ID, cat.ID, types.MustNewMoney("-33.33"))
			if err := splitRepo.Create(t.Context(), split); err != nil {
				t.Fatalf("Create split error = %v", err)
			}
		}

		count, err := splitRepo.CountByTransaction(t.Context(), txn.ID)
		if err != nil {
			t.Fatalf("CountByTransaction() error = %v", err)
		}
		if count != 3 {
			t.Errorf("Expected 3, got %d", count)
		}
	})
}

func TestSplitItemRepo_TransferLine_RoundTrip(t *testing.T) {
	database := createTestDB(t)
	splitRepo := NewSplitRepository(database)
	accountRepo := account.NewRepository(database)
	txnRepo := NewRepository(database)
	categoryRepo := category.NewRepository(database)

	now := time.Now()
	today := types.NewDate(now.Year(), now.Month(), now.Day())

	sourceAcct := account.NewAccount("Source", account.TypeChecking, "USD",
		types.ZeroMoney, today)
	if err := accountRepo.Create(t.Context(), sourceAcct); err != nil {
		t.Fatalf("Create source account: %v", err)
	}
	destAcct := account.NewAccount("Dest", account.TypeSavings, "USD",
		types.ZeroMoney, today)
	if err := accountRepo.Create(t.Context(), destAcct); err != nil {
		t.Fatalf("Create dest account: %v", err)
	}

	cat := category.NewCategory("Income", category.TypeIncome)
	if err := categoryRepo.Create(t.Context(), cat); err != nil {
		t.Fatalf("Create category: %v", err)
	}

	// Parent net amount is 700 = 1000 (income) + -300 (transfer-line).
	parent := NewTransaction(sourceAcct.ID, today, types.MustNewMoney("700.00"))
	if err := txnRepo.Create(t.Context(), parent); err != nil {
		t.Fatalf("Create parent transaction: %v", err)
	}

	categorized := NewSplit(parent.ID, cat.ID, types.MustNewMoney("1000.00"))
	if err := splitRepo.Create(t.Context(), categorized); err != nil {
		t.Fatalf("Create categorized split: %v", err)
	}

	transferID := types.NewID()
	transferLine := &Split{
		BaseModel:         types.NewBaseModel(),
		TransactionID:     parent.ID,
		CategoryID:        types.NilID,
		Amount:            types.MustNewMoney("-300.00"),
		TransferAccountID: types.NullableID{ID: destAcct.ID, Valid: true},
		TransferID:        types.NullableID{ID: transferID, Valid: true},
	}
	if err := splitRepo.Create(t.Context(), transferLine); err != nil {
		t.Fatalf("Create transfer-line split: %v", err)
	}

	gotCat := readSplit(t, splitRepo, categorized)
	if gotCat.CategoryID != cat.ID {
		t.Errorf("categorized.CategoryID = %v, want %v", gotCat.CategoryID, cat.ID)
	}
	if gotCat.TransferAccountID.Valid {
		t.Errorf("categorized.TransferAccountID should be NULL, got %v", gotCat.TransferAccountID.ID)
	}
	if gotCat.TransferID.Valid {
		t.Errorf("categorized.TransferID should be NULL, got %v", gotCat.TransferID.ID)
	}

	gotXfer := readSplit(t, splitRepo, transferLine)
	if !gotXfer.CategoryID.IsNil() {
		t.Errorf("transfer.CategoryID = %v, want NilID", gotXfer.CategoryID)
	}
	if !gotXfer.TransferAccountID.Valid || gotXfer.TransferAccountID.ID != destAcct.ID {
		t.Errorf("transfer.TransferAccountID = %v, want {%v,true}",
			gotXfer.TransferAccountID, destAcct.ID)
	}
	if !gotXfer.TransferID.Valid || gotXfer.TransferID.ID != transferID {
		t.Errorf("transfer.TransferID = %v, want {%v,true}", gotXfer.TransferID, transferID)
	}
	if !gotXfer.Amount.Equal(types.MustNewMoney("-300.00")) {
		t.Errorf("transfer.Amount = %s, want -300.00", gotXfer.Amount.String())
	}

	list, err := splitRepo.ListByTransaction(t.Context(), parent.ID)
	if err != nil {
		t.Fatalf("ListByTransaction: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("ListByTransaction returned %d rows, want 2", len(list))
	}
	var foundCat, foundXfer bool
	for _, s := range list {
		switch s.ID {
		case categorized.ID:
			foundCat = true
			if s.CategoryID != cat.ID {
				t.Errorf("list categorized.CategoryID mismatch")
			}
			if s.TransferAccountID.Valid || s.TransferID.Valid {
				t.Errorf("list categorized transfer fields should be NULL")
			}
		case transferLine.ID:
			foundXfer = true
			if !s.CategoryID.IsNil() {
				t.Errorf("list transfer.CategoryID should be NilID, got %v", s.CategoryID)
			}
			if !s.TransferAccountID.Valid || s.TransferAccountID.ID != destAcct.ID {
				t.Errorf("list transfer.TransferAccountID mismatch")
			}
			if !s.TransferID.Valid || s.TransferID.ID != transferID {
				t.Errorf("list transfer.TransferID mismatch")
			}
		}
	}
	if !foundCat || !foundXfer {
		t.Errorf("missing rows in list: foundCategorized=%v foundTransfer=%v",
			foundCat, foundXfer)
	}
}

func TestSplitItemRepo_TransferLine_Update(t *testing.T) {
	database := createTestDB(t)
	splitRepo := NewSplitRepository(database)
	accountRepo := account.NewRepository(database)
	txnRepo := NewRepository(database)

	now := time.Now()
	today := types.NewDate(now.Year(), now.Month(), now.Day())

	sourceAcct := account.NewAccount("Source", account.TypeChecking, "USD",
		types.ZeroMoney, today)
	if err := accountRepo.Create(t.Context(), sourceAcct); err != nil {
		t.Fatalf("Create source account: %v", err)
	}
	destAcct := account.NewAccount("Dest", account.TypeSavings, "USD",
		types.ZeroMoney, today)
	if err := accountRepo.Create(t.Context(), destAcct); err != nil {
		t.Fatalf("Create dest account: %v", err)
	}
	dest2Acct := account.NewAccount("Dest2", account.TypeSavings, "USD",
		types.ZeroMoney, today)
	if err := accountRepo.Create(t.Context(), dest2Acct); err != nil {
		t.Fatalf("Create dest2 account: %v", err)
	}

	parent := NewTransaction(sourceAcct.ID, today, types.MustNewMoney("-500.00"))
	if err := txnRepo.Create(t.Context(), parent); err != nil {
		t.Fatalf("Create parent: %v", err)
	}

	transferID := types.NewID()
	split := &Split{
		BaseModel:         types.NewBaseModel(),
		TransactionID:     parent.ID,
		CategoryID:        types.NilID,
		Amount:            types.MustNewMoney("-500.00"),
		TransferAccountID: types.NullableID{ID: destAcct.ID, Valid: true},
		TransferID:        types.NullableID{ID: transferID, Valid: true},
	}
	if err := splitRepo.Create(t.Context(), split); err != nil {
		t.Fatalf("Create transfer-line: %v", err)
	}

	// Update: change target account and amount.
	split.TransferAccountID = types.NullableID{ID: dest2Acct.ID, Valid: true}
	split.Amount = types.MustNewMoney("-250.00")
	if err := splitRepo.Update(t.Context(), split); err != nil {
		t.Fatalf("Update: %v", err)
	}

	got := readSplit(t, splitRepo, split)
	if got.TransferAccountID.ID != dest2Acct.ID {
		t.Errorf("TransferAccountID = %v, want %v",
			got.TransferAccountID.ID, dest2Acct.ID)
	}
	if got.TransferID.ID != transferID {
		t.Errorf("TransferID = %v, want %v", got.TransferID.ID, transferID)
	}
	if !got.Amount.Equal(types.MustNewMoney("-250.00")) {
		t.Errorf("Amount = %s, want -250.00", got.Amount.String())
	}
	if !got.CategoryID.IsNil() {
		t.Errorf("CategoryID should be NilID, got %v", got.CategoryID)
	}
}

// =============================================================================
// PaycheckSection Round-Trip (PW2-002)
// =============================================================================

// paycheckSectionFixtures sets up an account, category, and parent transaction
// ready to receive paycheck-tagged child splits.
func paycheckSectionFixtures(t *testing.T) (
	acct *account.Account,
	cat *category.Category,
	txn *Transaction,
	splitRepo *SplitRepository,
) {
	t.Helper()
	database := createTestDB(t)
	accountRepo := account.NewRepository(database)
	categoryRepo := category.NewRepository(database)
	txnRepo := NewRepository(database)
	splitRepo = NewSplitRepository(database)

	now := time.Now()
	today := types.NewDate(now.Year(), now.Month(), now.Day())

	acct = account.NewAccount("Checking", account.TypeChecking, "USD",
		types.ZeroMoney, today)
	if err := accountRepo.Create(t.Context(), acct); err != nil {
		t.Fatalf("Create account: %v", err)
	}

	cat = category.NewCategory("Salary", category.TypeIncome)
	if err := categoryRepo.Create(t.Context(), cat); err != nil {
		t.Fatalf("Create category: %v", err)
	}

	txn = NewTransaction(acct.ID, today, types.MustNewMoney("5000.00"))
	if err := txnRepo.Create(t.Context(), txn); err != nil {
		t.Fatalf("Create transaction: %v", err)
	}
	return acct, cat, txn, splitRepo
}

func TestSplitItemRepo_PaycheckSection_RoundTrip(t *testing.T) {
	t.Run("tag persists through Create and a read back", func(t *testing.T) {
		_, cat, txn, splitRepo := paycheckSectionFixtures(t)

		split := NewSplit(txn.ID, cat.ID, types.MustNewMoney("5000.00"))
		split.PaycheckSection = types.NullableString{String: "earnings", Valid: true}
		if err := splitRepo.Create(t.Context(), split); err != nil {
			t.Fatalf("Create: %v", err)
		}

		got := readSplit(t, splitRepo, split)
		if !got.PaycheckSection.Valid {
			t.Fatalf("PaycheckSection invalid after round-trip, want valid")
		}
		if got.PaycheckSection.String != "earnings" {
			t.Errorf("PaycheckSection = %q, want %q", got.PaycheckSection.String, "earnings")
		}
	})

	t.Run("tag persists through ListByTransaction", func(t *testing.T) {
		_, cat, txn, splitRepo := paycheckSectionFixtures(t)

		split := NewSplit(txn.ID, cat.ID, types.MustNewMoney("5000.00"))
		split.PaycheckSection = types.NullableString{String: "tax", Valid: true}
		if err := splitRepo.Create(t.Context(), split); err != nil {
			t.Fatalf("Create: %v", err)
		}

		list, err := splitRepo.ListByTransaction(t.Context(), txn.ID)
		if err != nil {
			t.Fatalf("ListByTransaction: %v", err)
		}
		if len(list) != 1 {
			t.Fatalf("list length = %d, want 1", len(list))
		}
		if !list[0].PaycheckSection.Valid || list[0].PaycheckSection.String != "tax" {
			t.Errorf("ListByTransaction PaycheckSection = %+v, want valid 'tax'",
				list[0].PaycheckSection)
		}
	})

	t.Run("Update preserves tag", func(t *testing.T) {
		_, cat, txn, splitRepo := paycheckSectionFixtures(t)

		split := NewSplit(txn.ID, cat.ID, types.MustNewMoney("5000.00"))
		split.PaycheckSection = types.NullableString{String: "post_tax", Valid: true}
		if err := splitRepo.Create(t.Context(), split); err != nil {
			t.Fatalf("Create: %v", err)
		}

		// Modify a different field and update; tag should round-trip.
		split.Amount = types.MustNewMoney("4500.00")
		if err := splitRepo.Update(t.Context(), split); err != nil {
			t.Fatalf("Update: %v", err)
		}

		got := readSplit(t, splitRepo, split)
		if !got.PaycheckSection.Valid || got.PaycheckSection.String != "post_tax" {
			t.Errorf("PaycheckSection after Update = %+v, want valid 'post_tax'",
				got.PaycheckSection)
		}
	})
}

func TestSplitItemRepo_NullPaycheckSection_RoundTrip(t *testing.T) {
	t.Run("unset tag stays NULL through Create and a read back", func(t *testing.T) {
		_, cat, txn, splitRepo := paycheckSectionFixtures(t)

		// Generic dialog code path: PaycheckSection left at zero value.
		split := NewSplit(txn.ID, cat.ID, types.MustNewMoney("5000.00"))
		if err := splitRepo.Create(t.Context(), split); err != nil {
			t.Fatalf("Create: %v", err)
		}

		got := readSplit(t, splitRepo, split)
		if got.PaycheckSection.Valid {
			t.Errorf("PaycheckSection should be NULL (Valid=false), got %+v",
				got.PaycheckSection)
		}
	})

	t.Run("unset tag stays NULL through Update", func(t *testing.T) {
		_, cat, txn, splitRepo := paycheckSectionFixtures(t)

		split := NewSplit(txn.ID, cat.ID, types.MustNewMoney("5000.00"))
		if err := splitRepo.Create(t.Context(), split); err != nil {
			t.Fatalf("Create: %v", err)
		}

		split.Amount = types.MustNewMoney("4500.00")
		if err := splitRepo.Update(t.Context(), split); err != nil {
			t.Fatalf("Update: %v", err)
		}

		got := readSplit(t, splitRepo, split)
		if got.PaycheckSection.Valid {
			t.Errorf("PaycheckSection should remain NULL after Update, got %+v",
				got.PaycheckSection)
		}
	})
}

// =============================================================================
// Integration Tests
// =============================================================================

func TestSplitRepository_SplitTransactionWorkflow(t *testing.T) {
	t.Run("full split transaction lifecycle", func(t *testing.T) {
		database := createTestDB(t)
		splitRepo := NewSplitRepository(database)
		accountRepo := account.NewRepository(database)
		txnRepo := NewRepository(database)
		categoryRepo := category.NewRepository(database)

		// Create account
		now := time.Now()
		acct := account.NewAccount("Checking", account.TypeChecking, "USD",
			types.ZeroMoney, types.NewDate(now.Year(), now.Month(), now.Day()))
		if err := accountRepo.Create(t.Context(), acct); err != nil {
			t.Fatalf("Create account error = %v", err)
		}

		// Create categories
		groceries := category.NewCategory("Groceries", category.TypeExpense)
		household := category.NewCategory("Household", category.TypeExpense)
		if err := categoryRepo.Create(t.Context(), groceries); err != nil {
			t.Fatalf("Create groceries category error = %v", err)
		}
		if err := categoryRepo.Create(t.Context(), household); err != nil {
			t.Fatalf("Create household category error = %v", err)
		}

		// Create transaction
		txn := NewTransaction(acct.ID, types.NewDate(now.Year(), now.Month(), now.Day()), types.MustNewMoney("-150.00"))
		if err := txnRepo.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create transaction error = %v", err)
		}

		// Create splits
		split1 := NewSplitWithMemo(txn.ID, groceries.ID, types.MustNewMoney("-120.00"), "Food items")
		split2 := NewSplitWithMemo(txn.ID, household.ID, types.MustNewMoney("-30.00"), "Cleaning supplies")
		if err := splitRepo.Create(t.Context(), split1); err != nil {
			t.Fatalf("Create split1 error = %v", err)
		}
		if err := splitRepo.Create(t.Context(), split2); err != nil {
			t.Fatalf("Create split2 error = %v", err)
		}

		// Validate splits match transaction
		if !splitsSumTo(t, splitRepo, txn) {
			t.Error("Expected splits to match transaction amount")
		}

		// List splits
		splits, err := splitRepo.ListByTransaction(t.Context(), txn.ID)
		if err != nil {
			t.Fatalf("ListByTransaction() error = %v", err)
		}
		if len(splits) != 2 {
			t.Errorf("Expected 2 splits, got %d", len(splits))
		}

		// Update a split
		splits[0].Amount = types.MustNewMoney("-110.00")
		if err := splitRepo.Update(t.Context(), splits[0]); err != nil {
			t.Fatalf("Update split error = %v", err)
		}

		// Now validation should fail
		if splitsSumTo(t, splitRepo, txn) {
			t.Error("Expected validation to fail after updating split amount")
		}

		// Fix by adding another split
		split3 := NewSplit(txn.ID, groceries.ID, types.MustNewMoney("-10.00"))
		if err := splitRepo.Create(t.Context(), split3); err != nil {
			t.Fatalf("Create split3 error = %v", err)
		}

		// Validation should pass again
		if !splitsSumTo(t, splitRepo, txn) {
			t.Error("Expected validation to pass after adding corrective split")
		}

		// Delete all splits
		deleted, err := splitRepo.DeleteByTransaction(t.Context(), txn.ID)
		if err != nil {
			t.Fatalf("DeleteByTransaction() error = %v", err)
		}
		if deleted != 3 {
			t.Errorf("Expected 3 deleted, got %d", deleted)
		}

		// Verify splits are gone
		count, err := splitRepo.CountByTransaction(t.Context(), txn.ID)
		if err != nil {
			t.Fatalf("CountByTransaction() error = %v", err)
		}
		if count != 0 {
			t.Errorf("Expected 0 splits after delete, got %d", count)
		}
	})
}
