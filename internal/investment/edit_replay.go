package investment

import (
	"context"
	"fmt"
	"slices"

	"github.com/haskovec/tmoney/internal/types"
)

// The replay of an edited purchase in an account that tracks lots (ARCH-04).
//
// An account that does not track lots replays its ledger after an edit, so the
// rows after an edited buy get the new average. In an account that tracks
// lots, an edit used to delete the lot of the old buy and open a new one, so
// it was refused when a later row had taken shares from the old lot, also when
// the edit changed only the memo.
//
// The junctions of a lot are the only record of the rows that took shares from
// it: a replay of the ledger alone would have to choose the lots again, and
// lose the lots that the user chose. So the lot keeps its ID and its
// junctions, and the edit gives it what the new row bought. The later rows
// then take the same shares again: the lot holds what is left, and each
// junction gets the new cost. A share transfer that sent shares of the lot on
// sends them at the new cost and purchase date (moveLot). An edit of a share
// transfer keeps the lots that it opened in the receiving account in the same
// way.
//
// The edit is refused when that would not give the ledger of the new row: the
// lot has fewer shares than the later rows took, a later row is now dated
// before it, or a corporate action changed the costs by rules that a move does
// not follow.

// buysShares reports whether a row of the type opens one lot with the shares
// that it bought.
func buysShares(t TransactionType) bool {
	return t == TransactionTypeBuy || t == TransactionTypeReinvestDividend
}

// lotsToReplayOnto gives the lots that old opened, in the units of today, for
// an edit that keeps them. It refuses a row that a spin-off or a merger applies
// to, as the reversal of the row does, and gives a closed lot the splits that
// ran while it was closed, because the edit can open it again.
func (s *Service) lotsToReplayOnto(ctx context.Context, old *Transaction) ([]*Lot, error) {
	if err := s.refuseLotRowBeforeAction(ctx, old); err != nil {
		return nil, err
	}
	lots, err := s.lotRepo.ListBySourceTransaction(ctx, old.ID)
	if err != nil {
		return nil, err
	}
	for i, lot := range lots {
		if !lot.Closed {
			continue
		}
		if _, err := s.catchUpClosedLot(ctx, lot, old); err != nil {
			return nil, err
		}
		if lots[i], err = s.lotRepo.GetByID(ctx, lot.ID); err != nil {
			return nil, err
		}
	}
	return lots, nil
}

// replayOntoLots gives the lots that the old row of an edit opened (kept) what
// the lots that row opened in their place have (replayOntoLot). Only a share
// transfer between two accounts that track lots opens more than one. A lot of
// it then goes on as the one new lot with its purchase date and cost, which is
// the one from the same lot of the sending account. A lot that the new row
// does not open any more is deleted, and refused when a later row took shares
// from it.
func (s *Service) replayOntoLots(ctx context.Context, kept []*Lot, row *Transaction) error {
	opened, err := s.lotRepo.ListBySourceTransaction(ctx, row.ID)
	if err != nil {
		return err
	}
	if len(kept) == 1 && len(opened) == 1 {
		return s.replayOntoLot(ctx, kept[0], opened[0], row)
	}
	same := func(lot *Lot) func(*Lot) bool {
		return func(l *Lot) bool {
			return l.PurchaseDate.Time().Equal(lot.PurchaseDate.Time()) && l.CostPerShare.Equal(lot.CostPerShare)
		}
	}
	for _, lot := range kept {
		junctions, err := s.transactionLotRepo.ListByLot(ctx, lot.ID)
		if err != nil {
			return err
		}
		if len(junctions) == 0 {
			if err := s.lotRepo.Delete(ctx, lot.ID); err != nil {
				return err
			}
			continue // the new lot, if there is one, takes its place
		}
		i := slices.IndexFunc(opened, same(lot))
		if i < 0 {
			return refuseSoldAgainst(lot)
		}
		if slices.ContainsFunc(opened[i+1:], same(lot)) || slices.ContainsFunc(kept, func(l *Lot) bool { return l != lot && same(lot)(l) }) {
			return &LotSoldAgainstError{LotID: lot.ID.String(), Reason: "the row opened another lot with its purchase date and cost, so it is not known which one the later rows took shares from"}
		}
		if err := s.replayOntoLot(ctx, lot, opened[i], row); err != nil {
			return err
		}
	}
	return nil
}

// replayOntoLot gives lot, which the old row of an edit opened, the shares, the
// cost and the purchase date of opened, the lot that row opened in its place,
// and deletes opened. The rows that took shares from lot keep them. It must
// run inside keepSentBases.
func (s *Service) replayOntoLot(ctx context.Context, lot, opened *Lot, row *Transaction) error {
	refuse := func(reason string) error {
		return &LotSoldAgainstError{LotID: lot.ID.String(), Reason: reason}
	}
	junctions, err := s.transactionLotRepo.ListByLot(ctx, lot.ID)
	if err != nil {
		return err
	}
	taken := types.ZeroQuantity
	for _, j := range junctions {
		taken = taken.Add(j.LotShares)
		taker, err := s.repo.GetByID(ctx, j.TransactionID)
		if err != nil {
			return fmt.Errorf("failed to read the row that took shares from lot %s: %w", lot.ID, err)
		}
		if taker.Date.Before(row.Date) {
			return refuse(fmt.Sprintf("a %s took shares from it on %s, so the row cannot move to %s", taker.Type, taker.Date, row.Date))
		}
	}
	if !lot.OriginalShares.Sub(taken).Equal(lot.Shares) {
		return refuse("its shares do not agree with the rows that took shares from it")
	}
	left := opened.OriginalShares.Sub(taken)
	if left.IsNegative() {
		return refuse(fmt.Sprintf("later rows took %s shares from it, so it cannot have only %s", taken, opened.OriginalShares))
	}
	if err := s.lotRepo.Delete(ctx, opened.ID); err != nil {
		return fmt.Errorf("failed to replace the lot of the edited row: %w", err)
	}

	sameDate := opened.PurchaseDate.Time().Equal(lot.PurchaseDate.Time())
	if len(junctions) > 0 && (!sameDate || !opened.CostPerShare.Equal(lot.CostPerShare)) {
		acct, err := s.getInvestmentAccount(ctx, lot.AccountID)
		if err != nil {
			return err
		}
		mv := lotMove{cost: opened.CostPerShare.Sub(lot.CostPerShare)}
		if !sameDate {
			mv.date = &opened.PurchaseDate
		}
		if err := s.sentBases.moveLot(ctx, lot, mv, acct, refuse); err != nil {
			return err
		}
	}

	lot.Shares, lot.OriginalShares, lot.CostPerShare = left, opened.OriginalShares, opened.CostPerShare
	lot.PurchaseDate, lot.SourceTransactionID, lot.Closed = opened.PurchaseDate, row.ID, left.IsZero()
	if err := s.lotRepo.Update(ctx, lot); err != nil {
		return err
	}
	if lot.Closed && len(junctions) > 0 {
		// The lot has every split until now. catchUpClosedLot reads from the
		// newest junction when the lot closed, and an older time would give
		// the lot those splits again.
		return s.transactionLotRepo.UpdateCreatedAt(ctx, junctions[len(junctions)-1].ID, types.Now())
	}
	return nil
}
