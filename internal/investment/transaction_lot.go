package investment

import "github.com/haskovec/tmoney/internal/types"

// TransactionLot represents a junction between an investment transaction and a lot.
// It records how many shares from a specific lot were used in a transaction (e.g., a sell).
//
// Shares and CostPerShare are in the units of the transaction and never change
// after the junction is written: the junctions of one transaction add up to
// its shares, and its realized gain is (price_per_share − CostPerShare) ×
// Shares, whatever a later split or spin-off does to the lot. LotShares is the
// same shares in the units of the lot: a split that scales the lot scales it
// too, so a lot always holds OriginalShares − Σ LotShares.
type TransactionLot struct {
	ID            types.ID       `json:"id"`
	TransactionID types.ID       `json:"transaction_id"`
	LotID         types.ID       `json:"lot_id"`
	Shares        types.Quantity `json:"shares"`
	LotShares     types.Quantity `json:"lot_shares"`
	// CostPerShare is the lot's cost per share when the transaction took the
	// shares. It is NULL only on a junction that migration 041 found with no
	// lot, or that raw SQL wrote without it.
	CostPerShare types.NullableMoney `json:"cost_per_share"`
	CreatedAt    types.Timestamp     `json:"created_at"`
}

// NewTransactionLot creates a new TransactionLot for shares that a transaction
// takes from a lot whose cost per share is costPerShare now. LotShares starts
// equal to shares.
func NewTransactionLot(transactionID, lotID types.ID, shares types.Quantity, costPerShare types.Money) TransactionLot {
	return TransactionLot{
		ID:            types.NewID(),
		TransactionID: transactionID,
		LotID:         lotID,
		Shares:        shares,
		LotShares:     shares,
		CostPerShare:  types.NullableMoney{Money: costPerShare, Valid: true},
		CreatedAt:     types.Now(),
	}
}

// Validate checks all required fields and constraints on the TransactionLot.
func (tl *TransactionLot) Validate() types.ValidationErrors {
	v := types.NewValidator()
	v.RequiredID("transaction_id", tl.TransactionID)
	v.RequiredID("lot_id", tl.LotID)
	v.PositiveQuantity("shares", tl.Shares)
	v.PositiveQuantity("lot_shares", tl.LotShares)
	return v.Errors()
}

// IsValid returns true if the TransactionLot passes all validation checks.
func (tl *TransactionLot) IsValid() bool {
	return !tl.Validate().HasErrors()
}
