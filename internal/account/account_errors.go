package account

import (
	"errors"
	"fmt"

	"github.com/haskovec/tmoney/internal/types"
)

// AlreadyClosedError is returned when trying to close an already closed account.
type AlreadyClosedError struct {
	ID string
}

func (e *AlreadyClosedError) Error() string {
	return fmt.Sprintf("account %s is already closed", e.ID)
}

// NotClosedError is returned when trying to reopen an account that isn't closed.
type NotClosedError struct {
	ID string
}

func (e *NotClosedError) Error() string {
	return fmt.Sprintf("account %s is not closed", e.ID)
}

// HasBalanceError is returned when trying to close an account that is not
// empty. Balance is the amount that keeps it open, and the flags say which
// figure that is:
//
//   - neither flag: a register account's balance;
//   - InvestmentCash: an investment account's cash on the investment ledger;
//   - RegisterRows: the total of register rows on an investment account, which
//     keeps its history on the investment ledger.
//
// HoldsShares is set when an investment account still holds shares; it can be
// set with a zero Balance.
type HasBalanceError struct {
	ID             string
	Balance        types.Money
	HoldsShares    bool
	InvestmentCash bool
	RegisterRows   bool
}

func (e *HasBalanceError) Error() string {
	switch {
	case e.RegisterRows:
		return fmt.Sprintf("cannot close account %s: it has register transactions that total %s", e.ID, e.Balance.String())
	case e.HoldsShares && !e.Balance.IsZero():
		return fmt.Sprintf("cannot close account %s: it holds shares and has cash of %s", e.ID, e.Balance.String())
	case e.HoldsShares:
		return fmt.Sprintf("cannot close account %s: it holds shares", e.ID)
	case e.InvestmentCash:
		return fmt.Sprintf("cannot close account %s: it has cash of %s", e.ID, e.Balance.String())
	default:
		return fmt.Sprintf("cannot close account %s: has balance of %s", e.ID, e.Balance.String())
	}
}

// ErrNoInvestmentLedger is returned by Close for an investment account when
// the service was built without WithInvestmentLedger. Such an account's cash
// and shares are on the investment ledger, so without that ledger Close cannot
// tell an empty account from a full one, and it refuses rather than guess.
// (Its register balance tells nothing: it holds the opening balance, which
// the investment cash already counts.)
var ErrNoInvestmentLedger = errors.New("no investment ledger is wired to the account service")

// InvalidCloseDateError is returned when a close date falls outside the allowed
// window [max(opening_date, latest transaction date), today].
type InvalidCloseDateError struct {
	ID       string
	Date     types.Date
	Earliest types.Date
	Today    types.Date
}

func (e *InvalidCloseDateError) Error() string {
	return fmt.Sprintf("invalid close date %s: must be between %s and %s",
		e.Date.String(), e.Earliest.String(), e.Today.String())
}

// AccountClosedError is returned when any mutation is attempted on a closed
// account. A closed account is frozen: no new transactions, edits, deletes,
// status toggles or reconciliation, and a transfer is blocked if either leg is
// closed.
//
// This is the ONE closed-account error. account.IsClosedError used to sit beside
// it, differing only in message ("cannot reconcile closed account"), so a caller
// that wanted to know "is this account frozen?" had to match two types and could
// not do it with a single errors.As. Reconciliation now returns this one; the
// scheduled package keeps its own ClosedAccountError, which reports a different
// fact (a SCHEDULE references a closed account — a template problem, not a
// rejected mutation).
type AccountClosedError struct {
	ID string
}

func (e *AccountClosedError) Error() string {
	return fmt.Sprintf("cannot modify transactions on closed account %s", e.ID)
}

// NotInvestmentError is returned when an investment operation is attempted on a non-investment account.
type NotInvestmentError struct {
	AccountID string
	Type      string
}

func (e *NotInvestmentError) Error() string {
	return fmt.Sprintf("account %s is not an investment account (type: %s)", e.AccountID, e.Type)
}

// LedgerChangeError is returned by Service.Update when a type change would
// move an account between the regular ledger (transactions) and the
// investment ledger (investment_transactions) while the ledger it is leaving
// still holds rows for it (Repository.CountLedgerRows says which). The rows
// would become invisible to every read path, so the domain refuses. transfer.Service.ChangeAccountType is the
// door that moves cash-only rows first and then applies the type.
type LedgerChangeError struct {
	AccountID string
	From      Type
	To        Type
	Rows      int
}

func (e *LedgerChangeError) Error() string {
	if e.From.IsInvestmentType() {
		return fmt.Sprintf(
			"cannot change account %s from %s to %s: it has %d row(s) or holding(s) in the investment ledger; move or delete them first",
			e.AccountID, e.From, e.To, e.Rows,
		)
	}
	return fmt.Sprintf(
		"cannot change account %s from %s to %s: it has %d row(s), schedule(s) or reconciliation(s) in progress in the regular ledger; "+
			"move or delete the rows and schedules, and finish or cancel the reconciliation, first",
		e.AccountID, e.From, e.To, e.Rows,
	)
}

// CurrencyMismatchError is returned when a transfer would join two accounts
// that keep different currencies. A transfer writes one amount on both sides,
// negated on one, so it is right only when both accounts keep one currency.
// tmoney has no exchange rates and never adds money in different currencies:
// 100 out of a USD account is not 100 into a JPY account.
//
// From and To are the two sides as the caller named them. Each holds the
// account's name, or its ID when the caller had only that.
type CurrencyMismatchError struct {
	From, FromCurrency string
	To, ToCurrency     string
}

func (e *CurrencyMismatchError) Error() string {
	return fmt.Sprintf(
		"cannot transfer between %s (%s) and %s (%s): a transfer needs both accounts in one currency",
		e.From, e.FromCurrency, e.To, e.ToCurrency,
	)
}

// CurrencyChangeError is returned by a change of an account's currency that
// would leave a transfer, or a schedule of one, between two currencies.
// Partner is an account that the transfer or the schedule joins to the
// changed account, and PartnerCurrency is its currency.
type CurrencyChangeError struct {
	Account         string
	From, To        string
	Partner         string
	PartnerCurrency string
}

func (e *CurrencyChangeError) Error() string {
	return fmt.Sprintf(
		"cannot change the currency of %s from %s to %s: it has transfers with %s (%s), which would then join two currencies",
		e.Account, e.From, e.To, e.Partner, e.PartnerCurrency,
	)
}

// CloseStateEditError is returned when an edit (Service.Update, Service.Revert
// or a type change through transfer.Service.ChangeAccountType) changes whether
// the account is closed (Active) or changes its close date. Close, Reopen and
// RestoreClosed own these two fields. Close refuses an account that is not
// empty and a close date outside its window, and an edit would skip both
// checks.
type CloseStateEditError struct {
	ID string
}

func (e *CloseStateEditError) Error() string {
	return fmt.Sprintf("cannot close or reopen account %s, or change its close date, with an edit; use close or reopen", e.ID)
}

// LockedWhileClosedError is returned when an edit changes the type, the
// opening balance or the opening date of a closed account. A closed account
// is frozen at a zero balance: a change of its opening balance moves that
// balance, a change of its opening date can put the date after the close
// date, and a change of its type can move its rows to the other ledger.
// Reopen the account first. Field is "type", "opening balance" or "opening
// date".
type LockedWhileClosedError struct {
	ID    string
	Field string
}

func (e *LockedWhileClosedError) Error() string {
	return fmt.Sprintf("the %s of account %s is locked while the account is closed; reopen it first", e.Field, e.ID)
}

// TrackLotsEditError is returned when an edit turns lot tracking on or off
// while the account stays on the investment ledger. investment enable-lots
// and disable-lots own the flag: they make or remove the lots and the
// positions with it. A flag changed with no lots made hides every holding of
// the account. A type change that moves the account to the other ledger can
// change the flag, because that ledger holds no rows for the account.
type TrackLotsEditError struct {
	ID string
}

func (e *TrackLotsEditError) Error() string {
	return fmt.Sprintf("cannot turn lot tracking on or off for account %s with an edit; use investment enable-lots or disable-lots", e.ID)
}
