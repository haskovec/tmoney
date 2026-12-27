package investment

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/types"
)

// HIGH-51: in an account that does not track lots, tmoney changed the
// position of a security with a merger or a spin-off in steps, in the order
// the rows were entered. A removal takes its shares at the average cost, so a
// row placed before a later row gave the wrong average: after a spin-off left
// 10 @ $80, a buy of 10 @ $120 on June 1 and then a sale of 5 dated April 1
// gave 15 @ $100, not 15 @ $106.6667. Such a position is now replayed from
// the ledger, with the merger or the spin-off on its date (replay_actions.go).

// assertPosition checks the stored position of acct in sec, its average to 4
// places.
func assertPosition(t *testing.T, e mergerEnv, what string, acct int, sec types.ID, shares, avg string) {
	t.Helper()
	pos, err := e.env.positionRepo.GetByAccountAndSecurity(t.Context(), e.accounts[acct].ID, sec)
	if err != nil {
		t.Fatalf("%s: GetByAccountAndSecurity() error = %v", what, err)
	}
	if !pos.Shares.Equal(bq(shares)) || !pos.AverageCostPerShare.Decimal().Round(4).Equal(bm(avg).Decimal()) {
		t.Errorf("%s: position = %s @ %s, want %s @ %s", what, pos.Shares, pos.AverageCostPerShare, shares, avg)
	}
}

func replayBuy(t *testing.T, e mergerEnv, acct int, sec types.ID, date types.Date, shares, price string) *Transaction {
	t.Helper()
	p := bm(price)
	txn, err := e.env.invSvc.Buy(t.Context(), e.accounts[acct].ID, sec, date, bq(shares), nil, &p, types.ZeroMoney, "")
	if err != nil {
		t.Fatalf("Buy(%s @ %s on %s) error = %v", shares, price, date, err)
	}
	return txn
}

func replaySell(t *testing.T, e mergerEnv, acct int, sec types.ID, date types.Date, shares, price string) *Transaction {
	t.Helper()
	p := bm(price)
	txn, err := e.env.invSvc.Sell(t.Context(), e.accounts[acct].ID, sec, date, bq(shares), nil, &p, types.ZeroMoney, "", nil)
	if err != nil {
		t.Fatalf("Sell(%s on %s) error = %v", shares, date, err)
	}
	return txn
}

// replayCase is a position of Average One after a merger or a spin-off of the
// parent, which held 10 shares at $100: the parent after a spin-off that
// keeps 80% of its cost (10 @ 80), the new security (10 @ 20), or the target
// of a 2:1 merger (20 @ 50). price is what a later buy pays, and the wants are
// the averages of the ledger order for the rows of each test.
type replayCase struct {
	name   string
	action func(e mergerEnv) error
	sec    func(e mergerEnv) types.ID
	price  string
	// Sale of 5 on April 1, buy of 10 on June 1: 15 shares.
	saleFirst string
	// Buy of 10 on or before the sale of 5: 15 shares.
	buyFirst string
	// No sale: 20 shares.
	noSale string
	// Sale of 3 on April 1, buy of 10 on June 1: 17 shares.
	saleOf3 string
	shares  int // the shares of the position before the rows
}

var replayCases = []replayCase{
	{
		name:   "the parent after a spin-off",
		action: func(e mergerEnv) error { return e.spinOff(SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}) },
		sec:    func(e mergerEnv) types.ID { return e.parent },
		price:  "120", saleFirst: "106.6667", buyFirst: "100", noSale: "100", saleOf3: "103.5294", shares: 10,
	},
	{
		name:   "the new security of a spin-off",
		action: func(e mergerEnv) error { return e.spinOff(SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}) },
		sec:    func(e mergerEnv) types.ID { return e.child },
		price:  "30", saleFirst: "26.6667", buyFirst: "25", noSale: "25", saleOf3: "25.8824", shares: 10,
	},
	{
		name:   "the target of a merger",
		action: func(e mergerEnv) error { return e.merge() },
		sec:    func(e mergerEnv) types.ID { return e.target },
		price:  "80", saleFirst: "62", buyFirst: "60", noSale: "60", saleOf3: "61.1111", shares: 20,
	},
}

// newReplayCase records the case's action and returns the environment and
// the security of the position.
func newReplayCase(t *testing.T, c replayCase) (mergerEnv, types.ID) {
	t.Helper()
	e := newMergerEnv(t)
	if err := c.action(e); err != nil {
		t.Fatalf("action error = %v", err)
	}
	return e, c.sec(e)
}

// The probes of HIGH-51, and rows of one date entered with the sale first:
// each gives the average of the ledger order, whatever the order of entry.
func TestRowBeforeLaterRow_AfterAction_AverageCost(t *testing.T) {
	t.Parallel()
	april, june := day(time.April, 1), day(time.June, 1)
	for _, c := range replayCases {
		n := func(k int) string { return fmt.Sprint(c.shares + k) }
		t.Run(c.name+", a sale dated before a later buy", func(t *testing.T) {
			e, sec := newReplayCase(t, c)
			replayBuy(t, e, 2, sec, june, "10", c.price)
			replaySell(t, e, 2, sec, april, "5", "1")
			assertPosition(t, e, "after the sale", 2, sec, n(5), c.saleFirst)
		})
		t.Run(c.name+", a buy dated before a later sale", func(t *testing.T) {
			e, sec := newReplayCase(t, c)
			replaySell(t, e, 2, sec, june, "5", "1")
			replayBuy(t, e, 2, sec, april, "10", c.price)
			assertPosition(t, e, "after the buy", 2, sec, n(5), c.buyFirst)
		})
		t.Run(c.name+", the sale of a date entered before its buy", func(t *testing.T) {
			e, sec := newReplayCase(t, c)
			replaySell(t, e, 2, sec, june, "5", "1")
			replayBuy(t, e, 2, sec, june, "10", c.price)
			assertPosition(t, e, "after the buy", 2, sec, n(5), c.buyFirst)
		})
	}
}

// A delete or an edit of a row before a later row gives the average of the
// ledger order too. The steps were exact only when no later row removed
// shares: the delete of the April sale gave the shares back at the average
// after the June buy.
func TestDeleteOrEditRowBeforeLaterRow_AfterAction_AverageCost(t *testing.T) {
	t.Parallel()
	april, june := day(time.April, 1), day(time.June, 1)
	for _, c := range replayCases {
		n := func(k int) string { return fmt.Sprint(c.shares + k) }
		t.Run(c.name+", delete", func(t *testing.T) {
			e, sec := newReplayCase(t, c)
			sale := replaySell(t, e, 2, sec, april, "5", "1")
			replayBuy(t, e, 2, sec, june, "10", c.price)
			if err := e.env.invSvc.DeleteTransaction(t.Context(), sale.ID); err != nil {
				t.Fatalf("DeleteTransaction() error = %v", err)
			}
			assertPosition(t, e, "after the delete", 2, sec, n(10), c.noSale)
		})
		t.Run(c.name+", edit", func(t *testing.T) {
			e, sec := newReplayCase(t, c)
			sale := replaySell(t, e, 2, sec, april, "5", "1")
			replayBuy(t, e, 2, sec, june, "10", c.price)
			p := bm("1")
			if _, err := e.env.editSvc.UpdateSell(t.Context(), sale.ID, e.accounts[2].ID, sec, april, bq("3"), nil, &p, types.ZeroMoney, "", nil); err != nil {
				t.Fatalf("UpdateSell() error = %v", err)
			}
			assertPosition(t, e, "after the edit", 2, sec, n(7), c.saleOf3)
		})
	}
}

// The heal rebuilds such a position from the ledger: a stored position that
// is not the replay of its rows is put right on open, and none is skipped.
func TestRebuildPositions_ReplaysAPositionWithAMergerOrSpinOff(t *testing.T) {
	t.Parallel()
	for _, c := range replayCases {
		t.Run(c.name, func(t *testing.T) {
			e, sec := newReplayCase(t, c)
			pos, err := e.env.positionRepo.GetByAccountAndSecurity(t.Context(), e.accounts[2].ID, sec)
			if err != nil {
				t.Fatal(err)
			}
			want := pos.AverageCostPerShare.String()
			pos.AverageCostPerShare = bm("1")
			if err := e.env.positionRepo.CreateOrUpdate(t.Context(), pos); err != nil {
				t.Fatal(err)
			}
			res, err := e.env.invSvc.RebuildPositions(t.Context(), e.accounts[2].ID)
			if err != nil {
				t.Fatalf("RebuildPositions() error = %v", err)
			}
			if res.SkippedSecurities != 0 || res.HasCorporateActions {
				t.Errorf("result = %+v, want no security skipped", res)
			}
			assertPosition(t, e, "after the heal", 2, sec, fmt.Sprint(c.shares), want)
		})
	}
}

// A row of the target, or of the new security, dated before the action that
// gave the account its shares is placed before them. HIGH-50 refused it,
// because the steps added it after them: 2 shares sold on February 1 left 24
// @ $47.6923, not 24 @ $48.3333. A buy before the action is placed there too.
func TestTargetRowBeforeAction_Replayed(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		action   func(e mergerEnv) error
		sale     string // 6 @ 40, 2 sold, then the action's shares
		buy      string // 6 @ 40 and 5 @ 90, then the action's shares
		received int
	}{
		{"merger", func(e mergerEnv) error { return e.merge() }, "48.3333", "54.5161", 20},
		{"spin-off", func(e mergerEnv) error { return e.spinOff(SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}) }, "25.7143", "42.381", 10},
	}
	feb := day(time.February, 1)
	for _, c := range cases {
		setup := func(t *testing.T) mergerEnv {
			t.Helper()
			e := newMergerEnv(t)
			replayBuy(t, e, 2, e.target, day(time.January, 20), "6", "40")
			if err := c.action(e); err != nil {
				t.Fatalf("action error = %v", err)
			}
			return e
		}
		t.Run(c.name+", a sale", func(t *testing.T) {
			e := setup(t)
			replaySell(t, e, 2, e.target, feb, "2", "45")
			assertPosition(t, e, "after the sale", 2, e.target, fmt.Sprint(4+c.received), c.sale)
		})
		t.Run(c.name+", a buy", func(t *testing.T) {
			e := setup(t)
			replayBuy(t, e, 2, e.target, feb, "5", "90")
			assertPosition(t, e, "after the buy", 2, e.target, fmt.Sprint(11+c.received), c.buy)
		})
	}
}

// A row dated on or before a spin-off or a merger of its security still
// cannot be deleted or edited: the action gave the shares of its new
// security, or of its target, for the shares held with the row. A row after
// it can.
func TestReplayedRowBeforeAction_Refused(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		action func(e mergerEnv) error
	}{
		{"spin-off", func(e mergerEnv) error { return e.spinOff(SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}) }},
		{"merger", func(e mergerEnv) error { return e.merge() }},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newMergerEnv(t)
			sale := replaySell(t, e, 2, e.parent, day(time.February, 1), "2", "110")
			if err := c.action(e); err != nil {
				t.Fatalf("action error = %v", err)
			}
			before := investmentTables(t, e.env)
			assertRefusedUnchanged[*RowBeforeCorporateActionError](t, e.env, "delete", e.env.invSvc.DeleteTransaction(t.Context(), sale.ID), before)
			p := bm("110")
			_, err := e.env.editSvc.UpdateSell(t.Context(), sale.ID, e.accounts[2].ID, e.parent, day(time.February, 1), bq("2"), nil, &p, types.ZeroMoney, "a memo", nil)
			assertRefusedUnchanged[*RowBeforeCorporateActionError](t, e.env, "edit", err, before)
		})
	}
	t.Run("a row after the spin-off", func(t *testing.T) {
		e := newMergerEnv(t)
		if err := e.spinOff(SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}); err != nil {
			t.Fatal(err)
		}
		sale := replaySell(t, e, 2, e.parent, day(time.April, 1), "2", "110")
		if err := e.env.invSvc.DeleteTransaction(t.Context(), sale.ID); err != nil {
			t.Fatalf("DeleteTransaction() error = %v", err)
		}
		assertPosition(t, e, "after the delete", 2, e.parent, "10", "80")
	})
}

// legacyRowBeforeSpinOff makes the position of the parent in acct one that no
// replay rebuilds: a buy of 5 @ $90 dated February 1, written after the
// spin-off, as tmoney accepted until HIGH-50, with the step that it took then.
// The spin-off did not give the buy its part of the new security, so a replay
// that gives the spin-off to the buy would lose that cost. With createdBefore,
// the buy's created_at is before the spin-off's, as if the spin-off had run
// after it without giving it anything.
func legacyRowBeforeSpinOff(t *testing.T, e mergerEnv, acct int, createdBefore bool) {
	t.Helper()
	buy := NewTransactionWithSecurity(e.accounts[acct].ID, day(time.February, 1), TransactionTypeBuy, bm("-450"), e.parent, bq("5"))
	buy.SetPricePerShare(bm("90"))
	if err := e.env.invRepo.Create(t.Context(), buy); err != nil {
		t.Fatal(err)
	}
	if createdBefore {
		backdate(t, e, buy)
	}
	pos, err := e.env.positionRepo.GetByAccountAndSecurity(t.Context(), e.accounts[acct].ID, e.parent)
	if err != nil {
		t.Fatal(err)
	}
	if err := pos.AddShares(bq("5"), bm("90")); err != nil {
		t.Fatal(err)
	}
	if err := e.env.positionRepo.CreateOrUpdate(t.Context(), pos); err != nil {
		t.Fatal(err)
	}
}

// backdate gives row a created_at a second before the spin-off of the parent.
func backdate(t *testing.T, e mergerEnv, row *Transaction) {
	t.Helper()
	cas, err := e.env.caRepo.ListBySecurity(t.Context(), e.parent)
	if err != nil || len(cas) != 1 {
		t.Fatalf("ListBySecurity() = %v, %v", cas, err)
	}
	if _, err := e.env.db.Conn().ExecContext(t.Context(), `UPDATE investment_transactions SET created_at = ? WHERE CAST(id AS VARCHAR) = ?`,
		cas[0].CreatedAt.Time().Add(-time.Second), row.ID.String()); err != nil {
		t.Fatal(err)
	}
}

// A position whose rows do not agree with a merger or a spin-off of its
// security is not replayed: the heal keeps it, and counts it as skipped. A
// row dated before the action and written after it is one such row; an
// account that the action did not change, but whose rows hold shares on its
// date, is another; and so is a row dated after the action that was there
// when it ran (before HIGH-17).
func TestRebuildPositions_KeepsAPositionThatDisagreesWithTheAction(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		acct  int
		write func(t *testing.T, e mergerEnv)
		want  [2]string
	}{
		// A replay would give 15 @ 77.3333: (10 @ 100 + 5 @ 90) × 80%.
		{"a row before the spin-off written after it", 2, func(t *testing.T, e mergerEnv) {
			legacyRowBeforeSpinOff(t, e, 2, false)
		}, [2]string{"15", "83.3333"}},
		// A replay would give 5 @ 72.
		{"an account that the spin-off did not change", 3, func(t *testing.T, e mergerEnv) {
			legacyRowBeforeSpinOff(t, e, 3, true)
		}, [2]string{"5", "90"}},
		// Before HIGH-17 the spin-off cut the cost of the April buy too: 20 @
		// 88. A replay would give 20 @ 100.
		{"a row after the spin-off that was there when it ran", 2, func(t *testing.T, e mergerEnv) {
			buy := replayBuy(t, e, 2, e.parent, day(time.April, 1), "10", "120")
			backdate(t, e, buy)
			pos, err := e.env.positionRepo.GetByAccountAndSecurity(t.Context(), e.accounts[2].ID, e.parent)
			if err != nil {
				t.Fatal(err)
			}
			pos.AverageCostPerShare = bm("88")
			if err := e.env.positionRepo.CreateOrUpdate(t.Context(), pos); err != nil {
				t.Fatal(err)
			}
		}, [2]string{"20", "88"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newMergerEnv(t)
			if err := e.spinOff(SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}); err != nil {
				t.Fatal(err)
			}
			c.write(t, e)
			res, err := e.env.invSvc.RebuildPositions(t.Context(), e.accounts[c.acct].ID)
			if err != nil {
				t.Fatalf("RebuildPositions() error = %v", err)
			}
			if res.SkippedSecurities != 1 {
				t.Errorf("SkippedSecurities = %d, want 1", res.SkippedSecurities)
			}
			assertPosition(t, e, "after the heal", c.acct, e.parent, c.want[0], c.want[1])
		})
	}
}

// replayOp is a buy or a sale of the parent or the new security in an
// average-cost account, for TestReplayedPosition_EntryOrder_Property.
type replayOp struct {
	acct   int
	kid    bool
	date   types.Date
	buy    bool
	shares int
	price  int
}

func (op replayOp) write(e mergerEnv) (*Transaction, error) {
	sec := e.parent
	if op.kid {
		sec = e.child
	}
	p := types.NewMoneyFromInt(int64(op.price))
	if op.buy {
		return e.env.invSvc.Buy(context.Background(), e.accounts[op.acct].ID, sec, op.date, bq(fmt.Sprint(op.shares)), nil, &p, types.ZeroMoney, "")
	}
	return e.env.invSvc.Sell(context.Background(), e.accounts[op.acct].ID, sec, op.date, bq(fmt.Sprint(op.shares)), nil, &p, types.ZeroMoney, "", nil)
}

// A ledger entered in any order, after a spin-off, leaves the positions of
// the ledger order: a twin enters the same rows in the ledger order, and both
// agree with the heal. Rows of the parent are dated after the spin-off (a row
// on or before it is refused), and rows of the new security on any date. A
// row that its place leaves short of shares in the order of entry is entered
// again after the others. The twin then deletes one row, and so does the
// ledger.
func TestReplayedPosition_EntryOrder_Property(t *testing.T) {
	t.Parallel()
	accepted := 0
	for seed := uint64(1); accepted < 25 && seed < 200; seed++ {
		r := rand.New(rand.NewPCG(seed, 0x484947483531))
		var ops []replayOp
		for range 4 + r.IntN(6) {
			op := replayOp{acct: 2 + r.IntN(2), kid: r.IntN(2) == 0, buy: r.IntN(3) > 0,
				shares: 1 + r.IntN(6), price: 10 + r.IntN(150)}
			first := 2 // March 2: after the spin-off
			if op.kid {
				first = -40 // January 21
			}
			op.date = dsDate.AddDays(first + r.IntN(120))
			ops = append(ops, op)
		}
		params := SpinOffParams{ShareRatio: []float64{1, 0.5, 0.25}[r.IntN(3)], ParentAllocationPct: 70}
		setup := func(t *testing.T) mergerEnv {
			e := newMergerEnv(t)
			replayBuy(t, e, 3, e.parent, day(time.January, 15), "6", "50")
			replayBuy(t, e, 2, e.child, day(time.January, 20), "4", "30")
			if err := e.spinOff(params); err != nil {
				t.Fatalf("SpinOff() error = %v", err)
			}
			return e
		}

		// The twin: the rows in the ledger order, without those it refuses.
		twin := setup(t)
		sorted := slices.Clone(ops)
		slices.SortStableFunc(sorted, func(a, b replayOp) int {
			if c := a.date.Time().Compare(b.date.Time()); c != 0 {
				return c
			}
			if a.buy != b.buy {
				if a.buy {
					return -1
				}
				return 1
			}
			return 0
		})
		var ledger []replayOp
		var twinRows []*Transaction
		for _, op := range sorted {
			txn, err := op.write(twin)
			if err != nil {
				continue
			}
			ledger = append(ledger, op)
			twinRows = append(twinRows, txn)
		}
		if len(ledger) < 3 {
			continue
		}
		accepted++

		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			e := setup(t)
			order := r.Perm(len(ledger))
			rows := make([]*Transaction, len(ledger))
			for pending := order; len(pending) > 0; {
				var later []int
				for _, i := range pending {
					txn, err := ledger[i].write(e)
					if err != nil {
						var short *InsufficientSharesError
						var ledgerShort *LedgerShortOfSharesError
						if !errors.As(err, &short) && !errors.As(err, &ledgerShort) {
							t.Fatalf("row %d %+v: error = %v", i, ledger[i], err)
						}
						later = append(later, i)
						continue
					}
					rows[i] = txn
				}
				if len(later) == len(pending) {
					t.Fatalf("rows %v are refused in every order", later)
				}
				pending = later
			}
			comparePositions(t, e, twin, "after the rows")

			for _, acct := range []int{2, 3} {
				if _, err := e.env.invSvc.RebuildPositions(t.Context(), e.accounts[acct].ID); err != nil {
					t.Fatalf("RebuildPositions() error = %v", err)
				}
			}
			comparePositions(t, e, twin, "after the heal")

			i := r.IntN(len(ledger))
			errE := e.env.invSvc.DeleteTransaction(t.Context(), rows[i].ID)
			errT := twin.env.invSvc.DeleteTransaction(t.Context(), twinRows[i].ID)
			if (errE == nil) != (errT == nil) {
				t.Fatalf("delete of row %d %+v: error = %v, twin error = %v", i, ledger[i], errE, errT)
			}
			comparePositions(t, e, twin, "after the delete")
		})
	}
	if accepted < 25 {
		t.Fatalf("only %d ledgers had 3 rows", accepted)
	}
}

// comparePositions compares the positions of both securities in the
// average-cost accounts of two environments.
func comparePositions(t *testing.T, e, twin mergerEnv, what string) {
	t.Helper()
	for _, acct := range []int{2, 3} {
		for _, sec := range []struct {
			name   string
			e, twn types.ID
		}{{"parent", e.parent, twin.parent}, {"new security", e.child, twin.child}} {
			got, err := e.env.positionRepo.GetByAccountAndSecurity(t.Context(), e.accounts[acct].ID, sec.e)
			if err != nil {
				t.Fatal(err)
			}
			want, err := twin.env.positionRepo.GetByAccountAndSecurity(t.Context(), twin.accounts[acct].ID, sec.twn)
			if err != nil {
				t.Fatal(err)
			}
			if !got.Shares.Equal(want.Shares) || !got.AverageCostPerShare.Equal(want.AverageCostPerShare) {
				t.Errorf("%s: %s of %s = %s @ %s, twin %s @ %s", what, sec.name, dsAccounts[acct].name,
					got.Shares, got.AverageCostPerShare, want.Shares, want.AverageCostPerShare)
			}
		}
	}
}

// A position that no replay rebuilds keeps the steps of a split: the shares
// held on the date scale, at the same cost, and a split dated before a later
// row that removed shares is refused, also when that row sold every share.
func TestSplit_PositionThatDisagreesWithASpinOff(t *testing.T) {
	t.Parallel()
	e := newMergerEnv(t)
	if err := e.spinOff(SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}); err != nil {
		t.Fatal(err)
	}
	legacyRowBeforeSpinOff(t, e, 2, false) // 15 @ 83.33333333
	runSplit(t, e.env, e.parent, day(time.May, 1), 2, 1)
	// The stored cost, 15 × 83.33333333, over 30 shares.
	assertPosition(t, e, "after the split", 2, e.parent, "30", "41.6667")

	replaySell(t, e, 2, e.parent, day(time.June, 1), "30", "50")
	before := investmentTables(t, e.env)
	_, err := e.env.caSvc.Split(t.Context(), e.parent, day(time.May, 15), SplitParams{Numerator: 2, Denominator: 1})
	assertRefusedUnchanged[*SplitBeforeLaterRowError](t, e.env, "a split before the sale", err, before)
}

// A position that no replay rebuilds keeps the steps of a delete, which
// refuse a row dated on or before a split of the security
// (refuseStepBeforeAction). A row after it is undone in steps.
func TestReverse_PositionThatDisagreesWithASpinOff(t *testing.T) {
	t.Parallel()
	e := newMergerEnv(t)
	if err := e.spinOff(SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}); err != nil {
		t.Fatal(err)
	}
	legacyRowBeforeSpinOff(t, e, 2, false) // 15 @ 83.3333
	sale := replaySell(t, e, 2, e.parent, day(time.April, 1), "5", "90")
	runSplit(t, e.env, e.parent, day(time.May, 1), 2, 1) // 20 @ 41.6667
	late := replaySell(t, e, 2, e.parent, day(time.June, 1), "4", "50")

	before := investmentTables(t, e.env)
	assertRefusedUnchanged[*UnreplayableReversalError](t, e.env, "delete of a sale before the split",
		e.env.invSvc.DeleteTransaction(t.Context(), sale.ID), before)
	if err := e.env.invSvc.DeleteTransaction(t.Context(), late.ID); err != nil {
		t.Fatalf("DeleteTransaction(after the split) error = %v", err)
	}
	assertPosition(t, e, "after the delete", 2, e.parent, "20", "41.6667")
}

// A merger and a spin-off write the position of each account that they
// change as a replay of its ledger, the value that the heal gives. Their
// steps round on another path: Average Two holds 1 share of the target at
// $10.0001 and 1 at $10 (stored at 10.0001), and the action gives it 2 shares
// at $10. The steps gave 4 @ 10.0001 (2 × 10.0001 + 20, over 4), the replay
// 4 @ 10.0000 (20.0001 + 20, over 4).
func TestActionReplaysThePositionsItChanges(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		action func(e mergerEnv) error
	}{
		{"merger", func(e mergerEnv) error {
			_, err := e.env.caSvc.Merger(t.Context(), e.parent, e.target, dsDate, MergerParams{ExchangeRatio: paramDec("1")})
			return err
		}},
		{"spin-off", func(e mergerEnv) error { return e.spinOff(SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newMergerEnv(t)
			price := map[string]string{"merger": "10", "spin-off": "50"}[c.name]
			replayBuy(t, e, 3, e.parent, day(time.January, 15), "2", price)
			replayBuy(t, e, 3, e.target, day(time.January, 20), "1", "10.0001")
			replayBuy(t, e, 3, e.target, day(time.January, 21), "1", "10")
			if err := c.action(e); err != nil {
				t.Fatalf("action error = %v", err)
			}
			assertPosition(t, e, "after the action", 3, e.target, "4", "10")
			if _, err := e.env.invSvc.RebuildPositions(t.Context(), e.accounts[3].ID); err != nil {
				t.Fatal(err)
			}
			assertPosition(t, e, "after the heal", 3, e.target, "4", "10")
		})
	}
}

// The reversal of a spin-off gives the parent back the cost of its ledger.
// Its steps divide the stored cost by the parent's part: a spin-off that
// keeps 10% of $1.2345 stores $0.1235, and $0.1235 / 10% is $1.2350.
func TestReverseSpinOff_ReplaysTheParent(t *testing.T) {
	t.Parallel()
	e := newDSEnv(t)
	m := mergerEnv{dsEnv: e, target: e.child}
	replayBuy(t, m, 2, e.parent, day(time.January, 10), "10", "1.2345")
	ca, err := e.env.caSvc.SpinOff(t.Context(), e.parent, e.child, dsDate, SpinOffParams{ShareRatio: 1, ParentAllocationPct: 10}, bm("1"))
	if err != nil {
		t.Fatalf("SpinOff() error = %v", err)
	}
	assertPosition(t, m, "after the spin-off", 2, e.parent, "10", "0.1235")
	if err := e.env.caSvc.DeleteAction(t.Context(), ca.ID); err != nil {
		t.Fatalf("DeleteAction() error = %v", err)
	}
	assertPosition(t, m, "after the reversal", 2, e.parent, "10", "1.2345")
}

// The replay gives a spin-off the parent cost that the spin-off gave: the
// stored average, at types.PerSharePlaces, times the parent's part, at those
// places (planSpinOff). Average Two holds 10,000 shares at $10.00000001 and
// 10,000 at $10: the average is $10.000000005, stored as $10.00000001, and a
// spin-off that keeps 50% gives $5.00000001. Half of the unrounded average
// would be $5.00000000.
func TestSpinOffReplay_RoundsTheParentAsTheSpinOff(t *testing.T) {
	t.Parallel()
	e := newMergerEnv(t)
	replayBuy(t, e, 3, e.parent, day(time.January, 15), "10000", "10.00000001")
	replayBuy(t, e, 3, e.parent, day(time.January, 16), "10000", "10")
	if err := e.spinOff(SpinOffParams{ShareRatio: 1, ParentAllocationPct: 50}); err != nil {
		t.Fatalf("SpinOff() error = %v", err)
	}
	// assertPosition compares at 4 places; this rounding is in the 8th.
	exact := func(what string) {
		t.Helper()
		pos, err := e.env.positionRepo.GetByAccountAndSecurity(t.Context(), e.accounts[3].ID, e.parent)
		if err != nil {
			t.Fatalf("%s: GetByAccountAndSecurity() error = %v", what, err)
		}
		if !pos.Shares.Equal(bq("20000")) || !pos.AverageCostPerShare.Equal(bm("5.00000001")) {
			t.Errorf("%s: position = %s @ %s, want 20000 @ 5.00000001", what, pos.Shares, pos.AverageCostPerShare)
		}
	}
	exact("after the spin-off")
	if _, err := e.env.invSvc.RebuildPositions(t.Context(), e.accounts[3].ID); err != nil {
		t.Fatal(err)
	}
	exact("after the heal")
}
