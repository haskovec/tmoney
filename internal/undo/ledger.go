package undo

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
)

// ledger is each investment row of some securities, in all accounts, by its
// table and its ID. A change of one row of a security can change what each
// other row means: a sale takes from lots, an average cost is a replay of all
// the rows, and a split scales them.
type ledger map[ledgerKey]row

type ledgerKey struct{ table, id string }

// ledgerTables gives the rows of a table that belong to the securities of an
// IN list, which replaces each "$S".
var ledgerTables = map[string]string{
	"investment_transactions": `security_id IN ($S)`,
	"investment_lots":         `security_id IN ($S)`,
	"investment_positions":    `security_id IN ($S)`,
	"corporate_actions":       `security_id IN ($S) OR target_security_id IN ($S)`,
	"investment_transaction_lots": `transaction_id IN (SELECT id FROM investment_transactions WHERE security_id IN ($S))
		OR lot_id IN (SELECT id FROM investment_lots WHERE security_id IN ($S))`,
}

// ledgerWhere returns the condition for the ledger rows of the table, or false
// when it has none. The prices belong to the ledger of a split, up to its date:
// the split changed each of them, and one that is written later is in the
// units after the split.
func (r recording) ledgerWhere(table string) (string, bool) {
	if day := r.splitDate(); table == "security_prices" && day != "" {
		return `security_id IN ($S) AND date <= DATE '` + day + `'`, true
	}
	where, ok := ledgerTables[table]
	return where, ok
}

// splitDate returns the date of the split that the changes write or reverse,
// or "".
func (r recording) splitDate() string {
	for _, ch := range r.changes {
		for _, v := range []row{ch.before, ch.after} {
			switch r.value(ch.table, v, "action_type") {
			case "split", "reverse_split":
				return r.value(ch.table, v, "action_date")
			}
		}
	}
	return ""
}

// ledgerSecurities returns the securities whose ledger rows the changes add,
// change or delete.
func (r recording) ledgerSecurities() []string {
	ids := map[string]bool{}
	for _, ch := range r.changes {
		if _, ok := ledgerTables[ch.table.name]; !ok {
			continue
		}
		for _, v := range []row{ch.before, ch.after} {
			for _, name := range []string{"security_id", "target_security_id"} {
				if id := r.value(ch.table, v, name); id != "" {
					ids[id] = true
				}
			}
		}
	}
	return slices.Sorted(maps.Keys(ids))
}

// recordLedger keeps the ledger as it is after the changes, and works out how
// it was before them.
func (r *recording) recordLedger(ctx context.Context, tx db.Queryer) error {
	after, err := r.readLedger(ctx, tx)
	if err != nil {
		return err
	}
	r.after, r.before = after, maps.Clone(after)
	securities := r.ledgerSecurities()
	for _, ch := range r.changes {
		if _, ok := r.ledgerWhere(ch.table.name); !ok || len(securities) == 0 {
			continue
		}
		key := ledgerKey{ch.table.name, ch.id}
		delete(r.before, key)
		if ch.before != nil {
			r.before[key] = ch.before
		}
	}
	r.closed, err = r.closedAccounts(ctx, tx)
	return err
}

func (r recording) readLedger(ctx context.Context, tx db.Queryer) (ledger, error) {
	out := ledger{}
	securities := r.ledgerSecurities()
	if len(securities) == 0 {
		return out, nil
	}
	// The IDs come from UUID columns of this file, so they are safe in the
	// text of the query.
	list := `CAST('` + strings.Join(securities, `' AS UUID), CAST('`) + `' AS UUID)`
	for _, t := range recordedTables {
		where, ok := r.ledgerWhere(t.name)
		if !ok {
			continue
		}
		rows, err := r.query(ctx, tx, t, t.name+` WHERE `+strings.ReplaceAll(where, "$S", list))
		if err != nil {
			return nil, err
		}
		for _, v := range rows {
			out[ledgerKey{t.name, r.value(t, v, "id")}] = v
		}
	}
	return out, nil
}

// ledgerIsBefore reports whether the ledger on file is the one before the
// changes.
func (r recording) ledgerIsBefore(ctx context.Context, tx db.Queryer) (bool, error) {
	now, err := r.readLedger(ctx, tx)
	if err != nil {
		return false, err
	}
	if len(now) != len(r.before) {
		return false, nil
	}
	for _, t := range recordedTables {
		for key, v := range r.before {
			if key.table == t.name && !r.same(t, now[key], v) {
				return false, nil
			}
		}
	}
	return true, nil
}

// sidePrice reports whether ch is the price that a trade or a spin-off stored
// with its own rows. A price of a later write, such as a refresh, is newer than
// the one of the trade, so undo and redo keep it and go on. The prices of a
// split do not come so far: they are in its ledger, which refuses the change.
func (r recording) sidePrice(ch rowChange) bool {
	return ch.table.name == "security_prices" && len(r.ledgerSecurities()) > 0
}

// checkAccountsOpen refuses a change of the rows of an account that was closed
// after the action: a closed account does not change. The undo of the close
// opens it again.
func (r recording) checkAccountsOpen(ctx context.Context, tx db.Queryer) error {
	closed, err := r.closedAccounts(ctx, tx)
	if err != nil {
		return err
	}
	for _, id := range slices.Sorted(maps.Keys(closed)) {
		if !r.closed[id] {
			return &account.AccountClosedError{ID: id}
		}
	}
	return nil
}

// closedAccounts returns the closed accounts among those of the changed rows.
func (r recording) closedAccounts(ctx context.Context, tx db.Queryer) (map[string]bool, error) {
	ids := map[string]bool{}
	for _, ch := range r.changes {
		for _, v := range []row{ch.before, ch.after} {
			for _, name := range []string{"account_id", "transfer_account_id"} {
				if id := r.value(ch.table, v, name); id != "" {
					ids[id] = true
				}
			}
		}
	}
	for id := range ids {
		closed, err := exists(ctx, tx, `SELECT 1 FROM accounts WHERE id = CAST(? AS UUID) AND NOT active`, id)
		if err != nil {
			return nil, err
		}
		if !closed {
			delete(ids, id)
		}
	}
	return ids, nil
}
