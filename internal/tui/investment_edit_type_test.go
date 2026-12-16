package tui

import (
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// newEditTypeEnv is an App whose investment account holds 10 cleared shares
// from one buy.
func newEditTypeEnv(t *testing.T) (*invRegTransferEnv, *security.Security, *investment.Transaction) {
	t.Helper()
	env := newInvRegTransferEnv(t, account.TypeChecking)
	env.app.services = *env.svc
	sec := security.NewSecurity("EDTT", "Edit Type Corp", security.TypeStock)
	if err := env.svc.Security.Create(sec); err != nil {
		t.Fatalf("create security: %v", err)
	}
	price := types.MustNewMoney("75.00")
	buy, err := env.svc.Investment.Buy(env.brokerage.ID, sec.ID, types.NewDate(2024, time.June, 3), types.MustNewQuantity("10"), nil, &price, types.ZeroMoney, "")
	if err != nil {
		t.Fatalf("buy: %v", err)
	}
	if err := env.svc.Investment.SetClearedStatus(buy.ID, true); err != nil {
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
	saved, ok := cmd().(cashOperationDialogSavedMsg)
	if !ok {
		t.Fatalf("save gave %+v, want a cashOperationDialogSavedMsg", saved)
	}

	row, err := env.svc.InvestmentValuation.GetTransaction(saved.savedID)
	if err != nil {
		t.Fatalf("load the deposit: %v", err)
	}
	if row.Type != investment.TransactionTypeDeposit || row.TotalAmount.String() != "750" {
		t.Errorf("the saved row is a %s of %s, want a deposit of 750", row.Type, row.TotalAmount)
	}
	if row.Status != investment.TransactionStatusCleared {
		t.Errorf("status after the edit = %s, want cleared", row.Status)
	}
	total, err := env.svc.Investment.TotalSharesForSecurity(sec.ID)
	if err != nil {
		t.Fatalf("TotalSharesForSecurity: %v", err)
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
	if err := env.svc.Security.Create(target); err != nil {
		t.Fatalf("create security: %v", err)
	}
	ratio, err := investment.ParseParamDecimal("1")
	if err != nil {
		t.Fatalf("ratio: %v", err)
	}
	if _, err := env.svc.CorporateAction.Merger(sec.ID, target.ID, types.NewDate(2024, time.July, 1), investment.MergerParams{ExchangeRatio: ratio}); err != nil {
		t.Fatalf("merger: %v", err)
	}
	typ := investment.TransactionTypeExchange
	rows, err := env.svc.InvestmentValuation.ListTransactions(env.brokerage.ID, investment.TransactionFilter{Type: &typ})
	if err != nil || len(rows) != 1 {
		t.Fatalf("exchange rows = %d, %v; want 1", len(rows), err)
	}

	a.investmentEditTxnID = rows[0].ID
	dispatchType(t, a, investment.TransactionTypeDeposit)
	if a.cashOperation.dlg != nil {
		t.Error("no dialog should open for an exchange row")
	}
	if len(a.statusbar.Notifications()) == 0 {
		t.Error("expected a notification")
	}
}
