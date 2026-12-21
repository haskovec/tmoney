package price

import (
	"bytes"
	"strings"
	"testing"

	pricedom "github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/types"
)

// The refresh table shows a price per share with the per-share rule: to the
// cent from 1 up, and each place below 1, so a quote of $0.00015 does not
// lose its digits (MED-20 review).
func TestPrintRefreshResult_PerSharePrice(t *testing.T) {
	var out bytes.Buffer
	printRefreshResult(&out, &pricedom.RefreshResult{Entries: []pricedom.RefreshEntry{
		{Ticker: "PNNY", Outcome: pricedom.OutcomeUpdated, Date: types.NewDate(2024, 3, 1), Price: types.MustNewMoney("0.00015")},
		{Ticker: "BIRC", Outcome: pricedom.OutcomeUpdated, Date: types.NewDate(2024, 3, 1), Price: types.MustNewMoney("185.123456")},
	}})
	for _, want := range []string{"0.00015", "185.12"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output does not contain %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "185.123456") {
		t.Errorf("output shows the quote with each place, want it to the cent:\n%s", out.String())
	}
}
