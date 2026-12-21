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
//   - The price that a trade gives the price history (priceAcrossSplits). A
//     spin-off is refused when its new security has a split dated on or
//     after it (HIGH-17), so its price needs none.
//   - The lot that an edit opens again in place of the old row's lot, and the
//     lot that a new share transfer from an account that does not track lots
//     opens: the replay of the source took the shares out in the units of the
//     transfer's date (carrySplits).
//
// Both use the steps of Split, in the order the splits ran, and round after
// each one as the columns do. The result is then what the splits would have
// made of a row that was there when they ran.
//
// A new back-dated buy in an account that tracks lots is not one of them: its
// lot stays as entered until `investment buy --catch-up-splits` or
// `investment split-lot` scales it.

// ranSplit is a recorded split of a security.
type ranSplit struct {
	Date  types.Date
	Ratio SplitParams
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
		splits = append(splits, ranSplit{Date: ca.ActionDate, Ratio: *params})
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
// rounded to the places that security_prices keeps (types.PerSharePlaces),
// and divided by each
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
	m := roundPerShare(perShare)
	for _, sp := range splits {
		m = roundPerShare(sp.Ratio.scalePerShare(m))
	}
	return m
}

// scaleShares applies the splits to a share count.
func scaleShares(shares types.Quantity, splits []ranSplit) types.Quantity {
	q := roundShares(shares)
	for _, sp := range splits {
		q = roundShares(sp.Ratio.ScaleShares(q))
	}
	return q
}

func roundPerShare(m types.Money) types.Money {
	return types.NewMoneyFromDecimal(m.Decimal().Round(types.PerSharePlaces))
}

func roundShares(q types.Quantity) types.Quantity {
	return types.NewQuantityFromDecimal(q.Decimal().Round(sharePlaces))
}

// roundingSlack returns how far a stored share count, and a stored cost per
// share, can be from what the splits give now. A split that ran before MED-09
// multiplied by a rounded ratio, so it could store a value on an exact half
// one unit in the last place away. Each later split scales that unit, and can
// add one.
func roundingSlack(splits []ranSplit) (shares, cost alpacadecimal.Decimal) {
	shares, cost = alpacadecimal.Zero, alpacadecimal.Zero
	for _, sp := range splits {
		shares = sp.Ratio.ScaleShares(types.NewQuantityFromDecimal(shares)).Decimal().Add(alpacadecimal.New(1, -sharePlaces))
		cost = sp.Ratio.scalePerShare(types.NewMoneyFromDecimal(cost)).Decimal().Add(alpacadecimal.New(1, -types.PerSharePlaces))
	}
	return shares, cost
}

func absDiff(a, b alpacadecimal.Decimal) alpacadecimal.Decimal { return a.Sub(b).Abs() }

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
// lot that old opened, as it was before the edit, or nil. A new share transfer
// passes nil for both.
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
		sharesSlack, costSlack := roundingSlack(over)
		scaled, scaledCost := scaleShares(oldShares, over), oldCost.across(over)
		exact := scaled.Equal(oldLot.OriginalShares) && scaledCost.has(oldLot.CostPerShare)
		near := absDiff(scaled.Decimal(), oldLot.OriginalShares.Decimal()).LessThanOrEqual(sharesSlack) &&
			scaledCost.widened(costSlack).has(oldLot.CostPerShare)
		// Splits that cancel out, such as 3:1 and 1:3, come near to a lot
		// that they did not reach.
		asEntered := oldLot.OriginalShares.Equal(oldShares) && oldCost.has(oldLot.CostPerShare)
		if exact || near && !asEntered {
			// The splits reached the old lot. What the edit did not change
			// stays as they stored it.
			if oldShares.Equal(lot.Shares) {
				shares = oldLot.OriginalShares
			}
			if oldCost.has(lot.CostPerShare) && absDiff(cost.Decimal(), oldLot.CostPerShare.Decimal()).LessThanOrEqual(costSlack) {
				cost = oldLot.CostPerShare
			}
		} else {
			// The ratio is num/den. Multiply before the division, so shares
			// that the edit did not change come back exactly.
			num, den := oldLot.OriginalShares.Decimal(), oldShares.Decimal()
			shares = roundShares(types.NewQuantityFromDecimal(lot.Shares.Decimal().Mul(num).Div(den)))
			cost = oldLot.CostPerShare
			if !oldCost.has(lot.CostPerShare) {
				cost = types.NewMoneyFromDecimal(lot.CostPerShare.Decimal().Mul(den).Div(num).Round(types.PerSharePlaces))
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

// costRange is the costs per share, at the places that a lot keeps
// (types.PerSharePlaces), that a row can have opened its lot with.
type costRange struct{ low, high types.Money }

func (r costRange) has(cost types.Money) bool {
	return cost.Cmp(r.low) >= 0 && cost.Cmp(r.high) <= 0
}

// across returns the range after the splits. A split keeps the order of two
// costs, so the ends stay the ends.
func (r costRange) across(splits []ranSplit) costRange {
	return costRange{scaleCost(r.low, splits), scaleCost(r.high, splits)}
}

// widened returns the range with by added at each end.
func (r costRange) widened(by alpacadecimal.Decimal) costRange {
	return costRange{types.NewMoneyFromDecimal(r.low.Decimal().Sub(by)), types.NewMoneyFromDecimal(r.high.Decimal().Add(by))}
}

// openingCost returns the costs that the row can have opened its lot with. A
// row with a price has one. A transfer leg has only its total, which is the
// cost × the shares at 4 places (amountPlaces). The costs per share that give
// that total are the range below, which holds the cost of the lot: one cost
// for 10,000 shares or more, and more than one for fewer: 0.0002 shares at
// $33.3333 and at $33.60 both total $0.0067. A lot opened before migration
// 046 has a cost at 4 places, and that cost is in the range too.
func openingCost(row *Transaction) costRange {
	if row.PricePerShare.Valid {
		cost := types.NewMoneyFromDecimal(row.PricePerShare.Money.Decimal().Round(types.PerSharePlaces))
		return costRange{cost, cost}
	}
	// half is half a unit in the last place of the total.
	total, shares, half := row.TotalAmount.Decimal(), row.Shares.Quantity.Decimal(), alpacadecimal.New(5, -(amountPlaces+1))
	return costRange{
		low:  types.NewMoneyFromDecimal(total.Sub(half).Div(shares).RoundCeil(types.PerSharePlaces)),
		high: types.NewMoneyFromDecimal(total.Add(half).Div(shares).RoundFloor(types.PerSharePlaces)),
	}
}
