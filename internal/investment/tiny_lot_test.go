package investment

import (
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/types"
)

// A lot of a few hundred-millionths of a share that a split rounds to 0 shares
// (LOW-10).

func sharesOfUnits(n int64) types.Quantity { return types.NewQuantityFromDecimal(units(n)) }

// After any splits and reversals, a lot holds original − Σ taken, and no count
// above 0 becomes 0. What is left is the exact result, rounded once.
func TestScaleLotShares_Property(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(10, 0x4c4f57))
	raised, tookDifference := 0, 0
	for range 20000 {
		// Mostly dust, and some whole counts.
		count := func() int64 { return 1 + rng.Int64N(1+(int64(20_000_000_000)>>rng.IntN(35))) }
		left := sharesOfUnits(count())
		if rng.IntN(4) == 0 {
			left = types.ZeroQuantity // a closed lot
		}
		original := left
		var taken []types.Quantity
		for range rng.IntN(5) {
			q := sharesOfUnits(count())
			taken, original = append(taken, q), original.Add(q)
		}
		if original.IsZero() {
			continue
		}
		sp := SplitParams{Numerator: 1 + rng.IntN(20), Denominator: 1 + rng.IntN(20)}
		for _, ratio := range []SplitParams{sp, sp.inverse(), sp} {
			o, l, tk := scaleLotShares(original, left, taken, ratio)
			sum := l
			for i, q := range tk {
				sum = sum.Add(q)
				if !q.IsPositive() {
					t.Fatalf("%s: junction of %s became %s", ratio.RatioString(), taken[i], q)
				}
				if !q.Equal(storedLotShares(ratio.ScaleShares(taken[i]))) {
					tookDifference++
				}
			}
			if !sum.Equal(o) {
				t.Fatalf("%s: %s left + %v taken = %s, want the original %s", ratio.RatioString(), l, tk, sum, o)
			}
			want := roundShares(ratio.ScaleShares(left))
			if left.IsPositive() && want.IsZero() {
				want = sharesOfUnits(1)
				raised++
			}
			if !l.Equal(want) {
				t.Fatalf("%s: %s left became %s, want %s", ratio.RatioString(), left, l, want)
			}
			most := roundShares(ratio.ScaleShares(original)).Add(sharesOfUnits(int64(len(tk) + 1)))
			if o.Cmp(roundShares(ratio.ScaleShares(original))) < 0 || o.Cmp(most) > 0 {
				t.Fatalf("%s: original %s became %s", ratio.RatioString(), original, o)
			}
			original, left, taken = o, l, tk
		}
	}
	if raised < 100 || tookDifference < 100 {
		t.Errorf("cases that rounded to 0 = %d, junctions that took the difference = %d; want 100 or more of each", raised, tookDifference)
	}
}

// A lot that did not balance before a split is not repaired by it.
func TestScaleLotShares_UnbalancedLot(t *testing.T) {
	t.Parallel()
	o, l, tk := scaleLotShares(bq("10"), bq("3"), []types.Quantity{bq("4")}, SplitParams{Numerator: 2, Denominator: 1})
	if !o.Equal(bq("20")) || !l.Equal(bq("6")) || !tk[0].Equal(bq("8")) {
		t.Errorf("scaleLotShares() = %s, %s, %v; want 20, 6, [8]", o, l, tk)
	}
}

// The split keeps the lot open with the smallest share count, and a second
// split, its reversal, a FIFO sale and the heal work on it.
func TestSplit_TinyLotStaysOpen(t *testing.T) {
	t.Parallel()
	d := day(time.March, 1)
	env, acct, sec := basisEnv(t)
	tiny := enterBuy(t, env, acct, sec, d, "0.00000004", "1000")
	whole := enterBuy(t, env, acct, sec, d, "10", "100")
	runSplit(t, env, sec, day(time.June, 3), 1, 10)
	assertLotOf(t, env, tiny, "0.00000001 of 0.00000001 @ 10000.0000")
	assertLotOf(t, env, whole, "1 of 1 @ 1000.0000")

	// An edit of the memo keeps the lot of the row after the split.
	tiny = editBuy(t, env, tiny, acct, sec, d, "0.00000004", "1000")
	assertLotOf(t, env, tiny, "0.00000001 of 0.00000001 @ 10000.0000")

	ca, err := env.caSvc.Split(sec, day(time.June, 4), SplitParams{Numerator: 1, Denominator: 5})
	if err != nil {
		t.Fatalf("second Split() error = %v", err)
	}
	assertLotOf(t, env, tiny, "0.00000001 of 0.00000001 @ 50000.0000")
	if err := env.caSvc.DeleteAction(ca.ID); err != nil {
		t.Fatalf("DeleteAction() error = %v", err)
	}
	assertLotOf(t, env, tiny, "0.00000005 of 0.00000005 @ 10000.0000")

	p := bm("1100")
	if _, err := env.invSvc.Sell(acct, sec, day(time.July, 1), bq("1.00000005"), nil, &p, types.ZeroMoney, "", nil); err != nil {
		t.Fatalf("FIFO Sell() error = %v", err)
	}
	assertLotOf(t, env, tiny, "0 of 0.00000005 @ 10000.0000")
	assertLotOf(t, env, whole, "0 of 1 @ 1000.0000")
	healAll(t, env)
}

// The dust that sells left in a lot stays too. Each count of this lot rounded
// by itself gave more than the lot opened with, and the heal then failed when
// the split was reversed.
func TestSplit_TinyRestOfASoldLot(t *testing.T) {
	t.Parallel()
	env, acct, sec := basisEnv(t)
	lot := basisBuy(t, env, acct, sec, day(time.March, 1), bq("1"), bm("100"))
	var sells []*Transaction
	for i, q := range []string{"0.33333335", "0.33333335", "0.33333329"} {
		sells = append(sells, basisSell(t, env, acct, sec, day(time.March, 2+i), lot.ID, bq(q), bm("150")))
	}
	assertLot(t, env, lot.ID, "0.00000001", "1", false)
	ca, err := env.caSvc.Split(sec, day(time.June, 3), SplitParams{Numerator: 1, Denominator: 10})
	if err != nil {
		t.Fatalf("Split() error = %v", err)
	}
	assertLot(t, env, lot.ID, "0.00000001", "0.1", false)
	assertLotBalances(t, env, lot.ID)
	if err := env.caSvc.DeleteAction(ca.ID); err != nil {
		t.Fatalf("DeleteAction() error = %v", err)
	}
	assertLot(t, env, lot.ID, "0.0000001", "1", false)
	healAll(t, env)
	assertLot(t, env, lot.ID, "0.0000001", "1", false)

	for _, sell := range sells {
		if err := env.invSvc.DeleteTransaction(sell.ID); err != nil {
			t.Fatalf("DeleteTransaction() error = %v", err)
		}
	}
	assertLot(t, env, lot.ID, "1", "1", false)
}

// Two sells closed a tiny lot before the split. The delete of each one opens
// the lot again with shares, and the split is applied once.
func TestDeleteSell_TinyClosedLotAfterASplit(t *testing.T) {
	t.Parallel()
	env, acct, sec := basisEnv(t)
	lot := basisBuy(t, env, acct, sec, day(time.March, 1), bq("0.00000004"), bm("100"))
	first := basisSell(t, env, acct, sec, day(time.March, 2), lot.ID, bq("0.00000002"), bm("150"))
	second := basisSell(t, env, acct, sec, day(time.March, 3), lot.ID, bq("0.00000002"), bm("150"))
	runSplit(t, env, sec, day(time.June, 3), 1, 10)
	assertLot(t, env, lot.ID, "0", "0.00000004", true)
	for i, want := range []string{"0.00000001", "0.00000002"} {
		if err := env.invSvc.DeleteTransaction([]*Transaction{first, second}[i].ID); err != nil {
			t.Fatalf("DeleteTransaction() error = %v", err)
		}
		assertLot(t, env, lot.ID, want, "0.00000002", false)
		assertLotCost(t, env, lot.ID, "1000")
		assertLotBalances(t, env, lot.ID)
	}
}

// split-lot and the catch-up of a late buy give the lot of the split too.
func TestSplitLot_TinyLot(t *testing.T) {
	t.Parallel()
	env, acct, sec := basisEnv(t)
	runSplit(t, env, sec, day(time.June, 3), 1, 2)
	runSplit(t, env, sec, day(time.September, 2), 1, 10)
	txn := enterBuy(t, env, acct, sec, day(time.March, 1), "0.00000005", "1000")
	n, err := env.caSvc.CatchUpSplitsForTransaction(txn.ID)
	if err != nil || n != 2 {
		t.Fatalf("CatchUpSplitsForTransaction() = %d, %v; want 2", n, err)
	}
	assertLotOf(t, env, txn, "0.00000001 of 0.00000001 @ 20000.0000")

	// An edit to other tiny shares gives such a lot too.
	txn = editBuy(t, env, txn, acct, sec, day(time.March, 1), "0.00000003", "1000")
	assertLotOf(t, env, txn, "0.00000001 of 0.00000001 @ 20000.0000")
}

// A merger and a spin-off run on a lot that a split left with the smallest
// share count, and leave no open lot of 0 shares.
func TestTinyLot_MergerAndSpinOff(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"merger", "spin-off"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			env, acct, sec := basisEnv(t)
			target := createSec(t, env.secRepo, "UMBR").ID
			plain := createInvAccount(t, env.accountRepo, "Birch Savings Plan").ID
			enterBuy(t, env, plain, sec, day(time.March, 1), "0.00000004", "100")
			enterBuy(t, env, acct, sec, day(time.March, 1), "0.00000004", "100")
			enterBuy(t, env, acct, sec, day(time.March, 1), "10", "100")
			runSplit(t, env, sec, day(time.June, 3), 1, 10)
			var err error
			if action == "merger" {
				_, err = env.caSvc.Merger(sec, target, day(time.July, 1), MergerParams{ExchangeRatio: paramDec("0.1")})
			} else {
				_, err = env.caSvc.SpinOff(sec, target, day(time.July, 1), SpinOffParams{ShareRatio: 0.1, ParentAllocationPct: 80}, bm("20"))
			}
			if err != nil {
				t.Fatalf("%s error = %v", action, err)
			}
			lots, err := env.lotRepo.ListAllByAccount(acct)
			if err != nil {
				t.Fatalf("ListAllByAccount() error = %v", err)
			}
			for _, l := range lots {
				if !l.Closed && !l.Shares.IsPositive() {
					t.Errorf("open lot %s has %s shares", l.ID, l.Shares)
				}
			}
		})
	}
}

// Shares that round to 0 are refused at entry: a buy of them opened a lot of
// 0 shares.
func TestShareCountsThatRoundToZeroAreRefused(t *testing.T) {
	t.Parallel()
	env, acct, sec := basisEnv(t)
	dest := createLotTrackingAccount(t, env.accountRepo, "Cedar Retirement IRA").ID
	d, p, none := day(time.March, 1), bm("100"), types.ZeroMoney
	enterBuy(t, env, acct, sec, d, "10", "100")
	before := investmentTables(t, env)
	writes := map[string]func(q types.Quantity) error{
		"buy": func(q types.Quantity) error { _, err := env.invSvc.Buy(acct, sec, d, q, nil, &p, none, ""); return err },
		"reinvest": func(q types.Quantity) error {
			_, err := env.invSvc.ReinvestDividend(acct, sec, d, q, nil, &p, "")
			return err
		},
		"sell": func(q types.Quantity) error {
			_, err := env.invSvc.Sell(acct, sec, d, q, nil, &p, none, "", nil)
			return err
		},
		"transfer": func(q types.Quantity) error {
			_, err := env.invSvc.TransferShares(acct, dest, sec, d, q, "", nil)
			return err
		},
	}
	for name, write := range writes {
		if err := write(bq("0.000000004")); err == nil || !strings.Contains(err.Error(), "at least 0.00000001") {
			t.Errorf("%s of 0.000000004 shares: error = %v, want a refusal that names the smallest count", name, err)
		}
	}
	if after := investmentTables(t, env); after != before {
		t.Errorf("a refused row wrote to the tables\nbefore:\n%s\nafter:\n%s", before, after)
	}
	delete(writes, "transfer") // refused here for its cost basis of $0
	for name, write := range writes {
		if err := write(bq("0.000000005")); err != nil {
			t.Errorf("%s of 0.000000005 shares: error = %v", name, err)
		}
	}
}

// The message names each type that can be reversed (LOW-07).
func TestUnsupportedReversalError_Text(t *testing.T) {
	t.Parallel()
	got := (&UnsupportedReversalError{ActionType: ActionTypeMerger}).Error()
	if want := "cannot reverse a merger: only splits, reverse splits and spin-offs can be reversed"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}
