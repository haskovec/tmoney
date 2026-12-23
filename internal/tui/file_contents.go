package tui

import (
	tea "charm.land/bubbletea/v2"

	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

// The notes of a file change that closed a dialog. The Save of the dialog did
// not run.
const (
	switchClosedADialog  = "Another file opened. The dialog of the last file closed, and nothing changed."
	restoreClosedADialog = "A restore replaced the data. The open dialog closed, and nothing changed."
)

// forgetFileContents drops everything the App holds that names rows of the
// open file: the dialogs that act on them, the resume in flight, the sidebar
// selection, the pending IDs, the load numbers, and the state of each view.
// It runs when those rows are gone: switchDatabase calls it when another file
// opens, and afterRestore when a restore replaced the rows of the open file.
// note tells the user that a dialog closed.
//
// The two had a list each, and the lists drifted: a restore left every dialog
// open, so its Save wrote IDs and values of the rows before the restore into
// the restored ones, and it kept the selection and the pending IDs. Neither
// cleared the Reconciliation, the Amortization or the Corporate Actions view,
// so each showed the rows before until its next load landed, and Enter in the
// Reconciliation view finished the session of the rows before (HIGH-39).
//
// Each view state gets a new value whole, not field by field, so a field that
// a view adds later cannot stay behind. A view state or a row ID that App
// adds later must be here too: a guard test fails until it is
// (TestGuard_AFileChangeForgetsEveryViewStateAndRowID).
func (a *App) forgetFileContents(note string) {
	// The notes tell of the rows that are gone. The open after a restore
	// keeps them: afterRestore cleared the old ones, and the note that names
	// the safety backup must outlast that open.
	if a.restoring == nil {
		a.statusbar.ClearNotifications()
	}
	a.closeDialogsOfTheFile(note)

	// A resume, the selection and the pending IDs name rows that are gone. A
	// save, or a late result, would look for them and fail with "not found",
	// or after a restore find a row of the same ID with other data.
	a.resumeInFlight = nil
	if a.sidebar != nil {
		a.sidebar.Reset()
	}
	// No load gets 0, so a sidebar load of the rows before that is still in
	// flight is dropped (see loadOf). After a restore the App stays on the
	// old handle until the file opens again, so the file check does not drop
	// it then.
	a.sidebarLoads = 0
	a.opening = 0
	a.saving = dialogSave{}
	a.pendingRegisterSelectID = types.NilID
	a.investmentEditTxnID = types.NilID
	a.investmentNewTxnSecurityID = types.NilID

	// Each view as it is before its first load.
	a.dashboard = dashboardViewState{}
	a.register = registerViewState{}
	a.amortization = amortizationViewState{}
	a.scheduled = scheduledViewState{}
	a.reports = a.reports.forgotten()
	a.reconciliation = reconciliationViewState{}
	a.securities = securityViewState{}
	a.prices = priceViewState{}
	a.investmentRegister = investmentRegisterViewState{}
	a.portfolio = portfolioViewState{}
	a.corporateActions = corporateActionViewState{}
}

// forgotten is the reports state with nothing of the rows of the file. The e
// press that waits for its security keeps its number, one up, so that its
// late reply opens no dialog: from zero, the next e press could take the
// number of that reply.
func (s reportsViewState) forgotten() reportsViewState {
	return reportsViewState{allocation: allocationViewState{editRequest: s.allocation.editRequest + 1}}
}

// reloadOnDashboard shows the Dashboard and returns the loads of the open
// file that fill it, the sidebar and the count of due schedules, in one batch
// with more. It follows forgetFileContents.
func (a *App) reloadOnDashboard(more ...tea.Cmd) tea.Cmd {
	a.switchView(ViewDashboard)
	a.updateStatusBar()
	return tea.Batch(append([]tea.Cmd{
		a.loadSidebarData(),
		a.loadScheduledDueCount(),
		a.dashboard.load(a.dashboardDeps()),
	}, more...)...)
}

// closeDialogsOfTheFile closes every dialog of the open file when its rows are
// gone, and says so with note when one was open. A File > Open and a restore
// run as a command, so the user can open a dialog while they run; its Save
// would then act on the rows that are there now with the IDs and data of the
// rows before, or read view data that forgetFileContents clears. Help and
// About show nothing of a file and stay open (see modalEntry.close).
func (a *App) closeDialogsOfTheFile(note string) {
	open := false
	for _, e := range a.modals() {
		if e.close == nil {
			continue
		}
		open = open || e.modal.IsVisible()
		e.close(a)
	}
	if open {
		a.statusbar.AddNotification(note, widget.NotificationInfo)
	}
}
