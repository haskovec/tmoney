package undo_test

import (
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// TestSplitCommands_UndoRedoKeepCounterparts_Property runs random stacks of
// the commands that write a split's transfer lines (create, edit, void,
// delete), with edits of the lines' bank counterparts between them, through a
// Manager. It then undoes and redoes the whole stack a random number of times.
// Each undo and each redo must give the tables exactly as they were at that
// point of the stack: every row under its own ID, with every value.
//
// MED-15: the undo of a void, and of an edit that removed a transfer line,
// made the line's counterpart again under a new row ID, and so did the redo of
// a create and of an edit that added a line. A command next to it on the stack
// that named the old row (an edit of the counterpart) then failed, and stayed
// on top of the stack. Every undo and redo also made the counterpart from the
// line alone, so it lost what had changed on it since: a bank counterpart's
// memo, status and date, and the date of any counterpart whose parent's date
// changed after it was made.
func TestSplitCommands_UndoRedoKeepCounterparts_Property(t *testing.T) {
	seeds := uint64(10)
	if testing.Short() {
		seeds = 3
	}
	for seed := range seeds {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			runSplitCounterpartUndoProperty(t, seed)
		})
	}
}

func runSplitCounterpartUndoProperty(t *testing.T, seed uint64) {
	rng := rand.New(rand.NewPCG(seed, 0x73706c6974))
	env := createScheduledTestEnv(t)
	f := newAutoPostFixture(t, env)
	g := splitCommandGen{t: t, rng: rng, env: env, f: f}

	for range 2 + rng.IntN(3) {
		g.newSplitRow().Execute()
	}
	for round := range 4 {
		mgr := undo.NewManager()
		states := []string{ledgerTables(t, env.database)}
		var names []string
		for range 1 + rng.IntN(4) {
			name, cmd := g.next()
			if err := mgr.Execute(cmd); err != nil {
				t.Fatalf("round %d, %s: Execute() error = %v", round, name, err)
			}
			names = append(names, name)
			states = append(states, ledgerTables(t, env.database))
		}
		for cycle := range 1 + rng.IntN(3) {
			for i := len(names); i > 0; i-- {
				when := fmt.Sprintf("round %d, cycle %d, undo of %s (step %d of %v)", round, cycle, names[i-1], i, names)
				if _, err := mgr.Undo(); err != nil {
					t.Fatalf("%s: Undo() error = %v", when, err)
				}
				assertLedgerTables(t, env.database, states[i-1], when)
			}
			for i := 1; i <= len(names); i++ {
				when := fmt.Sprintf("round %d, cycle %d, redo of %s (step %d of %v)", round, cycle, names[i-1], i, names)
				if _, err := mgr.Redo(); err != nil {
					t.Fatalf("%s: Redo() error = %v", when, err)
				}
				assertLedgerTables(t, env.database, states[i], when)
			}
		}
	}
}

// splitCommandGen picks the next command from the ledger as it is now.
type splitCommandGen struct {
	t   *testing.T
	rng *rand.Rand
	env *scheduledTestEnv
	f   autoPostFixture
}

// mustExecute is a command that seeds the ledger without a Manager, and fails
// the test on an error.
type mustExecute struct {
	t   *testing.T
	cmd undo.Command
}

func (m mustExecute) Execute() {
	m.t.Helper()
	if err := m.cmd.Execute(); err != nil {
		m.t.Fatalf("seed %s: %v", m.cmd.Description(), err)
	}
}

func (g splitCommandGen) newSplitRow() mustExecute {
	return mustExecute{t: g.t, cmd: g.create()}
}

// next returns a random command that the ledger accepts now.
func (g splitCommandGen) next() (string, undo.Command) {
	rows := g.editableRows()
	counterparts := g.bankCounterparts()
	for {
		switch g.rng.IntN(5) {
		case 0:
			return "create", g.create()
		case 1:
			if len(rows) > 0 {
				return "edit", g.edit(pick(g.rng, rows))
			}
		case 2:
			if len(rows) > 0 {
				return "void", undo.NewVoidTransactionCommand(g.env.txnSvc, pick(g.rng, rows))
			}
		case 3:
			if len(rows) > 0 {
				return "delete", undo.NewDeleteTransactionCommand(g.env.txnSvc, pick(g.rng, rows))
			}
		default:
			if len(counterparts) > 0 {
				return "counterpart edit", g.editCounterpart(pick(g.rng, counterparts))
			}
		}
	}
}

// create returns the create of a split of one to three lines, dated up to
// ten days ago.
func (g splitCommandGen) create() undo.Command {
	parent := transaction.NewTransaction(g.f.checking, types.Today().AddDays(-g.rng.IntN(10)), types.ZeroMoney)
	lines := g.newLines(parent.ID, 1+g.rng.IntN(3))
	parent.Amount = linesTotal(lines)
	return undo.NewCreateTransactionWithSplitsCommand(g.env.txnSvc, parent, lines)
}

// edit returns an edit of the row id, as the split dialog sends it: each line
// is kept (with or without its transfer_id, and with a new amount or not),
// moved to another account, or removed, and new lines can be added. The
// parent's date and memo can change too: a date change moves no counterpart.
// An edit that leaves no line makes a plain categorized row.
func (g splitCommandGen) edit(id types.ID) undo.Command {
	t := g.t
	after, err := g.env.txnSvc.GetByID(id)
	if err != nil {
		t.Fatalf("read row to edit: %v", err)
	}
	old, err := g.env.txnSvc.GetSplits(id)
	if err != nil {
		t.Fatalf("read splits to edit: %v", err)
	}
	var lines []*transaction.Split
	for _, line := range old {
		switch g.rng.IntN(5) {
		case 0: // removed
			continue
		case 1: // a new amount
			line.Amount = randomOutflow(g.rng)
		case 2: // moved, when it is a transfer line
			if line.TransferAccountID.Valid {
				line.TransferAccountID.ID = g.otherTarget(line.TransferAccountID.ID)
			}
		case 3: // kept, matched by its account only
			line.TransferID = types.NullableID{}
		}
		lines = append(lines, line)
	}
	lines = append(lines, g.newLines(id, g.rng.IntN(3))...)

	if g.rng.IntN(3) == 0 {
		after.Date = after.Date.AddDays(-1 - g.rng.IntN(5))
	}
	if g.rng.IntN(3) == 0 {
		after.SetMemo(fmt.Sprintf("edited %d", g.rng.IntN(1000)))
	}
	if len(lines) == 0 {
		after.SetCategory(g.f.groceries)
		after.Amount = randomOutflow(g.rng)
	} else {
		after.CategoryID = types.NullableID{}
		after.Amount = linesTotal(lines)
	}
	return undo.NewEditTransactionWithSplitsCommand(g.env.txnSvc, after, lines)
}

// editCounterpart returns an edit of a bank counterpart as a register makes
// it: a new memo, the cleared flag toggled, or a new date.
func (g splitCommandGen) editCounterpart(id types.ID) undo.Command {
	after, err := g.env.txnSvc.GetByID(id)
	if err != nil {
		g.t.Fatalf("read counterpart to edit: %v", err)
	}
	switch g.rng.IntN(3) {
	case 0:
		after.SetMemo(fmt.Sprintf("note %d", g.rng.IntN(1000)))
	case 1:
		if after.Status == transaction.StatusCleared {
			after.SetStatus(transaction.StatusUncleared)
		} else {
			after.SetStatus(transaction.StatusCleared)
		}
	default:
		after.Date = after.Date.AddDays(1 + g.rng.IntN(3))
	}
	return undo.NewEditTransactionCommand(g.env.txnSvc, after)
}

// newLines returns n new lines of parentID: categorized, or a transfer line
// to Savings, Brokerage or the IRA.
func (g splitCommandGen) newLines(parentID types.ID, n int) []*transaction.Split {
	var lines []*transaction.Split
	for range n {
		amount := randomOutflow(g.rng)
		var line *transaction.Split
		switch g.rng.IntN(4) {
		case 0:
			line = transaction.NewSplit(parentID, g.f.groceries, amount)
		default:
			line = transferLineSplit(parentID, g.otherTarget(types.NilID), amount)
		}
		lines = append(lines, line)
	}
	return lines
}

// otherTarget returns a transfer-line target other than not.
func (g splitCommandGen) otherTarget(not types.ID) types.ID {
	for {
		target := pick(g.rng, []types.ID{g.f.savings, g.f.brokerage, g.f.ira})
		if target != not {
			return target
		}
	}
}

// editableRows returns the Checking rows that an edit, a void or a delete
// accepts: not void, not reconciled, and not a transfer leg.
func (g splitCommandGen) editableRows() []types.ID {
	return g.ids(`SELECT CAST(id AS VARCHAR) FROM transactions
		WHERE account_id = CAST(? AS UUID) AND status NOT IN ('void', 'reconciled') AND transfer_id IS NULL
		ORDER BY id`, g.f.checking.String())
}

// bankCounterparts returns the counterparts of the split lines on the
// transactions table.
func (g splitCommandGen) bankCounterparts() []types.ID {
	return g.ids(`SELECT CAST(t.id AS VARCHAR) FROM transactions t
		JOIN transaction_splits s ON s.transfer_id = t.transfer_id
		ORDER BY t.id`)
}

func (g splitCommandGen) ids(query string, args ...any) []types.ID {
	t := g.t
	rows, err := g.env.database.Conn().Query(query, args...)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer rows.Close()
	var ids []types.ID
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan: %v", err)
		}
		ids = append(ids, types.MustParseID(id))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	return ids
}

func linesTotal(lines []*transaction.Split) types.Money {
	total := types.ZeroMoney
	for _, line := range lines {
		total = total.Add(line.Amount)
	}
	return total
}

func pick[T any](rng *rand.Rand, from []T) T {
	return from[rng.IntN(len(from))]
}
