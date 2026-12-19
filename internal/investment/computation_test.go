package investment

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/alpacahq/alpacadecimal"
	"github.com/haskovec/tmoney/internal/types"
)

// =============================================================================
// SM-073: ComputePricePerShare
// =============================================================================

func TestComputePricePerShare(t *testing.T) {
	t.Parallel()
	t.Run("basic computation without commission", func(t *testing.T) {
		// total=1850, shares=10 → price=185
		total := types.MustNewMoney("1850")
		shares := types.MustNewQuantity("10")

		price, err := ComputePricePerShare(BuySide, total, shares, types.ZeroMoney)
		if err != nil {
			t.Fatalf("ComputePricePerShare() error = %v", err)
		}
		if price.String() != "185" {
			t.Errorf("Expected price '185', got %q", price.String())
		}
	})

	t.Run("computation with commission", func(t *testing.T) {
		// total=1850, shares=10, commission=50 → price=(1850-50)/10=180
		total := types.MustNewMoney("1850")
		shares := types.MustNewQuantity("10")
		commission := types.MustNewMoney("50")

		price, err := ComputePricePerShare(BuySide, total, shares, commission)
		if err != nil {
			t.Fatalf("ComputePricePerShare() error = %v", err)
		}
		if price.String() != "180" {
			t.Errorf("Expected price '180', got %q", price.String())
		}
	})

	t.Run("fractional shares", func(t *testing.T) {
		// total=100, shares=3 → price=33.333...
		total := types.MustNewMoney("100")
		shares := types.MustNewQuantity("3")

		price, err := ComputePricePerShare(BuySide, total, shares, types.ZeroMoney)
		if err != nil {
			t.Fatalf("ComputePricePerShare() error = %v", err)
		}
		// Should be approximately 33.33
		f := price.Float64()
		if f < 33.33 || f > 33.34 {
			t.Errorf("Expected price ~33.33, got %f", f)
		}
	})

	t.Run("zero shares returns error", func(t *testing.T) {
		total := types.MustNewMoney("1000")
		shares := types.MustNewQuantity("0")

		_, err := ComputePricePerShare(BuySide, total, shares, types.ZeroMoney)
		if err == nil {
			t.Fatal("Expected error for zero shares")
		}
	})

	t.Run("small amounts", func(t *testing.T) {
		// total=4.95, shares=1 → price=4.95
		total := types.MustNewMoney("4.95")
		shares := types.MustNewQuantity("1")

		price, err := ComputePricePerShare(BuySide, total, shares, types.ZeroMoney)
		if err != nil {
			t.Fatalf("ComputePricePerShare() error = %v", err)
		}
		if price.String() != "4.95" {
			t.Errorf("Expected price '4.95', got %q", price.String())
		}
	})
}

// =============================================================================
// SM-074: ComputeTotalAmount
// =============================================================================

func TestComputeTotalAmount(t *testing.T) {
	t.Parallel()
	t.Run("basic computation without commission", func(t *testing.T) {
		// shares=10, price=185 → total=1850
		shares := types.MustNewQuantity("10")
		price := types.MustNewMoney("185")

		total := ComputeTotalAmount(BuySide, shares, price, types.ZeroMoney)
		if total.String() != "1850" {
			t.Errorf("Expected total '1850', got %q", total.String())
		}
	})

	t.Run("computation with commission", func(t *testing.T) {
		// shares=10, price=185, commission=4.95 → total=(10*185)+4.95=1854.95
		shares := types.MustNewQuantity("10")
		price := types.MustNewMoney("185")
		commission := types.MustNewMoney("4.95")

		total := ComputeTotalAmount(BuySide, shares, price, commission)
		if total.String() != "1854.95" {
			t.Errorf("Expected total '1854.95', got %q", total.String())
		}
	})

	t.Run("fractional shares", func(t *testing.T) {
		// shares=2.5, price=100 → total=250
		shares := types.MustNewQuantity("2.5")
		price := types.MustNewMoney("100")

		total := ComputeTotalAmount(BuySide, shares, price, types.ZeroMoney)
		if total.String() != "250" {
			t.Errorf("Expected total '250', got %q", total.String())
		}
	})

	t.Run("zero shares gives zero total", func(t *testing.T) {
		shares := types.MustNewQuantity("0")
		price := types.MustNewMoney("185")

		total := ComputeTotalAmount(BuySide, shares, price, types.ZeroMoney)
		if !total.IsZero() {
			t.Errorf("Expected zero total, got %q", total.String())
		}
	})

	t.Run("penny precision", func(t *testing.T) {
		// shares=1, price=9.99, commission=0.01 → total=10.00
		shares := types.MustNewQuantity("1")
		price := types.MustNewMoney("9.99")
		commission := types.MustNewMoney("0.01")

		total := ComputeTotalAmount(BuySide, shares, price, commission)
		if total.String() != "10" {
			t.Errorf("Expected total '10', got %q", total.String())
		}
	})
}

// =============================================================================
// SM-075: Smart computation integration
// =============================================================================

func TestSmartCompute(t *testing.T) {
	t.Parallel()
	t.Run("shares+total auto-fills price_per_share", func(t *testing.T) {
		shares := types.MustNewQuantity("10")
		total := types.MustNewMoney("1850")

		result, err := SmartCompute(BuySide, shares, &total, nil, types.ZeroMoney)
		if err != nil {
			t.Fatalf("SmartCompute() error = %v", err)
		}
		if result.TotalAmount.String() != "1850" {
			t.Errorf("Expected total '1850', got %q", result.TotalAmount.String())
		}
		if result.PricePerShare.String() != "185" {
			t.Errorf("Expected price '185', got %q", result.PricePerShare.String())
		}
	})

	t.Run("shares+price auto-fills total", func(t *testing.T) {
		shares := types.MustNewQuantity("10")
		price := types.MustNewMoney("185")

		result, err := SmartCompute(BuySide, shares, nil, &price, types.ZeroMoney)
		if err != nil {
			t.Fatalf("SmartCompute() error = %v", err)
		}
		if result.TotalAmount.String() != "1850" {
			t.Errorf("Expected total '1850', got %q", result.TotalAmount.String())
		}
		if result.PricePerShare.String() != "185" {
			t.Errorf("Expected price '185', got %q", result.PricePerShare.String())
		}
	})

	t.Run("shares+total+commission auto-fills price_per_share with commission deducted", func(t *testing.T) {
		shares := types.MustNewQuantity("10")
		total := types.MustNewMoney("1850")
		commission := types.MustNewMoney("50")

		result, err := SmartCompute(BuySide, shares, &total, nil, commission)
		if err != nil {
			t.Fatalf("SmartCompute() error = %v", err)
		}
		// price = (1850-50)/10 = 180
		if result.PricePerShare.String() != "180" {
			t.Errorf("Expected price '180', got %q", result.PricePerShare.String())
		}
		if result.TotalAmount.String() != "1850" {
			t.Errorf("Expected total '1850', got %q", result.TotalAmount.String())
		}
	})

	t.Run("shares+price+commission auto-fills total with commission added", func(t *testing.T) {
		shares := types.MustNewQuantity("10")
		price := types.MustNewMoney("185")
		commission := types.MustNewMoney("4.95")

		result, err := SmartCompute(BuySide, shares, nil, &price, commission)
		if err != nil {
			t.Fatalf("SmartCompute() error = %v", err)
		}
		// total = (10*185)+4.95 = 1854.95
		if result.TotalAmount.String() != "1854.95" {
			t.Errorf("Expected total '1854.95', got %q", result.TotalAmount.String())
		}
		if result.PricePerShare.String() != "185" {
			t.Errorf("Expected price '185', got %q", result.PricePerShare.String())
		}
	})

	t.Run("both total and price given — total takes precedence", func(t *testing.T) {
		shares := types.MustNewQuantity("10")
		total := types.MustNewMoney("1850")
		price := types.MustNewMoney("999") // should be overridden

		result, err := SmartCompute(BuySide, shares, &total, &price, types.ZeroMoney)
		if err != nil {
			t.Fatalf("SmartCompute() error = %v", err)
		}
		// price recomputed from total: 1850/10 = 185
		if result.PricePerShare.String() != "185" {
			t.Errorf("Expected price '185' (recomputed from total), got %q", result.PricePerShare.String())
		}
		if result.TotalAmount.String() != "1850" {
			t.Errorf("Expected total '1850', got %q", result.TotalAmount.String())
		}
	})

	t.Run("neither total nor price returns error", func(t *testing.T) {
		shares := types.MustNewQuantity("10")

		_, err := SmartCompute(BuySide, shares, nil, nil, types.ZeroMoney)
		if err == nil {
			t.Fatal("Expected error when neither total nor price is given")
		}
	})

	t.Run("zero shares returns error", func(t *testing.T) {
		shares := types.MustNewQuantity("0")
		total := types.MustNewMoney("1000")

		_, err := SmartCompute(BuySide, shares, &total, nil, types.ZeroMoney)
		if err == nil {
			t.Fatal("Expected error for zero shares")
		}
	})

	t.Run("negative shares returns error", func(t *testing.T) {
		shares := types.MustNewQuantity("-5")
		total := types.MustNewMoney("1000")

		_, err := SmartCompute(BuySide, shares, &total, nil, types.ZeroMoney)
		if err == nil {
			t.Fatal("Expected error for negative shares")
		}
	})
}

// =============================================================================
// CRIT-07: a sell's commission comes out of its proceeds
// =============================================================================

func TestSmartCompute_SellSide(t *testing.T) {
	t.Parallel()
	shares := types.MustNewQuantity("10")
	commission := types.MustNewMoney("10")
	cases := []struct {
		name         string
		total, price *types.Money
		wantTotal    string
		wantPrice    string
	}{
		// 10 × 150 − 10
		{"price given: total is net proceeds", nil, moneyPtr("150"), "1490", "150"},
		// (1490 + 10) / 10
		{"net proceeds given: price adds the commission back", moneyPtr("1490"), nil, "1490", "150"},
		{"both given: total takes precedence", moneyPtr("1490"), moneyPtr("999"), "1490", "150"},
		// (5 + 10) / 10: net proceeds below the commission are valid.
		{"net proceeds below commission", moneyPtr("5"), nil, "5", "1.5"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := SmartCompute(SellSide, shares, tc.total, tc.price, commission)
			if err != nil {
				t.Fatalf("SmartCompute() error = %v", err)
			}
			assertMoney(t, "total", got.TotalAmount, tc.wantTotal)
			assertMoney(t, "price per share", got.PricePerShare, tc.wantPrice)
		})
	}

	t.Run("commission at or above gross proceeds is refused", func(t *testing.T) {
		for _, price := range []string{"1", "0.5", "0"} {
			if _, err := SmartCompute(SellSide, shares, nil, moneyPtr(price), commission); err == nil {
				t.Errorf("SmartCompute(10 @ %s, commission 10) succeeded, want an error", price)
			}
		}
	})

	t.Run("buy side keeps adding the commission", func(t *testing.T) {
		got, err := SmartCompute(BuySide, shares, nil, moneyPtr("150"), commission)
		if err != nil {
			t.Fatalf("SmartCompute() error = %v", err)
		}
		assertMoney(t, "total", got.TotalAmount, "1510")
	})
}

// TestSmartCompute_Property checks SmartCompute on random trades: given a
// price, a buy's total is shares × price + commission and a sell's total is
// shares × price − commission, so the two differ by twice the commission; and
// SmartCompute given that total gets the price back.
func TestSmartCompute_Property(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(7, 0x736d617274))
	for i := range 2000 {
		shares := alpacadecimal.New(1+rng.Int64N(100_000_000), -int32(rng.IntN(5)))
		price := alpacadecimal.New(1+rng.Int64N(10_000_000), -4)
		gross := shares.Mul(price)
		commission := alpacadecimal.Zero
		if rng.IntN(4) > 0 {
			commission = alpacadecimal.New(rng.Int64N(5000), -2)
		}
		qty := types.MustNewQuantity(shares.String())
		pps := types.NewMoneyFromDecimal(price)
		comm := types.NewMoneyFromDecimal(commission)
		trade := fmt.Sprintf("trade %d: %s @ %s, commission %s", i, shares, price, commission)

		buy, err := SmartCompute(BuySide, qty, nil, &pps, comm)
		if err != nil {
			t.Fatalf("%s: buy SmartCompute() error = %v", trade, err)
		}
		if want := gross.Add(commission); !buy.TotalAmount.Decimal().Equal(want) {
			t.Fatalf("%s: buy total = %s, want %s", trade, buy.TotalAmount, want)
		}

		sell, err := SmartCompute(SellSide, qty, nil, &pps, comm)
		if commission.GreaterThanOrEqual(gross) && commission.IsPositive() {
			if err == nil {
				t.Fatalf("%s: sell with commission ≥ gross %s succeeded, want an error", trade, gross)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: sell SmartCompute() error = %v", trade, err)
		}
		if want := gross.Sub(commission); !sell.TotalAmount.Decimal().Equal(want) {
			t.Fatalf("%s: sell total = %s, want %s", trade, sell.TotalAmount, want)
		}
		if diff := buy.TotalAmount.Sub(sell.TotalAmount).Decimal(); !diff.Equal(commission.Mul(alpacadecimal.NewFromInt(2))) {
			t.Fatalf("%s: buy total − sell total = %s, want twice the commission", trade, diff)
		}

		for _, tc := range []struct {
			side TradeSide
			res  *SmartComputeResult
		}{{BuySide, buy}, {SellSide, sell}} {
			total := tc.res.TotalAmount
			back, err := SmartCompute(tc.side, qty, &total, nil, comm)
			if err != nil {
				t.Fatalf("%s: side %d SmartCompute(total %s) error = %v", trade, tc.side, total, err)
			}
			// The price is a quotient, so allow for its last decimal places.
			if diff := back.PricePerShare.Decimal().Sub(price).Abs(); diff.GreaterThan(alpacadecimal.New(1, -8)) {
				t.Fatalf("%s: side %d price from total %s = %s, want %s", trade, tc.side, total, back.PricePerShare, price)
			}
		}
	}
}

// HIGH-20: SmartCompute refuses a negative total, price or commission, and a
// commission that the trade cannot cover, on both sides. A total or price of
// $0 stays valid: shares received at no cost, or sold for nothing.
func TestSmartCompute_RefusesAmountsThatMoveCashTheWrongWay(t *testing.T) {
	t.Parallel()
	shares := types.MustNewQuantity("10")
	cases := []struct {
		name         string
		side         TradeSide
		total, price *types.Money
		commission   string
		wantErr      string // "" for accepted
		wantTotal    string
		wantPrice    string
	}{
		{"buy, negative total", BuySide, moneyPtr("-100"), nil, "0", "total amount must not be negative, got -100", "", ""},
		{"buy, negative price", BuySide, nil, moneyPtr("-5"), "0", "price per share must not be negative, got -5", "", ""},
		{"buy, negative commission", BuySide, moneyPtr("100"), nil, "-5", "commission must not be negative, got -5", "", ""},
		{"buy, $0 total and a commission", BuySide, moneyPtr("0"), nil, "5", "commission (5) must be less than total amount (0)", "", ""},
		{"buy, $0 price and a commission", BuySide, nil, moneyPtr("0"), "5", "commission (5) must be less than total amount (5)", "", ""},
		{"sell, negative total", SellSide, moneyPtr("-100"), nil, "0", "total amount must not be negative, got -100", "", ""},
		{"sell, negative price", SellSide, nil, moneyPtr("-5"), "0", "price per share must not be negative, got -5", "", ""},
		{"sell, negative commission", SellSide, nil, moneyPtr("15"), "-5", "commission must not be negative, got -5", "", ""},
		{"sell, total below 0 after the commission", SellSide, moneyPtr("-10"), nil, "20", "total amount must not be negative, got -10", "", ""},
		{"sell, $0 total and a commission", SellSide, moneyPtr("0"), nil, "10", "commission (10) must be less than gross proceeds (10)", "", ""},
		{"sell, $0 price and a commission", SellSide, nil, moneyPtr("0"), "10", "commission (10) must be less than gross proceeds (0)", "", ""},
		{"buy, $0 total", BuySide, moneyPtr("0"), nil, "0", "", "0", "0"},
		{"buy, $0 price", BuySide, nil, moneyPtr("0"), "0", "", "0", "0"},
		{"sell, $0 total", SellSide, moneyPtr("0"), nil, "0", "", "0", "0"},
		{"sell, $0 price", SellSide, nil, moneyPtr("0"), "0", "", "0", "0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := SmartCompute(tc.side, shares, tc.total, tc.price, types.MustNewMoney(tc.commission))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("SmartCompute() error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("SmartCompute() error = %v", err)
			}
			assertMoney(t, "total", got.TotalAmount, tc.wantTotal)
			assertMoney(t, "price per share", got.PricePerShare, tc.wantPrice)
		})
	}
}

// TestSmartCompute_SignProperty checks SmartCompute on random trades with
// signed prices and commissions against a model: a trade is valid when the
// commission and the price are not negative and, if there is a commission, a
// buy's shares cost more than $0 and a sell's gross proceeds are more than the
// commission. A valid trade's total and price are not negative, and the same
// trade entered by its total gets the same answer as entered by its price.
func TestSmartCompute_SignProperty(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(20, 0x7369676e))
	signed := func(maxUnits int64, scale int32) alpacadecimal.Decimal {
		switch rng.IntN(5) {
		case 0:
			return alpacadecimal.Zero
		case 1:
			return alpacadecimal.New(-1-rng.Int64N(maxUnits), -scale)
		default:
			return alpacadecimal.New(1+rng.Int64N(maxUnits), -scale)
		}
	}
	for i := range 5000 {
		side := TradeSide(rng.IntN(2))
		qty := types.MustNewQuantity(alpacadecimal.New(1+rng.Int64N(1_000_000), -int32(rng.IntN(4))).String())
		pps := types.NewMoneyFromDecimal(signed(100_000, 2))
		comm := types.NewMoneyFromDecimal(signed(50_000, 2))
		gross := pps.Mul(qty.Decimal())
		trade := fmt.Sprintf("trade %d: side %d, %s @ %s, commission %s", i, side, qty, pps, comm)

		want := !comm.IsNegative() && !pps.IsNegative()
		if want && comm.IsPositive() {
			if side == BuySide {
				want = gross.IsPositive()
			} else {
				want = gross.Cmp(comm) > 0
			}
		}

		byPrice, err := SmartCompute(side, qty, nil, &pps, comm)
		if (err == nil) != want {
			t.Fatalf("%s: by price error = %v, want valid = %v", trade, err, want)
		}
		if err == nil && (byPrice.TotalAmount.IsNegative() || byPrice.PricePerShare.IsNegative()) {
			t.Fatalf("%s: by price total %s, price %s: want neither negative", trade, byPrice.TotalAmount, byPrice.PricePerShare)
		}

		total := ComputeTotalAmount(side, qty, pps, comm)
		byTotal, err := SmartCompute(side, qty, &total, nil, comm)
		if (err == nil) != want {
			t.Fatalf("%s: by total %s error = %v, want valid = %v", trade, total, err, want)
		}
		if err != nil {
			continue
		}
		if byTotal.TotalAmount.IsNegative() || byTotal.PricePerShare.IsNegative() {
			t.Fatalf("%s: by total %s price %s: want neither negative", trade, byTotal.TotalAmount, byTotal.PricePerShare)
		}
		// The price from the total is a quotient: allow for its last places.
		if diff := byTotal.PricePerShare.Sub(pps).Decimal().Abs(); diff.GreaterThan(alpacadecimal.New(1, -8)) {
			t.Fatalf("%s: price from total %s = %s, want %s", trade, total, byTotal.PricePerShare, pps)
		}
	}
}
