package transaction

import (
	"errors"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/types"
)

func createTestDB(t *testing.T) *db.DB {
	t.Helper()
	return dbtest.New(t)
}

func createTestTransactionService(t *testing.T) (*Service, *account.Repository) {
	t.Helper()
	database := createTestDB(t)
	txnRepo := NewRepository(database)
	splitRepo := NewSplitRepository(database)
	payeeRepo := payee.NewRepository(database)
	accountRepo := account.NewRepository(database)

	svc := NewService(txnRepo, splitRepo, payeeRepo, accountRepo, nil, database)
	return svc, accountRepo
}

func createTestAccount(t *testing.T, repo *account.Repository, name string) *account.Account {
	t.Helper()
	return createTestAccountOfType(t, repo, name, account.TypeChecking)
}

func createTestAccountOfType(t *testing.T, repo *account.Repository, name string, accountType account.Type) *account.Account {
	t.Helper()
	acct := account.NewAccount(name, accountType, "USD", types.ZeroMoney, types.NewDate(2000, time.January, 1))
	if err := repo.Create(t.Context(), acct); err != nil {
		t.Fatalf("Failed to create test account: %v", err)
	}
	return acct
}

func TestNewService(t *testing.T) {
	t.Run("creates service with repositories", func(t *testing.T) {
		svc, _ := createTestTransactionService(t)
		if svc == nil {
			t.Error("NewService should not return nil")
		}
	})
}

func TestTransactionService_Create(t *testing.T) {
	t.Run("creates valid transaction", func(t *testing.T) {
		svc, accountRepo := createTestTransactionService(t)
		acct := createTestAccount(t, accountRepo, "Checking")

		amount, _ := types.NewMoney("-50.00")
		txn := NewTransaction(acct.ID, types.Today(), amount)

		err := svc.Create(t.Context(), txn)
		if err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		// Verify it was created
		retrieved, err := svc.GetByID(t.Context(), txn.ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		if !retrieved.Amount.Equal(amount) {
			t.Errorf("Expected amount %s, got %s", amount.String(), retrieved.Amount.String())
		}
	})

	t.Run("validates transaction before creating", func(t *testing.T) {
		svc, accountRepo := createTestTransactionService(t)
		acct := createTestAccount(t, accountRepo, "Checking")

		// Zero amount is invalid
		txn := NewTransaction(acct.ID, types.Today(), types.ZeroMoney)
		err := svc.Create(t.Context(), txn)
		if err == nil {
			t.Error("Create() expected error for zero amount")
		}
		if _, ok := errors.AsType[*types.ServiceValidationError](err); !ok {
			t.Errorf("Expected ServiceValidationError, got %T", err)
		}
	})

	t.Run("auto-populates category from payee default", func(t *testing.T) {
		database := createTestDB(t)
		txnRepo := NewRepository(database)
		splitRepo := NewSplitRepository(database)
		payeeRepo := payee.NewRepository(database)
		accountRepo := account.NewRepository(database)
		categoryRepo := category.NewRepository(database)

		svc := NewService(txnRepo, splitRepo, payeeRepo, accountRepo, nil, database)

		// Create account, category, and payee with default category
		acct := createTestAccount(t, accountRepo, "Checking")

		cat := category.NewCategory("Groceries", category.TypeExpense)
		if err := categoryRepo.Create(t.Context(), cat); err != nil {
			t.Fatalf("Failed to create category: %v", err)
		}

		py := payee.NewPayee("Kroger")
		py.DefaultCategoryID = types.NullableID{ID: cat.ID, Valid: true}
		if err := payeeRepo.Create(t.Context(), py); err != nil {
			t.Fatalf("Failed to create payee: %v", err)
		}

		// Create transaction with payee but no category
		amount, _ := types.NewMoney("-100.00")
		txn := NewTransactionWithPayee(acct.ID, types.Today(), amount, py.ID)

		err := svc.Create(t.Context(), txn)
		if err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		// Verify category was auto-populated
		retrieved, _ := svc.GetByID(t.Context(), txn.ID)
		if !retrieved.HasCategory() {
			t.Error("Expected category to be auto-populated from payee")
		}
		if retrieved.CategoryID.ID != cat.ID {
			t.Errorf("Expected category %s, got %s", cat.ID.String(), retrieved.CategoryID.ID.String())
		}
	})
}

func TestTransactionService_Update(t *testing.T) {
	t.Run("updates transaction", func(t *testing.T) {
		svc, accountRepo := createTestTransactionService(t)
		acct := createTestAccount(t, accountRepo, "Checking")

		amount, _ := types.NewMoney("-50.00")
		txn := NewTransaction(acct.ID, types.Today(), amount)
		if err := svc.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		// Update the amount
		newAmount, _ := types.NewMoney("-75.00")
		txn.Amount = newAmount
		if err := svc.Update(t.Context(), txn); err != nil {
			t.Fatalf("Update() error = %v", err)
		}

		retrieved, _ := svc.GetByID(t.Context(), txn.ID)
		if !retrieved.Amount.Equal(newAmount) {
			t.Errorf("Expected amount %s, got %s", newAmount.String(), retrieved.Amount.String())
		}
	})

	t.Run("validates transaction before updating", func(t *testing.T) {
		svc, accountRepo := createTestTransactionService(t)
		acct := createTestAccount(t, accountRepo, "Checking")

		amount, _ := types.NewMoney("-50.00")
		txn := NewTransaction(acct.ID, types.Today(), amount)
		if err := svc.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		// Invalid update: zero amount
		txn.Amount = types.ZeroMoney
		err := svc.Update(t.Context(), txn)
		if err == nil {
			t.Error("Update() expected error for zero amount")
		}
	})
}

func TestTransactionService_Delete(t *testing.T) {
	t.Run("deletes transaction", func(t *testing.T) {
		svc, accountRepo := createTestTransactionService(t)
		acct := createTestAccount(t, accountRepo, "Checking")

		amount, _ := types.NewMoney("-50.00")
		txn := NewTransaction(acct.ID, types.Today(), amount)
		if err := svc.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		if err := svc.Delete(t.Context(), txn.ID); err != nil {
			t.Fatalf("Delete() error = %v", err)
		}

		_, err := svc.GetByID(t.Context(), txn.ID)
		if err == nil {
			t.Error("GetByID() expected error after delete")
		}
	})

	t.Run("deletes transaction with splits", func(t *testing.T) {
		database := createTestDB(t)
		txnRepo := NewRepository(database)
		splitRepo := NewSplitRepository(database)
		payeeRepo := payee.NewRepository(database)
		accountRepo := account.NewRepository(database)
		categoryRepo := category.NewRepository(database)

		svc := NewService(txnRepo, splitRepo, payeeRepo, accountRepo, nil, database)

		acct := createTestAccount(t, accountRepo, "Checking")

		cat := category.NewCategory("Food", category.TypeExpense)
		if err := categoryRepo.Create(t.Context(), cat); err != nil {
			t.Fatalf("Failed to create category: %v", err)
		}

		amount, _ := types.NewMoney("-100.00")
		txn := NewTransaction(acct.ID, types.Today(), amount)

		splitAmount, _ := types.NewMoney("-100.00")
		split := NewSplit(txn.ID, cat.ID, splitAmount)

		if err := svc.CreateWithSplits(t.Context(), txn, []*Split{split}); err != nil {
			t.Fatalf("CreateWithSplits() error = %v", err)
		}

		// Delete should succeed and remove splits too
		if err := svc.Delete(t.Context(), txn.ID); err != nil {
			t.Fatalf("Delete() error = %v", err)
		}

		// Verify splits are gone
		splits, err := svc.GetSplits(t.Context(), txn.ID)
		if err != nil {
			t.Fatalf("GetSplits() error = %v", err)
		}
		if len(splits) != 0 {
			t.Errorf("Expected 0 splits after delete, got %d", len(splits))
		}
	})
}

func TestTransactionService_ListByAccount(t *testing.T) {
	t.Run("lists transactions by account", func(t *testing.T) {
		svc, accountRepo := createTestTransactionService(t)
		account1 := createTestAccount(t, accountRepo, "Checking")
		account2 := createTestAccount(t, accountRepo, "Savings")

		amount, _ := types.NewMoney("-50.00")

		if err := svc.Create(t.Context(), NewTransaction(account1.ID, types.Today(), amount)); err != nil {
			t.Fatalf("Create() error = %v", err)
		}
		if err := svc.Create(t.Context(), NewTransaction(account2.ID, types.Today(), amount)); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		txns, err := svc.ListByAccount(t.Context(), account1.ID)
		if err != nil {
			t.Fatalf("ListByAccount() error = %v", err)
		}
		if len(txns) != 1 {
			t.Errorf("Expected 1 transaction for account1, got %d", len(txns))
		}
	})
}

func TestTransactionService_CreateWithSplits(t *testing.T) {
	t.Run("creates transaction with splits", func(t *testing.T) {
		database := createTestDB(t)
		txnRepo := NewRepository(database)
		splitRepo := NewSplitRepository(database)
		payeeRepo := payee.NewRepository(database)
		accountRepo := account.NewRepository(database)
		categoryRepo := category.NewRepository(database)

		svc := NewService(txnRepo, splitRepo, payeeRepo, accountRepo, nil, database)

		acct := createTestAccount(t, accountRepo, "Checking")

		cat1 := category.NewCategory("Food", category.TypeExpense)
		cat2 := category.NewCategory("Household", category.TypeExpense)
		if err := categoryRepo.Create(t.Context(), cat1); err != nil {
			t.Fatalf("Failed to create category: %v", err)
		}
		if err := categoryRepo.Create(t.Context(), cat2); err != nil {
			t.Fatalf("Failed to create category: %v", err)
		}

		amount, _ := types.NewMoney("-100.00")
		txn := NewTransaction(acct.ID, types.Today(), amount)

		split1Amount, _ := types.NewMoney("-70.00")
		split2Amount, _ := types.NewMoney("-30.00")
		splits := []*Split{
			NewSplit(txn.ID, cat1.ID, split1Amount),
			NewSplit(txn.ID, cat2.ID, split2Amount),
		}

		err := svc.CreateWithSplits(t.Context(), txn, splits)
		if err != nil {
			t.Fatalf("CreateWithSplits() error = %v", err)
		}

		// Verify splits were created
		retrievedSplits, err := svc.GetSplits(t.Context(), txn.ID)
		if err != nil {
			t.Fatalf("GetSplits() error = %v", err)
		}
		if len(retrievedSplits) != 2 {
			t.Errorf("Expected 2 splits, got %d", len(retrievedSplits))
		}
	})

	t.Run("rejects splits that don't sum to transaction amount", func(t *testing.T) {
		database := createTestDB(t)
		txnRepo := NewRepository(database)
		splitRepo := NewSplitRepository(database)
		payeeRepo := payee.NewRepository(database)
		accountRepo := account.NewRepository(database)
		categoryRepo := category.NewRepository(database)

		svc := NewService(txnRepo, splitRepo, payeeRepo, accountRepo, nil, database)

		acct := createTestAccount(t, accountRepo, "Checking")

		cat := category.NewCategory("Food", category.TypeExpense)
		if err := categoryRepo.Create(t.Context(), cat); err != nil {
			t.Fatalf("Failed to create category: %v", err)
		}

		amount, _ := types.NewMoney("-100.00")
		txn := NewTransaction(acct.ID, types.Today(), amount)

		// Splits don't sum to -100
		splitAmount, _ := types.NewMoney("-50.00")
		splits := []*Split{
			NewSplit(txn.ID, cat.ID, splitAmount),
		}

		err := svc.CreateWithSplits(t.Context(), txn, splits)
		if err == nil {
			t.Error("CreateWithSplits() expected error for mismatched split totals")
		}
	})

	t.Run("rejects transaction with both category and splits", func(t *testing.T) {
		database := createTestDB(t)
		txnRepo := NewRepository(database)
		splitRepo := NewSplitRepository(database)
		payeeRepo := payee.NewRepository(database)
		accountRepo := account.NewRepository(database)
		categoryRepo := category.NewRepository(database)

		svc := NewService(txnRepo, splitRepo, payeeRepo, accountRepo, nil, database)

		acct := createTestAccount(t, accountRepo, "Checking")

		cat := category.NewCategory("Food", category.TypeExpense)
		if err := categoryRepo.Create(t.Context(), cat); err != nil {
			t.Fatalf("Failed to create category: %v", err)
		}

		amount, _ := types.NewMoney("-100.00")
		txn := NewTransaction(acct.ID, types.Today(), amount)
		txn.SetCategory(cat.ID) // Has category

		splitAmount, _ := types.NewMoney("-100.00")
		splits := []*Split{
			NewSplit(txn.ID, cat.ID, splitAmount),
		}

		err := svc.CreateWithSplits(t.Context(), txn, splits)
		if err == nil {
			t.Error("CreateWithSplits() expected error when transaction has category and splits")
		}
		if _, ok := errors.AsType[*HasSplitsError](err); !ok {
			t.Errorf("Expected TransactionHasSplitsError, got %T: %v", err, err)
		}
	})
}

// TestTransactionService_MixedSignSplit_Allowed covers MS-005: split lines may
// have signs independent of the parent amount as long as their signed sum
// equals the parent. Paycheck-shaped transactions need this: gross income is
// positive, withholdings are negative, and the parent's net is the deposit.
func TestTransactionService_MixedSignSplit_Allowed(t *testing.T) {
	database := createTestDB(t)
	txnRepo := NewRepository(database)
	splitRepo := NewSplitRepository(database)
	payeeRepo := payee.NewRepository(database)
	accountRepo := account.NewRepository(database)
	categoryRepo := category.NewRepository(database)

	svc := NewService(txnRepo, splitRepo, payeeRepo, accountRepo, nil, database)

	acct := createTestAccount(t, accountRepo, "Checking")

	income := category.NewCategory("Salary", category.TypeIncome)
	tax := category.NewCategory("Tax", category.TypeExpense)
	if err := categoryRepo.Create(t.Context(), income); err != nil {
		t.Fatalf("Failed to create income category: %v", err)
	}
	if err := categoryRepo.Create(t.Context(), tax); err != nil {
		t.Fatalf("Failed to create tax category: %v", err)
	}

	// Parent net: +100. Lines: +200 (gross) and -100 (tax). Signed sum = +100.
	parentAmount, _ := types.NewMoney("100.00")
	txn := NewTransaction(acct.ID, types.Today(), parentAmount)

	grossAmount, _ := types.NewMoney("200.00")
	taxAmount, _ := types.NewMoney("-100.00")
	splits := []*Split{
		NewSplit(txn.ID, income.ID, grossAmount),
		NewSplit(txn.ID, tax.ID, taxAmount),
	}

	if err := svc.CreateWithSplits(t.Context(), txn, splits); err != nil {
		t.Fatalf("CreateWithSplits() with mixed signs error = %v", err)
	}

	retrieved, err := svc.GetSplits(t.Context(), txn.ID)
	if err != nil {
		t.Fatalf("GetSplits() error = %v", err)
	}
	if len(retrieved) != 2 {
		t.Fatalf("Expected 2 splits, got %d", len(retrieved))
	}

	total := SplitCollection(retrieved).Total()
	if !total.Equal(parentAmount) {
		t.Errorf("Expected split total %s, got %s", parentAmount.String(), total.String())
	}
}

// TestTransactionService_LegacySameSignSplit_StillWorks covers MS-005: the
// relaxed signed-sum check must keep legacy same-sign splits valid.
func TestTransactionService_LegacySameSignSplit_StillWorks(t *testing.T) {
	database := createTestDB(t)
	txnRepo := NewRepository(database)
	splitRepo := NewSplitRepository(database)
	payeeRepo := payee.NewRepository(database)
	accountRepo := account.NewRepository(database)
	categoryRepo := category.NewRepository(database)

	svc := NewService(txnRepo, splitRepo, payeeRepo, accountRepo, nil, database)

	acct := createTestAccount(t, accountRepo, "Checking")

	food := category.NewCategory("Food", category.TypeExpense)
	household := category.NewCategory("Household", category.TypeExpense)
	if err := categoryRepo.Create(t.Context(), food); err != nil {
		t.Fatalf("Failed to create food category: %v", err)
	}
	if err := categoryRepo.Create(t.Context(), household); err != nil {
		t.Fatalf("Failed to create household category: %v", err)
	}

	parentAmount, _ := types.NewMoney("-100.00")
	txn := NewTransaction(acct.ID, types.Today(), parentAmount)

	foodAmount, _ := types.NewMoney("-70.00")
	householdAmount, _ := types.NewMoney("-30.00")
	splits := []*Split{
		NewSplit(txn.ID, food.ID, foodAmount),
		NewSplit(txn.ID, household.ID, householdAmount),
	}

	if err := svc.CreateWithSplits(t.Context(), txn, splits); err != nil {
		t.Fatalf("CreateWithSplits() with same-sign splits error = %v", err)
	}

	retrieved, err := svc.GetSplits(t.Context(), txn.ID)
	if err != nil {
		t.Fatalf("GetSplits() error = %v", err)
	}
	if len(retrieved) != 2 {
		t.Fatalf("Expected 2 splits, got %d", len(retrieved))
	}
}

// TestTransactionService_TransferLine_CreatesPair covers MS-006: when a
// transaction is created with a transfer-typed split-line, the service mints
// a fresh transfer_id, stores it on the split-item, and creates a paired
// single-line transaction in the target account whose transfer_id matches
// and whose amount inverts the line's signed amount.
func TestTransactionService_TransferLine_CreatesPair(t *testing.T) {
	database := createTestDB(t)
	txnRepo := NewRepository(database)
	splitRepo := NewSplitRepository(database)
	payeeRepo := payee.NewRepository(database)
	accountRepo := account.NewRepository(database)
	categoryRepo := category.NewRepository(database)

	svc := NewService(txnRepo, splitRepo, payeeRepo, accountRepo, nil, database)

	checking := createTestAccount(t, accountRepo, "Checking")
	savings := createTestAccount(t, accountRepo, "Savings")

	salary := category.NewCategory("Salary", category.TypeIncome)
	if err := categoryRepo.Create(t.Context(), salary); err != nil {
		t.Fatalf("Create salary category: %v", err)
	}

	// Parent net +700: salary +1000, transfer -300 to Savings.
	parent := NewTransaction(checking.ID, types.Today(), types.MustNewMoney("700.00"))

	salaryLine := NewSplit(parent.ID, salary.ID, types.MustNewMoney("1000.00"))
	transferLine := &Split{
		BaseModel:         types.NewBaseModel(),
		TransactionID:     parent.ID,
		CategoryID:        types.NilID,
		Amount:            types.MustNewMoney("-300.00"),
		TransferAccountID: types.NullableID{ID: savings.ID, Valid: true},
	}

	if err := svc.CreateWithSplits(t.Context(), parent, []*Split{salaryLine, transferLine}); err != nil {
		t.Fatalf("CreateWithSplits() error = %v", err)
	}

	reloaded, err := svc.GetSplits(t.Context(), parent.ID)
	if err != nil {
		t.Fatalf("GetSplits() error = %v", err)
	}
	if len(reloaded) != 2 {
		t.Fatalf("Expected 2 splits, got %d", len(reloaded))
	}

	var xfer *Split
	for _, s := range reloaded {
		if s.TransferAccountID.Valid {
			xfer = s
		}
	}
	if xfer == nil {
		t.Fatalf("transfer-line not found in reloaded splits")
	}
	if !xfer.TransferID.Valid || xfer.TransferID.ID.IsNil() {
		t.Errorf("transfer-line should have a transfer_id minted, got %v", xfer.TransferID)
	}
	if xfer.TransferAccountID.ID != savings.ID {
		t.Errorf("transfer-line.TransferAccountID = %v, want %v",
			xfer.TransferAccountID.ID, savings.ID)
	}

	pairedList, err := svc.ListByAccount(t.Context(), savings.ID)
	if err != nil {
		t.Fatalf("ListByAccount(savings) error = %v", err)
	}
	if len(pairedList) != 1 {
		t.Fatalf("expected 1 paired transaction in Savings, got %d", len(pairedList))
	}
	paired := pairedList[0]
	if !paired.Amount.Equal(types.MustNewMoney("300.00")) {
		t.Errorf("paired.Amount = %s, want 300.00", paired.Amount.String())
	}
	if !paired.TransferID.Valid || paired.TransferID.ID != xfer.TransferID.ID {
		t.Errorf("paired.TransferID = %v, want %v", paired.TransferID, xfer.TransferID)
	}
	if !paired.TransferAccountID.Valid || paired.TransferAccountID.ID != checking.ID {
		t.Errorf("paired.TransferAccountID = %v, want %v (parent's account)",
			paired.TransferAccountID, checking.ID)
	}
	if paired.AccountID != savings.ID {
		t.Errorf("paired.AccountID = %v, want %v (savings)",
			paired.AccountID, savings.ID)
	}
	if !paired.Date.Equal(parent.Date) {
		t.Errorf("paired.Date = %v, want parent date %v", paired.Date, parent.Date)
	}
	// The parent itself must not be marked as a transfer; only the split-item
	// carries the transfer linkage on the parent's side.
	parentReload, err := svc.GetByID(t.Context(), parent.ID)
	if err != nil {
		t.Fatalf("GetByID(parent) error = %v", err)
	}
	if parentReload.IsTransfer() {
		t.Errorf("parent transaction should not be a transfer; transfer_id should be NULL on parent row")
	}
}

// TestTransactionService_SelfTransfer_Rejected covers MS-006: a transfer-line
// whose target account equals the parent transaction's account must be
// rejected by validation.
func TestTransactionService_SelfTransfer_Rejected(t *testing.T) {
	svc, accountRepo := createTestTransactionService(t)
	checking := createTestAccount(t, accountRepo, "Checking")

	parent := NewTransaction(checking.ID, types.Today(), types.MustNewMoney("-100.00"))
	transferLine := &Split{
		BaseModel:         types.NewBaseModel(),
		TransactionID:     parent.ID,
		CategoryID:        types.NilID,
		Amount:            types.MustNewMoney("-100.00"),
		TransferAccountID: types.NullableID{ID: checking.ID, Valid: true},
	}

	err := svc.CreateWithSplits(t.Context(), parent, []*Split{transferLine})
	if err == nil {
		t.Fatal("CreateWithSplits() expected error for self-transfer, got nil")
	}
	if _, ok := errors.AsType[*types.ServiceValidationError](err); !ok {
		t.Errorf("Expected ServiceValidationError, got %T: %v", err, err)
	}

	// The parent must not have been persisted; the listing for the account is
	// empty.
	list, err := svc.ListByAccount(t.Context(), checking.ID)
	if err != nil {
		t.Fatalf("ListByAccount() error = %v", err)
	}
	if len(list) != 0 {
		t.Errorf("Expected no transactions after rejected self-transfer, got %d", len(list))
	}
}

// TestTransactionService_DeleteParent_DeletesAllPairs covers MS-008:
// deleting the parent transaction of a multi-line split with transfer-
// typed lines also deletes every paired counter-transaction in the
// target accounts.
func TestTransactionService_DeleteParent_DeletesAllPairs(t *testing.T) {
	database := createTestDB(t)
	txnRepo := NewRepository(database)
	splitRepo := NewSplitRepository(database)
	payeeRepo := payee.NewRepository(database)
	accountRepo := account.NewRepository(database)
	categoryRepo := category.NewRepository(database)

	svc := NewService(txnRepo, splitRepo, payeeRepo, accountRepo, nil, database)

	checking := createTestAccount(t, accountRepo, "Checking")
	savings := createTestAccount(t, accountRepo, "Savings")
	hsa := createTestAccount(t, accountRepo, "HSA")

	salary := category.NewCategory("Salary", category.TypeIncome)
	if err := categoryRepo.Create(t.Context(), salary); err != nil {
		t.Fatalf("Create salary category: %v", err)
	}

	// Parent net +500: salary +1000, transfer -300 to Savings, transfer -200 to HSA.
	parent := NewTransaction(checking.ID, types.Today(), types.MustNewMoney("500.00"))
	salaryLine := NewSplit(parent.ID, salary.ID, types.MustNewMoney("1000.00"))
	toSavings := &Split{
		BaseModel:         types.NewBaseModel(),
		TransactionID:     parent.ID,
		CategoryID:        types.NilID,
		Amount:            types.MustNewMoney("-300.00"),
		TransferAccountID: types.NullableID{ID: savings.ID, Valid: true},
	}
	toHSA := &Split{
		BaseModel:         types.NewBaseModel(),
		TransactionID:     parent.ID,
		CategoryID:        types.NilID,
		Amount:            types.MustNewMoney("-200.00"),
		TransferAccountID: types.NullableID{ID: hsa.ID, Valid: true},
	}
	if err := svc.CreateWithSplits(t.Context(), parent, []*Split{salaryLine, toSavings, toHSA}); err != nil {
		t.Fatalf("CreateWithSplits() error = %v", err)
	}

	// Sanity: both paired counter-transactions exist before delete.
	if list, err := svc.ListByAccount(t.Context(), savings.ID); err != nil {
		t.Fatalf("ListByAccount(savings): %v", err)
	} else if len(list) != 1 {
		t.Fatalf("expected 1 paired txn in Savings before parent delete, got %d", len(list))
	}
	if list, err := svc.ListByAccount(t.Context(), hsa.ID); err != nil {
		t.Fatalf("ListByAccount(hsa): %v", err)
	} else if len(list) != 1 {
		t.Fatalf("expected 1 paired txn in HSA before parent delete, got %d", len(list))
	}

	if err := svc.Delete(t.Context(), parent.ID); err != nil {
		t.Fatalf("Delete(parent) error = %v", err)
	}

	// All paired counter-transactions in target accounts are gone.
	if list, err := svc.ListByAccount(t.Context(), savings.ID); err != nil {
		t.Fatalf("ListByAccount(savings) after parent delete: %v", err)
	} else if len(list) != 0 {
		t.Errorf("expected 0 paired txns in Savings after parent delete, got %d", len(list))
	}
	if list, err := svc.ListByAccount(t.Context(), hsa.ID); err != nil {
		t.Fatalf("ListByAccount(hsa) after parent delete: %v", err)
	} else if len(list) != 0 {
		t.Errorf("expected 0 paired txns in HSA after parent delete, got %d", len(list))
	}

	// The parent itself, and its splits, are gone.
	if _, err := svc.GetByID(t.Context(), parent.ID); err == nil {
		t.Errorf("expected parent transaction to be deleted, but GetByID returned nil error")
	}
	if remaining, err := svc.GetSplits(t.Context(), parent.ID); err != nil {
		t.Fatalf("GetSplits() after parent delete: %v", err)
	} else if len(remaining) != 0 {
		t.Errorf("expected 0 splits on deleted parent, got %d", len(remaining))
	}
}

// TestUpdate_CounterpartAmount_Refused covers HIGH-07: an amount edit of the
// counterpart of a split's transfer line used to go onto the parent's line
// alone (MS-009), so the parent's splits no longer added up to its amount. It
// is now refused with CounterpartChangeError, which names the parent, and
// writes nothing. A memo edit of the counterpart, its own field, still saves.
func TestUpdate_CounterpartAmount_Refused(t *testing.T) {
	database := createTestDB(t)
	txnRepo := NewRepository(database)
	splitRepo := NewSplitRepository(database)
	payeeRepo := payee.NewRepository(database)
	accountRepo := account.NewRepository(database)
	categoryRepo := category.NewRepository(database)

	svc := NewService(txnRepo, splitRepo, payeeRepo, accountRepo, nil, database)

	checking := createTestAccount(t, accountRepo, "Checking")
	savings := createTestAccount(t, accountRepo, "Savings")

	salary := category.NewCategory("Salary", category.TypeIncome)
	if err := categoryRepo.Create(t.Context(), salary); err != nil {
		t.Fatalf("Create salary category: %v", err)
	}

	parent := NewTransaction(checking.ID, types.Today(), types.MustNewMoney("700.00"))
	salaryLine := NewSplit(parent.ID, salary.ID, types.MustNewMoney("1000.00"))
	transferLine := &Split{
		BaseModel:         types.NewBaseModel(),
		TransactionID:     parent.ID,
		CategoryID:        types.NilID,
		Amount:            types.MustNewMoney("-300.00"),
		TransferAccountID: types.NullableID{ID: savings.ID, Valid: true},
	}
	if err := svc.CreateWithSplits(t.Context(), parent, []*Split{salaryLine, transferLine}); err != nil {
		t.Fatalf("CreateWithSplits() error = %v", err)
	}

	pairedList, err := svc.ListByAccount(t.Context(), savings.ID)
	if err != nil {
		t.Fatalf("ListByAccount(savings) error = %v", err)
	}
	if len(pairedList) != 1 {
		t.Fatalf("expected 1 paired transaction in Savings, got %d", len(pairedList))
	}
	paired := pairedList[0]

	edit := *paired
	edit.Amount = types.MustNewMoney("400.00")
	err = svc.Update(t.Context(), &edit)
	var change *CounterpartChangeError
	if !errors.As(err, &change) {
		t.Fatalf("Update(paired amount) error = %v, want *CounterpartChangeError", err)
	}
	if change.Field != "amount" || change.ParentID != parent.ID.String() {
		t.Errorf("CounterpartChangeError = %+v, want field amount and parent %s", change, parent.ID)
	}

	pairedAfter, err := svc.GetByID(t.Context(), paired.ID)
	if err != nil {
		t.Fatalf("GetByID(paired): %v", err)
	}
	if !pairedAfter.Amount.Equal(types.MustNewMoney("300.00")) {
		t.Errorf("paired.Amount after refused edit = %s, want 300.00", pairedAfter.Amount)
	}
	after, err := svc.GetSplits(t.Context(), parent.ID)
	if err != nil {
		t.Fatalf("GetSplits(): %v", err)
	}
	for _, s := range after {
		if s.TransferAccountID.Valid && !s.Amount.Equal(types.MustNewMoney("-300.00")) {
			t.Errorf("parent transfer line after refused edit = %s, want -300.00", s.Amount)
		}
	}

	memo := *paired
	memo.SetMemo("from the paycheck")
	if err := svc.Update(t.Context(), &memo); err != nil {
		t.Fatalf("Update(paired memo) error = %v", err)
	}
	if got, err := svc.GetByID(t.Context(), paired.ID); err != nil {
		t.Fatalf("GetByID(paired): %v", err)
	} else if got.Memo.String != "from the paycheck" {
		t.Errorf("paired memo = %q, want %q", got.Memo.String, "from the paycheck")
	}
}

func TestTransactionService_StatusOperations(t *testing.T) {
	t.Run("ClearTransaction sets status to cleared", func(t *testing.T) {
		svc, accountRepo := createTestTransactionService(t)
		acct := createTestAccount(t, accountRepo, "Checking")

		amount, _ := types.NewMoney("-50.00")
		txn := NewTransaction(acct.ID, types.Today(), amount)
		if err := svc.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		if err := svc.ClearTransaction(t.Context(), txn.ID); err != nil {
			t.Fatalf("ClearTransaction() error = %v", err)
		}

		retrieved, _ := svc.GetByID(t.Context(), txn.ID)
		if retrieved.Status != StatusCleared {
			t.Errorf("Expected status cleared, got %s", retrieved.Status)
		}
	})

	t.Run("MarkTransactionUncleared sets status to uncleared", func(t *testing.T) {
		svc, accountRepo := createTestTransactionService(t)
		acct := createTestAccount(t, accountRepo, "Checking")

		amount, _ := types.NewMoney("-50.00")
		txn := NewTransaction(acct.ID, types.Today(), amount)
		if err := svc.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		// Clear first
		if err := svc.ClearTransaction(t.Context(), txn.ID); err != nil {
			t.Fatalf("ClearTransaction() error = %v", err)
		}

		// Then mark uncleared
		if err := svc.MarkTransactionUncleared(t.Context(), txn.ID); err != nil {
			t.Fatalf("MarkTransactionUncleared() error = %v", err)
		}

		retrieved, _ := svc.GetByID(t.Context(), txn.ID)
		if retrieved.Status != StatusUncleared {
			t.Errorf("Expected status uncleared, got %s", retrieved.Status)
		}
	})
}

// =============================================================================
// Search Tests
// =============================================================================

// createTestTransactionServiceWithCategories creates a test service with access
// to category and payee repos for search tests.
func createTestTransactionServiceWithCategories(t *testing.T) (
	*Service,
	*account.Repository,
	*category.Repository,
	*payee.Repository,
) {
	t.Helper()
	database := createTestDB(t)
	txnRepo := NewRepository(database)
	splitRepo := NewSplitRepository(database)
	payeeRepo := payee.NewRepository(database)
	accountRepo := account.NewRepository(database)
	categoryRepo := category.NewRepository(database)

	svc := NewService(txnRepo, splitRepo, payeeRepo, accountRepo, nil, database)
	return svc, accountRepo, categoryRepo, payeeRepo
}

func TestTransactionService_ListByAccountAndDateRange(t *testing.T) {
	t.Run("filters by both account and date range", func(t *testing.T) {
		svc, accountRepo := createTestTransactionService(t)
		account1 := createTestAccount(t, accountRepo, "Checking")
		account2 := createTestAccount(t, accountRepo, "Savings")

		amount, _ := types.NewMoney("-50.00")
		date1, _ := types.ParseDate("2024-01-15")
		date2, _ := types.ParseDate("2024-02-15")
		date3, _ := types.ParseDate("2024-03-15")

		// Account 1: Jan, Feb, Mar
		if err := svc.Create(t.Context(), NewTransaction(account1.ID, date1, amount)); err != nil {
			t.Fatalf("Create() error = %v", err)
		}
		if err := svc.Create(t.Context(), NewTransaction(account1.ID, date2, amount)); err != nil {
			t.Fatalf("Create() error = %v", err)
		}
		if err := svc.Create(t.Context(), NewTransaction(account1.ID, date3, amount)); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		// Account 2: Feb
		if err := svc.Create(t.Context(), NewTransaction(account2.ID, date2, amount)); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		startDate, _ := types.ParseDate("2024-01-01")
		endDate, _ := types.ParseDate("2024-02-28")

		txns, err := svc.ListByAccountAndDateRange(t.Context(), account1.ID, startDate, endDate)
		if err != nil {
			t.Fatalf("ListByAccountAndDateRange() error = %v", err)
		}
		if len(txns) != 2 {
			t.Errorf("Expected 2 transactions for account1 in range, got %d", len(txns))
		}

		txns2, err := svc.ListByAccountAndDateRange(t.Context(), account2.ID, startDate, endDate)
		if err != nil {
			t.Fatalf("ListByAccountAndDateRange() error = %v", err)
		}
		if len(txns2) != 1 {
			t.Errorf("Expected 1 transaction for account2 in range, got %d", len(txns2))
		}
	})
}

// =============================================================================
// Split Replace Tests
// =============================================================================

func TestTransactionService_ReplaceSplits(t *testing.T) {
	t.Run("replaces all splits", func(t *testing.T) {
		svc, accountRepo, categoryRepo, _ := createTestTransactionServiceWithCategories(t)
		acct := createTestAccount(t, accountRepo, "Checking")

		cat1 := category.NewCategory("Food", category.TypeExpense)
		cat2 := category.NewCategory("Household", category.TypeExpense)
		cat3 := category.NewCategory("Entertainment", category.TypeExpense)
		if err := categoryRepo.Create(t.Context(), cat1); err != nil {
			t.Fatalf("Failed to create category: %v", err)
		}
		if err := categoryRepo.Create(t.Context(), cat2); err != nil {
			t.Fatalf("Failed to create category: %v", err)
		}
		if err := categoryRepo.Create(t.Context(), cat3); err != nil {
			t.Fatalf("Failed to create category: %v", err)
		}

		amount, _ := types.NewMoney("-100.00")
		txn := NewTransaction(acct.ID, types.Today(), amount)

		splitAmount, _ := types.NewMoney("-100.00")
		origSplits := []*Split{
			NewSplit(txn.ID, cat1.ID, splitAmount),
		}

		if err := svc.CreateWithSplits(t.Context(), txn, origSplits); err != nil {
			t.Fatalf("CreateWithSplits() error = %v", err)
		}

		// Replace with two new splits
		newSplit1, _ := types.NewMoney("-70.00")
		newSplit2, _ := types.NewMoney("-30.00")
		newSplits := []*Split{
			NewSplit(txn.ID, cat2.ID, newSplit1),
			NewSplit(txn.ID, cat3.ID, newSplit2),
		}

		if err := svc.ReplaceSplits(t.Context(), txn.ID, newSplits); err != nil {
			t.Fatalf("ReplaceSplits() error = %v", err)
		}

		retrievedSplits, _ := svc.GetSplits(t.Context(), txn.ID)
		if len(retrievedSplits) != 2 {
			t.Errorf("Expected 2 splits after replace, got %d", len(retrievedSplits))
		}
	})

	t.Run("rejects replacement splits that do not sum to transaction amount", func(t *testing.T) {
		svc, accountRepo, categoryRepo, _ := createTestTransactionServiceWithCategories(t)
		acct := createTestAccount(t, accountRepo, "Checking")

		cat1 := category.NewCategory("Food", category.TypeExpense)
		cat2 := category.NewCategory("Household", category.TypeExpense)
		if err := categoryRepo.Create(t.Context(), cat1); err != nil {
			t.Fatalf("Failed to create category: %v", err)
		}
		if err := categoryRepo.Create(t.Context(), cat2); err != nil {
			t.Fatalf("Failed to create category: %v", err)
		}

		amount, _ := types.NewMoney("-100.00")
		txn := NewTransaction(acct.ID, types.Today(), amount)

		splitAmount, _ := types.NewMoney("-100.00")
		origSplits := []*Split{
			NewSplit(txn.ID, cat1.ID, splitAmount),
		}

		if err := svc.CreateWithSplits(t.Context(), txn, origSplits); err != nil {
			t.Fatalf("CreateWithSplits() error = %v", err)
		}

		// Try to replace with splits that don't sum correctly
		badAmount, _ := types.NewMoney("-50.00")
		badSplits := []*Split{
			NewSplit(txn.ID, cat2.ID, badAmount),
		}

		err := svc.ReplaceSplits(t.Context(), txn.ID, badSplits)
		if err == nil {
			t.Error("ReplaceSplits() expected error for mismatched totals")
		}
	})
}

// =============================================================================
// Transfer Update Tests
// =============================================================================

// =============================================================================
// Void Transaction Tests
// =============================================================================

func TestTransactionService_Update_VoidGuard(t *testing.T) {
	t.Run("rejects editing a void transaction", func(t *testing.T) {
		svc, accountRepo := createTestTransactionService(t)
		acct := createTestAccount(t, accountRepo, "Checking")

		amount, _ := types.NewMoney("-50.00")
		txn := NewTransaction(acct.ID, types.Today(), amount)
		if err := svc.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		if err := svc.VoidTransaction(t.Context(), txn.ID); err != nil {
			t.Fatalf("VoidTransaction() error = %v", err)
		}

		// Try to update the void transaction
		retrieved, _ := svc.GetByID(t.Context(), txn.ID)
		newAmount, _ := types.NewMoney("-100.00")
		retrieved.Amount = newAmount
		retrieved.Status = StatusUncleared

		err := svc.Update(t.Context(), retrieved)
		if err == nil {
			t.Error("Update() expected error for void transaction")
		}
		if _, ok := errors.AsType[*IsVoidError](err); !ok {
			t.Errorf("Expected TransactionIsVoidError, got %T: %v", err, err)
		}
	})

	t.Run("rejects editing a reconciled transaction", func(t *testing.T) {
		svc, accountRepo := createTestTransactionService(t)
		acct := createTestAccount(t, accountRepo, "Checking")

		amount, _ := types.NewMoney("-50.00")
		txn := NewTransaction(acct.ID, types.Today(), amount)
		if err := svc.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		if err := svc.txnRepo.UpdateStatus(t.Context(), txn.ID, StatusReconciled); err != nil {
			t.Fatalf("UpdateStatus(reconciled) error = %v", err)
		}

		// Try to update the reconciled transaction
		retrieved, _ := svc.GetByID(t.Context(), txn.ID)
		newAmount, _ := types.NewMoney("-100.00")
		retrieved.Amount = newAmount

		err := svc.Update(t.Context(), retrieved)
		if err == nil {
			t.Error("Update() expected error for reconciled transaction")
		}
		if _, ok := errors.AsType[*IsReconciledError](err); !ok {
			t.Errorf("Expected TransactionIsReconciledError, got %T: %v", err, err)
		}
	})

	// The edit guard reads the row's current status; it does not remember that the
	// row was ever reconciled. reconciliation.Service unlocks a row by writing the
	// prior status back through Repository.UpdateStatus (reconciliation_service.go:391),
	// so this walks the same two writes and asserts the guard follows the column.
	t.Run("allows editing once a reconciled transaction returns to cleared", func(t *testing.T) {
		svc, accountRepo := createTestTransactionService(t)
		acct := createTestAccount(t, accountRepo, "Checking")

		amount, _ := types.NewMoney("-50.00")
		txn := NewTransaction(acct.ID, types.Today(), amount)
		if err := svc.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		if err := svc.txnRepo.UpdateStatus(t.Context(), txn.ID, StatusReconciled); err != nil {
			t.Fatalf("UpdateStatus(reconciled) error = %v", err)
		}
		locked, _ := svc.GetByID(t.Context(), txn.ID)
		newAmount, _ := types.NewMoney("-100.00")
		locked.Amount = newAmount
		if _, ok := errors.AsType[*IsReconciledError](svc.Update(t.Context(), locked)); !ok {
			t.Fatal("Update() should be refused while the transaction is reconciled")
		}

		if err := svc.txnRepo.UpdateStatus(t.Context(), txn.ID, StatusCleared); err != nil {
			t.Fatalf("UpdateStatus(cleared) error = %v", err)
		}
		retrieved, _ := svc.GetByID(t.Context(), txn.ID)
		retrieved.Amount = newAmount
		if err := svc.Update(t.Context(), retrieved); err != nil {
			t.Fatalf("Update() should succeed once cleared, got error: %v", err)
		}

		final, _ := svc.GetByID(t.Context(), txn.ID)
		if !final.Amount.Equal(newAmount) {
			t.Errorf("Expected amount %s after edit, got %s", newAmount.String(), final.Amount.String())
		}
	})
}

// =============================================================================
// Reconciled Transaction Locking Tests
// =============================================================================

func TestTransactionService_StatusOperations_ReconciledGuard(t *testing.T) {
	t.Run("rejects ClearTransaction on reconciled", func(t *testing.T) {
		svc, accountRepo := createTestTransactionService(t)
		acct := createTestAccount(t, accountRepo, "Checking")

		amount, _ := types.NewMoney("-50.00")
		txn := NewTransaction(acct.ID, types.Today(), amount)
		if err := svc.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create() error = %v", err)
		}
		if err := svc.txnRepo.UpdateStatus(t.Context(), txn.ID, StatusReconciled); err != nil {
			t.Fatalf("UpdateStatus(reconciled) error = %v", err)
		}

		err := svc.ClearTransaction(t.Context(), txn.ID)
		if err == nil {
			t.Error("ClearTransaction() expected error for reconciled transaction")
		}
		if _, ok := errors.AsType[*IsReconciledError](err); !ok {
			t.Errorf("Expected TransactionIsReconciledError, got %T: %v", err, err)
		}
	})

	t.Run("rejects MarkTransactionUncleared on reconciled", func(t *testing.T) {
		svc, accountRepo := createTestTransactionService(t)
		acct := createTestAccount(t, accountRepo, "Checking")

		amount, _ := types.NewMoney("-50.00")
		txn := NewTransaction(acct.ID, types.Today(), amount)
		if err := svc.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create() error = %v", err)
		}
		if err := svc.txnRepo.UpdateStatus(t.Context(), txn.ID, StatusReconciled); err != nil {
			t.Fatalf("UpdateStatus(reconciled) error = %v", err)
		}

		err := svc.MarkTransactionUncleared(t.Context(), txn.ID)
		if err == nil {
			t.Error("MarkTransactionUncleared() expected error for reconciled transaction")
		}
		if _, ok := errors.AsType[*IsReconciledError](err); !ok {
			t.Errorf("Expected TransactionIsReconciledError, got %T: %v", err, err)
		}
	})

	t.Run("rejects ClearTransaction on void", func(t *testing.T) {
		svc, accountRepo := createTestTransactionService(t)
		acct := createTestAccount(t, accountRepo, "Checking")

		amount, _ := types.NewMoney("-50.00")
		txn := NewTransaction(acct.ID, types.Today(), amount)
		if err := svc.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create() error = %v", err)
		}
		if err := svc.VoidTransaction(t.Context(), txn.ID); err != nil {
			t.Fatalf("VoidTransaction() error = %v", err)
		}

		err := svc.ClearTransaction(t.Context(), txn.ID)
		if err == nil {
			t.Error("ClearTransaction() expected error for void transaction")
		}
		if _, ok := errors.AsType[*IsVoidError](err); !ok {
			t.Errorf("Expected TransactionIsVoidError, got %T: %v", err, err)
		}
	})

	t.Run("rejects MarkTransactionUncleared on void", func(t *testing.T) {
		svc, accountRepo := createTestTransactionService(t)
		acct := createTestAccount(t, accountRepo, "Checking")

		amount, _ := types.NewMoney("-50.00")
		txn := NewTransaction(acct.ID, types.Today(), amount)
		if err := svc.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create() error = %v", err)
		}
		if err := svc.VoidTransaction(t.Context(), txn.ID); err != nil {
			t.Fatalf("VoidTransaction() error = %v", err)
		}

		err := svc.MarkTransactionUncleared(t.Context(), txn.ID)
		if err == nil {
			t.Error("MarkTransactionUncleared() expected error for void transaction")
		}
		if _, ok := errors.AsType[*IsVoidError](err); !ok {
			t.Errorf("Expected TransactionIsVoidError, got %T: %v", err, err)
		}
	})

}

func TestTransactionService_SplitOperations_ReconciledGuard(t *testing.T) {
	t.Run("rejects ReplaceSplits on reconciled transaction", func(t *testing.T) {
		svc, accountRepo, categoryRepo, _ := createTestTransactionServiceWithCategories(t)
		acct := createTestAccount(t, accountRepo, "Checking")

		cat1 := category.NewCategory("Food", category.TypeExpense)
		cat2 := category.NewCategory("Household", category.TypeExpense)
		if err := categoryRepo.Create(t.Context(), cat1); err != nil {
			t.Fatalf("Failed to create category: %v", err)
		}
		if err := categoryRepo.Create(t.Context(), cat2); err != nil {
			t.Fatalf("Failed to create category: %v", err)
		}

		// Create transaction and reconcile it (no splits needed for ReplaceSplits guard test)
		amount, _ := types.NewMoney("-100.00")
		txn := NewTransaction(acct.ID, types.Today(), amount)
		if err := svc.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create() error = %v", err)
		}
		if err := svc.txnRepo.UpdateStatus(t.Context(), txn.ID, StatusReconciled); err != nil {
			t.Fatalf("UpdateStatus(reconciled) error = %v", err)
		}

		splitAmount, _ := types.NewMoney("-100.00")
		newSplits := []*Split{
			NewSplit(txn.ID, cat2.ID, splitAmount),
		}

		err := svc.ReplaceSplits(t.Context(), txn.ID, newSplits)
		if err == nil {
			t.Error("ReplaceSplits() expected error for reconciled transaction")
		}
		if _, ok := errors.AsType[*IsReconciledError](err); !ok {
			t.Errorf("Expected TransactionIsReconciledError, got %T: %v", err, err)
		}
	})
}
