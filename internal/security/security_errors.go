package security

import (
	"fmt"
	"strings"
)

// AmbiguousTickerError is returned when a ticker with no currency names more
// than one security. Matches has them, in the order of their currencies.
type AmbiguousTickerError struct {
	Ticker  string
	Matches []*Security
}

// Currencies names the currencies of the matches, for example "EUR and USD",
// or "CAD, EUR and USD".
func (e *AmbiguousTickerError) Currencies() string {
	names := make([]string, len(e.Matches))
	for i, sec := range e.Matches {
		names[i] = sec.Currency
	}
	last := len(names) - 1
	if last < 1 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:last], ", ") + " and " + names[last]
}

// Error gives the ID of each match: a command takes the ID in place of the
// ticker (see Service.GetByTickerOrID).
func (e *AmbiguousTickerError) Error() string {
	ids := make([]string, len(e.Matches))
	for i, sec := range e.Matches {
		ids[i] = fmt.Sprintf("%s for %s", sec.ID, sec.Currency)
	}
	return fmt.Sprintf("ticker %q is on file in %s; give the security ID in place of the ticker: %s",
		e.Ticker, e.Currencies(), strings.Join(ids, ", "))
}

// AlreadyHiddenError is returned when trying to hide an already hidden security.
type AlreadyHiddenError struct {
	ID string
}

func (e *AlreadyHiddenError) Error() string {
	return fmt.Sprintf("security %s is already hidden", e.ID)
}

// NotHiddenError is returned when trying to unhide a security that is not hidden.
type NotHiddenError struct {
	ID string
}

func (e *NotHiddenError) Error() string {
	return fmt.Sprintf("security %s is not hidden", e.ID)
}

// HasOpenPositionsError is returned when trying to hide a security with open positions.
type HasOpenPositionsError struct {
	ID string
}

func (e *HasOpenPositionsError) Error() string {
	return fmt.Sprintf("cannot hide security %s: has open positions", e.ID)
}

// HasDependentsError is returned when trying to delete a security with prices or transactions.
// Suggests hiding instead.
type HasDependentsError struct {
	ID         string
	Dependents string
	Count      int
}

func (e *HasDependentsError) Error() string {
	return fmt.Sprintf("cannot delete security %s: has %d %s; consider hiding instead", e.ID, e.Count, e.Dependents)
}
