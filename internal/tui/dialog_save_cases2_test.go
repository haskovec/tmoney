package tui

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/transferlink"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

// The cases of savedDialogs for the investment dialogs, the corporate actions,
// securities and prices, the reconciliation, the import and Link Transfers.
// All names and amounts are fictional.

var (
	holdingDate = types.MustParseDate("2024-01-02")
	actionDate  = types.MustParseDate("2024-06-03")
)

// fillIn puts values in the fields of d with these labels.
func fillIn(t *testing.T, d *dialog.Dialog, values map[string]string) {
	t.Helper()
	for label, value := range values {
		f := fieldOf(t, d, label)
		f.Value = value
		if f.Type != dialog.FieldDate {
			f.MoveCursorEnd()
		}
	}
}

// hold gives the first investment account 10 shares of the security.
func hold(t *testing.T, f *raceFixture) *investment.Transaction {
	t.Helper()
	total := types.MustNewMoney("100.00")
	txn, err := f.app.services.Investment.Buy(t.Context(), f.invest.ID, f.sec.ID, holdingDate, types.MustNewQuantity("10"),
		&total, nil, types.ZeroMoney, "")
	if err != nil {
		t.Fatal(err)
	}
	return txn
}

// openInvestment opens the new dialog that loadedDialogs calls name, over a
// holding, and fills it in.
func openInvestment(name string, values map[string]string) func(t *testing.T, f *raceFixture) {
	return func(t *testing.T, f *raceFixture) {
		t.Helper()
		hold(t, f)
		openLoaded(name)(t, f)
		fillIn(t, f.app.frontmostModal().modal.(interface{ Dialog() *dialog.Dialog }).Dialog(), values)
	}
}

// openInvestmentEdit opens the edit of txn from the register, with the type
// that the selector shows.
func openInvestmentEdit(t *testing.T, f *raceFixture, txn *investment.Transaction) {
	t.Helper()
	a := f.app
	a.investmentRegister.pendingSelectID = txn.ID
	runCmd(t, a, a.reloadInvestmentRegisterCmd(), 1)
	pressKey(a, enterKey())
	if a.investmentEditTxnID != txn.ID {
		t.Fatal("Enter did not open the type selector for the row")
	}
	focusPrimary(t, a.investmentTypeSelector)
	if load := pressKey(a, enterKey()); load != nil {
		a.Update(reply(t, load))
	}
}

// openCashOperation opens the new dialog of a cash operation.
func openCashOperation(typ investment.TransactionType) func(t *testing.T, f *raceFixture) {
	return func(t *testing.T, f *raceFixture) {
		t.Helper()
		pressRune(f.app, 'n')
		f.app.investmentTypeSelector.Fields()[0].SelectedIndex =
			slices.Index(investmentTransactionTypeOptions(), typ.DisplayName())
		focusPrimary(t, f.app.investmentTypeSelector)
		pressKey(f.app, enterKey())
		fillIn(t, f.app.cashOperation.dlg, map[string]string{"Date": "06/03/2024", "Amount": "5.00"})
	}
}

// secondSecurity returns the second fictional security, and makes it when it
// is not there.
func secondSecurity(t *testing.T, f *raceFixture) *security.Security {
	t.Helper()
	if sec, err := f.app.services.Security.GetByTicker(t.Context(), "SPUN", "USD"); err == nil {
		return sec
	}
	sec := security.NewSecurity("SPUN", "Fictional Spun Fund", security.TypeETF)
	if err := f.app.services.Security.Create(t.Context(), sec); err != nil {
		t.Fatal(err)
	}
	return sec
}

// pickSecurity selects the security id in the field with label.
func pickSecurity(t *testing.T, d *dialog.Dialog, label string, ids []types.ID, id types.ID) {
	t.Helper()
	i := slices.Index(ids, id)
	if i < 0 {
		t.Fatalf("%s does not list the security", label)
	}
	fieldOf(t, d, label).SelectedIndex = i
}

// refusedWhen returns d with a refuse and an accept (see savedDialog) that call
// set. shows is a part of the error.
func refusedWhen(d savedDialog, shows string, set func(t *testing.T, a *App, bad bool)) savedDialog {
	d.shows = shows
	d.refuse = func(t *testing.T, f *raceFixture) { t.Helper(); set(t, f.app, true) }
	d.accept = func(t *testing.T, f *raceFixture) { t.Helper(); set(t, f.app, false) }
	return d
}

// setDate gives a set that puts the date refused in the field label for a save
// that the service refuses, and good for one that it takes. It does nothing
// when the dialog is closed.
func setDate(d func(a *App) *dialog.Dialog, label, refused, good string) func(t *testing.T, a *App, bad bool) {
	return func(t *testing.T, a *App, bad bool) {
		t.Helper()
		if d(a) == nil {
			return
		}
		f := fieldOf(t, d(a), label)
		if f.Value = good; bad {
			f.Value = refused
		}
	}
}

func openMerger(t *testing.T, f *raceFixture) {
	t.Helper()
	target := secondSecurity(t, f)
	hold(t, f)
	openLoaded("merger")(t, f)
	m := &f.app.merger
	pickSecurity(t, m.dlg, "Source Security", m.securityIDs, f.sec.ID)
	pickSecurity(t, m.dlg, "Target Security", m.securityIDs, target.ID)
	fillIn(t, m.dlg, map[string]string{"Date": "06/03/2024", "Exchange Ratio": "2"})
}

// confirmMerger lands the load of the confirmation and answers Merge.
func confirmMerger(t *testing.T, a *App, load tea.Cmd) tea.Cmd {
	t.Helper()
	if got := frontName(a); got != "merger" {
		t.Fatalf("the modal in front during the load is %q, want merger", got)
	}
	a.Update(goodReply(t, load))
	if got := frontName(a); got != "mergerConfirm" {
		t.Fatalf("the modal in front after the load is %q, want mergerConfirm", got)
	}
	return pressKey(a, enterKey())
}

// openPriceDialog opens the dialog of a new price, or of the stored price.
func openPriceDialog(edit bool) func(t *testing.T, f *raceFixture) {
	return func(t *testing.T, f *raceFixture) {
		t.Helper()
		a := f.app
		for _, date := range []types.Date{holdingDate, actionDate} {
			if _, err := a.services.Price.GetBySecurityAndDate(t.Context(), f.sec.ID, date); err != nil {
				if err := a.services.Price.AddPrice(t.Context(), price.NewPrice(f.sec.ID, date, types.MustNewMoney("10.00"), price.SourceManual)); err != nil {
					t.Fatal(err)
				}
			}
		}
		runCmd(t, a, a.prices.loadForSecurity(a.priceDeps(), f.sec), 1)
		if !edit {
			pressRune(a, 'n')
			fillIn(t, a.price.dlg, map[string]string{"Date": "2024-07-01", "Price": "12.00"})
			return
		}
		pressKey(a, enterKey()) // the newest price, of actionDate
		if a.price.mode != priceDialogModeEdit {
			t.Fatal("Enter opened no edit of a price")
		}
	}
}

func openPriceImport(t *testing.T, f *raceFixture) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "prices.csv")
	if err := os.WriteFile(path, []byte("ticker,date,price\nFICT,2024-07-01,12.00\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runCmd(t, f.app, f.app.prices.loadForSecurity(f.app.priceDeps(), f.sec), 1)
	pressRune(f.app, 'i')
	fillIn(t, f.app.priceImportDialog, map[string]string{"CSV File": path})
}

// openImportConfirm opens the last step of an import of csv.
func openImportConfirm(csv string) func(t *testing.T, f *raceFixture) {
	return func(t *testing.T, f *raceFixture) {
		t.Helper()
		openImportOptions(t, f.app, csv)
		f.app.Update(reply(t, pressKey(f.app, enterKey())))
		if f.app.importer.state.step != importStepConfirm {
			t.Fatal("the import did not get to its last step")
		}
	}
}

// setSQL gives a set that runs refused for a save that must fail, and good for
// one that works.
func setSQL(refused, good string) func(t *testing.T, a *App, bad bool) {
	return func(t *testing.T, a *App, bad bool) {
		t.Helper()
		query := good
		if bad {
			query = refused
		}
		if _, err := a.db.Conn().ExecContext(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
}

// refusingLinker is the linker of the App, which refuses the first refuse links.
type refusingLinker struct {
	transferlink.Linker
	refuse int
}

func (l *refusingLinker) LinkExisting(ctx context.Context, from, to types.ID) (types.ID, error) {
	if l.refuse > 0 {
		l.refuse--
		return types.NilID, errFictionalRefusal
	}
	return l.Linker.LinkExisting(ctx, from, to)
}

// refuseLinks makes the next n links of a that Link Transfers asks for fail.
func refuseLinks(a *App, n int) {
	a.services.TransferLink = transferlink.NewService(
		transaction.NewRepository(a.db), &refusingLinker{Linker: a.services.Transfer, refuse: n},
		transaction.NewSplitRepository(a.db), account.NewRepository(a.db), category.NewRepository(a.db))
}

func savedDialogs2() []savedDialog {
	memo := func(d func(a *App) *dialog.Dialog) func(a *App) *dialog.Field {
		return func(a *App) *dialog.Field { return d(a).FieldByLabel("Memo") }
	}
	trade := map[string]string{"Date": "06/03/2024", "Shares": "1", "Total": "12.00"}
	cash := memo(func(a *App) *dialog.Dialog { return a.cashOperation.dlg })
	buy := memo(func(a *App) *dialog.Dialog { return a.buy.dlg })
	ticker := func(a *App) *dialog.Field { return a.security.dlg.FieldByLabel("Ticker") }
	renamed := setSQL("UPDATE securities SET ticker = 'GONE'", "UPDATE securities SET ticker = 'FICT'")
	opening := setSQL("UPDATE accounts SET opening_date = DATE '2025-01-01'",
		"UPDATE accounts SET opening_date = DATE '2020-01-01'")
	out := []savedDialog{
		{
			name: "buy", want: "buy", view: ViewInvestmentRegister, adds: 2, // and a price
			open: openInvestment("buy", trade), text: buy,
		},
		{
			name: "edit buy", want: "buy", view: ViewInvestmentRegister,
			open: func(t *testing.T, f *raceFixture) { openInvestmentEdit(t, f, hold(t, f)) }, text: buy,
		},
		{
			name: "sell", want: "sell", view: ViewInvestmentRegister, adds: 2,
			open: openInvestment("sell", trade),
			text: memo(func(a *App) *dialog.Dialog { return a.sell.dlg }),
		},
		{
			name: "dividend", want: "dividend", view: ViewInvestmentRegister, adds: 1,
			open: openInvestment("dividend", map[string]string{"Date": "06/03/2024", "Amount": "3.00"}),
			text: memo(func(a *App) *dialog.Dialog { return a.dividend.dlg }),
		},
		{
			name: "reinvested dividend", want: "dividend", view: ViewInvestmentRegister, adds: 1,
			open: openInvestment("reinvested dividend", trade),
			text: memo(func(a *App) *dialog.Dialog { return a.dividend.dlg }),
		},
		{
			name: "fee liquidation", want: "feeLiquidation", view: ViewInvestmentRegister, adds: 1,
			open: openInvestment("fee liquidation", trade),
			text: memo(func(a *App) *dialog.Dialog { return a.feeLiquidation.dlg }),
		},
		{
			name: "transfer shares", want: "transferShares", view: ViewInvestmentRegister, adds: 2,
			open: openInvestment("transfer shares", map[string]string{"Date": "06/03/2024", "Shares": "1"}),
			text: memo(func(a *App) *dialog.Dialog { return a.transferShares.dlg }),
		},
		{
			name: "edit deposit", want: "cashOperation", view: ViewInvestmentRegister, text: cash,
			open: func(t *testing.T, f *raceFixture) {
				txn, err := f.app.services.Investment.Deposit(t.Context(), f.invest.ID, actionDate, types.MustNewMoney("5.00"), "")
				if err != nil {
					t.Fatal(err)
				}
				openInvestmentEdit(t, f, txn)
			},
		},
		refusedWhen(savedDialog{
			name: "stock split", want: "stockSplit", view: ViewSecurities, adds: 1,
			open: func(t *testing.T, f *raceFixture) {
				// A split dated before the sale of a lot is refused.
				hold(t, f)
				total := types.MustNewMoney("12.00")
				if _, err := f.app.services.Investment.Sell(t.Context(), f.invest.ID, f.sec.ID, actionDate, types.MustNewQuantity("1"),
					&total, nil, types.ZeroMoney, "", nil); err != nil {
					t.Fatal(err)
				}
				openLoaded("stock split")(t, f)
				s := &f.app.stockSplit
				pickSecurity(t, s.dlg, "Security", s.securityIDs, f.sec.ID)
				fillIn(t, s.dlg, map[string]string{"Date": "07/01/2024", "Ratio": "2:1"})
			},
		}, "split", setDate(func(a *App) *dialog.Dialog { return a.stockSplit.dlg }, "Date", "03/01/2024", "07/01/2024")),
		refusedWhen(savedDialog{
			name: "spin-off", want: "spinOff", view: ViewSecurities, adds: 3, // the row, the price and the action

			open: func(t *testing.T, f *raceFixture) {
				spun := secondSecurity(t, f)
				hold(t, f)
				openLoaded("spin-off")(t, f)
				s := &f.app.spinOff
				pickSecurity(t, s.dlg, "Parent Security", s.securityIDs, f.sec.ID)
				pickSecurity(t, s.dlg, "Spin-Off Security", s.securityIDs, spun.ID)
				fillIn(t, s.dlg, map[string]string{
					"Date": "06/03/2024", "Resulting Shares": "5", "Parent Allocation %": "80", "Spin-Off Price": "4.00",
				})
			},
		}, "no shares", setDate(func(a *App) *dialog.Dialog { return a.spinOff.dlg }, "Date", "03/01/2023", "06/03/2024")),
		refusedWhen(savedDialog{
			name: "merger", want: "merger", view: ViewSecurities, adds: 2, // the exchange and the action
			open: openMerger, next: confirmMerger,
		}, "merger", setDate(func(a *App) *dialog.Dialog { return a.merger.dlg }, "Date", "03/01/2023", "06/03/2024")),
		{
			name: "new security", want: "security", view: ViewSecurities, adds: 1, text: ticker,
			open: func(t *testing.T, f *raceFixture) {
				pressRune(f.app, 'n')
				fillIn(t, f.app.security.dlg, map[string]string{"Ticker": "NOVA", "Name": "Fictional Nova"})
			},
		},
		{
			name: "edit security", want: "security", view: ViewSecurities, text: ticker,
			open: func(_ *testing.T, f *raceFixture) { pressKey(f.app, enterKey()) },
		},
		refusedWhen(savedDialog{
			name: "new price", want: "price", view: ViewPrices, adds: 1, open: openPriceDialog(false),
		}, "exists", setDate(func(a *App) *dialog.Dialog { return a.price.dlg }, "Date", "2024-01-02", "2024-07-01")),
		refusedWhen(savedDialog{
			name: "edit price", want: "price", view: ViewPrices, open: openPriceDialog(true),
		}, "exists", setDate(func(a *App) *dialog.Dialog { return a.price.dlg }, "Date", "2024-01-02", "2024-07-01")),
		refusedWhen(savedDialog{
			name: "price import", want: "priceImport", view: ViewPrices, adds: 1,
			open: openPriceImport,
		}, "unknown ticker", renamed),
		refusedWhen(savedDialog{
			// The new session replaces the one of the fixture.
			name: "start reconciliation", want: "reconciliation", view: ViewRegister,
			open: func(t *testing.T, f *raceFixture) {
				pickMenu(t, f.app, widget.MenuActionReconcileAccount)
				closeMenu(f.app)
				fillIn(t, f.app.reconDialog, map[string]string{"Statement Date": "06/03/2024", "Statement Balance": "0"})
			},
		}, "future", setDate(func(a *App) *dialog.Dialog { return a.reconDialog }, "Statement Date", "01/01/2099", "06/03/2024")),
		refusedWhen(savedDialog{
			name: "import", want: "import", view: ViewRegister, adds: 1,
			open: openImportConfirm("Date,Amount,Payee\n2024-03-01,-5.00,Fictional Coffee\n"),
		}, "row 2", opening),
		refusedWhen(savedDialog{
			name: "link transfers", want: "linkTransfers", view: ViewRegister,
			open: openLoaded("link transfers"),
		}, "link Cedar Fictional", func(_ *testing.T, a *App, bad bool) {
			n := 0
			if bad {
				n = 1
			}
			refuseLinks(a, n)
		}),
	}
	for _, typ := range []investment.TransactionType{
		investment.TransactionTypeDeposit, investment.TransactionTypeWithdrawal,
		investment.TransactionTypeFee, investment.TransactionTypeInterest,
	} {
		out = append(out, savedDialog{
			name: "cash " + typ.DisplayName(), want: "cashOperation", view: ViewInvestmentRegister, adds: 1,
			open: openCashOperation(typ), text: cash,
		})
	}
	return out
}
