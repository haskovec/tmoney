package transfer

import (
	"context"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// Spec is the complete input to Create. Amount is always a POSITIVE magnitude;
// the signs are applied per leg by planLegs.
//
// Note the argument shape: (From, To) in the user's own terms. The path this
// replaces for bank→investment, investment.DepositFromAccount, took
// (investmentAccountID, regularAccountID) — the reverse of the user's --from/--to
// — so both the CLI and the TUI flipped the arguments going in and flipped the
// result fields coming back, with no test asserting the correspondence.
type Spec struct {
	FromAccountID types.ID
	ToAccountID   types.ID
	Date          types.Date
	Amount        types.Money
	Memo          string
	CategoryID    types.NullableID // zero value = no category

	// Status defaults to StatusUncleared when left zero, so callers that do not
	// care about status can leave it out. ReplaceWithTransfer sets it on the
	// new leg only: the leg in the replaced row's account keeps the row's.
	Status transaction.Status
}

// withDefaults fills in the fields a caller may leave zero.
func (s Spec) withDefaults() Spec {
	if s.Status == "" {
		s.Status = transaction.StatusUncleared
	}
	return s
}

// LegRef identifies a written leg. Presentation uses it for post-save cursor
// restoration — it says both which row and which register the row is in.
type LegRef struct {
	Ledger    Ledger
	RowID     types.ID
	AccountID types.ID
}

// Result is the ONE result shape.
//
// It replaces three: transaction.TransferPair, investment.CashTransferResult and
// investment.InvestmentCashTransferResult, each destructured differently by
// every caller.
type Result struct {
	TransferID types.ID
	Kind       Kind
	From       LegRef
	To         LegRef

	// Before is the state before the call, set by every verb that writes an
	// existing transfer (Update, SetLegStatus, Void, Restore, Delete)
	// and nil for the verbs that make one (Create, Recreate,
	// ReplaceWithTransfer). Undo commands snapshot it instead of re-deriving
	// the old values from a dialog.
	Before *Transfer
}

// LegForAccount returns the written leg belonging to acctID, if either does.
func (r *Result) LegForAccount(acctID types.ID) (LegRef, bool) {
	if r.From.AccountID == acctID {
		return r.From, true
	}
	if r.To.AccountID == acctID {
		return r.To, true
	}
	return LegRef{}, false
}

// Create writes both legs — each to the ledger its own account belongs to —
// inside one transaction.
//
// This ONE method replaces transaction.Service.CreateTransfer,
// investment.Service.TransferCash, investment.Service.DepositFromAccount and
// investment.Service.TransferCashBetweenInvestments.
func (s *Service) Create(ctx context.Context, spec Spec) (*Result, error) {
	spec = spec.withDefaults()

	// The guards read the accounts in the transaction that writes the legs, so
	// an account that is closed, or that gets another type or currency, just
	// before the write is seen.
	var res *Result
	if err := s.runInTx(ctx, func(b *Service) error {
		from, to, err := b.guardSpec(ctx, spec, guardWrite)
		if err != nil {
			return err
		}
		res, err = b.writePair(ctx, from, to, spec)
		return err
	}); err != nil {
		return nil, err
	}

	return res, nil
}

// writePair inserts both legs of a new transfer on the bound service b. The
// caller owns the transaction and has already run guardSpec.
func (b *Service) writePair(ctx context.Context, from, to *account.Account, spec Spec) (*Result, error) {
	transferID := types.NewID()
	return b.writePlans(ctx, transferID, from, to, planLegs(from, to, spec, transferID))
}

// writePlans inserts the two planned legs of a new transfer, in (From, To)
// order, on the bound service b. writePair plans both legs from one Spec;
// ReplaceWithTransfer changes the status of one leg first.
func (b *Service) writePlans(ctx context.Context, transferID types.ID, from, to *account.Account, plans [2]legPlan) (*Result, error) {
	fromRef, err := b.insertLeg(ctx, transferID, plans[0])
	if err != nil {
		return nil, err
	}
	toRef, err := b.insertLeg(ctx, transferID, plans[1])
	if err != nil {
		return nil, err
	}
	if err := validatePair(transferID, fromRef, toRef, plans); err != nil {
		return nil, err
	}
	return &Result{
		TransferID: transferID,
		Kind:       ClassifyKind(from.Type, to.Type),
		From:       fromRef,
		To:         toRef,
	}, nil
}

// ReplaceWithTransfer turns a plain investment cash row (a Deposit or a
// Withdrawal) into a transfer. The row is deleted and both legs are written in
// one transaction, so the row is either replaced or left as it was. The row's
// account must be one side of the transfer.
//
// Only Deposit and Withdrawal qualify: they are the rows that move cash in or
// out of the account with no other effect. A row that is already a leg is
// edited through Update instead. A reconciled row is refused: a reconciliation
// agreed it with a statement, and the delete would take it out of that
// statement. Update and Delete refuse a reconciled leg for the same reason.
//
// The leg in the row's account keeps the row's status, because that leg is the
// row, edited: a cleared deposit stays cleared, as each leg of a transfer keeps
// its own status through Update. spec.Status sets only the other leg, which is
// new. Both legs used to get spec.Status, so a cleared row came back uncleared.
//
// The row is read and checked inside the transaction that deletes it, as Update
// reads the transfer it edits, so the row that is deleted is the row that was
// checked.
func (s *Service) ReplaceWithTransfer(ctx context.Context, rowID types.ID, spec Spec) (*Result, error) {
	spec = spec.withDefaults()

	var res *Result
	if err := s.runInTx(ctx, func(b *Service) error {
		row, err := b.invRepo.GetByID(ctx, rowID)
		if err != nil {
			return err
		}
		if err := checkReplaceable(row, spec); err != nil {
			return err
		}
		from, to, err := b.guardSpec(ctx, spec, guardWrite)
		if err != nil {
			return err
		}

		transferID := types.NewID()
		plans := planLegs(from, to, spec, transferID)
		rowLeg := 0
		if row.AccountID == to.ID {
			rowLeg = 1
		}
		plans[rowLeg].status = StatusToRegular(row.Status)

		if err := b.invRepo.Delete(ctx, rowID); err != nil {
			return err
		}
		res, err = b.writePlans(ctx, transferID, from, to, plans)
		return err
	}); err != nil {
		return nil, err
	}

	return res, nil
}

// checkReplaceable refuses a row that ReplaceWithTransfer cannot turn into a
// transfer. The checks run in a fixed order: a transfer leg, a type other than
// Deposit or Withdrawal, a reconciled row, then a transfer that leaves out the
// row's account. A row that passes is pending or cleared, so its status is one
// that a leg may be written with.
//
// A row with a transfer_id or a transfer_account_id is linked to another
// account, as checkLinkableRow reads it: the delete would leave its partner
// without its other half.
func checkReplaceable(row *investment.Transaction, spec Spec) error {
	var reason string
	switch {
	case row.TransferID.Valid || row.TransferAccountID.Valid:
		reason = reasonReplaceLeg
	case row.Type != investment.TransactionTypeDeposit && row.Type != investment.TransactionTypeWithdrawal:
		reason = reasonReplaceType
	case row.IsReconciled():
		reason = reasonReplaceReconciled
	case row.AccountID != spec.FromAccountID && row.AccountID != spec.ToAccountID:
		reason = reasonReplaceAccount
	default:
		return nil
	}
	return &NotReplaceableError{RowID: row.ID, Reason: reason}
}
