# Database Specification

## Overview

TMoney uses DuckDB as its embedded database. Each "money file" is a self-contained DuckDB database file with a `.tdb` extension.

## File Format

| Property | Value |
|----------|-------|
| Extension | `.tdb` |
| Format | DuckDB database file |
| Default Location | `~/Documents/TMoney/` |
| Encoding | UTF-8 for text |

### Default Location (OS-Agnostic)

| OS | Path |
|----|------|
| macOS | `~/Documents/TMoney/` |
| Linux | `~/Documents/TMoney/` |
| Windows | `%USERPROFILE%\Documents\TMoney\` |

The application creates this directory if it doesn't exist.

## Metadata Table

Every TMoney database has a `_metadata` table to identify and version the file.

```sql
CREATE TABLE _metadata (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

-- Required entries:
INSERT INTO _metadata VALUES ('app_identifier', 'tmoney');
INSERT INTO _metadata VALUES ('schema_version', '1');
INSERT INTO _metadata VALUES ('created_at', '2024-01-15T10:30:00Z');
INSERT INTO _metadata VALUES ('default_currency', 'USD');
```

### Metadata Keys

| Key | Description | Example |
|-----|-------------|---------|
| `app_identifier` | Always "tmoney" | `tmoney` |
| `schema_version` | Database schema version | `1` |
| `created_at` | When file was created | ISO 8601 timestamp |
| `default_currency` | Default currency for new accounts | `USD` |
| `last_opened` | Last time file was opened | ISO 8601 timestamp |

## Schema Version Management

### Version Check on Open

```
1. Open database file
2. Check _metadata table exists
3. Verify app_identifier = 'tmoney'
4. Read schema_version
5. If version < current_app_version:
   - Run migrations
   - Update schema_version
6. If version > current_app_version:
   - Error: "File was created with newer version"
```

### Migration Strategy

Migrations are sequential SQL scripts:
- `001_initial.sql`
- `002_add_feature_x.sql`
- `003_fix_column_type.sql`

Each migration:
1. Runs in a transaction
2. Updates schema_version on success
3. Rolls back on failure

## Schema Definition

### accounts

```sql
CREATE TABLE accounts (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name TEXT NOT NULL UNIQUE,
    type TEXT NOT NULL CHECK (type IN (
        'checking', 'savings', 'credit_card',
        'investment', 'cash', 'loan', 'asset'
    )),
    currency TEXT NOT NULL DEFAULT 'USD',
    institution TEXT,
    account_number TEXT,
    opening_balance DECIMAL(19, 4) NOT NULL DEFAULT 0,
    opening_date DATE NOT NULL,
    credit_limit DECIMAL(19, 4),
    interest_rate DECIMAL(7, 4),  -- percentage points: 12.5 = 12.5% APR
    notes TEXT,
    active BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX idx_accounts_type ON accounts(type);
CREATE INDEX idx_accounts_active ON accounts(active);
```

### categories

```sql
CREATE TABLE categories (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name TEXT NOT NULL,
    parent_id UUID REFERENCES categories(id),
    type TEXT NOT NULL CHECK (type IN ('income', 'expense')),
    system_category BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (name, parent_id)
);

CREATE INDEX idx_categories_parent ON categories(parent_id);
CREATE INDEX idx_categories_type ON categories(type);
```

### payees

```sql
CREATE TABLE payees (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name TEXT NOT NULL UNIQUE,
    default_category_id UUID REFERENCES categories(id),
    notes TEXT,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX idx_payees_name ON payees(name);
```

### payee_aliases

```sql
CREATE TABLE payee_aliases (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    payee_id UUID NOT NULL,  -- no FK by design (see migration 039)
    pattern TEXT NOT NULL,
    match_type TEXT NOT NULL CHECK (match_type IN (
        'exact', 'contains', 'starts_with', 'regex'
    )),
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX idx_payee_aliases_payee ON payee_aliases(payee_id);
CREATE INDEX idx_payee_aliases_pattern ON payee_aliases(pattern);
```

> Migration `039` dropped the `payee_id` FK. DuckDB refuses to delete a payee
> in the same transaction that deleted its aliases, so with the FK a payee and
> its aliases could not be deleted atomically. `payee.Service.AddAlias` checks,
> in the transaction of the insert, that the payee exists and that no alias has
> the same match type and pattern. No command deletes a payee.

### transactions

```sql
CREATE TABLE transactions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id UUID NOT NULL REFERENCES accounts(id),
    date DATE NOT NULL,
    amount DECIMAL(19, 4) NOT NULL,
    payee_id UUID REFERENCES payees(id),
    category_id UUID REFERENCES categories(id),
    memo TEXT,
    check_number TEXT,
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN (
        'pending', 'cleared', 'reconciled'
    )),
    transfer_id UUID,
    transfer_account_id UUID REFERENCES accounts(id),
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX idx_transactions_account ON transactions(account_id);
CREATE INDEX idx_transactions_date ON transactions(date);
CREATE INDEX idx_transactions_payee ON transactions(payee_id);
CREATE INDEX idx_transactions_category ON transactions(category_id);
CREATE INDEX idx_transactions_transfer ON transactions(transfer_id);
CREATE INDEX idx_transactions_status ON transactions(status);
```

### transaction_splits

```sql
CREATE TABLE transaction_splits (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    transaction_id UUID NOT NULL REFERENCES transactions(id) ON DELETE CASCADE,
    category_id UUID NOT NULL REFERENCES categories(id),
    amount DECIMAL(19, 4) NOT NULL,
    memo TEXT,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX idx_splits_transaction ON transaction_splits(transaction_id);
CREATE INDEX idx_splits_transfer ON transaction_splits(transfer_id);
```

> **Note — stale DDL (pre-`014`).** The definition above predates the
> transfer-line and category changes; the live schema has since added
> `transfer_account_id` / `transfer_id` columns and evolved the constraints.
> As of migration `029` the table carries a *relaxed* check —
> `CHECK (category_id IS NOT NULL OR transfer_account_id IS NOT NULL)` plus the
> pairing check `CHECK ((transfer_account_id IS NULL) = (transfer_id IS NULL))`
> — which permits a "categorized transfer" split row with both `category_id`
> and `transfer_account_id` set. See the numbered migration files (through
> `029_transfer_categories.sql`) for the authoritative current shape, and
> [`specs/transfer-categories.md`](transfer-categories.md) for the rationale.

### investment_lots

```sql
CREATE TABLE investment_lots (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id UUID NOT NULL REFERENCES accounts(id),
    symbol TEXT NOT NULL,
    name TEXT NOT NULL,
    quantity DECIMAL(19, 8) NOT NULL,
    purchase_price DECIMAL(19, 4) NOT NULL,
    purchase_date DATE NOT NULL,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX idx_lots_account ON investment_lots(account_id);
CREATE INDEX idx_lots_symbol ON investment_lots(symbol);
```

### scheduled_transactions

```sql
CREATE TABLE scheduled_transactions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id UUID NOT NULL REFERENCES accounts(id),
    payee_id UUID REFERENCES payees(id),
    category_id UUID REFERENCES categories(id),
    amount DECIMAL(19, 4),
    memo TEXT,
    frequency TEXT NOT NULL CHECK (frequency IN (
        'daily', 'weekly', 'fortnightly', 'semimonthly',
        'monthly', 'quarterly', 'yearly'
    )),
    interval INTEGER NOT NULL DEFAULT 1,
    start_date DATE NOT NULL,
    end_date DATE,
    occurrences INTEGER,
    day_of_month INTEGER CHECK (day_of_month BETWEEN -1 AND 31),
    secondary_day_of_month INTEGER CHECK (secondary_day_of_month BETWEEN -1 AND 31),
    next_date DATE NOT NULL,
    occurrences_remaining INTEGER,
    amount_estimate_count INTEGER,
    auto_post BOOLEAN NOT NULL DEFAULT FALSE,
    post_lead_days INTEGER NOT NULL DEFAULT 0,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    transfer_account_id UUID  -- no FK/index by design (see migration 022)
);

-- idx_scheduled_account was dropped by migration 033: the table is small, and
-- the two queries on that column did not use the index.
CREATE INDEX idx_scheduled_next_date ON scheduled_transactions(next_date);
```

## Decimal Precision

All monetary values use `DECIMAL(19, 4)`:
- 19 total digits
- 4 decimal places
- Supports values up to 999,999,999,999,999.9999

Investment quantities use `DECIMAL(19, 8)` for fractional shares.

An amount per share uses `DECIMAL(19, 8)`, the scale of the shares, since
migration 046 (MED-20): `investment_transactions.price_per_share`,
`investment_lots.cost_per_share`, `investment_transaction_lots.cost_per_share`,
`investment_positions.average_cost_per_share` and `security_prices.price`. At 4
places a price below one cent lost its digits: a buy of 1,000,000 shares for
$150 ($0.00015 a share) kept $0.0002 a share, a basis of $200. A value stored
before migration 046 keeps the 4 places that it had. In Go the scale is
`types.PerSharePlaces`.

## UUID Generation

DuckDB supports UUID generation via `gen_random_uuid()`.

## Timestamps

All timestamps stored in UTC as `TIMESTAMP` type.
- `created_at`: Set on insert, never modified
- `updated_at`: Updated on every modification

## Views

### account_balances

```sql
CREATE VIEW account_balances AS
SELECT
    a.id,
    a.name,
    a.type,
    a.opening_balance,
    a.opening_balance + COALESCE(SUM(t.amount), 0) AS current_balance,
    a.opening_balance + COALESCE(
        SUM(CASE WHEN t.status IN ('cleared', 'reconciled')
            THEN t.amount ELSE 0 END), 0
    ) AS cleared_balance
FROM accounts a
LEFT JOIN transactions t ON t.account_id = a.id
GROUP BY a.id, a.name, a.type, a.opening_balance;
```

## Backup and Recovery

### Backup Strategy

1. DuckDB file can be copied while closed
2. Export to SQL dump: `EXPORT DATABASE 'backup_folder'`
3. Future: Built-in backup command

### Recovery

1. Copy backup file over corrupted file
2. Import from SQL dump
3. DuckDB has built-in crash recovery

### The file gate

DuckDB's lock on the file is down whenever tmoney has the file closed. Each
tmoney therefore takes the "gate" of the file (`internal/filegate`): an
exclusive lock (`flock` on macOS and Linux, `LockFileEx` on Windows) on an
empty file beside the database, `.<name>.tmoney-lock`. The gate file is never
written or deleted. A tmoney holds the gate only while it changes the state of
the file:

- during an open (`db.Open`, `db.OpenWaiting`, `db.Create`): the open, the
  checks, the migrations and the reconnect after them;
- across each close and reopen (`WithFileClosed`, the reconnect of a heal),
  and from before the last close to the end of the auto-backup of a quit or
  of a file that the TUI left (`CloseAndSettleWith`);
- during `db backup` and `db restore` (`db.HoldGate`).

So "gate busy" means "another tmoney changes the state of the file: wait", and
"gate free, DuckDB's lock held" means "another tmoney runs on the file: fail
at once". An open waits up to 10 seconds (`db.GateWait`) for the gate, and then
fails with `<name> is busy: another tmoney is closing it, or is making or
restoring a backup of it. Try again in a moment`. In one process the gate
counts its holders, so a second hold never waits.

The wait can be long, and the file can change in that time. So the open and
`db.Create` check the file again when they hold the gate. An open of a file
that went during the wait (moved, or deleted by a `Create` of another tmoney
that failed) is `file not found`: DuckDB would make a new, empty database at
the path. A `Create` that finds a file that another tmoney made during the
wait is `file already exists`: it would otherwise fail on the tables of that
file and delete it.

Because the gate file stays, an open takes the gate only for a path that can be
a database: a regular file whose header has DuckDB's magic bytes (`DUCK` at
offset 8), or that is too short to tell (DuckDB can be making it). A folder, a
FIFO or a device, or a file such as a CSV file, gets no gate file; DuckDB
refuses it. `db backup` and `db restore` take the gate of any path that
exists, because a restore makes it a database.

The lock is not on the database file itself: the close of any descriptor of a
file drops the process's `fcntl` locks on it, on macOS a `flock` on the file
conflicts with the process's own DuckDB, a restore renames a new file over it,
and on Linux a `flock` does not stop DuckDB. Where the gate file cannot be
made or locked (a folder that the user cannot write, a file system with no such
locks), the gate does nothing, and only DuckDB's lock applies. Other DuckDB
clients and older tmoney versions do not take the gate.

### Index Repair (`db reindex`)

DuckDB can leave a secondary ART index desynced from its table on disk — a row
is present in the table but its key is missing from the index. Because DuckDB
turns an UPDATE that touches an indexed or FK-backed column into an internal
DELETE+INSERT, the next UPDATE that rewrites the affected row aborts with:

```
FATAL Error: Invalid Input Error: Failed to delete all rows from index.
Only deleted 0 out of 1 rows.
```

Older DuckDB versions made this state on their own: a tmoney process that died
without a clean `Close()` (a crash, an OOM kill, a closed terminal) left its rows
in the WAL, and the replay at the next open restored the row to the table but not
its key to the index. DuckDB 2.0.1 replays the WAL with a correct index, but a
file that an older version damaged stays damaged. `internal/db/desync_test.go`
makes the same state in the file itself: it changes the key of one row in the
stored index block, and the `UPDATE` then fails with the error above. Those tests
fail, and do not skip, when the fault cannot be made.

A damaged index also hides its row from a read. A lookup such as
`transaction_id = CAST(? AS UUID)` reads through the index, so it does not find
a row whose key is missing, and gives no error. Migration 049 therefore makes
the three split indexes again (`idx_splits_transaction`, `idx_splits_transfer`
and `idx_scheduled_split_items_parent`): the migrations that ran on DuckDB 2.0.1
had made every other secondary index again, but not these. An upgrade to version
49 repairs them with no `db reindex`. `internal/db/migration_049_test.go` damages
each one in a file of version 48 and pins the repair.

The abort lands on **commit**, not on the statement: DuckDB defers the index
erase of an already-stored row to commit time, so the `UPDATE` reports success
and a correct `RowsAffected`, and only `tx.Commit()` fails. That is why the
user-visible text starts `database error during commit transaction`, from
`db.WithTx`.

`tmoney db reindex` repairs it. It reads every secondary index from
`duckdb_indexes()` and, for each, runs `DROP INDEX` followed by the stored
`CREATE INDEX`, rebuilding the ART from the table data. It changes no financial
data. All statements run in **one transaction**, so a rebuild that fails keeps
every index, and `db.Reindex()` reconnects afterward so a later `UPDATE` does not
run on the connection that just built the indexes. It holds the writer lock until
that reconnect ends. Close the TUI first: the repair opens the file itself, and DuckDB's
per-process file lock refuses it while tmoney holds the file.

**Scope limit.** `duckdb_indexes()` lists only indexes created by `CREATE INDEX`.
On DuckDB 1.5.5 the ARTs backing a `PRIMARY KEY`, `FOREIGN KEY` or `UNIQUE`
constraint are absent from it entirely, and no SQL reaches them. A desync in one
of those fails the same way but is beyond `db reindex`; that file needs a
backup/drop/recreate table rebuild. If a reindex does not clear the error, that
is the case you are in.

**A fatal error invalidates the whole instance,** not just the failed statement.
Every later query then reports `database has been invalidated ... must be
restarted`. `db.WithTx` handles that itself: on a failure reported by begin,
rollback or commit it calls `healAfterFatal`, which probes the handle with a real
query and reconnects when the probe fails. The probe must be a real query —
`sql.DB.Ping()` returns nil against a poisoned handle and cannot be used to
detect this.

The coverage is exactly the writes that go through `WithTx`. An autocommit
statement issued straight through `q()` / `Conn()` — `scheduled.Repository.
HealNextDates` is the one such write on a desync-prone table — bypasses the heal,
so a fatal there still leaves the session needing a restart.

Two properties of the heal matter more than they look:

- It **does not hold `connMu` across the reopen.** `duckdb.NewConnector`
  (called by `openPoolAt`) opens the file, and DuckDB blocks there on its
  instance lock until every connection to the old instance is released — which
  lasts as long as a reader holds an open `*sql.Rows`. Holding the lock across
  that parked every reader too, hanging the app; an app that hangs is a worse
  failure than the one being repaired.
- The inline wait is **bounded** (`healReconnectTimeout`), and a timed-out
  attempt keeps running in the background so it can still publish the new pool
  once the reader lets go. On a failed reopen the previous pool stays published,
  closed, so callers get `sql: database is closed` rather than a nil `*sql.DB`
  they would dereference into a panic.

**The pool opens through a connector wrapper** (`internal/db/connector.go`).
`database/sql` calls `Connector.Connect` with no lock, and `sql.DB.Close` does
not wait for it before it calls `Connector.Close`. duckdb-go guards neither, so
a query that opened a new connection while a backup, restore, heal or quit
closed the pool crashed the process with `SIGSEGV` in `duckdb_connect`
(reported upstream as duckdb/duckdb-go#219). The wrapper's `Close` takes a
write lock and its `Connect` a read lock, so `Close` waits for a `Connect` in
flight, and a later `Connect` fails as `sql: database is closed`. Remove the
wrapper when duckdb-go guards its own connector.

### Avoiding the rewrite in the first place

A low-value secondary index is worth dropping, because each one is another ART
that can desync and block a write:

- Migration 021 drops the `accounts` name/type/active indexes, so renaming an
  account with transactions no longer trips FK enforcement.
- Migration 030 drops `transactions(status)` and
  `reconciliation_sessions(status)`, so reconcile-finish, the cleared/uncleared
  toggle and un-reconcile update `status` (and `updated_at`/`completed_at`)
  **in place** — no rewrite, no index maintenance — via
  `transaction.Repository.UpdateStatus` and `reconciliation.Repository.UpdateStatus`.
- Migration 033 drops `scheduled_transactions(account_id)`. Both queries on that
  column compared `CAST(account_id AS VARCHAR)` then, which hides the column from
  the index, so it was never reachable and cost only risk. The queries compare
  the column itself now (ARCH-02), but the table is small and does not need it.
- Migration 037 rebuilds `securities` (to add `mid_cap_stock` and remove
  `index`) and does not create its five secondary indexes again. The table is
  small, none of the indexes was UNIQUE, and the asset allocation report
  updates `asset_class` often, so an index on it was only risk.
- Migration 049 drops the three indexes of `corporate_actions` (date, security
  and target). The queries by security compare two columns at a time, which scans
  the table, nothing filters on `action_date`, and the table is small.

Narrowing an `UPDATE` only helps when the narrowed set excludes every indexed
column. It does not help `scheduled_transactions`, because the advance writes
`next_date` and `idx_scheduled_next_date` covers exactly that column. That index
is kept anyway: `ListDue` and `ListUpcoming` (both `next_date <= ?`) filter the
bare column, so unlike `account_id` it is at least reachable. (`ListAutoPostDue`
wraps it in arithmetic —
`next_date - INTERVAL (post_lead_days) DAY <= ?` — so that one scans regardless.)
Header/amount/transfer edits and voids still rewrite the row, so those are what
need `db reindex` after a desync.

## Performance Considerations

1. Indexes on frequently queried columns
2. Views for common calculations
3. DuckDB is columnar - good for analytics
4. Consider VACUUM periodically for large files

**Compare the id column, not a cast of it.** Write `id = CAST(? AS UUID)`, not
`CAST(id AS VARCHAR) = ?`: a cast of the column hides it from the index and
turns each id of the table into text. The value must be a UUID, or the query
fails with a conversion error, so pass the `String()` of a `types.ID`.

**An index is slow for many rows.** DuckDB fetches the rows of an index scan one
by one, for up to 2048 rows by default. For all rows of an account that was
about four times slower than a scan of the table. So `openPoolAt` sets
`index_scan_max_count` to 128: a lookup that matches more rows scans the table.
`internal/db/uuid_lookup_test.go` pins both plans, and pins that a lookup
through an index sees what its own transaction wrote.

## File Validation

On open, validate:
1. File exists and is readable
2. Is a valid DuckDB file
3. Contains `_metadata` table
4. `app_identifier` = "tmoney"
5. `schema_version` is compatible

Error messages:
- "File not found"
- "Not a valid TMoney file"
- "File was created with a newer version of TMoney"
- "File appears to be corrupted"
