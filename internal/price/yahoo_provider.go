package price

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/haskovec/tmoney/internal/types"
)

const (
	yahooDefaultBaseURL = "https://query1.finance.yahoo.com"
	yahooDefaultTimeout = 10 * time.Second
	yahooUserAgent      = "tmoney/1.0 (https://github.com/haskovec/tmoney)"
)

// YahooProvider fetches end-of-day prices from Yahoo Finance's public
// chart endpoint (query1.finance.yahoo.com). The endpoint is unauthenticated
// and undocumented; the provider parses strictly so a schema drift fails
// loudly rather than silently producing bad prices.
//
// FetchQuote and FetchQuoteOn return only the price of a CLOSED session: if the
// current regular session is still in progress, they fall back to the previous
// bar.
type YahooProvider struct {
	httpClient *http.Client
	baseURL    string
	now        func() time.Time
}

// YahooOption configures a YahooProvider.
type YahooOption func(*YahooProvider)

// WithHTTPClient sets a custom HTTP client (useful for tests).
func WithHTTPClient(c *http.Client) YahooOption {
	return func(p *YahooProvider) { p.httpClient = c }
}

// WithBaseURL overrides the upstream base URL (useful for tests).
func WithBaseURL(u string) YahooOption {
	return func(p *YahooProvider) { p.baseURL = u }
}

// WithClock overrides the clock used to determine if today's session is
// closed (useful for tests).
func WithClock(f func() time.Time) YahooOption {
	return func(p *YahooProvider) { p.now = f }
}

// NewYahooProvider constructs a YahooProvider with sensible defaults.
func NewYahooProvider(opts ...YahooOption) *YahooProvider {
	p := &YahooProvider{
		httpClient: &http.Client{Timeout: yahooDefaultTimeout},
		baseURL:    yahooDefaultBaseURL,
		now:        time.Now,
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// Name returns "yahoo".
func (p *YahooProvider) Name() string {
	return "yahoo"
}

// FetchQuote returns the most recent closed-session quote for ticker.
func (p *YahooProvider) FetchQuote(ctx context.Context, ticker string) (*Quote, error) {
	q := url.Values{}
	q.Set("interval", "1d")
	q.Set("range", "5d")
	result, err := p.fetchChart(ctx, ticker, q)
	if err != nil {
		return nil, err
	}
	loc := exchangeLocation(result)
	now := p.now()
	bar, err := pickClosedBar(*result, dateIn(now, loc), now, loc)
	if err != nil {
		return nil, fmt.Errorf("yahoo: %s: %w", ticker, err)
	}
	return quoteFromBar(ticker, bar, result)
}

// FetchQuoteOn returns the closing quote on or before the given date, resolving
// a weekend/holiday date to the prior trading day. It requests a daily window
// bracketing the date (period1/period2 instead of range) and selects the most
// recent bar of a closed session whose exchange-local date is on or before the
// requested date. For today's date while the session is open, that is the
// previous session.
func (p *YahooProvider) FetchQuoteOn(ctx context.Context, ticker string, date types.Date) (*Quote, error) {
	target := date.Time()
	q := url.Values{}
	q.Set("interval", "1d")
	q.Set("period1", strconv.FormatInt(target.AddDate(0, 0, -10).Unix(), 10))
	q.Set("period2", strconv.FormatInt(target.AddDate(0, 0, 2).Unix(), 10))
	result, err := p.fetchChart(ctx, ticker, q)
	if err != nil {
		return nil, err
	}
	loc := exchangeLocation(result)
	bar, err := pickClosedBar(*result, date, p.now(), loc)
	if err != nil {
		return nil, fmt.Errorf("yahoo: %s on %s: %w", ticker, date.String(), err)
	}
	return quoteFromBar(ticker, bar, result)
}

// fetchChart performs the chart request with the supplied query params and
// returns the first result, mapping Yahoo's 404/error shapes to typed errors.
func (p *YahooProvider) fetchChart(ctx context.Context, ticker string, q url.Values) (*yahooResult, error) {
	endpoint := fmt.Sprintf("%s/v8/finance/chart/%s", p.baseURL, url.PathEscape(ticker))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("yahoo: build request: %w", err)
	}
	req.URL.RawQuery = q.Encode()
	req.Header.Set("User-Agent", yahooUserAgent)
	req.Header.Set("Accept", "application/json")

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("yahoo: request %s: %w", ticker, err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("yahoo: read response: %w", err)
	}

	// 404 usually means unknown ticker; surface a typed error so the
	// orchestrator can label it cleanly. Other 5xx/4xx codes propagate
	// as generic errors so they can be retried in the future.
	if resp.StatusCode == http.StatusNotFound {
		return nil, &UnsupportedTickerError{Ticker: ticker, Detail: parseYahooErrorDetail(body)}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("yahoo: %s: HTTP %d", ticker, resp.StatusCode)
	}

	var parsed yahooResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("yahoo: parse response for %s: %w", ticker, err)
	}
	if parsed.Chart.Error != nil {
		return nil, &UnsupportedTickerError{Ticker: ticker, Detail: parsed.Chart.Error.Description}
	}
	if len(parsed.Chart.Result) == 0 {
		return nil, &UnsupportedTickerError{Ticker: ticker, Detail: "no result"}
	}
	return &parsed.Chart.Result[0], nil
}

// exchangeLocation resolves the result's exchange timezone. When the computer
// has no data for that zone, it falls back to the exchange's UTC offset: in UTC
// the session of an exchange far to the east would get the date before its own.
// The names "" and "Local" are not the zone of an exchange, but Go gives UTC and
// the computer's own zone for them, with no error, so they use the offset too.
func exchangeLocation(r *yahooResult) *time.Location {
	name := r.Meta.ExchangeTimezoneName
	if name != "" && name != "Local" {
		if loc, err := time.LoadLocation(name); err == nil {
			return loc
		}
	}
	return time.FixedZone(name, r.Meta.GMTOffset)
}

// quoteFromBar converts a chosen bar into a Quote.
func quoteFromBar(ticker string, bar closedBar, r *yahooResult) (*Quote, error) {
	priceStr := strconv.FormatFloat(bar.close, 'f', -1, 64)
	priceMoney, err := types.NewMoney(priceStr)
	if err != nil {
		return nil, fmt.Errorf("yahoo: %s: parse price %q: %w", ticker, priceStr, err)
	}
	return &Quote{
		Date:     bar.date,
		Price:    priceMoney,
		Currency: r.Meta.Currency,
	}, nil
}

// closedBar is an internal struct holding the chosen bar's date and close.
type closedBar struct {
	date  types.Date
	close float64
}

// pickClosedBar walks the timestamp/close arrays from the end and returns the
// most recent bar of a closed session whose exchange-local date is on or
// before target, so a weekend or holiday target gives the prior trading day.
// Bars with a null/missing close are skipped.
func pickClosedBar(r yahooResult, target types.Date, now time.Time, loc *time.Location) (closedBar, error) {
	if len(r.Indicators.Quote) == 0 {
		return closedBar{}, fmt.Errorf("no quote indicators")
	}
	closes := r.Indicators.Quote[0].Close
	if len(r.Timestamp) == 0 {
		return closedBar{}, fmt.Errorf("no timestamps")
	}

	for i, unix := range slices.Backward(r.Timestamp) {
		if i >= len(closes) || closes[i] == nil {
			continue
		}
		day := dateIn(time.Unix(unix, 0), loc)
		if day.After(target) || !sessionClosed(day, r.Meta.CurrentTradingPeriod.Regular, now, loc) {
			continue
		}
		return closedBar{date: day, close: *closes[i]}, nil
	}
	return closedBar{}, fmt.Errorf("no closed session on or before %s in response", target.String())
}

// sessionClosed reports whether the session of the exchange-local date day is
// closed at now. A session of an earlier date is. Today's session is closed
// only when regular is a period that ends today and its end has passed: with
// no end (0) or the end of an earlier session, nothing shows that today's
// session is closed, and its bar can hold an intraday price.
func sessionClosed(day types.Date, regular yahooTradingPeriod, now time.Time, loc *time.Location) bool {
	today := dateIn(now, loc)
	if !day.Equal(today) {
		return day.Before(today)
	}
	return regular.End > 0 &&
		dateIn(time.Unix(regular.End, 0), loc).Equal(day) &&
		now.Unix() >= regular.End
}

// dateIn returns the calendar date of t in loc.
func dateIn(t time.Time, loc *time.Location) types.Date {
	return types.NewDate(t.In(loc).Date())
}

// parseYahooErrorDetail extracts the human-readable message from a Yahoo
// 404 body, falling back to the body when it isn't valid JSON.
func parseYahooErrorDetail(body []byte) string {
	var parsed yahooResponse
	if err := json.Unmarshal(body, &parsed); err == nil && parsed.Chart.Error != nil {
		return parsed.Chart.Error.Description
	}
	return ""
}

// =============================================================================
// Yahoo response schema (subset)
// =============================================================================

type yahooResponse struct {
	Chart struct {
		Result []yahooResult `json:"result"`
		Error  *yahooError   `json:"error"`
	} `json:"chart"`
}

type yahooResult struct {
	Meta       yahooMeta       `json:"meta"`
	Timestamp  []int64         `json:"timestamp"`
	Indicators yahooIndicators `json:"indicators"`
}

type yahooMeta struct {
	Currency             string                `json:"currency"`
	Symbol               string                `json:"symbol"`
	ExchangeTimezoneName string                `json:"exchangeTimezoneName"`
	GMTOffset            int                   `json:"gmtoffset"`
	RegularMarketTime    int64                 `json:"regularMarketTime"`
	RegularMarketPrice   float64               `json:"regularMarketPrice"`
	CurrentTradingPeriod yahooTradingPeriodSet `json:"currentTradingPeriod"`
}

type yahooTradingPeriodSet struct {
	Regular yahooTradingPeriod `json:"regular"`
}

type yahooTradingPeriod struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
}

type yahooIndicators struct {
	Quote []yahooQuoteSeries `json:"quote"`
}

type yahooQuoteSeries struct {
	Close []*float64 `json:"close"`
}

type yahooError struct {
	Code        string `json:"code"`
	Description string `json:"description"`
}
