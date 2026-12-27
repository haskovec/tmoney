package investment

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/types"
)

// editLotsTables are the tables that a reversal writes.
var editLotsTables = []string{"investment_transactions", "investment_lots", "investment_transaction_lots", "investment_positions"}

// editLotsState is every row of the tables that a reversal writes.
func editLotsState(t *testing.T, env *testServiceEnv) string {
	t.Helper()
	var b strings.Builder
	for _, table := range editLotsTables {
		rows := dumpTable(t, env.db, table)
		slices.Sort(rows)
		fmt.Fprintf(&b, "%s\n%s\n", table, strings.Join(rows, "\n"))
	}
	return b.String()
}

// lotShapes gives each lot of the account in the security, closed lots too,
// as "shares/original @ cost closed", by lot ID.
func lotShapes(t *testing.T, env *testServiceEnv, accountID, securityID types.ID) map[types.ID]string {
	t.Helper()
	lots, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), accountID, securityID, true)
	if err != nil {
		t.Fatalf("ListByAccountAndSecurity() error = %v", err)
	}
	out := make(map[types.ID]string, len(lots))
	for _, l := range lots {
		out[l.ID] = fmt.Sprintf("%s/%s @ %s closed=%t", l.Shares, l.OriginalShares, l.CostPerShare, l.Closed)
	}
	return out
}

// receivedLots gives the lots that a share transfer opened in an account, by
// what they hold, as a sorted list: an edit gives them new IDs.
func receivedLots(t *testing.T, env *testServiceEnv, accountID, securityID types.ID) []string {
	t.Helper()
	lots, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), accountID, securityID, true)
	if err != nil {
		t.Fatalf("ListByAccountAndSecurity() error = %v", err)
	}
	var out []string
	for _, l := range lots {
		out = append(out, fmt.Sprintf("%s %s/%s @ %s closed=%t", l.PurchaseDate, l.Shares, l.OriginalShares, l.CostPerShare, l.Closed))
	}
	slices.Sort(out)
	return out
}

// TestLotsForEdit_Property builds random ledgers of one security in an account
// that tracks lots: buys on random dates, then sales and share transfers to a
// second account that take random allocations from the lots open on their
// date. For each row that took shares, LotsForEdit must write nothing, give
// each lot with the shares that it has once the row is reversed (its shares
// now plus what the row took from it; only lots with shares), and give as
// taken what the row took. An edit of the row with its own values and taken
// must then succeed and leave the lots as they were.
//
// LotsForEdit that gives the lots open now (ListOpenLots) fails each seed: a
// lot that the row closed is not there, and the others are short of what the
// row took.
func TestLotsForEdit_Property(t *testing.T) {
	t.Parallel()
	cases := uint64(16)
	if testing.Short() {
		cases = 4
	}
	var seen lotsForEditCases
	t.Cleanup(func() {
		if seen.sells.Load() == 0 || seen.transfers.Load() == 0 || seen.closedLots.Load() == 0 || seen.partLots.Load() == 0 {
			t.Errorf("a case did not come up: %d sells, %d transfers, %d closed lots, %d lots with shares left",
				seen.sells.Load(), seen.transfers.Load(), seen.closedLots.Load(), seen.partLots.Load())
		}
	})
	for seed := range cases {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Parallel()
			runLotsForEdit(t, seed, &seen)
		})
	}
}

// lotsForEditCases counts the cases of TestLotsForEdit_Property that came up.
type lotsForEditCases struct {
	sells, transfers, closedLots, partLots atomic.Int64
}

func runLotsForEdit(t *testing.T, seed uint64, seen *lotsForEditCases) {
	env := createFullTestService(t)
	rng := rand.New(rand.NewPCG(seed, 0x4849474834320a))
	src := createLotTrackingAccount(t, env.accountRepo, "Maple Brokerage")
	dst := createLotTrackingAccount(t, env.accountRepo, "Cedar IRA")
	sec := createSec(t, env.secRepo, fmt.Sprintf("LFE%03d", seed))
	if _, err := env.svc.Deposit(t.Context(), src.ID, types.NewDate(2024, time.January, 2), types.MustNewMoney("100000"), ""); err != nil {
		t.Fatalf("Deposit() error = %v", err)
	}

	day := func(n int) types.Date { return types.NewDate(2024, time.February, 1).AddDays(n) }
	for range 2 + rng.IntN(3) {
		price := types.MustNewMoney(fmt.Sprintf("%d.%02d", 10+rng.IntN(90), rng.IntN(100)))
		shares := types.MustNewQuantity(fmt.Sprintf("%d", 2+rng.IntN(10)))
		if _, err := env.svc.Buy(t.Context(), src.ID, sec.ID, day(rng.IntN(20)), shares, nil, &price, types.ZeroMoney, ""); err != nil {
			t.Fatalf("Buy() error = %v", err)
		}
	}

	// Rows that take shares, each from random lots open on its date.
	var takers []*Transaction
	for range 2 + rng.IntN(4) {
		date := day(20 + rng.IntN(30))
		open, err := env.lotRepo.ListOpenOn(t.Context(), src.ID, sec.ID, date)
		if err != nil {
			t.Fatalf("ListOpenOn() error = %v", err)
		}
		var allocs []SellLotAllocation
		total := types.ZeroQuantity
		for _, lot := range open {
			if rng.IntN(3) == 0 {
				continue
			}
			take := lot.Shares
			if rng.IntN(2) == 0 {
				take = types.MustNewQuantity(fmt.Sprintf("%d", 1+rng.IntN(int(lot.Shares.Decimal().IntPart()))))
			}
			allocs = append(allocs, SellLotAllocation{LotID: lot.ID, Shares: take})
			total = total.Add(take)
		}
		if len(allocs) == 0 {
			continue
		}
		if rng.IntN(3) == 0 {
			res, err := env.svc.TransferShares(t.Context(), src.ID, dst.ID, sec.ID, date, total, "", allocs)
			if err != nil {
				t.Fatalf("TransferShares() error = %v", err)
			}
			takers = append(takers, res.SourceTransaction)
			continue
		}
		price := types.MustNewMoney(fmt.Sprintf("%d.%04d", 10+rng.IntN(90), rng.IntN(10000)))
		sell, err := env.svc.Sell(t.Context(), src.ID, sec.ID, date, total, nil, &price, types.MustNewMoney("4.95"), "", allocs)
		if err != nil {
			t.Fatalf("Sell() error = %v", err)
		}
		takers = append(takers, sell)
	}
	if len(takers) == 0 {
		t.Skip("no row took shares")
	}

	for _, row := range takers {
		junctions, err := env.transactionLotRepo.GetByTransaction(t.Context(), row.ID)
		if err != nil {
			t.Fatalf("GetByTransaction() error = %v", err)
		}
		tookFrom := map[types.ID]types.Quantity{}
		for _, j := range junctions {
			tookFrom[j.LotID] = j.Shares
		}
		all, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), src.ID, sec.ID, true)
		if err != nil {
			t.Fatalf("ListByAccountAndSecurity() error = %v", err)
		}
		want := map[types.ID]string{}
		for _, l := range all {
			if after := l.Shares.Add(tookFrom[l.ID]); after.IsPositive() {
				want[l.ID] = after.String()
			}
			if _, took := tookFrom[l.ID]; took && l.Closed {
				seen.closedLots.Add(1)
			} else if took {
				seen.partLots.Add(1)
			}
		}
		if row.Type == TransactionTypeTransferShares {
			seen.transfers.Add(1)
		} else {
			seen.sells.Add(1)
		}

		before := editLotsState(t, env)
		read, err := env.editSvc.LotsForEdit(t.Context(), row.ID, src.ID, sec.ID)
		lots, taken := read.Lots, read.Taken
		if err != nil {
			t.Fatalf("LotsForEdit(%s %s) error = %v", row.Type, row.Date, err)
		}
		if after := editLotsState(t, env); after != before {
			t.Fatalf("LotsForEdit wrote to the file:\nbefore\n%s\nafter\n%s", before, after)
		}
		got := map[types.ID]string{}
		for _, l := range lots {
			if l.Closed {
				t.Errorf("LotsForEdit gave closed lot %s", l.ID)
			}
			got[l.ID] = l.Shares.String()
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("lots for the edit of the %s on %s = %v, want %v", row.Type, row.Date, got, want)
		}
		gotTaken := map[types.ID]types.Quantity{}
		for _, a := range taken {
			gotTaken[a.LotID] = a.Shares
		}
		if fmt.Sprint(gotTaken) != fmt.Sprint(tookFrom) {
			t.Errorf("taken = %v, want %v", gotTaken, tookFrom)
		}

		// The edit with the row's own values and allocation keeps the lots.
		srcLots, dstLots := lotShapes(t, env, src.ID, sec.ID), receivedLots(t, env, dst.ID, sec.ID)
		current, err := env.invRepo.GetByID(t.Context(), row.ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		if current.Type == TransactionTypeTransferShares {
			res, err := env.editSvc.UpdateTransferShares(t.Context(), row.ID, src.ID, dst.ID, current.Date, sec.ID, types.NewQuantityFromDecimal(current.Shares.Quantity.Decimal().Abs()), "", taken)
			if err != nil {
				t.Fatalf("UpdateTransferShares() with the row's own lots error = %v", err)
			}
			current = res.SourceTransaction
		} else {
			total := current.TotalAmount.Abs()
			edited, err := env.editSvc.UpdateSell(t.Context(), row.ID, src.ID, sec.ID, current.Date, types.NewQuantityFromDecimal(current.Shares.Quantity.Decimal().Abs()), &total, nil, current.Commission.Money, "", taken)
			if err != nil {
				t.Fatalf("UpdateSell() with the row's own lots error = %v", err)
			}
			current = edited
		}
		if got := lotShapes(t, env, src.ID, sec.ID); fmt.Sprint(got) != fmt.Sprint(srcLots) {
			t.Errorf("source lots after the edit = %v, want %v", got, srcLots)
		}
		if got := receivedLots(t, env, dst.ID, sec.ID); fmt.Sprint(got) != fmt.Sprint(dstLots) {
			t.Errorf("destination lots after the edit = %v, want %v", got, dstLots)
		}
		// Later rows of this loop edit the new row, not the deleted one.
		for i := range takers {
			if takers[i].ID == row.ID {
				takers[i] = current
			}
		}
	}
}

// LotsForEdit refuses what the edit refuses before its first write, and
// writes nothing then too.
func TestLotsForEdit_Refusals(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	src := createLotTrackingAccount(t, env.accountRepo, "Maple Brokerage")
	dst := createLotTrackingAccount(t, env.accountRepo, "Cedar IRA")
	sec := createSec(t, env.secRepo, "LFER")
	date := types.NewDate(2024, time.March, 1)
	price := types.MustNewMoney("20")
	if _, err := env.svc.Buy(t.Context(), src.ID, sec.ID, date, types.MustNewQuantity("10"), nil, &price, types.ZeroMoney, ""); err != nil {
		t.Fatalf("Buy() error = %v", err)
	}
	lots, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), src.ID, sec.ID, false)
	if err != nil || len(lots) != 1 {
		t.Fatalf("lots = %d, %v; want 1", len(lots), err)
	}
	five := []SellLotAllocation{{LotID: lots[0].ID, Shares: types.MustNewQuantity("2")}}
	res, err := env.svc.TransferShares(t.Context(), src.ID, dst.ID, sec.ID, date.AddDays(1), types.MustNewQuantity("2"), "", five)
	if err != nil {
		t.Fatalf("TransferShares() error = %v", err)
	}
	sell, err := env.svc.Sell(t.Context(), src.ID, sec.ID, date.AddDays(2), types.MustNewQuantity("2"), nil, &price, types.ZeroMoney, "",
		[]SellLotAllocation{{LotID: lots[0].ID, Shares: types.MustNewQuantity("2")}})
	if err != nil {
		t.Fatalf("Sell() error = %v", err)
	}

	t.Run("the receiving leg of a share transfer", func(t *testing.T) {
		before := editLotsState(t, env)
		_, err := env.editSvc.LotsForEdit(t.Context(), res.DestinationTransaction.ID, dst.ID, sec.ID)
		if _, ok := errors.AsType[*ShareTransferDestinationLegError](err); !ok {
			t.Errorf("error = %v, want a ShareTransferDestinationLegError", err)
		}
		if editLotsState(t, env) != before {
			t.Error("a refused read wrote to the file")
		}
	})
	t.Run("a reconciled row", func(t *testing.T) {
		if err := env.invRepo.UpdateStatus(t.Context(), sell.ID, TransactionStatusReconciled); err != nil {
			t.Fatalf("UpdateStatus() error = %v", err)
		}
		t.Cleanup(func() { _ = env.invRepo.UpdateStatus(context.Background(), sell.ID, TransactionStatusPending) })
		_, err := env.editSvc.LotsForEdit(t.Context(), sell.ID, src.ID, sec.ID)
		if _, ok := errors.AsType[*ReconciledRowError](err); !ok {
			t.Errorf("error = %v, want a ReconciledRowError", err)
		}
	})
	t.Run("a reconciled receiving leg", func(t *testing.T) {
		if err := env.invRepo.UpdateStatus(t.Context(), res.DestinationTransaction.ID, TransactionStatusReconciled); err != nil {
			t.Fatalf("UpdateStatus() error = %v", err)
		}
		t.Cleanup(func() {
			_ = env.invRepo.UpdateStatus(context.Background(), res.DestinationTransaction.ID, TransactionStatusPending)
		})
		_, err := env.editSvc.LotsForEdit(t.Context(), res.SourceTransaction.ID, src.ID, sec.ID)
		if _, ok := errors.AsType[*ReconciledRowError](err); !ok {
			t.Errorf("error = %v, want a ReconciledRowError", err)
		}
	})
	t.Run("the other account of a share transfer closed", func(t *testing.T) {
		closed := *dst
		closed.Close(date.AddDays(30))
		if err := env.accountRepo.Update(t.Context(), &closed); err != nil {
			t.Fatalf("close the account: %v", err)
		}
		t.Cleanup(func() {
			if err := env.accountRepo.Update(context.Background(), dst); err != nil {
				t.Fatalf("open the account again: %v", err)
			}
		})
		_, err := env.editSvc.LotsForEdit(t.Context(), res.SourceTransaction.ID, src.ID, sec.ID)
		if _, ok := errors.AsType[*account.AccountClosedError](err); !ok {
			t.Errorf("error = %v, want an AccountClosedError", err)
		}
	})
	t.Run("in the transaction of a caller", func(t *testing.T) {
		before := editLotsState(t, env)
		err := env.svc.runInTx(t.Context(), func(b *Service) error {
			_, err := NewEditService(b).LotsForEdit(t.Context(), sell.ID, src.ID, sec.ID)
			return err
		})
		if err == nil || !strings.Contains(err.Error(), "transaction of a caller") {
			t.Errorf("error = %v, want a refusal to join the transaction", err)
		}
		if editLotsState(t, env) != before {
			t.Error("a refused read wrote to the file")
		}
	})
	t.Run("a row that is not on file", func(t *testing.T) {
		if _, err := env.editSvc.LotsForEdit(t.Context(), types.NewID(), src.ID, sec.ID); err == nil {
			t.Error("LotsForEdit of a row that is not on file gave no error")
		}
	})
	t.Run("a buy: its own lot goes, and it took nothing", func(t *testing.T) {
		other := createSec(t, env.secRepo, "LFEB")
		first, err := env.svc.Buy(t.Context(), src.ID, other.ID, date, types.MustNewQuantity("3"), nil, &price, types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("Buy() error = %v", err)
		}
		second, err := env.svc.Buy(t.Context(), src.ID, other.ID, date.AddDays(1), types.MustNewQuantity("4"), nil, &price, types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("Buy() error = %v", err)
		}
		read, err := env.editSvc.LotsForEdit(t.Context(), second.ID, src.ID, other.ID)
		lots, taken := read.Lots, read.Taken
		if err != nil {
			t.Fatalf("LotsForEdit() error = %v", err)
		}
		if len(taken) != 0 || len(lots) != 1 || lots[0].SourceTransactionID != first.ID {
			t.Errorf("lots = %v, taken = %v; want only the lot of the first buy, and nothing taken", lots, taken)
		}
	})
}
