package tui

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"testing/quick"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

// moneyFieldValue keeps each place that a money column keeps, so the text
// reads back as the stored value; it shows 2 places when the value has no
// more; and it rounds a value with more than 4 places to 4, half away from
// zero, as the database rounds it.
func TestMoneyFieldValue_Property(t *testing.T) {
	prop := func(units int64, scale uint8) bool {
		places := int32(scale % 7) // 0 to 6 places
		m := types.NewMoneyFromDecimal(types.NewMoneyFromInt(units).Decimal().Shift(-places))
		v := moneyFieldValue(m)
		back, err := types.NewMoney(v)
		if err != nil {
			t.Logf("moneyFieldValue(%s) = %q does not parse: %v", m, v, err)
			return false
		}
		if want := m.Decimal().Round(4); !back.Decimal().Equal(want) {
			t.Logf("moneyFieldValue(%s) = %q, reads back as %s, want %s", m, v, back, want)
			return false
		}
		dot := strings.IndexByte(v, '.')
		if dot < 0 || len(v)-dot-1 < 2 || len(v)-dot-1 > 4 {
			t.Logf("moneyFieldValue(%s) = %q, want 2 to 4 places", m, v)
			return false
		}
		return true
	}
	if err := quick.Check(prop, &quick.Config{MaxCount: 5000, Rand: rand.New(rand.NewSource(0x4849474834320a))}); err != nil {
		t.Error(err)
	}
}

func TestMoneyFieldValue_Examples(t *testing.T) {
	for in, want := range map[string]string{
		"1850":               "1850.00",
		"185.5":              "185.50",
		"185.1234":           "185.1234",
		"185.1230":           "185.123",
		"5.125":              "5.125",
		"-100.1234":          "-100.1234",
		"0.0001":             "0.0001",
		"185.50999450683594": "185.51",
		"12.34565":           "12.3457",
		"-12.34565":          "-12.3457",
		"123456789012345.12": "123456789012345.12",
	} {
		if got := moneyFieldValue(types.MustNewMoney(in)); got != want {
			t.Errorf("moneyFieldValue(%s) = %q, want %q", in, got, want)
		}
	}
}

// perShareFieldValue keeps each place that a per-share column keeps
// (types.PerSharePlaces), so a price below one cent reads back as stored
// (MED-20); it shows 2 places when the value has no more.
func TestPerShareFieldValue_Property(t *testing.T) {
	prop := func(units int64, scale uint8) bool {
		places := int32(scale % 11) // 0 to 10 places
		m := types.NewMoneyFromDecimal(types.NewMoneyFromInt(units).Decimal().Shift(-places))
		v := perShareFieldValue(m)
		back, err := types.NewMoney(v)
		if err != nil {
			t.Logf("perShareFieldValue(%s) = %q does not parse: %v", m, v, err)
			return false
		}
		if want := m.Decimal().Round(types.PerSharePlaces); !back.Decimal().Equal(want) {
			t.Logf("perShareFieldValue(%s) = %q, reads back as %s, want %s", m, v, back, want)
			return false
		}
		dot := strings.IndexByte(v, '.')
		if dot < 0 || len(v)-dot-1 < 2 || len(v)-dot-1 > types.PerSharePlaces {
			t.Logf("perShareFieldValue(%s) = %q, want 2 to %d places", m, v, types.PerSharePlaces)
			return false
		}
		return true
	}
	if err := quick.Check(prop, &quick.Config{MaxCount: 5000, Rand: rand.New(rand.NewSource(46))}); err != nil {
		t.Error(err)
	}
}

func TestPerShareFieldValue_Examples(t *testing.T) {
	for in, want := range map[string]string{
		"185":         "185.00",
		"185.1234":    "185.1234",
		"0.00015":     "0.00015",
		"0.123456789": "0.12345679",
		"0.000000005": "0.00000001",
	} {
		if got := perShareFieldValue(types.MustNewMoney(in)); got != want {
			t.Errorf("perShareFieldValue(%s) = %q, want %q", in, got, want)
		}
	}
}

// The price field of each edit form shows a price below one cent with each
// of its places. At 4 places a buy at $0.00015 a share showed $0.0002, and
// Save wrote that back (MED-20).
func TestInvEditForms_ShowASubCentPrice(t *testing.T) {
	tiny := types.NullableMoney{Money: types.MustNewMoney("0.00015"), Valid: true}
	secIDs := []types.ID{types.NewID()}
	trade := &investment.Transaction{
		BaseModel:     types.NewBaseModel(),
		Date:          types.NewDate(2024, time.March, 1),
		SecurityID:    types.NullableID{ID: secIDs[0], Valid: true},
		Shares:        types.NullableQuantity{Quantity: types.MustNewQuantity("1000000"), Valid: true},
		TotalAmount:   types.MustNewMoney("-150"),
		PricePerShare: tiny,
	}
	sec := security.NewSecurity("PNNY", "Penny Fund", security.TypeStock)
	opts := []string{"PNNY - Penny Fund"}
	cases := map[string]string{
		"buy":             invEditFieldValues(buildBuyDialog(opts, trade, secIDs), 4)[0],
		"sell":            invEditFieldValues(buildSellDialog(opts, trade, secIDs, nil, ""), 4)[0],
		"fee liquidation": invEditFieldValues(buildFeeLiquidationDialog(opts, trade, secIDs), 4)[0],
		"reinvest":        invEditFieldValues(buildReinvestDividendDialog(opts, trade, secIDs), 4)[0],
		"price":           invEditFieldValues(buildEditPriceDialog(sec, price.NewPrice(sec.ID, types.NewDate(2024, time.March, 1), tiny.Money, price.SourceManual)), 1)[0],
	}
	for name, got := range cases {
		if got != "0.00015" {
			t.Errorf("%s form price = %q, want 0.00015", name, got)
		}
	}
}

// Each edit form shows a stored money value with each of its places. The
// forms showed 2 places (fmt "%.2f"), and Save wrote the rounded value back:
// an edit of a buy at 185.1234 changed its price, and an interest rate of
// 5.125 became 5.12 (verified).
func TestInvEditForms_ShowEachStoredPlace(t *testing.T) {
	m := types.MustNewMoney("1234.5678")
	nm := types.NullableMoney{Money: m, Valid: true}
	secIDs := []types.ID{types.NewID()}
	trade := &investment.Transaction{
		BaseModel:     types.NewBaseModel(),
		Date:          types.NewDate(2024, time.March, 1),
		SecurityID:    types.NullableID{ID: secIDs[0], Valid: true},
		Shares:        types.NullableQuantity{Quantity: types.MustNewQuantity("3"), Valid: true},
		TotalAmount:   m.Neg(),
		PricePerShare: nm,
		Commission:    nm,
	}
	acct := account.NewAccount("Cedar Card", account.TypeCreditCard, "USD", m, types.NewDate(2024, time.January, 1))
	acct.CreditLimit, acct.InterestRate = nm, types.NullableMoney{Money: types.MustNewMoney("5.125"), Valid: true}
	st := scheduled.NewTransaction(types.NewID(), scheduled.FrequencyMonthly, types.NewDate(2024, time.January, 1))
	st.Amount = nm
	sec := security.NewSecurity("PLCS", "Places Fund", security.TypeMutualFund)

	opts := []string{"PLCS - Places Fund"}
	cases := map[string]struct {
		values []string
		want   []string
	}{
		"buy":             {invEditFieldValues(buildBuyDialog(opts, trade, secIDs), 3, 4, 5), []string{"1234.5678", "1234.5678", "1234.5678"}},
		"sell":            {invEditFieldValues(buildSellDialog(opts, trade, secIDs, nil, ""), 3, 4, 5), []string{"1234.5678", "1234.5678", "1234.5678"}},
		"fee liquidation": {invEditFieldValues(buildFeeLiquidationDialog(opts, trade, secIDs), 3, 4, 5), []string{"1234.5678", "1234.5678", "1234.5678"}},
		"reinvest":        {invEditFieldValues(buildReinvestDividendDialog(opts, trade, secIDs), 3, 4), []string{"1234.5678", "1234.5678"}},
		"dividend":        {invEditFieldValues(buildDividendDialog(opts, trade, secIDs), 2), []string{"1234.5678"}},
		"cash":            {invEditFieldValues(buildCashOperationDialog("Deposit", trade), 1), []string{"1234.5678"}},
		"account":         {invEditFieldValues(buildEditAccountDialog(acct), acctFieldOpeningBalance, acctFieldCreditLimit, acctFieldInterestRate), []string{"1234.5678", "1234.5678", "5.125"}},
		"schedule":        {invEditFieldValues(buildEditScheduledDialog(st, []string{"Checking"}, []types.ID{st.AccountID}, []string{"(None)"}, []types.ID{types.NilID}, nil), schedFieldAmount), []string{"1234.5678"}},
		"price":           {invEditFieldValues(buildEditPriceDialog(sec, price.NewPrice(sec.ID, types.NewDate(2024, time.March, 1), m, price.SourceManual)), 1), []string{"1234.5678"}},
	}
	for name, c := range cases {
		if fmt.Sprint(c.values) != fmt.Sprint(c.want) {
			t.Errorf("%s form = %v, want %v", name, c.values, c.want)
		}
	}
}

// invEditFieldValues gives the values of the fields at the indexes.
func invEditFieldValues(d *dialog.Dialog, idx ...int) []string {
	var out []string
	for _, i := range idx {
		out = append(out, d.Fields()[i].Value)
	}
	return out
}

// The Change to Transfer form of a deposit shows its amount with each place.
func TestInvEditChangeToTransfer_ShowsEachStoredPlace(t *testing.T) {
	a, _, _, _, _ := newReplaceEnv(t, func(svc *app.Services, _ *db.DB, acctID types.ID) *investment.Transaction {
		dep, err := svc.Investment.Deposit(t.Context(), acctID, types.NewDate(2019, time.December, 19), types.MustNewMoney("250.1234"), "")
		if err != nil {
			t.Fatal(err)
		}
		return dep
	})
	dispatchType(t, a, investment.TransactionTypeTransferCash)
	if got := a.transfer.dlg.Fields()[2].Value; got != "250.1234" {
		t.Errorf("Amount = %q, want 250.1234", got)
	}
}

// A Save with no change of the edit of a buy keeps each stored place: the
// price, the total and the commission.
func TestInvEditBuy_SaveUnchangedKeepsEachPlace(t *testing.T) {
	a := newInvEditApp(t)
	acct := newInvEditAccount(t, a, "Maple Brokerage", false)
	sec := newInvEditSecurity(t, a, "PLCB")
	p := types.MustNewMoney("185.1234")
	buy, err := a.services.Investment.Buy(t.Context(), acct.ID, sec.ID, types.NewDate(2024, time.February, 1), types.MustNewQuantity("3"), nil, &p, types.MustNewMoney("4.995"), "")
	if err != nil {
		t.Fatal(err)
	}
	openInvEditDialog(t, a, acct, buy, investment.TransactionTypeBuy)
	saved, err := a.services.InvestmentValuation.GetTransaction(t.Context(), saveInvEditDialog(t, a, investment.TransactionTypeBuy))
	if err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprintf("%s %s %s", saved.TotalAmount, saved.PricePerShare.Money, saved.Commission.Money)
	if want := fmt.Sprintf("%s %s %s", buy.TotalAmount, buy.PricePerShare.Money, buy.Commission.Money); got != want {
		t.Errorf("total, price, commission after the edit = %s, want %s", got, want)
	}
}

// A price lookup fills the Price field with the quote at the places that a
// price keeps (types.PerSharePlaces), not 2: a refresh stores the same quote
// at those places.
func TestInvEditPriceLookups_FillEachStoredPlace(t *testing.T) {
	t.Run("price dialog", func(t *testing.T) {
		app, fp, secs := setupRefreshTUITest(t, "LKUP")
		fp.quotes["LKUP"] = &price.Quote{Date: types.NewDate(2024, time.July, 31), Price: types.MustNewMoney("12.345678905"), Currency: "USD"}
		app.price = newPriceSurface(buildAddPriceDialog(secs[0]), priceDialogModeAdd, secs[0], types.NilID)
		app.price.dlg.Fields()[0].Value = "2024-07-31"
		_, cmd := app.startPriceLookup()
		app.handlePriceLookupResult(cmd().(priceLookupResultMsg))
		if got := app.price.dlg.Fields()[1].Value; got != "12.34567891" {
			t.Errorf("Price = %q, want 12.34567891", got)
		}
	})
	t.Run("spin-off dialog", func(t *testing.T) {
		ids := []types.ID{types.NewID()}
		a := &App{
			statusbar: widget.NewStatusBar(),
			spinOff: spinOffSurface{modalSurface: modalSurface{dlg: buildSpinOffDialog([]string{"LKUP - Lookup Fund"}, ids, nil)},
				securityIDs: ids},
		}
		asked, _ := a.spinOff.lookupInput()
		a.handleSpinOffPriceLookupResult(spinOffPriceLookupMsg{asked: asked, price: types.MustNewMoney("5.844861235"), date: types.NewDate(2024, time.July, 31), currency: "USD"})
		if got := a.spinOff.dlg.Fields()[5].Value; got != "5.84486124" {
			t.Errorf("Spin-Off Price = %q, want 5.84486124", got)
		}
	})
}
