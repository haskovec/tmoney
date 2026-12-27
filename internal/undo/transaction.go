package undo

import (
	"context"
	"errors"
	"fmt"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// =============================================================================
// CreateTransactionCommand
// =============================================================================

// CreateTransactionCommand creates a transaction and can undo it by deleting.
type CreateTransactionCommand struct {
	svc    *transaction.Service
	txn    *transaction.Transaction
	splits []*transaction.Split // optional splits for split transactions
	// undone is the delete that the last Undo ran, and nil before an Undo and
	// after a Redo. Redo is its undo: the rows come back as the delete found
	// them, each transfer line's counterpart under its own row ID, so a command
	// higher on the redo stack that names the counterpart still finds it.
	undone *DeleteTransactionCommand
}

// NewCreateTransactionCommand creates a command that will create a transaction.
// The transaction is created on Execute and deleted on Undo.
func NewCreateTransactionCommand(svc *transaction.Service, txn *transaction.Transaction) *CreateTransactionCommand {
	return &CreateTransactionCommand{
		svc: svc,
		txn: txn,
	}
}

// NewCreateTransactionWithSplitsCommand creates a command that will create a
// transaction with splits. Both are created on Execute and deleted on Undo.
func NewCreateTransactionWithSplitsCommand(svc *transaction.Service, txn *transaction.Transaction, splits []*transaction.Split) *CreateTransactionCommand {
	return &CreateTransactionCommand{
		svc:    svc,
		txn:    txn,
		splits: splits,
	}
}

func (c *CreateTransactionCommand) Execute(ctx context.Context) error {
	if c.undone != nil {
		if err := c.undone.Undo(ctx); err != nil {
			return err
		}
		c.undone = nil
		return nil
	}
	return c.create(ctx, c.svc)
}

// ExecuteIn creates the row in tx. It is the first Execute only: a Redo
// writes back the rows that the Undo deleted, through Execute.
func (c *CreateTransactionCommand) ExecuteIn(ctx context.Context, tx db.Queryer) error {
	if c.undone != nil {
		return errors.New("CreateTransactionCommand: ExecuteIn after an Undo")
	}
	return c.create(ctx, c.svc.InTx(tx))
}

// create writes the row, with its splits when it has them, through svc.
func (c *CreateTransactionCommand) create(ctx context.Context, svc *transaction.Service) error {
	if len(c.splits) > 0 {
		return svc.CreateWithSplits(ctx, c.txn, c.splits)
	}
	return svc.Create(ctx, c.txn)
}

// Undo deletes the row through a DeleteTransactionCommand, which keeps the
// rows that it deletes for the redo.
func (c *CreateTransactionCommand) Undo(ctx context.Context) error {
	del := NewDeleteTransactionCommand(c.svc, c.txn.ID)
	if err := del.Execute(ctx); err != nil {
		return err
	}
	c.undone = del
	return nil
}

func (c *CreateTransactionCommand) Description() string {
	return "Create transaction"
}

// =============================================================================
// EditTransactionCommand
// =============================================================================

// EditTransactionCommand edits a transaction and can undo it by restoring
// the previous state.
type EditTransactionCommand struct {
	svc *transaction.Service
	// before is the row, its splits and their counterparts, read on Execute:
	// Undo writes them back.
	before *splitState
	after  *transaction.Transaction // desired new state
}

// NewEditTransactionCommand creates a command that will update a transaction.
// The before state is captured at execute time by reading from the database.
func NewEditTransactionCommand(svc *transaction.Service, after *transaction.Transaction) *EditTransactionCommand {
	return &EditTransactionCommand{
		svc:   svc,
		after: after,
	}
}

func (c *EditTransactionCommand) Execute(ctx context.Context) error {
	return c.svc.RunInTx(ctx, func(svc *transaction.Service) error { return c.edit(ctx, svc) })
}

// ExecuteIn is Execute in tx.
func (c *EditTransactionCommand) ExecuteIn(ctx context.Context, tx db.Queryer) error {
	return c.edit(ctx, c.svc.InTx(tx))
}

// edit reads the state that Undo writes back and writes the edit, through svc,
// which is bound to one transaction: no other write can come between the two.
func (c *EditTransactionCommand) edit(ctx context.Context, svc *transaction.Service) error {
	before, err := readSplitState(ctx, svc, c.after.ID)
	if err != nil {
		return err
	}
	if err := svc.Update(ctx, c.after); err != nil {
		return err
	}
	c.before = before
	return nil
}

// Undo writes the row back through Revert, not Update: a date edit of a split
// moved the counterpart of each transfer line to the new date, and each
// counterpart gets back its own date, which can be another than the parent's.
func (c *EditTransactionCommand) Undo(ctx context.Context) error {
	if c.before == nil {
		return fmt.Errorf("EditTransactionCommand: cannot undo before Execute")
	}
	return c.svc.Revert(ctx, c.before.txn, c.before.counterparts)
}

func (c *EditTransactionCommand) Description() string {
	return "Edit transaction"
}

// =============================================================================
// DeleteTransactionCommand
// =============================================================================

// DeleteTransactionCommand deletes a transaction and can undo it by recreating.
//
// transaction.Service.Delete refuses a transfer-linked row (a leg of a whole
// transfer, or the counterpart of a split's transfer line), so this command
// deletes a plain row or a split parent only, and never lands on the undo
// stack for the other kinds.
type DeleteTransactionCommand struct {
	svc *transaction.Service
	id  types.ID
	// before is the row, its splits and their counterparts, read on Execute:
	// Undo writes them back.
	before *splitState
}

// NewDeleteTransactionCommand creates a command that will delete a transaction.
// The full entity is captured at execute time so it can be recreated on undo.
func NewDeleteTransactionCommand(svc *transaction.Service, id types.ID) *DeleteTransactionCommand {
	return &DeleteTransactionCommand{
		svc: svc,
		id:  id,
	}
}

func (c *DeleteTransactionCommand) Execute(ctx context.Context) error {
	return c.svc.RunInTx(ctx, func(svc *transaction.Service) error {
		before, err := readSplitState(ctx, svc, c.id)
		if err != nil {
			return err
		}
		if err := svc.Delete(ctx, c.id); err != nil {
			return err
		}
		c.before = before
		return nil
	})
}

// Undo writes the row back as it was. RecreateWithSplits, not Create: Create
// would give an uncategorized row its payee's default category, and would give
// each transfer line a new counterpart, so a later command on the stack that
// names the counterpart would not find it.
func (c *DeleteTransactionCommand) Undo(ctx context.Context) error {
	if c.before == nil {
		return fmt.Errorf("DeleteTransactionCommand: cannot undo before Execute")
	}
	return c.svc.RecreateWithSplits(ctx, c.before.txn, c.before.splits, c.before.counterparts)
}

func (c *DeleteTransactionCommand) Description() string {
	return "Delete transaction"
}

// =============================================================================
// VoidTransactionCommand
// =============================================================================

// VoidTransactionCommand voids a transaction and can undo it by restoring
// the original amount, memo, and status.
type VoidTransactionCommand struct {
	svc *transaction.Service
	id  types.ID
	// before is the row, its splits and their counterparts as Execute found
	// them: the void removes the splits and the counterparts, and Undo writes
	// each one back as it was.
	before *splitState
}

// NewVoidTransactionCommand creates a command that will void a transaction.
// The original amount, memo, and status are captured at execute time.
func NewVoidTransactionCommand(svc *transaction.Service, id types.ID) *VoidTransactionCommand {
	return &VoidTransactionCommand{
		svc: svc,
		id:  id,
	}
}

func (c *VoidTransactionCommand) Execute(ctx context.Context) error {
	return c.svc.RunInTx(ctx, func(svc *transaction.Service) error {
		before, err := readSplitState(ctx, svc, c.id)
		if err != nil {
			return err
		}
		if err := svc.VoidTransaction(ctx, c.id); err != nil {
			return err
		}
		c.before = before
		return nil
	})
}

func (c *VoidTransactionCommand) Undo(ctx context.Context) error {
	if c.before == nil {
		return fmt.Errorf("VoidTransactionCommand: cannot undo before Execute")
	}
	// Restore the row (bypassing the void check in Update) and its removed splits
	// in one transaction so the undo can't leave the row restored but split-less.
	b := c.before
	return c.svc.RestoreVoidedTransactionWithSplits(ctx, c.id, b.txn.Amount, b.txn.Memo, b.txn.Status, b.splits, b.counterparts)
}

func (c *VoidTransactionCommand) Description() string {
	return "Void transaction"
}

// The four transfer commands that used to live here — CreateTransferCommand,
// DeleteTransferCommand, VoidTransferCommand and EditTransferCommand — now live
// in transfer.go, built on transfer.Service. Together with
// investment_transfer.go's three create commands they were seven commands for
// one concept, because there were four create paths and two edit paths with
// three different result shapes between them. See transfer.go.

// =============================================================================
// EditTransactionWithSplitsCommand
// =============================================================================

// EditTransactionWithSplitsCommand edits a transaction's parent fields and
// replaces its splits in one undo unit. It handles all four cases:
// plain→plain (no splits change), plain→split, split→plain, split→split.
// On Undo it restores both the parent and the prior split set.
type EditTransactionWithSplitsCommand struct {
	svc         *transaction.Service
	after       *transaction.Transaction
	afterSplits []*transaction.Split
	// before is the row, its splits and their counterparts as Execute found
	// them: Undo writes them back.
	before *splitState
	// redo is the same as the last Undo found it, and nil before an Undo and
	// after a Redo: Redo writes it back, so that a line that the edit added
	// gets back its counterpart as it was, not a new row.
	redo *splitState
}

// NewEditTransactionWithSplitsCommand creates a command that updates the
// transaction and replaces its splits with afterSplits. afterSplits may be
// empty to convert a split transaction back to a plain one.
func NewEditTransactionWithSplitsCommand(svc *transaction.Service, after *transaction.Transaction, afterSplits []*transaction.Split) *EditTransactionWithSplitsCommand {
	return &EditTransactionWithSplitsCommand{
		svc:         svc,
		after:       after,
		afterSplits: afterSplits,
	}
}

func (c *EditTransactionWithSplitsCommand) Execute(ctx context.Context) error {
	if err := c.svc.RunInTx(ctx, func(svc *transaction.Service) error { return c.edit(ctx, svc) }); err != nil {
		return err
	}
	// Dropped only after the commit: a redo that rolls back needs it again.
	c.redo = nil
	return nil
}

// ExecuteIn is Execute in tx. It is the first Execute only: a Redo writes back
// what the Undo found, through Execute.
func (c *EditTransactionWithSplitsCommand) ExecuteIn(ctx context.Context, tx db.Queryer) error {
	if c.redo != nil {
		return errors.New("EditTransactionWithSplitsCommand: ExecuteIn after an Undo")
	}
	return c.edit(ctx, c.svc.InTx(tx))
}

// edit reads the state that Undo writes back and writes the edit or its redo,
// through svc, which is bound to one transaction.
func (c *EditTransactionWithSplitsCommand) edit(ctx context.Context, svc *transaction.Service) error {
	before, err := readSplitState(ctx, svc, c.after.ID)
	if err != nil {
		return err
	}

	// Update the parent first, then let ReplaceSplits reconcile the splits
	// against the current set. Migration 026 dropped
	// transaction_splits' inbound FK, so updating a parent that still has split
	// children no longer trips DuckDB's FK-on-rewrite error — and keeping the old
	// rows in place lets ReplaceSplits preserve each retained transfer line's
	// counterpart instead of churning it through a clear-then-recreate cycle.
	if c.redo != nil {
		err = svc.RevertWithSplits(ctx, c.redo.txn, c.redo.splits, c.redo.counterparts)
	} else {
		err = svc.UpdateWithSplits(ctx, c.after, c.afterSplits)
	}
	if err != nil {
		return err
	}
	c.before = before
	return nil
}

func (c *EditTransactionWithSplitsCommand) Undo(ctx context.Context) error {
	if c.before == nil {
		return fmt.Errorf("EditTransactionWithSplitsCommand: cannot undo before Execute")
	}
	var current *splitState
	// Mirror the Execute ordering: restore the parent, then let ReplaceSplits
	// reconcile the current (after) split set back to the original one,
	// re-linking each restored transfer line to its counterpart — atomically.
	// RevertWithSplits, not UpdateWithSplits: a line that the edit removed
	// comes back with its counterpart as it was, and without the currency
	// check of a new line. The state for the redo is read in the same
	// transaction.
	if err := c.svc.RunInTx(ctx, func(svc *transaction.Service) error {
		var err error
		if current, err = readSplitState(ctx, svc, c.after.ID); err != nil {
			return err
		}
		return svc.RevertWithSplits(ctx, c.before.txn, c.before.splits, c.before.counterparts)
	}); err != nil {
		return err
	}
	c.redo = current
	return nil
}

func (c *EditTransactionWithSplitsCommand) Description() string {
	return "Edit transaction"
}

// splitState is a row with its splits and the counterparts of its transfer
// lines, as a command read it before a write that it can undo, in the
// transaction of that write.
type splitState struct {
	txn          *transaction.Transaction
	splits       []*transaction.Split
	counterparts map[types.ID]transaction.LineCounterpart
}

// readSplitState reads the row id, its splits and their counterparts.
func readSplitState(ctx context.Context, svc *transaction.Service, id types.ID) (*splitState, error) {
	txn, err := svc.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	splits, err := svc.GetSplits(ctx, id)
	if err != nil {
		return nil, err
	}
	counterparts, err := svc.TransferLineCounterparts(ctx, splits)
	if err != nil {
		return nil, err
	}
	return &splitState{txn: txn, splits: splits, counterparts: counterparts}, nil
}
