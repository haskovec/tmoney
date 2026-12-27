package tui

import (
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/tui/widget"
)

// viewEntry is one view and the glue App supplies for it. Every per-view fact
// the code needs lives here, so adding a view is adding one entry, and the
// guard in views_guard_test.go fails if the entry is missing.
type viewEntry struct {
	id   View
	name string // View.String(); shown in the status bar and test failures

	// fullScreen views paint without the sidebar and take the whole width.
	// Both renderContent and handleMouseContent read this one flag.
	fullScreen bool

	render func(*App) string
	onKey  func(*App, tea.KeyPressMsg) (tea.Model, tea.Cmd)
	hints  func(*App) string // the status-bar key hints

	// searching reports whether the view's search or filter is being typed.
	// While it is, the view's onKey takes every key but the global commands
	// (see searchTakesKey), and a paste goes into the query. It is nil for a
	// view with no search.
	searching func(*App) bool

	// claimsEsc reports whether Esc goes back one level inside the view now:
	// it closes a detail, a drill-down, a kept search or a filter, and the
	// view stays. Then the global Esc gives the key to onKey; else Esc goes
	// back to the view before. It is nil for a view whose Esc always goes
	// back. A view key handler that has an Esc branch needs it, or the
	// global Esc takes the key first (TestGuard_EveryEscBranchIsReached).
	claimsEsc func(*App) bool

	shortcuts func() shortcutSection // the view's section in the help overlay

	// table is the widget the mouse and the wheel address in this view. A
	// func, not a field, because Prices and Portfolio pick between two tables
	// by mode. It is nil for a view with no table.
	table func(*App) *widget.Table

	// tableRowOffset returns the content rows above the table: the base
	// (baseTableRowOffset) plus any rows the view draws between its title and
	// its separator. The mouse code turns a click's Y into a table row with
	// it, so it must count what render draws. It is nil for the base layout.
	tableRowOffset func(*App) int

	// reload returns the commands that refresh this view in place, after
	// reloadCurrentView's sidebar reload. It returns none while the view has
	// nothing on screen to refresh yet. Every view has one.
	reload func(*App) []tea.Cmd

	// corporateActionData marks a view that shows data that a corporate
	// action changes (shares, lots, prices, the actions): after one, its
	// reload runs (refreshAfterCorporateAction).
	corporateActionData bool

	// focus is what switchView does on arrival, when there is a sidebar:
	// which pane takes the cursor. Each guards the tables that are built only
	// when data arrives.
	focus func(*App)

	// leave is what switchView does on departure: the view state to forget
	// on the way out. It is nil for a view that keeps everything, and
	// switchView checks for that.
	leave func(*App)

	// resume is the view's part of the program resume report: its fixed
	// name in the --resume value, and how a resume opens it (resume.go).
	resume resumeRule
}

// allViews is the one list of views. It holds only constants, method values,
// and funcs that capture nothing, so reading it allocates nothing and needs
// no App. Read it through views() and viewFor(), never by indexing with a
// View: View(999) must miss, not panic.
//
// init fills it, not the declaration: the funcs reach View.String(), which
// reads allViews, and Go refuses that cycle in a package-level initializer.
var allViews []viewEntry

func init() {
	allViews = []viewEntry{
		{
			id:        ViewDashboard,
			name:      "Dashboard",
			render:    func(a *App) string { return a.dashboard.render(a.styles) },
			onKey:     (*App).handleDashboardKeys,
			hints:     func(*App) string { return "↑↓ navigate  ←→ collapse/expand  enter select  " + commonKeyHints },
			shortcuts: dashboardShortcuts,
			reload: func(a *App) []tea.Cmd {
				return []tea.Cmd{a.dashboard.load(a.dashboardDeps()), a.loadScheduledDueCount()}
			},
			focus: func(a *App) {
				// Dashboard uses sidebar navigation
				a.sidebar.SetFocused(true)
				if a.register.table != nil {
					a.register.table.SetFocused(false)
				}
			},
			resume: resumeRule{name: resumeDashboard},
		},
		{
			id:        ViewRegister,
			name:      "Register",
			render:    (*App).renderRegister,
			onKey:     (*App).handleRegisterKeys,
			searching: func(a *App) bool { return a.register.searching },
			// A kept search: Esc clears it and stays.
			claimsEsc: func(a *App) bool { return a.register.searchActive() },
			hints: func(*App) string {
				return "↑↓ navigate  enter edit  n new  t transfer  c clear  v void  r reconcile  d delete  / search  esc back  " + commonKeyHints
			},
			shortcuts: registerShortcuts,
			table:     func(a *App) *widget.Table { return a.register.table },
			tableRowOffset: func(a *App) int {
				off := baseTableRowOffset
				if a.registerShowsClosedBanner() {
					off++ // read-only banner
				}
				if a.register.searchActive() {
					off++ // search line
				}
				return off
			},
			reload: func(a *App) []tea.Cmd {
				accountID := a.sidebar.SelectedAccountID()
				return []tea.Cmd{a.loadRegisterData(accountID)}
			},
			focus: func(a *App) {
				// Start with table focused when entering register
				a.sidebar.SetFocused(false)
				if a.register.table != nil {
					a.register.table.SetFocused(true)
				}
			},
			// Leaving the register drops its search and shows every row
			// again, so the account shows them all when it opens again, also
			// before its reload ends.
			leave: func(a *App) {
				if a.register.searchActive() {
					a.clearRegisterSearch()
				}
			},
			resume: resumeRule{
				name:    "register",
				subject: resumeAccount,
				current: func(a *App) string {
					if a.register.data != nil {
						return a.accountSubject(a.register.data.account)
					}
					return a.accountSubject(nil)
				},
				open: func(a *App, msg resumeResolvedMsg) tea.Cmd { return a.openAccountView(msg.account) },
			},
		},
		{
			id:     ViewScheduled,
			name:   "Scheduled",
			render: (*App).renderScheduled,
			onKey:  (*App).handleScheduledKeys,
			hints: func(*App) string {
				return "↑↓ navigate  enter post  s skip  n new  t transfer  e edit  d delete  esc back  " + commonKeyHints
			},
			shortcuts: scheduledShortcuts,
			table:     func(a *App) *widget.Table { return a.scheduled.table },
			reload: func(a *App) []tea.Cmd {
				return []tea.Cmd{a.loadScheduledViewData(), a.loadScheduledDueCount()}
			},
			focus: func(a *App) {
				// Start with scheduled table focused
				a.sidebar.SetFocused(false)
				if a.scheduled.table != nil {
					a.scheduled.table.SetFocused(true)
				}
			},
			resume: resumeRule{name: "scheduled"},
		},
		{
			id:     ViewReports,
			name:   "Reports",
			render: func(a *App) string { return a.reports.render(a.styles, a.height, a.reportsLook()) },
			onKey: func(a *App, msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
				// Keys always go to the report. A click in the sidebar took
				// the focus, and with it the report's cursor, so take it back.
				if a.sidebar.IsFocused() {
					a.focusContent()
				}
				return a, a.reports.handleKey(a.reportsDeps(), msg, a.keys)
			},
			hints: func(a *App) string { return a.reports.hints() + "  " + commonKeyHints },
			// With a holdings row's split, or a class drill-down, open, Esc
			// goes back one level.
			claimsEsc: func(a *App) bool { return a.reports.claimsEsc() },
			shortcuts: reportsShortcuts,
			table:     func(a *App) *widget.Table { return a.reports.tableOnScreen() },
			reload: func(a *App) []tea.Cmd {
				if cmd := a.reports.reload(a.reportsDeps()); cmd != nil {
					return []tea.Cmd{cmd}
				}
				return nil
			},
			// An open split or class drill-down is a drill-down, not a place:
			// coming back to Reports shows the report's top table.
			leave: func(a *App) { a.reports.closeDrillDowns() },
			focus: func(a *App) {
				// Reports view doesn't use sidebar focus
				a.sidebar.SetFocused(false)
				if a.register.table != nil {
					a.register.table.SetFocused(false)
				}
			},
			resume: resumeRule{
				name:    "reports",
				subject: resumeReport,
				current: func(a *App) string {
					if a.reports.data != nil {
						return reportResumeNames[a.reports.data.rtype]
					}
					return reportResumeNames[reportTypeNetWorth]
				},
				open: func(a *App, msg resumeResolvedMsg) tea.Cmd {
					a.switchView(ViewReports)
					now := time.Now()
					return a.reports.load(a.reportsDeps(), msg.target.report, now.Year(), int(now.Month()), false)
				},
			},
		},
		{
			id:         ViewReconciliation,
			name:       "Reconciliation",
			fullScreen: true,
			render:     (*App).renderReconciliation,
			onKey:      (*App).handleReconciliationKeys,
			hints:      (*App).reconciliationHints,
			shortcuts:  reconciliationShortcuts,
			table:      func(a *App) *widget.Table { return a.reconciliation.table },
			reload: func(a *App) []tea.Cmd {
				if r := a.reconciliation.data; r != nil && r.session != nil && r.account != nil {
					return []tea.Cmd{a.reloadReconciliationData(r)}
				}
				// The rows of the session that opens are not on screen yet, and
				// a switch to another view stopped their load: load them again.
				// Never start a session from here.
				if o := a.reconciliation.opening; o.session != nil && o.account != nil {
					return []tea.Cmd{a.loadReconciliationData(o.session, o.account)}
				}
				return nil
			},
			focus: func(a *App) {
				// Reconciliation is full-screen, no sidebar
				a.sidebar.SetFocused(false)
				if a.reconciliation.table != nil {
					a.reconciliation.table.SetFocused(true)
				}
			},
			resume: resumeRule{
				name:    "reconciliation",
				subject: resumeAccount,
				current: func(a *App) string {
					if a.reconciliation.data != nil {
						return a.accountSubject(a.reconciliation.data.account)
					}
					return a.accountSubject(nil)
				},
				open: (*App).resumeReconciliation,
			},
		},
		{
			id:         ViewSecurities,
			name:       "Securities",
			fullScreen: true,
			render:     (*App).renderSecurityView,
			onKey:      (*App).handleSecurityViewKeys,
			searching:  func(a *App) bool { return a.securities.data != nil && a.securities.data.searching },
			// A kept search: Esc clears it and stays.
			claimsEsc: func(a *App) bool { return a.securities.data != nil && a.securities.data.searchQuery != "" },
			hints: func(*App) string {
				return "↑↓ navigate  n new  enter edit  h hide/unhide  d delete  f filter hidden  u update prices  a actions  / search  esc back  " + commonKeyHints
			},
			shortcuts:           securitiesShortcuts,
			table:               func(a *App) *widget.Table { return a.securities.table },
			reload:              func(a *App) []tea.Cmd { return []tea.Cmd{a.loadSecurityViewData()} },
			corporateActionData: true,
			focus: func(a *App) {
				// Securities is full-screen, no sidebar
				a.sidebar.SetFocused(false)
				if a.securities.table != nil {
					a.securities.table.SetFocused(true)
				}
			},
			// A search entry ends with the view, or the view would return
			// still taking every key as search text. The search itself is
			// kept, so the way back from Prices shows the same securities.
			leave: func(a *App) {
				if a.securities.data != nil {
					a.securities.data.searching = false
				}
			},
			resume: resumeRule{name: "securities"},
		},
		{
			id:         ViewPrices,
			name:       "Prices",
			fullScreen: true,
			render: func(a *App) string {
				return a.prices.render(a.styles, a.width, a.height)
			},
			onKey:     (*App).handlePriceViewKeys,
			searching: func(a *App) bool { return a.prices.data != nil && a.prices.data.searching },
			// In the price history of a security, Esc goes back to the list.
			claimsEsc: func(a *App) bool { return a.prices.data != nil && a.prices.data.mode == pricesViewDetail },
			hints: func(a *App) string {
				if a.prices.data != nil && a.prices.data.mode == pricesViewDetail {
					return "↑↓ navigate  enter edit  n new  d delete  i import  / search  esc back  " + commonKeyHints
				}
				return "↑↓ navigate  enter view history  / search  esc back  " + commonKeyHints
			},
			shortcuts: pricesShortcuts,
			table: func(a *App) *widget.Table {
				if a.prices.data != nil && a.prices.data.mode == pricesViewList {
					return a.prices.listTable
				}
				return a.prices.table
			},
			tableRowOffset: func(a *App) int { return baseTableRowOffset + a.prices.headerExtraRows() },
			// A reload (an undo, a redo, the return from another view) keeps
			// the price history open: it reloads what the view asked for last.
			reload:              func(a *App) []tea.Cmd { return []tea.Cmd{a.prices.reloadKeepingMode(a.priceDeps())} },
			corporateActionData: true,
			focus: func(a *App) {
				// Prices is full-screen, no sidebar
				a.sidebar.SetFocused(false)
				if a.prices.table != nil {
					a.prices.table.SetFocused(true)
				}
			},
			// The search only picks a security to open, so it ends with the
			// view.
			leave: func(a *App) {
				if a.prices.data != nil {
					a.prices.data.searching = false
					a.prices.data.searchQuery = ""
				}
			},
			resume: resumeRule{name: "prices"},
		},
		{
			id:        ViewInvestmentRegister,
			name:      "Investment Register",
			render:    func(a *App) string { return a.investmentRegister.render(a.styles, a.height) },
			onKey:     (*App).handleInvestmentRegisterKeys,
			searching: func(a *App) bool { return a.investmentRegister.filterSearching },
			// A locked security filter: Esc clears it and stays.
			claimsEsc: func(a *App) bool { return a.investmentRegister.filterActive() },
			hints: func(*App) string {
				return "↑↓ navigate  enter edit  n new  c clear  d delete  p portfolio  esc back  " + commonKeyHints
			},
			shortcuts:      investmentRegisterShortcuts,
			table:          func(a *App) *widget.Table { return a.investmentRegister.table },
			tableRowOffset: func(a *App) int { return baseTableRowOffset + a.investmentRegister.headerExtraRows() },
			reload: func(a *App) []tea.Cmd {
				if a.investmentRegister.data != nil && a.investmentRegister.data.account != nil {
					return []tea.Cmd{a.investmentRegister.load(a.investmentRegisterDeps(), a.investmentRegister.data.account.ID)}
				}
				return nil
			},
			corporateActionData: true,
			focus: func(a *App) {
				// Start with investment table focused
				a.sidebar.SetFocused(false)
				if a.investmentRegister.table != nil {
					a.investmentRegister.table.SetFocused(true)
				}
			},
			// Leaving the investment register drops its (transient) security
			// filter, so reopening the account later shows the full register.
			leave: func(a *App) { a.investmentRegister.resetFilter() },
			resume: resumeRule{
				name:    "investment-register",
				subject: resumeAccount,
				current: func(a *App) string {
					if a.investmentRegister.data != nil {
						return a.accountSubject(a.investmentRegister.data.account)
					}
					return a.accountSubject(nil)
				},
				open: func(a *App, msg resumeResolvedMsg) tea.Cmd {
					if !msg.account.Type.IsInvestmentType() {
						return a.openAccountView(msg.account)
					}
					a.switchView(ViewInvestmentRegister)
					return a.investmentRegister.load(a.investmentRegisterDeps(), msg.account.ID)
				},
			},
		},
		{
			id:   ViewPortfolio,
			name: "Portfolio",
			render: func(a *App) string {
				return a.portfolio.render(a.styles, a.height)
			},
			onKey:     (*App).handlePortfolioKeys,
			claimsEsc: func(a *App) bool { return a.portfolio.claimsEsc() },
			hints: func(a *App) string {
				if a.portfolio.claimsEsc() {
					return "↑↓ navigate  r register  esc back to holdings  " + commonKeyHints
				}
				return "↑↓ navigate  enter lot detail  r register  esc back  " + commonKeyHints
			},
			shortcuts: portfolioShortcuts,
			// The mouse and the wheel address only the table on screen: none
			// while the lots of a holding load.
			table: func(a *App) *widget.Table {
				if a.portfolio.data != nil {
					return a.portfolio.tableOnScreen()
				}
				return nil
			},
			tableRowOffset: func(a *App) int { return baseTableRowOffset + a.portfolio.headerExtraRows() },
			reload: func(a *App) []tea.Cmd {
				if a.portfolio.data != nil && a.portfolio.data.account != nil {
					return []tea.Cmd{a.portfolio.load(a.portfolioDeps(), a.portfolio.data.account.ID)}
				}
				return nil
			},
			corporateActionData: true,
			focus: func(a *App) {
				// Start with portfolio table focused
				a.sidebar.SetFocused(false)
				a.portfolio.setTableFocused(true)
			},
			resume: resumeRule{
				name:    "portfolio",
				subject: resumeAccount,
				current: func(a *App) string {
					if a.portfolio.data != nil {
						return a.accountSubject(a.portfolio.data.account)
					}
					return a.accountSubject(nil)
				},
				open: func(a *App, msg resumeResolvedMsg) tea.Cmd { return a.openAccountView(msg.account) },
			},
		},
		{
			id:         ViewCorporateActions,
			name:       "Corporate Actions",
			fullScreen: true,
			render: func(a *App) string {
				return a.corporateActions.render(a.styles, a.height)
			},
			onKey:     (*App).handleCorporateActionViewKeys,
			searching: func(a *App) bool { return a.corporateActions.filterEditing },
			// With the details panel open, Esc closes it and stays; with a
			// kept filter (typed, or set by the drill-in from Securities),
			// Esc clears it and stays.
			claimsEsc: func(a *App) bool { return a.corporateActions.detail != nil || a.corporateActions.filter != "" },
			hints: func(*App) string {
				return "↑↓ navigate  / filter  enter details  d delete  esc back  " + commonKeyHints
			},
			shortcuts:      corporateActionShortcuts,
			table:          func(a *App) *widget.Table { return a.corporateActions.table },
			tableRowOffset: func(*App) int { return baseTableRowOffset + 1 }, // the filter or the "Press / to filter" hint
			reload: func(a *App) []tea.Cmd {
				return []tea.Cmd{a.corporateActions.load(a.corporateActionDeps())}
			},
			corporateActionData: true,
			focus: func(a *App) {
				// Corporate Actions is full-screen, no sidebar (the table is
				// (re)built and focused by buildCorporateActionTable).
				a.sidebar.SetFocused(false)
				if a.corporateActions.table != nil {
					a.corporateActions.table.SetFocused(true)
				}
			},
			leave: func(a *App) {
				// The details panel goes. Left set, isDialogVisible stays
				// true on the next view, which routes every click into the
				// dialog cascade — a dead mouse with no modal on screen.
				a.corporateActions.detail = nil
				// A filter entry ends with the view, or the view would
				// return still capturing every key as filter text. The
				// filter itself is kept: a drill-in from Securities set it.
				a.corporateActions.filterEditing = false
			},
			resume: resumeRule{name: "corporate-actions"},
		},
		{
			id:         ViewAmortization,
			name:       "Amortization",
			fullScreen: true,
			render: func(a *App) string {
				return a.amortization.render(a.styles, a.width, a.height)
			},
			onKey: func(a *App, msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
				a.amortization.handleKey(msg, a.keys, a.height)
				return a, nil
			},
			hints:          func(*App) string { return "↑↓ navigate  g/G first/last  esc back  " + commonKeyHints },
			shortcuts:      amortizationShortcuts,
			table:          func(a *App) *widget.Table { return a.amortization.table },
			tableRowOffset: func(a *App) int { return baseTableRowOffset + a.amortization.headerExtraRows() },
			reload: func(a *App) []tea.Cmd {
				if a.amortization.data != nil && a.amortization.data.account != nil {
					return []tea.Cmd{a.amortization.load(a.amortizationDeps(), a.amortization.data.account.ID)}
				}
				return nil
			},
			focus: func(a *App) {
				// Amortization is full-screen, no sidebar. The table is built
				// once its data loads (buildTable focuses it then).
				a.sidebar.SetFocused(false)
			},
			resume: resumeRule{
				name:    "amortization",
				subject: resumeAccount,
				current: func(a *App) string {
					if a.amortization.data != nil {
						return a.accountSubject(a.amortization.data.account)
					}
					return a.accountSubject(nil)
				},
				open: func(a *App, msg resumeResolvedMsg) tea.Cmd {
					if msg.account.Type != account.TypeLoan {
						return a.openAccountView(msg.account)
					}
					a.switchView(ViewAmortization)
					return a.amortization.load(a.amortizationDeps(), msg.account.ID)
				},
			},
		},
	}
}

// views returns every view entry, in View order.
func views() []viewEntry { return allViews }

// viewFor returns the entry for v, or false when v is not a view.
func viewFor(v View) (viewEntry, bool) {
	for _, e := range allViews {
		if e.id == v {
			return e, true
		}
	}
	return viewEntry{}, false
}
