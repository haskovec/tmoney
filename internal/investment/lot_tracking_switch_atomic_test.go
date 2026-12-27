package investment

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// HIGH-13. EnableLots writes the lots, then their junction rows, then the
// account's TrackLots flag. DisableLots clears the flag, deletes the junction
// rows and the lots, and then rebuilds the average-cost positions from the
// ledger. Each step committed on its own, so a failure part way left:
//
//   - after EnableLots: lots with the flag still off. The account still showed
//     average cost, and a retry was refused because the account "already has"
//     lots.
//   - after DisableLots: no lots, no flag, and positions that the rebuild did
//     not write. The lot cost basis was gone for good.
//
// Each switch now runs in one transaction: it does all of its work or none.
//
// The tests make the LAST write of each switch fail, so every write before it
// must be undone. Two faults stand in for any failure:
//
//   - a second account with the same name: account.Repository.Update refuses
//     the flag write with a DuplicateError (the column has no UNIQUE
//     constraint since migration 021, so a damaged file can hold one).
//   - a sell that removes more shares than the account holds: the rebuild of
//     DisableLots refuses with LedgerShortOfSharesError. HIGH-14 shows a real
//     way to get such a ledger (a same-day sell that replays before its buy).

// lotSwitchTables returns every row of the tables that the two switches read
// or write.
func lotSwitchTables(t *testing.T, database *db.DB) string {
	t.Helper()
	var b strings.Builder
	for _, table := range []string{
		"accounts",
		"investment_transactions",
		"investment_lots",
		"investment_transaction_lots",
		"investment_positions",
	} {
		fmt.Fprintf(&b, "%s:\n", table)
		for _, row := range dumpTable(t, database, table) {
			fmt.Fprintf(&b, "  %s\n", row)
		}
	}
	return b.String()
}

// assertLotSwitchTables fails the test when the tables are not as want.
func assertLotSwitchTables(t *testing.T, database *db.DB, want, when string) {
	t.Helper()
	if got := lotSwitchTables(t, database); got != want {
		t.Fatalf("%s: the tables changed\n--- want\n%s--- got\n%s", when, want, got)
	}
}

// addAccountNameTwin writes a second account with the name of acct, past the
// repository's check, so that the next Update of acct fails. It returns the
// ID of the twin, for removeAccount.
func addAccountNameTwin(t *testing.T, database *db.DB, name string) types.ID {
	t.Helper()
	id := types.NewID()
	if _, err := database.Conn().ExecContext(t.Context(),
		`INSERT INTO accounts (id, name, type, opening_date) VALUES (CAST(? AS UUID), ?, 'checking', DATE '2000-01-01')`,
		id.String(), name,
	); err != nil {
		t.Fatalf("add the account name twin: %v", err)
	}
	return id
}

func removeAccount(t *testing.T, database *db.DB, id types.ID) {
	t.Helper()
	if _, err := database.Conn().ExecContext(t.Context(), `DELETE FROM accounts WHERE id = CAST(? AS UUID)`, id.String()); err != nil {
		t.Fatalf("remove account %s: %v", id, err)
	}
}

// setRowShares writes shares on an investment row, past every check.
func setRowShares(t *testing.T, database *db.DB, id types.ID, shares string) {
	t.Helper()
	if _, err := database.Conn().ExecContext(t.Context(),
		`UPDATE investment_transactions SET shares = CAST(? AS DECIMAL(19, 8)) WHERE id = CAST(? AS UUID)`,
		shares, id.String(),
	); err != nil {
		t.Fatalf("set the shares of row %s: %v", id, err)
	}
}

// lotKeys gives each lot as the fields that a backfill decides, sorted, so
// that a plan's lots compare with the stored ones (their IDs differ).
func lotKeys(lots []*Lot) []string {
	out := make([]string, len(lots))
	for i, l := range lots {
		out[i] = fmt.Sprintf("%s %s original=%s shares=%s cost=%s closed=%v",
			l.SecurityID, l.PurchaseDate, l.OriginalShares, l.Shares, l.CostPerShare, l.Closed)
	}
	slices.Sort(out)
	return out
}

// positionKeys gives each position of the account as its security, shares and
// average cost, sorted.
func positionKeys(t *testing.T, env *testServiceEnv, accountID types.ID) []string {
	t.Helper()
	positions, err := env.positionRepo.ListByAccount(t.Context(), accountID, false)
	if err != nil {
		t.Fatalf("ListByAccount(): %v", err)
	}
	out := make([]string, len(positions))
	for i, p := range positions {
		out[i] = fmt.Sprintf("%s shares=%s avg=%s", p.SecurityID, p.Shares, p.AverageCostPerShare)
	}
	slices.Sort(out)
	return out
}

// lotSwitchLedger is a random average-cost ledger: buys and sells of one to
// three securities, some on the same day, with at least one sell.
type lotSwitchLedger struct {
	sells []types.ID // the sell rows, for the ledger fault
}

func buildLotSwitchLedger(t *testing.T, env *testServiceEnv, rng *rand.Rand, accountID types.ID, tickerPrefix string) lotSwitchLedger {
	t.Helper()
	secs := make([]*security.Security, 1+rng.IntN(3))
	for i := range secs {
		secs[i] = createSec(t, env.secRepo, fmt.Sprintf("%s%d", tickerPrefix, i))
	}
	held := make([]int, len(secs))
	day := types.NewDate(2024, time.January, 2)
	var ledger lotSwitchLedger

	sell := func(s, n int) {
		price := types.MustNewMoney(fmt.Sprintf("%d.%02d", 5+rng.IntN(300), rng.IntN(100)))
		txn, err := env.svc.Sell(t.Context(), accountID, secs[s].ID, day, types.MustNewQuantity(fmt.Sprint(n)), nil, &price, types.ZeroMoney, "", nil)
		if err != nil {
			t.Fatalf("Sell(%d of %s on %s): %v", n, secs[s].Ticker, day, err)
		}
		held[s] -= n
		ledger.sells = append(ledger.sells, txn.ID)
	}

	for range 4 + rng.IntN(8) {
		if rng.IntN(3) != 0 {
			day = day.AddDays(1 + rng.IntN(20)) // else the same day as the last row
		}
		s := rng.IntN(len(secs))
		if held[s] > 0 && rng.IntN(5) < 2 {
			sell(s, 1+rng.IntN(held[s]))
			continue
		}
		n := 1 + rng.IntN(20)
		price := types.MustNewMoney(fmt.Sprintf("%d.%02d", 5+rng.IntN(300), rng.IntN(100)))
		if _, err := env.svc.Buy(t.Context(), accountID, secs[s].ID, day, types.MustNewQuantity(fmt.Sprint(n)), nil, &price, types.ZeroMoney, ""); err != nil {
			t.Fatalf("Buy(%d of %s on %s): %v", n, secs[s].Ticker, day, err)
		}
		held[s] += n
	}
	if len(ledger.sells) == 0 {
		for s := range secs {
			if held[s] > 0 {
				day = day.AddDays(1)
				sell(s, 1)
				break
			}
		}
	}
	if len(ledger.sells) == 0 {
		t.Fatal("the ledger has no sell")
	}
	return ledger
}

// TestLotTrackingSwitch_Atomic_Property builds a random average-cost ledger
// and switches lot tracking on and off. Before each switch it makes the last
// write fail: the switch must return the error and write nothing, and once
// the fault is gone the same switch must work. On success, EnableLots stores
// exactly the lots that its preview planned, and DisableLots gives back the
// average-cost positions that the ledger had before EnableLots.
func TestLotTrackingSwitch_Atomic_Property(t *testing.T) {
	t.Parallel()
	cases := uint64(16)
	if testing.Short() {
		cases = 4
	}
	for seed := range cases {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			runLotTrackingSwitch(t, seed)
		})
	}
}

func runLotTrackingSwitch(t *testing.T, seed uint64) {
	rng := rand.New(rand.NewPCG(seed, 0x48494748313300))
	env := createFullTestService(t)
	acct := createInvAccount(t, env.accountRepo, "Brokerage")
	ledger := buildLotSwitchLedger(t, env, rng, acct.ID, fmt.Sprintf("SW%02d", seed))
	method := []LotMethod{LotMethodFIFO, LotMethodLIFO, LotMethodHIFO}[rng.IntN(3)]
	averageCost := positionKeys(t, env, acct.ID)
	before := lotSwitchTables(t, env.db)

	// The preview writes nothing.
	preview, err := env.svc.EnableLots(t.Context(), acct.ID, method, false)
	if err != nil {
		t.Fatalf("EnableLots() preview: %v", err)
	}
	if preview.Applied || preview.Plan == nil {
		t.Fatalf("EnableLots() preview = Applied %v, plan %v; want not applied, a plan", preview.Applied, preview.Plan)
	}
	assertLotSwitchTables(t, env.db, before, "after the enable preview")

	// EnableLots, with the flag write refused.
	twin := addAccountNameTwin(t, env.db, acct.Name)
	faulted := lotSwitchTables(t, env.db)
	res, err := env.svc.EnableLots(t.Context(), acct.ID, method, true)
	if _, ok := errors.AsType[*dberrors.DuplicateError](err); !ok {
		t.Fatalf("EnableLots() with the flag write refused = %v, %v; want a DuplicateError", res, err)
	}
	if res != nil {
		t.Errorf("EnableLots() with the flag write refused gave a result %+v, want nil", res)
	}
	assertLotSwitchTables(t, env.db, faulted, "after the refused enable")
	removeAccount(t, env.db, twin)
	assertLotSwitchTables(t, env.db, before, "after the enable fault was removed")

	// The retry works, and stores the plan of the preview.
	res, err = env.svc.EnableLots(t.Context(), acct.ID, method, true)
	if err != nil {
		t.Fatalf("EnableLots() retry: %v", err)
	}
	if !res.Applied {
		t.Fatal("EnableLots() retry: Applied = false, want true")
	}
	stored, err := env.lotRepo.ListAllByAccount(t.Context(), acct.ID)
	if err != nil {
		t.Fatalf("ListAllByAccount(): %v", err)
	}
	if got, want := lotKeys(stored), lotKeys(preview.Plan.Lots); !slices.Equal(got, want) {
		t.Fatalf("stored lots differ from the preview's plan\n--- want\n%s\n--- got\n%s", strings.Join(want, "\n"), strings.Join(got, "\n"))
	}
	if junctions, err := env.transactionLotRepo.CountByAccount(t.Context(), acct.ID); err != nil || junctions != len(preview.Plan.Junctions) {
		t.Fatalf("CountByAccount() = %d, %v; want %d junction rows", junctions, err, len(preview.Plan.Junctions))
	}
	if reloaded, err := env.accountRepo.GetByID(t.Context(), acct.ID); err != nil || !reloaded.TrackLots {
		t.Fatalf("after EnableLots(): TrackLots = %v, %v; want true", reloaded != nil && reloaded.TrackLots, err)
	}
	enabled := lotSwitchTables(t, env.db)

	// DisableLots, with its last write refused: the flag write (its first
	// write, so this one held before the fix too) or the rebuild.
	var undoFault func()
	var wantErr func(error) bool
	if rng.IntN(2) == 0 {
		twin := addAccountNameTwin(t, env.db, acct.Name)
		undoFault = func() { removeAccount(t, env.db, twin) }
		wantErr = func(err error) bool {
			_, ok := errors.AsType[*dberrors.DuplicateError](err)
			return ok
		}
	} else {
		row := ledger.sells[rng.IntN(len(ledger.sells))]
		txn, err := env.invRepo.GetByID(t.Context(), row)
		if err != nil {
			t.Fatalf("GetByID(%s): %v", row, err)
		}
		setRowShares(t, env.db, row, txn.Shares.Quantity.Add(types.MustNewQuantity("1000")).String())
		undoFault = func() { setRowShares(t, env.db, row, txn.Shares.Quantity.String()) }
		wantErr = func(err error) bool {
			_, ok := errors.AsType[*LedgerShortOfSharesError](err)
			return ok
		}
	}
	faulted = lotSwitchTables(t, env.db)
	dres, err := env.svc.DisableLots(t.Context(), acct.ID, true)
	if !wantErr(err) {
		t.Fatalf("DisableLots() with the last write refused = %+v, %v; want the fault's error", dres, err)
	}
	if dres != nil {
		t.Errorf("DisableLots() with the last write refused gave a result %+v, want nil", dres)
	}
	assertLotSwitchTables(t, env.db, faulted, "after the refused disable")
	undoFault()
	assertLotSwitchTables(t, env.db, enabled, "after the disable fault was removed")

	// The retry works, and gives back the average-cost positions.
	dres, err = env.svc.DisableLots(t.Context(), acct.ID, true)
	if err != nil {
		t.Fatalf("DisableLots() retry: %v", err)
	}
	if !dres.Applied || dres.LotsDeleted != len(preview.Plan.Lots) || dres.JunctionsDeleted != len(preview.Plan.Junctions) {
		t.Fatalf("DisableLots() retry = Applied %v, %d lots, %d junction rows deleted; want true, %d, %d",
			dres.Applied, dres.LotsDeleted, dres.JunctionsDeleted, len(preview.Plan.Lots), len(preview.Plan.Junctions))
	}
	if lots, err := env.lotRepo.ListAllByAccount(t.Context(), acct.ID); err != nil || len(lots) != 0 {
		t.Fatalf("after DisableLots(): %d lots, %v; want none", len(lots), err)
	}
	if junctions, err := env.transactionLotRepo.CountByAccount(t.Context(), acct.ID); err != nil || junctions != 0 {
		t.Fatalf("after DisableLots(): %d junction rows, %v; want none", junctions, err)
	}
	if reloaded, err := env.accountRepo.GetByID(t.Context(), acct.ID); err != nil || reloaded.TrackLots {
		t.Fatalf("after DisableLots(): TrackLots = %v, %v; want false", reloaded != nil && reloaded.TrackLots, err)
	}
	if got := positionKeys(t, env, acct.ID); !slices.Equal(got, averageCost) {
		t.Fatalf("positions after the round trip differ from the ledger's\n--- want\n%s\n--- got\n%s",
			strings.Join(averageCost, "\n"), strings.Join(got, "\n"))
	}
}

// TestLotTrackingSwitch_JoinsTheCallersTransaction calls each switch on a
// service bound to an open transaction, which is then rolled back. If the
// switch joined that transaction (runInTx), its writes go with the rollback;
// had it opened a second one, or written through the pool, they would stay.
func TestLotTrackingSwitch_JoinsTheCallersTransaction(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	acct := createInvAccount(t, env.accountRepo, "Brokerage")
	sec := createSec(t, env.secRepo, "JTX")
	p := types.MustNewMoney("100.00")
	mustBuy(t, env, acct.ID, sec.ID, types.NewDate(2024, time.January, 2), "10", &p)
	mustBuy(t, env, acct.ID, sec.ID, types.NewDate(2024, time.February, 2), "5", &p)
	sp := types.MustNewMoney("130.00")
	if _, err := env.svc.Sell(t.Context(), acct.ID, sec.ID, types.NewDate(2024, time.March, 2), types.MustNewQuantity("12"), nil, &sp, types.ZeroMoney, "", nil); err != nil {
		t.Fatalf("Sell(): %v", err)
	}

	rollBack := func(name string, fn func(b *Service) error) {
		t.Helper()
		before := lotSwitchTables(t, env.db)
		err := env.db.WithTx(t.Context(), func(tx db.Queryer) error {
			if err := fn(env.svc.InTx(tx)); err != nil {
				return err
			}
			return errRollbackOnPurpose
		})
		if !errors.Is(err, errRollbackOnPurpose) {
			t.Fatalf("%s in a rolled-back transaction: %v, want the deliberate rollback", name, err)
		}
		assertLotSwitchTables(t, env.db, before, name+" in a rolled-back transaction")
	}

	rollBack("EnableLots()", func(b *Service) error {
		res, err := b.EnableLots(t.Context(), acct.ID, LotMethodFIFO, true)
		if err == nil && !res.Applied {
			err = errors.New("not applied")
		}
		return err
	})

	if _, err := env.svc.EnableLots(t.Context(), acct.ID, LotMethodFIFO, true); err != nil {
		t.Fatalf("EnableLots(): %v", err)
	}
	rollBack("DisableLots()", func(b *Service) error {
		res, err := b.DisableLots(t.Context(), acct.ID, true)
		if err == nil && !res.Applied {
			err = errors.New("not applied")
		}
		return err
	})
}
