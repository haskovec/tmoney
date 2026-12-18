package investment

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/types"
)

// HIGH-17: a merger and a spin-off changed each lot and position that was
// there when they ran, whatever their date. A spin-off recorded after a later
// buy cut the cost of the bought lot and gave it shares of the new security,
// and an account that bought its first shares after the spin-off date got
// the same. A merger of a security into itself set an average-cost position
// to zero shares. The spin-off wrote its price over a manual price, and its
// reversal deleted that price. They now apply to the shares held on their
// date, and refuse what they cannot be given (corporate_action_datescope.go).

// dsDate is the date of the corporate action in these tests.
var dsDate = day(time.March, 1)

// dsOp is one row of a random ledger: a buy, or a sell from one lot (by the
// order the account's buys opened its lots) or, in an account that does not
// track lots, from the position.
type dsOp struct {
	acct   int
	date   types.Date
	buy    bool
	shares int
	price  int
	lot    int
}

// dsLedger is a random ledger of the parent in two accounts that track lots
// and two that do not.
type dsLedger struct {
	ops []dsOp
}

var dsAccounts = []struct {
	name      string
	trackLots bool
}{
	{"Lots One", true}, {"Lots Two", true}, {"Average One", false}, {"Average Two", false},
}

func newDSLedger(r *rand.Rand) dsLedger {
	dates := []types.Date{day(time.January, 10), day(time.February, 1), dsDate, day(time.April, 1), day(time.May, 1)}
	var l dsLedger
	for a := range dsAccounts {
		n := r.IntN(5)
		picked := make([]types.Date, n)
		for i := range picked {
			picked[i] = dates[r.IntN(len(dates))]
		}
		slices.SortFunc(picked, func(x, y types.Date) int { return x.Time().Compare(y.Time()) })
		var lots []int // shares left in each lot, by the order they opened
		held := 0
		for _, d := range picked {
			if held == 0 || r.IntN(10) < 6 {
				op := dsOp{acct: a, date: d, buy: true, shares: 1 + r.IntN(20), price: 50 + r.IntN(101)}
				lots = append(lots, op.shares)
				held += op.shares
				l.ops = append(l.ops, op)
				continue
			}
			op := dsOp{acct: a, date: d}
			if dsAccounts[a].trackLots {
				var open []int
				for i, left := range lots {
					if left > 0 {
						open = append(open, i)
					}
				}
				op.lot = open[r.IntN(len(open))]
				op.shares = 1 + r.IntN(lots[op.lot])
				lots[op.lot] -= op.shares
			} else {
				op.shares = 1 + r.IntN(held)
			}
			held -= op.shares
			l.ops = append(l.ops, op)
		}
	}
	slices.SortStableFunc(l.ops, func(x, y dsOp) int { return x.date.Time().Compare(y.date.Time()) })
	return l
}

// refusal says why a spin-off dated dsDate, recorded after every row, is
// refused, or "" when it is not.
func (l dsLedger) refusal() string {
	for a, acct := range dsAccounts {
		held, after := 0, false
		var lotDates []types.Date
		for _, op := range l.ops {
			if op.acct != a {
				continue
			}
			isAfter := op.date.Time().After(dsDate.Time())
			after = after || isAfter
			if op.buy {
				lotDates = append(lotDates, op.date)
				if !isAfter {
					held += op.shares
				}
				continue
			}
			if acct.trackLots && isAfter && !lotDates[op.lot].Time().After(dsDate.Time()) {
				return acct.name + ": a sale after the date from a lot open on the date"
			}
			if !isAfter {
				held -= op.shares
			}
		}
		if !acct.trackLots && held > 0 && after {
			return acct.name + ": a row after the date in a position held on the date"
		}
	}
	return ""
}

// dsEnv is one ledger of the parent and the spin-off security.
type dsEnv struct {
	env      *testCAServiceEnv
	parent   types.ID
	child    types.ID
	accounts []*account.Account
	lots     [][]types.ID // the lots that each account's buys opened, in order
}

func newDSEnv(t *testing.T) *dsEnv {
	t.Helper()
	e := &dsEnv{env: createCATestEnv(t)}
	e.parent = createSec(t, e.env.secRepo, "PARN").ID
	e.child = createSec(t, e.env.secRepo, "KIDS").ID
	for _, a := range dsAccounts {
		acct := account.NewAccount(a.name, account.TypeInvestment, "USD", types.MustNewMoney("100000"), types.NewDate(2000, time.January, 1))
		acct.TrackLots = a.trackLots
		if err := e.env.accountRepo.Create(acct); err != nil {
			t.Fatalf("Create(account %s) error = %v", a.name, err)
		}
		e.accounts = append(e.accounts, acct)
	}
	e.lots = make([][]types.ID, len(dsAccounts))
	return e
}

func (e *dsEnv) apply(t *testing.T, op dsOp) {
	t.Helper()
	acct := e.accounts[op.acct]
	shares := bq(fmt.Sprint(op.shares))
	if op.buy {
		p := types.NewMoneyFromInt(int64(op.price))
		txn, err := e.env.invSvc.Buy(acct.ID, e.parent, op.date, shares, nil, &p, types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("Buy(%s, %d on %s) error = %v", acct.Name, op.shares, op.date, err)
		}
		if acct.TrackLots {
			lot, err := e.env.lotRepo.GetBySourceTransaction(txn.ID)
			if err != nil {
				t.Fatalf("GetBySourceTransaction() error = %v", err)
			}
			e.lots[op.acct] = append(e.lots[op.acct], lot.ID)
		}
		return
	}
	p := bm("120")
	var allocs []SellLotAllocation
	if acct.TrackLots {
		allocs = []SellLotAllocation{{LotID: e.lots[op.acct][op.lot], Shares: shares}}
	}
	if _, err := e.env.invSvc.Sell(acct.ID, e.parent, op.date, shares, nil, &p, types.ZeroMoney, "", allocs); err != nil {
		t.Fatalf("Sell(%s, %d on %s) error = %v", acct.Name, op.shares, op.date, err)
	}
}

func (e *dsEnv) spinOff(params SpinOffParams) error {
	_, err := e.env.caSvc.SpinOff(e.parent, e.child, dsDate, params, bm("10"))
	return err
}

// state describes the lots, positions and rows of both securities, with
// names in place of IDs, so two ledgers can be compared.
func (e *dsEnv) state(t *testing.T) string {
	t.Helper()
	names := map[types.ID]string{e.parent: "PARN", e.child: "KIDS"}
	for _, a := range e.accounts {
		names[a.ID] = a.Name
	}
	var out []string
	for _, sec := range []types.ID{e.parent, e.child} {
		for _, a := range e.accounts {
			lots, err := e.env.lotRepo.ListByAccountAndSecurity(a.ID, sec, true)
			if err != nil {
				t.Fatalf("ListByAccountAndSecurity() error = %v", err)
			}
			for _, l := range lots {
				out = append(out, fmt.Sprintf("lot %s %s bought %s: %s of %s @ %s closed=%t",
					a.Name, names[sec], l.PurchaseDate, l.Shares, l.OriginalShares, l.CostPerShare, l.Closed))
			}
		}
		positions, err := e.env.positionRepo.GetPositionsBySecurity(sec)
		if err != nil {
			t.Fatalf("GetPositionsBySecurity() error = %v", err)
		}
		for _, p := range positions {
			out = append(out, fmt.Sprintf("position %s %s: %s @ %s", names[p.AccountID], names[sec], p.Shares, p.AverageCostPerShare))
		}
		rows, err := e.env.invRepo.ListBySecurity(sec)
		if err != nil {
			t.Fatalf("ListBySecurity() error = %v", err)
		}
		for _, r := range rows {
			out = append(out, fmt.Sprintf("row %s %s %s %s: %s for %s at %v %q",
				names[r.AccountID], names[sec], r.Type, r.Date, r.Shares.Quantity, r.TotalAmount, r.PricePerShare.Money, r.Memo.String))
		}
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}

// A spin-off recorded after every row of a random ledger is refused exactly
// when the model says so, and then writes nothing. Otherwise it leaves the
// lots, positions and rows that the same spin-off leaves when it is recorded
// on its date, before the rows dated after it are entered.
func TestSpinOff_DateScope_Property(t *testing.T) {
	params := []SpinOffParams{
		{ShareRatio: 1, ParentAllocationPct: 80},
		{ShareRatio: 0.5, ParentAllocationPct: 92.5},
		{ShareRatio: 1.0 / 3, ParentAllocationPct: 75},
	}
	refusedRuns, acceptedAfter := 0, 0
	for seed := range uint64(30) {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			r := rand.New(rand.NewPCG(seed, 17))
			ledger := newDSLedger(r)
			p := params[r.IntN(len(params))]

			late := newDSEnv(t)
			for _, op := range ledger.ops {
				late.apply(t, op)
			}
			before := investmentTables(t, late.env)
			err := late.spinOff(p)
			if why := ledger.refusal(); why != "" {
				refusedRuns++
				assertRefusedUnchanged[*ActionBeforeLaterEventError](t, late.env, why, err, before)
				return
			}
			if err != nil {
				t.Fatalf("SpinOff() error = %v, want it accepted\nledger: %+v", err, ledger.ops)
			}

			onTime := newDSEnv(t)
			spun := false
			for _, op := range ledger.ops {
				if !spun && op.date.Time().After(dsDate.Time()) {
					if err := onTime.spinOff(p); err != nil {
						t.Fatalf("SpinOff() on its date error = %v", err)
					}
					spun = true
					acceptedAfter++
				}
				onTime.apply(t, op)
			}
			if !spun {
				if err := onTime.spinOff(p); err != nil {
					t.Fatalf("SpinOff() on its date error = %v", err)
				}
			}
			if got, want := late.state(t), onTime.state(t); got != want {
				t.Errorf("a spin-off recorded after the rows differs from one recorded on its date\nledger: %+v\nlate:\n%s\non time:\n%s", ledger.ops, got, want)
			}
		})
	}
	// The seeds must reach both outcomes, and accepted ledgers with rows after
	// the date, or the property says little.
	if refusedRuns == 0 || acceptedAfter == 0 {
		t.Errorf("refused %d ledgers and accepted %d with rows after the date; want some of each", refusedRuns, acceptedAfter)
	}
}

// The probe of the defect: a lot and an account that got their shares after
// the spin-off date keep their cost and get no shares of the new security.
func TestSpinOff_LeavesSharesBoughtAfterItsDate(t *testing.T) {
	e := newDSEnv(t)
	e.apply(t, dsOp{acct: 0, date: day(time.January, 2), buy: true, shares: 10, price: 100})
	e.apply(t, dsOp{acct: 0, date: day(time.June, 2), buy: true, shares: 10, price: 200})
	e.apply(t, dsOp{acct: 2, date: day(time.June, 2), buy: true, shares: 10, price: 200})
	if err := e.spinOff(SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}); err != nil {
		t.Fatalf("SpinOff() error = %v", err)
	}
	assertLotCost(t, e.env, e.lots[0][0], "80")
	assertLotCost(t, e.env, e.lots[0][1], "200")
	kids, err := e.env.lotRepo.ListByAccountAndSecurity(e.accounts[0].ID, e.child, true)
	if err != nil || len(kids) != 1 || !kids[0].Shares.Equal(bq("10")) {
		t.Errorf("lots of the new security = %v, %v; want one lot of 10 shares", kids, err)
	}
	pos, err := e.env.positionRepo.GetByAccountAndSecurity(e.accounts[2].ID, e.parent)
	if err != nil || !pos.Shares.Equal(bq("10")) || !pos.AverageCostPerShare.Equal(bm("200")) {
		t.Errorf("position bought after the date = %v, %v; want 10 @ 200", pos, err)
	}
	kidPos, err := e.env.positionRepo.GetByAccountAndSecurity(e.accounts[2].ID, e.child)
	if err != nil || !kidPos.Shares.IsZero() {
		t.Errorf("position of the new security = %v, %v; want none", kidPos, err)
	}
}

// mergerEnv is a source and a target, an account that tracks lots and one
// that does not, each holding 10 shares of the source bought on January 10.
type mergerEnv struct {
	*dsEnv
	target types.ID
}

func newMergerEnv(t *testing.T) mergerEnv {
	t.Helper()
	e := mergerEnv{dsEnv: newDSEnv(t)}
	e.target = e.child
	e.apply(t, dsOp{acct: 0, date: day(time.January, 10), buy: true, shares: 10, price: 100})
	e.apply(t, dsOp{acct: 2, date: day(time.January, 10), buy: true, shares: 10, price: 100})
	return e
}

func (e mergerEnv) merge() error {
	_, err := e.env.caSvc.Merger(e.parent, e.target, dsDate, MergerParams{ExchangeRatio: paramDec("2")})
	return err
}

// A merger dated before a row of its source that adds or removes shares is
// refused and writes nothing. A row on its date comes before it, and a row
// that moves no shares (a dividend) does not refuse it.
func TestMerger_DateScope(t *testing.T) {
	refusedBy := []struct {
		name string
		row  func(t *testing.T, e mergerEnv)
	}{
		{"a buy in an account that tracks lots", func(t *testing.T, e mergerEnv) {
			e.apply(t, dsOp{acct: 0, date: day(time.April, 1), buy: true, shares: 5, price: 110})
		}},
		{"a buy in an account that does not track lots", func(t *testing.T, e mergerEnv) {
			e.apply(t, dsOp{acct: 2, date: day(time.April, 1), buy: true, shares: 5, price: 110})
		}},
		{"a sale from a lot", func(t *testing.T, e mergerEnv) {
			e.apply(t, dsOp{acct: 0, date: day(time.April, 1), shares: 4, lot: 0})
		}},
		{"a sale from a position", func(t *testing.T, e mergerEnv) {
			e.apply(t, dsOp{acct: 2, date: day(time.April, 1), shares: 4})
		}},
		{"a share transfer", func(t *testing.T, e mergerEnv) {
			if _, err := e.env.invSvc.TransferShares(e.accounts[2].ID, e.accounts[3].ID, e.parent, day(time.April, 1), bq("3"), "", nil); err != nil {
				t.Fatalf("TransferShares() error = %v", err)
			}
		}},
	}
	for _, tc := range refusedBy {
		t.Run(tc.name, func(t *testing.T) {
			e := newMergerEnv(t)
			tc.row(t, e)
			before := investmentTables(t, e.env)
			assertRefusedUnchanged[*ActionBeforeLaterEventError](t, e.env, tc.name, e.merge(), before)
		})
	}

	accepted := []struct {
		name string
		row  func(t *testing.T, e mergerEnv)
	}{
		{"a sale on the merger date", func(t *testing.T, e mergerEnv) {
			e.apply(t, dsOp{acct: 0, date: dsDate, shares: 4, lot: 0})
			e.apply(t, dsOp{acct: 2, date: dsDate, shares: 4})
		}},
		{"a dividend after the merger date", func(t *testing.T, e mergerEnv) {
			if _, err := e.env.invSvc.Dividend(e.accounts[2].ID, e.parent, day(time.April, 1), bm("12.50"), ""); err != nil {
				t.Fatalf("Dividend() error = %v", err)
			}
		}},
	}
	for _, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			e := newMergerEnv(t)
			tc.row(t, e)
			if err := e.merge(); err != nil {
				t.Fatalf("Merger() error = %v", err)
			}
			held, err := e.env.invSvc.SharesBySecurity(e.parent)
			if err != nil || len(held) != 0 {
				t.Errorf("shares of the source after the merger = %+v, %v; want none", held, err)
			}
		})
	}
}

// A merger or a spin-off that names one security on both sides is refused
// before any write. A merger of a security into itself used to set an
// average-cost position to zero shares, and a spin-off into itself added its
// shares to the parent. One whose target is not on file is refused too.
func TestCorporateAction_SameOrMissingSecurity_Refused(t *testing.T) {
	actions := map[string]func(e mergerEnv, target types.ID) error{
		"merger": func(e mergerEnv, target types.ID) error {
			_, err := e.env.caSvc.Merger(e.parent, target, dsDate, MergerParams{ExchangeRatio: paramDec("2")})
			return err
		},
		"spin-off": func(e mergerEnv, target types.ID) error {
			_, err := e.env.caSvc.SpinOff(e.parent, target, dsDate, SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}, bm("10"))
			return err
		},
	}
	for name, action := range actions {
		t.Run(name+" into itself", func(t *testing.T) {
			e := newMergerEnv(t)
			before := investmentTables(t, e.env)
			assertRefusedUnchanged[*SameSecurityError](t, e.env, name, action(e, e.parent), before)
			if sec, err := e.env.secRepo.GetByID(e.parent); err != nil || sec.Hidden {
				t.Errorf("security after the refusal = %+v, %v; want it shown", sec, err)
			}
		})
		t.Run(name+" into a security not on file", func(t *testing.T) {
			e := newMergerEnv(t)
			before := investmentTables(t, e.env)
			err := action(e, types.NewID())
			if _, missing := errors.AsType[*dberrors.NotFoundError](err); !missing {
				t.Errorf("error = %v, want a NotFoundError", err)
			}
			if after := investmentTables(t, e.env); after != before {
				t.Errorf("a refused action wrote to the tables")
			}
		})
	}
}

// A merger or a spin-off dated before a corporate action of its source, or on
// or before one of its target, is refused and writes nothing: tmoney cannot
// give the action the units, the cost or the shares that the later action
// changed.
func TestCorporateAction_BeforeLaterAction_Refused(t *testing.T) {
	merge := func(e mergerEnv) error { return e.merge() }
	spin := func(e mergerEnv) error { return e.spinOff(SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}) }
	split := func(sec func(e mergerEnv) types.ID, date types.Date) func(t *testing.T, e mergerEnv) {
		return func(t *testing.T, e mergerEnv) { runSplit(t, e.env, sec(e), date, 2, 1) }
	}
	source := func(e mergerEnv) types.ID { return e.parent }
	target := func(e mergerEnv) types.ID { return e.target }
	later := []struct {
		name   string
		action func(t *testing.T, e mergerEnv)
	}{
		{"a split of the source after the date", split(source, day(time.April, 1))},
		{"a split of the target on the date", split(target, dsDate)},
		{"a split of the target after the date", split(target, day(time.April, 1))},
		{"a spin-off of the source after the date", func(t *testing.T, e mergerEnv) {
			other := createSec(t, e.env.secRepo, "OTHR").ID
			if _, err := e.env.caSvc.SpinOff(e.parent, other, day(time.April, 1), SpinOffParams{ShareRatio: 1, ParentAllocationPct: 90}, bm("5")); err != nil {
				t.Fatalf("SpinOff() error = %v", err)
			}
		}},
	}
	for actionName, action := range map[string]func(e mergerEnv) error{"merger": merge, "spin-off": spin} {
		for _, tc := range later {
			t.Run(actionName+" before "+tc.name, func(t *testing.T) {
				e := newMergerEnv(t)
				tc.action(t, e)
				before := investmentTables(t, e.env)
				assertRefusedUnchanged[*ActionBeforeLaterEventError](t, e.env, tc.name, action(e), before)
			})
		}
		t.Run(actionName+" after a split of either security", func(t *testing.T) {
			e := newMergerEnv(t)
			runSplit(t, e.env, e.parent, day(time.February, 1), 2, 1)
			runSplit(t, e.env, e.target, day(time.February, 1), 3, 1)
			runSplit(t, e.env, e.parent, dsDate, 2, 1) // the source's, on the date
			if err := action(e); err != nil {
				t.Fatalf("%s error = %v", actionName, err)
			}
		})
	}
}

// An account that does not track lots and gets shares of the target is refused
// when it removed shares of the target after the action date: the shares come
// in on the date, before that row, and change the average that it removed
// shares at. An account that tracks lots gets new lots, so it is not refused.
func TestCorporateAction_TargetRemovalAfter(t *testing.T) {
	actions := map[string]func(e mergerEnv) error{
		"merger":   func(e mergerEnv) error { return e.merge() },
		"spin-off": func(e mergerEnv) error { return e.spinOff(SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}) },
	}
	for name, action := range actions {
		for _, acct := range []int{0, 2} {
			t.Run(fmt.Sprintf("%s, %s", name, dsAccounts[acct].name), func(t *testing.T) {
				e := newMergerEnv(t)
				p := bm("40")
				if _, err := e.env.invSvc.Buy(e.accounts[acct].ID, e.target, day(time.January, 20), bq("6"), nil, &p, types.ZeroMoney, ""); err != nil {
					t.Fatalf("Buy(target) error = %v", err)
				}
				var allocs []SellLotAllocation
				if dsAccounts[acct].trackLots {
					lots, err := e.env.lotRepo.ListByAccountAndSecurity(e.accounts[acct].ID, e.target, false)
					if err != nil || len(lots) != 1 {
						t.Fatalf("lots of the target = %v, %v", lots, err)
					}
					allocs = []SellLotAllocation{{LotID: lots[0].ID, Shares: bq("2")}}
				}
				sale := bm("45")
				if _, err := e.env.invSvc.Sell(e.accounts[acct].ID, e.target, day(time.April, 1), bq("2"), nil, &sale, types.ZeroMoney, "", allocs); err != nil {
					t.Fatalf("Sell(target) error = %v", err)
				}
				before := investmentTables(t, e.env)
				err := action(e)
				if dsAccounts[acct].trackLots {
					if err != nil {
						t.Errorf("%s error = %v, want it accepted", name, err)
					}
					return
				}
				assertRefusedUnchanged[*ActionBeforeLaterEventError](t, e.env, name, err, before)
			})
		}
	}
}

// A spin-off writes its price over a price from a trade, but not over a
// manual, an import or an API price, and its reversal deletes only a price
// with the source of a trade. It used to write over the manual price, and the
// reversal then deleted it.
func TestSpinOff_KeepsPricesItDidNotWrite(t *testing.T) {
	for _, tc := range []struct {
		source            price.Source
		afterSpin, undone string
	}{
		{"", "10.0000", "none"},
		{price.SourceTransaction, "10.0000", "none"},
		{price.SourceManual, "12.3400", "12.3400"},
		{price.SourceImport, "12.3400", "12.3400"},
		{price.SourceAPI, "12.3400", "12.3400"},
	} {
		t.Run(fmt.Sprintf("price before: %q", tc.source), func(t *testing.T) {
			e := newMergerEnv(t)
			if tc.source != "" {
				if err := e.env.priceRepo.Create(price.NewPrice(e.child, dsDate, bm("12.34"), tc.source)); err != nil {
					t.Fatalf("Create(price) error = %v", err)
				}
			}
			ca, err := e.env.caSvc.SpinOff(e.parent, e.child, dsDate, SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}, bm("10"))
			if err != nil {
				t.Fatalf("SpinOff() error = %v", err)
			}
			assertStoredPrice(t, e.env, e.child, dsDate, tc.afterSpin)
			if err := e.env.caSvc.DeleteAction(ca.ID); err != nil {
				t.Fatalf("DeleteAction() error = %v", err)
			}
			assertStoredPrice(t, e.env, e.child, dsDate, tc.undone)
		})
	}

	t.Run("a price written over the spin-off's", func(t *testing.T) {
		e := newMergerEnv(t)
		ca, err := e.env.caSvc.SpinOff(e.parent, e.child, dsDate, SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}, bm("10"))
		if err != nil {
			t.Fatalf("SpinOff() error = %v", err)
		}
		if err := e.env.priceRepo.CreateOrUpdate(price.NewPrice(e.child, dsDate, bm("11.11"), price.SourceManual)); err != nil {
			t.Fatalf("CreateOrUpdate(price) error = %v", err)
		}
		if err := e.env.caSvc.DeleteAction(ca.ID); err != nil {
			t.Fatalf("DeleteAction() error = %v", err)
		}
		assertStoredPrice(t, e.env, e.child, dsDate, "11.1100")
	})
}

// A merger exchanged every share of its source held on its date and wrote no
// row of the source, so the shares held after its date are none. The split
// preview used to list an account whose shares a merger had exchanged. The
// merger closed the lots of the account that tracks lots, and a closed lot is
// not open on any date, as for the split itself (ListOpenOnBySecurity).
func TestSharesBySecurityAsOf_AfterAMerger(t *testing.T) {
	e := newMergerEnv(t)
	if err := e.merge(); err != nil {
		t.Fatalf("Merger() error = %v", err)
	}
	for _, tc := range []struct {
		on   types.Date
		want string
	}{
		{day(time.February, 1), "Average One 10"},
		{dsDate, ""}, // the merger exchanged them on that date
		{day(time.June, 1), ""},
	} {
		held, err := e.env.invSvc.SharesBySecurityAsOf(e.parent, tc.on)
		if err != nil {
			t.Fatalf("SharesBySecurityAsOf(%s) error = %v", tc.on, err)
		}
		var got []string
		for _, h := range held {
			got = append(got, fmt.Sprintf("%s %s", h.AccountName, h.Shares))
		}
		if strings.Join(got, ", ") != tc.want {
			t.Errorf("SharesBySecurityAsOf(%s) = %q, want %q", tc.on, strings.Join(got, ", "), tc.want)
		}
	}
}
