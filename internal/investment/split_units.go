package investment

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/alpacahq/alpacadecimal"
	"github.com/haskovec/tmoney/internal/types"
)

// Writing a row that is dated before a split that already ran.
//
// A row of the ledger is in the share units of its date, and a row on a
// split's date comes before the split. The stored prices and the lots are in
// the units of today: Split changes the ones dated on or before it, once, when
// it runs. So what a later write derives from such a row must get the split at
// the write. Two writes do:
//
//   - The price that a trade, or a spin-off, gives the price history
//     (priceAcrossSplits).
//   - The lot that an edit opens again in place of the old row's lot
//     (carrySplits).
//
// Both use the steps of Split, in the order the splits ran, and round after
// each one as the columns do. The result is then what the splits would have
// made of a row that was there when they ran.
//
// A new back-dated buy in an account that tracks lots is not one of them: its
// lot stays as entered until `investment buy --catch-up-splits` or
// `investment split-lot` scales it.

// ranSplit is a recorded split of a security, with the multipliers that Split
// applied.
type ranSplit struct {
	Date              types.Date
	ShareMul, CostMul alpacadecimal.Decimal
}

// byRun orders corporate actions as they ran, which is not always the order of
// their dates. The ID, which grows with time, decides between two with one
// CreatedAt, as in migrations 041 and 044.
func byRun(a, b *CorporateAction) int {
	return cmp.Or(a.CreatedAt.Time().Compare(b.CreatedAt.Time()), strings.Compare(a.ID.String(), b.ID.String()))
}

// splitsRun returns the recorded splits of the security in the order they ran.
func splitsRun(caRepo *CorporateActionRepository, securityID types.ID) ([]ranSplit, error) {
	actions, err := caRepo.ListBySecurity(securityID)
	if err != nil {
		return nil, fmt.Errorf("failed to list the splits of the security: %w", err)
	}
	slices.SortFunc(actions, byRun)
	var splits []ranSplit
	for _, ca := range actions {
		if !isSplitAction(ca.ActionType) {
			continue
		}
		params, err := ParseSplitParams(ca.Parameters)
		if err != nil {
			return nil, fmt.Errorf("failed to parse split params for action %s: %w", ca.ID, err)
		}
		shareMul, costMul := params.multipliers()
		splits = append(splits, ranSplit{Date: ca.ActionDate, ShareMul: shareMul, CostMul: costMul})
	}
	return splits, nil
}

// splitsOver returns the splits that apply to a row on date: the ones dated on
// or after it.
func splitsOver(splits []ranSplit, date types.Date) []ranSplit {
	var over []ranSplit
	for _, sp := range splits {
		if !sp.Date.Before(date) {
			over = append(over, sp)
		}
	}
	return over
}

// priceAcrossSplits returns the price to store for a price per share on date:
// rounded to the 4 places that security_prices keeps, and divided by each
// recorded split dated on or after date, as adjustPrices divides a price that
// is already stored.
func priceAcrossSplits(caRepo *CorporateActionRepository, securityID types.ID, date types.Date, perShare types.Money) (types.Money, error) {
	splits, err := splitsRun(caRepo, securityID)
	if err != nil {
		return types.ZeroMoney, err
	}
	return scaleCost(perShare, splitsOver(splits, date)), nil
}

// scaleCost applies the splits to a price or a cost per share.
func scaleCost(perShare types.Money, splits []ranSplit) types.Money {
	d := perShare.Decimal().Round(4)
	for _, sp := range splits {
		d = d.Mul(sp.CostMul).Round(4)
	}
	return types.NewMoneyFromDecimal(d)
}

// scaleShares applies the splits to a share count.
func scaleShares(shares types.Quantity, splits []ranSplit) types.Quantity {
	d := shares.Decimal().Round(8)
	for _, sp := range splits {
		d = d.Mul(sp.ShareMul).Round(8)
	}
	return types.NewQuantityFromDecimal(d)
}

// lotOpenedBy returns the lot that the row opened, or nil when it opened none
// or more than one. Only a transfer between two accounts that track lots opens
// more: one for each lot it sent. Those are in the units of today, because no
// such transfer can be written on or before a split (refuseLotSaleBeforeAction).
func (s *Service) lotOpenedBy(row *Transaction) (*Lot, error) {
	lots, err := s.lotRepo.ListBySourceTransaction(row.ID)
	if err != nil || len(lots) != 1 {
		return nil, err
	}
	return lots[0], nil
}

// carrySplits puts the lot that row opened in the units that the splits of its
// security put the old row's lot in. An edit writes row in place of old and
// opens its lot with the row's own shares and cost, so without this the edit
// of a memo turned 20 shares at $50 back into 10 shares at $100. oldLot is the
// lot that old opened, as it was before the edit, or nil.
//
// The lot gets each split dated on or after the row, as if the row had been
// entered that way before they ran. There is one exception. The splits did not
// always reach the old lot: a back-dated buy that nobody repaired kept the
// shares as entered, and split-lot scales a lot by any ratio. When the same
// splits apply to both rows, the edit did not change that, so the new lot
// keeps the ratio that the old lot had.
func (s *Service) carrySplits(old *Transaction, oldLot *Lot, row *Transaction) error {
	if !row.SecurityID.Valid {
		return nil
	}
	lot, err := s.lotOpenedBy(row)
	if err != nil || lot == nil {
		return err
	}
	splits, err := splitsRun(s.corporateActionRepo, row.SecurityID.ID)
	if err != nil || len(splits) == 0 {
		return err
	}
	over := splitsOver(splits, row.Date)
	shares, cost := scaleShares(lot.Shares, over), scaleCost(lot.CostPerShare, over)

	// The splits over an earlier date include those over a later one, so two
	// dates with the same number of splits have the same splits.
	if oldLot != nil && oldLot.OriginalShares.IsPositive() && old.SecurityID == row.SecurityID &&
		len(over) == len(splitsOver(splits, old.Date)) {
		oldShares, oldCost := old.Shares.Quantity, openingCost(old)
		if !scaleShares(oldShares, over).Equal(oldLot.OriginalShares) || !scaleCost(oldCost, over).Equal(oldLot.CostPerShare) {
			// The ratio is num/den. Multiply before the division, so shares
			// that the edit did not change come back exactly.
			num, den := oldLot.OriginalShares.Decimal(), oldShares.Decimal()
			shares = types.NewQuantityFromDecimal(lot.Shares.Decimal().Mul(num).Div(den).Round(8))
			cost = oldLot.CostPerShare
			if !lot.CostPerShare.Equal(oldCost) {
				cost = types.NewMoneyFromDecimal(lot.CostPerShare.Decimal().Mul(den).Div(num).Round(4))
			}
		}
	}

	// An open lot of no shares would stop the next split, a FIFO sale and a
	// merger of the security.
	if !shares.IsPositive() {
		return &UnstorableLotSharesError{Shares: lot.Shares, Date: row.Date}
	}
	if shares.Equal(lot.Shares) && cost.Equal(lot.CostPerShare) {
		return nil
	}
	lot.Shares, lot.OriginalShares, lot.CostPerShare = shares, shares, cost
	if err := s.lotRepo.Update(lot); err != nil {
		return fmt.Errorf("failed to give the edited lot its splits: %w", err)
	}
	return nil
}

// openingCost is the cost per share that the row opened its lot with, at the 4
// places that a lot keeps. A transfer leg has no price: its total is its cost.
func openingCost(row *Transaction) types.Money {
	if row.PricePerShare.Valid {
		return types.NewMoneyFromDecimal(row.PricePerShare.Money.Decimal().Round(4))
	}
	return types.NewMoneyFromDecimal(row.TotalAmount.Decimal().Div(row.Shares.Quantity.Decimal()).Round(4))
}
