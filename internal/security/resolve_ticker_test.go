package security

import (
	"errors"
	"slices"
	"testing"

	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/dbtest"
)

// TestResolveTicker checks each state of a ticker that is on file in up to two
// currencies: it gives the one security that matches, or says why it cannot.
func TestResolveTicker(t *testing.T) {
	for _, tc := range []struct {
		name     string
		onFile   map[string]bool // currency -> hidden
		currency string
		want     string // the currency found; "" for none
		clash    []string
	}{
		{"none", nil, "", "", nil},
		{"one, not USD", map[string]bool{"EUR": false}, "", "EUR", nil},
		{"one, other currency asked", map[string]bool{"EUR": false}, "USD", "", nil},
		{"two", map[string]bool{"EUR": false, "USD": false}, "", "", []string{"EUR", "USD"}},
		{"two, currency asked", map[string]bool{"EUR": false, "USD": false}, "usd", "USD", nil},
		{"two, one hidden", map[string]bool{"EUR": true, "USD": false}, "", "USD", nil},
		{"two, hidden one asked", map[string]bool{"EUR": true, "USD": false}, "EUR", "EUR", nil},
		{"two hidden", map[string]bool{"EUR": true, "USD": true}, "", "", []string{"EUR", "USD"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := dbtest.New(t)
			svc := NewService(NewRepository(database), database)
			for currency, hidden := range tc.onFile {
				sec := NewSecurity("FICT", "Fictional "+currency, TypeETF)
				sec.Currency, sec.Hidden = currency, hidden
				if err := svc.Create(sec); err != nil {
					t.Fatal(err)
				}
			}
			got, err := svc.ResolveTicker("FICT", tc.currency)
			var notFound *dberrors.NotFoundError
			var ambiguous *AmbiguousTickerError
			switch {
			case tc.want != "":
				if err != nil || got.Currency != tc.want {
					t.Errorf("got %v, %v, want the %s security", got, err, tc.want)
				}
			case tc.clash != nil:
				if !errors.As(err, &ambiguous) || !slices.Equal(ambiguous.Currencies, tc.clash) {
					t.Errorf("got %v, %v, want a clash of %v", got, err, tc.clash)
				}
			case !errors.As(err, &notFound):
				t.Errorf("got %v, %v, want not found", got, err)
			}
		})
	}
}
