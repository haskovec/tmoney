package tui

import (
	"errors"
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/types"
)

// A dialog stays open, with its input, until the reply of its save arrives.
// A save can fail for a reason that the dialog does not check first: the
// service refuses a value, or the record was deleted. A dialog that closed
// before its save ran lost all that the user typed then (MED-24).
//
// A submit function validates the form and gives the command of the save. It
// does not close its dialog. The command must use copies of what the dialog
// and the views hold, because the dialog stays on the screen while it runs.
// saveOpenDialog then makes the dialog in front wait for the command:
//
//   - While the save runs, the dialog takes no input but Esc: a second Enter
//     saves nothing twice, and the values on the screen are the ones that are
//     saved (see waitsForSave).
//   - The error of a save before goes away when the next save, or its
//     confirmation, starts.
//   - On success, the dialog closes, and Update handles the reply as before.
//   - On failure, the dialog shows the error and keeps its input and its
//     focus.
//   - Esc closes the dialog but does not stop the save. Its reply then goes
//     to Update alone: a success reloads the view, and a failure shows on
//     the error screen. It changes no dialog that is open by then.

// dialogSave is the save that an open dialog waits for. Its zero value is no
// save.
type dialogSave struct {
	// dialog is the name of the dialog (modalEntry.name).
	dialog string
	// seq is the number of the save, 0 when no dialog waits for one. The
	// reply of a save with another number is for a dialog that closed.
	seq loadSeq
}

// dialogSaveMsg is the reply of a save that a dialog waited for. The tag is
// not embedded: a load that was superseded is dropped, and the reply of a save
// must reach the user also when its dialog closed.
type dialogSaveMsg struct {
	save  loadOf
	reply tea.Msg
}

// saveErrorSurface is a surface that can show the error of its save.
type saveErrorSurface interface {
	showSaveError(err error)
	// clearErrors removes each error that the surface shows, of a save or of
	// the validation.
	clearErrors()
}

// Update finds the interface at run time: a surface that lacks a method would
// show the error of its save on the error screen, and say nothing. So each
// surface with its own showSaveError is listed here. The others embed
// modalSurface.
var (
	_ saveErrorSurface = (*modalSurface)(nil)
	_ saveErrorSurface = (*splitSurface)(nil)
	_ saveErrorSurface = (*paycheckSurface)(nil)
	_ saveErrorSurface = (*loanSurface)(nil)
	_ saveErrorSurface = (*SchedulePreviewDialog)(nil)
)

// clearOldErrors removes the errors of the dialog e. Its form passed the
// validation, so what it still shows is the error of a save before.
func clearOldErrors(e *modalEntry) {
	if e == nil {
		return
	}
	if s, ok := e.modal.(saveErrorSurface); ok {
		s.clearErrors()
	}
}

// saveOpenDialog returns the command that runs save for the dialog in front,
// which waits for its reply. A nil save is a form that did not pass its
// validation, and gives nil. Call it in Update, after a confirmation of the
// save closed.
func (a *App) saveOpenDialog(save tea.Cmd) tea.Cmd {
	if save == nil {
		return nil
	}
	e := a.frontmostModal()
	if e == nil {
		return save
	}
	clearOldErrors(e)
	a.saving.dialog = e.name
	of := a.saving.seq.tag()
	return func() tea.Msg { return dialogSaveMsg{save: of, reply: save()} }
}

// savingDialog returns the open dialog that waits for its save, or nil.
func (a *App) savingDialog() *modalEntry {
	if a.saving.seq == 0 {
		return nil
	}
	entries := a.modals()
	i := slices.IndexFunc(entries, func(e modalEntry) bool { return e.name == a.saving.dialog })
	if i < 0 || !entries[i].modal.IsVisible() {
		return nil
	}
	return &entries[i]
}

// waitsForSave reports whether the dialog e waits for the reply of its save,
// and so takes no input but Esc.
func (a *App) waitsForSave(e *modalEntry) bool {
	return e != nil && a.saving.seq != 0 && a.saving.dialog == e.name
}

// handleKeyWhileSaving handles a key for a dialog that waits for its save.
func (a *App) handleKeyWhileSaving(e *modalEntry, msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if key.Matches(msg, a.keys.Escape) {
		e.close(a)
	}
	return a, nil
}

// forgetClosedSave ends the wait for a save when its dialog is no longer open.
// Update calls it after each message, so that a dialog opened later does not
// wait for that save.
func (a *App) forgetClosedSave() {
	if a.saving.seq != 0 && a.savingDialog() == nil {
		a.saving = dialogSave{}
	}
}

// applyDialogSave handles the reply of a save that a dialog waited for.
func (a *App) applyDialogSave(msg dialogSaveMsg) (tea.Model, tea.Cmd) {
	if e := a.savingDialog(); e != nil && !msg.save.superseded() {
		a.saving = dialogSave{}
		if failure, ok := msg.reply.(errMsg); ok {
			if s, ok := e.modal.(saveErrorSurface); ok {
				s.showSaveError(failure.err)
				return a, nil
			}
		}
		e.close(a)
	}
	return a.update(msg.reply)
}

// showSaveError fits a form of one record. A surface whose form writes more
// than one declares its own: a field name of an error can then be of any of
// them.
func (m *modalSurface) showSaveError(err error) { showSaveError(m.dlg, err) }

func (m *modalSurface) clearErrors() {
	if m.dlg != nil {
		m.dlg.ClearErrors()
	}
}

// showSaveError shows the error of a save in d: on the fields that the error
// names, or as the error of the dialog when it names none, or one that d does
// not show.
func showSaveError(d *dialog.Dialog, err error) {
	if d == nil {
		return
	}
	d.ClearErrors()
	named := fieldErrors(err)
	fields := make([]*dialog.Field, len(named))
	for i, e := range named {
		if fields[i] = saveErrorField(d, e.Field); fields[i] == nil {
			named = nil
			break
		}
	}
	// The name that exists can be the name of another record of the save. A
	// service can change the case of a value (a ticker).
	if e, ok := errors.AsType[*dberrors.DuplicateError](err); ok && len(named) == 1 &&
		!strings.EqualFold(strings.TrimSpace(fields[0].Value), e.Value) {
		named = nil
	}
	if len(named) == 0 {
		d.SetErrorMsg(err.Error())
		return
	}
	for i, e := range named {
		fields[i].Error = e.Message
	}
	if d.Scrolls() {
		// The focus is on Save, so a named field can be out of sight.
		d.SetErrorMsg(err.Error())
	}
}

// fieldErrors returns the fields that the error of a save names, each with
// its message, or nothing when it names none.
func fieldErrors(err error) []types.ValidationError {
	if e, ok := errors.AsType[*types.ServiceValidationError](err); ok {
		return e.Errors
	}
	if e, ok := errors.AsType[*account.LockedWhileClosedError](err); ok {
		return []types.ValidationError{{Field: e.Field, Message: e.Error()}}
	}
	if e, ok := errors.AsType[*dberrors.DuplicateError](err); ok {
		return []types.ValidationError{{Field: e.Field, Message: e.Error()}}
	}
	return nil
}

// saveErrorField returns the field of d that a service calls name
// ("opening_date" is Opening Date), or nil when d does not show one.
func saveErrorField(d *dialog.Dialog, name string) *dialog.Field {
	label := strings.ReplaceAll(name, "_", " ")
	for _, f := range d.Fields() {
		if !f.Hidden && strings.EqualFold(f.Label, label) {
			return f
		}
	}
	return nil
}
