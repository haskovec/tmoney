package security

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/types"
)

// OpenLotChecker checks if a security has open lots across any account.
type OpenLotChecker interface {
	HasOpenLots(ctx context.Context, securityID types.ID) (bool, error)
}

// OpenPositionChecker checks if a security has non-zero positions across any account.
type OpenPositionChecker interface {
	HasOpenPositions(ctx context.Context, securityID types.ID) (bool, error)
}

// Service provides business logic for security operations.
type Service struct {
	repo *Repository
	db   *db.DB
	// lotChecker and positionChecker give the checker that reads in tx. Each
	// is nil when the service was built without it.
	lotChecker      func(tx db.Queryer) OpenLotChecker
	positionChecker func(tx db.Queryer) OpenPositionChecker
}

// NewService creates a new Service.
func NewService(repo *Repository, database *db.DB, opts ...ServiceOption) *Service {
	s := &Service{
		repo: repo,
		db:   database,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// ServiceOption configures optional dependencies for the security Service.
type ServiceOption func(*Service)

// txBinder is a repository that WithTx binds to a transaction. C is the type
// that WithTx gives.
type txBinder[C any] interface {
	WithTx(tx db.Queryer) C
}

// WithLotChecker sets the lot checker for position validation. Hide binds it
// to the transaction that hides the security.
func WithLotChecker[C OpenLotChecker](checker txBinder[C]) ServiceOption {
	return func(s *Service) {
		s.lotChecker = func(tx db.Queryer) OpenLotChecker { return checker.WithTx(tx) }
	}
}

// WithPositionChecker sets the position checker for position validation. Hide
// binds it to the transaction that hides the security.
func WithPositionChecker[C OpenPositionChecker](checker txBinder[C]) ServiceOption {
	return func(s *Service) {
		s.positionChecker = func(tx db.Queryer) OpenPositionChecker { return checker.WithTx(tx) }
	}
}

// =============================================================================
// CRUD Operations
// =============================================================================

// Create validates and creates a new security.
func (s *Service) Create(ctx context.Context, security *Security) error {
	security.ISIN = NormalizeISIN(security.ISIN)
	if err := s.validateSecurity(security); err != nil {
		return err
	}
	return s.db.WithTx(ctx, func(tx db.Queryer) error {
		return s.repo.WithTx(tx).Create(ctx, security)
	})
}

// GetByID retrieves a security by its ID.
func (s *Service) GetByID(ctx context.Context, id types.ID) (*Security, error) {
	return s.repo.GetByID(ctx, id)
}

// GetByTicker finds the one security that a ticker names, in currency when
// that is not empty. A ticker can be on file once per currency. With no
// currency, a ticker that more than one visible security has is an
// *AmbiguousTickerError and never a guess: a trade or a price on the wrong
// one gives wrong values. A hidden security is found only when no visible one
// matches. No match is a *dberrors.NotFoundError.
func (s *Service) GetByTicker(ctx context.Context, ticker, currency string) (*Security, error) {
	all, err := s.repo.FindByTicker(ctx, ticker)
	if err != nil {
		return nil, err
	}
	var visible, hidden []*Security
	for _, sec := range all {
		switch {
		case currency != "" && !strings.EqualFold(sec.Currency, currency):
		case sec.Hidden:
			hidden = append(hidden, sec)
		default:
			visible = append(visible, sec)
		}
	}
	found := visible
	if len(found) == 0 {
		found = hidden
	}
	switch len(found) {
	case 0:
		return nil, &dberrors.NotFoundError{Entity: "security", ID: ticker}
	case 1:
		return found[0], nil
	}
	return nil, &AmbiguousTickerError{Ticker: ticker, Matches: found}
}

// GetByTickerOrID finds the security that a command argument names: a ticker
// (see GetByTicker), or a security ID. The ID picks one of the securities that
// share a ticker. A ticker has at most 20 characters, so it is never an ID.
func (s *Service) GetByTickerOrID(ctx context.Context, ref string) (*Security, error) {
	if id, err := types.ParseID(ref); err == nil {
		return s.repo.GetByID(ctx, id)
	}
	return s.GetByTicker(ctx, ref, "")
}

// GetByISIN retrieves a security by its ISIN (case-insensitive).
func (s *Service) GetByISIN(ctx context.Context, isin string) (*Security, error) {
	return s.repo.GetByISIN(ctx, isin)
}

// FindByName retrieves every security whose name matches exactly
// (case-insensitive, trimmed).
func (s *Service) FindByName(ctx context.Context, name string) ([]*Security, error) {
	return s.repo.FindByName(ctx, name)
}

// Resolve looks up a single security by exactly one of the supplied selectors:
// ticker (or security ID, see GetByTickerOrID), ISIN, or exact name. It
// requires that exactly one selector is non-empty and returns an error if none
// or more than one is given, if nothing matches, or if the ticker or the name
// is ambiguous across multiple securities.
//
// This is the lookup path for CLI commands that need to reference a security
// that may have no ticker.
func (s *Service) Resolve(ctx context.Context, ticker, isin, name string) (*Security, error) {
	ticker = strings.TrimSpace(ticker)
	isin = strings.TrimSpace(isin)
	name = strings.TrimSpace(name)

	provided := 0
	for _, v := range []string{ticker, isin, name} {
		if v != "" {
			provided++
		}
	}
	switch {
	case provided == 0:
		return nil, fmt.Errorf("specify a security with one of --ticker, --isin, or --name")
	case provided > 1:
		return nil, fmt.Errorf("specify only one of --ticker, --isin, or --name")
	}

	switch {
	case ticker != "":
		sec, err := s.GetByTickerOrID(ctx, ticker)
		if _, ambiguous := errors.AsType[*AmbiguousTickerError](err); ambiguous {
			return nil, err
		}
		if err != nil {
			return nil, resolveError(err, fmt.Sprintf("security with ticker %q", ticker))
		}
		return sec, nil
	case isin != "":
		sec, err := s.repo.GetByISIN(ctx, isin)
		if err != nil {
			return nil, resolveError(err, fmt.Sprintf("security with ISIN %q", isin))
		}
		return sec, nil
	default:
		matches, err := s.repo.FindByName(ctx, name)
		if err != nil {
			return nil, fmt.Errorf("failed to look up security with name %q: %w", name, err)
		}
		switch len(matches) {
		case 0:
			return nil, fmt.Errorf("security with name %q not found", name)
		case 1:
			return matches[0], nil
		default:
			return nil, fmt.Errorf("name %q is ambiguous: %d securities match; use --ticker or --isin instead", name, len(matches))
		}
	}
}

// resolveError returns the error of Resolve for a lookup of what that failed
// with err. Only a missing row is "not found". Any other error is a failed
// read, and it is wrapped, so that a locked or damaged file does not look
// like a typo in the selector.
func resolveError(err error, what string) error {
	if _, notFound := errors.AsType[*dberrors.NotFoundError](err); notFound {
		return fmt.Errorf("%s not found", what)
	}
	return fmt.Errorf("failed to look up %s: %w", what, err)
}

// Update validates and updates an existing security.
func (s *Service) Update(ctx context.Context, security *Security) error {
	security.ISIN = NormalizeISIN(security.ISIN)
	if err := s.validateSecurity(security); err != nil {
		return err
	}
	return s.db.WithTx(ctx, func(tx db.Queryer) error {
		return s.repo.WithTx(tx).Update(ctx, security)
	})
}

// Delete removes a security. If any investment transaction, lot, position,
// corporate action or price refers to the security, it returns a
// HasDependentsError that suggests hiding instead, and writes nothing. The
// checks and the delete run in one transaction.
func (s *Service) Delete(ctx context.Context, id types.ID) error {
	err := s.db.WithTx(ctx, func(tx db.Queryer) error {
		return s.repo.WithTx(tx).Delete(ctx, id)
	})
	if depErr, ok := errors.AsType[*dberrors.HasDependentsError](err); ok {
		return &HasDependentsError{
			ID:         depErr.ID,
			Dependents: depErr.Dependents,
			Count:      depErr.Count,
		}
	}
	return err
}

// List returns securities matching the given filter.
func (s *Service) List(ctx context.Context, filter Filter) ([]*Security, error) {
	return s.repo.List(ctx, filter)
}

// =============================================================================
// Hide/Unhide Operations
// =============================================================================

// Hide marks a security as hidden.
// Fails if any account holds shares of this security (via lots or positions).
// The checks and the write run in one transaction, so a buy that comes just
// before the write is seen.
func (s *Service) Hide(ctx context.Context, id types.ID) error {
	return s.db.WithTx(ctx, func(tx db.Queryer) error {
		repo := s.repo.WithTx(tx)
		sec, err := repo.GetByID(ctx, id)
		if err != nil {
			return err
		}

		if sec.Hidden {
			return &AlreadyHiddenError{ID: id.String()}
		}

		// Check for open lots (lot-tracking accounts).
		if s.lotChecker != nil {
			hasLots, err := s.lotChecker(tx).HasOpenLots(ctx, id)
			if err != nil {
				return fmt.Errorf("failed to check open lots: %w", err)
			}
			if hasLots {
				return &HasOpenPositionsError{ID: id.String()}
			}
		}

		// Check for non-zero positions (non-lot-tracking accounts).
		if s.positionChecker != nil {
			hasPositions, err := s.positionChecker(tx).HasOpenPositions(ctx, id)
			if err != nil {
				return fmt.Errorf("failed to check open positions: %w", err)
			}
			if hasPositions {
				return &HasOpenPositionsError{ID: id.String()}
			}
		}

		sec.Hide()
		return repo.Update(ctx, sec)
	})
}

// Unhide marks a security as visible. It reads and writes the security in one
// transaction.
func (s *Service) Unhide(ctx context.Context, id types.ID) error {
	return s.db.WithTx(ctx, func(tx db.Queryer) error {
		repo := s.repo.WithTx(tx)
		security, err := repo.GetByID(ctx, id)
		if err != nil {
			return err
		}

		if !security.Hidden {
			return &NotHiddenError{ID: id.String()}
		}

		security.Unhide()
		return repo.Update(ctx, security)
	})
}

// =============================================================================
// Validation
// =============================================================================

// validateSecurity validates a security and returns any validation errors.
func (s *Service) validateSecurity(security *Security) error {
	errors := security.Validate()
	if errors.HasErrors() {
		return &types.ServiceValidationError{Errors: errors}
	}
	return nil
}
