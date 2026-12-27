package investment

import (
	"context"
	"errors"
	"fmt"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/types"
)

// The cost basis that a share transfer carries (HIGH-46).
//
// A share transfer from an account that does not track lots stores the basis
// of its shares on both legs when it is written: the average cost at its place
// in the ledger, at types.PerSharePlaces, × the shares, at 4 places. The
// account that receives the
// shares holds that basis from then on. A later change to the sending account
// can move the average at the transfer: a back-dated buy, an edit or a delete
// of a row before it, or a sell that empties the position before a later buy.
// The replay of the sending account then takes the shares out at the new
// average. If the legs kept the old basis, the two accounts would no longer
// hold the basis that was paid.
//
// keepSentBases wraps every write that changes the share rows of an account.
// Before the write, it notes each sending leg whose stored basis is the one a
// replay gives it. After the write, each of those legs gets the basis the
// replay gives it now, and the move goes on to the account that received the
// shares:
//
//   - An account that does not track lots is replayed again, and its own
//     sending legs move in the same way.
//   - An account that tracks lots has one lot that the transfer opened. Its
//     cost per share moves by the same amount, and so does the cost on each
//     junction that took shares from it. A share transfer that sent shares of
//     that lot on moves too, and the move goes on from there.
//
// The legs move one at a time, the first in the ledger order first, and each
// move is complete before the next one starts (sentBasisRun).
//
// A leg whose basis was not the replay's before the write is left as it is. A
// transfer made while the account tracked lots carries the cost of its lots,
// and a transfer written before this fix can carry a stale average. The write
// did not make either of them, so it does not rewrite them.
//
// A move that cannot be carried is refused with a SentBasisMoveError, and the
// write rolls back with it: the receiving account is closed, the lot the
// shares opened had a corporate action, or the moves go round in a circle.

// maxLegMoves limits how many times one write moves the same leg. A leg moves
// once when every leg it depends on is dated before it. Shares sent back and
// forth on one date make each basis depend on the other: each round moves the
// legs by less, but the moves can take too many rounds to settle.
const maxLegMoves = 100

// SentBasisMoveError is returned when a change moves the average cost at which
// an account sent shares in a share transfer, and the new basis cannot be
// carried to the account that received them. The change writes nothing.
type SentBasisMoveError struct {
	Date        types.Date     // the date of the share transfer
	Shares      types.Quantity // the shares it sent
	AccountName string         // the account that received them
	Reason      string
}

func (e *SentBasisMoveError) Error() string {
	return fmt.Sprintf("this change moves the cost basis of the %s shares sent to %q on %s, but %s",
		e.Shares, e.AccountName, e.Date, e.Reason)
}

// sentLeg is the sending leg of a share transfer and the average cost per
// share, at types.PerSharePlaces, at which a replay of its account takes the
// shares out. legacy is that average at the 4 places that a leg written
// before migration 046 was given.
type sentLeg struct {
	txn    *Transaction
	cps    types.Money
	legacy types.Money
}

// basis is the cost basis the leg carries at cps.
func (l sentLeg) basis() types.Money {
	return transferBasis(l.cps, l.txn.Shares.Quantity)
}

// carriesReplay reports whether the leg's stored basis is the one that the
// replay's average gives it. A leg written before migration 046 got the
// average at 4 places, so its basis can be the one that the 4-place average
// gives.
func (l sentLeg) carriesReplay() bool {
	stored := l.txn.TotalAmount.Neg()
	return stored.Equal(l.basis()) || stored.Equal(transferBasis(l.legacy, l.txn.Shares.Quantity))
}

// transferBasis is cps × shares at 4 places (amountPlaces), which is what
// TransferShares stores on the legs: the store rounds half away from zero, as
// Round does.
func transferBasis(cps types.Money, shares types.Quantity) types.Money {
	return types.NewMoneyFromDecimal(cps.Mul(shares.Decimal()).Decimal().Round(amountPlaces))
}

// replayedSentLegs replays the account's ledger for the security and returns
// its sending legs in ledger order. It returns none for an account that
// tracks lots, whose legs carry the cost of their lots, and for a position
// that no replay rebuilds. When the replay fails at a row, it returns the legs
// before that row with the error.
func (s *Service) replayedSentLegs(ctx context.Context, accountID, securityID types.ID) ([]sentLeg, error) {
	acct, err := s.getInvestmentAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if acct.TrackLots {
		return nil, nil
	}
	events, ok, err := s.replayGate(ctx, acct, securityID)
	if err != nil || !ok {
		return nil, err
	}
	secID := securityID
	txns, err := s.repo.ListByAccount(ctx, accountID, TransactionFilter{SecurityID: &secID})
	if err != nil {
		return nil, err
	}
	sortLedger(txns)
	var legs []sentLeg
	if _, err := s.replayPositionWatching(accountID, securityID, txns, events, func(t *Transaction, avg types.Money) {
		legs = append(legs, sentLeg{
			txn:    t,
			cps:    types.NewMoneyFromDecimal(avg.Decimal().Round(types.PerSharePlaces)),
			legacy: types.NewMoneyFromDecimal(avg.Decimal().Round(legacyPerSharePlaces)),
		})
	}); err != nil {
		return legs, err
	}
	return legs, nil
}

// keepSentBases runs change, a write to the share rows of the (account,
// security) pairs, on a bound service, and then moves the basis of each
// sending leg that carried the replay's average before the write to the
// average it has after. A keepSentBases inside change runs change alone: the
// outer one compares the ledger from before the whole write.
func (s *Service) keepSentBases(ctx context.Context, pairs [][2]types.ID, change func() error) error {
	if s.tx == nil {
		return fmt.Errorf("keepSentBases: the service is not bound to a transaction")
	}
	if s.sentBases != nil {
		return change()
	}
	run := &sentBasisRun{
		s:       s,
		carried: make(map[types.ID]types.Money),
		seen:    make(map[types.ID]bool),
		moves:   make(map[types.ID]int),
	}
	s.sentBases = run
	defer func() { s.sentBases = nil }()
	for _, p := range pairs {
		// A ledger that is short of shares does not stop the change here: the
		// change can be what repairs it, as a delete of the sell that took too
		// many. The replays after the change refuse a ledger still short.
		err := run.note(ctx, p)
		if _, short := errors.AsType[*LedgerShortOfSharesError](err); err != nil && !short {
			return err
		}
	}
	if err := change(); err != nil {
		return err
	}
	// A transfer that change wrote carries the average it was written at, and
	// it can move too when shares come back to its account on its own date.
	for _, p := range pairs {
		if err := run.note(ctx, p); err != nil {
			return err
		}
	}
	return run.settle(ctx)
}

// sentBasisRun is one keepSentBases pass. All the moves share its state, so a
// leg that the change reaches from two sides moves by each difference once:
// the lot a leg opened moves by a delta, and a delta counted twice is wrong.
type sentBasisRun struct {
	s *Service
	// carried is the average cost per share that each leg carries now, for
	// the legs that carried the replay's average when note saw them first.
	carried map[types.ID]types.Money
	seen    map[types.ID]bool // the legs that note saw
	pairs   []*sentBasisPair  // the pairs that note read, in that order
	moves   map[types.ID]int  // how many times each leg moved
}

// sentBasisPair is an (account, security) pair of a sentBasisRun. The account
// of a pair that received shares does not track lots.
type sentBasisPair struct {
	key [2]types.ID
	// next is the first leg, in ledger order, whose average is not the one it
	// carries, and nil when there is none. stale means that the rows of the
	// pair changed after next was read.
	next  *sentLeg
	stale bool
	// received means that a moved leg sent shares to the pair, so its stored
	// position is out of date.
	received bool
}

// note reads the pair's sending legs and records the average of each one that
// carries the basis a replay gives it. The first sight of a leg decides: a
// leg that did not carry the replay's average then is never moved, also when
// a later move makes the two agree by chance.
//
// A replay that fails gives an error. When the ledger is short of shares
// (LedgerShortOfSharesError), note still records the legs before the row that
// is short.
func (r *sentBasisRun) note(ctx context.Context, key [2]types.ID) error {
	legs, err := r.s.replayedSentLegs(ctx, key[0], key[1])
	for _, l := range legs {
		if r.seen[l.txn.ID] {
			continue
		}
		r.seen[l.txn.ID] = true
		if l.carriesReplay() {
			r.carried[l.txn.ID] = l.cps
		}
	}
	if r.pair(key) == nil {
		r.pairs = append(r.pairs, &sentBasisPair{key: key, stale: true})
	}
	if err != nil {
		return fmt.Errorf("failed to replay the share transfers of account %s: %w", key[0], err)
	}
	return nil
}

// pair returns the noted pair, and nil when note has not read it.
func (r *sentBasisRun) pair(key [2]types.ID) *sentBasisPair {
	for _, p := range r.pairs {
		if p.key == key {
			return p
		}
	}
	return nil
}

// settle moves the first leg, in the ledger order over all the pairs, whose
// average is not the one it carries, until there is none. It then stores the
// position of each account without lots that received moved shares.
func (r *sentBasisRun) settle(ctx context.Context) error {
	for {
		var first *sentBasisPair
		for _, p := range r.pairs {
			if p.stale {
				if err := r.readNext(ctx, p); err != nil {
					return err
				}
			}
			if p.next != nil && (first == nil || placeOf(p.next.txn).compare(placeOf(first.next.txn)) < 0) {
				first = p
			}
		}
		if first == nil {
			return r.storePositions(ctx)
		}
		l := *first.next
		first.stale = true
		if err := r.moveLeg(ctx, l); err != nil {
			return err
		}
	}
}

// readNext replays the pair and sets its next leg to move.
func (r *sentBasisRun) readNext(ctx context.Context, p *sentBasisPair) error {
	legs, err := r.s.replayedSentLegs(ctx, p.key[0], p.key[1])
	if err != nil {
		return fmt.Errorf("failed to replay the share transfers of account %s: %w", p.key[0], err)
	}
	p.next, p.stale = nil, false
	for _, l := range legs {
		if cps, ok := r.carried[l.txn.ID]; ok && !cps.Equal(l.cps) {
			p.next = &l
			break
		}
	}
	return nil
}

// storePositions replays the position of each pair that received moved shares.
func (r *sentBasisRun) storePositions(ctx context.Context) error {
	for _, p := range r.pairs {
		if !p.received {
			continue
		}
		acct, err := r.s.getInvestmentAccount(ctx, p.key[0])
		if err != nil {
			return err
		}
		ok, err := r.s.replayToPosition(ctx, acct, p.key[1])
		if err != nil {
			return err
		}
		if !ok {
			// The legs moved only because a replay rebuilds the sending
			// account. The receiving account's ledger does not agree with a
			// merger or a spin-off of the security (replayGate), so its
			// stored position cannot take the new basis.
			return fmt.Errorf("cannot replay the position of account %q after the cost basis of the shares sent to it moved", acct.Name)
		}
	}
	return nil
}

// moveLeg gives the sending leg l the basis its replayed average gives, and
// moves the account that received the shares with it.
func (r *sentBasisRun) moveLeg(ctx context.Context, l sentLeg) error {
	s := r.s
	dst, err := s.shareTransferCounterpart(ctx, l.txn)
	if err != nil {
		return err
	}
	dstAcct, err := s.getInvestmentAccount(ctx, dst.AccountID)
	if err != nil {
		return err
	}
	refuse := func(reason string) error {
		return &SentBasisMoveError{Date: l.txn.Date, Shares: l.txn.Shares.Quantity, AccountName: dstAcct.Name, Reason: reason}
	}
	r.moves[l.txn.ID]++
	if r.moves[l.txn.ID] > maxLegMoves {
		return refuse("share transfers on that date send the shares back and forth, and the basis does not settle")
	}
	delta := l.cps.Sub(r.carried[l.txn.ID])
	r.carried[l.txn.ID] = l.cps
	return r.moveTransfer(ctx, l.txn, dst, dstAcct, l.basis(), lotMove{cost: delta}, nil, types.ZeroQuantity, refuse)
}

// moveTransfer writes basis on both legs of a share transfer and moves the
// receiving account with it. Each share it received moves by mv. For a
// transfer from an account that tracks lots, lotOf is the lot whose shares
// move and lotShares the shares it sent of that lot; for one from an account
// that does not, lotOf is nil.
func (r *sentBasisRun) moveTransfer(ctx context.Context, src, dst *Transaction, dstAcct *account.Account, basis types.Money, mv lotMove, lotOf *Lot, lotShares types.Quantity, refuse func(string) error) error {
	if dstAcct.IsClosed() {
		return refuse("that account is closed")
	}
	if !basis.IsPositive() {
		// The sign of a leg's basis is the only record of its direction.
		return refuse("the new basis is $0 at 4 places")
	}
	if !dstAcct.TrackLots {
		// Its own sending legs can move now. Note the averages they carry
		// before the first write to the pair; settle reads it again after.
		key := [2]types.ID{dstAcct.ID, src.SecurityID.ID}
		p := r.pair(key)
		if p == nil {
			if err := r.note(ctx, key); err != nil {
				return err
			}
			p = r.pair(key)
		}
		p.stale, p.received = true, true
		return r.writeLegs(ctx, src, dst, basis)
	}

	// The lots hold the cost of an account that tracks them. Its stored
	// position is a cache that its next heal replays, and nothing reads a cost
	// from it.
	lot, err := r.openedLot(ctx, dst, lotOf, lotShares, refuse)
	if err != nil {
		return err
	}
	if err := r.writeLegs(ctx, src, dst, basis); err != nil {
		return err
	}
	return r.moveLot(ctx, lot, mv, dstAcct, refuse)
}

// openedLot returns the lot that the receiving leg dst opened with the shares
// that move. A transfer from an account that does not track lots opens one
// lot. One from an account that tracks lots opens a lot for each source lot it
// sent, with that lot's purchase date and cost and the shares it sent of it:
// lotOf and lotShares.
func (r *sentBasisRun) openedLot(ctx context.Context, dst *Transaction, lotOf *Lot, lotShares types.Quantity, refuse func(string) error) (*Lot, error) {
	lots, err := r.s.lotRepo.ListBySourceTransaction(ctx, dst.ID)
	if err != nil {
		return nil, err
	}
	if lotOf == nil {
		if len(lots) != 1 {
			return nil, refuse(fmt.Sprintf("the transfer opened %d lots there, not 1", len(lots)))
		}
		return lots[0], nil
	}
	var match []*Lot
	for _, l := range lots {
		if l.PurchaseDate.Time().Equal(lotOf.PurchaseDate.Time()) && l.CostPerShare.Equal(lotOf.CostPerShare) &&
			l.OriginalShares.Cmp(lotShares) == 0 {
			match = append(match, l)
		}
	}
	if len(match) != 1 {
		return nil, refuse(fmt.Sprintf("%d of the lots the transfer opened there have the purchase date, cost and shares of the lot it sent, not 1", len(match)))
	}
	return match[0], nil
}

// writeLegs writes basis on both legs of a share transfer: negative on the
// sending leg, positive on the receiving one.
func (r *sentBasisRun) writeLegs(ctx context.Context, src, dst *Transaction, basis types.Money) error {
	if err := r.s.repo.UpdateTotalAmount(ctx, src.ID, basis.Neg()); err != nil {
		return fmt.Errorf("failed to write the basis of share transfer %s: %w", src.TransferID.ID, err)
	}
	if err := r.s.repo.UpdateTotalAmount(ctx, dst.ID, basis); err != nil {
		return fmt.Errorf("failed to write the basis of share transfer %s: %w", dst.TransferID.ID, err)
	}
	return nil
}

// lotMove is a change of what a lot keeps from the purchase of its shares. The
// shares keep both when a share transfer sends them on to a lot of another
// account.
type lotMove struct {
	cost types.Money // added to the cost per share
	// date is the new purchase date, and nil when it stays. Only an edit of the
	// row that opened a lot moves it (replayOntoLot).
	date *types.Date
}

// moveLot moves a lot by mv, and the cost of each junction that took shares
// from it. A share transfer that sent shares of the lot on carries their cost
// and purchase date, so it moves too.
func (r *sentBasisRun) moveLot(ctx context.Context, lot *Lot, mv lotMove, acct *account.Account, refuse func(string) error) error {
	s := r.s
	// A split, a spin-off or a merger on or after the day the lot opened
	// changed its shares or its cost, or the cost on its junctions, by rules
	// that a move by delta does not follow.
	actions, err := s.corporateActionRepo.ListBySecurity(ctx, lot.SecurityID)
	if err != nil {
		return err
	}
	since := lot.PurchaseDate
	if mv.date != nil && mv.date.Before(since) {
		since = *mv.date
	}
	for _, ca := range actions {
		if onOrAfter(ca, since) {
			return refuse(fmt.Sprintf("a %s of the security on %s changed the lot that the shares opened in %q", ca.ActionType, ca.ActionDate, acct.Name))
		}
	}
	cost := lot.CostPerShare.Add(mv.cost)
	if cost.IsNegative() {
		// A cost of $0 is valid: shares received at no cost. A share transfer
		// that would carry a basis of $0 is refused in moveTransfer.
		return refuse(fmt.Sprintf("the lot the shares opened in %q would cost less than $0 a share", acct.Name))
	}
	if err := s.lotRepo.UpdateCostPerShare(ctx, lot.ID, cost); err != nil {
		return err
	}
	if mv.date != nil {
		if err := s.lotRepo.UpdatePurchaseDate(ctx, lot.ID, *mv.date); err != nil {
			return err
		}
	}

	junctions, err := s.transactionLotRepo.ListByLot(ctx, lot.ID)
	if err != nil {
		return err
	}
	for _, j := range junctions {
		if j.CostPerShare.Valid {
			if err := s.transactionLotRepo.UpdateCostPerShare(ctx, j.ID, j.CostPerShare.Money.Add(mv.cost)); err != nil {
				return err
			}
		}
		taken, err := s.repo.GetByID(ctx, j.TransactionID)
		if err != nil {
			return fmt.Errorf("failed to read the row that took shares from lot %s: %w", lot.ID, err)
		}
		if !taken.IsShareTransferSource() {
			continue // a sale keeps no basis of its own: its gain reads the junction
		}
		if err := r.moveOnward(ctx, taken, j, lot, mv); err != nil {
			return err
		}
	}
	return nil
}

// moveOnward moves a share transfer that sent j.Shares of lot on from an
// account that tracks lots. lot has the cost it had before the move.
func (r *sentBasisRun) moveOnward(ctx context.Context, src *Transaction, j *TransactionLot, lot *Lot, mv lotMove) error {
	s := r.s
	dst, err := s.shareTransferCounterpart(ctx, src)
	if err != nil {
		return err
	}
	dstAcct, err := s.getInvestmentAccount(ctx, dst.AccountID)
	if err != nil {
		return err
	}
	refuse := func(reason string) error {
		return &SentBasisMoveError{Date: src.Date, Shares: j.Shares, AccountName: dstAcct.Name, Reason: reason}
	}
	// The difference of the two rounded costs, not mv.cost × shares: the lot can
	// move more than once, and a rounding each time would add up.
	moved := transferBasis(lot.CostPerShare.Add(mv.cost), j.Shares).Sub(transferBasis(lot.CostPerShare, j.Shares))
	basis := src.TotalAmount.Neg().Add(moved)
	return r.moveTransfer(ctx, src, dst, dstAcct, basis, mv, lot, j.Shares, refuse)
}
