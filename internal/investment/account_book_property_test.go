package investment

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/types"
)

// randomValuationLedger writes a random ledger to a lot-tracking account and
// to one that does not track lots: trades, dividends, interest and fees of
// several securities on few dates, with splits and mergers in between. The
// services refuse some of the steps, such as a sale of too many shares.
func randomValuationLedger(t *testing.T, env *testServiceEnv, rng *rand.Rand) (accts []*account.Account, secs []types.ID) {
	t.Helper()
	accts = []*account.Account{
		createLotTrackingAccount(t, env.accountRepo, "Lots"),
		createInvAccount(t, env.accountRepo, "Positions"),
	}
	for i := range 6 {
		secs = append(secs, createSec(t, env.secRepo, fmt.Sprintf("SEC%d", i)).ID)
	}
	start := types.NewDate(2023, time.January, 2)
	for _, a := range accts {
		deposit(t, env, a.ID, start, "100000")
	}
	money := func(n int) types.Money { return types.MustNewMoney(fmt.Sprint(1 + rng.IntN(n))) }
	ca := newCASvc(env)
	written := 0
	for i := range 45 {
		acct := accts[rng.IntN(len(accts))].ID
		sec := secs[rng.IntN(len(secs)-1)] // the last one is never held
		date := start.AddDays(i * 10)
		shares := types.MustNewQuantity(fmt.Sprint(1 + rng.IntN(9)))
		px := money(200)
		var err error
		switch rng.IntN(12) {
		case 0, 1, 2, 3:
			_, err = env.svc.Buy(t.Context(), acct, sec, date, shares, nil, &px, money(5), "")
		case 4, 5, 6:
			_, err = env.svc.Sell(t.Context(), acct, sec, date, shares, nil, &px, money(5), "", nil)
		case 7:
			_, err = env.svc.Dividend(t.Context(), acct, sec, date, money(50), "")
		case 8:
			_, err = env.svc.Interest(t.Context(), acct, date, money(50), "")
		case 9:
			_, err = env.svc.Fee(t.Context(), acct, date, money(10), "")
		case 10:
			_, err = ca.Split(t.Context(), sec, date, SplitParams{Numerator: 2, Denominator: 1})
		case 11:
			other := secs[rng.IntN(len(secs)-1)]
			_, err = ca.Merger(t.Context(), sec, other, date, MergerParams{ExchangeRatio: paramDec("1"), CashPerShare: paramDec("3")})
		}
		if err == nil {
			written++
		}
	}
	if written < 15 {
		t.Fatalf("only %d of 45 steps were written", written)
	}
	return accts, secs
}

// TestAccountBook_Reference_Property compares what the book of an account
// holds with the reads that it replaced: one query for each security, each
// price and each sale. The figures are the same arithmetic on these rows. It
// also adds up the figures of each holding from the rows of its security.
func TestAccountBook_Reference_Property(t *testing.T) {
	t.Parallel()
	for seed := range uint64(6) {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewPCG(seed, 0xa2c403))
			env := createFullTestService(t)
			accts, secs := randomValuationLedger(t, env, rng)
			same := func(what string, got, want any) {
				t.Helper()
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s = %v, want %v", what, got, want)
				}
			}

			for _, acct := range accts {
				book, err := env.valSvc.openBook(t.Context(), acct)
				if err != nil {
					t.Fatal(err)
				}
				for _, asOf := range []types.Date{
					types.NewDate(2023, time.January, 1), types.NewDate(2023, time.July, 1), types.NewDate(2025, time.January, 1),
				} {
					quotes, err := book.latestPrices(t.Context(), secs, asOf)
					if err != nil {
						t.Fatal(err)
					}
					histories, err := env.priceRepo.GetPriceHistories(t.Context(), secs, asOf)
					if err != nil {
						t.Fatal(err)
					}
					for _, sec := range secs {
						quote, err := env.valSvc.latestPrice(t.Context(), sec, asOf)
						if err != nil {
							t.Fatal(err)
						}
						same("quote", quotes[sec], quote)
						hist, err := env.priceRepo.GetPriceHistory(t.Context(), sec, nil, &asOf)
						if err != nil {
							t.Fatal(err)
						}
						slices.Reverse(hist)
						same("price history", append(hist[:0:0], histories[sec]...), append(hist[:0:0], hist...))
					}
				}

				val, err := env.valSvc.GetAccountValuation(t.Context(), acct.ID, types.NewDate(2025, time.January, 1), ValuationOptions{IncludeClosed: true})
				if err != nil {
					t.Fatal(err)
				}
				holdings := make(map[types.ID]Holding)
				for _, h := range val.Holdings {
					holdings[h.SecurityID] = h
				}
				for _, sec := range secs {
					rows, err := env.invRepo.ListByAccount(t.Context(), acct.ID, TransactionFilter{SecurityID: &sec})
					if err != nil {
						t.Fatal(err)
					}
					same("rows of the security", append(rows[:0:0], book.bySecurity[sec]...), append(rows[:0:0], rows...))
					actions, err := book.actionsOf(t.Context(), sec)
					if err != nil {
						t.Fatal(err)
					}
					wantActions, err := env.caRepo.ListBySecurity(t.Context(), sec)
					if err != nil {
						t.Fatal(err)
					}
					same("corporate actions", append(wantActions[:0:0], actions...), append(wantActions[:0:0], wantActions...))

					dividends, fees, bought := types.ZeroMoney, types.ZeroMoney, types.ZeroMoney
					for _, row := range rows {
						taken, err := book.lotsTakenBy(t.Context(), row.ID)
						if err != nil {
							t.Fatal(err)
						}
						wantTaken, err := env.transactionLotRepo.GetByTransaction(t.Context(), row.ID)
						if err != nil {
							t.Fatal(err)
						}
						same("lots taken", append(wantTaken[:0:0], taken...), append(wantTaken[:0:0], wantTaken...))
						switch row.Type {
						case TransactionTypeDividend:
							dividends = dividends.Add(row.TotalAmount)
						case TransactionTypeBuy:
							bought = bought.Add(row.TotalAmount.Abs())
						}
						if row.Commission.Valid {
							fees = fees.Add(row.Commission.Money)
						}
					}
					if h, ok := holdings[sec]; ok {
						if !h.DividendsReceived.Equal(dividends) || !h.FeesPaid.Equal(fees) || !h.TotalCostDeployed.Equal(bought) {
							t.Errorf("holding has dividends %s, fees %s, cost %s; its rows add up to %s, %s, %s",
								h.DividendsReceived, h.FeesPaid, h.TotalCostDeployed, dividends, fees, bought)
						}
					}
				}
			}
		})
	}
}

// countingQueryer counts the reads that go through it.
type countingQueryer struct {
	db.Queryer
	reads int
}

func (q *countingQueryer) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	q.reads++
	return q.Queryer.QueryContext(ctx, query, args...)
}

func (q *countingQueryer) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	q.reads++
	return q.Queryer.QueryRowContext(ctx, query, args...)
}

// TestGetAccountValuation_ReadsDoNotGrow pins that a valuation costs the same
// number of reads for one security as for many, and for one sale as for many.
// It used to read the ledger, the price and the corporate actions again for
// each security.
func TestGetAccountValuation_ReadsDoNotGrow(t *testing.T) {
	t.Parallel()
	for _, trackLots := range []bool{true, false} {
		t.Run(fmt.Sprintf("track lots=%v", trackLots), func(t *testing.T) {
			env := createFullTestService(t)
			date := types.NewDate(2024, time.March, 1)
			reads := func(securities int) int {
				acct := createInvAccount(t, env.accountRepo, fmt.Sprintf("Account %d", securities))
				if trackLots {
					acct = createLotTrackingAccount(t, env.accountRepo, fmt.Sprintf("Lots %d", securities))
				}
				deposit(t, env, acct.ID, date, "10000")
				px := types.MustNewMoney("12")
				for i := range securities {
					sec := createSec(t, env.secRepo, fmt.Sprintf("S%dN%d", i, securities)).ID
					buy(t, env, acct.ID, sec, date, "10", "100")
					for range 2 {
						if _, err := env.svc.Sell(t.Context(), acct.ID, sec, date, types.MustNewQuantity("1"), nil, &px, types.ZeroMoney, "", nil); err != nil {
							t.Fatal(err)
						}
					}
				}
				q := &countingQueryer{Queryer: env.db.Conn()}
				val := &ValuationService{
					repo:                env.invRepo.WithTx(q),
					accountRepo:         env.accountRepo.WithTx(q),
					positionRepo:        env.positionRepo.WithTx(q),
					lotRepo:             env.lotRepo.WithTx(q),
					transactionLotRepo:  env.transactionLotRepo.WithTx(q),
					priceRepo:           env.priceRepo.WithTx(q),
					corporateActionRepo: env.caRepo.WithTx(q),
					holdingsRepo:        NewHoldingsRepository(env.db).WithTx(q),
				}
				got, err := val.GetAccountValuation(t.Context(), acct.ID, date, ValuationOptions{})
				if err != nil {
					t.Fatal(err)
				}
				if len(got.Holdings) != securities {
					t.Fatalf("%d holdings, want %d", len(got.Holdings), securities)
				}
				return q.reads
			}
			one, many := reads(1), reads(8)
			if one != many {
				t.Errorf("a valuation of 1 security makes %d reads, and of 8 securities %d; want the same", one, many)
			}
		})
	}
}
