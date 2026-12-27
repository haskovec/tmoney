package app

import (
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/report"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/types"
)

// TestNetWorth_AutoPostedTransferAhead is the case of HIGH-28. A monthly
// transfer of 300 between a checking account and a brokerage, due in 5 days
// with 7 days of lead, is posted today with both legs dated in 5 days. The
// net worth as of today left out the checking leg and counted the brokerage
// leg, so a transfer to the brokerage added 300 and a transfer from it took
// 300 away. Today's net worth must not change, the account figures must give
// the same total, and as of the due date the money is in the other account.
func TestNetWorth_AutoPostedTransferAhead(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		toBrokerage            bool
		checkingDue, brokerDue string
	}{
		{"checking to brokerage", true, "700.00", "800.00"},
		{"brokerage to checking", false, "1300.00", "200.00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := NewServices(createTestDB(t))
			opened := types.Today().AddDays(-30)
			checking := account.NewAccount("Contoso Checking", account.TypeChecking, "USD", types.MustNewMoney("1000.00"), opened)
			brokerage := account.NewAccount("Northwind Brokerage", account.TypeInvestment, "USD", types.MustNewMoney("500.00"), opened)
			for _, a := range []*account.Account{checking, brokerage} {
				if err := svc.Account.Create(t.Context(), a); err != nil {
					t.Fatal(err)
				}
			}
			from, to := checking, brokerage
			if !tc.toBrokerage {
				from, to = brokerage, checking
			}
			due := types.Today().AddDays(5)
			st := scheduled.NewTransactionWithAmount(from.ID, scheduled.FrequencyMonthly, due, types.MustNewMoney("-300.00"))
			st.SetTransfer(to.ID)
			st.SetAutoPost(true)
			st.SetPostLeadDays(7)
			if err := svc.Scheduled.Create(t.Context(), st); err != nil {
				t.Fatalf("create the schedule: %v", err)
			}
			summary, err := svc.Scheduled.AutoPost(t.Context())
			if err != nil {
				t.Fatalf("auto-post: %v", err)
			}
			if summary.PostedCount != 1 {
				t.Fatalf("auto-post posted %d occurrences, want 1", summary.PostedCount)
			}

			nw, err := svc.Report.NetWorthReport(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if got, want := onlyTotal(t, nw).NetWorth, types.MustNewMoney("1500.00"); !got.Equal(want) {
				t.Errorf("today's net worth = %s, want %s: a transfer posted ahead of its date moves no net worth", got, want)
			}

			figs, err := svc.Report.AccountFigures(t.Context(), []*account.Account{checking, brokerage})
			if err != nil {
				t.Fatal(err)
			}
			for i, want := range []string{"1000.00", "500.00"} {
				if !figs[i].Displayed.Equal(types.MustNewMoney(want)) {
					t.Errorf("today's figure of account %d = %s, want %s", i, figs[i].Displayed, want)
				}
			}
			if totals := report.TotalsByCurrency(figs); len(totals) != 1 || totals[0] != onlyTotal(t, nw) {
				t.Errorf("the account figures give %+v, the net worth report %+v", totals, nw.Totals)
			}

			onDue, err := svc.Report.NetWorthAsOf(t.Context(), due)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := onlyTotal(t, onDue).NetWorth, types.MustNewMoney("1500.00"); !got.Equal(want) {
				t.Errorf("net worth on the due date = %s, want %s", got, want)
			}
			balances := map[types.ID]types.Money{}
			for _, r := range onDue.Assets {
				balances[r.AccountID] = r.Balance
			}
			if got := balances[checking.ID]; !got.Equal(types.MustNewMoney(tc.checkingDue)) {
				t.Errorf("checking on the due date = %s, want %s", got, tc.checkingDue)
			}
			if got := balances[brokerage.ID]; !got.Equal(types.MustNewMoney(tc.brokerDue)) {
				t.Errorf("brokerage on the due date = %s, want %s", got, tc.brokerDue)
			}
		})
	}
}
