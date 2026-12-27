package db

import "testing"

// TestMigration040 reprices the sells and fee liquidations that were saved
// with a commission before CRIT-07. Those rows kept total_amount = shares ×
// price + commission; from 040 on the price is (total_amount + commission) /
// shares. Each row keeps its total_amount, so no cash balance changes. A
// sell's auto price moves with it (to the first sell's new price, when sells
// on one date share the old price), unless a buy or a sell with no commission
// on that date has the old price. Other rows and other prices do not change.
func TestMigration040(t *testing.T) {
	t.Parallel()
	database := openAtVersion(t, 39)

	const (
		acct    = "11111111-1111-1111-1111-111111111111"
		acme    = "22222222-2222-2222-2222-222222222222"
		umbr    = "33333333-3333-3333-3333-333333333333"
		buyAcme = "00000000-0000-7000-8000-000000000001"
		sellNet = "00000000-0000-7000-8000-000000000002" // 10 sh, total 1490, commission 10
		sellOdd = "00000000-0000-7000-8000-000000000003" // 3 sh, total 100, commission 1
		sellNo  = "00000000-0000-7000-8000-000000000004" // commission 0
		sellNul = "00000000-0000-7000-8000-000000000005" // commission NULL
		feeLiq  = "00000000-0000-7000-8000-000000000006" // 1 sh, fee 118, commission 2
		buyUmbr = "00000000-0000-7000-8000-000000000007"
		sellBuy = "00000000-0000-7000-8000-000000000008" // same day and price as buyUmbr
		sellHlf = "00000000-0000-7000-8000-000000000009" // 2 sh, total 99.9601, commission 0.04
		sellAm  = "00000000-0000-7000-8000-00000000000a" // 10 sh, old 95, entered first
		sellPm  = "00000000-0000-7000-8000-00000000000b" // 5 sh, old 95, entered later
		lot     = "44444444-4444-4444-4444-444444444444"
	)
	seed := []string{
		`INSERT INTO accounts (id, name, type, opening_date, track_lots)
		 VALUES ('` + acct + `', 'Maple Invest Brokerage', 'investment', '2024-01-01', TRUE)`,
		`INSERT INTO securities (id, ticker, name, security_type)
		 VALUES ('` + acme + `', 'ACME', 'Acme Total Market Index', 'etf'),
		        ('` + umbr + `', 'UMBR', 'Umbrella Total Bond', 'mutual_fund')`,
		`INSERT INTO investment_transactions
		   (id, account_id, date, transaction_type, security_id, shares, price_per_share, total_amount, commission)
		 VALUES ('` + buyAcme + `', '` + acct + `', '2024-03-01', 'buy',  '` + acme + `', 20, 100, -2010, 10),
		        ('` + sellNet + `', '` + acct + `', '2024-03-15', 'sell', '` + acme + `', 10, 148, 1490, 10),
		        ('` + sellOdd + `', '` + acct + `', '2024-04-01', 'sell', '` + acme + `', 3, 33, 100, 1),
		        ('` + sellNo + `',  '` + acct + `', '2024-05-01', 'sell', '` + acme + `', 2, 120, 240, 0),
		        ('` + sellNul + `', '` + acct + `', '2024-05-02', 'sell', '` + acme + `', 1, 121, 121, NULL),
		        ('` + sellHlf + `', '` + acct + `', '2024-05-03', 'sell', '` + acme + `', 2, 49.9601, 99.9601, 0.04),
		        ('` + feeLiq + `',  '` + acct + `', '2024-06-01', 'fee_liquidation', '` + umbr + `', 1, 116, 118, 2),
		        ('` + buyUmbr + `', '` + acct + `', '2024-07-01', 'buy',  '` + umbr + `', 5, 50, -250, 0),
		        ('` + sellBuy + `', '` + acct + `', '2024-07-01', 'sell', '` + umbr + `', 5, 50, 260, 10)`,
		// Two sells on one date at one old price. The auto price is the first
		// one's (autoCreatePrice keeps the price that is already on file), so
		// it must move to the first one's new price, 97, not the lower 95.4.
		`INSERT INTO investment_transactions
		   (id, account_id, date, transaction_type, security_id, shares, price_per_share, total_amount, commission, created_at)
		 VALUES ('` + sellPm + `', '` + acct + `', '2024-08-01', 'sell', '` + acme + `', 5, 95, 476, 1, '2024-08-01 15:00:00'),
		        ('` + sellAm + `', '` + acct + `', '2024-08-01', 'sell', '` + acme + `', 10, 95, 960, 10, '2024-08-01 09:00:00')`,
		// The sell's lot junction has an FK to investment_transactions(id):
		// the reprice must update the row in place.
		`INSERT INTO investment_lots (id, account_id, security_id, shares, original_shares, cost_per_share, purchase_date, source_transaction_id)
		 VALUES ('` + lot + `', '` + acct + `', '` + acme + `', 4, 20, 100, '2024-03-01', '` + buyAcme + `')`,
		`INSERT INTO investment_transaction_lots (transaction_id, lot_id, shares)
		 VALUES ('` + sellNet + `', '` + lot + `', 10)`,
		`INSERT INTO security_prices (security_id, date, price, source)
		 VALUES ('` + acme + `', '2024-03-15', 148, 'transaction'),
		        ('` + acme + `', '2024-04-01', 33, 'transaction'),
		        ('` + acme + `', '2024-05-01', 120, 'transaction'),
		        ('` + acme + `', '2024-05-03', 49.9601, 'transaction'),
		        ('` + acme + `', '2024-08-01', 95, 'transaction'),
		        ('` + umbr + `', '2024-06-01', 116, 'manual'),
		        ('` + umbr + `', '2024-07-01', 50, 'transaction')`,
	}
	for _, q := range seed {
		if _, err := database.Conn().ExecContext(t.Context(), q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}

	applyVersion(t, database, 40)

	txnRows := []struct {
		id, price, total string
	}{
		{buyAcme, "100.0000", "-2010.0000"}, // a buy keeps the buy formula
		{sellNet, "150.0000", "1490.0000"},  // (1490 + 10) / 10
		{sellOdd, "33.6667", "100.0000"},    // (100 + 1) / 3, rounded
		{sellNo, "120.0000", "240.0000"},    // no commission
		{sellNul, "121.0000", "121.0000"},   // NULL commission
		// (99.9601 + 0.04) / 2 = 50.00005, an exact half at 4 places, rounds
		// away from zero as the Go code stores it.
		{sellHlf, "50.0001", "99.9601"},
		{feeLiq, "120.0000", "118.0000"}, // (118 + 2) / 1
		{buyUmbr, "50.0000", "-250.0000"},
		{sellBuy, "54.0000", "260.0000"}, // (260 + 10) / 5
		{sellAm, "97.0000", "960.0000"},  // (960 + 10) / 10
		{sellPm, "95.4000", "476.0000"},  // (476 + 1) / 5
	}
	for _, r := range txnRows {
		var price, total string
		if err := database.Conn().QueryRowContext(t.Context(),
			`SELECT CAST(price_per_share AS VARCHAR), CAST(total_amount AS VARCHAR)
			 FROM investment_transactions WHERE CAST(id AS VARCHAR) = ?`, r.id,
		).Scan(&price, &total); err != nil {
			t.Fatalf("read %s: %v", r.id, err)
		}
		if price != r.price || total != r.total {
			t.Errorf("row %s: price %s, total %s; want price %s, total %s", r.id, price, total, r.price, r.total)
		}
	}

	priceRows := []struct {
		sec, date, want string
	}{
		{acme, "2024-03-15", "150.0000"}, // the sell's auto price moves with it
		{acme, "2024-04-01", "33.6667"},
		{acme, "2024-05-01", "120.0000"}, // no commission: not changed
		{acme, "2024-05-03", "50.0001"},
		{acme, "2024-08-01", "97.0000"},  // the first sell's new price
		{umbr, "2024-06-01", "116.0000"}, // manual: never changed
		{umbr, "2024-07-01", "50.0000"},  // the buy on that date has the same price: kept
	}
	for _, r := range priceRows {
		var got string
		if err := database.Conn().QueryRowContext(t.Context(),
			`SELECT CAST(price AS VARCHAR) FROM security_prices
			 WHERE CAST(security_id AS VARCHAR) = ? AND date = CAST(? AS DATE)`, r.sec, r.date,
		).Scan(&got); err != nil {
			t.Fatalf("read price %s %s: %v", r.sec, r.date, err)
		}
		if got != r.want {
			t.Errorf("price %s on %s = %s, want %s", r.sec, r.date, got, r.want)
		}
	}

	var junctions int
	if err := database.Conn().QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM investment_transaction_lots WHERE CAST(transaction_id AS VARCHAR) = ?`, sellNet,
	).Scan(&junctions); err != nil {
		t.Fatalf("count junctions: %v", err)
	}
	if junctions != 1 {
		t.Errorf("sell junctions = %d, want 1", junctions)
	}
}
