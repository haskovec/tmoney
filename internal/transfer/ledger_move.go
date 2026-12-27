package transfer

import (
	"context"
	"fmt"
	"slices"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// This file owns the one operation that moves an account between the two
// ledgers: a type change from an investment type to a regular one, or back.
// See specs/design-hsa-split.md §5.
//
// It lives here and not in internal/account because it must read
// investment_transactions and write transactions, and both ledger packages
// import internal/account. This package already sits above both ledgers and
// owns the "which table does a leg live in" rule (LedgerFor).
//
// account.Service.Update is the guard: it refuses a cross-ledger type change
// while the departing ledger holds rows (account.LedgerChangeError). This is
// the door that empties the ledger first.

// cashKinds are the investment row types that carry no security and can be
// expressed as a plain register row. Every other type refuses the move.
var cashKinds = map[investment.TransactionType]bool{
	investment.TransactionTypeDeposit:      true,
	investment.TransactionTypeWithdrawal:   true,
	investment.TransactionTypeInterest:     true,
	investment.TransactionTypeFee:          true,
	investment.TransactionTypeTransferCash: true,
}

// LedgerMovePlan describes what ChangeAccountType will do. Callers show it to
// the user before anything is written.
type LedgerMovePlan struct {
	AccountID   types.ID
	AccountName string
	From        account.Type
	To          account.Type
	FromLedger  Ledger
	ToLedger    Ledger

	// RowsByType counts the investment rows that will become register rows.
	// It is empty when no rows move.
	RowsByType map[investment.TransactionType]int
	// Total is the sum of RowsByType.
	Total int

	// NetWorthBefore and NetWorthAfter are the account's contribution to
	// today's net worth under the old and the new type. Both include the
	// opening balance. They differ only when FutureRows > 0: the investment
	// ledger counts every cash row in today's cash, while a register account
	// counts a row on and after its date. Set only when the change crosses
	// ledgers.
	NetWorthBefore types.Money
	NetWorthAfter  types.Money
	// FutureRows counts moved rows dated after today.
	FutureRows int
}

// CrossesLedger reports whether the change moves the account to the other
// table. A same-ledger change (checking → savings, investment →
// hsa_investment) does not.
func (p *LedgerMovePlan) CrossesLedger() bool { return p.FromLedger != p.ToLedger }

// MovesRows reports whether any rows will be rewritten.
func (p *LedgerMovePlan) MovesRows() bool { return p.Total > 0 }

// SortedTypes returns the moved row types in a stable order for display.
func (p *LedgerMovePlan) SortedTypes() []investment.TransactionType {
	out := make([]investment.TransactionType, 0, len(p.RowsByType))
	for t := range p.RowsByType {
		out = append(out, t)
	}
	slices.Sort(out)
	return out
}

// LedgerMoveRefusedError is returned when a cross-ledger type change cannot
// be performed. Reason is a short phrase suitable for a user-facing message.
type LedgerMoveRefusedError struct {
	AccountID   types.ID
	AccountName string
	From        account.Type
	To          account.Type
	Reason      string
	Rows        int
}

func (e *LedgerMoveRefusedError) Error() string {
	return fmt.Sprintf("cannot change %q from %s to %s: %s (%d row(s))",
		e.AccountName, e.From, e.To, e.Reason, e.Rows)
}

// StalePlanError is returned when the account changed between
// PlanAccountTypeChange and ChangeAccountType.
type StalePlanError struct {
	AccountID types.ID
}

func (e *StalePlanError) Error() string {
	return fmt.Sprintf("the account %s changed since the plan was made; plan again", e.AccountID.String())
}

// PlanAccountTypeChange validates a type change and returns what it would do.
//
// Investment → regular is allowed when every row is a cash kind and the
// account has no positions or lots; any security row refuses the whole
// change. Regular → investment is allowed only when the account has no
// transactions and no scheduled transactions, because register rows carry
// payees, categories and splits that the investment ledger cannot hold.
//
// The type of a closed account is locked: a change to another type is
// refused with an account.LockedWhileClosedError (Field "type"), on the same
// ledger or across. A move would rewrite the rows of a frozen account.
// Reopen the account first.
func (s *Service) PlanAccountTypeChange(ctx context.Context, acctID types.ID, to account.Type) (*LedgerMovePlan, error) {
	if !to.IsValid() {
		return nil, fmt.Errorf("invalid account type: %q", to)
	}
	acct, err := s.accountRepo.GetByID(ctx, acctID)
	if err != nil {
		return nil, fmt.Errorf("failed to load account: %w", err)
	}
	if acct.IsClosed() && to != acct.Type {
		return nil, &account.LockedWhileClosedError{ID: acct.ID.String(), Field: "type"}
	}
	plan := &LedgerMovePlan{
		AccountID:      acct.ID,
		AccountName:    acct.Name,
		From:           acct.Type,
		To:             to,
		FromLedger:     LedgerFor(acct.Type),
		ToLedger:       LedgerFor(to),
		RowsByType:     map[investment.TransactionType]int{},
		NetWorthBefore: acct.OpeningBalance,
		NetWorthAfter:  acct.OpeningBalance,
	}
	if !plan.CrossesLedger() {
		return plan, nil
	}

	refuse := func(reason string, rows int) error {
		return &LedgerMoveRefusedError{
			AccountID: acct.ID, AccountName: acct.Name,
			From: acct.Type, To: to, Reason: reason, Rows: rows,
		}
	}

	if plan.FromLedger == LedgerRegular {
		rows, err := s.accountRepo.CountLedgerRows(ctx, acct.ID, false)
		if err != nil {
			return nil, err
		}
		if rows > 0 {
			return nil, refuse("register rows, scheduled transactions and a reconciliation in progress cannot be moved into the investment ledger; delete or move the rows and finish or cancel the reconciliation first", rows)
		}
		return plan, nil
	}

	rows, err := s.invRepo.ListByAccount(ctx, acct.ID, investment.TransactionFilter{})
	if err != nil {
		return nil, fmt.Errorf("failed to list investment rows: %w", err)
	}
	security := 0
	today := types.Today()
	for _, r := range rows {
		if !cashKinds[r.Type] {
			security++
			continue
		}
		plan.RowsByType[r.Type]++
		plan.Total++
		if r.Type.AffectsCash() {
			plan.NetWorthBefore = plan.NetWorthBefore.Add(r.TotalAmount)
			if r.Date.After(today) {
				plan.FutureRows++
			} else {
				plan.NetWorthAfter = plan.NetWorthAfter.Add(r.TotalAmount)
			}
		}
	}
	if security > 0 {
		return nil, refuse("the account holds security rows (buy, sell, dividend, shares); only a cash-only account can leave the investment ledger", security)
	}

	var holdings int
	if err := s.q().QueryRowContext(ctx, `
		SELECT (SELECT COUNT(*) FROM investment_positions WHERE account_id = CAST(? AS UUID))
		     + (SELECT COUNT(*) FROM investment_lots WHERE account_id = CAST(? AS UUID))`,
		acct.ID.String(), acct.ID.String()).Scan(&holdings); err != nil {
		return nil, fmt.Errorf("failed to count positions and lots: %w", err)
	}
	if holdings > 0 {
		return nil, refuse("the account has positions or lots but no security rows; run `investment rebuild-positions` first", holdings)
	}
	return plan, nil
}

// InvalidEditError is returned when the edited account handed to
// ChangeAccountType does not match its plan.
type InvalidEditError struct {
	Reason string
}

func (e *InvalidEditError) Error() string { return "invalid account edit: " + e.Reason }

// ChangeAccountType applies a plan and every other field edit in one
// database transaction, so the whole edit commits or none of it does.
//
// edited is the account as the caller wants it saved: the plan's target type
// plus any other field the user changed in the same edit. ChangeAccountType
// writes a copy of it and does not change it. Inside the transaction the plan
// is made again (it refuses a closed account) and a stale plan is refused, an
// edit of a field that another operation owns is refused (account.CheckEdit:
// the close state, the type, the opening balance and date of a closed
// account, and lot tracking), lot tracking is cleared when the account leaves
// the investment ledger, the edit is validated, a currency change that would
// leave a transfer between two currencies is refused
// (account.CurrencyChangeError), each investment row is rewritten as a
// register row and its source deleted, and the edit is written. A validation
// failure or a duplicate name therefore rolls back the row move too.
// Transfer ids are preserved, so the partner legs need no change.
//
// Moved rows keep their id, date, amount, memo, status and transfer link.
// They get no payee and no category; pending becomes uncleared.
//
// A nil plan or a nil edited account is refused with InvalidEditError.
func (s *Service) ChangeAccountType(ctx context.Context, plan *LedgerMovePlan, edited *account.Account) error {
	if plan == nil {
		return &InvalidEditError{Reason: "no plan was given; make one with PlanAccountTypeChange"}
	}
	if edited == nil || edited.ID != plan.AccountID {
		return &InvalidEditError{Reason: "the edited account is not the planned account"}
	}
	if edited.Type != plan.To {
		return &InvalidEditError{Reason: fmt.Sprintf("the edited type %s is not the planned type %s", edited.Type, plan.To)}
	}
	// The checks and the write use a copy: the caller's account does not
	// change, also when the change is refused.
	work := *edited

	return s.runInTx(ctx, func(b *Service) error {
		fresh, err := b.PlanAccountTypeChange(ctx, plan.AccountID, plan.To)
		if err != nil {
			return err
		}
		if fresh.From != plan.From || fresh.Total != plan.Total || !sameCounts(fresh.RowsByType, plan.RowsByType) {
			return &StalePlanError{AccountID: plan.AccountID}
		}

		// The edit writes every field, so it gets the checks of
		// account.Service.Update: it cannot change a field that another
		// operation owns (account.CheckEdit), and it can change the currency
		// only when no transfer then joins two currencies.
		before, err := b.accountRepo.GetByID(ctx, plan.AccountID)
		if err != nil {
			return fmt.Errorf("failed to load account %s: %w", plan.AccountID.String(), err)
		}
		if err := account.CheckEdit(before, &work); err != nil {
			return err
		}
		// Lot tracking is a flag of the investment ledger, so an account that
		// leaves that ledger drops it; the plan refuses an account that still
		// has lots or positions. It is cleared after CheckEdit and only then:
		// any other change of the flag gets the refusal of CheckEdit or of
		// Validate, as in account.Service.Update.
		if before.Type.IsInvestmentType() && !work.Type.IsInvestmentType() {
			work.TrackLots = false
		}
		if errs := work.Validate(); errs.HasErrors() {
			return &types.ServiceValidationError{Errors: errs}
		}
		if err := b.accountRepo.CheckCurrencyChange(ctx, before, work.Currency); err != nil {
			return err
		}

		if fresh.MovesRows() {
			rows, err := b.invRepo.ListByAccount(ctx, plan.AccountID, investment.TransactionFilter{})
			if err != nil {
				return fmt.Errorf("failed to list investment rows: %w", err)
			}
			for _, r := range rows {
				if err := b.txnRepo.Create(ctx, registerRowFrom(r)); err != nil {
					return fmt.Errorf("failed to move row %s: %w", r.ID.String(), err)
				}
				if err := b.invRepo.Delete(ctx, r.ID); err != nil {
					return fmt.Errorf("failed to remove moved row %s: %w", r.ID.String(), err)
				}
			}
		}

		return b.accountRepo.Update(ctx, &work)
	})
}

// registerRowFrom maps one cash-kind investment row onto a register row.
func registerRowFrom(r *investment.Transaction) *transaction.Transaction {
	t := transaction.NewTransaction(r.AccountID, r.Date, r.TotalAmount)
	t.ID = r.ID
	t.CreatedAt = r.CreatedAt
	t.Memo = r.Memo
	t.TransferID = r.TransferID
	t.TransferAccountID = r.TransferAccountID
	switch r.Status {
	case investment.TransactionStatusCleared:
		t.Status = transaction.StatusCleared
	case investment.TransactionStatusReconciled:
		t.Status = transaction.StatusReconciled
	default:
		t.Status = transaction.StatusUncleared
	}
	return t
}

func sameCounts(a, b map[investment.TransactionType]int) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
