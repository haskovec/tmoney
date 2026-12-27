package imexport

import (
	"context"
	"errors"
	"fmt"

	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/security"
)

// TickerResolver finds the security that a ticker names (see
// security.Service.GetByTicker).
type TickerResolver interface {
	GetByTicker(ctx context.Context, ticker, currency string) (*security.Security, error)
}

// PriceSecurity finds the security of a price row. The CLI and the TUI import
// both use it, so a file gives the same securities in both. When the row names
// no security, or more than one, reason tells the user why the row cannot be
// imported, and sec is nil. err is a failed read only.
func PriceSecurity(ctx context.Context, r TickerResolver, rec PriceRecord) (sec *security.Security, reason string, err error) {
	sec, err = r.GetByTicker(ctx, rec.Ticker, rec.Currency)
	var notFound *dberrors.NotFoundError
	var ambiguous *security.AmbiguousTickerError
	switch {
	case err == nil:
		return sec, "", nil
	case errors.As(err, &notFound) && rec.Currency != "":
		return nil, fmt.Sprintf("unknown ticker %q in %s", rec.Ticker, rec.Currency), nil
	case errors.As(err, &notFound):
		return nil, fmt.Sprintf("unknown ticker %q", rec.Ticker), nil
	case errors.As(err, &ambiguous):
		return nil, fmt.Sprintf("ticker %q is on file in %s; give the currency in a Currency column", rec.Ticker, ambiguous.Currencies()), nil
	default:
		return nil, "", err
	}
}
