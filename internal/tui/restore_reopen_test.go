package tui

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/backup"
	"github.com/haskovec/tmoney/internal/config"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// TestRestoreWithAFailedReopen: Restore replaced the file, but the open of
// the restored file on a new handle failed (a share that dropped for a
// moment). The file is restored all the same, so the session must drop what
// it derived from the old file: the undo history above all, whose commands
// would write the old rows into the restored data. The input works again, and
// File > Open of the file opens it.
func TestRestoreWithAFailedReopen(t *testing.T) {
	database, path := dbtest.NewFile(t, "fictional-restore.tdb")
	t.Cleanup(func() { _ = database.Close() })
	a := NewApp(database, &config.Config{})
	closeAll(t, a)

	acct := account.NewAccount("Alpha Fictional", account.TypeChecking, "USD", types.ZeroMoney, types.MustParseDate("2020-01-01"))
	if err := a.services.Account.Create(t.Context(), acct); err != nil {
		t.Fatal(err)
	}
	var saved string
	if err := database.WithFileClosed(func(p string) error {
		var err error
		saved, err = backup.CreateManualBackup(p)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	edit, err := a.services.Account.GetByID(t.Context(), acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	edit.Name = "Beta Fictional"
	if err := a.undoManager.Execute(t.Context(), undo.NewEditAccountCommand(a.services.Account, edit)); err != nil {
		t.Fatal(err)
	}

	a.sidebar.SetAccounts([]*account.Account{acct})

	// The restore succeeds; then the file cannot be opened for a moment.
	t.Cleanup(func() { _ = os.Chmod(path, 0o644) })
	msg := restoreFile(database, saved, func(dbPath, backupPath string) (string, error) {
		safety, err := backup.Restore(dbPath, backupPath)
		if err == nil {
			err = os.Chmod(dbPath, 0)
		}
		return safety, err
	})
	if _, ok := msg.(restoreConfirmedMsg); !ok {
		t.Fatalf("restoreFile() = %#v, want restoreConfirmedMsg: the file was restored", msg)
	}
	a.restoring = database // as a Yes on the restore of the open file does
	_, reopen := a.Update(msg)
	if reopen == nil {
		t.Fatal("the restore of the open file did not open it again")
	}
	runCmds(t, a, reopen, 2, true)
	if a.db != database {
		t.Skip("the open of a file with mode 000 succeeded (running as root?)")
	}

	if n := a.undoManager.UndoLen(); n != 0 {
		t.Errorf("the undo history of the old file has %d commands after the restore, want 0", n)
	}
	if n := a.sidebar.ItemCount(); n != 0 {
		t.Errorf("the sidebar still shows %d items of the old file", n)
	}
	if a.err == nil || !strings.Contains(a.err.Error(), "restored from backup") {
		t.Errorf("a.err = %v, want a message that the restore was made but the reopen failed", a.err)
	}
	if a.restoring != nil {
		t.Error("the input still waits for a restore that is over")
	}

	// The share is back: File > Open of the file opens it on a new handle.
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	a.err = nil
	switchTo(t, a, path)
	if a.db == database {
		t.Fatal("File > Open of the restored file kept the closed handle")
	}
	if got, err := a.services.Account.GetByID(t.Context(), acct.ID); err != nil || got.Name != "Alpha Fictional" {
		t.Errorf("after File > Open, the account is %+v (%v), want the restored name %q", got, err, "Alpha Fictional")
	}
}

// TestRestoreOfAnotherFileKeepsTheSession: the restore of file A reports after
// File > Open switched to file B. Nothing in the session derives from A, so the
// undo history and the views of B stay.
func TestRestoreOfAnotherFileKeepsTheSession(t *testing.T) {
	restored := dbtest.New(t)
	a := NewApp(dbtest.New(t), &config.Config{})
	acct := account.NewAccount("Gamma Fictional", account.TypeChecking, "USD", types.ZeroMoney, types.MustParseDate("2020-01-01"))
	if err := a.undoManager.Execute(t.Context(), undo.NewCreateAccountCommand(a.services.Account, acct)); err != nil {
		t.Fatal(err)
	}

	a.Update(restoreConfirmedMsg{db: restored, safetyBackupPath: "fictional.tdb.backup.2026-01-01T09-00-00"})
	if n := a.undoManager.UndoLen(); n != 1 {
		t.Errorf("the restore of another file changed the undo history of the open one: %d commands, want 1", n)
	}
}

// TestRestoreFailureNamesTheSafetyBackup: Restore can stop after it made the
// safety backup (the database changed during the restore). The message must
// name that backup: it is in the list now, and it is the state before.
func TestRestoreFailureNamesTheSafetyBackup(t *testing.T) {
	database, _ := dbtest.NewFile(t, "fictional-refused.tdb")
	t.Cleanup(func() { _ = database.Close() })
	const safety = "fictional-refused.tdb.backup.2026-01-01T09-00-00"
	msg := restoreFile(database, "fictional-source", func(dbPath, backupPath string) (string, error) {
		return filepath.Join(filepath.Dir(dbPath), safety), errors.New("fictional refusal")
	})
	failed, ok := msg.(restoreFailedMsg)
	if !ok {
		t.Fatalf("restoreFile() = %#v, want restoreFailedMsg", msg)
	}
	if !strings.Contains(failed.err.Error(), safety) {
		t.Errorf("error = %q, want it to name the safety backup %s", failed.err, safety)
	}
}
