-- Migration 041: Give each lot junction its own cost basis and its share count
-- in the units of its lot.
--
-- CRIT-08 in specs/code-review-2026-11.md. A row of investment_transaction_lots
-- records the shares that a sell, a fee liquidation or a share transfer took
-- from one lot. Before 041 it kept only those shares, in the units of the
-- transaction, and the realized gain of a lot-tracked account used the lot's
-- cost_per_share of today. A split and a spin-off change the cost_per_share of
-- each open lot in place: a split also scales its shares and original_shares.
-- So a sell made before the action got its gain against the cost after it (a
-- 2:1 split doubled the gain of an earlier sell), and the lot no longer had
-- shares = original_shares - SUM(junction shares), because the junctions of the
-- earlier sells stayed in pre-split units. Deleting such a sell gave back
-- pre-split shares to a post-split lot.
--
-- Two columns, which the service now writes on each new junction:
--
--   cost_per_share  The cost per share of the lot when the transaction took
--                   the shares, in the units of the transaction. No later
--                   corporate action changes it.
--   lot_shares      The shares the transaction took, in the units of the lot
--                   now. A split that scales the lot scales it too.
--
-- shares stays in the units of the transaction, so the junctions of one
-- transaction still add up to its shares, and its gain is
-- (price_per_share - cost_per_share) x shares.
--
-- The backfill finds the actions that changed each lot after the junction was
-- written, in the order the engine ran them (created_at). The engine changed
-- the lots that were open when it ran: a closed lot is taken to have been
-- closed at the last junction on it. A split changed only the lots bought on or
-- before its date. For each junction, lot_shares is shares times the ratio of
-- each such split, and cost_per_share is the lot's cost_per_share times the
-- ratio of each such split, divided by the parent fraction of each such
-- spin-off, rounded to the 4 places that the column keeps. The engine rounded
-- the lot's cost after each action, so a recovered cost can be off by a unit in
-- the 4th place. A junction whose lot is gone keeps a NULL cost_per_share; the
-- service then uses the lot's cost, as before.
--
-- DuckDB does not add a column with a constraint, so both columns are nullable;
-- the repository reads lot_shares as COALESCE(lot_shares, shares). Neither
-- column has an index, so the UPDATEs change the rows in place and do not check
-- the FK from investment_transaction_lots to investment_transactions(id).

ALTER TABLE investment_transaction_lots ADD COLUMN lot_shares DECIMAL(19, 8);
ALTER TABLE investment_transaction_lots ADD COLUMN cost_per_share DECIMAL(19, 4);

CREATE TEMPORARY TABLE crit08_last_taken AS
SELECT lot_id, max(created_at) AS last_taken
FROM investment_transaction_lots
GROUP BY lot_id;

CREATE TEMPORARY TABLE crit08_action AS
SELECT
    id,
    security_id,
    action_type,
    action_date,
    created_at,
    CASE WHEN action_type IN ('split', 'reverse_split')
         THEN CAST(json_extract(parameters, '$.numerator') AS DOUBLE)
            / CAST(json_extract(parameters, '$.denominator') AS DOUBLE)
         ELSE 1.0 END AS share_ratio,
    CASE WHEN action_type IN ('split', 'reverse_split')
         THEN CAST(json_extract(parameters, '$.numerator') AS DOUBLE)
            / CAST(json_extract(parameters, '$.denominator') AS DOUBLE)
         ELSE 100.0 / CAST(json_extract(parameters, '$.parent_allocation_pct') AS DOUBLE) END AS cost_ratio
FROM corporate_actions
WHERE (action_type IN ('split', 'reverse_split')
       AND CAST(json_extract(parameters, '$.numerator') AS DOUBLE) > 0
       AND CAST(json_extract(parameters, '$.denominator') AS DOUBLE) > 0)
   OR (action_type = 'spin_off'
       AND CAST(json_extract(parameters, '$.parent_allocation_pct') AS DOUBLE) > 0);

CREATE TEMPORARY TABLE crit08_factor AS
SELECT
    j.id,
    product(a.share_ratio) AS share_ratio,
    product(a.cost_ratio) AS cost_ratio
FROM investment_transaction_lots j
JOIN investment_lots l ON l.id = j.lot_id
JOIN crit08_last_taken t ON t.lot_id = j.lot_id
JOIN crit08_action a ON a.security_id = l.security_id
WHERE a.created_at > j.created_at
  AND (NOT l.closed OR t.last_taken > a.created_at)
  AND (a.action_type = 'spin_off' OR a.action_date >= l.purchase_date)
GROUP BY j.id;

UPDATE investment_transaction_lots
SET lot_shares = CAST(round(src.shares * CAST(src.share_ratio AS DECIMAL(18, 12)), 8) AS DECIMAL(19, 8)),
    cost_per_share = CAST(round(src.lot_cost * CAST(src.cost_ratio AS DECIMAL(18, 12)), 4) AS DECIMAL(19, 4))
FROM (
    SELECT
        j.id,
        j.shares,
        l.cost_per_share AS lot_cost,
        COALESCE(f.share_ratio, 1.0) AS share_ratio,
        COALESCE(f.cost_ratio, 1.0) AS cost_ratio
    FROM investment_transaction_lots j
    JOIN investment_lots l ON l.id = j.lot_id
    LEFT JOIN crit08_factor f ON f.id = j.id
) AS src
WHERE investment_transaction_lots.id = src.id;

UPDATE investment_transaction_lots
SET lot_shares = shares
WHERE lot_shares IS NULL;

DROP TABLE crit08_factor;
DROP TABLE crit08_action;
DROP TABLE crit08_last_taken;
