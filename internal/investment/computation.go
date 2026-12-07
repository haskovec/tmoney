package investment

import (
	"fmt"

	"github.com/haskovec/tmoney/internal/types"
)

// TradeSide tells which way a trade's commission moves its cash total. The
// price per share is always the execution price, before the commission.
type TradeSide int

const (
	// BuySide is a trade that pays for shares (buy, reinvest): the
	// commission adds to the cash paid, total = shares × price + commission.
	BuySide TradeSide = iota
	// SellSide is a trade that gets proceeds for shares (sell, fee
	// liquidation): the commission comes out of the proceeds,
	// total = shares × price − commission.
	SellSide
)

// signedCommission is the commission as it changes the total: added on a buy,
// taken away on a sell.
func (side TradeSide) signedCommission(commission types.Money) types.Money {
	if side == SellSide {
		return commission.Neg()
	}
	return commission
}

// ComputePricePerShare calculates the price per share from total amount, shares, and optional commission.
// Formula: price_per_share = (total_amount − commission) / shares on the buy
// side, and (total_amount + commission) / shares on the sell side.
// If commission is zero, it simplifies to total_amount / shares.
//
// It divides by the shares directly: 1/shares keeps a fixed number of decimal
// places, so for a large share count, multiplying by it loses digits of the
// price.
func ComputePricePerShare(side TradeSide, totalAmount types.Money, shares types.Quantity, commission types.Money) (types.Money, error) {
	if shares.IsZero() {
		return types.ZeroMoney, fmt.Errorf("shares must not be zero")
	}
	gross := totalAmount.Sub(side.signedCommission(commission))
	return types.NewMoneyFromDecimal(gross.Decimal().Div(shares.Decimal())), nil
}

// ComputeTotalAmount calculates the total amount from shares, price per share, and optional commission.
// Formula: total_amount = (shares × price_per_share) + commission on the buy
// side, and (shares × price_per_share) − commission on the sell side.
// If commission is zero, it simplifies to shares * price_per_share.
func ComputeTotalAmount(side TradeSide, shares types.Quantity, pricePerShare types.Money, commission types.Money) types.Money {
	gross := pricePerShare.Mul(shares.Decimal())
	return gross.Add(side.signedCommission(commission))
}

// SmartComputeResult holds the computed fields for a buy/sell transaction.
type SmartComputeResult struct {
	TotalAmount   types.Money
	PricePerShare types.Money
}

// SmartCompute auto-fills missing fields for a buy/sell transaction.
// At least shares + one of (totalAmount, pricePerShare) is required.
// If both totalAmount and pricePerShare are provided, totalAmount takes precedence
// and pricePerShare is recomputed. side says whether the commission adds to
// the total (a buy) or comes out of it (a sell).
func SmartCompute(
	side TradeSide,
	shares types.Quantity,
	totalAmount *types.Money,
	pricePerShare *types.Money,
	commission types.Money,
) (*SmartComputeResult, error) {
	if shares.IsZero() || shares.IsNegative() {
		return nil, fmt.Errorf("shares must be positive")
	}

	hasTotalAmount := totalAmount != nil
	hasPricePerShare := pricePerShare != nil

	if !hasTotalAmount && !hasPricePerShare {
		return nil, fmt.Errorf("at least one of total_amount or price_per_share is required")
	}

	result := &SmartComputeResult{}

	if hasTotalAmount {
		// Total given — compute price_per_share from it
		result.TotalAmount = *totalAmount
		// A buy's commission must be less than the total paid, so that the
		// shares cost more than $0. A sell's total is what is left after the
		// commission, so any commission is valid.
		if side == BuySide && totalAmount.IsPositive() && commission.Cmp(*totalAmount) >= 0 {
			return nil, fmt.Errorf("commission (%s) must be less than total amount (%s)", commission, *totalAmount)
		}
		price, err := ComputePricePerShare(side, *totalAmount, shares, commission)
		if err != nil {
			return nil, fmt.Errorf("failed to compute price_per_share: %w", err)
		}
		result.PricePerShare = price
	} else {
		// Only price given — compute total from it
		result.PricePerShare = *pricePerShare
		// A sell's commission must be less than its gross proceeds, or the
		// sell would take cash out of the account.
		if side == SellSide && commission.IsPositive() {
			if gross := pricePerShare.Mul(shares.Decimal()); commission.Cmp(gross) >= 0 {
				return nil, fmt.Errorf("commission (%s) must be less than gross proceeds (%s)", commission, gross)
			}
		}
		result.TotalAmount = ComputeTotalAmount(side, shares, *pricePerShare, commission)
	}

	return result, nil
}

// storablePrice reports whether p is still above $0 at the 4 decimal places
// that tmoney keeps for a per-share amount (security_prices.price, and the
// price_per_share, cost_per_share and average_cost_per_share columns).
func storablePrice(p types.Money) bool {
	return p.Decimal().Round(4).Sign() > 0
}

// checkStorableCost refuses a share purchase at a price above $0 that rounds
// to $0 at 4 places: the lot or position would keep a $0 cost per share, and
// the purchase's cost basis would be lost. A price of exactly $0 is a
// deliberate zero cost and is accepted.
func checkStorableCost(shares types.Quantity, c *SmartComputeResult) error {
	if c.PricePerShare.IsPositive() && !storablePrice(c.PricePerShare) {
		return &UnstorableCostBasisError{Shares: shares, PricePerShare: c.PricePerShare}
	}
	return nil
}
