package undo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
)

// modelStep is a step of a CompoundCommand in these tests. It inserts its key
// in the table compound_steps on ExecuteIn and deletes it on UndoIn. execErr
// and undoErr, when set, are returned after the write, so only a rollback of
// the transaction can take the write back.
type modelStep struct {
	database         *db.DB
	key              int
	log              *[]string
	execErr, undoErr error
}

func (s *modelStep) Execute(ctx context.Context) error {
	return s.database.WithTx(ctx, func(tx db.Queryer) error { return s.ExecuteIn(ctx, tx) })
}

func (s *modelStep) Undo(ctx context.Context) error {
	return s.database.WithTx(ctx, func(tx db.Queryer) error { return s.UndoIn(ctx, tx) })
}

func (s *modelStep) ExecuteIn(ctx context.Context, tx db.Queryer) error {
	*s.log = append(*s.log, fmt.Sprintf("x%d", s.key))
	if _, err := tx.ExecContext(ctx, `INSERT INTO compound_steps VALUES (?)`, s.key); err != nil {
		return err
	}
	return s.execErr
}

func (s *modelStep) UndoIn(ctx context.Context, tx db.Queryer) error {
	*s.log = append(*s.log, fmt.Sprintf("u%d", s.key))
	res, err := tx.ExecContext(ctx, `DELETE FROM compound_steps WHERE key = ?`, s.key)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.Join(err, fmt.Errorf("step %d deleted %d rows, want 1", s.key, n))
	}
	return s.undoErr
}

func (s *modelStep) Description() string { return fmt.Sprintf("step %d", s.key) }

// newStepsDB returns a database with the empty table of the model steps.
func newStepsDB(t *testing.T) *db.DB {
	t.Helper()
	database := dbtest.New(t)
	if _, err := database.Conn().ExecContext(t.Context(), `CREATE TABLE compound_steps (key INTEGER)`); err != nil {
		t.Fatal(err)
	}
	return database
}

// stepKeys reads the keys in compound_steps, in order.
func stepKeys(t *testing.T, database *db.DB) []int {
	t.Helper()
	rows, err := database.Conn().QueryContext(t.Context(), `SELECT key FROM compound_steps ORDER BY key`)
	if err != nil {
		t.Fatal(err)
	}
	defer func(rows *sql.Rows) { _ = rows.Close() }(rows)
	var keys []int
	for rows.Next() {
		var k int
		if err := rows.Scan(&k); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, k)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return keys
}

// TestCompoundCommand_AllOrNothing_Property runs random compounds through
// Execute, Undo and Redo, each first with one step that fails and then with
// none (ARCH-03). A call that fails returns the error of the step itself and
// leaves the table as it was, with no undo or redo of a step to compensate; a
// call that works writes every step, first first, or takes back every step,
// last first.
func TestCompoundCommand_AllOrNothing_Property(t *testing.T) {
	t.Parallel()
	database := newStepsDB(t)
	rng := rand.New(rand.NewPCG(3, 0x636f6d706f756e64))
	for iter := range 40 {
		n := 1 + rng.IntN(5)
		var log, forward, backward []string
		var all []int
		model := make([]*modelStep, n)
		steps := make([]Step, n)
		for i := range n {
			model[i] = &modelStep{database: database, key: i, log: &log}
			steps[i] = model[i]
			all = append(all, i)
			forward = append(forward, fmt.Sprintf("x%d", i))
			backward = append([]string{fmt.Sprintf("u%d", i)}, backward...)
		}
		compound := NewCompoundCommand(database, "Create loan", steps...)

		for _, call := range []struct {
			name          string
			run           func(context.Context) error
			fault         func(s *modelStep) *error
			before, after []int
			order         []string
		}{
			{"Execute", compound.Execute, func(s *modelStep) *error { return &s.execErr }, nil, all, forward},
			{"Undo", compound.Undo, func(s *modelStep) *error { return &s.undoErr }, all, nil, backward},
			{"Redo", compound.Execute, func(s *modelStep) *error { return &s.execErr }, nil, all, forward},
			{"second Undo", compound.Undo, func(s *modelStep) *error { return &s.undoErr }, all, nil, backward},
		} {
			failAt := rng.IntN(n)
			failure := fmt.Errorf("iteration %d: fictional fault", iter)
			fault := call.fault(model[failAt])
			*fault, log = failure, nil
			if err := call.run(t.Context()); err != failure { //nolint:errorlint // the failure itself, not wrapped
				t.Fatalf("iteration %d: %s() = %v, want the failure %v itself", iter, call.name, err, failure)
			}
			if got := stepKeys(t, database); !slices.Equal(got, call.before) {
				t.Fatalf("iteration %d: %s() failed at step %d of %d: rows %v, want %v", iter, call.name, failAt, n, got, call.before)
			}
			if !slices.Equal(log, call.order[:len(log)]) {
				t.Fatalf("iteration %d: the failed %s() called %v, want a prefix of %v", iter, call.name, log, call.order)
			}

			*fault, log = nil, nil
			if err := call.run(t.Context()); err != nil {
				t.Fatalf("iteration %d: %s() = %v", iter, call.name, err)
			}
			if got := stepKeys(t, database); !slices.Equal(got, call.after) {
				t.Fatalf("iteration %d: rows after %s() = %v, want %v", iter, call.name, got, call.after)
			}
			if !slices.Equal(log, call.order) {
				t.Fatalf("iteration %d: %s() called %v, want %v", iter, call.name, log, call.order)
			}
		}
	}
}

// TestCompoundCommand_WithManager: a compound is one step of the undo stack,
// under its own description.
func TestCompoundCommand_WithManager(t *testing.T) {
	t.Parallel()
	database := newStepsDB(t)
	var log []string
	m := NewManager()
	if err := m.Execute(t.Context(), NewCompoundCommand(database, "Create loan",
		&modelStep{database: database, key: 1, log: &log},
		&modelStep{database: database, key: 2, log: &log},
	)); err != nil {
		t.Fatalf("Execute() = %v", err)
	}
	if got := m.UndoDescription(); got != "Create loan" {
		t.Errorf("UndoDescription() = %q, want %q", got, "Create loan")
	}
	if desc, err := m.Undo(t.Context()); err != nil || desc != "Create loan" {
		t.Fatalf("Undo() = %q, %v", desc, err)
	}
	if m.CanUndo() || !m.CanRedo() {
		t.Errorf("after the undo: CanUndo = %v, CanRedo = %v; want false, true", m.CanUndo(), m.CanRedo())
	}
}

// TestCompoundCommand_NoDatabase: a compound with no database is refused with
// an error, not a panic.
func TestCompoundCommand_NoDatabase(t *testing.T) {
	t.Parallel()
	c := NewCompoundCommand(nil, "Create loan")
	if err := c.Execute(t.Context()); err == nil {
		t.Error("Execute() = nil, want an error")
	}
	if err := c.Undo(t.Context()); err == nil {
		t.Error("Undo() = nil, want an error")
	}
}
