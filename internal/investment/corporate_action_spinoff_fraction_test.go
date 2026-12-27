package investment

import (
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/alpacahq/alpacadecimal"
	"github.com/haskovec/tmoney/internal/types"
)

// CRIT-09. A spin-off divides the moved basis over all the new shares, the
// fraction included, and sells the fraction for cash-in-lieu, so the fraction
// takes its part of the basis into a realized gain. The fraction is found once
// per account.

func dec(s string) alpacadecimal.Decimal { return alpacadecimal.RequireFromString(s) }

var (
	oneShareUnit = dec("0.00000001")
	// halfCostUnit is half a unit in the last place of a cost per share
	// (types.PerSharePlaces), and halfAmountUnit half a unit in the last
	// place of a total (4 places).
	halfCostUnit   = dec("0.000000005")
	halfAmountUnit = dec("0.00005")
)

// spinOffChildRows returns the spun-off security's exchange receipts and
// cash-in-lieu sales in an account.
func spinOffChildRows(t *testing.T, env *testCAServiceEnv, acct, child types.ID) (receipts, sales []*Transaction) {
	t.Helper()
	txns, err := env.invRepo.ListBySecurity(t.Context(), child)
	if err != nil {
		t.Fatalf("ListBySecurity() error = %v", err)
	}
	for _, txn := range txns {
		if txn.AccountID != acct {
			continue
		}
		switch txn.Type {
		case TransactionTypeExchange:
			receipts = append(receipts, txn)
		case TransactionTypeSell:
			if !txn.Memo.Valid || txn.Memo.String != MemoSpinOffCashInLieu {
				t.Fatalf("child sale %s has memo %q, want %q", txn.ID, txn.Memo.String, MemoSpinOffCashInLieu)
			}
			sales = append(sales, txn)
		default:
			t.Fatalf("unexpected child transaction %s of type %s", txn.ID, txn.Type)
		}
	}
	return receipts, sales
}

// openShares sums the shares of a security's open lots in an account.
func openShares(t *testing.T, env *testCAServiceEnv, acct, sec types.ID) types.Quantity {
	t.Helper()
	lots, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct, sec, false)
	if err != nil {
		t.Fatalf("ListByAccountAndSecurity() error = %v", err)
	}
	total := types.ZeroQuantity
	for _, l := range lots {
		total = total.Add(l.Shares)
	}
	return total
}

func cashOf(t *testing.T, env *testCAServiceEnv, acct types.ID) types.Money {
	t.Helper()
	cash, err := env.invSvc.GetCashBalance(t.Context(), acct)
	if err != nil {
		t.Fatalf("GetCashBalance() error = %v", err)
	}
	return cash
}

// The moved basis is divided over 3.3 shares, not over the 3 whole ones: the
// 3 shares keep 3 × 60.60606061, and the 0.3 sold for cash takes 0.3 ×
// 60.60606061 into a realized loss of (25 − 60.60606061) × 0.3.
func TestSpinOff_FractionKeepsItsBasis(t *testing.T) {
	t.Parallel()
	env, acct, parent := basisEnv(t)
	child := createSec(t, env.secRepo, "ACMS").ID
	basisBuy(t, env, acct, parent, types.NewDate(2024, time.January, 10), bq("10"), bm("100"))
	cashBefore := cashOf(t, env, acct)

	if _, err := env.caSvc.SpinOff(t.Context(), parent, child, types.NewDate(2024, time.June, 3),
		SpinOffParams{ShareRatio: 0.33, ParentAllocationPct: 80}, bm("25")); err != nil {
		t.Fatalf("SpinOff() error = %v", err)
	}

	lots, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct, child, true)
	if err != nil || len(lots) != 1 {
		t.Fatalf("child lots = %v, %v; want 1", lots, err)
	}
	assertLot(t, env, lots[0].ID, "3", "3.3", false)
	if !lots[0].CostPerShare.Equal(bm("60.60606061")) {
		t.Errorf("child cost per share = %s, want 60.60606061 (200 / 3.3)", lots[0].CostPerShare)
	}
	assertLotBalances(t, env, lots[0].ID)

	receipts, sales := spinOffChildRows(t, env, acct, child)
	if len(receipts) != 1 || !receipts[0].Shares.Quantity.Equal(bq("3.3")) {
		t.Fatalf("receipts = %v, want one of 3.3 shares", receipts)
	}
	if len(sales) != 1 || !sales[0].Shares.Quantity.Equal(bq("0.3")) || !sales[0].PricePerShare.Money.Equal(bm("25")) {
		t.Fatalf("cash-in-lieu sales = %v, want one of 0.3 shares at 25", sales)
	}
	if !sales[0].CreatedAt.Time().After(receipts[0].CreatedAt.Time()) {
		t.Errorf("sale created_at %v is not after the receipt's %v", sales[0].CreatedAt.Time(), receipts[0].CreatedAt.Time())
	}
	if got, want := cashOf(t, env, acct), cashBefore.Add(bm("7.5")); !got.Equal(want) {
		t.Errorf("cash = %s, want %s (0.3 × 25 cash-in-lieu)", got, want)
	}
	assertRealizedGain(t, env, acct, child, "-10.681818183")
}

// An account that gets less than one share of the new security sells all of
// it for cash. Its basis goes into that sale; before CRIT-09 the parent lost
// the basis and nothing got it.
func TestSpinOff_LessThanOneShare_SellsItForCash(t *testing.T) {
	t.Parallel()
	spinDate := types.NewDate(2024, time.June, 3)
	params := SpinOffParams{ShareRatio: 0.5, ParentAllocationPct: 80}

	t.Run("lot-tracked", func(t *testing.T) {
		env, acct, parent := basisEnv(t)
		child := createSec(t, env.secRepo, "ACMS").ID
		basisBuy(t, env, acct, parent, types.NewDate(2024, time.January, 10), bq("1"), bm("100"))
		cashBefore := cashOf(t, env, acct)

		if _, err := env.caSvc.SpinOff(t.Context(), parent, child, spinDate, params, bm("25")); err != nil {
			t.Fatalf("SpinOff() error = %v", err)
		}

		lots, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct, child, true)
		if err != nil || len(lots) != 1 {
			t.Fatalf("child lots = %v, %v; want 1", lots, err)
		}
		assertLot(t, env, lots[0].ID, "0", "0.5", true)
		if !lots[0].CostPerShare.Equal(bm("40")) {
			t.Errorf("child cost per share = %s, want 40 (20 / 0.5)", lots[0].CostPerShare)
		}
		assertLotBalances(t, env, lots[0].ID)
		if got, want := cashOf(t, env, acct), cashBefore.Add(bm("12.5")); !got.Equal(want) {
			t.Errorf("cash = %s, want %s", got, want)
		}
		// The 20 of basis is realized against 12.50 of cash.
		assertRealizedGain(t, env, acct, child, "-7.5")
	})

	t.Run("average cost", func(t *testing.T) {
		env := createCATestEnv(t)
		acct := createInvAccount(t, env.accountRepo, "Maple Invest Brokerage").ID
		parent := createSec(t, env.secRepo, "ACME").ID
		child := createSec(t, env.secRepo, "ACMS").ID
		if _, err := env.invSvc.Deposit(t.Context(), acct, types.NewDate(2024, time.January, 2), bm("1000"), ""); err != nil {
			t.Fatalf("Deposit() error = %v", err)
		}
		price := bm("100")
		if _, err := env.invSvc.Buy(t.Context(), acct, parent, types.NewDate(2024, time.January, 10), bq("1"), nil, &price, types.ZeroMoney, ""); err != nil {
			t.Fatalf("Buy() error = %v", err)
		}
		cashBefore := cashOf(t, env, acct)

		if _, err := env.caSvc.SpinOff(t.Context(), parent, child, spinDate, params, bm("25")); err != nil {
			t.Fatalf("SpinOff() error = %v", err)
		}

		if positions, _ := env.positionRepo.GetPositionsBySecurity(t.Context(), child); len(positions) != 0 {
			t.Errorf("child positions = %d, want 0 (the half share was sold)", len(positions))
		}
		receipts, sales := spinOffChildRows(t, env, acct, child)
		if len(receipts) != 1 || !receipts[0].Shares.Quantity.Equal(bq("0.5")) || !receipts[0].PricePerShare.Money.Equal(bm("40")) {
			t.Errorf("receipts = %v, want one of 0.5 shares at 40", receipts)
		}
		if len(sales) != 1 || !sales[0].Shares.Quantity.Equal(bq("0.5")) {
			t.Errorf("cash-in-lieu sales = %v, want one of 0.5 shares", sales)
		}
		if got, want := cashOf(t, env, acct), cashBefore.Add(bm("12.5")); !got.Equal(want) {
			t.Errorf("cash = %s, want %s", got, want)
		}
	})
}

// The fraction is found once for the account, from all its lots. Three lots
// of 1 share at a ratio of 0.5 give 1.5 shares: the account keeps 1 and sells
// 0.5. Before CRIT-09 each lot was floored alone, which gave no shares.
func TestSpinOff_FractionFoundPerAccount(t *testing.T) {
	t.Parallel()
	env, acct, parent := basisEnv(t)
	child := createSec(t, env.secRepo, "ACMS").ID
	for day := 10; day < 13; day++ {
		basisBuy(t, env, acct, parent, types.NewDate(2024, time.January, day), bq("1"), bm("100"))
	}
	cashBefore := cashOf(t, env, acct)

	if _, err := env.caSvc.SpinOff(t.Context(), parent, child, types.NewDate(2024, time.June, 3),
		SpinOffParams{ShareRatio: 0.5, ParentAllocationPct: 80}, bm("30")); err != nil {
		t.Fatalf("SpinOff() error = %v", err)
	}

	if got := openShares(t, env, acct, child); !got.Equal(bq("1")) {
		t.Errorf("open child shares = %s, want 1", got)
	}
	receipts, sales := spinOffChildRows(t, env, acct, child)
	if len(receipts) != 3 {
		t.Errorf("receipts = %d, want 3 (one lot each, for the holding period)", len(receipts))
	}
	if len(sales) != 1 || !sales[0].Shares.Quantity.Equal(bq("0.5")) {
		t.Fatalf("cash-in-lieu sales = %v, want one of 0.5 shares", sales)
	}
	// The oldest lot gives the fraction (first in, first out).
	junctions, err := env.transactionLotRepo.GetByTransaction(t.Context(), sales[0].ID)
	if err != nil || len(junctions) != 1 {
		t.Fatalf("sale junctions = %v, %v; want 1", junctions, err)
	}
	oldest, err := env.lotRepo.GetByID(t.Context(), junctions[0].LotID)
	if err != nil || !oldest.PurchaseDate.Equal(types.NewDate(2024, time.January, 10)) {
		t.Errorf("fraction sold from lot %v (%v), want the lot bought 2024-01-10", oldest, err)
	}
	if got, want := cashOf(t, env, acct), cashBefore.Add(bm("15")); !got.Equal(want) {
		t.Errorf("cash = %s, want %s (0.5 × 30)", got, want)
	}
}

// The TUI derives the ratio from the statement's share count, so 1 share
// received for 3 parent shares is the float 1/3. Each lot alone rounds to
// 0.33333333, which adds up to 0.99999999 and would pay almost a whole share
// as cash. The account total rounds to exactly 1 share, and no cash is paid.
func TestSpinOff_RatioFromStatement_NoFalseFraction(t *testing.T) {
	t.Parallel()
	env, acct, parent := basisEnv(t)
	child := createSec(t, env.secRepo, "ACMS").ID
	for day := 10; day < 13; day++ {
		basisBuy(t, env, acct, parent, types.NewDate(2024, time.January, day), bq("1"), bm("90"))
	}
	cashBefore := cashOf(t, env, acct)

	if _, err := env.caSvc.SpinOff(t.Context(), parent, child, types.NewDate(2024, time.June, 3),
		SpinOffParams{ShareRatio: 1.0 / 3.0, ParentAllocationPct: 80}, bm("30")); err != nil {
		t.Fatalf("SpinOff() error = %v", err)
	}

	if got := openShares(t, env, acct, child); !got.Equal(bq("1")) {
		t.Errorf("open child shares = %s, want 1", got)
	}
	if _, sales := spinOffChildRows(t, env, acct, child); len(sales) != 0 {
		t.Errorf("cash-in-lieu sales = %v, want none", sales)
	}
	if got := cashOf(t, env, acct); !got.Equal(cashBefore) {
		t.Errorf("cash = %s, want %s (no cash-in-lieu)", got, cashBefore)
	}
}

// A reversal removes the cash-in-lieu sale with the receipts, gives the cash
// back, and restores the parent's cost.
func TestReverseSpinOff_RemovesCashInLieuSale(t *testing.T) {
	t.Parallel()
	spinDate := types.NewDate(2024, time.June, 3)
	params := SpinOffParams{ShareRatio: 0.33, ParentAllocationPct: 80}

	for _, lotTracked := range []bool{true, false} {
		t.Run(fmt.Sprintf("lot-tracked=%v", lotTracked), func(t *testing.T) {
			env := createCATestEnv(t)
			var acct types.ID
			if lotTracked {
				acct = createLotTrackingAccount(t, env.accountRepo, "Maple Invest Brokerage").ID
			} else {
				acct = createInvAccount(t, env.accountRepo, "Maple Invest Brokerage").ID
			}
			parent := createSec(t, env.secRepo, "ACME").ID
			child := createSec(t, env.secRepo, "ACMS").ID
			if _, err := env.invSvc.Deposit(t.Context(), acct, types.NewDate(2024, time.January, 2), bm("5000"), ""); err != nil {
				t.Fatalf("Deposit() error = %v", err)
			}
			price := bm("100")
			if _, err := env.invSvc.Buy(t.Context(), acct, parent, types.NewDate(2024, time.January, 10), bq("10"), nil, &price, types.ZeroMoney, ""); err != nil {
				t.Fatalf("Buy() error = %v", err)
			}
			cashBefore := cashOf(t, env, acct)

			ca, err := env.caSvc.SpinOff(t.Context(), parent, child, spinDate, params, bm("25"))
			if err != nil {
				t.Fatalf("SpinOff() error = %v", err)
			}
			if _, sales := spinOffChildRows(t, env, acct, child); len(sales) != 1 {
				t.Fatalf("cash-in-lieu sales = %d, want 1", len(sales))
			}

			if err := env.caSvc.DeleteAction(t.Context(), ca.ID); err != nil {
				t.Fatalf("DeleteAction() error = %v", err)
			}

			if txns, _ := env.invRepo.ListBySecurity(t.Context(), child); len(txns) != 0 {
				t.Errorf("child transactions = %d, want 0", len(txns))
			}
			if lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct, child, true); len(lots) != 0 {
				t.Errorf("child lots = %d, want 0", len(lots))
			}
			if positions, _ := env.positionRepo.GetPositionsBySecurity(t.Context(), child); len(positions) != 0 {
				t.Errorf("child positions = %d, want 0", len(positions))
			}
			if n, err := env.transactionLotRepo.CountByAccount(t.Context(), acct); err != nil || n != 0 {
				t.Errorf("lot junctions = %d, %v; want 0", n, err)
			}
			if got := cashOf(t, env, acct); !got.Equal(cashBefore) {
				t.Errorf("cash = %s, want %s", got, cashBefore)
			}
			if lotTracked {
				lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct, parent, false)
				if len(lots) != 1 || !lots[0].CostPerShare.Equal(bm("100")) {
					t.Errorf("parent lots = %v, want one at 100", lots)
				}
			} else {
				pos, _ := env.positionRepo.GetByAccountAndSecurity(t.Context(), acct, parent)
				if !pos.AverageCostPerShare.Equal(bm("100")) {
					t.Errorf("parent average cost = %s, want 100", pos.AverageCostPerShare)
				}
			}
		})
	}
}

// TestPlanSpinOff_Property checks the plan of one account against its
// definition for random holdings, ratios and allocations.
func TestPlanSpinOff_Property(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(9, 0x637269743039))
	ratios := []float64{0.5, 0.33, 1.0 / 3.0, 0.25, 1, 1.5, 2.0 / 7.0, 0.0731, 12.0 / 37.0, 3}
	pcts := []float64{50, 75.5, 80, 90, 97.25, 1, 99}
	cases := 3000
	if testing.Short() {
		cases = 300
	}
	for c := range cases {
		holdings := make([]spinOffHolding, 1+rng.IntN(5))
		for i := range holdings {
			shares := alpacadecimal.NewFromInt(int64(1 + rng.IntN(500)))
			if rng.IntN(2) == 0 {
				shares = alpacadecimal.NewFromInt(rng.Int64N(50_000_000_000)).Div(alpacadecimal.NewFromInt(100_000_000)).Add(oneShareUnit)
			}
			cost := alpacadecimal.NewFromInt(1 + rng.Int64N(10_000_000)).Div(alpacadecimal.NewFromInt(10_000))
			holdings[i] = spinOffHolding{
				Shares:       types.NewQuantityFromDecimal(shares),
				CostPerShare: types.NewMoneyFromDecimal(cost),
			}
		}
		ratio := alpacadecimal.NewFromFloat(ratios[rng.IntN(len(ratios))])
		pct := alpacadecimal.NewFromFloat(pcts[rng.IntN(len(pcts))]).Div(alpacadecimal.NewFromInt(100))

		plan := planSpinOff(holdings, pct, ratio)
		desc := fmt.Sprintf("case %d: holdings %v ratio %s pct %s", c, holdings, ratio, pct)

		total := alpacadecimal.NewFromInt(0)
		parts := types.ZeroQuantity
		for i, h := range holdings {
			total = total.Add(h.Shares.Decimal())
			part := plan.Parts[i]
			parts = parts.Add(part.Shares)

			if part.Shares.IsNegative() {
				t.Fatalf("%s: part %d has %s shares", desc, i, part.Shares)
			}
			exact := h.Shares.Decimal().Mul(ratio)
			if part.Shares.Decimal().Sub(exact).Abs().GreaterThan(oneShareUnit) {
				t.Fatalf("%s: part %d has %s shares, want within 0.00000001 of %s", desc, i, part.Shares, exact)
			}
			if !part.ParentCost.Equal(types.NewMoneyFromDecimal(h.CostPerShare.Decimal().Mul(pct).Round(types.PerSharePlaces))) {
				t.Fatalf("%s: part %d parent cost %s, want %s × %s", desc, i, part.ParentCost, h.CostPerShare, pct)
			}
			if !part.Shares.IsPositive() {
				if !part.CostPerShare.IsZero() {
					t.Fatalf("%s: part %d has no shares but cost %s", desc, i, part.CostPerShare)
				}
				continue
			}
			// The basis before is the basis after, but for the rounding of
			// the two costs to types.PerSharePlaces.
			before := h.CostPerShare.Decimal().Mul(h.Shares.Decimal())
			after := part.ParentCost.Decimal().Mul(h.Shares.Decimal()).Add(part.CostPerShare.Decimal().Mul(part.Shares.Decimal()))
			slack := halfCostUnit.Mul(h.Shares.Decimal().Add(part.Shares.Decimal()))
			if before.Sub(after).Abs().GreaterThan(slack) {
				t.Fatalf("%s: part %d basis %s after, want %s ± %s", desc, i, after, before, slack)
			}
		}

		wantTotal := types.NewQuantityFromDecimal(total.Mul(ratio).Round(8))
		if !parts.Equal(wantTotal) {
			t.Fatalf("%s: parts add up to %s, want %s", desc, parts, wantTotal)
		}
		if !plan.Whole.Add(plan.Fraction).Equal(wantTotal) {
			t.Fatalf("%s: whole %s + fraction %s, want %s", desc, plan.Whole, plan.Fraction, wantTotal)
		}
		if !plan.Whole.Equal(plan.Whole.Floor()) || plan.Fraction.IsNegative() || plan.Fraction.Cmp(bq("1")) >= 0 {
			t.Fatalf("%s: whole %s, fraction %s", desc, plan.Whole, plan.Fraction)
		}
	}
}

// TestSpinOff_Property runs spin-offs over random lot-tracked and average-cost
// accounts and checks the rows, the shares, the cash and the basis of each,
// and that a reversal puts every account back.
func TestSpinOff_Property(t *testing.T) {
	t.Parallel()
	cases := uint64(16)
	if testing.Short() {
		cases = 4
	}
	for seed := range cases {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			runSpinOffModel(t, seed)
		})
	}
}

// spinOffAccountModel is one account of runSpinOffModel, before the spin-off.
type spinOffAccountModel struct {
	id         types.ID
	lotTracked bool
	shares     alpacadecimal.Decimal // parent shares held
	basis      alpacadecimal.Decimal // parent basis held
	cash       types.Money
}

func runSpinOffModel(t *testing.T, seed uint64) {
	rng := rand.New(rand.NewPCG(seed, 0x7370696e6f6666))
	env := createCATestEnv(t)
	parent := createSec(t, env.secRepo, "ACME").ID
	child := createSec(t, env.secRepo, "ACMS").ID
	ratios := []float64{0.5, 0.33, 1.0 / 3.0, 0.25, 1.5, 0.0731}
	ratioF := ratios[rng.IntN(len(ratios))]
	pctF := []float64{60, 75, 80, 92.5}[rng.IntN(4)]
	spinPrice := types.NewMoneyFromDecimal(alpacadecimal.NewFromInt(100 + rng.Int64N(9_900)).Div(alpacadecimal.NewFromInt(100)))
	spinDate := types.NewDate(2024, time.June, 3)

	accounts := make([]*spinOffAccountModel, 1+rng.IntN(3))
	for a := range accounts {
		m := &spinOffAccountModel{lotTracked: rng.IntN(3) > 0}
		name := fmt.Sprintf("Maple Invest %d", a)
		if m.lotTracked {
			m.id = createLotTrackingAccount(t, env.accountRepo, name).ID
		} else {
			m.id = createInvAccount(t, env.accountRepo, name).ID
		}
		if _, err := env.invSvc.Deposit(t.Context(), m.id, types.NewDate(2024, time.January, 2), bm("10000000"), ""); err != nil {
			t.Fatalf("Deposit() error = %v", err)
		}
		for b := range 1 + rng.IntN(4) {
			shares := types.NewQuantityFromDecimal(alpacadecimal.NewFromInt(1 + rng.Int64N(400)))
			if rng.IntN(2) == 0 {
				shares = types.NewQuantityFromDecimal(alpacadecimal.NewFromInt(1 + rng.Int64N(40_000_000)).Div(alpacadecimal.NewFromInt(100_000)))
			}
			price := types.NewMoneyFromDecimal(alpacadecimal.NewFromInt(100 + rng.Int64N(50_000)).Div(alpacadecimal.NewFromInt(100)))
			if _, err := env.invSvc.Buy(t.Context(), m.id, parent, types.NewDate(2024, time.January, 10+b), shares, nil, &price, types.ZeroMoney, ""); err != nil {
				t.Fatalf("Buy(%s @ %s) error = %v", shares, price, err)
			}
		}
		m.shares, m.basis = parentHolding(t, env, m, parent)
		m.cash = cashOf(t, env, m.id)
		accounts[a] = m
	}

	ca, err := env.caSvc.SpinOff(t.Context(), parent, child, spinDate, SpinOffParams{ShareRatio: ratioF, ParentAllocationPct: pctF}, spinPrice)
	if err != nil {
		t.Fatalf("SpinOff() error = %v", err)
	}
	ratio := alpacadecimal.NewFromFloat(ratioF)
	desc := fmt.Sprintf("ratio %v, parent keeps %v%%, price %s", ratioF, pctF, spinPrice)

	for a, m := range accounts {
		got := types.NewQuantityFromDecimal(m.shares.Mul(ratio).Round(8))
		whole, fraction := got.Floor(), got.Sub(got.Floor())
		receipts, sales := spinOffChildRows(t, env, m.id, child)

		// The account keeps the whole shares.
		var kept types.Quantity
		var childBasis alpacadecimal.Decimal
		if m.lotTracked {
			kept = openShares(t, env, m.id, child)
			lots, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), m.id, child, true)
			if err != nil {
				t.Fatalf("ListByAccountAndSecurity() error = %v", err)
			}
			ids := make([]types.ID, len(lots))
			childBasis = alpacadecimal.NewFromInt(0)
			for i, l := range lots {
				ids[i] = l.ID
				childBasis = childBasis.Add(l.CostPerShare.Decimal().Mul(l.OriginalShares.Decimal()))
			}
			assertLotBalances(t, env, ids...)
		} else {
			pos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), m.id, child)
			if err != nil {
				t.Fatalf("GetByAccountAndSecurity() error = %v", err)
			}
			kept = pos.Shares
			childBasis = alpacadecimal.NewFromInt(0)
			for _, r := range receipts {
				childBasis = childBasis.Add(r.PricePerShare.Money.Decimal().Mul(r.Shares.Quantity.Decimal()))
			}
		}
		if !kept.Equal(whole) {
			t.Errorf("%s: account %d keeps %s child shares, want %s", desc, a, kept, whole)
		}

		// The fraction is sold, once, at the spin-off price.
		received := types.ZeroQuantity
		for _, r := range receipts {
			received = received.Add(r.Shares.Quantity)
		}
		if !received.Equal(got) {
			t.Errorf("%s: account %d received %s child shares, want %s", desc, a, received, got)
		}
		wantCash := m.cash
		if fraction.IsPositive() {
			if len(sales) != 1 || !sales[0].Shares.Quantity.Equal(fraction) || !sales[0].PricePerShare.Money.Equal(spinPrice) {
				t.Fatalf("%s: account %d cash-in-lieu sales %v, want one of %s at %s", desc, a, sales, fraction, spinPrice)
			}
			wantCash = wantCash.Add(sales[0].TotalAmount)
			if diff := sales[0].TotalAmount.Decimal().Sub(spinPrice.Decimal().Mul(fraction.Decimal())).Abs(); diff.GreaterThan(halfAmountUnit) {
				t.Errorf("%s: account %d sale total %s, want %s × %s", desc, a, sales[0].TotalAmount, spinPrice, fraction)
			}
		} else if len(sales) != 0 {
			t.Errorf("%s: account %d has cash-in-lieu sales %v, want none", desc, a, sales)
		}
		if gotCash := cashOf(t, env, m.id); !gotCash.Equal(wantCash) {
			t.Errorf("%s: account %d cash %s, want %s", desc, a, gotCash, wantCash)
		}

		// No basis is lost: the parent's part and the child's part, which
		// includes the part the cash-in-lieu sale realized, add up to the
		// basis before, but for the rounding of costs to
		// types.PerSharePlaces and of the sale's total to 4 places.
		_, parentBasis := parentHolding(t, env, m, parent)
		slack := halfCostUnit.Mul(m.shares.Add(got.Decimal())).Add(halfAmountUnit)
		if diff := parentBasis.Add(childBasis).Sub(m.basis).Abs(); diff.GreaterThan(slack) {
			t.Errorf("%s: account %d basis %s + %s after, want %s ± %s", desc, a, parentBasis, childBasis, m.basis, slack)
		}
	}

	if err := env.caSvc.DeleteAction(t.Context(), ca.ID); err != nil {
		t.Fatalf("DeleteAction() error = %v", err)
	}
	if txns, _ := env.invRepo.ListBySecurity(t.Context(), child); len(txns) != 0 {
		t.Errorf("after the reversal: %d child transactions, want 0", len(txns))
	}
	pct := alpacadecimal.NewFromFloat(pctF).Div(alpacadecimal.NewFromInt(100))
	for a, m := range accounts {
		if lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), m.id, child, true); len(lots) != 0 {
			t.Errorf("after the reversal: account %d has %d child lots, want 0", a, len(lots))
		}
		if got := cashOf(t, env, m.id); !got.Equal(m.cash) {
			t.Errorf("after the reversal: account %d cash %s, want %s", a, got, m.cash)
		}
		// The parent's cost was rounded to types.PerSharePlaces at × pct,
		// and the reversal divides that by pct.
		shares, basis := parentHolding(t, env, m, parent)
		slack := halfCostUnit.Div(pct).Add(halfCostUnit).Mul(shares)
		if diff := basis.Sub(m.basis).Abs(); diff.GreaterThan(slack) {
			t.Errorf("after the reversal: account %d parent basis %s, want %s ± %s", a, basis, m.basis, slack)
		}
	}
}

// parentHolding returns the parent shares and basis an account holds: from
// its open lots, or from its position.
func parentHolding(t *testing.T, env *testCAServiceEnv, m *spinOffAccountModel, parent types.ID) (shares, basis alpacadecimal.Decimal) {
	t.Helper()
	shares, basis = alpacadecimal.NewFromInt(0), alpacadecimal.NewFromInt(0)
	if m.lotTracked {
		lots, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), m.id, parent, false)
		if err != nil {
			t.Fatalf("ListByAccountAndSecurity() error = %v", err)
		}
		for _, l := range lots {
			shares = shares.Add(l.Shares.Decimal())
			basis = basis.Add(l.CostPerShare.Decimal().Mul(l.Shares.Decimal()))
		}
		return shares, basis
	}
	pos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), m.id, parent)
	if err != nil {
		t.Fatalf("GetByAccountAndSecurity() error = %v", err)
	}
	return pos.Shares.Decimal(), pos.AverageCostPerShare.Decimal().Mul(pos.Shares.Decimal())
}
