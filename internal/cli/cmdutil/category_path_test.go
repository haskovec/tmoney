package cmdutil_test

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/cli/cmdutil"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/types"
)

// categoryNamePool gives the names of the random trees. The names repeat
// across parents and levels, a top-level name can equal the path of a
// subcategory ("Food:Groceries", "A:B"), and two names have a space inside,
// so each rule of ResolveCategory and each ambiguity comes up.
var categoryNamePool = []string{
	"Food", "Groceries", "Home", "Gas", "A", "B", "Dining Out", "Dining",
	"Food:Groceries", "A:B", "B:A",
}

// pathOutcome is what a reference gives: the ID of the one category that it
// names, the sorted paths of an ambiguous reference, or neither (not found).
// rule is the rule that decided it: "path", "name" or "" (not found).
type pathOutcome struct {
	id        types.ID
	ambiguous []string
	ids       []types.ID // of an ambiguous reference, in the order of ambiguous
	rule      string
}

// modelResolve is the model of ResolveCategory, written as the rules say and
// not as the code does them: a subcategory's path matches when some ':' of
// the reference has the parent's name before it and the child's name after
// it, with spaces around the ':' ignored.
func modelResolve(all []*category.Category, ref string) pathOutcome {
	ref = strings.TrimSpace(ref)
	byID := map[types.ID]*category.Category{}
	for _, c := range all {
		byID[c.ID] = c
	}
	path := func(c *category.Category) string {
		if p, ok := byID[c.ParentID.ID]; ok && c.IsSubcategory() {
			return p.Name + ":" + c.Name
		}
		return c.Name
	}
	pathMatches := func(c *category.Category) bool {
		if c.IsTopLevel() {
			return c.Name == ref
		}
		p, ok := byID[c.ParentID.ID]
		if !ok {
			return false
		}
		for i, r := range ref {
			if r == ':' && strings.TrimSpace(ref[:i]) == p.Name && strings.TrimSpace(ref[i+1:]) == c.Name {
				return true
			}
		}
		return false
	}
	var byPath, byName []*category.Category
	for _, c := range all {
		if pathMatches(c) {
			byPath = append(byPath, c)
		}
		if c.IsSubcategory() && c.Name == ref {
			byName = append(byName, c)
		}
	}
	for i, m := range [][]*category.Category{byPath, byName} {
		rule := []string{"path", "name"}[i]
		switch {
		case len(m) == 1:
			return pathOutcome{id: m[0].ID, rule: rule}
		case len(m) > 1:
			slices.SortFunc(m, func(a, b *category.Category) int {
				if c := strings.Compare(path(a), path(b)); c != 0 {
					return c
				}
				return strings.Compare(a.ID.String(), b.ID.String())
			})
			out := pathOutcome{rule: rule}
			for _, c := range m {
				out.ambiguous = append(out.ambiguous, path(c))
				out.ids = append(out.ids, c.ID)
			}
			return out
		}
	}
	return pathOutcome{}
}

// TestResolveCategory_Property builds random two-level category trees, with
// names shared between parents and top-level names equal to the paths of
// subcategories, and checks ResolveCategory against the model on the path,
// the name and a spaced path of each category, on pairs of pool names, and on
// a name that is not on file. Each kind of outcome must come up.
func TestResolveCategory_Property(t *testing.T) {
	seen := map[string]int{}
	for seed := range uint64(40) {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, 44))
			database := dbtest.New(t)
			repo := category.NewRepository(database)
			svc := category.NewService(repo, database)
			pick := func() string { return categoryNamePool[rng.IntN(len(categoryNamePool))] }

			// Names are unique among the children of one parent and among the
			// top-level categories, as the repository requires. The repository
			// writes them, as the service now refuses a new name with a ':';
			// a file can hold one from before that rule.
			var all []*category.Category
			topNames := map[string]bool{}
			for range 1 + rng.IntN(8) {
				name := pick()
				if topNames[name] {
					continue
				}
				topNames[name] = true
				top := category.NewCategory(name, category.TypeExpense)
				if err := repo.Create(t.Context(), top); err != nil {
					t.Fatalf("create %q: %v", top.Name, err)
				}
				all = append(all, top)
				childNames := map[string]bool{}
				for range rng.IntN(5) {
					name := pick()
					if childNames[name] {
						continue
					}
					childNames[name] = true
					child := category.NewSubcategory(name, top.ID, category.TypeExpense)
					if err := repo.Create(t.Context(), child); err != nil {
						t.Fatalf("create %q under %q: %v", child.Name, top.Name, err)
					}
					all = append(all, child)
				}
			}

			refs := []string{"Nope", "Food:Nope", " Food : Groceries "}
			for _, c := range all {
				refs = append(refs, c.Name)
				if c.IsSubcategory() {
					for _, p := range all {
						if p.ID == c.ParentID.ID {
							refs = append(refs, p.Name+":"+c.Name, p.Name+" : "+c.Name)
						}
					}
				}
			}
			for range 8 {
				refs = append(refs, pick()+":"+pick())
			}

			for _, ref := range refs {
				want := modelResolve(all, ref)
				got, err := cmdutil.ResolveCategory(t.Context(), svc, ref)
				switch {
				case want.ambiguous != nil:
					seen["ambiguous by "+want.rule]++
					amb, ok := errors.AsType[*cmdutil.AmbiguousCategoryError](err)
					if !ok {
						t.Fatalf("ResolveCategory(%q) = %v, %v; want ambiguous %q", ref, got, err, want.ambiguous)
					}
					if !slices.Equal(amb.Paths, want.ambiguous) || !slices.Equal(amb.IDs, want.ids) {
						t.Errorf("ResolveCategory(%q) paths, IDs = %q, %v; want %q, %v", ref, amb.Paths, amb.IDs, want.ambiguous, want.ids)
					}
					// A collision of full paths names the IDs, as no path
					// tells the categories apart; else the error names the
					// paths.
					if amb.SamePath != (want.rule == "path") {
						t.Errorf("ResolveCategory(%q) SamePath = %v, want %v", ref, amb.SamePath, want.rule == "path")
					}
					for i, p := range want.ambiguous {
						name := fmt.Sprintf("%q", p)
						if amb.SamePath {
							name = want.ids[i].String()
						}
						if !strings.Contains(err.Error(), name) {
							t.Errorf("ResolveCategory(%q) error %q does not name %s", ref, err, name)
						}
					}
				case !want.id.IsNil():
					if err != nil {
						t.Fatalf("ResolveCategory(%q): %v; want %s", ref, err, want.id)
					}
					if got.ID != want.id {
						t.Errorf("ResolveCategory(%q) = %s %q, want %s", ref, got.ID, got.Name, want.id)
					}
					if got.IsSubcategory() {
						seen["subcategory by "+want.rule]++
					} else {
						seen["top-level by "+want.rule]++
					}
					// The ID of a category always names it.
					byID, err := cmdutil.ResolveCategory(t.Context(), svc, got.ID.String())
					if err != nil || byID.ID != got.ID {
						t.Errorf("ResolveCategory(%s) = %v, %v; want the same category", got.ID, byID, err)
					}
				default:
					seen["not found"]++
					if err == nil {
						t.Fatalf("ResolveCategory(%q) = %s %q, want not found", ref, got.ID, got.Name)
					}
					if want := fmt.Sprintf("category %q not found", strings.TrimSpace(ref)); err.Error() != want {
						t.Errorf("ResolveCategory(%q) error = %q, want %q", ref, err, want)
					}
				}
			}
		})
	}
	t.Logf("outcomes: %v", seen)
	for _, kind := range []string{
		"top-level by path", "subcategory by path", "subcategory by name",
		"ambiguous by path", "ambiguous by name", "not found",
	} {
		if seen[kind] == 0 {
			t.Errorf("no reference gave the outcome %q; the generator must reach it", kind)
		}
	}
}

// TestResolveCategory_Examples gives each rule one plain case.
func TestResolveCategory_Examples(t *testing.T) {
	database := dbtest.New(t)
	repo := category.NewRepository(database)
	svc := category.NewService(repo, database)
	// The repository writes "Travel:Air", which the service now refuses: a
	// file can hold such a name from before that rule.
	create := func(c *category.Category) *category.Category {
		t.Helper()
		if err := repo.Create(t.Context(), c); err != nil {
			t.Fatalf("create %q: %v", c.Name, err)
		}
		return c
	}
	food := create(category.NewCategory("Food", category.TypeExpense))
	foodGroceries := create(category.NewSubcategory("Groceries", food.ID, category.TypeExpense))
	shopping := create(category.NewCategory("Shopping", category.TypeExpense))
	create(category.NewSubcategory("Groceries", shopping.ID, category.TypeExpense))
	snacks := create(category.NewSubcategory("Snacks", food.ID, category.TypeExpense))
	travel := create(category.NewCategory("Travel", category.TypeExpense))
	colon := create(category.NewCategory("Travel:Air", category.TypeExpense))

	for _, tc := range []struct {
		ref  string
		want types.ID
	}{
		{"Food", food.ID},
		{"Food:Groceries", foodGroceries.ID},
		{"  Food : Groceries ", foodGroceries.ID},
		{"Snacks", snacks.ID},
		{"Travel", travel.ID},
		{"Travel:Air", colon.ID},
		{foodGroceries.ID.String(), foodGroceries.ID},
	} {
		got, err := cmdutil.ResolveCategory(t.Context(), svc, tc.ref)
		if err != nil {
			t.Errorf("ResolveCategory(%q): %v", tc.ref, err)
			continue
		}
		if got.ID != tc.want {
			t.Errorf("ResolveCategory(%q) = %q, want %s", tc.ref, got.Name, tc.want)
		}
	}

	_, err := cmdutil.ResolveCategory(t.Context(), svc, "Groceries")
	want := `category "Groceries" is ambiguous: it names "Food:Groceries", "Shopping:Groceries"; ` +
		"give the full Parent:Subcategory path, or the category's ID (see `tmoney category list --show-ids`)"
	if err == nil || err.Error() != want {
		t.Errorf("ResolveCategory(Groceries) error = %v, want %q", err, want)
	}

	for _, ref := range []string{"", "   "} {
		if _, err := cmdutil.ResolveCategory(t.Context(), svc, ref); err == nil || err.Error() != "category reference must not be empty" {
			t.Errorf("ResolveCategory(%q) error = %v, want the empty reference error", ref, err)
		}
	}

	missing := types.NewID()
	if _, err := cmdutil.ResolveCategory(t.Context(), svc, missing.String()); err == nil ||
		err.Error() != fmt.Sprintf("category %q not found", missing.String()) {
		t.Errorf("ResolveCategory(missing ID) error = %v, want not found", err)
	}
}

// TestResolveCategory_ReadErrorIsNotNotFound: a failed read stops the search
// and names the lookup, so the user does not think that the name has a typo.
func TestResolveCategory_ReadErrorIsNotNotFound(t *testing.T) {
	database := dbtest.New(t)
	svc := category.NewService(category.NewRepository(database), database).InTx(dbtest.Closed(t))

	for _, ref := range []string{"Groceries", "Food:Groceries", types.NewID().String()} {
		_, err := cmdutil.ResolveCategory(t.Context(), svc, ref)
		if err == nil {
			t.Fatalf("ResolveCategory(%q) on a closed database: got no error", ref)
		}
		if got := err.Error(); !strings.HasPrefix(got, fmt.Sprintf("failed to look up category %q: ", ref)) ||
			!strings.Contains(got, dbtest.ClosedMessage) {
			t.Errorf("ResolveCategory(%q) error = %q, want the failed lookup with the cause %q", ref, got, dbtest.ClosedMessage)
		}
	}
}

// TestResolveCategory_SamePathNamesTheIDs: a top-level "Travel:Air" and the
// subcategory Air of Travel both have the path "Travel:Air", so the error
// names both IDs and says to rename one; it does not ask for the full path
// that the user gave (review of PR #238). A file can hold such names from
// before a new name was refused a ':'.
func TestResolveCategory_SamePathNamesTheIDs(t *testing.T) {
	database := dbtest.New(t)
	repo := category.NewRepository(database)
	svc := category.NewService(repo, database)
	travel := category.NewCategory("Travel", category.TypeExpense)
	air := category.NewSubcategory("Air", travel.ID, category.TypeExpense)
	colon := category.NewCategory("Travel:Air", category.TypeExpense)
	for _, c := range []*category.Category{travel, air, colon} {
		if err := repo.Create(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
	ids := []string{air.ID.String(), colon.ID.String()}
	slices.Sort(ids)

	_, err := cmdutil.ResolveCategory(t.Context(), svc, " Travel:Air ")
	want := fmt.Sprintf("category path %q names 2 categories (IDs %s, %s); give the ID of one "+
		"(see `tmoney category list --show-ids`), or rename one of them", "Travel:Air", ids[0], ids[1])
	if err == nil || err.Error() != want {
		t.Errorf("error = %v, want %q", err, want)
	}
	for _, id := range []types.ID{air.ID, colon.ID} {
		if got, err := cmdutil.ResolveCategory(t.Context(), svc, id.String()); err != nil || got.ID != id {
			t.Errorf("ResolveCategory(%s) = %v, %v; the ID names it", id, got, err)
		}
	}
}
