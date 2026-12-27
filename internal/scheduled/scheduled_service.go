package scheduled

import (
	"context"
	"fmt"
	"slices"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/wiring"
)

// This file holds the Service type: its dependencies and wiring, the join-if-bound
// transaction triad, the closed-account guard every write runs, plain CRUD and the
// list reads, and the small schedule-date predicates.
//
// Posting a schedule into the ledger lives in posting.go and auto_post.go.

// Service provides business logic for scheduled transaction operations.
type Service struct {
	repo        *Repository
	txnRepo     *transaction.Repository
	txnSvc      *transaction.Service
	accountRepo *account.Repository
	// transferPort posts transfer occurrences through the one transfer owner.
	// It is an interface rather than a *transfer.Service because a direct
	// scheduled → transfer import is an "import cycle not allowed in test"
	// (see transfer_port.go). Injected post-construction, like
	// transaction.Service's counterpart port.
	transferPort TransferPort
	db           *db.DB
	tx           db.Queryer // nil outside a transaction
}

// NewService creates a new Service.
//
// Every argument is required, and NewService panics when one is nil
// (wiring.Require). txnSvc posts a multi-line schedule (with the paired
// counterparts of its transfer lines) and a post with edits. accountRepo backs
// the guards of a save and a post: a schedule may not be created against, or
// posted into, a closed account, before an account's opening date, or between
// two currencies, and it backs the loan detection.
func NewService(
	repo *Repository,
	txnRepo *transaction.Repository,
	txnSvc *transaction.Service,
	database *db.DB,
	accountRepo *account.Repository,
) *Service {
	wiring.Require("scheduled.NewService", map[string]any{
		"repo":        repo,
		"txnRepo":     txnRepo,
		"txnSvc":      txnSvc,
		"database":    database,
		"accountRepo": accountRepo,
	})
	return &Service{
		repo:        repo,
		txnRepo:     txnRepo,
		txnSvc:      txnSvc,
		accountRepo: accountRepo,
		db:          database,
	}
}

// SetTransferPort wires the transfer owner used to post transfer occurrences.
// Set after both services exist, for the cycle reason in transfer_port.go.
func (s *Service) SetTransferPort(p TransferPort) { s.transferPort = p }

// InTx returns a copy of the service bound to tx, with every repository field
// and the collaborating transaction service rebound to the same transaction so
// all writes join one atomic unit. Posting a scheduled transaction commits the
// posted rows and the schedule advance together; the transaction service's own
// CreateTransfer/CreateWithSplits/Create join this tx via txnSvc.InTx(tx).
// The original service is unchanged and remains safe for non-transactional use.
func (s *Service) InTx(tx db.Queryer) *Service {
	c := *s
	c.tx = tx
	c.repo = s.repo.WithTx(tx)
	c.txnRepo = s.txnRepo.WithTx(tx)
	c.txnSvc = s.txnSvc.InTx(tx)
	c.accountRepo = s.accountRepo.WithTx(tx)
	return &c
}

// q returns the active Queryer for ad-hoc service-level SQL: the bound
// transaction if any, else the live connection. A bound service must not query
// the pool directly — a pool read would miss the transaction's own
// uncommitted writes, and a pool write would escape its atomicity.
func (s *Service) q() db.Queryer {
	if s.tx != nil {
		return s.tx
	}
	return s.db.Conn()
}

// RunInTx begins a new transaction if the service is unbound, or joins the
// already-bound transaction. This is what makes service methods composable
// without savepoints: an outer flow binds once, inner calls join. A bound
// service must never reach db.WithTx (nesting would deadlock the mutex).
func (s *Service) RunInTx(ctx context.Context, fn func(b *Service) error) error {
	if s.tx != nil {
		return fn(s) // already bound — join the caller's tx
	}
	return s.db.WithTx(ctx, func(tx db.Queryer) error {
		return fn(s.InTx(tx))
	})
}

// referencedAccountIDs returns every account a schedule touches: its source
// account, its single-line transfer destination, and every transfer-line
// split target.
func referencedAccountIDs(st *Transaction) []types.ID {
	ids := []types.ID{st.AccountID}
	if st.IsTransfer() {
		ids = append(ids, st.TransferAccountID.ID)
	}
	for _, sp := range st.Splits {
		if sp.TransferAccountID.Valid {
			ids = append(ids, sp.TransferAccountID.ID)
		}
	}
	return ids
}

// ensureNoClosedAccounts rejects a schedule that references any closed account
// (source, transfer destination, or transfer-line split target).
func (s *Service) ensureNoClosedAccounts(ctx context.Context, st *Transaction) error {
	for _, id := range referencedAccountIDs(st) {
		acct, err := s.accountRepo.GetByID(ctx, id)
		if err != nil {
			return fmt.Errorf("failed to load account for closed check: %w", err)
		}
		if acct.IsClosed() {
			return &ClosedAccountError{ID: id.String()}
		}
	}
	return nil
}

// ensureNoNewClosedAccounts refuses an edit that puts st on a closed account,
// with a *ClosedAccountError. An account that the stored schedule already has
// in the same role (its own account, the other side of its transfer, the
// target of a transfer line) may stay: closing an account keeps its schedules,
// and the user must be able to edit such a schedule, or redirect only one of
// its accounts. A post of it is still refused.
func (s *Service) ensureNoNewClosedAccounts(ctx context.Context, st *Transaction) error {
	stored, err := s.repo.GetByID(ctx, st.ID)
	if err != nil {
		return err
	}
	check := func(id types.ID, kept bool) error {
		if kept {
			return nil
		}
		acct, err := s.accountRepo.GetByID(ctx, id)
		if err != nil {
			return fmt.Errorf("failed to load account for closed check: %w", err)
		}
		if acct.IsClosed() {
			return &ClosedAccountError{ID: id.String()}
		}
		return nil
	}

	if err := check(st.AccountID, st.AccountID == stored.AccountID); err != nil {
		return err
	}
	if st.IsTransfer() {
		to := st.TransferAccountID.ID
		if err := check(to, stored.IsTransfer() && stored.TransferAccountID.ID == to); err != nil {
			return err
		}
	}
	for _, sp := range st.Splits {
		if !sp.TransferAccountID.Valid {
			continue
		}
		kept := slices.ContainsFunc(stored.Splits, func(old *Split) bool {
			return old.TransferAccountID.Valid && old.TransferAccountID.ID == sp.TransferAccountID.ID
		})
		if err := check(sp.TransferAccountID.ID, kept); err != nil {
			return err
		}
	}
	return nil
}

// ensureNextNotBeforeOpening refuses a schedule whose next occurrence is
// dated before the opening date of an account that a post of it writes to:
// its own account, the other side of its transfer, and the target of each
// transfer line (account.DateBeforeOpeningError). A row cannot be dated before
// its account's opening date, so the occurrence could never post. Create and
// Update refuse such a schedule; AutoPost skips one saved before they did.
//
// next is the date of that occurrence as the write stores it: st.NextDate,
// or for update updatedNextDate(st). A completed schedule has no next
// occurrence, so it is not checked.
func (s *Service) ensureNextNotBeforeOpening(ctx context.Context, st *Transaction, next types.Date) error {
	if st.IsCompleted() {
		return nil
	}
	for _, id := range referencedAccountIDs(st) {
		acct, err := s.accountRepo.GetByID(ctx, id)
		if err != nil {
			return fmt.Errorf("failed to load account for opening-date check: %w", err)
		}
		if err := acct.ValidateTransactionDate(next); err != nil {
			return err
		}
	}
	return nil
}

// ensureOneCurrency refuses a schedule whose transfer, or one of whose transfer
// lines, joins two accounts that keep different currencies, with a
// *account.CurrencyMismatchError. Each post of it writes one amount in both
// accounts, so the transfer owner and transaction.Service refuse the post; a
// schedule that can never post is refused when it is saved. The schedule's
// own account is the From side of the error.
func (s *Service) ensureOneCurrency(ctx context.Context, st *Transaction) error {
	// referencedAccountIDs gives the schedule's own account first, then each
	// account that a transfer or a transfer line of it goes to.
	targets := referencedAccountIDs(st)[1:]
	if len(targets) == 0 {
		return nil
	}
	source, err := s.accountRepo.GetByID(ctx, st.AccountID)
	if err != nil {
		return fmt.Errorf("failed to load account for currency check: %w", err)
	}
	for _, id := range targets {
		target, err := s.accountRepo.GetByID(ctx, id)
		if err != nil {
			return fmt.Errorf("failed to load account for currency check: %w", err)
		}
		if err := account.CheckTransferCurrency(source, target); err != nil {
			return err
		}
	}
	return nil
}

// ensureRegisterAccount refuses a schedule that is not a transfer and whose
// own account keeps its rows on the investment ledger, with a
// *transaction.NotRegularAccountError. A post of a plain or a multi-line
// schedule writes a register row in that account, which transaction.Service
// refuses (transaction.CheckRegisterAccount), so the schedule could never
// post. A transfer schedule posts through the transfer owner, which writes
// the leg of an investment account on the investment ledger, so it is not
// refused. Create and Update refuse such a schedule; AutoPost skips one saved
// before they did.
func (s *Service) ensureRegisterAccount(ctx context.Context, st *Transaction) error {
	if st.IsTransfer() {
		return nil
	}
	acct, err := s.accountRepo.GetByID(ctx, st.AccountID)
	if err != nil {
		return fmt.Errorf("failed to load account for ledger check: %w", err)
	}
	return transaction.CheckRegisterAccount(acct)
}

// ensureNonZeroAmount refuses a schedule with a fixed amount of $0, with a
// *ZeroAmountError. Each post of it is refused: a register row (and the parent
// of a multi-line row) cannot be $0, and a transfer must move more than $0.
// A variable amount (no fixed amount) is not refused here: a post estimates
// it, and an estimate of $0 is no estimate (manualAmount, autoPostAmount).
// Create and Update refuse such a schedule; AutoPost skips one saved before
// they did.
func (s *Service) ensureNonZeroAmount(st *Transaction) error {
	if st.HasAmount() && st.Amount.Money.IsZero() {
		return &ZeroAmountError{ID: st.ID.String()}
	}
	return nil
}

// checkPostable runs the checks that refuse a schedule that could never post:
// ensureRegisterAccount, ensureNonZeroAmount, ensureOneCurrency,
// validateTransferCategories, ensureTransferStoresCategory and
// ensureNextNotBeforeOpening (with next, the next date as the write stores
// it). Create and Update run it; Recreate and Revert, the undo, do not (see
// Recreate).
func (s *Service) checkPostable(ctx context.Context, st *Transaction, next types.Date) error {
	if err := s.ensureRegisterAccount(ctx, st); err != nil {
		return err
	}
	if err := s.ensureNonZeroAmount(st); err != nil {
		return err
	}
	if err := s.ensureOneCurrency(ctx, st); err != nil {
		return err
	}
	if err := s.validateTransferCategories(ctx, st); err != nil {
		return err
	}
	if err := s.ensureTransferStoresCategory(ctx, st); err != nil {
		return err
	}
	return s.ensureNextNotBeforeOpening(ctx, st, next)
}

// Create validates and creates a new scheduled transaction. If st carries
// child Splits, the schedule is multi-line: child rows are persisted and
// validation enforces the signed-sum / mutually-exclusive-shape rules. A
// schedule that could never post is refused (checkPostable): one that writes
// a register row in an investment account, one with a fixed amount of $0,
// one that joins two currencies, one whose transfer carries a system
// category or a category that its accounts cannot store, and one whose next
// occurrence is before an account's opening date.
func (s *Service) Create(ctx context.Context, st *Transaction) error {
	return s.create(ctx, st, true)
}

// Recreate writes back a schedule that Delete removed: the undo of Delete. It
// runs every check of Create but the closed-account check
// (ensureNoClosedAccounts) and those of checkPostable: the ledger of its
// own account (ensureRegisterAccount), its fixed amount (ensureNonZeroAmount),
// the currency check (ensureOneCurrency), the category check of its transfer
// or its transfer lines (validateTransferCategories,
// ensureTransferStoresCategory), the later rules of Transaction.Validate (the
// days and the interval of a semimonthly schedule, a zero end date), and the
// check of its next date against the opening dates of its accounts
// (ensureNextNotBeforeOpening). A schedule saved before those checks existed,
// or whose account was closed or got a later opening date, can still be
// deleted, and the undo of that delete must write it back, or the undo stays
// on top of the undo stack and stops every undo under it.
func (s *Service) Recreate(ctx context.Context, st *Transaction) error {
	return s.create(ctx, st, false)
}

// create is Create; checkNew runs ensureNoClosedAccounts and checkPostable.
func (s *Service) create(ctx context.Context, st *Transaction, checkNew bool) error {
	if err := s.validateScheduledTransaction(st, checkNew); err != nil {
		return err
	}
	if err := s.validateScheduledSplits(st); err != nil {
		return err
	}
	// Persist the parent and all child splits in one transaction: a mid-flow
	// failure rolls the whole thing back, so a parent never lands without its
	// splits and no compensation delete is needed. The checks read the accounts
	// in it too, so an account cannot close between its check and the write.
	return s.RunInTx(ctx, func(b *Service) error {
		if checkNew {
			if err := b.ensureNoClosedAccounts(ctx, st); err != nil {
				return err
			}
			if err := b.checkPostable(ctx, st, st.NextDate); err != nil {
				return err
			}
		}
		if err := b.repo.Create(ctx, st); err != nil {
			return err
		}
		for _, split := range st.Splits {
			split.ScheduledTransactionID = st.ID
			if err := b.repo.SplitRepo().Create(ctx, split); err != nil {
				return fmt.Errorf("failed to create scheduled split: %w", err)
			}
		}
		return nil
	})
}

// GetByID retrieves a scheduled transaction by its ID.
func (s *Service) GetByID(ctx context.Context, id types.ID) (*Transaction, error) {
	return s.repo.GetByID(ctx, id)
}

// Update validates and updates an existing scheduled transaction. If st
// carries Splits, the existing child rows are replaced (DELETE + INSERT) so
// the persisted template matches st.Splits exactly. It refuses what Create
// refuses, but a closed account only when the edit puts the schedule on it
// (ensureNoNewClosedAccounts); a skip (Skip) does not run these checks, so a
// schedule whose next date is before an account's opening date can be skipped
// past it.
func (s *Service) Update(ctx context.Context, st *Transaction) error {
	return s.update(ctx, st, true)
}

// Revert writes back a schedule as it was before a command changed it: the
// undo of an edit, a skip or a post. It runs every check of Update but
// those that Recreate names, for the reason it gives: a schedule saved before
// those checks existed can be skipped, or edited to fix it, and the undo must
// write back what was there.
func (s *Service) Revert(ctx context.Context, st *Transaction) error {
	return s.update(ctx, st, false)
}

// update is Update; checkNew runs ensureNoNewClosedAccounts and checkPostable.
func (s *Service) update(ctx context.Context, st *Transaction, checkNew bool) error {
	if err := s.validateScheduledTransaction(st, checkNew); err != nil {
		return err
	}
	if err := s.validateScheduledSplits(st); err != nil {
		return err
	}
	// NextDate is the date of the next pending occurrence; it must never
	// precede StartDate. When the user shifts StartDate forward past the
	// current NextDate, advance NextDate with it so the schedule list and
	// due-detection see the new anchor. Backward StartDate shifts leave
	// NextDate alone — an in-progress schedule shouldn't roll back to its
	// origin just because the user corrected the recorded anchor.
	next := updatedNextDate(st)
	// Replace children and the parent in one transaction so a failure mid-way
	// can't leave the template with its old splits deleted but the new ones only
	// half-inserted. Clear existing children first: the parent's DELETE+INSERT
	// (under the hood of repo.Update) would otherwise trip the FK from
	// scheduled_split_items. The checks run in it too, as in create.
	return s.RunInTx(ctx, func(b *Service) error {
		if checkNew {
			if err := b.ensureNoNewClosedAccounts(ctx, st); err != nil {
				return err
			}
			if err := b.checkPostable(ctx, st, next); err != nil {
				return err
			}
		}
		st.NextDate = next
		if _, err := b.repo.SplitRepo().DeleteByScheduledTransaction(ctx, st.ID); err != nil {
			return fmt.Errorf("failed to clear existing scheduled splits: %w", err)
		}
		if err := b.repo.Update(ctx, st); err != nil {
			return err
		}
		for _, split := range st.Splits {
			split.ScheduledTransactionID = st.ID
			if err := b.repo.SplitRepo().Create(ctx, split); err != nil {
				return fmt.Errorf("failed to insert updated scheduled split: %w", err)
			}
		}
		return nil
	})
}

// updatedNextDate is the NextDate that update writes for st: its NextDate,
// moved up to its StartDate when that is later.
func updatedNextDate(st *Transaction) types.Date {
	if st.NextDate.Before(st.StartDate) {
		return st.StartDate
	}
	return st.NextDate
}

// Delete removes a scheduled transaction and its lines in one transaction: a
// delete that fails leaves the schedule with all of its lines.
func (s *Service) Delete(ctx context.Context, id types.ID) error {
	return s.RunInTx(ctx, func(b *Service) error {
		return b.repo.Delete(ctx, id)
	})
}

// HealNextDates corrects rows whose NextDate precedes StartDate. Older
// binaries updated StartDate without syncing NextDate; this normalizes
// any poisoned rows by setting NextDate := StartDate. Intended to run
// once on file open. Returns the count of rows healed.
func (s *Service) HealNextDates(ctx context.Context) (int, error) {
	return s.repo.HealNextDates(ctx)
}

// HealTransferCategories clears the category from any transfer schedule whose
// two endpoints cannot store one — in practice an investment↔investment pair,
// whose legs both live in investment_transactions.
//
// Such a row is unpostable, not merely mislabelled: the transfer owner refuses
// the category outright, so the schedule fails every time it comes due and, in a
// batch, used to take every other schedule down with it. Older binaries let the
// combination be created (`scheduled add --transfer-to` checked only that the
// category was non-system), and `account edit --type investment` can still turn
// a perfectly valid bank↔bank schedule into one.
//
// Clearing the label loses nothing that was ever stored on the posted rows.
// Intended to run once on file open, alongside HealNextDates. Returns the count
// of rows healed; a nil transfer port heals nothing. The heal runs in one
// transaction, so a failure heals none.
func (s *Service) HealTransferCategories(ctx context.Context) (int, error) {
	if s.transferPort == nil {
		return 0, nil
	}
	healed := 0
	err := s.RunInTx(ctx, func(b *Service) error {
		all, err := b.repo.List(ctx)
		if err != nil {
			return fmt.Errorf("failed to list schedules for category heal: %w", err)
		}
		for _, st := range all {
			if !st.IsTransfer() || !st.HasCategory() {
				continue
			}
			from, ferr := b.accountRepo.GetByID(ctx, st.AccountID)
			if ferr != nil {
				continue // a schedule pointing at a missing account is a different problem
			}
			to, terr := b.accountRepo.GetByID(ctx, st.TransferAccountID.ID)
			if terr != nil {
				continue
			}
			if b.transferPort.StoresCategory(from.Type, to.Type) {
				continue
			}
			st.ClearCategory()
			if uerr := b.repo.Update(ctx, st); uerr != nil {
				return fmt.Errorf("failed to clear unusable category on schedule %s: %w", st.ID, uerr)
			}
			healed++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return healed, nil
}

// ensureTransferStoresCategory refuses a transfer schedule that carries a
// category its pair of accounts cannot store, with a
// *TransferCategoryUnsupportedError. The transfer owner refuses each post of
// it, so the schedule could never post. Create and Update refuse it; AutoPost
// skips one that exists rather than letting one bad row abort the batch.
//
// HealTransferCategories removes the cause on file open; the skip guards the
// window in which `account edit --type investment` creates a fresh one
// mid-session. With no transfer port, nothing is refused.
func (s *Service) ensureTransferStoresCategory(ctx context.Context, st *Transaction) error {
	if !st.IsTransfer() || !st.HasCategory() || s.transferPort == nil {
		return nil
	}
	from, err := s.accountRepo.GetByID(ctx, st.AccountID)
	if err != nil {
		return fmt.Errorf("failed to load account for category check: %w", err)
	}
	to, err := s.accountRepo.GetByID(ctx, st.TransferAccountID.ID)
	if err != nil {
		return fmt.Errorf("failed to load account for category check: %w", err)
	}
	if !s.transferPort.StoresCategory(from.Type, to.Type) {
		return &TransferCategoryUnsupportedError{ID: st.ID.String()}
	}
	return nil
}

// List returns all scheduled transactions ordered by next_date ascending.
func (s *Service) List(ctx context.Context) ([]*Transaction, error) {
	return s.repo.List(ctx)
}

// ListByAccount returns all scheduled transactions for an account.
func (s *Service) ListByAccount(ctx context.Context, accountID types.ID) ([]*Transaction, error) {
	return s.repo.ListByAccount(ctx, accountID)
}

// ListDue returns all scheduled transactions that are due on today
// (next_date <= today) and not completed. Pass types.Today().
func (s *Service) ListDue(ctx context.Context, today types.Date) ([]*Transaction, error) {
	return s.repo.ListDue(ctx, today)
}

// ListUpcoming returns scheduled transactions with next_date within the specified number of days.
func (s *Service) ListUpcoming(ctx context.Context, days int) ([]*Transaction, error) {
	return s.repo.ListUpcoming(ctx, days)
}

// ListReferencing returns every schedule that references the given account as
// its source, single-line transfer destination, or a transfer-line split
// target. It backs the soft warning shown when closing an account.
func (s *Service) ListReferencing(ctx context.Context, accountID types.ID) ([]*Transaction, error) {
	all, err := s.repo.List(ctx)
	if err != nil {
		return nil, err
	}
	var out []*Transaction
	for _, st := range all {
		if slices.Contains(referencedAccountIDs(st), accountID) {
			out = append(out, st)
		}
	}
	return out, nil
}

// GetNextDate returns the next occurrence date for a scheduled transaction.
func (s *Service) GetNextDate(ctx context.Context, id types.ID) (types.Date, error) {
	st, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return types.Date{}, err
	}
	return st.NextDate, nil
}

// CalculateNextDate calculates what the next occurrence would be after the current next_date.
// Does not modify the scheduled transaction.
func (s *Service) CalculateNextDate(ctx context.Context, id types.ID) (types.Date, error) {
	st, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return types.Date{}, err
	}
	return st.CalculateNextDate(), nil
}
