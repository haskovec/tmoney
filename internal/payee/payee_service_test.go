package payee

import (
	"testing"
)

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

func TestService_List(t *testing.T) {
	t.Run("returns all payees", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)
		svc := NewService(repo, database)

		if err := repo.Create(t.Context(), NewPayee("Payee1")); err != nil {
			t.Fatalf("Create error = %v", err)
		}
		if err := repo.Create(t.Context(), NewPayee("Payee2")); err != nil {
			t.Fatalf("Create error = %v", err)
		}

		payees, err := svc.List(t.Context())
		if err != nil {
			t.Fatalf("List() error = %v", err)
		}
		if len(payees) != 2 {
			t.Errorf("Expected 2 payees, got %d", len(payees))
		}
	})
}

func TestService_GetOrCreate(t *testing.T) {
	t.Run("returns existing payee", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)
		svc := NewService(repo, database)

		existing := NewPayee("Existing")
		if err := repo.Create(t.Context(), existing); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		p, created, err := svc.GetOrCreate(t.Context(), "Existing")
		if err != nil {
			t.Fatalf("GetOrCreate() error = %v", err)
		}
		if created {
			t.Error("GetOrCreate() should not create existing payee")
		}
		if p.ID != existing.ID {
			t.Error("GetOrCreate() returned wrong payee")
		}
	})

	t.Run("creates new payee", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)
		svc := NewService(repo, database)

		p, created, err := svc.GetOrCreate(t.Context(), "New Payee")
		if err != nil {
			t.Fatalf("GetOrCreate() error = %v", err)
		}
		if !created {
			t.Error("GetOrCreate() should create new payee")
		}
		if p.Name != "New Payee" {
			t.Errorf("Expected name 'New Payee', got %q", p.Name)
		}

		// Verify it was persisted
		retrieved, err := repo.GetByName(t.Context(), "New Payee")
		if err != nil {
			t.Fatalf("GetByName() error = %v", err)
		}
		if retrieved.ID != p.ID {
			t.Error("Created payee not found in database")
		}
	})

	t.Run("second call returns same payee", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)
		svc := NewService(repo, database)

		p1, created1, err := svc.GetOrCreate(t.Context(), "Test")
		if err != nil {
			t.Fatalf("First GetOrCreate() error = %v", err)
		}
		if !created1 {
			t.Error("First call should create")
		}

		p2, created2, err := svc.GetOrCreate(t.Context(), "Test")
		if err != nil {
			t.Fatalf("Second GetOrCreate() error = %v", err)
		}
		if created2 {
			t.Error("Second call should not create")
		}
		if p1.ID != p2.ID {
			t.Error("Both calls should return same payee")
		}
	})
}

func TestService_ResolvePayee(t *testing.T) {
	t.Run("finds by exact name", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)
		svc := NewService(repo, database)

		p := NewPayee("Coffee Shop")
		if err := repo.Create(t.Context(), p); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		resolved, err := svc.ResolvePayee(t.Context(), "Coffee Shop")
		if err != nil {
			t.Fatalf("ResolvePayee() error = %v", err)
		}
		if resolved == nil {
			t.Fatal("ResolvePayee() should find payee")
		}
		if resolved.ID != p.ID {
			t.Error("ResolvePayee() returned wrong payee")
		}
	})

	t.Run("finds by alias pattern", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)
		svc := NewService(repo, database)

		p := NewPayee("Amazon")
		if err := repo.Create(t.Context(), p); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		alias := testAlias(p.ID, "AMZN", MatchTypeContains)
		insertAlias(t, repo, alias)

		resolved, err := svc.ResolvePayee(t.Context(), "AMZN MARKETPLACE")
		if err != nil {
			t.Fatalf("ResolvePayee() error = %v", err)
		}
		if resolved == nil {
			t.Fatal("ResolvePayee() should find payee by alias")
		}
		if resolved.ID != p.ID {
			t.Error("ResolvePayee() returned wrong payee")
		}
	})

	t.Run("returns nil for no match", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)
		svc := NewService(repo, database)

		resolved, err := svc.ResolvePayee(t.Context(), "Unknown")
		if err != nil {
			t.Fatalf("ResolvePayee() error = %v", err)
		}
		if resolved != nil {
			t.Error("ResolvePayee() should return nil for no match")
		}
	})
}

func TestService_ResolveOrCreate(t *testing.T) {
	t.Run("returns existing payee by name", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)
		svc := NewService(repo, database)

		existing := NewPayee("Existing")
		if err := repo.Create(t.Context(), existing); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		p, created, err := svc.ResolveOrCreate(t.Context(), "Existing")
		if err != nil {
			t.Fatalf("ResolveOrCreate() error = %v", err)
		}
		if created {
			t.Error("Should not create - payee exists")
		}
		if p.ID != existing.ID {
			t.Error("Wrong payee returned")
		}
	})

	t.Run("returns payee matched by alias", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)
		svc := NewService(repo, database)

		p := NewPayee("Netflix")
		if err := repo.Create(t.Context(), p); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		alias := testAlias(p.ID, "NETFLIX.COM", MatchTypeStartsWith)
		insertAlias(t, repo, alias)

		resolved, created, err := svc.ResolveOrCreate(t.Context(), "NETFLIX.COM PAYMENT")
		if err != nil {
			t.Fatalf("ResolveOrCreate() error = %v", err)
		}
		if created {
			t.Error("Should not create - matched by alias")
		}
		if resolved.ID != p.ID {
			t.Error("Wrong payee returned")
		}
	})

	t.Run("creates new payee when not found", func(t *testing.T) {
		database := createTestDB(t)
		repo := NewRepository(database)
		svc := NewService(repo, database)

		p, created, err := svc.ResolveOrCreate(t.Context(), "New Store")
		if err != nil {
			t.Fatalf("ResolveOrCreate() error = %v", err)
		}
		if !created {
			t.Error("Should create new payee")
		}
		if p.Name != "New Store" {
			t.Errorf("Expected name 'New Store', got %q", p.Name)
		}
	})
}
