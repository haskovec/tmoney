package price

import (
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/alpacahq/alpacadecimal"

	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// refreshCase is one security of TestRefreshPrices_KeepsStoredPrices_Property:
// the prices on file before the refresh, keyed by date, and the quote that
// the provider gives for it.
type refreshCase struct {
	sec    *security.Security
	stored map[types.Date]*Price
	quote  *Quote
}

// refreshPropertyDays is the number of dates that a case can use, from
// refreshPropertyBase on. Few dates make a stored price on the quote's date,
// and a later one, frequent.
const refreshPropertyDays = 6

var refreshPropertyBase = types.MustParseDate("2026-04-01")

// randomCents gives a positive price of at most $999.99.
func randomCents(rng *rand.Rand) types.Money {
	return types.NewMoneyFromDecimal(alpacadecimal.New(int64(1+rng.IntN(99_999)), -2))
}

// newRefreshCase stores a random set of prices for a new security, each with
// a random source, and gives the provider a quote on a random date.
func newRefreshCase(t *testing.T, svc *Service, fp *fakeProvider, secRepo *security.Repository, rng *rand.Rand, ticker string) *refreshCase {
	t.Helper()
	c := &refreshCase{
		sec:    mustCreateSecurity(t, secRepo, ticker, "USD"),
		stored: make(map[types.Date]*Price),
	}
	sources := AllSources()
	for day := range refreshPropertyDays {
		if rng.IntN(2) == 0 {
			continue
		}
		p := NewPrice(c.sec.ID, refreshPropertyBase.AddDays(day), randomCents(rng), sources[rng.IntN(len(sources))])
		if err := svc.repo.Create(t.Context(), p); err != nil {
			t.Fatalf("store %s price on %s: %v", ticker, p.Date, err)
		}
		c.stored[p.Date] = p
	}
	c.quote = &Quote{
		Date:     refreshPropertyBase.AddDays(rng.IntN(refreshPropertyDays)),
		Price:    randomCents(rng),
		Currency: "USD",
	}
	fp.quotes[ticker] = c.quote
	return c
}

// hasLaterPrice reports whether a price is on file after the quote's date:
// the case that the old check (the newest price on file) got wrong.
func (c *refreshCase) hasLaterPrice() bool {
	for d := range c.stored {
		if d.After(c.quote.Date) {
			return true
		}
	}
	return false
}

// history reads every price of the case's security, keyed by date.
func (c *refreshCase) history(t *testing.T, svc *Service) map[types.Date]*Price {
	t.Helper()
	rows, err := svc.GetPriceHistory(t.Context(), c.sec.ID, nil, nil)
	if err != nil {
		t.Fatalf("GetPriceHistory(%s): %v", c.sec.Ticker, err)
	}
	out := make(map[types.Date]*Price, len(rows))
	for _, p := range rows {
		out[p.Date] = p
	}
	return out
}

// samePrice reports whether two rows are the same row with the same values.
func samePrice(a, b *Price) bool {
	return a.ID == b.ID && a.Date.Equal(b.Date) && a.Price.Equal(b.Price) && a.Source == b.Source
}

// TestRefreshPrices_KeepsStoredPrices_Property is the property behind
// HIGH-21. Each seed gives several securities a random set of stored prices
// (random dates and sources) and a quote on a random date, and runs one
// refresh. For each security:
//
//   - every price that was on file is still there, with its value and source;
//   - with a price on the quote's date, the outcome is up to date, it gives
//     that stored price, and nothing is written;
//   - without one, the outcome is updated and exactly one row is added: the
//     quote, on its date, with the source api.
//
// A second refresh with the same quotes is up to date for every security and
// writes nothing. The old check read the newest price on file, so a price
// dated after the quote let the refresh write over the price on the quote's
// date.
func TestRefreshPrices_KeepsStoredPrices_Property(t *testing.T) {
	const seeds, casesPerSeed = 8, 8
	reachedOldDefect := 0
	for seed := range uint64(seeds) {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, 0x48323121)) // "H2!!"
			svc, fp, secRepo := setupRefreshTest(t)

			cases := make([]*refreshCase, casesPerSeed)
			for i := range cases {
				cases[i] = newRefreshCase(t, svc, fp, secRepo, rng, fmt.Sprintf("P%02d", i))
				if _, onDate := cases[i].stored[cases[i].quote.Date]; onDate && cases[i].hasLaterPrice() {
					reachedOldDefect++
				}
			}

			first := refreshEntries(t, svc, len(cases))
			after := make([]map[types.Date]*Price, len(cases))
			for i, c := range cases {
				after[i] = c.history(t, svc)
				assertFirstRefresh(t, c, first[c.sec.Ticker], after[i])
			}

			second := refreshEntries(t, svc, len(cases))
			for i, c := range cases {
				assertRefreshUnchanged(t, c, second[c.sec.Ticker], after[i], c.history(t, svc))
			}
		})
	}
	if reachedOldDefect == 0 {
		t.Fatal("no case had a price on the quote's date and a later price; the generator does not reach HIGH-21")
	}
}

// refreshEntries runs one refresh and gives its entries by ticker.
func refreshEntries(t *testing.T, svc *Service, want int) map[string]RefreshEntry {
	t.Helper()
	result, err := svc.RefreshPrices(t.Context(), "fake", nil)
	if err != nil {
		t.Fatalf("RefreshPrices error = %v", err)
	}
	entries := make(map[string]RefreshEntry, len(result.Entries))
	for _, e := range result.Entries {
		entries[e.Ticker] = e
	}
	if len(entries) != want {
		t.Fatalf("%d entries, want %d", len(entries), want)
	}
	return entries
}

// assertFirstRefresh checks one security after the first refresh against the
// prices stored before it.
func assertFirstRefresh(t *testing.T, c *refreshCase, e RefreshEntry, got map[types.Date]*Price) {
	t.Helper()
	tk := c.sec.Ticker
	for d, want := range c.stored {
		if have, ok := got[d]; !ok || !samePrice(have, want) {
			t.Errorf("%s: stored price on %s = %+v, want %+v unchanged (quote %s on %s)",
				tk, d, have, want, c.quote.Price, c.quote.Date)
		}
	}
	if !e.Date.Equal(c.quote.Date) {
		t.Errorf("%s: entry date = %s, want the quote's date %s", tk, e.Date, c.quote.Date)
	}

	if onDate, ok := c.stored[c.quote.Date]; ok {
		if e.Outcome != OutcomeUpToDate {
			t.Errorf("%s: outcome = %q, want %q (a %s price is on %s)", tk, e.Outcome, OutcomeUpToDate, onDate.Source, c.quote.Date)
		}
		if !e.Price.Equal(onDate.Price) {
			t.Errorf("%s: entry price = %s, want the stored %s", tk, e.Price, onDate.Price)
		}
		if len(got) != len(c.stored) {
			t.Errorf("%s: %d prices on file, want %d (nothing written)", tk, len(got), len(c.stored))
		}
		return
	}

	if e.Outcome != OutcomeUpdated {
		t.Errorf("%s: outcome = %q (error %v), want %q", tk, e.Outcome, e.Error, OutcomeUpdated)
	}
	if !e.Price.Equal(c.quote.Price) {
		t.Errorf("%s: entry price = %s, want the quote %s", tk, e.Price, c.quote.Price)
	}
	if len(got) != len(c.stored)+1 {
		t.Errorf("%s: %d prices on file, want %d (one added)", tk, len(got), len(c.stored)+1)
	}
	added, ok := got[c.quote.Date]
	if !ok {
		t.Fatalf("%s: no price on the quote's date %s", tk, c.quote.Date)
	}
	if added.Source != SourceAPI || !added.Price.Equal(c.quote.Price) {
		t.Errorf("%s: added price = %s (%s), want %s (%s)", tk, added.Price, added.Source, c.quote.Price, SourceAPI)
	}
}

// assertRefreshUnchanged checks one security after a second refresh with the
// same quote: it is up to date and its prices are those of the first run.
func assertRefreshUnchanged(t *testing.T, c *refreshCase, e RefreshEntry, before, got map[types.Date]*Price) {
	t.Helper()
	tk := c.sec.Ticker
	if e.Outcome != OutcomeUpToDate {
		t.Errorf("%s: second run outcome = %q, want %q", tk, e.Outcome, OutcomeUpToDate)
	}
	if len(got) != len(before) {
		t.Errorf("%s: second run left %d prices, want %d", tk, len(got), len(before))
	}
	for d, want := range before {
		if have, ok := got[d]; !ok || !samePrice(have, want) {
			t.Errorf("%s: second run changed the price on %s to %+v, want %+v", tk, d, have, want)
		}
	}
}
