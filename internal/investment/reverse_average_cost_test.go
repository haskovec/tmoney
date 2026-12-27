package investment

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// CRIT-06: deleting or editing a buy, reinvest, sell or fee liquidation in an
// account that does not track lots reversed it in steps on the stored
// position. A sell that emptied the position came back at a $0 average cost,
// and taking back a buy that a later sell used gave negative shares or a
// negative average. Each change now replays the position from the ledger, and
// a change that a later row needs is refused.

// avgFixture is one account that does not track lots and one security.
type avgFixture struct {
	env  *testServiceEnv
	acct *account.Account
	sec  *security.Security
}

func newAvgFixture(t *testing.T, ticker string) avgFixture {
	t.Helper()
	env := createFullTestService(t)
	return avgFixture{
		env:  env,
		acct: createInvAccount(t, env.accountRepo, "Average Brokerage"),
		sec:  createSec(t, env.secRepo, ticker),
	}
}

func avgDay(month time.Month, d int) types.Date { return types.NewDate(2024, month, d) }

func (f avgFixture) buy(t *testing.T, date types.Date, shares, price string) *Transaction {
	t.Helper()
	p := types.MustNewMoney(price)
	txn, err := f.env.svc.Buy(t.Context(), f.acct.ID, f.sec.ID, date, types.MustNewQuantity(shares), nil, &p, types.ZeroMoney, "")
	if err != nil {
		t.Fatalf("Buy(%s @ %s on %s) error = %v", shares, price, date, err)
	}
	return txn
}

func (f avgFixture) reinvest(t *testing.T, date types.Date, shares, price string) *Transaction {
	t.Helper()
	p := types.MustNewMoney(price)
	txn, err := f.env.svc.ReinvestDividend(t.Context(), f.acct.ID, f.sec.ID, date, types.MustNewQuantity(shares), nil, &p, "")
	if err != nil {
		t.Fatalf("ReinvestDividend(%s @ %s on %s) error = %v", shares, price, date, err)
	}
	return txn
}

func (f avgFixture) sell(t *testing.T, date types.Date, shares string) *Transaction {
	t.Helper()
	txn, err := f.trySell(date, shares)
	if err != nil {
		t.Fatalf("Sell(%s on %s) error = %v", shares, date, err)
	}
	return txn
}

func (f avgFixture) trySell(date types.Date, shares string) (*Transaction, error) {
	p := types.MustNewMoney("50.00")
	return f.env.svc.Sell(context.Background(), f.acct.ID, f.sec.ID, date, types.MustNewQuantity(shares), nil, &p, types.ZeroMoney, "", nil)
}

func (f avgFixture) feeLiquidation(t *testing.T, date types.Date, shares string) *Transaction {
	t.Helper()
	p := types.MustNewMoney("50.00")
	txn, err := f.env.svc.FeeLiquidation(t.Context(), f.acct.ID, f.sec.ID, date, types.MustNewQuantity(shares), nil, &p, types.ZeroMoney, "", nil)
	if err != nil {
		t.Fatalf("FeeLiquidation(%s on %s) error = %v", shares, date, err)
	}
	return txn
}

// wantPosition checks the stored position, and that it is the one a replay of
// the ledger gives.
func (f avgFixture) wantPosition(t *testing.T, shares, avg string) {
	t.Helper()
	pos, err := f.env.positionRepo.GetByAccountAndSecurity(t.Context(), f.acct.ID, f.sec.ID)
	if err != nil {
		t.Fatalf("GetByAccountAndSecurity() error = %v", err)
	}
	if pos.Shares.String() != shares || pos.AverageCostPerShare.String() != avg {
		t.Errorf("position = %s @ %s, want %s @ %s", pos.Shares, pos.AverageCostPerShare, shares, avg)
	}
	assertPositionMatchesReplay(t, f.env, f.acct.ID, f.sec.ID)
}

// wantRow checks that a row a refused change named is still in the ledger.
func (f avgFixture) wantRow(t *testing.T, id types.ID) {
	t.Helper()
	if _, err := f.env.invRepo.GetByID(t.Context(), id); err != nil {
		t.Errorf("row %s is gone after a refused change: %v", id, err)
	}
}

func wantShortOfShares(t *testing.T, err error) {
	t.Helper()
	if _, ok := errors.AsType[*LedgerShortOfSharesError](err); !ok {
		t.Fatalf("error = %v (%T), want a LedgerShortOfSharesError", err, err)
	}
}

func TestDeleteShareRemoval_AverageCost_KeepsBasis(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		feeLiq    bool
		sold      string
		laterBuy  bool // 5 shares at $20 on May 1, after the removal
		wantShare string
		wantAvg   string
	}{
		{"full sell", false, "10", false, "10", "10"},
		{"full fee liquidation", true, "10", false, "10", "10"},
		{"part sell", false, "4", false, "10", "10"},
		// 10 @ 10 and 5 @ 20: 15 @ 13.33333333.
		{"full sell then a later buy", false, "10", true, "15", "13.33333333"},
		{"part fee liquidation then a later buy", true, "4", true, "15", "13.33333333"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAvgFixture(t, "DSR"+string(rune('A'+i)))
			f.buy(t, avgDay(time.January, 2), "10", "10.00")
			var removal *Transaction
			if tc.feeLiq {
				removal = f.feeLiquidation(t, avgDay(time.March, 1), tc.sold)
			} else {
				removal = f.sell(t, avgDay(time.March, 1), tc.sold)
			}
			if tc.laterBuy {
				f.buy(t, avgDay(time.May, 1), "5", "20.00")
			}

			if err := f.env.svc.DeleteTransaction(t.Context(), removal.ID); err != nil {
				t.Fatalf("DeleteTransaction() error = %v", err)
			}
			f.wantPosition(t, tc.wantShare, tc.wantAvg)
		})
	}
}

func TestUpdateShareRemoval_AverageCost_KeepsBasis(t *testing.T) {
	t.Parallel()
	t.Run("a full sell edited to fewer shares", func(t *testing.T) {
		f := newAvgFixture(t, "USRA")
		f.buy(t, avgDay(time.January, 2), "10", "10.00")
		sold := f.sell(t, avgDay(time.March, 1), "10")
		price := types.MustNewMoney("50.00")

		if _, err := f.env.editSvc.UpdateSell(t.Context(), sold.ID, f.acct.ID, f.sec.ID, avgDay(time.March, 1), types.MustNewQuantity("8"), nil, &price, types.ZeroMoney, "", nil); err != nil {
			t.Fatalf("UpdateSell() error = %v", err)
		}
		f.wantPosition(t, "2", "10")
	})

	t.Run("a full fee liquidation edited to fewer shares", func(t *testing.T) {
		f := newAvgFixture(t, "USRB")
		f.buy(t, avgDay(time.January, 2), "10", "10.00")
		liq := f.feeLiquidation(t, avgDay(time.March, 1), "10")
		price := types.MustNewMoney("50.00")

		if _, err := f.env.editSvc.UpdateFeeLiquidation(t.Context(), liq.ID, f.acct.ID, f.sec.ID, avgDay(time.March, 1), types.MustNewQuantity("7"), nil, &price, types.ZeroMoney, "", nil); err != nil {
			t.Fatalf("UpdateFeeLiquidation() error = %v", err)
		}
		f.wantPosition(t, "3", "10")
	})

	t.Run("a sell edited to more shares than its date holds is refused", func(t *testing.T) {
		f := newAvgFixture(t, "USRC")
		f.buy(t, avgDay(time.January, 2), "10", "10.00")
		sold := f.sell(t, avgDay(time.March, 1), "4")
		f.buy(t, avgDay(time.May, 1), "10", "20.00")
		price := types.MustNewMoney("50.00")

		// 20 shares are held today, but only 10 on March 1.
		_, err := f.env.editSvc.UpdateSell(t.Context(), sold.ID, f.acct.ID, f.sec.ID, avgDay(time.March, 1), types.MustNewQuantity("12"), nil, &price, types.ZeroMoney, "", nil)
		if _, ok := errors.AsType[*InsufficientSharesError](err); !ok {
			t.Fatalf("UpdateSell() error = %v, want an InsufficientSharesError", err)
		}
		f.wantRow(t, sold.ID)
		// 6 @ 10 and 10 @ 20: 16 @ 16.25.
		f.wantPosition(t, "16", "16.25")
	})
}

func TestDeleteShareAddition_AverageCost(t *testing.T) {
	t.Parallel()
	t.Run("a buy a later sell needs is refused", func(t *testing.T) {
		f := newAvgFixture(t, "DSAA")
		f.buy(t, avgDay(time.January, 2), "10", "10.00")
		second := f.buy(t, avgDay(time.February, 1), "10", "20.00")
		f.sell(t, avgDay(time.March, 1), "15")

		wantShortOfShares(t, f.env.svc.DeleteTransaction(t.Context(), second.ID))
		f.wantRow(t, second.ID)
		f.wantPosition(t, "5", "15")
	})

	t.Run("the first buy a later sell needs is refused", func(t *testing.T) {
		f := newAvgFixture(t, "DSAB")
		first := f.buy(t, avgDay(time.January, 2), "10", "10.00")
		f.sell(t, avgDay(time.February, 1), "5")
		f.buy(t, avgDay(time.March, 1), "10", "20.00")

		wantShortOfShares(t, f.env.svc.DeleteTransaction(t.Context(), first.ID))
		f.wantRow(t, first.ID)
		// 5 @ 10 and 10 @ 20: 15 @ 16.66666667.
		f.wantPosition(t, "15", "16.66666667")
	})

	t.Run("a buy after a part sell leaves the exact average", func(t *testing.T) {
		f := newAvgFixture(t, "DSAC")
		f.buy(t, avgDay(time.January, 2), "10", "10.00")
		f.sell(t, avgDay(time.February, 1), "5")
		later := f.buy(t, avgDay(time.March, 1), "10", "20.00")

		if err := f.env.svc.DeleteTransaction(t.Context(), later.ID); err != nil {
			t.Fatalf("DeleteTransaction() error = %v", err)
		}
		// In steps from the stored 15 @ 16.66666667 this was 5 @ 10.00000001.
		f.wantPosition(t, "5", "10")
	})

	t.Run("a reinvest a later sell needs is refused", func(t *testing.T) {
		f := newAvgFixture(t, "DSAD")
		f.buy(t, avgDay(time.January, 2), "10", "10.00")
		drip := f.reinvest(t, avgDay(time.February, 1), "2", "12.00")
		f.sell(t, avgDay(time.March, 1), "11")

		wantShortOfShares(t, f.env.svc.DeleteTransaction(t.Context(), drip.ID))
		f.wantRow(t, drip.ID)
		// 10 @ 10 and 2 @ 12: 12 @ 10.33333333, less 11.
		f.wantPosition(t, "1", "10.33333333")
	})
}

func TestUpdateShareAddition_AverageCost(t *testing.T) {
	t.Parallel()
	t.Run("a same-day buy before a full sell keeps its place", func(t *testing.T) {
		f := newAvgFixture(t, "USAA")
		date := avgDay(time.January, 2)
		bought := f.buy(t, date, "10", "10.00")
		sold := f.sell(t, date, "10")
		price := types.MustNewMoney("11.00")

		if _, err := f.env.editSvc.UpdateBuy(t.Context(), bought.ID, f.acct.ID, f.sec.ID, date, types.MustNewQuantity("10"), nil, &price, types.ZeroMoney, ""); err != nil {
			t.Fatalf("UpdateBuy() error = %v (the edited buy moved after the same-day sell)", err)
		}
		f.wantPosition(t, "0", "0")
		if err := f.env.svc.DeleteTransaction(t.Context(), sold.ID); err != nil {
			t.Fatalf("DeleteTransaction(sell) error = %v", err)
		}
		f.wantPosition(t, "10", "11")
	})

	t.Run("a buy edited below what a later sell needs is refused", func(t *testing.T) {
		f := newAvgFixture(t, "USAB")
		bought := f.buy(t, avgDay(time.January, 2), "10", "10.00")
		f.sell(t, avgDay(time.March, 1), "8")
		price := types.MustNewMoney("10.00")

		_, err := f.env.editSvc.UpdateBuy(t.Context(), bought.ID, f.acct.ID, f.sec.ID, avgDay(time.January, 2), types.MustNewQuantity("5"), nil, &price, types.ZeroMoney, "")
		wantShortOfShares(t, err)
		f.wantRow(t, bought.ID)
		f.wantPosition(t, "2", "10")
	})

	t.Run("a back-dated price edit reprices the later sell's basis", func(t *testing.T) {
		f := newAvgFixture(t, "USAC")
		first := f.buy(t, avgDay(time.January, 2), "10", "10.00")
		f.buy(t, avgDay(time.February, 1), "10", "20.00")
		f.sell(t, avgDay(time.March, 1), "10")
		price := types.MustNewMoney("30.00")

		if _, err := f.env.editSvc.UpdateBuy(t.Context(), first.ID, f.acct.ID, f.sec.ID, avgDay(time.January, 2), types.MustNewQuantity("10"), nil, &price, types.ZeroMoney, ""); err != nil {
			t.Fatalf("UpdateBuy() error = %v", err)
		}
		// 10 @ 30 and 10 @ 20 is 20 @ 25; the sell keeps that average. In
		// steps the stored 10 @ 15 lost the first buy's 100 and came out
		// empty, then took the edited buy alone: 10 @ 30.
		f.wantPosition(t, "10", "25")
	})

	t.Run("a buy moved to another security replays both", func(t *testing.T) {
		f := newAvgFixture(t, "USAD")
		other := createSec(t, f.env.secRepo, "USAE")
		f.buy(t, avgDay(time.January, 2), "10", "10.00")
		second := f.buy(t, avgDay(time.February, 1), "5", "20.00")
		price := types.MustNewMoney("20.00")

		if _, err := f.env.editSvc.UpdateBuy(t.Context(), second.ID, f.acct.ID, other.ID, avgDay(time.February, 1), types.MustNewQuantity("5"), nil, &price, types.ZeroMoney, ""); err != nil {
			t.Fatalf("UpdateBuy() error = %v", err)
		}
		f.wantPosition(t, "10", "10")
		pos, err := f.env.positionRepo.GetByAccountAndSecurity(t.Context(), f.acct.ID, other.ID)
		if err != nil {
			t.Fatalf("GetByAccountAndSecurity(other) error = %v", err)
		}
		if pos.Shares.String() != "5" || pos.AverageCostPerShare.String() != "20" {
			t.Errorf("other position = %s @ %s, want 5 @ 20", pos.Shares, pos.AverageCostPerShare)
		}
	})

	t.Run("moving a buy a later sell needs to another security is refused", func(t *testing.T) {
		f := newAvgFixture(t, "USAF")
		other := createSec(t, f.env.secRepo, "USAG")
		f.buy(t, avgDay(time.January, 2), "10", "10.00")
		second := f.buy(t, avgDay(time.February, 1), "5", "20.00")
		f.sell(t, avgDay(time.March, 1), "12")
		price := types.MustNewMoney("20.00")

		_, err := f.env.editSvc.UpdateBuy(t.Context(), second.ID, f.acct.ID, other.ID, avgDay(time.February, 1), types.MustNewQuantity("5"), nil, &price, types.ZeroMoney, "")
		wantShortOfShares(t, err)
		f.wantRow(t, second.ID)
		f.wantPosition(t, "3", "13.33333333")
	})
}

func TestShareRemoval_AverageCost_BackDated(t *testing.T) {
	t.Parallel()
	t.Run("a sell dated before the shares were bought is refused", func(t *testing.T) {
		f := newAvgFixture(t, "BSRA")
		f.buy(t, avgDay(time.March, 1), "10", "10.00")

		_, err := f.trySell(avgDay(time.January, 15), "5")
		if _, ok := errors.AsType[*InsufficientSharesError](err); !ok {
			t.Fatalf("Sell() error = %v, want an InsufficientSharesError on the sell date", err)
		}
		// The ledger still replays, so the next trade's heal succeeds.
		f.buy(t, avgDay(time.April, 1), "1", "10.00")
		f.wantPosition(t, "11", "10")
	})

	t.Run("a back-dated sell that leaves a later sell short is refused", func(t *testing.T) {
		f := newAvgFixture(t, "BSRB")
		f.buy(t, avgDay(time.January, 2), "10", "10.00")
		f.sell(t, avgDay(time.March, 1), "8")

		_, err := f.trySell(avgDay(time.February, 1), "5")
		wantShortOfShares(t, err)
		f.wantPosition(t, "2", "10")
	})

	t.Run("a back-dated sell leaves the later buy's average right", func(t *testing.T) {
		f := newAvgFixture(t, "BSRC")
		f.buy(t, avgDay(time.January, 2), "10", "10.00")
		f.buy(t, avgDay(time.March, 1), "10", "30.00")

		f.sell(t, avgDay(time.February, 1), "5")
		// 10 @ 10 less 5 is 5 @ 10; with 10 @ 30 that is 15 @ 23.33333333. In
		// steps the sell left today's 20 @ 20 at 15 @ 20.
		f.wantPosition(t, "15", "23.33333333")
	})

	t.Run("a back-dated buy leaves the later sell's average right", func(t *testing.T) {
		f := newAvgFixture(t, "BSRD")
		f.buy(t, avgDay(time.January, 2), "10", "10.00")
		f.sell(t, avgDay(time.March, 1), "5")

		f.buy(t, avgDay(time.February, 1), "10", "20.00")
		// 10 @ 10 and 10 @ 20 is 20 @ 15, less 5. In steps the buy joined
		// the 5 @ 10 that the sell left: 15 @ 16.66666667.
		f.wantPosition(t, "15", "15")
	})
}

// TestReverse_AverageCost_TargetOfAMerger covers the target of a merger in
// another account. Its position used to be changed in steps, so a reversal
// that the stored position could not support was refused. It is now replayed
// from the ledger (HIGH-51): a sell that emptied the position gives its
// shares back at their cost, and a delete that leaves a later sell short is
// refused by the replay.
func TestReverse_AverageCost_TargetOfAMerger(t *testing.T) {
	t.Parallel()
	// setup gives NEW a merger history: another account's OLD shares became
	// NEW shares on 2024-06-01.
	setup := func(t *testing.T) avgFixture {
		t.Helper()
		env := createFullTestService(t)
		holder := createInvAccount(t, env.accountRepo, "Merger Holder")
		old := createSec(t, env.secRepo, "OLD")
		f := avgFixture{
			env:  env,
			acct: createInvAccount(t, env.accountRepo, "Average Brokerage"),
			sec:  createSec(t, env.secRepo, "NEW"),
		}
		buy(t, env, holder.ID, old.ID, avgDay(time.January, 2), "10", "1000")
		if _, err := newCASvc(env).Merger(t.Context(), old.ID, f.sec.ID, avgDay(time.June, 1), MergerParams{ExchangeRatio: paramDec("1")}); err != nil {
			t.Fatalf("Merger() error = %v", err)
		}
		return f
	}
	wantShort := func(t *testing.T, err error) {
		t.Helper()
		if _, ok := errors.AsType[*LedgerShortOfSharesError](err); !ok {
			t.Fatalf("error = %v (%T), want a LedgerShortOfSharesError", err, err)
		}
	}
	storedPosition := func(t *testing.T, f avgFixture, shares, avg string) {
		t.Helper()
		pos, err := f.env.positionRepo.GetByAccountAndSecurity(t.Context(), f.acct.ID, f.sec.ID)
		if err != nil {
			t.Fatalf("GetByAccountAndSecurity() error = %v", err)
		}
		if pos.Shares.String() != shares || pos.AverageCostPerShare.String() != avg {
			t.Errorf("position = %s @ %s, want %s @ %s", pos.Shares, pos.AverageCostPerShare, shares, avg)
		}
	}

	t.Run("deleting a sell that emptied the position gives back its shares", func(t *testing.T) {
		f := setup(t)
		f.buy(t, avgDay(time.August, 1), "10", "10.00")
		sold := f.sell(t, avgDay(time.September, 3), "10")

		if err := f.env.svc.DeleteTransaction(t.Context(), sold.ID); err != nil {
			t.Fatalf("DeleteTransaction() error = %v", err)
		}
		storedPosition(t, f, "10", "10")
	})

	t.Run("deleting a buy that a later sell used is refused", func(t *testing.T) {
		f := setup(t)
		f.buy(t, avgDay(time.August, 1), "10", "10.00")
		second := f.buy(t, avgDay(time.August, 15), "10", "20.00")
		f.sell(t, avgDay(time.September, 3), "15")

		wantShort(t, f.env.svc.DeleteTransaction(t.Context(), second.ID))
		f.wantRow(t, second.ID)
		storedPosition(t, f, "5", "15")
	})

	t.Run("deleting the last buy still works", func(t *testing.T) {
		f := setup(t)
		f.buy(t, avgDay(time.August, 1), "10", "10.00")
		second := f.buy(t, avgDay(time.August, 15), "10", "20.00")

		if err := f.env.svc.DeleteTransaction(t.Context(), second.ID); err != nil {
			t.Fatalf("DeleteTransaction() error = %v", err)
		}
		storedPosition(t, f, "10", "10")
	})

	t.Run("deleting a part sell restores its shares", func(t *testing.T) {
		f := setup(t)
		f.buy(t, avgDay(time.August, 1), "10", "10.00")
		sold := f.sell(t, avgDay(time.September, 3), "4")

		if err := f.env.svc.DeleteTransaction(t.Context(), sold.ID); err != nil {
			t.Fatalf("DeleteTransaction() error = %v", err)
		}
		storedPosition(t, f, "10", "10")
	})
}
