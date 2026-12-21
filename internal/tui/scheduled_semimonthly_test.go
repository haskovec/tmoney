package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/types"
)

// TestEditSchedule_SemiMonthlyErrorsStayInDialog checks that both schedule
// dialogs refuse a semimonthly schedule that the service refuses, with the
// error on the field and the dialog open, and save it when it is right.
func TestEditSchedule_SemiMonthlyErrorsStayInDialog(t *testing.T) {
	forms := []struct {
		name                string
		transfer            bool
		frequency, interval int
	}{
		{"plain", false, schedFieldFrequency, schedFieldInterval},
		{"transfer", true, schedXferFieldFrequency, schedXferFieldInterval},
	}
	for _, form := range forms {
		for _, tc := range []struct {
			name      string
			day       int
			second    int // left by an older binary, past the save checks
			interval  string
			wantField int // -1: saved
		}{
			{"interval 2", 0, 0, "2", form.interval},
			{"one day", 15, 0, "1", form.frequency},
			{"equal days", 31, -1, "1", form.frequency},
			{"second day only", 0, 15, "1", form.frequency},
			{"two days", 1, 15, "1", -1},
			{"no day", 0, 0, "1", -1},
		} {
			t.Run(form.name+"/"+tc.name, func(t *testing.T) {
				env := newClosedSchedEnv(t)
				st := scheduled.NewTransactionWithAmount(env.checking.ID, scheduled.FrequencyMonthly,
					types.Today(), types.MustNewMoney("-42.00"))
				if form.transfer {
					st.SetTransfer(env.oldBank.ID)
				}
				if tc.day != 0 {
					st.SetDayOfMonth(tc.day)
				}
				if tc.second != 0 {
					st.SetSecondaryDayOfMonth(tc.second)
				}
				if err := env.schedSvc.Create(st); err != nil {
					t.Fatalf("Create: %v", err)
				}

				env.openEdit(t)
				fields := env.app.sched.dlg.Fields()
				fields[form.frequency].SelectedIndex = frequencyToIndex(scheduled.FrequencySemiMonthly)
				fields[form.interval].Value = tc.interval
				env.submit(t)

				got := env.reload(t, st.ID)
				if tc.wantField < 0 {
					if got.Frequency != scheduled.FrequencySemiMonthly {
						t.Errorf("frequency = %s, want the edit saved", got.Frequency)
					}
					// Back to monthly: the second day must not stay.
					env.openEdit(t)
					fields = env.app.sched.dlg.Fields()
					fields[form.frequency].SelectedIndex = frequencyToIndex(scheduled.FrequencyMonthly)
					env.submit(t)
					got = env.reload(t, st.ID)
					if got.Frequency != scheduled.FrequencyMonthly || got.SecondaryDayOfMonth.Valid {
						t.Errorf("stored %s with second day %v, want monthly with none", got.Frequency, got.SecondaryDayOfMonth)
					}
					return
				}
				if fields[tc.wantField].Error == "" || !env.app.sched.IsVisible() {
					t.Errorf("field error %q, dialog open %v; want an error in the open dialog",
						fields[tc.wantField].Error, env.app.sched.IsVisible())
				}
				if got.Frequency != scheduled.FrequencyMonthly {
					t.Errorf("the refused save stored %s", got.Frequency)
				}
			})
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
	if err := env.schedSvc.Update(seeded); err != nil {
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
		if err := env.schedSvc.Update(st); err != nil {
			t.Fatalf("complete the schedule: %v", err)
		}
		want := "No loan payment schedule"
		if paidOff {
			want = "Loan is paid off"
			acct, err := env.app.services.Account.GetByID(env.loan.ID)
			if err != nil {
				t.Fatalf("GetByID: %v", err)
			}
			acct.OpeningBalance = types.ZeroMoney
			if err := env.app.services.Account.Update(acct); err != nil {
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
