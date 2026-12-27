package integration

import (
	"errors"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// createSplitTestService creates a test database with a TransactionService for split testing.
func createSplitTestService(t *testing.T) (*transaction.Service, *db.DB, func()) {
	t.Helper()

	database := dbtest.New(t)

	txnRepo := transaction.NewRepository(database)
	splitRepo := transaction.NewSplitRepository(database)
	payeeRepo := payee.NewRepository(database)
	accountRepo := account.NewRepository(database)
	svc := transaction.NewService(txnRepo, splitRepo, payeeRepo, accountRepo, nil, database)

	cleanup := func() {}

	return svc, database, cleanup
}

// createSplitTestData creates an account and categories for split testing.
func createSplitTestData(t *testing.T, database *db.DB) (*account.Account, *category.Category, *category.Category) {
	t.Helper()

	accountRepo := account.NewRepository(database)
	categoryRepo := category.NewRepository(database)

	account := account.NewAccount("Checking", account.TypeChecking, "USD",
		types.MustNewMoney("2000.00"), types.NewDate(2024, 1, 1))
	if err := accountRepo.Create(t.Context(), account); err != nil {
		t.Fatalf("Failed to create account: %v", err)
	}

	food := category.NewCategory("Food", category.TypeExpense)
	if err := categoryRepo.Create(t.Context(), food); err != nil {
		t.Fatalf("Failed to create food category: %v", err)
	}

	household := category.NewCategory("Household", category.TypeExpense)
	if err := categoryRepo.Create(t.Context(), household); err != nil {
		t.Fatalf("Failed to create household category: %v", err)
	}

	return account, food, household
}

func TestSplitCreateWithSplits(t *testing.T) {
	svc, database, cleanup := createSplitTestService(t)
	defer cleanup()

	account, food, household := createSplitTestData(t, database)

	t.Run("creates transaction with valid splits", func(t *testing.T) {
		txn := transaction.NewTransaction(account.ID, types.NewDate(2024, 1, 15), types.MustNewMoney("-100.00"))

		splits := []*transaction.Split{
			transaction.NewSplit(txn.ID, food.ID, types.MustNewMoney("-60.00")),
			transaction.NewSplit(txn.ID, household.ID, types.MustNewMoney("-40.00")),
		}

		err := svc.CreateWithSplits(t.Context(), txn, splits)
		if err != nil {
			t.Fatalf("Failed to create transaction with splits: %v", err)
		}

		// Verify transaction was created
		retrieved, err := svc.GetByID(t.Context(), txn.ID)
		if err != nil {
			t.Fatalf("Failed to get transaction: %v", err)
		}
		if !retrieved.Amount.Equal(types.MustNewMoney("-100.00")) {
			t.Errorf("Expected amount -100.00, got %s", retrieved.Amount.String())
		}

		// Verify splits were created
		retrievedSplits, err := svc.GetSplits(t.Context(), txn.ID)
		if err != nil {
			t.Fatalf("Failed to get splits: %v", err)
		}
		if len(retrievedSplits) != 2 {
			t.Fatalf("Expected 2 splits, got %d", len(retrievedSplits))
		}
	})

	t.Run("rejects splits that do not sum to transaction amount", func(t *testing.T) {
		txn := transaction.NewTransaction(account.ID, types.NewDate(2024, 1, 16), types.MustNewMoney("-100.00"))

		splits := []*transaction.Split{
			transaction.NewSplit(txn.ID, food.ID, types.MustNewMoney("-60.00")),
			transaction.NewSplit(txn.ID, household.ID, types.MustNewMoney("-30.00")), // Only -90, not -100
		}

		err := svc.CreateWithSplits(t.Context(), txn, splits)
		if err == nil {
			t.Error("Expected error when splits don't sum to transaction amount")
		}
	})

	t.Run("rejects transaction with category and splits", func(t *testing.T) {
		txn := transaction.NewTransaction(account.ID, types.NewDate(2024, 1, 17), types.MustNewMoney("-50.00"))
		txn.SetCategory(food.ID) // Category set - not allowed with splits

		splits := []*transaction.Split{
			transaction.NewSplit(txn.ID, food.ID, types.MustNewMoney("-30.00")),
			transaction.NewSplit(txn.ID, household.ID, types.MustNewMoney("-20.00")),
		}

		err := svc.CreateWithSplits(t.Context(), txn, splits)
		if err == nil {
			t.Error("Expected error when transaction has both category and splits")
		}
		if _, ok := errors.AsType[*transaction.HasSplitsError](err); !ok {
			t.Errorf("Expected TransactionHasSplitsError, got %T: %v", err, err)
		}
	})
}

func TestSplitGetSplits(t *testing.T) {
	svc, database, cleanup := createSplitTestService(t)
	defer cleanup()

	account, food, household := createSplitTestData(t, database)

	txn := transaction.NewTransaction(account.ID, types.NewDate(2024, 2, 1), types.MustNewMoney("-75.00"))
	splits := []*transaction.Split{
		transaction.NewSplitWithMemo(txn.ID, food.ID, types.MustNewMoney("-50.00"), "Groceries"),
		transaction.NewSplitWithMemo(txn.ID, household.ID, types.MustNewMoney("-25.00"), "Cleaning supplies"),
	}

	if err := svc.CreateWithSplits(t.Context(), txn, splits); err != nil {
		t.Fatalf("Failed to create transaction with splits: %v", err)
	}

	t.Run("returns all splits for a transaction", func(t *testing.T) {
		retrievedSplits, err := svc.GetSplits(t.Context(), txn.ID)
		if err != nil {
			t.Fatalf("Failed to get splits: %v", err)
		}
		if len(retrievedSplits) != 2 {
			t.Fatalf("Expected 2 splits, got %d", len(retrievedSplits))
		}

		// Verify splits have correct data
		for _, s := range retrievedSplits {
			if s.TransactionID != txn.ID {
				t.Errorf("Expected transaction ID %s, got %s", txn.ID.String(), s.TransactionID.String())
			}
		}
	})

	t.Run("returns empty for transaction without splits", func(t *testing.T) {
		noSplitTxn := transaction.NewTransaction(account.ID, types.Today(), types.MustNewMoney("-10.00"))
		txnRepo := transaction.NewRepository(database)
		if err := txnRepo.Create(t.Context(), noSplitTxn); err != nil {
			t.Fatalf("Failed to create transaction: %v", err)
		}

		splits, err := svc.GetSplits(t.Context(), noSplitTxn.ID)
		if err != nil {
			t.Fatalf("Failed to get splits: %v", err)
		}
		if len(splits) != 0 {
			t.Errorf("Expected 0 splits, got %d", len(splits))
		}
	})
}

func TestSplitReplaceSplits(t *testing.T) {
	svc, database, cleanup := createSplitTestService(t)
	defer cleanup()

	account, food, household := createSplitTestData(t, database)

	// Create a third category
	categoryRepo := category.NewRepository(database)
	transport := category.NewCategory("Transport", category.TypeExpense)
	if err := categoryRepo.Create(t.Context(), transport); err != nil {
		t.Fatalf("Failed to create transport category: %v", err)
	}

	// Create transaction with initial splits
	txn := transaction.NewTransaction(account.ID, types.NewDate(2024, 4, 1), types.MustNewMoney("-120.00"))
	initialSplits := []*transaction.Split{
		transaction.NewSplit(txn.ID, food.ID, types.MustNewMoney("-60.00")),
		transaction.NewSplit(txn.ID, household.ID, types.MustNewMoney("-60.00")),
	}
	if err := svc.CreateWithSplits(t.Context(), txn, initialSplits); err != nil {
		t.Fatalf("Failed to create transaction with splits: %v", err)
	}

	t.Run("replaces all splits", func(t *testing.T) {
		newSplits := []*transaction.Split{
			transaction.NewSplit(txn.ID, food.ID, types.MustNewMoney("-40.00")),
			transaction.NewSplit(txn.ID, household.ID, types.MustNewMoney("-30.00")),
			transaction.NewSplit(txn.ID, transport.ID, types.MustNewMoney("-50.00")),
		}

		err := svc.ReplaceSplits(t.Context(), txn.ID, newSplits)
		if err != nil {
			t.Fatalf("Failed to replace splits: %v", err)
		}

		// Verify new splits
		splits, err := svc.GetSplits(t.Context(), txn.ID)
		if err != nil {
			t.Fatalf("Failed to get splits: %v", err)
		}
		if len(splits) != 3 {
			t.Errorf("Expected 3 splits after replacement, got %d", len(splits))
		}
	})

	t.Run("rejects replacement splits that do not sum correctly", func(t *testing.T) {
		badSplits := []*transaction.Split{
			transaction.NewSplit(txn.ID, food.ID, types.MustNewMoney("-40.00")),
			transaction.NewSplit(txn.ID, household.ID, types.MustNewMoney("-40.00")),
			// Total: -80, transaction is -120 - mismatch
		}

		err := svc.ReplaceSplits(t.Context(), txn.ID, badSplits)
		if err == nil {
			t.Error("Expected error when replacement splits don't sum correctly")
		}
	})
}

// TestSplitTotalsMatchAfterCreateWithSplits reads the persisted splits and the
// parent back after the service's transactional write and checks that the splits
// sum to the parent's amount. split_repository_test.go persists splits directly
// and cannot reach this path.
func TestSplitTotalsMatchAfterCreateWithSplits(t *testing.T) {
	svc, database, cleanup := createSplitTestService(t)
	defer cleanup()

	account, food, household := createSplitTestData(t, database)

	txn := transaction.NewTransaction(account.ID, types.NewDate(2024, 5, 1), types.MustNewMoney("-100.00"))
	splits := []*transaction.Split{
		transaction.NewSplit(txn.ID, food.ID, types.MustNewMoney("-70.00")),
		transaction.NewSplit(txn.ID, household.ID, types.MustNewMoney("-30.00")),
	}
	if err := svc.CreateWithSplits(t.Context(), txn, splits); err != nil {
		t.Fatalf("Failed to create: %v", err)
	}

	stored, err := svc.GetByID(t.Context(), txn.ID)
	if err != nil {
		t.Fatalf("Failed to read the transaction back: %v", err)
	}
	got, err := svc.GetSplits(t.Context(), txn.ID)
	if err != nil {
		t.Fatalf("Failed to read the splits back: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("Expected 2 persisted splits, got %d", len(got))
	}
	total := types.ZeroMoney
	for _, split := range got {
		total = total.Add(split.Amount)
	}
	if !total.Equal(stored.Amount) {
		t.Errorf("Persisted splits sum to %s, want the transaction amount %s", total, stored.Amount)
	}
}
