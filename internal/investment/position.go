package investment

import (
	"fmt"

	"github.com/haskovec/tmoney/internal/types"
)

// Position represents an aggregated holding of a security in an account.
// Used for non-lot-tracking accounts where individual lots are not maintained.
type Position struct {
	types.BaseModel
	AccountID           types.ID       `json:"account_id"`
	SecurityID          types.ID       `json:"security_id"`
	Shares              types.Quantity `json:"shares"`
	AverageCostPerShare types.Money    `json:"average_cost_per_share"`

	// dust is what sales of all the shares left, each less than a stored
	// share, in the units of today. Only a replay has it. The position does
	// not hold it, but a split could make a stored share of it in a file from
	// before MED-09, and a row of that file can have sold that share.
	dust types.Quantity
}

// NewPosition creates a new Position with zero shares.
func NewPosition(accountID, securityID types.ID) Position {
	return Position{
		BaseModel:           types.NewBaseModel(),
		AccountID:           accountID,
		SecurityID:          securityID,
		Shares:              types.ZeroQuantity,
		AverageCostPerShare: types.ZeroMoney,
	}
}

// NewPositionWithShares creates a new Position with the given shares and average cost.
func NewPositionWithShares(accountID, securityID types.ID, shares types.Quantity, averageCostPerShare types.Money) Position {
	return Position{
		BaseModel:           types.NewBaseModel(),
		AccountID:           accountID,
		SecurityID:          securityID,
		Shares:              shares,
		AverageCostPerShare: averageCostPerShare,
	}
}

// CostBasis returns the total cost basis: shares x average_cost_per_share.
func (p *Position) CostBasis() types.Money {
	return p.AverageCostPerShare.Mul(p.Shares.Decimal())
}

// MarketValue returns the current market value: shares x currentPrice.
func (p *Position) MarketValue(currentPrice types.Money) types.Money {
	return currentPrice.Mul(p.Shares.Decimal())
}

// AddShares adds new shares and recalculates the weighted average cost per share.
// newShares must be positive. pricePerShare must not be negative.
func (p *Position) AddShares(newShares types.Quantity, pricePerShare types.Money) error {
	if !newShares.IsPositive() {
		return fmt.Errorf("new shares must be positive, got %s", newShares)
	}
	if pricePerShare.IsNegative() {
		return fmt.Errorf("price per share must not be negative, got %s", pricePerShare)
	}

	// Weighted average: (existing_cost + new_cost) / total_shares
	existingCost := p.CostBasis()
	newCost := pricePerShare.Mul(newShares.Decimal())
	totalCost := existingCost.Add(newCost)
	totalShares := p.Shares.Add(newShares)

	p.Shares = totalShares
	p.AverageCostPerShare = totalCost.Quo(totalShares.Decimal())
	p.Touch()
	return nil
}

// heldShares returns the shares that the position holds at the places that a
// share column keeps, which is what the stored position holds. A replay keeps
// the exact count while it runs: 100 shares are 66.6666666666666667 after a
// 2:3 split, and 66.66666667 in the column. It does not round at the split,
// because the stored position of a file did not: 100 shares are 333.33333333
// after 1:3 and 10:1, and a row can have sold them.
//
// A split can leave less than half a stored share. The position then holds the
// smallest count, as a lot does (storedShares): a position of 0 shares is
// deleted, and its cost was lost with it.
func (p *Position) heldShares() types.Quantity {
	return storedShares(p.Shares)
}

// removableShares returns the most shares that a recorded row can have
// removed: heldShares, or more when the position has dust.
func (p *Position) removableShares() types.Quantity {
	held, withDust := p.heldShares(), roundShares(p.Shares.Add(p.dust))
	if withDust.Cmp(held) > 0 {
		return withDust
	}
	return held
}

// RemoveShares reduces the share count without changing the average cost.
// shares must be positive and not exceed current holdings (removableShares).
//
// A sale of all the stored shares ends the position. The column rounded the
// count, so the exact one can then be just below 0, or just above it: after a
// 1:3 split of 100 shares, 0.0000000033333333 stays. That is dust and not a
// share, and it must not become one in a later split.
func (p *Position) RemoveShares(shares types.Quantity) error {
	if !shares.IsPositive() {
		return fmt.Errorf("shares to remove must be positive, got %s", shares)
	}
	if removable := p.removableShares(); removable.Cmp(shares) < 0 {
		return fmt.Errorf("cannot remove %s shares: only %s held", shares, removable)
	}
	p.Shares = p.Shares.Sub(shares)
	if !roundShares(p.Shares).IsPositive() {
		p.dust = p.dust.Add(p.Shares)
		if p.dust.IsNegative() {
			p.dust = types.ZeroQuantity
		}
		p.Shares = types.ZeroQuantity
	}
	p.Touch()
	return nil
}

// takeShares is RemoveShares for a count that does not stop at a row that
// removes more shares than are held: the count is then negative.
func (p *Position) takeShares(shares types.Quantity) {
	if p.RemoveShares(shares) != nil {
		p.Shares = p.Shares.Sub(shares)
	}
}

// Validate checks all required fields and constraints on the Position.
func (p *Position) Validate() types.ValidationErrors {
	v := types.NewValidator()
	v.RequiredID("account_id", p.AccountID)
	v.RequiredID("security_id", p.SecurityID)
	v.NonNegativeQuantity("shares", p.Shares)
	v.NonNegative("average_cost_per_share", p.AverageCostPerShare)
	return v.Errors()
}

// IsValid returns true if the position passes all validation checks.
func (p *Position) IsValid() bool {
	return !p.Validate().HasErrors()
}
