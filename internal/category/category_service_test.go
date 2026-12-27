package category

import (
	"errors"
	"testing"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/types"
)

func createTestDB(t *testing.T) *db.DB {
	t.Helper()
	return dbtest.New(t)
}

func TestNewService(t *testing.T) {
	t.Run("creates service with repository", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)
		svc := NewService(repo, database)

		if svc == nil {
			t.Fatal("NewService should not return nil")
		}
		if svc.repo != repo {
			t.Error("NewService should store repository")
		}
	})
}

// TestFileInit_BonusAndRetroPayCategoriesExist verifies that the
// paycheck-wizard seed step (EnsurePaycheckCategories, invoked on every
// database open by app.NewServices) creates Income:Bonus and
// Income:Retro Pay alongside the previously-seeded Income:Salary, Tax,
// and Insurance categories. This is the v2 paycheck wizard's
// pre-population requirement for the post-time preview dialog.
func TestFileInit_BonusAndRetroPayCategoriesExist(t *testing.T) {
	database := createTestDB(t)
	repo := NewRepository(database)
	svc := NewService(repo, database)

	if err := svc.EnsurePaycheckCategories(t.Context()); err != nil {
		t.Fatalf("EnsurePaycheckCategories: %v", err)
	}

	income, err := repo.GetByName(t.Context(), "Income", nil)
	if err != nil {
		t.Fatalf("Income parent not found: %v", err)
	}

	t.Run("Income:Bonus exists as income subcategory", func(t *testing.T) {
		bonus, err := repo.GetByName(t.Context(), "Bonus", &income.ID)
		if err != nil {
			t.Fatalf("Income:Bonus not found: %v", err)
		}
		if bonus.Type != TypeIncome {
			t.Errorf("Income:Bonus type = %v, want %v", bonus.Type, TypeIncome)
		}
	})

	t.Run("Income:Retro Pay exists as income subcategory", func(t *testing.T) {
		retro, err := repo.GetByName(t.Context(), "Retro Pay", &income.ID)
		if err != nil {
			t.Fatalf("Income:Retro Pay not found: %v", err)
		}
		if retro.Type != TypeIncome {
			t.Errorf("Income:Retro Pay type = %v, want %v", retro.Type, TypeIncome)
		}
	})

	t.Run("Income:Salary seed unaffected", func(t *testing.T) {
		salary, err := repo.GetByName(t.Context(), "Salary", &income.ID)
		if err != nil {
			t.Fatalf("Income:Salary not found: %v", err)
		}
		if salary.Type != TypeIncome {
			t.Errorf("Income:Salary type = %v, want %v", salary.Type, TypeIncome)
		}
	})

	t.Run("Tax seeds unaffected", func(t *testing.T) {
		tax, err := repo.GetByName(t.Context(), "Tax", nil)
		if err != nil {
			t.Fatalf("Tax parent not found: %v", err)
		}
		for _, child := range []string{"Federal", "State", "Social Security", "Medicare"} {
			got, err := repo.GetByName(t.Context(), child, &tax.ID)
			if err != nil {
				t.Errorf("Tax:%s not found: %v", child, err)
				continue
			}
			if got.Type != TypeExpense {
				t.Errorf("Tax:%s type = %v, want %v", child, got.Type, TypeExpense)
			}
		}
	})

	t.Run("Insurance:Health seed unaffected", func(t *testing.T) {
		insurance, err := repo.GetByName(t.Context(), "Insurance", nil)
		if err != nil {
			t.Fatalf("Insurance parent not found: %v", err)
		}
		health, err := repo.GetByName(t.Context(), "Health", &insurance.ID)
		if err != nil {
			t.Fatalf("Insurance:Health not found: %v", err)
		}
		if health.Type != TypeExpense {
			t.Errorf("Insurance:Health type = %v, want %v", health.Type, TypeExpense)
		}
	})
}

func TestService_Create(t *testing.T) {
	t.Run("creates valid category", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)
		svc := NewService(repo, database)

		cat := NewCategory("Test Category", TypeExpense)
		err := svc.Create(t.Context(), cat)
		if err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		// Verify it was created
		retrieved, err := svc.GetByID(t.Context(), cat.ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		if retrieved.Name != "Test Category" {
			t.Errorf("Expected name 'Test Category', got %q", retrieved.Name)
		}
	})

	t.Run("validates category before creating", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)
		svc := NewService(repo, database)

		cat := NewCategory("", TypeExpense) // Invalid: empty name
		err := svc.Create(t.Context(), cat)
		if err == nil {
			t.Error("Create() expected error for invalid category")
		}
		if _, ok := errors.AsType[*types.ServiceValidationError](err); !ok {
			t.Errorf("Expected ServiceValidationError, got %T", err)
		}
	})

	t.Run("creates subcategory with valid parent", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)
		svc := NewService(repo, database)

		// Create parent
		parent := NewCategory("Parent", TypeExpense)
		if err := svc.Create(t.Context(), parent); err != nil {
			t.Fatalf("Create parent error = %v", err)
		}

		// Create child
		child := NewSubcategory("Child", parent.ID, TypeExpense)
		if err := svc.Create(t.Context(), child); err != nil {
			t.Fatalf("Create child error = %v", err)
		}

		// Verify relationship
		retrieved, retrievedParent, err := svc.GetWithParent(t.Context(), child.ID)
		if err != nil {
			t.Fatalf("GetWithParent() error = %v", err)
		}
		if retrieved.Name != "Child" {
			t.Errorf("Expected name 'Child', got %q", retrieved.Name)
		}
		if retrievedParent == nil {
			t.Fatal("Expected parent, got nil")
		}
		if retrievedParent.Name != "Parent" {
			t.Errorf("Expected parent name 'Parent', got %q", retrievedParent.Name)
		}
	})
}

func TestService_Update(t *testing.T) {
	t.Run("updates non-system category", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)
		svc := NewService(repo, database)

		cat := NewCategory("Original", TypeExpense)
		if err := svc.Create(t.Context(), cat); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		cat.Name = "Updated"
		if err := svc.Update(t.Context(), cat); err != nil {
			t.Fatalf("Update() error = %v", err)
		}

		retrieved, err := svc.GetByID(t.Context(), cat.ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		if retrieved.Name != "Updated" {
			t.Errorf("Expected name 'Updated', got %q", retrieved.Name)
		}
	})

	t.Run("rejects update to system category", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)
		svc := NewService(repo, database)

		transfer := createSystemCategory(t, repo, "Transfer")

		transfer.Name = "Modified Transfer"
		err := svc.Update(t.Context(), transfer)
		if err == nil {
			t.Error("Update() expected error for system category")
		}
		if _, ok := errors.AsType[*IsSystemError](err); !ok {
			t.Errorf("Expected IsSystemError, got %T: %v", err, err)
		}
	})
}

func TestService_Delete(t *testing.T) {
	t.Run("deletes non-system category without dependencies", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)
		svc := NewService(repo, database)

		cat := NewCategory("ToDelete", TypeExpense)
		if err := svc.Create(t.Context(), cat); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		if err := svc.Delete(t.Context(), cat.ID); err != nil {
			t.Fatalf("Delete() error = %v", err)
		}

		_, err := svc.GetByID(t.Context(), cat.ID)
		if err == nil {
			t.Error("GetByID() expected error after delete")
		}
	})

	t.Run("rejects delete of system category", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)
		svc := NewService(repo, database)

		transfer := createSystemCategory(t, repo, "Transfer")

		err := svc.Delete(t.Context(), transfer.ID)
		if err == nil {
			t.Error("Delete() expected error for system category")
		}
		if _, ok := errors.AsType[*IsSystemError](err); !ok {
			t.Errorf("Expected IsSystemError, got %T: %v", err, err)
		}
	})

	t.Run("rejects delete of category with children", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)
		svc := NewService(repo, database)

		// Create parent
		parent := NewCategory("Parent", TypeExpense)
		if err := svc.Create(t.Context(), parent); err != nil {
			t.Fatalf("Create parent error = %v", err)
		}

		// Create child
		child := NewSubcategory("Child", parent.ID, TypeExpense)
		if err := svc.Create(t.Context(), child); err != nil {
			t.Fatalf("Create child error = %v", err)
		}

		// Try to delete parent
		err := svc.Delete(t.Context(), parent.ID)
		if err == nil {
			t.Error("Delete() expected error for category with children")
		}
	})
}

func TestService_List(t *testing.T) {
	t.Run("returns all categories", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)
		svc := NewService(repo, database)

		// Create some categories
		if err := svc.Create(t.Context(), NewCategory("Cat1", TypeExpense)); err != nil {
			t.Fatalf("Create error = %v", err)
		}
		if err := svc.Create(t.Context(), NewCategory("Cat2", TypeIncome)); err != nil {
			t.Fatalf("Create error = %v", err)
		}

		categories, err := svc.List(t.Context())
		if err != nil {
			t.Fatalf("List() error = %v", err)
		}
		if len(categories) != 2 {
			t.Errorf("Expected 2 categories, got %d", len(categories))
		}
	})

	t.Run("ListTopLevel returns only top-level", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)
		svc := NewService(repo, database)

		// Create parent and child
		parent := NewCategory("Parent", TypeExpense)
		if err := svc.Create(t.Context(), parent); err != nil {
			t.Fatalf("Create parent error = %v", err)
		}
		if err := svc.Create(t.Context(), NewSubcategory("Child", parent.ID, TypeExpense)); err != nil {
			t.Fatalf("Create child error = %v", err)
		}

		topLevel, err := svc.ListTopLevel(t.Context())
		if err != nil {
			t.Fatalf("ListTopLevel() error = %v", err)
		}
		if len(topLevel) != 1 {
			t.Errorf("Expected 1 top-level category, got %d", len(topLevel))
		}
		if topLevel[0].Name != "Parent" {
			t.Errorf("Expected 'Parent', got %q", topLevel[0].Name)
		}
	})

	t.Run("ListChildren returns only children", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)
		svc := NewService(repo, database)

		// Create parent and children
		parent := NewCategory("Parent", TypeExpense)
		if err := svc.Create(t.Context(), parent); err != nil {
			t.Fatalf("Create parent error = %v", err)
		}
		if err := svc.Create(t.Context(), NewSubcategory("Child1", parent.ID, TypeExpense)); err != nil {
			t.Fatalf("Create child1 error = %v", err)
		}
		if err := svc.Create(t.Context(), NewSubcategory("Child2", parent.ID, TypeExpense)); err != nil {
			t.Fatalf("Create child2 error = %v", err)
		}

		children, err := svc.ListChildren(t.Context(), parent.ID)
		if err != nil {
			t.Fatalf("ListChildren() error = %v", err)
		}
		if len(children) != 2 {
			t.Errorf("Expected 2 children, got %d", len(children))
		}
	})
}

func TestService_MergeCategories(t *testing.T) {
	t.Run("merges source into target", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)
		svc := NewService(repo, database)

		// Create source and target
		source := NewCategory("Source", TypeExpense)
		target := NewCategory("Target", TypeExpense)
		if err := svc.Create(t.Context(), source); err != nil {
			t.Fatalf("Create source error = %v", err)
		}
		if err := svc.Create(t.Context(), target); err != nil {
			t.Fatalf("Create target error = %v", err)
		}

		// Merge
		if err := svc.MergeCategories(t.Context(), source.ID, target.ID); err != nil {
			t.Fatalf("MergeCategories() error = %v", err)
		}

		// Source should be deleted
		_, err := svc.GetByID(t.Context(), source.ID)
		if err == nil {
			t.Error("Source category should be deleted after merge")
		}

		// Target should still exist
		_, err = svc.GetByID(t.Context(), target.ID)
		if err != nil {
			t.Errorf("Target category should still exist: %v", err)
		}
	})

	t.Run("rejects merge into self", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)
		svc := NewService(repo, database)

		cat := NewCategory("Self", TypeExpense)
		if err := svc.Create(t.Context(), cat); err != nil {
			t.Fatalf("Create error = %v", err)
		}

		err := svc.MergeCategories(t.Context(), cat.ID, cat.ID)
		if err == nil {
			t.Error("MergeCategories() expected error when merging into self")
		}
		if _, ok := errors.AsType[*MergeSameError](err); !ok {
			t.Errorf("Expected MergeSameError, got %T: %v", err, err)
		}
	})

	t.Run("rejects merge of different types", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)
		svc := NewService(repo, database)

		expense := NewCategory("Expense", TypeExpense)
		income := NewCategory("Income", TypeIncome)
		if err := svc.Create(t.Context(), expense); err != nil {
			t.Fatalf("Create expense error = %v", err)
		}
		if err := svc.Create(t.Context(), income); err != nil {
			t.Fatalf("Create income error = %v", err)
		}

		err := svc.MergeCategories(t.Context(), expense.ID, income.ID)
		if err == nil {
			t.Error("MergeCategories() expected error for type mismatch")
		}
		if _, ok := errors.AsType[*MergeTypeMismatchError](err); !ok {
			t.Errorf("Expected MergeTypeMismatchError, got %T: %v", err, err)
		}
	})

	t.Run("rejects merge of system category", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)
		svc := NewService(repo, database)

		transfer := createSystemCategory(t, repo, "Transfer")

		target := NewCategory("Target", TypeExpense)
		if err := svc.Create(t.Context(), target); err != nil {
			t.Fatalf("Create target error = %v", err)
		}

		// Try to merge Transfer (system) into target
		err := svc.MergeCategories(t.Context(), transfer.ID, target.ID)
		if err == nil {
			t.Error("MergeCategories() expected error for system category as source")
		}
		if _, ok := errors.AsType[*IsSystemError](err); !ok {
			t.Errorf("Expected IsSystemError, got %T: %v", err, err)
		}

		// Try to merge into Transfer (system)
		source := NewCategory("Source", TypeExpense)
		if err := svc.Create(t.Context(), source); err != nil {
			t.Fatalf("Create source error = %v", err)
		}

		err = svc.MergeCategories(t.Context(), source.ID, transfer.ID)
		if err == nil {
			t.Error("MergeCategories() expected error for system category as target")
		}
		if _, ok := errors.AsType[*IsSystemError](err); !ok {
			t.Errorf("Expected IsSystemError, got %T: %v", err, err)
		}
	})

	t.Run("reassigns children during merge", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)
		svc := NewService(repo, database)

		// Create source with child
		source := NewCategory("Source", TypeExpense)
		if err := svc.Create(t.Context(), source); err != nil {
			t.Fatalf("Create source error = %v", err)
		}
		child := NewSubcategory("Child", source.ID, TypeExpense)
		if err := svc.Create(t.Context(), child); err != nil {
			t.Fatalf("Create child error = %v", err)
		}

		// Create target
		target := NewCategory("Target", TypeExpense)
		if err := svc.Create(t.Context(), target); err != nil {
			t.Fatalf("Create target error = %v", err)
		}

		// Merge
		if err := svc.MergeCategories(t.Context(), source.ID, target.ID); err != nil {
			t.Fatalf("MergeCategories() error = %v", err)
		}

		// Child should now be under target
		updatedChild, err := svc.GetByID(t.Context(), child.ID)
		if err != nil {
			t.Fatalf("GetByID child error = %v", err)
		}
		if !updatedChild.ParentID.Valid || updatedChild.ParentID.ID != target.ID {
			t.Error("Child should be reassigned to target")
		}
	})
}

func TestService_EnsureValueAdjustmentCategory(t *testing.T) {
	t.Run("seeds the system category on a fresh database", func(t *testing.T) {
		database := createTestDB(t)
		svc := NewService(NewRepository(database), database)

		collision, err := svc.EnsureValueAdjustmentCategory(t.Context())
		if err != nil {
			t.Fatalf("EnsureValueAdjustmentCategory() error = %v", err)
		}
		if collision {
			t.Error("expected no user collision on a fresh database")
		}

		cat, err := svc.GetByName(t.Context(), ValueAdjustmentCategoryName, nil)
		if err != nil {
			t.Fatalf("GetByName(%q) error = %v", ValueAdjustmentCategoryName, err)
		}
		if !cat.IsSystem {
			t.Error("Value Adjustment should be created as a system category")
		}
		if cat.Type != TypeExpense {
			t.Errorf("Value Adjustment type = %q, want expense", cat.Type)
		}
	})

	t.Run("is idempotent and does not duplicate", func(t *testing.T) {
		database := createTestDB(t)
		svc := NewService(NewRepository(database), database)

		for i := range 3 {
			collision, err := svc.EnsureValueAdjustmentCategory(t.Context())
			if err != nil {
				t.Fatalf("EnsureValueAdjustmentCategory() call %d error = %v", i, err)
			}
			if collision {
				t.Errorf("call %d: unexpected user collision", i)
			}
		}

		all, err := svc.List(t.Context())
		if err != nil {
			t.Fatalf("List() error = %v", err)
		}
		count := 0
		for _, c := range all {
			if c.Name == ValueAdjustmentCategoryName {
				count++
			}
		}
		if count != 1 {
			t.Errorf("expected exactly 1 Value Adjustment category, got %d", count)
		}
	})

	t.Run("reports a collision and preserves a pre-existing user category", func(t *testing.T) {
		database := createTestDB(t)
		svc := NewService(NewRepository(database), database)

		// A user creates their own (non-system) category with the same name.
		userCat := NewCategory(ValueAdjustmentCategoryName, TypeExpense)
		if err := svc.Create(t.Context(), userCat); err != nil {
			t.Fatalf("Create user category error = %v", err)
		}

		collision, err := svc.EnsureValueAdjustmentCategory(t.Context())
		if err != nil {
			t.Fatalf("EnsureValueAdjustmentCategory() error = %v", err)
		}
		if !collision {
			t.Error("expected a user collision to be reported")
		}

		// The user's category must be left untouched (still non-system),
		// and no second one created.
		got, err := svc.GetByName(t.Context(), ValueAdjustmentCategoryName, nil)
		if err != nil {
			t.Fatalf("GetByName error = %v", err)
		}
		if got.ID != userCat.ID {
			t.Error("the pre-existing user category should be preserved")
		}
		if got.IsSystem {
			t.Error("the user category should not have been converted to a system category")
		}
	})
}

// createSystemCategory writes a top-level system category, as a file can
// have one (Transfer from an older file, or Value Adjustment).
func createSystemCategory(t *testing.T, repo *Repository, name string) *Category {
	t.Helper()
	cat := NewSystemCategory(name, TypeExpense)
	if err := repo.Create(t.Context(), cat); err != nil {
		t.Fatalf("create system category %q: %v", name, err)
	}
	return cat
}
