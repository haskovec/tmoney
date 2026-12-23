package tui

import (
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/tui/dialog"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// showConfirmDialog displays a confirmation dialog with the given title and message.
// The action function is called when the user confirms.
func (a *App) showConfirmDialog(title, message string, action func() tea.Msg) {
	d := dialog.NewDialog(title)
	d.SetWidth(50)
	d.SetButtons([]dialog.DialogButton{
		{Label: "No"},
		{Label: "Yes", Primary: true},
	})
	// Render the prompt in the neutral message body (newline-separated),
	// pre-wrapped to the content width, NOT the error area. The error area is
	// counted as a single line by the layout/hit-test, so a multi-line prompt
	// there misplaces the button row and breaks mouse clicks; the message body
	// is line-counted correctly.
	contentWidth := max(50-dialog.DialogHorizontalOverhead, 10)
	d.SetMessage(lipgloss.NewStyle().Width(contentWidth).Render(message))
	d.SetFocusIndex(len(d.Fields())) // Focus on first button (No)
	d.SetVisible(true)
	a.confirm = confirmSurface{action: action}
	a.confirm.dlg = d
}

// confirmSave asks the user to confirm save, the save of the dialog in front.
// That dialog stays open under the confirmation: a No returns to it, and
// after a Yes it waits for the save (see dialog_save.go).
func (a *App) confirmSave(title, message string, save tea.Cmd) {
	clearOldErrors(a.frontmostModal())
	a.showConfirmDialog(title, message, save)
	a.confirm.saves = true
}

// handleConfirmDialogKey handles key input for the confirmation dialog.
func (a *App) handleConfirmDialogKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	return a.confirmDialogAction(a.confirm.dlg.HandleKey(msg))
}

// confirmDialogAction dispatches a DialogAction for the confirm dialog, from either input path.
func (a *App) confirmDialogAction(action dialog.DialogAction) (tea.Model, tea.Cmd) {
	switch action {
	case dialog.DialogActionSubmit:
		a.confirm.dlg.SetVisible(false)
		if r := a.confirm.restores; r != nil && r == a.db {
			a.restoring = r // the input waits for the restore of the open file
		}
		fn, saves := a.confirm.action, a.confirm.saves
		a.confirm = confirmSurface{}
		if saves {
			return a, a.saveOpenDialog(fn)
		}
		return a, func() tea.Msg {
			return fn()
		}
	case dialog.DialogActionCancel:
		a.confirm.dlg.SetVisible(false)
		a.confirm = confirmSurface{}
		return a, nil
	}

	return a, nil
}

// confirmSurface is the confirmation dialog together with the action it runs on
// Yes. Its zero value is closed; the dialog action clears it after either answer.
type confirmSurface struct {
	modalSurface
	action func() tea.Msg
	// saves is true when action is the save of the dialog under this one.
	saves bool
	// restores is the handle whose file the action restores, or nil when the
	// action is no restore. A Yes on a restore of the open file sets
	// App.restoring.
	restores *db.DB
}

func (s *confirmSurface) IsVisible() bool { return s != nil && s.dlg.IsVisible() }
