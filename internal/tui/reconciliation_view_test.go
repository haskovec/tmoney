package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/reconciliation"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/tui/sidebar"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

func TestBuildStartReconciliationDialog(t *testing.T) {
	d := buildStartReconciliationDialog(types.ZeroDate)

	if d == nil {
		t.Fatal("buildStartReconciliationDialog() returned nil")
	}

	fields := d.Fields()
	if len(fields) != 2 {
		t.Fatalf("expected 2 fields, got %d", len(fields))
	}

	if fields[0].Label != "Statement Date" {
		t.Errorf("field[0].Label = %q, want %q", fields[0].Label, "Statement Date")
	}
	if fields[0].Type != dialog.FieldDate {
		t.Errorf("field[0].Type = %v, want dialog.FieldDate", fields[0].Type)
	}
	if !fields[0].Required {
		t.Error("Statement Date field should be required")
	}

	if fields[1].Label != "Statement Balance" {
		t.Errorf("field[1].Label = %q, want %q", fields[1].Label, "Statement Balance")
	}
	if !fields[1].Required {
		t.Error("Statement Balance field should be required")
	}
}

// TestBuildStartReconciliationDialog_SeedsStatementDate verifies that a
// non-zero seed date pre-fills the Statement Date field in MM/DD/YYYY form
// — so reconciling consecutive monthly statements doesn't re-enter the date
// each time.
func TestBuildStartReconciliationDialog_SeedsStatementDate(t *testing.T) {
	seed := types.NewDate(2024, 3, 15)
	d := buildStartReconciliationDialog(seed)

	if got, want := d.Fields()[0].Value, "03/15/2024"; got != want {
		t.Errorf("Statement Date = %q, want %q", got, want)
	}
}

// TestBuildStartReconciliationDialog_StatementDateMaskedOverwrite verifies
// the start-reconciliation dialog's Statement Date field uses overwrite-style
// masked input — typing a digit replaces the digit at the cursor and
// auto-advances over the slash.
func TestBuildStartReconciliationDialog_StatementDateMaskedOverwrite(t *testing.T) {
	d := buildStartReconciliationDialog(types.ZeroDate)
	d.SetFocusIndex(0)

	// Seed Value to a known date so the overwrite is deterministic.
	d.Fields()[0].Value = "03/15/2024"

	// Type "0" then "5" — overwrites "03" with "05", cursor advances skipping the slash.
	d.HandleKey(tea.KeyPressMsg{Code: '0', Text: "0"})
	d.HandleKey(tea.KeyPressMsg{Code: '5', Text: "5"})

	if got := d.Fields()[0].Value; got != "05/15/2024" {
		t.Errorf("Value = %q, want %q (overwrite + skip slash)", got, "05/15/2024")
	}
}

// TestApp_ShowStartReconciliationDialog_UsesStickyStatementDate verifies the
// App seeds the Statement Date field from reconDialogLastStatementDate on
// subsequent opens — so reconciling consecutive monthly statements doesn't
// re-enter the date each time.
func TestApp_ShowStartReconciliationDialog_UsesStickyStatementDate(t *testing.T) {
	app := &App{
		reconDialogLastStatementDate: types.NewDate(2024, 3, 15),
	}
	app.showStartReconciliationDialog()

	if app.reconDialog == nil {
		t.Fatal("reconDialog should be created")
	}
	if got, want := app.reconDialog.Fields()[0].Value, "03/15/2024"; got != want {
		t.Errorf("Statement Date = %q, want %q", got, want)
	}
}

func TestReconciliationViewData(t *testing.T) {
	data := &reconciliationViewData{
		checkedIDs: make(map[types.ID]bool),
	}

	id1 := types.NewID()
	id2 := types.NewID()
	id3 := types.NewID()

	// Nothing checked initially
	if len(data.checkedIDs) != 0 {
		t.Errorf("expected 0 checked, got %d", len(data.checkedIDs))
	}

	// Check some
	data.checkedIDs[id1] = true
	data.checkedIDs[id2] = true

	if !data.checkedIDs[id1] {
		t.Error("id1 should be checked")
	}
	if !data.checkedIDs[id2] {
		t.Error("id2 should be checked")
	}
	if data.checkedIDs[id3] {
		t.Error("id3 should not be checked")
	}

	// Uncheck
	delete(data.checkedIDs, id1)
	if data.checkedIDs[id1] {
		t.Error("id1 should not be checked after delete")
	}
}

func TestGetCheckedTransactionIDs(t *testing.T) {
	id1 := types.NewID()
	id2 := types.NewID()
	id3 := types.NewID()

	app := &App{
		reconciliation: reconciliationViewState{data: &reconciliationViewData{
			checkedIDs: map[types.ID]bool{
				id1: true,
				id2: true,
				id3: false, // unchecked
			},
		}},
	}

	ids := app.getCheckedTransactionIDs()

	// Should only include true entries
	idSet := make(map[types.ID]bool)
	for _, id := range ids {
		idSet[id] = true
	}

	if len(ids) != 2 {
		t.Errorf("expected 2 checked IDs, got %d", len(ids))
	}
	if !idSet[id1] {
		t.Error("id1 should be in checked IDs")
	}
	if !idSet[id2] {
		t.Error("id2 should be in checked IDs")
	}
}

func TestGetCheckedTransactionIDs_NilReconciliation(t *testing.T) {
	app := &App{}
	ids := app.getCheckedTransactionIDs()
	if ids != nil {
		t.Errorf("expected nil, got %v", ids)
	}
}

func TestFormatReconciliationRow(t *testing.T) {
	payeeID := types.NewID()
	categoryID := types.NewID()

	app := &App{
		reconciliation: reconciliationViewState{data: &reconciliationViewData{
			checkedIDs: make(map[types.ID]bool),
			payeeNames: map[types.ID]string{
				payeeID: "Coffee Shop",
			},
			categoryNames: map[types.ID]string{
				categoryID: "Food",
			},
			accountNames: make(map[types.ID]string),
		}},
	}

	txn := &transaction.Transaction{
		Status:     transaction.StatusUncleared,
		PayeeID:    types.NullableID{ID: payeeID, Valid: true},
		CategoryID: types.NullableID{ID: categoryID, Valid: true},
	}
	txn.Amount, _ = types.NewMoney("-45.50")
	txn.Date = types.Today()

	row := app.formatReconciliationRow(txn)

	if len(row) != 6 {
		t.Fatalf("expected 6 columns, got %d", len(row))
	}

	// Checkbox (not checked)
	if row[0] != "[ ]" {
		t.Errorf("checkbox = %q, want %q", row[0], "[ ]")
	}

	// Status (uncleared = space)
	if row[2] != " " {
		t.Errorf("status = %q, want %q", row[2], " ")
	}

	// Payee
	if row[3] != "Coffee Shop" {
		t.Errorf("payee = %q, want %q", row[3], "Coffee Shop")
	}

	// Category
	if row[4] != "Food" {
		t.Errorf("category = %q, want %q", row[4], "Food")
	}

	// Amount
	if row[5] != "-$45.50" {
		t.Errorf("amount = %q, want %q", row[5], "-$45.50")
	}
}

func TestFormatReconciliationRow_Checked(t *testing.T) {
	txnID := types.NewID()

	app := &App{
		reconciliation: reconciliationViewState{data: &reconciliationViewData{
			checkedIDs:    map[types.ID]bool{txnID: true},
			payeeNames:    make(map[types.ID]string),
			categoryNames: make(map[types.ID]string),
			accountNames:  make(map[types.ID]string),
		}},
	}

	txn := &transaction.Transaction{
		Status: transaction.StatusCleared,
	}
	txn.ID = txnID
	txn.Amount = types.ZeroMoney
	txn.Date = types.Today()

	row := app.formatReconciliationRow(txn)

	// Checkbox (checked)
	if row[0] != "[✓]" {
		t.Errorf("checkbox = %q, want %q", row[0], "[✓]")
	}

	// Cleared indicator
	if row[2] != "✓" {
		t.Errorf("status = %q, want %q", row[2], "✓")
	}
}

func TestFormatReconciliationRow_Transfer(t *testing.T) {
	transferAcctID := types.NewID()

	app := &App{
		reconciliation: reconciliationViewState{data: &reconciliationViewData{
			checkedIDs:    make(map[types.ID]bool),
			payeeNames:    make(map[types.ID]string),
			categoryNames: make(map[types.ID]string),
			accountNames: map[types.ID]string{
				transferAcctID: "Savings",
			},
		}},
	}

	txn := &transaction.Transaction{
		Status:            transaction.StatusUncleared,
		TransferID:        types.NullableID{ID: types.NewID(), Valid: true},
		TransferAccountID: types.NullableID{ID: transferAcctID, Valid: true},
	}
	txn.Amount, _ = types.NewMoney("-500.00")
	txn.Date = types.Today()

	row := app.formatReconciliationRow(txn)

	if row[3] != "Transfer: Savings" {
		t.Errorf("payee = %q, want %q", row[3], "Transfer: Savings")
	}
	if row[4] != "[Transfer]" {
		t.Errorf("category = %q, want %q", row[4], "[Transfer]")
	}
}

func TestBuildReconciliationTable(t *testing.T) {
	txn1 := &transaction.Transaction{
		Status: transaction.StatusUncleared,
	}
	txn1.ID = types.NewID()
	txn1.Amount = types.ZeroMoney
	txn1.Date = types.Today()

	txn2 := &transaction.Transaction{
		Status: transaction.StatusCleared,
	}
	txn2.ID = types.NewID()
	txn2.Amount = types.ZeroMoney
	txn2.Date = types.Today()

	app := &App{
		reconciliation: reconciliationViewState{data: &reconciliationViewData{
			candidates:    []*transaction.Transaction{txn1, txn2},
			checkedIDs:    make(map[types.ID]bool),
			payeeNames:    make(map[types.ID]string),
			categoryNames: make(map[types.ID]string),
			accountNames:  make(map[types.ID]string),
		}},
	}

	app.buildReconciliationTable()

	if app.reconciliation.table == nil {
		t.Fatal("reconciliation.table should not be nil after build")
	}
	if app.reconciliation.table.RowCount() != 2 {
		t.Errorf("expected 2 rows, got %d", app.reconciliation.table.RowCount())
	}
}

func TestToggleReconciliationCheck(t *testing.T) {
	txn := &transaction.Transaction{
		Status: transaction.StatusUncleared,
	}
	txn.ID = types.NewID()
	txn.Amount = types.ZeroMoney
	txn.Date = types.Today()

	app := &App{
		reconciliation: reconciliationViewState{data: &reconciliationViewData{
			session: &reconciliation.Session{
				AccountID: types.NewID(),
			},
			candidates:    []*transaction.Transaction{txn},
			checkedIDs:    make(map[types.ID]bool),
			payeeNames:    make(map[types.ID]string),
			categoryNames: make(map[types.ID]string),
			accountNames:  make(map[types.ID]string),
		}},
	}
	app.buildReconciliationTable()

	// Toggle on
	app.toggleReconciliationCheck()
	if !app.reconciliation.data.checkedIDs[txn.ID] {
		t.Error("transaction should be checked after toggle")
	}

	// Toggle off
	app.toggleReconciliationCheck()
	if app.reconciliation.data.checkedIDs[txn.ID] {
		t.Error("transaction should be unchecked after second toggle")
	}
}

func TestApp_MouseClick_ReconciliationView_TogglesCheck(t *testing.T) {
	// On the reconciliation view, clicking a row should mark/unmark it as
	// cleared — the user's expected primary interaction. Without this, only
	// keyboard (Space) can toggle, leaving mouse users stuck.
	txn1 := &transaction.Transaction{Status: transaction.StatusUncleared}
	txn1.ID = types.NewID()
	txn1.Amount = types.ZeroMoney
	txn1.Date = types.Today()

	txn2 := &transaction.Transaction{Status: transaction.StatusUncleared}
	txn2.ID = types.NewID()
	txn2.Amount = types.ZeroMoney
	txn2.Date = types.Today()

	app := &App{
		currentView: ViewReconciliation,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		sidebar:     sidebar.New(),
		statusbar:   widget.NewStatusBar(),
		width:       100,
		height:      24,
		reconciliation: reconciliationViewState{data: &reconciliationViewData{
			session: &reconciliation.Session{
				AccountID:        types.NewID(),
				StatementDate:    types.Today(),
				StatementBalance: types.ZeroMoney,
			},
			account:       &account.Account{Name: "Checking"},
			candidates:    []*transaction.Transaction{txn1, txn2},
			checkedIDs:    make(map[types.ID]bool),
			payeeNames:    make(map[types.ID]string),
			categoryNames: make(map[types.ID]string),
			accountNames:  make(map[types.ID]string),
		}},
	}
	app.styles.Resize(100, 24)
	app.buildReconciliationTable()

	// Layout: row 0 menu bar, row 1 top padding, row 2 title, row 3 title
	// separator, row 4 table header, row 5 header border, row 6 first data row.
	msg := tea.MouseClickMsg{X: 10, Y: 6, Button: tea.MouseLeft}
	model, _ := app.Update(msg)
	updatedApp := model.(*App)

	if !updatedApp.reconciliation.data.checkedIDs[txn1.ID] {
		t.Errorf("clicking row 0 should toggle txn1 checked; got checkedIDs=%v", updatedApp.reconciliation.data.checkedIDs)
	}
	if updatedApp.reconciliation.data.checkedIDs[txn2.ID] {
		t.Error("clicking row 0 should not affect txn2")
	}

	// Clicking the same row again should untoggle.
	model, _ = updatedApp.Update(msg)
	updatedApp = model.(*App)

	if updatedApp.reconciliation.data.checkedIDs[txn1.ID] {
		t.Errorf("clicking row 0 a second time should uncheck txn1; got checkedIDs=%v", updatedApp.reconciliation.data.checkedIDs)
	}
}

func TestCheckAllReconciliation(t *testing.T) {
	txn1 := &transaction.Transaction{Status: transaction.StatusUncleared}
	txn1.ID = types.NewID()
	txn1.Amount = types.ZeroMoney
	txn1.Date = types.Today()

	txn2 := &transaction.Transaction{Status: transaction.StatusCleared}
	txn2.ID = types.NewID()
	txn2.Amount = types.ZeroMoney
	txn2.Date = types.Today()

	app := &App{
		reconciliation: reconciliationViewState{data: &reconciliationViewData{
			session: &reconciliation.Session{
				AccountID: types.NewID(),
			},
			candidates:    []*transaction.Transaction{txn1, txn2},
			checkedIDs:    make(map[types.ID]bool),
			payeeNames:    make(map[types.ID]string),
			categoryNames: make(map[types.ID]string),
			accountNames:  make(map[types.ID]string),
		}},
	}
	app.buildReconciliationTable()

	app.checkAllReconciliation()

	if !app.reconciliation.data.checkedIDs[txn1.ID] {
		t.Error("txn1 should be checked after check all")
	}
	if !app.reconciliation.data.checkedIDs[txn2.ID] {
		t.Error("txn2 should be checked after check all")
	}
}

func TestUncheckAllReconciliation(t *testing.T) {
	txn1 := &transaction.Transaction{Status: transaction.StatusUncleared}
	txn1.ID = types.NewID()
	txn1.Amount = types.ZeroMoney
	txn1.Date = types.Today()

	app := &App{
		reconciliation: reconciliationViewState{data: &reconciliationViewData{
			session: &reconciliation.Session{
				AccountID: types.NewID(),
			},
			candidates:    []*transaction.Transaction{txn1},
			checkedIDs:    map[types.ID]bool{txn1.ID: true},
			payeeNames:    make(map[types.ID]string),
			categoryNames: make(map[types.ID]string),
			accountNames:  make(map[types.ID]string),
		}},
	}
	app.buildReconciliationTable()

	app.uncheckAllReconciliation()

	if app.reconciliation.data.checkedIDs[txn1.ID] {
		t.Error("txn1 should be unchecked after uncheck all")
	}
	if len(app.reconciliation.data.checkedIDs) != 0 {
		t.Errorf("expected 0 checked, got %d", len(app.reconciliation.data.checkedIDs))
	}
}

func TestRenderReconciliation_Loading(t *testing.T) {
	app := &App{
		styles: widget.NewStyles(),
	}
	app.styles.Resize(80, 24)

	output := app.renderReconciliation()
	if !strings.Contains(output, "Loading reconciliation") {
		t.Error("should show loading message when reconciliation data is nil")
	}
}

func TestRenderReconciliation_NoCandidates(t *testing.T) {
	stmtBal, _ := types.NewMoney("5000.00")
	session := &reconciliation.Session{
		StatementBalance: stmtBal,
	}
	session.StatementDate = types.Today()

	app := &App{
		width:  80,
		height: 24,
		styles: widget.NewStyles(),
		reconciliation: reconciliationViewState{data: &reconciliationViewData{
			session:      session,
			account:      &account.Account{Name: "Checking"},
			candidates:   []*transaction.Transaction{},
			checkedIDs:   make(map[types.ID]bool),
			clearedTotal: types.ZeroMoney,
		}},
	}
	app.styles.Resize(80, 24)

	output := app.renderReconciliation()
	if !strings.Contains(output, "No unreconciled transactions") {
		t.Error("should show 'no unreconciled transactions' message")
	}
	if !strings.Contains(output, "RECONCILE: Checking") {
		t.Error("should show account name in header")
	}
}

func TestRenderReconciliation_WithData(t *testing.T) {
	stmtBal, _ := types.NewMoney("5000.00")
	clrTotal, _ := types.NewMoney("4500.00")
	session := &reconciliation.Session{
		StatementBalance: stmtBal,
	}
	session.StatementDate = types.Today()

	txn := &transaction.Transaction{
		Status: transaction.StatusUncleared,
	}
	txn.ID = types.NewID()
	txn.Amount, _ = types.NewMoney("-50.00")
	txn.Date = types.Today()

	app := &App{
		width:  100,
		height: 30,
		styles: widget.NewStyles(),
		reconciliation: reconciliationViewState{data: &reconciliationViewData{
			session:       session,
			account:       &account.Account{Name: "Checking"},
			candidates:    []*transaction.Transaction{txn},
			checkedIDs:    make(map[types.ID]bool),
			payeeNames:    make(map[types.ID]string),
			categoryNames: make(map[types.ID]string),
			accountNames:  make(map[types.ID]string),
			clearedTotal:  clrTotal,
		}},
	}
	app.styles.Resize(100, 30)
	app.buildReconciliationTable()

	output := app.renderReconciliation()

	// Should contain the footer info
	if !strings.Contains(output, "Statement:") {
		t.Error("should contain 'Statement:' in footer")
	}
	if !strings.Contains(output, "Cleared:") {
		t.Error("should contain 'Cleared:' in footer")
	}
	if !strings.Contains(output, "Difference:") {
		t.Error("should contain 'Difference:' in footer")
	}
	if !strings.Contains(output, "Checked: 0 of 1") {
		t.Error("should show checked count")
	}
	if !strings.Contains(output, "Space toggle") {
		t.Error("should show key hints in footer")
	}
}

func TestHandleReconciliationKeys_Navigation(t *testing.T) {
	txn1 := &transaction.Transaction{Status: transaction.StatusUncleared}
	txn1.ID = types.NewID()
	txn1.Amount = types.ZeroMoney
	txn1.Date = types.Today()

	txn2 := &transaction.Transaction{Status: transaction.StatusCleared}
	txn2.ID = types.NewID()
	txn2.Amount = types.ZeroMoney
	txn2.Date = types.Today()

	app := &App{
		width:  80,
		height: 24,
		keys:   defaultKeyMap(),
		reconciliation: reconciliationViewState{data: &reconciliationViewData{
			session: &reconciliation.Session{
				AccountID: types.NewID(),
			},
			candidates:    []*transaction.Transaction{txn1, txn2},
			checkedIDs:    make(map[types.ID]bool),
			payeeNames:    make(map[types.ID]string),
			categoryNames: make(map[types.ID]string),
			accountNames:  make(map[types.ID]string),
		}},
	}
	app.buildReconciliationTable()

	// Move down
	downKey := tea.KeyPressMsg{Code: tea.KeyDown}
	app.handleReconciliationKeys(downKey)

	if app.reconciliation.table.Cursor() != 1 {
		t.Errorf("cursor = %d, want 1 after down", app.reconciliation.table.Cursor())
	}

	// Move up
	upKey := tea.KeyPressMsg{Code: tea.KeyUp}
	app.handleReconciliationKeys(upKey)

	if app.reconciliation.table.Cursor() != 0 {
		t.Errorf("cursor = %d, want 0 after up", app.reconciliation.table.Cursor())
	}
}

func TestHandleReconciliationKeys_Space(t *testing.T) {
	txn := &transaction.Transaction{Status: transaction.StatusUncleared}
	txn.ID = types.NewID()
	txn.Amount = types.ZeroMoney
	txn.Date = types.Today()

	app := &App{
		width:  80,
		height: 24,
		keys:   defaultKeyMap(),
		reconciliation: reconciliationViewState{data: &reconciliationViewData{
			session: &reconciliation.Session{
				AccountID: types.NewID(),
			},
			candidates:    []*transaction.Transaction{txn},
			checkedIDs:    make(map[types.ID]bool),
			payeeNames:    make(map[types.ID]string),
			categoryNames: make(map[types.ID]string),
			accountNames:  make(map[types.ID]string),
		}},
	}
	app.buildReconciliationTable()

	// Press space to toggle
	spaceKey := tea.KeyPressMsg{Code: tea.KeySpace}
	app.handleReconciliationKeys(spaceKey)

	if !app.reconciliation.data.checkedIDs[txn.ID] {
		t.Error("transaction should be checked after space")
	}
}

func TestHandleReconciliationKeys_CheckAll(t *testing.T) {
	txn1 := &transaction.Transaction{Status: transaction.StatusUncleared}
	txn1.ID = types.NewID()
	txn1.Amount = types.ZeroMoney
	txn1.Date = types.Today()

	txn2 := &transaction.Transaction{Status: transaction.StatusCleared}
	txn2.ID = types.NewID()
	txn2.Amount = types.ZeroMoney
	txn2.Date = types.Today()

	app := &App{
		width:  80,
		height: 24,
		keys:   defaultKeyMap(),
		reconciliation: reconciliationViewState{data: &reconciliationViewData{
			session: &reconciliation.Session{
				AccountID: types.NewID(),
			},
			candidates:    []*transaction.Transaction{txn1, txn2},
			checkedIDs:    make(map[types.ID]bool),
			payeeNames:    make(map[types.ID]string),
			categoryNames: make(map[types.ID]string),
			accountNames:  make(map[types.ID]string),
		}},
	}
	app.buildReconciliationTable()

	// Press 'a' to check all
	aKey := tea.KeyPressMsg{Code: 'a', Text: "a"}
	app.handleReconciliationKeys(aKey)

	if !app.reconciliation.data.checkedIDs[txn1.ID] {
		t.Error("txn1 should be checked after 'a'")
	}
	if !app.reconciliation.data.checkedIDs[txn2.ID] {
		t.Error("txn2 should be checked after 'a'")
	}

	// Press 'u' to uncheck all
	uKey := tea.KeyPressMsg{Code: 'u', Text: "u"}
	app.handleReconciliationKeys(uKey)

	if app.reconciliation.data.checkedIDs[txn1.ID] {
		t.Error("txn1 should be unchecked after 'u'")
	}
	if app.reconciliation.data.checkedIDs[txn2.ID] {
		t.Error("txn2 should be unchecked after 'u'")
	}
}

func TestHandleReconciliationKeys_FinishWithDifference(t *testing.T) {
	stmtBal, _ := types.NewMoney("5000.00")
	session := &reconciliation.Session{
		StatementBalance: stmtBal,
	}
	session.StatementDate = types.Today()

	app := &App{
		width:     80,
		height:    24,
		keys:      defaultKeyMap(),
		statusbar: widget.NewStatusBar(),
		reconciliation: reconciliationViewState{data: &reconciliationViewData{
			session:       session,
			candidates:    []*transaction.Transaction{},
			checkedIDs:    make(map[types.ID]bool),
			clearedTotal:  types.ZeroMoney,
			payeeNames:    make(map[types.ID]string),
			categoryNames: make(map[types.ID]string),
			accountNames:  make(map[types.ID]string),
		}},
	}
	app.buildReconciliationTable()

	// Press Enter to finish (should fail because difference is not $0)
	enterKey := tea.KeyPressMsg{Code: tea.KeyEnter}
	_, cmd := app.handleReconciliationKeys(enterKey)

	// Should not return a command (difference is not zero)
	if cmd != nil {
		t.Error("finish with non-zero difference should not return a command")
	}

	// Should have a notification
	notifications := app.statusbar.Notifications()
	if len(notifications) == 0 {
		t.Error("should show notification about non-zero difference")
	}
	if len(notifications) > 0 && !strings.Contains(notifications[0].Text, "Cannot finish") {
		t.Errorf("notification = %q, should contain 'Cannot finish'", notifications[0].Text)
	}
}

func TestReconciliationView_KeyHints(t *testing.T) {
	app := &App{
		currentView:    ViewReconciliation,
		reconciliation: reconciliationViewState{data: &reconciliationViewData{}},
	}

	hints := app.getKeyHints()
	if !strings.Contains(hints, "space toggle") {
		t.Errorf("hints should contain 'space toggle', got: %s", hints)
	}
	if !strings.Contains(hints, "enter finish") {
		t.Errorf("hints should contain 'enter finish', got: %s", hints)
	}
}

func TestReconciliationView_String(t *testing.T) {
	v := ViewReconciliation
	if v.String() != "Reconciliation" {
		t.Errorf("ViewReconciliation.String() = %q, want %q", v.String(), "Reconciliation")
	}
}

func TestReconciliationView_SwitchView(t *testing.T) {
	app := &App{
		currentView: ViewRegister,
		keys:        defaultKeyMap(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
	}

	app.switchView(ViewReconciliation)

	if app.currentView != ViewReconciliation {
		t.Errorf("currentView = %v, want ViewReconciliation", app.currentView)
	}
	if app.previousView != ViewRegister {
		t.Errorf("previousView = %v, want ViewRegister", app.previousView)
	}
}

func TestReconciliationUpdate_StartedMsg(t *testing.T) {
	session := reconciliation.NewSession(types.NewID(), types.Today(), types.ZeroMoney)
	account := &account.Account{Name: "Checking"}

	app := &App{
		currentView: ViewRegister,
		keys:        defaultKeyMap(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
	}

	msg := reconciliationStartedMsg{session: session, account: account}
	model, cmd := app.Update(msg)

	updatedApp := model.(*App)
	if updatedApp.currentView != ViewReconciliation {
		t.Errorf("currentView = %v, want ViewReconciliation", updatedApp.currentView)
	}
	if cmd == nil {
		t.Error("should return a command to load reconciliation data")
	}
}

func TestReconciliationUpdate_LoadedMsg(t *testing.T) {
	txn := &transaction.Transaction{Status: transaction.StatusUncleared}
	txn.ID = types.NewID()
	txn.Amount = types.ZeroMoney
	txn.Date = types.Today()

	data := &reconciliationViewData{
		session:       &reconciliation.Session{},
		account:       &account.Account{Name: "Checking"},
		candidates:    []*transaction.Transaction{txn},
		checkedIDs:    make(map[types.ID]bool),
		payeeNames:    make(map[types.ID]string),
		categoryNames: make(map[types.ID]string),
		accountNames:  make(map[types.ID]string),
	}

	app := &App{
		currentView: ViewReconciliation,
		keys:        defaultKeyMap(),
		statusbar:   widget.NewStatusBar(),
	}

	msg := reconciliationLoadedMsg{data: data}
	model, _ := app.Update(msg)

	updatedApp := model.(*App)
	if updatedApp.reconciliation.data == nil {
		t.Fatal("reconciliation data should be set")
	}
	if updatedApp.reconciliation.table == nil {
		t.Error("reconciliation table should be built")
	}
}

func TestReconciliationUpdate_ClearedTotalMsg(t *testing.T) {
	total, _ := types.NewMoney("1234.56")
	session := &reconciliation.Session{BaseModel: types.NewBaseModel()}

	app := &App{
		currentView: ViewReconciliation,
		keys:        defaultKeyMap(),
		reconciliation: reconciliationViewState{data: &reconciliationViewData{
			session:      session,
			clearedTotal: types.ZeroMoney,
		}},
	}

	msg := reconciliationClearedTotalMsg{sessionID: session.ID, clearedTotal: total}
	model, _ := app.Update(msg)

	updatedApp := model.(*App)
	if updatedApp.reconciliation.data.clearedTotal.String() != total.String() {
		t.Errorf("clearedTotal = %s, want %s", updatedApp.reconciliation.data.clearedTotal.String(), total.String())
	}
}

func TestReconciliationUpdate_FinishedMsg(t *testing.T) {
	session := &reconciliation.Session{BaseModel: types.NewBaseModel()}
	app := &App{
		currentView: ViewReconciliation,
		keys:        defaultKeyMap(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
		reconciliation: reconciliationViewState{data: &reconciliationViewData{
			account: &account.Account{Name: "Checking"},
			session: session,
		}},
	}

	msg := reconciliationFinishedMsg{session: endedSession{id: session.ID, accountName: "Checking"}}
	model, cmd := app.Update(msg)

	updatedApp := model.(*App)
	if updatedApp.currentView != ViewRegister {
		t.Errorf("currentView = %v, want ViewRegister", updatedApp.currentView)
	}
	if updatedApp.reconciliation.data != nil {
		t.Error("reconciliation.data should be nil after finish")
	}
	if cmd == nil {
		t.Error("should return commands to reload data")
	}

	// Should have success notification
	notifications := updatedApp.statusbar.Notifications()
	if len(notifications) == 0 {
		t.Error("should have notification about completion")
	}
	if len(notifications) > 0 && !strings.Contains(notifications[0].Text, "completed") {
		t.Errorf("notification = %q, should contain 'completed'", notifications[0].Text)
	}
}

func TestReconciliationUpdate_CancelledMsg(t *testing.T) {
	session := &reconciliation.Session{BaseModel: types.NewBaseModel()}
	app := &App{
		currentView:  ViewReconciliation,
		previousView: ViewRegister,
		keys:         defaultKeyMap(),
		statusbar:    widget.NewStatusBar(),
		sidebar:      sidebar.New(),
		reconciliation: reconciliationViewState{data: &reconciliationViewData{
			account: &account.Account{Name: "Checking"},
			session: session,
		}},
	}

	msg := reconciliationCancelledMsg{session: endedSession{id: session.ID}}
	model, _ := app.Update(msg)

	updatedApp := model.(*App)
	if updatedApp.currentView != ViewRegister {
		t.Errorf("currentView = %v, want ViewRegister", updatedApp.currentView)
	}
	if updatedApp.reconciliation.data != nil {
		t.Error("reconciliation.data should be nil after cancel")
	}

	notifications := updatedApp.statusbar.Notifications()
	if len(notifications) == 0 {
		t.Error("should have notification about cancellation")
	}
}

func TestReconciliationFullScreen(t *testing.T) {
	// Verify that reconciliation view renders full-screen (no sidebar)
	stmtBal, _ := types.NewMoney("5000.00")
	session := &reconciliation.Session{
		StatementBalance: stmtBal,
	}
	session.StatementDate = types.Today()

	styles := widget.NewStyles()
	styles.Resize(100, 30)

	app := &App{
		currentView: ViewReconciliation,
		width:       100,
		height:      30,
		ready:       true,
		styles:      styles,
		sidebar:     sidebar.New(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		keys:        defaultKeyMap(),
		reconciliation: reconciliationViewState{data: &reconciliationViewData{
			session:      session,
			account:      &account.Account{Name: "Test Account"},
			candidates:   []*transaction.Transaction{},
			checkedIDs:   make(map[types.ID]bool),
			clearedTotal: types.ZeroMoney,
		}},
	}

	content := app.renderContent(28)
	// Full-screen should use the full width, not leave room for sidebar
	// We verify this indirectly by checking the content contains our view
	if !strings.Contains(content, "RECONCILE: Test Account") {
		t.Error("renderContent should contain reconciliation view content")
	}
}

func TestReconciliationBlocksViewSwitching(t *testing.T) {
	app := &App{
		currentView: ViewReconciliation,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		reconciliation: reconciliationViewState{data: &reconciliationViewData{
			session:    &reconciliation.Session{AccountID: types.NewID()},
			candidates: []*transaction.Transaction{},
			checkedIDs: make(map[types.ID]bool),
		}},
	}
	app.buildReconciliationTable()

	// Pressing '1' should not switch to Dashboard
	dashKey := tea.KeyPressMsg{Code: '1', Text: "1"}
	model, _ := app.Update(dashKey)
	updatedApp := model.(*App)
	if updatedApp.currentView != ViewReconciliation {
		t.Errorf("view switched to %v, should stay in ViewReconciliation", updatedApp.currentView)
	}

	// Pressing '2' should not switch to Scheduled
	schedKey := tea.KeyPressMsg{Code: '2', Text: "2"}
	model, _ = app.Update(schedKey)
	updatedApp = model.(*App)
	if updatedApp.currentView != ViewReconciliation {
		t.Errorf("view switched to %v, should stay in ViewReconciliation", updatedApp.currentView)
	}
}

func TestReconciliationHelpOverlay(t *testing.T) {
	sections := viewShortcutSections(ViewReconciliation)

	found := false
	for _, s := range sections {
		if s.Title == "Reconciliation" {
			found = true
			// Check for expected shortcuts
			hasSpace := false
			hasEnter := false
			hasEsc := false
			hasCheckAll := false
			for _, e := range s.Entries {
				switch e.Key {
				case "Space":
					hasSpace = true
				case "Enter":
					hasEnter = true
				case "Esc":
					hasEsc = true
				case "a":
					hasCheckAll = true
				}
			}
			if !hasSpace {
				t.Error("reconciliation shortcuts should include Space")
			}
			if !hasEnter {
				t.Error("reconciliation shortcuts should include Enter")
			}
			if !hasEsc {
				t.Error("reconciliation shortcuts should include Esc")
			}
			if !hasCheckAll {
				t.Error("reconciliation shortcuts should include 'a' for check all")
			}
		}
	}
	if !found {
		t.Error("reconciliation shortcuts section not found in help overlay")
	}
}

func TestMenuBarHasReconcileAccount(t *testing.T) {
	mb := widget.NewMenuBar()
	found := false
	for _, m := range mb.Menus() {
		for _, item := range m.Items {
			if item.Action == widget.MenuActionReconcileAccount {
				found = true
				if item.Label != "Reconcile Account" {
					t.Errorf("menu label = %q, want %q", item.Label, "Reconcile Account")
				}
			}
		}
	}
	if !found {
		t.Error("widget.MenuActionReconcileAccount not found in menu bar")
	}
}

// The Reconcile menu action refuses an investment account before the
// statement dialog opens, and still opens it for a register account.
func TestMenuReconcile_InvestmentAccountRefused(t *testing.T) {
	a := NewApp(dbtest.New(t), nil)
	a.width, a.height = 120, 40
	date := types.NewDate(2024, 1, 1)
	brokerage := account.NewAccount("Northwind Brokerage", account.TypeInvestment, "USD", types.ZeroMoney, date)
	checking := account.NewAccount("Contoso Checking", account.TypeChecking, "USD", types.ZeroMoney, date)
	for _, acct := range []*account.Account{brokerage, checking} {
		if err := a.services.Account.Create(t.Context(), acct); err != nil {
			t.Fatal(err)
		}
	}
	runCmd(t, a, a.loadSidebarData(), 1)

	selectAndReconcile := func(acct *account.Account) {
		t.Helper()
		if !a.sidebar.SetCursorToAccount(acct.ID) || !a.sidebar.Select() {
			t.Fatalf("%s is not in the sidebar", acct.Name)
		}
		a.reconDialog = nil
		a.handleMenuAction(widget.MenuActionReconcileAccount, "")
	}

	selectAndReconcile(brokerage)
	if a.reconDialog != nil {
		t.Error("the statement dialog opened for an investment account")
	}
	notes := a.statusbar.Notifications()
	if len(notes) == 0 || !strings.Contains(notes[len(notes)-1].Text, "Northwind Brokerage is an investment account") {
		t.Errorf("notifications = %v, want the investment-account notice", notes)
	}

	selectAndReconcile(checking)
	if a.reconDialog == nil {
		t.Error("the statement dialog did not open for a checking account")
	}
}

// A closed brokerage gets the investment notice, not "reopen to reconcile":
// reopening it would not make reconcile possible.
func TestMenuReconcile_ClosedInvestmentAccountNotToldToReopen(t *testing.T) {
	a := NewApp(dbtest.New(t), nil)
	a.width, a.height = 120, 40
	brokerage := account.NewAccount("Northwind Brokerage", account.TypeInvestment, "USD", types.ZeroMoney, types.NewDate(2024, 1, 1))
	if err := a.services.Account.Create(t.Context(), brokerage); err != nil {
		t.Fatal(err)
	}
	if err := a.services.Account.Close(t.Context(), brokerage.ID, types.Today()); err != nil {
		t.Fatal(err)
	}
	runCmd(t, a, a.loadSidebarData(), 1)
	if !a.sidebar.SetCursorToAccount(brokerage.ID) || !a.sidebar.Select() {
		t.Fatal("the brokerage is not in the sidebar")
	}

	a.handleMenuAction(widget.MenuActionReconcileAccount, "")

	notes := a.statusbar.Notifications()
	if len(notes) == 0 {
		t.Fatal("no notice")
	}
	last := notes[len(notes)-1].Text
	if !strings.Contains(last, "Northwind Brokerage is an investment account") || strings.Contains(last, "reopen") {
		t.Errorf("notice = %q, want the investment notice with no reopen advice", last)
	}
	if a.reconDialog != nil {
		t.Error("the statement dialog opened")
	}
}

// A long account name must not wrap the header: the table would move down a
// row, and a click would toggle the transaction below the pointer.
func TestApp_MouseClick_ReconciliationView_LongAccountName(t *testing.T) {
	payeeNames := map[types.ID]string{}
	var txns []*transaction.Transaction
	for _, name := range []string{"PayeeAlpha", "PayeeBravo", "PayeeCharlie"} {
		txn := &transaction.Transaction{Status: transaction.StatusUncleared}
		txn.ID = types.NewID()
		txn.Amount = types.ZeroMoney
		txn.Date = types.Today()
		payeeID := types.NewID()
		txn.PayeeID = types.NullableID{ID: payeeID, Valid: true}
		payeeNames[payeeID] = name
		txns = append(txns, txn)
	}

	for _, width := range []int{60, 80, 120} {
		t.Run(fmt.Sprintf("width %d", width), func(t *testing.T) {
			app := &App{
				currentView: ViewReconciliation,
				keys:        defaultKeyMap(),
				menubar:     widget.NewMenuBar(),
				sidebar:     sidebar.New(),
				statusbar:   widget.NewStatusBar(),
				styles:      widget.NewStyles(),
				width:       width,
				height:      24,
				ready:       true,
				reconciliation: reconciliationViewState{data: &reconciliationViewData{
					session: &reconciliation.Session{
						AccountID:        types.NewID(),
						StatementDate:    types.Today(),
						StatementBalance: types.ZeroMoney,
					},
					account:       &account.Account{Name: "Contoso Fictional Credit Union Everyday Checking"},
					candidates:    txns,
					checkedIDs:    make(map[types.ID]bool),
					payeeNames:    payeeNames,
					categoryNames: make(map[types.ID]string),
					accountNames:  make(map[types.ID]string),
				}},
			}
			app.styles.Resize(width, 24)
			app.buildReconciliationTable()

			frame := strings.Split(widget.StripAnsi(app.viewContent()), "\n")
			date := types.Today().Time().Format("01/02/2006")
			y := -1
			for i, line := range frame {
				if strings.Contains(line, "RECONCILE:") && !strings.Contains(line, "Statement Date: "+date) {
					t.Errorf("header row %q lost the statement date", line)
				}
				if strings.Contains(line, "PayeeAlpha") {
					y = i
				}
			}
			if y < 0 {
				t.Fatalf("PayeeAlpha not on screen:\n%s", strings.Join(frame, "\n"))
			}

			model, _ := app.Update(tea.MouseClickMsg{X: 10, Y: y, Button: tea.MouseLeft})
			checked := model.(*App).reconciliation.data.checkedIDs
			if !checked[txns[0].ID] || checked[txns[1].ID] || checked[txns[2].ID] {
				t.Errorf("click on the PayeeAlpha row: checked alpha=%v bravo=%v charlie=%v, want only alpha",
					checked[txns[0].ID], checked[txns[1].ID], checked[txns[2].ID])
			}
		})
	}
}

// Reconciliation is full-screen, so it measures the whole width, and its
// footer figures stay whole: a clipped "Difference: $123" for $1234.56 would
// pass for a smaller amount.
func TestRenderReconciliation_FitsTheWidth(t *testing.T) {
	const name = "Contoso Fictional Credit Union Everyday Checking"
	for _, width := range []int{60, 80, 100} {
		t.Run(fmt.Sprintf("width %d", width), func(t *testing.T) {
			txn := &transaction.Transaction{Status: transaction.StatusUncleared}
			txn.ID = types.NewID()
			txn.Amount = types.ZeroMoney
			txn.Date = types.Today()
			app := &App{
				currentView: ViewReconciliation,
				keys:        defaultKeyMap(),
				menubar:     widget.NewMenuBar(),
				sidebar:     sidebar.New(),
				statusbar:   widget.NewStatusBar(),
				styles:      widget.NewStyles(),
				width:       width,
				height:      24,
				ready:       true,
				reconciliation: reconciliationViewState{data: &reconciliationViewData{
					session: &reconciliation.Session{
						AccountID:        types.NewID(),
						StatementDate:    types.Today(),
						StatementBalance: types.MustNewMoney("12345.67"),
					},
					account:       &account.Account{Name: name},
					candidates:    []*transaction.Transaction{txn},
					checkedIDs:    make(map[types.ID]bool),
					payeeNames:    make(map[types.ID]string),
					categoryNames: make(map[types.ID]string),
					accountNames:  make(map[types.ID]string),
					clearedTotal:  types.MustNewMoney("11111.11"),
				}},
			}
			app.styles.Resize(width, 24)
			app.buildReconciliationTable()

			frame := widget.StripAnsi(app.viewContent())
			if !strings.Contains(frame, "Difference: $1234.56") {
				t.Errorf("the difference is not whole:\n%s", frame)
			}
			if !strings.Contains(frame, "Checked: 0 of 1") {
				t.Errorf("the checked count is gone:\n%s", frame)
			}
			for line := range strings.SplitSeq(frame, "\n") {
				if strings.Contains(line, "Difference:") && strings.Contains(line, "…") {
					t.Errorf("the balance line was cut: %q", line)
				}
			}
			if width >= 100 && !strings.Contains(frame, name) {
				t.Errorf("a %d-cell screen has room for the whole name:\n%s", width, frame)
			}
		})
	}
}
