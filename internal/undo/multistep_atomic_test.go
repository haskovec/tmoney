package undo_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// TestPostScheduledTransferCommand_FailedAmendWritesNothing posts a transfer
// occurrence from the preview with a one-off category that the transfer owner
// refuses (it is not on file). The post of the pair and the amend of its memo,
// status and category are one step (HIGH-36). Before, the post committed first
// and the amend failed after it: the pair stayed in the ledger with the
// template's values, the schedule stayed advanced, and the command was not on
// the undo stack, so the user could not undo the pair.
func TestPostScheduledTransferCommand_FailedAmendWritesNothing(t *testing.T) {
	t.Parallel()
	for _, to := range []account.Type{account.TypeSavings, account.TypeInvestment} {
		t.Run(string(to), func(t *testing.T) {
			t.Parallel()
			env := createScheduledTestEnv(t)
			checking := createScheduledTestAccount(t, env.accountRepo, "Contoso Checking")
			target := createTestAccountOfType(t, env.accountRepo, "Fabrikam "+string(to), to)

			st := scheduled.NewTransactionWithAmount(checking.ID, scheduled.FrequencyMonthly,
				types.Today(), types.MustNewMoney("-125.00"))
			st.SetTransfer(target.ID)
			if err := env.scheduledSvc.Create(t.Context(), st); err != nil {
				t.Fatalf("Create(): %v", err)
			}

			before := autoPostState(t, env.database)
			notOnFile := types.NullableID{ID: types.NewID(), Valid: true}
			cmd := undo.NewPostScheduledTransferCommand(
				env.database, env.scheduledSvc, env.txnSvc, env.transferSvc, st.ID, types.Today(),
				types.MustNewMoney("125.00"), "one-off memo", true, notOnFile,
			)
			m := undo.NewManager()
			if err := m.Execute(t.Context(), cmd); err == nil {
				t.Fatal("Execute() with a category that is not on file = nil, want an error")
			}
			assertAutoPostState(t, env.database, before, "after a post whose amend failed")
			if m.CanUndo() {
				t.Error("the failed post is on the undo stack")
			}
			if got := cmd.CreatedTransaction(); got != nil {
				t.Errorf("CreatedTransaction() = %s after a failed post, want nil", got.ID)
			}
		})
	}
}

// TestCompoundCommand_LoanUndoFailureRestoresAll undoes a "Create loan"
// compound (loan account, asset account, schedule) whose first step cannot be
// undone: a row was written to the loan account after the create, so the
// account cannot be deleted. The undo must leave the data as it was before the
// undo, its timestamps too: the steps run in one transaction, which rolls
// back (ARCH-03). Before, a step that failed was compensated by a redo of the
// steps that were undone, which wrote new rows.
func TestCompoundCommand_LoanUndoFailureRestoresAll(t *testing.T) {
	t.Parallel()
	env := createScheduledTestEnv(t)
	accountSvc := account.NewService(env.accountRepo, env.database)
	checking := createScheduledTestAccount(t, env.accountRepo, "Contoso Checking")

	opened := types.NewDate(2000, time.January, 1)
	loan := account.NewAccount("Fabrikam Auto Loan", account.TypeLoan, "USD", types.MustNewMoney("-9000.00"), opened)
	car := account.NewAccount("Fabrikam Car", account.TypeAsset, "USD", types.MustNewMoney("12000.00"), opened)
	st := scheduled.NewTransactionWithAmount(checking.ID, scheduled.FrequencyMonthly,
		types.Today(), types.MustNewMoney("-300.00"))
	st.SetTransfer(loan.ID)

	m := undo.NewManager()
	if err := m.Execute(t.Context(), undo.NewCompoundCommand(env.database, "Create loan",
		undo.NewCreateAccountCommand(accountSvc, loan),
		undo.NewCreateAccountCommand(accountSvc, car),
		undo.NewCreateScheduledTransactionCommand(env.scheduledSvc, st),
	)); err != nil {
		t.Fatalf("Execute(): %v", err)
	}

	// A row in the loan account: the account cannot be deleted now.
	payment := transaction.NewTransaction(loan.ID, types.Today(), types.MustNewMoney("300.00"))
	if err := env.txnSvc.Create(t.Context(), payment); err != nil {
		t.Fatalf("Create() payment: %v", err)
	}

	before := loanState(t, env.database)
	if _, err := m.Undo(t.Context()); err == nil {
		t.Fatal("Undo() of a loan whose account has a row = nil, want an error")
	}
	if got := loanState(t, env.database); got != before {
		t.Fatalf("the failed undo changed the data\ngot:\n%s\nwant:\n%s", got, before)
	}
	if !m.CanUndo() || m.CanRedo() {
		t.Errorf("after the failed undo: CanUndo = %v, CanRedo = %v; want true, false", m.CanUndo(), m.CanRedo())
	}

	// With the row gone, the same step undoes all three, and its redo writes
	// them back.
	if err := env.txnSvc.Delete(t.Context(), payment.ID); err != nil {
		t.Fatalf("Delete() payment: %v", err)
	}
	created := loanState(t, env.database, "created_at", "updated_at")
	if _, err := m.Undo(t.Context()); err != nil {
		t.Fatalf("Undo() with no row in the loan account: %v", err)
	}
	for _, id := range []types.ID{loan.ID, car.ID} {
		if _, err := accountSvc.GetByID(t.Context(), id); err == nil {
			t.Errorf("account %s is still on file after the undo", id)
		}
	}
	if _, err := env.scheduledSvc.GetByID(t.Context(), st.ID); err == nil {
		t.Error("the schedule is still on file after the undo")
	}
	if _, err := m.Redo(t.Context()); err != nil {
		t.Fatalf("Redo(): %v", err)
	}
	if got := loanState(t, env.database, "created_at", "updated_at"); got != created {
		t.Fatalf("the redo did not write the loan back\ngot:\n%s\nwant:\n%s", got, created)
	}
}

// TestCompoundCommand_EditLoanUndoFailureRestoresAll undoes an "Edit loan"
// compound whose account step is refused, because the account was closed after
// the edit. The schedule step runs first in the undo, and it must roll back
// with the refusal.
func TestCompoundCommand_EditLoanUndoFailureRestoresAll(t *testing.T) {
	t.Parallel()
	env := createScheduledTestEnv(t)
	accountSvc := account.NewService(env.accountRepo, env.database)
	checking := createScheduledTestAccount(t, env.accountRepo, "Contoso Checking")
	loan := createScheduledTestAccount(t, env.accountRepo, "Fabrikam Loan")
	st := scheduled.NewTransactionWithAmount(checking.ID, scheduled.FrequencyMonthly,
		types.Today(), types.MustNewMoney("-300.00"))
	st.SetTransfer(loan.ID)
	if err := env.scheduledSvc.Create(t.Context(), st); err != nil {
		t.Fatalf("Create(): %v", err)
	}
	original := loanState(t, env.database, "updated_at")

	acct := *loan
	acct.Name = "Fabrikam Loan Renamed"
	edited := st.Clone()
	edited.SetAmount(types.MustNewMoney("-325.00"))
	m := undo.NewManager()
	if err := m.Execute(t.Context(), undo.NewCompoundCommand(env.database, "Edit loan",
		undo.NewEditAccountCommand(accountSvc, &acct),
		undo.NewEditScheduledTransactionCommand(env.scheduledSvc, edited),
	)); err != nil {
		t.Fatalf("Execute(): %v", err)
	}
	if err := accountSvc.Close(t.Context(), loan.ID, types.Today()); err != nil {
		t.Fatalf("Close(): %v", err)
	}

	before := loanState(t, env.database)
	if _, err := m.Undo(t.Context()); err == nil {
		t.Fatal("Undo() of an edit of an account that is closed now = nil, want an error")
	}
	if got := loanState(t, env.database); got != before {
		t.Fatalf("the failed undo changed the data\ngot:\n%s\nwant:\n%s", got, before)
	}

	if err := accountSvc.Reopen(t.Context(), loan.ID); err != nil {
		t.Fatalf("Reopen(): %v", err)
	}
	if _, err := m.Undo(t.Context()); err != nil {
		t.Fatalf("Undo() after the reopen: %v", err)
	}
	if got := loanState(t, env.database, "updated_at"); got != original {
		t.Fatalf("the undo did not restore the loan\ngot:\n%s\nwant:\n%s", got, original)
	}
}

// loanState is the accounts, ledger and schedule tables as text, without the
// columns in skip: a re-create sets the time stamps again.
func loanState(t *testing.T, database *db.DB, skip ...string) string {
	t.Helper()
	var b strings.Builder
	for _, table := range []string{"accounts", "transactions", "scheduled_transactions", "scheduled_split_items"} {
		fmt.Fprintf(&b, "%s:\n", table)
		for _, row := range tableRows(t, database, table, skip) {
			fmt.Fprintf(&b, "  %s\n", row)
		}
	}
	return b.String()
}
