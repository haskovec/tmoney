package undo

import (
	"context"
	"fmt"

	"github.com/haskovec/tmoney/internal/reconciliation"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// FinishReconciliationCommand finishes a reconciliation session and can undo it
// by restoring all transaction statuses and reopening the session.
type FinishReconciliationCommand struct {
	reconSvc  *reconciliation.Service
	accountID types.ID
	txnIDs    []types.ID

	// Captured on Execute
	sessionID        types.ID
	previousStatuses map[types.ID]transaction.Status
	count            int
}

// NewFinishReconciliationCommand creates a command that will finish a reconciliation session.
// The accountID identifies the account being reconciled, and txnIDs are the checked
// transactions to be marked as reconciled. Previous statuses are captured at execute time.
func NewFinishReconciliationCommand(
	reconSvc *reconciliation.Service,
	accountID types.ID,
	txnIDs []types.ID,
) *FinishReconciliationCommand {
	return &FinishReconciliationCommand{
		reconSvc:  reconSvc,
		accountID: accountID,
		txnIDs:    txnIDs,
	}
}

// Execute finishes the active session. The service reads the session that it
// completes and the status of each row before the finish in the transaction
// of the finish, so the undo reopens that session and gives back those
// statuses. A redo runs Execute again, and it finishes only the session that
// the undo reopened (reconciliation.Service.RedoFinish): the checked rows are
// the rows of that session's statement.
func (c *FinishReconciliationCommand) Execute(ctx context.Context) error {
	var (
		done *reconciliation.Finished
		err  error
	)
	if c.sessionID == types.NilID {
		done, err = c.reconSvc.FinishReconciliationUndoable(ctx, c.accountID, c.txnIDs, false)
	} else {
		done, err = c.reconSvc.RedoFinish(ctx, c.sessionID, c.accountID, c.txnIDs, false)
	}
	if err != nil {
		return err
	}
	c.sessionID = done.SessionID
	c.previousStatuses = done.PreviousStatuses
	c.count = len(c.previousStatuses)
	return nil
}

func (c *FinishReconciliationCommand) Undo(ctx context.Context) error {
	// Restore transaction statuses and reopen the session atomically — one
	// service call, one transaction (mirrors the atomic FinishReconciliation).
	if err := c.reconSvc.UndoFinish(ctx, c.sessionID, c.previousStatuses); err != nil {
		return fmt.Errorf("failed to undo reconciliation finish: %w", err)
	}

	return nil
}

func (c *FinishReconciliationCommand) Description() string {
	return fmt.Sprintf("Reconcile %d transactions", c.count)
}
