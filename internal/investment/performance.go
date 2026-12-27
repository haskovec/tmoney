package investment

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sort"

	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/types"
)

// Money-weighted (IRR) and time-weighted (TWR) return for an account, both
// measured against external flows (see specs/investment-total-return.md,
// "Money- and time-weighted return").

// accountPerformance is the result of computeAccountPerformance. A nil
// pointer means the ledger cannot define the figure.
type accountPerformance struct {
	MoneyWeightedReturnPct           *float64
	MoneyWeightedReturnAnnualizedPct *float64
	TimeWeightedReturnPct            *float64
	TimeWeightedReturnAnnualizedPct  *float64
}

// daysPerYear is the day-count basis for annualising both figures.
const daysPerYear = 365.25

// externalFlow reports the signed amount that crossed the account boundary in
// this transaction (positive into the account) and whether the transaction is
// an external flow at all. A share transfer carries the cost basis that moved
// with the shares: the ledger stores no market value for it. Merger cash
// consideration and spin-off cash-in-lieu are posted as `deposit` rows but
// are proceeds of a holding, so they are internal like a dividend.
func externalFlow(t *Transaction) (types.Money, bool) {
	switch t.Type {
	case TransactionTypeDeposit:
		if isCorporateActionCash(t) {
			return types.ZeroMoney, false
		}
		return t.TotalAmount, true
	case TransactionTypeWithdrawal, TransactionTypeTransferCash, TransactionTypeTransferShares:
		return t.TotalAmount, true
	}
	return types.ZeroMoney, false
}

// computeAccountPerformance derives IRR and TWR for the account as of asOf.
// Transactions dated after asOf are ignored.
func (b *accountBook) computeAccountPerformance(ctx context.Context, asOf types.Date) (accountPerformance, error) {
	var perf accountPerformance

	txns := make([]*Transaction, 0, len(b.txns))
	for _, t := range b.txns {
		if !t.Date.After(asOf) {
			txns = append(txns, t)
		}
	}
	if len(txns) == 0 {
		return perf, nil
	}
	sortLedger(txns)

	// Checkpoints are the dates the chain is valued on: the first ledger
	// date and every date with a net external flow. Both maps are keyed by
	// the date's string form: types.Date wraps a time.Time, and two equal
	// dates scanned from different rows need not compare equal as values.
	flowByDate := make(map[string]types.Money)
	checkpointSet := map[string]types.Date{txns[0].Date.String(): txns[0].Date}
	for _, t := range txns {
		f, ok := externalFlow(t)
		if !ok {
			continue
		}
		key := t.Date.String()
		prev, seen := flowByDate[key]
		if !seen {
			prev = types.ZeroMoney
		}
		flowByDate[key] = prev.Add(f)
		checkpointSet[key] = t.Date
	}
	checkpoints := make([]types.Date, 0, len(checkpointSet))
	for _, d := range checkpointSet {
		checkpoints = append(checkpoints, d)
	}
	sort.Slice(checkpoints, func(i, j int) bool { return checkpoints[i].Before(checkpoints[j]) })

	w, err := newLedgerWalker(ctx, b, txns, asOf)
	if err != nil {
		return perf, err
	}

	// A sub-period is chained only when the account was worth something at
	// its start. chainedDays counts the days of the chained sub-periods: the
	// days that the TWR measures, and so the days that it is annualized over.
	var (
		factor      = 1.0
		chained     bool
		chainedDays float64
		prevValue   float64
		prevDate    types.Date
		flows       []cashFlow
	)
	for _, d := range checkpoints {
		if err := w.advanceTo(ctx, d); err != nil {
			return perf, err
		}
		v := w.value(d).Float64()
		f := flowByDate[d.String()].Float64()
		if prevValue > 0 {
			// The flow lands on this date; the sub-period closes at what
			// the account was worth just before it arrived.
			factor *= math.Max(v-f, 0) / prevValue
			chained = true
			chainedDays += daysBetween(prevDate, d)
		}
		prevValue, prevDate = v, d
		if f != 0 {
			flows = append(flows, cashFlow{date: d, amount: -f})
		}
	}

	if err := w.advanceTo(ctx, asOf); err != nil {
		return perf, err
	}
	endValue := w.value(asOf).Float64()
	if prevValue > 0 && prevDate.Before(asOf) {
		factor *= math.Max(endValue, 0) / prevValue
		chained = true
		chainedDays += daysBetween(prevDate, asOf)
	}

	if chained {
		perf.TimeWeightedReturnPct = ptrPct(factor - 1)
		if chainedDays >= 365 && factor > 0 {
			perf.TimeWeightedReturnAnnualizedPct = ptrPct(math.Pow(factor, daysPerYear/chainedDays) - 1)
		}
	}

	// The closing value is the last flow. A closing value of 0 adds nothing
	// to the IRR, so when money has come out, the IRR ends at the last flow:
	// the days after an account was emptied are not part of its span. With
	// no money out at all, the 0 is a total loss (−100 %).
	if endValue != 0 || !slices.ContainsFunc(flows, func(f cashFlow) bool { return f.amount > 0 }) {
		flows = append(flows, cashFlow{date: asOf, amount: endValue})
	}
	if x, ok := solveXIRR(flows); ok {
		// x = ln(1+r) per year. The holding-period figure compounds it over
		// the flows' own span, from the first flow to the last; the annual
		// figure is reported only once that span reaches a year. The first
		// ledger row can be years before the first flow, and the as-of date
		// years after the last, and a rate for a few days raised to a year
		// is absurd or overflows to +Inf.
		spanDays := daysBetween(flows[0].date, flows[len(flows)-1].date)
		perf.MoneyWeightedReturnPct = ptrPct(math.Exp(x*spanDays/daysPerYear) - 1)
		if spanDays >= 365 {
			perf.MoneyWeightedReturnAnnualizedPct = ptrPct(math.Exp(x) - 1)
		}
	}
	return perf, nil
}

// ptrPct converts a rate (0.1 = 10 %) to a heap-allocated percent.
func ptrPct(rate float64) *float64 {
	p := rate * 100
	return &p
}

// daysBetween returns the whole days from a to b (negative when b is earlier).
func daysBetween(a, b types.Date) float64 {
	return b.Time().Sub(a.Time()).Hours() / 24
}

// cashFlow is one dated amount from the investor's point of view: money paid
// into the account is negative, money taken out (or the closing value) is
// positive.
type cashFlow struct {
	date   types.Date
	amount float64
}

// solveXIRR returns x = ln(1+r), where r is the annual rate at which
// Σ amount_i · e^(−x · years_i) is zero. Solving for x rather than r lets the
// root sit arbitrarily close to r = −1 (a large one-day loss) or far above
// r = 1e6 (a large one-day gain) without the bracket missing it. It needs a
// negative flow and a later flow at least one day apart. Flows that never
// return anything positive are a total loss and report x = −Inf (r = −100 %).
// A root with |x · span| > 700 is not searched for: e^(x · span), the
// holding-period figure, would not be finite.
func solveXIRR(flows []cashFlow) (float64, bool) {
	if len(flows) < 2 {
		return 0, false
	}
	first, lastDate := flows[0].date, flows[0].date
	hasPos, hasNeg := false, false
	for _, f := range flows {
		if f.date.Before(first) {
			first = f.date
		}
		if f.date.After(lastDate) {
			lastDate = f.date
		}
		hasPos = hasPos || f.amount > 0
		hasNeg = hasNeg || f.amount < 0
	}
	spanDays := daysBetween(first, lastDate)
	if !hasNeg || spanDays < 1 {
		return 0, false
	}
	if !hasPos {
		return math.Inf(-1), true
	}

	// npv has the sign of Σ amount_i · e^(−x · years_i), which is all that
	// the bisection reads. Every term is divided by e^m, where m is the
	// largest exponent, so no term overflows to ±Inf, and two infinite terms
	// of opposite sign never give NaN. years_i runs from 0 to span, so m is
	// 0 or −x · span.
	span := spanDays / daysPerYear
	npv := func(x float64) float64 {
		m := math.Max(0, -x*span)
		sum := 0.0
		for _, f := range flows {
			t := daysBetween(first, f.date) / daysPerYear
			sum += f.amount * math.Exp(-x*t-m)
		}
		return sum
	}

	// Expand the bracket outward from 0 until the sign changes, then
	// bisect. The bracket stops at ±limit, where |x · span| = 700.
	limit := 700 / span
	lo, hi := -math.Min(1, limit), math.Min(1, limit)
	fLo, fHi := npv(lo), npv(hi)
	for fLo*fHi > 0 && hi < limit {
		lo, hi = math.Max(lo*2, -limit), math.Min(hi*2, limit)
		fLo, fHi = npv(lo), npv(hi)
	}
	if fLo*fHi > 0 {
		return 0, false
	}
	if fLo == 0 {
		// The bisection moves lo to mid whenever fLo*fMid is not negative,
		// so with fLo == 0 it would leave a root at lo. It does reach a
		// root at hi, because lo then moves toward hi at each step.
		return lo, true
	}
	for range 200 {
		mid := (lo + hi) / 2
		fMid := npv(mid)
		if fMid == 0 || hi-lo < 1e-12 {
			return mid, true
		}
		if fLo*fMid < 0 {
			hi = mid
		} else {
			lo, fLo = mid, fMid
		}
	}
	return (lo + hi) / 2, true
}

// ledgerWalker rebuilds an account's cash and positions at successive dates
// from one ascending ledger.
type ledgerWalker struct {
	book *accountBook
	txns []*Transaction
	next int

	cash      types.Money
	positions map[types.ID]*Position
	events    map[types.ID][]replayEvent // splits, spin-offs and mergers of the security, ascending
	eventIdx  map[types.ID]int
	splits    map[types.ID][]splitEvent   // ascending, to read stored prices in the walker's units
	prices    map[types.ID][]*price.Price // ascending by date
}

// newLedgerWalker starts a walk of txns, which are in ledger order. It loads the
// price history up to asOf of every security that they move shares of.
func newLedgerWalker(ctx context.Context, book *accountBook, txns []*Transaction, asOf types.Date) (*ledgerWalker, error) {
	var secIDs []types.ID
	seen := make(map[types.ID]bool)
	for _, t := range txns {
		if t.movesPosition() && !seen[t.SecurityID.ID] {
			seen[t.SecurityID.ID] = true
			secIDs = append(secIDs, t.SecurityID.ID)
		}
	}
	prices, err := book.svc.priceRepo.GetPriceHistories(ctx, secIDs, asOf)
	if err != nil {
		return nil, fmt.Errorf("failed to load price history for performance: %w", err)
	}
	return &ledgerWalker{
		book:      book,
		txns:      txns,
		cash:      types.ZeroMoney,
		positions: make(map[types.ID]*Position),
		events:    make(map[types.ID][]replayEvent),
		eventIdx:  make(map[types.ID]int),
		splits:    make(map[types.ID][]splitEvent),
		prices:    prices,
	}, nil
}

// movesPosition reports whether the walk applies the row to a position.
func (t *Transaction) movesPosition() bool {
	return t.SecurityID.Valid && t.Shares.Valid && !t.Shares.Quantity.IsZero()
}

// advanceTo applies every transaction dated on or before date, then every
// split, spin-off or merger dated on or before it. A transaction comes after
// the actions of its security dated before it and before those of its own
// date, as in replayPosition, so a buy after a spin-off keeps its full cost.
// Dates must be non-decreasing across calls.
func (w *ledgerWalker) advanceTo(ctx context.Context, date types.Date) error {
	for w.next < len(w.txns) && !w.txns[w.next].Date.After(date) {
		t := w.txns[w.next]
		w.next++
		if t.Type.AffectsCash() {
			w.cash = w.cash.Add(t.TotalAmount)
		}
		if !t.movesPosition() {
			continue
		}
		pos, err := w.position(ctx, t.SecurityID.ID)
		if err != nil {
			return err
		}
		w.applyEventsBefore(t.SecurityID.ID, pos, t.Date)
		applyShareTransaction(pos, t)
	}
	// A checkpoint is valued at the end of its day, after its actions.
	for secID, pos := range w.positions {
		w.applyEventsBefore(secID, pos, date.AddDays(1))
	}
	return nil
}

// applyEventsBefore applies the security's corporate actions dated before
// date that the walker has not applied yet.
func (w *ledgerWalker) applyEventsBefore(secID types.ID, pos *Position, date types.Date) {
	w.eventIdx[secID] = applyDueEvents(pos, w.events[secID], w.eventIdx[secID], date)
}

// applyShareTransaction mutates pos for one share-bearing transaction. A
// removal larger than the running position clamps to zero instead of
// failing: this is a display figure, and an inconsistent ledger is repaired
// by RebuildPositions, not here.
func applyShareTransaction(pos *Position, t *Transaction) {
	shares := t.Shares.Quantity
	add := func() {
		p := types.ZeroMoney
		switch {
		case t.PricePerShare.Valid:
			p = t.PricePerShare.Money
		case !shares.IsZero():
			p = t.TotalAmount.Abs().Quo(shares.Decimal())
		}
		_ = pos.AddShares(shares, p)
	}
	remove := func() {
		if pos.Shares.Cmp(shares) <= 0 {
			pos.Shares = types.ZeroQuantity
			return
		}
		_ = pos.RemoveShares(shares)
	}
	switch t.Type {
	case TransactionTypeBuy, TransactionTypeReinvestDividend, TransactionTypeExchange:
		add()
	case TransactionTypeSell, TransactionTypeFeeLiquidation:
		remove()
	case TransactionTypeTransferShares:
		if t.TotalAmount.IsNegative() {
			remove()
		} else {
			add()
		}
	}
}

// position returns the running position for a security, reading its
// corporate actions on first use. The actions are the
// replay events of an average-cost position (replayEventsFor): a split, a
// spin-off that keeps the parent's part of the cost, and a merger that ends
// the position, whose shares leave without a ledger row.
func (w *ledgerWalker) position(ctx context.Context, secID types.ID) (*Position, error) {
	if pos, ok := w.positions[secID]; ok {
		return pos, nil
	}
	pos := NewPosition(types.ID{}, secID)
	w.positions[secID] = &pos

	actions, err := w.book.actionsOf(ctx, secID)
	if err != nil {
		return nil, fmt.Errorf("failed to list corporate actions for performance: %w", err)
	}
	if w.events[secID], err = replayEventsFor(actions, secID); err != nil {
		return nil, err
	}
	if w.splits[secID], err = splitEventsOf(actions); err != nil {
		return nil, err
	}
	return &pos, nil
}

// value is cash plus every open position priced on or before date. A
// position with no price yet is carried at its running cost basis, matching
// the live valuation's fallback.
func (w *ledgerWalker) value(date types.Date) types.Money {
	total := w.cash
	for secID, pos := range w.positions {
		if pos.Shares.IsZero() {
			continue
		}
		if p, ok := w.priceOnOrBefore(secID, date); ok {
			total = total.Add(p.Mul(pos.Shares.Decimal()))
		} else {
			total = total.Add(pos.CostBasis())
		}
	}
	return total
}

// priceOnOrBefore finds the latest stored price for the security dated on or
// before date, in the share units the walker holds at the end of that date
// (advanceTo). Split processing rewrites every stored price on or before the
// split day into post-split units (adjustPrices), while the walker's share
// count stays pre-split until the split's date — so each split dated after
// date scales the stored price back up by its ratio.
func (w *ledgerWalker) priceOnOrBefore(secID types.ID, date types.Date) (types.Money, bool) {
	hist := w.prices[secID]
	// First index whose date is after `date`; the answer is the one before it.
	i := sort.Search(len(hist), func(i int) bool { return hist[i].Date.After(date) })
	if i == 0 {
		return types.ZeroMoney, false
	}
	p := hist[i-1].Price
	for _, sp := range w.splits[secID] {
		if sp.Date.After(date) {
			p = sp.Ratio.inverse().scalePerShare(p)
		}
	}
	return p, true
}
