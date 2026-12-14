package transaction

import (
	"fmt"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/types"
)

// Field-level validation and the two guards every write path runs first: the
// account must be open, and a payee's default category is applied before the
// transaction is checked.

// validateTransaction validates a transaction and returns any validation errors.
func (s *Service) validateTransaction(transaction *Transaction) error {
	if err := validateRestored(transaction); err != nil {
		return err
	}
	// Reject activity dated before the account opened (catches mistyped years
	// such as "0018" for "2018"). Voided rows retain their original date and
	// are not re-validated here.
	if !transaction.IsVoid() {
		acct, err := s.accountRepo.GetByID(transaction.AccountID)
		if err != nil {
			return fmt.Errorf("failed to load account for date validation: %w", err)
		}
		if err := acct.ValidateTransactionDate(transaction.Date); err != nil {
			return err
		}
	}
	return nil
}

// validateRestored is validateTransaction for a row that an undo writes back:
// it does not check the date against the account's opening date. That check
// catches a mistyped year in a date that the user enters. An undo enters no
// date: the row had it, and account.Service.Update can have moved the opening
// date past it since. An undo that refuses stays on top of the undo stack and
// stops every undo under it.
func validateRestored(transaction *Transaction) error {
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
func (s *Service) applyPayeeDefaultCategory(transaction *Transaction) error {
	if s.payeeRepo == nil || !transaction.HasPayee() {
		return nil
	}

	p, err := s.payeeRepo.GetByID(transaction.PayeeID.ID)
	if err != nil {
		// Payee not found is not an error here - just skip
		if _, ok := err.(*dberrors.NotFoundError); ok {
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
// toggles. It is nil-tolerant for test fixtures constructed without an
// accountRepo (matching targetIsInvestment); the production wiring always
// passes a real repository.
func (s *Service) ensureAccountOpen(id types.ID) error {
	if s.accountRepo == nil {
		return nil
	}
	acct, err := s.accountRepo.GetByID(id)
	if err != nil {
		return fmt.Errorf("failed to load account for closed check: %w", err)
	}
	if acct.IsClosed() {
		return &account.AccountClosedError{ID: id.String()}
	}
	return nil
}
