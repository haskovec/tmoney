package db

import "context"

// Reindex drops and recreates every secondary index in the database, rebuilding
// each ART index from the table data. It repairs a desynced index — DuckDB can
// leave a secondary index out of sync with the table on disk (a row present in
// the table whose key is missing from the index). The next UPDATE that rewrites
// such a row (DuckDB turns any UPDATE touching an indexed/FK-backed column into
// an internal DELETE+INSERT) then aborts with "Failed to delete all rows from
// index. Only deleted 0 out of 1 rows", blocking reconcile, edits, and voids of
// that row.
//
// It rebuilds ALL secondary indexes rather than one table's, because the desync
// can affect any of them — the failure that surfaced during reconcile-finish hit
// both transactions.transfer_id and reconciliation_sessions' indexes, and the one
// that blocked a scheduled post hit both of scheduled_transactions' indexes at
// once. The index set is read from duckdb_indexes() so it always matches the live
// schema, which also means a deliberately dropped index stays dropped:
// transactions(status) and reconciliation_sessions(status) from migration 030,
// and scheduled_transactions(account_id) from migration 033, are absent from the
// catalog and so are never recreated here.
//
// SCOPE LIMIT: duckdb_indexes() lists only indexes made by CREATE INDEX. On
// DuckDB 1.5.5 the ARTs backing a PRIMARY KEY, FOREIGN KEY or UNIQUE constraint
// do not appear in it at all — every row it returns has is_primary = false and a
// non-NULL sql, so the filter below excludes nothing — and no SQL reaches them
// (DROP INDEX gives a Catalog Error, ALTER TABLE ... DROP CONSTRAINT is not
// implemented). They fail identically when desynced, because the abort comes from
// generic per-index code. So a desync in a constraint-backed ART is beyond this
// repair, and the file needs a table rebuild instead — the backup/drop/recreate
// shape the migrations use. If a reindex does not clear the error, that is the
// case you are in.
//
// All statements run in one transaction, so a rebuild that fails part of the way
// loses no index: the file keeps the set that it had. Reindex returns the number
// of indexes rebuilt.
//
// The connection is then reset so a later UPDATE does not run on the connection
// that just built the indexes — the same reconnect the open path performs after
// migrations. Reindex holds the writer lock (txMu) from the start to the end of
// that reconnect, so no write of WithTx runs in between. So do not call it
// inside WithTx. The reconnect waits for the reads that are still open, so close
// them first. A cancel of ctx does not stop a rebuild that has started.
func (db *DB) Reindex(ctx context.Context) (int, error) {
	db.txMu.Lock()
	defer db.txMu.Unlock()

	if err := ctx.Err(); err != nil {
		return 0, err
	}
	ctx = context.WithoutCancel(ctx)

	var indexes []indexDef
	if err := db.withTxLocked(ctx, func(tx Queryer) error {
		var err error
		if indexes, err = listIndexes(ctx, tx); err != nil {
			return err
		}
		return rebuildIndexes(ctx, tx, indexes)
	}); err != nil {
		return 0, err
	}

	// Reset the connection so subsequent UPDATEs don't hit DuckDB's
	// "UPDATE on the connection that created the index" issue.
	if err := db.reconnect(); err != nil {
		return 0, err
	}
	return len(indexes), nil
}

// indexDef is a secondary index: its name and its CREATE INDEX statement.
type indexDef struct{ name, sql string }

// listIndexes reads every secondary index from the catalog.
func listIndexes(ctx context.Context, q Queryer) ([]indexDef, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT index_name, sql FROM duckdb_indexes()
		WHERE NOT is_primary AND sql IS NOT NULL
		ORDER BY table_name, index_name
	`)
	if err != nil {
		return nil, &DatabaseError{Op: "list indexes", Err: err}
	}
	defer func() { _ = rows.Close() }()

	var indexes []indexDef
	for rows.Next() {
		var d indexDef
		if err := rows.Scan(&d.name, &d.sql); err != nil {
			return nil, &DatabaseError{Op: "scan index", Err: err}
		}
		indexes = append(indexes, d)
	}
	if err := rows.Err(); err != nil {
		return nil, &DatabaseError{Op: "iterate indexes", Err: err}
	}
	return indexes, nil
}

// rebuildIndexes drops each index and creates it again from the table data.
func rebuildIndexes(ctx context.Context, q Queryer, indexes []indexDef) error {
	for _, d := range indexes {
		if _, err := q.ExecContext(ctx, "DROP INDEX IF EXISTS "+d.name); err != nil {
			return &DatabaseError{Op: "drop index " + d.name, Err: err}
		}
		if _, err := q.ExecContext(ctx, d.sql); err != nil {
			return &DatabaseError{Op: "create index " + d.name, Err: err}
		}
	}
	return nil
}
