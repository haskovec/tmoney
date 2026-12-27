package cmdutil

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/types"
)

// AmbiguousCategoryError is the error of a category reference that names more
// than one category. Paths gives the full path of each match ("Parent" or
// "Parent:Subcategory"), in sorted order, and IDs the ID of each, in the same
// order.
//
// SamePath is true when the reference is the full path of each match: a
// top-level "Travel:Air" and the subcategory Air of Travel, names that a file
// can hold from before a new name was refused a ':'. Then no path tells the
// matches apart, so the error names their IDs and says to rename one.
type AmbiguousCategoryError struct {
	Ref      string
	Paths    []string
	IDs      []types.ID
	SamePath bool
}

func (e *AmbiguousCategoryError) Error() string {
	if e.SamePath {
		ids := make([]string, len(e.IDs))
		for i, id := range e.IDs {
			ids[i] = id.String()
		}
		return fmt.Sprintf("category path %q names %d categories (IDs %s); "+
			"give the ID of one (see `tmoney category list --show-ids`), "+
			"or rename one of them",
			e.Ref, len(e.IDs), strings.Join(ids, ", "))
	}
	quoted := make([]string, len(e.Paths))
	for i, p := range e.Paths {
		quoted[i] = fmt.Sprintf("%q", p)
	}
	return fmt.Sprintf("category %q is ambiguous: it names %s; "+
		"give the full Parent:Subcategory path, or the category's ID "+
		"(see `tmoney category list --show-ids`)",
		e.Ref, strings.Join(quoted, ", "))
}

// ResolveCategory finds the one category that a reference from a command line
// names. Every command that takes a category (`transaction add` and `edit`,
// their --split lines, `scheduled add` and `edit`, `transfer add` and `edit`,
// and the `category` commands) uses it. The reference is, in this order:
//
//   - a category ID (a UUID);
//   - the full path of a category (category.MatchPath): the name of a
//     top-level category, or "Parent:Subcategory", with spaces around the ':'
//     ignored;
//   - the name of one subcategory, with no parent.
//
// A full path wins over a subcategory name, so "Groceries" names a top-level
// Groceries and not Food:Groceries. A reference that two or more categories
// match at the first rule that matches is an *AmbiguousCategoryError, which
// names their paths: for example two subcategories named Groceries under Food
// and under Shopping. The import reads a category by the same path rule, but
// takes no subcategory name with no parent.
func ResolveCategory(svc *category.Service, ref string) (*category.Category, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, fmt.Errorf("category reference must not be empty")
	}

	if id, err := types.ParseID(ref); err == nil {
		cat, err := svc.GetByID(context.TODO(), id)
		if err != nil {
			return nil, LookupError(err, "category %q", ref)
		}
		return cat, nil
	}

	all, err := svc.List(context.TODO())
	if err != nil {
		return nil, fmt.Errorf("failed to look up category %q: %w", ref, err)
	}
	var byName []*category.Category
	for _, c := range all {
		if c.IsSubcategory() && c.Name == ref {
			byName = append(byName, c)
		}
	}

	for rule, matches := range [][]*category.Category{category.MatchPath(all, ref), byName} {
		switch len(matches) {
		case 0:
			continue
		case 1:
			return matches[0], nil
		default:
			byID := make(map[types.ID]*category.Category, len(all))
			for _, c := range all {
				byID[c.ID] = c
			}
			slices.SortFunc(matches, func(a, b *category.Category) int {
				return cmp.Or(strings.Compare(category.Path(a, byID), category.Path(b, byID)),
					strings.Compare(a.ID.String(), b.ID.String()))
			})
			amb := &AmbiguousCategoryError{Ref: ref, SamePath: rule == 0}
			for _, c := range matches {
				amb.Paths = append(amb.Paths, category.Path(c, byID))
				amb.IDs = append(amb.IDs, c.ID)
			}
			return nil, amb
		}
	}
	return nil, fmt.Errorf("category %q not found", ref)
}
