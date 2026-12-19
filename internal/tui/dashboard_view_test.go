package tui

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/report"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/tui/sidebar"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

func TestApp_RenderDashboard_Loading(t *testing.T) {
	app := &App{
		currentView: ViewDashboard,
		width:       100,
		height:      30,
		styles:      widget.NewStyles(),
		dashboard:   dashboardViewState{data: nil}, // not loaded yet
	}
	app.styles.Resize(100, 30)

	view := app.dashboard.render(app.styles)
	if !contains(view, "Loading") {
		t.Errorf("renderDashboard() should show loading when data is nil, got: %q", view)
	}
}

func TestApp_RenderDashboard_WithData(t *testing.T) {
	styles := widget.NewStyles()
	styles.Resize(120, 30)
	app := &App{
		currentView: ViewDashboard,
		width:       120,
		height:      30,
		styles:      styles,
		dashboard: dashboardViewState{data: &dashboardData{
			netWorth: &report.NetWorth{
				Assets: []report.AccountBalance{
					{Name: "Checking", Balance: types.MustNewMoney("5000.00")},
					{Name: "Savings", Balance: types.MustNewMoney("10000.00")},
				},
				Liabilities: []report.AccountBalance{
					{Name: "Visa", Balance: types.MustNewMoney("-1500.00")},
				},
				Totals: usdTotals(types.MustNewMoney("15000.00"), types.MustNewMoney("-1500.00"), types.MustNewMoney("13500.00")),
			},
			dueTxns:      nil,
			upcomingTxns: nil,
			payeeNames:   make(map[types.ID]string),
		}},
	}

	view := app.dashboard.render(app.styles)

	// Check that key elements are present
	if !contains(view, "DASHBOARD") {
		t.Error("renderDashboard() should contain 'DASHBOARD'")
	}
	if !contains(view, "$13500.00") {
		t.Error("renderDashboard() should contain net worth '$13500.00'")
	}
	if !contains(view, "ASSETS") {
		t.Error("renderDashboard() should contain 'ASSETS'")
	}
	if !contains(view, "LIABILITIES") {
		t.Error("renderDashboard() should contain 'LIABILITIES'")
	}
	if !contains(view, "Checking") {
		t.Error("renderDashboard() should contain 'Checking'")
	}
	if !contains(view, "Savings") {
		t.Error("renderDashboard() should contain 'Savings'")
	}
	if !contains(view, "Visa") {
		t.Error("renderDashboard() should contain 'Visa'")
	}
	// Liabilities render their raw signed balance under the LIABILITIES
	// heading: the -1500 stored balance (a debt) displays as '-$1500.00'.
	if !contains(view, "-$1500.00") {
		t.Error("renderDashboard() should display the signed liability balance '-$1500.00'")
	}
	if !contains(view, "SCHEDULED") {
		t.Error("renderDashboard() should contain 'SCHEDULED'")
	}
}

func TestApp_RenderDashboard_NegativeNetWorth(t *testing.T) {
	styles := widget.NewStyles()
	styles.Resize(100, 30)
	app := &App{
		currentView: ViewDashboard,
		width:       100,
		height:      30,
		styles:      styles,
		dashboard: dashboardViewState{data: &dashboardData{
			netWorth: &report.NetWorth{
				Assets:      nil,
				Liabilities: []report.AccountBalance{{Name: "Loan", Balance: types.MustNewMoney("-5000.00")}},
				Totals:      usdTotals(types.MustNewMoney("0"), types.MustNewMoney("-5000.00"), types.MustNewMoney("-5000.00")),
			},
			payeeNames: make(map[types.ID]string),
		}},
	}

	view := app.dashboard.render(app.styles)

	if !contains(view, "-$5000.00") {
		t.Error("renderDashboard() should show negative net worth")
	}
	if !contains(view, "(none)") {
		t.Error("renderDashboard() should show '(none)' for empty assets")
	}
}

// TestApp_RenderDashboard_CreditBalanceLiability pins the fix for a
// credit card that has been overpaid / paid ahead: it carries a positive
// (credit) stored balance and must display as a positive credit under
// LIABILITIES, not as a red negative that reads like a debt.
func TestApp_RenderDashboard_CreditBalanceLiability(t *testing.T) {
	styles := widget.NewStyles()
	styles.Resize(100, 30)
	app := &App{
		currentView: ViewDashboard,
		width:       100,
		height:      30,
		styles:      styles,
		dashboard: dashboardViewState{data: &dashboardData{
			netWorth: &report.NetWorth{
				Assets:      []report.AccountBalance{{Name: "Checking", Balance: types.MustNewMoney("1000.00")}},
				Liabilities: []report.AccountBalance{{Name: "Apple Card", Type: "credit_card", Balance: types.MustNewMoney("625.21")}},
				Totals:      usdTotals(types.MustNewMoney("1000.00"), types.MustNewMoney("625.21"), types.MustNewMoney("1625.21")),
			},
			payeeNames: make(map[types.ID]string),
		}},
	}

	view := app.dashboard.render(app.styles)

	if !contains(view, "$625.21") {
		t.Errorf("renderDashboard() should show the credit-balance card, got:\n%s", view)
	}
	if contains(view, "-$625.21") {
		t.Error("renderDashboard() should NOT display a positive credit-card balance as a negative liability '-$625.21'")
	}
}

// TestApp_AmountStyleBySign pins the sign-aware coloring shared by the ASSETS
// and LIABILITIES columns: a negative amount (a debt, or an overdrawn asset)
// uses the Negative/red style; a non-negative amount (a healthy asset, or a
// credit / paid-ahead liability) uses the Positive/green style. Compared by
// foreground color so the result is independent of the color profile active
// during the test.
func TestApp_AmountStyleBySign(t *testing.T) {
	styles := widget.NewStyles()
	app := &App{styles: styles}

	// If the two styles share a foreground, the assertions below prove nothing.
	if styles.Negative.GetForeground() == styles.Positive.GetForeground() {
		t.Skip("Negative and Positive styles share a foreground; cannot distinguish")
	}

	cases := []struct {
		name    string
		amount  string
		wantNeg bool
	}{
		{"debt / overdrawn", "-500.00", true},
		{"credit / healthy asset", "625.21", false},
		{"zero", "0", false},
	}
	for _, tc := range cases {
		got := amountStyleBySign(app.styles, types.MustNewMoney(tc.amount)).GetForeground()
		want := styles.Positive.GetForeground()
		if tc.wantNeg {
			want = styles.Negative.GetForeground()
		}
		if got != want {
			t.Errorf("%s: amountStyleBySign(%s) foreground = %v, want %v", tc.name, tc.amount, got, want)
		}
	}
}

func TestApp_RenderDashboard_WithScheduled(t *testing.T) {
	payeeID := types.NewID()
	styles := widget.NewStyles()
	styles.Resize(100, 30)

	app := &App{
		currentView: ViewDashboard,
		width:       100,
		height:      30,
		styles:      styles,
		dashboard: dashboardViewState{data: &dashboardData{
			netWorth: &report.NetWorth{
				Totals: usdTotals(types.MustNewMoney("1000"), types.ZeroMoney, types.MustNewMoney("1000")),
			},
			dueTxns: []*scheduled.Transaction{
				{
					ID:       types.NewID(),
					PayeeID:  types.NullableID{ID: payeeID, Valid: true},
					Amount:   types.NullableMoney{Money: types.MustNewMoney("-1500.00"), Valid: true},
					NextDate: types.Today(),
				},
			},
			upcomingTxns: nil,
			payeeNames:   map[types.ID]string{payeeID: "Landlord"},
		}},
	}

	view := app.dashboard.render(app.styles)

	if !contains(view, "1 due") {
		t.Error("renderDashboard() should show '1 due' in scheduled header")
	}
	if !contains(view, "Landlord") {
		t.Error("renderDashboard() should show payee name 'Landlord'")
	}
	if !contains(view, "$1500.00") {
		t.Error("renderDashboard() should show amount '$1500.00'")
	}
	if !contains(view, "due today") {
		t.Error("renderDashboard() should show 'due today'")
	}
}

// TestScheduledDayText_FromTheLocalDate pins the count of days on the
// dashboard to the local date of now. The old count measured from the UTC
// clock to the stored UTC midnight and rounded the hours: at 7 pm in Chicago a
// schedule due tomorrow read "in 0 days", and after noon in UTC too.
func TestScheduledDayText_FromTheLocalDate(t *testing.T) {
	nows := []time.Time{
		time.Date(2026, time.December, 19, 19, 0, 0, 0, time.FixedZone("CST", -6*60*60)),
		time.Date(2026, time.December, 19, 15, 0, 0, 0, time.UTC),
		time.Date(2026, time.December, 19, 0, 30, 0, 0, time.FixedZone("NZDT", 13*60*60)),
		time.Date(2026, time.December, 19, 23, 59, 0, 0, time.FixedZone("LINT", 14*60*60)),
	}
	tests := []struct {
		next types.Date
		want string
	}{
		{types.NewDate(2026, time.December, 9), "overdue 10 days"},
		{types.NewDate(2026, time.December, 18), "overdue 1 day"},
		{types.NewDate(2026, time.December, 19), "due today"},
		{types.NewDate(2026, time.December, 20), "tomorrow"},
		{types.NewDate(2026, time.December, 21), "in 2 days"},
		{types.NewDate(2027, time.January, 18), "in 30 days"},
	}
	for _, now := range nows {
		for _, tc := range tests {
			if got := scheduledDayText(tc.next, now); got != tc.want {
				t.Errorf("scheduledDayText(%s, %s) = %q, want %q", tc.next, now.Format(time.RFC3339), got, tc.want)
			}
		}
	}
}

// TestScheduledDayText_Property: for a random instant in a random zone from
// UTC-12 to UTC+14, and a next date a random number of days from the local
// date of that instant, the text gives that number of days.
func TestScheduledDayText_Property(t *testing.T) {
	for c := range 5000 {
		rng := rand.New(rand.NewPCG(uint64(c), 25))
		zone := time.FixedZone("", (rng.IntN(26*4+1)-12*4)*15*60)
		now := time.Unix(1_500_000_000+rng.Int64N(500_000_000), 0).In(zone)
		days := rng.IntN(801) - 400
		next := types.NewDate(now.Year(), now.Month(), now.Day()+days)

		var want string
		switch {
		case days == -1:
			want = "overdue 1 day"
		case days < 0:
			want = fmt.Sprintf("overdue %d days", -days)
		case days == 0:
			want = "due today"
		case days == 1:
			want = "tomorrow"
		default:
			want = fmt.Sprintf("in %d days", days)
		}
		if got := scheduledDayText(next, now); got != want {
			t.Fatalf("case %d: scheduledDayText(%s, %s) = %q, want %q", c, next, now.Format(time.RFC3339), got, want)
		}
	}
}

// TestFormatScheduledItem_MarkerAndDays: a due line has the alert marker and
// an upcoming line the muted marker, each with the days from today.
func TestFormatScheduledItem_MarkerAndDays(t *testing.T) {
	styles := widget.NewStyles()
	payeeID := types.NewID()
	s := dashboardViewState{data: &dashboardData{payeeNames: map[types.ID]string{payeeID: "Cedar Bank"}}}
	item := func(next types.Date) *scheduled.Transaction {
		return &scheduled.Transaction{
			ID:       types.NewID(),
			PayeeID:  types.NullableID{ID: payeeID, Valid: true},
			Amount:   types.NullableMoney{Money: types.MustNewMoney("-42.00"), Valid: true},
			NextDate: next,
		}
	}

	due := s.formatScheduledItem(styles, item(types.Today().AddDays(-2)), true)
	if !strings.Contains(due, "●") || !strings.Contains(due, "overdue 2 days") || !strings.Contains(due, "Cedar Bank") {
		t.Errorf("due line = %q, want the ● marker, Cedar Bank and \"overdue 2 days\"", due)
	}
	upcoming := s.formatScheduledItem(styles, item(types.Today().AddDays(1)), false)
	if !strings.Contains(upcoming, "○") || !strings.Contains(upcoming, "tomorrow") {
		t.Errorf("upcoming line = %q, want the ○ marker and \"tomorrow\"", upcoming)
	}
}

func TestApp_RenderDashboard_EmptyData(t *testing.T) {
	styles := widget.NewStyles()
	styles.Resize(80, 24)
	app := &App{
		currentView: ViewDashboard,
		width:       80,
		height:      24,
		styles:      styles,
		dashboard: dashboardViewState{data: &dashboardData{
			netWorth: &report.NetWorth{
				Totals: usdTotals(types.ZeroMoney, types.ZeroMoney, types.ZeroMoney),
			},
			payeeNames: make(map[types.ID]string),
		}},
	}

	view := app.dashboard.render(app.styles)

	if !contains(view, "$0.00") {
		t.Error("renderDashboard() should show '$0.00' for zero net worth")
	}
	if !contains(view, "No scheduled") {
		t.Error("renderDashboard() should show 'No scheduled' when there are none")
	}
}

func TestApp_Update_DashboardLoaded(t *testing.T) {
	app := &App{
		currentView: ViewDashboard,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
	}

	data := &dashboardData{
		netWorth: &report.NetWorth{
			Totals: usdTotals(types.MustNewMoney("5000"), types.ZeroMoney, types.MustNewMoney("5000")),
		},
		payeeNames: make(map[types.ID]string),
	}

	msg := dashboardLoadedMsg{data: data}
	model, cmd := app.Update(msg)
	updatedApp := model.(*App)

	if cmd != nil {
		t.Error("dashboardLoadedMsg should not return a command")
	}
	if updatedApp.dashboard.data == nil {
		t.Fatal("dashboard data should be set")
	}
	if !updatedApp.dashboard.data.netWorth.Totals[0].NetWorth.Equal(types.MustNewMoney("5000")) {
		t.Error("dashboard net worth should be $5000")
	}
}

func TestApp_RenderDashboard_SmallWidth(t *testing.T) {
	styles := widget.NewStyles()
	styles.Resize(60, 20)
	app := &App{
		currentView: ViewDashboard,
		width:       60,
		height:      20,
		styles:      styles,
		dashboard: dashboardViewState{data: &dashboardData{
			netWorth: &report.NetWorth{
				Assets: []report.AccountBalance{{Name: "Checking", Balance: types.MustNewMoney("100")}},
				Totals: usdTotals(types.MustNewMoney("100"), types.ZeroMoney, types.MustNewMoney("100")),
			},
			payeeNames: make(map[types.ID]string),
		}},
	}

	// Should not panic on small width
	view := app.dashboard.render(app.styles)
	if view == "" {
		t.Error("renderDashboard() should not return empty string on small width")
	}
}

func TestApp_RenderDashboard_NilNetWorth(t *testing.T) {
	styles := widget.NewStyles()
	styles.Resize(80, 24)
	app := &App{
		currentView: ViewDashboard,
		width:       80,
		height:      24,
		styles:      styles,
		dashboard: dashboardViewState{data: &dashboardData{
			netWorth:   nil,
			payeeNames: make(map[types.ID]string),
		}},
	}

	view := app.dashboard.render(app.styles)

	if !contains(view, "No account data available") {
		t.Error("renderDashboard() should show 'No account data available' when netWorth is nil")
	}
}

func TestApp_RenderDashboard_InvestmentAccountWithHoldings(t *testing.T) {
	styles := widget.NewStyles()
	styles.Resize(120, 40)

	investAccountID := types.NewID()
	securityID1 := types.NewID()
	securityID2 := types.NewID()

	app := &App{
		currentView: ViewDashboard,
		width:       120,
		height:      40,
		styles:      styles,
		dashboard: dashboardViewState{
			expandedAccounts: map[types.ID]bool{investAccountID: true},
			data: &dashboardData{
				netWorth: &report.NetWorth{
					Assets: []report.AccountBalance{
						{AccountID: types.NewID(), Name: "Checking", Type: "checking", Balance: types.MustNewMoney("5000.00")},
						{AccountID: investAccountID, Name: "Brokerage", Type: "investment", Balance: types.MustNewMoney("25000.00")},
					},
					Liabilities: nil,
					Totals:      usdTotals(types.MustNewMoney("30000.00"), types.ZeroMoney, types.MustNewMoney("30000.00")),
				},
				investmentHoldings: map[types.ID]*investment.AccountValuation{
					investAccountID: {
						AccountID:   investAccountID,
						CashBalance: types.MustNewMoney("5000.00"),
						MarketValue: types.MustNewMoney("20000.00"),
						TotalValue:  types.MustNewMoney("25000.00"),
						Holdings: []investment.Holding{
							{SecurityID: securityID1, MarketValue: types.MustNewMoney("12000.00"), HasPricing: true},
							{SecurityID: securityID2, MarketValue: types.MustNewMoney("8000.00"), HasPricing: true},
						},
					},
				},
				securityTickers: map[types.ID]string{
					securityID1: "AAPL",
					securityID2: "GOOG",
				},
				payeeNames: make(map[types.ID]string),
			},
		},
	}

	view := app.dashboard.render(app.styles)

	// Investment account should show total value
	if !contains(view, "Brokerage") {
		t.Error("dashboard should show investment account name 'Brokerage'")
	}
	if !contains(view, "$25000.00") {
		t.Error("dashboard should show investment account total value '$25000.00'")
	}

	// When expanded, top holdings should be visible
	if !contains(view, "AAPL") {
		t.Error("dashboard should show holding ticker 'AAPL' when expanded")
	}
	if !contains(view, "GOOG") {
		t.Error("dashboard should show holding ticker 'GOOG' when expanded")
	}
	if !contains(view, "$12000.00") {
		t.Error("dashboard should show AAPL market value '$12000.00'")
	}
	if !contains(view, "$8000.00") {
		t.Error("dashboard should show GOOG market value '$8000.00'")
	}

	// Regular accounts should still display normally
	if !contains(view, "Checking") {
		t.Error("dashboard should show regular account 'Checking'")
	}
}

func TestApp_RenderDashboard_InvestmentAccountCollapsed(t *testing.T) {
	styles := widget.NewStyles()
	styles.Resize(120, 40)

	investAccountID := types.NewID()
	securityID := types.NewID()

	app := &App{
		currentView: ViewDashboard,
		width:       120,
		height:      40,
		styles:      styles,
		dashboard: dashboardViewState{
			expandedAccounts: map[types.ID]bool{}, // not expanded
			data: &dashboardData{
				netWorth: &report.NetWorth{
					Assets: []report.AccountBalance{
						{AccountID: investAccountID, Name: "Brokerage", Type: "investment", Balance: types.MustNewMoney("25000.00")},
					},
					Totals: usdTotals(types.MustNewMoney("25000.00"), types.ZeroMoney, types.MustNewMoney("25000.00")),
				},
				investmentHoldings: map[types.ID]*investment.AccountValuation{
					investAccountID: {
						AccountID:   investAccountID,
						CashBalance: types.MustNewMoney("5000.00"),
						MarketValue: types.MustNewMoney("20000.00"),
						TotalValue:  types.MustNewMoney("25000.00"),
						Holdings: []investment.Holding{
							{SecurityID: securityID, MarketValue: types.MustNewMoney("20000.00"), HasPricing: true},
						},
					},
				},
				securityTickers: map[types.ID]string{securityID: "AAPL"},
				payeeNames:      make(map[types.ID]string),
			},
		},
	}

	view := app.dashboard.render(app.styles)

	// Account total should show
	if !contains(view, "Brokerage") {
		t.Error("dashboard should show investment account name even when collapsed")
	}
	if !contains(view, "$25000.00") {
		t.Error("dashboard should show investment total value even when collapsed")
	}

	// Holdings should NOT show when collapsed
	if contains(view, "AAPL") {
		t.Error("dashboard should NOT show holding tickers when collapsed")
	}
}

func TestApp_RenderDashboard_InvestmentAccountEstimatedValue(t *testing.T) {
	styles := widget.NewStyles()
	styles.Resize(120, 40)

	investAccountID := types.NewID()
	securityID := types.NewID()

	app := &App{
		currentView: ViewDashboard,
		width:       120,
		height:      40,
		styles:      styles,
		dashboard: dashboardViewState{
			expandedAccounts: map[types.ID]bool{investAccountID: true},
			data: &dashboardData{
				netWorth: &report.NetWorth{
					Assets: []report.AccountBalance{
						{AccountID: investAccountID, Name: "401k", Type: "investment", Balance: types.MustNewMoney("10000.00"), EstimatedValue: true},
					},
					Totals: usdTotals(types.MustNewMoney("10000.00"), types.ZeroMoney, types.MustNewMoney("10000.00")),
				},
				investmentHoldings: map[types.ID]*investment.AccountValuation{
					investAccountID: {
						AccountID:   investAccountID,
						CashBalance: types.ZeroMoney,
						MarketValue: types.MustNewMoney("10000.00"),
						TotalValue:  types.MustNewMoney("10000.00"),
						Holdings: []investment.Holding{
							{SecurityID: securityID, MarketValue: types.MustNewMoney("10000.00"), HasPricing: false},
						},
					},
				},
				securityTickers: map[types.ID]string{securityID: "VXUS"},
				payeeNames:      make(map[types.ID]string),
			},
		},
	}

	view := app.dashboard.render(app.styles)

	// Estimated value indicator should show
	if !contains(view, "~$10000.00") {
		t.Error("dashboard should show estimated value prefix '~' for accounts with missing pricing")
	}
	// Holding without pricing should show tilde
	if !contains(view, "~$10000.00") {
		t.Error("holding without pricing should show estimated value indicator")
	}
}

func TestApp_RenderDashboard_InvestmentNoHoldings(t *testing.T) {
	styles := widget.NewStyles()
	styles.Resize(120, 40)

	investAccountID := types.NewID()

	app := &App{
		currentView: ViewDashboard,
		width:       120,
		height:      40,
		styles:      styles,
		dashboard: dashboardViewState{
			expandedAccounts: map[types.ID]bool{investAccountID: true},
			data: &dashboardData{
				netWorth: &report.NetWorth{
					Assets: []report.AccountBalance{
						{AccountID: investAccountID, Name: "Empty Fund", Type: "investment", Balance: types.MustNewMoney("1000.00")},
					},
					Totals: usdTotals(types.MustNewMoney("1000.00"), types.ZeroMoney, types.MustNewMoney("1000.00")),
				},
				investmentHoldings: map[types.ID]*investment.AccountValuation{
					investAccountID: {
						AccountID:   investAccountID,
						CashBalance: types.MustNewMoney("1000.00"),
						MarketValue: types.ZeroMoney,
						TotalValue:  types.MustNewMoney("1000.00"),
						Holdings:    nil,
					},
				},
				securityTickers: make(map[types.ID]string),
				payeeNames:      make(map[types.ID]string),
			},
		},
	}

	view := app.dashboard.render(app.styles)

	// Should show cash only note when expanded but no holdings
	if !contains(view, "Empty Fund") {
		t.Error("dashboard should show investment account name")
	}
	if !contains(view, "cash only") {
		t.Error("dashboard should show 'cash only' when investment account has no holdings")
	}
}

func TestApp_RenderDashboard_InvestmentTopHoldingsLimit(t *testing.T) {
	styles := widget.NewStyles()
	styles.Resize(120, 40)

	investAccountID := types.NewID()

	// Create 7 holdings - only top 5 should show
	holdings := make([]investment.Holding, 7)
	tickers := make(map[types.ID]string)
	for i := range 7 {
		secID := types.NewID()
		holdings[i] = investment.Holding{
			SecurityID:  secID,
			MarketValue: types.MustNewMoney(fmt.Sprintf("%d.00", (7-i)*1000)),
			HasPricing:  true,
		}
		tickers[secID] = fmt.Sprintf("STK%d", i+1)
	}

	app := &App{
		currentView: ViewDashboard,
		width:       120,
		height:      40,
		styles:      styles,
		dashboard: dashboardViewState{
			expandedAccounts: map[types.ID]bool{investAccountID: true},
			data: &dashboardData{
				netWorth: &report.NetWorth{
					Assets: []report.AccountBalance{
						{AccountID: investAccountID, Name: "Big Portfolio", Type: "investment", Balance: types.MustNewMoney("28000.00")},
					},
					Totals: usdTotals(types.MustNewMoney("28000.00"), types.ZeroMoney, types.MustNewMoney("28000.00")),
				},
				investmentHoldings: map[types.ID]*investment.AccountValuation{
					investAccountID: {
						AccountID: investAccountID,
						Holdings:  holdings,
					},
				},
				securityTickers: tickers,
				payeeNames:      make(map[types.ID]string),
			},
		},
	}

	view := app.dashboard.render(app.styles)

	// Top 5 should be visible (STK1 through STK5 have highest values)
	if !contains(view, "STK1") {
		t.Error("dashboard should show top holding STK1")
	}
	if !contains(view, "STK5") {
		t.Error("dashboard should show 5th holding STK5")
	}

	// 6th and 7th should be hidden, replaced by "+2 more" indicator
	if contains(view, "STK6") {
		t.Error("dashboard should NOT show 6th holding STK6 (limit is 5)")
	}
	if contains(view, "STK7") {
		t.Error("dashboard should NOT show 7th holding STK7 (limit is 5)")
	}
	if !contains(view, "+2 more") {
		t.Error("dashboard should show '+2 more' indicator for hidden holdings")
	}
}

func TestApp_RenderDashboard_InvestmentHoldingsNilMap(t *testing.T) {
	// Dashboard should handle nil investmentHoldings gracefully
	styles := widget.NewStyles()
	styles.Resize(120, 40)

	investAccountID := types.NewID()

	app := &App{
		currentView: ViewDashboard,
		width:       120,
		height:      40,
		styles:      styles,
		dashboard: dashboardViewState{
			expandedAccounts: map[types.ID]bool{investAccountID: true},
			data: &dashboardData{
				netWorth: &report.NetWorth{
					Assets: []report.AccountBalance{
						{AccountID: investAccountID, Name: "Brokerage", Type: "investment", Balance: types.MustNewMoney("10000.00")},
					},
					Totals: usdTotals(types.MustNewMoney("10000.00"), types.ZeroMoney, types.MustNewMoney("10000.00")),
				},
				investmentHoldings: nil, // nil map
				securityTickers:    nil,
				payeeNames:         make(map[types.ID]string),
			},
		},
	}

	// Should not panic
	view := app.dashboard.render(app.styles)
	if !contains(view, "Brokerage") {
		t.Error("dashboard should show investment account even with nil holdings map")
	}
}

func TestApp_RenderDashboard_InvestmentAccountTRRow(t *testing.T) {
	// TR-023: an investment account card on the dashboard renders a `TR`
	// line below the account balance row with formatted total return $
	// and %.
	styles := widget.NewStyles()
	styles.Resize(120, 40)

	investAccountID := types.NewID()
	pct := 22.51

	app := &App{
		currentView: ViewDashboard,
		width:       120,
		height:      40,
		styles:      styles,
		dashboard: dashboardViewState{
			expandedAccounts: map[types.ID]bool{investAccountID: true},
			data: &dashboardData{
				netWorth: &report.NetWorth{
					Assets: []report.AccountBalance{
						{AccountID: investAccountID, Name: "Brokerage", Type: "investment", Balance: types.MustNewMoney("25000.00")},
					},
					Totals: usdTotals(types.MustNewMoney("25000.00"), types.ZeroMoney, types.MustNewMoney("25000.00")),
				},
				investmentHoldings: map[types.ID]*investment.AccountValuation{
					investAccountID: {
						AccountID:      investAccountID,
						TotalValue:     types.MustNewMoney("25000.00"),
						TotalReturn:    types.MustNewMoney("5267.50"),
						TotalReturnPct: &pct,
					},
				},
				securityTickers: map[types.ID]string{},
				payeeNames:      make(map[types.ID]string),
			},
		},
	}

	view := widget.StripAnsi(app.dashboard.render(app.styles))

	if !contains(view, "TR") {
		t.Error("dashboard should show 'TR' label for investment accounts")
	}
	if !contains(view, "$5267.50") {
		t.Errorf("dashboard should show TotalReturn value, got:\n%s", view)
	}
	if !contains(view, "22.51%") {
		t.Errorf("dashboard should show TotalReturnPct value, got:\n%s", view)
	}
}

func TestApp_RenderDashboard_InvestmentAccountTRRowNegative(t *testing.T) {
	// TR-023: a negative total return renders with the negative-money
	// format (leading minus sign).
	styles := widget.NewStyles()
	styles.Resize(120, 40)

	investAccountID := types.NewID()
	pct := -8.25

	app := &App{
		currentView: ViewDashboard,
		width:       120,
		height:      40,
		styles:      styles,
		dashboard: dashboardViewState{data: &dashboardData{
			netWorth: &report.NetWorth{
				Assets: []report.AccountBalance{
					{AccountID: investAccountID, Name: "Brokerage", Type: "investment", Balance: types.MustNewMoney("9000.00")},
				},
				Totals: usdTotals(types.MustNewMoney("9000.00"), types.ZeroMoney, types.MustNewMoney("9000.00")),
			},
			investmentHoldings: map[types.ID]*investment.AccountValuation{
				investAccountID: {
					AccountID:      investAccountID,
					TotalValue:     types.MustNewMoney("9000.00"),
					TotalReturn:    types.MustNewMoney("-825.00"),
					TotalReturnPct: &pct,
				},
			},
			securityTickers: map[types.ID]string{},
			payeeNames:      make(map[types.ID]string),
		}},
	}

	view := widget.StripAnsi(app.dashboard.render(app.styles))

	if !contains(view, "-$825.00") {
		t.Errorf("dashboard should show negative TotalReturn '-$825.00', got:\n%s", view)
	}
	if !contains(view, "-8.25%") {
		t.Errorf("dashboard should show negative TotalReturnPct '-8.25%%', got:\n%s", view)
	}
}

func TestApp_RenderDashboard_InvestmentAccountTRPctNilRendersDash(t *testing.T) {
	// TR-023: a nil TotalReturnPct (no buys ever — denominator is zero)
	// renders the "—" placeholder so the line shape stays stable.
	styles := widget.NewStyles()
	styles.Resize(120, 40)

	investAccountID := types.NewID()

	app := &App{
		currentView: ViewDashboard,
		width:       120,
		height:      40,
		styles:      styles,
		dashboard: dashboardViewState{data: &dashboardData{
			netWorth: &report.NetWorth{
				Assets: []report.AccountBalance{
					{AccountID: investAccountID, Name: "Rollover IRA", Type: "investment", Balance: types.MustNewMoney("10000.00")},
				},
				Totals: usdTotals(types.MustNewMoney("10000.00"), types.ZeroMoney, types.MustNewMoney("10000.00")),
			},
			investmentHoldings: map[types.ID]*investment.AccountValuation{
				investAccountID: {
					AccountID:      investAccountID,
					TotalValue:     types.MustNewMoney("10000.00"),
					TotalReturn:    types.ZeroMoney,
					TotalReturnPct: nil,
				},
			},
			securityTickers: map[types.ID]string{},
			payeeNames:      make(map[types.ID]string),
		}},
	}

	view := widget.StripAnsi(app.dashboard.render(app.styles))

	if !contains(view, "TR") {
		t.Errorf("dashboard should still show TR row when TotalReturnPct is nil, got:\n%s", view)
	}
	if !contains(view, "—") {
		t.Errorf("dashboard should show '—' placeholder when TotalReturnPct is nil, got:\n%s", view)
	}
}

func TestApp_RenderDashboard_NonInvestmentAccountNoTRRow(t *testing.T) {
	// TR-023: non-investment accounts (checking, savings, etc.) should
	// NOT get a TR row.
	styles := widget.NewStyles()
	styles.Resize(120, 40)

	checkingID := types.NewID()

	app := &App{
		currentView: ViewDashboard,
		width:       120,
		height:      40,
		styles:      styles,
		dashboard: dashboardViewState{data: &dashboardData{
			netWorth: &report.NetWorth{
				Assets: []report.AccountBalance{
					{AccountID: checkingID, Name: "Checking", Type: "checking", Balance: types.MustNewMoney("5000.00")},
				},
				Totals: usdTotals(types.MustNewMoney("5000.00"), types.ZeroMoney, types.MustNewMoney("5000.00")),
			},
			investmentHoldings: map[types.ID]*investment.AccountValuation{},
			securityTickers:    map[types.ID]string{},
			payeeNames:         make(map[types.ID]string),
		}},
	}

	view := widget.StripAnsi(app.dashboard.render(app.styles))

	// The view does have a column-bottom "Total" row, so we can't search
	// for "TR" alone (it could collide with substrings). Use the
	// account-line indent + "TR" to look for the per-account row that
	// should NOT exist for non-investment accounts.
	if contains(view, "    TR ") {
		t.Errorf("dashboard should NOT show TR row for non-investment accounts, got:\n%s", view)
	}
}

func TestApp_DashboardInvestmentAccountOpensPortfolioView(t *testing.T) {
	// SM-176: Selecting an investment account on the dashboard should open the
	// portfolio view (ViewPortfolio), not the regular register or investment register.
	investAcctID := types.NewID()
	investAcct := &account.Account{
		ID:   investAcctID,
		Name: "Brokerage",
		Type: account.TypeInvestment,
	}

	sb := sidebar.New()
	sb.SetAccounts([]*account.Account{investAcct})

	// Move cursor to the account item (index 0 = group header, index 1 = account)
	sb.SetCursor(1)

	app := &App{
		currentView: ViewDashboard,
		sidebar:     sb,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
	}

	enterKey := tea.KeyPressMsg{Code: tea.KeyEnter}
	model, cmd := app.Update(enterKey)
	updatedApp := model.(*App)

	if updatedApp.currentView != ViewPortfolio {
		t.Errorf("expected ViewPortfolio (%d), got %v (%d)", ViewPortfolio, updatedApp.currentView, updatedApp.currentView)
	}
	if cmd == nil {
		t.Error("expected a command to load portfolio data")
	}
}

func TestApp_DashboardNonInvestmentAccountOpensRegisterView(t *testing.T) {
	// Verify that non-investment accounts still open the regular register.
	checkAcctID := types.NewID()
	checkAcct := &account.Account{
		ID:   checkAcctID,
		Name: "Checking",
		Type: account.TypeChecking,
	}

	sb := sidebar.New()
	sb.SetAccounts([]*account.Account{checkAcct})

	sb.SetCursor(1)

	app := &App{
		currentView: ViewDashboard,
		sidebar:     sb,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
	}

	enterKey := tea.KeyPressMsg{Code: tea.KeyEnter}
	model, cmd := app.Update(enterKey)
	updatedApp := model.(*App)

	if updatedApp.currentView != ViewRegister {
		t.Errorf("expected ViewRegister (%d), got %v (%d)", ViewRegister, updatedApp.currentView, updatedApp.currentView)
	}
	if cmd == nil {
		t.Error("expected a command to load register data")
	}
}

// dashboardToggleApp builds a dashboard App whose sidebar cursor sits on the
// given account, with dashboard data carrying the supplied holdings for it. It
// is the fixture for the ←/→ collapse/expand toggle tests.
func dashboardToggleApp(t *testing.T, acct *account.Account, holdings []investment.Holding, expanded map[types.ID]bool) *App {
	t.Helper()
	sb := sidebar.New()
	sb.SetAccounts([]*account.Account{acct})
	sb.SetCursor(1) // index 0 = group header, 1 = the account row

	tickers := map[types.ID]string{}
	for i := range holdings {
		if holdings[i].SecurityID.IsNil() {
			holdings[i].SecurityID = types.NewID()
		}
		tickers[holdings[i].SecurityID] = fmt.Sprintf("TKR%d", i)
	}

	styles := widget.NewStyles()
	styles.Resize(120, 40)
	return &App{
		currentView: ViewDashboard,
		keys:        defaultKeyMap(),
		sidebar:     sb,
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		styles:      styles,
		width:       120,
		height:      40,
		dashboard: dashboardViewState{
			expandedAccounts: expanded,
			data: &dashboardData{
				netWorth: &report.NetWorth{
					Assets: []report.AccountBalance{
						{AccountID: acct.ID, Name: acct.Name, Type: string(acct.Type), Balance: types.MustNewMoney("25000.00")},
					},
					Totals: usdTotals(types.MustNewMoney("25000.00"), types.ZeroMoney, types.MustNewMoney("25000.00")),
				},
				investmentHoldings: map[types.ID]*investment.AccountValuation{
					acct.ID: {AccountID: acct.ID, Holdings: holdings},
				},
				securityTickers: tickers,
				payeeNames:      make(map[types.ID]string),
			},
		},
	}
}

func TestApp_Dashboard_RightExpandsLeftCollapses(t *testing.T) {
	acctID := types.NewID()
	acct := &account.Account{ID: acctID, Name: "Brokerage", Type: account.TypeInvestment}
	holdings := []investment.Holding{
		{MarketValue: types.MustNewMoney("12000.00"), HasPricing: true},
		{MarketValue: types.MustNewMoney("8000.00"), HasPricing: true},
	}

	// Start collapsed.
	app := dashboardToggleApp(t, acct, holdings, map[types.ID]bool{acctID: false})

	// Right expands.
	app.handleDashboardKeys(tea.KeyPressMsg{Code: tea.KeyRight})
	if !app.dashboard.expandedAccounts[acctID] {
		t.Fatal("Right should expand the selected investment account")
	}
	if !contains(widget.StripAnsi(app.dashboard.render(app.styles)), "TKR0") {
		t.Error("expanded account should render its holdings")
	}

	// Left collapses.
	app.handleDashboardKeys(tea.KeyPressMsg{Code: tea.KeyLeft})
	if app.dashboard.expandedAccounts[acctID] {
		t.Fatal("Left should collapse the selected investment account")
	}
	if contains(widget.StripAnsi(app.dashboard.render(app.styles)), "TKR0") {
		t.Error("collapsed account should NOT render its holdings")
	}
}

func TestApp_Dashboard_ToggleVimKeys(t *testing.T) {
	acctID := types.NewID()
	acct := &account.Account{ID: acctID, Name: "Brokerage", Type: account.TypeInvestment}
	holdings := []investment.Holding{{MarketValue: types.MustNewMoney("12000.00"), HasPricing: true}}

	app := dashboardToggleApp(t, acct, holdings, map[types.ID]bool{acctID: false})

	// 'l' expands, 'h' collapses (vim bindings mirror →/←).
	app.handleDashboardKeys(tea.KeyPressMsg{Code: 'l', Text: "l"})
	if !app.dashboard.expandedAccounts[acctID] {
		t.Fatal("'l' should expand the selected investment account")
	}
	app.handleDashboardKeys(tea.KeyPressMsg{Code: 'h', Text: "h"})
	if app.dashboard.expandedAccounts[acctID] {
		t.Fatal("'h' should collapse the selected investment account")
	}
}

func TestApp_Dashboard_ToggleNoOpForNonInvestment(t *testing.T) {
	acctID := types.NewID()
	acct := &account.Account{ID: acctID, Name: "Checking", Type: account.TypeChecking}
	app := dashboardToggleApp(t, acct, nil, map[types.ID]bool{})
	// Overwrite the auto-built holdings entry: a checking account carries none.
	app.dashboard.data.investmentHoldings = map[types.ID]*investment.AccountValuation{}

	app.handleDashboardKeys(tea.KeyPressMsg{Code: tea.KeyRight})
	if _, exists := app.dashboard.expandedAccounts[acctID]; exists {
		t.Error("toggle should be a no-op for a non-investment account (no map entry created)")
	}
}

func TestApp_Dashboard_ToggleWorksForCashOnlyAccount(t *testing.T) {
	acctID := types.NewID()
	acct := &account.Account{ID: acctID, Name: "Cash IRA", Type: account.TypeInvestment}
	// Investment account with a valuation entry but no holdings (cash only)
	// still renders the ▸/▾ affordance, so the toggle must work on it.
	app := dashboardToggleApp(t, acct, nil, map[types.ID]bool{acctID: false})

	app.handleDashboardKeys(tea.KeyPressMsg{Code: tea.KeyRight})
	if !app.dashboard.expandedAccounts[acctID] {
		t.Fatal("toggle should expand a cash-only investment account (it shows the ▸/▾ affordance)")
	}
	if !contains(widget.StripAnsi(app.dashboard.render(app.styles)), "cash only") {
		t.Error("expanded cash-only account should render its 'cash only' line")
	}
}

func TestApp_Dashboard_ToggleNoOpWhenValuationMissing(t *testing.T) {
	acctID := types.NewID()
	acct := &account.Account{ID: acctID, Name: "Unvalued IRA", Type: account.TypeInvestment}
	app := dashboardToggleApp(t, acct, nil, map[types.ID]bool{})
	// No valuation entry loaded for this account → no affordance, no toggle.
	app.dashboard.data.investmentHoldings = map[types.ID]*investment.AccountValuation{}

	app.handleDashboardKeys(tea.KeyPressMsg{Code: tea.KeyRight})
	if _, exists := app.dashboard.expandedAccounts[acctID]; exists {
		t.Error("toggle should be a no-op for an investment account with no loaded valuation")
	}
}

// dashboardMouseApp builds a dashboard App with a checking account, two
// investment accounts (A expanded, B collapsed), and a liability, plus a
// sidebar populated with all of them. It returns the app and an id→name map
// for the two expandable investment accounts.
func dashboardMouseApp(t *testing.T) (*App, map[types.ID]string) {
	t.Helper()
	invA, invB := types.NewID(), types.NewID()
	chk, visa := types.NewID(), types.NewID()
	secA, secB := types.NewID(), types.NewID()

	accounts := []*account.Account{
		{ID: chk, Name: "Checking", Type: account.TypeChecking},
		{ID: invA, Name: "Brokerage A", Type: account.TypeInvestment},
		{ID: invB, Name: "Brokerage B", Type: account.TypeInvestment},
		{ID: visa, Name: "Visa", Type: account.TypeCreditCard},
	}
	sb := sidebar.New()
	sb.SetAccounts(accounts)

	styles := widget.NewStyles()
	styles.Resize(120, 40)
	app := &App{
		currentView: ViewDashboard,
		keys:        defaultKeyMap(),
		sidebar:     sb,
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		styles:      styles,
		width:       120,
		height:      40,
		ready:       true,
		dashboard: dashboardViewState{
			expandedAccounts: map[types.ID]bool{invA: true, invB: false},
			data: &dashboardData{
				netWorth: &report.NetWorth{
					Assets: []report.AccountBalance{
						{AccountID: chk, Name: "Checking", Type: "checking", Balance: types.MustNewMoney("5000.00")},
						{AccountID: invA, Name: "Brokerage A", Type: "investment", Balance: types.MustNewMoney("25000.00")},
						{AccountID: invB, Name: "Brokerage B", Type: "investment", Balance: types.MustNewMoney("15000.00")},
					},
					Liabilities: []report.AccountBalance{
						{AccountID: visa, Name: "Visa", Type: "credit_card", Balance: types.MustNewMoney("-1200.00")},
					},
					Totals: usdTotals(types.MustNewMoney("45000.00"), types.MustNewMoney("-1200.00"), types.MustNewMoney("43800.00")),
				},
				investmentHoldings: map[types.ID]*investment.AccountValuation{
					invA: {AccountID: invA, Holdings: []investment.Holding{{SecurityID: secA, MarketValue: types.MustNewMoney("12000.00"), HasPricing: true}}},
					invB: {AccountID: invB, Holdings: []investment.Holding{{SecurityID: secB, MarketValue: types.MustNewMoney("15000.00"), HasPricing: true}}},
				},
				securityTickers: map[types.ID]string{secA: "AAA", secB: "BBB"},
				payeeNames:      make(map[types.ID]string),
			},
		},
	}
	return app, map[types.ID]string{invA: "Brokerage A", invB: "Brokerage B"}
}

// TestApp_Dashboard_MouseRowMapMatchesAffordance validates the render-time
// row bookkeeping: every recorded hit-test row must land on the ▸/▾ header
// line of the account it maps to.
func TestApp_Dashboard_MouseRowMapMatchesAffordance(t *testing.T) {
	app, names := dashboardMouseApp(t)

	lines := strings.Split(widget.StripAnsi(app.dashboard.render(app.styles)), "\n")
	if len(app.dashboard.accountRows) != 2 {
		t.Fatalf("expected 2 expandable-account rows recorded, got %d", len(app.dashboard.accountRows))
	}
	for row, id := range app.dashboard.accountRows {
		if row < 0 || row >= len(lines) {
			t.Fatalf("recorded row %d out of range [0,%d)", row, len(lines))
		}
		if !strings.Contains(lines[row], "▸") && !strings.Contains(lines[row], "▾") {
			t.Errorf("row %d (acct %s) is not a ▸/▾ affordance line: %q", row, id, lines[row])
		}
		if !strings.Contains(lines[row], names[id]) {
			t.Errorf("row %d should carry account name %q, got: %q", row, names[id], lines[row])
		}
	}
}

// TestApp_Dashboard_MouseClickTogglesHolding drives a real MouseClickMsg
// through App.Update and confirms a click on the ▸ header expands the account,
// moves the sidebar cursor onto it, and a second click collapses it.
func TestApp_Dashboard_MouseClickTogglesHolding(t *testing.T) {
	app, _ := dashboardMouseApp(t)
	app.dashboard.render(app.styles) // populate dashboard.accountRows

	// Find the collapsed account's header row.
	var targetRow int
	var targetID types.ID
	found := false
	for row, id := range app.dashboard.accountRows {
		if !app.dashboard.expandedAccounts[id] {
			targetRow, targetID, found = row, id, true
		}
	}
	if !found {
		t.Fatal("expected a collapsed expandable account in the fixture")
	}

	contentStartX := app.styles.SidebarWidth() + 1
	// content-x 2 is the ▸ glyph column.
	click := tea.MouseClickMsg{X: contentStartX + 2, Y: targetRow + 1, Button: tea.MouseLeft}
	model, _ := app.Update(click)
	app = model.(*App)

	if !app.dashboard.expandedAccounts[targetID] {
		t.Fatal("clicking the ▸ header should expand the account")
	}
	if acct := app.sidebar.CursorAccount(); acct == nil || acct.ID != targetID {
		t.Error("clicking an account's header should move the sidebar cursor onto it")
	}

	// Re-render to refresh the row map (layout changed), then click again to collapse.
	app.dashboard.render(app.styles)
	for row, id := range app.dashboard.accountRows {
		if id == targetID {
			targetRow = row
		}
	}
	click2 := tea.MouseClickMsg{X: contentStartX + 2, Y: targetRow + 1, Button: tea.MouseLeft}
	model, _ = app.Update(click2)
	app = model.(*App)
	if app.dashboard.expandedAccounts[targetID] {
		t.Error("clicking the ▾ header again should collapse the account")
	}
}

// TestApp_Dashboard_MouseClickLiabilitiesColumnIgnored pins the X gate: a
// click on the LIABILITIES side of an expandable header row must not toggle
// the asset account on the left.
func TestApp_Dashboard_MouseClickLiabilitiesColumnIgnored(t *testing.T) {
	app, _ := dashboardMouseApp(t)
	app.dashboard.render(app.styles)

	var row int
	var id types.ID
	for r, i := range app.dashboard.accountRows {
		row, id = r, i
		break
	}
	before := app.dashboard.expandedAccounts[id]

	contentStartX := app.styles.SidebarWidth() + 1
	colWidth := max((app.styles.ContentWidth()-6)/2, 20)
	// Well past the ASSETS column, into the LIABILITIES column.
	click := tea.MouseClickMsg{X: contentStartX + 2 + colWidth + 3, Y: row + 1, Button: tea.MouseLeft}
	model, _ := app.Update(click)
	app = model.(*App)

	if app.dashboard.expandedAccounts[id] != before {
		t.Error("a click in the LIABILITIES column must not toggle an asset account")
	}
}

// TestApp_Dashboard_MouseClickNonHeaderRowIgnored confirms a click on a row
// with no expandable account (the top padding row) is a harmless no-op.
func TestApp_Dashboard_MouseClickNonHeaderRowIgnored(t *testing.T) {
	app, _ := dashboardMouseApp(t)
	app.dashboard.render(app.styles)
	snapshot := maps.Clone(app.dashboard.expandedAccounts)

	contentStartX := app.styles.SidebarWidth() + 1
	// contentY 0 is the top padding line — not an account header.
	click := tea.MouseClickMsg{X: contentStartX + 2, Y: 1, Button: tea.MouseLeft}
	model, _ := app.Update(click)
	app = model.(*App)

	for id, v := range snapshot {
		if app.dashboard.expandedAccounts[id] != v {
			t.Errorf("clicking a non-header row must not change expand state for %s", id)
		}
	}
}

// TestApp_Dashboard_MouseClickBeforeRenderIsNoOp pins the order the row map
// needs: renderDashboard writes dashboard.accountRows and a click reads it, so
// a click that no render has come before finds no row. It must be a no-op, not
// a toggle of some account.
func TestApp_Dashboard_MouseClickBeforeRenderIsNoOp(t *testing.T) {
	// A rendered twin tells where the ▸/▾ header rows would be.
	rendered, _ := dashboardMouseApp(t)
	rendered.dashboard.render(rendered.styles)
	if len(rendered.dashboard.accountRows) == 0 {
		t.Fatal("the fixture should render expandable account rows")
	}

	app, _ := dashboardMouseApp(t)
	snapshot := maps.Clone(app.dashboard.expandedAccounts)
	cursorBefore := app.sidebar.Cursor()
	contentStartX := app.styles.SidebarWidth() + 1
	for row := range rendered.dashboard.accountRows {
		click := tea.MouseClickMsg{X: contentStartX + 2, Y: row + 1, Button: tea.MouseLeft}
		model, _ := app.Update(click)
		app = model.(*App)
	}

	if !maps.Equal(app.dashboard.expandedAccounts, snapshot) {
		t.Errorf("a click before any render changed the expand state: got %v, want %v",
			app.dashboard.expandedAccounts, snapshot)
	}
	if app.sidebar.Cursor() != cursorBefore {
		t.Error("a click before any render moved the sidebar cursor")
	}
}

func TestApp_Dashboard_HoldingsStartCollapsed(t *testing.T) {
	acctID := types.NewID()
	secID := types.NewID()
	styles := widget.NewStyles()
	styles.Resize(120, 40)
	app := &App{
		currentView: ViewDashboard,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		styles:      styles,
		width:       120,
		height:      40,
		dashboard:   dashboardViewState{expandedAccounts: map[types.ID]bool{}},
	}

	data := &dashboardData{
		netWorth: &report.NetWorth{
			Assets: []report.AccountBalance{
				{AccountID: acctID, Name: "Brokerage", Type: "investment", Balance: types.MustNewMoney("25000.00")},
			},
			Totals: usdTotals(types.MustNewMoney("25000.00"), types.ZeroMoney, types.MustNewMoney("25000.00")),
		},
		investmentHoldings: map[types.ID]*investment.AccountValuation{
			acctID: {AccountID: acctID, Holdings: []investment.Holding{{SecurityID: secID, MarketValue: types.MustNewMoney("12000.00"), HasPricing: true}}},
		},
		securityTickers: map[types.ID]string{secID: "AAA"},
		payeeNames:      make(map[types.ID]string),
	}
	model, _ := app.Update(dashboardLoadedMsg{data: data})
	app = model.(*App)

	// Loading data must NOT auto-expand — accounts start collapsed.
	if app.dashboard.expandedAccounts[acctID] {
		t.Error("investment accounts should start collapsed on load, not auto-expanded")
	}
	view := widget.StripAnsi(app.dashboard.render(app.styles))
	if !strings.Contains(view, "▸") {
		t.Error("a collapsed investment account should render the ▸ affordance")
	}
	if strings.Contains(view, "AAA") {
		t.Error("a collapsed account should not render its holdings")
	}
}

func TestApp_Dashboard_ExpansionSurvivesReload(t *testing.T) {
	acctID := types.NewID()
	acct := &account.Account{ID: acctID, Name: "Brokerage", Type: account.TypeInvestment}
	holdings := []investment.Holding{{MarketValue: types.MustNewMoney("12000.00"), HasPricing: true}}

	// Starts collapsed (empty preference map); user expands it.
	app := dashboardToggleApp(t, acct, holdings, map[types.ID]bool{})
	app.handleDashboardKeys(tea.KeyPressMsg{Code: tea.KeyRight})
	if !app.dashboard.expandedAccounts[acctID] {
		t.Fatal("precondition: account should be expanded after Right")
	}

	// A dashboard reload (e.g. after posting a transaction) must NOT reset
	// the user's expansion back to the collapsed default.
	reload := dashboardLoadedMsg{data: &dashboardData{
		netWorth: app.dashboard.data.netWorth,
		investmentHoldings: map[types.ID]*investment.AccountValuation{
			acctID: {AccountID: acctID, Holdings: holdings},
		},
		securityTickers: map[types.ID]string{},
		payeeNames:      make(map[types.ID]string),
	}}
	model, _ := app.Update(reload)
	app = model.(*App)

	if !app.dashboard.expandedAccounts[acctID] {
		t.Error("a user's expansion must survive a dashboard reload")
	}
}

// The dashboard shows one net worth per currency. A brokerage that cannot be
// valued shows "error", its currency's net worth and assets total show "not
// available", and the other currency is unaffected.
func TestApp_RenderDashboard_PerCurrencyWithFailedRow(t *testing.T) {
	styles := widget.NewStyles()
	styles.Resize(140, 40)
	m := types.MustNewMoney
	app := &App{
		currentView: ViewDashboard,
		width:       140,
		height:      40,
		styles:      styles,
		dashboard: dashboardViewState{data: &dashboardData{
			netWorth: &report.NetWorth{
				Assets: []report.AccountBalance{
					{Name: "Northwind Brokerage", Type: "investment", Currency: "USD", Err: errors.New("boom")},
					{Name: "Fabrikam Sparkonto", Type: "savings", Currency: "EUR", Balance: m("40.00")},
				},
				Liabilities: []report.AccountBalance{
					{Name: "Contoso Card", Type: "credit_card", Currency: "USD", Balance: m("-30.00")},
				},
				Totals: []report.CurrencyTotal{
					{Currency: "EUR", Assets: m("40.00"), NetWorth: m("40.00"), Available: true, AssetsAvailable: true, LiabilitiesAvailable: true},
					{Currency: "USD", Liabilities: m("-30.00"), NetWorth: m("-30.00"), LiabilitiesAvailable: true},
				},
			},
			payeeNames: make(map[types.ID]string),
		}},
	}

	view := widget.StripAnsi(app.dashboard.render(app.styles))
	for _, want := range []string{
		"Net Worth (EUR):  €40.00",
		"Net Worth (USD):  not available",
		"Northwind Brokerage",
		"error",
		"Total (USD)",
		"-$30.00",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("dashboard lacks %q:\n%s", want, view)
		}
	}
}

// dashboardColumns renders the net-worth columns for a two-currency report:
// more asset rows than liability rows, so a layout that padded after the
// totals would pair the currencies wrongly.
func dashboardColumns(t *testing.T, width int) string {
	t.Helper()
	styles := widget.NewStyles()
	styles.Resize(width+20, 40)
	m := types.MustNewMoney
	app := &App{styles: styles}
	nw := &report.NetWorth{
		Assets: []report.AccountBalance{
			{Name: "Fabrikam Sparkonto with a long name", Type: "savings", Currency: "EUR", Balance: m("40.00")},
			{Name: "Contoso Checking with a long name", Type: "checking", Currency: "USD", Balance: m("100.00")},
			{Name: "Tailspin Yen Account with a long name", Type: "savings", Currency: "JPY", Balance: m("-100000.00")},
		},
		Liabilities: []report.AccountBalance{
			{Name: "Contoso Card", Type: "credit_card", Currency: "USD", Balance: m("-30.00")},
		},
		Totals: []report.CurrencyTotal{
			{Currency: "EUR", Assets: m("40.00"), NetWorth: m("40.00"), Available: true, AssetsAvailable: true, LiabilitiesAvailable: true, Estimated: true},
			{Currency: "JPY", Assets: m("-100000.00"), NetWorth: m("-100000.00"), Available: true, AssetsAvailable: true, LiabilitiesAvailable: true},
			{Currency: "USD", Assets: m("100.00"), Liabilities: m("-30.00"), NetWorth: m("70.00"), Available: true, AssetsAvailable: true, LiabilitiesAvailable: true},
		},
	}
	return widget.StripAnsi(renderAssetLiabilityColumns(app.styles, nw, width, &app.dashboard, nil))
}

// Each currency's assets total and liabilities total are on one row.
func TestRenderAssetLiabilityColumns_TotalsShareARow(t *testing.T) {
	out := dashboardColumns(t, 120)
	for _, cur := range []string{"EUR", "JPY", "USD"} {
		var row string
		for line := range strings.SplitSeq(out, "\n") {
			if strings.Contains(line, "Total ("+cur+")") {
				row = line
				break
			}
		}
		if n := strings.Count(row, "Total ("+cur+")"); n != 2 {
			t.Errorf("row for %s holds %d of its totals, want 2 on one row: %q\n%s", cur, n, row, out)
		}
	}
}

// Only the assets total carries "~": only valued accounts can be estimated.
func TestRenderAssetLiabilityColumns_EstimatedAssetsTotal(t *testing.T) {
	out := dashboardColumns(t, 120)
	for line := range strings.SplitSeq(out, "\n") {
		if strings.Contains(line, "Total (EUR)") {
			if !strings.Contains(line, "~€40.00") {
				t.Errorf("EUR assets total is not marked estimated: %q", line)
			}
			if strings.Count(line, "~") != 1 {
				t.Errorf("the liabilities total carries ~ too: %q", line)
			}
		}
	}
}

// At an 80-column terminal no row is wider than the two columns, even with a
// long name next to a wide signed amount in a currency code.
func TestRenderAssetLiabilityColumns_FitsNarrowWidth(t *testing.T) {
	const width = 60 // an 80-column terminal's content width
	colWidth := max((width-6)/2, 20)
	out := dashboardColumns(t, width)
	for line := range strings.SplitSeq(out, "\n") {
		if w := lipgloss.Width(line); w > 2*colWidth+2 {
			t.Errorf("row is %d wide, over %d: %q", w, 2*colWidth+2, line)
		}
	}
	// The assets column must hold its own row: the wide amount ends inside
	// it. (The row text before it is ASCII, so the byte offset is the cell.)
	const amount = "JPY -100000.00"
	found := false
	for line := range strings.SplitSeq(out, "\n") {
		if i := strings.Index(line, amount); i >= 0 {
			found = true
			if end := i + len(amount); end > colWidth {
				t.Errorf("assets row ends at cell %d, past the %d-cell column: %q", end, colWidth, line)
			}
		}
	}
	if !found {
		t.Errorf("the wide amount was cut:\n%s", out)
	}
}

// The total-return line and the holdings under a brokerage use its currency.
func TestDashboardTRAndHoldings_UseAccountCurrency(t *testing.T) {
	styles := widget.NewStyles()
	styles.Resize(120, 40)
	id := types.NewID()
	app := &App{styles: styles, dashboard: dashboardViewState{data: &dashboardData{
		investmentHoldings: map[types.ID]*investment.AccountValuation{
			id: {
				TotalReturn: types.MustNewMoney("12.50"),
				Holdings:    []investment.Holding{{SecurityID: types.NewID(), Shares: types.MustNewQuantity("3"), MarketValue: types.MustNewMoney("300.00")}},
			},
		},
	}}}

	if tr := widget.StripAnsi(app.dashboard.renderTRLine(app.styles, id, "EUR", 40)); !strings.Contains(tr, "€12.50") || strings.Contains(tr, "$") {
		t.Errorf("TR line = %q, want euros", tr)
	}
	holdings := widget.StripAnsi(strings.Join(app.dashboard.renderHoldings(app.styles, id, "EUR", 40), "\n"))
	if !strings.Contains(holdings, "€300.00") || strings.Contains(holdings, "$") {
		t.Errorf("holdings = %q, want euros", holdings)
	}
}

// A name of wide characters (2 cells each) is cut and padded in cells: fmt
// padding counts runes, so the row would pass the column and the LIABILITIES
// column would move right.
func TestRenderAssetLiabilityColumns_WideNamesFit(t *testing.T) {
	const width = 60
	colWidth := max((width-6)/2, 20)
	styles := widget.NewStyles()
	styles.Resize(width+20, 40)
	m := types.MustNewMoney
	nw := &report.NetWorth{
		Assets: []report.AccountBalance{
			{Name: "東京銀行普通預金口座の長い名前", Type: "savings", Currency: "USD", Balance: m("12345.67")},
			{Name: "東京銀行", Type: "checking", Currency: "USD", Balance: m("100.00")},
		},
		Liabilities: []report.AccountBalance{
			{Name: "架空カード会社のクレジットカード", Type: "credit_card", Currency: "USD", Balance: m("-30.00")},
		},
		Totals: []report.CurrencyTotal{
			{Currency: "USD", Assets: m("12445.67"), Liabilities: m("-30.00"), NetWorth: m("12415.67"), Available: true, AssetsAvailable: true, LiabilitiesAvailable: true},
		},
	}
	app := &App{styles: styles}
	out := widget.StripAnsi(renderAssetLiabilityColumns(app.styles, nw, width, &app.dashboard, nil))
	for line := range strings.SplitSeq(out, "\n") {
		if w := lipgloss.Width(line); w > 2*colWidth+2 {
			t.Errorf("row is %d cells, over %d: %q", w, 2*colWidth+2, line)
		}
		for _, amount := range []string{"$12345.67", "$100.00"} {
			if before, _, ok := strings.Cut(line, amount); ok {
				if end := lipgloss.Width(before) + len(amount); end > colWidth {
					t.Errorf("assets row ends at cell %d, past the %d-cell column: %q", end, colWidth, line)
				}
			}
		}
	}
}

// Every holdings row ends its amount in the same column, also when the
// holding has no price and its amount gets a "~": the ticker is cut and
// padded to one width, measured after the "~" is added.
func TestRenderHoldings_AmountsLineUp(t *testing.T) {
	const colWidth = 30
	acctID := types.NewID()
	priced, unpriced := types.NewID(), types.NewID()
	s := dashboardViewState{data: &dashboardData{
		investmentHoldings: map[types.ID]*investment.AccountValuation{
			acctID: {Holdings: []investment.Holding{
				{SecurityID: priced, MarketValue: types.MustNewMoney("2000.00"), HasPricing: true},
				{SecurityID: unpriced, MarketValue: types.MustNewMoney("1000.00"), HasPricing: false},
			}},
		},
		securityTickers: map[types.ID]string{
			priced:   "EXAMPLE TOTAL MARKET INDEX FUND",
			unpriced: "EXAMPLE INTERNATIONAL INDEX FUND",
		},
	}}

	lines := s.renderHoldings(widget.NewStyles(), acctID, "USD", colWidth)
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2: %q", len(lines), lines)
	}
	ends := map[int]bool{}
	for _, line := range lines {
		plain := widget.StripAnsi(line)
		if w := lipgloss.Width(plain); w > colWidth {
			t.Errorf("row is %d cells, over the %d-cell column: %q", w, colWidth, plain)
		}
		ends[lipgloss.Width(strings.TrimRight(plain, " "))] = true
	}
	if len(ends) != 1 {
		t.Errorf("the amounts end in different columns %v:\n%s", ends, widget.StripAnsi(strings.Join(lines, "\n")))
	}
}
