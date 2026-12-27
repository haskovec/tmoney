package tui

import (
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/types"
)

// semiForm drives one of the three forms that edit the days of a semimonthly
// schedule, through one set of verbs.
type semiForm struct {
	name string
	// open opens the form on the only schedule of env.
	open func(t *testing.T, env *closedSchedEnv)
	// pick selects a frequency, as the keys do.
	pick func(env *closedSchedEnv, f scheduled.Frequency)
	days func(env *closedSchedEnv) (first, second *dialog.Field)
	// save presses Save and reports whether the form closed.
	save func(t *testing.T, env *closedSchedEnv) bool
	// hasError reports whether the form shows an error on either day.
	hasError func(env *closedSchedEnv) bool
	seed     func(t *testing.T, env *closedSchedEnv) *scheduled.Transaction
}

func semiForms() []semiForm {
	dialogForm := func(name string, frequency, first, second int, seed func(*testing.T, *closedSchedEnv) *scheduled.Transaction) semiForm {
		days := func(env *closedSchedEnv) (*dialog.Field, *dialog.Field) {
			fields := env.app.sched.dlg.Fields()
			return fields[first], fields[second]
		}
		return semiForm{
			name: name,
			open: func(t *testing.T, env *closedSchedEnv) { env.openEdit(t) },
			pick: func(env *closedSchedEnv, f scheduled.Frequency) {
				env.app.sched.dlg.Fields()[frequency].SelectedIndex = frequencyToIndex(f)
				env.app.scheduledDialogAction(dialog.DialogActionNone)
			},
			days: days,
			save: func(t *testing.T, env *closedSchedEnv) bool {
				env.submit(t)
				return !env.app.sched.IsVisible()
			},
			hasError: func(env *closedSchedEnv) bool {
				f, s := days(env)
				return f.Error != "" || s.Error != ""
			},
			seed: seed,
		}
	}
	plain := func(t *testing.T, env *closedSchedEnv) *scheduled.Transaction {
		return scheduled.NewTransactionWithAmount(env.checking.ID, scheduled.FrequencyMonthly, types.Today(), types.MustNewMoney("-42.00"))
	}
	return []semiForm{
		dialogForm("plain", schedFieldFrequency, schedFieldFirstDay, schedFieldSecondDay, plain),
		dialogForm("transfer", schedXferFieldFrequency, schedXferFieldFirstDay, schedXferFieldSecondDay,
			func(t *testing.T, env *closedSchedEnv) *scheduled.Transaction {
				st := plain(t, env)
				st.SetTransfer(env.oldBank.ID)
				return st
			}),
		// The split editor saves this one: its lines come with the form.
		func() semiForm {
			f := dialogForm("split lines", schedFieldFrequency, schedFieldFirstDay, schedFieldSecondDay, paycheckSeed)
			f.save = func(t *testing.T, env *closedSchedEnv) bool {
				env.submit(t)
				if env.app.sched.IsVisible() {
					return false
				}
				_, cmd := env.app.submitScheduledSplitDialog()
				if cmd == nil {
					t.Fatal("the split editor gave no save")
				}
				env.run(t, cmd)
				return true
			}
			return f
		}(),
		{
			name: "paycheck",
			open: func(t *testing.T, env *closedSchedEnv) { env.openEditor(env.only(t)) },
			pick: func(env *closedSchedEnv, f scheduled.Frequency) {
				for i, opt := range paycheckFrequencyOptions {
					if opt.frequency == f && (f != scheduled.FrequencySemiMonthly || opt.otherDays) {
						env.app.paycheck.wizard.Frequency().SelectedIndex = i
					}
				}
			},
			days: func(env *closedSchedEnv) (*dialog.Field, *dialog.Field) {
				w := env.app.paycheck.wizard
				return w.firstDayField, w.secondDayField
			},
			save: func(t *testing.T, env *closedSchedEnv) bool {
				if _, cmd := env.app.paycheckWizardAction(dialog.DialogActionSubmit); cmd != nil {
					env.run(t, cmd)
				}
				return !env.app.paycheck.IsVisible()
			},
			hasError: func(env *closedSchedEnv) bool {
				w := env.app.paycheck.wizard
				return strings.HasPrefix(w.errorMsg, firstDayLabel+": ") || strings.HasPrefix(w.errorMsg, secondDayLabel+": ")
			},
			seed: paycheckSeed,
		},
	}
}

func paycheckSeed(t *testing.T, env *closedSchedEnv) *scheduled.Transaction {
	st := scheduled.NewTransactionWithAmount(env.checking.ID, scheduled.FrequencyMonthly, types.Today(), types.MustNewMoney("5000.00"))
	st.Splits = scheduled.SplitCollection{tagged(t, PaycheckEarnings, env.categoryID(t, "Income > Salary"), "5000.00")}
	return st
}

// run runs a save command and hands its reply to the app, and fails the test
// when the save fails.
func (env *closedSchedEnv) run(t *testing.T, cmd tea.Cmd) {
	t.Helper()
	msg := cmd()
	if e, ok := savedReply(msg).(errMsg); ok {
		t.Fatalf("save failed: %v", e.err)
	}
	env.app.Update(msg)
}

// storedDays is what a schedule stores of its frequency and days; 0 is no day.
type storedDays struct {
	frequency     scheduled.Frequency
	first, second int
}

func storedDaysOf(st *scheduled.Transaction) storedDays {
	return storedDays{st.Frequency, int(st.DayOfMonth.Int64), int(st.SecondaryDayOfMonth.Int64)}
}

func (d storedDays) onto(st *scheduled.Transaction) {
	st.SetFrequency(d.frequency)
	if d.first != 0 {
		st.SetDayOfMonth(d.first)
	}
	if d.second != 0 {
		st.SetSecondaryDayOfMonth(d.second)
	}
}

func dayText(day int) string {
	if day == 0 {
		return ""
	}
	return strconv.Itoa(day)
}

// TestSemiMonthlyDays_EditForms_Property edits random schedules, old rows that
// a save refuses today included, through each form: the fields open with the
// days of the row, and a model gives what Save stores or that it is refused
// with an error on a day. A refused save writes nothing. Undo and redo of a
// saved one give the days back.
func TestSemiMonthlyDays_EditForms_Property(t *testing.T) {
	semi := scheduled.FrequencySemiMonthly
	stored := []storedDays{
		{semi, 0, 0}, {semi, 15, 0}, {semi, 0, 15}, {semi, 15, 15}, {semi, 5, 20}, {semi, 1, 15},
		{semi, 15, -1}, {semi, 30, 31}, {scheduled.FrequencyMonthly, 0, 0}, {scheduled.FrequencyMonthly, 7, 0}, {scheduled.FrequencyWeekly, 0, 0},
	}
	texts := []string{"", "1", "15", " 28 ", "31", "-1", "0", "32", "-2", "x"}
	day := func(s string) (int, bool) {
		n, err := strconv.Atoi(strings.TrimSpace(s))
		return n, err == nil && n != 0 && n >= -1 && n <= 31
	}
	last := func(d int) int {
		if d == -1 {
			return 31
		}
		return d
	}
	for _, form := range semiForms() {
		t.Run(form.name, func(t *testing.T) {
			env := newClosedSchedEnv(t)
			rng := rand.New(rand.NewPCG(1, 2))
			for i := range 44 {
				was := stored[i%len(stored)]
				st := form.seed(t, env)
				was.onto(st)
				// Recreate writes an old row past the checks of a save.
				if err := env.schedSvc.Recreate(t.Context(), st); err != nil {
					t.Fatalf("seed %+v: %v", was, err)
				}
				next := st.NextDate

				form.open(t, env)
				first, second := form.days(env)
				wantFirst, wantSecond := "1", "15"
				if was.frequency == semi {
					wantFirst, wantSecond = dayText(was.first), dayText(was.second)
				}
				if first.Value != wantFirst || second.Value != wantSecond {
					t.Fatalf("%+v opened with days %q, %q; want %q, %q", was, first.Value, second.Value, wantFirst, wantSecond)
				}
				if n := len(first.Value); first.CursorPos() != n {
					t.Fatalf("cursor of %q at %d: Backspace is dead", first.Value, first.CursorPos())
				}

				to := []scheduled.Frequency{semi, semi, semi, scheduled.FrequencyMonthly, scheduled.FrequencyWeekly}[rng.IntN(5)]
				form.pick(env, to)
				if rng.IntN(4) > 0 { // else save the days as they opened
					first.Value, second.Value = texts[rng.IntN(len(texts))], texts[rng.IntN(len(texts))]
				}

				want, ok := storedDays{frequency: to}, true
				switch d1, ok1 := day(first.Value); {
				case to != semi:
					// The dialogs keep a day that only the CLI can give. The
					// plain entries of the wizard have no day.
					if was.frequency != semi && form.name != "paycheck" {
						want.first = was.first
					}
				case first.Value == "" && second.Value == "" && was == storedDays{semi, 0, 0}:
				default:
					d2, ok2 := day(second.Value)
					want.first, want.second = d1, d2
					ok = ok1 && ok2 && last(d1) != last(d2)
				}
				desc := fmt.Sprintf("%+v to %s with %q, %q", was, to, first.Value, second.Value)

				closed := form.save(t, env)
				if closed != ok {
					t.Fatalf("%s: form closed = %v, want %v", desc, closed, ok)
				}
				if !ok {
					if !form.hasError(env) {
						t.Fatalf("%s: refused with no error on a day", desc)
					}
					want = was
				}
				check := func(when string, want storedDays) {
					t.Helper()
					got := env.reload(t, st.ID)
					if storedDaysOf(got) != want || got.NextDate != next {
						t.Fatalf("%s, %s: stored %+v next %s, want %+v next %s", desc, when, storedDaysOf(got), got.NextDate, want, next)
					}
				}
				check("saved", want)
				if ok {
					if _, err := env.app.undoManager.Undo(t.Context()); err != nil {
						t.Fatalf("%s: undo: %v", desc, err)
					}
					check("undone", was)
					if _, err := env.app.undoManager.Redo(t.Context()); err != nil {
						t.Fatalf("%s: redo: %v", desc, err)
					}
					check("redone", want)
				}
				env.app.closeScheduledDialog()
				env.app.paycheck.close()
				if err := env.schedSvc.Delete(t.Context(), st.ID); err != nil {
					t.Fatalf("delete: %v", err)
				}
			}
		})
	}
}

// TestSemiMonthlyDays_NewForms makes a schedule with the keys in each new form:
// the days show only for a semimonthly frequency, start as 1 and 15, take
// typed text, and are saved. The schedule then stays on them, with a day that
// a month does not have on its last day.
func TestSemiMonthlyDays_NewForms(t *testing.T) {
	press := func(s string) tea.KeyPressMsg {
		switch s {
		case "tab":
			return tea.KeyPressMsg{Code: tea.KeyTab}
		case "down":
			return tea.KeyPressMsg{Code: tea.KeyDown}
		case "backspace":
			return tea.KeyPressMsg{Code: tea.KeyBackspace}
		}
		return tea.KeyPressMsg{Code: rune(s[0]), Text: s}
	}
	for _, name := range []string{"plain", "transfer", "paycheck"} {
		t.Run(name, func(t *testing.T) {
			env := newClosedSchedEnv(t)
			a := env.app
			var frequency, first, second *dialog.Field
			var key func(tea.KeyPressMsg)
			var visible func() bool
			var isSemi func() bool
			if name == "paycheck" {
				w := NewPaycheckWizard(env.categoryOptions, env.categoryIDs, env.accounts)
				a.paycheck.wizard = w
				frequency, first, second = w.frequencyField, w.firstDayField, w.secondDayField
				w.EarningsLines()[0].amountField.Value = "5000"
				prefillField(w.nextPaydayField, "01/31/2027")
				pickSchedAccount(t, w.accountField, w.accountIDs, env.checking.ID)
				w.focusToTarget(wizardFocusTarget{kind: wizardFocusField, field: frequency})
				key = func(k tea.KeyPressMsg) { a.handlePaycheckWizardKey(k) }
				visible = func() bool { return strings.Contains(w.Render(a.styles), firstDayLabel) }
				isSemi = func() bool { return w.frequencyOption().otherDays }
			} else {
				load := a.loadNewScheduledDialogData()
				if name == "transfer" {
					load = a.loadNewScheduledTransferDialogData()
				}
				a.Update(load())
				d := a.sched.dlg
				pickSchedAccount(t, d.Fields()[0], a.sched.accountIDs, env.checking.ID)
				if name == "transfer" {
					pickSchedAccount(t, d.Fields()[schedXferFieldTo], a.sched.accountIDs, env.oldBank.ID)
				}
				d.FieldByLabel("Amount").Value = "-42"
				d.FieldByLabel("Start Date").Value = "01/31/2027"
				frequency, first, second = d.FieldByLabel("Frequency"), d.FieldByLabel(firstDayLabel), d.FieldByLabel(secondDayLabel)
				frequency.SelectedIndex = 0
				d.SetFocusIndex(schedFieldFrequency) // the same index in both
				key = func(k tea.KeyPressMsg) { a.handleScheduledDialogKey(k) }
				visible = func() bool { return !first.Hidden && !second.Hidden }
				isSemi = func() bool {
					return frequencyFromIndex(frequency.SelectedIndex) == scheduled.FrequencySemiMonthly
				}
			}
			for range frequency.Options {
				if isSemi() {
					break
				}
				if visible() {
					t.Fatalf("the days show for %s", frequency.SelectedOption())
				}
				key(press("down"))
			}
			if !isSemi() || !visible() {
				t.Fatalf("%s: semimonthly %v, days visible %v", frequency.SelectedOption(), isSemi(), visible())
			}
			if first.Value != "1" || second.Value != "15" {
				t.Fatalf("days start as %q, %q", first.Value, second.Value)
			}
			for _, k := range []string{"tab", "backspace", "1", "5", "tab", "backspace", "backspace", "3", "0"} {
				key(press(k))
			}
			if first.Value != "15" || second.Value != "30" {
				t.Fatalf("typed days are %q, %q, want 15, 30", first.Value, second.Value)
			}
			var cmd tea.Cmd
			if name == "paycheck" {
				_, cmd = a.paycheckWizardAction(dialog.DialogActionSubmit)
			} else {
				_, cmd = a.scheduledDialogAction(dialog.DialogActionSubmit)
			}
			if cmd == nil {
				t.Fatal("Save was refused")
			}
			env.run(t, cmd)

			st := env.only(t)
			if got, want := storedDaysOf(st), (storedDays{scheduled.FrequencySemiMonthly, 15, 30}); got != want {
				t.Fatalf("stored %+v, want %+v", got, want)
			}
			dates := []string{st.NextDate.String()}
			for range 4 {
				st.AdvanceSchedule()
				dates = append(dates, st.NextDate.String())
			}
			if got, want := strings.Join(dates, " "), "2027-01-31 2027-02-15 2027-02-28 2027-03-15 2027-03-30"; got != want {
				t.Errorf("occurrences %s, want %s", got, want)
			}
		})
	}
}

// TestEditSchedule_SemiMonthlyIntervalError checks that a semimonthly schedule
// with an interval above 1 is refused with the error on the Interval field.
func TestEditSchedule_SemiMonthlyIntervalError(t *testing.T) {
	for _, form := range semiForms()[:2] {
		t.Run(form.name, func(t *testing.T) {
			env := newClosedSchedEnv(t)
			if err := env.schedSvc.Create(t.Context(), form.seed(t, env)); err != nil {
				t.Fatalf("Create: %v", err)
			}
			form.open(t, env)
			form.pick(env, scheduled.FrequencySemiMonthly)
			interval := env.app.sched.dlg.FieldByLabel("Interval")
			interval.Value = "2"
			if form.save(t, env) || interval.Error == "" {
				t.Errorf("interval 2: error %q, want an error in the open dialog", interval.Error)
			}
		})
	}
}

// TestPaycheckWizard_PresetDays checks that a preset pair opens on its preset,
// and any other days on the entry with the day fields.
func TestPaycheckWizard_PresetDays(t *testing.T) {
	for _, tc := range []struct {
		first, second int
		want          string
	}{
		{1, 15, "Semi-Monthly (1st & 15th)"},
		{15, -1, "Semi-Monthly (15th & last day)"},
		{5, 20, "Semi-Monthly (other days)"},
		{15, 0, "Semi-Monthly (other days)"},
		{0, 0, "Semi-Monthly (other days)"},
	} {
		st := scheduled.NewTransaction(types.NewID(), scheduled.FrequencySemiMonthly, types.Today())
		storedDays{scheduled.FrequencySemiMonthly, tc.first, tc.second}.onto(st)
		if got := NewPaycheckWizardFromSchedule(st, nil, nil, nil, nil).Frequency().SelectedOption(); got != tc.want {
			t.Errorf("days %d, %d open on %q, want %q", tc.first, tc.second, got, tc.want)
		}
	}
}

// TestPaycheckWizard_EditSave_SemiMonthlyDropsInterval: the wizard has no
// Interval field, so it must not leave an interval that the save refuses.
func TestPaycheckWizard_EditSave_SemiMonthlyDropsInterval(t *testing.T) {
	env := newPaycheckEditEnv(t)
	seeded := env.seed(t)
	seeded.Frequency = scheduled.FrequencyMonthly
	seeded.SetInterval(2)
	if err := env.schedSvc.Update(t.Context(), seeded); err != nil {
		t.Fatalf("setup: %v", err)
	}
	w := env.openEditor(env.only(t))
	for i, opt := range paycheckFrequencyOptions {
		if opt.frequency == scheduled.FrequencySemiMonthly {
			w.Frequency().SelectedIndex = i
		}
	}
	env.submit(t)
	if got := env.only(t); got.Frequency != scheduled.FrequencySemiMonthly || got.Interval != 1 {
		t.Errorf("stored %s, interval %d; want semimonthly, 1", got.Frequency, got.Interval)
	}
}

// TestAmortizationView_CompletedSchedule checks a loan whose schedule is
// completed: the view shows no projected payments, and says that the loan is
// paid off only when nothing is owed.
func TestAmortizationView_CompletedSchedule(t *testing.T) {
	for _, paidOff := range []bool{false, true} {
		env := newLoanPreviewEnv(t, "2000", "6.5", "500", types.NewDate(2026, time.August, 1))
		st := env.dueTxn.Clone()
		st.MarkCompleted()
		if err := env.schedSvc.Update(t.Context(), st); err != nil {
			t.Fatalf("complete the schedule: %v", err)
		}
		want := "No loan payment schedule"
		if paidOff {
			want = "Loan is paid off"
			acct, err := env.app.services.Account.GetByID(t.Context(), env.loan.ID)
			if err != nil {
				t.Fatalf("GetByID: %v", err)
			}
			acct.OpeningBalance = types.ZeroMoney
			if err := env.app.services.Account.Update(t.Context(), acct); err != nil {
				t.Fatalf("clear the balance: %v", err)
			}
		}
		loadAmort(t, env, env.loan.ID)
		if env.app.amortization.data.hasSchedule {
			t.Errorf("paidOff=%v: a completed schedule gives a projection", paidOff)
		}
		if out := renderAmort(t, env.app); !strings.Contains(out, want) {
			t.Errorf("paidOff=%v: render has no %q:\n%s", paidOff, want, out)
		}
	}
}

// One save shows the error of each wrong day, also when one of them is not a
// number, and puts no error on a correct day.
func TestReadSemiMonthlyDays_ShowsEachError(t *testing.T) {
	for _, tc := range []struct {
		first, second       string
		firstErr, secondErr bool
	}{
		{"1", "15", false, false},
		{"", "99", true, true},
		{"99", "", true, true},
		{"x", "0", true, true},
		{"-2", "x", true, true},
		{"", "", true, true},
		{"99", "98", true, true},
		{"", "15", true, false},
		{"15", "", false, true},
		{"", "1", true, false},
		{"1", "x", false, true},
		{"", "-1", true, false},
	} {
		t.Run(tc.first+"/"+tc.second, func(t *testing.T) {
			first, second := &dialog.Field{Value: tc.first}, &dialog.Field{Value: tc.second}
			days, ok := readSemiMonthlyDays(nil, first, second)
			if want := !tc.firstErr && !tc.secondErr; ok != want {
				t.Errorf("ok = %v, want %v", ok, want)
			}
			if !ok && days != (semiMonthlyDays{}) {
				t.Errorf("days = %+v on an error, want none", days)
			}
			if (first.Error != "") != tc.firstErr || (second.Error != "") != tc.secondErr {
				t.Errorf("errors = %q, %q; want an error: %v, %v", first.Error, second.Error, tc.firstErr, tc.secondErr)
			}
		})
	}
}

// openFrequency reads a day only when it is set: a number in a day that is not
// set must not select a preset.
func TestPaycheckWizard_OpenFrequencyIgnoresAnUnsetDay(t *testing.T) {
	st := scheduled.NewTransaction(types.NewID(), scheduled.FrequencySemiMonthly, types.Date{})
	st.DayOfMonth = types.NullableInt{Int64: 1}
	st.SecondaryDayOfMonth = types.NullableInt{Int64: 15}
	w := NewPaycheckWizard(nil, nil, nil)
	w.openFrequency(st)
	if opt := w.frequencyOption(); !opt.otherDays {
		t.Errorf("a schedule with no days opened on %q, want the entry with the day fields", opt.label)
	}
}
