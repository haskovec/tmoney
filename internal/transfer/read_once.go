package transfer

import (
	"context"
	"sort"

	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// accountRows holds the rows of the accounts that a ReadOnce service was asked
// for, each account as one read gave it.
type accountRows struct {
	bank map[types.ID][]*transaction.Transaction
	inv  map[types.ID][]*investment.Transaction
}

// ReadOnce returns a copy of the service that reads the accounts, and the rows
// of each account that it looks for another side in, one time and then answers
// from memory. It is for the checks of an import preview (CheckFromRow and
// CheckImportLine), which ask for each row of a file. The copy does not see a
// later write, so make a new one for each preview. One goroutine at a time can
// use it.
//
// InTx on the copy gives a service that reads the database each time.
func (s *Service) ReadOnce() *Service {
	c := *s
	c.accountRepo = s.accountRepo.ReadOnce()
	c.once = &accountRows{
		bank: make(map[types.ID][]*transaction.Transaction),
		inv:  make(map[types.ID][]*investment.Transaction),
	}
	return &c
}

// bankRows gives the rows of a bank account from first to last, the newest
// first.
func (s *Service) bankRows(ctx context.Context, id types.ID, first, last types.Date) ([]*transaction.Transaction, error) {
	if s.once == nil {
		return s.txnRepo.ListByAccountAndDateRange(ctx, id, first, last)
	}
	rows, ok := s.once.bank[id]
	if !ok {
		var err error
		if rows, err = s.txnRepo.ListByAccount(ctx, id); err != nil {
			return nil, err
		}
		s.once.bank[id] = rows
	}
	return inDates(rows, func(r *transaction.Transaction) types.Date { return r.Date }, first, last), nil
}

// investmentRows is bankRows for an investment account.
func (s *Service) investmentRows(ctx context.Context, id types.ID, first, last types.Date) ([]*investment.Transaction, error) {
	if s.once == nil {
		return s.invRepo.ListByAccount(ctx, id, investment.TransactionFilter{FromDate: &first, ToDate: &last})
	}
	rows, ok := s.once.inv[id]
	if !ok {
		var err error
		if rows, err = s.invRepo.ListByAccount(ctx, id, investment.TransactionFilter{}); err != nil {
			return nil, err
		}
		s.once.inv[id] = rows
	}
	return inDates(rows, func(r *investment.Transaction) types.Date { return r.Date }, first, last), nil
}

// inDates gives the part of rows, which are in order with the newest first,
// that is dated from first to last.
func inDates[T any](rows []T, date func(T) types.Date, first, last types.Date) []T {
	from := sort.Search(len(rows), func(i int) bool { return !date(rows[i]).After(last) })
	to := sort.Search(len(rows), func(i int) bool { return date(rows[i]).Before(first) })
	if from >= to {
		return nil
	}
	return rows[from:to]
}
