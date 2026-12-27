package investment

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/types"
)

// HIGH-14: a replay put the rows of one date in the order they were written.
// An edit writes a new row, so an edit that moved a buy to the date of a sell
// put the buy after the sell, and the replay refused the edit because the
// sell had no shares. The ledger order now puts the rows that add shares
// before the rows that remove them on each date.

// orderRow builds a row for the order tests. Only the fields that the ledger
// order reads are set.
func orderRow(typ TransactionType, day int, total string, createdAt time.Time) *Transaction {
	txn := NewTransaction(types.NewID(), types.NewDate(2024, time.March, day), typ, types.MustNewMoney(total))
	txn.CreatedAt = types.NewTimestamp(createdAt)
	return txn
}

func TestSortLedger_AdditionsBeforeRemovals(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2024, time.March, 20, 9, 0, 0, 0, time.UTC)
	at := func(minutes int) time.Time { return t0.Add(time.Duration(minutes) * time.Minute) }

	// The rows in the order they were written. The want list is the ledger
	// order: date first, then additions before removals, then CreatedAt.
	sell := orderRow(TransactionTypeSell, 5, "100", at(0))
	fee := orderRow(TransactionTypeFeeLiquidation, 5, "5", at(1))
	out := orderRow(TransactionTypeTransferShares, 5, "-100", at(2))
	buy := orderRow(TransactionTypeBuy, 5, "-100", at(3))
	in := orderRow(TransactionTypeTransferShares, 5, "100", at(4))
	reinvest := orderRow(TransactionTypeReinvestDividend, 5, "10", at(5))
	dividend := orderRow(TransactionTypeDividend, 5, "10", at(6))
	exchange := orderRow(TransactionTypeExchange, 5, "100", at(7))
	earlierSell := orderRow(TransactionTypeSell, 4, "100", at(8))
	laterBuy := orderRow(TransactionTypeBuy, 6, "-100", at(-60))

	written := []*Transaction{sell, fee, out, buy, in, reinvest, dividend, exchange, earlierSell, laterBuy}
	want := []*Transaction{earlierSell, buy, in, reinvest, dividend, exchange, sell, fee, out, laterBuy}

	got := slices.Clone(written)
	sortLedger(got)
	if !slices.Equal(got, want) {
		t.Errorf("sortLedger() =\n%s\nwant\n%s", describeOrder(got), describeOrder(want))
	}
}

func describeOrder(txns []*Transaction) string {
	s := ""
	for _, txn := range txns {
		s += fmt.Sprintf("  %s %s %s created %s\n", txn.Date, txn.Type, txn.TotalAmount, txn.CreatedAt.Time().Format(time.TimeOnly))
	}
	return s
}

// TestSortLedger_Property checks the ledger order on random ledgers: the
// rows come out by date, a date's additions before its removals, rows of one
// kind by CreatedAt, and the result does not depend on the order of the
// input.
func TestSortLedger_Property(t *testing.T) {
	t.Parallel()
	kinds := []struct {
		typ   TransactionType
		total string
	}{
		{TransactionTypeBuy, "-100"},
		{TransactionTypeSell, "100"},
		{TransactionTypeReinvestDividend, "10"},
		{TransactionTypeFeeLiquidation, "5"},
		{TransactionTypeTransferShares, "-100"},
		{TransactionTypeTransferShares, "100"},
		{TransactionTypeDividend, "10"},
		{TransactionTypeExchange, "100"},
	}
	t0 := time.Date(2024, time.March, 20, 9, 0, 0, 0, time.UTC)
	for seed := range uint64(200) {
		rng := rand.New(rand.NewPCG(seed, 0x6f72646572))
		n := 1 + rng.IntN(12)
		rows := make([]*Transaction, n)
		for i := range rows {
			k := kinds[rng.IntN(len(kinds))]
			// Distinct CreatedAt values, so the order is total.
			rows[i] = orderRow(k.typ, 1+rng.IntN(3), k.total, t0.Add(time.Duration(i)*time.Second))
		}

		first := slices.Clone(rows)
		sortLedger(first)
		for i := 1; i < len(first); i++ {
			a, b := first[i-1], first[i]
			switch {
			case a.Date.Time().After(b.Date.Time()):
				t.Fatalf("seed %d: %s before %s: dates out of order\n%s", seed, a.Type, b.Type, describeOrder(first))
			case !a.Date.Time().Equal(b.Date.Time()):
			case a.removesShares() && !b.removesShares():
				t.Fatalf("seed %d: a removal before an addition on one date\n%s", seed, describeOrder(first))
			case a.removesShares() == b.removesShares() && a.CreatedAt.Time().After(b.CreatedAt.Time()):
				t.Fatalf("seed %d: rows of one kind out of CreatedAt order\n%s", seed, describeOrder(first))
			}
		}

		shuffled := slices.Clone(rows)
		rng.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		sortLedger(shuffled)
		if !slices.Equal(first, shuffled) {
			t.Fatalf("seed %d: the order depends on the input order\n%s\nand\n%s", seed, describeOrder(first), describeOrder(shuffled))
		}
	}
}

// TestUpdateShareAddition_MovedOntoARemovalDate moves a buy or a reinvest to
// the date of a later row that needs its shares. The moved row is written
// after that row, and it must still replay before it.
func TestUpdateShareAddition_MovedOntoARemovalDate(t *testing.T) {
	t.Parallel()
	t.Run("a buy moved to the date of the sell that needs it", func(t *testing.T) {
		f := newAvgFixture(t, "HMBA")
		bought := f.buy(t, avgDay(time.January, 2), "10", "10.00")
		f.sell(t, avgDay(time.March, 1), "10")
		price := types.MustNewMoney("12.00")

		if _, err := f.env.editSvc.UpdateBuy(t.Context(), bought.ID, f.acct.ID, f.sec.ID, avgDay(time.March, 1), types.MustNewQuantity("10"), nil, &price, types.ZeroMoney, ""); err != nil {
			t.Fatalf("UpdateBuy() error = %v (the moved buy replayed after the same-day sell)", err)
		}
		f.wantPosition(t, "0", "0")
		if _, err := f.env.svc.RebuildPositions(t.Context(), f.acct.ID); err != nil {
			t.Errorf("RebuildPositions() error = %v", err)
		}
	})

	t.Run("a reinvest moved to the date of the fee liquidation that needs it", func(t *testing.T) {
		f := newAvgFixture(t, "HMBB")
		f.buy(t, avgDay(time.January, 2), "10", "10.00")
		reinvested := f.reinvest(t, avgDay(time.January, 15), "2", "20.00")
		f.feeLiquidation(t, avgDay(time.March, 1), "11")
		price := types.MustNewMoney("20.00")

		if _, err := f.env.editSvc.UpdateReinvestDividend(t.Context(), reinvested.ID, f.acct.ID, f.sec.ID, avgDay(time.March, 1), types.MustNewQuantity("2"), nil, &price, ""); err != nil {
			t.Fatalf("UpdateReinvestDividend() error = %v (the moved reinvest replayed after the same-day fee liquidation)", err)
		}
		// 10 @ 10 and 2 @ 20 is 12 @ 11.66666667; the fee liquidation takes 11.
		f.wantPosition(t, "1", "11.66666667")
	})

	t.Run("a buy moved to the date of the share transfer that needs it", func(t *testing.T) {
		f := newAvgFixture(t, "HMBC")
		dest := createInvAccount(t, f.env.accountRepo, "Other Brokerage")
		bought := f.buy(t, avgDay(time.January, 2), "10", "10.00")
		if _, err := f.env.svc.TransferShares(t.Context(), f.acct.ID, dest.ID, f.sec.ID, avgDay(time.March, 1), types.MustNewQuantity("10"), "", nil); err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}
		price := types.MustNewMoney("10.00")

		if _, err := f.env.editSvc.UpdateBuy(t.Context(), bought.ID, f.acct.ID, f.sec.ID, avgDay(time.March, 1), types.MustNewQuantity("10"), nil, &price, types.ZeroMoney, ""); err != nil {
			t.Fatalf("UpdateBuy() error = %v (the moved buy replayed after the same-day transfer)", err)
		}
		f.wantPosition(t, "0", "0")
		assertPositionMatchesReplay(t, f.env, dest.ID, f.sec.ID)
	})

	t.Run("a sell edited on its date sees a buy of that date written after it", func(t *testing.T) {
		f := newAvgFixture(t, "HMBD")
		f.buy(t, avgDay(time.January, 2), "10", "10.00")
		sold := f.sell(t, avgDay(time.March, 1), "10")
		f.buy(t, avgDay(time.March, 1), "5", "16.00")
		price := types.MustNewMoney("50.00")

		// The edit keeps the sell's CreatedAt, which is before the second
		// buy's. The buy still comes first, so the sell can take 12.
		if _, err := f.env.editSvc.UpdateSell(t.Context(), sold.ID, f.acct.ID, f.sec.ID, avgDay(time.March, 1), types.MustNewQuantity("12"), nil, &price, types.ZeroMoney, "", nil); err != nil {
			t.Fatalf("UpdateSell() error = %v (the sell did not see the same-day buy)", err)
		}
		// 10 @ 10 and 5 @ 16 is 15 @ 12; the sell takes 12.
		f.wantPosition(t, "3", "12")
	})
}

// TestPlanLotBackfill_SameDayRemovalWrittenFirst: enable-lots replays the
// ledger in the same order. A sell written before a buy of its date must
// consume that buy's lot, not report a shortfall.
func TestPlanLotBackfill_SameDayRemovalWrittenFirst(t *testing.T) {
	t.Parallel()
	f := newAvgFixture(t, "HMBE")
	bought := f.buy(t, avgDay(time.January, 2), "10", "10.00")
	sold := f.sell(t, avgDay(time.March, 1), "10")
	price := types.MustNewMoney("10.00")
	moved, err := f.env.editSvc.UpdateBuy(t.Context(), bought.ID, f.acct.ID, f.sec.ID, avgDay(time.March, 1), types.MustNewQuantity("10"), nil, &price, types.ZeroMoney, "")
	if err != nil {
		t.Fatalf("UpdateBuy() error = %v", err)
	}
	if !moved.CreatedAt.Time().After(sold.CreatedAt.Time()) {
		t.Fatalf("the moved buy was written at %v, not after the sell at %v", moved.CreatedAt.Time(), sold.CreatedAt.Time())
	}

	plan, err := f.env.svc.PlanLotBackfill(t.Context(), f.acct.ID, LotMethodFIFO)
	if err != nil {
		t.Fatalf("PlanLotBackfill() error = %v", err)
	}
	if len(plan.Shortfalls) != 0 {
		t.Errorf("plan shortfalls = %+v, want none", plan.Shortfalls)
	}
	if len(plan.Lots) != 1 || !plan.Lots[0].Closed {
		t.Fatalf("plan lots = %+v, want the moved buy's lot, closed by the sell", plan.Lots)
	}
	if len(plan.Junctions) != 1 || plan.Junctions[0].TransactionID != sold.ID || plan.Junctions[0].Shares.String() != "10" {
		t.Errorf("plan junctions = %+v, want the sell taking 10 shares", plan.Junctions)
	}
}

// TestPerformance_SameDayRemovalWrittenFirst: the performance walk clamps a
// removal it cannot cover to zero shares. A sell written before a buy of its
// date then left the buy's shares in the account, and the return counted
// shares the account no longer held.
func TestPerformance_SameDayRemovalWrittenFirst(t *testing.T) {
	t.Parallel()
	f := newAvgFixture(t, "HMBF")
	start := types.NewDate(2024, time.January, 2)
	sellDay := types.NewDate(2024, time.June, 3)
	end := types.NewDate(2024, time.July, 1)

	deposit(t, f.env, f.acct.ID, start, "1000")
	bought := f.buy(t, start, "10", "100.00")
	price := types.MustNewMoney("100.00")
	if _, err := f.env.svc.Sell(t.Context(), f.acct.ID, f.sec.ID, sellDay, types.MustNewQuantity("10"), nil, &price, types.ZeroMoney, "", nil); err != nil {
		t.Fatalf("Sell() error = %v", err)
	}
	if _, err := f.env.editSvc.UpdateBuy(t.Context(), bought.ID, f.acct.ID, f.sec.ID, sellDay, types.MustNewQuantity("10"), nil, &price, types.ZeroMoney, ""); err != nil {
		t.Fatalf("UpdateBuy() error = %v", err)
	}
	addPrice(t, f.env, f.sec.ID, end, "200")

	val, err := f.env.valSvc.GetAccountValuation(t.Context(), f.acct.ID, end, ValuationOptions{})
	if err != nil {
		t.Fatalf("GetAccountValuation() error = %v", err)
	}
	// The account holds its $1000 in cash from start to end. Ten shares
	// left over at $200 would make the return 200%.
	requirePct(t, "TWR", val.TimeWeightedReturnPct, 0, 1e-6)
	requirePct(t, "IRR", val.MoneyWeightedReturnPct, 0, 1e-6)
}
