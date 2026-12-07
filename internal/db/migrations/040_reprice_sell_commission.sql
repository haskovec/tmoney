-- Migration 040: Reprice the sells and fee liquidations saved with a commission.
--
-- CRIT-07 in specs/code-review-2026-11.md. Before 040, SmartCompute used the
-- buy formula for every trade, so a sell or a fee liquidation with a
-- commission was saved with total_amount = shares × price_per_share +
-- commission. The service now takes the commission out of the proceeds:
-- total_amount = shares × price_per_share − commission. Read with the new
-- formula, an old row has a price that is too low by twice the commission per
-- share, so its realized gain is too low; a fee liquidation also counts its
-- commission as a fee again; and an edit that changes nothing reprices it.
--
-- Each row keeps its total_amount: the cash the sell put in the account, or
-- the fee that a fee liquidation paid. The dialogs put the total first because
-- the statement quotes it, the price is derived from it, and an edit that does
-- not change the amount keeps it too. So no cash balance changes. The price is
-- derived again with the new formula, (total_amount + commission) / shares,
-- rounded half away from zero to the 4 places that the column keeps, as the
-- service stores it. DuckDB divides DECIMALs as DOUBLE, so the quotient is
-- found with HUGEINT arithmetic on the values scaled to whole numbers: the
-- rounding of an exact half then agrees with the service. A row whose price,
-- not its total, was typed keeps the total that the old formula gave it; an
-- edit with the right amount corrects it.
--
-- A sell made the auto price (source 'transaction') on its date at its price,
-- so that price moves to the new one too, unless a buy, or a sell with no
-- commission, on the same date has the old price: then the price can be
-- theirs, and it stays. The service keeps the price that is already on file,
-- so when sells on one date share the old price, the price is the first
-- one's (the earliest created_at), and it moves to that sell's new price.
-- Fee liquidations make no auto price. Manual, import and API prices never
-- change. Neither UPDATE sets an indexed column, so DuckDB updates the rows
-- in place and the FK from investment_transaction_lots to
-- investment_transactions(id) is not checked.

CREATE TEMPORARY TABLE crit07_reprice AS
SELECT
    id,
    transaction_type,
    security_id,
    date,
    created_at,
    price_per_share AS old_price,
    CAST(
        CAST(
            (CAST((total_amount + commission) * 10000 AS HUGEINT) * 200000000
                + CAST(shares * 100000000 AS HUGEINT))
            // (2 * CAST(shares * 100000000 AS HUGEINT))
        AS DECIMAL(38, 0)) * CAST(0.0001 AS DECIMAL(5, 4))
    AS DECIMAL(19, 4)) AS new_price
FROM investment_transactions
WHERE transaction_type IN ('sell', 'fee_liquidation')
  AND commission > 0
  AND shares > 0
  AND total_amount + commission > 0;

UPDATE security_prices
SET price = r.new_price
FROM (
    SELECT security_id, date, old_price, arg_min(new_price, (created_at, id)) AS new_price
    FROM crit07_reprice
    WHERE transaction_type = 'sell'
    GROUP BY security_id, date, old_price
) AS r
WHERE security_prices.source = 'transaction'
  AND security_prices.security_id = r.security_id
  AND security_prices.date = r.date
  AND security_prices.price = r.old_price
  AND r.new_price > 0
  AND NOT EXISTS (
      SELECT 1
      FROM investment_transactions t
      WHERE t.security_id = r.security_id
        AND t.date = r.date
        AND t.price_per_share = r.old_price
        AND (t.transaction_type = 'buy'
             OR (t.transaction_type = 'sell' AND COALESCE(t.commission, 0) = 0))
  );

UPDATE investment_transactions
SET price_per_share = r.new_price
FROM crit07_reprice AS r
WHERE investment_transactions.id = r.id;

DROP TABLE crit07_reprice;
