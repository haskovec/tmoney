package undo

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/types"
)

// postBatch is the undo and the redo of posted schedule occurrences. Three
// commands share it: AutoPostCommand (the auto-post on file open) and the two
// posts from the preview dialog, PostScheduledTransactionWithEditsCommand and
// PostScheduledTransferCommand.
//
// A redo writes back stored copies; it does not post the schedules again. The
// posting engine prices a variable amount from recent rows and a loan payment
// from the loan's live balance, so a second post can write other amounts than
// the first (specs/loan-wizard.md, "Undo/redo determinism"). A second post
// also gives every row a new row ID, and a transfer a new transfer_id. Undo
// therefore keeps a copy of each row it deletes and of each schedule it
// rewinds, and Redo writes those copies back. Every row comes back under its
// own row ID — a regular row, a transfer leg, the counterpart of a transfer
// line — and a transfer under its own transfer_id, so a command above this one
// on the stack that names one of them still finds it.
//
// Undo and Redo each run in one database transaction: a step that fails part
// way writes nothing, and the command stays where it was on the stack, so the
// user can try again.
type postBatch struct {
	db *db.DB
	// txnSvc undoes the occurrences that are not transfers. A batch of
	// transfers only can leave it nil.
	txnSvc *transaction.Service
	// transferSvc undoes transfer occurrences. A transfer post is a PAIR, and
	// transaction.Service.Delete refuses a transfer leg outright — deleting one
	// leg would orphan the counterpart, which for an investment-involving
	// occurrence lives in the other ledger entirely. A batch with no transfer
	// can leave it nil.
	transferSvc  *transfer.Service
	scheduledSvc *scheduled.Service
	schedules    []postedSchedule
	// undone is true from an Undo to the next Redo. It keeps a redo from
	// writing the rows a second time while they still exist.
	undone bool
}

// postedSchedule is one schedule that was posted, with its occurrences in the
// order they were posted.
type postedSchedule struct {
	before *scheduled.Transaction // the schedule before the post
	after  *scheduled.Transaction // the schedule that Undo rewound; set by Undo
	posts  []postedOccurrence
}

// postedOccurrence is one posted occurrence. Exactly one of transferID and
// txnID is set; the other fields are the copy that Undo keeps for Redo.
type postedOccurrence struct {
	// transferID is a transfer pair, whose legs can be in either ledger.
	transferID types.ID
	// txnID is a regular row, with its splits and the counterparts of its
	// transfer lines.
	txnID types.ID

	transfer *transfer.Transfer
	txn      *transaction.Transaction
	splits   []*transaction.Split
	// counterparts is each transfer line's counterpart as Undo found it, by
	// the line's transfer_id.
	counterparts map[types.ID]transaction.LineCounterpart
}

// redo writes back the rows and schedules that the last undo removed. Before
// an undo, the rows still exist, so it refuses.
func (p *postBatch) redo(ctx context.Context) error {
	if !p.undone {
		return errors.New("cannot redo a post that is not undone")
	}
	if err := p.inTx(ctx, func(b postServices) error {
		for _, sched := range p.schedules {
			for _, post := range sched.posts {
				if err := b.recreateOccurrence(ctx, post); err != nil {
					return err
				}
			}
			if sched.after != nil {
				if err := b.schedules.Revert(ctx, sched.after); err != nil {
					return fmt.Errorf("failed to advance schedule again: %w", err)
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	p.undone = false
	return nil
}

// undo deletes every posted row and restores each schedule to its state
// before the post. It keeps a copy of each deleted row and of each schedule as
// the post left it, for redo.
func (p *postBatch) undo(ctx context.Context) error {
	if p.undone {
		return errors.New("cannot undo a post that is already undone")
	}
	// The copies go into a new slice and replace p.schedules only after the
	// commit, so an undo that rolls back leaves the batch as it was.
	undone := make([]postedSchedule, len(p.schedules))
	if err := p.inTx(ctx, func(b postServices) error {
		// Remove what was posted, in reverse order.
		for i, sched := range slices.Backward(p.schedules) {
			kept, err := b.undoSchedule(ctx, sched)
			if err != nil {
				return err
			}
			undone[i] = kept
		}
		return nil
	}); err != nil {
		return err
	}
	p.schedules, p.undone = undone, true
	return nil
}

// postServices is the batch's services, bound to one database transaction.
// The ledger services are optional: each occurrence checks for the one it
// needs, and a missing one fails the step before it writes, so the whole step
// rolls back.
type postServices struct {
	txns      *transaction.Service // nil when the batch has no transaction service
	transfers *transfer.Service    // nil when the batch has no transfer service
	schedules *scheduled.Service
}

// inTx runs fn with the batch's services bound to one new transaction.
func (p *postBatch) inTx(ctx context.Context, fn func(b postServices) error) error {
	if p.db == nil || p.scheduledSvc == nil {
		return errors.New("the undo of a post needs the database and the scheduled service")
	}
	return p.db.WithTx(ctx, func(tx db.Queryer) error {
		b, err := p.bind(tx)
		if err != nil {
			return err
		}
		return fn(b)
	})
}

// bind returns the batch's services bound to tx, a transaction of the caller.
func (p *postBatch) bind(tx db.Queryer) (postServices, error) {
	if p.scheduledSvc == nil {
		return postServices{}, errors.New("a post needs the scheduled service")
	}
	b := postServices{schedules: p.scheduledSvc.InTx(tx)}
	if p.txnSvc != nil {
		b.txns = p.txnSvc.InTx(tx)
	}
	if p.transferSvc != nil {
		b.transfers = p.transferSvc.InTx(tx)
	}
	return b, nil
}

// undoSchedule deletes the occurrences of one schedule, last first, and
// rewinds the schedule. It returns sched with the copies that redo needs.
func (b postServices) undoSchedule(ctx context.Context, sched postedSchedule) (postedSchedule, error) {
	if sched.before != nil {
		after, err := b.schedules.GetByID(ctx, sched.before.ID)
		if err != nil {
			return sched, fmt.Errorf("failed to read posted schedule: %w", err)
		}
		sched.after = after
	}

	posts := make([]postedOccurrence, len(sched.posts))
	for i, post := range slices.Backward(sched.posts) {
		kept, err := b.deleteOccurrence(ctx, post)
		if err != nil {
			return sched, err
		}
		posts[i] = kept
	}
	sched.posts = posts

	if sched.before != nil {
		if err := b.schedules.Revert(ctx, sched.before); err != nil {
			return sched, fmt.Errorf("failed to restore schedule: %w", err)
		}
	}
	return sched, nil
}

// deleteOccurrence removes one posted occurrence and returns it with its copy.
//
// A transfer occurrence is deleted by transfer_id through the transfer owner,
// which removes BOTH legs wherever they live. A plain row goes through
// transaction.Service, whose Delete also removes its splits and the
// counterparts of its transfer lines. Doing transfers leg-at-a-time here is
// not a stylistic choice: transaction.Service.Delete refuses a transfer leg.
func (b postServices) deleteOccurrence(ctx context.Context, post postedOccurrence) (postedOccurrence, error) {
	if !post.transferID.IsNil() {
		if b.transfers == nil {
			return post, errors.New("cannot undo a posted transfer: no transfer service")
		}
		res, err := b.transfers.Delete(ctx, post.transferID)
		if err != nil {
			return post, fmt.Errorf("failed to delete posted transfer: %w", err)
		}
		post.transfer = res.Before
		return post, nil
	}

	if b.txns == nil {
		return post, errors.New("cannot undo a posted transaction: no transaction service")
	}
	txn, err := b.txns.GetByID(ctx, post.txnID)
	if err != nil {
		return post, fmt.Errorf("failed to read posted transaction: %w", err)
	}
	splits, err := b.txns.GetSplits(ctx, post.txnID)
	if err != nil {
		return post, fmt.Errorf("failed to read posted splits: %w", err)
	}
	counterparts, err := b.txns.TransferLineCounterparts(ctx, splits)
	if err != nil {
		return post, fmt.Errorf("failed to read posted counterparts: %w", err)
	}
	if err := b.txns.Delete(ctx, post.txnID); err != nil {
		return post, fmt.Errorf("failed to delete posted transaction: %w", err)
	}
	post.txn, post.splits, post.counterparts = txn, splits, counterparts
	return post, nil
}

// recreateOccurrence writes back one occurrence from the copy that
// deleteOccurrence kept.
func (b postServices) recreateOccurrence(ctx context.Context, post postedOccurrence) error {
	if !post.transferID.IsNil() {
		if b.transfers == nil {
			return errors.New("cannot redo a posted transfer: no transfer service")
		}
		if _, err := b.transfers.Recreate(ctx, post.transfer); err != nil {
			return fmt.Errorf("failed to re-create posted transfer: %w", err)
		}
		return nil
	}

	if b.txns == nil {
		return errors.New("cannot redo a posted transaction: no transaction service")
	}
	// RecreateWithSplits also for a row with no splits: Create gives an
	// uncategorized row its payee's default category, so a row that the post
	// left uncategorized (its payee had no default category then) would come
	// back changed. Create also checks the date against the opening date,
	// which an undo must not (see transaction.validateRestored).
	if err := b.txns.RecreateWithSplits(ctx, post.txn, post.splits, post.counterparts); err != nil {
		return fmt.Errorf("failed to re-create posted transaction: %w", err)
	}
	return nil
}
