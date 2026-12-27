package undo_test

import (
	"testing"

	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// TestUndo_WritesBackLegacySplitParent covers a point from the review of
// HIGH-08. A split parent can hold a state that the split checks refuse now:
// a category on the row, or lines that do not add up to its amount (the
// reverse cascade that HIGH-07 removed wrote such amounts). An edit of such a
// row is allowed (see transaction.Service.checkSplitParentEdit), and so are a
// delete and a void. Their undo writes the row back as it was, so it must not
// run those checks: a refused undo stays on top of the undo stack and stops
// every undo under it. The redo writes a state that the checks accept, and it
// still runs.
func TestUndo_WritesBackLegacySplitParent(t *testing.T) {
	t.Parallel()
	states := []struct {
		name string
		// legacy gives the parent its legacy state, past the checks.
		legacy func(t *testing.T, x splitDateFixture)
		// fix makes an edit of the parent pass the split checks again.
		fix func(row *transaction.Transaction, lines []*transaction.Split)
	}{
		{
			name: "category on the row",
			legacy: func(t *testing.T, x splitDateFixture) {
				execSQL(t, x, `UPDATE transactions SET category_id = CAST(? AS UUID) WHERE id = CAST(? AS UUID)`,
					x.f.groceries.String(), x.parent.ID.String())
			},
			fix: func(row *transaction.Transaction, _ []*transaction.Split) {
				row.CategoryID = types.NullableID{}
			},
		},
		{
			name: "lines do not add up",
			legacy: func(t *testing.T, x splitDateFixture) {
				execSQL(t, x, `UPDATE transactions SET amount = amount + 5 WHERE id = CAST(? AS UUID)`,
					x.parent.ID.String())
			},
			fix: func(row *transaction.Transaction, lines []*transaction.Split) {
				row.Amount = linesTotal(lines)
			},
		},
	}
	commands := []struct {
		name string
		cmd  func(t *testing.T, x splitDateFixture, fix func(*transaction.Transaction, []*transaction.Split)) undo.Command
	}{
		{"delete", func(_ *testing.T, x splitDateFixture, _ func(*transaction.Transaction, []*transaction.Split)) undo.Command {
			return undo.NewDeleteTransactionCommand(x.env.txnSvc, x.parent.ID)
		}},
		{"void", func(_ *testing.T, x splitDateFixture, _ func(*transaction.Transaction, []*transaction.Split)) undo.Command {
			return undo.NewVoidTransactionCommand(x.env.txnSvc, x.parent.ID)
		}},
		{"split edit that corrects it", func(t *testing.T, x splitDateFixture, fix func(*transaction.Transaction, []*transaction.Split)) undo.Command {
			row, err := x.env.txnSvc.GetByID(t.Context(), x.parent.ID)
			if err != nil {
				t.Fatalf("GetByID: %v", err)
			}
			lines, err := x.env.txnSvc.GetSplits(t.Context(), x.parent.ID)
			if err != nil {
				t.Fatalf("GetSplits: %v", err)
			}
			fix(row, lines)
			return undo.NewEditTransactionWithSplitsCommand(x.env.txnSvc, row, lines)
		}},
	}
	for _, st := range states {
		for _, c := range commands {
			t.Run(st.name+"/"+c.name, func(t *testing.T) {
				x := newSplitDateFixture(t)
				st.legacy(t, x)
				before := ledgerTables(t, x.env.database)

				mgr := undo.NewManager()
				if err := mgr.Execute(t.Context(), c.cmd(t, x, st.fix)); err != nil {
					t.Fatalf("Execute(%s) error = %v", c.name, err)
				}
				after := ledgerTables(t, x.env.database)
				if after == before {
					t.Fatalf("the %s wrote nothing", c.name)
				}

				if _, err := mgr.Undo(t.Context()); err != nil {
					t.Fatalf("Undo() of the %s error = %v", c.name, err)
				}
				assertLedgerTables(t, x.env.database, before, "undo of the "+c.name)
				if _, err := mgr.Redo(t.Context()); err != nil {
					t.Fatalf("Redo() of the %s error = %v", c.name, err)
				}
				assertLedgerTables(t, x.env.database, after, "redo of the "+c.name)
			})
		}
	}
}

func execSQL(t *testing.T, x splitDateFixture, query string, args ...any) {
	t.Helper()
	if _, err := x.env.database.Conn().ExecContext(t.Context(), query, args...); err != nil {
		t.Fatalf("setup: %v", err)
	}
}
