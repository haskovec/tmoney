package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/types"
)

// newEditTypeEnv is an App whose investment account holds 10 cleared shares
// from one buy.
func newEditTypeEnv(t *testing.T) (*invRegTransferEnv, *security.Security, *investment.Transaction) {
	t.Helper()
	env := newInvRegTransferEnv(t, account.TypeChecking)
	env.app.services = *env.svc
	sec := security.NewSecurity("EDTT", "Edit Type Corp", security.TypeStock)
	if err := env.svc.Security.Create(t.Context(), sec); err != nil {
		t.Fatalf("create security: %v", err)
	}
	price := types.MustNewMoney("75.00")
	buy, err := env.svc.Investment.Buy(t.Context(), env.brokerage.ID, sec.ID, types.NewDate(2024, time.June, 3), types.MustNewQuantity("10"), nil, &price, types.ZeroMoney, "")
	if err != nil {
		t.Fatalf("buy: %v", err)
	}
	if err := env.svc.Investment.SetClearedStatus(t.Context(), buy.ID, true); err != nil {
		t.Fatalf("clear the buy: %v", err)
	}
	return env, sec, buy
}

// HIGH-18: the Edit Transaction picker can turn a buy into a deposit. The save
// deleted the buy and left its shares in the position, and every edit in the
// TUI set a cleared row back to pending.
func TestEditBuy_ToDeposit_TakesTheSharesBack(t *testing.T) {
	env, sec, buy := newEditTypeEnv(t)
	a := env.app
	a.investmentEditTxnID = buy.ID
	dispatchType(t, a, investment.TransactionTypeDeposit)
	if a.cashOperation.dlg == nil {
		t.Fatal("the deposit dialog did not open")
	}

	_, cmd := a.submitCashOperationDialog()
	if cmd == nil {
		t.Fatal("the dialog did not save")
	}
	saved, ok := savedReply(cmd()).(cashOperationDialogSavedMsg)
	if !ok {
		t.Fatalf("save gave %+v, want a cashOperationDialogSavedMsg", saved)
	}

	row, err := env.svc.InvestmentValuation.GetTransaction(t.Context(), saved.savedID)
	if err != nil {
		t.Fatalf("load the deposit: %v", err)
	}
	if row.Type != investment.TransactionTypeDeposit || row.TotalAmount.String() != "750" {
		t.Errorf("the saved row is a %s of %s, want a deposit of 750", row.Type, row.TotalAmount)
	}
	if row.Status != investment.TransactionStatusCleared {
		t.Errorf("status after the edit = %s, want cleared", row.Status)
	}
	total, err := totalShares(env.svc.Investment, sec.ID)
	if err != nil {
		t.Fatalf("totalShares: %v", err)
	}
	if !total.IsZero() {
		t.Errorf("the account still holds %s shares with no buy", total)
	}
}

// A corporate action made an exchange row, so no dialog opens to edit it.
func TestEditExchangeRow_Refused(t *testing.T) {
	env, sec, _ := newEditTypeEnv(t)
	a := env.app
	target := security.NewSecurity("EDTU", "Edit Target Corp", security.TypeStock)
	if err := env.svc.Security.Create(t.Context(), target); err != nil {
		t.Fatalf("create security: %v", err)
	}
	ratio, err := investment.ParseParamDecimal("1")
	if err != nil {
		t.Fatalf("ratio: %v", err)
	}
	if _, err := env.svc.CorporateAction.Merger(t.Context(), sec.ID, target.ID, types.NewDate(2024, time.July, 1), investment.MergerParams{ExchangeRatio: ratio}); err != nil {
		t.Fatalf("merger: %v", err)
	}
	typ := investment.TransactionTypeExchange
	rows, err := env.svc.InvestmentValuation.ListTransactions(t.Context(), env.brokerage.ID, investment.TransactionFilter{Type: &typ})
	if err != nil || len(rows) != 1 {
		t.Fatalf("exchange rows = %d, %v; want 1", len(rows), err)
	}

	wantLocked(t, a, rows[0], "corporate action")
}

// wantLocked selects row in the investment register and checks that Enter and
// d open no dialog and say why.
func wantLocked(t *testing.T, a *App, row *investment.Transaction, why string) {
	t.Helper()
	selectInvestmentRow(a, row)
	for _, key := range []tea.KeyPressMsg{{Code: tea.KeyEnter}, {Code: 'd', Text: "d"}} {
		a.handleInvestmentRegisterKeys(key)
		if a.investmentTypeSelector != nil || a.confirm.action != nil {
			t.Fatalf("%s opened a dialog for a %s %s row", key, row.Status, row.Type)
		}
		wantNotice(t, a, why)
	}
}

// selectInvestmentRow makes row the one selected row of the investment
// register.
func selectInvestmentRow(a *App, row *investment.Transaction) {
	a.investmentRegister.data.transactions = []*investment.Transaction{row}
	a.investmentRegister.buildTable(a.styles)
	a.sidebar.SetFocused(false)
	a.investmentRegister.table.SetFocused(true)
}

// wantNotice checks that the last notification holds text, and removes all of
// them.
func wantNotice(t *testing.T, a *App, text string) {
	t.Helper()
	notes := a.statusbar.Notifications()
	if len(notes) == 0 || !strings.Contains(notes[len(notes)-1].Text, text) {
		t.Errorf("notifications = %+v, want one that contains %q", notes, text)
	}
	a.statusbar.ClearNotifications()
}

// No dialog opens for a reconciled row: the services refuse every change of
// it, so a dialog could only fail on save.
func TestReconciledInvestmentRow_Locked(t *testing.T) {
	env, sec, buy := newEditTypeEnv(t)
	a := env.app
	day, amount := types.NewDate(2024, time.June, 4), types.MustNewMoney("5.00")
	dividend, err := env.svc.Investment.Dividend(t.Context(), env.brokerage.ID, sec.ID, day, amount, "")
	if err != nil {
		t.Fatalf("dividend: %v", err)
	}
	deposit, err := env.svc.Investment.Deposit(t.Context(), env.brokerage.ID, day, amount, "")
	if err != nil {
		t.Fatalf("deposit: %v", err)
	}
	for _, id := range []types.ID{buy.ID, dividend.ID, deposit.ID, env.invLegID} {
		// No service reconciles an investment row; a row of an older file
		// can be reconciled.
		if err := investment.NewRepository(env.db).UpdateStatus(t.Context(), id, investment.TransactionStatusReconciled); err != nil {
			t.Fatalf("UpdateStatus: %v", err)
		}
		row, err := env.svc.InvestmentValuation.GetTransaction(t.Context(), id)
		if err != nil {
			t.Fatalf("load the row: %v", err)
		}
		wantLocked(t, a, row, "reconciled")

		if _, cmd := a.handleInvestmentRegisterKeys(tea.KeyPressMsg{Code: 'c', Text: "c"}); cmd != nil {
			t.Errorf("c made a command for a reconciled %s row", row.Type)
		}
		wantNotice(t, a, "reconciled")
	}
}

// The save of a transfer edit refuses the pair when the other account's side
// is reconciled, or when the other account is closed. The register shows only
// its own row, so the dialog used to open and fail on save.
func TestEditTransfer_RefusedBeforeTheDialog(t *testing.T) {
	for name, lock := range map[string]func(t *testing.T, env *invRegTransferEnv){
		"other side reconciled": func(t *testing.T, env *invRegTransferEnv) {
			if err := transaction.NewRepository(env.db).UpdateStatus(t.Context(), env.regLegID, transaction.StatusReconciled); err != nil {
				t.Fatalf("UpdateStatus: %v", err)
			}
		},
		"other account closed": func(t *testing.T, env *invRegTransferEnv) {
			env.other.Close(types.NewDate(2024, time.December, 31))
			if err := account.NewRepository(env.db).Update(t.Context(), env.other); err != nil {
				t.Fatalf("close the other account: %v", err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			env := newInvRegTransferEnv(t, account.TypeChecking)
			a := env.app
			a.services = *env.svc
			lock(t, env)

			row, err := env.svc.InvestmentValuation.GetTransaction(t.Context(), env.invLegID)
			if err != nil {
				t.Fatalf("load the row: %v", err)
			}
			selectInvestmentRow(a, row)
			a.handleInvestmentRegisterKeys(tea.KeyPressMsg{Code: tea.KeyEnter})
			if a.investmentTypeSelector == nil {
				t.Fatal("the type selector did not open")
			}
			_, cmd := a.investmentTypeSelectorAction(dialog.DialogActionSubmit)
			if cmd == nil {
				t.Fatal("the type selector made no command")
			}
			msg, refused := cmd().(errMsg)
			if !refused {
				t.Fatal("the transfer dialog loads, and its save can only fail")
			}
			a.Update(msg)
			if a.err == nil || a.transfer.dlg != nil {
				t.Errorf("err = %v, dialog = %v; want an error and no dialog", a.err, a.transfer.dlg)
			}
		})
	}
}

// totalShares sums the shares that each account holds in the security now, as
// SharesBySecurity gives them: the open lots of an account that tracks lots,
// and the stored position of one that does not.
func totalShares(svc *investment.Service, securityID types.ID) (types.Quantity, error) {
	held, err := svc.SharesBySecurity(context.Background(), securityID)
	total := types.ZeroQuantity
	for _, h := range held {
		total = total.Add(h.Shares)
	}
	return total, err
}
