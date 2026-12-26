package scheduled

import (
	"fmt"

	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// Split represents one line of a multi-line scheduled transaction template.
//
// A line carries a category, a transfer target, or both. A categorized line
// has CategoryID set and TransferAccountID zero; a transfer-line targets
// another account (TransferAccountID set) and MAY additionally carry a
// category — a "categorized transfer" (e.g. a loan template's principal line
// labeled Loan:Principal). At least one of the two must be present; the DB
// enforces the at-least-one rule via a CHECK constraint (see migrations 015
// and 029). Templates do not carry a transfer_id — the paired transaction
// (and its transfer_id) is minted at post time by the transaction service.
type Split struct {
	types.BaseModel

	// Core properties
	ScheduledTransactionID types.ID    `json:"scheduled_transaction_id"`
	Amount                 types.Money `json:"amount"`

	// At least one of CategoryID / TransferAccountID is set per row; both may
	// be set (a categorized transfer — see the struct doc above).
	CategoryID        types.NullableID `json:"category_id"`
	TransferAccountID types.NullableID `json:"transfer_account_id"`

	// PaycheckSection tags this split's role in the paycheck wizard
	// (earnings | pre_tax | tax | post_tax | net_pay_destination). NULL
	// when the schedule line was not produced by the wizard. The generic
	// multi-line scheduled dialog leaves it NULL; the wizard sets it on
	// save.
	PaycheckSection types.NullableString `json:"paycheck_section"`

	// LoanSection tags this split's role in the loan wizard
	// (interest | principal | escrow). NULL when the schedule line was not
	// produced by the loan wizard. A schedule is loan-shaped — and gets
	// recompute-at-post — only when every line carries a non-NULL
	// LoanSection. A split belongs to at most one wizard family, so
	// PaycheckSection and LoanSection are mutually exclusive (DB CHECK,
	// migration 028).
	LoanSection types.NullableString `json:"loan_section"`

	// Optional properties
	Memo types.NullableString `json:"memo"`
}

// NewCategorizedSplit creates a categorized scheduled-split row.
func NewCategorizedSplit(scheduledTransactionID, categoryID types.ID, amount types.Money) *Split {
	return &Split{
		BaseModel:              types.NewBaseModel(),
		ScheduledTransactionID: scheduledTransactionID,
		Amount:                 amount,
		CategoryID:             types.NullableID{ID: categoryID, Valid: true},
	}
}

// NewTransferSplit creates a transfer-typed scheduled-split row targeting
// another account.
func NewTransferSplit(scheduledTransactionID, transferAccountID types.ID, amount types.Money) *Split {
	return &Split{
		BaseModel:              types.NewBaseModel(),
		ScheduledTransactionID: scheduledTransactionID,
		Amount:                 amount,
		TransferAccountID:      types.NullableID{ID: transferAccountID, Valid: true},
	}
}

// IsTransfer returns true if this split is a transfer-line.
func (s *Split) IsTransfer() bool {
	return s.TransferAccountID.Valid
}

// IsCategorized returns true if this split is a categorized line.
func (s *Split) IsCategorized() bool {
	return s.CategoryID.Valid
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

// Validate validates the scheduled split and returns any validation errors.
func (s *Split) Validate() types.ValidationErrors {
	v := types.NewValidator()

	v.RequiredID("scheduled_transaction_id", s.ScheduledTransactionID)

	// At least one of category_id / transfer_account_id must be set; both may
	// be set (a categorized transfer). Non-system enforcement of an assigned
	// category lives at the service layer.
	if !s.CategoryID.Valid && !s.TransferAccountID.Valid {
		v.AddError("split", "must set category_id, transfer_account_id, or both")
	}

	if s.Amount.IsZero() {
		v.AddError("amount", "cannot be zero")
	}

	transaction.ValidatePaycheckSection(v, s.PaycheckSection)
	if s.LoanSection.Valid {
		v.OneOf("loan_section", s.LoanSection.String, loanSections)
	}
	if s.PaycheckSection.Valid && s.LoanSection.Valid {
		v.AddError("loan_section", "cannot be set together with paycheck_section")
	}

	if s.Memo.Valid {
		v.MaxLength("memo", s.Memo.String, 500)
	}

	return v.Errors()
}

// IsValid returns true if the scheduled split passes validation.
func (s *Split) IsValid() bool {
	return !s.Validate().HasErrors()
}

// SplitCollection represents a collection of scheduled splits for a template.
type SplitCollection []*Split

// Clone returns a deep copy: a new slice whose elements are copies of the
// originals, so a snapshot (e.g. for undo) is not shared with the live schedule.
func (sc SplitCollection) Clone() SplitCollection {
	if sc == nil {
		return nil
	}
	out := make(SplitCollection, len(sc))
	for i, s := range sc {
		if s == nil {
			continue
		}
		c := *s
		out[i] = &c
	}
	return out
}

// Total returns the signed sum of all split amounts.
func (sc SplitCollection) Total() types.Money {
	total := types.ZeroMoney
	for _, s := range sc {
		total = total.Add(s.Amount)
	}
	return total
}

// ValidateAgainstTemplate validates that the signed sum of lines equals the
// template's net amount. Multi-line schedules with mixed signs must net to
// the parent's stored amount (see specs/multiline-splits-and-paycheck.md).
func (sc SplitCollection) ValidateAgainstTemplate(parentAmount types.Money) types.ValidationErrors {
	var errors types.ValidationErrors
	if len(sc) == 0 {
		return errors
	}

	total := sc.Total()
	if !total.Equal(parentAmount) {
		errors.Add("splits", fmt.Sprintf(
			"split total (%s) does not equal scheduled transaction amount (%s)",
			total.String(), parentAmount.String(),
		))
	}
	return errors
}
