package scheduled

import (
	"context"
	"fmt"

	"github.com/alpacahq/alpacadecimal"

	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// Estimating the amount for a variable-amount schedule from what the payee was
// actually charged recently.

// EstimateAmount gives the amount that a post of the schedule writes: its own
// amount when it has one, else the estimate of estimateAmountForSchedule from
// the schedule as stored. It returns nil when no estimate can be made.
func (s *Service) EstimateAmount(ctx context.Context, id types.ID) (*types.Money, error) {
	st, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.estimateAmountForSchedule(ctx, st)
}

// estimateAmountForSchedule is the one estimate rule, for the manual post
// (through EstimateAmount, which reads the stored schedule) and the auto-post
// (which passes the schedule that its catch-up has advanced, and a bound
// receiver, so each occurrence sees the rows posted before it).
//
// The estimate is the average of the last AmountEstimateCount rows of the
// schedule's payee in its account that are not void, rounded to the cent
// (averageToCents). A void row keeps its place in the register at $0, which is
// not a charge: counted, it pulled the average toward zero. It returns nil
// when the schedule has no estimate count or no payee, when no such row
// exists, or when the average rounds to $0.00.
func (s *Service) estimateAmountForSchedule(ctx context.Context, st *Transaction) (*types.Money, error) {
	if st.HasAmount() {
		return &st.Amount.Money, nil
	}
	if !st.AmountEstimateCount.Valid || st.AmountEstimateCount.Int64 <= 0 {
		return nil, nil
	}
	if !st.HasPayee() {
		return nil, nil
	}

	amounts, err := s.recentPayeeAmounts(ctx, st.AccountID, st.PayeeID.ID, int(st.AmountEstimateCount.Int64))
	if err != nil {
		return nil, fmt.Errorf("failed to get recent transactions: %w", err)
	}
	return averageToCents(amounts), nil
}

// averageToCents gives the mean of amounts rounded to the cent, half away
// from zero, as types.Money.Format rounds for display. A posted estimate is a
// row that a bank statement must match, and a statement has no fraction of a
// cent: the unrounded mean of -100, -100 and -101 was stored as -100.3333, so
// a reconciliation could never reach a difference of $0.00. The division and
// the rounding are one step (DivRound), so no intermediate precision can move
// a mean across a half cent.
//
// It returns nil for no amounts and for a mean that rounds to $0.00: a
// non-void row of $0 is not a valid transaction, so such a mean is no
// estimate (a manual post asks for an amount, an auto-post skips).
func averageToCents(amounts []types.Money) *types.Money {
	if len(amounts) == 0 {
		return nil
	}
	total := types.ZeroMoney
	for _, a := range amounts {
		total = total.Add(a)
	}
	mean := total.Decimal().DivRound(alpacadecimal.NewFromInt(int64(len(amounts))), 2)
	if mean.IsZero() {
		return nil
	}
	average := types.NewMoneyFromDecimal(mean)
	return &average
}

// recentPayeeAmounts reads the amounts of the newest limit rows of a payee in
// an account that are not void, newest first.
func (s *Service) recentPayeeAmounts(ctx context.Context, accountID, payeeID types.ID, limit int) ([]types.Money, error) {
	query := `
		SELECT amount
		FROM transactions
		WHERE account_id = CAST(? AS UUID)
		  AND payee_id = CAST(? AS UUID)
		  AND status <> ?
		ORDER BY date DESC, created_at DESC
		LIMIT ?
	`

	rows, err := s.q().QueryContext(ctx, query, accountID.String(), payeeID.String(), string(transaction.StatusVoid), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var amounts []types.Money
	for rows.Next() {
		var amount types.Money
		if err := rows.Scan(&amount); err != nil {
			return nil, err
		}
		amounts = append(amounts, amount)
	}
	return amounts, rows.Err()
}
