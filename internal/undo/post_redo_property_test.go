package undo_test

import (
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// TestPostCommands_UndoRedo_Property posts random schedules of every shape
// from the preview dialog's two commands, with commands between the posts
// that name the posted rows: an edit of a posted row or of a transfer line's
// bank counterpart, and a status change of a posted transfer leg. It then
// undoes and redoes the whole stack through a Manager a random number of
// times. Each undo and each redo must give the ledger and the schedules
// exactly as they were at that point of the stack, every row under its own
// ID.
//
// MED-15: the redo of a post posted the schedule again, so every posted row
// got a new row ID and a transfer a new transfer_id. A command above the post
// that named a posted row then failed on its redo ("transaction not found"),
// and stayed on the redo stack.
func TestPostCommands_UndoRedo_Property(t *testing.T) {
	t.Parallel()
	seeds := uint64(10)
	if testing.Short() {
		seeds = 3
	}
	for seed := range seeds {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Parallel()
			runPostUndoRedoProperty(t, seed)
		})
	}
}

func runPostUndoRedoProperty(t *testing.T, seed uint64) {
	rng := rand.New(rand.NewPCG(seed, 0x706f737472656475))
	env := createScheduledTestEnv(t)
	f := newAutoPostFixture(t, env)
	g := postCommandGen{t: t, rng: rng, env: env, f: f}

	var schedules []types.ID
	for range 2 + rng.IntN(3) {
		st := randomAutoPostSchedule(rng, f)
		st.SetAutoPost(false)
		if err := env.scheduledSvc.Create(t.Context(), st); err != nil {
			t.Fatalf("Create() schedule: %v", err)
		}
		schedules = append(schedules, st.ID)
	}

	for round := range 3 {
		mgr := undo.NewManager()
		states := []string{autoPostState(t, env.database)}
		var names []string
		for step := range 2 + rng.IntN(4) {
			name, cmd := g.next(schedules, step == 0)
			if err := mgr.Execute(t.Context(), cmd); err != nil {
				t.Fatalf("round %d, %s: Execute() error = %v", round, name, err)
			}
			names = append(names, name)
			states = append(states, autoPostState(t, env.database))
		}
		for cycle := range 1 + rng.IntN(3) {
			for i := len(names); i > 0; i-- {
				when := fmt.Sprintf("round %d, cycle %d, undo of %s (step %d of %v)", round, cycle, names[i-1], i, names)
				if _, err := mgr.Undo(t.Context()); err != nil {
					t.Fatalf("%s: Undo() error = %v", when, err)
				}
				assertAutoPostState(t, env.database, states[i-1], when)
			}
			for i := 1; i <= len(names); i++ {
				when := fmt.Sprintf("round %d, cycle %d, redo of %s (step %d of %v)", round, cycle, names[i-1], i, names)
				if _, err := mgr.Redo(t.Context()); err != nil {
					t.Fatalf("%s: Redo() error = %v", when, err)
				}
				assertAutoPostState(t, env.database, states[i], when)
			}
		}
	}
}

// postCommandGen picks the next command from the ledger as it is now.
type postCommandGen struct {
	t   *testing.T
	rng *rand.Rand
	env *scheduledTestEnv
	f   autoPostFixture
}

// next returns a post of one of schedules, or, unless postOnly, a command
// that names a row that is there now.
func (g postCommandGen) next(schedules []types.ID, postOnly bool) (string, undo.Command) {
	for {
		choice := g.rng.IntN(4)
		if postOnly {
			choice = 0
		}
		switch choice {
		case 0, 1:
			return g.post(pick(g.rng, schedules))
		case 2:
			if rows := g.editableRows(); len(rows) > 0 {
				return "row edit", g.editRow(pick(g.rng, rows))
			}
		default:
			if legs := g.transferLegs(); len(legs) > 0 {
				leg := pick(g.rng, legs)
				return "leg status", undo.NewSetTransferLegStatusCommand(g.env.transferSvc, leg.id, toggled(leg.status))
			}
		}
	}
}

// post returns the post of schedule id as the preview dialog sends it, on a
// date up to five days ago: a transfer with a one-off amount, memo, status
// and category, or a row with the schedule's payee, category and lines.
func (g postCommandGen) post(id types.ID) (string, undo.Command) {
	t := g.t
	st, err := g.env.scheduledSvc.GetByID(g.t.Context(), id)
	if err != nil {
		t.Fatalf("read schedule: %v", err)
	}
	date := types.Today().AddDays(-g.rng.IntN(6))

	if st.IsTransfer() {
		category := types.NullableID{}
		if g.rng.IntN(2) == 0 && st.AccountID != g.f.brokerage {
			category = types.NullableID{ID: g.f.groceries, Valid: true}
		}
		return "transfer post", undo.NewPostScheduledTransferCommand(
			g.env.database, g.env.scheduledSvc, g.env.txnSvc, g.env.transferSvc, id, date,
			randomOutflow(g.rng).Abs(), fmt.Sprintf("post %d", g.rng.IntN(1000)), g.rng.IntN(2) == 0, category,
		)
	}

	parent := transaction.NewTransaction(st.AccountID, date, st.Amount.Money)
	if st.HasPayee() {
		parent.SetPayee(st.PayeeID.ID)
	}
	if g.rng.IntN(2) == 0 {
		parent.SetMemo(fmt.Sprintf("post %d", g.rng.IntN(1000)))
	}
	var lines []*transaction.Split
	for _, line := range st.Splits {
		amount := randomOutflow(g.rng)
		if line.IsTransfer() {
			lines = append(lines, transferLineSplit(parent.ID, line.TransferAccountID.ID, amount))
		} else {
			lines = append(lines, transaction.NewSplit(parent.ID, line.CategoryID.ID, amount))
		}
	}
	if len(lines) > 0 {
		parent.Amount = linesTotal(lines)
	} else if st.HasCategory() {
		parent.SetCategory(st.CategoryID.ID)
	}
	return "post", undo.NewPostScheduledTransactionWithEditsCommand(
		g.env.database, g.env.scheduledSvc, g.env.txnSvc, id, parent, lines,
	)
}

// editRow returns an edit of a posted row that is not a transfer leg, or of
// a transfer line's bank counterpart, as a register makes it.
func (g postCommandGen) editRow(id types.ID) undo.Command {
	after, err := g.env.txnSvc.GetByID(g.t.Context(), id)
	if err != nil {
		g.t.Fatalf("read row to edit: %v", err)
	}
	if g.rng.IntN(2) == 0 {
		after.SetMemo(fmt.Sprintf("note %d", g.rng.IntN(1000)))
	} else {
		after.SetStatus(toggled(after.Status))
	}
	return undo.NewEditTransactionCommand(g.env.txnSvc, after)
}

// editableRows returns the rows that an edit of one row accepts: a row that is
// not a transfer leg, and a transfer line's counterpart.
func (g postCommandGen) editableRows() []types.ID {
	gen := splitCommandGen{t: g.t, rng: g.rng, env: g.env, f: g.f}
	return gen.ids(`SELECT CAST(t.id AS VARCHAR) FROM transactions t
		WHERE t.status NOT IN ('void', 'reconciled')
		  AND (t.transfer_id IS NULL
		       OR t.transfer_id IN (SELECT transfer_id FROM transaction_splits WHERE transfer_id IS NOT NULL))
		ORDER BY t.id`)
}

// transferLeg is one leg of a posted whole transfer, in either ledger.
type transferLeg struct {
	id     types.ID
	status transaction.Status
}

// transferLegs returns the legs of the whole transfers, not the counterparts
// of split lines.
func (g postCommandGen) transferLegs() []transferLeg {
	t := g.t
	rows, err := g.env.database.Conn().QueryContext(g.t.Context(), `
		SELECT CAST(id AS VARCHAR), CAST(status AS VARCHAR) FROM transactions
		WHERE transfer_id IS NOT NULL
		  AND transfer_id NOT IN (SELECT transfer_id FROM transaction_splits WHERE transfer_id IS NOT NULL)
		UNION ALL
		SELECT CAST(id AS VARCHAR), CASE WHEN status = 'cleared' THEN 'cleared' ELSE 'uncleared' END FROM investment_transactions
		WHERE transfer_id IS NOT NULL
		  AND transfer_id NOT IN (SELECT transfer_id FROM transaction_splits WHERE transfer_id IS NOT NULL)
		ORDER BY 1`)
	if err != nil {
		t.Fatalf("query transfer legs: %v", err)
	}
	defer rows.Close()
	var legs []transferLeg
	for rows.Next() {
		var id, status string
		if err := rows.Scan(&id, &status); err != nil {
			t.Fatalf("scan transfer leg: %v", err)
		}
		legs = append(legs, transferLeg{id: types.MustParseID(id), status: transaction.Status(status)})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	return legs
}

// toggled returns cleared for an uncleared status, and uncleared for a
// cleared one.
func toggled(status transaction.Status) transaction.Status {
	if status == transaction.StatusCleared {
		return transaction.StatusUncleared
	}
	return transaction.StatusCleared
}
