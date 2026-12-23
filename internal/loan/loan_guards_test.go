package loan

import (
	"errors"
	"testing"
	"testing/quick"

	"github.com/alpacahq/alpacadecimal"

	"github.com/haskovec/tmoney/internal/types"
)

// cents gives the money amount n / 100.
func cents(n int64) types.Money {
	return types.NewMoneyFromDecimal(alpacadecimal.New(n, -2))
}

func TestSplitPayment_RefusesPaidOffBalance(t *testing.T) {
	for _, owed := range []string{"0", "-0.01", "-500"} {
		for _, apr := range []string{"0", "6.5"} {
			interest, principal, final, err := SplitPayment(m(owed), m(apr), m("100"))
			if !errors.Is(err, ErrPaidOff) {
				t.Errorf("owed=%s apr=%s: error = %v, want ErrPaidOff", owed, apr, err)
			}
			if !interest.IsZero() || !principal.IsZero() || final {
				t.Errorf("owed=%s apr=%s: got %s, %s, %v with the error, want zeros",
					owed, apr, interest, principal, final)
			}
		}
	}
}

func TestNegativeRateIsRefused(t *testing.T) {
	apr := m("-0.0001")
	if _, _, _, err := SplitPayment(m("1000"), apr, m("100")); !errors.Is(err, ErrNegativeRate) {
		t.Errorf("SplitPayment error = %v, want ErrNegativeRate", err)
	}
	if _, err := Payment(m("1000"), apr, 12); !errors.Is(err, ErrNegativeRate) {
		t.Errorf("Payment error = %v, want ErrNegativeRate", err)
	}
	proj, err := Project(m("1000"), apr, m("100"), types.ZeroMoney, types.MustParseDate("2027-01-15"), 15)
	if !errors.Is(err, ErrNegativeRate) || len(proj.Rows) != 0 {
		t.Errorf("Project = %d rows, error %v; want no rows and ErrNegativeRate", len(proj.Rows), err)
	}
}

// TestProject_Properties checks each projection for the rules that hold for any
// loan: the first payment is on the next date, the dates only go forward, no
// interest is negative, and the principal parts add up to the balance owed.
func TestProject_Properties(t *testing.T) {
	property := func(owedN, extraN uint32, aprN uint16, dayN uint16, domN uint8) bool {
		owed := cents(int64(owedN%50_000_000) + 1)                                   // $0.01 to $500,000
		apr := types.NewMoneyFromDecimal(alpacadecimal.New(int64(aprN)%300_000, -4)) // 0% to 6.5535%
		next := types.Date(types.MustParseDate("2027-01-01").Time().AddDate(0, 0, int(dayN%1500)))
		dom := int(domN%33) - 1 // -1 to 31, 0 included

		// A payment that covers the first interest and at least 1% of the balance.
		first := owed.Decimal().Mul(apr.Decimal()).Div(alpacadecimal.NewFromInt(1200)).Round(2)
		pi := types.NewMoneyFromDecimal(first).
			Add(cents(int64(owedN%50_000_000)/100 + 1 + int64(extraN%100_000)))

		proj, err := Project(owed, apr, pi, types.ZeroMoney, next, dom)
		if err != nil || proj.Truncated || len(proj.Rows) == 0 {
			t.Logf("owed=%s apr=%s pi=%s: %d rows, truncated=%v, err=%v",
				owed, apr, pi, len(proj.Rows), proj.Truncated, err)
			return false
		}
		if !proj.Rows[0].Date.Equal(next) {
			t.Logf("first date %s, want %s (day %d)", proj.Rows[0].Date, next, dom)
			return false
		}
		paid := types.ZeroMoney
		for i, r := range proj.Rows {
			paid = paid.Add(r.Principal)
			if r.Interest.IsNegative() || !r.Principal.IsPositive() {
				t.Logf("row %d: interest %s, principal %s", r.N, r.Interest, r.Principal)
				return false
			}
			if i > 0 && !r.Date.After(proj.Rows[i-1].Date) {
				t.Logf("row %d: date %s is not after %s", r.N, r.Date, proj.Rows[i-1].Date)
				return false
			}
		}
		return paid.Equal(owed) && proj.Rows[len(proj.Rows)-1].BalanceAfter.IsZero()
	}
	if err := quick.Check(property, &quick.Config{MaxCount: 150}); err != nil {
		t.Error(err)
	}
}
