package tui

import (
	"context"
	"fmt"
	"path/filepath"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/config"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

// updateStatusBar updates the status bar context and key hints for the current view.
func (a *App) updateStatusBar() {
	context := a.currentView.String()
	if a.db != nil {
		context += " - " + filepath.Base(a.db.Path())
	}
	a.statusbar.SetContext(context)
	a.statusbar.SetKeyHints(a.getKeyHints())
}

// refreshKeyHints sets the status-bar key hints from the current state. Update
// calls it after every message, because a view's hints can change while the
// view stays on screen. An App built without a status bar has none to set.
func (a *App) refreshKeyHints() {
	if a.statusbar != nil {
		a.statusbar.SetKeyHints(a.getKeyHints())
	}
}

// baseTableRowOffset is the content rows above a table in the plain layout:
// top padding (1) + title (1) + separator (1).
const baseTableRowOffset = 3

// tableContentRowOffset returns the number of content rows that precede
// the active table's first y in the current view. Used by the mouse
// click handler to translate a screen-space Y into a table-space Y. A view
// that draws more rows between its title and its separator counts them in
// its tableRowOffset entry (views.go).
func (a *App) tableContentRowOffset() int {
	if e, ok := viewFor(a.currentView); ok && e.tableRowOffset != nil {
		return e.tableRowOffset(a)
	}
	return baseTableRowOffset
}

// activeTable returns the currently active table for the current view, or nil.
func (a *App) activeTable() *widget.Table {
	if e, ok := viewFor(a.currentView); ok && e.table != nil {
		return e.table(a)
	}
	return nil
}

// currentRegisterAccountID returns the account ID of the register currently on
// screen (regular or investment), or NilID when the current view is not a
// register. Used after a transfer save to select the leg belonging to the
// account the user is looking at.
func (a *App) currentRegisterAccountID() types.ID {
	switch a.currentView {
	case ViewRegister:
		if a.register.data != nil && a.register.data.account != nil {
			return a.register.data.account.ID
		}
	case ViewInvestmentRegister:
		if a.investmentRegister.data != nil && a.investmentRegister.data.account != nil {
			return a.investmentRegister.data.account.ID
		}
	}
	return types.NilID
}

// focusSidebar switches focus to the sidebar and unfocuses the active table.
func (a *App) focusSidebar() {
	a.sidebar.SetFocused(true)
	if tbl := a.activeTable(); tbl != nil {
		tbl.SetFocused(false)
	}
}

// focusContent switches focus to the content table and unfocuses the sidebar.
func (a *App) focusContent() {
	a.sidebar.SetFocused(false)
	if tbl := a.activeTable(); tbl != nil {
		tbl.SetFocused(true)
	}
}

// isDialogVisible returns true if any modal dialog is currently visible.
func (a *App) isDialogVisible() bool {
	for _, e := range a.modals() {
		if e.modal.IsVisible() {
			return true
		}
	}
	return a.corporateActions.detail != nil
}

// loadInvestmentEditTxn fetches the transaction currently being edited
// (a.investmentEditTxnID), returning nil when no edit is in progress. On a
// real lookup error (e.g. not-found, scan failure) it surfaces the error
// to the user via a.err AND resets investmentEditTxnID to NilID so the
// subsequent submit treats the dialog as new-mode rather than attempting
// to Delete a phantom row. The caller checks the returned (txn, ok); when
// ok is false the caller should abort dialog construction.
func (a *App) loadInvestmentEditTxn() (*investment.Transaction, bool) {
	if a.investmentEditTxnID == types.NilID || a.services.InvestmentValuation == nil {
		return nil, true
	}
	txn, err := a.services.InvestmentValuation.GetTransaction(context.TODO(), a.investmentEditTxnID)
	if err != nil {
		a.err = fmt.Errorf("failed to load transaction for editing: %w", err)
		a.investmentEditTxnID = types.NilID
		return nil, false
	}
	return txn, true
}

// invalidatePriceHistoryCache drops every cached chart-history slice so the
// next chart render re-fetches from the price service. Called after any
// investment transaction that may have inserted a new price row
// (Buy/Sell/Reinvest Dividend all auto-create a price record), so a user
// who edits a chart and then returns sees the fresh data point.
func (a *App) invalidatePriceHistoryCache() {
	if a.prices.data != nil && a.prices.data.historyCache != nil {
		a.prices.data.historyCache.Clear()
	}
}

// reloadCurrentView returns a tea.Cmd that reloads data for the active view
// and the sidebar. Used after undo/redo, and on Esc-back navigation so the
// destination view shows fresh state (e.g. a position created in the
// investment register shows up on Esc → portfolio).
func (a *App) reloadCurrentView() tea.Cmd {
	cmds := []tea.Cmd{a.loadSidebarData()}
	if e, ok := viewFor(a.currentView); ok {
		cmds = append(cmds, e.reload(a)...)
	}
	return tea.Batch(cmds...)
}

// refreshAfterCorporateAction returns the right reload command for the
// currently-active view after a corporate-action create or delete. The
// action mutates lots/positions/prices, so whichever view the user is on
// needs its data re-fetched; using a static "always reload Securities"
// reload leaves the Portfolio (or Investment Register) stale. The views that
// show such data say so in the view table (viewEntry.corporateActionData).
func (a *App) refreshAfterCorporateAction() tea.Cmd {
	if e, ok := viewFor(a.currentView); ok && e.corporateActionData {
		return tea.Batch(e.reload(a)...)
	}
	return a.loadSecurityViewData()
}

// rememberSavedDate seeds the session sticky date from a save. A zero date
// means the saver had none to offer, so the previous seed stands. See the
// txnDialogLastSavedDate doc on App for which dialogs read it.
func (a *App) rememberSavedDate(d types.Date) {
	if !d.IsZero() {
		a.txnDialogLastSavedDate = d
	}
}

// investmentRegisterAccountID is the account whose investment register is
// loaded, or NilID when no register is loaded.
func (a *App) investmentRegisterAccountID() types.ID {
	if a.investmentRegister.data == nil || a.investmentRegister.data.account == nil {
		return types.NilID
	}
	return a.investmentRegister.data.account.ID
}

// reloadInvestmentRegisterCmd re-fetches the loaded investment register, or
// returns nil when none is loaded. Every investment save ends this way.
func (a *App) reloadInvestmentRegisterCmd() tea.Cmd {
	id := a.investmentRegisterAccountID()
	if id.IsNil() {
		return nil
	}
	return a.investmentRegister.load(a.investmentRegisterDeps(), id)
}

// investmentDialogSeed is the App-owned context a security-bearing investment
// dialog needs to build its form. The three values live on App because each
// outlives any one dialog: editTxn is the row the register asked to edit,
// stickyDate is the session seed, and preselect is the one-shot security
// carried over from a locked register filter.
type investmentDialogSeed struct {
	// editTxn is the transaction being edited, or nil in new mode.
	editTxn *investment.Transaction
	// stickyDate seeds the Date field in new mode only.
	stickyDate types.Date
	// preselect is the security to pre-select in new mode, or NilID.
	preselect types.ID
	// currency is the investment account's currency code, for amounts the
	// dialog shows (a lot's cost per share).
	currency string
}

// takeInvestmentDialogSeed gathers the seed and consumes the one-shot
// pre-selected security, so a later dialog does not inherit it. ok is false
// when the edit lookup failed; the caller drops the message and a.err carries
// the reason (see loadInvestmentEditTxn).
func (a *App) takeInvestmentDialogSeed() (investmentDialogSeed, bool) {
	editTxn, ok := a.loadInvestmentEditTxn()
	if !ok {
		return investmentDialogSeed{}, false
	}
	seed := investmentDialogSeed{
		editTxn:    editTxn,
		stickyDate: a.txnDialogLastSavedDate,
		preselect:  a.investmentNewTxnSecurityID,
	}
	if d := a.investmentRegister.data; d != nil && d.account != nil {
		seed.currency = d.account.Currency
	}
	a.investmentNewTxnSecurityID = types.NilID
	return seed, true
}

// afterInvestmentSave applies what every investment dialog's save shares: the
// session sticky date, the row to select once the reload lands, and the
// status-bar note. It returns the register reload, or nil when no investment
// register is open.
//
// It leaves investmentEditTxnID as it is. Esc can close the dialog while its
// save runs, and the edit of another row can be open when the reply comes: a
// reset here made that edit write a new row.
func (a *App) afterInvestmentSave(savedDate types.Date, savedID types.ID, note string) tea.Cmd {
	a.rememberSavedDate(savedDate)
	a.investmentRegister.pendingSelectID = savedID
	a.statusbar.AddNotification(note, widget.NotificationInfo)
	return a.reloadInvestmentRegisterCmd()
}

// afterCorporateActionSaved applies what the three corporate-action dialogs
// share once the action executes: the session sticky date, the status-bar
// note, and the reload refreshAfterCorporateAction picks for the active view.
//
// A split divides the stored prices of its security, and a spin-off stores a
// price of the new security, so the chart history cache goes too.
func (a *App) afterCorporateActionSaved(savedDate types.Date, note string) tea.Cmd {
	a.rememberSavedDate(savedDate)
	a.statusbar.AddNotification(note, widget.NotificationInfo)
	a.invalidatePriceHistoryCache()
	return a.refreshAfterCorporateAction()
}

// afterRegisterSave selects the saved row and reloads the register and the
// sidebar. Shared by the transaction dialog and the split editor, which both
// write into whichever register the sidebar has selected.
func (a *App) afterRegisterSave(savedID types.ID) tea.Cmd {
	a.pendingRegisterSelectID = savedID
	return tea.Batch(
		a.loadRegisterData(a.sidebar.SelectedAccountID()),
		a.loadSidebarData(),
	)
}

// reloadAfterAccountWrite reloads the sidebar, the dashboard and the view on
// screen. Shared by the writes that change an account or the balances of many
// at once: an account save, close or reopen, a ledger move, a loan save, an
// import and a transfer linking. The view on screen reloads by its own entry
// in the view table, so no account view is left out.
func (a *App) reloadAfterAccountWrite() tea.Cmd {
	cmds := []tea.Cmd{a.loadSidebarData()}
	if a.currentView != ViewDashboard { // the view's own reload loads it
		cmds = append(cmds, a.dashboard.load(a.dashboardDeps()))
	}
	if e, ok := viewFor(a.currentView); ok {
		cmds = append(cmds, e.reload(a)...)
	}
	return tea.Batch(cmds...)
}

// copyConfig returns a copy of cfg, or nil. A load reads the config in its
// own goroutine, and Update can change it meanwhile (toggleClosedPositions),
// so a deps builder gives the load a copy made when Update makes the deps.
// The copy is shallow: RecentFiles shares its array. That is safe while
// Update replaces the slice (AddRecentFile) and does not edit it in place.
func copyConfig(cfg *config.Config) *config.Config {
	if cfg == nil {
		return nil
	}
	c := *cfg
	return &c
}
