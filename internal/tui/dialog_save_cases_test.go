package tui

import (
	"testing"

	"github.com/haskovec/tmoney/internal/tui/dialog"
)

// fieldOf returns the field with label of the dialog in front.
func fieldOf(t *testing.T, d *dialog.Dialog, label string) *dialog.Field {
	t.Helper()
	f := d.FieldByLabel(label)
	if f == nil {
		t.Fatalf("the dialog has no field %q", label)
	}
	return f
}

// openLoaded opens the dialog that loadedDialogs calls name.
func openLoaded(name string) func(t *testing.T, f *raceFixture) {
	return func(t *testing.T, f *raceFixture) {
		t.Helper()
		for _, d := range loadedDialogs() {
			if d.name == name {
				load := d.open(t, f.app)
				closeMenu(f.app)
				f.app.Update(reply(t, load))
				return
			}
		}
		t.Fatalf("no dialog %q", name)
	}
}

// savedDialogs is each dialog that stays open until the reply of its save. A
// dialog that adopts saveOpenDialog gets a case here.
func savedDialogs() []savedDialog {
	return append(savedDialogs2(), []savedDialog{
		{
			name: "new transaction", want: "transaction", view: ViewRegister, adds: 1,
			open: func(t *testing.T, f *raceFixture) {
				openLoaded("new transaction")(t, f)
				fieldOf(t, f.app.txn.dlg, "Amount").Value = "-5.00"
			},
			text: func(a *App) *dialog.Field { return a.txn.dlg.FieldByLabel("Memo") },
		},
		{
			name: "edit transaction", want: "transaction", view: ViewRegister,
			open: openLoaded("edit transaction"),
			text: func(a *App) *dialog.Field { return a.txn.dlg.FieldByLabel("Memo") },
		},
	}...)
}
