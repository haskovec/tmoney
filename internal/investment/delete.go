package investment

import (
	"context"
	"fmt"

	"github.com/haskovec/tmoney/internal/types"
)

// Deleting an investment transaction and unwinding everything it caused.
//
// The reverse helpers this depends on live in reverse.go and are shared with the
// edit family, which is why they do not belong to either one exclusively.

// DeleteTransaction deletes an investment transaction and cascades to its
// paired counterpart when the transaction is part of a transfer:
//   - transfer_cash: also deletes the paired regular-side row(s) in the
//     transactions table (linked by transfer_id).
//   - transfer_shares: also deletes the paired investment-side row in the
//     other investment account (also linked by transfer_id).
//
// Without this cascade the user is left with an orphaned counterpart that
// still has transfer_id set, which is what happened to the savings-side
// row when the wrong-direction cash transfer was deleted from the
// investment register.
//
// Non-transfer transactions are simply forwarded to repo.Delete.
func (s *Service) DeleteTransaction(ctx context.Context, id types.ID) error {
	return s.runInTx(ctx, func(b *Service) error { return b.deleteTransaction(ctx, id) })
}

// deleteTransaction is the body of DeleteTransaction, on the service bound to
// its transaction.
func (s *Service) deleteTransaction(ctx context.Context, id types.ID) error {
	txn, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return fmt.Errorf("failed to load transaction for delete: %w", err)
	}

	// Exchange rows are created and unwound exclusively by the corporate-action
	// engine (mergers/spin-offs); deleting one directly would desync the
	// action's lots/positions from cost basis. Refuse and point at the proper
	// reversal path. (CA reversal deletes these via the raw repository, not here.)
	if txn.Type == TransactionTypeExchange {
		return &IsExchangeRowError{ID: id.String()}
	}

	// A closed account is frozen — refuse the delete BEFORE any destructive
	// reversal runs. For transfers, block if either leg is a closed account.
	if err := s.ensureAccountOpen(ctx, txn.AccountID); err != nil {
		return err
	}
	if txn.TransferAccountID.Valid {
		if err := s.ensureAccountOpen(ctx, txn.TransferAccountID.ID); err != nil {
			return err
		}
	}

	// A transfer_cash row is a LEG of a transfer, and its counterpart may be in
	// the other ledger. Refuse it here: transfer.Service owns the pair and
	// deletes both legs in one transaction, wherever they live.
	//
	// This replaces a cascade that reached into transaction.Repository to find
	// and delete the regular-side rows — the last thing in this package that
	// needed to know the other ledger exists, and the reason internal/investment
	// imported internal/transaction at all.
	//
	// Share transfers are NOT refused: they are owned here, and their cascade
	// below is unchanged.
	if txn.TransferID.Valid && txn.Type == TransactionTypeTransferCash {
		return &IsCashTransferLegError{ID: id.String(), TransferID: txn.TransferID.ID.String()}
	}
	if err := refuseReconciled(txn); err != nil {
		return err
	}

	// Reverse this transaction's effect on positions and lots BEFORE deleting
	// any rows: Repository.Delete cascades the junction rows that
	// reverseShareRemoval reads, so the reversal must run first (see
	// reverseTxnEffects' contract). This mirrors the reverse-then-apply the
	// Update* methods use — it restores a deleted sell's consumed lots and
	// removes the orphan lot a deleted buy/reinvest opened. An average-cost
	// position is replayed after the delete instead (or, when no replay
	// rebuilds it, reversed in steps). Cash-only types reverse to a
	// no-op. The reversal, the counterpart cascade, the row delete and the
	// replay commit atomically.
	pairs, err := s.deletePairs(ctx, txn)
	if err != nil {
		return err
	}
	return s.keepSentBases(ctx, pairs, func() error { return s.deleteInTx(ctx, id, txn) })
}

// deletePairs returns the (account, security) pairs whose share rows a delete
// of txn changes: its own, and for a share transfer the pair of each other
// leg. A delete moves the averages after the row, and with them the basis of
// later share transfers (keepSentBases).
func (s *Service) deletePairs(ctx context.Context, txn *Transaction) ([][2]types.ID, error) {
	if !txn.Type.RequiresShares() || !txn.SecurityID.Valid {
		return nil, nil
	}
	pairs := [][2]types.ID{{txn.AccountID, txn.SecurityID.ID}}
	if txn.TransferID.Valid && txn.Type == TransactionTypeTransferShares {
		legs, err := s.repo.ListByTransferID(ctx, txn.TransferID.ID)
		if err != nil {
			return nil, fmt.Errorf("failed to list share-transfer legs: %w", err)
		}
		for _, o := range legs {
			if o.SecurityID.Valid {
				pairs = append(pairs, [2]types.ID{o.AccountID, o.SecurityID.ID})
			}
		}
	}
	return pairs, nil
}

// deleteInTx reverses and deletes txn and the other leg of its share transfer,
// inside keepSentBases.
func (s *Service) deleteInTx(ctx context.Context, id types.ID, txn *Transaction) error {
	if err := s.reverseTxnEffects(ctx, txn); err != nil {
		return fmt.Errorf("failed to reverse transaction effects before delete: %w", err)
	}
	// The (account, security) pairs whose shares this delete changes.
	var pairs [][2]types.ID
	if txn.Type.RequiresShares() && txn.SecurityID.Valid {
		pairs = append(pairs, [2]types.ID{txn.AccountID, txn.SecurityID.ID})
	}

	if txn.TransferID.Valid {
		switch txn.Type {
		case TransactionTypeTransferShares:
			// The counterpart lives in the other investment account. Find it
			// by transfer_id rather than by listing the account the row
			// names: a row whose transfer_account_id is missing or wrong
			// would otherwise delete alone and strand the other leg's shares.
			// A leg with no counterpart still deletes, so a broken pair can
			// be cleaned up.
			others, lerr := s.repo.ListByTransferID(ctx, txn.TransferID.ID)
			if lerr != nil {
				return fmt.Errorf("failed to list share-transfer legs: %w", lerr)
			}
			for _, o := range others {
				if o.ID != txn.ID {
					// The freeze check above read the account this row
					// names, which is the pointer this lookup no longer
					// trusts. Check the leg's own account; an error rolls
					// back the reversal of this leg with the rest.
					if err := s.ensureAccountOpen(ctx, o.AccountID); err != nil {
						return err
					}
					if err := refuseReconciled(o); err != nil {
						return err
					}
					// Reverse the counterpart's share effect (restore source
					// lots / remove the dest lot) before its row + junctions are
					// cascaded away.
					if err := s.reverseTxnEffects(ctx, o); err != nil {
						return fmt.Errorf("failed to reverse paired share-transfer effects: %w", err)
					}
					if err := s.repo.Delete(ctx, o.ID); err != nil {
						return fmt.Errorf("failed to delete paired share-transfer row: %w", err)
					}
					if o.SecurityID.Valid {
						pairs = append(pairs, [2]types.ID{o.AccountID, o.SecurityID.ID})
					}
				}
			}
		}
	}

	if err := s.repo.Delete(ctx, id); err != nil {
		return fmt.Errorf("failed to delete investment transaction: %w", err)
	}
	// The reversal above left each average-cost position that a replay can
	// rebuild alone: replay them without the deleted rows. A later row
	// that needed the deleted shares refuses the delete.
	if err := s.resyncAverageCostPositions(ctx, pairs...); err != nil {
		return fmt.Errorf("failed to replay positions after delete: %w", err)
	}
	return s.cleanupAutoPriceOf(ctx, txn)
}
