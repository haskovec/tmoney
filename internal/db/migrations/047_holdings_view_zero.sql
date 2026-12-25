-- Migration 047: Give 0, not NULL, for a security with no position (MED-01).
--
-- portfolio_holdings has a row for each security of each active investment
-- account. For an account that does not track lots, COALESCE was inside the
-- scalar subquery on investment_positions. With no position the subquery has
-- no row, so COALESCE did not run and both totals were NULL. COALESCE is now
-- around the subquery. A lot-tracked account was correct: its SUM always
-- gives one row.
--
-- Only the view changes. All else in it is the same as in 046.

DROP VIEW IF EXISTS portfolio_holdings;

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
            COALESCE((SELECT p.shares FROM investment_positions p
             WHERE p.account_id = a.id AND p.security_id = s.id), 0)
    END AS total_shares,
    CASE
        WHEN a.track_lots THEN
            (SELECT COALESCE(SUM(l.shares * l.cost_per_share), 0) FROM investment_lots l
             WHERE l.account_id = a.id AND l.security_id = s.id AND NOT l.closed)
        ELSE
            COALESCE((SELECT p.shares * p.average_cost_per_share FROM investment_positions p
             WHERE p.account_id = a.id AND p.security_id = s.id), 0)
    END AS total_cost_basis
FROM accounts a
CROSS JOIN securities s
WHERE a.type IN ('investment', 'hsa_investment') AND a.active = TRUE;
