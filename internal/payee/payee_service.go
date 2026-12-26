package payee

import (
	"fmt"
	"strings"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/types"
)

// Service provides business logic for payee operations.
type Service struct {
	repo *Repository
}

// NewService creates a new Service. No payee method opens a transaction of its
// own: a caller binds one with InTx.
func NewService(repo *Repository) *Service {
	return &Service{repo: repo}
}

// InTx returns a copy of the service bound to tx, with its repository rebound to
// the same transaction so all writes join one atomic unit. The original service
// is unchanged and remains safe for non-transactional use.
func (s *Service) InTx(tx db.Queryer) *Service {
	c := *s
	c.repo = s.repo.WithTx(tx)
	return &c
}

// GetByID retrieves a payee by its ID.
func (s *Service) GetByID(id types.ID) (*Payee, error) {
	return s.repo.GetByID(id)
}

// GetByName retrieves a payee by its name (see Repository.GetByName). It does
// not match aliases; ResolvePayee does.
func (s *Service) GetByName(name string) (*Payee, error) {
	return s.repo.GetByName(name)
}

// List returns all payees ordered by name.
func (s *Service) List() ([]*Payee, error) {
	return s.repo.List()
}

// =============================================================================
// Auto-create Operations
// =============================================================================

// GetOrCreate retrieves an existing payee by name, or creates a new one if not found.
// This is the primary method for auto-creating payees when adding transactions.
// If the payee is created, it will have no default category. A name that
// Payee.Validate refuses (blank or too long) creates none: the error wraps the
// types.ValidationErrors.
func (s *Service) GetOrCreate(name string) (*Payee, bool, error) {
	// Try to find existing payee
	p, err := s.repo.GetByName(name)
	if err == nil {
		return p, false, nil
	}

	// Check if error is "not found" - that's expected for auto-create
	if _, ok := err.(*dberrors.NotFoundError); !ok {
		return nil, false, fmt.Errorf("failed to check existing payee: %w", err)
	}

	// Create new payee
	return s.create(name)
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

// create stores a new payee with the name, without the spaces around it. It
// returns the payee and true, as the auto-create methods do.
func (s *Service) create(name string) (*Payee, bool, error) {
	p, err := newValidPayee(name)
	if err != nil {
		return nil, false, err
	}
	if err := s.repo.Create(p); err != nil {
		return nil, false, fmt.Errorf("failed to create payee: %w", err)
	}
	return p, true, nil
}

// =============================================================================
// Alias Matching Operations
// =============================================================================

// ResolvePayee attempts to find a payee by:
// 1. Exact name match
// 2. Alias pattern match, without the spaces around the name
// If no match is found, or the name is blank, returns nil (caller can then use
// GetOrCreate if desired).
func (s *Service) ResolvePayee(name string) (*Payee, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return nil, nil
	}

	// Try exact name match first
	p, err := s.repo.GetByName(name)
	if err == nil {
		return p, nil
	}

	// Check if error is not "not found" - that's a real error
	if _, ok := err.(*dberrors.NotFoundError); !ok {
		return nil, fmt.Errorf("failed to find payee by name: %w", err)
	}

	// Try alias pattern match
	p, err = s.repo.FindPayeeByPattern(trimmed)
	if err != nil {
		return nil, fmt.Errorf("failed to find payee by pattern: %w", err)
	}

	return p, nil
}

// ResolveOrCreate attempts to find a payee by name or alias pattern.
// If not found, creates a new payee with the given name, as GetOrCreate does.
// Returns the payee and whether it was newly created.
func (s *Service) ResolveOrCreate(name string) (*Payee, bool, error) {
	// Try to resolve (by name or alias)
	p, err := s.ResolvePayee(name)
	if err != nil {
		return nil, false, err
	}
	if p != nil {
		return p, false, nil
	}

	// Create new payee
	return s.create(name)
}
