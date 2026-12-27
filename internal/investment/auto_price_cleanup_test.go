package investment

import (
	"github.com/haskovec/tmoney/internal/db"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/types"
)

// =============================================================================
// Auto-price cleanup on edit/delete
//
// A buy/sell auto-creates a security_prices row (source=transaction) at its
// date (reinvest/fee-liquidation deliberately do not — see CreatesAutoPrice).
// Editing the transaction's date or deleting
// it used to leave that row behind — the orphan that stretched the VTI chart
// across ~2000 years after a buy's year was fixed from 0018 to 2018. These
// tests pin the reconciliation: orphans are removed, but prices shared by a
// surviving same-day transaction are kept (and re-pointed to a survivor), and
// manual/import/api prices are never touched.
//
// The original "0018" typo can no longer be entered at all — Account opening-
// date validation (account.Account.ValidateTransactionDate) now rejects a buy
// dated before the account opened. This test therefore exercises the same
// price-moves-with-the-date reconciliation across a legitimate date edit.
// =============================================================================

func TestAutoPriceCleanup_EditBuyDate_MovesPrice(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	acct := createLotTrackingAccount(t, env.accountRepo, "Brokerage")
	sec := createSec(t, env.secRepo, "VTI")
	origDate := types.NewDate(2018, time.May, 3)
	editedDate := types.NewDate(2019, time.June, 15)
	shares := types.MustNewQuantity("1")
	buyPrice := types.MustNewMoney("135.05")

	buy, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, origDate, shares, nil, &buyPrice, types.ZeroMoney, "")
	if err != nil {
		t.Fatalf("Buy() error = %v", err)
	}
	if _, err := env.priceRepo.GetBySecurityAndDate(t.Context(), sec.ID, origDate); err != nil {
		t.Fatalf("expected auto-price at original date after Buy: %v", err)
	}

	if _, err := env.editSvc.UpdateBuy(t.Context(), buy.ID, acct.ID, sec.ID, editedDate, shares, nil, &buyPrice, types.ZeroMoney, ""); err != nil {
		t.Fatalf("UpdateBuy() error = %v", err)
	}

	if p, err := env.priceRepo.GetBySecurityAndDate(t.Context(), sec.ID, origDate); err == nil {
		t.Errorf("expected original-date auto-price removed, still present: %s", p.Price.String())
	}
	got, err := env.priceRepo.GetBySecurityAndDate(t.Context(), sec.ID, editedDate)
	if err != nil {
		t.Fatalf("expected auto-price at corrected date: %v", err)
	}
	if !got.Price.Equal(buyPrice) {
		t.Errorf("corrected-date price = %s, want %s", got.Price.String(), buyPrice.String())
	}
}

func TestAutoPriceCleanup_SharedDateAcrossAccounts_PriceSurvives(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	acctA := createLotTrackingAccount(t, env.accountRepo, "A")
	acctB := createLotTrackingAccount(t, env.accountRepo, "B")
	sec := createSec(t, env.secRepo, "VTI")
	date := types.NewDate(2018, time.May, 3)
	otherDate := types.NewDate(2018, time.May, 10)
	shares := types.MustNewQuantity("1")
	pA := types.MustNewMoney("135.05")
	pB := types.MustNewMoney("135.20")

	// A is entered first and seeds the (security, date) price at 135.05.
	buyA, err := env.svc.Buy(t.Context(), acctA.ID, sec.ID, date, shares, nil, &pA, types.ZeroMoney, "")
	if err != nil {
		t.Fatalf("Buy(A) error = %v", err)
	}
	// B buys the same security on the same day; autoCreatePrice no-ops (price exists).
	if _, err := env.svc.Buy(t.Context(), acctB.ID, sec.ID, date, shares, nil, &pB, types.ZeroMoney, ""); err != nil {
		t.Fatalf("Buy(B) error = %v", err)
	}
	seed, _ := env.priceRepo.GetBySecurityAndDate(t.Context(), sec.ID, date)
	if !seed.Price.Equal(pA) {
		t.Fatalf("seed price = %s, want %s (A first)", seed.Price.String(), pA.String())
	}

	// Move A's buy off the shared date.
	if _, err := env.editSvc.UpdateBuy(t.Context(), buyA.ID, acctA.ID, sec.ID, otherDate, shares, nil, &pA, types.ZeroMoney, ""); err != nil {
		t.Fatalf("UpdateBuy() error = %v", err)
	}

	// The shared-date price must survive (B still holds it) and re-point to B's price.
	got, err := env.priceRepo.GetBySecurityAndDate(t.Context(), sec.ID, date)
	if err != nil {
		t.Fatalf("expected shared-date price to survive: %v", err)
	}
	if !got.Price.Equal(pB) {
		t.Errorf("shared-date price = %s, want %s (re-pointed to surviving B)", got.Price.String(), pB.String())
	}
}

func TestAutoPriceCleanup_TwoSameDayLots_DifferentPrices(t *testing.T) {
	t.Parallel()
	// The scenario the user asked about: one account buys the same security in
	// two lots on the same day at slightly different prices, then edits one lot
	// off the date. The day's price row must remain (the other lot needs it) and
	// re-point to the surviving lot's price.
	env := createFullTestService(t)
	acct := createLotTrackingAccount(t, env.accountRepo, "Brokerage")
	sec := createSec(t, env.secRepo, "VTI")
	date := types.NewDate(2018, time.May, 3)
	otherDate := types.NewDate(2018, time.May, 4)
	shares := types.MustNewQuantity("1")
	p1 := types.MustNewMoney("135.05")
	p2 := types.MustNewMoney("135.20")

	buy1, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, shares, nil, &p1, types.ZeroMoney, "")
	if err != nil {
		t.Fatalf("Buy() 1 error = %v", err)
	}
	if _, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, shares, nil, &p2, types.ZeroMoney, ""); err != nil {
		t.Fatalf("Buy() 2 error = %v", err)
	}
	lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, sec.ID, false)
	if len(lots) != 2 {
		t.Fatalf("expected 2 lots, got %d", len(lots))
	}

	// Edit lot 1's date.
	if _, err := env.editSvc.UpdateBuy(t.Context(), buy1.ID, acct.ID, sec.ID, otherDate, shares, nil, &p1, types.ZeroMoney, ""); err != nil {
		t.Fatalf("UpdateBuy() error = %v", err)
	}

	// Original date keeps a price, re-pointed to surviving lot 2.
	got, err := env.priceRepo.GetBySecurityAndDate(t.Context(), sec.ID, date)
	if err != nil {
		t.Fatalf("price at original date should survive: %v", err)
	}
	if !got.Price.Equal(p2) {
		t.Errorf("original-date price = %s, want %s (surviving lot)", got.Price.String(), p2.String())
	}
	// Moved lot created a price at its new date.
	moved, err := env.priceRepo.GetBySecurityAndDate(t.Context(), sec.ID, otherDate)
	if err != nil {
		t.Fatalf("price at moved date expected: %v", err)
	}
	if !moved.Price.Equal(p1) {
		t.Errorf("moved-date price = %s, want %s", moved.Price.String(), p1.String())
	}
}

func TestAutoPriceCleanup_ManualPriceUntouched(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	acct := createLotTrackingAccount(t, env.accountRepo, "Brokerage")
	sec := createSec(t, env.secRepo, "VTI")
	date := types.NewDate(2018, time.May, 3)
	otherDate := types.NewDate(2018, time.May, 10)
	shares := types.MustNewQuantity("1")
	buyPrice := types.MustNewMoney("135.05")
	manualPrice := types.MustNewMoney("130.00")

	// A manually entered price on the date — autoCreatePrice will not overwrite it.
	if err := env.priceRepo.Create(t.Context(), price.NewPrice(sec.ID, date, manualPrice, price.SourceManual)); err != nil {
		t.Fatalf("seed manual price: %v", err)
	}
	buy, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, shares, nil, &buyPrice, types.ZeroMoney, "")
	if err != nil {
		t.Fatalf("Buy() error = %v", err)
	}

	// Move the buy off the date — the manual price must be left completely alone.
	if _, err := env.editSvc.UpdateBuy(t.Context(), buy.ID, acct.ID, sec.ID, otherDate, shares, nil, &buyPrice, types.ZeroMoney, ""); err != nil {
		t.Fatalf("UpdateBuy() error = %v", err)
	}

	got, err := env.priceRepo.GetBySecurityAndDate(t.Context(), sec.ID, date)
	if err != nil {
		t.Fatalf("manual price should survive: %v", err)
	}
	if got.Source != price.SourceManual {
		t.Errorf("source = %s, want manual", got.Source)
	}
	if !got.Price.Equal(manualPrice) {
		t.Errorf("manual price changed to %s, want %s", got.Price.String(), manualPrice.String())
	}
}

func TestAutoPriceCleanup_SameDatePriceEdit_RefreshesDailyPrice(t *testing.T) {
	t.Parallel()
	// Editing only the price (same date) should refresh the day's auto-price to
	// the corrected value rather than leaving the original seed price stale.
	env := createFullTestService(t)
	acct := createLotTrackingAccount(t, env.accountRepo, "Brokerage")
	sec := createSec(t, env.secRepo, "VTI")
	date := types.NewDate(2018, time.May, 3)
	shares := types.MustNewQuantity("1")
	p1 := types.MustNewMoney("135.05")
	p2 := types.MustNewMoney("136.00")

	buy, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, shares, nil, &p1, types.ZeroMoney, "")
	if err != nil {
		t.Fatalf("Buy() error = %v", err)
	}
	if _, err := env.editSvc.UpdateBuy(t.Context(), buy.ID, acct.ID, sec.ID, date, shares, nil, &p2, types.ZeroMoney, ""); err != nil {
		t.Fatalf("UpdateBuy() error = %v", err)
	}
	got, err := env.priceRepo.GetBySecurityAndDate(t.Context(), sec.ID, date)
	if err != nil {
		t.Fatalf("price expected at date: %v", err)
	}
	if !got.Price.Equal(p2) {
		t.Errorf("daily price = %s, want %s after same-date price edit", got.Price.String(), p2.String())
	}
}

func TestAutoPriceCleanup_DeleteBuy(t *testing.T) {
	t.Parallel()
	t.Run("deleting the sole buy removes its auto-price", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "VTI")
		date := types.NewDate(2018, time.May, 3)
		buyPrice := types.MustNewMoney("135.05")

		buy, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, types.MustNewQuantity("1"), nil, &buyPrice, types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("Buy() error = %v", err)
		}
		if err := env.svc.DeleteTransaction(t.Context(), buy.ID); err != nil {
			t.Fatalf("DeleteTransaction() error = %v", err)
		}
		if p, err := env.priceRepo.GetBySecurityAndDate(t.Context(), sec.ID, date); err == nil {
			t.Errorf("expected auto-price removed after delete, still present: %s", p.Price.String())
		}
	})

	t.Run("deleting one of two same-day buys keeps the price, re-pointed to survivor", func(t *testing.T) {
		env := createFullTestService(t)
		acct := createLotTrackingAccount(t, env.accountRepo, "Brokerage")
		sec := createSec(t, env.secRepo, "VTI")
		date := types.NewDate(2018, time.May, 3)
		shares := types.MustNewQuantity("1")
		p1 := types.MustNewMoney("135.05")
		p2 := types.MustNewMoney("135.20")

		buy1, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, shares, nil, &p1, types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("Buy() 1 error = %v", err)
		}
		if _, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, shares, nil, &p2, types.ZeroMoney, ""); err != nil {
			t.Fatalf("Buy() 2 error = %v", err)
		}

		if err := env.svc.DeleteTransaction(t.Context(), buy1.ID); err != nil {
			t.Fatalf("DeleteTransaction() error = %v", err)
		}

		got, err := env.priceRepo.GetBySecurityAndDate(t.Context(), sec.ID, date)
		if err != nil {
			t.Fatalf("price should survive (buy2 remains): %v", err)
		}
		if !got.Price.Equal(p2) {
			t.Errorf("price = %s, want %s (re-pointed to surviving buy)", got.Price.String(), p2.String())
		}
	})
}

// A spin-off writes the price of its new security with the source of a trade's
// price, and nothing in the ledger can write it again. An edit or a delete of
// another row on that date took it, so the new shares had no price.
func TestAutoPriceCleanup_SpinOffPriceStays(t *testing.T) {
	t.Parallel()
	spinDate := types.NewDate(2024, time.July, 31)
	buyDate := types.NewDate(2024, time.January, 2)
	tradePrice, spinPrice := types.MustNewMoney("6.00"), types.MustNewMoney("5.00")
	two, ten := types.MustNewQuantity("2"), types.MustNewQuantity("10")
	parentPrice := types.MustNewMoney("100.00")

	for _, typ := range []TransactionType{
		TransactionTypeBuy, TransactionTypeSell, TransactionTypeReinvestDividend, TransactionTypeFeeLiquidation, TransactionTypeDividend,
	} {
		for _, verb := range []string{"edit", "delete"} {
			t.Run(string(typ)+"/"+verb, func(t *testing.T) {
				env := createCATestEnv(t)
				holder := createInvAccount(t, env.accountRepo, "Holder")
				other := createInvAccount(t, env.accountRepo, "Other")
				parent := createSec(t, env.secRepo, "PRNT")
				child := createSec(t, env.secRepo, "CHLD")
				if _, err := env.invSvc.Buy(t.Context(), holder.ID, parent.ID, buyDate, ten, nil, &parentPrice, types.ZeroMoney, ""); err != nil {
					t.Fatalf("Buy() error = %v", err)
				}
				if _, err := env.caSvc.SpinOff(t.Context(), parent.ID, child.ID, spinDate, SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}, spinPrice); err != nil {
					t.Fatalf("SpinOff() error = %v", err)
				}
				// Shares for the sell and the fee liquidation.
				if _, err := env.invSvc.ReinvestDividend(t.Context(), other.ID, child.ID, spinDate, ten, nil, &tradePrice, ""); err != nil {
					t.Fatalf("ReinvestDividend() error = %v", err)
				}

				var row *Transaction
				var err error
				switch typ {
				case TransactionTypeBuy:
					row, err = env.invSvc.Buy(t.Context(), other.ID, child.ID, spinDate, two, nil, &tradePrice, types.ZeroMoney, "")
				case TransactionTypeSell:
					row, err = env.invSvc.Sell(t.Context(), other.ID, child.ID, spinDate, two, nil, &tradePrice, types.ZeroMoney, "", nil)
				case TransactionTypeReinvestDividend:
					row, err = env.invSvc.ReinvestDividend(t.Context(), other.ID, child.ID, spinDate, two, nil, &tradePrice, "")
				case TransactionTypeFeeLiquidation:
					row, err = env.invSvc.FeeLiquidation(t.Context(), other.ID, child.ID, spinDate, two, nil, &tradePrice, types.ZeroMoney, "", nil)
				case TransactionTypeDividend:
					row, err = env.invSvc.Dividend(t.Context(), other.ID, child.ID, spinDate, tradePrice, "")
				}
				if err != nil {
					t.Fatalf("create the %s: %v", typ, err)
				}

				if verb == "delete" {
					err = env.invSvc.DeleteTransaction(t.Context(), row.ID)
				} else {
					_, err = env.editSvc.UpdateDividend(t.Context(), row.ID, other.ID, child.ID, spinDate, tradePrice, "edited")
				}
				if err != nil {
					t.Fatalf("%s of the %s: %v", verb, typ, err)
				}
				got, err := env.priceRepo.GetBySecurityAndDate(t.Context(), child.ID, spinDate)
				if err != nil {
					t.Fatalf("the price from the spin-off is gone: %v", err)
				}
				if !got.Price.Equal(spinPrice) {
					t.Errorf("price = %s, want the spin-off's %s", got.Price, spinPrice)
				}
			})
		}
	}
}

// Only a buy or a sell creates a price, so an edit or a delete of another row
// does not take one. `price cleanup` is what removes the price that an older
// version wrote for a reinvested dividend.
func TestAutoPriceCleanup_RowThatCreatesNoPriceLeavesIt(t *testing.T) {
	t.Parallel()
	date := types.NewDate(2024, time.March, 4)
	amount, quote := types.MustNewMoney("6.00"), types.MustNewMoney("12.00")
	for _, verb := range []string{"edit", "delete"} {
		for _, typ := range []TransactionType{TransactionTypeDividend, TransactionTypeReinvestDividend} {
			t.Run(string(typ)+"/"+verb, func(t *testing.T) {
				env := createFullTestService(t)
				acct := createInvAccount(t, env.accountRepo, "Brokerage")
				sec := createSec(t, env.secRepo, "VTI")
				row, err := addRow(env, acct.ID, sec.ID, rowValues{typ: typ, date: date, shares: "1", price: "6.00"})
				if err != nil {
					t.Fatalf("create the %s: %v", typ, err)
				}
				if err := env.priceRepo.Create(t.Context(), price.NewPrice(sec.ID, date, quote, price.SourceTransaction)); err != nil {
					t.Fatalf("Create() price error = %v", err)
				}
				if verb == "delete" {
					err = env.svc.DeleteTransaction(t.Context(), row.ID)
				} else {
					_, err = env.editSvc.UpdateDividend(t.Context(), row.ID, acct.ID, sec.ID, date, amount, "edited")
				}
				if err != nil {
					t.Fatalf("%s of the %s: %v", verb, typ, err)
				}
				got, err := env.priceRepo.GetBySecurityAndDate(t.Context(), sec.ID, date)
				if err != nil {
					t.Fatalf("the price is gone: %v", err)
				}
				if !got.Price.Equal(quote) {
					t.Errorf("price = %s, want %s", got.Price, quote)
				}
			})
		}
	}
}

// The price cleanup is part of the edit's transaction. A bound edit used to
// drop its error, and DuckDB then discards everything the caller wrote.
func TestAutoPriceCleanup_FaultRefusesTheEdit(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	acct := createLotTrackingAccount(t, env.accountRepo, "Brokerage")
	sec := createSec(t, env.secRepo, "VTI")
	date, moved := types.NewDate(2024, time.March, 4), types.NewDate(2024, time.March, 5)
	one, p := types.MustNewQuantity("1"), types.MustNewMoney("135.05")
	buy, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, one, nil, &p, types.ZeroMoney, "")
	if err != nil {
		t.Fatalf("Buy() error = %v", err)
	}

	err = env.db.WithTx(t.Context(), func(tx db.Queryer) error {
		fw := &failingQueryer{inner: tx, failSubstr: "DELETE FROM security_prices"}
		_, e := env.editSvc.InTx(fw).UpdateBuy(t.Context(), buy.ID, acct.ID, sec.ID, moved, one, nil, &p, types.ZeroMoney, "")
		if e == nil {
			t.Error("UpdateBuy() error = nil, want the failed price cleanup")
		}
		return e
	})
	if err == nil {
		t.Fatal("WithTx() error = nil, want the failed price cleanup")
	}
	if _, err := env.invRepo.GetByID(t.Context(), buy.ID); err != nil {
		t.Errorf("the original buy is gone: %v", err)
	}
	if _, err := env.priceRepo.GetBySecurityAndDate(t.Context(), sec.ID, date); err != nil {
		t.Errorf("the price of the original buy is gone: %v", err)
	}
	if _, err := env.priceRepo.GetBySecurityAndDate(t.Context(), sec.ID, moved); !isNotFound(err) {
		t.Errorf("price on the new date: error = %v, want none", err)
	}
}
