package investment

import (
	"context"
	"errors"
	"fmt"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/types"
)

// Buying and selling shares.
//
// Sell has two shapes behind one entry point: a lot-tracked account allocates the
// sale across tax lots FIFO, a position-only account adjusts a single running
// position. Which one runs is a property of the account, not of the caller.

// Buy creates a buy transaction that purchases shares of a security.
// For non-lot-tracking accounts, it updates the aggregate position.
// For lot-tracking accounts, it creates a new lot.
// At least shares + one of (totalAmount, pricePerShare) must be provided.
func (s *Service) Buy(ctx context.Context,
	accountID types.ID,
	securityID types.ID,
	date types.Date,
	shares types.Quantity,
	totalAmount *types.Money,
	pricePerShare *types.Money,
	commission types.Money,
	memo string,
) (*Transaction, error) {
	return s.buy(ctx, accountID, securityID, date, shares, totalAmount, pricePerShare, commission, memo, types.Now())
}

// buy is Buy with the row's CreatedAt, which orders it among the additions of
// its date in the ledger order (sortLedger). A new buy goes after the
// additions already on its date and before every removal on it; an edit that
// keeps the date keeps the buy's place.
func (s *Service) buy(ctx context.Context,
	accountID types.ID,
	securityID types.ID,
	date types.Date,
	shares types.Quantity,
	totalAmount *types.Money,
	pricePerShare *types.Money,
	commission types.Money,
	memo string,
	placedAt types.Timestamp,
) (*Transaction, error) {
	acct, err := s.getInvestmentAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if acct.IsClosed() {
		return nil, &account.AccountClosedError{ID: accountID.String()}
	}

	// Heal any stale stored position/lot state for this (account, security)
	// before we read it (no-op when corporate actions are present). The heal
	// commits in its own tx before the trade tx; a bound service skips it.
	if err := s.healInOwnTx(ctx, accountID, securityID); err != nil {
		return nil, err
	}
	if s.tx == nil {
		return inOwnTx(ctx, s, func(b *Service) (*Transaction, error) {
			return b.buy(ctx, accountID, securityID, date, shares, totalAmount, pricePerShare, commission, memo, placedAt)
		})
	}

	// Smart compute missing fields
	computed, err := SmartCompute(BuySide, shares, totalAmount, pricePerShare, commission)
	if err != nil {
		return nil, fmt.Errorf("failed to compute buy fields: %w", err)
	}
	if err := checkStorableCost(shares, computed); err != nil {
		return nil, err
	}

	// Cash balance is allowed to go negative — bank statements often list
	// the day's sales after the day's buys, and we shouldn't require the
	// user to reorder same-date entries to get past a transient shortfall.

	// Create transaction with negative total (buy deducts cash)
	negTotal := computed.TotalAmount.Neg()
	txn := NewTransactionWithSecurity(accountID, date, TransactionTypeBuy, negTotal, securityID, shares)
	txn.CreatedAt = placedAt
	txn.SetPricePerShare(computed.PricePerShare)
	if !commission.IsZero() {
		txn.SetCommission(commission)
	}
	if memo != "" {
		txn.SetMemo(memo)
	}

	if err := s.validateTransaction(ctx, txn); err != nil {
		return nil, err
	}

	// Persist the row, the lot/position, and the auto-price atomically: a buy
	// either fully lands or not at all (no orphan transaction on a lot failure).
	// A back-dated buy moves the average that a later share transfer sent
	// shares at: keepSentBases moves the transfer's basis with it.
	if err := s.keepSentBases(ctx, [][2]types.ID{{accountID, securityID}}, func() error {
		if err := s.repo.Create(ctx, txn); err != nil {
			return fmt.Errorf("failed to create buy transaction: %w", err)
		}

		// Update position or create lot based on account tracking mode
		if acct.TrackLots {
			lot := NewLot(accountID, securityID, shares, computed.PricePerShare, date, txn.ID)
			if err := s.lotRepo.Create(ctx, &lot); err != nil {
				return fmt.Errorf("failed to create lot: %w", err)
			}
		} else if err := s.addToPosition(ctx, acct, txn, computed.PricePerShare); err != nil {
			return err
		}

		// Auto-create price record from transaction
		return s.autoCreatePrice(ctx, securityID, date, computed.PricePerShare)
	}); err != nil {
		return nil, err
	}

	return txn, nil
}

// SellLotAllocation specifies how many shares to sell from a specific lot.
type SellLotAllocation struct {
	LotID  types.ID
	Shares types.Quantity
}

// Sell creates a sell transaction that sells shares of a security.
// For non-lot-tracking accounts, it reduces the aggregate position.
// For lot-tracking accounts, lotAllocations specifies which lots to sell from.
// At least shares + one of (totalAmount, pricePerShare) must be provided.
func (s *Service) Sell(ctx context.Context,
	accountID types.ID,
	securityID types.ID,
	date types.Date,
	shares types.Quantity,
	totalAmount *types.Money,
	pricePerShare *types.Money,
	commission types.Money,
	memo string,
	lotAllocations []SellLotAllocation,
) (*Transaction, error) {
	return s.sell(ctx, accountID, securityID, date, shares, totalAmount, pricePerShare, commission, memo, lotAllocations, nil, types.Now())
}

// sell is Sell with the row's place in the ledger; see buy. taken is what
// the old row of an edit took from its lots (lotsOrFIFO), nil for a new row.
func (s *Service) sell(ctx context.Context,
	accountID types.ID,
	securityID types.ID,
	date types.Date,
	shares types.Quantity,
	totalAmount *types.Money,
	pricePerShare *types.Money,
	commission types.Money,
	memo string,
	lotAllocations, taken []SellLotAllocation,
	placedAt types.Timestamp,
) (*Transaction, error) {
	acct, err := s.getInvestmentAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if acct.IsClosed() {
		return nil, &account.AccountClosedError{ID: accountID.String()}
	}

	// Heal any stale stored position/lot state before validating. The heal
	// commits in its own tx before the trade tx; a bound service skips it.
	if err := s.healInOwnTx(ctx, accountID, securityID); err != nil {
		return nil, err
	}
	if s.tx == nil {
		return inOwnTx(ctx, s, func(b *Service) (*Transaction, error) {
			return b.sell(ctx, accountID, securityID, date, shares, totalAmount, pricePerShare, commission, memo, lotAllocations, taken, placedAt)
		})
	}

	// Smart compute missing fields
	computed, err := SmartCompute(SellSide, shares, totalAmount, pricePerShare, commission)
	if err != nil {
		return nil, fmt.Errorf("failed to compute sell fields: %w", err)
	}
	shares = roundShares(shares) // what the row and its lots store

	// Create transaction with positive total (sell adds cash)
	txn := NewTransactionWithSecurity(accountID, date, TransactionTypeSell, computed.TotalAmount, securityID, shares)
	txn.CreatedAt = placedAt
	txn.SetPricePerShare(computed.PricePerShare)
	if !commission.IsZero() {
		txn.SetCommission(commission)
	}
	if memo != "" {
		txn.SetMemo(memo)
	}

	if err := s.validateTransaction(ctx, txn); err != nil {
		return nil, err
	}
	if lotAllocations, err = s.lotsOrFIFO(ctx, TransactionTypeSell, acct, securityID, date, shares, lotAllocations, taken); err != nil {
		return nil, err
	}

	// Persist the row, the lot/position changes, and the auto-price atomically.
	// A sell that empties the position before a later buy moves the average
	// that a share transfer after both sent shares at (keepSentBases).
	if err := s.keepSentBases(ctx, [][2]types.ID{{accountID, securityID}}, func() error {
		if acct.TrackLots {
			if err := s.removeFromLots(ctx, txn, lotAllocations); err != nil {
				return err
			}
		} else if err := s.removeFromPosition(ctx, acct, txn); err != nil {
			return err
		}

		// Auto-create price record from transaction
		return s.autoCreatePrice(ctx, securityID, date, computed.PricePerShare)
	}); err != nil {
		return nil, err
	}

	return txn, nil
}

// addToPosition applies a new buy or reinvest, whose row is written, to an
// account that does not track lots. A position that a replay can rebuild is
// replayed with the new row, because a back-dated row changes the average
// that later sells take out. A position that no replay rebuilds (its rows do
// not agree with a merger or spin-off of the security, replayGate) keeps its
// stored position, and the shares are added to it.
func (s *Service) addToPosition(ctx context.Context, acct *account.Account, txn *Transaction, price types.Money) error {
	securityID := txn.SecurityID.ID
	replayed, err := s.replayToPosition(ctx, acct, securityID)
	if err != nil || replayed {
		return err
	}
	pos, err := s.positionRepo.GetByAccountAndSecurity(ctx, acct.ID, securityID)
	if err != nil {
		return fmt.Errorf("failed to get position: %w", err)
	}
	if err := pos.AddShares(txn.Shares.Quantity, price); err != nil {
		return fmt.Errorf("failed to update position: %w", err)
	}
	if err := s.positionRepo.CreateOrUpdate(ctx, pos); err != nil {
		return fmt.Errorf("failed to save position: %w", err)
	}
	return nil
}

// removeFromPosition writes a new sell or fee liquidation and applies it to an
// account that does not track lots. The account must hold the shares at the
// row's place in the ledger, not only today. A position that a replay can
// rebuild is then replayed, which refuses the row if a later row that removes
// shares no longer has them. A position that no replay rebuilds keeps its
// stored position, and the shares are taken from it.
func (s *Service) removeFromPosition(ctx context.Context, acct *account.Account, txn *Transaction) error {
	securityID := txn.SecurityID.ID
	shares := txn.Shares.Quantity
	place := placeOf(txn)
	held, replayed, err := s.replayedPosition(ctx, acct, securityID, &place)
	if err != nil {
		return fmt.Errorf("failed to replay position: %w", err)
	}
	if !replayed {
		// No replay rebuilds it: the stored position is all there is.
		if held, err = s.positionRepo.GetByAccountAndSecurity(ctx, acct.ID, securityID); err != nil {
			return fmt.Errorf("failed to get position: %w", err)
		}
	}
	if held.Shares.Cmp(shares) < 0 {
		return &InsufficientSharesError{
			SecurityID: securityID.String(),
			Available:  held.Shares,
			Requested:  shares,
		}
	}

	if err := s.repo.Create(ctx, txn); err != nil {
		return fmt.Errorf("failed to create %s transaction: %w", txn.Type, err)
	}
	if replayed {
		return s.replayKept(ctx, acct, securityID)
	}

	if err := held.RemoveShares(shares); err != nil {
		return fmt.Errorf("failed to update position: %w", err)
	}
	if held.Shares.IsZero() {
		if err := s.positionRepo.Delete(ctx, acct.ID, securityID); err != nil {
			return fmt.Errorf("failed to delete zero position: %w", err)
		}
		return nil
	}
	if err := s.positionRepo.CreateOrUpdate(ctx, held); err != nil {
		return fmt.Errorf("failed to save position: %w", err)
	}
	return nil
}

// validateAndConsumeLots writes a row that takes shares out of a lot-tracking
// account: a sell, a fee liquidation or the sending leg of a share transfer.
// It checks the allocations (allocatedLots), writes the row with write, and
// takes the shares of each allocation out of its lot. A refused allocation
// writes nothing. It must run on a service bound to the row's transaction.
func (s *Service) validateAndConsumeLots(ctx context.Context, row *Transaction, lotAllocations []SellLotAllocation, write func() error) error {
	lots, err := s.allocatedLots(ctx, row.Type, row.AccountID, row.SecurityID.ID, row.Date, row.Shares.Quantity, lotAllocations)
	if err != nil {
		return err
	}
	if err := write(); err != nil {
		return err
	}
	for i, alloc := range lotAllocations {
		if err := consumeLot(ctx, s.lotRepo, s.transactionLotRepo, row.ID, lots[i], alloc.Shares); err != nil {
			return err
		}
	}
	return nil
}

// removeFromLots writes a new sell or fee liquidation and takes its shares
// from the lots of an account that tracks lots.
func (s *Service) removeFromLots(ctx context.Context, txn *Transaction, lotAllocations []SellLotAllocation) error {
	return s.validateAndConsumeLots(ctx, txn, lotAllocations, func() error {
		if err := s.repo.Create(ctx, txn); err != nil {
			return fmt.Errorf("failed to create %s transaction: %w", txn.Type, err)
		}
		return nil
	})
}

// consumeLot takes shares out of the lot for the row rowID, and records them
// and the cost they left at in a junction.
func consumeLot(ctx context.Context, lotRepo *LotRepository, junctionRepo *TransactionLotRepository, rowID types.ID, lot *Lot, shares types.Quantity) error {
	if err := lot.Reduce(shares); err != nil {
		return fmt.Errorf("failed to reduce lot %s: %w", lot.ID, err)
	}
	if err := lotRepo.Update(ctx, lot); err != nil {
		return fmt.Errorf("failed to update lot %s: %w", lot.ID, err)
	}
	tl := NewTransactionLot(rowID, lot.ID, shares, lot.CostPerShare)
	if err := junctionRepo.Create(ctx, &tl); err != nil {
		return fmt.Errorf("failed to create transaction lot: %w", err)
	}
	return nil
}

// allocatedLots checks the lot allocations of a row that takes shares out of a
// lot-tracking account (a sell, a fee liquidation or a share transfer) and
// returns the lot of each allocation, in allocation order. Each allocation
// must be for a positive number of shares, name a lot that no other
// allocation names and that was open on date, and fit in that lot's open
// shares; together they must total shares. A lot named twice was checked once for each allocation
// against all its shares, so two allocations could take more shares than the
// lot held (HIGH-12). A caller that names no lot gets lots from lotsOrFIFO
// first.
func (s *Service) allocatedLots(ctx context.Context, txnType TransactionType, accountID, securityID types.ID, date types.Date, shares types.Quantity, lotAllocations []SellLotAllocation) ([]*Lot, error) {
	if err := refuseLotSaleBeforeAction(ctx, s.corporateActionRepo, txnType, securityID, date); err != nil {
		return nil, err
	}

	totalAllocated := types.ZeroQuantity
	named := make(map[types.ID]bool, len(lotAllocations))
	for _, alloc := range lotAllocations {
		if !alloc.Shares.IsPositive() {
			return nil, fmt.Errorf("lot %s allocation must be positive, got %s", alloc.LotID, alloc.Shares)
		}
		if named[alloc.LotID] {
			return nil, &DuplicateLotAllocationError{LotID: alloc.LotID.String()}
		}
		named[alloc.LotID] = true
		totalAllocated = totalAllocated.Add(alloc.Shares)
	}
	if totalAllocated.Cmp(shares) != 0 {
		return nil, &LotAllocationMismatchError{
			Expected: shares,
			Actual:   totalAllocated,
		}
	}

	lots := make([]*Lot, len(lotAllocations))
	for i, alloc := range lotAllocations {
		lot, err := s.lotRepo.GetByID(ctx, alloc.LotID)
		if err != nil {
			return nil, lotLookupError(alloc.LotID, err)
		}
		if lot.AccountID != accountID {
			return nil, &LotWrongAccountError{
				LotID:     alloc.LotID.String(),
				AccountID: accountID.String(),
			}
		}
		if lot.SecurityID != securityID {
			return nil, fmt.Errorf("lot %s is for a different security", alloc.LotID)
		}
		if lot.Closed {
			return nil, fmt.Errorf("lot %s is closed", alloc.LotID)
		}
		opened, err := s.lotOpenedOn(ctx, lot)
		if err != nil {
			return nil, err
		}
		if date.Before(opened) {
			return nil, &LotOpenedLaterError{LotID: alloc.LotID.String(), TxnType: txnType, Date: date, Opened: opened}
		}
		if lot.Shares.Cmp(alloc.Shares) < 0 {
			return nil, &LotInsufficientSharesError{
				LotID:     alloc.LotID.String(),
				Available: lot.Shares,
				Requested: alloc.Shares,
			}
		}
		lots[i] = lot
	}
	return lots, nil
}

// lotOpenedOn returns the first date on which the account can give up shares of
// the lot: the date of the row that opened it, or its purchase date when that
// is later. The row's date is later for a lot that a transfer opened, which
// keeps the purchase date it had in the other account. LotRepository.ListOpenOn
// has the same rule.
func (s *Service) lotOpenedOn(ctx context.Context, lot *Lot) (types.Date, error) {
	source, err := s.repo.GetByID(ctx, lot.SourceTransactionID)
	if _, missing := errors.AsType[*dberrors.NotFoundError](err); missing {
		return lot.PurchaseDate, nil
	}
	if err != nil {
		return types.Date{}, fmt.Errorf("failed to read the row that opened lot %s: %w", lot.ID, err)
	}
	if source.Date.Before(lot.PurchaseDate) {
		return lot.PurchaseDate, nil
	}
	return source.Date, nil
}

// fifoLotAllocations consumes `shares` across the given open lots oldest-first
// (the caller passes them in purchase-date order, which is FIFO) and returns
// the per-lot allocations. lotsOrFIFO uses it to allocate a sell, a fee
// liquidation or a share transfer for which the caller names no lot. It
// returns an *InsufficientSharesError when the open lots don't cover `shares`.
func fifoLotAllocations(securityID types.ID, openLots []*Lot, shares types.Quantity) ([]SellLotAllocation, error) {
	var allocations []SellLotAllocation
	remaining := shares
	for _, lot := range openLots {
		if !remaining.IsPositive() {
			break
		}
		take := lot.Shares
		if take.Cmp(remaining) > 0 {
			take = remaining
		}
		allocations = append(allocations, SellLotAllocation{LotID: lot.ID, Shares: take})
		remaining = remaining.Sub(take)
	}
	if remaining.IsPositive() {
		return nil, &InsufficientSharesError{
			SecurityID: securityID.String(),
			Available:  shares.Sub(remaining),
			Requested:  shares,
		}
	}
	return allocations, nil
}
