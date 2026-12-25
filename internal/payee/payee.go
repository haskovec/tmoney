package payee

import (
	"database/sql/driver"
	"fmt"
	"regexp"
	"strings"

	"github.com/haskovec/tmoney/internal/types"
)

// MatchType represents the type of pattern matching for payee aliases.
type MatchType string

const (
	MatchTypeExact      MatchType = "exact"
	MatchTypeContains   MatchType = "contains"
	MatchTypeStartsWith MatchType = "starts_with"
	MatchTypeRegex      MatchType = "regex"
)

// Value implements the driver.Valuer interface for database storage.
func (mt MatchType) Value() (driver.Value, error) {
	return string(mt), nil
}

// Scan implements the sql.Scanner interface for database retrieval.
func (mt *MatchType) Scan(value any) error {
	if value == nil {
		*mt = ""
		return nil
	}

	switch v := value.(type) {
	case string:
		*mt = MatchType(v)
	case []byte:
		*mt = MatchType(string(v))
	default:
		return fmt.Errorf("unsupported type for MatchType: %T", value)
	}
	return nil
}

// MaxNameLength is the most characters that the name of a new payee can have.
const MaxNameLength = 255

// Payee represents an entity you pay money to or receive money from.
type Payee struct {
	types.BaseModel

	// Core properties
	Name              string               `json:"name"`
	DefaultCategoryID types.NullableID     `json:"default_category_id"`
	Notes             types.NullableString `json:"notes"`
}

// NewPayee creates a new Payee with generated ID and timestamps.
func NewPayee(name string) *Payee {
	return &Payee{
		BaseModel:         types.NewBaseModel(),
		Name:              name,
		DefaultCategoryID: types.NullableID{Valid: false},
		Notes:             types.NullableString{Valid: false},
	}
}

// HasDefaultCategory returns true if the payee has a default category set.
func (p *Payee) HasDefaultCategory() bool {
	return p.DefaultCategoryID.Valid
}

// Validate validates the payee and returns any validation errors. The service
// checks each new payee with it (Service.create).
func (p *Payee) Validate() types.ValidationErrors {
	v := types.NewValidator()

	// Required fields
	v.RequiredString("name", p.Name)
	v.MaxLength("name", p.Name, MaxNameLength)

	// Optional field length limits
	if p.Notes.Valid {
		v.MaxLength("notes", p.Notes.String, 2000)
	}

	return v.Errors()
}

// Alias represents a pattern that maps to a payee.
// Aliases enable imported transactions to be automatically matched.
type Alias struct {
	types.BaseModel

	// Core properties
	PayeeID   types.ID  `json:"payee_id"`
	Pattern   string    `json:"pattern"`
	MatchType MatchType `json:"match_type"`
}

// MatchesCaseInsensitive tests whether the given input string matches this alias pattern,
// ignoring case. For regex patterns, this adds the (?i) flag.
func (a *Alias) MatchesCaseInsensitive(input string) bool {
	lowerInput := strings.ToLower(input)
	lowerPattern := strings.ToLower(a.Pattern)

	switch a.MatchType {
	case MatchTypeExact:
		return lowerInput == lowerPattern
	case MatchTypeContains:
		return strings.Contains(lowerInput, lowerPattern)
	case MatchTypeStartsWith:
		return strings.HasPrefix(lowerInput, lowerPattern)
	case MatchTypeRegex:
		re, err := regexp.Compile("(?i)" + a.Pattern)
		if err != nil {
			return false
		}
		return re.MatchString(input)
	default:
		return false
	}
}
