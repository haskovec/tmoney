package tui

import (
	"context"
	"fmt"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// The split surface: the controller half of the split editor. splitSurface
// owns open, submit and close and the create-category hooks; App supplies the
// services through splitDeps and the divert into the create-category
// sub-dialog, which is a sibling surface's state.
//
// Two parents open this surface — the transaction dialog and the scheduled
// dialog — and the second also owns its own save path, because a scheduled
// save may first ask the user to confirm a demotion. So the surface offers
// submit for the transaction case and scheduledSplits for the scheduled
// one, and never reaches into either parent.

// splitDeps is what the split surface needs from outside itself. Every dep is
// a func that splitDeps() binds to the file that is open when Update makes the
// deps, so a command made before a file switch still acts on its own file;
// and deps are passed to each call, never stored, because close() resets the
// surface to its zero value. The rules are pinned by
// TestGuard_ControllerDepsAreFuncs, TestControllerDeps_KeepTheirFileAcrossASwitch
// and TestGuard_NoSurfaceStructHoldsItsDeps.
type splitDeps struct {
	// database runs the save and the payee that it creates in one
	// transaction (withNewPayee).
	database     func() *db.DB
	payees       func() *payee.Service
	transactions func() *transaction.Service
	undo         func() *undo.Manager
	// file tags the result of the save (see fileOf).
	file func() fileOf
}

// splitDeps binds the split surface to the services App owns. Every accessor
// may legitimately return nil — an App built by a test has no services — so
// each caller keeps its own nil guard.
func (a *App) splitDeps() splitDeps {
	undoManager := a.undoManager
	svc := a.services
	file := a.fileOfOpen()
	database := a.db
	return splitDeps{
		database:     func() *db.DB { return database },
		payees:       func() *payee.Service { return svc.Payee },
		transactions: func() *transaction.Service { return svc.Transaction },
		undo:         func() *undo.Manager { return undoManager },
		file:         func() fileOf { return file },
	}
}

// splitOpen is what a parent hands the split editor when it opens it: the
// parent amount the rows must sum to, the category picker, the transfer
// targets, and the rows to seed from when the parent already has splits.
type splitOpen struct {
	amount          types.Money
	categoryOptions []string
	categoryIDs     []types.ID
	// seedSplits, when non-empty, pre-populates the rows — the edit case. A
	// parent that is creating passes none.
	seedSplits     []*transaction.Split
	accountOptions []string
	accountIDs     []types.ID
	// closedAccounts are the closed accounts of the file, for a seeded line
	// that transfers to one (see SplitDialog.SetTransferTargets).
	closedAccounts []*account.Account
	// accountID is the parent's own account, excluded from the transfer
	// targets so a row cannot transfer to the account it is already in.
	accountID types.ID
	// currency is the parent account's currency code.
	currency string
	// categories is the category list behind categoryIDs, for the category
	// sign rule. Nil gives every pick no sign: a pick only clears a lone "-".
	categories []*category.Category
}

// openForTransaction builds the editor over a regular transaction's pending
// scalar fields. Submit then saves through the transaction service.
func (s *splitSurface) openForTransaction(pending *pendingSplitTransaction, o splitOpen) {
	*s = splitSurface{pendingTxn: pending, editor: newSplitEditor(o)}
}

// openForSchedule builds the editor over a scheduled transaction's pending
// scalar fields. The scheduled dialog saves it, through scheduledSplits.
func (s *splitSurface) openForSchedule(pending *pendingSplitScheduled, o splitOpen) {
	*s = splitSurface{pendingScheduled: pending, editor: newSplitEditor(o)}
}

func newSplitEditor(o splitOpen) *SplitDialog {
	var editor *SplitDialog
	if len(o.seedSplits) > 0 {
		editor = NewSplitDialogFromExisting(o.amount, o.categoryOptions, o.categoryIDs, o.seedSplits)
	} else {
		editor = NewSplitDialog(o.amount, o.categoryOptions, o.categoryIDs)
	}
	editor.closedTargets = o.closedAccounts
	editor.SetTransferTargets(o.accountOptions, o.accountIDs, o.accountID)
	editor.currency = o.currency
	editor.SetCategories(o.categories)
	return editor
}

// editsSchedule reports whether the open editor belongs to a scheduled
// transaction, whose save the scheduled dialog owns.
func (s *splitSurface) editsSchedule() bool { return s.pendingScheduled != nil }

// handleKey gives the editor the key and reports what it wants done about it.
// An unbuilt surface asks for nothing.
func (s *splitSurface) handleKey(msg tea.KeyPressMsg) dialog.DialogAction {
	if s.editor == nil {
		return dialog.DialogActionNone
	}
	return s.editor.HandleKey(msg)
}

// handleMouse translates a click into the editor's action. The coordinate
// transform reconstructs what app_view composites — the rendered panel centred
// with widget.OverlayCenter — so a click maps to the same content-local
// position the renderer drew. Wheel events and other buttons are ignored; the
// editor has no scroll surface.
func (s *splitSurface) handleMouse(msg tea.MouseMsg, styles widget.Styles, screenWidth, screenHeight int) dialog.DialogAction {
	if s.editor == nil {
		return dialog.DialogActionNone
	}
	click, ok := msg.(tea.MouseClickMsg)
	if !ok || click.Button != tea.MouseLeft {
		return dialog.DialogActionNone
	}
	overlay := s.editor.Render(styles)
	startCol, startRow := widget.OverlayTopLeft(overlay, screenWidth, screenHeight)
	m := msg.Mouse()
	// Content-local offsets inside the panel: border (1) + h-padding (2) on X,
	// border (1) + v-padding (1) on Y.
	return s.editor.HandleMouseLocal(m.X-startCol-3, m.Y-startRow-2)
}

// close clears the surface. The zero value is the closed state, so this is the
// whole of it — and it stays that way only because the deps are a call
// parameter rather than a field.
func (s *splitSurface) close() { *s = splitSurface{} }

// submit validates the rows and returns the command that saves the regular
// transaction they belong to, creating it or replacing an existing one's
// splits in one undo unit. A nil command means validation failed: the editor
// carries its inline error. The surface stays open: it closes when the save
// succeeds (see dialog_save.go). A surface opened for a schedule has no
// transaction to save; its parent calls scheduledSplits instead.
func (s *splitSurface) submit(deps splitDeps) tea.Cmd {
	if s.editor == nil || s.pendingTxn == nil {
		return nil
	}

	splits, err := s.editor.buildSplits()
	if err != nil {
		s.editor.errorMsg = err.Error()
		return nil
	}

	pending := s.pendingTxn
	file := deps.file()
	return asWrite(file, func() tea.Msg {
		// The payee is found or created in the transaction of the write
		// (withNewPayee), so a save that is refused leaves no new payee.
		txnSvc, undoMgr, database, payees := deps.transactions(), deps.undo(), deps.database(), deps.payees()

		if pending.existing != nil {
			// Edit mode — update parent and replace splits in one undo unit.
			updated := *pending.existing
			updated.Date = pending.date
			updated.Amount = pending.amount
			updated.Status = pending.status
			updated.SetMemo(pending.memo)
			updated.PayeeID = types.NullableID{Valid: false}
			// A split transaction has no parent-level category.
			updated.CategoryID = types.NullableID{Valid: false}
			// Re-stamp split transaction_id to the parent.
			for _, sp := range splits {
				sp.TransactionID = updated.ID
			}

			if txnSvc != nil && undoMgr != nil {
				setPayee := func(id types.ID) { updated.PayeeID = types.NullableID{ID: id, Valid: true} }
				cmd := withNewPayee(database, payees, pending.payeeName, setPayee, undo.NewEditTransactionWithSplitsCommand(txnSvc, &updated, splits))
				if err := undoMgr.Execute(context.TODO(), cmd); err != nil {
					return errMsg{err: fmt.Errorf("failed to save split transaction: %w", err)}
				}
			}
			return splitDialogSavedMsg{savedID: updated.ID, fileOf: file}
		}

		// Build transaction (no category when using splits)
		txn := transaction.NewTransactionFull(pending.accountID, pending.date, pending.amount, types.NilID, types.NilID, pending.memo)
		txn.Status = pending.status
		// Stamp each line with the new row's ID, as the edit branch does. The
		// editor builds its lines before the row exists, with no transaction
		// ID, and CreateWithSplits refuses a line without one: a new split
		// transaction could not be saved.
		for _, sp := range splits {
			sp.TransactionID = txn.ID
		}

		// Save with splits via undo manager
		if txnSvc != nil && undoMgr != nil {
			cmd := withNewPayee(database, payees, pending.payeeName, txn.SetPayee, undo.NewCreateTransactionWithSplitsCommand(txnSvc, txn, splits))
			if err := undoMgr.Execute(context.TODO(), cmd); err != nil {
				return errMsg{err: fmt.Errorf("failed to save split transaction: %w", err)}
			}
		}

		return splitDialogSavedMsg{savedID: txn.ID, fileOf: file}
	})
}

// scheduledSplits validates the rows on behalf of the scheduled dialog and
// hands back the pending schedule with the rows it should save. ok is false
// when nothing is open for a schedule or validation failed; in the second case
// the editor carries its inline error. What follows — a demotion confirm, then
// the save — is the scheduled dialog's. The editor stays open under it, with
// its rows, until the save succeeds.
func (s *splitSurface) scheduledSplits() (pending *pendingSplitScheduled, splits []*transaction.Split, ok bool) {
	if s.editor == nil || s.pendingScheduled == nil {
		return nil, nil, false
	}
	splits, err := s.editor.buildSplits()
	if err != nil {
		s.editor.errorMsg = err.Error()
		return nil, nil, false
	}
	return s.pendingScheduled, splits, true
}

// showSaveError shows the error of a save under the rows. The editor has one
// error line and no field for the values of the parent.
func (s *splitSurface) showSaveError(err error) {
	if s.editor != nil {
		s.editor.errorMsg = err.Error()
	}
}

func (s *splitSurface) clearErrors() {
	if s.editor != nil {
		s.editor.errorMsg = ""
	}
}

// beginCreateCategory hides the editor and reports the focused row, the query
// typed into its picker, and the category type the row's amount implies (see
// SplitDialog.beginCreateCategory). The editor is kept alive (hidden) so its
// row state survives the divert; applyCreatedCategory re-shows it with the new
// category selected, reshow does so after a cancel. It reports false when no
// editor is open, in which case nothing was hidden and the caller must not
// open the sub-dialog.
func (s *splitSurface) beginCreateCategory() (row int, query string, defaultType category.Type, ok bool) {
	if s.editor == nil {
		return -1, "", category.TypeExpense, false
	}
	row, query, defaultType = s.editor.beginCreateCategory()
	s.editor.SetVisible(false)
	return row, query, defaultType, true
}

// applyCreatedCategory puts the new category on the originating row (see
// SplitDialog.applyCreatedCategory) and re-shows the editor. The persist is
// asynchronous, so a surface the user has closed in the meantime is left
// alone.
func (s *splitSurface) applyCreatedCategory(newCat *category.Category, cats []*category.Category, originRow int) {
	if s.editor == nil {
		return
	}
	s.editor.applyCreatedCategory(newCat, cats, originRow)
	s.editor.SetVisible(true)
}

// reshow makes the editor visible again after a create-category divert the
// user cancelled. Nil-safe, because the divert can outlive the surface.
func (s *splitSurface) reshow() {
	if s.editor != nil {
		s.editor.SetVisible(true)
	}
}

// -----------------------------------------------------------------------------
// App glue. Everything below is a thin wrapper supplying the services, the
// screen geometry, and the divert into a sibling surface. No behaviour lives
// here: an action the surface owns must not have a second implementation on
// App.
// -----------------------------------------------------------------------------

// handleSplitDialogKey routes key events to the split dialog.
func (a *App) handleSplitDialogKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	return a.splitDialogAction(a.split.handleKey(msg))
}

// splitDialogAction dispatches a DialogAction for the split dialog. Both the
// key path and the mouse path call it, so a click cannot drift from a
// keypress (specs/tui.md).
//
// AddNew is the one arm that stays on App: it writes createCat, which is
// another surface's state, and a surface must not reach into a sibling. The
// scheduled Submit arm stays too, because that save belongs to the scheduled
// dialog.
func (a *App) splitDialogAction(action dialog.DialogAction) (tea.Model, tea.Cmd) {
	switch action {
	case dialog.DialogActionSubmit:
		if a.split.editsSchedule() {
			return a.submitScheduledSplitDialog()
		}
		return a, a.saveOpenDialog(a.split.submit(a.splitDeps()))
	case dialog.DialogActionCancel:
		a.split.close()
	case dialog.DialogActionAddNew:
		return a.openCreateCategorySubDialogFromSplit()
	}

	return a, nil
}

// handleSplitDialogMouse is the registry's onMouse override for the split
// editor. The editor is not a dialog.Dialog, so the default mouse walk cannot
// hit-test its rows; the surface maps the click itself and the result goes
// through the same dispatcher as the keyboard.
func (a *App) handleSplitDialogMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	return a.splitDialogAction(a.split.handleMouse(msg, a.styles, a.width, a.height))
}

// openCreateCategorySubDialogFromSplit hides the split dialog and opens the
// inline create-category sub-dialog for the currently-focused row's Category
// field. Restoration on cancel and post-create wiring happen through the
// createCatDialog handlers.
func (a *App) openCreateCategorySubDialogFromSplit() (tea.Model, tea.Cmd) {
	row, query, defaultType, ok := a.split.beginCreateCategory()
	if !ok {
		return a, nil
	}
	origin := originFrom(createCatSourceSplitDialog)
	origin.splitRow = row
	parent, name := splitCategoryQuery(query)
	a.createCat.open(origin, name, parent, a.createCatParentsFor(origin.surface), defaultType)
	return a, nil
}

// applyCreatedCategoryToSplit is the per-surface applier called by the
// createCategoryRequestMsg router when the originating surface was the split
// dialog. The surface applies the category to its own rows; App clears the
// sub-dialog and the originating-row handle, which are its own state.
func (a *App) applyCreatedCategoryToSplit(newCat *category.Category, cats []*category.Category) {
	a.split.applyCreatedCategory(newCat, cats, a.createCat.openedFrom().splitRow)
	a.createCat.close()
}
