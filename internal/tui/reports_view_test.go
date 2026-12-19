package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/haskovec/tmoney/internal/report"
	"github.com/haskovec/tmoney/internal/tui/sidebar"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

func TestApp_RenderReports_Loading(t *testing.T) {
	styles := widget.NewStyles()
	styles.Resize(100, 30)
	app := &App{
		currentView: ViewReports,
		width:       100,
		height:      30,
		styles:      styles,
		reports:     reportsViewState{data: nil},
	}

	view := app.reports.render(app.styles, app.height, reportsLook{dark: true})
	if !contains(view, "Loading") {
		t.Errorf("reports.render should show loading when data is nil, got: %q", view)
	}
}

func TestApp_RenderNetWorthReport(t *testing.T) {
	styles := widget.NewStyles()
	styles.Resize(120, 30)

	app := &App{
		currentView: ViewReports,
		width:       120,
		height:      30,
		styles:      styles,
		reports: reportsViewState{data: &reportsViewData{
			rtype: reportTypeNetWorth,
			netWorth: &report.NetWorth{
				AsOfDate: types.Today().Time(),
				Assets: []report.AccountBalance{
					{Name: "Checking", Balance: types.MustNewMoney("5000.00")},
					{Name: "Savings", Balance: types.MustNewMoney("10000.00")},
				},
				Liabilities: []report.AccountBalance{
					{Name: "Visa", Balance: types.MustNewMoney("-1500.00")},
				},
				Totals: usdTotals(types.MustNewMoney("15000.00"), types.MustNewMoney("-1500.00"), types.MustNewMoney("13500.00")),
			},
		}},
	}

	view := app.reports.renderNetWorth(app.styles)

	if !contains(view, "NET WORTH REPORT") {
		t.Error("reports.renderNetWorth should contain 'NET WORTH REPORT'")
	}
	if !contains(view, "$13500.00") {
		t.Error("reports.renderNetWorth should contain net worth '$13500.00'")
	}
	if !contains(view, "ASSETS") {
		t.Error("reports.renderNetWorth should contain 'ASSETS'")
	}
	if !contains(view, "LIABILITIES") {
		t.Error("reports.renderNetWorth should contain 'LIABILITIES'")
	}
	if !contains(view, "Checking") {
		t.Error("reports.renderNetWorth should contain 'Checking'")
	}
	if !contains(view, "Savings") {
		t.Error("reports.renderNetWorth should contain 'Savings'")
	}
	if !contains(view, "Visa") {
		t.Error("reports.renderNetWorth should contain 'Visa'")
	}
	// Liabilities render their raw signed balance under the LIABILITIES
	// heading: the -1500 stored balance (a debt) displays as '-$1500.00'.
	if !contains(view, "-$1500.00") {
		t.Error("reports.renderNetWorth should display the signed liability balance '-$1500.00'")
	}
}

func TestApp_RenderNetWorthReport_NegativeNetWorth(t *testing.T) {
	styles := widget.NewStyles()
	styles.Resize(100, 30)

	app := &App{
		currentView: ViewReports,
		width:       100,
		height:      30,
		styles:      styles,
		reports: reportsViewState{data: &reportsViewData{
			rtype: reportTypeNetWorth,
			netWorth: &report.NetWorth{
				AsOfDate:    types.Today().Time(),
				Assets:      nil,
				Liabilities: []report.AccountBalance{{Name: "Loan", Balance: types.MustNewMoney("-5000.00")}},
				Totals:      usdTotals(types.MustNewMoney("0"), types.MustNewMoney("-5000.00"), types.MustNewMoney("-5000.00")),
			},
		}},
	}

	view := app.reports.renderNetWorth(app.styles)
	if !contains(view, "-$5000.00") {
		t.Error("reports.renderNetWorth should show negative net worth")
	}
}

func TestApp_RenderNetWorthReport_NoData(t *testing.T) {
	styles := widget.NewStyles()
	styles.Resize(100, 30)

	app := &App{
		currentView: ViewReports,
		width:       100,
		height:      30,
		styles:      styles,
		reports: reportsViewState{data: &reportsViewData{
			rtype:    reportTypeNetWorth,
			netWorth: nil,
		}},
	}

	view := app.reports.renderNetWorth(app.styles)
	if !contains(view, "No net worth data") {
		t.Error("reports.renderNetWorth should show 'No net worth data' when nil")
	}
}

func TestApp_RenderSpendingReport(t *testing.T) {
	styles := widget.NewStyles()
	styles.Resize(120, 30)

	app := &App{
		currentView: ViewReports,
		width:       120,
		height:      30,
		styles:      styles,
		reports: reportsViewState{data: &reportsViewData{
			rtype: reportTypeSpending,
			year:  2024,
			month: 1,
			spending: &report.Spending{
				Period: "January 2024",
				Sections: []report.SpendingSection{{
					Currency: "USD",
					Total:    types.MustNewMoney("3000.00"),
					Categories: []report.CategorySpending{
						{
							Name:       "Housing",
							Amount:     types.MustNewMoney("1500.00"),
							Percentage: 50.0,
							Subcategories: []report.CategorySpending{
								{Name: "Rent", Amount: types.MustNewMoney("1500.00")},
							},
						},
						{
							Name:       "Food",
							Amount:     types.MustNewMoney("1000.00"),
							Percentage: 33.3,
							Subcategories: []report.CategorySpending{
								{Name: "Groceries", Amount: types.MustNewMoney("700.00")},
								{Name: "Restaurants", Amount: types.MustNewMoney("300.00")},
							},
						},
						{
							Name:       "Transportation",
							Amount:     types.MustNewMoney("500.00"),
							Percentage: 16.7,
						},
					},
				}},
			},
		}},
	}

	view := app.reports.renderSpending(app.styles)

	if !contains(view, "SPENDING BY CATEGORY") {
		t.Error("reports.renderSpending should contain 'SPENDING BY CATEGORY'")
	}
	if !contains(view, "January 2024") {
		t.Error("reports.renderSpending should contain 'January 2024'")
	}
	if !contains(view, "Housing") {
		t.Error("reports.renderSpending should contain 'Housing'")
	}
	if !contains(view, "Food") {
		t.Error("reports.renderSpending should contain 'Food'")
	}
	if !contains(view, "Transportation") {
		t.Error("reports.renderSpending should contain 'Transportation'")
	}
	if !contains(view, "Rent") {
		t.Error("reports.renderSpending should contain subcategory 'Rent'")
	}
	if !contains(view, "Groceries") {
		t.Error("reports.renderSpending should contain subcategory 'Groceries'")
	}
	if !contains(view, "TOTAL") {
		t.Error("reports.renderSpending should contain 'TOTAL'")
	}
	if !contains(view, "$3000.00") {
		t.Error("reports.renderSpending should contain total '$3000.00'")
	}
}

func TestApp_RenderSpendingReport_Empty(t *testing.T) {
	styles := widget.NewStyles()
	styles.Resize(100, 30)

	app := &App{
		currentView: ViewReports,
		width:       100,
		height:      30,
		styles:      styles,
		reports: reportsViewState{data: &reportsViewData{
			rtype:    reportTypeSpending,
			year:     2024,
			month:    6,
			spending: &report.Spending{Period: "June 2024"},
		}},
	}

	view := app.reports.renderSpending(app.styles)
	if !contains(view, "No spending data") {
		t.Error("reports.renderSpending should show 'No spending data' when empty")
	}
}

func TestApp_RenderSpendingReport_NoData(t *testing.T) {
	styles := widget.NewStyles()
	styles.Resize(100, 30)

	app := &App{
		currentView: ViewReports,
		width:       100,
		height:      30,
		styles:      styles,
		reports: reportsViewState{data: &reportsViewData{
			rtype:    reportTypeSpending,
			spending: nil,
		}},
	}

	view := app.reports.renderSpending(app.styles)
	if !contains(view, "No spending data") {
		t.Error("reports.renderSpending should show 'No spending data' when nil")
	}
}

func TestRenderSpendingBar(t *testing.T) {
	tests := []struct {
		name     string
		pct      float64
		maxWidth int
		filled   int
		unfilled int
	}{
		{"50% of 20", 50.0, 20, 10, 10},
		{"100% of 10", 100.0, 10, 10, 0},
		{"0% of 10", 0.0, 10, 0, 10},
		{"25% of 20", 25.0, 20, 5, 15},
		{"zero width", 50.0, 0, 0, 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bar := renderSpendingBar(tt.pct, tt.maxWidth)
			if tt.maxWidth == 0 {
				if bar != "" {
					t.Errorf("expected empty string for zero width, got %q", bar)
				}
				return
			}
			expectedLen := tt.maxWidth
			// Count runes since we use Unicode block chars
			runeCount := 0
			for range bar {
				runeCount++
			}
			if runeCount != expectedLen {
				t.Errorf("bar length = %d runes, want %d", runeCount, expectedLen)
			}
		})
	}
}

func TestApp_GetAdjacentPeriods_Monthly(t *testing.T) {
	app := &App{
		reports: reportsViewState{data: &reportsViewData{
			year:  2024,
			month: 3, // March
		}},
	}

	prev, next := app.reports.adjacentPeriods()
	if !contains(prev, "Feb") || !contains(prev, "2024") {
		t.Errorf("previous period = %q, want Feb 2024", prev)
	}
	if !contains(next, "Apr") || !contains(next, "2024") {
		t.Errorf("next period = %q, want Apr 2024", next)
	}
}

func TestApp_GetAdjacentPeriods_MonthlyYearWrap(t *testing.T) {
	// January wraps to December of previous year
	app := &App{
		reports: reportsViewState{data: &reportsViewData{
			year:  2024,
			month: 1,
		}},
	}

	prev, next := app.reports.adjacentPeriods()
	if !contains(prev, "Dec") || !contains(prev, "2023") {
		t.Errorf("previous period = %q, want Dec 2023", prev)
	}
	if !contains(next, "Feb") || !contains(next, "2024") {
		t.Errorf("next period = %q, want Feb 2024", next)
	}

	// December wraps to January of next year
	app.reports.data.month = 12
	prev, next = app.reports.adjacentPeriods()
	if !contains(prev, "Nov") || !contains(prev, "2024") {
		t.Errorf("previous period = %q, want Nov 2024", prev)
	}
	if !contains(next, "Jan") || !contains(next, "2025") {
		t.Errorf("next period = %q, want Jan 2025", next)
	}
}

func TestApp_GetAdjacentPeriods_Yearly(t *testing.T) {
	app := &App{
		reports: reportsViewState{data: &reportsViewData{
			year:  2024,
			month: 0, // yearly
		}},
	}

	prev, next := app.reports.adjacentPeriods()
	if prev != "2023" {
		t.Errorf("previous period = %q, want %q", prev, "2023")
	}
	if next != "2025" {
		t.Errorf("next period = %q, want %q", next, "2025")
	}
}

func TestApp_GetAdjacentPeriods_Nil(t *testing.T) {
	app := &App{
		reports: reportsViewState{data: nil},
	}

	prev, next := app.reports.adjacentPeriods()
	if prev != "" || next != "" {
		t.Errorf("expected empty strings for nil reports, got %q, %q", prev, next)
	}
}

func TestApp_HandleReportsKeys_SwitchReportTypes(t *testing.T) {
	app := &App{
		currentView: ViewReports,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
		reports: reportsViewState{data: &reportsViewData{
			rtype: reportTypeNetWorth,
			year:  2024,
			month: 6,
		}},
	}

	// Press 's' to switch to spending
	sKey := tea.KeyPressMsg{Code: 's', Text: "s"}
	_, cmd := app.Update(sKey)
	if cmd == nil {
		t.Error("pressing 's' should return a command to load spending data")
	}

	// Now set to spending and press 'n' to switch to net worth
	app.reports.data.rtype = reportTypeSpending
	nKey := tea.KeyPressMsg{Code: 'n', Text: "n"}
	_, cmd = app.Update(nKey)
	if cmd == nil {
		t.Error("pressing 'n' should return a command to load net worth data")
	}
}

func TestApp_HandleReportsKeys_PeriodNavigation(t *testing.T) {
	app := &App{
		currentView: ViewReports,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
		reports: reportsViewState{data: &reportsViewData{
			rtype: reportTypeSpending,
			year:  2024,
			month: 6,
		}},
	}

	// Press left to go to previous period
	leftKey := tea.KeyPressMsg{Code: tea.KeyLeft}
	_, cmd := app.Update(leftKey)
	if cmd == nil {
		t.Error("pressing left should return a command for previous period")
	}

	// Press right to go to next period
	rightKey := tea.KeyPressMsg{Code: tea.KeyRight}
	_, cmd = app.Update(rightKey)
	if cmd == nil {
		t.Error("pressing right should return a command for next period")
	}
}

func TestApp_HandleReportsKeys_PeriodNav_NetWorthIgnored(t *testing.T) {
	app := &App{
		currentView: ViewReports,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
		reports: reportsViewState{data: &reportsViewData{
			rtype: reportTypeNetWorth,
			year:  2024,
			month: 6,
		}},
	}

	// Period navigation should be ignored for net worth reports
	leftKey := tea.KeyPressMsg{Code: tea.KeyLeft}
	_, cmd := app.Update(leftKey)
	if cmd != nil {
		t.Error("period navigation should be ignored for net worth reports")
	}
}

func TestApp_HandleReportsKeys_YearlyToggle(t *testing.T) {
	app := &App{
		currentView: ViewReports,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
		reports: reportsViewState{data: &reportsViewData{
			rtype: reportTypeSpending,
			year:  2024,
			month: 6,
		}},
	}

	// Press 'y' to toggle to yearly view
	yKey := tea.KeyPressMsg{Code: 'y', Text: "y"}
	_, cmd := app.Update(yKey)
	if cmd == nil {
		t.Error("pressing 'y' should return a command to load yearly data")
	}
}

func TestApp_HandleReportsKeys_MonthlyToggle(t *testing.T) {
	app := &App{
		currentView: ViewReports,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
		reports: reportsViewState{data: &reportsViewData{
			rtype: reportTypeSpending,
			year:  2024,
			month: 0, // yearly
		}},
	}

	// Press 'm' to toggle to monthly view
	mKey := tea.KeyPressMsg{Code: 'm', Text: "m"}
	_, cmd := app.Update(mKey)
	if cmd == nil {
		t.Error("pressing 'm' should return a command to load monthly data")
	}
}

func TestApp_HandleReportsKeys_NilReports(t *testing.T) {
	app := &App{
		currentView: ViewReports,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
		reports:     reportsViewState{data: nil},
	}

	// Should not panic
	leftKey := tea.KeyPressMsg{Code: tea.KeyLeft}
	_, cmd := app.Update(leftKey)
	if cmd != nil {
		t.Error("should return nil command when reports is nil")
	}
}

func TestApp_Update_ReportsViewDataLoaded(t *testing.T) {
	app := &App{
		currentView: ViewReports,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
	}

	data := &reportsViewData{
		rtype: reportTypeNetWorth,
		netWorth: &report.NetWorth{
			Totals: usdTotals(types.MustNewMoney("10000"), types.ZeroMoney, types.MustNewMoney("10000")),
		},
	}

	msg := reportsViewDataLoadedMsg{data: data}
	model, cmd := app.Update(msg)
	updatedApp := model.(*App)

	if cmd != nil {
		t.Error("reportsViewDataLoadedMsg should not return a command")
	}
	if updatedApp.reports.data == nil {
		t.Fatal("reports data should be set")
	}
	if updatedApp.reports.data.rtype != reportTypeNetWorth {
		t.Errorf("report type = %v, want net worth", updatedApp.reports.data.rtype)
	}
}

func TestApp_ReportsPreviousPeriod_Monthly(t *testing.T) {
	app := &App{
		reports: reportsViewState{data: &reportsViewData{
			rtype: reportTypeSpending,
			year:  2024,
			month: 3,
		}},
	}

	cmd := app.reports.previousPeriod(app.reportsDeps())
	if cmd == nil {
		t.Error("reports.previousPeriod should return a command")
	}
}

func TestApp_ReportsPreviousPeriod_MonthlyJanuaryWrap(t *testing.T) {
	app := &App{
		reports: reportsViewState{data: &reportsViewData{
			rtype: reportTypeSpending,
			year:  2024,
			month: 1,
		}},
	}

	cmd := app.reports.previousPeriod(app.reportsDeps())
	if cmd == nil {
		t.Error("reports.previousPeriod should return a command for January wrap")
	}
}

func TestApp_ReportsNextPeriod_Monthly(t *testing.T) {
	app := &App{
		reports: reportsViewState{data: &reportsViewData{
			rtype: reportTypeSpending,
			year:  2024,
			month: 3,
		}},
	}

	cmd := app.reports.nextPeriod(app.reportsDeps())
	if cmd == nil {
		t.Error("reports.nextPeriod should return a command")
	}
}

func TestApp_ReportsNextPeriod_MonthlyDecemberWrap(t *testing.T) {
	app := &App{
		reports: reportsViewState{data: &reportsViewData{
			rtype: reportTypeSpending,
			year:  2024,
			month: 12,
		}},
	}

	cmd := app.reports.nextPeriod(app.reportsDeps())
	if cmd == nil {
		t.Error("reports.nextPeriod should return a command for December wrap")
	}
}

func TestApp_ReportsPeriodNav_Nil(t *testing.T) {
	app := &App{
		reports: reportsViewState{data: nil},
	}

	cmd := app.reports.previousPeriod(app.reportsDeps())
	if cmd != nil {
		t.Error("reports.previousPeriod should return nil for nil reports")
	}

	cmd = app.reports.nextPeriod(app.reportsDeps())
	if cmd != nil {
		t.Error("reports.nextPeriod should return nil for nil reports")
	}
}

func TestApp_ReportsPeriodNav_NetWorthIgnored(t *testing.T) {
	app := &App{
		reports: reportsViewState{data: &reportsViewData{
			rtype: reportTypeNetWorth,
		}},
	}

	cmd := app.reports.previousPeriod(app.reportsDeps())
	if cmd != nil {
		t.Error("reports.previousPeriod should return nil for net worth")
	}

	cmd = app.reports.nextPeriod(app.reportsDeps())
	if cmd != nil {
		t.Error("reports.nextPeriod should return nil for net worth")
	}
}

func TestApp_RenderReports_DispatchesCorrectly(t *testing.T) {
	styles := widget.NewStyles()
	styles.Resize(120, 30)

	// Test net worth dispatch
	app := &App{
		currentView: ViewReports,
		width:       120,
		height:      30,
		styles:      styles,
		reports: reportsViewState{data: &reportsViewData{
			rtype: reportTypeNetWorth,
			netWorth: &report.NetWorth{
				AsOfDate: types.Today().Time(),
				Totals:   usdTotals(types.MustNewMoney("1000"), types.ZeroMoney, types.MustNewMoney("1000")),
			},
		}},
	}

	view := app.reports.render(app.styles, app.height, reportsLook{dark: true})
	if !contains(view, "NET WORTH REPORT") {
		t.Error("reports.render should dispatch to net worth report")
	}

	// Test spending dispatch
	app.reports.data = &reportsViewData{
		rtype:    reportTypeSpending,
		year:     2024,
		month:    1,
		spending: &report.Spending{Period: "January 2024"},
	}

	view = app.reports.render(app.styles, app.height, reportsLook{dark: true})
	if !contains(view, "SPENDING BY CATEGORY") {
		t.Error("reports.render should dispatch to spending report")
	}
}

func TestApp_RenderNetWorthReport_ImprovedNoData(t *testing.T) {
	styles := widget.NewStyles()
	styles.Resize(100, 30)

	app := &App{
		currentView: ViewReports,
		width:       100,
		height:      30,
		styles:      styles,
		reports: reportsViewState{data: &reportsViewData{
			rtype:    reportTypeNetWorth,
			netWorth: nil,
		}},
	}

	view := app.reports.renderNetWorth(app.styles)
	if !contains(view, "Add accounts to get started") {
		t.Error("reports.renderNetWorth should show helpful message when nil")
	}
}

func TestApp_RenderSpendingReport_ImprovedNoData(t *testing.T) {
	styles := widget.NewStyles()
	styles.Resize(100, 30)

	app := &App{
		currentView: ViewReports,
		width:       100,
		height:      30,
		styles:      styles,
		reports: reportsViewState{data: &reportsViewData{
			rtype:    reportTypeSpending,
			spending: nil,
		}},
	}

	view := app.reports.renderSpending(app.styles)
	if !contains(view, "Add transactions to see reports") {
		t.Error("reports.renderSpending should show helpful message when nil")
	}
}

func TestApp_HandleReportsKeys_TransferToggle(t *testing.T) {
	app := &App{
		currentView: ViewReports,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
		reports: reportsViewState{data: &reportsViewData{
			rtype: reportTypeSpending,
			year:  2024,
			month: 6,
		}},
	}

	tKey := tea.KeyPressMsg{Code: 't', Text: "t"}

	// Pressing 't' on the spending report returns a reload command.
	_, cmd := app.Update(tKey)
	if cmd == nil {
		t.Fatal("pressing 't' on the spending report should return a reload command")
	}
	// Running the command flips includeTransfers on, even with no report
	// service wired up (the flag is set before the service is consulted).
	model, _ := app.Update(cmd())
	updated := model.(*App)
	if !updated.reports.data.includeTransfers {
		t.Errorf("running the reload command should set includeTransfers=true")
	}

	// Pressing 't' again flips it back off.
	_, cmd = updated.Update(tKey)
	if cmd == nil {
		t.Fatal("pressing 't' again should return a reload command")
	}
	model, _ = updated.Update(cmd())
	if model.(*App).reports.data.includeTransfers {
		t.Errorf("pressing 't' again should clear includeTransfers")
	}

	// On the net worth report, 't' is ignored.
	app.reports.data = &reportsViewData{rtype: reportTypeNetWorth, year: 2024, month: 6}
	if _, cmd = app.Update(tKey); cmd != nil {
		t.Error("pressing 't' on the net worth report should be ignored")
	}
}

func TestApp_RenderSpendingReport_IncludeTransfersSuffix(t *testing.T) {
	styles := widget.NewStyles()
	styles.Resize(120, 30)

	app := &App{
		currentView: ViewReports,
		width:       120,
		height:      30,
		styles:      styles,
		reports: reportsViewState{data: &reportsViewData{
			rtype:            reportTypeSpending,
			year:             2024,
			month:            1,
			includeTransfers: true,
			spending: &report.Spending{
				Period: "January 2024",
				Sections: []report.SpendingSection{{
					Currency: "USD",
					Total:    types.MustNewMoney("500.00"),
					Categories: []report.CategorySpending{
						{Name: "Card Payment", Amount: types.MustNewMoney("500.00"), Percentage: 100.0},
					},
				}},
			},
		}},
	}

	view := app.reports.renderSpending(app.styles)
	if !contains(view, "(incl. transfers)") {
		t.Errorf("reports.renderSpending with includeTransfers should show the '(incl. transfers)' suffix; got:\n%s", view)
	}
	if !contains(view, "t transfers") {
		t.Errorf("reports.renderSpending footer should hint the 't transfers' toggle; got:\n%s", view)
	}

	// Without the flag the suffix disappears (the footer hint stays).
	app.reports.data.includeTransfers = false
	view = app.reports.renderSpending(app.styles)
	if contains(view, "(incl. transfers)") {
		t.Errorf("reports.renderSpending without includeTransfers must not show the suffix; got:\n%s", view)
	}
	if !contains(view, "t transfers") {
		t.Errorf("reports.renderSpending footer should always hint the 't transfers' toggle; got:\n%s", view)
	}
}

func TestApp_ReportsView_IncludeTransfersSessionState(t *testing.T) {
	// newApp returns a spending-report app with includeTransfers already on.
	// No report service is wired up, so only the threaded flag matters — the
	// reload command still returns a reportsViewDataLoadedMsg carrying it.
	newApp := func() *App {
		return &App{
			currentView: ViewReports,
			keys:        defaultKeyMap(),
			menubar:     widget.NewMenuBar(),
			statusbar:   widget.NewStatusBar(),
			sidebar:     sidebar.New(),
			reports: reportsViewState{data: &reportsViewData{
				rtype:            reportTypeSpending,
				year:             2024,
				month:            6,
				includeTransfers: true,
			}},
		}
	}

	// applyKey presses a key and applies the resulting reload command,
	// returning the reports state after the reload.
	applyKey := func(t *testing.T, app *App, key tea.KeyPressMsg) *reportsViewData {
		t.Helper()
		_, cmd := app.Update(key)
		if cmd == nil {
			t.Fatalf("key %v should return a reload command", key)
		}
		model, _ := app.Update(cmd())
		return model.(*App).reports.data
	}

	t.Run("preserved across report-type and period navigation", func(t *testing.T) {
		cases := []struct {
			name string
			key  tea.KeyPressMsg
		}{
			{"s (spending)", tea.KeyPressMsg{Code: 's', Text: "s"}},
			{"y (yearly)", tea.KeyPressMsg{Code: 'y', Text: "y"}},
			{"n (net worth)", tea.KeyPressMsg{Code: 'n', Text: "n"}},
			{"i (holdings)", tea.KeyPressMsg{Code: 'i', Text: "i"}},
			{"left (prev period)", tea.KeyPressMsg{Code: tea.KeyLeft}},
			{"right (next period)", tea.KeyPressMsg{Code: tea.KeyRight}},
		}
		for _, tc := range cases {
			if r := applyKey(t, newApp(), tc.key); !r.includeTransfers {
				t.Errorf("pressing %s must preserve includeTransfers", tc.name)
			}
		}
	})

	t.Run("reset to false on a fresh entry via the Spending menu", func(t *testing.T) {
		app := newApp() // includeTransfers currently true
		_, cmd := app.handleMenuAction(widget.MenuActionSpendingByCategory, "")
		if cmd == nil {
			t.Fatal("MenuActionSpendingByCategory should return a reload command")
		}
		model, _ := app.Update(cmd())
		if model.(*App).reports.data.includeTransfers {
			t.Error("a fresh entry via the Spending menu must reset includeTransfers to false")
		}
	})
}

// TestApp_RenderNetWorthReport_TitleRowFitsTheContentWidth pins the header to
// one terminal line. The padding between the title and the "As of" date used to
// be sized from the bare date, while the row rendered "As of: " in front of it,
// so the row was seven cells too wide and the terminal wrapped the year onto
// the next line.
func TestApp_RenderNetWorthReport_TitleRowFitsTheContentWidth(t *testing.T) {
	styles := widget.NewStyles()
	styles.Resize(120, 30)

	app := &App{
		currentView: ViewReports,
		width:       120,
		height:      30,
		styles:      styles,
		reports: reportsViewState{data: &reportsViewData{
			rtype: reportTypeNetWorth,
			netWorth: &report.NetWorth{
				AsOfDate: types.Today().Time(),
				Totals:   usdTotals(types.MustNewMoney("0.00"), types.ZeroMoney, types.MustNewMoney("0.00")),
			},
		}},
	}

	var titleLine string
	for line := range strings.SplitSeq(app.reports.renderNetWorth(app.styles), "\n") {
		if strings.Contains(line, "NET WORTH REPORT") {
			titleLine = line
			break
		}
	}
	if titleLine == "" {
		t.Fatal("no line contains the report title")
	}
	if !strings.Contains(titleLine, "As of:") {
		t.Fatal("the As-of date must share the title's line")
	}
	if w, limit := lipgloss.Width(titleLine), styles.ContentWidth(); w > limit {
		t.Errorf("title row is %d cells wide, content area is %d: the terminal wraps it", w, limit)
	}
}

// Reports' net-worth view is a plain report: it shows no investment detail
// (no ▸/▾ marker, no total-return line, no holdings), whatever the Dashboard
// has loaded or expanded. Here the Dashboard has Brokerage A expanded, with the
// holding AAA, and Brokerage B collapsed, with BBB; Reports shows neither.
func TestReportsNetWorth_IsAPlainReport(t *testing.T) {
	app, _ := dashboardMouseApp(t)
	app.currentView = ViewReports
	app.reports.data = &reportsViewData{rtype: reportTypeNetWorth, netWorth: app.dashboard.data.netWorth}
	e, ok := viewFor(ViewReports)
	if !ok {
		t.Fatal("no view table entry for ViewReports")
	}
	out := widget.StripAnsi(e.render(app))
	for _, detail := range []string{"▸", "▾", "TR ", "AAA", "BBB"} {
		if strings.Contains(out, detail) {
			t.Errorf("the net-worth report shows %q, investment detail from the Dashboard:\n%s", detail, out)
		}
	}
	for _, acct := range []string{"Brokerage A", "Brokerage B", "Checking", "Visa"} {
		if !strings.Contains(out, acct) {
			t.Errorf("the net-worth report does not list %q:\n%s", acct, out)
		}
	}
}
