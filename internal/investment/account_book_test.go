package investment

import (
	"context"

	"github.com/haskovec/tmoney/internal/types"
)

// The figures of one account or one security, for the tests: each call opens
// the account's book again, so it sees the rows as they are now.

func (s *ValuationService) testBook(accountID types.ID) (*accountBook, error) {
	acct, err := s.accountRepo.GetByID(context.Background(), accountID)
	if err != nil {
		return nil, err
	}
	return s.openBook(context.Background(), acct)
}

func (s *ValuationService) bookFigure(accountID types.ID, figure func(b *accountBook) types.Money) (types.Money, error) {
	b, err := s.testBook(accountID)
	if err != nil {
		return types.ZeroMoney, err
	}
	return figure(b), nil
}

func (s *ValuationService) sumDividendsForSecurity(accountID, securityID types.ID) (types.Money, error) {
	return s.bookFigure(accountID, func(b *accountBook) types.Money { return b.dividends(securityID) })
}

func (s *ValuationService) sumFeesForSecurity(accountID, securityID types.ID) (types.Money, error) {
	return s.bookFigure(accountID, func(b *accountBook) types.Money { return b.feesOf(securityID) })
}

func (s *ValuationService) totalCostDeployedForSecurity(accountID, securityID types.ID) (types.Money, error) {
	return s.bookFigure(accountID, func(b *accountBook) types.Money { return b.costDeployedIn(securityID) })
}

func (s *ValuationService) sumInterestForAccount(accountID types.ID) (types.Money, error) {
	return s.bookFigure(accountID, (*accountBook).interest)
}

func (s *ValuationService) sumFeesForAccount(accountID types.ID) (types.Money, error) {
	return s.bookFigure(accountID, (*accountBook).fees)
}

func (s *ValuationService) totalCostDeployedForAccount(accountID types.ID) (types.Money, error) {
	return s.bookFigure(accountID, func(b *accountBook) types.Money { return costDeployed(b.txns) })
}

func (s *ValuationService) listEverHeldSecurities(accountID types.ID) ([]types.ID, error) {
	b, err := s.testBook(accountID)
	if err != nil {
		return nil, err
	}
	return b.everHeld(), nil
}

func (s *ValuationService) realizedGainLotTracked(accountID, securityID types.ID) (types.Money, error) {
	b, err := s.testBook(accountID)
	if err != nil {
		return types.ZeroMoney, err
	}
	return b.realizedGainLotTracked(context.Background(), securityID)
}

func (s *ValuationService) realizedGainNonLot(accountID, securityID types.ID) (types.Money, error) {
	b, err := s.testBook(accountID)
	if err != nil {
		return types.ZeroMoney, err
	}
	actions, err := b.actionsOf(context.Background(), securityID)
	if err != nil {
		return types.ZeroMoney, err
	}
	return b.realizedGainNonLot(securityID, actions)
}

// realizedGain takes the lot path when trackLots is true, whatever the account
// has.
func (s *ValuationService) realizedGain(accountID, securityID types.ID, trackLots bool) (types.Money, bool, error) {
	b, err := s.testBook(accountID)
	if err != nil {
		return types.ZeroMoney, false, err
	}
	b.acct.TrackLots = trackLots
	return b.realizedGain(context.Background(), securityID)
}
