package security

import (
	"errors"
	"testing"

	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/dbtest"
)

// TestGetByTicker checks each state of a ticker that is on file in up to two
// currencies: it gives the one security that matches, or says why it cannot.
func TestGetByTicker(t *testing.T) {
	for _, tc := range []struct {
		name     string
		onFile   map[string]bool // currency -> hidden
		currency string
		want     string // the currency found; "" for none
		clash    string
	}{
		{"none", nil, "", "", ""},
		{"one, not USD", map[string]bool{"EUR": false}, "", "EUR", ""},
		{"one, other currency asked", map[string]bool{"EUR": false}, "USD", "", ""},
		{"two", map[string]bool{"EUR": false, "USD": false}, "", "", "EUR and USD"},
		{"two, currency asked", map[string]bool{"EUR": false, "USD": false}, "usd", "USD", ""},
		{"two, one hidden", map[string]bool{"EUR": true, "USD": false}, "", "USD", ""},
		{"two, hidden one asked", map[string]bool{"EUR": true, "USD": false}, "EUR", "EUR", ""},
		{"three", map[string]bool{"USD": false, "CAD": false, "EUR": false}, "", "", "CAD, EUR and USD"},
		{"two hidden", map[string]bool{"EUR": true, "USD": true}, "", "", "EUR and USD"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := dbtest.New(t)
			svc := NewService(NewRepository(database), database)
			for currency, hidden := range tc.onFile {
				sec := NewSecurity("FICT", "Fictional "+currency, TypeETF)
				sec.Currency, sec.Hidden = currency, hidden
				if err := svc.Create(t.Context(), sec); err != nil {
					t.Fatal(err)
				}
			}
			got, err := svc.GetByTicker(t.Context(), "FICT", tc.currency)
			var notFound *dberrors.NotFoundError
			var ambiguous *AmbiguousTickerError
			switch {
			case tc.want != "":
				if err != nil || got.Currency != tc.want {
					t.Errorf("got %v, %v, want the %s security", got, err, tc.want)
				}
			case tc.clash != "":
				if !errors.As(err, &ambiguous) || ambiguous.Currencies() != tc.clash {
					t.Errorf("got %v, %v, want a clash of %v", got, err, tc.clash)
				}
			case !errors.As(err, &notFound):
				t.Errorf("got %v, %v, want not found", got, err)
			}
		})
	}
}

// TestGetByTicker_AnEmptyTickerNamesNothing: securities with no ticker all
// have an empty one in the file. An empty argument must not pick one of them.
func TestGetByTicker_AnEmptyTickerNamesNothing(t *testing.T) {
	database := dbtest.New(t)
	svc := NewService(NewRepository(database), database)
	for _, name := range []string{"Fictional Trust One", "Fictional Trust Two"} {
		if err := svc.Create(t.Context(), NewSecurity("", name, TypeOther)); err != nil {
			t.Fatal(err)
		}
		got, err := svc.GetByTickerOrID(t.Context(), "")
		if _, notFound := errors.AsType[*dberrors.NotFoundError](err); !notFound {
			t.Errorf("after %s: got %v, %v, want not found", name, got, err)
		}
	}
}
