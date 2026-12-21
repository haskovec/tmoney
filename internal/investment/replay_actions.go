package investment

import (
	"fmt"

	"github.com/alpacahq/alpacadecimal"
	"github.com/haskovec/tmoney/internal/types"
)

// Replaying the average-cost position of a security with a merger or a
// spin-off (HIGH-51).
//
// An account that does not track lots keeps one average-cost position for
// each security. A removal takes its shares at the average cost, so the order
// of the rows changes the position, and tmoney rebuilds the position from the
// ledger, in the ledger order (replayPosition). It used to do so only when the
// corporate actions of the security were all splits. A merger or a spin-off
// changed the stored position outside the ledger, so tmoney changed that
// position in steps, in the order the rows were entered, and a row placed
// before a later row gave the wrong average cost.
//
// Since HIGH-17 a merger and a spin-off apply to the shares held on their
// date, so a replay gives them as it gives a split: on their date, after the
// rows of that date (replayEvent).
//
//   - A spin-off of the security keeps the parent's part of the cost per
//     share of the position, rounded as the spin-off rounds it (planSpinOff).
//   - A merger of the security ends the position: it exchanged every share
//     for the target.
//   - The shares that a merger or a spin-off gave the account, of its target
//     or of its new security, are its exchange rows, and the fraction that a
//     spin-off sold for cash is its cash-in-lieu sale. The replay reads them
//     from the ledger as a buy and a sale.
//
// A merger or a spin-off recorded before HIGH-17 changed each position that
// was there when it ran, whatever its date, and a row dated on or before one
// could be entered after it until HIGH-50. A replay cannot give such an
// action what it did: the shares of the new security, or of the target, would
// not be the ones for the shares that the replay holds on the date, and a
// merged source would get back the shares of a row dated after the merger.
// So a position is replayed only when its ledger agrees with each merger and
// spin-off of its security (actionsMatchLedger). Otherwise tmoney keeps
// changing the stored position in steps, as before.

// replayEvent is a corporate action of a security that a replay of an
// average-cost position applies on its date, after the rows of that date: a
// split, a spin-off of the security, or a merger of it. Two on one date are
// applied in the order they ran, which is the order ListBySecurity gives.
type replayEvent struct {
	Date   types.Date
	action *CorporateAction
	apply  func(pos *Position)
}

// replayEventsFor returns the replay events of securityID among actions, its
// corporate actions as ListBySecurity gives them. An action into the security
// (a merger into it, or a spin-off of it) is no event: its rows are in the
// ledger.
func replayEventsFor(actions []*CorporateAction, securityID types.ID) ([]replayEvent, error) {
	var events []replayEvent
	for _, ca := range actions {
		if ca.SecurityID != securityID {
			continue
		}
		var apply func(*Position)
		switch {
		case isSplitAction(ca.ActionType):
			params, err := ParseSplitParams(ca.Parameters)
			if err != nil {
				return nil, fmt.Errorf("failed to parse split params for action %s: %w", ca.ID, err)
			}
			// The ratio that splitEventsFor gives the other replays.
			ratio := alpacadecimal.NewFromFloat(params.Ratio())
			apply = func(pos *Position) { applySplitToPosition(pos, ratio) }
		case ca.ActionType == ActionTypeSpinOff:
			params, err := ParseSpinOffParams(ca.Parameters)
			if err != nil {
				return nil, fmt.Errorf("failed to parse spin-off params for action %s: %w", ca.ID, err)
			}
			parentAllocPct, _ := params.ratios()
			apply = func(pos *Position) { applySpinOffToPosition(pos, parentAllocPct) }
		case ca.ActionType == ActionTypeMerger:
			apply = func(pos *Position) {
				pos.Shares = types.ZeroQuantity
				pos.AverageCostPerShare = types.ZeroMoney
			}
		default:
			continue
		}
		events = append(events, replayEvent{Date: ca.ActionDate, action: ca, apply: apply})
	}
	return events, nil
}

// applySpinOffToPosition gives a position the spin-off of its security: it
// keeps parentAllocPct of its cost per share. The spin-off takes the stored
// average, which keeps types.PerSharePlaces, times parentAllocPct, to the same
// places (planSpinOff), so the replay rounds the same way. A spin-off that ran
// before migration 046 rounded to 4 places; its replay now gives the parent
// an average that differs from that by less than half a unit in the 4th place.
func applySpinOffToPosition(pos *Position, parentAllocPct alpacadecimal.Decimal) {
	if !pos.Shares.IsPositive() {
		return
	}
	avg := pos.AverageCostPerShare.Decimal().Round(types.PerSharePlaces)
	pos.AverageCostPerShare = types.NewMoneyFromDecimal(avg.Mul(parentAllocPct).Round(types.PerSharePlaces))
}

// applyDueEvents applies every event dated before the next row's date, and
// returns the advanced index. A row on an event's date comes before it.
func applyDueEvents(pos *Position, events []replayEvent, ei int, nextTxnDate types.Date) int {
	for ei < len(events) && events[ei].Date.Time().Before(nextTxnDate.Time()) {
		events[ei].apply(pos)
		ei++
	}
	return ei
}

// isActionEvent reports whether the event is a merger or a spin-off.
func (e replayEvent) isActionEvent() bool {
	return !isSplitAction(e.action.ActionType)
}

// actionsMatchLedger reports whether a replay of the account's rows of the
// security gives each merger and spin-off of the security what it did when
// it ran. actions are the corporate actions of the security (ListBySecurity),
// and events are their replay events.
//
// Such an action changed the account (gaveSharesTo: it wrote an exchange row
// of its target or new security into it) when the account held shares of the
// security when it ran. The replay gives it to the account when the account
// holds shares on its date. These must agree. When the action changed the
// account, the shares that it changed must also be the ones held on its date:
// each row of the security in the account dated on or before the action must
// have been there when it ran, and each row dated after it must have come
// later. An action that did not change the account, where the account holds
// no shares on its date, has nothing to give the replay.
func (s *Service) actionsMatchLedger(accountID, securityID types.ID, actions []*CorporateAction, events []replayEvent) (bool, error) {
	hasAction := false
	for _, e := range events {
		hasAction = hasAction || e.isActionEvent()
	}
	if !hasAction {
		return true, nil
	}
	secID := securityID
	rows, err := s.repo.ListByAccount(accountID, TransactionFilter{SecurityID: &secID})
	if err != nil {
		return false, fmt.Errorf("failed to list the rows of the security: %w", err)
	}
	sortLedger(rows)
	held := heldBeforeActions(rows, events)
	for _, e := range events {
		if !e.isActionEvent() {
			continue
		}
		ca := e.action
		targetActions, err := s.corporateActionRepo.ListBySecurity(ca.TargetSecurityID.ID)
		if err != nil {
			return false, fmt.Errorf("failed to list corporate actions: %w", err)
		}
		changed, err := s.gaveSharesTo(ca, targetActions, accountID)
		if err != nil {
			return false, err
		}
		if changed != held[ca.ID] {
			return false, nil
		}
		if !changed {
			continue
		}
		for _, t := range rows {
			if !t.movesShares() {
				continue
			}
			onOrBefore := !t.Date.Time().After(ca.ActionDate.Time())
			wasThere := t.CreatedAt.Time().Before(ca.CreatedAt.Time())
			if onOrBefore != wasThere {
				return false, nil
			}
		}
	}
	return true, nil
}

// heldBeforeActions counts the shares of rows, in the ledger order, with the
// events, as a replay does, and reports for each merger and spin-off whether
// the account held shares just before it. It counts no cost, and it does not
// stop at a row that removes more shares than are held.
func heldBeforeActions(rows []*Transaction, events []replayEvent) map[types.ID]bool {
	held := make(map[types.ID]bool)
	pos := Position{Shares: types.ZeroQuantity, AverageCostPerShare: types.ZeroMoney}
	ei := 0
	due := func(date *types.Date) {
		for ei < len(events) && (date == nil || events[ei].Date.Time().Before(date.Time())) {
			if events[ei].isActionEvent() {
				held[events[ei].action.ID] = pos.Shares.IsPositive()
			}
			events[ei].apply(&pos)
			ei++
		}
	}
	for _, t := range rows {
		due(&t.Date)
		if !t.Shares.Valid {
			continue
		}
		switch {
		case t.removesShares():
			pos.Shares = pos.Shares.Sub(t.Shares.Quantity)
		case t.addsShares():
			pos.Shares = pos.Shares.Add(t.Shares.Quantity)
		}
	}
	due(nil)
	return held
}
