-- Migration 048: Drop the category_spending view.
--
-- No code reads it: the spending report runs its own query, whose CTE only has
-- the same name. The view also gave a row with a NULL month and total for each
-- category with no spending, and it did not see split lines, so its totals did
-- not agree with the report.

DROP VIEW IF EXISTS category_spending;
