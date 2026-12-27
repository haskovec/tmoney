package tui

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/haskovec/tmoney/internal/report"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

// reportType represents which report is being displayed.
type reportType int

const (
	reportTypeNetWorth reportType = iota
	reportTypeSpending
	reportTypeHoldings
	reportTypeAllocation
)

// reportsViewState is everything the Reports view owns. Its zero value is the
// view before its first load.
type reportsViewState struct {
	data       *reportsViewData
	holdings   holdingsViewState
	allocation allocationViewState
	// loads orders the loads of the view (see loadOf).
	loads loadSeq
	// asked is what the newest load asked for, or nil before the first. The
	// report on screen stays until the newest load lands, so a reload loads
	// asked, not the report on screen: a reload of that would be newer than
	// the load asked for last, and show the old report again (see loadOf).
	asked *reportRequest
}

// reset gives the view the state that it has before its first load. The e
// press that waits for its security keeps its number, one up, so that its
// late reply opens no dialog: from zero, the next e press could take the
// number of that reply.
func (s *reportsViewState) reset() {
	*s = reportsViewState{allocation: allocationViewState{editRequest: s.allocation.editRequest + 1}}
}

// reportRequest is what a load of the Reports view asks for.
type reportRequest struct {
	rtype            reportType
	year, month      int
	includeTransfers bool
}

// reportsViewData holds the loaded data for the reports view.
type reportsViewData struct {
	rtype    reportType
	netWorth *report.NetWorth
	spending *report.Spending
	holdings *report.Holdings
	// allocation is the asset allocation report.
	allocation *report.Allocation
	year       int
	month      int // 1-12 for monthly, 0 for yearly
	// includeTransfers folds categorized transfers into the spending report.
	// Session-only state (like the period), reset on a fresh entry to the view.
	includeTransfers bool
}

// reportsViewDataLoadedMsg is sent when reports data has been loaded.
type reportsViewDataLoadedMsg struct {
	data *reportsViewData
	fileOf
	loadOf
}

// reportsDeps is what the Reports view needs from outside itself. Every dep is
// a func bound to the file that is open when Update makes the deps, so a load
// made before a file switch reads only its own file; and deps are passed to
// each call, never stored in the view state. Both rules are pinned by the
// guards that run over viewControllers.
type reportsDeps struct {
	reports func() *report.Service
	// securities loads the security that `e` edits from the allocation
	// report.
	securities func() *security.Service
	// file tags the messages of the loads (see fileOf).
	file func() fileOf
	// opening tags the load that opens the dialog (see App.opening). Unlike the
	// other deps it must be called on the Update loop.
	opening func() loadOf
}

// reportsDeps binds the Reports view to the services App owns. The accessor
// may return nil, because an App built by a test has no services, so each
// caller keeps its own nil guard.
func (a *App) reportsDeps() reportsDeps {
	svc := a.services
	file := a.fileOfOpen()
	return reportsDeps{
		reports:    func() *report.Service { return svc.Report },
		securities: func() *security.Service { return svc.Security },
		file:       func() fileOf { return file },
		opening:    a.opening.tag,
	}
}

// load returns a command that loads report data for the reports view. The
// service is read through the deps when the command runs.
func (s *reportsViewState) load(d reportsDeps, rt reportType, year, month int, includeTransfers bool) tea.Cmd {
	s.asked = &reportRequest{rtype: rt, year: year, month: month, includeTransfers: includeTransfers}
	file, load := d.file(), s.loads.tag()
	return load.failing(asLoad(file, func(ctx context.Context) tea.Msg {
		data := &reportsViewData{
			rtype:            rt,
			year:             year,
			month:            month,
			includeTransfers: includeTransfers,
		}

		switch rt {
		case reportTypeNetWorth:
			if reports := d.reports(); reports != nil {
				report, err := reports.NetWorthReport(ctx)
				if err != nil {
					return errMsg{err: err, fileOf: file}
				}
				data.netWorth = report
			}
		case reportTypeSpending:
			if reports := d.reports(); reports != nil {
				var report *report.Spending
				var err error
				if month > 0 {
					report, err = reports.SpendingByCategoryMonth(ctx, year, month, includeTransfers)
				} else {
					report, err = reports.SpendingByCategoryYear(ctx, year, includeTransfers)
				}
				if err != nil {
					return errMsg{err: err, fileOf: file}
				}
				data.spending = report
			}
		case reportTypeHoldings:
			if reports := d.reports(); reports != nil {
				report, err := reports.Holdings(ctx)
				if err != nil {
					return errMsg{err: err, fileOf: file}
				}
				data.holdings = report
			}
		case reportTypeAllocation:
			if reports := d.reports(); reports != nil {
				report, err := reports.Allocation(ctx)
				if err != nil {
					return errMsg{err: err, fileOf: file}
				}
				data.allocation = report
			}
		}

		return reportsViewDataLoadedMsg{data: data, fileOf: file, loadOf: load}
	}))
}

// handleKey handles key presses in the reports view.
func (s *reportsViewState) handleKey(d reportsDeps, msg tea.KeyPressMsg, keys keyMap) (handled bool, cmd tea.Cmd) {
	if s.data == nil {
		return false, nil
	}
	if s.handleHoldingsKey(msg, keys) {
		return true, nil
	}
	if took, cmd := s.handleAllocationKey(d, msg, keys); took {
		return true, cmd
	}

	switch {
	case key.Matches(msg, keys.Left):
		// Navigate to previous period
		return true, s.previousPeriod(d)

	case key.Matches(msg, keys.Right):
		// Navigate to next period
		return true, s.nextPeriod(d)

	case msg.String() == "n":
		// Switch to net worth report
		now := time.Now()
		return true, s.load(d, reportTypeNetWorth, now.Year(), int(now.Month()), s.data.includeTransfers)

	case msg.String() == "s":
		// Switch to spending report
		year := s.data.year
		month := s.data.month
		if month == 0 {
			month = int(time.Now().Month())
		}
		return true, s.load(d, reportTypeSpending, year, month, s.data.includeTransfers)

	case msg.String() == "i":
		// Switch to the holdings report
		return true, s.load(d, reportTypeHoldings, s.data.year, s.data.month, s.data.includeTransfers)

	case msg.String() == "a":
		// Switch to the asset allocation report
		return true, s.load(d, reportTypeAllocation, s.data.year, s.data.month, s.data.includeTransfers)

	case msg.String() == "y":
		// Toggle to yearly spending view (only for spending)
		if s.data.rtype == reportTypeSpending {
			return true, s.load(d, reportTypeSpending, s.data.year, 0, s.data.includeTransfers)
		}

	case msg.String() == "m":
		// Toggle to monthly spending view (only for spending)
		if s.data.rtype == reportTypeSpending && s.data.month == 0 {
			return true, s.load(d, reportTypeSpending, s.data.year, int(time.Now().Month()), s.data.includeTransfers)
		}

	case msg.String() == "t":
		// Toggle folding categorized transfers into the spending report
		if s.data.rtype == reportTypeSpending {
			return true, s.load(d, reportTypeSpending, s.data.year, s.data.month, !s.data.includeTransfers)
		}

	default:
		return false, nil
	}

	return true, nil
}

// request returns what the view asked for last: asked, or, for a report put
// on screen with no load (a test), that report. It is false when there is
// neither.
func (s *reportsViewState) request() (reportRequest, bool) {
	if s.asked != nil {
		return *s.asked, true
	}
	if s.data == nil {
		return reportRequest{}, false
	}
	return reportRequest{rtype: s.data.rtype, year: s.data.year, month: s.data.month,
		includeTransfers: s.data.includeTransfers}, true
}

// reload loads again the report that was asked for last, or returns nil when
// none was.
func (s *reportsViewState) reload(d reportsDeps) tea.Cmd {
	r, ok := s.request()
	if !ok {
		return nil
	}
	return s.load(d, r.rtype, r.year, r.month, r.includeTransfers)
}

// previousPeriod navigates to the previous time period for reports.
func (s *reportsViewState) previousPeriod(d reportsDeps) tea.Cmd {
	if s.data == nil || s.data.rtype != reportTypeSpending {
		return nil
	}

	year := s.data.year
	month := s.data.month

	if month > 0 {
		// Monthly: go to previous month
		month--
		if month < 1 {
			month = 12
			year--
		}
	} else {
		// Yearly: go to previous year
		year--
	}

	return s.load(d, reportTypeSpending, year, month, s.data.includeTransfers)
}

// nextPeriod navigates to the next time period for reports.
func (s *reportsViewState) nextPeriod(d reportsDeps) tea.Cmd {
	if s.data == nil || s.data.rtype != reportTypeSpending {
		return nil
	}

	year := s.data.year
	month := s.data.month

	if month > 0 {
		// Monthly: go to next month
		month++
		if month > 12 {
			month = 1
			year++
		}
	} else {
		// Yearly: go to next year
		year++
	}

	return s.load(d, reportTypeSpending, year, month, s.data.includeTransfers)
}

// render renders the reports view. height is the terminal height, which
// sizes the holdings and allocation tables; look gives the allocation
// report its class colors and its pie.
func (s *reportsViewState) render(styles widget.Styles, height int, look reportsLook) string {
	if s.data == nil {
		return lipgloss.NewStyle().
			Padding(1, 2).
			Render(loadingText(s.loads, "reports"))
	}

	switch s.data.rtype {
	case reportTypeNetWorth:
		return s.renderNetWorth(styles)
	case reportTypeSpending:
		return s.renderSpending(styles)
	case reportTypeHoldings:
		return s.renderHoldings(styles, height)
	case reportTypeAllocation:
		return s.renderAllocation(styles, height, look)
	default:
		return lipgloss.NewStyle().
			Padding(1, 2).
			Render("Unknown report type")
	}
}

// renderNetWorth renders the net worth report.
func (s *reportsViewState) renderNetWorth(styles widget.Styles) string {
	if s.data.netWorth == nil {
		return lipgloss.NewStyle().
			Padding(1, 2).
			Render("No net worth data available. Add accounts to get started.")
	}

	contentWidth := styles.ContentWidth()
	nw := s.data.netWorth

	var sections []string

	// Title row: NET WORTH REPORT + date
	dateStr := nw.AsOfDate.Time().Format("Jan 2, 2006")
	titleText := "NET WORTH REPORT"
	asOf := "As of: " + dateStr
	// Measure the text that is rendered, prefix included: sizing the gap from the
	// bare date once left the row seven cells over and wrapped the year.
	padding := max(contentWidth-lipgloss.Width(titleText)-lipgloss.Width(asOf)-4, 1)
	titleRow := styles.Title.Render(titleText) + strings.Repeat(" ", padding) + styles.Muted.Render(asOf)
	sections = append(sections, titleRow)

	// Separator
	sepWidth := max(contentWidth-4, 1)
	sections = append(sections, styles.Muted.Render(strings.Repeat("═", sepWidth)))

	// Net worth summary, one line per currency
	sections = append(sections, "")
	sections = append(sections, renderNetWorthSummary(styles, nw)...)
	sections = append(sections, "")

	// Assets and liabilities columns, plain: the report shows no investment
	// detail (no ▸/▾, no total-return lines, no holdings), so it does not
	// depend on what the Dashboard has loaded or expanded, and it records no
	// mouse hit-test rows.
	sections = append(sections, renderAssetLiabilityColumns(styles, nw, contentWidth, nil, nil))

	// Navigation hints. They leave out whole hints to fit, the current
	// view's first; "esc back" stays.
	hints := []string{"n net worth", "s spending", "i holdings", "a allocation", "esc back"}
	sections = append(sections, "")
	sections = append(sections, styles.Muted.Render("  "+widget.FitParts(hints, "  ", sepWidth-2, []int{0, 3, 2, 1})))

	return lipgloss.NewStyle().
		Padding(1, 2).
		Render(strings.Join(sections, "\n"))
}

// renderSpending renders the spending by category report.
func (s *reportsViewState) renderSpending(styles widget.Styles) string {
	if s.data.spending == nil {
		return lipgloss.NewStyle().
			Padding(1, 2).
			Render("No spending data available. Add transactions to see reports.")
	}

	contentWidth := styles.ContentWidth()
	sr := s.data.spending

	var sections []string

	// Title row
	titleText := "SPENDING BY CATEGORY"
	if s.data.includeTransfers {
		titleText += "  (incl. transfers)"
	}
	periodText := sr.Period
	padding := max(contentWidth-lipgloss.Width(titleText)-lipgloss.Width(periodText)-4, 1)
	titleRow := styles.Title.Render(titleText) + strings.Repeat(" ", padding) + styles.Bold.Render(periodText)
	sections = append(sections, titleRow)

	// Separator
	sepWidth := max(contentWidth-4, 1)
	sections = append(sections, styles.Muted.Render(strings.Repeat("═", sepWidth)))

	if len(sr.Sections) == 0 {
		sections = append(sections, "")
		sections = append(sections, styles.Muted.Render("  No spending data for this period"))
	} else {
		// widget.Column header. Each cell is padded to its column before it
		// is styled: a style's color codes are not cells, so a width in the
		// format string would count them and the columns would not line up.
		tableWidth := max(contentWidth-4, 1)
		amountWidth := spendingAmountWidth(sr)
		barWidth := max(
			// Reserve space for indent(2), name(20), amount, percent(7), gaps(4)
			tableWidth-33-amountWidth, 4)

		headerLine := fmt.Sprintf("  %-20s %*s %7s  %s", "Category", amountWidth, "Amount", "% Total", "")
		sections = append(sections, styles.TableHeader.Render(headerLine))

		// One block per currency, each with its own TOTAL: money in
		// different currencies is never added, and a percentage is of its
		// own currency's total.
		multi := len(sr.Sections) > 1
		for i, sec := range sr.Sections {
			if multi {
				if i > 0 {
					sections = append(sections, "")
				}
				sections = append(sections, styles.Bold.Render("  "+sec.Currency))
			}
			pad := func(m types.Money) string {
				return fmt.Sprintf("%*s", amountWidth, formatDashboardMoneyIn(m, sec.Currency))
			}

			// Category rows
			for _, cat := range sec.Categories {
				// Parent category row with bar
				name := widget.PadRight(widget.Truncate(cat.Name, 20), 20)
				pct := fmt.Sprintf("%.1f%%", cat.Percentage)
				bar := renderSpendingBar(cat.Percentage, barWidth)

				line := fmt.Sprintf("  %s %s %7s  %s",
					styles.Bold.Render(name),
					styles.Negative.Render(pad(cat.Amount)),
					pct,
					styles.Negative.Render(bar))
				sections = append(sections, line)

				// Subcategory rows
				for _, sub := range cat.Subcategories {
					subName := widget.PadRight("  "+widget.Truncate(sub.Name, 18), 20)
					subLine := fmt.Sprintf("  %s %s",
						styles.Muted.Render(subName),
						styles.Muted.Render(pad(sub.Amount)))
					sections = append(sections, subLine)
				}
			}

			// Total row
			label := "TOTAL"
			if multi {
				label += " " + sec.Currency
			}
			sections = append(sections, styles.Muted.Render("  "+strings.Repeat("─", tableWidth-2)))
			totalLine := fmt.Sprintf("  %s %s %7s",
				styles.Bold.Render(widget.PadRight(label, 20)),
				styles.Negative.Bold(true).Render(pad(sec.Total)),
				"100.0%")
			sections = append(sections, totalLine)
		}
	}

	// Period navigation
	sections = append(sections, "")
	prevPeriod, nextPeriod := s.adjacentPeriods()
	navLine := fmt.Sprintf("  %s  %s  %s",
		styles.Muted.Render(fmt.Sprintf("< %s", prevPeriod)),
		styles.Bold.Render(periodText),
		styles.Muted.Render(fmt.Sprintf("%s >", nextPeriod)))
	sections = append(sections, navLine)

	// Navigation hints. They leave out whole hints to fit, the current
	// view's first; "esc back" stays.
	modeHint := "m monthly"
	if s.data.month > 0 {
		modeHint = "y yearly"
	}
	hints := []string{"<-> period", modeHint, "t transfers", "n net worth", "s spending", "i holdings", "a allocation", "esc back"}
	sections = append(sections, styles.Muted.Render("  "+widget.FitParts(hints, "  ", contentWidth-6, []int{4, 6, 5, 3, 2, 1, 0})))

	return lipgloss.NewStyle().
		Padding(1, 2).
		Render(strings.Join(sections, "\n"))
}

// spendingAmountWidth is the width of the spending report's Amount column:
// 12 cells, or its widest amount, in its own currency, when that is wider.
// All the currencies share the column.
func spendingAmountWidth(sr *report.Spending) int {
	var cells []string
	for _, sec := range sr.Sections {
		cells = append(cells, formatDashboardMoneyIn(sec.Total, sec.Currency))
		for _, cat := range sec.Categories {
			cells = append(cells, formatDashboardMoneyIn(cat.Amount, sec.Currency))
			for _, sub := range cat.Subcategories {
				cells = append(cells, formatDashboardMoneyIn(sub.Amount, sec.Currency))
			}
		}
	}
	return fitWidth(12, cells...)
}

// adjacentPeriods returns display strings for the previous and next periods.
func (s *reportsViewState) adjacentPeriods() (string, string) {
	if s.data == nil {
		return "", ""
	}

	year := s.data.year
	month := s.data.month

	if month > 0 {
		// Monthly
		prevMonth := month - 1
		prevYear := year
		if prevMonth < 1 {
			prevMonth = 12
			prevYear--
		}
		nextMonth := month + 1
		nextYear := year
		if nextMonth > 12 {
			nextMonth = 1
			nextYear++
		}
		prev := time.Date(prevYear, time.Month(prevMonth), 1, 0, 0, 0, 0, time.UTC).Format("Jan 2006")
		next := time.Date(nextYear, time.Month(nextMonth), 1, 0, 0, 0, 0, time.UTC).Format("Jan 2006")
		return prev, next
	}

	// Yearly
	return fmt.Sprintf("%d", year-1), fmt.Sprintf("%d", year+1)
}

// renderSpendingBar renders a horizontal bar chart segment for spending percentage.
func renderSpendingBar(percentage float64, maxWidth int) string {
	if maxWidth <= 0 {
		return ""
	}
	filled := max(min(int(math.Round(percentage/100.0*float64(maxWidth))), maxWidth), 0)
	return strings.Repeat("█", filled) + strings.Repeat("░", maxWidth-filled)
}

// hints is the status bar's key hints for the report on screen.
func (s *reportsViewState) hints() string {
	switch {
	case s.holdingsReport() != nil:
		return s.holdingsHints()
	case s.allocationReport() != nil:
		return s.allocationHints()
	}
	return "←→ period  n net worth  s spending  i holdings  a allocation  y year  m month  esc back"
}

// tableOnScreen is the table the mouse and the wheel address: the holdings
// or the allocation report's table on screen, or nil for the other reports.
func (s *reportsViewState) tableOnScreen() *widget.Table {
	if tbl := s.holdingsTableOnScreen(); tbl != nil {
		return tbl
	}
	return s.allocationTableOnScreen()
}

// clickRow takes a click on a row of the table on screen; the cursor is
// already on it.
func (s *reportsViewState) clickRow(row int) {
	s.clickHoldingsRow(row)
	s.clickAllocationRow(row)
}

// closeDrillDowns goes back to the top table of the report on screen.
func (s *reportsViewState) closeDrillDowns() {
	s.closeSplit()
	s.closeDrill()
}
