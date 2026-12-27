package undo

import (
	"context"
	"fmt"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/transfer"
)

// AutoPostCommand represents an auto-post session that created transactions
// on file open. Each auto-post session is a single undo step that groups
// all auto-posted transactions together.
//
// The command is pushed onto the undo stack after the auto-post has run (via
// Manager.Push), since auto-posting runs asynchronously on startup. So Undo runs
// first, and Execute runs only as a redo: it writes back what the last Undo
// removed. postBatch does both, and says how.
//
// Execute used to be a no-op. A redo then wrote nothing but put the command back
// on the undo stack, and the next undo failed on rows that were already gone,
// with the command stuck on top of the stack.
type AutoPostCommand struct {
	batch postBatch
	count int
}

// NewAutoPostCommand creates a command representing an already-completed
// auto-post session. The summary contains the created transactions and
// the before-state of each scheduled transaction for undo. database runs each
// Undo and Redo in one transaction.
func NewAutoPostCommand(
	database *db.DB,
	txnSvc *transaction.Service,
	transferSvc *transfer.Service,
	scheduledSvc *scheduled.Service,
	summary *scheduled.AutoPostSummary,
) *AutoPostCommand {
	c := &AutoPostCommand{
		batch: postBatch{
			db:           database,
			txnSvc:       txnSvc,
			transferSvc:  transferSvc,
			scheduledSvc: scheduledSvc,
		},
		count: summary.PostedCount,
	}
	for _, result := range summary.Results {
		sched := postedSchedule{before: result.BeforeSchedule}
		// The regular rows of a transfer occurrence are legs of its pair, and
		// the pair goes with its transfer_id. Transactions holds only plain
		// posts for results that recorded no transfer_id.
		for _, id := range result.TransferIDs {
			sched.posts = append(sched.posts, postedOccurrence{transferID: id})
		}
		if len(result.TransferIDs) == 0 {
			for _, txn := range result.Transactions {
				sched.posts = append(sched.posts, postedOccurrence{txnID: txn.ID})
			}
		}
		// A skipped schedule posted nothing and was not advanced (a paid-off
		// loan's completion mark is not part of the undo step).
		if len(sched.posts) > 0 {
			c.batch.schedules = append(c.batch.schedules, sched)
		}
	}
	return c
}

// Execute writes back the rows and schedules that the last Undo removed.
// Before an Undo, the auto-post's rows still exist, so it refuses.
func (c *AutoPostCommand) Execute(ctx context.Context) error {
	return c.batch.redo(ctx)
}

// Undo reverses the auto-post session by deleting all created transactions
// and restoring each scheduled transaction to its pre-post state. It keeps a
// copy of each deleted row and of each schedule as the auto-post left it, for
// Execute.
func (c *AutoPostCommand) Undo(ctx context.Context) error {
	return c.batch.undo(ctx)
}

// Description returns a human-readable description of the auto-post session.
func (c *AutoPostCommand) Description() string {
	return fmt.Sprintf("Auto-post %d scheduled transaction(s)", c.count)
}
