package payee

import (
	"errors"
	"testing"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/types"
)

func createTestDB(t *testing.T) *db.DB {
	t.Helper()
	return dbtest.New(t)
}

// =============================================================================
// Payee CRUD Tests
// =============================================================================

func TestRepository_Create(t *testing.T) {
	t.Run("creates valid payee", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)

		p := NewPayee("Coffee Shop")
		err := repo.Create(t.Context(), p)
		if err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		// Verify it was created
		retrieved, err := repo.GetByID(t.Context(), p.ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		if retrieved.Name != "Coffee Shop" {
			t.Errorf("Expected name 'Coffee Shop', got %q", retrieved.Name)
		}
	})

	t.Run("creates payee with default category", func(t *testing.T) {
		database := createTestDB(t)
		payeeRepo := NewRepository(database)

		// Create a category first using raw SQL (category is in a different package)
		categoryID := types.NewID()
		_, err := database.Conn().ExecContext(t.Context(), `
			INSERT INTO categories (id, name, parent_id, type, system_category, created_at, updated_at)
			VALUES (?, 'Food', NULL, 'expense', false, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
		`, categoryID)
		if err != nil {
			t.Fatalf("Create category error = %v", err)
		}

		p := payeeWithCategory("Restaurant", categoryID)
		err = payeeRepo.Create(t.Context(), p)
		if err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		retrieved, err := payeeRepo.GetByID(t.Context(), p.ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		if !retrieved.DefaultCategoryID.Valid {
			t.Error("Expected default category ID to be set")
		}
		if retrieved.DefaultCategoryID.ID != categoryID {
			t.Errorf("Expected category ID %v, got %v", categoryID, retrieved.DefaultCategoryID.ID)
		}
	})

	t.Run("rejects duplicate name", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)

		p1 := NewPayee("Duplicate Name")
		if err := repo.Create(t.Context(), p1); err != nil {
			t.Fatalf("Create first payee error = %v", err)
		}

		p2 := NewPayee("Duplicate Name")
		err := repo.Create(t.Context(), p2)
		if err == nil {
			t.Error("Create() expected error for duplicate name")
		}
		if _, ok := errors.AsType[*dberrors.DuplicateError](err); !ok {
			t.Errorf("Expected DuplicateError, got %T: %v", err, err)
		}
	})
}

func TestRepository_GetByID(t *testing.T) {
	t.Run("retrieves existing payee", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)

		p := NewPayee("Test Payee")
		if err := repo.Create(t.Context(), p); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		retrieved, err := repo.GetByID(t.Context(), p.ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		if retrieved.ID != p.ID {
			t.Errorf("Expected ID %v, got %v", p.ID, retrieved.ID)
		}
		if retrieved.Name != "Test Payee" {
			t.Errorf("Expected name 'Test Payee', got %q", retrieved.Name)
		}
	})

	t.Run("returns NotFoundError for non-existent payee", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)

		fakeID := types.NewID()
		_, err := repo.GetByID(t.Context(), fakeID)
		if err == nil {
			t.Error("GetByID() expected error for non-existent payee")
		}
		if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
			t.Errorf("Expected NotFoundError, got %T: %v", err, err)
		}
	})
}

func TestRepository_GetByName(t *testing.T) {
	t.Run("retrieves existing payee by name", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)

		p := NewPayee("Unique Payee Name")
		if err := repo.Create(t.Context(), p); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		retrieved, err := repo.GetByName(t.Context(), "Unique Payee Name")
		if err != nil {
			t.Fatalf("GetByName() error = %v", err)
		}
		if retrieved.ID != p.ID {
			t.Errorf("Expected ID %v, got %v", p.ID, retrieved.ID)
		}
	})

	t.Run("returns NotFoundError for non-existent name", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)

		_, err := repo.GetByName(t.Context(), "Does Not Exist")
		if err == nil {
			t.Error("GetByName() expected error for non-existent name")
		}
		if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
			t.Errorf("Expected NotFoundError, got %T: %v", err, err)
		}
	})
}

func TestRepository_List(t *testing.T) {
	t.Run("returns empty list for empty database", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)

		payees, err := repo.List(t.Context())
		if err != nil {
			t.Fatalf("List() error = %v", err)
		}
		if len(payees) != 0 {
			t.Errorf("Expected 0 payees, got %d", len(payees))
		}
	})

	t.Run("returns all payees ordered by name", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)

		// Create payees in non-alphabetical order
		p3 := NewPayee("Zoe's Bakery")
		p1 := NewPayee("Alice's Coffee")
		p2 := NewPayee("Bob's Market")

		for _, p := range []*Payee{p3, p1, p2} {
			if err := repo.Create(t.Context(), p); err != nil {
				t.Fatalf("Create() error = %v", err)
			}
		}

		payees, err := repo.List(t.Context())
		if err != nil {
			t.Fatalf("List() error = %v", err)
		}
		if len(payees) != 3 {
			t.Fatalf("Expected 3 payees, got %d", len(payees))
		}

		// Should be in alphabetical order
		if payees[0].Name != "Alice's Coffee" {
			t.Errorf("Expected first payee 'Alice's Coffee', got %q", payees[0].Name)
		}
		if payees[1].Name != "Bob's Market" {
			t.Errorf("Expected second payee 'Bob's Market', got %q", payees[1].Name)
		}
		if payees[2].Name != "Zoe's Bakery" {
			t.Errorf("Expected third payee 'Zoe's Bakery', got %q", payees[2].Name)
		}
	})
}

// =============================================================================
// Alias CRUD Tests
// =============================================================================

// =============================================================================
// Pattern Matching Tests
// =============================================================================

func TestRepository_FindPayeeByPattern(t *testing.T) {
	t.Run("finds payee by exact match", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)

		p := NewPayee("Coffee Shop")
		if err := repo.Create(t.Context(), p); err != nil {
			t.Fatalf("Create payee error = %v", err)
		}

		alias := testAlias(p.ID, "COFFEE SHOP TX", MatchTypeExact)
		insertAlias(t, repo, alias)

		// Case insensitive exact match
		found, err := repo.FindPayeeByPattern(t.Context(), "coffee shop tx")
		if err != nil {
			t.Fatalf("FindPayeeByPattern() error = %v", err)
		}
		if found == nil {
			t.Fatal("Expected to find payee")
		}
		if found.ID != p.ID {
			t.Errorf("Expected payee ID %v, got %v", p.ID, found.ID)
		}
	})

	t.Run("finds payee by contains match", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)

		p := NewPayee("Amazon")
		if err := repo.Create(t.Context(), p); err != nil {
			t.Fatalf("Create payee error = %v", err)
		}

		alias := testAlias(p.ID, "AMAZON", MatchTypeContains)
		insertAlias(t, repo, alias)

		found, err := repo.FindPayeeByPattern(t.Context(), "amazon.com purchase 12345")
		if err != nil {
			t.Fatalf("FindPayeeByPattern() error = %v", err)
		}
		if found == nil {
			t.Fatal("Expected to find payee")
		}
		if found.ID != p.ID {
			t.Errorf("Expected payee ID %v, got %v", p.ID, found.ID)
		}
	})

	t.Run("finds payee by starts_with match", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)

		p := NewPayee("Starbucks")
		if err := repo.Create(t.Context(), p); err != nil {
			t.Fatalf("Create payee error = %v", err)
		}

		alias := testAlias(p.ID, "STARBUCKS", MatchTypeStartsWith)
		insertAlias(t, repo, alias)

		found, err := repo.FindPayeeByPattern(t.Context(), "starbucks store #1234")
		if err != nil {
			t.Fatalf("FindPayeeByPattern() error = %v", err)
		}
		if found == nil {
			t.Fatal("Expected to find payee")
		}
		if found.ID != p.ID {
			t.Errorf("Expected payee ID %v, got %v", p.ID, found.ID)
		}
	})

	t.Run("finds payee by regex match", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)

		p := NewPayee("Gas Station")
		if err := repo.Create(t.Context(), p); err != nil {
			t.Fatalf("Create payee error = %v", err)
		}

		alias := testAlias(p.ID, "^SHELL.*#\\d+$", MatchTypeRegex)
		insertAlias(t, repo, alias)

		found, err := repo.FindPayeeByPattern(t.Context(), "SHELL OIL #1234")
		if err != nil {
			t.Fatalf("FindPayeeByPattern() error = %v", err)
		}
		if found == nil {
			t.Fatal("Expected to find payee")
		}
		if found.ID != p.ID {
			t.Errorf("Expected payee ID %v, got %v", p.ID, found.ID)
		}
	})

	t.Run("returns nil when no match found", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)

		p := NewPayee("Test Payee")
		if err := repo.Create(t.Context(), p); err != nil {
			t.Fatalf("Create payee error = %v", err)
		}

		alias := testAlias(p.ID, "EXACT MATCH ONLY", MatchTypeExact)
		insertAlias(t, repo, alias)

		found, err := repo.FindPayeeByPattern(t.Context(), "something else entirely")
		if err != nil {
			t.Fatalf("FindPayeeByPattern() error = %v", err)
		}
		if found != nil {
			t.Errorf("Expected nil, got payee %v", found)
		}
	})

	t.Run("skips an alias that does not match", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)

		p1 := NewPayee("Payee A")
		p2 := NewPayee("Payee B")
		if err := repo.Create(t.Context(), p1); err != nil {
			t.Fatalf("Create payee1 error = %v", err)
		}
		if err := repo.Create(t.Context(), p2); err != nil {
			t.Fatalf("Create payee2 error = %v", err)
		}

		alias1 := testAlias(p1.ID, "aaa", MatchTypeContains)
		alias2 := testAlias(p2.ID, "bbb", MatchTypeContains)
		insertAlias(t, repo, alias1)
		insertAlias(t, repo, alias2)

		found, err := repo.FindPayeeByPattern(t.Context(), "test aaa test")
		if err != nil {
			t.Fatalf("FindPayeeByPattern() error = %v", err)
		}
		if found == nil {
			t.Fatal("Expected to find payee")
		}
		if found.ID != p1.ID {
			t.Errorf("Expected payee1 ID %v, got %v", p1.ID, found.ID)
		}
	})
}

// =============================================================================
// Integration Tests
// =============================================================================

func TestRepository_PayeeWithNotesAndCategory(t *testing.T) {
	t.Run("full payee lifecycle with all fields", func(t *testing.T) {
		database := createTestDB(t)
		payeeRepo := NewRepository(database)

		// Create category using raw SQL
		categoryID := types.NewID()
		_, err := database.Conn().ExecContext(t.Context(), `
			INSERT INTO categories (id, name, parent_id, type, system_category, created_at, updated_at)
			VALUES (?, 'Food', NULL, 'expense', false, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
		`, categoryID)
		if err != nil {
			t.Fatalf("Create category error = %v", err)
		}

		// Create payee with category
		p := payeeWithCategory("Restaurant", categoryID)
		p.Notes = types.NullableString{String: "Favorite Italian place", Valid: true}
		if err := payeeRepo.Create(t.Context(), p); err != nil {
			t.Fatalf("Create payee error = %v", err)
		}

		// Retrieve and verify
		retrieved, err := payeeRepo.GetByID(t.Context(), p.ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}

		if retrieved.Name != "Restaurant" {
			t.Errorf("Expected name 'Restaurant', got %q", retrieved.Name)
		}
		if !retrieved.DefaultCategoryID.Valid || retrieved.DefaultCategoryID.ID != categoryID {
			t.Error("Expected default category to be set")
		}
		if !retrieved.Notes.Valid || retrieved.Notes.String != "Favorite Italian place" {
			t.Error("Expected notes to be set")
		}
	})
}

func TestRepository_ComplexPatternMatching(t *testing.T) {
	t.Run("matches complex patterns correctly", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)

		// Create payees with different alias types
		amazon := NewPayee("Amazon")
		starbucks := NewPayee("Starbucks")
		shell := NewPayee("Shell Gas")

		for _, p := range []*Payee{amazon, starbucks, shell} {
			if err := repo.Create(t.Context(), p); err != nil {
				t.Fatalf("Create payee error = %v", err)
			}
		}

		// Create aliases
		insertAlias(t, repo, testAlias(amazon.ID, "AMZN", MatchTypeContains))
		insertAlias(t, repo, testAlias(starbucks.ID, "STARBUCKS", MatchTypeStartsWith))
		insertAlias(t, repo, testAlias(shell.ID, "SHELL.*\\d{4}", MatchTypeRegex))

		testCases := []struct {
			input       string
			expectedID  *types.ID
			description string
		}{
			{"AMZN MKTP US*1234567", &amazon.ID, "Amazon contains match"},
			{"STARBUCKS STORE #1234", &starbucks.ID, "Starbucks starts_with match"},
			{"SHELL OIL CO 1234", &shell.ID, "Shell regex match"},
			{"WALMART SUPERCENTER", nil, "No match"},
		}

		for _, tc := range testCases {
			t.Run(tc.description, func(t *testing.T) {
				found, err := repo.FindPayeeByPattern(t.Context(), tc.input)
				if err != nil {
					t.Fatalf("FindPayeeByPattern() error = %v", err)
				}

				if tc.expectedID == nil {
					if found != nil {
						t.Errorf("Expected no match, got payee %q", found.Name)
					}
				} else {
					if found == nil {
						t.Fatal("Expected to find payee")
					}
					if found.ID != *tc.expectedID {
						t.Errorf("Expected payee ID %v, got %v", *tc.expectedID, found.ID)
					}
				}
			})
		}
	})
}

// insertAlias writes an alias row with none of the checks of AddAlias. An old
// file can hold aliases that AddAlias refuses, such as two equal ones.
func insertAlias(t *testing.T, repo *Repository, a *Alias) {
	t.Helper()
	if _, err := repo.q().ExecContext(t.Context(),
		`INSERT INTO payee_aliases (id, payee_id, pattern, match_type, created_at) VALUES (?, ?, ?, ?, ?)`,
		a.ID, a.PayeeID, a.Pattern, a.MatchType, a.CreatedAt,
	); err != nil {
		t.Fatalf("insert alias %q: %v", a.Pattern, err)
	}
}

// testAlias builds an alias for the tests that write one.
func testAlias(payeeID types.ID, pattern string, mt MatchType) *Alias {
	return &Alias{BaseModel: types.NewBaseModel(), PayeeID: payeeID, Pattern: pattern, MatchType: mt}
}

// payeeWithCategory builds a payee with a default category, as a file can
// have one.
func payeeWithCategory(name string, categoryID types.ID) *Payee {
	p := NewPayee(name)
	p.DefaultCategoryID = types.NullableID{ID: categoryID, Valid: true}
	return p
}
