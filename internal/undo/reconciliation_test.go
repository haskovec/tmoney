package undo_test

import (
	"errors"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/reconciliation"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

type reconTestEnv struct {
	reconSvc    *reconciliation.Service
	txnSvc      *transaction.Service
	txnRepo     *transaction.Repository
	accountRepo *account.Repository
}

func createReconTestEnv(t *testing.T) *reconTestEnv {
	t.Helper()
	database := dbtest.New(t)

	txnRepo := transaction.NewRepository(database)
	splitRepo := transaction.NewSplitRepository(database)
	payeeRepo := payee.NewRepository(database)
	accountRepo := account.NewRepository(database)
	reconRepo := reconciliation.NewRepository(database)

	txnSvc := transaction.NewService(txnRepo, splitRepo, payeeRepo, accountRepo, nil, database)
	transferSvc := transfer.NewService(txnRepo, investment.NewRepository(database), splitRepo, accountRepo,
		category.NewRepository(database), database)
	reconSvc := reconciliation.NewService(reconRepo, txnRepo, accountRepo, txnSvc, transferSvc, database)

	return &reconTestEnv{
		reconSvc:    reconSvc,
		txnSvc:      txnSvc,
		txnRepo:     txnRepo,
		accountRepo: accountRepo,
	}
}

func createReconTestAccount(t *testing.T, repo *account.Repository, name string, balance string) *account.Account {
	t.Helper()
	bal := types.MustNewMoney(balance)
	acct := account.NewAccount(name, account.TypeChecking, "USD", bal, types.NewDate(2024, 1, 1))
	if err := repo.Create(t.Context(), acct); err != nil {
		t.Fatalf("Failed to create test account: %v", err)
	}
	return acct
}

// =============================================================================
// FinishReconciliationCommand Tests
// =============================================================================

func TestFinishReconciliationCommand_ExecuteAndUndo(t *testing.T) {
	t.Parallel()
	t.Run("reconciles transactions and undoes them", func(t *testing.T) {
		env := createReconTestEnv(t)
		acct := createReconTestAccount(t, env.accountRepo, "Checking", "1000.00")

		// Create two transactions
		txn1 := transaction.NewTransaction(acct.ID, types.NewDate(2024, 1, 5), types.MustNewMoney("-100.00"))
		if err := env.txnSvc.Create(t.Context(), txn1); err != nil {
			t.Fatalf("Create txn1: %v", err)
		}

		txn2 := transaction.NewTransaction(acct.ID, types.NewDate(2024, 1, 10), types.MustNewMoney("-200.00"))
		if err := env.txnSvc.Create(t.Context(), txn2); err != nil {
			t.Fatalf("Create txn2: %v", err)
		}

		// Start reconciliation: 1000 - 100 - 200 = 700
		_, err := env.reconSvc.StartReconciliation(t.Context(), acct.ID, types.NewDate(2024, 1, 31), types.MustNewMoney("700.00"))
		if err != nil {
			t.Fatalf("StartReconciliation() error = %v", err)
		}

		cmd := undo.NewFinishReconciliationCommand(
			env.reconSvc, acct.ID, []types.ID{txn1.ID, txn2.ID},
		)

		// Execute: both transactions should be reconciled
		if err := cmd.Execute(t.Context()); err != nil {
			t.Fatalf("Execute() error = %v", err)
		}

		updated1, _ := env.txnSvc.GetByID(t.Context(), txn1.ID)
		updated2, _ := env.txnSvc.GetByID(t.Context(), txn2.ID)
		if !updated1.IsReconciled() {
			t.Error("txn1 should be reconciled after Execute")
		}
		if !updated2.IsReconciled() {
			t.Error("txn2 should be reconciled after Execute")
		}

		// Verify session is completed
		active, _ := env.reconSvc.GetActiveSession(t.Context(), acct.ID)
		if active != nil {
			t.Error("Session should be completed after Execute")
		}

		// Undo: both transactions should revert to uncleared
		if err := cmd.Undo(t.Context()); err != nil {
			t.Fatalf("Undo() error = %v", err)
		}

		restored1, _ := env.txnSvc.GetByID(t.Context(), txn1.ID)
		restored2, _ := env.txnSvc.GetByID(t.Context(), txn2.ID)
		if restored1.Status != transaction.StatusUncleared {
			t.Errorf("txn1 status = %s, want uncleared after Undo", restored1.Status)
		}
		if restored2.Status != transaction.StatusUncleared {
			t.Errorf("txn2 status = %s, want uncleared after Undo", restored2.Status)
		}

		// Session should be active again
		active, _ = env.reconSvc.GetActiveSession(t.Context(), acct.ID)
		if active == nil {
			t.Fatal("Session should be in_progress after Undo")
		}
		if !active.IsInProgress() {
			t.Error("Session should be in_progress after Undo")
		}
	})

	t.Run("preserves original cleared status on undo", func(t *testing.T) {
		env := createReconTestEnv(t)
		acct := createReconTestAccount(t, env.accountRepo, "Checking", "1000.00")

		// Create one uncleared and one cleared transaction
		txnUncleared := transaction.NewTransaction(acct.ID, types.NewDate(2024, 1, 5), types.MustNewMoney("-100.00"))
		if err := env.txnSvc.Create(t.Context(), txnUncleared); err != nil {
			t.Fatalf("Create txnUncleared: %v", err)
		}

		txnCleared := transaction.NewTransaction(acct.ID, types.NewDate(2024, 1, 10), types.MustNewMoney("-200.00"))
		if err := env.txnSvc.Create(t.Context(), txnCleared); err != nil {
			t.Fatalf("Create txnCleared: %v", err)
		}
		if err := env.txnSvc.ClearTransaction(t.Context(), txnCleared.ID); err != nil {
			t.Fatalf("Clear txnCleared: %v", err)
		}

		// Start reconciliation: 1000 - 100 - 200 = 700
		_, err := env.reconSvc.StartReconciliation(t.Context(), acct.ID, types.NewDate(2024, 1, 31), types.MustNewMoney("700.00"))
		if err != nil {
			t.Fatalf("StartReconciliation() error = %v", err)
		}

		cmd := undo.NewFinishReconciliationCommand(
			env.reconSvc, acct.ID, []types.ID{txnUncleared.ID, txnCleared.ID},
		)

		if err := cmd.Execute(t.Context()); err != nil {
			t.Fatalf("Execute() error = %v", err)
		}

		// Both should now be reconciled
		r1, _ := env.txnSvc.GetByID(t.Context(), txnUncleared.ID)
		r2, _ := env.txnSvc.GetByID(t.Context(), txnCleared.ID)
		if !r1.IsReconciled() || !r2.IsReconciled() {
			t.Fatal("Both transactions should be reconciled after Execute")
		}

		// Undo
		if err := cmd.Undo(t.Context()); err != nil {
			t.Fatalf("Undo() error = %v", err)
		}

		// Verify original statuses are preserved
		restored1, _ := env.txnSvc.GetByID(t.Context(), txnUncleared.ID)
		restored2, _ := env.txnSvc.GetByID(t.Context(), txnCleared.ID)

		if restored1.Status != transaction.StatusUncleared {
			t.Errorf("txnUncleared status = %s, want uncleared", restored1.Status)
		}
		if restored2.Status != transaction.StatusCleared {
			t.Errorf("txnCleared status = %s, want cleared", restored2.Status)
		}
	})

	t.Run("description includes transaction count", func(t *testing.T) {
		env := createReconTestEnv(t)
		acct := createReconTestAccount(t, env.accountRepo, "Checking", "1000.00")

		txn := transaction.NewTransaction(acct.ID, types.NewDate(2024, 1, 10), types.MustNewMoney("-200.00"))
		if err := env.txnSvc.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create: %v", err)
		}

		_, err := env.reconSvc.StartReconciliation(t.Context(), acct.ID, types.NewDate(2024, 1, 31), types.MustNewMoney("800.00"))
		if err != nil {
			t.Fatalf("StartReconciliation() error = %v", err)
		}

		cmd := undo.NewFinishReconciliationCommand(
			env.reconSvc, acct.ID, []types.ID{txn.ID},
		)

		if err := cmd.Execute(t.Context()); err != nil {
			t.Fatalf("Execute() error = %v", err)
		}

		desc := cmd.Description()
		expected := "Reconcile 1 transactions"
		if desc != expected {
			t.Errorf("Description() = %q, want %q", desc, expected)
		}
	})

	t.Run("redo works after undo", func(t *testing.T) {
		env := createReconTestEnv(t)
		acct := createReconTestAccount(t, env.accountRepo, "Checking", "1000.00")

		txn := transaction.NewTransaction(acct.ID, types.NewDate(2024, 1, 10), types.MustNewMoney("-200.00"))
		if err := env.txnSvc.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create: %v", err)
		}

		_, err := env.reconSvc.StartReconciliation(t.Context(), acct.ID, types.NewDate(2024, 1, 31), types.MustNewMoney("800.00"))
		if err != nil {
			t.Fatalf("StartReconciliation() error = %v", err)
		}

		manager := undo.NewManager()
		cmd := undo.NewFinishReconciliationCommand(
			env.reconSvc, acct.ID, []types.ID{txn.ID},
		)

		// Execute via manager
		if err := manager.Execute(t.Context(), cmd); err != nil {
			t.Fatalf("Manager.Execute() error = %v", err)
		}

		// Transaction should be reconciled
		updated, _ := env.txnSvc.GetByID(t.Context(), txn.ID)
		if !updated.IsReconciled() {
			t.Error("Transaction should be reconciled")
		}

		// Undo via manager
		_, err = manager.Undo(t.Context())
		if err != nil {
			t.Fatalf("Manager.Undo() error = %v", err)
		}

		// Transaction should be uncleared
		restored, _ := env.txnSvc.GetByID(t.Context(), txn.ID)
		if restored.Status != transaction.StatusUncleared {
			t.Errorf("After Undo: status = %s, want uncleared", restored.Status)
		}

		// Redo via manager
		_, err = manager.Redo(t.Context())
		if err != nil {
			t.Fatalf("Manager.Redo() error = %v", err)
		}

		// Transaction should be reconciled again
		redone, _ := env.txnSvc.GetByID(t.Context(), txn.ID)
		if !redone.IsReconciled() {
			t.Error("Transaction should be reconciled after Redo")
		}

		// Session should be completed again
		active, _ := env.reconSvc.GetActiveSession(t.Context(), acct.ID)
		if active != nil {
			t.Error("Session should be completed after Redo")
		}
	})

	t.Run("handles already reconciled transactions in list", func(t *testing.T) {
		env := createReconTestEnv(t)
		acct := createReconTestAccount(t, env.accountRepo, "Checking", "1000.00")

		// Pre-reconcile a transaction
		txnRecon := transaction.NewTransaction(acct.ID, types.NewDate(2024, 1, 5), types.MustNewMoney("-100.00"))
		if err := env.txnSvc.Create(t.Context(), txnRecon); err != nil {
			t.Fatalf("Create txnRecon: %v", err)
		}
		if err := env.txnRepo.UpdateStatus(t.Context(), txnRecon.ID, transaction.StatusReconciled); err != nil {
			t.Fatalf("Reconcile txnRecon: %v", err)
		}

		// New transaction to reconcile
		txnNew := transaction.NewTransaction(acct.ID, types.NewDate(2024, 1, 10), types.MustNewMoney("-200.00"))
		if err := env.txnSvc.Create(t.Context(), txnNew); err != nil {
			t.Fatalf("Create txnNew: %v", err)
		}

		// Statement: 1000 - 100 - 200 = 700
		_, err := env.reconSvc.StartReconciliation(t.Context(), acct.ID, types.NewDate(2024, 1, 31), types.MustNewMoney("700.00"))
		if err != nil {
			t.Fatalf("StartReconciliation() error = %v", err)
		}

		cmd := undo.NewFinishReconciliationCommand(
			env.reconSvc, acct.ID, []types.ID{txnRecon.ID, txnNew.ID},
		)

		if err := cmd.Execute(t.Context()); err != nil {
			t.Fatalf("Execute() error = %v", err)
		}

		// Undo - should only affect the newly reconciled transaction
		if err := cmd.Undo(t.Context()); err != nil {
			t.Fatalf("Undo() error = %v", err)
		}

		// txnRecon should still be reconciled (was already reconciled before)
		r1, _ := env.txnSvc.GetByID(t.Context(), txnRecon.ID)
		if !r1.IsReconciled() {
			t.Error("Pre-reconciled transaction should remain reconciled after Undo")
		}

		// txnNew should be uncleared
		r2, _ := env.txnSvc.GetByID(t.Context(), txnNew.ID)
		if r2.Status != transaction.StatusUncleared {
			t.Errorf("New transaction status = %s, want uncleared after Undo", r2.Status)
		}
	})
}

// TestFinishReconciliationCommand_UndoRefusedWhileAnotherSessionIsInProgress
// finishes a session through the manager and starts the next one. Before
// MED-12 the undo of the finish reopened the first session, so the account
// had two sessions in progress. The undo is now refused, writes nothing and
// stays on the undo stack; after a cancel of the new session it works, and a
// redo finishes the reopened session again.
func TestFinishReconciliationCommand_UndoRefusedWhileAnotherSessionIsInProgress(t *testing.T) {
	t.Parallel()
	env := createReconTestEnv(t)
	acct := createReconTestAccount(t, env.accountRepo, "Undo Checking", "1000.00")
	txn := transaction.NewTransaction(acct.ID, types.NewDate(2024, 1, 5), types.MustNewMoney("-100.00"))
	if err := env.txnSvc.Create(t.Context(), txn); err != nil {
		t.Fatalf("Create: %v", err)
	}

	first, err := env.reconSvc.StartReconciliation(t.Context(), acct.ID, types.NewDate(2024, 1, 31), types.MustNewMoney("900.00"))
	if err != nil {
		t.Fatalf("StartReconciliation: %v", err)
	}
	manager := undo.NewManager()
	if err := manager.Execute(t.Context(), undo.NewFinishReconciliationCommand(env.reconSvc, acct.ID, []types.ID{txn.ID})); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	second, err := env.reconSvc.StartReconciliation(t.Context(), acct.ID, types.NewDate(2024, 2, 29), types.MustNewMoney("900.00"))
	if err != nil {
		t.Fatalf("StartReconciliation: %v", err)
	}

	_, err = manager.Undo(t.Context())
	var inProgress *reconciliation.SessionInProgressError
	if !errors.As(err, &inProgress) || inProgress.SessionID != second.ID.String() {
		t.Fatalf("Undo error = %v, want SessionInProgressError for session %s", err, second.ID)
	}
	if !manager.CanUndo() || manager.UndoDescription() != "Reconcile 1 transactions" {
		t.Fatalf("after the refusal: CanUndo %v, UndoDescription %q; want the finish on the undo stack",
			manager.CanUndo(), manager.UndoDescription())
	}
	if got, _ := env.txnSvc.GetByID(t.Context(), txn.ID); !got.IsReconciled() {
		t.Fatalf("row status = %s after the refusal, want reconciled", got.Status)
	}
	if active, _ := env.reconSvc.GetActiveSession(t.Context(), acct.ID); active == nil || active.ID != second.ID {
		t.Fatalf("active session = %v after the refusal, want the second session", active)
	}

	if err := env.reconSvc.CancelReconciliation(t.Context(), acct.ID); err != nil {
		t.Fatalf("CancelReconciliation: %v", err)
	}
	if _, err := manager.Undo(t.Context()); err != nil {
		t.Fatalf("Undo after the cancel: %v", err)
	}
	if active, _ := env.reconSvc.GetActiveSession(t.Context(), acct.ID); active == nil || active.ID != first.ID {
		t.Fatalf("active session = %v after the undo, want the first session", active)
	}
	if got, _ := env.txnSvc.GetByID(t.Context(), txn.ID); got.Status != transaction.StatusUncleared {
		t.Fatalf("row status = %s after the undo, want uncleared", got.Status)
	}

	if _, err := manager.Redo(t.Context()); err != nil {
		t.Fatalf("Redo: %v", err)
	}
	if last, _ := env.reconSvc.GetLastCompletedSession(t.Context(), acct.ID); last == nil || last.ID != first.ID {
		t.Fatalf("last completed session = %v after the redo, want the first session", last)
	}
}

// TestFinishReconciliationCommand_RedoFinishesOnlyTheReopenedSession finishes
// a session, undoes the finish (which reopens the session) and cancels the
// session. Before the fix a redo then finished whatever session was active:
// a new session for another statement was finished with the rows that the
// user had checked for the first one. A redo now finishes only the session
// that its undo reopened. Else it refuses with SessionNotActiveError, writes
// nothing and stays on the redo stack.
func TestFinishReconciliationCommand_RedoFinishesOnlyTheReopenedSession(t *testing.T) {
	t.Parallel()
	for _, startAnother := range []bool{true, false} {
		name := "no session in progress"
		if startAnother {
			name = "another session in progress"
		}
		t.Run(name, func(t *testing.T) {
			env := createReconTestEnv(t)
			acct := createReconTestAccount(t, env.accountRepo, "Redo Checking", "1000.00")
			first := transaction.NewTransaction(acct.ID, types.NewDate(2024, 1, 5), types.MustNewMoney("-100.00"))
			second := transaction.NewTransaction(acct.ID, types.NewDate(2024, 2, 10), types.MustNewMoney("-50.00"))
			for _, txn := range []*transaction.Transaction{first, second} {
				if err := env.txnSvc.Create(t.Context(), txn); err != nil {
					t.Fatalf("Create: %v", err)
				}
			}

			session, err := env.reconSvc.StartReconciliation(t.Context(), acct.ID, types.NewDate(2024, 1, 31), types.MustNewMoney("900.00"))
			if err != nil {
				t.Fatalf("StartReconciliation: %v", err)
			}
			manager := undo.NewManager()
			if err := manager.Execute(t.Context(), undo.NewFinishReconciliationCommand(env.reconSvc, acct.ID, []types.ID{first.ID})); err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if _, err := manager.Undo(t.Context()); err != nil {
				t.Fatalf("Undo: %v", err)
			}
			if err := env.reconSvc.CancelReconciliation(t.Context(), acct.ID); err != nil {
				t.Fatalf("CancelReconciliation: %v", err)
			}
			var other *reconciliation.Session
			if startAnother {
				// Its balance matches the first row alone, so a finish of it
				// with the rows of the first session would pass the difference
				// check.
				other, err = env.reconSvc.StartReconciliation(t.Context(), acct.ID, types.NewDate(2024, 2, 29), types.MustNewMoney("900.00"))
				if err != nil {
					t.Fatalf("StartReconciliation: %v", err)
				}
			}

			_, err = manager.Redo(t.Context())
			var notActive *reconciliation.SessionNotActiveError
			if !errors.As(err, &notActive) || notActive.SessionID != session.ID.String() {
				t.Fatalf("Redo error = %v, want SessionNotActiveError for session %s", err, session.ID)
			}
			wantActive := ""
			if other != nil {
				wantActive = other.ID.String()
			}
			if notActive.ActiveSessionID != wantActive {
				t.Errorf("error names active session %q, want %q", notActive.ActiveSessionID, wantActive)
			}
			if !manager.CanRedo() {
				t.Error("the refused redo left the redo stack; want it kept")
			}

			active, err := env.reconSvc.GetActiveSession(t.Context(), acct.ID)
			if err != nil {
				t.Fatalf("GetActiveSession: %v", err)
			}
			switch {
			case other == nil && active != nil:
				t.Fatalf("active session = %v after the refused redo, want none", active)
			case other != nil && (active == nil || active.ID != other.ID || !active.IsInProgress() ||
				!active.StatementDate.Equal(other.StatementDate) || !active.StatementBalance.Equal(other.StatementBalance)):
				t.Fatalf("active session = %+v after the refused redo, want the other session unchanged %+v", active, other)
			}
			if last, _ := env.reconSvc.GetLastCompletedSession(t.Context(), acct.ID); last != nil {
				t.Fatalf("completed session %s after the refused redo, want none", last.ID)
			}
			for _, txn := range []*transaction.Transaction{first, second} {
				if got, _ := env.txnSvc.GetByID(t.Context(), txn.ID); got.Status != transaction.StatusUncleared {
					t.Fatalf("row %s status = %s after the refused redo, want uncleared", txn.ID, got.Status)
				}
			}
		})
	}
}
