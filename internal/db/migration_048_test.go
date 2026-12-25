package db

import (
	"slices"
	"strings"
	"testing"
)

// TestMigration048 checks that the migration drops category_spending and
// changes nothing else in the catalog, and that a new file has no such view.
func TestMigration048(t *testing.T) {
	t.Parallel()
	isView := func(sql string) bool { return strings.Contains(sql, "category_spending") }

	t.Run("upgrade from 47", func(t *testing.T) {
		t.Parallel()
		database := openAtVersion(t, 47)
		before := catalogSQL(t, database)
		if !slices.ContainsFunc(before, isView) {
			t.Fatal("precondition: version 47 has no category_spending view")
		}

		applyVersion(t, database, 48)

		want := slices.DeleteFunc(slices.Clone(before), isView)
		if len(want) != len(before)-1 {
			t.Fatalf("precondition: %d catalog objects name category_spending, want 1", len(before)-len(want))
		}
		if got := catalogSQL(t, database); !slices.Equal(got, want) {
			t.Errorf("catalog:\n  got:  %v\n  want: %v", got, want)
		}
	})

	t.Run("new file", func(t *testing.T) {
		t.Parallel()
		if slices.ContainsFunc(catalogSQL(t, newMigratedDB(t)), isView) {
			t.Error("a new file has the category_spending view")
		}
	})
}
