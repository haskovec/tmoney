package undo

import (
	"context"
	"errors"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/types"
)

// =============================================================================
// CreateScheduledTransactionCommand
// =============================================================================

// CreateScheduledTransactionCommand creates a scheduled transaction and can
// undo it by deleting.
type CreateScheduledTransactionCommand struct {
	svc *scheduled.Service
	st  *scheduled.Transaction
}

// NewCreateScheduledTransactionCommand creates a command that will create a
// scheduled transaction. The entity is created on Execute and deleted on Undo.
func NewCreateScheduledTransactionCommand(svc *scheduled.Service, st *scheduled.Transaction) *CreateScheduledTransactionCommand {
	return &CreateScheduledTransactionCommand{
		svc: svc,
		st:  st,
	}
}

func (c *CreateScheduledTransactionCommand) Execute(ctx context.Context) error {
	return c.svc.Create(ctx, c.st)
}

// ExecuteIn is Execute in tx.
func (c *CreateScheduledTransactionCommand) ExecuteIn(ctx context.Context, tx db.Queryer) error {
	return c.svc.InTx(tx).Create(ctx, c.st)
}

func (c *CreateScheduledTransactionCommand) Undo(ctx context.Context) error {
	return c.svc.Delete(ctx, c.st.ID)
}

// UndoIn is Undo in tx.
func (c *CreateScheduledTransactionCommand) UndoIn(ctx context.Context, tx db.Queryer) error {
	return c.svc.InTx(tx).Delete(ctx, c.st.ID)
}

func (c *CreateScheduledTransactionCommand) Description() string {
	return "Create scheduled transaction"
}

// =============================================================================
// EditScheduledTransactionCommand
// =============================================================================

// EditScheduledTransactionCommand edits a scheduled transaction and can undo
// it by restoring the previous state.
type EditScheduledTransactionCommand struct {
	svc    *scheduled.Service
	before *scheduled.Transaction // state before editing (captured on Execute)
	after  *scheduled.Transaction // desired new state
}

// NewEditScheduledTransactionCommand creates a command that will update a
// scheduled transaction. The before state is captured at execute time by
// reading from the database.
func NewEditScheduledTransactionCommand(svc *scheduled.Service, after *scheduled.Transaction) *EditScheduledTransactionCommand {
	return &EditScheduledTransactionCommand{
		svc:   svc,
		after: after,
	}
}

func (c *EditScheduledTransactionCommand) Execute(ctx context.Context) error {
	return c.svc.RunInTx(ctx, func(svc *scheduled.Service) error { return c.edit(ctx, svc) })
}

// ExecuteIn is Execute in tx.
func (c *EditScheduledTransactionCommand) ExecuteIn(ctx context.Context, tx db.Queryer) error {
	return c.edit(ctx, c.svc.InTx(tx))
}

// edit reads the state that Undo writes back and writes the edit, through svc,
// which is bound to one transaction: no other write can come between the two.
func (c *EditScheduledTransactionCommand) edit(ctx context.Context, svc *scheduled.Service) error {
	before, err := svc.GetByID(ctx, c.after.ID)
	if err != nil {
		return err
	}
	c.before = before

	return svc.Update(ctx, c.after)
}

func (c *EditScheduledTransactionCommand) Undo(ctx context.Context) error {
	return c.svc.Revert(ctx, c.before)
}

// UndoIn is Undo in tx.
func (c *EditScheduledTransactionCommand) UndoIn(ctx context.Context, tx db.Queryer) error {
	return c.svc.InTx(tx).Revert(ctx, c.before)
}

func (c *EditScheduledTransactionCommand) Description() string {
	return "Edit scheduled transaction"
}

// =============================================================================
// DeleteScheduledTransactionCommand
// =============================================================================

// DeleteScheduledTransactionCommand deletes a scheduled transaction and can
// undo it by recreating.
type DeleteScheduledTransactionCommand struct {
	svc    *scheduled.Service
	id     types.ID
	before *scheduled.Transaction // full entity captured on Execute for undo
}

// NewDeleteScheduledTransactionCommand creates a command that will delete a
// scheduled transaction. The full entity is captured at execute time so it
// can be recreated on undo.
func NewDeleteScheduledTransactionCommand(svc *scheduled.Service, id types.ID) *DeleteScheduledTransactionCommand {
	return &DeleteScheduledTransactionCommand{
		svc: svc,
		id:  id,
	}
}

func (c *DeleteScheduledTransactionCommand) Execute(ctx context.Context) error {
	return c.svc.RunInTx(ctx, func(svc *scheduled.Service) error {
		// Capture full entity before deleting
		st, err := svc.GetByID(ctx, c.id)
		if err != nil {
			return err
		}
		c.before = st

		return svc.Delete(ctx, c.id)
	})
}

func (c *DeleteScheduledTransactionCommand) Undo(ctx context.Context) error {
	return c.svc.Recreate(ctx, c.before)
}

func (c *DeleteScheduledTransactionCommand) Description() string {
	return "Delete scheduled transaction"
}

// =============================================================================
// PostScheduledTransferCommand
// =============================================================================

// PostScheduledTransferCommand posts one occurrence of a single-line transfer
// schedule from the post-time preview, using the edited date / amount and
// applying the edited memo + status to both legs. The post of the pair, the
// advance of the schedule and the amend of the legs commit together, in one
// transaction. Undo deletes the created pair and restores the schedule to its
// previous state, and Redo writes back the pair and the advanced schedule as
// Undo found them (see postBatch), so each leg keeps its row ID and the pair
// its transfer_id. Redo used to post again, which made a new pair: a command
// above this one on the stack that named a leg (a status change) then failed.
//
// The transfer service of the batch owns the posted transfer. Both the amend
// and the undo delete address it by transfer_id, so this works whichever
// ledgers the occurrence's legs landed in — including an inv↔inv occurrence,
// which has no regular-table row to address at all.
type PostScheduledTransferCommand struct {
	id       types.ID
	date     types.Date
	amount   types.Money
	memo     string
	cleared  bool
	category types.NullableID
	// posted is the occurrence that the first Execute posted, as a batch of
	// one schedule, and is empty before it. Execute, Undo and Redo each run
	// in one transaction of it.
	posted postBatch
	// createdTxn is the posted regular-ledger leg, exposed for the register's
	// cursor restore. It is nil for an inv↔inv occurrence, which has no
	// regular-table row.
	createdTxn *transaction.Transaction
}

// NewPostScheduledTransferCommand creates a command that posts a transfer
// schedule occurrence on the given date for the given (positive) amount.
// category is the one-off category applied to both posted legs (an invalid
// categoryID leaves the posted transfer uncategorized). database runs each
// Execute, Undo and Redo in one transaction; txnSvc removes the posted row in the
// undo of an occurrence that is not a transfer, and can be nil when every
// occurrence is a transfer.
func NewPostScheduledTransferCommand(
	database *db.DB,
	svc *scheduled.Service,
	txnSvc *transaction.Service,
	transferSvc *transfer.Service,
	id types.ID,
	date types.Date,
	amount types.Money,
	memo string,
	cleared bool,
	category types.NullableID,
) *PostScheduledTransferCommand {
	return &PostScheduledTransferCommand{
		id:       id,
		date:     date,
		amount:   amount,
		memo:     memo,
		cleared:  cleared,
		category: category,
		posted: postBatch{
			db:           database,
			txnSvc:       txnSvc,
			transferSvc:  transferSvc,
			scheduledSvc: svc,
		},
	}
}

func (c *PostScheduledTransferCommand) Execute(ctx context.Context) error {
	if len(c.posted.schedules) > 0 {
		return c.posted.redo(ctx)
	}

	// The read of the schedule, the post and the amend of the posted pair run
	// in one transaction. The amend was a second write after the post had
	// committed: when it failed (a one-off category that the transfer owner
	// refuses), the pair stayed with the template's values, the schedule stayed
	// advanced, and the command was not on the stack, so nothing could undo
	// them. A transfer schedule is never loan-shaped, so the post never takes
	// the paid-off path, whose completion mark a rollback would drop.
	var (
		posted postedSchedule
		txn    *transaction.Transaction
	)
	if err := c.posted.inTx(ctx, func(b postServices) error {
		before, err := b.schedules.GetByID(ctx, c.id)
		if err != nil {
			return err
		}
		amount := c.amount
		leg, transferID, err := b.schedules.PostWithDateReturningTransfer(ctx, c.id, c.date, &amount)
		if err != nil {
			return err
		}
		// leg is the regular-ledger leg, and is nil for an inv↔inv occurrence
		// whose two legs both live in investment_transactions.
		txn = leg

		// Take the transfer id from the POSTING PATH, never off a leg. Reading
		// it off txn.TransferID is what used to break Undo for an inv↔inv
		// occurrence: there is no regular-ledger leg to read, so the transfer
		// id stayed zero, Undo's guard skipped the delete, and the schedule was
		// rewound anyway — leaving both posted legs in the ledger and
		// re-posting them next time. The undo reported success throughout.
		if transferID.IsNil() {
			// Not a transfer occurrence: nothing to amend, and Undo deletes
			// the posted row.
			var posts []postedOccurrence
			if leg != nil {
				posts = []postedOccurrence{{txnID: leg.ID}}
			}
			posted = postedSchedule{before: before, posts: posts}
			return nil
		}
		if b.transfers == nil {
			return errors.New("cannot post a scheduled transfer: no transfer service")
		}

		// Apply the preview's edited memo + status to both legs. The post
		// writes the template memo and the uncleared status; this overwrites
		// them with the user's one-off edits.
		status := transaction.StatusUncleared
		if c.cleared {
			status = transaction.StatusCleared
		}
		edit := transfer.Edit{
			Date:       c.date,
			Amount:     c.amount,
			Memo:       c.memo,
			FromStatus: status,
			ToStatus:   status,
		}
		// Only carry the one-off category when the pair can hold one.
		// transfer.Kind.StoresCategory() is false for exactly KindInvToInv, and
		// an inv↔inv pair is exactly the case with no regular-ledger leg — so a
		// nil leg is a precise proxy, and passing a category anyway would have
		// the transfer owner refuse the amend.
		if leg != nil {
			edit.CategoryID = c.category
		}
		if _, err := b.transfers.Update(ctx, transferID, edit); err != nil {
			return err
		}
		posted = postedSchedule{before: before, posts: []postedOccurrence{{transferID: transferID}}}
		return nil
	}); err != nil {
		return err
	}
	c.createdTxn = txn
	c.posted.schedules = []postedSchedule{posted}
	return nil
}

// Undo deletes the posted pair by transfer_id, which removes BOTH legs
// wherever they live, and rewinds the schedule, in one transaction. Deleting
// the regular leg through transaction.Service is refused outright, and would
// leave the counterpart behind even when it worked.
func (c *PostScheduledTransferCommand) Undo(ctx context.Context) error {
	if len(c.posted.schedules) == 0 {
		return errors.New("PostScheduledTransferCommand: cannot undo before Execute")
	}
	return c.posted.undo(ctx)
}

func (c *PostScheduledTransferCommand) Description() string {
	return "Post scheduled transfer"
}

// CreatedTransaction returns the posted regular-ledger leg, or nil — either
// before Execute, or for an inv↔inv occurrence that has no regular-table row.
func (c *PostScheduledTransferCommand) CreatedTransaction() *transaction.Transaction {
	return c.createdTxn
}

// =============================================================================
// PostScheduledTransactionWithEditsCommand
// =============================================================================

// PostScheduledTransactionWithEditsCommand posts a scheduled transaction
// with per-instance overrides from the post-time preview dialog (creates a
// real transaction carrying the user's edits and advances the schedule).
// Undo deletes the created transaction (plus any paired counterparts for
// multi-line transfer-line splits) and restores the schedule to its
// previous state, and Redo writes back the rows and the advanced schedule as
// Undo found them (see postBatch), each row under its own row ID. Redo used to
// post again, which gave each transfer line a new counterpart: a command
// above this one on the stack that named the counterpart (an edit) then
// failed.
//
// The caller is responsible for assembling txn (and splits, for multi-
// line) with the desired edits already applied — see
// scheduled.Service.PostWithEdits.
type PostScheduledTransactionWithEditsCommand struct {
	id         types.ID
	txn        *transaction.Transaction // parent to create (with user edits)
	splits     []*transaction.Split     // nil for single-line; non-nil for multi-line
	createdTxn *transaction.Transaction // transaction created on Execute
	// posted is the occurrence that the first Execute posted, as a batch of
	// one schedule, and is empty before it. Execute, Undo and Redo each run
	// in one transaction of it.
	posted postBatch
}

// NewPostScheduledTransactionWithEditsCommand creates a command that posts
// a scheduled transaction with per-instance overrides. txn and splits must
// already carry any edits the user made in the preview dialog. database runs
// each Execute, Undo and Redo in one transaction.
func NewPostScheduledTransactionWithEditsCommand(
	database *db.DB,
	svc *scheduled.Service,
	txnSvc *transaction.Service,
	id types.ID,
	txn *transaction.Transaction,
	splits []*transaction.Split,
) *PostScheduledTransactionWithEditsCommand {
	return &PostScheduledTransactionWithEditsCommand{
		id:     id,
		txn:    txn,
		splits: splits,
		posted: postBatch{
			db:           database,
			txnSvc:       txnSvc,
			scheduledSvc: svc,
		},
	}
}

func (c *PostScheduledTransactionWithEditsCommand) Execute(ctx context.Context) error {
	if len(c.posted.schedules) > 0 {
		return c.posted.redo(ctx)
	}

	// The read of the schedule that Undo writes back and the post run in one
	// transaction, so no other write can change the schedule between them.
	var (
		before *scheduled.Transaction
		txn    *transaction.Transaction
	)
	if err := c.posted.inTx(ctx, func(b postServices) error {
		var err error
		before, txn, err = c.post(ctx, b)
		return err
	}); err != nil {
		return err
	}
	c.keep(before, txn)
	return nil
}

// ExecuteIn posts in tx. It is the first Execute only: a Redo writes back the
// rows and the schedule that the Undo found, through Execute.
func (c *PostScheduledTransactionWithEditsCommand) ExecuteIn(ctx context.Context, tx db.Queryer) error {
	if len(c.posted.schedules) > 0 {
		return errors.New("PostScheduledTransactionWithEditsCommand: ExecuteIn after a post")
	}
	b, err := c.posted.bind(tx)
	if err != nil {
		return err
	}
	before, txn, err := c.post(ctx, b)
	if err != nil {
		return err
	}
	c.keep(before, txn)
	return nil
}

// post reads the schedule that Undo writes back and posts the occurrence,
// through b.
func (c *PostScheduledTransactionWithEditsCommand) post(ctx context.Context, b postServices) (*scheduled.Transaction, *transaction.Transaction, error) {
	before, err := b.schedules.GetByID(ctx, c.id)
	if err != nil {
		return nil, nil, err
	}
	txn, err := b.schedules.PostWithEdits(ctx, c.id, c.txn, c.splits)
	if err != nil {
		return nil, nil, err
	}
	return before, txn, nil
}

// keep records the post for Undo and Redo.
func (c *PostScheduledTransactionWithEditsCommand) keep(before *scheduled.Transaction, txn *transaction.Transaction) {
	c.createdTxn = txn
	c.posted.schedules = []postedSchedule{{before: before, posts: []postedOccurrence{{txnID: txn.ID}}}}
}

// Undo deletes the posted row (Delete removes its splits and the counterpart
// of each transfer line too) and rewinds the schedule, in one transaction.
func (c *PostScheduledTransactionWithEditsCommand) Undo(ctx context.Context) error {
	if len(c.posted.schedules) == 0 {
		return errors.New("PostScheduledTransactionWithEditsCommand: cannot undo before Execute")
	}
	return c.posted.undo(ctx)
}

func (c *PostScheduledTransactionWithEditsCommand) Description() string {
	return "Post scheduled transaction"
}

// CreatedTransaction returns the transaction created by Execute. Returns
// nil if Execute has not been called or failed.
func (c *PostScheduledTransactionWithEditsCommand) CreatedTransaction() *transaction.Transaction {
	return c.createdTxn
}

// =============================================================================
// SkipScheduledTransactionCommand
// =============================================================================

// SkipScheduledTransactionCommand skips a scheduled transaction occurrence
// (advances the schedule without creating a transaction). Undo restores the
// schedule to its previous state.
type SkipScheduledTransactionCommand struct {
	svc      *scheduled.Service
	id       types.ID
	beforeST *scheduled.Transaction // schedule state before skipping
}

// NewSkipScheduledTransactionCommand creates a command that will skip a
// scheduled transaction occurrence.
func NewSkipScheduledTransactionCommand(svc *scheduled.Service, id types.ID) *SkipScheduledTransactionCommand {
	return &SkipScheduledTransactionCommand{
		svc: svc,
		id:  id,
	}
}

func (c *SkipScheduledTransactionCommand) Execute(ctx context.Context) error {
	return c.svc.RunInTx(ctx, func(svc *scheduled.Service) error {
		// Capture schedule state before skipping
		before, err := svc.GetByID(ctx, c.id)
		if err != nil {
			return err
		}
		c.beforeST = before

		return svc.Skip(ctx, c.id)
	})
}

func (c *SkipScheduledTransactionCommand) Undo(ctx context.Context) error {
	// Restore the scheduled transaction to its previous state
	return c.svc.Revert(ctx, c.beforeST)
}

func (c *SkipScheduledTransactionCommand) Description() string {
	return "Skip scheduled transaction"
}
