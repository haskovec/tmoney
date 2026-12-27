// Package transferlink links pairs of existing transactions that look like
// the two halves of a single transfer (typically created by importing each
// account's QIF/OFX/CSV separately) into proper TMoney transfers.
//
// The matcher is a post-hoc heuristic: for each pair of distinct accounts
// that keep one currency it looks for transactions where one side has
// amount = -X and the other has amount = +X, posted within a configurable
// number of days of each other. Pairs that are unique (each side matches only one candidate) are
// considered "clean" and can be linked automatically; everything else is
// flagged as "ambiguous" so the user can resolve it by hand.
package transferlink

import (
	"context"
	"fmt"
	"slices"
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
// a candidate that went stale after the scan (a row voided, split or linked
// since) is refused, not written, and it decides the pair's category from the
// rows as they are then. It still links rows that are already reconciled and
// rows dated before their account's opening date.
type Linker interface {
	LinkExisting(ctx context.Context, fromRowID, toRowID types.ID) (types.ID, error)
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
func (s *Service) FindUnlinked(ctx context.Context, maxDateDiffDays int) (*Result, error) {
	if maxDateDiffDays < 0 {
		maxDateDiffDays = DefaultMaxDateDiffDays
	}

	allTxns, err := s.txnRepo.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list transactions: %w", err)
	}

	accounts, err := s.accountRepo.List(ctx, false)
	if err != nil {
		return nil, fmt.Errorf("failed to list accounts: %w", err)
	}
	acctByID := make(map[types.ID]*account.Account, len(accounts))
	for _, a := range accounts {
		acctByID[a.ID] = a
	}

	categories, err := s.categoryRepo.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list categories: %w", err)
	}
	systemCats := make(map[types.ID]bool)
	for _, c := range categories {
		if c.IsSystem {
			systemCats[c.ID] = true
		}
	}

	splitParents, err := s.splitRepo.ParentIDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list split transactions: %w", err)
	}

	// Filter out transactions that aren't eligible for transfer linking.
	eligible := make([]*transaction.Transaction, 0, len(allTxns))
	for _, t := range allTxns {
		if !splitParents[t.ID] && isEligible(t, acctByID, systemCats) {
			eligible = append(eligible, t)
		}
	}

	candidates := findCandidates(eligible, acctByID, maxDateDiffDays)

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
// The candidates' structs do not change: they keep the rows as the scan read
// them, and no caller reads them after the link. A cancel of ctx stops the link,
// with the error of ctx as the last error.
func (s *Service) Link(ctx context.Context, candidates []*Candidate) (linked int, errs []error) {
	for _, c := range candidates {
		if err := s.linkOne(ctx, c); err != nil {
			if stopped := ctx.Err(); stopped != nil {
				return linked, append(errs, stopped)
			}
			errs = append(errs, fmt.Errorf("link %s ↔ %s on %s: %w",
				c.FromAccount, c.ToAccount, c.From.Date, err))
			continue
		}
		linked++
	}
	return linked, errs
}

// linkOne links a single candidate through the Linker. The Linker reads both
// rows again and decides the pair's one category from them (the outflow
// side's, else the inflow side's), so nothing here reads the candidate's
// rows, which are as the scan saw them.
func (s *Service) linkOne(ctx context.Context, c *Candidate) error {
	_, err := s.linker.LinkExisting(ctx, c.From.ID, c.To.ID)
	return err
}

// findCandidates returns every (negative, positive) pair of eligible
// transactions across different accounts of one currency whose amounts sum to
// zero and whose dates are within the tolerance window. -100 USD and +100 EUR
// sum to zero only as numbers: they are not one transfer, and the Linker
// refuses them.
//
// It looks only at the inflows of the outflow's own amount in the date window,
// not at every pair of rows. The pairs come in the order of eligible, by
// outflow and then by inflow, which decides how sortCandidates leaves ties.
func findCandidates(
	eligible []*transaction.Transaction,
	acctByID map[types.ID]*account.Account,
	maxDateDiffDays int,
) []*Candidate {
	// inflows holds, for each amount, the places in eligible of its inflows,
	// oldest first.
	inflows := make(map[string][]int)
	for i, t := range eligible {
		if t.Amount.IsPositive() {
			key := amountKey(t.Amount)
			inflows[key] = append(inflows[key], i)
		}
	}
	for _, places := range inflows {
		slices.SortFunc(places, func(a, b int) int {
			return eligible[a].Date.Time().Compare(eligible[b].Date.Time())
		})
	}

	var candidates []*Candidate
	for _, from := range eligible {
		if !from.Amount.IsNegative() {
			continue
		}
		places := inflows[amountKey(from.Amount)]
		first := sort.Search(len(places), func(i int) bool {
			return daysFrom(from.Date, eligible[places[i]].Date) >= -maxDateDiffDays
		})
		var matches []int
		for _, i := range places[first:] {
			to := eligible[i]
			if daysFrom(from.Date, to.Date) > maxDateDiffDays {
				break
			}
			if from.AccountID != to.AccountID &&
				account.SameCurrency(acctByID[from.AccountID], acctByID[to.AccountID]) {
				matches = append(matches, i)
			}
		}
		slices.Sort(matches)
		for _, i := range matches {
			to := eligible[i]
			candidates = append(candidates, &Candidate{
				From:         from,
				To:           to,
				FromAccount:  acctByID[from.AccountID].Name,
				ToAccount:    acctByID[to.AccountID].Name,
				DateDiffDays: max(daysFrom(from.Date, to.Date), -daysFrom(from.Date, to.Date)),
			})
		}
	}
	return candidates
}

// amountKey is the same for two amounts exactly when they have one magnitude.
// The amount column keeps four decimal places.
func amountKey(m types.Money) string {
	return m.Abs().Decimal().StringFixed(4)
}

// isEligible decides whether a transaction with no splits can participate in
// transfer linking. The filters mirror the constraints on real transfers:
// non-void, not already a transfer, not in an investment account (those go
// through the dedicated InvestmentService), a non-zero amount, and no system
// category. A row with a system category (a Value Adjustment in an asset
// account) is not half of a transfer, and a transfer may not carry one, so the
// Linker would refuse it on every run.
func isEligible(
	t *transaction.Transaction,
	acctByID map[types.ID]*account.Account,
	systemCats map[types.ID]bool,
) bool {
	if t.TransferID.Valid || t.TransferAccountID.Valid || t.IsVoid() || t.Amount.IsZero() {
		return false
	}
	if t.CategoryID.Valid && systemCats[t.CategoryID.ID] {
		return false
	}
	a, ok := acctByID[t.AccountID]
	return ok && a.Active && !a.Type.IsInvestmentType()
}

// daysFrom returns the calendar days from a to b, negative when b is earlier.
func daysFrom(a, b types.Date) int {
	return int(b.Time().Sub(a.Time()) / (24 * time.Hour))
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
