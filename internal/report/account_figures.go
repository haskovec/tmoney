package report

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/types"
)

// ErrNoInvestmentValuer is the Err of an investment account's figure when the
// service was built without WithInvestmentValuer. Its register balance is not
// its value, so the figure is refused rather than guessed.
var ErrNoInvestmentValuer = errors.New("no investment valuer is wired to the report service")

// AccountFigure is what an account is worth on a date, as the CLI and the net
// worth report show it.
//
// A register account's Displayed and Cash are both its register balance as of
// the date (registerBalanceAsOfSQL). An investment account's Displayed is its
// valuation's TotalValue and its Cash is CashBalance, both as of the date
// (InvestmentValuer); its register balance is never used in their place. A
// row dated after the date counts on neither ledger, so a transfer between
// them that is posted ahead of its date counts on both sides or on neither
// (HIGH-28). A register shows every row, also one dated after today, so its
// balance (account.Service.GetBalance) can differ from the figure as of
// today. When the valuation fails, Err is set and the money fields are not
// valid.
type AccountFigure struct {
	AccountID types.ID
	Type      account.Type
	Currency  string
	Displayed types.Money
	Cash      types.Money
	// Estimated is true when a holding had no price and was valued at cost.
	Estimated bool
	Err       error
}

// AccountFigure returns one account's figure as of today. A valuation error
// is returned, not stored in the figure.
func (s *Service) AccountFigure(ctx context.Context, id types.ID) (*AccountFigure, error) {
	acct, err := s.accountRepo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	figs, err := s.AccountFigures(ctx, []*account.Account{acct})
	if err != nil {
		return nil, err
	}
	if figs[0].Err != nil {
		return nil, figs[0].Err
	}
	return &figs[0], nil
}

// AccountFigures returns a figure for each account, in the order given, as of
// today: the figures that NetWorthReport adds up. A valuation error goes into
// that account's Err and the others are still valued; only a failure to read
// the register balances is returned.
func (s *Service) AccountFigures(ctx context.Context, accounts []*account.Account) ([]AccountFigure, error) {
	today := types.Today()
	registerBalances, err := s.registerBalancesOn(ctx, today)
	if err != nil {
		return nil, err
	}
	figs := make([]AccountFigure, len(accounts))
	for i, acct := range accounts {
		figs[i] = s.figureAsOf(ctx, acct.ID, acct.Type, acct.Currency, registerBalances[acct.ID], today)
	}
	return figs, nil
}

// figureAsOf is an account's figure as of asOf. registerBalance is its
// register balance as of asOf; an investment account is valued instead.
func (s *Service) figureAsOf(ctx context.Context, id types.ID, typ account.Type, currency string, registerBalance types.Money, asOf types.Date) AccountFigure {
	fig := AccountFigure{AccountID: id, Type: typ, Currency: currency}
	if !typ.IsInvestmentType() {
		fig.Displayed, fig.Cash = registerBalance, registerBalance
		return fig
	}
	val, err := s.valueAccount(ctx, id, asOf)
	if err != nil {
		fig.Err = err
		return fig
	}
	fig.Displayed = val.TotalValue
	fig.Cash = val.CashBalance
	fig.Estimated = val.HasMissingPrices
	return fig
}

// valueAccount values one investment account. Without a valuer it refuses
// with ErrNoInvestmentValuer rather than guess from the register balance.
func (s *Service) valueAccount(ctx context.Context, id types.ID, asOf types.Date) (*ValuationResult, error) {
	if s.investmentValue == nil {
		return nil, ErrNoInvestmentValuer
	}
	val, err := s.investmentValue.GetAccountValuation(ctx, id, asOf)
	if err != nil {
		return nil, fmt.Errorf("valuation failed: %w", err)
	}
	return val, nil
}

// registerBalancesOn reads every account's register balance as of asOf
// (registerBalanceAsOfSQL, the rule of the net worth report).
func (s *Service) registerBalancesOn(ctx context.Context, asOf types.Date) (map[types.ID]types.Money, error) {
	rows, err := s.db.Conn().QueryContext(ctx, `SELECT a.id, `+registerBalanceAsOfSQL+` FROM accounts a`, asOf)
	if err != nil {
		return nil, fmt.Errorf("failed to read register balances: %w", err)
	}
	defer rows.Close()
	out := make(map[types.ID]types.Money)
	for rows.Next() {
		var id types.ID
		var bal types.Money
		if err := rows.Scan(&id, &bal); err != nil {
			return nil, fmt.Errorf("failed to scan register balance: %w", err)
		}
		out[id] = bal
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating register balances: %w", err)
	}
	return out, nil
}

// CurrencyTotal is the net worth of the accounts in one currency. Money in
// different currencies is never added: there is no exchange rate.
type CurrencyTotal struct {
	Currency    string
	Assets      types.Money
	Liabilities types.Money // signed: negative when owed
	NetWorth    types.Money
	// Available is false when an account in this currency could not be
	// valued; NetWorth then leaves that account out and must not be shown as
	// the total. AssetsAvailable and LiabilitiesAvailable say the same of each
	// side, so a failed asset does not hide a correct liabilities total.
	Available            bool
	AssetsAvailable      bool
	LiabilitiesAvailable bool
	// Estimated is true when any account in this currency is Estimated.
	Estimated bool
}

// TotalsByCurrency adds the figures up per currency, sorted by currency code.
func TotalsByCurrency(figs []AccountFigure) []CurrencyTotal {
	byCur := make(map[string]*CurrencyTotal)
	for _, fig := range figs {
		t, ok := byCur[fig.Currency]
		if !ok {
			t = &CurrencyTotal{
				Currency: fig.Currency, Available: true, AssetsAvailable: true, LiabilitiesAvailable: true,
				Assets: types.ZeroMoney, Liabilities: types.ZeroMoney, NetWorth: types.ZeroMoney,
			}
			byCur[fig.Currency] = t
		}
		if fig.Err != nil {
			t.Available = false
			if fig.Type.IsLiabilityType() {
				t.LiabilitiesAvailable = false
			} else {
				t.AssetsAvailable = false
			}
			continue
		}
		t.Estimated = t.Estimated || fig.Estimated
		switch {
		case fig.Type.IsAssetType():
			t.Assets = t.Assets.Add(fig.Displayed)
		case fig.Type.IsLiabilityType():
			t.Liabilities = t.Liabilities.Add(fig.Displayed)
		}
	}
	out := make([]CurrencyTotal, 0, len(byCur))
	for _, t := range byCur {
		t.NetWorth = t.Assets.Add(t.Liabilities)
		out = append(out, *t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Currency < out[j].Currency })
	return out
}
