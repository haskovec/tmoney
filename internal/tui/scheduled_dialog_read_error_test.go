package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/types"
)

// The scheduled dialog loaders read the categories with the accounts and the
// payees, and a failed read is an errMsg. Before, the dialog opened with an
// empty Category list when the read failed, and Save on an edit cleared the
// category of the schedule.
func TestScheduledDialogLoaders_CategoryReadErrorIsReported(t *testing.T) {
	env := newPaycheckEditEnv(t)
	a := env.app
	st := scheduled.NewTransactionWithAmount(env.checking.ID, scheduled.FrequencyMonthly,
		types.Today(), types.MustNewMoney("-42.00"))
	if err := env.schedSvc.Create(st); err != nil {
		t.Fatalf("create schedule: %v", err)
	}
	a.Update(a.loadScheduledViewData()())
	a.services.Category = a.services.Category.InTx(dbtest.Closed(t))

	for _, tc := range []struct {
		name string
		load func() tea.Cmd
	}{
		{"new", a.loadNewScheduledDialogData},
		{"edit", a.loadEditScheduledDialogData},
		{"new transfer", a.loadNewScheduledTransferDialogData},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := tc.load()
			if cmd == nil {
				t.Fatal("loader returned no command")
			}
			msg := cmd()
			e, ok := msg.(errMsg)
			if !ok {
				t.Fatalf("loader message = %T, want errMsg", msg)
			}
			if !strings.Contains(e.err.Error(), dbtest.ClosedMessage) {
				t.Errorf("errMsg = %v, want the cause %q", e.err, dbtest.ClosedMessage)
			}
		})
	}
}
