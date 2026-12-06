package investment

import (
	"errors"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/types"
)

// TestTrade_PriceBelowStoredPrecisionIsSaved pins the auto-price half of
// CRIT-16. security_prices keeps 4 places and has CHECK (price > 0), so the
// auto price for a trade at $0.00001 per share fails. The failure aborted the
// trade's transaction, and the trade returned with no error but was never
// saved. The auto price is now skipped and the trade is saved.
func TestTrade_PriceBelowStoredPrecisionIsSaved(t *testing.T) {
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
			tiny := types.MustNewMoney("0.00001")

			buy, err := env.svc.Buy(acct.ID, sec.ID, buyDate, types.MustNewQuantity("10000"), nil, &tiny, types.ZeroMoney, "")
			if err != nil {
				t.Fatalf("Buy() error = %v", err)
			}
			var alloc []SellLotAllocation
			if trackLots {
				lot, err := env.lotRepo.GetBySourceTransaction(buy.ID)
				if err != nil {
					t.Fatalf("GetBySourceTransaction() error = %v, want the buy's lot", err)
				}
				alloc = []SellLotAllocation{{LotID: lot.ID, Shares: types.MustNewQuantity("4000")}}
			}
			sell, err := env.svc.Sell(acct.ID, sec.ID, sellDate, types.MustNewQuantity("4000"), nil, &tiny, types.ZeroMoney, "", alloc)
			if err != nil {
				t.Fatalf("Sell() error = %v", err)
			}

			for _, txn := range []*Transaction{buy, sell} {
				if _, err := env.invRepo.GetByID(txn.ID); err != nil {
					t.Errorf("GetByID(%s %s) error = %v, want the saved trade", txn.Type, txn.Date, err)
				}
			}
			// A lot account keeps its holding in lots; the other keeps a position.
			if trackLots {
				lots, err := env.lotRepo.ListByAccountAndSecurity(acct.ID, sec.ID, false)
				if err != nil {
					t.Fatalf("ListByAccountAndSecurity() error = %v", err)
				}
				if len(lots) != 1 || !lots[0].Shares.Equal(types.MustNewQuantity("6000")) {
					t.Errorf("open lots = %v, want one lot with 6000 shares", lots)
				}
			} else {
				pos, err := env.positionRepo.GetByAccountAndSecurity(acct.ID, sec.ID)
				if err != nil {
					t.Fatalf("GetByAccountAndSecurity() error = %v", err)
				}
				if want := types.MustNewQuantity("6000"); !pos.Shares.Equal(want) {
					t.Errorf("position shares = %s, want %s", pos.Shares, want)
				}
			}
			for _, date := range []types.Date{buyDate, sellDate} {
				_, err := env.priceRepo.GetBySecurityAndDate(sec.ID, date)
				if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
					t.Errorf("price on %s: error = %v, want none (it rounds to $0)", date, err)
				}
			}
		})
	}
}

// TestDeleteBuy_SurvivingPriceBelowStoredPrecision: a delete re-points the
// auto price to a surviving same-day trade. A survivor at a price that rounds
// to $0 cannot be stored, so the price is removed and the delete succeeds.
func TestDeleteBuy_SurvivingPriceBelowStoredPrecision(t *testing.T) {
	env := createFullTestService(t)
	acct := createInvAccount(t, env.accountRepo, "Brokerage")
	sec := createSec(t, env.secRepo, "PNNY")
	date := types.NewDate(2024, time.March, 4)
	normal := types.MustNewMoney("2.50")
	tiny := types.MustNewMoney("0.00001")

	seeded, err := env.svc.Buy(acct.ID, sec.ID, date, types.MustNewQuantity("10"), nil, &normal, types.ZeroMoney, "")
	if err != nil {
		t.Fatalf("Buy(normal) error = %v", err)
	}
	if _, err := env.svc.Buy(acct.ID, sec.ID, date, types.MustNewQuantity("10000"), nil, &tiny, types.ZeroMoney, ""); err != nil {
		t.Fatalf("Buy(tiny) error = %v", err)
	}

	if err := env.svc.DeleteTransaction(seeded.ID); err != nil {
		t.Fatalf("DeleteTransaction() error = %v", err)
	}
	if _, err := env.invRepo.GetByID(seeded.ID); err == nil {
		t.Errorf("GetByID(deleted buy) found it, want it gone")
	}
	_, err = env.priceRepo.GetBySecurityAndDate(sec.ID, date)
	if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
		t.Errorf("price on %s: error = %v, want none (the survivor rounds to $0)", date, err)
	}
}
