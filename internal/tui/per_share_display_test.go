package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

// The history of corporate actions shows a sub-cent cash amount per share
// with each of its places, not $0.00 (MED-20 review).
func TestFormatCorporateActionDetails_SubCentCash(t *testing.T) {
	target := security.NewSecurity("GOOG", "Alphabet", security.TypeStock)
	params, err := investment.MergerParams{ExchangeRatio: paramDec("0.5"), CashPerShare: paramDec("0.00015")}.ToJSON()
	if err != nil {
		t.Fatal(err)
	}
	ca := investment.NewCorporateAction(investment.ActionTypeMerger, types.NewID(), types.NewDate(2024, time.April, 15), params)
	ca.SetTargetSecurity(target.ID)
	got := formatCorporateActionDetails(ca, map[types.ID]*security.Security{target.ID: target})
	if !strings.Contains(got, "cash $0.00015/sh") {
		t.Errorf("details = %q, want cash $0.00015/sh", got)
	}
}

// The merger confirmation shows the cash, a lot's cost and a position's
// average per share with each place below 1 (MED-20 review).
func TestRenderMergerConfirmation_SubCentAmounts(t *testing.T) {
	tiny := types.MustNewMoney("0.00015")
	app := &App{
		mergerConfirm: mergerConfirmSurface{data: &mergerConfirmData{
			sourceTicker:  "PNNY",
			targetTicker:  "BIRC",
			exchangeRatio: paramDec("2.0"),
			cashPerShare:  paramDec("0.00015"),
			date:          "06/10/2024",
			accounts: []mergerAffectedAccount{
				{accountName: "Lots", trackLots: true, lots: []*investment.Lot{{
					BaseModel: types.NewBaseModel(), Shares: types.MustNewQuantity("1000000"),
					CostPerShare: tiny, PurchaseDate: types.NewDate(2024, 1, 15),
				}}},
				{accountName: "Average", position: &investment.Position{
					Shares: types.MustNewQuantity("1000000"), AverageCostPerShare: tiny,
				}},
			},
		}},
		styles: widget.NewStyles(),
		width:  100,
		height: 40,
	}
	got := app.renderMergerConfirmation()
	for _, want := range []string{"$0.00015/share", "shares @ $0.00015", "@ $0.00015 avg"} {
		if !strings.Contains(got, want) {
			t.Errorf("render does not contain %q:\n%s", want, got)
		}
	}
}
