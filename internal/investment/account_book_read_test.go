package investment

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/types"
)

// Each read of the account book that fails must stop the valuation. A ledger,
// a corporate action or a lot junction that is lost without an error gives a
// wrong gain, not a missing one.
func TestValuation_BookReadErrorIsReturned(t *testing.T) {
	t.Parallel()
	asOf := types.NewDate(2024, time.March, 20)
	for _, c := range []struct {
		name      string
		trackLots bool
		fail      func(t *testing.T, env *testServiceEnv)
	}{
		{"ledger", false, func(t *testing.T, env *testServiceEnv) {
			env.valSvc.repo = env.invRepo.WithTx(dbtest.Closed(t))
		}},
		{"corporate actions", false, func(t *testing.T, env *testServiceEnv) {
			env.valSvc.corporateActionRepo = env.caRepo.WithTx(dbtest.Closed(t))
		}},
		{"lot junctions", true, func(t *testing.T, env *testServiceEnv) {
			env.valSvc.transactionLotRepo = env.transactionLotRepo.WithTx(dbtest.Closed(t))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			env := createFullTestService(t)
			acct, secID := seedHolding(t, env, c.trackLots)
			two, total := types.MustNewQuantity("2"), types.MustNewMoney("240")
			var allocs []SellLotAllocation
			if c.trackLots {
				lots, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, secID, false)
				if err != nil || len(lots) != 1 {
					t.Fatalf("ListByAccountAndSecurity() = %d lots, %v; want 1 lot", len(lots), err)
				}
				allocs = []SellLotAllocation{{LotID: lots[0].ID, Shares: two}}
			}
			if _, err := env.svc.Sell(t.Context(), acct.ID, secID, asOf, two, &total, nil, types.ZeroMoney, "", allocs); err != nil {
				t.Fatalf("Sell(): %v", err)
			}
			if _, err := env.valSvc.GetAccountValuation(t.Context(), acct.ID, asOf, ValuationOptions{}); err != nil {
				t.Fatalf("valuation with no failed read: %v", err)
			}

			c.fail(t, env)
			val, err := env.valSvc.GetAccountValuation(t.Context(), acct.ID, asOf, ValuationOptions{})
			if err == nil {
				t.Fatalf("expected the failed read to be returned, got %+v and no error", val)
			}
			if !strings.Contains(err.Error(), dbtest.ClosedMessage) {
				t.Errorf("error = %v, want the cause %q", err, dbtest.ClosedMessage)
			}
		})
	}
}

// The holdings read the prices before the performance figures do, so only a
// direct call shows what a failed read of the price histories gives.
func TestPerformance_PriceReadErrorIsReturned(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	acct, _ := seedHolding(t, env, false)
	env.valSvc.priceRepo = env.priceRepo.WithTx(dbtest.Closed(t))
	book, err := env.valSvc.openBook(t.Context(), acct)
	if err != nil {
		t.Fatal(err)
	}
	perf, err := book.computeAccountPerformance(t.Context(), types.NewDate(2024, time.March, 20))
	if err == nil {
		t.Fatalf("expected the failed read to be returned, got %+v and no error", perf)
	}
	if !strings.Contains(err.Error(), dbtest.ClosedMessage) {
		t.Errorf("error = %v, want the cause %q", err, dbtest.ClosedMessage)
	}
}

// All figures share the rows of one book, so no figure may change their order.
func TestAccountBook_FiguresKeepTheRows(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	acct, secID := seedHolding(t, env, false)
	asOf := types.NewDate(2024, time.March, 25)
	two, total := types.MustNewQuantity("2"), types.MustNewMoney("240")
	if _, err := env.svc.Sell(t.Context(), acct.ID, secID, types.NewDate(2024, time.March, 20), two, &total, nil, types.ZeroMoney, "", nil); err != nil {
		t.Fatalf("Sell(): %v", err)
	}
	book, err := env.valSvc.openBook(t.Context(), acct)
	if err != nil {
		t.Fatal(err)
	}
	txns, ofSecurity := slices.Clone(book.txns), slices.Clone(book.bySecurity[secID])
	if len(txns) != 3 || len(ofSecurity) != 2 {
		t.Fatalf("the book has %d rows, %d of the security; want 3 and 2", len(txns), len(ofSecurity))
	}
	if _, err := book.getHoldings(t.Context(), asOf, ValuationOptions{IncludeClosed: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := book.computeAccountPerformance(t.Context(), asOf); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(book.txns, txns) {
		t.Error("a figure changed the order of the ledger")
	}
	if !slices.Equal(book.bySecurity[secID], ofSecurity) {
		t.Error("a figure changed the order of the rows of the security")
	}
}

// A holding shows the date of the price that values it, which can be much
// older than the as-of date.
func TestHolding_PriceDateIsThatOfThePrice(t *testing.T) {
	t.Parallel()
	for _, path := range []struct {
		name              string
		trackLots, noView bool
	}{
		{"holdings view", false, false},
		{"lot holdings", true, true},
		{"position holdings", false, true},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			env := createFullTestService(t)
			acct, _ := seedHolding(t, env, path.trackLots)
			if path.noView {
				env.valSvc.holdingsRepo = nil
			}
			holdings, err := env.valSvc.GetHoldings(t.Context(), acct.ID, types.NewDate(2024, time.December, 31), ValuationOptions{})
			if err != nil || len(holdings) != 1 {
				t.Fatalf("GetHoldings() = %d holdings, %v; want 1", len(holdings), err)
			}
			if want := types.NewDate(2024, time.March, 20); !holdings[0].PriceDate.Equal(want) {
				t.Errorf("PriceDate = %s, want %s", holdings[0].PriceDate, want)
			}
		})
	}
}

// ListByAccount gives the junctions of one account only.
func TestTransactionLotRepository_ListByAccount_OneAccount(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	date := types.NewDate(2024, time.March, 20)
	two, total := types.MustNewQuantity("2"), types.MustNewMoney("240")
	sec := createSec(t, env.secRepo, "BND")
	sells := map[types.ID]types.ID{} // account -> its sell
	for _, name := range []string{"First", "Second"} {
		acct := createLotTrackingAccount(t, env.accountRepo, name)
		deposit(t, env, acct.ID, date, "5000")
		buy(t, env, acct.ID, sec.ID, date, "10", "1000")
		lots, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)
		if err != nil || len(lots) != 1 {
			t.Fatalf("ListByAccountAndSecurity() = %d lots, %v; want 1 lot", len(lots), err)
		}
		sell, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, date, two, &total, nil, types.ZeroMoney, "",
			[]SellLotAllocation{{LotID: lots[0].ID, Shares: two}})
		if err != nil {
			t.Fatalf("Sell(): %v", err)
		}
		sells[acct.ID] = sell.ID
	}
	for acctID, sellID := range sells {
		got, err := env.transactionLotRepo.ListByAccount(t.Context(), acctID)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].TransactionID != sellID {
			t.Errorf("ListByAccount() = %d junctions, want only the one of the account's sell", len(got))
		}
	}
}

// An action whose target is its own security counts once, as in ListBySecurity.
// The service refuses such an action now, but a file can hold an old one.
func TestAccountBook_ActionOnItsOwnTargetCountsOnce(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	acct, secID := seedHolding(t, env, false)
	ca := NewCorporateAction(ActionTypeMerger, secID, types.NewDate(2024, time.March, 18), `{}`)
	ca.TargetSecurityID = types.NullableID{ID: secID, Valid: true}
	if err := env.caRepo.Create(t.Context(), ca); err != nil {
		t.Fatal(err)
	}
	want, err := env.caRepo.ListBySecurity(t.Context(), secID)
	if err != nil {
		t.Fatal(err)
	}
	book, err := env.valSvc.openBook(t.Context(), acct)
	if err != nil {
		t.Fatal(err)
	}
	got, err := book.actionsOf(t.Context(), secID)
	if err != nil {
		t.Fatal(err)
	}
	if len(want) != 1 || len(got) != 1 || got[0].ID != want[0].ID {
		t.Errorf("actionsOf() = %d actions, ListBySecurity() = %d; want the same one", len(got), len(want))
	}
}

// The lot path gives no open row for a security whose shares are all sold, as
// the holdings view does.
func TestHoldingsFromLots_SoldSecurityIsNotOpen(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	acct, secID := seedHolding(t, env, true)
	kept := createSec(t, env.secRepo, "BND")
	date := types.NewDate(2024, time.March, 20)
	buy(t, env, acct.ID, kept.ID, date, "1", "50")
	ten, total := types.MustNewQuantity("10"), types.MustNewMoney("1200")
	if _, err := env.svc.Sell(t.Context(), acct.ID, secID, date, ten, &total, nil, types.ZeroMoney, "",
		lotAllocation(t, env, acct, secID, "10")); err != nil {
		t.Fatalf("Sell(): %v", err)
	}
	env.valSvc.holdingsRepo = nil
	holdings, err := env.valSvc.GetHoldings(t.Context(), acct.ID, date, ValuationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(holdings) != 1 || holdings[0].SecurityID != kept.ID {
		t.Errorf("GetHoldings() = %+v, want only the security that is still held", holdings)
	}
}
