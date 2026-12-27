package tui

import (
	"fmt"
	"slices"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/types"
)

// The result of a write can come back after the user went on. It must report
// the write and refresh the screen that is there now, not take the user back.

// TestALateReconciliationResultKeepsTheScreen: a finish or a cancel ends while
// the user is on another view, that they opened from the menu bar.
func TestALateReconciliationResultKeepsTheScreen(t *testing.T) {
	for _, tc := range []struct {
		name string
		key  tea.KeyPressMsg
	}{
		{"finish", tea.KeyPressMsg{Code: tea.KeyEnter}},
		{"cancel", tea.KeyPressMsg{Code: tea.KeyEscape}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newReconReloadEnv(t)
			a := env.a
			env.checkBoth()
			a.reconciliation.data.clearedTotal = types.MustNewMoney("65.00")

			_, write := a.Update(tc.key)
			if write == nil {
				t.Fatal("the key started no write")
			}
			msg := write()
			a.switchView(ViewReports)

			a.Update(msg)

			if a.currentView != ViewReports {
				t.Errorf("the late %s opened %v; want the Reports view that the user opened", tc.name, a.currentView)
			}
			if a.reconciliation.data != nil {
				t.Errorf("the session of the %s is still in the Reconciliation view", tc.name)
			}
			if a.Update(tea.KeyPressMsg{Code: tea.KeyEscape}); a.currentView != ViewDashboard {
				t.Errorf("Esc after the late %s opened %v; want the Dashboard", tc.name, a.currentView)
			}
			if len(a.statusbar.Notifications()) == 0 {
				t.Errorf("no note says that the %s is done", tc.name)
			}
		})
	}
}

// TestALateReconciliationResultKeepsTheNextSession: a finish of one session
// ends while the next session is on screen.
func TestALateReconciliationResultKeepsTheNextSession(t *testing.T) {
	env := newReconReloadEnv(t)
	a := env.a
	old := a.reconciliation.data
	env.checkBoth()
	old.clearedTotal = types.MustNewMoney("65.00")
	_, write := a.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	msg := write()

	next := *old.session
	next.ID = types.NewID()
	a.reconciliation.data = &reconciliationViewData{
		session: &next, account: old.account, checkedIDs: map[types.ID]bool{},
	}

	a.Update(msg)

	if a.currentView != ViewReconciliation || a.reconciliation.data == nil {
		t.Errorf("the finish of the last session closed the next one (view %v)", a.currentView)
	}
}

// TestALateAccountDeleteKeepsTheScreen: the delete of an account ends after
// the user went to another account. When the user stayed, or looks at the
// account that is gone, the Dashboard opens.
func TestALateAccountDeleteKeepsTheScreen(t *testing.T) {
	for _, tc := range []struct {
		name  string
		moves func(a *App, other types.ID)
		want  View
	}{
		{"stayed", func(*App, types.ID) {}, ViewDashboard},
		{"another account", func(a *App, other types.ID) { a.sidebar.SelectAccount(other) }, ViewRegister},
		{"another view", func(a *App, _ types.ID) { a.switchView(ViewReports) }, ViewReports},
		{"a view of the account", func(a *App, _ types.ID) { a.switchView(ViewAmortization) }, ViewDashboard},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newReconReloadEnv(t)
			a := env.a
			gone := account.NewAccount("Fictional Old", account.TypeChecking, "USD", types.ZeroMoney, types.Today())
			other := account.NewAccount("Fictional Other", account.TypeChecking, "USD", types.ZeroMoney, types.Today())
			for _, acct := range []*account.Account{gone, other} {
				if err := a.services.Account.Create(t.Context(), acct); err != nil {
					t.Fatal(err)
				}
			}
			a.sidebar.SetAccounts([]*account.Account{gone, other})
			a.sidebar.SelectAccount(gone.ID)
			a.switchView(ViewRegister)

			msg := a.deleteSelectedAccount()()
			if e, failed := msg.(errMsg); failed {
				t.Fatal(e.err)
			}
			tc.moves(a, other.ID)
			a.Update(msg)

			if a.currentView != tc.want {
				t.Errorf("after the delete, the view is %v; want %v", a.currentView, tc.want)
			}
			if a.sidebar.SelectedAccountID() == gone.ID {
				t.Error("the deleted account is still selected")
			}
		})
	}
}

// TestAChartTickOfTheListBeforeIsDropped: a reload of the price list starts a
// new wait of the chart. The tick of the wait before does not read the
// history too, and neither does the tick of a list that the history of one
// security replaced on the screen.
func TestAChartTickOfTheListBeforeIsDropped(t *testing.T) {
	withShortPriceChartDebounce(t, time.Millisecond)
	a, _, secs := setupAppWithTwoSecurities(t)
	a.prices.buildListTable()
	old := runDebounceTick(t, a.prices.scheduleChartFetch(a.priceDeps(), secs[0].ID))

	reloaded := &priceViewData{
		mode: pricesViewList, latestPrices: a.prices.data.latestPrices,
		securities: a.prices.data.securities, historyCache: a.prices.data.historyCache,
	}
	if a.prices.applyData(a.priceDeps(), reloaded) == nil {
		t.Fatal("the reload of the list started no wait of the chart")
	}
	if _, cmd := a.Update(old); cmd != nil {
		t.Error("the tick of the list before the reload read the price history")
	}

	newest := runDebounceTick(t, a.prices.scheduleChartFetch(a.priceDeps(), secs[0].ID))
	a.prices.applyData(a.priceDeps(), &priceViewData{
		mode: pricesViewDetail, selectedSecurity: secs[0], latestPrices: a.prices.data.latestPrices,
	})
	if _, cmd := a.Update(newest); cmd != nil {
		t.Error("the tick of the list read a history while the view shows one security")
	}
}

// TestAChartTickOfAListThatLeftTheScreenIsDropped: the user goes to another
// view, or to the history of one security and back, within the wait of the
// chart. The tick of that wait does not read the history.
func TestAChartTickOfAListThatLeftTheScreenIsDropped(t *testing.T) {
	withShortPriceChartDebounce(t, time.Millisecond)
	for name, leave := range map[string]func(a *App){
		"another view": func(a *App) { a.switchView(ViewReports) },
		"another view and back": func(a *App) {
			a.switchView(ViewReports)
			a.switchView(ViewPrices)
		},
		"one security and back": func(a *App) {
			a.handlePriceViewKeys(tea.KeyPressMsg{Code: tea.KeyEnter})
			if a.prices.data.mode != pricesViewDetail {
				t.Fatal("Enter did not open the security")
			}
			a.handlePriceViewKeys(tea.KeyPressMsg{Code: tea.KeyEscape})
			if a.prices.data.mode != pricesViewList {
				t.Fatal("Esc did not open the list")
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, _, secs := setupAppWithTwoSecurities(t)
			a.currentView = ViewPrices
			a.prices.buildListTable()
			tick := runDebounceTick(t, a.prices.scheduleChartFetch(a.priceDeps(), secs[0].ID))
			leave(a)
			if _, cmd := a.Update(tick); cmd != nil {
				t.Error("the tick read the price history")
			}
		})
	}

	// A list that loads while another view is on screen starts a new wait.
	a, _, secs := setupAppWithTwoSecurities(t)
	a.prices.buildListTable()
	a.currentView = ViewReports
	tick := runDebounceTick(t, a.prices.scheduleChartFetch(a.priceDeps(), secs[0].ID))
	if _, cmd := a.Update(tick); cmd != nil {
		t.Error("the tick read the price history for another view")
	}
}

// TestEscDoesNotOpenADeletedAccount: the user deletes an account on each view
// that shows one, and goes to another view before the delete ends. Esc then
// does not come back to the account.
func TestEscDoesNotOpenADeletedAccount(t *testing.T) {
	for _, view := range []View{ViewRegister, ViewReconciliation, ViewInvestmentRegister, ViewPortfolio, ViewAmortization} {
		t.Run(fmt.Sprint(view), func(t *testing.T) {
			a := newReconReloadEnv(t).a
			gone := account.NewAccount("Fictional Old", account.TypeChecking, "USD", types.ZeroMoney, types.Today())
			if err := a.services.Account.Create(t.Context(), gone); err != nil {
				t.Fatal(err)
			}
			a.reconciliation.reset()
			a.sidebar.SetAccounts([]*account.Account{gone})
			a.sidebar.SelectAccount(gone.ID)
			a.switchView(view)
			a.reconciliation.opening.account = gone
			a.investmentRegister.accountID, a.portfolio.accountID, a.amortization.accountID = gone.ID, gone.ID, gone.ID

			msg := a.deleteSelectedAccount()()
			if e, failed := msg.(errMsg); failed {
				t.Fatal(e.err)
			}
			a.switchView(ViewReports)
			a.Update(msg)

			if id := a.sidebar.SelectedAccountID(); id != types.NilID {
				t.Error("the deleted account is still selected")
			}
			if a.reconciliation.accountID() != types.NilID || a.investmentRegister.accountID != types.NilID ||
				a.portfolio.accountID != types.NilID || a.amortization.accountID != types.NilID {
				t.Error("a view still has the deleted account")
			}
			_, back := a.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
			if a.currentView != ViewDashboard {
				t.Errorf("Esc opened %v; want the Dashboard", a.currentView)
			}
			runCmds(t, a, back, 3, false)
		})
	}
	if n := len(slices.DeleteFunc(slices.Clone(views()), func(e viewEntry) bool { return e.resume.subject != resumeAccount })); n != 5 {
		t.Errorf("%d views show one account, want 5: add the new view to forgetAccount and to this test", n)
	}
}
