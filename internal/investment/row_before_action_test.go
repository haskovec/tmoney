package investment

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/types"
)

// HIGH-50: a row entered after a spin-off or a merger, dated on or before it,
// did not get the action. A buy dated before a recorded spin-off kept its
// full cost and got no shares of the new security, and a buy of a merged
// source opened a lot or a position of the hidden security. Such a row is now
// refused (row_before_action.go).

// rowCase is one way to write a row of a security in one account.
type rowCase struct {
	name  string
	acct  int // dsAccounts index
	write func(e mergerEnv, sec types.ID, acct int, date types.Date) error
}

func buyRow(e mergerEnv, sec types.ID, acct int, date types.Date) error {
	p := bm("90")
	_, err := e.env.invSvc.Buy(context.Background(), e.accounts[acct].ID, sec, date, bq("5"), nil, &p, types.ZeroMoney, "")
	return err
}

func reinvestRow(e mergerEnv, sec types.ID, acct int, date types.Date) error {
	p := bm("90")
	_, err := e.env.invSvc.ReinvestDividend(context.Background(), e.accounts[acct].ID, sec, date, bq("2"), nil, &p, "")
	return err
}

// sellRow sells 1 share. In an account that tracks lots it names the first
// lot open on the date or, when there is none (the merger closed the lots of
// its source), the first lot.
func sellRow(e mergerEnv, sec types.ID, acct int, date types.Date) error {
	var allocs []SellLotAllocation
	if dsAccounts[acct].trackLots {
		lots, err := e.env.lotRepo.ListOpenOn(context.Background(), e.accounts[acct].ID, sec, date)
		if err == nil && len(lots) == 0 {
			lots, err = e.env.lotRepo.ListByAccountAndSecurity(context.Background(), e.accounts[acct].ID, sec, true)
		}
		if err != nil || len(lots) == 0 {
			return fmt.Errorf("no lot to sell from: %w", err)
		}
		allocs = []SellLotAllocation{{LotID: lots[0].ID, Shares: bq("1")}}
	}
	p := bm("95")
	_, err := e.env.invSvc.Sell(context.Background(), e.accounts[acct].ID, sec, date, bq("1"), nil, &p, types.ZeroMoney, "", allocs)
	return err
}

// transferInRow sends 2 shares into acct from Average Two, which bought them
// on January 10 (newRowEnv).
func transferInRow(e mergerEnv, sec types.ID, acct int, date types.Date) error {
	_, err := e.env.invSvc.TransferShares(context.Background(), e.accounts[3].ID, e.accounts[acct].ID, sec, date, bq("2"), "", nil)
	return err
}

// transferOutRow sends 1 share from acct to the other account of its kind
// (Lots One to Lots Two, Average One to Average Two). From lots it names the
// lot that sellRow names.
func transferOutRow(e mergerEnv, sec types.ID, acct int, date types.Date) error {
	var allocs []SellLotAllocation
	if dsAccounts[acct].trackLots {
		lots, err := e.env.lotRepo.ListOpenOn(context.Background(), e.accounts[acct].ID, sec, date)
		if err == nil && len(lots) == 0 {
			lots, err = e.env.lotRepo.ListByAccountAndSecurity(context.Background(), e.accounts[acct].ID, sec, true)
		}
		if err != nil || len(lots) == 0 {
			return fmt.Errorf("no lot to send from: %w", err)
		}
		allocs = []SellLotAllocation{{LotID: lots[0].ID, Shares: bq("1")}}
	}
	_, err := e.env.invSvc.TransferShares(context.Background(), e.accounts[acct].ID, e.accounts[acct+1].ID, sec, date, bq("1"), "", allocs)
	return err
}

// newRowEnv is newMergerEnv with 4 more shares of the parent in Average Two,
// to send in a share transfer.
func newRowEnv(t *testing.T) mergerEnv {
	t.Helper()
	e := newMergerEnv(t)
	e.apply(t, dsOp{acct: 3, date: day(time.January, 10), buy: true, shares: 4, price: 100})
	return e
}

// assertRowRefused checks that err is a refusal of type E that wrote nothing.
func assertRowRefused[E error](t *testing.T, e mergerEnv, what string, err error, before string) {
	t.Helper()
	assertRefusedUnchanged[E](t, e.env, what, err, before)
}

// A row of the parent dated on or before a recorded spin-off is refused and
// writes nothing, in either kind of account. A sale or a share transfer out
// of lots keeps the error of CRIT-08. A row dated after the spin-off is
// accepted.
func TestRowBeforeRecordedSpinOff_Refused(t *testing.T) {
	t.Parallel()
	cases := []rowCase{
		{"a buy, lots", 0, buyRow},
		{"a buy, average cost", 2, buyRow},
		{"a reinvest, lots", 0, reinvestRow},
		{"a reinvest, average cost", 2, reinvestRow},
		{"a sale, average cost", 2, sellRow},
		{"a transfer in, lots", 0, transferInRow},
		{"a transfer in, average cost", 2, transferInRow},
		{"a transfer out, average cost", 2, transferOutRow},
	}
	for _, date := range []types.Date{day(time.February, 1), dsDate} {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("%s on %s", tc.name, date), func(t *testing.T) {
				e := newRowEnv(t)
				if err := e.spinOff(SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}); err != nil {
					t.Fatalf("SpinOff() error = %v", err)
				}
				before := investmentTables(t, e.env)
				err := tc.write(e, e.parent, tc.acct, date)
				assertRowRefused[*RowBlockedByCorporateActionError](t, e, tc.name, err, before)
				if err != nil && !strings.Contains(err.Error(), "reverse the spin-off") {
					t.Errorf("error = %q, want the remedy to reverse the spin-off", err)
				}
			})
		}
		t.Run(fmt.Sprintf("a sale from lots on %s", date), func(t *testing.T) {
			e := newRowEnv(t)
			if err := e.spinOff(SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}); err != nil {
				t.Fatalf("SpinOff() error = %v", err)
			}
			before := investmentTables(t, e.env)
			assertRowRefused[*LotSaleBeforeCorporateActionError](t, e, "a sale from lots", sellRow(e, e.parent, 0, date), before)
			assertRowRefused[*LotSaleBeforeCorporateActionError](t, e, "a transfer out of lots", transferOutRow(e, e.parent, 0, date), before)
		})
	}

	t.Run("rows after the spin-off", func(t *testing.T) {
		e := newRowEnv(t)
		if err := e.spinOff(SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}); err != nil {
			t.Fatalf("SpinOff() error = %v", err)
		}
		april := day(time.April, 1)
		for _, tc := range append(cases, rowCase{"a sale, lots", 0, sellRow}, rowCase{"a transfer out, lots", 0, transferOutRow}) {
			if err := tc.write(e, e.parent, tc.acct, april); err != nil {
				t.Errorf("%s after the spin-off: error = %v, want it accepted", tc.name, err)
			}
		}
	})
}

// The probe of the defect: a buy dated before a recorded spin-off kept its
// full cost and got no shares of the new security (a lot at $100 next to the
// spin-off's lot at $80; an average-cost position of 20 @ $90).
func TestBuyBeforeRecordedSpinOff_KeepsNothingWrong(t *testing.T) {
	t.Parallel()
	e := newMergerEnv(t)
	if err := e.spinOff(SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}); err != nil {
		t.Fatalf("SpinOff() error = %v", err)
	}
	for _, acct := range []int{0, 2} {
		p := bm("100")
		if _, err := e.env.invSvc.Buy(t.Context(), e.accounts[acct].ID, e.parent, day(time.February, 1), bq("10"), nil, &p, types.ZeroMoney, ""); err == nil {
			t.Errorf("%s: a buy dated before the spin-off was accepted", dsAccounts[acct].name)
		}
	}
	assertLotCost(t, e.env, e.lots[0][0], "80")
	pos, err := e.env.positionRepo.GetByAccountAndSecurity(t.Context(), e.accounts[2].ID, e.parent)
	if err != nil || !pos.Shares.Equal(bq("10")) || !pos.AverageCostPerShare.Equal(bm("80")) {
		t.Errorf("position after the refused buy = %v, %v; want 10 @ 80", pos, err)
	}
}

// A row of the source of a recorded merger is refused whatever its date: on
// or before the merger it would need the merger, and after it the source has
// no shares. A buy of the source after the merger used to open a position of
// the security that the merger hid. A share transfer is refused with the same
// error before it reads the lots and the position that the merger closed.
func TestRowOfMergedSource_Refused(t *testing.T) {
	t.Parallel()
	cases := []rowCase{
		{"a buy, lots", 0, buyRow},
		{"a buy, average cost", 2, buyRow},
		{"a reinvest, average cost", 2, reinvestRow},
		{"a sale, lots", 0, sellRow},
		{"a sale, average cost", 2, sellRow},
		{"a transfer out, lots", 0, transferOutRow},
		{"a transfer out, average cost", 2, transferOutRow},
	}
	for _, date := range []types.Date{day(time.February, 1), dsDate, day(time.April, 1)} {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("%s on %s", tc.name, date), func(t *testing.T) {
				e := newRowEnv(t)
				if err := e.merge(); err != nil {
					t.Fatalf("Merger() error = %v", err)
				}
				before := investmentTables(t, e.env)
				err := tc.write(e, e.parent, tc.acct, date)
				assertRowRefused[*RowBlockedByCorporateActionError](t, e, tc.name, err, before)
				if err != nil && date.Time().After(dsDate.Time()) && !strings.Contains(err.Error(), "has no shares after that date") {
					t.Errorf("error = %q, want it to say that the source has no shares after the merger", err)
				}
			})
		}
	}
}

// In an account that does not track lots, a position whose rows do not agree
// with a merger or spin-off of its security is changed in steps
// (legacyRowBeforeSpinOff). A row dated on or before a split of it got no
// split: 10 shares bought on April 1 at $90 next to 20 @ $40 after a 2:1
// split on May 1 gave 30 @ $56.6667, not 40 @ $42.50. Such a row is refused.
// A row after the split is accepted, and so is a back-dated row of a position
// that a replay rebuilds, also in a security with a spin-off (HIGH-51), or
// one in an account that tracks lots (its lot is caught up by `investment buy
// --catch-up-splits`).
func TestRowBeforeSplitOfUnreplayable_Refused(t *testing.T) {
	t.Parallel()
	split := func(t *testing.T, withSpinOff, legacy bool) mergerEnv {
		t.Helper()
		e := newMergerEnv(t)
		if withSpinOff {
			if err := e.spinOff(SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}); err != nil {
				t.Fatalf("SpinOff() error = %v", err)
			}
		}
		if legacy {
			legacyRowBeforeSpinOff(t, e, 2, false) // 15 @ 83.3333
		}
		runSplit(t, e.env, e.parent, day(time.May, 1), 2, 1)
		return e
	}
	for _, date := range []types.Date{day(time.April, 1), day(time.May, 1)} {
		for _, write := range []rowCase{{"a buy", 2, buyRow}, {"a sale", 2, sellRow}} {
			t.Run(fmt.Sprintf("%s on %s", write.name, date), func(t *testing.T) {
				e := split(t, true, true)
				before := investmentTables(t, e.env)
				err := write.write(e, e.parent, 2, date)
				assertRowRefused[*RowBlockedByCorporateActionError](t, e, write.name, err, before)
				if err != nil && !strings.Contains(err.Error(), "stock split on "+day(time.May, 1).String()) {
					t.Errorf("error = %q, want it to name the split", err)
				}
			})
		}
	}
	t.Run("a buy after the split", func(t *testing.T) {
		e := split(t, true, true)
		if err := buyRow(e, e.parent, 2, day(time.June, 1)); err != nil {
			t.Fatalf("Buy() error = %v", err)
		}
		// 30 @ 41.6666 after the split, and 5 @ 90.
		assertPosition(t, e, "after the buy", 2, e.parent, "35", "48.5714")
	})
	t.Run("a security with a spin-off that a replay rebuilds", func(t *testing.T) {
		e := split(t, true, false)
		if err := buyRow(e, e.parent, 2, day(time.April, 1)); err != nil {
			t.Fatalf("Buy() error = %v", err)
		}
		// 10 @ 80 after the spin-off and 5 @ 90 before the 2:1 split.
		assertPosition(t, e, "after the buy", 2, e.parent, "30", "41.6667")
	})
	t.Run("a security that a replay can rebuild", func(t *testing.T) {
		e := split(t, false, false)
		if err := buyRow(e, e.parent, 2, day(time.April, 1)); err != nil {
			t.Fatalf("Buy() error = %v", err)
		}
		// 10 @ 100 and 5 @ 90 before the 2:1 split: 30 @ 48.3333.
		assertPosition(t, e, "after the buy", 2, e.parent, "30", "48.3333")
	})
	t.Run("an account that tracks lots", func(t *testing.T) {
		e := split(t, true, true)
		if err := buyRow(e, e.parent, 0, day(time.April, 1)); err != nil {
			t.Errorf("Buy() in an account that tracks lots: error = %v, want it accepted", err)
		}
	})
}

// In an account that does not track lots, a row of the target of a merger, or
// of the new security of a spin-off, dated on or before the action that gave
// the account its shares, is refused when no replay rebuilds the position. The
// action added its shares to the stored position after the row's date, so a
// sale removed shares at the average with them: 2 shares sold on February 1
// left 24 @ $47.6923, not 24 @ $48.3333. A replay places such a row before the
// shares (TestTargetRowBeforeAction_Replayed), so the position here is one
// that no replay rebuilds: the target has its own spin-off, recorded before
// HIGH-17 after a row of the target dated after it. An account that the action
// gave no shares, an account that tracks lots, and a row after the date are
// accepted.
func TestTargetRowBeforeAction_Refused(t *testing.T) {
	t.Parallel()
	actions := map[string]func(e mergerEnv) error{
		"merger":   func(e mergerEnv) error { return e.merge() },
		"spin-off": func(e mergerEnv) error { return e.spinOff(SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}) },
	}
	setup := func(t *testing.T, action func(e mergerEnv) error) mergerEnv {
		t.Helper()
		e := newMergerEnv(t)
		for _, acct := range []int{0, 2, 3} {
			p := bm("40")
			if _, err := e.env.invSvc.Buy(t.Context(), e.accounts[acct].ID, e.target, day(time.January, 20), bq("6"), nil, &p, types.ZeroMoney, ""); err != nil {
				t.Fatalf("Buy(target) error = %v", err)
			}
		}
		p := bm("45")
		if _, err := e.env.invSvc.Buy(t.Context(), e.accounts[2].ID, e.target, day(time.February, 10), bq("2"), nil, &p, types.ZeroMoney, ""); err != nil {
			t.Fatalf("Buy(target) error = %v", err)
		}
		other := createSec(t, e.env.secRepo, "KID2").ID
		legacySpinOff(t, e.env, e.target, other, day(time.January, 25), SpinOffParams{ShareRatio: 1, ParentAllocationPct: 90}, bm("4"))
		if err := action(e); err != nil {
			t.Fatalf("action error = %v", err)
		}
		return e
	}
	for name, action := range actions {
		for _, date := range []types.Date{day(time.February, 1), dsDate} {
			for _, write := range []rowCase{{"a buy", 2, buyRow}, {"a sale", 2, sellRow}} {
				t.Run(fmt.Sprintf("%s, %s on %s", name, write.name, date), func(t *testing.T) {
					e := setup(t, action)
					before := investmentTables(t, e.env)
					err := write.write(e, e.target, 2, date)
					assertRowRefused[*RowBlockedByCorporateActionError](t, e, write.name, err, before)
				})
			}
		}
		t.Run(name+", accepted", func(t *testing.T) {
			e := setup(t, action)
			for _, tc := range []struct {
				what string
				acct int
				date types.Date
			}{
				{"an account that got no shares", 3, day(time.February, 1)},
				{"an account that tracks lots", 0, day(time.February, 1)},
				{"a row after the date", 2, day(time.April, 1)},
			} {
				if err := buyRow(e, e.target, tc.acct, tc.date); err != nil {
					t.Errorf("%s: buy error = %v, want it accepted", tc.what, err)
				}
				if err := sellRow(e, e.target, tc.acct, tc.date); err != nil {
					t.Errorf("%s: sale error = %v, want it accepted", tc.what, err)
				}
			}
		})
	}
}

// An edit that moves a row to a date on or before a recorded spin-off is
// refused and leaves the row as it was: the edit writes its new row through
// the same check.
func TestEditToBeforeRecordedSpinOff_Refused(t *testing.T) {
	t.Parallel()
	for _, acct := range []int{0, 2} {
		t.Run(dsAccounts[acct].name, func(t *testing.T) {
			e := newMergerEnv(t)
			if err := e.spinOff(SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}); err != nil {
				t.Fatalf("SpinOff() error = %v", err)
			}
			p := bm("90")
			buy, err := e.env.invSvc.Buy(t.Context(), e.accounts[acct].ID, e.parent, day(time.April, 1), bq("5"), nil, &p, types.ZeroMoney, "")
			if err != nil {
				t.Fatalf("Buy() error = %v", err)
			}
			before := investmentTables(t, e.env)
			_, err = e.env.editSvc.UpdateBuy(t.Context(), buy.ID, e.accounts[acct].ID, e.parent, day(time.February, 1), bq("5"), nil, &p, types.ZeroMoney, "")
			assertRowRefused[*RowBlockedByCorporateActionError](t, e, "an edit to before the spin-off", err, before)
			// An edit that keeps the date is accepted.
			if _, err := e.env.editSvc.UpdateBuy(t.Context(), buy.ID, e.accounts[acct].ID, e.parent, day(time.April, 1), bq("5"), nil, &p, types.ZeroMoney, "new memo"); err != nil {
				t.Errorf("an edit after the spin-off: error = %v", err)
			}
		})
	}
}

// An edit that keeps its row's date can keep the row's CreatedAt (editPlace),
// which can be before the action was recorded. The edit's new row is still a
// new row: the action ran before it and did not change it, so only the date
// decides. A buy of another security, entered on April 1 before the
// action was recorded, edited into a row of the parent or of the new security
// on April 1, is accepted, and an edit into a row of a merged source says
// that the source has no shares after the merger.
func TestEditKeepingTheDate_RowEnteredBeforeTheAction(t *testing.T) {
	t.Parallel()
	april := day(time.April, 1)
	p := bm("90")
	// otherBuy is a buy of another security on April 1, in acct.
	otherBuy := func(t *testing.T, e mergerEnv, acct int) *Transaction {
		t.Helper()
		other := createSec(t, e.env.secRepo, "OTHR").ID
		buy, err := e.env.invSvc.Buy(t.Context(), e.accounts[acct].ID, other, april, bq("5"), nil, &p, types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("Buy(OTHR) error = %v", err)
		}
		return buy
	}
	spinOff := func(t *testing.T, e mergerEnv) {
		t.Helper()
		if err := e.spinOff(SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}); err != nil {
			t.Fatalf("SpinOff() error = %v", err)
		}
	}

	for _, acct := range []int{0, 2} {
		t.Run("into a buy of the parent, "+dsAccounts[acct].name, func(t *testing.T) {
			e := newMergerEnv(t)
			buy := otherBuy(t, e, acct)
			spinOff(t, e)
			if _, err := e.env.editSvc.UpdateBuy(t.Context(), buy.ID, e.accounts[acct].ID, e.parent, april, bq("5"), nil, &p, types.ZeroMoney, ""); err != nil {
				t.Fatalf("UpdateBuy() error = %v, want it accepted", err)
			}
			if acct == 2 {
				// 10 @ 80 after the spin-off, and 5 @ 90.
				pos, err := e.env.positionRepo.GetByAccountAndSecurity(t.Context(), e.accounts[acct].ID, e.parent)
				if err != nil || !pos.Shares.Equal(bq("15")) || !pos.AverageCostPerShare.Decimal().Round(4).Equal(bm("83.3333").Decimal()) {
					t.Errorf("position = %v, %v; want 15 @ 83.3333", pos, err)
				}
			}
		})
	}

	t.Run("into a buy of the new security, Average One", func(t *testing.T) {
		e := newMergerEnv(t)
		buy := otherBuy(t, e, 2)
		spinOff(t, e)
		if _, err := e.env.editSvc.UpdateBuy(t.Context(), buy.ID, e.accounts[2].ID, e.child, april, bq("5"), nil, &p, types.ZeroMoney, ""); err != nil {
			t.Fatalf("UpdateBuy() error = %v, want it accepted", err)
		}
		// 10 @ 20 from the spin-off, and 5 @ 90.
		pos, err := e.env.positionRepo.GetByAccountAndSecurity(t.Context(), e.accounts[2].ID, e.child)
		if err != nil || !pos.Shares.Equal(bq("15")) || !pos.AverageCostPerShare.Decimal().Round(4).Equal(bm("43.3333").Decimal()) {
			t.Errorf("position = %v, %v; want 15 @ 43.3333", pos, err)
		}
	})

	t.Run("into a buy of a merged source", func(t *testing.T) {
		e := newMergerEnv(t)
		// In an account that tracks lots: healForEdit rebuilds an average-cost
		// position of the other security in its own transaction, as a new row.
		buy := otherBuy(t, e, 0)
		if err := e.merge(); err != nil {
			t.Fatalf("Merger() error = %v", err)
		}
		before := investmentTables(t, e.env)
		_, err := e.env.editSvc.UpdateBuy(t.Context(), buy.ID, e.accounts[0].ID, e.parent, april, bq("5"), nil, &p, types.ZeroMoney, "")
		assertRowRefused[*RowBlockedByCorporateActionError](t, e, "an edit into a buy of the merged source", err, before)
		if err != nil && !strings.Contains(err.Error(), "has no shares after that date") {
			t.Errorf("error = %q, want it to say that the source has no shares after the merger", err)
		}
	})
}

// A row entered after a spin-off, as the last row of its account and
// security, is refused exactly when the model says so, and then writes
// nothing. Otherwise it leaves the lots, positions and rows of a twin ledger
// that had the row before the spin-off was recorded, on its date. The ledgers
// are the random ledgers of TestSpinOff_DateScope_Property that a spin-off
// recorded after all their rows accepts.
func TestRowAfterRecordedSpinOff_Property(t *testing.T) {
	t.Parallel()
	params := []dsParams{
		{SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}, 1},
		{SpinOffParams{ShareRatio: 0.5, ParentAllocationPct: 92.5}, 2},
		{SpinOffParams{ShareRatio: 1.0 / 3, ParentAllocationPct: 75}, 3},
	}
	outcomes := map[string]int{}
	runs := 0
	for seed := uint64(0); runs < 40 && seed < 1000; seed++ {
		r := rand.New(rand.NewPCG(seed, 50))
		ledger := newDSLedger(r)
		p := params[r.IntN(len(params))]
		if ledger.refusal(p) != "" || len(ledger.ops) == 0 {
			continue // HIGH-17 refuses the spin-off after these rows
		}
		runs++
		late := ledger.lastRowOfAPair(r)
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			row := ledger.ops[late]
			rest := dsLedger{ops: slices.Delete(slices.Clone(ledger.ops), late, late+1)}

			e := newDSEnv(t)
			e.applyOnTime(t, rest, p.SpinOffParams)
			before := investmentTables(t, e.env)
			err := e.write(row)
			why, isWant := rest.rowRefusal(row)
			if why != "" {
				outcomes[why]++
				if !isWant(err) {
					t.Errorf("%s: error = %v, want the refusal of the model\nrow: %+v", why, err, row)
				}
				if after := investmentTables(t, e.env); after != before {
					t.Errorf("%s: a refused row wrote to the tables", why)
				}
				return
			}
			outcomes["accepted"]++
			if err != nil {
				t.Fatalf("row %+v: error = %v, want it accepted", row, err)
			}
			twin := newDSEnv(t)
			twin.applyOnTime(t, ledger, p.SpinOffParams)
			if got, want := e.state(t), twin.state(t); got != want {
				t.Errorf("a row entered after the spin-off differs from one entered before it\nrow: %+v\nafter:\n%s\nbefore:\n%s", row, got, want)
			}
		})
	}
	for _, kind := range []string{dsRowParentOnOrBefore, "accepted"} {
		if outcomes[kind] == 0 {
			t.Errorf("no row had the outcome %q; outcomes: %v", kind, outcomes)
		}
	}
}

// The refusal of rowRefusal.
const dsRowParentOnOrBefore = "a row of the parent dated on or before the spin-off"

// rowRefusal says why the row, entered after a spin-off that was recorded on
// its date among the rows of l, is refused, and returns a check of the error;
// or "" when it is accepted.
func (l dsLedger) rowRefusal(row dsOp) (string, func(error) bool) {
	blocked := func(err error) bool {
		_, ok := errors.AsType[*RowBlockedByCorporateActionError](err)
		return ok
	}
	if row.date.Time().After(dsDate.Time()) {
		return "", nil
	}
	if !row.kid {
		if dsAccounts[row.acct].trackLots && !row.buy {
			return dsRowParentOnOrBefore, func(err error) bool {
				_, ok := errors.AsType[*LotSaleBeforeCorporateActionError](err)
				return ok
			}
		}
		return dsRowParentOnOrBefore, blocked
	}
	// A row of the new security: a lot of its own, or an average-cost
	// position that a replay rebuilds with the spin-off's rows (HIGH-51).
	return "", nil
}

// lastRowOfAPair returns the index of the last row, in the ledger order, of a
// random pair of an account and a security that has rows. No other row
// depends on it, so the ledger without it is valid.
func (l dsLedger) lastRowOfAPair(r *rand.Rand) int {
	last := map[[2]int]int{}
	for i, op := range l.ops {
		kid := 0
		if op.kid {
			kid = 1
		}
		last[[2]int{op.acct, kid}] = i
	}
	idx := make([]int, 0, len(last))
	for _, i := range last {
		idx = append(idx, i)
	}
	slices.Sort(idx)
	return idx[r.IntN(len(idx))]
}

// applyOnTime enters the rows of l in the ledger order, with the spin-off
// recorded after the rows dated on or before its date.
func (e *dsEnv) applyOnTime(t *testing.T, l dsLedger, params SpinOffParams) {
	t.Helper()
	spun := false
	for _, op := range l.ops {
		if !spun && op.date.Time().After(dsDate.Time()) {
			if err := e.spinOff(params); err != nil {
				t.Fatalf("SpinOff() on its date error = %v", err)
			}
			spun = true
		}
		e.apply(t, op)
	}
	if !spun {
		if err := e.spinOff(params); err != nil {
			t.Fatalf("SpinOff() on its date error = %v", err)
		}
	}
}
