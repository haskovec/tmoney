package tui

import (
	"context"
	"errors"
	"fmt"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// undoResultMsg carries the result of an undo or redo operation. A success
// carries the tag of its file, as the success of a write does. A failure of
// the undo or redo comes as an errMsg (see undoResult); err here is only an
// empty stack.
type undoResultMsg struct {
	action      string // "Undo" or "Redo"
	description string
	err         error
	fileOf
}

// performUndo returns a tea.Cmd that undoes the last operation.
func (a *App) performUndo() tea.Cmd {
	if a.undoManager == nil {
		return nil
	}
	undoManager, file := a.undoManager, a.fileOfOpen()
	return asWrite(file, func(ctx context.Context) tea.Msg {
		desc, err := undoManager.Undo(ctx)
		return undoResult("Undo", desc, err, file)
	})
}

// undoable returns the run of a write that goes on the undo stack as
// description. It records the rows that write changes (see
// undo.RecordedCommand). Call it before asWrite, so that the write uses the
// file and the stack of the time when Update made it.
func (a *App) undoable(description string) func(ctx context.Context, write func(ctx context.Context) error) error {
	undoManager, database := a.undoManager, a.db
	return func(ctx context.Context, write func(ctx context.Context) error) error {
		if undoManager == nil {
			return errors.New("undo manager not available")
		}
		return undoManager.Execute(ctx, undo.NewRecordedCommand(database, description, write))
	}
}

// saveDescription names the save of a dialog that creates a row, or that edits
// the row editID.
func saveDescription(what string, editID types.ID) string {
	if editID.IsNil() {
		return "Create " + what
	}
	return "Edit " + what
}

// performRedo returns a tea.Cmd that redoes the last undone operation.
func (a *App) performRedo() tea.Cmd {
	if a.undoManager == nil {
		return nil
	}
	undoManager, file := a.undoManager, a.fileOfOpen()
	return asWrite(file, func(ctx context.Context) tea.Msg {
		desc, err := undoManager.Redo(ctx)
		return undoResult("Redo", desc, err, file)
	})
}

// undoResult makes the message of an undo or redo of file. A failure of the
// undo or redo itself is the failure of a write of file, an errMsg that
// carries file in wrote (see asWrite); an empty stack is a note, not tagged.
func undoResult(action, desc string, err error, file fileOf) tea.Msg {
	switch {
	case err == nil:
		return undoResultMsg{action: action, description: desc, fileOf: file}
	case errors.Is(err, undo.ErrNothingToUndo), errors.Is(err, undo.ErrNothingToRedo):
		return undoResultMsg{action: action, description: desc, err: err}
	}
	return errMsg{err: err, wrote: file}
}

// applyUndoResult reports the outcome of an undo or redo. An empty stack is a
// note, not an error; a real failure comes as an errMsg (undoResult), and a
// stray one here becomes a.err. A success reloads the active view, because
// the reverted command may have touched anything on it, and drops the chart
// history cache: the undo of a buy, for example, deletes the price that the
// buy stored.
func (a *App) applyUndoResult(msg undoResultMsg) tea.Cmd {
	switch {
	case errors.Is(msg.err, undo.ErrNothingToUndo):
		a.statusbar.AddNotification("Nothing to undo", widget.NotificationInfo)
	case errors.Is(msg.err, undo.ErrNothingToRedo):
		a.statusbar.AddNotification("Nothing to redo", widget.NotificationInfo)
	case msg.err != nil:
		a.err = msg.err
	default:
		a.statusbar.AddNotification(
			fmt.Sprintf("%s: %s", msg.action, msg.description),
			widget.NotificationInfo,
		)
		a.invalidatePriceHistoryCache()
		return a.reloadCurrentView()
	}
	return nil
}
