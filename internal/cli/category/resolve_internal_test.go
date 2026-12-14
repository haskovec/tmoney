package category

import (
	"strings"
	"testing"

	categorydom "github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/dbtest"
)

// TestResolve_TopLevelReadErrorStopsTheSearch: only a missing top-level row
// goes on to the scan of all categories. A failed read of the top-level name
// stops the search and names that lookup, the same as the category resolvers
// of `transaction edit` and `scheduled edit`.
func TestResolve_TopLevelReadErrorStopsTheSearch(t *testing.T) {
	database := dbtest.New(t)
	svc := categorydom.NewService(categorydom.NewRepository(database), database).InTx(dbtest.Closed(t))

	_, err := categoryResolver{svc: svc}.resolve("Groceries")
	if err == nil {
		t.Fatal("resolve on a closed database: got no error")
	}
	if got := err.Error(); !strings.HasPrefix(got, `failed to look up category "Groceries": `) ||
		!strings.Contains(got, dbtest.ClosedMessage) {
		t.Errorf("error = %q, want the failed lookup of \"Groceries\" with the cause %q", got, dbtest.ClosedMessage)
	}
}
