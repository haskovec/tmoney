package db_test

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/types"
)

// lookupIDs returns the sorted ids of the rows of transactions that where gives.
func lookupIDs(t *testing.T, q db.Queryer, where string, args ...any) []string {
	t.Helper()
	rows, err := q.QueryContext(t.Context(), `SELECT CAST(id AS VARCHAR) FROM transactions WHERE `+where, args...)
	if err != nil {
		t.Fatalf("%s: %v", where, err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(ids)
	return ids
}

// TestUUIDLookup_SeesOwnWrites_Property pins what the repositories need from
// `id = CAST(? AS UUID)`, which DuckDB answers through an index: inside a
// transaction the lookup sees each row that the same transaction inserted,
// updated or deleted, also when it wrote one row more than once, and after a
// rollback it sees the rows from before. A model gives the rows; the same
// lookup without an index must agree too.
func TestUUIDLookup_SeesOwnWrites_Property(t *testing.T) {
	t.Parallel()
	for seed := range uint64(6) {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewPCG(seed, 0xa2c401))
			database := dbtest.New(t)
			acct := types.NewID().String()
			if _, err := database.Conn().ExecContext(t.Context(), `
				INSERT INTO accounts (id, name, type, currency, opening_balance, opening_date)
				VALUES (CAST(? AS UUID), 'Checking', 'checking', 'USD', 0, DATE '2000-01-01')`, acct); err != nil {
				t.Fatal(err)
			}
			transfers := []string{types.NewID().String(), types.NewID().String(), types.NewID().String()}
			model := map[string]string{} // id -> transfer_id
			var known []string           // every id there ever was

			check := func(q db.Queryer, model map[string]string) {
				t.Helper()
				for _, id := range known {
					want := []string{}
					if _, ok := model[id]; ok {
						want = append(want, id)
					}
					for _, where := range []string{`id = CAST(? AS UUID)`, `CAST(id AS VARCHAR) = ?`} {
						if got := lookupIDs(t, q, where, id); !slices.Equal(got, want) {
							t.Fatalf("%s for %s = %v, want %v", where, id, got, want)
						}
					}
				}
				for _, tr := range transfers {
					want := []string{}
					for id, of := range model {
						if of == tr {
							want = append(want, id)
						}
					}
					slices.Sort(want)
					if got := lookupIDs(t, q, `transfer_id = CAST(? AS UUID)`, tr); !slices.Equal(got, want) {
						t.Fatalf("lookup of transfer %s = %v, want %v", tr, got, want)
					}
				}
			}

			for range 6 {
				next := maps.Clone(model)
				keep := rng.IntN(3) > 0
				err := database.WithTx(t.Context(), func(tx db.Queryer) error {
					for range 8 {
						tr := transfers[rng.IntN(len(transfers))]
						live := slices.Sorted(maps.Keys(next))
						op := rng.IntN(3)
						if len(live) == 0 {
							op = 0
						}
						switch op {
						case 0:
							id := types.NewID().String()
							if _, err := tx.ExecContext(t.Context(), `
								INSERT INTO transactions (id, account_id, date, amount, transfer_id)
								VALUES (CAST(? AS UUID), CAST(? AS UUID), DATE '2024-03-01', 1, CAST(? AS UUID))`, id, acct, tr); err != nil {
								return err
							}
							next[id] = tr
							known = append(known, id)
						case 1:
							id := live[rng.IntN(len(live))]
							if _, err := tx.ExecContext(t.Context(), `UPDATE transactions SET transfer_id = CAST(? AS UUID) WHERE id = CAST(? AS UUID)`, tr, id); err != nil {
								return err
							}
							next[id] = tr
						case 2:
							id := live[rng.IntN(len(live))]
							if _, err := tx.ExecContext(t.Context(), `DELETE FROM transactions WHERE id = CAST(? AS UUID)`, id); err != nil {
								return err
							}
							delete(next, id)
						}
						check(tx, next)
					}
					if !keep {
						return errRollback
					}
					return nil
				})
				if keep {
					if err != nil {
						t.Fatal(err)
					}
					model = next
				}
				check(database.Conn(), model)
			}
		})
	}
}

var errRollback = fmt.Errorf("roll back")

// TestUUIDLookup_Plan pins which lookups go through an index. A lookup by id
// does, and so does a lookup of the rows of an account with few rows. A lookup
// that matches more rows than indexScanMaxRows scans the table: the index
// fetches rows one by one and was four times slower. The predicate must compare the column itself: a cast of
// the column hides it from the index.
func TestUUIDLookup_Plan(t *testing.T) {
	t.Parallel()
	database := dbtest.New(t)
	conn := database.Conn()
	acct, few, many, id := types.NewID().String(), types.NewID().String(), types.NewID().String(), types.NewID().String()
	// 100 rows are fewer than indexScanMaxRows, 200 are more, and both are much
	// fewer than DuckDB's default limit of 2048.
	for _, stmt := range []string{
		`INSERT INTO accounts (id, name, type, currency, opening_balance, opening_date) VALUES
			('` + acct + `', 'Checking', 'checking', 'USD', 0, DATE '2000-01-01'),
			('` + few + `', 'Few rows', 'checking', 'USD', 0, DATE '2000-01-01'),
			('` + many + `', 'Many rows', 'checking', 'USD', 0, DATE '2000-01-01')`,
		`INSERT INTO transactions (id, account_id, date, amount)
			SELECT uuidv7(),
				CASE WHEN i % 30 = 0 THEN '` + few + `' WHEN i % 30 IN (1, 2) THEN '` + many + `' ELSE '` + acct + `' END::UUID,
				DATE '2024-03-01', i
			FROM range(3000) r(i)`,
		`INSERT INTO transactions (id, account_id, date, amount)
			VALUES ('` + id + `', '` + acct + `', DATE '2024-03-01', 1)`,
		`CHECKPOINT`,
	} {
		if _, err := conn.ExecContext(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		where, arg string
		index      bool
	}{
		{`id = CAST(? AS UUID)`, id, true},
		{`CAST(id AS VARCHAR) = ?`, id, false},
		{`account_id = CAST(? AS UUID)`, few, true},
		{`account_id = CAST(? AS UUID)`, many, false},
	} {
		var key, plan string
		if err := conn.QueryRowContext(t.Context(), `EXPLAIN ANALYZE SELECT amount FROM transactions WHERE `+c.where, c.arg).Scan(&key, &plan); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(plan, "Index Scan"); got != c.index {
			t.Errorf("%s for %s: index scan = %v, want %v\n%s", c.where, c.arg, got, c.index, plan)
		}
	}
}
