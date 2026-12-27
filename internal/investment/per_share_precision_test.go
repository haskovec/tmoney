package investment

import (
	"fmt"
	"math/rand"
	"testing"
	"testing/quick"
	"time"

	"github.com/alpacahq/alpacadecimal"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// MED-20: a cost or price per share is kept at 8 decimal places, the scale of
// the share columns. At 4 places, a buy of 1,000,000 shares for $150 ($0.00015
// a share) stored $0.0002 a share, and the lot held a basis of $200.

var (
	subCentShares = types.MustNewQuantity("1000000")
	subCentTotal  = types.MustNewMoney("150")
	subCentPrice  = types.MustNewMoney("0.00015")
)

// subCentDates are the dates of the rows in these tests.
var (
	subCentBuyDate   = types.NewDate(2024, time.March, 4)
	subCentLaterDate = types.NewDate(2024, time.April, 1)
	subCentLastDate  = types.NewDate(2024, time.May, 1)
)

// accountKinds runs fn once for an account that tracks lots and once for an
// account that keeps an average cost.
func accountKinds(t *testing.T, fn func(t *testing.T, env *testServiceEnv, newAcct func(name string) *account.Account)) {
	t.Helper()
	for _, trackLots := range []bool{true, false} {
		name := "average cost"
		if trackLots {
			name = "lots"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := createFullTestService(t)
			newAcct := func(n string) *account.Account {
				if trackLots {
					return createLotTrackingAccount(t, env.accountRepo, n)
				}
				return createInvAccount(t, env.accountRepo, n)
			}
			fn(t, env, newAcct)
		})
	}
}

// buySubCent buys 1,000,000 shares of sec for $150 in acct.
func buySubCent(t *testing.T, env *testServiceEnv, acct *account.Account, sec *security.Security) *Transaction {
	t.Helper()
	total := subCentTotal
	buy, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, subCentBuyDate, subCentShares, &total, nil, types.ZeroMoney, "")
	if err != nil {
		t.Fatalf("Buy() error = %v", err)
	}
	return buy
}

// holdingOf returns the holding of sec in acct on asOf, or fails.
func holdingOf(t *testing.T, env *testServiceEnv, acctID, secID types.ID, asOf types.Date) Holding {
	t.Helper()
	holdings, err := env.valSvc.GetHoldings(t.Context(), acctID, asOf, ValuationOptions{})
	if err != nil {
		t.Fatalf("GetHoldings() error = %v", err)
	}
	for _, h := range holdings {
		if h.SecurityID == secID {
			return h
		}
	}
	t.Fatalf("no holding of security %s in account %s on %s", secID, acctID, asOf)
	return Holding{}
}

// wantMoney fails unless got is want, exactly.
func wantMoney(t *testing.T, what string, got types.Money, want string) {
	t.Helper()
	if !got.Equal(types.MustNewMoney(want)) {
		t.Errorf("%s = %s, want %s", what, got, want)
	}
}

// wantCents fails unless got rounds to want at 2 places.
func wantCents(t *testing.T, what string, got types.Money, want string) {
	t.Helper()
	if !got.Decimal().Round(2).Equal(types.MustNewMoney(want).Decimal()) {
		t.Errorf("%s = %s, want %s to the cent", what, got, want)
	}
}

// openLot returns the one open lot of sec in acct.
func openLot(t *testing.T, env *testServiceEnv, acctID, secID types.ID) *Lot {
	t.Helper()
	lots, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), acctID, secID, false)
	if err != nil {
		t.Fatalf("ListByAccountAndSecurity() error = %v", err)
	}
	if len(lots) != 1 {
		t.Fatalf("open lots = %d, want 1", len(lots))
	}
	return lots[0]
}

// storedTotal reads the total_amount that the row has in the database.
func storedTotal(t *testing.T, env *testServiceEnv, id types.ID) types.Money {
	t.Helper()
	row, err := env.invRepo.GetByID(t.Context(), id)
	if err != nil {
		t.Fatalf("GetByID() error = %v", err)
	}
	return row.TotalAmount
}

// lotAllocation names the open lot of sec in acct for shares, or nil for an
// account that keeps an average cost.
func lotAllocation(t *testing.T, env *testServiceEnv, acct *account.Account, secID types.ID, shares string) []SellLotAllocation {
	t.Helper()
	if !acct.TrackLots {
		return nil
	}
	return []SellLotAllocation{{LotID: openLot(t, env, acct.ID, secID).ID, Shares: types.MustNewQuantity(shares)}}
}

// TestSubCentBuy_KeepsItsCostBasis: the buy stores its price, its lot or
// position stores its cost per share, and the price history stores the price,
// each at $0.00015. The basis is $150.
func TestSubCentBuy_KeepsItsCostBasis(t *testing.T) {
	t.Parallel()
	accountKinds(t, func(t *testing.T, env *testServiceEnv, newAcct func(string) *account.Account) {
		acct := newAcct("Birch Brokerage")
		sec := createSec(t, env.secRepo, "PNNY")
		buy := buySubCent(t, env, acct, sec)

		stored, err := env.invRepo.GetByID(t.Context(), buy.ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		wantMoney(t, "price_per_share", stored.PricePerShare.Money, subCentPrice.String())
		if acct.TrackLots {
			wantMoney(t, "lot cost_per_share", openLot(t, env, acct.ID, sec.ID).CostPerShare, subCentPrice.String())
		} else {
			pos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), acct.ID, sec.ID)
			if err != nil {
				t.Fatalf("GetByAccountAndSecurity() error = %v", err)
			}
			wantMoney(t, "average_cost_per_share", pos.AverageCostPerShare, subCentPrice.String())
		}
		p, err := env.priceRepo.GetBySecurityAndDate(t.Context(), sec.ID, subCentBuyDate)
		if err != nil {
			t.Fatalf("GetBySecurityAndDate() error = %v", err)
		}
		wantMoney(t, "security price", p.Price, subCentPrice.String())
		wantMoney(t, "cost basis", holdingOf(t, env, acct.ID, sec.ID, subCentBuyDate).CostBasis, "150")
	})
}

// TestSubCentSell_KeepsItsCostBasis: a sell of 400,000 of the shares for
// $120 takes $60 of basis, so it gains $60, and $90 of basis stays.
func TestSubCentSell_KeepsItsCostBasis(t *testing.T) {
	t.Parallel()
	accountKinds(t, func(t *testing.T, env *testServiceEnv, newAcct func(string) *account.Account) {
		acct := newAcct("Birch Brokerage")
		sec := createSec(t, env.secRepo, "PNNY")
		buySubCent(t, env, acct, sec)

		proceeds := types.MustNewMoney("120")
		alloc := lotAllocation(t, env, acct, sec.ID, "400000")
		if _, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, subCentLaterDate, types.MustNewQuantity("400000"), &proceeds, nil, types.ZeroMoney, "", alloc); err != nil {
			t.Fatalf("Sell() error = %v", err)
		}
		h := holdingOf(t, env, acct.ID, sec.ID, subCentLaterDate)
		wantCents(t, "cost basis", h.CostBasis, "90")
		wantCents(t, "realized gain", h.RealizedGain, "60")
	})
}

// TestSubCentSplit_KeepsItsCostBasis: a 2-for-1 split gives 2,000,000 shares
// at $0.000075, and the basis stays $150.
func TestSubCentSplit_KeepsItsCostBasis(t *testing.T) {
	t.Parallel()
	accountKinds(t, func(t *testing.T, env *testServiceEnv, newAcct func(string) *account.Account) {
		acct := newAcct("Birch Brokerage")
		sec := createSec(t, env.secRepo, "PNNY")
		buySubCent(t, env, acct, sec)

		if _, err := newCASvc(env).Split(t.Context(), sec.ID, subCentLaterDate, SplitParams{Numerator: 2, Denominator: 1}); err != nil {
			t.Fatalf("Split() error = %v", err)
		}
		h := holdingOf(t, env, acct.ID, sec.ID, subCentLastDate)
		if want := types.MustNewQuantity("2000000"); !h.Shares.Equal(want) {
			t.Errorf("shares = %s, want %s", h.Shares, want)
		}
		wantCents(t, "cost basis", h.CostBasis, "150")
		if acct.TrackLots {
			wantMoney(t, "lot cost_per_share", openLot(t, env, acct.ID, sec.ID).CostPerShare, "0.000075")
		}
		p, err := env.priceRepo.GetBySecurityAndDate(t.Context(), sec.ID, subCentBuyDate)
		if err != nil {
			t.Fatalf("GetBySecurityAndDate() error = %v", err)
		}
		wantMoney(t, "split-adjusted price", p.Price, "0.000075")
	})
}

// TestSubCentSpinOff_KeepsItsCostBasis: the parent keeps 80% of the basis
// ($120) and the new security gets 20% ($30).
func TestSubCentSpinOff_KeepsItsCostBasis(t *testing.T) {
	t.Parallel()
	accountKinds(t, func(t *testing.T, env *testServiceEnv, newAcct func(string) *account.Account) {
		acct := newAcct("Birch Brokerage")
		sec := createSec(t, env.secRepo, "PNNY")
		spin := createSec(t, env.secRepo, "SPUN")
		buySubCent(t, env, acct, sec)

		params := SpinOffParams{ShareRatio: 0.5, ParentAllocationPct: 80}
		if _, err := newCASvc(env).SpinOff(t.Context(), sec.ID, spin.ID, subCentLaterDate, params, types.MustNewMoney("0.00006")); err != nil {
			t.Fatalf("SpinOff() error = %v", err)
		}
		wantCents(t, "parent cost basis", holdingOf(t, env, acct.ID, sec.ID, subCentLastDate).CostBasis, "120")
		wantCents(t, "spin-off cost basis", holdingOf(t, env, acct.ID, spin.ID, subCentLastDate).CostBasis, "30")
		p, err := env.priceRepo.GetBySecurityAndDate(t.Context(), spin.ID, subCentLaterDate)
		if err != nil {
			t.Fatalf("GetBySecurityAndDate() error = %v", err)
		}
		wantMoney(t, "spin-off price", p.Price, "0.00006")
	})
}

// TestSubCentMerger_KeepsItsCostBasis: 2 target shares for each share give
// 2,000,000 shares at $0.000075, and the basis stays $150.
func TestSubCentMerger_KeepsItsCostBasis(t *testing.T) {
	t.Parallel()
	accountKinds(t, func(t *testing.T, env *testServiceEnv, newAcct func(string) *account.Account) {
		acct := newAcct("Birch Brokerage")
		sec := createSec(t, env.secRepo, "PNNY")
		target := createSec(t, env.secRepo, "BUYR")
		buySubCent(t, env, acct, sec)

		if _, err := newCASvc(env).Merger(t.Context(), sec.ID, target.ID, subCentLaterDate, MergerParams{ExchangeRatio: paramDec("2")}); err != nil {
			t.Fatalf("Merger() error = %v", err)
		}
		h := holdingOf(t, env, acct.ID, target.ID, subCentLastDate)
		wantCents(t, "target cost basis", h.CostBasis, "150")
		if acct.TrackLots {
			wantMoney(t, "target lot cost_per_share", openLot(t, env, acct.ID, target.ID).CostPerShare, "0.000075")
		}
	})
}

// TestSubCentTransfer_KeepsItsCostBasis: a transfer of all the shares to a
// second account of the same kind carries the $150 basis.
func TestSubCentTransfer_KeepsItsCostBasis(t *testing.T) {
	t.Parallel()
	accountKinds(t, func(t *testing.T, env *testServiceEnv, newAcct func(string) *account.Account) {
		src := newAcct("Birch Brokerage")
		dst := newAcct("Alder Brokerage")
		sec := createSec(t, env.secRepo, "PNNY")
		buySubCent(t, env, src, sec)

		alloc := lotAllocation(t, env, src, sec.ID, "1000000")
		res, err := env.svc.TransferShares(t.Context(), src.ID, dst.ID, sec.ID, subCentLaterDate, subCentShares, "", alloc)
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}
		wantMoney(t, "receiving leg total", storedTotal(t, env, res.DestinationTransaction.ID), "150")
		wantCents(t, "received cost basis", holdingOf(t, env, dst.ID, sec.ID, subCentLastDate).CostBasis, "150")
	})
}

// TestBuy_StoredBasisIsThePricePaid_Property: for any share count and total
// of a buy, the basis that the stored cost per share gives differs from the
// total paid by at most half a unit in the 8th place for each share. At 4
// places the difference could be half a unit in the 4th place for each share
// ($50 for 1,000,000 shares).
func TestBuy_StoredBasisIsThePricePaid_Property(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	lots := createLotTrackingAccount(t, env.accountRepo, "Birch Brokerage")
	avg := createInvAccount(t, env.accountRepo, "Alder Brokerage")
	halfUnit := alpacadecimal.New(5, -9)
	n := 0

	check := func(sharesUnits uint64, cents uint32) bool {
		// shares from 0.01 to 10,000,000.00000000; totals from $0.01 to
		// $42,949,672.95.
		shares := types.NewQuantityFromDecimal(alpacadecimal.New(int64(sharesUnits%1_000_000_000_000_000+1_000_000), -8))
		total := types.NewMoneyFromDecimal(alpacadecimal.New(int64(cents)+1, -2))
		if total.Decimal().Div(shares.Decimal()).Round(8).Sign() <= 0 {
			return true // refused as UnstorableCostBasisError; not this property
		}
		n++
		sec := createSec(t, env.secRepo, fmt.Sprintf("P%04d", n))
		for _, acct := range []*account.Account{lots, avg} {
			buy, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, subCentBuyDate, shares, &total, nil, types.ZeroMoney, "")
			if err != nil {
				t.Errorf("Buy(%s shares for %s) error = %v", shares, total, err)
				return false
			}
			var heldShares types.Quantity
			var cost types.Money
			if acct.TrackLots {
				lot, err := env.lotRepo.GetBySourceTransaction(t.Context(), buy.ID)
				if err != nil {
					t.Errorf("GetBySourceTransaction() error = %v", err)
					return false
				}
				heldShares, cost = lot.Shares, lot.CostPerShare
			} else {
				pos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), acct.ID, sec.ID)
				if err != nil {
					t.Errorf("GetByAccountAndSecurity() error = %v", err)
					return false
				}
				heldShares, cost = pos.Shares, pos.AverageCostPerShare
			}
			diff := cost.Decimal().Mul(heldShares.Decimal()).Sub(total.Decimal()).Abs()
			if limit := heldShares.Decimal().Mul(halfUnit); diff.GreaterThan(limit) {
				t.Errorf("%s shares for %s (track lots %v): cost %s gives a basis %s off, more than %s",
					shares, total, acct.TrackLots, cost, diff, limit)
				return false
			}
		}
		return true
	}
	cfg := &quick.Config{MaxCount: 40, Rand: rand.New(rand.NewSource(2046))}
	if err := quick.Check(check, cfg); err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("no buy was checked")
	}
}

// TestSentBasis_LegFromBeforeMigration046Moves: a share transfer written
// before migration 046 carries the average at 4 places. A back-dated buy
// that moves the average at the transfer still moves that transfer's basis
// (HIGH-46), to the basis at 8 places.
func TestSentBasis_LegFromBeforeMigration046Moves(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	src := createInvAccount(t, env.accountRepo, "Birch Brokerage")
	dst := createInvAccount(t, env.accountRepo, "Alder Brokerage")
	sec := createSec(t, env.secRepo, "THRD")
	first := types.MustNewMoney("100")
	if _, err := env.svc.Buy(t.Context(), src.ID, sec.ID, types.NewDate(2024, time.March, 1), types.MustNewQuantity("3"), &first, nil, types.ZeroMoney, ""); err != nil {
		t.Fatalf("Buy() error = %v", err)
	}
	res, err := env.svc.TransferShares(t.Context(), src.ID, dst.ID, sec.ID, types.NewDate(2024, time.March, 3), types.MustNewQuantity("3"), "", nil)
	if err != nil {
		t.Fatalf("TransferShares() error = %v", err)
	}
	// The average is $33.33333333 at 8 places: the legs carry $100.0000.
	wantMoney(t, "receiving leg total", storedTotal(t, env, res.DestinationTransaction.ID), "100")
	// Before migration 046 the average was $33.3333, and the legs carried
	// $99.9999.
	for id, total := range map[types.ID]string{res.SourceTransaction.ID: "-99.9999", res.DestinationTransaction.ID: "99.9999"} {
		if err := env.invRepo.UpdateTotalAmount(t.Context(), id, types.MustNewMoney(total)); err != nil {
			t.Fatalf("UpdateTotalAmount() error = %v", err)
		}
	}

	// A back-dated buy makes the average at the transfer $35.
	second := types.MustNewMoney("110")
	if _, err := env.svc.Buy(t.Context(), src.ID, sec.ID, types.NewDate(2024, time.March, 2), types.MustNewQuantity("3"), &second, nil, types.ZeroMoney, ""); err != nil {
		t.Fatalf("Buy() error = %v", err)
	}
	for id, want := range map[types.ID]string{res.SourceTransaction.ID: "-105", res.DestinationTransaction.ID: "105"} {
		wantMoney(t, "leg total", storedTotal(t, env, id), want)
	}
	wantMoney(t, "received cost basis", holdingOf(t, env, dst.ID, sec.ID, subCentLastDate).CostBasis, "105")
}

// TestBuy_PriceBelowFourPlacesIsKept: a price of $0.00004 a share rounds to
// $0 at 4 places, so it was refused (UnstorableCostBasisError). At 8 places
// it is kept: 1,000,000 shares for $40 hold a basis of $40.
func TestBuy_PriceBelowFourPlacesIsKept(t *testing.T) {
	t.Parallel()
	accountKinds(t, func(t *testing.T, env *testServiceEnv, newAcct func(string) *account.Account) {
		acct := newAcct("Birch Brokerage")
		sec := createSec(t, env.secRepo, "DUST")
		total := types.MustNewMoney("40")
		if _, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, subCentBuyDate, subCentShares, &total, nil, types.ZeroMoney, ""); err != nil {
			t.Fatalf("Buy() error = %v", err)
		}
		p, err := env.priceRepo.GetBySecurityAndDate(t.Context(), sec.ID, subCentBuyDate)
		if err != nil {
			t.Fatalf("GetBySecurityAndDate() error = %v", err)
		}
		wantMoney(t, "security price", p.Price, "0.00004")
		wantMoney(t, "cost basis", holdingOf(t, env, acct.ID, sec.ID, subCentBuyDate).CostBasis, "40")
	})
}
