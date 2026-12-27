package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

// Page Down on a terminal less than 10 rows high does not move the cursor up,
// and Page Up does not move it down.
func TestCorporateActions_PageKeysOnAShortTerminal(t *testing.T) {
	a := corporateActionsApp(t)
	a.corporateActions.data = &corporateActionViewData{}
	a.corporateActions.table = widget.NewTable([]widget.Column{{Header: "Date", Width: 10}})
	a.corporateActions.table.SetRows([][]string{{"1"}, {"2"}, {"3"}, {"4"}, {"5"}})
	for height := range 12 {
		a.height = height
		a.corporateActions.table.SetCursor(2)
		a.handleCorporateActionViewKeys(tea.KeyPressMsg{Code: tea.KeyPgDown})
		if got := a.corporateActions.table.Cursor(); got <= 2 {
			t.Errorf("height %d: Page Down moved the cursor from 2 to %d", height, got)
		}
		a.corporateActions.table.SetCursor(2)
		a.handleCorporateActionViewKeys(tea.KeyPressMsg{Code: tea.KeyPgUp})
		if got := a.corporateActions.table.Cursor(); got >= 2 {
			t.Errorf("height %d: Page Up moved the cursor from 2 to %d", height, got)
		}
	}
}

// addTestAccount puts an account on file and shows it in the sidebar, selected.
func addTestAccount(t *testing.T, a *App, name string, typ account.Type) *account.Account {
	t.Helper()
	acct := account.NewAccount(name, typ, "USD", types.MustNewMoney("100.00"), types.MustParseDate("2020-01-01"))
	if err := a.services.Account.Create(t.Context(), acct); err != nil {
		t.Fatal(err)
	}
	runCmd(t, a, a.loadSidebarData(), 1)
	if !a.sidebar.SetCursorToAccount(acct.ID) || !a.sidebar.Select() {
		t.Fatalf("%s is not in the sidebar", name)
	}
	return acct
}

// Reports > Dashboard and the R key read the file again, as the D key does.
func TestNavigation_ReadsTheDataAgain(t *testing.T) {
	a := NewApp(dbtest.New(t), nil)
	a.width, a.height = 120, 40
	addTestAccount(t, a, "Checking", account.TypeChecking)

	_, cmd := a.handleMenuAction(widget.MenuActionDashboard, "")
	if cmd == nil {
		t.Fatal("Reports > Dashboard loads nothing")
	}
	runCmd(t, a, cmd, 1)
	if a.dashboard.data == nil {
		t.Error("Reports > Dashboard did not load the dashboard")
	}

	reports := a.keys.Reports.Keys()[0]
	reportsKey := tea.KeyPressMsg{Code: rune(reports[0]), Text: reports}
	_, cmd = a.Update(reportsKey)
	runCmd(t, a, cmd, 1)
	if a.reports.data == nil {
		t.Fatal("the Reports key loaded no report")
	}
	before := a.reports.data
	a.switchView(ViewDashboard)
	_, cmd = a.Update(reportsKey)
	runCmd(t, a, cmd, 1)
	if a.reports.data == before {
		t.Error("the Reports key showed the report of the first visit again")
	}
}

// A saved rename shows in the view on screen, for each view of an investment
// account and not only for the register.
func TestAccountSave_ReloadsTheViewOnScreen(t *testing.T) {
	for _, tc := range []struct {
		view View
		open func(*App, types.ID) tea.Cmd
		name func(*App) string
	}{
		{ViewInvestmentRegister,
			func(a *App, id types.ID) tea.Cmd { return a.investmentRegister.load(a.investmentRegisterDeps(), id) },
			func(a *App) string { return a.investmentRegister.data.account.Name }},
		{ViewPortfolio,
			func(a *App, id types.ID) tea.Cmd { return a.portfolio.load(a.portfolioDeps(), id) },
			func(a *App) string { return a.portfolio.data.account.Name }},
	} {
		t.Run(tc.view.String(), func(t *testing.T) {
			a := NewApp(dbtest.New(t), nil)
			a.width, a.height = 120, 40
			acct := addTestAccount(t, a, "Northwind Brokerage", account.TypeInvestment)
			a.switchView(tc.view)
			runCmd(t, a, tc.open(a, acct.ID), 1)

			fresh, err := a.services.Account.GetByID(t.Context(), acct.ID)
			if err != nil {
				t.Fatal(err)
			}
			fresh.Name = "Contoso Brokerage"
			if err := a.services.Account.Update(t.Context(), fresh); err != nil {
				t.Fatal(err)
			}
			_, cmd := a.Update(accountDialogSavedMsg{fileOf: a.fileOfOpen()})
			runCmd(t, a, cmd, 1)
			if got := tc.name(a); got != "Contoso Brokerage" {
				t.Errorf("the view shows %q after the rename", got)
			}
		})
	}
}

// A new loan changes the report on screen too.
func TestLoanSave_ReloadsTheReportOnScreen(t *testing.T) {
	noToastWait(t)
	a := NewApp(dbtest.New(t), nil)
	a.width, a.height = 120, 40
	_, cmd := a.handleMenuAction(widget.MenuActionNetWorth, "")
	runCmd(t, a, cmd, 1)
	before := a.reports.data
	runCmd(t, a, a.afterLoanWizardSave(false), 1)
	if before == nil || a.reports.data == before {
		t.Error("the net worth report on screen was not read again")
	}
}

func TestLoanSave_ToastSaysWhatWasDone(t *testing.T) {
	for edited, want := range map[bool]string{false: "Loan created.", true: "Loan updated."} {
		a := NewApp(dbtest.New(t), nil)
		a.width, a.height = 120, 40
		a.Update(loanWizardSavedMsg{edited: edited, fileOf: a.fileOfOpen()})
		if got := a.renderStatusBar(); !strings.Contains(got, want) {
			t.Errorf("edited = %v: the status bar does not say %q: %q", edited, want, got)
		}
	}
}

// The search of the Securities view, kept or still being typed, survives a
// reload, and the table still shows only the found securities.
func TestSecurities_ReloadKeepsTheSearch(t *testing.T) {
	a, _ := newAppWithSecurities(t, "ONE", "TWO", "TOW")
	a.width, a.height = 120, 40
	a.switchView(ViewSecurities)
	runCmd(t, a, a.loadSecurityViewData(), 1)

	press(a, typed("/tw")...)
	runCmd(t, a, a.loadSecurityViewData(), 1)
	if d := a.securities.data; !d.searching || d.searchQuery != "tw" {
		t.Fatalf("after a reload: searching = %v, query = %q", d.searching, d.searchQuery)
	}
	press(a, tea.KeyPressMsg{Code: tea.KeyEnter})
	runCmd(t, a, a.loadSecurityViewData(), 1)
	if d := a.securities.data; d.searching || d.searchQuery != "tw" {
		t.Errorf("after Enter and a reload: searching = %v, query = %q", d.searching, d.searchQuery)
	}
	if got := a.securities.table.RowCount(); got != 1 {
		t.Errorf("the table shows %d rows, want the 1 found security", got)
	}
}

// Leaving the view ends the entry of a search, so the view does not come back
// taking every key as search text.
func TestSearchEntry_EndsWhenTheViewIsLeft(t *testing.T) {
	a, _ := newAppWithSecurities(t, "ONE", "TWO")
	a.width, a.height = 120, 40
	a.switchView(ViewSecurities)
	runCmd(t, a, a.loadSecurityViewData(), 1)
	press(a, typed("/tw")...)
	a.switchView(ViewPrices)
	if d := a.securities.data; d.searching || d.searchQuery != "tw" {
		t.Errorf("Securities: searching = %v, query = %q; want the entry ended and the search kept", d.searching, d.searchQuery)
	}

	runCmd(t, a, a.prices.load(a.priceDeps()), 1)
	press(a, typed("/on")...)
	a.switchView(ViewDashboard)
	if d := a.prices.data; d.searching || d.searchQuery != "" {
		t.Errorf("Prices: searching = %v, query = %q; want no search", d.searching, d.searchQuery)
	}
}

// A security that the kept search leaves out still shows when it was just
// added; one that the search finds keeps the search.
func TestSecurities_AddedSecurityShowsUnderASearch(t *testing.T) {
	for ticker, wantQuery := range map[string]string{"NEW": "", "TWIN": "tw"} {
		a, _ := newAppWithSecurities(t, "ONE", "TWO")
		a.width, a.height = 120, 40
		a.switchView(ViewSecurities)
		runCmd(t, a, a.loadSecurityViewData(), 1)
		press(a, append(typed("/tw"), tea.KeyPressMsg{Code: tea.KeyEnter})...)

		sec := security.NewSecurity(ticker, "Fictional "+ticker, security.TypeStock)
		if err := a.services.Security.Create(t.Context(), sec); err != nil {
			t.Fatal(err)
		}
		_, cmd := a.Update(securityAddedMsg{id: sec.ID, fileOf: a.fileOfOpen()})
		runCmd(t, a, cmd, 1)
		if got := a.selectedSecurity(); got == nil || got.ID != sec.ID {
			t.Errorf("%s: the added security is not selected", ticker)
		}
		if got := a.securities.data.searchQuery; got != wantQuery {
			t.Errorf("%s: query = %q, want %q", ticker, got, wantQuery)
		}
	}
}

// The reload at the end of a price refresh keeps the text that the user types
// in the search of the Prices view.
func TestPrices_ReloadKeepsTheSearchBeingTyped(t *testing.T) {
	a, _ := newAppWithSecurities(t, "ONE", "TWO")
	a.width, a.height = 120, 40
	a.switchView(ViewPrices)
	runCmd(t, a, a.prices.load(a.priceDeps()), 1)
	press(a, typed("/tw")...)
	runCmd(t, a, a.prices.reloadKeepingMode(a.priceDeps()), 1)
	if d := a.prices.data; !d.searching || d.searchQuery != "tw" {
		t.Errorf("after a reload: searching = %v, query = %q", d.searching, d.searchQuery)
	}
}

// The TUI import names the line and the ticker of a hidden security, and
// stores nothing; before, the error gave only the security's ID.
func TestPriceImport_NamesTheHiddenSecurity(t *testing.T) {
	a, secs := newAppWithSecurities(t, "ONE", "TWO")
	if err := a.services.Security.Hide(t.Context(), secs[1].ID); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "prices.csv")
	if err := os.WriteFile(path, []byte("Date,Ticker,Price\n2024-03-01,ONE,20\n2024-03-01,TWO,30\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	failed, ok := savedReply(a.importPrices(path, false)()).(errMsg)
	if !ok || !strings.Contains(failed.err.Error(), `line 3: security "TWO" is hidden`) {
		t.Errorf("the import gave %v", failed.err)
	}
	if prices, err := a.services.Price.GetPriceHistory(t.Context(), secs[0].ID, nil, nil); err != nil || len(prices) != 0 {
		t.Errorf("%d prices were stored (%v), want none", len(prices), err)
	}
}
