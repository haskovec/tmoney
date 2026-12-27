package scheduled_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/cli"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/types"
)

func runScheduled(args ...string) error {
	return cli.ExecuteWith(append([]string{"scheduled"}, args...), &bytes.Buffer{}, &bytes.Buffer{})
}

// onlySchedule returns the one schedule of the file at path.
func onlySchedule(t *testing.T, path string) *scheduled.Transaction {
	t.Helper()
	database, repo := reopenScheduled(t, path)
	defer database.Close()
	all, err := repo.List(t.Context())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(all) != 1 {
		t.Fatalf("%d schedules, want 1", len(all))
	}
	return all[0]
}

func TestScheduledAdd_SecondDay(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string // in the error; empty: saved
	}{
		{"two days", []string{"--frequency", "semimonthly", "--day", "15", "--second-day", "-1"}, ""},
		{"no days", []string{"--frequency", "semimonthly"}, ""},
		{"one day", []string{"--frequency", "semimonthly", "--day", "15"}, "secondary_day_of_month"},
		{"same day", []string{"--frequency", "semimonthly", "--day", "31", "--second-day", "-1"}, "different day"},
		{"only the second day", []string{"--frequency", "semimonthly", "--second-day", "15"}, "day_of_month"},
		{"monthly", []string{"--frequency", "monthly", "--day", "1", "--second-day", "15"}, "--second-day requires"},
		{"zero end date", []string{"--frequency", "monthly", "--end-date", "0001-01-01"}, "end_date"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := seedTwoAccounts(t)
			err := runScheduled(append([]string{"add", "--file", dbPath, "--account", "Checking", "--amount", "-10"}, tc.args...)...)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("scheduled add: %v", err)
				}
				onlySchedule(t, dbPath)
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

// TestScheduledEdit_SecondDay checks that the command can give a schedule its
// two days, and so repair one saved with only one, and that a change to
// semimonthly drops an interval that such a schedule cannot have.
func TestScheduledEdit_SecondDay(t *testing.T) {
	dbPath, id := seedScheduled(t, "-10.00")
	database, repo := reopenScheduled(t, dbPath)
	st, err := repo.GetByID(t.Context(), id)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	st.SetInterval(2)
	if err := repo.Update(t.Context(), st); err != nil {
		t.Fatalf("setup: %v", err)
	}
	database.Close()

	edit := func(args ...string) error {
		return runScheduled(append([]string{"edit", "--file", dbPath, "--id", id.String()}, args...)...)
	}
	if err := edit("--second-day", "15"); err == nil {
		t.Error("a second day on a monthly schedule is accepted")
	}
	if err := edit("--frequency", "semimonthly", "--day", "1"); err == nil {
		t.Error("a semimonthly schedule with one day is accepted")
	}
	if err := edit("--frequency", "semimonthly", "--day", "1", "--second-day", "15"); err != nil {
		t.Fatalf("scheduled edit: %v", err)
	}
	got := onlySchedule(t, dbPath)
	if got.Frequency != scheduled.FrequencySemiMonthly || got.Interval != 1 ||
		got.DayOfMonth.Int64 != 1 || got.SecondaryDayOfMonth.Int64 != 15 {
		t.Errorf("stored %s, interval %d, days %v and %v", got.Frequency, got.Interval, got.DayOfMonth, got.SecondaryDayOfMonth)
	}

	// Another frequency drops the second day, so it does not come back with a
	// later change to semimonthly.
	if err := edit("--frequency", "monthly"); err != nil {
		t.Fatalf("scheduled edit: %v", err)
	}
	if got := onlySchedule(t, dbPath); got.SecondaryDayOfMonth.Valid {
		t.Errorf("a monthly schedule keeps the second day %v", got.SecondaryDayOfMonth)
	}
	if err := edit("--frequency", "semimonthly"); err == nil {
		t.Error("a change to semimonthly brought back the old second day")
	}

	// A schedule saved with one day, before the check.
	database, repo = reopenScheduled(t, dbPath)
	got.SecondaryDayOfMonth = types.NullableInt{}
	if err := repo.Update(t.Context(), got); err != nil {
		t.Fatalf("setup: %v", err)
	}
	database.Close()
	if err := edit("--second-day", "-1"); err != nil {
		t.Fatalf("repair of a schedule with one day: %v", err)
	}
	if got := onlySchedule(t, dbPath); got.SecondaryDayOfMonth.Int64 != -1 {
		t.Errorf("second day = %v, want -1", got.SecondaryDayOfMonth)
	}
}

// TestScheduledEdit_AccountKeepsUnsupportedCategory moves a transfer schedule
// that has a category from a bank account to an investment account, with its
// other side in an investment account. The pair cannot store the category, so
// the schedule could never post.
func TestScheduledEdit_AccountKeepsUnsupportedCategory(t *testing.T) {
	dbPath := seedTwoInvestmentAccounts(t)
	if err := runScheduled("add", "--file", dbPath, "--account", "Checking", "--frequency", "monthly",
		"--amount", "500", "--transfer-to", "Roth IRA", "--category", "Retirement"); err != nil {
		t.Fatalf("scheduled add: %v", err)
	}
	before := onlySchedule(t, dbPath)

	err := runScheduled("edit", "--file", dbPath, "--id", before.ID.String(), "--account", "Rollover IRA")
	if err == nil || !strings.Contains(err.Error(), "category") {
		t.Fatalf("error = %v, want a refusal that names the category", err)
	}
	if got := onlySchedule(t, dbPath); got.AccountID != before.AccountID {
		t.Error("the refused edit moved the schedule")
	}
	if err := runScheduled("edit", "--file", dbPath, "--id", before.ID.String(), "--account", "Rollover IRA", "--category", ""); err != nil {
		t.Errorf("the move with the category cleared: %v", err)
	}
}
