package investment

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alpacahq/alpacadecimal"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/types"
)

// HIGH-16: a split of a security that an account holds at average cost scaled
// the stored position by the shares that its ledger held on the split date,
// without the splits recorded before it, and kept the total cost. Two 2:1
// splits of 10 shares gave 30 shares, not 40. A split dated before a sell gave
// 15 shares at $33.33, where the sell removed the shares at the average after
// the split, so the replay (and the heal on the next open) gave 15 at $50. A
// split now gives each position the replay of its ledger.

func splitDay(month time.Month, d int) types.Date { return types.NewDate(2024, month, d) }

// splitFixture is one security that accounts trade in a testCAServiceEnv.
type splitFixture struct {
	env *testCAServiceEnv
	sec types.ID
}

func newSplitFixture(t *testing.T, ticker string) splitFixture {
	t.Helper()
	env := createCATestEnv(t)
	return splitFixture{env: env, sec: createSec(t, env.secRepo, ticker).ID}
}

func (f splitFixture) account(t *testing.T, name string, trackLots bool) *account.Account {
	t.Helper()
	acct := account.NewAccount(name, account.TypeInvestment, "USD", types.MustNewMoney("100000"), types.NewDate(2000, time.January, 1))
	acct.TrackLots = trackLots
	if err := f.env.accountRepo.Create(t.Context(), acct); err != nil {
		t.Fatalf("Create(account %s) error = %v", name, err)
	}
	return acct
}

func (f splitFixture) buy(t *testing.T, acct *account.Account, date types.Date, shares, price string) {
	t.Helper()
	p := types.MustNewMoney(price)
	if _, err := f.env.invSvc.Buy(t.Context(), acct.ID, f.sec, date, types.MustNewQuantity(shares), nil, &p, types.ZeroMoney, ""); err != nil {
		t.Fatalf("Buy(%s @ %s on %s) error = %v", shares, price, date, err)
	}
}

// sell sells shares; in an account that tracks lots, from its first lot.
func (f splitFixture) sell(t *testing.T, acct *account.Account, date types.Date, shares string) {
	t.Helper()
	p := types.MustNewMoney("120")
	q := types.MustNewQuantity(shares)
	var allocs []SellLotAllocation
	if acct.TrackLots {
		lots, err := f.env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, f.sec, false)
		if err != nil || len(lots) == 0 {
			t.Fatalf("ListByAccountAndSecurity() = %v, %v; want a lot", lots, err)
		}
		allocs = []SellLotAllocation{{LotID: lots[0].ID, Shares: q}}
	}
	if _, err := f.env.invSvc.Sell(t.Context(), acct.ID, f.sec, date, q, nil, &p, types.ZeroMoney, "", allocs); err != nil {
		t.Fatalf("Sell(%s on %s) error = %v", shares, date, err)
	}
}

func (f splitFixture) split(t *testing.T, date types.Date, num, den int) *CorporateAction {
	t.Helper()
	ca, err := f.env.caSvc.Split(t.Context(), f.sec, date, SplitParams{Numerator: num, Denominator: den})
	if err != nil {
		t.Fatalf("Split(%d:%d on %s) error = %v", num, den, date, err)
	}
	return ca
}

// wantPosition checks the stored position of an account that does not track
// lots, and that the heal leaves it as it is.
func (f splitFixture) wantPosition(t *testing.T, acct *account.Account, shares, avg string) {
	t.Helper()
	for _, when := range []string{"after the split", "after the heal"} {
		pos, err := f.env.positionRepo.GetByAccountAndSecurity(t.Context(), acct.ID, f.sec)
		if err != nil {
			t.Fatalf("GetByAccountAndSecurity() error = %v", err)
		}
		if !pos.Shares.Equal(types.MustNewQuantity(shares)) || !pos.AverageCostPerShare.Equal(types.MustNewMoney(avg)) {
			t.Errorf("%s %s: position = %s @ %s, want %s @ %s", acct.Name, when, pos.Shares, pos.AverageCostPerShare, shares, avg)
		}
		if _, err := f.env.invSvc.HealAllAccounts(t.Context()); err != nil {
			t.Fatalf("HealAllAccounts() error = %v", err)
		}
	}
}

// snapshot is every stored value of the security that a split writes: the
// positions, the lots and their junctions, the rows, the prices and the
// corporate actions.
func (f splitFixture) snapshot(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	positions, err := f.env.positionRepo.GetPositionsBySecurity(t.Context(), f.sec)
	if err != nil {
		t.Fatalf("GetPositionsBySecurity() error = %v", err)
	}
	for _, p := range positions {
		fmt.Fprintf(&b, "position %s %s @ %s\n", p.AccountID, p.Shares, p.AverageCostPerShare)
	}
	txns, err := f.env.invRepo.ListBySecurity(t.Context(), f.sec)
	if err != nil {
		t.Fatalf("ListBySecurity() error = %v", err)
	}
	for _, txn := range txns {
		fmt.Fprintf(&b, "row %s %s %s %s %s\n", txn.ID, txn.Type, txn.Date, txn.Shares.Quantity, txn.TotalAmount)
		lots, err := f.env.lotRepo.ListBySourceTransaction(t.Context(), txn.ID)
		if err != nil {
			t.Fatalf("ListBySourceTransaction() error = %v", err)
		}
		for _, l := range lots {
			fmt.Fprintf(&b, "lot %s %s/%s @ %s closed=%t\n", l.ID, l.Shares, l.OriginalShares, l.CostPerShare, l.Closed)
		}
		junctions, err := f.env.transactionLotRepo.GetByTransaction(t.Context(), txn.ID)
		if err != nil {
			t.Fatalf("GetByTransaction() error = %v", err)
		}
		for _, j := range junctions {
			fmt.Fprintf(&b, "junction %s %s/%s @ %v\n", j.LotID, j.Shares, j.LotShares, j.CostPerShare)
		}
	}
	prices, err := f.env.priceRepo.GetPriceHistory(t.Context(), f.sec, nil, nil)
	if err != nil {
		t.Fatalf("GetPriceHistory() error = %v", err)
	}
	for _, p := range prices {
		fmt.Fprintf(&b, "price %s %s\n", p.Date, p.Price)
	}
	actions, err := f.env.caRepo.ListBySecurity(t.Context(), f.sec)
	if err != nil {
		t.Fatalf("ListBySecurity(actions) error = %v", err)
	}
	fmt.Fprintf(&b, "actions %d\n", len(actions))
	return b.String()
}

func TestSplit_NonLot_SecondSplitScalesTheSharesOfTheFirst(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t, "TWO")
	a := f.account(t, "Brokerage", false)
	f.buy(t, a, splitDay(1, 2), "10", "100")
	f.split(t, splitDay(2, 1), 2, 1)
	f.split(t, splitDay(3, 1), 2, 1)
	f.wantPosition(t, a, "40", "25")
}

func TestSplit_NonLot_BackDatedBeforeASell(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t, "BDS")
	a := f.account(t, "Brokerage", false)
	f.buy(t, a, splitDay(1, 2), "10", "100")
	f.sell(t, a, splitDay(3, 1), "5")
	// The sell is in the units after the split: it took 5 of 20 shares at $50.
	f.split(t, splitDay(2, 1), 2, 1)
	f.wantPosition(t, a, "15", "50")
}

func TestSplit_NonLot_BackDatedReverseSplitShortOfShares_Refused(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t, "REV")
	a := f.account(t, "Brokerage", false)
	f.buy(t, a, splitDay(1, 2), "100", "100")
	f.sell(t, a, splitDay(3, 1), "50")
	before := f.snapshot(t)

	// 100 shares are 10 after a 1:10 split, so the sell of 50 has too few.
	_, err := f.env.caSvc.Split(t.Context(), f.sec, splitDay(2, 1), SplitParams{Numerator: 1, Denominator: 10})
	if _, ok := errors.AsType[*LedgerShortOfSharesError](err); !ok {
		t.Fatalf("Split() error = %v, want a *LedgerShortOfSharesError", err)
	}
	if after := f.snapshot(t); after != before {
		t.Errorf("a refused split wrote:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if _, err := f.env.invSvc.HealAllAccounts(t.Context()); err != nil {
		t.Errorf("HealAllAccounts() after the refused split error = %v", err)
	}
}

func TestSplit_NonLot_BackDatedBeforeAShareTransfer_MovesTheBasis(t *testing.T) {
	t.Parallel()
	for _, lots := range []bool{false, true} {
		t.Run(fmt.Sprintf("destination tracks lots=%t", lots), func(t *testing.T) {
			f := newSplitFixture(t, "BST")
			src := f.account(t, "Source", false)
			dst := f.account(t, "Destination", lots)
			f.buy(t, src, splitDay(1, 2), "10", "100")
			res, err := f.env.invSvc.TransferShares(t.Context(), src.ID, dst.ID, f.sec, splitDay(3, 1), types.MustNewQuantity("4"), "", nil)
			if err != nil {
				t.Fatalf("TransferShares() error = %v", err)
			}

			// The 4 shares left at the average after the split: $50, not $100.
			f.split(t, splitDay(2, 1), 2, 1)

			f.wantPosition(t, src, "16", "50")
			for _, leg := range []struct {
				id   types.ID
				want string
			}{{res.SourceTransaction.ID, "-200"}, {res.DestinationTransaction.ID, "200"}} {
				txn, err := f.env.invRepo.GetByID(t.Context(), leg.id)
				if err != nil {
					t.Fatalf("GetByID(leg) error = %v", err)
				}
				if !txn.TotalAmount.Equal(types.MustNewMoney(leg.want)) {
					t.Errorf("leg total = %s, want %s", txn.TotalAmount, leg.want)
				}
			}
			if !lots {
				f.wantPosition(t, dst, "4", "50")
				return
			}
			opened, err := f.env.lotRepo.ListBySourceTransaction(t.Context(), res.DestinationTransaction.ID)
			if err != nil || len(opened) != 1 {
				t.Fatalf("ListBySourceTransaction() = %v, %v; want one lot", opened, err)
			}
			if !opened[0].Shares.Equal(types.MustNewQuantity("4")) || !opened[0].CostPerShare.Equal(types.MustNewMoney("50")) {
				t.Errorf("destination lot = %s @ %s, want 4 @ 50", opened[0].Shares, opened[0].CostPerShare)
			}
		})
	}
}

func TestDeleteAction_LaterOfTwoSplits_NonLot(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t, "DEL")
	a := f.account(t, "Brokerage", false)
	f.buy(t, a, splitDay(1, 2), "10", "100")
	f.split(t, splitDay(2, 1), 2, 1)
	second := f.split(t, splitDay(3, 1), 2, 1)
	if err := f.env.caSvc.DeleteAction(t.Context(), second.ID); err != nil {
		t.Fatalf("DeleteAction() error = %v", err)
	}
	// Before HIGH-16 this gave 30: 40 less the 10 shares of the ledger.
	f.wantPosition(t, a, "20", "50")
}

func TestSplit_LotSaleAfterTheSplitDate_Refused(t *testing.T) {
	t.Parallel()
	for _, sold := range []string{"5", "10"} {
		t.Run("sold "+sold, func(t *testing.T) {
			f := newSplitFixture(t, "LOT")
			a := f.account(t, "Lots", true)
			f.buy(t, a, splitDay(1, 2), "10", "100")
			f.sell(t, a, splitDay(3, 1), sold)
			before := f.snapshot(t)

			_, err := f.env.caSvc.Split(t.Context(), f.sec, splitDay(2, 1), SplitParams{Numerator: 2, Denominator: 1})
			refused, ok := errors.AsType[*SplitBeforeLaterRowError](err)
			if !ok {
				t.Fatalf("Split() error = %v, want a *SplitBeforeLaterRowError", err)
			}
			if refused.TxnType != TransactionTypeSell || refused.Date.String() != splitDay(3, 1).String() {
				t.Errorf("refused for the %s on %s, want the sell on %s", refused.TxnType, refused.Date, splitDay(3, 1))
			}
			if after := f.snapshot(t); after != before {
				t.Errorf("a refused split wrote:\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}

// A sale on the split date is before the split, so the split scales what the
// lot has left and the shares the sale took.
func TestSplit_LotSaleOnTheSplitDate_Scaled(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t, "LSD")
	a := f.account(t, "Lots", true)
	f.buy(t, a, splitDay(1, 2), "10", "100")
	f.sell(t, a, splitDay(2, 1), "4")
	f.split(t, splitDay(2, 1), 2, 1)
	lots, err := f.env.lotRepo.ListByAccountAndSecurity(t.Context(), a.ID, f.sec, true)
	if err != nil || len(lots) != 1 {
		t.Fatalf("ListByAccountAndSecurity() = %v, %v; want one lot", lots, err)
	}
	if l := lots[0]; !l.Shares.Equal(types.MustNewQuantity("12")) || !l.OriginalShares.Equal(types.MustNewQuantity("20")) {
		t.Errorf("lot = %s of %s, want 12 of 20", l.Shares, l.OriginalShares)
	}
}

// A lot that a row dated after the split opened is in the units after it:
// here the lot of a spin-off, which has the purchase date of its parent lot.
func TestSplit_SkipsALotOpenedAfterTheSplitDate(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t, "PAR")
	child := createSec(t, f.env.secRepo, "KID").ID
	a := f.account(t, "Lots", true)
	f.buy(t, a, splitDay(1, 2), "10", "100")
	if _, err := f.env.caSvc.SpinOff(t.Context(), f.sec, child, splitDay(3, 1), SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}, types.MustNewMoney("20")); err != nil {
		t.Fatalf("SpinOff() error = %v", err)
	}
	if _, err := f.env.caSvc.Split(t.Context(), child, splitDay(2, 1), SplitParams{Numerator: 2, Denominator: 1}); err != nil {
		t.Fatalf("Split(child) error = %v", err)
	}
	lots, err := f.env.lotRepo.ListByAccountAndSecurity(t.Context(), a.ID, child, false)
	if err != nil || len(lots) != 1 {
		t.Fatalf("ListByAccountAndSecurity(child) = %v, %v; want one lot", lots, err)
	}
	if !lots[0].Shares.Equal(types.MustNewQuantity("10")) {
		t.Errorf("child lot shares = %s, want 10: the spin-off opened it after the split", lots[0].Shares)
	}
}

// A replay rebuilds the position of a security with a spin-off (HIGH-51), so
// a split of it works as for any other security: the shares held on its date
// scale, and a split dated before a later sell is accepted, and the sell
// takes the shares at the average after the split. It used to be refused.
// tmoney still refuses it for a position that no replay rebuilds
// (TestSplit_PositionThatDisagreesWithASpinOff).
func TestSplit_NonLot_SecurityWithASpinOff(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t, "SPN")
	child := createSec(t, f.env.secRepo, "SPC").ID
	a := f.account(t, "Brokerage", false)
	f.buy(t, a, splitDay(1, 2), "10", "100")
	f.split(t, splitDay(2, 1), 2, 1)
	if _, err := f.env.caSvc.SpinOff(t.Context(), f.sec, child, splitDay(3, 1), SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}, types.MustNewMoney("10")); err != nil {
		t.Fatalf("SpinOff() error = %v", err)
	}
	// The spin-off left 20 @ 40 ($800). Before HIGH-16 this gave 30 shares.
	f.split(t, splitDay(4, 1), 2, 1)
	f.wantPosition(t, a, "40", "20")

	f.sell(t, a, splitDay(6, 1), "4")
	f.split(t, splitDay(5, 1), 2, 1) // 80 @ 10, then the sell of 4
	f.wantPosition(t, a, "76", "10")

	f.split(t, splitDay(7, 1), 2, 1)
	f.wantPosition(t, a, "152", "5")
}

func TestSharesBySecurityAsOf_CountsTheRecordedSplits(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t, "ASO")
	a := f.account(t, "Brokerage", false)
	f.buy(t, a, splitDay(1, 2), "10", "100")
	f.split(t, splitDay(2, 1), 2, 1)
	want := func(date types.Date, shares string) {
		t.Helper()
		got, err := f.env.invSvc.SharesBySecurityAsOf(t.Context(), f.sec, date)
		if err != nil {
			t.Fatalf("SharesBySecurityAsOf() error = %v", err)
		}
		if len(got) != 1 || !got[0].Shares.Equal(types.MustNewQuantity(shares)) {
			t.Errorf("SharesBySecurityAsOf(%s) = %v, want %s shares", date, got, shares)
		}
	}
	want(splitDay(3, 1), "20")
	// In the units of today: a split on Mar 1 multiplies the 40 shares that
	// the account holds now.
	f.split(t, splitDay(4, 1), 2, 1)
	want(splitDay(3, 1), "40")
}

// TestSplit_AverageCost_Property records splits of random ratios on random
// dates, also before rows that are already there, among buys, sells and share
// transfers of three accounts that do not track lots and one that tracks lots
// and only receives shares. After each step:
//
//   - each position is the replay of its ledger, and the heal changes nothing;
//   - each account holds the shares of a model: each row's shares times the
//     ratio of each split dated on or after it;
//   - each share transfer carries the basis that the replay of its sending
//     account gives it, on both legs, and the lot it opened costs that basis;
//   - a split is refused, and writes nothing, exactly when the model has a row
//     that removes more shares than the account holds.
func TestSplit_AverageCost_Property(t *testing.T) {
	t.Parallel()
	cases := uint64(10)
	if testing.Short() {
		cases = 4
	}
	for seed := range cases {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			f := newSplitFixture(t, fmt.Sprintf("SAP%03d", seed))
			m := &splitModel{
				t: t,
				f: f,
				accts: []*account.Account{
					f.account(t, "Avg A", false),
					f.account(t, "Avg B", false),
					f.account(t, "Avg C", false),
					f.account(t, "Lots D", true),
				},
				rng: rand.New(rand.NewPCG(seed, 0x73706c74)),
			}
			for _, a := range m.accts[:3] {
				f.buy(t, a, splitDay(1, 1+m.rng.IntN(5)), "40", fmt.Sprintf("%d", 20+m.rng.IntN(100)))
			}
			for range 16 {
				m.step()
			}
		})
	}
}

type splitModel struct {
	t     *testing.T
	f     splitFixture
	accts []*account.Account // the last one tracks lots and only receives shares
	rng   *rand.Rand
}

var splitRatios = [][2]int{{2, 1}, {3, 1}, {3, 2}, {5, 4}, {1, 2}, {4, 5}}

func (m *splitModel) day() types.Date { return splitDay(1, 1).AddDays(m.rng.IntN(60)) }

func (m *splitModel) averageCost() *account.Account { return m.accts[m.rng.IntN(len(m.accts)-1)] }

func (m *splitModel) shares() types.Quantity {
	return types.MustNewQuantity(fmt.Sprintf("%d.%02d", 1+m.rng.IntN(12), m.rng.IntN(100)))
}

func (m *splitModel) step() {
	m.t.Helper()
	f := m.f
	var what string
	var err error
	switch k := m.rng.IntN(10); {
	case k < 2:
		a, d, q := m.averageCost(), m.day(), m.shares()
		p := types.MustNewMoney(fmt.Sprintf("%d.%02d", 5+m.rng.IntN(150), m.rng.IntN(100)))
		what = fmt.Sprintf("buy %s on %s in %s", q, d, a.Name)
		_, err = f.env.invSvc.Buy(m.t.Context(), a.ID, f.sec, d, q, nil, &p, types.ZeroMoney, "")
	case k < 4:
		a, d, q := m.averageCost(), m.day(), m.shares()
		p := types.MustNewMoney("50")
		what = fmt.Sprintf("sell %s on %s in %s", q, d, a.Name)
		_, err = f.env.invSvc.Sell(m.t.Context(), a.ID, f.sec, d, q, nil, &p, types.ZeroMoney, "", nil)
	case k < 6:
		src, dst, d, q := m.averageCost(), m.accts[m.rng.IntN(len(m.accts))], m.day(), m.shares()
		if src == dst {
			return
		}
		what = fmt.Sprintf("send %s on %s from %s to %s", q, d, src.Name, dst.Name)
		_, err = f.env.invSvc.TransferShares(m.t.Context(), src.ID, dst.ID, f.sec, d, q, "", nil)
	default:
		r, d := splitRatios[m.rng.IntN(len(splitRatios))], m.day()
		what = fmt.Sprintf("split %d:%d on %s", r[0], r[1], d)
		m.splitStep(what, d, r)
		return
	}
	if err != nil && !refusedAtRandom(err) {
		m.t.Fatalf("%s: error = %v", what, err)
	}
	m.check(what)
}

func (m *splitModel) splitStep(what string, d types.Date, r [2]int) {
	m.t.Helper()
	f := m.f
	splits := append(m.splits(), splitEvent{Date: d, Ratio: SplitParams{Numerator: r[0], Denominator: r[1]}})
	short := ""
	for _, a := range m.accts[:3] {
		if s := m.shortRow(a, splits); s != "" {
			short = s
		}
	}
	before := f.snapshot(m.t)
	_, err := f.env.caSvc.Split(m.t.Context(), f.sec, d, SplitParams{Numerator: r[0], Denominator: r[1]})
	_, ledger := errors.AsType[*LedgerShortOfSharesError](err)
	_, circle := errors.AsType[*SentBasisMoveError](err)
	switch {
	case err == nil && short != "":
		m.t.Fatalf("%s: accepted, but in the model %s", what, short)
	case err != nil && (!ledger || short == "") && !circle:
		m.t.Fatalf("%s: error = %v (model: %q)", what, err, short)
	case err != nil:
		if after := f.snapshot(m.t); after != before {
			m.t.Fatalf("%s: refused (%v), but wrote:\nbefore:\n%s\nafter:\n%s", what, err, before, after)
		}
	}
	m.check(what)
}

// splits returns the recorded splits of the security, oldest first.
func (m *splitModel) splits() []splitEvent {
	actions, err := m.f.env.caRepo.ListBySecurity(m.t.Context(), m.f.sec)
	if err != nil {
		m.t.Fatalf("ListBySecurity(actions) error = %v", err)
	}
	var out []splitEvent
	for _, ca := range actions {
		p, err := ParseSplitParams(ca.Parameters)
		if err != nil {
			m.t.Fatalf("ParseSplitParams() error = %v", err)
		}
		out = append(out, splitEvent{Date: ca.ActionDate, Ratio: *p})
	}
	slices.SortStableFunc(out, func(a, b splitEvent) int { return a.Date.Time().Compare(b.Date.Time()) })
	return out
}

func (m *splitModel) rows(a *account.Account) []*Transaction {
	txns, err := m.f.env.invRepo.ListByAccount(m.t.Context(), a.ID, TransactionFilter{SecurityID: &m.f.sec})
	if err != nil {
		m.t.Fatalf("ListByAccount() error = %v", err)
	}
	sortLedger(txns)
	return txns
}

// signed is the shares the row adds to its account, less those it removes.
func signed(t *Transaction) alpacadecimal.Decimal {
	if t.removesShares() {
		return t.Shares.Quantity.Decimal().Neg()
	}
	return t.Shares.Quantity.Decimal()
}

// heldByModel is Σ shares × the ratio of each split dated on or after the row.
func heldByModel(rows []*Transaction, splits []splitEvent) alpacadecimal.Decimal {
	held := alpacadecimal.Zero
	for _, t := range rows {
		if !t.Shares.Valid {
			continue
		}
		q := signed(t)
		for _, s := range splits {
			if !s.Date.Time().Before(t.Date.Time()) {
				q = q.Mul(alpacadecimal.NewFromInt(int64(s.Ratio.Numerator))).Div(alpacadecimal.NewFromInt(int64(s.Ratio.Denominator)))
			}
		}
		held = held.Add(q)
	}
	return held
}

// shortRow describes the first row of the account that removes more shares
// than the model holds before it, with the given splits; "" when none does.
func (m *splitModel) shortRow(a *account.Account, splits []splitEvent) string {
	rows := m.rows(a)
	for i, t := range rows {
		if !t.removesShares() {
			continue
		}
		held := heldByModel(rows[:i], splitsBefore(splits, t.Date))
		if held.Sub(t.Shares.Quantity.Decimal()).LessThan(alpacadecimal.New(-1, -7)) {
			return fmt.Sprintf("%s holds %s before the %s of %s on %s", a.Name, held, t.Type, t.Shares.Quantity, t.Date)
		}
	}
	return ""
}

// splitsBefore keeps the splits that a row dated date sees first: those dated
// before it.
func splitsBefore(splits []splitEvent, date types.Date) []splitEvent {
	return slices.DeleteFunc(slices.Clone(splits), func(s splitEvent) bool { return !s.Date.Time().Before(date.Time()) })
}

func (m *splitModel) check(what string) {
	m.t.Helper()
	f := m.f
	splits := m.splits()
	led := f.env.caSvc.ledger()
	for _, a := range m.accts {
		rows := m.rows(a)
		want := heldByModel(rows, splits)
		var got alpacadecimal.Decimal
		if a.TrackLots {
			lots, err := f.env.lotRepo.ListByAccountAndSecurity(m.t.Context(), a.ID, f.sec, false)
			if err != nil {
				m.t.Fatalf("%s: ListByAccountAndSecurity() error = %v", what, err)
			}
			for _, l := range lots {
				got = got.Add(l.Shares.Decimal())
			}
			m.checkOpenedLots(what, rows, splits)
		} else {
			pos, err := f.env.positionRepo.GetByAccountAndSecurity(m.t.Context(), a.ID, f.sec)
			if err != nil {
				m.t.Fatalf("%s: GetByAccountAndSecurity() error = %v", what, err)
			}
			got = pos.Shares.Decimal()
			replayed, ok, err := led.replayedPosition(m.t.Context(), a, f.sec, nil)
			if err != nil || !ok {
				m.t.Fatalf("%s: replayedPosition(%s) = %v, %v", what, a.Name, ok, err)
			}
			// The column keeps the average at types.PerSharePlaces.
			avg := types.NewMoneyFromDecimal(replayed.AverageCostPerShare.Decimal().Round(types.PerSharePlaces))
			if !replayed.Shares.Equal(pos.Shares) || (!pos.Shares.IsZero() && !avg.Equal(pos.AverageCostPerShare)) {
				m.t.Fatalf("%s: %s stores %s @ %s, the replay gives %s @ %s",
					what, a.Name, pos.Shares, pos.AverageCostPerShare, replayed.Shares, replayed.AverageCostPerShare)
			}
			m.checkSentLegs(what, a)
		}
		if got.Sub(want).Abs().GreaterThan(alpacadecimal.New(1, -6)) {
			m.t.Fatalf("%s: %s holds %s shares, the model %s", what, a.Name, got, want)
		}
	}
}

// checkSentLegs checks that each share transfer from the account carries, on
// both legs, the basis that the replay gives it.
func (m *splitModel) checkSentLegs(what string, a *account.Account) {
	m.t.Helper()
	legs, err := m.f.env.invSvc.replayedSentLegs(m.t.Context(), a.ID, m.f.sec)
	if err != nil {
		m.t.Fatalf("%s: replayedSentLegs(%s) error = %v", what, a.Name, err)
	}
	for _, l := range legs {
		want := l.basis()
		dst, err := m.f.env.invSvc.shareTransferCounterpart(m.t.Context(), l.txn)
		if err != nil {
			m.t.Fatalf("%s: shareTransferCounterpart() error = %v", what, err)
		}
		if !l.txn.TotalAmount.Neg().Equal(want) || !dst.TotalAmount.Equal(want) {
			m.t.Fatalf("%s: %s sent %s on %s with bases %s and %s, the replay gives %s",
				what, a.Name, l.txn.Shares.Quantity, l.txn.Date, l.txn.TotalAmount.Neg(), dst.TotalAmount, want)
		}
	}
}

// checkOpenedLots checks that each lot a transfer opened in the account that
// tracks lots holds the shares of its leg, with the splits after it, at the
// basis of its leg.
func (m *splitModel) checkOpenedLots(what string, rows []*Transaction, splits []splitEvent) {
	m.t.Helper()
	for _, t := range rows {
		lots, err := m.f.env.lotRepo.ListBySourceTransaction(m.t.Context(), t.ID)
		if err != nil || len(lots) != 1 {
			m.t.Fatalf("%s: ListBySourceTransaction(leg on %s) = %v, %v; want one lot", what, t.Date, lots, err)
		}
		l := lots[0]
		if want := heldByModel([]*Transaction{t}, splits); l.OriginalShares.Decimal().Sub(want).Abs().GreaterThan(alpacadecimal.New(1, -6)) {
			m.t.Fatalf("%s: the lot of the transfer on %s has %s shares, the model %s", what, t.Date, l.OriginalShares, want)
		}
		// The cost per share is rounded after each split, and a split can
		// double the error that the rounding before it left.
		cost := l.CostPerShare.Mul(l.OriginalShares.Decimal())
		if cost.Sub(t.TotalAmount).Decimal().Abs().GreaterThan(l.OriginalShares.Decimal().Mul(alpacadecimal.New(1, -3))) {
			m.t.Fatalf("%s: the lot of the transfer on %s costs %s, its leg %s", what, t.Date, cost, t.TotalAmount)
		}
	}
}

// A source with a spin-off is replayed (HIGH-51), so it sends shares dated
// before a split in the units of their date, as any other source does: 5
// shares sent on February 15 leave at the average after the spin-off, $80,
// and their lot gets the split of March 1 (carrySplits): 10 @ 40. HIGH-50
// refused such a transfer, because the stored position was in the units of
// today. A transfer after the split is accepted, and its lot gets no split.
func TestTransferShares_ToLots_SourceWithASpinOff(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t, "NRS")
	child := createSec(t, f.env.secRepo, "NRC").ID
	src := f.account(t, "Average", false)
	dst := f.account(t, "Lots", true)
	f.buy(t, src, splitDay(1, 2), "10", "100")
	if _, err := f.env.caSvc.SpinOff(t.Context(), f.sec, child, splitDay(2, 1), SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}, types.MustNewMoney("10")); err != nil {
		t.Fatalf("SpinOff() error = %v", err)
	}
	f.split(t, splitDay(3, 1), 2, 1) // 20 @ 40

	wantLot := func(res *ShareTransferResult, shares, cost string) {
		t.Helper()
		lot, err := f.env.lotRepo.GetBySourceTransaction(t.Context(), res.DestinationTransaction.ID)
		if err != nil {
			t.Fatalf("GetBySourceTransaction() error = %v", err)
		}
		if !lot.Shares.Equal(types.MustNewQuantity(shares)) || !lot.CostPerShare.Equal(types.MustNewMoney(cost)) {
			t.Errorf("destination lot = %s @ %s, want %s @ %s", lot.Shares, lot.CostPerShare, shares, cost)
		}
	}
	res, err := f.env.invSvc.TransferShares(t.Context(), src.ID, dst.ID, f.sec, splitDay(2, 15), types.MustNewQuantity("5"), "", nil)
	if err != nil {
		t.Fatalf("TransferShares() before the split: error = %v", err)
	}
	wantLot(res, "10", "40")
	f.wantPosition(t, src, "10", "40")

	res, err = f.env.invSvc.TransferShares(t.Context(), src.ID, dst.ID, f.sec, splitDay(3, 15), types.MustNewQuantity("5"), "", nil)
	if err != nil {
		t.Fatalf("TransferShares() after the split: error = %v", err)
	}
	wantLot(res, "5", "40")
	f.wantPosition(t, src, "5", "40")
}

// An account that held shares of a security with a spin-off on the split
// date and sold them all after it has no stored position, but the split
// changes it: a 1:10 split leaves 2 shares for the sale of 20, so the replay
// refuses the split. An account that held none on the date does not (review
// of PR #197).
func TestSplit_NonLot_SecurityWithASpinOff_SoldOutAfterTheSplitDate(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t, "SSO")
	child := createSec(t, f.env.secRepo, "SSC").ID
	holder := f.account(t, "Holder", false)
	later := f.account(t, "Later", false)
	f.buy(t, holder, splitDay(1, 2), "10", "100")
	if _, err := f.env.caSvc.SpinOff(t.Context(), f.sec, child, splitDay(2, 1), SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}, types.MustNewMoney("10")); err != nil {
		t.Fatalf("SpinOff() error = %v", err)
	}
	f.buy(t, later, splitDay(5, 2), "10", "50")
	f.sell(t, later, splitDay(5, 15), "2")

	// The holder's shares and Later's sale are on either side of the date:
	// Later held nothing on April 1, so its sale is no reason to refuse.
	f.split(t, splitDay(4, 1), 2, 1)
	f.wantPosition(t, holder, "20", "40")
	f.wantPosition(t, later, "8", "50")

	f.sell(t, holder, splitDay(6, 1), "20")
	before := f.snapshot(t)
	_, err := f.env.caSvc.Split(t.Context(), f.sec, splitDay(5, 20), SplitParams{Numerator: 1, Denominator: 10})
	if short, ok := errors.AsType[*LedgerShortOfSharesError](err); !ok || short.Date.String() != splitDay(6, 1).String() {
		t.Fatalf("Split() error = %v, want a *LedgerShortOfSharesError for the sell on %s", err, splitDay(6, 1))
	}
	if after := f.snapshot(t); after != before {
		t.Errorf("a refused split wrote:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// The preview lists an account that sold all its shares after the split date:
// the split gives it shares again, as the replay does.
func TestSharesBySecurityAsOf_AccountSoldOutAfterTheDate(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t, "PSO")
	a := f.account(t, "Brokerage", false)
	f.buy(t, a, splitDay(1, 2), "10", "100")
	f.sell(t, a, splitDay(3, 1), "10")
	got, err := f.env.invSvc.SharesBySecurityAsOf(t.Context(), f.sec, splitDay(2, 1))
	if err != nil {
		t.Fatalf("SharesBySecurityAsOf() error = %v", err)
	}
	if len(got) != 1 || got[0].AccountID != a.ID || !got[0].Shares.Equal(types.MustNewQuantity("10")) {
		t.Fatalf("SharesBySecurityAsOf() = %v, want 10 shares in %s", got, a.Name)
	}
	// The preview projects 0 + 10 × (2 − 1) = 10, and the split gives that.
	f.split(t, splitDay(2, 1), 2, 1)
	f.wantPosition(t, a, "10", "50")
}
