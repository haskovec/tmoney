package tui

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/tui/sidebar"
	"github.com/haskovec/tmoney/internal/tui/widget"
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
	if err := env.schedSvc.Create(t.Context(), st); err != nil {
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

// The Value Adjustment refresh uses the categories that the loader read. Before,
// it read them again in Update on each account change. When that read failed,
// it kept Value Adjustment selected on a non-asset account.
func TestRefreshSchedCategoryOptions_UsesTheLoadedCategories(t *testing.T) {
	database := dbtest.New(t)
	catSvc := category.NewService(category.NewRepository(database), database)
	if _, err := catSvc.EnsureValueAdjustmentCategory(t.Context()); err != nil {
		t.Fatalf("EnsureValueAdjustmentCategory: %v", err)
	}
	cats, err := catSvc.List(t.Context())
	if err != nil {
		t.Fatalf("list categories: %v", err)
	}
	house := &account.Account{ID: types.NewID(), Name: "House", Type: account.TypeAsset, Active: true}
	checking := &account.Account{ID: types.NewID(), Name: "Checking", Type: account.TypeChecking, Active: true}

	a := &App{
		currentView: ViewScheduled,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
		// Each read of the categories after the dialog opens fails.
		services: app.Services{Category: catSvc.InTx(dbtest.Closed(t))},
	}
	a.Update(scheduledDialogDataMsg{data: &scheduledDialogData{
		mode:       scheduledDialogModeNew,
		accounts:   []*account.Account{house, checking},
		categories: cats,
	}})
	if a.sched.dlg == nil {
		t.Fatal("scheduled dialog should be open")
	}
	fields := a.sched.dlg.Fields()

	// House (an asset) is selected, so Value Adjustment is offered. Pick it,
	// then change the account to Checking.
	vaIdx := slices.Index(a.sched.categoryOptions, category.ValueAdjustmentCategoryName)
	if vaIdx < 0 {
		t.Fatalf("Value Adjustment should be offered for an asset account: %v", a.sched.categoryOptions)
	}
	fields[schedFieldCategory].SelectIndex(vaIdx)
	checkingIdx := slices.Index(fields[schedFieldAccount].Options, "Checking")
	if checkingIdx < 0 {
		t.Fatalf("Checking is not an account option: %v", fields[schedFieldAccount].Options)
	}
	fields[schedFieldAccount].SelectIndex(checkingIdx)

	// A click on Save sees the new account first here. It drops the category
	// and says so, and an error of a save before does not stay beside that.
	fields[schedFieldAmount].Error = "an old error"
	a.sched.dlg.SetErrorMsg("an old error")
	if _, cmd := a.scheduledDialogAction(dialog.DialogActionSubmit); cmd != nil {
		t.Error("Save ran with a category that the account cannot have")
	}
	if fields[schedFieldCategory].Error == "" {
		t.Error("Save does not say that it dropped Value Adjustment")
	}
	if fields[schedFieldAmount].Error != "" || a.sched.dlg.ErrorMsg() != "" {
		t.Errorf("the old errors stay: %q, %q", fields[schedFieldAmount].Error, a.sched.dlg.ErrorMsg())
	}
	if slices.Contains(a.sched.categoryOptions, category.ValueAdjustmentCategoryName) {
		t.Errorf("Value Adjustment is still offered for a non-asset account: %v", a.sched.categoryOptions)
	}
	if got := fields[schedFieldCategory].SelectedOption(); got == category.ValueAdjustmentCategoryName {
		t.Error("Value Adjustment must not stay selected for a non-asset account")
	}
}
