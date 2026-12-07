package investment

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alpacahq/alpacadecimal"
	"github.com/haskovec/tmoney/internal/types"
)

// TestAverageCostLedger_Property is a property test for an account that does
// not track lots. Each case enters a random ledger of buys, reinvests, sells
// and fee liquidations in a random date order, then deletes or edits random
// rows. A model of the ledger, kept here, says whether each change leaves
// every row with the shares it removes. If it does, the change must succeed
// and the stored position must be the model's. If it does not, the change
// must be refused, and the ledger and the position must not change.
//
// The rows have different dates, so the model orders them by date alone. A
// failure names its seed; run it again with -run 'TestAverageCostLedger_Property/seed=N$'.
func TestAverageCostLedger_Property(t *testing.T) {
	env := createFullTestService(t)
	acct := createInvAccount(t, env.accountRepo, "Property Brokerage")
	cases := uint64(24)
	if testing.Short() {
		cases = 6
	}
	for seed := range cases {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			m := &ledgerModel{
				t:    t,
				env:  env,
				acct: acct.ID,
				sec:  createSec(t, env.secRepo, fmt.Sprintf("PROP%03d", seed)).ID,
				rng:  rand.New(rand.NewPCG(seed, 0x6c65646765)),
				used: make(map[int]bool),
			}
			m.run()
		})
	}
	if _, err := env.svc.RebuildPositions(acct.ID); err != nil {
		t.Errorf("RebuildPositions() error = %v: a change left a ledger that does not replay", err)
	}
}

// modelRow is one row of the model ledger.
type modelRow struct {
	id     types.ID
	typ    TransactionType
	date   types.Date
	shares alpacadecimal.Decimal
	price  alpacadecimal.Decimal
}

func (r modelRow) adds() bool {
	return r.typ == TransactionTypeBuy || r.typ == TransactionTypeReinvestDividend
}

func (r modelRow) String() string {
	return fmt.Sprintf("%s %s %s @ %s", r.date, r.typ, r.shares, r.price.StringFixed(2))
}

// replayModelLedger replays rows oldest first and returns the shares and the
// average cost they leave. ok is false when a row removes more shares than
// are held at it.
func replayModelLedger(rows []modelRow) (shares, avg alpacadecimal.Decimal, ok bool) {
	sorted := slices.SortedFunc(slices.Values(rows), func(a, b modelRow) int {
		return a.date.Time().Compare(b.date.Time())
	})
	shares, cost := alpacadecimal.Zero, alpacadecimal.Zero
	for _, r := range sorted {
		if r.adds() {
			cost = cost.Add(r.shares.Mul(r.price))
			shares = shares.Add(r.shares)
			continue
		}
		if shares.LessThan(r.shares) {
			return shares, alpacadecimal.Zero, false
		}
		// A removal keeps the average cost.
		left := shares.Sub(r.shares)
		cost = cost.Mul(left).Div(shares)
		shares = left
	}
	if shares.IsZero() {
		return shares, alpacadecimal.Zero, true
	}
	return shares, cost.Div(shares), true
}

type ledgerModel struct {
	t         *testing.T
	env       *testServiceEnv
	acct, sec types.ID
	rng       *rand.Rand
	rows      []modelRow   // the rows the service holds
	used      map[int]bool // day offsets in use, so every row has its own date
}

func (m *ledgerModel) run() {
	planned := m.plan(3 + m.rng.IntN(8))
	m.rng.Shuffle(len(planned), func(i, j int) { planned[i], planned[j] = planned[j], planned[i] })
	for _, r := range planned {
		next := append(slices.Clone(m.rows), r)
		m.apply("insert "+r.String(), next, len(next)-1, func() (*Transaction, error) { return m.create(r) })
	}
	for range 5 {
		if len(m.rows) == 0 {
			return
		}
		i := m.rng.IntN(len(m.rows))
		old := m.rows[i]
		if m.rng.IntN(3) == 0 {
			next := slices.Delete(slices.Clone(m.rows), i, i+1)
			m.apply("delete "+old.String(), next, -1, func() (*Transaction, error) {
				return nil, m.env.svc.DeleteTransaction(old.id)
			})
			continue
		}
		edited := m.edit(old)
		next := slices.Clone(m.rows)
		next[i] = edited
		m.apply("edit "+old.String()+" to "+edited.String(), next, i, func() (*Transaction, error) {
			return m.update(old, edited)
		})
	}
}

// plan returns n rows in date order in which no row removes more shares than
// are held at it. They are entered in another order, so some of them can be
// refused when they are entered.
func (m *ledgerModel) plan(n int) []modelRow {
	days := make([]types.Date, n)
	for i := range days {
		days[i] = m.newDay()
	}
	slices.SortFunc(days, func(a, b types.Date) int { return a.Time().Compare(b.Time()) })
	rows := make([]modelRow, 0, n)
	held := alpacadecimal.Zero
	for _, d := range days {
		r := modelRow{date: d, price: m.price()}
		if held.IsPositive() && m.rng.IntN(5) < 2 {
			r.typ = []TransactionType{TransactionTypeSell, TransactionTypeFeeLiquidation}[m.rng.IntN(2)]
			r.shares = m.sharesUpTo(held)
			held = held.Sub(r.shares)
		} else {
			r.typ = []TransactionType{TransactionTypeBuy, TransactionTypeReinvestDividend}[m.rng.IntN(2)]
			r.shares = m.sharesUpTo(alpacadecimal.NewFromInt(20))
			held = held.Add(r.shares)
		}
		rows = append(rows, r)
	}
	return rows
}

// edit returns a random change of the row: its shares, its price, its date,
// or more than one of them.
func (m *ledgerModel) edit(old modelRow) modelRow {
	r := old
	r.shares = m.sharesUpTo(old.shares.Mul(alpacadecimal.NewFromInt(2)))
	if m.rng.IntN(2) == 0 {
		r.price = m.price()
	}
	if m.rng.IntN(2) == 0 {
		r.date = m.newDay()
	}
	return r
}

// newDay returns a date in 2023 or 2024 that no other row has used.
func (m *ledgerModel) newDay() types.Date {
	for {
		offset := m.rng.IntN(700)
		if !m.used[offset] {
			m.used[offset] = true
			return types.NewDate(2023, time.January, 1).AddDays(offset)
		}
	}
}

// sharesUpTo returns between 0.01 and max shares, in hundredths.
func (m *ledgerModel) sharesUpTo(max alpacadecimal.Decimal) alpacadecimal.Decimal {
	hundredths := max.Mul(alpacadecimal.NewFromInt(100)).IntPart()
	return alpacadecimal.New(1+m.rng.Int64N(hundredths), -2)
}

// price returns a price per share between $1.00 and $200.00.
func (m *ledgerModel) price() alpacadecimal.Decimal {
	return alpacadecimal.New(100+m.rng.Int64N(19901), -2)
}

func (m *ledgerModel) create(r modelRow) (*Transaction, error) {
	q, p := types.MustNewQuantity(r.shares.String()), types.MustNewMoney(r.price.StringFixed(2))
	switch r.typ {
	case TransactionTypeBuy:
		return m.env.svc.Buy(m.acct, m.sec, r.date, q, nil, &p, types.ZeroMoney, "")
	case TransactionTypeReinvestDividend:
		return m.env.svc.ReinvestDividend(m.acct, m.sec, r.date, q, nil, &p, "")
	case TransactionTypeSell:
		return m.env.svc.Sell(m.acct, m.sec, r.date, q, nil, &p, types.ZeroMoney, "", nil)
	default:
		return m.env.svc.FeeLiquidation(m.acct, m.sec, r.date, q, nil, &p, types.ZeroMoney, "", nil)
	}
}

func (m *ledgerModel) update(old, r modelRow) (*Transaction, error) {
	q, p := types.MustNewQuantity(r.shares.String()), types.MustNewMoney(r.price.StringFixed(2))
	switch old.typ {
	case TransactionTypeBuy:
		return m.env.editSvc.UpdateBuy(old.id, m.acct, m.sec, r.date, q, nil, &p, types.ZeroMoney, "")
	case TransactionTypeReinvestDividend:
		return m.env.editSvc.UpdateReinvestDividend(old.id, m.acct, m.sec, r.date, q, nil, &p, "")
	case TransactionTypeSell:
		return m.env.editSvc.UpdateSell(old.id, m.acct, m.sec, r.date, q, nil, &p, types.ZeroMoney, "", nil)
	default:
		return m.env.editSvc.UpdateFeeLiquidation(old.id, m.acct, m.sec, r.date, q, nil, &p, types.ZeroMoney, "", nil)
	}
}

// apply makes a change that the model says gives the rows next. written is
// the index in next of the row the change writes, or -1 for a delete.
func (m *ledgerModel) apply(what string, next []modelRow, written int, change func() (*Transaction, error)) {
	m.t.Helper()
	_, _, valid := replayModelLedger(next)
	txn, err := change()
	switch {
	case valid && err != nil:
		m.t.Fatalf("%s: error = %v, but the model says every row keeps its shares\n%s", what, err, dumpModelLedger(next))
	case !valid && err == nil:
		m.t.Fatalf("%s: accepted, but the model says a row is short of shares\n%s", what, dumpModelLedger(next))
	}
	if valid {
		if written >= 0 {
			next[written].id = txn.ID
		}
		m.rows = next
	}
	m.check(what)
}

// check compares the service's ledger and stored position with the model's.
func (m *ledgerModel) check(what string) {
	m.t.Helper()
	txns, err := m.env.invRepo.ListByAccount(m.acct, TransactionFilter{SecurityID: &m.sec})
	if err != nil {
		m.t.Fatalf("%s: ListByAccount() error = %v", what, err)
	}
	var got, want []types.ID
	for _, txn := range txns {
		got = append(got, txn.ID)
	}
	for _, r := range m.rows {
		want = append(want, r.id)
	}
	slices.SortFunc(got, compareIDs)
	slices.SortFunc(want, compareIDs)
	if !slices.Equal(got, want) {
		m.t.Fatalf("%s: the ledger has rows %v, the model has %v\n%s", what, got, want, dumpModelLedger(m.rows))
	}

	shares, avg, valid := replayModelLedger(m.rows)
	if !valid {
		m.t.Fatalf("%s: the model ledger is short of shares\n%s", what, dumpModelLedger(m.rows))
	}
	pos, err := m.env.positionRepo.GetByAccountAndSecurity(m.acct, m.sec)
	if err != nil {
		m.t.Fatalf("%s: GetByAccountAndSecurity() error = %v", what, err)
	}
	// The stored average keeps 4 places; the replay and the model can differ
	// in the last of them.
	tolerance := alpacadecimal.New(1, -4)
	if !pos.Shares.Decimal().Equal(shares) ||
		(shares.IsPositive() && pos.AverageCostPerShare.Decimal().Sub(avg).Abs().GreaterThan(tolerance)) {
		m.t.Fatalf("%s: position = %s @ %s, the model gives %s @ %s\n%s",
			what, pos.Shares, pos.AverageCostPerShare, shares, avg.StringFixed(4), dumpModelLedger(m.rows))
	}
}

func compareIDs(a, b types.ID) int { return strings.Compare(a.String(), b.String()) }

func dumpModelLedger(rows []modelRow) string {
	sorted := slices.SortedFunc(slices.Values(rows), func(a, b modelRow) int {
		return a.date.Time().Compare(b.date.Time())
	})
	var b strings.Builder
	for _, r := range sorted {
		fmt.Fprintf(&b, "  %s\n", r)
	}
	return b.String()
}
