package db

import (
	"fmt"
	"slices"
	"testing"
)

// TestMigration045 deletes the positions of the accounts that track lots
// (HIGH-15), and changes nothing else.
func TestMigration045(t *testing.T) {
	t.Parallel()
	database := openAtVersion(t, 44)
	const (
		lots  = "11111111-1111-1111-1111-111111111111"
		plain = "11111111-1111-1111-1111-111111111112"
		half  = "11111111-1111-1111-1111-111111111113" // lots, with the flag off
		acme  = "22222222-2222-2222-2222-222222222221"
		umbr  = "22222222-2222-2222-2222-222222222222"
		row   = "33333333-3333-3333-3333-333333333333"
	)
	for _, q := range []string{
		`INSERT INTO accounts (id, name, type, opening_date, track_lots)
		 VALUES ('` + lots + `', 'Maple Invest Brokerage', 'investment', '2024-01-01', TRUE),
		        ('` + plain + `', 'Cedar Retirement IRA', 'investment', '2024-01-01', FALSE),
		        ('` + half + `', 'Birch Savings Plan', 'hsa_investment', '2024-01-01', FALSE)`,
		`INSERT INTO securities (id, ticker, name, security_type)
		 VALUES ('` + acme + `', 'ACME', 'Acme Index', 'etf'), ('` + umbr + `', 'UMBR', 'Umbrella Index', 'etf')`,
		// ACME is sold out in the account with lots, and UMBR is held.
		`INSERT INTO investment_lots (account_id, security_id, shares, original_shares, cost_per_share, purchase_date, source_transaction_id, closed)
		 VALUES ('` + lots + `', '` + acme + `', 0, 10, 100, '2024-03-01', '` + row + `', TRUE),
		        ('` + lots + `', '` + umbr + `', 5, 5, 40, '2024-03-01', '` + row + `', FALSE),
		        ('` + half + `', '` + acme + `', 7, 7, 100, '2024-03-01', '` + row + `', FALSE)`,
		`INSERT INTO investment_positions (account_id, security_id, shares, average_cost_per_share)
		 VALUES ('` + lots + `', '` + acme + `', 10, 100), ('` + lots + `', '` + umbr + `', 5, 40),
		        ('` + plain + `', '` + acme + `', 3, 90), ('` + plain + `', '` + umbr + `', 0, 0),
		        ('` + half + `', '` + acme + `', 7, 100)`,
	} {
		if _, err := database.Conn().ExecContext(t.Context(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	query := func(q string) []string {
		t.Helper()
		rows, err := database.Conn().QueryContext(t.Context(), q)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var account, ticker string
			var shares, cost float64
			if err := rows.Scan(&account, &ticker, &shares, &cost); err != nil {
				t.Fatal(err)
			}
			out = append(out, fmt.Sprintf("%s: %g %s @ %g", account, shares, ticker, cost))
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	const lotsQuery = `SELECT a.name, s.ticker, CAST(l.shares AS DOUBLE), CAST(l.cost_per_share AS DOUBLE)
		FROM investment_lots l JOIN accounts a ON a.id = l.account_id JOIN securities s ON s.id = l.security_id ORDER BY 1, 2`
	lotsBefore := query(lotsQuery)

	want := []string{"Birch Savings Plan: 7 ACME @ 100", "Cedar Retirement IRA: 3 ACME @ 90", "Cedar Retirement IRA: 0 UMBR @ 0"}
	for _, run := range []string{"first run", "second run"} {
		applyVersion(t, database, 45)
		got := query(`SELECT a.name, s.ticker, CAST(p.shares AS DOUBLE), CAST(p.average_cost_per_share AS DOUBLE)
			FROM investment_positions p JOIN accounts a ON a.id = p.account_id JOIN securities s ON s.id = p.security_id ORDER BY 1, 2`)
		if !slices.Equal(got, want) {
			t.Errorf("%s: positions = %q, want %q", run, got, want)
		}
		if after := query(lotsQuery); !slices.Equal(after, lotsBefore) {
			t.Errorf("%s: lots = %q, want %q", run, after, lotsBefore)
		}
	}
}
