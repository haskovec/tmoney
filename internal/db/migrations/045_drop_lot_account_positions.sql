-- Migration 045: Delete the positions of accounts that track lots.
--
-- HIGH-15 in specs/code-review-2026-11.md. For an account that tracks lots,
-- the lots are the record of what it holds, and the portfolio view reads only
-- them. The heals and the splits also stored a position for such an account,
-- and no sale, transfer, merger, edit or delete of a lot kept that copy
-- current. After the last lot was sold, the position still had the shares. The
-- security could then not be hidden or deleted, the preview of a split listed
-- the shares, and a split scaled them.
--
-- The service no longer stores a position for an account that tracks lots; this
-- removes the ones already stored. Nothing is lost: a position is what a replay
-- of the ledger gives, and disable-lots writes it again.
--
-- A position of an account that does not track lots stays, even if the account
-- has lots. An enable-lots that failed part way before HIGH-13 left that state,
-- and the position is then what the portfolio view reads.

DELETE FROM investment_positions
WHERE account_id IN (SELECT id FROM accounts WHERE track_lots);
