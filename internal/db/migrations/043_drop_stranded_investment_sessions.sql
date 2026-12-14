-- Migration 043: Delete in-progress reconciliation sessions on investment
-- accounts.
--
-- HIGH-10 in specs/code-review-2026-11.md. Migration 036 removed every
-- session on an investment account, and StartReconciliation has refused such
-- accounts since. But a register account with no rows could still change to
-- an investment type while a session was in progress on it: the ledger guard
-- (account.Repository.CountLedgerRows) did not count the session. An
-- investment account cannot open the reconcile view, so that session could
-- never be finished or cancelled, and it blocked the account's delete. The
-- guard now counts it; this removes the sessions it let through. Cancelling a
-- session changes no transaction, and neither does this.
--
-- Completed sessions stay. They are history of the register ledger, they
-- block nothing, and a change back to a register type shows them again.

DELETE FROM reconciliation_sessions
WHERE status = 'in_progress'
  AND account_id IN (
    SELECT id FROM accounts WHERE type IN ('investment', 'hsa_investment')
);
