package investment

import (
	"context"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/wiring"
)

// This file holds the Service type: its repositories, its constructor, the
// transaction plumbing, the four guards every write runs first, and the one
// status setter.
//
// runInTx and healInOwnTx transitively need ALL ten fields, because healInOwnTx
// reaches the rebuild machinery. So any cluster that opens a transaction or heals
// must keep the whole struct — which is what decides who can become their own
// type later. See specs/design-service-decomposition.md section 6.1.

// Service provides business logic for investment transaction operations.
type Service struct {
	repo                *Repository
	accountRepo         *account.Repository
	positionRepo        *PositionRepository
	lotRepo             *LotRepository
	transactionLotRepo  *TransactionLotRepository
	priceRepo           *price.Repository
	corporateActionRepo *CorporateActionRepository
	db                  *db.DB
	tx                  db.Queryer // nil outside a transaction

	// sentBases is the pass of keepSentBases that runs on a bound service, and
	// nil when none does. A change that it runs does not snapshot the bases
	// again half way through, and an edit moves a lot through it
	// (replayOntoLot).
	sentBases *sentBasisRun
}

// NewService creates a new Service. Every argument is required, and NewService
// panics when one is nil (wiring.Require): a trade writes its auto price
// through priceRepo, and the guards of a lot sale, a reversal and a replay
// read the corporate actions through corporateActionRepo.
func NewService(
	repo *Repository,
	accountRepo *account.Repository,
	positionRepo *PositionRepository,
	lotRepo *LotRepository,
	transactionLotRepo *TransactionLotRepository,
	priceRepo *price.Repository,
	corporateActionRepo *CorporateActionRepository,
	database *db.DB,
) *Service {
	wiring.Require("investment.NewService", map[string]any{
		"repo":                repo,
		"accountRepo":         accountRepo,
		"positionRepo":        positionRepo,
		"lotRepo":             lotRepo,
		"transactionLotRepo":  transactionLotRepo,
		"priceRepo":           priceRepo,
		"corporateActionRepo": corporateActionRepo,
		"database":            database,
	})
	return &Service{
		repo:                repo,
		accountRepo:         accountRepo,
		positionRepo:        positionRepo,
		lotRepo:             lotRepo,
		transactionLotRepo:  transactionLotRepo,
		priceRepo:           priceRepo,
		corporateActionRepo: corporateActionRepo,
		db:                  database,
	}
}

// InTx returns a copy of the service bound to tx, with every repository field
// rebound to the same transaction so all writes join one atomic unit. The
// original service is unchanged and remains safe for non-transactional use.
func (s *Service) InTx(tx db.Queryer) *Service {
	c := *s
	c.tx = tx
	c.sentBases = nil
	c.repo = s.repo.WithTx(tx)
	c.accountRepo = s.accountRepo.WithTx(tx)
	c.positionRepo = s.positionRepo.WithTx(tx)
	c.lotRepo = s.lotRepo.WithTx(tx)
	c.transactionLotRepo = s.transactionLotRepo.WithTx(tx)
	c.priceRepo = s.priceRepo.WithTx(tx)
	c.corporateActionRepo = s.corporateActionRepo.WithTx(tx)
	return &c
}

// runInTx begins a new transaction if the service is unbound, or joins the
// already-bound transaction. This is what makes service methods composable
// without savepoints: an outer flow binds once, inner calls join. A bound
// service must never reach db.WithTx (nesting would deadlock the mutex).
func (s *Service) runInTx(ctx context.Context, fn func(b *Service) error) error {
	if s.tx != nil {
		return fn(s) // already bound — join the caller's tx
	}
	return s.db.WithTx(ctx, func(tx db.Queryer) error {
		return fn(s.InTx(tx))
	})
}

// inOwnTx is runInTx for a write that gives a result. A write that heals first
// (healInOwnTx) calls itself through it once the heal is committed: it then
// reads everything that decides what it writes in the transaction of the
// write. The checks that it made before the heal only keep a refused write
// from committing the heal.
func inOwnTx[T any](ctx context.Context, s *Service, write func(b *Service) (T, error)) (T, error) {
	var out T
	if err := s.runInTx(ctx, func(b *Service) error {
		var err error
		out, err = write(b)
		return err
	}); err != nil {
		var none T
		return none, err
	}
	return out, nil
}

// healInOwnTx runs syncPositionAndLots for (accountID, securityID) in its own
// committed transaction, before a trade's transaction is opened. The heal is
// idempotent repair — committing it is desirable even when the trade then
// fails, and it keeps the trade tx small.
//
// When the service is already tx-bound (a trade invoked from update_edit's
// reverse/re-create flow), the re-heal is skipped: the outermost entry point
// healed before opening the main tx, and the in-tx state is being mutated
// deliberately.
func (s *Service) healInOwnTx(ctx context.Context, accountID, securityID types.ID) error {
	if s.tx != nil {
		return nil // bound — the outermost entry point already healed
	}
	return s.db.WithTx(ctx, func(tx db.Queryer) error {
		return s.InTx(tx).syncPositionAndLots(ctx, accountID, securityID)
	})
}

// The four guards below delegate to the package-level forms in guards.go, which
// CounterpartService shares. Each passes THIS service's account repository, so a
// guard called on a tx-bound service reads that transaction's view.

// requireInvestmentAccount verifies that the given account exists, is an
// investment account, and is not closed.
func (s *Service) requireInvestmentAccount(ctx context.Context, accountID types.ID) error {
	return requireOpenInvestmentAccount(ctx, s.accountRepo, accountID)
}

// ensureAccountOpen returns an AccountClosedError when the account is closed.
func (s *Service) ensureAccountOpen(ctx context.Context, accountID types.ID) error {
	return requireOpenAccount(ctx, s.accountRepo, accountID)
}

// getInvestmentAccount retrieves and validates that the account is an investment account.
func (s *Service) getInvestmentAccount(ctx context.Context, accountID types.ID) (*account.Account, error) {
	return loadInvestmentAccount(ctx, s.accountRepo, accountID)
}

// validateTransaction validates an investment transaction and returns any validation errors.
// A new row that moves shares is also refused when a corporate action that is
// already recorded cannot be given to it (refuseRowBlockedByAction). Every new
// share row, and the row that an edit writes, comes through here.
func (s *Service) validateTransaction(ctx context.Context, txn *Transaction) error {
	if err := validateInvestmentTransaction(ctx, s.accountRepo, txn); err != nil {
		return err
	}
	return s.refuseRowBlockedByAction(ctx, txn)
}

// SetClearedStatus marks an investment transaction cleared or pending. It is the
// service-layer chokepoint for the register's cleared toggle, so the
// closed-account freeze gate applies here (a closed account is frozen), and so
// does the refusal of a reconciled row. It writes only the status column
// (Repository.UpdateStatus), in one transaction with the reads of its guards,
// so it cannot write old values over a change of the row made after a read.
func (s *Service) SetClearedStatus(ctx context.Context, txnID types.ID, cleared bool) error {
	return s.runInTx(ctx, func(b *Service) error { return b.setClearedStatus(ctx, txnID, cleared) })
}

// setClearedStatus is the body of SetClearedStatus, on the service bound to its
// transaction.
func (s *Service) setClearedStatus(ctx context.Context, txnID types.ID, cleared bool) error {
	txn, err := s.repo.GetByID(ctx, txnID)
	if err != nil {
		return err
	}
	if err := s.ensureAccountOpen(ctx, txn.AccountID); err != nil {
		return err
	}
	if err := refuseReconciled(txn); err != nil {
		return err
	}
	status := TransactionStatusPending
	if cleared {
		status = TransactionStatusCleared
	}
	return s.repo.UpdateStatus(ctx, txn.ID, status)
}
