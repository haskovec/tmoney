package investment_test

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/cli"
	"github.com/haskovec/tmoney/internal/cli/clitest"
	"github.com/haskovec/tmoney/internal/dbtest"
	investmentdom "github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// HIGH-42, from the owner's decision: the --lot rules of the CLI on an
// account that tracks lots.

// lotCLIFixture is a file with two accounts that track lots, Brokerage and
// Rollover IRA, and AAPL bought in Brokerage: 10 shares on 2024-01-15 (the
// "jan" lot) and 5 shares on 2024-03-01 (the "mar" lot).
type lotCLIFixture struct {
	path     string
	jan, mar types.ID
	sec      types.ID
	acct     types.ID
}

func newLotCLIFixture(t *testing.T) lotCLIFixture {
	t.Helper()
	database, path := dbtest.NewFile(t, "lots.tdb")
	svc := app.NewServices(database)
	var accts []*account.Account
	for _, name := range []string{"Brokerage", "Rollover IRA"} {
		acct := account.NewAccount(name, account.TypeInvestment, "USD", types.MustNewMoney("50000"), types.NewDate(2020, time.January, 1))
		acct.TrackLots = true
		if err := svc.Account.Create(t.Context(), acct); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		accts = append(accts, acct)
	}
	sec := security.NewSecurity("AAPL", "Apple Inc.", security.TypeStock)
	if err := svc.Security.Create(t.Context(), sec); err != nil {
		t.Fatalf("create security: %v", err)
	}
	f := lotCLIFixture{path: path, sec: sec.ID, acct: accts[0].ID}
	for _, b := range []struct {
		date   types.Date
		shares string
		lot    *types.ID
	}{
		{types.NewDate(2024, time.January, 15), "10", &f.jan},
		{types.NewDate(2024, time.March, 1), "5", &f.mar},
	} {
		buy, err := svc.Investment.Buy(t.Context(), accts[0].ID, sec.ID, b.date, types.MustNewQuantity(b.shares), nil, clitest.PtrMoney("150"), types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("buy: %v", err)
		}
		lots, err := investmentdom.NewLotRepository(database).ListBySourceTransaction(t.Context(), buy.ID)
		if err != nil || len(lots) != 1 {
			t.Fatalf("lots of the buy = %d, %v", len(lots), err)
		}
		*b.lot = lots[0].ID
	}
	if err := database.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	return f
}

// run runs the CLI on the fixture's file.
func (f lotCLIFixture) run(t *testing.T, args ...string) error {
	t.Helper()
	return cli.ExecuteWith(append(args, "--file", f.path), &bytes.Buffer{}, &bytes.Buffer{})
}

// lotShares gives the shares of the jan and mar lots of Brokerage.
func (f lotCLIFixture) lotShares(t *testing.T) string {
	t.Helper()
	svc, database := clitest.OpenSvcDB(t, f.path)
	defer database.Close()
	_ = svc
	repo := investmentdom.NewLotRepository(database)
	var out []string
	for _, id := range []types.ID{f.jan, f.mar} {
		lot, err := repo.GetByID(t.Context(), id)
		if err != nil {
			t.Fatalf("get lot: %v", err)
		}
		out = append(out, lot.Shares.String())
	}
	return strings.Join(out, " ")
}

// taken gives what the row took from the jan and mar lots, as
// "jan:shares mar:shares" for each lot that it took from.
func (f lotCLIFixture) taken(t *testing.T, rowID types.ID) string {
	t.Helper()
	_, database := clitest.OpenSvcDB(t, f.path)
	defer database.Close()
	junctions, err := investmentdom.NewTransactionLotRepository(database).GetByTransaction(t.Context(), rowID)
	if err != nil {
		t.Fatalf("junctions: %v", err)
	}
	var out []string
	for _, j := range junctions {
		name := "other"
		switch j.LotID {
		case f.jan:
			name = "jan"
		case f.mar:
			name = "mar"
		}
		out = append(out, fmt.Sprintf("%s:%s", name, j.Shares))
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

// onlyRow gives the one row of the type in Brokerage.
func (f lotCLIFixture) onlyRow(t *testing.T, typ investmentdom.TransactionType) *investmentdom.Transaction {
	t.Helper()
	svc, database := clitest.OpenSvcDB(t, f.path)
	defer database.Close()
	rows, err := svc.InvestmentValuation.ListTransactions(t.Context(), f.acct, investmentdom.TransactionFilter{Type: &typ})
	if err != nil || len(rows) != 1 {
		t.Fatalf("%s rows = %d, %v; want 1", typ, len(rows), err)
	}
	return rows[0]
}

// A sell and a share transfer with no --lot on an account that tracks lots
// were refused ("lot allocations required for lot-tracking account"). They
// now take their shares first in, first out from the lots that are open on
// their date, as a fee liquidation and the TUI do.
func TestLotCLI_NoLotTakesFIFO(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
		typ  investmentdom.TransactionType
		want string
	}{
		{"sell", []string{"investment", "sell", "--account", "Brokerage", "--ticker", "AAPL", "--shares", "12", "--price-per-share", "170", "--date", "2024-04-01"},
			investmentdom.TransactionTypeSell, "0 3"},
		{"transfer", []string{"investment", "transfer", "--from", "Brokerage", "--to", "Rollover IRA", "--ticker", "AAPL", "--shares", "12", "--date", "2024-04-01"},
			investmentdom.TransactionTypeTransferShares, "0 3"},
		{"fee liquidation", []string{"investment", "fee-liquidation", "--account", "Brokerage", "--ticker", "AAPL", "--shares", "12", "--price-per-share", "170", "--date", "2024-04-01"},
			investmentdom.TransactionTypeFeeLiquidation, "0 3"},
		{"sell before the second lot opened", []string{"investment", "sell", "--account", "Brokerage", "--ticker", "AAPL", "--shares", "4", "--price-per-share", "170", "--date", "2024-02-01"},
			investmentdom.TransactionTypeSell, "6 5"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newLotCLIFixture(t)
			if err := f.run(t, c.args...); err != nil {
				t.Fatalf("%s with no --lot: %v", c.name, err)
			}
			if got := f.lotShares(t); got != c.want {
				t.Errorf("jan and mar lots after the %s = %q, want %q", c.name, got, c.want)
			}
			f.onlyRow(t, c.typ)
		})
	}
	t.Run("more shares than the lots open on the date", func(t *testing.T) {
		f := newLotCLIFixture(t)
		err := f.run(t, "investment", "sell", "--account", "Brokerage", "--ticker", "AAPL", "--shares", "11", "--price-per-share", "170", "--date", "2024-02-01")
		if err == nil || !strings.Contains(err.Error(), "insufficient shares") {
			t.Errorf("error = %v, want a refusal for too few shares", err)
		}
		if got := f.lotShares(t); got != "10 5" {
			t.Errorf("a refused sell changed the lots: %q", got)
		}
	})
}

// --lot can be given more than one time, as <lot-id>:<shares>. One --lot with
// no shares takes all the shares from that lot, as before.
func TestLotCLI_LotFlagForms(t *testing.T) {
	sell := func(f lotCLIFixture, shares string, lots ...string) []string {
		args := []string{"investment", "sell", "--account", "Brokerage", "--ticker", "AAPL", "--shares", shares, "--price-per-share", "170", "--date", "2024-04-01"}
		for _, l := range lots {
			args = append(args, "--lot", l)
		}
		return args
	}
	t.Run("two lots", func(t *testing.T) {
		f := newLotCLIFixture(t)
		if err := f.run(t, sell(f, "6", f.jan.String()+":2", f.mar.String()+":4")...); err != nil {
			t.Fatal(err)
		}
		row := f.onlyRow(t, investmentdom.TransactionTypeSell)
		if got := f.taken(t, row.ID); got != "jan:2 mar:4" {
			t.Errorf("taken = %q, want jan:2 mar:4", got)
		}
	})
	t.Run("one lot with no shares", func(t *testing.T) {
		f := newLotCLIFixture(t)
		if err := f.run(t, sell(f, "3", f.mar.String())...); err != nil {
			t.Fatal(err)
		}
		row := f.onlyRow(t, investmentdom.TransactionTypeSell)
		if got := f.taken(t, row.ID); got != "mar:3" {
			t.Errorf("taken = %q, want mar:3", got)
		}
	})
	for name, c := range map[string]struct {
		shares string
		lots   func(f lotCLIFixture) []string
		want   string
	}{
		"two lots, one with no shares": {"6", func(f lotCLIFixture) []string { return []string{f.jan.String(), f.mar.String() + ":4"} }, "--lot <lot-id>:<shares>"},
		"not a lot ID":                 {"6", func(lotCLIFixture) []string { return []string{"jan:6"} }, "invalid --lot"},
		"bad shares":                   {"6", func(f lotCLIFixture) []string { return []string{f.jan.String() + ":six"} }, "invalid --lot"},
		"shares that do not add up":    {"6", func(f lotCLIFixture) []string { return []string{f.jan.String() + ":2", f.mar.String() + ":3"} }, "lot allocation"},
		"one lot named twice":          {"5", func(f lotCLIFixture) []string { return []string{f.jan.String() + ":2", f.jan.String() + ":3"} }, "more than once"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLotCLIFixture(t)
			err := f.run(t, sell(f, c.shares, c.lots(f)...)...)
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(c.want)) {
				t.Errorf("error = %v, want one that contains %q", err, c.want)
			}
			if got := f.lotShares(t); got != "10 5" {
				t.Errorf("a refused sell changed the lots: %q", got)
			}
		})
	}
}

// An edit of a lot sale with no --lot was refused ("lot allocations
// required"), and --lot named one lot only, so the CLI could not keep the
// lots of a sale that took from two lots. Now an edit with no --lot keeps
// the row's own lots as far as they go, and --lot can be given more than
// one time.
func TestLotCLI_EditKeepsTheRowsLots(t *testing.T) {
	seed := func(t *testing.T) (lotCLIFixture, *investmentdom.Transaction) {
		t.Helper()
		f := newLotCLIFixture(t)
		svc, database := clitest.OpenSvcDB(t, f.path)
		sale, err := svc.Investment.Sell(t.Context(), f.acct, f.sec, types.NewDate(2024, time.April, 1), types.MustNewQuantity("7"), nil, clitest.PtrMoney("170"), types.ZeroMoney, "",
			[]investmentdom.SellLotAllocation{{LotID: f.jan, Shares: types.MustNewQuantity("3")}, {LotID: f.mar, Shares: types.MustNewQuantity("4")}})
		if err != nil {
			t.Fatalf("seed sale: %v", err)
		}
		database.Close()
		return f, sale
	}
	for _, c := range []struct {
		name  string
		args  func(f lotCLIFixture) []string
		taken string
	}{
		{"memo only keeps both lots", func(lotCLIFixture) []string { return []string{"--memo", "fixed"} }, "jan:3 mar:4"},
		{"fewer shares take from the row's lots, oldest first", func(lotCLIFixture) []string { return []string{"--shares", "5"} }, "jan:3 mar:2"},
		{"more shares keep the row's lots and take the rest FIFO", func(lotCLIFixture) []string { return []string{"--shares", "9"} }, "jan:5 mar:4"},
		{"--lot more than one time", func(f lotCLIFixture) []string {
			return []string{"--shares", "8", "--lot", f.jan.String() + ":7", "--lot", f.mar.String() + ":1"}
		}, "jan:7 mar:1"},
		{"--lot alone is an edit", func(f lotCLIFixture) []string { return []string{"--lot", f.jan.String()} }, "jan:7"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, sale := seed(t)
			args := append([]string{"investment", "edit", "--txn-id", sale.ID.String()}, c.args(f)...)
			if err := f.run(t, args...); err != nil {
				t.Fatalf("edit: %v", err)
			}
			row := f.onlyRow(t, investmentdom.TransactionTypeSell)
			if got := f.taken(t, row.ID); got != c.taken {
				t.Errorf("taken after the edit = %q, want %q", got, c.taken)
			}
		})
	}
}
