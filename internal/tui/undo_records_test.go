package tui

import (
	"os"
	"path/filepath"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// undoCase is one action of the TUI, as the command that writes it.
type undoCase struct {
	description string
	write       func(t *testing.T) tea.Cmd
}

// checkUndo runs each action, then undo and redo of it. Undo gives the whole
// file as it was before the action, and redo as it was after.
func checkUndo(t *testing.T, a *App, cases []undoCase) {
	t.Helper()
	for _, tc := range cases {
		cmd := tc.write(t)
		if cmd == nil {
			t.Fatalf("%s: no command (a.err %v)", tc.description, a.err)
		}
		before, depth := dbtest.Dump(t, a.db), a.undoManager.UndoLen()
		if msg := cmd(); isFailure(msg) {
			t.Fatalf("%s: %v", tc.description, msg)
		}
		after := dbtest.Dump(t, a.db)
		if dbtest.DiffDumps(before, after) == "" {
			t.Fatalf("%s wrote nothing", tc.description)
		}
		if got := a.undoManager.UndoDescription(); got != tc.description || a.undoManager.UndoLen() != depth+1 {
			t.Fatalf("the undo stack has %q (%d new); want %q", got, a.undoManager.UndoLen()-depth, tc.description)
		}
		for _, step := range []struct {
			name string
			run  func() tea.Cmd
			want []string
		}{{"undo", a.performUndo, before}, {"redo", a.performRedo, after}} {
			if msg := step.run()(); isFailure(msg) {
				t.Fatalf("%s of %s: %v", step.name, tc.description, msg)
			}
			if diff := dbtest.DiffDumps(step.want, dbtest.Dump(t, a.db)); diff != "" {
				t.Fatalf("%s of %s:%s", step.name, tc.description, diff)
			}
		}
	}
}

func isFailure(msg tea.Msg) bool {
	_, failed := msg.(errMsg)
	return failed
}

// TestUndo_SecuritiesAndPrices: each write of the Securities and Prices views
// goes on the undo stack. The price refresh does not.
func TestUndo_SecuritiesAndPrices(t *testing.T) {
	a := NewApp(dbtest.New(t), nil)
	find := func(t *testing.T) *security.Security {
		t.Helper()
		sec, err := a.services.Security.GetByTicker(t.Context(), "FICT", "USD")
		if err != nil {
			t.Fatal(err)
		}
		return sec
	}
	priceOn := func(t *testing.T, day string) *price.Price {
		t.Helper()
		p, err := a.services.Price.GetBySecurityAndDate(t.Context(), find(t).ID, types.MustParseDate(day))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	csv := filepath.Join(t.TempDir(), "prices.csv")
	if err := os.WriteFile(csv, []byte("ticker,date,price\nFICT,2025-01-02,11.5\nFICT,2025-01-03,12.5\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pressDelete := func(t *testing.T) tea.Cmd {
		t.Helper()
		if _, _ = a.Update(tea.KeyPressMsg{Code: 'd', Text: "d"}); a.confirm.action == nil {
			t.Fatal("the Delete key opened no question")
		}
		action := a.confirm.action
		a.confirm = confirmSurface{}
		return action
	}

	checkUndo(t, a, []undoCase{
		{"Create security", func(*testing.T) tea.Cmd {
			return a.createSecurity("FICT", "Fictional", "", security.TypeStock, security.AssetClassLargeCapStock, "USD", "")
		}},
		{"Edit security", func(t *testing.T) tea.Cmd {
			return a.updateSecurity(find(t).ID, "FICT", "Fictional Two", "", security.TypeETF, security.AssetClassCash, "USD", "XTST")
		}},
		{"Hide security", func(t *testing.T) tea.Cmd { return a.toggleSecurityHidden(find(t)) }},
		{"Unhide security", func(t *testing.T) tea.Cmd { return a.toggleSecurityHidden(find(t)) }},
		{"Add price", func(t *testing.T) tea.Cmd {
			return a.createPrice(find(t).ID, types.MustParseDate("2025-01-02"), types.MustNewMoney("10"))
		}},
		{"Edit price", func(t *testing.T) tea.Cmd {
			return a.updatePrice(priceOn(t, "2025-01-02").ID, find(t).ID, types.MustParseDate("2025-01-01"), types.MustNewMoney("9.25"))
		}},
		{"Import prices", func(*testing.T) tea.Cmd { return a.importPrices(csv, true) }},
		{"Delete price", func(t *testing.T) tea.Cmd {
			a.switchView(ViewPrices)
			a.prices.data = &priceViewData{mode: pricesViewDetail, selectedSecurity: find(t), prices: []*price.Price{priceOn(t, "2025-01-03")}}
			a.prices.buildTable()
			return pressDelete(t)
		}},
		{"Create security", func(*testing.T) tea.Cmd {
			return a.createSecurity("GONE", "Fictional Gone", "", security.TypeStock, security.AssetClassLargeCapStock, "USD", "")
		}},
		{"Delete security", func(t *testing.T) tea.Cmd {
			a.switchView(ViewSecurities)
			runCmd(t, a, a.loadSecurityViewData(), 2)
			for i, sec := range a.securities.data.filteredSecurities() {
				if sec.Ticker == "GONE" {
					a.securities.table.SetCursor(i)
				}
			}
			return pressDelete(t)
		}},
	})
}
