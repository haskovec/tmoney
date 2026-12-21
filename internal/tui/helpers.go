package tui

import (
	"slices"
	"unicode/utf8"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/config"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

// formatDashboardMoney formats a Money value in dollars for dashboard display.
func formatDashboardMoney(m types.Money) string {
	return m.Format("USD")
}

// formatDashboardMoneyIn formats m in its own currency, with the same rules
// as the CLI (types.Money.Format), so a EUR balance never reads as dollars.
func formatDashboardMoneyIn(m types.Money, currency string) string {
	return m.Format(currency)
}

// accountMoney formats m in acct's currency, so that a EUR account's amounts
// never read as dollars; in dollars while acct is nil (before a view's data
// loads).
func accountMoney(m types.Money, acct *account.Account) string {
	if acct == nil {
		return formatDashboardMoney(m)
	}
	return formatDashboardMoneyIn(m, acct.Currency)
}

// formatPerShareIn formats an amount per share (a price or a cost per share)
// in currency, with the rules of the CLI (types.Money.FormatPerShare): to the
// cent from 1 up, and with each place up to types.PerSharePlaces below 1, so
// a price below one cent does not read as $0.00.
func formatPerShareIn(m types.Money, currency string) string {
	return m.FormatPerShare(currency)
}

// accountPerShare is accountMoney for an amount per share.
func accountPerShare(m types.Money, acct *account.Account) string {
	if acct == nil {
		return formatPerShareIn(m, "USD")
	}
	return formatPerShareIn(m, acct.Currency)
}

// fitWidth is the width of a column that cuts none of its cells: its usual
// width, or its widest cell when that is wider. A money column needs more
// than its usual width for a currency code: "JPY 1500000.00" is 14 cells.
// A cut amount would lose digits.
func fitWidth(usual int, cells ...string) int {
	w := usual
	for _, c := range cells {
		w = max(w, utf8.RuneCountInString(c))
	}
	return w
}

// fitNumberColumns returns cols with each fixed, right-aligned column as wide
// as its widest cell in rows, and never narrower than its usual width. Those
// columns hold amounts, prices, share counts and percentages. A cell wider
// than its column is cut with "…" and loses digits: "-$123456789.00" in 12
// cells shows as "-$123456789…". The usual width becomes the column's
// MinWidth: when the row is wider than the table, the column goes back to
// it after the text columns give up their width, so a wide number cuts only
// its own cell and does not push the columns on its right out of the table.
func fitNumberColumns(cols []widget.Column, rows [][]string) []widget.Column {
	out := slices.Clone(cols)
	for i, c := range out {
		if c.Width == 0 || c.Align != widget.AlignRight {
			continue
		}
		out[i].MinWidth = c.Width
		for _, row := range rows {
			if i < len(row) {
				out[i].Width = fitWidth(out[i].Width, row[i])
			}
		}
	}
	return out
}

// valuationOptions returns the ValuationOptions struct that callers
// should pass when requesting an investment account valuation. The
// IncludeClosed flag is sourced from cfg.ShowClosedPositions so the
// View → Show closed positions toggle plumbs through to every
// valuation-bearing view (dashboard cards, register header, portfolio
// holdings list). A nil cfg falls back to IncludeClosed=false so the
// helper is safe to call from tests that don't construct a config.
func (a *App) valuationOptions() investment.ValuationOptions {
	return valuationOptionsFor(a.cfg)
}

// valuationOptionsFor is valuationOptions for a config that a view's deps hand
// it, so a view state can build the options without App.
func valuationOptionsFor(cfg *config.Config) investment.ValuationOptions {
	if cfg == nil {
		return investment.ValuationOptions{}
	}
	return investment.ValuationOptions{IncludeClosed: cfg.ShowClosedPositions}
}
