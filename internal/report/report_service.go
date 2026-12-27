package report

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/types"
)

// ValuationResult holds the total value of an investment account and flags missing pricing.
type ValuationResult struct {
	TotalValue       types.Money
	CashBalance      types.Money // the investment ledger's cash, part of TotalValue
	HasMissingPrices bool        // true if any holdings used cost basis instead of market price
	// Holdings are the account's open positions. TotalValue is CashBalance
	// plus the sum of their MarketValue.
	Holdings []HoldingFigure
}

// HoldingFigure is one open position in one account, as valued.
type HoldingFigure struct {
	SecurityID  types.ID
	Shares      types.Quantity
	Price       types.Money // zero when HasPricing is false
	MarketValue types.Money // the cost basis when HasPricing is false
	CostBasis   types.Money
	HasPricing  bool
}

// InvestmentValuer computes the value of an investment account as of a date:
// its holdings priced on or before asOf, plus its cash as of asOf. The cash
// leaves out a row that moves only cash and is dated after asOf, as a
// register balance as of asOf leaves out its rows dated after it, so a
// transfer between the two ledgers counts on both sides or on neither
// (investment.ValuationService.CashBalanceAsOf).
type InvestmentValuer interface {
	GetAccountValuation(ctx context.Context, accountID types.ID, asOf types.Date) (*ValuationResult, error)
}

// Service provides business logic for generating reports.
type Service struct {
	accountRepo     *account.Repository
	db              *db.DB
	investmentValue InvestmentValuer
}

// ServiceOption configures optional dependencies for the report Service.
type ServiceOption func(*Service)

// WithInvestmentValuer sets the investment valuation provider.
func WithInvestmentValuer(v InvestmentValuer) ServiceOption {
	return func(s *Service) {
		s.investmentValue = v
	}
}

// NewService creates a new Service.
func NewService(accountRepo *account.Repository, database *db.DB, opts ...ServiceOption) *Service {
	s := &Service{
		accountRepo: accountRepo,
		db:          database,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// NetWorthReport generates a net worth report as of today. It is the sum of
// the figures that AccountFigures gives the same accounts.
func (s *Service) NetWorthReport(ctx context.Context) (*NetWorth, error) {
	return s.NetWorthAsOf(ctx, types.Today())
}

// NetWorthAsOf generates a net worth report as of a calendar day.
func (s *Service) NetWorthAsOf(ctx context.Context, asOf types.Date) (*NetWorth, error) {
	return s.netWorthAsOf(ctx, asOf, false)
}

// NetWorthAsOfIncludingClosed generates a net worth report as of a calendar
// day, closed accounts included.
func (s *Service) NetWorthAsOfIncludingClosed(ctx context.Context, asOf types.Date) (*NetWorth, error) {
	return s.netWorthAsOf(ctx, asOf, true)
}

// netWorthAsOf generates a net worth report with options.
//
// Unless includeClosed is set, an account counts only if it was open on asOf:
// active now, or closed after asOf. A closed account with no closed_date
// (closed before migration 025 recorded dates) is treated as always closed.
//
// Each account's figure is the one that figureAsOf gives it, the rule
// AccountFigures uses: a row dated after asOf counts on neither ledger. A
// valuation error marks that row and its currency's total, and the register
// balance never stands in for it.
//
// asOf is a calendar day, bound as types.Date against the DATE columns
// transactions.date and accounts.closed_date, which hold the local calendar
// day of a row (types.Today).
func (s *Service) netWorthAsOf(ctx context.Context, asOf types.Date, includeClosed bool) (*NetWorth, error) {
	rows, err := s.registerBalancesAsOf(ctx, asOf, includeClosed)
	if err != nil {
		return nil, err
	}

	// Value investment accounts only after the query's rows are closed: the
	// valuer runs its own queries, and holding the pooled connection while it
	// waits for another deadlocked a one-connection pool.
	nw := &NetWorth{AsOfDate: asOf}
	figs := make([]AccountFigure, 0, len(rows))
	for _, r := range rows {
		fig := s.figureAsOf(ctx, r.id, r.typ, r.currency, r.balance, asOf)
		if r.typ.IsInvestmentType() && asOf.Before(types.Today()) {
			nw.InvestmentAsOfApproximate = true
		}
		figs = append(figs, fig)

		ab := AccountBalance{
			AccountID:      r.id,
			Name:           r.name,
			Type:           string(r.typ),
			Currency:       r.currency,
			Balance:        fig.Displayed,
			EstimatedValue: fig.Estimated,
			Err:            fig.Err,
		}
		if fig.Err != nil {
			ab.Balance = types.ZeroMoney
		}
		if r.typ.IsAssetType() {
			nw.Assets = append(nw.Assets, ab)
		} else if r.typ.IsLiabilityType() {
			nw.Liabilities = append(nw.Liabilities, ab)
		}
	}
	nw.Totals = TotalsByCurrency(figs)
	return nw, nil
}

// registerRow is one account's register balance as of a date.
type registerRow struct {
	id       types.ID
	name     string
	typ      account.Type
	currency string
	balance  types.Money
}

// registerBalanceAsOfSQL is the register balance of the account a as of the
// date bound to its one parameter: the opening balance plus the rows that are
// not void and are dated on or before the date. A row dated after the date,
// such as one posted ahead of its date (post_lead_days), is not in it. The
// net worth and AccountFigures both read it, so the two agree.
const registerBalanceAsOfSQL = `a.opening_balance + COALESCE(
	(SELECT SUM(t.amount)
	 FROM transactions t
	 WHERE t.account_id = a.id
	 AND t.date <= ?
	 AND t.status != 'void'),
	0
)`

// registerBalancesAsOf returns the register balance as of asOf of each
// account that was open by then.
func (s *Service) registerBalancesAsOf(ctx context.Context, asOfDate types.Date, includeClosed bool) ([]registerRow, error) {
	query := `
		SELECT
			a.id,
			a.name,
			a.type,
			a.currency,
			` + registerBalanceAsOfSQL + ` AS balance
		FROM accounts a
		WHERE a.opening_date <= ?
	`
	// An account opened after asOf did not exist on that date: leave it out
	// of the rows, the totals, and the valuation, closed or not.
	args := []any{asOfDate, asOfDate}

	if !includeClosed {
		query += " AND (a.active = TRUE OR a.closed_date > ?)"
		args = append(args, asOfDate)
	}

	query += " ORDER BY a.type, a.name"

	rows, err := s.db.Conn().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query account balances: %w", err)
	}
	defer rows.Close()

	var out []registerRow
	for rows.Next() {
		var r registerRow
		if err := rows.Scan(&r.id, &r.name, &r.typ, &r.currency, &r.balance); err != nil {
			return nil, fmt.Errorf("failed to scan account balance: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating account balances: %w", err)
	}
	return out, nil
}

// SpendingByCategoryMonth generates a spending by category report for a
// calendar month. When includeTransfers is false, categorized transfers are
// excluded (the default); when true, they are folded into the totals.
func (s *Service) SpendingByCategoryMonth(ctx context.Context, year int, month int, includeTransfers bool) (*Spending, error) {
	start := types.NewDate(year, time.Month(month), 1)
	end := start.AddMonths(1).AddDays(-1)
	return s.spendingByCategory(ctx, start.Time().Format("January 2006"), start, end, includeTransfers)
}

// SpendingByCategoryYear generates a spending by category report for a
// calendar year. See SpendingByCategoryMonth for the includeTransfers
// semantics.
func (s *Service) SpendingByCategoryYear(ctx context.Context, year int, includeTransfers bool) (*Spending, error) {
	start := types.NewDate(year, time.January, 1)
	end := types.NewDate(year, time.December, 31)
	return s.spendingByCategory(ctx, fmt.Sprintf("%d", year), start, end, includeTransfers)
}

// SpendingByCategoryDateRange generates a spending by category report for the
// days from start to end, both included. See SpendingByCategoryMonth for the
// includeTransfers semantics.
func (s *Service) SpendingByCategoryDateRange(ctx context.Context, start, end types.Date, includeTransfers bool) (*Spending, error) {
	return s.spendingByCategory(ctx, fmt.Sprintf("%s to %s", start, end), start, end, includeTransfers)
}

// spendingRow is the spending of one currency in one category, as the
// spending query returns it.
type spendingRow struct {
	currency   string
	categoryID types.ID
	name       string
	parentID   types.NullableID
	parentName string
	amount     types.Money
}

// spendingByCategory generates a spending by category report for the days
// from start to end, both included.
//
// start and end are calendar days, bound as types.Date against the DATE
// column transactions.date, which holds the local calendar day of a row. A
// time.Time with a clock or a location binds as the day of its own location
// (or, before duckdb-go v2.20000.0, as its UTC day), which is not always the
// day that the caller means.
func (s *Service) spendingByCategory(ctx context.Context, period string, start, end types.Date, includeTransfers bool) (*Spending, error) {
	// Query to get spending by category, including both direct transactions and splits.
	// We need to aggregate:
	// 1. Direct transactions (non-split) with expense categories
	// 2. Split transaction amounts with expense categories
	// Only count negative amounts (spending) and skip void rows. Each row
	// counts in the currency of its account: money in different currencies
	// is never added.
	//
	// Transfers are excluded by explicit guards, not by the NULL-category
	// join accident: a categorized transfer (e.g. a linked credit-card
	// payment) must not count as spending. When includeTransfers is true the
	// guards drop, folding categorized transfers in; each mirrored pair still
	// counts at most once because only negative-amount (outflow) rows sum.
	txnTransferGuard := "AND t.transfer_id IS NULL"
	splitTransferGuard := "AND ts.transfer_account_id IS NULL"
	if includeTransfers {
		txnTransferGuard = ""
		splitTransferGuard = ""
	}
	query := `
		WITH category_spending AS (
			-- Direct transactions (non-split, with category)
			SELECT
				a.currency,
				c.id AS category_id,
				c.name AS category_name,
				c.parent_id,
				COALESCE(parent.name, '') AS parent_name,
				ABS(t.amount) AS spending
			FROM transactions t
			JOIN accounts a ON a.id = t.account_id
			JOIN categories c ON t.category_id = c.id
			LEFT JOIN categories parent ON c.parent_id = parent.id
			WHERE c.type = 'expense'
			  AND c.system_category = FALSE
			  AND t.date >= ?
			  AND t.date <= ?
			  AND t.amount < 0
			  AND t.status != 'void'
			  ` + txnTransferGuard + `
			  AND NOT EXISTS (
				  SELECT 1 FROM transaction_splits ts
				  WHERE ts.transaction_id = t.id
			  )

			UNION ALL

			-- Split transaction amounts
			SELECT
				a.currency,
				c.id AS category_id,
				c.name AS category_name,
				c.parent_id,
				COALESCE(parent.name, '') AS parent_name,
				ABS(ts.amount) AS spending
			FROM transaction_splits ts
			JOIN categories c ON ts.category_id = c.id
			LEFT JOIN categories parent ON c.parent_id = parent.id
			JOIN transactions t ON ts.transaction_id = t.id
			JOIN accounts a ON a.id = t.account_id
			WHERE c.type = 'expense'
			  AND c.system_category = FALSE
			  AND t.date >= ?
			  AND t.date <= ?
			  AND ts.amount < 0
			  AND t.status != 'void'
			  ` + splitTransferGuard + `
		)
		SELECT
			currency,
			category_id,
			category_name,
			parent_id,
			parent_name,
			SUM(spending) AS total_spending
		FROM category_spending
		GROUP BY currency, category_id, category_name, parent_id, parent_name
	`

	rows, err := s.db.Conn().QueryContext(ctx, query, start, end, start, end)
	if err != nil {
		return nil, fmt.Errorf("failed to query spending by category: %w", err)
	}
	defer rows.Close()

	var items []spendingRow
	for rows.Next() {
		var item spendingRow
		if err := rows.Scan(&item.currency, &item.categoryID, &item.name, &item.parentID, &item.parentName, &item.amount); err != nil {
			return nil, fmt.Errorf("failed to scan spending row: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating spending rows: %w", err)
	}

	return &Spending{
		Period:    period,
		StartDate: start,
		EndDate:   end,
		Sections:  spendingSections(items),
	}, nil
}

// spendingSections groups the rows of the spending query by currency, and in
// each currency puts every subcategory under its top-level category. A
// top-level category with no spending of its own is there when one of its
// subcategories has spending.
func spendingSections(items []spendingRow) []SpendingSection {
	type section struct {
		total types.Money
		tops  map[types.ID]*CategorySpending
	}
	byCurrency := map[string]*section{}
	for _, item := range items {
		sec := byCurrency[item.currency]
		if sec == nil {
			sec = &section{total: types.ZeroMoney, tops: map[types.ID]*CategorySpending{}}
			byCurrency[item.currency] = sec
		}
		sec.total = sec.total.Add(item.amount)

		topID, topName := item.categoryID, item.name
		if item.parentID.Valid {
			topID, topName = item.parentID.ID, item.parentName
		}
		top := sec.tops[topID]
		if top == nil {
			top = &CategorySpending{CategoryID: topID, Name: topName, Amount: types.ZeroMoney}
			sec.tops[topID] = top
		}
		top.Amount = top.Amount.Add(item.amount)
		if item.parentID.Valid {
			top.Subcategories = append(top.Subcategories, CategorySpending{
				CategoryID: item.categoryID,
				Name:       item.name,
				ParentID:   item.parentID,
				ParentName: item.parentName,
				Amount:     item.amount,
			})
		}
	}

	sections := make([]SpendingSection, 0, len(byCurrency))
	for currency, sec := range byCurrency {
		out := SpendingSection{Currency: currency, Total: sec.total}
		for _, top := range sec.tops {
			top.Percentage = percentOf(top.Amount, sec.total)
			for i := range top.Subcategories {
				top.Subcategories[i].Percentage = percentOf(top.Subcategories[i].Amount, sec.total)
			}
			sortCategoriesByAmount(top.Subcategories)
			out.Categories = append(out.Categories, *top)
		}
		sortCategoriesByAmount(out.Categories)
		sections = append(sections, out)
	}
	slices.SortFunc(sections, func(a, b SpendingSection) int { return strings.Compare(a.Currency, b.Currency) })
	return sections
}

// sortCategoriesByAmount sorts categories by amount descending, then by name,
// then by ID, so that the order does not depend on the map that they come
// from.
func sortCategoriesByAmount(categories []CategorySpending) {
	slices.SortFunc(categories, func(a, b CategorySpending) int {
		if c := a.Amount.Cmp(b.Amount); c != 0 {
			return -c
		}
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return strings.Compare(a.CategoryID.String(), b.CategoryID.String())
	})
}
