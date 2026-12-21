package price_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/cli"
	"github.com/haskovec/tmoney/internal/cli/clitest"
)

// price add refuses a price that becomes 0 at 8 places with the validation
// message, not the CHECK (price > 0) error of the database (MED-20 review).
func TestPriceAdd_PriceThatRoundsToZero(t *testing.T) {
	dbPath, _ := clitest.CreateTestDBWithSecurity(t)
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := cli.ExecuteWith([]string{"price", "add", "--ticker", "AAPL", "--date", "2024-01-15", "--price", "0.000000001", "--file", dbPath}, stdout, stderr)
	if err == nil || !strings.Contains(err.Error(), "at least 0.000000005") || strings.Contains(strings.ToLower(err.Error()), "constraint") {
		t.Errorf("price add --price 0.000000001 error = %v, want the validation message", err)
	}
}
