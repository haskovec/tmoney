-- Migration 044: Divide the prices from trades by the splits they missed.
--
-- HIGH-47 in specs/code-review-2026-11.md. A split divides each stored price
-- dated on or before it, once, when it runs. Before 044, a trade written
-- after a split ran, but dated on or before it, stored its price per share
-- with no division, and so did an edit or a delete of a trade on that date.
-- The price chart and the historical value of the holding were then wrong by
-- the ratio of the split. The service now divides such a price when it writes
-- it; this corrects the ones already stored.
--
-- A stored price is wrong when it is what a buy or a sell on its date gives
-- with the first one or more of its splits left out, and is not what any
-- trade on that date gives with all of them. The splits of a price are the
-- ones dated on or after it, in the order they ran (created_at). The ones it
-- can have missed are always the first ones: each split that ran after the
-- write divided it. The price becomes that of the first trade on the date
-- (the earliest created_at) with every split, the one the service writes. A
-- trade that rounds to $0 does not count, because the table refuses that price.
-- When no other trade is on the date, the price is deleted, as the service and
-- a split do.
--
-- Three kinds of price stay as they are:
--
--   * Manual, import and API prices. They are not a trade's.
--   * The price that a spin-off wrote for its new security: no trade is
--     behind it.
--   * A price that only a buy with an unscaled lot explains. Nothing tells if
--     that buy was entered in the units of its date, or already in the units
--     of after the split. An edit of the buy writes its price again. A lot is
--     unscaled when it opened with the shares of its buy, and its cost is not
--     the buy's price with every split. The shares alone do not tell: two
--     splits can cancel out, and an old version scaled a lot's cost but not
--     its original_shares.
--
-- Each division rounds half away from zero to the 4 places that the column
-- keeps, as the service does. It is done with HUGEINT values scaled to whole
-- numbers, because DuckDB divides DECIMALs as DOUBLE. The service multiplies by
-- a float64 reciprocal (MED-09), so for a ratio such as 6:1 an exact half can
-- round the other way there, by $0.0001. price has no index, so the UPDATE
-- changes the rows in place.

CREATE TEMPORARY TABLE high47_split AS
SELECT
    p.id AS price_id,
    CAST(json_extract(ca.parameters, '$.numerator') AS HUGEINT) AS num,
    CAST(json_extract(ca.parameters, '$.denominator') AS HUGEINT) AS den,
    row_number() OVER (PARTITION BY p.id ORDER BY ca.created_at, ca.id) AS n,
    count(*) OVER (PARTITION BY p.id) AS total
FROM security_prices p
JOIN corporate_actions ca ON ca.security_id = p.security_id AND ca.action_date >= p.date
WHERE p.source = 'transaction'
  AND ca.action_type IN ('split', 'reverse_split')
  AND NOT EXISTS (
      SELECT 1
      FROM corporate_actions so
      WHERE so.action_type = 'spin_off'
        AND so.target_security_id = p.security_id
        AND so.action_date = p.date
  );

CREATE TEMPORARY TABLE high47_trade AS
SELECT
    p.id AS price_id,
    t.id AS trade_id,
    t.created_at,
    CAST(t.price_per_share * 10000 AS HUGEINT) AS units,
    -- The cost of the lot that opened with the shares of the buy, or NULL.
    (
        SELECT max(CAST(l.cost_per_share * 10000 AS HUGEINT))
        FROM investment_lots l
        WHERE l.source_transaction_id = t.id AND l.original_shares = t.shares
    ) AS lot_cost
FROM security_prices p
JOIN investment_transactions t ON t.security_id = p.security_id AND t.date = p.date
WHERE p.id IN (SELECT price_id FROM high47_split)
  AND t.transaction_type IN ('buy', 'sell')
  AND t.price_per_share > 0;

-- What each trade gives with its first `missed` splits left out.
CREATE TEMPORARY TABLE high47_value AS
WITH RECURSIVE step AS (
    SELECT t.price_id, t.trade_id, m.missed, m.missed AS n, t.units
    FROM high47_trade t
    JOIN (
        SELECT price_id, unnest(range(0, max(total) + 1)) AS missed
        FROM high47_split
        GROUP BY price_id
    ) AS m ON m.price_id = t.price_id
    UNION ALL
    SELECT s.price_id, s.trade_id, s.missed, sp.n, (2 * s.units * sp.den + sp.num) // (2 * sp.num)
    FROM step s
    JOIN high47_split sp ON sp.price_id = s.price_id AND sp.n = s.n + 1
)
SELECT
    s.price_id,
    s.trade_id,
    t.created_at,
    s.missed,
    s.units,
    t.lot_cost IS NOT NULL
        AND t.lot_cost <> max(s.units) FILTER (WHERE s.missed = 0) OVER (PARTITION BY s.price_id, s.trade_id)
        AS unscaled_lot
FROM step s
JOIN high47_trade t ON t.price_id = s.price_id AND t.trade_id = s.trade_id
WHERE s.n = (SELECT max(total) FROM high47_split sp WHERE sp.price_id = s.price_id);

-- The wrong prices, and the price that each becomes. It is NULL when every
-- trade on the date rounds to $0 with its splits.
CREATE TEMPORARY TABLE high47_fix AS
SELECT
    v.price_id,
    arg_min(v.units, (v.created_at, v.trade_id)) FILTER (WHERE v.missed = 0 AND v.units > 0) AS units
FROM high47_value v
JOIN (SELECT id, CAST(price * 10000 AS HUGEINT) AS units FROM security_prices) AS p ON p.id = v.price_id
GROUP BY v.price_id
HAVING bool_or(v.missed > 0 AND NOT v.unscaled_lot AND v.units = p.units)
   AND NOT bool_or(v.missed = 0 AND v.units = p.units);

UPDATE security_prices
SET price = CAST(CAST(f.units AS DECIMAL(38, 0)) * CAST(0.0001 AS DECIMAL(5, 4)) AS DECIMAL(19, 4))
FROM high47_fix f
WHERE security_prices.id = f.price_id AND f.units IS NOT NULL;

DELETE FROM security_prices
WHERE id IN (SELECT price_id FROM high47_fix WHERE units IS NULL);

DROP TABLE high47_fix;
DROP TABLE high47_value;
DROP TABLE high47_trade;
DROP TABLE high47_split;
