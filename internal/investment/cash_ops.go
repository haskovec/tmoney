package investment

import (
	"fmt"

	"github.com/haskovec/tmoney/internal/types"
)

// Cash-only activity in an investment account: money in, money out, and the two
// income shapes that add cash without touching a position.
//
// None of these opens a transaction of its own — a single row is written per call.
//
// The cash balance is allowed to go negative: a withdrawal or a fee never
// blocks on the running balance, so historical data entry isn't
// ordering-sensitive.

// Deposit creates a deposit transaction that increases the cash position in an investment account.
func (s *Service) Deposit(accountID types.ID, date types.Date, amount types.Money, memo string) (*Transaction, error) {
	return s.cashOp(TransactionTypeDeposit, accountID, types.NullableID{}, date, amount, memo, types.Now())
}

// Withdrawal creates a withdrawal transaction that decreases the cash position in an investment account.
func (s *Service) Withdrawal(accountID types.ID, date types.Date, amount types.Money, memo string) (*Transaction, error) {
	return s.cashOp(TransactionTypeWithdrawal, accountID, types.NullableID{}, date, amount, memo, types.Now())
}

// Interest creates an interest transaction that increases the cash position in an investment account.
func (s *Service) Interest(accountID types.ID, date types.Date, amount types.Money, memo string) (*Transaction, error) {
	return s.cashOp(TransactionTypeInterest, accountID, types.NullableID{}, date, amount, memo, types.Now())
}

// Fee creates a fee transaction that decreases the cash position in an investment account.
func (s *Service) Fee(accountID types.ID, date types.Date, amount types.Money, memo string) (*Transaction, error) {
	return s.cashOp(TransactionTypeFee, accountID, types.NullableID{}, date, amount, memo, types.Now())
}

// Dividend creates a cash dividend transaction that increases the cash position.
// The security and share count are unchanged. The amount is stored as positive (adds cash).
func (s *Service) Dividend(accountID types.ID, securityID types.ID, date types.Date, amount types.Money, memo string) (*Transaction, error) {
	return s.cashOp(TransactionTypeDividend, accountID, types.NullableID{ID: securityID, Valid: true}, date, amount, memo, types.Now())
}

// cashOp writes one cash-only row. amount is a magnitude: a withdrawal and a
// fee store it negative, the other types positive. placedAt is the row's
// CreatedAt, which orders it among the rows of its date in the register; an
// edit that keeps the date keeps the old row's place.
func (s *Service) cashOp(txnType TransactionType, accountID types.ID, securityID types.NullableID, date types.Date, amount types.Money, memo string, placedAt types.Timestamp) (*Transaction, error) {
	if s.tx == nil {
		return inOwnTx(s, func(b *Service) (*Transaction, error) {
			return b.cashOp(txnType, accountID, securityID, date, amount, memo, placedAt)
		})
	}
	if err := s.requireInvestmentAccount(accountID); err != nil {
		return nil, err
	}
	if !amount.IsPositive() {
		return nil, &NonPositiveAmountError{Amount: amount}
	}
	if txnType == TransactionTypeWithdrawal || txnType == TransactionTypeFee {
		amount = amount.Neg()
	}

	txn := NewTransaction(accountID, date, txnType, amount)
	txn.CreatedAt = placedAt
	txn.SecurityID = securityID
	if memo != "" {
		txn.SetMemo(memo)
	}
	if err := s.validateTransaction(txn); err != nil {
		return nil, err
	}
	if err := s.repo.Create(txn); err != nil {
		return nil, fmt.Errorf("failed to create %s transaction: %w", txnType, err)
	}
	return txn, nil
}
