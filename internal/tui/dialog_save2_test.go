package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/config"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

// What the dialogs of savedDialogs2 do beside the rules of dialog_save_test.go,
// and the dialogs of the File menu, whose save opens another file.

// The merger dialog takes no input while its confirmation loads, and Esc on
// the confirmation returns to the dialog with its input.
func TestDialogSave_MergerStaysUnderItsConfirmation(t *testing.T) {
	f := newOpeningFixture(t, ViewSecurities)
	a := f.app
	openMerger(t, f)
	before := countRows(t, a)
	focusSave(t, a)
	load := pressKey(a, enterKey())
	input := inputState(t, a)
	if cmd := pressKey(a, enterKey()); cmd != nil {
		t.Error("a second Enter started a second load")
	}
	pressRune(a, 'x')
	if got := inputState(t, a); got != input {
		t.Errorf("a key changed the input during the load:\n got %s\nwant %s", got, input)
	}
	a.Update(goodReply(t, load))
	if got := frontName(a); got != "mergerConfirm" {
		t.Fatalf("the modal in front is %q, want mergerConfirm", got)
	}
	pressKey(a, escKey)
	if got := frontName(a); got != "merger" {
		t.Fatalf("Esc on the confirmation left %q in front, want merger", got)
	}
	if got := inputState(t, a); got != input {
		t.Errorf("the confirmation changed the input:\n got %s\nwant %s", got, input)
	}
	if got := countRows(t, a); got != before {
		t.Errorf("a No wrote %d rows", got-before)
	}
	a.Update(goodReply(t, confirmMerger(t, a, pressKey(a, enterKey()))))
	if got := frontName(a); got != "" {
		t.Errorf("the %s dialog is open after the merger", got)
	}
}

// The confirmation takes y as Merge, so data that lands after the user closed
// the dialog must open nothing, also not over the next merger dialog.
func TestDialogSave_MergerConfirmationDoesNotOpenLate(t *testing.T) {
	f := newOpeningFixture(t, ViewSecurities)
	a := f.app
	openMerger(t, f)
	focusSave(t, a)
	msg := goodReply(t, pressKey(a, enterKey()))
	pressKey(a, escKey)
	a.Update(msg)
	if got := frontName(a); got != "" {
		t.Errorf("the data opened %q after Esc", got)
	}
	openMerger(t, f)
	a.Update(msg)
	if got := frontName(a); got != "merger" {
		t.Errorf("the data of the first merger opened %q over the second", got)
	}
	focusSave(t, a)
	second := pressKey(a, enterKey())
	a.Update(msg)
	if got := frontName(a); got != "merger" {
		t.Errorf("the data of the first merger opened %q while the second loads", got)
	}
	a.Update(goodReply(t, second))
	if got := frontName(a); got != "mergerConfirm" {
		t.Errorf("the modal in front is %q, want the confirmation of the second merger", got)
	}
}

// dropPositions makes the load of the merger confirmation fail.
func dropPositions(t *testing.T, a *App) {
	t.Helper()
	if _, err := a.db.Conn().ExecContext(t.Context(), "DROP TABLE investment_positions"); err != nil {
		t.Fatal(err)
	}
}

func TestDialogSave_MergerLoadThatFailsKeepsTheInput(t *testing.T) {
	f := newOpeningFixture(t, ViewSecurities)
	a := f.app
	openMerger(t, f)
	dropPositions(t, a)
	focusSave(t, a)
	load := pressKey(a, enterKey())
	input := inputState(t, a)
	a.Update(load())
	if got := inputState(t, a); got != input {
		t.Errorf("the failure changed the input:\n got %s\nwant %s", got, input)
	}
	if got := a.merger.dlg.ErrorMsg(); !strings.Contains(got, "failed to load positions") || a.err != nil {
		t.Errorf("the dialog shows the error %q and the error screen %v", got, a.err)
	}
}

// The load of the confirmation only reads. When Esc closed the dialog, nobody
// asks for it any more, so its failure is no news. The failure of the merger
// itself, a write, always shows (TestDialogSave_EscThenTheFailure).
func TestDialogSave_MergerLoadThatFailsAfterEscShowsNothing(t *testing.T) {
	f := newOpeningFixture(t, ViewSecurities)
	a := f.app
	openMerger(t, f)
	dropPositions(t, a)
	focusSave(t, a)
	load := pressKey(a, enterKey())
	pressKey(a, escKey)
	a.Update(load())
	if a.err != nil || frontName(a) != "" {
		t.Errorf("the error screen shows %v, and %q is in front", a.err, frontName(a))
	}
}

// frontForm is the form of the dialog in front.
func frontForm(t *testing.T, a *App) *dialog.Dialog {
	t.Helper()
	if e := a.frontmostModal(); e != nil {
		switch m := e.modal.(type) {
		case interface{ Dialog() *dialog.Dialog }:
			return m.Dialog()
		case *dialog.Dialog:
			return m
		}
	}
	t.Fatalf("the modal in front, %q, has no form", frontName(a))
	return nil
}

// frontErrors is each error that the dialog in front shows.
func frontErrors(t *testing.T, a *App) string {
	t.Helper()
	return strings.Join(shownErrors(t, a, frontName(a)), "; ")
}

// The error of a save that failed goes when the user presses Save again: a
// value that does not pass the validation shows its own error alone, and a
// save that runs shows none.
func TestDialogSave_ARetryDropsTheOldError(t *testing.T) {
	// The field that each form refuses when it is empty.
	required := map[string]string{
		"new security": "Name", "edit security": "Name", "new price": "Price", "edit price": "Price",
		"price import": "CSV File", "start reconciliation": "Statement Date",
		"import": "", "link transfers": "", // no input to validate
	}
	for _, d := range savedDialogs2() {
		t.Run(d.name, func(t *testing.T) {
			f := newOpeningFixture(t, d.view)
			a := f.app
			d.open(t, f)
			refuseSave(t, f, d)
			a.Update(failedReply(t, pressSave(t, a, d)))
			old := frontErrors(t, a)
			if old == "" {
				t.Fatal("setup: the failure shows no error")
			}
			acceptSave(t, f, d)

			label, listed := required[d.name]
			if !listed {
				label = "Date"
			}
			if label != "" {
				field := fieldOf(t, frontForm(t, a), label)
				good := field.Value
				field.Value = ""
				focusSave(t, a)
				if cmd := pressKey(a, enterKey()); cmd != nil {
					t.Fatalf("an empty %s started a save", label)
				}
				if got := frontErrors(t, a); got == "" || strings.Contains(got, old) {
					t.Errorf("an empty %s shows %q; the old error was %q", label, got, old)
				}
				field.Value = good
			}

			save := pressSave(t, a, d)
			if got := frontErrors(t, a); got != "" {
				t.Errorf("the dialog shows %q while the second save runs", got)
			}
			a.Update(goodReply(t, save))
		})
	}
}

// The save of one row ends while the user edits another row. The second save
// must still edit its row; it wrote a new row when the first one ended the
// edit.
func TestDialogSave_ALateSaveKeepsTheEditOfAnotherRow(t *testing.T) {
	for _, late := range []string{"deposit", "transfer"} {
		t.Run(late, func(t *testing.T) {
			f := newOpeningFixture(t, ViewInvestmentRegister)
			a := f.app
			second := hold(t, f)
			first, err := a.services.Investment.Deposit(t.Context(), f.invest.ID, actionDate, types.MustNewMoney("5.00"), "")
			if err != nil {
				t.Fatal(err)
			}
			openInvestmentEdit(t, f, first)
			focusSave(t, a)
			msg := goodReply(t, pressKey(a, enterKey()))
			if late == "transfer" {
				msg = transferDialogSavedMsg{savedDate: actionDate, savedID: first.ID, savedIsInvestment: true, fileOf: a.fileOfOpen()}
			}
			pressKey(a, escKey)
			openInvestmentEdit(t, f, second)
			a.Update(msg)
			before := countRows(t, a)
			fieldOf(t, a.buy.dlg, "Memo").Value = "Edited"
			focusSave(t, a)
			a.Update(goodReply(t, pressKey(a, enterKey())))
			if got := countRows(t, a); got != before {
				t.Errorf("the edit added %d rows", got-before)
			}
		})
	}
}

// A Lookup that ends while the save runs must not change the values that the
// save writes.
func TestDialogSave_ALookupDoesNotChangeTheValues(t *testing.T) {
	t.Run("price", func(t *testing.T) {
		f := newOpeningFixture(t, ViewPrices)
		a := f.app
		a.services.Price.ProviderRegistry().Register(&fakeRefreshProvider{
			quotes: map[string]*price.Quote{"FICT": quoteUSD("2024-07-01", "99.00")}, errors: map[string]error{},
		})
		openPriceDialog(false)(t, f)
		_, lookup := a.startPriceLookup()
		found := lookup()
		focusSave(t, a)
		pressKey(a, enterKey())
		input := inputState(t, a)
		a.Update(found)
		if got := inputState(t, a); got != input {
			t.Errorf("the Lookup changed the input:\n got %s\nwant %s", got, input)
		}
	})
	t.Run("spin-off", func(t *testing.T) {
		f := newOpeningFixture(t, ViewSecurities)
		a := f.app
		a.services.Price.ProviderRegistry().Register(&fakeRefreshProvider{
			quotes: map[string]*price.Quote{"SPUN": quoteUSD("2024-06-03", "99.00")}, errors: map[string]error{},
		})
		for _, d := range savedDialogs2() {
			if d.name == "spin-off" {
				d.open(t, f)
			}
		}
		_, lookup := a.startSpinOffPriceLookup()
		found := lookup()
		focusSave(t, a)
		pressKey(a, enterKey())
		input := inputState(t, a)
		a.Update(found)
		if got := inputState(t, a); got != input {
			t.Errorf("the Lookup changed the input:\n got %s\nwant %s", got, input)
		}
	})
}

// landBatch gives a the reply msg and each message of the batch that follows.
func landBatch(t *testing.T, a *App, msg tea.Msg) int {
	t.Helper()
	if _, ok := savedReply(msg).(tea.BatchMsg); !ok {
		t.Fatalf("the save gave %T, want a batch", savedReply(msg))
	}
	_, cmd := a.Update(msg)
	msgs := runBatch(cmd)
	for _, m := range msgs {
		a.Update(m)
	}
	return len(msgs)
}

// Some rows of the import went in and one failed. The dialog closes: another
// Enter there would write the good rows again.
func TestDialogSave_AnImportInPartClosesTheDialog(t *testing.T) {
	const csv = "Date,Amount,Payee\n2024-03-01,-5.00,Fictional Coffee\n2019-03-01,-6.00,Fictional Tea\n"
	for _, esc := range []bool{false, true} {
		f := newOpeningFixture(t, ViewRegister)
		a := f.app
		openImportConfirm(csv)(t, f)
		before := countRows(t, a)
		focusSave(t, a)
		save := pressKey(a, enterKey())
		if cmd := pressKey(a, enterKey()); cmd != nil {
			t.Fatal("a second Enter started a second import")
		}
		if esc {
			pressKey(a, escKey)
		}
		if n := landBatch(t, a, save()); n != 2 {
			t.Errorf("the import gave %d messages, want the summary and the failed rows", n)
		}
		if got := frontName(a); got != "" {
			t.Errorf("the %s dialog is open after an import in part", got)
		}
		if a.err == nil || !strings.Contains(a.err.Error(), "row 3") {
			t.Errorf("the error is %v, want the failed row 3", a.err)
		}
		if !noteSays(a, "1 created, 0 updated, 0 unchanged, 0 skipped, 1 failed") {
			t.Errorf("the notes %v do not give the summary", a.statusbar.Notifications())
		}
		if got := countRows(t, a) - before; got != 1 {
			t.Errorf("the import added %d rows, want 1", got)
		}
	}
}

// Every row fails twice: the error lists the rows once.
func TestDialogSave_AnImportThatFailsAgainCountsOnce(t *testing.T) {
	f := newOpeningFixture(t, ViewRegister)
	a := f.app
	openImportConfirm("Date,Amount,Payee\n2019-03-01,-6.00,Fictional Tea\n")(t, f)
	for range 2 {
		focusSave(t, a)
		a.Update(failedReply(t, pressKey(a, enterKey())))
		if got := a.importer.dlg.ErrorMsg(); strings.Count(got, "row 2") != 1 || !strings.Contains(got, "1 errors") {
			t.Fatalf("the dialog shows %q, want the one failed row", got)
		}
	}
}

func TestDialogSave_LinkTransfersInPartClosesTheDialog(t *testing.T) {
	f := newOpeningFixture(t, ViewRegister)
	a := f.app
	amount := types.MustNewMoney("-77.00")
	for i, m := range []types.Money{amount, amount.Neg()} {
		if err := a.services.Transaction.Create(t.Context(), transaction.NewTransaction(f.checking[i].ID, types.Today(), m)); err != nil {
			t.Fatal(err)
		}
	}
	openLoaded("link transfers")(t, f)
	refuseLinks(a, 1)
	focusSave(t, a)
	landBatch(t, a, pressKey(a, enterKey())())
	if got := frontName(a); got != "" {
		t.Errorf("the %s dialog is open after a link in part", got)
	}
	if a.err == nil || !strings.Contains(a.err.Error(), errFictionalRefusal.Error()) {
		t.Errorf("the error is %v, want the pair that failed", a.err)
	}
	if !noteSays(a, "Linked 1 transfer pairs") {
		t.Errorf("the notes %v do not give the summary", a.statusbar.Notifications())
	}
}

// A session that starts after Esc must not open its full screen behind the
// dialog that the user works in. A date that was refused is not the next seed.
func TestDialogSave_ALateReconciliationDoesNotChangeTheView(t *testing.T) {
	f := newOpeningFixture(t, ViewRegister)
	a := f.app
	pickMenu(t, a, widget.MenuActionReconcileAccount)
	closeMenu(a)
	fillIn(t, a.reconDialog, map[string]string{"Statement Date": "01/01/2099", "Statement Balance": "0"})
	focusSave(t, a)
	a.Update(failedReply(t, pressKey(a, enterKey())))
	if !a.reconDialogLastStatementDate.IsZero() {
		t.Errorf("the refused date %s is the seed of the next dialog", a.reconDialogLastStatementDate)
	}
	fillIn(t, a.reconDialog, map[string]string{"Statement Date": "06/03/2024"})
	focusSave(t, a)
	msg := goodReply(t, pressKey(a, enterKey()))
	pressKey(a, escKey)
	openLoaded("new transaction")(t, f)
	a.Update(msg)
	if a.currentView != ViewRegister || frontName(a) != "transaction" {
		t.Errorf("view %v with %q in front, want the register with the transaction dialog", a.currentView, frontName(a))
	}
	if !noteSays(a, "started") {
		t.Errorf("the notes %v do not say that the session started", a.statusbar.Notifications())
	}
	if !a.reconDialogLastStatementDate.Equal(actionDate) {
		t.Errorf("the seed is %s, want %s", a.reconDialogLastStatementDate, actionDate)
	}
}

// fileCase is a dialog of the File menu that opens or creates a file.
type fileCase struct {
	name string
	// open shows the dialog over the folder dir with the path filled in.
	open func(t *testing.T, a *App, path string)
	// bad makes path a file that the operation refuses, and good one that it
	// takes.
	bad, good func(t *testing.T, path string)
}

func fileCases() []fileCase {
	remove := func(t *testing.T, path string) {
		t.Helper()
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
	}
	database := func(t *testing.T, path string) {
		t.Helper()
		remove(t, path)
		d, err := db.Create(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
	}
	junk := func(t *testing.T, path string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("fictional text, no database"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	typedPath := func(t *testing.T, a *App, path string) {
		t.Helper()
		pickMenu(t, a, widget.MenuActionNewFile)
		closeMenu(a)
		fillIn(t, a.file.dlg, map[string]string{"Path": path})
	}
	return []fileCase{
		{"New", typedPath, junk, remove},
		{"Open Recent", func(_ *testing.T, a *App, path string) {
			a.file = fileSurface{mode: fileDialogModeOpenRecent}
			a.file.dlg = buildOpenRecentDialog([]string{path})
		}, junk, database},
		{"Browse", func(t *testing.T, a *App, path string) {
			t.Helper()
			a.openBrowseDialog(filepath.Dir(path))
			f := a.file.dlg.Fields()[0]
			for i, o := range f.Options {
				if o == filepath.Base(path) {
					f.SelectedIndex = i
					return
				}
			}
			t.Fatalf("the browser does not list %s: %v", filepath.Base(path), f.Options)
		}, junk, database},
	}
}

// eachFileCase runs test for each file dialog on an App that has a file open.
func eachFileCase(t *testing.T, test func(t *testing.T, f *raceFixture, c fileCase, path string)) {
	t.Helper()
	for _, c := range fileCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			f := newOpeningFixture(t, ViewRegister)
			f.app.cfg = &config.Config{}
			closeAll(t, f.app)
			path := filepath.Join(t.TempDir(), "fictional-next.tdb")
			c.bad(t, path)
			c.open(t, f.app, path)
			test(t, f, c, path)
		})
	}
}

// saveFile presses the primary button of the file dialog.
func saveFile(t *testing.T, a *App) tea.Cmd {
	t.Helper()
	focusSave(t, a)
	cmd := pressKey(a, enterKey())
	if cmd == nil {
		t.Fatal("the dialog started no file operation")
	}
	return cmd
}

// A file that does not open leaves its dialog open with the path, and the open
// file usable. When the user corrects the cause, the same dialog opens it.
func TestDialogSave_AFileThatFailsKeepsItsDialog(t *testing.T) {
	eachFileCase(t, func(t *testing.T, f *raceFixture, c fileCase, path string) {
		a, old := f.app, f.app.db
		op := saveFile(t, a)
		input := inputState(t, a)
		if cmd := pressKey(a, enterKey()); cmd != nil {
			t.Error("a second Enter started a second file operation")
		}
		a.Update(op())
		if got := frontName(a); got != "file" {
			t.Fatalf("the modal in front after the failure is %q, want file", got)
		}
		if got := inputState(t, a); got != input {
			t.Errorf("the failure changed the input:\n got %s\nwant %s", got, input)
		}
		if a.file.dlg.ErrorMsg() == "" || a.err != nil {
			t.Errorf("the dialog shows %q and the error screen %v, want the error in the dialog", a.file.dlg.ErrorMsg(), a.err)
		}
		if a.db != old {
			t.Fatal("a file that failed replaced the open one")
		}
		if err := a.services.Account.Create(t.Context(), account.NewAccount("Rowan Fictional", account.TypeChecking, "USD",
			types.ZeroMoney, types.Today())); err != nil {
			t.Errorf("the open file is not usable: %v", err)
		}

		c.good(t, path)
		a.Update(saveFile(t, a)())
		if got := frontName(a); got != "" {
			t.Errorf("the %s dialog is open after the file opened", got)
		}
		if a.db == old || filepath.Base(a.db.Path()) != filepath.Base(path) {
			t.Errorf("the open file is %s, want %s", a.db.Path(), path)
		}
		if noteSays(a, switchClosedADialog) {
			t.Error("a note says that the dialog of the last file closed")
		}
		if len(a.filesInFlight) != 0 {
			t.Errorf("the files %v still count as in flight", a.filesInFlight)
		}
	})
}

// Esc closes the dialog. The failure shows on the error screen, and the file can
// be asked for again.
func TestDialogSave_AFileThatFailsAfterEsc(t *testing.T) {
	eachFileCase(t, func(t *testing.T, f *raceFixture, c fileCase, path string) {
		a := f.app
		op := saveFile(t, a)
		pressKey(a, escKey)
		openLoaded("new transaction")(t, f)
		input := inputState(t, a)
		a.Update(op())
		if got := inputState(t, a); got != input {
			t.Errorf("the failure changed another dialog:\n got %s\nwant %s", got, input)
		}
		if a.err == nil {
			t.Error("the failure shows nowhere")
		}
		if len(a.filesInFlight) != 0 {
			t.Errorf("the files %v still count as in flight", a.filesInFlight)
		}
	})
}

// The reply of a save in the old file lands after File > Open worked: it
// changes no dialog of the new file.
func TestDialogSave_TheOldFileHasNoEffectAfterAnOpen(t *testing.T) {
	eachFileCase(t, func(t *testing.T, f *raceFixture, c fileCase, path string) {
		a := f.app
		// The failure of the first try lands after another file opened.
		late := saveFile(t, a)()
		a.switchDatabase(dbtest.New(t))
		c.open(t, a, path)
		input := inputState(t, a)
		a.Update(late)
		if got := inputState(t, a); got != input || a.file.dlg.ErrorMsg() != "" {
			t.Errorf("the reply changed the dialog of the new file:\n got %s, error %q\nwant %s", got, a.file.dlg.ErrorMsg(), input)
		}
	})
}

// openRestoreConfirm picks a backup and stops at the confirmation.
func openRestoreConfirm(t *testing.T, a *App) {
	t.Helper()
	a.handleMenuAction(widget.MenuActionRestoreBackup, "")
	focusSave(t, a)
	pressKey(a, enterKey())
	if got := frontName(a); got != "confirm" {
		t.Fatalf("the modal in front is %q, want confirm", got)
	}
}

// A No returns to the list of backups, and a restore that fails shows its
// error there. The next pick restores.
func TestDialogSave_TheRestoreListStaysOpen(t *testing.T) {
	a, _ := restoreGuardApp(t)
	a.width, a.height = 120, 40
	openRestoreConfirm(t, a)
	pressKey(a, escKey)
	if got := frontName(a); got != "backup" {
		t.Fatalf("a No left %q in front, want backup", got)
	}

	picked := a.backupDialog.backups[0].Path
	moved := picked + ".moved"
	if err := os.Rename(picked, moved); err != nil {
		t.Fatal(err)
	}
	yes := func() tea.Cmd {
		pressKey(a, enterKey())
		focusPrimary(t, a.confirm.dlg)
		return pressKey(a, enterKey())
	}
	restore := yes()
	if a.restoring != a.db || frontName(a) != "backup" {
		t.Fatalf("the restore runs with %q in front, want backup", frontName(a))
	}
	a.Update(restore())
	if got := frontName(a); got != "backup" {
		t.Fatalf("the failure left %q in front, want backup", got)
	}
	if !strings.Contains(a.backupDialog.dialog.ErrorMsg(), "not found") || a.err != nil {
		t.Errorf("the list shows %q and the error screen %v", a.backupDialog.dialog.ErrorMsg(), a.err)
	}
	if a.restoring != nil {
		t.Error("the input still waits after the restore failed")
	}
	pressKey(a, enterKey())
	pressKey(a, escKey)
	if got := frontErrors(t, a); got != "" {
		t.Errorf("after a No the list shows %q, the error of the restore before", got)
	}

	if err := os.Rename(moved, picked); err != nil {
		t.Fatal(err)
	}
	old := a.db
	runCmds(t, a, yes(), 4, true)
	if got := frontName(a); got != "" {
		t.Errorf("the %s dialog is open after the restore", got)
	}
	if a.db == old {
		t.Error("the restored file is not open on a new handle")
	}
	if noteSays(a, restoreClosedADialog) {
		t.Error("a note says that a dialog closed and nothing changed")
	}
}
