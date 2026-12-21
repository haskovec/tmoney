package category

import (
	"errors"
	"fmt"
	"strings"
)

// ErrMergeInTx is returned when MergeCategories is called on a service bound to
// an existing transaction via InTx. DuckDB forbids deleting a parent row in the
// same transaction that dereferenced its foreign keys, so MergeCategories must
// manage its own two-step transaction sequence.
var ErrMergeInTx = errors.New("cannot merge categories inside an existing transaction")

// IsSystemError is returned when trying to modify or delete a system category.
type IsSystemError struct {
	ID   string
	Name string
}

func (e *IsSystemError) Error() string {
	return fmt.Sprintf("cannot modify system category %q (%s)", e.Name, e.ID)
}

// MergeTypeMismatchError is returned when trying to merge categories of different types.
type MergeTypeMismatchError struct {
	SourceID   string
	SourceType string
	TargetID   string
	TargetType string
}

func (e *MergeTypeMismatchError) Error() string {
	return fmt.Sprintf("cannot merge categories: source %s is %s, target %s is %s",
		e.SourceID, e.SourceType, e.TargetID, e.TargetType)
}

// MergeSameError is returned when trying to merge a category into itself.
type MergeSameError struct {
	ID string
}

func (e *MergeSameError) Error() string {
	return fmt.Sprintf("cannot merge category %s into itself", e.ID)
}

// NameSeparatorError refuses a new or changed category name that holds the
// path separator. The separator divides a parent from a subcategory in a
// category path ("Food:Groceries"), so such a name reads as two names on the
// command line and in an import file. A name that is already on file keeps
// its separator, and an edit that does not change the name is not refused.
type NameSeparatorError struct {
	Name string
}

func (e *NameSeparatorError) Error() string {
	return fmt.Sprintf("category name %q must not contain %q: it separates a parent from a subcategory in a category path",
		e.Name, PathSeparator)
}

// CheckNewName refuses a new category name that holds the path separator
// (NameSeparatorError). Create runs it, Update runs it when the name changes,
// and a dialog can run it to show the error on its field.
func CheckNewName(name string) error {
	if strings.Contains(name, PathSeparator) {
		return &NameSeparatorError{Name: name}
	}
	return nil
}
