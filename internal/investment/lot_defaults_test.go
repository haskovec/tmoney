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
//   - A new row takes its shares first in, first out from the lots open on
//     its date (lotsOrFIFO).
//   - An edit gives back what the old row took, then takes from the lots that
//     the old row took from, up to what it took from each, the oldest
//     purchase first, then the rest FIFO, all from the lots open on its new
//     date (keptLotAllocations).
//   - A row that the lots open on its date cannot cover is refused with an
//     *InsufficientSharesError and changes nothing.
//
// After each step every lot must hold what the model says, and the row must
// record what the model says that it took.
func TestLotDefaults_Property(t *testing.T) {
	t.Parallel()
	cases := uint64(16)
	if testing.Short() {
		cases = 4
	}
	var seen lotDefaultsCases
	t.Cleanup(func() {
		for name, n := range map[string]int64{
			"new row": seen.newRows.Load(), "new row refused": seen.newShort.Load(),
			"edit to fewer shares": seen.editFewer.Load(), "edit that keeps the shares": seen.editSame.Load(),
			"edit to more shares": seen.editMore.Load(), "edit to a date before one of its lots": seen.editEarly.Load(),
			"edit refused": seen.editShort.Load(), "row that took from two lots": seen.twoLots.Load(),
			"sell": seen.sells.Load(), "fee liquidation": seen.fees.Load(), "share transfer": seen.transfers.Load(),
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
	sells, fees, transfers                                                          atomic.Int64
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
	if _, err := env.svc.Deposit(src.ID, types.NewDate(2024, time.January, 2), types.MustNewMoney("100000"), ""); err != nil {
		t.Fatalf("Deposit() error = %v", err)
	}
	day := func(n int) types.Date { return types.NewDate(2024, time.February, 1).AddDays(n) }
	qty := func(halves int) types.Quantity {
		return types.MustNewQuantity(fmt.Sprintf("%d.%d", halves/2, 5*(halves%2)))
	}
	price := types.MustNewMoney("25.00")

	// Buys on different days, so that the purchase order is one order.
	var lots []*ldLot
	for _, d := range rng.Perm(40)[:3+rng.IntN(3)] {
		shares := qty(2 * (2 + rng.IntN(8)))
		buy, err := env.svc.Buy(src.ID, sec.ID, day(d), shares, nil, &price, types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("Buy() error = %v", err)
		}
		opened, err := env.lotRepo.ListBySourceTransaction(buy.ID)
		if err != nil || len(opened) != 1 {
			t.Fatalf("lots of the buy = %d, %v", len(opened), err)
		}
		lots = append(lots, &ldLot{id: opened[0].ID, date: day(d), shares: shares})
	}
	slices.SortFunc(lots, func(a, b *ldLot) int { return a.date.Time().Compare(b.date.Time()) })

	// write writes a row with no lot named: a new row when old is nil, else
	// an edit of old. It gives the ID of the row that took the shares.
	write := func(typ TransactionType, old *ldRow, date types.Date, shares types.Quantity) (types.ID, error) {
		switch {
		case typ == TransactionTypeTransferShares && old == nil:
			res, err := env.svc.TransferShares(src.ID, dst.ID, sec.ID, date, shares, "", nil)
			if err != nil {
				return types.NilID, err
			}
			return res.SourceTransaction.ID, nil
		case typ == TransactionTypeTransferShares:
			res, err := env.editSvc.UpdateTransferShares(old.id, src.ID, dst.ID, date, sec.ID, shares, "", nil)
			if err != nil {
				return types.NilID, err
			}
			return res.SourceTransaction.ID, nil
		}
		var row *Transaction
		var err error
		switch {
		case typ == TransactionTypeSell && old == nil:
			row, err = env.svc.Sell(src.ID, sec.ID, date, shares, nil, &price, types.ZeroMoney, "", nil)
		case typ == TransactionTypeSell:
			row, err = env.editSvc.UpdateSell(old.id, src.ID, sec.ID, date, shares, nil, &price, types.ZeroMoney, "", nil)
		case old == nil:
			row, err = env.svc.FeeLiquidation(src.ID, sec.ID, date, shares, nil, &price, types.ZeroMoney, "", nil)
		default:
			row, err = env.editSvc.UpdateFeeLiquidation(old.id, src.ID, sec.ID, date, shares, nil, &price, types.ZeroMoney, "", nil)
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
			got, err := env.lotRepo.GetByID(l.id)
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
		junctions, err := env.transactionLotRepo.GetByTransaction(rowID)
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
	for step := range 10 + rng.IntN(6) {
		if len(rows) == 0 || rng.IntN(2) == 0 {
			typ := types3[rng.IntN(len(types3))]
			date := day(10 + rng.IntN(50))
			halves := 2 * int(ldAvailable(lots, date).Decimal().IntPart())
			shares := qty(1 + rng.IntN(max(1, halves+2)))
			name := fmt.Sprintf("step %d: new %s of %s on %s", step, typ, shares, date)
			use, ok := ldTake(lots, date, shares, nil)
			id, err := write(typ, nil, date, shares)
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
		if rng.IntN(3) == 0 {
			date = day(10 + rng.IntN(50))
		}
		name := fmt.Sprintf("step %d: edit of %s %s on %s to %s on %s", step, old.typ, old.shares, old.date, shares, date)

		ldMove(lots, old.took, +1)
		use, ok := ldTake(lots, date, shares, old.took)
		id, err := write(old.typ, old, date, shares)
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
