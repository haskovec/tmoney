package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/config"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/reconciliation"
	"github.com/haskovec/tmoney/internal/types"
)

// escFailedLoad is a view that shows that it loads until its data lands, and
// the load that it waits for. what is the name in its loading text.
type escFailedLoad struct {
	view View
	what string
	load func(a *App) tea.Cmd
}

// escFailedLoads is each view that says that it loads while it has no data.
func escFailedLoads() []escFailedLoad {
	id := types.NewID()
	return []escFailedLoad{
		{ViewDashboard, "dashboard", func(a *App) tea.Cmd { return a.dashboard.load(a.dashboardDeps()) }},
		{ViewRegister, "register", func(a *App) tea.Cmd { return a.loadRegisterData(id) }},
		{ViewScheduled, "scheduled transactions", func(a *App) tea.Cmd { return a.loadScheduledViewData() }},
		{ViewReports, "reports", func(a *App) tea.Cmd {
			return a.reports.load(a.reportsDeps(), reportTypeNetWorth, 2024, 1, false)
		}},
		{ViewReconciliation, "reconciliation", func(a *App) tea.Cmd {
			return a.loadReconciliationData(&reconciliation.Session{}, &account.Account{})
		}},
		{ViewSecurities, "securities", func(a *App) tea.Cmd { return a.loadSecurityViewData() }},
		{ViewPrices, "prices", func(a *App) tea.Cmd { return a.prices.load(a.priceDeps()) }},
		{ViewInvestmentRegister, "investment register", func(a *App) tea.Cmd {
			return a.investmentRegister.load(a.investmentRegisterDeps(), id)
		}},
		{ViewPortfolio, "portfolio", func(a *App) tea.Cmd { return a.portfolio.load(a.portfolioDeps(), id) }},
		{ViewCorporateActions, "corporate actions", func(a *App) tea.Cmd {
			return a.corporateActions.load(a.corporateActionDeps())
		}},
		{ViewAmortization, "amortization", func(a *App) tea.Cmd { return a.amortization.load(a.amortizationDeps(), id) }},
	}
}

// TestEscAFailedLoadEndsTheLoadingState: a view with no data says that it
// loads until its data lands. A failed load never lands, so the view said
// that it loaded until another load replaced the failed one. Now the error
// shows, as before, and the view says that it could not load. The failure of
// a load that a later load replaced shows its error too, but the view still
// waits for the later load.
func TestEscAFailedLoadEndsTheLoadingState(t *testing.T) {
	for _, c := range escFailedLoads() {
		t.Run(c.what, func(t *testing.T) {
			a := NewApp(dbtest.New(t), &config.Config{})
			a.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
			a.currentView = c.view
			e, _ := viewFor(c.view)
			older := c.load(a)
			newest := c.load(a)
			if err := a.db.Close(); err != nil {
				t.Fatal(err)
			}

			deliver(a, older)
			if a.err == nil {
				t.Fatal("the failure of the older load shows no error")
			}
			if out := e.render(a); !strings.Contains(out, "Loading "+c.what+"...") {
				t.Errorf("after the older load failed, the view shows:\n%s\nwant that it still loads", out)
			}
			a.err = nil

			deliver(a, newest)
			if a.err == nil {
				t.Fatal("the failure of the newest load shows no error")
			}
			out := e.render(a)
			if !strings.Contains(out, "Could not load "+c.what+".") || strings.Contains(out, "Loading "+c.what) {
				t.Errorf("after the newest load failed, the view shows:\n%s\nwant %q", out, "Could not load "+c.what+".")
			}
		})
	}
}

// TestGuard_EveryLoadingTextEndsOnAFailure: each view entry with a loading
// text is in escFailedLoads, so a new view that says that it loads gets the
// test above.
func TestGuard_EveryLoadingTextEndsOnAFailure(t *testing.T) {
	listed := map[View]bool{}
	for _, c := range escFailedLoads() {
		listed[c.view] = true
	}
	a := NewApp(dbtest.New(t), &config.Config{})
	a.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	for _, e := range views() {
		a.currentView = e.id
		if strings.Contains(e.render(a), "Loading") && !listed[e.id] {
			t.Errorf("the %s view says that it loads; add it to escFailedLoads", e.name)
		}
	}
}
