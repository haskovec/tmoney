package undo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/haskovec/tmoney/internal/db"
)

// recordedTable is a table that a RecordedCommand records.
type recordedTable struct {
	name string
	what string // one row, for the user
}

// recordedTables is each table that a RecordedCommand can change. No foreign
// key points at one of them, so their rows can go and come back in any order.
var recordedTables = []recordedTable{
	{"securities", "security"},
	{"security_prices", "price"},
	{"investment_transactions", "investment transaction"},
	{"investment_lots", "lot"},
	{"investment_transaction_lots", "share of a lot"},
	{"investment_positions", "position"},
	{"corporate_actions", "corporate action"},
	{"transactions", "transaction"},
}

// recording is what one transaction changed in recordedTables.
type recording struct {
	columns map[string][]column // of each table
	changes []rowChange
	// before and after are the ledger (see ledger.go) around the changes.
	before, after ledger
	// closed has the accounts of the rows that were closed at the action. A
	// corporate action changes the lots of a closed account too.
	closed map[string]bool
}

type column struct{ name, dataType string }

// row is the values of one row as DuckDB writes them as text, in the order of
// the columns of its table. The text of each type of the schema reads back as
// the same value.
type row []sql.NullString

// rowChange is one row before and after a change. before is nil for a new row,
// and after for a deleted one.
type rowChange struct {
	table         recordedTable
	id            string
	before, after row
}

// reversed is the recording of the opposite change.
func (r recording) reversed() recording {
	out := r
	out.before, out.after = r.after, r.before
	out.changes = slices.Clone(r.changes)
	for i, ch := range out.changes {
		out.changes[i].before, out.changes[i].after = ch.after, ch.before
	}
	return out
}

// recordChanges runs work, which writes in tx, and returns each row of
// recordedTables that it changed. committed reads what is committed: WithTx
// runs one transaction at a time, so that is the state before the work.
func recordChanges(ctx context.Context, committed, tx db.Queryer, work func() error) (recording, error) {
	rec := recording{}
	if err := work(); err != nil {
		return rec, err
	}
	var err error
	if rec.columns, err = readColumns(ctx, tx); err != nil {
		return rec, err
	}
	var tables []string
	for _, t := range recordedTables {
		tables = append(tables, t.name)
	}
	was, err := readHashes(ctx, committed, tables)
	if err != nil {
		return rec, err
	}
	is, err := readHashes(ctx, tx, tables)
	if err != nil {
		return rec, err
	}
	for _, t := range recordedTables {
		changes, err := rec.changesOf(ctx, committed, tx, t, differentBuckets(was, is, t.name))
		if err != nil {
			return rec, fmt.Errorf("failed to record the changes of %s for undo: %w", t.name, err)
		}
		rec.changes = append(rec.changes, changes...)
	}
	if err := rec.recordLedger(ctx, committed, tx); err != nil {
		return rec, fmt.Errorf("failed to record the ledger for undo: %w", err)
	}
	return rec, nil
}

// readColumns returns the columns of each of recordedTables.
func readColumns(ctx context.Context, tx db.Queryer) (map[string][]column, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT table_name, column_name, data_type FROM duckdb_columns()
		WHERE database_name = current_database() ORDER BY table_name, column_index`)
	if err != nil {
		return nil, fmt.Errorf("failed to read the columns for undo: %w", err)
	}
	defer rows.Close()
	all := map[string][]column{}
	for rows.Next() {
		var table string
		var c column
		if err := rows.Scan(&table, &c.name, &c.dataType); err != nil {
			return nil, err
		}
		all[table] = append(all[table], c)
	}
	for _, t := range recordedTables {
		if len(all[t.name]) == 0 && rows.Err() == nil {
			return nil, fmt.Errorf("the table %s has no columns", t.name)
		}
	}
	return all, rows.Err()
}

// bucketOf puts the rows of a table in 1024 groups by their ID, so that a
// change in a large table reads only some of its rows.
const bucketOf = `hash(id) % 1024`

type bucketKey struct {
	table  string
	bucket uint64
}

// bucketSum is the number of rows of a bucket and one hash of them all.
type bucketSum struct{ rows, hash uint64 }

// readHashes returns the sum of each bucket of the tables.
//
// The hash of a row is hashed again. DuckDB adds the hash of the last column to
// that of a row with a plain XOR, so when two rows of a bucket get the same new
// value there from the same old one, the two differences cancel out.
func readHashes(ctx context.Context, q db.Queryer, tables []string) (map[bucketKey]bucketSum, error) {
	var parts []string
	for _, table := range tables {
		parts = append(parts, `SELECT '`+table+`', `+bucketOf+` AS b, count(*), bit_xor(hash(hash(r))) FROM `+table+` r GROUP BY b`)
	}
	rows, err := q.QueryContext(ctx, strings.Join(parts, ` UNION ALL `))
	if err != nil {
		return nil, fmt.Errorf("failed to compare the tables for undo: %w", err)
	}
	defer rows.Close()
	out := map[bucketKey]bucketSum{}
	for rows.Next() {
		var key bucketKey
		var sum bucketSum
		if err := rows.Scan(&key.table, &key.bucket, &sum.rows, &sum.hash); err != nil {
			return nil, err
		}
		out[key] = sum
	}
	return out, rows.Err()
}

// differentBuckets returns the buckets of table that are not equal in a and b,
// as an IN list.
func differentBuckets(a, b map[bucketKey]bucketSum, table string) string {
	different := map[string]bool{}
	for _, side := range []struct{ from, to map[bucketKey]bucketSum }{{a, b}, {b, a}} {
		for key, sum := range side.from {
			if other, ok := side.to[key]; key.table == table && (!ok || other != sum) {
				different[strconv.FormatUint(key.bucket, 10)] = true
			}
		}
	}
	return strings.Join(slices.Sorted(maps.Keys(different)), ", ")
}

// changesOf compares the rows of some buckets of t before and after the work.
func (r recording) changesOf(ctx context.Context, committed, tx db.Queryer, t recordedTable, buckets string) ([]rowChange, error) {
	if buckets == "" {
		return nil, nil
	}
	from := t.name + ` WHERE ` + bucketOf + ` IN (` + buckets + `) ORDER BY id`
	was, err := r.query(ctx, committed, t, from)
	if err != nil {
		return nil, err
	}
	is, err := r.query(ctx, tx, t, from)
	if err != nil {
		return nil, err
	}
	var out []rowChange
	before := map[string]row{}
	for _, v := range was {
		before[r.value(t, v, "id")] = v
	}
	for _, v := range is {
		id := r.value(t, v, "id")
		if old := before[id]; !slices.Equal(old, v) {
			out = append(out, rowChange{table: t, id: id, before: old, after: v})
		}
		delete(before, id)
	}
	for _, id := range slices.Sorted(maps.Keys(before)) {
		out = append(out, rowChange{table: t, id: id, before: before[id]})
	}
	return out, nil
}

// query returns the rows of t that from gives: the text after FROM.
func (r recording) query(ctx context.Context, tx db.Queryer, t recordedTable, from string, args ...any) ([]row, error) {
	cols := r.columns[t.name]
	texts := make([]string, len(cols))
	for i, c := range cols {
		texts[i] = `CAST("` + c.name + `" AS VARCHAR)`
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+strings.Join(texts, ", ")+` FROM `+from, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []row
	for rows.Next() {
		v := make(row, len(cols))
		into := make([]any, len(cols))
		for i := range v {
			into[i] = &v[i]
		}
		if err := rows.Scan(into...); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// read returns the row on file, or nil when there is none.
func (r recording) read(ctx context.Context, tx db.Queryer, t recordedTable, id string) (row, error) {
	found, err := r.query(ctx, tx, t, t.name+` WHERE id = CAST(? AS UUID)`, id)
	if err != nil || len(found) == 0 {
		return nil, err
	}
	return found[0], nil
}

// same reports whether two rows of t have the same values. updated_at does not
// count: an undo of another command can give a row back with a new one.
func (r recording) same(t recordedTable, a, b row) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	for i, c := range r.columns[t.name] {
		if c.name != "updated_at" && a[i] != b[i] {
			return false
		}
	}
	return true
}

func (r recording) index(t recordedTable, name string) int {
	return slices.IndexFunc(r.columns[t.name], func(c column) bool { return c.name == name })
}

// value returns a column of a row of t, or "" when the row, the column or its
// value is not there.
func (r recording) value(t recordedTable, v row, name string) string {
	i := r.index(t, name)
	if v == nil || i < 0 {
		return ""
	}
	return v[i].String
}

func (r recording) remove(ctx context.Context, tx db.Queryer, ch rowChange) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM `+ch.table.name+` WHERE id = CAST(? AS UUID)`, ch.id); err != nil {
		return fmt.Errorf("failed to delete the %s: %w", ch.table.what, err)
	}
	return nil
}

// put writes ch.after, as a new row when ch.before is nil.
func (r recording) put(ctx context.Context, tx db.Queryer, ch rowChange) error {
	var names, values []string
	var args []any
	for i, c := range r.columns[ch.table.name] {
		if ch.before != nil && ch.before[i] == ch.after[i] && c.name != "updated_at" {
			continue
		}
		names = append(names, `"`+c.name+`"`)
		values = append(values, `CAST(? AS `+c.dataType+`)`)
		args = append(args, ch.after[i])
	}
	var query string
	if ch.before == nil {
		query = `INSERT INTO ` + ch.table.name + ` (` + strings.Join(names, ", ") + `) VALUES (` + strings.Join(values, ", ") + `)`
	} else {
		for i := range names {
			names[i] += ` = ` + values[i]
		}
		query = `UPDATE ` + ch.table.name + ` SET ` + strings.Join(names, ", ") + ` WHERE id = CAST(? AS UUID)`
		args = append(args, ch.id)
	}
	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("failed to write the %s: %w", ch.table.what, err)
	}
	return nil
}

// blocked returns why ch.after cannot go on file now, or "".
func (r recording) blocked(ctx context.Context, tx db.Queryer, ch rowChange) (string, error) {
	for _, name := range []string{"security_id", "target_security_id"} {
		id := r.value(ch.table, ch.after, name)
		if id == "" {
			continue
		}
		there, err := exists(ctx, tx, `SELECT 1 FROM securities WHERE id = CAST(? AS UUID)`, id)
		if err != nil {
			return "", err
		}
		if !there {
			return "the security of the " + ch.table.what + " was deleted later", nil
		}
	}
	if ch.table.name != "security_prices" {
		return "", nil
	}
	securityID, date := r.value(ch.table, ch.after, "security_id"), r.value(ch.table, ch.after, "date")
	taken, err := exists(ctx, tx, `
		SELECT 1 FROM security_prices
		WHERE security_id = CAST(? AS UUID) AND date = CAST(? AS DATE) AND id <> CAST(? AS UUID)`, securityID, date, ch.id)
	if err != nil || !taken {
		return "", err
	}
	return "the security has another price on " + date + " now", nil
}

func exists(ctx context.Context, tx db.Queryer, query string, args ...any) (bool, error) {
	var one int
	err := tx.QueryRowContext(ctx, query, args...).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}
