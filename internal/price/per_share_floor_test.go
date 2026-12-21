package price

import (
	"errors"
	"math/rand"
	"strings"
	"testing"
	"testing/quick"

	"github.com/alpacahq/alpacadecimal"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// priceErrors returns the "price" errors of Validate for amount.
func priceErrors(amount types.Money) []string {
	p := NewPrice(types.NewID(), types.NewDate(2024, 3, 1), amount, SourceManual)
	var got []string
	for _, e := range p.Validate() {
		if e.Field == "price" {
			got = append(got, e.Message)
		}
	}
	return got
}

// Validate refuses a price that is above 0 but becomes 0 at
// types.PerSharePlaces (security_prices.price keeps 8 places). Before, the
// insert hit CHECK (price > 0) and gave a raw database error.
func TestPrice_Validate_RefusesAPriceThatRoundsToZero(t *testing.T) {
	for in, refused := range map[string]bool{
		"0.000000001":  true,
		"0.000000004":  true,
		"0.0000000049": true,
		"0.000000005":  false, // rounds half away from zero, to 0.00000001
		"0.00000001":   false,
		"0.00015":      false,
		"185.12":       false,
	} {
		got := priceErrors(types.MustNewMoney(in))
		if refused != (len(got) > 0) {
			t.Errorf("Validate(price %s) errors = %q, want refused = %v", in, got, refused)
		}
		if refused && (len(got) != 1 || !strings.Contains(got[0], "at least 0.000000005")) {
			t.Errorf("Validate(price %s) errors = %q, want one error that names the smallest price", in, got)
		}
	}
	if got := priceErrors(types.MustNewMoney("-0.000000001")); len(got) != 1 || got[0] != "must be positive" {
		t.Errorf("Validate(price -0.000000001) errors = %q, want [must be positive]", got)
	}
}

// Around the edge: a positive price n × 10^-10 is refused exactly when it is
// below 0.000000005 (n < 50), the amounts that 8 places keep as 0.
func TestPrice_Validate_RoundingEdge_Property(t *testing.T) {
	prop := func(n uint16) bool {
		units := int64(n%200) + 1
		amount := types.NewMoneyFromDecimal(alpacadecimal.New(units, -10))
		refused := len(priceErrors(amount)) > 0
		if refused != (units < 50) {
			t.Logf("price %s: refused = %v, want %v", amount, refused, units < 50)
			return false
		}
		if refused == amount.IsPositivePerShare() {
			t.Logf("price %s: Validate and IsPositivePerShare disagree", amount)
			return false
		}
		return true
	}
	if err := quick.Check(prop, &quick.Config{MaxCount: 2000, Rand: rand.New(rand.NewSource(46))}); err != nil {
		t.Error(err)
	}
}

// isValidationError reports whether err is the validation error of Validate,
// and not a database error.
func isValidationError(err error) bool {
	_, ok := errors.AsType[*types.ServiceValidationError](err)
	return ok && strings.Contains(err.Error(), "at least 0.000000005")
}

// Each write of a price refuses a price that becomes 0 at 8 places with the
// validation error, and writes no row: add, update (the cleanup refetch),
// edit, import and refresh.
func TestService_EachPriceWriteRefusesAPriceThatRoundsToZero(t *testing.T) {
	tiny := types.MustNewMoney("0.000000004")
	date := types.NewDate(2024, 3, 1)

	t.Run("add", func(t *testing.T) {
		svc, secRepo := newPriceFloorService(t)
		sec := createTestSecurityForService(t, secRepo)
		if err := svc.AddPrice(NewPrice(sec.ID, date, tiny, SourceManual)); !isValidationError(err) {
			t.Errorf("AddPrice(0.000000004) error = %v, want the validation error", err)
		}
		wantNoPrice(t, svc, sec.ID)
	})
	t.Run("update", func(t *testing.T) {
		svc, secRepo := newPriceFloorService(t)
		sec := createTestSecurityForService(t, secRepo)
		if err := svc.UpdatePrice(NewPrice(sec.ID, date, tiny, SourceAPI)); !isValidationError(err) {
			t.Errorf("UpdatePrice(0.000000004) error = %v, want the validation error", err)
		}
		wantNoPrice(t, svc, sec.ID)
	})
	t.Run("edit", func(t *testing.T) {
		svc, secRepo := newPriceFloorService(t)
		sec := createTestSecurityForService(t, secRepo)
		p := NewPrice(sec.ID, date, types.MustNewMoney("0.00015"), SourceManual)
		if err := svc.AddPrice(p); err != nil {
			t.Fatalf("AddPrice(0.00015) error = %v", err)
		}
		edited := *p
		edited.Price = tiny
		if err := svc.EditPrice(&edited); !isValidationError(err) {
			t.Errorf("EditPrice(0.000000004) error = %v, want the validation error", err)
		}
		stored, err := svc.GetBySecurityAndDate(sec.ID, date)
		if err != nil {
			t.Fatalf("GetBySecurityAndDate() error = %v", err)
		}
		if !stored.Price.Equal(types.MustNewMoney("0.00015")) {
			t.Errorf("stored price after the refused edit = %s, want 0.00015", stored.Price)
		}
	})
	t.Run("import", func(t *testing.T) {
		svc, secRepo := newPriceFloorService(t)
		sec := createTestSecurityForService(t, secRepo)
		_, err := svc.BulkImport([]*Price{NewPrice(sec.ID, date, tiny, SourceImport)}, false)
		if !isValidationError(err) {
			t.Errorf("BulkImport(0.000000004) error = %v, want the validation error", err)
		}
		wantNoPrice(t, svc, sec.ID)
	})
	t.Run("refresh", func(t *testing.T) {
		svc, fp, secRepo := setupRefreshTest(t)
		sec := mustCreateSecurity(t, secRepo, "PNNY", "USD")
		fp.quotes["PNNY"] = quoteUSD("2024-03-01", "0.000000004")
		result, err := svc.RefreshPrices("fake", nil)
		if err != nil {
			t.Fatalf("RefreshPrices() error = %v", err)
		}
		if len(result.Entries) != 1 || result.Entries[0].Outcome != OutcomeFailed ||
			result.Entries[0].Error == nil || !strings.Contains(result.Entries[0].Error.Error(), "at least 0.000000005") {
			t.Errorf("RefreshPrices() entries = %+v, want one failed entry with the validation error", result.Entries)
		}
		wantNoPrice(t, svc, sec.ID)
	})
}

func newPriceFloorService(t *testing.T) (*Service, *security.Repository) {
	t.Helper()
	database := createTestDB(t)
	secRepo := security.NewRepository(database)
	return NewService(NewRepository(database), secRepo, database), secRepo
}

func wantNoPrice(t *testing.T, svc *Service, securityID types.ID) {
	t.Helper()
	got, err := svc.GetPriceHistory(securityID, nil, nil)
	if err != nil {
		t.Fatalf("GetPriceHistory() error = %v", err)
	}
	if len(got) != 0 {
		t.Errorf("stored prices = %d, want 0", len(got))
	}
}
