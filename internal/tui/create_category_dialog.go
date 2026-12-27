package tui

import (
	"context"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/types"
)

// createCategorySource identifies which transaction-entry surface opened the
// inline create-category sub-dialog. The post-create router (applyCreatedCategory)
// dispatches on this so the new category lands back in the right field of the
// originating dialog without each surface having to own a copy of the
// persistence logic.
type createCategorySource int

const (
	createCatSourceNone createCategorySource = iota
	createCatSourceTxnDialog
	createCatSourceSchedDialog
	createCatSourceSchedTransferDialog
	createCatSourceSchedPreview
	// createCatSourceSchedPreviewSplit is a line of the multi-line schedule
	// preview's embedded split editor; origin.splitRow names the line.
	createCatSourceSchedPreviewSplit
	createCatSourceSplitDialog
	createCatSourcePaycheckWizard
	createCatSourceLoanWizard
	createCatSourceTransferDialog
)

// createCatSurface is the inline create-category sub-dialog and a record of
// where it was opened from. The zero value is closed.
type createCatSurface struct {
	modalSurface
	origin createCatOrigin
}

func (s *createCatSurface) IsVisible() bool { return s != nil && s.dlg.IsVisible() }

// open records where the divert came from and builds the sub-dialog over it.
// name and parent seed the fields from the typed query the originating combo
// gave up; parents is the Parent combo's option list; defaultType preselects
// the Type radio. Hiding the originating surface is the opener's job, before
// or after this call; open only records and builds.
func (s *createCatSurface) open(origin createCatOrigin, name, parent string, parents []string, defaultType category.Type) {
	s.origin = origin
	s.dlg = buildCreateCategoryDialog(name, parent, parents, defaultType)
}

// source reports which surface the open sub-dialog was diverted from, or
// createCatSourceNone when it is closed.
func (s *createCatSurface) source() createCategorySource { return s.origin.surface }

// openedFrom is the full origin: the surface and, where it has more than one
// category field, which one. The router hands the positional part back to the
// originating surface's applier.
func (s *createCatSurface) openedFrom() createCatOrigin { return s.origin }

// handleKey gives the dialog the key and reports what it wants done about it.
// An unbuilt surface asks for nothing.
func (s *createCatSurface) handleKey(msg tea.KeyPressMsg) dialog.DialogAction {
	if s.dlg == nil {
		return dialog.DialogActionNone
	}
	return s.dlg.HandleKey(msg)
}

// submit validates the sub-dialog and returns the command that emits the
// createCategoryRequestMsg the router consumes, tagged with file. parents is
// the same list the Parent combo was built over, so a typed parent resolves
// against it. A nil command means validation failed: the sub-dialog stays
// open with inline errors set.
func (s *createCatSurface) submit(parents []string, file fileOf) tea.Cmd {
	if s.dlg == nil {
		return nil
	}
	return submitCreateCategoryDialog(s.dlg, parents, file)
}

// close clears the surface. The closed state is the idle origin rather than
// the bare zero value, because the positional handles use -1 for "none" and 0
// would name a real row or field; IsVisible reads false either way.
func (s *createCatSurface) close() { *s = createCatSurface{origin: newCreateCatOrigin()} }

// createCatOrigin says which surface diverted into the sub-dialog and, where
// that surface has more than one category field, which one. Exactly one of
// the positional fields is live at a time, chosen by surface; the others keep
// their idle values (-1 for the indexes, nil for the line).
type createCatOrigin struct {
	surface createCategorySource
	// splitRow is the split-editor row (the split editor's, or a line of the
	// multi-line schedule preview's) whose Category combo activated
	// [+ Add new category…]. -1 when no split-sourced sub-dialog is in flight.
	splitRow int
	// line is the paycheck-wizard line whose select field activated
	// [+ Add new category…]. nil when no paycheck-sourced sub-dialog is in flight.
	line *PaycheckLine
	// loanField is the loan-wizard dialog field index (interest or an escrow
	// category combo) that activated [+ Add new category…]. -1 when no
	// loan-sourced sub-dialog is in flight.
	loanField int
}

// newCreateCatOrigin is the idle origin: no surface, both indexes at -1.
func newCreateCatOrigin() createCatOrigin {
	return createCatOrigin{surface: createCatSourceNone, splitRow: -1, loanField: -1}
}

// originFrom is the idle origin with the surface set: what every opener starts
// from, adding its own positional handle when it has one.
func originFrom(src createCategorySource) createCatOrigin {
	o := newCreateCatOrigin()
	o.surface = src
	return o
}

// createCategoryRequest captures the user's intent to create a new category.
// ParentName == "" means the new category is top-level. NewParent reports
// whether ParentName names a parent that does not yet exist (and therefore
// must be created before the child).
type createCategoryRequest struct {
	Name       string
	ParentName string
	NewParent  bool
	Type       category.Type
}

// createCategoryRequestMsg is emitted when the create-category dialog is
// submitted with valid input. Consumers create the parent (when NewParent is
// true) and then the child via category.Service.Create. It is tagged with the
// file of the sub-dialog: a File > Open closes the sub-dialog and says that
// nothing changed, so the request of the file it left must not create the
// category in the new file (see fileOf).
type createCategoryRequestMsg struct {
	request createCategoryRequest
	fileOf
}

// buildCreateCategoryDialog constructs the inline create-category sub-dialog
// reachable from the category combo's [+ Add new category…] action row.
//
// Fields: Name (text, required), Parent (combo over "(top-level)" plus any
// existingParents), Type (radio: Expense, Income). The name and parent
// arguments seed the corresponding fields; pass the parts of the typed-but-
// uncommitted query from the parent transaction dialog so the user doesn't
// retype them.
//
// When parent matches an existingParents entry case-insensitively, the
// Parent combo's SelectedIndex resolves to it. When parent is non-empty but
// not in existingParents, it is seeded as the combo's Query (the new-parent
// path) so submission flags NewParent=true.
//
// defaultType controls the initial selection of the Type radio: TypeIncome
// preselects "Income" (index 1); anything else preselects "Expense" (index 0).
// Callers pass a context-aware default — the amount-bearing surfaces infer
// it from the typed amount via inferCategoryTypeFromAmount; the Paycheck
// Wizard picks per the originating section.
//
// Focus starts on Name when name is empty; on Parent when name is filled
// but parent is empty; on Type when both are filled.
func buildCreateCategoryDialog(name, parent string, existingParents []string, defaultType category.Type) *dialog.Dialog {
	d := dialog.NewDialog("New Category")

	nameField := d.AddTextField("Name", name, "Category name", 0)
	nameField.Required = true

	parentOptions := append([]string{"(top-level)"}, existingParents...)
	parentField := d.AddComboField("Parent", parentOptions, 0)

	if parent != "" {
		matchedIdx := -1
		for i, p := range existingParents {
			if strings.EqualFold(p, parent) {
				matchedIdx = i + 1 // +1 for the "(top-level)" sentinel
				break
			}
		}
		if matchedIdx > 0 {
			parentField.SelectIndex(matchedIdx)
		} else {
			parentField.Query = parent
		}
	}

	typeIdx := 0
	if defaultType == category.TypeIncome {
		typeIdx = 1
	}
	d.AddRadioField("Type", []string{"Expense", "Income"}, typeIdx)

	switch {
	case name == "":
		d.SetFocusIndex(0)
	case parent == "":
		d.SetFocusIndex(1)
	default:
		d.SetFocusIndex(2)
	}

	d.SetVisible(true)
	return d
}

// inferCategoryTypeFromAmount returns the default category Type to seed the
// create-category sub-dialog with, based on the typed amount on the
// originating row/dialog. A parseable strictly-positive value indicates
// Income; anything else (empty, zero, negative, unparseable) indicates
// Expense. It reads the amount with parseAmountInput, so it accepts the same
// formats (a "$", one "+"/"-" sign).
//
// This drives the four amount-bearing surfaces (Transaction, Scheduled
// new/edit, Scheduled Preview, Split row); the Paycheck Wizard picks its
// default from the originating section instead.
func inferCategoryTypeFromAmount(s string) category.Type {
	if m, err := parseAmountInput(s); err == nil && m.IsPositive() {
		return category.TypeIncome
	}
	return category.TypeExpense
}

// collectCreateCategoryRequest validates the dialog's input and, on success,
// returns a populated createCategoryRequest. Returns ok=false and sets an
// inline error on the offending field when validation fails.
func collectCreateCategoryRequest(d *dialog.Dialog, existingParents []string) (createCategoryRequest, bool) {
	fields := d.Fields()
	if len(fields) < 3 {
		return createCategoryRequest{}, false
	}
	d.ClearErrors()

	name := strings.TrimSpace(fields[0].Value)
	if name == "" {
		fields[0].Error = "Name is required"
		return createCategoryRequest{}, false
	}
	// The service refuses the separator too; the check here keeps the dialog
	// open with the error on its field.
	if category.CheckNewName(name) != nil {
		fields[0].Error = fmt.Sprintf("Name must not contain %q", category.PathSeparator)
		return createCategoryRequest{}, false
	}

	parentName, newParent := readParentCombo(fields[1], existingParents)
	if newParent && category.CheckNewName(parentName) != nil {
		fields[1].Error = fmt.Sprintf("A new parent's name must not contain %q", category.PathSeparator)
		return createCategoryRequest{}, false
	}

	catType := category.TypeExpense
	if fields[2].SelectedIndex == 1 {
		catType = category.TypeIncome
	}

	return createCategoryRequest{
		Name:       name,
		ParentName: parentName,
		NewParent:  newParent,
		Type:       catType,
	}, true
}

// readParentCombo reads the parent name out of the Parent combo field. Any
// non-empty Query (typed but not committed) takes precedence: if it
// case-insensitively matches an existing parent, that existing parent is
// returned; otherwise it's flagged as a new top-level to create. When Query
// is empty, SelectedIndex is consulted — index 0 is "(top-level)" (no
// parent), index n>0 maps to existingParents[n-1].
func readParentCombo(f *dialog.Field, existingParents []string) (name string, newParent bool) {
	q := strings.TrimSpace(f.Query)
	if q != "" {
		for _, p := range existingParents {
			if strings.EqualFold(p, q) {
				return p, false
			}
		}
		return q, true
	}
	if f.SelectedIndex <= 0 || f.SelectedIndex-1 >= len(existingParents) {
		return "", false
	}
	return existingParents[f.SelectedIndex-1], false
}

// submitCreateCategoryDialog returns a tea.Cmd that emits a
// createCategoryRequestMsg, tagged with file, when the dialog input is valid,
// or nil when validation fails (errors are set inline on the offending
// fields).
func submitCreateCategoryDialog(d *dialog.Dialog, existingParents []string, file fileOf) tea.Cmd {
	req, ok := collectCreateCategoryRequest(d, existingParents)
	if !ok {
		return nil
	}
	return func() tea.Msg {
		return createCategoryRequestMsg{request: req, fileOf: file}
	}
}

// persistCategory creates the requested category (and its parent, when
// req.NewParent is true) using the App's category service and returns the new
// leaf category. Pure persistence — no UI side effects, no dialog mutations.
// The returned category's Type follows the request, except in the existing-
// parent path where the child inherits the parent's Type (matches the prior
// behavior of applyCreatedCategory).
func (a *App) persistCategory(req createCategoryRequest) (*category.Category, error) {
	if a.services.Category == nil {
		return nil, fmt.Errorf("category service unavailable")
	}

	catType := req.Type
	var parentID types.ID
	if req.ParentName != "" {
		if req.NewParent {
			parent := category.NewCategory(req.ParentName, catType)
			if err := a.services.Category.Create(context.TODO(), parent); err != nil {
				return nil, fmt.Errorf("create parent: %w", err)
			}
			parentID = parent.ID
		} else {
			existing, err := a.services.Category.GetByName(context.TODO(), req.ParentName, nil)
			if err != nil {
				return nil, fmt.Errorf("lookup parent: %w", err)
			}
			parentID = existing.ID
			catType = existing.Type
		}
	}

	var newCat *category.Category
	if parentID == types.NilID {
		newCat = category.NewCategory(req.Name, catType)
	} else {
		newCat = category.NewSubcategory(req.Name, parentID, catType)
	}
	if err := a.services.Category.Create(context.TODO(), newCat); err != nil {
		return nil, fmt.Errorf("create category: %w", err)
	}
	return newCat, nil
}

// applyCreatedCategory is the router for the createCategoryRequestMsg path. It
// persists the requested category and dispatches to the per-surface applier
// matching the sub-dialog's recorded source so the new category lands back in
// the originating field of whichever transaction-entry surface opened it. Each
// applier closes the sub-dialog once it has applied.
func (a *App) applyCreatedCategory(req createCategoryRequest) error {
	newCat, err := a.persistCategory(req)
	if err != nil {
		return err
	}

	cats, err := a.services.Category.List(context.TODO())
	if err != nil {
		return fmt.Errorf("reload categories: %w", err)
	}

	switch a.createCat.source() {
	case createCatSourceTxnDialog:
		a.applyCreatedCategoryToTxn(newCat, cats)
	case createCatSourceSchedDialog:
		a.applyCreatedCategoryToSched(newCat, cats)
	case createCatSourceSchedTransferDialog:
		a.applyCreatedCategoryToSchedTransfer(newCat, cats)
	case createCatSourceSchedPreview:
		a.applyCreatedCategoryToSchedPreview(newCat, cats)
	case createCatSourceSchedPreviewSplit:
		a.applyCreatedCategoryToSchedPreviewSplit(newCat, cats)
	case createCatSourceSplitDialog:
		a.applyCreatedCategoryToSplit(newCat, cats)
	case createCatSourcePaycheckWizard:
		a.applyCreatedCategoryToPaycheck(newCat, cats)
	case createCatSourceLoanWizard:
		a.applyCreatedCategoryToLoan(newCat, cats)
	case createCatSourceTransferDialog:
		a.applyCreatedCategoryToTransfer(newCat, cats)
	default:
		// No source recorded — surface plumbing not wired (or the source
		// enum was reset before the router fired). Close the sub-dialog
		// so the user isn't stuck on an inert overlay.
		a.createCat.close()
	}
	return nil
}

// handleCreateCatDialogKey routes key events to the create-category
// sub-dialog. Esc closes the sub-dialog and re-shows the transaction dialog
// with all field state preserved. Submit produces the
// createCategoryRequestMsg that the App.Update path consumes.
func (a *App) handleCreateCatDialogKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	return a.createCatDialogAction(a.createCat.handleKey(msg))
}

// createCatDialogAction dispatches a DialogAction for the create cat dialog, from either input path.
func (a *App) createCatDialogAction(action dialog.DialogAction) (tea.Model, tea.Cmd) {
	switch action {
	case dialog.DialogActionSubmit:
		return a.submitCreateCatDialog()
	case dialog.DialogActionCancel:
		a.cancelCreateCatDialog()
		return a, nil
	}
	return a, nil
}

// cancelCreateCatDialog closes the sub-dialog and re-shows whichever
// originating transaction-entry surface is current. All originating-dialog
// field state is preserved (the dialog was hidden, not destroyed). Focus is
// left wherever it was (Category field). The createCatSource discriminator
// is reset so a future open from a different surface starts in a clean
// state.
func (a *App) cancelCreateCatDialog() {
	origin := a.createCat.openedFrom()
	a.createCat.close()
	switch origin.surface {
	case createCatSourceTxnDialog:
		if a.txn.dlg != nil {
			a.txn.dlg.SetVisible(true)
		}
	case createCatSourceSchedDialog, createCatSourceSchedTransferDialog:
		if a.sched.dlg != nil {
			a.sched.dlg.SetVisible(true)
		}
	case createCatSourceSchedPreview, createCatSourceSchedPreviewSplit:
		if a.schedPreviewDialog != nil {
			if header := a.schedPreviewDialog.HeaderDialog(); header != nil {
				header.SetVisible(true)
			}
		}
	case createCatSourceSplitDialog:
		a.split.reshow()
	case createCatSourcePaycheckWizard:
		a.paycheck.reshow()
	case createCatSourceLoanWizard:
		a.loan.reshow()
	case createCatSourceTransferDialog:
		a.transfer.reshow()
	}
}

// submitCreateCatDialog validates the sub-dialog and, on success, returns a
// command that emits a createCategoryRequestMsg the App.Update path consumes
// to persist the category and reopen the transaction dialog. Validation
// failures keep the sub-dialog open with inline errors set.
func (a *App) submitCreateCatDialog() (tea.Model, tea.Cmd) {
	return a, a.createCat.submit(a.parentsForCreateCatDialog(), a.fileOfOpen())
}

// parentsForCreateCatDialog returns the existing top-level parent names for
// the open sub-dialog's Parent combo, drawn from the surface it was opened
// from.
func (a *App) parentsForCreateCatDialog() []string {
	return a.createCatParentsFor(a.createCat.source())
}

// createCatParentsFor returns the existing top-level parent names that the
// create-category sub-dialog's Parent combo should offer when opened from src.
// The list comes from the surface's own loaded categories where it has them;
// for surfaces that don't cache categories (e.g. the schedule preview dialog)
// it falls back to a live category list. The dialog-backed openers call it
// before open, so the combo is built over the same list submit resolves
// against; the transfer opener takes its list from the transfer surface, which
// is the same source without the live fallback.
func (a *App) createCatParentsFor(src createCategorySource) []string {
	switch src {
	case createCatSourceTxnDialog:
		if a.txn.data != nil {
			return topLevelParentNames(a.txn.data.categories)
		}
	case createCatSourceTransferDialog:
		if names, ok := a.transfer.parentCategoryNames(); ok {
			return names
		}
	}
	if a.services.Category != nil {
		if cats, err := a.services.Category.List(context.TODO()); err == nil {
			return topLevelParentNames(cats)
		}
	}
	return nil
}
