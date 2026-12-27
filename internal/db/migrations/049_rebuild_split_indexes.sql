-- Migration 049: Make three split indexes again, and drop the three indexes of
-- corporate_actions.
--
-- DuckDB before 2.0.1 could lose index keys: after a process stopped without a
-- clean close, the next open put the rows of the WAL back into the table but
-- not into a secondary index (duckdb/duckdb#26106). A file with this damage
-- keeps it. Migrations 039 to 046, which ran on DuckDB 2.0.1 or later, made all
-- other secondary indexes again; these six are older.
--
-- Since ARCH-02 a lookup compares the id column itself, so it reads through the
-- index. Before, it compared a cast of the column and scanned the table. So a
-- key that the index lost now hides the row from the lookup, with no error: a
-- transaction would show without some of its splits.
--
-- The three split indexes serve such lookups. CREATE INDEX reads the table, so
-- the new index has a key for every row.
--
-- No query reads through the corporate_actions indexes: the lookups by security
-- compare two columns at a time (security_id and target_security_id), which
-- scans the table, and nothing filters on action_date. The table is small. But
-- a damaged index still aborts a write that touches its row, so the three cost
-- only risk, and they go as in migrations 030 and 033.
--
-- IF EXISTS on every drop: a file that already lost an index must still open.
-- No row changes.

DROP INDEX IF EXISTS idx_splits_transaction;
CREATE INDEX idx_splits_transaction ON transaction_splits(transaction_id);

DROP INDEX IF EXISTS idx_splits_transfer;
CREATE INDEX idx_splits_transfer ON transaction_splits(transfer_id);

DROP INDEX IF EXISTS idx_scheduled_split_items_parent;
CREATE INDEX idx_scheduled_split_items_parent
    ON scheduled_split_items(scheduled_transaction_id);

DROP INDEX IF EXISTS idx_corporate_actions_date;
DROP INDEX IF EXISTS idx_corporate_actions_security;
DROP INDEX IF EXISTS idx_corporate_actions_target;
