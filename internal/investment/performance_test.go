package investment

import (
	"math"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/types"
)

func addPrice(t *testing.T, env *testServiceEnv, secID types.ID, date types.Date, p string) {
	t.Helper()
	if err := env.priceRepo.Create(t.Context(), price.NewPrice(secID, date, types.MustNewMoney(p), price.SourceManual)); err != nil {
		t.Fatalf("Create price error = %v", err)
	}
}

func buy(t *testing.T, env *testServiceEnv, acctID, secID types.ID, date types.Date, shares, total string) {
	t.Helper()
	amt := types.MustNewMoney(total)
	if _, err := env.svc.Buy(t.Context(), acctID, secID, date, types.MustNewQuantity(shares), &amt, nil, types.ZeroMoney, ""); err != nil {
		t.Fatalf("Buy() error = %v", err)
	}
}

func deposit(t *testing.T, env *testServiceEnv, acctID types.ID, date types.Date, amount string) {
	t.Helper()
	if _, err := env.svc.Deposit(t.Context(), acctID, date, types.MustNewMoney(amount), ""); err != nil {
		t.Fatalf("Deposit() error = %v", err)
	}
}

// deleteAllPrices deletes every stored price of the security, so that the
// performance replay carries it at its running cost basis.
func deleteAllPrices(t *testing.T, env *testServiceEnv, secID types.ID) {
	t.Helper()
	hist, err := env.priceRepo.GetPriceHistory(t.Context(), secID, nil, nil)
	if err != nil {
		t.Fatalf("GetPriceHistory() error = %v", err)
	}
	for _, p := range hist {
		if err := env.priceRepo.Delete(t.Context(), p.ID); err != nil {
			t.Fatalf("Delete price error = %v", err)
		}
	}
}

func requirePct(t *testing.T, name string, got *float64, want, tol float64) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = nil, want %.4f", name, want)
	}
	if math.Abs(*got-want) > tol {
		t.Errorf("%s = %.4f, want %.4f (±%.4f)", name, *got, want, tol)
	}
}

// A single deposit invested at once and held one year: IRR, cumulative TWR
// and annualized TWR all equal the price change.
func TestPerformance_SingleDepositOneYear(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	acct := createInvAccount(t, env.accountRepo, "Brokerage")
	sec := createSec(t, env.secRepo, "FXAIX")
	start := types.NewDate(2024, time.January, 1)
	end := types.NewDate(2025, time.January, 1) // 366 days: leap year

	deposit(t, env, acct.ID, start, "10000")
	buy(t, env, acct.ID, sec.ID, start, "100", "10000")
	addPrice(t, env, sec.ID, end, "110")

	val, err := env.valSvc.GetAccountValuation(t.Context(), acct.ID, end, ValuationOptions{})
	if err != nil {
		t.Fatalf("GetAccountValuation() error = %v", err)
	}
	// 366 days on a 365.25 basis: (1.1)^(365.25/366) − 1 ≈ 9.98 %.
	requirePct(t, "IRR", val.MoneyWeightedReturnPct, 9.98, 0.05)
	requirePct(t, "TWR", val.TimeWeightedReturnPct, 10.0, 0.001)
	requirePct(t, "TWR annualized", val.TimeWeightedReturnAnnualizedPct, 9.98, 0.05)
}

// Buying shares with cash already in the account is not an external flow,
// so neither IRR nor TWR moves — the very case TotalReturnPct gets wrong.
func TestPerformance_BuyFromCashDoesNotChangeReturns(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	acct := createInvAccount(t, env.accountRepo, "401k")
	sec := createSec(t, env.secRepo, "FXAIX")
	start := types.NewDate(2024, time.January, 1)
	end := types.NewDate(2024, time.July, 1)

	deposit(t, env, acct.ID, start, "20000")
	buy(t, env, acct.ID, sec.ID, start, "100", "10000")
	addPrice(t, env, sec.ID, end, "120")

	before, err := env.valSvc.GetAccountValuation(t.Context(), acct.ID, end, ValuationOptions{})
	if err != nil {
		t.Fatalf("GetAccountValuation() error = %v", err)
	}
	// Put the idle cash to work at today's price.
	buy(t, env, acct.ID, sec.ID, end, "50", "6000")
	after, err := env.valSvc.GetAccountValuation(t.Context(), acct.ID, end, ValuationOptions{})
	if err != nil {
		t.Fatalf("GetAccountValuation() error = %v", err)
	}

	requirePct(t, "IRR before", before.MoneyWeightedReturnPct, *after.MoneyWeightedReturnPct, 1e-6)
	requirePct(t, "TWR before", before.TimeWeightedReturnPct, *after.TimeWeightedReturnPct, 1e-6)
	// Half a year: no annualized TWR yet.
	if after.TimeWeightedReturnAnnualizedPct != nil {
		t.Errorf("TWR annualized = %v, want nil for a ledger under one year", *after.TimeWeightedReturnAnnualizedPct)
	}
	// Sanity: the total-return percent DID change, which is why IRR/TWR exist.
	if *before.TotalReturnPct == *after.TotalReturnPct {
		t.Errorf("TotalReturnPct unchanged at %.4f; expected the buy to dilute it", *after.TotalReturnPct)
	}
}

// A second deposit right before a fall: TWR ignores the timing and shows the
// holdings' own (flat) round trip, IRR shows the investor's loss.
func TestPerformance_TimingSeparatesIRRFromTWR(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	acct := createInvAccount(t, env.accountRepo, "Brokerage")
	sec := createSec(t, env.secRepo, "VTI")
	d0 := types.NewDate(2024, time.January, 1)
	d1 := types.NewDate(2024, time.July, 1)
	d2 := types.NewDate(2024, time.December, 31)

	deposit(t, env, acct.ID, d0, "1000")
	buy(t, env, acct.ID, sec.ID, d0, "10", "1000") // $100/sh
	deposit(t, env, acct.ID, d1, "1000")
	buy(t, env, acct.ID, sec.ID, d1, "5", "1000") // $200/sh, auto-price on d1
	addPrice(t, env, sec.ID, d2, "100")

	val, err := env.valSvc.GetAccountValuation(t.Context(), acct.ID, d2, ValuationOptions{})
	if err != nil {
		t.Fatalf("GetAccountValuation() error = %v", err)
	}
	// Period 1: 1000 → 2000 (×2). Period 2: 3000 → 1500 (×0.5). Chain = 1.
	requirePct(t, "TWR", val.TimeWeightedReturnPct, 0, 0.001)
	if val.MoneyWeightedReturnPct == nil || *val.MoneyWeightedReturnPct >= 0 {
		t.Errorf("IRR = %v, want negative (paid 2000, hold 1500)", val.MoneyWeightedReturnPct)
	}
}

// A withdrawal is a positive flow to the investor and lowers the value the
// next sub-period starts from, without counting as a loss.
func TestPerformance_WithdrawalIsNotALoss(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	acct := createInvAccount(t, env.accountRepo, "Brokerage")
	sec := createSec(t, env.secRepo, "VTI")
	d0 := types.NewDate(2024, time.January, 1)
	d1 := types.NewDate(2024, time.July, 1)
	d2 := types.NewDate(2025, time.January, 1)

	deposit(t, env, acct.ID, d0, "10000")
	buy(t, env, acct.ID, sec.ID, d0, "50", "5000")
	if _, err := env.svc.Withdrawal(t.Context(), acct.ID, d1, types.MustNewMoney("5000"), ""); err != nil {
		t.Fatalf("Withdrawal() error = %v", err)
	}
	addPrice(t, env, sec.ID, d2, "110")

	val, err := env.valSvc.GetAccountValuation(t.Context(), acct.ID, d2, ValuationOptions{})
	if err != nil {
		t.Fatalf("GetAccountValuation() error = %v", err)
	}
	// Value 10000 → 10000 at d1 (pre-flow) → 5500 at d2 from 5000: +10 %.
	requirePct(t, "TWR", val.TimeWeightedReturnPct, 10.0, 0.001)
	if val.MoneyWeightedReturnPct == nil || *val.MoneyWeightedReturnPct <= 0 {
		t.Errorf("IRR = %v, want positive", val.MoneyWeightedReturnPct)
	}
}

// No external flow at all (shares bought on margin from a zero cash balance)
// leaves both figures undefined rather than fabricated.
func TestPerformance_NoFlowsIsNil(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	acct := createInvAccount(t, env.accountRepo, "Brokerage")
	sec := createSec(t, env.secRepo, "VTI")
	d0 := types.NewDate(2024, time.January, 1)
	buy(t, env, acct.ID, sec.ID, d0, "10", "1000")
	addPrice(t, env, sec.ID, d0.AddMonths(6), "150")

	val, err := env.valSvc.GetAccountValuation(t.Context(), acct.ID, d0.AddMonths(6), ValuationOptions{})
	if err != nil {
		t.Fatalf("GetAccountValuation() error = %v", err)
	}
	if val.MoneyWeightedReturnPct != nil {
		t.Errorf("IRR = %v, want nil with no external flows", *val.MoneyWeightedReturnPct)
	}
	if val.TimeWeightedReturnPct != nil {
		t.Errorf("TWR = %v, want nil: opening value is zero (shares − cash)", *val.TimeWeightedReturnPct)
	}
}

func TestSolveXIRR(t *testing.T) {
	t.Parallel()
	d0 := types.NewDate(2024, time.January, 1)
	t.Run("ten percent over exactly a year basis", func(t *testing.T) {
		// 365.25 days is not a calendar date; use 365 days and expect
		// (1.1)^(365.25/365) − 1 ≈ 10.007 %.
		x, ok := solveXIRR([]cashFlow{{d0, -1000}, {d0.AddDays(365), 1100}})
		if !ok {
			t.Fatal("solveXIRR() ok = false")
		}
		if r := math.Exp(x) - 1; math.Abs(r-0.10007) > 1e-4 {
			t.Errorf("r = %.6f, want ≈ 0.10007", r)
		}
	})
	t.Run("loss", func(t *testing.T) {
		x, ok := solveXIRR([]cashFlow{{d0, -1000}, {d0.AddDays(365), 500}})
		if !ok || x >= 0 {
			t.Errorf("x, ok = %.4f, %v; want negative root", x, ok)
		}
	})
	t.Run("same-day flows undefined", func(t *testing.T) {
		if _, ok := solveXIRR([]cashFlow{{d0, -1000}, {d0, 1100}}); ok {
			t.Error("solveXIRR() ok = true for zero span")
		}
	})
	t.Run("no negative flow undefined", func(t *testing.T) {
		if _, ok := solveXIRR([]cashFlow{{d0, 1000}, {d0.AddDays(30), 1000}}); ok {
			t.Error("solveXIRR() ok = true with no negative flow")
		}
	})
	t.Run("exact root at the lower end of the bracket", func(t *testing.T) {
		// npv(−1) is exactly 0, and −1 is the first lo of the bracket.
		// The bisection left it and returned x ≈ 1 (+171.8 %).
		span := 365 / daysPerYear
		x, ok := solveXIRR([]cashFlow{{d0, -1000}, {d0.AddDays(365), 1000 * math.Exp(-span)}})
		if !ok || x != -1 {
			t.Errorf("x, ok = %v, %v; want -1, true", x, ok)
		}
	})
	t.Run("root past the bracket undefined", func(t *testing.T) {
		// The root is x ≈ 922 over a span of a year, so e^(x · span) is not
		// finite. The bracket passed ±700 and gave a root.
		if x, ok := solveXIRR([]cashFlow{{d0, -1e-200}, {d0.AddDays(365), 1e200}}); ok {
			t.Errorf("solveXIRR() = %v, true; want no root with |x · span| > 700", x)
		}
	})
}

func newCASvc(env *testServiceEnv) *CorporateActionService {
	return NewCorporateActionService(env.caRepo, env.lotRepo, env.transactionLotRepo, env.positionRepo, env.priceRepo, env.invRepo, env.secRepo, env.accountRepo, env.db)
}

// Split processing rewrites the stored pre-split prices into post-split
// units. A checkpoint before the split must still value pre-split shares at
// the pre-split price, or the chain starts from half the true value.
func TestPerformance_SplitDoesNotDistortTWR(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		num   int
		den   int
		final string // post-split price worth $120 pre-split per share
	}{
		{"2:1 forward", 2, 1, "60"},
		{"1:2 reverse", 1, 2, "240"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := createFullTestService(t)
			acct := createInvAccount(t, env.accountRepo, "Brokerage")
			sec := createSec(t, env.secRepo, "NVDA")
			d0 := types.NewDate(2024, time.January, 1)
			dSplit := types.NewDate(2024, time.June, 1)
			d2 := types.NewDate(2024, time.December, 1)

			deposit(t, env, acct.ID, d0, "1000")
			buy(t, env, acct.ID, sec.ID, d0, "10", "1000") // auto-price $100 on d0
			// A flow on the split day exercises the on-date rule too.
			deposit(t, env, acct.ID, dSplit, "500")
			if _, err := newCASvc(env).Split(t.Context(), sec.ID, dSplit, SplitParams{Numerator: tc.num, Denominator: tc.den}); err != nil {
				t.Fatalf("Split() error = %v", err)
			}
			addPrice(t, env, sec.ID, d2, tc.final)

			val, err := env.valSvc.GetAccountValuation(t.Context(), acct.ID, d2, ValuationOptions{})
			if err != nil {
				t.Fatalf("GetAccountValuation() error = %v", err)
			}
			// 1000 → 1000 (flat to the split day) → 1200 + 500 cash from
			// 1500: shares gained 20 %, cash none: (1700/1500) − 1 = 13.33 %.
			requirePct(t, "TWR", val.TimeWeightedReturnPct, 13.3333, 0.01)
		})
	}
}

// Merger cash consideration is posted as a deposit but is proceeds of the
// holding: it must count as return, not as a contribution.
func TestPerformance_MergerCashIsReturnNotContribution(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	acct := createInvAccount(t, env.accountRepo, "Brokerage")
	src := createSec(t, env.secRepo, "OLD")
	dst := createSec(t, env.secRepo, "NEW")
	d0 := types.NewDate(2024, time.January, 1)
	d1 := types.NewDate(2024, time.June, 1)
	d2 := types.NewDate(2024, time.December, 1)

	deposit(t, env, acct.ID, d0, "1000")
	buy(t, env, acct.ID, src.ID, d0, "10", "1000")
	// 1 NEW per OLD at the same cost, plus $20/share cash.
	if _, err := newCASvc(env).Merger(t.Context(), src.ID, dst.ID, d1, MergerParams{ExchangeRatio: paramDec("1"), CashPerShare: paramDec("20")}); err != nil {
		t.Fatalf("Merger() error = %v", err)
	}
	addPrice(t, env, dst.ID, d2, "120")

	val, err := env.valSvc.GetAccountValuation(t.Context(), acct.ID, d2, ValuationOptions{})
	if err != nil {
		t.Fatalf("GetAccountValuation() error = %v", err)
	}
	// 1000 in; 10 NEW × 120 + 200 cash = 1400 out: +40 % with no flow at d1.
	requirePct(t, "TWR", val.TimeWeightedReturnPct, 40.0, 0.01)
	requirePct(t, "IRR", val.MoneyWeightedReturnPct, 40.0, 0.01)
	if !val.TotalValue.Equal(types.MustNewMoney("1400")) {
		t.Errorf("TotalValue = %s, want 1400", val.TotalValue)
	}
}

// After a spin-off the parent keeps only its allocated share of cost. With
// no parent price on file the cost-basis fallback must reflect that cut, or
// the spun-off slice is counted twice (parent at full cost + child).
func TestPerformance_SpinOffParentBasisCutMatchesLiveValue(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	acct := createInvAccount(t, env.accountRepo, "Brokerage")
	parent := createSec(t, env.secRepo, "PARENT")
	child := createSec(t, env.secRepo, "CHILD")
	d0 := types.NewDate(2024, time.January, 1)
	dSpin := types.NewDate(2024, time.June, 1)
	d2 := types.NewDate(2024, time.December, 1)

	deposit(t, env, acct.ID, d0, "1000")
	buy(t, env, acct.ID, parent.ID, d0, "10", "1000")
	// Delete the buy's auto price so the parent is carried at cost.
	deleteAllPrices(t, env, parent.ID)
	// 0.5 CHILD per PARENT (5 whole shares, no fraction), parent keeps 80 %.
	if _, err := newCASvc(env).SpinOff(t.Context(), parent.ID, child.ID, dSpin, SpinOffParams{ShareRatio: 0.5, ParentAllocationPct: 80}, types.MustNewMoney("40")); err != nil {
		t.Fatalf("SpinOff() error = %v", err)
	}

	val, err := env.valSvc.GetAccountValuation(t.Context(), acct.ID, d2, ValuationOptions{})
	if err != nil {
		t.Fatalf("GetAccountValuation() error = %v", err)
	}
	// Parent at 800 cost + 5 CHILD × $40 = 1000: the live book. The chain
	// from a single 1000 deposit must land on that same value.
	wantTWR := (val.TotalValue.Float64()/1000 - 1) * 100
	requirePct(t, "TWR", val.TimeWeightedReturnPct, wantTWR, 0.01)
	if !val.TotalValue.Equal(types.MustNewMoney("1000")) {
		t.Errorf("TotalValue = %s, want 1000 (800 parent cost + 200 child)", val.TotalValue)
	}
}

// The spin-off cuts the cost of the parent shares held on its date, not of
// the shares bought after it. With no parent price on file the parent is
// carried at cost, and a buy after the spin-off that got the cut too showed
// as a loss: TWR −10 % and IRR −8.4 % for an account worth what was put in.
func TestPerformance_BuyAfterSpinOffKeepsItsCost(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	acct := createInvAccount(t, env.accountRepo, "Brokerage")
	parent := createSec(t, env.secRepo, "PARENT")
	child := createSec(t, env.secRepo, "CHILD")
	d0 := types.NewDate(2024, time.January, 1)
	dSpin := types.NewDate(2024, time.June, 1)
	dBuy := types.NewDate(2024, time.August, 1)
	d2 := types.NewDate(2024, time.December, 1)

	deposit(t, env, acct.ID, d0, "1000")
	buy(t, env, acct.ID, parent.ID, d0, "10", "1000")
	deleteAllPrices(t, env, parent.ID)
	if _, err := newCASvc(env).SpinOff(t.Context(), parent.ID, child.ID, dSpin, SpinOffParams{ShareRatio: 0.5, ParentAllocationPct: 80}, types.MustNewMoney("40")); err != nil {
		t.Fatalf("SpinOff() error = %v", err)
	}
	// The deposit makes dBuy a checkpoint: one step of the replay takes it
	// past both the spin-off and the buy.
	deposit(t, env, acct.ID, dBuy, "500")
	buy(t, env, acct.ID, parent.ID, dBuy, "10", "500")
	deleteAllPrices(t, env, parent.ID)

	val, err := env.valSvc.GetAccountValuation(t.Context(), acct.ID, d2, ValuationOptions{})
	if err != nil {
		t.Fatalf("GetAccountValuation() error = %v", err)
	}
	// Parent 10 × $80 + 10 × $50 = 1300 at cost, child 5 × $40 = 200: the
	// 1500 that was put in.
	if !val.TotalValue.Equal(types.MustNewMoney("1500")) {
		t.Errorf("TotalValue = %s, want 1500", val.TotalValue)
	}
	requirePct(t, "TWR", val.TimeWeightedReturnPct, 0, 0.001)
	requirePct(t, "IRR", val.MoneyWeightedReturnPct, 0, 0.001)
}

// An annual figure needs a year of what it measures: the IRR a year from its
// first flow, the TWR a year of sub-periods that start with money in the
// account. Both used the span from the first ledger row.
func TestPerformance_AnnualFiguresNeedAYear(t *testing.T) {
	t.Parallel()
	t.Run("first flow four days before asOf", func(t *testing.T) {
		// A buy with no deposit opens the ledger two years before the
		// first flow. The IRR of 4 days raised to a year was +Inf.
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "VTI")
		d0 := types.NewDate(2022, time.January, 1)
		dFlow := types.NewDate(2024, time.January, 1)
		buy(t, env, acct.ID, sec.ID, d0, "10", "1000")
		addPrice(t, env, sec.ID, dFlow, "5000")
		deposit(t, env, acct.ID, dFlow, "10")

		val, err := env.valSvc.GetAccountValuation(t.Context(), acct.ID, dFlow.AddDays(4), ValuationOptions{})
		if err != nil {
			t.Fatalf("GetAccountValuation() error = %v", err)
		}
		if val.MoneyWeightedReturnAnnualizedPct != nil {
			t.Errorf("IRR annualized = %v, want nil: the flows span 4 days", *val.MoneyWeightedReturnAnnualizedPct)
		}
		if val.TimeWeightedReturnAnnualizedPct != nil {
			t.Errorf("TWR annualized = %v, want nil: the chain spans 4 days", *val.TimeWeightedReturnAnnualizedPct)
		}
		if p := val.MoneyWeightedReturnPct; p == nil || math.IsInf(*p, 0) || math.IsNaN(*p) {
			t.Errorf("IRR = %v, want a finite holding-period figure", p)
		}
	})
	t.Run("money in and out on the first day", func(t *testing.T) {
		// The first day nets to no flow and no value; the money then works
		// for 6 months. An annual IRR of 21 % and an annual TWR of 1.6 %
		// (10 % spread over 6 years) were shown.
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "VTI")
		d0 := types.NewDate(2020, time.January, 1)
		d1 := types.NewDate(2025, time.June, 1)
		d2 := types.NewDate(2025, time.December, 1)
		deposit(t, env, acct.ID, d0, "100")
		if _, err := env.svc.Withdrawal(t.Context(), acct.ID, d0, types.MustNewMoney("100"), ""); err != nil {
			t.Fatalf("Withdrawal() error = %v", err)
		}
		deposit(t, env, acct.ID, d1, "1000")
		buy(t, env, acct.ID, sec.ID, d1, "10", "1000")
		addPrice(t, env, sec.ID, d2, "110")

		val, err := env.valSvc.GetAccountValuation(t.Context(), acct.ID, d2, ValuationOptions{})
		if err != nil {
			t.Fatalf("GetAccountValuation() error = %v", err)
		}
		requirePct(t, "IRR", val.MoneyWeightedReturnPct, 10.0, 0.001)
		requirePct(t, "TWR", val.TimeWeightedReturnPct, 10.0, 0.001)
		if val.MoneyWeightedReturnAnnualizedPct != nil {
			t.Errorf("IRR annualized = %v, want nil: the flows span 6 months", *val.MoneyWeightedReturnAnnualizedPct)
		}
		if val.TimeWeightedReturnAnnualizedPct != nil {
			t.Errorf("TWR annualized = %v, want nil: the chain spans 6 months", *val.TimeWeightedReturnAnnualizedPct)
		}
	})
	t.Run("an empty account between two invested half years", func(t *testing.T) {
		// Each half year gains 10 %, and the account is empty for the 4½
		// years between them. The TWR is annualized over the 365 days that
		// it measures, not over the 5½ years of the ledger.
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "VTI")
		a0 := types.NewDate(2020, time.January, 1)
		a1 := types.NewDate(2020, time.July, 1) // 182 days
		b0 := types.NewDate(2025, time.January, 1)
		b1 := types.NewDate(2025, time.July, 3) // 183 days
		deposit(t, env, acct.ID, a0, "1000")
		buy(t, env, acct.ID, sec.ID, a0, "10", "1000")
		proceeds := types.MustNewMoney("1100")
		if _, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, a1, types.MustNewQuantity("10"), &proceeds, nil, types.ZeroMoney, "", nil); err != nil {
			t.Fatalf("Sell() error = %v", err)
		}
		if _, err := env.svc.Withdrawal(t.Context(), acct.ID, a1, types.MustNewMoney("1100"), ""); err != nil {
			t.Fatalf("Withdrawal() error = %v", err)
		}
		deposit(t, env, acct.ID, b0, "1000")
		buy(t, env, acct.ID, sec.ID, b0, "10", "1000")
		addPrice(t, env, sec.ID, b1, "110")

		val, err := env.valSvc.GetAccountValuation(t.Context(), acct.ID, b1, ValuationOptions{})
		if err != nil {
			t.Fatalf("GetAccountValuation() error = %v", err)
		}
		requirePct(t, "TWR", val.TimeWeightedReturnPct, 21.0, 0.001)
		want := (math.Pow(1.21, daysPerYear/365) - 1) * 100
		requirePct(t, "TWR annualized", val.TimeWeightedReturnAnnualizedPct, want, 0.001)
		if val.MoneyWeightedReturnAnnualizedPct == nil {
			t.Error("IRR annualized = nil, want a figure: the flows span 5½ years")
		}
	})
}

// The IRR ends at the last flow when the account was emptied before asOf: its
// closing value of 0 adds nothing to the IRR, and the empty days after the
// last flow compounded the rate. A closing 0 with no money out is a total
// loss and stays.
func TestPerformance_EmptiedAccountEndsTheIRR(t *testing.T) {
	t.Parallel()
	// roundTrip deposits 1000 on start, buys 10 shares with it, sells them
	// for proceeds on end and withdraws the proceeds.
	roundTrip := func(t *testing.T, start, end types.Date, proceeds string, asOf types.Date) *AccountValuation {
		t.Helper()
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "VTI")
		deposit(t, env, acct.ID, start, "1000")
		buy(t, env, acct.ID, sec.ID, start, "10", "1000")
		amt := types.MustNewMoney(proceeds)
		if _, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, end, types.MustNewQuantity("10"), &amt, nil, types.ZeroMoney, "", nil); err != nil {
			t.Fatalf("Sell() error = %v", err)
		}
		if _, err := env.svc.Withdrawal(t.Context(), acct.ID, end, amt, ""); err != nil {
			t.Fatalf("Withdrawal() error = %v", err)
		}
		val, err := env.valSvc.GetAccountValuation(t.Context(), acct.ID, asOf, ValuationOptions{})
		if err != nil {
			t.Fatalf("GetAccountValuation() error = %v", err)
		}
		return val
	}
	t.Run("ten percent in six months, then empty for four years", func(t *testing.T) {
		// The holding-period IRR was 135.8 %, and an annual IRR of 21 %
		// was shown for 6 months.
		val := roundTrip(t, types.NewDate(2020, time.January, 1), types.NewDate(2020, time.July, 1), "1100",
			types.NewDate(2024, time.July, 1))
		requirePct(t, "IRR", val.MoneyWeightedReturnPct, 10.0, 0.001)
		requirePct(t, "TWR", val.TimeWeightedReturnPct, 10.0, 0.001)
		if val.MoneyWeightedReturnAnnualizedPct != nil {
			t.Errorf("IRR annualized = %v, want nil: the flows span 6 months", *val.MoneyWeightedReturnAnnualizedPct)
		}
		if val.TimeWeightedReturnAnnualizedPct != nil {
			t.Errorf("TWR annualized = %v, want nil: the chain spans 6 months", *val.TimeWeightedReturnAnnualizedPct)
		}
	})
	t.Run("nine hundred percent in one day, then empty for four years", func(t *testing.T) {
		// The four empty years made the bracket too narrow for the root
		// of one day, and there was no IRR.
		val := roundTrip(t, types.NewDate(2020, time.January, 1), types.NewDate(2020, time.January, 2), "10000",
			types.NewDate(2024, time.January, 1))
		requirePct(t, "IRR", val.MoneyWeightedReturnPct, 900.0, 0.001)
	})
	t.Run("a total loss keeps its closing 0", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		d0 := types.NewDate(2024, time.January, 1)
		deposit(t, env, acct.ID, d0, "1000")
		if _, err := env.svc.Fee(t.Context(), acct.ID, d0.AddMonths(1), types.MustNewMoney("1000"), ""); err != nil {
			t.Fatalf("Fee() error = %v", err)
		}
		val, err := env.valSvc.GetAccountValuation(t.Context(), acct.ID, d0.AddYears(1), ValuationOptions{})
		if err != nil {
			t.Fatalf("GetAccountValuation() error = %v", err)
		}
		requirePct(t, "IRR", val.MoneyWeightedReturnPct, -100.0, 0.001)
		requirePct(t, "IRR annualized", val.MoneyWeightedReturnAnnualizedPct, -100.0, 0.001)
	})
}

// A large one-day loss of new money, a year after a small first deposit,
// puts the IRR root near the end of the bracket. The bracket passed the end,
// e^(−x·t) overflowed for two flows of opposite sign, and their sum, NaN,
// gave no IRR.
func TestPerformance_LargeOneDayLossHasAnIRR(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	acct := createInvAccount(t, env.accountRepo, "Brokerage")
	sec := createSec(t, env.secRepo, "VTI")
	d0 := types.NewDate(2024, time.January, 1)
	d1 := types.NewDate(2024, time.December, 30)
	d2 := types.NewDate(2024, time.December, 31)
	deposit(t, env, acct.ID, d0, "1")
	deposit(t, env, acct.ID, d1, "1000000")
	buy(t, env, acct.ID, sec.ID, d1, "10000", "1000000")
	addPrice(t, env, sec.ID, d2, "20")

	val, err := env.valSvc.GetAccountValuation(t.Context(), acct.ID, d2, ValuationOptions{})
	if err != nil {
		t.Fatalf("GetAccountValuation() error = %v", err)
	}
	// 80 % lost in one day is a rate of −100 % a year.
	requirePct(t, "IRR annualized", val.MoneyWeightedReturnAnnualizedPct, -100, 0.001)
	requirePct(t, "TWR", val.TimeWeightedReturnPct, -80, 0.001)
}

// Short spans and total losses: the holding-period IRR is defined and
// sensible where an annual-only solver would report nothing or nonsense.
func TestPerformance_ShortSpanAndTotalLossIRR(t *testing.T) {
	t.Parallel()
	d0 := types.NewDate(2024, time.January, 1)
	t.Run("one-day ten percent gain", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "VTI")
		deposit(t, env, acct.ID, d0, "1000")
		buy(t, env, acct.ID, sec.ID, d0, "10", "1000")
		addPrice(t, env, sec.ID, d0.AddDays(1), "110")
		val, err := env.valSvc.GetAccountValuation(t.Context(), acct.ID, d0.AddDays(1), ValuationOptions{})
		if err != nil {
			t.Fatalf("GetAccountValuation() error = %v", err)
		}
		requirePct(t, "IRR", val.MoneyWeightedReturnPct, 10.0, 0.01)
		if val.MoneyWeightedReturnAnnualizedPct != nil {
			t.Errorf("IRR annualized = %v, want nil under a year", *val.MoneyWeightedReturnAnnualizedPct)
		}
	})
	t.Run("one-day half loss", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "VTI")
		deposit(t, env, acct.ID, d0, "1000")
		buy(t, env, acct.ID, sec.ID, d0, "10", "1000")
		addPrice(t, env, sec.ID, d0.AddDays(1), "50")
		val, err := env.valSvc.GetAccountValuation(t.Context(), acct.ID, d0.AddDays(1), ValuationOptions{})
		if err != nil {
			t.Fatalf("GetAccountValuation() error = %v", err)
		}
		requirePct(t, "IRR", val.MoneyWeightedReturnPct, -50.0, 0.01)
	})
	t.Run("year-long wipeout", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createInvAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "VTI")
		deposit(t, env, acct.ID, d0, "1000")
		buy(t, env, acct.ID, sec.ID, d0, "10", "1000")
		addPrice(t, env, sec.ID, d0.AddYears(1), "0.0001")
		// Sell everything for the last cent: cash is now (almost) zero.
		proceeds := types.MustNewMoney("0.001")
		if _, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, d0.AddYears(1), types.MustNewQuantity("10"), &proceeds, nil, types.ZeroMoney, "", nil); err != nil {
			t.Fatalf("Sell() error = %v", err)
		}
		val, err := env.valSvc.GetAccountValuation(t.Context(), acct.ID, d0.AddYears(1), ValuationOptions{})
		if err != nil {
			t.Fatalf("GetAccountValuation() error = %v", err)
		}
		requirePct(t, "IRR", val.MoneyWeightedReturnPct, -100.0, 0.01)
		requirePct(t, "IRR annualized", val.MoneyWeightedReturnAnnualizedPct, -100.0, 0.01)
		requirePct(t, "TWR", val.TimeWeightedReturnPct, -100.0, 0.01)
	})
}

func TestSolveXIRR_LogSpace(t *testing.T) {
	t.Parallel()
	d0 := types.NewDate(2024, time.January, 1)
	holding := func(x float64, days float64) float64 { return math.Exp(x*days/daysPerYear) - 1 }
	t.Run("one-day ten percent gain has a root", func(t *testing.T) {
		x, ok := solveXIRR([]cashFlow{{d0, -1000}, {d0.AddDays(1), 1100}})
		if !ok {
			t.Fatal("solveXIRR() ok = false")
		}
		if got := holding(x, 1); math.Abs(got-0.10) > 1e-6 {
			t.Errorf("holding-period return = %.6f, want 0.10", got)
		}
	})
	t.Run("one-day half loss has a root", func(t *testing.T) {
		x, ok := solveXIRR([]cashFlow{{d0, -1000}, {d0.AddDays(1), 500}})
		if !ok {
			t.Fatal("solveXIRR() ok = false")
		}
		if got := holding(x, 1); math.Abs(got+0.5) > 1e-6 {
			t.Errorf("holding-period return = %.6f, want -0.50", got)
		}
	})
	t.Run("zero terminal is a total loss", func(t *testing.T) {
		x, ok := solveXIRR([]cashFlow{{d0, -1000}, {d0.AddDays(365), 0}})
		if !ok || !math.IsInf(x, -1) {
			t.Errorf("x, ok = %v, %v; want -Inf, true", x, ok)
		}
	})
}
