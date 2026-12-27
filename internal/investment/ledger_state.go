package investment

import (
	"context"
	"fmt"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/types"
)

// LedgerState reports what an investment account still holds: its cash, and
// whether it still holds shares. It implements account.InvestmentLedger, which
// the close rule uses.
//
// cash comes from cashBalanceOf, the same figure GetAccountValuation reports
// as CashBalance. Holdings follow the rule of the portfolio_holdings view that
// valuation reads: open lots for a lot-tracked account, positions otherwise.
// Prices play no part: shares with no price, or a zero price, are still held.
//
// q is the transaction to read in (account.Service.Close gives the one that
// writes the close), and nil reads on the connection.
func (s *ValuationService) LedgerState(ctx context.Context, q db.Queryer, accountID types.ID) (types.Money, bool, error) {
	accountRepo, repo, lotRepo, positionRepo := s.accountRepo, s.repo, s.lotRepo, s.positionRepo
	if q != nil {
		accountRepo, repo, lotRepo, positionRepo = accountRepo.WithTx(q), repo.WithTx(q), lotRepo.WithTx(q), positionRepo.WithTx(q)
	}
	acct, err := loadInvestmentAccount(ctx, accountRepo, accountID)
	if err != nil {
		return types.ZeroMoney, false, err
	}
	cash, err := cashBalanceOf(ctx, repo, acct)
	if err != nil {
		return types.ZeroMoney, false, fmt.Errorf("failed to get cash balance: %w", err)
	}

	if acct.TrackLots {
		lots, err := lotRepo.ListAllByAccount(ctx, accountID)
		if err != nil {
			return types.ZeroMoney, false, fmt.Errorf("failed to list lots: %w", err)
		}
		for _, lot := range lots {
			if !lot.Closed && !lot.Shares.IsZero() {
				return cash, true, nil
			}
		}
		return cash, false, nil
	}

	// Not excludeZeroShares: that filter keeps shares > 0, and a negative
	// count is not an empty account either.
	positions, err := positionRepo.ListByAccount(ctx, accountID, false)
	if err != nil {
		return types.ZeroMoney, false, fmt.Errorf("failed to list positions: %w", err)
	}
	for _, pos := range positions {
		if !pos.Shares.IsZero() {
			return cash, true, nil
		}
	}
	return cash, false, nil
}
