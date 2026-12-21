-- Migration 046: Keep each amount per share at 8 decimal places (MED-20).
--
-- A price or a cost per share was DECIMAL(19, 4), so a price below one cent
-- lost its digits: a buy of 1,000,000 shares for $150 is $0.00015 a share,
-- which was stored as $0.0002, and the lot held a basis of $200. Each column
-- that keeps an amount per share is now DECIMAL(19, 8), the scale of the
-- share columns:
--
--   investment_transactions.price_per_share
--   investment_lots.cost_per_share
--   investment_transaction_lots.cost_per_share
--   investment_positions.average_cost_per_share
--   security_prices.price
--
-- The totals (total_amount, commission and each amount of the bank ledger)
-- stay DECIMAL(19, 4). DECIMAL(19, 8) keeps 11 places before the point, more
-- than any price needs.
--
-- The change is a cast to a wider scale, so each stored value stays the same.
-- This migration changes no value. A value stored before it keeps the 4
-- places that it had.
--
-- DuckDB refuses ALTER COLUMN ... TYPE on a table that has an index or that a
-- view reads, so each table is rebuilt with the backup-drop-recreate recipe
-- of migrations 034 and 042. Each CREATE below is copied from the live
-- catalog (duckdb_tables().sql) at version 045, with only the per-share type
-- changed, so no default, CHECK or FK that a later migration changed is
-- reverted. No table has an FK to a rebuilt table. TestMigration046 pins this
-- by a diff of the catalog before and after.

-- Step 1: Drop the view that reads the rebuilt tables.
DROP VIEW IF EXISTS portfolio_holdings;

-- Step 2: Back up and drop the tables.
CREATE TEMPORARY TABLE investment_transactions_backup AS SELECT * FROM investment_transactions;
DROP TABLE investment_transactions;

CREATE TEMPORARY TABLE investment_lots_backup AS SELECT * FROM investment_lots;
DROP TABLE investment_lots;

CREATE TEMPORARY TABLE investment_transaction_lots_backup AS SELECT * FROM investment_transaction_lots;
DROP TABLE investment_transaction_lots;

CREATE TEMPORARY TABLE investment_positions_backup AS SELECT * FROM investment_positions;
DROP TABLE investment_positions;

CREATE TEMPORARY TABLE security_prices_backup AS SELECT * FROM security_prices;
DROP TABLE security_prices;

-- Step 3: Re-create each table with its per-share column at 8 places, copy
-- the rows back, and re-create its indexes.

-- investment_transactions
CREATE TABLE investment_transactions (
    id UUID PRIMARY KEY DEFAULT uuidv7(),
    account_id UUID NOT NULL REFERENCES accounts(id),
    date DATE NOT NULL,
    transaction_type TEXT NOT NULL CHECK (transaction_type IN (
        'buy', 'sell', 'dividend', 'reinvest_dividend',
        'fee', 'fee_liquidation', 'deposit', 'withdrawal',
        'interest', 'transfer_shares', 'transfer_cash', 'exchange'
    )),
    security_id UUID,
    shares DECIMAL(19, 8),
    price_per_share DECIMAL(19, 8),
    total_amount DECIMAL(19, 4) NOT NULL,
    commission DECIMAL(19, 4) DEFAULT 0,
    memo TEXT,
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN (
        'pending', 'cleared', 'reconciled'
    )),
    transfer_id UUID,
    transfer_account_id UUID REFERENCES accounts(id),
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);
INSERT INTO investment_transactions SELECT * FROM investment_transactions_backup;
DROP TABLE investment_transactions_backup;
CREATE INDEX idx_inv_tx_account ON investment_transactions(account_id);
CREATE INDEX idx_inv_tx_date ON investment_transactions(date);
CREATE INDEX idx_inv_tx_security ON investment_transactions(security_id);
CREATE INDEX idx_inv_tx_transfer ON investment_transactions(transfer_id);
CREATE INDEX idx_inv_tx_type ON investment_transactions(transaction_type);

-- investment_lots
CREATE TABLE investment_lots (
    id UUID PRIMARY KEY DEFAULT uuidv7(),
    account_id UUID NOT NULL REFERENCES accounts(id),
    security_id UUID NOT NULL,
    shares DECIMAL(19, 8) NOT NULL,
    original_shares DECIMAL(19, 8) NOT NULL,
    cost_per_share DECIMAL(19, 8) NOT NULL,
    purchase_date DATE NOT NULL,
    source_transaction_id UUID NOT NULL,
    closed BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);
INSERT INTO investment_lots SELECT * FROM investment_lots_backup;
DROP TABLE investment_lots_backup;

-- investment_transaction_lots: lot_shares and cost_per_share came last, from
-- the ALTER TABLE ... ADD COLUMN of migration 041, and stay last so that
-- SELECT * lines up.
CREATE TABLE investment_transaction_lots (
    id UUID PRIMARY KEY DEFAULT uuidv7(),
    transaction_id UUID NOT NULL,
    lot_id UUID NOT NULL,
    shares DECIMAL(19, 8) NOT NULL,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    lot_shares DECIMAL(19, 8),
    cost_per_share DECIMAL(19, 8)
);
INSERT INTO investment_transaction_lots SELECT * FROM investment_transaction_lots_backup;
DROP TABLE investment_transaction_lots_backup;
CREATE INDEX idx_tx_lots_lot ON investment_transaction_lots(lot_id);
CREATE INDEX idx_tx_lots_transaction ON investment_transaction_lots(transaction_id);

-- investment_positions
CREATE TABLE investment_positions (
    id UUID PRIMARY KEY DEFAULT uuidv7(),
    account_id UUID NOT NULL REFERENCES accounts(id),
    security_id UUID NOT NULL,
    shares DECIMAL(19, 8) NOT NULL DEFAULT 0,
    average_cost_per_share DECIMAL(19, 8) NOT NULL DEFAULT 0,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (account_id, security_id)
);
INSERT INTO investment_positions SELECT * FROM investment_positions_backup;
DROP TABLE investment_positions_backup;

-- security_prices
CREATE TABLE security_prices (
    id UUID PRIMARY KEY DEFAULT uuidv7(),
    security_id UUID NOT NULL,
    date DATE NOT NULL,
    price DECIMAL(19, 8) NOT NULL CHECK (price > 0),
    source TEXT NOT NULL CHECK (source IN ('manual', 'transaction', 'import', 'api')),
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);
INSERT INTO security_prices SELECT * FROM security_prices_backup;
DROP TABLE security_prices_backup;
CREATE INDEX idx_security_prices_date ON security_prices(date);
CREATE INDEX idx_security_prices_security ON security_prices(security_id);
CREATE UNIQUE INDEX idx_security_prices_security_date ON security_prices(security_id, date);

-- Step 4: Re-create the view verbatim from 042.
CREATE VIEW portfolio_holdings AS
SELECT
    a.id AS account_id,
    a.name AS account_name,
    s.id AS security_id,
    s.ticker,
    s.name AS security_name,
    CASE
        WHEN a.track_lots THEN
            (SELECT COALESCE(SUM(l.shares), 0) FROM investment_lots l
             WHERE l.account_id = a.id AND l.security_id = s.id AND NOT l.closed)
        ELSE
            (SELECT COALESCE(p.shares, 0) FROM investment_positions p
             WHERE p.account_id = a.id AND p.security_id = s.id)
    END AS total_shares,
    CASE
        WHEN a.track_lots THEN
            (SELECT COALESCE(SUM(l.shares * l.cost_per_share), 0) FROM investment_lots l
             WHERE l.account_id = a.id AND l.security_id = s.id AND NOT l.closed)
        ELSE
            (SELECT COALESCE(p.shares * p.average_cost_per_share, 0) FROM investment_positions p
             WHERE p.account_id = a.id AND p.security_id = s.id)
    END AS total_cost_basis
FROM accounts a
CROSS JOIN securities s
WHERE a.type IN ('investment', 'hsa_investment') AND a.active = TRUE;
