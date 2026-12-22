package tui

import (
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

func TestBuildSpinOffDialog_NewDialog(t *testing.T) {
	options := []string{"AAPL - Apple Inc.", "MSFT - Microsoft Corp."}
	ids := []types.ID{types.NewID(), types.NewID()}

	d := buildSpinOffDialog(options, ids, nil)

	if d == nil {
		t.Fatal("dialog should not be nil")
	}
	if !d.IsVisible() {
		t.Error("dialog should be visible")
	}
	if d.Title() != "Spin-Off" {
		t.Errorf("title = %q, want %q", d.Title(), "Spin-Off")
	}

	fields := d.Fields()
	if len(fields) != 6 {
		t.Fatalf("expected 6 fields, got %d", len(fields))
	}

	// dialog.Field 0: Parent Security (typeahead combo)
	if fields[0].Type != dialog.FieldCombo {
		t.Errorf("field 0 type = %d, want dialog.FieldCombo (%d)", fields[0].Type, dialog.FieldCombo)
	}
	if fields[0].Label != "Parent Security" {
		t.Errorf("field 0 label = %q, want %q", fields[0].Label, "Parent Security")
	}
	if len(fields[0].Options) != 2 {
		t.Errorf("expected 2 parent options, got %d", len(fields[0].Options))
	}
	if fields[0].SelectedIndex != 0 {
		t.Errorf("default parent index = %d, want 0", fields[0].SelectedIndex)
	}

	// dialog.Field 1: Spin-Off Security (typeahead combo)
	if fields[1].Type != dialog.FieldCombo {
		t.Errorf("field 1 type = %d, want dialog.FieldCombo (%d)", fields[1].Type, dialog.FieldCombo)
	}
	if fields[1].Label != "Spin-Off Security" {
		t.Errorf("field 1 label = %q, want %q", fields[1].Label, "Spin-Off Security")
	}
	if len(fields[1].Options) != 2 {
		t.Errorf("expected 2 spin-off options, got %d", len(fields[1].Options))
	}

	// dialog.Field 2: Date (masked, required, default today)
	if fields[2].Type != dialog.FieldDate {
		t.Errorf("field 2 type = %d, want dialog.FieldDate (%d)", fields[2].Type, dialog.FieldDate)
	}
	if fields[2].Label != "Date" {
		t.Errorf("field 2 label = %q, want %q", fields[2].Label, "Date")
	}
	if !fields[2].Required {
		t.Error("date field should be required")
	}
	today := time.Now().Format("01/02/2006")
	if fields[2].Value != today {
		t.Errorf("date default = %q, want %q", fields[2].Value, today)
	}

	// dialog.Field 3: Resulting Shares (text, required)
	if fields[3].Type != dialog.FieldText {
		t.Errorf("field 3 type = %d, want dialog.FieldText (%d)", fields[3].Type, dialog.FieldText)
	}
	if fields[3].Label != "Resulting Shares" {
		t.Errorf("field 3 label = %q, want %q", fields[3].Label, "Resulting Shares")
	}
	if !fields[3].Required {
		t.Error("resulting shares field should be required")
	}
	if fields[3].Value != "" {
		t.Errorf("resulting shares default = %q, want empty", fields[3].Value)
	}
	if fields[3].Placeholder != "227" {
		t.Errorf("resulting shares placeholder = %q, want %q", fields[3].Placeholder, "227")
	}

	// dialog.Field 4: Parent Allocation % (text, required)
	if fields[4].Type != dialog.FieldText {
		t.Errorf("field 4 type = %d, want dialog.FieldText (%d)", fields[4].Type, dialog.FieldText)
	}
	if fields[4].Label != "Parent Allocation %" {
		t.Errorf("field 4 label = %q, want %q", fields[4].Label, "Parent Allocation %")
	}
	if !fields[4].Required {
		t.Error("parent allocation field should be required")
	}
	if fields[4].Value != "" {
		t.Errorf("parent allocation default = %q, want empty", fields[4].Value)
	}
	if fields[4].Placeholder != "80" {
		t.Errorf("parent allocation placeholder = %q, want %q", fields[4].Placeholder, "80")
	}

	// dialog.Field 5: Spin-Off Price (text, required)
	if fields[5].Type != dialog.FieldText {
		t.Errorf("field 5 type = %d, want dialog.FieldText (%d)", fields[5].Type, dialog.FieldText)
	}
	if fields[5].Label != "Spin-Off Price" {
		t.Errorf("field 5 label = %q, want %q", fields[5].Label, "Spin-Off Price")
	}
	if !fields[5].Required {
		t.Error("spin-off price field should be required")
	}
	if fields[5].Value != "" {
		t.Errorf("spin-off price default = %q, want empty", fields[5].Value)
	}
	if fields[5].Placeholder != "25.00" {
		t.Errorf("spin-off price placeholder = %q, want %q", fields[5].Placeholder, "25.00")
	}

	// Buttons
	buttons := d.Buttons()
	if len(buttons) != 3 {
		t.Fatalf("expected 3 buttons, got %d", len(buttons))
	}
	if buttons[0].Label != "Execute" {
		t.Errorf("button 0 = %q, want Execute", buttons[0].Label)
	}
	if !buttons[0].Primary {
		t.Error("Execute button should be primary")
	}
	if buttons[1].Label != "Lookup" {
		t.Errorf("button 1 = %q, want Lookup", buttons[1].Label)
	}
	if buttons[1].Action != dialog.DialogActionAlternate {
		t.Error("Lookup button should map to DialogActionAlternate")
	}
	if buttons[2].Label != "Cancel" {
		t.Errorf("button 2 = %q, want Cancel", buttons[2].Label)
	}
}

func TestBuildSpinOffDialog_PreSelectedParent(t *testing.T) {
	id1 := types.NewID()
	id2 := types.NewID()
	options := []string{"AAPL - Apple Inc.", "MSFT - Microsoft Corp."}
	ids := []types.ID{id1, id2}

	d := buildSpinOffDialog(options, ids, &id2)

	fields := d.Fields()
	if fields[0].SelectedIndex != 1 {
		t.Errorf("parent selected index = %d, want 1 (MSFT)", fields[0].SelectedIndex)
	}
	// Spin-off security should default to 0
	if fields[1].SelectedIndex != 0 {
		t.Errorf("spin-off selected index = %d, want 0", fields[1].SelectedIndex)
	}
}

func TestBuildSpinOffDialog_PreSelectedNotFound(t *testing.T) {
	id1 := types.NewID()
	unknownID := types.NewID()
	options := []string{"AAPL - Apple Inc."}
	ids := []types.ID{id1}

	d := buildSpinOffDialog(options, ids, &unknownID)

	fields := d.Fields()
	if fields[0].SelectedIndex != 0 {
		t.Errorf("parent selected index = %d, want 0 (fallback)", fields[0].SelectedIndex)
	}
}

func TestBuildSpinOffDialog_EmptySecurities(t *testing.T) {
	d := buildSpinOffDialog([]string{}, []types.ID{}, nil)

	if d == nil {
		t.Fatal("dialog should not be nil even with no securities")
	}
	fields := d.Fields()
	if len(fields[0].Options) != 0 {
		t.Errorf("expected 0 parent options, got %d", len(fields[0].Options))
	}
	if len(fields[1].Options) != 0 {
		t.Errorf("expected 0 spin-off options, got %d", len(fields[1].Options))
	}
}

func TestSubmitSpinOffDialog_ValidationErrors_AllEmpty(t *testing.T) {
	secIDs := []types.ID{types.NewID(), types.NewID()}

	app := &App{
		spinOff: spinOffSurface{modalSurface: modalSurface{dlg: buildSpinOffDialog(
			[]string{"AAPL - Apple Inc.", "MSFT - Microsoft Corp."},
			secIDs, nil,
		)},

			data: &spinOffDialogData{
				securities: []*security.Security{},
			},
			securityIDs: secIDs},
	}

	// Set invalid values
	fields := app.spinOff.dlg.Fields()
	fields[1].SelectedIndex = 1 // different target so no same-security error
	fields[2].Value = "not-a-date"
	fields[3].Value = ""
	fields[4].Value = ""
	fields[5].Value = ""

	model, cmd := app.submitSpinOffDialog()
	updatedApp := model.(*App)

	if updatedApp.spinOff.dlg == nil {
		t.Error("dialog should remain open on validation errors")
	}
	if cmd != nil {
		t.Error("should not return command on validation errors")
	}

	fields = updatedApp.spinOff.dlg.Fields()
	if fields[2].Error == "" {
		t.Error("date field should have error")
	}
	if fields[3].Error == "" {
		t.Error("share ratio field should have error")
	}
	if fields[4].Error == "" {
		t.Error("parent allocation field should have error")
	}
	if fields[5].Error == "" {
		t.Error("spin-off price field should have error")
	}
}

func TestSubmitSpinOffDialog_SameParentAndSpinOff(t *testing.T) {
	secID := types.NewID()
	secIDs := []types.ID{secID}

	app := &App{
		spinOff: spinOffSurface{modalSurface: modalSurface{dlg: buildSpinOffDialog(
			[]string{"AAPL - Apple Inc."},
			secIDs, nil,
		)},

			data: &spinOffDialogData{
				securities: []*security.Security{},
			},
			securityIDs: secIDs},
	}

	fields := app.spinOff.dlg.Fields()
	fields[0].SelectedIndex = 0 // parent = AAPL
	fields[1].SelectedIndex = 0 // spin-off = AAPL (same!)
	fields[2].Value = "03/15/2024"
	fields[3].Value = "0.5"
	fields[4].Value = "80"
	fields[5].Value = "25.00"

	model, cmd := app.submitSpinOffDialog()
	updatedApp := model.(*App)

	if updatedApp.spinOff.dlg == nil {
		t.Error("dialog should remain open when parent == spin-off")
	}
	if cmd != nil {
		t.Error("should not return command on validation errors")
	}

	fields = updatedApp.spinOff.dlg.Fields()
	if fields[1].Error == "" {
		t.Error("spin-off field should have error when same as parent")
	}
}

func TestSubmitSpinOffDialog_InvalidShareRatio(t *testing.T) {
	secIDs := []types.ID{types.NewID(), types.NewID()}

	app := &App{
		spinOff: spinOffSurface{modalSurface: modalSurface{dlg: buildSpinOffDialog(
			[]string{"AAPL - Apple Inc.", "MSFT - Microsoft Corp."},
			secIDs, nil,
		)},

			data: &spinOffDialogData{
				securities: []*security.Security{},
			},
			securityIDs: secIDs},
	}

	fields := app.spinOff.dlg.Fields()
	fields[1].SelectedIndex = 1
	fields[2].Value = "03/15/2024"
	fields[3].Value = "abc" // not a number
	fields[4].Value = "80"
	fields[5].Value = "25.00"

	model, cmd := app.submitSpinOffDialog()
	updatedApp := model.(*App)

	if updatedApp.spinOff.dlg == nil {
		t.Error("dialog should remain open on invalid share ratio")
	}
	if cmd != nil {
		t.Error("should not return command on validation errors")
	}

	fields = updatedApp.spinOff.dlg.Fields()
	if fields[3].Error == "" {
		t.Error("share ratio field should have error for invalid format")
	}
}

func TestSubmitSpinOffDialog_ZeroShareRatio(t *testing.T) {
	secIDs := []types.ID{types.NewID(), types.NewID()}

	app := &App{
		spinOff: spinOffSurface{modalSurface: modalSurface{dlg: buildSpinOffDialog(
			[]string{"AAPL - Apple Inc.", "MSFT - Microsoft Corp."},
			secIDs, nil,
		)},

			data: &spinOffDialogData{
				securities: []*security.Security{},
			},
			securityIDs: secIDs},
	}

	fields := app.spinOff.dlg.Fields()
	fields[1].SelectedIndex = 1
	fields[2].Value = "03/15/2024"
	fields[3].Value = "0" // zero
	fields[4].Value = "80"
	fields[5].Value = "25.00"

	model, cmd := app.submitSpinOffDialog()
	updatedApp := model.(*App)

	if updatedApp.spinOff.dlg == nil {
		t.Error("dialog should remain open on zero share ratio")
	}
	if cmd != nil {
		t.Error("should not return command on validation errors")
	}

	fields = updatedApp.spinOff.dlg.Fields()
	if fields[3].Error == "" {
		t.Error("share ratio field should have error for zero value")
	}
}

func TestSubmitSpinOffDialog_NegativeShareRatio(t *testing.T) {
	secIDs := []types.ID{types.NewID(), types.NewID()}

	app := &App{
		spinOff: spinOffSurface{modalSurface: modalSurface{dlg: buildSpinOffDialog(
			[]string{"AAPL - Apple Inc.", "MSFT - Microsoft Corp."},
			secIDs, nil,
		)},

			data: &spinOffDialogData{
				securities: []*security.Security{},
			},
			securityIDs: secIDs},
	}

	fields := app.spinOff.dlg.Fields()
	fields[1].SelectedIndex = 1
	fields[2].Value = "03/15/2024"
	fields[3].Value = "-0.5" // negative
	fields[4].Value = "80"
	fields[5].Value = "25.00"

	model, cmd := app.submitSpinOffDialog()
	updatedApp := model.(*App)

	if updatedApp.spinOff.dlg == nil {
		t.Error("dialog should remain open on negative share ratio")
	}
	if cmd != nil {
		t.Error("should not return command on validation errors")
	}

	fields = updatedApp.spinOff.dlg.Fields()
	if fields[3].Error == "" {
		t.Error("share ratio field should have error for negative value")
	}
}

func TestSubmitSpinOffDialog_InvalidParentAllocation(t *testing.T) {
	secIDs := []types.ID{types.NewID(), types.NewID()}

	app := &App{
		spinOff: spinOffSurface{modalSurface: modalSurface{dlg: buildSpinOffDialog(
			[]string{"AAPL - Apple Inc.", "MSFT - Microsoft Corp."},
			secIDs, nil,
		)},

			data: &spinOffDialogData{
				securities: []*security.Security{},
			},
			securityIDs: secIDs},
	}

	fields := app.spinOff.dlg.Fields()
	fields[1].SelectedIndex = 1
	fields[2].Value = "03/15/2024"
	fields[3].Value = "0.5"
	fields[4].Value = "abc" // not a number
	fields[5].Value = "25.00"

	model, cmd := app.submitSpinOffDialog()
	updatedApp := model.(*App)

	if updatedApp.spinOff.dlg == nil {
		t.Error("dialog should remain open on invalid allocation")
	}
	if cmd != nil {
		t.Error("should not return command on validation errors")
	}

	fields = updatedApp.spinOff.dlg.Fields()
	if fields[4].Error == "" {
		t.Error("parent allocation field should have error for invalid format")
	}
}

func TestSubmitSpinOffDialog_ParentAllocationZero(t *testing.T) {
	secIDs := []types.ID{types.NewID(), types.NewID()}

	app := &App{
		spinOff: spinOffSurface{modalSurface: modalSurface{dlg: buildSpinOffDialog(
			[]string{"AAPL - Apple Inc.", "MSFT - Microsoft Corp."},
			secIDs, nil,
		)},

			data: &spinOffDialogData{
				securities: []*security.Security{},
			},
			securityIDs: secIDs},
	}

	fields := app.spinOff.dlg.Fields()
	fields[1].SelectedIndex = 1
	fields[2].Value = "03/15/2024"
	fields[3].Value = "0.5"
	fields[4].Value = "0" // zero
	fields[5].Value = "25.00"

	model, cmd := app.submitSpinOffDialog()
	updatedApp := model.(*App)

	if updatedApp.spinOff.dlg == nil {
		t.Error("dialog should remain open on zero allocation")
	}
	if cmd != nil {
		t.Error("should not return command on validation errors")
	}

	fields = updatedApp.spinOff.dlg.Fields()
	if fields[4].Error == "" {
		t.Error("parent allocation field should have error for zero value")
	}
}

func TestSubmitSpinOffDialog_ParentAllocation100(t *testing.T) {
	secIDs := []types.ID{types.NewID(), types.NewID()}

	app := &App{
		spinOff: spinOffSurface{modalSurface: modalSurface{dlg: buildSpinOffDialog(
			[]string{"AAPL - Apple Inc.", "MSFT - Microsoft Corp."},
			secIDs, nil,
		)},

			data: &spinOffDialogData{
				securities: []*security.Security{},
			},
			securityIDs: secIDs},
	}

	fields := app.spinOff.dlg.Fields()
	fields[1].SelectedIndex = 1
	fields[2].Value = "03/15/2024"
	fields[3].Value = "0.5"
	fields[4].Value = "100" // 100% means nothing for spin-off
	fields[5].Value = "25.00"

	model, cmd := app.submitSpinOffDialog()
	updatedApp := model.(*App)

	if updatedApp.spinOff.dlg == nil {
		t.Error("dialog should remain open on 100% allocation")
	}
	if cmd != nil {
		t.Error("should not return command on validation errors")
	}

	fields = updatedApp.spinOff.dlg.Fields()
	if fields[4].Error == "" {
		t.Error("parent allocation field should have error for 100% value")
	}
}

func TestSubmitSpinOffDialog_ParentAllocationOver100(t *testing.T) {
	secIDs := []types.ID{types.NewID(), types.NewID()}

	app := &App{
		spinOff: spinOffSurface{modalSurface: modalSurface{dlg: buildSpinOffDialog(
			[]string{"AAPL - Apple Inc.", "MSFT - Microsoft Corp."},
			secIDs, nil,
		)},

			data: &spinOffDialogData{
				securities: []*security.Security{},
			},
			securityIDs: secIDs},
	}

	fields := app.spinOff.dlg.Fields()
	fields[1].SelectedIndex = 1
	fields[2].Value = "03/15/2024"
	fields[3].Value = "0.5"
	fields[4].Value = "150" // over 100%
	fields[5].Value = "25.00"

	model, cmd := app.submitSpinOffDialog()
	updatedApp := model.(*App)

	if updatedApp.spinOff.dlg == nil {
		t.Error("dialog should remain open on >100% allocation")
	}
	if cmd != nil {
		t.Error("should not return command on validation errors")
	}

	fields = updatedApp.spinOff.dlg.Fields()
	if fields[4].Error == "" {
		t.Error("parent allocation field should have error for >100% value")
	}
}

func TestSubmitSpinOffDialog_InvalidSpinOffPrice(t *testing.T) {
	secIDs := []types.ID{types.NewID(), types.NewID()}

	app := &App{
		spinOff: spinOffSurface{modalSurface: modalSurface{dlg: buildSpinOffDialog(
			[]string{"AAPL - Apple Inc.", "MSFT - Microsoft Corp."},
			secIDs, nil,
		)},

			data: &spinOffDialogData{
				securities: []*security.Security{},
			},
			securityIDs: secIDs},
	}

	fields := app.spinOff.dlg.Fields()
	fields[1].SelectedIndex = 1
	fields[2].Value = "03/15/2024"
	fields[3].Value = "0.5"
	fields[4].Value = "80"
	fields[5].Value = "abc" // not a number

	model, cmd := app.submitSpinOffDialog()
	updatedApp := model.(*App)

	if updatedApp.spinOff.dlg == nil {
		t.Error("dialog should remain open on invalid price")
	}
	if cmd != nil {
		t.Error("should not return command on validation errors")
	}

	fields = updatedApp.spinOff.dlg.Fields()
	if fields[5].Error == "" {
		t.Error("spin-off price field should have error for invalid format")
	}
}

func TestSubmitSpinOffDialog_ZeroSpinOffPrice(t *testing.T) {
	secIDs := []types.ID{types.NewID(), types.NewID()}

	app := &App{
		spinOff: spinOffSurface{modalSurface: modalSurface{dlg: buildSpinOffDialog(
			[]string{"AAPL - Apple Inc.", "MSFT - Microsoft Corp."},
			secIDs, nil,
		)},

			data: &spinOffDialogData{
				securities: []*security.Security{},
			},
			securityIDs: secIDs},
	}

	fields := app.spinOff.dlg.Fields()
	fields[1].SelectedIndex = 1
	fields[2].Value = "03/15/2024"
	fields[3].Value = "0.5"
	fields[4].Value = "80"
	fields[5].Value = "0" // zero price

	model, cmd := app.submitSpinOffDialog()
	updatedApp := model.(*App)

	if updatedApp.spinOff.dlg == nil {
		t.Error("dialog should remain open on zero price")
	}
	if cmd != nil {
		t.Error("should not return command on validation errors")
	}

	fields = updatedApp.spinOff.dlg.Fields()
	if fields[5].Error == "" {
		t.Error("spin-off price field should have error for zero value")
	}
}

func TestSubmitSpinOffDialog_NegativeSpinOffPrice(t *testing.T) {
	secIDs := []types.ID{types.NewID(), types.NewID()}

	app := &App{
		spinOff: spinOffSurface{modalSurface: modalSurface{dlg: buildSpinOffDialog(
			[]string{"AAPL - Apple Inc.", "MSFT - Microsoft Corp."},
			secIDs, nil,
		)},

			data: &spinOffDialogData{
				securities: []*security.Security{},
			},
			securityIDs: secIDs},
	}

	fields := app.spinOff.dlg.Fields()
	fields[1].SelectedIndex = 1
	fields[2].Value = "03/15/2024"
	fields[3].Value = "0.5"
	fields[4].Value = "80"
	fields[5].Value = "-10.00" // negative

	model, cmd := app.submitSpinOffDialog()
	updatedApp := model.(*App)

	if updatedApp.spinOff.dlg == nil {
		t.Error("dialog should remain open on negative price")
	}
	if cmd != nil {
		t.Error("should not return command on validation errors")
	}

	fields = updatedApp.spinOff.dlg.Fields()
	if fields[5].Error == "" {
		t.Error("spin-off price field should have error for negative value")
	}
}

func TestSubmitSpinOffDialog_NoSecurities(t *testing.T) {
	app := &App{
		spinOff: spinOffSurface{modalSurface: modalSurface{dlg: buildSpinOffDialog([]string{}, []types.ID{}, nil)},
			data: &spinOffDialogData{
				securities: []*security.Security{},
			},
			securityIDs: []types.ID{}},
	}

	fields := app.spinOff.dlg.Fields()
	fields[2].Value = "03/15/2024"
	fields[3].Value = "0.5"
	fields[4].Value = "80"
	fields[5].Value = "25.00"

	model, _ := app.submitSpinOffDialog()
	updatedApp := model.(*App)

	if updatedApp.spinOff.dlg == nil {
		t.Error("dialog should remain open when no securities available")
	}
	fields = updatedApp.spinOff.dlg.Fields()
	if fields[0].Error == "" {
		t.Error("parent security field should have error when no securities available")
	}
}

func TestSubmitSpinOffDialog_ValidSubmit(t *testing.T) {
	parentID := types.NewID()
	spinOffID := types.NewID()

	app := &App{
		spinOff: spinOffSurface{modalSurface: modalSurface{dlg: buildSpinOffDialog(
			[]string{"AAPL - Apple Inc.", "NEWCO - NewCo Inc."},
			[]types.ID{parentID, spinOffID},
			nil,
		)},

			data: &spinOffDialogData{
				securities: []*security.Security{},
			},
			securityIDs: []types.ID{parentID, spinOffID}},
	}

	fields := app.spinOff.dlg.Fields()
	fields[0].SelectedIndex = 0 // parent = AAPL
	fields[1].SelectedIndex = 1 // spin-off = NEWCO
	fields[2].Value = "06/10/2024"
	fields[3].Value = "0.5"
	fields[4].Value = "80"
	fields[5].Value = "25.00"

	model, cmd := app.submitSpinOffDialog()
	updatedApp := model.(*App)

	if updatedApp.saving.dialog != "spinOff" {
		t.Error("the dialog does not wait for its save")
	}
	if cmd == nil {
		t.Error("should return a command for async execution")
	}
}

func TestSubmitSpinOffDialog_ValidSubmitWithSpaces(t *testing.T) {
	parentID := types.NewID()
	spinOffID := types.NewID()

	app := &App{
		spinOff: spinOffSurface{modalSurface: modalSurface{dlg: buildSpinOffDialog(
			[]string{"AAPL - Apple Inc.", "NEWCO - NewCo Inc."},
			[]types.ID{parentID, spinOffID},
			nil,
		)},

			data: &spinOffDialogData{
				securities: []*security.Security{},
			},
			securityIDs: []types.ID{parentID, spinOffID}},
	}

	fields := app.spinOff.dlg.Fields()
	fields[0].SelectedIndex = 0
	fields[1].SelectedIndex = 1
	fields[2].Value = "06/10/2024"
	fields[3].Value = "  0.5  " // spaces
	fields[4].Value = "  80  "  // spaces
	fields[5].Value = " 25.00 " // spaces

	model, cmd := app.submitSpinOffDialog()
	updatedApp := model.(*App)

	if updatedApp.saving.dialog != "spinOff" {
		t.Error("the dialog does not wait for its save")
	}
	if cmd == nil {
		t.Error("should return command")
	}
}

func TestSubmitSpinOffDialog_InvalidDate(t *testing.T) {
	secIDs := []types.ID{types.NewID(), types.NewID()}

	app := &App{
		spinOff: spinOffSurface{modalSurface: modalSurface{dlg: buildSpinOffDialog(
			[]string{"AAPL - Apple Inc.", "MSFT - Microsoft Corp."},
			secIDs, nil,
		)},

			data: &spinOffDialogData{
				securities: []*security.Security{},
			},
			securityIDs: secIDs},
	}

	fields := app.spinOff.dlg.Fields()
	fields[1].SelectedIndex = 1
	fields[2].Value = "13/45/2024" // invalid date
	fields[3].Value = "0.5"
	fields[4].Value = "80"
	fields[5].Value = "25.00"

	model, cmd := app.submitSpinOffDialog()
	updatedApp := model.(*App)

	if updatedApp.spinOff.dlg == nil {
		t.Error("dialog should remain open on invalid date")
	}
	if cmd != nil {
		t.Error("should not return command on validation errors")
	}

	fields = updatedApp.spinOff.dlg.Fields()
	if fields[2].Error == "" {
		t.Error("date field should have error for invalid date")
	}
}

func TestHandleSpinOffDialogKey_Cancel(t *testing.T) {
	secIDs := []types.ID{types.NewID(), types.NewID()}

	app := &App{
		spinOff: spinOffSurface{modalSurface: modalSurface{dlg: buildSpinOffDialog(
			[]string{"AAPL - Apple Inc.", "MSFT - Microsoft Corp."},
			secIDs, nil,
		)},

			data: &spinOffDialogData{
				securities: []*security.Security{},
			},
			securityIDs: secIDs},
	}

	escKey := tea.KeyPressMsg{Code: tea.KeyEscape}
	model, _ := app.handleSpinOffDialogKey(escKey)
	updatedApp := model.(*App)

	if updatedApp.spinOff.dlg != nil {
		t.Error("dialog should be closed after Escape")
	}
	if updatedApp.spinOff.data != nil {
		t.Error("dialog data should be cleared after cancel")
	}
	if updatedApp.spinOff.securityIDs != nil {
		t.Error("dialog security IDs should be cleared after cancel")
	}
}

func TestHandleSpinOffDialogKey_NilDialog(t *testing.T) {
	app := &App{}

	escKey := tea.KeyPressMsg{Code: tea.KeyEscape}
	model, cmd := app.handleSpinOffDialogKey(escKey)

	if model.(*App) != app {
		t.Error("should return same app when dialog is nil")
	}
	if cmd != nil {
		t.Error("should return nil cmd when dialog is nil")
	}
}

func TestSubmitSpinOffDialog_NilDialog(t *testing.T) {
	app := &App{}

	model, cmd := app.submitSpinOffDialog()

	if model.(*App) != app {
		t.Error("should return same app when dialog is nil")
	}
	if cmd != nil {
		t.Error("should return nil cmd when dialog is nil")
	}
}

func TestCloseSpinOffDialog(t *testing.T) {
	secIDs := []types.ID{types.NewID(), types.NewID()}

	app := &App{
		spinOff: spinOffSurface{modalSurface: modalSurface{dlg: buildSpinOffDialog(
			[]string{"AAPL - Apple Inc.", "MSFT - Microsoft Corp."},
			secIDs, nil,
		)},

			data:        &spinOffDialogData{},
			securityIDs: secIDs},
	}

	app.closeSpinOffDialog()

	if app.spinOff.dlg != nil {
		t.Error("spinOffDialog should be nil after close")
	}
	if app.spinOff.data != nil {
		t.Error("spinOffDialogData should be nil after close")
	}
	if app.spinOff.securityIDs != nil {
		t.Error("spinOffDialogSecurityIDs should be nil after close")
	}
}

func TestSpinOffDialogDataMsg(t *testing.T) {
	sec := security.NewSecurity("AAPL", "Apple Inc.", security.TypeStock)

	data := &spinOffDialogData{
		securities: []*security.Security{sec},
	}

	msg := spinOffDialogDataMsg{data: data}

	if len(msg.data.securities) != 1 {
		t.Errorf("expected 1 security, got %d", len(msg.data.securities))
	}
}

func TestSpinOffDialogSavedMsg(t *testing.T) {
	msg := spinOffDialogSavedMsg{}
	_ = msg
}

func TestSubmitSpinOffDialog_ClearsErrorsBeforeValidation(t *testing.T) {
	secIDs := []types.ID{types.NewID(), types.NewID()}

	app := &App{
		spinOff: spinOffSurface{modalSurface: modalSurface{dlg: buildSpinOffDialog(
			[]string{"AAPL - Apple Inc.", "MSFT - Microsoft Corp."},
			secIDs, nil,
		)},

			data: &spinOffDialogData{
				securities: []*security.Security{},
			},
			securityIDs: secIDs},
	}

	// Set a pre-existing error
	fields := app.spinOff.dlg.Fields()
	fields[0].Error = "old error"
	fields[1].SelectedIndex = 1
	fields[2].Value = "not-a-date"
	fields[3].Value = "0.5"
	fields[4].Value = "80"
	fields[5].Value = "25.00"

	app.submitSpinOffDialog()

	fields = app.spinOff.dlg.Fields()
	// Old error on field 0 should be cleared
	if fields[0].Error != "" {
		t.Errorf("field 0 error should be cleared, got %q", fields[0].Error)
	}
	// Date should have new error
	if fields[2].Error == "" {
		t.Error("date field should have error")
	}
}

func TestHandleSpinOffDialogKey_TabNavigates(t *testing.T) {
	secIDs := []types.ID{types.NewID(), types.NewID()}

	app := &App{
		spinOff: spinOffSurface{modalSurface: modalSurface{dlg: buildSpinOffDialog(
			[]string{"AAPL - Apple Inc.", "MSFT - Microsoft Corp."},
			secIDs, nil,
		)},

			data: &spinOffDialogData{
				securities: []*security.Security{},
			},
			securityIDs: secIDs},
	}

	if app.spinOff.dlg.FocusIndex() != 0 {
		t.Errorf("initial focus = %d, want 0", app.spinOff.dlg.FocusIndex())
	}

	tabKey := tea.KeyPressMsg{Code: tea.KeyTab}
	app.handleSpinOffDialogKey(tabKey)

	if app.spinOff.dlg.FocusIndex() != 1 {
		t.Errorf("focus after tab = %d, want 1", app.spinOff.dlg.FocusIndex())
	}
}

func TestApp_Update_SpinOffDialogSavedMsg(t *testing.T) {
	app := &App{
		statusbar: widget.NewStatusBar(),
	}

	msg := spinOffDialogSavedMsg{}
	_, cmd := app.Update(msg)

	if cmd == nil {
		t.Error("spinOffDialogSavedMsg should return a reload command")
	}
}

func TestSubmitSpinOffDialog_NegativeParentAllocation(t *testing.T) {
	secIDs := []types.ID{types.NewID(), types.NewID()}

	app := &App{
		spinOff: spinOffSurface{modalSurface: modalSurface{dlg: buildSpinOffDialog(
			[]string{"AAPL - Apple Inc.", "MSFT - Microsoft Corp."},
			secIDs, nil,
		)},

			data: &spinOffDialogData{
				securities: []*security.Security{},
			},
			securityIDs: secIDs},
	}

	fields := app.spinOff.dlg.Fields()
	fields[1].SelectedIndex = 1
	fields[2].Value = "03/15/2024"
	fields[3].Value = "0.5"
	fields[4].Value = "-10" // negative
	fields[5].Value = "25.00"

	model, cmd := app.submitSpinOffDialog()
	updatedApp := model.(*App)

	if updatedApp.spinOff.dlg == nil {
		t.Error("dialog should remain open on negative allocation")
	}
	if cmd != nil {
		t.Error("should not return command on validation errors")
	}

	fields = updatedApp.spinOff.dlg.Fields()
	if fields[4].Error == "" {
		t.Error("parent allocation field should have error for negative value")
	}
}
