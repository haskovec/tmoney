package investment

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/types"
)

// CRIT-17. A delete, or an edit, which reverses its row first, undoes a row's
// effect on the lots or the position. A corporate action that ran after the
// row changed them too:
//
//   - A split scales only the lots that are open. A lot that a sale closed
//     before the split keeps its pre-split units, so a delete of that sale
//     gave back 10 pre-split shares at $100, not 20 at $50. The lot now gets
//     the splits that ran while it was closed before it opens again.
//   - A spin-off lowers the cost of the open lots and gives the account
//     shares of the new security; a merger closes the lots and opens lots of
//     the target. Undoing a row dated on or before one of them would leave
//     its result as it is, so it is refused.
//   - A position that does not track lots and that no replay can rebuild (the
//     security has a merger or a spin-off) is changed in steps. A step is in
//     the units and at the cost of the row, so a row dated on or before a
//     split, a spin-off or a merger of the security, or a merger or a
//     spin-off that gave it shares, cannot be undone by steps, and it is
//     refused.

// investmentTables returns every row of the tables that an investment delete
// or edit writes.
func investmentTables(t *testing.T, env *testCAServiceEnv) string {
	t.Helper()
	var b strings.Builder
	for _, table := range []string{
		"investment_transactions",
		"investment_lots",
		"investment_transaction_lots",
		"investment_positions",
		"corporate_actions",
		"security_prices",
	} {
		fmt.Fprintf(&b, "%s:\n", table)
		for _, row := range dumpTable(t, env.db, table) {
			fmt.Fprintf(&b, "  %s\n", row)
		}
	}
	return b.String()
}

// dumpTable returns each row of table as "column=value" pairs, sorted.
func dumpTable(t *testing.T, database *db.DB, table string) []string {
	t.Helper()
	rows, err := database.Conn().QueryContext(t.Context(), "SELECT * FROM "+table)
	if err != nil {
		t.Fatalf("query %s: %v", table, err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatalf("columns of %s: %v", table, err)
	}
	var out []string
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatalf("scan %s: %v", table, err)
		}
		fields := make([]string, len(cols))
		for i, col := range cols {
			fields[i] = fmt.Sprintf("%s=%v", col, vals[i])
		}
		out = append(out, strings.Join(fields, " "))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows of %s: %v", table, err)
	}
	slices.Sort(out)
	return out
}

// assertRefusedUnchanged checks that err is a refusal of type E and that the
// tables are as before.
func assertRefusedUnchanged[E error](t *testing.T, env *testCAServiceEnv, what string, err error, before string) {
	t.Helper()
	if _, ok := errors.AsType[E](err); !ok {
		var want E
		t.Errorf("%s: error = %v (%T), want %T", what, err, err, want)
	}
	if after := investmentTables(t, env); after != before {
		t.Errorf("%s: a refused change wrote to the tables\nbefore:\n%s\nafter:\n%s", what, before, after)
	}
}

// assertLotCost checks a lot's cost per share.
func assertLotCost(t *testing.T, env *testCAServiceEnv, id types.ID, want string) {
	t.Helper()
	lot, err := env.lotRepo.GetByID(t.Context(), id)
	if err != nil {
		t.Fatalf("GetByID(%s) error = %v", id, err)
	}
	if !lot.CostPerShare.Equal(bm(want)) {
		t.Errorf("lot cost per share = %s, want %s", lot.CostPerShare, want)
	}
}

// day returns a date in 2024.
func day(month time.Month, d int) types.Date { return types.NewDate(2024, month, d) }

// A sale that closed its lot before a 2:1 split: the split skipped the closed
// lot, so it is still 10 shares at $100. A delete of the sale opens the lot
// with the split it missed: 20 of 20 shares at $50. Before the fix it opened
// as 10 of 10 at $100, in pre-split units.
func TestDeleteLotSale_ClosedLotAcrossSplit_OpensInPostSplitUnits(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"sell", "fee liquidation", "share transfer out", "share transfer in"} {
		t.Run(kind, func(t *testing.T) {
			env, acct, sec := basisEnv(t)
			dest := createLotTrackingAccount(t, env.accountRepo, "Cedar Retirement IRA")
			lot := basisBuy(t, env, acct, sec, day(time.January, 10), bq("10"), bm("100"))
			alloc := []SellLotAllocation{{LotID: lot.ID, Shares: bq("10")}}
			price := bm("150")
			var del types.ID
			switch kind {
			case "sell":
				del = basisSell(t, env, acct, sec, day(time.February, 1), lot.ID, bq("10"), price).ID
			case "fee liquidation":
				txn, err := env.invSvc.FeeLiquidation(t.Context(), acct, sec, day(time.February, 1), bq("10"), nil, &price, types.ZeroMoney, "", alloc)
				if err != nil {
					t.Fatalf("FeeLiquidation() error = %v", err)
				}
				del = txn.ID
			default:
				res, err := env.invSvc.TransferShares(t.Context(), acct, dest.ID, sec, day(time.February, 1), bq("10"), "", alloc)
				if err != nil {
					t.Fatalf("TransferShares() error = %v", err)
				}
				del = res.SourceTransaction.ID
				if kind == "share transfer in" {
					del = res.DestinationTransaction.ID
				}
			}
			if _, err := env.caSvc.Split(t.Context(), sec, day(time.March, 1), SplitParams{Numerator: 2, Denominator: 1}); err != nil {
				t.Fatalf("Split() error = %v", err)
			}
			assertLot(t, env, lot.ID, "0", "10", true)

			if err := env.invSvc.DeleteTransaction(t.Context(), del); err != nil {
				t.Fatalf("DeleteTransaction() error = %v", err)
			}
			assertLot(t, env, lot.ID, "20", "20", false)
			assertLotCost(t, env, lot.ID, "50")
			assertLotBalances(t, env, lot.ID)
			assertRealizedGain(t, env, acct, sec, "0")
			destLots, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), dest.ID, sec, true)
			if err != nil {
				t.Fatalf("ListByAccountAndSecurity() error = %v", err)
			}
			if len(destLots) != 0 {
				t.Errorf("the destination still has %d lots after the transfer was deleted", len(destLots))
			}
		})
	}
}

// A lot gets only the splits that ran while it was closed. A sale of 4 before
// a 3:1 split leaves the lot open, so the split scales it (18 of 30 at $40).
// A second sale closes it, and a 2:1 split then skips it. A delete of the
// first sale gives the lot the 2:1 split, not the 3:1 again: 60 original
// shares at $20, the second sale's 18 shares become 36 lot shares, and the
// first sale gives back its 12 lot shares as 24.
func TestDeleteLotSale_ClosedLotGetsOnlyTheSplitsItMissed(t *testing.T) {
	t.Parallel()
	env, acct, sec := basisEnv(t)
	lot := basisBuy(t, env, acct, sec, day(time.January, 10), bq("10"), bm("120"))
	first := basisSell(t, env, acct, sec, day(time.February, 1), lot.ID, bq("4"), bm("150"))
	if _, err := env.caSvc.Split(t.Context(), sec, day(time.March, 1), SplitParams{Numerator: 3, Denominator: 1}); err != nil {
		t.Fatalf("Split(3:1) error = %v", err)
	}
	assertLot(t, env, lot.ID, "18", "30", false)
	second := basisSell(t, env, acct, sec, day(time.April, 1), lot.ID, bq("18"), bm("50"))
	if _, err := env.caSvc.Split(t.Context(), sec, day(time.May, 1), SplitParams{Numerator: 2, Denominator: 1}); err != nil {
		t.Fatalf("Split(2:1) error = %v", err)
	}
	assertLot(t, env, lot.ID, "0", "30", true)

	if err := env.invSvc.DeleteTransaction(t.Context(), first.ID); err != nil {
		t.Fatalf("DeleteTransaction(first) error = %v", err)
	}
	assertLot(t, env, lot.ID, "24", "60", false)
	assertLotCost(t, env, lot.ID, "20")
	assertLotBalances(t, env, lot.ID)
	// (50 − 40) × 18: the second sale keeps its gain.
	assertRealizedGain(t, env, acct, sec, "180")
	junctions, err := env.transactionLotRepo.GetByTransaction(t.Context(), second.ID)
	if err != nil || len(junctions) != 1 {
		t.Fatalf("GetByTransaction() = %v, %v; want 1 junction", junctions, err)
	}
	if j := junctions[0]; !j.Shares.Equal(bq("18")) || !j.LotShares.Equal(bq("36")) || !j.CostPerShare.Money.Equal(bm("40")) {
		t.Errorf("second sale junction: shares %s lot_shares %s cost %s, want 18, 36, 40", j.Shares, j.LotShares, j.CostPerShare.Money)
	}

	// The lot is open now, in the units of both splits.
	if err := env.invSvc.DeleteTransaction(t.Context(), second.ID); err != nil {
		t.Fatalf("DeleteTransaction(second) error = %v", err)
	}
	assertLot(t, env, lot.ID, "60", "60", false)
	assertRealizedGain(t, env, acct, sec, "0")
}

// A split that a reversal removed is not given to the lot again: the split ran
// while the lot was closed, and its reversal skipped the lot too.
func TestDeleteLotSale_ClosedLotSplitReversed(t *testing.T) {
	t.Parallel()
	env, acct, sec := basisEnv(t)
	lot := basisBuy(t, env, acct, sec, day(time.January, 10), bq("10"), bm("100"))
	sell := basisSell(t, env, acct, sec, day(time.February, 1), lot.ID, bq("10"), bm("150"))
	ca, err := env.caSvc.Split(t.Context(), sec, day(time.March, 1), SplitParams{Numerator: 2, Denominator: 1})
	if err != nil {
		t.Fatalf("Split() error = %v", err)
	}
	if err := env.caSvc.DeleteAction(t.Context(), ca.ID); err != nil {
		t.Fatalf("DeleteAction() error = %v", err)
	}
	if err := env.invSvc.DeleteTransaction(t.Context(), sell.ID); err != nil {
		t.Fatalf("DeleteTransaction() error = %v", err)
	}
	assertLot(t, env, lot.ID, "10", "10", false)
	assertLotCost(t, env, lot.ID, "100")
}

// A spin-off on or after a row of a lot-tracked account has changed the lots
// after the row: it lowered their cost and gave the account shares of the
// new security. A delete or an edit of the row is refused, and nothing is
// written. Before the fix, a delete of a sale gave its shares back at the
// lowered cost with no shares of the new security, and a delete of a buy left
// the new security's lot that came from the deleted lot.
func TestReverseLotRow_BeforeSpinOff_Refused(t *testing.T) {
	t.Parallel()
	type setup struct {
		env    *testCAServiceEnv
		acct   types.ID
		dest   types.ID
		parent types.ID
		lot    *Lot
		other  *Lot
	}
	build := func(t *testing.T) setup {
		t.Helper()
		env, acct, parent := basisEnv(t)
		dest := createLotTrackingAccount(t, env.accountRepo, "Cedar Retirement IRA")
		return setup{
			env: env, acct: acct, dest: dest.ID, parent: parent,
			lot:   basisBuy(t, env, acct, parent, day(time.January, 10), bq("10"), bm("60")),
			other: basisBuy(t, env, acct, parent, day(time.January, 15), bq("6"), bm("70")),
		}
	}
	spinOff := func(t *testing.T, s setup, date types.Date) {
		t.Helper()
		child := createSec(t, s.env.secRepo, "ACMC").ID
		if _, err := s.env.caSvc.SpinOff(t.Context(), s.parent, child, date,
			SpinOffParams{ShareRatio: 0.5, ParentAllocationPct: 80}, bm("5")); err != nil {
			t.Fatalf("SpinOff() error = %v", err)
		}
	}
	price := bm("75")
	refused := assertRefusedUnchanged[*RowBeforeCorporateActionError]

	t.Run("a sale from a lot that is still open", func(t *testing.T) {
		s := build(t)
		sell := basisSell(t, s.env, s.acct, s.parent, day(time.February, 1), s.lot.ID, bq("3"), price)
		spinOff(t, s, day(time.March, 1))
		before := investmentTables(t, s.env)
		refused(t, s.env, "delete", s.env.invSvc.DeleteTransaction(t.Context(), sell.ID), before)
		_, err := s.env.editSvc.UpdateSell(t.Context(), sell.ID, s.acct, s.parent, day(time.April, 1), bq("3"), nil, &price, types.ZeroMoney, "",
			[]SellLotAllocation{{LotID: s.lot.ID, Shares: bq("3")}})
		refused(t, s.env, "edit to a date after the spin-off", err, before)
	})

	t.Run("a sale that closed its lot", func(t *testing.T) {
		s := build(t)
		sell := basisSell(t, s.env, s.acct, s.parent, day(time.February, 1), s.lot.ID, bq("10"), price)
		spinOff(t, s, day(time.March, 1))
		refused(t, s.env, "delete", s.env.invSvc.DeleteTransaction(t.Context(), sell.ID), investmentTables(t, s.env))
	})

	t.Run("a sale on the spin-off date", func(t *testing.T) {
		s := build(t)
		sell := basisSell(t, s.env, s.acct, s.parent, day(time.March, 1), s.lot.ID, bq("3"), price)
		spinOff(t, s, day(time.March, 1))
		refused(t, s.env, "delete", s.env.invSvc.DeleteTransaction(t.Context(), sell.ID), investmentTables(t, s.env))
	})

	t.Run("a fee liquidation", func(t *testing.T) {
		s := build(t)
		fee, err := s.env.invSvc.FeeLiquidation(t.Context(), s.acct, s.parent, day(time.February, 1), bq("2"), nil, &price, types.ZeroMoney, "",
			[]SellLotAllocation{{LotID: s.lot.ID, Shares: bq("2")}})
		if err != nil {
			t.Fatalf("FeeLiquidation() error = %v", err)
		}
		spinOff(t, s, day(time.March, 1))
		refused(t, s.env, "delete", s.env.invSvc.DeleteTransaction(t.Context(), fee.ID), investmentTables(t, s.env))
	})

	t.Run("a buy", func(t *testing.T) {
		s := build(t)
		spinOff(t, s, day(time.March, 1))
		before := investmentTables(t, s.env)
		refused(t, s.env, "delete", s.env.invSvc.DeleteTransaction(t.Context(), s.lot.SourceTransactionID), before)
		buyPrice := bm("61")
		_, err := s.env.editSvc.UpdateBuy(t.Context(), s.lot.SourceTransactionID, s.acct, s.parent, day(time.January, 10), bq("10"), nil, &buyPrice, types.ZeroMoney, "")
		refused(t, s.env, "edit", err, before)
	})

	t.Run("a share transfer, from either leg", func(t *testing.T) {
		s := build(t)
		res, err := s.env.invSvc.TransferShares(t.Context(), s.acct, s.dest, s.parent, day(time.February, 1), bq("4"), "",
			[]SellLotAllocation{{LotID: s.lot.ID, Shares: bq("4")}})
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}
		spinOff(t, s, day(time.March, 1))
		before := investmentTables(t, s.env)
		refused(t, s.env, "delete of the source leg", s.env.invSvc.DeleteTransaction(t.Context(), res.SourceTransaction.ID), before)
		refused(t, s.env, "delete of the destination leg", s.env.invSvc.DeleteTransaction(t.Context(), res.DestinationTransaction.ID), before)
	})

	t.Run("a sale after the spin-off can still be deleted", func(t *testing.T) {
		s := build(t)
		spinOff(t, s, day(time.March, 1))
		sell := basisSell(t, s.env, s.acct, s.parent, day(time.April, 1), s.lot.ID, bq("3"), price)
		if err := s.env.invSvc.DeleteTransaction(t.Context(), sell.ID); err != nil {
			t.Fatalf("DeleteTransaction() error = %v", err)
		}
		// 60 × 80%.
		assertLot(t, s.env, s.lot.ID, "10", "10", false)
		assertLotCost(t, s.env, s.lot.ID, "48")
	})
}

// A spin-off that ran while a lot was closed skipped the lot, even when it is
// dated before the sale that closed it. The lot cannot get it when it opens
// again, so the delete is refused. Before the fix the lot opened at its full
// cost, and the shares that it gave back got no shares of the new security.
// SpinOff now refuses such a date (HIGH-17), but a file can hold a spin-off
// recorded before that.
func TestDeleteLotSale_ClosedLotMissedSpinOff_Refused(t *testing.T) {
	t.Parallel()
	env, acct, parent := basisEnv(t)
	child := createSec(t, env.secRepo, "ACMC").ID
	lot := basisBuy(t, env, acct, parent, day(time.January, 10), bq("10"), bm("60"))
	basisBuy(t, env, acct, parent, day(time.January, 15), bq("6"), bm("70"))
	sell := basisSell(t, env, acct, parent, day(time.April, 1), lot.ID, bq("10"), bm("75"))
	legacySpinOff(t, env, parent, child, day(time.March, 1), SpinOffParams{ShareRatio: 0.5, ParentAllocationPct: 80}, bm("5"))
	assertRefusedUnchanged[*RowBeforeCorporateActionError](t, env, "delete",
		env.invSvc.DeleteTransaction(t.Context(), sell.ID), investmentTables(t, env))
}

// A merger on or after a sale of a lot-tracked account closed the lots and
// opened lots of the target. A delete or an edit of the sale would open a lot
// of a security that the merger ended, so it is refused. Before the fix an
// edit to fewer shares left the source lot open with the rest.
func TestReverseLotSale_BeforeMerger_Refused(t *testing.T) {
	t.Parallel()
	env, acct, sec := basisEnv(t)
	target := createSec(t, env.secRepo, "ACMT").ID
	lot := basisBuy(t, env, acct, sec, day(time.January, 10), bq("10"), bm("100"))
	price := bm("150")
	sell := basisSell(t, env, acct, sec, day(time.February, 1), lot.ID, bq("4"), price)
	if _, err := env.caSvc.Merger(t.Context(), sec, target, day(time.March, 1), MergerParams{ExchangeRatio: paramDec("2")}); err != nil {
		t.Fatalf("Merger() error = %v", err)
	}
	before := investmentTables(t, env)
	refused := assertRefusedUnchanged[*RowBeforeCorporateActionError]
	refused(t, env, "delete", env.invSvc.DeleteTransaction(t.Context(), sell.ID), before)
	_, err := env.editSvc.UpdateSell(t.Context(), sell.ID, acct, sec, day(time.February, 1), bq("3"), nil, &price, types.ZeroMoney, "",
		[]SellLotAllocation{{LotID: lot.ID, Shares: bq("3")}})
	refused(t, env, "edit to fewer shares", err, before)
}

// A position that does not track lots, in a security with a spin-off, is
// replayed from the ledger (HIGH-51). A row dated on or before the spin-off
// is refused: the spin-off gave shares of the new security for the shares
// held with it. Before CRIT-17, a delete of a buy made before a spin-off took
// its full cost out of a position whose cost the spin-off had lowered (10 @
// 68, not 10 @ 80). A row dated before a later split, and after the
// spin-off, is undone by the replay, which gives it the split; the steps
// refused it, because they would have given back its shares in pre-split
// units (TestReverse_PositionThatDisagreesWithASpinOff keeps that for a
// position that no replay rebuilds).
func TestReverseAverageCostRow_AroundCorporateActions(t *testing.T) {
	t.Parallel()
	env := createCATestEnv(t)
	acct := createInvAccount(t, env.accountRepo, "Average Brokerage")
	dest := createInvAccount(t, env.accountRepo, "Average IRA")
	parent := createSec(t, env.secRepo, "PARN").ID
	child := createSec(t, env.secRepo, "PARC").ID
	if _, err := env.invSvc.Deposit(t.Context(), acct.ID, day(time.January, 2), bm("1000000.00"), ""); err != nil {
		t.Fatalf("Deposit() error = %v", err)
	}
	buy := func(date types.Date, shares, price string) *Transaction {
		t.Helper()
		p := bm(price)
		txn, err := env.invSvc.Buy(t.Context(), acct.ID, parent, date, bq(shares), nil, &p, types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("Buy() error = %v", err)
		}
		return txn
	}
	sell := func(date types.Date, shares string) *Transaction {
		t.Helper()
		p := bm("110")
		txn, err := env.invSvc.Sell(t.Context(), acct.ID, parent, date, bq(shares), nil, &p, types.ZeroMoney, "", nil)
		if err != nil {
			t.Fatalf("Sell() error = %v", err)
		}
		return txn
	}

	buy(day(time.January, 10), "10", "100")
	second := buy(day(time.February, 1), "5", "120")
	early := sell(day(time.February, 15), "3")
	transfer, err := env.invSvc.TransferShares(t.Context(), acct.ID, dest.ID, parent, day(time.February, 20), bq("2"), "", nil)
	if err != nil {
		t.Fatalf("TransferShares() error = %v", err)
	}
	if _, err := env.caSvc.SpinOff(t.Context(), parent, child, day(time.March, 1),
		SpinOffParams{ShareRatio: 0.5, ParentAllocationPct: 80}, bm("5")); err != nil {
		t.Fatalf("SpinOff() error = %v", err)
	}
	late := buy(day(time.April, 1), "2", "90")
	lateSell := sell(day(time.April, 15), "1")
	if _, err := env.caSvc.Split(t.Context(), parent, day(time.May, 1), SplitParams{Numerator: 2, Denominator: 1}); err != nil {
		t.Fatalf("Split() error = %v", err)
	}
	afterSplit := sell(day(time.June, 1), "2")

	refused := assertRefusedUnchanged[*RowBeforeCorporateActionError]
	before := investmentTables(t, env)
	refused(t, env, "delete of a buy before the spin-off", env.invSvc.DeleteTransaction(t.Context(), second.ID), before)
	refused(t, env, "delete of a sale before the spin-off", env.invSvc.DeleteTransaction(t.Context(), early.ID), before)
	refused(t, env, "delete of a share transfer before the spin-off", env.invSvc.DeleteTransaction(t.Context(), transfer.SourceTransaction.ID), before)

	// 15 @ 106.66666667 before the spin-off, which keeps 80% of the cost: 10
	// @ 85.33333334 after the sale and the transfer, and 20 @ 42.66666667
	// after the split.
	wantPos := func(what, shares, avg string) {
		t.Helper()
		pos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), acct.ID, parent)
		if err != nil {
			t.Fatalf("GetByAccountAndSecurity() error = %v", err)
		}
		if !pos.Shares.Equal(bq(shares)) || !pos.AverageCostPerShare.Equal(bm(avg)) {
			t.Errorf("%s: position = %s @ %s, want %s @ %s", what, pos.Shares, pos.AverageCostPerShare, shares, avg)
		}
	}
	for _, step := range []struct {
		what   string
		row    *Transaction
		shares string
	}{
		{"delete of a buy before the split", late, "16"},
		{"delete of a sale before the split", lateSell, "18"},
		{"delete of a sale after the split", afterSplit, "20"},
	} {
		if err := env.invSvc.DeleteTransaction(t.Context(), step.row.ID); err != nil {
			t.Fatalf("%s: error = %v", step.what, err)
		}
		wantPos(step.what, step.shares, "42.66666667")
	}
}

// A merger adds shares to its target, and a spin-off to its new security, at
// the cost that it moved, with an exchange row on its date. In an account that
// does not track lots, the position of such a security is replayed from the
// ledger (HIGH-51), so a row of it dated before the action can be undone: the
// replay places the action's shares after it. Steps gave a deleted sale of
// the target made before the merger its 4 shares back at the average that the
// merger's shares lowered: 20 @ 68.75, not 20 @ 75, so CRIT-17 refused it.
func TestReverseAverageCostRow_BeforeActionOnTarget(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (*testCAServiceEnv, types.ID) {
		t.Helper()
		env := createCATestEnv(t)
		acct := createInvAccount(t, env.accountRepo, "Average Brokerage")
		if _, err := env.invSvc.Deposit(t.Context(), acct.ID, day(time.January, 2), bm("1000000.00"), ""); err != nil {
			t.Fatalf("Deposit() error = %v", err)
		}
		return env, acct.ID
	}
	buy := func(t *testing.T, env *testCAServiceEnv, acct, sec types.ID, date types.Date, shares, price string) {
		t.Helper()
		p := bm(price)
		if _, err := env.invSvc.Buy(t.Context(), acct, sec, date, bq(shares), nil, &p, types.ZeroMoney, ""); err != nil {
			t.Fatalf("Buy() error = %v", err)
		}
	}
	sell := func(t *testing.T, env *testCAServiceEnv, acct, sec types.ID, date types.Date, shares string) *Transaction {
		t.Helper()
		p := bm("110")
		txn, err := env.invSvc.Sell(t.Context(), acct, sec, date, bq(shares), nil, &p, types.ZeroMoney, "", nil)
		if err != nil {
			t.Fatalf("Sell() error = %v", err)
		}
		return txn
	}
	wantPos := func(t *testing.T, env *testCAServiceEnv, acct, sec types.ID, shares, avg string) {
		t.Helper()
		pos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), acct, sec)
		if err != nil {
			t.Fatalf("GetByAccountAndSecurity() error = %v", err)
		}
		if !pos.Shares.Equal(bq(shares)) || !pos.AverageCostPerShare.Equal(bm(avg)) {
			t.Errorf("position = %s @ %s, want %s @ %s", pos.Shares, pos.AverageCostPerShare, shares, avg)
		}
	}

	t.Run("the target of a merger", func(t *testing.T) {
		env, acct := setup(t)
		old := createSec(t, env.secRepo, "OLDM").ID
		target := createSec(t, env.secRepo, "NEWM").ID
		buy(t, env, acct, target, day(time.January, 10), "10", "100")
		buy(t, env, acct, old, day(time.January, 15), "10", "50")
		early := sell(t, env, acct, target, day(time.February, 1), "4")
		if _, err := env.caSvc.Merger(t.Context(), old, target, day(time.March, 1), MergerParams{ExchangeRatio: paramDec("1")}); err != nil {
			t.Fatalf("Merger() error = %v", err)
		}
		late := sell(t, env, acct, target, day(time.April, 1), "1")

		// 10 @ 100 and the merger's 10 @ 50, less the April sale.
		if err := env.invSvc.DeleteTransaction(t.Context(), early.ID); err != nil {
			t.Fatalf("DeleteTransaction(before the merger) error = %v", err)
		}
		wantPos(t, env, acct, target, "19", "75")
		if err := env.invSvc.DeleteTransaction(t.Context(), late.ID); err != nil {
			t.Fatalf("DeleteTransaction(after the merger) error = %v", err)
		}
		wantPos(t, env, acct, target, "20", "75")
	})

	t.Run("the new security of a spin-off", func(t *testing.T) {
		env, acct := setup(t)
		parent := createSec(t, env.secRepo, "PARS").ID
		child := createSec(t, env.secRepo, "CHLD").ID
		buy(t, env, acct, parent, day(time.January, 10), "10", "100")
		buy(t, env, acct, child, day(time.January, 15), "10", "30")
		early := sell(t, env, acct, child, day(time.February, 1), "4")
		if _, err := env.caSvc.SpinOff(t.Context(), parent, child, day(time.March, 1),
			SpinOffParams{ShareRatio: 0.5, ParentAllocationPct: 80}, bm("5")); err != nil {
			t.Fatalf("SpinOff() error = %v", err)
		}

		// 10 @ 30 and the spin-off's 5 @ 40.
		if err := env.invSvc.DeleteTransaction(t.Context(), early.ID); err != nil {
			t.Fatalf("DeleteTransaction(before the spin-off) error = %v", err)
		}
		wantPos(t, env, acct, child, "15", "33.33333333")
	})

	// A merger or a spin-off changes only the accounts that held its
	// security. In an account that held only the target or the new security,
	// it changed nothing, so a row before it can still be undone in steps.
	// Before the fix, each such row was refused.
	otherAccount := func(t *testing.T, env *testCAServiceEnv) types.ID {
		t.Helper()
		acct := createInvAccount(t, env.accountRepo, "Other Brokerage")
		if _, err := env.invSvc.Deposit(t.Context(), acct.ID, day(time.January, 2), bm("1000000.00"), ""); err != nil {
			t.Fatalf("Deposit() error = %v", err)
		}
		return acct.ID
	}
	deleteAndCheck := func(t *testing.T, env *testCAServiceEnv, txn *Transaction, sec types.ID, shares, cost string) {
		t.Helper()
		if err := env.invSvc.DeleteTransaction(t.Context(), txn.ID); err != nil {
			t.Fatalf("DeleteTransaction(before the action, in an account it did not change) error = %v", err)
		}
		pos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), txn.AccountID, sec)
		if err != nil {
			t.Fatalf("GetByAccountAndSecurity() error = %v", err)
		}
		if !pos.Shares.Equal(bq(shares)) || !pos.AverageCostPerShare.Equal(bm(cost)) {
			t.Errorf("position = %s @ %s, want %s @ %s", pos.Shares, pos.AverageCostPerShare, shares, cost)
		}
	}

	t.Run("the target of a merger, in an account that did not hold the merged security", func(t *testing.T) {
		env, holder := setup(t)
		other := otherAccount(t, env)
		old := createSec(t, env.secRepo, "OLDM").ID
		target := createSec(t, env.secRepo, "NEWM").ID
		buy(t, env, holder, old, day(time.January, 15), "10", "50")
		buy(t, env, other, target, day(time.January, 10), "10", "100")
		early := sell(t, env, other, target, day(time.February, 1), "4")
		if _, err := env.caSvc.Merger(t.Context(), old, target, day(time.March, 1), MergerParams{ExchangeRatio: paramDec("1")}); err != nil {
			t.Fatalf("Merger() error = %v", err)
		}

		deleteAndCheck(t, env, early, target, "10", "100")
	})

	t.Run("the new security of a spin-off, in an account that did not hold the parent", func(t *testing.T) {
		env, holder := setup(t)
		other := otherAccount(t, env)
		parent := createSec(t, env.secRepo, "PARS").ID
		child := createSec(t, env.secRepo, "CHLD").ID
		buy(t, env, holder, parent, day(time.January, 10), "10", "100")
		buy(t, env, other, child, day(time.January, 15), "10", "30")
		early := sell(t, env, other, child, day(time.February, 1), "4")
		if _, err := env.caSvc.SpinOff(t.Context(), parent, child, day(time.March, 1),
			SpinOffParams{ShareRatio: 0.5, ParentAllocationPct: 80}, bm("5")); err != nil {
			t.Fatalf("SpinOff() error = %v", err)
		}

		deleteAndCheck(t, env, early, child, "10", "30")
	})

	// Two mergers into one target on one date write the same exchange rows.
	// The second merger was recorded after the sale and gave shares to the
	// other account only, so it does not stop the delete of the sale. Before
	// the fix, the exchange row of the first merger counted for the second.
	t.Run("two mergers into one target on one date, the second recorded after the sale", func(t *testing.T) {
		env, holder := setup(t)
		other := otherAccount(t, env)
		first := createSec(t, env.secRepo, "FRST").ID
		second := createSec(t, env.secRepo, "SCND").ID
		target := createSec(t, env.secRepo, "NEWM").ID
		buy(t, env, other, first, day(time.January, 10), "10", "50")
		buy(t, env, holder, second, day(time.January, 15), "10", "20")
		if _, err := env.caSvc.Merger(t.Context(), first, target, day(time.March, 1), MergerParams{ExchangeRatio: paramDec("1")}); err != nil {
			t.Fatalf("Merger(first) error = %v", err)
		}
		sale := sell(t, env, other, target, day(time.April, 1), "4")
		if _, err := env.caSvc.Merger(t.Context(), second, target, day(time.March, 1), MergerParams{ExchangeRatio: paramDec("1")}); err != nil {
			t.Fatalf("Merger(second) error = %v", err)
		}

		deleteAndCheck(t, env, sale, target, "10", "50")
	})
}

// A closed lot that missed two splits gets them one at a time, each from the
// values that the lot keeps (8 places for shares, 4 for a cost), as adjustLots
// gives them to an open lot. A ratio such as 1:3 does not end within those
// places, so the lot must be read again after each split. It must end equal
// to a twin lot that stayed open through the same splits. Before the fix the
// lot kept the unrounded values between the splits: after 1:3 and 3:1 its
// original shares were 10 while its junction gave back 9.99999999, and after
// 3:1 and 1:2 its cost was $66.6667, not $66.6666.
func TestDeleteLotSale_ClosedLotMissedSplits_RoundLikeAnOpenLot(t *testing.T) {
	t.Parallel()
	for _, splits := range [][]SplitParams{
		{{Numerator: 1, Denominator: 3}, {Numerator: 3, Denominator: 1}},
		{{Numerator: 3, Denominator: 1}, {Numerator: 1, Denominator: 2}},
	} {
		t.Run(splits[0].RatioString()+" then "+splits[1].RatioString(), func(t *testing.T) {
			env, acct, sec := basisEnv(t)
			twinSec := createSec(t, env.secRepo, "TWIN").ID
			lot := basisBuy(t, env, acct, sec, day(time.January, 10), bq("10"), bm("100"))
			twin := basisBuy(t, env, acct, twinSec, day(time.January, 10), bq("10"), bm("100"))
			sell := basisSell(t, env, acct, sec, day(time.February, 1), lot.ID, bq("10"), bm("150"))
			for i, p := range splits {
				for _, s := range []types.ID{sec, twinSec} {
					if _, err := env.caSvc.Split(t.Context(), s, day(time.March, 1+i), p); err != nil {
						t.Fatalf("Split(%s) error = %v", p.RatioString(), err)
					}
				}
			}
			if err := env.invSvc.DeleteTransaction(t.Context(), sell.ID); err != nil {
				t.Fatalf("DeleteTransaction() error = %v", err)
			}
			compareLots(t, env, "the lot opened again", lot.ID, twin.ID)
			assertLotBalances(t, env, lot.ID)
		})
	}
}

// Before HIGH-17, a spin-off or a merger changed each lot that was open when
// it ran, whatever its date. One dated before a row but recorded after it
// applied to the row's lot: it lowered its cost and gave shares of the new
// security for the shares the lot held then, or it closed the lot. So a
// delete of the row is refused as for an action dated after it. Before the
// fix, a delete of a sale gave its shares back at the cost that the spin-off
// lowered, with no shares of the new security, and a delete of a buy kept the
// new security's lot that came from it. Merger and SpinOff now refuse such a
// date, or leave a lot opened after it alone, but a file can hold an action
// recorded before that (legacySpinOff, legacyMerger).
func TestReverseRow_BeforeBackDatedAction_Refused(t *testing.T) {
	t.Parallel()
	spinOffParams := SpinOffParams{ShareRatio: 0.5, ParentAllocationPct: 80}
	legacy := func(t *testing.T, env *testCAServiceEnv, parent types.ID) {
		t.Helper()
		child := createSec(t, env.secRepo, "ACMC").ID
		legacySpinOff(t, env, parent, child, day(time.March, 1), spinOffParams, bm("5"))
	}
	spinOff := func(t *testing.T, env *testCAServiceEnv, parent types.ID) {
		t.Helper()
		child := createSec(t, env.secRepo, "ACMC").ID
		if _, err := env.caSvc.SpinOff(t.Context(), parent, child, day(time.March, 1), spinOffParams, bm("5")); err != nil {
			t.Fatalf("SpinOff() error = %v", err)
		}
	}
	lotRefused := assertRefusedUnchanged[*RowBeforeCorporateActionError]

	t.Run("a sale from a lot still open, then a spin-off dated before it", func(t *testing.T) {
		env, acct, parent := basisEnv(t)
		lot := basisBuy(t, env, acct, parent, day(time.January, 10), bq("10"), bm("60"))
		sell := basisSell(t, env, acct, parent, day(time.April, 1), lot.ID, bq("4"), bm("75"))
		legacy(t, env, parent)
		lotRefused(t, env, "delete", env.invSvc.DeleteTransaction(t.Context(), sell.ID), investmentTables(t, env))
	})

	t.Run("a buy, then a spin-off dated before it", func(t *testing.T) {
		env, acct, parent := basisEnv(t)
		lot := basisBuy(t, env, acct, parent, day(time.April, 1), bq("10"), bm("60"))
		legacy(t, env, parent)
		lotRefused(t, env, "delete", env.invSvc.DeleteTransaction(t.Context(), lot.SourceTransactionID), investmentTables(t, env))
	})

	t.Run("a sale, then a merger dated before the lot was bought", func(t *testing.T) {
		env, acct, sec := basisEnv(t)
		target := createSec(t, env.secRepo, "ACMT").ID
		lot := basisBuy(t, env, acct, sec, day(time.March, 15), bq("10"), bm("100"))
		sell := basisSell(t, env, acct, sec, day(time.April, 1), lot.ID, bq("4"), bm("150"))
		legacyMerger(t, env, sec, target, day(time.March, 1), MergerParams{ExchangeRatio: paramDec("2")})
		lotRefused(t, env, "delete", env.invSvc.DeleteTransaction(t.Context(), sell.ID), investmentTables(t, env))
	})

	t.Run("a sale recorded after the spin-off can still be deleted", func(t *testing.T) {
		env, acct, parent := basisEnv(t)
		lot := basisBuy(t, env, acct, parent, day(time.January, 10), bq("10"), bm("60"))
		spinOff(t, env, parent)
		sell := basisSell(t, env, acct, parent, day(time.April, 1), lot.ID, bq("4"), bm("75"))
		if err := env.invSvc.DeleteTransaction(t.Context(), sell.ID); err != nil {
			t.Fatalf("DeleteTransaction() error = %v", err)
		}
		assertLot(t, env, lot.ID, "10", "10", false)
		assertLotCost(t, env, lot.ID, "48")
	})

	t.Run("an average-cost sale, then a spin-off dated before it", func(t *testing.T) {
		env := createCATestEnv(t)
		acct := createInvAccount(t, env.accountRepo, "Average Brokerage").ID
		parent := createSec(t, env.secRepo, "PARN").ID
		if _, err := env.invSvc.Deposit(t.Context(), acct, day(time.January, 2), bm("1000000.00"), ""); err != nil {
			t.Fatalf("Deposit() error = %v", err)
		}
		p := bm("100")
		if _, err := env.invSvc.Buy(t.Context(), acct, parent, day(time.January, 10), bq("10"), nil, &p, types.ZeroMoney, ""); err != nil {
			t.Fatalf("Buy() error = %v", err)
		}
		sell, err := env.invSvc.Sell(t.Context(), acct, parent, day(time.April, 1), bq("4"), nil, &p, types.ZeroMoney, "", nil)
		if err != nil {
			t.Fatalf("Sell() error = %v", err)
		}
		legacy(t, env, parent)
		assertRefusedUnchanged[*UnreplayableReversalError](t, env, "delete",
			env.invSvc.DeleteTransaction(t.Context(), sell.ID), investmentTables(t, env))
	})
}
