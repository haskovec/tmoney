package tui

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/config"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// These tests pin HIGH-45 for the TUI: each path field takes "~" as the home
// folder, and with no home folder a "~" path is refused before any write.
// Each test has its own home and working folder.

// tempHome gives the test a temporary home folder with a file in it, and a
// temporary working folder. It returns the home folder and the working
// folder.
func tempHome(t *testing.T, name, body string) (home, work string) {
	t.Helper()
	home, work = t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Chdir(work)
	if err := os.WriteFile(filepath.Join(home, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return home, work
}

// noHome takes the home folder away: a "~" path cannot be expanded.
func noHome(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
}

// assertNothingIn fails the test for each entry of dir: a path field that
// gave "~/x" to the os as it was made a folder "~" in the working folder.
func assertNothingIn(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		t.Errorf("the working folder has %q; want nothing", e.Name())
	}
}

// TestImportDialog_TildePath: File > Import Transactions with "~/bank.csv"
// previews the file in the home folder. Before, the preview failed: "failed
// to open file: open ~/bank.csv: no such file or directory". With no home
// folder, the path field shows the error and no preview starts.
func TestImportDialog_TildePath(t *testing.T) {
	home, work := tempHome(t, "bank.csv", "Date,Amount,Payee\n2024-03-01,-5.00,Fourth Coffee\n")
	a := NewApp(dbtest.New(t), &config.Config{})
	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.ZeroMoney, types.NewDate(2024, time.January, 1))
	if err := a.services.Account.Create(t.Context(), acct); err != nil {
		t.Fatal(err)
	}

	openOptions := func() {
		t.Helper()
		a.Update(a.startImport()())
		if !a.importer.IsVisible() || a.importer.state.step != importStepOptions {
			t.Fatal("the import options are not open")
		}
		a.importer.dlg.Fields()[0].Value = "~/bank.csv"
	}

	openOptions()
	_, cmd := a.submitImportOptions()
	if cmd == nil {
		t.Fatalf("no preview started; path field error %q", a.importer.dlg.Fields()[0].Error)
	}
	msg, ok := cmd().(importPreviewedMsg)
	if !ok {
		t.Fatalf("the preview gave %T, want importPreviewedMsg", msg)
	}
	if want := filepath.Join(home, "bank.csv"); msg.state.filePath != want || len(msg.result.Rows) != 1 {
		t.Errorf("the preview read %q (%d rows), want %q (1 row)", msg.state.filePath, len(msg.result.Rows), want)
	}

	noHome(t)
	openOptions()
	if _, cmd := a.submitImportOptions(); cmd != nil {
		t.Error("a preview started on ~/bank.csv with no home folder")
	}
	if got := a.importer.dlg.Fields()[0].Error; !strings.Contains(got, "home folder is not known") {
		t.Errorf("path field error = %q, want one that says the home folder is not known", got)
	}
	assertNothingIn(t, work)
}

// TestPriceImportDialog_TildePath: the Import Prices dialog with
// "~/prices.csv" imports the file in the home folder. Before, the import
// failed: "failed to open file: open ~/prices.csv: no such file or
// directory". With no home folder, the dialog stays open with the error.
func TestPriceImportDialog_TildePath(t *testing.T) {
	_, work := tempHome(t, "prices.csv", "Date,Ticker,Price\n2024-03-01,FICT,20.00\n")
	a := NewApp(dbtest.New(t), nil)
	if err := a.services.Security.Create(t.Context(), security.NewSecurity("FICT", "Fictional Growth Fund", security.TypeMutualFund)); err != nil {
		t.Fatal(err)
	}

	a.priceImportDialog = buildImportPriceDialog()
	a.priceImportDialog.Fields()[0].Value = "~/prices.csv"
	_, cmd := a.submitImportPriceDialog()
	if cmd == nil {
		t.Fatalf("no import started; dialog error %q", a.priceImportDialog.ErrorMsg())
	}
	if msg, ok := cmd().(priceImportedMsg); !ok || msg.imported != 1 {
		t.Fatalf("the import gave %#v, want 1 price imported", msg)
	}

	noHome(t)
	a.priceImportDialog = buildImportPriceDialog()
	a.priceImportDialog.Fields()[0].Value = "~/prices.csv"
	if _, cmd := a.submitImportPriceDialog(); cmd != nil {
		t.Error("an import started on ~/prices.csv with no home folder")
	}
	if a.priceImportDialog == nil || !strings.Contains(a.priceImportDialog.ErrorMsg(), "home folder is not known") {
		t.Errorf("the dialog did not stay open with the error (dialog %v)", a.priceImportDialog)
	}
	assertNothingIn(t, work)
}

// TestFileDialog_TildeWithNoHome: File > New and File > Open of a "~" path
// with no home folder fail with a *db.HomeUnknownError and make nothing.
// Before, File > New made a folder "~" in the working folder and a new
// database in it.
func TestFileDialog_TildeWithNoHome(t *testing.T) {
	_, work := tempHome(t, "unused", "")
	a := NewApp(dbtest.New(t), &config.Config{})
	noHome(t)

	for name, cmd := range map[string]func(string) any{
		"New":  func(p string) any { return a.submitNewFile(p)() },
		"Open": func(p string) any { return a.submitOpenFile(p)() },
	} {
		msg, ok := cmd("~/fictional").(fileOpFailedMsg)
		if _, unknown := errors.AsType[*db.HomeUnknownError](msg.err); !ok || !unknown {
			t.Errorf("File > %s of ~/fictional with no home gave %#v, want a fileOpFailedMsg with a *db.HomeUnknownError", name, msg)
			continue
		}
		a.Update(msg)
		if a.err == nil || !strings.Contains(a.err.Error(), "home folder is not known") {
			t.Errorf("File > %s: the error shown is %v", name, a.err)
		}
	}
	if len(a.filesInFlight) != 0 {
		t.Errorf("file operations still in flight: %q", a.filesInFlight)
	}
	assertNothingIn(t, work)
}
