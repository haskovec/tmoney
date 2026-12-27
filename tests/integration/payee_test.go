package integration

import (
	"testing"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/types"
)

// createPayeeTestService creates a test database with all repositories and the payee service.
func createPayeeTestService(t *testing.T) (*payee.Service, *db.DB, *payee.Repository, func()) {
	t.Helper()

	database := dbtest.New(t)

	repo := payee.NewRepository(database)
	svc := payee.NewService(repo, database)

	cleanup := func() {}

	return svc, database, repo, cleanup
}

func TestPayeeServiceList(t *testing.T) {
	svc, _, repo, cleanup := createPayeeTestService(t)
	defer cleanup()

	names := []string{"Alpha Payee", "Beta Payee", "Gamma Payee"}
	for _, name := range names {
		if err := repo.Create(t.Context(), payee.NewPayee(name)); err != nil {
			t.Fatalf("Failed to create payee: %v", err)
		}
	}

	payees, err := svc.List(t.Context())
	if err != nil {
		t.Fatalf("Failed to list payees: %v", err)
	}
	if len(payees) != 3 {
		t.Errorf("Expected 3 payees, got %d", len(payees))
	}
	// Should be ordered by name
	if payees[0].Name != "Alpha Payee" {
		t.Errorf("Expected first payee 'Alpha Payee', got %q", payees[0].Name)
	}
}

// =============================================================================
// Auto-create Operations
// =============================================================================

func TestPayeeServiceGetOrCreate(t *testing.T) {
	svc, _, _, cleanup := createPayeeTestService(t)
	defer cleanup()

	t.Run("creates new payee when not found", func(t *testing.T) {
		py, created, err := svc.GetOrCreate(t.Context(), "New Payee")
		if err != nil {
			t.Fatalf("Failed to get or create: %v", err)
		}
		if !created {
			t.Error("Expected payee to be newly created")
		}
		if py.Name != "New Payee" {
			t.Errorf("Expected name 'New Payee', got %q", py.Name)
		}
	})

	t.Run("returns existing payee when found", func(t *testing.T) {
		// The payee "New Payee" was created in the previous sub-test
		py, created, err := svc.GetOrCreate(t.Context(), "New Payee")
		if err != nil {
			t.Fatalf("Failed to get or create: %v", err)
		}
		if created {
			t.Error("Expected payee to already exist")
		}
		if py.Name != "New Payee" {
			t.Errorf("Expected name 'New Payee', got %q", py.Name)
		}
	})
}

// =============================================================================
// Pattern Matching Operations
// =============================================================================

func TestPayeeServicePatternMatching(t *testing.T) {
	svc, database, repo, cleanup := createPayeeTestService(t)
	defer cleanup()

	// No production path writes an alias; ResolvePayee still matches the
	// aliases that a file has, so the test writes them.
	insertAlias := func(payeeID types.ID, pattern string, mt payee.MatchType) {
		t.Helper()
		if _, err := database.Conn().ExecContext(t.Context(),
			`INSERT INTO payee_aliases (id, payee_id, pattern, match_type) VALUES (?, ?, ?, ?)`,
			types.NewID(), payeeID, pattern, mt,
		); err != nil {
			t.Fatalf("Failed to create alias: %v", err)
		}
	}

	// Create payees with aliases
	amazon := payee.NewPayee("Amazon")
	if err := repo.Create(t.Context(), amazon); err != nil {
		t.Fatalf("Failed to create payee: %v", err)
	}
	insertAlias(amazon.ID, "AMZN", payee.MatchTypeContains)
	insertAlias(amazon.ID, "Amazon", payee.MatchTypeStartsWith)

	starbucks := payee.NewPayee("Starbucks")
	if err := repo.Create(t.Context(), starbucks); err != nil {
		t.Fatalf("Failed to create payee: %v", err)
	}
	insertAlias(starbucks.ID, "SBUX", payee.MatchTypeContains)

	t.Run("ResolvePayee by alias, with contains match", func(t *testing.T) {
		found, err := svc.ResolvePayee(t.Context(), "Payment AMZN Marketplace")
		if err != nil {
			t.Fatalf("Failed to find by pattern: %v", err)
		}
		if found == nil {
			t.Fatal("Expected to find Amazon payee")
		}
		if found.ID != amazon.ID {
			t.Errorf("Expected Amazon, got %q", found.Name)
		}
	})

	t.Run("ResolvePayee by alias, with starts_with match", func(t *testing.T) {
		found, err := svc.ResolvePayee(t.Context(), "Amazon Prime")
		if err != nil {
			t.Fatalf("Failed to find by pattern: %v", err)
		}
		if found == nil {
			t.Fatal("Expected to find Amazon payee")
		}
		if found.ID != amazon.ID {
			t.Errorf("Expected Amazon, got %q", found.Name)
		}
	})

	t.Run("ResolvePayee by alias, case-insensitive", func(t *testing.T) {
		found, err := svc.ResolvePayee(t.Context(), "payment amzn marketplace")
		if err != nil {
			t.Fatalf("Failed to find by pattern: %v", err)
		}
		if found == nil {
			t.Fatal("Expected to find Amazon payee")
		}
		if found.ID != amazon.ID {
			t.Errorf("Expected Amazon, got %q", found.Name)
		}
	})

	t.Run("ResolvePayee by alias, no match returns nil", func(t *testing.T) {
		found, err := svc.ResolvePayee(t.Context(), "Walmart Purchase")
		if err != nil {
			t.Fatalf("Failed to find by pattern: %v", err)
		}
		if found != nil {
			t.Errorf("Expected nil, got payee %q", found.Name)
		}
	})

	t.Run("ResolvePayee by exact name", func(t *testing.T) {
		found, err := svc.ResolvePayee(t.Context(), "Starbucks")
		if err != nil {
			t.Fatalf("Failed to resolve: %v", err)
		}
		if found == nil {
			t.Fatal("Expected to find Starbucks")
		}
		if found.ID != starbucks.ID {
			t.Errorf("Expected Starbucks, got %q", found.Name)
		}
	})

	t.Run("ResolvePayee by alias", func(t *testing.T) {
		found, err := svc.ResolvePayee(t.Context(), "SBUX Store #1234")
		if err != nil {
			t.Fatalf("Failed to resolve: %v", err)
		}
		if found == nil {
			t.Fatal("Expected to find Starbucks via alias")
		}
		if found.ID != starbucks.ID {
			t.Errorf("Expected Starbucks, got %q", found.Name)
		}
	})

	t.Run("ResolvePayee returns nil when not found", func(t *testing.T) {
		found, err := svc.ResolvePayee(t.Context(), "Unknown Store")
		if err != nil {
			t.Fatalf("Failed to resolve: %v", err)
		}
		if found != nil {
			t.Errorf("Expected nil, got payee %q", found.Name)
		}
	})

	t.Run("ResolveOrCreate creates when not found", func(t *testing.T) {
		py, created, err := svc.ResolveOrCreate(t.Context(), "Brand New Store")
		if err != nil {
			t.Fatalf("Failed to resolve or create: %v", err)
		}
		if !created {
			t.Error("Expected payee to be newly created")
		}
		if py.Name != "Brand New Store" {
			t.Errorf("Expected name 'Brand New Store', got %q", py.Name)
		}
	})

	t.Run("ResolveOrCreate finds existing by alias", func(t *testing.T) {
		py, created, err := svc.ResolveOrCreate(t.Context(), "SBUX Downtown")
		if err != nil {
			t.Fatalf("Failed to resolve or create: %v", err)
		}
		if created {
			t.Error("Expected to find existing payee via alias")
		}
		if py.ID != starbucks.ID {
			t.Errorf("Expected Starbucks, got %q", py.Name)
		}
	})
}
