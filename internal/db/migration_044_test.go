package db

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// TestMigration044 divides the prices from trades that were stored without a
// split that had already run (HIGH-47), and leaves every other price.
func TestMigration044(t *testing.T) {
	t.Parallel()
	database := openAtVersion(t, 43)

	const (
		plain  = "11111111-1111-1111-1111-111111111111"
		lots   = "11111111-1111-1111-1111-111111111112"
		acme   = "22222222-2222-2222-2222-222222222221" // 2:1 in June, then 3:1 in September
		umbr   = "22222222-2222-2222-2222-222222222222" // 3:1 in September, then 1:3 back-dated to June
		parent = "22222222-2222-2222-2222-222222222223"
		child  = "22222222-2222-2222-2222-222222222224" // a spin-off, then 2:1
		penny  = "22222222-2222-2222-2222-222222222225" // 10:1
	)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := database.Conn().ExecContext(t.Context(), q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO accounts (id, name, type, opening_date, track_lots)
	      VALUES ('` + plain + `', 'Maple Invest Brokerage', 'investment', '2024-01-01', FALSE),
	             ('` + lots + `', 'Cedar Retirement IRA', 'investment', '2024-01-01', TRUE)`)
	for i, id := range []string{acme, umbr, parent, child, penny} {
		exec(`INSERT INTO securities (id, ticker, name, security_type) VALUES (?, ?, ?, 'etf')`,
			id, fmt.Sprintf("TST%d", i), fmt.Sprintf("Test Index %d", i))
	}
	split := func(sec, date, ran string, n, d int) {
		t.Helper()
		exec(`INSERT INTO corporate_actions (action_type, security_id, action_date, parameters, created_at)
		      VALUES (CASE WHEN ? > ? THEN 'split' ELSE 'reverse_split' END, ?, CAST(? AS DATE), ?, CAST(? AS TIMESTAMP))`,
			n, d, sec, date, fmt.Sprintf(`{"numerator":%d,"denominator":%d}`, n, d), ran)
	}
	split(acme, "2024-06-03", "2024-06-03 10:00:00", 2, 1)
	split(acme, "2024-09-02", "2024-09-02 10:00:00", 3, 1)
	split(umbr, "2024-09-02", "2024-09-02 10:00:00", 3, 1)
	split(umbr, "2024-06-03", "2024-09-03 10:00:00", 1, 3)
	split(child, "2024-09-02", "2024-09-02 10:00:00", 2, 1)
	split(penny, "2024-09-02", "2024-09-02 10:00:00", 10, 1)
	exec(`INSERT INTO corporate_actions (action_type, security_id, target_security_id, action_date, parameters)
	      VALUES ('spin_off', '` + parent + `', '` + child + `', '2024-03-01', '{"share_ratio":1,"parent_allocation_pct":80}')`)

	// A trade is an account, a type, a price and the lot it opened for the 10
	// shares that it bought: original shares and cost ("" for none).
	type trade struct{ acct, typ, price, lot string }
	rows := []struct {
		name, sec, date string
		trades          []trade // in the order they were entered
		source          string  // "" for transaction
		stored, want    string
	}{
		{"missed both splits", acme, "2024-03-01", []trade{{plain, "buy", "100", ""}}, "", "100", "16.6667"},
		{"missed the first split only", acme, "2024-03-02", []trade{{plain, "buy", "100", ""}}, "", "33.3333", "16.6667"},
		{"correct", acme, "2024-03-03", []trade{{plain, "buy", "100", ""}}, "", "16.6667", "16.6667"},
		{"a sell", acme, "2024-03-04", []trade{{plain, "sell", "100", ""}}, "", "100", "16.6667"},
		{"on the date of the first split", acme, "2024-06-03", []trade{{plain, "buy", "100", ""}}, "", "100", "16.6667"},
		{"between the splits", acme, "2024-07-01", []trade{{plain, "buy", "100", ""}}, "", "100", "33.3333"},
		{"after both splits", acme, "2024-10-01", []trade{{plain, "buy", "100", ""}}, "", "100", "100.0000"},
		{"manual", acme, "2024-03-05", []trade{{plain, "buy", "100", ""}}, "manual", "100", "100.0000"},
		{"import", acme, "2024-03-06", []trade{{plain, "buy", "100", ""}}, "import", "100", "100.0000"},
		{"api", acme, "2024-03-07", []trade{{plain, "buy", "100", ""}}, "api", "100", "100.0000"},
		{"a dividend explains no price", acme, "2024-03-08", []trade{{plain, "reinvest_dividend", "100", ""}}, "", "100", "100.0000"},
		{"no trade gives it", acme, "2024-03-09", []trade{{plain, "buy", "100", ""}}, "", "77", "77.0000"},
		{"buy with a scaled lot", acme, "2024-03-10", []trade{{lots, "buy", "100", "60 16.6667"}}, "", "100", "16.6667"},
		{"buy with an unscaled lot", acme, "2024-03-11", []trade{{lots, "buy", "100", "10 100"}}, "", "100", "100.0000"},
		{"unscaled lot, but another trade gives it too", acme, "2024-03-12",
			[]trade{{lots, "buy", "100", "10 100"}, {plain, "buy", "100", ""}}, "", "100", "16.6667"},
		{"scaled lot that kept its original shares", acme, "2024-03-17", []trade{{lots, "buy", "100", "10 16.6667"}}, "", "100", "16.6667"},
		{"scaled lot that a spin-off made cheaper", acme, "2024-03-19", []trade{{lots, "buy", "100", "60 13.3333"}}, "", "100", "16.6667"},
		{"unscaled lot that a spin-off made cheaper", acme, "2024-03-18", []trade{{lots, "buy", "100", "10 80"}}, "", "100", "100.0000"},
		{"lot with splits that cancel out", umbr, "2024-03-02", []trade{{lots, "buy", "100", "10 99.9999"}}, "", "300", "99.9999"},
		{"lot that missed the splits that cancel out", umbr, "2024-03-03", []trade{{lots, "buy", "100", "10 100"}}, "", "300", "300.0000"},
		{"the first of two trades gives the new price", acme, "2024-03-13",
			[]trade{{plain, "buy", "100", ""}, {plain, "buy", "120", ""}}, "", "120", "16.6667"},
		// 50 without the first split is 100 with both: 16.6667.
		{"correct for one trade, wrong for another", acme, "2024-03-14",
			[]trade{{plain, "buy", "100", ""}, {plain, "buy", "50", ""}}, "", "16.6667", "16.6667"},
		// 100 is the first trade with no split, but also the second with both.
		{"correct for the second trade", acme, "2024-03-16",
			[]trade{{plain, "buy", "100", ""}, {plain, "buy", "600", ""}}, "", "100", "100.0000"},
		{"half a unit rounds up", acme, "2024-03-15", []trade{{plain, "buy", "0.0009", ""}}, "", "0.0009", "0.0002"}, // 0.00045 -> 0.0005 -> 0.0002
		// 100 / 3 = 33.3333, × 3 = 99.9999. In the order of the dates: 100.
		{"splits in the order they ran", umbr, "2024-03-01", []trade{{plain, "buy", "100", ""}}, "", "300", "99.9999"},
		{"the price of a spin-off", child, "2024-03-01", []trade{{plain, "buy", "20", ""}}, "", "20", "20.0000"},
		{"a trade of the new security on another date", child, "2024-03-04", []trade{{plain, "buy", "20", ""}}, "", "20", "10.0000"},
		{"rounds to $0", penny, "2024-03-01", []trade{{plain, "buy", "0.0004", ""}}, "", "0.0004", "none"},
		{"the first trade rounds to $0", penny, "2024-03-02",
			[]trade{{plain, "buy", "0.0004", ""}, {plain, "buy", "5", ""}}, "", "0.0004", "0.5000"},
		{"manual price that would round to $0", penny, "2024-03-03", []trade{{plain, "buy", "0.0004", ""}}, "manual", "0.0004", "0.0004"},
		{"unscaled lot that would round to $0", penny, "2024-03-04", []trade{{lots, "buy", "0.0004", "10 0.0004"}}, "", "0.0004", "0.0004"},
		{"no trade gives the price, and they round to $0", penny, "2024-03-05", []trade{{plain, "buy", "0.0004", ""}}, "", "0.0003", "0.0003"},
	}
	n := 0
	for _, r := range rows {
		for _, tr := range r.trades {
			n++
			id := fmt.Sprintf("00000000-0000-7000-8000-%012d", 1000-n) // the IDs do not follow the order
			exec(`INSERT INTO investment_transactions
			        (id, account_id, date, transaction_type, security_id, shares, price_per_share, total_amount, created_at)
			      VALUES (?, ?, CAST(? AS DATE), ?, ?, 10, CAST(? AS DECIMAL(19, 4)), -10 * CAST(? AS DECIMAL(19, 4)),
			              TIMESTAMP '2024-12-01 09:00:00' + INTERVAL (?) MINUTE)`,
				id, tr.acct, r.date, tr.typ, r.sec, tr.price, tr.price, n)
			if tr.lot != "" {
				shares, cost, _ := strings.Cut(tr.lot, " ")
				exec(`INSERT INTO investment_lots (account_id, security_id, shares, original_shares, cost_per_share, purchase_date, source_transaction_id)
				      VALUES (?, ?, CAST(? AS DECIMAL(19, 8)), CAST(? AS DECIMAL(19, 8)), CAST(? AS DECIMAL(19, 4)), CAST(? AS DATE), ?)`,
					tr.acct, r.sec, shares, shares, cost, r.date, id)
			}
		}
		source := r.source
		if source == "" {
			source = "transaction"
		}
		exec(`INSERT INTO security_prices (security_id, date, price, source) VALUES (?, CAST(? AS DATE), CAST(? AS DECIMAL(19, 4)), ?)`,
			r.sec, r.date, r.stored, source)
	}

	// The second run finds nothing left to correct.
	for _, run := range []string{"first run", "second run"} {
		applyVersion(t, database, 44)
		for _, r := range rows {
			got := "none"
			if err := database.Conn().QueryRowContext(t.Context(),
				`SELECT CAST(price AS VARCHAR) FROM security_prices
				 WHERE CAST(security_id AS VARCHAR) = ? AND date = CAST(? AS DATE)`, r.sec, r.date,
			).Scan(&got); err != nil && !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("%s: %v", r.name, err)
			}
			if got != r.want {
				t.Errorf("%s, %s: price = %s, want %s", run, r.name, got, r.want)
			}
		}
	}

	var left int
	if err := database.Conn().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM duckdb_tables() WHERE table_name LIKE 'high47%'`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("%d temporary tables left, want 0", left)
	}
}
