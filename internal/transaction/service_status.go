package transaction

import (
	"fmt"

	"github.com/haskovec/tmoney/internal/types"
)

// The transaction status state machine: cleared, uncleared, void, and the restore
// path that undoes a void.
//
// Reconciled status is written here only as a guard to respect. It is SET by
// internal/reconciliation, which updates the status column directly through
// Repository.UpdateStatus for a documented DuckDB index reason.

// ClearTransaction marks a transaction as cleared.
// Void and reconciled transactions cannot be cleared directly.
func (s *Service) ClearTransaction(id types.ID) error {
	txn, err := s.txnRepo.GetByID(id)
	if err != nil {
		return err
	}

	if txn.IsVoid() {
		return &IsVoidError{ID: id.String()}
	}

	if txn.IsReconciled() {
		return &IsReconciledError{ID: id.String()}
	}

	if err := s.ensureAccountOpen(txn.AccountID); err != nil {
		return err
	}

	// Status-only change: use the narrow in-place UpdateStatus so DuckDB does
	// not rewrite the row (and cannot trip a desynced ART index on another
	// column). See transaction.Repository.UpdateStatus / migration 030.
	return s.txnRepo.UpdateStatus(id, StatusCleared)
}

// MarkImportMatch marks the row that a row of an import file matched: an
// uncleared row becomes cleared, and a row with no bank reference ID gets
// bankReferenceID ("" gives it none). It returns true when it changed the row.
//
// It reads the row and writes it in one database transaction, so it changes
// the row as it is now, not a copy that the import read before, and it writes
// only these two fields.
//
// A void row and a reconciled row are left as they are (false, no error): a
// void row stays void, and a reconciled row is locked. A leg of a transfer and
// the counterpart of a split's transfer line are marked as any other row: each
// side of a transfer clears on its own, and a bank reference ID names one
// row, so the link and the other side do not change. A row that must change
// in a closed account is refused, as ClearTransaction refuses it.
func (s *Service) MarkImportMatch(id types.ID, bankReferenceID string) (bool, error) {
	changed := false
	err := s.runInTx(func(b *Service) error {
		txn, err := b.txnRepo.GetByID(id)
		if err != nil {
			return err
		}
		if txn.IsVoid() || txn.IsReconciled() {
			return nil
		}
		clear := txn.Status == StatusUncleared
		setRef := bankReferenceID != "" && !txn.HasBankReferenceID()
		if !clear && !setRef {
			return nil
		}
		if err := b.ensureAccountOpen(txn.AccountID); err != nil {
			return err
		}
		if !setRef {
			// Status-only change: the narrow in-place update (see
			// ClearTransaction).
			if err := b.txnRepo.UpdateStatus(id, StatusCleared); err != nil {
				return err
			}
			changed = true
			return nil
		}
		if clear {
			txn.SetStatus(StatusCleared)
		}
		txn.SetBankReferenceID(bankReferenceID)
		if err := b.txnRepo.Update(txn); err != nil {
			return err
		}
		changed = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return changed, nil
}

// MarkTransactionUncleared marks a transaction as uncleared.
// Void and reconciled transactions cannot be marked uncleared directly.
// A reconciled transaction is unlocked by reconciliation.Service, which writes
// the prior status back through Repository.UpdateStatus, not by this package.
func (s *Service) MarkTransactionUncleared(id types.ID) error {
	txn, err := s.txnRepo.GetByID(id)
	if err != nil {
		return err
	}

	if txn.IsVoid() {
		return &IsVoidError{ID: id.String()}
	}

	if txn.IsReconciled() {
		return &IsReconciledError{ID: id.String()}
	}

	if err := s.ensureAccountOpen(txn.AccountID); err != nil {
		return err
	}

	// Status-only change: narrow in-place update (see ClearTransaction).
	return s.txnRepo.UpdateStatus(id, StatusUncleared)
}

// VoidTransaction voids a transaction by setting its amount to 0, memo to **VOID**,
// and status to void.
// For split transactions, all splits are removed and any paired
// counter-transactions minted from transfer-line splits are cascade-
// deleted alongside the splits — matching the Delete cascade. Bank-side
// and investment-side counterparts are both handled; a reconciled
// counterpart blocks the void with IsReconciledError.
// Void and reconciled transactions cannot be voided. A leg of a whole
// transfer is refused with IsTransferError (transfer.Service.Void voids both
// legs), and the counterpart of a split's transfer line with
// SplitLineCounterpartError.
func (s *Service) VoidTransaction(id types.ID) error {
	txn, err := s.txnRepo.GetByID(id)
	if err != nil {
		return err
	}

	// Cannot void an already void transaction
	if txn.IsVoid() {
		return &IsVoidError{ID: id.String()}
	}

	// Cannot void a reconciled transaction
	if txn.IsReconciled() {
		return &IsReconciledError{ID: id.String()}
	}

	// A closed account is frozen — block voids.
	if err := s.ensureAccountOpen(txn.AccountID); err != nil {
		return err
	}

	// A whole-transaction transfer is voided through transfer.Service, which
	// zeroes both legs wherever they live and refuses by name when a leg is on
	// the investment ledger (which has no void status).
	//
	// A split-line counterpart is refused too. A void here would zero this row
	// only: the parent's split line would still move the old amount, so the
	// pair would not balance, and a later edit of the parent would write an
	// amount back onto the void row. The void belongs to the parent, which
	// removes the counterpart with its splits.
	if txn.IsTransfer() {
		return s.transferRowError(txn)
	}

	// Void the transaction
	txn.Amount = types.ZeroMoney
	txn.SetMemo("**VOID**")
	txn.Void()

	// Cascade to paired counter-transactions, drop the splits, and void the
	// parent in one transaction — otherwise a mid-cascade failure could orphan
	// a counterpart (dangling transfer_id) or leave the parent un-voided.
	return s.runInTx(func(b *Service) error {
		if err := b.deleteTransferLinePairs(id); err != nil {
			return err
		}
		if _, err := b.splitRepo.DeleteByTransaction(id); err != nil {
			return fmt.Errorf("failed to delete splits for void: %w", err)
		}
		return b.txnRepo.Update(txn)
	})
}

// RestoreVoidedTransaction restores a voided transaction to its original state.
// This is used by the undo system to reverse a void operation.
// Only void transactions can be restored.
func (s *Service) RestoreVoidedTransaction(id types.ID, amount types.Money, memo types.NullableString, status Status) error {
	txn, err := s.txnRepo.GetByID(id)
	if err != nil {
		return err
	}

	if !txn.IsVoid() {
		return fmt.Errorf("transaction %s is not void; cannot restore", id.String())
	}

	txn.Amount = amount
	txn.Memo = memo
	txn.SetStatus(status)

	// A single write today, but wrapped so it composes: phase 7's void-undo
	// command chains this with ReplaceSplits under one caller-supplied tx via
	// InTx, and a bound service joins that tx rather than opening its own.
	return s.runInTx(func(b *Service) error {
		return b.txnRepo.Update(txn)
	})
}

// RestoreVoidedTransactionWithSplits restores a voided transaction and, when the
// transaction had splits removed by the void, restores those splits too — all in
// one transaction. It is the composed method the void-undo command uses so the
// row restore and the split restore commit together (or not at all); the two
// bound calls join the single tx opened here. When splits is empty only the row
// is restored (matching a void of a plain, split-free transaction).
//
// The void removed every split, so each transfer line comes back as an added
// line, and its counterpart as counterparts gives it for the line's
// transfer_id (from TransferLineCounterparts before the void; see
// LineCounterpart). It is not checked for currency, for the reason
// RecreateWithSplits gives: a line saved between two currencies before that
// check existed comes back as it was, or the undo of the void stays on top of
// the undo stack. For the same reason the lines need not add up to amount.
func (s *Service) RestoreVoidedTransactionWithSplits(id types.ID, amount types.Money, memo types.NullableString, status Status, splits []*Split, counterparts map[types.ID]LineCounterpart) error {
	return s.runInTx(func(b *Service) error {
		if err := b.RestoreVoidedTransaction(id, amount, memo, status); err != nil {
			return err
		}
		if len(splits) > 0 {
			return b.replaceSplits(id, splits, counterparts, true)
		}
		return nil
	})
}

// BalanceImpact represents the impact of a transaction on account balances.
type BalanceImpact struct {
	AccountID      types.ID
	Amount         types.Money
	IsTransferFrom bool
	IsTransferTo   bool
}
