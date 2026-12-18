package investment

import (
	"slices"

	"github.com/haskovec/tmoney/internal/types"
)

// Ledger order.
//
// A replay takes an account's rows oldest first: by date, and on one date the
// rows that add shares (or leave shares alone) before the rows that remove
// shares. Rows of the same kind on one date keep the order they were written
// in, which is their CreatedAt. tmoney keeps no time of day, so this is the
// rule for a date's rows.
//
// The order of entry alone was not sufficient (HIGH-14). An edit writes a new
// row, so an edit that moved a buy to the date of a sell put the buy after
// the sell. The replay then refused the edit because the sell had no shares.
// With additions first, the order of entry and of edits does not change what
// the rows of a date leave. A set of buys gives the same average cost in any
// order, a removal at average cost does not change the average, and a set of
// removals after the additions needs only their total.
//
// Every replay of the ledger uses this order: the position replay, the
// realized-gain replay, the lot backfill and the performance walk. The
// cutoff of a new row that removes shares uses it too.

// ledgerPlace is the place of a row in the ledger order. A new row has its
// place before it is written: the place of a row that removes shares sets the
// rows that it sees.
type ledgerPlace struct {
	Date      types.Date
	Removes   bool // the row removes shares, so it goes after the date's additions
	CreatedAt types.Timestamp
}

// placeOf returns the place of a row in the ledger order.
func placeOf(t *Transaction) ledgerPlace {
	return ledgerPlace{Date: t.Date, Removes: t.removesShares(), CreatedAt: t.CreatedAt}
}

// compare returns -1, 0 or +1 when p comes before, at or after q.
func (p ledgerPlace) compare(q ledgerPlace) int {
	if c := p.Date.Time().Compare(q.Date.Time()); c != 0 {
		return c
	}
	if p.Removes != q.Removes {
		if q.Removes {
			return -1
		}
		return 1
	}
	return p.CreatedAt.Time().Compare(q.CreatedAt.Time())
}

// before reports whether the row t comes before the place p.
func (p ledgerPlace) before(t *Transaction) bool {
	return placeOf(t).compare(p) < 0
}

// sortLedger puts rows in the ledger order, oldest first.
func sortLedger(txns []*Transaction) {
	slices.SortStableFunc(txns, func(a, b *Transaction) int {
		return placeOf(a).compare(placeOf(b))
	})
}

// removesShares reports whether the row takes shares out of its account: a
// sell, a fee liquidation, or the sending leg of a share transfer.
func (t *Transaction) removesShares() bool {
	switch t.Type {
	case TransactionTypeSell, TransactionTypeFeeLiquidation:
		return true
	}
	return t.IsShareTransferSource()
}

// addsShares reports whether the row puts shares into its account: a buy, a
// reinvest, an exchange row of a merger or a spin-off, or the receiving leg of
// a share transfer.
func (t *Transaction) addsShares() bool {
	switch t.Type {
	case TransactionTypeBuy, TransactionTypeReinvestDividend, TransactionTypeExchange:
		return true
	}
	return t.IsShareTransferDestination()
}
