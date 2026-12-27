package investment

import (
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/alpacahq/alpacadecimal"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/types"
)

// CRIT-07: a sell's commission comes out of its proceeds. The cash credited is
// shares × price − commission, and the price per share is the execution price.
// A fee liquidation is a sell whose proceeds pay a fee: its total is the fee,
// shares × price − commission, and the fees paid are the fee plus the
// commission.

func moneyPtr(s string) *types.Money {
	m := types.MustNewMoney(s)
	return &m
}

func assertMoney(t *testing.T, what string, got types.Money, want string) {
	t.Helper()
	if got.Cmp(types.MustNewMoney(want)) != 0 {
		t.Errorf("%s = %s, want %s", what, got, want)
	}
}

// buyAt buys shares at the price pps with no commission.
func buyAt(t *testing.T, env *testServiceEnv, acctID, secID types.ID, date types.Date, shares, pps string) {
	t.Helper()
	if _, err := env.svc.Buy(t.Context(), acctID, secID, date, types.MustNewQuantity(shares),
		nil, moneyPtr(pps), types.ZeroMoney, ""); err != nil {
		t.Fatalf("Buy() error = %v", err)
	}
}

func TestSell_CommissionComesOutOfProceeds(t *testing.T) {
	t.Parallel()
	// Buy 10 @ $100 from a $10,000 deposit, then sell the 10 shares @ $150
	// with a $10 commission: the proceeds are 10 × 150 − 10 = $1,490.
	cases := []struct {
		name         string
		total, price *types.Money
	}{
		{"price given", nil, moneyPtr("150")},
		{"net proceeds given", moneyPtr("1490"), nil},
		{"both given", moneyPtr("1490"), moneyPtr("150")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := createFullTestService(t)
			acct := createInvAccount(t, env.accountRepo, "Brokerage")
			sec := createSec(t, env.secRepo, "AAPL")
			date := types.NewDate(2024, time.March, 15)
			if _, err := env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("10000"), ""); err != nil {
				t.Fatalf("Deposit() error = %v", err)
			}
			buyAt(t, env, acct.ID, sec.ID, date, "10", "100")

			txn, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, date, types.MustNewQuantity("10"),
				tc.total, tc.price, types.MustNewMoney("10"), "", nil)
			if err != nil {
				t.Fatalf("Sell() error = %v", err)
			}
			assertMoney(t, "sell total", txn.TotalAmount, "1490")
			assertMoney(t, "sell price per share", txn.PricePerShare.Money, "150")

			cash, err := env.svc.GetCashBalance(t.Context(), acct.ID)
			if err != nil {
				t.Fatalf("GetCashBalance() error = %v", err)
			}
			// 10000 − 1000 + 1490
			assertMoney(t, "cash", cash, "10490")
		})
	}
}

func TestSell_CommissionAboveGrossProceedsRefused(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	acct := createInvAccount(t, env.accountRepo, "Brokerage")
	sec := createSec(t, env.secRepo, "PENNY")
	date := types.NewDate(2024, time.March, 15)
	buyAt(t, env, acct.ID, sec.ID, date, "10", "1")

	// 10 × $0.50 = $5 gross, so a $10 commission leaves −$5: a debit, not
	// proceeds.
	if _, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, date, types.MustNewQuantity("10"),
		nil, moneyPtr("0.5"), types.MustNewMoney("10"), "", nil); err == nil {
		t.Fatal("Sell() with a commission above the gross proceeds succeeded, want an error")
	}

	// Net proceeds of $5 after a $10 commission is a gross of $15, so the
	// price is $1.50: a commission above the net proceeds is valid.
	txn, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, date, types.MustNewQuantity("10"),
		moneyPtr("5"), nil, types.MustNewMoney("10"), "", nil)
	if err != nil {
		t.Fatalf("Sell() with net proceeds below the commission error = %v", err)
	}
	assertMoney(t, "sell price per share", txn.PricePerShare.Money, "1.5")
	assertMoney(t, "sell total", txn.TotalAmount, "5")
}

func TestFeeLiquidation_CommissionComesOutOfFee(t *testing.T) {
	t.Parallel()
	// Buy 10 @ $100, then liquidate 1 share @ $120 with a $2 commission: the
	// fee is 1 × 120 − 2 = $118, and the fees paid are $118 + $2 = $120, the
	// value of the share. Valued at $120, the 9 shares left are worth $1,080,
	// so the total return is 1080 − 1000 = $80.
	cases := []struct {
		name         string
		total, price *types.Money
	}{
		{"price given", nil, moneyPtr("120")},
		{"fee given", moneyPtr("118"), nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := createFullTestService(t)
			acct := createInvAccount(t, env.accountRepo, "Acme 401k")
			sec := createSec(t, env.secRepo, "FXAIX")
			d1 := types.NewDate(2024, time.March, 15)
			d2 := types.NewDate(2024, time.April, 15)
			buyAt(t, env, acct.ID, sec.ID, d1, "10", "100")

			txn, err := env.svc.FeeLiquidation(t.Context(), acct.ID, sec.ID, d2, types.MustNewQuantity("1"),
				tc.total, tc.price, types.MustNewMoney("2"), "", nil)
			if err != nil {
				t.Fatalf("FeeLiquidation() error = %v", err)
			}
			assertMoney(t, "fee liquidation total", txn.TotalAmount, "118")
			assertMoney(t, "fee liquidation price per share", txn.PricePerShare.Money, "120")

			fees, err := env.valSvc.sumFeesForSecurity(acct.ID, sec.ID)
			if err != nil {
				t.Fatalf("sumFeesForSecurity() error = %v", err)
			}
			assertMoney(t, "security fees", fees, "120")
			fees, err = env.valSvc.sumFeesForAccount(acct.ID)
			if err != nil {
				t.Fatalf("sumFeesForAccount() error = %v", err)
			}
			assertMoney(t, "account fees", fees, "120")

			if err := env.priceRepo.Create(t.Context(), price.NewPrice(sec.ID, d2, types.MustNewMoney("120"), price.SourceManual)); err != nil {
				t.Fatalf("price Create() error = %v", err)
			}
			holdings, err := env.valSvc.GetHoldings(t.Context(), acct.ID, d2, ValuationOptions{})
			if err != nil {
				t.Fatalf("GetHoldings() error = %v", err)
			}
			if len(holdings) != 1 {
				t.Fatalf("got %d holdings, want 1", len(holdings))
			}
			assertMoney(t, "total return", holdings[0].TotalReturn, "80")
		})
	}
}

// TestSellCommission_TotalReturn_Property enters random ledgers of buys, sells
// and fee liquidations, all with random commissions, that end with no shares.
// For a closed position the total return is the cash that came back less the
// cash put in: the sum of the sell totals less the sum of the buy totals. A
// fee liquidation moves no cash, so it is not in the sum. Each sell must
// credit shares × price − commission. Both an account that tracks lots and
// one that does not are checked.
//
// A failure names its seed; run it again with
// -run 'TestSellCommission_TotalReturn_Property/lots=B/seed=N$'.
func TestSellCommission_TotalReturn_Property(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	cases := uint64(12)
	if testing.Short() {
		cases = 4
	}
	for _, trackLots := range []bool{false, true} {
		var acctID types.ID
		if trackLots {
			acctID = createLotTrackingAccount(t, env.accountRepo, "Property Lots").ID
		} else {
			acctID = createInvAccount(t, env.accountRepo, "Property Average").ID
		}
		for seed := range cases {
			t.Run(fmt.Sprintf("lots=%t/seed=%d", trackLots, seed), func(t *testing.T) {
				secID := createSec(t, env.secRepo, fmt.Sprintf("SC%t%03d", trackLots, seed)).ID
				rng := rand.New(rand.NewPCG(seed, 0x636f6d6d))
				runCommissionLedger(t, env, acctID, secID, trackLots, rng)
			})
		}
	}
}

// cents returns a random amount from lo to hi cents, as dollars.
func cents(rng *rand.Rand, lo, hi int64) alpacadecimal.Decimal {
	return alpacadecimal.New(lo+rng.Int64N(hi-lo+1), -2)
}

// randomCommission returns $0 half of the time, else a commission below
// limit.
func randomCommission(rng *rand.Rand, limit alpacadecimal.Decimal) types.Money {
	if rng.IntN(2) == 0 {
		return types.ZeroMoney
	}
	c := cents(rng, 1, 2000)
	if c.GreaterThanOrEqual(limit) {
		c = limit.Div(alpacadecimal.NewFromInt(2)).Round(2)
	}
	return types.NewMoneyFromDecimal(c)
}

func runCommissionLedger(t *testing.T, env *testServiceEnv, acctID, secID types.ID, trackLots bool, rng *rand.Rand) {
	t.Helper()
	cashBefore, err := env.svc.GetCashBalance(t.Context(), acctID)
	if err != nil {
		t.Fatalf("GetCashBalance() error = %v", err)
	}
	date := types.NewDate(2024, time.January, 2)
	next := func() types.Date {
		date = date.AddDays(1)
		return date
	}

	cashIn := alpacadecimal.Zero  // Σ buy totals
	cashOut := alpacadecimal.Zero // Σ sell totals
	held := alpacadecimal.Zero

	for range 1 + rng.IntN(3) {
		shares := cents(rng, 100, 5000)
		px := cents(rng, 100, 30000)
		comm := randomCommission(rng, shares.Mul(px))
		var total, pps *types.Money
		if rng.IntN(2) == 0 {
			total = moneyPtr(shares.Mul(px).Add(comm.Decimal()).String())
		} else {
			pps = moneyPtr(px.String())
		}
		txn, err := env.svc.Buy(t.Context(), acctID, secID, next(), types.MustNewQuantity(shares.String()), total, pps, comm, "")
		if err != nil {
			t.Fatalf("Buy(%s @ %s, commission %s) error = %v", shares, px, comm, err)
		}
		cashIn = cashIn.Add(txn.TotalAmount.Decimal().Abs())
		held = held.Add(shares)
	}

	for held.IsPositive() {
		shares := held
		if rng.IntN(3) > 0 {
			shares = cents(rng, 1, held.Mul(alpacadecimal.NewFromInt(100)).IntPart())
		}
		px := cents(rng, 100, 30000)
		gross := shares.Mul(px)
		comm := randomCommission(rng, gross)
		net := gross.Sub(comm.Decimal())
		var total, pps *types.Money
		if rng.IntN(2) == 0 {
			total = moneyPtr(net.String())
		} else {
			pps = moneyPtr(px.String())
		}
		qty := types.MustNewQuantity(shares.String())
		d := next()
		if rng.IntN(4) == 0 {
			txn, err := env.svc.FeeLiquidation(t.Context(), acctID, secID, d, qty, total, pps, comm, "", nil)
			if err != nil {
				t.Fatalf("FeeLiquidation(%s @ %s, commission %s) error = %v", shares, px, comm, err)
			}
			assertMoney(t, "fee liquidation total", txn.TotalAmount, net.String())
		} else {
			var allocs []SellLotAllocation
			if trackLots {
				open, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), acctID, secID, false)
				if err != nil {
					t.Fatalf("ListByAccountAndSecurity() error = %v", err)
				}
				if allocs, err = fifoLotAllocations(secID, open, qty); err != nil {
					t.Fatalf("fifoLotAllocations() error = %v", err)
				}
			}
			txn, err := env.svc.Sell(t.Context(), acctID, secID, d, qty, total, pps, comm, "", allocs)
			if err != nil {
				t.Fatalf("Sell(%s @ %s, commission %s) error = %v", shares, px, comm, err)
			}
			assertMoney(t, "sell total", txn.TotalAmount, net.String())
			cashOut = cashOut.Add(txn.TotalAmount.Decimal())
		}
		held = held.Sub(shares)
	}

	cashAfter, err := env.svc.GetCashBalance(t.Context(), acctID)
	if err != nil {
		t.Fatalf("GetCashBalance() error = %v", err)
	}
	wantCash := cashBefore.Decimal().Sub(cashIn).Add(cashOut)
	assertMoney(t, "cash", cashAfter, wantCash.String())

	holdings, err := env.valSvc.GetHoldings(t.Context(), acctID, date, ValuationOptions{IncludeClosed: true})
	if err != nil {
		t.Fatalf("GetHoldings() error = %v", err)
	}
	for _, h := range holdings {
		if h.SecurityID != secID {
			continue
		}
		if !h.IsClosed {
			t.Fatalf("holding has %s shares, want a closed position", h.Shares)
		}
		want := cashOut.Sub(cashIn)
		// The average cost is a quotient, so the replay's realized gain can
		// differ from the exact sum in the last decimal places.
		if diff := h.TotalReturn.Decimal().Sub(want).Abs(); diff.GreaterThan(alpacadecimal.New(1, -2)) {
			t.Errorf("total return = %s, want sell totals − buy totals = %s (realized %s, fees %s)",
				h.TotalReturn, want, h.RealizedGain, h.FeesPaid)
		}
		return
	}
	t.Fatal("no holding for the security")
}

// TestSell_StoredPriceRoundsHalfAway pins the rounding that migration 040
// copies: a price of exactly half a unit at the last place that the column
// keeps (types.PerSharePlaces) is stored rounded away from zero.
// (999999.9601 + 0.04) / 20000 = 50.000000005 is stored as 50.00000001.
func TestSell_StoredPriceRoundsHalfAway(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	acct := createInvAccount(t, env.accountRepo, "Brokerage")
	sec := createSec(t, env.secRepo, "ACME")
	date := types.NewDate(2024, time.May, 3)
	buyAt(t, env, acct.ID, sec.ID, date, "20000", "40")

	txn, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, date, types.MustNewQuantity("20000"),
		moneyPtr("999999.9601"), nil, types.MustNewMoney("0.04"), "", nil)
	if err != nil {
		t.Fatalf("Sell() error = %v", err)
	}
	stored, err := env.invRepo.GetByID(t.Context(), txn.ID)
	if err != nil {
		t.Fatalf("GetByID() error = %v", err)
	}
	assertMoney(t, "stored price per share", stored.PricePerShare.Money, "50.00000001")
}
