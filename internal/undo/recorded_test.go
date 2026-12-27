package undo

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// marketFixture is the services that write securities and prices.
type marketFixture struct {
	db         *db.DB
	securities *security.Service
	prices     *price.Service
	m          *Manager
}

func newMarketFixture(t *testing.T) *marketFixture {
	t.Helper()
	database := dbtest.New(t)
	repo := security.NewRepository(database)
	return &marketFixture{
		db:         database,
		securities: security.NewService(repo, database),
		prices:     price.NewService(price.NewRepository(database), repo, database),
		m:          NewManager(),
	}
}

func (f *marketFixture) run(t *testing.T, description string, action func(ctx context.Context) error) error {
	t.Helper()
	return f.m.Execute(t.Context(), NewRecordedCommand(f.db, description, action))
}

func (f *marketFixture) security(t *testing.T, ticker string) *security.Security {
	t.Helper()
	sec := security.NewSecurity(ticker, ticker+" Fictional", security.TypeStock)
	if err := f.securities.Create(t.Context(), sec); err != nil {
		t.Fatal(err)
	}
	return sec
}

func (f *marketFixture) price(t *testing.T, secID types.ID, day, amount string) *price.Price {
	t.Helper()
	p := price.NewPrice(secID, types.MustParseDate(day), types.MustNewMoney(amount), price.SourceManual)
	if err := f.prices.AddPrice(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestRecordedCommand_Property runs random actions on securities and prices.
// Undo of each gives the whole file as it was before the action, each value of
// each row, and redo as it was after.
func TestRecordedCommand_Property(t *testing.T) {
	t.Parallel()
	for seed := range uint64(5) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			r := rand.New(rand.NewPCG(seed, 5))
			f := newMarketFixture(t)
			dumps := [][]string{dbtest.Dump(t, f.db)}
			for range 20 {
				description, action := f.randomAction(t, r)
				before := f.m.UndoLen()
				err := f.run(t, description, action)
				after := dbtest.Dump(t, f.db)
				switch f.m.UndoLen() - before {
				case 1:
					dumps = append(dumps, after)
				case 0: // refused, or it changed nothing
					if diff := dbtest.DiffDumps(dumps[len(dumps)-1], after); diff != "" {
						t.Fatalf("%s (err %v) changed rows and is not on the undo stack:%s", description, err, diff)
					}
				}
			}
			if len(dumps) < 8 {
				t.Fatalf("only %d actions ran", len(dumps)-1)
			}
			for round := range 2 {
				for i := len(dumps) - 2; i >= 0; i-- {
					desc, err := f.m.Undo(t.Context())
					if err != nil {
						t.Fatalf("round %d: %v", round, err)
					}
					if diff := dbtest.DiffDumps(dumps[i], dbtest.Dump(t, f.db)); diff != "" {
						t.Fatalf("round %d: undo of %s:%s", round, desc, diff)
					}
				}
				for _, want := range dumps[1:] {
					desc, err := f.m.Redo(t.Context())
					if err != nil {
						t.Fatalf("round %d: %v", round, err)
					}
					if diff := dbtest.DiffDumps(want, dbtest.Dump(t, f.db)); diff != "" {
						t.Fatalf("round %d: redo of %s:%s", round, desc, diff)
					}
				}
			}
		})
	}
}

// randomAction returns an action that the TUI has. The service can refuse it.
func (f *marketFixture) randomAction(t *testing.T, r *rand.Rand) (string, func(ctx context.Context) error) {
	t.Helper()
	list, err := f.securities.List(t.Context(), security.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	amount := types.MustNewMoney(fmt.Sprintf("%d.%04d", 1+r.IntN(90), r.IntN(10000)))
	day := types.MustParseDate(fmt.Sprintf("2025-01-%02d", 1+r.IntN(6)))
	if len(list) < 2 || r.IntN(8) == 0 {
		sec := security.NewSecurity(fmt.Sprintf("SEC%d", r.IntN(9)), "Fictional", security.TypeStock)
		return "create security", func(ctx context.Context) error { return f.securities.Create(ctx, sec) }
	}
	sec := list[r.IntN(len(list))]
	history, err := f.prices.GetPriceHistory(t.Context(), sec.ID, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	switch kind := r.IntN(8); {
	case kind == 0:
		edited := *sec
		edited.Name = fmt.Sprintf("Fictional O'Name %d", r.IntN(100))
		edited.AssetClass = security.AssetClassSmallCapStock
		edited.SetExchange([]string{"", "XTST"}[r.IntN(2)])
		return "edit security", func(ctx context.Context) error { return f.securities.Update(ctx, &edited) }
	case kind == 1:
		return "delete security", func(ctx context.Context) error { return f.securities.Delete(ctx, sec.ID) }
	case kind == 2 && sec.Hidden:
		return "unhide security", func(ctx context.Context) error { return f.securities.Unhide(ctx, sec.ID) }
	case kind == 2 && r.IntN(2) == 0:
		return "hide security", func(ctx context.Context) error { return f.securities.Hide(ctx, sec.ID) }
	case kind == 3 && len(history) > 0:
		id := history[r.IntN(len(history))].ID
		return "delete price", func(ctx context.Context) error { return f.prices.DeletePrices(ctx, []types.ID{id}) }
	case kind == 4 && len(history) > 0:
		p := *history[r.IntN(len(history))]
		p.Date, p.Price = day, amount
		return "edit price", func(ctx context.Context) error { return f.prices.EditPrice(ctx, &p) }
	case kind == 5:
		var rows []*price.Price
		for i := range 4 {
			rows = append(rows, price.NewPrice(sec.ID, types.MustParseDate(fmt.Sprintf("2025-01-%02d", i+1)), amount, price.SourceImport))
		}
		overwrite := r.IntN(2) == 0
		return "import prices", func(ctx context.Context) error {
			_, err := f.prices.BulkImport(ctx, rows, overwrite)
			return err
		}
	}
	p := price.NewPrice(sec.ID, day, amount, price.SourceManual)
	return "add price", func(ctx context.Context) error { return f.prices.AddPrice(ctx, p) }
}

// TestRecordedCommand_ChangedSince: rows that another write changed after the
// action (such as a price refresh, which is not in undo) refuse the undo or
// the redo. The file stays as it is, and so does the stack.
func TestRecordedCommand_ChangedSince(t *testing.T) {
	day := types.MustParseDate("2025-03-03")
	for _, tc := range []struct {
		name    string
		redo    bool
		prepare func(t *testing.T, f *marketFixture) (string, func(ctx context.Context) error)
		later   func(t *testing.T, f *marketFixture)
		want    string
	}{
		{
			name: "a created security has a price now",
			prepare: func(_ *testing.T, f *marketFixture) (string, func(ctx context.Context) error) {
				sec := security.NewSecurity("NEW", "New Fictional", security.TypeStock)
				return "Create security", func(ctx context.Context) error { return f.securities.Create(ctx, sec) }
			},
			later: func(t *testing.T, f *marketFixture) {
				sec, err := f.securities.GetByTicker(t.Context(), "NEW", "USD")
				if err != nil {
					t.Fatal(err)
				}
				f.price(t, sec.ID, "2025-03-03", "7")
			},
			want: `cannot undo "Create security": the security has prices now`,
		},
		{
			name: "an added price has another value now",
			prepare: func(t *testing.T, f *marketFixture) (string, func(ctx context.Context) error) {
				p := price.NewPrice(f.security(t, "AAA").ID, day, types.MustNewMoney("5"), price.SourceManual)
				return "Add price", func(ctx context.Context) error { return f.prices.AddPrice(ctx, p) }
			},
			later: func(t *testing.T, f *marketFixture) { f.exec(t, `UPDATE security_prices SET price = 6`) },
			want:  `cannot undo "Add price": the price was changed later`,
		},
		{
			name: "a deleted price has another on its date",
			prepare: func(t *testing.T, f *marketFixture) (string, func(ctx context.Context) error) {
				p := f.price(t, f.security(t, "AAA").ID, "2025-03-03", "5")
				return "Delete price", func(ctx context.Context) error { return f.prices.DeletePrices(ctx, []types.ID{p.ID}) }
			},
			later: func(t *testing.T, f *marketFixture) {
				sec, err := f.securities.GetByTicker(t.Context(), "AAA", "USD")
				if err != nil {
					t.Fatal(err)
				}
				f.price(t, sec.ID, "2025-03-03", "8")
			},
			want: `cannot undo "Delete price": the security has another price on 2025-03-03 now`,
		},
		{
			name: "a deleted price has no security now",
			prepare: func(t *testing.T, f *marketFixture) (string, func(ctx context.Context) error) {
				p := f.price(t, f.security(t, "AAA").ID, "2025-03-03", "5")
				return "Delete price", func(ctx context.Context) error { return f.prices.DeletePrices(ctx, []types.ID{p.ID}) }
			},
			later: func(t *testing.T, f *marketFixture) { f.exec(t, `DELETE FROM securities`) },
			want:  `cannot undo "Delete price": the security of the price was deleted later`,
		},
		{
			name: "redo of an edit",
			redo: true,
			prepare: func(t *testing.T, f *marketFixture) (string, func(ctx context.Context) error) {
				sec := *f.security(t, "AAA")
				sec.Name = "Edited Fictional"
				return "Edit security", func(ctx context.Context) error { return f.securities.Update(ctx, &sec) }
			},
			later: func(t *testing.T, f *marketFixture) { f.exec(t, `UPDATE securities SET name = 'Other'`) },
			want:  `cannot redo "Edit security": the security was changed later`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMarketFixture(t)
			if err := f.run(t, "", func(context.Context) error { return nil }); err != nil {
				t.Fatal(err)
			}
			description, action := tc.prepare(t, f)
			if err := f.run(t, description, action); err != nil {
				t.Fatal(err)
			}
			step := f.m.Undo
			if tc.redo {
				if _, err := f.m.Undo(t.Context()); err != nil {
					t.Fatal(err)
				}
				step = f.m.Redo
			}
			tc.later(t, f)
			before := dbtest.Dump(t, f.db)
			_, err := step(t.Context())
			if _, ok := errors.AsType[*ChangedSinceError](err); !ok || err.Error() != tc.want {
				t.Errorf("error = %v, want %s", err, tc.want)
			}
			if diff := dbtest.DiffDumps(before, dbtest.Dump(t, f.db)); diff != "" {
				t.Errorf("the refused step changed the file:%s", diff)
			}
			if f.m.UndoLen()+f.m.RedoLen() != 1 {
				t.Errorf("the stacks hold %d and %d commands, want the one command", f.m.UndoLen(), f.m.RedoLen())
			}
		})
	}
}

func (f *marketFixture) exec(t *testing.T, query string) {
	t.Helper()
	if _, err := f.db.Conn().ExecContext(t.Context(), query); err != nil {
		t.Fatal(err)
	}
}

// TestRecordedCommand_FailedAction: an action that fails gives its own error,
// writes nothing and is not on the stack; so does one that cannot be recorded.
func TestRecordedCommand_FailedAction(t *testing.T) {
	f := newMarketFixture(t)
	sec := f.security(t, "AAA")
	f.price(t, sec.ID, "2025-03-03", "5")
	before := dbtest.Dump(t, f.db)

	err := f.run(t, "Delete security", func(ctx context.Context) error { return f.securities.Delete(ctx, sec.ID) })
	if _, ok := errors.AsType[*security.HasDependentsError](err); !ok {
		t.Errorf("error = %v, want the error of the service", err)
	}
	saved := recordedTables
	defer func() { recordedTables = saved }()
	recordedTables = append(slices.Clone(saved), recordedTable{"no_such_table", "row"})
	if err := f.run(t, "Edit security", func(ctx context.Context) error { return f.securities.Hide(ctx, sec.ID) }); err == nil {
		t.Error("an action that cannot be recorded ran")
	}
	if diff := dbtest.DiffDumps(before, dbtest.Dump(t, f.db)); diff != "" {
		t.Errorf("the failed actions changed the file:%s", diff)
	}
	if f.m.CanUndo() {
		t.Error("a failed action is on the undo stack")
	}
}

// TestRecordedTables_NoForeignKeyPointsAtThem: a row of these tables can go and
// come back in one transaction only when no foreign key points at it.
func TestRecordedTables_NoForeignKeyPointsAtThem(t *testing.T) {
	f := newMarketFixture(t)
	keysTo := func(table string) (n int) {
		if err := f.db.Conn().QueryRowContext(t.Context(),
			`SELECT COUNT(*) FROM duckdb_constraints() WHERE constraint_type = 'FOREIGN KEY' AND constraint_text LIKE '%REFERENCES ' || ? || '(%'`,
			table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if keysTo("accounts") == 0 {
		t.Error("the query finds no foreign key to accounts, which has some")
	}
	for _, table := range recordedTables {
		if n := keysTo(table.name); n != 0 {
			t.Errorf("%d foreign keys point at %s", n, table.name)
		}
	}
}

// TestReadHashes_TheSameChangeInTwoRows: two rows of one bucket get the same
// new value in one column, from the same old one. The two changes must not
// cancel out, in any column of any recorded table. With one hash of the row,
// they do in the last column.
func TestReadHashes_TheSameChangeInTwoRows(t *testing.T) {
	conn := dbtest.New(t).Conn()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := conn.ExecContext(t.Context(), query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	columns, err := readColumns(t.Context(), conn)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string][2]string{
		"VARCHAR": {"old", "new"}, "BOOLEAN": {"false", "true"}, "INTEGER": {"1", "2"},
		"DATE": {"2024-01-01", "2024-01-02"}, "TIMESTAMP": {"2024-01-01 10:00:00", "2024-01-01 11:00:00"},
		"UUID": {"01a2b651-512b-7c14-99f5-063436ed781a", "01a2b651-512b-7c14-99f5-063436ed781b"},
	}
	for _, table := range recordedTables {
		probe := []string{"probe_" + table.name}
		exec(`CREATE TABLE ` + probe[0] + ` AS SELECT * FROM ` + table.name + ` LIMIT 0`)
		exec(`INSERT INTO ` + probe[0] + ` (id) SELECT uuidv7() FROM range(5000)`)
		exec(`CREATE OR REPLACE TABLE pair AS SELECT id FROM ` + probe[0] + `
			WHERE ` + bucketOf + ` = (SELECT ` + bucketOf + ` AS b FROM ` + probe[0] + ` GROUP BY b HAVING count(*) > 1 ORDER BY b LIMIT 1)
			ORDER BY id LIMIT 2`)
		for _, col := range columns[table.name] {
			if col.name == "id" {
				continue
			}
			pair, ok := values[col.dataType]
			if strings.HasPrefix(col.dataType, "DECIMAL") {
				pair, ok = values["INTEGER"], true
			}
			if !ok {
				t.Fatalf("no values for %s.%s, a %s", table.name, col.name, col.dataType)
			}
			var sums [2]map[bucketKey]bucketSum
			for i, value := range pair {
				exec(`UPDATE `+probe[0]+` SET "`+col.name+`" = CAST(? AS `+col.dataType+`) WHERE id IN (SELECT id FROM pair)`, value)
				if sums[i], err = readHashes(t.Context(), conn, probe); err != nil {
					t.Fatal(err)
				}
			}
			if differentBuckets(sums[0], sums[1], probe[0]) == "" {
				t.Errorf("the change of %s.%s in two rows is not seen", table.name, col.name)
			}
		}
	}
}

// TestRecordedCommand_PartlySaved: an action that saves one transaction and
// then fails goes on the stack with the part that it saved. So the next undo
// takes back this part, not the action before it.
func TestRecordedCommand_PartlySaved(t *testing.T) {
	f := newMarketFixture(t)
	sec := f.security(t, "AAA")
	f.price(t, sec.ID, "2025-03-03", "5")
	before := dbtest.Dump(t, f.db)
	failure := errors.New("the second transaction failed")

	err := f.run(t, "Edit security", func(ctx context.Context) error {
		if err := f.securities.Hide(ctx, sec.ID); err != nil {
			return err
		}
		return f.db.WithTx(ctx, func(tx db.Queryer) error {
			if _, err := tx.ExecContext(ctx, `DELETE FROM security_prices`); err != nil {
				return err
			}
			return failure
		})
	})
	if !errors.Is(err, failure) {
		t.Fatalf("error = %v, want that of the action", err)
	}
	after := dbtest.Dump(t, f.db)
	if dbtest.DiffDumps(before, after) == "" {
		t.Fatal("the first transaction saved nothing")
	}
	if got, want := f.m.UndoDescription(), "Edit security (the part that was saved)"; got != want {
		t.Errorf("description = %q, want %q", got, want)
	}
	for _, step := range []struct {
		run  func(context.Context) (string, error)
		want []string
	}{{f.m.Undo, before}, {f.m.Redo, after}, {f.m.Undo, before}} {
		if _, err := step.run(t.Context()); err != nil {
			t.Fatal(err)
		}
		if diff := dbtest.DiffDumps(step.want, dbtest.Dump(t, f.db)); diff != "" {
			t.Errorf("the file is not as it was:%s", diff)
		}
	}
}

// TestAroundTx_FailedCommit: a transaction that did its work and then did not
// commit saved nothing, so it is not recorded.
func TestAroundTx_FailedCommit(t *testing.T) {
	f := newMarketFixture(t)
	f.security(t, "AAA")
	before := dbtest.Dump(t, f.db)
	ctx, cancel := context.WithCancel(t.Context())
	// The cancel comes after the work and before the commit.
	around := db.AroundTx(ctx, func(_ context.Context, _ db.Queryer, work func() error) (func(), error) {
		err := work()
		cancel()
		return func() { t.Error("saved ran for a transaction that did not commit") }, err
	})
	if err := f.db.WithTx(around, func(tx db.Queryer) error {
		_, err := tx.ExecContext(t.Context(), `UPDATE securities SET name = 'Other'`)
		return err
	}); !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want the cancel", err)
	}
	if diff := dbtest.DiffDumps(before, dbtest.Dump(t, f.db)); diff != "" {
		t.Errorf("the failed commit changed the file:%s", diff)
	}
}
