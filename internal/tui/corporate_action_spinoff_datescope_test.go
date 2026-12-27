package tui

import (
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// HIGH-17: a spin-off applies to the parent shares held on its date. The
// dialog derived the share ratio from the shares held now, so with shares
// bought after the date the ratio was too small, and the account got fewer
// shares of the new security than the statement said: 5 resulting shares over
// 20 held now gave a ratio of 0.25, so the 10 shares held on the date got
// 2.5, and 2 after the cash-in-lieu sale.
func TestSubmitSpinOffDialog_RatioFromSharesHeldOnTheDate(t *testing.T) {
	for _, trackLots := range []bool{true, false} {
		database := dbtest.New(t)
		svc := app.NewServices(database)
		acct := account.NewAccount("Brokerage", account.TypeInvestment, "USD", types.MustNewMoney("100000.00"), types.NewDate(2020, time.January, 1))
		acct.TrackLots = trackLots
		if err := svc.Account.Create(t.Context(), acct); err != nil {
			t.Fatalf("create account: %v", err)
		}
		parent := security.NewSecurity("PARN", "Parent Corp", security.TypeStock)
		child := security.NewSecurity("KIDS", "Kids Corp", security.TypeStock)
		for _, sec := range []*security.Security{parent, child} {
			if err := svc.Security.Create(t.Context(), sec); err != nil {
				t.Fatalf("create security: %v", err)
			}
		}
		buy := func(date types.Date, price string) {
			p := types.MustNewMoney(price)
			if _, err := svc.Investment.Buy(t.Context(), acct.ID, parent.ID, date, types.MustNewQuantity("10"), nil, &p, types.ZeroMoney, ""); err != nil {
				t.Fatalf("buy: %v", err)
			}
		}
		buy(types.NewDate(2024, time.January, 10), "100")
		if !trackLots {
			// An account that does not track lots and held shares on the date
			// cannot have a later row; another account bought these.
			other := account.NewAccount("Other", account.TypeInvestment, "USD", types.MustNewMoney("100000.00"), types.NewDate(2020, time.January, 1))
			other.TrackLots = false
			if err := svc.Account.Create(t.Context(), other); err != nil {
				t.Fatalf("create account: %v", err)
			}
			acct = other
		}
		buy(types.NewDate(2024, time.June, 2), "200")

		ids := []types.ID{parent.ID, child.ID}
		a := &App{services: *svc, db: database, undoManager: undo.NewManager()}
		a.spinOff.dlg = buildSpinOffDialog([]string{"PARN - Parent Corp", "KIDS - Kids Corp"}, ids, nil)
		a.spinOff.data = &spinOffDialogData{}
		a.spinOff.securityIDs = ids
		fields := a.spinOff.dlg.Fields()
		fields[0].SelectedIndex = 0
		fields[1].SelectedIndex = 1
		fields[2].Value = "03/01/2024"
		fields[3].Value = "5"
		fields[4].Value = "80"
		fields[5].Value = "10.00"

		_, cmd := a.submitSpinOffDialog()
		if cmd == nil {
			t.Fatal("the dialog did not submit")
		}
		if msg, ok := savedReply(cmd()).(spinOffDialogSavedMsg); !ok {
			t.Fatalf("track lots %t: submit gave %+v, want a spinOffDialogSavedMsg", trackLots, msg)
		}
		held, err := totalShares(svc.Investment, child.ID)
		if err != nil || held.String() != "5" {
			t.Errorf("track lots %t: shares of the new security = %s, %v; want the 5 of the statement", trackLots, held, err)
		}
	}
}
