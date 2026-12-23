package scheduled

import (
	"errors"
	"testing"
	"testing/quick"

	"github.com/haskovec/tmoney/internal/loan"
	"github.com/haskovec/tmoney/internal/types"
)

// TestBuildLoanSnapshot_RefusesBadInputs pins that no template is built from a
// loan with nothing owed or with a negative rate. Before, a balance of 0 gave a
// principal line of $0.00, and an overpaid loan gave a line that moves money out
// of the loan account.
func TestBuildLoanSnapshot_RefusesBadInputs(t *testing.T) {
	for _, tc := range []struct {
		name, owed, apr string
		want            error
	}{
		{"zero balance", "0", "6.5", ErrLoanPaidOff},
		{"overpaid loan", "-500", "0", ErrLoanPaidOff},
		{"negative rate", "1000", "-1", loan.ErrNegativeRate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent, splits, final, err := BuildLoanSnapshot(LoanSnapshotInput{
				LoanAccountID: types.NewID(),
				InterestCatID: types.NewID(),
				Owed:          types.MustNewMoney(tc.owed),
				APR:           types.MustNewMoney(tc.apr),
				PIPayment:     types.MustNewMoney("100"),
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
			if !parent.IsZero() || splits != nil || final {
				t.Errorf("got parent %s, %d splits, final %v with the error", parent, len(splits), final)
			}
		})
	}
}

// TestNegativeRateSkipsAutoPost pins that a negative rate skips one schedule
// with a reason, as the other loan errors do, and does not stop the batch.
func TestNegativeRateSkipsAutoPost(t *testing.T) {
	_, _, _, err := loan.SplitPayment(types.MustNewMoney("1000"), types.MustNewMoney("-1"), types.MustNewMoney("100"))
	if !isLoanComputationError(err) {
		t.Errorf("isLoanComputationError(%v) = false, want true", err)
	}
	if got, want := loanSkipReason(err), "loan account has a negative interest rate"; got != want {
		t.Errorf("loanSkipReason = %q, want %q", got, want)
	}
}

// TestLoanProjectionDatesMatchSchedule checks, for any start date, moved next
// date and day-of-month (set or not), that the projection shows the dates that
// the schedule posts on.
func TestLoanProjectionDatesMatchSchedule(t *testing.T) {
	const payments = 14 // more than a year, so each month length occurs
	property := func(startN, movedN uint16, domN uint8) bool {
		start := types.Date(types.MustParseDate("2027-01-01").Time().AddDate(0, 0, int(startN%1500)))
		st, _, err := BuildLoanSchedule(types.NewID(), start, types.NilID, false, LoanSnapshotInput{
			LoanAccountID: types.NewID(),
			Owed:          types.MustNewMoney("1400"),
			PIPayment:     types.MustNewMoney("100"),
		})
		if err != nil {
			t.Logf("BuildLoanSchedule: %v", err)
			return false
		}
		if dom := int(domN%33) - 1; dom == 0 {
			st.ClearDayOfMonth()
		} else {
			st.SetDayOfMonth(dom)
		}
		st.NextDate = types.Date(start.Time().AddDate(0, 0, int(movedN%90)))

		pi, escrow, dom := LoanScheduleInputs(st)
		proj, err := loan.Project(types.MustNewMoney("1400"), types.ZeroMoney, pi, escrow, st.NextDate, dom)
		if err != nil || len(proj.Rows) != payments {
			t.Logf("Project: %d rows, err %v", len(proj.Rows), err)
			return false
		}
		for _, r := range proj.Rows {
			if !r.Date.Equal(st.NextDate) {
				t.Logf("start %s, day %+v: payment %d on %s, schedule posts on %s",
					start, st.DayOfMonth, r.N, r.Date, st.NextDate)
				return false
			}
			st.AdvanceSchedule()
		}
		return true
	}
	if err := quick.Check(property, &quick.Config{MaxCount: 2000}); err != nil {
		t.Error(err)
	}
}
