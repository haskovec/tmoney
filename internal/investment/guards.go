package investment

import (
	"context"
	"fmt"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/types"
)

// The guards every investment write runs before it touches a row.
//
// They are package-level functions taking the account repository rather than
// methods, because two types need them: Service, which owns trades and heal, and
// CounterpartService, which owns the investment side of a transfer line. Making
// them free functions is what lets the second type exist without either holding
// the first or copying forty lines of guard.
//
// Each takes the repository the CALLER is bound to, so a guard inside a
// transaction reads that transaction's view.

// loadInvestmentAccount retrieves an account and verifies it is an investment
// account. It does NOT check whether the account is closed: read and maintenance
// paths use it directly and stay ungated.
func loadInvestmentAccount(ctx context.Context, accountRepo *account.Repository, accountID types.ID) (*account.Account, error) {
	acct, err := accountRepo.GetByID(ctx, accountID)
	if err != nil {
		return nil, fmt.Errorf("failed to get account: %w", err)
	}

	if !acct.Type.IsInvestmentType() {
		return nil, &account.NotInvestmentError{
			AccountID: accountID.String(),
			Type:      string(acct.Type),
		}
	}

	return acct, nil
}

// requireOpenInvestmentAccount verifies that the given account exists, is an
// investment account, and is not closed. It is the write-path guard — only
// mutation methods call it, which is why the closed check belongs here.
func requireOpenInvestmentAccount(ctx context.Context, accountRepo *account.Repository, accountID types.ID) error {
	acct, err := loadInvestmentAccount(ctx, accountRepo, accountID)
	if err != nil {
		return err
	}
	if acct.IsClosed() {
		return &account.AccountClosedError{ID: accountID.String()}
	}
	return nil
}

// requireOpenAccount returns an AccountClosedError when the account is closed.
// Used by mutation paths that hold only an account ID (e.g. DeleteTransaction);
// it deliberately does NOT funnel through loadInvestmentAccount, so read and
// maintenance paths remain ungated.
func requireOpenAccount(ctx context.Context, accountRepo *account.Repository, accountID types.ID) error {
	acct, err := accountRepo.GetByID(ctx, accountID)
	if err != nil {
		return fmt.Errorf("failed to load account for closed check: %w", err)
	}
	if acct.IsClosed() {
		return &account.AccountClosedError{ID: accountID.String()}
	}
	return nil
}

// validateInvestmentTransaction validates an investment transaction and returns
// any validation errors.
func validateInvestmentTransaction(ctx context.Context, accountRepo *account.Repository, txn *Transaction) error {
	if err := validateRestoredInvestmentTransaction(ctx, accountRepo, txn); err != nil {
		return err
	}
	// Reject activity dated before the account opened (catches mistyped years
	// such as "0018" for "2018"). Corporate-action Exchange rows carry the
	// action date and are written via the repository, not this path, so they
	// are never seen here; the type guard is belt-and-suspenders.
	if txn.Type != TransactionTypeExchange {
		acct, err := accountRepo.GetByID(ctx, txn.AccountID)
		if err != nil {
			return fmt.Errorf("failed to load account for date validation: %w", err)
		}
		if err := acct.ValidateTransactionDate(txn.Date); err != nil {
			return err
		}
	}
	return nil
}

// validateRestoredInvestmentTransaction is validateInvestmentTransaction for a
// row that an undo writes back: it does not check the date against the
// account's opening date. That check catches a mistyped year in a date that
// the user enters. An undo enters no date: the row had it, and
// account.Service.Update can have moved the opening date past it since. An
// undo that refuses stays on top of the undo stack and stops every undo under
// it. accountRepo is not read; it gives the function the signature of
// validateInvestmentTransaction.
func validateRestoredInvestmentTransaction(_ context.Context, _ *account.Repository, txn *Transaction) error {
	errors := txn.Validate()
	if errors.HasErrors() {
		return &types.ServiceValidationError{Errors: errors}
	}
	return nil
}

// refuseLotSaleBeforeAction refuses a sell, fee liquidation or share transfer
// that takes shares from lots on or before the date of a split or spin-off of
// the security that has already run. The action changed the open lots in
// place: a split put their shares and cost in post-split units, and a spin-off
// moved part of their cost to the new security. A row dated before the action
// is in the units and at the cost of before it, so the lots cannot give it the
// right shares or the right cost basis (CRIT-08). A row on the action's date
// comes before the action, as in a replay. An edit re-creates its row through
// the same path, so an edit of such a row is refused too, and its transaction
// rolls the reversal back.
//
// caRepo is the repository the caller is bound to, so a guard inside a
// transaction reads that transaction's view.
func refuseLotSaleBeforeAction(ctx context.Context, caRepo *CorporateActionRepository, txnType TransactionType, securityID types.ID, date types.Date) error {
	actions, err := caRepo.ListBySecurity(ctx, securityID)
	if err != nil {
		return fmt.Errorf("failed to list corporate actions: %w", err)
	}
	// ListBySecurity orders by action date, so the first match is the
	// earliest action that the row is not after.
	for _, ca := range actions {
		if ca.SecurityID != securityID {
			continue // the security is this action's target, not its subject
		}
		switch ca.ActionType {
		case ActionTypeSplit, ActionTypeReverseSplit, ActionTypeSpinOff:
		default:
			continue
		}
		if ca.ActionDate.Time().Before(date.Time()) {
			continue
		}
		return &LotSaleBeforeCorporateActionError{
			TxnType:    txnType,
			Date:       date,
			ActionType: ca.ActionType,
			ActionDate: ca.ActionDate,
		}
	}
	return nil
}
