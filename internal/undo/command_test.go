package undo

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"
)

func TestCompoundCommand_Execute(t *testing.T) {
	t.Parallel()
	cmd1 := newMockCommand("Step 1")
	cmd2 := newMockCommand("Step 2")
	cmd3 := newMockCommand("Step 3")

	compound := NewCompoundCommand("Void transfer", cmd1, cmd2, cmd3)

	if err := compound.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}

	if cmd1.executed != 1 || cmd2.executed != 1 || cmd3.executed != 1 {
		t.Error("all sub-commands should be executed once")
	}
}

func TestCompoundCommand_Undo(t *testing.T) {
	t.Parallel()
	cmd1 := newMockCommand("Step 1")
	cmd2 := newMockCommand("Step 2")
	cmd3 := newMockCommand("Step 3")

	compound := NewCompoundCommand("Void transfer", cmd1, cmd2, cmd3)
	_ = compound.Execute()

	if err := compound.Undo(); err != nil {
		t.Fatalf("Undo() error = %v", err)
	}

	if cmd1.undone != 1 || cmd2.undone != 1 || cmd3.undone != 1 {
		t.Error("all sub-commands should be undone once")
	}
}

func TestCompoundCommand_UndoReverseOrder(t *testing.T) {
	t.Parallel()
	var order []string
	cmd1 := newMockCommand("Step 1")
	cmd1.onUndo = func() { order = append(order, "1") }
	cmd2 := newMockCommand("Step 2")
	cmd2.onUndo = func() { order = append(order, "2") }
	cmd3 := newMockCommand("Step 3")
	cmd3.onUndo = func() { order = append(order, "3") }

	compound := NewCompoundCommand("Test", cmd1, cmd2, cmd3)
	_ = compound.Execute()
	_ = compound.Undo()

	if len(order) != 3 {
		t.Fatalf("expected 3 undo calls, got %d", len(order))
	}
	if order[0] != "3" || order[1] != "2" || order[2] != "1" {
		t.Errorf("undo order = %v, want [3, 2, 1]", order)
	}
}

func TestCompoundCommand_ExecutePartialFailureRollback(t *testing.T) {
	t.Parallel()
	cmd1 := newMockCommand("Step 1")
	cmd2 := newMockCommand("Step 2")
	cmd2.execErr = errors.New("step 2 failed")
	cmd3 := newMockCommand("Step 3")

	compound := NewCompoundCommand("Partial failure", cmd1, cmd2, cmd3)

	err := compound.Execute()
	if err == nil {
		t.Fatal("Execute() should return error on partial failure")
	}

	// cmd1 should have been executed then rolled back
	if cmd1.executed != 1 {
		t.Errorf("cmd1 executed %d times, want 1", cmd1.executed)
	}
	if cmd1.undone != 1 {
		t.Errorf("cmd1 should be undone during rollback, got undone=%d", cmd1.undone)
	}

	// cmd2 failed, so it should have been attempted but not undone
	if cmd2.executed != 1 {
		t.Errorf("cmd2 executed %d times, want 1", cmd2.executed)
	}
	if cmd2.undone != 0 {
		t.Errorf("cmd2 should not be undone (it failed), got undone=%d", cmd2.undone)
	}

	// cmd3 should not have been executed at all
	if cmd3.executed != 0 {
		t.Errorf("cmd3 should not be executed after earlier failure, got executed=%d", cmd3.executed)
	}
}

func TestCompoundCommand_ExecuteFirstCommandFails(t *testing.T) {
	t.Parallel()
	cmd1 := newMockCommand("Step 1")
	cmd1.execErr = errors.New("first step failed")
	cmd2 := newMockCommand("Step 2")

	compound := NewCompoundCommand("First fails", cmd1, cmd2)

	err := compound.Execute()
	if err == nil {
		t.Fatal("Execute() should return error")
	}

	// No rollback needed since first command failed
	if cmd1.undone != 0 {
		t.Errorf("cmd1 should not be undone (nothing to rollback), got undone=%d", cmd1.undone)
	}
	if cmd2.executed != 0 {
		t.Errorf("cmd2 should not be executed, got executed=%d", cmd2.executed)
	}
}

func TestCompoundCommand_Description(t *testing.T) {
	t.Parallel()
	compound := NewCompoundCommand("Void transfer")
	if compound.Description() != "Void transfer" {
		t.Errorf("Description() = %q, want %q", compound.Description(), "Void transfer")
	}
}

func TestCompoundCommand_Empty(t *testing.T) {
	t.Parallel()
	compound := NewCompoundCommand("Empty")

	if err := compound.Execute(); err != nil {
		t.Fatalf("Execute() on empty compound should succeed, got %v", err)
	}
	if err := compound.Undo(); err != nil {
		t.Fatalf("Undo() on empty compound should succeed, got %v", err)
	}
}

func TestCompoundCommand_UndoError(t *testing.T) {
	t.Parallel()
	cmd1 := newMockCommand("Step 1")
	cmd2 := newMockCommand("Step 2")
	cmd2.undoErr = errors.New("undo failed")

	compound := NewCompoundCommand("Undo error", cmd1, cmd2)
	_ = compound.Execute()

	err := compound.Undo()
	if err == nil {
		t.Fatal("Undo() should return error when sub-command undo fails")
	}
}

func TestCompoundCommand_WithManager(t *testing.T) {
	t.Parallel()
	m := NewManager()
	cmd1 := newMockCommand("Void A")
	cmd2 := newMockCommand("Void B")

	compound := NewCompoundCommand("Void transfer", cmd1, cmd2)

	if err := m.Execute(compound); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}

	if m.UndoDescription() != "Void transfer" {
		t.Errorf("UndoDescription() = %q, want %q", m.UndoDescription(), "Void transfer")
	}

	desc, err := m.Undo()
	if err != nil {
		t.Fatalf("Undo() error = %v", err)
	}
	if desc != "Void transfer" {
		t.Errorf("Undo() desc = %q, want %q", desc, "Void transfer")
	}

	if cmd1.undone != 1 || cmd2.undone != 1 {
		t.Error("both sub-commands should be undone")
	}
}

// modelCommand is a sub-command of a CompoundCommand in the property tests.
// It adds its key to a shared state on Execute and removes it on Undo, and
// it is atomic, as each real command is: a call that fails changes nothing.
// execErrs and undoErrs give the error of each call by its number; a nil or
// missing entry is a call that succeeds.
type modelCommand struct {
	key                int
	state              map[int]bool
	log                *[]string
	execErrs, undoErrs []error
	execs, undos       int
}

func (c *modelCommand) Execute() error {
	n := c.execs
	c.execs++
	*c.log = append(*c.log, fmt.Sprintf("x%d", c.key))
	if n < len(c.execErrs) && c.execErrs[n] != nil {
		return c.execErrs[n]
	}
	c.state[c.key] = true
	return nil
}

func (c *modelCommand) Undo() error {
	n := c.undos
	c.undos++
	*c.log = append(*c.log, fmt.Sprintf("u%d", c.key))
	if n < len(c.undoErrs) && c.undoErrs[n] != nil {
		return c.undoErrs[n]
	}
	delete(c.state, c.key)
	return nil
}

func (c *modelCommand) Description() string { return fmt.Sprintf("step %d", c.key) }

// TestCompoundCommand_FailureRestores_Property runs random compounds in which
// one step fails, during Execute and during Undo, and in which some steps of
// the rollback that follows fail too (HIGH-36). Each step is atomic, so:
//   - when every rollback step works, the state after the failed call is the
//     state before it, and the error is the failure itself;
//   - the error always wraps the failure and each error of the rollback (the
//     old Execute dropped the rollback errors, and the old Undo stopped at the
//     failed step and left the later steps undone, with no rollback at all);
//   - Execute rolls back the steps that ran, last first; Undo rolls back by
//     executing again the steps that it undid, first first.
func TestCompoundCommand_FailureRestores_Property(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(36, 0x636f6d706f756e64))
	var sawClean, sawRollbackFailure [2]bool // [Execute, Undo]
	for iter := range 2000 {
		n := 1 + rng.IntN(6)
		state := map[int]bool{}
		var log []string
		cmds := make([]*modelCommand, n)
		subs := make([]Command, n)
		for i := range cmds {
			cmds[i] = &modelCommand{key: i, state: state, log: &log}
			subs[i] = cmds[i]
		}
		compound := NewCompoundCommand("Create loan", subs...)
		failure := fmt.Errorf("iteration %d: fictional fault", iter)
		fail := rng.IntN(n)
		var rollbackErrs []error
		inUndo := rng.IntN(2) == 1

		if !inUndo {
			// Execute fails at step fail; the steps before it roll back.
			cmds[fail].execErrs = []error{failure}
			for i := range fail {
				if rng.IntN(4) == 0 {
					err := fmt.Errorf("iteration %d: rollback of step %d fails", iter, i)
					cmds[i].undoErrs = []error{err}
					rollbackErrs = append(rollbackErrs, err)
				}
			}
		} else {
			if err := compound.Execute(); err != nil {
				t.Fatalf("iteration %d: Execute() = %v", iter, err)
			}
			log = nil
			// Undo fails at step fail; the steps after it, which it undid
			// first, roll back by executing again (their second Execute).
			cmds[fail].undoErrs = []error{failure}
			for i := fail + 1; i < n; i++ {
				if rng.IntN(4) == 0 {
					err := fmt.Errorf("iteration %d: rollback of step %d fails", iter, i)
					cmds[i].execErrs = []error{nil, err}
					rollbackErrs = append(rollbackErrs, err)
				}
			}
		}
		before := maps.Clone(state)

		var err error
		if inUndo {
			err = compound.Undo()
		} else {
			err = compound.Execute()
		}
		call := map[bool]string{false: "Execute", true: "Undo"}[inUndo]
		which := 0
		if inUndo {
			which = 1
		}
		if !errors.Is(err, failure) {
			t.Fatalf("iteration %d: %s() = %v, want it to wrap %v", iter, call, err, failure)
		}
		for _, rerr := range rollbackErrs {
			if !errors.Is(err, rerr) {
				t.Errorf("iteration %d: %s() = %v, want it to wrap the rollback error %v", iter, call, err, rerr)
			}
		}
		if len(rollbackErrs) > 0 {
			sawRollbackFailure[which] = true
			continue
		}
		sawClean[which] = true
		// A clean rollback returns the failure itself, not a wrapper.
		if err != failure {
			t.Errorf("iteration %d: %s() = %v, want the failure %v itself", iter, call, err, failure)
		}
		if !maps.Equal(state, before) {
			t.Errorf("iteration %d: %s() failed at step %d of %d: state %v, want %v as before the call",
				iter, call, fail, n, state, before)
		}

		// The order of the calls: Execute ran 0..fail, then undid fail-1..0;
		// Undo undid n-1..fail, then executed fail+1..n-1 again.
		var want []string
		if inUndo {
			for i := n - 1; i >= fail; i-- {
				want = append(want, fmt.Sprintf("u%d", i))
			}
			for i := fail + 1; i < n; i++ {
				want = append(want, fmt.Sprintf("x%d", i))
			}
		} else {
			for i := 0; i <= fail; i++ {
				want = append(want, fmt.Sprintf("x%d", i))
			}
			for i := fail - 1; i >= 0; i-- {
				want = append(want, fmt.Sprintf("u%d", i))
			}
		}
		if !slices.Equal(log, want) {
			t.Errorf("iteration %d: %s() calls = %v, want %v", iter, call, log, want)
		}
	}
	for i, name := range []string{"Execute", "Undo"} {
		if !sawClean[i] || !sawRollbackFailure[i] {
			t.Errorf("%s: a clean rollback seen = %v, a failed rollback seen = %v; want both",
				name, sawClean[i], sawRollbackFailure[i])
		}
	}
}
