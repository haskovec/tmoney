package investment

import (
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/types"
)

// HIGH-20: a trade with a negative total, price or commission is refused
// before anything is written. A sell or fee liquidation with a negative total
// took cash out of the account (a sell of 1 share for −$100 left the cash
// $100 lower), and a buy or reinvest failed late, in the position replay,
// with an internal message.
func TestTrades_RefuseNegativeAmounts(t *testing.T) {
	t.Parallel()
	d0 := types.NewDate(2024, time.January, 2)
	d1 := d0.AddDays(1)
	one := types.MustNewQuantity("1")
	type trade func(env *testServiceEnv, acctID, secID types.ID, held *Transaction) (*Transaction, error)
	cases := []struct {
		name    string
		run     trade
		wantErr string
	}{
		{"buy, negative total", func(env *testServiceEnv, a, s types.ID, _ *Transaction) (*Transaction, error) {
			return env.svc.Buy(t.Context(), a, s, d1, one, moneyPtr("-100"), nil, types.ZeroMoney, "")
		}, "total amount must not be negative"},
		{"buy, negative price", func(env *testServiceEnv, a, s types.ID, _ *Transaction) (*Transaction, error) {
			return env.svc.Buy(t.Context(), a, s, d1, one, nil, moneyPtr("-5"), types.ZeroMoney, "")
		}, "price per share must not be negative"},
		{"buy, negative commission", func(env *testServiceEnv, a, s types.ID, _ *Transaction) (*Transaction, error) {
			return env.svc.Buy(t.Context(), a, s, d1, one, moneyPtr("100"), nil, types.MustNewMoney("-5"), "")
		}, "commission must not be negative"},
		{"reinvest, negative total", func(env *testServiceEnv, a, s types.ID, _ *Transaction) (*Transaction, error) {
			return env.svc.ReinvestDividend(t.Context(), a, s, d1, one, moneyPtr("-100"), nil, "")
		}, "total amount must not be negative"},
		{"sell, negative total", func(env *testServiceEnv, a, s types.ID, _ *Transaction) (*Transaction, error) {
			return env.svc.Sell(t.Context(), a, s, d1, one, moneyPtr("-100"), nil, types.ZeroMoney, "", nil)
		}, "total amount must not be negative"},
		{"sell, negative price", func(env *testServiceEnv, a, s types.ID, _ *Transaction) (*Transaction, error) {
			return env.svc.Sell(t.Context(), a, s, d1, one, nil, moneyPtr("-5"), types.ZeroMoney, "", nil)
		}, "price per share must not be negative"},
		{"sell, commission above the gross proceeds", func(env *testServiceEnv, a, s types.ID, _ *Transaction) (*Transaction, error) {
			return env.svc.Sell(t.Context(), a, s, d1, one, moneyPtr("-10"), nil, types.MustNewMoney("20"), "", nil)
		}, "total amount must not be negative"},
		{"fee liquidation, negative total", func(env *testServiceEnv, a, s types.ID, _ *Transaction) (*Transaction, error) {
			return env.svc.FeeLiquidation(t.Context(), a, s, d1, one, moneyPtr("-100"), nil, types.ZeroMoney, "", nil)
		}, "total amount must not be negative"},
		{"edit of a buy to a negative total", func(env *testServiceEnv, a, s types.ID, held *Transaction) (*Transaction, error) {
			return env.editSvc.UpdateBuy(t.Context(), held.ID, a, s, d0, types.MustNewQuantity("10"), moneyPtr("-1000"), nil, types.ZeroMoney, "")
		}, "total amount must not be negative"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := createFullTestService(t)
			acct := createInvAccount(t, env.accountRepo, "Brokerage")
			sec := createSec(t, env.secRepo, "AAA")
			deposit(t, env, acct.ID, d0, "1000")
			held, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, d0, types.MustNewQuantity("10"), moneyPtr("1000"), nil, types.ZeroMoney, "")
			if err != nil {
				t.Fatalf("Buy() error = %v", err)
			}
			before, err := env.invRepo.ListByAccount(t.Context(), acct.ID, TransactionFilter{})
			if err != nil {
				t.Fatalf("ListByAccount() error = %v", err)
			}

			if _, err := tc.run(env, acct.ID, sec.ID, held); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want %q", err, tc.wantErr)
			}

			after, err := env.invRepo.ListByAccount(t.Context(), acct.ID, TransactionFilter{})
			if err != nil {
				t.Fatalf("ListByAccount() error = %v", err)
			}
			if len(after) != len(before) {
				t.Errorf("rows = %d after the refusal, want %d", len(after), len(before))
			}
			cash, err := env.svc.GetCashBalance(t.Context(), acct.ID)
			if err != nil {
				t.Fatalf("GetCashBalance() error = %v", err)
			}
			assertMoney(t, "cash", cash, "0")
			pos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), acct.ID, sec.ID)
			if err != nil {
				t.Fatalf("GetByAccountAndSecurity() error = %v", err)
			}
			if !pos.Shares.Equal(types.MustNewQuantity("10")) || !pos.CostBasis().Equal(types.MustNewMoney("1000")) {
				t.Errorf("position = %s shares at %s, want 10 shares at 1000", pos.Shares, pos.CostBasis())
			}
		})
	}
}

// A cash operation's refusal named a transfer: "transfer amount must be
// positive" for a deposit of −$5.
func TestCashOp_NonPositiveAmountMessage(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	acct := createInvAccount(t, env.accountRepo, "Brokerage")
	_, err := env.svc.Deposit(t.Context(), acct.ID, types.NewDate(2024, time.January, 2), types.MustNewMoney("-5"), "")
	if err == nil || err.Error() != "amount must be positive, got -5" {
		t.Fatalf("Deposit(-5) error = %v, want \"amount must be positive, got -5\"", err)
	}
}
