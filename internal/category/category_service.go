package category

import (
	"context"
	"errors"
	"fmt"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/types"
)

// PaycheckCategory is a (parent → child) category pair the paycheck
// wizard expects to find in its dropdowns.
type PaycheckCategory struct {
	Parent string
	Child  string
	Type   Type
}

// PaycheckCategories lists the categories the paycheck wizard
// pre-populates. EnsurePaycheckCategories seeds any missing pairs on
// file initialization and on every database open, so existing
// databases gain them without a migration.
var PaycheckCategories = []PaycheckCategory{
	{Parent: "Income", Child: "Salary", Type: TypeIncome},
	{Parent: "Income", Child: "Bonus", Type: TypeIncome},
	{Parent: "Income", Child: "Retro Pay", Type: TypeIncome},
	{Parent: "Tax", Child: "Federal", Type: TypeExpense},
	{Parent: "Tax", Child: "State", Type: TypeExpense},
	{Parent: "Tax", Child: "Social Security", Type: TypeExpense},
	{Parent: "Tax", Child: "Medicare", Type: TypeExpense},
	{Parent: "Insurance", Child: "Health", Type: TypeExpense},
}

// Service provides business logic for category operations.
type Service struct {
	repo *Repository
	db   *db.DB
	tx   db.Queryer // nil outside a transaction
}

// NewService creates a new Service.
func NewService(repo *Repository, database *db.DB) *Service {
	return &Service{
		repo: repo,
		db:   database,
	}
}

// InTx returns a copy of the service bound to tx, with its repository rebound to
// the same transaction so all writes join one atomic unit. The original service
// is unchanged and remains safe for non-transactional use.
func (s *Service) InTx(tx db.Queryer) *Service {
	c := *s
	c.tx = tx
	c.repo = s.repo.WithTx(tx)
	return &c
}

// q returns the active Queryer for ad-hoc service-level SQL: the bound
// transaction if any, else the live connection. A bound service must not query
// the pool directly — a pool read would miss the transaction's own
// uncommitted writes, and a pool write would escape its atomicity.
func (s *Service) q() db.Queryer {
	if s.tx != nil {
		return s.tx
	}
	return s.db.Conn()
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

// EnsurePaycheckCategories creates any missing (parent, child) pairs
// from PaycheckCategories, in one transaction. Idempotent: existing parents
// and children are left untouched. Safe to call on every database open so
// existing files gain the paycheck-wizard categories without a migration.
func (s *Service) EnsurePaycheckCategories(ctx context.Context) error {
	return s.runInTx(ctx, func(b *Service) error {
		for _, pc := range PaycheckCategories {
			if _, err := b.getOrCreateChild(ctx, pc.Parent, pc.Child, pc.Type); err != nil {
				return err
			}
		}
		return nil
	})
}

// GetOrCreateLoanInterestCategory returns the default loan-interest expense
// category (Loan:Interest), creating the parent Loan and/or the Interest child
// when either is missing. It is the loan wizard's and `loan add`'s save-time
// resolution of the default interest category, so the default is always
// available even on files where it was never seeded or was deleted. Idempotent:
// an existing parent/child is reused untouched. The categories are ordinary
// (non-system) so the user can later rename or merge them.
func (s *Service) GetOrCreateLoanInterestCategory(ctx context.Context) (*Category, error) {
	return s.getOrCreateChild(ctx, LoanCategoryName, LoanInterestChildName, TypeExpense)
}

// GetOrCreateLoanPrincipalCategory returns the default loan-principal expense
// category (Loan:Principal), creating the parent Loan and/or the Principal
// child when either is missing. It is the twin of
// GetOrCreateLoanInterestCategory. Unlike interest, the principal label is
// optional — a loan built without it stores a bare (uncategorized) transfer
// line.
func (s *Service) GetOrCreateLoanPrincipalCategory(ctx context.Context) (*Category, error) {
	return s.getOrCreateChild(ctx, LoanCategoryName, LoanPrincipalChildName, TypeExpense)
}

// getOrCreateChild returns the category childName under the top-level category
// parentName, and creates each one that is missing with the type t. The
// lookups and the creates run in one transaction, so a child that cannot be
// created leaves no new parent, and two calls at the same time do not both
// create the pair.
func (s *Service) getOrCreateChild(ctx context.Context, parentName, childName string, t Type) (*Category, error) {
	var child *Category
	err := s.runInTx(ctx, func(b *Service) error {
		parent, err := b.repo.GetByName(ctx, parentName, nil)
		if err != nil {
			if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
				return fmt.Errorf("lookup parent %q: %w", parentName, err)
			}
			parent = NewCategory(parentName, t)
			if err := b.repo.Create(ctx, parent); err != nil {
				return fmt.Errorf("create parent %q: %w", parentName, err)
			}
		}
		child, err = b.repo.GetByName(ctx, childName, &parent.ID)
		if err == nil {
			return nil
		}
		if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
			return fmt.Errorf("lookup child %q under %q: %w", childName, parentName, err)
		}
		child = NewSubcategory(childName, parent.ID, t)
		if err := b.repo.Create(ctx, child); err != nil {
			return fmt.Errorf("create child %q under %q: %w", childName, parentName, err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return child, nil
}

// EnsureValueAdjustmentCategory creates the system Value Adjustment
// category when no top-level category of that name exists yet. It is
// idempotent and safe to call on every database open (the
// EnsurePaycheckCategories precedent) so existing files gain the
// category without a migration.
//
// Unlike EnsurePaycheckCategories, which only creates non-system
// categories, this seeds a *system* category so the spending report and
// TUI mutation guards treat it like Transfer.
//
// The boolean return reports a name collision with a pre-existing
// *user* (non-system) category: in that case the system category is NOT
// created (a top-level name is unique), the user's category is left
// untouched, and callers should surface a one-time notice that
// spending-report exclusion will not apply to it. A false return means
// the category was created, already existed as the system category, or
// the lookup failed (see err).
func (s *Service) EnsureValueAdjustmentCategory(ctx context.Context) (userCollision bool, err error) {
	err = s.runInTx(ctx, func(b *Service) error {
		existing, err := b.repo.GetByName(ctx, ValueAdjustmentCategoryName, nil)
		if err == nil {
			// A category with this name already exists at the top level.
			// If it is the system one we seeded, there is nothing to do;
			// otherwise it is a user category we must not touch.
			userCollision = !existing.IsSystem
			return nil
		}
		if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
			return fmt.Errorf("lookup %q: %w", ValueAdjustmentCategoryName, err)
		}

		cat := NewSystemCategory(ValueAdjustmentCategoryName, TypeExpense)
		if err := b.repo.Create(ctx, cat); err != nil {
			return fmt.Errorf("create %q: %w", ValueAdjustmentCategoryName, err)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return userCollision, nil
}

// Create validates and creates a new category.
// If setting a parent, validates the parent exists and type matches. The name
// must not hold the path separator (CheckNewName).
func (s *Service) Create(ctx context.Context, category *Category) error {
	if err := s.validateCategory(category); err != nil {
		return err
	}
	if err := CheckNewName(category.Name); err != nil {
		return err
	}

	return s.runInTx(ctx, func(b *Service) error {
		return b.repo.Create(ctx, category)
	})
}

// GetByID retrieves a category by its ID.
func (s *Service) GetByID(ctx context.Context, id types.ID) (*Category, error) {
	return s.repo.GetByID(ctx, id)
}

// GetByName retrieves a category by its name within a parent.
// Pass nil for parentID to search for top-level categories.
func (s *Service) GetByName(ctx context.Context, name string, parentID *types.ID) (*Category, error) {
	return s.repo.GetByName(ctx, name, parentID)
}

// GetWithParent retrieves a category and its parent (if any) by ID.
func (s *Service) GetWithParent(ctx context.Context, id types.ID) (*Category, *Category, error) {
	return s.repo.GetWithParent(ctx, id)
}

// Update validates and updates an existing category.
// System categories cannot be updated (except by seeding). A changed name
// must not hold the path separator (CheckNewName).
func (s *Service) Update(ctx context.Context, category *Category) error {
	if err := s.validateCategory(category); err != nil {
		return err
	}

	return s.runInTx(ctx, func(b *Service) error {
		existing, err := b.repo.GetByID(ctx, category.ID)
		if err != nil {
			return err
		}
		if existing.IsSystem {
			return &IsSystemError{ID: category.ID.String(), Name: existing.Name}
		}
		if category.IsSystem {
			return fmt.Errorf("cannot mark user category %q as a system category", existing.Name)
		}
		// A name on file keeps its separator; only a new name is checked.
		if category.Name != existing.Name {
			if err := CheckNewName(category.Name); err != nil {
				return err
			}
		}

		return b.repo.Update(ctx, category)
	})
}

// Delete removes a category.
// System categories cannot be deleted.
// Categories with dependents cannot be deleted.
func (s *Service) Delete(ctx context.Context, id types.ID) error {
	return s.runInTx(ctx, func(b *Service) error {
		category, err := b.repo.GetByID(ctx, id)
		if err != nil {
			return err
		}
		if category.IsSystem {
			return &IsSystemError{ID: id.String(), Name: category.Name}
		}

		return b.repo.Delete(ctx, id)
	})
}

// List returns all categories ordered by name.
func (s *Service) List(ctx context.Context) ([]*Category, error) {
	return s.repo.List(ctx)
}

// ListTopLevel returns all top-level categories (those without a parent).
func (s *Service) ListTopLevel(ctx context.Context) ([]*Category, error) {
	return s.repo.ListTopLevel(ctx)
}

// ListChildren returns all child categories of a parent.
func (s *Service) ListChildren(ctx context.Context, parentID types.ID) ([]*Category, error) {
	return s.repo.ListChildren(ctx, parentID)
}

// MergeCategories merges the source category into the target category.
// All transactions, splits, scheduled transactions, scheduled split items,
// payee defaults, and child categories using the source category will be
// updated to use the target category. The source category is then deleted.
//
// Rules:
//   - Source and target must have the same type (income/expense)
//   - System categories cannot be merged
//   - Cannot merge a category into itself
//   - Must not be called on an InTx-bound service (returns ErrMergeInTx), because
//     DuckDB forbids deleting a parent key in the same transaction that
//     dereferenced its foreign keys.
func (s *Service) MergeCategories(ctx context.Context, sourceID, targetID types.ID) error {
	if s.tx != nil {
		return ErrMergeInTx
	}

	// Cannot merge into itself
	if sourceID == targetID {
		return &MergeSameError{ID: sourceID.String()}
	}

	// Reassign every reference from source to target in ONE transaction: a
	// mid-reassignment failure rolls the whole set back, so references can never
	// be left split between source and target (the "best-effort" hazard this
	// replaces).
	//
	// The source delete is deliberately NOT inside this transaction. DuckDB
	// forbids deleting a key in the same transaction that earlier dereferenced
	// it: moving every reference off source and then deleting source in one tx
	// fails with "Violates foreign key constraint because key ... is still
	// referenced" — verified against the pinned duckdb-go version for every
	// update form (bulk UPDATE and temp-table DELETE+reinsert). So the delete
	// runs in a separate trailing transaction.
	// The residual non-atomicity is benign and self-consistent: if the delete
	// fails after the reassignment commits, source is left as an orphan category
	// with zero references, which a re-run of the merge cleans up idempotently.
	if err := s.db.WithTx(ctx, func(tx db.Queryer) error {
		return s.InTx(tx).reassignForMerge(ctx, sourceID, targetID)
	}); err != nil {
		return err
	}

	// Delete the source category — now dereferenced — in its own transaction so
	// it stays serialized under db.WithTx while running after reassignment commits.
	// WithoutCancel: a cancel must not leave the merge half done.
	ctx = context.WithoutCancel(ctx)
	if err := s.db.WithTx(ctx, func(tx db.Queryer) error {
		return s.InTx(tx).repo.Delete(ctx, sourceID)
	}); err != nil {
		return fmt.Errorf("failed to delete source category: %w", err)
	}

	return nil
}

// reassignForMerge validates source/target and moves every reference from
// sourceID to targetID using the service's bound transaction.
func (s *Service) reassignForMerge(ctx context.Context, sourceID, targetID types.ID) error {
	source, err := s.repo.GetByID(ctx, sourceID)
	if err != nil {
		return fmt.Errorf("failed to get source category: %w", err)
	}

	target, err := s.repo.GetByID(ctx, targetID)
	if err != nil {
		return fmt.Errorf("failed to get target category: %w", err)
	}

	if source.IsSystem {
		return &IsSystemError{ID: sourceID.String(), Name: source.Name}
	}
	if target.IsSystem {
		return &IsSystemError{ID: targetID.String(), Name: target.Name}
	}

	if source.Type != target.Type {
		return &MergeTypeMismatchError{
			SourceID:   sourceID.String(),
			SourceType: source.Type.String(),
			TargetID:   targetID.String(),
			TargetType: target.Type.String(),
		}
	}

	// Update transactions
	if _, err := s.q().ExecContext(ctx, `
		UPDATE transactions
		SET category_id = CAST(? AS UUID), updated_at = CURRENT_TIMESTAMP
		WHERE category_id = CAST(? AS UUID)
	`, targetID.String(), sourceID.String()); err != nil {
		return fmt.Errorf("failed to update transactions: %w", err)
	}

	// Update transaction splits
	if _, err := s.q().ExecContext(ctx, `
		UPDATE transaction_splits
		SET category_id = CAST(? AS UUID)
		WHERE category_id = CAST(? AS UUID)
	`, targetID.String(), sourceID.String()); err != nil {
		return fmt.Errorf("failed to update transaction splits: %w", err)
	}

	// Update payee defaults
	if _, err := s.q().ExecContext(ctx, `
		UPDATE payees
		SET default_category_id = CAST(? AS UUID), updated_at = CURRENT_TIMESTAMP
		WHERE default_category_id = CAST(? AS UUID)
	`, targetID.String(), sourceID.String()); err != nil {
		return fmt.Errorf("failed to update payee defaults: %w", err)
	}

	// Update scheduled transactions
	if _, err := s.q().ExecContext(ctx, `
		UPDATE scheduled_transactions
		SET category_id = CAST(? AS UUID), updated_at = CURRENT_TIMESTAMP
		WHERE category_id = CAST(? AS UUID)
	`, targetID.String(), sourceID.String()); err != nil {
		return fmt.Errorf("failed to update scheduled transactions: %w", err)
	}

	// Update scheduled split items
	if _, err := s.q().ExecContext(ctx, `
		UPDATE scheduled_split_items
		SET category_id = CAST(? AS UUID)
		WHERE category_id = CAST(? AS UUID)
	`, targetID.String(), sourceID.String()); err != nil {
		return fmt.Errorf("failed to update scheduled split items: %w", err)
	}

	// If source has children, reassign them to target
	children, err := s.repo.ListChildren(ctx, sourceID)
	if err != nil {
		return fmt.Errorf("failed to list source children: %w", err)
	}
	for _, child := range children {
		child.SetParent(targetID)
		if err := s.repo.Update(ctx, child); err != nil {
			return fmt.Errorf("failed to reassign child category %s: %w", child.Name, err)
		}
	}

	return nil
}

// validateCategory validates a category and returns any validation errors.
func (s *Service) validateCategory(category *Category) error {
	errors := category.Validate()
	if errors.HasErrors() {
		return &types.ServiceValidationError{Errors: errors}
	}
	return nil
}
