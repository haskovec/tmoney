package investment

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/alpacahq/alpacadecimal"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/types"
)

// HIGH-47: a split divides the stored prices and the lots once, when it runs.
// A trade written after it for a date before it stored its price undivided,
// and an edit of such a row opened its lot again without the split.

func runSplit(t *testing.T, env *testCAServiceEnv, sec types.ID, date types.Date, n, d int) {
	t.Helper()
	if _, err := env.caSvc.Split(sec, date, SplitParams{Numerator: n, Denominator: d}); err != nil {
		t.Fatalf("Split(%d:%d on %s) error = %v", n, d, date, err)
	}
}

// storedPrice returns the stored price on a date, or "none".
func storedPrice(t *testing.T, env *testCAServiceEnv, sec types.ID, date types.Date) string {
	t.Helper()
	p, err := env.priceRepo.GetBySecurityAndDate(sec, date)
	if _, missing := errors.AsType[*dberrors.NotFoundError](err); missing {
		return "none"
	}
	if err != nil {
		t.Fatalf("GetBySecurityAndDate() error = %v", err)
	}
	return perShareText(p.Price.Decimal())
}

// perShareText is d at the places that a per-share column keeps
// (types.PerSharePlaces), with the zeros after the 4th place cut, so a value
// with 4 places or fewer reads as it did when the columns kept 4.
func perShareText(d alpacadecimal.Decimal) string {
	s := d.StringFixed(types.PerSharePlaces)
	for strings.HasSuffix(s, "0") && len(s)-strings.IndexByte(s, '.') > 5 {
		s = s[:len(s)-1]
	}
	return s
}

func assertStoredPrice(t *testing.T, env *testCAServiceEnv, sec types.ID, date types.Date, want string) {
	t.Helper()
	if got := storedPrice(t, env, sec, date); got != want {
		t.Errorf("stored price on %s = %s, want %s", date, got, want)
	}
}

// lotOf describes the one lot that a row opened.
func lotOf(t *testing.T, env *testCAServiceEnv, row *Transaction) string {
	t.Helper()
	lots, err := env.lotRepo.ListBySourceTransaction(row.ID)
	if err != nil {
		t.Fatalf("ListBySourceTransaction() error = %v", err)
	}
	if len(lots) != 1 {
		return fmt.Sprintf("%d lots", len(lots))
	}
	l := lots[0]
	return fmt.Sprintf("%s of %s @ %s", l.Shares, l.OriginalShares, perShareText(l.CostPerShare.Decimal()))
}

func assertLotOf(t *testing.T, env *testCAServiceEnv, row *Transaction, want string) {
	t.Helper()
	if got := lotOf(t, env, row); got != want {
		t.Errorf("lot = %s, want %s", got, want)
	}
}

func enterBuy(t *testing.T, env *testCAServiceEnv, acct, sec types.ID, date types.Date, shares, price string) *Transaction {
	t.Helper()
	p := bm(price)
	txn, err := env.invSvc.Buy(acct, sec, date, bq(shares), nil, &p, types.ZeroMoney, "")
	if err != nil {
		t.Fatalf("Buy(%s @ %s on %s) error = %v", shares, price, date, err)
	}
	return txn
}

func editBuy(t *testing.T, env *testCAServiceEnv, old *Transaction, acct, sec types.ID, date types.Date, shares, price string) *Transaction {
	t.Helper()
	p := bm(price)
	txn, err := env.editSvc.UpdateBuy(old.ID, acct, sec, date, bq(shares), nil, &p, types.ZeroMoney, "edited")
	if err != nil {
		t.Fatalf("UpdateBuy(%s @ %s on %s) error = %v", shares, price, date, err)
	}
	return txn
}

// A trade written after a split stores its price in the units of today when
// it is dated on or before the split.
func TestAutoPrice_TradeWrittenAfterASplit(t *testing.T) {
	t.Parallel()
	split := day(time.June, 3)
	for _, tc := range []struct {
		name     string
		n, d     int
		date     types.Date
		price    string
		want     string
		wantSell string // a sell the day after date, at the same price
	}{
		{"before 2:1", 2, 1, day(time.March, 1), "100", "50.0000", "50.0000"},
		{"on the day before", 2, 1, day(time.June, 2), "100", "50.0000", "50.0000"},
		{"on the split date", 2, 1, split, "100", "50.0000", "100.0000"},
		{"after", 2, 1, day(time.June, 4), "50", "50.0000", "50.0000"},
		{"reverse 1:10", 1, 10, day(time.March, 1), "1.25", "12.5000", "12.5000"},
		{"3:1 rounds", 3, 1, day(time.March, 1), "100", "33.33333333", "33.33333333"},
		// At 4 places the price was 0.0002 before the split, and 0.0001 after.
		{"sub-cent before 2:1", 2, 1, day(time.March, 1), "0.00015", "0.000075", "0.000075"},
		{"rounds to $0 before the split, as the column does", 1, 10, day(time.March, 1), "0.000000004", "none", "none"},
		{"rounds to $0 after the split", 10, 1, day(time.March, 1), "0.00000004", "none", "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := createCATestEnv(t)
			acct := createInvAccount(t, env.accountRepo, "Maple Invest Brokerage").ID
			sec := createSec(t, env.secRepo, "ACME").ID
			enterBuy(t, env, acct, sec, day(time.January, 2), "1000", "10")
			runSplit(t, env, sec, split, tc.n, tc.d)

			p := bm(tc.price)
			if p.Decimal().Round(types.PerSharePlaces).Sign() > 0 { // a buy below that is refused
				enterBuy(t, env, acct, sec, tc.date, "1", tc.price)
				assertStoredPrice(t, env, sec, tc.date, tc.want)
			}
			next := types.Date(tc.date.Time().AddDate(0, 0, 1))
			if _, err := env.invSvc.Sell(acct, sec, next, bq("1"), nil, &p, types.ZeroMoney, "", nil); err != nil {
				t.Fatalf("Sell() error = %v", err)
			}
			assertStoredPrice(t, env, sec, next, tc.wantSell)
		})
	}
}

// Each split counts from its own date, and a split that ran later but is dated
// before the trade does not count.
func TestAutoPrice_SeveralSplits(t *testing.T) {
	t.Parallel()
	env := createCATestEnv(t)
	acct := createInvAccount(t, env.accountRepo, "Maple Invest Brokerage").ID
	sec := createSec(t, env.secRepo, "ACME").ID
	runSplit(t, env, sec, day(time.September, 2), 3, 1)
	runSplit(t, env, sec, day(time.March, 1), 2, 1) // back-dated
	for _, tc := range []struct {
		date types.Date
		want string
	}{
		{day(time.January, 2), "20.0000"}, // 120 / 3 / 2
		{day(time.June, 3), "40.0000"},    // 120 / 3
		{day(time.October, 1), "120.0000"},
	} {
		enterBuy(t, env, acct, sec, tc.date, "1", "120")
		assertStoredPrice(t, env, sec, tc.date, tc.want)
	}
}

// An edit that leaves the price alone, and a delete of one of two trades on a
// date, keep the stored price in the units of today.
func TestAutoPrice_EditAndDeleteAfterASplit(t *testing.T) {
	t.Parallel()
	env := createCATestEnv(t)
	acct := createInvAccount(t, env.accountRepo, "Maple Invest Brokerage").ID
	sec := createSec(t, env.secRepo, "ACME").ID
	d := day(time.March, 1)
	first := enterBuy(t, env, acct, sec, d, "10", "100")
	second := enterBuy(t, env, acct, sec, d, "10", "110")
	runSplit(t, env, sec, day(time.June, 3), 2, 1)
	assertStoredPrice(t, env, sec, d, "50.0000")

	first = editBuy(t, env, first, acct, sec, d, "10", "100")
	assertStoredPrice(t, env, sec, d, "50.0000")
	first = editBuy(t, env, first, acct, sec, d, "10", "104")
	assertStoredPrice(t, env, sec, d, "52.0000")
	if err := env.invSvc.DeleteTransaction(first.ID); err != nil {
		t.Fatalf("DeleteTransaction() error = %v", err)
	}
	assertStoredPrice(t, env, sec, d, "55.0000")
	if err := env.invSvc.DeleteTransaction(second.ID); err != nil {
		t.Fatalf("DeleteTransaction() error = %v", err)
	}
	assertStoredPrice(t, env, sec, d, "none")
}

// A price that a person entered is not a trade's, and stays.
func TestAutoPrice_ManualPriceBeforeASplitStays(t *testing.T) {
	t.Parallel()
	env := createCATestEnv(t)
	acct := createInvAccount(t, env.accountRepo, "Maple Invest Brokerage").ID
	sec := createSec(t, env.secRepo, "ACME").ID
	d := day(time.March, 1)
	runSplit(t, env, sec, day(time.June, 3), 2, 1)
	if err := env.priceRepo.Create(price.NewPrice(sec, d, bm("51"), price.SourceManual)); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	txn := enterBuy(t, env, acct, sec, d, "10", "100")
	assertStoredPrice(t, env, sec, d, "51.0000")
	editBuy(t, env, txn, acct, sec, d, "10", "104")
	assertStoredPrice(t, env, sec, d, "51.0000")
}

// A price that rounds to $0, at the places that security_prices keeps
// (types.PerSharePlaces) or after a split, is not stored, and refuses neither
// the spin-off that writes it nor the split that divides it. A spin-off is
// refused when its new security has a split dated after it (HIGH-17), so its
// price rounds to $0 only at those places.
func TestSplit_PriceThatRoundsToZero(t *testing.T) {
	t.Parallel()
	t.Run("spin-off", func(t *testing.T) {
		for _, p := range []string{"0.000000004", "0.000000001"} {
			env := createCATestEnv(t)
			acct := createInvAccount(t, env.accountRepo, "Maple Invest Brokerage").ID
			parent := createSec(t, env.secRepo, "ACME").ID
			child := createSec(t, env.secRepo, "ACMC").ID
			enterBuy(t, env, acct, parent, day(time.January, 2), "10.5", "100")
			spin := day(time.June, 3)
			if _, err := env.caSvc.SpinOff(parent, child, spin, SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}, bm(p)); err != nil {
				t.Fatalf("SpinOff() at %s error = %v", p, err)
			}
			assertStoredPrice(t, env, child, spin, "none")
			pos, err := env.positionRepo.GetByAccountAndSecurity(acct, child)
			if err != nil || !pos.Shares.Equal(bq("10")) {
				t.Errorf("position of the new security at %s = %v, %v; want 10 shares", p, pos, err)
			}
		}
	})
	t.Run("split", func(t *testing.T) {
		env := createCATestEnv(t)
		sec := createSec(t, env.secRepo, "ACME").ID
		dust, kept, after := day(time.March, 1), day(time.March, 2), day(time.July, 1)
		for d, p := range map[types.Date]string{dust: "0.00000004", kept: "0.00000005", after: "0.00000004"} {
			if err := env.priceRepo.Create(price.NewPrice(sec, d, bm(p), price.SourceManual)); err != nil {
				t.Fatalf("Create() error = %v", err)
			}
		}
		runSplit(t, env, sec, day(time.June, 3), 10, 1)
		assertStoredPrice(t, env, sec, dust, "none")
		assertStoredPrice(t, env, sec, kept, "0.00000001")
		assertStoredPrice(t, env, sec, after, "0.00000004")
	})
}

// An edit that would leave an open lot of no shares is refused: such a lot
// stops the next split of the security.
func TestEdit_LotSharesThatRoundToZero(t *testing.T) {
	t.Parallel()
	env, acct, sec := basisEnv(t)
	d := day(time.March, 1)
	txn := enterBuy(t, env, acct, sec, d, "1", "100")
	runSplit(t, env, sec, day(time.June, 3), 1, 10)
	before := investmentTables(t, env)
	p := bm("100")
	_, err := env.editSvc.UpdateBuy(txn.ID, acct, sec, d, bq("0.00000004"), nil, &p, types.ZeroMoney, "")
	assertRefusedUnchanged[*UnstorableLotSharesError](t, env, "an edit to a lot of no shares", err, before)
	txn = editBuy(t, env, txn, acct, sec, d, "0.00000005", "100")
	assertLotOf(t, env, txn, "0.00000001 of 0.00000001 @ 1000.0000")
	runSplit(t, env, sec, day(time.July, 1), 2, 1)
}

// --catch-up-splits gives a late buy the splits in the order they ran, so its
// lot is the one of a buy that was there before them.
func TestCatchUpSplits_InTheOrderTheyRan(t *testing.T) {
	t.Parallel()
	env, acct, sec := basisEnv(t)
	d := day(time.March, 1)
	early := enterBuy(t, env, acct, sec, d, "10", "100")
	runSplit(t, env, sec, day(time.September, 2), 3, 1)
	runSplit(t, env, sec, day(time.June, 3), 1, 3) // back-dated
	late := enterBuy(t, env, acct, sec, d, "10", "100")
	if n, err := env.caSvc.CatchUpSplitsForTransaction(late.ID); err != nil || n != 2 {
		t.Fatalf("CatchUpSplitsForTransaction() = %d, %v; want 2", n, err)
	}
	assertLotOf(t, env, early, "10 of 10 @ 99.99999999")
	assertLotOf(t, env, late, "10 of 10 @ 99.99999999")
}

// Two splits that ran at one moment go in the order of their IDs, as in the
// migrations.
func TestSplitsRun_OneMoment(t *testing.T) {
	t.Parallel()
	env := createCATestEnv(t)
	sec := createSec(t, env.secRepo, "ACME").ID
	runSplit(t, env, sec, day(time.September, 2), 3, 1)
	runSplit(t, env, sec, day(time.June, 3), 1, 3)
	if _, err := env.db.Conn().Exec(`UPDATE corporate_actions SET created_at = TIMESTAMP '2024-12-01 09:00:00'`); err != nil {
		t.Fatalf("UPDATE error = %v", err)
	}
	splits, err := splitsRun(env.caRepo, sec)
	if err != nil {
		t.Fatalf("splitsRun() error = %v", err)
	}
	if len(splits) != 2 || !splits[0].Date.Equal(day(time.September, 2)) {
		t.Errorf("splits = %v, want the one dated in September first", splits)
	}
}

// An edit of a row that opened a lot before a split keeps the split on the
// lot. The memo edit used to turn 20 shares at $50 back into 10 at $100.
func TestEdit_LotKeepsTheSplits(t *testing.T) {
	t.Parallel()
	d, split := day(time.March, 1), day(time.June, 3)
	t.Run("buy", func(t *testing.T) {
		env, acct, sec := basisEnv(t)
		txn := enterBuy(t, env, acct, sec, d, "10", "100")
		runSplit(t, env, sec, split, 2, 1)
		txn = editBuy(t, env, txn, acct, sec, d, "10", "100")
		assertLotOf(t, env, txn, "20 of 20 @ 50.0000")
		txn = editBuy(t, env, txn, acct, sec, d, "12", "90")
		assertLotOf(t, env, txn, "24 of 24 @ 45.0000")
		assertStoredPrice(t, env, sec, d, "45.0000")
		// The split date is before the split, and the day after is not.
		txn = editBuy(t, env, txn, acct, sec, split, "12", "90")
		assertLotOf(t, env, txn, "24 of 24 @ 45.0000")
		txn = editBuy(t, env, txn, acct, sec, day(time.June, 4), "24", "45")
		assertLotOf(t, env, txn, "24 of 24 @ 45.0000")
		txn = editBuy(t, env, txn, acct, sec, d, "12", "90")
		assertLotOf(t, env, txn, "24 of 24 @ 45.0000")
		// Another security has no split.
		other := createSec(t, env.secRepo, "UMBR").ID
		txn = editBuy(t, env, txn, acct, other, d, "12", "90")
		assertLotOf(t, env, txn, "12 of 12 @ 90.0000")
		txn = editBuy(t, env, txn, acct, sec, d, "12", "90")
		assertLotOf(t, env, txn, "24 of 24 @ 45.0000")
		assertStoredPrice(t, env, other, d, "none")
	})
	t.Run("reinvest", func(t *testing.T) {
		env, acct, sec := basisEnv(t)
		p := bm("100")
		txn, err := env.invSvc.ReinvestDividend(acct, sec, d, bq("1.5"), nil, &p, "")
		if err != nil {
			t.Fatalf("ReinvestDividend() error = %v", err)
		}
		runSplit(t, env, sec, split, 2, 1)
		if txn, err = env.editSvc.UpdateReinvestDividend(txn.ID, acct, sec, d, bq("1.5"), nil, &p, "edited"); err != nil {
			t.Fatalf("UpdateReinvestDividend() error = %v", err)
		}
		assertLotOf(t, env, txn, "3 of 3 @ 50.0000")
	})
	t.Run("dividend to buy", func(t *testing.T) {
		env, acct, sec := basisEnv(t)
		txn, err := env.invSvc.Dividend(acct, sec, d, bm("1000"), "")
		if err != nil {
			t.Fatalf("Dividend() error = %v", err)
		}
		runSplit(t, env, sec, split, 2, 1)
		txn = editBuy(t, env, txn, acct, sec, d, "10", "100")
		assertLotOf(t, env, txn, "20 of 20 @ 50.0000")
	})
	t.Run("account that does not track lots", func(t *testing.T) {
		env, acct, sec := basisEnv(t)
		plain := createInvAccount(t, env.accountRepo, "Cedar Retirement IRA").ID
		txn := enterBuy(t, env, plain, sec, d, "10", "100")
		runSplit(t, env, sec, split, 2, 1)
		txn = editBuy(t, env, txn, plain, sec, d, "10", "100")
		assertLotOf(t, env, txn, "0 lots")
		pos, err := env.positionRepo.GetByAccountAndSecurity(plain, sec)
		if err != nil {
			t.Fatalf("GetByAccountAndSecurity() error = %v", err)
		}
		if !pos.Shares.Equal(bq("20")) || !pos.AverageCostPerShare.Equal(bm("50")) {
			t.Errorf("position = %s @ %s, want 20 @ 50", pos.Shares, pos.AverageCostPerShare)
		}
		// Moved to an account that tracks lots, it opens one in today's units.
		txn = editBuy(t, env, txn, acct, sec, d, "10", "100")
		assertLotOf(t, env, txn, "20 of 20 @ 50.0000")
	})
	t.Run("transfer from an average-cost account", func(t *testing.T) {
		env, acct, sec := basisEnv(t)
		plain := createInvAccount(t, env.accountRepo, "Cedar Retirement IRA").ID
		enterBuy(t, env, plain, sec, day(time.January, 2), "10", "100")
		res, err := env.invSvc.TransferShares(plain, acct, sec, d, bq("3"), "", nil)
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}
		runSplit(t, env, sec, split, 2, 1)
		for _, shares := range []string{"3", "4"} {
			if res, err = env.editSvc.UpdateTransferShares(res.SourceTransaction.ID, plain, acct, d, sec, bq(shares), "edited", nil); err != nil {
				t.Fatalf("UpdateTransferShares() error = %v", err)
			}
			want := map[string]string{"3": "6 of 6 @ 50.0000", "4": "8 of 8 @ 50.0000"}[shares]
			assertLotOf(t, env, res.DestinationTransaction, want)
		}
	})
	t.Run("transfer between accounts that track lots", func(t *testing.T) {
		env, acct, sec := basisEnv(t)
		dest := createLotTrackingAccount(t, env.accountRepo, "Cedar Retirement IRA").ID
		lot := basisBuy(t, env, acct, sec, d, bq("10"), bm("100"))
		runSplit(t, env, sec, split, 2, 1)
		// The lot it opens keeps the purchase date from before the split, but
		// its shares are already in today's units.
		alloc := []SellLotAllocation{{LotID: lot.ID, Shares: bq("6")}}
		later := day(time.July, 1)
		res, err := env.invSvc.TransferShares(acct, dest, sec, later, bq("6"), "", alloc)
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}
		if res, err = env.editSvc.UpdateTransferShares(res.SourceTransaction.ID, acct, dest, later, sec, bq("6"), "edited", alloc); err != nil {
			t.Fatalf("UpdateTransferShares() error = %v", err)
		}
		assertLotOf(t, env, res.DestinationTransaction, "6 of 6 @ 50.0000")
	})
}

// The splits go on in the order they ran, not in the order of their dates, and
// each one starts from the rounded values that the columns keep.
func TestEdit_SplitsInTheOrderTheyRan(t *testing.T) {
	t.Parallel()
	d, june, september := day(time.March, 1), day(time.June, 3), day(time.September, 2)
	for _, tc := range []struct {
		name           string
		first, second  [2]int // dated in September and then, back-dated, in June
		lot, after     string // of 10 at $100, and of 20 at $200
		price, rePrice string
	}{
		// 100 / 3 = 33.33333333, × 3 = 99.99999999. 200 / 3 = 66.66666667, × 3
		// = 200.00000001.
		{"3:1 then 1:3", [2]int{3, 1}, [2]int{1, 3}, "10 of 10 @ 99.99999999", "20 of 20 @ 200.00000001", "99.99999999", "200.00000001"},
		// 10 / 3 = 3.33333333, × 3 = 9.99999999. 20 / 3 = 6.66666667, × 3 = 20.00000001.
		{"1:3 then 3:1", [2]int{1, 3}, [2]int{3, 1}, "9.99999999 of 9.99999999 @ 100.0000", "20.00000001 of 20.00000001 @ 200.0000", "100.0000", "200.0000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, acct, sec := basisEnv(t)
			txn := enterBuy(t, env, acct, sec, d, "10", "100")
			runSplit(t, env, sec, september, tc.first[0], tc.first[1])
			runSplit(t, env, sec, june, tc.second[0], tc.second[1])
			assertLotOf(t, env, txn, tc.lot)
			assertStoredPrice(t, env, sec, d, tc.price)
			txn = editBuy(t, env, txn, acct, sec, d, "10", "100")
			assertLotOf(t, env, txn, tc.lot)
			assertStoredPrice(t, env, sec, d, tc.price)
			txn = editBuy(t, env, txn, acct, sec, d, "20", "200")
			assertLotOf(t, env, txn, tc.after)
			assertStoredPrice(t, env, sec, d, tc.rePrice)
		})
	}
}

// A lot that a split did not reach, or that split-lot scaled, keeps its ratio
// to the row: an edit of the memo does not change the shares that are held.
func TestEdit_LotKeepsItsRatio(t *testing.T) {
	t.Parallel()
	d := day(time.March, 1)
	for _, tc := range []struct {
		name                     string
		setup                    func(t *testing.T, env *testCAServiceEnv, acct, sec types.ID) *Transaction
		memo, changed, newCostly string
		moved                    string
	}{
		{
			name: "back-dated buy that nobody repaired",
			setup: func(t *testing.T, env *testCAServiceEnv, acct, sec types.ID) *Transaction {
				runSplit(t, env, sec, day(time.June, 3), 2, 1)
				return enterBuy(t, env, acct, sec, d, "10", "100")
			},
			memo: "10 of 10 @ 100.0000", changed: "12 of 12 @ 100.0000", newCostly: "12 of 12 @ 130.0000",
			moved: "12 of 12 @ 130.0000",
		},
		{
			name: "caught up by the command",
			setup: func(t *testing.T, env *testCAServiceEnv, acct, sec types.ID) *Transaction {
				runSplit(t, env, sec, day(time.June, 3), 2, 1)
				txn := enterBuy(t, env, acct, sec, d, "10", "100")
				if n, err := env.caSvc.CatchUpSplitsForTransaction(txn.ID); err != nil || n != 1 {
					t.Fatalf("CatchUpSplitsForTransaction() = %d, %v; want 1", n, err)
				}
				return txn
			},
			memo: "20 of 20 @ 50.0000", changed: "24 of 24 @ 50.0000", newCostly: "24 of 24 @ 65.0000",
			moved: "12 of 12 @ 130.0000",
		},
		{
			name: "entered between two splits",
			setup: func(t *testing.T, env *testCAServiceEnv, acct, sec types.ID) *Transaction {
				runSplit(t, env, sec, day(time.June, 3), 2, 1)
				txn := enterBuy(t, env, acct, sec, d, "10", "100")
				runSplit(t, env, sec, day(time.September, 2), 3, 1)
				return txn
			},
			memo: "30 of 30 @ 33.33333333", changed: "36 of 36 @ 33.33333333", newCostly: "36 of 36 @ 43.33333333",
			// Moved past both splits, it is in today's units as entered.
			moved: "12 of 12 @ 130.0000",
		},
		{
			// The two splits after the buy cancel out, but the cost was
			// rounded between them. It stays until the price changes.
			name: "cost rounded by two splits",
			setup: func(t *testing.T, env *testCAServiceEnv, acct, sec types.ID) *Transaction {
				runSplit(t, env, sec, day(time.June, 3), 2, 1)
				txn := enterBuy(t, env, acct, sec, d, "10", "100")
				runSplit(t, env, sec, day(time.September, 2), 3, 1)
				runSplit(t, env, sec, day(time.September, 3), 1, 3)
				return txn
			},
			memo: "10 of 10 @ 99.99999999", changed: "12 of 12 @ 99.99999999", newCostly: "12 of 12 @ 130.0000",
			moved: "12 of 12 @ 130.0000",
		},
		{
			// The shares are the same with the splits and without them: only
			// the cost, $99.99999999 with them, shows that they missed the lot.
			name: "back-dated past two splits that cancel out",
			setup: func(t *testing.T, env *testCAServiceEnv, acct, sec types.ID) *Transaction {
				runSplit(t, env, sec, day(time.June, 3), 3, 1)
				runSplit(t, env, sec, day(time.September, 2), 1, 3)
				return enterBuy(t, env, acct, sec, d, "10", "100")
			},
			memo: "10 of 10 @ 100.0000", changed: "12 of 12 @ 100.0000", newCostly: "12 of 12 @ 130.0000",
			moved: "12 of 12 @ 130.0000",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, acct, sec := basisEnv(t)
			txn := tc.setup(t, env, acct, sec)
			assertLotOf(t, env, txn, tc.memo)
			txn = editBuy(t, env, txn, acct, sec, d, "10", "100")
			assertLotOf(t, env, txn, tc.memo)
			txn = editBuy(t, env, txn, acct, sec, d, "12", "100")
			assertLotOf(t, env, txn, tc.changed)
			txn = editBuy(t, env, txn, acct, sec, d, "12", "130")
			assertLotOf(t, env, txn, tc.newCostly)
			txn = editBuy(t, env, txn, acct, sec, day(time.October, 1), "12", "130")
			assertLotOf(t, env, txn, tc.moved)
		})
	}
}

// A transfer leg keeps its total and not its cost per share. The total of less
// than one share does not give the cost back, so an edit compared the lot with
// another cost and gave it the ratio of two rounded share counts.
func TestEdit_TransferOfLessThanAShare(t *testing.T) {
	t.Parallel()
	d, moved := day(time.March, 1), day(time.April, 15)
	june, july := day(time.June, 3), day(time.July, 1)
	for _, tc := range []struct {
		name, shares, cost, april string   // of the buys on January 2 and April 1
		splits                    [][2]int // on June 3 and July 1
		late                      bool     // the transfer is written after them
		lot                       string
		moved                     string // 2 shares on April 15, at another average
		more                      string // 2 shares on the same date
	}{
		// 0.0002 × 33.3333 = 0.0067, and 0.0067 / 0.0002 = 33.50. On April 15
		// the average is (333.333 + 1000) / 20 = 66.66665, × 3 = 199.99995.
		{"total above", "0.0002", "33.3333", "100", [][2]int{{1, 3}}, false,
			"0.00006667 of 0.00006667 @ 99.9999", "0.66666667 of 0.66666667 @ 199.99995", "0.66666667 of 0.66666667 @ 99.9999"},
		{"total below", "0.0002", "33.6", "100", [][2]int{{1, 3}}, false,
			"0.00006667 of 0.00006667 @ 100.8000", "0.66666667 of 0.66666667 @ 200.4000", "0.66666667 of 0.66666667 @ 100.8000"},
		// 0.25 × 100.0001 = 25.0000. 100.0001 / 3 = 33.33336667, × 3 =
		// 100.00010001. On April 15 the average is $100, / 3 = 33.33333333, ×
		// 3 = 99.99999999.
		{"splits that cancel out", "0.25", "100.0001", "99.9999", [][2]int{{3, 1}, {1, 3}}, false,
			"0.25 of 0.25 @ 100.00010001", "2 of 2 @ 99.99999999", "2 of 2 @ 100.00010001"},
		// No split reached it, so it stays as entered until its cost changes.
		// Since HIGH-49 a new transfer gets the splits after it, so a lot that
		// no split reached is one that a transfer wrote before that fix.
		{"written after the split", "0.25", "100.0001", "200.0001", [][2]int{{2, 1}}, true,
			"0.25 of 0.25 @ 100.0001", "2 of 2 @ 150.0001", "2 of 2 @ 100.0001"},
		// 0.7 × 33.3333 = 23.3333, and 0.7 × 33.3332 = 23.3332: the total shows
		// a change of $0.0001 per share.
		{"a cost just below", "0.7", "33.3333", "33.3331", [][2]int{{2, 1}}, true,
			"0.7 of 0.7 @ 33.3333", "2 of 2 @ 33.3332", "2 of 2 @ 33.3333"},
		{"a cost just above", "1", "100.0001", "100.0003", [][2]int{{2, 1}}, true,
			"1 of 1 @ 100.0001", "2 of 2 @ 100.0002", "2 of 2 @ 100.0001"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, acct, sec := basisEnv(t)
			plain := createInvAccount(t, env.accountRepo, "Cedar Retirement IRA").ID
			enterBuy(t, env, plain, sec, day(time.January, 2), "10", tc.cost)
			enterBuy(t, env, plain, sec, day(time.April, 1), "10", tc.april)
			var res *ShareTransferResult
			send := func() {
				var err error
				if res, err = env.invSvc.TransferShares(plain, acct, sec, d, bq(tc.shares), "", nil); err != nil {
					t.Fatalf("TransferShares() error = %v", err)
				}
			}
			edit := func(date types.Date, shares, want string) {
				t.Helper()
				var err error
				if res, err = env.editSvc.UpdateTransferShares(res.SourceTransaction.ID, plain, acct, date, sec, bq(shares), "edited", nil); err != nil {
					t.Fatalf("UpdateTransferShares() error = %v", err)
				}
				assertLotOf(t, env, res.DestinationTransaction, want)
			}
			if !tc.late {
				send()
			}
			for i, s := range tc.splits {
				runSplit(t, env, sec, []types.Date{june, july}[i], s[0], s[1])
			}
			if tc.late {
				send()
				// Write the lot as a transfer left it before HIGH-49: the
				// shares as entered, at the average of the one buy before d.
				lot, err := env.lotRepo.GetBySourceTransaction(res.DestinationTransaction.ID)
				if err != nil {
					t.Fatalf("GetBySourceTransaction() error = %v", err)
				}
				lot.Shares, lot.OriginalShares, lot.CostPerShare = bq(tc.shares), bq(tc.shares), bm(tc.cost)
				if err := env.lotRepo.Update(lot); err != nil {
					t.Fatalf("Update(lot) error = %v", err)
				}
			}
			assertLotOf(t, env, res.DestinationTransaction, tc.lot)
			edit(d, tc.shares, tc.lot)
			edit(moved, "2", tc.moved)
			edit(d, tc.shares, tc.lot)
			edit(d, "2", tc.more)
		})
	}
}

// Whenever a split runs, before a trade is written, between its write and its
// edit, or after both, the stored prices and the lots are the ones that the
// splits make of a ledger that had the final rows from the start.
func TestSplitUnits_Property(t *testing.T) {
	t.Parallel()
	env := createCATestEnv(t)
	lots := createLotTrackingAccount(t, env.accountRepo, "Property Brokerage").ID
	plain := createInvAccount(t, env.accountRepo, "Property IRA").ID
	cases := uint64(16)
	if testing.Short() {
		cases = 6
	}
	for seed := range cases {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) { runSplitUnits(t, env, lots, plain, seed) })
	}
}

func runSplitUnits(t *testing.T, env *testCAServiceEnv, lotsAcct, plainAcct types.ID, seed uint64) {
	rng := rand.New(rand.NewPCG(seed, 0x68696768343700))
	sec := createSec(t, env.secRepo, fmt.Sprintf("SPU%03d", seed)).ID
	twin := createSec(t, env.secRepo, fmt.Sprintf("SPT%03d", seed)).ID

	type split struct {
		date types.Date
		n, d int
	}
	ratios := [][2]int{{2, 1}, {3, 1}, {3, 2}, {7, 4}, {1, 3}, {1, 10}, {10, 1}}
	splits := make([]split, 1+rng.IntN(3))
	for i := range splits {
		r := ratios[rng.IntN(len(ratios))]
		splits[i] = split{types.Date(day(time.January, 5).Time().AddDate(0, 0, rng.IntN(30))), r[0], r[1]}
	}

	type values struct {
		date          types.Date
		shares, price string
	}
	type trade struct {
		acct            types.ID
		first, final    values // as entered, and after the edit
		enterAt, editAt int    // how many splits ran before each
		row, twinRow    *Transaction
		reachedBySplits bool // its lot has each split that applies to it
		changesNothing  bool
	}
	// Each row has its own dates, so that each has its own price.
	days := rng.Perm(40)
	draw := func() values {
		d := types.Date(day(time.January, 2).Time().AddDate(0, 0, days[0]))
		days = days[1:]
		return values{d, fmt.Sprintf("%d.%04d", 1+rng.IntN(500), rng.IntN(10000)), fmt.Sprintf("%d.%04d", 1+rng.IntN(400), rng.IntN(10000))}
	}
	trades := make([]*trade, 5)
	for i := range trades {
		tr := &trade{acct: []types.ID{lotsAcct, plainAcct}[rng.IntN(2)], first: draw()}
		if tr.final = tr.first; rng.IntN(2) == 0 {
			tr.final = draw()
		} else {
			tr.changesNothing = true
		}
		tr.enterAt = rng.IntN(len(splits) + 1)
		tr.editAt = tr.enterAt + rng.IntN(len(splits)-tr.enterAt+1)
		trades[i] = tr
	}

	for _, tr := range trades {
		tr.twinRow = enterBuy(t, env, tr.acct, twin, tr.final.date, tr.final.shares, tr.final.price)
	}
	for ran := 0; ran <= len(splits); ran++ {
		for _, tr := range trades {
			if tr.enterAt == ran {
				tr.row = enterBuy(t, env, tr.acct, sec, tr.first.date, tr.first.shares, tr.first.price)
				// A buy after a split that applies to it stays as entered,
				// unless the command catches it up.
				tr.reachedBySplits = true
				for _, sp := range splits[:ran] {
					tr.reachedBySplits = tr.reachedBySplits && sp.date.Before(tr.first.date)
				}
				if tr.acct == lotsAcct && !tr.reachedBySplits && rng.IntN(2) == 0 {
					if _, err := env.caSvc.CatchUpSplitsForTransaction(tr.row.ID); err != nil {
						t.Fatalf("CatchUpSplitsForTransaction() error = %v", err)
					}
					tr.reachedBySplits = true
				}
			}
			if tr.editAt == ran {
				before := lotOf(t, env, tr.row)
				tr.row = editBuy(t, env, tr.row, tr.acct, sec, tr.final.date, tr.final.shares, tr.final.price)
				if after := lotOf(t, env, tr.row); tr.changesNothing && after != before {
					t.Errorf("an edit of the memo changed the lot from %s to %s", before, after)
				}
			}
		}
		if ran < len(splits) {
			runSplit(t, env, sec, splits[ran].date, splits[ran].n, splits[ran].d)
			runSplit(t, env, twin, splits[ran].date, splits[ran].n, splits[ran].d)
		}
	}

	for i, tr := range trades {
		if got, want := storedPrice(t, env, sec, tr.final.date), storedPrice(t, env, twin, tr.final.date); got != want {
			t.Errorf("trade %d: stored price on %s = %s, want %s", i, tr.final.date, got, want)
		}
		if !tr.reachedBySplits {
			continue
		}
		if got, want := lotOf(t, env, tr.row), lotOf(t, env, tr.twinRow); got != want {
			t.Errorf("trade %d: lot = %s, want %s", i, got, want)
		}
	}
	if t.Failed() {
		t.Logf("splits: %+v", splits)
		for i, tr := range trades {
			t.Logf("trade %d: lots %v entered after %d splits %+v, edited after %d splits %+v",
				i, tr.acct == lotsAcct, tr.enterAt, tr.first, tr.editAt, tr.final)
		}
	}
}

// An edit of a sub-cent buy that a split caught up gives the lot the new
// price across the split. The old price is compared at the places that a
// price keeps: at 4 places $0.00015 read as $0.0002, the edit to $0.0002
// seemed to keep the price, and the lot kept $0.000075 (MED-20).
func TestEdit_SubCentPriceAcrossASplit(t *testing.T) {
	t.Parallel()
	d := day(time.March, 1)
	env, acct, sec := basisEnv(t)
	runSplit(t, env, sec, day(time.June, 3), 2, 1)
	txn := enterBuy(t, env, acct, sec, d, "10", "0.00015")
	if n, err := env.caSvc.CatchUpSplitsForTransaction(txn.ID); err != nil || n != 1 {
		t.Fatalf("CatchUpSplitsForTransaction() = %d, %v; want 1", n, err)
	}
	assertLotOf(t, env, txn, "20 of 20 @ 0.000075")
	txn = editBuy(t, env, txn, acct, sec, d, "10", "0.0002")
	assertLotOf(t, env, txn, "20 of 20 @ 0.0001")
}
