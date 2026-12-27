package investment

import (
	"context"
	"fmt"

	"github.com/alpacahq/alpacadecimal"
	"github.com/haskovec/tmoney/internal/types"
)

// Mergers: the source security is exchanged for the target at a fixed ratio.
//
// The ratio is target shares received per source share, the market convention
// and what both the CLI flag and the TUI field promise: a ratio of 2 turns 100
// source shares into 200 target shares. Cost basis carries over, so the cost
// per share is divided by the ratio. Lots and positions move to the target
// security. A fractional target share stays in the account; no cash-in-lieu is
// paid. The source security is hidden rather than deleted, so its history
// stays readable.

// Merger applies a merger/acquisition that converts shares of a source security
// into shares of a target security. Optionally includes cash consideration.
// All open lots and non-zero positions for the source security are exchanged.
// The source security is hidden after all positions are exchanged.
// A corporate action audit record is created.
//
// The merger applies to the shares held on its date (HIGH-17). It refuses a
// source that is the target (SameSecurityError), and a date that tmoney
// cannot give it (ActionBeforeLaterEventError, corporate_action_datescope.go):
// a row of the source after the date that adds or removes shares, a corporate
// action of the source after the date or of the target on or after it, and a
// row of the target on or after the date that removed shares from a position
// that gets target shares. With no row of the source after the date, every open
// lot and position is the holding on the date.
func (s *CorporateActionService) Merger(ctx context.Context, sourceSecurityID, targetSecurityID types.ID, mergerDate types.Date, params MergerParams) (*CorporateAction, error) {
	if errs := params.Validate(); errs.HasErrors() {
		return nil, fmt.Errorf("invalid merger parameters: %s", errs.Error())
	}

	exchangeRatio := params.ExchangeRatio.Decimal()

	// Create audit record
	paramsJSON, err := params.ToJSON()
	if err != nil {
		return nil, fmt.Errorf("failed to serialize merger params: %w", err)
	}

	ca := NewCorporateAction(ActionTypeMerger, sourceSecurityID, mergerDate, paramsJSON)
	ca.SetTargetSecurity(targetSecurityID)

	// The entire merger — exchanged lots/positions, minted exchange and cash
	// consideration rows, source-security hide, and the audit row — commits
	// atomically. Every refusal comes before the first write.
	if err := s.runInTx(ctx, func(b *CorporateActionService) error {
		if err := b.checkActionSecurities(ctx, ActionTypeMerger, sourceSecurityID, targetSecurityID); err != nil {
			return err
		}
		if err := b.refuseMergerDate(ctx, sourceSecurityID, targetSecurityID, mergerDate); err != nil {
			return err
		}
		holdings, err := b.MergerHoldings(ctx, sourceSecurityID)
		if err != nil {
			return err
		}
		if err := b.applyMerger(ctx, ca, exchangeRatio, params); err != nil {
			return err
		}
		var accounts []types.ID
		for _, h := range holdings {
			if !h.TrackLots {
				accounts = append(accounts, h.AccountID)
			}
		}
		return b.replayActionPositions(ctx, accounts, sourceSecurityID, targetSecurityID)
	}); err != nil {
		return nil, err
	}

	return ca, nil
}

// refuseMergerDate refuses a merger dated before what tmoney cannot give it
// (corporate_action_datescope.go). It writes nothing.
func (s *CorporateActionService) refuseMergerDate(ctx context.Context, sourceSecurityID, targetSecurityID types.ID, mergerDate types.Date) error {
	if err := s.refuseActionBeforeLaterAction(ctx, ActionTypeMerger, sourceSecurityID, targetSecurityID, mergerDate); err != nil {
		return err
	}
	if err := s.refuseMergerBeforeLaterRow(ctx, sourceSecurityID, mergerDate); err != nil {
		return err
	}
	holdings, err := s.MergerHoldings(ctx, sourceSecurityID)
	if err != nil {
		return err
	}
	for _, h := range holdings {
		if h.TrackLots {
			continue // the target's shares go into new lots
		}
		if err := s.refuseTargetRemovalAfter(ctx, ActionTypeMerger, mergerDate, h.AccountID, targetSecurityID); err != nil {
			return err
		}
	}
	return nil
}

// applyMerger writes the merger ca of every open lot and position of its
// source: what Merger writes once refuseMergerDate accepts the date.
func (s *CorporateActionService) applyMerger(ctx context.Context, ca *CorporateAction, exchangeRatio alpacadecimal.Decimal, params MergerParams) error {
	sourceSecurityID, targetSecurityID, mergerDate := ca.SecurityID, ca.TargetSecurityID.ID, ca.ActionDate

	// Process lot-tracking accounts
	if err := s.mergerProcessLots(ctx, sourceSecurityID, targetSecurityID, mergerDate, exchangeRatio, params); err != nil {
		return fmt.Errorf("failed to process lots for merger: %w", err)
	}

	// Process non-lot-tracking accounts (positions)
	if err := s.mergerProcessPositions(ctx, sourceSecurityID, targetSecurityID, mergerDate, exchangeRatio, params); err != nil {
		return fmt.Errorf("failed to process positions for merger: %w", err)
	}

	// Hide source security
	if err := s.mergerHideSource(ctx, sourceSecurityID); err != nil {
		return fmt.Errorf("failed to hide source security: %w", err)
	}

	if err := s.caRepo.Create(ctx, ca); err != nil {
		return fmt.Errorf("failed to create corporate action record: %w", err)
	}
	return nil
}

// MergerHolding is one account's holding that a merger of its security
// changes: its open lots when it holds the security in lots, its position
// otherwise.
type MergerHolding struct {
	AccountID types.ID
	TrackLots bool
	Lots      []*Lot
	Position  *Position
}

// MergerHoldings returns what Merger would change for the source security, by
// the rules Merger applies: every open lot, grouped by account in the order
// the lots come, then every position whose account has never held the
// security in lots.
func (s *CorporateActionService) MergerHoldings(ctx context.Context, sourceSecurityID types.ID) ([]MergerHolding, error) {
	lots, err := s.lotRepo.GetOpenLotsBySecurity(ctx, sourceSecurityID)
	if err != nil {
		return nil, fmt.Errorf("failed to load lots: %w", err)
	}
	var out []MergerHolding
	index := make(map[types.ID]int)
	for _, lot := range lots {
		i, ok := index[lot.AccountID]
		if !ok {
			i = len(out)
			index[lot.AccountID] = i
			out = append(out, MergerHolding{AccountID: lot.AccountID, TrackLots: true})
		}
		out[i].Lots = append(out[i].Lots, lot)
	}

	positions, err := s.positionRepo.GetPositionsBySecurity(ctx, sourceSecurityID)
	if err != nil {
		return nil, fmt.Errorf("failed to load positions: %w", err)
	}
	for _, pos := range positions {
		usesLots, err := s.accountUsesLotsFor(ctx, pos.AccountID, sourceSecurityID)
		if err != nil {
			return nil, err
		}
		if usesLots {
			continue
		}
		out = append(out, MergerHolding{AccountID: pos.AccountID, Position: pos})
	}
	return out, nil
}

// mergerProcessLots handles the merger for lot-tracking accounts.
// For each open lot of the source security: close the lot, create a new lot for
// the target security with adjusted shares and cost basis, and create an exchange transaction.
func (s *CorporateActionService) mergerProcessLots(ctx context.Context, sourceSecurityID, targetSecurityID types.ID, mergerDate types.Date, exchangeRatio alpacadecimal.Decimal, params MergerParams) error {
	lots, err := s.lotRepo.GetOpenLotsBySecurity(ctx, sourceSecurityID)
	if err != nil {
		return err
	}

	// Track total old shares per account for cash consideration
	accountOldShares := make(map[types.ID]types.Quantity)

	for _, lot := range lots {
		oldShares := lot.Shares
		newShares := mergerShares(oldShares, exchangeRatio)
		// Cost basis preservation: new_cost_per_share = old ÷ exchange_ratio
		newCostPerShare := mergerCostPerShare(lot.CostPerShare, exchangeRatio)

		// Accumulate old shares per account for cash consideration
		if params.HasCashConsideration() {
			existing, ok := accountOldShares[lot.AccountID]
			if !ok {
				existing = types.ZeroQuantity
			}
			accountOldShares[lot.AccountID] = existing.Add(oldShares)
		}

		// Create exchange transaction for target security
		totalAmount := newCostPerShare.Mul(newShares.Decimal())
		txn := NewTransactionWithSecurity(lot.AccountID, mergerDate, TransactionTypeExchange, totalAmount, targetSecurityID, newShares)
		txn.SetPricePerShare(newCostPerShare)
		txn.SetMemo(fmt.Sprintf("Merger: %s shares exchanged", oldShares.String()))
		if err := s.invRepo.Create(ctx, txn); err != nil {
			return fmt.Errorf("failed to create exchange transaction: %w", err)
		}

		// Create new lot for target security
		newLot := NewLot(lot.AccountID, targetSecurityID, newShares, newCostPerShare, lot.PurchaseDate, txn.ID)
		if err := s.lotRepo.Create(ctx, &newLot); err != nil {
			return fmt.Errorf("failed to create target lot: %w", err)
		}

		// Close source lot
		if err := lot.Reduce(oldShares); err != nil {
			return fmt.Errorf("failed to close source lot: %w", err)
		}
		if err := s.lotRepo.Update(ctx, lot); err != nil {
			return fmt.Errorf("failed to update source lot: %w", err)
		}
	}

	// Add cash consideration for lot-tracking accounts
	if params.HasCashConsideration() {
		cashPerShareMoney := types.NewMoneyFromDecimal(params.CashPerShare.Decimal())
		for accountID, totalShares := range accountOldShares {
			cashAmount := cashPerShareMoney.Mul(totalShares.Decimal())
			cashTxn := NewTransaction(accountID, mergerDate, TransactionTypeDeposit, cashAmount)
			cashTxn.SetMemo(MemoMergerCashConsideration)
			if err := s.invRepo.Create(ctx, cashTxn); err != nil {
				return fmt.Errorf("failed to create cash consideration transaction: %w", err)
			}
		}
	}

	return nil
}

// mergerProcessPositions handles the merger for non-lot-tracking accounts.
// For each position of the source security: remove the position, create/update
// a position for the target security with adjusted shares and cost basis.
func (s *CorporateActionService) mergerProcessPositions(ctx context.Context, sourceSecurityID, targetSecurityID types.ID, mergerDate types.Date, exchangeRatio alpacadecimal.Decimal, params MergerParams) error {
	positions, err := s.positionRepo.GetPositionsBySecurity(ctx, sourceSecurityID)
	if err != nil {
		return err
	}

	for _, pos := range positions {
		// mergerProcessLots did the accounts that hold the security in lots.
		if usesLots, err := s.accountUsesLotsFor(ctx, pos.AccountID, sourceSecurityID); err != nil {
			return err
		} else if usesLots {
			continue
		}

		oldShares := pos.Shares
		newShares := mergerShares(oldShares, exchangeRatio)
		newCostPerShare := mergerCostPerShare(pos.AverageCostPerShare, exchangeRatio)

		// Create exchange transaction
		totalAmount := newCostPerShare.Mul(newShares.Decimal())
		txn := NewTransactionWithSecurity(pos.AccountID, mergerDate, TransactionTypeExchange, totalAmount, targetSecurityID, newShares)
		txn.SetPricePerShare(newCostPerShare)
		txn.SetMemo(fmt.Sprintf("Merger: %s shares exchanged", oldShares.String()))
		if err := s.invRepo.Create(ctx, txn); err != nil {
			return fmt.Errorf("failed to create exchange transaction: %w", err)
		}

		// Get or create target position and add shares
		targetPos, err := s.positionRepo.GetByAccountAndSecurity(ctx, pos.AccountID, targetSecurityID)
		if err != nil {
			return fmt.Errorf("failed to get target position: %w", err)
		}
		if err := targetPos.AddShares(newShares, newCostPerShare); err != nil {
			return fmt.Errorf("failed to add shares to target position: %w", err)
		}
		if err := s.positionRepo.CreateOrUpdate(ctx, targetPos); err != nil {
			return fmt.Errorf("failed to save target position: %w", err)
		}

		// Zero source position
		pos.Shares = types.ZeroQuantity
		pos.AverageCostPerShare = types.ZeroMoney
		if err := s.positionRepo.CreateOrUpdate(ctx, pos); err != nil {
			return fmt.Errorf("failed to zero source position: %w", err)
		}

		// Cash consideration
		if params.HasCashConsideration() {
			cashPerShareMoney := types.NewMoneyFromDecimal(params.CashPerShare.Decimal())
			cashAmount := cashPerShareMoney.Mul(oldShares.Decimal())
			cashTxn := NewTransaction(pos.AccountID, mergerDate, TransactionTypeDeposit, cashAmount)
			cashTxn.SetMemo(MemoMergerCashConsideration)
			if err := s.invRepo.Create(ctx, cashTxn); err != nil {
				return fmt.Errorf("failed to create cash consideration transaction: %w", err)
			}
		}
	}

	return nil
}

// amountPlaces is the scale of total_amount, commission and each other amount
// that is not per share (DECIMAL(19,4)). An amount per share keeps
// types.PerSharePlaces (DECIMAL(19,8)).
const amountPlaces = 4

// legacyPerSharePlaces is the scale that an amount per share had before
// migration 046. A row written before it keeps its value at these places.
const legacyPerSharePlaces = 4

// sharePlaces is the scale of the share columns.
const sharePlaces = 8

// mergerShares returns the target's shares for the source's shares. Shares that
// would round to 0 become the smallest count that can be stored, as in a split
// (storedShares): the target would get an open lot, or a row, of 0 shares.
func mergerShares(old types.Quantity, exchangeRatio alpacadecimal.Decimal) types.Quantity {
	shares := old.Mul(exchangeRatio)
	if roundShares(shares).IsPositive() {
		return shares
	}
	return storedShares(shares)
}

// mergerCostPerShare carries a source cost per share onto the target: the
// same basis spread over ratio-times as many shares.
//
// The quotient is rounded here, once, to the places the per-share columns
// store, half up as DuckDB rounds on insert. Every caller then uses this one
// value for the new lot or position, the exchange row's price, and its total
// (cost × new shares), so the stored rows describe one cost. Left unrounded,
// the total was computed from 16.6666… and stored as 5000.0000 while a lot at
// 4 places stored 16.6667 × 300 = 5000.01. When old cost ÷ ratio has more
// places than the column keeps, the basis moves by that rounding, less than
// half a unit in the 8th place for each new share; it cannot stay exact.
func mergerCostPerShare(sourceCost types.Money, exchangeRatio alpacadecimal.Decimal) types.Money {
	return types.NewMoneyFromDecimal(sourceCost.Decimal().Div(exchangeRatio).Round(types.PerSharePlaces))
}

// mergerHideSource marks the source security as hidden after all positions are exchanged.
func (s *CorporateActionService) mergerHideSource(ctx context.Context, securityID types.ID) error {
	sec, err := s.secRepo.GetByID(ctx, securityID)
	if err != nil {
		return fmt.Errorf("failed to get source security: %w", err)
	}

	if sec.Hidden {
		return nil
	}

	sec.Hide()
	if err := s.secRepo.Update(ctx, sec); err != nil {
		return fmt.Errorf("failed to hide source security: %w", err)
	}

	return nil
}
