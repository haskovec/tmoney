package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/types"
)

// These tests edit a split with a transfer line to an account that closed
// later. The editor opened that line as a category line with no category, so
// Save refused the split until the user gave the line a category, and that
// removed the transfer.

// TestEditSplit_KeepsATransferToAClosedAccount edits the memo of a split
// transaction and saves its lines as they are.
func TestEditSplit_KeepsATransferToAClosedAccount(t *testing.T) {
	f := newRaceFixture(t)
	a := f.app
	parent, closed := f.checking[0], f.checking[1]
	food := category.NewCategory("Fictional Food", category.TypeExpense)
	if err := a.services.Category.Create(t.Context(), food); err != nil {
		t.Fatal(err)
	}
	day := types.MustParseDate("2024-03-01")
	txn := transaction.NewTransactionFull(parent.ID, day, types.MustNewMoney("-100"), types.NilID, types.NilID, "")
	line := &transaction.Split{BaseModel: types.NewBaseModel(), TransactionID: txn.ID, Amount: types.MustNewMoney("-40"),
		TransferAccountID: types.NullableID{ID: closed.ID, Valid: true}}
	splits := []*transaction.Split{transaction.NewSplit(txn.ID, food.ID, types.MustNewMoney("-60")), line}
	if err := a.services.Transaction.CreateWithSplits(t.Context(), txn, splits); err != nil {
		t.Fatal(err)
	}
	// Only an account with a balance of 0 can close.
	if _, err := a.services.Transfer.Create(t.Context(), transfer.Spec{FromAccountID: closed.ID, ToAccountID: parent.ID, Date: day, Amount: types.MustNewMoney("40")}); err != nil {
		t.Fatal(err)
	}
	if err := a.services.Account.Close(t.Context(), closed.ID, types.MustParseDate("2024-04-01")); err != nil {
		t.Fatal(err)
	}
	a.sidebar.SetAccounts(f.checking[:])
	a.sidebar.SelectAccount(parent.ID)

	a.Update(a.loadEditTransactionDialogData(txn.ID)())
	fields := a.txn.dlg.Fields()
	fields[4].Value, fields[6].Checked = "a fictional memo", true
	a.submitTransactionDialog()
	if !a.split.IsVisible() {
		t.Fatal("the split editor did not open")
	}
	var labels []string
	for _, row := range a.split.editor.rows {
		labels = append(labels, a.split.editor.rowLabel(row))
	}
	if want := transferSentinelLabel + " Juniper Fictional (closed)"; !slices.Contains(labels, want) {
		t.Errorf("the lines show %q, want one %q", labels, want)
	}
	_, cmd := a.splitDialogAction(dialog.DialogActionSubmit)
	if cmd == nil {
		t.Fatalf("Save refused the lines: %s", a.split.editor.ErrorMsg())
	}
	runCmds(t, a, cmd, 2, true)

	saved, err := a.services.Transaction.GetByID(t.Context(), txn.ID)
	if err != nil || saved.Memo.String != "a fictional memo" {
		t.Errorf("the memo is %q (%v), want the edit saved", saved.Memo.String, err)
	}
	got, err := a.services.Transaction.GetSplits(t.Context(), txn.ID)
	if err != nil || len(got) != 2 {
		t.Fatalf("%d lines (%v), want 2", len(got), err)
	}
	kept := false
	for _, sp := range got {
		kept = kept || sp.TransferAccountID.ID == closed.ID && sp.TransferID == line.TransferID && sp.Amount.Equal(line.Amount)
	}
	if !kept {
		t.Errorf("the lines are %+v, %+v, want the transfer to the closed account kept", *got[0], *got[1])
	}
}

// splitSchedule is a schedule of 100 from Checking: 60 to the 401k and 40 to
// Old Bank, which closes.
func (env *closedSchedEnv) splitSchedule(t *testing.T) *scheduled.Transaction {
	t.Helper()
	st := scheduled.NewTransactionWithAmount(env.checking.ID, scheduled.FrequencyMonthly, types.Today(), types.MustNewMoney("-100"))
	st.Splits = scheduled.SplitCollection{
		scheduled.NewTransferSplit(st.ID, env.retire.ID, types.MustNewMoney("-60")),
		scheduled.NewTransferSplit(st.ID, env.oldBank.ID, types.MustNewMoney("-40")),
	}
	env.save(t, st)
	return st
}

// openLines opens Edit Schedule and goes on to the split editor.
func (env *closedSchedEnv) openLines(t *testing.T) *SplitDialog {
	t.Helper()
	env.openEdit(t)
	env.submit(t)
	if !env.app.split.IsVisible() {
		t.Fatal("the split editor did not open")
	}
	return env.app.split.editor
}

func TestEditSchedule_KeepsATransferLineToAClosedAccount(t *testing.T) {
	env := newClosedSchedEnv(t)
	st := env.splitSchedule(t)
	sd := env.openLines(t)
	// The form's own pickers do not offer the closed account.
	for _, option := range sd.transferAccountOptions[:len(sd.transferAccountOptions)-1] {
		if strings.Contains(option, "Old Bank") {
			t.Errorf("the open accounts have %q", option)
		}
	}
	_, cmd := env.app.splitDialogAction(dialog.DialogActionSubmit)
	if cmd == nil {
		t.Fatalf("Save refused the lines: %s", sd.ErrorMsg())
	}
	env.run(t, cmd)

	targets := map[types.ID]string{}
	for _, sp := range env.reload(t, st.ID).Splits {
		targets[sp.TransferAccountID.ID] = sp.Amount.String()
	}
	if targets[env.oldBank.ID] != "-40" || targets[env.retire.ID] != "-60" {
		t.Errorf("the lines transfer %v, want 40 to Old Bank and 60 to the 401k", targets)
	}
}

// TestSplitEditor_NoOtherLineTakesTheClosedAccount: the picker shows the
// closed account of one line, but a closed account takes no new transfer.
func TestSplitEditor_NoOtherLineTakesTheClosedAccount(t *testing.T) {
	env := newClosedSchedEnv(t)
	env.splitSchedule(t)
	sd := env.openLines(t)
	for i := range sd.rows {
		sd.rows[i].transferMode, sd.rows[i].accountIndex = true, len(sd.transferAccountIDs)-1
	}
	_, cmd := env.app.splitDialogAction(dialog.DialogActionSubmit)
	if want := "split 1: Old Bank is closed: pick an open account"; cmd != nil || sd.ErrorMsg() != want {
		t.Errorf("Save gave a command (%v) and the error %q, want only %q", cmd != nil, sd.ErrorMsg(), want)
	}
}

// TestSplitEditor_OffersOnlyTheClosedAccountOfALine: another closed account,
// which no line transfers to, is not in the picker.
func TestSplitEditor_OffersOnlyTheClosedAccountOfALine(t *testing.T) {
	env := newClosedSchedEnv(t)
	other := account.NewAccount("Other Closed Bank", account.TypeChecking, "USD", types.ZeroMoney, types.Today())
	if err := env.accountSvc.Create(t.Context(), other); err != nil {
		t.Fatal(err)
	}
	if err := env.accountSvc.Close(t.Context(), other.ID, types.Today()); err != nil {
		t.Fatal(err)
	}
	env.splitSchedule(t)
	sd := env.openLines(t)
	if !slices.ContainsFunc(sd.closedTargets, func(acct *account.Account) bool { return acct.ID == other.ID }) {
		t.Fatal("the editor did not get the other closed account, so this test checks nothing")
	}
	if !slices.Contains(sd.transferAccountIDs, env.oldBank.ID) {
		t.Errorf("the picker offers %q, want the closed account of the line in it", sd.transferAccountOptions)
	}
	if slices.Contains(sd.transferAccountIDs, other.ID) {
		t.Errorf("the picker offers %q, want no closed account that no line has", sd.transferAccountOptions)
	}
}

// TestPreview_ShowsATransferLineToAClosedAccount: the preview of a post shows
// the same line. The post itself refuses the closed account.
func TestPreview_ShowsATransferLineToAClosedAccount(t *testing.T) {
	env := newClosedSchedEnv(t)
	st := env.splitSchedule(t)
	accounts, err := env.accountSvc.List(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	p := NewSchedulePreviewDialog(st, accounts, nil, env.categoryOptions, env.categoryIDs, nil)
	if got, want := p.splitDialog.rowLabel(p.splitDialog.rows[1]), transferSentinelLabel+" Old Bank (closed)"; got != want {
		t.Errorf("the line shows %q, want %q", got, want)
	}
}
