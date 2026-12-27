package tui

import (
	"slices"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/types"
)

// addPayees makes two fictional categories and two payees. The second payee
// has the second category as its default.
func addPayees(t *testing.T, a *App) {
	t.Helper()
	if _, err := a.services.Payee.GetByName(t.Context(), "Birch Books"); err == nil {
		return
	}
	var books types.ID
	for _, name := range []string{"Fictional Garden", "Fictional Reading"} {
		c := category.NewCategory(name, category.TypeExpense)
		if err := a.services.Category.Create(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		books = c.ID
	}
	for _, name := range []string{"Aspen Market", "Birch Books"} {
		p, _, err := a.services.Payee.GetOrCreate(t.Context(), name)
		if err != nil {
			t.Fatal(err)
		}
		if name == "Birch Books" {
			if _, err := a.services.Payee.SetDefaultCategory(t.Context(), p.ID, types.NullableID{ID: books, Valid: true}); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// typeInCombo types the name of an option in the field with focus and takes it
// with Tab.
func typeInCombo(a *App, name string) {
	for _, k := range typed(name) {
		pressKey(a, k)
	}
	pressKey(a, tea.KeyPressMsg{Code: tea.KeyTab})
}

// openEditPayee opens the dialog and picks Aspen Market and Fictional Garden.
func openEditPayee(t *testing.T, f *raceFixture) {
	t.Helper()
	addPayees(t, f.app)
	openLoaded("edit payee")(t, f)
	typeInCombo(f.app, "Aspen")
	typeInCombo(f.app, "Garden")
}

func storedDefault(t *testing.T, a *App, name string) types.NullableID {
	t.Helper()
	p, err := a.services.Payee.GetByName(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	return p.DefaultCategoryID
}

func TestPayeeDialog_SetClearAndUndo(t *testing.T) {
	f := newOpeningFixture(t, ViewRegister)
	a := f.app
	openEditPayee(t, f)
	garden := a.payeeEdit.categoryIDs[a.payeeEdit.dlg.Fields()[payeeFieldDefaultCategory].SelectedIndex]
	focusSave(t, a)
	a.Update(goodReply(t, pressKey(a, enterKey())))
	if got := storedDefault(t, a, "Aspen Market"); !got.Valid || got.ID != garden {
		t.Fatalf("after the save: default = %v, want %v", got, garden)
	}
	if !noteSays(a, "Payee updated: Aspen Market") {
		t.Error("the status bar does not say that the payee was updated")
	}

	// Clear it.
	openLoaded("edit payee")(t, f)
	typeInCombo(a, "Aspen")
	fields := a.payeeEdit.dlg.Fields()
	if got := fields[payeeFieldDefaultCategory].SelectedOption(); got != "Fictional Garden" {
		t.Fatalf("the dialog shows the default %q, want the stored one", got)
	}
	fields[payeeFieldDefaultCategory].SelectIndex(0)
	focusSave(t, a)
	a.Update(goodReply(t, pressKey(a, enterKey())))
	if got := storedDefault(t, a, "Aspen Market"); got.Valid {
		t.Fatalf("after the clear: default = %v, want none", got)
	}

	a.Update(a.performUndo()())
	if got := storedDefault(t, a, "Aspen Market"); !got.Valid || got.ID != garden {
		t.Errorf("after an undo: default = %v, want %v", got, garden)
	}
	a.Update(a.performUndo()())
	if got := storedDefault(t, a, "Aspen Market"); got.Valid {
		t.Errorf("after two undos: default = %v, want none", got)
	}
	a.Update(a.performRedo()())
	if got := storedDefault(t, a, "Aspen Market"); !got.Valid || got.ID != garden {
		t.Errorf("after a redo: default = %v, want %v", got, garden)
	}
}

// A change of the payee shows the default category of the new payee, so the
// choice for one payee never goes to another.
func TestPayeeDialog_ThePayeeSetsTheCategory(t *testing.T) {
	f := newOpeningFixture(t, ViewRegister)
	a := f.app
	openEditPayee(t, f)
	fields := a.payeeEdit.dlg.Fields()
	names := fields[payeeFieldPayee].Options
	for _, tc := range []struct{ payee, want string }{
		{"Birch Books", "Fictional Reading"},
		{"Aspen Market", "(None)"},
	} {
		fields[payeeFieldPayee].SelectIndex(slices.Index(names, tc.payee))
		// The Save that takes the payee does not save: the user has not seen
		// its category.
		if _, cmd := a.payeeDialogAction(dialog.DialogActionSubmit); cmd != nil || !a.payeeEdit.IsVisible() {
			t.Fatalf("%s: a Save that changed the payee saved or closed the dialog", tc.payee)
		}
		if got := fields[payeeFieldDefaultCategory].SelectedOption(); got != tc.want {
			t.Errorf("%s: the dialog shows %q, want %q", tc.payee, got, tc.want)
		}
	}
	// A Save with no change writes nothing and leaves nothing to undo.
	if _, cmd := a.payeeDialogAction(dialog.DialogActionSubmit); cmd != nil || a.payeeEdit.IsVisible() {
		t.Error("a Save with no change ran a command or left the dialog open")
	}
	if a.undoManager.CanUndo() {
		t.Error("a Save with no change is on the undo stack")
	}
}

func TestPayeeDialog_NeedsAPayee(t *testing.T) {
	f := newOpeningFixture(t, ViewRegister)
	a := f.app
	addPayees(t, a)
	openLoaded("edit payee")(t, f)
	categoryField := a.payeeEdit.dlg.Fields()[payeeFieldDefaultCategory]
	categoryField.SelectIndex(1)
	categoryField.Error = "the error of an earlier Save"
	if _, cmd := a.payeeDialogAction(dialog.DialogActionSubmit); cmd != nil {
		t.Error("a Save with no payee ran a command")
	}
	if categoryField.Error != "" {
		t.Errorf("the Default Category field still shows %q", categoryField.Error)
	}
	if a.payeeEdit.dlg.Fields()[payeeFieldPayee].Error == "" {
		t.Error("the Payee field shows no error")
	}
}

// The dialog must list payees that have the same name in other case, and no
// system category.
func TestPayeeDialog_Lists(t *testing.T) {
	system := category.NewCategory("Fictional System", category.TypeExpense)
	system.IsSystem = true
	var s payeeSurface
	s.applyData(&payeeDialogData{
		payees:     []*payee.Payee{payee.NewPayee("ACME"), payee.NewPayee("Acme")},
		categories: []*category.Category{system},
	})
	fields := s.dlg.Fields()
	if got := len(fields[payeeFieldPayee].Options); got != 3 {
		t.Errorf("Payee has %d options, want 3", got)
	}
	if got := len(fields[payeeFieldDefaultCategory].Options); got != 1 {
		t.Errorf("Default Category has %d options, want only (None)", got)
	}
}

// A payee of an older file can have a system category as its default, which the
// list leaves out. The dialog shows it for that payee only, a Save with no
// change keeps it, and "(None)" clears it, with undo.
func TestPayeeDialog_ACategoryThatTheListLeavesOut(t *testing.T) {
	f := newOpeningFixture(t, ViewRegister)
	a := f.app
	addPayees(t, a)
	system := storedDefault(t, a, "Birch Books")
	setSQL("UPDATE categories SET system_category = true WHERE name = 'Fictional Reading'", "")(t, a, true)

	const shown = "Fictional Reading [system]"
	pick := func(name string) *dialog.Field {
		t.Helper()
		fields := a.payeeEdit.dlg.Fields()
		fields[payeeFieldPayee].SelectIndex(slices.Index(fields[payeeFieldPayee].Options, name))
		a.payeeDialogAction(dialog.DialogActionNone)
		if got, want := len(a.payeeEdit.categoryIDs), len(fields[payeeFieldDefaultCategory].Options); got != want {
			t.Fatalf("%s: %d category IDs for %d options", name, got, want)
		}
		return fields[payeeFieldDefaultCategory]
	}

	// To a normal payee and back.
	openLoaded("edit payee")(t, f)
	for range 2 {
		if got := pick("Birch Books"); got.SelectedOption() != shown {
			t.Errorf("the dialog shows %q, want %q", got.SelectedOption(), shown)
		}
		got := pick("Aspen Market")
		if got.SelectedOption() != "(None)" || slices.Contains(got.Options, shown) {
			t.Errorf("a normal payee: the dialog shows %q of %q", got.SelectedOption(), got.Options)
		}
	}

	// No change.
	pick("Birch Books")
	if _, cmd := a.payeeDialogAction(dialog.DialogActionSubmit); cmd != nil || a.payeeEdit.IsVisible() {
		t.Error("a Save with no change ran a command or left the dialog open")
	}
	if got := storedDefault(t, a, "Birch Books"); got != system || a.undoManager.CanUndo() {
		t.Errorf("a Save with no change: default = %v, want %v and nothing to undo", got, system)
	}

	// Clear, then undo.
	openLoaded("edit payee")(t, f)
	pick("Birch Books").SelectIndex(0)
	focusSave(t, a)
	a.Update(goodReply(t, pressKey(a, enterKey())))
	if got := storedDefault(t, a, "Birch Books"); got.Valid {
		t.Errorf("after the clear: default = %v, want none", got)
	}
	a.Update(a.performUndo()())
	if got := storedDefault(t, a, "Birch Books"); got != system {
		t.Errorf("after the undo: default = %v, want %v", got, system)
	}
}

// A default category that is not on file shows as a clear text, not "(None)".
func TestPayeeDialog_AnUnknownCategory(t *testing.T) {
	p := payee.NewPayee("Corner Market")
	p.DefaultCategoryID = types.NullableID{ID: types.NewID(), Valid: true}
	var s payeeSurface
	s.applyData(&payeeDialogData{payees: []*payee.Payee{p}})
	s.dlg.Fields()[payeeFieldPayee].SelectIndex(1)
	s.syncPayee()
	if got := s.dlg.Fields()[payeeFieldDefaultCategory].SelectedOption(); got != "(unknown category)" {
		t.Errorf("the dialog shows %q", got)
	}
}
