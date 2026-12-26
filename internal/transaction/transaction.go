package transaction

import (
	"database/sql/driver"
	"fmt"
	"strings"

	"github.com/haskovec/tmoney/internal/types"
)

// Status represents the status of a transaction.
type Status string

const (
	StatusUncleared  Status = "uncleared"
	StatusCleared    Status = "cleared"
	StatusReconciled Status = "reconciled"
	StatusVoid       Status = "void"
)

// AllStatuses returns all valid transaction statuses.
func AllStatuses() []Status {
	return []Status{
		StatusUncleared,
		StatusCleared,
		StatusReconciled,
		StatusVoid,
	}
}

// String returns the string representation of the Status.
func (ts Status) String() string {
	return string(ts)
}

// IsValid returns true if the Status is a valid status.
func (ts Status) IsValid() bool {
	switch ts {
	case StatusUncleared, StatusCleared, StatusReconciled, StatusVoid:
		return true
	}
	return false
}

// Code returns the single-letter status code for CLI display.
func (ts Status) Code() string {
	switch ts {
	case StatusUncleared:
		return "U"
	case StatusCleared:
		return "C"
	case StatusReconciled:
		return "R"
	case StatusVoid:
		return "V"
	default:
		return "?"
	}
}

// DisplayName returns a human-readable name for the transaction status.
func (ts Status) DisplayName() string {
	switch ts {
	case StatusUncleared:
		return "Uncleared"
	case StatusCleared:
		return "Cleared"
	case StatusReconciled:
		return "Reconciled"
	case StatusVoid:
		return "Void"
	default:
		return string(ts)
	}
}

// ParseStatus parses a string into a Status.
func ParseStatus(s string) (Status, error) {
	ts := Status(strings.ToLower(s))
	if !ts.IsValid() {
		return "", fmt.Errorf("invalid transaction status: %q", s)
	}
	return ts, nil
}

// Value implements the driver.Valuer interface for database storage.
func (ts Status) Value() (driver.Value, error) {
	return string(ts), nil
}

// Scan implements the sql.Scanner interface for database retrieval.
func (ts *Status) Scan(value any) error {
	if value == nil {
		*ts = ""
		return nil
	}

	switch v := value.(type) {
	case string:
		*ts = Status(v)
	case []byte:
		*ts = Status(string(v))
	default:
		return fmt.Errorf("unsupported type for Status: %T", value)
	}
	return nil
}

// Transaction represents a financial transaction in an account.
type Transaction struct {
	types.BaseModel

	// Core properties (required)
	AccountID types.ID    `json:"account_id"`
	Date      types.Date  `json:"date"`
	Amount    types.Money `json:"amount"`
	Status    Status      `json:"status"`

	// Optional properties
	PayeeID     types.NullableID     `json:"payee_id"`
	CategoryID  types.NullableID     `json:"category_id"`
	Memo        types.NullableString `json:"memo"`
	CheckNumber types.NullableString `json:"check_number"`

	// Transfer properties (for linked transfers between accounts)
	TransferID        types.NullableID `json:"transfer_id"`
	TransferAccountID types.NullableID `json:"transfer_account_id"`

	// Bank reference ID for imported transactions (e.g., OFX FITID)
	BankReferenceID types.NullableString `json:"bank_reference_id"`
}

// NewTransaction creates a new Transaction with generated ID and timestamps.
func NewTransaction(accountID types.ID, date types.Date, amount types.Money) *Transaction {
	return &Transaction{
		BaseModel: types.NewBaseModel(),
		AccountID: accountID,
		Date:      date,
		Amount:    amount,
		Status:    StatusUncleared,
	}
}

// NewTransactionWithPayee creates a new Transaction with a payee.
func NewTransactionWithPayee(accountID types.ID, date types.Date, amount types.Money, payeeID types.ID) *Transaction {
	t := NewTransaction(accountID, date, amount)
	t.PayeeID = types.NullableID{ID: payeeID, Valid: true}
	return t
}

// NewTransactionFull creates a new Transaction with all common properties.
func NewTransactionFull(accountID types.ID, date types.Date, amount types.Money, payeeID, categoryID types.ID, memo string) *Transaction {
	t := NewTransaction(accountID, date, amount)
	if !payeeID.IsNil() {
		t.PayeeID = types.NullableID{ID: payeeID, Valid: true}
	}
	if !categoryID.IsNil() {
		t.CategoryID = types.NullableID{ID: categoryID, Valid: true}
	}
	if memo != "" {
		t.Memo = types.NullableString{String: memo, Valid: true}
	}
	return t
}

// SetPayee sets the payee for this transaction.
func (t *Transaction) SetPayee(payeeID types.ID) {
	t.PayeeID = types.NullableID{ID: payeeID, Valid: true}
	t.Touch()
}

// ClearPayee removes the payee from this transaction.
func (t *Transaction) ClearPayee() {
	t.PayeeID = types.NullableID{Valid: false}
	t.Touch()
}

// HasPayee returns true if the transaction has a payee set.
func (t *Transaction) HasPayee() bool {
	return t.PayeeID.Valid
}

// SetCategory sets the category for this transaction.
func (t *Transaction) SetCategory(categoryID types.ID) {
	t.CategoryID = types.NullableID{ID: categoryID, Valid: true}
	t.Touch()
}

// ClearCategory removes the category from this transaction.
func (t *Transaction) ClearCategory() {
	t.CategoryID = types.NullableID{Valid: false}
	t.Touch()
}

// HasCategory returns true if the transaction has a category set.
func (t *Transaction) HasCategory() bool {
	return t.CategoryID.Valid
}

// SetMemo sets the memo for this transaction.
func (t *Transaction) SetMemo(memo string) {
	if memo == "" {
		t.Memo = types.NullableString{Valid: false}
	} else {
		t.Memo = types.NullableString{String: memo, Valid: true}
	}
	t.Touch()
}

// ClearMemo removes the memo from this transaction.
func (t *Transaction) ClearMemo() {
	t.Memo = types.NullableString{Valid: false}
	t.Touch()
}

// SetCheckNumber sets the check number for this transaction.
func (t *Transaction) SetCheckNumber(number string) {
	if number == "" {
		t.CheckNumber = types.NullableString{Valid: false}
	} else {
		t.CheckNumber = types.NullableString{String: number, Valid: true}
	}
	t.Touch()
}

// ClearCheckNumber removes the check number from this transaction.
func (t *Transaction) ClearCheckNumber() {
	t.CheckNumber = types.NullableString{Valid: false}
	t.Touch()
}

// SetStatus sets the transaction status.
func (t *Transaction) SetStatus(status Status) {
	t.Status = status
	t.Touch()
}

// Clear marks the transaction as cleared.
func (t *Transaction) Clear() {
	t.SetStatus(StatusCleared)
}

// Reconcile marks the transaction as reconciled.
func (t *Transaction) Reconcile() {
	t.SetStatus(StatusReconciled)
}

// MarkUncleared marks the transaction as uncleared.
func (t *Transaction) MarkUncleared() {
	t.SetStatus(StatusUncleared)
}

// VoidMemo is the memo of a voided row. A void writes it over the row's own
// memo: VoidTransaction on a plain transaction, and transfer.Service.Void on
// both legs of a transfer.
const VoidMemo = "**VOID**"

// Void marks the transaction as void.
func (t *Transaction) Void() {
	t.SetStatus(StatusVoid)
}

// IsVoid returns true if the transaction is voided.
func (t *Transaction) IsVoid() bool {
	return t.Status == StatusVoid
}

// IsReconciled returns true if the transaction is reconciled.
func (t *Transaction) IsReconciled() bool {
	return t.Status == StatusReconciled
}

// IsTransfer returns true if this transaction is part of a transfer.
func (t *Transaction) IsTransfer() bool {
	return t.TransferID.Valid && t.TransferAccountID.Valid
}

// SetTransfer links this transaction to another as a transfer.
func (t *Transaction) SetTransfer(transferID, transferAccountID types.ID) {
	t.TransferID = types.NullableID{ID: transferID, Valid: true}
	t.TransferAccountID = types.NullableID{ID: transferAccountID, Valid: true}
	t.Touch()
}

// ClearTransfer removes the transfer link from this transaction.
func (t *Transaction) ClearTransfer() {
	t.TransferID = types.NullableID{Valid: false}
	t.TransferAccountID = types.NullableID{Valid: false}
	t.Touch()
}

// SetBankReferenceID sets the bank reference ID (e.g., OFX FITID) for this transaction.
func (t *Transaction) SetBankReferenceID(refID string) {
	if refID == "" {
		t.BankReferenceID = types.NullableString{Valid: false}
	} else {
		t.BankReferenceID = types.NullableString{String: refID, Valid: true}
	}
	t.Touch()
}

// HasBankReferenceID returns true if the transaction has a bank reference ID.
func (t *Transaction) HasBankReferenceID() bool {
	return t.BankReferenceID.Valid && t.BankReferenceID.String != ""
}

// IsIncome returns true if the transaction is an income (positive amount).
func (t *Transaction) IsIncome() bool {
	return t.Amount.IsPositive()
}

// IsExpense returns true if the transaction is an expense (negative amount).
func (t *Transaction) IsExpense() bool {
	return t.Amount.IsNegative()
}

// Validate validates the transaction and returns any validation errors.
func (t *Transaction) Validate() types.ValidationErrors {
	v := types.NewValidator()

	// Required fields
	v.RequiredID("account_id", t.AccountID)
	v.RequiredDate("date", t.Date)

	// Amount cannot be zero (unless void)
	if t.Amount.IsZero() && t.Status != StatusVoid {
		v.AddError("amount", "cannot be zero")
	}

	// Status validation
	if !t.Status.IsValid() {
		v.AddError("status", "must be a valid transaction status (uncleared, cleared, reconciled, or void)")
	}

	// Optional field length limits
	if t.Memo.Valid {
		v.MaxLength("memo", t.Memo.String, 1000)
	}
	if t.CheckNumber.Valid {
		v.MaxLength("check_number", t.CheckNumber.String, 50)
	}

	// Transfer consistency: both transfer fields must be set or neither
	if t.TransferID.Valid != t.TransferAccountID.Valid {
		v.AddError("transfer", "transfer_id and transfer_account_id must both be set or neither")
	}

	return v.Errors()
}

// IsValid returns true if the transaction passes validation.
func (t *Transaction) IsValid() bool {
	return !t.Validate().HasErrors()
}

// Split represents one line of a split transaction.
//
// A line carries a category, a transfer target, or both. A categorized line
// has CategoryID set and the transfer fields zero; a transfer-line moves cash
// to another account (TransferAccountID + TransferID set) and MAY additionally
// carry a category — a "categorized transfer" (e.g. a loan payment's principal
// line labeled Loan:Principal). At least one of the two must be present; the
// DB enforces the at-least-one rule via CHECK constraints (see migrations 014
// and 029). A transfer category is always optional and must be non-system (see
// ValidateTransferCategory).
type Split struct {
	types.BaseModel

	// Core properties
	TransactionID types.ID    `json:"transaction_id"`
	CategoryID    types.ID    `json:"category_id"`
	Amount        types.Money `json:"amount"`

	// Transfer-line properties (set together iff the line is a transfer)
	TransferAccountID types.NullableID `json:"transfer_account_id"`
	TransferID        types.NullableID `json:"transfer_id"`

	// PaycheckSection tags this split's role in the paycheck wizard
	// (earnings | pre_tax | tax | post_tax | net_pay_destination). NULL
	// when the split was not produced by the wizard. The generic split
	// dialog leaves it NULL; the wizard sets it on save.
	PaycheckSection types.NullableString `json:"paycheck_section"`

	// Optional properties
	Memo types.NullableString `json:"memo"`
}

// NewSplit creates a new Split with generated ID and timestamps.
func NewSplit(transactionID, categoryID types.ID, amount types.Money) *Split {
	return &Split{
		BaseModel:     types.NewBaseModel(),
		TransactionID: transactionID,
		CategoryID:    categoryID,
		Amount:        amount,
	}
}

// NewSplitWithMemo creates a new Split with a memo.
func NewSplitWithMemo(transactionID, categoryID types.ID, amount types.Money, memo string) *Split {
	s := NewSplit(transactionID, categoryID, amount)
	if memo != "" {
		s.Memo = types.NullableString{String: memo, Valid: true}
	}
	return s
}

// NullableCategoryID returns the split's category in the nullable form that
// transactions and transfers use. A split keeps "no category" as the nil ID
// (category_id is NULL in the database), so a nil CategoryID gives an unset
// NullableID, not a valid one that names the nil ID.
func (s *Split) NullableCategoryID() types.NullableID {
	if s.CategoryID.IsNil() {
		return types.NullableID{}
	}
	return types.NullableID{ID: s.CategoryID, Valid: true}
}

// SetMemo sets the memo for this split.
func (s *Split) SetMemo(memo string) {
	if memo == "" {
		s.Memo = types.NullableString{Valid: false}
	} else {
		s.Memo = types.NullableString{String: memo, Valid: true}
	}
	s.Touch()
}

// ClearMemo removes the memo from this split.
func (s *Split) ClearMemo() {
	s.Memo = types.NullableString{Valid: false}
	s.Touch()
}

// Validate validates the split and returns any validation errors. A split
// must carry a category, a transfer target, or both: a categorized line
// (CategoryID set), a transfer-line (TransferAccountID set), or a categorized
// transfer (both set). A transfer-line's TransferID may be zero at
// construction time — the service mints it when the parent transaction is
// created.
func (s *Split) Validate() types.ValidationErrors {
	v := types.NewValidator()

	v.RequiredID("transaction_id", s.TransactionID)

	// A split must carry at least one of category_id / transfer_account_id;
	// both may be set (a categorized transfer). Non-system enforcement of an
	// assigned category lives at the service layer (ValidateTransferCategory).
	if s.CategoryID.IsNil() && !s.TransferAccountID.Valid {
		v.AddError("split", "must have either category_id or transfer_account_id")
	}

	// If transfer_id is set, transfer_account_id must also be set.
	if s.TransferID.Valid && !s.TransferAccountID.Valid {
		v.AddError("transfer_id", "set without transfer_account_id")
	}

	if s.Amount.IsZero() {
		v.AddError("amount", "cannot be zero")
	}

	ValidatePaycheckSection(v, s.PaycheckSection)

	if s.Memo.Valid {
		v.MaxLength("memo", s.Memo.String, 500)
	}

	return v.Errors()
}

// IsValid returns true if the split passes validation.
func (s *Split) IsValid() bool {
	return !s.Validate().HasErrors()
}

// SplitCollection represents a collection of splits for a transaction.
type SplitCollection []*Split

// Total returns the sum of all split amounts.
func (sc SplitCollection) Total() types.Money {
	total := types.ZeroMoney
	for _, s := range sc {
		total = total.Add(s.Amount)
	}
	return total
}

// ValidateAgainstTransaction validates that the splits' signed sum equals the
// transaction amount. Line signs are independent of the parent's sign: a
// paycheck transaction with parent +100 and lines +200 (gross) / -100 (tax) is
// valid, as is a legacy same-sign split with parent -100 and lines -70 / -30.
func (sc SplitCollection) ValidateAgainstTransaction(transactionAmount types.Money) types.ValidationErrors {
	var errors types.ValidationErrors

	if len(sc) == 0 {
		return errors
	}

	total := sc.Total()
	if !total.Equal(transactionAmount) {
		errors.Add("splits", fmt.Sprintf("split total (%s) does not equal transaction amount (%s)",
			total.String(), transactionAmount.String()))
	}

	return errors
}

// SearchCriteria defines filters for searching transactions.
type SearchCriteria struct {
	// PayeeName filters by partial payee name match (case-insensitive).
	PayeeName string
	// Memo filters by partial memo match (case-insensitive), on the memo of the
	// transaction or of one of its split lines.
	Memo string
	// CategoryName filters by a part of the category's own name, or by the full
	// "Parent:Subcategory" path (case-insensitive), on the category of the
	// transaction or of one of its split lines.
	CategoryName string
	// StartDate filters transactions on or after this date.
	StartDate *types.Date
	// EndDate filters transactions on or before this date.
	EndDate *types.Date
	// AccountID filters by specific account.
	AccountID *types.ID
	// MinAmount filters transactions with amount >= this value.
	MinAmount *types.Money
	// MaxAmount filters transactions with amount <= this value.
	MaxAmount *types.Money
}

// HasFilters returns true if any search criteria is set.
func (c *SearchCriteria) HasFilters() bool {
	return c.PayeeName != "" ||
		c.Memo != "" ||
		c.CategoryName != "" ||
		c.StartDate != nil ||
		c.EndDate != nil ||
		c.AccountID != nil ||
		c.MinAmount != nil ||
		c.MaxAmount != nil
}
