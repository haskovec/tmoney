package investment

import (
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/alpacahq/alpacadecimal"
	"github.com/haskovec/tmoney/internal/types"
)

// ledgerEvent is one step of a random lot-tracked ledger.
type ledgerEvent struct {
	kind   string // "buy", "sell", "fee", "transfer", "split" or "spin-off"
	date   types.Date
	shares types.Quantity
	price  types.Money
	buy    int // for a sale: the index of the buy that opened its lot
	split  SplitParams
	pct    float64 // for a spin-off: the part of the cost the parent keeps
}

func (e ledgerEvent) isSale() bool {
	return e.kind == "sell" || e.kind == "fee" || e.kind == "transfer"
}

func (e ledgerEvent) String() string {
	switch e.kind {
	case "buy":
		return fmt.Sprintf("%s buy %s @ %s", e.date, e.shares, e.price)
	case "split":
		return fmt.Sprintf("%s split %s", e.date, e.split.RatioString())
	case "spin-off":
		return fmt.Sprintf("%s spin-off, parent keeps %v%%", e.date, e.pct)
	}
	return fmt.Sprintf("%s %s %s of buy %d @ %s", e.date, e.kind, e.shares, e.buy, e.price)
}

// ledgerRun is a ledger entered on one security.
type ledgerRun struct {
	sec   types.ID
	child types.ID
	lots  map[int]types.ID // buy index → the lot it opened
	rows  map[int]*Transaction
	dests map[int]*Transaction // transfer index → its destination leg
}

// apply enters one event of the ledger on the run's security.
func (r *ledgerRun) apply(t *testing.T, env *testCAServiceEnv, acct, dest types.ID, i int, e ledgerEvent) {
	t.Helper()
	alloc := []SellLotAllocation{{LotID: r.lots[e.buy], Shares: e.shares}}
	switch e.kind {
	case "buy":
		r.lots[i] = basisBuy(t, env, acct, r.sec, e.date, e.shares, e.price).ID
	case "sell":
		r.rows[i] = basisSell(t, env, acct, r.sec, e.date, r.lots[e.buy], e.shares, e.price)
	case "fee":
		txn, err := env.invSvc.FeeLiquidation(t.Context(), acct, r.sec, e.date, e.shares, nil, &e.price, types.ZeroMoney, "", alloc)
		if err != nil {
			t.Fatalf("%s: FeeLiquidation() error = %v", e, err)
		}
		r.rows[i] = txn
	case "transfer":
		res, err := env.invSvc.TransferShares(t.Context(), acct, dest, r.sec, e.date, e.shares, "", alloc)
		if err != nil {
			t.Fatalf("%s: TransferShares() error = %v", e, err)
		}
		r.rows[i] = res.SourceTransaction
		r.dests[i] = res.DestinationTransaction
	case "split":
		if _, err := env.caSvc.Split(t.Context(), r.sec, e.date, e.split); err != nil {
			t.Fatalf("%s: Split() error = %v", e, err)
		}
	case "spin-off":
		if _, err := env.caSvc.SpinOff(t.Context(), r.sec, r.child, e.date, SpinOffParams{ShareRatio: 0.5, ParentAllocationPct: e.pct}, bm("10")); err != nil {
			t.Fatalf("%s: SpinOff() error = %v", e, err)
		}
	}
}

// TestLotSaleDelete_Property is a property test for CRIT-17. Each case enters,
// in date order, a random ledger of buys, sales (sells, fee liquidations and
// share transfers to a second lot-tracked account) from one lot each, splits
// and at most one spin-off. A sale often closes its lot, so later splits skip
// the lot. Then it deletes one random sale, from either leg when the sale is
// a share transfer:
//
//   - When a spin-off comes after the sale, the delete is refused with a
//     RowBeforeCorporateActionError and writes nothing.
//   - Else the lots, the junctions and the realized gain are those of a twin:
//     the same ledger, entered on a second security without the sale. Each
//     lot, closed or not, holds the shares, original shares and cost that
//     the splits give it, and each other sale keeps its junction.
//
// The split ratios and the 2-place sale sizes keep every share count within
// the 8 places the columns keep, so the two can compare exactly. A failure
// names its seed; run it again with -run 'TestLotSaleDelete_Property/seed=N$'.
func TestLotSaleDelete_Property(t *testing.T) {
	t.Parallel()
	env := createCATestEnv(t)
	acct := createLotTrackingAccount(t, env.accountRepo, "Property Brokerage").ID
	dest := createLotTrackingAccount(t, env.accountRepo, "Property IRA").ID
	if _, err := env.invSvc.Deposit(t.Context(), acct, types.NewDate(2020, time.January, 2), types.MustNewMoney("100000000.00"), ""); err != nil {
		t.Fatalf("Deposit() error = %v", err)
	}
	cases := uint64(24)
	if testing.Short() {
		cases = 6
	}
	for seed := range cases {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			runLotSaleDelete(t, env, acct, dest, seed)
		})
	}
}

func runLotSaleDelete(t *testing.T, env *testCAServiceEnv, acct, dest types.ID, seed uint64) {
	rng := rand.New(rand.NewPCG(seed, 0x6372697430313737))
	newRun := func(prefix string) *ledgerRun {
		return &ledgerRun{
			sec:   createSec(t, env.secRepo, fmt.Sprintf("%s%03d", prefix, seed)).ID,
			child: createSec(t, env.secRepo, fmt.Sprintf("%sC%03d", prefix, seed)).ID,
			lots:  make(map[int]types.ID),
			rows:  make(map[int]*Transaction),
			dests: make(map[int]*Transaction),
		}
	}
	orig := newRun("LSD")

	var events []ledgerEvent
	defer func() {
		if t.Failed() {
			for i, e := range events {
				t.Logf("%2d %s", i, e)
			}
		}
	}()
	buyOf := make(map[types.ID]int)
	date := types.NewDate(2021, time.January, 4)
	next := func() types.Date {
		date = date.AddDays(1 + rng.IntN(20))
		return date
	}
	// A spin-off refuses the delete of each sale before it, so only half
	// the cases can have one.
	splits, spunOff := 0, rng.IntN(2) == 0
	for range 10 + rng.IntN(10) {
		open, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct, orig.sec, false)
		if err != nil {
			t.Fatalf("ListByAccountAndSecurity() error = %v", err)
		}
		var e ledgerEvent
		switch k := rng.IntN(10); {
		case len(open) == 0 || k < 3:
			e = ledgerEvent{kind: "buy", date: next(), shares: bq(fmt.Sprint(1 + rng.IntN(20))), price: types.NewMoneyFromInt(int64(10 + rng.IntN(190)))}
		case k < 7:
			lot := open[rng.IntN(len(open))]
			shares := lot.Shares
			if part := rng.IntN(3); part > 0 {
				quarter := lot.Shares.Decimal().Mul(alpacadecimal.NewFromInt(int64(part))).Div(alpacadecimal.NewFromInt(4))
				shares = types.MustNewQuantity(quarter.Round(2).String())
			}
			if !shares.IsPositive() {
				continue
			}
			e = ledgerEvent{
				kind: []string{"sell", "sell", "fee", "transfer"}[rng.IntN(4)], date: next(), shares: shares,
				price: types.NewMoneyFromInt(int64(10 + rng.IntN(290))), buy: buyOf[lot.ID],
			}
		case k < 9 && splits < 3:
			e = ledgerEvent{kind: "split", date: next(), split: basisSplitRatios[rng.IntN(len(basisSplitRatios))]}
			splits++
		case !spunOff:
			e = ledgerEvent{kind: "spin-off", date: next(), pct: []float64{60, 75, 80, 90}[rng.IntN(4)]}
			spunOff = true
		default:
			continue
		}
		events = append(events, e)
		orig.apply(t, env, acct, dest, len(events)-1, e)
		if e.kind == "buy" {
			buyOf[orig.lots[len(events)-1]] = len(events) - 1
		}
	}

	var sales []int
	for i, e := range events {
		if e.isSale() {
			sales = append(sales, i)
		}
	}
	if len(sales) == 0 {
		return
	}
	// Half the time, delete a sale from a lot that a split skipped because the
	// lot was closed, which is the case that CRIT-17 is about: the lot is
	// closed now, and a split comes after its last sale. Leave out a sale
	// that a later spin-off refuses; the other half covers those.
	lastSale := make(map[int]int)
	for _, i := range sales {
		lastSale[events[i].buy] = i
	}
	var missed []int
	for _, i := range sales {
		lot, err := env.lotRepo.GetByID(t.Context(), orig.lots[events[i].buy])
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		split, spinOff := false, false
		for j, e := range events[i+1:] {
			spinOff = spinOff || e.kind == "spin-off"
			split = split || (e.kind == "split" && i+1+j > lastSale[events[i].buy])
		}
		if lot.Closed && split && !spinOff {
			missed = append(missed, i)
		}
	}
	gone := sales[rng.IntN(len(sales))]
	if len(missed) > 0 && rng.IntN(2) == 0 {
		gone = missed[rng.IntN(len(missed))]
	}
	del := orig.rows[gone].ID
	if events[gone].kind == "transfer" && rng.IntN(2) == 0 {
		del = orig.dests[gone].ID
	}
	refused := false
	for _, e := range events[gone+1:] {
		refused = refused || e.kind == "spin-off"
	}
	t.Logf("delete event %d (%s), refusal expected: %v", gone, events[gone].kind, refused)

	if refused {
		before := investmentTables(t, env)
		assertRefusedUnchanged[*RowBeforeCorporateActionError](t, env, "delete", env.invSvc.DeleteTransaction(t.Context(), del), before)
		return
	}

	twin := newRun("LST")
	for i, e := range events {
		if i != gone {
			twin.apply(t, env, acct, dest, i, e)
		}
	}
	if err := env.invSvc.DeleteTransaction(t.Context(), del); err != nil {
		t.Fatalf("DeleteTransaction() error = %v", err)
	}

	// The lots of the account, in the order of their buys.
	for i, e := range events {
		if e.kind == "buy" {
			compareLots(t, env, fmt.Sprintf("lot of buy %d", i), orig.lots[i], twin.lots[i])
		}
	}
	// The destination lots of each other transfer, and the junctions of each
	// other sale.
	for i, e := range events {
		if !e.isSale() || i == gone {
			continue
		}
		if e.kind == "transfer" {
			o, err := env.lotRepo.ListBySourceTransaction(t.Context(), orig.dests[i].ID)
			if err != nil {
				t.Fatalf("ListBySourceTransaction() error = %v", err)
			}
			w, err := env.lotRepo.ListBySourceTransaction(t.Context(), twin.dests[i].ID)
			if err != nil {
				t.Fatalf("ListBySourceTransaction() error = %v", err)
			}
			if len(o) != 1 || len(w) != 1 {
				t.Fatalf("transfer %d: %d and %d destination lots, want 1 each", i, len(o), len(w))
			}
			compareLots(t, env, fmt.Sprintf("destination lot of transfer %d", i), o[0].ID, w[0].ID)
		}
		compareJunctions(t, env, i, orig.rows[i].ID, twin.rows[i].ID)
	}
	if events[gone].kind == "transfer" {
		if lots, err := env.lotRepo.ListBySourceTransaction(t.Context(), orig.dests[gone].ID); err != nil || len(lots) != 0 {
			t.Errorf("the deleted transfer keeps %d destination lots (error %v)", len(lots), err)
		}
	}
	// The new security's lots, when there was a spin-off before the sale.
	for _, a := range []types.ID{acct, dest} {
		o, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), a, orig.child, true)
		if err != nil {
			t.Fatalf("ListByAccountAndSecurity() error = %v", err)
		}
		w, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), a, twin.child, true)
		if err != nil {
			t.Fatalf("ListByAccountAndSecurity() error = %v", err)
		}
		if len(o) != len(w) {
			t.Fatalf("spin-off lots: %d, twin %d", len(o), len(w))
		}
		for i := range o {
			compareLots(t, env, fmt.Sprintf("spin-off lot %d", i), o[i].ID, w[i].ID)
		}
	}

	got, err := env.valSvc.realizedGainLotTracked(acct, orig.sec)
	if err != nil {
		t.Fatalf("realizedGainLotTracked() error = %v", err)
	}
	want, err := env.valSvc.realizedGainLotTracked(acct, twin.sec)
	if err != nil {
		t.Fatalf("realizedGainLotTracked() error = %v", err)
	}
	if !got.Equal(want) {
		t.Errorf("realized gain = %s, the twin's = %s", got, want)
	}
}

// compareLots checks that a lot and its twin agree.
func compareLots(t *testing.T, env *testCAServiceEnv, what string, origID, twinID types.ID) {
	t.Helper()
	o, err := env.lotRepo.GetByID(t.Context(), origID)
	if err != nil {
		t.Fatalf("%s: GetByID() error = %v", what, err)
	}
	w, err := env.lotRepo.GetByID(t.Context(), twinID)
	if err != nil {
		t.Fatalf("%s: twin GetByID() error = %v", what, err)
	}
	if !o.Shares.Equal(w.Shares) || !o.OriginalShares.Equal(w.OriginalShares) || !o.CostPerShare.Equal(w.CostPerShare) ||
		o.Closed != w.Closed || !o.PurchaseDate.Time().Equal(w.PurchaseDate.Time()) {
		t.Errorf("%s: shares %s original %s cost %s closed %v purchased %s; twin %s, %s, %s, %v, %s", what,
			o.Shares, o.OriginalShares, o.CostPerShare, o.Closed, o.PurchaseDate,
			w.Shares, w.OriginalShares, w.CostPerShare, w.Closed, w.PurchaseDate)
	}
}

// compareJunctions checks that a sale's junctions and its twin's agree.
func compareJunctions(t *testing.T, env *testCAServiceEnv, i int, origID, twinID types.ID) {
	t.Helper()
	o, err := env.transactionLotRepo.GetByTransaction(t.Context(), origID)
	if err != nil {
		t.Fatalf("GetByTransaction() error = %v", err)
	}
	w, err := env.transactionLotRepo.GetByTransaction(t.Context(), twinID)
	if err != nil {
		t.Fatalf("GetByTransaction() error = %v", err)
	}
	if len(o) != 1 || len(w) != 1 {
		t.Fatalf("sale %d: %d and %d junctions, want 1 each", i, len(o), len(w))
	}
	oc, wc := o[0].CostPerShare, w[0].CostPerShare
	if !o[0].Shares.Equal(w[0].Shares) || !o[0].LotShares.Equal(w[0].LotShares) || oc.Valid != wc.Valid || !oc.Money.Equal(wc.Money) {
		t.Errorf("sale %d junction: shares %s lot_shares %s cost %+v; twin %s, %s, %+v", i,
			o[0].Shares, o[0].LotShares, o[0].CostPerShare, w[0].Shares, w[0].LotShares, w[0].CostPerShare)
	}
}
