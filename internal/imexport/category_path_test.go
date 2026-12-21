package imexport_test

import (
	"errors"
	"testing"

	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/imexport"
	"github.com/haskovec/tmoney/internal/types"
)

// TestServiceCategoryResolver_PathRule: the import reads a category by its
// full path, by the rule of the CLI (category.MatchPath). A top-level name
// that holds a ':' resolves (the old resolver took the text before the first
// ':' as a parent, so the row was imported with no category), spaces around
// the ':' are ignored, a bare subcategory name is not a path, and a path that
// two categories have is refused, not given to the first one.
func TestServiceCategoryResolver_PathRule(t *testing.T) {
	e := newImportEnv(t)
	// The repository writes the names with a ':', which the service now
	// refuses: a file can hold such a name from before that rule.
	repo := category.NewRepository(e.db)
	create := func(c *category.Category) types.ID {
		t.Helper()
		if err := repo.Create(c); err != nil {
			t.Fatalf("create %q: %v", c.Name, err)
		}
		return c.ID
	}
	dining := category.NewCategory("Dining", category.TypeExpense)
	create(dining)
	coffee := create(category.NewSubcategory("Coffee", dining.ID, category.TypeExpense))
	airTop := create(category.NewCategory("Travel:Air", category.TypeExpense))
	bills := category.NewCategory("Bills", category.TypeExpense)
	create(bills)
	create(category.NewSubcategory("Card", bills.ID, category.TypeExpense))
	billsCard := category.NewCategory("Bills:Card", category.TypeExpense)
	create(billsCard)

	cats := imexport.NewServiceCategoryResolver(e.svc.Category)
	for name, want := range map[string]types.ID{
		"Dining:Coffee":     coffee,
		" Dining : Coffee ": coffee,
		"Travel:Air":        airTop,
		"Coffee":            {},
	} {
		got, err := cats.ResolveCategoryByName(name)
		if err != nil || got != want {
			t.Errorf("ResolveCategoryByName(%q) = %v, %v; want %v", name, got, err, want)
		}
	}

	_, err := cats.ResolveCategoryByName("Bills:Card")
	amb, ok := errors.AsType[*imexport.AmbiguousCategoryError](err)
	if !ok || amb.Count != 2 || amb.Category != "Bills:Card" {
		t.Fatalf("ResolveCategoryByName(Bills:Card) error = %v, want an AmbiguousCategoryError of 2 categories", err)
	}
	if want := `2 categories have the path "Bills:Card"; rename one of them, then import the row again`; err.Error() != want {
		t.Errorf("error = %q, want %q", err, want)
	}
}
