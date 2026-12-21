package category

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/types"
)

// TestMatchPath_Property checks MatchPath against a model on random
// two-level trees whose names repeat across parents and hold ':' and spaces.
// The model says the rule another way: a subcategory matches when some ':' of
// the reference has its parent's name before it and its own name after it,
// spaces around that ':' ignored. Path must give back a path that MatchPath
// matches.
func TestMatchPath_Property(t *testing.T) {
	pool := []string{"Food", "Groceries", "A", "B", "A:B", "B:A", "Dining Out", "Dining", "Food:Groceries"}
	model := func(all []*Category, ref string) []*Category {
		ref = strings.TrimSpace(ref)
		byID := map[types.ID]*Category{}
		for _, c := range all {
			byID[c.ID] = c
		}
		var out []*Category
		for _, c := range all {
			if c.IsTopLevel() {
				if c.Name == ref {
					out = append(out, c)
				}
				continue
			}
			p, ok := byID[c.ParentID.ID]
			if !ok {
				continue
			}
			for i := range len(ref) {
				if ref[i] == ':' && strings.TrimSpace(ref[:i]) == p.Name && strings.TrimSpace(ref[i+1:]) == c.Name {
					out = append(out, c)
					break
				}
			}
		}
		return out
	}

	rng := rand.New(rand.NewPCG(44, 2026))
	pick := func() string { return pool[rng.IntN(len(pool))] }
	var multi int
	for range 2000 {
		var all []*Category
		for range 1 + rng.IntN(6) {
			top := NewCategory(pick(), TypeExpense)
			all = append(all, top)
			for range rng.IntN(4) {
				all = append(all, NewSubcategory(pick(), top.ID, TypeExpense))
			}
		}
		// An orphan (its parent is not in the list) matches by no path.
		all = append(all, NewSubcategory(pick(), types.NewID(), TypeExpense))
		rng.Shuffle(len(all), func(i, j int) { all[i], all[j] = all[j], all[i] })

		byID := map[types.ID]*Category{}
		for _, c := range all {
			byID[c.ID] = c
		}
		refs := []string{"Nope", " Food : Groceries ", pick() + " :" + pick(), pick() + ":" + pick()}
		for _, c := range all {
			refs = append(refs, c.Name, Path(c, byID))
		}
		for _, ref := range refs {
			got, want := MatchPath(all, ref), model(all, ref)
			if !slices.Equal(got, want) {
				t.Fatalf("MatchPath(%q) = %v, want %v", ref, names(got), names(want))
			}
			if len(got) > 1 {
				multi++
			}
		}
		for _, c := range all {
			if _, ok := byID[c.ParentID.ID]; c.IsSubcategory() && !ok {
				continue
			}
			if !slices.Contains(MatchPath(all, Path(c, byID)), c) {
				t.Fatalf("MatchPath(Path(%q)) = %v does not hold it", Path(c, byID), names(MatchPath(all, Path(c, byID))))
			}
		}
	}
	if multi == 0 {
		t.Error("no reference matched two categories; the generator must reach it")
	}
}

func names(cs []*Category) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.Name
	}
	return out
}

// TestPath gives the path of a top-level category, a subcategory and an
// orphan whose parent is not in the map.
func TestPath(t *testing.T) {
	food := NewCategory("Food", TypeExpense)
	groceries := NewSubcategory("Groceries", food.ID, TypeExpense)
	orphan := NewSubcategory("Lost", types.NewID(), TypeExpense)
	byID := map[types.ID]*Category{food.ID: food, groceries.ID: groceries}
	for c, want := range map[*Category]string{food: "Food", groceries: "Food:Groceries", orphan: "Lost"} {
		if got := Path(c, byID); got != want {
			t.Errorf("Path(%q) = %q, want %q", c.Name, got, want)
		}
	}
}
