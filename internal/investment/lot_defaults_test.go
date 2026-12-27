package investment

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/types"
)

// HIGH-42, from the owner's decision: the lots that a sell, a fee liquidation
// and a share transfer take their shares from when the caller names none, in
// an account that tracks lots.
//
// TestLotDefaults_Property makes random ledgers: buys on different dates,
// then new rows and edits that name no lot. A model of the lots, kept in the
// test, gives what each one must take:
//
//   - A new row that names no lot takes its shares first in, first out from
//     the lots open on its date (lotsOrFIFO). Some new rows name random lots,
//     so that the lots of a row are not always the oldest ones.
//   - An edit gives back what the old row took, then takes from the lots that
//     the old row took from, up to what it took from each, the oldest
//     purchase first, then the rest FIFO, all from the lots open on its new
//     date (keptLotAllocations).
//   - A row that the lots open on its date cannot cover is refused with an
//     *InsufficientSharesError and changes nothing.
//   - A row dated before the account opened is refused with an
//     *account.DateBeforeOpeningError and changes nothing, whatever its
//     shares (HIGH-42, from the PR review: an edit and a share transfer gave
//     an *InsufficientSharesError).
//
// After each step every lot must hold what the model says, and the row must
// record what the model says that it took.
func TestLotDefaults_Property(t *testing.T) {
	t.Parallel()
	cases := uint64(16)
	if testing.Short() {
		cases = 8
	}
	var seen lotDefaultsCases
	t.Cleanup(func() {
		for name, n := range map[string]int64{
			"new row": seen.newRows.Load(), "new row refused": seen.newShort.Load(),
			"edit to fewer shares": seen.editFewer.Load(), "edit that keeps the shares": seen.editSame.Load(),
			"edit to more shares": seen.editMore.Load(), "edit to a date before one of its lots": seen.editEarly.Load(),
			"edit refused": seen.editShort.Load(), "row that took from two lots": seen.twoLots.Load(),
			"sell": seen.sells.Load(), "fee liquidation": seen.fees.Load(), "share transfer": seen.transfers.Load(),
			"new row with named lots":                                  seen.named.Load(),
			"edit of a sell that kept other lots than FIFO":            seen.keptSell.Load(),
			"edit of a fee liquidation that kept other lots than FIFO": seen.keptFee.Load(),
			"edit of a share transfer that kept other lots than FIFO":  seen.keptTransfer.Load(),
			"new row dated before the account opened":                  seen.badNew.Load(),
			"edit dated before the account opened":                     seen.badEdit.Load(),
		} {
			if n == 0 {
				t.Errorf("no %s came up", name)
			}
		}
	})
	for seed := range cases {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Parallel()
			runLotDefaults(t, seed, &seen)
		})
	}
}

// lotDefaultsCases counts the cases of TestLotDefaults_Property that came up.
type lotDefaultsCases struct {
	newRows, newShort, editFewer, editSame, editMore, editEarly, editShort, twoLots atomic.Int64
	sells, fees, transfers, named                                                   atomic.Int64
	keptSell, keptFee, keptTransfer                                                 atomic.Int64
	badNew, badEdit                                                                 atomic.Int64
}

// ldLot is a lot of the model: a buy and the shares that it holds now.
type ldLot struct {
	id     types.ID
	date   types.Date
	shares types.Quantity
}

// ldRow is a row of the model that took shares from lots.
type ldRow struct {
	typ    TransactionType
	id     types.ID
	date   types.Date
	shares types.Quantity
	took   map[types.ID]types.Quantity
}

// ldTake gives what a row of shares on date takes from lots (in purchase
// order): first from the lots of own, up to what own gives for each, then
// the rest first in, first out. Only lots bought on or before date count. It
// reports false when they hold fewer shares.
func ldTake(lots []*ldLot, date types.Date, shares types.Quantity, own map[types.ID]types.Quantity) (map[types.ID]types.Quantity, bool) {
	use := map[types.ID]types.Quantity{}
	remaining := shares
	take := func(l *ldLot, limit types.Quantity) {
		q := limit
		if q.Cmp(remaining) > 0 {
			q = remaining
		}
		if !q.IsPositive() {
			return
		}
		cur, ok := use[l.id]
		if !ok {
			cur = types.ZeroQuantity
		}
		use[l.id] = cur.Add(q)
		remaining = remaining.Sub(q)
	}
	for _, l := range lots {
		if o, ok := own[l.id]; ok && !l.date.After(date) {
			if o.Cmp(l.shares) > 0 {
				o = l.shares
			}
			take(l, o)
		}
	}
	for _, l := range lots {
		if l.date.After(date) {
			continue
		}
		left := l.shares
		if u, ok := use[l.id]; ok {
			left = left.Sub(u)
		}
		take(l, left)
	}
	return use, !remaining.IsPositive()
}

// ldMove adds sign times use to the shares of the lots.
func ldMove(lots []*ldLot, use map[types.ID]types.Quantity, sign int) {
	for _, l := range lots {
		if q, ok := use[l.id]; ok {
			if sign > 0 {
				l.shares = l.shares.Add(q)
			} else {
				l.shares = l.shares.Sub(q)
			}
		}
	}
}

// ldAvailable gives the shares of the lots bought on or before date.
func ldAvailable(lots []*ldLot, date types.Date) types.Quantity {
	sum := types.ZeroQuantity
	for _, l := range lots {
		if !l.date.After(date) {
			sum = sum.Add(l.shares)
		}
	}
	return sum
}

// ldText gives a take as "lot#:shares", in purchase order, with the lot's
// place in lots.
func ldText(lots []*ldLot, use map[types.ID]types.Quantity) string {
	var out []string
	for i, l := range lots {
		if q, ok := use[l.id]; ok && q.IsPositive() {
			out = append(out, fmt.Sprintf("%d:%s", i, q))
		}
	}
	return strings.Join(out, " ")
}

func runLotDefaults(t *testing.T, seed uint64, seen *lotDefaultsCases) {
	env := createFullTestService(t)
	rng := rand.New(rand.NewPCG(seed, 0x4c4f5444454641))
	src := createLotTrackingAccount(t, env.accountRepo, "Maple Brokerage")
	dst := createLotTrackingAccount(t, env.accountRepo, "Cedar IRA")
	sec := createSec(t, env.secRepo, fmt.Sprintf("LDF%03d", seed))
	if _, err := env.svc.Deposit(t.Context(), src.ID, types.NewDate(2024, time.January, 2), types.MustNewMoney("100000"), ""); err != nil {
		t.Fatalf("Deposit() error = %v", err)
	}
	day := func(n int) types.Date { return types.NewDate(2024, time.February, 1).AddDays(n) }
	qty := func(halves int) types.Quantity {
		return types.MustNewQuantity(fmt.Sprintf("%d.%d", halves/2, 5*(halves%2)))
	}
	price := types.MustNewMoney("25.00")

	// Buys on different days, so that the purchase order is one order.
	var lots []*ldLot
	for _, d := range rng.Perm(40)[:4+rng.IntN(3)] {
		shares := qty(2 * (2 + rng.IntN(8)))
		buy, err := env.svc.Buy(t.Context(), src.ID, sec.ID, day(d), shares, nil, &price, types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("Buy() error = %v", err)
		}
		opened, err := env.lotRepo.ListBySourceTransaction(t.Context(), buy.ID)
		if err != nil || len(opened) != 1 {
			t.Fatalf("lots of the buy = %d, %v", len(opened), err)
		}
		lots = append(lots, &ldLot{id: opened[0].ID, date: day(d), shares: shares})
	}
	slices.SortFunc(lots, func(a, b *ldLot) int { return a.date.Time().Compare(b.date.Time()) })

	// write writes a row: a new row that names the lots allocs (nil for
	// none) when old is nil, else an edit of old that names no lot. It gives
	// the ID of the row that took the shares.
	write := func(typ TransactionType, old *ldRow, date types.Date, shares types.Quantity, allocs []SellLotAllocation) (types.ID, error) {
		switch {
		case typ == TransactionTypeTransferShares && old == nil:
			res, err := env.svc.TransferShares(t.Context(), src.ID, dst.ID, sec.ID, date, shares, "", allocs)
			if err != nil {
				return types.NilID, err
			}
			return res.SourceTransaction.ID, nil
		case typ == TransactionTypeTransferShares:
			res, err := env.editSvc.UpdateTransferShares(t.Context(), old.id, src.ID, dst.ID, date, sec.ID, shares, "", nil)
			if err != nil {
				return types.NilID, err
			}
			return res.SourceTransaction.ID, nil
		}
		var row *Transaction
		var err error
		switch {
		case typ == TransactionTypeSell && old == nil:
			row, err = env.svc.Sell(t.Context(), src.ID, sec.ID, date, shares, nil, &price, types.ZeroMoney, "", allocs)
		case typ == TransactionTypeSell:
			row, err = env.editSvc.UpdateSell(t.Context(), old.id, src.ID, sec.ID, date, shares, nil, &price, types.ZeroMoney, "", nil)
		case old == nil:
			row, err = env.svc.FeeLiquidation(t.Context(), src.ID, sec.ID, date, shares, nil, &price, types.ZeroMoney, "", allocs)
		default:
			row, err = env.editSvc.UpdateFeeLiquidation(t.Context(), old.id, src.ID, sec.ID, date, shares, nil, &price, types.ZeroMoney, "", nil)
		}
		if err != nil {
			return types.NilID, err
		}
		return row.ID, nil
	}

	// check compares each lot and what the row rowID took with the model.
	check := func(step string, rowID types.ID, want map[types.ID]types.Quantity) {
		t.Helper()
		for i, l := range lots {
			got, err := env.lotRepo.GetByID(t.Context(), l.id)
			if err != nil {
				t.Fatalf("%s: GetByID() error = %v", step, err)
			}
			if !got.Shares.Equal(l.shares) {
				t.Errorf("%s: lot %d holds %s, want %s", step, i, got.Shares, l.shares)
			}
		}
		if rowID.IsNil() {
			return
		}
		junctions, err := env.transactionLotRepo.GetByTransaction(t.Context(), rowID)
		if err != nil {
			t.Fatalf("%s: GetByTransaction() error = %v", step, err)
		}
		took := map[types.ID]types.Quantity{}
		for _, j := range junctions {
			took[j.LotID] = j.Shares
		}
		if got, wantText := ldText(lots, took), ldText(lots, want); got != wantText {
			t.Errorf("%s: the row took %q, want %q", step, got, wantText)
		}
	}

	types3 := []TransactionType{TransactionTypeSell, TransactionTypeFeeLiquidation, TransactionTypeTransferShares}
	var rows []*ldRow
	for step := range 18 + rng.IntN(8) {
		if rng.IntN(8) == 0 {
			bad := types.NewDate(1999, time.December, 1+rng.IntN(31))
			shares := qty(1 + rng.IntN(60))
			var err error
			if len(rows) > 0 && rng.IntN(2) == 0 {
				old := rows[rng.IntN(len(rows))]
				name := fmt.Sprintf("step %d: edit of %s %s on %s to %s on %s", step, old.typ, old.shares, old.date, shares, bad)
				_, err = write(old.typ, old, bad, shares, nil)
				check(name, old.id, old.took)
				if _, ok := errors.AsType[*account.DateBeforeOpeningError](err); !ok {
					t.Fatalf("%s: error = %v, want *account.DateBeforeOpeningError", name, err)
				}
				seen.badEdit.Add(1)
			} else {
				typ := types3[rng.IntN(len(types3))]
				name := fmt.Sprintf("step %d: new %s of %s on %s", step, typ, shares, bad)
				_, err = write(typ, nil, bad, shares, nil)
				check(name, types.NilID, nil)
				if _, ok := errors.AsType[*account.DateBeforeOpeningError](err); !ok {
					t.Fatalf("%s: error = %v, want *account.DateBeforeOpeningError", name, err)
				}
				seen.badNew.Add(1)
			}
			continue
		}
		if len(rows) == 0 || rng.IntN(2) == 0 {
			typ := types3[rng.IntN(len(types3))]
			date := day(10 + rng.IntN(50))
			halves := 2 * int(ldAvailable(lots, date).Decimal().IntPart())
			shares := qty(1 + rng.IntN(max(1, halves+2)))
			use, ok := ldTake(lots, date, shares, nil)
			// Half of the new rows name random lots that are open on the date.
			var allocs []SellLotAllocation
			if rng.IntN(2) == 0 {
				named := map[types.ID]types.Quantity{}
				total := types.ZeroQuantity
				for _, l := range lots {
					lotHalves := int(l.shares.Decimal().Mul(types.MustNewQuantity("2").Decimal()).IntPart())
					if l.date.After(date) || lotHalves == 0 || rng.IntN(3) == 0 {
						continue
					}
					q := qty(1 + rng.IntN(lotHalves))
					allocs = append(allocs, SellLotAllocation{LotID: l.id, Shares: q})
					named[l.id] = q
					total = total.Add(q)
				}
				if len(allocs) > 0 {
					shares, use, ok = total, named, true
					seen.named.Add(1)
				}
			}
			name := fmt.Sprintf("step %d: new %s of %s on %s, lots %q", step, typ, shares, date, ldText(lots, use))
			id, err := write(typ, nil, date, shares, allocs)
			if !ok {
				if _, ok := errors.AsType[*InsufficientSharesError](err); !ok {
					t.Fatalf("%s: error = %v, want *InsufficientSharesError", name, err)
				}
				seen.newShort.Add(1)
				check(name, types.NilID, nil)
				continue
			}
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			ldMove(lots, use, -1)
			check(name, id, use)
			rows = append(rows, &ldRow{typ: typ, id: id, date: date, shares: shares, took: use})
			seen.newRows.Add(1)
			countLotDefaultsKind(seen, typ, use)
			continue
		}

		i := rng.IntN(len(rows))
		old := rows[i]
		date, shares := old.date, old.shares
		oldHalves := int(old.shares.Decimal().Mul(types.MustNewQuantity("2").Decimal()).IntPart())
		switch rng.IntN(3) {
		case 0:
			if oldHalves > 1 {
				shares = qty(1 + rng.IntN(oldHalves-1))
			}
		case 1:
			shares = qty(oldHalves + 1 + rng.IntN(8))
		}
		switch rng.IntN(4) {
		case 0:
			date = day(10 + rng.IntN(50))
		case 1:
			// Just before the newest lot that the row took from, so that the
			// edit cannot keep that lot.
			for _, l := range lots {
				if _, own := old.took[l.id]; own {
					date = l.date.AddDays(-1 - rng.IntN(3))
				}
			}
		}
		name := fmt.Sprintf("step %d: edit of %s %s on %s to %s on %s", step, old.typ, old.shares, old.date, shares, date)

		ldMove(lots, old.took, +1)
		use, ok := ldTake(lots, date, shares, old.took)
		fifo, _ := ldTake(lots, date, shares, nil)
		id, err := write(old.typ, old, date, shares, nil)
		if !ok {
			if _, ok := errors.AsType[*InsufficientSharesError](err); !ok {
				t.Fatalf("%s: error = %v, want *InsufficientSharesError", name, err)
			}
			ldMove(lots, old.took, -1)
			seen.editShort.Add(1)
			check(name, old.id, old.took)
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		ldMove(lots, use, -1)
		check(name, id, use)
		switch shares.Cmp(old.shares) {
		case -1:
			seen.editFewer.Add(1)
		case 0:
			seen.editSame.Add(1)
		default:
			seen.editMore.Add(1)
		}
		for _, l := range lots {
			if _, own := old.took[l.id]; own && l.date.After(date) {
				seen.editEarly.Add(1)
				break
			}
		}
		countLotDefaultsKind(seen, old.typ, use)
		if ldText(lots, use) != ldText(lots, fifo) {
			switch old.typ {
			case TransactionTypeSell:
				seen.keptSell.Add(1)
			case TransactionTypeFeeLiquidation:
				seen.keptFee.Add(1)
			default:
				seen.keptTransfer.Add(1)
			}
		}
		rows[i] = &ldRow{typ: old.typ, id: id, date: date, shares: shares, took: use}
	}
}

// countLotDefaultsKind counts the type of a row that was written, and a row
// that took from two lots or more.
func countLotDefaultsKind(seen *lotDefaultsCases, typ TransactionType, use map[types.ID]types.Quantity) {
	switch typ {
	case TransactionTypeSell:
		seen.sells.Add(1)
	case TransactionTypeFeeLiquidation:
		seen.fees.Add(1)
	default:
		seen.transfers.Add(1)
	}
	if len(use) > 1 {
		seen.twoLots.Add(1)
	}
}

// From the PR review (HIGH-42): an edit that names no lot chose the row's
// lots before the checks of its input (SmartCompute, validateTransaction with
// the account's opening date), and a share transfer chose its lots before the
// date of its legs was checked. So a bad input that also asked for more shares
// than the lots open on its date hold gave an *InsufficientSharesError, which
// hid the real error. The same was true of a row dated before a split of the
// security. Now the input checks come first, and nothing is written.
func TestLotDefaults_InputErrorsComeFirst(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	src := createLotTrackingAccount(t, env.accountRepo, "Maple Brokerage")
	dst := createLotTrackingAccount(t, env.accountRepo, "Cedar IRA")
	sec := createSec(t, env.secRepo, "LDFIN")
	day := func(month time.Month, d int) types.Date { return types.NewDate(2024, month, d) }
	price := types.MustNewMoney("25.00")
	if _, err := env.svc.Deposit(t.Context(), src.ID, day(time.January, 2), types.MustNewMoney("100000"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.Buy(t.Context(), src.ID, sec.ID, day(time.February, 1), types.MustNewQuantity("10"), nil, &price, types.ZeroMoney, ""); err != nil {
		t.Fatal(err)
	}
	sale, err := env.svc.Sell(t.Context(), src.ID, sec.ID, day(time.April, 1), types.MustNewQuantity("4"), nil, &price, types.ZeroMoney, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	fee, err := env.svc.FeeLiquidation(t.Context(), src.ID, sec.ID, day(time.April, 2), types.MustNewQuantity("1"), nil, &price, types.ZeroMoney, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	moved, err := env.svc.TransferShares(t.Context(), src.ID, dst.ID, sec.ID, day(time.April, 3), types.MustNewQuantity("2"), "", nil)
	if err != nil {
		t.Fatal(err)
	}

	beforeOpening := types.NewDate(1999, time.December, 31)
	many := types.MustNewQuantity("50")
	dateError := func(err error) string {
		if _, ok := errors.AsType[*account.DateBeforeOpeningError](err); !ok {
			return fmt.Sprintf("error = %v, want *account.DateBeforeOpeningError", err)
		}
		return ""
	}
	commissionError := func(err error) string {
		if _, short := errors.AsType[*InsufficientSharesError](err); short || err == nil || !strings.Contains(err.Error(), "commission") {
			return fmt.Sprintf("error = %v, want the error of the commission", err)
		}
		return ""
	}
	splitError := func(err error) string {
		if _, ok := errors.AsType[*LotSaleBeforeCorporateActionError](err); !ok {
			return fmt.Sprintf("error = %v, want *LotSaleBeforeCorporateActionError", err)
		}
		return ""
	}
	cases := []struct {
		name  string
		write func() error
		check func(error) string
	}{
		{"sell edit dated before the account opened", func() error {
			_, err := env.editSvc.UpdateSell(t.Context(), sale.ID, src.ID, sec.ID, beforeOpening, many, nil, &price, types.ZeroMoney, "", nil)
			return err
		}, dateError},
		{"fee liquidation edit dated before the account opened", func() error {
			_, err := env.editSvc.UpdateFeeLiquidation(t.Context(), fee.ID, src.ID, sec.ID, beforeOpening, many, nil, &price, types.ZeroMoney, "", nil)
			return err
		}, dateError},
		{"share transfer edit dated before the accounts opened", func() error {
			_, err := env.editSvc.UpdateTransferShares(t.Context(), moved.SourceTransaction.ID, src.ID, dst.ID, beforeOpening, sec.ID, many, "", nil)
			return err
		}, dateError},
		{"new share transfer dated before the accounts opened", func() error {
			_, err := env.svc.TransferShares(t.Context(), src.ID, dst.ID, sec.ID, beforeOpening, many, "", nil)
			return err
		}, dateError},
		{"new sell dated before the account opened", func() error {
			_, err := env.svc.Sell(t.Context(), src.ID, sec.ID, beforeOpening, many, nil, &price, types.ZeroMoney, "", nil)
			return err
		}, dateError},
		{"sell edit with a commission of more than the proceeds", func() error {
			_, err := env.editSvc.UpdateSell(t.Context(), sale.ID, src.ID, sec.ID, day(time.April, 1), many, nil, &price, types.MustNewMoney("5000"), "", nil)
			return err
		}, commissionError},
		{"fee liquidation edit with a commission of more than the proceeds", func() error {
			_, err := env.editSvc.UpdateFeeLiquidation(t.Context(), fee.ID, src.ID, sec.ID, day(time.April, 2), many, nil, &price, types.MustNewMoney("5000"), "", nil)
			return err
		}, commissionError},
	}
	for _, c := range cases {
		before := editLotsState(t, env)
		if msg := c.check(c.write()); msg != "" {
			t.Errorf("%s: %s", c.name, msg)
		}
		if after := editLotsState(t, env); after != before {
			t.Errorf("%s: a refused write changed the file", c.name)
		}
	}

	// A split after the buy: a row dated before it cannot take shares from
	// the lots, which are in the units of after it. The split is recorded
	// before the sale that takes from its lots.
	split := createSec(t, env.secRepo, "LDFSP")
	if _, err := env.svc.Buy(t.Context(), src.ID, split.ID, day(time.February, 1), types.MustNewQuantity("10"), nil, &price, types.ZeroMoney, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := newCASvc(env).Split(t.Context(), split.ID, day(time.March, 1), SplitParams{Numerator: 2, Denominator: 1}); err != nil {
		t.Fatalf("Split() error = %v", err)
	}
	splitSale, err := env.svc.Sell(t.Context(), src.ID, split.ID, day(time.April, 1), types.MustNewQuantity("4"), nil, &price, types.ZeroMoney, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name  string
		write func() error
	}{
		{"new sell dated before a split", func() error {
			_, err := env.svc.Sell(t.Context(), src.ID, split.ID, day(time.February, 15), types.MustNewQuantity("500"), nil, &price, types.ZeroMoney, "", nil)
			return err
		}},
		{"new fee liquidation dated before a split", func() error {
			_, err := env.svc.FeeLiquidation(t.Context(), src.ID, split.ID, day(time.February, 15), types.MustNewQuantity("500"), nil, &price, types.ZeroMoney, "", nil)
			return err
		}},
		{"new share transfer dated before a split", func() error {
			_, err := env.svc.TransferShares(t.Context(), src.ID, dst.ID, split.ID, day(time.February, 15), types.MustNewQuantity("500"), "", nil)
			return err
		}},
		{"sell edit dated before a split", func() error {
			_, err := env.editSvc.UpdateSell(t.Context(), splitSale.ID, src.ID, split.ID, day(time.February, 15), types.MustNewQuantity("500"), nil, &price, types.ZeroMoney, "", nil)
			return err
		}},
	} {
		before := editLotsState(t, env)
		if msg := splitError(c.write()); msg != "" {
			t.Errorf("%s: %s", c.name, msg)
		}
		if after := editLotsState(t, env); after != before {
			t.Errorf("%s: a refused write changed the file", c.name)
		}
	}
}
