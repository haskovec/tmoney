package investment

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/types"
)

// RebuildResult summarises the outcome of a positions+lots rebuild for one account.
type RebuildResult struct {
	AccountID           types.ID
	AccountName         string
	PositionsRecomputed int
	LotsRecomputed      int
	SkippedSecurities   int  // securities left untouched because they participate in a corporate action
	HasCorporateActions bool // true → at least one security was skipped for the above reason
}

// RebuildPositions recomputes what the account holds: investment_positions from
// the transaction history, or, for an account that tracks lots, the
// shares/closed fields of investment_lots from the junction records. An account
// that tracks lots has no positions, and the rebuild deletes any that it finds.
//
// A security that a corporate action changed outside the ledger is skipped
// (HasCorporateActions=true); see rebuildPositionsInTx.
func (s *Service) RebuildPositions(ctx context.Context, accountID types.ID) (*RebuildResult, error) {
	// One account's rebuild is all-or-nothing: the persist loop, orphan-position
	// deletes, and lot updates commit together. runInTx opens its own tx when the
	// service is unbound (the normal case) or joins a caller's if somehow bound.
	var result *RebuildResult
	if err := s.runInTx(ctx, func(b *Service) error {
		var err error
		result, err = b.rebuildPositionsInTx(ctx, accountID)
		return err
	}); err != nil {
		return nil, err
	}
	return result, nil
}

// rebuildPositionsInTx is the tx-bound body of RebuildPositions: it recomputes
// and persists one account's positions/lots on the service's bound repos.
func (s *Service) rebuildPositionsInTx(ctx context.Context, accountID types.ID) (*RebuildResult, error) {
	acct, err := s.getInvestmentAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}

	// A security whose position no replay rebuilds (replayGate) is skipped:
	// a merger or a spin-off changed its position outside the ledger, in a
	// way that the ledger does not show. Every other security is replayed. This
	// is per security rather than all-or-nothing, so a clean security heals
	// even on a database that holds corporate-action history.
	//
	// Read corporate-action state through the service's (bindable) repo, not a
	// freshly built s.db one: inside the rebuild tx a fresh unbound repo would
	// read the pool and miss the transaction's own uncommitted writes.
	involved, err := s.corporateActionRepo.InvolvedSecurityIDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("RebuildPositions: %w", err)
	}

	if acct.TrackLots {
		return s.rebuildLotsInTx(ctx, acct, involved)
	}

	txns, err := s.repo.ListByAccount(ctx, accountID, TransactionFilter{})
	if err != nil {
		return nil, fmt.Errorf("RebuildPositions: %w", err)
	}

	// Group txns by security_id, in ledger order.
	bySecurity := make(map[types.ID][]*Transaction)
	for _, t := range txns {
		if !t.SecurityID.Valid {
			continue
		}
		bySecurity[t.SecurityID.ID] = append(bySecurity[t.SecurityID.ID], t)
	}
	for _, list := range bySecurity {
		sortLedger(list)
	}

	result := &RebuildResult{AccountID: accountID, AccountName: acct.Name}
	for secID, list := range bySecurity {
		var events []replayEvent
		if involved[secID] {
			// A replay gives splits, and mergers and spin-offs whose rows
			// agree with the ledger (replayGate); the others stay as stored.
			var ok bool
			events, ok, err = s.replayGate(ctx, acct, secID)
			if err != nil {
				return nil, fmt.Errorf("RebuildPositions: %w", err)
			}
			if !ok {
				result.SkippedSecurities++
				continue
			}
		}
		pos, err := s.replayPosition(accountID, secID, list, events)
		if err != nil {
			return nil, fmt.Errorf("RebuildPositions: %w", err)
		}
		if err := s.persistRebuiltPosition(ctx, accountID, secID, pos); err != nil {
			return nil, fmt.Errorf("RebuildPositions: %w", err)
		}
		result.PositionsRecomputed++
	}
	result.HasCorporateActions = result.SkippedSecurities > 0

	// Delete any stale position rows that no longer have any transactions.
	// Corporate-action securities are never treated as orphans — their stored
	// positions were set by the action, not the ledger.
	if err := s.deleteOrphanPositions(ctx, accountID, bySecurity, involved); err != nil {
		return nil, fmt.Errorf("RebuildPositions: %w", err)
	}
	return result, nil
}

// rebuildLotsInTx is rebuildPositionsInTx for an account that tracks lots. It
// brings the lots in line with their junction records, and reads no ledger.
// Every security with a corporate action (involved) is skipped, also one with
// only splits.
func (s *Service) rebuildLotsInTx(ctx context.Context, acct *account.Account, involved map[types.ID]bool) (*RebuildResult, error) {
	if err := s.positionRepo.DeleteByAccount(ctx, acct.ID); err != nil {
		return nil, fmt.Errorf("RebuildPositions: %w", err)
	}
	lots, err := s.lotRepo.ListAllByAccount(ctx, acct.ID)
	if err != nil {
		return nil, fmt.Errorf("RebuildPositions: %w", err)
	}
	skipped := make(map[types.ID]bool)
	lots = slices.DeleteFunc(lots, func(l *Lot) bool {
		if involved[l.SecurityID] {
			skipped[l.SecurityID] = true
		}
		return involved[l.SecurityID]
	})
	recomputed, err := s.healLots(ctx, lots)
	if err != nil {
		return nil, fmt.Errorf("RebuildPositions: %w", err)
	}
	return &RebuildResult{
		AccountID:           acct.ID,
		AccountName:         acct.Name,
		LotsRecomputed:      recomputed,
		SkippedSecurities:   len(skipped),
		HasCorporateActions: len(skipped) > 0,
	}, nil
}

// healLots brings the shares and the closed flag of the lots in line with the
// junction records, and returns how many it changed.
func (s *Service) healLots(ctx context.Context, lots []*Lot) (int, error) {
	if len(lots) == 0 {
		return 0, nil
	}
	lotIDs := make([]types.ID, 0, len(lots))
	for _, l := range lots {
		lotIDs = append(lotIDs, l.ID)
	}
	consumed, err := s.transactionLotRepo.SumSharesByLot(ctx, lotIDs)
	if err != nil {
		return 0, err
	}
	changed := 0
	for _, lot := range lots {
		used := consumed[lot.ID]
		newShares := lot.OriginalShares.Sub(used)
		if newShares.IsNegative() {
			return 0, fmt.Errorf("lot %s has more consumed shares (%s) than original (%s)",
				lot.ID, used.String(), lot.OriginalShares.String())
		}
		closed := newShares.IsZero()
		if lot.Shares.Cmp(newShares) == 0 && lot.Closed == closed {
			continue
		}
		if err := s.lotRepo.UpdateSharesAndClosed(ctx, lot.ID, newShares, closed); err != nil {
			return 0, err
		}
		changed++
	}
	return changed, nil
}

// HealAllAccounts runs RebuildPositions for every investment account in the
// database. It is intended to be invoked once when the app opens a database
// so that desynced positions/lots — caused by older binaries or aborted
// edits — are corrected before the user sees them. Healing is
// per-security: securities that participate in a corporate action are left
// untouched, but every other security in the account is recomputed even when
// the database contains corporate-action history.
//
// An account that fails does not stop the others: HealAllAccounts goes on,
// then returns an error that joins every failure and names each account, so
// the caller can show it (app.Services.Prepare does). The count of accounts
// where something was actually recomputed is returned for telemetry/testing.
func (s *Service) HealAllAccounts(ctx context.Context) (int, error) {
	accounts, err := s.accountRepo.List(ctx, false)
	if err != nil {
		return 0, fmt.Errorf("HealAllAccounts: %w", err)
	}
	healed := 0
	var failed []error
	for _, acct := range accounts {
		if !acct.Type.IsInvestmentType() {
			continue
		}
		res, err := s.RebuildPositions(ctx, acct.ID)
		if err != nil {
			// Go on to the other accounts, and report this one: a heal that
			// failed silently left its positions wrong behind a normal view.
			failed = append(failed, fmt.Errorf("account %q: %w", acct.Name, err))
			continue
		}
		if res.PositionsRecomputed > 0 || res.LotsRecomputed > 0 {
			healed++
		}
	}
	return healed, errors.Join(failed...)
}

// syncPositionAndLots recomputes the position for (accountID, securityID), or,
// in an account that tracks lots, the lots of the security whose shares
// disagree with their junction totals. The function is a silent no-op only
// when no replay rebuilds the holding (replayGate): in an account that tracks
// lots, a security with a corporate action, and in one that does not, a
// security whose rows do not agree with a merger or spin-off of it. Securities
// not touched by any corporate action heal normally even on a database that
// contains corporate-action history.
//
// Called at the top of share-bearing service operations so that desynced
// state (e.g. from an older binary or an aborted edit) auto-heals on the
// next user action.
func (s *Service) syncPositionAndLots(ctx context.Context, accountID, securityID types.ID) error {
	acct, err := s.getInvestmentAccount(ctx, accountID)
	if err != nil {
		return fmt.Errorf("syncPositionAndLots: %w", err)
	}

	if !acct.TrackLots {
		if _, err := s.replayToPosition(ctx, acct, securityID); err != nil {
			return fmt.Errorf("syncPositionAndLots: %w", err)
		}
		return nil
	}

	// The lots are the only record of what the account holds. Bring them in
	// line with the junction records.
	_, ok, err := s.replayGate(ctx, acct, securityID)
	if err != nil {
		return fmt.Errorf("syncPositionAndLots: %w", err)
	}
	if !ok {
		return nil
	}
	lots, err := s.lotRepo.ListByAccountAndSecurity(ctx, accountID, securityID, true)
	if err != nil {
		return fmt.Errorf("syncPositionAndLots: %w", err)
	}
	if _, err := s.healLots(ctx, lots); err != nil {
		return fmt.Errorf("syncPositionAndLots: %w", err)
	}
	return nil
}

// resyncAverageCostPositions replays the position of each (account, security)
// pair whose account does not track lots. Average cost depends on the order of
// the rows, so an incremental update after a back-dated change cannot be exact
// once a later row has removed shares; the replay is. A replay that fails — a
// later sell the change leaves short of shares — fails the caller, so a
// tx-bound caller rolls the whole change back.
func (s *Service) resyncAverageCostPositions(ctx context.Context, pairs ...[2]types.ID) error {
	for _, p := range pairs {
		acct, err := s.getInvestmentAccount(ctx, p[0])
		if err != nil {
			return err
		}
		if acct.TrackLots {
			continue
		}
		if _, err := s.replayToPosition(ctx, acct, p[1]); err != nil {
			return err
		}
	}
	return nil
}

// replayKept is replayToPosition for a caller that wrote a change in place of
// the steps on the stored position because replayGate accepted the position
// before the write. A gate that refuses it after the write would leave the
// change out of the stored position, so the change is refused: the caller's
// transaction rolls it back. No change is known to do that: a row or a split
// that would change what a merger or a spin-off applied to is refused before
// any write.
func (s *Service) replayKept(ctx context.Context, acct *account.Account, securityID types.ID) error {
	ok, err := s.replayToPosition(ctx, acct, securityID)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("cannot replay the position of account %q after the change: its rows no longer agree with a merger or spin-off of the security", acct.Name)
	}
	return nil
}

// replayToPosition replays the account's ledger for the security and stores
// the position it gives. It reports false and writes nothing when replayGate
// does: the caller then keeps the stored position. A replay that reaches a row
// short of shares returns a *LedgerShortOfSharesError.
func (s *Service) replayToPosition(ctx context.Context, acct *account.Account, securityID types.ID) (bool, error) {
	pos, ok, err := s.replayedPosition(ctx, acct, securityID, nil)
	if err != nil || !ok {
		return false, err
	}
	return true, s.persistRebuiltPosition(ctx, acct.ID, securityID, pos)
}

// replayGate reports whether a replay can rebuild the account's position in
// the security, and returns the corporate actions that the replay applies
// (replayEvent). It is false for an account that tracks lots when the
// security has any corporate action, and for an average-cost position whose
// ledger does not agree with a merger or a spin-off of the security
// (actionsMatchLedger, replay_actions.go).
func (s *Service) replayGate(ctx context.Context, acct *account.Account, securityID types.ID) ([]replayEvent, bool, error) {
	// Bindable repo, not a fresh s.db one: a tx-bound caller must see its own
	// uncommitted writes.
	involved, err := s.corporateActionRepo.InvolvedSecurityIDs(ctx)
	if err != nil {
		return nil, false, err
	}
	if !involved[securityID] {
		return nil, true, nil
	}
	if acct.TrackLots {
		return nil, false, nil
	}
	actions, err := s.corporateActionRepo.ListBySecurity(ctx, securityID)
	if err != nil {
		return nil, false, fmt.Errorf("failed to list corporate actions: %w", err)
	}
	events, err := replayEventsFor(actions, securityID)
	if err != nil {
		return nil, false, err
	}
	ok, err := s.actionsMatchLedger(ctx, acct.ID, securityID, actions, events)
	if err != nil || !ok {
		return nil, false, err
	}
	return events, true, nil
}

// replayedPosition replays the account's ledger for one security in ledger
// order and returns the position it gives. With a cutoff, only the rows
// before it count, and only the corporate actions that a row on the cutoff's
// date sees first: that is the position a new row placed there leaves from.
//
// ok is false when replayGate is: the caller then keeps the stored position.
func (s *Service) replayedPosition(ctx context.Context, acct *account.Account, securityID types.ID, cutoff *ledgerPlace) (*Position, bool, error) {
	events, ok, err := s.replayGate(ctx, acct, securityID)
	if err != nil || !ok {
		return nil, false, err
	}

	secFilter := securityID
	txns, err := s.repo.ListByAccount(ctx, acct.ID, TransactionFilter{SecurityID: &secFilter})
	if err != nil {
		return nil, false, err
	}
	if cutoff != nil {
		txns = slices.DeleteFunc(txns, func(t *Transaction) bool { return !cutoff.before(t) })
		// applyDueEvents applies an action before a row dated after it; on
		// the action's own date the row comes first.
		due := 0
		for due < len(events) && events[due].Date.Time().Before(cutoff.Date.Time()) {
			due++
		}
		events = events[:due]
	}
	sortLedger(txns)
	pos, err := s.replayPosition(acct.ID, securityID, txns, events)
	if err != nil {
		return nil, false, err
	}
	return pos, true, nil
}

// replayPosition reconstructs an aggregate (account, security) position from
// transactions in ledger order (sortLedger), with the corporate actions of
// the security that replayGate gives. Used by RebuildPositions. The shares of
// the result are the ones that the stored position holds (heldShares).
func (s *Service) replayPosition(accountID, securityID types.ID, txns []*Transaction, events []replayEvent) (*Position, error) {
	return s.replayPositionWatching(accountID, securityID, txns, events, nil)
}

// replayPositionWatching is replayPosition that also calls sent, when it is
// not nil, with each sending leg of a share transfer and the average cost per
// share the leg takes the shares out at.
func (s *Service) replayPositionWatching(accountID, securityID types.ID, txns []*Transaction, events []replayEvent, sent func(t *Transaction, avg types.Money)) (*Position, error) {
	pos := NewPosition(accountID, securityID)
	ei := 0
	for _, t := range txns {
		// Apply each action that precedes this transaction, so shares
		// acquired before a split are scaled and shares acquired after are
		// not, and a spin-off lowers the cost of the shares held on its date.
		ei = applyDueEvents(&pos, events, ei, t.Date)
		if !t.Shares.Valid || t.Shares.Quantity.IsZero() {
			continue
		}
		switch t.Type {
		case TransactionTypeBuy, TransactionTypeReinvestDividend:
			price := types.ZeroMoney
			if t.PricePerShare.Valid {
				price = t.PricePerShare.Money
			}
			if err := pos.AddShares(t.Shares.Quantity, price); err != nil {
				return nil, fmt.Errorf("replayPosition Buy/Reinvest %s: %w", t.ID, err)
			}
		case TransactionTypeExchange:
			// The shares that a merger or a spin-off gave the account, at the
			// cost that it moved to them (Merger and SpinOff set the price).
			if err := pos.AddShares(t.Shares.Quantity, costPerShareOf(t)); err != nil {
				return nil, fmt.Errorf("replayPosition Exchange %s: %w", t.ID, err)
			}
		case TransactionTypeSell, TransactionTypeFeeLiquidation:
			if held := pos.removableShares(); held.Cmp(t.Shares.Quantity) < 0 {
				return nil, shortOfShares(t, held)
			}
			if err := pos.RemoveShares(t.Shares.Quantity); err != nil {
				return nil, fmt.Errorf("replayPosition Sell/FeeLiquidation %s: %w", t.ID, err)
			}
		case TransactionTypeTransferShares:
			if t.TotalAmount.IsNegative() {
				// outgoing transfer (shares leaving)
				if held := pos.removableShares(); held.Cmp(t.Shares.Quantity) < 0 {
					return nil, shortOfShares(t, held)
				}
				if sent != nil {
					sent(t, pos.AverageCostPerShare)
				}
				if err := pos.RemoveShares(t.Shares.Quantity); err != nil {
					return nil, fmt.Errorf("replayPosition TransferShares %s: %w", t.ID, err)
				}
			} else {
				if err := pos.AddShares(t.Shares.Quantity, costPerShareOf(t)); err != nil {
					return nil, fmt.Errorf("replayPosition TransferShares-in %s: %w", t.ID, err)
				}
			}
		default:
			// Dividend/Fee/Deposit/Withdrawal/Interest/TransferCash: no position effect.
		}
	}
	// Apply the actions dated after the last transaction.
	for ; ei < len(events); ei++ {
		events[ei].apply(&pos)
	}
	pos.Shares = pos.heldShares()
	return &pos, nil
}

// costPerShareOf is the cost per share of the shares that a row adds without
// a purchase: its price, or its total over its shares when it keeps no price
// (a transfer-in leg).
func costPerShareOf(t *Transaction) types.Money {
	if t.PricePerShare.Valid {
		return t.PricePerShare.Money
	}
	if t.Shares.Valid && !t.Shares.Quantity.IsZero() {
		return t.TotalAmount.Quo(t.Shares.Quantity.Decimal())
	}
	return types.ZeroMoney
}

// shortOfShares is the error for a replayed row that removes more shares than
// the account holds at it.
func shortOfShares(t *Transaction, held types.Quantity) *LedgerShortOfSharesError {
	return &LedgerShortOfSharesError{
		TxnID:   t.ID.String(),
		Type:    t.Type,
		Date:    t.Date,
		Held:    held,
		Removed: t.Shares.Quantity,
	}
}

// persistRebuiltPosition writes the recomputed position to the position
// repository, deleting any existing zero-share entry. A stored position that
// already holds the replay's shares and average, at the places the columns
// keep, is not written again: CreateOrUpdate deletes the row and inserts a new
// one, so each heal before a change, which commits on its own, rewrote every
// position it replayed, also when the change was then refused.
func (s *Service) persistRebuiltPosition(ctx context.Context, accountID, securityID types.ID, pos *Position) error {
	if pos.Shares.IsZero() {
		if err := s.positionRepo.Delete(ctx, accountID, securityID); err != nil {
			if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
				return err
			}
		}
		return nil
	}
	stored, err := s.positionRepo.GetByAccountAndSecurity(ctx, accountID, securityID)
	if err != nil {
		return err
	}
	if stored.Shares.Decimal().Equal(pos.Shares.Decimal().Round(sharePlaces)) &&
		stored.AverageCostPerShare.Decimal().Equal(pos.AverageCostPerShare.Decimal().Round(types.PerSharePlaces)) {
		return nil
	}
	return s.positionRepo.CreateOrUpdate(ctx, pos)
}

// deleteOrphanPositions removes stored positions that no longer have any
// matching transactions. This cleans up the corruption case where positions
// got desynced by an aborted edit. Securities listed in involved (those in a
// corporate action) are never deleted: an action can have set such a position,
// and one that no replay rebuilds is kept as it is stored.
func (s *Service) deleteOrphanPositions(ctx context.Context, accountID types.ID, hasTxns map[types.ID][]*Transaction, involved map[types.ID]bool) error {
	existing, err := s.positionRepo.ListByAccount(ctx, accountID, false)
	if err != nil {
		return err
	}
	for _, p := range existing {
		if _, ok := hasTxns[p.SecurityID]; ok {
			continue
		}
		if involved[p.SecurityID] {
			continue
		}
		if err := s.positionRepo.Delete(ctx, accountID, p.SecurityID); err != nil {
			if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
				return err
			}
		}
	}
	return nil
}
