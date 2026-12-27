package db

import "testing"

// TestMigration043 pins HIGH-10: an in-progress session on an investment
// account goes, and every other session stays.
func TestMigration043(t *testing.T) {
	t.Parallel()
	database := openAtVersion(t, 42)

	accounts := []struct{ id, typ string }{
		{"00000000-0000-7000-8000-00000000000a", "investment"},
		{"00000000-0000-7000-8000-00000000000b", "hsa_investment"},
		{"00000000-0000-7000-8000-00000000000c", "checking"},
		{"00000000-0000-7000-8000-00000000000d", "hsa"},
	}
	for _, a := range accounts {
		if _, err := database.Conn().ExecContext(t.Context(),
			`INSERT INTO accounts (id, name, type, opening_date) VALUES (?, ?, ?, DATE '2024-01-01')`,
			a.id, "acct "+a.typ, a.typ,
		); err != nil {
			t.Fatalf("insert %s: %v", a.typ, err)
		}
		for _, status := range []string{"in_progress", "completed"} {
			if _, err := database.Conn().ExecContext(t.Context(),
				`INSERT INTO reconciliation_sessions (account_id, statement_date, statement_balance, status)
				 VALUES (?, DATE '2024-02-01', 0, ?)`, a.id, status,
			); err != nil {
				t.Fatalf("insert %s session: %v", a.typ, err)
			}
		}
	}

	applyVersion(t, database, 43)

	type counts struct{ inProgress, completed int }
	want := map[string]counts{
		"investment":     {0, 1},
		"hsa_investment": {0, 1},
		"checking":       {1, 1},
		"hsa":            {1, 1},
	}
	for _, a := range accounts {
		var got counts
		if err := database.Conn().QueryRowContext(t.Context(),
			`SELECT COUNT(*) FILTER (WHERE status = 'in_progress'), COUNT(*) FILTER (WHERE status = 'completed')
			 FROM reconciliation_sessions WHERE CAST(account_id AS VARCHAR) = ?`, a.id,
		).Scan(&got.inProgress, &got.completed); err != nil {
			t.Fatal(err)
		}
		if got != want[a.typ] {
			t.Errorf("%s sessions = %+v, want %+v", a.typ, got, want[a.typ])
		}
	}
}
