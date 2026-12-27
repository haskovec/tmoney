package investment

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/types"
)

// These tests pin the rule that a failed read is an error, not "no row". A
// lookup that treats every error as "not found" goes on as if the row were
// absent: a holding is valued at its cost basis as if it had no price, or an
// account's shares drop out of a total.

// seedHolding opens an account, deposits cash, and buys 10 shares of a new
// security at $100 on 2024-03-15, which also stores that day's price. It then
// stores a $120 price on 2024-03-20, so a priced holding is worth more than
// its cost.
func seedHolding(t *testing.T, env *testServiceEnv, trackLots bool) (*account.Account, types.ID) {
	t.Helper()
	var acct *account.Account
	if trackLots {
		acct = createLotTrackingAccount(t, env.accountRepo, "Brokerage")
	} else {
		acct = createInvAccount(t, env.accountRepo, "Brokerage")
	}
	sec := createSec(t, env.secRepo, "VTI")
	date := types.NewDate(2024, time.March, 15)
	if _, err := env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney("5000"), ""); err != nil {
		t.Fatalf("Deposit(): %v", err)
	}
	total := types.MustNewMoney("1000")
	if _, err := env.svc.Buy(t.Context(), acct.ID, sec.ID, date, types.MustNewQuantity("10"), &total, nil, types.ZeroMoney, ""); err != nil {
		t.Fatalf("Buy(): %v", err)
	}
	p := price.NewPrice(sec.ID, types.NewDate(2024, time.March, 20), types.MustNewMoney("120"), price.SourceManual)
	if err := env.priceRepo.Create(t.Context(), p); err != nil {
		t.Fatalf("Create price: %v", err)
	}
	return acct, sec.ID
}

// valuationReadPaths are the ways the read model prices a holding. Each one
// reads the latest price through ValuationService.latestPrice.
var valuationReadPaths = []struct {
	name      string
	trackLots bool
	noView    bool // force the lot or position path instead of the view
	read      func(env *testServiceEnv, acctID, secID types.ID, asOf types.Date) (pricing bool, err error)
}{
	{
		name: "holdings view",
		read: readHoldingPricing,
	},
	{
		name:      "lot holdings",
		trackLots: true,
		noView:    true,
		read:      readHoldingPricing,
	},
	{
		name:   "position holdings",
		noView: true,
		read:   readHoldingPricing,
	},
	{
		name:      "lot detail",
		trackLots: true,
		read: func(env *testServiceEnv, acctID, secID types.ID, asOf types.Date) (bool, error) {
			details, err := env.valSvc.GetLotDetail(context.Background(), acctID, secID, asOf)
			if err != nil {
				return false, err
			}
			if len(details) != 1 {
				return false, nil
			}
			// A priced lot has a value other than its cost basis.
			return !details[0].CurrentValue.Equal(details[0].CostBasis), nil
		},
	},
}

func readHoldingPricing(env *testServiceEnv, acctID, _ types.ID, asOf types.Date) (bool, error) {
	holdings, err := env.valSvc.GetHoldings(context.Background(), acctID, asOf, ValuationOptions{})
	if err != nil {
		return false, err
	}
	if len(holdings) != 1 {
		return false, nil
	}
	return holdings[0].HasPricing, nil
}

func TestValuation_PriceReadErrorIsReturned(t *testing.T) {
	t.Parallel()
	for _, path := range valuationReadPaths {
		t.Run(path.name, func(t *testing.T) {
			env := createFullTestService(t)
			acct, secID := seedHolding(t, env, path.trackLots)
			if path.noView {
				env.valSvc.holdingsRepo = nil
			}
			env.valSvc.priceRepo = env.priceRepo.WithTx(dbtest.Closed(t))

			_, err := path.read(env, acct.ID, secID, types.NewDate(2024, time.March, 20))
			if err == nil {
				t.Fatal("expected the failed price read to be returned, got no error")
			}
			if !strings.Contains(err.Error(), dbtest.ClosedMessage) {
				t.Errorf("error = %v, want the cause %q", err, dbtest.ClosedMessage)
			}
		})
	}
}

func TestValuation_NoPriceIsNotAnError(t *testing.T) {
	t.Parallel()
	for _, path := range valuationReadPaths {
		t.Run(path.name, func(t *testing.T) {
			env := createFullTestService(t)
			acct, secID := seedHolding(t, env, path.trackLots)
			if path.noView {
				env.valSvc.holdingsRepo = nil
			}

			// The first stored price is the buy's, on 2024-03-15.
			pricing, err := path.read(env, acct.ID, secID, types.NewDate(2024, time.March, 14))
			if err != nil {
				t.Fatalf("a security with no price yet must not be an error: %v", err)
			}
			if pricing {
				t.Error("expected no pricing before the first stored price")
			}

			pricing, err = path.read(env, acct.ID, secID, types.NewDate(2024, time.March, 20))
			if err != nil {
				t.Fatalf("read with a price: %v", err)
			}
			if !pricing {
				t.Error("expected pricing once a price is stored")
			}
		})
	}
}

// The TUI spin-off dialog divides by the shares that SharesBySecurityAsOf
// gives to get the share ratio, so a failed read must stop it, not count the
// account as holding nothing.
func TestService_SharesBySecurityAsOf_ReadErrorIsReturned(t *testing.T) {
	t.Parallel()
	for _, repo := range []string{"rows", "corporate actions"} {
		t.Run(repo, func(t *testing.T) {
			env := createFullTestService(t)
			_, secID := seedHolding(t, env, false)
			switch repo {
			case "rows":
				env.svc.repo = env.invRepo.WithTx(dbtest.Closed(t))
			case "corporate actions":
				env.svc.corporateActionRepo = env.caRepo.WithTx(dbtest.Closed(t))
			}

			held, err := env.svc.SharesBySecurityAsOf(t.Context(), secID, types.NewDate(2024, time.December, 31))
			if err == nil {
				t.Fatalf("expected the failed read to be returned, got %+v and no error", held)
			}
			if !strings.Contains(err.Error(), dbtest.ClosedMessage) {
				t.Errorf("error = %v, want the cause %q", err, dbtest.ClosedMessage)
			}
		})
	}
}

func TestService_LotReadErrorIsNotLotNotFound(t *testing.T) {
	t.Parallel()
	date := types.NewDate(2024, time.March, 20)
	two := types.MustNewQuantity("2")
	px := types.MustNewMoney("120")
	cases := []struct {
		name string
		run  func(s *Service, src, dst, secID, lotID types.ID) error
	}{
		{
			name: "sell",
			run: func(s *Service, src, _, secID, lotID types.ID) error {
				_, err := s.Sell(t.Context(), src, secID, date, two, nil, &px, types.ZeroMoney, "",
					[]SellLotAllocation{{LotID: lotID, Shares: two}})
				return err
			},
		},
		{
			name: "fee liquidation",
			run: func(s *Service, src, _, secID, lotID types.ID) error {
				_, err := s.FeeLiquidation(t.Context(), src, secID, date, two, nil, &px, types.ZeroMoney, "",
					[]SellLotAllocation{{LotID: lotID, Shares: two}})
				return err
			},
		},
		{
			name: "transfer shares",
			run: func(s *Service, src, dst, secID, lotID types.ID) error {
				_, err := s.TransferShares(t.Context(), src, dst, secID, date, two, "",
					[]SellLotAllocation{{LotID: lotID, Shares: two}})
				return err
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := createFullTestService(t)
			src, secID := seedHolding(t, env, true)
			dst := createLotTrackingAccount(t, env.accountRepo, "Destination")
			lots, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), src.ID, secID, false)
			if err != nil || len(lots) != 1 {
				t.Fatalf("ListByAccountAndSecurity() = %d lots, %v; want 1 lot", len(lots), err)
			}

			// A bound service neither heals nor rebinds its repositories, so
			// the lot lookup of the allocation is the first read that fails.
			bound := env.svc.InTx(env.db.Conn())
			bound.lotRepo = env.lotRepo.WithTx(dbtest.Closed(t))

			err = c.run(bound, src.ID, dst.ID, secID, lots[0].ID)
			if err == nil {
				t.Fatal("expected the failed lot read to be returned, got no error")
			}
			if _, ok := errors.AsType[*LotNotFoundError](err); ok {
				t.Errorf("a failed read was reported as a missing lot: %v", err)
			}
			if !strings.Contains(err.Error(), dbtest.ClosedMessage) {
				t.Errorf("error = %v, want the cause %q", err, dbtest.ClosedMessage)
			}
		})
	}
}

func TestService_MissingLotIsLotNotFound(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	src, secID := seedHolding(t, env, true)
	two := types.MustNewQuantity("2")
	px := types.MustNewMoney("120")

	_, err := env.svc.Sell(t.Context(), src.ID, secID, types.NewDate(2024, time.March, 20), two, nil, &px, types.ZeroMoney, "",
		[]SellLotAllocation{{LotID: types.NewID(), Shares: two}})
	if _, ok := errors.AsType[*LotNotFoundError](err); !ok {
		t.Fatalf("expected *LotNotFoundError for a lot that does not exist, got %T: %v", err, err)
	}
}
