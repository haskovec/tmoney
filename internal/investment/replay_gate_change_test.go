package investment

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/types"
)

// Review of PR #200 (HIGH-51): a change that replayGate accepted before its
// write, and refused after it, was written without its part of the stored
// position, and the position was then no longer replayed. A split dated
// before a merger or a spin-off of its security, and an edit that kept the
// place of a row of another kind, security or account, did that.

var gateActions = []struct {
	name   string
	action func(e mergerEnv) error
	remedy string
}{
	{"spin-off", func(e mergerEnv) error { return e.spinOff(SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}) }, "reverse the spin-off of PARN"},
	{"merger", func(e mergerEnv) error { return e.merge() }, "tmoney cannot reverse a merger"},
}

// assertReplayed checks that a replay still rebuilds the position.
func assertReplayed(t *testing.T, e mergerEnv, acct int, sec types.ID) {
	t.Helper()
	ok, err := e.env.invSvc.replaysAverageCost(t.Context(), e.accounts[acct], sec)
	if err != nil || !ok {
		t.Errorf("replaysAverageCost(%s) = %t, %v; want true", e.accounts[acct].Name, ok, err)
	}
}

// A split dated before a recorded merger or spin-off of its security changes
// the shares that the action applied to, so it is refused. Before, the
// replay checked the action against the shares that the split left, and when
// they crossed zero it stopped replaying the position, and the split was
// written without it: a 1:10 reverse split that left the February sale short
// of shares, and a 1:2 split that left no shares on the action date. A 2:1
// split was accepted, and gave the parent twice the shares that the action
// had given its new security or its target for.
func TestSplit_BeforeARecordedMergerOrSpinOff_Refused(t *testing.T) {
	t.Parallel()
	splits := []struct {
		date     types.Date
		num, den int
	}{
		{day(time.January, 15), 1, 10},
		{day(time.January, 15), 1, 2},
		{day(time.February, 15), 2, 1},
	}
	for _, c := range gateActions {
		for _, sp := range splits {
			t.Run(fmt.Sprintf("%s, %d:%d split on %s", c.name, sp.num, sp.den, sp.date), func(t *testing.T) {
				e := newMergerEnv(t)
				replaySell(t, e, 2, e.parent, day(time.February, 1), "5", "110")
				if err := c.action(e); err != nil {
					t.Fatalf("action error = %v", err)
				}
				before := investmentTables(t, e.env)
				_, err := e.env.caSvc.Split(t.Context(), e.parent, sp.date, SplitParams{Numerator: sp.num, Denominator: sp.den})
				assertRefusedUnchanged[*ActionBeforeLaterEventError](t, e.env, "split", err, before)
				if err == nil || !strings.Contains(err.Error(), c.remedy) {
					t.Errorf("error = %v, want the remedy %q", err, c.remedy)
				}
			})
		}
	}

	// A split on the action's date ran after the action.
	t.Run("a split on the date of the spin-off", func(t *testing.T) {
		e := newMergerEnv(t)
		replaySell(t, e, 2, e.parent, day(time.February, 1), "5", "110")
		if err := gateActions[0].action(e); err != nil {
			t.Fatal(err)
		}
		if _, err := e.env.caSvc.Split(t.Context(), e.parent, dsDate, SplitParams{Numerator: 2, Denominator: 1}); err != nil {
			t.Fatalf("Split() error = %v", err)
		}
		// 5 @ 80 after the spin-off, then the split.
		assertPosition(t, e, "the parent", 2, e.parent, "10", "40")
		assertPosition(t, e, "the new security", 2, e.child, "5", "20")
		assertReplayed(t, e, 2, e.parent)
	})
}

// The reversal of a split dated before a recorded merger or spin-off of its
// security would change the shares that the action applied to too. Once the
// spin-off is reversed, the split can be.
func TestReverseSplit_BeforeARecordedMergerOrSpinOff_Refused(t *testing.T) {
	t.Parallel()
	for _, c := range gateActions {
		t.Run(c.name, func(t *testing.T) {
			e := newMergerEnv(t)
			split, err := e.env.caSvc.Split(t.Context(), e.parent, day(time.February, 1), SplitParams{Numerator: 2, Denominator: 1})
			if err != nil {
				t.Fatalf("Split() error = %v", err)
			}
			if err := c.action(e); err != nil {
				t.Fatalf("action error = %v", err)
			}
			before := investmentTables(t, e.env)
			err = e.env.caSvc.DeleteAction(t.Context(), split.ID)
			assertRefusedUnchanged[*ActionBeforeLaterEventError](t, e.env, "reversal", err, before)
			if err == nil || !strings.Contains(err.Error(), "cannot reverse a stock split") || !strings.Contains(err.Error(), c.remedy) {
				t.Errorf("error = %v, want a refused reversal with the remedy %q", err, c.remedy)
			}
			if c.name != "spin-off" {
				return
			}
			cas, err := e.env.caRepo.ListBySecurity(t.Context(), e.parent)
			if err != nil {
				t.Fatal(err)
			}
			for _, ca := range cas {
				if ca.ActionType == ActionTypeSpinOff {
					if err := e.env.caSvc.DeleteAction(t.Context(), ca.ID); err != nil {
						t.Fatalf("DeleteAction(spin-off) error = %v", err)
					}
				}
			}
			if err := e.env.caSvc.DeleteAction(t.Context(), split.ID); err != nil {
				t.Fatalf("DeleteAction(split) after the spin-off error = %v", err)
			}
			assertPosition(t, e, "after both reversals", 2, e.parent, "10", "100")
		})
	}
}

// An edit that kept its row's date kept the row's CreatedAt also when the row
// became a row of another kind, security or account. A dividend of the
// parent, a buy of another security, a buy of the parent in another account
// and a share transfer to another account, each dated April 1 and entered
// before a spin-off dated March 1, became rows of the parent in Average One
// that the replay read as rows that were there when the spin-off ran, so it
// stopped replaying the position: the edit into a sale did not take the
// shares out of the stored position. Such a row now gets a new place.
func TestEditIntoARowOfAReplayedPosition(t *testing.T) {
	t.Parallel()
	april := day(time.April, 1)
	p := bm("90")
	olds := []struct {
		name string
		row  func(t *testing.T, e mergerEnv) *Transaction
	}{
		{"a dividend of the parent", func(t *testing.T, e mergerEnv) *Transaction {
			txn, err := e.env.invSvc.Dividend(t.Context(), e.accounts[2].ID, e.parent, april, bm("12"), "")
			if err != nil {
				t.Fatalf("Dividend() error = %v", err)
			}
			return txn
		}},
		{"a buy of another security", func(t *testing.T, e mergerEnv) *Transaction {
			return replayBuy(t, e, 2, createSec(t, e.env.secRepo, "OTHR").ID, april, "5", "90")
		}},
		{"a buy of the parent in another account", func(t *testing.T, e mergerEnv) *Transaction {
			return replayBuy(t, e, 3, e.parent, april, "5", "90")
		}},
	}
	edits := []struct {
		name         string
		edit         func(e mergerEnv, old *Transaction) error
		shares, avgs string
	}{
		{"into a sale", func(e mergerEnv, old *Transaction) error {
			_, err := e.env.editSvc.UpdateSell(t.Context(), old.ID, e.accounts[2].ID, e.parent, april, bq("4"), nil, &p, types.ZeroMoney, "", nil)
			return err
		}, "6", "80"},
		{"into a buy", func(e mergerEnv, old *Transaction) error {
			_, err := e.env.editSvc.UpdateBuy(t.Context(), old.ID, e.accounts[2].ID, e.parent, april, bq("5"), nil, &p, types.ZeroMoney, "")
			return err
		}, "15", "83.3333"},
	}
	for _, o := range olds {
		for _, ed := range edits {
			t.Run(o.name+", "+ed.name, func(t *testing.T) {
				e := newMergerEnv(t)
				old := o.row(t, e)
				if err := gateActions[0].action(e); err != nil {
					t.Fatalf("SpinOff() error = %v", err)
				}
				if err := ed.edit(e, old); err != nil {
					t.Fatalf("edit error = %v", err)
				}
				assertPosition(t, e, "after the edit", 2, e.parent, ed.shares, ed.avgs)
				assertReplayed(t, e, 2, e.parent)
			})
		}
	}

	// The sending leg keeps its account and its place; the receiving leg
	// moves to Average One.
	t.Run("a share transfer to another account", func(t *testing.T) {
		e := newMergerEnv(t)
		third := account.NewAccount("Average Three", account.TypeInvestment, "USD", types.MustNewMoney("100000"), types.NewDate(2000, time.January, 1))
		if err := e.env.accountRepo.Create(t.Context(), third); err != nil {
			t.Fatal(err)
		}
		replayBuy(t, e, 3, e.parent, day(time.March, 15), "5", "100")
		res, err := e.env.invSvc.TransferShares(t.Context(), e.accounts[3].ID, third.ID, e.parent, april, bq("5"), "", nil)
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}
		if err := gateActions[0].action(e); err != nil {
			t.Fatalf("SpinOff() error = %v", err)
		}
		if _, err := e.env.editSvc.UpdateTransferShares(t.Context(), res.SourceTransaction.ID, e.accounts[3].ID, e.accounts[2].ID, april, e.parent, bq("5"), "", nil); err != nil {
			t.Fatalf("UpdateTransferShares() error = %v", err)
		}
		// 10 @ 80 after the spin-off, and 5 @ 100.
		assertPosition(t, e, "after the edit", 2, e.parent, "15", "86.6667")
		assertReplayed(t, e, 2, e.parent)
	})
}

// replayKept refuses a change that replayGate accepted before its write, and
// refuses after it, where the steps on the stored position were skipped. No
// change is known to do that now, so each change here writes a row with a
// CreatedAt before the spin-off and a date after it, as an edit that kept
// the place of a dividend wrote one. A sale, a share transfer out of the
// position and into it, and a split that writes such a row are each refused,
// and write nothing.
func TestReplayKept_RefusesAChangeThatStopsTheReplay(t *testing.T) {
	t.Parallel()
	april := day(time.April, 1)
	p := bm("110")
	changes := []struct {
		name   string
		change func(e mergerEnv, at types.Timestamp) error
	}{
		{"a sale", func(e mergerEnv, at types.Timestamp) error {
			_, err := e.env.invSvc.sell(t.Context(), e.accounts[2].ID, e.parent, april, bq("4"), nil, &p, types.ZeroMoney, "", nil, nil, at)
			return err
		}},
		{"a share transfer out", func(e mergerEnv, at types.Timestamp) error {
			_, err := e.env.invSvc.transferShares(t.Context(), e.accounts[2].ID, e.accounts[3].ID, e.parent, april, bq("4"), "", nil, nil, at, nil, nil)
			return err
		}},
		{"a share transfer in", func(e mergerEnv, at types.Timestamp) error {
			_, err := e.env.invSvc.transferShares(t.Context(), e.accounts[3].ID, e.accounts[2].ID, e.parent, april, bq("4"), "", nil, nil, at, nil, nil)
			return err
		}},
		{"a split", func(e mergerEnv, at types.Timestamp) error {
			return e.env.caSvc.runInTx(t.Context(), func(b *CorporateActionService) error {
				return b.splitPositions(t.Context(), e.parent, day(time.May, 1), SplitParams{Numerator: 2, Denominator: 1}, func() error {
					row := NewTransactionWithSecurity(e.accounts[2].ID, april, TransactionTypeSell, bm("440"), e.parent, bq("4"))
					row.SetPricePerShare(p)
					row.CreatedAt = at
					return b.invRepo.Create(t.Context(), row)
				})
			})
		}},
	}
	for _, c := range changes {
		t.Run(c.name, func(t *testing.T) {
			e := newMergerEnv(t)
			replayBuy(t, e, 3, e.parent, day(time.March, 15), "5", "100")
			if err := gateActions[0].action(e); err != nil {
				t.Fatalf("SpinOff() error = %v", err)
			}
			cas, err := e.env.caRepo.ListBySecurity(t.Context(), e.parent)
			if err != nil || len(cas) != 1 {
				t.Fatalf("ListBySecurity() = %v, %v", cas, err)
			}
			at := types.NewTimestamp(cas[0].CreatedAt.Time().Add(-time.Second))
			before := investmentTables(t, e.env)
			err = c.change(e, at)
			if err == nil || !strings.Contains(err.Error(), "no longer agree with a merger or spin-off") {
				t.Errorf("error = %v, want the change refused", err)
			}
			if after := investmentTables(t, e.env); after != before {
				t.Errorf("a refused change wrote to the tables\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}
