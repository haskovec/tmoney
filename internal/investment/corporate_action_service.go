package investment

import (
	"context"
	"fmt"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// This file holds the CorporateActionService type: its repositories, its
// constructor, the join-if-bound transaction triad, the plain list reads, and the
// one predicate that decides whether an account tracks a security by lot.
//
// The four event families live in sibling corporate_action_*.go files. The type
// holds no investment.Service. It shares eight repositories with it, and a split
// borrows the Service's ledger replay through ledger(), on the same repositories
// and the same transaction.

// CorporateActionService provides business logic for corporate action operations.
type CorporateActionService struct {
	caRepo             *CorporateActionRepository
	lotRepo            *LotRepository
	transactionLotRepo *TransactionLotRepository
	positionRepo       *PositionRepository
	priceRepo          *price.Repository
	invRepo            *Repository
	secRepo            *security.Repository
	accountRepo        *account.Repository
	db                 *db.DB
	tx                 db.Queryer // nil outside a transaction
}

// NewCorporateActionService creates a new CorporateActionService.
func NewCorporateActionService(
	caRepo *CorporateActionRepository,
	lotRepo *LotRepository,
	transactionLotRepo *TransactionLotRepository,
	positionRepo *PositionRepository,
	priceRepo *price.Repository,
	invRepo *Repository,
	secRepo *security.Repository,
	accountRepo *account.Repository,
	database *db.DB,
) *CorporateActionService {
	return &CorporateActionService{
		caRepo:             caRepo,
		lotRepo:            lotRepo,
		transactionLotRepo: transactionLotRepo,
		positionRepo:       positionRepo,
		priceRepo:          priceRepo,
		invRepo:            invRepo,
		secRepo:            secRepo,
		accountRepo:        accountRepo,
		db:                 database,
	}
}

// InTx returns a copy of the service bound to tx, with every repository field
// rebound to the same transaction so an action's whole write-set joins one
// atomic unit. The original service is unchanged and remains safe for
// non-transactional use.
func (s *CorporateActionService) InTx(tx db.Queryer) *CorporateActionService {
	c := *s
	c.tx = tx
	c.caRepo = s.caRepo.WithTx(tx)
	c.lotRepo = s.lotRepo.WithTx(tx)
	c.transactionLotRepo = s.transactionLotRepo.WithTx(tx)
	c.positionRepo = s.positionRepo.WithTx(tx)
	c.priceRepo = s.priceRepo.WithTx(tx)
	c.invRepo = s.invRepo.WithTx(tx)
	c.secRepo = s.secRepo.WithTx(tx)
	c.accountRepo = s.accountRepo.WithTx(tx)
	return &c
}

// ledger returns the investment Service on this service's repositories and
// transaction. A split uses its replay to rebuild the positions of the
// accounts that do not track lots, and its keepSentBases to move the basis of
// a later share transfer, so a split gives the result that the heal gives.
func (s *CorporateActionService) ledger() *Service {
	return &Service{
		repo:                s.invRepo,
		accountRepo:         s.accountRepo,
		positionRepo:        s.positionRepo,
		lotRepo:             s.lotRepo,
		transactionLotRepo:  s.transactionLotRepo,
		priceRepo:           s.priceRepo,
		corporateActionRepo: s.caRepo,
		db:                  s.db,
		tx:                  s.tx,
	}
}

// replayActionPositions replays the average-cost position of each account
// in each security once a merger or a spin-off, or its reversal, has written
// its rows and its audit row: the result that the heal gives (replayGate). The
// steps that the action wrote can round the average cost on another path. An
// account that tracks lots, and a position that no replay rebuilds, keep what
// the action wrote.
func (s *CorporateActionService) replayActionPositions(ctx context.Context, accountIDs []types.ID, securityIDs ...types.ID) error {
	led := s.ledger()
	for _, id := range accountIDs {
		acct, err := led.getInvestmentAccount(ctx, id)
		if err != nil {
			return err
		}
		if acct.TrackLots {
			continue
		}
		for _, securityID := range securityIDs {
			if _, err := led.replayToPosition(ctx, acct, securityID); err != nil {
				return fmt.Errorf("failed to replay the position of account %q: %w", acct.Name, err)
			}
		}
	}
	return nil
}

// runInTx begins a new transaction if the service is unbound, or joins the
// already-bound transaction. A corporate action's full write-set — the biggest
// in the app (loops over lots/positions/prices plus minted rows) — commits once
// or not at all.
func (s *CorporateActionService) runInTx(ctx context.Context, fn func(b *CorporateActionService) error) error {
	if s.tx != nil {
		return fn(s) // already bound — join the caller's tx
	}
	return s.db.WithTx(ctx, func(tx db.Queryer) error {
		return fn(s.InTx(tx))
	})
}

// ListBySecurity retrieves all corporate actions for a security (as source or target).
func (s *CorporateActionService) ListBySecurity(ctx context.Context, securityID types.ID) ([]*CorporateAction, error) {
	return s.caRepo.ListBySecurity(ctx, securityID)
}

// ListAll retrieves every corporate action in the database.
func (s *CorporateActionService) ListAll(ctx context.Context) ([]*CorporateAction, error) {
	return s.caRepo.ListAll(ctx)
}

// accountUsesLotsFor reports whether the account holds (or held) the security
// via lots, so its lots were already processed by the lot path. Share-creating
// corporate actions (merger, spin-off) skip such an account in their position
// path, or they would create the shares twice. An account that tracks lots has no position (HIGH-15), but an
// enable-lots that failed part way before HIGH-13 left an account with both.
func (s *CorporateActionService) accountUsesLotsFor(ctx context.Context, accountID, securityID types.ID) (bool, error) {
	lots, err := s.lotRepo.ListByAccountAndSecurity(ctx, accountID, securityID, true)
	if err != nil {
		return false, err
	}
	return len(lots) > 0, nil
}
