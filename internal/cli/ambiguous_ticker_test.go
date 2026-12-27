package cli_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/cli"
	"github.com/haskovec/tmoney/internal/cli/clitest"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// twoListings makes a file whose ticker DUAL is on file in EUR and in USD, and
// OTHER in USD only. The account Brokerage holds 10 shares of each.
func twoListings(t *testing.T) (path string, eur, usd, other *security.Security) {
	t.Helper()
	path = clitest.CreateInvestmentTestDB(t, false)
	svc, database := clitest.OpenSvcDB(t, path)
	acct, err := svc.Account.GetByName(t.Context(), "Brokerage")
	if err != nil {
		t.Fatal(err)
	}
	day := types.MustParseDate("2024-02-01")
	if _, err := svc.Investment.Deposit(t.Context(), acct.ID, day, types.MustNewMoney("10000"), ""); err != nil {
		t.Fatal(err)
	}
	add := func(ticker, currency string) *security.Security {
		sec := security.NewSecurity(ticker, "Fictional "+ticker+" "+currency, security.TypeStock)
		sec.Currency = currency
		if err := svc.Security.Create(t.Context(), sec); err != nil {
			t.Fatal(err)
		}
		total := types.MustNewMoney("100")
		if _, err := svc.Investment.Buy(t.Context(), acct.ID, sec.ID, day, types.MustNewQuantity("10"), &total, nil, types.ZeroMoney, ""); err != nil {
			t.Fatal(err)
		}
		return sec
	}
	eur, usd, other = add("DUAL", "EUR"), add("DUAL", "USD"), add("OTHER", "USD")
	database.Close()
	return path, eur, usd, other
}

// fileRows gives the rows that the commands can write, as text.
func fileRows(t *testing.T, path string) string {
	t.Helper()
	_, database := clitest.OpenSvcDB(t, path)
	defer database.Close()
	var b strings.Builder
	for _, table := range []string{"securities", "security_prices", "investment_transactions", "corporate_actions"} {
		var text string
		if err := database.Conn().QueryRowContext(t.Context(), "SELECT COALESCE(string_agg(CAST(t AS VARCHAR), ';' ORDER BY CAST(t AS VARCHAR)), '') FROM "+table+" t").Scan(&text); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "%s: %s\n", table, text)
	}
	return b.String()
}

// TestATickerInTwoCurrencies_IsNeverGuessed runs each command that takes a
// ticker with one that two securities have. The command refuses it, gives the
// currencies and the IDs, and writes nothing. Before, it used the first match.
func TestATickerInTwoCurrencies_IsNeverGuessed(t *testing.T) {
	path, eur, usd, _ := twoListings(t)
	before := fileRows(t, path)
	acct := []string{"--account", "Brokerage"}
	for _, args := range [][]string{
		{"security", "edit", "DUAL", "--name", "Changed"},
		{"security", "show", "DUAL"},
		{"security", "hide", "DUAL"},
		{"security", "unhide", "DUAL"},
		{"security", "delete", "DUAL"},
		{"price", "add", "--ticker", "DUAL", "--date", "2024-02-02", "--price", "11"},
		{"price", "list", "DUAL"},
		{"price", "current", "DUAL"},
		{"price", "delete", "--ticker", "DUAL", "--date", "2024-02-01"},
		{"price", "cleanup", "--ticker", "DUAL"},
		{"report", "holdings", "--ticker", "DUAL"},
		{"investment", "merge", "--source", "DUAL", "--target", "OTHER", "--exchange-ratio", "2"},
		{"investment", "merge", "--source", "OTHER", "--target", "DUAL", "--exchange-ratio", "2"},
		{"investment", "spin-off", "--parent", "DUAL", "--spinoff", "OTHER", "--share-ratio", "1", "--parent-allocation", "80", "--spin-off-price", "5"},
		{"investment", "spin-off", "--parent", "OTHER", "--spinoff", "DUAL", "--share-ratio", "1", "--parent-allocation", "80", "--spin-off-price", "5"},
		{"investment", "split", "--ticker", "DUAL", "--ratio", "2:1"},
		{"investment", "actions", "--ticker", "DUAL"},
		append([]string{"investment", "list", "--ticker", "DUAL"}, acct...),
		append([]string{"investment", "buy", "--ticker", "DUAL", "--shares", "1", "--amount", "10"}, acct...),
		append([]string{"investment", "sell", "--ticker", "DUAL", "--shares", "1", "--amount", "10"}, acct...),
		append([]string{"investment", "dividend", "--ticker", "DUAL", "--amount", "1"}, acct...),
		append([]string{"investment", "reinvest", "--ticker", "DUAL", "--shares", "1", "--amount", "10"}, acct...),
		append([]string{"investment", "fee-liquidation", "--ticker", "DUAL", "--shares", "1", "--amount", "10"}, acct...),
		{"investment", "transfer", "--from", "Brokerage", "--to", "Brokerage", "--ticker", "DUAL", "--shares", "1"},
	} {
		t.Run(strings.Join(args[:2], " "), func(t *testing.T) {
			var out bytes.Buffer
			err := cli.ExecuteWith(append(args, "--file", path), &out, &out)
			if err == nil {
				t.Fatalf("tmoney %v took a ticker that two securities have:\n%s", args, &out)
			}
			want := fmt.Sprintf(`ticker "DUAL" is on file in EUR and USD; give the security ID in place of the ticker: %s for EUR, %s for USD`, eur.ID, usd.ID)
			if !strings.Contains(err.Error(), want) {
				t.Errorf("tmoney %v: the error is %q, want it to say %q", args, err, want)
			}
		})
	}
	if after := fileRows(t, path); after != before {
		t.Errorf("a refused command changed the file:\nbefore %s\nafter  %s", before, after)
	}
}

// TestASecurityID_PicksOneOfTwoListings follows the error: the ID in place of
// the ticker makes each of the commands act on that security and no other.
func TestASecurityID_PicksOneOfTwoListings(t *testing.T) {
	path, eur, usd, other := twoListings(t)
	run := func(args ...string) {
		t.Helper()
		var out bytes.Buffer
		if err := cli.ExecuteWith(append(args, "--file", path), &out, &out); err != nil {
			t.Fatalf("tmoney %v: %v\n%s", args, err, &out)
		}
	}
	run("security", "edit", usd.ID.String(), "--name", "Changed Fictional")
	run("price", "add", "--ticker", usd.ID.String(), "--date", "2024-02-02", "--price", "11")
	run("investment", "spin-off", "--parent", usd.ID.String(), "--spinoff", eur.ID.String(),
		"--share-ratio", "1", "--parent-allocation", "80", "--spin-off-price", "5", "--date", "2024-03-01")
	run("investment", "merge", "--source", usd.ID.String(), "--target", other.ID.String(), "--exchange-ratio", "2", "--date", "2024-04-01")

	svc, database := clitest.OpenSvcDB(t, path)
	defer database.Close()
	for id, want := range map[types.ID]string{usd.ID: "Changed Fictional", eur.ID: eur.Name} {
		if sec, err := svc.Security.GetByID(t.Context(), id); err != nil || sec.Name != want {
			t.Errorf("the name of %s is %v (%v), want %q", id, sec, err, want)
		}
	}
	if p, err := svc.Price.GetBySecurityAndDate(t.Context(), usd.ID, types.MustParseDate("2024-02-02")); err != nil || p.Price.String() != "11" {
		t.Errorf("the USD price is %v (%v), want 11", p, err)
	}
	acct, err := svc.Account.GetByName(t.Context(), "Brokerage")
	if err != nil {
		t.Fatal(err)
	}
	// The spin-off gives 10 EUR shares for the 10 USD shares, and the merger
	// turns the 10 USD shares into 20 of OTHER.
	held := map[types.ID]string{}
	positions, err := investment.NewPositionRepository(database).ListByAccount(t.Context(), acct.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range positions {
		held[p.SecurityID] = p.Shares.String()
	}
	if held[eur.ID] != "20" || held[other.ID] != "30" || (held[usd.ID] != "" && held[usd.ID] != "0") {
		t.Errorf("the account holds %v, want EUR 20, OTHER 30, USD none", held)
	}
}
