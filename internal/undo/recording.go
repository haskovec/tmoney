package undo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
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
}

// recording is what one transaction changed in recordedTables.
type recording struct {
	columns map[string][]column // of each table
	changes []rowChange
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
	out := recording{columns: r.columns, changes: slices.Clone(r.changes)}
	for i, ch := range out.changes {
		out.changes[i].before, out.changes[i].after = ch.after, ch.before
	}
	return out
}

// recordChanges runs work, which writes in tx, and returns each row of
// recordedTables that it changed. The copies of the tables are temporary, and
// DuckDB makes them faster than this code can read the prices of a file.
func recordChanges(ctx context.Context, tx db.Queryer, work func() error) (recording, error) {
	rec := recording{columns: map[string][]column{}}
	for _, t := range recordedTables {
		cols, err := columnsOf(ctx, tx, t.name)
		if err != nil {
			return rec, err
		}
		rec.columns[t.name] = cols
		if _, err := tx.ExecContext(ctx, `CREATE OR REPLACE TEMP TABLE undo_before_`+t.name+` AS SELECT * FROM `+t.name); err != nil {
			return rec, fmt.Errorf("failed to copy %s for undo: %w", t.name, err)
		}
	}
	if err := work(); err != nil {
		return rec, err
	}
	for _, t := range recordedTables {
		changes, err := rec.changesOf(ctx, tx, t)
		if err != nil {
			return rec, fmt.Errorf("failed to record the changes of %s for undo: %w", t.name, err)
		}
		rec.changes = append(rec.changes, changes...)
		if _, err := tx.ExecContext(ctx, `DROP TABLE undo_before_`+t.name); err != nil {
			return rec, fmt.Errorf("failed to drop the copy of %s: %w", t.name, err)
		}
	}
	return rec, nil
}

func columnsOf(ctx context.Context, tx db.Queryer, table string) ([]column, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT column_name, data_type FROM duckdb_columns()
		WHERE table_name = ? AND database_name = current_database()
		ORDER BY column_index`, table)
	if err != nil {
		return nil, fmt.Errorf("failed to read the columns of %s: %w", table, err)
	}
	defer rows.Close()
	var out []column
	for rows.Next() {
		var c column
		if err := rows.Scan(&c.name, &c.dataType); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if len(out) == 0 && rows.Err() == nil {
		return nil, fmt.Errorf("the table %s has no columns", table)
	}
	return out, rows.Err()
}

// changesOf compares t with its copy from before the work.
func (r recording) changesOf(ctx context.Context, tx db.Queryer, t recordedTable) ([]rowChange, error) {
	var out []rowChange
	at := map[string]int{} // the index in out, by row ID
	for _, side := range []struct {
		from, except string
		set          func(ch *rowChange, v row)
	}{
		{"undo_before_" + t.name, t.name, func(ch *rowChange, v row) { ch.before = v }},
		{t.name, "undo_before_" + t.name, func(ch *rowChange, v row) { ch.after = v }},
	} {
		found, err := r.query(ctx, tx, t, `(SELECT * FROM `+side.from+` EXCEPT SELECT * FROM `+side.except+`) ORDER BY id`)
		if err != nil {
			return nil, err
		}
		for _, v := range found {
			id := v[r.index(t, "id")].String
			i, ok := at[id]
			if !ok {
				i = len(out)
				at[id] = i
				out = append(out, rowChange{table: t, id: id})
			}
			side.set(&out[i], v)
		}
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

// value returns a column of a row of t.
func (r recording) value(t recordedTable, v row, name string) string {
	return v[r.index(t, name)].String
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
	if ch.table.name != "security_prices" {
		return "", nil
	}
	securityID := r.value(ch.table, ch.after, "security_id")
	if there, err := exists(ctx, tx, `SELECT 1 FROM securities WHERE id = CAST(? AS UUID)`, securityID); err != nil || !there {
		return "the security of the price was deleted later", err
	}
	date := r.value(ch.table, ch.after, "date")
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
