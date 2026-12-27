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
				if !q.Equal(storedShares(ratio.ScaleShares(taken[i]))) {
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

	ca, err := env.caSvc.Split(t.Context(), sec, day(time.June, 4), SplitParams{Numerator: 1, Denominator: 5})
	if err != nil {
		t.Fatalf("second Split() error = %v", err)
	}
	assertLotOf(t, env, tiny, "0.00000001 of 0.00000001 @ 50000.0000")
	if err := env.caSvc.DeleteAction(t.Context(), ca.ID); err != nil {
		t.Fatalf("DeleteAction() error = %v", err)
	}
	assertLotOf(t, env, tiny, "0.00000005 of 0.00000005 @ 10000.0000")

	p := bm("1100")
	if _, err := env.invSvc.Sell(t.Context(), acct, sec, day(time.July, 1), bq("1.00000005"), nil, &p, types.ZeroMoney, "", nil); err != nil {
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
	ca, err := env.caSvc.Split(t.Context(), sec, day(time.June, 3), SplitParams{Numerator: 1, Denominator: 10})
	if err != nil {
		t.Fatalf("Split() error = %v", err)
	}
	assertLot(t, env, lot.ID, "0.00000001", "0.1", false)
	assertLotBalances(t, env, lot.ID)
	if err := env.caSvc.DeleteAction(t.Context(), ca.ID); err != nil {
		t.Fatalf("DeleteAction() error = %v", err)
	}
	assertLot(t, env, lot.ID, "0.0000001", "1", false)
	healAll(t, env)
	assertLot(t, env, lot.ID, "0.0000001", "1", false)

	for _, sell := range sells {
		if err := env.invSvc.DeleteTransaction(t.Context(), sell.ID); err != nil {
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
		if err := env.invSvc.DeleteTransaction(t.Context(), []*Transaction{first, second}[i].ID); err != nil {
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
	n, err := env.caSvc.CatchUpSplitsForTransaction(t.Context(), txn.ID)
	if err != nil || n != 2 {
		t.Fatalf("CatchUpSplitsForTransaction() = %d, %v; want 2", n, err)
	}
	assertLotOf(t, env, txn, "0.00000001 of 0.00000001 @ 20000.0000")

	// An edit to other tiny shares gives such a lot too.
	txn = editBuy(t, env, txn, acct, sec, day(time.March, 1), "0.00000003", "1000")
	assertLotOf(t, env, txn, "0.00000001 of 0.00000001 @ 20000.0000")

	// So does an edit of a row whose lot has a ratio that split-lot gave it.
	other := enterBuy(t, env, acct, sec, day(time.March, 2), "10", "1000")
	lot, err := env.lotRepo.GetBySourceTransaction(t.Context(), other.ID)
	if err != nil {
		t.Fatalf("GetBySourceTransaction() error = %v", err)
	}
	if _, err := env.caSvc.SplitLot(t.Context(), lot.ID, SplitParams{Numerator: 1, Denominator: 100}); err != nil {
		t.Fatalf("SplitLot() error = %v", err)
	}
	other = editBuy(t, env, other, acct, sec, day(time.March, 2), "0.00000003", "1000")
	assertLotOf(t, env, other, "0.00000001 of 0.00000001 @ 100000.0000")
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
			assertStoredPosition(t, env, plain, sec, "0.00000001", "1000")
			var err error
			if action == "merger" {
				_, err = env.caSvc.Merger(t.Context(), sec, target, day(time.July, 1), MergerParams{ExchangeRatio: paramDec("0.1")})
			} else {
				_, err = env.caSvc.SpinOff(t.Context(), sec, target, day(time.July, 1), SpinOffParams{ShareRatio: 0.1, ParentAllocationPct: 80}, bm("20"))
			}
			if err != nil {
				t.Fatalf("%s error = %v", action, err)
			}
			if action == "merger" {
				assertStoredPosition(t, env, plain, target, "0.00000001", "10000")
				healAll(t, env)
				assertStoredPosition(t, env, plain, target, "0.00000001", "10000")
			}
			lots, err := env.lotRepo.ListAllByAccount(t.Context(), acct)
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

// assertStoredPosition checks the stored position of an account without lots.
func assertStoredPosition(t *testing.T, env *testCAServiceEnv, acct, sec types.ID, shares, avg string) {
	t.Helper()
	pos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), acct, sec)
	if err != nil {
		t.Fatalf("GetByAccountAndSecurity() error = %v", err)
	}
	if !pos.Shares.Equal(bq(shares)) || !pos.AverageCostPerShare.Equal(bm(avg)) {
		t.Errorf("position = %s @ %s, want %s @ %s", pos.Shares, pos.AverageCostPerShare, shares, avg)
	}
}

// A position without lots that a split rounds to 0 shares keeps the smallest
// count and its cost. It was deleted. The replay keeps the exact count, so
// the reversal, and a split back, give the shares of the ledger.
func TestSplit_TinyPositionStays(t *testing.T) {
	t.Parallel()
	env := createCATestEnv(t)
	acct := createInvAccount(t, env.accountRepo, "Birch Savings Plan").ID
	sec := createSec(t, env.secRepo, "ACME").ID
	enterBuy(t, env, acct, sec, day(time.March, 1), "0.00000004", "100")
	ca, err := env.caSvc.Split(t.Context(), sec, day(time.June, 3), SplitParams{Numerator: 1, Denominator: 10})
	if err != nil {
		t.Fatalf("Split() error = %v", err)
	}
	check := func(shares, avg string) {
		t.Helper()
		assertStoredPosition(t, env, acct, sec, shares, avg)
		healAll(t, env)
		assertStoredPosition(t, env, acct, sec, shares, avg)
		held, err := sharesHeldOn(t.Context(), env.invRepo, env.caRepo, acct, sec, day(time.December, 1))
		if err != nil || !held.Equal(bq(shares)) {
			t.Errorf("sharesHeldOn() = %s, %v; want %s", held, err, shares)
		}
	}
	check("0.00000001", "1000")
	if err := env.caSvc.DeleteAction(t.Context(), ca.ID); err != nil {
		t.Fatalf("DeleteAction() error = %v", err)
	}
	check("0.00000004", "100")
	runSplit(t, env, sec, day(time.June, 3), 1, 10)
	runSplit(t, env, sec, day(time.June, 4), 10, 1)
	check("0.00000004", "100")
	runSplit(t, env, sec, day(time.June, 5), 1, 10)
	check("0.00000001", "1000")

	// The one stored share can be sold, once, and nothing stays.
	p := bm("1000")
	sell := func() error {
		_, err := env.invSvc.Sell(t.Context(), acct, sec, day(time.July, 1), bq("0.00000001"), nil, &p, types.ZeroMoney, "", nil)
		return err
	}
	if err := sell(); err != nil {
		t.Fatalf("Sell() error = %v", err)
	}
	if err := sell(); err == nil {
		t.Error("a second Sell() of the same share was accepted")
	}
	runSplit(t, env, sec, day(time.August, 3), 10, 1)
	rows, err := env.positionRepo.ListByAccount(t.Context(), acct, false)
	if err != nil || len(rows) != 0 {
		t.Errorf("positions after the sale = %d, %v; want none", len(rows), err)
	}
}

// A position that no replay rebuilds follows the same rule, in steps.
func TestSplit_TinyUnreplayablePositionStays(t *testing.T) {
	t.Parallel()
	env := createCATestEnv(t)
	acct, err := env.accountRepo.GetByID(t.Context(), createInvAccount(t, env.accountRepo, "Birch Savings Plan").ID)
	if err != nil {
		t.Fatalf("GetByID() error = %v", err)
	}
	sec := createSec(t, env.secRepo, "ACME").ID
	enterBuy(t, env, acct.ID, sec, day(time.March, 1), "0.00000004", "100")
	if err := env.caSvc.scaleUnreplayablePosition(t.Context(), acct, sec, day(time.June, 3), SplitParams{Numerator: 1, Denominator: 10}); err != nil {
		t.Fatalf("scaleUnreplayablePosition() error = %v", err)
	}
	assertStoredPosition(t, env, acct.ID, sec, "0.00000001", "400") // the same cost
}

// Each path that takes shares from named lots checks the shares as the columns
// keep them. A refused row writes nothing.
func TestLotAllocations_AsStored(t *testing.T) {
	t.Parallel()
	d, sold, p := day(time.March, 1), day(time.April, 1), bm("150")
	type path struct {
		name  string
		write func(env *testCAServiceEnv, acct, dest, sec types.ID, q types.Quantity, a []SellLotAllocation) (types.ID, error)
		edit  func(env *testCAServiceEnv, id, acct, dest, sec types.ID, q types.Quantity, a []SellLotAllocation) error
	}
	paths := []path{
		{"sell", func(env *testCAServiceEnv, acct, _, sec types.ID, q types.Quantity, a []SellLotAllocation) (types.ID, error) {
			txn, err := env.invSvc.Sell(t.Context(), acct, sec, sold, q, nil, &p, types.ZeroMoney, "", a)
			if err != nil {
				return types.ID{}, err
			}
			return txn.ID, nil
		}, func(env *testCAServiceEnv, id, acct, _, sec types.ID, q types.Quantity, a []SellLotAllocation) error {
			_, err := env.editSvc.UpdateSell(t.Context(), id, acct, sec, sold, q, nil, &p, types.ZeroMoney, "", a)
			return err
		}},
		{"fee liquidation", func(env *testCAServiceEnv, acct, _, sec types.ID, q types.Quantity, a []SellLotAllocation) (types.ID, error) {
			txn, err := env.invSvc.FeeLiquidation(t.Context(), acct, sec, sold, q, nil, &p, types.ZeroMoney, "", a)
			if err != nil {
				return types.ID{}, err
			}
			return txn.ID, nil
		}, func(env *testCAServiceEnv, id, acct, _, sec types.ID, q types.Quantity, a []SellLotAllocation) error {
			_, err := env.editSvc.UpdateFeeLiquidation(t.Context(), id, acct, sec, sold, q, nil, &p, types.ZeroMoney, "", a)
			return err
		}},
		{"transfer", func(env *testCAServiceEnv, acct, dest, sec types.ID, q types.Quantity, a []SellLotAllocation) (types.ID, error) {
			res, err := env.invSvc.TransferShares(t.Context(), acct, dest, sec, sold, q, "", a)
			if err != nil {
				return types.ID{}, err
			}
			return res.SourceTransaction.ID, nil
		}, func(env *testCAServiceEnv, id, acct, dest, sec types.ID, q types.Quantity, a []SellLotAllocation) error {
			_, err := env.editSvc.UpdateTransferShares(t.Context(), id, acct, dest, sold, sec, q, "", a)
			return err
		}},
	}
	for _, pa := range paths {
		t.Run(pa.name, func(t *testing.T) {
			t.Parallel()
			env, acct, sec := basisEnv(t)
			dest := createLotTrackingAccount(t, env.accountRepo, "Cedar Retirement IRA").ID
			one := basisBuy(t, env, acct, sec, d, bq("10"), bm("100"))
			two := basisBuy(t, env, acct, sec, d, bq("10"), bm("100"))
			split := func(a, b string) []SellLotAllocation {
				return []SellLotAllocation{{LotID: one.ID, Shares: bq(a)}, {LotID: two.ID, Shares: bq(b)}}
			}
			id, err := pa.write(env, acct, dest, sec, bq("2"), split("1", "1"))
			if err != nil {
				t.Fatalf("the first row: error = %v", err)
			}
			for _, tc := range []struct{ total, a, b, want string }{
				{"1", "0.999999996", "0.000000004", "lot " + two.ID.String() + " allocation: shares must be at least 0.00000001"},
				{"0.5", "0.123456785", "0.376543215", "0.50000001"}, // each part rounds up
			} {
				before := investmentTables(t, env)
				if _, err := pa.write(env, acct, dest, sec, bq(tc.total), split(tc.a, tc.b)); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("new row of %s + %s: error = %v, want %q", tc.a, tc.b, err, tc.want)
				}
				if err := pa.edit(env, id, acct, dest, sec, bq(tc.total), split(tc.a, tc.b)); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("edit to %s + %s: error = %v, want %q", tc.a, tc.b, err, tc.want)
				}
				if after := investmentTables(t, env); after != before {
					t.Errorf("%s + %s: a refused row wrote to the tables\nbefore:\n%s\nafter:\n%s", tc.a, tc.b, before, after)
				}
			}

			// One lot for a count with more places than the columns keep, as
			// the CLI gives for --lot <lot-id>, and the same with no lot named.
			for _, a := range [][]SellLotAllocation{{{LotID: one.ID, Shares: bq("1.000000005")}}, nil} {
				if _, err := pa.write(env, acct, dest, sec, bq("1.000000005"), a); err != nil {
					t.Fatalf("row of 1.000000005 shares: error = %v", err)
				}
				assertLotBalances(t, env, one.ID, two.ID)
			}
			// What would leave less than half a stored share takes all of the lot.
			lot, err := env.lotRepo.GetByID(t.Context(), two.ID)
			if err != nil {
				t.Fatalf("GetByID() error = %v", err)
			}
			nearlyAll := lot.Shares.Sub(bq("0.000000004"))
			if _, err := pa.write(env, acct, dest, sec, nearlyAll, []SellLotAllocation{{LotID: two.ID, Shares: nearlyAll}}); err != nil {
				t.Fatalf("row of %s shares: error = %v", nearlyAll, err)
			}
			assertLot(t, env, two.ID, "0", "10", true)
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
		"buy": func(q types.Quantity) error {
			_, err := env.invSvc.Buy(t.Context(), acct, sec, d, q, nil, &p, none, "")
			return err
		},
		"reinvest": func(q types.Quantity) error {
			_, err := env.invSvc.ReinvestDividend(t.Context(), acct, sec, d, q, nil, &p, "")
			return err
		},
		"sell": func(q types.Quantity) error {
			_, err := env.invSvc.Sell(t.Context(), acct, sec, d, q, nil, &p, none, "", nil)
			return err
		},
		"transfer": func(q types.Quantity) error {
			_, err := env.invSvc.TransferShares(t.Context(), acct, dest, sec, d, q, "", nil)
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
