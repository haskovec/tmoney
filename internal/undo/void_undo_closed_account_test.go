package undo_test

import (
	"errors"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// TestVoidTransactionCommand_UndoRefusedWhileAccountClosed (MED-07): a void
// zeroes a row, and an account closes only when it holds nothing, so the void
// can be the reason that the account could close. The undo of the void while
// the account is closed used to give the closed account its balance back. It
// is refused, and the row stays void. In the order of the undo stack, the
// undo of the close comes first and opens the account again, and then the
// undo of the void writes the row back.
func TestVoidTransactionCommand_UndoRefusedWhileAccountClosed(t *testing.T) {
	t.Parallel()
	database := createTestDB(t)
	accountRepo := account.NewRepository(database)
	accountSvc := account.NewService(accountRepo, database)
	txnSvc := transaction.NewService(transaction.NewRepository(database), transaction.NewSplitRepository(database),
		payee.NewRepository(database), accountRepo, nil, database)

	acct := account.NewAccount("Fictional Checking", account.TypeChecking, "USD", types.ZeroMoney,
		types.NewDate(2020, time.January, 1))
	if err := accountSvc.Create(t.Context(), acct); err != nil {
		t.Fatalf("Create account: %v", err)
	}
	txn := transaction.NewTransaction(acct.ID, types.NewDate(2020, time.February, 1), types.MustNewMoney("-50.00"))
	txn.SetMemo("Fictional Hardware")
	if err := txnSvc.Create(t.Context(), txn); err != nil {
		t.Fatalf("Create transaction: %v", err)
	}

	m := undo.NewManager()
	voidCmd := undo.NewVoidTransactionCommand(txnSvc, txn.ID)
	if err := m.Execute(t.Context(), voidCmd); err != nil {
		t.Fatalf("void: %v", err)
	}
	if err := m.Execute(t.Context(), undo.NewCloseAccountCommand(accountSvc, acct.ID, types.NewDate(2020, time.March, 1))); err != nil {
		t.Fatalf("close (the void left the account empty): %v", err)
	}

	err := voidCmd.Undo(t.Context())
	if _, ok := errors.AsType[*account.AccountClosedError](err); !ok {
		t.Fatalf("undo of the void while the account is closed = %v (%T); want *account.AccountClosedError", err, err)
	}
	if got, err := txnSvc.GetByID(t.Context(), txn.ID); err != nil || !got.IsVoid() || !got.Amount.IsZero() {
		t.Fatalf("row after the refused undo = %+v, %v; want it void with a zero amount", got, err)
	}

	for _, want := range []string{"Close account", "Void transaction"} {
		desc, err := m.Undo(t.Context())
		if err != nil {
			t.Fatalf("undo of %q: %v", want, err)
		}
		if desc != want {
			t.Errorf("undo = %q, want %q", desc, want)
		}
	}
	got, err := txnSvc.GetByID(t.Context(), txn.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if got.IsVoid() || !got.Amount.Equal(types.MustNewMoney("-50.00")) || got.Memo.String != "Fictional Hardware" {
		t.Errorf("row after both undos = status %s, amount %s, memo %q; want uncleared, -50.00, Fictional Hardware",
			got.Status, got.Amount, got.Memo.String)
	}
}
