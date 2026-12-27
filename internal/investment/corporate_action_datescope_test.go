package investment

import (
	"context"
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
// order the account's buys of the security opened its lots) or, in an account
// that does not track lots, from the position. kid is a row of the spin-off
// security, not of the parent.
type dsOp struct {
	acct   int
	date   types.Date
	kid    bool
	buy    bool
	shares int
	price  int
	lot    int
}

// dsLedger is a random ledger of the parent and the spin-off security in two
// accounts that track lots and two that do not.
type dsLedger struct {
	ops []dsOp
}

// dsParams is a spin-off of the property test. den is the denominator of its
// share ratio: an account that holds n shares of the parent sells a fraction
// of a share for cash when den does not divide n.
type dsParams struct {
	SpinOffParams
	den int
}

var dsAccounts = []struct {
	name      string
	trackLots bool
}{
	{"Lots One", true}, {"Lots Two", true}, {"Average One", false}, {"Average Two", false},
}

func newDSLedger(r *rand.Rand) dsLedger {
	var l dsLedger
	for a := range dsAccounts {
		l.ops = append(l.ops, dsRows(r, a, false, r.IntN(5))...)
		l.ops = append(l.ops, dsRows(r, a, true, r.IntN(3))...)
	}
	slices.SortStableFunc(l.ops, func(x, y dsOp) int { return dsCompare(x, y) })
	return l
}

// dsCompare orders rows as the ledger does (sortLedger): by date, and on one
// date the buys before the sells. Steps on a stored position follow the
// order the rows are entered, so the rows must be entered in this order.
func dsCompare(x, y dsOp) int {
	if c := x.date.Time().Compare(y.date.Time()); c != 0 {
		return c
	}
	switch {
	case x.buy == y.buy:
		return 0
	case x.buy:
		return -1
	}
	return 1
}

// dsRows returns n random rows of one security in account a, in date order.
func dsRows(r *rand.Rand, a int, kid bool, n int) []dsOp {
	dates := []types.Date{day(time.January, 10), day(time.February, 1), dsDate, day(time.April, 1), day(time.May, 1)}
	picked := make([]types.Date, n)
	for i := range picked {
		picked[i] = dates[r.IntN(len(dates))]
	}
	slices.SortFunc(picked, func(x, y types.Date) int { return x.Time().Compare(y.Time()) })
	var ops []dsOp
	var lots []int // shares left in each lot, by the order they opened
	held := 0
	for _, d := range picked {
		if held == 0 || r.IntN(10) < 6 {
			op := dsOp{acct: a, date: d, kid: kid, buy: true, shares: 1 + r.IntN(20), price: 50 + r.IntN(101)}
			lots = append(lots, op.shares)
			held += op.shares
			ops = append(ops, op)
			continue
		}
		op := dsOp{acct: a, date: d, kid: kid}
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
		ops = append(ops, op)
	}
	return ops
}

// The kinds of refusal of the model.
const (
	dsLotSaleAfter      = "a sale after the date from a lot open on the date"
	dsParentRowAfter    = "a row after the date in a position held on the date"
	dsKidRemovalAfter   = "a removal of the spin-off security on or after the date from a position that gets its shares"
	dsKidRowAfterSaleOf = "a row of the spin-off security after the date in a position that sells a fraction of a share"
)

// refusal says why a spin-off p dated dsDate, recorded after every row, is
// refused, or "" when it is not.
func (l dsLedger) refusal(p dsParams) string {
	for a, acct := range dsAccounts {
		held, after := 0, false
		kidAdded, kidRemoved := false, false // rows of the spin-off security after the date
		var lotDates []types.Date
		for _, op := range l.ops {
			if op.acct != a {
				continue
			}
			isAfter := op.date.Time().After(dsDate.Time())
			if op.kid {
				// The spin-off's exchange row adds shares on the date, so a
				// removal on the date comes after it in the ledger order.
				kidAdded = kidAdded || (isAfter && op.buy)
				kidRemoved = kidRemoved || (!op.date.Time().Before(dsDate.Time()) && !op.buy)
				continue
			}
			after = after || isAfter
			if op.buy {
				lotDates = append(lotDates, op.date)
				if !isAfter {
					held += op.shares
				}
				continue
			}
			if acct.trackLots && isAfter && !lotDates[op.lot].Time().After(dsDate.Time()) {
				return dsLotSaleAfter
			}
			if !isAfter {
				held -= op.shares
			}
		}
		if acct.trackLots || held == 0 {
			continue
		}
		switch {
		case after:
			return dsParentRowAfter
		case kidRemoved:
			return dsKidRemovalAfter
		case kidAdded && held%p.den != 0:
			return dsKidRowAfterSaleOf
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
	lots     [][]types.ID // the lots that each account's buys of the parent opened, in order
	kidLots  [][]types.ID // the same for the spin-off security
}

func newDSEnv(t *testing.T) *dsEnv {
	t.Helper()
	e := &dsEnv{env: createCATestEnv(t)}
	e.parent = createSec(t, e.env.secRepo, "PARN").ID
	e.child = createSec(t, e.env.secRepo, "KIDS").ID
	for _, a := range dsAccounts {
		acct := account.NewAccount(a.name, account.TypeInvestment, "USD", types.MustNewMoney("100000"), types.NewDate(2000, time.January, 1))
		acct.TrackLots = a.trackLots
		if err := e.env.accountRepo.Create(t.Context(), acct); err != nil {
			t.Fatalf("Create(account %s) error = %v", a.name, err)
		}
		e.accounts = append(e.accounts, acct)
	}
	e.lots = make([][]types.ID, len(dsAccounts))
	e.kidLots = make([][]types.ID, len(dsAccounts))
	return e
}

func (e *dsEnv) apply(t *testing.T, op dsOp) {
	t.Helper()
	if err := e.write(op); err != nil {
		t.Fatal(err)
	}
}

// write enters one row and returns the error of the write.
func (e *dsEnv) write(op dsOp) error {
	acct := e.accounts[op.acct]
	sec, lots := e.parent, e.lots
	if op.kid {
		sec, lots = e.child, e.kidLots
	}
	shares := bq(fmt.Sprint(op.shares))
	if op.buy {
		p := types.NewMoneyFromInt(int64(op.price))
		txn, err := e.env.invSvc.Buy(context.Background(), acct.ID, sec, op.date, shares, nil, &p, types.ZeroMoney, "")
		if err != nil {
			return fmt.Errorf("Buy(%s, %d on %s) error = %w", acct.Name, op.shares, op.date, err)
		}
		if acct.TrackLots {
			lot, err := e.env.lotRepo.GetBySourceTransaction(context.Background(), txn.ID)
			if err != nil {
				return fmt.Errorf("GetBySourceTransaction() error = %w", err)
			}
			lots[op.acct] = append(lots[op.acct], lot.ID)
		}
		return nil
	}
	p := bm("120")
	var allocs []SellLotAllocation
	if acct.TrackLots {
		allocs = []SellLotAllocation{{LotID: lots[op.acct][op.lot], Shares: shares}}
	}
	if _, err := e.env.invSvc.Sell(context.Background(), acct.ID, sec, op.date, shares, nil, &p, types.ZeroMoney, "", allocs); err != nil {
		return fmt.Errorf("Sell(%s, %d on %s) error = %w", acct.Name, op.shares, op.date, err)
	}
	return nil
}

func (e *dsEnv) spinOff(params SpinOffParams) error {
	_, err := e.env.caSvc.SpinOff(context.Background(), e.parent, e.child, dsDate, params, bm("10"))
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
			lots, err := e.env.lotRepo.ListByAccountAndSecurity(t.Context(), a.ID, sec, true)
			if err != nil {
				t.Fatalf("ListByAccountAndSecurity() error = %v", err)
			}
			for _, l := range lots {
				out = append(out, fmt.Sprintf("lot %s %s bought %s: %s of %s @ %s closed=%t",
					a.Name, names[sec], l.PurchaseDate, l.Shares, l.OriginalShares, l.CostPerShare, l.Closed))
			}
		}
		positions, err := e.env.positionRepo.GetPositionsBySecurity(t.Context(), sec)
		if err != nil {
			t.Fatalf("GetPositionsBySecurity() error = %v", err)
		}
		for _, p := range positions {
			out = append(out, fmt.Sprintf("position %s %s: %s @ %s", names[p.AccountID], names[sec], p.Shares, p.AverageCostPerShare))
		}
		rows, err := e.env.invRepo.ListBySecurity(t.Context(), sec)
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
	t.Parallel()
	params := []dsParams{
		{SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}, 1},
		{SpinOffParams{ShareRatio: 0.5, ParentAllocationPct: 92.5}, 2},
		{SpinOffParams{ShareRatio: 1.0 / 3, ParentAllocationPct: 75}, 3},
	}
	refusedBy := map[string]int{}
	acceptedAfter := 0
	for seed := range uint64(40) {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			r := rand.New(rand.NewPCG(seed, 17))
			ledger := newDSLedger(r)
			p := params[r.IntN(len(params))]

			late := newDSEnv(t)
			for _, op := range ledger.ops {
				late.apply(t, op)
			}
			before := investmentTables(t, late.env)
			err := late.spinOff(p.SpinOffParams)
			if why := ledger.refusal(p); why != "" {
				refusedBy[why]++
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
					if err := onTime.spinOff(p.SpinOffParams); err != nil {
						t.Fatalf("SpinOff() on its date error = %v", err)
					}
					spun = true
					acceptedAfter++
				}
				onTime.apply(t, op)
			}
			if !spun {
				if err := onTime.spinOff(p.SpinOffParams); err != nil {
					t.Fatalf("SpinOff() on its date error = %v", err)
				}
			}
			if got, want := late.state(t), onTime.state(t); got != want {
				t.Errorf("a spin-off recorded after the rows differs from one recorded on its date\nledger: %+v\nlate:\n%s\non time:\n%s", ledger.ops, got, want)
			}
		})
	}
	// The seeds must reach each kind of refusal, and accepted ledgers with rows
	// after the date, or the property says little.
	for _, why := range []string{dsLotSaleAfter, dsParentRowAfter, dsKidRemovalAfter, dsKidRowAfterSaleOf} {
		if refusedBy[why] == 0 {
			t.Errorf("no ledger refused for %q; refused: %v", why, refusedBy)
		}
	}
	if acceptedAfter == 0 {
		t.Errorf("accepted no ledger with rows after the date")
	}
}

// The probe of the defect: a lot and an account that got their shares after
// the spin-off date keep their cost and get no shares of the new security.
func TestSpinOff_LeavesSharesBoughtAfterItsDate(t *testing.T) {
	t.Parallel()
	e := newDSEnv(t)
	e.apply(t, dsOp{acct: 0, date: day(time.January, 2), buy: true, shares: 10, price: 100})
	e.apply(t, dsOp{acct: 0, date: day(time.June, 2), buy: true, shares: 10, price: 200})
	e.apply(t, dsOp{acct: 2, date: day(time.June, 2), buy: true, shares: 10, price: 200})
	if err := e.spinOff(SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}); err != nil {
		t.Fatalf("SpinOff() error = %v", err)
	}
	assertLotCost(t, e.env, e.lots[0][0], "80")
	assertLotCost(t, e.env, e.lots[0][1], "200")
	kids, err := e.env.lotRepo.ListByAccountAndSecurity(t.Context(), e.accounts[0].ID, e.child, true)
	if err != nil || len(kids) != 1 || !kids[0].Shares.Equal(bq("10")) {
		t.Errorf("lots of the new security = %v, %v; want one lot of 10 shares", kids, err)
	}
	pos, err := e.env.positionRepo.GetByAccountAndSecurity(t.Context(), e.accounts[2].ID, e.parent)
	if err != nil || !pos.Shares.Equal(bq("10")) || !pos.AverageCostPerShare.Equal(bm("200")) {
		t.Errorf("position bought after the date = %v, %v; want 10 @ 200", pos, err)
	}
	kidPos, err := e.env.positionRepo.GetByAccountAndSecurity(t.Context(), e.accounts[2].ID, e.child)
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
	_, err := e.env.caSvc.Merger(context.Background(), e.parent, e.target, dsDate, MergerParams{ExchangeRatio: paramDec("2")})
	return err
}

// A merger dated before a row of its source that adds or removes shares is
// refused and writes nothing. A row on its date comes before it, and a row
// that moves no shares (a dividend) does not refuse it.
func TestMerger_DateScope(t *testing.T) {
	t.Parallel()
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
			if _, err := e.env.invSvc.TransferShares(t.Context(), e.accounts[2].ID, e.accounts[3].ID, e.parent, day(time.April, 1), bq("3"), "", nil); err != nil {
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
			if _, err := e.env.invSvc.Dividend(t.Context(), e.accounts[2].ID, e.parent, day(time.April, 1), bm("12.50"), ""); err != nil {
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
			held, err := e.env.invSvc.SharesBySecurity(t.Context(), e.parent)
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
	t.Parallel()
	actions := map[string]func(e mergerEnv, target types.ID) error{
		"merger": func(e mergerEnv, target types.ID) error {
			_, err := e.env.caSvc.Merger(t.Context(), e.parent, target, dsDate, MergerParams{ExchangeRatio: paramDec("2")})
			return err
		},
		"spin-off": func(e mergerEnv, target types.ID) error {
			_, err := e.env.caSvc.SpinOff(t.Context(), e.parent, target, dsDate, SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}, bm("10"))
			return err
		},
	}
	for name, action := range actions {
		t.Run(name+" into itself", func(t *testing.T) {
			e := newMergerEnv(t)
			before := investmentTables(t, e.env)
			assertRefusedUnchanged[*SameSecurityError](t, e.env, name, action(e, e.parent), before)
			if sec, err := e.env.secRepo.GetByID(t.Context(), e.parent); err != nil || sec.Hidden {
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
	t.Parallel()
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
			if _, err := e.env.caSvc.SpinOff(t.Context(), e.parent, other, day(time.April, 1), SpinOffParams{ShareRatio: 1, ParentAllocationPct: 90}, bm("5")); err != nil {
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
// when it removed shares of the target on or after the action date: the
// shares come in on the date, before that row in the ledger order (the
// exchange row adds shares, and the additions of a date come first), and
// change the average that it removed shares at. A removal on the date was
// accepted before HIGH-50. An account that tracks lots gets new lots, so it is
// not refused.
func TestCorporateAction_TargetRemovalAfter(t *testing.T) {
	t.Parallel()
	actions := map[string]func(e mergerEnv) error{
		"merger":   func(e mergerEnv) error { return e.merge() },
		"spin-off": func(e mergerEnv) error { return e.spinOff(SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}) },
	}
	for name, action := range actions {
		for _, sold := range []types.Date{dsDate, day(time.April, 1)} {
			for _, acct := range []int{0, 2} {
				t.Run(fmt.Sprintf("%s, %s, sold on %s", name, dsAccounts[acct].name, sold), func(t *testing.T) {
					e := newMergerEnv(t)
					p := bm("40")
					if _, err := e.env.invSvc.Buy(t.Context(), e.accounts[acct].ID, e.target, day(time.January, 20), bq("6"), nil, &p, types.ZeroMoney, ""); err != nil {
						t.Fatalf("Buy(target) error = %v", err)
					}
					var allocs []SellLotAllocation
					if dsAccounts[acct].trackLots {
						lots, err := e.env.lotRepo.ListByAccountAndSecurity(t.Context(), e.accounts[acct].ID, e.target, false)
						if err != nil || len(lots) != 1 {
							t.Fatalf("lots of the target = %v, %v", lots, err)
						}
						allocs = []SellLotAllocation{{LotID: lots[0].ID, Shares: bq("2")}}
					}
					sale := bm("45")
					if _, err := e.env.invSvc.Sell(t.Context(), e.accounts[acct].ID, e.target, sold, bq("2"), nil, &sale, types.ZeroMoney, "", allocs); err != nil {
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
}

// A spin-off that sells a fraction of a share for cash from the position of an
// account that does not track lots is refused when the account added shares
// of the new security after the spin-off date. The spin-off adds its shares to
// the stored position, after that row, so it sold the fraction at the average
// cost after the row, not at the cost on its date. The review of PR #198 found
// it: 10 shares bought on April 1 at $100, and a spin-off dated March 1 of 2.5
// shares at $80, left 12 shares at $96.0000, not 12 at $96.6667. Without a
// fraction, the spin-off only adds shares, which gives the same position in
// either order, and an account that tracks lots sells the fraction from the
// lots the spin-off opens, so both are accepted.
func TestSpinOff_FractionFromAPositionWithALaterRow(t *testing.T) {
	t.Parallel()
	laterBuy := func(t *testing.T, e mergerEnv, acct int) {
		t.Helper()
		p := bm("100")
		if _, err := e.env.invSvc.Buy(t.Context(), e.accounts[acct].ID, e.child, day(time.April, 1), bq("10"), nil, &p, types.ZeroMoney, ""); err != nil {
			t.Fatalf("Buy(spin-off security) error = %v", err)
		}
	}
	for _, ratio := range []float64{0.25, 0.05} {
		t.Run(fmt.Sprintf("ratio %v, a fraction to sell", ratio), func(t *testing.T) {
			e := newMergerEnv(t)
			laterBuy(t, e, 2)
			before := investmentTables(t, e.env)
			err := e.spinOff(SpinOffParams{ShareRatio: ratio, ParentAllocationPct: 80})
			assertRefusedUnchanged[*ActionBeforeLaterEventError](t, e.env, "a buy after the date", err, before)
			if err != nil && !strings.Contains(err.Error(), "the buy of KIDS on "+day(time.April, 1).String()) {
				t.Errorf("error = %v, want it to name the buy of KIDS on April 1", err)
			}
		})
	}

	t.Run("no fraction to sell", func(t *testing.T) {
		e := newMergerEnv(t)
		laterBuy(t, e, 2)
		if err := e.spinOff(SpinOffParams{ShareRatio: 0.5, ParentAllocationPct: 80}); err != nil {
			t.Fatalf("SpinOff() error = %v", err)
		}
		// 10 bought at $100, and 5 from the spin-off at $200 of basis / 5.
		pos, err := e.env.positionRepo.GetByAccountAndSecurity(t.Context(), e.accounts[2].ID, e.child)
		if err != nil || !pos.Shares.Equal(bq("15")) || !pos.AverageCostPerShare.Equal(bm("80")) {
			t.Errorf("position of the spin-off security = %v, %v; want 15 @ 80", pos, err)
		}
	})

	t.Run("an account that tracks lots", func(t *testing.T) {
		e := newMergerEnv(t)
		laterBuy(t, e, 0)
		if err := e.spinOff(SpinOffParams{ShareRatio: 0.25, ParentAllocationPct: 80}); err != nil {
			t.Fatalf("SpinOff() error = %v", err)
		}
		lots, err := e.env.lotRepo.ListByAccountAndSecurity(t.Context(), e.accounts[0].ID, e.child, false)
		if err != nil {
			t.Fatalf("ListByAccountAndSecurity() error = %v", err)
		}
		want := []struct {
			bought       types.Date
			shares, cost string
		}{
			{day(time.January, 10), "2", "80"}, // 2.5 at $80, less the fraction
			{day(time.April, 1), "10", "100"},
		}
		if len(lots) != len(want) {
			t.Fatalf("lots of the spin-off security = %d, want %d", len(lots), len(want))
		}
		for i, w := range want {
			l := lots[i]
			if !l.PurchaseDate.Equal(w.bought) || !l.Shares.Equal(bq(w.shares)) || !l.CostPerShare.Equal(bm(w.cost)) {
				t.Errorf("lot %d = bought %s, %s @ %s; want bought %s, %s @ %s",
					i, l.PurchaseDate, l.Shares, l.CostPerShare, w.bought, w.shares, w.cost)
			}
		}
	})
}

// A merger or a spin-off dated before a row that a later merger or spin-off
// wrote (an exchange row, or a cash-in-lieu sale) is refused with the name of
// that action, and the remedy to reverse it. It used to tell the user to
// delete the exchange row and enter it again, which tmoney refuses
// (IsExchangeRowError), or to delete the cash-in-lieu sale, which leaves the
// action without its sale.
func TestCorporateAction_BlockedByARowOfALaterAction(t *testing.T) {
	t.Parallel()
	april := day(time.April, 1)
	type later struct {
		name   string
		into   func(e mergerEnv) types.ID                      // the security that gets the row
		record func(t *testing.T, e mergerEnv, other types.ID) // dated April 1
		event  string
		remedy string // with %s for the action refused
	}
	source := func(e mergerEnv) types.ID { return e.parent }
	target := func(e mergerEnv) types.ID { return e.target }
	laters := []later{
		{"a spin-off into the source", source, func(t *testing.T, e mergerEnv, other types.ID) {
			if _, err := e.env.caSvc.SpinOff(t.Context(), other, e.parent, april, SpinOffParams{ShareRatio: 1, ParentAllocationPct: 90}, bm("5")); err != nil {
				t.Fatalf("SpinOff(OTHR into PARN) error = %v", err)
			}
		}, "the spin-off of OTHR on " + april.String(), "reverse the spin-off of OTHR, record the %s, then record the spin-off of OTHR again"},
		{"a merger into the source", source, func(t *testing.T, e mergerEnv, other types.ID) {
			if _, err := e.env.caSvc.Merger(t.Context(), other, e.parent, april, MergerParams{ExchangeRatio: paramDec("1")}); err != nil {
				t.Fatalf("Merger(OTHR into PARN) error = %v", err)
			}
		}, "the merger of OTHR on " + april.String(), "tmoney cannot reverse a merger, so date the %s after it"},
		{"a cash-in-lieu sale of the target", target, func(t *testing.T, e mergerEnv, other types.ID) {
			if _, err := e.env.caSvc.SpinOff(t.Context(), other, e.target, april, SpinOffParams{ShareRatio: 0.5, ParentAllocationPct: 90}, bm("5")); err != nil {
				t.Fatalf("SpinOff(OTHR into KIDS) error = %v", err)
			}
		}, "the spin-off of OTHR on " + april.String(), "reverse the spin-off of OTHR, record the %s, then record the spin-off of OTHR again"},
	}
	actions := map[string]func(e mergerEnv) error{
		"merger":   func(e mergerEnv) error { return e.merge() },
		"spin-off": func(e mergerEnv) error { return e.spinOff(SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}) },
	}
	for name, action := range actions {
		for _, lt := range laters {
			t.Run(name+" before "+lt.name, func(t *testing.T) {
				e := newMergerEnv(t)
				// An earlier spin-off into the same security, in another
				// account: the error names the action on the date of the row.
				earlier := createSec(t, e.env.secRepo, "EARL").ID
				p := bm("50")
				if _, err := e.env.invSvc.Buy(t.Context(), e.accounts[3].ID, earlier, day(time.January, 10), bq("4"), nil, &p, types.ZeroMoney, ""); err != nil {
					t.Fatalf("Buy(EARL) error = %v", err)
				}
				if _, err := e.env.caSvc.SpinOff(t.Context(), earlier, lt.into(e), day(time.February, 1), SpinOffParams{ShareRatio: 1, ParentAllocationPct: 90}, bm("5")); err != nil {
					t.Fatalf("SpinOff(EARL) error = %v", err)
				}
				// 3 shares in the account that does not track lots: a spin-off
				// at 0.5 sells a fraction of a share for cash.
				other := createSec(t, e.env.secRepo, "OTHR").ID
				if _, err := e.env.invSvc.Buy(t.Context(), e.accounts[2].ID, other, day(time.January, 10), bq("3"), nil, &p, types.ZeroMoney, ""); err != nil {
					t.Fatalf("Buy(OTHR) error = %v", err)
				}
				lt.record(t, e, other)
				before := investmentTables(t, e.env)
				err := action(e)
				assertRefusedUnchanged[*ActionBeforeLaterEventError](t, e.env, lt.name, err, before)
				if err == nil {
					return
				}
				msg := err.Error()
				if remedy := fmt.Sprintf(lt.remedy, name); !strings.Contains(msg, lt.event) || !strings.Contains(msg, remedy) {
					t.Errorf("error = %q, want it to name %q and say %q", msg, lt.event, remedy)
				}
				if strings.Contains(msg, "exchange of") || strings.Contains(msg, "delete the") {
					t.Errorf("error = %q, want no step to delete a row that the action wrote", msg)
				}
			})
		}
	}

	// The remedy works: with the later spin-off reversed, the merger is
	// accepted, and the later spin-off then too. (A spin-off into a security
	// that has rows of its own cannot be reversed, so this uses the spin-off
	// into the target, which has no rows before the merger.)
	t.Run("the remedy", func(t *testing.T) {
		e := newMergerEnv(t)
		other := createSec(t, e.env.secRepo, "OTHR").ID
		p := bm("50")
		if _, err := e.env.invSvc.Buy(t.Context(), e.accounts[2].ID, other, day(time.January, 10), bq("3"), nil, &p, types.ZeroMoney, ""); err != nil {
			t.Fatalf("Buy(OTHR) error = %v", err)
		}
		params := SpinOffParams{ShareRatio: 0.5, ParentAllocationPct: 90}
		ca, err := e.env.caSvc.SpinOff(t.Context(), other, e.target, april, params, bm("5"))
		if err != nil {
			t.Fatalf("SpinOff(OTHR into KIDS) error = %v", err)
		}
		if _, refused := errors.AsType[*ActionBeforeLaterEventError](e.merge()); !refused {
			t.Fatalf("Merger() before the spin-off's cash-in-lieu sale was not refused")
		}
		if err := e.env.caSvc.DeleteAction(t.Context(), ca.ID); err != nil {
			t.Fatalf("DeleteAction() error = %v", err)
		}
		if err := e.merge(); err != nil {
			t.Fatalf("Merger(PARN into KIDS) error = %v", err)
		}
		if _, err := e.env.caSvc.SpinOff(t.Context(), other, e.target, april, params, bm("5")); err != nil {
			t.Fatalf("SpinOff(OTHR into KIDS) again error = %v", err)
		}
	})
}

// A spin-off writes its price over a price from a trade, but not over a
// manual, an import or an API price, and its reversal deletes only a price
// with the source of a trade. It used to write over the manual price, and the
// reversal then deleted it.
func TestSpinOff_KeepsPricesItDidNotWrite(t *testing.T) {
	t.Parallel()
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
				if err := e.env.priceRepo.Create(t.Context(), price.NewPrice(e.child, dsDate, bm("12.34"), tc.source)); err != nil {
					t.Fatalf("Create(price) error = %v", err)
				}
			}
			ca, err := e.env.caSvc.SpinOff(t.Context(), e.parent, e.child, dsDate, SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}, bm("10"))
			if err != nil {
				t.Fatalf("SpinOff() error = %v", err)
			}
			assertStoredPrice(t, e.env, e.child, dsDate, tc.afterSpin)
			if err := e.env.caSvc.DeleteAction(t.Context(), ca.ID); err != nil {
				t.Fatalf("DeleteAction() error = %v", err)
			}
			assertStoredPrice(t, e.env, e.child, dsDate, tc.undone)
		})
	}

	t.Run("a price written over the spin-off's", func(t *testing.T) {
		e := newMergerEnv(t)
		ca, err := e.env.caSvc.SpinOff(t.Context(), e.parent, e.child, dsDate, SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}, bm("10"))
		if err != nil {
			t.Fatalf("SpinOff() error = %v", err)
		}
		if err := e.env.priceRepo.CreateOrUpdate(t.Context(), price.NewPrice(e.child, dsDate, bm("11.11"), price.SourceManual)); err != nil {
			t.Fatalf("CreateOrUpdate(price) error = %v", err)
		}
		if err := e.env.caSvc.DeleteAction(t.Context(), ca.ID); err != nil {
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
	t.Parallel()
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
		held, err := e.env.invSvc.SharesBySecurityAsOf(t.Context(), e.parent, tc.on)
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
