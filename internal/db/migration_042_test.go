package db

import (
	"strings"
	"testing"
)

// rebuilt042 lists the tables that migration 042 drops and recreates.
var rebuilt042 = []string{
	"accounts", "transactions", "scheduled_transactions", "reconciliation_sessions",
	"investment_transactions", "investment_lots", "investment_positions",
}

// rowsAsText returns every row of table, each as DuckDB's text form of the
// whole row, ordered by id. A DECIMAL prints with its scale and not its
// width, so a widened column reads the same before and after.
func rowsAsText(t *testing.T, database *DB, table string) []string {
	t.Helper()
	rows, err := database.Conn().QueryContext(t.Context(), `SELECT CAST(r AS VARCHAR) FROM `+table+` r ORDER BY r.id`)
	if err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatalf("scan %s: %v", table, err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows %s: %v", table, err)
	}
	return out
}

// TestMigration042 pins HIGH-01: accounts.interest_rate holds a rate of 10%
// or more after the migration, the schema is otherwise unchanged, and every
// row of every rebuilt table survives exactly.
func TestMigration042(t *testing.T) {
	t.Parallel()
	database := openAtVersion(t, 41)

	const (
		loan  = "11111111-1111-1111-1111-111111111111"
		check = "22222222-2222-2222-2222-222222222222"
		brok  = "33333333-3333-3333-3333-333333333333"
		old   = "44444444-4444-4444-4444-444444444444"
		acme  = "55555555-5555-5555-5555-555555555555"
		buy   = "66666666-6666-6666-6666-666666666666"
	)
	seed := []string{
		`INSERT INTO accounts (id, name, type, opening_date, interest_rate, track_lots, closed_date)
		 VALUES ('` + loan + `', 'Juniper Auto Loan', 'loan', '2024-01-01', 9.9999, FALSE, NULL),
		        ('` + check + `', 'Cedar Checking', 'checking', '2024-01-01', 0.0125, FALSE, NULL),
		        ('` + brok + `', 'Maple Brokerage', 'investment', '2024-01-01', NULL, TRUE, NULL),
		        ('` + old + `', 'Old Savings', 'savings', '2020-01-01', 4.25, FALSE, '2023-06-30')`,
		`INSERT INTO securities (id, ticker, name, security_type)
		 VALUES ('` + acme + `', 'ACME', 'Acme Index Fund', 'etf')`,
		`INSERT INTO transactions (id, account_id, date, amount, status, transfer_id, transfer_account_id)
		 VALUES ('77777777-7777-7777-7777-777777777777', '` + check + `', '2024-01-15', -500.00, 'cleared',
		         '88888888-8888-8888-8888-888888888888', '` + loan + `'),
		        ('99999999-9999-9999-9999-999999999999', '` + loan + `', '2024-01-15', 500.00, 'cleared',
		         '88888888-8888-8888-8888-888888888888', '` + check + `')`,
		`INSERT INTO scheduled_transactions (id, account_id, amount, frequency, start_date, next_date, transfer_account_id)
		 VALUES ('aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa', '` + check + `', -350.00, 'monthly', '2024-01-01', '2024-02-01', '` + loan + `')`,
		`INSERT INTO reconciliation_sessions (id, account_id, statement_date, statement_balance)
		 VALUES ('bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb', '` + check + `', '2024-01-31', 100.00)`,
		`INSERT INTO investment_transactions (id, account_id, date, transaction_type, security_id, shares, price_per_share, total_amount)
		 VALUES ('` + buy + `', '` + brok + `', '2024-02-01', 'buy', '` + acme + `', 10.12345678, 25.1234, -254.25)`,
		`INSERT INTO investment_lots (id, account_id, security_id, shares, original_shares, cost_per_share, purchase_date, source_transaction_id)
		 VALUES ('cccccccc-cccc-cccc-cccc-cccccccccccc', '` + brok + `', '` + acme + `', 10.12345678, 10.12345678, 25.1234, '2024-02-01', '` + buy + `')`,
		`INSERT INTO investment_positions (id, account_id, security_id, shares, average_cost_per_share)
		 VALUES ('dddddddd-dddd-dddd-dddd-dddddddddddd', '` + brok + `', '` + acme + `', 10.12345678, 25.1234)`,
	}
	for _, q := range seed {
		if _, err := database.Conn().ExecContext(t.Context(), q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}

	// The bug: a rate of 10% or more does not fit the version 041 column.
	if _, err := database.Conn().ExecContext(t.Context(), `UPDATE accounts SET interest_rate = 10 WHERE id = '`+loan+`'`); err == nil {
		t.Fatal("precondition: version 041 accepted an interest rate of 10")
	}

	before := catalogSQL(t, database)
	countsBefore := tableCounts(t, database)
	rowsBefore := map[string][]string{}
	for _, table := range rebuilt042 {
		rowsBefore[table] = rowsAsText(t, database, table)
	}

	applyVersion(t, database, 42)

	t.Run("catalog differs only in the interest_rate type", func(t *testing.T) {
		after := catalogSQL(t, database)
		joined := strings.Join(after, "\n")
		if !strings.Contains(joined, "interest_rate DECIMAL(7,4)") {
			t.Fatalf("accounts.interest_rate was not widened:\n%s", joined)
		}
		norm := func(in []string) []string {
			out := make([]string, 0, len(in))
			for _, s := range in {
				out = append(out, strings.ReplaceAll(s, "interest_rate DECIMAL(7,4)", "interest_rate DECIMAL(5,4)"))
			}
			return out
		}
		b, a := before, norm(after)
		if len(a) != len(b) {
			t.Fatalf("catalog object count changed: %d -> %d\nbefore:\n%s\nafter:\n%s",
				len(b), len(a), strings.Join(b, "\n"), strings.Join(a, "\n"))
		}
		for i := range b {
			if a[i] != b[i] {
				t.Errorf("catalog drift:\n  before: %s\n  after:  %s", b[i], a[i])
			}
		}
	})

	t.Run("every row survives exactly", func(t *testing.T) {
		for _, table := range rebuilt042 {
			after := rowsAsText(t, database, table)
			if strings.Join(after, "\n") != strings.Join(rowsBefore[table], "\n") {
				t.Errorf("%s rows changed:\n  before: %v\n  after:  %v", table, rowsBefore[table], after)
			}
		}
		for table, n := range tableCounts(t, database) {
			if countsBefore[table] != n {
				t.Errorf("%s: %d rows before, %d after", table, countsBefore[table], n)
			}
		}
	})

	t.Run("views read the rebuilt tables", func(t *testing.T) {
		var balance string
		if err := database.Conn().QueryRowContext(t.Context(),
			`SELECT CAST(current_balance AS VARCHAR) FROM account_balances WHERE id = '`+check+`'`).Scan(&balance); err != nil {
			t.Fatal(err)
		}
		if balance != "-500.0000" {
			t.Errorf("account_balances current_balance = %s, want -500.0000", balance)
		}
		var holdings int
		if err := database.Conn().QueryRowContext(t.Context(),
			`SELECT COUNT(*) FROM portfolio_holdings WHERE account_id = '`+brok+`' AND total_shares = 10.12345678`).Scan(&holdings); err != nil {
			t.Fatal(err)
		}
		if holdings != 1 {
			t.Errorf("portfolio_holdings rows for the brokerage = %d, want 1", holdings)
		}
	})

	t.Run("rates from 10 to 100 percent are stored exactly", func(t *testing.T) {
		for _, rate := range []string{"10.0000", "12.5000", "29.9900", "99.9999", "100.0000"} {
			if _, err := database.Conn().ExecContext(t.Context(),
				`UPDATE accounts SET interest_rate = `+rate+` WHERE id = ?`, loan); err != nil {
				t.Fatalf("UPDATE interest_rate = %s: %v", rate, err)
			}
			var got string
			if err := database.Conn().QueryRowContext(t.Context(),
				`SELECT CAST(interest_rate AS VARCHAR) FROM accounts WHERE id = ?`, loan).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != rate {
				t.Errorf("interest_rate = %s, want %s", got, rate)
			}
		}
	})

	t.Run("foreign keys to accounts still hold", func(t *testing.T) {
		_, err := database.Conn().ExecContext(t.Context(),
			`INSERT INTO transactions (account_id, date, amount) VALUES ('eeeeeeee-eeee-eeee-eeee-eeeeeeeeeeee', '2024-03-01', -1)`)
		if err == nil {
			t.Error("a transaction for a missing account was accepted")
		}
	})
}
