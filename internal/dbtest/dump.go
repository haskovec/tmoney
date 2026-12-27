package dbtest

import (
	"database/sql"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/db"
)

// Dump returns each row of each table of the file as text, sorted: all the
// data that an undo must give back.
func Dump(t *testing.T, database *db.DB) []string {
	t.Helper()
	var out []string
	for _, table := range queryRows(t, database, `SELECT table_name FROM duckdb_tables() WHERE database_name = current_database() AND NOT internal`) {
		name := table[0].String
		for _, row := range queryRows(t, database, `SELECT * FROM (SELECT CAST(COLUMNS(*) AS VARCHAR) FROM "`+name+`")`) {
			cells := []string{name}
			for _, v := range row {
				if v.Valid {
					cells = append(cells, v.String)
				} else {
					cells = append(cells, "NULL")
				}
			}
			out = append(out, strings.Join(cells, " | "))
		}
	}
	slices.Sort(out)
	return out
}

// DiffDumps returns the rows that only one of two dumps has, for a test
// failure. It is empty when the dumps are equal.
func DiffDumps(want, got []string) string {
	count := map[string]int{}
	for _, r := range want {
		count[r]++
	}
	for _, r := range got {
		count[r]--
	}
	var out strings.Builder
	for _, r := range slices.Sorted(maps.Keys(count)) {
		switch n := count[r]; {
		case n > 0:
			out.WriteString("\n- " + r)
		case n < 0:
			out.WriteString("\n+ " + r)
		}
	}
	return out.String()
}

func queryRows(t *testing.T, database *db.DB, query string) [][]sql.NullString {
	t.Helper()
	rows, err := database.Conn().QueryContext(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var out [][]sql.NullString
	for rows.Next() {
		row := make([]sql.NullString, len(cols))
		into := make([]any, len(cols))
		for i := range row {
			into[i] = &row[i]
		}
		if err := rows.Scan(into...); err != nil {
			t.Fatal(err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
