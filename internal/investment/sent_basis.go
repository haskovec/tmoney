package investment

import (
	"fmt"
	"slices"
	"strings"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/types"
)

// The cost basis that a share transfer carries (HIGH-46).
//
// A share transfer from an account that does not track lots stores the basis
// of its shares on both legs when it is written: the average cost at its place
// in the ledger, at 4 places, × the shares. The account that receives the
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
// A leg whose basis was not the replay's before the write is left as it is. A
// transfer made while the account tracked lots carries the cost of its lots,
// and a transfer written before this fix can carry a stale average. The write
// did not make either of them, so it does not rewrite them.
//
// A move that cannot be carried is refused with a SentBasisMoveError, and the
// write rolls back with it: the receiving account is closed, the lot the
// shares opened had a corporate action, or the moves go round in a circle.

// maxSentBasisMoves limits the legs that one write moves. Shares sent back
// and forth on one date make each basis depend on the other, so the moves
// would not end.
const maxSentBasisMoves = 256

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
// share, at 4 places, at which a replay of its account takes the shares out.
type sentLeg struct {
	txn *Transaction
	cps types.Money
}

// basis is the cost basis the leg carries at cps.
func (l sentLeg) basis() types.Money {
	return transferBasis(l.cps, l.txn.Shares.Quantity)
}

// transferBasis is cps × shares at 4 places, which is what TransferShares
// stores on the legs: the store rounds half away from zero, as Round does.
func transferBasis(cps types.Money, shares types.Quantity) types.Money {
	return types.NewMoneyFromDecimal(cps.Mul(shares.Decimal()).Decimal().Round(4))
}

// replayedSentLegs replays the account's ledger for the security and returns
// its sending legs in ledger order. It returns none for an account that
// tracks lots, whose legs carry the cost of their lots, and for a position
// that no replay rebuilds.
func (s *Service) replayedSentLegs(accountID, securityID types.ID) ([]sentLeg, error) {
	acct, err := s.getInvestmentAccount(accountID)
	if err != nil {
		return nil, err
	}
	if acct.TrackLots {
		return nil, nil
	}
	splits, ok, err := s.replayGate(acct, securityID)
	if err != nil || !ok {
		return nil, err
	}
	secID := securityID
	txns, err := s.repo.ListByAccount(accountID, TransactionFilter{SecurityID: &secID})
	if err != nil {
		return nil, err
	}
	sortLedger(txns)
	var legs []sentLeg
	if _, err := s.replayPositionWatching(accountID, securityID, txns, splits, func(t *Transaction, avg types.Money) {
		legs = append(legs, sentLeg{txn: t, cps: types.NewMoneyFromDecimal(avg.Decimal().Round(4))})
	}); err != nil {
		return nil, err
	}
	return legs, nil
}

// carriedLeg is a sending leg that carried the basis a replay gave it, and
// the average cost per share it carried.
type carriedLeg struct {
	pair [2]types.ID
	cps  types.Money
}

// carriedLegs returns, by ID, the sending legs of the (account, security)
// pairs whose stored basis is the one a replay gives them.
func (s *Service) carriedLegs(pairs ...[2]types.ID) (map[types.ID]carriedLeg, error) {
	carried := make(map[types.ID]carriedLeg)
	seen := make(map[[2]types.ID]bool, len(pairs))
	for _, p := range pairs {
		if seen[p] {
			continue
		}
		seen[p] = true
		legs, err := s.replayedSentLegs(p[0], p[1])
		if err != nil {
			return nil, fmt.Errorf("failed to replay the share transfers of account %s: %w", p[0], err)
		}
		for _, l := range legs {
			if l.txn.TotalAmount.Neg().Equal(l.basis()) {
				carried[l.txn.ID] = carriedLeg{pair: p, cps: l.cps}
			}
		}
	}
	return carried, nil
}

// keepSentBases runs change, a write to the share rows of the (account,
// security) pairs, on a bound service, and then moves the basis of each
// sending leg that carried the replay's average before the write to the
// average it has after. A keepSentBases inside change runs change alone: the
// outer one compares the ledger from before the whole write.
func (s *Service) keepSentBases(pairs [][2]types.ID, change func() error) error {
	if s.tx == nil {
		return fmt.Errorf("keepSentBases: the service is not bound to a transaction")
	}
	if s.keepingSentBases {
		return change()
	}
	s.keepingSentBases = true
	defer func() { s.keepingSentBases = false }()

	carried, err := s.carriedLegs(pairs...)
	if err != nil {
		return err
	}
	if err := change(); err != nil {
		return err
	}
	run := &sentBasisRun{s: s}
	return run.moveCarried(carried)
}

// sentBasisRun is one keepSentBases pass. It counts the legs it moves.
type sentBasisRun struct {
	s     *Service
	moves int
}

// count refuses the move when the run has moved more legs than any ledger
// without a circle needs.
func (r *sentBasisRun) count(refuse func(string) error) error {
	r.moves++
	if r.moves > maxSentBasisMoves {
		return refuse("the share transfers move it back and forth without end")
	}
	return nil
}

// moveCarried replays each pair of the carried legs and moves every carried
// leg whose average is not the one it carried. A move can come back to the
// pair through other accounts, so the pair is replayed again after each one.
func (r *sentBasisRun) moveCarried(carried map[types.ID]carriedLeg) error {
	var pairs [][2]types.ID
	for _, c := range carried {
		if !slices.Contains(pairs, c.pair) {
			pairs = append(pairs, c.pair)
		}
	}
	slices.SortFunc(pairs, func(a, b [2]types.ID) int {
		if c := strings.Compare(a[0].String(), b[0].String()); c != 0 {
			return c
		}
		return strings.Compare(a[1].String(), b[1].String())
	})
	for _, p := range pairs {
		for {
			legs, err := r.s.replayedSentLegs(p[0], p[1])
			if err != nil {
				return fmt.Errorf("failed to replay the share transfers of account %s: %w", p[0], err)
			}
			i := slices.IndexFunc(legs, func(l sentLeg) bool {
				c, ok := carried[l.txn.ID]
				return ok && !c.cps.Equal(l.cps)
			})
			if i < 0 {
				break
			}
			l := legs[i]
			if err := r.moveLeg(l, carried[l.txn.ID].cps); err != nil {
				return err
			}
			carried[l.txn.ID] = carriedLeg{pair: p, cps: l.cps}
		}
	}
	return nil
}

// moveLeg gives the sending leg l the basis its replayed average gives, where
// it carried oldCPS, and moves the account that received the shares with it.
func (r *sentBasisRun) moveLeg(l sentLeg, oldCPS types.Money) error {
	s := r.s
	dst, err := s.shareTransferCounterpart(l.txn)
	if err != nil {
		return err
	}
	dstAcct, err := s.getInvestmentAccount(dst.AccountID)
	if err != nil {
		return err
	}
	refuse := func(reason string) error {
		return &SentBasisMoveError{Date: l.txn.Date, Shares: l.txn.Shares.Quantity, AccountName: dstAcct.Name, Reason: reason}
	}
	if err := r.count(refuse); err != nil {
		return err
	}
	return r.moveTransfer(l.txn, dst, dstAcct, l.basis(), l.cps.Sub(oldCPS), nil, types.ZeroQuantity, refuse)
}

// moveTransfer writes basis on both legs of a share transfer and moves the
// receiving account with it. Each share it received moves by delta. For a
// transfer from an account that tracks lots, lotOf is the lot whose shares
// move and lotShares the shares it sent of that lot; for one from an account
// that does not, lotOf is nil.
func (r *sentBasisRun) moveTransfer(src, dst *Transaction, dstAcct *account.Account, basis, delta types.Money, lotOf *Lot, lotShares types.Quantity, refuse func(string) error) error {
	s := r.s
	if dstAcct.IsClosed() {
		return refuse("that account is closed")
	}
	if !basis.IsPositive() {
		// The sign of a leg's basis is the only record of its direction.
		return refuse("the new basis is $0 at 4 places")
	}
	securityID := src.SecurityID.ID
	pair := [2]types.ID{dstAcct.ID, securityID}

	if !dstAcct.TrackLots {
		carried, err := s.carriedLegs(pair)
		if err != nil {
			return err
		}
		if err := r.writeLegs(src, dst, basis); err != nil {
			return err
		}
		if _, err := s.replayToPosition(dstAcct, securityID); err != nil {
			return err
		}
		return r.moveCarried(carried)
	}

	lot, err := r.openedLot(dst, lotOf, lotShares, refuse)
	if err != nil {
		return err
	}
	if err := r.writeLegs(src, dst, basis); err != nil {
		return err
	}
	if err := r.moveLot(lot, delta, dstAcct, refuse); err != nil {
		return err
	}
	// A lot-tracking account keeps a position too, which a replay builds from
	// the basis of the receiving leg.
	_, err = s.replayToPosition(dstAcct, securityID)
	return err
}

// openedLot returns the lot that the receiving leg dst opened with the shares
// that move. A transfer from an account that does not track lots opens one
// lot. One from an account that tracks lots opens a lot for each source lot it
// sent, with that lot's purchase date and cost and the shares it sent of it:
// lotOf and lotShares.
func (r *sentBasisRun) openedLot(dst *Transaction, lotOf *Lot, lotShares types.Quantity, refuse func(string) error) (*Lot, error) {
	lots, err := r.s.lotRepo.ListBySourceTransaction(dst.ID)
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
func (r *sentBasisRun) writeLegs(src, dst *Transaction, basis types.Money) error {
	if err := r.s.repo.UpdateTotalAmount(src.ID, basis.Neg()); err != nil {
		return fmt.Errorf("failed to write the basis of share transfer %s: %w", src.TransferID.ID, err)
	}
	if err := r.s.repo.UpdateTotalAmount(dst.ID, basis); err != nil {
		return fmt.Errorf("failed to write the basis of share transfer %s: %w", dst.TransferID.ID, err)
	}
	return nil
}

// moveLot moves the cost per share of a lot, and of each junction that took
// shares from it, by delta. A share transfer that sent shares of the lot on
// carries their cost, so it moves too.
func (r *sentBasisRun) moveLot(lot *Lot, delta types.Money, acct *account.Account, refuse func(string) error) error {
	s := r.s
	// A split, a spin-off or a merger on or after the day the lot opened
	// changed its shares or its cost, or the cost on its junctions, by rules
	// that a move by delta does not follow.
	actions, err := s.corporateActionRepo.ListBySecurity(lot.SecurityID)
	if err != nil {
		return err
	}
	for _, ca := range actions {
		if !ca.ActionDate.Time().Before(lot.PurchaseDate.Time()) {
			return refuse(fmt.Sprintf("a %s of the security on %s changed the lot that the shares opened in %q", ca.ActionType, ca.ActionDate, acct.Name))
		}
	}
	cost := lot.CostPerShare.Add(delta)
	if !cost.IsPositive() {
		return refuse(fmt.Sprintf("the lot the shares opened in %q would cost $0 or less a share", acct.Name))
	}
	if err := s.lotRepo.UpdateCostPerShare(lot.ID, cost); err != nil {
		return err
	}

	junctions, err := s.transactionLotRepo.ListByLot(lot.ID)
	if err != nil {
		return err
	}
	for _, j := range junctions {
		if j.CostPerShare.Valid {
			if err := s.transactionLotRepo.UpdateCostPerShare(j.ID, j.CostPerShare.Money.Add(delta)); err != nil {
				return err
			}
		}
		taken, err := s.repo.GetByID(j.TransactionID)
		if err != nil {
			return fmt.Errorf("failed to read the row that took shares from lot %s: %w", lot.ID, err)
		}
		if !taken.IsShareTransferSource() {
			continue // a sale keeps no basis of its own: its gain reads the junction
		}
		if err := r.moveOnward(taken, j, lot, delta); err != nil {
			return err
		}
	}
	return nil
}

// moveOnward moves a share transfer that sent j.Shares of lot on from an
// account that tracks lots. lot has the cost it had before the move.
func (r *sentBasisRun) moveOnward(src *Transaction, j *TransactionLot, lot *Lot, delta types.Money) error {
	s := r.s
	dst, err := s.shareTransferCounterpart(src)
	if err != nil {
		return err
	}
	dstAcct, err := s.getInvestmentAccount(dst.AccountID)
	if err != nil {
		return err
	}
	refuse := func(reason string) error {
		return &SentBasisMoveError{Date: src.Date, Shares: j.Shares, AccountName: dstAcct.Name, Reason: reason}
	}
	if err := r.count(refuse); err != nil {
		return err
	}
	moved := delta.Mul(j.Shares.Decimal())
	basis := types.NewMoneyFromDecimal(src.TotalAmount.Neg().Add(moved).Decimal().Round(4))
	return r.moveTransfer(src, dst, dstAcct, basis, delta, lot, j.Shares, refuse)
}
