package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/types"
)

// cadence is all that a schedule stores of when it posts.
type cadence struct {
	storedDays
	interval int
}

func cadenceOf(st *scheduled.Transaction) cadence {
	return cadence{storedDaysOf(st), st.Interval}
}

func (c cadence) onto(st *scheduled.Transaction) {
	c.storedDays.onto(st)
	st.SetInterval(c.interval)
}

// validCadences gives each frequency with an interval of 1 and 2, and with no
// day, a day and the last day. A semimonthly schedule has an interval of 1, and
// no days, a pair that is a preset of the paycheck wizard, or another pair.
func validCadences() []cadence {
	var all []cadence
	for _, f := range scheduled.AllFrequencies() {
		if f == scheduled.FrequencySemiMonthly {
			for _, days := range [][2]int{{0, 0}, {1, 15}, {15, -1}, {5, 20}} {
				all = append(all, cadence{storedDays{f, days[0], days[1]}, 1})
			}
			continue
		}
		for _, interval := range []int{1, 2} {
			for _, day := range []int{0, 5, -1} {
				all = append(all, cadence{storedDays{f, day, 0}, interval})
			}
		}
	}
	return all
}

// TestScheduleEdit_KeepsCadence_Property opens each valid schedule in each
// form that edits one, saves it with no change and then with a new memo: the
// frequency, the interval, the days and the dates stay the same.
func TestScheduleEdit_KeepsCadence_Property(t *testing.T) {
	cadences := validCadences()
	for _, form := range semiForms() {
		t.Run(form.name, func(t *testing.T) {
			env := newClosedSchedEnv(t)
			for _, was := range cadences {
				st := form.seed(t, env)
				was.onto(st)
				if err := env.schedSvc.Create(t.Context(), st); err != nil {
					t.Fatalf("seed %+v: %v", was, err)
				}
				start, next := st.StartDate, st.NextDate
				for _, memo := range []string{"", "New memo"} {
					form.open(t, env)
					if memo != "" {
						if form.name == "paycheck" {
							env.app.paycheck.wizard.Memo().Value = memo
						} else {
							env.app.sched.dlg.FieldByLabel("Memo").Value = memo
						}
					}
					if !form.save(t, env) {
						t.Fatalf("%+v: the save was refused", was)
					}
					got := env.reload(t, st.ID)
					if cadenceOf(got) != was || got.StartDate != start || got.NextDate != next || got.Memo.String != memo {
						t.Errorf("memo %q: %+v start %s next %s became %+v start %s next %s memo %q",
							memo, was, start, next, cadenceOf(got), got.StartDate, got.NextDate, got.Memo.String)
					}
				}
				if err := env.schedSvc.Delete(t.Context(), st.ID); err != nil {
					t.Fatalf("delete: %v", err)
				}
			}
		})
	}
}

// TestLoanWizard_EditKeepsCadence is the same check for the loan wizard, which
// opens only a monthly schedule with interval 1.
func TestLoanWizard_EditKeepsCadence(t *testing.T) {
	for _, day := range []int{0, 1, 15, -1} {
		t.Run(fmt.Sprintf("day %d", day), func(t *testing.T) {
			env := newLoanWizardEnv(t)
			loanAcct := env.seedLoanAccount(t, "Mortgage", "380000", "6.5")
			interest, err := env.categorySvc.GetOrCreateLoanInterestCategory(t.Context())
			if err != nil {
				t.Fatalf("interest category: %v", err)
			}
			st := env.seedLoanShapedSchedule(t, loanAcct, "380000", "6.5", "2401.86", interest.ID, types.NewDate(2027, time.August, 1))
			st.ClearDayOfMonth()
			if day != 0 {
				st.SetDayOfMonth(day)
			}
			if err := env.schedSvc.Update(t.Context(), st); err != nil {
				t.Fatalf("set the day: %v", err)
			}
			was, next := cadenceOf(st), st.NextDate

			accounts, _ := env.accountSvc.List(t.Context(), true)
			categories, _ := env.categorySvc.List(t.Context())
			env.app.loan = newLoanSurface(buildEditLoanWizard(accounts, categories, st, types.MustNewMoney("380000")))
			env.set(loanFieldAPR, "7")
			if msg, ok := env.submit(t).(loanWizardSavedMsg); !ok {
				t.Fatalf("save gave %v", msg)
			}
			got, err := env.schedSvc.GetByID(t.Context(), st.ID)
			if err != nil {
				t.Fatalf("GetByID: %v", err)
			}
			if cadenceOf(got) != was || got.NextDate != next {
				t.Errorf("%+v next %s became %+v next %s", was, next, cadenceOf(got), got.NextDate)
			}
		})
	}
}

// TestPaycheckWizard_StoredCadence checks the picker for a cadence that the
// wizard does not list: it opens on an entry that names the cadence, and keeps
// it. A change to another entry gives that entry's whole cadence, with no
// interval or day left over.
func TestPaycheckWizard_StoredCadence(t *testing.T) {
	for _, tc := range []struct {
		was  cadence
		want string
	}{
		{cadence{storedDays{scheduled.FrequencyDaily, 0, 0}, 1}, "Daily"},
		{cadence{storedDays{scheduled.FrequencyDaily, 0, 0}, 10}, "Daily (every 10 days)"},
		{cadence{storedDays{scheduled.FrequencyWeekly, 0, 0}, 3}, "Weekly (every 3 weeks)"},
		{cadence{storedDays{scheduled.FrequencyFortnightly, 0, 0}, 2}, "Fortnightly (every 4 weeks)"},
		{cadence{storedDays{scheduled.FrequencyMonthly, 5, 0}, 1}, "Monthly (day 5)"},
		{cadence{storedDays{scheduled.FrequencyMonthly, 5, 0}, 2}, "Monthly (every 2 months, day 5)"},
		{cadence{storedDays{scheduled.FrequencyQuarterly, 0, 0}, 1}, "Quarterly"},
		{cadence{storedDays{scheduled.FrequencyQuarterly, -1, 0}, 2}, "Quarterly (every 6 months, last day)"},
		{cadence{storedDays{scheduled.FrequencyYearly, 0, 0}, 2}, "Yearly (every 2 years)"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			env := newPaycheckEditEnv(t)
			st := env.seed(t)
			tc.was.onto(st)
			if err := env.schedSvc.Update(t.Context(), st); err != nil {
				t.Fatalf("setup: %v", err)
			}

			w := env.openEditor(env.only(t))
			if got := w.Frequency().SelectedOption(); got != tc.want {
				t.Fatalf("opened on %q, want %q", got, tc.want)
			}
			if out := w.Render(env.app.styles); !strings.Contains(out, tc.want) {
				t.Errorf("the wizard does not show %q:\n%s", tc.want, out)
			}
			env.submit(t)
			if got := cadenceOf(env.only(t)); got != tc.was {
				t.Fatalf("stored %+v, want %+v", got, tc.was)
			}

			env.openEditor(env.only(t)).Frequency().SelectedIndex = 0
			env.submit(t)
			if got, want := cadenceOf(env.only(t)), (cadence{storedDays{scheduled.FrequencyWeekly, 0, 0}, 1}); got != want {
				t.Errorf("a change to Weekly stored %+v, want %+v", got, want)
			}
		})
	}
	if n := len(NewPaycheckWizard(nil, nil, nil).Frequency().Options); n != len(paycheckFrequencyOptions) {
		t.Errorf("a new paycheck has %d entries, want %d", n, len(paycheckFrequencyOptions))
	}
}
