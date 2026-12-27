package db

import (
	"database/sql"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// lookup049 is a lookup that reads through one of the indexes that migration
// 049 makes again, for the row that seed049 writes with a known id.
type lookup049 struct{ index, table, column, id string }

var lookups049 = []lookup049{
	{"idx_splits_transaction", "transaction_splits", "transaction_id", "a1c2d3e4-1111-7abc-8def-0123456789a1"},
	{"idx_splits_transfer", "transaction_splits", "transfer_id", "b2d3e4f5-2222-7abc-8def-0123456789a2"},
	{"idx_scheduled_split_items_parent", "scheduled_split_items", "scheduled_transaction_id", "c3e4f5a6-3333-7abc-8def-0123456789a3"},
}

// dropped049 are the indexes that migration 049 drops.
var dropped049 = []string{"idx_corporate_actions_date", "idx_corporate_actions_security", "idx_corporate_actions_target"}

// seed049 writes splits, split items of schedules and corporate actions. Each
// table gets 1,000 rows, because DuckDB scans a very small table and does not
// read its index, and the rows that lookups049 looks for.
func seed049(t *testing.T, database *DB) {
	t.Helper()
	for _, stmt := range []string{
		`INSERT INTO categories (id, name, type) VALUES ('11111111-1111-1111-1111-111111111111', 'Fictional', 'expense')`,
		`INSERT INTO transaction_splits (transaction_id, transfer_account_id, transfer_id, amount, memo)
			SELECT uuidv7(), uuidv7(), uuidv7(), i, 'split ' || i FROM range(1000) r(i)`,
		`INSERT INTO transaction_splits (transaction_id, category_id, amount)
			SELECT uuidv7(), '11111111-1111-1111-1111-111111111111', i FROM range(20) r(i)`,
		`INSERT INTO transaction_splits (transaction_id, transfer_account_id, transfer_id, amount)
			VALUES ('` + lookups049[0].id + `', uuidv7(), '` + lookups049[1].id + `', 12.34)`,
		`INSERT INTO scheduled_split_items (scheduled_transaction_id, category_id, amount)
			SELECT uuidv7(), '11111111-1111-1111-1111-111111111111', i FROM range(1000) r(i)`,
		`INSERT INTO scheduled_split_items (scheduled_transaction_id, category_id, amount)
			VALUES ('` + lookups049[2].id + `', '11111111-1111-1111-1111-111111111111', 56.78)`,
		`INSERT INTO corporate_actions (action_type, security_id, target_security_id, action_date, parameters)
			SELECT 'merger', uuidv7(), uuidv7(), DATE '2024-01-01' + CAST(i AS INTEGER), '{}' FROM range(50) r(i)`,
		`CHECKPOINT`, // puts the rows and the index keys in the file, not in the WAL
	} {
		if _, err := database.Conn().ExecContext(t.Context(), stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
}

// rows049 returns every row of the tables of migration 049, as text.
func rows049(t *testing.T, conn *sql.DB) []string {
	t.Helper()
	var out []string
	for _, table := range []string{"transaction_splits", "scheduled_split_items", "corporate_actions"} {
		rows, err := conn.QueryContext(t.Context(), `SELECT CAST(x AS VARCHAR) FROM `+table+` x ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, table+" "+s)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
	}
	return out
}

// find returns how many rows the lookup finds, and fails unless it read them
// through the index.
func (l lookup049) find(t *testing.T, conn *sql.DB) int {
	t.Helper()
	query := `SELECT COUNT(amount) FROM ` + l.table + ` WHERE ` + l.column + ` = CAST(? AS UUID)`
	var key, plan string
	if err := conn.QueryRowContext(t.Context(), `EXPLAIN ANALYZE `+query, l.id).Scan(&key, &plan); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "Index Scan") {
		t.Fatalf("the lookup on %s does not read through an index, so it checks nothing:\n%s", l.column, plan)
	}
	var n int
	if err := conn.QueryRowContext(t.Context(), query, l.id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// upgradeFile049 closes the file of version 48 and opens it as the app does,
// which runs the migration.
func upgradeFile049(t *testing.T, database *DB) *DB {
	t.Helper()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(t.Context(), database.path)
	if err != nil {
		t.Fatalf("Open() of a file of version 48: %v", err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	if v, err := upgraded.SchemaVersion(t.Context()); err != nil || v < 49 {
		t.Fatalf("SchemaVersion() = %d, %v; want 49 or later", v, err)
	}
	return upgraded
}

// TestMigration049 checks that the migration keeps every row, leaves the three
// split indexes with the definitions that they had, drops the three indexes of
// corporate_actions and changes nothing else in the catalog, also when a file
// has lost one of the indexes.
func TestMigration049(t *testing.T) {
	t.Parallel()
	isDropped := func(sql string) bool {
		return slices.ContainsFunc(dropped049, func(name string) bool { return strings.Contains(sql, name) })
	}
	missing := []string{""}
	for _, l := range lookups049 {
		missing = append(missing, l.index)
	}
	missing = append(missing, dropped049...)
	for _, lost := range missing {
		t.Run("upgrade from 48, lost index "+lost, func(t *testing.T) {
			t.Parallel()
			database := openAtVersion(t, 48)
			seed049(t, database)
			want := slices.DeleteFunc(catalogSQL(t, database), isDropped)
			rows := rows049(t, database.Conn())
			if len(rows) != 1021+1001+50 {
				t.Fatalf("precondition: %d rows", len(rows))
			}
			if lost != "" {
				if _, err := database.Conn().ExecContext(t.Context(), `DROP INDEX `+lost); err != nil {
					t.Fatal(err)
				}
			}

			upgraded := upgradeFile049(t, database)

			if got := rows049(t, upgraded.Conn()); !slices.Equal(got, rows) {
				t.Errorf("the rows changed: %d before, %d after", len(rows), len(got))
			}
			if got := catalogSQL(t, upgraded); !slices.Equal(got, want) {
				t.Errorf("catalog:\n  got:  %v\n  want: %v", got, want)
			}
			for _, l := range lookups049 {
				if n := l.find(t, upgraded.Conn()); n != 1 {
					t.Errorf("the lookup through %s finds %d rows, want 1", l.index, n)
				}
			}
		})
	}

	t.Run("new file", func(t *testing.T) {
		t.Parallel()
		database := newMigratedDB(t)
		for _, l := range lookups049 {
			if n := indexCount(t, database, l.index); n != 1 {
				t.Errorf("a new file has %d indexes %s, want 1", n, l.index)
			}
		}
		for _, name := range dropped049 {
			if n := indexCount(t, database, name); n != 0 {
				t.Errorf("a new file has the index %s", name)
			}
		}
	})
}

// TestMigration049_RepairsDamagedIndex gives the migration a file in which one
// of the split indexes has no key for a row, as DuckDB before 2.0.1 could leave
// it. The lookup through that index misses the row and gives no error; after
// the migration it finds the row.
func TestMigration049_RepairsDamagedIndex(t *testing.T) {
	t.Parallel()
	for _, l := range lookups049 {
		t.Run(l.index, func(t *testing.T) {
			t.Parallel()
			database := openAtVersion(t, 48)
			seed049(t, database)
			rows := rows049(t, database.Conn())
			if n := l.find(t, database.Conn()); n != 1 {
				t.Fatalf("precondition: the healthy index finds %d rows, want 1", n)
			}
			if err := database.Close(); err != nil {
				t.Fatal(err)
			}
			// An index stores a UUID as its bytes, with a flipped sign bit; a
			// few bytes from the middle are enough to find it.
			id, err := hex.DecodeString(strings.ReplaceAll(l.id, "-", ""))
			if err != nil {
				t.Fatal(err)
			}
			breakStoredKeyBytes(t, database.path, id[2:12], fmt.Sprintf("%s of %s", l.id, l.index))

			damaged, err := sql.Open("duckdb", database.path)
			if err != nil {
				t.Fatal(err)
			}
			if n := l.find(t, damaged); n != 0 {
				t.Fatalf("precondition: the damaged index finds %d rows, want 0", n)
			}
			if err := damaged.Close(); err != nil {
				t.Fatal(err)
			}

			upgraded := upgradeFile049(t, database)
			if n := l.find(t, upgraded.Conn()); n != 1 {
				t.Errorf("after the migration the lookup finds %d rows, want 1", n)
			}
			if got := rows049(t, upgraded.Conn()); !slices.Equal(got, rows) {
				t.Errorf("the rows changed: %d before, %d after", len(rows), len(got))
			}
		})
	}
}
