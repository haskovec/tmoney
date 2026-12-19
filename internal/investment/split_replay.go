package investment

import (
	"fmt"
	"sort"

	"github.com/alpacahq/alpacadecimal"
	"github.com/haskovec/tmoney/internal/types"
)

// splitEvent is a split (or reverse split) applied to a security on a date.
// Ratio is new-shares-per-old-share: 2 for a 2:1 forward split, 0.5 for a 1:2
// reverse split.
type splitEvent struct {
	Date  types.Date
	Ratio alpacadecimal.Decimal
}

// splitEventsFor returns the security's split / reverse-split events sorted
// oldest-first, for the replay of realized gain, which takes the repository
// it is bound to. Mergers and spin-offs are not splits and are excluded. The
// replays of an average-cost position and of performance also apply mergers
// and spin-offs (replayEventsFor).
func splitEventsFor(corporateActionRepo *CorporateActionRepository, securityID types.ID) ([]splitEvent, error) {
	actions, err := corporateActionRepo.ListBySecurity(securityID)
	if err != nil {
		return nil, fmt.Errorf("splitEventsFor: %w", err)
	}
	return splitEventsOf(actions)
}

// splitEventsOf is splitEventsFor for the corporate actions of the security,
// as ListBySecurity gives them.
func splitEventsOf(actions []*CorporateAction) ([]splitEvent, error) {
	var events []splitEvent
	for _, ca := range actions {
		if ca.ActionType != ActionTypeSplit && ca.ActionType != ActionTypeReverseSplit {
			continue
		}
		params, err := ParseSplitParams(ca.Parameters)
		if err != nil {
			return nil, fmt.Errorf("splitEventsFor: %w", err)
		}
		events = append(events, splitEvent{
			Date:  ca.ActionDate,
			Ratio: alpacadecimal.NewFromFloat(params.Ratio()),
		})
	}
	sort.SliceStable(events, func(i, j int) bool {
		return events[i].Date.Time().Before(events[j].Date.Time())
	})
	return events, nil
}

// securityHasNonSplitAction reports whether the security participates (as the
// affected security, a merger target, or a spin-off parent/child) in any
// corporate action other than a split or reverse split. DisableLots refuses
// such a security: the lots that it deletes are what a merger or a spin-off
// changed.
func (s *Service) securityHasNonSplitAction(securityID types.ID) (bool, error) {
	// Bindable repo, not a fresh s.db one: a tx-bound caller must see its own
	// uncommitted writes.
	return securityHasNonSplitActionIn(s.corporateActionRepo, securityID)
}

// securityHasNonSplitActionIn is the shared body — see splitEventsFor.
func securityHasNonSplitActionIn(corporateActionRepo *CorporateActionRepository, securityID types.ID) (bool, error) {
	found, err := securityHasAction(corporateActionRepo, securityID, func(t ActionType) bool {
		return !isSplitAction(t)
	})
	if err != nil {
		return false, fmt.Errorf("securityHasNonSplitAction: %w", err)
	}
	return found, nil
}

// isSplitAction reports whether an action type is a share split: a dated ratio
// transform of the shares of one security, where mergers and spin-offs move
// shares across securities or reallocate cost basis.
func isSplitAction(t ActionType) bool {
	return t == ActionTypeSplit || t == ActionTypeReverseSplit
}

// securityHasAction reports whether the security participates in any corporate
// action the predicate accepts.
//
// Two callers wanted this with opposite predicates — "has a split" gates the
// catch-up replay, "has anything but a split" gates the heal — and each had its
// own copy of the query and the loop. They are one question asked twice.
func securityHasAction(
	corporateActionRepo *CorporateActionRepository,
	securityID types.ID,
	match func(ActionType) bool,
) (bool, error) {
	actions, err := corporateActionRepo.ListBySecurity(securityID)
	if err != nil {
		return false, err
	}
	for _, ca := range actions {
		if match(ca.ActionType) {
			return true, nil
		}
	}
	return false, nil
}

// applySplitToPosition scales a running position by a split ratio: shares ×
// ratio, average cost ÷ ratio. Total cost basis is unchanged.
func applySplitToPosition(pos *Position, ratio alpacadecimal.Decimal) {
	pos.Shares = pos.Shares.Mul(ratio)
	inverse := alpacadecimal.NewFromInt(1).Div(ratio)
	pos.AverageCostPerShare = pos.AverageCostPerShare.Mul(inverse)
}

// applyDueSplits applies every split whose date falls strictly before the next
// transaction's date, advancing the split index. Transactions dated on the
// split date itself are treated as pre-split (processed before the split is
// applied), matching the engine's adjustLots rule (purchase_date <= splitDate
// is adjusted). Returns the advanced index.
func applyDueSplits(pos *Position, splits []splitEvent, si int, nextTxnDate types.Date) int {
	for si < len(splits) && splits[si].Date.Time().Before(nextTxnDate.Time()) {
		applySplitToPosition(pos, splits[si].Ratio)
		si++
	}
	return si
}
