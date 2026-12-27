package undo_test

import (
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// TestCommands_SnapshotInTheWriteTransaction runs each command that keeps the
// old state of a row while another transaction changes that row (ARCH-03). The
// undo must write back the row as that transaction left it. The commands read
// the old state before the transaction of their write, so the undo wrote back
// the row as it was before the change, and the change was lost.
func TestCommands_SnapshotInTheWriteTransaction(t *testing.T) {
	t.Parallel()
	const changed = "changed meanwhile"
	setMemo := func(table, column string, id func(f prepareFixture) types.ID) func(prepareFixture, db.Queryer) error {
		return func(f prepareFixture, tx db.Queryer) error {
			_, err := tx.ExecContext(t.Context(), "UPDATE "+table+" SET "+column+" = ? WHERE id = CAST(? AS UUID)", changed, id(f).String())
			return err
		}
	}
	readMemo := func(table, column string, id func(f prepareFixture) types.ID) func(*testing.T, prepareFixture) string {
		return func(t *testing.T, f prepareFixture) string {
			t.Helper()
			var got string
			if err := f.env.database.Conn().QueryRowContext(t.Context(), "SELECT COALESCE("+column+", '') FROM "+table+" WHERE id = CAST(? AS UUID)",
				id(f).String()).Scan(&got); err != nil {
				t.Fatalf("read %s of %s: %v", column, table, err)
			}
			return got
		}
	}
	rowID := func(f prepareFixture) types.ID { return f.row.ID }
	acctID := func(f prepareFixture) types.ID { return f.checking.ID }
	schedID := func(f prepareFixture) types.ID { return f.sched.ID }

	rowEdit := func(f prepareFixture) *transaction.Transaction {
		after := *f.row
		after.SetMemo("edited")
		return &after
	}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, f prepareFixture) // optional
		build func(f prepareFixture) undo.Command
		// table and column are what the other transaction changes, on the row id.
		table, column string
		id            func(f prepareFixture) types.ID
	}{
		{"edit account", nil, func(f prepareFixture) undo.Command {
			after := *f.checking
			after.SetNotes("edited")
			return undo.NewEditAccountCommand(f.accounts, &after)
		}, "accounts", "notes", acctID},
		{"delete account", func(t *testing.T, f prepareFixture) {
			if err := f.env.scheduledSvc.Delete(t.Context(), f.sched.ID); err != nil {
				t.Fatal(err)
			}
			if err := f.env.txnSvc.Delete(t.Context(), f.row.ID); err != nil {
				t.Fatal(err)
			}
		}, func(f prepareFixture) undo.Command {
			return undo.NewDeleteAccountCommand(f.accounts, f.checking.ID)
		}, "accounts", "notes", acctID},
		{"edit row", nil, func(f prepareFixture) undo.Command {
			return undo.NewEditTransactionCommand(f.env.txnSvc, rowEdit(f))
		}, "transactions", "memo", rowID},
		{"edit row with splits", nil, func(f prepareFixture) undo.Command {
			return undo.NewEditTransactionWithSplitsCommand(f.env.txnSvc, rowEdit(f), []*transaction.Split{
				transaction.NewSplit(f.row.ID, f.groc.ID, f.row.Amount),
			})
		}, "transactions", "memo", rowID},
		{"delete row", nil, func(f prepareFixture) undo.Command {
			return undo.NewDeleteTransactionCommand(f.env.txnSvc, f.row.ID)
		}, "transactions", "memo", rowID},
		{"void row", nil, func(f prepareFixture) undo.Command {
			return undo.NewVoidTransactionCommand(f.env.txnSvc, f.row.ID)
		}, "transactions", "memo", rowID},
		{"edit schedule", nil, func(f prepareFixture) undo.Command {
			after := f.sched.Clone()
			after.SetMemo("edited")
			return undo.NewEditScheduledTransactionCommand(f.env.scheduledSvc, after)
		}, "scheduled_transactions", "memo", schedID},
		{"delete schedule", nil, func(f prepareFixture) undo.Command {
			return undo.NewDeleteScheduledTransactionCommand(f.env.scheduledSvc, f.sched.ID)
		}, "scheduled_transactions", "memo", schedID},
		{"skip schedule", nil, func(f prepareFixture) undo.Command {
			return undo.NewSkipScheduledTransactionCommand(f.env.scheduledSvc, f.sched.ID)
		}, "scheduled_transactions", "memo", schedID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newPrepareFixture(t)
			if tc.setup != nil {
				tc.setup(t, f)
			}
			cmd := tc.build(f)
			change, read := setMemo(tc.table, tc.column, tc.id), readMemo(tc.table, tc.column, tc.id)
			if err := dbtest.RunBehindOpenTx(t, f.env.database, func(tx db.Queryer) error {
				return change(f, tx)
			}, func() error { return cmd.Execute(t.Context()) }); err != nil {
				t.Fatalf("Execute() = %v", err)
			}
			if err := cmd.Undo(t.Context()); err != nil {
				t.Fatalf("Undo() = %v", err)
			}
			if got := read(t, f); got != changed {
				t.Errorf("%s after the undo = %q, want %q", tc.column, got, changed)
			}
		})
	}

	// The Undo of these two keeps the state that the Redo writes back, so the
	// same rule holds for it.
	for _, tc := range []struct {
		name  string
		build func(f prepareFixture) (undo.Command, types.ID)
	}{
		{"redo of a create", func(f prepareFixture) (undo.Command, types.ID) {
			row := transaction.NewTransaction(f.checking.ID, f.row.Date, types.MustNewMoney("-12.00"))
			return undo.NewCreateTransactionCommand(f.env.txnSvc, row), row.ID
		}},
		{"redo of an edit with splits", func(f prepareFixture) (undo.Command, types.ID) {
			return undo.NewEditTransactionWithSplitsCommand(f.env.txnSvc, rowEdit(f), nil), f.row.ID
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newPrepareFixture(t)
			cmd, id := tc.build(f)
			if err := cmd.Execute(t.Context()); err != nil {
				t.Fatalf("Execute() = %v", err)
			}
			byID := func(prepareFixture) types.ID { return id }
			if err := dbtest.RunBehindOpenTx(t, f.env.database, func(tx db.Queryer) error {
				return setMemo("transactions", "memo", byID)(f, tx)
			}, func() error { return cmd.Undo(t.Context()) }); err != nil {
				t.Fatalf("Undo() = %v", err)
			}
			if err := cmd.Execute(t.Context()); err != nil {
				t.Fatalf("Redo = %v", err)
			}
			if got := readMemo("transactions", "memo", byID)(t, f); got != changed {
				t.Errorf("memo after the redo = %q, want %q", got, changed)
			}
		})
	}
}

// TestReopenAccountCommand_SnapshotInTheWriteTransaction: the undo of a reopen
// writes back the close date that the reopen cleared.
func TestReopenAccountCommand_SnapshotInTheWriteTransaction(t *testing.T) {
	t.Parallel()
	env := createScheduledTestEnv(t)
	acct := createScheduledTestAccount(t, env.accountRepo, "Contoso Checking")
	f := account.NewService(env.accountRepo, env.database)
	first, second := types.NewDate(2024, 3, 1), types.NewDate(2024, 4, 1)
	if err := f.Close(t.Context(), acct.ID, first); err != nil {
		t.Fatal(err)
	}
	cmd := undo.NewReopenAccountCommand(f, acct.ID)
	if err := dbtest.RunBehindOpenTx(t, env.database, func(tx db.Queryer) error {
		return f.InTx(tx).RestoreClosed(t.Context(), acct.ID, types.NullableDate{Date: second, Valid: true})
	}, func() error { return cmd.Execute(t.Context()) }); err != nil {
		t.Fatalf("Execute() = %v", err)
	}
	if err := cmd.Undo(t.Context()); err != nil {
		t.Fatalf("Undo() = %v", err)
	}
	got, err := f.GetByID(t.Context(), acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.ClosedDate.Valid || !got.ClosedDate.Date.Equal(second) {
		t.Errorf("close date after the undo = %v, want %s", got.ClosedDate, second)
	}
}
