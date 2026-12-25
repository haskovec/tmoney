package investment_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/cli"
	investmentdom "github.com/haskovec/tmoney/internal/investment"
)

// printedLotID gives the lot ID that `investment portfolio --show-lots`
// prints for the Brokerage lot of the purchase date, as a user copies it.
func (f lotCLIFixture) printedLotID(t *testing.T, purchaseDate string) string {
	t.Helper()
	stdout := &bytes.Buffer{}
	if err := cli.ExecuteWith([]string{
		"investment", "portfolio", "--account", "Brokerage", "--show-lots", "--file", f.path,
	}, stdout, &bytes.Buffer{}); err != nil {
		t.Fatalf("portfolio --show-lots: %v", err)
	}
	for line := range strings.Lines(stdout.String()) {
		if cells := strings.Fields(line); len(cells) > 1 && cells[1] == purchaseDate {
			return cells[0]
		}
	}
	t.Fatalf("no lot of %s in:\n%s", purchaseDate, stdout)
	return ""
}

// MED-22: --show-lots printed only the first 8 characters of a lot ID, and
// --lot refuses a part of an ID. Each command with a --lot flag must take the
// ID as it is printed, and use that lot and no other. The two lots are made
// together, so the first 8 characters do not tell them apart. Each case names
// the "mar" lot, which first in, first out would not take.
func TestLotCLI_PrintedLotIDWorksWithEachLotFlag(t *testing.T) {
	const mar = "2024-03-01"
	trade := []string{"--ticker", "AAPL", "--shares", "3", "--date", "2024-04-01"}
	brokerage := append([]string{"--account", "Brokerage", "--price-per-share", "170"}, trade...)

	for _, c := range []struct {
		name string
		args []string
		want string // the shares of the jan and mar lots after the command
	}{
		{"sell", append([]string{"investment", "sell"}, brokerage...), "10 2"},
		{"fee-liquidation", append([]string{"investment", "fee-liquidation"}, brokerage...), "10 2"},
		{"transfer", append([]string{"investment", "transfer", "--from", "Brokerage", "--to", "Rollover IRA"}, trade...), "10 2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newLotCLIFixture(t)
			if err := f.run(t, append(c.args, "--lot", f.printedLotID(t, mar))...); err != nil {
				t.Fatalf("%s with the printed lot ID: %v", c.name, err)
			}
			if got := f.lotShares(t); got != c.want {
				t.Errorf("jan and mar lots = %q, want %q", got, c.want)
			}
		})
	}

	t.Run("edit", func(t *testing.T) {
		f := newLotCLIFixture(t)
		if err := f.run(t, append([]string{"investment", "sell"}, brokerage...)...); err != nil {
			t.Fatalf("sell: %v", err)
		}
		row := f.onlyRow(t, investmentdom.TransactionTypeSell)
		if got := f.taken(t, row.ID); got != "jan:3" {
			t.Fatalf("the sell took %q, want jan:3", got)
		}
		if err := f.run(t, "investment", "edit", "--txn-id", row.ID.String(), "--lot", f.printedLotID(t, mar)); err != nil {
			t.Fatalf("edit with the printed lot ID: %v", err)
		}
		row = f.onlyRow(t, investmentdom.TransactionTypeSell) // an edit gives the row a new ID
		if got := f.taken(t, row.ID); got != "mar:3" {
			t.Errorf("the edited sell took %q, want mar:3", got)
		}
	})

	t.Run("split-lot", func(t *testing.T) {
		f := newLotCLIFixture(t)
		// split-lot needs a recorded split of the security.
		if err := f.run(t, "investment", "split", "--ticker", "AAPL", "--ratio", "2:1", "--date", "2024-06-01"); err != nil {
			t.Fatalf("split: %v", err)
		}
		if err := f.run(t, "investment", "split-lot", "--ratio", "2:1", "--lot", f.printedLotID(t, mar)); err != nil {
			t.Fatalf("split-lot with the printed lot ID: %v", err)
		}
		if got := f.lotShares(t); got != "20 20" {
			t.Errorf("jan and mar lots = %q, want 20 20", got)
		}
	})
}
