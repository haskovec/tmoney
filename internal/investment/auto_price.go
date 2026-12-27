package investment

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/types"
)

// Automatic price rows.
//
// A trade at a price the price history does not have implies a quote, so one is
// created alongside the transaction and removed again when that transaction is
// edited away or deleted — but only when nothing else still depends on it.

// autoCreatePrice creates a price record with source=transaction for the given security+date.
// If a manual or import price already exists for that date, it does NOT overwrite it.
//
// It runs inside the trade's transaction. DuckDB discards the whole
// transaction when one statement fails, so this step cannot be best-effort: it
// returns every error. The price gets the splits dated on or after the trade
// that already ran (priceAcrossSplits). One that rounds to $0 at the places
// that security_prices keeps (types.PerSharePlaces) is skipped, because CHECK (price > 0) refuses it,
// and a trade at a fraction of a cent per share is still a valid trade.
func (s *Service) autoCreatePrice(ctx context.Context, securityID types.ID, date types.Date, pricePerShare types.Money) error {
	stored, err := priceAcrossSplits(ctx, s.corporateActionRepo, securityID, date, pricePerShare)
	if err != nil {
		return err
	}
	if !stored.IsPositivePerShare() {
		return nil
	}

	// Check if a price already exists for this security+date
	existing, err := s.priceRepo.GetBySecurityAndDate(ctx, securityID, date)
	if err == nil && existing != nil {
		// Price already exists — do not overwrite
		return nil
	}
	if _, notFound := errors.AsType[*dberrors.NotFoundError](err); err != nil && !notFound {
		return fmt.Errorf("failed to read the price on %s: %w", date, err)
	}

	p := price.NewPrice(securityID, date, stored, price.SourceTransaction)
	if err := s.priceRepo.Create(ctx, p); err != nil {
		return fmt.Errorf("failed to save the price from the trade: %w", err)
	}
	return nil
}

// cleanupAutoPriceOf reconciles the price that txn can have created, after a
// delete removed txn or an edit replaced it. Only a buy or a sell creates one
// (CreatesAutoPrice), so a change of any other row leaves the prices alone.
func (s *Service) cleanupAutoPriceOf(ctx context.Context, txn *Transaction) error {
	if !txn.SecurityID.Valid || !txn.Type.CreatesAutoPrice() {
		return nil
	}
	return s.cleanupAutoPrice(ctx, txn.SecurityID.ID, txn.Date)
}

// cleanupAutoPrice reconciles the auto-created (source=transaction) price row
// at (securityID, date) after a price-generating transaction has been moved
// off that date or deleted. Auto prices are keyed per (security, date) and are
// shared by every priced transaction that lands there, so this is careful:
//
//   - If no price-generating transaction remains on that date, the row is an
//     orphan and is removed. (This prevents the classic "fixed a buy's year
//     from 0018 to 2018 but the 0018 price row stayed behind" bug, which
//     stretched the price chart across ~2000 years.) A transaction whose
//     price rounds to $0 at types.PerSharePlaces does not count: it cannot
//     seed a price.
//   - If one or more remain — e.g. two same-day lots and only one was edited or
//     deleted — the row is kept and re-pointed to a surviving transaction's
//     price, so the stored daily price always reflects a transaction that
//     actually exists on that date. A split dated on or after the date divided
//     the stored price, so it divides the transaction's price too
//     (splitsOver).
//
// Manual, import, and API prices are never touched, and neither is the price
// that a spin-off wrote for its new security: no row in the ledger can write
// that one again. It runs inside the caller's transaction and returns every
// repo error: a failed statement discards the whole transaction, so the caller
// must fail too.
func (s *Service) cleanupAutoPrice(ctx context.Context, securityID types.ID, date types.Date) error {
	existing, err := s.priceRepo.GetBySecurityAndDate(ctx, securityID, date)
	if _, notFound := errors.AsType[*dberrors.NotFoundError](err); notFound || (err == nil && existing == nil) {
		return nil // nothing on this date
	}
	if err != nil {
		return fmt.Errorf("failed to read the price on %s: %w", date, err)
	}
	if existing.Source != price.SourceTransaction {
		return nil // never disturb a manual / import / api price
	}
	fromSpinOff, err := s.spinOffPriced(ctx, securityID, date)
	if err != nil || fromSpinOff {
		return err
	}

	// Collect the price-generating transactions still on this date, in creation
	// order (ListBySecurity returns date ASC, created_at ASC).
	txns, err := s.repo.ListBySecurity(ctx, securityID)
	if err != nil {
		return fmt.Errorf("failed to list the transactions on %s: %w", date, err)
	}
	splits, err := splitsRun(ctx, s.corporateActionRepo, securityID)
	if err != nil {
		return err
	}
	over := splitsOver(splits, date)
	var survivors []types.Money // their prices, as security_prices stores them
	for _, t := range txns {
		if !t.Date.Equal(date) || !t.Type.CreatesAutoPrice() || !t.PricePerShare.Valid {
			continue
		}
		if stored := scaleCost(t.PricePerShare.Money, over); stored.IsPositivePerShare() {
			survivors = append(survivors, stored)
		}
	}

	if len(survivors) == 0 {
		if err := s.priceRepo.Delete(ctx, existing.ID); err != nil {
			return fmt.Errorf("failed to delete the orphan price on %s: %w", date, err)
		}
		return nil
	}

	// Re-point to the earliest surviving transaction's price (preserving the
	// original first-write-wins seeding). Skip the write if already correct.
	want := survivors[0]
	if !existing.Price.Equal(want) {
		existing.Price = want
		if err := s.priceRepo.CreateOrUpdate(ctx, existing); err != nil {
			return fmt.Errorf("failed to update the price on %s: %w", date, err)
		}
	}
	return nil
}

// spinOffPriced reports whether a spin-off dated date created the security.
// SpinOff writes the price of that day over a price from a trade, with the
// same source as a trade's price (writeSpinOffPrice).
func (s *Service) spinOffPriced(ctx context.Context, securityID types.ID, date types.Date) (bool, error) {
	actions, err := s.corporateActionRepo.ListBySecurity(ctx, securityID)
	if err != nil {
		return false, fmt.Errorf("failed to list the corporate actions of the security: %w", err)
	}
	return slices.ContainsFunc(actions, func(ca *CorporateAction) bool {
		return ca.ActionType == ActionTypeSpinOff && ca.TargetSecurityID.Valid &&
			ca.TargetSecurityID.ID == securityID && ca.ActionDate.Equal(date)
	}), nil
}
