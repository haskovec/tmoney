package tui

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/types"
)

// HIGH-42: the edit dialogs of the investment register.

// newInvEditApp is an App over a new file, with the investment register on
// screen and no account loaded.
func newInvEditApp(t *testing.T) *App {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	a := NewApp(dbtest.New(t), nil)
	a.width, a.height = 120, 40
	a.currentView = ViewInvestmentRegister
	return a
}

// newInvEditAccount makes an investment account in USD.
func newInvEditAccount(t *testing.T, a *App, name string, trackLots bool) *account.Account {
	t.Helper()
	acct := account.NewAccount(name, account.TypeInvestment, "USD", types.MustNewMoney("100000"), types.NewDate(2024, time.January, 1))
	acct.TrackLots = trackLots
	if err := a.services.Account.Create(t.Context(), acct); err != nil {
		t.Fatalf("create account %s: %v", name, err)
	}
	return acct
}

// newInvEditSecurity makes a stock.
func newInvEditSecurity(t *testing.T, a *App, ticker string) *security.Security {
	t.Helper()
	sec := security.NewSecurity(ticker, ticker+" Holdings", security.TypeStock)
	if err := a.services.Security.Create(t.Context(), sec); err != nil {
		t.Fatalf("create security %s: %v", ticker, err)
	}
	return sec
}

// openInvEditDialog opens the edit dialog of type typ for row, as Enter and
// the type selector do, with acct on the investment register.
func openInvEditDialog(t *testing.T, a *App, acct *account.Account, row *investment.Transaction, typ investment.TransactionType) {
	t.Helper()
	a.investmentRegister.data = &investmentRegisterData{account: acct, transactions: []*investment.Transaction{row}}
	a.investmentEditTxnID = row.ID
	dispatchType(t, a, typ)
}

// saveInvEditDialog presses Save on the open investment dialog of type typ,
// runs the save, and gives the ID of the row that it saved.
func saveInvEditDialog(t *testing.T, a *App, typ investment.TransactionType) types.ID {
	t.Helper()
	var cmd tea.Cmd
	var fields func() string
	switch typ {
	case investment.TransactionTypeBuy:
		fields = func() string { return invEditFieldErrors(a.buy.dlg) }
		_, cmd = a.submitBuyDialog()
	case investment.TransactionTypeSell:
		fields = func() string { return invEditFieldErrors(a.sell.dlg) }
		_, cmd = a.submitSellDialog()
	case investment.TransactionTypeDividend, investment.TransactionTypeReinvestDividend:
		fields = func() string { return invEditFieldErrors(a.dividend.dlg) }
		_, cmd = a.submitActiveDividendDialog()
	case investment.TransactionTypeFeeLiquidation:
		fields = func() string { return invEditFieldErrors(a.feeLiquidation.dlg) }
		_, cmd = a.submitFeeLiquidationDialog()
	case investment.TransactionTypeTransferShares:
		fields = func() string { return invEditFieldErrors(a.transferShares.dlg) }
		_, cmd = a.submitTransferSharesDialog()
	default:
		t.Fatalf("no dialog for %s", typ)
	}
	if cmd == nil {
		t.Fatalf("the %s dialog did not save: %s", typ, fields())
	}
	switch msg := savedReply(cmd()).(type) {
	case buyDialogSavedMsg:
		return msg.savedID
	case sellDialogSavedMsg:
		return msg.savedID
	case dividendDialogSavedMsg:
		return msg.savedID
	case feeLiquidationDialogSavedMsg:
		return msg.savedID
	case transferSharesDialogSavedMsg:
		return msg.savedID
	case errMsg:
		t.Fatalf("the save of the %s failed: %v", typ, msg.err)
	default:
		t.Fatalf("the save of the %s gave %#v", typ, msg)
	}
	return types.NilID
}

// invEditFieldErrors gives the field errors of a dialog, for a test failure.
func invEditFieldErrors(d *dialog.Dialog) string {
	if d == nil {
		return "no dialog"
	}
	var out []string
	for _, f := range d.Fields() {
		if f.Error != "" {
			out = append(out, fmt.Sprintf("%s: %s", f.Label, f.Error))
		}
	}
	return strings.Join(out, "; ")
}

// invEditLotState gives each lot of the account in the security, closed lots
// too, by what it holds, as a sorted list: an edit of a share transfer gives
// the lots that it opened new IDs.
func invEditLotState(t *testing.T, a *App, accountID, securityID types.ID) []string {
	t.Helper()
	lots, err := investment.NewLotRepository(a.db).ListByAccountAndSecurity(t.Context(), accountID, securityID, true)
	if err != nil {
		t.Fatalf("list lots: %v", err)
	}
	var out []string
	for _, l := range lots {
		out = append(out, fmt.Sprintf("%s %s/%s @ %s closed=%t", l.PurchaseDate, l.Shares, l.OriginalShares, l.CostPerShare, l.Closed))
	}
	slices.Sort(out)
	return out
}

// An edit of a sale or a share transfer in an account that tracks lots opens
// with the lots that the edit can take shares from, filled with what the row
// took from them. Save with no change must work, keep every lot as it was,
// and keep the status of the row (and of the other leg of a transfer). The
// dialog used to show the lots open now: a lot that the row closed was not
// there, the others were short of what the row took, and the fields were
// empty, so the save was refused ("only 0 shares available", "Only 4 shares
// available", "Lot allocations total 0").
//
// The property makes random ledgers: buys on random dates, then sales and
// share transfers to a second account that take random allocations from the
// lots open on their date, each cleared or not.
//
// From the PR review (HIGH-42): some rows record what they took from a lot in
// two junction rows, as a file can have them; the lot field shows the sum
// (it showed the last part, so the save was refused). And some Saves put a
// spelling of zero ("", "0", "0.0", "0.00") in each lot field: that names no
// lot, so the service keeps the row's lots (a "0.00" was a lot named, and
// the save was refused with "Lot allocations total 0").
func TestInvEditLotRows_SaveUnchanged_Property(t *testing.T) {
	cases := uint64(8)
	if testing.Short() {
		cases = 3
	}
	var seen invEditLotRowCases
	for seed := range cases {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			runInvEditLotRows(t, seed, &seen)
		})
	}
	if seen.transfers == 0 || seen.sales == 0 || seen.closed == 0 || seen.split == 0 || seen.zeroed == 0 {
		t.Errorf("a case did not come up: %+v", seen)
	}
}

// invEditLotRowCases counts the cases of TestInvEditLotRows_SaveUnchanged_Property.
type invEditLotRowCases struct {
	transfers, sales, closed int
	// split counts the rows with two junction rows for one lot, zeroed the
	// Saves with a spelling of zero in each lot field.
	split, zeroed int
}

// invEditSplitJunction records 0.25 of what the junction j took in a second
// junction row of the same row and lot.
func invEditSplitJunction(t *testing.T, a *App, j *investment.TransactionLot) {
	t.Helper()
	part := types.MustNewQuantity("0.25")
	if _, err := a.db.Conn().ExecContext(t.Context(),
		`UPDATE investment_transaction_lots SET shares = shares - 0.25, lot_shares = COALESCE(lot_shares, shares) - 0.25 WHERE id = ?`,
		j.ID.String(),
	); err != nil {
		t.Fatalf("split a junction: %v", err)
	}
	second := investment.NewTransactionLot(j.TransactionID, j.LotID, part, j.CostPerShare.Money)
	if err := investment.NewTransactionLotRepository(a.db).Create(t.Context(), &second); err != nil {
		t.Fatalf("split a junction: %v", err)
	}
}

func runInvEditLotRows(t *testing.T, seed uint64, seen *invEditLotRowCases) {
	rng := rand.New(rand.NewPCG(seed, 0x484947483432))
	a := newInvEditApp(t)
	src := newInvEditAccount(t, a, "Maple Brokerage", true)
	dst := newInvEditAccount(t, a, "Cedar IRA", true)
	sec := newInvEditSecurity(t, a, fmt.Sprintf("IEL%02d", seed))
	day := func(n int) types.Date { return types.NewDate(2024, time.February, 1).AddDays(n) }
	for range 2 + rng.IntN(3) {
		price := types.MustNewMoney(fmt.Sprintf("%d.%04d", 10+rng.IntN(90), rng.IntN(10000)))
		shares := types.MustNewQuantity(fmt.Sprintf("%d", 2+rng.IntN(8)))
		if _, err := a.services.Investment.Buy(t.Context(), src.ID, sec.ID, day(rng.IntN(20)), shares, nil, &price, types.ZeroMoney, ""); err != nil {
			t.Fatalf("buy: %v", err)
		}
	}
	var rows []*investment.Transaction
	for range 2 + rng.IntN(3) {
		date := day(20 + rng.IntN(30))
		open, err := a.services.InvestmentValuation.ListOpenLotsOn(t.Context(), src.ID, sec.ID, date)
		if err != nil {
			t.Fatalf("list lots: %v", err)
		}
		var allocs []investment.SellLotAllocation
		total := types.ZeroQuantity
		for _, lot := range open {
			if rng.IntN(3) == 0 {
				continue
			}
			take := lot.Shares
			if rng.IntN(2) == 0 {
				take = types.MustNewQuantity(fmt.Sprintf("%d", 1+rng.IntN(int(lot.Shares.Decimal().IntPart()))))
			}
			allocs = append(allocs, investment.SellLotAllocation{LotID: lot.ID, Shares: take})
			total = total.Add(take)
		}
		if len(allocs) == 0 {
			continue
		}
		var row *investment.Transaction
		if rng.IntN(2) == 0 {
			res, err := a.services.Investment.TransferShares(t.Context(), src.ID, dst.ID, sec.ID, date, total, "rollover", allocs)
			if err != nil {
				t.Fatalf("transfer: %v", err)
			}
			row = res.SourceTransaction
			if rng.IntN(2) == 0 {
				if err := a.services.Investment.SetClearedStatus(t.Context(), res.DestinationTransaction.ID, true); err != nil {
					t.Fatalf("clear the receiving leg: %v", err)
				}
			}
		} else {
			price := types.MustNewMoney(fmt.Sprintf("%d.%04d", 10+rng.IntN(90), rng.IntN(10000)))
			if row, err = a.services.Investment.Sell(t.Context(), src.ID, sec.ID, date, total, nil, &price, types.MustNewMoney("4.95"), "sale", allocs); err != nil {
				t.Fatalf("sell: %v", err)
			}
		}
		if rng.IntN(2) == 0 {
			if err := a.services.Investment.SetClearedStatus(t.Context(), row.ID, true); err != nil {
				t.Fatalf("clear: %v", err)
			}
		}
		rows = append(rows, row)
	}

	for _, r := range rows {
		row, err := a.services.InvestmentValuation.GetTransaction(t.Context(), r.ID)
		if err != nil {
			t.Fatalf("load the row: %v", err)
		}
		lots, err := investment.NewLotRepository(a.db).ListByAccountAndSecurity(t.Context(), src.ID, sec.ID, true)
		if err != nil {
			t.Fatalf("list lots: %v", err)
		}
		junctions, err := investment.NewTransactionLotRepository(a.db).GetByTransaction(t.Context(), row.ID)
		if err != nil {
			t.Fatalf("list junctions: %v", err)
		}
		for _, j := range junctions {
			for _, l := range lots {
				if l.ID == j.LotID && l.Closed {
					seen.closed++
				}
			}
		}
		if rng.IntN(3) == 0 {
			invEditSplitJunction(t, a, junctions[rng.IntN(len(junctions))])
			seen.split++
		}
		tookFrom := map[types.ID]types.Quantity{}
		for _, j := range junctions {
			tookFrom[j.LotID] = j.Shares
		}
		var otherStatus investment.TransactionStatus
		if row.Type == investment.TransactionTypeTransferShares {
			seen.transfers++
			legs, err := investment.NewRepository(a.db).ListByTransferID(t.Context(), row.TransferID.ID)
			if err != nil {
				t.Fatalf("list legs: %v", err)
			}
			for _, l := range legs {
				if l.ID != row.ID {
					otherStatus = l.Status
				}
			}
		} else {
			seen.sales++
		}
		srcBefore, dstBefore := invEditLotState(t, a, src.ID, sec.ID), invEditLotState(t, a, dst.ID, sec.ID)

		openInvEditDialog(t, a, src, row, row.Type)
		var lotFields []*dialog.Field
		if row.Type == investment.TransactionTypeTransferShares {
			lotFields = a.transferShares.dlg.Fields()[4 : 4+len(a.transferShares.lots)]
		} else {
			lotFields = a.sell.dlg.Fields()[3 : 3+len(a.sell.lots)]
		}
		var shown []string
		for _, f := range lotFields {
			if f.Value != "" {
				shown = append(shown, f.Value)
			}
		}
		var took []string
		for _, q := range tookFrom {
			took = append(took, q.String())
		}
		slices.Sort(shown)
		slices.Sort(took)
		if !slices.Equal(shown, took) {
			t.Errorf("the lot fields of the %s show %v, want what it took from each lot: %v", row.Type, shown, took)
		}
		if rng.IntN(3) == 0 && len(lotFields) > 0 {
			zeros := []string{"", "0", "0.0", "0.00", " 0.000 "}
			for _, f := range lotFields {
				f.Value = zeros[rng.IntN(len(zeros))]
			}
			lotFields[rng.IntN(len(lotFields))].Value = "0.00"
			seen.zeroed++
		}

		savedID := saveInvEditDialog(t, a, row.Type)
		if got := invEditLotState(t, a, src.ID, sec.ID); !slices.Equal(got, srcBefore) {
			t.Errorf("the lots of %s after the edit of the %s =\n%v\nwant\n%v", src.Name, row.Type, got, srcBefore)
		}
		if got := invEditLotState(t, a, dst.ID, sec.ID); !slices.Equal(got, dstBefore) {
			t.Errorf("the lots of %s after the edit of the %s =\n%v\nwant\n%v", dst.Name, row.Type, got, dstBefore)
		}
		saved, err := a.services.InvestmentValuation.GetTransaction(t.Context(), savedID)
		if err != nil {
			t.Fatalf("load the saved row: %v", err)
		}
		if saved.Status != row.Status {
			t.Errorf("the status of the %s after the edit = %s, want %s", row.Type, saved.Status, row.Status)
		}
		if row.Type == investment.TransactionTypeTransferShares {
			legs, err := investment.NewRepository(a.db).ListByTransferID(t.Context(), saved.TransferID.ID)
			if err != nil {
				t.Fatalf("list legs: %v", err)
			}
			for _, l := range legs {
				if l.ID != saved.ID && l.Status != otherStatus {
					t.Errorf("the status of the receiving leg after the edit = %s, want %s", l.Status, otherStatus)
				}
			}
		}
	}
}

// A user hides a security after the last of its shares are gone, but its rows
// stay in the register. The edit dialogs listed only the securities that are
// not hidden, and a picker cannot open with no selection, so the edit of such
// a row opened on the first security of the list, and Save moved the row
// there: a dividend of the hidden security became a dividend of another one
// (verified). Each edit dialog must now keep the row's own security, marked
// "(hidden)", and a Save with no change must keep the row on it. A new row
// still lists no hidden security.
func TestInvEditHiddenSecurity_RowKeepsItsSecurity(t *testing.T) {
	a := newInvEditApp(t)
	acct := newInvEditAccount(t, a, "Maple Brokerage", false)
	other := newInvEditAccount(t, a, "Cedar IRA", false)
	gone := newInvEditSecurity(t, a, "GONE")
	shown := newInvEditSecurity(t, a, "AAAA") // first in the list, before GONE
	svc := a.services.Investment
	price := types.MustNewMoney("20.00")
	day := func(n int) types.Date { return types.NewDate(2024, time.February, 1).AddDays(n) }
	must := func(_ any, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(svc.Buy(t.Context(), acct.ID, gone.ID, day(0), types.MustNewQuantity("10"), nil, &price, types.ZeroMoney, ""))
	must(svc.Buy(t.Context(), acct.ID, shown.ID, day(0), types.MustNewQuantity("10"), nil, &price, types.ZeroMoney, ""))
	must(svc.ReinvestDividend(t.Context(), acct.ID, gone.ID, day(1), types.MustNewQuantity("1"), nil, &price, ""))
	must(svc.Dividend(t.Context(), acct.ID, gone.ID, day(2), types.MustNewMoney("5.00"), ""))
	must(svc.FeeLiquidation(t.Context(), acct.ID, gone.ID, day(3), types.MustNewQuantity("1"), nil, &price, types.ZeroMoney, "", nil))
	res, err := svc.TransferShares(t.Context(), acct.ID, other.ID, gone.ID, day(4), types.MustNewQuantity("2"), "", nil)
	must(res, err)
	must(svc.Sell(t.Context(), other.ID, gone.ID, day(5), types.MustNewQuantity("2"), nil, &price, types.ZeroMoney, "", nil))
	must(svc.Sell(t.Context(), acct.ID, gone.ID, day(6), types.MustNewQuantity("8"), nil, &price, types.ZeroMoney, "", nil))
	if err := a.services.Security.Hide(t.Context(), gone.ID); err != nil {
		t.Fatalf("hide: %v", err)
	}

	for _, typ := range []investment.TransactionType{
		investment.TransactionTypeBuy,
		investment.TransactionTypeReinvestDividend,
		investment.TransactionTypeDividend,
		investment.TransactionTypeFeeLiquidation,
		investment.TransactionTypeTransferShares,
		investment.TransactionTypeSell,
	} {
		t.Run(string(typ), func(t *testing.T) {
			rows, err := a.services.InvestmentValuation.ListTransactions(t.Context(), acct.ID, investment.TransactionFilter{Type: &typ, SecurityID: &gone.ID})
			if err != nil || len(rows) != 1 {
				t.Fatalf("rows = %d, %v; want 1", len(rows), err)
			}
			openInvEditDialog(t, a, acct, rows[0], typ)
			f := invEditSecurityField(t, a, typ)
			if got := f.SelectedOption(); got != "GONE - GONE Holdings (hidden)" {
				t.Errorf("Security = %q, want the row's hidden security", got)
			}
			savedID := saveInvEditDialog(t, a, typ)
			saved, err := a.services.InvestmentValuation.GetTransaction(t.Context(), savedID)
			if err != nil {
				t.Fatalf("load the saved row: %v", err)
			}
			if saved.SecurityID.ID != gone.ID {
				t.Errorf("the edit moved the %s to another security", typ)
			}
		})
	}

	t.Run("a new row lists no hidden security", func(t *testing.T) {
		a.investmentRegister.data = &investmentRegisterData{account: acct}
		a.investmentEditTxnID = types.NilID
		dispatchType(t, a, investment.TransactionTypeBuy)
		for _, opt := range a.buy.dlg.Fields()[1].Options {
			if strings.Contains(opt, "GONE") {
				t.Errorf("the new Buy dialog lists %q", opt)
			}
		}
	})
}

// invEditSecurityField gives the Security field of the open dialog of typ.
func invEditSecurityField(t *testing.T, a *App, typ investment.TransactionType) *dialog.Field {
	t.Helper()
	var d *dialog.Dialog
	switch typ {
	case investment.TransactionTypeBuy:
		d = a.buy.dlg
	case investment.TransactionTypeSell:
		d = a.sell.dlg
	case investment.TransactionTypeDividend, investment.TransactionTypeReinvestDividend:
		d = a.dividend.dlg
	case investment.TransactionTypeFeeLiquidation:
		d = a.feeLiquidation.dlg
	case investment.TransactionTypeTransferShares:
		d = a.transferShares.dlg
	}
	if d == nil {
		t.Fatalf("the %s dialog did not open", typ)
	}
	return d.Fields()[1]
}

// The service refuses an edit of a share transfer with a leg in a closed
// account. The destination picker lists only open accounts, so the edit
// dialog of a transfer to a closed account opened on another account, and its
// save could only fail. Enter now says why and opens nothing, from either leg.
func TestInvEditShareTransfer_ClosedOtherAccount(t *testing.T) {
	for _, closeSide := range []string{"destination", "source"} {
		t.Run(closeSide+" closed", func(t *testing.T) {
			a := newInvEditApp(t)
			src := newInvEditAccount(t, a, "Maple Brokerage", false)
			dst := newInvEditAccount(t, a, "Cedar IRA", false)
			sec := newInvEditSecurity(t, a, "CLSD")
			price := types.MustNewMoney("20.00")
			date := types.NewDate(2024, time.March, 1)
			if _, err := a.services.Investment.Buy(t.Context(), src.ID, sec.ID, date, types.MustNewQuantity("10"), nil, &price, types.ZeroMoney, ""); err != nil {
				t.Fatal(err)
			}
			res, err := a.services.Investment.TransferShares(t.Context(), src.ID, dst.ID, sec.ID, date, types.MustNewQuantity("4"), "", nil)
			if err != nil {
				t.Fatal(err)
			}
			closedAcct, openAcct, leg := dst, src, res.SourceTransaction
			if closeSide == "source" {
				closedAcct, openAcct, leg = src, dst, res.DestinationTransaction
			}
			closedAcct.Close(types.NewDate(2024, time.December, 31))
			if err := account.NewRepository(a.db).Update(t.Context(), closedAcct); err != nil {
				t.Fatalf("close the account: %v", err)
			}
			a.investmentRegister.data = &investmentRegisterData{account: openAcct}
			selectInvestmentRow(a, leg)
			a.handleInvestmentRegisterKeys(tea.KeyPressMsg{Code: tea.KeyEnter})
			if a.investmentTypeSelector != nil {
				t.Fatal("the edit selector opened for a transfer with a closed account")
			}
			wantNotice(t, a, closedAcct.Name+", is closed")
		})
	}
}

// The save of a Transfer Shares edit (UpdateTransferShares) edits a share
// transfer pair and refuses any other row with an internal error. The type
// selector now refuses before a dialog opens.
func TestInvEditRow_ToShareTransfer_Refused(t *testing.T) {
	a := newInvEditApp(t)
	acct := newInvEditAccount(t, a, "Maple Brokerage", false)
	newInvEditAccount(t, a, "Cedar IRA", false)
	sec := newInvEditSecurity(t, a, "TYPC")
	price := types.MustNewMoney("20.00")
	buy, err := a.services.Investment.Buy(t.Context(), acct.ID, sec.ID, types.NewDate(2024, time.March, 1), types.MustNewQuantity("10"), nil, &price, types.ZeroMoney, "")
	if err != nil {
		t.Fatal(err)
	}
	a.investmentRegister.data = &investmentRegisterData{account: acct, transactions: []*investment.Transaction{buy}}
	a.investmentEditTxnID = buy.ID
	if _, cmd := a.dispatchInvestmentTypeSelection(investmentTransactionTypeIndex(investment.TransactionTypeTransferShares)); cmd != nil {
		t.Error("the Transfer Shares dialog loads for a buy, and its save can only fail")
	}
	wantNotice(t, a, "cannot change to a share transfer")
}

// newInvEditLotLedger is an account that tracks lots with lots of two
// securities: X bought on Feb 1 and Mar 1 (5 shares each), and Y bought on
// Feb 1 (6 shares) and on Jun 1 (6 shares, after the dates the tests use).
func newInvEditLotLedger(t *testing.T) (a *App, acct, dst *account.Account, x, y *security.Security) {
	t.Helper()
	a = newInvEditApp(t)
	acct = newInvEditAccount(t, a, "Maple Brokerage", true)
	dst = newInvEditAccount(t, a, "Cedar IRA", true)
	x, y = newInvEditSecurity(t, a, "XLOT"), newInvEditSecurity(t, a, "YLOT")
	for _, b := range []struct {
		sec    *security.Security
		date   types.Date
		shares string
	}{
		{x, types.NewDate(2024, time.February, 1), "5"},
		{x, types.NewDate(2024, time.March, 1), "5"},
		{y, types.NewDate(2024, time.February, 1), "6"},
		{y, types.NewDate(2024, time.June, 1), "6"},
	} {
		price := types.MustNewMoney("10.00")
		if _, err := a.services.Investment.Buy(t.Context(), acct.ID, b.sec.ID, b.date, types.MustNewQuantity(b.shares), nil, &price, types.ZeroMoney, ""); err != nil {
			t.Fatal(err)
		}
	}
	return a, acct, dst, x, y
}

// invEditOpenShares gives the shares of each open lot of the security, by
// purchase date.
func invEditOpenShares(t *testing.T, a *App, acct *account.Account, sec *security.Security) string {
	t.Helper()
	lots, err := a.services.InvestmentValuation.ListOpenLots(t.Context(), acct.ID, sec.ID)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range lots {
		out = append(out, fmt.Sprintf("%s:%s", l.PurchaseDate.Time().Format("01-02"), l.Shares))
	}
	return strings.Join(out, " ")
}

// A new share transfer from an account that tracks lots showed no lot fields
// and sent no allocation, so the service refused it ("lot allocations required
// for lot-tracking account", verified): no share transfer from such an
// account could be made in the TUI. It now takes its shares FIFO from the lots
// that are open on its date, as a new sell does.
func TestInvEditNewShareTransfer_LotAccountTakesFIFO(t *testing.T) {
	a, acct, dst, x, _ := newInvEditLotLedger(t)
	a.investmentRegister.data = &investmentRegisterData{account: acct}
	a.investmentEditTxnID = types.NilID
	dispatchType(t, a, investment.TransactionTypeTransferShares)
	fields := a.transferShares.dlg.Fields()
	fields[0].Value = "04/01/2024"
	fields[1].SelectIndex(slices.Index(a.transferShares.securityIDs, x.ID))
	fields[2].SelectIndex(slices.Index(a.transferShares.accountIDs, dst.ID))
	fields[3].Value = "7"
	saveInvEditDialog(t, a, investment.TransactionTypeTransferShares)
	if got := invEditOpenShares(t, a, acct, x); got != "03-01:3" {
		t.Errorf("open lots of XLOT after the transfer = %q, want 03-01:3 (FIFO took 5 then 2)", got)
	}
	if got := invEditOpenShares(t, a, dst, x); got != "02-01:5 03-01:2" {
		t.Errorf("open lots of XLOT in the destination = %q, want 02-01:5 03-01:2", got)
	}
}

// The lot fields of an edit are for the row's own security. With another
// security picked, a value in a lot field is an error; with the lot fields
// empty, the row takes its shares FIFO from the lots of the other security
// that are open on its date, and the lots of the old security get their shares
// back.
func TestInvEditSell_AnotherSecurity(t *testing.T) {
	a, acct, _, x, y := newInvEditLotLedger(t)
	lots, err := a.services.InvestmentValuation.ListOpenLots(t.Context(), acct.ID, x.ID)
	if err != nil {
		t.Fatal(err)
	}
	price := types.MustNewMoney("12.00")
	sell, err := a.services.Investment.Sell(t.Context(), acct.ID, x.ID, types.NewDate(2024, time.April, 1), types.MustNewQuantity("4"), nil, &price, types.ZeroMoney, "",
		[]investment.SellLotAllocation{{LotID: lots[1].ID, Shares: types.MustNewQuantity("4")}})
	if err != nil {
		t.Fatal(err)
	}
	openInvEditDialog(t, a, acct, sell, investment.TransactionTypeSell)
	fields := a.sell.dlg.Fields()
	fields[1].SelectIndex(slices.Index(a.sell.securityIDs, y.ID))
	if _, cmd := a.submitSellDialog(); cmd != nil {
		t.Fatal("the sell saved with the lots of XLOT for a sale of YLOT")
	}
	if !strings.Contains(fields[1].Error, "lots below are of the row's own security") {
		t.Errorf("Security error = %q", fields[1].Error)
	}
	for _, f := range fields[3 : 3+len(a.sell.lots)] {
		f.Value = ""
	}
	saveInvEditDialog(t, a, investment.TransactionTypeSell)
	if got := invEditOpenShares(t, a, acct, x); got != "02-01:5 03-01:5" {
		t.Errorf("open lots of XLOT = %q, want both lots whole again", got)
	}
	if got := invEditOpenShares(t, a, acct, y); got != "02-01:2 06-01:6" {
		t.Errorf("open lots of YLOT = %q, want 4 taken from the lot open on the date", got)
	}
}

// The type selector can turn a buy into a sell. When the buy opened the only
// lot of its security, the edit has no lot to sell from once it reverses the
// buy. The form must say so and not save: a FIFO from the lots open now took
// the buy's own lot, which the edit deletes.
func TestInvEditBuyToSell_NoLotAfterTheReversal(t *testing.T) {
	a := newInvEditApp(t)
	acct := newInvEditAccount(t, a, "Maple Brokerage", true)
	sec := newInvEditSecurity(t, a, "ONLY")
	price := types.MustNewMoney("10.00")
	buy, err := a.services.Investment.Buy(t.Context(), acct.ID, sec.ID, types.NewDate(2024, time.March, 1), types.MustNewQuantity("5"), nil, &price, types.ZeroMoney, "")
	if err != nil {
		t.Fatal(err)
	}
	openInvEditDialog(t, a, acct, buy, investment.TransactionTypeSell)
	if n := len(a.sell.lots); n != 0 {
		t.Fatalf("the sell form shows %d lots, want none once the buy is reversed", n)
	}
	if _, cmd := a.submitSellDialog(); cmd != nil {
		t.Fatal("the sell saved with no lot to take its shares from")
	}
	if got := a.sell.dlg.Fields()[2].Error; !strings.Contains(got, "Only 0 shares available in the open lots") {
		t.Errorf("Shares error = %q, want that no shares are available", got)
	}
}

// The Currency picker of the security form listed 7 codes. The edit form of a
// security in another code (the CLI takes any ISO 4217 code) opened on USD,
// and Save changed the currency of the security to USD (verified). The form
// now lists the security's own code, and finds a code without case.
func TestInvEditSecurityCurrency_KeepsAnUnlistedCode(t *testing.T) {
	for current, want := range map[string]string{"SEK": "SEK", "eur": "EUR", "JPY": "JPY", "USD": "USD", "nzd": "nzd", "": "USD"} {
		opts, idx := securityCurrencyOptions(current)
		if opts[idx] != want {
			t.Errorf("securityCurrencyOptions(%q) selects %q, want %q", current, opts[idx], want)
		}
	}
	if opts, idx := securityCurrencyOptions("USD"); len(opts) != len(commonSecurityCurrencies) || idx != 0 {
		t.Errorf("securityCurrencyOptions(USD) = %v, %d; want the common codes and USD", opts, idx)
	}

	a := newInvEditApp(t)
	sec := security.NewSecurity("KRNA", "Krona Fund", security.TypeMutualFund)
	sec.Currency = "SEK"
	if err := a.services.Security.Create(t.Context(), sec); err != nil {
		t.Fatal(err)
	}
	a.openEditSecurity(sec)
	_, cmd := a.submitSecurityDialog()
	if cmd == nil {
		t.Fatal("the security form did not save")
	}
	if msg, ok := savedReply(cmd()).(securityUpdatedMsg); !ok {
		t.Fatalf("save gave %#v", msg)
	}
	saved, err := a.services.Security.GetByID(t.Context(), sec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Currency != "SEK" {
		t.Errorf("currency after a save with no change = %q, want SEK", saved.Currency)
	}
}

// From the owner's decision (HIGH-42): the TUI and the CLI share the lot
// rules of the service. A new sell names no lot, and the service takes the
// shares FIFO; with more shares than the lots open on its date hold, the form
// says so on the Shares field and does not save, as the form closes before
// the save. An edit with every lot field empty names no lot too, and keeps
// the row's own lots as far as they go, as `investment edit` with no --lot
// does: they gave "Lot allocations total 0". An edit that changes the shares
// and keeps the lot fields as they were filled is still refused: the fields
// are lots that the user names.
func TestInvEditLots_ServiceRule(t *testing.T) {
	t.Run("new sell", func(t *testing.T) {
		a, acct, _, x, _ := newInvEditLotLedger(t)
		a.investmentRegister.data = &investmentRegisterData{account: acct}
		a.investmentEditTxnID = types.NilID
		dispatchType(t, a, investment.TransactionTypeSell)
		fields := a.sell.dlg.Fields()
		fields[0].Value = "04/01/2024"
		fields[1].SelectIndex(slices.Index(a.sell.securityIDs, x.ID))
		fields[2].Value = "11"
		fields[4].Value = "12.00"
		if _, cmd := a.submitSellDialog(); cmd != nil {
			t.Fatal("a sell of 11 shares saved, with 10 shares in the open lots")
		}
		if got := fields[2].Error; got != "Only 10 shares available in the open lots" {
			t.Errorf("Shares error = %q", got)
		}
		fields[0].Value = "02/15/2024"
		fields[2].Value = "6"
		if _, cmd := a.submitSellDialog(); cmd != nil {
			t.Fatal("a sell of 6 shares saved on a date when one lot of 5 shares was open")
		}
		if got := fields[2].Error; got != "Only 5 shares available in the open lots" {
			t.Errorf("Shares error = %q", got)
		}
		fields[0].Value = "04/01/2024"
		fields[2].Value = "7"
		saveInvEditDialog(t, a, investment.TransactionTypeSell)
		if got := invEditOpenShares(t, a, acct, x); got != "03-01:3" {
			t.Errorf("open lots of XLOT = %q, want 03-01:3 (FIFO took 5 then 2)", got)
		}
	})

	t.Run("edit with the lot fields empty", func(t *testing.T) {
		a, acct, _, x, _ := newInvEditLotLedger(t)
		lots, err := a.services.InvestmentValuation.ListOpenLots(t.Context(), acct.ID, x.ID)
		if err != nil {
			t.Fatal(err)
		}
		price := types.MustNewMoney("12.00")
		sale, err := a.services.Investment.Sell(t.Context(), acct.ID, x.ID, types.NewDate(2024, time.April, 1), types.MustNewQuantity("7"), nil, &price, types.ZeroMoney, "",
			[]investment.SellLotAllocation{{LotID: lots[0].ID, Shares: types.MustNewQuantity("3")}, {LotID: lots[1].ID, Shares: types.MustNewQuantity("4")}})
		if err != nil {
			t.Fatal(err)
		}
		openInvEditDialog(t, a, acct, sale, investment.TransactionTypeSell)
		fields := a.sell.dlg.Fields()
		fields[2].Value = "5"
		if _, cmd := a.submitSellDialog(); cmd != nil {
			t.Fatal("the edit saved with lots of 7 shares for a sale of 5")
		}
		if got := fields[2].Error; got != "Lot allocations total 7, need 5" {
			t.Errorf("Shares error = %q", got)
		}
		for _, f := range fields[3 : 3+len(a.sell.lots)] {
			f.Value = ""
		}
		// The lots of the edit are those that are open once the row is
		// reversed, of every date: on 02/15 only the lot of 02-01 is open.
		date := fields[0].Value
		fields[0].Value = "02/15/2024"
		fields[2].Value = "6"
		if _, cmd := a.submitSellDialog(); cmd != nil {
			t.Fatal("the edit saved 6 shares on a date when one lot of 5 shares was open")
		}
		if got := fields[2].Error; got != "Only 5 shares available in the open lots" {
			t.Errorf("Shares error = %q", got)
		}
		fields[0].Value = date
		fields[2].Value = "5"
		saveInvEditDialog(t, a, investment.TransactionTypeSell)
		if got := invEditOpenShares(t, a, acct, x); got != "02-01:2 03-01:3" {
			t.Errorf("open lots of XLOT = %q, want 02-01:2 03-01:3 (3 from the oldest lot of the sale, then 2 from the next)", got)
		}
	})
}

// From the PR review (HIGH-42): an edit with the lot fields empty counted the
// shares of each of the row's lots that was bought on or before its date. A
// lot that a share transfer (or a merger or spin-off) opened keeps the
// purchase date of the shares, but the account has it only from the date of
// that row, as the service rules say (ListOpenOn, lotOpenedOn). So an edit
// moved before the transfer counted the lot, closed the form, and the save
// failed. The form now uses the date on which the lot opened in the account.
func TestInvEditLots_TransferredLotOpensOnItsTransfer(t *testing.T) {
	a, acct, dst, x, _ := newInvEditLotLedger(t)
	lots, err := a.services.InvestmentValuation.ListOpenLots(t.Context(), acct.ID, x.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.services.Investment.TransferShares(t.Context(), acct.ID, dst.ID, x.ID, types.NewDate(2024, time.March, 15), types.MustNewQuantity("4"), "",
		[]investment.SellLotAllocation{{LotID: lots[0].ID, Shares: types.MustNewQuantity("4")}}); err != nil {
		t.Fatal(err)
	}
	received, err := a.services.InvestmentValuation.ListOpenLots(t.Context(), dst.ID, x.ID)
	if err != nil || len(received) != 1 || received[0].PurchaseDate != types.NewDate(2024, time.February, 1) {
		t.Fatalf("lots of %s = %v, %v; want one lot bought on 02-01", dst.Name, received, err)
	}
	price := types.MustNewMoney("12.00")
	sale, err := a.services.Investment.Sell(t.Context(), dst.ID, x.ID, types.NewDate(2024, time.April, 1), types.MustNewQuantity("3"), nil, &price, types.ZeroMoney, "",
		[]investment.SellLotAllocation{{LotID: received[0].ID, Shares: types.MustNewQuantity("3")}})
	if err != nil {
		t.Fatal(err)
	}

	openInvEditDialog(t, a, dst, sale, investment.TransactionTypeSell)
	fields := a.sell.dlg.Fields()
	for _, f := range fields[3 : 3+len(a.sell.lots)] {
		f.Value = ""
	}
	date := fields[0].Value
	fields[0].Value = "03/01/2024"
	if _, cmd := a.submitSellDialog(); cmd != nil {
		t.Fatal("the edit saved on 03/01 a sale from a lot that the account received on 03/15")
	}
	if got := fields[2].Error; got != "Only 0 shares available in the open lots" {
		t.Errorf("Shares error = %q", got)
	}
	fields[0].Value = date
	saveInvEditDialog(t, a, investment.TransactionTypeSell)
	if got := invEditOpenShares(t, a, dst, x); got != "02-01:1" {
		t.Errorf("open lots of XLOT in %s = %q, want 02-01:1 (the sale keeps its lot)", dst.Name, got)
	}
}

// From the PR review (HIGH-42): a lot field with a spelling of zero names no
// shares; text that does not parse names shares, so that the form shows its
// error. "0.0" and "0.00" were lots named.
func TestLotFieldSet_ZeroSpellings(t *testing.T) {
	for v, want := range map[string]bool{
		"": false, "  ": false, "0": false, "0.0": false, "0.00": false, " 0.000 ": false, "-0": false, "+0.0": false,
		"1": true, "0.5": true, "0.00000001": true, "abc": true, "0,5": true, "-1": true,
	} {
		if got := lotFieldSet(&dialog.Field{Value: v}); got != want {
			t.Errorf("lotFieldSet(%q) = %t, want %t", v, got, want)
		}
	}
}
