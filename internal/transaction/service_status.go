package transaction

import (
	"context"
	"fmt"

	"github.com/haskovec/tmoney/internal/types"
)

// The transaction status state machine: cleared, uncleared, void, and the restore
// path that undoes a void.
//
// Reconciled status is written here only as a guard to respect. It is SET by
// internal/reconciliation, which updates the status column directly through
// Repository.UpdateStatus for a documented DuckDB index reason.
//
// Each write here reads the row and checks it in the database transaction
// that writes it, so a check passes on the state that the write changes (an
// account closed between the check and the write is refused).

// ClearTransaction marks a transaction as cleared.
// Void and reconciled transactions cannot be cleared directly.
func (s *Service) ClearTransaction(ctx context.Context, id types.ID) error {
	return s.RunInTx(ctx, func(b *Service) error {
		if err := b.checkStatusToggle(ctx, id); err != nil {
			return err
		}
		// Status-only change: use the narrow in-place UpdateStatus so DuckDB
		// does not rewrite the row (and cannot trip a desynced ART index on
		// another column). See transaction.Repository.UpdateStatus /
		// migration 030.
		return b.txnRepo.UpdateStatus(ctx, id, StatusCleared)
	})
}

// checkStatusToggle refuses the cleared toggle (ClearTransaction,
// MarkTransactionUncleared) of the row id: a void row, a reconciled row, and
// a row of a closed account.
func (s *Service) checkStatusToggle(ctx context.Context, id types.ID) error {
	txn, err := s.txnRepo.GetByID(ctx, id)
	if err != nil {
		return err
	}
	if txn.IsVoid() {
		return &IsVoidError{ID: id.String()}
	}
	if txn.IsReconciled() {
		return &IsReconciledError{ID: id.String()}
	}
	return s.ensureAccountOpen(ctx, txn.AccountID)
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
func (s *Service) MarkImportMatch(ctx context.Context, id types.ID, bankReferenceID string) (bool, error) {
	changed := false
	err := s.RunInTx(ctx, func(b *Service) error {
		txn, err := b.txnRepo.GetByID(ctx, id)
		if err != nil {
			return err
		}
		clear, setRef, err := b.planImportMatch(ctx, txn, bankReferenceID)
		if err != nil || (!clear && !setRef) {
			return err
		}
		if !setRef {
			// Status-only change: the narrow in-place update (see
			// ClearTransaction).
			if err := b.txnRepo.UpdateStatus(ctx, id, StatusCleared); err != nil {
				return err
			}
			changed = true
			return nil
		}
		if clear {
			txn.SetStatus(StatusCleared)
		}
		txn.SetBankReferenceID(bankReferenceID)
		if err := b.txnRepo.Update(ctx, txn); err != nil {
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

// CheckImportMatch returns the error that MarkImportMatch gives for txn, a row
// as the caller read it, or nil. It only reads, so a preview can ask it.
func (s *Service) CheckImportMatch(ctx context.Context, txn *Transaction, bankReferenceID string) error {
	_, _, err := s.planImportMatch(ctx, txn, bankReferenceID)
	return err
}

// planImportMatch says what MarkImportMatch changes on the row txn: clear for
// its status, setRef for its bank reference ID. It refuses a change in a
// closed account.
func (s *Service) planImportMatch(ctx context.Context, txn *Transaction, bankReferenceID string) (clear, setRef bool, err error) {
	if txn.IsVoid() || txn.IsReconciled() {
		return false, false, nil
	}
	clear = txn.Status == StatusUncleared
	setRef = bankReferenceID != "" && !txn.HasBankReferenceID()
	if !clear && !setRef {
		return false, false, nil
	}
	if err := s.ensureAccountOpen(ctx, txn.AccountID); err != nil {
		return false, false, err
	}
	return clear, setRef, nil
}

// FillImportLeg gives the leg id of a transfer the fields that its own row in
// an import file has and that the leg does not: an import of the other
// account's rows made the leg, so it has only what the other side knew. file
// holds the fields of the row: its payee, memo, check number, bank reference ID
// and status. It returns true when it changed the leg.
//
// It writes over nothing that is there, so an import can give the same row
// again. An uncleared leg gets the row's cleared or reconciled status, as a
// plain row of an import keeps its status. A void and a reconciled leg stay as
// they are, and so does the other leg: the category, the amount and the link
// belong to the pair.
func (s *Service) FillImportLeg(ctx context.Context, id types.ID, file *Transaction) (bool, error) {
	changed := false
	err := s.RunInTx(ctx, func(b *Service) error {
		leg, err := b.txnRepo.GetByID(ctx, id)
		if err != nil {
			return err
		}
		fill, err := b.planImportLeg(ctx, leg, file)
		if err != nil || !fill {
			return err
		}
		changed = true
		return b.txnRepo.Update(ctx, leg)
	})
	if err != nil {
		return false, err
	}
	return changed, nil
}

// CheckImportLeg returns the error that FillImportLeg gives for leg, a row as
// the caller read it, or nil. It only reads, and does not change leg, so a
// preview can ask it.
func (s *Service) CheckImportLeg(ctx context.Context, leg, file *Transaction) error {
	filled := *leg
	_, err := s.planImportLeg(ctx, &filled, file)
	return err
}

// planImportLeg gives leg the fields of file that it does not have. changed is
// false when there is none. It refuses a leg that is then not valid, and a
// change in a closed account.
func (s *Service) planImportLeg(ctx context.Context, leg, file *Transaction) (changed bool, err error) {
	if leg.IsVoid() || leg.IsReconciled() {
		return false, nil
	}
	if !leg.HasPayee() && file.HasPayee() {
		leg.SetPayee(file.PayeeID.ID)
		changed = true
	}
	if !leg.Memo.Valid && file.Memo.Valid {
		leg.SetMemo(file.Memo.String)
		changed = true
	}
	if !leg.CheckNumber.Valid && file.CheckNumber.Valid {
		leg.SetCheckNumber(file.CheckNumber.String)
		changed = true
	}
	if !leg.HasBankReferenceID() && file.HasBankReferenceID() {
		leg.SetBankReferenceID(file.BankReferenceID.String)
		changed = true
	}
	if leg.Status == StatusUncleared && (file.Status == StatusCleared || file.Status == StatusReconciled) {
		leg.SetStatus(file.Status)
		changed = true
	}
	if !changed {
		return false, nil
	}
	if err := validateRestored(ctx, leg); err != nil {
		return false, err
	}
	if err := s.ensureAccountOpen(ctx, leg.AccountID); err != nil {
		return false, err
	}
	return true, nil
}

// MarkTransactionUncleared marks a transaction as uncleared.
// Void and reconciled transactions cannot be marked uncleared directly.
// A reconciled transaction is unlocked by reconciliation.Service, which writes
// the prior status back through Repository.UpdateStatus, not by this package.
func (s *Service) MarkTransactionUncleared(ctx context.Context, id types.ID) error {
	return s.RunInTx(ctx, func(b *Service) error {
		if err := b.checkStatusToggle(ctx, id); err != nil {
			return err
		}
		// Status-only change: narrow in-place update (see ClearTransaction).
		return b.txnRepo.UpdateStatus(ctx, id, StatusUncleared)
	})
}

// VoidTransaction voids a transaction by setting its amount to 0, memo to VoidMemo,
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
func (s *Service) VoidTransaction(ctx context.Context, id types.ID) error {
	return s.RunInTx(ctx, func(b *Service) error {
		return b.voidTx(ctx, id)
	})
}

// voidTx is VoidTransaction on a bound service.
func (s *Service) voidTx(ctx context.Context, id types.ID) error {
	txn, err := s.txnRepo.GetByID(ctx, id)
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
	if err := s.ensureAccountOpen(ctx, txn.AccountID); err != nil {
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
		return s.transferRowError(ctx, txn)
	}

	// Void the transaction
	txn.Amount = types.ZeroMoney
	txn.SetMemo(VoidMemo)
	txn.Void()

	// Cascade to paired counter-transactions, drop the splits, and void the
	// parent in the transaction of VoidTransaction — otherwise a mid-cascade
	// failure could orphan a counterpart (dangling transfer_id) or leave the
	// parent un-voided.
	if err := s.deleteTransferLinePairs(ctx, id); err != nil {
		return err
	}
	if _, err := s.splitRepo.DeleteByTransaction(ctx, id); err != nil {
		return fmt.Errorf("failed to delete splits for void: %w", err)
	}
	return s.txnRepo.Update(ctx, txn)
}

// RestoreVoidedTransaction restores a voided transaction to its original state.
// This is used by the undo system to reverse a void operation.
// Only void transactions can be restored.
//
// The restore writes a live amount back into the row's account, so it follows
// the rules of the void that it undoes (VoidTransaction):
//
//   - the account must be open (account.AccountClosedError). An account
//     closes only when it holds nothing, and the void can be the reason that
//     it could close: a restore after the close gave it a balance again.
//     Undo the close first (the undo of CloseAccountCommand is above the
//     void's on the undo stack).
//   - a leg of a whole transfer is refused with IsTransferError (the undo of
//     transfer.Service.Void restores both legs), and the counterpart of a
//     split's transfer line with SplitLineCounterpartError (the parent's
//     restore writes it back with its line).
//   - the status must be one that a void can have found: cleared or
//     uncleared (EditStatusError). A void refuses a reconciled row and a void
//     row, so a restore to either status makes a row that no void left.
//   - the row must pass validateRestored, so a live row does not get a zero
//     amount.
//
// It reads the row and writes it in one database transaction, so the row
// that it writes is the row that it checked, and a refusal writes nothing.
// A bound service (InTx) joins the caller's transaction:
// RestoreVoidedTransactionWithSplits writes the splits back in the same one.
func (s *Service) RestoreVoidedTransaction(ctx context.Context, id types.ID, amount types.Money, memo types.NullableString, status Status) error {
	return s.RunInTx(ctx, func(b *Service) error {
		txn, err := b.txnRepo.GetByID(ctx, id)
		if err != nil {
			return err
		}

		if !txn.IsVoid() {
			return fmt.Errorf("transaction %s is not void; cannot restore", id.String())
		}
		if txn.IsTransfer() {
			return b.transferRowError(ctx, txn)
		}
		if err := b.ensureAccountOpen(ctx, txn.AccountID); err != nil {
			return err
		}
		if status != StatusCleared && status != StatusUncleared {
			return &EditStatusError{ID: id.String(), Status: status}
		}

		txn.Amount = amount
		txn.Memo = memo
		txn.SetStatus(status)
		if err := validateRestored(ctx, txn); err != nil {
			return err
		}
		return b.txnRepo.Update(ctx, txn)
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
func (s *Service) RestoreVoidedTransactionWithSplits(ctx context.Context, id types.ID, amount types.Money, memo types.NullableString, status Status, splits []*Split, counterparts map[types.ID]LineCounterpart) error {
	return s.RunInTx(ctx, func(b *Service) error {
		if err := b.RestoreVoidedTransaction(ctx, id, amount, memo, status); err != nil {
			return err
		}
		if len(splits) > 0 {
			return b.replaceSplits(ctx, id, splits, counterparts, true)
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
