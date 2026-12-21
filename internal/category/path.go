package category

import (
	"strings"

	"github.com/haskovec/tmoney/internal/types"
)

// PathSeparator separates a parent's name from a subcategory's name in the
// full path of a category ("Food:Groceries"): the form that the CLI takes,
// that an export writes and that an import reads.
const PathSeparator = ":"

// Path gives the full path of c: its name for a top-level category, and
// "Parent:Subcategory" for a subcategory whose parent is in byID.
func Path(c *Category, byID map[types.ID]*Category) string {
	if c.IsSubcategory() {
		if parent, ok := byID[c.ParentID.ID]; ok {
			return parent.Name + PathSeparator + c.Name
		}
	}
	return c.Name
}

// MatchPath gives each category in all whose full path is ref, in the order
// of all. Spaces at the ends of ref, and around the separator of a
// subcategory's path, are ignored. A name can hold a ':' (no rule refuses
// one), so a subcategory matches when ref is the name of its parent, a ':'
// and its own name, whatever ':' the names hold: a top-level "Travel:Air"
// and the subcategory Air of a top-level Travel both have the path
// "Travel:Air", and both match it.
func MatchPath(all []*Category, ref string) []*Category {
	ref = strings.TrimSpace(ref)
	byID := make(map[types.ID]*Category, len(all))
	for _, c := range all {
		byID[c.ID] = c
	}
	var matches []*Category
	for _, c := range all {
		if c.IsTopLevel() {
			if c.Name == ref {
				matches = append(matches, c)
			}
			continue
		}
		if parent, ok := byID[c.ParentID.ID]; ok && isSubcategoryPath(ref, parent.Name, c.Name) {
			matches = append(matches, c)
		}
	}
	return matches
}

// isSubcategoryPath reports whether ref is parent, the separator and child,
// with any spaces around the separator. ref has no space at either end.
func isSubcategoryPath(ref, parent, child string) bool {
	rest, ok := strings.CutPrefix(ref, parent)
	if !ok {
		return false
	}
	rest, ok = strings.CutPrefix(strings.TrimSpace(rest), PathSeparator)
	return ok && strings.TrimSpace(rest) == child
}
