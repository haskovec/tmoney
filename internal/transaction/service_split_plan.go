package transaction

import (
	"github.com/haskovec/tmoney/internal/types"
)

// Planning for ReplaceSplits.
//
// ReplaceSplits cannot decide row by row: whether a transfer line is retained,
// re-categorized or dropped depends on the whole incoming slice. planSplitReplacement
// computes that verdict for the entire replacement up front, and
// preflightSplitReplacement rejects the plan before any write happens, so a refusal
// never leaves a partially rewritten split set behind.

// retainedTransferChange records a transfer line kept across a ReplaceSplits
// whose amount or category changed, so its counterpart can be re-synced.
// amountChanged distinguishes a category-only change (which never touches an
// investment-side counterpart) from an amount change.
type retainedTransferChange struct {
	transferID    types.ID
	newAmount     types.Money
	newCategory   types.NullableID
	amountChanged bool
}

// splitReplacementPlan captures the transfer-line diff computed by
// planSplitReplacement for ReplaceSplits.
type splitReplacementPlan struct {
	// Counterparts to delete (old transfer lines with no match in the new set).
	removedTransferIDs []types.ID
	// Retained transfer lines whose amount or category changed (re-synced onto
	// the counterpart).
	retainedChanged []retainedTransferChange
	// New transfer lines with no match in the old set. Each already has a
	// transfer_id assigned; a counterpart must be minted for it.
	addedSplits []*Split
}

// planSplitReplacement diffs the desired transfer lines against the current
// ones and assigns transfer_ids onto the new splits in place.
//
// A new line is retained when it matches an old line on the same target: first
// a line that names an old line's transfer_id, then, for the lines left, the
// first unmatched old line on its target. A retained line inherits its match's
// transfer_id, and a change of amount or category is recorded so its
// counterpart is re-synced. The target must be the same: the counterpart lives
// in the old line's target, so a line that names a transfer_id but points at
// another account is a move, not an edit. Matching by transfer_id alone kept
// the old counterpart for such a line, and the split row then pointed at the
// new target while its counterpart stayed in the old one (CRIT-12).
//
// A new line with no match is added. It keeps a caller-supplied transfer_id
// only when no old line holds that id and no other added line kept it first;
// otherwise it is minted a fresh one, so two lines never share a counterpart.
// The void-undo restore path relies on the kept id: it replays the captured
// lines' original ids onto a transaction that has no lines left.
//
// Plain categorized (non-transfer) lines are ignored (they carry no
// counterpart and are recreated wholesale by ReplaceSplits).
func planSplitReplacement(oldSplits, newSplits []*Split) splitReplacementPlan {
	type oldTransfer struct {
		split    *Split
		consumed bool
	}
	olds := make([]*oldTransfer, 0, len(oldSplits))
	oldIDs := make(map[types.ID]bool, len(oldSplits))
	for _, os := range oldSplits {
		if os.TransferAccountID.Valid {
			olds = append(olds, &oldTransfer{split: os})
			if os.TransferID.Valid {
				oldIDs[os.TransferID.ID] = true
			}
		}
	}

	// match claims the first unconsumed old line on target that also passes
	// sameID.
	match := func(target types.ID, sameID func(*Split) bool) *oldTransfer {
		for _, o := range olds {
			if !o.consumed && o.split.TransferAccountID.ID == target && sameID(o.split) {
				o.consumed = true
				return o
			}
		}
		return nil
	}

	matches := make([]*oldTransfer, len(newSplits))
	for i, ns := range newSplits {
		if !ns.TransferAccountID.Valid || !ns.TransferID.Valid {
			continue
		}
		matches[i] = match(ns.TransferAccountID.ID, func(os *Split) bool {
			return os.TransferID.Valid && os.TransferID.ID == ns.TransferID.ID
		})
	}
	for i, ns := range newSplits {
		if !ns.TransferAccountID.Valid || matches[i] != nil {
			continue
		}
		matches[i] = match(ns.TransferAccountID.ID, func(*Split) bool { return true })
	}

	var plan splitReplacementPlan
	addedIDs := make(map[types.ID]bool)
	for i, ns := range newSplits {
		if !ns.TransferAccountID.Valid {
			continue
		}
		if m := matches[i]; m != nil {
			// Retained: adopt the existing counterpart's transfer_id.
			ns.TransferID = m.split.TransferID
			amountChanged := !ns.Amount.Equal(m.split.Amount)
			categoryChanged := ns.CategoryID != m.split.CategoryID
			if amountChanged || categoryChanged {
				plan.retainedChanged = append(plan.retainedChanged, retainedTransferChange{
					transferID:    m.split.TransferID.ID,
					newAmount:     ns.Amount,
					newCategory:   ns.NullableCategoryID(),
					amountChanged: amountChanged,
				})
			}
			continue
		}
		// Added: keep a caller-supplied transfer_id that no other line holds
		// (e.g. the void-undo restore path carries the captured lines' original
		// ids), else mint one.
		if !ns.TransferID.Valid || oldIDs[ns.TransferID.ID] || addedIDs[ns.TransferID.ID] {
			ns.TransferID = types.NullableID{ID: types.NewID(), Valid: true}
		}
		addedIDs[ns.TransferID.ID] = true
		plan.addedSplits = append(plan.addedSplits, ns)
	}

	for _, o := range olds {
		if !o.consumed && o.split.TransferID.Valid {
			plan.removedTransferIDs = append(plan.removedTransferIDs, o.split.TransferID.ID)
		}
	}
	return plan
}

// preflightSplitReplacement verifies every counterpart mutation the plan
// implies can succeed, so ReplaceSplits fails before it deletes any split row.
// Counterparts that will be deleted or re-synced (amount or category change)
// must not be reconciled; added transfer lines must target a routable account
// that keeps the currency of the parent's account, parentAcctID.
//
// A retained line is not checked for currency: it is not a new transfer, and
// one saved between two currencies before that check existed must not stop
// an edit of the parent's other lines.
func (s *Service) preflightSplitReplacement(parentAcctID types.ID, plan splitReplacementPlan) error {
	for _, transferID := range plan.removedTransferIDs {
		if err := s.ensureCounterpartNotReconciled(transferID); err != nil {
			return err
		}
	}
	for _, change := range plan.retainedChanged {
		if err := s.ensureRetainedCounterpartMutable(change.transferID, change.amountChanged); err != nil {
			return err
		}
	}
	for _, split := range plan.addedSplits {
		if _, err := s.ensureTransferTargetRoutable(split.TransferAccountID.ID); err != nil {
			return err
		}
	}
	return s.ensureLineCurrencies(parentAcctID, plan.addedSplits)
}
