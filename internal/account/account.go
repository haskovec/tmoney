package account

import (
	"database/sql/driver"
	"fmt"
	"strings"

	"github.com/haskovec/tmoney/internal/types"
)

// Type represents the type of financial account.
type Type string

const (
	TypeChecking   Type = "checking"
	TypeSavings    Type = "savings"
	TypeCreditCard Type = "credit_card"
	TypeInvestment Type = "investment"
	TypeCash       Type = "cash"
	TypeLoan       Type = "loan"
	TypeAsset      Type = "asset"
	// TypeHSA is the cash side of a Health Savings Account: payroll
	// contributions in, medical expenses out, a debit card. It lives in the
	// regular ledger and behaves like checking. Excess cash above the
	// custodian's threshold is transferred to a TypeHSAInvestment account.
	TypeHSA Type = "hsa"
	// TypeHSAInvestment is the invested side of a Health Savings Account.
	// It shares the investment account's lot-tracking and
	// buy/sell/dividend semantics and lives in investment_transactions.
	// Use IsInvestmentType() to gate behavior that applies to both
	// investment and HSA-investment accounts.
	TypeHSAInvestment Type = "hsa_investment"
)

// AllTypes returns all valid account types.
func AllTypes() []Type {
	return []Type{
		TypeChecking,
		TypeSavings,
		TypeCreditCard,
		TypeInvestment,
		TypeHSA,
		TypeHSAInvestment,
		TypeCash,
		TypeLoan,
		TypeAsset,
	}
}

// String returns the string representation of the Type.
func (at Type) String() string {
	return string(at)
}

// IsValid returns true if the Type is a valid type.
func (at Type) IsValid() bool {
	switch at {
	case TypeChecking, TypeSavings, TypeCreditCard,
		TypeInvestment, TypeHSA, TypeHSAInvestment, TypeCash, TypeLoan, TypeAsset:
		return true
	}
	return false
}

// DisplayName returns a human-readable name for the account type.
func (at Type) DisplayName() string {
	switch at {
	case TypeChecking:
		return "Checking"
	case TypeSavings:
		return "Savings"
	case TypeCreditCard:
		return "Credit Card"
	case TypeInvestment:
		return "Investment"
	case TypeHSA:
		return "HSA"
	case TypeHSAInvestment:
		return "HSA Investment"
	case TypeCash:
		return "Cash"
	case TypeLoan:
		return "Loan"
	case TypeAsset:
		return "Asset"
	default:
		return string(at)
	}
}

// IsAssetType returns true if the account type represents an asset (positive balance = money you have).
func (at Type) IsAssetType() bool {
	switch at {
	case TypeChecking, TypeSavings, TypeInvestment, TypeHSA,
		TypeHSAInvestment, TypeCash, TypeAsset:
		return true
	}
	return false
}

// IsInvestmentType returns true if the account type supports investment
// operations (buy/sell/dividend/lot tracking) and therefore keeps its rows
// in investment_transactions. Pure investment accounts and the invested side
// of an HSA qualify. The cash side of an HSA (TypeHSA) does not: it is a
// register account like checking. All other account types return false.
func (at Type) IsInvestmentType() bool {
	switch at {
	case TypeInvestment, TypeHSAInvestment:
		return true
	}
	return false
}

// IsLiabilityType returns true if the account type represents a liability
// (negative balance = money you owe; positive = overpayment/credit).
func (at Type) IsLiabilityType() bool {
	switch at {
	case TypeCreditCard, TypeLoan:
		return true
	}
	return false
}

// ParseType parses a string into a Type.
func ParseType(s string) (Type, error) {
	at := Type(strings.ToLower(s))
	if !at.IsValid() {
		return "", fmt.Errorf("invalid account type: %q", s)
	}
	return at, nil
}

// Value implements the driver.Valuer interface for database storage.
func (at Type) Value() (driver.Value, error) {
	return string(at), nil
}

// Scan implements the sql.Scanner interface for database retrieval.
func (at *Type) Scan(value any) error {
	if value == nil {
		*at = ""
		return nil
	}

	switch v := value.(type) {
	case string:
		*at = Type(v)
	case []byte:
		*at = Type(string(v))
	default:
		return fmt.Errorf("unsupported type for Type: %T", value)
	}
	return nil
}

// Account represents a financial account.
type Account struct {
	types.BaseModel

	// Core properties
	Name           string      `json:"name"`
	Type           Type        `json:"type"`
	Currency       string      `json:"currency"`
	OpeningBalance types.Money `json:"opening_balance"`
	OpeningDate    types.Date  `json:"opening_date"`
	Active         bool        `json:"active"`
	// ClosedDate is the date the account was closed. It is a companion to
	// Active set in lockstep — populated when the account is closed and
	// cleared when reopened. Active remains the source of truth for whether
	// an account is closed; a NULL ClosedDate on a closed account means the
	// close date is unknown (e.g. an account closed before this column
	// existed).
	ClosedDate types.NullableDate `json:"closed_date"`

	// Optional properties
	Institution   types.NullableString `json:"institution"`
	AccountNumber types.NullableString `json:"account_number"`
	Notes         types.NullableString `json:"notes"`

	// Type-specific optional properties
	CreditLimit  types.NullableMoney `json:"credit_limit"`  // For credit_card accounts
	InterestRate types.NullableMoney `json:"interest_rate"` // For loan accounts (percentage)
	TrackLots    bool                `json:"track_lots"`    // For investment accounts (lot-based cost tracking)
}

// NewAccount creates a new Account with generated ID and timestamps.
func NewAccount(name string, accountType Type, currency string, openingBalance types.Money, openingDate types.Date) *Account {
	return &Account{
		BaseModel:      types.NewBaseModel(),
		Name:           name,
		Type:           accountType,
		Currency:       currency,
		OpeningBalance: openingBalance,
		OpeningDate:    openingDate,
		Active:         true,
	}
}

// DateBeforeOpeningError is returned when a transaction's date precedes the
// account's opening date. An account cannot have activity before it existed,
// so this catches data-entry slips like a mistyped year (e.g. "0018" for
// "2018") at the point of entry.
type DateBeforeOpeningError struct {
	AccountName string
	OpeningDate types.Date
	Date        types.Date
}

func (e *DateBeforeOpeningError) Error() string {
	return fmt.Sprintf("date %s is before the %q account's opening date (%s)",
		e.Date.Time().Format("01/02/2006"), e.AccountName, e.OpeningDate.Time().Format("01/02/2006"))
}

// ValidateTransactionDate returns a DateBeforeOpeningError when d falls before
// the account's opening date. The opening date itself is allowed (the opening
// balance is dated on it), so the comparison is strictly-before.
func (a *Account) ValidateTransactionDate(d types.Date) error {
	if d.Time().Before(a.OpeningDate.Time()) {
		return &DateBeforeOpeningError{AccountName: a.Name, OpeningDate: a.OpeningDate, Date: d}
	}
	return nil
}

// SameCurrency reports whether a and b keep the same currency. The codes are
// compared without regard to case: validation accepts "usd", and the front
// ends store "USD".
func SameCurrency(a, b *Account) bool {
	return strings.EqualFold(a.Currency, b.Currency)
}

// CheckTransferCurrency refuses a transfer between from and to when they keep
// different currencies, with a *CurrencyMismatchError. It is the one currency
// rule for every kind of transfer: a whole transfer, a split's transfer line,
// a link of two rows, a share transfer, and a schedule of any of them.
func CheckTransferCurrency(from, to *Account) error {
	if SameCurrency(from, to) {
		return nil
	}
	return &CurrencyMismatchError{
		From: from.Name, FromCurrency: from.Currency,
		To: to.Name, ToCurrency: to.Currency,
	}
}

// Validate validates the account and returns any validation errors.
func (a *Account) Validate() types.ValidationErrors {
	v := types.NewValidator()

	// Required fields
	v.RequiredString("name", a.Name)
	v.MaxLength("name", a.Name, 255)
	v.RequiredString("currency", a.Currency)
	v.Currency("currency", a.Currency)
	v.RequiredDate("opening_date", a.OpeningDate)
	v.NotFutureDate("opening_date", a.OpeningDate)

	// Account type validation
	if !a.Type.IsValid() {
		v.AddError("type", "must be a valid account type")
	}

	// Type-specific validations
	if a.CreditLimit.Valid && !a.CreditLimit.Money.IsPositive() {
		v.AddError("credit_limit", "must be positive")
	}

	if a.InterestRate.Valid {
		v.Percentage("interest_rate", a.InterestRate.Money)
	}

	if a.TrackLots && !a.Type.IsInvestmentType() {
		v.AddError("track_lots", "can only be enabled for investment or HSA investment accounts")
	}

	// Optional field length limits
	if a.Institution.Valid {
		v.MaxLength("institution", a.Institution.String, 255)
	}
	if a.AccountNumber.Valid {
		v.MaxLength("account_number", a.AccountNumber.String, 50)
	}
	if a.Notes.Valid {
		v.MaxLength("notes", a.Notes.String, 2000)
	}

	return v.Errors()
}

// IsValid returns true if the account passes validation.
func (a *Account) IsValid() bool {
	return !a.Validate().HasErrors()
}

// SetInstitution sets the institution name.
func (a *Account) SetInstitution(institution string) {
	if institution == "" {
		a.Institution = types.NullableString{Valid: false}
	} else {
		a.Institution = types.NullableString{String: institution, Valid: true}
	}
}

// SetAccountNumber sets the account number.
func (a *Account) SetAccountNumber(number string) {
	if number == "" {
		a.AccountNumber = types.NullableString{Valid: false}
	} else {
		a.AccountNumber = types.NullableString{String: number, Valid: true}
	}
}

// SetNotes sets the notes.
func (a *Account) SetNotes(notes string) {
	if notes == "" {
		a.Notes = types.NullableString{Valid: false}
	} else {
		a.Notes = types.NullableString{String: notes, Valid: true}
	}
}

// SetCreditLimit sets the credit limit (for credit card accounts).
func (a *Account) SetCreditLimit(limit types.Money) {
	a.CreditLimit = types.NullableMoney{Money: limit, Valid: true}
}

// ClearCreditLimit clears the credit limit.
func (a *Account) ClearCreditLimit() {
	a.CreditLimit = types.NullableMoney{Valid: false}
}

// SetInterestRate sets the interest rate (for loan accounts).
func (a *Account) SetInterestRate(rate types.Money) {
	a.InterestRate = types.NullableMoney{Money: rate, Valid: true}
}

// ClearInterestRate clears the interest rate.
func (a *Account) ClearInterestRate() {
	a.InterestRate = types.NullableMoney{Valid: false}
}

// Close marks the account as inactive (closed) and records the close date.
// ClosedDate is set in lockstep with Active.
func (a *Account) Close(closedDate types.Date) {
	a.Active = false
	a.ClosedDate = types.NullableDate{Date: closedDate, Valid: true}
	a.Touch()
}

// Reopen marks the account as active again and clears the close date.
func (a *Account) Reopen() {
	a.Active = true
	a.ClosedDate = types.NullableDate{Valid: false}
	a.Touch()
}

// IsClosed reports whether the account is closed (inactive). Active is the
// source of truth; ClosedDate is a companion set/cleared in lockstep.
func (a *Account) IsClosed() bool {
	return !a.Active
}
