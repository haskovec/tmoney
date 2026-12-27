package undo_test

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// TestDeleteTransactionCommand_Property builds a random ledger, then gives each
// of its rows in turn to a DeleteTransactionCommand through a Manager.
//
// The ledger has plain rows (some with a payee whose default category the row
// does not have), split rows whose lines are categorized or move money to a
// bank or an investment account, and whole transfers. A row is pending,
// cleared, reconciled or void, and a transfer line's counterpart can be
// reconciled.
//
// A delete that Service.Delete must refuse (a void or reconciled row, a
// transfer leg, the counterpart of a split's transfer line, a split whose
// counterpart is reconciled) must give the expected error, write nothing, and
// not land on the stack. CRIT-15: the delete of a counterpart used to remove the
// row and the parent's line, and its undo wrote back only the row, with no
// other side. Any other delete is undone and redone a random number of times:
// each undo gives the ledger as it was, each row under its own ID, and each
// redo gives the ledger as the delete left it.
func TestDeleteTransactionCommand_Property(t *testing.T) {
	t.Parallel()
	seeds := uint64(12)
	if testing.Short() {
		seeds = 3
	}
	for seed := range seeds {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Parallel()
			runDeleteTransactionProperty(t, seed)
		})
	}
}

// deleteOutcome is what Service.Delete must do with a row.
type deleteOutcome int

const (
	deleteOK deleteOutcome = iota
	deleteRefusedVoid
	deleteRefusedReconciled
	deleteRefusedTransferLeg
	deleteRefusedSplitLine
)

func (o deleteOutcome) String() string {
	return [...]string{"deleted", "IsVoidError", "IsReconciledError", "IsTransferError", "SplitLineCounterpartError"}[o]
}

// matches reports whether err is the outcome's error (nil for deleteOK).
func (o deleteOutcome) matches(err error) bool {
	switch o {
	case deleteOK:
		return err == nil
	case deleteRefusedVoid:
		_, ok := errors.AsType[*transaction.IsVoidError](err)
		return ok
	case deleteRefusedReconciled:
		_, ok := errors.AsType[*transaction.IsReconciledError](err)
		return ok
	case deleteRefusedTransferLeg:
		_, ok := errors.AsType[*transaction.IsTransferError](err)
		return ok
	default:
		_, ok := errors.AsType[*transaction.SplitLineCounterpartError](err)
		return ok
	}
}

// deleteTarget is a row of the ledger and what its delete must do.
type deleteTarget struct {
	id   types.ID
	what string
	want deleteOutcome
}

func runDeleteTransactionProperty(t *testing.T, seed uint64) {
	rng := rand.New(rand.NewPCG(seed, 0x64656c657465))
	env := createScheduledTestEnv(t)
	f := newAutoPostFixture(t, env)

	var targets []deleteTarget
	for range 2 + rng.IntN(5) {
		targets = append(targets, seedDeleteRows(t, rng, env, f)...)
	}

	before := ledgerTables(t, env.database)
	rng.Shuffle(len(targets), func(i, j int) { targets[i], targets[j] = targets[j], targets[i] })
	for _, target := range targets {
		name := fmt.Sprintf("%s %s", target.what, target.id)
		mgr := undo.NewManager()
		err := mgr.Execute(t.Context(), undo.NewDeleteTransactionCommand(env.txnSvc, target.id))
		if !target.want.matches(err) {
			t.Fatalf("%s: Execute() error = %T %v, want %s", name, err, err, target.want)
		}
		if target.want != deleteOK {
			if mgr.CanUndo() {
				t.Fatalf("%s: a refused delete landed on the undo stack", name)
			}
			assertLedgerTables(t, env.database, before, name+", after the refused delete")
			continue
		}

		after := ledgerTables(t, env.database)
		if after == before {
			t.Fatalf("%s: the delete changed no row", name)
		}
		for cycle := range 1 + rng.IntN(3) {
			if _, err := mgr.Undo(t.Context()); err != nil {
				t.Fatalf("%s, cycle %d: Undo() error = %v", name, cycle, err)
			}
			assertLedgerTables(t, env.database, before, fmt.Sprintf("%s, cycle %d, after undo", name, cycle))
			if _, err := mgr.Redo(t.Context()); err != nil {
				t.Fatalf("%s, cycle %d: Redo() error = %v", name, cycle, err)
			}
			assertLedgerTables(t, env.database, after, fmt.Sprintf("%s, cycle %d, after redo", name, cycle))
		}
		// End on an undo, so the next target sees the whole ledger.
		if _, err := mgr.Undo(t.Context()); err != nil {
			t.Fatalf("%s: last Undo() error = %v", name, err)
		}
		assertLedgerTables(t, env.database, before, name+", after the last undo")
	}
}

// seedDeleteRows writes one random row (with its splits and counterparts, or a
// whole transfer) and returns the rows that a delete can be given, each with
// the outcome its delete must have.
func seedDeleteRows(t *testing.T, rng *rand.Rand, env *scheduledTestEnv, f autoPostFixture) []deleteTarget {
	t.Helper()
	date := types.Today().AddDays(-rng.IntN(30))
	amount := randomOutflow(rng)

	switch rng.IntN(4) {
	case 0: // a plain row with a payee whose default category the row lacks
		txn := transaction.NewTransaction(f.checking, date, amount)
		txn.SetPayee(f.market)
		mustCreate(t, env.txnSvc, txn)
		txn.CategoryID = types.NullableID{}
		if err := env.txnSvc.Update(t.Context(), txn); err != nil {
			t.Fatalf("clear category: %v", err)
		}
		return []deleteTarget{{id: txn.ID, what: "uncategorized row", want: setRandomStatus(t, rng, env, txn.ID)}}

	case 1: // a plain categorized row with a memo
		txn := transaction.NewTransaction(f.checking, date, amount)
		txn.SetCategory(f.groceries)
		txn.SetMemo("weekly shop")
		mustCreate(t, env.txnSvc, txn)
		return []deleteTarget{{id: txn.ID, what: "categorized row", want: setRandomStatus(t, rng, env, txn.ID)}}

	case 2: // a split whose lines are categorized or transfer lines
		return seedSplitRow(t, rng, env, f, date)

	default: // a whole transfer, bank to bank
		res, err := env.transferSvc.Create(t.Context(), transfer.Spec{
			FromAccountID: f.checking,
			ToAccountID:   f.savings,
			Date:          date,
			Amount:        amount.Neg(),
		})
		if err != nil {
			t.Fatalf("create transfer: %v", err)
		}
		return []deleteTarget{
			{id: res.From.RowID, what: "transfer leg", want: deleteRefusedTransferLeg},
			{id: res.To.RowID, what: "transfer leg", want: deleteRefusedTransferLeg},
		}
	}
}

// seedSplitRow writes a split of one to three lines, each categorized or a
// transfer line to Savings or Brokerage, and returns the parent and each bank
// counterpart. An investment counterpart is not on the transactions table, so
// Service.Delete cannot be given one.
func seedSplitRow(t *testing.T, rng *rand.Rand, env *scheduledTestEnv, f autoPostFixture, date types.Date) []deleteTarget {
	t.Helper()
	parent := transaction.NewTransaction(f.checking, date, types.ZeroMoney)
	var lines []*transaction.Split
	total := types.ZeroMoney
	for i := range 1 + rng.IntN(3) {
		amount := randomOutflow(rng)
		total = total.Add(amount)
		var line *transaction.Split
		switch rng.IntN(3) {
		case 0:
			line = transaction.NewSplit(parent.ID, f.groceries, amount)
		case 1:
			line = transferLineSplit(parent.ID, f.savings, amount)
		default:
			line = transferLineSplit(parent.ID, f.brokerage, amount)
		}
		line.SetMemo(fmt.Sprintf("line %d", i))
		lines = append(lines, line)
	}
	parent.Amount = total
	if err := env.txnSvc.CreateWithSplits(t.Context(), parent, lines); err != nil {
		t.Fatalf("CreateWithSplits: %v", err)
	}

	want := setRandomStatus(t, rng, env, parent.ID)
	if want == deleteRefusedVoid {
		// The void removed the splits and their counterparts.
		return []deleteTarget{{id: parent.ID, what: "void split parent", want: want}}
	}
	var targets []deleteTarget
	for _, line := range lines {
		if !line.TransferAccountID.Valid {
			continue
		}
		reconciled := rng.IntN(5) == 0
		if line.TransferAccountID.ID == f.savings {
			cp := bankCounterpart(t, env, line.TransferID.ID)
			if reconciled {
				setTransactionStatus(t, env.database, cp, transaction.StatusReconciled)
			}
			cpWant := deleteRefusedSplitLine
			if reconciled {
				cpWant = deleteRefusedReconciled
			}
			targets = append(targets, deleteTarget{id: cp, what: "split-line counterpart", want: cpWant})
		} else if reconciled {
			setInvestmentCounterpartReconciled(t, env.database, line.TransferID.ID)
		}
		// A reconciled counterpart blocks the parent's delete, unless the
		// parent's own status refuses it first.
		if reconciled && want == deleteOK {
			want = deleteRefusedReconciled
		}
	}
	return append(targets, deleteTarget{id: parent.ID, what: "split parent", want: want})
}

func mustCreate(t *testing.T, svc *transaction.Service, txn *transaction.Transaction) {
	t.Helper()
	if err := svc.Create(t.Context(), txn); err != nil {
		t.Fatalf("Create: %v", err)
	}
}

// setRandomStatus leaves the row pending or makes it cleared, reconciled or
// void, and returns what a delete of it must do.
func setRandomStatus(t *testing.T, rng *rand.Rand, env *scheduledTestEnv, id types.ID) deleteOutcome {
	t.Helper()
	switch rng.IntN(6) {
	case 0:
		setTransactionStatus(t, env.database, id, transaction.StatusCleared)
	case 1:
		setTransactionStatus(t, env.database, id, transaction.StatusReconciled)
		return deleteRefusedReconciled
	case 2:
		if err := env.txnSvc.VoidTransaction(t.Context(), id); err != nil {
			t.Fatalf("VoidTransaction: %v", err)
		}
		return deleteRefusedVoid
	}
	return deleteOK
}

// bankCounterpart returns the row ID of the transfer line's counterpart on the
// transactions table.
func bankCounterpart(t *testing.T, env *scheduledTestEnv, transferID types.ID) types.ID {
	t.Helper()
	var id string
	if err := env.database.Conn().QueryRowContext(t.Context(),
		`SELECT CAST(id AS VARCHAR) FROM transactions WHERE transfer_id = CAST(? AS UUID)`, transferID.String(),
	).Scan(&id); err != nil {
		t.Fatalf("counterpart of %s: %v", transferID, err)
	}
	return types.MustParseID(id)
}

func setInvestmentCounterpartReconciled(t *testing.T, database *db.DB, transferID types.ID) {
	t.Helper()
	if _, err := database.Conn().ExecContext(t.Context(),
		`UPDATE investment_transactions SET status = 'reconciled' WHERE transfer_id = CAST(? AS UUID)`, transferID.String(),
	); err != nil {
		t.Fatalf("reconcile counterpart of %s: %v", transferID, err)
	}
}

// ledgerTables renders every row of the tables a delete can write, without
// the created_at and updated_at stamps.
func ledgerTables(t *testing.T, database *db.DB) string {
	t.Helper()
	var b strings.Builder
	for _, table := range []string{"transactions", "transaction_splits", "investment_transactions"} {
		fmt.Fprintf(&b, "%s:\n", table)
		for _, row := range tableRows(t, database, table, []string{"created_at", "updated_at"}) {
			fmt.Fprintf(&b, "  %s\n", row)
		}
	}
	return b.String()
}

func assertLedgerTables(t *testing.T, database *db.DB, want, when string) {
	t.Helper()
	if got := ledgerTables(t, database); got != want {
		t.Fatalf("%s: the tables are not as expected\ngot:\n%s\nwant:\n%s", when, got, want)
	}
}
