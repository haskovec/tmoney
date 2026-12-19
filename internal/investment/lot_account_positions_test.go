package investment

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// HIGH-15: the lots are the only record of what a lot-tracked account holds.
// The heals and the splits also stored a position for it, and no sale,
// transfer, merger, edit or delete of a lot kept that copy current. A holding
// that was gone then still blocked a hide, showed in a split preview, and got
// the next split.

// assertNoPositionRows fails when an account that tracks lots has a position.
func assertNoPositionRows(t *testing.T, env *testCAServiceEnv, accts ...types.ID) {
	t.Helper()
	for _, acct := range accts {
		rows, err := env.positionRepo.ListByAccount(acct, false)
		if err != nil {
			t.Fatalf("ListByAccount() error = %v", err)
		}
		for _, p := range rows {
			t.Errorf("account %s tracks lots and has a position of %s shares in %s", acct, p.Shares, p.SecurityID)
		}
	}
}

// healAll does what a start of the app does.
func healAll(t *testing.T, env *testCAServiceEnv) {
	t.Helper()
	if _, err := env.invSvc.HealAllAccounts(); err != nil {
		t.Fatalf("HealAllAccounts() error = %v", err)
	}
}

func (env *testCAServiceEnv) securityService() *security.Service {
	return security.NewService(env.secRepo, env.db,
		security.WithLotChecker(env.lotRepo), security.WithPositionChecker(env.positionRepo))
}

func TestLotAccount_NothingLeftWhenTheSharesAreGone(t *testing.T) {
	t.Parallel()
	d, later := day(time.March, 1), day(time.March, 4)
	ten := bq("10")
	for _, tc := range []struct {
		name  string
		empty func(t *testing.T, env *testCAServiceEnv, acct, sec types.ID, lot *Lot) error
	}{
		{"sale", func(t *testing.T, env *testCAServiceEnv, acct, sec types.ID, lot *Lot) error {
			p := bm("110")
			_, err := env.invSvc.Sell(acct, sec, later, ten, nil, &p, types.ZeroMoney, "", []SellLotAllocation{{LotID: lot.ID, Shares: ten}})
			return err
		}},
		{"fee liquidation", func(t *testing.T, env *testCAServiceEnv, acct, sec types.ID, lot *Lot) error {
			p := bm("110")
			_, err := env.invSvc.FeeLiquidation(acct, sec, later, ten, nil, &p, types.ZeroMoney, "", nil)
			return err
		}},
		{"delete of the buy", func(t *testing.T, env *testCAServiceEnv, acct, sec types.ID, lot *Lot) error {
			return env.invSvc.DeleteTransaction(lot.SourceTransactionID)
		}},
		{"edit of the buy to another security", func(t *testing.T, env *testCAServiceEnv, acct, sec types.ID, lot *Lot) error {
			p := bm("100")
			_, err := env.editSvc.UpdateBuy(lot.SourceTransactionID, acct, createSec(t, env.secRepo, "UMBR").ID, d, ten, nil, &p, types.ZeroMoney, "")
			return err
		}},
		{"merger", func(t *testing.T, env *testCAServiceEnv, acct, sec types.ID, lot *Lot) error {
			_, err := env.caSvc.Merger(sec, createSec(t, env.secRepo, "UMBR").ID, later, MergerParams{ExchangeRatio: paramDec("1")})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, acct, sec := basisEnv(t)
			lot := basisBuy(t, env, acct, sec, d, ten, bm("100"))
			healAll(t, env)
			assertNoPositionRows(t, env, acct)
			if err := tc.empty(t, env, acct, sec, lot); err != nil {
				t.Fatalf("%s: error = %v", tc.name, err)
			}

			now, err := env.invSvc.SharesBySecurity(sec)
			if err != nil || len(now) != 0 {
				t.Errorf("SharesBySecurity() = %v, %v; want none", now, err)
			}
			before, err := env.invSvc.SharesBySecurityAsOf(sec, later)
			if err != nil || len(before) != 0 {
				t.Errorf("SharesBySecurityAsOf() = %v, %v; want none", before, err)
			}
			if tc.name != "merger" { // one action for each security is enough here
				runSplit(t, env, sec, later, 2, 1)
			}
			healAll(t, env)
			assertNoPositionRows(t, env, acct)
			if tc.name == "merger" { // it hid the security already
				if err := env.securityService().Unhide(sec); err != nil {
					t.Fatalf("Unhide() error = %v", err)
				}
			}
			if err := env.securityService().Hide(sec); err != nil {
				t.Errorf("Hide() error = %v, want the security hidden", err)
			}
		})
	}

	t.Run("transfer to another account", func(t *testing.T) {
		env, acct, sec := basisEnv(t)
		dest := createLotTrackingAccount(t, env.accountRepo, "Cedar Retirement IRA").ID
		lot := basisBuy(t, env, acct, sec, d, ten, bm("100"))
		healAll(t, env)
		if _, err := env.invSvc.TransferShares(acct, dest, sec, later, ten, "", []SellLotAllocation{{LotID: lot.ID, Shares: ten}}); err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}
		now, err := env.invSvc.SharesBySecurity(sec)
		if err != nil || len(now) != 1 || now[0].AccountID != dest || !now[0].Shares.Equal(ten) {
			t.Errorf("SharesBySecurity() = %v, %v; want 10 in the destination only", now, err)
		}
		assertNoPositionRows(t, env, acct, dest)
	})
}

// With every row deleted, a lot-tracked account is empty, so its security and
// the account itself can be deleted.
func TestLotAccount_DeleteWhenItsRowsAreGone(t *testing.T) {
	t.Parallel()
	env := createCATestEnv(t)
	acct := createLotTrackingAccount(t, env.accountRepo, "Cedar Retirement IRA").ID
	sec := createSec(t, env.secRepo, "ACME").ID
	txn := enterBuy(t, env, acct, sec, day(time.March, 1), "10", "100")
	healAll(t, env)
	if err := env.invSvc.DeleteTransaction(txn.ID); err != nil {
		t.Fatalf("DeleteTransaction() error = %v", err)
	}
	if err := env.securityService().Delete(sec); err != nil {
		t.Errorf("delete of the security: error = %v", err)
	}
	if err := env.accountRepo.Delete(acct); err != nil {
		t.Errorf("delete of the account: error = %v", err)
	}
}

// The switch to lots removes the positions, and the switch back writes them
// again from the ledger.
func TestLotAccount_SwitchMovesThePositions(t *testing.T) {
	t.Parallel()
	env := createCATestEnv(t)
	acct := createInvAccount(t, env.accountRepo, "Cedar Retirement IRA").ID
	sec := createSec(t, env.secRepo, "ACME").ID
	enterBuy(t, env, acct, sec, day(time.March, 1), "10", "100")
	enterBuy(t, env, acct, sec, day(time.March, 4), "30", "120")

	if _, err := env.invSvc.EnableLots(acct, LotMethodFIFO, false); err != nil {
		t.Fatalf("EnableLots(preview) error = %v", err)
	}
	if rows, err := env.positionRepo.ListByAccount(acct, false); err != nil || len(rows) != 1 {
		t.Fatalf("positions after the preview = %d, %v; want 1", len(rows), err)
	}
	if _, err := env.invSvc.EnableLots(acct, LotMethodFIFO, true); err != nil {
		t.Fatalf("EnableLots() error = %v", err)
	}
	assertNoPositionRows(t, env, acct)
	if _, err := env.invSvc.DisableLots(acct, true); err != nil {
		t.Fatalf("DisableLots() error = %v", err)
	}
	pos, err := env.positionRepo.GetByAccountAndSecurity(acct, sec)
	if err != nil {
		t.Fatalf("GetByAccountAndSecurity() error = %v", err)
	}
	if !pos.Shares.Equal(bq("40")) || !pos.AverageCostPerShare.Equal(bm("115")) {
		t.Errorf("position = %s @ %s, want 40 @ 115", pos.Shares, pos.AverageCostPerShare)
	}
}

// A lot that a split rounds to 0 shares refuses the split, and nothing is
// written (LOW-10). The rebuild of the position refused it before.
func TestSplit_LotThatRoundsToZeroShares(t *testing.T) {
	t.Parallel()
	d := day(time.March, 1)
	env, acct, sec := basisEnv(t)
	tiny := enterBuy(t, env, acct, sec, d, "0.00000004", "1000000")
	whole := enterBuy(t, env, acct, sec, d, "10", "100")
	assertRefused := func(err error) {
		t.Helper()
		if _, ok := errors.AsType[*UnstorableLotSharesError](err); !ok {
			t.Errorf("error = %v, want an UnstorableLotSharesError", err)
		}
		assertLotOf(t, env, tiny, "0.00000004 of 0.00000004 @ 1000000.0000")
		assertLotOf(t, env, whole, "10 of 10 @ 100.0000")
		assertStoredPrice(t, env, sec, d, "1000000.0000")
	}
	_, err := env.caSvc.Split(sec, day(time.June, 3), SplitParams{Numerator: 1, Denominator: 10})
	assertRefused(err)
	if actions, err := env.caRepo.ListBySecurity(sec); err != nil || len(actions) != 0 {
		t.Errorf("recorded actions = %d, %v; want none", len(actions), err)
	}

	// A split dated before the lots does not touch them, so split-lot can run.
	runSplit(t, env, sec, day(time.February, 1), 1, 10)
	lots, err := env.lotRepo.ListBySourceTransaction(tiny.ID)
	if err != nil || len(lots) != 1 {
		t.Fatalf("ListBySourceTransaction() = %d lots, %v", len(lots), err)
	}
	_, err = env.caSvc.SplitLot(lots[0].ID, SplitParams{Numerator: 1, Denominator: 10})
	assertRefused(err)
}

// The reversal of a spin-off gives the lots their cost back, and writes no
// position.
func TestLotAccount_ReverseSpinOff(t *testing.T) {
	t.Parallel()
	env, acct, sec := basisEnv(t)
	buy := enterBuy(t, env, acct, sec, day(time.March, 1), "10", "100")
	healAll(t, env)
	child := createSec(t, env.secRepo, "UMBR").ID
	ca, err := env.caSvc.SpinOff(sec, child, day(time.June, 3), SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}, bm("20"))
	if err != nil {
		t.Fatalf("SpinOff() error = %v", err)
	}
	assertLotOf(t, env, buy, "10 of 10 @ 80.0000")
	assertNoPositionRows(t, env, acct)
	if err := env.caSvc.DeleteAction(ca.ID); err != nil {
		t.Fatalf("DeleteAction() error = %v", err)
	}
	assertLotOf(t, env, buy, "10 of 10 @ 100.0000")
	assertNoPositionRows(t, env, acct)
}

// After each write, whatever it was: an account that tracks lots has no
// position, and the share queries, the hide check and the portfolio view agree
// on who holds what.
func TestLotAccountPositions_Property(t *testing.T) {
	t.Parallel()
	env := createCATestEnv(t)
	cases := uint64(14)
	if testing.Short() {
		cases = 5
	}
	done := make(map[string]int)
	for seed := range cases {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) { runLotAccountPositions(t, env, seed, done) })
	}
	if t.Failed() || testing.Short() {
		return
	}
	// A refused write is fine, but each kind must work at least once.
	for _, op := range lotAccountOps {
		if done[op] == 0 {
			t.Errorf("no %q was written in any case", op)
		}
	}
}

var lotAccountOps = []string{"buy", "sell", "transfer", "edit", "delete", "heal", "split", "split-lot", "merger", "switch"}

func runLotAccountPositions(t *testing.T, env *testCAServiceEnv, seed uint64, done map[string]int) {
	rng := rand.New(rand.NewPCG(seed, 0x484947483135))
	accts := []types.ID{
		createLotTrackingAccount(t, env.accountRepo, fmt.Sprintf("Maple Invest %d", seed)).ID,
		createLotTrackingAccount(t, env.accountRepo, fmt.Sprintf("Cedar Retirement %d", seed)).ID,
		createInvAccount(t, env.accountRepo, fmt.Sprintf("Birch Savings Plan %d", seed)).ID,
	}
	secs := []types.ID{
		createSec(t, env.secRepo, fmt.Sprintf("LAA%03d", seed)).ID,
		createSec(t, env.secRepo, fmt.Sprintf("LAB%03d", seed)).ID,
	}
	view, hide := NewHoldingsRepository(env.db), env.securityService()

	// shares gives a count to remove and, for an account with lots, where from.
	shares := func(acct, sec types.ID) (types.Quantity, []SellLotAllocation) {
		lots, err := env.lotRepo.ListByAccountAndSecurity(acct, sec, false)
		if err != nil {
			t.Fatalf("ListByAccountAndSecurity() error = %v", err)
		}
		if len(lots) > 0 {
			lot := lots[rng.IntN(len(lots))]
			n := lot.Shares // often all of it: an empty account is the point
			if rng.IntN(3) == 0 {
				n = types.NewQuantityFromDecimal(n.Decimal().Div(bq("2").Decimal()).Round(8))
			}
			return n, []SellLotAllocation{{LotID: lot.ID, Shares: n}}
		}
		pos, err := env.positionRepo.GetByAccountAndSecurity(acct, sec)
		if err != nil {
			t.Fatalf("GetByAccountAndSecurity() error = %v", err)
		}
		return pos.Shares, nil
	}

	for step := range 24 {
		op := lotAccountOps[rng.IntN(len(lotAccountOps))]
		if step < 3 {
			op = "buy"
		}
		acct, sec := accts[rng.IntN(len(accts))], secs[rng.IntN(len(secs))]
		date := day(time.March, 1).AddDays(step)
		p := bm(fmt.Sprintf("%d", 20+rng.IntN(80)))
		var err error
		switch op {
		case "buy":
			_, err = env.invSvc.Buy(acct, sec, date, bq(fmt.Sprintf("%d", 1+rng.IntN(20))), nil, &p, types.ZeroMoney, "")
		case "sell":
			n, allocs := shares(acct, sec)
			_, err = env.invSvc.Sell(acct, sec, date, n, nil, &p, types.ZeroMoney, "", allocs)
		case "transfer":
			n, allocs := shares(acct, sec)
			_, err = env.invSvc.TransferShares(acct, accts[rng.IntN(len(accts))], sec, date, n, "", allocs)
		case "edit", "delete":
			rows, lerr := env.invRepo.ListByAccount(acct, TransactionFilter{})
			if lerr != nil {
				t.Fatalf("ListByAccount() error = %v", lerr)
			}
			if len(rows) == 0 {
				continue
			}
			row := rows[rng.IntN(len(rows))]
			if op == "delete" {
				err = env.invSvc.DeleteTransaction(row.ID)
			} else {
				_, err = env.editSvc.UpdateBuy(row.ID, accts[rng.IntN(len(accts))], sec, row.Date, bq("7"), nil, &p, types.ZeroMoney, "")
			}
		case "heal":
			healAll(t, env)
		case "split":
			_, err = env.caSvc.Split(sec, date, SplitParams{Numerator: 2, Denominator: 1})
		case "split-lot":
			lots, lerr := env.lotRepo.ListByAccountAndSecurity(acct, sec, false)
			if lerr != nil {
				t.Fatalf("ListByAccountAndSecurity() error = %v", lerr)
			}
			if len(lots) == 0 {
				continue
			}
			_, err = env.caSvc.SplitLot(lots[0].ID, SplitParams{Numerator: 2, Denominator: 1})
		case "merger":
			if rng.IntN(3) > 0 {
				continue // it stops most later edits of both securities
			}
			_, err = env.caSvc.Merger(secs[0], secs[1], date, MergerParams{ExchangeRatio: paramDec("1")})
		case "switch":
			a, gerr := env.accountRepo.GetByID(acct)
			if gerr != nil {
				t.Fatalf("GetByID() error = %v", gerr)
			}
			if a.TrackLots {
				_, err = env.invSvc.DisableLots(acct, true)
			} else {
				_, err = env.invSvc.EnableLots(acct, LotMethodFIFO, true)
			}
		}
		if err == nil {
			done[op]++
		}

		holds := make(map[types.ID]map[types.ID]string) // security, account, shares
		for _, id := range accts {
			a, err := env.accountRepo.GetByID(id)
			if err != nil {
				t.Fatalf("GetByID() error = %v", err)
			}
			if a.TrackLots {
				assertNoPositionRows(t, env, id)
			}
			rows, err := view.ListByAccount(id)
			if err != nil {
				t.Fatalf("holdings view: %v", err)
			}
			for _, h := range rows {
				if holds[h.SecurityID] == nil {
					holds[h.SecurityID] = make(map[types.ID]string)
				}
				holds[h.SecurityID][id] = h.TotalShares.String()
			}
		}
		for _, id := range secs {
			got := make(map[types.ID]string)
			list, err := env.invSvc.SharesBySecurity(id)
			if err != nil {
				t.Fatalf("SharesBySecurity() error = %v", err)
			}
			for _, s := range list {
				got[s.AccountID] = s.Shares.String()
			}
			if want := holds[id]; fmt.Sprint(got) != fmt.Sprint(want) && len(got)+len(want) > 0 {
				t.Errorf("SharesBySecurity() = %v, the view has %v", got, want)
			}
			if sec, err := env.secRepo.GetByID(id); err != nil {
				t.Fatalf("GetByID() error = %v", err)
			} else if sec.Hidden { // by a merger
				if err := hide.Unhide(id); err != nil {
					t.Fatalf("Unhide() error = %v", err)
				}
			}
			err = hide.Hide(id)
			if _, held := errors.AsType[*security.HasOpenPositionsError](err); held != (len(holds[id]) > 0) {
				t.Errorf("Hide() error = %v, but the view has %v", err, holds[id])
			}
			if err == nil {
				if err := hide.Unhide(id); err != nil {
					t.Fatalf("Unhide() error = %v", err)
				}
			}
		}
		if t.Failed() {
			t.Fatalf("after step %d, %s: error = %v", step, op, err)
		}
	}
}

// A sale, a fee liquidation or a transfer cannot take shares from a lot that a
// later row opened. Nothing checked it: the row was written, and the replay for
// the copied position then refused every later write of the holding.
func TestLotRemoval_BeforeTheLotWasOpened(t *testing.T) {
	t.Parallel()
	bought, moved := day(time.March, 1), day(time.June, 3)
	p, five := bm("110"), bq("5")
	removals := map[string]func(env *testCAServiceEnv, from, to, sec types.ID, date types.Date, lot types.ID) error{
		"sell": func(env *testCAServiceEnv, from, _, sec types.ID, date types.Date, lot types.ID) error {
			_, err := env.invSvc.Sell(from, sec, date, five, nil, &p, types.ZeroMoney, "", []SellLotAllocation{{LotID: lot, Shares: five}})
			return err
		},
		"fee liquidation": func(env *testCAServiceEnv, from, _, sec types.ID, date types.Date, lot types.ID) error {
			_, err := env.invSvc.FeeLiquidation(from, sec, date, five, nil, &p, types.ZeroMoney, "", []SellLotAllocation{{LotID: lot, Shares: five}})
			return err
		},
		"transfer": func(env *testCAServiceEnv, from, to, sec types.ID, date types.Date, lot types.ID) error {
			_, err := env.invSvc.TransferShares(from, to, sec, date, five, "", []SellLotAllocation{{LotID: lot, Shares: five}})
			return err
		},
	}
	for name, remove := range removals {
		t.Run(name, func(t *testing.T) {
			env, acct, sec := basisEnv(t)
			dest := createLotTrackingAccount(t, env.accountRepo, "Cedar Retirement IRA").ID
			rows := func() (n int) {
				for _, id := range []types.ID{acct, dest} {
					list, err := env.invRepo.ListByAccount(id, TransactionFilter{})
					if err != nil {
						t.Fatalf("ListByAccount() error = %v", err)
					}
					n += len(list)
				}
				return n
			}
			// check expects a refusal on the day before opened, and no error on it.
			check := func(from, to types.ID, lot *Lot, opened types.Date) {
				t.Helper()
				before := rows()
				err := remove(env, from, to, sec, opened.AddDays(-1), lot.ID)
				later, ok := errors.AsType[*LotOpenedLaterError](err)
				if !ok || !later.Opened.Equal(opened) {
					t.Errorf("the day before: error = %v, want a LotOpenedLaterError for %s", err, opened)
				}
				if got := rows(); got != before {
					t.Errorf("rows = %d, want %d: the refused row was written", got, before)
				}
				if err := remove(env, from, to, sec, opened, lot.ID); err != nil {
					t.Errorf("on the day: error = %v", err)
				}
			}
			lot := basisBuy(t, env, acct, sec, bought, bq("20"), bm("100"))
			check(acct, dest, lot, bought)

			// A transferred lot keeps its purchase date, but the account holds
			// it only from the date of the transfer.
			res, err := env.invSvc.TransferShares(acct, dest, sec, moved, bq("10"), "", []SellLotAllocation{{LotID: lot.ID, Shares: bq("10")}})
			if err != nil {
				t.Fatalf("TransferShares() error = %v", err)
			}
			got, err := env.lotRepo.ListBySourceTransaction(res.DestinationTransaction.ID)
			if err != nil || len(got) != 1 || !got[0].PurchaseDate.Equal(bought) {
				t.Fatalf("transferred lots = %v, %v; want one bought on %s", got, err, bought)
			}
			check(dest, acct, got[0], moved)
			healAll(t, env)
		})
	}
}

// A fee liquidation with no allocation takes the oldest lots that were open on
// its date. The lot with the oldest purchase date can have come in later.
func TestFeeLiquidation_AutoAllocatesLotsOpenOnTheDate(t *testing.T) {
	t.Parallel()
	env, acct, sec := basisEnv(t)
	other := createLotTrackingAccount(t, env.accountRepo, "Cedar Retirement IRA").ID
	old := enterBuy(t, env, other, sec, day(time.January, 5), "10", "80")
	own := enterBuy(t, env, acct, sec, day(time.March, 1), "10", "100")
	later := enterBuy(t, env, acct, sec, day(time.May, 1), "10", "120")
	lots, err := env.lotRepo.ListBySourceTransaction(old.ID)
	if err != nil || len(lots) != 1 {
		t.Fatalf("ListBySourceTransaction() = %d, %v", len(lots), err)
	}
	res, err := env.invSvc.TransferShares(other, acct, sec, day(time.June, 3), bq("10"), "", []SellLotAllocation{{LotID: lots[0].ID, Shares: bq("10")}})
	if err != nil {
		t.Fatalf("TransferShares() error = %v", err)
	}

	p := bm("110")
	if _, err := env.invSvc.FeeLiquidation(acct, sec, day(time.April, 1), bq("4"), nil, &p, types.ZeroMoney, "", nil); err != nil {
		t.Fatalf("FeeLiquidation() error = %v", err)
	}
	assertLotOf(t, env, own, "6 of 10 @ 100.0000")
	assertLotOf(t, env, later, "10 of 10 @ 120.0000")
	assertLotOf(t, env, res.DestinationTransaction, "10 of 10 @ 80.0000")

	// Six shares are left from the lots open on April 1.
	_, err = env.invSvc.FeeLiquidation(acct, sec, day(time.April, 1), bq("7"), nil, &p, types.ZeroMoney, "", nil)
	if short, ok := errors.AsType[*InsufficientSharesError](err); !ok || !short.Available.Equal(bq("6")) {
		t.Errorf("error = %v, want an InsufficientSharesError with 6 available", err)
	}
	// Take those six, and the next one skips the closed lot.
	for _, tc := range []struct {
		date   types.Date
		shares string
	}{{day(time.April, 1), "6"}, {day(time.May, 1), "3"}} {
		if _, err := env.invSvc.FeeLiquidation(acct, sec, tc.date, bq(tc.shares), nil, &p, types.ZeroMoney, "", nil); err != nil {
			t.Fatalf("FeeLiquidation(%s on %s) error = %v", tc.shares, tc.date, err)
		}
	}
	assertLotOf(t, env, own, "0 of 10 @ 100.0000")
	assertLotOf(t, env, later, "7 of 10 @ 120.0000")
	// On June 3 the transferred lot is the oldest.
	if _, err := env.invSvc.FeeLiquidation(acct, sec, day(time.June, 3), bq("4"), nil, &p, types.ZeroMoney, "", nil); err != nil {
		t.Fatalf("FeeLiquidation() error = %v", err)
	}
	assertLotOf(t, env, res.DestinationTransaction, "6 of 10 @ 80.0000")
}

// The rebuild is the repair tool, so it also removes a position that it finds
// on an account that tracks lots. The other accounts keep theirs.
func TestRebuildPositions_RemovesThePositionOfALotAccount(t *testing.T) {
	t.Parallel()
	env, acct, sec := basisEnv(t)
	plain := createInvAccount(t, env.accountRepo, "Cedar Retirement IRA").ID
	for _, id := range []types.ID{acct, plain} {
		enterBuy(t, env, id, sec, day(time.March, 1), "10", "100")
	}
	stale := NewPositionWithShares(acct, sec, bq("10"), bm("100"))
	if err := env.positionRepo.CreateOrUpdate(&stale); err != nil {
		t.Fatalf("CreateOrUpdate() error = %v", err)
	}
	res, err := env.invSvc.RebuildPositions(acct)
	if err != nil || res.PositionsRecomputed != 0 {
		t.Fatalf("RebuildPositions() = %+v, %v; want no position recomputed", res, err)
	}
	assertNoPositionRows(t, env, acct)
	if pos, err := env.positionRepo.GetByAccountAndSecurity(plain, sec); err != nil || !pos.Shares.Equal(bq("10")) {
		t.Errorf("position of the other account = %v, %v; want 10 shares", pos, err)
	}
}

// The automatic selection (ListOpenOn) and the check of a named lot
// (lotOpenedOn) have one rule: the later of the purchase date and the date of
// the row that opened the lot. The row of a transfer is later. The row of a
// spin-off that was dated before the parent's buy is earlier (HIGH-17), and an
// old version could leave a lot with no row.
func TestLotRemoval_OneRuleForTheDate(t *testing.T) {
	t.Parallel()
	env, acct, sec := basisEnv(t)
	bought := day(time.March, 5)
	for _, tc := range []struct {
		name   string
		source types.Date // zero for no row
		first  types.Date // the first date that can use the lot
	}{
		{"row on the purchase date", bought, bought},
		{"row later", day(time.March, 8), day(time.March, 8)},
		{"row earlier", day(time.March, 2), bought},
		{"no row", types.ZeroDate, bought},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := types.NewID()
			if !tc.source.IsZero() {
				row := NewTransactionWithSecurity(acct, tc.source, TransactionTypeExchange, bm("1000"), sec, bq("10"))
				if err := env.invRepo.Create(row); err != nil {
					t.Fatalf("Create(row) error = %v", err)
				}
				source = row.ID
			}
			lot := NewLot(acct, sec, bq("10"), bm("100"), bought, source)
			if err := env.lotRepo.Create(&lot); err != nil {
				t.Fatalf("Create(lot) error = %v", err)
			}
			for d := day(time.March, 1); !d.After(day(time.March, 10)); d = d.AddDays(1) {
				want := !d.Before(tc.first)
				lots, err := env.valSvc.ListOpenLotsOn(acct, sec, d)
				if err != nil {
					t.Fatalf("ListOpenLotsOn() error = %v", err)
				}
				if got := slices.ContainsFunc(lots, func(l *Lot) bool { return l.ID == lot.ID }); got != want {
					t.Errorf("ListOpenLotsOn(%s) has the lot = %v, want %v", d, got, want)
				}
				_, err = env.invSvc.allocatedLots(TransactionTypeSell, acct, sec, d, bq("1"), []SellLotAllocation{{LotID: lot.ID, Shares: bq("1")}})
				if _, later := errors.AsType[*LotOpenedLaterError](err); later == want || (want && err != nil) {
					t.Errorf("allocatedLots(%s) error = %v, want the lot usable = %v", d, err, want)
				}
			}
		})
	}
}

// The catch-up gives a lot all of its splits or none. The second split here
// rounds the lot to 0 shares, and the lot kept the first one.
func TestCatchUpSplits_AllOrNone(t *testing.T) {
	t.Parallel()
	env, acct, sec := basisEnv(t)
	runSplit(t, env, sec, day(time.June, 3), 1, 2)
	runSplit(t, env, sec, day(time.September, 2), 1, 10)
	txn := enterBuy(t, env, acct, sec, day(time.March, 1), "0.00000005", "1000000")
	n, err := env.caSvc.CatchUpSplitsForTransaction(txn.ID)
	if _, ok := errors.AsType[*UnstorableLotSharesError](err); !ok || n != 0 {
		t.Errorf("CatchUpSplitsForTransaction() = %d, %v; want 0 and an UnstorableLotSharesError", n, err)
	}
	assertLotOf(t, env, txn, "0.00000005 of 0.00000005 @ 1000000.0000")
}

// The rebuild of an account that tracks lots repairs the lots of a security
// with no corporate action, and reports the others as skipped, once each.
func TestRebuildPositions_LotAccountCountsWhatItSkips(t *testing.T) {
	t.Parallel()
	env, acct, sec := basisEnv(t)
	clean := createSec(t, env.secRepo, "UMBR").ID
	damaged := make(map[types.ID]*Lot)
	for _, id := range []types.ID{sec, clean} {
		basisBuy(t, env, acct, id, day(time.March, 1), bq("10"), bm("100"))
		damaged[id] = basisBuy(t, env, acct, id, day(time.March, 4), bq("10"), bm("100"))
	}
	runSplit(t, env, sec, day(time.February, 1), 2, 1) // before the lots: they do not change
	for _, lot := range damaged {
		if err := env.lotRepo.UpdateSharesAndClosed(lot.ID, bq("3"), false); err != nil {
			t.Fatalf("UpdateSharesAndClosed() error = %v", err)
		}
	}
	res, err := env.invSvc.RebuildPositions(acct)
	if err != nil {
		t.Fatalf("RebuildPositions() error = %v", err)
	}
	if res.LotsRecomputed != 1 || res.PositionsRecomputed != 0 || res.SkippedSecurities != 1 || !res.HasCorporateActions {
		t.Errorf("RebuildPositions() = %+v, want 1 lot recomputed and 1 security skipped", res)
	}
	for id, want := range map[types.ID]string{clean: "10", sec: "3"} {
		lot, err := env.lotRepo.GetByID(damaged[id].ID)
		if err != nil || lot.Shares.String() != want {
			t.Errorf("lot shares = %v, %v; want %s", lot, err, want)
		}
	}
}

// A write first repairs the lots of its security from the junction records, as
// it repairs the position of an account that does not track lots.
func TestSell_AutoHealsDesyncedLot(t *testing.T) {
	t.Parallel()
	env, acct, sec := basisEnv(t)
	lot := basisBuy(t, env, acct, sec, day(time.March, 1), bq("10"), bm("100"))
	basisSell(t, env, acct, sec, day(time.March, 4), lot.ID, bq("4"), bm("110"))
	if err := env.lotRepo.UpdateSharesAndClosed(lot.ID, types.ZeroQuantity, true); err != nil {
		t.Fatalf("UpdateSharesAndClosed() error = %v", err)
	}
	// Six of the ten shares are left, and the damaged lot had none.
	basisSell(t, env, acct, sec, day(time.March, 5), lot.ID, bq("6"), bm("110"))
	got, err := env.lotRepo.GetByID(lot.ID)
	if err != nil || !got.Shares.IsZero() || !got.Closed {
		t.Errorf("lot = %+v, %v; want it sold out and closed", got, err)
	}
}
