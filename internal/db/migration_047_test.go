package db

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

// seed047 writes fictional accounts and securities, and gives each pair a
// random set of position and lots, or none. It returns the rows that
// portfolio_holdings must then have, in the form of holdingsText, and the
// number of pairs whose account reads positions but has none.
func seed047(t *testing.T, database *DB, r *rand.Rand) (want []string, noPosition int) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := database.Conn().ExecContext(t.Context(), q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	const securities = 6
	secID := func(s int) string { return fmt.Sprintf("22222222-2222-2222-2222-%012d", s) }
	for s := range securities {
		exec(`INSERT INTO securities (id, ticker, name, security_type) VALUES (?, ?, 'Fictional Fund', 'etf')`,
			secID(s), fmt.Sprintf("FIC%d", s))
	}
	accounts := []struct {
		name, kind   string
		lots, active bool
		listed       bool
	}{
		{"Plain", "investment", false, true, true},
		{"Plain HSA", "hsa_investment", false, true, true},
		{"Lots", "investment", true, true, true},
		{"Closed", "investment", false, false, false},
		{"Bank", "checking", false, true, false},
	}
	for a, acct := range accounts {
		acctID := fmt.Sprintf("11111111-1111-1111-1111-%012d", a)
		exec(`INSERT INTO accounts (id, name, type, opening_date, track_lots, active) VALUES (?, ?, ?, '2024-01-01', ?, ?)`,
			acctID, acct.name, acct.kind, acct.lots, acct.active)
		for s := range securities {
			// Whole shares and whole dollars keep the expected totals exact.
			var shares, basis int
			// Security 0 never has a position, and security 1 always has one.
			if s == 1 || s > 1 && r.Intn(2) == 0 {
				n, cost := r.Intn(50), 1+r.Intn(200)
				exec(`INSERT INTO investment_positions (account_id, security_id, shares, average_cost_per_share) VALUES (?, ?, ?, ?)`,
					acctID, secID(s), n, cost)
				if !acct.lots {
					shares, basis = n, n*cost
				}
			} else if acct.listed && !acct.lots {
				noPosition++
			}
			for range r.Intn(3) {
				n, cost, closed := 1+r.Intn(50), 1+r.Intn(200), r.Intn(3) == 0
				exec(`INSERT INTO investment_lots (account_id, security_id, shares, original_shares, cost_per_share, purchase_date, source_transaction_id, closed)
				      VALUES (?, ?, ?, ?, ?, '2024-01-02', uuidv7(), ?)`, acctID, secID(s), n, n, cost, closed)
				if acct.lots && !closed {
					shares += n
					basis += n * cost
				}
			}
			if acct.listed {
				want = append(want, fmt.Sprintf("%s %s %s FIC%d %d.%s %d.%s", acctID, secID(s), acct.name, s,
					shares, strings.Repeat("0", 8), basis, strings.Repeat("0", 16)))
			}
		}
	}
	return want, noPosition
}

// holdingsColumns returns each column of portfolio_holdings with its type.
func holdingsColumns(t *testing.T, database *DB) []string {
	t.Helper()
	return queryText(t, database, `
		SELECT column_name || ' ' || data_type FROM duckdb_columns()
		WHERE table_name = 'portfolio_holdings' ORDER BY column_index`)
}

// TestMigration047 pins MED-01: portfolio_holdings gives 0, not NULL, for a
// security that an account without lots has no position in. Each other row
// and each column type stays the same.
func TestMigration047(t *testing.T) {
	t.Parallel()
	const nullRows = `SELECT CAST(COUNT(*) AS VARCHAR) FROM portfolio_holdings WHERE total_shares IS NULL OR total_cost_basis IS NULL`
	for _, seed := range []int64{47, 2047, 20261225} {
		t.Run(fmt.Sprintf("upgrade from 46, seed %d", seed), func(t *testing.T) {
			t.Parallel()
			database := openAtVersion(t, 46)
			want, noPosition := seed047(t, database, rand.New(rand.NewSource(seed)))
			if got := queryText(t, database, nullRows)[0]; got != fmt.Sprint(noPosition) || noPosition == 0 {
				t.Fatalf("precondition: %s rows with NULL totals, want %d (more than 0)", got, noPosition)
			}
			columns := holdingsColumns(t, database)
			catalog := catalogSQL(t, database)

			applyVersion(t, database, 47)

			if got := holdingsText(t, database); strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("portfolio_holdings:\n  got:  %v\n  want: %v", got, want)
			}
			if got := holdingsColumns(t, database); strings.Join(got, "\n") != strings.Join(columns, "\n") {
				t.Errorf("columns changed:\n  before: %v\n  after:  %v", columns, got)
			}
			after := catalogSQL(t, database)
			if len(after) != len(catalog) {
				t.Fatalf("catalog object count changed: %d -> %d", len(catalog), len(after))
			}
			for i := range catalog {
				if after[i] != catalog[i] && !strings.Contains(after[i], "portfolio_holdings") {
					t.Errorf("catalog drift:\n  before: %s\n  after:  %s", catalog[i], after[i])
				}
			}
		})
	}

	t.Run("new file", func(t *testing.T) {
		t.Parallel()
		database := newMigratedDB(t)
		want, _ := seed047(t, database, rand.New(rand.NewSource(470)))
		if got := holdingsText(t, database); strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("portfolio_holdings:\n  got:  %v\n  want: %v", got, want)
		}
	})
}
