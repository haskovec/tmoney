package undo_test

import (
	"cmp"
	"fmt"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// TestEditTransferCommand_LegStatus_Property runs a transfer edit through a
// Manager for the four shapes, each pair of live leg statuses, and each pair
// of statuses the edit asks for ("" keeps that leg's status). The edit sets
// each leg as asked; Undo gives back the transfer as it was, each leg with its
// own status; Redo gives back the edited transfer.
//
// The two sides of a transfer clear on their own. The edit and its undo used
// to write one status, the From leg's, to both legs, so an edit or its undo
// cleared or un-cleared the To side.
func TestEditTransferCommand_LegStatus_Property(t *testing.T) {
	t.Parallel()
	shapes := []struct {
		name             string
		fromType, toType account.Type
	}{
		{"reg→reg", account.TypeChecking, account.TypeSavings},
		{"inv→reg", account.TypeInvestment, account.TypeChecking},
		{"reg→inv", account.TypeChecking, account.TypeInvestment},
		{"inv→inv", account.TypeInvestment, account.TypeInvestment},
	}
	live := []transaction.Status{transaction.StatusUncleared, transaction.StatusCleared}
	asked := []transaction.Status{"", transaction.StatusUncleared, transaction.StatusCleared}

	for _, sh := range shapes {
		// Each shape has a database of its own, so the shapes run at the
		// same time. The cases of one shape share it and run in turn.
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			env := createTestEnv(t)
			from := createTestAccountOfType(t, env.accountRepo, "From "+sh.name, sh.fromType)
			to := createTestAccountOfType(t, env.accountRepo, "To "+sh.name, sh.toType)
			for _, fromStatus := range live {
				for _, toStatus := range live {
					for _, askFrom := range asked {
						for _, askTo := range asked {
							name := fmt.Sprintf("%s+%s/ask %q+%q", fromStatus, toStatus, askFrom, askTo)
							t.Run(name, func(t *testing.T) {
								res, err := env.transferSvc.Create(t.Context(), transfer.Spec{
									FromAccountID: from.ID, ToAccountID: to.ID,
									Date: types.Today(), Amount: types.MustNewMoney("60.00"), Memo: "before",
								})
								if err != nil {
									t.Fatalf("setup: Create: %v", err)
								}
								setLeg(t, env, res.From.RowID, fromStatus)
								setLeg(t, env, res.To.RowID, toStatus)
								before := legsOf(t, env, res.TransferID)

								mgr := undo.NewManager()
								cmd := undo.NewEditTransferCommand(env.transferSvc, res.TransferID, transfer.Edit{
									Date: types.Today(), Amount: types.MustNewMoney("75.00"), Memo: "after",
									FromStatus: askFrom, ToStatus: askTo,
								})
								if err := mgr.Execute(t.Context(), cmd); err != nil {
									t.Fatalf("Execute: %v", err)
								}
								edited, err := env.transferSvc.Get(t.Context(), res.TransferID)
								if err != nil {
									t.Fatalf("Get after edit: %v", err)
								}
								if got, want := edited.From.Status, cmp.Or(askFrom, fromStatus); got != want {
									t.Errorf("From leg status after edit = %q, want %q", got, want)
								}
								if got, want := edited.To.Status, cmp.Or(askTo, toStatus); got != want {
									t.Errorf("To leg status after edit = %q, want %q", got, want)
								}
								after := renderLegs(edited)

								if _, err := mgr.Undo(t.Context()); err != nil {
									t.Fatalf("Undo: %v", err)
								}
								if got := legsOf(t, env, res.TransferID); got != before {
									t.Errorf("Undo did not give back the transfer:\nwant %s\n got %s", before, got)
								}

								if _, err := mgr.Redo(t.Context()); err != nil {
									t.Fatalf("Redo: %v", err)
								}
								if got := legsOf(t, env, res.TransferID); got != after {
									t.Errorf("Redo did not give back the edit:\nwant %s\n got %s", after, got)
								}
							})
						}
					}
				}
			}
		})
	}
}

// setLeg sets one leg's status, as the register's cleared toggle does.
func setLeg(t *testing.T, env *testEnv, rowID types.ID, status transaction.Status) {
	t.Helper()
	if _, err := env.transferSvc.SetLegStatus(t.Context(), rowID, status); err != nil {
		t.Fatalf("setup: SetLegStatus(%s, %s): %v", rowID, status, err)
	}
}

// legsOf reads a transfer and renders both its legs.
func legsOf(t *testing.T, env *testEnv, transferID types.ID) string {
	t.Helper()
	tr, err := env.transferSvc.Get(t.Context(), transferID)
	if err != nil {
		t.Fatalf("Get(%s): %v", transferID, err)
	}
	return renderLegs(tr)
}

func renderLegs(tr *transfer.Transfer) string {
	var b strings.Builder
	for _, leg := range tr.Legs() {
		fmt.Fprintf(&b, "[%s %s %s %s %q %s %v] ",
			leg.RowID, leg.AccountID, leg.Date, leg.Amount.String(), leg.Memo, leg.Status, leg.CategoryID)
	}
	return b.String()
}
