package price

import (
	"database/sql/driver"
	"fmt"
	"strings"
	"time"

	"github.com/haskovec/tmoney/internal/types"
)

// Source represents how a security price was entered.
type Source string

const (
	SourceManual      Source = "manual"
	SourceTransaction Source = "transaction"
	SourceImport      Source = "import"
	SourceAPI         Source = "api"
)

// AllSources returns all valid price sources.
func AllSources() []Source {
	return []Source{
		SourceManual,
		SourceTransaction,
		SourceImport,
		SourceAPI,
	}
}

// String returns the string representation of the Source.
func (ps Source) String() string {
	return string(ps)
}

// IsValid returns true if the Source is a valid source.
func (ps Source) IsValid() bool {
	switch ps {
	case SourceManual, SourceTransaction, SourceImport, SourceAPI:
		return true
	}
	return false
}

// DisplayName returns a human-readable name for the price source.
func (ps Source) DisplayName() string {
	switch ps {
	case SourceManual:
		return "Manual"
	case SourceTransaction:
		return "Transaction"
	case SourceImport:
		return "Import"
	case SourceAPI:
		return "API"
	default:
		return string(ps)
	}
}

// ParseSource parses a string into a Source.
func ParseSource(s string) (Source, error) {
	ps := Source(strings.ToLower(s))
	if !ps.IsValid() {
		return "", fmt.Errorf("invalid price source: %q", s)
	}
	return ps, nil
}

// Value implements the driver.Valuer interface for database storage.
func (ps Source) Value() (driver.Value, error) {
	return string(ps), nil
}

// Scan implements the sql.Scanner interface for database retrieval.
func (ps *Source) Scan(value any) error {
	if value == nil {
		*ps = ""
		return nil
	}

	switch v := value.(type) {
	case string:
		*ps = Source(v)
	case []byte:
		*ps = Source(string(v))
	default:
		return fmt.Errorf("unsupported type for Source: %T", value)
	}
	return nil
}

// Price represents a price entry for a security on a given date.
type Price struct {
	types.BaseModel

	SecurityID types.ID    `json:"security_id"`
	Date       types.Date  `json:"date"`
	Price      types.Money `json:"price"`
	Source     Source      `json:"source"`
}

// NewPrice creates a new Price with required fields.
func NewPrice(securityID types.ID, date types.Date, price types.Money, source Source) *Price {
	return &Price{
		BaseModel:  types.NewBaseModel(),
		SecurityID: securityID,
		Date:       date,
		Price:      price,
		Source:     source,
	}
}

// firstTimeZone is UTC+14, the zone where each calendar date starts first, and
// lastTimeZone is UTC-12, the zone where each one ends last.
var (
	firstTimeZone = time.FixedZone("UTC+14", 14*60*60)
	lastTimeZone  = time.FixedZone("UTC-12", -12*60*60)
)

// SessionsOver reports whether the calendar date has ended everywhere at now,
// so that no exchange can still close a session of that date. The user's own
// date does not show this: when it is morning in Tokyo, the session of the date
// before is still open in New York.
func SessionsOver(date types.Date, now time.Time) bool {
	return date.Before(types.NewDate(now.In(lastTimeZone).Date()))
}

// latestDate returns the latest date that a price of this source can have at
// now. A price that the user enters is limited to the user's own date. A
// provider's price has the date of the exchange, which can be the user's
// tomorrow: a session in Tokyo or Sydney can close when it is still the evening
// before in California. So an API price is limited to the latest date anywhere.
func (ps Source) latestDate(now time.Time) types.Date {
	if ps == SourceAPI {
		now = now.In(firstTimeZone)
	}
	return types.NewDate(now.Date())
}

// Validate validates the Price and returns any validation errors.
func (sp *Price) Validate() types.ValidationErrors {
	return sp.validateAt(time.Now())
}

// validateAt is Validate with the clock at now.
func (sp *Price) validateAt(now time.Time) types.ValidationErrors {
	v := types.NewValidator()

	v.RequiredID("security_id", sp.SecurityID)
	v.RequiredDate("date", sp.Date)
	if sp.Date.After(sp.Source.latestDate(now)) {
		v.AddError("date", "cannot be in the future")
	}

	switch {
	case !sp.Price.IsPositive():
		v.AddError("price", "must be positive")
	case !sp.Price.IsPositivePerShare():
		// The column would keep the price as 0, and its CHECK (price > 0)
		// gave a raw database error.
		v.AddError("price", types.PerShareRoundsToZeroMessage())
	}

	if !sp.Source.IsValid() {
		v.AddError("source", "must be a valid price source")
	}

	return v.Errors()
}

// IsValid returns true if the Price passes all validation rules.
func (sp *Price) IsValid() bool {
	return !sp.Validate().HasErrors()
}

// LatestPrice is a row in the "latest price per security" summary used by
// the prices view's top-level list. It pairs the security identity needed
// to drill in (ID, ticker, name) with the most recent price on file, and
// the security's currency to show the price in.
type LatestPrice struct {
	SecurityID types.ID
	Ticker     string
	Name       string
	Currency   string
	Date       types.Date
	Price      types.Money
}
