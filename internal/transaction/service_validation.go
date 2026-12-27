package transaction

import (
	"context"
	"errors"
	"fmt"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/types"
)

// Field-level validation and the two guards every write path runs first: the
// account must be open, and a payee's default category is applied before the
// transaction is checked.

// validateTransaction validates a transaction and returns any validation errors.
//
// The row must be in an account of the regular ledger (CheckRegisterAccount),
// and, unless it is void, not dated before the account's opening date.
func (s *Service) validateTransaction(ctx context.Context, transaction *Transaction) error {
	_, err := s.validateInAccount(ctx, transaction)
	return err
}

// validateInAccount is validateTransaction. It also returns the row's account,
// for a caller that has more to check on it.
func (s *Service) validateInAccount(ctx context.Context, transaction *Transaction) (*account.Account, error) {
	if err := validateRestored(ctx, transaction); err != nil {
		return nil, err
	}
	acct, err := s.accountRepo.GetByID(ctx, transaction.AccountID)
	if err != nil {
		return nil, fmt.Errorf("failed to load account for validation: %w", err)
	}
	if err := CheckRegisterAccount(acct); err != nil {
		return nil, err
	}
	// Reject activity dated before the account opened (catches mistyped years
	// such as "0018" for "2018"). Voided rows retain their original date and
	// are not re-validated here.
	if !transaction.IsVoid() {
		if err := acct.ValidateTransactionDate(transaction.Date); err != nil {
			return nil, err
		}
	}
	return acct, nil
}

// CheckRegisterAccount refuses acct as the account of a register row with a
// *NotRegularAccountError when acct keeps its rows on the investment ledger.
// It is the one rule for every write of a new or edited register row:
// Create, CreateWithSplits, Update and UpdateWithSplits (validateTransaction),
// and the save and the post of a schedule (internal/scheduled). An undo
// (validateRestored) does not run it, as it does not run the opening-date
// check: an undo writes back a row as it was.
func CheckRegisterAccount(acct *account.Account) error {
	if acct.Type.IsInvestmentType() {
		return &NotRegularAccountError{AccountID: acct.ID.String(), AccountName: acct.Name, Type: string(acct.Type)}
	}
	return nil
}

// validateRestored is validateTransaction for a row that an undo writes back:
// it does not check the date against the account's opening date. That check
// catches a mistyped year in a date that the user enters. An undo enters no
// date: the row had it, and account.Service.Update can have moved the opening
// date past it since. An undo that refuses stays on top of the undo stack and
// stops every undo under it.
func validateRestored(_ context.Context, transaction *Transaction) error {
	errors := transaction.Validate()
	if errors.HasErrors() {
		return &types.ServiceValidationError{Errors: errors}
	}
	return nil
}

// validateSplit validates a split and returns any validation errors.
func (s *Service) validateSplit(split *Split) error {
	errors := split.Validate()
	if errors.HasErrors() {
		return &types.ServiceValidationError{Errors: errors}
	}
	return nil
}

// validateSplits validates each line (validateSplitLines) and that splits'
// signed sum equals the transaction amount. Mixed-sign lines are allowed:
// each line carries its own sign independent of the parent.
// See SplitCollection.ValidateAgainstTransaction.
func (s *Service) validateSplits(transaction *Transaction, splits []*Split) error {
	if err := s.validateSplitLines(transaction, splits); err != nil {
		return err
	}

	collection := SplitCollection(splits)
	errors := collection.ValidateAgainstTransaction(transaction.Amount)
	if errors.HasErrors() {
		return &types.ServiceValidationError{Errors: errors}
	}

	return nil
}

// validateSplitLines validates each line of splits on its own (Split.Validate),
// and refuses a transfer line that targets the parent's own account. It does
// not check that the lines add up to the parent's amount: an undo writes back
// a row whose lines did not add up before that check covered every edit (see
// checkSplitParentEdit), so it checks the lines with this alone.
func (s *Service) validateSplitLines(transaction *Transaction, splits []*Split) error {
	for _, split := range splits {
		if err := s.validateSplit(split); err != nil {
			return err
		}
		if split.TransferAccountID.Valid && split.TransferAccountID.ID == transaction.AccountID {
			errors := types.ValidationErrors{}
			errors.Add("transfer_account_id",
				(&SelfTransferError{AccountID: transaction.AccountID.String()}).Error())
			return &types.ServiceValidationError{Errors: errors}
		}
	}
	return nil
}

// applyPayeeDefaultCategory sets the transaction category from the payee's default.
func (s *Service) applyPayeeDefaultCategory(ctx context.Context, transaction *Transaction) error {
	if !transaction.HasPayee() {
		return nil
	}

	p, err := s.payeeRepo.GetByID(ctx, transaction.PayeeID.ID)
	if err != nil {
		// Payee not found is not an error here - just skip
		if _, ok := errors.AsType[*dberrors.NotFoundError](err); ok {
			return nil
		}
		return fmt.Errorf("failed to get payee: %w", err)
	}

	if p.HasDefaultCategory() {
		transaction.SetCategory(p.DefaultCategoryID.ID)
	}

	return nil
}

// ensureAccountOpen returns an AccountClosedError when the account is closed.
// A closed account is frozen: no new transactions, edits, deletes, or status
// toggles.
func (s *Service) ensureAccountOpen(ctx context.Context, id types.ID) error {
	acct, err := s.accountRepo.GetByID(ctx, id)
	if err != nil {
		return fmt.Errorf("failed to load account for closed check: %w", err)
	}
	return checkAccountOpen(acct)
}

// checkAccountOpen is ensureAccountOpen for an account that is loaded.
func checkAccountOpen(acct *account.Account) error {
	if acct.IsClosed() {
		return &account.AccountClosedError{ID: acct.ID.String()}
	}
	return nil
}
