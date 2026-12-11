// Package transferlink links pairs of existing transactions that look like
// the two halves of a single transfer (typically created by importing each
// account's QIF/OFX/CSV separately) into proper TMoney transfers.
//
// The matcher is a post-hoc heuristic: for each pair of distinct accounts
// it looks for transactions where one side has amount = -X and the other
// has amount = +X, posted within a configurable number of days of each
// other. Pairs that are unique (each side matches only one candidate) are
// considered "clean" and can be linked automatically; everything else is
// flagged as "ambiguous" so the user can resolve it by hand.
package transferlink

import (
	"fmt"
	"sort"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// DefaultMaxDateDiffDays is the default tolerance window when finding
// transfer pairs. Banks often post the two sides of an internal transfer
// on different days; five days is generous enough for almost all real
// transfers without producing too many spurious matches.
const DefaultMaxDateDiffDays = 5

// Candidate is a pair of transactions that look like the two sides of a
// transfer.
type Candidate struct {
	From         *transaction.Transaction // negative-amount side ("money out")
	To           *transaction.Transaction // positive-amount side ("money in")
	FromAccount  string
	ToAccount    string
	DateDiffDays int
}

// Result groups the candidates found in a single FindUnlinked call.
type Result struct {
	// Clean candidates can be linked automatically. Each transaction in a
	// clean candidate appears in exactly one candidate, so there is no
	// pairing ambiguity.
	Clean []*Candidate
	// Ambiguous candidates have at least one transaction that matched more
	// than one possible counterpart. They are surfaced for review but not
	// linked automatically.
	Ambiguous []*Candidate
	// Scanned is the number of unlinked transactions that were eligible
	// for matching after filters were applied.
	Scanned int
}

// Service finds and links transfer candidates.
type Service struct {
	txnRepo      *transaction.Repository
	linker       Linker
	splitRepo    *transaction.SplitRepository
	accountRepo  *account.Repository
	categoryRepo *category.Repository
}

// Linker performs the actual pair write. It is satisfied by
// *transfer.Service.LinkExisting -- transferlink decides WHAT to link, the
// transfer owner performs the link, so there is one place that stamps a
// transfer_id and mutual transfer_account_ids.
//
// LinkExisting reads and checks both rows again inside its own transaction, so
// a candidate that went stale after the scan (a row voided, split, linked or
// re-categorized since) is refused, not written. It still links rows that are
// already reconciled and rows dated before their account's opening date.
type Linker interface {
	LinkExisting(fromRowID, toRowID types.ID, categoryID types.NullableID) (types.ID, error)
}

// NewService wires up the transferlink service.
func NewService(
	txnRepo *transaction.Repository,
	linker Linker,
	splitRepo *transaction.SplitRepository,
	accountRepo *account.Repository,
	categoryRepo *category.Repository,
) *Service {
	return &Service{
		txnRepo:      txnRepo,
		linker:       linker,
		splitRepo:    splitRepo,
		accountRepo:  accountRepo,
		categoryRepo: categoryRepo,
	}
}

// FindUnlinked scans all transactions and returns candidate transfer
// pairs. maxDateDiffDays controls how far apart two postings can be and
// still be considered a match.
func (s *Service) FindUnlinked(maxDateDiffDays int) (*Result, error) {
	if maxDateDiffDays < 0 {
		maxDateDiffDays = DefaultMaxDateDiffDays
	}

	allTxns, err := s.txnRepo.List()
	if err != nil {
		return nil, fmt.Errorf("failed to list transactions: %w", err)
	}

	accounts, err := s.accountRepo.List(false)
	if err != nil {
		return nil, fmt.Errorf("failed to list accounts: %w", err)
	}
	acctByID := make(map[types.ID]*account.Account, len(accounts))
	for _, a := range accounts {
		acctByID[a.ID] = a
	}

	categories, err := s.categoryRepo.List()
	if err != nil {
		return nil, fmt.Errorf("failed to list categories: %w", err)
	}
	systemCats := make(map[types.ID]bool)
	for _, c := range categories {
		if c.IsSystem {
			systemCats[c.ID] = true
		}
	}

	// Filter out transactions that aren't eligible for transfer linking.
	eligible := make([]*transaction.Transaction, 0, len(allTxns))
	for _, t := range allTxns {
		ok, err := s.isEligible(t, acctByID, systemCats)
		if err != nil {
			return nil, err
		}
		if ok {
			eligible = append(eligible, t)
		}
	}

	// Build candidates: every (negative, positive) pair of eligible
	// transactions across different accounts whose amounts sum to zero
	// and whose dates are within the tolerance window.
	var candidates []*Candidate
	for i, ti := range eligible {
		if !ti.Amount.IsNegative() {
			continue
		}
		for j, tj := range eligible {
			if i == j || !tj.Amount.IsPositive() {
				continue
			}
			if ti.AccountID == tj.AccountID {
				continue
			}
			if !ti.Amount.Add(tj.Amount).IsZero() {
				continue
			}
			diff := absDays(ti.Date, tj.Date)
			if diff > maxDateDiffDays {
				continue
			}
			candidates = append(candidates, &Candidate{
				From:         ti,
				To:           tj,
				FromAccount:  acctByID[ti.AccountID].Name,
				ToAccount:    acctByID[tj.AccountID].Name,
				DateDiffDays: diff,
			})
		}
	}

	// Tally how many candidates each transaction participates in. A
	// candidate is "clean" only when both of its transactions appear in
	// exactly one candidate.
	counts := make(map[types.ID]int, len(eligible)*2)
	for _, c := range candidates {
		counts[c.From.ID]++
		counts[c.To.ID]++
	}

	res := &Result{Scanned: len(eligible)}
	for _, c := range candidates {
		if counts[c.From.ID] == 1 && counts[c.To.ID] == 1 {
			res.Clean = append(res.Clean, c)
		} else {
			res.Ambiguous = append(res.Ambiguous, c)
		}
	}

	// Stable presentation order: oldest first, with the closer date diffs
	// listed before farther ones when dates tie.
	sortCandidates(res.Clean)
	sortCandidates(res.Ambiguous)

	return res, nil
}

// Link converts each candidate into a real transfer through the Linker, which
// checks both rows again as they are now. A candidate that the Linker refuses
// is skipped and reported in the returned errors, and nothing of it is written.
func (s *Service) Link(candidates []*Candidate) (linked int, errs []error) {
	for _, c := range candidates {
		if err := s.linkOne(c); err != nil {
			errs = append(errs, fmt.Errorf("link %s ↔ %s on %s: %w",
				c.FromAccount, c.ToAccount, c.From.Date, err))
			continue
		}
		linked++
	}
	return linked, errs
}

// linkOne writes the transfer linkage for a single candidate. Both sides
// of an existing pair already have IDs and persistence rows, so the Linker
// stamps them with a shared transfer ID. The Linker checks the rows as they
// are in the database, not as the scan saw them, so this does not check them
// again.
func (s *Service) linkOne(c *Candidate) error {
	// A transfer carries at most one shared category. Decide the single shared
	// value before writing:
	//   - exactly one leg categorized → mirror it onto the other;
	//   - both categorized and different → the outflow (From) leg wins;
	//   - both the same or both empty → leave them untouched (zero shared value).
	var shared types.NullableID
	switch {
	case c.From.HasCategory() && !c.To.HasCategory():
		shared = c.From.CategoryID
	case !c.From.HasCategory() && c.To.HasCategory():
		shared = c.To.CategoryID
	case c.From.HasCategory() && c.To.HasCategory() && c.From.CategoryID.ID != c.To.CategoryID.ID:
		shared = c.From.CategoryID
	}

	// The transfer owner stamps the transfer_id and both transfer_account_ids
	// and writes the shared category, atomically.
	transferID, err := s.linker.LinkExisting(c.From.ID, c.To.ID, shared)
	if err != nil {
		// The caller's structs are still as the scan read them, so a retry
		// starts clean.
		return err
	}

	// Reflect the committed state onto the caller's structs.
	c.From.SetTransfer(transferID, c.To.AccountID)
	c.To.SetTransfer(transferID, c.From.AccountID)
	if shared.Valid {
		c.From.SetCategory(shared.ID)
		c.To.SetCategory(shared.ID)
	}
	return nil
}

// isEligible decides whether a transaction can participate in transfer
// linking. The filters mirror the constraints on real transfers:
// non-void, no splits, not already a transfer, not in an investment
// account (those go through the dedicated InvestmentService), a
// non-zero amount, and no system category. A row with a system category
// (a Value Adjustment in an asset account) is not half of a transfer, and
// a transfer may not carry one, so the Linker would refuse it on every run.
func (s *Service) isEligible(
	t *transaction.Transaction,
	acctByID map[types.ID]*account.Account,
	systemCats map[types.ID]bool,
) (bool, error) {
	if t.TransferID.Valid || t.TransferAccountID.Valid || t.IsVoid() || t.Amount.IsZero() {
		return false, nil
	}
	if t.CategoryID.Valid && systemCats[t.CategoryID.ID] {
		return false, nil
	}
	a, ok := acctByID[t.AccountID]
	if !ok || !a.Active {
		return false, nil
	}
	if a.Type.IsInvestmentType() {
		return false, nil
	}
	count, err := s.splitRepo.CountByTransaction(t.ID)
	if err != nil {
		return false, fmt.Errorf("failed to count splits for %s: %w", t.ID.String(), err)
	}
	if count > 0 {
		return false, nil
	}
	return true, nil
}

// absDays returns the absolute difference in calendar days between two
// dates.
func absDays(a, b types.Date) int {
	diff := a.Time().Sub(b.Time()) / (24 * time.Hour)
	if diff < 0 {
		diff = -diff
	}
	return int(diff)
}

func sortCandidates(cs []*Candidate) {
	sort.SliceStable(cs, func(i, j int) bool {
		if !cs[i].From.Date.Equal(cs[j].From.Date) {
			return cs[i].From.Date.Before(cs[j].From.Date)
		}
		if cs[i].DateDiffDays != cs[j].DateDiffDays {
			return cs[i].DateDiffDays < cs[j].DateDiffDays
		}
		return cs[i].FromAccount < cs[j].FromAccount
	})
}
