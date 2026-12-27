package investment

import (
	"context"
	"fmt"
	"slices"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/types"
)

// accountBook is what a valuation reads of one account: its ledger, the
// corporate actions of its securities and the lots that its sales took from.
// Each is read from the database at most once, and every figure of the
// valuation comes from it. The figures of a security used to read the ledger
// again for each security, four or five times each, so an account with 30
// securities was read more than 150 times. One read also gives all figures one
// state of the ledger.
type accountBook struct {
	svc  *ValuationService
	acct *account.Account

	// txns is the ledger as Repository.ListByAccount gives it, newest first.
	// Do not sort it in place: bySecurity and other figures share its rows.
	txns       []*Transaction
	bySecurity map[types.ID][]*Transaction

	actions   map[types.ID][]*CorporateAction // see actionsOf
	junctions map[types.ID][]*TransactionLot  // see lotsTakenBy
}

// openBook reads the ledger of the account.
func (s *ValuationService) openBook(ctx context.Context, acct *account.Account) (*accountBook, error) {
	txns, err := s.repo.ListByAccount(ctx, acct.ID, TransactionFilter{})
	if err != nil {
		return nil, fmt.Errorf("failed to list transactions: %w", err)
	}
	b := &accountBook{
		svc:        s,
		acct:       acct,
		txns:       txns,
		bySecurity: make(map[types.ID][]*Transaction),
	}
	for _, t := range txns {
		if t.SecurityID.Valid {
			b.bySecurity[t.SecurityID.ID] = append(b.bySecurity[t.SecurityID.ID], t)
		}
	}
	return b, nil
}

// actionsOf returns the corporate actions that a security is part of, as the
// affected security or as the target, oldest first: the answer of
// CorporateActionRepository.ListBySecurity.
func (b *accountBook) actionsOf(ctx context.Context, securityID types.ID) ([]*CorporateAction, error) {
	if b.actions == nil {
		all, err := b.svc.corporateActionRepo.ListAll(ctx)
		if err != nil {
			return nil, err
		}
		b.actions = make(map[types.ID][]*CorporateAction)
		for _, ca := range slices.Backward(all) { // ListAll gives the newest first
			b.actions[ca.SecurityID] = append(b.actions[ca.SecurityID], ca)
			if ca.TargetSecurityID.Valid && ca.TargetSecurityID.ID != ca.SecurityID {
				b.actions[ca.TargetSecurityID.ID] = append(b.actions[ca.TargetSecurityID.ID], ca)
			}
		}
	}
	return b.actions[securityID], nil
}

// lotsTakenBy returns the lot junctions of one row of the ledger.
func (b *accountBook) lotsTakenBy(ctx context.Context, txnID types.ID) ([]*TransactionLot, error) {
	if b.junctions == nil {
		all, err := b.svc.transactionLotRepo.ListByAccount(ctx, b.acct.ID)
		if err != nil {
			return nil, err
		}
		b.junctions = make(map[types.ID][]*TransactionLot)
		for _, j := range all {
			b.junctions[j.TransactionID] = append(b.junctions[j.TransactionID], j)
		}
	}
	return b.junctions[txnID], nil
}

// latestPrices returns the most recent price of each security on or before
// asOf. A security with no price by then has a quote that is not ok, as
// latestPrice gives it.
func (b *accountBook) latestPrices(ctx context.Context, securityIDs []types.ID, asOf types.Date) (map[types.ID]priceQuote, error) {
	prices, err := b.svc.priceRepo.GetCurrentPrices(ctx, securityIDs, asOf)
	if err != nil {
		return nil, fmt.Errorf("failed to get the prices of the holdings: %w", err)
	}
	quotes := make(map[types.ID]priceQuote, len(securityIDs))
	for _, id := range securityIDs {
		quotes[id] = quoteOf(prices[id])
	}
	return quotes, nil
}

// quoteOf is the quote of a stored price, or of none when p is nil.
func quoteOf(p *price.Price) priceQuote {
	if p == nil {
		return priceQuote{price: types.ZeroMoney}
	}
	return priceQuote{price: p.Price, date: p.Date, ok: true}
}
