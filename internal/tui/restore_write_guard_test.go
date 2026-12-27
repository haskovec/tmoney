package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/config"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// A restore replaces the rows of the open file while the App keeps running. A
// write that the user starts while it runs, or one that was in flight when it
// started, belongs to the rows before the restore: its IDs and values must
// not reach the restored rows. These tests check that no such write does.

// ctrlY is the Redo key.
var ctrlY = tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl}

// restoreGuardApp opens a file, makes a manual backup of it, and then creates
// the account Gamma through the undo history and undoes it, so that a Redo
// writes Gamma. The backup does not have Gamma.
func restoreGuardApp(t *testing.T) (*App, *account.Account) {
	t.Helper()
	database, _ := dbtest.NewFile(t, "fictional-guard.tdb")
	a := NewApp(database, &config.Config{})
	closeAll(t, a)
	a.Update(tea.WindowSizeMsg{Width: 120, Height: 40})

	if msg, ok := a.createManualBackupCmd()().(backupCreatedMsg); !ok {
		t.Fatalf("manual backup = %#v, want backupCreatedMsg", msg)
	}
	gamma := account.NewAccount("Gamma Fictional", account.TypeChecking, "USD", types.ZeroMoney,
		types.MustParseDate("2020-01-01"))
	if err := a.undoManager.Execute(t.Context(), undo.NewCreateAccountCommand(a.services.Account, gamma)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.undoManager.Undo(t.Context()); err != nil {
		t.Fatal(err)
	}
	return a, gamma
}

// confirmRestore picks the newest backup in File > Restore and answers Yes,
// through the dispatchers that the keys and the mouse both use. It returns the command that runs the restore.
func confirmRestore(t *testing.T, a *App) tea.Cmd {
	t.Helper()
	a.handleMenuAction(widget.MenuActionRestoreBackup, "")
	if a.backupDialog == nil {
		t.Fatal("setup: File > Restore opened no backup list")
	}
	a.backupDialogAction(dialog.DialogActionSubmit)
	if !a.confirm.IsVisible() {
		t.Fatal("setup: the pick of a backup asked no confirmation")
	}
	_, cmd := a.confirmDialogAction(dialog.DialogActionSubmit) // Yes
	if cmd == nil {
		t.Fatal("setup: Yes on the restore confirmation started no restore")
	}
	return cmd
}

// landed returns a command that gives msg, so that runCmds feeds it to the App.
func landed(msg tea.Msg) tea.Cmd { return func() tea.Msg { return msg } }

// wantNoGamma fails when the open file has the account Gamma, which only the
// rows before the restore had.
func wantNoGamma(t *testing.T, a *App, gamma *account.Account) {
	t.Helper()
	if got, err := a.services.Account.GetByID(t.Context(), gamma.ID); err == nil && got != nil {
		t.Errorf("the restored rows have account %q, which a write of the rows before the restore put there", got.Name)
	}
}

// TestARedoWhileARestoreRunsDoesNotWriteIntoTheRestoredRows: the restore has
// replaced the file, and the user presses Ctrl+Y before its message lands.
// The Redo of the rows before must not write into the restored rows.
func TestARedoWhileARestoreRunsDoesNotWriteIntoTheRestoredRows(t *testing.T) {
	a, gamma := restoreGuardApp(t)
	restored := confirmRestore(t, a)()

	_, redo := a.Update(ctrlY)
	if redo != nil {
		t.Error("Ctrl+Y while the restore runs started a Redo")
	}
	if !noteSays(a, restoreWait) {
		t.Errorf("notifications = %v, want one that says to wait for the restore", a.statusbar.Notifications())
	}
	runCmds(t, a, redo, 2, true)
	runCmds(t, a, landed(restored), 4, true)

	wantNoGamma(t, a, gamma)
}

// TestARedoInFlightAtARestoreDoesNotWriteIntoTheRestoredRows: the user
// presses Ctrl+Y and confirms a restore before the Redo runs. The Redo runs
// after the restore replaced the file; it must not write into the restored
// rows.
func TestARedoInFlightAtARestoreDoesNotWriteIntoTheRestoredRows(t *testing.T) {
	a, gamma := restoreGuardApp(t)
	_, redo := a.Update(ctrlY)
	if redo == nil {
		t.Fatal("setup: Ctrl+Y started no Redo")
	}
	restored := confirmRestore(t, a)()

	runCmds(t, a, redo, 2, true)
	runCmds(t, a, landed(restored), 4, true)

	wantNoGamma(t, a, gamma)
	wantReplacedText(t, a)
}

// wantReplacedText fails unless a.err says that a restore replaced the file
// of the change. The same file is open again, on a new handle, so "that file
// is no longer open" would be wrong.
func wantReplacedText(t *testing.T, a *App) {
	t.Helper()
	switch {
	case a.err == nil:
		t.Error("the change that the restore stopped did not say that it failed")
	case strings.Contains(a.err.Error(), "no longer open"):
		t.Errorf("a.err = %q; the restored file is open again, so it must not say that the file is no longer open", a.err)
	case !strings.Contains(a.err.Error(), "the change to fictional-guard.tdb failed") ||
		!strings.Contains(a.err.Error(), "a restore replaced"):
		t.Errorf("a.err = %q, want one that names the file and says that a restore replaced it", a.err)
	}
}

// TestAWriteThatARestoreStoppedSaysSo: a write in flight at a restore of the
// open file runs after the restore and fails with db.ErrFileReplaced. Its
// failure reaches the user after the restored file is open again, and says
// that a restore replaced the file. Each write command of the TUI is made as
// this one is: asWrite on a.fileOfOpen(), around a write in db.WithTx.
func TestAWriteThatARestoreStoppedSaysSo(t *testing.T) {
	a, _ := restoreGuardApp(t)
	database := a.db
	write := asWrite(a.fileOfOpen(), func(_ context.Context) tea.Msg {
		err := database.WithTx(t.Context(), func(tx db.Queryer) error {
			_, err := tx.ExecContext(t.Context(), `INSERT INTO _metadata (key, value) VALUES ('fictional_late', 'present')`)
			return err
		})
		if err != nil {
			return errMsg{err: err}
		}
		return nil
	})
	restored := confirmRestore(t, a)()

	failed := write()
	if m, ok := failed.(errMsg); !ok || !errors.Is(m.err, db.ErrFileReplaced) {
		t.Fatalf("the write after the restore = %#v, want an errMsg with db.ErrFileReplaced", failed)
	}
	runCmds(t, a, landed(restored), 4, true)
	if a.db == database {
		t.Fatal("setup: the restored file did not open again on a new handle")
	}
	a.Update(failed)

	wantReplacedText(t, a)
	if !errors.Is(a.err, db.ErrFileReplaced) {
		t.Errorf("a.err = %v, want it to wrap db.ErrFileReplaced", a.err)
	}
	if _, err := a.db.GetMetadata(t.Context(), "fictional_late"); err == nil {
		t.Error("the write that the restore stopped is in the restored file")
	}
}

// TestInputWaitsWhileARestoreRuns: from the Yes of a restore of the open file
// until the file is open again, no key, click or paste starts anything; each
// says to wait. The quit key still works. When the restored file is open on
// its new handle, the input works again, and the handle of the rows before is
// closed for good.
func TestInputWaitsWhileARestoreRuns(t *testing.T) {
	a, _ := restoreGuardApp(t)
	old := a.db
	restore := confirmRestore(t, a)
	if a.restoring != old {
		t.Fatal("the Yes of the restore of the open file did not make the input wait")
	}

	for name, in := range map[string]tea.Msg{
		"Ctrl+Z": tea.KeyPressMsg{Code: 'z', Mod: tea.ModCtrl},
		"Ctrl+Y": ctrlY,
		"n":      tea.KeyPressMsg{Code: 'n', Text: "n"},
		"Enter":  tea.KeyPressMsg{Code: tea.KeyEnter},
		"F10":    tea.KeyPressMsg{Code: tea.KeyF10},
		"click":  tea.MouseClickMsg{X: 5, Y: 5, Button: tea.MouseLeft},
		"paste":  tea.PasteMsg{Content: "fictional"},
	} {
		if _, cmd := a.Update(in); cmd != nil {
			t.Errorf("%s while the restore runs started a command", name)
		}
		// The list of backups stays open until the restore has a result.
		if got := frontName(a); got != "backup" {
			t.Errorf("%s while the restore runs left %q in front, want backup", name, got)
		}
		if a.menubar.IsActive() {
			t.Errorf("%s while the restore runs opened the menu", name)
		}
	}
	if !noteSays(a, restoreWait) {
		t.Errorf("notifications = %v, want one that says to wait for the restore", a.statusbar.Notifications())
	}
	if a.refusedDuringRestore(tea.KeyPressMsg{Code: 'q', Mod: tea.ModCtrl}) {
		t.Error("the quit key waits for the restore; it must still work")
	}

	runCmds(t, a, restore, 4, true)

	if a.restoring != nil {
		t.Error("the input still waits after the restored file opened again")
	}
	if a.db == old || !old.ClosedForGood() {
		t.Errorf("after the restore the App is on handle %p (old %p, closed for good %v); want a new handle and the old one closed for good",
			a.db, old, old.ClosedForGood())
	}
	if _, cmd := a.Update(ctrlY); cmd == nil {
		t.Error("Ctrl+Y after the restore started nothing; the input still waits")
	}
}

// TestAFailedRestoreLetsTheInputThrough: a restore that did not replace the
// file ends the wait, and the App stays on its handle.
func TestAFailedRestoreLetsTheInputThrough(t *testing.T) {
	a, _ := restoreGuardApp(t)
	old := a.db
	confirmRestore(t, a)
	a.Update(restoreFile(old, "fictional-missing.backup", func(string, string) (string, error) {
		return "", errFictionalRefusal
	}))
	if a.restoring != nil {
		t.Error("the input still waits after the restore failed")
	}
	if a.err == nil {
		t.Error("the failed restore said nothing")
	}
	if a.db != old || old.ClosedForGood() {
		t.Error("a restore that failed left the App without its handle")
	}
}

// errFictionalRefusal is the error of a restore that a test refuses.
var errFictionalRefusal = errors.New("fictional refusal")

// TestARestoreDropsTheLoadsInFlightOfItsViews: loads of views that the
// restore does not reload (Reconciliation, Corporate Actions, Amortization,
// the Prices list), and of the sidebar, read the rows before the restore, and their results come
// back after it. They must change nothing: not while the restored file is
// opening again (the App is still on the old handle, so the file check lets
// them through, and only the emptied view drops them), and not after it is
// open on its new handle. The restore runs through the real path: the Yes of
// File > Restore, the restore, its message, and the open after it.
func TestARestoreDropsTheLoadsInFlightOfItsViews(t *testing.T) {
	a, _ := restoreGuardApp(t)
	acct := account.NewAccount("Fictional Loads Checking", account.TypeChecking, "USD", types.ZeroMoney,
		types.MustParseDate("2020-01-01"))
	if err := a.services.Account.Create(t.Context(), acct); err != nil {
		t.Fatal(err)
	}
	session, err := a.services.Reconciliation.StartReconciliation(t.Context(), acct.ID, types.Today(), types.ZeroMoney)
	if err != nil {
		t.Fatal(err)
	}

	views := []struct {
		name  string
		load  tea.Cmd
		shown func() bool
	}{
		{"sidebar", a.loadSidebarData(), func() bool { return a.sidebar.SetCursorToAccount(acct.ID) }},
		{"Reconciliation", a.loadReconciliationData(session, acct), func() bool { return a.reconciliation.data != nil }},
		{"Corporate Actions", a.corporateActions.load(a.corporateActionDeps()), func() bool { return a.corporateActions.data != nil }},
		{"Amortization", a.amortization.load(a.amortizationDeps(), acct.ID), func() bool { return a.amortization.data != nil }},
		{"Prices", a.prices.load(a.priceDeps()), func() bool { return a.prices.data != nil || a.prices.listTable != nil }},
	}
	// Each load reads the rows before; its result waits for Update.
	results := make([][]tea.Msg, len(views))
	for i, v := range views {
		results[i] = runBatch(v.load)
		if len(results[i]) == 0 {
			t.Fatalf("setup: the %s load gave no result", v.name)
		}
	}
	old := a.db
	restore := confirmRestore(t, a)

	check := func(when string) {
		t.Helper()
		for i, v := range views {
			for _, msg := range results[i] {
				a.Update(msg)
			}
			if v.shown() {
				t.Errorf("%s: the %s view shows the result of a load of the rows before the restore", when, v.name)
			}
		}
		if a.err != nil {
			t.Errorf("%s: a load of the rows before the restore showed an error: %v", when, a.err)
		}
	}

	// The restore lands; the restored file opens again later.
	restored := restore()
	_, reopen := a.Update(restored)
	if a.db != old {
		t.Fatal("setup: the App left the old handle before the restored file opened again")
	}
	check("before the restored file is open again")

	runCmds(t, a, reopen, 4, true)
	if a.db == old {
		t.Fatal("setup: the restored file did not open again on a new handle")
	}
	check("after the restored file is open again")
}

// TestAReopenFailureEndsTheWaitAndAnOtherOpenFailureDoesNot: only the failure
// of the open after the restore ends the wait of the input. A File > Open of
// the same path that was in flight before the Yes, and that fails while the
// restore runs, must not let the input through.
func TestAReopenFailureEndsTheWaitAndAnOtherOpenFailureDoesNot(t *testing.T) {
	a, _ := restoreGuardApp(t)
	path := a.db.Path()
	confirmRestore(t, a)

	a.Update(fileOpFailedMsg{path: path, err: errFictionalRefusal})
	if a.restoring == nil {
		t.Error("the failure of another open of the file ended the wait for the restore")
	}
	a.err = nil
	a.Update(fileOpFailedMsg{path: path, err: errFictionalRefusal, reopen: true})
	if a.restoring != nil {
		t.Error("the failure of the open after the restore did not end the wait")
	}
}

// TestARestoreShowsTheDashboardWhileTheFileOpensAgain: a restore from a
// full-screen view such as Reconciliation empties that view, so the App shows
// the Dashboard at once, also while the restored file opens again and when
// that open fails. The due count of the rows before goes.
func TestARestoreShowsTheDashboardWhileTheFileOpensAgain(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(fmt.Sprintf("open fails %v", failed), func(t *testing.T) {
			a, _ := restoreGuardApp(t)
			a.switchView(ViewReconciliation)
			a.applyScheduledDueCount(3)
			restored := confirmRestore(t, a)()

			_, reopen := a.Update(restored)
			if a.currentView != ViewDashboard {
				t.Errorf("while the restored file opens again, the view is %v, want the Dashboard", a.currentView)
			}
			if noteSays(a, "scheduled due") {
				t.Error("the due count of the rows before is still in the status bar")
			}
			if failed {
				a.Update(fileOpFailedMsg{path: a.db.Path(), err: errFictionalRefusal, reopen: true})
			} else {
				runCmds(t, a, reopen, 4, true)
			}
			if a.currentView != ViewDashboard {
				t.Errorf("after the open, the view is %v, want the Dashboard", a.currentView)
			}
		})
	}
}

// TestAFailureThatNamesItsFileOnAReplacedHandleIsNotWrappedAgain: a backup
// asked for before a restore that replaced its file does not start
// (didNotStart), and its error names the file already. It shows as it is, not
// wrapped in the text of a write that a restore stopped.
func TestAFailureThatNamesItsFileOnAReplacedHandleIsNotWrappedAgain(t *testing.T) {
	a, _ := restoreGuardApp(t)
	old := a.db
	backup := a.createManualBackupCmd()
	runCmds(t, a, confirmRestore(t, a), 4, true)
	if !old.Replaced() {
		t.Fatal("setup: the restore did not replace the file of the old handle")
	}

	deliver(a, backup)
	want := didNotStart("backup", old.Path(), "Nothing changed.").Error()
	if a.err == nil || a.err.Error() != want {
		t.Errorf("a.err = %v, want %q", a.err, want)
	}
}
