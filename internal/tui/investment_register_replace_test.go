package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/tui/sidebar"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// newReplaceEnv builds an App on a real database with a brokerage and a
// checking account, and puts row on the brokerage register as the row being
// edited. row gets the database too, for a test that must write a stored state
// that no service writes.
func newReplaceEnv(t *testing.T, row func(svc *app.Services, database *db.DB, brokerageID types.ID) *investment.Transaction) (*App, *app.Services, *account.Account, *account.Account, *investment.Transaction) {
	t.Helper()
	database := dbtest.New(t)
	svc := app.NewServices(database)
	mk := func(name string, at account.Type) *account.Account {
		a := account.NewAccount(name, at, "USD", types.MustNewMoney("1000.00"), types.NewDate(2019, time.January, 1))
		if err := svc.Account.Create(a); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		return a
	}
	brokerage := mk("Northwind Brokerage", account.TypeInvestment)
	checking := mk("Checking", account.TypeChecking)
	r := row(svc, database, brokerage.ID)

	a := &App{
		currentView: ViewInvestmentRegister,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
		services:    *svc,
		undoManager: undo.NewManager(),
		investmentRegister: investmentRegisterViewState{data: &investmentRegisterData{
			account:      brokerage,
			transactions: []*investment.Transaction{r},
		}},
		investmentEditTxnID: r.ID,
	}
	return a, svc, brokerage, checking, r
}

func withdrawalRow(t *testing.T) func(*app.Services, *db.DB, types.ID) *investment.Transaction {
	return func(svc *app.Services, _ *db.DB, acctID types.ID) *investment.Transaction {
		wd, err := svc.Investment.Withdrawal(acctID, types.NewDate(2019, time.December, 19), types.MustNewMoney("400.00"), "to checking")
		if err != nil {
			t.Fatal(err)
		}
		return wd
	}
}

func TestEditWithdrawal_ToTransferCash_ReplacesRow(t *testing.T) {
	a, svc, brokerage, checking, wd := newReplaceEnv(t, withdrawalRow(t))

	dispatchType(t, a, investment.TransactionTypeTransferCash)

	d := a.transfer.dlg
	if d == nil || !d.IsVisible() {
		t.Fatal("the transfer dialog did not open")
	}
	if d.Title() != "Change to Transfer" {
		t.Errorf("title = %q, want %q", d.Title(), "Change to Transfer")
	}
	fields := d.Fields()
	if got := fields[0].SelectedOption(); got != brokerage.Name {
		t.Errorf("From = %q, want %q", got, brokerage.Name)
	}
	if got := fields[1].SelectedOption(); got != checking.Name {
		t.Errorf("To = %q, want %q", got, checking.Name)
	}
	if fields[2].Value != "400.00" {
		t.Errorf("Amount = %q, want 400.00", fields[2].Value)
	}
	if fields[3].Value != "12/19/2019" {
		t.Errorf("Date = %q, want 12/19/2019", fields[3].Value)
	}
	if fields[4].Value != "to checking" {
		t.Errorf("Memo = %q, want %q", fields[4].Value, "to checking")
	}

	runCmd(t, a, a.transfer.submit(a.transferDeps(), brokerage.ID), 1)

	if _, err := svc.InvestmentValuation.GetTransaction(wd.ID); err == nil {
		t.Error("the withdrawal row should be replaced")
	}
	rows, err := svc.InvestmentValuation.ListTransactions(brokerage.ID, investment.TransactionFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Type != investment.TransactionTypeTransferCash || !rows[0].TransferID.Valid {
		t.Fatalf("brokerage rows = %+v, want one linked transfer_cash row", rows)
	}
	if !rows[0].TotalAmount.Equal(types.MustNewMoney("-400.00")) {
		t.Errorf("leg amount = %s, want -400.00", rows[0].TotalAmount)
	}
}

func TestEditDeposit_ToTransferCash_PutsAccountOnToSide(t *testing.T) {
	a, _, brokerage, checking, _ := newReplaceEnv(t, func(svc *app.Services, _ *db.DB, acctID types.ID) *investment.Transaction {
		dep, err := svc.Investment.Deposit(acctID, types.NewDate(2019, time.December, 19), types.MustNewMoney("250.00"), "")
		if err != nil {
			t.Fatal(err)
		}
		return dep
	})

	dispatchType(t, a, investment.TransactionTypeTransferCash)

	fields := a.transfer.dlg.Fields()
	if got := fields[0].SelectedOption(); got != checking.Name {
		t.Errorf("From = %q, want %q", got, checking.Name)
	}
	if got := fields[1].SelectedOption(); got != brokerage.Name {
		t.Errorf("To = %q, want %q", got, brokerage.Name)
	}
}

// From and To are combos, and Tab commits the highlighted row. A withdrawal
// puts the accounts in the reverse of the default order, so tabbing through
// them must keep the pre-filled accounts, not the defaults.
func TestEditWithdrawal_ToTransferCash_TabKeepsAccounts(t *testing.T) {
	a, _, brokerage, checking, _ := newReplaceEnv(t, withdrawalRow(t))

	dispatchType(t, a, investment.TransactionTypeTransferCash)

	d := a.transfer.dlg
	d.SetFocusIndex(0)
	d.HandleKey(tea.KeyPressMsg{Code: tea.KeyTab})
	d.HandleKey(tea.KeyPressMsg{Code: tea.KeyTab})

	fields := d.Fields()
	if got := fields[0].SelectedOption(); got != brokerage.Name {
		t.Errorf("From = %q, want %q", got, brokerage.Name)
	}
	if got := fields[1].SelectedOption(); got != checking.Name {
		t.Errorf("To = %q, want %q", got, checking.Name)
	}
}

// Only a Deposit or a Withdrawal can become a transfer. Other rows get a
// notification, not a dialog that fails on save.
func TestEditFee_ToTransferCash_Refused(t *testing.T) {
	a, _, _, _, _ := newReplaceEnv(t, func(svc *app.Services, _ *db.DB, acctID types.ID) *investment.Transaction {
		fee, err := svc.Investment.Fee(acctID, types.NewDate(2019, time.December, 19), types.MustNewMoney("5.00"), "")
		if err != nil {
			t.Fatal(err)
		}
		return fee
	})

	dispatchType(t, a, investment.TransactionTypeTransferCash)

	if a.transfer.dlg != nil {
		t.Error("no transfer dialog should open for a fee")
	}
	if len(a.statusbar.Notifications()) == 0 {
		t.Error("expected a notification")
	}
}

// A reconciled Deposit or Withdrawal cannot become a transfer:
// transfer.Service.ReplaceWithTransfer refuses it. The register says so before
// it opens the dialog, and the row stays as it was.
func TestEditReconciledRow_ToTransferCash_Refused(t *testing.T) {
	for _, rowType := range []investment.TransactionType{investment.TransactionTypeDeposit, investment.TransactionTypeWithdrawal} {
		t.Run(rowType.String(), func(t *testing.T) {
			a, svc, _, _, row := newReplaceEnv(t, func(svc *app.Services, database *db.DB, acctID types.ID) *investment.Transaction {
				date, amount := types.NewDate(2019, time.December, 19), types.MustNewMoney("250.00")
				var r *investment.Transaction
				var err error
				if rowType == investment.TransactionTypeDeposit {
					r, err = svc.Investment.Deposit(acctID, date, amount, "")
				} else {
					r, err = svc.Investment.Withdrawal(acctID, date, amount, "")
				}
				if err != nil {
					t.Fatal(err)
				}
				// No service reconciles an investment row; a row moved from an
				// older file can be reconciled.
				if err := investment.NewRepository(database).UpdateStatus(r.ID, investment.TransactionStatusReconciled); err != nil {
					t.Fatal(err)
				}
				return r
			})

			dispatchType(t, a, investment.TransactionTypeTransferCash)

			if a.transfer.dlg != nil {
				t.Error("no transfer dialog should open for a reconciled row")
			}
			notes := a.statusbar.Notifications()
			if len(notes) == 0 || !strings.Contains(notes[len(notes)-1].Text, "reconciled") {
				t.Errorf("notifications = %+v, want one that names the reconciled row", notes)
			}
			got, err := svc.InvestmentValuation.GetTransaction(row.ID)
			if err != nil {
				t.Fatalf("the row is gone: %v", err)
			}
			if got.Type != rowType || !got.IsReconciled() {
				t.Errorf("row = %s %s, want reconciled %s", got.Status, got.Type, rowType)
			}
		})
	}
}
