package security

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/types"
)

// securityRef is one column that refers to a security. add inserts one row
// that refers to sec in that column; acct is an investment account for the
// rows that need one. label is the Dependents value that Delete gives when
// such rows block it.
type securityRef struct {
	column string // table.column
	label  string
	add    func(q db.Queryer, sec, acct types.ID) error
}

var securityRefs = []securityRef{
	{"investment_transactions.security_id", "investment transactions", func(q db.Queryer, sec, acct types.ID) error {
		_, err := q.ExecContext(context.Background(), `
			INSERT INTO investment_transactions (account_id, date, transaction_type, security_id, shares, price_per_share, total_amount)
			VALUES (CAST(? AS UUID), DATE '2024-01-15', 'buy', CAST(? AS UUID), 1, 10, -10)
		`, acct.String(), sec.String())
		return err
	}},
	{"investment_lots.security_id", "lots", func(q db.Queryer, sec, acct types.ID) error {
		_, err := q.ExecContext(context.Background(), `
			INSERT INTO investment_lots (account_id, security_id, shares, original_shares, cost_per_share, purchase_date, source_transaction_id)
			VALUES (CAST(? AS UUID), CAST(? AS UUID), 1, 1, 10, DATE '2024-01-15', uuidv7())
		`, acct.String(), sec.String())
		return err
	}},
	{"investment_positions.security_id", "positions", func(q db.Queryer, sec, acct types.ID) error {
		_, err := q.ExecContext(context.Background(), `
			INSERT INTO investment_positions (account_id, security_id, shares, average_cost_per_share)
			VALUES (CAST(? AS UUID), CAST(? AS UUID), 1, 10)
		`, acct.String(), sec.String())
		return err
	}},
	{"corporate_actions.security_id", "corporate actions", func(q db.Queryer, sec, _ types.ID) error {
		_, err := q.ExecContext(context.Background(), `
			INSERT INTO corporate_actions (action_type, security_id, action_date, parameters)
			VALUES ('split', CAST(? AS UUID), DATE '2024-01-15', '{}')
		`, sec.String())
		return err
	}},
	{"corporate_actions.target_security_id", "corporate actions", func(q db.Queryer, sec, _ types.ID) error {
		// A merger into sec. Its source security is not under test.
		_, err := q.ExecContext(context.Background(), `
			INSERT INTO corporate_actions (action_type, security_id, target_security_id, action_date, parameters)
			VALUES ('merger', uuidv7(), CAST(? AS UUID), DATE '2024-01-15', '{}')
		`, sec.String())
		return err
	}},
	{"security_prices.security_id", "prices", func(q db.Queryer, sec, _ types.ID) error {
		_, err := q.ExecContext(context.Background(), `
			INSERT INTO security_prices (security_id, date, price, source)
			VALUES (CAST(? AS UUID), DATE '2024-01-15', 10, 'manual')
		`, sec.String())
		return err
	}},
}

// refCounts returns, for each column in securityRefs, the rows that refer to sec.
func refCounts(t *testing.T, q db.Queryer, sec types.ID) map[string]int {
	t.Helper()
	counts := make(map[string]int, len(securityRefs))
	for _, ref := range securityRefs {
		table, column, _ := strings.Cut(ref.column, ".")
		var n int
		query := fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE %s = CAST(? AS UUID)`, table, column)
		if err := q.QueryRowContext(t.Context(), query, sec.String()).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", ref.column, err)
		}
		counts[ref.column] = n
	}
	return counts
}

// TestSecurityRefs_CoverSchema keeps securityRefs, and so the test below, in
// step with the schema: no foreign key protects securities(id) (migration
// 010), so a new column that refers to a security is safe only if Delete
// checks it. Add the column to securityRefs and to securityDependents.
func TestSecurityRefs_CoverSchema(t *testing.T) {
	database := createTestDB(t)

	rows, err := database.Conn().QueryContext(t.Context(), `
		SELECT c.table_name || '.' || c.column_name
		FROM information_schema.columns c
		JOIN information_schema.tables t
		  ON t.table_schema = c.table_schema AND t.table_name = c.table_name
		WHERE t.table_type = 'BASE TABLE' AND c.column_name LIKE '%security_id'
	`)
	if err != nil {
		t.Fatalf("list columns: %v", err)
	}
	defer func() { _ = rows.Close() }()

	var inSchema []string
	for rows.Next() {
		var column string
		if err := rows.Scan(&column); err != nil {
			t.Fatalf("scan column: %v", err)
		}
		inSchema = append(inSchema, column)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list columns: %v", err)
	}

	var inTest []string
	for _, ref := range securityRefs {
		inTest = append(inTest, ref.column)
	}
	slices.Sort(inSchema)
	slices.Sort(inTest)
	if !slices.Equal(inSchema, inTest) {
		t.Errorf("columns that refer to a security:\n schema: %v\n   test: %v", inSchema, inTest)
	}
}

// TestService_Delete_References_Property checks CRIT-13 for every set of
// references that a security can have (all 2^6 subsets of securityRefs):
// Delete removes the security only when nothing refers to it. Otherwise it
// returns a HasDependentsError whose count matches its label, and the security
// and every row that refers to it stay. Rows that refer to another security
// neither block a delete nor change.
func TestService_Delete_References_Property(t *testing.T) {
	database := createTestDB(t)
	repo := NewRepository(database)
	svc := NewService(repo, database)
	conn := database.Conn()

	acct := types.NewID()
	if _, err := conn.ExecContext(t.Context(), `
		INSERT INTO accounts (id, name, type, opening_date)
		VALUES (CAST(? AS UUID), 'Brokerage', 'investment', DATE '2024-01-01')
	`, acct.String()); err != nil {
		t.Fatalf("insert account: %v", err)
	}

	other := NewSecurity("OTHR", "Other Fund", TypeMutualFund)
	if err := svc.Create(t.Context(), other); err != nil {
		t.Fatalf("create other security: %v", err)
	}
	for _, ref := range securityRefs {
		if err := ref.add(conn, other.ID, acct); err != nil {
			t.Fatalf("add %s for other security: %v", ref.column, err)
		}
	}
	otherBefore := refCounts(t, conn, other.ID)

	for mask := range 1 << len(securityRefs) {
		t.Run(fmt.Sprintf("refs=%06b", mask), func(t *testing.T) {
			sec := NewSecurity(fmt.Sprintf("T%02d", mask), "Test Fund", TypeStock)
			if err := svc.Create(t.Context(), sec); err != nil {
				t.Fatalf("create security: %v", err)
			}
			want := map[string]int{} // label -> rows that refer to sec
			for i, ref := range securityRefs {
				if mask&(1<<i) == 0 {
					continue
				}
				if err := ref.add(conn, sec.ID, acct); err != nil {
					t.Fatalf("add %s: %v", ref.column, err)
				}
				want[ref.label]++
			}
			before := refCounts(t, conn, sec.ID)

			err := svc.Delete(t.Context(), sec.ID)

			if mask == 0 {
				if err != nil {
					t.Fatalf("Delete() error = %v, want nil", err)
				}
				if _, err := repo.GetByID(t.Context(), sec.ID); !isNotFound(err) {
					t.Errorf("GetByID() after Delete() error = %v, want NotFoundError", err)
				}
				return
			}

			depErr, ok := errors.AsType[*HasDependentsError](err)
			if !ok {
				t.Fatalf("Delete() error = %v, want HasDependentsError", err)
			}
			if n := want[depErr.Dependents]; n == 0 || depErr.Count != n {
				t.Errorf("Delete() refused for %d %s, want one of %v", depErr.Count, depErr.Dependents, want)
			}
			if _, err := repo.GetByID(t.Context(), sec.ID); err != nil {
				t.Errorf("GetByID() after refused Delete() error = %v, want the security", err)
			}
			if after := refCounts(t, conn, sec.ID); !maps.Equal(before, after) {
				t.Errorf("rows that refer to the security changed: before %v, after %v", before, after)
			}
		})
	}

	if _, err := repo.GetByID(t.Context(), other.ID); err != nil {
		t.Errorf("other security: GetByID() error = %v", err)
	}
	if after := refCounts(t, conn, other.ID); !maps.Equal(otherBefore, after) {
		t.Errorf("rows that refer to the other security changed: before %v, after %v", otherBefore, after)
	}
}

func isNotFound(err error) bool {
	_, ok := errors.AsType[*dberrors.NotFoundError](err)
	return ok
}
