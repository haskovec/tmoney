package tui

import (
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/haskovec/tmoney/internal/tui/widget"
)

// restoreWait is the note of an input that a restore in flight refused.
const restoreWait = "Wait: the restore is still running. Nothing changed."

// refusedDuringRestore reports whether Update drops msg because a restore of
// the open file runs (App.restoring). A key, a click or a paste could start a
// write, a Save, a delete, an undo or redo, an import or a price update, and
// such a write belongs to the rows before the restore. So every input waits,
// with a note, until the file is open again on a new handle. The quit key
// still works (shutdown waits for the restore), and so does a key that
// dismisses an error. Mouse motion, wheel and release events are dropped
// with no note.
func (a *App) refusedDuringRestore(msg tea.Msg) bool {
	if a.restoring == nil {
		return false
	}
	switch m := msg.(type) {
	case tea.KeyPressMsg:
		if a.err != nil || key.Matches(m, a.keys.Quit) {
			return false
		}
	case tea.MouseClickMsg, tea.PasteMsg:
	case tea.MouseMsg:
		return true
	default:
		return false
	}
	// One note, also for many keys: a copy per key would push the notes of
	// the restore out of the status bar.
	a.statusbar.RemoveNotification(a.restoreWaitNotifID)
	a.restoreWaitNotifID = a.statusbar.AddNotificationWithID(restoreWait, widget.NotificationInfo)
	return true
}

// endRestore lets the input through again: the restore of the open file
// failed, or the file is open again, or the open after it failed.
func (a *App) endRestore() {
	a.restoring = nil
	if a.restoreWaitNotifID != 0 {
		a.statusbar.RemoveNotification(a.restoreWaitNotifID)
		a.restoreWaitNotifID = 0
	}
}
