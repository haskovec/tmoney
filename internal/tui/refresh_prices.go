package tui

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/tui/widget"
)

// defaultRefreshProviderName is the provider used by the TUI's "u"
// shortcut on the securities view. Tests register a fake provider under
// this name to exercise the refresh flow without hitting the network.
const defaultRefreshProviderName = "yahoo"

// priceRefreshCompleteMsg is dispatched after RefreshPrices returns so
// the main Update loop can update the status bar.
//
// file is the file that the refresh wrote to. It is a named field, not an
// embedded fileOf, so that Update does not drop the message after a File >
// Open: the refresh must end also then, or the u key stays blocked. Its
// summary and its reloads are for its own file only (applyPriceRefreshResult).
type priceRefreshCompleteMsg struct {
	result *price.RefreshResult
	err    error
	file   fileOf
}

// startPriceRefresh kicks off a bulk price refresh from a user
// keystroke. It guards against re-entry (a second `u` press while a
// refresh is in flight is a no-op so the user can't fire two concurrent
// Yahoo refreshes), parks an "Updating prices…" notification in the
// status bar so the user has feedback during a long run, and returns
// the underlying refreshPricesCmd. priceRefreshCompleteMsg's handler
// removes the notification, clears the flag, and adds the summary.
func (a *App) startPriceRefresh() tea.Cmd {
	if a.refreshingPrices {
		return nil
	}
	a.refreshingPrices = true
	a.refreshNotifID = a.statusbar.AddNotificationWithID("Updating prices…", widget.NotificationInfo)
	return a.refreshPricesCmd()
}

// refreshPricesCmd returns a tea.Cmd that calls
// services.Price.RefreshPrices for all visible securities using the default
// provider. The result is delivered as a priceRefreshCompleteMsg.
//
// It writes, but its requests can take minutes, so it is also a load of the
// file: a File > Open or New, a restore and the quit cancel it, and it keeps
// the prices that it stored. A switch of the view does not: the refresh serves
// each view, and its summary shows in the status bar.
func (a *App) refreshPricesCmd() tea.Cmd {
	if a.services.Price == nil {
		return func() tea.Msg {
			return priceRefreshCompleteMsg{err: fmt.Errorf("price service not available")}
		}
	}
	svc, file := a.services, a.fileOfOpen()
	ctx, end := file.loads.start(false)
	return asWrite(file, func(context.Context) tea.Msg {
		defer end()
		result, err := svc.Price.RefreshPrices(ctx, defaultRefreshProviderName, nil)
		return priceRefreshCompleteMsg{result: result, err: err, file: file}
	})
}

// summarizeRefreshResult builds a one-line status-bar summary of a
// completed RefreshPrices run, including up to the first three failure
// tickers when present.
func summarizeRefreshResult(result *price.RefreshResult) string {
	counts := result.CountByOutcome()
	skipped := counts[price.OutcomeSkippedHidden] +
		counts[price.OutcomeSkippedNoTicker] +
		counts[price.OutcomeSkippedCurrency]

	summary := fmt.Sprintf(
		"Prices: %d updated, %d up-to-date, %d skipped, %d failed",
		counts[price.OutcomeUpdated],
		counts[price.OutcomeUpToDate],
		skipped,
		counts[price.OutcomeFailed],
	)

	if counts[price.OutcomeFailed] > 0 {
		var failures []string
		for _, e := range result.Entries {
			if e.Outcome != price.OutcomeFailed {
				continue
			}
			failures = append(failures, e.Ticker)
			if len(failures) == 3 {
				break
			}
		}
		summary += " (" + strings.Join(failures, ", ")
		if counts[price.OutcomeFailed] > len(failures) {
			summary += ", ..."
		}
		summary += ")"
	}
	return summary
}

// refreshStoppedText says why a refresh of file stopped before its end, and
// what it left on file: the user left the file, or a restore replaced it.
func refreshStoppedText(file *db.DB, result *price.RefreshResult) string {
	name := filepath.Base(file.Path())
	if file.Replaced() {
		return fmt.Sprintf("The price refresh stopped: a restore replaced %s", name)
	}
	stored := 0
	if result != nil {
		stored = result.CountByOutcome()[price.OutcomeUpdated]
	}
	return fmt.Sprintf("The price refresh of %s stopped. Prices stored before that and kept: %d", name, stored)
}
