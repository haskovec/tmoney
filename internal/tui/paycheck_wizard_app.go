package tui

import (
	"context"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// The paycheck surface: the controller half of the wizard. paycheckSurface
// owns open, submit, close and the create-category hooks; App supplies the
// services through paycheckDeps and the divert into the create-category
// sub-dialog, which is a sibling surface's state. The App glue at the end of
// this file is thin on purpose — an action the surface owns must not have a
// second implementation on App.

// paycheckDeps is what the paycheck surface needs from outside itself. The two
// constraints are the ones of transferDeps:
//
//   - Every dep is a func that paycheckDeps() binds to the file that is open
//     when Update makes the deps. A command made before a file switch runs
//     after it, and must still act on its own file.
//   - Deps are passed to each call and never stored on the surface, because
//     close() resets the surface to its zero value and would zero them.
//
// Both are pinned by tests: TestGuard_ControllerDepsAreFuncs,
// TestControllerDeps_KeepTheirFileAcrossASwitch and
// TestGuard_NoSurfaceStructHoldsItsDeps.
type paycheckDeps struct {
	// database runs the save and the payee that it creates in one
	// transaction (withNewPayee).
	database   func() *db.DB
	accounts   func() *account.Service
	categories func() *category.Service
	payees     func() *payee.Service
	scheduled  func() *scheduled.Service
	undo       func() *undo.Manager
	// file tags the messages of the loads (see fileOf).
	file func() fileOf
	// opening tags the load that opens the dialog (see App.opening). Unlike the
	// other deps it must be called on the Update loop.
	opening func() loadOf
}

// paycheckDeps binds the paycheck surface to the services App owns. Every
// accessor may legitimately return nil — an App built by a test has no services
// — so each caller keeps its own nil guard.
func (a *App) paycheckDeps() paycheckDeps {
	undoManager := a.undoManager
	svc := a.services
	file := a.fileOfOpen()
	database := a.db
	return paycheckDeps{
		database:   func() *db.DB { return database },
		accounts:   func() *account.Service { return svc.Account },
		categories: func() *category.Service { return svc.Category },
		payees:     func() *payee.Service { return svc.Payee },
		scheduled:  func() *scheduled.Service { return svc.Scheduled },
		undo:       func() *undo.Manager { return undoManager },
		file:       func() fileOf { return file },
		opening:    a.opening.tag,
	}
}

// paycheckSurface is the paycheck wizard as a modal surface. Its zero value is
// closed; close() resets it to that.
//
// Unlike the dialog-backed surfaces it does not embed modalSurface: the wizard
// is its own form widget with its own Render and hit-testing, so the surface
// wraps the wizard rather than a *dialog.Dialog.
type paycheckSurface struct {
	wizard *PaycheckWizard
}

func (s *paycheckSurface) IsVisible() bool { return s != nil && s.wizard.IsVisible() }

func (s *paycheckSurface) Render(styles widget.Styles) string { return s.wizard.Render(styles) }

// showSaveError shows the error of a save in the wizard's one error line.
func (s *paycheckSurface) showSaveError(err error) {
	if s.wizard != nil {
		s.wizard.errorMsg = err.Error()
	}
}

func (s *paycheckSurface) clearErrors() {
	if s.wizard != nil {
		s.wizard.errorMsg = ""
	}
}

func (s *paycheckSurface) TextFocus() *dialog.Field { return s.wizard.TextFocus() }

// paycheckWizardDataMsg carries the dependencies needed to construct
// a PaycheckWizard. Dispatched asynchronously by open.
type paycheckWizardDataMsg struct {
	accounts        []*account.Account
	categoryOptions []string
	categoryIDs     []types.ID
	fileOf
	loadOf
}

// open returns the command that loads the accounts and categories a new
// wizard needs. The wizard is built when the resulting message reaches
// applyData; there is nothing to mutate before the data lands, so the receiver
// goes unread — open is a method because opening is the surface's operation,
// not App's.
func (s *paycheckSurface) open(deps paycheckDeps) tea.Cmd {
	file, load := deps.file(), deps.opening()
	return load.failing(asLoad(file, func(ctx context.Context) tea.Msg {
		var accounts []*account.Account
		if svc := deps.accounts(); svc != nil {
			acs, err := svc.List(ctx, true)
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			accounts = acs
		}

		var categories []*category.Category
		if svc := deps.categories(); svc != nil {
			cs, err := svc.List(ctx)
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			categories = cs
		}

		categoryOptions, categoryIDs := buildCategoryOptions(categories)
		return paycheckWizardDataMsg{
			accounts:        accounts,
			categoryOptions: categoryOptions,
			categoryIDs:     categoryIDs,
			fileOf:          file,
			loadOf:          load,
		}
	}))
}

// applyData builds a fresh wizard over the loaded accounts and categories.
func (s *paycheckSurface) applyData(msg paycheckWizardDataMsg) {
	s.wizard = NewPaycheckWizard(msg.categoryOptions, msg.categoryIDs, msg.accounts)
}

// openFromSchedule builds the wizard pre-filled from an existing paycheck
// schedule, for the Edit-as-paycheck relaunch. The caller has already checked
// that every account the schedule names is one the pickers will offer.
func (s *paycheckSurface) openFromSchedule(
	st *scheduled.Transaction,
	accounts []*account.Account,
	payees []*payee.Payee,
	categoryOptions []string,
	categoryIDs []types.ID,
) {
	s.wizard = NewPaycheckWizardFromSchedule(st, accounts, payees, categoryOptions, categoryIDs)
}

// handleKey gives the wizard the key and reports what it wants done about it.
// An unbuilt surface asks for nothing.
func (s *paycheckSurface) handleKey(msg tea.KeyPressMsg) dialog.DialogAction {
	if s.wizard == nil {
		return dialog.DialogActionNone
	}
	return s.wizard.HandleKey(msg)
}

// handleMouse translates a click into the wizard's action. The wizard's
// hit-testing is style-dependent, which is why this is not the mouseTarget
// shape the dialog-backed surfaces share (see modalMouseAction).
func (s *paycheckSurface) handleMouse(msg tea.MouseMsg, styles widget.Styles, screenWidth, screenHeight int) dialog.DialogAction {
	if s.wizard == nil {
		return dialog.DialogActionNone
	}
	return s.wizard.HandleMouse(msg, styles, screenWidth, screenHeight)
}

// close clears the surface. The zero value is the closed state, so this is the
// whole of it — and it stays that way only because the deps are a call
// parameter rather than a field.
func (s *paycheckSurface) close() { *s = paycheckSurface{} }

// submit validates the wizard's state and returns the command that persists
// the schedule. A nil command means validation failed: the wizard stays open
// with errorMsg set. The surface closes when the save succeeds (see dialog_save.go).
//
// A wizard opened by Edit-as-paycheck carries the schedule it came from, and
// then this updates that record instead of creating a second one — which is
// what "two paychecks pending after one edit" was.
func (s *paycheckSurface) submit(deps paycheckDeps) tea.Cmd {
	w := s.wizard
	if w == nil {
		return nil
	}

	accountID := w.lookupAccountID(w.accountField.SelectedIndex)
	if accountID.IsNil() {
		w.errorMsg = "Pick a deposit account"
		return nil
	}

	nextDate, err := parseDateInput(w.nextPaydayField.Value)
	if err != nil {
		w.errorMsg = "Next payday: invalid date (MM/DD/YYYY)"
		return nil
	}

	freqOpt := w.frequencyOption()
	days := semiMonthlyDays{first: freqOpt.dayOfMonth, second: freqOpt.secondaryDayOfMonth}
	if freqOpt.otherDays {
		w.firstDayField.Error, w.secondDayField.Error = "", ""
		var ok bool
		if days, ok = readSemiMonthlyDays(w.editSchedule, w.firstDayField, w.secondDayField); !ok {
			// The wizard shows one error line, not one for each field.
			f := w.firstDayField
			if f.Error == "" {
				f = w.secondDayField
			}
			w.errorMsg = f.Label + ": " + f.Error
			w.focusToTarget(wizardFocusTarget{kind: wizardFocusField, field: f})
			return nil
		}
	}

	parentAmount, splits, err := w.BuildSplits()
	if err != nil {
		w.errorMsg = err.Error()
		return nil
	}

	// Reject self-transfers: a row that targets the deposit account.
	for _, sp := range splits {
		if sp.TransferAccountID.Valid && sp.TransferAccountID.ID == accountID {
			w.errorMsg = "A transfer row's destination cannot be the deposit account"
			return nil
		}
	}

	employer := strings.TrimSpace(w.employerField.Value)
	memo := strings.TrimSpace(w.memoField.Value)
	// The save edits a copy, made here on the Update goroutine: the wizard
	// opened on the row that the Scheduled view shows, and the save runs on a
	// goroutine of its own. An edit in place raced with the view, and a save
	// that failed left the view with values that were never saved (HIGH-37).
	existing := w.editSchedule.Clone()

	file := deps.file()
	return asWrite(file, func(ctx context.Context) tea.Msg {
		undoMgr, schedSvc := deps.undo(), deps.scheduled()
		if undoMgr == nil || schedSvc == nil {
			return errMsg{err: fmt.Errorf("services not available")}
		}

		// The employer payee is found or created in the transaction of the
		// write (withNewPayee), so a save that is refused leaves no new payee.
		database, payees := deps.database(), deps.payees()

		// applyWizard writes every field the wizard owns — in both directions —
		// and nothing else. Both the create and the edit path run it, so the
		// two cannot drift: on a fresh record each clear is a no-op, and on an
		// existing one each clear is the whole point.
		//
		// It deliberately leaves EndDate, Occurrences, OccurrencesRemaining,
		// AutoPost, PostLeadDays and AmountEstimateCount alone. The wizard has no widget for any of them, so an edit must
		// preserve what is stored. Do not "reset them to be safe" either:
		// SetEndDate clears Occurrences and SetOccurrences clears EndDate.
		applyWizard := func(st *scheduled.Transaction) {
			st.AccountID = accountID
			// The stored entry keeps the frequency, the interval and the days.
			// Each other entry is the whole cadence that its label names: a
			// leftover interval would make "Weekly" every 2 weeks, and a
			// leftover DayOfMonth would pin every future occurrence of a
			// Monthly schedule to a day that the wizard does not show.
			if !freqOpt.stored {
				days.applyTo(st, freqOpt.frequency)
				st.SetInterval(1)
				if freqOpt.frequency != scheduled.FrequencySemiMonthly {
					st.ClearDayOfMonth()
				}
			}

			// The field is labelled "Next payday" and is pre-filled from
			// NextDate, so NextDate is what it writes. StartDate is the
			// historical anchor and stays as loaded — except when the user
			// moves the next payday behind it, which Service.Update would
			// otherwise snap straight back and swallow the edit.
			st.NextDate = nextDate
			if st.NextDate.Before(st.StartDate) {
				st.StartDate = st.NextDate
			}

			st.SetAmount(parentAmount)
			// withNewPayee sets the employer, when the field has one.
			st.ClearPayee()
			// A multi-line parent carries no scalar category.
			st.ClearCategory()
			// SetMemo("") clears, so blanking the field is honoured.
			st.SetMemo(memo)
			st.Splits = scheduled.SplitCollection(splits)
		}

		if existing != nil {
			applyWizard(existing)
			cmd := withNewPayee(database, payees, employer, existing.SetPayee, undo.NewEditScheduledTransactionCommand(schedSvc, existing))
			if err := undoMgr.Execute(ctx, cmd); err != nil {
				return errMsg{err: fmt.Errorf("failed to update scheduled transaction: %w", err)}
			}
			return scheduledDialogSavedMsg{fileOf: file}
		}

		st := scheduled.NewTransaction(accountID, freqOpt.frequency, nextDate)
		applyWizard(st)
		cmd := withNewPayee(database, payees, employer, st.SetPayee, undo.NewCreateScheduledTransactionCommand(schedSvc, st))
		if err := undoMgr.Execute(ctx, cmd); err != nil {
			return errMsg{err: fmt.Errorf("failed to create scheduled transaction: %w", err)}
		}
		return scheduledDialogSavedMsg{fileOf: file}
	})
}

// beginCreateCategory hides the wizard and reports the line whose combo
// activated the [+ Add new category…] row, with the query typed into it. The
// query is cleared, the same as on the other typeahead-combo surfaces. The
// wizard is kept alive (hidden) so its row state survives the divert;
// applyCreatedCategory re-shows it with the new category selected, reshow
// does so after a cancel. It reports false when no line's combo is focused,
// in which case nothing was hidden and the caller must not open the
// sub-dialog.
func (s *paycheckSurface) beginCreateCategory() (line *PaycheckLine, query string, ok bool) {
	w := s.wizard
	if w == nil {
		return nil, "", false
	}
	line = w.lineForSelectField(w.focusedTarget().field)
	if line == nil {
		return nil, "", false
	}
	query = line.selectField.Query
	line.selectField.ClearComboQuery()
	w.SetVisible(false)
	return line, query, true
}

// applyCreatedCategory rebuilds the wizard's combined picker options to include
// the freshly-persisted category, points the originating line at the new
// category, preserves every other category-mode line's selection by ID, and
// shifts every transfer-mode line's SelectedIndex by the new-category-count
// delta so the same account remains selected. The wizard is re-shown.
// Persistence already happened in persistCategory; the router passes the
// fresh category in. The persist is asynchronous, so a surface the user has
// closed in the meantime is left alone.
func (s *paycheckSurface) applyCreatedCategory(newCat *category.Category, cats []*category.Category, originating *PaycheckLine) {
	w := s.wizard
	if w == nil {
		return
	}

	oldCatCount := len(w.categoryOptions)
	oldCategoryIDs := w.categoryIDs

	options, ids := buildCategoryOptions(cats)
	w.categoryOptions = options
	w.categoryIDs = ids

	combined := buildPaycheckCombinedOptions(options, w.accountOptions)
	w.combinedOptions = combined

	newCatCount := len(options)
	delta := newCatCount - oldCatCount

	idToNewIdx := make(map[types.ID]int, len(ids))
	for i, id := range ids {
		idToNewIdx[id] = i
	}

	newCatIdx := 0
	if idx, ok := idToNewIdx[newCat.ID]; ok {
		newCatIdx = idx
	}

	for sec := PaycheckEarnings; sec <= PaycheckNetPayDestination; sec++ {
		for _, line := range w.sections[sec] {
			// Lines were built with selectField.Options pointing at the prior
			// combinedOptions slice; reassigning w.combinedOptions does not
			// propagate, so each line's Options must be updated explicitly.
			line.selectField.Options = combined
			line.categoryCount = newCatCount

			if line == originating {
				line.selectField.SelectedIndex = newCatIdx
			} else {
				oldIdx := line.selectField.SelectedIndex
				switch {
				case oldIdx >= oldCatCount:
					// Transfer-mode line. Shift by the category-count delta
					// so the same account stays selected.
					line.selectField.SelectedIndex = oldIdx + delta
				case oldIdx >= 0 && oldIdx < len(oldCategoryIDs):
					// Category-mode line. Preserve by ID — the new category
					// may have been inserted alphabetically into the middle,
					// shifting subsequent indices.
					if newIdx, ok := idToNewIdx[oldCategoryIDs[oldIdx]]; ok {
						line.selectField.SelectedIndex = newIdx
					} else {
						line.selectField.SelectedIndex = 0
					}
				}
			}
			// The options moved under the combo: re-sync its highlight so a
			// Tab does not commit a stale row.
			line.selectField.ComboHighlight = line.selectField.SelectedIndex
			line.selectField.Query = ""
		}
	}

	w.SetVisible(true)
}

// reshow makes the wizard visible again after a create-category divert the
// user cancelled. Nil-safe, because the divert can outlive the surface.
func (s *paycheckSurface) reshow() {
	if s.wizard != nil {
		s.wizard.SetVisible(true)
	}
}

// defaultTypeForPaycheckSection returns the create-category Type default for a
// paycheck-wizard section. Earnings and Net Pay Destination rows describe
// money flowing in (Income); Tax, Pre-Tax, and Post-Tax rows describe money
// flowing out (Expense).
func defaultTypeForPaycheckSection(s PaycheckSection) category.Type {
	switch s {
	case PaycheckEarnings, PaycheckNetPayDestination:
		return category.TypeIncome
	default:
		return category.TypeExpense
	}
}

// -----------------------------------------------------------------------------
// App glue. Everything below is a thin wrapper supplying the services and the
// divert into a sibling surface. No behaviour lives here: an action the
// surface owns must not have a second implementation on App.
// -----------------------------------------------------------------------------

// handlePaycheckWizardKey routes a key event through the wizard and
// translates the resulting action.
func (a *App) handlePaycheckWizardKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	return a.paycheckWizardAction(a.paycheck.handleKey(msg))
}

// paycheckWizardAction dispatches a DialogAction for the paycheck wizard, from
// either input path.
//
// AddNew is the one arm that stays on App: it writes createCat, which is
// another surface's state, and a surface must not reach into a sibling.
func (a *App) paycheckWizardAction(action dialog.DialogAction) (tea.Model, tea.Cmd) {
	switch action {
	case dialog.DialogActionSubmit:
		return a, a.saveOpenDialog(a.paycheck.submit(a.paycheckDeps()))
	case dialog.DialogActionCancel:
		a.paycheck.close()
	case dialog.DialogActionAddNew:
		return a.openCreateCategorySubDialogFromPaycheck()
	}
	return a, nil
}

// openCreateCategorySubDialogFromPaycheck hides the paycheck wizard and opens
// the inline create-category sub-dialog for the wizard line that activated the
// [+ Add new category…] sentinel. Restoration on cancel and post-create wiring
// happen through the createCatDialog handlers.
func (a *App) openCreateCategorySubDialogFromPaycheck() (tea.Model, tea.Cmd) {
	line, query, ok := a.paycheck.beginCreateCategory()
	if !ok {
		return a, nil
	}
	origin := originFrom(createCatSourcePaycheckWizard)
	origin.line = line
	parent, name := splitCategoryQuery(query)
	a.createCat.open(origin, name, parent, a.createCatParentsFor(origin.surface), defaultTypeForPaycheckSection(line.Section))
	return a, nil
}

// applyCreatedCategoryToPaycheck is the per-surface applier called by the
// createCategoryRequestMsg router when the originating surface was the
// paycheck wizard. The surface applies the category to its own lines; App
// clears the sub-dialog and the originating-line handle, which are its own
// state.
func (a *App) applyCreatedCategoryToPaycheck(newCat *category.Category, cats []*category.Category) {
	a.paycheck.applyCreatedCategory(newCat, cats, a.createCat.openedFrom().line)
	a.createCat.close()
}
