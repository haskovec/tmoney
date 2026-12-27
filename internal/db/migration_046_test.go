package db

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

// widened046 lists each table that migration 046 rebuilds and its column
// that keeps an amount per share.
var widened046 = []struct{ table, column string }{
	{"investment_transactions", "price_per_share"},
	{"investment_lots", "cost_per_share"},
	{"investment_transaction_lots", "cost_per_share"},
	{"investment_positions", "average_cost_per_share"},
	{"security_prices", "price"},
}

// rowsAtEightPlaces is rowsAsText, with the per-share column of the table
// read at 8 places. Before the migration the column has 4 places and prints
// them, so the cast makes the text of each row comparable with the text
// after it.
func rowsAtEightPlaces(t *testing.T, database *DB, table, column string) []string {
	t.Helper()
	q := fmt.Sprintf(`SELECT CAST(r AS VARCHAR) FROM (SELECT * REPLACE (CAST(%[1]s AS DECIMAL(19, 8)) AS %[1]s) FROM %[2]s) r ORDER BY r.id`, column, table)
	return queryText(t, database, q)
}

// queryText runs q, which returns one text column, and returns its rows.
func queryText(t *testing.T, database *DB, q string) []string {
	t.Helper()
	rows, err := database.Conn().QueryContext(t.Context(), q)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatalf("scan: %v", err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	return out
}

// holdingsText reads the portfolio_holdings view with its amounts at one
// scale. The scale of total_cost_basis follows the scale of the columns that
// it multiplies, so the casts make the rows before and after comparable.
func holdingsText(t *testing.T, database *DB) []string {
	t.Helper()
	return queryText(t, database, `
		SELECT CAST(account_id AS VARCHAR) || ' ' || CAST(security_id AS VARCHAR) || ' ' || account_name || ' ' || ticker
		       || ' ' || CAST(CAST(total_shares AS DECIMAL(38, 8)) AS VARCHAR)
		       || ' ' || CAST(CAST(total_cost_basis AS DECIMAL(38, 16)) AS VARCHAR)
		FROM portfolio_holdings ORDER BY account_id, security_id`)
}

// seed046 writes fictional rows into every table that migration 046 rebuilds:
// a fixed set that has each kind of row (an account of each investment type,
// a closed account, NULL prices, open and closed lots, junction rows with
// and without their basis columns, and prices of each source), and n more
// rows of random values from r.
func seed046(t *testing.T, database *DB, r *rand.Rand, n int) {
	t.Helper()
	const (
		lots   = "11111111-1111-1111-1111-111111111111"
		plain  = "11111111-1111-1111-1111-111111111112"
		hsa    = "11111111-1111-1111-1111-111111111113"
		closed = "11111111-1111-1111-1111-111111111114"
		acme   = "22222222-2222-2222-2222-222222222221"
		umbr   = "22222222-2222-2222-2222-222222222222"
		buy    = "33333333-3333-3333-3333-333333333331"
		sell   = "33333333-3333-3333-3333-333333333332"
	)
	exec := func(q string) {
		t.Helper()
		if _, err := database.Conn().ExecContext(t.Context(), q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	exec(`INSERT INTO accounts (id, name, type, opening_date, track_lots, active, closed_date)
		 VALUES ('` + lots + `', 'Maple Invest Brokerage', 'investment', '2024-01-01', TRUE, TRUE, NULL),
		        ('` + plain + `', 'Cedar Retirement IRA', 'investment', '2024-01-01', FALSE, TRUE, NULL),
		        ('` + hsa + `', 'Birch Health Invest', 'hsa_investment', '2024-01-01', FALSE, TRUE, NULL),
		        ('` + closed + `', 'Old Alder Brokerage', 'investment', '2020-01-01', TRUE, FALSE, '2023-06-30')`)
	exec(`INSERT INTO securities (id, ticker, name, security_type)
		 VALUES ('` + acme + `', 'ACME', 'Acme Index Fund', 'etf'), ('` + umbr + `', 'UMBR', 'Umbrella Growth', 'stock')`)
	exec(`INSERT INTO investment_transactions (id, account_id, date, transaction_type, security_id, shares, price_per_share, total_amount, commission, memo, status, transfer_id, transfer_account_id)
		 VALUES ('` + buy + `', '` + lots + `', '2024-02-01', 'buy', '` + acme + `', 10.12345678, 25.1234, -254.3349, 0.0000, 'first buy', 'cleared', NULL, NULL),
		        ('` + sell + `', '` + lots + `', '2024-03-01', 'sell', '` + acme + `', 4, 30.5, 121.9900, 0.0100, NULL, 'pending', NULL, NULL),
		        ('33333333-3333-3333-3333-333333333333', '` + plain + `', '2024-02-01', 'transfer_shares', '` + umbr + `', 3, NULL, 90.0000, 0, NULL, 'pending',
		         '44444444-4444-4444-4444-444444444444', '` + hsa + `'),
		        ('33333333-3333-3333-3333-333333333334', '` + hsa + `', '2024-02-01', 'transfer_shares', '` + umbr + `', 3, NULL, -90.0000, 0, NULL, 'pending',
		         '44444444-4444-4444-4444-444444444444', '` + plain + `'),
		        ('33333333-3333-3333-3333-333333333335', '` + plain + `', '2024-02-15', 'dividend', '` + umbr + `', NULL, NULL, 12.3400, 0, NULL, 'reconciled', NULL, NULL),
		        ('33333333-3333-3333-3333-333333333336', '` + plain + `', '2024-02-16', 'deposit', NULL, NULL, NULL, 500.0000, NULL, NULL, 'pending', NULL, NULL),
		        ('33333333-3333-3333-3333-333333333337', '` + closed + `', '2021-02-16', 'buy', '` + umbr + `', 2, 0.0002, -0.0004, 0, NULL, 'pending', NULL, NULL)`)
	exec(`INSERT INTO investment_lots (id, account_id, security_id, shares, original_shares, cost_per_share, purchase_date, source_transaction_id, closed)
		 VALUES ('55555555-5555-5555-5555-555555555551', '` + lots + `', '` + acme + `', 6.12345678, 10.12345678, 25.1234, '2024-02-01', '` + buy + `', FALSE),
		        ('55555555-5555-5555-5555-555555555552', '` + lots + `', '` + umbr + `', 0, 5, 40, '2024-01-15', '` + buy + `', TRUE),
		        ('55555555-5555-5555-5555-555555555553', '` + closed + `', '` + umbr + `', 2, 2, 0.0002, '2021-02-16', '33333333-3333-3333-3333-333333333337', FALSE)`)
	exec(`INSERT INTO investment_transaction_lots (id, transaction_id, lot_id, shares, lot_shares, cost_per_share)
		 VALUES ('66666666-6666-6666-6666-666666666661', '` + sell + `', '55555555-5555-5555-5555-555555555551', 4, 4, 25.1234),
		        ('66666666-6666-6666-6666-666666666662', '` + sell + `', '55555555-5555-5555-5555-555555555552', 5, NULL, NULL)`)
	exec(`INSERT INTO investment_positions (id, account_id, security_id, shares, average_cost_per_share)
		 VALUES ('77777777-7777-7777-7777-777777777771', '` + plain + `', '` + umbr + `', 7.5, 33.3333),
		        ('77777777-7777-7777-7777-777777777772', '` + hsa + `', '` + umbr + `', 3, 30),
		        ('77777777-7777-7777-7777-777777777773', '` + plain + `', '` + acme + `', 0, 0)`)
	exec(`INSERT INTO security_prices (id, security_id, date, price, source)
		 VALUES ('88888888-8888-8888-8888-888888888881', '` + acme + `', '2024-02-01', 25.1234, 'transaction'),
		        ('88888888-8888-8888-8888-888888888882', '` + acme + `', '2024-02-02', 26, 'manual'),
		        ('88888888-8888-8888-8888-888888888883', '` + umbr + `', '2024-02-01', 0.0001, 'import'),
		        ('88888888-8888-8888-8888-888888888884', '` + umbr + `', '2024-02-02', 31.9999, 'api')`)

	// Random rows: amounts per share at the 4 places that the columns keep
	// before the migration, and shares at 8.
	perShare := func() string { return fmt.Sprintf("%d.%04d", r.Int63n(100_000_000), r.Int63n(10_000)) }
	// A price is above $0 (CHECK (price > 0)).
	price := func() string { return fmt.Sprintf("%d.%04d", r.Int63n(100_000_000), 1+r.Int63n(9_999)) }
	shares := func() string { return fmt.Sprintf("%d.%08d", r.Int63n(10_000_000), r.Int63n(100_000_000)) }
	total := func() string { return fmt.Sprintf("%d.%04d", r.Int63n(10_000_000_000)-5_000_000_000, r.Int63n(10_000)) }
	accounts := []string{lots, plain, hsa, closed}
	secs := []string{acme, umbr}
	for i := range n {
		acct, sec := accounts[r.Intn(len(accounts))], secs[r.Intn(len(secs))]
		paid := perShare()
		if r.Intn(4) == 0 {
			paid = "NULL"
		}
		txn := fmt.Sprintf("a0000000-0000-0000-0000-%012d", i)
		exec(fmt.Sprintf(`INSERT INTO investment_transactions (id, account_id, date, transaction_type, security_id, shares, price_per_share, total_amount)
			VALUES ('%s', '%s', DATE '2024-01-01' + %d, 'buy', '%s', %s, %s, %s)`,
			txn, acct, r.Intn(365), sec, shares(), paid, total()))
		lot := fmt.Sprintf("b0000000-0000-0000-0000-%012d", i)
		exec(fmt.Sprintf(`INSERT INTO investment_lots (id, account_id, security_id, shares, original_shares, cost_per_share, purchase_date, source_transaction_id, closed)
			VALUES ('%s', '%s', '%s', %s, %s, %s, DATE '2024-01-01' + %d, '%s', %v)`,
			lot, acct, sec, shares(), shares(), perShare(), r.Intn(365), txn, r.Intn(3) == 0))
		basis := perShare()
		if r.Intn(4) == 0 {
			basis = "NULL"
		}
		exec(fmt.Sprintf(`INSERT INTO investment_transaction_lots (id, transaction_id, lot_id, shares, lot_shares, cost_per_share)
			VALUES ('c0000000-0000-0000-0000-%012d', '%s', '%s', %s, %s, %s)`,
			i, txn, lot, shares(), shares(), basis))
		exec(fmt.Sprintf(`INSERT INTO security_prices (id, security_id, date, price, source)
			VALUES ('d0000000-0000-0000-0000-%012d', '%s', DATE '2025-01-01' + %d, %s, 'import')`,
			i, sec, i, price()))
	}
	// One position of each pair, with a random average.
	for i, pair := range [][2]string{{lots, umbr}, {closed, acme}, {hsa, acme}} {
		exec(fmt.Sprintf(`INSERT INTO investment_positions (id, account_id, security_id, shares, average_cost_per_share)
			VALUES ('e0000000-0000-0000-0000-%012d', '%s', '%s', %s, %s)`, i, pair[0], pair[1], shares(), perShare()))
	}
}

// TestMigration046 pins MED-20: each column that keeps an amount per share
// keeps 8 places after the migration, every row of every rebuilt table keeps
// its ID and each value, the views give the same rows, and the catalog is
// otherwise the same. Each seed adds a different set of random rows.
func TestMigration046(t *testing.T) {
	t.Parallel()
	for _, seed := range []int64{46, 2046, 20461221} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			database := openAtVersion(t, 45)
			seed046(t, database, rand.New(rand.NewSource(seed)), 25)

			// The bug: a price of $0.00015 does not keep its digits.
			var stored string
			if err := database.Conn().QueryRowContext(t.Context(), `SELECT CAST(CAST(0.00015 AS DECIMAL(19, 4)) AS VARCHAR)`).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if stored != "0.0002" {
				t.Fatalf("precondition: DECIMAL(19, 4) keeps 0.00015 as %s", stored)
			}

			before := catalogSQL(t, database)
			counts := map[string]int{}
			rowsBefore := map[string][]string{}
			for _, w := range widened046 {
				rowsBefore[w.table] = rowsAtEightPlaces(t, database, w.table, w.column)
				counts[w.table] = len(rowsBefore[w.table])
			}
			untouched := []string{"accounts", "securities", "transactions"}
			for _, table := range untouched {
				rowsBefore[table] = rowsAsText(t, database, table)
			}
			holdingsBefore := holdingsText(t, database)
			balancesBefore := queryText(t, database, `SELECT CAST(r AS VARCHAR) FROM account_balances r ORDER BY r.id`)

			applyVersion(t, database, 46)

			t.Run("catalog differs only in the per-share types", func(t *testing.T) {
				after := catalogSQL(t, database)
				joined := strings.Join(after, "\n")
				for _, w := range widened046 {
					if !strings.Contains(joined, " "+w.column+" DECIMAL(19,8)") {
						t.Errorf("%s.%s was not widened:\n%s", w.table, w.column, joined)
					}
				}
				norm := strings.NewReplacer(
					"price_per_share DECIMAL(19,8)", "price_per_share DECIMAL(19,4)",
					"cost_per_share DECIMAL(19,8)", "cost_per_share DECIMAL(19,4)",
					" price DECIMAL(19,8)", " price DECIMAL(19,4)",
				)
				if len(after) != len(before) {
					t.Fatalf("catalog object count changed: %d -> %d\nbefore:\n%s\nafter:\n%s",
						len(before), len(after), strings.Join(before, "\n"), joined)
				}
				for i := range before {
					if got := norm.Replace(after[i]); got != before[i] {
						t.Errorf("catalog drift:\n  before: %s\n  after:  %s", before[i], got)
					}
				}
			})

			t.Run("every row keeps its ID and each value", func(t *testing.T) {
				for _, w := range widened046 {
					after := rowsAsText(t, database, w.table)
					if strings.Join(after, "\n") != strings.Join(rowsBefore[w.table], "\n") {
						t.Errorf("%s rows changed:\n  before: %v\n  after:  %v", w.table, rowsBefore[w.table], after)
					}
					if len(after) != counts[w.table] {
						t.Errorf("%s: %d rows before, %d after", w.table, counts[w.table], len(after))
					}
				}
				for _, table := range untouched {
					if after := rowsAsText(t, database, table); strings.Join(after, "\n") != strings.Join(rowsBefore[table], "\n") {
						t.Errorf("%s rows changed", table)
					}
				}
			})

			t.Run("views give the same rows", func(t *testing.T) {
				if after := holdingsText(t, database); strings.Join(after, "\n") != strings.Join(holdingsBefore, "\n") {
					t.Errorf("portfolio_holdings changed:\n  before: %v\n  after:  %v", holdingsBefore, after)
				}
				after := queryText(t, database, `SELECT CAST(r AS VARCHAR) FROM account_balances r ORDER BY r.id`)
				if strings.Join(after, "\n") != strings.Join(balancesBefore, "\n") {
					t.Errorf("account_balances changed:\n  before: %v\n  after:  %v", balancesBefore, after)
				}
			})

			t.Run("a price below a cent keeps 8 places", func(t *testing.T) {
				for _, w := range widened046 {
					var got string
					q := fmt.Sprintf(`SELECT CAST(CAST('0.00015' AS %s) AS VARCHAR)`, columnType(t, database, w.table, w.column))
					if err := database.Conn().QueryRowContext(t.Context(), q).Scan(&got); err != nil {
						t.Fatal(err)
					}
					if got != "0.00015000" {
						t.Errorf("%s.%s keeps 0.00015 as %s", w.table, w.column, got)
					}
				}
			})

			t.Run("keys and checks still hold", func(t *testing.T) {
				for _, q := range []string{
					// FK to accounts.
					`INSERT INTO investment_transactions (account_id, date, transaction_type, total_amount)
					 VALUES ('99999999-9999-9999-9999-999999999999', '2024-03-01', 'deposit', 1)`,
					// CHECK (price > 0): half of the 8th place rounds to 0.
					`INSERT INTO security_prices (security_id, date, price, source)
					 VALUES ('22222222-2222-2222-2222-222222222221', '2030-01-01', 0.000000004, 'manual')`,
					// UNIQUE (security_id, date).
					`INSERT INTO security_prices (security_id, date, price, source)
					 VALUES ('22222222-2222-2222-2222-222222222221', '2024-02-01', 1, 'manual')`,
					// UNIQUE (account_id, security_id).
					`INSERT INTO investment_positions (account_id, security_id, shares, average_cost_per_share)
					 VALUES ('11111111-1111-1111-1111-111111111112', '22222222-2222-2222-2222-222222222222', 1, 1)`,
					// The primary key of the junction.
					`INSERT INTO investment_transaction_lots (id, transaction_id, lot_id, shares)
					 VALUES ('66666666-6666-6666-6666-666666666661', '33333333-3333-3333-3333-333333333332', '55555555-5555-5555-5555-555555555551', 1)`,
				} {
					if _, err := database.Conn().ExecContext(t.Context(), q); err == nil {
						t.Errorf("accepted, want refused:\n%s", q)
					}
				}
			})
		})
	}
}

// columnType returns the SQL type of table.column, as the catalog gives it.
func columnType(t *testing.T, database *DB, table, column string) string {
	t.Helper()
	var typ string
	if err := database.Conn().QueryRowContext(t.Context(),
		`SELECT data_type FROM duckdb_columns() WHERE table_name = ? AND column_name = ?`, table, column).Scan(&typ); err != nil {
		t.Fatalf("type of %s.%s: %v", table, column, err)
	}
	return typ
}
