package tui

import (
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// A new sell in an account that tracks lots takes its shares from the lots that
// were open on its date, not from one that a transfer brought in later.
func TestSubmitSellDialog_NewSell_UsesLotsOpenOnTheDate(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	a := NewApp(dbtest.New(t), nil)
	svc := a.services
	sec := security.NewSecurity("ACME", "Acme Index", security.TypeETF)
	if err := svc.Security.Create(t.Context(), sec); err != nil {
		t.Fatal(err)
	}
	newAccount := func(name string) *account.Account {
		t.Helper()
		acct := account.NewAccount(name, account.TypeInvestment, "USD", types.ZeroMoney, types.NewDate(2024, time.January, 1))
		acct.TrackLots = true
		if err := svc.Account.Create(t.Context(), acct); err != nil {
			t.Fatal(err)
		}
		return acct
	}
	buy := func(acct *account.Account, date types.Date) types.ID {
		t.Helper()
		total := types.MustNewMoney("1000.00")
		txn, err := svc.Investment.Buy(t.Context(), acct.ID, sec.ID, date, types.MustNewQuantity("10"), &total, nil, types.ZeroMoney, "")
		if err != nil {
			t.Fatal(err)
		}
		return txn.ID
	}
	acct, other := newAccount("Maple Invest Brokerage"), newAccount("Cedar Retirement IRA")
	buy(other, types.NewDate(2024, time.January, 5))
	own := buy(acct, types.NewDate(2024, time.March, 1))
	lots, err := svc.InvestmentValuation.ListOpenLots(t.Context(), other.ID, sec.ID)
	if err != nil || len(lots) != 1 {
		t.Fatalf("lots = %d, %v; want 1", len(lots), err)
	}
	if _, err := svc.Investment.TransferShares(t.Context(), other.ID, acct.ID, sec.ID, types.NewDate(2024, time.June, 3), types.MustNewQuantity("10"), "",
		[]investment.SellLotAllocation{{LotID: lots[0].ID, Shares: types.MustNewQuantity("10")}}); err != nil {
		t.Fatal(err)
	}

	a.sell = sellSurface{
		dlg:         buildSellDialog([]string{"ACME - Acme Index"}, nil, []types.ID{sec.ID}, nil, ""),
		data:        &sellDialogData{securities: []*security.Security{sec}},
		securityIDs: []types.ID{sec.ID},
	}
	a.investmentRegister.data = &investmentRegisterData{account: acct}
	fields := a.sell.dlg.Fields()
	fields[0].Value, fields[2].Value, fields[4].Value = "04/01/2024", "4", "110.00"
	_, cmd := a.submitSellDialog()
	if cmd == nil {
		t.Fatalf("the sell was not submitted: %q", fields[2].Error)
	}
	if msg, ok := savedReply(cmd()).(sellDialogSavedMsg); !ok {
		t.Fatalf("message = %#v, want a sellDialogSavedMsg", msg)
	}
	lots, err = svc.InvestmentValuation.ListOpenLots(t.Context(), acct.ID, sec.ID)
	if err != nil || len(lots) != 2 {
		t.Fatalf("lots = %d, %v; want 2", len(lots), err)
	}
	for _, lot := range lots {
		want := "10"
		if lot.SourceTransactionID == own {
			want = "6"
		}
		if lot.Shares.String() != want {
			t.Errorf("lot bought on %s = %s shares, want %s", lot.PurchaseDate, lot.Shares, want)
		}
	}
}
