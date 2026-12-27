package tui

import (
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/tui/sidebar"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// TestTransferEdit_StatusIsTheOpenedLegs opens the transfer edit dialog from
// each leg of a transfer cleared on one side only. The Status field shows the
// status of the leg it was opened from, and a save writes the field to that
// leg only: the other leg keeps its status, whether the field changed or not.
//
// The dialog used to show the From leg's status and write it to both legs, so
// editing the memo from the To side's register cleared that side, and
// un-clearing your own side from the To register did nothing to it.
func TestTransferEdit_StatusIsTheOpenedLegs(t *testing.T) {
	svc := app.NewServices(dbtest.New(t))
	mk := func(name string, at account.Type) *account.Account {
		a := account.NewAccount(name, at, "USD", types.MustNewMoney("1000.00"), types.NewDate(2019, time.January, 1))
		if err := svc.Account.Create(t.Context(), a); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		return a
	}
	checking := mk("Checking", account.TypeChecking)
	savings := mk("Savings", account.TypeSavings)

	for _, opened := range []string{"from", "to"} {
		for _, toggle := range []bool{false, true} {
			name := opened + "/keep"
			if toggle {
				name = opened + "/toggle"
			}
			t.Run(name, func(t *testing.T) {
				// Half cleared: the From side cleared, the To side not.
				res, err := svc.Transfer.Create(t.Context(), transfer.Spec{
					FromAccountID: checking.ID, ToAccountID: savings.ID,
					Date: types.NewDate(2020, time.January, 15), Amount: types.MustNewMoney("90.00"),
				})
				if err != nil {
					t.Fatalf("setup: Create: %v", err)
				}
				if _, err := svc.Transfer.SetLegStatus(t.Context(), res.From.RowID, transaction.StatusCleared); err != nil {
					t.Fatalf("setup: SetLegStatus: %v", err)
				}
				wantFrom, wantTo := transaction.StatusCleared, transaction.StatusUncleared

				leg, register := res.From.RowID, checking
				if opened == "to" {
					leg, register = res.To.RowID, savings
				}
				a := &App{
					currentView: ViewRegister,
					keys:        defaultKeyMap(),
					menubar:     widget.NewMenuBar(),
					statusbar:   widget.NewStatusBar(),
					sidebar:     sidebar.New(),
					services:    *svc,
					undoManager: undo.NewManager(),
					register:    registerViewState{data: &registerData{account: register}},
				}

				msg, ok := a.transfer.openForEdit(a.transferDeps(), leg)().(transferDialogDataMsg)
				if !ok {
					t.Fatal("openForEdit did not load the dialog data")
				}
				a.transfer.applyData(msg.data, register.ID, types.Today())
				if a.transfer.dlg == nil {
					t.Fatal("the edit dialog was not built")
				}
				statusIdx := 3
				if editTransferIncludesCategory(a.transfer.data) {
					statusIdx = 4
				}
				status := a.transfer.dlg.Fields()[statusIdx]

				// Uncleared(0), Cleared(1): the opened leg's own status.
				shown := 0
				if opened == "from" {
					shown = 1
				}
				if status.SelectedIndex != shown {
					t.Errorf("Status field = %d, want %d (the %s leg's status)", status.SelectedIndex, shown, opened)
				}

				if toggle {
					status.SelectedIndex = 1 - status.SelectedIndex
					if opened == "from" {
						wantFrom = transaction.StatusUncleared
					} else {
						wantTo = transaction.StatusCleared
					}
				}
				cmd := a.transfer.submit(a.transferDeps(), register.ID)
				if cmd == nil {
					t.Fatal("submit refused the dialog")
				}
				if e, isErr := savedReply(cmd()).(errMsg); isErr {
					t.Fatalf("save failed: %v", e.err)
				}

				got, err := svc.Transfer.Get(t.Context(), res.TransferID)
				if err != nil {
					t.Fatalf("Get: %v", err)
				}
				if got.From.Status != wantFrom || got.To.Status != wantTo {
					t.Errorf("legs = %s/%s, want %s/%s", got.From.Status, got.To.Status, wantFrom, wantTo)
				}
			})
		}
	}
}
