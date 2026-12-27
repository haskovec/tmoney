package loan_test

import (
	"fmt"
	"testing"

	"github.com/haskovec/tmoney/internal/db"
)

// loanNamesState is what a refused `loan add` must leave as it was.
type loanNamesState struct {
	payees, categories, accounts, schedules, lines int
}

func readLoanNamesState(t *testing.T, path string) loanNamesState {
	t.Helper()
	database, err := db.Open(t.Context(), path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer database.Close()
	var s loanNamesState
	for _, c := range []struct {
		dst   *int
		table string
	}{
		{&s.payees, "payees"}, {&s.categories, "categories"}, {&s.accounts, "accounts"},
		{&s.schedules, "scheduled_transactions"}, {&s.lines, "scheduled_split_items"},
	} {
		if err := database.Conn().QueryRowContext(t.Context(), "SELECT count(*) FROM "+c.table).Scan(c.dst); err != nil {
			t.Fatalf("count %s: %v", c.table, err)
		}
	}
	return s
}

// TestLoanAdd_RefusedLoanLeavesNoNewNames_Property runs `loan add` with a new
// payee, the default Loan:Interest and Loan:Principal categories, an explicit
// interest category path and new escrow categories, each of which the command
// creates when it is not on file, together with each refusal that comes after
// them: an escrow amount that is not valid, an escrow path with no
// subcategory name, and an asset account whose name an account has (the
// second step of the write, after the loan account). A refused loan must leave
// the file as it was: no new payee, category, account or schedule. Before, the
// categories and the payee were created first, each in a transaction of its
// own, and a refused loan left them.
func TestLoanAdd_RefusedLoanLeavesNoNewNames_Property(t *testing.T) {
	refusals := []string{"", "escrow amount", "escrow path", "asset name"}
	for _, refusal := range refusals {
		for _, explicitInterest := range []bool{false, true} {
			for _, withPayee := range []bool{false, true} {
				name := fmt.Sprintf("refusal=%q/explicitInterest=%v/payee=%v", refusal, explicitInterest, withPayee)
				t.Run(name, func(t *testing.T) {
					dbPath := setupLoanDB(t)
					// The command's open seeds the categories of a new file; an
					// open of the fixture first keeps that out of the counts.
					if _, err := runLoan(t, "loan", "list", "--file", dbPath); err != nil {
						t.Fatalf("loan list: %v", err)
					}
					before := readLoanNamesState(t, dbPath)

					args := []string{"loan", "add", "--file", dbPath,
						"--name", "Mortgage", "--current-balance", "200000", "--rate", "6.5",
						"--payment", "1500", "--next-payment-date", firstPayment(),
						"--from-account", "Checking",
						"--escrow", "Housing:Property Tax=300"}
					if explicitInterest {
						args = append(args, "--interest-category", "Debt:Mortgage Interest")
					}
					if withPayee {
						args = append(args, "--payee", "Fabrikam Home Loans")
					}
					switch refusal {
					case "escrow amount":
						args = append(args, "--escrow", "Housing:Insurance=lots")
					case "escrow path":
						args = append(args, "--escrow", "Utilities:=40")
					case "asset name":
						args = append(args, "--asset-name", "Checking", "--asset-value", "250000")
					}

					out, err := runLoan(t, args...)
					after := readLoanNamesState(t, dbPath)
					if refusal != "" {
						if err == nil {
							t.Fatalf("%v: want a refusal, got none:\n%s", args, out)
						}
						if after != before {
							t.Fatalf("%v refused (%v) but changed the file:\nbefore %+v\nafter  %+v", args, err, before, after)
						}
						return
					}
					if err != nil {
						t.Fatalf("%v: %v", args, err)
					}
					// Loan and Loan:Principal, and Housing and Housing:Property Tax;
					// then Loan:Interest (Loan is there), or Debt and Debt:Mortgage
					// Interest.
					wantCats := before.categories + 4
					if explicitInterest {
						wantCats += 2
					} else {
						wantCats++
					}
					if after.categories != wantCats {
						t.Fatalf("categories: got %d, want %d", after.categories, wantCats)
					}
					wantPayees := before.payees
					if withPayee {
						wantPayees++
					}
					if after.payees != wantPayees || after.accounts != before.accounts+1 || after.schedules != before.schedules+1 {
						t.Fatalf("after the loan: %+v, before %+v", after, before)
					}
				})
			}
		}
	}
}
