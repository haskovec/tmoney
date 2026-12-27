package undo

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// RecordedCommand is an action whose undo and redo write rows, not a reverse
// action. Its first Execute runs the action and records each row that it
// added, changed or deleted, as the row was before and as it is after. Undo
// writes the rows before back, each value of them, and Redo the rows after.
//
// A reverse action (delete what a create made) cannot give back all: an edit
// of a security loses its last values, and a buy can heal lots, move the basis
// of later transfers and store a price. The rows give the state itself, so
// one command is the undo of each such action.
//
// Undo and Redo change nothing, and return a ChangedSinceError, when the rows
// are not as the action left them, or when a later row needs one that would
// go. After a trade, all the ledger rows of its security must be as they were:
// a later sale took from the lots, or from the average cost, that the trade
// made. Only a price that a trade stored can be different: the later price
// then stays (see sidePrice).
type RecordedCommand struct {
	db          *db.DB
	description string
	action      func(ctx context.Context) error
	// recorded has the changes of each transaction that the action committed,
	// in their order. It is nil before the first Execute.
	recorded []recording
}

// NewRecordedCommand returns a command whose first Execute runs action. The
// writes of action must go through WithTx of database, with the context that
// action gets, and change only recordedTables.
func NewRecordedCommand(database *db.DB, description string, action func(ctx context.Context) error) *RecordedCommand {
	return &RecordedCommand{db: database, description: description, action: action}
}

// Execute runs the action the first time, and is the redo after that. The
// error of the action comes back as it is.
func (c *RecordedCommand) Execute(ctx context.Context) error {
	if c.db == nil || c.action == nil {
		return errors.New("RecordedCommand: no database or no action")
	}
	if c.recorded != nil {
		return c.db.WithTx(ctx, func(tx db.Queryer) error {
			for _, rec := range c.recorded {
				if err := c.write(ctx, tx, rec, "redo"); err != nil {
					return err
				}
			}
			return nil
		})
	}
	recorded := []recording{}
	err := c.action(db.AroundTx(ctx, func(ctx context.Context, tx db.Queryer, work func() error) (func(), error) {
		rec, err := recordChanges(ctx, c.db.Conn(), tx, work)
		if err != nil || len(rec.changes) == 0 {
			return nil, err
		}
		return func() { recorded = append(recorded, rec) }, nil
	}))
	if err != nil {
		if len(recorded) == 0 {
			return err
		}
		c.description += " (the part that was saved)"
	}
	c.recorded = recorded
	return err
}

// Undo writes back the rows as they were before the action.
func (c *RecordedCommand) Undo(ctx context.Context) error {
	if c.recorded == nil {
		return errors.New("RecordedCommand: cannot undo before Execute")
	}
	return c.db.WithTx(ctx, func(tx db.Queryer) error {
		for _, rec := range slices.Backward(c.recorded) {
			if err := c.write(ctx, tx, rec.reversed(), "undo"); err != nil {
				return err
			}
		}
		return nil
	})
}

// Description returns the name of the action.
func (c *RecordedCommand) Description() string { return c.description }

// changed reports whether the action changed a row.
func (c *RecordedCommand) changed() bool { return len(c.recorded) > 0 }

// ChangedSinceError reports an undo or a redo that is not possible any more.
// Nothing was changed.
type ChangedSinceError struct {
	Verb        string // "undo" or "redo"
	Description string // of the command
	Reason      string
}

func (e *ChangedSinceError) Error() string {
	return fmt.Sprintf("cannot %s %q: %s", e.Verb, e.Description, e.Reason)
}

// write takes the rows of rec from their state before to their state after, in
// tx. It reads all that can refuse the write first.
func (c *RecordedCommand) write(ctx context.Context, tx db.Queryer, rec recording, verb string) error {
	refuse := func(reason string) error {
		return &ChangedSinceError{Verb: verb, Description: c.description, Reason: reason}
	}
	if err := rec.checkAccountsOpen(ctx, tx); err != nil {
		return err
	}
	if same, err := rec.ledgerIsBefore(ctx, tx); err != nil {
		return err
	} else if !same {
		return refuse("a transaction, a lot, a corporate action or a price of the security was changed later")
	}
	var changes []rowChange
	for _, ch := range rec.changes {
		now, err := rec.read(ctx, tx, ch.table, ch.id)
		if err != nil {
			return err
		}
		switch {
		case rec.same(ch.table, now, ch.before):
			changes = append(changes, ch)
		case !rec.sidePrice(ch):
			return refuse(fmt.Sprintf("the %s was changed later", ch.table.what))
		}
	}
	// The deletes run first, because a row that comes back can have the
	// unique key of one that goes.
	for _, ch := range changes {
		if ch.after == nil {
			if err := rec.remove(ctx, tx, ch); err != nil {
				return err
			}
		}
	}
	for _, ch := range changes {
		if ch.after == nil {
			continue
		}
		reason, err := rec.blocked(ctx, tx, ch)
		if err != nil {
			return err
		}
		if reason != "" && rec.sidePrice(ch) {
			continue
		}
		if reason != "" {
			return refuse(reason)
		}
		if err := rec.put(ctx, tx, ch); err != nil {
			return err
		}
	}
	return c.checkDeletedSecurities(ctx, tx, rec, refuse)
}

// checkDeletedSecurities refuses the write when it deleted a security that a
// row on file still names.
func (c *RecordedCommand) checkDeletedSecurities(ctx context.Context, tx db.Queryer, rec recording, refuse func(string) error) error {
	repo := security.NewRepository(c.db).WithTx(tx)
	for _, ch := range rec.changes {
		if ch.table.name != "securities" || ch.after != nil {
			continue
		}
		id, err := types.ParseID(ch.id)
		if err != nil {
			return err
		}
		err = repo.CheckUnused(ctx, id)
		if used, ok := errors.AsType[*dberrors.HasDependentsError](err); ok {
			return refuse("the security has " + used.Dependents + " now")
		}
		if err != nil {
			return err
		}
	}
	return nil
}
