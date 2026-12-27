package transaction

import (
	"context"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/wiring"
)

// This file holds the Service type itself: its dependencies, its constructor, and
// the join-if-bound transaction triad (InTx / q / RunInTx) every other file in the
// package relies on. The behavior is spread across sibling service_*.go files;
// they are all methods on this one type, which the package deliberately does not
// split (see specs/design-service-decomposition.md section 3 for why).

// InvestmentCounterpartPort is how transaction.Service mints, finds, deletes and
// amends the investment_transactions row that is the counterpart of a transfer
// LINE inside a multi-line split (e.g. a paycheck → 401k contribution line, an
// auto-deposit to a brokerage).
//
// Whole-transaction transfers do NOT come through here — internal/transfer owns
// those and writes both ledgers directly. This port exists only because the
// split lifecycle stays in this package, and a split's counterpart must commit
// in the same transaction as the split row itself.
//
// It replaces InvestmentCashCounterpartAdapter. Two changes:
//
//  1. The transaction is an explicit db.Queryer PARAMETER, not a bound-copy
//     return. The old CounterpartInTx had to name
//     transaction.InvestmentCashCounterpartAdapter as its return type, and that
//     single reference is what forced internal/investment to import
//     internal/transaction. Passing the Queryer per call removes the last
//     cross-package type reference — and with it the CounterpartInTx naming
//     hack, which existed only because investment.Service already had an
//     InTx(tx) *Service and Go forbids two methods sharing a name.
//  2. It is injected at construction, not set afterwards. Once
//     investment.NewService no longer takes a *transaction.Repository, the
//     construction order inverts freely: build investmentSvc, then txnSvc with
//     the port. SetInvestmentCounterpart is gone.
//
// db.Queryer remains the only vocabulary shared across the boundary, which is
// exactly why it lives in internal/db.
//
// A nil port means transfer LINES targeting an investment account are refused
// (ensureTransferTargetRoutable) rather than written as a malformed regular row.
type InvestmentCounterpartPort interface {
	// CreateCounterpart mints the investment-side row on q. amount carries the
	// sign in the destination frame (positive = cash arriving, negative = cash
	// leaving); the caller provides the shared transferID. status is the row's
	// status, and "" gives a new row's status. rowID is the ID of the new row,
	// and zero mints one. An undo passes the status and the ID of the row that
	// it writes back, and then the date is not checked against the account's
	// opening date (see validateRestored). Returns the new row's ID.
	CreateCounterpart(ctx context.Context,
		q db.Queryer,
		invAcctID, otherAcctID types.ID,
		date types.Date,
		amount types.Money,
		memo, status string,
		transferID types.ID,
		rowID types.ID,
	) (types.ID, error)

	// CheckCounterpart returns the error that CreateCounterpart gives for a
	// new row (no rowID) with these values, or nil. It reads only accounts,
	// from accounts: a ReadOnce service gives a repository that reads them one
	// time.
	CheckCounterpart(ctx context.Context, accounts *account.Repository, invAcctID, otherAcctID types.ID, date types.Date, amount types.Money) error

	// FindCounterpart returns the investment row linked to transferID.
	// found=false means no investment-side row exists for it (the counterpart
	// may be on the regular table, or none was ever minted).
	FindCounterpart(ctx context.Context, q db.Queryer, transferID types.ID) (rowID types.ID, reconciled bool, found bool, err error)

	// ReadCounterpart returns the date, the memo and the status of the
	// investment row rowID, read on q: the values of the row that its transfer
	// line does not give. An undo keeps them, so that the row it writes back is
	// the row that was removed.
	ReadCounterpart(ctx context.Context, q db.Queryer, rowID types.ID) (date types.Date, memo, status string, err error)

	// DeleteCounterpart removes the investment row by ID. It refuses a row in
	// a closed account.
	DeleteCounterpart(ctx context.Context, q db.Queryer, rowID types.ID) error

	// UpdateCounterpartAmount mirrors a transfer-line amount edit onto the
	// investment row. newAmount is in the destination frame. It refuses a row
	// in a closed account.
	UpdateCounterpartAmount(ctx context.Context, q db.Queryer, rowID types.ID, newAmount types.Money) error

	// UpdateCounterpartDate moves the investment row to date: the parent of
	// its transfer line moved to that date, or, with restore, an undo writes
	// back the row's own date. It refuses a row in a closed account, or,
	// without restore, a date before the account's opening date (see
	// validateRestored). The caller refuses a reconciled row first.
	UpdateCounterpartDate(ctx context.Context, q db.Queryer, rowID types.ID, date types.Date, restore bool) error
}

// Service provides business logic for transaction operations.
type Service struct {
	txnRepo               *Repository
	splitRepo             *SplitRepository
	payeeRepo             *payee.Repository
	accountRepo           *account.Repository
	investmentCounterpart InvestmentCounterpartPort
	db                    *db.DB
	tx                    db.Queryer // nil outside a transaction
}

// NewService creates a new Service.
//
// Every argument but investmentCounterpart is required, and NewService panics
// when one is nil (wiring.Require): the write paths read the account for the
// closed-account, opening-date and currency guards and the payee for its
// default category. investmentCounterpart may be nil in a service that never
// meets an investment account; a write or a read of a transfer line whose
// counterpart is in an investment account then refuses with
// NoInvestmentCounterpartError.
func NewService(
	txnRepo *Repository,
	splitRepo *SplitRepository,
	payeeRepo *payee.Repository,
	accountRepo *account.Repository,
	investmentCounterpart InvestmentCounterpartPort,
	database *db.DB,
) *Service {
	wiring.Require("transaction.NewService", map[string]any{
		"txnRepo":     txnRepo,
		"splitRepo":   splitRepo,
		"payeeRepo":   payeeRepo,
		"accountRepo": accountRepo,
		"database":    database,
	})
	return &Service{
		txnRepo:               txnRepo,
		splitRepo:             splitRepo,
		payeeRepo:             payeeRepo,
		accountRepo:           accountRepo,
		investmentCounterpart: investmentCounterpart,
		db:                    database,
	}
}

// InTx returns a copy of the service bound to tx, with every repository field
// and the investment-counterpart adapter rebound to the same transaction so all
// writes join one atomic unit. The original service is unchanged and remains
// safe for non-transactional use.
func (s *Service) InTx(tx db.Queryer) *Service {
	c := *s
	c.tx = tx
	c.txnRepo = s.txnRepo.WithTx(tx)
	c.splitRepo = s.splitRepo.WithTx(tx)
	c.payeeRepo = s.payeeRepo.WithTx(tx)
	c.accountRepo = s.accountRepo.WithTx(tx)
	return &c
}

// ReadOnce returns a copy of the service that reads the accounts one time and
// then answers from memory. It is for the checks of an import preview
// (CheckCreate, CheckCreateWithSplits, CheckImportMatch and CheckImportLeg),
// which ask for each row of a file. The copy does not see a later write, so
// make a new one for each preview. One goroutine at a time can use it.
//
// InTx on the copy gives a service that reads the database each time.
func (s *Service) ReadOnce() *Service {
	c := *s
	c.accountRepo = s.accountRepo.ReadOnce()
	return &c
}

// q returns the active Queryer for ad-hoc service-level SQL: the bound
// transaction if any, else the live connection. A bound service must not
// query the pool directly — a pool read would miss the transaction's own
// uncommitted writes, and a pool write would escape its atomicity.
func (s *Service) q() db.Queryer {
	if s.tx != nil {
		return s.tx
	}
	return s.db.Conn()
}

// RunInTx begins a new transaction if the service is unbound, or joins the
// already-bound transaction. This is what makes service methods composable
// without savepoints: an outer flow binds once, inner calls join. A bound
// service must never reach db.WithTx (nesting would deadlock the mutex).
func (s *Service) RunInTx(ctx context.Context, fn func(b *Service) error) error {
	if s.tx != nil {
		return fn(s) // already bound — join the caller's tx
	}
	return s.db.WithTx(ctx, func(tx db.Queryer) error {
		return fn(s.InTx(tx))
	})
}
