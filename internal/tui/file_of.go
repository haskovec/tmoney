package tui

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/db"
)

// fileOf tags the message of a load with the handle of the file that the load
// read. A load runs in its own goroutine, so a File > Open can switch the file
// before its message comes back. Update then drops the message (see
// fromAnotherFile): the view of the new file would show the data, or the
// error, of the old one. A message that is not tagged applies as it is.
//
// A load embeds fileOf in its message, and in the errMsg of its failure. A
// write embeds it in the message of its success, whose Update arm reloads or
// changes the view of the open file; the failure of a write is not tagged, so
// that it shows also after a switch, and asWrite gives it the file of the
// write in its own field, so that it names that file then. The tag is set
// from a.db when the command is made, never when it runs.
//
// A dropped success shows no confirmation. That is on purpose: the write is
// done, in its own file, and only the view of that file shows it.
type fileOf struct {
	db *db.DB
	// loads makes the context of a load (asLoad).
	loads *loadScope
}

// loadedFrom returns the handle that the load read, or nil when the message
// is not tagged.
func (f fileOf) loadedFrom() *db.DB { return f.db }

// fromFile is a message that can carry the handle of its file.
type fromFile interface{ loadedFrom() *db.DB }

// fileOfOpen returns the tag of the file that is open now.
func (a *App) fileOfOpen() fileOf { return fileOf{db: a.db, loads: &a.loads} }

// fromAnotherFile reports whether msg is the result of a load on a file that
// is no longer the open one.
func (a *App) fromAnotherFile(msg tea.Msg) bool {
	m, ok := msg.(fromFile)
	return ok && m.loadedFrom() != nil && m.loadedFrom() != a.db
}

// asWrite marks cmd as a write of file. The success of a write is tagged with
// its file and dropped after a File > Open, but its failure must reach the
// user wherever they are: the change did not happen. So asWrite gives each
// errMsg of cmd that carries no file (also each one in a tea.BatchMsg) the
// file of the write in errMsg.wrote, and Update shows it, with the name of
// that file when it is no longer open (writeFailure). It changes no other
// message. Make the call in Update, when the command is made, as for the tag
// of a load.
//
// Nothing cancels the context that cmd gets: a write that started runs to its
// end (see uncancelled).
//
// While cmd runs, runningWrites counts it, so that a File > New or Open of
// another file closes the file of the write only after it ends (letGoOfFile).
//
// TestGuard_EveryWriteFailureKnowsItsFile requires each errMsg with no file
// to come from a command that asWrite wraps.
func asWrite(file fileOf, cmd func(ctx context.Context) tea.Msg) func() tea.Msg {
	return func() tea.Msg {
		defer runningWrites.begin(file.db)()
		return wroteTo(file, cmd(uncancelled()))
	}
}

// wroteTo gives msg, the result of a write of file, that file, as asWrite
// says.
func wroteTo(file fileOf, msg tea.Msg) tea.Msg {
	switch m := msg.(type) {
	case errMsg:
		if m.loadedFrom() == nil && m.wrote.loadedFrom() == nil {
			m.wrote = file
		}
		return m
	case tea.BatchMsg:
		out := make(tea.BatchMsg, len(m))
		for i, cmd := range m {
			if cmd != nil {
				out[i] = asWrite(file, func(context.Context) tea.Msg { return cmd() })
			}
		}
		return out
	}
	return msg
}

// writeFailure returns the error that msg shows. The failure of a write of a
// file that is no longer open names that file: the user is in another file
// now, and the change did not happen in the file that it was for. It shows
// the error as it is when that file is open again (on a new handle, after a
// File > Open of it), and when the error names its file already
// (fileNamedError).
//
// A restore closes the handle of the file that it replaced for good
// (db.DB.ReplaceFile), and the App opens the same file again on a new handle.
// So the failure of a write on the replaced handle names the file and says
// that a restore replaced it, also when that file is open again or the new
// handle is not open yet. That case comes before the one of a file open
// again: the error as it is would not say why the change failed.
func (a *App) writeFailure(msg errMsg) error {
	w := msg.wrote.loadedFrom()
	if _, named := errors.AsType[fileNamedError](msg.err); w == nil || named {
		return msg.err
	}
	base := filepath.Base(w.Path())
	switch {
	case w.Replaced() && errors.Is(msg.err, db.ErrFileReplaced):
		return fmt.Errorf("the change to %s failed: %w", base, msg.err)
	case w.Replaced():
		return fmt.Errorf("the change to %s failed (a restore replaced that file): %w", base, msg.err)
	case w == a.db || (a.db != nil && sameFile(w.Path(), a.db.Path())):
		return msg.err
	}
	return fmt.Errorf("in %s, which is no longer open: %w", base, msg.err)
}

// fileNamedError is an error whose text names the file that it is about
// already (see didNotStart), so writeFailure does not name it again.
type fileNamedError struct{ error }

func (e fileNamedError) Unwrap() error { return e.error }
