package investment

import (
	"fmt"

	"github.com/alpacahq/alpacadecimal"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/types"
)

// Moving shares between two investment accounts, in kind.
//
// One method, because the operation is one atomic story: remove from the source
// (by lot or by position), add to the destination preserving cost basis, and
// leave both sides consistent or neither.

// ShareTransferResult contains both sides of a share transfer between two investment accounts.
type ShareTransferResult struct {
	SourceTransaction      *Transaction
	DestinationTransaction *Transaction
	TransferID             types.ID
}

// TransferShares transfers shares of a security between two investment accounts.
// The source position is reduced and the destination position is increased with the same cost basis.
// No cash movement occurs in either account.
// Both accounts must be investment accounts, must be different, and must keep
// one currency (*account.CurrencyMismatchError): the cost basis moves as one
// amount.
// For lot-tracking source accounts, lotAllocations specifies which lots to transfer from;
// for other source accounts it must be empty.
// For lot-tracking destination accounts, new lots are created preserving original purchase_date and cost_per_share.
// A source that does not track lots has neither, so the destination gets one lot at the
// source's average cost, dated the transfer.
func (s *Service) TransferShares(
	sourceAccountID, destAccountID types.ID,
	securityID types.ID,
	date types.Date,
	shares types.Quantity,
	memo string,
	lotAllocations []SellLotAllocation,
) (*ShareTransferResult, error) {
	return s.transferShares(sourceAccountID, destAccountID, securityID, date, shares, memo, lotAllocations, nil, types.Now(), nil, nil)
}

// transferShares is TransferShares with the legs' CreatedAt, which orders each
// leg among the rows of its kind on its date in the ledger order (sortLedger).
// The sending leg goes after the additions of its date. A new transfer goes
// after the rows of its kind already on its date; an edit that keeps the date
// keeps the transfer's place. An edit passes the receiving leg that it
// replaces and the lot that leg opened (replaced, replacedLot), so the new lot
// keeps their units (carrySplits), and what its sending leg took from its lots
// (taken, lotsOrFIFO); a new transfer passes nil for each.
func (s *Service) transferShares(
	sourceAccountID, destAccountID types.ID,
	securityID types.ID,
	date types.Date,
	shares types.Quantity,
	memo string,
	lotAllocations, taken []SellLotAllocation,
	placedAt types.Timestamp,
	replaced *Transaction,
	replacedLot *Lot,
) (*ShareTransferResult, error) {
	if !shares.IsPositive() {
		return nil, fmt.Errorf("shares must be positive, got %s", shares)
	}

	// Validate both accounts are investment accounts
	srcAcct, err := s.getInvestmentAccount(sourceAccountID)
	if err != nil {
		return nil, err
	}

	dstAcct, err := s.getInvestmentAccount(destAccountID)
	if err != nil {
		return nil, err
	}

	// A share transfer is frozen if either leg is a closed account.
	if srcAcct.IsClosed() {
		return nil, &account.AccountClosedError{ID: sourceAccountID.String()}
	}
	if dstAcct.IsClosed() {
		return nil, &account.AccountClosedError{ID: destAccountID.String()}
	}

	// Reject same account
	if sourceAccountID == destAccountID {
		return nil, fmt.Errorf("cannot transfer shares between the same account")
	}

	// The cost basis moves with the shares, as one amount in both accounts.
	// Between two currencies that gave the destination a basis in the
	// source's currency, at a rate of 1 that nobody gave.
	if err := account.CheckTransferCurrency(srcAcct, dstAcct); err != nil {
		return nil, err
	}

	// The legs are checked (validateTransaction) only once the cost basis is
	// known, after the lots or the position are read. Check their date here,
	// so that a date before an account opened is not hidden by an error of
	// the shares that the source has on that date (HIGH-42, from the PR
	// review).
	for _, acct := range []*account.Account{srcAcct, dstAcct} {
		if err := acct.ValidateTransactionDate(date); err != nil {
			return nil, err
		}
	}

	// A sending leg that a recorded merger or spin-off cannot be given to is
	// refused before its lots and position are read: those of a merged source
	// are closed, and their error would not say why (HIGH-50).
	// validateTransaction checks each leg again before anything is written.
	if err := s.refuseRowBlocked(TransactionTypeTransferShares, sourceAccountID, securityID, date, true); err != nil {
		return nil, err
	}

	// The heals commit on their own, so they run after the account checks: a
	// refused transfer writes nothing.
	if err := s.healInOwnTx(sourceAccountID, securityID); err != nil {
		return nil, err
	}
	if err := s.healInOwnTx(destAccountID, securityID); err != nil {
		return nil, err
	}

	// Determine cost basis based on source account type
	var totalCostBasis types.Money
	var costPerShare types.Money
	var srcLots []*Lot
	// srcReplayed and dstReplayed mark the average-cost sides a replay of the
	// ledger rebuilds after the write; only the others are updated in steps.
	var srcReplayed, dstReplayed bool

	if srcAcct.TrackLots {
		// Lot-tracking source: with no lot named, take the shares FIFO from
		// the lots open on the date, or keep the lots of the old sending leg
		// of an edit (lotsOrFIFO); then validate the lot allocations before
		// any persistence.
		if lotAllocations, err = s.lotsOrFIFO(TransactionTypeTransferShares, srcAcct, securityID, date, shares, lotAllocations, taken); err != nil {
			return nil, err
		}
		srcLots, err = s.allocatedLots(TransactionTypeTransferShares, sourceAccountID, securityID, date, shares, lotAllocations)
		if err != nil {
			return nil, err
		}
		totalCostBasis = types.ZeroMoney
		for i, lot := range srcLots {
			totalCostBasis = totalCostBasis.Add(lot.CostPerShare.Mul(lotAllocations[i].Shares.Decimal()))
		}
	} else {
		// Non-lot-tracking source: it has no lots to allocate from, so an
		// allocation names a lot this transfer cannot reduce.
		if len(lotAllocations) > 0 {
			return nil, fmt.Errorf("lot allocations given, but source account %q does not track lots", srcAcct.Name)
		}

		// The shares leave at the average cost at the transfer's place in the
		// ledger, which is what a replay gives them: a later buy must not move
		// a back-dated transfer's basis.
		srcPos, ok, err := s.replayedPosition(srcAcct, securityID, &ledgerPlace{Date: date, Removes: true, CreatedAt: placedAt})
		if err != nil {
			return nil, fmt.Errorf("failed to replay source position: %w", err)
		}
		srcReplayed = ok
		if !ok {
			// No replay rebuilds it: the stored position is all there is.
			srcPos, err = s.positionRepo.GetByAccountAndSecurity(sourceAccountID, securityID)
			if err != nil {
				return nil, fmt.Errorf("failed to get source position: %w", err)
			}
		}

		if srcPos.Shares.Cmp(shares) < 0 {
			return nil, &InsufficientSharesError{
				SecurityID: securityID.String(),
				Available:  srcPos.Shares,
				Requested:  shares,
			}
		}

		// investment_positions keeps average cost at types.PerSharePlaces; a
		// replay does not round, so round as the stored position would.
		costPerShare = types.NewMoneyFromDecimal(srcPos.AverageCostPerShare.Decimal().Round(types.PerSharePlaces))
		totalCostBasis = costPerShare.Mul(shares.Decimal())
	}

	// The legs keep their totals at 4 places, and the sign of the total is the
	// only record of a leg's direction.
	if totalCostBasis.Decimal().Round(amountPlaces).Sign() <= 0 {
		return nil, &ZeroBasisShareTransferError{SecurityID: securityID.String(), Shares: shares}
	}

	if !dstAcct.TrackLots {
		if _, dstReplayed, err = s.replayGate(dstAcct, securityID); err != nil {
			return nil, fmt.Errorf("failed to check destination replay: %w", err)
		}
	}

	transferID := types.NewID()

	// Create source transaction (negative total — shares leaving)
	negTotal := totalCostBasis.Neg()
	srcTxn := NewTransactionWithSecurity(sourceAccountID, date, TransactionTypeTransferShares, negTotal, securityID, shares)
	srcTxn.SetTransfer(transferID, destAccountID)
	srcTxn.CreatedAt = placedAt
	if memo != "" {
		srcTxn.SetMemo(memo)
	}

	if err := s.validateTransaction(srcTxn); err != nil {
		return nil, err
	}

	// Create destination transaction (positive total — shares arriving)
	dstTxn := NewTransactionWithSecurity(destAccountID, date, TransactionTypeTransferShares, totalCostBasis, securityID, shares)
	dstTxn.SetTransfer(transferID, sourceAccountID)
	dstTxn.CreatedAt = placedAt
	if memo != "" {
		dstTxn.SetMemo(memo)
	}

	if err := s.validateTransaction(dstTxn); err != nil {
		return nil, err
	}

	// Persist both transactions and the lot/position changes on each side
	// atomically — either the whole transfer lands or none of it does. A
	// back-dated transfer moves the averages after it on both sides, and with
	// them the basis of later share transfers from either account
	// (keepSentBases).
	if err := s.runInTx(func(b *Service) error {
		return b.keepSentBases([][2]types.ID{{sourceAccountID, securityID}, {destAccountID, securityID}}, func() error {
			if err := b.repo.Create(srcTxn); err != nil {
				return fmt.Errorf("failed to create source transfer transaction: %w", err)
			}

			if err := b.repo.Create(dstTxn); err != nil {
				return fmt.Errorf("failed to create destination transfer transaction: %w", err)
			}

			// Update source side
			if srcAcct.TrackLots {
				// Reduce source lots and create junction records
				for i, alloc := range lotAllocations {
					lot := srcLots[i]
					if err := lot.Reduce(alloc.Shares); err != nil {
						return fmt.Errorf("failed to reduce lot: %w", err)
					}
					if err := b.lotRepo.Update(lot); err != nil {
						return fmt.Errorf("failed to update lot: %w", err)
					}

					tl := NewTransactionLot(srcTxn.ID, lot.ID, alloc.Shares, lot.CostPerShare)
					if err := b.transactionLotRepo.Create(&tl); err != nil {
						return fmt.Errorf("failed to create transaction lot: %w", err)
					}
				}
			} else if !srcReplayed {
				// Non-lot-tracking source no replay can rebuild: reduce the stored
				// position in steps.
				srcPos, err := b.positionRepo.GetByAccountAndSecurity(sourceAccountID, securityID)
				if err != nil {
					return fmt.Errorf("failed to get source position: %w", err)
				}

				if err := srcPos.RemoveShares(shares); err != nil {
					return fmt.Errorf("failed to reduce source position: %w", err)
				}

				if srcPos.Shares.IsZero() {
					if err := b.positionRepo.Delete(sourceAccountID, securityID); err != nil {
						return fmt.Errorf("failed to delete zero source position: %w", err)
					}
				} else {
					if err := b.positionRepo.CreateOrUpdate(srcPos); err != nil {
						return fmt.Errorf("failed to save source position: %w", err)
					}
				}
			}

			// Update destination side
			switch {
			case dstAcct.TrackLots && srcAcct.TrackLots:
				// Create new lots in destination preserving original purchase_date and cost_per_share
				for i, alloc := range lotAllocations {
					srcLot := srcLots[i]
					newLot := NewLot(destAccountID, securityID, alloc.Shares, srcLot.CostPerShare, srcLot.PurchaseDate, dstTxn.ID)
					if err := b.lotRepo.Create(&newLot); err != nil {
						return fmt.Errorf("failed to create destination lot: %w", err)
					}
				}
			case dstAcct.TrackLots:
				// A non-lot source keeps no per-lot purchase dates, so open one lot
				// at its average cost, dated the transfer: the lot an enable-lots
				// backfill builds from this transfer-in row. The backfill sees
				// only the row's total, at 4 places, so its cost can differ from
				// the average after the 4th place; both give the row's total.
				newLot := NewLot(destAccountID, securityID, shares, costPerShare, date, dstTxn.ID)
				if err := b.lotRepo.Create(&newLot); err != nil {
					return fmt.Errorf("failed to create destination lot: %w", err)
				}
			case !dstReplayed:
				// Non-lot-tracking destination no replay can rebuild: update the
				// stored position in steps.
				dstPos, err := b.positionRepo.GetByAccountAndSecurity(destAccountID, securityID)
				if err != nil {
					return fmt.Errorf("failed to get destination position: %w", err)
				}

				if srcAcct.TrackLots {
					// Cost per share is the weighted average from lot allocations
					reciprocal := alpacadecimal.NewFromInt(1).Div(shares.Decimal())
					costPerShare = totalCostBasis.Mul(reciprocal)
				}

				if err := dstPos.AddShares(shares, costPerShare); err != nil {
					return fmt.Errorf("failed to update destination position: %w", err)
				}

				if err := b.positionRepo.CreateOrUpdate(dstPos); err != nil {
					return fmt.Errorf("failed to save destination position: %w", err)
				}
			}

			// The replay of a source that does not track lots takes the shares
			// out in the units of the transfer's date, so the lot that the
			// transfer opened gets each split dated on or after it. An edit
			// keeps the units of the lot it replaces. A lot source cannot send
			// shares on or before a split (refuseLotSaleBeforeAction), and an
			// average-cost source that no replay rebuilds cannot either
			// (refuseRowBlockedByAction), so their lots get none.
			if err := b.carrySplits(replaced, replacedLot, dstTxn); err != nil {
				return err
			}

			// An average-cost position depends on the order of the rows, and a
			// back-dated transfer lands before later ones: replay each average-cost
			// side. Steps on the stored position would also work in the wrong
			// share units across a split dated after the transfer. A side that
			// took no step must still be replayed (replayKept).
			for _, side := range []struct {
				acct     *account.Account
				replayed bool
			}{{srcAcct, srcReplayed}, {dstAcct, dstReplayed}} {
				if side.acct.TrackLots {
					continue
				}
				if side.replayed {
					if err := b.replayKept(side.acct, securityID); err != nil {
						return err
					}
					continue
				}
				if _, err := b.replayToPosition(side.acct, securityID); err != nil {
					return err
				}
			}
			return nil
		})
	}); err != nil {
		return nil, err
	}

	return &ShareTransferResult{
		SourceTransaction:      srcTxn,
		DestinationTransaction: dstTxn,
		TransferID:             transferID,
	}, nil
}
