package investment

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/alpacahq/alpacadecimal"
	"github.com/haskovec/tmoney/internal/types"
)

// CRIT-08. A split or a spin-off changes the cost per share of each open lot in
// place, and a split also scales its shares. The realized gain of a sale made
// before the action must stay what it was; the lot must keep shares =
// original_shares − Σ lot_shares; and a delete of that sale must give the lot
// back its shares in the lot's units of today.

// basisEnv is a lot-tracked account with cash and one security.
func basisEnv(t *testing.T) (*testCAServiceEnv, types.ID, types.ID) {
	t.Helper()
	env := createCATestEnv(t)
	acct := createLotTrackingAccount(t, env.accountRepo, "Maple Invest Brokerage")
	sec := createSec(t, env.secRepo, "ACME")
	if _, err := env.invSvc.Deposit(acct.ID, types.NewDate(2024, time.January, 2), types.MustNewMoney("1000000.00"), ""); err != nil {
		t.Fatalf("Deposit() error = %v", err)
	}
	return env, acct.ID, sec.ID
}

// basisBuy buys shares at a price and returns the lot the buy opened.
func basisBuy(t *testing.T, env *testCAServiceEnv, acct, sec types.ID, date types.Date, shares types.Quantity, price types.Money) *Lot {
	t.Helper()
	txn, err := env.invSvc.Buy(acct, sec, date, shares, nil, &price, types.ZeroMoney, "")
	if err != nil {
		t.Fatalf("Buy(%s @ %s) error = %v", shares, price, err)
	}
	lot, err := env.lotRepo.GetBySourceTransaction(txn.ID)
	if err != nil {
		t.Fatalf("GetBySourceTransaction() error = %v", err)
	}
	return lot
}

// basisSell sells shares from one lot at a price.
func basisSell(t *testing.T, env *testCAServiceEnv, acct, sec types.ID, date types.Date, lotID types.ID, shares types.Quantity, price types.Money) *Transaction {
	t.Helper()
	txn, err := env.invSvc.Sell(acct, sec, date, shares, nil, &price, types.ZeroMoney, "",
		[]SellLotAllocation{{LotID: lotID, Shares: shares}})
	if err != nil {
		t.Fatalf("Sell(%s @ %s) error = %v", shares, price, err)
	}
	return txn
}

// assertRealizedGain checks the realized gain of a lot-tracked pair.
func assertRealizedGain(t *testing.T, env *testCAServiceEnv, acct, sec types.ID, want string) {
	t.Helper()
	got, err := env.valSvc.realizedGainLotTracked(acct, sec)
	if err != nil {
		t.Fatalf("realizedGainLotTracked() error = %v", err)
	}
	if !got.Equal(types.MustNewMoney(want)) {
		t.Errorf("realized gain = %s, want %s", got, want)
	}
}

// assertLotBalances checks that each lot holds original_shares − Σ lot_shares.
func assertLotBalances(t *testing.T, env *testCAServiceEnv, lotIDs ...types.ID) {
	t.Helper()
	sums, err := env.transactionLotRepo.SumSharesByLot(lotIDs)
	if err != nil {
		t.Fatalf("SumSharesByLot() error = %v", err)
	}
	for _, id := range lotIDs {
		lot, err := env.lotRepo.GetByID(id)
		if err != nil {
			t.Fatalf("GetByID(%s) error = %v", id, err)
		}
		if want := lot.OriginalShares.Sub(sums[id]); !lot.Shares.Equal(want) {
			t.Errorf("lot %s: shares %s, want original %s − taken %s = %s",
				id, lot.Shares, lot.OriginalShares, sums[id], want)
		}
	}
}

// assertLot checks a lot's shares, original shares and closed flag.
func assertLot(t *testing.T, env *testCAServiceEnv, id types.ID, shares, original string, closed bool) {
	t.Helper()
	lot, err := env.lotRepo.GetByID(id)
	if err != nil {
		t.Fatalf("GetByID(%s) error = %v", id, err)
	}
	if !lot.Shares.Equal(types.MustNewQuantity(shares)) || !lot.OriginalShares.Equal(types.MustNewQuantity(original)) || lot.Closed != closed {
		t.Errorf("lot: shares %s original %s closed %v, want %s, %s, %v",
			lot.Shares, lot.OriginalShares, lot.Closed, shares, original, closed)
	}
}

func bq(s string) types.Quantity { return types.MustNewQuantity(s) }
func bm(s string) types.Money    { return types.MustNewMoney(s) }

// A sale before a 2:1 split keeps its gain against the pre-split cost: (150 −
// 100) × 4, not (150 − 50) × 4. A sale after it uses the post-split cost.
func TestRealizedGainLotTracked_SplitAfterSell(t *testing.T) {
	env, acct, sec := basisEnv(t)
	lot := basisBuy(t, env, acct, sec, types.NewDate(2024, time.January, 10), bq("10"), bm("100"))
	before := basisSell(t, env, acct, sec, types.NewDate(2024, time.February, 1), lot.ID, bq("4"), bm("150"))
	if _, err := env.caSvc.Split(sec, types.NewDate(2024, time.March, 1), SplitParams{Numerator: 2, Denominator: 1}); err != nil {
		t.Fatalf("Split() error = %v", err)
	}
	assertRealizedGain(t, env, acct, sec, "200")
	basisSell(t, env, acct, sec, types.NewDate(2024, time.April, 1), lot.ID, bq("2"), bm("80"))

	// 200 + (80 − 50) × 2.
	assertRealizedGain(t, env, acct, sec, "260")
	assertLot(t, env, lot.ID, "10", "20", false)
	assertLotBalances(t, env, lot.ID)

	junctions, err := env.transactionLotRepo.GetByTransaction(before.ID)
	if err != nil || len(junctions) != 1 {
		t.Fatalf("GetByTransaction() = %v, %v; want 1 junction", junctions, err)
	}
	j := junctions[0]
	if !j.Shares.Equal(bq("4")) || !j.LotShares.Equal(bq("8")) || !j.CostPerShare.Money.Equal(bm("100")) {
		t.Errorf("junction before the split: shares %s lot_shares %s cost %s, want 4, 8, 100",
			j.Shares, j.LotShares, j.CostPerShare.Money)
	}
}

// A sale before a spin-off keeps its gain against the cost before the
// spin-off moved 20% of it to the child: (70 − 60) × 3, not (70 − 48) × 3.
func TestRealizedGainLotTracked_SpinOffAfterSell(t *testing.T) {
	env, acct, parent := basisEnv(t)
	child := createSec(t, env.secRepo, "ACMC").ID
	lot := basisBuy(t, env, acct, parent, types.NewDate(2024, time.January, 10), bq("10"), bm("60"))
	basisSell(t, env, acct, parent, types.NewDate(2024, time.February, 1), lot.ID, bq("3"), bm("70"))
	if _, err := env.caSvc.SpinOff(parent, child, types.NewDate(2024, time.March, 1),
		SpinOffParams{ShareRatio: 0.5, ParentAllocationPct: 80}, bm("5")); err != nil {
		t.Fatalf("SpinOff() error = %v", err)
	}
	assertRealizedGain(t, env, acct, parent, "30")
	basisSell(t, env, acct, parent, types.NewDate(2024, time.April, 1), lot.ID, bq("2"), bm("55"))

	// 30 + (55 − 48) × 2.
	assertRealizedGain(t, env, acct, parent, "44")
	assertLotBalances(t, env, lot.ID)
}

// Deleting a sale made before a split gives the lot back the 4 shares it took
// as 8 post-split shares, so the lot is whole again (20 of 20), not 16.
func TestDeleteSell_BeforeSplit_RestoresPostSplitShares(t *testing.T) {
	env, acct, sec := basisEnv(t)
	lot := basisBuy(t, env, acct, sec, types.NewDate(2024, time.January, 10), bq("10"), bm("100"))
	sell := basisSell(t, env, acct, sec, types.NewDate(2024, time.February, 1), lot.ID, bq("4"), bm("150"))
	if _, err := env.caSvc.Split(sec, types.NewDate(2024, time.March, 1), SplitParams{Numerator: 2, Denominator: 1}); err != nil {
		t.Fatalf("Split() error = %v", err)
	}
	assertLot(t, env, lot.ID, "12", "20", false)

	if err := env.invSvc.DeleteTransaction(sell.ID); err != nil {
		t.Fatalf("DeleteTransaction() error = %v", err)
	}
	assertLot(t, env, lot.ID, "20", "20", false)
	assertRealizedGain(t, env, acct, sec, "0")
}

// Reversing the split scales the junctions back, so a delete of the sale then
// gives the pre-split lot its 4 shares.
func TestDeleteAction_Split_UnscalesJunctions(t *testing.T) {
	env, acct, sec := basisEnv(t)
	lot := basisBuy(t, env, acct, sec, types.NewDate(2024, time.January, 10), bq("10"), bm("100"))
	sell := basisSell(t, env, acct, sec, types.NewDate(2024, time.February, 1), lot.ID, bq("4"), bm("150"))
	ca, err := env.caSvc.Split(sec, types.NewDate(2024, time.March, 1), SplitParams{Numerator: 2, Denominator: 1})
	if err != nil {
		t.Fatalf("Split() error = %v", err)
	}
	if err := env.caSvc.DeleteAction(ca.ID); err != nil {
		t.Fatalf("DeleteAction() error = %v", err)
	}
	assertLot(t, env, lot.ID, "6", "10", false)
	assertLotBalances(t, env, lot.ID)
	assertRealizedGain(t, env, acct, sec, "200")

	if err := env.invSvc.DeleteTransaction(sell.ID); err != nil {
		t.Fatalf("DeleteTransaction() error = %v", err)
	}
	assertLot(t, env, lot.ID, "10", "10", false)
}

// A share transfer's source junction is scaled with its lot too: deleting a
// transfer made before a split gives the source lot back 6 post-split shares
// for the 3 it sent, and removes the destination lot, which the split scaled
// to 6 shares.
func TestDeleteTransferShares_BeforeSplit_RestoresPostSplitShares(t *testing.T) {
	env, acct, sec := basisEnv(t)
	dest := createLotTrackingAccount(t, env.accountRepo, "Cedar Retirement IRA")
	lot := basisBuy(t, env, acct, sec, types.NewDate(2024, time.January, 10), bq("10"), bm("100"))
	res, err := env.invSvc.TransferShares(acct, dest.ID, sec, types.NewDate(2024, time.February, 1), bq("3"), "",
		[]SellLotAllocation{{LotID: lot.ID, Shares: bq("3")}})
	if err != nil {
		t.Fatalf("TransferShares() error = %v", err)
	}
	if _, err := env.caSvc.Split(sec, types.NewDate(2024, time.March, 1), SplitParams{Numerator: 2, Denominator: 1}); err != nil {
		t.Fatalf("Split() error = %v", err)
	}
	assertLot(t, env, lot.ID, "14", "20", false)
	assertLotBalances(t, env, lot.ID)

	if err := env.invSvc.DeleteTransaction(res.SourceTransaction.ID); err != nil {
		t.Fatalf("DeleteTransaction() error = %v", err)
	}
	assertLot(t, env, lot.ID, "20", "20", false)
	destLots, err := env.lotRepo.ListByAccountAndSecurity(dest.ID, sec, true)
	if err != nil {
		t.Fatalf("ListByAccountAndSecurity() error = %v", err)
	}
	if len(destLots) != 0 {
		t.Errorf("destination still has %d lots after the transfer was deleted", len(destLots))
	}
}

// assertLotSaleRefused checks that err is a LotSaleBeforeCorporateActionError.
func assertLotSaleRefused(t *testing.T, what string, err error) {
	t.Helper()
	if _, ok := errors.AsType[*LotSaleBeforeCorporateActionError](err); !ok {
		t.Errorf("%s: error = %v, want *LotSaleBeforeCorporateActionError", what, err)
	}
}

// After a split has run, the lots are in post-split units, so a sell, a fee
// liquidation or a share transfer dated on or before the split cannot take
// shares from them. Nothing is written. A row dated after the split can.
func TestLotSale_OnOrBeforeSplit_Refused(t *testing.T) {
	env, acct, sec := basisEnv(t)
	dest := createLotTrackingAccount(t, env.accountRepo, "Cedar Retirement IRA")
	lot := basisBuy(t, env, acct, sec, types.NewDate(2024, time.January, 10), bq("10"), bm("100"))
	splitDate := types.NewDate(2024, time.March, 1)
	if _, err := env.caSvc.Split(sec, splitDate, SplitParams{Numerator: 2, Denominator: 1}); err != nil {
		t.Fatalf("Split() error = %v", err)
	}
	alloc := []SellLotAllocation{{LotID: lot.ID, Shares: bq("4")}}
	price := bm("150")

	_, err := env.invSvc.Sell(acct, sec, types.NewDate(2024, time.February, 1), bq("4"), nil, &price, types.ZeroMoney, "", alloc)
	assertLotSaleRefused(t, "sell before the split", err)
	_, err = env.invSvc.Sell(acct, sec, splitDate, bq("4"), nil, &price, types.ZeroMoney, "", alloc)
	assertLotSaleRefused(t, "sell on the split date", err)
	_, err = env.invSvc.FeeLiquidation(acct, sec, types.NewDate(2024, time.February, 1), bq("4"), nil, &price, types.ZeroMoney, "", alloc)
	assertLotSaleRefused(t, "fee liquidation before the split", err)
	_, err = env.invSvc.FeeLiquidation(acct, sec, types.NewDate(2024, time.February, 1), bq("4"), nil, &price, types.ZeroMoney, "", nil)
	assertLotSaleRefused(t, "FIFO fee liquidation before the split", err)
	_, err = env.invSvc.TransferShares(acct, dest.ID, sec, types.NewDate(2024, time.February, 1), bq("4"), "", alloc)
	assertLotSaleRefused(t, "share transfer before the split", err)

	assertLot(t, env, lot.ID, "20", "20", false)
	txns, err := env.invRepo.ListByAccount(acct, TransactionFilter{SecurityID: &sec})
	if err != nil {
		t.Fatalf("ListByAccount() error = %v", err)
	}
	if len(txns) != 1 {
		t.Errorf("the account has %d rows for the security, want only the buy", len(txns))
	}

	basisSell(t, env, acct, sec, splitDate.AddDays(1), lot.ID, bq("4"), bm("80"))
	assertLot(t, env, lot.ID, "16", "20", false)
}

// After a spin-off has run, the lots keep only the parent's part of their
// cost, so a sale dated before the spin-off cannot take shares from them.
func TestLotSale_BeforeSpinOff_Refused(t *testing.T) {
	env, acct, parent := basisEnv(t)
	child := createSec(t, env.secRepo, "ACMC").ID
	lot := basisBuy(t, env, acct, parent, types.NewDate(2024, time.January, 10), bq("10"), bm("60"))
	if _, err := env.caSvc.SpinOff(parent, child, types.NewDate(2024, time.March, 1),
		SpinOffParams{ShareRatio: 0.5, ParentAllocationPct: 80}, bm("5")); err != nil {
		t.Fatalf("SpinOff() error = %v", err)
	}
	price := bm("70")
	_, err := env.invSvc.Sell(acct, parent, types.NewDate(2024, time.February, 1), bq("3"), nil, &price, types.ZeroMoney, "",
		[]SellLotAllocation{{LotID: lot.ID, Shares: bq("3")}})
	assertLotSaleRefused(t, "sell before the spin-off", err)
	assertLot(t, env, lot.ID, "10", "10", false)
}

// An edit re-creates its row, so an edit of a sale made before a split is
// refused too, and the edit's transaction rolls the reversal back: the lot,
// the junction, the sale and the realized gain do not change. Before the
// guard, the reversal gave back 8 post-split shares and the re-created sale
// took 4, at the post-split cost.
func TestUpdateLotSale_BeforeSplit_RefusedAndUnchanged(t *testing.T) {
	env, acct, sec := basisEnv(t)
	dest := createLotTrackingAccount(t, env.accountRepo, "Cedar Retirement IRA")
	lot := basisBuy(t, env, acct, sec, types.NewDate(2024, time.January, 10), bq("20"), bm("100"))
	saleDate := types.NewDate(2024, time.February, 1)
	alloc := []SellLotAllocation{{LotID: lot.ID, Shares: bq("4")}}
	price := bm("150")
	sell := basisSell(t, env, acct, sec, saleDate, lot.ID, bq("4"), price)
	fee, err := env.invSvc.FeeLiquidation(acct, sec, saleDate, bq("4"), nil, &price, types.ZeroMoney, "", alloc)
	if err != nil {
		t.Fatalf("FeeLiquidation() error = %v", err)
	}
	transfer, err := env.invSvc.TransferShares(acct, dest.ID, sec, saleDate, bq("4"), "", alloc)
	if err != nil {
		t.Fatalf("TransferShares() error = %v", err)
	}
	if _, err := env.caSvc.Split(sec, types.NewDate(2024, time.March, 1), SplitParams{Numerator: 2, Denominator: 1}); err != nil {
		t.Fatalf("Split() error = %v", err)
	}
	// (150 − 100) × 4 for the sell and for the fee liquidation.
	assertRealizedGain(t, env, acct, sec, "400")
	assertLot(t, env, lot.ID, "16", "40", false)

	_, err = env.editSvc.UpdateSell(sell.ID, acct, sec, saleDate, bq("4"), nil, &price, types.ZeroMoney, "edited", alloc)
	assertLotSaleRefused(t, "edit of the sell", err)
	_, err = env.editSvc.UpdateFeeLiquidation(fee.ID, acct, sec, saleDate, bq("4"), nil, &price, types.ZeroMoney, "edited", alloc)
	assertLotSaleRefused(t, "edit of the fee liquidation", err)
	_, err = env.editSvc.UpdateTransferShares(transfer.SourceTransaction.ID, acct, dest.ID, saleDate, sec, bq("4"), "edited", alloc)
	assertLotSaleRefused(t, "edit of the share transfer", err)

	assertLot(t, env, lot.ID, "16", "40", false)
	assertLotBalances(t, env, lot.ID)
	assertRealizedGain(t, env, acct, sec, "400")
	for _, id := range []types.ID{sell.ID, fee.ID, transfer.SourceTransaction.ID, transfer.DestinationTransaction.ID} {
		if _, err := env.invRepo.GetByID(id); err != nil {
			t.Errorf("row %s is gone after a refused edit: %v", id, err)
		}
	}
	junctions, err := env.transactionLotRepo.GetByTransaction(sell.ID)
	if err != nil || len(junctions) != 1 {
		t.Fatalf("GetByTransaction() = %v, %v; want 1 junction", junctions, err)
	}
	if j := junctions[0]; !j.Shares.Equal(bq("4")) || !j.LotShares.Equal(bq("8")) || !j.CostPerShare.Money.Equal(bm("100")) {
		t.Errorf("sell junction: shares %s lot_shares %s cost %s, want 4, 8, 100", j.Shares, j.LotShares, j.CostPerShare.Money)
	}
}

// basisSale is one sale in the model: its gain, and the shares it took from
// each lot in the units of that lot now.
type basisSale struct {
	txn       types.ID
	gain      alpacadecimal.Decimal
	lot       types.ID
	shares    alpacadecimal.Decimal // in the sale's units
	cost      types.Money           // the lot's cost when it was sold from
	lotShares alpacadecimal.Decimal // in the lot's units now
}

// TestLotJunctionBasis_Property is a property test for CRIT-08. Each case
// enters, in date order, a random ledger of buys, sales from one lot, splits
// and at most one spin-off on a lot-tracked account. The model reads a lot's
// cost just before a sale from it, and scales the lot shares of each sale by
// every later split that scaled its lot (a split scales the open lots). Then:
//
//   - the realized gain is Σ (price − cost at the sale) × shares;
//   - each junction keeps its shares and cost, and has the model's lot shares;
//   - each lot holds original_shares − Σ lot_shares;
//   - deleting a random sale gives its lot back the model's lot shares, and
//     takes the sale's gain out of the realized gain.
//
// The split ratios and the 2-place sale sizes keep every share count within
// the 8 places the columns keep, so the model can compare exactly. A failure
// names its seed; run it again with -run 'TestLotJunctionBasis_Property/seed=N$'.
func TestLotJunctionBasis_Property(t *testing.T) {
	env := createCATestEnv(t)
	acct := createLotTrackingAccount(t, env.accountRepo, "Property Brokerage")
	if _, err := env.invSvc.Deposit(acct.ID, types.NewDate(2020, time.January, 2), types.MustNewMoney("100000000.00"), ""); err != nil {
		t.Fatalf("Deposit() error = %v", err)
	}
	cases := uint64(24)
	if testing.Short() {
		cases = 6
	}
	for seed := range cases {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			sec := createSec(t, env.secRepo, fmt.Sprintf("LJB%03d", seed)).ID
			runBasisModel(t, env, acct.ID, sec, seed)
		})
	}
}

var basisSplitRatios = []SplitParams{
	{Numerator: 2, Denominator: 1},
	{Numerator: 3, Denominator: 1},
	{Numerator: 3, Denominator: 2},
	{Numerator: 1, Denominator: 2},
	{Numerator: 5, Denominator: 4},
}

func runBasisModel(t *testing.T, env *testCAServiceEnv, acct, sec types.ID, seed uint64) {
	rng := rand.New(rand.NewPCG(seed, 0x63726974303038))
	date := types.NewDate(2021, time.January, 4)
	next := func() types.Date {
		date = date.AddDays(1 + rng.IntN(20))
		return date
	}
	var (
		lots     []types.ID
		sales    []*basisSale
		splits   int
		spunOff  bool
		steps    = 8 + rng.IntN(10)
		logLines []string
	)
	logf := func(format string, args ...any) { logLines = append(logLines, fmt.Sprintf(format, args...)) }
	defer func() {
		if t.Failed() {
			for _, l := range logLines {
				t.Log(l)
			}
		}
	}()

	openLots := func() []*Lot {
		open, err := env.lotRepo.ListByAccountAndSecurity(acct, sec, false)
		if err != nil {
			t.Fatalf("ListByAccountAndSecurity() error = %v", err)
		}
		return open
	}

	for range steps {
		open := openLots()
		switch k := rng.IntN(10); {
		case len(open) == 0 || k < 3:
			shares := bq(fmt.Sprint(1 + rng.IntN(20)))
			price := types.NewMoneyFromInt(int64(10 + rng.IntN(190)))
			d := next()
			lot := basisBuy(t, env, acct, sec, d, shares, price)
			lots = append(lots, lot.ID)
			logf("%s buy %s @ %s", d, shares, price)
		case k < 7:
			lot := open[rng.IntN(len(open))]
			shares := lot.Shares
			if part := rng.IntN(4); part > 0 {
				quarter := lot.Shares.Decimal().Mul(alpacadecimal.NewFromInt(int64(part))).Div(alpacadecimal.NewFromInt(4))
				shares = types.MustNewQuantity(quarter.Round(2).String())
			}
			if !shares.IsPositive() {
				continue
			}
			price := types.NewMoneyFromInt(int64(10 + rng.IntN(290)))
			d := next()
			txn := basisSell(t, env, acct, sec, d, lot.ID, shares, price)
			gain := price.Decimal().Sub(lot.CostPerShare.Decimal()).Mul(shares.Decimal())
			sales = append(sales, &basisSale{
				txn: txn.ID, gain: gain, lot: lot.ID,
				shares: shares.Decimal(), cost: lot.CostPerShare, lotShares: shares.Decimal(),
			})
			logf("%s sell %s of lot %s (cost %s) @ %s", d, shares, lot.ID, lot.CostPerShare, price)
		case k < 9 && splits < 3:
			params := basisSplitRatios[rng.IntN(len(basisSplitRatios))]
			ratio := alpacadecimal.NewFromInt(int64(params.Numerator)).Div(alpacadecimal.NewFromInt(int64(params.Denominator)))
			wasOpen := make(map[types.ID]bool, len(open))
			for _, l := range open {
				wasOpen[l.ID] = true
			}
			d := next()
			if _, err := env.caSvc.Split(sec, d, params); err != nil {
				t.Fatalf("Split(%s) error = %v", params.RatioString(), err)
			}
			for _, s := range sales {
				if wasOpen[s.lot] {
					s.lotShares = s.lotShares.Mul(ratio)
				}
			}
			splits++
			logf("%s split %s", d, params.RatioString())
		case !spunOff:
			pct := []float64{60, 75, 80, 90}[rng.IntN(4)]
			child := createSec(t, env.secRepo, fmt.Sprintf("LJC%03d", seed)).ID
			d := next()
			if _, err := env.caSvc.SpinOff(sec, child, d, SpinOffParams{ShareRatio: 0.5, ParentAllocationPct: pct}, bm("10")); err != nil {
				t.Fatalf("SpinOff() error = %v", err)
			}
			spunOff = true
			logf("%s spin-off, parent keeps %v%%", d, pct)
		}
	}

	checkBasisModel(t, env, acct, sec, lots, sales)
	if len(sales) == 0 {
		return
	}

	// Delete a random sale.
	i := rng.IntN(len(sales))
	gone := sales[i]
	before, err := env.lotRepo.GetByID(gone.lot)
	if err != nil {
		t.Fatalf("GetByID() error = %v", err)
	}
	if err := env.invSvc.DeleteTransaction(gone.txn); err != nil {
		t.Fatalf("DeleteTransaction(sale %d) error = %v", i, err)
	}
	logf("delete sale %d", i)
	after, err := env.lotRepo.GetByID(gone.lot)
	if err != nil {
		t.Fatalf("GetByID() error = %v", err)
	}
	if want := before.Shares.Decimal().Add(gone.lotShares); !after.Shares.Decimal().Equal(want) || after.Closed {
		t.Errorf("after the delete the lot holds %s (closed %v), want %s + %s = %s",
			after.Shares, after.Closed, before.Shares, gone.lotShares, want)
	}
	sales = append(sales[:i], sales[i+1:]...)
	checkBasisModel(t, env, acct, sec, lots, sales)
}

func checkBasisModel(t *testing.T, env *testCAServiceEnv, acct, sec types.ID, lots []types.ID, sales []*basisSale) {
	t.Helper()
	want := alpacadecimal.Zero
	for _, s := range sales {
		want = want.Add(s.gain)
		junctions, err := env.transactionLotRepo.GetByTransaction(s.txn)
		if err != nil {
			t.Fatalf("GetByTransaction() error = %v", err)
		}
		if len(junctions) != 1 {
			t.Fatalf("sale %s has %d junctions, want 1", s.txn, len(junctions))
		}
		j := junctions[0]
		if !j.Shares.Decimal().Equal(s.shares) || !j.LotShares.Decimal().Equal(s.lotShares) ||
			!j.CostPerShare.Valid || !j.CostPerShare.Money.Equal(s.cost) {
			t.Errorf("sale %s junction: shares %s lot_shares %s cost %+v, want %s, %s, %s",
				s.txn, j.Shares, j.LotShares, j.CostPerShare, s.shares, s.lotShares, s.cost)
		}
	}
	got, err := env.valSvc.realizedGainLotTracked(acct, sec)
	if err != nil {
		t.Fatalf("realizedGainLotTracked() error = %v", err)
	}
	if !got.Decimal().Equal(want) {
		t.Errorf("realized gain = %s, want %s", got, want)
	}
	assertLotBalances(t, env, lots...)
}
