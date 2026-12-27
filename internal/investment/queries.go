package investment

import (
	"context"
	"fmt"
	"sort"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/types"
)

// Read-only share and cash queries. No writes, no transactions.

// GetCashBalance computes the cash balance for an investment account: its
// opening balance plus every cash-affecting transaction.
func (s *Service) GetCashBalance(ctx context.Context, accountID types.ID) (types.Money, error) {
	acct, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil {
		return types.ZeroMoney, fmt.Errorf("failed to get account: %w", err)
	}
	return cashBalanceOf(ctx, s.repo, acct)
}

// cashBalanceOf is the shared body: ValuationService needs the same figure to
// value an account, and neither type should own the other.
//
// The opening balance is cash the account held on its opening date, before
// any security was bought, so it is part of the cash balance and of net
// worth — the same rule a register account follows. Money- and time-weighted
// return (performance.go) replay only the ledger and leave it out on both
// sides, so they measure the ledger's own flows.
func cashBalanceOf(ctx context.Context, repo *Repository, acct *account.Account) (types.Money, error) {
	txns, err := repo.ListByAccount(ctx, acct.ID, TransactionFilter{})
	if err != nil {
		return types.ZeroMoney, fmt.Errorf("failed to list transactions: %w", err)
	}

	return ledgerCash(acct, txns), nil
}

// ledgerCash is cashBalanceOf for the rows of the account's whole ledger.
func ledgerCash(acct *account.Account, txns []*Transaction) types.Money {
	balance := acct.OpeningBalance
	for _, txn := range txns {
		if txn.Type.AffectsCash() {
			balance = balance.Add(txn.TotalAmount)
		}
	}
	return balance
}

// CashBalanceAsOf returns the cash of an investment account as of a date: the
// figure that a report as of that date adds to the value of the account's
// holdings. It is the opening balance, plus each buy and sell whatever its
// date, plus each other row that moves cash and is dated on or before asOf.
//
// A row that moves only cash (a deposit, a withdrawal, a cash transfer, a
// dividend, interest or a fee) can be dated after today: a post ahead of its
// date (post_lead_days) writes it so. Its register side (the other leg of a
// transfer, or the split row of a paycheck) has the same date, and a report as
// of an earlier date does not count it, so this figure must not count it
// either (HIGH-28). A buy or a sell is part of the holdings that the account
// keeps today, which a report values whatever its date, so its cash stays
// with its shares. A row that moves shares cannot be dated after the day it is
// written (Transaction.Validate), so as of today or a later date the figure is
// exact. As of an earlier date the holdings are those of today: see
// report.NetWorth.InvestmentAsOfApproximate.
func (s *ValuationService) CashBalanceAsOf(ctx context.Context, accountID types.ID, asOf types.Date) (types.Money, error) {
	acct, err := loadInvestmentAccount(ctx, s.accountRepo, accountID)
	if err != nil {
		return types.ZeroMoney, err
	}
	txns, err := s.repo.ListByAccount(ctx, acct.ID, TransactionFilter{})
	if err != nil {
		return types.ZeroMoney, fmt.Errorf("failed to list transactions: %w", err)
	}
	balance := acct.OpeningBalance
	for _, txn := range txns {
		if txn.Type.AffectsCash() && (txn.Type.RequiresShares() || !txn.Date.After(asOf)) {
			balance = balance.Add(txn.TotalAmount)
		}
	}
	return balance, nil
}

// AccountShares is a per-account share total for a security, used by
// preview surfaces (e.g. the stock-split dialog) to show what a holding
// would look like before and after an action is applied.
type AccountShares struct {
	AccountID   types.ID
	AccountName string
	Shares      types.Quantity
}

// SharesBySecurity returns the share total each account currently holds
// for the given security. Lot-tracking accounts contribute the sum of
// their open lot shares; non-lot-tracking accounts contribute their
// stored position shares. Accounts with zero shares are omitted. Results
// are sorted by account name.
func (s *Service) SharesBySecurity(ctx context.Context, securityID types.ID) ([]AccountShares, error) {
	totals := make(map[types.ID]types.Quantity)

	lots, err := s.lotRepo.GetOpenLotsBySecurity(ctx, securityID)
	if err != nil {
		return nil, fmt.Errorf("failed to load lots: %w", err)
	}
	lotAccounts := make(map[types.ID]bool)
	for _, lot := range lots {
		totals[lot.AccountID] = totals[lot.AccountID].Add(lot.Shares)
		lotAccounts[lot.AccountID] = true
	}

	positions, err := s.positionRepo.GetPositionsBySecurity(ctx, securityID)
	if err != nil {
		return nil, fmt.Errorf("failed to load positions: %w", err)
	}
	for _, pos := range positions {
		// The shares of an account with lots came from the lots above. It has
		// a position too only when an enable-lots failed part way before HIGH-13.
		if lotAccounts[pos.AccountID] {
			continue
		}
		totals[pos.AccountID] = totals[pos.AccountID].Add(pos.Shares)
	}

	results := make([]AccountShares, 0, len(totals))
	for acctID, shares := range totals {
		if shares.IsZero() {
			continue
		}
		acct, err := s.accountRepo.GetByID(ctx, acctID)
		if err != nil {
			return nil, fmt.Errorf("failed to load account %s: %w", acctID.String(), err)
		}
		results = append(results, AccountShares{
			AccountID:   acctID,
			AccountName: acct.Name,
			Shares:      shares,
		})
	}

	sort.Slice(results, func(i, j int) bool {
		return results[i].AccountName < results[j].AccountName
	})
	return results, nil
}

// SharesBySecurityAsOf returns, per account, the shares of a security that were
// held on or before asOf — i.e. the shares a split dated asOf would actually
// adjust — in the units of today. Lot-tracking accounts contribute the open
// lots that a split dated asOf changes (ListOpenOnBySecurity); non-lot
// accounts contribute sharesHeldOn. A split dated asOf adds shares × (ratio −
// 1) to each account. Accounts holding nothing as of that date are omitted.
// Used by the stock-split preview so it reflects the date-scoped engine
// rather than naively scaling everything.
func (s *Service) SharesBySecurityAsOf(ctx context.Context, securityID types.ID, asOf types.Date) ([]AccountShares, error) {
	totals := make(map[types.ID]types.Quantity)

	lots, err := s.lotRepo.ListOpenOnBySecurity(ctx, securityID, asOf)
	if err != nil {
		return nil, fmt.Errorf("failed to load lots: %w", err)
	}
	for _, lot := range lots {
		totals[lot.AccountID] = totals[lot.AccountID].Add(lot.Shares)
	}

	// Each account with a row of the security, also one that holds none now:
	// a split dated before its last sale gives it shares again (Split).
	accounts, err := accountsWithRows(ctx, s.repo, securityID)
	if err != nil {
		return nil, err
	}
	for _, id := range accounts {
		acct, err := s.accountRepo.GetByID(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("failed to load account %s: %w", id.String(), err)
		}
		if acct.TrackLots {
			continue // handled via lots above
		}
		held, err := sharesHeldOn(ctx, s.repo, s.corporateActionRepo, id, securityID, asOf)
		if err != nil {
			return nil, err
		}
		if held.IsPositive() {
			totals[id] = held
		}
	}

	results := make([]AccountShares, 0, len(totals))
	for acctID, shares := range totals {
		if shares.IsZero() {
			continue
		}
		acct, err := s.accountRepo.GetByID(ctx, acctID)
		if err != nil {
			return nil, fmt.Errorf("failed to load account %s: %w", acctID.String(), err)
		}
		results = append(results, AccountShares{AccountID: acctID, AccountName: acct.Name, Shares: shares})
	}
	sort.Slice(results, func(i, j int) bool {
		return results[i].AccountName < results[j].AccountName
	})
	return results, nil
}

// accountsWithRows returns the accounts that have a row of the security, in
// the order of their first row.
func accountsWithRows(ctx context.Context, repo *Repository, securityID types.ID) ([]types.ID, error) {
	txns, err := repo.ListBySecurity(ctx, securityID)
	if err != nil {
		return nil, fmt.Errorf("failed to list the rows of security %s: %w", securityID, err)
	}
	seen := make(map[types.ID]bool)
	var accounts []types.ID
	for _, t := range txns {
		if !seen[t.AccountID] {
			seen[t.AccountID] = true
			accounts = append(accounts, t.AccountID)
		}
	}
	return accounts, nil
}

// sharesHeldOn returns the shares that an account held in a security on a
// date, in the units of today: its rows dated on or before the date, in the
// ledger order, with every recorded split applied as a replay applies it
// (applyDueSplits). A split dated after the date applies too, so these are the
// shares that one more split dated on the date multiplies. The receipt of a
// merger or a spin-off (an exchange row) adds shares. The result is at the
// places that the stored position keeps.
//
// A merger of the security dated on or before the date exchanged every share
// held on its date for its target, and wrote no row of the security, so the
// shares held after its date are only those of the rows after it. They were
// counted as still held (HIGH-17), so the split preview listed an account
// whose shares a merger had exchanged.
func sharesHeldOn(ctx context.Context, repo *Repository, caRepo *CorporateActionRepository, accountID, securityID types.ID, on types.Date) (types.Quantity, error) {
	events, err := holdingEventsFor(ctx, caRepo, securityID)
	if err != nil {
		return types.ZeroQuantity, err
	}
	txns, err := repo.ListByAccount(ctx, accountID, TransactionFilter{SecurityID: &securityID, ToDate: &on})
	if err != nil {
		return types.ZeroQuantity, err
	}
	sortLedger(txns)
	pos := NewPosition(accountID, securityID)
	ei := 0
	for _, t := range txns {
		// A row on an action's date comes before the action.
		for ; ei < len(events) && events[ei].Date.Time().Before(t.Date.Time()); ei++ {
			events[ei].apply(&pos)
		}
		if !t.Shares.Valid {
			continue
		}
		switch {
		case t.removesShares():
			pos.takeShares(t.Shares.Quantity)
		case t.addsShares():
			pos.Shares = pos.Shares.Add(t.Shares.Quantity)
		}
	}
	for ; ei < len(events); ei++ {
		if events[ei].MergesAway && events[ei].Date.Time().After(on.Time()) {
			continue // the shares were still held on the date
		}
		events[ei].apply(&pos)
	}
	return pos.heldShares(), nil
}

// holdingEvent is a recorded corporate action that changes the shares held in
// a security with no row of it: a split multiplies them by its Ratio, and a
// merger of the security (MergesAway) exchanges them all for its target.
type holdingEvent struct {
	Date       types.Date
	Ratio      SplitParams
	MergesAway bool
}

func (e holdingEvent) apply(pos *Position) {
	if e.MergesAway {
		pos.Shares = types.ZeroQuantity
		return
	}
	applySplitToPosition(pos, e.Ratio)
}

// holdingEventsFor returns the splits of the security and the mergers that
// exchanged it, by date. Two on one date keep the order that ListBySecurity
// gives them, which is the order they ran in.
func holdingEventsFor(ctx context.Context, caRepo *CorporateActionRepository, securityID types.ID) ([]holdingEvent, error) {
	actions, err := caRepo.ListBySecurity(ctx, securityID)
	if err != nil {
		return nil, fmt.Errorf("failed to list the corporate actions of the security: %w", err)
	}
	var events []holdingEvent
	for _, ca := range actions {
		switch {
		case isSplitAction(ca.ActionType):
			params, err := ParseSplitParams(ca.Parameters)
			if err != nil {
				return nil, fmt.Errorf("failed to parse split params for action %s: %w", ca.ID, err)
			}
			events = append(events, holdingEvent{Date: ca.ActionDate, Ratio: *params})
		case ca.ActionType == ActionTypeMerger && ca.SecurityID == securityID:
			events = append(events, holdingEvent{Date: ca.ActionDate, MergesAway: true})
		}
	}
	return events, nil
}
