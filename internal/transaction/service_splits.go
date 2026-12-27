package transaction

import (
	"context"
	"fmt"

	"github.com/haskovec/tmoney/internal/types"
)

// The split lifecycle: creating a transaction with splits, reading them, and
// replacing the whole split set of an existing one.
//
// A split set changes only as a whole, through ReplaceSplits (or
// UpdateWithSplits, which adds the parent's own fields): the TUI split dialog
// and the edit undo command each send the full set. There is no verb that adds,
// edits or removes one split line alone.
//
// Every method here that touches a transfer line delegates the counterpart work
// to service_transfer_line.go rather than writing the paired row itself.

// CreateWithSplits creates a transaction along with its splits. The signed
// sum of split amounts must equal the transaction amount. For each
// transfer-typed split-line (TransferAccountID set), the service mints a
// fresh TransferID, stores it on the split-item, and creates a paired
// single-line transaction in the target account with the inverted amount
// and matching transfer_id.
//
// A leg of a transfer gets no splits (IsTransferError): its other side moves
// its whole amount, and the parent of a split is never itself a transfer (see
// Delete). A transfer line follows the rules of a transfer: its target is
// open, its counterpart is not dated before the target's opening date, the
// target keeps the parent account's currency, and its category, if any, is
// not a system category (SystemCategoryTransferError).
func (s *Service) CreateWithSplits(ctx context.Context, transaction *Transaction, splits []*Split) error {
	return s.createWithSplits(ctx, transaction, splits, nil, false)
}

// RecreateWithSplits re-creates a deleted transaction and its splits, with the
// checks of CreateWithSplits. The counterpart of each transfer line comes back
// as counterparts gives it for the line's transfer_id (from
// TransferLineCounterparts before the delete; see LineCounterpart). A line with
// no entry gets a new row.
//
// Unlike Create, it does not give an uncategorized row its payee's default
// category: a redo must write the row as it was. For the same reason it does
// not check the currency of a transfer line's target (ensureLineCurrencies): a
// line saved between two currencies before that check existed comes back as
// it was, or the undo of its delete stays on top of the undo stack. Nor does
// it check the row's date, or a counterpart's, against its account's opening
// date (see validateRestored), or the category of a transfer line against the
// transfer-category rule. Nor does it refuse a category on the row, or lines
// that do not add up to the row's amount (see validateSplitLines): an edit
// leaves such a state as it is, so a row can still hold it, and its delete
// must come back (see checkSplitParentEdit).
func (s *Service) RecreateWithSplits(ctx context.Context, transaction *Transaction, splits []*Split, counterparts map[types.ID]LineCounterpart) error {
	return s.createWithSplits(ctx, transaction, splits, counterparts, true)
}

// createWithSplits is CreateWithSplits; counterparts gives the transfer-line
// counterparts to write back, by transfer_id, and nil mints them all. restore
// is RecreateWithSplits: it does not run ensureLineCurrencies,
// ensureTransferLineCategories or the category check of the row, and it
// checks the row with validateRestored and the lines with validateSplitLines.
//
// It reads what it checks (the accounts, the categories) in the database
// transaction that writes, so a check passes on the state that the write
// changes: an account closed between the check and the write is refused.
func (s *Service) createWithSplits(ctx context.Context, transaction *Transaction, splits []*Split, counterparts map[types.ID]LineCounterpart, restore bool) error {
	return s.RunInTx(ctx, func(b *Service) error {
		return b.createWithSplitsTx(ctx, transaction, splits, counterparts, restore)
	})
}

// createWithSplitsTx is createWithSplits on a bound service.
func (s *Service) createWithSplitsTx(ctx context.Context, transaction *Transaction, splits []*Split, counterparts map[types.ID]LineCounterpart, restore bool) error {
	if err := s.checkSplitCreate(ctx, transaction, splits, restore); err != nil {
		return err
	}

	// Mint transfer_ids for transfer-lines so the split row and its paired
	// counter-transaction share the link from the first write.
	for _, split := range splits {
		if split.TransferAccountID.Valid && !split.TransferID.Valid {
			split.TransferID = types.NullableID{ID: types.NewID(), Valid: true}
		}
	}

	// Persist the parent, its split rows, and every transfer-line counterpart
	// in the transaction of createWithSplits: a mid-flow failure rolls the
	// whole thing back, so a parent never lands without its splits (or with
	// only some counterparts).
	if err := s.txnRepo.Create(ctx, transaction); err != nil {
		return fmt.Errorf("failed to create transaction: %w", err)
	}

	for _, split := range splits {
		split.TransactionID = transaction.ID
		if err := s.splitRepo.Create(ctx, split); err != nil {
			return fmt.Errorf("failed to create split: %w", err)
		}

		if !split.TransferAccountID.Valid {
			continue
		}

		saved := counterparts[split.TransferID.ID]
		if err := s.createTransferLineCounterpart(ctx, transaction.AccountID, transaction.Date, split, saved); err != nil {
			return err
		}
	}

	return nil
}

// CheckCreateWithSplits returns the error that CreateWithSplits gives for
// transaction and splits as the file is now, or nil. It only reads, so a
// preview can ask it. CreateWithSplits makes the same checks in the
// transaction that writes.
func (s *Service) CheckCreateWithSplits(ctx context.Context, transaction *Transaction, splits []*Split) error {
	if err := s.checkSplitCreate(ctx, transaction, splits, false); err != nil {
		return err
	}
	for _, split := range splits {
		if !split.TransferAccountID.Valid {
			continue
		}
		if err := s.checkNewLineCounterpart(ctx, transaction.AccountID, transaction.Date, split); err != nil {
			return err
		}
	}
	return nil
}

// checkSplitCreate runs the checks of createWithSplits that come before its
// first write. createTransferLineCounterpart checks each counterpart.
func (s *Service) checkSplitCreate(ctx context.Context, transaction *Transaction, splits []*Split, restore bool) error {
	validate, checkSplits := s.validateTransaction, s.validateSplits
	if restore {
		validate, checkSplits = validateRestored, s.validateSplitLines
	}
	if err := validate(ctx, transaction); err != nil {
		return err
	}

	if err := checkSplits(transaction, splits); err != nil {
		return err
	}
	if err := s.ensureAccountOpen(ctx, transaction.AccountID); err != nil {
		return err
	}

	if !restore && transaction.HasCategory() && len(splits) > 0 {
		return &HasSplitsError{ID: transaction.ID.String()}
	}

	if transaction.IsTransfer() && len(splits) > 0 {
		return &IsTransferError{ID: transaction.ID.String()}
	}

	if !restore {
		if err := s.ensureLineCurrencies(ctx, transaction.AccountID, splits); err != nil {
			return err
		}
		if err := s.ensureTransferLineCategories(ctx, splits); err != nil {
			return err
		}
	}
	return nil
}

// GetSplits returns all splits for a transaction.
func (s *Service) GetSplits(ctx context.Context, transactionID types.ID) ([]*Split, error) {
	return s.splitRepo.ListByTransaction(ctx, transactionID)
}

// ReplaceSplits replaces all splits for a transaction with new ones.
// The new splits must sum to the transaction amount.
// Void and reconciled transactions cannot have splits replaced.
//
// Transfer-line splits carry a paired single-line counter-transaction in
// their target account (regular or investment table). ReplaceSplits keeps
// those counterparts consistent by diffing the new transfer lines against
// the current ones rather than blindly dropping and recreating every row:
//
//   - a retained transfer line (an old line on the same target, matched by
//     transfer_id, else by target account) keeps its counterpart; a change of
//     its amount or of its category mirrors that value onto it (see
//     mirrorToPairedCounterpart);
//   - a removed transfer line's counterpart is deleted;
//   - an added transfer line mints a transfer_id and creates a counterpart
//     (carrying the line's category onto a regular-side counterpart).
//
// Callers may omit transfer_id on retained lines (the TUI split dialog does),
// so matching falls back to the target account. A line that keeps an old
// transfer_id but points at another target is a move: the old counterpart is
// deleted and the line gets a new transfer_id and counterpart (see
// planSplitReplacement). A reconciled counterpart that
// would be deleted or amount-changed blocks the whole operation before any
// mutation. Without this, a rewrite of a split set containing a transfer line
// trips the transfer_id/transfer_account_id pairing CHECK mid-flight and
// orphans the counterpart.
//
// A row with a category gets no splits (HasSplitsError): the lines carry the
// categories, and a category on the row counts its amount twice in a report.
// A leg of a transfer, or the counterpart of a split's transfer line, gets no
// splits either (IsTransferError, SplitLineCounterpartError; see
// CreateWithSplits).
//
// A counterpart that the replacement deletes or changes is a row of its target
// account, so it must be open to that write: not reconciled, not in a closed
// account, and, for a change, not void (see guardCounterpartWrite). A line
// that the replacement adds, or a kept line whose category changes, follows
// the rules of a new transfer line (see CreateWithSplits).
func (s *Service) ReplaceSplits(ctx context.Context, transactionID types.ID, splits []*Split) error {
	return s.replaceSplits(ctx, transactionID, splits, nil, false)
}

// replaceSplits is ReplaceSplits. counterparts gives the counterparts of the
// lines that the replacement adds, by transfer_id, as an undo kept them (see
// LineCounterpart); nil mints them all. On a restore it also gives the
// category of the counterpart of each line that the replacement keeps.
//
// restore is an undo that writes back the split set as it was (a void's or an
// edit's). It does not run four checks, for the reason RecreateWithSplits
// gives: the category check of the row, the check that the lines add up to
// its amount, and ensureLineCurrencies and ensureTransferLineCategories on the
// lines.
//
// It reads the row and checks the replacement in the database transaction
// that writes it, so a check passes on the state that the write changes.
func (s *Service) replaceSplits(ctx context.Context, transactionID types.ID, splits []*Split, counterparts map[types.ID]LineCounterpart, restore bool) error {
	return s.RunInTx(ctx, func(b *Service) error {
		return b.replaceSplitsTx(ctx, transactionID, splits, counterparts, restore)
	})
}

// replaceSplitsTx is replaceSplits on a bound service.
func (s *Service) replaceSplitsTx(ctx context.Context, transactionID types.ID, splits []*Split, counterparts map[types.ID]LineCounterpart, restore bool) error {
	// Get the transaction
	txn, err := s.txnRepo.GetByID(ctx, transactionID)
	if err != nil {
		return err
	}

	// Prevent modifying void transactions
	if txn.IsVoid() {
		return &IsVoidError{ID: txn.ID.String()}
	}

	// Prevent modifying reconciled transactions
	if txn.IsReconciled() {
		return &IsReconciledError{ID: txn.ID.String()}
	}

	if err := s.ensureAccountOpen(ctx, txn.AccountID); err != nil {
		return err
	}

	if txn.IsTransfer() && len(splits) > 0 {
		return s.transferRowError(ctx, txn)
	}

	if !restore && txn.HasCategory() && len(splits) > 0 {
		return &HasSplitsError{ID: txn.ID.String()}
	}

	// Validate splits sum to transaction amount (not on restore: see
	// validateSplitLines)
	checkSplits := s.validateSplits
	if restore {
		checkSplits = s.validateSplitLines
	}
	if err := checkSplits(txn, splits); err != nil {
		return err
	}

	// Diff the new transfer lines against the current split set so retained
	// counterparts survive the rewrite. Assigns transfer_ids onto the new
	// splits in place (retained → existing id, added → fresh id).
	oldSplits, err := s.splitRepo.ListByTransaction(ctx, transactionID)
	if err != nil {
		return fmt.Errorf("failed to list existing splits: %w", err)
	}
	plan := planSplitReplacement(oldSplits, splits)

	// Pre-flight every fallible counterpart operation before mutating anything,
	// so a reconciled, unroutable or other-currency counterpart fails cleanly
	// with no partial write. A retained line is not checked for currency: it
	// is not a new transfer, and one saved between two currencies before that
	// check existed must not stop an edit of the parent's other lines.
	if err := s.preflightSplitReplacement(ctx, plan); err != nil {
		return err
	}
	if !restore {
		if err := s.ensureLineCurrencies(ctx, txn.AccountID, plan.addedSplits); err != nil {
			return err
		}
		if err := s.ensureTransferLineCategories(ctx, plan.addedSplits); err != nil {
			return err
		}
		for _, change := range plan.retainedChanged {
			if !change.categoryChanged || !change.newCategory.Valid {
				continue
			}
			if err := s.ensureTransferCategory(ctx, change.newCategory.ID); err != nil {
				return err
			}
		}
	}

	// Execute the whole plan — delete removed counterparts, re-sync retained
	// ones, rebuild the split rows, and mint counterparts for added lines — in
	// the transaction of replaceSplits. A failure at any step rolls the entire
	// rewrite back, so the original splits and counterparts survive intact.
	//
	// Reconcile counterparts of removed and retained-changed transfer lines.
	for _, line := range plan.removedLines {
		if err := s.deletePairedCounterTransaction(ctx, line.TransferID.ID, line.TransferAccountID.ID); err != nil {
			return err
		}
	}
	for _, change := range plan.retainedChanged {
		var saved LineCounterpart
		if restore {
			saved = counterparts[change.transferID]
		}
		if err := s.mirrorToPairedCounterpart(ctx, change, saved); err != nil {
			return err
		}
	}

	// Rebuild the split rows. Retained transfer lines already carry their
	// original transfer_id (linking them to the still-live counterpart), so a
	// plain drop-and-recreate is safe.
	if _, err := s.splitRepo.DeleteByTransaction(ctx, transactionID); err != nil {
		return fmt.Errorf("failed to delete existing splits: %w", err)
	}
	for _, split := range splits {
		split.TransactionID = transactionID
		if err := s.splitRepo.Create(ctx, split); err != nil {
			return fmt.Errorf("failed to create split: %w", err)
		}
	}

	// Mint counterparts for the added transfer lines, or write back the
	// ones that an undo kept.
	for _, split := range plan.addedSplits {
		saved := counterparts[split.TransferID.ID]
		if err := s.createTransferLineCounterpart(ctx, txn.AccountID, txn.Date, split, saved); err != nil {
			return err
		}
	}

	return nil
}

// UpdateWithSplits updates a transaction's parent fields and replaces its splits
// as one atomic unit. It is the composed method the edit-with-splits undo command
// uses so the parent update and the split rewrite commit together: a failure in
// the split rewrite rolls the parent update back.
//
// The parent follows the rules of Update, but its category and its amount are
// checked against the new splits: a row with splits has no category
// (HasSplitsError). A date edit moves the counterpart of each transfer line
// that the edit keeps to the new date, as Update does; a line that it adds
// gets a counterpart on the new date.
func (s *Service) UpdateWithSplits(ctx context.Context, transaction *Transaction, splits []*Split) error {
	return s.updateWithSplits(ctx, transaction, splits, nil, false)
}

// RevertWithSplits writes back a transaction and its splits as they were
// before the last change: the undo of an edit (UpdateWithSplits), and the redo
// after that undo. A line that it adds back gets its counterpart from
// counterparts, by transfer_id, as TransferLineCounterparts read it before the
// change (see LineCounterpart).
//
// It runs every check of UpdateWithSplits but five, for the reason
// RecreateWithSplits gives: the currency and the category checks of the lines
// that it adds back, the category check of the parent, the check that the
// lines add up to the parent's amount, and the check of a date that it writes
// back against its account's opening date (see validateRestored). A state
// saved before a check existed must come back, or the undo stays on top of
// the undo stack.
//
// A counterpart of a line that the change kept gets back its date from
// counterparts, not the parent's date: a date edit of the parent moved it,
// and it can have had a date of its own. It gets back its category from
// counterparts too, when the line's amount or category changed.
func (s *Service) RevertWithSplits(ctx context.Context, transaction *Transaction, splits []*Split, counterparts map[types.ID]LineCounterpart) error {
	return s.updateWithSplits(ctx, transaction, splits, counterparts, true)
}

// updateWithSplits is UpdateWithSplits, and with revert RevertWithSplits.
// counterparts goes to replaceSplits, and dates the kept lines' counterparts
// of a revert.
func (s *Service) updateWithSplits(ctx context.Context, transaction *Transaction, splits []*Split, counterparts map[types.ID]LineCounterpart, revert bool) error {
	return s.RunInTx(ctx, func(b *Service) error {
		write := rowEditWithSplits
		if revert {
			write = rowRestore
		}
		existing, _, err := b.updateRow(ctx, transaction, write)
		if err != nil {
			return err
		}
		// replaceSplits reads the row that updateRow wrote, so it checks the
		// new category against the new splits. It gives each line in splits
		// its transfer_id, so the counterparts below are those of the new set.
		if err := b.replaceSplits(ctx, transaction.ID, splits, counterparts, revert); err != nil {
			return err
		}
		if revert {
			return b.redateLineCounterparts(ctx, splits, keptDates(counterparts, transaction.Date), true)
		}
		if transaction.Date.Equal(existing.Date) {
			return nil
		}
		return b.redateLineCounterparts(ctx, splits, func(types.ID) (types.Date, bool) {
			return transaction.Date, true
		}, false)
	})
}
