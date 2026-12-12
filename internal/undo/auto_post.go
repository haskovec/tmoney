package undo

import (
	"errors"
	"fmt"
	"slices"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/types"
)

// AutoPostCommand represents an auto-post session that created transactions
// on file open. Each auto-post session is a single undo step that groups
// all auto-posted transactions together.
//
// The command is pushed onto the undo stack after the auto-post has run (via
// Manager.Push), since auto-posting runs asynchronously on startup. So Undo runs
// first, and Execute runs only as a redo: it writes back what the last Undo
// removed.
//
// A redo writes back stored copies; it does not post the schedules again. The
// posting engine prices a variable amount from recent rows and a loan payment
// from the loan's live balance, so a second post can write other amounts than
// the first (specs/loan-wizard.md, "Undo/redo determinism"). Undo therefore
// keeps a copy of each row it deletes and of each schedule it rewinds, and Redo
// writes those copies back. Every row comes back under its own row ID — a
// regular row, a transfer leg, the counterpart of a transfer line — and a
// transfer under its own transfer_id, so a command above this one on the stack
// that names one of them still finds it.
//
// Execute used to be a no-op. A redo then wrote nothing but put the command back
// on the undo stack, and the next undo failed on rows that were already gone,
// with the command stuck on top of the stack.
//
// Undo and Redo each run in one database transaction: a step that fails part
// way writes nothing, and the command stays where it was on the stack, so the
// user can try again.
type AutoPostCommand struct {
	db     *db.DB
	txnSvc *transaction.Service
	// transferSvc undoes transfer occurrences. A transfer post is a PAIR, and
	// transaction.Service.Delete refuses a transfer leg outright — deleting one
	// leg would orphan the counterpart, which for an investment-involving
	// occurrence lives in the other ledger entirely.
	transferSvc  *transfer.Service
	scheduledSvc *scheduled.Service
	schedules    []autoPostedSchedule
	count        int
	// undone is true from an Undo to the next Redo. It keeps Execute from
	// writing the rows a second time while they still exist.
	undone bool
}

// autoPostedSchedule is one schedule that the auto-post posted, with its
// occurrences in the order they were posted.
type autoPostedSchedule struct {
	before *scheduled.Transaction // the schedule before the auto-post
	after  *scheduled.Transaction // the schedule that Undo rewound; set by Undo
	posts  []autoPostedOccurrence
}

// autoPostedOccurrence is one posted occurrence. Exactly one of transferID and
// txnID is set; the other fields are the copy that Undo keeps for Redo.
type autoPostedOccurrence struct {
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
		db:           database,
		txnSvc:       txnSvc,
		transferSvc:  transferSvc,
		scheduledSvc: scheduledSvc,
		count:        summary.PostedCount,
	}
	for _, result := range summary.Results {
		sched := autoPostedSchedule{before: result.BeforeSchedule}
		// The regular rows of a transfer occurrence are legs of its pair, and
		// the pair goes with its transfer_id. Transactions holds only plain
		// posts for results that recorded no transfer_id.
		for _, id := range result.TransferIDs {
			sched.posts = append(sched.posts, autoPostedOccurrence{transferID: id})
		}
		if len(result.TransferIDs) == 0 {
			for _, txn := range result.Transactions {
				sched.posts = append(sched.posts, autoPostedOccurrence{txnID: txn.ID})
			}
		}
		// A skipped schedule posted nothing and was not advanced (a paid-off
		// loan's completion mark is not part of the undo step).
		if len(sched.posts) > 0 {
			c.schedules = append(c.schedules, sched)
		}
	}
	return c
}

// Execute writes back the rows and schedules that the last Undo removed.
// Before an Undo, the auto-post's rows still exist, so it refuses.
func (c *AutoPostCommand) Execute() error {
	if !c.undone {
		return errors.New("cannot redo an auto-post that is not undone")
	}
	if err := c.inTx(func(b autoPostServices) error {
		for _, sched := range c.schedules {
			for _, post := range sched.posts {
				if err := b.recreateOccurrence(post); err != nil {
					return err
				}
			}
			if sched.after != nil {
				if err := b.schedules.Update(sched.after); err != nil {
					return fmt.Errorf("failed to advance schedule again: %w", err)
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	c.undone = false
	return nil
}

// Undo reverses the auto-post session by deleting all created transactions
// and restoring each scheduled transaction to its pre-post state. It keeps a
// copy of each deleted row and of each schedule as the auto-post left it, for
// Execute.
func (c *AutoPostCommand) Undo() error {
	if c.undone {
		return errors.New("cannot undo an auto-post that is already undone")
	}
	// The copies go into a new slice and replace c.schedules only after the
	// commit, so an undo that rolls back leaves the command as it was.
	undone := make([]autoPostedSchedule, len(c.schedules))
	if err := c.inTx(func(b autoPostServices) error {
		// Remove what was posted, in reverse order.
		for i, sched := range slices.Backward(c.schedules) {
			kept, err := b.undoSchedule(sched)
			if err != nil {
				return err
			}
			undone[i] = kept
		}
		return nil
	}); err != nil {
		return err
	}
	c.schedules, c.undone = undone, true
	return nil
}

// Description returns a human-readable description of the auto-post session.
func (c *AutoPostCommand) Description() string {
	return fmt.Sprintf("Auto-post %d scheduled transaction(s)", c.count)
}

// autoPostServices is the command's services, bound to one database
// transaction.
type autoPostServices struct {
	txns      *transaction.Service
	transfers *transfer.Service // nil when the command has no transfer service
	schedules *scheduled.Service
}

// inTx runs fn with the command's services bound to one new transaction.
func (c *AutoPostCommand) inTx(fn func(b autoPostServices) error) error {
	if c.db == nil || c.txnSvc == nil || c.scheduledSvc == nil {
		return errors.New("auto-post undo needs the database and the transaction and scheduled services")
	}
	return c.db.WithTx(func(tx db.Queryer) error {
		b := autoPostServices{
			txns:      c.txnSvc.InTx(tx),
			schedules: c.scheduledSvc.InTx(tx),
		}
		if c.transferSvc != nil {
			b.transfers = c.transferSvc.InTx(tx)
		}
		return fn(b)
	})
}

// undoSchedule deletes the occurrences of one schedule, last first, and
// rewinds the schedule. It returns sched with the copies that Redo needs.
func (b autoPostServices) undoSchedule(sched autoPostedSchedule) (autoPostedSchedule, error) {
	if sched.before != nil {
		after, err := b.schedules.GetByID(sched.before.ID)
		if err != nil {
			return sched, fmt.Errorf("failed to read auto-posted schedule: %w", err)
		}
		sched.after = after
	}

	posts := make([]autoPostedOccurrence, len(sched.posts))
	for i, post := range slices.Backward(sched.posts) {
		kept, err := b.deleteOccurrence(post)
		if err != nil {
			return sched, err
		}
		posts[i] = kept
	}
	sched.posts = posts

	if sched.before != nil {
		if err := b.schedules.Update(sched.before); err != nil {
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
func (b autoPostServices) deleteOccurrence(post autoPostedOccurrence) (autoPostedOccurrence, error) {
	if !post.transferID.IsNil() {
		if b.transfers == nil {
			return post, errors.New("cannot undo an auto-posted transfer: no transfer service")
		}
		res, err := b.transfers.Delete(post.transferID)
		if err != nil {
			return post, fmt.Errorf("failed to delete auto-posted transfer: %w", err)
		}
		post.transfer = res.Before
		return post, nil
	}

	txn, err := b.txns.GetByID(post.txnID)
	if err != nil {
		return post, fmt.Errorf("failed to read auto-posted transaction: %w", err)
	}
	splits, err := b.txns.GetSplits(post.txnID)
	if err != nil {
		return post, fmt.Errorf("failed to read auto-posted splits: %w", err)
	}
	counterparts, err := b.txns.TransferLineCounterparts(splits)
	if err != nil {
		return post, fmt.Errorf("failed to read auto-posted counterparts: %w", err)
	}
	if err := b.txns.Delete(post.txnID); err != nil {
		return post, fmt.Errorf("failed to delete auto-posted transaction: %w", err)
	}
	post.txn, post.splits, post.counterparts = txn, splits, counterparts
	return post, nil
}

// recreateOccurrence writes back one occurrence from the copy that
// deleteOccurrence kept.
func (b autoPostServices) recreateOccurrence(post autoPostedOccurrence) error {
	if !post.transferID.IsNil() {
		if b.transfers == nil {
			return errors.New("cannot redo an auto-posted transfer: no transfer service")
		}
		if _, err := b.transfers.Recreate(post.transfer); err != nil {
			return fmt.Errorf("failed to re-create auto-posted transfer: %w", err)
		}
		return nil
	}

	// RecreateWithSplits also for a row with no splits: Create gives an
	// uncategorized row its payee's default category, which the auto-post did
	// not, so the row would come back changed.
	if err := b.txns.RecreateWithSplits(post.txn, post.splits, post.counterparts); err != nil {
		return fmt.Errorf("failed to re-create auto-posted transaction: %w", err)
	}
	return nil
}
