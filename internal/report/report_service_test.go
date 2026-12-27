package report

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/types"
)

func createTestDB(t *testing.T) *db.DB {
	t.Helper()
	return dbtest.New(t)
}

func createTestReportService(t *testing.T) (*Service, *account.Repository, *transactionRepo) {
	t.Helper()
	database := createTestDB(t)
	accountRepo := account.NewRepository(database)
	txnRepo := &transactionRepo{db: database}
	svc := NewService(accountRepo, database)
	return svc, accountRepo, txnRepo
}

// transactionRepo is a minimal helper for creating transactions in tests.
// We import from the repository package indirectly to avoid circular deps.
type transactionRepo struct {
	db *db.DB
}

func (r *transactionRepo) createTransaction(t *testing.T, accountID types.ID, date types.Date, amount types.Money) {
	t.Helper()
	id := types.NewID()
	now := types.Now()
	query := `INSERT INTO transactions (id, account_id, date, amount, status, created_at, updated_at) VALUES (?, CAST(? AS UUID), ?, ?, 'uncleared', ?, ?)`
	_, err := r.db.Conn().ExecContext(t.Context(), query, id, accountID.String(), date.Time(), amount.String(), now.Time(), now.Time())
	if err != nil {
		t.Fatalf("Failed to create transaction: %v", err)
	}
}

func (r *transactionRepo) createTransactionWithCategory(t *testing.T, accountID types.ID, date types.Date, amount types.Money, categoryID types.ID) {
	t.Helper()
	id := types.NewID()
	now := types.Now()
	query := `INSERT INTO transactions (id, account_id, date, amount, category_id, status, created_at, updated_at) VALUES (?, CAST(? AS UUID), ?, ?, CAST(? AS UUID), 'uncleared', ?, ?)`
	_, err := r.db.Conn().ExecContext(t.Context(), query, id, accountID.String(), date.Time(), amount.String(), categoryID.String(), now.Time(), now.Time())
	if err != nil {
		t.Fatalf("Failed to create transaction: %v", err)
	}
}

type categoryRepo struct {
	db *db.DB
}

func (r *categoryRepo) createCategory(t *testing.T, name string, catType string) types.ID {
	t.Helper()
	id := types.NewID()
	now := types.Now()
	query := `INSERT INTO categories (id, name, type, system_category, created_at, updated_at) VALUES (?, ?, ?, false, ?, ?)`
	_, err := r.db.Conn().ExecContext(t.Context(), query, id, name, catType, now.Time(), now.Time())
	if err != nil {
		t.Fatalf("Failed to create category: %v", err)
	}
	return id
}

func (r *categoryRepo) createSystemCategory(t *testing.T, name string, catType string) types.ID {
	t.Helper()
	id := types.NewID()
	now := types.Now()
	query := `INSERT INTO categories (id, name, type, system_category, created_at, updated_at) VALUES (?, ?, ?, true, ?, ?)`
	_, err := r.db.Conn().ExecContext(t.Context(), query, id, name, catType, now.Time(), now.Time())
	if err != nil {
		t.Fatalf("Failed to create system category: %v", err)
	}
	return id
}

func TestNewService(t *testing.T) {
	t.Run("creates service with repositories", func(t *testing.T) {
		svc, _, _ := createTestReportService(t)
		if svc == nil {
			t.Error("NewService should not return nil")
		}
	})
}

func TestService_NetWorth_EmptyDatabase(t *testing.T) {
	t.Run("returns zero net worth with no accounts", func(t *testing.T) {
		svc, _, _ := createTestReportService(t)

		report, err := svc.NetWorthReport(t.Context())
		if err != nil {
			t.Fatalf("NetWorthReport() error = %v", err)
		}

		if len(report.Assets) != 0 {
			t.Errorf("Expected 0 assets, got %d", len(report.Assets))
		}
		if len(report.Liabilities) != 0 {
			t.Errorf("Expected 0 liabilities, got %d", len(report.Liabilities))
		}
		if !onlyTotal(t, report).Assets.IsZero() {
			t.Errorf("Expected zero total assets, got %s", onlyTotal(t, report).Assets.String())
		}
		if !onlyTotal(t, report).Liabilities.IsZero() {
			t.Errorf("Expected zero total liabilities, got %s", onlyTotal(t, report).Liabilities.String())
		}
		if !onlyTotal(t, report).NetWorth.IsZero() {
			t.Errorf("Expected zero net worth, got %s", onlyTotal(t, report).NetWorth.String())
		}
	})
}

func TestService_NetWorth_AssetAccounts(t *testing.T) {
	t.Run("calculates net worth from asset accounts with opening balances", func(t *testing.T) {
		svc, accountRepo, _ := createTestReportService(t)

		// Create checking account with opening balance
		checkingBalance, _ := types.NewMoney("1000.00")
		checking := account.NewAccount("Checking", account.TypeChecking, "USD", checkingBalance, types.Today())
		if err := accountRepo.Create(t.Context(), checking); err != nil {
			t.Fatalf("Failed to create checking account: %v", err)
		}

		// Create savings account with opening balance
		savingsBalance, _ := types.NewMoney("5000.00")
		savings := account.NewAccount("Savings", account.TypeSavings, "USD", savingsBalance, types.Today())
		if err := accountRepo.Create(t.Context(), savings); err != nil {
			t.Fatalf("Failed to create savings account: %v", err)
		}

		report, err := svc.NetWorthReport(t.Context())
		if err != nil {
			t.Fatalf("NetWorthReport() error = %v", err)
		}

		if len(report.Assets) != 2 {
			t.Errorf("Expected 2 assets, got %d", len(report.Assets))
		}

		expectedTotal, _ := types.NewMoney("6000.00")
		if !onlyTotal(t, report).Assets.Equal(expectedTotal) {
			t.Errorf("Expected total assets %s, got %s", expectedTotal.String(), onlyTotal(t, report).Assets.String())
		}
		if !onlyTotal(t, report).NetWorth.Equal(expectedTotal) {
			t.Errorf("Expected net worth %s, got %s", expectedTotal.String(), onlyTotal(t, report).NetWorth.String())
		}
	})

	t.Run("includes all asset account types", func(t *testing.T) {
		svc, accountRepo, _ := createTestReportService(t)

		balance, _ := types.NewMoney("1000.00")

		// Create one of each asset type
		checking := account.NewAccount("Checking", account.TypeChecking, "USD", balance, types.Today())
		savings := account.NewAccount("Savings", account.TypeSavings, "USD", balance, types.Today())
		investment := account.NewAccount("Investment", account.TypeInvestment, "USD", balance, types.Today())
		cash := account.NewAccount("Cash", account.TypeCash, "USD", balance, types.Today())
		asset := account.NewAccount("House", account.TypeAsset, "USD", balance, types.Today())

		for _, acct := range []*account.Account{checking, savings, investment, cash, asset} {
			if err := accountRepo.Create(t.Context(), acct); err != nil {
				t.Fatalf("Failed to create account %s: %v", acct.Name, err)
			}
		}
		// A brokerage is valued by the valuer, never by its register balance.
		svc = NewService(accountRepo, svc.db, WithInvestmentValuer(&figureValuer{
			results: map[types.ID]ValuationResult{investment.ID: {TotalValue: balance, CashBalance: balance}},
		}))

		report, err := svc.NetWorthReport(t.Context())
		if err != nil {
			t.Fatalf("NetWorthReport() error = %v", err)
		}

		if len(report.Assets) != 5 {
			t.Errorf("Expected 5 assets, got %d", len(report.Assets))
		}

		expectedTotal, _ := types.NewMoney("5000.00")
		if !onlyTotal(t, report).Assets.Equal(expectedTotal) {
			t.Errorf("Expected total assets %s, got %s", expectedTotal.String(), onlyTotal(t, report).Assets.String())
		}
	})
}

func TestService_NetWorth_LiabilityAccounts(t *testing.T) {
	t.Run("calculates liabilities from credit card and loan accounts", func(t *testing.T) {
		svc, accountRepo, _ := createTestReportService(t)

		// Create credit card with balance (negative = owed)
		ccBalance, _ := types.NewMoney("-500.00")
		creditCard := account.NewAccount("Visa", account.TypeCreditCard, "USD", ccBalance, types.Today())
		if err := accountRepo.Create(t.Context(), creditCard); err != nil {
			t.Fatalf("Failed to create credit card: %v", err)
		}

		// Create loan with balance (negative = owed)
		loanBalance, _ := types.NewMoney("-10000.00")
		loan := account.NewAccount("Car Loan", account.TypeLoan, "USD", loanBalance, types.Today())
		if err := accountRepo.Create(t.Context(), loan); err != nil {
			t.Fatalf("Failed to create loan: %v", err)
		}

		report, err := svc.NetWorthReport(t.Context())
		if err != nil {
			t.Fatalf("NetWorthReport() error = %v", err)
		}

		if len(report.Liabilities) != 2 {
			t.Errorf("Expected 2 liabilities, got %d", len(report.Liabilities))
		}

		// Totals stay signed (liabilities ≤ 0); display layers negate.
		expectedLiabilities, _ := types.NewMoney("-10500.00")
		if !onlyTotal(t, report).Liabilities.Equal(expectedLiabilities) {
			t.Errorf("Expected total liabilities %s, got %s", expectedLiabilities.String(), onlyTotal(t, report).Liabilities.String())
		}

		// Net worth should be negative when only liabilities exist
		expectedNetWorth, _ := types.NewMoney("-10500.00")
		if !onlyTotal(t, report).NetWorth.Equal(expectedNetWorth) {
			t.Errorf("Expected net worth %s, got %s", expectedNetWorth.String(), onlyTotal(t, report).NetWorth.String())
		}
	})

	t.Run("mixed-sign liabilities: credit-balance card offsets debt", func(t *testing.T) {
		svc, accountRepo, _ := createTestReportService(t)

		// Loan owed (negative)
		loanBalance, _ := types.NewMoney("-10000.00")
		loan := account.NewAccount("Car Loan", account.TypeLoan, "USD", loanBalance, types.Today())
		if err := accountRepo.Create(t.Context(), loan); err != nil {
			t.Fatalf("Failed to create loan: %v", err)
		}

		// Overpaid credit card carrying a credit (positive balance)
		ccBalance, _ := types.NewMoney("50.00")
		creditCard := account.NewAccount("Visa", account.TypeCreditCard, "USD", ccBalance, types.Today())
		if err := accountRepo.Create(t.Context(), creditCard); err != nil {
			t.Fatalf("Failed to create credit card: %v", err)
		}

		report, err := svc.NetWorthReport(t.Context())
		if err != nil {
			t.Fatalf("NetWorthReport() error = %v", err)
		}

		// The credit offsets the debt: -10000 + 50 = -9950
		expectedLiabilities, _ := types.NewMoney("-9950.00")
		if !onlyTotal(t, report).Liabilities.Equal(expectedLiabilities) {
			t.Errorf("Expected total liabilities %s, got %s", expectedLiabilities.String(), onlyTotal(t, report).Liabilities.String())
		}

		expectedNetWorth, _ := types.NewMoney("-9950.00")
		if !onlyTotal(t, report).NetWorth.Equal(expectedNetWorth) {
			t.Errorf("Expected net worth %s, got %s", expectedNetWorth.String(), onlyTotal(t, report).NetWorth.String())
		}
	})
}

func TestService_NetWorth_MixedAccounts(t *testing.T) {
	t.Run("calculates net worth with assets and liabilities", func(t *testing.T) {
		svc, accountRepo, _ := createTestReportService(t)

		// Assets
		checkingBalance, _ := types.NewMoney("5000.00")
		checking := account.NewAccount("Checking", account.TypeChecking, "USD", checkingBalance, types.Today())
		if err := accountRepo.Create(t.Context(), checking); err != nil {
			t.Fatalf("Failed to create checking: %v", err)
		}

		savingsBalance, _ := types.NewMoney("10000.00")
		savings := account.NewAccount("Savings", account.TypeSavings, "USD", savingsBalance, types.Today())
		if err := accountRepo.Create(t.Context(), savings); err != nil {
			t.Fatalf("Failed to create savings: %v", err)
		}

		// Liabilities (negative = owed)
		ccBalance, _ := types.NewMoney("-2000.00")
		creditCard := account.NewAccount("Visa", account.TypeCreditCard, "USD", ccBalance, types.Today())
		if err := accountRepo.Create(t.Context(), creditCard); err != nil {
			t.Fatalf("Failed to create credit card: %v", err)
		}

		report, err := svc.NetWorthReport(t.Context())
		if err != nil {
			t.Fatalf("NetWorthReport() error = %v", err)
		}

		// Total assets: 5000 + 10000 = 15000
		expectedAssets, _ := types.NewMoney("15000.00")
		if !onlyTotal(t, report).Assets.Equal(expectedAssets) {
			t.Errorf("Expected total assets %s, got %s", expectedAssets.String(), onlyTotal(t, report).Assets.String())
		}

		// Total liabilities: -2000 (signed)
		expectedLiabilities, _ := types.NewMoney("-2000.00")
		if !onlyTotal(t, report).Liabilities.Equal(expectedLiabilities) {
			t.Errorf("Expected total liabilities %s, got %s", expectedLiabilities.String(), onlyTotal(t, report).Liabilities.String())
		}

		// Net worth: 15000 + (-2000) = 13000
		expectedNetWorth, _ := types.NewMoney("13000.00")
		if !onlyTotal(t, report).NetWorth.Equal(expectedNetWorth) {
			t.Errorf("Expected net worth %s, got %s", expectedNetWorth.String(), onlyTotal(t, report).NetWorth.String())
		}
	})

	t.Run("credit card purchases lower net worth", func(t *testing.T) {
		svc, accountRepo, txnRepo := createTestReportService(t)

		checkingBalance, _ := types.NewMoney("5000.00")
		checking := account.NewAccount("Checking", account.TypeChecking, "USD", checkingBalance, types.Today())
		if err := accountRepo.Create(t.Context(), checking); err != nil {
			t.Fatalf("Failed to create checking: %v", err)
		}

		// Fresh credit card; purchases post as negative transactions.
		ccBalance, _ := types.NewMoney("0")
		creditCard := account.NewAccount("Visa", account.TypeCreditCard, "USD", ccBalance, types.Today())
		if err := accountRepo.Create(t.Context(), creditCard); err != nil {
			t.Fatalf("Failed to create credit card: %v", err)
		}

		purchase, _ := types.NewMoney("-500.00")
		txnRepo.createTransaction(t, creditCard.ID, types.Today(), purchase)

		report, err := svc.NetWorthReport(t.Context())
		if err != nil {
			t.Fatalf("NetWorthReport() error = %v", err)
		}

		// Regression: the old subtract path computed 5000 - (-500) = 5500,
		// overstating net worth. Correct: 5000 + (-500) = 4500.
		expectedNetWorth, _ := types.NewMoney("4500.00")
		if !onlyTotal(t, report).NetWorth.Equal(expectedNetWorth) {
			t.Errorf("Expected net worth %s, got %s", expectedNetWorth.String(), onlyTotal(t, report).NetWorth.String())
		}
	})
}

func TestService_NetWorth_WithTransactions(t *testing.T) {
	t.Run("includes transactions in balance calculation", func(t *testing.T) {
		svc, accountRepo, txnRepo := createTestReportService(t)

		// Create checking account with opening balance of 1000
		openingBalance, _ := types.NewMoney("1000.00")
		checking := account.NewAccount("Checking", account.TypeChecking, "USD", openingBalance, types.Today())
		if err := accountRepo.Create(t.Context(), checking); err != nil {
			t.Fatalf("Failed to create checking: %v", err)
		}

		// Add some transactions
		deposit, _ := types.NewMoney("500.00")
		txnRepo.createTransaction(t, checking.ID, types.Today(), deposit)

		withdrawal, _ := types.NewMoney("-200.00")
		txnRepo.createTransaction(t, checking.ID, types.Today(), withdrawal)

		report, err := svc.NetWorthReport(t.Context())
		if err != nil {
			t.Fatalf("NetWorthReport() error = %v", err)
		}

		// Balance: 1000 + 500 - 200 = 1300
		expectedBalance, _ := types.NewMoney("1300.00")
		if !onlyTotal(t, report).Assets.Equal(expectedBalance) {
			t.Errorf("Expected total assets %s, got %s", expectedBalance.String(), onlyTotal(t, report).Assets.String())
		}
	})
}

func TestService_NetWorthAsOf(t *testing.T) {
	t.Run("calculates net worth as of a specific date", func(t *testing.T) {
		svc, accountRepo, txnRepo := createTestReportService(t)

		// Create checking account with opening balance
		openingBalance, _ := types.NewMoney("1000.00")
		checking := account.NewAccount("Checking", account.TypeChecking, "USD", openingBalance, types.Today())
		if err := accountRepo.Create(t.Context(), checking); err != nil {
			t.Fatalf("Failed to create checking: %v", err)
		}

		// Add transaction in the past
		pastDate := types.Today().AddDays(-10)
		pastTxnAmount, _ := types.NewMoney("500.00")
		txnRepo.createTransaction(t, checking.ID, pastDate, pastTxnAmount)

		// Add transaction in the future
		futureDate := types.Today().AddDays(10)
		futureTxnAmount, _ := types.NewMoney("1000.00")
		txnRepo.createTransaction(t, checking.ID, futureDate, futureTxnAmount)

		// Net worth as of today should only include past transaction
		report, err := svc.NetWorthAsOf(t.Context(), types.Today())
		if err != nil {
			t.Fatalf("NetWorthAsOf() error = %v", err)
		}

		// Balance: 1000 + 500 = 1500 (future transaction not included)
		expectedBalance, _ := types.NewMoney("1500.00")
		if !onlyTotal(t, report).Assets.Equal(expectedBalance) {
			t.Errorf("Expected total assets %s, got %s", expectedBalance.String(), onlyTotal(t, report).Assets.String())
		}
	})

	t.Run("calculates net worth as of a past date", func(t *testing.T) {
		svc, accountRepo, txnRepo := createTestReportService(t)

		// Opened before the as-of date: an account opened later is not in
		// that date's net worth at all.
		openingBalance, _ := types.NewMoney("1000.00")
		checking := account.NewAccount("Checking", account.TypeChecking, "USD", openingBalance, types.Today().AddDays(-30))
		if err := accountRepo.Create(t.Context(), checking); err != nil {
			t.Fatalf("Failed to create checking: %v", err)
		}

		// Add transaction 5 days ago
		txnDate := types.Today().AddDays(-5)
		txnAmount, _ := types.NewMoney("500.00")
		txnRepo.createTransaction(t, checking.ID, txnDate, txnAmount)

		// Net worth as of 10 days ago should not include the transaction
		pastDate := types.Today().AddDays(-10)
		report, err := svc.NetWorthAsOf(t.Context(), pastDate)
		if err != nil {
			t.Fatalf("NetWorthAsOf() error = %v", err)
		}

		// Balance: 1000 (transaction not yet happened)
		expectedBalance, _ := types.NewMoney("1000.00")
		if !onlyTotal(t, report).Assets.Equal(expectedBalance) {
			t.Errorf("Expected total assets %s, got %s", expectedBalance.String(), onlyTotal(t, report).Assets.String())
		}
	})
}

func TestService_NetWorth_ClosedAccounts(t *testing.T) {
	t.Run("excludes closed accounts by default", func(t *testing.T) {
		svc, accountRepo, _ := createTestReportService(t)

		// Create active account
		activeBalance, _ := types.NewMoney("5000.00")
		active := account.NewAccount("Active Checking", account.TypeChecking, "USD", activeBalance, types.Today())
		if err := accountRepo.Create(t.Context(), active); err != nil {
			t.Fatalf("Failed to create active account: %v", err)
		}

		// Create closed account
		closedBalance := types.ZeroMoney
		closed := account.NewAccount("Closed Checking", account.TypeChecking, "USD", closedBalance, types.Today())
		closed.Close(types.Today())
		if err := accountRepo.Create(t.Context(), closed); err != nil {
			t.Fatalf("Failed to create closed account: %v", err)
		}

		report, err := svc.NetWorthReport(t.Context())
		if err != nil {
			t.Fatalf("NetWorthReport() error = %v", err)
		}

		if len(report.Assets) != 1 {
			t.Errorf("Expected 1 asset (closed account excluded), got %d", len(report.Assets))
		}
	})

	t.Run("includes closed accounts when requested", func(t *testing.T) {
		svc, accountRepo, _ := createTestReportService(t)

		// Create active account
		activeBalance, _ := types.NewMoney("5000.00")
		active := account.NewAccount("Active Checking", account.TypeChecking, "USD", activeBalance, types.Today())
		if err := accountRepo.Create(t.Context(), active); err != nil {
			t.Fatalf("Failed to create active account: %v", err)
		}

		// Create closed account with balance
		closedBalance, _ := types.NewMoney("1000.00")
		closed := account.NewAccount("Closed Checking", account.TypeChecking, "USD", closedBalance, types.Today())
		closed.Close(types.Today())
		if err := accountRepo.Create(t.Context(), closed); err != nil {
			t.Fatalf("Failed to create closed account: %v", err)
		}

		report, err := svc.NetWorthAsOfIncludingClosed(t.Context(), types.Today())
		if err != nil {
			t.Fatalf("NetWorthAsOfIncludingClosed() error = %v", err)
		}

		if len(report.Assets) != 2 {
			t.Errorf("Expected 2 assets (including closed), got %d", len(report.Assets))
		}

		expectedTotal, _ := types.NewMoney("6000.00")
		if !onlyTotal(t, report).Assets.Equal(expectedTotal) {
			t.Errorf("Expected total assets %s, got %s", expectedTotal.String(), onlyTotal(t, report).Assets.String())
		}
	})
}

func TestService_NetWorth_ReportContainsAsOfDate(t *testing.T) {
	t.Run("report includes the as-of date", func(t *testing.T) {
		svc, _, _ := createTestReportService(t)

		asOf := types.NewDate(2024, time.June, 15)
		report, err := svc.NetWorthAsOf(t.Context(), asOf)
		if err != nil {
			t.Fatalf("NetWorthAsOf() error = %v", err)
		}

		if !report.AsOfDate.Equal(asOf) {
			t.Errorf("Expected AsOfDate %v, got %v", asOf, report.AsOfDate)
		}
	})
}

func TestService_NetWorth_AccountBalanceDetails(t *testing.T) {
	t.Run("account balances include correct details", func(t *testing.T) {
		svc, accountRepo, _ := createTestReportService(t)

		balance, _ := types.NewMoney("5000.00")
		checking := account.NewAccount("My Checking", account.TypeChecking, "USD", balance, types.Today())
		if err := accountRepo.Create(t.Context(), checking); err != nil {
			t.Fatalf("Failed to create checking: %v", err)
		}

		report, err := svc.NetWorthReport(t.Context())
		if err != nil {
			t.Fatalf("NetWorthReport() error = %v", err)
		}

		if len(report.Assets) != 1 {
			t.Fatalf("Expected 1 asset, got %d", len(report.Assets))
		}

		asset := report.Assets[0]
		if asset.AccountID != checking.ID {
			t.Errorf("Expected account ID %s, got %s", checking.ID.String(), asset.AccountID.String())
		}
		if asset.Name != "My Checking" {
			t.Errorf("Expected name 'My Checking', got %q", asset.Name)
		}
		if asset.Type != string(account.TypeChecking) {
			t.Errorf("Expected type %s, got %s", account.TypeChecking, asset.Type)
		}
		if !asset.Balance.Equal(balance) {
			t.Errorf("Expected balance %s, got %s", balance.String(), asset.Balance.String())
		}
	})
}

// mockInvestmentValuer is a test double for InvestmentValuer.
type mockInvestmentValuer struct {
	valuations    map[string]types.Money // accountID string -> total value
	missingPrices map[string]bool        // accountID string -> has missing prices
	err           error
}

func (m *mockInvestmentValuer) GetAccountValuation(_ context.Context, accountID types.ID, _ types.Date) (*ValuationResult, error) {
	if m.err != nil {
		return nil, m.err
	}
	value := types.ZeroMoney
	if v, ok := m.valuations[accountID.String()]; ok {
		value = v
	}
	hasMissing := false
	if m.missingPrices != nil {
		hasMissing = m.missingPrices[accountID.String()]
	}
	return &ValuationResult{
		TotalValue:       value,
		HasMissingPrices: hasMissing,
	}, nil
}

func TestService_NetWorth_InvestmentAccountValuation(t *testing.T) {
	t.Run("uses investment valuer for investment account total value", func(t *testing.T) {
		database := createTestDB(t)
		accountRepo := account.NewRepository(database)

		// Create a checking account with $5000
		checkingBalance, _ := types.NewMoney("5000.00")
		checking := account.NewAccount("Checking", account.TypeChecking, "USD", checkingBalance, types.Today())
		if err := accountRepo.Create(t.Context(), checking); err != nil {
			t.Fatalf("Failed to create checking: %v", err)
		}

		// Create an investment account with $1000 opening balance (cash)
		investBalance, _ := types.NewMoney("1000.00")
		invest := account.NewAccount("Brokerage", account.TypeInvestment, "USD", investBalance, types.Today())
		if err := accountRepo.Create(t.Context(), invest); err != nil {
			t.Fatalf("Failed to create investment account: %v", err)
		}

		// Mock valuer returns $15000 for the investment account (cash + market value)
		investTotal, _ := types.NewMoney("15000.00")
		valuer := &mockInvestmentValuer{
			valuations: map[string]types.Money{
				invest.ID.String(): investTotal,
			},
		}

		svc := NewService(accountRepo, database, WithInvestmentValuer(valuer))

		report, err := svc.NetWorthReport(t.Context())
		if err != nil {
			t.Fatalf("NetWorthReport() error = %v", err)
		}

		// Total assets: checking $5000 + investment $15000 = $20000
		expectedAssets, _ := types.NewMoney("20000.00")
		if !onlyTotal(t, report).Assets.Equal(expectedAssets) {
			t.Errorf("Expected total assets %s, got %s", expectedAssets.String(), onlyTotal(t, report).Assets.String())
		}
		if !onlyTotal(t, report).NetWorth.Equal(expectedAssets) {
			t.Errorf("Expected net worth %s, got %s", expectedAssets.String(), onlyTotal(t, report).NetWorth.String())
		}

		// Verify the investment account balance shows valuation, not opening balance
		for _, a := range report.Assets {
			if a.AccountID == invest.ID {
				if !a.Balance.Equal(investTotal) {
					t.Errorf("Expected investment balance %s, got %s", investTotal.String(), a.Balance.String())
				}
			}
		}
	})

	t.Run("a valuer error marks the row, never the register balance", func(t *testing.T) {
		database := createTestDB(t)
		accountRepo := account.NewRepository(database)

		investBalance, _ := types.NewMoney("1000.00")
		invest := account.NewAccount("Brokerage", account.TypeInvestment, "USD", investBalance, types.Today())
		if err := accountRepo.Create(t.Context(), invest); err != nil {
			t.Fatalf("Failed to create investment account: %v", err)
		}

		svc := NewService(accountRepo, database, WithInvestmentValuer(&mockInvestmentValuer{err: fmt.Errorf("valuation failed")}))

		report, err := svc.NetWorthReport(t.Context())
		if err != nil {
			t.Fatalf("NetWorthReport() error = %v", err)
		}

		// The row is marked and shows no amount; the opening balance never
		// stands in for the value, and the currency has no total.
		if len(report.Assets) != 1 || report.Assets[0].Err == nil {
			t.Fatalf("assets = %+v, want one row with an error", report.Assets)
		}

		if !report.Assets[0].Balance.IsZero() || report.Assets[0].EstimatedValue {
			t.Errorf("failed row shows balance %s, estimated %v; want zero, false", report.Assets[0].Balance, report.Assets[0].EstimatedValue)
		}
		if total := onlyTotal(t, report); total.Available || total.AssetsAvailable {
			t.Errorf("USD total = %+v, want not available", total)
		}
	})

	t.Run("without a valuer the investment row is refused", func(t *testing.T) {
		database := createTestDB(t)
		accountRepo := account.NewRepository(database)

		investBalance, _ := types.NewMoney("1000.00")
		invest := account.NewAccount("Brokerage", account.TypeInvestment, "USD", investBalance, types.Today())
		if err := accountRepo.Create(t.Context(), invest); err != nil {
			t.Fatalf("Failed to create investment account: %v", err)
		}

		svc := NewService(accountRepo, database)

		report, err := svc.NetWorthReport(t.Context())
		if err != nil {
			t.Fatalf("NetWorthReport() error = %v", err)
		}

		// The row is marked and shows no amount; the opening balance never
		// stands in for the value, and the currency has no total.
		if len(report.Assets) != 1 || report.Assets[0].Err == nil {
			t.Fatalf("assets = %+v, want one row with an error", report.Assets)
		}
		if !errors.Is(report.Assets[0].Err, ErrNoInvestmentValuer) {
			t.Errorf("row error = %v, want ErrNoInvestmentValuer", report.Assets[0].Err)
		}
		if !report.Assets[0].Balance.IsZero() || report.Assets[0].EstimatedValue {
			t.Errorf("failed row shows balance %s, estimated %v; want zero, false", report.Assets[0].Balance, report.Assets[0].EstimatedValue)
		}
		if total := onlyTotal(t, report); total.Available || total.AssetsAvailable {
			t.Errorf("USD total = %+v, want not available", total)
		}
	})

	t.Run("investment valuation with liabilities computes correct net worth", func(t *testing.T) {
		database := createTestDB(t)
		accountRepo := account.NewRepository(database)

		// Investment account
		investBalance, _ := types.NewMoney("500.00")
		invest := account.NewAccount("Brokerage", account.TypeInvestment, "USD", investBalance, types.Today())
		if err := accountRepo.Create(t.Context(), invest); err != nil {
			t.Fatalf("Failed to create investment account: %v", err)
		}

		// Credit card liability (negative = owed)
		ccBalance, _ := types.NewMoney("-3000.00")
		cc := account.NewAccount("Visa", account.TypeCreditCard, "USD", ccBalance, types.Today())
		if err := accountRepo.Create(t.Context(), cc); err != nil {
			t.Fatalf("Failed to create credit card: %v", err)
		}

		// Mock valuer: investment worth $25000 (cash + holdings)
		investTotal, _ := types.NewMoney("25000.00")
		valuer := &mockInvestmentValuer{
			valuations: map[string]types.Money{
				invest.ID.String(): investTotal,
			},
		}

		svc := NewService(accountRepo, database, WithInvestmentValuer(valuer))

		report, err := svc.NetWorthReport(t.Context())
		if err != nil {
			t.Fatalf("NetWorthReport() error = %v", err)
		}

		expectedAssets, _ := types.NewMoney("25000.00")
		if !onlyTotal(t, report).Assets.Equal(expectedAssets) {
			t.Errorf("Expected total assets %s, got %s", expectedAssets.String(), onlyTotal(t, report).Assets.String())
		}

		expectedLiabilities, _ := types.NewMoney("-3000.00")
		if !onlyTotal(t, report).Liabilities.Equal(expectedLiabilities) {
			t.Errorf("Expected total liabilities %s, got %s", expectedLiabilities.String(), onlyTotal(t, report).Liabilities.String())
		}

		// Net worth: 25000 + (-3000) = 22000
		expectedNetWorth, _ := types.NewMoney("22000.00")
		if !onlyTotal(t, report).NetWorth.Equal(expectedNetWorth) {
			t.Errorf("Expected net worth %s, got %s", expectedNetWorth.String(), onlyTotal(t, report).NetWorth.String())
		}
	})

	t.Run("as-of date is passed to investment valuer", func(t *testing.T) {
		database := createTestDB(t)
		accountRepo := account.NewRepository(database)

		// Opened before the as-of date, so it is in that date's report.
		investBalance, _ := types.NewMoney("0.00")
		invest := account.NewAccount("Brokerage", account.TypeInvestment, "USD", investBalance, types.NewDate(2024, 1, 1))
		if err := accountRepo.Create(t.Context(), invest); err != nil {
			t.Fatalf("Failed to create investment account: %v", err)
		}

		investTotal, _ := types.NewMoney("10000.00")
		var capturedDate types.Date
		valuer := &dateCapturingValuer{
			value:        investTotal,
			capturedDate: &capturedDate,
		}

		svc := NewService(accountRepo, database, WithInvestmentValuer(valuer))

		asOf := types.NewDate(2024, time.June, 15)
		_, err := svc.NetWorthAsOf(t.Context(), asOf)
		if err != nil {
			t.Fatalf("NetWorthAsOf() error = %v", err)
		}

		expectedDate := types.NewDate(2024, 6, 15)
		if capturedDate != expectedDate {
			t.Errorf("Expected valuer to receive date %s, got %s", expectedDate.String(), capturedDate.String())
		}
	})
}

// dateCapturingValuer captures the date passed to GetAccountValuation.
type dateCapturingValuer struct {
	value        types.Money
	capturedDate *types.Date
}

func (v *dateCapturingValuer) GetAccountValuation(_ context.Context, _ types.ID, asOf types.Date) (*ValuationResult, error) {
	*v.capturedDate = asOf
	return &ValuationResult{TotalValue: v.value}, nil
}

func TestService_NetWorth_MissingPriceFallback(t *testing.T) {
	t.Run("flags account as estimated when holdings have missing prices", func(t *testing.T) {
		database := createTestDB(t)
		accountRepo := account.NewRepository(database)

		// Create an investment account
		investBalance, _ := types.NewMoney("500.00")
		invest := account.NewAccount("Brokerage", account.TypeInvestment, "USD", investBalance, types.Today())
		if err := accountRepo.Create(t.Context(), invest); err != nil {
			t.Fatalf("Failed to create investment account: %v", err)
		}

		// Mock valuer returns a value but flags missing prices (cost basis used)
		investTotal, _ := types.NewMoney("10000.00")
		valuer := &mockInvestmentValuer{
			valuations: map[string]types.Money{
				invest.ID.String(): investTotal,
			},
			missingPrices: map[string]bool{
				invest.ID.String(): true,
			},
		}

		svc := NewService(accountRepo, database, WithInvestmentValuer(valuer))

		report, err := svc.NetWorthReport(t.Context())
		if err != nil {
			t.Fatalf("NetWorthReport() error = %v", err)
		}

		// Find the investment account in assets
		var found bool
		for _, a := range report.Assets {
			if a.AccountID == invest.ID {
				found = true
				if !a.EstimatedValue {
					t.Error("Expected EstimatedValue=true for account with missing prices")
				}
				if !a.Balance.Equal(investTotal) {
					t.Errorf("Expected balance %s, got %s", investTotal.String(), a.Balance.String())
				}
			}
		}
		if !found {
			t.Error("Investment account not found in assets")
		}
	})

	t.Run("account not flagged as estimated when all holdings have prices", func(t *testing.T) {
		database := createTestDB(t)
		accountRepo := account.NewRepository(database)

		investBalance, _ := types.NewMoney("500.00")
		invest := account.NewAccount("Brokerage", account.TypeInvestment, "USD", investBalance, types.Today())
		if err := accountRepo.Create(t.Context(), invest); err != nil {
			t.Fatalf("Failed to create investment account: %v", err)
		}

		// Mock valuer returns a value with no missing prices
		investTotal, _ := types.NewMoney("15000.00")
		valuer := &mockInvestmentValuer{
			valuations: map[string]types.Money{
				invest.ID.String(): investTotal,
			},
			missingPrices: map[string]bool{
				invest.ID.String(): false,
			},
		}

		svc := NewService(accountRepo, database, WithInvestmentValuer(valuer))

		report, err := svc.NetWorthReport(t.Context())
		if err != nil {
			t.Fatalf("NetWorthReport() error = %v", err)
		}

		for _, a := range report.Assets {
			if a.AccountID == invest.ID {
				if a.EstimatedValue {
					t.Error("Expected EstimatedValue=false when all holdings have pricing")
				}
			}
		}
	})

	t.Run("non-investment accounts never flagged as estimated", func(t *testing.T) {
		database := createTestDB(t)
		accountRepo := account.NewRepository(database)

		checkingBalance, _ := types.NewMoney("5000.00")
		checking := account.NewAccount("Checking", account.TypeChecking, "USD", checkingBalance, types.Today())
		if err := accountRepo.Create(t.Context(), checking); err != nil {
			t.Fatalf("Failed to create checking: %v", err)
		}

		svc := NewService(accountRepo, database)

		report, err := svc.NetWorthReport(t.Context())
		if err != nil {
			t.Fatalf("NetWorthReport() error = %v", err)
		}

		for _, a := range report.Assets {
			if a.AccountID == checking.ID {
				if a.EstimatedValue {
					t.Error("Non-investment account should not have EstimatedValue=true")
				}
			}
		}
	})

	t.Run("valuer error marks the row with no estimated flag", func(t *testing.T) {
		database := createTestDB(t)
		accountRepo := account.NewRepository(database)

		investBalance, _ := types.NewMoney("1000.00")
		invest := account.NewAccount("Brokerage", account.TypeInvestment, "USD", investBalance, types.Today())
		if err := accountRepo.Create(t.Context(), invest); err != nil {
			t.Fatalf("Failed to create investment account: %v", err)
		}

		svc := NewService(accountRepo, database, WithInvestmentValuer(&mockInvestmentValuer{err: fmt.Errorf("valuation failed")}))

		report, err := svc.NetWorthReport(t.Context())
		if err != nil {
			t.Fatalf("NetWorthReport() error = %v", err)
		}

		// The row is marked and shows no amount; the opening balance never
		// stands in for the value, and the currency has no total.
		if len(report.Assets) != 1 || report.Assets[0].Err == nil {
			t.Fatalf("assets = %+v, want one row with an error", report.Assets)
		}

		if !report.Assets[0].Balance.IsZero() || report.Assets[0].EstimatedValue {
			t.Errorf("failed row shows balance %s, estimated %v; want zero, false", report.Assets[0].Balance, report.Assets[0].EstimatedValue)
		}
		if total := onlyTotal(t, report); total.Available || total.AssetsAvailable {
			t.Errorf("USD total = %+v, want not available", total)
		}
	})

	t.Run("mixed accounts with one estimated and one fully priced", func(t *testing.T) {
		database := createTestDB(t)
		accountRepo := account.NewRepository(database)

		// Investment account 1: has all prices
		inv1Balance, _ := types.NewMoney("0.00")
		inv1 := account.NewAccount("Brokerage A", account.TypeInvestment, "USD", inv1Balance, types.Today())
		if err := accountRepo.Create(t.Context(), inv1); err != nil {
			t.Fatalf("Failed to create investment account 1: %v", err)
		}

		// Investment account 2: has missing prices
		inv2Balance, _ := types.NewMoney("0.00")
		inv2 := account.NewAccount("Brokerage B", account.TypeInvestment, "USD", inv2Balance, types.Today())
		if err := accountRepo.Create(t.Context(), inv2); err != nil {
			t.Fatalf("Failed to create investment account 2: %v", err)
		}

		inv1Total, _ := types.NewMoney("20000.00")
		inv2Total, _ := types.NewMoney("5000.00")
		valuer := &mockInvestmentValuer{
			valuations: map[string]types.Money{
				inv1.ID.String(): inv1Total,
				inv2.ID.String(): inv2Total,
			},
			missingPrices: map[string]bool{
				inv1.ID.String(): false, // all priced
				inv2.ID.String(): true,  // missing prices
			},
		}

		svc := NewService(accountRepo, database, WithInvestmentValuer(valuer))

		report, err := svc.NetWorthReport(t.Context())
		if err != nil {
			t.Fatalf("NetWorthReport() error = %v", err)
		}

		for _, a := range report.Assets {
			if a.AccountID == inv1.ID {
				if a.EstimatedValue {
					t.Error("Brokerage A should not have EstimatedValue=true (all prices available)")
				}
			}
			if a.AccountID == inv2.ID {
				if !a.EstimatedValue {
					t.Error("Brokerage B should have EstimatedValue=true (missing prices)")
				}
			}
		}

		// Total assets still correct: 20000 + 5000 = 25000
		expectedAssets, _ := types.NewMoney("25000.00")
		if !onlyTotal(t, report).Assets.Equal(expectedAssets) {
			t.Errorf("Expected total assets %s, got %s", expectedAssets.String(), onlyTotal(t, report).Assets.String())
		}
	})
}

func TestService_SpendingByCategoryMonth_EmptyDatabase(t *testing.T) {
	t.Run("returns zero spending with no transactions", func(t *testing.T) {
		svc, _, _ := createTestReportService(t)

		report, err := svc.SpendingByCategoryMonth(t.Context(), 2024, 1, false)
		if err != nil {
			t.Fatalf("SpendingByCategoryMonth() error = %v", err)
		}

		if len(report.Sections) != 0 {
			t.Errorf("Expected no section, got %+v", report.Sections)
		}
		if report.Period != "January 2024" {
			t.Errorf("Expected period 'January 2024', got %q", report.Period)
		}
	})
}

func TestService_SpendingByCategoryMonth_DirectTransactions(t *testing.T) {
	t.Run("calculates spending from direct transactions", func(t *testing.T) {
		database := createTestDB(t)
		accountRepo := account.NewRepository(database)
		txnRepo := &transactionRepo{db: database}
		catRepo := &categoryRepo{db: database}
		svc := NewService(accountRepo, database)

		// Create account
		balance, _ := types.NewMoney("1000.00")
		checking := account.NewAccount("Checking", account.TypeChecking, "USD", balance, types.Today())
		if err := accountRepo.Create(t.Context(), checking); err != nil {
			t.Fatalf("Failed to create account: %v", err)
		}

		// Create expense category
		groceriesID := catRepo.createCategory(t, "Groceries", "expense")

		// Create expense transaction (negative amount)
		txnDate := types.NewDate(2024, 1, 15)
		amount, _ := types.NewMoney("-100.00")
		txnRepo.createTransactionWithCategory(t, checking.ID, txnDate, amount, groceriesID)

		report, err := svc.SpendingByCategoryMonth(t.Context(), 2024, 1, false)
		if err != nil {
			t.Fatalf("SpendingByCategoryMonth() error = %v", err)
		}

		if len(onlySpendingSection(t, report).Categories) != 1 {
			t.Fatalf("Expected 1 category, got %d", len(onlySpendingSection(t, report).Categories))
		}

		expectedSpending, _ := types.NewMoney("100.00")
		if !onlySpendingSection(t, report).Total.Equal(expectedSpending) {
			t.Errorf("Expected total spending %s, got %s", expectedSpending.String(), onlySpendingSection(t, report).Total.String())
		}

		cat := onlySpendingSection(t, report).Categories[0]
		if cat.Name != "Groceries" {
			t.Errorf("Expected category 'Groceries', got %q", cat.Name)
		}
		if !cat.Amount.Equal(expectedSpending) {
			t.Errorf("Expected amount %s, got %s", expectedSpending.String(), cat.Amount.String())
		}
		if cat.Percentage != 100.0 {
			t.Errorf("Expected 100%% percentage, got %.1f%%", cat.Percentage)
		}
	})
}

func TestService_SpendingByCategory_ExcludesValueAdjustment(t *testing.T) {
	database := createTestDB(t)
	accountRepo := account.NewRepository(database)
	txnRepo := &transactionRepo{db: database}
	catRepo := &categoryRepo{db: database}
	svc := NewService(accountRepo, database)

	// Asset account — where value-adjustment (revaluation) rows live.
	balance, _ := types.NewMoney("450000.00")
	house := account.NewAccount("123 Main St", account.TypeAsset, "USD", balance, types.Today())
	if err := accountRepo.Create(t.Context(), house); err != nil {
		t.Fatalf("Failed to create asset account: %v", err)
	}

	groceriesID := catRepo.createCategory(t, "Groceries", "expense")
	valueAdjID := catRepo.createSystemCategory(t, category.ValueAdjustmentCategoryName, "expense")

	txnDate := types.NewDate(2024, 1, 15)
	spend, _ := types.NewMoney("-100.00")
	txnRepo.createTransactionWithCategory(t, house.ID, txnDate, spend, groceriesID)
	// A large negative revaluation must NOT show up as spending.
	reval, _ := types.NewMoney("-5000.00")
	txnRepo.createTransactionWithCategory(t, house.ID, txnDate, reval, valueAdjID)

	report, err := svc.SpendingByCategoryMonth(t.Context(), 2024, 1, false)
	if err != nil {
		t.Fatalf("SpendingByCategoryMonth() error = %v", err)
	}

	for _, c := range onlySpendingSection(t, report).Categories {
		if c.Name == category.ValueAdjustmentCategoryName {
			t.Errorf("system Value Adjustment category should be excluded from spending; got categories %v", report.Sections)
		}
	}
	expected, _ := types.NewMoney("100.00")
	if !onlySpendingSection(t, report).Total.Equal(expected) {
		t.Errorf("total spending = %s, want %s (Value Adjustment must not count)", onlySpendingSection(t, report).Total.String(), expected.String())
	}
}

func TestService_SpendingByCategoryYear(t *testing.T) {
	t.Run("calculates spending for entire year", func(t *testing.T) {
		database := createTestDB(t)
		accountRepo := account.NewRepository(database)
		txnRepo := &transactionRepo{db: database}
		catRepo := &categoryRepo{db: database}
		svc := NewService(accountRepo, database)

		// Create account
		balance, _ := types.NewMoney("10000.00")
		checking := account.NewAccount("Checking", account.TypeChecking, "USD", balance, types.Today())
		if err := accountRepo.Create(t.Context(), checking); err != nil {
			t.Fatalf("Failed to create account: %v", err)
		}

		// Create expense category
		groceriesID := catRepo.createCategory(t, "Groceries", "expense")

		// Create transactions across the year
		months := []time.Month{1, 3, 6, 9, 12}
		for _, month := range months {
			txnDate := types.NewDate(2024, month, 15)
			amount, _ := types.NewMoney("-100.00")
			txnRepo.createTransactionWithCategory(t, checking.ID, txnDate, amount, groceriesID)
		}

		report, err := svc.SpendingByCategoryYear(t.Context(), 2024, false)
		if err != nil {
			t.Fatalf("SpendingByCategoryYear() error = %v", err)
		}

		if report.Period != "2024" {
			t.Errorf("Expected period '2024', got %q", report.Period)
		}

		expectedTotal, _ := types.NewMoney("500.00")
		if !onlySpendingSection(t, report).Total.Equal(expectedTotal) {
			t.Errorf("Expected total spending %s, got %s", expectedTotal.String(), onlySpendingSection(t, report).Total.String())
		}
	})
}

// createCategorizedTransfer inserts a two-leg transfer pair sharing a
// transfer_id, with the same category on both legs — the shape a legacy
// `transfer link` produced by joining two categorized imported rows (see
// specs/transfer-categories.md). The outflow leg (the negative amount) lives
// in fromAcct; the inflow leg (its negation) lives in toAcct.
func (r *transactionRepo) createCategorizedTransfer(t *testing.T, fromAcct, toAcct types.ID, date types.Date, outflow types.Money, categoryID types.ID) {
	t.Helper()
	transferID := types.NewID()
	now := types.Now()
	const q = `INSERT INTO transactions
		(id, account_id, date, amount, category_id, transfer_id, transfer_account_id, status, created_at, updated_at)
		VALUES (?, CAST(? AS UUID), ?, ?, CAST(? AS UUID), CAST(? AS UUID), CAST(? AS UUID), 'uncleared', ?, ?)`
	// Outflow leg (negative) in fromAcct, pointing at toAcct.
	if _, err := r.db.Conn().ExecContext(t.Context(), q, types.NewID().String(), fromAcct.String(), date.Time(), outflow.String(),
		categoryID.String(), transferID.String(), toAcct.String(), now.Time(), now.Time()); err != nil {
		t.Fatalf("failed to create transfer outflow leg: %v", err)
	}
	// Inflow leg (positive) in toAcct, pointing back at fromAcct.
	if _, err := r.db.Conn().ExecContext(t.Context(), q, types.NewID().String(), toAcct.String(), date.Time(), outflow.Neg().String(),
		categoryID.String(), transferID.String(), fromAcct.String(), now.Time(), now.Time()); err != nil {
		t.Fatalf("failed to create transfer inflow leg: %v", err)
	}
}

// createCategorizedTransferSplit inserts a split-parent transaction in fromAcct
// plus a single transaction_splits row that is BOTH categorized and a transfer
// to toAcct — the categorized-transfer split shape migration 029 enables (e.g.
// a loan payment's principal line labeled Loan:Principal). The parent carries
// no category, so only the split row can enter the report.
func (r *transactionRepo) createCategorizedTransferSplit(t *testing.T, fromAcct, toAcct types.ID, date types.Date, amount types.Money, categoryID types.ID) {
	t.Helper()
	now := types.Now()
	parentID := types.NewID()
	if _, err := r.db.Conn().ExecContext(t.Context(),
		`INSERT INTO transactions (id, account_id, date, amount, status, created_at, updated_at)
		 VALUES (?, CAST(? AS UUID), ?, ?, 'uncleared', ?, ?)`,
		parentID.String(), fromAcct.String(), date.Time(), amount.String(), now.Time(), now.Time(),
	); err != nil {
		t.Fatalf("failed to create split parent: %v", err)
	}
	if _, err := r.db.Conn().ExecContext(t.Context(),
		`INSERT INTO transaction_splits
		 (id, transaction_id, category_id, transfer_account_id, transfer_id, amount, created_at)
		 VALUES (?, CAST(? AS UUID), CAST(? AS UUID), CAST(? AS UUID), CAST(? AS UUID), ?, ?)`,
		types.NewID().String(), parentID.String(), categoryID.String(), toAcct.String(),
		types.NewID().String(), amount.String(), now.Time(),
	); err != nil {
		t.Fatalf("failed to create categorized transfer split: %v", err)
	}
}

// findCategory returns the top-level category with the given name, in any
// currency, or nil.
func findCategory(sp *Spending, name string) *CategorySpending {
	for _, sec := range sp.Sections {
		for i := range sec.Categories {
			if sec.Categories[i].Name == name {
				return &sec.Categories[i]
			}
		}
	}
	return nil
}

// onlySpendingSection returns the report's single currency section. These
// tests use one currency.
func onlySpendingSection(t *testing.T, sp *Spending) SpendingSection {
	t.Helper()
	if len(sp.Sections) != 1 {
		t.Fatalf("sections = %+v, want one currency", sp.Sections)
	}
	return sp.Sections[0]
}

// TestService_SpendingByCategory_TransferGuards pins the report's transfer
// behavior: a categorized transfer is excluded by default (fixing the latent
// `transfer link` spending leak) and folded in exactly once — outflow leg
// only — when includeTransfers is true. See specs/transfer-categories.md.
func TestService_SpendingByCategory_TransferGuards(t *testing.T) {
	// setup builds a service with a Checking/Savings pair, a normal $100
	// groceries expense, and a categorized $500 Checking→Savings transfer
	// tagged with a category of catType.
	setup := func(t *testing.T, catType string) (*Service, string) {
		t.Helper()
		database := createTestDB(t)
		accountRepo := account.NewRepository(database)
		txnRepo := &transactionRepo{db: database}
		catRepo := &categoryRepo{db: database}
		svc := NewService(accountRepo, database)

		bal, _ := types.NewMoney("5000.00")
		checking := account.NewAccount("Checking", account.TypeChecking, "USD", bal, types.Today())
		if err := accountRepo.Create(t.Context(), checking); err != nil {
			t.Fatalf("create checking: %v", err)
		}
		savings := account.NewAccount("Savings", account.TypeSavings, "USD", types.ZeroMoney, types.Today())
		if err := accountRepo.Create(t.Context(), savings); err != nil {
			t.Fatalf("create savings: %v", err)
		}

		groceriesID := catRepo.createCategory(t, "Groceries", "expense")
		cardPayName := "Card Payment"
		cardPayID := catRepo.createCategory(t, cardPayName, catType)

		txnDate := types.NewDate(2024, 1, 15)
		spend, _ := types.NewMoney("-100.00")
		txnRepo.createTransactionWithCategory(t, checking.ID, txnDate, spend, groceriesID)

		outflow, _ := types.NewMoney("-500.00")
		txnRepo.createCategorizedTransfer(t, checking.ID, savings.ID, txnDate, outflow, cardPayID)

		return svc, cardPayName
	}

	t.Run("excludes categorized transfers by default", func(t *testing.T) {
		svc, cardPayName := setup(t, "expense")

		report, err := svc.SpendingByCategoryMonth(t.Context(), 2024, 1, false)
		if err != nil {
			t.Fatalf("SpendingByCategoryMonth() error = %v", err)
		}

		if c := findCategory(report, cardPayName); c != nil {
			t.Errorf("categorized transfer must not count as spending by default; found %q = %s", cardPayName, c.Amount.String())
		}
		want, _ := types.NewMoney("100.00")
		if !onlySpendingSection(t, report).Total.Equal(want) {
			t.Errorf("total spending = %s, want %s (only the groceries expense)", onlySpendingSection(t, report).Total.String(), want.String())
		}
	})

	t.Run("includes categorized transfers once when requested", func(t *testing.T) {
		svc, cardPayName := setup(t, "expense")

		report, err := svc.SpendingByCategoryMonth(t.Context(), 2024, 1, true)
		if err != nil {
			t.Fatalf("SpendingByCategoryMonth() error = %v", err)
		}

		c := findCategory(report, cardPayName)
		if c == nil {
			t.Fatalf("categorized transfer should appear with --include-transfers; sections = %v", report.Sections)
		}
		// Only the outflow (negative) leg counts — never both legs of the pair.
		wantCard, _ := types.NewMoney("500.00")
		if !c.Amount.Equal(wantCard) {
			t.Errorf("%q = %s, want %s (outflow leg only, counted once)", cardPayName, c.Amount.String(), wantCard.String())
		}
		wantTotal, _ := types.NewMoney("600.00")
		if !onlySpendingSection(t, report).Total.Equal(wantTotal) {
			t.Errorf("total spending = %s, want %s (100 groceries + 500 transfer)", onlySpendingSection(t, report).Total.String(), wantTotal.String())
		}
	})

	t.Run("income-typed transfer category never appears even when included", func(t *testing.T) {
		svc, cardPayName := setup(t, "income")

		report, err := svc.SpendingByCategoryMonth(t.Context(), 2024, 1, true)
		if err != nil {
			t.Fatalf("SpendingByCategoryMonth() error = %v", err)
		}

		if c := findCategory(report, cardPayName); c != nil {
			t.Errorf("income-typed transfer category must never enter the spending report; found %q = %s", cardPayName, c.Amount.String())
		}
		want, _ := types.NewMoney("100.00")
		if !onlySpendingSection(t, report).Total.Equal(want) {
			t.Errorf("total spending = %s, want %s (only the groceries expense)", onlySpendingSection(t, report).Total.String(), want.String())
		}
	})
}

// TestService_SpendingByCategory_TransferGuards_SplitLine mirrors the
// whole-transaction transfer-guard test for a categorized transfer *split
// line* (a transaction_splits row with both category_id and transfer_account_id
// — the shape migration 029 enables). It is excluded from the spending report
// by default (the ts.transfer_account_id IS NULL guard) and folded in exactly
// once when includeTransfers is true. This is the splits-arm test deferred from
// Phase 1, which could not seed a both-set split row under the old XOR CHECK.
func TestService_SpendingByCategory_TransferGuards_SplitLine(t *testing.T) {
	setup := func(t *testing.T, catType string) (*Service, string) {
		t.Helper()
		database := createTestDB(t)
		accountRepo := account.NewRepository(database)
		txnRepo := &transactionRepo{db: database}
		catRepo := &categoryRepo{db: database}
		svc := NewService(accountRepo, database)

		bal, _ := types.NewMoney("5000.00")
		checking := account.NewAccount("Checking", account.TypeChecking, "USD", bal, types.Today())
		if err := accountRepo.Create(t.Context(), checking); err != nil {
			t.Fatalf("create checking: %v", err)
		}
		savings := account.NewAccount("Savings", account.TypeSavings, "USD", types.ZeroMoney, types.Today())
		if err := accountRepo.Create(t.Context(), savings); err != nil {
			t.Fatalf("create savings: %v", err)
		}

		groceriesID := catRepo.createCategory(t, "Groceries", "expense")
		principalName := "Loan Principal"
		principalID := catRepo.createCategory(t, principalName, catType)

		txnDate := types.NewDate(2024, 1, 15)
		spend, _ := types.NewMoney("-100.00")
		txnRepo.createTransactionWithCategory(t, checking.ID, txnDate, spend, groceriesID)

		outflow, _ := types.NewMoney("-500.00")
		txnRepo.createCategorizedTransferSplit(t, checking.ID, savings.ID, txnDate, outflow, principalID)

		return svc, principalName
	}

	t.Run("excludes categorized transfer split-lines by default", func(t *testing.T) {
		svc, principalName := setup(t, "expense")

		report, err := svc.SpendingByCategoryMonth(t.Context(), 2024, 1, false)
		if err != nil {
			t.Fatalf("SpendingByCategoryMonth() error = %v", err)
		}

		if c := findCategory(report, principalName); c != nil {
			t.Errorf("categorized transfer split-line must not count as spending by default; found %q = %s", principalName, c.Amount.String())
		}
		want, _ := types.NewMoney("100.00")
		if !onlySpendingSection(t, report).Total.Equal(want) {
			t.Errorf("total spending = %s, want %s (only the groceries expense)", onlySpendingSection(t, report).Total.String(), want.String())
		}
	})

	t.Run("includes categorized transfer split-lines once when requested", func(t *testing.T) {
		svc, principalName := setup(t, "expense")

		report, err := svc.SpendingByCategoryMonth(t.Context(), 2024, 1, true)
		if err != nil {
			t.Fatalf("SpendingByCategoryMonth() error = %v", err)
		}

		c := findCategory(report, principalName)
		if c == nil {
			t.Fatalf("categorized transfer split-line should appear with --include-transfers; sections = %v", report.Sections)
		}
		wantLine, _ := types.NewMoney("500.00")
		if !c.Amount.Equal(wantLine) {
			t.Errorf("%q = %s, want %s (split line, counted once)", principalName, c.Amount.String(), wantLine.String())
		}
		wantTotal, _ := types.NewMoney("600.00")
		if !onlySpendingSection(t, report).Total.Equal(wantTotal) {
			t.Errorf("total spending = %s, want %s (100 groceries + 500 transfer split)", onlySpendingSection(t, report).Total.String(), wantTotal.String())
		}
	})

	t.Run("income-typed transfer split category never appears even when included", func(t *testing.T) {
		svc, principalName := setup(t, "income")

		report, err := svc.SpendingByCategoryMonth(t.Context(), 2024, 1, true)
		if err != nil {
			t.Fatalf("SpendingByCategoryMonth() error = %v", err)
		}

		if c := findCategory(report, principalName); c != nil {
			t.Errorf("income-typed transfer split category must never enter the spending report; found %q = %s", principalName, c.Amount.String())
		}
		want, _ := types.NewMoney("100.00")
		if !onlySpendingSection(t, report).Total.Equal(want) {
			t.Errorf("total spending = %s, want %s (only the groceries expense)", onlySpendingSection(t, report).Total.String(), want.String())
		}
	})
}

func TestService_SpendingByCategoryDateRange(t *testing.T) {
	t.Run("calculates spending for custom date range", func(t *testing.T) {
		database := createTestDB(t)
		accountRepo := account.NewRepository(database)
		txnRepo := &transactionRepo{db: database}
		catRepo := &categoryRepo{db: database}
		svc := NewService(accountRepo, database)

		// Create account
		balance, _ := types.NewMoney("5000.00")
		checking := account.NewAccount("Checking", account.TypeChecking, "USD", balance, types.Today())
		if err := accountRepo.Create(t.Context(), checking); err != nil {
			t.Fatalf("Failed to create account: %v", err)
		}

		// Create expense category
		groceriesID := catRepo.createCategory(t, "Groceries", "expense")

		// Create transactions
		dates := []struct {
			month time.Month
			day   int
		}{
			{1, 15},
			{2, 15},
			{3, 15},
			{4, 15},
		}
		for _, d := range dates {
			txnDate := types.NewDate(2024, d.month, d.day)
			amount, _ := types.NewMoney("-100.00")
			txnRepo.createTransactionWithCategory(t, checking.ID, txnDate, amount, groceriesID)
		}

		// Query Feb 1 to Mar 31 (should include 2 transactions)
		startDate := types.NewDate(2024, time.February, 1)
		endDate := types.NewDate(2024, time.March, 31)

		report, err := svc.SpendingByCategoryDateRange(t.Context(), startDate, endDate, false)
		if err != nil {
			t.Fatalf("SpendingByCategoryDateRange() error = %v", err)
		}

		expectedTotal, _ := types.NewMoney("200.00")
		if !onlySpendingSection(t, report).Total.Equal(expectedTotal) {
			t.Errorf("Expected total spending %s, got %s", expectedTotal.String(), onlySpendingSection(t, report).Total.String())
		}

		expectedPeriod := "2024-02-01 to 2024-03-31"
		if report.Period != expectedPeriod {
			t.Errorf("Expected period %q, got %q", expectedPeriod, report.Period)
		}
	})
}

// onlyTotal returns the report's single currency total. These tests use one
// currency; a report with no accounts has no total, which reads as zero.
func onlyTotal(t *testing.T, nw *NetWorth) CurrencyTotal {
	t.Helper()
	switch len(nw.Totals) {
	case 0:
		return CurrencyTotal{Assets: types.ZeroMoney, Liabilities: types.ZeroMoney, NetWorth: types.ZeroMoney, Available: true}
	case 1:
		return nw.Totals[0]
	}
	t.Fatalf("totals = %+v, want one currency", nw.Totals)
	return CurrencyTotal{}
}
