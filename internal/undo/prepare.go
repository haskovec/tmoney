package undo

import (
	"errors"
	"fmt"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/wiring"
)

// Joinable is a Command whose first Execute can run in a database transaction
// that the caller opened. ExecuteIn does what the first Execute does, with each
// service of the command bound to tx. The command keeps its own services, which
// are not bound, for Undo and Redo, so it can go on the undo stack after the
// transaction commits.
type Joinable interface {
	Command
	ExecuteIn(tx db.Queryer) error
}

// PrepareCommand runs prepare and the first Execute of the command that
// prepare returns in one database transaction. prepare writes what the command
// needs and that is not on file yet, such as the payee that the user typed by
// name or a default category, and builds the command with their IDs. So a
// write that the command refuses leaves nothing: no row and no new payee or
// category. Before, a dialog or a CLI command created the payee first, in a
// transaction of its own, and a refused write left it.
//
// Undo and Redo are those of the command that prepare returned. Undo keeps
// what prepare wrote, as the undo of the old order did: a later command can
// name the same payee or category by then, and the Redo writes the row back
// with the ID that it got.
type PrepareCommand struct {
	db      *db.DB
	prepare func(tx db.Queryer) (Joinable, error)
	// inner is the command that the first Execute committed, and nil before.
	// A later Execute is its Redo.
	inner Joinable
}

// NewPrepareCommand returns a command whose first Execute runs prepare and
// then the command that prepare returns, in one transaction of database.
func NewPrepareCommand(database *db.DB, prepare func(tx db.Queryer) (Joinable, error)) *PrepareCommand {
	return &PrepareCommand{db: database, prepare: prepare}
}

// Execute runs prepare and its command in one transaction the first time, and
// the command's own Execute (the Redo) after that.
func (c *PrepareCommand) Execute() error {
	if c.inner != nil {
		return c.inner.Execute()
	}
	// A command built with a nil input, or a prepare step that gives no
	// command and no error, is refused with an error, not a panic; a refusal
	// in the transaction rolls back what prepare wrote.
	if c.prepare == nil {
		return errors.New("PrepareCommand: no prepare step")
	}
	if c.db == nil {
		return errors.New("PrepareCommand: no database")
	}
	var inner Joinable
	if err := c.db.WithTx(func(tx db.Queryer) error {
		cmd, err := c.prepare(tx)
		if err != nil {
			return err
		}
		if wiring.IsNil(cmd) {
			return errors.New("PrepareCommand: the prepare step gave no command")
		}
		if err := cmd.ExecuteIn(tx); err != nil {
			return err
		}
		inner = cmd
		return nil
	}); err != nil {
		return err
	}
	c.inner = inner
	return nil
}

// Undo is the Undo of the command that the first Execute committed. What
// prepare wrote stays.
func (c *PrepareCommand) Undo() error {
	if c.inner == nil {
		return errors.New("PrepareCommand: cannot undo before Execute")
	}
	return c.inner.Undo()
}

// Description is the description of the command that the first Execute
// committed. The undo stack holds only a command that ran.
func (c *PrepareCommand) Description() string {
	if c.inner == nil {
		return "Write"
	}
	return c.inner.Description()
}

// ExecuteIn runs each step's ExecuteIn in order, in tx. A step that fails
// stops the run, and the caller's transaction then rolls back the steps that
// ran, so no compensation is needed, as it is in Execute. Each step must be
// Joinable and not nil.
func (c *CompoundCommand) ExecuteIn(tx db.Queryer) error {
	for i, cmd := range c.commands {
		if wiring.IsNil(cmd) {
			return fmt.Errorf("%s: step %d is nil", c.description, i+1)
		}
		j, ok := cmd.(Joinable)
		if !ok {
			return fmt.Errorf("%s: step %q cannot join a transaction", c.description, cmd.Description())
		}
		if err := j.ExecuteIn(tx); err != nil {
			return err
		}
	}
	return nil
}
