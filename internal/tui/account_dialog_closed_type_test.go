package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/tui/sidebar"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

// TestEditAccountDialog_ClosedAccountTypeIsLocked pins that the Type field of
// a closed account does not change, as the opening balance and the opening
// date do not: the type of a closed account is locked
// (account.LockedWhileClosedError). The message line says so, and a key on
// the field keeps the stored type, so the fields that the type shows (the
// credit limit of a card) stay as they are.
func TestEditAccountDialog_ClosedAccountTypeIsLocked(t *testing.T) {
	acct := account.NewAccount("Maple Card", account.TypeCreditCard, "USD", types.ZeroMoney, types.MustParseDate("2024-01-10"))
	acct.SetCreditLimit(types.MustNewMoney("5000.00"))
	acct.Close(types.MustParseDate("2024-06-30"))

	a := &App{
		currentView: ViewDashboard,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
		acct: acctSurface{
			modalSurface: modalSurface{dlg: buildEditAccountDialog(acct)},
			data:         &accountDialogData{mode: accountDialogModeEdit, account: acct},
		},
	}
	if msg := a.acct.dlg.Message(); !strings.Contains(msg, "Type") || !strings.Contains(msg, "locked") {
		t.Errorf("message = %q, want a lock hint that names the type", msg)
	}

	a.acct.dlg.SetFocusIndex(acctFieldType)
	if f := a.acct.dlg.FocusedField(); f == nil || f.Label != "Type" {
		t.Fatalf("focused field = %v, want Type", f)
	}
	for _, key := range []tea.KeyPressMsg{{Code: tea.KeyDown}, {Code: tea.KeyUp}, {Code: tea.KeyUp}} {
		a.handleAccountDialogKey(key)
		fields := a.acct.dlg.Fields()
		if got := accountTypeFromIndex(fields[acctFieldType].SelectedIndex); got != account.TypeCreditCard {
			t.Fatalf("type after a key = %s, want credit_card", got)
		}
		if fields[acctFieldCreditLimit].Hidden || fields[acctFieldCreditLimit].Value != "5000.00" {
			t.Fatalf("credit limit after a key: hidden %v, value %q", fields[acctFieldCreditLimit].Hidden, fields[acctFieldCreditLimit].Value)
		}
	}
}

// TestSubmitAccountDialog_ClosedAccountKeepsType pins that a save of a closed
// account writes its stored type, whatever the Type field holds. Before, a
// type change of a closed investment account opened the ledger move, which
// rewrote the rows of the frozen account into the register. The other fields
// of the edit are still saved.
func TestSubmitAccountDialog_ClosedAccountKeepsType(t *testing.T) {
	a, acct, invRepo, txnRepo := newLedgerMoveApp(t,
		invRow(investment.TransactionTypeDeposit, "250.00"),
		invRow(investment.TransactionTypeWithdrawal, "-250.00"),
	)
	acct.Close(types.MustParseDate("2024-06-30"))
	if err := account.NewRepository(a.db).Update(t.Context(), acct); err != nil {
		t.Fatal(err)
	}
	// newLedgerMoveApp put Hsa in the Type field.
	a.acct.dlg.Fields()[acctFieldNotes].Value = "archived"

	_, cmd := a.submitAccountDialog()
	if a.confirm.IsVisible() {
		t.Fatal("a closed account must not open the ledger move")
	}
	if cmd == nil {
		t.Fatal("expected the save command")
	}
	if msg, ok := savedReply(cmd()).(errMsg); ok {
		t.Fatalf("save: %v", msg.err)
	}

	got, err := a.services.Account.GetByID(t.Context(), acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Type != account.TypeHSAInvestment || got.Notes.String != "archived" || got.Active {
		t.Errorf("account = type %s, notes %q, active %v; want hsa_investment, archived, closed", got.Type, got.Notes.String, got.Active)
	}
	rows, _ := invRepo.ListByAccount(t.Context(), acct.ID, investment.TransactionFilter{})
	reg, _ := txnRepo.CountByAccount(t.Context(), acct.ID)
	if len(rows) != 2 || reg != 0 {
		t.Errorf("rows: inv %d reg %d, want 2 and 0", len(rows), reg)
	}
}
