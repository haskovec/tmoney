package investment

import (
	"github.com/alpacahq/alpacadecimal"
	"github.com/haskovec/tmoney/internal/types"
)

// The math of a split ratio.
//
// A ratio such as 1:3 has no exact decimal, and its inverse has none for 6:1,
// so neither is ever a number here. Each amount is multiplied by one side of
// the ratio and then divided by the other. A rounded ratio or inverse as the
// multiplier moved an amount that ends on an exact half in the last place that
// a column keeps to the wrong side of it, and turned 3 shares of a 2:3 split
// into 1.9999999999999998 (MED-09).

// ScaleShares returns the shares that a split of this ratio makes of q:
// q × numerator ÷ denominator. Neither side may be 0 (Validate): a ratio with
// a 0 divisor panics.
func (sp SplitParams) ScaleShares(q types.Quantity) types.Quantity {
	return types.NewQuantityFromDecimal(scaleBy(q.Decimal(), sp.Numerator, sp.Denominator))
}

// scalePerShare returns the price or cost per share that a split of this ratio
// makes of m: m × denominator ÷ numerator.
func (sp SplitParams) scalePerShare(m types.Money) types.Money {
	return types.NewMoneyFromDecimal(scaleBy(m.Decimal(), sp.Denominator, sp.Numerator))
}

// inverse returns the split that undoes this one.
func (sp SplitParams) inverse() SplitParams {
	return SplitParams{Numerator: sp.Denominator, Denominator: sp.Numerator}
}

func scaleBy(d alpacadecimal.Decimal, mul, div int) alpacadecimal.Decimal {
	if div == 0 {
		panic("investment.SplitParams: a side of the split ratio is 0")
	}
	return d.Mul(alpacadecimal.NewFromInt(int64(mul))).Div(alpacadecimal.NewFromInt(int64(div)))
}
