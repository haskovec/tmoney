package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/tui/sidebar"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

// filterTestIDs bundles the security IDs seeded by newFilterTestApp so tests
// can assert on specific holdings.
type filterTestIDs struct {
	account types.ID
	fxaix   types.ID // ticker "FXAIX",  name "Fidelity 500 Index Fund"
	fskax   types.ID // ticker "FSKAX",  name "Fidelity Total Market Index"
	mfs     types.ID // tickerless,      name "MFS Mid Cap Value CT"
}

// newFilterTestApp builds an investment-register App seeded with three
// holdings (two tickered, one tickerless) plus a cash deposit, mirroring
// the inline-literal pattern used by the other investment-register tests.
// The optional width overrides the default 120-col layout (use a wide value
// when a test needs the running-balance column to be present unfiltered).
func newFilterTestApp(t *testing.T, width int) (*App, filterTestIDs) {
	t.Helper()
	if width == 0 {
		width = 120
	}

	ids := filterTestIDs{
		account: types.NewID(),
		fxaix:   types.NewID(),
		fskax:   types.NewID(),
		mfs:     types.NewID(),
	}
	date := types.NewDate(2024, time.March, 15)

	txns := []*investment.Transaction{
		investment.NewTransactionWithSecurity(ids.account, date, investment.TransactionTypeBuy, types.MustNewMoney("-1850.00"), ids.fxaix, types.MustNewQuantity("10")),
		investment.NewTransactionWithSecurity(ids.account, date, investment.TransactionTypeReinvestDividend, types.MustNewMoney("50.00"), ids.fxaix, types.MustNewQuantity("0.25")),
		investment.NewTransactionWithSecurity(ids.account, date, investment.TransactionTypeSell, types.MustNewMoney("400.00"), ids.fxaix, types.MustNewQuantity("2")),
		investment.NewTransactionWithSecurity(ids.account, date, investment.TransactionTypeBuy, types.MustNewMoney("-900.00"), ids.fskax, types.MustNewQuantity("5")),
		investment.NewTransactionWithSecurity(ids.account, date, investment.TransactionTypeBuy, types.MustNewMoney("-450.00"), ids.fskax, types.MustNewQuantity("2.5")),
		investment.NewTransactionWithSecurity(ids.account, date, investment.TransactionTypeBuy, types.MustNewMoney("-1200.00"), ids.mfs, types.MustNewQuantity("48")),
		investment.NewTransaction(ids.account, date, investment.TransactionTypeDeposit, types.MustNewMoney("5000.00")),
	}

	styles := widget.NewStyles()
	styles.Resize(width, 40)

	sb := sidebar.New()
	sb.SetFocused(false)

	zero := types.ZeroMoney
	app := &App{
		currentView: ViewInvestmentRegister,
		width:       width,
		height:      40,
		ready:       true,
		keys:        defaultKeyMap(),
		styles:      styles,
		sidebar:     sb,
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		investmentRegister: investmentRegisterViewState{data: &investmentRegisterData{
			account: &account.Account{
				ID:     ids.account,
				Name:   "Acme 401k",
				Type:   account.TypeInvestment,
				Active: true,
			},
			transactions: txns,
			securityNames: map[types.ID]string{
				ids.fxaix: "FXAIX",
				ids.fskax: "FSKAX",
				ids.mfs:   "MFS Mid Cap Value CT",
			},
			securityFullNames: map[types.ID]string{
				ids.fxaix: "Fidelity 500 Index Fund",
				ids.fskax: "Fidelity Total Market Index",
				ids.mfs:   "MFS Mid Cap Value CT",
			},
			cashBalance: types.MustNewMoney("200.00"),
			valuation: &investment.AccountValuation{
				AccountID:         ids.account,
				CashBalance:       zero,
				MarketValue:       zero,
				TotalValue:        types.MustNewMoney("1000.00"),
				TotalGainLoss:     zero,
				RealizedGain:      zero,
				DividendsReceived: zero,
				InterestReceived:  zero,
				FeesPaid:          zero,
				TotalReturn:       types.MustNewMoney("100.00"),
			},
		}},
	}
	app.investmentRegister.buildTable(app.styles)
	return app, ids
}

func slashKey() tea.KeyPressMsg        { return tea.KeyPressMsg{Code: '/', Text: "/"} }
func letterKey(r rune) tea.KeyPressMsg { return tea.KeyPressMsg{Code: r, Text: string(r)} }
func enterKey() tea.KeyPressMsg        { return tea.KeyPressMsg{Code: tea.KeyEnter} }
func escapeKey() tea.KeyPressMsg       { return tea.KeyPressMsg{Code: tea.KeyEscape} }

// typeFilter presses '/' then each rune of query through the register key
// handler, driving the same path the running app takes.
func typeFilter(app *App, query string) {
	app.handleInvestmentRegisterKeys(slashKey())
	for _, r := range query {
		app.handleInvestmentRegisterKeys(letterKey(r))
	}
}

func TestInvestmentFilter_SlashEntersSearchMode(t *testing.T) {
	app, _ := newFilterTestApp(t, 0)

	if app.investmentRegister.filterActive() {
		t.Fatal("filter should be inactive before pressing /")
	}
	app.handleInvestmentRegisterKeys(slashKey())

	if !app.investmentRegister.filterSearching {
		t.Error("expected investmentRegister.filterSearching=true after /")
	}
	if !app.investmentRegister.filterActive() {
		t.Error("expected filter active after /")
	}
	// Empty query shows every row (including the cash deposit).
	if got := app.investmentRegister.table.RowCount(); got != 7 {
		t.Errorf("empty-query filter: RowCount = %d, want 7", got)
	}
}

func TestInvestmentFilter_LiveNarrowSingleSecurity(t *testing.T) {
	app, ids := newFilterTestApp(t, 0)

	typeFilter(app, "fx") // matches FXAIX ticker only

	visible := app.investmentRegister.visibleTransactions()
	if len(visible) != 3 {
		t.Fatalf("query 'fx': visible = %d, want 3 (FXAIX rows)", len(visible))
	}
	for _, txn := range visible {
		if !txn.SecurityID.Valid || txn.SecurityID.ID != ids.fxaix {
			t.Errorf("query 'fx': got a non-FXAIX row %v", txn.Type)
		}
	}
	if got := app.investmentRegister.table.RowCount(); got != 3 {
		t.Errorf("table RowCount = %d, want 3", got)
	}
}

func TestInvestmentFilter_LiveNarrowMatchesFullName(t *testing.T) {
	app, _ := newFilterTestApp(t, 0)

	typeFilter(app, "fi") // matches "Fidelity ..." names of FXAIX and FSKAX

	visible := app.investmentRegister.visibleTransactions()
	if len(visible) != 5 {
		t.Fatalf("query 'fi': visible = %d, want 5 (FXAIX 3 + FSKAX 2)", len(visible))
	}
	line := app.investmentRegister.filterStatusLine()
	if !strings.Contains(line, "2 securities") {
		t.Errorf("status line %q should report 2 securities", line)
	}
}

func TestInvestmentFilter_CashRowsExcludedWhenQuerySet(t *testing.T) {
	app, _ := newFilterTestApp(t, 0)

	typeFilter(app, "fx")
	for _, txn := range app.investmentRegister.visibleTransactions() {
		if txn.Type == investment.TransactionTypeDeposit {
			t.Error("cash deposit (no security) should be excluded from a non-empty filter")
		}
	}
}

func TestInvestmentFilter_EnterLocksSingleMatch(t *testing.T) {
	app, ids := newFilterTestApp(t, 0)

	typeFilter(app, "fx")
	app.handleInvestmentRegisterKeys(enterKey())

	if app.investmentRegister.filterSearching {
		t.Error("Enter should exit searching mode when locking")
	}
	if app.investmentRegister.filterLockedSec != ids.fxaix {
		t.Errorf("locked security = %v, want FXAIX", app.investmentRegister.filterLockedSec)
	}
	if app.investmentRegister.filterQuery != "" {
		t.Errorf("query should be cleared on lock, got %q", app.investmentRegister.filterQuery)
	}
	if len(app.investmentRegister.visibleTransactions()) != 3 {
		t.Errorf("locked FXAIX: visible = %d, want 3", len(app.investmentRegister.visibleTransactions()))
	}
	line := app.investmentRegister.filterStatusLine()
	if !strings.Contains(line, "FXAIX") || !strings.Contains(line, "Fidelity 500 Index Fund") {
		t.Errorf("locked status line %q should show ticker and full name", line)
	}
	if !strings.Contains(line, "(3 of 7)") {
		t.Errorf("locked status line %q should show (3 of 7) count", line)
	}
}

func TestInvestmentFilter_EnterDoesNotLockAmbiguousMatch(t *testing.T) {
	app, _ := newFilterTestApp(t, 0)

	typeFilter(app, "fi") // 2 securities
	app.handleInvestmentRegisterKeys(enterKey())

	if !app.investmentRegister.filterSearching {
		t.Error("Enter on an ambiguous (multi-security) query should stay in searching mode")
	}
	if !app.investmentRegister.filterLockedSec.IsNil() {
		t.Error("Enter on an ambiguous query should not lock a security")
	}
}

func TestInvestmentFilter_VimLetterKeysAppendNotNavigate(t *testing.T) {
	app, ids := newFilterTestApp(t, 0)

	// FSKAX's ticker contains 'k' (a vim Up alias) and its name "Fidelity Total
	// Market Index" contains 'k'/... — these letters must append to the query,
	// not be consumed as cursor navigation.
	typeFilter(app, "fsk")
	if app.investmentRegister.filterQuery != "fsk" {
		t.Fatalf("query = %q, want \"fsk\" (j/k must append to the query, not navigate)", app.investmentRegister.filterQuery)
	}
	vis := app.investmentRegister.visibleTransactions()
	if len(vis) != 2 {
		t.Fatalf("query 'fsk': visible = %d, want 2 (FSKAX rows)", len(vis))
	}
	for _, txn := range vis {
		if !txn.SecurityID.Valid || txn.SecurityID.ID != ids.fskax {
			t.Errorf("expected only FSKAX rows, got %v", txn.Type)
		}
	}

	// A bare 'j' must also append.
	app2, _ := newFilterTestApp(t, 0)
	app2.handleInvestmentRegisterKeys(slashKey())
	app2.handleInvestmentRegisterKeys(letterKey('j'))
	if app2.investmentRegister.filterQuery != "j" {
		t.Errorf("bare 'j' should append, query = %q, want \"j\"", app2.investmentRegister.filterQuery)
	}
}

func TestInvestmentFilter_ArrowKeysNavigateWhileTyping(t *testing.T) {
	app, _ := newFilterTestApp(t, 0)

	app.handleInvestmentRegisterKeys(slashKey()) // empty query -> all rows shown
	app.handleInvestmentRegisterKeys(tea.KeyPressMsg{Code: tea.KeyDown})
	if app.investmentRegister.table.Cursor() != 1 {
		t.Errorf("real Down arrow while typing should navigate: cursor = %d, want 1", app.investmentRegister.table.Cursor())
	}
	if app.investmentRegister.filterQuery != "" {
		t.Errorf("arrow key must not append to the query, got %q", app.investmentRegister.filterQuery)
	}
}

func TestInvestmentFilter_EscClearsWhileSidebarFocused(t *testing.T) {
	app, _ := newFilterTestApp(t, 0)

	typeFilter(app, "fx")
	app.handleInvestmentRegisterKeys(enterKey()) // lock FXAIX
	app.sidebar.SetFocused(true)                 // Tab to the sidebar, filter still locked

	app.handleInvestmentRegisterKeys(escapeKey())
	if app.investmentRegister.filterActive() {
		t.Error("Esc should clear the locked filter even when the sidebar is focused")
	}
}

func TestInvestmentFilter_EscClearsFromSearching(t *testing.T) {
	app, _ := newFilterTestApp(t, 0)

	typeFilter(app, "fx")
	app.handleInvestmentRegisterKeys(escapeKey())

	if app.investmentRegister.filterActive() {
		t.Error("Esc should clear the filter from searching mode")
	}
	if len(app.investmentRegister.visibleTransactions()) != 7 {
		t.Errorf("after Esc: visible = %d, want 7 (all rows)", len(app.investmentRegister.visibleTransactions()))
	}
}

func TestInvestmentFilter_EscClearsFromLocked(t *testing.T) {
	app, _ := newFilterTestApp(t, 0)

	typeFilter(app, "fx")
	app.handleInvestmentRegisterKeys(enterKey()) // lock
	app.handleInvestmentRegisterKeys(escapeKey())

	if app.investmentRegister.filterActive() {
		t.Error("Esc should clear a locked filter")
	}
	if len(app.investmentRegister.visibleTransactions()) != 7 {
		t.Errorf("after Esc from locked: visible = %d, want 7", len(app.investmentRegister.visibleTransactions()))
	}
}

func TestInvestmentFilter_BackspaceEditsQuery(t *testing.T) {
	app, _ := newFilterTestApp(t, 0)

	typeFilter(app, "fx")
	app.handleInvestmentRegisterKeys(tea.KeyPressMsg{Code: tea.KeyBackspace})

	if app.investmentRegister.filterQuery != "f" {
		t.Errorf("after backspace query = %q, want \"f\"", app.investmentRegister.filterQuery)
	}
}

func TestInvestmentFilter_TickerlessSecurity(t *testing.T) {
	app, ids := newFilterTestApp(t, 0)

	typeFilter(app, "mid cap") // matches the tickerless MFS name only
	if len(app.investmentRegister.visibleTransactions()) != 1 {
		t.Fatalf("query 'mid cap': visible = %d, want 1", len(app.investmentRegister.visibleTransactions()))
	}
	app.handleInvestmentRegisterKeys(enterKey())
	if app.investmentRegister.filterLockedSec != ids.mfs {
		t.Errorf("locked security = %v, want MFS", app.investmentRegister.filterLockedSec)
	}
	// Tickerless: display name is the plain name with no " — ticker" prefix.
	if name := app.investmentRegister.securityDisplayName(ids.mfs); name != "MFS Mid Cap Value CT" {
		t.Errorf("tickerless display name = %q, want %q", name, "MFS Mid Cap Value CT")
	}
}

func TestInvestmentFilter_SecurityDisplayNameWithTicker(t *testing.T) {
	app, ids := newFilterTestApp(t, 0)
	if got := app.investmentRegister.securityDisplayName(ids.fxaix); got != "FXAIX — Fidelity 500 Index Fund" {
		t.Errorf("display name = %q, want %q", got, "FXAIX — Fidelity 500 Index Fund")
	}
}

func TestInvestmentFilter_SelectedTransactionIndexesFilteredSlice(t *testing.T) {
	app, ids := newFilterTestApp(t, 0)

	typeFilter(app, "fx")
	app.handleInvestmentRegisterKeys(enterKey()) // lock FXAIX, cursor at 0

	app.investmentRegister.table.MoveDown() // to filtered row index 1
	sel := app.investmentRegister.selectedTransaction()
	if sel == nil {
		t.Fatal("investmentRegister.selectedTransaction returned nil")
	}
	if !sel.SecurityID.Valid || sel.SecurityID.ID != ids.fxaix {
		t.Errorf("selected row is not an FXAIX row: %v", sel.Type)
	}
	visible := app.investmentRegister.visibleTransactions()
	if sel != visible[1] {
		t.Error("selected transaction must index the filtered slice, not the full ledger")
	}
}

func TestInvestmentFilter_BalanceColumnHiddenWhileFiltered(t *testing.T) {
	app, _ := newFilterTestApp(t, 200) // wide enough for the Balance column

	// Sanity: unfiltered, the Balance column is present.
	cols := app.investmentRegister.table.Columns()
	if cols[len(cols)-1].Header != "Balance" {
		t.Fatalf("precondition: unfiltered register should show Balance column, got %q", cols[len(cols)-1].Header)
	}

	app.handleInvestmentRegisterKeys(slashKey())
	cols = app.investmentRegister.table.Columns()
	for _, c := range cols {
		if c.Header == "Balance" {
			t.Error("Balance column should be hidden while filtering")
		}
	}
}

func TestInvestmentFilter_TotalReturnHeaderHiddenWhileFiltered(t *testing.T) {
	app, _ := newFilterTestApp(t, 0)

	unfiltered := widget.StripAnsi(app.investmentRegister.render(app.styles, app.height))
	if !strings.Contains(unfiltered, "Total return") {
		t.Fatalf("precondition: unfiltered render should show the total-return header")
	}

	typeFilter(app, "fx")
	filtered := widget.StripAnsi(app.investmentRegister.render(app.styles, app.height))
	if strings.Contains(filtered, "Total return") {
		t.Error("total-return header should be hidden while filtered")
	}
	if !strings.Contains(filtered, "Filter:") {
		t.Error("filtered render should show the Filter: status line")
	}
}

func TestInvestmentFilter_NoMatchStatusLine(t *testing.T) {
	app, _ := newFilterTestApp(t, 0)

	typeFilter(app, "zzzz")
	if len(app.investmentRegister.visibleTransactions()) != 0 {
		t.Errorf("query 'zzzz': visible = %d, want 0", len(app.investmentRegister.visibleTransactions()))
	}
	if line := app.investmentRegister.filterStatusLine(); !strings.Contains(line, "no matches") {
		t.Errorf("status line %q should report no matches", line)
	}
}

func TestInvestmentFilter_NewPressSeedsPreselectWhenLocked(t *testing.T) {
	app, ids := newFilterTestApp(t, 0)

	typeFilter(app, "fx")
	app.handleInvestmentRegisterKeys(enterKey()) // lock FXAIX

	app.handleInvestmentRegisterKeys(letterKey('n')) // open type selector
	if app.investmentTypeSelector == nil {
		t.Fatal("pressing n should open the investment type selector")
	}
	if app.investmentNewTxnSecurityID != ids.fxaix {
		t.Errorf("new-txn preselect = %v, want FXAIX (the locked security)", app.investmentNewTxnSecurityID)
	}
}

func TestInvestmentFilter_PreselectSecurityCombo(t *testing.T) {
	secA, secB := types.NewID(), types.NewID()
	secIDs := []types.ID{secA, secB}
	d := buildBuyDialog([]string{"AAPL", "MSFT"}, nil, secIDs)

	preselectSecurityCombo(d, secIDs, secB)
	f := d.FieldByLabel("Security")
	if f == nil {
		t.Fatal("Security field not found")
	}
	if f.SelectedIndex != 1 {
		t.Errorf("SelectedIndex = %d, want 1 (secB)", f.SelectedIndex)
	}

	// Nil / unknown security is a no-op.
	preselectSecurityCombo(d, secIDs, types.NilID)
	if f.SelectedIndex != 1 {
		t.Errorf("nil preselect should be a no-op, SelectedIndex = %d", f.SelectedIndex)
	}

	// Tab onto Security and away again keeps the preselect. The combo
	// commits its highlight on Tab (and on a click away), so the preselect
	// must move the highlight too.
	for i, field := range d.Fields() {
		if field == f {
			d.SetFocusIndex(i)
		}
	}
	d.HandleKey(tea.KeyPressMsg{Code: tea.KeyTab})
	if got := f.SelectedOption(); got != "MSFT" {
		t.Errorf("Security after Tab = %q, want %q", got, "MSFT")
	}
}

func TestInvestmentFilter_EarlyGuardCapturesGlobalKeys(t *testing.T) {
	app, _ := newFilterTestApp(t, 0)

	app.handleInvestmentRegisterKeys(slashKey()) // enter searching

	// '5' is the global Prices-view shortcut; while searching it must be
	// captured as query text, not switch views.
	app.handleKeyPress(tea.KeyPressMsg{Code: '5', Text: "5"})
	if app.currentView != ViewInvestmentRegister {
		t.Errorf("global digit key switched views while searching: view = %v", app.currentView)
	}
	if app.investmentRegister.filterQuery != "5" {
		t.Errorf("digit should append to query, got %q", app.investmentRegister.filterQuery)
	}
}

func TestInvestmentFilter_ResizeWhileFilteredDoesNotRebuild(t *testing.T) {
	app, _ := newFilterTestApp(t, 200) // wide: balance column shown unfiltered

	typeFilter(app, "fx")
	app.handleInvestmentRegisterKeys(enterKey()) // lock FXAIX (3 rows)

	// Plant a row-style marker. buildTable -> SetRows clears
	// row styles, so the marker's survival proves the resize tick did NOT
	// rebuild the table — which is the whole point of the filter-aware resize
	// check (an unfiltered-only check would rebuild on every resize while
	// filtered because the balance column is hidden).
	app.investmentRegister.table.SetRowStyle(0, widget.RowStyleVoid)

	app.Update(tea.WindowSizeMsg{Width: 200, Height: 40})

	if _, ok := app.investmentRegister.table.RowStyles()[0]; !ok {
		t.Error("resize while filtered rebuilt the table (row style was cleared) — the resize check is not filter-aware")
	}
	// And the balance column stays hidden regardless of width while filtered.
	cols := app.investmentRegister.table.Columns()
	for _, c := range cols {
		if c.Header == "Balance" {
			t.Error("Balance column should remain hidden while filtered after resize")
		}
	}
}

func TestInvestmentFilter_ClearedOnLeavingView(t *testing.T) {
	app, _ := newFilterTestApp(t, 0)

	typeFilter(app, "fx")
	app.handleInvestmentRegisterKeys(enterKey()) // lock

	app.switchView(ViewDashboard)
	if app.investmentRegister.filterActive() {
		t.Error("leaving the investment register should clear the filter")
	}
}

// preselectSecurityCombo must tolerate a dialog whose Security combo does not
// contain the requested id.
func TestInvestmentFilter_PreselectUnknownSecurityIsNoOp(t *testing.T) {
	secA := types.NewID()
	secIDs := []types.ID{secA}
	d := buildBuyDialog([]string{"AAPL"}, nil, secIDs)
	preselectSecurityCombo(d, secIDs, types.NewID()) // not in secIDs
	if f := d.FieldByLabel("Security"); f.SelectedIndex != 0 {
		t.Errorf("unknown preselect should leave SelectedIndex at 0, got %d", f.SelectedIndex)
	}
}

// While the filter is typed, PgDn moves a page of height−6 rows. The key
// handler passes the screen height to the search-key handler; with the width
// in its place, PgDn would jump to the last row.
func TestInvestmentFilter_PageDownWhileTypingMovesAPage(t *testing.T) {
	app, _ := newFilterTestApp(t, 120)
	app.height = 10
	app.investmentRegister.buildTable(app.styles)
	press(app, typed("/")...)
	if !app.investmentRegister.filterSearching {
		t.Fatal("setup: / did not start the filter")
	}

	press(app, tea.KeyPressMsg{Code: tea.KeyPgDown})
	if got, want := app.investmentRegister.table.Cursor(), app.height-6; got != want {
		t.Errorf("cursor after PgDn = %d, want %d (a page is height−6 rows)", got, want)
	}
}

// A long security name is cut so the count stays: the filter line sits above
// the table and must stay one row, and the clip would cut the count first.
func TestInvestmentFilter_StatusLineFitKeepsCount(t *testing.T) {
	app, _ := newFilterTestApp(t, 0)
	typeFilter(app, "fx") // one match: "... → FXAIX — <name> (3 rows)"
	for _, width := range []int{24, 30, 40} {
		line := app.investmentRegister.fittedFilterStatusLine(width)
		if w := lipgloss.Width(line); w > width {
			t.Errorf("width %d: line %q is %d cells", width, line, w)
		}
		if !strings.HasSuffix(line, "(3 rows)") || !strings.Contains(line, "…") {
			t.Errorf("width %d: line %q, want the name cut and the count kept", width, line)
		}
	}

	app.handleInvestmentRegisterKeys(enterKey()) // lock FXAIX
	line := app.investmentRegister.fittedFilterStatusLine(30)
	if lipgloss.Width(line) > 30 || !strings.HasSuffix(line, "(3 of 7)") {
		t.Errorf("locked: line %q, want at most 30 cells ending in the count", line)
	}
	if full := app.investmentRegister.fittedFilterStatusLine(200); full != app.investmentRegister.filterStatusLine() {
		t.Errorf("a line that fits must not change: %q vs %q", full, app.investmentRegister.filterStatusLine())
	}
}

// TestInvestmentFilter_EscThroughTheKeyRoutingClearsTheLockedFilter: the
// global Esc gives the key to the register while a locked filter is on it
// (the view's claimsEsc), with the table or the sidebar focused, so Esc
// clears the filter and the register stays on screen.
func TestInvestmentFilter_EscThroughTheKeyRoutingClearsTheLockedFilter(t *testing.T) {
	for _, sidebarFocused := range []bool{false, true} {
		app, _ := newFilterTestApp(t, 0)
		app.previousView = ViewDashboard
		typeFilter(app, "fx")
		app.handleInvestmentRegisterKeys(enterKey()) // lock FXAIX
		app.sidebar.SetFocused(sidebarFocused)

		app.handleKeyPress(escapeKey())
		if app.currentView != ViewInvestmentRegister {
			t.Errorf("sidebar focused %v: view = %v after Esc on a locked filter, want the register",
				sidebarFocused, app.currentView)
		}
		if app.investmentRegister.filterActive() {
			t.Errorf("sidebar focused %v: Esc did not clear the locked filter", sidebarFocused)
		}
	}
}
