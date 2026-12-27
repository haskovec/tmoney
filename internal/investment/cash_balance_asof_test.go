package investment

import (
	"errors"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/types"
)

// TestCashBalanceAsOf checks the cash that a report as of a date adds to an
// investment account's holdings (HIGH-28). A row that moves only cash counts
// when it is dated on or before the date; a buy or a sell counts whatever its
// date, because the holdings that the report values are those of today. The
// register's cash (GetCashBalance) still counts every row.
func TestCashBalanceAsOf(t *testing.T) {
	env := createFullTestService(t)
	acct := account.NewAccount("Northwind Brokerage", account.TypeInvestment, "USD",
		types.MustNewMoney("1000.00"), types.Today().AddDays(-60))
	if err := env.accountRepo.Create(t.Context(), acct); err != nil {
		t.Fatal(err)
	}
	sec := createSec(t, env.secRepo, "IDXF")
	today := types.Today()

	buyTotal := types.MustNewMoney("50.00")
	if _, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, today.AddDays(-10), types.MustNewQuantity("5"), &buyTotal, nil, types.ZeroMoney, ""); err != nil {
		t.Fatalf("buy: %v", err)
	}
	if _, err := env.svc.Dividend(t.Context(), acct.ID, sec.ID, today.AddDays(-5), types.MustNewMoney("7.00"), ""); err != nil {
		t.Fatalf("dividend: %v", err)
	}
	sellTotal := types.MustNewMoney("20.00")
	if _, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, today, types.MustNewQuantity("2"), &sellTotal, nil, types.ZeroMoney, "", nil); err != nil {
		t.Fatalf("sell: %v", err)
	}
	// Posted ahead of their dates, as an auto-post with lead days does.
	if _, err := env.svc.Withdrawal(t.Context(), acct.ID, today.AddDays(2), types.MustNewMoney("50.00"), ""); err != nil {
		t.Fatalf("withdrawal: %v", err)
	}
	if _, err := env.svc.Deposit(t.Context(), acct.ID, today.AddDays(3), types.MustNewMoney("200.00"), ""); err != nil {
		t.Fatalf("deposit: %v", err)
	}

	for _, tc := range []struct {
		name string
		asOf types.Date
		want string
	}{
		{"before every row: the trades count, the dividend does not", today.AddDays(-20), "970.00"},
		{"the day of the buy", today.AddDays(-10), "970.00"},
		{"the day before the dividend", today.AddDays(-6), "970.00"},
		{"the day of the dividend", today.AddDays(-5), "977.00"},
		{"today: no row posted ahead counts", today, "977.00"},
		{"the day before the withdrawal", today.AddDays(1), "977.00"},
		{"the day of the withdrawal", today.AddDays(2), "927.00"},
		{"the day of the deposit", today.AddDays(3), "1127.00"},
		{"after every row", today.AddDays(30), "1127.00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := env.valSvc.CashBalanceAsOf(t.Context(), acct.ID, tc.asOf)
			if err != nil {
				t.Fatal(err)
			}
			if want := types.MustNewMoney(tc.want); !got.Equal(want) {
				t.Errorf("CashBalanceAsOf(%s) = %s, want %s", tc.asOf, got, want)
			}
		})
	}

	book, err := env.svc.GetCashBalance(t.Context(), acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := types.MustNewMoney("1127.00"); !book.Equal(want) {
		t.Errorf("GetCashBalance = %s, want %s: the register counts every row", book, want)
	}

	checking := createCheckAccount(t, env.accountRepo, "Contoso Checking")
	var notInv *account.NotInvestmentError
	if _, err := env.valSvc.CashBalanceAsOf(t.Context(), checking.ID, today); !errors.As(err, &notInv) {
		t.Errorf("CashBalanceAsOf of a checking account: err = %v, want *account.NotInvestmentError", err)
	}
}
