package investment

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/types"
)

// MED-10: the reversal of a corporate action ignored later corporate actions
// that wrote no row of its security, ParseSplitRatio took a ratio with text
// after it, a 1:1 split was recorded, and a status change wrote every column.

// The reversal of a spin-off after a later merger or spin-off of its parent or
// its new security took the cost back to the parent, or deleted the shares,
// after the later action had moved them to its own target. A split has the
// same defect with an action that ran after it on its own date.
func TestDeleteAction_RefusedByALaterAction(t *testing.T) {
	t.Parallel()
	half := SpinOffParams{ShareRatio: 1, ParentAllocationPct: 50}
	spin := func(e mergerEnv, from, to types.ID, date types.Date) (*CorporateAction, error) {
		return e.env.caSvc.SpinOff(t.Context(), from, to, date, half, bm("10"))
	}
	merge := func(e mergerEnv, from, to types.ID, date types.Date) (*CorporateAction, error) {
		return e.env.caSvc.Merger(t.Context(), from, to, date, MergerParams{ExchangeRatio: paramDec("1")})
	}
	split := func(e mergerEnv, _, _ types.ID, date types.Date) (*CorporateAction, error) {
		return e.env.caSvc.Split(t.Context(), e.parent, date, SplitParams{Numerator: 2, Denominator: 1})
	}
	type actionFunc func(e mergerEnv, from, to types.ID, date types.Date) (*CorporateAction, error)
	spinOffStays := "tmoney cannot reverse a merger, so the spin-off stays"
	for _, tc := range []struct {
		name    string
		first   actionFunc
		later   actionFunc
		ofChild bool
		remedy  string
	}{
		{"spin-off, merger of the parent", spin, merge, false, spinOffStays},
		{"spin-off, spin-off of the parent", spin, spin, false, "reverse the spin-off of PARN first"},
		{"spin-off, merger of the new security", spin, merge, true, spinOffStays},
		{"spin-off, spin-off of the new security", spin, spin, true, "reverse the spin-off of KIDS first"},
		{"split, merger", split, merge, false, "tmoney cannot reverse a merger, so the stock split stays"},
		{"split, spin-off", split, spin, false, "reverse the spin-off of PARN first"},
	} {
		for _, date := range []types.Date{dsDate, day(time.April, 1)} {
			if tc.ofChild && date.Equal(dsDate) {
				// Its own rows of the new security are dated then: covered by
				// the April case.
				continue
			}
			t.Run(fmt.Sprintf("%s on %s", tc.name, date), func(t *testing.T) {
				t.Parallel()
				e := newMergerEnv(t)
				first, err := tc.first(e, e.parent, e.child, dsDate)
				if err != nil {
					t.Fatalf("first action error = %v", err)
				}
				from := e.parent
				if tc.ofChild {
					from = e.child
				}
				later, err := tc.later(e, from, createSec(t, e.env.secRepo, "OTHR").ID, date)
				if err != nil {
					t.Fatalf("later action error = %v", err)
				}
				before := investmentTables(t, e.env)
				err = e.env.caSvc.DeleteAction(t.Context(), first.ID)
				assertRefusedUnchanged[*ActionBeforeLaterEventError](t, e.env, "reversal", err, before)
				if err == nil || !strings.Contains(err.Error(), tc.remedy) {
					t.Errorf("error = %v, want the remedy %q", err, tc.remedy)
				}
				if later.ActionType == ActionTypeMerger {
					return
				}
				// The remedy works.
				for _, ca := range []*CorporateAction{later, first} {
					if err := e.env.caSvc.DeleteAction(t.Context(), ca.ID); err != nil {
						t.Fatalf("DeleteAction(%s) error = %v", ca.ActionType, err)
					}
				}
				assertLotCost(t, e.env, e.lots[0][0], "100")
				assertPosition(t, e, "after both reversals", 2, e.parent, "10", "100")
			})
		}
	}
}

// Two spin-offs into one security on one date write rows of the same kind. The
// reversal of one deleted the shares that the other gave.
func TestReverseSpinOff_RefusedByAnotherActionIntoTheSameSecurity(t *testing.T) {
	t.Parallel()
	e := newMergerEnv(t)
	other := createSec(t, e.env.secRepo, "OTHR").ID
	replayBuy(t, e, 2, other, day(time.January, 10), "4", "50")
	params := SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}
	var actions []*CorporateAction
	// Two of one parent, and one of another: each refusal names the rows on
	// the same date, not a spin-off to reverse first, which is refused too.
	for _, parent := range []types.ID{e.parent, e.parent, other} {
		ca, err := e.env.caSvc.SpinOff(t.Context(), parent, e.child, dsDate, params, bm("10"))
		if err != nil {
			t.Fatalf("SpinOff() error = %v", err)
		}
		actions = append(actions, ca)
	}
	for _, ca := range actions {
		before := investmentTables(t, e.env)
		err := e.env.caSvc.DeleteAction(t.Context(), ca.ID)
		assertRefusedUnchanged[*ActionBeforeLaterEventError](t, e.env, "reversal", err, before)
		if err == nil || !strings.Contains(err.Error(), "gave shares of KIDS on the same date") {
			t.Errorf("error = %v, want the other spin-off named", err)
		}
	}
}

// A spin-off of the new security dated before the spin-off that gave it, and
// recorded after it, applies to the shares held before. Nobody held any, so it
// does not refuse the reversal. One recorded before HIGH-17 changed each lot
// that was there when it ran, whatever its date, and it does.
func TestReverseSpinOff_BackDatedSpinOffOfTheNewSecurity(t *testing.T) {
	t.Parallel()
	february := day(time.February, 1)
	params := SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy %t", legacy), func(t *testing.T) {
			t.Parallel()
			e := newMergerEnv(t)
			first, err := e.env.caSvc.SpinOff(t.Context(), e.parent, e.child, dsDate, params, bm("10"))
			if err != nil {
				t.Fatalf("SpinOff() error = %v", err)
			}
			date := february
			if legacy {
				date = day(time.April, 1)
			}
			grand := createSec(t, e.env.secRepo, "GRND").ID
			if _, err := e.env.caSvc.SpinOff(t.Context(), e.child, grand, date, params, bm("5")); err != nil {
				t.Fatalf("SpinOff(KIDS) error = %v", err)
			}
			if legacy {
				// What a spin-off dated February 1 left before HIGH-17.
				for _, q := range []string{
					"UPDATE corporate_actions SET action_date = ? WHERE CAST(target_security_id AS VARCHAR) = ?",
					"UPDATE investment_transactions SET date = ? WHERE CAST(security_id AS VARCHAR) = ?",
				} {
					if _, err := e.env.db.Conn().ExecContext(t.Context(), q, february.Time(), grand.String()); err != nil {
						t.Fatal(err)
					}
				}
			}
			before := investmentTables(t, e.env)
			err = e.env.caSvc.DeleteAction(t.Context(), first.ID)
			if legacy {
				assertRefusedUnchanged[*ActionBeforeLaterEventError](t, e.env, "reversal", err, before)
				return
			}
			if err != nil {
				t.Fatalf("DeleteAction() error = %v", err)
			}
			assertLotCost(t, e.env, e.lots[0][0], "100")
			assertPosition(t, e, "after the reversal", 2, e.parent, "10", "100")
		})
	}
}

// A later split does not refuse a reversal: shares and costs are what they are
// when the reversed action never ran. The ratios and the allocation are exact
// at the places the columns keep.
func TestDeleteAction_LaterSplits_Property(t *testing.T) {
	t.Parallel()
	ratios := []SplitParams{{2, 1}, {1, 2}, {4, 1}, {5, 1}, {1, 5}}
	for seed := range uint64(8) {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			r := rand.New(rand.NewPCG(seed, 10))
			spinOff := seed%2 == 0
			first := ratios[r.IntN(len(ratios))]
			type split struct {
				child  bool
				params SplitParams
			}
			later := make([]split, 1+r.IntN(3))
			for i := range later {
				later[i] = split{spinOff && r.IntN(3) == 0, ratios[r.IntN(len(ratios))]}
			}
			// holdings runs the later splits, with or without the first
			// action and its reversal, and gives what the accounts hold.
			holdings := func(withFirst bool) string {
				e := newMergerEnv(t)
				var ca *CorporateAction
				var err error
				switch {
				case !withFirst:
				case spinOff:
					ca, err = e.env.caSvc.SpinOff(t.Context(), e.parent, e.child, dsDate, SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}, bm("10"))
				default:
					ca, err = e.env.caSvc.Split(t.Context(), e.parent, dsDate, first)
				}
				if err != nil {
					t.Fatalf("first action error = %v", err)
				}
				for i, s := range later {
					sec := e.parent
					if s.child {
						sec = e.child
					}
					if _, err := e.env.caSvc.Split(t.Context(), sec, day(time.April, 1+i), s.params); err != nil {
						t.Fatalf("Split() error = %v", err)
					}
				}
				if ca != nil {
					if err := e.env.caSvc.DeleteAction(t.Context(), ca.ID); err != nil {
						t.Fatalf("DeleteAction() error = %v", err)
					}
				}
				var out []string
				for _, sec := range []types.ID{e.parent, e.child} {
					lots, err := e.env.lotRepo.ListByAccountAndSecurity(t.Context(), e.accounts[0].ID, sec, true)
					if err != nil {
						t.Fatal(err)
					}
					for _, l := range lots {
						out = append(out, fmt.Sprintf("lot %s of %s @ %s", l.Shares, l.OriginalShares, l.CostPerShare.PerShareString()))
					}
					pos, err := e.env.positionRepo.GetByAccountAndSecurity(t.Context(), e.accounts[2].ID, sec)
					if err != nil {
						t.Fatal(err)
					}
					out = append(out, fmt.Sprintf("position %s @ %s", pos.Shares, pos.AverageCostPerShare.PerShareString()))
				}
				return strings.Join(out, "\n")
			}
			if got, want := holdings(true), holdings(false); got != want {
				t.Errorf("first %v (spin-off %t), later %v: after the reversal\n%s\nwant\n%s", first, spinOff, later, got, want)
			}
		})
	}
}

func TestParseSplitRatio_Property(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(1, 2))
	garbage := []string{"x", ":1", ".5", " 1", "e2", "/1", ",000"}
	for range 500 {
		n, d := 1+r.IntN(200), 1+r.IntN(200)
		ratio := fmt.Sprintf("%d:%d", n, d)
		got, err := ParseSplitRatio(ratio)
		if n == d {
			if err == nil {
				t.Errorf("ParseSplitRatio(%q) accepted a split that changes nothing", ratio)
			}
			continue
		}
		if err != nil || *got != (SplitParams{Numerator: n, Denominator: d}) {
			t.Errorf("ParseSplitRatio(%q) = %v, %v", ratio, got, err)
		}
		if got.RatioString() != ratio {
			t.Errorf("RatioString() = %q, want %q", got.RatioString(), ratio)
		}
		g := garbage[r.IntN(len(garbage))]
		for _, bad := range []string{ratio + g, fmt.Sprintf("%d%s:%d", n, g, d)} {
			if got, err := ParseSplitRatio(bad); err == nil {
				t.Errorf("ParseSplitRatio(%q) = %v, want an error", bad, got)
			}
		}
	}
}

// A 1:1 split changed nothing, but it was recorded, and it then refused rows
// dated before it. A lot that catches up with the splits of its security
// passes over one that a file already holds.
func TestSplit_EqualSides(t *testing.T) {
	t.Parallel()
	e := newMergerEnv(t)
	for _, n := range []int{1, 3} {
		before := investmentTables(t, e.env)
		_, err := e.env.caSvc.Split(t.Context(), e.parent, dsDate, SplitParams{Numerator: n, Denominator: n})
		if err == nil || !strings.Contains(err.Error(), "changes no shares") {
			t.Errorf("Split(%d:%d) error = %v, want it refused", n, n, err)
		}
		if after := investmentTables(t, e.env); after != before {
			t.Errorf("a refused %d:%d split wrote to the tables", n, n)
		}
	}
	old := NewCorporateAction(ActionTypeSplit, e.parent, dsDate, `{"numerator":1,"denominator":1}`)
	if err := e.env.caRepo.Create(t.Context(), old); err != nil {
		t.Fatal(err)
	}
	if _, err := e.env.caSvc.Split(t.Context(), e.parent, day(time.April, 1), SplitParams{Numerator: 2, Denominator: 1}); err != nil {
		t.Fatalf("Split(2:1) error = %v", err)
	}
	txn := replayBuy(t, e, 0, e.parent, day(time.February, 1), "5", "100")
	if n, err := e.env.caSvc.CatchUpSplitsForTransaction(t.Context(), txn.ID); err != nil || n != 1 {
		t.Fatalf("CatchUpSplitsForTransaction() = %d, %v; want 1 split applied", n, err)
	}
	lot, err := e.env.lotRepo.GetBySourceTransaction(t.Context(), txn.ID)
	if err != nil || !lot.Shares.Equal(bq("10")) {
		t.Errorf("lot = %v, %v; want 10 shares", lot, err)
	}
}

// SetClearedStatus wrote every column of the row from an earlier read.
func TestSetClearedStatus_WritesOnlyTheStatus(t *testing.T) {
	t.Parallel()
	e := newMergerEnv(t)
	txn := replayBuy(t, e, 0, e.parent, day(time.February, 1), "5", "100")
	for _, cleared := range []bool{true, false} {
		if err := e.env.db.WithTx(t.Context(), func(tx db.Queryer) error {
			// A write that names another column than these two fails.
			q := &failingQueryer{inner: tx, failSubstr: "account_id ="}
			return e.env.invSvc.InTx(q).SetClearedStatus(t.Context(), txn.ID, cleared)
		}); err != nil {
			t.Fatalf("SetClearedStatus(%t) error = %v", cleared, err)
		}
		got, err := e.env.invRepo.GetByID(t.Context(), txn.ID)
		if err != nil {
			t.Fatal(err)
		}
		if (got.Status == TransactionStatusCleared) != cleared {
			t.Errorf("status = %s after SetClearedStatus(%t)", got.Status, cleared)
		}
		if !got.TotalAmount.Equal(txn.TotalAmount) || !got.Date.Equal(txn.Date) || got.Memo != txn.Memo {
			t.Errorf("row = %+v, want only the status changed from %+v", got, txn)
		}
	}
}
