package payee

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/dbutil"
	"github.com/haskovec/tmoney/internal/types"
)

// Repository provides database operations for payees and aliases.
type Repository struct {
	db   *db.DB
	tx   db.Queryer  // nil outside a transaction
	once *payeeLists // nil but in a ReadOnce copy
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
	c.once = nil
	return &c
}

// =============================================================================
// Payee CRUD Operations
// =============================================================================

// Create inserts a new payee into the database.
func (r *Repository) Create(ctx context.Context, payee *Payee) error {
	// Check for duplicate name
	var exists bool
	err := r.q().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM payees WHERE name = ?)`, payee.Name).Scan(&exists)
	if err != nil {
		return fmt.Errorf("failed to check payee name uniqueness: %w", err)
	}
	if exists {
		return &dberrors.DuplicateError{Entity: "payee", Field: "name", Value: payee.Name}
	}

	if err := r.verifyDefaultCategory(ctx, payee.DefaultCategoryID); err != nil {
		return err
	}

	query := `
		INSERT INTO payees (
			id, name, default_category_id, notes,
			created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?)
	`

	_, err = r.q().ExecContext(ctx, query,
		payee.ID,
		payee.Name,
		dbutil.NullID(payee.DefaultCategoryID),
		dbutil.NullString(payee.Notes),
		payee.CreatedAt,
		payee.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to create payee: %w", err)
	}

	return nil
}

// GetByID retrieves a payee by its ID.
func (r *Repository) GetByID(ctx context.Context, id types.ID) (*Payee, error) {
	if r.once != nil {
		return r.findByID(ctx, id)
	}
	query := `
		SELECT id, name, default_category_id, notes,
			created_at, updated_at
		FROM payees
		WHERE id = CAST(? AS UUID)
	`

	payee := &Payee{}
	err := r.q().QueryRowContext(ctx, query, id.String()).Scan(
		&payee.ID,
		&payee.Name,
		&payee.DefaultCategoryID,
		&payee.Notes,
		&payee.CreatedAt,
		&payee.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &dberrors.NotFoundError{Entity: "payee", ID: id.String()}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get payee: %w", err)
	}

	return payee, nil
}

// nameSpaces are the characters that GetByName ignores around a stored name:
// the spaces of strings.TrimSpace.
const nameSpaces = " \t\n\v\f\r\u0085\u00a0\u1680" +
	"\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a" +
	"\u2028\u2029\u202f\u205f\u3000"

// GetByName retrieves a payee by its name. Spaces around the name do not
// matter, on either side: a new payee is stored without them, but an old file
// can hold a name that has them. The exact name comes first, then the name
// without the spaces. A blank name is no payee's name.
func (r *Repository) GetByName(ctx context.Context, name string) (*Payee, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return nil, &dberrors.NotFoundError{Entity: "payee", ID: name}
	}
	if r.once != nil {
		return r.findByName(ctx, name, trimmed)
	}

	query := `
		SELECT id, name, default_category_id, notes,
			created_at, updated_at
		FROM payees
		WHERE trim(name, ?) = ?
		ORDER BY name = ? DESC, name = ? DESC, name
		LIMIT 1
	`

	payee := &Payee{}
	err := r.q().QueryRowContext(ctx, query, nameSpaces, trimmed, name, trimmed).Scan(
		&payee.ID,
		&payee.Name,
		&payee.DefaultCategoryID,
		&payee.Notes,
		&payee.CreatedAt,
		&payee.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &dberrors.NotFoundError{Entity: "payee", ID: name}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get payee by name: %w", err)
	}

	return payee, nil
}

// List retrieves all payees ordered by name.
func (r *Repository) List(ctx context.Context) ([]*Payee, error) {
	query := `
		SELECT id, name, default_category_id, notes,
			created_at, updated_at
		FROM payees
		ORDER BY name
	`

	return r.queryPayees(ctx, query)
}

// UpdateDefaultCategory sets or clears the default category of one payee. It is
// an in-place UPDATE, so it works for a payee that rows refer to (see
// migration 038).
func (r *Repository) UpdateDefaultCategory(ctx context.Context, id types.ID, categoryID types.NullableID) error {
	if err := r.verifyDefaultCategory(ctx, categoryID); err != nil {
		return err
	}
	result, err := r.q().ExecContext(ctx, fmt.Sprintf(`
		UPDATE payees
		SET default_category_id = %s, updated_at = ?
		WHERE id = CAST(? AS UUID)
	`, dbutil.NullUUIDCast(categoryID)),
		dbutil.NullID(categoryID), types.Now(), id.String())
	if err != nil {
		return fmt.Errorf("failed to update the default category of the payee: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check rows affected: %w", err)
	}
	if rows == 0 {
		return &dberrors.NotFoundError{Entity: "payee", ID: id.String()}
	}
	return nil
}

// defaultCategoryKind returns the name of a category and whether it is a
// system category.
func (r *Repository) defaultCategoryKind(ctx context.Context, id types.ID) (name string, system bool, err error) {
	err = r.q().QueryRowContext(ctx,
		`SELECT name, system_category FROM categories WHERE id = CAST(? AS UUID)`,
		id.String(),
	).Scan(&name, &system)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, &dberrors.NotFoundError{Entity: "category", ID: id.String()}
	}
	if err != nil {
		return "", false, fmt.Errorf("failed to read the default category: %w", err)
	}
	return name, system, nil
}

// verifyDefaultCategory confirms that an assigned default_category_id refers
// to an existing category row (the outbound FK was dropped in migration 038 so
// referenced payees can be updated in place).
func (r *Repository) verifyDefaultCategory(ctx context.Context, catID types.NullableID) error {
	if !catID.Valid {
		return nil
	}
	var exists bool
	err := r.q().QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM categories WHERE id = CAST(? AS UUID))`,
		catID.ID.String(),
	).Scan(&exists)
	if err != nil {
		return fmt.Errorf("failed to verify default category: %w", err)
	}
	if !exists {
		return &dberrors.NotFoundError{Entity: "category", ID: catID.ID.String()}
	}
	return nil
}

// =============================================================================
// Pattern Matching Operations
// =============================================================================

// FindPayeeByPattern searches all aliases for a match against the input string.
// Returns the payee of the most specific alias that matches (see
// compareAliases), or nil if no match is found. Matching is case-insensitive.
func (r *Repository) FindPayeeByPattern(ctx context.Context, input string) (*Payee, error) {
	// Get all aliases, the most specific first
	aliases, err := r.listAllAliases(ctx)
	if err != nil {
		return nil, err
	}

	// Test each alias against the input
	for _, alias := range aliases {
		if alias.MatchesCaseInsensitive(input) {
			return r.GetByID(ctx, alias.PayeeID)
		}
	}

	return nil, nil
}

// =============================================================================
// Helper Methods
// =============================================================================

// queryPayees executes a query and returns a slice of payees.
func (r *Repository) queryPayees(ctx context.Context, query string) ([]*Payee, error) {
	rows, err := r.q().QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to query payees: %w", err)
	}
	defer rows.Close()

	return r.scanPayees(rows)
}

// scanPayees scans rows into a slice of payees.
func (r *Repository) scanPayees(rows *sql.Rows) ([]*Payee, error) {
	var payees []*Payee
	for rows.Next() {
		payee := &Payee{}
		err := rows.Scan(
			&payee.ID,
			&payee.Name,
			&payee.DefaultCategoryID,
			&payee.Notes,
			&payee.CreatedAt,
			&payee.UpdatedAt,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan payee: %w", err)
		}
		payees = append(payees, payee)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating payees: %w", err)
	}

	return payees, nil
}

// compareAliases puts the more specific of two aliases first, so the first
// alias that matches a name is the best one:
//  1. An exact alias, then text to start with or to contain, then a regex. The
//     length of a regex does not say how much it matches (".*" matches all).
//  2. The longer pattern, in characters.
//  3. For the same length, starts_with before contains.
//
// The pattern, the creation time and the ID settle a tie, so the order of the
// rows in the file does not matter.
func compareAliases(a, b *Alias) int {
	return cmp.Or(
		cmp.Compare(matchTypeRank(a.MatchType), matchTypeRank(b.MatchType)),
		cmp.Compare(utf8.RuneCountInString(b.Pattern), utf8.RuneCountInString(a.Pattern)),
		// "starts_with" comes after "contains" in the alphabet.
		cmp.Compare(b.MatchType, a.MatchType),
		cmp.Compare(a.Pattern, b.Pattern),
		a.CreatedAt.Time().Compare(b.CreatedAt.Time()),
		bytes.Compare(a.ID[:], b.ID[:]),
	)
}

// matchTypeRank is the first key of compareAliases.
func matchTypeRank(mt MatchType) int {
	switch mt {
	case MatchTypeExact:
		return 0
	case MatchTypeStartsWith, MatchTypeContains:
		return 1
	default:
		return 2
	}
}

// listAllAliases retrieves all aliases from the database, the most specific
// first (see compareAliases).
func (r *Repository) listAllAliases(ctx context.Context) ([]*Alias, error) {
	if r.once != nil && r.once.aliases != nil {
		return r.once.aliases, nil
	}
	query := `
		SELECT id, payee_id, pattern, match_type, created_at
		FROM payee_aliases
	`

	rows, err := r.q().QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to query aliases: %w", err)
	}
	defer rows.Close()

	aliases, err := r.scanAliases(rows)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(aliases, compareAliases)
	if r.once != nil {
		r.once.aliases = aliases
	}
	return aliases, nil
}

// scanAliases scans rows into a slice of aliases.
func (r *Repository) scanAliases(rows *sql.Rows) ([]*Alias, error) {
	aliases := []*Alias{}
	for rows.Next() {
		alias := &Alias{}
		err := rows.Scan(
			&alias.ID,
			&alias.PayeeID,
			&alias.Pattern,
			&alias.MatchType,
			&alias.CreatedAt,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan alias: %w", err)
		}
		aliases = append(aliases, alias)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating aliases: %w", err)
	}

	return aliases, nil
}
