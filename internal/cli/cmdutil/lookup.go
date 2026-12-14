package cmdutil

import (
	"errors"
	"fmt"

	"github.com/haskovec/tmoney/internal/dberrors"
)

// LookupError returns the error for a lookup that failed with err. format and
// args name the record that the command looked for, for example `account %q`.
// When no row matches (a dberrors.NotFoundError), the error says "<record> not
// found". Any other error is a failed read, for example of a locked or damaged
// file: the error says that the lookup failed and wraps err, so that the user
// does not think that the name has a typo.
func LookupError(err error, format string, args ...any) error {
	what := fmt.Sprintf(format, args...)
	if _, notFound := errors.AsType[*dberrors.NotFoundError](err); notFound {
		return fmt.Errorf("%s not found", what)
	}
	return fmt.Errorf("failed to look up %s: %w", what, err)
}
