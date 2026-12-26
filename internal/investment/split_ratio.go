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

// smallestShares is the smallest share count that the share columns keep.
var smallestShares = types.NewQuantityFromDecimal(alpacadecimal.New(1, -sharePlaces))

// storedShares rounds the shares of a lot or a position to the places that the
// share columns keep. Shares that would round to 0 become the smallest count
// that can be stored: an open lot of 0 shares stops a FIFO sale and a merger,
// and a closed lot, or a deleted position, would lose its cost (LOW-10). The count is then less
// than one unit in the last place too high.
func storedShares(q types.Quantity) types.Quantity {
	rounded := roundShares(q)
	if q.IsPositive() && !rounded.IsPositive() {
		return smallestShares
	}
	return rounded
}

// scaleLotCount applies the split to one share count of a lot.
func (sp SplitParams) scaleLotCount(q types.Quantity) types.Quantity {
	return storedShares(sp.ScaleShares(q))
}

// scaleLotShares applies a split to the share counts of one lot: what it
// opened with, what is left, and what each junction took.
//
// Each count is rounded by itself, so the parts could come to more or less
// than the original. A lot must hold original − Σ taken: the heal fails on a
// lot that gave more than it opened with, and takes a lot with left equal to
// original as one that gave nothing. So the largest junctions take the
// difference. The original goes up only when it is too small to give each
// junction the smallest count. A lot that did not balance before the split has
// each count rounded by itself: the split does not repair it.
func scaleLotShares(original, left types.Quantity, taken []types.Quantity, ratio SplitParams) (types.Quantity, types.Quantity, []types.Quantity) {
	sum := left
	for _, q := range taken {
		sum = sum.Add(q)
	}
	balanced := sum.Equal(original)

	original, left = ratio.scaleLotCount(original), ratio.scaleLotCount(left)
	scaled := make([]types.Quantity, len(taken))
	for i, q := range taken {
		scaled[i] = ratio.scaleLotCount(q)
	}
	if !balanced || len(scaled) == 0 {
		return original, left, scaled
	}

	least, sum := left, left
	for _, q := range scaled {
		sum = sum.Add(q)
		if q.IsPositive() {
			least = least.Add(smallestShares)
		}
	}
	if original.Cmp(least) < 0 {
		original = least
	}
	diff := original.Sub(sum)
	for !diff.IsZero() {
		i := largestShares(scaled)
		next := scaled[i].Add(diff)
		if next.Cmp(smallestShares) < 0 {
			next = smallestShares
		}
		diff = diff.Sub(next.Sub(scaled[i]))
		scaled[i] = next
	}
	return original, left, scaled
}

// largestShares returns the index of the first largest count.
func largestShares(list []types.Quantity) int {
	largest := 0
	for i, q := range list {
		if q.Cmp(list[largest]) > 0 {
			largest = i
		}
	}
	return largest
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
