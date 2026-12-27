package investment

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// =============================================================================
// Helpers
// =============================================================================

func createTestService(t *testing.T) (*Service, *account.Repository) {
	t.Helper()
	database := createTestDB(t)
	invRepo := NewRepository(database)
	accountRepo := account.NewRepository(database)
	positionRepo := NewPositionRepository(database)
	lotRepo := NewLotRepository(database)
	transactionLotRepo := NewTransactionLotRepository(database)
	priceRepo := price.NewRepository(database)
	caRepo := NewCorporateActionRepository(database)
	svc := NewService(invRepo, accountRepo, positionRepo, lotRepo, transactionLotRepo, priceRepo, caRepo, database)
	return svc, accountRepo
}

func createInvAccount(t *testing.T, repo *account.Repository, name string) *account.Account {
	t.Helper()
	acct := account.NewAccount(name, account.TypeInvestment, "USD", types.ZeroMoney, types.NewDate(2000, time.January, 1))
	if err := repo.Create(t.Context(), acct); err != nil {
		t.Fatalf("Failed to create investment account: %v", err)
	}
	return acct
}

func createCheckAccount(t *testing.T, repo *account.Repository, name string) *account.Account {
	t.Helper()
	acct := account.NewAccount(name, account.TypeChecking, "USD", types.ZeroMoney, types.NewDate(2000, time.January, 1))
	if err := repo.Create(t.Context(), acct); err != nil {
		t.Fatalf("Failed to create checking account: %v", err)
	}
	return acct
}

// testServiceEnv holds all repos/services needed for buy/sell tests.
type testServiceEnv struct {
	svc                *Service
	valSvc             *ValuationService
	editSvc            *EditService
	invRepo            *Repository
	accountRepo        *account.Repository
	secRepo            *security.Repository
	priceRepo          *price.Repository
	positionRepo       *PositionRepository
	lotRepo            *LotRepository
	transactionLotRepo *TransactionLotRepository
	caRepo             *CorporateActionRepository
	db                 *db.DB
}

func createFullTestService(t *testing.T) *testServiceEnv {
	t.Helper()
	database := createTestDB(t)
	invRepo := NewRepository(database)
	accountRepo := account.NewRepository(database)
	secRepo := security.NewRepository(database)
	priceRepo := price.NewRepository(database)
	positionRepo := NewPositionRepository(database)
	lotRepo := NewLotRepository(database)
	transactionLotRepo := NewTransactionLotRepository(database)
	caRepo := NewCorporateActionRepository(database)
	svc := NewService(invRepo, accountRepo, positionRepo, lotRepo, transactionLotRepo, priceRepo, caRepo, database)
	valSvc := NewValuationService(invRepo, accountRepo, positionRepo, lotRepo, transactionLotRepo, priceRepo, caRepo, database)
	return &testServiceEnv{
		svc:                svc,
		valSvc:             valSvc,
		editSvc:            NewEditService(svc),
		invRepo:            invRepo,
		accountRepo:        accountRepo,
		secRepo:            secRepo,
		priceRepo:          priceRepo,
		positionRepo:       positionRepo,
		lotRepo:            lotRepo,
		transactionLotRepo: transactionLotRepo,
		caRepo:             caRepo,
		db:                 database,
	}
}

func createLotTrackingAccount(t *testing.T, repo *account.Repository, name string) *account.Account {
	t.Helper()
	acct := account.NewAccount(name, account.TypeInvestment, "USD", types.ZeroMoney, types.NewDate(2000, time.January, 1))
	acct.TrackLots = true
	if err := repo.Create(t.Context(), acct); err != nil {
		t.Fatalf("Failed to create lot-tracking account: %v", err)
	}
	return acct
}

func createSec(t *testing.T, repo *security.Repository, ticker string) *security.Security {
	t.Helper()
	sec := security.NewSecurity(ticker, ticker+" Corp", security.TypeStock)
	if err := repo.Create(t.Context(), sec); err != nil {
		t.Fatalf("Failed to create security: %v", err)
	}
	return sec
}

// =============================================================================
// SM-066: Deposit
// =============================================================================

func TestService_Deposit(t *testing.T) {
	t.Parallel()
	t.Run("deposit increases cash position", func(t *testing.T) {
		svc, accountRepo := createTestService(t)
		acct := createInvAccount(t, accountRepo, "Brokerage")
		date := types.NewDate(2024, time.March, 15)

		txn, err := svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("1000.00"), "")
		if err != nil {
			t.Fatalf("Deposit() error = %v", err)
		}

		if txn == nil {
			t.Fatal("Deposit() returned nil transaction")
		}
		if txn.Type != TransactionTypeDeposit {
			t.Errorf("Expected type deposit, got %s", txn.Type)
		}
		if txn.TotalAmount.String() != "1000" {
			t.Errorf("Expected total amount '1000', got %q", txn.TotalAmount.String())
		}

		// Verify cash balance increased
		balance, err := svc.GetCashBalance(t.Context(), acct.ID)
		if err != nil {
			t.Fatalf("GetCashBalance() error = %v", err)
		}
		if balance.String() != "1000" {
			t.Errorf("Expected cash balance '1000', got %q", balance.String())
		}
	})

	t.Run("deposit creates transaction record", func(t *testing.T) {
		svc, accountRepo := createTestService(t)
		acct := createInvAccount(t, accountRepo, "Brokerage")
		date := types.NewDate(2024, time.March, 15)

		txn, err := svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("500.00"), "Initial deposit")
		if err != nil {
			t.Fatalf("Deposit() error = %v", err)
		}

		if txn.Memo.String != "Initial deposit" {
			t.Errorf("Expected memo 'Initial deposit', got %q", txn.Memo.String)
		}
		if txn.Status != TransactionStatusPending {
			t.Errorf("Expected status pending, got %s", txn.Status)
		}
	})

	t.Run("deposit rejects non-investment account", func(t *testing.T) {
		svc, accountRepo := createTestService(t)
		acct := createCheckAccount(t, accountRepo, "Checking")
		date := types.NewDate(2024, time.March, 15)

		_, err := svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("1000.00"), "")
		if err == nil {
			t.Fatal("Deposit() expected error for non-investment account")
		}
		if _, ok := errors.AsType[*account.NotInvestmentError](err); !ok {
			t.Errorf("Expected NotInvestmentError, got %T: %v", err, err)
		}
	})

	t.Run("deposit rejects non-positive amount", func(t *testing.T) {
		svc, accountRepo := createTestService(t)
		acct := createInvAccount(t, accountRepo, "Brokerage")
		date := types.NewDate(2024, time.March, 15)

		_, err := svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("0.00"), "")
		if err == nil {
			t.Fatal("Deposit() expected error for zero amount")
		}

		_, err = svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("-100.00"), "")
		if err == nil {
			t.Fatal("Deposit() expected error for negative amount")
		}
	})

	t.Run("multiple deposits accumulate", func(t *testing.T) {
		svc, accountRepo := createTestService(t)
		acct := createInvAccount(t, accountRepo, "Brokerage")
		date := types.NewDate(2024, time.March, 15)

		_, err := svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("1000.00"), "")
		if err != nil {
			t.Fatalf("First Deposit() error = %v", err)
		}

		_, err = svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("500.00"), "")
		if err != nil {
			t.Fatalf("Second Deposit() error = %v", err)
		}

		balance, err := svc.GetCashBalance(t.Context(), acct.ID)
		if err != nil {
			t.Fatalf("GetCashBalance() error = %v", err)
		}
		if balance.String() != "1500" {
			t.Errorf("Expected cash balance '1500', got %q", balance.String())
		}
	})
}

// =============================================================================
// SM-067: Withdrawal
// =============================================================================

func TestService_Withdrawal(t *testing.T) {
	t.Parallel()
	t.Run("withdrawal decreases cash position", func(t *testing.T) {
		svc, accountRepo := createTestService(t)
		acct := createInvAccount(t, accountRepo, "Brokerage")
		date := types.NewDate(2024, time.March, 15)

		// Deposit first
		_, err := svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("1000.00"), "")
		if err != nil {
			t.Fatalf("Deposit() error = %v", err)
		}

		// Withdraw
		txn, err := svc.Withdrawal(t.Context(), acct.ID, date, types.MustNewMoney("400.00"), "")
		if err != nil {
			t.Fatalf("Withdrawal() error = %v", err)
		}

		if txn.Type != TransactionTypeWithdrawal {
			t.Errorf("Expected type withdrawal, got %s", txn.Type)
		}

		// Verify balance
		balance, err := svc.GetCashBalance(t.Context(), acct.ID)
		if err != nil {
			t.Fatalf("GetCashBalance() error = %v", err)
		}
		if balance.String() != "600" {
			t.Errorf("Expected cash balance '600', got %q", balance.String())
		}
	})

	t.Run("withdrawal creates transaction record", func(t *testing.T) {
		svc, accountRepo := createTestService(t)
		acct := createInvAccount(t, accountRepo, "Brokerage")
		date := types.NewDate(2024, time.March, 15)

		_, _ = svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("1000.00"), "")

		txn, err := svc.Withdrawal(t.Context(), acct.ID, date, types.MustNewMoney("200.00"), "Withdraw for bills")
		if err != nil {
			t.Fatalf("Withdrawal() error = %v", err)
		}

		if txn.Memo.String != "Withdraw for bills" {
			t.Errorf("Expected memo 'Withdraw for bills', got %q", txn.Memo.String)
		}
		// Withdrawal is stored as negative
		if !txn.TotalAmount.IsNegative() {
			t.Errorf("Expected negative total amount, got %s", txn.TotalAmount.String())
		}
	})

	t.Run("withdrawal allows insufficient cash (negative balance)", func(t *testing.T) {
		svc, accountRepo := createTestService(t)
		acct := createInvAccount(t, accountRepo, "Brokerage")
		date := types.NewDate(2024, time.March, 15)

		// Deposit only 100
		_, _ = svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("100.00"), "")

		// Withdraw 200 — cash goes negative; no error
		_, err := svc.Withdrawal(t.Context(), acct.ID, date, types.MustNewMoney("200.00"), "")
		if err != nil {
			t.Fatalf("Withdrawal() unexpected error: %v", err)
		}

		balance, err := svc.GetCashBalance(t.Context(), acct.ID)
		if err != nil {
			t.Fatalf("GetCashBalance() error = %v", err)
		}
		if balance.String() != "-100" {
			t.Errorf("Expected cash balance '-100', got %q", balance.String())
		}
	})

	t.Run("withdrawal allows zero cash balance (negative balance)", func(t *testing.T) {
		svc, accountRepo := createTestService(t)
		acct := createInvAccount(t, accountRepo, "Brokerage")
		date := types.NewDate(2024, time.March, 15)

		_, err := svc.Withdrawal(t.Context(), acct.ID, date, types.MustNewMoney("1.00"), "")
		if err != nil {
			t.Fatalf("Withdrawal() unexpected error: %v", err)
		}

		balance, err := svc.GetCashBalance(t.Context(), acct.ID)
		if err != nil {
			t.Fatalf("GetCashBalance() error = %v", err)
		}
		if balance.String() != "-1" {
			t.Errorf("Expected cash balance '-1', got %q", balance.String())
		}
	})

	t.Run("withdrawal rejects non-investment account", func(t *testing.T) {
		svc, accountRepo := createTestService(t)
		acct := createCheckAccount(t, accountRepo, "Checking")
		date := types.NewDate(2024, time.March, 15)

		_, err := svc.Withdrawal(t.Context(), acct.ID, date, types.MustNewMoney("100.00"), "")
		if err == nil {
			t.Fatal("Withdrawal() expected error for non-investment account")
		}
		if _, ok := errors.AsType[*account.NotInvestmentError](err); !ok {
			t.Errorf("Expected NotInvestmentError, got %T: %v", err, err)
		}
	})

	t.Run("withdrawal rejects non-positive amount", func(t *testing.T) {
		svc, accountRepo := createTestService(t)
		acct := createInvAccount(t, accountRepo, "Brokerage")
		date := types.NewDate(2024, time.March, 15)

		_, err := svc.Withdrawal(t.Context(), acct.ID, date, types.MustNewMoney("0.00"), "")
		if err == nil {
			t.Fatal("Withdrawal() expected error for zero amount")
		}
	})
}

// =============================================================================
// SM-068: Interest
// =============================================================================

func TestService_Interest(t *testing.T) {
	t.Parallel()
	t.Run("interest increases cash position", func(t *testing.T) {
		svc, accountRepo := createTestService(t)
		acct := createInvAccount(t, accountRepo, "Brokerage")
		date := types.NewDate(2024, time.March, 15)

		// Deposit first
		_, _ = svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("1000.00"), "")

		txn, err := svc.Interest(t.Context(), acct.ID, date, types.MustNewMoney("25.50"), "")
		if err != nil {
			t.Fatalf("Interest() error = %v", err)
		}

		if txn.Type != TransactionTypeInterest {
			t.Errorf("Expected type interest, got %s", txn.Type)
		}
		if txn.TotalAmount.String() != "25.5" {
			t.Errorf("Expected total amount '25.5', got %q", txn.TotalAmount.String())
		}

		// Verify balance
		balance, err := svc.GetCashBalance(t.Context(), acct.ID)
		if err != nil {
			t.Fatalf("GetCashBalance() error = %v", err)
		}
		if balance.String() != "1025.5" {
			t.Errorf("Expected cash balance '1025.5', got %q", balance.String())
		}
	})

	t.Run("interest creates transaction with correct type", func(t *testing.T) {
		svc, accountRepo := createTestService(t)
		acct := createInvAccount(t, accountRepo, "Brokerage")
		date := types.NewDate(2024, time.June, 30)

		txn, err := svc.Interest(t.Context(), acct.ID, date, types.MustNewMoney("12.34"), "Q2 interest")
		if err != nil {
			t.Fatalf("Interest() error = %v", err)
		}

		if txn.Type != TransactionTypeInterest {
			t.Errorf("Expected type interest, got %s", txn.Type)
		}
		if txn.Memo.String != "Q2 interest" {
			t.Errorf("Expected memo 'Q2 interest', got %q", txn.Memo.String)
		}
		if txn.Status != TransactionStatusPending {
			t.Errorf("Expected status pending, got %s", txn.Status)
		}
	})

	t.Run("interest rejects non-investment account", func(t *testing.T) {
		svc, accountRepo := createTestService(t)
		acct := createCheckAccount(t, accountRepo, "Checking")
		date := types.NewDate(2024, time.March, 15)

		_, err := svc.Interest(t.Context(), acct.ID, date, types.MustNewMoney("10.00"), "")
		if err == nil {
			t.Fatal("Interest() expected error for non-investment account")
		}
		if _, ok := errors.AsType[*account.NotInvestmentError](err); !ok {
			t.Errorf("Expected NotInvestmentError, got %T: %v", err, err)
		}
	})

	t.Run("interest rejects non-positive amount", func(t *testing.T) {
		svc, accountRepo := createTestService(t)
		acct := createInvAccount(t, accountRepo, "Brokerage")
		date := types.NewDate(2024, time.March, 15)

		_, err := svc.Interest(t.Context(), acct.ID, date, types.MustNewMoney("0.00"), "")
		if err == nil {
			t.Fatal("Interest() expected error for zero amount")
		}

		_, err = svc.Interest(t.Context(), acct.ID, date, types.MustNewMoney("-5.00"), "")
		if err == nil {
			t.Fatal("Interest() expected error for negative amount")
		}
	})

	t.Run("interest works on zero balance account", func(t *testing.T) {
		svc, accountRepo := createTestService(t)
		acct := createInvAccount(t, accountRepo, "Brokerage")
		date := types.NewDate(2024, time.March, 15)

		// Interest on zero balance should work (e.g., margin interest credit)
		txn, err := svc.Interest(t.Context(), acct.ID, date, types.MustNewMoney("5.00"), "")
		if err != nil {
			t.Fatalf("Interest() error = %v", err)
		}
		if txn == nil {
			t.Fatal("Interest() returned nil transaction")
		}

		balance, err := svc.GetCashBalance(t.Context(), acct.ID)
		if err != nil {
			t.Fatalf("GetCashBalance() error = %v", err)
		}
		if balance.String() != "5" {
			t.Errorf("Expected cash balance '5', got %q", balance.String())
		}
	})
}

// =============================================================================
// SM-069: Fee
// =============================================================================

func TestService_Fee(t *testing.T) {
	t.Parallel()
	t.Run("fee decreases cash position", func(t *testing.T) {
		svc, accountRepo := createTestService(t)
		acct := createInvAccount(t, accountRepo, "Brokerage")
		date := types.NewDate(2024, time.March, 15)

		// Deposit first
		_, _ = svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("1000.00"), "")

		txn, err := svc.Fee(t.Context(), acct.ID, date, types.MustNewMoney("9.95"), "")
		if err != nil {
			t.Fatalf("Fee() error = %v", err)
		}

		if txn.Type != TransactionTypeFee {
			t.Errorf("Expected type fee, got %s", txn.Type)
		}

		// Verify balance
		balance, err := svc.GetCashBalance(t.Context(), acct.ID)
		if err != nil {
			t.Fatalf("GetCashBalance() error = %v", err)
		}
		if balance.String() != "990.05" {
			t.Errorf("Expected cash balance '990.05', got %q", balance.String())
		}
	})

	t.Run("fee stores memo", func(t *testing.T) {
		svc, accountRepo := createTestService(t)
		acct := createInvAccount(t, accountRepo, "Brokerage")
		date := types.NewDate(2024, time.March, 15)

		_, _ = svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("1000.00"), "")

		txn, err := svc.Fee(t.Context(), acct.ID, date, types.MustNewMoney("25.00"), "Annual account fee")
		if err != nil {
			t.Fatalf("Fee() error = %v", err)
		}

		if txn.Memo.String != "Annual account fee" {
			t.Errorf("Expected memo 'Annual account fee', got %q", txn.Memo.String)
		}
		// Fee is stored as negative
		if !txn.TotalAmount.IsNegative() {
			t.Errorf("Expected negative total amount, got %s", txn.TotalAmount.String())
		}
	})

	t.Run("fee allows insufficient cash (negative balance)", func(t *testing.T) {
		svc, accountRepo := createTestService(t)
		acct := createInvAccount(t, accountRepo, "Brokerage")
		date := types.NewDate(2024, time.March, 15)

		// Deposit only 10
		_, _ = svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10.00"), "")

		// Fee of 50 — cash goes negative; no error
		_, err := svc.Fee(t.Context(), acct.ID, date, types.MustNewMoney("50.00"), "")
		if err != nil {
			t.Fatalf("Fee() unexpected error: %v", err)
		}

		balance, err := svc.GetCashBalance(t.Context(), acct.ID)
		if err != nil {
			t.Fatalf("GetCashBalance() error = %v", err)
		}
		if balance.String() != "-40" {
			t.Errorf("Expected cash balance '-40', got %q", balance.String())
		}
	})

	t.Run("fee allows zero cash balance (negative balance)", func(t *testing.T) {
		svc, accountRepo := createTestService(t)
		acct := createInvAccount(t, accountRepo, "Brokerage")
		date := types.NewDate(2024, time.March, 15)

		_, err := svc.Fee(t.Context(), acct.ID, date, types.MustNewMoney("1.00"), "")
		if err != nil {
			t.Fatalf("Fee() unexpected error: %v", err)
		}

		balance, err := svc.GetCashBalance(t.Context(), acct.ID)
		if err != nil {
			t.Fatalf("GetCashBalance() error = %v", err)
		}
		if balance.String() != "-1" {
			t.Errorf("Expected cash balance '-1', got %q", balance.String())
		}
	})

	t.Run("fee rejects non-investment account", func(t *testing.T) {
		svc, accountRepo := createTestService(t)
		acct := createCheckAccount(t, accountRepo, "Checking")
		date := types.NewDate(2024, time.March, 15)

		_, err := svc.Fee(t.Context(), acct.ID, date, types.MustNewMoney("10.00"), "")
		if err == nil {
			t.Fatal("Fee() expected error for non-investment account")
		}
		if _, ok := errors.AsType[*account.NotInvestmentError](err); !ok {
			t.Errorf("Expected NotInvestmentError, got %T: %v", err, err)
		}
	})

	t.Run("fee rejects non-positive amount", func(t *testing.T) {
		svc, accountRepo := createTestService(t)
		acct := createInvAccount(t, accountRepo, "Brokerage")
		date := types.NewDate(2024, time.March, 15)

		_, err := svc.Fee(t.Context(), acct.ID, date, types.MustNewMoney("0.00"), "")
		if err == nil {
			t.Fatal("Fee() expected error for zero amount")
		}
	})
}

// =============================================================================
// SM-070: GetCashBalance
// =============================================================================

func TestService_GetCashBalance(t *testing.T) {
	t.Parallel()
	t.Run("empty account has zero balance", func(t *testing.T) {
		svc, accountRepo := createTestService(t)
		acct := createInvAccount(t, accountRepo, "Brokerage")

		balance, err := svc.GetCashBalance(t.Context(), acct.ID)
		if err != nil {
			t.Fatalf("GetCashBalance() error = %v", err)
		}
		if !balance.IsZero() {
			t.Errorf("Expected zero balance, got %q", balance.String())
		}
	})

	t.Run("computes balance from mixed transactions", func(t *testing.T) {
		svc, accountRepo := createTestService(t)
		acct := createInvAccount(t, accountRepo, "Brokerage")
		date := types.NewDate(2024, time.March, 15)

		// Deposit 1000
		_, _ = svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("1000.00"), "")
		// Interest 25
		_, _ = svc.Interest(t.Context(), acct.ID, date, types.MustNewMoney("25.00"), "")
		// Fee 10
		_, _ = svc.Fee(t.Context(), acct.ID, date, types.MustNewMoney("10.00"), "")
		// Withdrawal 200
		_, _ = svc.Withdrawal(t.Context(), acct.ID, date, types.MustNewMoney("200.00"), "")

		// Expected: 1000 + 25 - 10 - 200 = 815
		balance, err := svc.GetCashBalance(t.Context(), acct.ID)
		if err != nil {
			t.Fatalf("GetCashBalance() error = %v", err)
		}
		if balance.String() != "815" {
			t.Errorf("Expected cash balance '815', got %q", balance.String())
		}
	})
}

// =============================================================================
// SM-076: Buy transaction (non-lot-tracking account)
// =============================================================================

func TestService_Buy_NonLotTracking(t *testing.T) {
	t.Parallel()
	t.Run("buy adds shares to position and deducts cash", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		// Deposit cash first
		_, err := env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		if err != nil {
			t.Fatalf("Deposit() error = %v", err)
		}

		totalAmount := types.MustNewMoney("1850.00")
		shares := types.MustNewQuantity("10")
		txn, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, shares, &totalAmount, nil, types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("Buy() error = %v", err)
		}

		// Verify transaction created
		if txn.Type != TransactionTypeBuy {
			t.Errorf("Expected type buy, got %s", txn.Type)
		}
		if !txn.HasSecurity() || txn.SecurityID.ID != sec.ID {
			t.Error("Expected transaction to reference security")
		}
		if !txn.HasShares() || txn.Shares.Quantity.String() != "10" {
			t.Errorf("Expected shares 10, got %s", txn.Shares.Quantity.String())
		}
		// Buy TotalAmount stored as negative (deducting from cash)
		if txn.TotalAmount.String() != "-1850" {
			t.Errorf("Expected total amount '-1850', got %q", txn.TotalAmount.String())
		}
		// Price per share should be computed: 1850/10 = 185
		if !txn.HasPricePerShare() || txn.PricePerShare.Money.String() != "185" {
			t.Errorf("Expected price_per_share '185', got %q", txn.PricePerShare.Money.String())
		}

		// Verify position updated
		pos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), acct.ID, sec.ID)
		if err != nil {
			t.Fatalf("GetByAccountAndSecurity() error = %v", err)
		}
		if pos.Shares.String() != "10" {
			t.Errorf("Expected position shares '10', got %q", pos.Shares.String())
		}
		if pos.AverageCostPerShare.String() != "185" {
			t.Errorf("Expected avg cost '185', got %q", pos.AverageCostPerShare.String())
		}

		// Verify cash deducted
		balance, err := env.svc.GetCashBalance(t.Context(), acct.ID)
		if err != nil {
			t.Fatalf("GetCashBalance() error = %v", err)
		}
		if balance.String() != "8150" {
			t.Errorf("Expected cash balance '8150', got %q", balance.String())
		}
	})

	t.Run("buy updates weighted average cost on second purchase", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("20000.00"), "")

		// First buy: 10 shares at $100
		total1 := types.MustNewMoney("1000.00")
		shares1 := types.MustNewQuantity("10")
		_, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, shares1, &total1, nil, types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("First Buy() error = %v", err)
		}

		// Second buy: 10 shares at $200
		total2 := types.MustNewMoney("2000.00")
		shares2 := types.MustNewQuantity("10")
		_, err = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, shares2, &total2, nil, types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("Second Buy() error = %v", err)
		}

		// Weighted avg: (1000 + 2000) / 20 = 150
		pos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), acct.ID, sec.ID)
		if err != nil {
			t.Fatalf("GetByAccountAndSecurity() error = %v", err)
		}
		if pos.Shares.String() != "20" {
			t.Errorf("Expected position shares '20', got %q", pos.Shares.String())
		}
		if pos.AverageCostPerShare.String() != "150" {
			t.Errorf("Expected avg cost '150', got %q", pos.AverageCostPerShare.String())
		}
	})

	t.Run("buy with shares and price_per_share auto-fills total", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "MSFT")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")

		price := types.MustNewMoney("185.00")
		shares := types.MustNewQuantity("10")
		txn, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, shares, nil, &price, types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("Buy() error = %v", err)
		}

		// Total should be 10 * 185 = 1850
		if txn.TotalAmount.String() != "-1850" {
			t.Errorf("Expected total amount '-1850', got %q", txn.TotalAmount.String())
		}
	})

	t.Run("buy with commission", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "GOOG")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")

		total := types.MustNewMoney("1854.95")
		shares := types.MustNewQuantity("10")
		commission := types.MustNewMoney("4.95")
		txn, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, shares, &total, nil, commission, "")
		if err != nil {
			t.Fatalf("Buy() error = %v", err)
		}

		// Price per share = (1854.95 - 4.95) / 10 = 185
		if !txn.HasPricePerShare() || txn.PricePerShare.Money.String() != "185" {
			t.Errorf("Expected price_per_share '185', got %q", txn.PricePerShare.Money.String())
		}
		if !txn.Commission.Valid || txn.Commission.Money.String() != "4.95" {
			t.Errorf("Expected commission '4.95', got %q", txn.Commission.Money.String())
		}

		// Cash deducted by full total amount (including commission)
		balance, err := env.svc.GetCashBalance(t.Context(), acct.ID)
		if err != nil {
			t.Fatalf("GetCashBalance() error = %v", err)
		}
		if balance.String() != "8145.05" {
			t.Errorf("Expected cash balance '8145.05', got %q", balance.String())
		}
	})

	t.Run("buy allows insufficient cash (negative balance)", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		// Only deposit 100
		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("100.00"), "")

		// Buy 1850 — cash goes negative; no error (same-day data-entry use case)
		total := types.MustNewMoney("1850.00")
		shares := types.MustNewQuantity("10")
		_, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, shares, &total, nil, types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("Buy() unexpected error: %v", err)
		}

		balance, err := env.svc.GetCashBalance(t.Context(), acct.ID)
		if err != nil {
			t.Fatalf("GetCashBalance() error = %v", err)
		}
		if balance.String() != "-1750" {
			t.Errorf("Expected cash balance '-1750', got %q", balance.String())
		}
	})

	t.Run("buy rejects non-investment account", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createCheckAccount(t, env.accountRepo, "Checking")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		total := types.MustNewMoney("100.00")
		shares := types.MustNewQuantity("1")
		_, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, shares, &total, nil, types.ZeroMoney, "")
		if err == nil {
			t.Fatal("Buy() expected error for non-investment account")
		}
		if _, ok := errors.AsType[*account.NotInvestmentError](err); !ok {
			t.Errorf("Expected NotInvestmentError, got %T: %v", err, err)
		}
	})

	t.Run("buy creates transaction record with memo", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")

		total := types.MustNewMoney("1850.00")
		shares := types.MustNewQuantity("10")
		txn, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, shares, &total, nil, types.ZeroMoney, "Long term hold")
		if err != nil {
			t.Fatalf("Buy() error = %v", err)
		}

		if txn.Status != TransactionStatusPending {
			t.Errorf("Expected status pending, got %s", txn.Status)
		}
		if txn.Memo.String != "Long term hold" {
			t.Errorf("Expected memo 'Long term hold', got %q", txn.Memo.String)
		}
	})

	t.Run("buy does not create lot for non-lot-tracking account", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")

		total := types.MustNewMoney("1850.00")
		shares := types.MustNewQuantity("10")
		_, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, shares, &total, nil, types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("Buy() error = %v", err)
		}

		// Verify no lots created
		lots, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, true)
		if err != nil {
			t.Fatalf("ListByAccountAndSecurity() error = %v", err)
		}
		if len(lots) != 0 {
			t.Errorf("Expected 0 lots for non-lot-tracking account, got %d", len(lots))
		}
	})
}

// =============================================================================
// SM-077: Buy transaction (lot-tracking account)
// =============================================================================

func TestService_Buy_LotTracking(t *testing.T) {
	t.Parallel()
	t.Run("buy creates new lot with correct fields", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")

		total := types.MustNewMoney("1850.00")
		shares := types.MustNewQuantity("10")
		txn, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, shares, &total, nil, types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("Buy() error = %v", err)
		}

		// Verify lot created
		lots, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)
		if err != nil {
			t.Fatalf("ListByAccountAndSecurity() error = %v", err)
		}
		if len(lots) != 1 {
			t.Fatalf("Expected 1 lot, got %d", len(lots))
		}

		lot := lots[0]
		if lot.Shares.String() != "10" {
			t.Errorf("Expected lot shares '10', got %q", lot.Shares.String())
		}
		if lot.OriginalShares.String() != "10" {
			t.Errorf("Expected original shares '10', got %q", lot.OriginalShares.String())
		}
		if lot.CostPerShare.String() != "185" {
			t.Errorf("Expected cost_per_share '185', got %q", lot.CostPerShare.String())
		}
		if lot.PurchaseDate != date {
			t.Errorf("Expected purchase_date %v, got %v", date, lot.PurchaseDate)
		}
		if lot.SourceTransactionID != txn.ID {
			t.Errorf("Expected source_transaction_id %s, got %s", txn.ID, lot.SourceTransactionID)
		}
		if lot.Closed {
			t.Error("Expected lot to not be closed")
		}
	})

	t.Run("buy deducts total from cash", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("5000.00"), "")

		total := types.MustNewMoney("1850.00")
		shares := types.MustNewQuantity("10")
		_, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, shares, &total, nil, types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("Buy() error = %v", err)
		}

		balance, err := env.svc.GetCashBalance(t.Context(), acct.ID)
		if err != nil {
			t.Fatalf("GetCashBalance() error = %v", err)
		}
		if balance.String() != "3150" {
			t.Errorf("Expected cash balance '3150', got %q", balance.String())
		}
	})

	t.Run("buy creates transaction record", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "MSFT")
		date := types.NewDate(2024, time.June, 1)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")

		total := types.MustNewMoney("2000.00")
		shares := types.MustNewQuantity("5")
		txn, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, shares, &total, nil, types.ZeroMoney, "Initial position")
		if err != nil {
			t.Fatalf("Buy() error = %v", err)
		}

		if txn.Type != TransactionTypeBuy {
			t.Errorf("Expected type buy, got %s", txn.Type)
		}
		if txn.TotalAmount.String() != "-2000" {
			t.Errorf("Expected total '-2000', got %q", txn.TotalAmount.String())
		}
		if txn.Memo.String != "Initial position" {
			t.Errorf("Expected memo 'Initial position', got %q", txn.Memo.String)
		}
	})

	t.Run("multiple buys create separate lots", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date1 := types.NewDate(2024, time.March, 1)
		date2 := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date1, types.MustNewMoney("20000.00"), "")

		// First buy: 10 shares at $100
		total1 := types.MustNewMoney("1000.00")
		shares1 := types.MustNewQuantity("10")
		_, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date1, shares1, &total1, nil, types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("First Buy() error = %v", err)
		}

		// Second buy: 5 shares at $200
		total2 := types.MustNewMoney("1000.00")
		shares2 := types.MustNewQuantity("5")
		_, err = env.svc.Buy(t.Context(), acct.ID, sec.ID, date2, shares2, &total2, nil, types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("Second Buy() error = %v", err)
		}

		lots, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)
		if err != nil {
			t.Fatalf("ListByAccountAndSecurity() error = %v", err)
		}
		if len(lots) != 2 {
			t.Fatalf("Expected 2 lots, got %d", len(lots))
		}

		// First lot (ordered by purchase_date ASC)
		if lots[0].Shares.String() != "10" {
			t.Errorf("Expected first lot shares '10', got %q", lots[0].Shares.String())
		}
		if lots[0].CostPerShare.String() != "100" {
			t.Errorf("Expected first lot cost '100', got %q", lots[0].CostPerShare.String())
		}

		// Second lot
		if lots[1].Shares.String() != "5" {
			t.Errorf("Expected second lot shares '5', got %q", lots[1].Shares.String())
		}
		if lots[1].CostPerShare.String() != "200" {
			t.Errorf("Expected second lot cost '200', got %q", lots[1].CostPerShare.String())
		}
	})

	t.Run("buy allows insufficient cash for lot-tracking (negative balance)", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("100.00"), "")

		total := types.MustNewMoney("1850.00")
		shares := types.MustNewQuantity("10")
		_, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, shares, &total, nil, types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("Buy() unexpected error: %v", err)
		}

		balance, err := env.svc.GetCashBalance(t.Context(), acct.ID)
		if err != nil {
			t.Fatalf("GetCashBalance() error = %v", err)
		}
		if balance.String() != "-1750" {
			t.Errorf("Expected cash balance '-1750', got %q", balance.String())
		}
	})

	t.Run("buy with commission in lot-tracking creates lot with net cost", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "GOOG")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")

		total := types.MustNewMoney("1854.95")
		shares := types.MustNewQuantity("10")
		commission := types.MustNewMoney("4.95")
		_, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, shares, &total, nil, commission, "")
		if err != nil {
			t.Fatalf("Buy() error = %v", err)
		}

		lots, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)
		if err != nil {
			t.Fatalf("ListByAccountAndSecurity() error = %v", err)
		}
		if len(lots) != 1 {
			t.Fatalf("Expected 1 lot, got %d", len(lots))
		}

		// Cost per share = (1854.95 - 4.95) / 10 = 185
		if lots[0].CostPerShare.String() != "185" {
			t.Errorf("Expected lot cost_per_share '185', got %q", lots[0].CostPerShare.String())
		}
	})
}

// =============================================================================
// SM-078: Sell transaction (non-lot-tracking account)
// =============================================================================

func TestService_Sell_NonLotTracking(t *testing.T) {
	t.Parallel()
	t.Run("sell reduces position shares and adds cash", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		// Deposit cash and buy shares
		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1850.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		// Sell 5 shares at $200 each = $1000
		sellTotal := types.MustNewMoney("1000.00")
		sellShares := types.MustNewQuantity("5")
		txn, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, date, sellShares, &sellTotal, nil, types.ZeroMoney, "", nil)
		if err != nil {
			t.Fatalf("Sell() error = %v", err)
		}

		// Verify transaction
		if txn.Type != TransactionTypeSell {
			t.Errorf("Expected type sell, got %s", txn.Type)
		}
		if !txn.HasSecurity() || txn.SecurityID.ID != sec.ID {
			t.Error("Expected transaction to reference security")
		}
		if !txn.HasShares() || txn.Shares.Quantity.String() != "5" {
			t.Errorf("Expected shares 5, got %s", txn.Shares.Quantity.String())
		}
		// Sell TotalAmount stored as positive (adding to cash)
		if txn.TotalAmount.String() != "1000" {
			t.Errorf("Expected total amount '1000', got %q", txn.TotalAmount.String())
		}
		// Price per share: 1000/5 = 200
		if !txn.HasPricePerShare() || txn.PricePerShare.Money.String() != "200" {
			t.Errorf("Expected price_per_share '200', got %q", txn.PricePerShare.Money.String())
		}

		// Verify position reduced
		pos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), acct.ID, sec.ID)
		if err != nil {
			t.Fatalf("GetByAccountAndSecurity() error = %v", err)
		}
		if pos.Shares.String() != "5" {
			t.Errorf("Expected position shares '5', got %q", pos.Shares.String())
		}
		// Average cost unchanged
		if pos.AverageCostPerShare.String() != "185" {
			t.Errorf("Expected avg cost '185', got %q", pos.AverageCostPerShare.String())
		}

		// Verify cash increased: 10000 - 1850 (buy) + 1000 (sell) = 9150
		balance, err := env.svc.GetCashBalance(t.Context(), acct.ID)
		if err != nil {
			t.Fatalf("GetCashBalance() error = %v", err)
		}
		if balance.String() != "9150" {
			t.Errorf("Expected cash balance '9150', got %q", balance.String())
		}
	})

	t.Run("selling more than held returns error", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1000.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		// Try to sell 20 when only 10 held
		sellTotal := types.MustNewMoney("2000.00")
		sellShares := types.MustNewQuantity("20")
		_, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, date, sellShares, &sellTotal, nil, types.ZeroMoney, "", nil)
		if err == nil {
			t.Fatal("Sell() expected error for insufficient shares")
		}
		if _, ok := errors.AsType[*InsufficientSharesError](err); !ok {
			t.Errorf("Expected InsufficientSharesError, got %T: %v", err, err)
		}
	})

	t.Run("position removed when shares reach 0", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1850.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		// Sell all 10 shares
		sellTotal := types.MustNewMoney("2000.00")
		sellShares := types.MustNewQuantity("10")
		_, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, date, sellShares, &sellTotal, nil, types.ZeroMoney, "", nil)
		if err != nil {
			t.Fatalf("Sell() error = %v", err)
		}

		// Position should have zero shares (deleted)
		pos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), acct.ID, sec.ID)
		if err != nil {
			t.Fatalf("GetByAccountAndSecurity() error = %v", err)
		}
		if !pos.Shares.IsZero() {
			t.Errorf("Expected zero shares after full sell, got %q", pos.Shares.String())
		}
	})

	t.Run("sell with commission", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "GOOG")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1850.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		// Sell 5 shares, proceeds 995.05 after a 4.95 commission
		sellTotal := types.MustNewMoney("995.05")
		sellShares := types.MustNewQuantity("5")
		commission := types.MustNewMoney("4.95")
		txn, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, date, sellShares, &sellTotal, nil, commission, "", nil)
		if err != nil {
			t.Fatalf("Sell() error = %v", err)
		}

		// Price per share = (995.05 + 4.95) / 5 = 200
		if !txn.HasPricePerShare() || txn.PricePerShare.Money.String() != "200" {
			t.Errorf("Expected price_per_share '200', got %q", txn.PricePerShare.Money.String())
		}
		if !txn.Commission.Valid || txn.Commission.Money.String() != "4.95" {
			t.Errorf("Expected commission '4.95', got %q", txn.Commission.Money.String())
		}
	})

	t.Run("sell with shares and price_per_share auto-fills total", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "MSFT")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1850.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		price := types.MustNewMoney("200.00")
		sellShares := types.MustNewQuantity("5")
		txn, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, date, sellShares, nil, &price, types.ZeroMoney, "", nil)
		if err != nil {
			t.Fatalf("Sell() error = %v", err)
		}

		// Total should be 5 * 200 = 1000
		if txn.TotalAmount.String() != "1000" {
			t.Errorf("Expected total amount '1000', got %q", txn.TotalAmount.String())
		}
	})

	t.Run("sell creates transaction record with memo", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1850.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		sellTotal := types.MustNewMoney("1000.00")
		sellShares := types.MustNewQuantity("5")
		txn, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, date, sellShares, &sellTotal, nil, types.ZeroMoney, "Taking profits", nil)
		if err != nil {
			t.Fatalf("Sell() error = %v", err)
		}

		if txn.Status != TransactionStatusPending {
			t.Errorf("Expected status pending, got %s", txn.Status)
		}
		if txn.Memo.String != "Taking profits" {
			t.Errorf("Expected memo 'Taking profits', got %q", txn.Memo.String)
		}
	})

	t.Run("sell rejects non-investment account", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createCheckAccount(t, env.accountRepo, "Checking")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		sellTotal := types.MustNewMoney("100.00")
		sellShares := types.MustNewQuantity("1")
		_, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, date, sellShares, &sellTotal, nil, types.ZeroMoney, "", nil)
		if err == nil {
			t.Fatal("Sell() expected error for non-investment account")
		}
		if _, ok := errors.AsType[*account.NotInvestmentError](err); !ok {
			t.Errorf("Expected NotInvestmentError, got %T: %v", err, err)
		}
	})

	t.Run("sell does not create lots for non-lot-tracking account", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1850.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		sellTotal := types.MustNewMoney("1000.00")
		sellShares := types.MustNewQuantity("5")
		_, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, date, sellShares, &sellTotal, nil, types.ZeroMoney, "", nil)
		if err != nil {
			t.Fatalf("Sell() error = %v", err)
		}

		// No lots should exist
		lots, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, true)
		if err != nil {
			t.Fatalf("ListByAccountAndSecurity() error = %v", err)
		}
		if len(lots) != 0 {
			t.Errorf("Expected 0 lots for non-lot-tracking account, got %d", len(lots))
		}
	})
}

// =============================================================================
// SM-079: Sell transaction (lot-tracking account)
// =============================================================================

func TestService_Sell_LotTracking(t *testing.T) {
	t.Parallel()
	t.Run("sell reduces lot shares and adds cash", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1850.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		// Get the lot
		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)
		if len(lots) != 1 {
			t.Fatalf("Expected 1 lot, got %d", len(lots))
		}

		// Sell 5 shares from the lot
		sellTotal := types.MustNewMoney("1000.00")
		sellShares := types.MustNewQuantity("5")
		allocs := []SellLotAllocation{{LotID: lots[0].ID, Shares: types.MustNewQuantity("5")}}
		txn, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, date, sellShares, &sellTotal, nil, types.ZeroMoney, "", allocs)
		if err != nil {
			t.Fatalf("Sell() error = %v", err)
		}

		if txn.Type != TransactionTypeSell {
			t.Errorf("Expected type sell, got %s", txn.Type)
		}
		if txn.TotalAmount.String() != "1000" {
			t.Errorf("Expected total '1000', got %q", txn.TotalAmount.String())
		}

		// Verify lot reduced
		updatedLots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)
		if len(updatedLots) != 1 {
			t.Fatalf("Expected 1 open lot, got %d", len(updatedLots))
		}
		if updatedLots[0].Shares.String() != "5" {
			t.Errorf("Expected lot shares '5', got %q", updatedLots[0].Shares.String())
		}

		// Verify cash: 10000 - 1850 + 1000 = 9150
		balance, _ := env.svc.GetCashBalance(t.Context(), acct.ID)
		if balance.String() != "9150" {
			t.Errorf("Expected cash balance '9150', got %q", balance.String())
		}
	})

	t.Run("lot closed when all shares sold", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1850.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)

		// Sell all 10 shares
		sellTotal := types.MustNewMoney("2000.00")
		sellShares := types.MustNewQuantity("10")
		allocs := []SellLotAllocation{{LotID: lots[0].ID, Shares: types.MustNewQuantity("10")}}
		_, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, date, sellShares, &sellTotal, nil, types.ZeroMoney, "", allocs)
		if err != nil {
			t.Fatalf("Sell() error = %v", err)
		}

		// No open lots
		openLots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)
		if len(openLots) != 0 {
			t.Errorf("Expected 0 open lots, got %d", len(openLots))
		}

		// Closed lot should exist
		allLots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, true)
		if len(allLots) != 1 {
			t.Fatalf("Expected 1 total lot, got %d", len(allLots))
		}
		if !allLots[0].Closed {
			t.Error("Expected lot to be closed")
		}
	})

	t.Run("junction record created linking transaction to lot", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1850.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)

		sellTotal := types.MustNewMoney("1000.00")
		sellShares := types.MustNewQuantity("5")
		allocs := []SellLotAllocation{{LotID: lots[0].ID, Shares: types.MustNewQuantity("5")}}
		txn, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, date, sellShares, &sellTotal, nil, types.ZeroMoney, "", allocs)
		if err != nil {
			t.Fatalf("Sell() error = %v", err)
		}

		// Verify junction records
		tls, err := env.transactionLotRepo.GetByTransaction(t.Context(), txn.ID)
		if err != nil {
			t.Fatalf("GetByTransaction() error = %v", err)
		}
		if len(tls) != 1 {
			t.Fatalf("Expected 1 transaction lot, got %d", len(tls))
		}
		if tls[0].LotID != lots[0].ID {
			t.Errorf("Expected lot ID %s, got %s", lots[0].ID, tls[0].LotID)
		}
		if tls[0].Shares.String() != "5" {
			t.Errorf("Expected junction shares '5', got %q", tls[0].Shares.String())
		}
	})

	t.Run("sell from multiple lots", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date1 := types.NewDate(2024, time.March, 1)
		date2 := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date1, types.MustNewMoney("20000.00"), "")

		// Buy lot 1: 10 shares at $100
		total1 := types.MustNewMoney("1000.00")
		shares1 := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date1, shares1, &total1, nil, types.ZeroMoney, "")

		// Buy lot 2: 5 shares at $200
		total2 := types.MustNewMoney("1000.00")
		shares2 := types.MustNewQuantity("5")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date2, shares2, &total2, nil, types.ZeroMoney, "")

		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)
		if len(lots) != 2 {
			t.Fatalf("Expected 2 lots, got %d", len(lots))
		}

		// Sell 8 shares: 5 from lot 1, 3 from lot 2
		sellTotal := types.MustNewMoney("2000.00")
		sellShares := types.MustNewQuantity("8")
		allocs := []SellLotAllocation{
			{LotID: lots[0].ID, Shares: types.MustNewQuantity("5")},
			{LotID: lots[1].ID, Shares: types.MustNewQuantity("3")},
		}
		txn, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, date2, sellShares, &sellTotal, nil, types.ZeroMoney, "", allocs)
		if err != nil {
			t.Fatalf("Sell() error = %v", err)
		}

		// Verify lots updated
		updatedLots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)
		if len(updatedLots) != 2 {
			t.Fatalf("Expected 2 open lots, got %d", len(updatedLots))
		}
		// Lot 1: 10 - 5 = 5
		if updatedLots[0].Shares.String() != "5" {
			t.Errorf("Expected lot 1 shares '5', got %q", updatedLots[0].Shares.String())
		}
		// Lot 2: 5 - 3 = 2
		if updatedLots[1].Shares.String() != "2" {
			t.Errorf("Expected lot 2 shares '2', got %q", updatedLots[1].Shares.String())
		}

		// Verify junction records
		tls, _ := env.transactionLotRepo.GetByTransaction(t.Context(), txn.ID)
		if len(tls) != 2 {
			t.Fatalf("Expected 2 transaction lots, got %d", len(tls))
		}
	})

	// A sell with no lot allocations on a lot-tracking account was refused
	// ("lot allocations required"). From the owner's decision (HIGH-42) it
	// takes its shares FIFO from the lots open on its date.
	t.Run("sell with no lot allocations takes the shares FIFO", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1850.00")
		for _, d := range []types.Date{date.AddDays(-1), date} {
			if _, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, d, types.MustNewQuantity("4"), &buyTotal, nil, types.ZeroMoney, ""); err != nil {
				t.Fatal(err)
			}
		}

		// Sell without lot allocations
		sellTotal := types.MustNewMoney("1000.00")
		sellShares := types.MustNewQuantity("5")
		if _, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, date, sellShares, &sellTotal, nil, types.ZeroMoney, "", nil); err != nil {
			t.Fatalf("Sell() with no lot allocations: %v", err)
		}
		lots, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, true)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, l := range lots {
			got = append(got, fmt.Sprintf("%s %s closed=%t", l.PurchaseDate, l.Shares, l.Closed))
		}
		slices.Sort(got)
		if want := []string{"2024-03-14 0 closed=true", "2024-03-15 3 closed=false"}; !slices.Equal(got, want) {
			t.Errorf("lots = %v, want %v (4 from the older lot, then 1)", got, want)
		}
	})

	t.Run("total shares across lots must equal sell shares", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1850.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)

		// Sell 5 shares but allocate only 3
		sellTotal := types.MustNewMoney("1000.00")
		sellShares := types.MustNewQuantity("5")
		allocs := []SellLotAllocation{{LotID: lots[0].ID, Shares: types.MustNewQuantity("3")}}
		_, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, date, sellShares, &sellTotal, nil, types.ZeroMoney, "", allocs)
		if err == nil {
			t.Fatal("Sell() expected error for mismatched lot allocation")
		}
		if _, ok := errors.AsType[*LotAllocationMismatchError](err); !ok {
			t.Errorf("Expected LotAllocationMismatchError, got %T: %v", err, err)
		}
	})

	t.Run("proceeds added to cash", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("5000.00"), "")
		buyTotal := types.MustNewMoney("1000.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)

		sellTotal := types.MustNewMoney("1500.00")
		sellShares := types.MustNewQuantity("10")
		allocs := []SellLotAllocation{{LotID: lots[0].ID, Shares: types.MustNewQuantity("10")}}
		_, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, date, sellShares, &sellTotal, nil, types.ZeroMoney, "", allocs)
		if err != nil {
			t.Fatalf("Sell() error = %v", err)
		}

		// Cash: 5000 - 1000 (buy) + 1500 (sell) = 5500
		balance, _ := env.svc.GetCashBalance(t.Context(), acct.ID)
		if balance.String() != "5500" {
			t.Errorf("Expected cash balance '5500', got %q", balance.String())
		}
	})
}

// =============================================================================
// SM-080: Sell validation: lot selection
// =============================================================================

func TestService_Sell_LotValidation(t *testing.T) {
	t.Parallel()
	t.Run("selling from non-existent lot returns error", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1850.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		// Use a fake lot ID
		fakeLotID := types.NewID()
		sellTotal := types.MustNewMoney("1000.00")
		sellShares := types.MustNewQuantity("5")
		allocs := []SellLotAllocation{{LotID: fakeLotID, Shares: types.MustNewQuantity("5")}}
		_, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, date, sellShares, &sellTotal, nil, types.ZeroMoney, "", allocs)
		if err == nil {
			t.Fatal("Sell() expected error for non-existent lot")
		}
		if _, ok := errors.AsType[*LotNotFoundError](err); !ok {
			t.Errorf("Expected LotNotFoundError, got %T: %v", err, err)
		}
	})

	t.Run("selling more shares than lot holds returns error", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1000.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)

		// Try to sell 20 from a lot that only has 10
		sellTotal := types.MustNewMoney("2000.00")
		sellShares := types.MustNewQuantity("20")
		allocs := []SellLotAllocation{{LotID: lots[0].ID, Shares: types.MustNewQuantity("20")}}
		_, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, date, sellShares, &sellTotal, nil, types.ZeroMoney, "", allocs)
		if err == nil {
			t.Fatal("Sell() expected error for lot insufficient shares")
		}
		if _, ok := errors.AsType[*LotInsufficientSharesError](err); !ok {
			t.Errorf("Expected LotInsufficientSharesError, got %T: %v", err, err)
		}
	})

	t.Run("selling from lot in different account returns error", func(t *testing.T) {
		env := createFullTestService(t)
		acct1 := createLotTrackingAccount(t, env.accountRepo, "Brokerage 1")
		acct2 := createLotTrackingAccount(t, env.accountRepo, "Brokerage 2")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		// Buy in account 1
		_, _ = env.svc.Deposit(t.Context(), acct1.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1850.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct1.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct1.ID, sec.ID, false)

		// Try to sell from account 2 using account 1's lot
		_, _ = env.svc.Deposit(t.Context(), acct2.ID, date, types.MustNewMoney("10000.00"), "")
		sellTotal := types.MustNewMoney("1000.00")
		sellShares := types.MustNewQuantity("5")
		allocs := []SellLotAllocation{{LotID: lots[0].ID, Shares: types.MustNewQuantity("5")}}
		_, err := env.svc.Sell(t.Context(), acct2.ID, sec.ID, date, sellShares, &sellTotal, nil, types.ZeroMoney, "", allocs)
		if err == nil {
			t.Fatal("Sell() expected error for lot in wrong account")
		}
		if _, ok := errors.AsType[*LotWrongAccountError](err); !ok {
			t.Errorf("Expected LotWrongAccountError, got %T: %v", err, err)
		}
	})

	t.Run("partial lot sell works", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1000.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)

		// Sell only 3 of 10 shares
		sellTotal := types.MustNewMoney("600.00")
		sellShares := types.MustNewQuantity("3")
		allocs := []SellLotAllocation{{LotID: lots[0].ID, Shares: types.MustNewQuantity("3")}}
		_, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, date, sellShares, &sellTotal, nil, types.ZeroMoney, "", allocs)
		if err != nil {
			t.Fatalf("Sell() error = %v", err)
		}

		// Lot should have 7 remaining
		updatedLots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)
		if len(updatedLots) != 1 {
			t.Fatalf("Expected 1 open lot, got %d", len(updatedLots))
		}
		if updatedLots[0].Shares.String() != "7" {
			t.Errorf("Expected lot shares '7', got %q", updatedLots[0].Shares.String())
		}
		if updatedLots[0].Closed {
			t.Error("Expected lot to remain open")
		}
	})
}

// =============================================================================
// SM-081: Auto-create price on buy
// =============================================================================

func TestService_Buy_AutoCreatesPrice(t *testing.T) {
	t.Parallel()
	t.Run("buy creates price record with source=transaction", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")

		totalAmount := types.MustNewMoney("1850.00")
		shares := types.MustNewQuantity("10")
		_, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, shares, &totalAmount, nil, types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("Buy() error = %v", err)
		}

		// Verify price was created
		p, err := env.priceRepo.GetBySecurityAndDate(t.Context(), sec.ID, date)
		if err != nil {
			t.Fatalf("GetBySecurityAndDate() error = %v, expected price to be auto-created", err)
		}
		if p.Price.String() != "185" {
			t.Errorf("Expected price '185', got %q", p.Price.String())
		}
		if p.Source != price.SourceTransaction {
			t.Errorf("Expected source 'transaction', got %q", p.Source.String())
		}
	})

	t.Run("buy does not overwrite existing manual price", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		// Create a manual price first
		manualPrice := price.NewPrice(sec.ID, date, types.MustNewMoney("190.00"), price.SourceManual)
		if err := env.priceRepo.Create(t.Context(), manualPrice); err != nil {
			t.Fatalf("Create manual price error = %v", err)
		}

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")

		totalAmount := types.MustNewMoney("1850.00")
		shares := types.MustNewQuantity("10")
		_, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, shares, &totalAmount, nil, types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("Buy() error = %v", err)
		}

		// Verify existing manual price was preserved
		p, err := env.priceRepo.GetBySecurityAndDate(t.Context(), sec.ID, date)
		if err != nil {
			t.Fatalf("GetBySecurityAndDate() error = %v", err)
		}
		if p.Price.String() != "190" {
			t.Errorf("Expected manual price '190' preserved, got %q", p.Price.String())
		}
		if p.Source != price.SourceManual {
			t.Errorf("Expected source 'manual' preserved, got %q", p.Source.String())
		}
	})

	t.Run("buy does not overwrite existing import price", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		// Create an import price first
		importPrice := price.NewPrice(sec.ID, date, types.MustNewMoney("192.00"), price.SourceImport)
		if err := env.priceRepo.Create(t.Context(), importPrice); err != nil {
			t.Fatalf("Create import price error = %v", err)
		}

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")

		totalAmount := types.MustNewMoney("1850.00")
		shares := types.MustNewQuantity("10")
		_, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, shares, &totalAmount, nil, types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("Buy() error = %v", err)
		}

		// Verify existing import price was preserved
		p, err := env.priceRepo.GetBySecurityAndDate(t.Context(), sec.ID, date)
		if err != nil {
			t.Fatalf("GetBySecurityAndDate() error = %v", err)
		}
		if p.Price.String() != "192" {
			t.Errorf("Expected import price '192' preserved, got %q", p.Price.String())
		}
		if p.Source != price.SourceImport {
			t.Errorf("Expected source 'import' preserved, got %q", p.Source.String())
		}
	})

	t.Run("buy with lot tracking also creates price", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "MSFT")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")

		totalAmount := types.MustNewMoney("3000.00")
		shares := types.MustNewQuantity("10")
		_, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, shares, &totalAmount, nil, types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("Buy() error = %v", err)
		}

		p, err := env.priceRepo.GetBySecurityAndDate(t.Context(), sec.ID, date)
		if err != nil {
			t.Fatalf("GetBySecurityAndDate() error = %v, expected price to be auto-created", err)
		}
		if p.Price.String() != "300" {
			t.Errorf("Expected price '300', got %q", p.Price.String())
		}
		if p.Source != price.SourceTransaction {
			t.Errorf("Expected source 'transaction', got %q", p.Source.String())
		}
	})
}

// =============================================================================
// SM-082: Auto-create price on sell
// =============================================================================

func TestService_Sell_AutoCreatesPrice(t *testing.T) {
	t.Parallel()
	t.Run("sell creates price record with source=transaction", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		buyDate := types.NewDate(2024, time.March, 15)
		sellDate := types.NewDate(2024, time.April, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, buyDate, types.MustNewMoney("10000.00"), "")

		// Buy shares first
		buyTotal := types.MustNewMoney("1850.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, buyDate, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		// Sell some shares at a different date
		sellTotal := types.MustNewMoney("2000.00")
		sellShares := types.MustNewQuantity("5")
		_, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, sellDate, sellShares, &sellTotal, nil, types.ZeroMoney, "", nil)
		if err != nil {
			t.Fatalf("Sell() error = %v", err)
		}

		// Verify price was created for the sell date
		p, err := env.priceRepo.GetBySecurityAndDate(t.Context(), sec.ID, sellDate)
		if err != nil {
			t.Fatalf("GetBySecurityAndDate() error = %v, expected price to be auto-created", err)
		}
		// 2000/5 = 400
		if p.Price.String() != "400" {
			t.Errorf("Expected price '400', got %q", p.Price.String())
		}
		if p.Source != price.SourceTransaction {
			t.Errorf("Expected source 'transaction', got %q", p.Source.String())
		}
	})

	t.Run("sell does not overwrite existing manual price", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		buyDate := types.NewDate(2024, time.March, 15)
		sellDate := types.NewDate(2024, time.April, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, buyDate, types.MustNewMoney("10000.00"), "")

		buyTotal := types.MustNewMoney("1850.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, buyDate, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		// Create a manual price for the sell date
		manualPrice := price.NewPrice(sec.ID, sellDate, types.MustNewMoney("410.00"), price.SourceManual)
		if err := env.priceRepo.Create(t.Context(), manualPrice); err != nil {
			t.Fatalf("Create manual price error = %v", err)
		}

		sellTotal := types.MustNewMoney("2000.00")
		sellShares := types.MustNewQuantity("5")
		_, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, sellDate, sellShares, &sellTotal, nil, types.ZeroMoney, "", nil)
		if err != nil {
			t.Fatalf("Sell() error = %v", err)
		}

		// Verify existing manual price was preserved
		p, err := env.priceRepo.GetBySecurityAndDate(t.Context(), sec.ID, sellDate)
		if err != nil {
			t.Fatalf("GetBySecurityAndDate() error = %v", err)
		}
		if p.Price.String() != "410" {
			t.Errorf("Expected manual price '410' preserved, got %q", p.Price.String())
		}
		if p.Source != price.SourceManual {
			t.Errorf("Expected source 'manual' preserved, got %q", p.Source.String())
		}
	})

	t.Run("sell with lot tracking also creates price", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "MSFT")
		buyDate := types.NewDate(2024, time.March, 15)
		sellDate := types.NewDate(2024, time.April, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, buyDate, types.MustNewMoney("10000.00"), "")

		buyTotal := types.MustNewMoney("3000.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, buyDate, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		// Get the lot for the sell allocation
		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)
		if len(lots) == 0 {
			t.Fatal("Expected at least one lot after buy")
		}

		sellTotal := types.MustNewMoney("2500.00")
		sellShares := types.MustNewQuantity("5")
		allocs := []SellLotAllocation{{LotID: lots[0].ID, Shares: sellShares}}
		_, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, sellDate, sellShares, &sellTotal, nil, types.ZeroMoney, "", allocs)
		if err != nil {
			t.Fatalf("Sell() error = %v", err)
		}

		p, err := env.priceRepo.GetBySecurityAndDate(t.Context(), sec.ID, sellDate)
		if err != nil {
			t.Fatalf("GetBySecurityAndDate() error = %v, expected price to be auto-created", err)
		}
		// 2500/5 = 500
		if p.Price.String() != "500" {
			t.Errorf("Expected price '500', got %q", p.Price.String())
		}
		if p.Source != price.SourceTransaction {
			t.Errorf("Expected source 'transaction', got %q", p.Source.String())
		}
	})
}

// =============================================================================
// SM-084: Cash Dividend
// =============================================================================

func TestService_Dividend(t *testing.T) {
	t.Parallel()
	t.Run("dividend increases cash by amount", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		txn, err := env.svc.Dividend(t.Context(), acct.ID, sec.ID, date, types.MustNewMoney("47.50"), "Q1 dividend")
		if err != nil {
			t.Fatalf("Dividend() error = %v", err)
		}

		if txn.Type != TransactionTypeDividend {
			t.Errorf("Expected type %q, got %q", TransactionTypeDividend, txn.Type)
		}
		if txn.TotalAmount.String() != "47.5" {
			t.Errorf("Expected total amount '47.5', got %q", txn.TotalAmount.String())
		}
		if !txn.SecurityID.Valid || txn.SecurityID.ID != sec.ID {
			t.Errorf("Expected security ID %s, got %v", sec.ID, txn.SecurityID)
		}
		if !txn.Memo.Valid || txn.Memo.String != "Q1 dividend" {
			t.Errorf("Expected memo 'Q1 dividend', got %v", txn.Memo)
		}

		// Cash balance should increase
		balance, err := env.svc.GetCashBalance(t.Context(), acct.ID)
		if err != nil {
			t.Fatalf("GetCashBalance() error = %v", err)
		}
		if balance.String() != "47.5" {
			t.Errorf("Expected cash balance '47.5', got %q", balance.String())
		}
	})

	t.Run("dividend with existing cash adds to balance", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "MSFT")
		date := types.NewDate(2024, time.March, 15)

		// Deposit some cash first
		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("5000.00"), "")

		_, err := env.svc.Dividend(t.Context(), acct.ID, sec.ID, date, types.MustNewMoney("25.00"), "")
		if err != nil {
			t.Fatalf("Dividend() error = %v", err)
		}

		balance, err := env.svc.GetCashBalance(t.Context(), acct.ID)
		if err != nil {
			t.Fatalf("GetCashBalance() error = %v", err)
		}
		if balance.String() != "5025" {
			t.Errorf("Expected cash balance '5025', got %q", balance.String())
		}
	})

	t.Run("dividend does not change share count", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		// Buy some shares first
		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1850.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		// Record dividend
		divDate := types.NewDate(2024, time.June, 15)
		_, err := env.svc.Dividend(t.Context(), acct.ID, sec.ID, divDate, types.MustNewMoney("47.50"), "")
		if err != nil {
			t.Fatalf("Dividend() error = %v", err)
		}

		// Shares should be unchanged
		pos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), acct.ID, sec.ID)
		if err != nil {
			t.Fatalf("GetByAccountAndSecurity() error = %v", err)
		}
		if pos.Shares.String() != "10" {
			t.Errorf("Expected shares '10' unchanged, got %q", pos.Shares.String())
		}
	})

	t.Run("dividend rejects non-investment account", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createCheckAccount(t, env.accountRepo, "Checking")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, err := env.svc.Dividend(t.Context(), acct.ID, sec.ID, date, types.MustNewMoney("47.50"), "")
		if err == nil {
			t.Fatal("Expected error for non-investment account, got nil")
		}
	})

	t.Run("dividend rejects non-positive amount", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, err := env.svc.Dividend(t.Context(), acct.ID, sec.ID, date, types.MustNewMoney("0.00"), "")
		if err == nil {
			t.Fatal("Expected error for zero amount, got nil")
		}

		_, err = env.svc.Dividend(t.Context(), acct.ID, sec.ID, date, types.MustNewMoney("-10.00"), "")
		if err == nil {
			t.Fatal("Expected error for negative amount, got nil")
		}
	})

	t.Run("transaction has no shares set", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		txn, err := env.svc.Dividend(t.Context(), acct.ID, sec.ID, date, types.MustNewMoney("47.50"), "")
		if err != nil {
			t.Fatalf("Dividend() error = %v", err)
		}

		if txn.HasShares() {
			t.Errorf("Expected dividend transaction to have no shares, but shares were set")
		}
	})
}

// =============================================================================
// SM-085: Reinvest Dividend (non-lot-tracking)
// =============================================================================

func TestService_ReinvestDividend_NonLotTracking(t *testing.T) {
	t.Parallel()
	t.Run("reinvest adds shares to position", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		// Buy initial shares
		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1850.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		// Reinvest dividend
		reinvestDate := types.NewDate(2024, time.June, 15)
		reinvestTotal := types.MustNewMoney("370.00")
		reinvestShares := types.MustNewQuantity("2")
		txn, err := env.svc.ReinvestDividend(t.Context(), acct.ID, sec.ID, reinvestDate, reinvestShares, &reinvestTotal, nil, "DRIP")
		if err != nil {
			t.Fatalf("ReinvestDividend() error = %v", err)
		}

		if txn.Type != TransactionTypeReinvestDividend {
			t.Errorf("Expected type %q, got %q", TransactionTypeReinvestDividend, txn.Type)
		}
		if txn.TotalAmount.String() != "370" {
			t.Errorf("Expected total amount '370', got %q", txn.TotalAmount.String())
		}
		if !txn.HasShares() || txn.Shares.Quantity.String() != "2" {
			t.Errorf("Expected shares '2', got %v", txn.Shares)
		}
		// price_per_share = 370/2 = 185
		if !txn.HasPricePerShare() || txn.PricePerShare.Money.String() != "185" {
			t.Errorf("Expected price_per_share '185', got %v", txn.PricePerShare)
		}

		// Position should have 12 shares (10 + 2)
		pos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), acct.ID, sec.ID)
		if err != nil {
			t.Fatalf("GetByAccountAndSecurity() error = %v", err)
		}
		if pos.Shares.String() != "12" {
			t.Errorf("Expected shares '12', got %q", pos.Shares.String())
		}
	})

	t.Run("reinvest recalculates average cost", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		// Buy 10 shares at $100
		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1000.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		// Reinvest 2 shares at $120 each
		reinvestDate := types.NewDate(2024, time.June, 15)
		reinvestTotal := types.MustNewMoney("240.00")
		reinvestShares := types.MustNewQuantity("2")
		_, err := env.svc.ReinvestDividend(t.Context(), acct.ID, sec.ID, reinvestDate, reinvestShares, &reinvestTotal, nil, "")
		if err != nil {
			t.Fatalf("ReinvestDividend() error = %v", err)
		}

		pos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), acct.ID, sec.ID)
		if err != nil {
			t.Fatalf("GetByAccountAndSecurity() error = %v", err)
		}
		// Weighted average: (10*100 + 2*120) / 12 = 1240/12 ≈ 103.333...
		// Check it's approximately right (exact value depends on decimal precision)
		avgCost := pos.AverageCostPerShare
		if avgCost.String() == "100" || avgCost.String() == "120" {
			t.Errorf("Expected weighted average between 100 and 120, got %q", avgCost.String())
		}
	})

	t.Run("reinvest has no cash movement", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1850.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		// Cash balance after buy: 10000 - 1850 = 8150
		balanceBefore, _ := env.svc.GetCashBalance(t.Context(), acct.ID)

		reinvestDate := types.NewDate(2024, time.June, 15)
		reinvestTotal := types.MustNewMoney("370.00")
		reinvestShares := types.MustNewQuantity("2")
		_, err := env.svc.ReinvestDividend(t.Context(), acct.ID, sec.ID, reinvestDate, reinvestShares, &reinvestTotal, nil, "")
		if err != nil {
			t.Fatalf("ReinvestDividend() error = %v", err)
		}

		balanceAfter, err := env.svc.GetCashBalance(t.Context(), acct.ID)
		if err != nil {
			t.Fatalf("GetCashBalance() error = %v", err)
		}
		if balanceBefore.String() != balanceAfter.String() {
			t.Errorf("Expected cash unchanged at %q, got %q", balanceBefore.String(), balanceAfter.String())
		}
	})

	t.Run("reinvest with price_per_share provided", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1850.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		reinvestDate := types.NewDate(2024, time.June, 15)
		reinvestShares := types.MustNewQuantity("2")
		pps := types.MustNewMoney("185.00")
		txn, err := env.svc.ReinvestDividend(t.Context(), acct.ID, sec.ID, reinvestDate, reinvestShares, nil, &pps, "")
		if err != nil {
			t.Fatalf("ReinvestDividend() error = %v", err)
		}
		// total = 2 * 185 = 370
		if txn.TotalAmount.String() != "370" {
			t.Errorf("Expected total '370', got %q", txn.TotalAmount.String())
		}
	})

	t.Run("reinvest rejects non-investment account", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createCheckAccount(t, env.accountRepo, "Checking")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		total := types.MustNewMoney("370.00")
		shares := types.MustNewQuantity("2")
		_, err := env.svc.ReinvestDividend(t.Context(), acct.ID, sec.ID, date, shares, &total, nil, "")
		if err == nil {
			t.Fatal("Expected error for non-investment account, got nil")
		}
	})

	t.Run("reinvest creates position from zero", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.June, 15)

		total := types.MustNewMoney("370.00")
		shares := types.MustNewQuantity("2")
		_, err := env.svc.ReinvestDividend(t.Context(), acct.ID, sec.ID, date, shares, &total, nil, "")
		if err != nil {
			t.Fatalf("ReinvestDividend() error = %v", err)
		}

		pos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), acct.ID, sec.ID)
		if err != nil {
			t.Fatalf("GetByAccountAndSecurity() error = %v", err)
		}
		if pos.Shares.String() != "2" {
			t.Errorf("Expected shares '2', got %q", pos.Shares.String())
		}
		if pos.AverageCostPerShare.String() != "185" {
			t.Errorf("Expected avg cost '185', got %q", pos.AverageCostPerShare.String())
		}
	})
}

// =============================================================================
// SM-086: Reinvest Dividend (lot-tracking)
// =============================================================================

func TestService_ReinvestDividend_LotTracking(t *testing.T) {
	t.Parallel()
	t.Run("reinvest creates new lot", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		// Buy initial shares
		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1850.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		// Verify 1 lot exists
		lotsBefore, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)
		if len(lotsBefore) != 1 {
			t.Fatalf("Expected 1 lot before reinvest, got %d", len(lotsBefore))
		}

		// Reinvest dividend
		reinvestDate := types.NewDate(2024, time.June, 15)
		reinvestTotal := types.MustNewMoney("370.00")
		reinvestShares := types.MustNewQuantity("2")
		_, err := env.svc.ReinvestDividend(t.Context(), acct.ID, sec.ID, reinvestDate, reinvestShares, &reinvestTotal, nil, "")
		if err != nil {
			t.Fatalf("ReinvestDividend() error = %v", err)
		}

		// Should have 2 lots now
		lotsAfter, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)
		if len(lotsAfter) != 2 {
			t.Fatalf("Expected 2 lots after reinvest, got %d", len(lotsAfter))
		}
	})

	t.Run("reinvest lot has correct properties", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "MSFT")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("3000.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		reinvestDate := types.NewDate(2024, time.June, 15)
		reinvestTotal := types.MustNewMoney("370.00")
		reinvestShares := types.MustNewQuantity("2")
		_, err := env.svc.ReinvestDividend(t.Context(), acct.ID, sec.ID, reinvestDate, reinvestShares, &reinvestTotal, nil, "")
		if err != nil {
			t.Fatalf("ReinvestDividend() error = %v", err)
		}

		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)
		// Find the reinvest lot (the newer one)
		var reinvestLot *Lot
		for _, l := range lots {
			if l.PurchaseDate.Time().Equal(reinvestDate.Time()) {
				reinvestLot = l
				break
			}
		}
		if reinvestLot == nil {
			t.Fatal("Could not find reinvest lot by purchase date")
		}

		if reinvestLot.Shares.String() != "2" {
			t.Errorf("Expected lot shares '2', got %q", reinvestLot.Shares.String())
		}
		// 370/2 = 185
		if reinvestLot.CostPerShare.String() != "185" {
			t.Errorf("Expected cost_per_share '185', got %q", reinvestLot.CostPerShare.String())
		}
		if reinvestLot.Closed {
			t.Error("Expected lot to not be closed")
		}
	})

	t.Run("reinvest with lot tracking has no cash movement", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "GOOG")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1500.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		balanceBefore, _ := env.svc.GetCashBalance(t.Context(), acct.ID)

		reinvestDate := types.NewDate(2024, time.June, 15)
		reinvestTotal := types.MustNewMoney("300.00")
		reinvestShares := types.MustNewQuantity("2")
		_, err := env.svc.ReinvestDividend(t.Context(), acct.ID, sec.ID, reinvestDate, reinvestShares, &reinvestTotal, nil, "")
		if err != nil {
			t.Fatalf("ReinvestDividend() error = %v", err)
		}

		balanceAfter, _ := env.svc.GetCashBalance(t.Context(), acct.ID)
		if balanceBefore.String() != balanceAfter.String() {
			t.Errorf("Expected cash unchanged at %q, got %q", balanceBefore.String(), balanceAfter.String())
		}
	})
}

// =============================================================================
// SM-083: Auto-create price on reinvest dividend
// =============================================================================

func TestService_ReinvestDividend_DoesNotCreatePrice(t *testing.T) {
	t.Parallel()
	t.Run("reinvest does NOT create a price record", func(t *testing.T) {
		// A reinvested dividend's per-share value is total_amount÷rounded-shares,
		// unreliable for tiny income events, so it must not seed the price series.
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1850.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		reinvestDate := types.NewDate(2024, time.June, 15)
		reinvestTotal := types.MustNewMoney("400.00")
		reinvestShares := types.MustNewQuantity("2")
		_, err := env.svc.ReinvestDividend(t.Context(), acct.ID, sec.ID, reinvestDate, reinvestShares, &reinvestTotal, nil, "")
		if err != nil {
			t.Fatalf("ReinvestDividend() error = %v", err)
		}

		// No price should be created for the reinvest date.
		if p, err := env.priceRepo.GetBySecurityAndDate(t.Context(), sec.ID, reinvestDate); err == nil {
			t.Errorf("expected no auto-price for reinvest, got %s", p.Price.String())
		}
	})

	t.Run("reinvest does not overwrite existing manual price", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "MSFT")
		reinvestDate := types.NewDate(2024, time.June, 15)

		// Create manual price first
		manualPrice := price.NewPrice(sec.ID, reinvestDate, types.MustNewMoney("210.00"), price.SourceManual)
		if err := env.priceRepo.Create(t.Context(), manualPrice); err != nil {
			t.Fatalf("Create manual price error = %v", err)
		}

		total := types.MustNewMoney("400.00")
		shares := types.MustNewQuantity("2")
		_, err := env.svc.ReinvestDividend(t.Context(), acct.ID, sec.ID, reinvestDate, shares, &total, nil, "")
		if err != nil {
			t.Fatalf("ReinvestDividend() error = %v", err)
		}

		// Manual price should be preserved
		p, err := env.priceRepo.GetBySecurityAndDate(t.Context(), sec.ID, reinvestDate)
		if err != nil {
			t.Fatalf("GetBySecurityAndDate() error = %v", err)
		}
		if p.Price.String() != "210" {
			t.Errorf("Expected manual price '210' preserved, got %q", p.Price.String())
		}
		if p.Source != price.SourceManual {
			t.Errorf("Expected source 'manual' preserved, got %q", p.Source.String())
		}
	})
}

// =============================================================================
// SM-087: Fee via Liquidation (non-lot-tracking)
// =============================================================================

func TestService_FeeLiquidation_NonLotTracking(t *testing.T) {
	t.Parallel()
	t.Run("fee liquidation reduces shares", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		// Deposit and buy 10 shares at $100 each
		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1000.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		// Fee liquidation: sell 1 share at $110 to cover a $110 fee
		feeDate := types.NewDate(2024, time.June, 15)
		feeAmount := types.MustNewMoney("110.00")
		feeShares := types.MustNewQuantity("1")
		pps := types.MustNewMoney("110.00")
		txn, err := env.svc.FeeLiquidation(t.Context(), acct.ID, sec.ID, feeDate, feeShares, &feeAmount, &pps, types.ZeroMoney, "Annual fee", nil)
		if err != nil {
			t.Fatalf("FeeLiquidation() error = %v", err)
		}

		// Verify transaction fields
		if txn.Type != TransactionTypeFeeLiquidation {
			t.Errorf("Expected type %q, got %q", TransactionTypeFeeLiquidation, txn.Type)
		}
		if txn.TotalAmount.String() != "110" {
			t.Errorf("Expected total amount '110', got %q", txn.TotalAmount.String())
		}
		if !txn.HasShares() || txn.Shares.Quantity.String() != "1" {
			t.Errorf("Expected shares '1', got %v", txn.Shares)
		}
		if !txn.HasPricePerShare() || txn.PricePerShare.Money.String() != "110" {
			t.Errorf("Expected price_per_share '110', got %v", txn.PricePerShare)
		}
		if !txn.HasSecurity() {
			t.Error("Expected transaction to have security set")
		}

		// Position should now have 9 shares
		pos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), acct.ID, sec.ID)
		if err != nil {
			t.Fatalf("GetByAccountAndSecurity() error = %v", err)
		}
		if pos.Shares.String() != "9" {
			t.Errorf("Expected shares '9', got %q", pos.Shares.String())
		}
	})

	t.Run("fee liquidation has no net cash effect", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1000.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		// Cash after buy: 10000 - 1000 = 9000
		balanceBefore, _ := env.svc.GetCashBalance(t.Context(), acct.ID)

		feeDate := types.NewDate(2024, time.June, 15)
		feeAmount := types.MustNewMoney("110.00")
		feeShares := types.MustNewQuantity("1")
		_, err := env.svc.FeeLiquidation(t.Context(), acct.ID, sec.ID, feeDate, feeShares, &feeAmount, nil, types.ZeroMoney, "", nil)
		if err != nil {
			t.Fatalf("FeeLiquidation() error = %v", err)
		}

		balanceAfter, err := env.svc.GetCashBalance(t.Context(), acct.ID)
		if err != nil {
			t.Fatalf("GetCashBalance() error = %v", err)
		}
		if balanceBefore.String() != balanceAfter.String() {
			t.Errorf("Expected cash unchanged at %q, got %q", balanceBefore.String(), balanceAfter.String())
		}
	})

	t.Run("fee liquidation with price_per_share computes total", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1000.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		feeDate := types.NewDate(2024, time.June, 15)
		feeShares := types.MustNewQuantity("2")
		pps := types.MustNewMoney("50.00")
		txn, err := env.svc.FeeLiquidation(t.Context(), acct.ID, sec.ID, feeDate, feeShares, nil, &pps, types.ZeroMoney, "", nil)
		if err != nil {
			t.Fatalf("FeeLiquidation() error = %v", err)
		}
		// total = 2 * 50 = 100
		if txn.TotalAmount.String() != "100" {
			t.Errorf("Expected total '100', got %q", txn.TotalAmount.String())
		}
	})

	t.Run("fee liquidation with commission", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1000.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		feeDate := types.NewDate(2024, time.June, 15)
		feeShares := types.MustNewQuantity("2")
		feeTotal := types.MustNewMoney("190.00")
		commission := types.MustNewMoney("10.00")
		txn, err := env.svc.FeeLiquidation(t.Context(), acct.ID, sec.ID, feeDate, feeShares, &feeTotal, nil, commission, "", nil)
		if err != nil {
			t.Fatalf("FeeLiquidation() error = %v", err)
		}
		// price_per_share = (190 + 10) / 2 = 100
		if txn.PricePerShare.Money.String() != "100" {
			t.Errorf("Expected price_per_share '100', got %q", txn.PricePerShare.Money.String())
		}
		if txn.Commission.Money.String() != "10" {
			t.Errorf("Expected commission '10', got %q", txn.Commission.Money.String())
		}
	})

	t.Run("fee liquidation fails with insufficient shares", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("500.00")
		buyShares := types.MustNewQuantity("5")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		feeDate := types.NewDate(2024, time.June, 15)
		feeTotal := types.MustNewMoney("1000.00")
		feeShares := types.MustNewQuantity("10") // Only have 5
		_, err := env.svc.FeeLiquidation(t.Context(), acct.ID, sec.ID, feeDate, feeShares, &feeTotal, nil, types.ZeroMoney, "", nil)
		if err == nil {
			t.Fatal("Expected error for insufficient shares, got nil")
		}
		if _, ok := errors.AsType[*InsufficientSharesError](err); !ok {
			t.Errorf("Expected InsufficientSharesError, got %T: %v", err, err)
		}
	})

	t.Run("fee liquidation deletes position when all shares sold", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("500.00")
		buyShares := types.MustNewQuantity("5")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		feeDate := types.NewDate(2024, time.June, 15)
		feeTotal := types.MustNewMoney("550.00")
		feeShares := types.MustNewQuantity("5")
		_, err := env.svc.FeeLiquidation(t.Context(), acct.ID, sec.ID, feeDate, feeShares, &feeTotal, nil, types.ZeroMoney, "", nil)
		if err != nil {
			t.Fatalf("FeeLiquidation() error = %v", err)
		}

		pos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), acct.ID, sec.ID)
		if err != nil {
			t.Fatalf("GetByAccountAndSecurity() error = %v", err)
		}
		if !pos.Shares.IsZero() {
			t.Errorf("Expected zero shares, got %q", pos.Shares.String())
		}
	})

	t.Run("fee liquidation rejects non-investment account", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createCheckAccount(t, env.accountRepo, "Checking")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		feeTotal := types.MustNewMoney("100.00")
		feeShares := types.MustNewQuantity("1")
		_, err := env.svc.FeeLiquidation(t.Context(), acct.ID, sec.ID, date, feeShares, &feeTotal, nil, types.ZeroMoney, "", nil)
		if err == nil {
			t.Fatal("Expected error for non-investment account, got nil")
		}
	})

	t.Run("fee liquidation does NOT create a price record", func(t *testing.T) {
		// A fee liquidation's per-share value is total_amount÷rounded-shares,
		// unreliable for tiny fees, so it must not seed the price series.
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1000.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		feeDate := types.NewDate(2024, time.July, 1)
		feeTotal := types.MustNewMoney("120.00")
		feeShares := types.MustNewQuantity("1")
		_, err := env.svc.FeeLiquidation(t.Context(), acct.ID, sec.ID, feeDate, feeShares, &feeTotal, nil, types.ZeroMoney, "", nil)
		if err != nil {
			t.Fatalf("FeeLiquidation() error = %v", err)
		}

		if p, err := env.priceRepo.GetBySecurityAndDate(t.Context(), sec.ID, feeDate); err == nil {
			t.Errorf("expected no auto-price for fee liquidation, got %s", p.Price.String())
		}
	})
}

// =============================================================================
// SM-088: Fee via Liquidation (lot-tracking)
// =============================================================================

func TestService_FeeLiquidation_LotTracking(t *testing.T) {
	t.Parallel()
	t.Run("fee liquidation reduces lot shares", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		// Deposit and buy 10 shares
		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1000.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		// Get the lot
		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)
		if len(lots) != 1 {
			t.Fatalf("Expected 1 lot, got %d", len(lots))
		}

		// Fee liquidation: sell 3 shares from the lot
		feeDate := types.NewDate(2024, time.June, 15)
		feeTotal := types.MustNewMoney("330.00")
		feeShares := types.MustNewQuantity("3")
		allocs := []SellLotAllocation{
			{LotID: lots[0].ID, Shares: types.MustNewQuantity("3")},
		}
		txn, err := env.svc.FeeLiquidation(t.Context(), acct.ID, sec.ID, feeDate, feeShares, &feeTotal, nil, types.ZeroMoney, "Fee", allocs)
		if err != nil {
			t.Fatalf("FeeLiquidation() error = %v", err)
		}

		if txn.Type != TransactionTypeFeeLiquidation {
			t.Errorf("Expected type %q, got %q", TransactionTypeFeeLiquidation, txn.Type)
		}

		// Lot should have 7 shares remaining
		updatedLot, err := env.lotRepo.GetByID(t.Context(), lots[0].ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		if updatedLot.Shares.String() != "7" {
			t.Errorf("Expected lot shares '7', got %q", updatedLot.Shares.String())
		}
		if updatedLot.Closed {
			t.Error("Expected lot to remain open")
		}
	})

	t.Run("fee liquidation creates junction records", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")

		// Buy two lots
		buy1Total := types.MustNewMoney("500.00")
		buy1Shares := types.MustNewQuantity("5")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buy1Shares, &buy1Total, nil, types.ZeroMoney, "")

		date2 := types.NewDate(2024, time.April, 15)
		buy2Total := types.MustNewMoney("600.00")
		buy2Shares := types.MustNewQuantity("5")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date2, buy2Shares, &buy2Total, nil, types.ZeroMoney, "")

		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)
		if len(lots) != 2 {
			t.Fatalf("Expected 2 lots, got %d", len(lots))
		}

		// Fee liquidation from both lots
		feeDate := types.NewDate(2024, time.June, 15)
		feeTotal := types.MustNewMoney("440.00")
		feeShares := types.MustNewQuantity("4")
		allocs := []SellLotAllocation{
			{LotID: lots[0].ID, Shares: types.MustNewQuantity("2")},
			{LotID: lots[1].ID, Shares: types.MustNewQuantity("2")},
		}
		txn, err := env.svc.FeeLiquidation(t.Context(), acct.ID, sec.ID, feeDate, feeShares, &feeTotal, nil, types.ZeroMoney, "", allocs)
		if err != nil {
			t.Fatalf("FeeLiquidation() error = %v", err)
		}

		// Verify junction records
		junctions, err := env.transactionLotRepo.GetByTransaction(t.Context(), txn.ID)
		if err != nil {
			t.Fatalf("GetByTransaction() error = %v", err)
		}
		if len(junctions) != 2 {
			t.Errorf("Expected 2 junction records, got %d", len(junctions))
		}
	})

	t.Run("fee liquidation has no net cash effect (lot-tracking)", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1000.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		balanceBefore, _ := env.svc.GetCashBalance(t.Context(), acct.ID)

		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)
		feeDate := types.NewDate(2024, time.June, 15)
		feeTotal := types.MustNewMoney("110.00")
		feeShares := types.MustNewQuantity("1")
		allocs := []SellLotAllocation{
			{LotID: lots[0].ID, Shares: types.MustNewQuantity("1")},
		}
		_, err := env.svc.FeeLiquidation(t.Context(), acct.ID, sec.ID, feeDate, feeShares, &feeTotal, nil, types.ZeroMoney, "", allocs)
		if err != nil {
			t.Fatalf("FeeLiquidation() error = %v", err)
		}

		balanceAfter, err := env.svc.GetCashBalance(t.Context(), acct.ID)
		if err != nil {
			t.Fatalf("GetCashBalance() error = %v", err)
		}
		if balanceBefore.String() != balanceAfter.String() {
			t.Errorf("Expected cash unchanged at %q, got %q", balanceBefore.String(), balanceAfter.String())
		}
	})

	t.Run("fee liquidation closes lot when all shares used", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("500.00")
		buyShares := types.MustNewQuantity("5")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)

		feeDate := types.NewDate(2024, time.June, 15)
		feeTotal := types.MustNewMoney("550.00")
		feeShares := types.MustNewQuantity("5")
		allocs := []SellLotAllocation{
			{LotID: lots[0].ID, Shares: types.MustNewQuantity("5")},
		}
		_, err := env.svc.FeeLiquidation(t.Context(), acct.ID, sec.ID, feeDate, feeShares, &feeTotal, nil, types.ZeroMoney, "", allocs)
		if err != nil {
			t.Fatalf("FeeLiquidation() error = %v", err)
		}

		updatedLot, err := env.lotRepo.GetByID(t.Context(), lots[0].ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		if !updatedLot.Closed {
			t.Error("Expected lot to be closed")
		}
		if !updatedLot.Shares.IsZero() {
			t.Errorf("Expected lot shares '0', got %q", updatedLot.Shares.String())
		}
	})

	t.Run("fee liquidation auto-allocates FIFO when no lot allocation given", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1000.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")
		openLots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)
		lotID := openLots[0].ID

		feeDate := types.NewDate(2024, time.June, 15)
		feeTotal := types.MustNewMoney("110.00")
		feeShares := types.MustNewQuantity("1")
		// No explicit allocation: the service draws FIFO from the oldest lot.
		if _, err := env.svc.FeeLiquidation(t.Context(), acct.ID, sec.ID, feeDate, feeShares, &feeTotal, nil, types.ZeroMoney, "", nil); err != nil {
			t.Fatalf("FeeLiquidation auto-FIFO error = %v", err)
		}
		updatedLot, _ := env.lotRepo.GetByID(t.Context(), lotID)
		if updatedLot.Shares.String() != "9" {
			t.Errorf("expected lot reduced to 9 shares via FIFO, got %s", updatedLot.Shares.String())
		}
	})

	t.Run("fee liquidation auto-FIFO rejects shares exceeding open lots", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		buyTotal := types.MustNewMoney("1000.00")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, types.MustNewQuantity("10"), &buyTotal, nil, types.ZeroMoney, "")

		feeTotal := types.MustNewMoney("110.00")
		_, err := env.svc.FeeLiquidation(t.Context(), acct.ID, sec.ID, date, types.MustNewQuantity("20"), &feeTotal, nil, types.ZeroMoney, "", nil)
		if _, ok := errors.AsType[*InsufficientSharesError](err); !ok {
			t.Errorf("expected *InsufficientSharesError for over-allocation, got %T: %v", err, err)
		}
	})

	t.Run("fee liquidation rejects allocation mismatch", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Tax Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1000.00")
		buyShares := types.MustNewQuantity("10")
		_, _ = env.svc.Buy(t.Context(), acct.ID, sec.ID, date, buyShares, &buyTotal, nil, types.ZeroMoney, "")

		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)

		feeDate := types.NewDate(2024, time.June, 15)
		feeTotal := types.MustNewMoney("330.00")
		feeShares := types.MustNewQuantity("3")
		allocs := []SellLotAllocation{
			{LotID: lots[0].ID, Shares: types.MustNewQuantity("2")}, // Only 2, need 3
		}
		_, err := env.svc.FeeLiquidation(t.Context(), acct.ID, sec.ID, feeDate, feeShares, &feeTotal, nil, types.ZeroMoney, "", allocs)
		if err == nil {
			t.Fatal("Expected error for allocation mismatch, got nil")
		}
		if _, ok := errors.AsType[*LotAllocationMismatchError](err); !ok {
			t.Errorf("Expected LotAllocationMismatchError, got %T: %v", err, err)
		}
	})
}

// =============================================================================
// SM-089: Cash transfer between investment and regular account
// =============================================================================

// =============================================================================
// TransferCashBetweenInvestments — cash transfer between two investment
// accounts (e.g. IRA → IRA rollovers). Parallel in shape to TransferShares.
// =============================================================================

// =============================================================================
// UpdateTransferCash — reproduces the scenario from the in-TUI bug report:
// user accidentally created a deposit-from-savings (cash flowing the wrong
// way), then tried to edit the transfer to flip the direction.
// =============================================================================

// =============================================================================
// UpdateTransferCash — inv↔inv flavor. When both legs are investment accounts
// (e.g., an IRA→IRA rollover originally created via
// TransferCashBetweenInvestments), the edit path must clean up the
// other-investment-side counterpart (not a txnRepo row) and recreate the pair
// via TransferCashBetweenInvestments.
// =============================================================================

// =============================================================================
// UpdateTransferCash — status threading. The unified Transfer dialog's
// Status-on-Edit radio (P1-008) flows a transaction.Status value through to
// UpdateTransferCash, which must apply the corresponding status to both
// freshly-created legs of the pair: investment-side rows get the matching
// investment.TransactionStatus, regular-side rows get the same transaction.Status.
// Status defaults map: Uncleared↔Pending; Cleared↔Cleared; Reconciled↔Reconciled.
// =============================================================================

// =============================================================================
// DeleteTransaction — exercises the cascade for paired transfer rows.
// The plain investmentRepo.Delete is a low-level primitive that leaves the
// regular-side (for transfer_cash) or other-investment-side (for
// transfer_shares) counterpart orphaned, which is what the user hit when
// pressing `d` on a wrong-direction cash transfer in the investment register.
// =============================================================================

func TestService_DeleteTransaction_ShareTransferCascadesToOtherInvestmentSide(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	src := createInvAccount(t, env.accountRepo, "Source Brokerage")
	dst := createInvAccount(t, env.accountRepo, "Dest Brokerage")
	sec := createSec(t, env.secRepo, "AAPL")
	date := types.NewDate(2024, time.March, 15)

	if _, err := env.svc.Deposit(t.Context(), src.ID, date, types.MustNewMoney("10000.00"), ""); err != nil {
		t.Fatalf("Deposit() error = %v", err)
	}
	totalAmt := types.MustNewMoney("5000.00")
	if _, err := env.svc.Buy(t.Context(), src.ID, sec.ID, date, types.MustNewQuantity("50"), &totalAmt, nil, types.ZeroMoney, ""); err != nil {
		t.Fatalf("Buy() error = %v", err)
	}

	xfer, err := env.svc.TransferShares(t.Context(), src.ID, dst.ID, sec.ID, date, types.MustNewQuantity("20"), "rollover", nil)
	if err != nil {
		t.Fatalf("TransferShares() error = %v", err)
	}

	if err := env.svc.DeleteTransaction(t.Context(), xfer.SourceTransaction.ID); err != nil {
		t.Fatalf("DeleteTransaction() error = %v", err)
	}

	if _, err := env.svc.repo.GetByID(t.Context(), xfer.SourceTransaction.ID); err == nil {
		t.Error("source-side share-transfer txn should have been deleted")
	}
	if _, err := env.svc.repo.GetByID(t.Context(), xfer.DestinationTransaction.ID); err == nil {
		t.Error("destination-side share-transfer txn should have been deleted (counterpart cascade)")
	}
}

func TestService_DeleteTransaction_NonTransfer_DeletesSingleRow(t *testing.T) {
	t.Parallel()
	// Sanity check: for non-transfer types, DeleteTransaction behaves
	// like the underlying repo delete — one row out, no cascade lookups.
	svc, accountRepo := createTestService(t)
	invAcct := createInvAccount(t, accountRepo, "Brokerage")
	date := types.NewDate(2024, time.March, 15)

	dep, err := svc.Deposit(t.Context(), invAcct.ID, date, types.MustNewMoney("1000.00"), "")
	if err != nil {
		t.Fatalf("Deposit() error = %v", err)
	}

	if err := svc.DeleteTransaction(t.Context(), dep.ID); err != nil {
		t.Fatalf("DeleteTransaction() error = %v", err)
	}
	if _, err := svc.repo.GetByID(t.Context(), dep.ID); err == nil {
		t.Error("deposit transaction should have been deleted")
	}
}

// =============================================================================
// DeleteTransaction — reverses position/lot side-effects, not just the row.
// Regression for the reported bug: deleting a (wrong-security) sell in an
// investment account left the holding short by the sold quantity, because the
// delete path removed the row + junctions but never reversed the forward
// position/lot mutation. DeleteTransaction must mirror the Update* path's
// reverse-then-delete contract.
// =============================================================================

func TestService_DeleteTransaction_LotTracked_SellRestoresLotShares(t *testing.T) {
	t.Parallel()
	// The exact reported scenario: a lot-tracked account, a sell entered against
	// the wrong security, then deleted. The drained lot must be restored to its
	// full original quantity and reopened.
	env := createFullTestService(t)
	acct := createLotTrackingAccount(t, env.accountRepo, "Brokerage")
	sec := createSec(t, env.secRepo, "VNQ")
	date := types.NewDate(2024, time.March, 15)

	if _, err := env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), ""); err != nil {
		t.Fatalf("Deposit() error = %v", err)
	}
	buyTotal := types.MustNewMoney("2000.00")
	if _, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, types.MustNewQuantity("20"), &buyTotal, nil, types.ZeroMoney, ""); err != nil {
		t.Fatalf("Buy() error = %v", err)
	}

	lots, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)
	if err != nil {
		t.Fatalf("ListByAccountAndSecurity() error = %v", err)
	}
	if len(lots) != 1 {
		t.Fatalf("expected 1 open lot after buy, got %d", len(lots))
	}
	lotID := lots[0].ID

	sellPPS := types.MustNewMoney("58.16")
	sell, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, date, types.MustNewQuantity("11.08311"), nil, &sellPPS, types.ZeroMoney, "",
		[]SellLotAllocation{{LotID: lotID, Shares: types.MustNewQuantity("11.08311")}})
	if err != nil {
		t.Fatalf("Sell() error = %v", err)
	}

	if err := env.svc.DeleteTransaction(t.Context(), sell.ID); err != nil {
		t.Fatalf("DeleteTransaction() error = %v", err)
	}

	lot, err := env.lotRepo.GetByID(t.Context(), lotID)
	if err != nil {
		t.Fatalf("GetByID(lot) error = %v", err)
	}
	if lot.Shares.String() != "20" {
		t.Errorf("lot shares after sell-delete = %q, want %q (sell effect not reversed)", lot.Shares.String(), "20")
	}
	if lot.Closed {
		t.Error("lot should be reopened (closed=false) after its only sell was deleted")
	}

	total, err := totalShares(env.svc, sec.ID)
	if err != nil {
		t.Fatalf("totalShares() error = %v", err)
	}
	if total.String() != "20" {
		t.Errorf("total shares after sell-delete = %q, want %q", total.String(), "20")
	}
}

func TestService_DeleteTransaction_NonLot_SellRestoresPosition(t *testing.T) {
	t.Parallel()
	// Same bug on an average-cost (non-lot) account: deleting a sell must add
	// the shares back to the aggregate position.
	env := createFullTestService(t)
	acct := createInvAccount(t, env.accountRepo, "401k") // non-lot
	sec := createSec(t, env.secRepo, "VWO")
	date := types.NewDate(2024, time.March, 15)

	if _, err := env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), ""); err != nil {
		t.Fatalf("Deposit() error = %v", err)
	}
	buyTotal := types.MustNewMoney("2000.00")
	if _, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, types.MustNewQuantity("20"), &buyTotal, nil, types.ZeroMoney, ""); err != nil {
		t.Fatalf("Buy() error = %v", err)
	}

	sellPPS := types.MustNewMoney("58.16")
	sell, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, date, types.MustNewQuantity("5"), nil, &sellPPS, types.ZeroMoney, "", nil)
	if err != nil {
		t.Fatalf("Sell() error = %v", err)
	}

	if err := env.svc.DeleteTransaction(t.Context(), sell.ID); err != nil {
		t.Fatalf("DeleteTransaction() error = %v", err)
	}

	pos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), acct.ID, sec.ID)
	if err != nil {
		t.Fatalf("GetByAccountAndSecurity() error = %v", err)
	}
	if pos.Shares.String() != "20" {
		t.Errorf("position shares after sell-delete = %q, want %q (sell effect not reversed)", pos.Shares.String(), "20")
	}
}

func TestService_DeleteTransaction_LotTracked_BuyRemovesOrphanLot(t *testing.T) {
	t.Parallel()
	// Deleting a buy in a lot-tracked account must remove the lot it opened —
	// otherwise the lot is orphaned (its source txn is gone) but still open and
	// still counted in every open-lot sum.
	env := createFullTestService(t)
	acct := createLotTrackingAccount(t, env.accountRepo, "Brokerage")
	sec := createSec(t, env.secRepo, "AAPL")
	date := types.NewDate(2024, time.March, 15)

	if _, err := env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), ""); err != nil {
		t.Fatalf("Deposit() error = %v", err)
	}
	buyTotal := types.MustNewMoney("2000.00")
	buy, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, types.MustNewQuantity("20"), &buyTotal, nil, types.ZeroMoney, "")
	if err != nil {
		t.Fatalf("Buy() error = %v", err)
	}

	if err := env.svc.DeleteTransaction(t.Context(), buy.ID); err != nil {
		t.Fatalf("DeleteTransaction() error = %v", err)
	}

	if _, err := env.lotRepo.GetBySourceTransaction(t.Context(), buy.ID); err == nil {
		t.Error("lot opened by the deleted buy should have been removed (orphan lot left behind)")
	}
	total, err := totalShares(env.svc, sec.ID)
	if err != nil {
		t.Fatalf("totalShares() error = %v", err)
	}
	if !total.IsZero() {
		t.Errorf("total shares after buy-delete = %q, want 0 (orphan lot still counted)", total.String())
	}
}

func TestService_DeleteTransaction_LotTracked_BuySoldAgainstRefused(t *testing.T) {
	t.Parallel()
	// Deleting a buy whose lot was later sold against must be refused: removing
	// the lot would leave the surviving sell's junction pointing at a missing
	// lot and corrupt cost basis. (Same guard the Update path applies.)
	env := createFullTestService(t)
	acct := createLotTrackingAccount(t, env.accountRepo, "Brokerage")
	sec := createSec(t, env.secRepo, "AAPL")
	date := types.NewDate(2024, time.March, 15)

	if _, err := env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000.00"), ""); err != nil {
		t.Fatalf("Deposit() error = %v", err)
	}
	buyTotal := types.MustNewMoney("2000.00")
	buy, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, types.MustNewQuantity("20"), &buyTotal, nil, types.ZeroMoney, "")
	if err != nil {
		t.Fatalf("Buy() error = %v", err)
	}

	lots, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)
	if err != nil {
		t.Fatalf("ListByAccountAndSecurity() error = %v", err)
	}
	lotID := lots[0].ID
	sellPPS := types.MustNewMoney("110.00")
	if _, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, date, types.MustNewQuantity("5"), nil, &sellPPS, types.ZeroMoney, "",
		[]SellLotAllocation{{LotID: lotID, Shares: types.MustNewQuantity("5")}}); err != nil {
		t.Fatalf("Sell() error = %v", err)
	}

	if err := env.svc.DeleteTransaction(t.Context(), buy.ID); err == nil {
		t.Error("deleting a buy whose lot was sold against should be refused")
	}
	// The refused delete must be atomic: the buy and its lot still exist.
	if _, err := env.svc.repo.GetByID(t.Context(), buy.ID); err != nil {
		t.Errorf("buy txn should still exist after a refused delete: %v", err)
	}
	if _, err := env.lotRepo.GetBySourceTransaction(t.Context(), buy.ID); err != nil {
		t.Errorf("buy lot should still exist after a refused delete: %v", err)
	}
}

func TestService_DeleteTransaction_NonLot_ShareTransferRestoresBothPositions(t *testing.T) {
	t.Parallel()
	// A share transfer touches two accounts; deleting either leg must reverse
	// both sides — restore the source position and remove the destination's.
	env := createFullTestService(t)
	src := createInvAccount(t, env.accountRepo, "Source Brokerage")
	dst := createInvAccount(t, env.accountRepo, "Dest Brokerage")
	sec := createSec(t, env.secRepo, "AAPL")
	date := types.NewDate(2024, time.March, 15)

	if _, err := env.svc.Deposit(t.Context(), src.ID, date, types.MustNewMoney("10000.00"), ""); err != nil {
		t.Fatalf("Deposit() error = %v", err)
	}
	buyTotal := types.MustNewMoney("5000.00")
	if _, err := env.svc.Buy(t.Context(), src.ID, sec.ID, date, types.MustNewQuantity("50"), &buyTotal, nil, types.ZeroMoney, ""); err != nil {
		t.Fatalf("Buy() error = %v", err)
	}
	xfer, err := env.svc.TransferShares(t.Context(), src.ID, dst.ID, sec.ID, date, types.MustNewQuantity("20"), "rollover", nil)
	if err != nil {
		t.Fatalf("TransferShares() error = %v", err)
	}

	if err := env.svc.DeleteTransaction(t.Context(), xfer.SourceTransaction.ID); err != nil {
		t.Fatalf("DeleteTransaction() error = %v", err)
	}

	srcPos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), src.ID, sec.ID)
	if err != nil {
		t.Fatalf("GetByAccountAndSecurity(src) error = %v", err)
	}
	if srcPos.Shares.String() != "50" {
		t.Errorf("source shares after transfer-delete = %q, want %q (transfer not reversed)", srcPos.Shares.String(), "50")
	}
	dstPos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), dst.ID, sec.ID)
	if err != nil {
		t.Fatalf("GetByAccountAndSecurity(dst) error = %v", err)
	}
	if !dstPos.Shares.IsZero() {
		t.Errorf("dest shares after transfer-delete = %q, want 0 (received shares not removed)", dstPos.Shares.String())
	}
}

// =============================================================================
// SM-090: Share transfer between investment accounts (non-lot)
// =============================================================================

func TestService_TransferShares_NonLot(t *testing.T) {
	t.Parallel()
	t.Run("transfer reduces source position and increases destination position", func(t *testing.T) {
		env := createFullTestService(t)
		srcAcct := createInvAccount(t, env.accountRepo, "Source Brokerage")
		dstAcct := createInvAccount(t, env.accountRepo, "Dest Brokerage")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		// Deposit cash and buy shares in source account
		_, err := env.svc.Deposit(t.Context(), srcAcct.ID, date, types.MustNewMoney("10000.00"), "")
		if err != nil {
			t.Fatalf("Deposit() error = %v", err)
		}
		totalAmt := types.MustNewMoney("5000.00")
		_, err = env.svc.Buy(t.Context(), srcAcct.ID, sec.ID, date, types.MustNewQuantity("50"), &totalAmt, nil, types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("Buy() error = %v", err)
		}

		// Transfer 20 shares from source to destination
		result, err := env.svc.TransferShares(t.Context(), srcAcct.ID, dstAcct.ID, sec.ID, date, types.MustNewQuantity("20"), "Move shares", nil)
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}

		// Verify result has both transactions
		if result.SourceTransaction == nil {
			t.Fatal("Expected non-nil source transaction")
		}
		if result.DestinationTransaction == nil {
			t.Fatal("Expected non-nil destination transaction")
		}

		// Verify source transaction
		if result.SourceTransaction.Type != TransactionTypeTransferShares {
			t.Errorf("Expected type transfer_shares, got %s", result.SourceTransaction.Type)
		}
		if result.SourceTransaction.AccountID != srcAcct.ID {
			t.Errorf("Expected source account ID %s, got %s", srcAcct.ID, result.SourceTransaction.AccountID)
		}
		if result.SourceTransaction.Shares.Quantity.String() != "20" {
			t.Errorf("Expected shares '20', got %q", result.SourceTransaction.Shares.Quantity.String())
		}
		if result.SourceTransaction.SecurityID.ID != sec.ID {
			t.Errorf("Expected security ID %s, got %s", sec.ID, result.SourceTransaction.SecurityID.ID)
		}

		// Verify destination transaction
		if result.DestinationTransaction.Type != TransactionTypeTransferShares {
			t.Errorf("Expected type transfer_shares, got %s", result.DestinationTransaction.Type)
		}
		if result.DestinationTransaction.AccountID != dstAcct.ID {
			t.Errorf("Expected dest account ID %s, got %s", dstAcct.ID, result.DestinationTransaction.AccountID)
		}
		if result.DestinationTransaction.Shares.Quantity.String() != "20" {
			t.Errorf("Expected shares '20', got %q", result.DestinationTransaction.Shares.Quantity.String())
		}

		// Verify linked by transfer_id
		if !result.SourceTransaction.IsTransfer() {
			t.Error("Source transaction should be a transfer")
		}
		if !result.DestinationTransaction.IsTransfer() {
			t.Error("Destination transaction should be a transfer")
		}
		if result.SourceTransaction.TransferID.ID != result.DestinationTransaction.TransferID.ID {
			t.Error("Transfer IDs should match")
		}
		if result.SourceTransaction.TransferAccountID.ID != dstAcct.ID {
			t.Error("Source transfer_account_id should point to destination account")
		}
		if result.DestinationTransaction.TransferAccountID.ID != srcAcct.ID {
			t.Error("Destination transfer_account_id should point to source account")
		}

		// Verify source position reduced to 30 shares
		srcPos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), srcAcct.ID, sec.ID)
		if err != nil {
			t.Fatalf("GetByAccountAndSecurity() error = %v", err)
		}
		if srcPos.Shares.String() != "30" {
			t.Errorf("Expected source shares '30', got %q", srcPos.Shares.String())
		}
		// Average cost should remain at 100
		if srcPos.AverageCostPerShare.String() != "100" {
			t.Errorf("Expected source avg cost '100', got %q", srcPos.AverageCostPerShare.String())
		}

		// Verify destination position has 20 shares with cost basis from source
		dstPos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), dstAcct.ID, sec.ID)
		if err != nil {
			t.Fatalf("GetByAccountAndSecurity() error = %v", err)
		}
		if dstPos.Shares.String() != "20" {
			t.Errorf("Expected dest shares '20', got %q", dstPos.Shares.String())
		}
		// Average cost per share should carry over from source (100)
		if dstPos.AverageCostPerShare.String() != "100" {
			t.Errorf("Expected dest avg cost '100', got %q", dstPos.AverageCostPerShare.String())
		}

		// Verify no cash movement in either account
		srcCash, _ := env.svc.GetCashBalance(t.Context(), srcAcct.ID)
		if srcCash.String() != "5000" {
			t.Errorf("Expected source cash '5000', got %q", srcCash.String())
		}
		dstCash, _ := env.svc.GetCashBalance(t.Context(), dstAcct.ID)
		if dstCash.String() != "0" {
			t.Errorf("Expected dest cash '0', got %q", dstCash.String())
		}
	})

	t.Run("transfer all shares removes source position", func(t *testing.T) {
		env := createFullTestService(t)
		srcAcct := createInvAccount(t, env.accountRepo, "Source")
		dstAcct := createInvAccount(t, env.accountRepo, "Dest")
		sec := createSec(t, env.secRepo, "MSFT")
		date := types.NewDate(2024, time.March, 15)

		// Deposit cash and buy shares
		_, _ = env.svc.Deposit(t.Context(), srcAcct.ID, date, types.MustNewMoney("5000.00"), "")
		totalAmt := types.MustNewMoney("5000.00")
		_, _ = env.svc.Buy(t.Context(), srcAcct.ID, sec.ID, date, types.MustNewQuantity("10"), &totalAmt, nil, types.ZeroMoney, "")

		// Transfer all 10 shares
		_, err := env.svc.TransferShares(t.Context(), srcAcct.ID, dstAcct.ID, sec.ID, date, types.MustNewQuantity("10"), "", nil)
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}

		// Source position should be gone (zero shares)
		srcPos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), srcAcct.ID, sec.ID)
		if err != nil {
			t.Fatalf("GetByAccountAndSecurity() error = %v", err)
		}
		if !srcPos.Shares.IsZero() {
			t.Errorf("Expected source shares '0', got %q", srcPos.Shares.String())
		}

		// Destination should have all 10 shares
		dstPos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), dstAcct.ID, sec.ID)
		if err != nil {
			t.Fatalf("GetByAccountAndSecurity() error = %v", err)
		}
		if dstPos.Shares.String() != "10" {
			t.Errorf("Expected dest shares '10', got %q", dstPos.Shares.String())
		}
		if dstPos.AverageCostPerShare.String() != "500" {
			t.Errorf("Expected dest avg cost '500', got %q", dstPos.AverageCostPerShare.String())
		}
	})

	t.Run("transfer to existing position merges cost basis", func(t *testing.T) {
		env := createFullTestService(t)
		srcAcct := createInvAccount(t, env.accountRepo, "Source")
		dstAcct := createInvAccount(t, env.accountRepo, "Dest")
		sec := createSec(t, env.secRepo, "GOOG")
		date := types.NewDate(2024, time.March, 15)

		// Buy 10 shares at $200 in source
		_, _ = env.svc.Deposit(t.Context(), srcAcct.ID, date, types.MustNewMoney("10000.00"), "")
		srcTotal := types.MustNewMoney("2000.00")
		_, _ = env.svc.Buy(t.Context(), srcAcct.ID, sec.ID, date, types.MustNewQuantity("10"), &srcTotal, nil, types.ZeroMoney, "")

		// Buy 10 shares at $100 in destination
		_, _ = env.svc.Deposit(t.Context(), dstAcct.ID, date, types.MustNewMoney("10000.00"), "")
		dstTotal := types.MustNewMoney("1000.00")
		_, _ = env.svc.Buy(t.Context(), dstAcct.ID, sec.ID, date, types.MustNewQuantity("10"), &dstTotal, nil, types.ZeroMoney, "")

		// Transfer 5 shares from source to destination (5 shares at $200 avg cost)
		_, err := env.svc.TransferShares(t.Context(), srcAcct.ID, dstAcct.ID, sec.ID, date, types.MustNewQuantity("5"), "", nil)
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}

		// Source should have 5 shares at $200
		srcPos, _ := env.positionRepo.GetByAccountAndSecurity(t.Context(), srcAcct.ID, sec.ID)
		if srcPos.Shares.String() != "5" {
			t.Errorf("Expected source shares '5', got %q", srcPos.Shares.String())
		}

		// Destination should have 15 shares with merged cost basis
		// Existing: 10 shares × $100 = $1000
		// Transferred: 5 shares × $200 = $1000
		// Total: 15 shares, $2000 total cost → $133.333... avg
		dstPos, _ := env.positionRepo.GetByAccountAndSecurity(t.Context(), dstAcct.ID, sec.ID)
		if dstPos.Shares.String() != "15" {
			t.Errorf("Expected dest shares '15', got %q", dstPos.Shares.String())
		}
		// Cost basis should be preserved: (10*100 + 5*200) / 15 ≈ 133.33 avg
		// Due to decimal division precision, check within tolerance
		actualCostBasis := dstPos.CostBasis()
		expectedCostBasis := types.MustNewMoney("2000.00")
		diff := actualCostBasis.Sub(expectedCostBasis).Abs()
		tolerance := types.MustNewMoney("0.01")
		if diff.Cmp(tolerance) > 0 {
			t.Errorf("Expected dest cost basis ~'%s', got '%s' (diff: %s)", expectedCostBasis.String(), actualCostBasis.String(), diff.String())
		}
	})

	t.Run("transfer rejects insufficient shares", func(t *testing.T) {
		env := createFullTestService(t)
		srcAcct := createInvAccount(t, env.accountRepo, "Source")
		dstAcct := createInvAccount(t, env.accountRepo, "Dest")
		sec := createSec(t, env.secRepo, "TSLA")
		date := types.NewDate(2024, time.March, 15)

		// Buy only 5 shares
		_, _ = env.svc.Deposit(t.Context(), srcAcct.ID, date, types.MustNewMoney("5000.00"), "")
		totalAmt := types.MustNewMoney("500.00")
		_, _ = env.svc.Buy(t.Context(), srcAcct.ID, sec.ID, date, types.MustNewQuantity("5"), &totalAmt, nil, types.ZeroMoney, "")

		// Try to transfer 10
		_, err := env.svc.TransferShares(t.Context(), srcAcct.ID, dstAcct.ID, sec.ID, date, types.MustNewQuantity("10"), "", nil)
		if err == nil {
			t.Fatal("Expected error for insufficient shares")
		}
		if _, ok := errors.AsType[*InsufficientSharesError](err); !ok {
			t.Errorf("Expected InsufficientSharesError, got %T: %v", err, err)
		}
	})

	t.Run("transfer rejects non-positive shares", func(t *testing.T) {
		env := createFullTestService(t)
		srcAcct := createInvAccount(t, env.accountRepo, "Source")
		dstAcct := createInvAccount(t, env.accountRepo, "Dest")
		sec := createSec(t, env.secRepo, "NFLX")
		date := types.NewDate(2024, time.March, 15)

		_, err := env.svc.TransferShares(t.Context(), srcAcct.ID, dstAcct.ID, sec.ID, date, types.MustNewQuantity("0"), "", nil)
		if err == nil {
			t.Fatal("Expected error for zero shares")
		}

		_, err = env.svc.TransferShares(t.Context(), srcAcct.ID, dstAcct.ID, sec.ID, date, types.MustNewQuantity("-5"), "", nil)
		if err == nil {
			t.Fatal("Expected error for negative shares")
		}
	})

	t.Run("transfer rejects non-investment source account", func(t *testing.T) {
		env := createFullTestService(t)
		checkAcct := createCheckAccount(t, env.accountRepo, "Checking")
		invAcct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "AMD")
		date := types.NewDate(2024, time.March, 15)

		_, err := env.svc.TransferShares(t.Context(), checkAcct.ID, invAcct.ID, sec.ID, date, types.MustNewQuantity("10"), "", nil)
		if err == nil {
			t.Fatal("Expected error for non-investment source account")
		}
	})

	t.Run("transfer rejects non-investment destination account", func(t *testing.T) {
		env := createFullTestService(t)
		invAcct := createInvAccount(t, env.accountRepo, "Brokerage")
		checkAcct := createCheckAccount(t, env.accountRepo, "Checking")
		sec := createSec(t, env.secRepo, "NVDA")
		date := types.NewDate(2024, time.March, 15)

		_, err := env.svc.TransferShares(t.Context(), invAcct.ID, checkAcct.ID, sec.ID, date, types.MustNewQuantity("10"), "", nil)
		if err == nil {
			t.Fatal("Expected error for non-investment destination account")
		}
	})

	t.Run("transfer rejects same account", func(t *testing.T) {
		env := createFullTestService(t)
		invAcct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "META")
		date := types.NewDate(2024, time.March, 15)

		_, err := env.svc.TransferShares(t.Context(), invAcct.ID, invAcct.ID, sec.ID, date, types.MustNewQuantity("10"), "", nil)
		if err == nil {
			t.Fatal("Expected error for same account transfer")
		}
	})

	t.Run("transfer with memo sets memo on both transactions", func(t *testing.T) {
		env := createFullTestService(t)
		srcAcct := createInvAccount(t, env.accountRepo, "Source")
		dstAcct := createInvAccount(t, env.accountRepo, "Dest")
		sec := createSec(t, env.secRepo, "AMZN")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), srcAcct.ID, date, types.MustNewMoney("10000.00"), "")
		totalAmt := types.MustNewMoney("1000.00")
		_, _ = env.svc.Buy(t.Context(), srcAcct.ID, sec.ID, date, types.MustNewQuantity("10"), &totalAmt, nil, types.ZeroMoney, "")

		result, err := env.svc.TransferShares(t.Context(), srcAcct.ID, dstAcct.ID, sec.ID, date, types.MustNewQuantity("5"), "Account consolidation", nil)
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}

		if result.SourceTransaction.Memo.String != "Account consolidation" {
			t.Errorf("Expected source memo 'Account consolidation', got %q", result.SourceTransaction.Memo.String)
		}
		if result.DestinationTransaction.Memo.String != "Account consolidation" {
			t.Errorf("Expected dest memo 'Account consolidation', got %q", result.DestinationTransaction.Memo.String)
		}
	})

	t.Run("transfer with no position in source returns insufficient shares", func(t *testing.T) {
		env := createFullTestService(t)
		srcAcct := createInvAccount(t, env.accountRepo, "Source")
		dstAcct := createInvAccount(t, env.accountRepo, "Dest")
		sec := createSec(t, env.secRepo, "INTC")
		date := types.NewDate(2024, time.March, 15)

		// No shares bought in source, try to transfer
		_, err := env.svc.TransferShares(t.Context(), srcAcct.ID, dstAcct.ID, sec.ID, date, types.MustNewQuantity("10"), "", nil)
		if err == nil {
			t.Fatal("Expected error for no position")
		}
		if _, ok := errors.AsType[*InsufficientSharesError](err); !ok {
			t.Errorf("Expected InsufficientSharesError, got %T: %v", err, err)
		}
	})
}

// =============================================================================
// SM-091: Share transfer between investment accounts (lot-tracking)
// =============================================================================

func TestService_TransferShares_LotTracking(t *testing.T) {
	t.Parallel()
	t.Run("transfer reduces source lots and creates destination lots", func(t *testing.T) {
		env := createFullTestService(t)
		srcAcct := createLotTrackingAccount(t, env.accountRepo, "Source Tax")
		dstAcct := createLotTrackingAccount(t, env.accountRepo, "Dest Tax")
		sec := createSec(t, env.secRepo, "AAPL")
		buyDate := types.NewDate(2024, time.March, 15)

		// Deposit cash and buy shares in source account
		_, err := env.svc.Deposit(t.Context(), srcAcct.ID, buyDate, types.MustNewMoney("10000.00"), "")
		if err != nil {
			t.Fatalf("Deposit() error = %v", err)
		}
		buyTotal := types.MustNewMoney("1850.00")
		_, err = env.svc.Buy(t.Context(), srcAcct.ID, sec.ID, buyDate, types.MustNewQuantity("10"), &buyTotal, nil, types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("Buy() error = %v", err)
		}

		// Get the source lot
		lots, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), srcAcct.ID, sec.ID, false)
		if err != nil {
			t.Fatalf("ListByAccountAndSecurity() error = %v", err)
		}
		if len(lots) != 1 {
			t.Fatalf("Expected 1 lot, got %d", len(lots))
		}

		// Transfer 5 shares from source to destination
		transferDate := types.NewDate(2024, time.June, 1)
		allocs := []SellLotAllocation{{LotID: lots[0].ID, Shares: types.MustNewQuantity("5")}}
		result, err := env.svc.TransferShares(t.Context(), srcAcct.ID, dstAcct.ID, sec.ID, transferDate, types.MustNewQuantity("5"), "Consolidate", allocs)
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}

		// Verify result
		if result.SourceTransaction == nil || result.DestinationTransaction == nil {
			t.Fatal("Expected non-nil transactions")
		}
		if result.SourceTransaction.Type != TransactionTypeTransferShares {
			t.Errorf("Expected type transfer_shares, got %s", result.SourceTransaction.Type)
		}

		// Verify source lot reduced to 5 shares
		updatedLots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), srcAcct.ID, sec.ID, false)
		if len(updatedLots) != 1 {
			t.Fatalf("Expected 1 open source lot, got %d", len(updatedLots))
		}
		if updatedLots[0].Shares.String() != "5" {
			t.Errorf("Expected source lot shares '5', got %q", updatedLots[0].Shares.String())
		}

		// Verify destination lot created with original purchase_date and cost_per_share
		dstLots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), dstAcct.ID, sec.ID, false)
		if len(dstLots) != 1 {
			t.Fatalf("Expected 1 destination lot, got %d", len(dstLots))
		}
		if dstLots[0].Shares.String() != "5" {
			t.Errorf("Expected dest lot shares '5', got %q", dstLots[0].Shares.String())
		}
		if dstLots[0].CostPerShare.String() != "185" {
			t.Errorf("Expected dest lot cost_per_share '185', got %q", dstLots[0].CostPerShare.String())
		}
		// Purchase date should be preserved from the original buy
		if dstLots[0].PurchaseDate.Time().Format("2006-01-02") != "2024-03-15" {
			t.Errorf("Expected dest lot purchase_date '2024-03-15', got %q", dstLots[0].PurchaseDate.Time().Format("2006-01-02"))
		}

		// Verify no cash movement
		srcCash, _ := env.svc.GetCashBalance(t.Context(), srcAcct.ID)
		if srcCash.String() != "8150" {
			t.Errorf("Expected source cash '8150', got %q", srcCash.String())
		}
		dstCash, _ := env.svc.GetCashBalance(t.Context(), dstAcct.ID)
		if dstCash.String() != "0" {
			t.Errorf("Expected dest cash '0', got %q", dstCash.String())
		}
	})

	t.Run("source lot closed when all shares transferred", func(t *testing.T) {
		env := createFullTestService(t)
		srcAcct := createLotTrackingAccount(t, env.accountRepo, "Source Tax")
		dstAcct := createLotTrackingAccount(t, env.accountRepo, "Dest Tax")
		sec := createSec(t, env.secRepo, "MSFT")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), srcAcct.ID, date, types.MustNewMoney("5000.00"), "")
		buyTotal := types.MustNewMoney("1000.00")
		_, _ = env.svc.Buy(t.Context(), srcAcct.ID, sec.ID, date, types.MustNewQuantity("10"), &buyTotal, nil, types.ZeroMoney, "")

		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), srcAcct.ID, sec.ID, false)
		allocs := []SellLotAllocation{{LotID: lots[0].ID, Shares: types.MustNewQuantity("10")}}

		_, err := env.svc.TransferShares(t.Context(), srcAcct.ID, dstAcct.ID, sec.ID, date, types.MustNewQuantity("10"), "", allocs)
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}

		// Source lot should be closed
		openLots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), srcAcct.ID, sec.ID, false)
		if len(openLots) != 0 {
			t.Errorf("Expected 0 open source lots, got %d", len(openLots))
		}
		allLots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), srcAcct.ID, sec.ID, true)
		if len(allLots) != 1 {
			t.Fatalf("Expected 1 total source lot (closed), got %d", len(allLots))
		}
		if !allLots[0].Closed {
			t.Error("Expected source lot to be closed")
		}

		// Destination lot should have all 10 shares
		dstLots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), dstAcct.ID, sec.ID, false)
		if len(dstLots) != 1 {
			t.Fatalf("Expected 1 dest lot, got %d", len(dstLots))
		}
		if dstLots[0].Shares.String() != "10" {
			t.Errorf("Expected dest lot shares '10', got %q", dstLots[0].Shares.String())
		}
	})

	t.Run("transfer from multiple lots creates multiple destination lots", func(t *testing.T) {
		env := createFullTestService(t)
		srcAcct := createLotTrackingAccount(t, env.accountRepo, "Source Tax")
		dstAcct := createLotTrackingAccount(t, env.accountRepo, "Dest Tax")
		sec := createSec(t, env.secRepo, "GOOG")
		date1 := types.NewDate(2024, time.January, 15)
		date2 := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), srcAcct.ID, date1, types.MustNewMoney("20000.00"), "")

		// Buy two lots at different prices
		buy1Total := types.MustNewMoney("1000.00") // 10 shares @ $100
		_, _ = env.svc.Buy(t.Context(), srcAcct.ID, sec.ID, date1, types.MustNewQuantity("10"), &buy1Total, nil, types.ZeroMoney, "")
		buy2Total := types.MustNewMoney("3000.00") // 10 shares @ $300
		_, _ = env.svc.Buy(t.Context(), srcAcct.ID, sec.ID, date2, types.MustNewQuantity("10"), &buy2Total, nil, types.ZeroMoney, "")

		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), srcAcct.ID, sec.ID, false)
		if len(lots) != 2 {
			t.Fatalf("Expected 2 lots, got %d", len(lots))
		}

		// Transfer 5 from each lot
		allocs := []SellLotAllocation{
			{LotID: lots[0].ID, Shares: types.MustNewQuantity("5")},
			{LotID: lots[1].ID, Shares: types.MustNewQuantity("5")},
		}
		transferDate := types.NewDate(2024, time.June, 1)
		_, err := env.svc.TransferShares(t.Context(), srcAcct.ID, dstAcct.ID, sec.ID, transferDate, types.MustNewQuantity("10"), "", allocs)
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}

		// Verify source lots each have 5 remaining
		srcLots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), srcAcct.ID, sec.ID, false)
		if len(srcLots) != 2 {
			t.Fatalf("Expected 2 open source lots, got %d", len(srcLots))
		}
		for _, l := range srcLots {
			if l.Shares.String() != "5" {
				t.Errorf("Expected source lot shares '5', got %q", l.Shares.String())
			}
		}

		// Verify 2 destination lots created with original cost basis
		dstLots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), dstAcct.ID, sec.ID, false)
		if len(dstLots) != 2 {
			t.Fatalf("Expected 2 dest lots, got %d", len(dstLots))
		}

		// Verify each dest lot preserves original purchase_date and cost_per_share
		for _, dl := range dstLots {
			if dl.Shares.String() != "5" {
				t.Errorf("Expected dest lot shares '5', got %q", dl.Shares.String())
			}
		}
		// Find which dest lot matches which source lot by cost
		costMap := make(map[string]string)
		for _, dl := range dstLots {
			costMap[dl.CostPerShare.String()] = dl.PurchaseDate.Time().Format("2006-01-02")
		}
		if costMap["100"] != "2024-01-15" {
			t.Errorf("Expected dest lot with cost '100' to have purchase_date '2024-01-15', got %q", costMap["100"])
		}
		if costMap["300"] != "2024-03-15" {
			t.Errorf("Expected dest lot with cost '300' to have purchase_date '2024-03-15', got %q", costMap["300"])
		}
	})

	t.Run("junction records created for source transaction", func(t *testing.T) {
		env := createFullTestService(t)
		srcAcct := createLotTrackingAccount(t, env.accountRepo, "Source Tax")
		dstAcct := createLotTrackingAccount(t, env.accountRepo, "Dest Tax")
		sec := createSec(t, env.secRepo, "TSLA")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), srcAcct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("2000.00")
		_, _ = env.svc.Buy(t.Context(), srcAcct.ID, sec.ID, date, types.MustNewQuantity("10"), &buyTotal, nil, types.ZeroMoney, "")

		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), srcAcct.ID, sec.ID, false)
		allocs := []SellLotAllocation{{LotID: lots[0].ID, Shares: types.MustNewQuantity("5")}}

		result, err := env.svc.TransferShares(t.Context(), srcAcct.ID, dstAcct.ID, sec.ID, date, types.MustNewQuantity("5"), "", allocs)
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}

		// Verify junction records for source transaction
		tls, err := env.transactionLotRepo.GetByTransaction(t.Context(), result.SourceTransaction.ID)
		if err != nil {
			t.Fatalf("GetByTransaction() error = %v", err)
		}
		if len(tls) != 1 {
			t.Fatalf("Expected 1 junction record, got %d", len(tls))
		}
		if tls[0].LotID != lots[0].ID {
			t.Errorf("Expected lot ID %s, got %s", lots[0].ID, tls[0].LotID)
		}
		if tls[0].Shares.String() != "5" {
			t.Errorf("Expected junction shares '5', got %q", tls[0].Shares.String())
		}
	})

	t.Run("lot allocation mismatch returns error", func(t *testing.T) {
		env := createFullTestService(t)
		srcAcct := createLotTrackingAccount(t, env.accountRepo, "Source Tax")
		dstAcct := createLotTrackingAccount(t, env.accountRepo, "Dest Tax")
		sec := createSec(t, env.secRepo, "NFLX")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), srcAcct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("2000.00")
		_, _ = env.svc.Buy(t.Context(), srcAcct.ID, sec.ID, date, types.MustNewQuantity("10"), &buyTotal, nil, types.ZeroMoney, "")

		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), srcAcct.ID, sec.ID, false)
		// Allocate 3 shares from lot but request transfer of 5
		allocs := []SellLotAllocation{{LotID: lots[0].ID, Shares: types.MustNewQuantity("3")}}

		_, err := env.svc.TransferShares(t.Context(), srcAcct.ID, dstAcct.ID, sec.ID, date, types.MustNewQuantity("5"), "", allocs)
		if err == nil {
			t.Fatal("Expected error for allocation mismatch")
		}
		if _, ok := errors.AsType[*LotAllocationMismatchError](err); !ok {
			t.Errorf("Expected LotAllocationMismatchError, got %T: %v", err, err)
		}
	})

	// A lot-tracking source with no lot allocations was refused ("lot
	// allocations required"). From the owner's decision (HIGH-42) it gives
	// its shares FIFO from the lots open on the date: the oldest lot first,
	// and no lot that was bought after the date.
	t.Run("no lot allocations take the shares FIFO", func(t *testing.T) {
		env := createFullTestService(t)
		srcAcct := createLotTrackingAccount(t, env.accountRepo, "Source Tax")
		dstAcct := createLotTrackingAccount(t, env.accountRepo, "Dest Tax")
		sec := createSec(t, env.secRepo, "AMD")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), srcAcct.ID, date, types.MustNewMoney("10000.00"), "")
		for _, buy := range []struct {
			date   types.Date
			shares string
		}{{date.AddDays(-30), "4"}, {date.AddDays(-10), "6"}, {date.AddDays(5), "8"}} {
			buyTotal := types.MustNewMoney("600.00")
			if _, err := env.svc.Buy(t.Context(), srcAcct.ID, sec.ID, buy.date, types.MustNewQuantity(buy.shares), &buyTotal, nil, types.ZeroMoney, ""); err != nil {
				t.Fatal(err)
			}
		}

		if _, err := env.svc.TransferShares(t.Context(), srcAcct.ID, dstAcct.ID, sec.ID, date, types.MustNewQuantity("11"), "", nil); err == nil {
			t.Fatal("transfer of 11 shares took from a lot bought after its date")
		} else if _, ok := errors.AsType[*InsufficientSharesError](err); !ok {
			t.Errorf("error = %T %v, want *InsufficientSharesError", err, err)
		}
		if _, err := env.svc.TransferShares(t.Context(), srcAcct.ID, dstAcct.ID, sec.ID, date, types.MustNewQuantity("5"), "", nil); err != nil {
			t.Fatalf("transfer with no lot allocations: %v", err)
		}
		lots, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), srcAcct.ID, sec.ID, false)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, l := range lots {
			got = append(got, l.Shares.String())
		}
		if strings.Join(got, " ") != "5 8" {
			t.Errorf("open source lots = %v, want 5 8 (4 from the oldest lot, 1 from the next)", got)
		}
	})

	t.Run("lot not found returns error", func(t *testing.T) {
		env := createFullTestService(t)
		srcAcct := createLotTrackingAccount(t, env.accountRepo, "Source Tax")
		dstAcct := createLotTrackingAccount(t, env.accountRepo, "Dest Tax")
		sec := createSec(t, env.secRepo, "INTC")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), srcAcct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("2000.00")
		_, _ = env.svc.Buy(t.Context(), srcAcct.ID, sec.ID, date, types.MustNewQuantity("10"), &buyTotal, nil, types.ZeroMoney, "")

		fakeID := types.NewID()
		allocs := []SellLotAllocation{{LotID: fakeID, Shares: types.MustNewQuantity("5")}}

		_, err := env.svc.TransferShares(t.Context(), srcAcct.ID, dstAcct.ID, sec.ID, date, types.MustNewQuantity("5"), "", allocs)
		if err == nil {
			t.Fatal("Expected error for non-existent lot")
		}
		if _, ok := errors.AsType[*LotNotFoundError](err); !ok {
			t.Errorf("Expected LotNotFoundError, got %T: %v", err, err)
		}
	})

	t.Run("lot insufficient shares returns error", func(t *testing.T) {
		env := createFullTestService(t)
		srcAcct := createLotTrackingAccount(t, env.accountRepo, "Source Tax")
		dstAcct := createLotTrackingAccount(t, env.accountRepo, "Dest Tax")
		sec := createSec(t, env.secRepo, "META")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), srcAcct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1000.00")
		_, _ = env.svc.Buy(t.Context(), srcAcct.ID, sec.ID, date, types.MustNewQuantity("5"), &buyTotal, nil, types.ZeroMoney, "")

		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), srcAcct.ID, sec.ID, false)
		// Try to transfer 10 from a lot that only has 5
		allocs := []SellLotAllocation{{LotID: lots[0].ID, Shares: types.MustNewQuantity("10")}}

		_, err := env.svc.TransferShares(t.Context(), srcAcct.ID, dstAcct.ID, sec.ID, date, types.MustNewQuantity("10"), "", allocs)
		if err == nil {
			t.Fatal("Expected error for insufficient lot shares")
		}
		if _, ok := errors.AsType[*LotInsufficientSharesError](err); !ok {
			t.Errorf("Expected LotInsufficientSharesError, got %T: %v", err, err)
		}
	})

	t.Run("lot-tracking source to non-lot destination updates position", func(t *testing.T) {
		env := createFullTestService(t)
		srcAcct := createLotTrackingAccount(t, env.accountRepo, "Source Tax")
		dstAcct := createInvAccount(t, env.accountRepo, "Dest NonLot")
		sec := createSec(t, env.secRepo, "NVDA")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), srcAcct.ID, date, types.MustNewMoney("10000.00"), "")
		buyTotal := types.MustNewMoney("1850.00")
		_, _ = env.svc.Buy(t.Context(), srcAcct.ID, sec.ID, date, types.MustNewQuantity("10"), &buyTotal, nil, types.ZeroMoney, "")

		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), srcAcct.ID, sec.ID, false)
		allocs := []SellLotAllocation{{LotID: lots[0].ID, Shares: types.MustNewQuantity("5")}}

		_, err := env.svc.TransferShares(t.Context(), srcAcct.ID, dstAcct.ID, sec.ID, date, types.MustNewQuantity("5"), "", allocs)
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}

		// Verify destination gets a position (not lots)
		dstPos, _ := env.positionRepo.GetByAccountAndSecurity(t.Context(), dstAcct.ID, sec.ID)
		if dstPos.Shares.String() != "5" {
			t.Errorf("Expected dest position shares '5', got %q", dstPos.Shares.String())
		}
		if dstPos.AverageCostPerShare.String() != "185" {
			t.Errorf("Expected dest avg cost '185', got %q", dstPos.AverageCostPerShare.String())
		}

		// Verify no lots created in destination
		dstLots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), dstAcct.ID, sec.ID, false)
		if len(dstLots) != 0 {
			t.Errorf("Expected 0 dest lots for non-lot account, got %d", len(dstLots))
		}
	})
}

// SM-092: Share transfer: lot-tracking to non-lot-tracking
// =============================================================================

func TestService_TransferShares_LotToNonLot(t *testing.T) {
	t.Parallel()
	t.Run("multiple lots closed and destination position gets aggregated cost basis", func(t *testing.T) {
		env := createFullTestService(t)
		srcAcct := createLotTrackingAccount(t, env.accountRepo, "Source LotTrack")
		dstAcct := createInvAccount(t, env.accountRepo, "Dest Average")
		sec := createSec(t, env.secRepo, "AAPL")
		date1 := types.NewDate(2024, time.January, 15)
		date2 := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), srcAcct.ID, date1, types.MustNewMoney("20000.00"), "")

		// Buy two lots at different prices
		buy1Total := types.MustNewMoney("1000.00") // 10 shares @ $100
		_, _ = env.svc.Buy(t.Context(), srcAcct.ID, sec.ID, date1, types.MustNewQuantity("10"), &buy1Total, nil, types.ZeroMoney, "")
		buy2Total := types.MustNewMoney("3000.00") // 10 shares @ $300
		_, _ = env.svc.Buy(t.Context(), srcAcct.ID, sec.ID, date2, types.MustNewQuantity("10"), &buy2Total, nil, types.ZeroMoney, "")

		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), srcAcct.ID, sec.ID, false)
		if len(lots) != 2 {
			t.Fatalf("Expected 2 lots, got %d", len(lots))
		}

		// Transfer ALL shares from both lots to non-lot destination
		allocs := []SellLotAllocation{
			{LotID: lots[0].ID, Shares: types.MustNewQuantity("10")},
			{LotID: lots[1].ID, Shares: types.MustNewQuantity("10")},
		}
		transferDate := types.NewDate(2024, time.June, 1)
		_, err := env.svc.TransferShares(t.Context(), srcAcct.ID, dstAcct.ID, sec.ID, transferDate, types.MustNewQuantity("20"), "", allocs)
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}

		// Verify both source lots are closed
		openLots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), srcAcct.ID, sec.ID, false)
		if len(openLots) != 0 {
			t.Errorf("Expected 0 open source lots, got %d", len(openLots))
		}
		allLots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), srcAcct.ID, sec.ID, true)
		if len(allLots) != 2 {
			t.Fatalf("Expected 2 total source lots (both closed), got %d", len(allLots))
		}
		for _, l := range allLots {
			if !l.Closed {
				t.Errorf("Expected source lot %s to be closed", l.ID)
			}
		}

		// Verify destination position has aggregated cost basis
		// Total cost = (10 × $100) + (10 × $300) = $4000
		// Weighted average cost per share = $4000 / 20 = $200
		dstPos, _ := env.positionRepo.GetByAccountAndSecurity(t.Context(), dstAcct.ID, sec.ID)
		if dstPos.Shares.String() != "20" {
			t.Errorf("Expected dest position shares '20', got %q", dstPos.Shares.String())
		}
		if dstPos.AverageCostPerShare.String() != "200" {
			t.Errorf("Expected dest avg cost '200', got %q", dstPos.AverageCostPerShare.String())
		}

		// Verify no lots created in destination
		dstLots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), dstAcct.ID, sec.ID, false)
		if len(dstLots) != 0 {
			t.Errorf("Expected 0 dest lots for non-lot account, got %d", len(dstLots))
		}
	})

	t.Run("partial transfer from multiple lots preserves remaining source lots", func(t *testing.T) {
		env := createFullTestService(t)
		srcAcct := createLotTrackingAccount(t, env.accountRepo, "Source LotTrack")
		dstAcct := createInvAccount(t, env.accountRepo, "Dest Average")
		sec := createSec(t, env.secRepo, "MSFT")
		date1 := types.NewDate(2024, time.January, 10)
		date2 := types.NewDate(2024, time.February, 20)

		_, _ = env.svc.Deposit(t.Context(), srcAcct.ID, date1, types.MustNewMoney("20000.00"), "")

		// Lot 1: 10 shares @ $200
		buy1Total := types.MustNewMoney("2000.00")
		_, _ = env.svc.Buy(t.Context(), srcAcct.ID, sec.ID, date1, types.MustNewQuantity("10"), &buy1Total, nil, types.ZeroMoney, "")
		// Lot 2: 10 shares @ $400
		buy2Total := types.MustNewMoney("4000.00")
		_, _ = env.svc.Buy(t.Context(), srcAcct.ID, sec.ID, date2, types.MustNewQuantity("10"), &buy2Total, nil, types.ZeroMoney, "")

		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), srcAcct.ID, sec.ID, false)
		if len(lots) != 2 {
			t.Fatalf("Expected 2 lots, got %d", len(lots))
		}

		// Transfer 3 from each lot (partial)
		allocs := []SellLotAllocation{
			{LotID: lots[0].ID, Shares: types.MustNewQuantity("3")},
			{LotID: lots[1].ID, Shares: types.MustNewQuantity("3")},
		}
		transferDate := types.NewDate(2024, time.June, 1)
		_, err := env.svc.TransferShares(t.Context(), srcAcct.ID, dstAcct.ID, sec.ID, transferDate, types.MustNewQuantity("6"), "", allocs)
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}

		// Verify source lots are NOT closed — still have 7 shares each
		srcLots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), srcAcct.ID, sec.ID, false)
		if len(srcLots) != 2 {
			t.Fatalf("Expected 2 open source lots, got %d", len(srcLots))
		}
		for _, l := range srcLots {
			if l.Shares.String() != "7" {
				t.Errorf("Expected source lot shares '7', got %q", l.Shares.String())
			}
			if l.Closed {
				t.Errorf("Source lot should not be closed")
			}
		}

		// Verify destination position
		// Total cost = (3 × $200) + (3 × $400) = $600 + $1200 = $1800
		// Average cost per share = $1800 / 6 = $300
		dstPos, _ := env.positionRepo.GetByAccountAndSecurity(t.Context(), dstAcct.ID, sec.ID)
		if dstPos.Shares.String() != "6" {
			t.Errorf("Expected dest position shares '6', got %q", dstPos.Shares.String())
		}
		if dstPos.AverageCostPerShare.String() != "300" {
			t.Errorf("Expected dest avg cost '300', got %q", dstPos.AverageCostPerShare.String())
		}
	})

	t.Run("transfer to existing destination position merges cost basis", func(t *testing.T) {
		env := createFullTestService(t)
		srcAcct := createLotTrackingAccount(t, env.accountRepo, "Source LotTrack")
		dstAcct := createInvAccount(t, env.accountRepo, "Dest Average")
		sec := createSec(t, env.secRepo, "GOOG")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), srcAcct.ID, date, types.MustNewMoney("20000.00"), "")
		_, _ = env.svc.Deposit(t.Context(), dstAcct.ID, date, types.MustNewMoney("20000.00"), "")

		// Destination already holds 10 shares @ $100 average
		dstBuyTotal := types.MustNewMoney("1000.00")
		_, _ = env.svc.Buy(t.Context(), dstAcct.ID, sec.ID, date, types.MustNewQuantity("10"), &dstBuyTotal, nil, types.ZeroMoney, "")

		// Source lot: 10 shares @ $300
		srcBuyTotal := types.MustNewMoney("3000.00")
		_, _ = env.svc.Buy(t.Context(), srcAcct.ID, sec.ID, date, types.MustNewQuantity("10"), &srcBuyTotal, nil, types.ZeroMoney, "")

		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), srcAcct.ID, sec.ID, false)
		allocs := []SellLotAllocation{{LotID: lots[0].ID, Shares: types.MustNewQuantity("10")}}

		_, err := env.svc.TransferShares(t.Context(), srcAcct.ID, dstAcct.ID, sec.ID, date, types.MustNewQuantity("10"), "Consolidate", allocs)
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}

		// Verify destination position merges correctly
		// Existing: 10 shares × $100 = $1000
		// Incoming: 10 shares × $300 = $3000
		// Total: 20 shares, $4000 cost → $200 avg
		dstPos, _ := env.positionRepo.GetByAccountAndSecurity(t.Context(), dstAcct.ID, sec.ID)
		if dstPos.Shares.String() != "20" {
			t.Errorf("Expected dest position shares '20', got %q", dstPos.Shares.String())
		}
		if dstPos.AverageCostPerShare.String() != "200" {
			t.Errorf("Expected dest avg cost '200', got %q", dstPos.AverageCostPerShare.String())
		}
	})

	t.Run("junction records created for source transaction in mixed transfer", func(t *testing.T) {
		env := createFullTestService(t)
		srcAcct := createLotTrackingAccount(t, env.accountRepo, "Source LotTrack")
		dstAcct := createInvAccount(t, env.accountRepo, "Dest Average")
		sec := createSec(t, env.secRepo, "TSLA")
		date1 := types.NewDate(2024, time.January, 15)
		date2 := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), srcAcct.ID, date1, types.MustNewMoney("20000.00"), "")

		// Buy two lots
		buy1Total := types.MustNewMoney("500.00") // 5 shares @ $100
		_, _ = env.svc.Buy(t.Context(), srcAcct.ID, sec.ID, date1, types.MustNewQuantity("5"), &buy1Total, nil, types.ZeroMoney, "")
		buy2Total := types.MustNewMoney("1000.00") // 5 shares @ $200
		_, _ = env.svc.Buy(t.Context(), srcAcct.ID, sec.ID, date2, types.MustNewQuantity("5"), &buy2Total, nil, types.ZeroMoney, "")

		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), srcAcct.ID, sec.ID, false)
		if len(lots) != 2 {
			t.Fatalf("Expected 2 lots, got %d", len(lots))
		}

		allocs := []SellLotAllocation{
			{LotID: lots[0].ID, Shares: types.MustNewQuantity("2")},
			{LotID: lots[1].ID, Shares: types.MustNewQuantity("3")},
		}

		result, err := env.svc.TransferShares(t.Context(), srcAcct.ID, dstAcct.ID, sec.ID, date2, types.MustNewQuantity("5"), "", allocs)
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}

		// Verify junction records exist for the source transaction
		tls, err := env.transactionLotRepo.GetByTransaction(t.Context(), result.SourceTransaction.ID)
		if err != nil {
			t.Fatalf("GetByTransaction() error = %v", err)
		}
		if len(tls) != 2 {
			t.Fatalf("Expected 2 junction records, got %d", len(tls))
		}

		// Build map of lot ID to shares
		junctionMap := make(map[types.ID]string)
		for _, tl := range tls {
			junctionMap[tl.LotID] = tl.Shares.String()
		}
		if junctionMap[lots[0].ID] != "2" {
			t.Errorf("Expected junction shares '2' for lot 0, got %q", junctionMap[lots[0].ID])
		}
		if junctionMap[lots[1].ID] != "3" {
			t.Errorf("Expected junction shares '3' for lot 1, got %q", junctionMap[lots[1].ID])
		}
	})

	t.Run("no cash movement in mixed transfer", func(t *testing.T) {
		env := createFullTestService(t)
		srcAcct := createLotTrackingAccount(t, env.accountRepo, "Source LotTrack")
		dstAcct := createInvAccount(t, env.accountRepo, "Dest Average")
		sec := createSec(t, env.secRepo, "META")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), srcAcct.ID, date, types.MustNewMoney("10000.00"), "")
		_, _ = env.svc.Deposit(t.Context(), dstAcct.ID, date, types.MustNewMoney("5000.00"), "")

		buyTotal := types.MustNewMoney("2000.00") // 10 shares @ $200
		_, _ = env.svc.Buy(t.Context(), srcAcct.ID, sec.ID, date, types.MustNewQuantity("10"), &buyTotal, nil, types.ZeroMoney, "")

		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), srcAcct.ID, sec.ID, false)
		allocs := []SellLotAllocation{{LotID: lots[0].ID, Shares: types.MustNewQuantity("10")}}

		_, err := env.svc.TransferShares(t.Context(), srcAcct.ID, dstAcct.ID, sec.ID, date, types.MustNewQuantity("10"), "", allocs)
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}

		// Source cash should be 10000 - 2000 (buy) = 8000, unchanged by transfer
		srcCash, _ := env.svc.GetCashBalance(t.Context(), srcAcct.ID)
		if srcCash.String() != "8000" {
			t.Errorf("Expected source cash '8000', got %q", srcCash.String())
		}

		// Dest cash should be 5000, unchanged by transfer
		dstCash, _ := env.svc.GetCashBalance(t.Context(), dstAcct.ID)
		if dstCash.String() != "5000" {
			t.Errorf("Expected dest cash '5000', got %q", dstCash.String())
		}
	})

	t.Run("transaction records have correct amounts and types", func(t *testing.T) {
		env := createFullTestService(t)
		srcAcct := createLotTrackingAccount(t, env.accountRepo, "Source LotTrack")
		dstAcct := createInvAccount(t, env.accountRepo, "Dest Average")
		sec := createSec(t, env.secRepo, "AMD")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), srcAcct.ID, date, types.MustNewMoney("10000.00"), "")

		// 10 shares @ $150
		buyTotal := types.MustNewMoney("1500.00")
		_, _ = env.svc.Buy(t.Context(), srcAcct.ID, sec.ID, date, types.MustNewQuantity("10"), &buyTotal, nil, types.ZeroMoney, "")

		lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), srcAcct.ID, sec.ID, false)
		allocs := []SellLotAllocation{{LotID: lots[0].ID, Shares: types.MustNewQuantity("10")}}

		result, err := env.svc.TransferShares(t.Context(), srcAcct.ID, dstAcct.ID, sec.ID, date, types.MustNewQuantity("10"), "Move shares", allocs)
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}

		// Source transaction: negative cost basis
		if result.SourceTransaction.Type != TransactionTypeTransferShares {
			t.Errorf("Expected source type transfer_shares, got %s", result.SourceTransaction.Type)
		}
		if result.SourceTransaction.TotalAmount.String() != "-1500" {
			t.Errorf("Expected source amount '-1500', got %q", result.SourceTransaction.TotalAmount.String())
		}
		if result.SourceTransaction.Shares.Quantity.String() != "10" {
			t.Errorf("Expected source shares '10', got %q", result.SourceTransaction.Shares.Quantity.String())
		}

		// Destination transaction: positive cost basis
		if result.DestinationTransaction.Type != TransactionTypeTransferShares {
			t.Errorf("Expected dest type transfer_shares, got %s", result.DestinationTransaction.Type)
		}
		if result.DestinationTransaction.TotalAmount.String() != "1500" {
			t.Errorf("Expected dest amount '1500', got %q", result.DestinationTransaction.TotalAmount.String())
		}
		if result.DestinationTransaction.Shares.Quantity.String() != "10" {
			t.Errorf("Expected dest shares '10', got %q", result.DestinationTransaction.Shares.Quantity.String())
		}

		// Both linked via same transfer ID
		if !result.SourceTransaction.TransferID.Valid {
			t.Error("Expected source transaction to have transfer ID")
		}
		if result.SourceTransaction.TransferID.ID != result.DestinationTransaction.TransferID.ID {
			t.Error("Expected matching transfer IDs")
		}
	})
}

// =============================================================================
// SharesBySecurity (used by split-dialog preview)
// =============================================================================

func TestService_SharesBySecurity(t *testing.T) {
	t.Parallel()
	t.Run("aggregates lot-tracking and non-lot-tracking accounts", func(t *testing.T) {
		env := createFullTestService(t)
		nonLot := createInvAccount(t, env.accountRepo, "Brokerage Avg")
		lotAcct := createLotTrackingAccount(t, env.accountRepo, "IRA Lots")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), nonLot.ID, date, types.MustNewMoney("10000.00"), "")
		_, _ = env.svc.Deposit(t.Context(), lotAcct.ID, date, types.MustNewMoney("10000.00"), "")

		nonLotBuy := types.MustNewMoney("750.00")
		if _, err := env.svc.Buy(t.Context(), nonLot.ID, sec.ID, date, types.MustNewQuantity("5"), &nonLotBuy, nil, types.ZeroMoney, ""); err != nil {
			t.Fatalf("Buy(nonLot) error = %v", err)
		}

		lotBuy := types.MustNewMoney("1500.00")
		if _, err := env.svc.Buy(t.Context(), lotAcct.ID, sec.ID, date, types.MustNewQuantity("10"), &lotBuy, nil, types.ZeroMoney, ""); err != nil {
			t.Fatalf("Buy(lotAcct) error = %v", err)
		}

		results, err := env.svc.SharesBySecurity(t.Context(), sec.ID)
		if err != nil {
			t.Fatalf("SharesBySecurity() error = %v", err)
		}
		if len(results) != 2 {
			t.Fatalf("expected 2 accounts, got %d", len(results))
		}

		// Sorted alphabetically: "Brokerage Avg" before "IRA Lots".
		if results[0].AccountName != "Brokerage Avg" {
			t.Errorf("results[0].AccountName = %q, want %q", results[0].AccountName, "Brokerage Avg")
		}
		if results[0].Shares.String() != "5" {
			t.Errorf("results[0].Shares = %q, want %q", results[0].Shares.String(), "5")
		}
		if results[1].AccountName != "IRA Lots" {
			t.Errorf("results[1].AccountName = %q, want %q", results[1].AccountName, "IRA Lots")
		}
		if results[1].Shares.String() != "10" {
			t.Errorf("results[1].Shares = %q, want %q", results[1].Shares.String(), "10")
		}
	})

	t.Run("does not double-count an account with lots and a position row", func(t *testing.T) {
		// An enable-lots that failed part way before HIGH-13 left both.
		// SharesBySecurity must report the lot sum once, not lots + position.
		env := createFullTestService(t)
		lotAcct := createLotTrackingAccount(t, env.accountRepo, "IRA Lots")
		sec := createSec(t, env.secRepo, "AAPL")
		date := types.NewDate(2024, time.March, 15)

		_, _ = env.svc.Deposit(t.Context(), lotAcct.ID, date, types.MustNewMoney("10000.00"), "")
		buy := types.MustNewMoney("1500.00")
		if _, err := env.svc.Buy(t.Context(), lotAcct.ID, sec.ID, date, types.MustNewQuantity("10"), &buy, nil, types.ZeroMoney, ""); err != nil {
			t.Fatalf("Buy() error = %v", err)
		}
		// Simulate the leftover position row.
		pos := NewPositionWithShares(lotAcct.ID, sec.ID, types.MustNewQuantity("10"), types.MustNewMoney("150"))
		if err := env.positionRepo.CreateOrUpdate(t.Context(), &pos); err != nil {
			t.Fatalf("CreateOrUpdate(position) error = %v", err)
		}

		results, err := env.svc.SharesBySecurity(t.Context(), sec.ID)
		if err != nil {
			t.Fatalf("SharesBySecurity() error = %v", err)
		}
		if len(results) != 1 {
			t.Fatalf("expected 1 account, got %d", len(results))
		}
		if results[0].Shares.String() != "10" {
			t.Errorf("shares = %q, want %q (lot sum, not lot+position)", results[0].Shares.String(), "10")
		}
	})

	t.Run("as-of date returns only shares held on or before that date", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "IRA")
		sec := createSec(t, env.secRepo, "VTI")
		early := types.NewDate(2018, time.January, 2)
		late := types.NewDate(2020, time.January, 2)
		cutoff := types.NewDate(2019, time.January, 1)
		p := types.MustNewMoney("100.00")

		_, _ = env.svc.Deposit(t.Context(), acct.ID, early, types.MustNewMoney("100000.00"), "")
		if _, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, early, types.MustNewQuantity("10"), nil, &p, types.ZeroMoney, ""); err != nil {
			t.Fatalf("Buy(early) error = %v", err)
		}
		if _, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, late, types.MustNewQuantity("5"), nil, &p, types.ZeroMoney, ""); err != nil {
			t.Fatalf("Buy(late) error = %v", err)
		}

		// As of the cutoff, only the early lot (10) was held.
		asOf, err := env.svc.SharesBySecurityAsOf(t.Context(), sec.ID, cutoff)
		if err != nil {
			t.Fatalf("SharesBySecurityAsOf() error = %v", err)
		}
		if len(asOf) != 1 || asOf[0].Shares.String() != "10" {
			t.Errorf("as-of cutoff = %v, want one account with 10 shares", asOf)
		}

		// Before any purchase, nothing was held.
		before, err := env.svc.SharesBySecurityAsOf(t.Context(), sec.ID, types.NewDate(2000, time.January, 1))
		if err != nil {
			t.Fatalf("SharesBySecurityAsOf(before) error = %v", err)
		}
		if len(before) != 0 {
			t.Errorf("as-of 2000 = %v, want empty (nothing held yet)", before)
		}
	})

	t.Run("returns empty slice when no accounts hold the security", func(t *testing.T) {
		env := createFullTestService(t)
		sec := createSec(t, env.secRepo, "NONE")

		results, err := env.svc.SharesBySecurity(t.Context(), sec.ID)
		if err != nil {
			t.Fatalf("SharesBySecurity() error = %v", err)
		}
		if len(results) != 0 {
			t.Errorf("expected empty slice, got %d entries", len(results))
		}
	})
}

// totalShares sums the shares that each account holds in the security now, as
// SharesBySecurity gives them: the open lots of an account that tracks lots,
// and the stored position of one that does not.
func totalShares(svc *Service, securityID types.ID) (types.Quantity, error) {
	held, err := svc.SharesBySecurity(context.Background(), securityID)
	total := types.ZeroQuantity
	for _, h := range held {
		total = total.Add(h.Shares)
	}
	return total, err
}
