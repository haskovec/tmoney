package investment

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/types"
)

// MED-09: a replay kept 66.6666666666666667 shares where the column keeps
// 66.66666667, so the sale of all the shares that tmoney showed was refused.

func (f splitFixture) stored(t *testing.T, acct *account.Account) *Position {
	t.Helper()
	pos, err := f.env.positionRepo.GetByAccountAndSecurity(t.Context(), acct.ID, f.sec)
	if err != nil {
		t.Fatalf("GetByAccountAndSecurity() error = %v", err)
	}
	return pos
}

func (f splitFixture) wantShares(t *testing.T, what string, acct *account.Account, want string) {
	t.Helper()
	if got := f.stored(t, acct).Shares; !got.Equal(bq(want)) {
		t.Errorf("%s: stored shares = %s, want %s", what, got, want)
	}
}

// wantReplay checks that the replay, the shares held today and the heal give
// exactly the stored shares, and that the figures that walk the ledger work.
func (f splitFixture) wantReplay(t *testing.T, what string, acct *account.Account) {
	t.Helper()
	stored := f.stored(t, acct)
	replayed, ok, err := f.env.invSvc.replayedPosition(t.Context(), acct, f.sec, nil)
	if err != nil || !ok {
		t.Fatalf("%s: replayedPosition() ok = %v, error = %v", what, ok, err)
	}
	if !replayed.Shares.Equal(stored.Shares) {
		t.Fatalf("%s: the replay gives %s shares, stored %s", what, replayed.Shares, stored.Shares)
	}
	held, err := sharesHeldOn(t.Context(), f.env.invRepo, f.env.caRepo, acct.ID, f.sec, types.Today())
	if err != nil || !held.Equal(stored.Shares) {
		t.Fatalf("%s: sharesHeldOn() = %s, %v; stored %s", what, held, err, stored.Shares)
	}
	if _, err := f.env.invSvc.HealAllAccounts(t.Context()); err != nil {
		t.Fatalf("%s: HealAllAccounts() error = %v", what, err)
	}
	if healed := f.stored(t, acct); !healed.Shares.Equal(stored.Shares) || !healed.AverageCostPerShare.Equal(stored.AverageCostPerShare) {
		t.Fatalf("%s: the heal changed %s @ %s to %s @ %s", what, stored.Shares, stored.AverageCostPerShare, healed.Shares, healed.AverageCostPerShare)
	}
	if _, _, err := f.env.valSvc.realizedGain(acct.ID, f.sec, false); err != nil {
		t.Fatalf("%s: realizedGain() error = %v", what, err)
	}
}

// wantNoPosition checks that no position is stored, not one of 0 shares.
func (f splitFixture) wantNoPosition(t *testing.T, what string, acct *account.Account) {
	t.Helper()
	list, err := f.env.positionRepo.ListByAccount(t.Context(), acct.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range list {
		if p.SecurityID == f.sec {
			t.Errorf("%s: a position of %s shares is still stored", what, p.Shares)
		}
	}
}

// Each kind of row can remove all the shares after a split that rounded them
// up or down, and its delete gives them back. The split can then be reversed.
func TestSplit_NonLot_AllSharesCanLeave(t *testing.T) {
	t.Parallel()
	on := day(time.July, 1)
	p := bm("120")
	for _, r := range [][2]int{{2, 3}, {1, 3}} {
		for name, leave := range map[string]func(f splitFixture, a *account.Account, q types.Quantity) (types.ID, error){
			"sell": func(f splitFixture, a *account.Account, q types.Quantity) (types.ID, error) {
				txn, err := f.env.invSvc.Sell(t.Context(), a.ID, f.sec, on, q, nil, &p, types.ZeroMoney, "", nil)
				if err != nil {
					return types.ID{}, err
				}
				return txn.ID, nil
			},
			"fee liquidation": func(f splitFixture, a *account.Account, q types.Quantity) (types.ID, error) {
				txn, err := f.env.invSvc.FeeLiquidation(t.Context(), a.ID, f.sec, on, q, nil, &p, types.ZeroMoney, "", nil)
				if err != nil {
					return types.ID{}, err
				}
				return txn.ID, nil
			},
			"share transfer": func(f splitFixture, a *account.Account, q types.Quantity) (types.ID, error) {
				to := f.account(t, "To", false)
				res, err := f.env.invSvc.TransferShares(t.Context(), a.ID, to.ID, f.sec, on, q, "", nil)
				if err != nil {
					return types.ID{}, err
				}
				f.wantShares(t, "destination", to, q.String())
				return res.SourceTransaction.ID, nil
			},
		} {
			t.Run(fmt.Sprintf("%d:%d %s", r[0], r[1], name), func(t *testing.T) {
				t.Parallel()
				f := newSplitFixture(t, "ALLS")
				a := f.account(t, "Plain", false)
				f.buy(t, a, day(time.March, 1), "100", "60")
				ca := f.split(t, day(time.June, 3), r[0], r[1])
				all := f.stored(t, a).Shares
				id, err := leave(f, a, all)
				if err != nil {
					t.Fatalf("remove all %s shares: error = %v", all, err)
				}
				f.wantNoPosition(t, "after all shares left", a)
				f.wantReplay(t, "after all shares left", a)
				if err := f.env.invSvc.DeleteTransaction(t.Context(), id); err != nil {
					t.Fatalf("DeleteTransaction() error = %v", err)
				}
				f.wantShares(t, "after the delete", a, all.String())
				f.wantReplay(t, "after the delete", a)
				if err := f.env.caSvc.DeleteAction(t.Context(), ca.ID); err != nil {
					t.Fatalf("DeleteAction() error = %v", err)
				}
				f.wantShares(t, "after the reversal of the split", a, "100")
				f.wantReplay(t, "after the reversal of the split", a)
			})
		}
	}
}

// A sale of more than the stored shares is refused, and names what is held.
func TestSplit_NonLot_MoreThanTheStoredShares_Refused(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t, "OVER")
	a := f.account(t, "Plain", false)
	f.buy(t, a, day(time.March, 1), "100", "60")
	f.split(t, day(time.June, 3), 2, 3)
	p := bm("90")
	_, err := f.env.invSvc.Sell(t.Context(), a.ID, f.sec, day(time.July, 1), bq("66.66666668"), nil, &p, types.ZeroMoney, "", nil)
	short, ok := errors.AsType[*InsufficientSharesError](err)
	if !ok || !short.Available.Equal(bq("66.66666667")) {
		t.Fatalf("Sell() error = %v, want an InsufficientSharesError with 66.66666667 available", err)
	}
	f.wantShares(t, "after the refusal", a, "66.66666667")
}

// What a full sale leaves is less than a stored share. A later split does not
// make a share of it, and a later merger or spin-off gives nothing for it.
func TestSplit_NonLot_NothingComesBackAfterAFullSale(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (splitFixture, *account.Account) {
		f := newSplitFixture(t, "GONE")
		a := f.account(t, "Plain", false)
		f.buy(t, a, day(time.March, 1), "100", "60")
		f.split(t, day(time.April, 1), 1, 3)
		f.sell(t, a, day(time.May, 1), "33.33333333")
		return f, a
	}
	t.Run("split", func(t *testing.T) {
		t.Parallel()
		f, a := setup(t)
		f.split(t, day(time.June, 3), 100, 1)
		f.wantNoPosition(t, "after the second split", a)
		f.wantReplay(t, "after the second split", a)
		f.buy(t, a, day(time.July, 1), "10", "5")
		f.split(t, day(time.August, 1), 100, 1)
		f.wantPosition(t, a, "1000", "0.05")
	})
	for name, run := range map[string]func(f splitFixture, target types.ID) error{
		"merger": func(f splitFixture, target types.ID) error {
			_, err := f.env.caSvc.Merger(t.Context(), f.sec, target, day(time.June, 3), MergerParams{ExchangeRatio: paramDec("2")})
			return err
		},
		"spin-off": func(f splitFixture, target types.ID) error {
			_, err := f.env.caSvc.SpinOff(t.Context(), f.sec, target, day(time.June, 3), SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}, bm("10"))
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, a := setup(t)
			if err := run(f, createSec(t, f.env.secRepo, "NEWS").ID); err != nil {
				t.Fatalf("%s error = %v", name, err)
			}
			// A replay that saw shares on the action's date would not agree
			// with the action, which gave the account none.
			f.wantReplay(t, "after the "+name, a)
			f.wantNoPosition(t, "after the "+name, a)
		})
	}
}

// All the shares that a merger or a spin-off gave for a rounded holding can be
// sold, and those of the parent too.
func TestAction_NonLot_AllSharesOfARoundedHoldingCanBeSold(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"merger", "spin-off"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newSplitFixture(t, "RNDH")
			a := f.account(t, "Plain", false)
			target := splitFixture{env: f.env, sec: createSec(t, f.env.secRepo, "TRGT").ID}
			f.buy(t, a, day(time.March, 1), "100", "60")
			f.split(t, day(time.April, 1), 2, 3)
			held := []splitFixture{target}
			var err error
			if name == "merger" {
				_, err = f.env.caSvc.Merger(t.Context(), f.sec, target.sec, day(time.June, 3), MergerParams{ExchangeRatio: paramDec("0.3333")})
			} else {
				held = append(held, f)
				_, err = f.env.caSvc.SpinOff(t.Context(), f.sec, target.sec, day(time.June, 3), SpinOffParams{ShareRatio: 1.0 / 3, ParentAllocationPct: 80}, bm("10"))
			}
			if err != nil {
				t.Fatalf("%s error = %v", name, err)
			}
			for _, h := range held {
				h.wantReplay(t, "after the "+name, a)
				h.sell(t, a, day(time.July, 1), h.stored(t, a).Shares.String())
				h.wantNoPosition(t, "after the sale", a)
			}
		})
	}
}

// legacyRow writes a sale as an older tmoney stored it: the row alone, with no
// check of the shares.
func (f splitFixture) legacyRow(t *testing.T, a *account.Account, date types.Date, shares string) *Transaction {
	t.Helper()
	q := bq(shares)
	txn := NewTransactionWithSecurity(a.ID, date, TransactionTypeSell, bm("1").Mul(q.Decimal()), f.sec, q)
	txn.SetPricePerShare(bm("1"))
	if err := f.env.invRepo.Create(t.Context(), txn); err != nil {
		t.Fatalf("Create(sale of %s) error = %v", shares, err)
	}
	return txn
}

// A file from before the fix still replays, also with a row that a replay with
// a rounding at each split, or one that forgets the dust, would refuse.
func TestReplay_RowsThatAnOlderVersionAccepted(t *testing.T) {
	t.Parallel()
	d := day(time.March, 1)

	t.Run("exact count across two splits", func(t *testing.T) {
		t.Parallel()
		f := newSplitFixture(t, "OLD1")
		a := f.account(t, "Plain", false)
		f.buy(t, a, d, "100", "60")
		f.split(t, day(time.April, 1), 1, 3)
		f.split(t, day(time.May, 1), 10, 1)
		f.wantShares(t, "after the splits", a, "333.33333333")
		row := f.legacyRow(t, a, day(time.June, 1), "333.33333333")
		if _, err := f.env.invSvc.HealAllAccounts(t.Context()); err != nil {
			t.Fatalf("HealAllAccounts() error = %v", err)
		}
		f.wantNoPosition(t, "after the heal", a)
		f.wantReplay(t, "after the heal", a)
		if err := f.env.invSvc.DeleteTransaction(t.Context(), row.ID); err != nil {
			t.Fatalf("DeleteTransaction() error = %v", err)
		}
		f.wantShares(t, "after the delete", a, "333.33333333")
	})

	t.Run("sale of the dust of a full sale", func(t *testing.T) {
		t.Parallel()
		f := newSplitFixture(t, "OLD2")
		a := f.account(t, "Plain", false)
		f.buy(t, a, d, "100", "60")
		f.split(t, day(time.April, 1), 1, 3)
		f.sell(t, a, day(time.May, 1), "33.33333333")
		f.split(t, day(time.June, 1), 10, 1)
		// The older replay stored 0.0000000333… here.
		dust := NewPositionWithShares(a.ID, f.sec, bq("0.00000003"), bm("18"))
		if err := f.env.positionRepo.CreateOrUpdate(t.Context(), &dust); err != nil {
			t.Fatal(err)
		}
		if _, err := f.env.invSvc.HealAllAccounts(t.Context()); err != nil {
			t.Fatalf("HealAllAccounts() error = %v", err)
		}
		f.wantNoPosition(t, "after the heal", a)

		// tmoney does not let the user sell it now, but an old row can have.
		p := bm("1")
		if _, err := f.env.invSvc.Sell(t.Context(), a.ID, f.sec, day(time.July, 1), bq("0.00000003"), nil, &p, types.ZeroMoney, "", nil); err == nil {
			t.Error("a sale of the dust was accepted")
		}
		f.legacyRow(t, a, day(time.July, 1), "0.00000003")
		f.wantReplay(t, "with the old sale of the dust", a)
		f.buy(t, a, day(time.August, 1), "10", "5")
		f.wantPosition(t, a, "10", "5")
	})
}

// Random buys, partial sales and splits with ratios that do not end, then a
// sale of all the stored shares: tmoney accepts each sale of what it shows,
// the replay always gives exactly the stored shares, and nothing stays after
// the full sale, or comes back in a split after it.
func TestSplit_NonLot_SellAll_Property(t *testing.T) {
	t.Parallel()
	seeds := uint64(12)
	if testing.Short() {
		seeds = 4
	}
	ratios := [][2]int{{2, 3}, {1, 3}, {3, 7}, {7, 6}, {10, 1}, {5, 3}, {1, 6}, {4, 1}}
	for seed := range seeds {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewPCG(seed, 0x73656c6c))
			f := newSplitFixture(t, "SALL")
			a := f.account(t, "Plain", false)
			d := splitDay(1, 1)
			var last *Transaction
			for round := range 3 {
				f.buy(t, a, d, types.NewQuantityFromDecimal(units(1_000_000+rng.Int64N(50_000_000_000))).String(), fmt.Sprint(20+rng.IntN(100)))
				for step := range 5 {
					d = d.AddDays(1)
					what := fmt.Sprintf("round %d step %d", round, step)
					switch held := f.stored(t, a).Shares; rng.IntN(4) {
					case 0:
						f.buy(t, a, d, fmt.Sprint(1+rng.IntN(50)), "30")
					case 1:
						if n := held.Decimal().Shift(8).IntPart(); n > 1 {
							f.sell(t, a, d, types.NewQuantityFromDecimal(units(1+rng.Int64N(n-1))).String())
						}
					default:
						r := ratios[rng.IntN(len(ratios))]
						f.split(t, d, r[0], r[1])
					}
					f.wantReplay(t, what, a)
				}
				d = d.AddDays(1)
				all := f.stored(t, a)
				p := bm("120")
				var err error
				if last, err = f.env.invSvc.Sell(t.Context(), a.ID, f.sec, d, all.Shares, nil, &p, types.ZeroMoney, "", nil); err != nil {
					t.Fatalf("round %d: Sell(all %s) error = %v", round, all.Shares, err)
				}
				f.wantNoPosition(t, "after the full sale", a)
				f.wantReplay(t, "after the full sale", a)
				if err := f.env.invSvc.DeleteTransaction(t.Context(), last.ID); err != nil {
					t.Fatalf("round %d: DeleteTransaction() error = %v", round, err)
				}
				f.wantShares(t, "after the delete of the sale", a, all.Shares.String())
				f.sell(t, a, d, all.Shares.String())
				d = d.AddDays(1)
				f.split(t, d, 100, 1)
				f.wantNoPosition(t, "after a split of nothing", a)
				d = d.AddDays(1)
			}
		})
	}
}
