package investment

import (
	"math/big"
	"math/rand/v2"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/alpacahq/alpacadecimal"
	"github.com/haskovec/tmoney/internal/types"
)

// MED-09: a split multiplied by a ratio and an inverse that were float64
// numbers, and an average cost was a product with a rounded 1 ÷ shares.

func ratOf(t *testing.T, d alpacadecimal.Decimal) *big.Rat {
	t.Helper()
	r, ok := new(big.Rat).SetString(d.String())
	if !ok {
		t.Fatalf("not a number: %s", d)
	}
	return r
}

// units returns a decimal of n units in the 8th place.
func units(n int64) alpacadecimal.Decimal { return alpacadecimal.New(n, -8) }

// A share count and a cost per share, at the 8 places that the columns keep,
// are the exact result of the ratio, rounded once, half away from zero.
func TestSplitParams_Scale_ExactProperty(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(9, 0x4d4544))
	half := 0
	for range 20000 {
		n := rng.Int64N(1_000_000_000_000_000) >> rng.IntN(50)
		sp := SplitParams{Numerator: 1 + rng.IntN(60), Denominator: 1 + rng.IntN(60)}
		for _, c := range []struct {
			name     string
			got      alpacadecimal.Decimal
			mul, div int
		}{
			{"ScaleShares", sp.ScaleShares(types.NewQuantityFromDecimal(units(n))).Decimal(), sp.Numerator, sp.Denominator},
			{"scalePerShare", sp.scalePerShare(types.NewMoneyFromDecimal(units(n))).Decimal(), sp.Denominator, sp.Numerator},
		} {
			exact := new(big.Rat).Mul(ratOf(t, units(n)), big.NewRat(int64(c.mul), int64(c.div)))
			// FloatString rounds the last digit half away from zero.
			if got, want := c.got.StringFixed(8), exact.FloatString(8); got != want {
				t.Fatalf("%s: %s(%s) = %s, want %s", sp.RatioString(), c.name, units(n), got, want)
			}
			if new(big.Rat).Mul(exact, big.NewRat(200_000_000, 1)).IsInt() && !new(big.Rat).Mul(exact, big.NewRat(100_000_000, 1)).IsInt() {
				half++
			}
		}
	}
	if half < 100 {
		t.Errorf("only %d values were on an exact half", half)
	}
}

// A ratio that did not pass Validate stops with a message that names it.
func TestSplitParams_Scale_ZeroSidePanics(t *testing.T) {
	t.Parallel()
	for name, scale := range map[string]func(){
		"ScaleShares":   func() { SplitParams{Numerator: 2}.ScaleShares(bq("1")) },
		"scalePerShare": func() { SplitParams{Denominator: 2}.scalePerShare(bm("1")) },
	} {
		func() {
			defer func() {
				if msg, _ := recover().(string); !strings.Contains(msg, "split ratio is 0") {
					t.Errorf("%s: panic = %q, want one that names the split ratio", name, msg)
				}
			}()
			scale()
		}()
	}
}

// 100.00000005 ÷ 6 is 16.666666675 exactly: a 6:1 split of a price or a cost,
// and a 1:6 split of a share count, round it up. Each stored value agrees.
func TestSplit_ExactHalfRoundsUp(t *testing.T) {
	t.Parallel()
	d, on := day(time.March, 1), day(time.June, 3)

	t.Run("6:1 cost and price", func(t *testing.T) {
		t.Parallel()
		f := newSplitFixture(t, "HALF")
		lots, plain := f.account(t, "Lots", true), f.account(t, "Plain", false)
		row := enterBuy(t, f.env, lots.ID, f.sec, d, "10", "100.00000005")
		f.buy(t, plain, d, "10", "100.00000005")
		f.split(t, on, 6, 1)
		assertLotOf(t, f.env, row, "60 of 60 @ 16.66666668")
		assertStoredPrice(t, f.env, f.sec, d, "16.66666668")
		f.wantPosition(t, plain, "60", "16.66666668")
	})

	t.Run("1:6 shares and junctions", func(t *testing.T) {
		t.Parallel()
		f := newSplitFixture(t, "HALF")
		lots, plain := f.account(t, "Lots", true), f.account(t, "Plain", false)
		row := enterBuy(t, f.env, lots.ID, f.sec, d, "200.0000001", "10")
		f.sell(t, lots, day(time.April, 1), "100.00000005")
		f.buy(t, plain, d, "100.00000005", "10")
		f.split(t, on, 1, 6)
		assertLotOf(t, f.env, row, "16.66666668 of 33.33333335 @ 60.0000")
		lot, err := f.env.lotRepo.GetBySourceTransaction(t.Context(), row.ID)
		if err != nil {
			t.Fatal(err)
		}
		sum, err := f.env.transactionLotRepo.SumSharesByLot(t.Context(), []types.ID{lot.ID})
		if err != nil || sum[lot.ID].String() != "16.66666667" { // the original less what is left
			t.Errorf("SumSharesByLot() = %s, %v; want 16.66666667", sum[lot.ID], err)
		}
		f.wantPosition(t, plain, "16.66666668", "60")
	})
}

// 3 shares are exactly 2 after a 2:3 split. With a float ratio the replay held
// 1.9999999999999998, and refused the sale of the 2 shares.
func TestSplit_NonLot_WholeSharesOfAThirdsRatioCanBeSold(t *testing.T) {
	t.Parallel()
	for _, r := range [][2]int{{2, 3}, {5, 3}, {7, 6}, {3, 7}} {
		f := newSplitFixture(t, "THRD")
		acct := f.account(t, "Plain", false)
		f.buy(t, acct, day(time.March, 1), types.NewQuantityFromFloat(float64(r[1]*7)).String(), "70")
		f.split(t, day(time.June, 3), r[0], r[1])
		want := types.NewQuantityFromFloat(float64(r[0] * 7))
		held, err := sharesHeldOn(t.Context(), f.env.invRepo, f.env.caRepo, acct.ID, f.sec, day(time.July, 1))
		if err != nil || !held.Equal(want) {
			t.Errorf("%d:%d: sharesHeldOn() = %s, %v; want %s", r[0], r[1], held, err, want)
		}
		f.sell(t, acct, day(time.July, 1), want.String())
	}
}

// The delete of a split gives each value back exactly when the split did not
// round it, and the delete of a spin-off gives back a cost that it rounded.
func TestReversal_GivesBackTheExactValues(t *testing.T) {
	t.Parallel()
	d, on := day(time.March, 1), day(time.June, 3)

	t.Run("split", func(t *testing.T) {
		t.Parallel()
		f := newSplitFixture(t, "BACK")
		lots, plain := f.account(t, "Lots", true), f.account(t, "Plain", false)
		row := enterBuy(t, f.env, lots.ID, f.sec, d, "42", "49")
		f.buy(t, plain, d, "42", "49")
		ca := f.split(t, on, 7, 6)
		assertLotOf(t, f.env, row, "49 of 49 @ 42.0000")
		if err := f.env.caSvc.DeleteAction(t.Context(), ca.ID); err != nil {
			t.Fatalf("DeleteAction() error = %v", err)
		}
		assertLotOf(t, f.env, row, "42 of 42 @ 49.0000")
		assertStoredPrice(t, f.env, f.sec, d, "49.0000")
		f.wantPosition(t, plain, "42", "49")
	})

	t.Run("spin-off", func(t *testing.T) {
		t.Parallel()
		f := newSplitFixture(t, "PRNT")
		child := createSec(t, f.env.secRepo, "CHLD")
		lots := f.account(t, "Lots", true)
		row := enterBuy(t, f.env, lots.ID, f.sec, d, "10", "89.28571438")
		ca, err := f.env.caSvc.SpinOff(t.Context(), f.sec, child.ID, on, SpinOffParams{ShareRatio: 1, ParentAllocationPct: 56}, bm("10"))
		if err != nil {
			t.Fatalf("SpinOff() error = %v", err)
		}
		// 50.00000005 ÷ 0.56 = 89.285714375, an exact half.
		assertLotOf(t, f.env, row, "10 of 10 @ 50.00000005")
		if err := f.env.caSvc.DeleteAction(t.Context(), ca.ID); err != nil {
			t.Fatalf("DeleteAction() error = %v", err)
		}
		assertLotOf(t, f.env, row, "10 of 10 @ 89.28571438")
	})
}

// A split that ran before MED-09 stored 16.66666667 where the ratio gives
// 16.66666668 now. An edit keeps what it does not change, and gives what it
// changes the exact ratio, not the ratio of the two rounded values.
func TestEdit_LotOfASplitRoundedTheOldWay(t *testing.T) {
	t.Parallel()
	d, on := day(time.March, 1), day(time.June, 3)
	for _, tc := range []struct {
		name          string
		n, d          int
		shares, price string
		oldShares     string
		oldCost       string
		memo          string
		newShares     string // the edit to 6,000,000 shares
		newPrice      string // the edit to $6,000,000
	}{
		{
			name: "1:6", n: 1, d: 6, shares: "0.00000009", price: "10",
			oldShares: "0.00000001", oldCost: "60",
			memo:      "0.00000001 of 0.00000001 @ 60.0000",
			newShares: "1000000 of 1000000 @ 60.0000",
			newPrice:  "0.00000001 of 0.00000001 @ 36000000.0000",
		},
		{
			name: "6:1", n: 6, d: 1, shares: "10", price: "100.00000005",
			oldShares: "60", oldCost: "16.66666667",
			memo:      "60 of 60 @ 16.66666667",
			newShares: "36000000 of 36000000 @ 16.66666667",
			newPrice:  "60 of 60 @ 1000000.0000",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := createCATestEnv(t)
			acct := createLotTrackingAccount(t, env.accountRepo, "Lots")
			sec := createSec(t, env.secRepo, "OLDR")
			row := enterBuy(t, env, acct.ID, sec.ID, d, tc.shares, tc.price)
			runSplit(t, env, sec.ID, on, tc.n, tc.d)
			lot, err := env.lotRepo.GetBySourceTransaction(t.Context(), row.ID)
			if err != nil {
				t.Fatal(err)
			}
			lot.Shares, lot.OriginalShares, lot.CostPerShare = bq(tc.oldShares), bq(tc.oldShares), bm(tc.oldCost)
			if err := env.lotRepo.Update(t.Context(), lot); err != nil {
				t.Fatal(err)
			}
			row = editBuy(t, env, row, acct.ID, sec.ID, d, tc.shares, tc.price)
			assertLotOf(t, env, row, tc.memo)
			row = editBuy(t, env, row, acct.ID, sec.ID, d, tc.shares, "6000000")
			assertLotOf(t, env, row, tc.newPrice)
			row = editBuy(t, env, row, acct.ID, sec.ID, d, tc.shares, tc.price)
			lot, err = env.lotRepo.GetBySourceTransaction(t.Context(), row.ID)
			if err != nil {
				t.Fatal(err)
			}
			lot.CostPerShare = bm(tc.oldCost)
			if err := env.lotRepo.Update(t.Context(), lot); err != nil {
				t.Fatal(err)
			}
			row = editBuy(t, env, row, acct.ID, sec.ID, d, "6000000", tc.price)
			assertLotOf(t, env, row, tc.newShares)
		})
	}
}

// Each average cost is the total ÷ the shares, right to the 16 places that a
// quotient keeps. A product with a rounded 1 ÷ shares lost a digit of it for
// each digit of the share count.
func TestAverageCost_IsTheDirectQuotient_Property(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(9, 0x415647))
	limit := big.NewRat(1, 10_000_000_000_000_000)
	for range 5000 {
		shares := types.NewQuantityFromDecimal(units(1 + rng.Int64N(1_000_000_000_000_000)>>rng.IntN(40)))
		total := types.NewMoneyFromDecimal(alpacadecimal.New(1+rng.Int64N(1_000_000_000_000), -4))
		exact := new(big.Rat).Quo(ratOf(t, total.Decimal()), ratOf(t, shares.Decimal()))
		row := &Transaction{Type: TransactionTypeTransferShares, TotalAmount: total, Shares: types.NullableQuantity{Quantity: shares, Valid: true}}

		walked := &Position{}
		applyShareTransaction(walked, row)
		added := &Position{}
		if err := added.AddShares(shares, total.Quo(shares.Decimal())); err != nil {
			t.Fatal(err)
		}
		for name, got := range map[string]types.Money{
			"Quo":                     total.Quo(shares.Decimal()),
			"costPerShareOf":          costPerShareOf(row),
			"backfillTransferInPrice": backfillTransferInPrice(row),
		} {
			diff := new(big.Rat).Sub(ratOf(t, got.Decimal()), exact)
			if diff.Abs(diff).Cmp(limit) > 0 {
				t.Fatalf("%s: %s ÷ %s = %s, off by %s", name, total, shares, got, diff.FloatString(20))
			}
		}
		// A position multiplies the cost by the shares and divides again, so
		// one purchase keeps its cost.
		for name, pos := range map[string]*Position{"applyShareTransaction": walked, "AddShares": added} {
			diff := new(big.Rat).Sub(ratOf(t, pos.AverageCostPerShare.Decimal()), exact)
			if diff.Abs(diff).Cmp(new(big.Rat).Mul(limit, big.NewRat(2, 1))) > 0 {
				t.Fatalf("%s: %s ÷ %s = %s, off by %s", name, total, shares, pos.AverageCostPerShare, diff.FloatString(20))
			}
		}
	}
}

// The holdings list shows the cost that the user paid also for a holding of
// millions of shares: 1 ÷ 3,000,001 keeps 10 digits.
func TestGetHoldings_AverageCostOfManyShares(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t, "MANY")
	for _, trackLots := range []bool{true, false} {
		acct := f.account(t, map[bool]string{true: "Lots", false: "Plain"}[trackLots], trackLots)
		f.buy(t, acct, day(time.March, 1), "3000001", "1234.5678")
		for _, on := range []types.Date{day(time.March, 2), types.Today()} {
			holdings, err := f.env.valSvc.GetHoldings(t.Context(), acct.ID, on, ValuationOptions{})
			if err != nil || len(holdings) != 1 {
				t.Fatalf("GetHoldings() = %v, %v; want one", holdings, err)
			}
			if got := holdings[0].AvgCost; !got.Equal(bm("1234.5678")) {
				t.Errorf("%s on %s: AvgCost = %s, want 1234.5678", acct.Name, on, got)
			}
		}
	}
}

// No code of the package multiplies by a reciprocal, or makes a split ratio a
// float64. The rounding of either shows only on some values, so a test of one
// path does not see it on another.
func TestGuard_NoReciprocalMath(t *testing.T) {
	t.Parallel()
	reciprocal := regexp.MustCompile(`(NewFromInt\(1\)|\bone)\.Div(Round)?\(|float64\(\w+\.(Numerator|Denominator)\)`)
	if !reciprocal.MatchString("total.Mul(alpacadecimal.NewFromInt(1).Div(n))") || !reciprocal.MatchString("cost.Mul(one.Div(n))") ||
		!reciprocal.MatchString("float64(sp.Numerator)") {
		t.Fatal("the pattern does not find a reciprocal")
	}
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		name := file.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(src), "\n") {
			if reciprocal.MatchString(line) {
				t.Errorf("%s:%d: divide by the value itself (types.Money.Quo, SplitParams.ScaleShares): %s", name, i+1, strings.TrimSpace(line))
			}
		}
	}
}
