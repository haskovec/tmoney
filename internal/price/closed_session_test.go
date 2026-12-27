package price

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// sessionCase is one random Yahoo response of
// TestPickClosedBar_Property: daily bars of one exchange, and a clock.
type sessionCase struct {
	loc    *time.Location
	result yahooResult
	days   []types.Date // the date of each bar
	closes []float64    // 0 for a bar with a null close
	now    time.Time
	target types.Date
}

// newSessionCase builds up to 6 daily bars (09:30 to 16:00 local) with gaps and
// null closes, and a clock near the last bar. The trading period is that of the
// clock's date, of the date before or after it, or missing.
func newSessionCase(rng *rand.Rand, loc *time.Location) sessionCase {
	c := sessionCase{loc: loc}
	first := time.Date(2026, 4, 1+rng.IntN(20), 0, 0, 0, 0, loc)
	at := func(day, hour, minute int) time.Time {
		return time.Date(first.Year(), first.Month(), first.Day()+day, hour, minute, 0, 0, loc)
	}
	var series yahooQuoteSeries
	last := 0
	for day := range 6 {
		if rng.IntN(4) == 0 {
			continue
		}
		last = day
		c.result.Timestamp = append(c.result.Timestamp, at(day, 9, 30).Unix())
		c.days = append(c.days, types.NewDate(at(day, 0, 0).Date()))
		if rng.IntN(6) == 0 {
			c.closes = append(c.closes, 0)
			series.Close = append(series.Close, nil)
			continue
		}
		v := float64(100 + day)
		c.closes = append(c.closes, v)
		series.Close = append(series.Close, &v)
	}
	c.result.Indicators.Quote = []yahooQuoteSeries{series}

	nowDay := last + rng.IntN(2)
	c.now = at(nowDay, rng.IntN(24), rng.IntN(60))
	if rng.IntN(4) > 0 {
		periodDay := nowDay + rng.IntN(3) - 1
		c.result.Meta.CurrentTradingPeriod.Regular = yahooTradingPeriod{
			Start: at(periodDay, 9, 30).Unix(),
			End:   at(periodDay, 16, 0).Unix(),
		}
	}
	c.target = types.NewDate(at(rng.IntN(8), 0, 0).Date())
	return c
}

// want is the model: the newest bar with a close, on or before the target,
// that is of an earlier date, or of today with the end of today's session past.
func (c sessionCase) want() (types.Date, float64, bool) {
	today := c.now.In(c.loc).Format(time.DateOnly)
	end := time.Unix(c.result.Meta.CurrentTradingPeriod.Regular.End, 0).In(c.loc)
	todayClosed := end.Format(time.DateOnly) == today && !c.now.Before(end)
	for i, v := range slices.Backward(c.days) {
		day := v.String()
		if c.closes[i] == 0 || day > c.target.String() || day > today {
			continue
		}
		if day < today || todayClosed {
			return v, c.closes[i], true
		}
	}
	return types.Date{}, 0, false
}

// TestPickClosedBar_Property compares the chosen bar with the model for random
// responses of exchanges on both sides of UTC.
func TestPickClosedBar_Property(t *testing.T) {
	t.Parallel()
	zones := []*time.Location{
		time.FixedZone("Los Angeles", -8*60*60), time.UTC,
		time.FixedZone("Tokyo", 9*60*60), time.FixedZone("Auckland", 13*60*60),
	}
	rng := rand.New(rand.NewPCG(11, 0x4d4544)) // "MED"
	found, openSession := 0, 0
	for i := range 20_000 {
		c := newSessionCase(rng, zones[rng.IntN(len(zones))])
		if len(c.days) == 0 {
			continue
		}
		wantDay, wantClose, ok := c.want()
		got, err := pickClosedBar(c.result, c.target, c.now, c.loc)
		if ok != (err == nil) {
			t.Fatalf("case %d (%+v): error = %v, want a bar: %v", i, c, err, ok)
		}
		if ok {
			found++
			if !got.date.Equal(wantDay) || got.close != wantClose {
				t.Fatalf("case %d (%+v): got %s %v, want %s %v", i, c, got.date, got.close, wantDay, wantClose)
			}
		}
		if last := c.days[len(c.days)-1]; last.String() == c.now.In(c.loc).Format(time.DateOnly) && !wantDay.Equal(last) {
			openSession++
		}
	}
	if found == 0 || openSession == 0 {
		t.Fatalf("found = %d, open sessions = %d; the generator must reach both", found, openSession)
	}
}

// yahooBarsBody is a chart response with one daily bar for each start.
func yahooBarsBody(zone string, offset int, end int64, starts []int64, closes string) string {
	stamps := strings.Trim(strings.ReplaceAll(fmt.Sprint(starts), " ", ","), "[]")
	return fmt.Sprintf(`{"chart":{"result":[{"meta":{"currency":"USD","exchangeTimezoneName":%q,"gmtoffset":%d,`+
		`"currentTradingPeriod":{"regular":{"start":0,"end":%d}}},"timestamp":[%s],"indicators":{"quote":[{"close":[%s]}]}}],"error":null}}`,
		zone, offset, end, stamps, closes)
}

// TestYahooProvider_OpenSession: neither fetch gives the intraday price of
// today's bar, also when the response has no end for the session.
func TestYahooProvider_OpenSession(t *testing.T) {
	t.Parallel()
	loc := time.FixedZone("Exchange", -4*60*60)
	today := types.NewDate(2026, time.April, 22)
	starts := []int64{
		time.Date(2026, 4, 21, 9, 30, 0, 0, loc).Unix(),
		time.Date(2026, 4, 22, 9, 30, 0, 0, loc).Unix(),
	}
	end := time.Date(2026, 4, 22, 16, 0, 0, 0, loc)

	for _, tc := range []struct {
		name string
		end  int64
		now  time.Time
		want string
	}{
		{"open", end.Unix(), end.Add(-time.Hour), "2026-04-21"},
		{"no end in the response", 0, end.Add(-time.Hour), "2026-04-21"},
		{"closed", end.Unix(), end, "2026-04-22"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The zone name is unknown, so the offset gives the dates.
			srv := newYahooTestServer(t, http.StatusOK, yahooBarsBody("No/Such_Zone", -4*60*60, tc.end, starts, "273.43,270.00"))
			defer srv.Close()
			p := NewYahooProvider(WithHTTPClient(srv.Client()), WithBaseURL(srv.URL), WithClock(func() time.Time { return tc.now }))

			latest, err := p.FetchQuote(t.Context(), "AAPL")
			if err != nil {
				t.Fatalf("FetchQuote: %v", err)
			}
			on, err := p.FetchQuoteOn(t.Context(), "AAPL", today)
			if err != nil {
				t.Fatalf("FetchQuoteOn: %v", err)
			}
			if latest.Date.String() != tc.want || on.Date.String() != tc.want {
				t.Errorf("FetchQuote gives %s and FetchQuoteOn gives %s, want %s", latest.Date, on.Date, tc.want)
			}
		})
	}
}

// TestYahooProvider_UnknownZoneUsesOffset: a session in Sydney starts on the
// date before in UTC. Without zone data its date must still be the local one.
func TestYahooProvider_UnknownZoneUsesOffset(t *testing.T) {
	t.Parallel()
	loc := time.FixedZone("Sydney", 11*60*60)
	start := time.Date(2026, 1, 15, 10, 0, 0, 0, loc)
	end := time.Date(2026, 1, 15, 16, 0, 0, 0, loc)
	srv := newYahooTestServer(t, http.StatusOK, yahooBarsBody("No/Such_Zone", 11*60*60, end.Unix(), []int64{start.Unix()}, "42.50"))
	defer srv.Close()
	p := NewYahooProvider(WithHTTPClient(srv.Client()), WithBaseURL(srv.URL), WithClock(func() time.Time { return end }))
	q, err := p.FetchQuote(t.Context(), "BHP.AX")
	if err != nil {
		t.Fatalf("FetchQuote: %v", err)
	}
	if q.Date.String() != "2026-01-15" {
		t.Errorf("Date = %s, want 2026-01-15", q.Date)
	}
}

// TestYahooProvider_ZoneNameThatIsNoZone: Go reads the name "" as UTC and the
// name "Local" as the zone of the computer, with no error. Neither is the zone
// of an exchange, so the offset must give the date.
func TestYahooProvider_ZoneNameThatIsNoZone(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"", "Local"} {
		var r yahooResult
		r.Meta.ExchangeTimezoneName = name
		for _, offset := range []int{-11 * 60 * 60, 9 * 60 * 60, 13 * 60 * 60} {
			r.Meta.GMTOffset = offset
			at := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
			if _, got := at.In(exchangeLocation(&r)).Zone(); got != offset {
				t.Errorf("zone %q: offset = %d, want %d", name, got, offset)
			}
		}
	}
}

// TestYahooProvider_EscapesTicker: each character of a ticker stays in the
// last part of the path, so it cannot change the path or the query.
func TestYahooProvider_EscapesTicker(t *testing.T) {
	t.Parallel()
	var path, query string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, query = r.URL.EscapedPath(), r.URL.RawQuery
		_, _ = w.Write([]byte(`{"chart":{"result":[],"error":null}}`))
	}))
	defer srv.Close()
	p := NewYahooProvider(WithHTTPClient(srv.Client()), WithBaseURL(srv.URL))

	for ticker, want := range map[string]string{
		"BRK.B": "BRK.B", "^GSPC": "%5EGSPC", "BRK/B": "BRK%2FB", "A?range=1d": "A%3Frange=1d",
		"A#B": "A%23B", "A%B": "A%25B", "A B": "A%20B", "EURUSD=X": "EURUSD=X",
	} {
		path, query = "", ""
		_, _ = p.FetchQuote(t.Context(), ticker)
		if path != "/v8/finance/chart/"+want {
			t.Errorf("%q: path = %q, want /v8/finance/chart/%s", ticker, path, want)
		}
		if query != "interval=1d&range=5d" {
			t.Errorf("%q: query = %q", ticker, query)
		}
	}
}

// TestPrice_FutureDateBySource: the evening of June 9 in California is June 10
// in Tokyo and Sydney, where the session of June 10 can be closed.
func TestPrice_FutureDateBySource(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 9, 23, 45, 0, 0, time.FixedZone("California", -7*60*60))
	for _, source := range AllSources() {
		for date, wantOK := range map[string]bool{
			"2026-06-09": true,
			"2026-06-10": source == SourceAPI,
			"2026-06-11": false,
		} {
			p := NewPrice(types.NewID(), types.MustParseDate(date), types.MustNewMoney("10"), source)
			errs := p.validateAt(now)
			if errs.HasErrors() == wantOK {
				t.Errorf("%s price on %s: errors = %v, want accepted: %v", source, date, errs, wantOK)
			}
		}
	}
}

// TestSessionsOver: June 9 ends last in UTC-12, at noon UTC on June 10.
func TestSessionsOver(t *testing.T) {
	t.Parallel()
	date := types.MustParseDate("2026-06-09")
	end := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	for _, zone := range []*time.Location{time.UTC, time.FixedZone("Tokyo", 9*60*60), time.FixedZone("California", -7*60*60)} {
		if SessionsOver(date, end.Add(-time.Second).In(zone)) {
			t.Errorf("%s: %s is over one second before its end", zone, date)
		}
		if !SessionsOver(date, end.In(zone)) {
			t.Errorf("%s: %s is not over at its end", zone, date)
		}
	}
}

// TestRefreshPrices_ExchangeAheadOfUser stores a quote of the latest date that
// an exchange can have now.
func TestRefreshPrices_ExchangeAheadOfUser(t *testing.T) {
	t.Parallel()
	svc, fp, secRepo := setupRefreshTest(t)
	sec := mustCreateSecurity(t, secRepo, "BHP.AX", "USD")
	date := SourceAPI.latestDate(time.Now())
	fp.quotes["BHP.AX"] = &Quote{Date: date, Price: types.MustNewMoney("42.50"), Currency: "USD"}

	e := refreshEntries(t, svc, 1)["BHP.AX"]
	if e.Outcome != OutcomeUpdated {
		t.Fatalf("outcome = %s (%v), want updated", e.Outcome, e.Error)
	}
	if _, err := svc.GetBySecurityAndDate(t.Context(), sec.ID, date); err != nil {
		t.Errorf("stored price: %v", err)
	}
}

// TestBulkImport_AllOrNothing_Property imports random batches over random
// stored prices, with dates that repeat in the batch. A batch with a price that
// the column cannot hold must change nothing; any other batch must give the
// rows and the counts of the model.
func TestBulkImport_AllOrNothing_Property(t *testing.T) {
	t.Parallel()
	database := createTestDB(t)
	secRepo := security.NewRepository(database)
	svc := NewService(NewRepository(database), secRepo, database)
	rng := rand.New(rand.NewPCG(11, 0x42554c4b)) // "BULK"
	tooLarge := types.MustNewMoney("99999999999999999999")
	base := types.MustParseDate("2026-04-01")

	type row struct {
		price  string
		source Source
	}
	refused, stored := 0, 0
	for i := range 60 {
		sec := mustCreateSecurity(t, secRepo, fmt.Sprintf("B%02d", i), "USD")
		model := map[string]row{}
		for day := range 5 {
			if rng.IntN(2) == 0 {
				continue
			}
			p := NewPrice(sec.ID, base.AddDays(day), randomCents(rng), SourceManual)
			if err := svc.AddPrice(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			model[p.Date.String()] = row{p.Price.String(), p.Source}
		}

		overwrite, fail := rng.IntN(2) == 0, rng.IntN(2) == 0
		next := map[string]row{}
		maps.Copy(next, model)
		var batch []*Price
		imported := 0
		for range 1 + rng.IntN(6) {
			p := NewPrice(sec.ID, base.AddDays(rng.IntN(5)), randomCents(rng), SourceImport)
			batch = append(batch, p)
			if _, ok := next[p.Date.String()]; !ok || overwrite {
				next[p.Date.String()] = row{p.Price.String(), p.Source}
				imported++
			}
		}
		if fail {
			// On a date with no price, so that it is written and not skipped.
			batch = append(batch, NewPrice(sec.ID, base.AddDays(9), tooLarge, SourceImport))
		}

		result, err := svc.BulkImport(t.Context(), batch, overwrite)
		if fail {
			refused++
			if err == nil {
				t.Fatalf("case %d: BulkImport stored a price that is too large", i)
			}
		} else {
			stored++
			if err != nil {
				t.Fatalf("case %d: BulkImport: %v", i, err)
			}
			if want := (BulkImportResult{Total: len(batch), Imported: imported, Skipped: len(batch) - imported}); *result != want {
				t.Errorf("case %d: result = %+v, want %+v", i, *result, want)
			}
			model = next
		}

		history, err := svc.GetPriceHistory(t.Context(), sec.ID, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(history) != len(model) {
			t.Fatalf("case %d (fail=%v): %d prices, want %d", i, fail, len(history), len(model))
		}
		for _, p := range history {
			if got := (row{p.Price.String(), p.Source}); got != model[p.Date.String()] {
				t.Errorf("case %d (fail=%v): %s = %+v, want %+v", i, fail, p.Date, got, model[p.Date.String()])
			}
		}
	}
	if refused == 0 || stored == 0 {
		t.Fatalf("refused = %d, stored = %d; the generator must reach both", refused, stored)
	}
}
