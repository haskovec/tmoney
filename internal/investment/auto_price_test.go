package investment

import (
	"errors"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/types"
)

// tinyPrice is above $0 but rounds to $0 at the places that tmoney keeps for
// a per-share amount (types.PerSharePlaces).
var tinyPrice = types.MustNewMoney("0.000000001")

// assertNoPrice fails unless security_prices has no row for (sec, date).
func assertNoPrice(t *testing.T, env *testServiceEnv, securityID types.ID, date types.Date) {
	t.Helper()
	_, err := env.priceRepo.GetBySecurityAndDate(t.Context(), securityID, date)
	if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
		t.Errorf("price on %s: error = %v, want none", date, err)
	}
}

// TestTrade_PriceBelowStoredPrecision pins the trade half of CRIT-16.
// security_prices keeps types.PerSharePlaces and has CHECK (price > 0), so
// the auto price for a trade at $0.000000001 per share failed. That aborted
// the trade's transaction, and the trade returned with no error but was not
// saved.
func TestTrade_PriceBelowStoredPrecision(t *testing.T) {
	t.Parallel()
	for _, trackLots := range []bool{false, true} {
		name := "average cost"
		if trackLots {
			name = "lots"
		}
		t.Run(name, func(t *testing.T) {
			env := createFullTestService(t)
			acct := createInvAccount(t, env.accountRepo, "Brokerage")
			if trackLots {
				acct = createLotTrackingAccount(t, env.accountRepo, "Brokerage Lots")
			}
			sec := createSec(t, env.secRepo, "PNNY")
			buyDate := types.NewDate(2024, time.March, 4)
			sellDate := types.NewDate(2024, time.March, 5)

			// A buy or reinvest at that price would keep a $0 cost basis:
			// refused, and nothing is written.
			_, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, buyDate, types.MustNewQuantity("10000"), nil, &tinyPrice, types.ZeroMoney, "")
			if _, ok := errors.AsType[*UnstorableCostBasisError](err); !ok {
				t.Fatalf("Buy() error = %v, want UnstorableCostBasisError", err)
			}
			_, err = env.svc.ReinvestDividend(t.Context(), acct.ID, sec.ID, buyDate, types.MustNewQuantity("10000"), nil, &tinyPrice, "")
			if _, ok := errors.AsType[*UnstorableCostBasisError](err); !ok {
				t.Fatalf("ReinvestDividend() error = %v, want UnstorableCostBasisError", err)
			}
			if txns, err := env.invRepo.ListBySecurity(t.Context(), sec.ID); err != nil || len(txns) != 0 {
				t.Fatalf("ListBySecurity() = %d rows, %v; want none", len(txns), err)
			}

			// A sell at that price is saved: its proceeds are in its total,
			// and its cost comes from the lots or the position.
			cent := types.MustNewMoney("0.01")
			buy, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, buyDate, types.MustNewQuantity("10000"), nil, &cent, types.ZeroMoney, "")
			if err != nil {
				t.Fatalf("Buy() error = %v", err)
			}
			var alloc []SellLotAllocation
			if trackLots {
				lot, err := env.lotRepo.GetBySourceTransaction(t.Context(), buy.ID)
				if err != nil {
					t.Fatalf("GetBySourceTransaction() error = %v, want the buy's lot", err)
				}
				alloc = []SellLotAllocation{{LotID: lot.ID, Shares: types.MustNewQuantity("4000")}}
			}
			sell, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, sellDate, types.MustNewQuantity("4000"), nil, &tinyPrice, types.ZeroMoney, "", alloc)
			if err != nil {
				t.Fatalf("Sell() error = %v", err)
			}
			if _, err := env.invRepo.GetByID(t.Context(), sell.ID); err != nil {
				t.Errorf("GetByID(sell) error = %v, want the saved sell", err)
			}
			// A lot account keeps its holding in lots; the other keeps a position.
			if trackLots {
				lots, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)
				if err != nil {
					t.Fatalf("ListByAccountAndSecurity() error = %v", err)
				}
				if len(lots) != 1 || !lots[0].Shares.Equal(types.MustNewQuantity("6000")) {
					t.Errorf("open lots = %v, want one lot with 6000 shares", lots)
				}
			} else {
				pos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), acct.ID, sec.ID)
				if err != nil {
					t.Fatalf("GetByAccountAndSecurity() error = %v", err)
				}
				if want := types.MustNewQuantity("6000"); !pos.Shares.Equal(want) {
					t.Errorf("position shares = %s, want %s", pos.Shares, want)
				}
			}
			assertNoPrice(t, env, sec.ID, sellDate)
		})
	}
}

// TestBuy_ZeroPriceIsSaved: a buy at exactly $0 (shares received at no cost)
// is a deliberate zero cost. Its auto price would fail CHECK (price > 0), so
// it is skipped, and the buy is saved.
func TestBuy_ZeroPriceIsSaved(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	acct := createLotTrackingAccount(t, env.accountRepo, "Brokerage Lots")
	sec := createSec(t, env.secRepo, "GIFT")
	date := types.NewDate(2024, time.March, 4)
	zero := types.ZeroMoney

	buy, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, types.MustNewQuantity("5"), nil, &zero, types.ZeroMoney, "")
	if err != nil {
		t.Fatalf("Buy() error = %v", err)
	}
	lot, err := env.lotRepo.GetBySourceTransaction(t.Context(), buy.ID)
	if err != nil {
		t.Fatalf("GetBySourceTransaction() error = %v, want the buy's lot", err)
	}
	if !lot.Shares.Equal(types.MustNewQuantity("5")) || !lot.CostPerShare.IsZero() {
		t.Errorf("lot = %s shares at %s, want 5 shares at 0", lot.Shares, lot.CostPerShare)
	}
	assertNoPrice(t, env, sec.ID, date)
}

// TestDeleteBuy_SurvivingPriceBelowStoredPrecision: a delete re-points the
// auto price to a surviving same-day trade. A survivor at a price that rounds
// to $0 cannot be stored, so the price is removed and the delete succeeds.
func TestDeleteBuy_SurvivingPriceBelowStoredPrecision(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	acct := createInvAccount(t, env.accountRepo, "Brokerage")
	sec := createSec(t, env.secRepo, "PNNY")
	firstDay := types.NewDate(2024, time.March, 1)
	date := types.NewDate(2024, time.March, 4)
	normal := types.MustNewMoney("2.50")

	if _, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, firstDay, types.MustNewQuantity("10"), nil, &normal, types.ZeroMoney, ""); err != nil {
		t.Fatalf("Buy(first day) error = %v", err)
	}
	seeded, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, types.MustNewQuantity("5"), nil, &normal, types.ZeroMoney, "")
	if err != nil {
		t.Fatalf("Buy(seeds the price) error = %v", err)
	}
	if _, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, date, types.MustNewQuantity("4"), nil, &tinyPrice, types.ZeroMoney, "", nil); err != nil {
		t.Fatalf("Sell(tiny) error = %v", err)
	}

	if err := env.svc.DeleteTransaction(t.Context(), seeded.ID); err != nil {
		t.Fatalf("DeleteTransaction() error = %v", err)
	}
	if _, err := env.invRepo.GetByID(t.Context(), seeded.ID); err == nil {
		t.Errorf("GetByID(deleted buy) found it, want it gone")
	}
	assertNoPrice(t, env, sec.ID, date)
}
