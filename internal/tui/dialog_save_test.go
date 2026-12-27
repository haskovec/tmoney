package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

// MED-24: a dialog stays open, with its input, until the reply of its save
// arrives (see dialog_save.go). Each test below runs for each dialog of
// savedDialogs, through Update with the keys of the user.

// savedDialog is a dialog that saves.
type savedDialog struct {
	name string // as in the test output
	want string // the name of the modal (see App.modals)
	view View
	// open shows the dialog and fills it in with values that can be saved.
	open func(t *testing.T, f *raceFixture)
	// text is a field whose value the service refuses when it is too long.
	text func(a *App) *dialog.Field
	// refuse, when set, changes the file so that the service refuses the save,
	// and accept undoes that, for a save that takes any text.
	refuse, accept func(t *testing.T, f *raceFixture)
	// shows is a part of the error that refuse brings.
	shows string
	// adds is the number of rows that the save adds (see countRows).
	adds int
	// confirms is true when the save asks the user to confirm it first.
	confirms bool
	// next takes the user from Save to the save, through the steps between.
	next func(t *testing.T, a *App, cmd tea.Cmd) tea.Cmd
}

// tooLong is longer than each text that the services store.
var tooLong = strings.Repeat("fictional ", 250)

// countRows counts the rows that the dialogs of savedDialogs can write.
func countRows(t *testing.T, a *App) int {
	t.Helper()
	total := 0
	for _, table := range []string{
		"accounts", "transactions", "transaction_splits", "investment_transactions",
		"scheduled_transactions", "scheduled_split_items",
		"securities", "security_prices", "corporate_actions", "reconciliation_sessions",
	} {
		var n int
		if err := a.db.Conn().QueryRowContext(t.Context(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		total += n
	}
	return total
}

// baseState is the input and the focus of a base dialog, without its errors.
func baseState(d *dialog.Dialog) string {
	var b strings.Builder
	for _, f := range d.Fields() {
		fmt.Fprintf(&b, "%s=%q %d %v %v %q\n", f.Label, f.Value, f.SelectedIndex, f.Checked, f.Hidden, f.Query)
	}
	fmt.Fprintf(&b, "focus %d\n", d.FocusIndex())
	return b.String()
}

func splitState(sd *SplitDialog) string {
	var b strings.Builder
	for _, r := range sd.rows {
		fmt.Fprintf(&b, "%d %v %d %q %q\n", r.categoryIndex, r.transferMode, r.accountIndex, r.amountField.Value, r.memoField.Value)
	}
	fmt.Fprintf(&b, "focus %d %d %d\n", sd.focus, sd.rowIndex, sd.fieldFocus)
	return b.String()
}

// inputState is the input and the focus of the dialog in front.
func inputState(t *testing.T, a *App) string {
	t.Helper()
	e := a.frontmostModal()
	if e == nil {
		t.Fatal("no dialog is open")
	}
	switch m := e.modal.(type) {
	case *splitSurface:
		return splitState(m.editor)
	case *SchedulePreviewDialog:
		out := baseState(m.headerDialog)
		if m.splitDialog != nil {
			out += splitState(m.splitDialog)
		}
		return out
	case *paycheckSurface:
		var b strings.Builder
		for _, target := range m.wizard.collectFocusables() {
			if f := target.field; f != nil {
				fmt.Fprintf(&b, "%s=%q %d\n", f.Label, f.Value, f.SelectedIndex)
			}
		}
		fmt.Fprintf(&b, "focus %d\n", m.wizard.focusIndex)
		return b.String()
	case interface{ Dialog() *dialog.Dialog }:
		return baseState(m.Dialog())
	case *dialog.Dialog:
		return baseState(m)
	}
	t.Fatalf("no state for the dialog %q", e.name)
	return ""
}

// focusPrimary puts the focus on the Save button of the base dialog d.
func focusPrimary(t *testing.T, d *dialog.Dialog) {
	t.Helper()
	i := slices.IndexFunc(d.Buttons(), func(b dialog.DialogButton) bool { return b.Primary })
	if i < 0 {
		t.Fatal("the dialog has no primary button")
	}
	d.SetFocusIndex(len(d.Fields()) + i)
}

// focusSave puts the focus on Save in the dialog in front.
func focusSave(t *testing.T, a *App) {
	t.Helper()
	e := a.frontmostModal()
	if e == nil {
		t.Fatal("no dialog is open")
	}
	switch m := e.modal.(type) {
	case *splitSurface:
		m.editor.focus = splitFocusSaveBtn
	case *SchedulePreviewDialog:
		if m.splitDialog != nil {
			m.setSplitFocus(true)
			m.splitDialog.focus = splitFocusSaveBtn
			return
		}
		focusPrimary(t, m.headerDialog)
	case *paycheckSurface:
		m.wizard.focusToTarget(wizardFocusTarget{kind: wizardFocusSave})
	case interface{ Dialog() *dialog.Dialog }:
		focusPrimary(t, m.Dialog())
	case *dialog.Dialog:
		focusPrimary(t, m)
	default:
		t.Fatalf("no Save button for the dialog %q", e.name)
	}
}

// pressSave presses Enter on Save, and on Yes when the save asks first. It
// returns the command of the save.
func pressSave(t *testing.T, a *App, d savedDialog) tea.Cmd {
	t.Helper()
	focusSave(t, a)
	cmd := pressKey(a, enterKey())
	if d.confirms {
		if cmd != nil || frontName(a) != "confirm" {
			t.Fatalf("Save did not ask first: the modal in front is %q", frontName(a))
		}
		focusPrimary(t, a.confirm.dlg)
		cmd = pressKey(a, enterKey())
	}
	if d.next != nil {
		cmd = d.next(t, a, cmd)
	}
	if cmd == nil {
		t.Fatalf("Save started no save; the screen:\n%s", a.View().Content)
	}
	return cmd
}

// savedReply is the reply of a save as the save made it, out of the message
// that says which dialog waits for it (dialogSaveMsg).
func savedReply(msg tea.Msg) tea.Msg {
	if m, ok := msg.(dialogSaveMsg); ok {
		return m.reply
	}
	return msg
}

// failedReply runs a save that must fail and returns its message.
func failedReply(t *testing.T, cmd tea.Cmd) tea.Msg {
	t.Helper()
	msg := cmd()
	if _, ok := savedReply(msg).(errMsg); !ok {
		t.Fatalf("the save gave %T, want an errMsg", savedReply(msg))
	}
	return msg
}

// goodReply runs a save that must succeed and returns its message.
func goodReply(t *testing.T, cmd tea.Cmd) tea.Msg {
	t.Helper()
	msg := cmd()
	if m, ok := savedReply(msg).(errMsg); ok {
		t.Fatalf("the save failed: %v", m.err)
	}
	return msg
}

// refuseSave makes the next save of the dialog fail, and returns a part of the
// error.
func refuseSave(t *testing.T, f *raceFixture, d savedDialog) string {
	t.Helper()
	if d.refuse != nil {
		d.refuse(t, f)
		return d.shows
	}
	d.text(f.app).Value = tooLong
	return "characters"
}

// acceptSave undoes refuseSave, as the user does when they correct the value.
func acceptSave(t *testing.T, f *raceFixture, d savedDialog) {
	t.Helper()
	if d.accept != nil {
		d.accept(t, f)
		return
	}
	d.text(f.app).Value = "Corrected"
}

// eachSavedDialog runs test for each dialog, open and filled in.
func eachSavedDialog(t *testing.T, test func(t *testing.T, f *raceFixture, d savedDialog)) {
	t.Helper()
	for _, d := range append(savedDialogs(), savedDialogs2()...) {
		t.Run(d.name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			f := newOpeningFixture(t, d.view)
			d.open(t, f)
			if got := frontName(f.app); got != d.want {
				t.Fatalf("the modal in front is %q, want %q", got, d.want)
			}
			test(t, f, d)
		})
	}
}

// A save that fails leaves the dialog open with its input, its focus and the
// error. When the user corrects the value, Save saves.
func TestDialogSave_AFailureKeepsTheInput(t *testing.T) {
	eachSavedDialog(t, func(t *testing.T, f *raceFixture, d savedDialog) {
		a := f.app
		before := countRows(t, a)
		shows := refuseSave(t, f, d)
		save := pressSave(t, a, d)
		if got := frontName(a); got != d.want {
			t.Fatalf("the modal in front while the save runs is %q, want %q", got, d.want)
		}
		input := inputState(t, a)
		a.Update(failedReply(t, save))
		if got := frontName(a); got != d.want {
			t.Fatalf("the modal in front after the failure is %q, want %q", got, d.want)
		}
		if got := inputState(t, a); got != input {
			t.Errorf("the failure changed the input:\n got %s\nwant %s", got, input)
		}
		if a.err != nil {
			t.Errorf("the error screen shows too: %v", a.err)
		}
		if !strings.Contains(a.View().Content, shows) {
			t.Errorf("the dialog does not show the error:\n%s", a.View().Content)
		}
		if got := countRows(t, a); got != before {
			t.Errorf("the failed save wrote %d rows", got-before)
		}

		acceptSave(t, f, d)
		a.Update(goodReply(t, pressSave(t, a, d)))
		if got := frontName(a); got != "" {
			t.Errorf("the %s dialog is open after the save", got)
		}
		if got := countRows(t, a) - before; got != d.adds {
			t.Errorf("the save added %d rows, want %d", got, d.adds)
		}
	})
}

// While the save runs, the dialog is open and takes no input. A second Enter
// saves nothing. On success the dialog closes and the view reloads.
func TestDialogSave_TakesNoInputWhileItRuns(t *testing.T) {
	eachSavedDialog(t, func(t *testing.T, f *raceFixture, d savedDialog) {
		a := f.app
		before := countRows(t, a)
		save := pressSave(t, a, d)
		input := inputState(t, a)
		x, y := a.width/2, a.height/2
		for name, msg := range map[string]tea.Msg{
			"Enter":     enterKey(),
			"Tab":       tea.KeyPressMsg{Code: tea.KeyTab},
			"Backspace": tea.KeyPressMsg{Code: tea.KeyBackspace},
			"a letter":  typed("x")[0],
			"a paste":   tea.PasteMsg{Content: "pasted"},
			"a click":   tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft},
			"a wheel":   tea.MouseWheelMsg{X: x, Y: y, Button: tea.MouseWheelDown},
		} {
			if _, cmd := a.Update(msg); cmd != nil {
				t.Errorf("%s started a command while the save ran", name)
			}
			if got := frontName(a); got != d.want {
				t.Fatalf("%s left the modal %q in front, want %q", name, got, d.want)
			}
			if got := inputState(t, a); got != input {
				t.Errorf("%s changed the input while the save ran:\n got %s\nwant %s", name, got, input)
			}
		}
		_, reload := a.Update(goodReply(t, save))
		if got := frontName(a); got != "" {
			t.Errorf("the %s dialog is open after the save", got)
		}
		if reload == nil {
			t.Error("the save reloaded nothing")
		}
		if got := countRows(t, a) - before; got != d.adds {
			t.Errorf("the save added %d rows, want %d", got, d.adds)
		}
	})
}

// Esc closes the dialog while its save runs. The save still commits, and its
// reply reaches the user, but it opens nothing.
func TestDialogSave_EscThenTheReply(t *testing.T) {
	eachSavedDialog(t, func(t *testing.T, f *raceFixture, d savedDialog) {
		a := f.app
		before := countRows(t, a)
		save := pressSave(t, a, d)
		pressKey(a, escKey)
		if got := frontName(a); got != "" {
			t.Fatalf("Esc left the %s dialog open", got)
		}
		_, reload := a.Update(goodReply(t, save))
		if got := frontName(a); got != "" {
			t.Errorf("the reply opened the %s dialog", got)
		}
		if reload == nil {
			t.Error("the save reloaded nothing after Esc")
		}
		if a.err != nil {
			t.Errorf("a save that worked shows the error %v", a.err)
		}
		if got := countRows(t, a) - before; got != d.adds {
			t.Errorf("the save added %d rows, want %d", got, d.adds)
		}
	})
}

func TestDialogSave_EscThenTheFailure(t *testing.T) {
	eachSavedDialog(t, func(t *testing.T, f *raceFixture, d savedDialog) {
		a := f.app
		refuseSave(t, f, d)
		save := pressSave(t, a, d)
		pressKey(a, escKey)
		a.Update(failedReply(t, save))
		if got := frontName(a); got != "" {
			t.Errorf("the failure opened the %s dialog", got)
		}
		if a.err == nil {
			t.Error("the failure of the save shows nowhere")
		}
	})
}

// The user closes the dialog while its save runs and opens another one. The
// reply does not change the other dialog, also not while that waits for a save
// of its own.
func TestDialogSave_TheReplyLeavesAnotherDialogAlone(t *testing.T) {
	eachSavedDialog(t, func(t *testing.T, f *raceFixture, d savedDialog) {
		a := f.app
		other, action := "loanWizard", widget.MenuActionNewLoan
		if d.want == other {
			other, action = "account", widget.MenuActionNewAccount
		}
		for _, fails := range []bool{true, false} {
			if fails {
				refuseSave(t, f, d)
			}
			save := pressSave(t, a, d)
			pressKey(a, escKey)
			msg := save()
			if _, failed := savedReply(msg).(errMsg); failed != fails {
				t.Fatalf("the save gave %T, fails = %v", savedReply(msg), fails)
			}
			a.Update(reply(t, pickMenu(t, a, action)))
			if got := frontName(a); got != other {
				t.Fatalf("the modal in front is %q, want %q", got, other)
			}
			typing := a.saveOpenDialog(func() tea.Msg { return nil })
			waiting, input := a.saving, inputState(t, a)
			a.Update(msg)
			if got := frontName(a); got != other {
				t.Fatalf("fails = %v: the reply left %q in front, want %q", fails, got, other)
			}
			if got := inputState(t, a); got != input {
				t.Errorf("fails = %v: the reply changed the other dialog:\n got %s\nwant %s", fails, got, input)
			}
			if a.saving != waiting {
				t.Errorf("fails = %v: the reply ended the wait of the other dialog", fails)
			}
			if shown := a.err != nil; shown != fails {
				t.Errorf("fails = %v: the error screen shows %v", fails, a.err)
			}
			a.err = nil
			a.Update(typing())
			if got := frontName(a); got != "" {
				t.Fatalf("the reply of the other dialog left %q open", got)
			}
			if fails {
				// The same dialog again, for the save that works.
				if d.accept != nil {
					d.accept(t, f)
				}
				d.open(t, f)
			}
		}
	})
}

// A File > Open lands while the save runs.
func TestDialogSave_TheReplyAfterAnotherFileOpened(t *testing.T) {
	eachSavedDialog(t, func(t *testing.T, f *raceFixture, d savedDialog) {
		a := f.app
		refuseSave(t, f, d)
		save := pressSave(t, a, d)
		msg := failedReply(t, save)
		old := a.db
		a.switchDatabase(dbtest.New(t))
		if a.db == old {
			t.Fatal("the App did not switch the file")
		}
		a.Update(reply(t, pickMenu(t, a, widget.MenuActionNewAccount)))
		input := inputState(t, a)
		a.Update(msg)
		if got := inputState(t, a); got != input {
			t.Errorf("the reply changed a dialog of the other file:\n got %s\nwant %s", got, input)
		}
		if a.err == nil || !strings.Contains(a.err.Error(), "no longer open") {
			t.Errorf("the error is %v, want one that names the file of the save", a.err)
		}
	})
}

// The errors that name a field show on it, and each other error shows for the
// whole dialog.
func TestShowSaveError(t *testing.T) {
	validation := func(fields ...string) error {
		var errs types.ValidationErrors
		for _, f := range fields {
			errs.Add(f, "bad "+f)
		}
		return fmt.Errorf("failed to save: %w", &types.ServiceValidationError{Errors: errs})
	}
	duplicate := func(value string) error {
		return fmt.Errorf("failed: %w", &dberrors.DuplicateError{Entity: "account", Field: "name", Value: value})
	}
	for _, tc := range []struct {
		name string
		err  error
		want map[string]string // by label, "" for the dialog
	}{
		{"one field", validation("opening_date"), map[string]string{"Opening Date": "bad opening_date"}},
		{"two fields", validation("name", "opening_date"), map[string]string{"Name": "bad name", "Opening Date": "bad opening_date"}},
		{"a field that is not on the form", validation("name", "track_lots"), map[string]string{"": validation("name", "track_lots").Error()}},
		{"a hidden field", validation("credit_limit"), map[string]string{"": validation("credit_limit").Error()}},
		{"a duplicate name", duplicate("Cedar"), map[string]string{"Name": `account with name "Cedar" already exists`}},
		{"a duplicate of another value", duplicate("Juniper"), map[string]string{"": duplicate("Juniper").Error()}},
		{"a duplicate in another case", duplicate("CEDAR"), map[string]string{"Name": `account with name "CEDAR" already exists`}},
		{"a locked field", &account.LockedWhileClosedError{Field: "opening date"},
			map[string]string{"Opening Date": (&account.LockedWhileClosedError{Field: "opening date"}).Error()}},
		{"no field", errors.New("the disk is full"), map[string]string{"": "the disk is full"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := dialog.NewDialog("Fictional")
			d.AddTextField("Name", "Cedar", "", 20)
			d.AddDateField("Opening Date", "01/02/2024")
			d.AddTextField("Credit Limit", "", "", 20).Hidden = true
			d.SetErrorMsg("an old error")
			showSaveError(d, tc.err)
			got := map[string]string{}
			if d.ErrorMsg() != "" {
				got[""] = d.ErrorMsg()
			}
			for _, f := range d.Fields() {
				if f.Error != "" {
					got[f.Label] = f.Error
				}
			}
			if fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Errorf("errors = %q, want %q", got, tc.want)
			}
		})
	}
}

// The focus is on Save when a save fails, so in a form that scrolls the field
// of the error can be out of sight. The error then shows at the buttons too.
func TestShowSaveError_AFormThatScrolls(t *testing.T) {
	d := dialog.NewDialog("Fictional")
	for _, label := range []string{"Name", "Notes", "Memo", "Payee"} {
		d.AddTextField(label, "", "", 20)
	}
	d.SetMaxHeight(9)
	showSaveError(d, &types.ServiceValidationError{Errors: types.ValidationErrors{{Field: "name", Message: "too long"}}})
	if d.Fields()[0].Error != "too long" || !strings.Contains(d.ErrorMsg(), "too long") {
		t.Errorf("the field shows %q and the form %q, want the error on both", d.Fields()[0].Error, d.ErrorMsg())
	}
}

// A paste types into the field with the focus. While a save runs it types
// nothing, also when a text field has the focus.
func TestDialogSave_APasteInATextFieldDoesNothing(t *testing.T) {
	f := newOpeningFixture(t, ViewRegister)
	a := f.app
	openLoaded("edit transaction")(t, f)
	save := pressSave(t, a, savedDialog{want: "transaction"})
	d := a.txn.dlg
	memo := fieldOf(t, d, "Memo")
	d.SetFocusIndex(slices.Index(d.Fields(), memo))
	before := memo.Value
	a.Update(tea.PasteMsg{Content: "pasted"})
	if memo.Value != before {
		t.Errorf("the paste changed the memo to %q while the save ran", memo.Value)
	}
	a.Update(goodReply(t, save))
}

// Esc during a save, then the same dialog again. The new one takes input and
// saves; it does not wait for the save of the one before, and the reply of that
// save leaves it alone.
func TestDialogSave_TheSameDialogAgainDoesNotWait(t *testing.T) {
	f := newOpeningFixture(t, ViewRegister)
	a := f.app
	d := savedDialog{want: "transaction"}
	openLoaded("edit transaction")(t, f)
	first := pressSave(t, a, d)
	pressKey(a, escKey)

	openLoaded("edit transaction")(t, f)
	form := a.txn.dlg
	memo := fieldOf(t, form, "Memo")
	form.SetFocusIndex(slices.Index(form.Fields(), memo))
	for _, k := range typed("x") {
		a.Update(k)
	}
	if !strings.Contains(memo.Value, "x") {
		t.Fatalf("the memo is %q: the dialog takes no input", memo.Value)
	}
	second := pressSave(t, a, d)
	a.Update(goodReply(t, first))
	if a.txn.dlg != form {
		t.Fatal("the reply of the first save closed the second dialog")
	}
	a.Update(goodReply(t, second))
	if got := frontName(a); got != "" {
		t.Errorf("the %s dialog is open after its save", got)
	}
}

// shownErrors returns the errors that the surface of the dialog name shows.
func shownErrors(t *testing.T, a *App, name string) []string {
	t.Helper()
	var out []string
	add := func(errs ...string) {
		for _, e := range errs {
			if e != "" {
				out = append(out, e)
			}
		}
	}
	base := func(d *dialog.Dialog) {
		add(d.ErrorMsg())
		for _, f := range d.Fields() {
			add(f.Error)
		}
	}
	entries := a.modals()
	i := slices.IndexFunc(entries, func(e modalEntry) bool { return e.name == name })
	if i < 0 {
		t.Fatalf("no dialog %q", name)
	}
	switch m := entries[i].modal.(type) {
	case *splitSurface:
		add(m.editor.errorMsg)
	case *SchedulePreviewDialog:
		base(m.headerDialog)
		if m.splitDialog != nil {
			add(m.splitDialog.errorMsg)
		}
	case *paycheckSurface:
		add(m.wizard.errorMsg)
	case interface{ Dialog() *dialog.Dialog }:
		base(m.Dialog())
	case *dialog.Dialog:
		base(m)
	default:
		t.Fatalf("no errors for the dialog %q", name)
	}
	return out
}

// The error of a save goes away when the next save starts, and when its
// confirmation opens. A No then returns to a dialog with no old error. A form
// that does not pass its validation gives no save, and keeps its errors.
func TestDialogSave_ANewSaveClearsTheOldError(t *testing.T) {
	eachSavedDialog(t, func(t *testing.T, f *raceFixture, d savedDialog) {
		a := f.app
		refuseSave(t, f, d)
		a.Update(failedReply(t, pressSave(t, a, d)))
		old := shownErrors(t, a, d.want)
		if len(old) == 0 {
			t.Fatal("the dialog does not show the error of the save")
		}

		if a.saveOpenDialog(nil) != nil {
			t.Fatal("a form that is not valid gave a save")
		}
		if got := shownErrors(t, a, d.want); !slices.Equal(got, old) {
			t.Errorf("with no save the dialog shows %q, want %q", got, old)
		}

		failure := failedReplyOf(old[0])
		a.Update(a.saveOpenDialog(func() tea.Msg { return failure })())
		if len(shownErrors(t, a, d.want)) == 0 {
			t.Fatal("the dialog does not show the second error")
		}
		a.confirmSave("Fictional?", "Fictional", func() tea.Msg { return failure })
		if got := shownErrors(t, a, d.want); len(got) > 0 {
			t.Errorf("under the confirmation the dialog shows %q", got)
		}
		pressKey(a, enterKey()) // No has the focus
		if got := frontName(a); got != d.want {
			t.Fatalf("after No the modal in front is %q, want %q", got, d.want)
		}
		if got := shownErrors(t, a, d.want); len(got) > 0 {
			t.Errorf("after No the dialog shows %q", got)
		}

		a.Update(a.saveOpenDialog(func() tea.Msg { return failure })())
		if a.saveOpenDialog(func() tea.Msg { return failure }) == nil {
			t.Fatal("no save")
		}
		if got := shownErrors(t, a, d.want); len(got) > 0 {
			t.Errorf("while the next save runs the dialog shows %q", got)
		}
	})
}

func failedReplyOf(text string) tea.Msg { return errMsg{err: errors.New(text)} }

// A key in the paycheck wizard removes its error, but a click on Save does not
// go through the keys.
func TestDialogSave_AClickOnSaveClearsTheOldErrorOfThePaycheckWizard(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	f := newOpeningFixture(t, ViewRegister)
	a := f.app
	i := slices.IndexFunc(savedDialogs(), func(d savedDialog) bool { return d.want == "paycheckWizard" })
	d := savedDialogs()[i]
	d.open(t, f)
	a.Update(tea.WindowSizeMsg{Width: 120, Height: 80})
	refuseSave(t, f, d)
	a.Update(failedReply(t, pressSave(t, a, d)))
	acceptSave(t, f, d)

	overlay := a.paycheck.Render(a.styles)
	col, row := widget.OverlayTopLeft(overlay, a.width, a.height)
	x, y := findRenderedText(t, overlay, "[ Save ]", col, row)
	_, save := a.Update(tea.MouseClickMsg{X: x + 2, Y: y, Button: tea.MouseLeft})
	if save == nil {
		t.Fatal("the click on Save started no save")
	}
	if got := shownErrors(t, a, d.want); len(got) > 0 {
		t.Errorf("while the save runs the wizard shows %q", got)
	}
	a.Update(goodReply(t, save))
}

// A post fails, and the next Save does not pass the check of the lines. Only
// the new error shows.
func TestDialogSave_ANewLineErrorReplacesTheErrorOfThePost(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	f := newOpeningFixture(t, ViewScheduled)
	a := f.app
	i := slices.IndexFunc(savedDialogs(), func(d savedDialog) bool { return d.name == "schedule preview with lines" })
	d := savedDialogs()[i]
	d.open(t, f)
	refuseSave(t, f, d)
	a.Update(failedReply(t, pressSave(t, a, d)))

	a.schedPreviewDialog.splitDialog.rows[0].amountField.Value = "1.00"
	focusSave(t, a)
	if cmd := pressKey(a, enterKey()); cmd != nil {
		t.Fatal("lines that do not add up started a save")
	}
	if got, want := shownErrors(t, a, d.want), a.schedPreviewDialog.splitDialog.errorMsg; len(got) != 1 || got[0] != want || want == "" {
		t.Errorf("the preview shows %q, want only the error of the lines %q", got, want)
	}
}
