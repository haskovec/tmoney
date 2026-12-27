package db

import (
	"database/sql"
	"testing"
)

// TestMigration041 backfills the two new columns of investment_transaction_lots:
// cost_per_share, the lot's cost when the transaction took the shares, and
// lot_shares, those shares in the units of the lot now. A split or a spin-off
// that the engine ran on a lot after a junction was written changes both: the
// cost goes back through it, and a split scales lot_shares. An action that ran
// before the junction, or on a lot that was closed then, or (a split) on a lot
// bought after its date, does not. A lot that a deleted sale opened again was
// closed at the splits between: shares = original_shares - SUM(lot_shares)
// shows which splits scaled it, and when two sets of splits agree with it, the
// lot's own source transaction does.
func TestMigration041(t *testing.T) {
	t.Parallel()
	database := openAtVersion(t, 40)

	const (
		acct = "11111111-1111-1111-1111-111111111111"
		acme = "22222222-2222-2222-2222-222222222222" // two splits
		umbr = "33333333-3333-3333-3333-333333333333" // a spin-off
		plan = "44444444-4444-4444-4444-444444444444" // no action
		tide = "55555555-5555-5555-5555-555555555555" // three splits
		grnt = "66666666-6666-6666-6666-666666666666" // a split before a back-dated buy, then two more

		buy  = "00000000-0000-7000-8000-000000000001"
		sell = "00000000-0000-7000-8000-000000000002"
		bT1  = "00000000-0000-7000-8000-000000000003"
		bT2  = "00000000-0000-7000-8000-000000000004"
		bV   = "00000000-0000-7000-8000-000000000005"
		bW   = "00000000-0000-7000-8000-000000000006"

		lotA = "00000000-0000-7000-8000-0000000000a1" // open through both splits
		lotB = "00000000-0000-7000-8000-0000000000b1" // closed before the first split
		lotC = "00000000-0000-7000-8000-0000000000c1" // bought after the first split's date
		lotG = "00000000-0000-7000-8000-0000000000d1" // open at the first split, closed after it
		lotD = "00000000-0000-7000-8000-0000000000e1" // open through the spin-off
		lotF = "00000000-0000-7000-8000-0000000000f1" // closed before the spin-off
		lotP = "00000000-0000-7000-8000-000000000011" // no action
		lotR = "00000000-0000-7000-8000-000000000021" // closed at both splits, opened again after them
		lotS = "00000000-0000-7000-8000-000000000031" // closed at the first split, opened again before the second
		lotH = "00000000-0000-7000-8000-000000000041" // no set of splits agrees with its shares
		lotT = "00000000-0000-7000-8000-000000000051" // scaled by the 3:1 split, not the last 2:1
		lotU = "00000000-0000-7000-8000-000000000061" // scaled by the last 2:1 split, not the 3:1
		lotV = "00000000-0000-7000-8000-000000000071" // caught up to an earlier split; scaled by the last split only
		lotW = "00000000-0000-7000-8000-000000000081" // back-dated, not caught up; scaled by the 3:1 split only
		gone = "00000000-0000-7000-8000-000000000099" // no lot row

		jA1 = "00000000-0000-7000-8000-00000000a001" // before both splits
		jA2 = "00000000-0000-7000-8000-00000000a002" // between the splits
		jA3 = "00000000-0000-7000-8000-00000000a003" // after both splits
		jB1 = "00000000-0000-7000-8000-00000000b001"
		jC1 = "00000000-0000-7000-8000-00000000c001"
		jG1 = "00000000-0000-7000-8000-00000000d001"
		jG2 = "00000000-0000-7000-8000-00000000d002"
		jD1 = "00000000-0000-7000-8000-00000000e001"
		jD2 = "00000000-0000-7000-8000-00000000e002"
		jF1 = "00000000-0000-7000-8000-00000000f001"
		jP1 = "00000000-0000-7000-8000-000000001101"
		jR1 = "00000000-0000-7000-8000-000000002101"
		jS1 = "00000000-0000-7000-8000-000000003101"
		jH1 = "00000000-0000-7000-8000-000000004101"
		jT1 = "00000000-0000-7000-8000-000000005101"
		jT2 = "00000000-0000-7000-8000-000000005102"
		jU1 = "00000000-0000-7000-8000-000000006101"
		jU2 = "00000000-0000-7000-8000-000000006102"
		jV1 = "00000000-0000-7000-8000-000000007101"
		jV2 = "00000000-0000-7000-8000-000000007102"
		jW1 = "00000000-0000-7000-8000-000000008101"
		jW2 = "00000000-0000-7000-8000-000000008102"
		jX1 = "00000000-0000-7000-8000-000000009901"
	)
	seed := []string{
		`INSERT INTO accounts (id, name, type, opening_date, track_lots)
		 VALUES ('` + acct + `', 'Maple Invest Brokerage', 'investment', '2024-01-01', TRUE)`,
		`INSERT INTO securities (id, ticker, name, security_type)
		 VALUES ('` + acme + `', 'ACME', 'Acme Total Market Index', 'etf'),
		        ('` + umbr + `', 'UMBR', 'Umbrella Holdings', 'stock'),
		        ('` + plan + `', 'PLAN', 'Plain Bond Index', 'mutual_fund'),
		        ('` + tide + `', 'TIDE', 'Tidewater Industrial', 'stock'),
		        ('` + grnt + `', 'GRNT', 'Granite Works', 'stock')`,
		// The junctions need a transaction row (FK); the lots do not.
		`INSERT INTO investment_transactions
		   (id, account_id, date, transaction_type, security_id, shares, price_per_share, total_amount)
		 VALUES ('` + buy + `', '` + acct + `', '2024-01-10', 'buy', '` + acme + `', 10, 100, -1000),
		        ('` + sell + `', '` + acct + `', '2024-02-01', 'sell', '` + acme + `', 4, 150, 600),
		        ('` + bT1 + `', '` + acct + `', '2024-01-10', 'buy', '` + tide + `', 10, 60, -600),
		        ('` + bT2 + `', '` + acct + `', '2024-01-11', 'buy', '` + tide + `', 10, 60, -600),
		        ('` + bV + `', '` + acct + `', '2024-01-15', 'buy', '` + grnt + `', 10, 80, -800),
		        ('` + bW + `', '` + acct + `', '2024-01-16', 'buy', '` + tide + `', 10, 60, -600)`,
		// ACME: a 2:1 split dated 2024-03-01 but entered on 2024-03-10, then a
		// 3:1 split dated and entered on 2024-05-02.
		`INSERT INTO corporate_actions (id, action_type, security_id, action_date, parameters, created_at)
		 VALUES (uuidv7(), 'split', '` + acme + `', '2024-03-01', '{"numerator":2,"denominator":1}', '2024-03-10 12:00:00'),
		        (uuidv7(), 'split', '` + acme + `', '2024-05-02', '{"numerator":3,"denominator":1}', '2024-05-02 12:00:00'),
		        (uuidv7(), 'spin_off', '` + umbr + `', '2024-06-01', '{"share_ratio":0.5,"parent_allocation_pct":80}', '2024-06-01 12:00:00'),
		        (uuidv7(), 'split', '` + tide + `', '2024-01-20', '{"numerator":2,"denominator":1}', '2024-01-20 12:00:00'),
		        (uuidv7(), 'split', '` + tide + `', '2024-03-01', '{"numerator":3,"denominator":1}', '2024-03-10 12:00:00'),
		        (uuidv7(), 'split', '` + tide + `', '2024-05-02', '{"numerator":2,"denominator":1}', '2024-05-02 12:00:00'),
		        (uuidv7(), 'split', '` + grnt + `', '2024-01-20', '{"numerator":2,"denominator":1}', '2024-01-20 12:00:00'),
		        (uuidv7(), 'split', '` + grnt + `', '2024-03-01', '{"numerator":4,"denominator":1}', '2024-03-10 12:00:00'),
		        (uuidv7(), 'split', '` + grnt + `', '2024-05-02', '{"numerator":2,"denominator":1}', '2024-05-02 12:00:00')`,
		// Lots as the engine left them. lotA: 10 @ 100, 4 sold, 2:1 (12 @ 50),
		// 2 sold, 3:1 (30 @ 16.6667), 6 sold. lotB: 5 @ 80, all sold before
		// the split. lotC: 3 @ 40 bought after the 2:1 split's date, 1 sold
		// before that split was entered, 3:1 (6 @ 13.3333). lotG: 6 @ 90, 2 sold, 2:1 (8 @ 45), 8 sold.
		// lotD: 10 @ 60, 3 sold, spin-off (7 @ 48), 1 sold. lotF: 2 @ 50, all
		// sold before the spin-off. lotP: 8 @ 12.3456, 5 sold.
		//
		// lotR: 10 @ 70, 4 sold, 6 sold (closed), both splits, the sale of 6
		// deleted (6 @ 70 again). lotS: 10 @ 60, 4 sold, 6 sold (closed),
		// 2:1, the sale of 6 deleted (6 @ 60), 3:1 (18 @ 20). lotH: 10 @ 100,
		// 2 sold, 3 sold, both splits (30 @ 16.6667), the sale of 3 deleted by
		// a binary before 041, which gave back 3 pre-split shares (33).
		//
		// TIDE splits 2:1, then 3:1, then 2:1; lotT and lotU each have their
		// own buy. lotT: 10 @ 60, 2:1 (20 @ 30), 1 sold, 3:1 (57 @ 10), 1
		// sold, a sale of 56 (closed), the last 2:1, that sale deleted (56 @
		// 10). lotU: 10 @ 60, 2:1 (20 @ 30), 1 sold, a sale of 19 (closed),
		// 3:1, that sale deleted (19 @ 30), 1 sold, the last 2:1 (36 @ 15).
		// For both, original_shares - shares = 4 = 3×1 + 1 = 2×1 + 2×1, so
		// the sum agrees with either set; original_shares / 10 tells them
		// apart.
		//
		// GRNT splits 2:1, then 4:1, then 2:1. lotV is a buy dated before the
		// 2:1 split but entered after it, with --catch-up-splits: 10 @ 80,
		// caught up (20 @ 40), 1 sold, a sale of 19 (closed), 4:1, that sale
		// deleted (19 @ 40), 2 sold, the last 2:1 (34 @ 20).
		// original_shares - shares = 6 = 4×1 + 2 = 2×1 + 2×2, and
		// original_shares / 10 = 4 is the 4:1 split with no catch-up, or the
		// last 2:1 split with the catch-up. Nothing keeps the catch-up, so the
		// source transaction cannot decide.
		//
		// lotW is a TIDE buy dated before the first 2:1 split, entered after
		// it without --catch-up-splits: 10 @ 60, 1 sold, 3:1 (27 @ 20), 1
		// sold, a sale of 26 (closed), the last 2:1, that sale deleted (26 @
		// 20). original_shares / 10 = 3 is the 3:1 split, with no catch-up;
		// the last 2:1 split gives 2 or, with the catch-up, 4.
		`INSERT INTO investment_lots (id, account_id, security_id, shares, original_shares, cost_per_share, purchase_date, source_transaction_id, closed)
		 VALUES ('` + lotA + `', '` + acct + `', '` + acme + `', 24, 60, 16.6667, '2024-01-10', '` + buy + `', FALSE),
		        ('` + lotB + `', '` + acct + `', '` + acme + `', 0, 5, 80, '2024-01-15', '` + buy + `', TRUE),
		        ('` + lotC + `', '` + acct + `', '` + acme + `', 6, 9, 13.3333, '2024-03-05', '` + buy + `', FALSE),
		        ('` + lotG + `', '` + acct + `', '` + acme + `', 0, 12, 45, '2024-01-20', '` + buy + `', TRUE),
		        ('` + lotD + `', '` + acct + `', '` + umbr + `', 6, 10, 48, '2024-01-10', '` + buy + `', FALSE),
		        ('` + lotF + `', '` + acct + `', '` + umbr + `', 0, 2, 50, '2024-01-12', '` + buy + `', TRUE),
		        ('` + lotP + `', '` + acct + `', '` + plan + `', 3, 8, 12.3456, '2024-01-10', '` + buy + `', FALSE),
		        ('` + lotR + `', '` + acct + `', '` + acme + `', 6, 10, 70, '2024-01-25', '` + buy + `', FALSE),
		        ('` + lotS + `', '` + acct + `', '` + acme + `', 18, 30, 20, '2024-01-26', '` + buy + `', FALSE),
		        ('` + lotH + `', '` + acct + `', '` + acme + `', 33, 60, 16.6667, '2024-01-27', '` + buy + `', FALSE)`,
		`INSERT INTO investment_lots (id, account_id, security_id, shares, original_shares, cost_per_share, purchase_date, source_transaction_id, closed, created_at)
		 VALUES ('` + lotT + `', '` + acct + `', '` + tide + `', 56, 60, 10, '2024-01-10', '` + bT1 + `', FALSE, '2024-01-10 09:00:00'),
		        ('` + lotU + `', '` + acct + `', '` + tide + `', 36, 40, 15, '2024-01-11', '` + bT2 + `', FALSE, '2024-01-11 09:00:00'),
		        ('` + lotV + `', '` + acct + `', '` + grnt + `', 34, 40, 20, '2024-01-15', '` + bV + `', FALSE, '2024-02-15 09:00:00'),
		        ('` + lotW + `', '` + acct + `', '` + tide + `', 26, 30, 20, '2024-01-16', '` + bW + `', FALSE, '2024-02-16 09:00:00')`,
		`INSERT INTO investment_transaction_lots (id, transaction_id, lot_id, shares, created_at)
		 VALUES ('` + jA1 + `', '` + sell + `', '` + lotA + `', 4, '2024-02-01 10:00:00'),
		        ('` + jA2 + `', '` + sell + `', '` + lotA + `', 2, '2024-04-01 10:00:00'),
		        ('` + jA3 + `', '` + sell + `', '` + lotA + `', 6, '2024-05-20 10:00:00'),
		        ('` + jB1 + `', '` + sell + `', '` + lotB + `', 5, '2024-02-02 10:00:00'),
		        ('` + jC1 + `', '` + sell + `', '` + lotC + `', 1, '2024-03-06 10:00:00'),
		        ('` + jG1 + `', '` + sell + `', '` + lotG + `', 2, '2024-02-03 10:00:00'),
		        ('` + jG2 + `', '` + sell + `', '` + lotG + `', 8, '2024-04-02 10:00:00'),
		        ('` + jD1 + `', '` + sell + `', '` + lotD + `', 3, '2024-05-01 10:00:00'),
		        ('` + jD2 + `', '` + sell + `', '` + lotD + `', 1, '2024-07-01 10:00:00'),
		        ('` + jF1 + `', '` + sell + `', '` + lotF + `', 2, '2024-05-02 10:00:00'),
		        ('` + jP1 + `', '` + sell + `', '` + lotP + `', 5, '2024-02-01 10:00:00'),
		        ('` + jR1 + `', '` + sell + `', '` + lotR + `', 4, '2024-02-05 10:00:00'),
		        ('` + jS1 + `', '` + sell + `', '` + lotS + `', 4, '2024-02-07 10:00:00'),
		        ('` + jH1 + `', '` + sell + `', '` + lotH + `', 2, '2024-02-09 10:00:00'),
		        ('` + jT1 + `', '` + sell + `', '` + lotT + `', 1, '2024-02-01 10:00:00'),
		        ('` + jT2 + `', '` + sell + `', '` + lotT + `', 1, '2024-04-01 10:00:00'),
		        ('` + jU1 + `', '` + sell + `', '` + lotU + `', 1, '2024-02-02 10:00:00'),
		        ('` + jU2 + `', '` + sell + `', '` + lotU + `', 1, '2024-04-02 10:00:00'),
		        ('` + jV1 + `', '` + sell + `', '` + lotV + `', 1, '2024-02-20 10:00:00'),
		        ('` + jV2 + `', '` + sell + `', '` + lotV + `', 2, '2024-04-03 10:00:00'),
		        ('` + jW1 + `', '` + sell + `', '` + lotW + `', 1, '2024-02-21 10:00:00'),
		        ('` + jW2 + `', '` + sell + `', '` + lotW + `', 1, '2024-04-04 10:00:00'),
		        ('` + jX1 + `', '` + sell + `', '` + gone + `', 1, '2024-02-01 10:00:00')`,
	}
	for _, q := range seed {
		if _, err := database.Conn().ExecContext(t.Context(), q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}

	applyVersion(t, database, 41)

	want := []struct {
		id, name, lotShares string
		cost                sql.NullString
	}{
		// 16.6667 × 6 = 100.0002: the engine rounded 50 / 3 to 4 places.
		{jA1, "lotA before both splits", "24.00000000", valid("100.0002")},
		{jA2, "lotA between the splits", "6.00000000", valid("50.0001")},
		{jA3, "lotA after both splits", "6.00000000", valid("16.6667")},
		{jB1, "lotB closed before the split", "5.00000000", valid("80.0000")},
		// The 3:1 split changed lotC; the 2:1 split, dated before it was
		// bought, did not.
		{jC1, "lotC bought after the 2:1 split's date", "3.00000000", valid("39.9999")},
		{jG1, "lotG open at the split", "4.00000000", valid("90.0000")},
		{jG2, "lotG sold after the split", "8.00000000", valid("45.0000")},
		{jD1, "lotD before the spin-off", "3.00000000", valid("60.0000")},
		{jD2, "lotD after the spin-off", "1.00000000", valid("48.0000")},
		{jF1, "lotF closed before the spin-off", "2.00000000", valid("50.0000")},
		{jP1, "lotP with no action", "5.00000000", valid("12.3456")},
		// The first estimate (open at both splits) would give 24 @ 420.
		{jR1, "lotR opened again after both splits", "4.00000000", valid("70.0000")},
		{jS1, "lotS opened again between the splits", "12.00000000", valid("60.0000")},
		// No set gives 60 - 33 = 27, so the first estimate stays.
		{jH1, "lotH with no agreeing set", "12.00000000", valid("100.0002")},
		{jT1, "lotT before the 3:1 split", "3.00000000", valid("30.0000")},
		{jT2, "lotT after the 3:1 split", "1.00000000", valid("10.0000")},
		{jU1, "lotU before the 3:1 split", "2.00000000", valid("30.0000")},
		{jU2, "lotU after the 3:1 split", "2.00000000", valid("30.0000")},
		// Both sets pass the source test, so the tie goes to the later split.
		{jV1, "lotV before the 4:1 split", "2.00000000", valid("40.0000")},
		{jV2, "lotV after the 4:1 split", "4.00000000", valid("40.0000")},
		{jW1, "lotW before the 3:1 split", "3.00000000", valid("60.0000")},
		{jW2, "lotW after the 3:1 split", "1.00000000", valid("20.0000")},
		{jX1, "junction with no lot", "1.00000000", sql.NullString{}},
	}
	for _, w := range want {
		var lotShares string
		var cost sql.NullString
		err := database.Conn().QueryRowContext(t.Context(),
			`SELECT CAST(lot_shares AS VARCHAR), CAST(cost_per_share AS VARCHAR)
			 FROM investment_transaction_lots WHERE id = CAST(? AS UUID)`, w.id).Scan(&lotShares, &cost)
		if err != nil {
			t.Fatalf("%s: %v", w.name, err)
		}
		if lotShares != w.lotShares {
			t.Errorf("%s: lot_shares = %s, want %s", w.name, lotShares, w.lotShares)
		}
		if cost != w.cost {
			t.Errorf("%s: cost_per_share = %v, want %v", w.name, cost, w.cost)
		}
	}

	// Each lot that the engine scaled now has shares = original_shares -
	// SUM(lot_shares) again. lotG's split was the first one, so 12 - (4 + 8).
	// lotH cannot.
	for _, lot := range []string{lotA, lotB, lotC, lotG, lotD, lotF, lotP, lotR, lotS, lotT, lotU, lotV, lotW} {
		var bad bool
		if err := database.Conn().QueryRowContext(t.Context(), `
			SELECT l.shares <> l.original_shares - SUM(j.lot_shares)
			FROM investment_lots l JOIN investment_transaction_lots j ON j.lot_id = l.id
			WHERE l.id = CAST(? AS UUID)
			GROUP BY l.shares, l.original_shares`, lot).Scan(&bad); err != nil {
			t.Fatalf("lot %s: %v", lot, err)
		}
		if bad {
			t.Errorf("lot %s: shares != original_shares - SUM(lot_shares)", lot)
		}
	}

	// The temporary tables are gone.
	var n int
	if err := database.Conn().QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM duckdb_tables() WHERE table_name LIKE 'crit08_%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("%d crit08_ tables left behind", n)
	}
}

func valid(s string) sql.NullString { return sql.NullString{String: s, Valid: true} }
