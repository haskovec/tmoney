package app

import (
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/alpacahq/alpacadecimal"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/report"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/types"
)

// TestNetWorthAsOf_Property checks the net worth report and the account
// figures against two models (HIGH-28). The register side of the report
// counted only the rows dated on or before the as-of date, but an investment
// account's cash counted every row. A transfer between the two ledgers that
// is posted ahead of its date (post_lead_days) has both legs dated after
// today, so the report counted it on the investment side only: a transfer of
// 300 from checking to a brokerage added 300 to today's net worth. The
// account figures (`account list`, `account balance`) counted every row on
// both sides, so `account balance` and `report net-worth` gave two net
// worths.
//
// Each case writes a random ledger in five accounts (checking, savings, a
// credit card, a brokerage and an HSA investment account), all in one
// currency: plain rows, transfers between any two of the accounts, cash-only
// rows of the investment accounts (deposits, withdrawals, interest, fees and
// dividends), buys and sells at $10 a share, paycheck rows whose split has a
// transfer line to an investment account, and voids of plain rows. A row that
// moves only cash can be dated up to 10 days after today; a trade cannot be
// dated after today (investment.Transaction.Validate). The report runs as of
// today, the days around it and random days from 45 days back to 12 days
// ahead. The models:
//
//   - Net worth as of a day is the opening balances plus the money that came
//     in or went out of the five accounts on or before that day. A transfer
//     between two of them, or the transfer line of a paycheck, moves no net
//     worth, and a trade at $10 a share is worth what it cost. This model
//     knows nothing of the two ledgers.
//   - An account's row is its figure as of the day: a register account's
//     rows that are not void and are dated on or before the day; an
//     investment account's cash rows dated on or before the day, plus every
//     buy and sell whatever its date, with its shares at $10
//     (investment.ValuationService.CashBalanceAsOf).
//
// The account figures, as of today, must give each account the same figure
// and the same totals as NetWorthReport. Each kind of row that the bug and
// the fix reach must come up.
func TestNetWorthAsOf_Property(t *testing.T) {
	cases := 12
	if testing.Short() {
		cases = 4
	}
	var cov netWorthCoverage
	for c := range cases {
		t.Run(fmt.Sprintf("case %d", c), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(uint64(c), 28))
			runNetWorthCase(t, rng, &cov)
		})
	}
	if testing.Short() || t.Failed() {
		return
	}
	for name, n := range map[string]int{
		"a register-investment transfer dated after a checked day":     cov.futureCrossTransfer,
		"a register-investment transfer dated after today":             cov.aheadCrossTransfer,
		"a paycheck line to an investment account after a checked day": cov.futurePaycheck,
		"a cash-only investment row after a checked day":               cov.futureCashOnly,
		"a trade after a checked day in the past":                      cov.tradeAfterPastDay,
		"a sell":                           cov.sell,
		"a void row":                       cov.void,
		"a register row dated after today": cov.aheadRegisterRow,
		"a transfer between two investment accounts": cov.investmentPair,
		"a report as of a past day":                  cov.pastDay,
		"a report as of a future day":                cov.futureDay,
	} {
		if n == 0 {
			t.Errorf("no case reached %s", name)
		}
	}
}

// netWorthCoverage counts the cases that reach each shape the test must
// check.
type netWorthCoverage struct {
	futureCrossTransfer, aheadCrossTransfer, futurePaycheck, futureCashOnly int
	tradeAfterPastDay, sell, void, aheadRegisterRow, investmentPair         int
	pastDay, futureDay                                                      int
}

// nwRow is one row that the ledger holds, as the models read it.
type nwRow struct {
	account  int         // index into nwLedger.accounts
	date     types.Date  // the row's date
	cash     types.Money // what the row adds to the account's cash
	shares   int64       // shares that a trade adds (a sell is negative)
	trade    bool        // a buy or a sell
	external types.Money // what the row adds to net worth: not a transfer between the accounts
	id       types.ID    // a plain register row's ID, which a void needs
	plain    bool        // a plain register row, which can be voided
	void     bool
	kind     string // what wrote the row, for the coverage
}

// nwLedger is the ledger of one case and the services that wrote it.
type nwLedger struct {
	svc      *Services
	accounts []*account.Account
	sec      *security.Security
	salary   *category.Category
	taxes    *category.Category
	rows     []*nwRow
}

const nwSharePrice = 10

// nwCents is an amount of cents as money.
func nwCents(cents int64) types.Money {
	return types.NewMoneyFromDecimal(alpacadecimal.New(cents, -2))
}

// nwShares is a whole number of shares.
func nwShares(n int64) types.Quantity {
	return types.NewQuantityFromDecimal(alpacadecimal.NewFromInt(n))
}

func runNetWorthCase(t *testing.T, rng *rand.Rand, cov *netWorthCoverage) {
	l := newNetWorthLedger(t, rng)
	today := types.Today()

	for range 8 + rng.IntN(10) {
		l.writeRandomRow(t, rng)
	}

	// The days to check: today and the days around it, and random days.
	days := []types.Date{today, today.AddDays(-1), today.AddDays(1)}
	for range 3 {
		days = append(days, today.AddDays(rng.IntN(58)-45))
	}
	if len(l.rows) > 0 {
		r := l.rows[rng.IntN(len(l.rows))]
		days = append(days, r.date, r.date.AddDays(-1))
	}

	for _, day := range days {
		l.checkNetWorth(t, day)
		l.cover(cov, day)
	}
	l.checkAccountFigures(t)
}

func newNetWorthLedger(t *testing.T, rng *rand.Rand) *nwLedger {
	t.Helper()
	svc := NewServices(createTestDB(t))
	opened := types.Today().AddDays(-60)
	money := func(maxCents int) types.Money {
		return nwCents(int64(rng.IntN(maxCents)))
	}
	l := &nwLedger{svc: svc}
	for _, a := range []struct {
		name    string
		typ     account.Type
		opening types.Money
	}{
		{"Contoso Checking", account.TypeChecking, money(200000)},
		{"Contoso Savings", account.TypeSavings, money(500000)},
		{"Fabrikam Visa", account.TypeCreditCard, money(50000).Neg()},
		{"Northwind Brokerage", account.TypeInvestment, money(300000)},
		{"Northwind HSA Invest", account.TypeHSAInvestment, money(100000)},
	} {
		acct := account.NewAccount(a.name, a.typ, "USD", a.opening, opened)
		if err := svc.Account.Create(t.Context(), acct); err != nil {
			t.Fatalf("create %s: %v", a.name, err)
		}
		l.accounts = append(l.accounts, acct)
	}
	l.sec = security.NewSecurity("IDXF", "Index Fund", security.TypeETF)
	if err := svc.Security.Create(t.Context(), l.sec); err != nil {
		t.Fatal(err)
	}
	l.salary = category.NewCategory("Salary", category.TypeIncome)
	l.taxes = category.NewCategory("Payroll Taxes", category.TypeExpense)
	for _, c := range []*category.Category{l.salary, l.taxes} {
		if err := svc.Category.Create(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
	return l
}

// The account indexes: 0-2 are register accounts, 3-4 investment accounts.
func (l *nwLedger) isInvestment(i int) bool { return l.accounts[i].Type.IsInvestmentType() }

// writeRandomRow writes one random row through the services and records what
// it wrote. A write that the services refuse (a sell short of shares) records
// nothing.
func (l *nwLedger) writeRandomRow(t *testing.T, rng *rand.Rand) {
	t.Helper()
	today := types.Today()
	cashDate := today.AddDays(rng.IntN(51) - 40) // a cash-only row: up to 10 days ahead
	tradeDate := today.AddDays(-rng.IntN(41))    // a trade: never after today
	amount := nwCents(int64(100 + rng.IntN(40000)))
	register := rng.IntN(3)
	invest := 3 + rng.IntN(2)

	switch rng.IntN(8) {
	case 0: // a plain register row, money in or out
		if rng.IntN(2) == 0 {
			amount = amount.Neg()
		}
		txn := transaction.NewTransaction(l.accounts[register].ID, cashDate, amount)
		if err := l.svc.Transaction.Create(t.Context(), txn); err != nil {
			t.Fatalf("create a plain row: %v", err)
		}
		l.rows = append(l.rows, &nwRow{account: register, date: cashDate, cash: amount, external: amount,
			id: txn.ID, plain: true, kind: "plain"})

	case 1, 2: // a transfer between two of the accounts
		from := rng.IntN(len(l.accounts))
		to := (from + 1 + rng.IntN(len(l.accounts)-1)) % len(l.accounts)
		if _, err := l.svc.Transfer.Create(t.Context(), transfer.Spec{
			FromAccountID: l.accounts[from].ID, ToAccountID: l.accounts[to].ID,
			Date: cashDate, Amount: amount,
		}); err != nil {
			t.Fatalf("transfer %s -> %s: %v", l.accounts[from].Name, l.accounts[to].Name, err)
		}
		kind := "transfer"
		if l.isInvestment(from) != l.isInvestment(to) {
			kind = "cross transfer"
		} else if l.isInvestment(from) {
			kind = "investment transfer"
		}
		l.rows = append(l.rows,
			&nwRow{account: from, date: cashDate, cash: amount.Neg(), external: types.ZeroMoney, kind: kind},
			&nwRow{account: to, date: cashDate, cash: amount, external: types.ZeroMoney, kind: kind})

	case 3: // a cash-only row of an investment account
		acct := l.accounts[invest].ID
		var err error
		signed := amount
		switch rng.IntN(5) {
		case 0:
			_, err = l.svc.Investment.Deposit(t.Context(), acct, cashDate, amount, "")
		case 1:
			_, err = l.svc.Investment.Withdrawal(t.Context(), acct, cashDate, amount, "")
			signed = amount.Neg()
		case 2:
			_, err = l.svc.Investment.Interest(t.Context(), acct, cashDate, amount, "")
		case 3:
			_, err = l.svc.Investment.Fee(t.Context(), acct, cashDate, amount, "")
			signed = amount.Neg()
		case 4:
			_, err = l.svc.Investment.Dividend(t.Context(), acct, l.sec.ID, cashDate, amount, "")
		}
		if err != nil {
			t.Fatalf("cash-only row: %v", err)
		}
		l.rows = append(l.rows, &nwRow{account: invest, date: cashDate, cash: signed, external: signed, kind: "cash only"})

	case 4: // a buy at $10 a share
		n := int64(1 + rng.IntN(20))
		total := nwCents(n * nwSharePrice * 100)
		if _, err := l.svc.Investment.Buy(t.Context(), l.accounts[invest].ID, l.sec.ID, tradeDate,
			nwShares(n), &total, nil, types.ZeroMoney, ""); err != nil {
			t.Fatalf("buy: %v", err)
		}
		l.rows = append(l.rows, &nwRow{account: invest, date: tradeDate, cash: total.Neg(), shares: n,
			trade: true, external: types.ZeroMoney, kind: "buy"})

	case 5: // a sell at $10 a share, which a ledger short of shares refuses
		n := int64(1 + rng.IntN(10))
		total := nwCents(n * nwSharePrice * 100)
		if _, err := l.svc.Investment.Sell(t.Context(), l.accounts[invest].ID, l.sec.ID, tradeDate,
			nwShares(n), &total, nil, types.ZeroMoney, "", nil); err != nil {
			return
		}
		l.rows = append(l.rows, &nwRow{account: invest, date: tradeDate, cash: total, shares: -n,
			trade: true, external: types.ZeroMoney, kind: "sell"})

	case 6: // a paycheck: gross pay, taxes and a transfer line to an investment account
		gross := nwCents(int64(200000 + rng.IntN(300000)))
		tax := nwCents(int64(10000 + rng.IntN(40000)))
		line := nwCents(int64(5000 + rng.IntN(30000)))
		net := gross.Sub(tax).Sub(line)
		parent := transaction.NewTransaction(l.accounts[0].ID, cashDate, net)
		splits := []*transaction.Split{
			transaction.NewSplit(parent.ID, l.salary.ID, gross),
			transaction.NewSplit(parent.ID, l.taxes.ID, tax.Neg()),
			{
				BaseModel:         types.NewBaseModel(),
				TransactionID:     parent.ID,
				Amount:            line.Neg(),
				TransferAccountID: types.NullableID{ID: l.accounts[invest].ID, Valid: true},
			},
		}
		if err := l.svc.Transaction.CreateWithSplits(t.Context(), parent, splits); err != nil {
			t.Fatalf("paycheck: %v", err)
		}
		l.rows = append(l.rows,
			&nwRow{account: 0, date: cashDate, cash: net, external: gross.Sub(tax), kind: "paycheck"},
			&nwRow{account: invest, date: cashDate, cash: line, external: types.ZeroMoney, kind: "paycheck line"})

	case 7: // a void of a plain row
		var plain []*nwRow
		for _, r := range l.rows {
			if r.plain && !r.void {
				plain = append(plain, r)
			}
		}
		if len(plain) == 0 {
			return
		}
		r := plain[rng.IntN(len(plain))]
		if err := l.svc.Transaction.VoidTransaction(t.Context(), r.id); err != nil {
			t.Fatalf("void: %v", err)
		}
		r.void = true
	}
}

// modelFigure is an account's figure as of day, by the second model.
func (l *nwLedger) modelFigure(i int, day types.Date) types.Money {
	total := l.accounts[i].OpeningBalance
	var shares int64
	for _, r := range l.rows {
		if r.account != i || r.void {
			continue
		}
		if r.trade || !r.date.After(day) {
			total = total.Add(r.cash)
		}
		shares += r.shares
	}
	return total.Add(nwCents(shares * nwSharePrice * 100))
}

// modelNetWorth is the net worth as of day, by the first model.
func (l *nwLedger) modelNetWorth(day types.Date) types.Money {
	total := types.ZeroMoney
	for _, a := range l.accounts {
		total = total.Add(a.OpeningBalance)
	}
	for _, r := range l.rows {
		if !r.void && !r.date.After(day) {
			total = total.Add(r.external)
		}
	}
	return total
}

func (l *nwLedger) checkNetWorth(t *testing.T, day types.Date) {
	t.Helper()
	nw, err := l.svc.Report.NetWorthAsOf(t.Context(), day)
	if err != nil {
		t.Fatalf("NetWorthAsOf(%s): %v", day, err)
	}
	if !nw.AsOfDate.Equal(day) {
		t.Errorf("as of %s: the report is dated %s", day, nw.AsOfDate)
	}
	rows := map[types.ID]report.AccountBalance{}
	for _, r := range append(append([]report.AccountBalance{}, nw.Assets...), nw.Liabilities...) {
		rows[r.AccountID] = r
	}
	sum := types.ZeroMoney
	for i, a := range l.accounts {
		r, ok := rows[a.ID]
		if !ok {
			t.Errorf("as of %s: %s is not in the report", day, a.Name)
			continue
		}
		if r.Err != nil {
			t.Errorf("as of %s: %s: %v", day, a.Name, r.Err)
			continue
		}
		want := l.modelFigure(i, day)
		if !r.Balance.Equal(want) {
			t.Errorf("as of %s: %s = %s, want %s\n%s", day, a.Name, r.Balance, want, l.describe(i))
		}
		sum = sum.Add(want)
	}
	if len(nw.Totals) != 1 {
		t.Fatalf("as of %s: %d totals, want 1", day, len(nw.Totals))
	}
	want := l.modelNetWorth(day)
	if got := nw.Totals[0].NetWorth; !got.Equal(want) {
		t.Errorf("as of %s: net worth = %s, want %s (the money in and out by then)", day, got, want)
	}
	if !sum.Equal(want) {
		t.Fatalf("the two models do not agree as of %s: %s and %s", day, sum, want)
	}
	if past := day.Before(types.Today()); nw.InvestmentAsOfApproximate != past {
		t.Errorf("as of %s: InvestmentAsOfApproximate = %v, want %v", day, nw.InvestmentAsOfApproximate, past)
	}
}

// checkAccountFigures checks that the account figures are the figures of the
// net worth report as of today, and give its totals.
func (l *nwLedger) checkAccountFigures(t *testing.T) {
	t.Helper()
	today := types.Today()
	figs, err := l.svc.Report.AccountFigures(t.Context(), l.accounts)
	if err != nil {
		t.Fatalf("AccountFigures: %v", err)
	}
	for i, fig := range figs {
		if fig.Err != nil {
			t.Errorf("figure of %s: %v", l.accounts[i].Name, fig.Err)
			continue
		}
		if want := l.modelFigure(i, today); !fig.Displayed.Equal(want) {
			t.Errorf("figure of %s = %s, want %s, its figure as of today\n%s", l.accounts[i].Name, fig.Displayed, want, l.describe(i))
		}
	}
	nw, err := l.svc.Report.NetWorthReport(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	totals := report.TotalsByCurrency(figs)
	if len(totals) != 1 || len(nw.Totals) != 1 {
		t.Fatalf("totals: %d from the figures, %d from the report, want 1 each", len(totals), len(nw.Totals))
	}
	if totals[0] != nw.Totals[0] {
		t.Errorf("the account figures give %+v, the net worth report %+v", totals[0], nw.Totals[0])
	}
}

// cover counts the shapes that a check as of day reached.
func (l *nwLedger) cover(cov *netWorthCoverage, day types.Date) {
	today := types.Today()
	if day.Before(today) {
		cov.pastDay++
	}
	if day.After(today) {
		cov.futureDay++
	}
	for _, r := range l.rows {
		after := r.date.After(day)
		switch {
		case r.kind == "cross transfer" && after:
			cov.futureCrossTransfer++
		case r.kind == "paycheck line" && after:
			cov.futurePaycheck++
		case r.kind == "cash only" && after:
			cov.futureCashOnly++
		case r.trade && after && day.Before(today):
			cov.tradeAfterPastDay++
		}
		if r.kind == "cross transfer" && r.date.After(today) {
			cov.aheadCrossTransfer++
		}
		if r.kind == "plain" && r.date.After(today) {
			cov.aheadRegisterRow++
		}
		if r.kind == "investment transfer" {
			cov.investmentPair++
		}
		if r.kind == "sell" {
			cov.sell++
		}
		if r.void {
			cov.void++
		}
	}
}

// describe lists an account's rows, for a failure message.
func (l *nwLedger) describe(i int) string {
	out := "rows of " + l.accounts[i].Name + " (opening " + l.accounts[i].OpeningBalance.String() + "):"
	for _, r := range l.rows {
		if r.account == i {
			out += fmt.Sprintf("\n  %s %-14s cash %s shares %d void %v", r.date, r.kind, r.cash, r.shares, r.void)
		}
	}
	return out
}
