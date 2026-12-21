package investment

import (
	"errors"
	"fmt"
	"strings"

	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/types"
)

// InsufficientCashError lived here. Its last producer was cash_position.go's
// balance precheck, deleted in phase 5 — cash balances are deliberately allowed
// to go negative so historical data entry is not ordering-sensitive, so nothing
// ever raised it again.

// InsufficientSharesError is returned when a sell exceeds the available shares.
type InsufficientSharesError struct {
	SecurityID string
	Available  types.Quantity
	Requested  types.Quantity
}

func (e *InsufficientSharesError) Error() string {
	return fmt.Sprintf("insufficient shares for security %s: available %s, requested %s",
		e.SecurityID, e.Available.String(), e.Requested.String())
}

// LotAllocationMismatchError is returned when lot allocations don't sum to the sell quantity.
type LotAllocationMismatchError struct {
	Expected types.Quantity
	Actual   types.Quantity
}

func (e *LotAllocationMismatchError) Error() string {
	return fmt.Sprintf("lot allocations total %s shares but sell requires %s shares",
		e.Actual.String(), e.Expected.String())
}

// DuplicateLotAllocationError is returned when two lot allocations of one sell,
// fee liquidation or share transfer name the same lot.
type DuplicateLotAllocationError struct {
	LotID string
}

func (e *DuplicateLotAllocationError) Error() string {
	return fmt.Sprintf("lot %s is allocated more than once", e.LotID)
}

// LotNotFoundError is returned when a specified lot does not exist.
type LotNotFoundError struct {
	LotID string
}

func (e *LotNotFoundError) Error() string {
	return fmt.Sprintf("lot %s not found", e.LotID)
}

// lotLookupError is the error for a lot allocation whose lot could not be
// read. Only a lot that does not exist is a LotNotFoundError; any other error
// is a failed read, and calling it a missing lot would hide the cause.
func lotLookupError(lotID types.ID, err error) error {
	if _, notFound := errors.AsType[*dberrors.NotFoundError](err); notFound {
		return &LotNotFoundError{LotID: lotID.String()}
	}
	return fmt.Errorf("failed to read lot %s: %w", lotID, err)
}

// LotWrongAccountError is returned when a lot belongs to a different account.
type LotWrongAccountError struct {
	LotID     string
	AccountID string
}

func (e *LotWrongAccountError) Error() string {
	return fmt.Sprintf("lot %s does not belong to account %s", e.LotID, e.AccountID)
}

// LotInsufficientSharesError is returned when a lot has fewer shares than requested.
type LotInsufficientSharesError struct {
	LotID     string
	Available types.Quantity
	Requested types.Quantity
}

func (e *LotInsufficientSharesError) Error() string {
	return fmt.Sprintf("lot %s has %s shares available but %s requested",
		e.LotID, e.Available.String(), e.Requested.String())
}

// NonPositiveAmountError is returned when a cash operation's amount is not
// strictly positive — Deposit, Withdrawal, Interest, Dividend and Fee all take a
// magnitude and derive their own sign.
//
// It was called InvalidTransferAmountError, which named a rule it no longer
// guards: transfers moved to internal/transfer, which owns
// transfer.InvalidAmountError. The old name additionally collided with an
// identical transaction.InvalidTransferAmountError, so no caller could match the
// transfer case with one errors.As. Both of those are gone; this one is renamed
// to what it actually checks.
type NonPositiveAmountError struct {
	Amount types.Money
}

func (e *NonPositiveAmountError) Error() string {
	return fmt.Sprintf("amount must be positive, got %s", e.Amount.String())
}

// IsCashTransferLegError is returned when a cash-transfer LEG is handed to a
// verb that acts on one investment row.
//
// A transfer_cash row is half of a pair whose counterpart may live in
// `transactions`, so acting on it here would silently orphan the other side.
// transfer.Service owns the pair.
//
// Share transfers are not covered: those are owned by this package.
type IsCashTransferLegError struct {
	ID         string
	TransferID string
}

func (e *IsCashTransferLegError) Error() string {
	return fmt.Sprintf(
		"investment transaction %s is a leg of cash transfer %s; edit or delete the transfer itself",
		e.ID, e.TransferID,
	)
}

// IsShareTransferLegError is returned when a share-transfer LEG is handed to
// a single-row edit. The edit would delete this leg and leave the other one
// without its pair; UpdateTransferShares edits both legs together.
type IsShareTransferLegError struct {
	ID         string
	TransferID string
}

func (e *IsShareTransferLegError) Error() string {
	return fmt.Sprintf(
		"investment transaction %s is a leg of share transfer %s; edit the share transfer itself",
		e.ID, e.TransferID,
	)
}

// IsExchangeRowError is returned when an edit or a delete is given an exchange
// row. A merger or a spin-off wrote it together with the lots and positions it
// changed, so only the reversal of that corporate action can remove it.
type IsExchangeRowError struct {
	ID string
}

func (e *IsExchangeRowError) Error() string {
	return fmt.Sprintf(
		"investment transaction %s is a corporate-action exchange transaction, which cannot be edited or deleted directly; reverse the corporate action from the Corporate Action History view instead",
		e.ID,
	)
}

// ReconciledRowError is returned when an edit, a delete or a status change is
// given a reconciled row.
type ReconciledRowError struct {
	ID string
}

func (e *ReconciledRowError) Error() string {
	return fmt.Sprintf("investment transaction %s is reconciled and cannot be changed or deleted", e.ID)
}

// ShareTransferDestinationLegError is returned when a share-transfer edit is
// started from the receiving leg. The edit rewrites the pair from its source
// side; started from the destination it would move the shares back the other
// way. SourceAccountID names the account the edit must start from.
type ShareTransferDestinationLegError struct {
	ID              string
	TransferID      string
	SourceAccountID types.ID
}

func (e *ShareTransferDestinationLegError) Error() string {
	return fmt.Sprintf(
		"investment transaction %s is the receiving leg of share transfer %s; edit the transfer from its source account %s",
		e.ID, e.TransferID, e.SourceAccountID,
	)
}

// ZeroBasisShareTransferError is returned when a share transfer would carry
// no cost basis at the 4 places the ledger keeps. A share-transfer leg records
// its direction by the sign of its total (IsShareTransferSource), so a $0 pair
// would replay as shares arriving in both accounts.
type ZeroBasisShareTransferError struct {
	SecurityID string
	Shares     types.Quantity
}

func (e *ZeroBasisShareTransferError) Error() string {
	return fmt.Sprintf("cannot transfer %s shares of security %s: their cost basis is $0, and a share transfer records its direction by the sign of its cost basis",
		e.Shares, e.SecurityID)
}

// UnstorableCostBasisError is returned when a buy or reinvest has a price per
// share above $0 that rounds to $0 at the decimal places that tmoney keeps
// for a per-share cost (types.PerSharePlaces). The lot or position would keep a $0 cost basis.
// Nothing is written.
type UnstorableCostBasisError struct {
	Shares        types.Quantity
	PricePerShare types.Money
}

func (e *UnstorableCostBasisError) Error() string {
	return fmt.Sprintf("cannot record %s shares at $%s per share: tmoney keeps a cost per share to %d decimal places, so this cost is $0 and the shares would have no cost basis",
		e.Shares, e.PricePerShare, types.PerSharePlaces)
}

// UnstorableLotSharesError is returned when a split, or an edit or a share
// transfer of a row dated before one, would leave an open lot with no shares:
// they round to 0 at the 8 decimal places that tmoney keeps. Nothing is
// written.
type UnstorableLotSharesError struct {
	Shares types.Quantity
	Date   types.Date
}

func (e *UnstorableLotSharesError) Error() string {
	return fmt.Sprintf("cannot apply the split ratio to the lot of %s shares dated %s: the result is 0 shares at the 8 decimal places that tmoney keeps; the lot was not changed",
		e.Shares, e.Date)
}

// BrokenShareTransferError is returned when a share transfer's rows do not
// form one intact pair that an edit can rewrite. Nothing is written.
type BrokenShareTransferError struct {
	ID         string
	TransferID string
	Reason     string
}

func (e *BrokenShareTransferError) Error() string {
	return fmt.Sprintf("share transfer %s (row %s) cannot be edited: %s; nothing was changed",
		e.TransferID, e.ID, e.Reason)
}

// LedgerShortOfSharesError is returned when a replay of an account's ledger
// for one security reaches a row that removes more shares than the account
// holds at that row. A change that would cause this — for example a deleted
// buy that a later sell used — is refused, and nothing is written.
type LedgerShortOfSharesError struct {
	TxnID   string
	Type    TransactionType
	Date    types.Date
	Held    types.Quantity
	Removed types.Quantity
}

func (e *LedgerShortOfSharesError) Error() string {
	return fmt.Sprintf("the %s on %s (row %s) removes %s shares, but the account holds only %s shares then",
		e.Type, e.Date, e.TxnID, e.Removed, e.Held)
}

// UnreplayableReversalError is returned when a buy, reinvest, sell, fee
// liquidation or share transfer in an account that does not track lots cannot
// be undone exactly. The rows of the account do not agree with a merger or
// spin-off of the security (one recorded before HIGH-17 changed shares not
// held on its date), so tmoney cannot replay the position from the ledger, and
// the stored position does not hold what the reversal needs. Nothing is
// written.
type UnreplayableReversalError struct {
	TxnID  string
	Type   TransactionType
	Reason string
}

func (e *UnreplayableReversalError) Error() string {
	return fmt.Sprintf("cannot undo the %s %s: %s; the rows of this account do not agree with a merger or spin-off of this security, so tmoney cannot rebuild the position from the ledger",
		e.Type, e.TxnID, e.Reason)
}

// RowBlockedByCorporateActionError is returned when a new buy, reinvest,
// sell, fee liquidation or share transfer cannot get a corporate action that
// is already recorded (HIGH-50). A spin-off or a merger applies to the shares
// held on its date, but it has already run, so tmoney cannot give it to a row
// dated on or before it, and a merger leaves no shares of its source after
// its date. In an account that does not track lots, a position whose rows do
// not agree with a merger or spin-off of its security is changed in steps, so
// a row dated on or before a split of it, or before the shares that a merger
// or spin-off gave the account, cannot be placed before them. Nothing is
// written.
type RowBlockedByCorporateActionError struct {
	TxnType    TransactionType
	Date       types.Date
	ActionType ActionType
	ActionDate types.Date
	Reason     string
	Remedy     string
}

func (e *RowBlockedByCorporateActionError) Error() string {
	return fmt.Sprintf("cannot record a %s dated %s: the %s on %s %s; %s",
		strings.ToLower(e.TxnType.DisplayName()), e.Date, strings.ToLower(e.ActionType.DisplayName()), e.ActionDate, e.Reason, e.Remedy)
}

// LotOpenedLaterError is returned when a sell, fee liquidation or share
// transfer would take shares from a lot that a later row opened. The account
// did not hold those shares on the row's date. Nothing is written.
type LotOpenedLaterError struct {
	LotID   string
	TxnType TransactionType
	Date    types.Date
	Opened  types.Date
}

func (e *LotOpenedLaterError) Error() string {
	return fmt.Sprintf("cannot take shares from lot %s for a %s dated %s: the lot was opened on %s; use a later date or another lot",
		e.LotID, e.TxnType, e.Date, e.Opened)
}

// SplitBeforeLaterRowError is returned when a split would be dated before a
// row that took shares of the security, and tmoney cannot give that row the
// split. A row dated after a split is in the units after it. In an account
// that tracks lots, the row took shares from a lot that the split changes:
// the split would scale the shares the row took as if they were in the units
// before it, and the row's cost per share is the lot's cost before it. In an
// account that does not track lots, the rows do not agree with a merger or
// spin-off of the security, which stops tmoney from rebuilding the position
// from the ledger, so it cannot find the cost that the row removed after the
// split. It is the opposite of
// LotSaleBeforeCorporateActionError. Nothing is written.
type SplitBeforeLaterRowError struct {
	SplitDate types.Date
	TxnType   TransactionType
	Date      types.Date
	Reason    string
}

func (e *SplitBeforeLaterRowError) Error() string {
	return fmt.Sprintf("cannot record a split dated %s: the %s on %s %s; delete the %s, record the split, then enter the %s again",
		e.SplitDate, e.TxnType, e.Date, e.Reason, e.TxnType, e.TxnType)
}

// SameSecurityError is returned when a merger or a spin-off names one
// security on both of its sides. A merger of a security into itself set an
// average-cost position to zero shares, and turned each lot into a lot of
// ratio times the shares, before it hid the security. Nothing is written.
type SameSecurityError struct {
	ActionType ActionType
}

func (e *SameSecurityError) Error() string {
	sides := "the source and the target"
	if e.ActionType == ActionTypeSpinOff {
		sides = "the parent and the spin-off security"
	}
	return fmt.Sprintf("cannot record a %s: %s are the same security; choose two different securities",
		strings.ToLower(e.ActionType.DisplayName()), sides)
}

// ActionBeforeLaterEventError is returned when a merger or a spin-off would
// be dated before a row or a corporate action that tmoney cannot give it to.
// A merger and a spin-off apply to the shares held on their date (HIGH-17).
// It is also returned when a split, or the reversal of one (Reverse), would
// change the shares that a later merger or spin-off of the security applied
// to. Event names the row or the action, such as "sell of ABC" or "stock
// split of ABC", and Reason says why the action cannot be given to it.
// Nothing is written.
type ActionBeforeLaterEventError struct {
	ActionType ActionType
	ActionDate types.Date
	Reverse    bool
	Event      string
	EventDate  types.Date
	Reason     string
	Remedy     string
}

func (e *ActionBeforeLaterEventError) Error() string {
	verb := "record"
	if e.Reverse {
		verb = "reverse"
	}
	return fmt.Sprintf("cannot %s a %s dated %s: the %s on %s %s; %s",
		verb, strings.ToLower(e.ActionType.DisplayName()), e.ActionDate, e.Event, e.EventDate, e.Reason, e.Remedy)
}

// LotSaleBeforeCorporateActionError is returned when a sell, fee liquidation
// or share transfer would take shares from lots on or before the date of a
// split or spin-off of the security that has already run. That action changed
// the lots, so they cannot give a row dated before it the right shares or the
// right cost basis. Nothing is written.
type LotSaleBeforeCorporateActionError struct {
	TxnType    TransactionType
	Date       types.Date
	ActionType ActionType
	ActionDate types.Date
}

func (e *LotSaleBeforeCorporateActionError) Error() string {
	return fmt.Sprintf("cannot take shares from lots for a %s dated %s: the %s on %s has already changed the lots of this security; date the row after %s",
		e.TxnType, e.Date, strings.ToLower(e.ActionType.DisplayName()), e.ActionDate, e.ActionDate)
}

// RowBeforeCorporateActionError is returned when a delete or an edit would
// undo a buy, reinvest, sell, fee liquidation or share transfer, and a
// spin-off or a merger of the security applies to the shares of the row: in
// an account that tracks lots, or in an average-cost position that a replay
// rebuilds. A spin-off lowered the cost of the shares and gave the account
// shares of the new security; a merger exchanged the shares for the target.
// Undoing the row alone would keep those results, so the shares would come
// back without them, or the shares of the new security would stay after the
// shares they came from were gone. Nothing is written.
type RowBeforeCorporateActionError struct {
	TxnID      string
	TxnType    TransactionType
	Date       types.Date
	ActionType ActionType
	ActionDate types.Date
}

func (e *RowBeforeCorporateActionError) Error() string {
	action := strings.ToLower(e.ActionType.DisplayName())
	remedy := "reverse the " + action + " first"
	if e.ActionType == ActionTypeMerger {
		remedy = "tmoney cannot reverse a merger"
	}
	return fmt.Sprintf("cannot change or delete the %s dated %s: the %s on %s applies to the shares of this row, and tmoney cannot undo the row without the %s; %s",
		e.TxnType, e.Date, action, e.ActionDate, action, remedy)
}
