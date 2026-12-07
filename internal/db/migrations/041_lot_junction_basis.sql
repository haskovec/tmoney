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
-- only the lots that were open when it ran, and a split changed only the lots
-- bought on or before its date. For each junction, lot_shares is shares times
-- the ratio of each such split, and cost_per_share is the lot's cost_per_share
-- times the ratio of each such split, divided by the parent fraction of each
-- such spin-off, rounded to the 4 places that the column keeps. The engine
-- rounded the lot's cost after each action, so a recovered cost can be off by a
-- unit in the 4th place. A junction whose lot is gone keeps a NULL
-- cost_per_share; the service then uses the lot's cost, as before.
--
-- The data does not keep when a lot was open. The first estimate is that a lot
-- that is open now was open at each action, and that a closed lot closed at the
-- last junction on it. That is wrong for a lot that closed and then opened
-- again when its last sale was deleted: the splits between the two did not
-- scale it. The splits must give shares = original_shares - SUM(lot_shares),
-- so for each lot the backfill tries each set of its splits that ran after its
-- first junction (at most 2^12 sets). Two sets can agree with this equation
-- and scale different junctions (one share sold before a 3:1 split and one
-- before a later 2:1 split give 3 + 1 = 2 + 2), so a second test uses the
-- lot's source transaction: a split does not change a transaction, so when
-- that transaction made only this lot, original_shares over its shares is the
-- product of all the splits that scaled the lot. `investment buy
-- --catch-up-splits` and `investment split-lot` can also have scaled a new lot
-- by splits already recorded when it was made (purchase date on or before the
-- split's date), and nothing keeps that. So a set passes the second test when
-- its product, times that of some (or none) of those recorded splits, gives
-- the ratio; when two sets pass, the data cannot tell them apart. The backfill
-- uses the set that agrees with the equation, then passes the second test,
-- then is nearest to the first estimate, then has the later splits. When no set agrees with the
-- equation (a sale deleted before 041 gave back shares in the wrong units), it
-- uses the first estimate. A spin-off does not change the shares, so neither
-- test can show it; the first estimate stays for spin-offs.

-- DuckDB does not add a column with a constraint, so both columns are nullable;
-- the repository reads lot_shares as COALESCE(lot_shares, shares). Neither
-- column has an index, so the UPDATEs change the rows in place and do not check
-- the FK from investment_transaction_lots to investment_transactions(id).

ALTER TABLE investment_transaction_lots ADD COLUMN lot_shares DECIMAL(19, 8);
ALTER TABLE investment_transaction_lots ADD COLUMN cost_per_share DECIMAL(19, 4);

-- The lots that have junctions.
CREATE TEMPORARY TABLE crit08_lot AS
SELECT
    l.id AS lot_id,
    l.security_id,
    l.purchase_date,
    l.closed,
    l.shares,
    l.original_shares,
    l.created_at,
    min(j.created_at) AS first_taken,
    max(j.created_at) AS last_taken,
    count(*) AS junctions
FROM investment_lots l
JOIN investment_transaction_lots j ON j.lot_id = l.id
GROUP BY l.id, l.security_id, l.purchase_date, l.closed, l.shares, l.original_shares, l.created_at;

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
         THEN 1.0
         ELSE 100.0 / CAST(json_extract(parameters, '$.parent_allocation_pct') AS DOUBLE) END AS spin_ratio
FROM corporate_actions
WHERE (action_type IN ('split', 'reverse_split')
       AND CAST(json_extract(parameters, '$.numerator') AS DOUBLE) > 0
       AND CAST(json_extract(parameters, '$.denominator') AS DOUBLE) > 0)
   OR (action_type = 'spin_off'
       AND CAST(json_extract(parameters, '$.parent_allocation_pct') AS DOUBLE) > 0);

-- The splits that can have scaled a junction of each lot, numbered from 0 in
-- the order the engine ran them. assumed is the first estimate.
CREATE TEMPORARY TABLE crit08_split AS
SELECT
    lt.lot_id,
    a.created_at,
    a.share_ratio,
    row_number() OVER (PARTITION BY lt.lot_id ORDER BY a.created_at, a.id) - 1 AS bit,
    (NOT lt.closed OR lt.last_taken > a.created_at) AS assumed
FROM crit08_lot lt
JOIN crit08_action a ON a.security_id = lt.security_id
WHERE a.action_type IN ('split', 'reverse_split')
  AND a.created_at > lt.first_taken
  AND a.action_date >= lt.purchase_date;

-- The product of all the splits that scaled each lot, where the data keeps it:
-- original_shares over the shares of the lot's source transaction, when that
-- transaction made only this lot.
CREATE TEMPORARY TABLE crit08_origin AS
SELECT lt.lot_id, CAST(lt.original_shares AS DOUBLE) / CAST(src.shares AS DOUBLE) AS ratio
FROM crit08_lot lt
JOIN investment_lots l ON l.id = lt.lot_id
JOIN investment_transactions src ON src.id = l.source_transaction_id
WHERE src.security_id = lt.security_id
  AND src.shares > 0
  AND (SELECT count(*) FROM investment_lots o WHERE o.source_transaction_id = l.source_transaction_id) = 1;

-- The splits already recorded when each lot was made that apply to it.
-- CatchUpSplitsForLot and SplitLot can have scaled the lot by some of them
-- before its first junction, and nothing records which.
CREATE TEMPORARY TABLE crit08_catchup AS
SELECT
    lt.lot_id,
    a.share_ratio,
    row_number() OVER (PARTITION BY lt.lot_id ORDER BY a.created_at, a.id) - 1 AS bit
FROM crit08_lot lt
JOIN crit08_action a ON a.security_id = lt.security_id
WHERE a.action_type IN ('split', 'reverse_split')
  AND a.created_at <= lt.created_at
  AND a.action_date >= lt.purchase_date;

-- Each factor a catch-up can have scaled each lot by: the product of each set
-- of those splits, 1 for none. A lot with more than 6 such splits has no row,
-- so the second test passes no set of it.
CREATE TEMPORARY TABLE crit08_catchup_factor AS
SELECT f.lot_id, f.cmask, COALESCE(product(c.share_ratio), 1.0) AS ratio
FROM (
    SELECT lot_id, unnest(range(0, 1 << n)) AS cmask
    FROM (
        SELECT lt.lot_id, count(c.bit) AS n
        FROM crit08_lot lt
        LEFT JOIN crit08_catchup c ON c.lot_id = lt.lot_id
        GROUP BY lt.lot_id
    )
    WHERE n <= 6
) AS f
LEFT JOIN crit08_catchup c ON c.lot_id = f.lot_id AND (f.cmask >> c.bit) & 1 = 1
GROUP BY f.lot_id, f.cmask;

-- The product of the splits that ran after each lot was made and before its
-- first junction. They scaled the lot but no junction.
CREATE TEMPORARY TABLE crit08_pre AS
SELECT lt.lot_id, product(a.share_ratio) AS ratio
FROM crit08_lot lt
JOIN crit08_action a ON a.security_id = lt.security_id
WHERE a.action_type IN ('split', 'reverse_split')
  AND a.created_at > lt.created_at
  AND a.created_at <= lt.first_taken
  AND a.action_date >= lt.purchase_date
GROUP BY lt.lot_id;

-- The sets of splits to try for each lot, as bit masks. A lot with more than
-- 12 such splits tries only the first estimate.
CREATE TEMPORARY TABLE crit08_mask AS
SELECT lot_id, assumed_mask, unnest(CASE WHEN n <= 12 THEN range(0, 1 << n) ELSE [assumed_mask] END) AS mask
FROM (
    SELECT
        lt.lot_id,
        count(s.bit) AS n,
        COALESCE(sum(CASE WHEN s.assumed THEN CAST(1 AS BIGINT) << s.bit ELSE 0 END), 0) AS assumed_mask
    FROM crit08_lot lt
    LEFT JOIN crit08_split s ON s.lot_id = lt.lot_id
    GROUP BY lt.lot_id
);

-- The product of the splits in each set.
CREATE TEMPORARY TABLE crit08_mask_ratio AS
SELECT m.lot_id, m.mask, COALESCE(product(s.share_ratio), 1.0) AS ratio
FROM crit08_mask m
LEFT JOIN crit08_split s ON s.lot_id = m.lot_id AND (m.mask >> s.bit) & 1 = 1
GROUP BY m.lot_id, m.mask;

-- The sets that pass the second test: with the splits before the first
-- junction and some catch-up, their product gives the source ratio.
CREATE TEMPORARY TABLE crit08_origin_fit AS
SELECT mr.lot_id, mr.mask
FROM crit08_mask_ratio mr
JOIN crit08_origin o ON o.lot_id = mr.lot_id
JOIN crit08_catchup_factor f ON f.lot_id = mr.lot_id
LEFT JOIN crit08_pre p ON p.lot_id = mr.lot_id
WHERE abs(COALESCE(p.ratio, 1.0) * mr.ratio * f.ratio - o.ratio) <= 0.000001 * o.ratio
GROUP BY mr.lot_id, mr.mask;

-- For each set and junction, the product of the ratios of the splits in the
-- set that ran after the junction.
CREATE TEMPORARY TABLE crit08_try AS
SELECT
    m.lot_id,
    m.mask,
    m.assumed_mask,
    j.id AS junction_id,
    j.shares,
    COALESCE(product(s.share_ratio), 1.0) AS share_ratio
FROM crit08_mask m
JOIN investment_transaction_lots j ON j.lot_id = m.lot_id
LEFT JOIN crit08_split s
       ON s.lot_id = m.lot_id
      AND s.created_at > j.created_at
      AND (m.mask >> s.bit) & 1 = 1
GROUP BY m.lot_id, m.mask, m.assumed_mask, j.id, j.shares;

-- For each lot, the set that agrees with shares = original_shares -
-- SUM(lot_shares), then passes the second test, then is nearest to the
-- first estimate, then has the later splits; with none that agrees, the first
-- estimate. The engine rounded the lot's shares to 8 places after each split.
CREATE TEMPORARY TABLE crit08_chosen AS
SELECT lot_id, mask
FROM (
    SELECT
        t.lot_id,
        t.mask,
        t.assumed_mask,
        abs(CAST(lt.original_shares - lt.shares AS DOUBLE) - sum(CAST(t.shares AS DOUBLE) * t.share_ratio))
            <= 0.000001 * (lt.junctions + 1) AS agrees,
        fit.mask IS NOT NULL AS origin_fits
    FROM crit08_try t
    JOIN crit08_lot lt ON lt.lot_id = t.lot_id
    LEFT JOIN crit08_origin_fit fit ON fit.lot_id = t.lot_id AND fit.mask = t.mask
    GROUP BY t.lot_id, t.mask, t.assumed_mask, lt.original_shares, lt.shares, lt.junctions, fit.mask
)
QUALIFY row_number() OVER (
    PARTITION BY lot_id
    ORDER BY agrees DESC, agrees AND origin_fits DESC, bit_count(xor(mask, assumed_mask)), mask DESC) = 1;

-- The spin-offs that lowered the lot's cost after each junction, by the first
-- estimate.
CREATE TEMPORARY TABLE crit08_spin AS
SELECT j.id, product(a.spin_ratio) AS spin_ratio
FROM investment_transaction_lots j
JOIN crit08_lot lt ON lt.lot_id = j.lot_id
JOIN crit08_action a ON a.security_id = lt.security_id
WHERE a.action_type = 'spin_off'
  AND a.created_at > j.created_at
  AND (NOT lt.closed OR lt.last_taken > a.created_at)
GROUP BY j.id;

UPDATE investment_transaction_lots
SET lot_shares = CAST(round(src.shares * CAST(src.share_ratio AS DECIMAL(18, 12)), 8) AS DECIMAL(19, 8)),
    cost_per_share = CAST(round(src.lot_cost * CAST(src.share_ratio * src.spin_ratio AS DECIMAL(18, 12)), 4) AS DECIMAL(19, 4))
FROM (
    SELECT
        j.id,
        j.shares,
        l.cost_per_share AS lot_cost,
        COALESCE(t.share_ratio, 1.0) AS share_ratio,
        COALESCE(sp.spin_ratio, 1.0) AS spin_ratio
    FROM investment_transaction_lots j
    JOIN investment_lots l ON l.id = j.lot_id
    JOIN crit08_chosen c ON c.lot_id = j.lot_id
    JOIN crit08_try t ON t.lot_id = c.lot_id AND t.mask = c.mask AND t.junction_id = j.id
    LEFT JOIN crit08_spin sp ON sp.id = j.id
) AS src
WHERE investment_transaction_lots.id = src.id;

UPDATE investment_transaction_lots
SET lot_shares = shares
WHERE lot_shares IS NULL;

DROP TABLE crit08_spin;
DROP TABLE crit08_chosen;
DROP TABLE crit08_try;
DROP TABLE crit08_origin_fit;
DROP TABLE crit08_mask_ratio;
DROP TABLE crit08_mask;
DROP TABLE crit08_pre;
DROP TABLE crit08_catchup_factor;
DROP TABLE crit08_catchup;
DROP TABLE crit08_origin;
DROP TABLE crit08_split;
DROP TABLE crit08_action;
DROP TABLE crit08_lot;
