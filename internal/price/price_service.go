package price

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// defaultRefreshSleep is the polite delay between consecutive provider
// requests during RefreshPrices.
const defaultRefreshSleep = 200 * time.Millisecond

// Service provides business logic for security price operations.
type Service struct {
	repo         *Repository
	secRepo      *security.Repository
	db           *db.DB
	registry     *ProviderRegistry
	refreshSleep time.Duration
}

// NewService creates a new Service.
func NewService(repo *Repository, secRepo *security.Repository, database *db.DB) *Service {
	return &Service{
		repo:         repo,
		secRepo:      secRepo,
		db:           database,
		registry:     NewProviderRegistry(),
		refreshSleep: defaultRefreshSleep,
	}
}

// ProviderRegistry returns the price provider registry for external registration.
func (s *Service) ProviderRegistry() *ProviderRegistry {
	return s.registry
}

// =============================================================================
// CRUD Operations
// =============================================================================

// AddPrice validates and creates a new security price.
func (s *Service) AddPrice(ctx context.Context, price *Price) error {
	if err := s.validatePrice(price); err != nil {
		return err
	}

	// The check of the security runs in the transaction that writes, so a
	// security hidden or deleted just before gets no price.
	err := s.db.WithTx(ctx, func(tx db.Queryer) error {
		if err := s.checkPriceable(ctx, tx, price.SecurityID); err != nil {
			return err
		}
		return s.repo.WithTx(tx).Create(ctx, price)
	})
	if err != nil {
		if dupErr, ok := errors.AsType[*dberrors.DuplicateError](err); ok {
			return &AlreadyExistsError{
				SecurityID: price.SecurityID.String(),
				Date:       price.Date.String(),
				Detail:     dupErr.Error(),
			}
		}
		return err
	}
	return nil
}

// EditPrice writes the date, price and source of p to the stored row p.ID, in
// one transaction. A new date moves the row. The edit is refused with an
// AlreadyExistsError when the security has another price on the new date, so
// it never overwrites another row, and a row that is no longer stored gives a
// dberrors.NotFoundError.
//
// An edit must not use CreateOrUpdate: that upsert finds its row by the security
// and the date, so an edit to a new date wrote a second row with the edited
// row's ID (a duplicate key), or the price of the row already on that date.
func (s *Service) EditPrice(ctx context.Context, p *Price) error {
	if err := s.validatePrice(p); err != nil {
		return err
	}
	return s.db.WithTx(ctx, func(tx db.Queryer) error {
		if err := s.checkPriceable(ctx, tx, p.SecurityID); err != nil {
			return err
		}
		repo := s.repo.WithTx(tx)
		stored, err := repo.GetByID(ctx, p.ID)
		if err != nil {
			return err
		}
		if stored.SecurityID != p.SecurityID {
			return fmt.Errorf("price %s is a price of another security", p.ID)
		}
		if !stored.Date.Equal(p.Date) {
			_, err := repo.GetBySecurityAndDate(ctx, p.SecurityID, p.Date)
			if err == nil {
				return &AlreadyExistsError{
					SecurityID: p.SecurityID.String(),
					Date:       p.Date.String(),
					Detail:     "another price of the security is stored on that date",
				}
			}
			if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
				return err
			}
		}
		return repo.Update(ctx, p)
	})
}

// GetCurrentPrice returns the most recent price on or before the given date.
func (s *Service) GetCurrentPrice(ctx context.Context, securityID types.ID, asOf types.Date) (*Price, error) {
	return s.repo.GetCurrentPrice(ctx, securityID, asOf)
}

// GetBySecurityAndDate returns the price for a security on an exact date, or a
// dberrors.NotFoundError if none exists. `price delete` uses it to resolve the
// row a (security, date) pair names.
func (s *Service) GetBySecurityAndDate(ctx context.Context, securityID types.ID, date types.Date) (*Price, error) {
	return s.repo.GetBySecurityAndDate(ctx, securityID, date)
}

// GetPriceHistory returns prices for a security within an optional date range.
func (s *Service) GetPriceHistory(ctx context.Context, securityID types.ID, from *types.Date, to *types.Date) ([]*Price, error) {
	return s.repo.GetPriceHistory(ctx, securityID, from, to)
}

// GetLatestPrices returns the most recent price per non-hidden security
// that has any prices, sorted by ticker. Used by the prices view's top-
// level list.
func (s *Service) GetLatestPrices(ctx context.Context) ([]*LatestPrice, error) {
	return s.repo.GetLatestPrices(ctx)
}

// DeletePrice removes a security price by its ID.
func (s *Service) DeletePrice(ctx context.Context, id types.ID) error {
	return s.DeletePrices(ctx, []types.ID{id})
}

// DeletePrices removes the prices with the given IDs, in one transaction: when
// one of them is not stored or cannot be deleted, none is.
func (s *Service) DeletePrices(ctx context.Context, ids []types.ID) error {
	return s.db.WithTx(ctx, func(tx db.Queryer) error {
		repo := s.repo.WithTx(tx)
		for _, id := range ids {
			if err := repo.Delete(ctx, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// BulkImport imports multiple prices with optional overwrite behavior, in one
// transaction: when one price is refused or cannot be stored, none is.
func (s *Service) BulkImport(ctx context.Context, prices []*Price, overwrite bool) (*BulkImportResult, error) {
	for _, p := range prices {
		if err := s.validatePrice(p); err != nil {
			return nil, err
		}
	}

	var result *BulkImportResult
	err := s.db.WithTx(ctx, func(tx db.Queryer) error {
		for _, p := range prices {
			if err := s.checkPriceable(ctx, tx, p.SecurityID); err != nil {
				return err
			}
		}
		var err error
		result, err = s.repo.WithTx(tx).BulkCreate(ctx, prices, overwrite)
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// =============================================================================
// Validation
// =============================================================================

// checkPriceable refuses a price of a security that is not on file, or that is
// hidden. It reads the security in tx, the transaction that writes the price.
func (s *Service) checkPriceable(ctx context.Context, tx db.Queryer, securityID types.ID) error {
	sec, err := s.secRepo.WithTx(tx).GetByID(ctx, securityID)
	if err != nil {
		return err
	}
	if sec.Hidden {
		return &HiddenSecurityError{SecurityID: securityID.String()}
	}
	return nil
}

// validatePrice validates a security price and returns any validation errors.
func (s *Service) validatePrice(price *Price) error {
	errors := price.Validate()
	if errors.HasErrors() {
		return &types.ServiceValidationError{Errors: errors}
	}
	return nil
}
