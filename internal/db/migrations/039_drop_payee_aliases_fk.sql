-- Migration 039: Drop FK from payee_aliases.payee_id to payees(id).
--
-- DuckDB refuses to delete a parent row in the same transaction that deleted
-- the child rows referencing it: the parent DELETE still sees the deleted
-- children in the FK index and fails with "Violates foreign key constraint".
-- So payee.Repository.Delete could not remove a payee's aliases and the payee
-- atomically. It deleted the aliases in their own autocommit statement first,
-- and when the payee DELETE then failed (for example on a scheduled
-- transaction that still referenced the payee), every alias was already gone.
--
-- Following the precedent of migrations 010, 013, 016 and 026, this drops the
-- blocking FK and keeps integrity in the application, inside one transaction:
-- payee.Repository.CreateAlias and UpdateAlias verify that the payee exists,
-- and payee.Repository.Delete checks every dependent and then deletes the
-- aliases with the payee. payee_aliases has no inbound FKs, so only this one
-- table is rebuilt. Its columns, CHECK constraint, uuidv7 default and both
-- indexes are unchanged.

CREATE TEMPORARY TABLE payee_aliases_backup AS SELECT * FROM payee_aliases;
DROP TABLE payee_aliases;

CREATE TABLE payee_aliases (
    id UUID PRIMARY KEY DEFAULT uuidv7(),
    payee_id UUID NOT NULL,
    pattern TEXT NOT NULL,
    match_type TEXT NOT NULL CHECK (match_type IN (
        'exact', 'contains', 'starts_with', 'regex'
    )),
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

INSERT INTO payee_aliases (id, payee_id, pattern, match_type, created_at)
SELECT id, payee_id, pattern, match_type, created_at
FROM payee_aliases_backup;

DROP TABLE payee_aliases_backup;

CREATE INDEX idx_payee_aliases_payee ON payee_aliases(payee_id);
CREATE INDEX idx_payee_aliases_pattern ON payee_aliases(pattern);
