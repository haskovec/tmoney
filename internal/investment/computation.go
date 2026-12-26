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
//
// It refuses a negative commission, a negative total or price, and a
// commission that the trade cannot cover (checkCommission): each would move
// cash the wrong way or give the shares a negative price. A total or price of
// $0 is valid: shares received at no cost, or sold for nothing.
func SmartCompute(
	side TradeSide,
	shares types.Quantity,
	totalAmount *types.Money,
	pricePerShare *types.Money,
	commission types.Money,
) (*SmartComputeResult, error) {
	if err := checkStorableShares(shares); err != nil {
		return nil, err
	}
	if commission.IsNegative() {
		return nil, fmt.Errorf("commission must not be negative, got %s", commission)
	}

	result := &SmartComputeResult{}
	switch {
	case totalAmount != nil:
		if totalAmount.IsNegative() {
			return nil, fmt.Errorf("total amount must not be negative, got %s", *totalAmount)
		}
		price, err := ComputePricePerShare(side, *totalAmount, shares, commission)
		if err != nil {
			return nil, fmt.Errorf("failed to compute price_per_share: %w", err)
		}
		result.TotalAmount = *totalAmount
		result.PricePerShare = price
	case pricePerShare != nil:
		if pricePerShare.IsNegative() {
			return nil, fmt.Errorf("price per share must not be negative, got %s", *pricePerShare)
		}
		result.TotalAmount = ComputeTotalAmount(side, shares, *pricePerShare, commission)
		result.PricePerShare = *pricePerShare
	default:
		return nil, fmt.Errorf("at least one of total_amount or price_per_share is required")
	}
	if err := checkCommission(side, result.TotalAmount, commission); err != nil {
		return nil, err
	}
	return result, nil
}

// checkCommission refuses a commission that the trade cannot cover. A buy's
// commission must be less than the total paid, so that the shares cost more
// than $0. A sell's commission must be less than its gross proceeds, or the
// sell would take cash out of the account. It reads only the total, which
// both of SmartCompute's inputs give, so a trade entered by its price and the
// same trade entered by its total get the same answer.
func checkCommission(side TradeSide, total, commission types.Money) error {
	if !commission.IsPositive() {
		return nil
	}
	if side == BuySide {
		if commission.Cmp(total) >= 0 {
			return fmt.Errorf("commission (%s) must be less than total amount (%s)", commission, total)
		}
		return nil
	}
	// A sell's total is its gross proceeds less the commission.
	if !total.IsPositive() {
		return fmt.Errorf("commission (%s) must be less than gross proceeds (%s)", commission, total.Add(commission))
	}
	return nil
}

// checkStorableShares refuses a share count that is not positive, also when
// only its rounding to the places that the share columns keep makes it 0: a
// purchase of such a count opened a lot of 0 shares.
func checkStorableShares(shares types.Quantity) error {
	if !shares.IsPositive() {
		return fmt.Errorf("shares must be positive, got %s", shares)
	}
	if !roundShares(shares).IsPositive() {
		return fmt.Errorf("shares must be at least %s, got %s", smallestShares.Decimal().StringFixed(sharePlaces), shares)
	}
	return nil
}

// checkStorableCost refuses a share purchase at a price above $0 that rounds
// to $0 at types.PerSharePlaces: the lot or position would keep a $0 cost per
// share, and the purchase's cost basis would be lost. A price of exactly $0
// is a deliberate zero cost and is accepted.
func checkStorableCost(shares types.Quantity, c *SmartComputeResult) error {
	if c.PricePerShare.IsPositive() && !c.PricePerShare.IsPositivePerShare() {
		return &UnstorableCostBasisError{Shares: shares, PricePerShare: c.PricePerShare}
	}
	return nil
}
