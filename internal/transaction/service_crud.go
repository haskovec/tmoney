package transaction

import (
	"context"
	"fmt"

	"github.com/haskovec/tmoney/internal/types"
)

// Plain create, read, update and delete for a transaction row.
//
// CRUD is not a layer above splits here — it reaches into both. Update reads a
// row's splits to keep a split parent whole, and moves the counterparts of its
// transfer lines with its date; Delete cascades into the paired counterpart
// rows. That entanglement is measured and accepted, not accidental.

// Create validates and creates a new transaction.
// If the transaction has a payee with a default category and no category is set,
// the default category will be auto-populated.
//
// Like every write of the service, it reads what it checks in the database
// transaction that writes, so an account closed between the check and the
// write is refused.
func (s *Service) Create(ctx context.Context, transaction *Transaction) error {
	return s.RunInTx(ctx, func(b *Service) error {
		if err := b.CheckCreate(ctx, transaction); err != nil {
			return err
		}

		// Auto-populate category from payee's default if not set
		if !transaction.HasCategory() && transaction.HasPayee() {
			if err := b.applyPayeeDefaultCategory(ctx, transaction); err != nil {
				return err
			}
		}

		return b.txnRepo.Create(ctx, transaction)
	})
}

// CheckCreate returns the error that Create gives for transaction as the file
// is now, or nil. It only reads, so a preview can ask it. Create makes the
// same check in the transaction that writes.
func (s *Service) CheckCreate(ctx context.Context, transaction *Transaction) error {
	acct, err := s.validateInAccount(ctx, transaction)
	if err != nil {
		return err
	}
	return checkAccountOpen(acct)
}

// GetByID retrieves a transaction by its ID.
func (s *Service) GetByID(ctx context.Context, id types.ID) (*Transaction, error) {
	return s.txnRepo.GetByID(ctx, id)
}

// Update validates and updates an existing transaction. It reads the row,
// checks it and writes it in one database transaction, so the row that it
// writes is the row that it checked, and a refusal writes nothing.
//
// Void and reconciled transactions cannot be edited, and an edit writes only
// the cleared or uncleared status (EditStatusError). An edit keeps the row's
// transfer link (TransferLinkChangeError). A leg of a whole transfer is
// refused with IsTransferError: transfer.Service owns the pair.
//
// The counterpart of a split's transfer line keeps the amount and the account
// that the line gives it (CounterpartChangeError, which names the parent):
// edit the line in the parent's splits, where the user picks the line that
// takes up the difference. Its date, payee, memo, category and status are its
// own.
//
// A split parent keeps its splits whole. An edit cannot give it a category
// (HasSplitsError) or an amount that its splits do not add up to, and a
// parent with a transfer line cannot move to another account
// (SplitAccountChangeError). A date edit moves the counterpart of each
// transfer line to the new date, as a transfer edit moves both legs: a
// reconciled counterpart, one in a closed account, or one whose account opens
// after the new date refuses the edit (see redateLineCounterparts).
func (s *Service) Update(ctx context.Context, transaction *Transaction) error {
	return s.RunInTx(ctx, func(b *Service) error {
		existing, splits, err := b.updateRow(ctx, transaction, rowEdit)
		if err != nil {
			return err
		}
		if transaction.Date.Equal(existing.Date) {
			return nil
		}
		return b.redateLineCounterparts(ctx, splits, func(types.ID) (types.Date, bool) {
			return transaction.Date, true
		}, false)
	})
}

// Revert writes back a row as it was before an edit (Update): the undo of the
// edit. counterparts is the counterpart of each transfer line of the row as
// TransferLineCounterparts read it before the edit (see LineCounterpart).
//
// It runs the checks of Update but those of a split parent's category and
// amount: the edit did not change them, and a row saved before those checks
// existed must come back as it was, or the undo stays on top of the undo
// stack. The counterpart of each transfer line gets back its date from
// counterparts, not the row's date: a date edit of the row moved it, and it
// can have had a date of its own. For the same reason, no date that it writes
// back, the row's or a counterpart's, is checked against its account's
// opening date (see validateRestored).
func (s *Service) Revert(ctx context.Context, transaction *Transaction, counterparts map[types.ID]LineCounterpart) error {
	return s.RunInTx(ctx, func(b *Service) error {
		_, splits, err := b.updateRow(ctx, transaction, rowRestore)
		if err != nil {
			return err
		}
		return b.redateLineCounterparts(ctx, splits, keptDates(counterparts, transaction.Date), true)
	})
}

// rowWrite names the write whose checks updateRow runs.
type rowWrite int

const (
	// rowEdit is Update: every check.
	rowEdit rowWrite = iota
	// rowEditWithSplits is UpdateWithSplits. It does not check the category
	// and the amount of a split parent against its current splits:
	// updateWithSplits checks them against the new splits that it writes in
	// the same transaction.
	rowEditWithSplits
	// rowRestore is Revert and RevertWithSplits, which write back a row as it
	// was. It does not check the category and the amount of a split parent,
	// or the row's date against its account's opening date (validateRestored).
	rowRestore
)

// updateRow checks the row of Update and writes it, on a bound service. It
// returns the row as it was and its splits. write names the checks that it
// runs.
func (s *Service) updateRow(ctx context.Context, transaction *Transaction, write rowWrite) (*Transaction, []*Split, error) {
	validate := s.validateTransaction
	if write == rowRestore {
		validate = validateRestored
	}
	if err := validate(ctx, transaction); err != nil {
		return nil, nil, err
	}

	existing, err := s.txnRepo.GetByID(ctx, transaction.ID)
	if err != nil {
		return nil, nil, err
	}
	if existing.IsVoid() {
		return nil, nil, &IsVoidError{ID: transaction.ID.String()}
	}
	if existing.IsReconciled() {
		return nil, nil, &IsReconciledError{ID: transaction.ID.String()}
	}

	// An edit sets the cleared or the uncleared status only. A void must
	// remove the splits and their counterparts, which VoidTransaction does,
	// and only a reconciliation reconciles.
	if transaction.Status != StatusCleared && transaction.Status != StatusUncleared {
		return nil, nil, &EditStatusError{ID: transaction.ID.String(), Status: transaction.Status}
	}

	// The link is not this verb's to change: a new transfer_id makes a
	// half-linked transfer, and a cleared one leaves the other side of the
	// row's transfer, or the line of its split, with no row.
	if !sameNullableID(transaction.TransferID, existing.TransferID) ||
		!sameNullableID(transaction.TransferAccountID, existing.TransferAccountID) {
		return nil, nil, &TransferLinkChangeError{ID: transaction.ID.String()}
	}

	// A transfer-linked row is a leg of a whole transfer or the counterpart
	// of a split's transfer line. transfer.Service owns a whole transfer,
	// because its other leg can be on investment_transactions. A counterpart
	// edits here, but its amount and its account come from the parent's line.
	moved := transaction.AccountID != existing.AccountID
	if existing.IsTransfer() {
		parentSplit, err := s.splitRepo.GetByTransferID(ctx, existing.TransferID.ID)
		if err != nil {
			return nil, nil, err
		}
		if parentSplit == nil {
			return nil, nil, &IsTransferError{ID: transaction.ID.String()}
		}
		change := &CounterpartChangeError{ID: transaction.ID.String(), ParentID: parentSplit.TransactionID.String()}
		switch {
		case !transaction.Amount.Equal(existing.Amount):
			change.Field = "amount"
			return nil, nil, change
		case moved:
			change.Field = "account"
			return nil, nil, change
		}
	}

	// A closed account is frozen — block edits (incl. the cleared toggle,
	// which routes through here). Guard both the current account and, if the
	// edit moves the transaction, the destination account.
	if err := s.ensureAccountOpen(ctx, existing.AccountID); err != nil {
		return nil, nil, err
	}
	if moved {
		if err := s.ensureAccountOpen(ctx, transaction.AccountID); err != nil {
			return nil, nil, err
		}
	}

	splits, err := s.splitRepo.ListByTransaction(ctx, existing.ID)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to list splits: %w", err)
	}
	if len(splits) > 0 {
		if err := s.checkSplitParentEdit(existing, transaction, splits, moved, write == rowEdit); err != nil {
			return nil, nil, err
		}
	}

	if err := s.txnRepo.Update(ctx, transaction); err != nil {
		return nil, nil, err
	}
	return existing, splits, nil
}

// checkSplitParentEdit refuses an edit of existing, a row with splits, to
// transaction that would break the split. The lines add up to the row's
// amount and carry its categories, so a category on the row counts its amount
// twice in a report, and a new amount that the lines do not add up to leaves
// the row out of balance. A row that is out of balance, or that has a
// category, since before these checks existed can still be edited, so long as
// the edit does not change that field.
//
// Each counterpart of a transfer line names the row's account as its other
// side, so a row with a transfer line does not move (moved). Without
// checkSplits, the category and the amount are not checked (see updateRow).
func (s *Service) checkSplitParentEdit(existing, transaction *Transaction, splits []*Split, moved, checkSplits bool) error {
	if moved && hasTransferLine(splits) {
		return &SplitAccountChangeError{ID: transaction.ID.String()}
	}
	if !checkSplits {
		return nil
	}
	if transaction.HasCategory() && !sameNullableID(transaction.CategoryID, existing.CategoryID) {
		return &HasSplitsError{ID: transaction.ID.String()}
	}
	if !transaction.Amount.Equal(existing.Amount) {
		return s.validateSplits(transaction, splits)
	}
	return nil
}

// hasTransferLine reports whether splits holds a transfer line.
func hasTransferLine(splits []*Split) bool {
	for _, split := range splits {
		if split.TransferAccountID.Valid {
			return true
		}
	}
	return false
}

// sameNullableID reports whether a and b hold the same value: both unset, or
// both set to the same ID.
func sameNullableID(a, b types.NullableID) bool {
	if a.Valid != b.Valid {
		return false
	}
	return !a.Valid || a.ID == b.ID
}

// Delete removes a transaction, with its splits and the counterpart of each of
// its transfer lines. Void and reconciled transactions cannot be deleted. A leg
// of a whole transfer is refused with IsTransferError (transfer.Service.Delete
// removes both legs), and the counterpart of a split's transfer line with
// SplitLineCounterpartError.
//
// It reads the row and checks it in the database transaction that deletes it.
func (s *Service) Delete(ctx context.Context, id types.ID) error {
	return s.RunInTx(ctx, func(b *Service) error {
		return b.deleteTx(ctx, id)
	})
}

// deleteTx is Delete on a bound service.
func (s *Service) deleteTx(ctx context.Context, id types.ID) error {
	txn, err := s.txnRepo.GetByID(ctx, id)
	if err != nil {
		return err
	}

	// Prevent deleting void transactions
	if txn.IsVoid() {
		return &IsVoidError{ID: id.String()}
	}

	// Prevent deleting reconciled transactions
	if txn.IsReconciled() {
		return &IsReconciledError{ID: id.String()}
	}

	// A closed account is frozen — block deletes.
	if err := s.ensureAccountOpen(ctx, txn.AccountID); err != nil {
		return err
	}

	// A transfer-linked row is not deleted here.
	//
	// A leg of a whole-transaction transfer is owned by transfer.Service.
	// Deleting one leg here would leave the counterpart orphaned whenever it
	// lives in investment_transactions.
	//
	// The counterpart of a transfer line in a multi-line split (e.g. a
	// paycheck's 401k contribution) is owned by the parent's splits. A delete
	// here used to remove the row and the parent's line, which left the
	// parent's splits short of its amount; the undo then wrote back the row but
	// not the line, so the row had no other side (CRIT-15). Delete the parent,
	// or remove the line from its splits.
	if txn.IsTransfer() {
		return s.transferRowError(ctx, txn)
	}

	// Cascade to paired counter-transactions of any transfer-typed split-
	// lines before removing the parent, then drop the splits and the parent —
	// all in the transaction of Delete so a mid-cascade failure leaves the
	// whole transaction (parent, splits, counterparts) intact. The parent
	// itself is not marked as a transfer (only the split-item carries the
	// linkage), so the legacy transfer branch above does not run.
	if err := s.deleteTransferLinePairs(ctx, id); err != nil {
		return err
	}
	if _, err := s.splitRepo.DeleteByTransaction(ctx, id); err != nil {
		return fmt.Errorf("failed to delete splits: %w", err)
	}
	return s.txnRepo.Delete(ctx, id)
}

// ListByAccount returns all transactions for an account.
func (s *Service) ListByAccount(ctx context.Context, accountID types.ID) ([]*Transaction, error) {
	return s.txnRepo.ListByAccount(ctx, accountID)
}

// ListByAccountAndDateRange returns transactions for an account within a date range.
func (s *Service) ListByAccountAndDateRange(ctx context.Context, accountID types.ID, startDate, endDate types.Date) ([]*Transaction, error) {
	return s.txnRepo.ListByAccountAndDateRange(ctx, accountID, startDate, endDate)
}

// Search returns the transactions that match every set field of criteria,
// newest first. It is a read with no rule of its own.
func (s *Service) Search(ctx context.Context, criteria SearchCriteria) ([]*Transaction, error) {
	return s.txnRepo.Search(ctx, criteria)
}
