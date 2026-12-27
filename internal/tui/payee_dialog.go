package tui

import (
	"context"
	"fmt"
	"slices"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// The fields of the Edit Payee dialog.
const (
	payeeFieldPayee = iota
	payeeFieldDefaultCategory
)

// payeeDialogData holds the lists that the Edit Payee dialog shows.
type payeeDialogData struct {
	payees     []*payee.Payee
	categories []*category.Category
}

// payeeDialogDataMsg is sent when the lists have been loaded.
type payeeDialogDataMsg struct {
	data *payeeDialogData
	fileOf
	loadOf
}

// payeeDialogSavedMsg is sent when a payee has been saved.
type payeeDialogSavedMsg struct {
	name string
	fileOf
}

// payeeSurface is the Edit Payee dialog. The user picks a payee, and the
// Default Category field then shows the one that the payee has. Its zero value
// is closed.
type payeeSurface struct {
	modalSurface
	payeeDialogData
	// options and optionIDs are the categories that each payee can have.
	options   []string
	optionIDs []types.ID
	// categoryIDs is parallel to the options that Default Category shows:
	// optionIDs, and one more for a payee whose category is not in it (see
	// syncPayee).
	categoryIDs []types.ID
	// shown is the Payee option whose default category the dialog shows.
	shown int
}

func (s *payeeSurface) IsVisible() bool { return s != nil && s.dlg.IsVisible() }

// applyData builds the dialog. Payee starts with no choice, so a Save by
// mistake changes no payee.
func (s *payeeSurface) applyData(data *payeeDialogData) {
	names := []string{"(Choose a payee)"}
	for _, p := range data.payees {
		names = append(names, p.Name)
	}
	options, ids := buildCategoryOptions(data.categories)
	d := dialog.NewDialog("Edit Payee")
	d.AddComboField("Payee", names, 0).Required = true
	d.AddComboField("Default Category", options, 0)
	d.SetVisible(true)
	*s = payeeSurface{
		dlg:             d,
		payeeDialogData: *data,
		options:         options,
		optionIDs:       ids,
		categoryIDs:     ids,
	}
}

// chosen returns the payee that the Payee field names, or nil for none.
func (s *payeeSurface) chosen() *payee.Payee {
	i := s.dlg.Fields()[payeeFieldPayee].SelectedIndex - 1
	if i < 0 || i >= len(s.payees) {
		return nil
	}
	return s.payees[i]
}

// syncPayee shows the default category of the payee when the Payee field has
// changed, and reports whether it did.
//
// The list leaves out the system categories, but a payee can have one that was
// stored before SetDefaultCategory refused it. The list then has one more
// option for that payee, so that the dialog does not show "(None)" for a payee
// that has a default category.
func (s *payeeSurface) syncPayee() bool {
	fields := s.dlg.Fields()
	if fields[payeeFieldPayee].SelectedIndex == s.shown {
		return false
	}
	s.shown = fields[payeeFieldPayee].SelectedIndex
	options, ids := slices.Clone(s.options), slices.Clone(s.optionIDs)
	selected := 0
	if p := s.chosen(); p != nil && p.HasDefaultCategory() {
		stored := p.DefaultCategoryID.ID
		if selected = slices.Index(ids, stored); selected < 0 {
			selected = len(ids)
			options, ids = append(options, s.unlistedCategory(stored)), append(ids, stored)
		}
	}
	s.categoryIDs = ids
	fields[payeeFieldDefaultCategory].Options = options
	fields[payeeFieldDefaultCategory].SelectIndex(selected)
	return true
}

// unlistedCategory is the option text of a category that the list leaves out.
func (s *payeeSurface) unlistedCategory(id types.ID) string {
	for _, c := range s.categories {
		if c.ID == id {
			return c.Name + " [system]"
		}
	}
	return "(unknown category)"
}

// loadPayeeDialogData returns a command that loads the lists of the dialog.
func (a *App) loadPayeeDialogData() tea.Cmd {
	svc := a.services
	file, load := a.fileOfOpen(), a.opening.tag()
	return load.failing(asLoad(file, func(ctx context.Context) tea.Msg {
		if svc.Payee == nil || svc.Category == nil {
			return errMsg{err: fmt.Errorf("payee service not available"), fileOf: file}
		}
		payees, err := svc.Payee.List(ctx)
		if err != nil {
			return errMsg{err: fmt.Errorf("failed to load payees: %w", err), fileOf: file}
		}
		categories, err := svc.Category.List(ctx)
		if err != nil {
			return errMsg{err: fmt.Errorf("failed to load categories: %w", err), fileOf: file}
		}
		return payeeDialogDataMsg{
			data:   &payeeDialogData{payees: payees, categories: categories},
			fileOf: file,
			loadOf: load,
		}
	}))
}

// closePayeeDialog clears the payee dialog state.
func (a *App) closePayeeDialog() { a.payeeEdit = payeeSurface{} }

// handlePayeeDialogKey routes key events to the payee dialog.
func (a *App) handlePayeeDialogKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if a.payeeEdit.dlg == nil {
		return a, nil
	}
	return a.payeeDialogAction(a.payeeEdit.dlg.HandleKey(msg))
}

// payeeDialogAction dispatches a DialogAction for the payee dialog, from either input path.
func (a *App) payeeDialogAction(action dialog.DialogAction) (tea.Model, tea.Cmd) {
	if action == dialog.DialogActionCancel {
		a.closePayeeDialog()
		return a, nil
	}
	changed := a.payeeEdit.syncPayee()
	// A click on Save also takes the payee that is highlighted in the open
	// list. The user has not seen the default category of that payee, so the
	// dialog shows it and waits for the next Save.
	if action == dialog.DialogActionSubmit && !changed {
		return a.submitPayeeDialog()
	}
	return a, nil
}

// submitPayeeDialog saves the default category of the chosen payee.
func (a *App) submitPayeeDialog() (tea.Model, tea.Cmd) {
	s := &a.payeeEdit
	s.dlg.ClearErrors()
	p := s.chosen()
	fields := s.dlg.Fields()
	if p == nil {
		fields[payeeFieldPayee].Error = "Choose a payee"
		return a, nil
	}
	var categoryID types.NullableID
	if id := s.categoryIDs[fields[payeeFieldDefaultCategory].SelectedIndex]; !id.IsNil() {
		categoryID = types.NullableID{ID: id, Valid: true}
	}
	if categoryID == p.DefaultCategoryID {
		a.closePayeeDialog() // no change
		return a, nil
	}

	svc, undoManager, file := a.services, a.undoManager, a.fileOfOpen()
	id, name := p.ID, p.Name
	return a, a.saveOpenDialog(asWrite(file, func(ctx context.Context) tea.Msg {
		if svc.Payee == nil || undoManager == nil {
			return errMsg{err: fmt.Errorf("payee service not available")}
		}
		if err := undoManager.Execute(ctx, undo.NewSetPayeeDefaultCategoryCommand(svc.Payee, id, categoryID)); err != nil {
			return errMsg{err: fmt.Errorf("failed to update payee: %w", err)}
		}
		return payeeDialogSavedMsg{name: name, fileOf: file}
	}))
}
