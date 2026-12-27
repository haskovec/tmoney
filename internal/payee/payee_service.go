package payee

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/types"
)

// Service provides business logic for payee operations.
type Service struct {
	repo *Repository
	db   *db.DB
	tx   db.Queryer // nil outside a transaction
}

// NewService creates a new Service. Each method that writes reads what it
// checks in the transaction that writes (runInTx).
func NewService(repo *Repository, database *db.DB) *Service {
	return &Service{repo: repo, db: database}
}

// InTx returns a copy of the service bound to tx, with its repository rebound to
// the same transaction so all writes join one atomic unit. The original service
// is unchanged and remains safe for non-transactional use.
func (s *Service) InTx(tx db.Queryer) *Service {
	c := *s
	c.repo = s.repo.WithTx(tx)
	c.tx = tx
	return &c
}

// runInTx runs fn in a new transaction, or in the bound one when the service
// has one (db.WithTx must not be nested).
func (s *Service) runInTx(ctx context.Context, fn func(b *Service) error) error {
	if s.tx != nil {
		return fn(s)
	}
	return s.db.WithTx(ctx, func(tx db.Queryer) error {
		return fn(s.InTx(tx))
	})
}

// GetByID retrieves a payee by its ID.
func (s *Service) GetByID(ctx context.Context, id types.ID) (*Payee, error) {
	return s.repo.GetByID(ctx, id)
}

// GetByName retrieves a payee by its name (see Repository.GetByName). It does
// not match aliases; ResolvePayee does.
func (s *Service) GetByName(ctx context.Context, name string) (*Payee, error) {
	return s.repo.GetByName(ctx, name)
}

// List returns all payees ordered by name.
func (s *Service) List(ctx context.Context) ([]*Payee, error) {
	return s.repo.List(ctx)
}

// =============================================================================
// Default Category
// =============================================================================

// SetDefaultCategory sets the default category of the payee, or clears it when
// categoryID is not valid. A new row of the payee that has no category gets
// it. It refuses a system category: Value Adjustment is for asset accounts
// only, and a payee's rows can be in any account. It returns the payee as it
// was before, for RestoreDefaultCategory.
func (s *Service) SetDefaultCategory(ctx context.Context, id types.ID, categoryID types.NullableID) (before *Payee, err error) {
	err = s.runInTx(ctx, func(b *Service) error {
		before, err = b.repo.GetByID(ctx, id)
		if err != nil {
			return err
		}
		if errs := before.Validate(); errs.HasErrors() {
			return &types.ServiceValidationError{Errors: errs}
		}
		if categoryID.Valid {
			name, system, err := b.repo.defaultCategoryKind(ctx, categoryID.ID)
			if err != nil {
				return err
			}
			if system {
				errs := types.ValidationErrors{}
				errs.Add("default_category", fmt.Sprintf("%q is a system category and cannot be a default", name))
				return &types.ServiceValidationError{Errors: errs}
			}
		}
		return b.repo.UpdateDefaultCategory(ctx, id, categoryID)
	})
	if err != nil {
		return nil, err
	}
	return before, nil
}

// RestoreDefaultCategory writes back a default category that the payee had. It
// is for an undo, so it does not run the checks of SetDefaultCategory: the
// payee had the value, and an undo that refuses stops every undo under it. The
// category must still be on file.
func (s *Service) RestoreDefaultCategory(ctx context.Context, id types.ID, categoryID types.NullableID) error {
	return s.runInTx(ctx, func(b *Service) error {
		return b.repo.UpdateDefaultCategory(ctx, id, categoryID)
	})
}

// =============================================================================
// Auto-create Operations
// =============================================================================

// GetOrCreate retrieves an existing payee by name, or creates a new one if not found.
// This is the primary method for auto-creating payees when adding transactions.
// If the payee is created, it will have no default category. A name that
// Payee.Validate refuses (blank or too long) creates none: the error wraps the
// types.ValidationErrors.
//
// The lookup and the create run in one transaction, so two calls at the same
// time with one name give one payee.
func (s *Service) GetOrCreate(ctx context.Context, name string) (p *Payee, created bool, err error) {
	err = s.runInTx(ctx, func(b *Service) error {
		var err error
		p, err = b.repo.GetByName(ctx, name)
		if err == nil {
			return nil
		}
		// "Not found" is expected: create the payee.
		if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
			return fmt.Errorf("failed to check existing payee: %w", err)
		}
		created = true
		p, err = b.create(ctx, name)
		return err
	})
	if err != nil {
		return nil, false, err
	}
	return p, created, nil
}

// CheckNewName returns the error that the auto-create methods give for the
// name of a payee that is not on file, or nil. A preview asks it, because it
// must not create the payee.
func CheckNewName(name string) error {
	_, err := newValidPayee(name)
	return err
}

// newValidPayee makes a payee with the name, without the spaces around it, and
// refuses a name that Payee.Validate refuses.
func newValidPayee(name string) (*Payee, error) {
	p := NewPayee(strings.TrimSpace(name))
	if errs := p.Validate(); errs.HasErrors() {
		return nil, fmt.Errorf("invalid payee: %w", errs)
	}
	return p, nil
}

// create stores a new payee with the name, without the spaces around it.
func (s *Service) create(ctx context.Context, name string) (*Payee, error) {
	p, err := newValidPayee(name)
	if err != nil {
		return nil, err
	}
	if err := s.repo.Create(ctx, p); err != nil {
		return nil, fmt.Errorf("failed to create payee: %w", err)
	}
	return p, nil
}

// =============================================================================
// Alias Matching Operations
// =============================================================================

// ResolvePayee attempts to find a payee by:
// 1. Exact name match
// 2. Alias pattern match, without the spaces around the name
// If no match is found, or the name is blank, returns nil (caller can then use
// GetOrCreate if desired).
func (s *Service) ResolvePayee(ctx context.Context, name string) (*Payee, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return nil, nil
	}

	// Try exact name match first
	p, err := s.repo.GetByName(ctx, name)
	if err == nil {
		return p, nil
	}

	// Check if error is not "not found" - that's a real error
	if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
		return nil, fmt.Errorf("failed to find payee by name: %w", err)
	}

	// Try alias pattern match
	p, err = s.repo.FindPayeeByPattern(ctx, trimmed)
	if err != nil {
		return nil, fmt.Errorf("failed to find payee by pattern: %w", err)
	}

	return p, nil
}

// ResolveOrCreate attempts to find a payee by name or alias pattern.
// If not found, creates a new payee with the given name, as GetOrCreate does.
// Returns the payee and whether it was newly created.
func (s *Service) ResolveOrCreate(ctx context.Context, name string) (p *Payee, created bool, err error) {
	err = s.runInTx(ctx, func(b *Service) error {
		var err error
		p, err = b.ResolvePayee(ctx, name)
		if err != nil || p != nil {
			return err
		}
		created = true
		p, err = b.create(ctx, name)
		return err
	})
	if err != nil {
		return nil, false, err
	}
	return p, created, nil
}
