package category

import (
	"errors"
	"strings"
	"testing"
	"testing/quick"
)

// TestCheckNewName_Property: any name is refused exactly when it holds the
// path separator, and the error names it.
func TestCheckNewName_Property(t *testing.T) {
	check := func(name string) bool {
		err := CheckNewName(name)
		if !strings.Contains(name, PathSeparator) {
			return err == nil
		}
		sepErr, ok := errors.AsType[*NameSeparatorError](err)
		return ok && sepErr.Name == name
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 5000}); err != nil {
		t.Error(err)
	}
	for _, name := range []string{":", "A:B", "Food:", ":Food", "Travel : Air"} {
		if !check(name) {
			t.Errorf("CheckNewName(%q) = %v, want a NameSeparatorError", name, CheckNewName(name))
		}
	}
}

// TestService_NameSeparator: Create refuses a top-level category and a
// subcategory whose name holds a ':', and Update refuses a rename to such a
// name; both write nothing. A name with a ':' that is on file from before the
// rule stays: an edit that keeps it is not refused, and it can be renamed to
// a name with no ':'.
func TestService_NameSeparator(t *testing.T) {
	database := createTestDB(t)
	repo := NewRepository(database)
	svc := NewService(repo, database)
	count := func() int {
		t.Helper()
		all, err := svc.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return len(all)
	}
	refused := func(what string, err error, name string) {
		t.Helper()
		sepErr, ok := errors.AsType[*NameSeparatorError](err)
		if !ok || sepErr.Name != name {
			t.Errorf("%s: error = %v, want a NameSeparatorError for %q", what, err, name)
		}
	}

	food := NewCategory("Food", TypeExpense)
	if err := svc.Create(t.Context(), food); err != nil {
		t.Fatal(err)
	}
	before := count()
	refused("create top-level", svc.Create(t.Context(), NewCategory("Food:Snacks", TypeExpense)), "Food:Snacks")
	refused("create subcategory", svc.Create(t.Context(), NewSubcategory("Snacks:Chips", food.ID, TypeExpense)), "Snacks:Chips")
	if got := count(); got != before {
		t.Errorf("categories = %d after the refused creates, want %d", got, before)
	}

	renamed := *food
	renamed.Name = "Food:Dining"
	refused("rename", svc.Update(t.Context(), &renamed), "Food:Dining")
	if got, err := svc.GetByID(t.Context(), food.ID); err != nil || got.Name != "Food" {
		t.Errorf("after the refused rename: %v, %v; want the name Food", got, err)
	}

	// A name with a ':' from before the rule.
	legacy := NewCategory("Travel:Air", TypeExpense)
	if err := repo.Create(t.Context(), legacy); err != nil {
		t.Fatal(err)
	}
	kept := *legacy
	kept.Type = TypeIncome
	if err := svc.Update(t.Context(), &kept); err != nil {
		t.Fatalf("an edit that keeps the name %q: %v", legacy.Name, err)
	}
	clean := kept
	clean.Name = "Air Travel"
	if err := svc.Update(t.Context(), &clean); err != nil {
		t.Fatalf("a rename of %q to %q: %v", legacy.Name, clean.Name, err)
	}
	if got, err := svc.GetByID(t.Context(), legacy.ID); err != nil || got.Name != "Air Travel" || got.Type != TypeIncome {
		t.Errorf("after the edits: %+v, %v; want Air Travel, income", got, err)
	}
	if err := svc.Update(t.Context(), &Category{ID: legacy.ID, Name: "Air:Travel", Type: TypeIncome}); err == nil {
		t.Error("a rename back to a name with a ':' was not refused")
	}
}
