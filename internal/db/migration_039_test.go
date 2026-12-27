package db

import (
	"strings"
	"testing"
)

// TestMigration039 pins what the payee_aliases rebuild must get right: the
// schema is unchanged apart from the dropped payee_aliases -> payees FK; every
// alias row is preserved; one transaction can now delete a payee's aliases and
// then the payee; and the inbound FKs from transactions and
// scheduled_transactions to payees stay enforced.
func TestMigration039(t *testing.T) {
	t.Parallel()
	database := openAtVersion(t, 38)

	const (
		acct      = "11111111-1111-1111-1111-111111111111"
		usedPayee = "33333333-3333-3333-3333-333333333331"
		freePayee = "33333333-3333-3333-3333-333333333332"
		alias1    = "33333333-3333-3333-3333-333333333341"
		alias2    = "33333333-3333-3333-3333-333333333342"
		alias3    = "33333333-3333-3333-3333-333333333343"
		txnID     = "44444444-4444-4444-4444-444444444441"
		schedID   = "55555555-5555-5555-5555-555555555551"
	)

	seed := []string{
		`INSERT INTO accounts (id, name, type, opening_balance, opening_date)
		 VALUES ('` + acct + `', 'Checking', 'checking', 1000.00, '2025-01-01')`,
		`INSERT INTO payees (id, name) VALUES ('` + usedPayee + `', 'Corner Bakery'),
		                                    ('` + freePayee + `', 'Hill Garage')`,
		`INSERT INTO payee_aliases (id, payee_id, pattern, match_type)
		 VALUES ('` + alias1 + `', '` + usedPayee + `', 'BAKERY', 'contains'),
		        ('` + alias2 + `', '` + freePayee + `', 'GARAGE', 'starts_with'),
		        ('` + alias3 + `', '` + freePayee + `', 'Hill Garage Inc', 'exact')`,
		`INSERT INTO transactions (id, account_id, date, amount, payee_id, status)
		 VALUES ('` + txnID + `', '` + acct + `', '2025-02-01', -12.50, '` + usedPayee + `', 'cleared')`,
		`INSERT INTO scheduled_transactions (id, account_id, payee_id, amount, frequency, start_date, next_date)
		 VALUES ('` + schedID + `', '` + acct + `', '` + usedPayee + `', -12.50, 'monthly', '2025-01-01', '2025-03-01')`,
	}
	for _, q := range seed {
		if _, err := database.Conn().ExecContext(t.Context(), q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}

	before := catalogSQL(t, database)
	aliasesBefore := aliasSnapshot(t, database)

	applyVersion(t, database, 39)

	t.Run("catalog differs only in the dropped payee_aliases FK", func(t *testing.T) {
		after := catalogSQL(t, database)
		const fk = "FOREIGN KEY (payee_id) REFERENCES payees(id)"
		var b []string
		dropped := false
		for _, s := range before {
			if strings.HasPrefix(s, "CREATE TABLE payee_aliases") && strings.Contains(s, fk) {
				dropped = true
				s = strings.ReplaceAll(s, fk, "")
				s = strings.ReplaceAll(s, ", ,", ",")
				s = strings.ReplaceAll(s, ", )", ")")
				s = strings.ReplaceAll(s, ",)", ")")
			}
			b = append(b, s)
		}
		if !dropped {
			t.Fatalf("version-38 payee_aliases has no %q clause; the test no longer pins the change", fk)
		}
		if len(after) != len(b) {
			t.Fatalf("catalog object count changed: %d -> %d\nbefore:\n%s\nafter:\n%s",
				len(b), len(after), strings.Join(b, "\n"), strings.Join(after, "\n"))
		}
		for i := range b {
			if after[i] != b[i] {
				t.Errorf("catalog drift:\n  before: %s\n  after:  %s", b[i], after[i])
			}
		}
	})

	t.Run("every alias row is preserved", func(t *testing.T) {
		after := aliasSnapshot(t, database)
		if strings.Join(after, "\n") != strings.Join(aliasesBefore, "\n") {
			t.Errorf("alias rows changed:\nbefore:\n%s\nafter:\n%s",
				strings.Join(aliasesBefore, "\n"), strings.Join(after, "\n"))
		}
	})

	t.Run("one transaction deletes a payee's aliases and then the payee", func(t *testing.T) {
		err := database.WithTx(t.Context(), func(tx Queryer) error {
			if _, err := tx.ExecContext(t.Context(), `DELETE FROM payee_aliases WHERE payee_id = CAST(? AS UUID)`, freePayee); err != nil {
				return err
			}
			_, err := tx.ExecContext(t.Context(), `DELETE FROM payees WHERE id = CAST(? AS UUID)`, freePayee)
			return err
		})
		if err != nil {
			t.Fatalf("same-transaction alias and payee delete failed: %v", err)
		}
	})

	t.Run("inbound FKs from transactions and scheduled_transactions stay enforced", func(t *testing.T) {
		if _, err := database.Conn().ExecContext(t.Context(), `DELETE FROM payee_aliases WHERE payee_id = CAST(? AS UUID)`, usedPayee); err != nil {
			t.Fatalf("delete aliases: %v", err)
		}
		if _, err := database.Conn().ExecContext(t.Context(), `DELETE FROM payees WHERE id = CAST(? AS UUID)`, usedPayee); err == nil {
			t.Error("expected FK error deleting payee referenced by transactions and schedules")
		}
		if _, err := database.Conn().ExecContext(t.Context(), `DELETE FROM transactions WHERE id = CAST(? AS UUID)`, txnID); err != nil {
			t.Fatalf("delete transaction: %v", err)
		}
		if _, err := database.Conn().ExecContext(t.Context(), `DELETE FROM payees WHERE id = CAST(? AS UUID)`, usedPayee); err == nil {
			t.Error("expected FK error deleting payee referenced by a scheduled transaction")
		}
	})

	t.Run("uuidv7 default remains on payee_aliases and fills new rows", func(t *testing.T) {
		var def string
		if err := database.Conn().QueryRowContext(t.Context(),
			`SELECT column_default FROM duckdb_columns() WHERE table_name = 'payee_aliases' AND column_name = 'id'`,
		).Scan(&def); err != nil {
			t.Fatalf("read default: %v", err)
		}
		if def != "uuidv7()" {
			t.Errorf("payee_aliases.id default = %q, want uuidv7()", def)
		}
		if _, err := database.Conn().ExecContext(t.Context(),
			`INSERT INTO payee_aliases (payee_id, pattern, match_type) VALUES (CAST(? AS UUID), 'CORNER', 'contains')`,
			usedPayee,
		); err != nil {
			t.Fatalf("insert alias after migration: %v", err)
		}
	})
}

// aliasSnapshot returns every payee_aliases row as text, ordered by id.
func aliasSnapshot(t *testing.T, database *DB) []string {
	t.Helper()
	rows, err := database.Conn().QueryContext(t.Context(), `
		SELECT CAST(id AS VARCHAR), CAST(payee_id AS VARCHAR), pattern, match_type, CAST(created_at AS VARCHAR)
		FROM payee_aliases ORDER BY id
	`)
	if err != nil {
		t.Fatalf("snapshot aliases: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, payee, pattern, match, created string
		if err := rows.Scan(&id, &payee, &pattern, &match, &created); err != nil {
			t.Fatalf("scan alias: %v", err)
		}
		out = append(out, strings.Join([]string{id, payee, pattern, match, created}, "|"))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate aliases: %v", err)
	}
	return out
}
