package category

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/dbutil"
	"github.com/haskovec/tmoney/internal/types"
)

// Repository provides database operations for categories.
type Repository struct {
	db *db.DB
	tx db.Queryer // nil outside a transaction
}

// NewRepository creates a new Repository.
func NewRepository(database *db.DB) *Repository {
	return &Repository{db: database}
}

// q returns the active Queryer: the bound transaction if any, else the
// live connection. All SQL in this repo goes through q().
func (r *Repository) q() db.Queryer {
	if r.tx != nil {
		return r.tx
	}
	return r.db.Conn()
}

// WithTx returns a copy of the repository bound to tx. The original is
// unchanged and remains safe for non-transactional use.
func (r *Repository) WithTx(tx db.Queryer) *Repository {
	c := *r
	c.tx = tx
	return &c
}

// Create inserts a new category into the database.
func (r *Repository) Create(ctx context.Context, category *Category) error {
	// Check for duplicate name within the same parent
	var exists bool
	if category.ParentID.Valid {
		err := r.q().QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM categories WHERE name = ? AND parent_id = CAST(? AS UUID))`,
			category.Name, category.ParentID.ID.String(),
		).Scan(&exists)
		if err != nil {
			return fmt.Errorf("failed to check category name uniqueness: %w", err)
		}
	} else {
		err := r.q().QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM categories WHERE name = ? AND parent_id IS NULL)`,
			category.Name,
		).Scan(&exists)
		if err != nil {
			return fmt.Errorf("failed to check category name uniqueness: %w", err)
		}
	}
	if exists {
		return &dberrors.DuplicateError{Entity: "category", Field: "name", Value: category.Name}
	}

	// If this is a subcategory, verify parent exists and has the same type
	if category.ParentID.Valid {
		parent, err := r.GetByID(ctx, category.ParentID.ID)
		if err != nil {
			if _, ok := errors.AsType[*dberrors.NotFoundError](err); ok {
				return fmt.Errorf("parent category not found: %s", category.ParentID.ID.String())
			}
			return fmt.Errorf("failed to verify parent category: %w", err)
		}
		if parent.Type != category.Type {
			return fmt.Errorf("subcategory type must match parent type")
		}
		if parent.ParentID.Valid {
			return fmt.Errorf("cannot create subcategory under another subcategory")
		}
	}

	query := `
		INSERT INTO categories (
			id, name, parent_id, type, system_category,
			created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?)
	`

	_, err := r.q().ExecContext(ctx, query,
		category.ID,
		category.Name,
		dbutil.NullID(category.ParentID),
		category.Type,
		category.IsSystem,
		category.CreatedAt,
		category.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to create category: %w", err)
	}

	return nil
}

// GetByID retrieves a category by its ID.
func (r *Repository) GetByID(ctx context.Context, id types.ID) (*Category, error) {
	query := `
		SELECT id, name, parent_id, type, system_category,
			created_at, updated_at
		FROM categories
		WHERE id = CAST(? AS UUID)
	`

	category := &Category{}
	err := r.q().QueryRowContext(ctx, query, id.String()).Scan(
		&category.ID,
		&category.Name,
		&category.ParentID,
		&category.Type,
		&category.IsSystem,
		&category.CreatedAt,
		&category.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &dberrors.NotFoundError{Entity: "category", ID: id.String()}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get category: %w", err)
	}

	return category, nil
}

// GetByName retrieves a category by its name within a parent.
// Pass nil for parentID to search for top-level categories.
func (r *Repository) GetByName(ctx context.Context, name string, parentID *types.ID) (*Category, error) {
	var query string
	var args []any

	if parentID != nil {
		query = `
			SELECT id, name, parent_id, type, system_category,
				created_at, updated_at
			FROM categories
			WHERE name = ? AND parent_id = CAST(? AS UUID)
		`
		args = []any{name, parentID.String()}
	} else {
		query = `
			SELECT id, name, parent_id, type, system_category,
				created_at, updated_at
			FROM categories
			WHERE name = ? AND parent_id IS NULL
		`
		args = []any{name}
	}

	category := &Category{}
	err := r.q().QueryRowContext(ctx, query, args...).Scan(
		&category.ID,
		&category.Name,
		&category.ParentID,
		&category.Type,
		&category.IsSystem,
		&category.CreatedAt,
		&category.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &dberrors.NotFoundError{Entity: "category", ID: name}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get category by name: %w", err)
	}

	return category, nil
}

// GetWithParent retrieves a category and its parent (if any) by ID.
// Returns the category and its parent. Parent will be nil if category is top-level.
func (r *Repository) GetWithParent(ctx context.Context, id types.ID) (*Category, *Category, error) {
	category, err := r.GetByID(ctx, id)
	if err != nil {
		return nil, nil, err
	}

	if !category.ParentID.Valid {
		return category, nil, nil
	}

	parent, err := r.GetByID(ctx, category.ParentID.ID)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get parent category: %w", err)
	}

	return category, parent, nil
}

// List retrieves all categories ordered by name.
func (r *Repository) List(ctx context.Context) ([]*Category, error) {
	query := `
		SELECT id, name, parent_id, type, system_category,
			created_at, updated_at
		FROM categories
		ORDER BY name
	`

	return r.queryCategories(ctx, query)
}

// ListTopLevel retrieves all top-level categories (those without a parent).
func (r *Repository) ListTopLevel(ctx context.Context) ([]*Category, error) {
	query := `
		SELECT id, name, parent_id, type, system_category,
			created_at, updated_at
		FROM categories
		WHERE parent_id IS NULL
		ORDER BY name
	`

	return r.queryCategories(ctx, query)
}

// ListChildren retrieves all child categories of a parent.
func (r *Repository) ListChildren(ctx context.Context, parentID types.ID) ([]*Category, error) {
	query := `
		SELECT id, name, parent_id, type, system_category,
			created_at, updated_at
		FROM categories
		WHERE parent_id = CAST(? AS UUID)
		ORDER BY name
	`

	return r.queryCategoriesWithArgs(ctx, query, parentID.String())
}

// Update updates an existing category in place.
func (r *Repository) Update(ctx context.Context, category *Category) error {
	// Check for duplicate name within the same parent (excluding current category)
	var exists bool
	if category.ParentID.Valid {
		err := r.q().QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM categories WHERE name = ? AND parent_id = CAST(? AS UUID) AND id != CAST(? AS UUID))`,
			category.Name, category.ParentID.ID.String(), category.ID.String(),
		).Scan(&exists)
		if err != nil {
			return fmt.Errorf("failed to check category name uniqueness: %w", err)
		}
	} else {
		err := r.q().QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM categories WHERE name = ? AND parent_id IS NULL AND id != CAST(? AS UUID))`,
			category.Name, category.ID.String(),
		).Scan(&exists)
		if err != nil {
			return fmt.Errorf("failed to check category name uniqueness: %w", err)
		}
	}
	if exists {
		return &dberrors.DuplicateError{Entity: "category", Field: "name", Value: category.Name}
	}

	// Load existing category (also verifies existence)
	existing, err := r.GetByID(ctx, category.ID)
	if err != nil {
		return err
	}

	// If setting a parent, verify it is not self, exists, matches type, and is top-level.
	if category.ParentID.Valid {
		if category.ParentID.ID == category.ID {
			return fmt.Errorf("category cannot be its own parent")
		}
		parent, err := r.GetByID(ctx, category.ParentID.ID)
		if err != nil {
			if _, ok := errors.AsType[*dberrors.NotFoundError](err); ok {
				return fmt.Errorf("parent category not found: %s", category.ParentID.ID.String())
			}
			return fmt.Errorf("failed to verify parent category: %w", err)
		}
		if parent.Type != category.Type {
			return fmt.Errorf("subcategory type must match parent type")
		}
		if parent.ParentID.Valid {
			return fmt.Errorf("cannot create subcategory under another subcategory")
		}
	}

	// Preserve the two-level hierarchy and parent/child type invariants when
	// this category already has subcategories.
	if category.ParentID.Valid || category.Type != existing.Type {
		var childCount int
		err := r.q().QueryRowContext(ctx,
			`SELECT COUNT(*) FROM categories WHERE parent_id = CAST(? AS UUID)`,
			category.ID.String(),
		).Scan(&childCount)
		if err != nil {
			return fmt.Errorf("failed to check subcategories: %w", err)
		}
		if childCount > 0 {
			if category.ParentID.Valid {
				return fmt.Errorf("cannot make a category with subcategories into a subcategory")
			}
			return fmt.Errorf("cannot change type of a category with subcategories")
		}
	}

	category.Touch()

	updateQuery := fmt.Sprintf(`
		UPDATE categories
		SET name = ?,
			parent_id = %s,
			type = ?,
			system_category = ?,
			updated_at = ?
		WHERE id = CAST(? AS UUID)
	`, dbutil.NullUUIDCast(category.ParentID))

	result, err := r.q().ExecContext(ctx, updateQuery,
		category.Name,
		dbutil.NullID(category.ParentID),
		category.Type.String(),
		category.IsSystem,
		category.UpdatedAt.Time(),
		category.ID.String(),
	)
	if err != nil {
		return fmt.Errorf("failed to update category: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return &dberrors.NotFoundError{Entity: "category", ID: category.ID.String()}
	}

	return nil
}

// Delete removes a category from the database.
// This will fail if the category has any subcategories, transactions,
// transaction split lines, scheduled transactions, scheduled split lines,
// or payees referencing it.
func (r *Repository) Delete(ctx context.Context, id types.ID) error {
	// Check for subcategories
	var childCount int
	err := r.q().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM categories WHERE parent_id = CAST(? AS UUID)
	`, id.String()).Scan(&childCount)
	if err != nil {
		return fmt.Errorf("failed to check subcategories: %w", err)
	}
	if childCount > 0 {
		return &dberrors.HasDependentsError{
			Entity:     "category",
			ID:         id.String(),
			Dependents: "subcategories",
			Count:      childCount,
		}
	}

	// Check for transactions
	var txnCount int
	err = r.q().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM transactions WHERE category_id = CAST(? AS UUID)
	`, id.String()).Scan(&txnCount)
	if err != nil {
		return fmt.Errorf("failed to check transactions: %w", err)
	}
	if txnCount > 0 {
		return &dberrors.HasDependentsError{
			Entity:     "category",
			ID:         id.String(),
			Dependents: "transactions",
			Count:      txnCount,
		}
	}

	// Check for transaction split lines
	var splitCount int
	err = r.q().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM transaction_splits WHERE category_id = CAST(? AS UUID)
	`, id.String()).Scan(&splitCount)
	if err != nil {
		return fmt.Errorf("failed to check split lines: %w", err)
	}
	if splitCount > 0 {
		return &dberrors.HasDependentsError{
			Entity:     "category",
			ID:         id.String(),
			Dependents: "split lines",
			Count:      splitCount,
		}
	}

	// Check for scheduled transactions
	var scheduledCount int
	err = r.q().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM scheduled_transactions WHERE category_id = CAST(? AS UUID)
	`, id.String()).Scan(&scheduledCount)
	if err != nil {
		return fmt.Errorf("failed to check scheduled transactions: %w", err)
	}
	if scheduledCount > 0 {
		return &dberrors.HasDependentsError{
			Entity:     "category",
			ID:         id.String(),
			Dependents: "scheduled transactions",
			Count:      scheduledCount,
		}
	}

	// Check for scheduled split lines
	var schedSplitCount int
	err = r.q().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM scheduled_split_items WHERE category_id = CAST(? AS UUID)
	`, id.String()).Scan(&schedSplitCount)
	if err != nil {
		return fmt.Errorf("failed to check scheduled split lines: %w", err)
	}
	if schedSplitCount > 0 {
		return &dberrors.HasDependentsError{
			Entity:     "category",
			ID:         id.String(),
			Dependents: "scheduled split lines",
			Count:      schedSplitCount,
		}
	}

	// Check for payees using this category as their default
	var payeeCount int
	err = r.q().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM payees WHERE default_category_id = CAST(? AS UUID)
	`, id.String()).Scan(&payeeCount)
	if err != nil {
		return fmt.Errorf("failed to check payees: %w", err)
	}
	if payeeCount > 0 {
		return &dberrors.HasDependentsError{
			Entity:     "category",
			ID:         id.String(),
			Dependents: "payees",
			Count:      payeeCount,
		}
	}

	result, err := r.q().ExecContext(ctx, `DELETE FROM categories WHERE id = CAST(? AS UUID)`, id.String())
	if err != nil {
		return fmt.Errorf("failed to delete category: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return &dberrors.NotFoundError{Entity: "category", ID: id.String()}
	}

	return nil
}

// queryCategories executes a query and returns a slice of categories.
func (r *Repository) queryCategories(ctx context.Context, query string) ([]*Category, error) {
	rows, err := r.q().QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to query categories: %w", err)
	}
	defer rows.Close()

	return r.scanCategories(rows)
}

// queryCategoriesWithArgs executes a query with arguments and returns a slice of categories.
func (r *Repository) queryCategoriesWithArgs(ctx context.Context, query string, args ...any) ([]*Category, error) {
	rows, err := r.q().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query categories: %w", err)
	}
	defer rows.Close()

	return r.scanCategories(rows)
}

// scanCategories scans rows into a slice of categories.
func (r *Repository) scanCategories(rows *sql.Rows) ([]*Category, error) {
	var categories []*Category
	for rows.Next() {
		category := &Category{}
		err := rows.Scan(
			&category.ID,
			&category.Name,
			&category.ParentID,
			&category.Type,
			&category.IsSystem,
			&category.CreatedAt,
			&category.UpdatedAt,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan category: %w", err)
		}
		categories = append(categories, category)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating categories: %w", err)
	}

	return categories, nil
}
