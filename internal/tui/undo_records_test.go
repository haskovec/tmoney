package tui

import (
	"os"
	"path/filepath"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// undoCase is one action of the TUI, as the command that writes it. An empty
// description takes the one of the undo stack.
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
		if got := a.undoManager.UndoDescription(); (tc.description != "" && got != tc.description) || a.undoManager.UndoLen() != depth+1 {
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
	_, failed := savedReply(msg).(errMsg)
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

// savesNotInUndo is each dialog of savedDialogs2 whose save does not go on the
// undo stack, and why.
var savesNotInUndo = map[string]string{
	"import":               "the import of transactions has no undo",
	"link transfers":       "the link of rows that are on file has no undo",
	"start reconciliation": "Esc in the session cancels it",
}

// TestUndo_DialogSaves: the save of each dialog of the investment side goes on
// the undo stack as one step.
func TestUndo_DialogSaves(t *testing.T) {
	for _, d := range savedDialogs2() {
		t.Run(d.name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			f := newOpeningFixture(t, d.view)
			a := f.app
			d.open(t, f)
			if d.name == "edit price" {
				fillIn(t, a.price.dlg, map[string]string{"Price": "13.00"})
			}
			save := pressSave(t, a, d)
			if savesNotInUndo[d.name] == "" {
				checkUndo(t, a, []undoCase{{"", func(*testing.T) tea.Cmd { return save }}})
				return
			}
			goodReply(t, save)
			if got := a.undoManager.UndoLen(); got != 0 {
				t.Errorf("the save put %d steps on the undo stack, want none", got)
			}
		})
	}
}

// TestUndo_InvestmentRegister: the writes of the investment register that have
// no dialog of their own.
func TestUndo_InvestmentRegister(t *testing.T) {
	f := newOpeningFixture(t, ViewInvestmentRegister)
	a := f.app
	held := hold(t, f)
	deposit, err := a.services.Investment.Deposit(t.Context(), f.invest.ID, actionDate, types.MustNewMoney("5.00"), "")
	if err != nil {
		t.Fatal(err)
	}
	selectRow := func(t *testing.T, id types.ID) {
		t.Helper()
		a.investmentRegister.pendingSelectID = id
		runCmd(t, a, a.reloadInvestmentRegisterCmd(), 1)
		if txn := a.investmentRegister.selectedTransaction(); txn == nil || txn.ID != id {
			t.Fatal("the row is not selected")
		}
	}
	checkUndo(t, a, []undoCase{
		{"Change transaction status", func(t *testing.T) tea.Cmd {
			selectRow(t, held.ID)
			return a.toggleInvestmentTransactionStatus()
		}},
		{"Delete buy", func(t *testing.T) tea.Cmd {
			selectRow(t, held.ID)
			a.confirmDeleteInvestmentTransaction()
			return a.confirm.action
		}},
		{"Change to a transfer", func(t *testing.T) tea.Cmd {
			a.Update(reply(t, a.transfer.openToReplace(a.transferDeps(), deposit)))
			return a.transfer.submit(a.transferDeps(), f.invest.ID)
		}},
	})
}

// TestUndo_ReverseACorporateAction: the reversal of a split and of a spin-off
// in the Corporate Actions view.
func TestUndo_ReverseACorporateAction(t *testing.T) {
	f := newOpeningFixture(t, ViewSecurities)
	a := f.app
	hold(t, f)
	spun := secondSecurity(t, f)
	reversal := func(ca *investment.CorporateAction) func(t *testing.T) tea.Cmd {
		return func(t *testing.T) tea.Cmd {
			t.Helper()
			a.corporateActions.data = &corporateActionViewData{}
			a.confirmDeleteCorporateAction(ca)
			return a.confirm.action
		}
	}
	split, err := a.services.CorporateAction.Split(t.Context(), f.sec.ID, actionDate, investment.SplitParams{Numerator: 2, Denominator: 1})
	if err != nil {
		t.Fatal(err)
	}
	checkUndo(t, a, []undoCase{{"Reverse stock split", reversal(split)}})
	spinOff, err := a.services.CorporateAction.SpinOff(t.Context(), f.sec.ID, spun.ID, actionDate,
		investment.SpinOffParams{ShareRatio: 0.5, ParentAllocationPct: 80}, types.MustNewMoney("4.00"))
	if err != nil {
		t.Fatal(err)
	}
	checkUndo(t, a, []undoCase{{"Reverse spin-off", reversal(spinOff)}})
}
