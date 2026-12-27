package undo_test

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// TestSplitCommands_UndoRedoKeepCounterparts_Property runs random stacks of
// the commands that write a split's transfer lines (create, edit, void,
// delete), with edits of the lines' bank counterparts between them, through a
// Manager. Before each stack, some investment counterparts are cleared, as
// investment.Service.SetClearedStatus can do. It then undoes and redoes the
// whole stack a random number of times.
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
// changed after it was made. The undo of an amount or a category change of a
// line gave the counterpart the line's category, not the one that it had.
func TestSplitCommands_UndoRedoKeepCounterparts_Property(t *testing.T) {
	t.Parallel()
	seeds := uint64(10)
	if testing.Short() {
		seeds = 3
	}
	for seed := range seeds {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Parallel()
			runSplitCounterpartUndoProperty(t, seed)
		})
	}
}

func runSplitCounterpartUndoProperty(t *testing.T, seed uint64) {
	rng := rand.New(rand.NewPCG(seed, 0x73706c6974))
	env := createScheduledTestEnv(t)
	f := newAutoPostFixture(t, env)
	g := splitCommandGen{t: t, rng: rng, env: env, f: f, categories: []types.ID{
		types.NilID, f.groceries, createTestCategory(t, env.categoryRepo, "Loan payment").ID,
	}}

	for range 2 + rng.IntN(3) {
		g.newSplitRow().Execute()
	}
	for round := range 4 {
		g.clearSomeInvestmentCounterparts()
		mgr := undo.NewManager()
		states := []string{ledgerTables(t, env.database)}
		var names []string
		for range 1 + rng.IntN(4) {
			name, cmd := g.next()
			if err := mgr.Execute(t.Context(), cmd); err != nil {
				t.Fatalf("round %d, %s: Execute() error = %v", round, name, err)
			}
			names = append(names, name)
			states = append(states, ledgerTables(t, env.database))
		}
		for cycle := range 1 + rng.IntN(3) {
			for i := len(names); i > 0; i-- {
				when := fmt.Sprintf("round %d, cycle %d, undo of %s (step %d of %v)", round, cycle, names[i-1], i, names)
				if _, err := mgr.Undo(t.Context()); err != nil {
					t.Fatalf("%s: Undo() error = %v", when, err)
				}
				assertLedgerTables(t, env.database, states[i-1], when)
			}
			for i := 1; i <= len(names); i++ {
				when := fmt.Sprintf("round %d, cycle %d, redo of %s (step %d of %v)", round, cycle, names[i-1], i, names)
				if _, err := mgr.Redo(t.Context()); err != nil {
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
	// categories is what a transfer line or its counterpart can have; NilID
	// is none.
	categories []types.ID
}

// mustExecute is a command that seeds the ledger without a Manager, and fails
// the test on an error.
type mustExecute struct {
	t   *testing.T
	cmd undo.Command
}

func (m mustExecute) Execute() {
	m.t.Helper()
	if err := m.cmd.Execute(m.t.Context()); err != nil {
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
// is kept (with or without its transfer_id, with a new amount or category or not),
// moved to another account, or removed, and new lines can be added. The
// parent's date and memo can change too: a date change moves the counterpart
// of each line that the edit keeps, and its undo gives each one back its own
// date. An edit that leaves no line makes a plain categorized row.
func (g splitCommandGen) edit(id types.ID) undo.Command {
	t := g.t
	after, err := g.env.txnSvc.GetByID(g.t.Context(), id)
	if err != nil {
		t.Fatalf("read row to edit: %v", err)
	}
	old, err := g.env.txnSvc.GetSplits(g.t.Context(), id)
	if err != nil {
		t.Fatalf("read splits to edit: %v", err)
	}
	var lines []*transaction.Split
	for _, line := range old {
		switch g.rng.IntN(6) {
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
		case 4: // a new category, when it is a transfer line
			if line.TransferAccountID.Valid {
				line.CategoryID = pick(g.rng, g.categories)
			}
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
// it: a new memo, the cleared flag toggled, a new category, or a new date.
func (g splitCommandGen) editCounterpart(id types.ID) undo.Command {
	after, err := g.env.txnSvc.GetByID(g.t.Context(), id)
	if err != nil {
		g.t.Fatalf("read counterpart to edit: %v", err)
	}
	switch g.rng.IntN(4) {
	case 0:
		after.SetMemo(fmt.Sprintf("note %d", g.rng.IntN(1000)))
	case 1:
		if after.Status == transaction.StatusCleared {
			after.SetStatus(transaction.StatusUncleared)
		} else {
			after.SetStatus(transaction.StatusCleared)
		}
	case 2:
		id := pick(g.rng, g.categories)
		after.CategoryID = types.NullableID{ID: id, Valid: !id.IsNil()}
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
			line.CategoryID = pick(g.rng, g.categories)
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

// clearSomeInvestmentCounterparts toggles the cleared status of about a third
// of the investment-side counterparts. No register does it, but
// investment.Service.SetClearedStatus does not refuse it, so an undo must
// keep the status that it finds.
func (g splitCommandGen) clearSomeInvestmentCounterparts() {
	repo := investment.NewRepository(g.env.database)
	for _, id := range g.ids(`SELECT CAST(i.id AS VARCHAR) FROM investment_transactions i
		JOIN transaction_splits s ON s.transfer_id = i.transfer_id
		ORDER BY i.id`) {
		if g.rng.IntN(3) != 0 {
			continue
		}
		row, err := repo.GetByID(g.t.Context(), id)
		if err != nil {
			g.t.Fatalf("read investment counterpart: %v", err)
		}
		status := investment.TransactionStatusCleared
		if row.Status == investment.TransactionStatusCleared {
			status = investment.TransactionStatusPending
		}
		if err := repo.UpdateStatus(g.t.Context(), id, status); err != nil {
			g.t.Fatalf("set investment counterpart status: %v", err)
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
	rows, err := g.env.database.Conn().QueryContext(g.t.Context(), query, args...)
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

// TestRecreateWithSplits_InvestmentCounterpartWithoutDate gives
// RecreateWithSplits a kept investment counterpart that has only its row ID.
// The row must come back under that ID, on the parent's date: a zero date
// failed the date check of the row.
func TestRecreateWithSplits_InvestmentCounterpartWithoutDate(t *testing.T) {
	t.Parallel()
	env := createScheduledTestEnv(t)
	f := newAutoPostFixture(t, env)
	parent := transaction.NewTransaction(f.checking, types.Today().AddDays(-3), types.MustNewMoney("-25.00"))
	line := transferLineSplit(parent.ID, f.brokerage, types.MustNewMoney("-25.00"))
	if err := env.txnSvc.CreateWithSplits(t.Context(), parent, []*transaction.Split{line}); err != nil {
		t.Fatalf("CreateWithSplits: %v", err)
	}
	kept, err := env.txnSvc.TransferLineCounterparts(t.Context(), []*transaction.Split{line})
	if err != nil {
		t.Fatalf("TransferLineCounterparts: %v", err)
	}
	rowID := kept[line.TransferID.ID].Investment.ID
	if err := env.txnSvc.Delete(t.Context(), parent.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	partial := map[types.ID]transaction.LineCounterpart{
		line.TransferID.ID: {Investment: &transaction.InvestmentCounterpart{ID: rowID}},
	}
	if err := env.txnSvc.RecreateWithSplits(t.Context(), parent, []*transaction.Split{line}, partial); err != nil {
		t.Fatalf("RecreateWithSplits() error = %v", err)
	}
	row, err := investment.NewRepository(env.database).GetByID(t.Context(), rowID)
	if err != nil {
		t.Fatalf("the counterpart did not come back under its row ID: %v", err)
	}
	if row.Date != parent.Date {
		t.Errorf("counterpart date = %s, want the parent's date %s", row.Date, parent.Date)
	}
}

// TestVoidTransactionCommand_RefusedVoidKeepsNoState gives the command a
// reconciled row, which VoidTransaction refuses. The command must keep
// nothing: an Undo then refuses, as before any Execute, and writes nothing.
func TestVoidTransactionCommand_RefusedVoidKeepsNoState(t *testing.T) {
	t.Parallel()
	env := createScheduledTestEnv(t)
	f := newAutoPostFixture(t, env)
	txn := transaction.NewTransaction(f.checking, types.Today(), types.MustNewMoney("-12.00"))
	txn.SetCategory(f.groceries)
	mustCreate(t, env.txnSvc, txn)
	setTransactionStatus(t, env.database, txn.ID, transaction.StatusReconciled)
	before := ledgerTables(t, env.database)

	cmd := undo.NewVoidTransactionCommand(env.txnSvc, txn.ID)
	if err := cmd.Execute(t.Context()); err == nil {
		t.Fatal("Execute() of a void of a reconciled row succeeded")
	}
	err := cmd.Undo(t.Context())
	if err == nil || !strings.Contains(err.Error(), "cannot undo before Execute") {
		t.Fatalf("Undo() after a refused Execute: error = %v, want the refusal of an undo before Execute", err)
	}
	assertLedgerTables(t, env.database, before, "after the refused void and its undo")
}

// TestEditTransactionWithSplitsCommand_UndoKeepsCounterpartCategory gives the
// counterpart of a transfer line a category that is not the line's, and then
// changes the line's category. The change goes to the counterpart; the undo
// must give the counterpart back its own category, not the line's old one, and
// the redo the line's new one. The random stacks of the property test above
// seldom reach this.
func TestEditTransactionWithSplitsCommand_UndoKeepsCounterpartCategory(t *testing.T) {
	t.Parallel()
	env := createScheduledTestEnv(t)
	f := newAutoPostFixture(t, env)
	own := createTestCategory(t, env.categoryRepo, "Own label").ID
	changed := createTestCategory(t, env.categoryRepo, "New label").ID

	for _, tc := range []struct {
		name string
		own  types.NullableID
	}{
		{"another category", types.NullableID{ID: own, Valid: true}},
		{"no category", types.NullableID{}},
	} {
		parent := transaction.NewTransaction(f.checking, types.Today(), types.MustNewMoney("-25.00"))
		line := transferLineSplit(parent.ID, f.savings, types.MustNewMoney("-25.00"))
		line.CategoryID = f.groceries
		if err := env.txnSvc.CreateWithSplits(t.Context(), parent, []*transaction.Split{line}); err != nil {
			t.Fatalf("%s: CreateWithSplits: %v", tc.name, err)
		}
		kept, err := env.txnSvc.TransferLineCounterparts(t.Context(), []*transaction.Split{line})
		if err != nil {
			t.Fatalf("%s: TransferLineCounterparts: %v", tc.name, err)
		}
		counterpart := kept[line.TransferID.ID].Bank
		counterpart.CategoryID = tc.own
		if err := env.txnSvc.Update(t.Context(), counterpart); err != nil {
			t.Fatalf("%s: edit the counterpart: %v", tc.name, err)
		}
		before := ledgerTables(t, env.database)

		edited := *line
		edited.CategoryID = changed
		mgr := undo.NewManager()
		if err := mgr.Execute(t.Context(), undo.NewEditTransactionWithSplitsCommand(env.txnSvc, parent, []*transaction.Split{&edited})); err != nil {
			t.Fatalf("%s: Execute: %v", tc.name, err)
		}
		row, err := env.txnSvc.GetByID(t.Context(), counterpart.ID)
		if err != nil {
			t.Fatalf("%s: read the counterpart: %v", tc.name, err)
		}
		if want := (types.NullableID{ID: changed, Valid: true}); row.CategoryID != want {
			t.Errorf("%s: counterpart category after the edit = %v, want %v", tc.name, row.CategoryID, want)
		}
		after := ledgerTables(t, env.database)

		if _, err := mgr.Undo(t.Context()); err != nil {
			t.Fatalf("%s: Undo: %v", tc.name, err)
		}
		assertLedgerTables(t, env.database, before, tc.name+": after the undo")
		if _, err := mgr.Redo(t.Context()); err != nil {
			t.Fatalf("%s: Redo: %v", tc.name, err)
		}
		assertLedgerTables(t, env.database, after, tc.name+": after the redo")
	}
}
