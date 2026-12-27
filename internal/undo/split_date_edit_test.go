package undo_test

import (
	"errors"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// splitDateFixture is a split in Checking, five days ago, with a categorized
// line and transfer lines to Savings (a bank account) and Brokerage (an
// investment account).
type splitDateFixture struct {
	env    *scheduledTestEnv
	f      autoPostFixture
	day    types.Date
	parent *transaction.Transaction
}

func newSplitDateFixture(t *testing.T) splitDateFixture {
	t.Helper()
	env := createScheduledTestEnv(t)
	f := newAutoPostFixture(t, env)
	day := types.Today().AddDays(-5)
	parent := transaction.NewTransaction(f.checking, day, types.ZeroMoney)
	lines := []*transaction.Split{
		transaction.NewSplit(parent.ID, f.groceries, types.MustNewMoney("-20.00")),
		transferLineSplit(parent.ID, f.savings, types.MustNewMoney("-30.00")),
		transferLineSplit(parent.ID, f.brokerage, types.MustNewMoney("-50.00")),
	}
	parent.Amount = linesTotal(lines)
	if err := env.txnSvc.CreateWithSplits(t.Context(), parent, lines); err != nil {
		t.Fatalf("CreateWithSplits: %v", err)
	}
	return splitDateFixture{env: env, f: f, day: day, parent: parent}
}

// edit returns the split dialog's edit of the parent to date: every line
// kept, with its transfer_id, and a new transfer line to the IRA.
func (x splitDateFixture) edit(t *testing.T, date types.Date) *undo.EditTransactionWithSplitsCommand {
	t.Helper()
	after, err := x.env.txnSvc.GetByID(t.Context(), x.parent.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	lines, err := x.env.txnSvc.GetSplits(t.Context(), x.parent.ID)
	if err != nil {
		t.Fatalf("GetSplits: %v", err)
	}
	lines = append(lines, transferLineSplit(x.parent.ID, x.f.ira, types.MustNewMoney("-10.00")))
	after.Date = date
	after.Amount = linesTotal(lines)
	return undo.NewEditTransactionWithSplitsCommand(x.env.txnSvc, after, lines)
}

// counterpartDate returns the date of the one counterpart in the account.
func (x splitDateFixture) counterpartDate(t *testing.T, acctID types.ID) types.Date {
	t.Helper()
	var date time.Time
	if err := x.env.database.Conn().QueryRowContext(t.Context(), `
		SELECT date FROM transactions WHERE account_id = CAST(? AS UUID) AND transfer_id IS NOT NULL
		UNION ALL
		SELECT date FROM investment_transactions WHERE account_id = CAST(? AS UUID) AND transfer_id IS NOT NULL`,
		acctID.String(), acctID.String()).Scan(&date); err != nil {
		t.Fatalf("read the counterpart in %s: %v", acctID, err)
	}
	return types.NewDate(date.Year(), date.Month(), date.Day())
}

// TestEditSplitDate_MovesCounterparts covers HIGH-07 on the path of the TUI
// split dialog (EditTransactionWithSplitsCommand, UpdateWithSplits). A date
// edit of a split moved no counterpart, so a paycheck dated again kept its
// 401k deposit on the old date. Now each line that the edit keeps has its
// counterpart moved to the new date, in either ledger, also one that had a
// date of its own, and a line that the edit adds gets its counterpart on the
// new date. The undo gives each kept counterpart back its own date and
// removes the added one; the redo moves them again.
func TestEditSplitDate_MovesCounterparts(t *testing.T) {
	t.Parallel()
	x := newSplitDateFixture(t)
	env := x.env

	// The Savings counterpart has a date of its own, two days after the
	// parent's.
	own := singleSavingsCounterpart(t, env.txnSvc, x.f.savings)
	own.Date = x.day.AddDays(2)
	if err := env.txnSvc.Update(t.Context(), own); err != nil {
		t.Fatalf("give the counterpart a date of its own: %v", err)
	}

	before := ledgerTables(t, env.database)
	newDate := x.day.AddDays(-3)
	mgr := undo.NewManager()
	if err := mgr.Execute(t.Context(), x.edit(t, newDate)); err != nil {
		t.Fatalf("Execute(edit) error = %v", err)
	}
	for name, acct := range map[string]types.ID{"Savings": x.f.savings, "Brokerage": x.f.brokerage, "IRA": x.f.ira} {
		if got := x.counterpartDate(t, acct); !got.Equal(newDate) {
			t.Errorf("after the edit, the %s counterpart is on %s, want the new date %s", name, got, newDate)
		}
	}
	after := ledgerTables(t, env.database)

	if _, err := mgr.Undo(t.Context()); err != nil {
		t.Fatalf("Undo() error = %v", err)
	}
	assertLedgerTables(t, env.database, before, "undo of the date edit")
	if got := x.counterpartDate(t, x.f.savings); !got.Equal(x.day.AddDays(2)) {
		t.Errorf("after the undo, the Savings counterpart is on %s, want its own date %s", got, x.day.AddDays(2))
	}
	if _, err := mgr.Redo(t.Context()); err != nil {
		t.Fatalf("Redo() error = %v", err)
	}
	assertLedgerTables(t, env.database, after, "redo of the date edit")
}

// TestEditSplitDate_RefusedCounterpart covers the refusals of the date move on
// the same path: a kept line's counterpart that is reconciled, that is in a
// closed account, or whose account opens after the new date refuses the edit,
// in either ledger, and nothing is written.
func TestEditSplitDate_RefusedCounterpart(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		setup func(t *testing.T, x splitDateFixture)
		want  func(err error) bool
	}{
		{
			name: "bank counterpart reconciled",
			setup: func(t *testing.T, x splitDateFixture) {
				setTransactionStatus(t, x.env.database, singleSavingsCounterpart(t, x.env.txnSvc, x.f.savings).ID, transaction.StatusReconciled)
			},
			want: isErr[*transaction.IsReconciledError],
		},
		{
			name: "investment counterpart reconciled",
			setup: func(t *testing.T, x splitDateFixture) {
				repo := investment.NewRepository(x.env.database)
				rows, err := repo.ListByAccount(t.Context(), x.f.brokerage, investment.TransactionFilter{})
				if err != nil || len(rows) != 1 {
					t.Fatalf("read the Brokerage counterpart: %v (%d rows)", err, len(rows))
				}
				if err := repo.UpdateStatus(t.Context(), rows[0].ID, investment.TransactionStatusReconciled); err != nil {
					t.Fatalf("reconcile the Brokerage counterpart: %v", err)
				}
			},
			want: isErr[*transaction.IsReconciledError],
		},
		{
			name:  "bank counterpart in a closed account",
			setup: func(t *testing.T, x splitDateFixture) { closeTestAccount(t, x.env.accountRepo, x.f.savings) },
			want:  isErr[*account.AccountClosedError],
		},
		{
			name:  "investment counterpart in a closed account",
			setup: func(t *testing.T, x splitDateFixture) { closeTestAccount(t, x.env.accountRepo, x.f.brokerage) },
			want:  isErr[*account.AccountClosedError],
		},
		{
			name: "bank account opens after the new date",
			setup: func(t *testing.T, x splitDateFixture) {
				setOpeningDate(t, x.env.accountRepo, x.f.savings, x.day.AddDays(-1))
			},
			want: isErr[*account.DateBeforeOpeningError],
		},
		{
			name: "investment account opens after the new date",
			setup: func(t *testing.T, x splitDateFixture) {
				setOpeningDate(t, x.env.accountRepo, x.f.brokerage, x.day.AddDays(-1))
			},
			want: isErr[*account.DateBeforeOpeningError],
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			x := newSplitDateFixture(t)
			tt.setup(t, x)
			before := ledgerTables(t, x.env.database)
			err := undo.NewManager().Execute(t.Context(), x.edit(t, x.day.AddDays(-3)))
			if !tt.want(err) {
				t.Fatalf("Execute(edit) error = %v, want the %s refusal", err, tt.name)
			}
			assertLedgerTables(t, x.env.database, before, "a refused date edit")
		})
	}
}

// TestUndo_WritesBackDateBeforeOpening covers a point from the review of
// HIGH-07. account.Service.Update can move an account's opening date past the
// rows that the account holds. An undo then wrote back a row's own date, and
// the opening-date check refused it: the undo stayed on top of the undo stack
// and stopped every undo under it. Now an undo does not check a date that it
// writes back against the opening date, for the parent and for the
// counterparts in either ledger, for each verb that changes a split and its
// counterparts: a date edit (Update and UpdateWithSplits), a delete and a
// void. The redo writes dates after the opening date, and it still runs.
func TestUndo_WritesBackDateBeforeOpening(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		cmd  func(t *testing.T, x splitDateFixture) undo.Command
	}{
		{
			name: "date edit",
			cmd: func(t *testing.T, x splitDateFixture) undo.Command {
				after, err := x.env.txnSvc.GetByID(t.Context(), x.parent.ID)
				if err != nil {
					t.Fatalf("GetByID: %v", err)
				}
				after.Date = x.day.AddDays(2)
				return undo.NewEditTransactionCommand(x.env.txnSvc, after)
			},
		},
		{
			name: "date edit with splits",
			cmd: func(t *testing.T, x splitDateFixture) undo.Command {
				return x.edit(t, x.day.AddDays(2))
			},
		},
		{
			name: "delete",
			cmd: func(_ *testing.T, x splitDateFixture) undo.Command {
				return undo.NewDeleteTransactionCommand(x.env.txnSvc, x.parent.ID)
			},
		},
		{
			name: "void",
			cmd: func(_ *testing.T, x splitDateFixture) undo.Command {
				return undo.NewVoidTransactionCommand(x.env.txnSvc, x.parent.ID)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			x := newSplitDateFixture(t)
			before := ledgerTables(t, x.env.database)
			mgr := undo.NewManager()
			if err := mgr.Execute(t.Context(), tt.cmd(t, x)); err != nil {
				t.Fatalf("Execute(%s) error = %v", tt.name, err)
			}
			after := ledgerTables(t, x.env.database)

			// The parent's account and both counterparts' accounts now open
			// after the rows' first date.
			for _, acct := range []types.ID{x.f.checking, x.f.savings, x.f.brokerage} {
				setOpeningDate(t, x.env.accountRepo, acct, x.day.AddDays(1))
			}

			if _, err := mgr.Undo(t.Context()); err != nil {
				t.Fatalf("Undo() of the %s error = %v", tt.name, err)
			}
			assertLedgerTables(t, x.env.database, before, "undo of the "+tt.name)
			if _, err := mgr.Redo(t.Context()); err != nil {
				t.Fatalf("Redo() of the %s error = %v", tt.name, err)
			}
			assertLedgerTables(t, x.env.database, after, "redo of the "+tt.name)
		})
	}
}

func isErr[E error](err error) bool {
	var target E
	return errors.As(err, &target)
}

func closeTestAccount(t *testing.T, repo *account.Repository, id types.ID) {
	t.Helper()
	acct, err := repo.GetByID(t.Context(), id)
	if err != nil {
		t.Fatalf("read account: %v", err)
	}
	acct.Active = false
	if err := repo.Update(t.Context(), acct); err != nil {
		t.Fatalf("close account: %v", err)
	}
}

func setOpeningDate(t *testing.T, repo *account.Repository, id types.ID, date types.Date) {
	t.Helper()
	acct, err := repo.GetByID(t.Context(), id)
	if err != nil {
		t.Fatalf("read account: %v", err)
	}
	acct.OpeningDate = date
	if err := repo.Update(t.Context(), acct); err != nil {
		t.Fatalf("set opening date: %v", err)
	}
}
