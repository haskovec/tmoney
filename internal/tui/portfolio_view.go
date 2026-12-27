package tui

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/config"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

// portfolioViewState is everything the Portfolio view owns. Its zero value is
// the view before its first load, in holdings mode.
type portfolioViewState struct {
	// accountID is the account of the last load, for a reload. data does not
	// have it when a view switch stopped the first load.
	accountID types.ID

	data          *portfolioViewData
	holdingsTable *widget.Table
	lotsTable     *widget.Table
	mode          portfolioViewMode // which table is on screen
	// loads orders the loads of the holdings, and lots the loads of the lot
	// detail (see loadOf).
	loads, lots loadSeq
}

// reset gives the view the state that it has before its first load.
func (s *portfolioViewState) reset() { *s = portfolioViewState{} }

// portfolioViewData holds the loaded data for the portfolio view.
type portfolioViewData struct {
	account       *account.Account
	valuation     *investment.AccountValuation
	securityNames map[types.ID]string // SecurityID -> ticker, or name when tickerless
	lotDetails    []investment.LotDetail
	lotSecurityID types.ID // which security's lots are showing
	// lotsLoading is true from the Enter on a holding until its lots land:
	// the lot detail shows the holding's ticker and that its lots load, not
	// "No lots". When the load fails, the error shows and the lot detail
	// says that it could not load the lots (loadingText); Esc goes back to
	// the holdings, and Enter on the holding loads them again.
	lotsLoading bool
}

// portfolioLoadedMsg is sent when portfolio data has been loaded.
type portfolioLoadedMsg struct {
	data *portfolioViewData
	fileOf
	loadOf
}

// portfolioLotDetailMsg is sent when lot detail has been loaded.
type portfolioLotDetailMsg struct {
	lots       []investment.LotDetail
	securityID types.ID
	fileOf
	loadOf
}

// portfolioViewMode tracks whether we're showing holdings or lot detail.
type portfolioViewMode int

const (
	portfolioViewHoldings portfolioViewMode = iota
	portfolioViewLots
)

// portfolioDeps is what the Portfolio view needs from outside itself. Every dep
// is a func bound to the file that is open when Update makes the deps, so a
// load made before a file switch reads only its own file; and deps are passed
// to each call, never stored in the view state. Both rules are pinned by the
// guards that run over viewControllers.
//
// config is the user's config, for the valuation options; it is bound with the
// services.
type portfolioDeps struct {
	accounts   func() *account.Service
	valuations func() *investment.ValuationService
	securities func() *security.Service
	config     func() *config.Config
	// file tags the messages of the loads (see fileOf).
	file func() fileOf
}

// portfolioDeps binds the Portfolio view to the services App owns. Every
// accessor may return nil, because an App built by a test has no services, so
// each caller keeps its own nil guard.
func (a *App) portfolioDeps() portfolioDeps {
	svc, cfg := a.services, copyConfig(a.cfg)
	file := a.fileOfOpen()
	return portfolioDeps{
		accounts:   func() *account.Service { return svc.Account },
		valuations: func() *investment.ValuationService { return svc.InvestmentValuation },
		securities: func() *security.Service { return svc.Security },
		config:     func() *config.Config { return cfg },
		file:       func() fileOf { return file },
	}
}

// load returns a command that loads all data needed for the portfolio view.
// The services and the config are read through the deps when the command runs.
//
// The portfolio of another account leaves the screen at once, as in the
// investment register (see investmentRegisterViewState.load): its tables, its
// lot detail mode, and the lots of it that are still in flight.
func (s *portfolioViewState) load(d portfolioDeps, accountID types.ID) tea.Cmd {
	if s.data != nil && s.data.account != nil && s.data.account.ID != accountID {
		s.data, s.holdingsTable, s.lotsTable = nil, nil, nil
		s.mode = portfolioViewHoldings
		s.lots = 0 // no load is numbered 0 (see loadOf)
	}
	s.accountID = accountID
	file, load := d.file(), s.loads.tag()
	return load.failing(asLoad(file, func(ctx context.Context) tea.Msg {
		data := &portfolioViewData{
			securityNames: make(map[types.ID]string),
		}

		// Load account
		if accounts := d.accounts(); accounts != nil {
			acct, err := accounts.GetByID(ctx, accountID)
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.account = acct
		}

		// Load account valuation
		if valuations := d.valuations(); valuations != nil {
			asOf := types.Today()
			val, err := valuations.GetAccountValuation(ctx, accountID, asOf, valuationOptionsFor(d.config()))
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.valuation = val
		}

		// Load security names for display
		if secSvc := d.securities(); secSvc != nil {
			securities, err := secSvc.List(ctx, security.Filter{})
			if err == nil {
				for _, sec := range securities {
					data.securityNames[sec.ID] = securityLabel(sec)
				}
			}
		}

		return portfolioLoadedMsg{data: data, fileOf: file, loadOf: load}
	}))
}

// openLots opens the lot detail of one holding: the view shows the holding's
// ticker and that its lots load at once, and the lots come with the command.
// No table is on screen until they land, so the holdings table gives up the
// focus.
func (s *portfolioViewState) openLots(d portfolioDeps, accountID, securityID types.ID) tea.Cmd {
	s.mode = portfolioViewLots
	s.data.lotSecurityID = securityID
	s.data.lotDetails = nil
	s.data.lotsLoading = true
	s.lotsTable = nil
	s.setTableFocused(false)
	return s.loadLotDetail(d, accountID, securityID)
}

// loadLotDetail returns a command that loads lot detail for a specific security.
func (s *portfolioViewState) loadLotDetail(d portfolioDeps, accountID, securityID types.ID) tea.Cmd {
	file, load := d.file(), s.lots.tag()
	return load.failing(asLoad(file, func(ctx context.Context) tea.Msg {
		valuations := d.valuations()
		if valuations == nil {
			return errMsg{err: fmt.Errorf("valuation service not available"), fileOf: file}
		}

		asOf := types.Today()
		lots, err := valuations.GetLotDetail(ctx, accountID, securityID, asOf)
		if err != nil {
			return errMsg{err: err, fileOf: file}
		}

		return portfolioLotDetailMsg{lots: lots, securityID: securityID, fileOf: file, loadOf: load}
	}))
}

// holdings returns the holdings of the portfolio on screen, or nil when no
// portfolio or no valuation of it is loaded.
func (s *portfolioViewState) holdings() []investment.Holding {
	if s.data == nil || s.data.valuation == nil {
		return nil
	}
	return s.data.valuation.Holdings
}

// buildHoldingsTable creates and populates the holdings table.
func (s *portfolioViewState) buildHoldingsTable() {
	if s.data == nil || s.data.valuation == nil {
		return
	}

	holdings := s.holdings()
	sort.SliceStable(holdings, func(i, j int) bool {
		return holdings[i].MarketValue.Cmp(holdings[j].MarketValue) > 0
	})
	rows := make([][]string, len(holdings))
	for i, h := range holdings {
		rows[i] = s.formatHoldingRow(&h)
	}

	columns := fitNumberColumns([]widget.Column{
		{Header: "Security", Width: 8, Align: widget.AlignLeft},
		{Header: "Shares", Width: 9, Align: widget.AlignRight},
		{Header: "Avg Cost", Width: 10, Align: widget.AlignRight},
		{Header: "Price", Width: 10, Align: widget.AlignRight},
		{Header: "Date", Width: 10, Align: widget.AlignLeft},
		{Header: "Mkt Value", Width: 12, Align: widget.AlignRight},
		{Header: "Cost Basis", Width: 12, Align: widget.AlignRight},
		{Header: "Unreal", Width: 11, Align: widget.AlignRight},
		{Header: "Div", Width: 10, Align: widget.AlignRight},
		{Header: "Real", Width: 11, Align: widget.AlignRight},
		{Header: "Fees", Width: 9, Align: widget.AlignRight},
		{Header: "Total Ret", Width: 12, Align: widget.AlignRight},
		{Header: "Ret %", Width: 8, Align: widget.AlignRight},
	}, rows)

	if s.holdingsTable == nil {
		s.holdingsTable = widget.NewTable(columns)
	} else {
		s.holdingsTable.SetColumns(columns)
	}
	s.holdingsTable.SetRows(rows)
}

// formatHoldingRow formats a holding into table row strings.
func (s *portfolioViewState) formatHoldingRow(h *investment.Holding) []string {
	// Ticker
	ticker := ""
	if name, ok := s.data.securityNames[h.SecurityID]; ok {
		ticker = name
	}
	if !h.HasPricing {
		ticker = "~" + ticker
	}

	// Shares
	shares := h.Shares.String()

	// Avg Cost
	avgCost := accountPerShare(h.AvgCost, s.data.account)

	// Current price
	price := ""
	if h.HasPricing {
		price = accountPerShare(h.CurrentPrice, s.data.account)
	} else {
		price = "N/A"
	}

	// Price date
	priceDate := ""
	if h.HasPricing && !h.PriceDate.Time().IsZero() {
		priceDate = h.PriceDate.Time().Format("01/02/06")
	}

	// Market value
	mktValue := accountMoney(h.MarketValue, s.data.account)

	// Cost basis
	costBasis := accountMoney(h.CostBasis, s.data.account)

	// Unrealized gain (legacy Gain/Loss = MarketValue - CostBasis)
	unreal := accountMoney(h.GainLoss, s.data.account)

	// Cash dividends received against this position (DRIPs excluded — see spec)
	div := accountMoney(h.DividendsReceived, s.data.account)

	// Realized gain (from sells / fee liquidations). Non-lot accounts can't
	// replay realized gain across corporate actions, in which case the
	// holding flags it unavailable.
	real := accountMoney(h.RealizedGain, s.data.account)
	if h.RealizedGainUnavailable {
		real = "n/a"
	}

	// Fees paid (commissions). Stored as positive magnitude on the holding;
	// displayed negative so the subtraction in the total-return formula
	// reads naturally on the row.
	fees := accountMoney(h.FeesPaid, s.data.account)
	if !h.FeesPaid.IsZero() {
		fees = accountMoney(h.FeesPaid.Neg(), s.data.account)
	}

	// Total return = unreal + real + div − fees (per investment-total-return spec)
	totalRet := accountMoney(h.TotalReturn, s.data.account)

	// Return % over total cost deployed. Nil when no buys ever (shares only
	// received via transfer) — show placeholder.
	retPct := "—"
	if h.TotalReturnPct != nil {
		retPct = fmt.Sprintf("%.2f%%", *h.TotalReturnPct)
	}

	return []string{ticker, shares, avgCost, price, priceDate, mktValue, costBasis, unreal, div, real, fees, totalRet, retPct}
}

// buildLotsTable creates and populates the lot detail table.
func (s *portfolioViewState) buildLotsTable() {
	if s.data == nil || s.data.lotDetails == nil {
		return
	}

	lots := s.data.lotDetails
	rows := make([][]string, len(lots))
	for i, lot := range lots {
		rows[i] = formatLotDetailRow(&lot, s.data.account)
	}

	columns := fitNumberColumns([]widget.Column{
		{Header: "Purchase Date", Width: 13, Align: widget.AlignLeft},
		{Header: "Shares", Width: 12, Align: widget.AlignRight},
		{Header: "Cost/Share", Width: 12, Align: widget.AlignRight},
		{Header: "Cost Basis", Width: 14, Align: widget.AlignRight},
		{Header: "Cur. Value", Width: 14, Align: widget.AlignRight},
		{Header: "Gain/Loss", Width: 14, Align: widget.AlignRight},
		{Header: "G/L %", Width: 8, Align: widget.AlignRight},
	}, rows)

	if s.lotsTable == nil {
		s.lotsTable = widget.NewTable(columns)
	} else {
		s.lotsTable.SetColumns(columns)
	}
	s.lotsTable.SetRows(rows)
}

// formatLotDetailRow formats a lot detail into table row strings, its
// amounts in acct's currency.
func formatLotDetailRow(lot *investment.LotDetail, acct *account.Account) []string {
	purchaseDate := lot.PurchaseDate.Time().Format("01/02/06")
	shares := lot.Shares.String()
	costPerShare := accountPerShare(lot.CostPerShare, acct)
	costBasis := accountMoney(lot.CostBasis, acct)
	currentValue := accountMoney(lot.CurrentValue, acct)
	gainLoss := accountMoney(lot.GainLoss, acct)
	glPct := fmt.Sprintf("%.2f%%", lot.GainPct)

	return []string{purchaseDate, shares, costPerShare, costBasis, currentValue, gainLoss, glPct}
}

// headerExtraRows returns the rows the portfolio draws between its title and
// its separator: the two summary lines once the valuation loads, then the
// "Lots for <ticker>" sub-header in lots mode. tableContentRowOffset uses it.
func (s *portfolioViewState) headerExtraRows() int {
	n := 0
	if s.data != nil && s.data.valuation != nil {
		n += 2
	}
	if s.mode == portfolioViewLots {
		n++
	}
	return n
}

// renderSummary renders the summary bar showing account totals.
// Line 1 is the position snapshot (cash, value, cost, unrealized). Line 2
// is the total-return breakdown — the same shape as the investment
// register's TR row — so the user can see how realized gain, dividends,
// interest, and fees combine into the account-level total return.
//
// Each line fits the pane: the table and tableContentRowOffset count exactly
// two rows, so a wrap would put a click on the wrong holding. A line that is
// too wide leaves out whole figures, least needed first.
func (s *portfolioViewState) renderSummary(styles widget.Styles, contentWidth int) string {
	if s.data == nil || s.data.valuation == nil {
		return ""
	}

	v := s.data.valuation

	type metric struct {
		label string
		value string
		money types.Money
	}

	metrics := []metric{
		{label: "Cash", value: accountMoney(v.CashBalance, s.data.account), money: v.CashBalance},
		{label: "Mkt Value", value: accountMoney(v.MarketValue, s.data.account), money: v.MarketValue},
		{label: "Total", value: accountMoney(v.TotalValue, s.data.account), money: v.TotalValue},
		{label: "Cost Basis", value: accountMoney(v.TotalCostBasis, s.data.account), money: v.TotalCostBasis},
		{label: "Gain/Loss", value: accountMoney(v.TotalGainLoss, s.data.account), money: v.TotalGainLoss},
		{label: "G/L %", value: fmt.Sprintf("%.2f%%", v.TotalGainPct)},
	}

	// Build summary line: label: value pairs separated by spaces
	var parts []string
	for _, m := range metrics {
		labelStr := styles.Muted.Render(m.label + ":")
		valueStyle := styles.Bold
		if m.label == "Gain/Loss" || m.label == "G/L %" {
			if v.TotalGainLoss.IsNegative() {
				valueStyle = styles.Negative
			} else if !v.TotalGainLoss.IsZero() {
				valueStyle = styles.Positive
			}
		}
		parts = append(parts, labelStr+" "+valueStyle.Render(m.value))
	}

	// Cost Basis goes first (Mkt Value less Gain/Loss gives it), then Cash,
	// Mkt Value, G/L % and Gain/Loss. Total always stays.
	lineWidth := max(contentWidth-4, 1) // Padding(1, 2) in render
	line1 := widget.FitParts(parts, "  ", lineWidth, []int{3, 0, 1, 5, 4})
	line2 := s.renderTotalReturnLine(styles, lineWidth)
	if line2 == "" {
		return line1
	}
	return line1 + "\n" + line2
}

// renderTotalReturnLine builds the total-return breakdown line:
// Realized · Div · Int · Fees · Total return $ (pct%). FeesPaid is stored
// as a positive magnitude on the valuation per the total-return spec; we
// negate it before formatting so the subtraction reads naturally.
//
// The line fits in width cells: the breakdown fields go from the right
// until it fits, and the total return always stays.
func (s *portfolioViewState) renderTotalReturnLine(styles widget.Styles, width int) string {
	if s.data == nil || s.data.valuation == nil {
		return ""
	}
	v := s.data.valuation

	money := func(m types.Money) string {
		str := accountMoney(m, s.data.account)
		switch {
		case m.IsNegative():
			return styles.Negative.Render(str)
		case m.IsZero():
			return styles.Bold.Render(str)
		default:
			return styles.Positive.Render(str)
		}
	}

	feeStr := accountMoney(v.FeesPaid, s.data.account)
	feeRendered := styles.Bold.Render(feeStr)
	if !v.FeesPaid.IsZero() {
		feeStr = accountMoney(v.FeesPaid.Neg(), s.data.account)
		feeRendered = styles.Negative.Render(feeStr)
	}

	realizedField := styles.Muted.Render("Realized") + " " + money(v.RealizedGain)
	if v.AnyRealizedUnavailable {
		realizedField += " " + styles.Muted.Render("(partial)")
	}
	parts := []string{
		realizedField,
		styles.Muted.Render("Div") + " " + money(v.DividendsReceived),
		styles.Muted.Render("Int") + " " + money(v.InterestReceived),
		styles.Muted.Render("Fees") + " " + feeRendered,
	}

	pctStr := "—"
	if v.TotalReturnPct != nil {
		pctStr = fmt.Sprintf("%.2f%%", *v.TotalReturnPct)
	}
	total := styles.Muted.Render("Total return") + " " + money(v.TotalReturn) + " (" + pctStr + ")"
	if v.AnyRealizedUnavailable {
		total += " " + styles.Muted.Render("(partial)")
	}

	breakdown := widget.FitParts(parts, " · ", width-lipgloss.Width(total)-2, []int{3, 2, 1, 0})
	if breakdown == "" {
		return ansi.Truncate(total, width, "…")
	}
	return breakdown + "  " + total
}

// render renders the portfolio view.
func (s *portfolioViewState) render(styles widget.Styles, height int) string {
	if s.data == nil {
		return lipgloss.NewStyle().
			Padding(1, 2).
			Render(loadingText(s.loads, "portfolio"))
	}

	contentWidth := styles.ContentWidth()
	var sections []string

	// Title row: account name + "PORTFOLIO"
	acctName := strings.ToUpper(s.data.account.Name)
	titleSuffix := " PORTFOLIO"
	maxNameWidth := max(contentWidth-lipgloss.Width(titleSuffix)-4, 10)
	acctName = widget.Truncate(acctName, maxNameWidth)
	titleRow := styles.Title.Render(acctName + titleSuffix)
	sections = append(sections, titleRow)

	// Summary bar
	summary := s.renderSummary(styles, contentWidth)
	if summary != "" {
		sections = append(sections, summary)
	}

	// Separator
	sepWidth := max(contentWidth-4, 1)
	sections = append(sections, styles.Muted.Render(strings.Repeat("─", sepWidth)))

	// Calculate table height
	headerHeight := 1
	statusBarHeight := 1
	titleHeight := 1
	summaryHeight := 2
	separatorHeight := 1
	paddingHeight := 2 // top/bottom padding
	hintHeight := 1
	tableHeight := max(height-headerHeight-statusBarHeight-titleHeight-summaryHeight-separatorHeight-paddingHeight-hintHeight, 1)

	if s.mode == portfolioViewLots {
		// Show lot detail
		secTicker := ""
		if name, ok := s.data.securityNames[s.data.lotSecurityID]; ok {
			secTicker = name
		}
		sections = append(sections, styles.Bold.Render("  Lots for "+secTicker))

		if s.lotsTable != nil && len(s.data.lotDetails) > 0 {
			tableWidth := max(contentWidth-4, 1)
			sections = append(sections, s.lotsTable.Render(styles, tableWidth, tableHeight-1))
			if info := s.lotsTable.ScrollInfo(tableHeight - 2); info != "" {
				sections = append(sections, styles.Muted.Render("  "+info))
			}
		} else if s.data.lotsLoading {
			sections = append(sections, styles.Muted.Render("  "+loadingText(s.lots, "lots")))
		} else {
			sections = append(sections, styles.Muted.Render("  No lots"))
		}
	} else {
		// Show holdings table
		if s.holdingsTable != nil && len(s.holdings()) > 0 {
			tableWidth := max(contentWidth-4, 1)
			sections = append(sections, s.holdingsTable.Render(styles, tableWidth, tableHeight))
			if info := s.holdingsTable.ScrollInfo(tableHeight - 2); info != "" {
				sections = append(sections, styles.Muted.Render("  "+info))
			}
		} else {
			sections = append(sections, "")
			sections = append(sections, styles.Muted.Render("  No holdings"))
			sections = append(sections, "")
			sections = append(sections, styles.Muted.Render("  Press 'r' to switch to register view"))
		}
	}

	return lipgloss.NewStyle().
		Padding(1, 2).
		Render(strings.Join(sections, "\n"))
}

// selectedHolding returns the currently selected holding based on the table cursor.
func (s *portfolioViewState) selectedHolding() *investment.Holding {
	if s.holdingsTable == nil {
		return nil
	}

	cursor := s.holdingsTable.Cursor()
	holdings := s.holdings()
	if cursor < 0 || cursor >= len(holdings) {
		return nil
	}
	return &holdings[cursor]
}

// handlePortfolioKeys handles key presses in the portfolio view.
func (a *App) handlePortfolioKeys(msg tea.KeyPressMsg) (handled bool, cmd tea.Cmd) {
	// Esc in the lot detail shows the holdings again, also when the sidebar
	// has the focus (the sidebar has no Esc). On the holdings, the view does
	// not take Esc, so it goes back to the view before.
	if key.Matches(msg, a.keys.Escape) && a.portfolio.inLotDetail() {
		a.portfolio.showHoldings(a.portfolioTableFocused())
		return true, nil
	}

	// Handle Tab to switch focus between sidebar and table
	if key.Matches(msg, a.keys.Tab) || key.Matches(msg, a.keys.ShiftTab) {
		if a.sidebar.IsFocused() {
			a.sidebar.SetFocused(false)
			a.portfolio.setTableFocused(true)
		} else {
			a.sidebar.SetFocused(true)
			a.portfolio.setTableFocused(false)
		}
		return true, nil
	}

	// If sidebar has focus, delegate to sidebar handling
	if a.sidebar.IsFocused() {
		return a.handleSidebarKeys(msg)
	}

	// widget.Table-focused key handling
	if a.portfolio.data == nil {
		return false, nil
	}

	switch {
	case key.Matches(msg, a.keys.Up):
		a.portfolio.activeTable().MoveUp()
	case key.Matches(msg, a.keys.Down):
		a.portfolio.activeTable().MoveDown()
	case msg.String() == "home" || msg.String() == "g":
		a.portfolio.activeTable().MoveToTop()
	case msg.String() == "end" || msg.String() == "G":
		a.portfolio.activeTable().MoveToBottom()
	case msg.String() == "pgup":
		tableHeight := max(a.height-6, 1)
		a.portfolio.activeTable().PageUp(tableHeight)
	case msg.String() == "pgdown":
		tableHeight := max(a.height-6, 1)
		a.portfolio.activeTable().PageDown(tableHeight)
	case key.Matches(msg, a.keys.Enter):
		// Drill down into lot detail for lot-tracking accounts
		if a.portfolio.mode == portfolioViewHoldings {
			h := a.portfolio.selectedHolding()
			if h != nil && a.portfolio.data.account.TrackLots {
				return true, a.portfolio.openLots(a.portfolioDeps(), a.portfolio.data.account.ID, h.SecurityID)
			}
		}
	case msg.String() == "r":
		// Switch to register view
		a.switchView(ViewInvestmentRegister)
		return true, a.investmentRegister.load(a.investmentRegisterDeps(), a.portfolio.data.account.ID)
	case msg.String() == "s":
		// Open stock split dialog pre-selected to the highlighted holding's security
		if a.portfolio.mode == portfolioViewHoldings {
			if h := a.portfolio.selectedHolding(); h != nil {
				secID := h.SecurityID
				a.stockSplit.preSelectedID = &secID
				return true, a.loadStockSplitDialogData()
			}
		}
	default:
		return false, nil
	}

	return true, nil
}

// tableOnScreen returns the table that the view shows: the holdings, or in
// the lot detail the lots. It is nil when the view shows no table: before the
// holdings land, and in the lot detail until its lots land. The lot detail
// never gives the holdings table, which is not on screen then: the keys, the
// mouse and the focus moved its cursor while the lots loaded.
func (s *portfolioViewState) tableOnScreen() *widget.Table {
	if s.mode == portfolioViewLots {
		return s.lotsTable
	}
	return s.holdingsTable
}

// activeTable returns the table that the keys move: the table on screen, or,
// when there is none, a new empty table that no one sees, so a key moves
// nothing and no caller gets nil.
func (s *portfolioViewState) activeTable() *widget.Table {
	if t := s.tableOnScreen(); t != nil {
		return t
	}
	return widget.NewTable(nil)
}

// setTableFocused gives the focus to the table on screen, or takes it away,
// and always takes it from the other table. So no more than one table shows
// a cursor, it is the one that the keys move, and no table has the focus
// while the view shows none.
func (s *portfolioViewState) setTableFocused(focused bool) {
	onScreen := s.tableOnScreen()
	for _, t := range []*widget.Table{s.holdingsTable, s.lotsTable} {
		if t != nil {
			t.SetFocused(focused && t == onScreen)
		}
	}
}

// inLotDetail reports whether the lots of a holding are on screen.
func (s *portfolioViewState) inLotDetail() bool {
	return s.data != nil && s.mode == portfolioViewLots
}

// showHoldings puts the holdings on screen: it closes the lot detail, if it
// is open, and drops its lots and their table. A lot load still in flight is
// then dropped when it lands (applyLotDetail). With the old lots table kept,
// the next Enter on a holding gave the keys to that table, which is not on
// screen, until the new lots landed. tableFocused tells if the view's table
// has the focus, not the sidebar; the holdings table takes it.
func (s *portfolioViewState) showHoldings(tableFocused bool) {
	s.mode = portfolioViewHoldings
	if s.data != nil {
		s.data.lotDetails = nil
		s.data.lotSecurityID = types.NilID
		s.data.lotsLoading = false
	}
	s.lotsTable = nil
	s.setTableFocused(tableFocused)
}

// portfolioTableFocused reports whether the Portfolio view's table has the
// focus: the sidebar does not have it. An App built by a test can have no
// sidebar; then the table has the focus.
func (a *App) portfolioTableFocused() bool {
	return a.sidebar == nil || !a.sidebar.IsFocused()
}

// portfolioShortcuts returns the shortcut section for the portfolio help overlay.
func portfolioShortcuts() shortcutSection {
	return shortcutSection{
		Title: "Portfolio",
		Entries: []shortcutEntry{
			{Key: "Enter", Description: "Lot detail (lot-tracking)"},
			{Key: "s", Description: "Stock split for selected position"},
			{Key: "r", Description: "Switch to register"},
			{Key: "Tab", Description: "Switch sidebar/table"},
			{Key: "Esc", Description: "Close lot detail, else go back"},
		},
	}
}

// applyLotDetail installs the loaded lots for one holding and moves the
// focus from the holdings table to the lots table, when the view's table has
// it (tableFocused): with the sidebar focused, no table takes it. A
// portfolio unloaded while the lots were in flight drops them, and so does a
// portfolio that shows its holdings again (a reload of the portfolio landed
// first, or the user went back): the lots table is not on screen then.
func (s *portfolioViewState) applyLotDetail(securityID types.ID, lots []investment.LotDetail, tableFocused bool) {
	if s.data == nil || s.mode != portfolioViewLots {
		return
	}
	s.data.lotDetails = lots
	s.data.lotSecurityID = securityID
	s.data.lotsLoading = false
	s.buildLotsTable()
	s.setTableFocused(tableFocused)
}
