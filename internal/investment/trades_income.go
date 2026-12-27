package investment

import (
	"fmt"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/types"
)

// Trades driven by income rather than by an order: a dividend reinvested into new
// shares, and shares liquidated to pay a fee.
//
// Both mirror the trades.go split — a lot-tracked path and a position-only path
// behind one entry point.

// ReinvestDividend creates a reinvest dividend transaction that adds shares without cash movement.
// For non-lot-tracking accounts, it updates the aggregate position.
// For lot-tracking accounts, it creates a new lot.
// At least shares + one of (totalAmount, pricePerShare) must be provided.
func (s *Service) ReinvestDividend(
	accountID types.ID,
	securityID types.ID,
	date types.Date,
	shares types.Quantity,
	totalAmount *types.Money,
	pricePerShare *types.Money,
	memo string,
) (*Transaction, error) {
	return s.reinvestDividend(accountID, securityID, date, shares, totalAmount, pricePerShare, memo, types.Now())
}

// reinvestDividend is ReinvestDividend with the row's place in the ledger; see
// buy.
func (s *Service) reinvestDividend(
	accountID types.ID,
	securityID types.ID,
	date types.Date,
	shares types.Quantity,
	totalAmount *types.Money,
	pricePerShare *types.Money,
	memo string,
	placedAt types.Timestamp,
) (*Transaction, error) {
	acct, err := s.getInvestmentAccount(accountID)
	if err != nil {
		return nil, err
	}
	if acct.IsClosed() {
		return nil, &account.AccountClosedError{ID: accountID.String()}
	}

	// Heal in its own committed tx before the trade tx; a bound service skips it.
	if err := s.healInOwnTx(accountID, securityID); err != nil {
		return nil, err
	}
	if s.tx == nil {
		return inOwnTx(s, func(b *Service) (*Transaction, error) {
			return b.reinvestDividend(accountID, securityID, date, shares, totalAmount, pricePerShare, memo, placedAt)
		})
	}

	// Smart compute missing fields (no commission for reinvest)
	computed, err := SmartCompute(BuySide, shares, totalAmount, pricePerShare, types.ZeroMoney)
	if err != nil {
		return nil, fmt.Errorf("failed to compute reinvest dividend fields: %w", err)
	}
	if err := checkStorableCost(shares, computed); err != nil {
		return nil, err
	}

	// Create transaction — no cash movement, so TotalAmount stored as positive for record-keeping
	txn := NewTransactionWithSecurity(accountID, date, TransactionTypeReinvestDividend, computed.TotalAmount, securityID, shares)
	txn.CreatedAt = placedAt
	txn.SetPricePerShare(computed.PricePerShare)
	if memo != "" {
		txn.SetMemo(memo)
	}

	if err := s.validateTransaction(txn); err != nil {
		return nil, err
	}

	// Persist the row and the lot/position atomically, and move the basis of a
	// later share transfer with the average (keepSentBases).
	if err := s.keepSentBases([][2]types.ID{{accountID, securityID}}, func() error {
		if err := s.repo.Create(txn); err != nil {
			return fmt.Errorf("failed to create reinvest dividend transaction: %w", err)
		}

		// Update position or create lot based on account tracking mode
		if acct.TrackLots {
			lot := NewLot(accountID, securityID, shares, computed.PricePerShare, date, txn.ID)
			if err := s.lotRepo.Create(&lot); err != nil {
				return fmt.Errorf("failed to create lot: %w", err)
			}
			return nil
		}
		return s.addToPosition(acct, txn, computed.PricePerShare)
	}); err != nil {
		return nil, err
	}

	// Reinvested dividends do NOT auto-create a price (see CreatesAutoPrice):
	// their per-share value is total_amount÷rounded-shares, unreliable for tiny
	// income events. The security is priced from buys/sells instead.
	return txn, nil
}

// FeeLiquidation creates a fee-via-liquidation transaction that sells shares to cover a fee.
// There is no net cash effect — the shares are sold and the proceeds pay the fee.
// For non-lot-tracking accounts, it reduces the aggregate position.
// For lot-tracking accounts, lotAllocations specifies which lots to sell from.
// At least shares + one of (totalAmount, pricePerShare) must be provided.
func (s *Service) FeeLiquidation(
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
	return s.feeLiquidation(accountID, securityID, date, shares, totalAmount, pricePerShare, commission, memo, lotAllocations, nil, types.Now())
}

// feeLiquidation is FeeLiquidation with the row's place in the ledger; see
// buy. taken is what the old row of an edit took from its lots (lotsOrFIFO),
// nil for a new row.
func (s *Service) feeLiquidation(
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
	acct, err := s.getInvestmentAccount(accountID)
	if err != nil {
		return nil, err
	}
	if acct.IsClosed() {
		return nil, &account.AccountClosedError{ID: accountID.String()}
	}

	// Heal in its own committed tx before the trade tx; a bound service skips it.
	if err := s.healInOwnTx(accountID, securityID); err != nil {
		return nil, err
	}
	if s.tx == nil {
		return inOwnTx(s, func(b *Service) (*Transaction, error) {
			return b.feeLiquidation(accountID, securityID, date, shares, totalAmount, pricePerShare, commission, memo, lotAllocations, taken, placedAt)
		})
	}

	// Smart compute missing fields
	computed, err := SmartCompute(SellSide, shares, totalAmount, pricePerShare, commission)
	if err != nil {
		return nil, fmt.Errorf("failed to compute fee liquidation fields: %w", err)
	}
	shares = roundShares(shares) // what the row and its lots store

	// Create transaction — TotalAmount stored as positive for record-keeping (no cash effect)
	txn := NewTransactionWithSecurity(accountID, date, TransactionTypeFeeLiquidation, computed.TotalAmount, securityID, shares)
	txn.CreatedAt = placedAt
	txn.SetPricePerShare(computed.PricePerShare)
	if !commission.IsZero() {
		txn.SetCommission(commission)
	}
	if memo != "" {
		txn.SetMemo(memo)
	}

	if err := s.validateTransaction(txn); err != nil {
		return nil, err
	}

	// On a lot-tracked account with no explicit allocation, take the shares
	// FIFO from the lots that are open on the date, or keep the lots of the
	// old row of an edit (lotsOrFIFO), as a sell and a share transfer do. An
	// edit reverses the old row before it comes here, so it allocates against
	// the post-reverse lots.
	if lotAllocations, err = s.lotsOrFIFO(TransactionTypeFeeLiquidation, acct, securityID, date, shares, lotAllocations, taken); err != nil {
		return nil, err
	}

	// Persist the row and the lot/position changes atomically, and move the
	// basis of a later share transfer with the average (keepSentBases).
	if err := s.keepSentBases([][2]types.ID{{accountID, securityID}}, func() error {
		if acct.TrackLots {
			return s.removeFromLots(txn, lotAllocations)
		}
		return s.removeFromPosition(acct, txn)
	}); err != nil {
		return nil, err
	}

	// Fee liquidations do NOT auto-create a price (see CreatesAutoPrice): the
	// per-share value is total_amount÷rounded-shares, unreliable for tiny fees.
	// The security is priced from buys/sells instead.
	return txn, nil
}
