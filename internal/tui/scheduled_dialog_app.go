package tui

import (
	"context"
	"slices"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

// App integration: the async data loads for new and edit, the key/action
// dispatchers the modal registry calls, the per-account category refresh, the
// create-category divert's opener and applier, and the relaunch into the
// paycheck wizard.

// loadNewScheduledDialogData returns a command that loads data for a new scheduled dialog.
func (a *App) loadNewScheduledDialogData() tea.Cmd {
	svc := a.services
	file, load := a.fileOfOpen(), a.opening.tag()
	return load.failing(func() tea.Msg {
		data := &scheduledDialogData{mode: scheduledDialogModeNew}

		if svc.Account != nil {
			accounts, err := svc.Account.List(context.TODO(), true)
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.accounts = accounts
		}

		if svc.Payee != nil {
			payees, err := svc.Payee.List(context.TODO())
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.payees = payees
		}
		if svc.Category != nil {
			categories, err := svc.Category.List(context.TODO())
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.categories = categories
		}

		return scheduledDialogDataMsg{data: data, fileOf: file, loadOf: load}
	})
}

// loadEditScheduledDialogData returns a command that loads data for editing a scheduled transaction.
func (a *App) loadEditScheduledDialogData() tea.Cmd {
	if a.scheduled.data == nil || a.scheduled.table == nil {
		return nil
	}

	cursor := a.scheduled.table.Cursor()
	if cursor < 0 || cursor >= len(a.scheduled.data.allTxns) {
		return nil
	}

	st := a.scheduled.data.allTxns[cursor]
	svc := a.services
	file, load := a.fileOfOpen(), a.opening.tag()
	return load.failing(func() tea.Msg {
		data := &scheduledDialogData{
			mode:       scheduledDialogModeEdit,
			scheduled:  st,
			isTransfer: st.IsTransfer(),
		}

		if svc.Account != nil {
			accounts, err := svc.Account.List(context.TODO(), false)
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			accounts, data.closedAccounts = partitionClosed(accounts)
			accounts, err = withScheduleAccounts(accounts, st, func(id types.ID) (*account.Account, error) {
				return svc.Account.GetByID(context.TODO(), id)
			})
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.accounts = accounts
		}

		if svc.Payee != nil {
			payees, err := svc.Payee.List(context.TODO())
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.payees = payees
		}
		if svc.Category != nil {
			categories, err := svc.Category.List(context.TODO())
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.categories = categories
		}

		return scheduledDialogDataMsg{data: data, fileOf: file, loadOf: load}
	})
}

// withScheduleAccounts returns the open accounts plus each account that the
// Edit form of st shows in a picker and that the open accounts do not
// include: its source, and for a transfer its destination. Such an account is
// closed. A combo cannot open with no selection, so without it the form would
// open on the first open account, and Save would move the schedule there.
// With it, Save keeps the schedule where it is, and the user can redirect it
// to an open account (specs/accounts.md). get loads an account by ID.
func withScheduleAccounts(accounts []*account.Account, st *scheduled.Transaction, get func(types.ID) (*account.Account, error)) ([]*account.Account, error) {
	ids := []types.ID{st.AccountID}
	if st.IsTransfer() {
		ids = append(ids, st.TransferAccountID.ID)
	}
	for _, id := range ids {
		if accountByID(accounts, id) != nil {
			continue
		}
		acct, err := get(id)
		if err != nil {
			return nil, err
		}
		accounts = append(accounts, acct)
	}
	return accounts, nil
}

// closedAccountPickError is the field error for a pick that movesOntoClosed
// refuses.
const closedAccountPickError = "Closed account: pick an open one"

// movesOntoClosed reports whether Save would put the schedule on a closed
// account: id is the account picked for a role (source or destination) and
// was is the account that role had when the form opened. A closed account
// takes no new schedule, but keeping one is allowed: the schedule already
// uses it, and Save must not move it. accounts is the list behind the picker.
func movesOntoClosed(accounts []*account.Account, id, was types.ID) bool {
	if id.IsNil() || id == was {
		return false
	}
	acct := accountByID(accounts, id)
	return acct != nil && acct.IsClosed()
}

// closeScheduledDialog clears the scheduled dialog state.
func (a *App) closeScheduledDialog() {
	a.sched = schedSurface{}
}

// handleScheduledDialogKey routes key events to the scheduled dialog.
func (a *App) handleScheduledDialogKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if a.sched.dlg == nil {
		return a, nil
	}
	return a.scheduledDialogAction(a.sched.dlg.HandleKey(msg))
}

// scheduledDialogAction dispatches a DialogAction for the scheduled dialog, from either input path.
func (a *App) scheduledDialogAction(action dialog.DialogAction) (tea.Model, tea.Cmd) {
	// Any key or click can have changed the Frequency.
	syncSemiMonthlyDayFields(a.sched.dlg)
	switch action {
	case dialog.DialogActionSubmit:
		if a.sched.data != nil && a.sched.data.isTransfer {
			return a.submitScheduledTransferDialog()
		}
		// A click on Save commits a moved Account highlight inside that
		// click, so the refresh below has not seen the new account yet. Run
		// it now. If it drops the chosen category, stop so the user sees it.
		dropped := a.refreshSchedCategoryOptionsForAccount()
		// The same click can commit a category; record it without the sign
		// rule, because Save never changes the sign.
		a.sched.syncCategorySign(false)
		if dropped {
			a.sched.dlg.ClearErrors()
			a.sched.dlg.Fields()[schedFieldCategory].Error = "Value Adjustment is only for asset accounts"
			return a, nil
		}
		return a.submitScheduledDialog()
	case dialog.DialogActionCancel:
		a.closeScheduledDialog()
		return a, nil
	case dialog.DialogActionAlternate:
		return a.relaunchScheduledAlternate()
	case dialog.DialogActionAddNew:
		if a.sched.data != nil && a.sched.data.isTransfer {
			return a.openCreateCategorySubDialogFromSchedTransfer()
		}
		return a.openCreateCategorySubDialogFromSched()
	}

	// The account picker is editable in this dialog; if the user just
	// switched it to (or away from) an asset account, refresh the
	// category options so Value Adjustment appears/disappears. No-op
	// unless the asset-ness actually changed. Skipped for the transfer
	// dialog, which has no category field.
	if a.sched.data != nil && !a.sched.data.isTransfer {
		a.refreshSchedCategoryOptionsForAccount()
		// A category pick (or the refresh dropping Value Adjustment) applies
		// the sign rule now, so the user sees the Amount change.
		a.sched.syncCategorySign(true)
	}

	return a, nil
}

// schedDialogIncludeValueAdjustment reports whether the scheduled
// dialog's currently selected account is an asset account, and thus
// whether the Value Adjustment category should be offered in its
// category picker.
func (a *App) schedDialogIncludeValueAdjustment() bool {
	if a.sched.dlg == nil || a.sched.data == nil {
		return false
	}
	fields := a.sched.dlg.Fields()
	if len(fields) <= schedFieldAccount {
		return false
	}
	acctIdx := fields[schedFieldAccount].SelectedIndex
	if acctIdx < 0 || acctIdx >= len(a.sched.accountIDs) {
		return false
	}
	return accountIsAssetByID(a.sched.data.accounts, a.sched.accountIDs[acctIdx])
}

// refreshSchedCategoryOptionsForAccount rebuilds the scheduled dialog's
// category combo when the selected account's asset-ness has changed
// since the options were last built — surfacing or hiding the Value
// Adjustment category accordingly. It preserves the current category
// selection by ID and is a no-op when nothing changed (so it is cheap
// to call on every keypress). It reports dropped when the selected
// category is not in the new list (Value Adjustment on a non-asset
// account), in which case the selection falls back to "(None)".
func (a *App) refreshSchedCategoryOptionsForAccount() (dropped bool) {
	if a.sched.dlg == nil {
		return false
	}
	fields := a.sched.dlg.Fields()
	if len(fields) <= schedFieldCategory {
		return false
	}

	includeVA := a.schedDialogIncludeValueAdjustment()
	hasVA := slices.Contains(a.sched.categoryOptions, category.ValueAdjustmentCategoryName)
	if hasVA == includeVA {
		return false
	}

	catField := fields[schedFieldCategory]
	selectedID := types.NilID
	if catField.SelectedIndex >= 0 && catField.SelectedIndex < len(a.sched.categoryIDs) {
		selectedID = a.sched.categoryIDs[catField.SelectedIndex]
	}

	// The loader read the categories when the dialog opened, and a category
	// made from the dialog is added to them, so the list is current. Do not
	// read it again here.
	options, ids := buildCategoryOptionsFor(a.sched.categories, includeVA)
	a.sched.categoryOptions = options
	a.sched.categoryIDs = ids
	catField.Options = options

	newIdx := -1
	for i, id := range ids {
		if id == selectedID {
			newIdx = i
			break
		}
	}
	if newIdx < 0 {
		catField.SelectIndex(0)
		return !selectedID.IsNil()
	}
	catField.SelectIndex(newIdx)
	return false
}

// openCreateCategorySubDialogFromSched hides the scheduled dialog and opens
// the inline create-category sub-dialog seeded with the typed query from the
// Category combo. The scheduled dialog's field state is preserved by keeping
// the dialog alive (just hidden) for the duration of the divert; restoration
// on cancel and post-create wiring happens through the createCatDialog
// handlers.
func (a *App) openCreateCategorySubDialogFromSched() (tea.Model, tea.Cmd) {
	if a.sched.dlg == nil {
		return a, nil
	}
	fields := a.sched.dlg.Fields()
	if len(fields) <= schedFieldCategory {
		return a, nil
	}
	catField := fields[schedFieldCategory]
	query := catField.TakeAddNewQuery()

	parents := a.createCatParentsFor(createCatSourceSchedDialog)
	parent, name := splitCategoryQuery(query)
	defaultType := category.TypeExpense
	if len(fields) > schedFieldAmount {
		defaultType = inferCategoryTypeFromAmount(fields[schedFieldAmount].Value)
	}
	a.createCat.open(originFrom(createCatSourceSchedDialog), name, parent, parents, defaultType)
	a.sched.dlg.SetVisible(false)
	return a, nil
}

// applyCreatedCategoryToSched is the per-surface applier called by the
// createCategoryRequestMsg router when the originating surface was the New /
// Edit Scheduled Transaction dialog. It reloads the dialog's category list
// with newCat pre-selected on the Category combo, advances focus to Amount,
// re-shows the scheduled dialog, and clears the create-category sub-dialog.
func (a *App) applyCreatedCategoryToSched(newCat *category.Category, cats []*category.Category) {
	if a.sched.dlg == nil {
		a.createCat.close()
		return
	}
	options, ids := buildCategoryOptionsFor(cats, a.schedDialogIncludeValueAdjustment())
	a.sched.categoryIDs = ids
	a.sched.categoryOptions = options
	a.sched.categories = cats

	if len(a.sched.dlg.Fields()) > schedFieldCategory {
		catField := a.sched.dlg.Fields()[schedFieldCategory]
		catField.Options = options
		newIdx := 0
		for i, id := range ids {
			if id == newCat.ID {
				newIdx = i
				break
			}
		}
		catField.SelectIndex(newIdx)
		a.sched.syncCategorySign(true)
		// Focus advances to Amount so the user can keep typing.
		a.sched.dlg.SetFocusIndex(schedFieldAmount)
		a.sched.dlg.SetVisible(true)
	}
	a.createCat.close()
}

// relaunchAsPaycheckWizard closes the scheduled-edit dialog and
// opens the paycheck wizard pre-filled from the in-flight schedule.
func (a *App) relaunchAsPaycheckWizard() (tea.Model, tea.Cmd) {
	if a.sched.dlg == nil || a.sched.data == nil {
		return a, nil
	}
	if a.sched.data.mode != scheduledDialogModeEdit || a.sched.data.scheduled == nil {
		return a, nil
	}
	st := a.sched.data.scheduled
	accounts := a.sched.data.accounts
	payees := a.sched.data.payees
	categoryOptions := a.sched.categoryOptions
	categoryIDs := a.sched.categoryIDs

	// Refuse rather than pre-fill wrong. The wizard's pickers only offer
	// active accounts, so a closed deposit account would silently resolve to
	// the first active one and a closed transfer destination to "(None)" —
	// and saving now rewrites the live schedule rather than misfiling a
	// duplicate.
	if missingAccountForPaycheckEdit(st, accounts) {
		if a.statusbar != nil {
			a.statusbar.SetToast(
				"This paycheck uses a closed account. Reopen the account to edit it as a paycheck.",
				widget.NotificationAlert,
			)
		}
		return a, widget.ClearToastCmd()
	}

	a.closeScheduledDialog()
	a.paycheck.openFromSchedule(st, accounts, payees, categoryOptions, categoryIDs)
	return a, nil
}

// scheduleWantsLoanEdit reports whether the Edit Series dialog should offer
// "Edit as loan →" for st (and route the alternate action to the loan wizard):
// loan-shaped, or loan-adoptable and not paycheck-shaped. Loan-shaped takes
// precedence; loan-shaped and paycheck-shaped are mutually exclusive (their
// split tags cannot coexist), so this only guards the rare untagged-adoptable
// schedule that also passes the paycheck heuristic.
func (a *App) scheduleWantsLoanEdit(st *scheduled.Transaction) bool {
	if a.services.Scheduled == nil || st == nil {
		return false
	}
	if a.services.Scheduled.IsLoanShaped(context.TODO(), st) {
		return true
	}
	return a.services.Scheduled.IsLoanAdoptable(context.TODO(), st) && !looksLikePaycheck(st)
}

// maybeAddEditAsLoanButton replaces the Edit Series dialog's buttons with an
// "Edit as loan →" affordance (mirroring "Edit as paycheck →") when st wants a
// loan edit. Called after buildEditScheduledDialog, so it overrides that
// function's default Save/Cancel set.
func (a *App) maybeAddEditAsLoanButton(st *scheduled.Transaction) {
	if a.sched.dlg == nil || !a.scheduleWantsLoanEdit(st) {
		return
	}
	a.sched.dlg.SetButtons([]dialog.DialogButton{
		{Label: "Save", Primary: true},
		{Label: "Cancel"},
		{Label: "Edit as loan →", Action: dialog.DialogActionAlternate},
	})
}

// relaunchScheduledAlternate dispatches the Edit Series dialog's alternate
// action to the loan wizard for a loan-shaped / loan-adoptable schedule, else
// to the paycheck wizard (its original owner).
func (a *App) relaunchScheduledAlternate() (tea.Model, tea.Cmd) {
	if a.sched.data != nil && a.scheduleWantsLoanEdit(a.sched.data.scheduled) {
		return a.relaunchAsLoanWizard()
	}
	return a.relaunchAsPaycheckWizard()
}

// relaunchAsLoanWizard closes the scheduled-edit dialog and opens the loan
// wizard prefilled from the in-flight loan-shaped / loan-adoptable schedule.
func (a *App) relaunchAsLoanWizard() (tea.Model, tea.Cmd) {
	if a.sched.dlg == nil || a.sched.data == nil {
		return a, nil
	}
	if a.sched.data.mode != scheduledDialogModeEdit || a.sched.data.scheduled == nil {
		return a, nil
	}
	st := a.sched.data.scheduled
	a.closeScheduledDialog()
	return a, a.loan.openForEdit(a.loanDeps(), st)
}
