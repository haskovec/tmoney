package account

import (
	"errors"
	"testing"
	"testing/quick"

	"github.com/alpacahq/alpacadecimal"

	"github.com/haskovec/tmoney/internal/types"
)

// maxRateUnits is 100% in the column's units: four decimal places.
const maxRateUnits = 100_0000

// rateFromUnits gives the rate n / 10^4 percentage points.
func rateFromUnits(n int64) types.Money {
	return types.NewMoneyFromDecimal(alpacadecimal.New(n, -4))
}

// assertStoredRate reads the account back and checks that the stored rate is
// exactly want.
func assertStoredRate(t *testing.T, svc *Service, id types.ID, want types.Money) {
	t.Helper()
	got, err := svc.GetByID(t.Context(), id)
	if err != nil {
		t.Fatalf("GetByID() error = %v", err)
	}
	if !got.InterestRate.Valid || !got.InterestRate.Money.Equal(want) {
		t.Fatalf("stored interest rate = %+v, want %s", got.InterestRate, want)
	}
}

// TestInterestRate_RatesOfTenPercentAndMore pins HIGH-01: the rate is stored
// in percentage points, and the column held at most 9.9999, so an APR of 10%
// or more failed with a conversion error on create and on update.
func TestInterestRate_RatesOfTenPercentAndMore(t *testing.T) {
	for _, tc := range []struct {
		name string
		typ  Type
		rate string
	}{
		{"just below the old limit", TypeLoan, "9.9999"},
		{"ten percent loan", TypeLoan, "10"},
		{"loan with four decimal places", TypeLoan, "12.3456"},
		{"credit card APR", TypeCreditCard, "29.99"},
		{"one hundred percent", TypeCreditCard, "100"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := createTestDB(t)
			svc := NewService(NewRepository(database), database)

			acct := NewAccount("Juniper "+tc.name, tc.typ, "USD", types.ZeroMoney, types.NewDate(2024, 1, 1))
			acct.SetInterestRate(types.MustNewMoney(tc.rate))
			if err := svc.Create(t.Context(), acct); err != nil {
				t.Fatalf("Create() with rate %s error = %v", tc.rate, err)
			}
			assertStoredRate(t, svc, acct.ID, types.MustNewMoney(tc.rate))
		})
	}

	t.Run("update raises a rate past ten percent", func(t *testing.T) {
		database := createTestDB(t)
		svc := NewService(NewRepository(database), database)

		acct := NewAccount("Juniper Auto Loan", TypeLoan, "USD", types.ZeroMoney, types.NewDate(2024, 1, 1))
		acct.SetInterestRate(types.MustNewMoney("6.5"))
		if err := svc.Create(t.Context(), acct); err != nil {
			t.Fatalf("Create() error = %v", err)
		}
		acct.SetInterestRate(types.MustNewMoney("18.75"))
		if err := svc.Update(t.Context(), acct); err != nil {
			t.Fatalf("Update() to 18.75 error = %v", err)
		}
		assertStoredRate(t, svc, acct.ID, types.MustNewMoney("18.75"))
	})
}

// TestInterestRate_EveryValidRateRoundTrips is the property behind HIGH-01:
// every rate that validation accepts (0 to 100, at the column's four decimal
// places) is stored and read back exactly, and every rate above 100 is
// refused by validation, not by the database.
func TestInterestRate_EveryValidRateRoundTrips(t *testing.T) {
	database := createTestDB(t)
	svc := NewService(NewRepository(database), database)

	acct := NewAccount("Juniper Mortgage", TypeLoan, "USD", types.ZeroMoney, types.NewDate(2024, 1, 1))
	acct.SetInterestRate(types.ZeroMoney)
	if err := svc.Create(t.Context(), acct); err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	stores := func(n uint32) bool {
		rate := rateFromUnits(int64(n % (maxRateUnits + 1)))
		acct.SetInterestRate(rate)
		if err := svc.Update(t.Context(), acct); err != nil {
			t.Logf("Update() with rate %s error = %v", rate, err)
			return false
		}
		got, err := svc.GetByID(t.Context(), acct.ID)
		if err != nil {
			t.Logf("GetByID() error = %v", err)
			return false
		}
		if !got.InterestRate.Valid || !got.InterestRate.Money.Equal(rate) {
			t.Logf("rate %s stored as %+v", rate, got.InterestRate)
			return false
		}
		return true
	}
	if err := quick.Check(stores, nil); err != nil {
		t.Error(err)
	}

	refusesAbove100 := func(n uint16) bool {
		rate := rateFromUnits(maxRateUnits + 1 + int64(n))
		acct.SetInterestRate(rate)
		_, ok := errors.AsType[*types.ServiceValidationError](svc.Update(t.Context(), acct))
		if !ok {
			t.Logf("rate %s was not refused by validation", rate)
		}
		return ok
	}
	if err := quick.Check(refusesAbove100, nil); err != nil {
		t.Error(err)
	}
}
