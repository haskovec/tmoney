package scheduled

import (
	"context"

	"github.com/haskovec/tmoney/internal/types"
)

// FindLoanSchedule returns the live loan-shaped schedule whose principal
// transfer line targets loanAcctID, or (nil, nil) when the loan account has
// none. A completed schedule is not live: it posts no more payments, so a
// projection from it shows payments that never come, and it hid the live
// schedule that replaced it.
//
// A loan payment schedule's own AccountID is the *funding* account (e.g.
// Checking), not the loan being paid down — the loan account is the target of
// the principal split's transfer — so callers cannot locate it with
// ListByAccount. This scans the schedules that reference loanAcctID (source,
// transfer destination, or transfer-line split target) and returns the first
// not completed one that is strictly loan-shaped (IsLoanShaped) with its principal line
// transferring into loanAcctID.
//
// Used by the amortization view and the CLI loan list/show commands to attach a
// loan account to its live payment schedule.
func (s *Service) FindLoanSchedule(ctx context.Context, loanAcctID types.ID) (*Transaction, error) {
	refs, err := s.ListReferencing(ctx, loanAcctID)
	if err != nil {
		return nil, err
	}
	for _, st := range refs {
		if st.IsCompleted() || !s.isLoanShaped(ctx, st) {
			continue
		}
		if id, ok := loanAccountID(st); ok && id == loanAcctID {
			return st, nil
		}
	}
	return nil, nil
}

// LoanScheduleInputs derives the amortization-projection inputs carried by a
// loan-shaped schedule: the P&I payment, the fixed escrow total (a positive
// magnitude), and the day-of-month anchor for internal/loan.Project.
//
// It reuses the same P&I derivation as ComputeLoanSplits — the parent draft
// magnitude minus the escrow-line magnitudes, never a stored field — so a
// projection matches exactly what posting will compute. dayOfMonth is the
// schedule's stored day-of-month when set (loan schedules always store one),
// falling back to the day of StartDate, as the scheduler does (NextDate's day can
// be clamped to a short month, or moved by the user). st must be loan-shaped.
func LoanScheduleInputs(st *Transaction) (piPayment, escrowTotal types.Money, dayOfMonth int) {
	sec := sectionsOf(st)
	escrowTotal = sec.escrowTotal
	piPayment = st.Amount.Money.Abs().Sub(escrowTotal)
	switch {
	case st.DayOfMonth.Valid:
		dayOfMonth = int(st.DayOfMonth.Int64)
	case !st.StartDate.IsZero():
		dayOfMonth = st.StartDate.Day()
	default:
		dayOfMonth = st.NextDate.Day()
	}
	return piPayment, escrowTotal, dayOfMonth
}
