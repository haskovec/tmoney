package tui

import (
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/tui/sidebar"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// These tests cover a void or a delete of the counterpart of a split's
// transfer line, from the register that holds the counterpart. Both verbs
// refuse such a row (transfer.Service with SplitLineError), but the registers
// first asked "Both sides will be voided/removed" and showed the refusal only
// after the user said yes. The registers now refuse before they ask, and name
// the parent.

// splitLineEnv is a paycheck in Checking with a transfer line to Savings and
// one to an IRA, and a whole transfer from Checking to each of them, on real
// services.
type splitLineEnv struct {
	app      *App
	svc      *app.Services
	savings  *account.Account
	ira      *account.Account
	parentID types.ID
	// lineTransferIDs are the transfer_ids of the two transfer lines.
	lineTransferIDs map[types.ID]bool
}

// splitLineRefusalText is the notice for the env's paycheck.
func splitLineRefusalText(verb string) string {
	return "Line of a split in Checking on 03/13/26: " + verb + " that transaction or edit its splits"
}

func newSplitLineEnv(t *testing.T) *splitLineEnv {
	t.Helper()
	database := dbtest.New(t)
	svc := app.NewServices(database)

	mk := func(name string, at account.Type) *account.Account {
		a := account.NewAccount(name, at, "USD", types.MustNewMoney("1000.00"), types.NewDate(2020, time.January, 1))
		if err := svc.Account.Create(t.Context(), a); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		return a
	}
	checking := mk("Checking", account.TypeChecking)
	savings := mk("Savings", account.TypeSavings)
	ira := mk("Rollover IRA", account.TypeInvestment)

	salary := category.NewCategory("Salary", category.TypeIncome)
	if err := svc.Category.Create(t.Context(), salary); err != nil {
		t.Fatalf("create category: %v", err)
	}

	line := func(parentID, target types.ID, amount string) *transaction.Split {
		return &transaction.Split{
			BaseModel:         types.NewBaseModel(),
			TransactionID:     parentID,
			CategoryID:        types.NilID,
			Amount:            types.MustNewMoney(amount),
			TransferAccountID: types.NullableID{ID: target, Valid: true},
		}
	}
	parent := transaction.NewTransaction(checking.ID, types.NewDate(2026, time.March, 13), types.MustNewMoney("700.00"))
	if err := svc.Transaction.CreateWithSplits(t.Context(), parent, []*transaction.Split{
		transaction.NewSplit(parent.ID, salary.ID, types.MustNewMoney("1000.00")),
		line(parent.ID, savings.ID, "-100.00"),
		line(parent.ID, ira.ID, "-200.00"),
	}); err != nil {
		t.Fatalf("CreateWithSplits: %v", err)
	}
	splits, err := svc.Transaction.GetSplits(t.Context(), parent.ID)
	if err != nil {
		t.Fatalf("GetSplits: %v", err)
	}
	lines := map[types.ID]bool{}
	for _, s := range splits {
		if s.TransferID.Valid {
			lines[s.TransferID.ID] = true
		}
	}

	for _, to := range []*account.Account{savings, ira} {
		if _, err := svc.Transfer.Create(t.Context(), transfer.Spec{
			FromAccountID: checking.ID,
			ToAccountID:   to.ID,
			Date:          types.NewDate(2026, time.March, 14),
			Amount:        types.MustNewMoney("50.00"),
		}); err != nil {
			t.Fatalf("create transfer to %s: %v", to.Name, err)
		}
	}

	a := &App{
		db:          database,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
		services:    *svc,
		undoManager: undo.NewManager(),
	}
	// A fresh sidebar starts focused and takes every key; a user who presses
	// a key on a row has the table focused.
	a.sidebar.SetFocused(false)

	return &splitLineEnv{app: a, svc: svc, savings: savings, ira: ira, parentID: parent.ID, lineTransferIDs: lines}
}

// assertRefusedBeforeAsking checks that the last key opened no dialog and
// left one notice, the refusal for verb.
func assertRefusedBeforeAsking(t *testing.T, a *App, verb string) {
	t.Helper()
	if a.confirm.dlg != nil {
		t.Errorf("a confirmation opened (%q); the %s should be refused before it asks", a.confirm.dlg.Message(), verb)
	}
	notes := a.statusbar.Notifications()
	if len(notes) != 1 {
		t.Fatalf("got %d notifications, want 1: %v", len(notes), notes)
	}
	if want := splitLineRefusalText(verb); notes[0].Text != want {
		t.Errorf("notification = %q, want %q", notes[0].Text, want)
	}
}

func TestRegister_SplitLineCounterpart_RefusedBeforeAsking(t *testing.T) {
	env := newSplitLineEnv(t)
	a := env.app
	a.currentView = ViewRegister

	msg := a.loadRegisterData(env.savings.ID)()
	loaded, ok := msg.(registerLoadedMsg)
	if !ok {
		t.Fatalf("loadRegisterData returned %T: %v", msg, msg)
	}
	a.register.data = loaded.data
	a.buildRegisterTable()
	a.register.table.SetFocused(true)

	// Find the counterpart and the whole transfer's leg.
	lineRow, wholeRow := -1, -1
	for i, txn := range a.register.shown {
		switch {
		case txn.TransferID.Valid && env.lineTransferIDs[txn.TransferID.ID]:
			lineRow = i
		case txn.TransferID.Valid:
			wholeRow = i
		}
	}
	if lineRow < 0 || wholeRow < 0 {
		t.Fatalf("register rows: counterpart at %d, whole transfer at %d; want both", lineRow, wholeRow)
	}

	for _, tc := range []struct {
		verb string
		show func() (tea.Model, tea.Cmd)
	}{
		{"void", a.showVoidConfirmation},
		{"delete", a.showDeleteConfirmation},
	} {
		t.Run(tc.verb, func(t *testing.T) {
			a.confirm.dlg, a.confirm.action = nil, nil
			a.statusbar = widget.NewStatusBar()
			a.register.table.SetCursor(lineRow)
			if _, cmd := tc.show(); cmd != nil {
				t.Errorf("the refused %s returned a command", tc.verb)
			}
			assertRefusedBeforeAsking(t, a, tc.verb)

			// A whole transfer in the same register still asks.
			a.confirm.dlg, a.confirm.action = nil, nil
			a.register.table.SetCursor(wholeRow)
			_, _ = tc.show()
			if a.confirm.dlg == nil {
				t.Errorf("the %s of a whole transfer opened no confirmation", tc.verb)
			}
		})
	}
}

func TestInvestmentRegister_SplitLineCounterpart_DeleteRefusedBeforeAsking(t *testing.T) {
	env := newSplitLineEnv(t)
	a := env.app
	a.currentView = ViewInvestmentRegister

	msg := a.investmentRegister.load(a.investmentRegisterDeps(), env.ira.ID)()
	loaded, ok := msg.(investmentRegisterLoadedMsg)
	if !ok {
		t.Fatalf("load returned %T: %v", msg, msg)
	}
	a.investmentRegister.data = loaded.data
	a.investmentRegister.buildTable(a.styles)
	a.investmentRegister.table.SetFocused(true)

	lineRow, wholeRow := -1, -1
	for i, txn := range a.investmentRegister.visibleTransactions() {
		switch {
		case txn.TransferID.Valid && env.lineTransferIDs[txn.TransferID.ID]:
			lineRow = i
		case txn.TransferID.Valid:
			wholeRow = i
		}
	}
	if lineRow < 0 || wholeRow < 0 {
		t.Fatalf("register rows: counterpart at %d, whole transfer at %d; want both", lineRow, wholeRow)
	}

	a.investmentRegister.table.SetCursor(lineRow)
	if _, cmd := a.handleInvestmentRegisterKeys(tea.KeyPressMsg{Code: 'd', Text: "d"}); cmd != nil {
		t.Error("the refused delete returned a command")
	}
	assertRefusedBeforeAsking(t, a, "delete")

	// A whole transfer in the same register still asks.
	a.investmentRegister.table.SetCursor(wholeRow)
	_, _ = a.handleInvestmentRegisterKeys(tea.KeyPressMsg{Code: 'd', Text: "d"})
	if a.confirm.dlg == nil {
		t.Error("the delete of a whole transfer opened no confirmation")
	}
}
