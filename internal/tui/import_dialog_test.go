package tui

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/config"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/imexport"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

func makeTestAccounts() []*account.Account {
	return []*account.Account{
		{ID: types.NewID(), Name: "Checking", Active: true},
		{ID: types.NewID(), Name: "Visa", Active: true},
	}
}

func TestBuildImportOptionsDialog(t *testing.T) {
	t.Run("title and visibility", func(t *testing.T) {
		d, _ := buildImportOptionsDialog(makeTestAccounts(), types.ID{})
		if d.Title() != "Import Transactions" {
			t.Errorf("title = %q, want 'Import Transactions'", d.Title())
		}
		if !d.IsVisible() {
			t.Error("dialog should be visible after creation")
		}
	})

	t.Run("returns one ID per account", func(t *testing.T) {
		accounts := makeTestAccounts()
		_, ids := buildImportOptionsDialog(accounts, types.ID{})
		if len(ids) != len(accounts) {
			t.Fatalf("got %d IDs, want %d", len(ids), len(accounts))
		}
		for i, a := range accounts {
			if ids[i] != a.ID {
				t.Errorf("ids[%d] = %v, want %v", i, ids[i], a.ID)
			}
		}
	})

	t.Run("default account is preselected", func(t *testing.T) {
		accounts := makeTestAccounts()
		d, _ := buildImportOptionsDialog(accounts, accounts[1].ID)
		fields := d.Fields()
		if fields[1].SelectedIndex != 1 {
			t.Errorf("default selection = %d, want 1", fields[1].SelectedIndex)
		}
	})

	t.Run("file path field is required", func(t *testing.T) {
		d, _ := buildImportOptionsDialog(makeTestAccounts(), types.ID{})
		fields := d.Fields()
		if !fields[0].Required {
			t.Error("file path field should be required")
		}
	})

	t.Run("format and duplicate fields offer expected options", func(t *testing.T) {
		d, _ := buildImportOptionsDialog(makeTestAccounts(), types.ID{})
		fields := d.Fields()
		if got := fields[2].Options; len(got) != len(importFormatOptions) {
			t.Errorf("format options len = %d, want %d", len(got), len(importFormatOptions))
		}
		if got := fields[3].Options; len(got) != len(importDuplicateOptions) {
			t.Errorf("dup options len = %d, want %d", len(got), len(importDuplicateOptions))
		}
	})

	t.Run("placeholder when no accounts", func(t *testing.T) {
		d, ids := buildImportOptionsDialog(nil, types.ID{})
		if len(ids) != 0 {
			t.Errorf("ids = %d, want 0", len(ids))
		}
		fields := d.Fields()
		if fields[1].Options[0] != "(no accounts)" {
			t.Errorf("expected placeholder '(no accounts)', got %q", fields[1].Options[0])
		}
	})
}

func TestBuildImportConfirmDialog(t *testing.T) {
	state := &importDialogState{
		filePath:    "/tmp/test.qif",
		accountName: "Checking",
		preview: &imexport.ImportResult{
			Rows: []imexport.ImportRow{{
				Record: &imexport.ImportRecord{
					Date:   types.MustParseDate("2024-01-15"),
					Amount: types.MustNewMoney("-12.34"),
				},
				Action: imexport.ImportActionNew,
			}},
			DateFrom: types.MustParseDate("2024-01-01"),
			DateTo:   types.MustParseDate("2024-01-31"),
		},
	}

	t.Run("title and visibility", func(t *testing.T) {
		d := buildImportConfirmDialog(state)
		if d.Title() != "Confirm Import" {
			t.Errorf("title = %q, want 'Confirm Import'", d.Title())
		}
		if !d.IsVisible() {
			t.Error("dialog should be visible after creation")
		}
	})

	t.Run("primary button is Import when there are rows", func(t *testing.T) {
		d := buildImportConfirmDialog(state)
		btns := d.Buttons()
		var primary string
		for _, b := range btns {
			if b.Primary {
				primary = b.Label
			}
		}
		if primary != "Import" {
			t.Errorf("primary button = %q, want 'Import'", primary)
		}
	})

	t.Run("primary button is Close when no rows parsed", func(t *testing.T) {
		empty := &importDialogState{
			filePath:    "/tmp/empty.qif",
			accountName: "Checking",
			preview:     &imexport.ImportResult{},
		}
		d := buildImportConfirmDialog(empty)
		var primary string
		for _, b := range d.Buttons() {
			if b.Primary {
				primary = b.Label
			}
		}
		if primary != "Close" {
			t.Errorf("primary button = %q, want 'Close'", primary)
		}
	})

	t.Run("focus defaults to primary button", func(t *testing.T) {
		d := buildImportConfirmDialog(state)
		// Primary button is the first button, so focus index should be
		// fields_count (the first focusable past the fields is the primary).
		want := len(d.Fields())
		if d.FocusIndex() != want {
			t.Errorf("focusIndex = %d, want %d", d.FocusIndex(), want)
		}
	})
}

func TestImportFormatFromIndex(t *testing.T) {
	cases := []struct {
		idx  int
		want imexport.Format
	}{
		{0, ""},
		{1, imexport.FormatCSV},
		{2, imexport.FormatQIF},
		{3, imexport.FormatOFX},
		{99, ""},
	}
	for _, c := range cases {
		if got := importFormatFromIndex(c.idx); got != c.want {
			t.Errorf("importFormatFromIndex(%d) = %q, want %q", c.idx, got, c.want)
		}
	}
}

func TestBuildImportSourcePickerDialog(t *testing.T) {
	sources := []string{"Checking", "Savings", "Visa"}
	d := buildImportSourcePickerDialog(sources, "tmoney Checking")

	if d.Title() != "Pick Source Account" {
		t.Errorf("title = %q", d.Title())
	}
	if !d.IsVisible() {
		t.Error("dialog should be visible")
	}

	fields := d.Fields()
	if len(fields) != 3 {
		t.Fatalf("fields = %d, want 3", len(fields))
	}
	if fields[0].Value != "tmoney Checking" {
		t.Errorf("target field = %q, want 'tmoney Checking'", fields[0].Value)
	}
	if got := fields[2].Options; len(got) != 3 || got[0] != "Checking" {
		t.Errorf("source options = %v", got)
	}

	var primary string
	for _, b := range d.Buttons() {
		if b.Primary {
			primary = b.Label
		}
	}
	if primary != "Continue" {
		t.Errorf("primary button = %q, want 'Continue'", primary)
	}
}

func TestImportDuplicateFromIndex(t *testing.T) {
	cases := []struct {
		idx  int
		want imexport.DuplicateHandling
	}{
		{0, imexport.DuplicateHandlingNone},
		{1, imexport.DuplicateHandlingSkip},
		{2, imexport.DuplicateHandlingUpdate},
		{99, imexport.DuplicateHandlingNone},
	}
	for _, c := range cases {
		if got := importDuplicateFromIndex(c.idx); got != c.want {
			t.Errorf("importDuplicateFromIndex(%d) = %q, want %q", c.idx, got, c.want)
		}
	}
}

// TestImport_PreviewThenCancelWritesNothing: the preview writes nothing
// (HIGH-29), so a cancel at the confirm step leaves the file as it was. The
// confirm step shows the number of new payees, and Import creates each once.
func TestImport_PreviewThenCancelWritesNothing(t *testing.T) {
	a := NewApp(dbtest.New(t), &config.Config{})
	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.ZeroMoney, types.NewDate(2024, time.January, 1))
	if err := a.services.Account.Create(t.Context(), acct); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "bank.csv")
	csv := "Date,Amount,Payee\n2024-03-01,-5.00,Fourth Coffee\n2024-03-02,-6.00,Fourth Coffee\n"
	if err := os.WriteFile(path, []byte(csv), 0o600); err != nil {
		t.Fatal(err)
	}
	payeeNames := func() []string {
		t.Helper()
		list, err := a.services.Payee.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, p := range list {
			names = append(names, p.Name)
		}
		return names
	}
	rowCount := func() int {
		t.Helper()
		txns, err := a.services.Transaction.ListByAccount(t.Context(), acct.ID)
		if err != nil {
			t.Fatal(err)
		}
		return len(txns)
	}
	before := payeeNames()

	msg, ok := a.runImportPreview(importDialogState{
		step:              importStepOptions,
		filePath:          path,
		format:            imexport.FormatCSV,
		accountID:         acct.ID,
		accountName:       acct.Name,
		duplicateHandling: imexport.DuplicateHandlingNone,
	})().(importPreviewedMsg)
	if !ok {
		t.Fatalf("preview did not give importPreviewedMsg")
	}
	a.Update(msg)
	state := a.importer.state
	if !a.importer.IsVisible() || state == nil || state.step != importStepConfirm {
		t.Fatal("the confirm step is not open")
	}
	var newPayees string
	for _, f := range a.importer.dlg.Fields() {
		if f.Label == "New payees" {
			newPayees = f.Value
		}
	}
	if newPayees != "1 (will be created)" {
		t.Errorf("New payees field = %q, want \"1 (will be created)\"", newPayees)
	}
	if got := payeeNames(); !slices.Equal(got, before) || rowCount() != 0 {
		t.Fatalf("the preview wrote: payees %q (were %q), %d rows", got, before, rowCount())
	}

	a.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if a.importer.IsVisible() {
		t.Fatal("Esc did not close the confirm step")
	}
	if got := payeeNames(); !slices.Equal(got, before) || rowCount() != 0 {
		t.Fatalf("the cancel wrote: payees %q (were %q), %d rows", got, before, rowCount())
	}

	done, ok := a.runImportExecute(state)().(importCompletedMsg)
	if !ok || done.created != 2 || done.failed != 0 {
		t.Fatalf("import = %+v, want 2 rows created", done)
	}
	want := slices.Sorted(slices.Values(append(slices.Clone(before), "Fourth Coffee")))
	if got := payeeNames(); !slices.Equal(got, want) {
		t.Errorf("payees after the import = %q, want %q", got, want)
	}
}

// TestImport_FailedRowsReportTheRowsThatWentIn: Execute returns an error when
// a row fails (HIGH-33), but the rows before and after it went in. So the
// import still reports what it wrote and reloads the views, and the
// notification counts the failed rows as an alert. Before, Execute returned
// nil, and the notification said "Imported" as a plain note. The summary and
// the failed rows come in two messages (HIGH-38): the summary tagged with its
// file, the failures not.
func TestImport_FailedRowsReportTheRowsThatWentIn(t *testing.T) {
	a := NewApp(dbtest.New(t), &config.Config{})
	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.ZeroMoney, types.NewDate(2024, time.January, 1))
	if err := a.services.Account.Create(t.Context(), acct); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "bank.csv")
	// The second row is dated before the account opens, so it is refused.
	csv := "Date,Amount,Payee\n2024-03-01,-5.00,Fourth Coffee\n2023-12-31,-6.00,Fourth Coffee\n"
	if err := os.WriteFile(path, []byte(csv), 0o600); err != nil {
		t.Fatal(err)
	}
	preview, ok := a.runImportPreview(importDialogState{
		step:              importStepOptions,
		filePath:          path,
		format:            imexport.FormatCSV,
		accountID:         acct.ID,
		accountName:       acct.Name,
		duplicateHandling: imexport.DuplicateHandlingNone,
	})().(importPreviewedMsg)
	if !ok {
		t.Fatal("preview did not give importPreviewedMsg")
	}
	a.Update(preview)

	msgs := runBatch(a.runImportExecute(a.importer.state))
	if len(msgs) != 2 {
		t.Fatalf("import gave %v, want the summary and the failed rows", msgs)
	}
	done, ok := msgs[0].(importCompletedMsg)
	if !ok {
		t.Fatalf("import gave %T (%v) first, want importCompletedMsg", msgs[0], msgs[0])
	}
	if done.created != 1 || done.failed != 1 {
		t.Fatalf("import = %+v, want 1 created and 1 failed", done)
	}
	if done.loadedFrom() != a.db {
		t.Error("the summary of the import is not tagged with its file")
	}
	failed, ok := msgs[1].(errMsg)
	if !ok || failed.loadedFrom() != nil {
		t.Fatalf("import gave %#v second, want an errMsg with no file", msgs[1])
	}
	a.Update(done)
	a.Update(failed)
	notes := a.statusbar.Notifications()
	if len(notes) == 0 {
		t.Fatal("no notification")
	}
	last := notes[len(notes)-1]
	if want := "Imported: 1 created, 0 updated, 0 unchanged, 0 skipped, 1 failed"; last.Text != want || last.Level != widget.NotificationAlert {
		t.Errorf("notification = %q (level %d), want %q as an alert", last.Text, last.Level, want)
	}
	if a.err == nil || !strings.Contains(a.err.Error(), "row 3:") {
		t.Errorf("a.err = %v, want the refused row 3", a.err)
	}
	txns, err := a.services.Transaction.ListByAccount(t.Context(), acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(txns) != 1 {
		t.Errorf("rows = %d, want the row that went in", len(txns))
	}
}

// TestImport_SummaryListsCategoriesNotOnFile: the confirm step lists each
// category that rows name but that is not on file, with its row count, and
// the notification after the import says which rows went in with no category,
// as an alert. The rows still go in.
func TestImport_SummaryListsCategoriesNotOnFile(t *testing.T) {
	a := NewApp(dbtest.New(t), &config.Config{})
	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.ZeroMoney, types.NewDate(2024, time.January, 1))
	if err := a.services.Account.Create(t.Context(), acct); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "bank.csv")
	csv := "Date,Amount,Payee,Category\n2024-03-01,-5.00,Fourth Coffee,Fuel\n2024-03-02,-6.00,Fourth Coffee,Fuel\n2024-03-03,-7.00,Fourth Coffee,Gifts\n"
	if err := os.WriteFile(path, []byte(csv), 0o600); err != nil {
		t.Fatal(err)
	}
	msg, ok := a.runImportPreview(importDialogState{
		step:              importStepOptions,
		filePath:          path,
		format:            imexport.FormatCSV,
		accountID:         acct.ID,
		accountName:       acct.Name,
		duplicateHandling: imexport.DuplicateHandlingNone,
	})().(importPreviewedMsg)
	if !ok {
		t.Fatal("preview did not give importPreviewedMsg")
	}
	a.Update(msg)
	var field string
	for _, f := range a.importer.dlg.Fields() {
		if f.Label == "No category" {
			field = f.Value
		}
	}
	if want := "not on file: Fuel (2 rows), Gifts (1 row)"; field != want {
		t.Errorf("No category field = %q, want %q", field, want)
	}

	done, ok := a.runImportExecute(a.importer.state)().(importCompletedMsg)
	if !ok || done.created != 3 {
		t.Fatalf("import = %+v, want 3 rows created", done)
	}
	a.Update(done)
	notes := a.statusbar.Notifications()
	if len(notes) == 0 {
		t.Fatal("no notification")
	}
	last := notes[len(notes)-1]
	want := "Imported: 3 created, 0 updated, 0 unchanged, 0 skipped; no category (not on file): Fuel (2 rows), Gifts (1 row)"
	if last.Text != want || last.Level != widget.NotificationAlert {
		t.Errorf("notification = %q (level %d), want %q as an alert", last.Text, last.Level, want)
	}
}

// TestImport_SummaryListsTransferAccountsNotOnFile: the confirm step and the
// notification list each transfer account that rows name but that is not on
// file, as those rows go in as plain rows (MED-16).
func TestImport_SummaryListsTransferAccountsNotOnFile(t *testing.T) {
	a := NewApp(dbtest.New(t), &config.Config{})
	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.ZeroMoney, types.NewDate(2024, time.January, 1))
	if err := a.services.Account.Create(t.Context(), acct); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "bank.csv")
	if err := os.WriteFile(path, []byte("Date,Amount,Transfer Account\n2024-03-01,-5.00,Old Bank\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	msg, ok := a.runImportPreview(importDialogState{
		step:              importStepOptions,
		filePath:          path,
		format:            imexport.FormatCSV,
		accountID:         acct.ID,
		accountName:       acct.Name,
		duplicateHandling: imexport.DuplicateHandlingNone,
	})().(importPreviewedMsg)
	if !ok {
		t.Fatal("preview did not give importPreviewedMsg")
	}
	a.Update(msg)
	var field string
	for _, f := range a.importer.dlg.Fields() {
		if f.Label == "Not transfers" {
			field = f.Value
		}
	}
	if want := "account not on file: Old Bank (1 row)"; field != want {
		t.Errorf("Not transfers field = %q, want %q", field, want)
	}
	done, ok := a.runImportExecute(a.importer.state)().(importCompletedMsg)
	if !ok || done.created != 1 {
		t.Fatalf("import = %+v, want 1 row created", done)
	}
	a.Update(done)
	notes := a.statusbar.Notifications()
	want := "Imported: 1 created, 0 updated, 0 unchanged, 0 skipped; not a transfer (account not on file): Old Bank (1 row)"
	if len(notes) == 0 || notes[len(notes)-1].Text != want || notes[len(notes)-1].Level != widget.NotificationAlert {
		t.Errorf("notifications = %+v, want %q as an alert", notes, want)
	}
}

// TestImport_ConfirmStepListsTheRefusedRows: the confirm step counts the rows
// that the import will refuse, and shows the first five with their whole
// reason: a reason is longer than a field, so it is in the message of the
// dialog, which wraps. Before, the step counted them as rows that it will
// create (MED-25).
func TestImport_ConfirmStepListsTheRefusedRows(t *testing.T) {
	a := NewApp(dbtest.New(t), &config.Config{})
	a.width, a.height = 100, 30
	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.ZeroMoney, types.NewDate(2024, time.January, 1))
	if err := a.services.Account.Create(t.Context(), acct); err != nil {
		t.Fatal(err)
	}
	for _, refused := range []int{0, 1, 7} {
		var csv strings.Builder
		csv.WriteString("Date,Amount,Payee\n2024-03-01,-5.00,Fourth Coffee\n")
		for i := range refused {
			csv.WriteString("2023-03-0" + string(rune('1'+i)) + ",-6.00,Bakery\n")
		}
		path := filepath.Join(t.TempDir(), "bank.csv")
		if err := os.WriteFile(path, []byte(csv.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		msg, ok := a.runImportPreview(importDialogState{
			step: importStepOptions, filePath: path, format: imexport.FormatCSV, accountID: acct.ID,
			accountName: acct.Name, duplicateHandling: imexport.DuplicateHandlingNone,
		})().(importPreviewedMsg)
		if !ok {
			t.Fatal("preview did not give importPreviewedMsg")
		}
		a.Update(msg)
		d := a.importer.dlg
		if got := d.FieldByLabel("Will create").Value; got != "1 new" {
			t.Errorf("%d refused: Will create = %q, want 1 new", refused, got)
		}
		field := d.FieldByLabel("Will refuse")
		if refused == 0 {
			if field != nil || d.Message() != "" {
				t.Errorf("no refused row, but the step shows %v and %q", field, d.Message())
			}
			continue
		}
		if want := strconv.Itoa(refused) + " (will not be imported)"; field == nil || field.Value != want {
			t.Errorf("Will refuse = %v, want %q", field, want)
		}
		lines := strings.Split(d.Message(), "\n")
		wantLines := 1 + min(refused, 5)
		if refused > 5 {
			wantLines++
			if last := lines[len(lines)-1]; last != "… and 2 more" {
				t.Errorf("last line = %q, want the 2 rows that are not shown", last)
			}
		}
		if len(lines) != wantLines {
			t.Fatalf("message has %d lines, want %d:\n%s", len(lines), wantLines, d.Message())
		}
		// The drawn dialog holds the whole reason of the first refused row, over
		// two or more lines, and fits the screen.
		reason := msg.result.Refusals()[0]
		text := strings.NewReplacer("│", " ", "║", " ", "█", " ").Replace(ansi.Strip(d.Render(a.styles)))
		if joined := strings.Join(strings.Fields(text), " "); !strings.Contains(joined, reason) {
			t.Errorf("the dialog does not show %q:\n%s", reason, text)
		}
		if d.SetMaxHeight(24); d.RenderedHeight() > 24 {
			t.Errorf("the dialog has %d rows on a screen of 24", d.RenderedHeight())
		}
	}
}
