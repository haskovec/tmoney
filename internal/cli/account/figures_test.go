package account_test

import (
	"bytes"
	"strings"
	"testing"

	accountdom "github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/cli"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/types"
)

func runAcct(t *testing.T, args ...string) (string, error) {
	t.Helper()
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := cli.ExecuteWith(append([]string{"account"}, args...), stdout, stderr)
	return stdout.String(), err
}

func createAcct(t *testing.T, svc *app.Services, name string, typ accountdom.Type, currency, opening string) *accountdom.Account {
	t.Helper()
	acct := accountdom.NewAccount(name, typ, currency, types.MustNewMoney(opening), types.MustParseDate("2020-01-01"))
	if err := svc.Account.Create(t.Context(), acct); err != nil {
		t.Fatalf("setup: %v", err)
	}
	return acct
}

// A brokerage whose only activity is a deposit has a register balance of 0
// and investment cash of 125. The commands must show the cash.
func TestAccountFigures_BrokerageCashOnly(t *testing.T) {
	database, dbPath := dbtest.NewFile(t, "test.tdb")
	svc := app.NewServices(database)
	acct := createAcct(t, svc, "Northwind Brokerage", accountdom.TypeInvestment, "USD", "0")
	if _, err := svc.Investment.Deposit(t.Context(), acct.ID, types.MustParseDate("2020-02-01"), types.MustNewMoney("125.00"), ""); err != nil {
		t.Fatalf("setup: %v", err)
	}
	database.Close()

	out, err := runAcct(t, "show", "Northwind Brokerage", "--file", dbPath)
	if err != nil {
		t.Fatalf("show: %v", err)
	}
	for _, want := range []string{"Cash:            $125.00", "Total Value:     $125.00"} {
		if !strings.Contains(out, want) {
			t.Errorf("show output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Cleared Balance") {
		t.Errorf("show prints a cleared balance for an investment account:\n%s", out)
	}

	out, err = runAcct(t, "balance", "--file", dbPath)
	if err != nil {
		t.Fatalf("balance: %v", err)
	}
	for _, want := range []string{"Northwind Brokerage: $125.00", "Net Worth (USD):     $125.00"} {
		if !strings.Contains(out, want) {
			t.Errorf("balance output lacks %q:\n%s", want, out)
		}
	}
}

// A transfer from checking to a brokerage dated after today (as an auto-post
// with lead days writes it) counts on neither side today, so `account list`,
// `account balance` and `report net-worth` give the same figures (HIGH-28).
// The net worth report counted the brokerage leg only, and the account
// figures counted both legs, so the two commands gave two net worths.
func TestAccountFigures_TransferAheadAgreesWithNetWorthReport(t *testing.T) {
	database, dbPath := dbtest.NewFile(t, "test.tdb")
	svc := app.NewServices(database)
	checking := createAcct(t, svc, "Contoso Checking", accountdom.TypeChecking, "USD", "1000.00")
	brokerage := createAcct(t, svc, "Northwind Brokerage", accountdom.TypeInvestment, "USD", "0")
	if _, err := svc.Transfer.Create(t.Context(), transfer.Spec{
		FromAccountID: checking.ID, ToAccountID: brokerage.ID,
		Date: types.Today().AddDays(3), Amount: types.MustNewMoney("300.00"),
	}); err != nil {
		t.Fatalf("setup: %v", err)
	}
	database.Close()

	out, err := runAcct(t, "balance", "--file", dbPath)
	if err != nil {
		t.Fatalf("balance: %v", err)
	}
	for _, want := range []string{"Contoso Checking:    $1000.00", "Northwind Brokerage: $0.00", "Net Worth (USD):     $1000.00"} {
		if !strings.Contains(out, want) {
			t.Errorf("balance output lacks %q:\n%s", want, out)
		}
	}

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := cli.ExecuteWith([]string{"report", "net-worth", "--file", dbPath}, stdout, stderr); err != nil {
		t.Fatalf("report net-worth: %v\n%s", err, stderr)
	}
	if want := "NET WORTH (USD):\t$1000.00"; !strings.Contains(stdout.String(), want) {
		t.Errorf("report net-worth lacks %q:\n%s", want, stdout)
	}
}

// A holding with no price is valued at cost and marked "~".
func TestAccountFigures_UnpricedHoldingIsEstimated(t *testing.T) {
	database, dbPath := dbtest.NewFile(t, "test.tdb")
	svc := app.NewServices(database)
	acct := createAcct(t, svc, "Northwind Brokerage", accountdom.TypeInvestment, "USD", "0")
	sec := security.NewSecurity("FABR", "Fabrikam Inc.", security.TypeStock)
	if err := svc.Security.Create(t.Context(), sec); err != nil {
		t.Fatalf("setup: %v", err)
	}
	date := types.MustParseDate("2020-02-01")
	if _, err := svc.Investment.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("500.00"), ""); err != nil {
		t.Fatalf("setup: %v", err)
	}
	total := types.MustNewMoney("500.00")
	if _, err := svc.Investment.Buy(t.Context(), acct.ID, sec.ID, date, types.MustNewQuantity("5"), &total, nil, types.ZeroMoney, ""); err != nil {
		t.Fatalf("setup: %v", err)
	}
	dropPrices(t, database, sec.ID)
	database.Close()

	out, err := runAcct(t, "list", "--file", dbPath)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if !strings.Contains(out, "~$500.00") {
		t.Errorf("list does not show the estimated value ~$500.00:\n%s", out)
	}
	if !strings.Contains(out, "~ estimated") {
		t.Errorf("list does not explain the ~ mark:\n%s", out)
	}
}

// dropPrices removes the price the buy recorded, leaving a holding with none.
func dropPrices(t *testing.T, database *db.DB, securityID types.ID) {
	t.Helper()
	if _, err := database.Conn().ExecContext(t.Context(),
		`DELETE FROM security_prices WHERE CAST(security_id AS VARCHAR) = ?`, securityID.String()); err != nil {
		t.Fatalf("drop prices: %v", err)
	}
}

// Money in different currencies is never added, and a EUR total is never
// labelled USD.
func TestAccountFigures_TotalsPerCurrency(t *testing.T) {
	database, dbPath := dbtest.NewFile(t, "test.tdb")
	svc := app.NewServices(database)
	createAcct(t, svc, "Contoso Checking", accountdom.TypeChecking, "USD", "100.00")
	createAcct(t, svc, "Fabrikam Sparkonto", accountdom.TypeSavings, "EUR", "40.00")
	database.Close()

	out, err := runAcct(t, "balance", "--file", dbPath)
	if err != nil {
		t.Fatalf("balance: %v", err)
	}
	for _, want := range []string{"Net Worth (EUR):     €40.00", "Net Worth (USD):     $100.00"} {
		if !strings.Contains(out, want) {
			t.Errorf("balance output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "140") {
		t.Errorf("balance added across currencies:\n%s", out)
	}
}

// A closed brokerage that still holds shares is listed at cash plus shares,
// not at its cash alone.
func TestAccountFigures_ClosedBrokerageKeepsHoldings(t *testing.T) {
	database, dbPath := dbtest.NewFile(t, "test.tdb")
	svc := app.NewServices(database)
	acct := createAcct(t, svc, "Northwind Brokerage", accountdom.TypeInvestment, "USD", "0")
	sec := security.NewSecurity("FABR", "Fabrikam Inc.", security.TypeStock)
	if err := svc.Security.Create(t.Context(), sec); err != nil {
		t.Fatalf("setup: %v", err)
	}
	date := types.MustParseDate("2020-02-01")
	if _, err := svc.Investment.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("600.00"), ""); err != nil {
		t.Fatalf("setup: %v", err)
	}
	price := types.MustNewMoney("100.00")
	if _, err := svc.Investment.Buy(t.Context(), acct.ID, sec.ID, date, types.MustNewQuantity("5"), nil, &price, types.ZeroMoney, ""); err != nil {
		t.Fatalf("setup: %v", err)
	}
	// Closed with shares, which Close now refuses: set the row directly.
	acct.Close(types.MustParseDate("2020-03-01"))
	if err := accountdom.NewRepository(database).Update(t.Context(), acct); err != nil {
		t.Fatalf("setup: %v", err)
	}
	database.Close()

	out, err := runAcct(t, "list", "--include-closed", "--file", dbPath)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if !strings.Contains(out, "$600.00") {
		t.Errorf("closed brokerage is not listed at $600.00 (cash plus shares):\n%s", out)
	}
}
