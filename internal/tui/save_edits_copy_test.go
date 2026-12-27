package tui

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/config"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/imexport"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/types"
)

// HIGH-37: a tea.Cmd runs on a goroutine of its own, and the Update loop and
// View read the model on another. A command that wrote to a struct that the
// model holds raced with them, and when its save failed, the model kept the
// values that were never saved. These tests run each such command while this
// goroutine reads what the model holds; under -race a write by the command
// fails them. Each test also checks, without -race, that the command left
// what the model holds as it was.

// runCmdWhileReading runs cmd on a goroutine of its own, the way Bubble Tea
// runs a command, and calls read on this goroutine, the way the Update loop
// and View read the model, until cmd returns. It gives cmd's message.
func runCmdWhileReading(cmd tea.Cmd, read func()) tea.Msg {
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	for {
		select {
		case msg := <-done:
			read()
			return msg
		default:
			read()
			runtime.Gosched()
		}
	}
}

// schedEditCopyEnv is an App over a test database, with two accounts and two
// categories for the schedules of the edit-copy tests.
type schedEditCopyEnv struct {
	app               *App
	checking, savings *account.Account
	power, water      *category.Category
}

func newSchedEditCopyEnv(t *testing.T) *schedEditCopyEnv {
	t.Helper()
	a := NewApp(dbtest.New(t), &config.Config{})
	opened := types.NewDate(2024, time.January, 1)
	env := &schedEditCopyEnv{
		app:      a,
		checking: account.NewAccount("Checking", account.TypeChecking, "USD", types.ZeroMoney, opened),
		savings:  account.NewAccount("Savings", account.TypeSavings, "USD", types.ZeroMoney, opened),
		power:    category.NewCategory("Power", category.TypeExpense),
		water:    category.NewCategory("Water", category.TypeExpense),
	}
	for _, acct := range []*account.Account{env.checking, env.savings} {
		if err := a.services.Account.Create(t.Context(), acct); err != nil {
			t.Fatal(err)
		}
	}
	for _, cat := range []*category.Category{env.power, env.water} {
		if err := a.services.Category.Create(t.Context(), cat); err != nil {
			t.Fatal(err)
		}
	}
	return env
}

// seed stores a monthly schedule of the given shape: "single" (one
// category), "split" (two lines) or "transfer" (Checking to Savings).
func (env *schedEditCopyEnv) seed(t *testing.T, shape string) *scheduled.Transaction {
	t.Helper()
	st := scheduled.NewTransaction(env.checking.ID, scheduled.FrequencyMonthly, types.Today().AddDays(10))
	st.SetAmount(types.MustNewMoney("-100.00"))
	st.SetMemo("Before")
	switch shape {
	case "single":
		st.SetCategory(env.power.ID)
	case "split":
		st.Splits = scheduled.SplitCollection{
			scheduled.NewCategorizedSplit(st.ID, env.power.ID, types.MustNewMoney("-60.00")),
			scheduled.NewCategorizedSplit(st.ID, env.water.ID, types.MustNewMoney("-40.00")),
		}
	case "transfer":
		st.SetTransfer(env.savings.ID)
	default:
		t.Fatalf("unknown shape %q", shape)
	}
	if err := env.app.services.Scheduled.Create(t.Context(), st); err != nil {
		t.Fatalf("create %s schedule: %v", shape, err)
	}
	return st
}

// openEdit loads the Scheduled view, puts its cursor on the schedule id and
// opens the Edit dialog on it, as the user does. It gives the schedule that
// the view holds for that row.
func (env *schedEditCopyEnv) openEdit(t *testing.T, id types.ID) *scheduled.Transaction {
	t.Helper()
	a := env.app
	a.currentView = ViewScheduled
	runCmd(t, a, a.loadScheduledViewData(), 1)
	if a.scheduled.data == nil || a.scheduled.table == nil {
		t.Fatal("the Scheduled view did not load")
	}
	row := slices.IndexFunc(a.scheduled.data.allTxns, func(st *scheduled.Transaction) bool { return st.ID == id })
	if row < 0 {
		t.Fatalf("the Scheduled view does not show schedule %v", id)
	}
	a.scheduled.table.SetCursor(row)
	runCmd(t, a, a.loadEditScheduledDialogData(), 1)
	if a.sched.dlg == nil {
		t.Fatal("the Edit dialog did not open")
	}
	return a.scheduled.data.allTxns[row]
}

// TestScheduledEdit_SaveEditsACopy: Save in the Edit dialog of a single-line
// schedule, a multi-line one (through the split editor) and a transfer, with
// a save that works and one that fails. The save leaves the schedule that the
// Scheduled view shows as it was, and a failed save leaves the view's rows as
// they were. A save that works writes the edit, and the reload shows it.
// Before the fix each save wrote the edit into the view's schedule on its own
// goroutine, and a failed save left the view showing the edit.
func TestScheduledEdit_SaveEditsACopy(t *testing.T) {
	for _, shape := range []string{"single", "split", "transfer"} {
		for _, fail := range []bool{false, true} {
			name := shape + "/works"
			if fail {
				name = shape + "/fails"
			}
			t.Run(name, func(t *testing.T) {
				env := newSchedEditCopyEnv(t)
				a := env.app
				id := env.seed(t, shape).ID
				live := env.openEdit(t, id)
				want := live.Clone()
				rows := slices.Clone(a.scheduled.table.Rows())

				// Each edit changes the memo and a value that the view's row
				// shows: the amount, or for the split schedule (whose lines
				// fix its amount) the account.
				fields := a.sched.dlg.Fields()
				switch shape {
				case "single":
					fields[schedFieldAmount].Value = "-120.00"
					fields[schedFieldMemo].Value = "After"
				case "split":
					fields[schedFieldAccount].SelectIndex(slices.Index(a.sched.accountIDs, env.savings.ID))
					fields[schedFieldMemo].Value = "After"
				case "transfer":
					fields[schedXferFieldAmount].Value = "120.00"
					fields[schedXferFieldMemo].Value = "After"
				}
				if fail {
					// The schedule is gone, so the edit command cannot load it.
					if err := a.services.Scheduled.Delete(t.Context(), id); err != nil {
						t.Fatal(err)
					}
				}

				_, cmd := a.scheduledDialogAction(dialog.DialogActionSubmit)
				if shape == "split" {
					if cmd != nil || a.split.editor == nil {
						t.Fatal("Save of a multi-line schedule did not open the split editor")
					}
					_, cmd = a.submitScheduledSplitDialog()
				}
				if cmd == nil {
					t.Fatal("Save gave no command")
				}

				msg := savedReply(runCmdWhileReading(cmd, func() {
					a.buildScheduledTable()
					_ = reflect.DeepEqual(live, want)
				}))
				if !reflect.DeepEqual(live, want) {
					t.Errorf("the save changed the schedule that the view shows:\n got %+v\nwant %+v", live, want)
				}

				if fail {
					if _, ok := msg.(errMsg); !ok {
						t.Fatalf("the save gave %T, want errMsg", msg)
					}
					a.Update(msg)
					a.buildScheduledTable()
					if got := a.scheduled.table.Rows(); !reflect.DeepEqual(got, rows) {
						t.Errorf("a failed save changed the view's rows:\n got %q\nwant %q", got, rows)
					}
					return
				}

				if _, ok := msg.(scheduledDialogSavedMsg); !ok {
					t.Fatalf("the save gave %T (%v), want scheduledDialogSavedMsg", msg, msg)
				}
				saved, err := a.services.Scheduled.GetByID(t.Context(), id)
				if err != nil {
					t.Fatal(err)
				}
				wantAmount, wantAccount := types.MustNewMoney("-120.00"), env.checking.ID
				if shape == "split" {
					wantAmount, wantAccount = types.MustNewMoney("-100.00"), env.savings.ID
				}
				if saved.Memo.String != "After" || !saved.Amount.Money.Equal(wantAmount) || saved.AccountID != wantAccount {
					t.Errorf("saved memo %q, amount %s, account %v; want \"After\", %s, %v",
						saved.Memo.String, saved.Amount.Money, saved.AccountID, wantAmount, wantAccount)
				}
				_, next := a.Update(msg)
				runCmd(t, a, next, 1)
				if got := a.scheduled.table.Rows(); reflect.DeepEqual(got, rows) {
					t.Errorf("the reload does not show the saved edit: rows %q", got)
				}
			})
		}
	}
}

// TestPaycheckEdit_SaveEditsACopy: Save in the paycheck wizard opened by
// "Edit as paycheck" leaves the schedule that it opened on (the row that the
// Scheduled view shows) as it was, for a save that works and one that fails.
// Before the fix the save wrote the edit into that schedule on its own
// goroutine.
func TestPaycheckEdit_SaveEditsACopy(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "works"
		if fail {
			name = "fails"
		}
		t.Run(name, func(t *testing.T) {
			env := newPaycheckEditEnv(t)
			live := env.seed(t)
			want := live.Clone()
			w := env.openEditor(live)
			w.memoField.Value = "After"
			if fail {
				if err := env.schedSvc.Delete(t.Context(), live.ID); err != nil {
					t.Fatal(err)
				}
			}

			_, cmd := env.app.paycheckWizardAction(dialog.DialogActionSubmit)
			if cmd == nil {
				t.Fatal("Save gave no command")
			}
			msg := savedReply(runCmdWhileReading(cmd, func() { _ = reflect.DeepEqual(live, want) }))
			if !reflect.DeepEqual(live, want) {
				t.Errorf("the save changed the schedule that the view shows:\n got %+v\nwant %+v", live, want)
			}

			if fail {
				if _, ok := msg.(errMsg); !ok {
					t.Fatalf("the save gave %T, want errMsg", msg)
				}
				return
			}
			if _, ok := msg.(scheduledDialogSavedMsg); !ok {
				t.Fatalf("the save gave %T (%v), want scheduledDialogSavedMsg", msg, msg)
			}
			if got := env.only(t); got.Memo.String != "After" {
				t.Errorf("saved memo = %q, want \"After\"", got.Memo.String)
			}
		})
	}
}

// TestLoanEdit_SaveEditsACopy: Save in the loan wizard opened by "Edit as
// loan" leaves the schedule that it opened on (the row that the Scheduled
// view shows) as it was, for a save that works and one that fails. Before
// the fix the save wrote the new month-one lines into that schedule on its
// own goroutine.
func TestLoanEdit_SaveEditsACopy(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "works"
		if fail {
			name = "fails"
		}
		t.Run(name, func(t *testing.T) {
			env := newLoanWizardEnv(t)
			env.set(loanFieldName, "Mortgage")
			env.set(loanFieldCurrentBalance, "380000")
			env.set(loanFieldAPR, "6.5")
			env.set(loanFieldPayment, "2401.86")
			env.set(loanFieldNextPaymentDate, loanFirstPayment(1))
			env.selectOption(t, loanFieldFromAccount, "Checking")
			if _, ok := env.submit(t).(loanWizardSavedMsg); !ok {
				t.Fatal("the loan was not created")
			}

			live := env.findLoanSchedule(t)
			want := live.Clone()
			loanAcct, err := env.accountSvc.GetByName(t.Context(), "Mortgage")
			if err != nil {
				t.Fatal(err)
			}
			owed, err := env.accountSvc.BalanceAsOf(t.Context(), loanAcct.ID, live.NextDate)
			if err != nil {
				t.Fatal(err)
			}
			accounts, err := env.accountSvc.List(t.Context(), true)
			if err != nil {
				t.Fatal(err)
			}
			cats, err := env.categorySvc.List(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			env.app.loan = newLoanSurface(buildEditLoanWizard(accounts, cats, live, owed.Neg()))
			env.set(loanFieldAPR, "7")
			env.set(loanFieldPayment, "2500")
			if fail {
				if err := env.schedSvc.Delete(t.Context(), live.ID); err != nil {
					t.Fatal(err)
				}
			}

			env.app.loan.refreshDerived()
			_, cmd := env.app.loanWizardAction(dialog.DialogActionSubmit)
			if cmd == nil {
				t.Fatal("Save gave no command")
			}
			msg := savedReply(runCmdWhileReading(cmd, func() { _ = reflect.DeepEqual(live, want) }))
			if !reflect.DeepEqual(live, want) {
				t.Errorf("the save changed the schedule that the view shows:\n got %+v\nwant %+v", live, want)
			}

			if fail {
				if _, ok := msg.(errMsg); !ok {
					t.Fatalf("the save gave %T, want errMsg", msg)
				}
				return
			}
			if _, ok := msg.(loanWizardSavedMsg); !ok {
				t.Fatalf("the save gave %T (%v), want loanWizardSavedMsg", msg, msg)
			}
			saved, err := env.schedSvc.GetByID(t.Context(), live.ID)
			if err != nil {
				t.Fatal(err)
			}
			if reflect.DeepEqual(saved.Splits, want.Splits) {
				t.Error("the save did not write new month-one lines")
			}
		})
	}
}

// importCopyEnv is an App over a test database with one account and the
// import dialog open at its options step on that account.
func importCopyEnv(t *testing.T) *App {
	t.Helper()
	a := NewApp(dbtest.New(t), &config.Config{})
	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.ZeroMoney, types.NewDate(2024, time.January, 1))
	if err := a.services.Account.Create(t.Context(), acct); err != nil {
		t.Fatal(err)
	}
	a.Update(importDialogOpenMsg{accounts: []*account.Account{acct}, defaultAccountID: acct.ID, fileOf: a.fileOfOpen()})
	if a.importer.dlg == nil || a.importer.state == nil {
		t.Fatal("the import dialog did not open")
	}
	return a
}

// importCopyFile writes csv to a file in a new temporary folder and gives its
// path.
func importCopyFile(t *testing.T, csv string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bank.csv")
	if err := os.WriteFile(path, []byte(csv), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestImportPreview_WorksOnACopy: the options step stays on screen while its
// preview runs, so the user can press Enter again. Two previews of the step
// run at once, while the Update loop takes more Enters. No preview changes
// the step's state, so a preview that fails leaves the step as it was. The
// confirm step gets the format that the preview detected. Before the fix
// each preview read the step's state and wrote the detected format into it
// on its own goroutine, and the Enter wrote the state on the Update loop.
func TestImportPreview_WorksOnACopy(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "works"
		if fail {
			name = "fails"
		}
		t.Run(name, func(t *testing.T) {
			a := importCopyEnv(t)
			path := importCopyFile(t, "Date,Amount,Payee\n2024-03-01,-5.00,Fourth Coffee\n")
			if fail {
				path = filepath.Join(filepath.Dir(path), "missing.csv")
			}
			a.importer.dlg.Fields()[0].Value = path // Format stays Auto-detect
			live := a.importer.state
			want := *live

			_, first := a.submitImportDialog()
			_, second := a.submitImportDialog()
			if first == nil || second == nil {
				t.Fatal("Enter on the options step gave no preview")
			}
			secondMsg := make(chan tea.Msg, 1)
			go func() { secondMsg <- second() }()
			msg := runCmdWhileReading(first, func() {
				_, _ = a.submitImportDialog()
				_ = reflect.DeepEqual(*live, want)
			})
			msgs := []tea.Msg{msg, <-secondMsg}
			if !reflect.DeepEqual(*live, want) {
				t.Errorf("the preview changed the options step's state:\n got %+v\nwant %+v", *live, want)
			}

			for _, msg := range msgs {
				if fail {
					if _, ok := msg.(errMsg); !ok {
						t.Fatalf("the preview gave %T, want errMsg", msg)
					}
					continue
				}
				previewed, ok := msg.(importPreviewedMsg)
				if !ok {
					t.Fatalf("the preview gave %T (%v), want importPreviewedMsg", msg, msg)
				}
				if previewed.state == live {
					t.Fatal("the preview gave back the options step's own state")
				}
			}
			if fail {
				a.Update(msgs[0])
				if a.importer.state != live || a.importer.state.step != importStepOptions {
					t.Error("a failed preview left the options step")
				}
				if got := a.importer.dlg.Fields()[0].Value; got != path {
					t.Errorf("File field = %q after a failed preview, want %q", got, path)
				}
				return
			}
			// Only the newest preview opens the next step.
			_, newest := a.submitImportDialog()
			a.Update(newest())
			if a.importer.state.step != importStepConfirm || a.importer.state.format != imexport.FormatCSV {
				t.Errorf("confirm step = %v with format %q, want the confirm step with %q",
					a.importer.state.step, a.importer.state.format, imexport.FormatCSV)
			}
		})
	}
}

// TestImportSourcePicker_WorksOnACopy: Continue on the source picker of a
// file with two accounts runs the preview of the picked one. The preview
// does not change the picker's state, and the confirm step gets the pick.
// Before the fix Continue wrote the pick into the picker's state before the
// preview ran, so a preview that failed kept it there.
func TestImportSourcePicker_WorksOnACopy(t *testing.T) {
	a := importCopyEnv(t)
	path := importCopyFile(t, "Date,Amount,Payee,Account\n"+
		"2024-03-01,-5.00,Fourth Coffee,Card A\n"+
		"2024-03-02,-6.00,Fourth Coffee,Card B\n")
	a.importer.dlg.Fields()[0].Value = path
	_, cmd := a.submitImportDialog()
	runCmd(t, a, cmd, 1)
	if a.importer.state == nil || a.importer.state.step != importStepSourcePicker {
		t.Fatal("a file with two accounts did not open the source picker")
	}
	live := a.importer.state
	want := *live

	_, cmd = a.submitImportDialog()
	if cmd == nil {
		t.Fatal("Continue gave no preview")
	}
	msg := runCmdWhileReading(cmd, func() { _ = reflect.DeepEqual(*live, want) })
	if !reflect.DeepEqual(*live, want) {
		t.Errorf("the preview changed the picker's state:\n got %+v\nwant %+v", *live, want)
	}
	previewed, ok := msg.(importPreviewedMsg)
	if !ok {
		t.Fatalf("the preview gave %T (%v), want importPreviewedMsg", msg, msg)
	}
	a.Update(previewed)
	if got := a.importer.state; got.step != importStepConfirm || got.sourceAccount != want.sourceOptions[0] {
		t.Errorf("confirm step = %v for source %q, want the confirm step for %q", got.step, got.sourceAccount, want.sourceOptions[0])
	}
}
