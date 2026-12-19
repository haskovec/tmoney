package report

import (
	"testing"

	"github.com/haskovec/tmoney/internal/types"
)

func TestSortCategoriesByAmount(t *testing.T) {
	cats := []CategorySpending{
		{Name: "Groceries", Amount: types.MustNewMoney("50")},
		{Name: "Rent", Amount: types.MustNewMoney("900")},
		{Name: "Dining", Amount: types.MustNewMoney("50")},
		{Name: "Coffee", Amount: types.MustNewMoney("50")},
	}
	sortCategoriesByAmount(cats)

	want := []string{"Rent", "Coffee", "Dining", "Groceries"}
	for i, name := range want {
		if cats[i].Name != name {
			t.Errorf("position %d = %q, want %q (amount desc, then name)", i, cats[i].Name, name)
		}
	}
}

// Two categories with one name and one amount (a file can hold them: the
// schema has no unique index on the name) sort by ID, so the order never
// depends on the map that they come from.
func TestSortCategoriesByAmount_SameNameSortsByID(t *testing.T) {
	first := types.MustParseID("00000000-0000-7000-8000-000000000001")
	second := types.MustParseID("00000000-0000-7000-8000-000000000002")
	for _, in := range [][]types.ID{{first, second}, {second, first}} {
		cats := []CategorySpending{
			{CategoryID: in[0], Name: "Other", Amount: types.MustNewMoney("25")},
			{CategoryID: in[1], Name: "Other", Amount: types.MustNewMoney("25")},
		}
		sortCategoriesByAmount(cats)
		if cats[0].CategoryID != first || cats[1].CategoryID != second {
			t.Errorf("order = %s, %s; want %s first", cats[0].CategoryID, cats[1].CategoryID, first)
		}
	}
}
