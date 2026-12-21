package investment

import (
	"fmt"

	"github.com/alpacahq/alpacadecimal"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/types"
)

// Undoing a transaction's effect on positions and lots.
//
// These stay on Service and are NOT part of the edit family, even though editing
// is their loudest caller. DeleteTransaction needs them too, so neither owner is
// exclusive — which is why update_edit.go was split by owner rather than by
// file. Callers MUST reverse before deleting the underlying row, because
// Repository.Delete cascades the junction rows the reversal reads.
//
// An average-cost position (an account that does not track lots) that a replay
// can rebuild is not reversed here. Its callers replay it once the change is
// written: DeleteTransaction after the delete, and an edit's create step after
// the new row is in. Steps on the stored position are exact only when no later
// row removed shares, and across a split dated after the row they would work
// in the wrong share units. A row dated on or before a spin-off or a merger of
// its security is still refused (refuseRowBeforeReplayedAction).
//
// A row that a split, a spin-off or a merger of its security ran after needs
// more than the reversal of the row: see reverse_corporate_action.go.

// reverseTxnEffects undoes a transaction's effect on positions and lots.
// Callers MUST invoke this *before* deleting the underlying transaction,
// because Repository.Delete cascades the junction rows we rely on.
func (s *Service) reverseTxnEffects(txn *Transaction) error {
	switch txn.Type {
	case TransactionTypeBuy, TransactionTypeReinvestDividend:
		return s.reverseShareAddition(txn)
	case TransactionTypeSell, TransactionTypeFeeLiquidation:
		return s.reverseShareRemoval(txn)
	case TransactionTypeTransferShares:
		return s.reverseTransferShares(txn)
	case TransactionTypeDividend,
		TransactionTypeFee,
		TransactionTypeDeposit,
		TransactionTypeWithdrawal,
		TransactionTypeInterest,
		TransactionTypeTransferCash:
		return nil
	default:
		return fmt.Errorf("reverseTxnEffects: unsupported transaction type %s", txn.Type)
	}
}

// replaysAverageCost reports whether the account keeps an average-cost position
// in the security that a replay of the ledger rebuilds, so that a reversal
// leaves it to the caller's replay.
func (s *Service) replaysAverageCost(acct *account.Account, securityID types.ID) (bool, error) {
	if acct.TrackLots {
		return false, nil
	}
	_, ok, err := s.replayGate(acct, securityID)
	return ok, err
}

// reverseShareAddition undoes a buy/reinvest's effect on the account's position or lot.
func (s *Service) reverseShareAddition(txn *Transaction) error {
	if !txn.SecurityID.Valid || !txn.Shares.Valid || !txn.PricePerShare.Valid {
		return fmt.Errorf("reverseShareAddition: missing security/shares/price on txn %s", txn.ID)
	}

	acct, err := s.getInvestmentAccount(txn.AccountID)
	if err != nil {
		return fmt.Errorf("reverseShareAddition: %w", err)
	}

	if acct.TrackLots {
		// A split dated after the row scaled the lot with its shares, so the
		// lot is whole in today's units. A spin-off or a merger is refused.
		if err := s.refuseLotRowBeforeAction(txn); err != nil {
			return err
		}
		lot, err := s.lotRepo.GetBySourceTransaction(txn.ID)
		if err != nil {
			if _, ok := err.(*dberrors.NotFoundError); ok {
				// No lot to reverse (already gone) — nothing to do.
				return nil
			}
			return fmt.Errorf("reverseShareAddition: %w", err)
		}
		// Reject if the lot has been partially consumed by later sells —
		// otherwise we'd corrupt cost basis on the consuming junctions.
		if lot.Shares.Cmp(lot.OriginalShares) != 0 {
			return fmt.Errorf("cannot edit buy/reinvest: lot %s has already been sold against; revoke or edit the dependent sells first", lot.ID)
		}
		if err := s.lotRepo.Delete(lot.ID); err != nil {
			return fmt.Errorf("reverseShareAddition: %w", err)
		}
		return nil
	}

	replayed, err := s.replaysAverageCost(acct, txn.SecurityID.ID)
	if err != nil {
		return fmt.Errorf("reverseShareAddition: %w", err)
	}
	if replayed {
		return s.refuseRowBeforeReplayedAction(txn)
	}
	if err := s.refuseStepBeforeAction(txn); err != nil {
		return err
	}
	return s.removeAddedShares(txn, txn.PricePerShare.Money.Mul(txn.Shares.Quantity.Decimal()))
}

// removeAddedShares takes the shares that a buy, reinvest or transfer in added
// back out of a stored average-cost position, with the cost they added. It is
// for a position that no replay can rebuild. It refuses when later rows
// removed some of those shares and the shares or the cost left would be
// negative.
func (s *Service) removeAddedShares(txn *Transaction, addedCost types.Money) error {
	pos, err := s.positionRepo.GetByAccountAndSecurity(txn.AccountID, txn.SecurityID.ID)
	if err != nil {
		return fmt.Errorf("reverse %s: %w", txn.Type, err)
	}
	newShares := pos.Shares.Sub(txn.Shares.Quantity)
	if newShares.IsZero() {
		if err := s.positionRepo.Delete(txn.AccountID, txn.SecurityID.ID); err != nil {
			if _, ok := err.(*dberrors.NotFoundError); !ok {
				return fmt.Errorf("reverse %s: %w", txn.Type, err)
			}
		}
		return nil
	}
	newCost := pos.CostBasis().Sub(addedCost)
	// The stored average is rounded, so the stored cost can be short of the
	// true cost by half a unit in its last place for each share. An average
	// stored before migration 046 kept 4 places, so this allows half a unit
	// in the 4th place (legacyPerSharePlaces); an average at 8 places is
	// short by less.
	if newCost.IsNegative() && newCost.Neg().Decimal().LessThanOrEqual(pos.Shares.Decimal().Mul(alpacadecimal.New(5, -(legacyPerSharePlaces+1)))) {
		newCost = types.ZeroMoney
	}
	if newShares.IsNegative() || newCost.IsNegative() {
		return &UnreplayableReversalError{
			TxnID:  txn.ID.String(),
			Type:   txn.Type,
			Reason: fmt.Sprintf("later rows removed some of the %s shares it added", txn.Shares.Quantity),
		}
	}
	pos.Shares = newShares
	pos.AverageCostPerShare = types.NewMoneyFromDecimal(newCost.Decimal().Div(newShares.Decimal()))
	pos.Touch()
	if err := s.positionRepo.CreateOrUpdate(pos); err != nil {
		return fmt.Errorf("reverse %s: %w", txn.Type, err)
	}
	return nil
}

// reverseShareRemoval undoes a sell/fee-liquidation's effect on the account's position or lot.
func (s *Service) reverseShareRemoval(txn *Transaction) error {
	if !txn.SecurityID.Valid || !txn.Shares.Valid {
		return fmt.Errorf("reverseShareRemoval: missing security/shares on txn %s", txn.ID)
	}

	acct, err := s.getInvestmentAccount(txn.AccountID)
	if err != nil {
		return fmt.Errorf("reverseShareRemoval: %w", err)
	}

	if acct.TrackLots {
		if err := s.refuseLotRowBeforeAction(txn); err != nil {
			return err
		}
		junctions, err := s.transactionLotRepo.GetByTransaction(txn.ID)
		if err != nil {
			return fmt.Errorf("reverseShareRemoval: %w", err)
		}
		// A split skipped each lot that was closed when it ran. Give such a
		// lot the splits it missed before it opens again, so it gets back the
		// shares in the units of today (CRIT-17). A split scales the
		// lot_shares of every junction on the lot, so read them again.
		caughtUp := false
		seen := make(map[types.ID]bool, len(junctions))
		for _, j := range junctions {
			if seen[j.LotID] {
				continue
			}
			seen[j.LotID] = true
			lot, err := s.lotRepo.GetByID(j.LotID)
			if err != nil {
				return fmt.Errorf("reverseShareRemoval: %w", err)
			}
			if !lot.Closed {
				continue
			}
			scaled, err := s.catchUpClosedLot(lot, txn)
			if err != nil {
				return err
			}
			caughtUp = caughtUp || scaled
		}
		if caughtUp {
			if junctions, err = s.transactionLotRepo.GetByTransaction(txn.ID); err != nil {
				return fmt.Errorf("reverseShareRemoval: %w", err)
			}
		}
		for _, j := range junctions {
			lot, err := s.lotRepo.GetByID(j.LotID)
			if err != nil {
				return fmt.Errorf("reverseShareRemoval: %w", err)
			}
			// LotShares, not Shares: a split since the sell scaled the lot
			// and LotShares with it, while Shares stays in the sell's units.
			newShares := lot.Shares.Add(j.LotShares)
			if err := s.lotRepo.UpdateSharesAndClosed(lot.ID, newShares, false); err != nil {
				return fmt.Errorf("reverseShareRemoval: %w", err)
			}
		}
		return nil
	}

	replayed, err := s.replaysAverageCost(acct, txn.SecurityID.ID)
	if err != nil {
		return fmt.Errorf("reverseShareRemoval: %w", err)
	}
	if replayed {
		return s.refuseRowBeforeReplayedAction(txn)
	}
	if err := s.refuseStepBeforeAction(txn); err != nil {
		return err
	}
	pos, err := s.positionRepo.GetByAccountAndSecurity(txn.AccountID, txn.SecurityID.ID)
	if err != nil {
		return fmt.Errorf("reverseShareRemoval: %w", err)
	}
	// Sells/fee-liquidations don't change avg cost, only share count, so the
	// shares come back at the current average. An empty position has none:
	// its row was deleted, and the cost basis of the shares with it.
	if !pos.Shares.IsPositive() {
		return &UnreplayableReversalError{
			TxnID:  txn.ID.String(),
			Type:   txn.Type,
			Reason: "the position it removed shares from is now empty, so the cost basis of those shares is gone",
		}
	}
	pos.Shares = pos.Shares.Add(txn.Shares.Quantity)
	if err := s.positionRepo.CreateOrUpdate(pos); err != nil {
		return fmt.Errorf("reverseShareRemoval: %w", err)
	}
	return nil
}

// reverseTransferShares undoes one side of a share transfer.
// A negative total is the source side (shares left → restore them);
// a positive total is the destination side (shares arrived → remove them).
//
// An average-cost side that a replay can rebuild is left alone: its callers,
// DeleteTransaction and UpdateTransferShares, replay it once the row is gone.
// Steps on the stored position would be exact only without later rows, and
// across a split dated after the transfer they would work in the wrong share
// units.
func (s *Service) reverseTransferShares(txn *Transaction) error {
	if !txn.SecurityID.Valid || !txn.Shares.Valid {
		return fmt.Errorf("reverseTransferShares: missing security/shares on txn %s", txn.ID)
	}
	acct, err := s.getInvestmentAccount(txn.AccountID)
	if err != nil {
		return fmt.Errorf("reverseTransferShares: %w", err)
	}
	replayed, err := s.replaysAverageCost(acct, txn.SecurityID.ID)
	if err != nil {
		return fmt.Errorf("reverseTransferShares: %w", err)
	}
	if replayed {
		return s.refuseRowBeforeReplayedAction(txn)
	}
	if !acct.TrackLots {
		if err := s.refuseStepBeforeAction(txn); err != nil {
			return err
		}
	}

	if txn.TotalAmount.IsNegative() {
		// Source side. A lot-tracked source restores the lots its junctions
		// name, as a sell does.
		if acct.TrackLots {
			return s.reverseShareRemoval(txn)
		}
		return s.restoreTransferredOutShares(txn)
	}

	// Destination side: behaves like a buy/reinvest.
	if txn.PricePerShare.Valid {
		return s.reverseShareAddition(txn)
	}
	// A transfer-in leg keeps no per-share price; its total is its cost.
	if acct.TrackLots {
		if err := s.refuseLotRowBeforeAction(txn); err != nil {
			return err
		}
		// Lot-tracked dest: delete every lot that this transfer created. A
		// lot-to-lot transfer creates one lot for each source lot it moved.
		// Check all of them before deleting any, so that a refusal deletes
		// nothing.
		lots, err := s.lotRepo.ListBySourceTransaction(txn.ID)
		if err != nil {
			return fmt.Errorf("reverseTransferShares: %w", err)
		}
		for _, lot := range lots {
			if lot.Shares.Cmp(lot.OriginalShares) != 0 {
				return fmt.Errorf("cannot edit transfer-in: lot %s has already been sold against", lot.ID)
			}
		}
		for _, lot := range lots {
			if err := s.lotRepo.Delete(lot.ID); err != nil {
				return fmt.Errorf("reverseTransferShares: %w", err)
			}
		}
		return nil
	}
	// Non-lot-tracked dest: the leg's total is the cost the shares added.
	return s.removeAddedShares(txn, txn.TotalAmount)
}

// restoreTransferredOutShares undoes the source leg of a share transfer on an
// account that does not track lots and that no replay can rebuild, by adding
// back the cost basis the leg carries (its negated
// total). reverseShareRemoval keeps the current average, which is zero when
// the transfer emptied the position and its row was deleted.
func (s *Service) restoreTransferredOutShares(txn *Transaction) error {
	if !txn.Shares.Quantity.IsPositive() {
		return fmt.Errorf("reverseTransferShares: non-positive shares on txn %s", txn.ID)
	}
	pos, err := s.positionRepo.GetByAccountAndSecurity(txn.AccountID, txn.SecurityID.ID)
	if err != nil {
		return fmt.Errorf("reverseTransferShares: %w", err)
	}
	totalCost := pos.CostBasis().Add(txn.TotalAmount.Neg())
	pos.Shares = pos.Shares.Add(txn.Shares.Quantity)
	pos.AverageCostPerShare = types.NewMoneyFromDecimal(totalCost.Decimal().Div(pos.Shares.Decimal()))
	pos.Touch()
	if err := s.positionRepo.CreateOrUpdate(pos); err != nil {
		return fmt.Errorf("reverseTransferShares: %w", err)
	}
	return nil
}

// loadEditable returns the row that an edit of one row replaces. It refuses a
// row that such an edit cannot replace: a row of a closed account (it is
// frozen), a leg of a transfer, an exchange row of a corporate action, and a
// reconciled row. It writes nothing.
func (s *Service) loadEditable(oldID types.ID) (*Transaction, error) {
	old, err := s.repo.GetByID(oldID)
	if err != nil {
		return nil, fmt.Errorf("failed to load transaction for edit: %w", err)
	}
	if err := s.ensureAccountOpen(old.AccountID); err != nil {
		return nil, err
	}
	if err := refuseTransferLeg(old); err != nil {
		return nil, err
	}
	if old.Type == TransactionTypeExchange {
		return nil, &IsExchangeRowError{ID: old.ID.String()}
	}
	if err := refuseReconciled(old); err != nil {
		return nil, err
	}
	return old, nil
}

// loadAndReverseForEdit loads the row that an edit replaces (loadEditable),
// reverses its position/lot effects, and deletes the record. On any failure it
// leaves the original state intact and returns the error. An average-cost
// position that a replay can rebuild is not reversed: the edit replays it
// after it wrote the new row.
func (s *Service) loadAndReverseForEdit(oldID types.ID) (*Transaction, error) {
	old, err := s.loadEditable(oldID)
	if err != nil {
		return nil, err
	}
	if err := s.reverseTxnEffects(old); err != nil {
		return nil, err
	}
	if err := s.repo.Delete(oldID); err != nil {
		return nil, fmt.Errorf("failed to delete transaction for edit: %w", err)
	}
	return old, nil
}

// refuseReconciled blocks a change or a delete of a reconciled row: a
// reconciliation matched it to a statement.
func refuseReconciled(t *Transaction) error {
	if t.IsReconciled() {
		return &ReconciledRowError{ID: t.ID.String()}
	}
	return nil
}

// refuseTransferLeg blocks a single-row edit of a transfer leg. The edit
// deletes one row and creates one row, so on a leg it would leave the other
// leg without its pair. transfer.Service edits a cash pair and
// UpdateTransferShares edits a share pair.
func refuseTransferLeg(old *Transaction) error {
	if !old.TransferID.Valid {
		return nil
	}
	if old.Type == TransactionTypeTransferCash {
		return &IsCashTransferLegError{ID: old.ID.String(), TransferID: old.TransferID.ID.String()}
	}
	return &IsShareTransferLegError{ID: old.ID.String(), TransferID: old.TransferID.ID.String()}
}
