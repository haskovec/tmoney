package cmdutil

import (
	"errors"
	"testing"

	"github.com/haskovec/tmoney/internal/dberrors"
)

func TestLookupError(t *testing.T) {
	t.Run("a missing row is not found", func(t *testing.T) {
		err := LookupError(&dberrors.NotFoundError{Entity: "account", ID: "Chequing"}, "account %q", "Chequing")
		if got, want := err.Error(), `account "Chequing" not found`; got != want {
			t.Errorf("LookupError() = %q, want %q", got, want)
		}
	})

	t.Run("a wrapped missing row is not found", func(t *testing.T) {
		cause := &dberrors.NotFoundError{Entity: "transaction", ID: "42"}
		err := LookupError(errors.Join(errors.New("context"), cause), "transaction %s", "42")
		if got, want := err.Error(), "transaction 42 not found"; got != want {
			t.Errorf("LookupError() = %q, want %q", got, want)
		}
	})

	t.Run("a failed read is not not found", func(t *testing.T) {
		cause := errors.New("database is locked")
		err := LookupError(cause, "account %q", "Chequing")
		if got, want := err.Error(), `failed to look up account "Chequing": database is locked`; got != want {
			t.Errorf("LookupError() = %q, want %q", got, want)
		}
		if !errors.Is(err, cause) {
			t.Errorf("LookupError() = %v, want it to wrap %v", err, cause)
		}
	})
}
