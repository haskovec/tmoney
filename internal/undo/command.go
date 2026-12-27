// Package undo provides an undo/redo framework using the command pattern.
// The undo history is session-based and not persisted to the database.
package undo

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/wiring"
)

// Command represents an undoable operation. Each command knows how to
// execute itself and reverse its effect.
type Command interface {
	// Execute performs the operation.
	Execute(ctx context.Context) error
	// Undo reverses the operation.
	Undo(ctx context.Context) error
	// Description returns a human-readable description (e.g. "Create transaction").
	Description() string
}

// Step is a command that a CompoundCommand can hold: its Execute, its Undo and
// its Redo can each run in a database transaction that the caller opened. Its
// ExecuteIn is its Redo too.
type Step interface {
	Joinable
	// UndoIn is Undo in tx.
	UndoIn(ctx context.Context, tx db.Queryer) error
}

// CompoundCommand groups multiple commands into a single undo step. Execute,
// Undo and Redo each run every step in one database transaction, so a step
// that fails leaves the file as it was before the call.
type CompoundCommand struct {
	db          *db.DB
	steps       []Step
	description string
}

// NewCompoundCommand creates a compound command from the given steps. database
// runs each Execute, Undo and Redo in one transaction.
func NewCompoundCommand(database *db.DB, description string, steps ...Step) *CompoundCommand {
	return &CompoundCommand{
		db:          database,
		steps:       steps,
		description: description,
	}
}

// Execute runs all steps in order, in one transaction. The error is that of
// the step that failed.
func (c *CompoundCommand) Execute(ctx context.Context) error {
	return c.inTx(ctx, func(tx db.Queryer) error { return c.ExecuteIn(ctx, tx) })
}

// ExecuteIn runs each step's ExecuteIn in order, in tx. A step that fails
// stops the run, and the caller's transaction then rolls back the steps that
// ran.
func (c *CompoundCommand) ExecuteIn(ctx context.Context, tx db.Queryer) error {
	for i, step := range c.steps {
		if wiring.IsNil(step) {
			return fmt.Errorf("%s: step %d is nil", c.description, i+1)
		}
		if err := step.ExecuteIn(ctx, tx); err != nil {
			return err
		}
	}
	return nil
}

// Undo reverses all steps, last first, in one transaction. The error is that
// of the step that failed, and the command stays as it was on the stack.
func (c *CompoundCommand) Undo(ctx context.Context) error {
	return c.inTx(ctx, func(tx db.Queryer) error {
		for _, step := range slices.Backward(c.steps) {
			if err := step.UndoIn(ctx, tx); err != nil {
				return err
			}
		}
		return nil
	})
}

// inTx runs fn in one new transaction.
func (c *CompoundCommand) inTx(ctx context.Context, fn func(tx db.Queryer) error) error {
	if c.db == nil {
		return errors.New("CompoundCommand: no database")
	}
	return c.db.WithTx(ctx, fn)
}

// Description returns the compound command's description.
func (c *CompoundCommand) Description() string {
	return c.description
}
