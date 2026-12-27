package investment

import (
	"context"
	"fmt"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/wiring"
)

// GetAccountValuation returns the total valuation of an investment account.
// It computes cash balance + market value of all holdings. Securities with
// no price as of the given date use cost basis as the estimated value.
//
// The returned struct also carries the total-return breakdown
// (RealizedGain, DividendsReceived, InterestReceived, FeesPaid,
// TotalCostDeployed, TotalReturn, TotalReturnPct). InterestReceived,
// FeesPaid (per-security commissions + account-level fee transactions),
// and TotalCostDeployed come from the whole ledger of the
// account. RealizedGain and DividendsReceived are summed across the
// per-holding values produced by enrichHoldingTotalReturn, **including
// synthesized rows for closed positions** — so an account whose positions
// have all been sold still reports the realized gains and dividends those
// positions produced. The legacy TotalGainLoss / TotalGainPct fields
// retain their unrealized-only meaning.
//
// When opts.IncludeClosed is true, the returned Holdings slice contains
// synthesized rows for securities the account has ever held but no longer
// holds (Shares == 0, MarketValue / CostBasis zero, IsClosed = true) with
// total-return components populated from the ledger. When false, those
// rows are filtered out of the returned slice, but their realized gain
// and dividends are still counted in the account-level totals.
//
// HasClosedPositions is set whenever the account has at least one
// fully-sold security, regardless of opts.IncludeClosed — it advises the
// caller that there are closed positions to display.
//
// asOf governs pricing only for the value and gain fields: cash and
// holdings are the current book, priced on or before asOf. The IRR / TWR
// fields are the exception — they replay the ledger up to asOf — so on a
// past asOf the two groups can describe different books.
// ValuationService is the read model for an investment account: what is held,
// what it is worth, and what it has returned.
//
// It is the second type extracted out of investment.Service, and the property
// that makes it worth having is not its size — it is what it CANNOT do. It holds
// eight repositories and no *db.DB and no bound-tx field, exactly like
// CounterpartService, but for a different reason: CounterpartService cannot open
// a transaction because it always joins the caller's, while ValuationService
// cannot open one because it never writes at all. Every method here reads.
//
// It also has no InTx, and that is deliberate rather than an omission. The
// cluster is a leaf: nothing on the write side of this package calls into it,
// and every production caller is a view, a CLI command or a report
// (registry.go's report adapter, portfolio/dashboard/register views,
// cli/investment). None of them is inside a transaction, so there is no
// caller's transaction to join and reads correctly see committed state. If a
// future caller does need these figures mid-transaction, it needs an InTx that
// rebinds all eight fields — and a binding test, per design section 8.
type ValuationService struct {
	repo                *Repository
	accountRepo         *account.Repository
	positionRepo        *PositionRepository
	lotRepo             *LotRepository
	transactionLotRepo  *TransactionLotRepository
	priceRepo           *price.Repository
	corporateActionRepo *CorporateActionRepository
	holdingsRepo        *HoldingsRepository
}

// NewValuationService creates the investment read model. Every argument is
// required, and it panics when one is nil (wiring.Require): with no priceRepo
// every holding was valued at its cost basis, and with no corporateActionRepo
// the performance figures left out the splits.
func NewValuationService(
	repo *Repository,
	accountRepo *account.Repository,
	positionRepo *PositionRepository,
	lotRepo *LotRepository,
	transactionLotRepo *TransactionLotRepository,
	priceRepo *price.Repository,
	corporateActionRepo *CorporateActionRepository,
	database *db.DB,
) *ValuationService {
	wiring.Require("investment.NewValuationService", map[string]any{
		"repo":                repo,
		"accountRepo":         accountRepo,
		"positionRepo":        positionRepo,
		"lotRepo":             lotRepo,
		"transactionLotRepo":  transactionLotRepo,
		"priceRepo":           priceRepo,
		"corporateActionRepo": corporateActionRepo,
		"database":            database,
	})
	return &ValuationService{
		repo:                repo,
		accountRepo:         accountRepo,
		positionRepo:        positionRepo,
		lotRepo:             lotRepo,
		transactionLotRepo:  transactionLotRepo,
		priceRepo:           priceRepo,
		corporateActionRepo: corporateActionRepo,
		holdingsRepo:        NewHoldingsRepository(database),
	}
}

func (s *ValuationService) GetAccountValuation(ctx context.Context, accountID types.ID, asOf types.Date, opts ValuationOptions) (*AccountValuation, error) {
	acct, err := loadInvestmentAccount(ctx, s.accountRepo, accountID)
	if err != nil {
		return nil, err
	}

	book, err := s.openBook(ctx, acct)
	if err != nil {
		return nil, err
	}
	cashBalance := ledgerCash(acct, book.txns)

	// Always pull the full holdings list (open + closed) for accumulation
	// so closed positions contribute their realized gain and dividends to
	// the account-level totals. Filter to open-only for the returned slice
	// when the caller didn't ask for closed.
	holdingsAll, err := book.getHoldings(ctx, asOf, ValuationOptions{IncludeClosed: true})
	if err != nil {
		return nil, fmt.Errorf("failed to get holdings: %w", err)
	}

	marketValue := types.ZeroMoney
	totalCostBasis := types.ZeroMoney
	realizedGain := types.ZeroMoney
	dividendsReceived := types.ZeroMoney
	anyRealizedUnavailable := false
	for _, h := range holdingsAll {
		marketValue = marketValue.Add(h.MarketValue)
		totalCostBasis = totalCostBasis.Add(h.CostBasis)
		realizedGain = realizedGain.Add(h.RealizedGain)
		dividendsReceived = dividendsReceived.Add(h.DividendsReceived)
		if h.RealizedGainUnavailable {
			anyRealizedUnavailable = true
		}
	}

	holdings := holdingsAll
	if !opts.IncludeClosed {
		holdings = make([]Holding, 0, len(holdingsAll))
		for _, h := range holdingsAll {
			if !h.IsClosed {
				holdings = append(holdings, h)
			}
		}
	}

	totalValue := cashBalance.Add(marketValue)
	totalGainLoss := marketValue.Sub(totalCostBasis)
	totalGainPct := computeGainPct(marketValue, totalCostBasis)

	interestReceived := book.interest()
	feesPaid := book.fees()
	totalCostDeployed := costDeployed(book.txns)

	// HasClosedPositions advises callers (CLI footer, TUI affordance) that
	// the account has at least one fully-sold security. It is set
	// independently of opts.IncludeClosed: it describes the account's
	// history, not the shape of the returned holdings slice. We count the
	// distinct securities ever held in the ledger and compare against the
	// number of open positions in `holdings` (those without IsClosed).
	openCount := 0
	for _, h := range holdings {
		if !h.IsClosed {
			openCount++
		}
	}
	closedPositionCount := max(len(book.everHeld())-openCount, 0)
	hasClosedPositions := closedPositionCount > 0

	totalReturn := totalGainLoss.
		Add(realizedGain).
		Add(dividendsReceived).
		Add(interestReceived).
		Sub(feesPaid)
	var totalReturnPct *float64
	if !totalCostDeployed.IsZero() {
		pct := (totalReturn.Float64() / totalCostDeployed.Float64()) * 100
		totalReturnPct = &pct
	}

	perf, err := book.computeAccountPerformance(ctx, asOf)
	if err != nil {
		return nil, err
	}

	return &AccountValuation{
		AccountID:                        accountID,
		CashBalance:                      cashBalance,
		MarketValue:                      marketValue,
		TotalValue:                       totalValue,
		TotalCostBasis:                   totalCostBasis,
		TotalGainLoss:                    totalGainLoss,
		TotalGainPct:                     totalGainPct,
		Holdings:                         holdings,
		RealizedGain:                     realizedGain,
		DividendsReceived:                dividendsReceived,
		InterestReceived:                 interestReceived,
		FeesPaid:                         feesPaid,
		TotalCostDeployed:                totalCostDeployed,
		TotalReturn:                      totalReturn,
		TotalReturnPct:                   totalReturnPct,
		MoneyWeightedReturnPct:           perf.MoneyWeightedReturnPct,
		MoneyWeightedReturnAnnualizedPct: perf.MoneyWeightedReturnAnnualizedPct,
		TimeWeightedReturnPct:            perf.TimeWeightedReturnPct,
		TimeWeightedReturnAnnualizedPct:  perf.TimeWeightedReturnAnnualizedPct,
		HasClosedPositions:               hasClosedPositions,
		ClosedPositionCount:              closedPositionCount,
		AnyRealizedUnavailable:           anyRealizedUnavailable,
	}, nil
}

// GetHoldings returns a list of holdings for an investment account, rolled up by security.
// For lot-tracking accounts, lots are aggregated into a single holding per security.
//
// When opts.IncludeClosed is true, the returned slice also contains
// synthesized rows (Shares == 0, IsClosed = true) for securities the
// account has ever held but no longer holds, with total-return components
// populated from the ledger. Otherwise only open positions are returned.
func (s *ValuationService) GetHoldings(ctx context.Context, accountID types.ID, asOf types.Date, opts ValuationOptions) ([]Holding, error) {
	acct, err := loadInvestmentAccount(ctx, s.accountRepo, accountID)
	if err != nil {
		return nil, err
	}

	book, err := s.openBook(ctx, acct)
	if err != nil {
		return nil, err
	}
	return book.getHoldings(ctx, asOf, opts)
}

// GetTransaction returns one investment transaction by id, as stored. It is a
// read with no rule of its own.
func (s *ValuationService) GetTransaction(ctx context.Context, id types.ID) (*Transaction, error) {
	return s.repo.GetByID(ctx, id)
}

// ListTransactions returns an account's investment transactions that match
// filter, as stored. It is a read with no rule of its own.
func (s *ValuationService) ListTransactions(ctx context.Context, accountID types.ID, filter TransactionFilter) ([]*Transaction, error) {
	return s.repo.ListByAccount(ctx, accountID, filter)
}

// ListOpenLots returns the account's open lots of a security, as stored. It
// is a read with no rule of its own: the sell and share-transfer dialogs show
// these lots.
func (s *ValuationService) ListOpenLots(ctx context.Context, accountID, securityID types.ID) ([]*Lot, error) {
	return s.lotRepo.ListByAccountAndSecurity(ctx, accountID, securityID, false)
}

// ListOpenLotsOn returns the open lots of a security that a row dated date can
// take shares from, oldest purchase first. A new sell allocates across them.
func (s *ValuationService) ListOpenLotsOn(ctx context.Context, accountID, securityID types.ID, date types.Date) ([]*Lot, error) {
	return s.lotRepo.ListOpenOn(ctx, accountID, securityID, date)
}

// GetLotDetail returns lot-level detail for a specific security in a lot-tracking account.
func (s *ValuationService) GetLotDetail(ctx context.Context, accountID types.ID, securityID types.ID, asOf types.Date) ([]LotDetail, error) {
	acct, err := loadInvestmentAccount(ctx, s.accountRepo, accountID)
	if err != nil {
		return nil, err
	}

	if !acct.TrackLots {
		return nil, fmt.Errorf("account %s does not use lot tracking", accountID)
	}

	lots, err := s.lotRepo.ListByAccountAndSecurity(ctx, accountID, securityID, false)
	if err != nil {
		return nil, fmt.Errorf("failed to list lots: %w", err)
	}

	quote, err := s.latestPrice(ctx, securityID, asOf)
	if err != nil {
		return nil, err
	}

	details := make([]LotDetail, 0, len(lots))
	for _, lot := range lots {
		costBasis := lot.CostBasis()

		var currentValue types.Money
		if quote.ok {
			currentValue = quote.price.Mul(lot.Shares.Decimal())
		} else {
			currentValue = costBasis
		}

		gainLoss := currentValue.Sub(costBasis)

		details = append(details, LotDetail{
			LotID:        lot.ID,
			PurchaseDate: lot.PurchaseDate,
			Shares:       lot.Shares,
			CostPerShare: lot.CostPerShare,
			CostBasis:    costBasis,
			CurrentValue: currentValue,
			GainLoss:     gainLoss,
			GainPct:      computeGainPct(currentValue, costBasis),
		})
	}

	return details, nil
}
