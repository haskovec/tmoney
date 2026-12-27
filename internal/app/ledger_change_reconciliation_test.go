package app

import (
	"errors"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/types"
)

// An in-progress reconciliation lives on the register ledger. An investment
// account cannot open the reconcile view (StartReconciliation refuses it), so
// a session taken into the investment ledger could not be finished or
// cancelled, and it would block the account's delete. Both doors that move a
// register account into the investment ledger must refuse while a session is
// in progress, and let it through once the session is cancelled.
func TestLedgerChange_RefusedWhileReconciling(t *testing.T) {
	svc, _ := newDeleteEnv(t)
	acct := createAccount(t, svc, "Contoso Checking", account.TypeChecking)
	if _, err := svc.Reconciliation.StartReconciliation(t.Context(), acct.ID, types.NewDate(2024, time.February, 1), types.ZeroMoney); err != nil {
		t.Fatal(err)
	}

	_, err := svc.Transfer.PlanAccountTypeChange(t.Context(), acct.ID, account.TypeInvestment)
	var refused *transfer.LedgerMoveRefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("PlanAccountTypeChange() error = %v, want LedgerMoveRefusedError", err)
	}
	if refused.Rows != 1 {
		t.Errorf("refused rows = %d, want 1", refused.Rows)
	}

	edited := *acct
	edited.Type = account.TypeInvestment
	err = svc.Account.Update(t.Context(), &edited)
	var guard *account.LedgerChangeError
	if !errors.As(err, &guard) {
		t.Fatalf("Update() error = %v, want LedgerChangeError", err)
	}
	if guard.Rows != 1 {
		t.Errorf("guard rows = %d, want 1", guard.Rows)
	}

	got, err := svc.Account.GetByID(t.Context(), acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Type != account.TypeChecking {
		t.Errorf("type = %s after a refused change, want %s", got.Type, account.TypeChecking)
	}
	if s, err := svc.Reconciliation.GetActiveSession(t.Context(), acct.ID); err != nil || s == nil {
		t.Fatalf("the active session is gone: %v, %v", s, err)
	}

	if err := svc.Reconciliation.CancelReconciliation(t.Context(), acct.ID); err != nil {
		t.Fatal(err)
	}
	plan, err := svc.Transfer.PlanAccountTypeChange(t.Context(), acct.ID, account.TypeInvestment)
	if err != nil {
		t.Fatalf("PlanAccountTypeChange() after cancel: %v", err)
	}
	edited = *got
	edited.Type = account.TypeInvestment
	if err := svc.Transfer.ChangeAccountType(t.Context(), plan, &edited); err != nil {
		t.Fatalf("ChangeAccountType() after cancel: %v", err)
	}
}

// A completed session is history: it blocks no delete (Delete removes it with
// the account) and no write reads it on an investment account. It does not
// refuse the change, because no user verb removes a completed session, so a
// refusal would hold the account in its type for good.
func TestLedgerChange_CompletedReconciliationDoesNotRefuse(t *testing.T) {
	svc, _ := newDeleteEnv(t)
	acct := createAccount(t, svc, "Contoso Checking", account.TypeChecking)
	if _, err := svc.Reconciliation.StartReconciliation(t.Context(), acct.ID, types.NewDate(2024, time.February, 1), types.ZeroMoney); err != nil {
		t.Fatal(err)
	}
	if err := svc.Reconciliation.FinishReconciliation(t.Context(), acct.ID, nil, false); err != nil {
		t.Fatal(err)
	}

	edited := *acct
	edited.Type = account.TypeInvestment
	if err := svc.Account.Update(t.Context(), &edited); err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	assertDeleted(t, svc, acct)
}
