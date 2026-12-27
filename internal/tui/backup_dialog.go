package tui

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/backup"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/tui/widget"
)

// backupCreatedMsg is sent when a manual backup has been created.
type backupCreatedMsg struct {
	path string
}

// restoreConfirmedMsg is sent when a restore replaced a file. The handle of
// the file is closed for good (see db.DB.ReplaceFile): the work that started
// on it belongs to the rows before, and it cannot reach the restored rows. A
// new handle opens the file again (see afterRestore).
type restoreConfirmedMsg struct {
	// db is the handle whose file was restored. File > Open can switch to
	// another file while the restore runs.
	db               *db.DB
	safetyBackupPath string
}

// restoreFailedMsg is sent when a restore did not replace its file. The
// handle reopened on the file as it was, and err says why. Update shows err
// as the failure of a write of that file (writeFailure), and ends the wait
// of the input (App.restoring).
type restoreFailedMsg struct {
	db  *db.DB
	err error
}

// buildRestoreBackupDialog creates a dialog for selecting a backup to restore from.
func buildRestoreBackupDialog(dbPath string) (*dialog.Dialog, []backup.BackupInfo, error) {
	backups, err := backup.ListBackups(dbPath)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to list backups: %w", err)
	}

	d := dialog.NewDialog("Restore from Backup")

	if len(backups) == 0 {
		d.AddSelectField("Backup", []string{"(no backups available)"}, 0)
	} else {
		options := make([]string, len(backups))
		for i, b := range backups {
			options[i] = fmt.Sprintf("%s  %s  %s",
				b.Timestamp.Format("2006-01-02 15:04:05"),
				backup.FormatSize(b.Size),
				b.Type,
			)
		}
		d.AddSelectField("Backup", options, 0)
	}

	d.SetVisible(true)
	return d, backups, nil
}

// didNotStart is the error of a backup or restore, or of the backup before a
// ledger move, when WithFileClosed returned db.ErrClosedForGood: the handle
// was closed for good before the work started, and it does not open its file
// again. In the TUI, a handle is closed for good after a File > New or Open of
// another file (letGoOfFile), at File > Open of its file, or at File > New at
// its path when no file is there (takeFile, also when that open or create then
// fails). After an open or a create, a file can be open again at that path on
// a new handle, so the text does not say that the file is closed now.
// Quit also closes every handle for good, but no Update shows a message then.
func didNotStart(work, file, outcome string) error {
	return fileNamedError{fmt.Errorf("the %s did not start: %s was closed or opened again after you asked for it. %s",
		work, filepath.Base(file), outcome)}
}

// createManualBackup is backup.CreateManualBackup. Tests replace it to hold a
// backup inside its file operation; the package has no parallel tests.
var createManualBackup = backup.CreateManualBackup

// createManualBackupCmd returns a command that creates a manual backup. The
// copy runs with the database closed and the same handle reopened after (see
// db.DB.WithFileClosed), so services, undo and the current view stay valid.
func (a *App) createManualBackupCmd() tea.Cmd {
	database := a.db
	return asWrite(a.fileOfOpen(), func(_ context.Context) tea.Msg {
		var backupPath string
		err := database.WithFileClosed(func(path string) error {
			var err error
			backupPath, err = createManualBackup(path)
			return err
		})
		if errors.Is(err, db.ErrClosedForGood) {
			return errMsg{err: didNotStart("backup", database.Path(), "Nothing changed.")}
		}
		if err != nil {
			return errMsg{err: fmt.Errorf("failed to create backup: %w", err)}
		}
		return backupCreatedMsg{path: backupPath}
	})
}

// createAutoBackupOnQuit creates an auto-backup as the TUI exits. It closes the
// database first, waits for a heal in flight, and copies the file while it
// holds the gate of the file (see db.DB.CloseAndSettleWith): another tmoney,
// such as the one that a terminal resume starts, does not open the file before
// the copy ends. The caller's later Close is a no-op. When a reader still holds
// the old instance, the backup is skipped: the heal could open the file under
// the copy. Errors are ignored: the TUI is tearing down and has no surface to
// report them on.
func createAutoBackupOnQuit(database *db.DB) {
	_, _ = database.CloseAndSettleWith(db.SettleTimeout, func(path string) error {
		_, err := createAutoBackup(path)
		return err
	})
}

// createAutoBackup is backup.CreateAutoBackup. Tests replace it to look at the
// file from another process during the quit backup.
var createAutoBackup = backup.CreateAutoBackup

// backupDialogState holds the state for the restore backup dialog.
type backupDialogState struct {
	dialog  *dialog.Dialog
	backups []backup.BackupInfo
	// db is the handle of the file whose backups the list shows, and a
	// restore picked from the list replaces that file. switchDatabase closes
	// the list at a file switch; this is a second guard.
	db *db.DB
}

// handleBackupDialogKey handles key input for the backup restore dialog.
func (a *App) handleBackupDialogKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if a.backupDialog == nil {
		return a, nil
	}
	return a.backupDialogAction(a.backupDialog.dialog.HandleKey(msg))
}

// backupDialogAction dispatches a DialogAction for the backup dialog, from either input path.
func (a *App) backupDialogAction(action dialog.DialogAction) (tea.Model, tea.Cmd) {
	switch action {
	case dialog.DialogActionSubmit:
		return a.submitBackupDialog()
	case dialog.DialogActionCancel:
		a.backupDialog = nil
		return a, nil
	}

	return a, nil
}

// submitBackupDialog handles the restore backup dialog submission.
func (a *App) submitBackupDialog() (tea.Model, tea.Cmd) {
	if a.backupDialog == nil {
		return a, nil
	}

	fields := a.backupDialog.dialog.Fields()
	if len(fields) < 1 {
		return a, nil
	}

	selected := fields[0].SelectedOption()
	if selected == "" || selected == "(no backups available)" {
		a.backupDialog = nil
		return a, nil
	}

	// Find the selected backup index
	selectedIndex := fields[0].SelectedIndex
	if selectedIndex < 0 || selectedIndex >= len(a.backupDialog.backups) {
		a.backupDialog = nil
		return a, nil
	}

	selectedBackup := a.backupDialog.backups[selectedIndex]

	// Show confirmation dialog
	msg := fmt.Sprintf("Restore from backup dated %s?\nCurrent data will be overwritten.\nA backup of the current state will be created first.",
		selectedBackup.Timestamp.Format("2006-01-02 15:04:05"))
	backupPath := selectedBackup.Path
	database := a.backupDialog.db
	a.confirmSave("Confirm Restore", msg, func() tea.Msg {
		return restoreFile(database, backupPath, backup.Restore)
	})
	a.confirm.restores = database

	return a, nil
}

// restoreFile runs restore (backup.Restore) on the file of database, with the
// file closed (see db.DB.ReplaceFile), and reports the outcome to Update.
//
// A restore that replaced the file leaves its handle closed for good, so no
// write that waited for the restore, or that was in flight when it started,
// writes the rows before into the restored ones: the message is
// restoreConfirmedMsg, and the App opens the file again on a new handle (see
// afterRestore). A failed restore leaves the old data, the handle reopens and
// shows it, and the message is restoreFailedMsg.
func restoreFile(database *db.DB, backupPath string, restore func(dbPath, backupPath string) (string, error)) tea.Msg {
	var safetyPath string
	err := database.ReplaceFile(func(path string) error {
		var err error
		safetyPath, err = restore(path, backupPath)
		return err
	})
	switch {
	case errors.Is(err, db.ErrClosedForGood):
		err = didNotStart("restore", database.Path(), "Nothing changed.")
	case err != nil && safetyPath != "": // Restore stopped after its safety backup
		err = fmt.Errorf("failed to restore (a backup of the current state is %s): %w", backupFilename(safetyPath), err)
	case err != nil:
		err = fmt.Errorf("failed to restore: %w", err)
	default:
		return restoreConfirmedMsg{db: database, safetyBackupPath: safetyPath}
	}
	return restoreFailedMsg{db: database, err: err}
}

// afterRestore follows a restore that replaced a file, and reports where the
// safety copy of the rows before went. When it is the open file, the App drops
// what it derived from the rows before — the dialogs, the selection and the
// view data (resetForNewDatabase), and the undo history, whose commands
// describe rows that are gone — and opens the file again on a new handle (see
// reopenRestored). Until that open lands, the input waits (see restoring).
func (a *App) afterRestore(msg restoreConfirmedMsg) (tea.Model, tea.Cmd) {
	if msg.db != a.db {
		// The restored file is not the open one any more: nothing here
		// derives from it.
		a.statusbar.AddNotification(
			fmt.Sprintf("Restored %s from backup (safety backup: %s)",
				backupFilename(msg.db.Path()), backupFilename(msg.safetyBackupPath)),
			widget.NotificationInfo,
		)
		return a, nil
	}
	a.undoManager.Clear()
	// The notes of the rows before go, the due count too; the reload after
	// the open counts the restored rows.
	a.statusbar.ClearNotifications()
	a.resetForNewDatabase(restoreClosedADialog)
	// The view on screen is empty now (a full-screen Reconciliation, say):
	// show the Dashboard while the file opens again, and if that open fails.
	a.switchView(ViewDashboard)
	a.updateStatusBar()
	a.statusbar.AddNotification(
		fmt.Sprintf("Restored from backup (safety backup: %s)", backupFilename(msg.safetyBackupPath)),
		widget.NotificationInfo,
	)
	return a, a.reopenRestored(msg.safetyBackupPath)
}

// reopenRestored opens the restored file on a new handle, as File > Open
// does. Its fileDialogSavedMsg switches the App to that handle
// (switchDatabase), with new services and a new undo history. The file gets no
// auto-backup then: it is a copy of a backup (see leaveFile). A failed open leaves the App on
// the closed handle, and the error says to open the file with File > Open.
func (a *App) reopenRestored(safetyBackupPath string) tea.Cmd {
	path := a.db.Path()
	failed := func(err error) error {
		return fmt.Errorf("restored from backup (safety backup: %s), but the database did not open again: %w. Open it with File > Open",
			backupFilename(safetyBackupPath), err)
	}
	if !a.startFileOperation(path) {
		a.endRestore()
		a.err = failed(errors.New("another open of the file is still running"))
		return nil
	}
	left := append(a.leftFiles(), &leftFile{db: a.db})
	return func() tea.Msg {
		giveBack, ok := takeFile(path, left)
		if !ok {
			return fileOpFailedMsg{path: path, err: failed(busyError(path)), reopen: true}
		}
		database, err := db.Open(uncancelled(), path)
		if err != nil {
			giveBack()
			return fileOpFailedMsg{path: path, err: failed(err), reopen: true}
		}
		return fileDialogSavedMsg{db: database, path: path}
	}
}

// backupFilename extracts just the filename from a backup path for display.
func backupFilename(path string) string {
	return filepath.Base(path)
}
