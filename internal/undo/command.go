// Package undo provides an undo/redo framework using the command pattern.
// The undo history is session-based and not persisted to the database.
package undo

import (
	"fmt"
	"slices"
	"strings"
)

// Command represents an undoable operation. Each command knows how to
// execute itself and reverse its effect.
type Command interface {
	// Execute performs the operation.
	Execute() error
	// Undo reverses the operation.
	Undo() error
	// Description returns a human-readable description (e.g. "Create transaction").
	Description() string
}

// CompoundCommand groups multiple commands into a single undo step.
//
// A failed Execute or Undo leaves the data as it was before the call: the
// steps that already ran are rolled back. The steps cannot share one database
// transaction, because each sub-command opens its own (db.WithTx is not
// re-entrant), so the rollback is a compensation: Execute undoes the steps that
// it ran, and Undo executes again the steps that it undid. Each sub-command is
// atomic, so this gives the data back unless a rollback step fails too; the
// error then names each failure.
type CompoundCommand struct {
	commands    []Command
	description string
}

// NewCompoundCommand creates a compound command from the given sub-commands.
func NewCompoundCommand(description string, commands ...Command) *CompoundCommand {
	return &CompoundCommand{
		commands:    commands,
		description: description,
	}
}

// Execute runs all sub-commands in order. If one fails, the ones that ran are
// undone, last first. The error is the failure itself, or, when a rollback
// step fails too, an error that wraps the failure and each rollback error.
func (c *CompoundCommand) Execute() error {
	for i, cmd := range c.commands {
		if err := cmd.Execute(); err != nil {
			var rollback []error
			for _, done := range slices.Backward(c.commands[:i]) {
				if uerr := done.Undo(); uerr != nil {
					rollback = append(rollback, fmt.Errorf("undo %q: %w", done.Description(), uerr))
				}
			}
			return compoundFailure(err, rollback)
		}
	}
	return nil
}

// Undo reverses all sub-commands in reverse order. If one fails, the ones that
// it undid are executed again, first first, so the step stays as it was on the
// stack. The error is the failure itself, or, when a rollback step fails too,
// an error that wraps the failure and each rollback error.
func (c *CompoundCommand) Undo() error {
	for i, cmd := range slices.Backward(c.commands) {
		if err := cmd.Undo(); err != nil {
			var rollback []error
			for _, undone := range c.commands[i+1:] {
				if xerr := undone.Execute(); xerr != nil {
					rollback = append(rollback, fmt.Errorf("redo %q: %w", undone.Description(), xerr))
				}
			}
			return compoundFailure(err, rollback)
		}
	}
	return nil
}

// Description returns the compound command's description.
func (c *CompoundCommand) Description() string {
	return c.description
}

// compoundFailure is the error of a failed step: the failure itself when the
// rollback gave the data back, else a rollbackError.
func compoundFailure(err error, rollback []error) error {
	if len(rollback) == 0 {
		return err
	}
	return &rollbackError{err: err, rollback: rollback}
}

// rollbackError is a failed step of a CompoundCommand whose rollback failed
// too, so the data is not as it was before the call. It is on one line, for
// the status bar.
type rollbackError struct {
	err      error
	rollback []error
}

func (e *rollbackError) Error() string {
	msgs := make([]string, len(e.rollback))
	for i, err := range e.rollback {
		msgs[i] = err.Error()
	}
	return fmt.Sprintf("%v; the rollback also failed, so the change is only partly reversed: %s",
		e.err, strings.Join(msgs, "; "))
}

// Unwrap gives the failure and each rollback error, for errors.Is and errors.As.
func (e *rollbackError) Unwrap() []error {
	return append([]error{e.err}, e.rollback...)
}
