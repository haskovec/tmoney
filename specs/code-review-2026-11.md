# TMoney Code Review & Remediation Checklist

**Date:** 2026-11-27
**Baseline:** `fe541c1` (`go vet ./...` and `golangci-lint run ./...` pass with 0 issues).
**Goal:** Work through verified correctness bugs in strict criticality order, followed by architectural and idiomatic Go improvements. Check off each item (`- [x]`) and link the PR/commit as it is resolved.

---

## Critical — Data Loss, Ledger Corruption, or Wrong Financial Math

- [x] **CRIT-01: Non-transactional `DELETE + INSERT` in `payee.Repository.Update` & `category.Repository.Update`** *(fixed on `fix/category-payee-inplace-update`: migration `038`, true in-place `UPDATE`s, `runInTx` in services, `payee` default-category verification, and `category.Repository.Delete` guards for `payees` & `scheduled_split_items`)*
  - **Files:** `internal/payee/payee_repository.go:149-201`, `internal/category/category_repository.go:252-332`, `internal/category/category_service.go:649-654`
  - **Issue:** Both `Update` methods execute `DELETE` then `INSERT` without a transaction. A failed `INSERT` (e.g., invalid `default_category_id` FK in `SetDefaultCategory`) commits the `DELETE` and permanently destroys the row. Worse, because `categories(id)` still has 6 inbound FKs and `payees(id)` has 3 inbound FKs, editing/renaming *any* referenced category or payee (or merging a category with referenced children) fails with a DuckDB FK violation.
  - **DuckDB Note:** This workaround originally existed because older DuckDB versions turned `UPDATE` on an indexed column into an internal `DELETE+INSERT` that tripped inbound FKs. See the [DuckDB `UPDATE` Probe Findings](#duckdb-update-probe-findings) section below for live verification against the pinned DuckDB version before fixing.

- [x] **CRIT-02: `MergeCategories` / `MergePayees` fail when called via `InTx(tx)`** *(scheduled_split_items fixed in PR #143; `ErrMergeInTx` guard, two-tx `WithTx` serialization, and plain `UPDATE` in `MergePayees` fixed on PR #144)*
  - **Files:** `internal/category/category_service.go:607-680`, `internal/payee/payee_service.go:327-418`
  - **Issue:** ~~`MergeCategories` never updated `scheduled_split_items.category_id`~~ *(fixed in PR #143)*. Remaining: calling `InTx(tx).MergeCategories(...)` or `InTx(tx).MergePayees(...)` runs the trailing `DELETE` inside `tx`, hitting DuckDB's same-tx FK delete restriction.

- [x] **CRIT-03: `payee.Repository.Delete` permanently destroys `payee_aliases` before failing on `scheduled_transactions` FK** *(fixed on `fix/payee-delete-atomic`: `Delete` checks `transactions` and `scheduled_transactions` before any write; migration `039` drops the `payee_aliases.payee_id` FK, which DuckDB enforced against same-tx deletes, so `Service.Delete` removes aliases and payee in one `runInTx`; `CreateAlias`/`UpdateAlias` verify the payee in-tx)*
  - **Files:** `internal/payee/payee_repository.go:205-244`
  - **Issue:** Checks only `transactions` for dependents, deletes all `payee_aliases` outside a transaction, then runs `DELETE FROM payees`. When the payee is referenced by `scheduled_transactions`, all aliases are permanently lost before the FK error fires.

- [x] **CRIT-04: `investment.Service.TransferShares` from non-lot account to lot-tracked account destroys shares (or panics)** *(fixed on `fix/transfer-shares-nonlot-to-lot`: the destination gets one lot at the source's average cost, dated the transfer — the lot `enable-lots` backfill builds from the same row; lot allocations for a non-lot source are refused before any write)*
  - **Files:** `internal/investment/transfer_shares.go:125-142, 220-228`
  - **Issue:** When `srcAcct.TrackLots == false`, `srcLots` is `nil` and callers pass `lotAllocations == nil`. The source position is reduced, both ledger rows are inserted, and the `for i, alloc := range lotAllocations` loop runs 0 times — destination receives 0 lots (or panics on `srcLots[i]` if allocations were passed).

- [x] **CRIT-05: Reversing a multi-lot share transfer deletes only ONE destination lot, duplicating the rest** *(fixed on `fix/reverse-multi-lot-transfer`: the reversal lists every destination lot with `LotRepository.ListBySourceTransaction`, refuses if any of them was sold from, and only then deletes them all)*
  - **Files:** `internal/investment/reverse.go:162-175`, `internal/investment/lot_repository.go:181-191`
  - **Issue:** `TransferShares` creates one destination lot per source lot allocation (all sharing `source_transaction_id = dstTxn.ID`), but `reverseTransferShares` calls `GetBySourceTransaction` (`QueryRow`), checking and deleting only a single lot on edit/delete.

- [x] **CRIT-06: Deleting/editing a full sell on a non-lot account wipes out cost basis (`AverageCostPerShare = $0`); reversing buys allows negative shares/basis** *(share transfers fixed in PR #151; buys, reinvests, sells and fee liquidations fixed on `fix/average-cost-sell-buy-reversal`: a non-lot position that a replay can rebuild is replayed on every create, delete and edit, with no step updates; a change that a later row needs is refused with `LedgerShortOfSharesError`; a new sell checks the shares held on its date; an edit that keeps the date keeps its `CreatedAt`. A security with a merger or spin-off keeps the steps, but refuses with `UnreplayableReversalError` a reversal that would restore shares at `$0` or leave negative shares or cost)*
  - **Files:** `internal/investment/trades.go:206-209`, `internal/investment/reverse.go:73-96, 127-136, 180-202`
  - **Issue:** Selling to 0 shares deletes the `investment_positions` row; reversing that sell recreates it with `AverageCostPerShare = $0`. Reversing a buy/transfer-in after partial sells allows `newShares < 0` and negative `AverageCostPerShare`.
  - **Share-transfer part fixed in PR #151:** deleting or editing a transfer that moved a non-lot account's *whole* position restored the shares at `$0` cost (and an edit then wrote a `$0`, non-negative source leg); a back-dated transfer took today's average, not the one on its date. A non-lot source now leaves at the replayed average at the transfer's place in the ledger, and create/delete/edit of a share transfer rebuild each replayable non-lot `(account, security)` pair by replay only (`resyncAverageCostPositions`; no step updates, which also used the wrong share units across a later split). A change a later sell depends on is refused, and so is a transfer whose basis is `$0` at 4 places (`ZeroBasisShareTransferError`: the leg's sign is its only direction).
  - **Buy/sell part fixed on `fix/average-cost-sell-buy-reversal`:** the same replay now covers `Buy`, `ReinvestDividend`, `Sell`, `FeeLiquidation`, `DeleteTransaction` and their `Update*` edits. An edit that kept the date of a same-day buy before a full sell used to write `-10` shares and then panic on a division by zero in `Position.AddShares`; it now keeps its place and succeeds. A property test (`TestAverageCostLedger_Property`) checks random ledgers and changes against a model of the ledger.

- [x] **CRIT-07: `Sell` & `FeeLiquidation` with `commission > 0` use the Buy formula in `SmartCompute`** *(fixed on `fix/sell-commission-smartcompute`: `SmartCompute`, `ComputeTotalAmount` and `ComputePricePerShare` take a `TradeSide`. On `SellSide` (sell, fee liquidation) the total is `shares × price − commission`, and the price is `(total + commission) / shares`; a given price with a commission at or above the gross proceeds is refused. A fee liquidation's fees are its total plus its commission (`tradeFee`), the value of the shares sold. `ComputePricePerShare` divides by the shares directly (the `computation.go` site of MED-09). Migration `040` reprices the rows saved before the fix: each keeps its `total_amount` (so no cash balance changes) and gets the price `(total_amount + commission) / shares`, and a sell's auto price moves with it. Property tests: `TestSmartCompute_Property`, and `TestSellCommission_TotalReturn_Property`, which checks that a closed position's total return is its sell totals less its buy totals)*
  - **Files:** `internal/investment/computation.go:13-28, 40-78`, `internal/investment/trades.go:142-148`, `internal/investment/trades_income.go:124-131`, `internal/investment/total_return.go:81-128`
  - **Issue:** `ComputeTotalAmount` always adds commission (`shares*price + commission`) and `ComputePricePerShare` always subtracts it (`(total - commission) / shares`). For sells, net proceeds = `shares*price - commission`; giving price credits `+$20` too much cash on a `$10` commission, and giving net proceeds computes the wrong execution price and double-subtracts commission in `TotalReturn`.

- [x] **CRIT-08: `realizedGainLotTracked` mixes post-split / post-spinoff `lot.CostPerShare` with pre-action sells & junctions** *(fixed on `fix/lot-junction-basis-across-actions`: each `investment_transaction_lots` row keeps `cost_per_share`, the lot's cost when the transaction took the shares, and `lot_shares`, those shares in the units of the lot. The realized gain uses the row's cost and its `shares`, which stay in the units of the transaction, so a later split or spin-off does not change it. A split scales `lot_shares` with the lot (`ScaleLotShares`), so the lot keeps `shares = original_shares − Σ lot_shares`, and a delete of a sale made before the split gives the lot back post-split shares. A new or edited lot sale, fee liquidation or share transfer dated on or before a split or spin-off of its security that is already recorded is refused (`LotSaleBeforeCorporateActionError`), because the lots are no longer in its units or at its cost. Migration `041` adds the columns and fills them from the splits and spin-offs that the engine ran after each row; for each lot it uses the set of splits that agrees with `shares = original_shares − Σ lot_shares` and, when the lot's source transaction made only that lot, with `original_shares` over that transaction's shares, times any factor that a catch-up by splits recorded before the lot can give, so a lot that a deleted sale opened again is not scaled by the splits it was closed at. Property test: `TestLotJunctionBasis_Property`)*
  - **Files:** `internal/investment/total_return.go:100-131`, `internal/investment/corporate_action_split.go:88-106`, `internal/investment/corporate_action_spinoff.go:84-91`
  - **Issue:** Splits and spin-offs mutate open lots' `CostPerShare` in place while prior sells and `investment_transaction_lots` junctions stay at pre-action scale, inflating historical realized gains. `adjustLots` also scales `OriginalShares` while leaving pre-split `j.Shares` unscaled, breaking `Shares == OriginalShares - sum(junctions)`.

- [x] **CRIT-09: `SpinOff` misallocates cost basis on fractional shares and drops basis completely when `wholeShares == 0`** *(fixed on `fix/spinoff-fractional-basis`: `planSpinOff` finds the spin-off shares once per account, `round(Σ shares × ratio)` at 8 places, and gives each lot its part by cumulative rounding, so the parts add up to the account's total exactly (rounding each lot alone made a ratio of 1/3 on three 1-share lots 0.99999999 shares). Each lot or position gets every new share, the fraction included, at the moved basis divided by all of them. The fraction is then a `sell` at the spin-off price with memo `MemoSpinOffCashInLieu`, from the new lots oldest first, so it realizes its part of the basis; an account with less than one share sells all of it, and no basis is lost. The sale has a `created_at` after the receipts, so a replay adds before it sells. `reverseSpinOff` accepts and removes the sale, and still removes the cash-in-lieu deposits of older spin-offs. No migration: a rewrite of old spin-offs would change share counts and cash that the user reconciled; an old spin-off can be reversed and entered again. Property tests: `TestPlanSpinOff_Property`, `TestSpinOff_Property`)*
  - **Files:** `internal/investment/corporate_action_spinoff.go:84-131, 146-207`
  - **Issue:** Divides full fractional spin-off cost basis by floored `wholeShares` instead of `rawSpinOffShares` (assigning `$0` basis to cash-in-lieu fractional shares and inflating whole-share basis). When `wholeShares == 0`, parent basis is reduced while no spin-off lot/position is created, permanently dropping that basis. Lot-tracked accounts also floor per lot instead of per account.

- [x] **CRIT-10: `transaction.Service.VoidTransaction` on a split-line counterpart corrupts parent/counterpart pairing** *(fixed on `fix/void-split-line-counterpart`: `VoidTransaction` refuses the counterpart of a split's transfer line with `SplitLineCounterpartError`, which names the parent, and writes nothing. The parent's own void removes the counterpart with its splits. The TUI and `tmoney transaction void` already sent a counterpart to `transfer.Service.Void`, which refuses it with `SplitLineError`, so only a direct service call was open. Tests: `TestVoidTransaction_SplitLineCounterpart_Refused` (open parent, reconciled parent, parent account closed), `TestVoidTransaction_SplitLineCounterpart_ParentVoidRemovesIt`. Follow-up on `fix/tui-void-split-line-counterpart`: the bank register (void, delete) and the investment register (delete) refuse such a row before they ask, and name the parent, from `transaction.Service.SplitLineParents`; they used to ask "Both sides will be voided/removed" and then show the refusal)*
  - **Files:** `internal/transaction/service_status.go:101-128`
  - **Issue:** Zeroes and voids the counterpart row without touching the parent split (or checking parent reconciled/closed status), leaving an active parent split pointing to a `$0` void row that later edits overwrite with non-zero amounts.

- [x] **CRIT-11: `transaction.Service.UpdateSplit` breaks when converting between categorized and transfer-line splits** *(fixed on `fix/remove-dead-split-verbs`: `UpdateSplit` had no production caller (the TUI split dialog and the edit undo command send the whole set to `ReplaceSplits` / `UpdateWithSplits`), so it was deleted, not fixed, as the dead-code policy and the 2026-08-07 hold in `specs/design-service-decomposition.md` §1.4 say. `AddSplit`, `DeleteSplit` and `moveTransferLine` went with it, and so did the split repository methods that only they called (`GetByID`, `GetTotalByTransaction`, `ValidateSplitsAgainstTransaction`, the unused `CountByCategory`) and the error types `TransferCannotHaveSplitsError` and `SplitTotalMismatchError`. A test with a `ReplaceSplits` twin was deleted; one without was moved onto `ReplaceSplits` (bank↔investment moves, category clear, target move with a category, the real-adapter amount edit). Property test: `TestReplaceSplits_LineKindChanges_Property`, which changes lines between categorized, bank-transfer and investment-transfer at random and checks that each transfer line has exactly one counterpart, that no target holds an orphan, and that a line edited in place keeps its `transfer_id`)*
  - **Files:** `internal/transaction/service_splits.go:148-215`
  - **Issue:** Both `wasTransfer && !isTransfer` (orphans counterpart) and `!wasTransfer && isTransfer` (skips `TransferID` minting, routing checks, and counterpart creation) fall through directly to `splitRepo.Update`. Also never checks `split.TransactionID == existing.TransactionID`.

- [x] **CRIT-12: `transaction.planSplitReplacement` corrupts split/counterpart pairing when re-targeting with preserved `TransferID`** *(fixed on `fix/retarget-split-line-transfer-id`: a new line keeps an old line's counterpart only when both lines have the same target. The plan matches every line that names an old line's `transfer_id` first, then matches the lines left by target. A line that names a `transfer_id` but points at another account is a move: the old counterpart is deleted (so a reconciled one refuses the move before any write) and the line gets a new `transfer_id` and a counterpart in its new target. An added line keeps a caller-supplied `transfer_id` only when no old line holds it and no other added line kept it first, so two lines never share one; this also closes a second way to the same corruption, where a line matched by target took the counterpart that a later line named, and the later line kept the same `transfer_id`. No production caller sent a moved line with its old `transfer_id` (the TUI split dialog sends none, and the edit undo command replays ids that match their targets), so only a direct service call was open, and no migration is needed. Tests: `TestReplaceSplits_RetargetWithTransferID_MovesCounterpart` (bank and investment, both ways), `TestReplaceSplits_RetargetWithTransferID_ReconciledCounterpartBlocks`, `TestPlanSplitReplacement_TransferIDs`; `TestReplaceSplits_LineKindChanges_Property` now also sends lines that carry stored, repeated or new `transfer_id`s, and checks that no two lines share one)*
  - **Files:** `internal/transaction/service_split_plan.go:59-103`
  - **Issue:** `matchByTransferID` matches an old transfer split without verifying `o.split.TransferAccountID.ID == ns.TransferAccountID.ID`, updating `transaction_splits.transfer_account_id` to Account C while leaving the counterpart row in Account B.

- [x] **CRIT-13: `security.Repository.Delete` fails to check investment & corporate-action tables, allowing orphaned references** *(fixed on `fix/security-delete-dependents`: `Repository.Delete` checks every column that refers to a security (`investment_transactions`, `investment_lots`, `investment_positions`, `corporate_actions` as the source or the target security, and `security_prices`) and refuses with `HasDependentsError`, which suggests hiding, before any write. `Service.Delete` runs the checks and the delete in one `WithTx`, so no reference can come between them. No migration: the schema does not change, and a database where an old delete already left such rows keeps them. Tests: `TestService_Delete_References_Property` deletes a security with each of the 64 sets of references and checks that the delete succeeds only with none, and that a refused delete changes no row; `TestSecurityRefs_CoverSchema` fails when the schema gets a new `*security_id` column that the test, and so the check, does not cover. The dead `CanHide`/`CanDelete` placeholders of LOW-07 went with it)*
  - **Files:** `internal/security/security_repository.go:332-364`, `internal/db/migrations/010_drop_security_fks.sql`
  - **Issue:** Migration 010 dropped all DB FKs referencing `securities(id)`, relying on app checks, but `Delete` only checks `security_prices` — missing `investment_transactions`, `investment_lots`, `investment_positions`, and `corporate_actions`.

- [x] **CRIT-14: `undo.AutoPostCommand.Execute()` is a no-op — Redo does nothing and wedges subsequent Undo** *(fixed on `fix/auto-post-redo`: `Undo` keeps a copy of each row that it deletes (a regular row with its splits, or the `transfer.Spec` of a pair) and of each schedule as the auto-post left it. `Execute` writes those copies back, each row under its own row ID, so a later command on the stack that names a row (a cleared toggle on one transfer leg, an edit of a transfer line's counterpart) still finds it: a regular row through the new `transaction.Service.RecreateWithSplits`, which also re-creates the counterparts of its transfer lines under the IDs that `TransferLineCounterparts` read before the delete (`Create` would give an uncategorized row its payee's default category), and a pair under its own `transfer_id` through `transfer.Service.Recreate`, which now takes the deleted `*Transfer` and gives each leg back its row ID and its own status; then it writes the schedules back. `InvestmentCounterpartPort.CreateCounterpart` takes the row ID to use. The redo does not post again, because a variable-amount estimate or a loan payment can then come out different (`specs/loan-wizard.md`, "Undo/redo determinism"). `Undo` and `Execute` each run in one `WithTx`, so a step that fails writes nothing and the command stays on its stack; `NewAutoPostCommand` takes the `*db.DB` for this. `Execute` before an `Undo` is refused. Tests: `TestAutoPostCommand_UndoRedo_Property` (random schedules of six shapes, undo and redo cycles through a `Manager`, the tables compared with the states before and after the auto-post), `TestAutoPostCommand_UndoFailureWritesNothing`, `TestAutoPostCommand_RedoFailureWritesNothing`, `TestAutoPostCommand_RedoWritesStoredAmounts`, `TestAutoPostCommand_RedoKeepsRowsForLaterCommands`, `TestAutoPostCommand_ExecuteBeforeUndoRefused`, `TestRecreate_ReusesTheTransferIDAndRows`)*
  - **Files:** `internal/undo/auto_post.go:50-52`, `internal/undo/manager.go:68-94`
  - **Issue:** Redoing an undone auto-post returns `nil` without re-creating transactions/transfers or advancing schedules, moves the command back onto `undoStack`, and causes the next Undo to fail with `NotFoundError` and wedge the stack.

- [x] **CRIT-15: `undo.DeleteTransactionCommand.Undo()` corrupts DB when undoing deletion of a split-line counterpart** *(fixed on `fix/delete-split-line-counterpart`: `transaction.Service.Delete` refuses the counterpart of a split's transfer line with `SplitLineCounterpartError`, which names the parent, as `VoidTransaction` does since CRIT-10, and writes nothing. The delete used to remove the row and the parent's line, which left the parent's splits short of its amount, so the delete itself was wrong, not only its undo. The TUI registers and `tmoney transaction delete` already refused such a row, so only a direct service call was open; `deletePairedSideOfMultiLine` had no other caller and went with it, and both verbs share `transferRowError`. `DeleteTransactionCommand.Undo` now writes the row back through `RecreateWithSplits` with the counterpart row IDs that `TransferLineCounterparts` read before the delete: `Create` gave an uncategorized row its payee's default category (the MED-15 part), and `CreateWithSplits` gave each counterpart a new row ID. An undo before `Execute` is refused. Tests: `TestDelete_SplitLineCounterpart_Refused` (open parent, reconciled parent, parent account closed), `TestDelete_SplitLineCounterpart_ParentDeleteRemovesIt`, and `TestDeleteTransactionCommand_Property`, which gives every row of a random ledger (plain rows, a row whose payee has a default category it lacks, splits with categorized, bank and investment transfer lines, transfer legs; pending, cleared, reconciled and void, with reconciled counterparts) to the command through a `Manager`, checks the refusals and that they write nothing, and checks that undo and redo cycles give the tables before and after the delete, row IDs included)*
  - **Files:** `internal/undo/transaction.go:100-143`, `internal/transaction/service_transfer_line.go:265-280`
  - **Issue:** `Delete` removes both the counterpart and the parent's `transaction_splits` row, but `Undo` only recreates the counterpart, leaving parent splits unbalanced and the counterpart orphaned (`MalformedPairError`).

- [x] **CRIT-16: A swallowed statement error inside `WithTx` silently discards the whole transaction, and the caller sees success** *(fixed on `fix/withtx-aborted-commit`: before the commit, `WithTx` runs a probe statement, which fails only in an aborted transaction; it then rolls back and returns `db.ErrTxAborted` with the first statement error. `autoCreatePrice` skips a price that rounds to `$0` and, like `cleanupAutoPrice` and the spin-off reversal, returns its repo errors. A buy or reinvest whose price is above `$0` but rounds to `$0` at 4 places is refused with `UnstorableCostBasisError`, because the per-share cost columns keep 4 places too)*
  - **Files:** `internal/db/tx.go:25-52`, `internal/investment/auto_price.go:37-38` (and any other ignored error inside a transaction)
  - **Issue:** DuckDB aborts a transaction on any failed statement; `COMMIT` then returns `nil` and writes nothing. `autoCreatePrice` ignores the error from `priceRepo.Create`, so a buy whose price rounds to `$0` at 4 places (`security_prices` has `CHECK (price > 0)`) returns its transaction with no error, but neither the row nor the position is written. Verified by probe: insert, swallowed CHECK failure, commit → `nil` error and 0 rows. Found while fixing CRIT-04. Make `WithTx` detect an aborted transaction before commit and return an error, and skip auto-prices that round to `$0`.

- [x] **CRIT-17: A delete of a lot sale made before a split or spin-off gives the shares back in the wrong units or at the wrong basis** *(fixed on `fix/lot-sale-delete-across-actions`: before a reversal opens a closed lot, the lot gets each split that ran while it was closed (`catchUpClosedLot`; the lot closed when its newest junction was written), in the order they ran and with the arithmetic of `adjustLots` (`scaleLot`; the lot is read again after each split, so each split starts from the rounded values that the columns keep, as in `adjustLots`), so the lot and the `lot_shares` of its junctions are in the units of today. No migration: an old closed lot gets its missed splits when it opens again, and a reversal of a split still skips closed lots, so the two agree. A delete or an edit of a lot-tracked buy, reinvest, sell, fee liquidation or share transfer that a spin-off or a merger of its security applies to (dated on or after the row, recorded after the row, or run while the row's closed lot was closed, whatever its date: a spin-off and a merger change each lot that is open when they run, see HIGH-17) is refused with `LotRowBeforeCorporateActionError`: the new security's shares and the target's lots cannot be undone with the row. Found along the way: a delete of a lot-tracked buy before a spin-off kept the new security's lot that came from it, a delete of a sale before a merger opened a lot of the merged-away security, and an average-cost position that no replay can rebuild was changed in steps across a split, a spin-off or a merger of the security (shares in pre-split units, or the full cost taken out of an average that the spin-off lowered), or across a merger or a spin-off that gave the account shares of it (a sale's shares came back at the average that those shares changed; the account got an exchange row of the security on the action date, created while that action ran, so other accounts are not refused); such a step is now refused with `UnreplayableReversalError`, for a split dated on or after the row and for a spin-off or a merger dated on or after the row or recorded after it. Tests: `TestDeleteLotSale_ClosedLotAcrossSplit_OpensInPostSplitUnits` (sell, fee liquidation, both legs of a share transfer), `TestDeleteLotSale_ClosedLotGetsOnlyTheSplitsItMissed`, `TestDeleteLotSale_ClosedLotSplitReversed`, `TestReverseLotRow_BeforeSpinOff_Refused`, `TestDeleteLotSale_ClosedLotMissedSpinOff_Refused`, `TestReverseLotSale_BeforeMerger_Refused`, `TestReverseAverageCostRow_BeforeCorporateAction_Refused`, `TestReverseAverageCostRow_BeforeActionOnTarget_Refused` (and not in an account that held only the target or the new security, nor across a second merger into the same target on the same date that gave shares to another account), `TestDeleteLotSale_ClosedLotMissedSplits_RoundLikeAnOpenLot` (1:3 then 3:1, and 3:1 then 1:2, against an open lot of a twin security), `TestReverseRow_BeforeBackDatedAction_Refused` (a spin-off or a merger recorded after a buy or a sale that is dated after it); property test `TestLotSaleDelete_Property` deletes a random sale from a random ledger and compares the lots, the junctions and the realized gain with a twin ledger that never had the sale. The delete step of `TestLotJunctionBasis_Property`, which expected the old units, moved to the new test)*
  - **Files:** `internal/investment/corporate_action_split.go` (`adjustLots` scales only open lots), `internal/investment/corporate_action_spinoff.go` (`spinOffProcessLots`), `internal/investment/reverse.go` (`reverseShareRemoval`)
  - **Issue:** A split scales only the lots that are open. A lot that a sale closed before the split keeps its pre-split units, so a delete of that sale after a 2:1 split reopens the lot as 5 shares at $100, not 10 at $50 (verified by probe). A spin-off lowers the cost of the open lots only, so a delete of a sale made before it gives the shares back to an open lot at the lowered cost, and no spin-off shares get the rest of their basis. Found while fixing CRIT-08. An edit of such a row is now refused (`LotSaleBeforeCorporateActionError`, CRIT-08); a delete is not. Refuse the delete too (as `DeleteAction` refuses with `DownstreamEventsError`), or scale closed lots in `adjustLots` and fill the old ones in a migration.

---

## High — Serious Functional Bugs, Races, and Financial/Invariant Violations

### Core Ledger, Transfers & Schema

- [x] **HIGH-01: `accounts.interest_rate` is `DECIMAL(5, 4)` (max `9.9999`), rejecting any loan APR ≥ 10%** *(fixed on `fix/interest-rate-precision`: migration `042` rebuilds `accounts` with `interest_rate DECIMAL(7, 4)`, which holds the whole validated `0..100` range at the same 4 decimal places. DuckDB refuses `ALTER COLUMN ... TYPE` while the six child tables hold FKs to `accounts`, so the migration uses the backup-drop-recreate recipe of `034` with each `CREATE` copied from the `041` catalog. `TestMigration042` diffs the catalog and every rebuilt row; a `testing/quick` property test shows that every rate from `0` to `100` at 4 places is stored and read back exactly through `account.Service`)*
  - **Files:** `internal/db/migrations/034_account_type_hsa_investment.sql:68`, `internal/types/validation.go:172-179`
  - **Issue:** Domain validation permits `0..100%`, `loan` math expects percentage points (e.g., `12.5`), but `DECIMAL(5, 4)` overflows at `10.0%`. Widen to `DECIMAL(7, 4)`.

- [x] **HIGH-02: `transfer.Service` skips closed-account checks on 5 verbs; `SetStatus`/`SetLegStatus` un-void transfers; `Restore` overwrites live/reconciled transfers** *(fixed on `fix/transfer-verb-guards`: `checkOpen` is the one closed-account guard of the package; `checkMutable` calls it for both accounts, so `Delete`, `Void`, `Update` and `Reverse` refuse a transfer with a closed account on either side with `account.AccountClosedError` (the TUI freezes only the register it shows, so a transfer to a closed account could be voided or deleted from the open side, which changed the closed account's balance). `SetLegStatus` writes one leg, so it checks only that leg's account: the open side of a transfer to a closed account must still clear, or the open account could not be reconciled. `SetLegStatus` sets only cleared and uncleared (`LegStatusError` for void, reconciled or an invalid value; no production caller sent another) and refuses a transfer with a void leg (`VoidLegError`). `Restore` checks its snapshots first (two, on two different rows, non-zero, equal and opposite, cleared or uncleared), then refuses a transfer whose legs are not both void (`NotVoidError`) or that has a closed account. `SetStatus` had only test callers and was deleted (dead-code policy), which removed its un-void bug. From the PR review: `Create` and `Update` also write only cleared or uncleared (`guardSpec` calls `checkLegStatus`; they accepted reconciled, and a transfer written so could not be edited back; no production caller sent it). `Delete` refuses a void transfer (`VoidLegError`), as `transaction.Service.Delete` refuses a void row: it accepted one, and `Recreate`, the undo of `Delete`, then refused the $0 legs (the TUI refuses to delete a void row, so only a direct service call reached it). `checkLive` went into `checkMutable`, which all four verbs now share. `Restore` refuses a share transfer with `ShareTransferError`, as the other verbs do. No migration: the schema does not change. Tests: `TestVerbs_ClosedAccount_Property` (every verb, the four shapes, each set of closed accounts), `TestSetLegStatus_StatusMachine_Property` (each pair of leg statuses a shape can have, each leg, each status asked for; a refused call writes nothing, and no call changes the number of void legs), `TestRestore_Property` (five transfer states, eleven snapshot sets, three closed sets), `TestCreateUpdate_StatusGuard_Property` (the four shapes, six statuses), `TestDelete_UndoableWhenAllowed_Property` (each pair of leg statuses a shape can have; `Delete` refuses a reconciled or void leg and writes nothing, and `Recreate` gives back every transfer it deletes), and `TestVerbs_RefuseShareTransfers` now covers `Void` and `Restore`)*
  - **Files:** `internal/transfer/write.go:151-362`
  - **Issue:** `Delete`, `Void`, `SetStatus`, `SetLegStatus`, and `Restore` never check `IsClosed()`. `SetStatus`/`SetLegStatus` allow changing a voided `$0` transfer to `cleared` (and `SetLegStatus` can leave legs mismatched `cleared`/`void`). `Restore` never checks that legs are actually `void`, distinct (`legs[0].RowID != legs[1].RowID`), or valid/non-zero/equal-and-opposite.

- [x] **HIGH-03: `transfer.Service.assembleSplitLine` hardcodes `CategoryID.Valid = true` with `NilID` for uncategorized splits** *(fixed on `fix/split-line-uncategorized`: `transaction.Split.NullableCategoryID` gives a split's category in nullable form. The nil ID, which is how a split keeps "no category", gives an unset value. `assembleSplitLine` uses it for the split leg and for the transfer. It replaces the private `splitCategoryNullable`, so the `transaction` and `transfer` packages use one conversion. No production caller read the bad value yet (every verb, the CLI and the TUI refuse a split line), but a valid nil ID names a category that does not exist. No migration: the schema does not change. Tests: `TestSplitLine_Category_Property` walks a categorized and an uncategorized line, a bank and an investment target, money out and in, through `Get` and `Resolve`: the transfer and the split leg carry the line's category, a bank counterpart carries the same, an investment counterpart carries none, and no category is valid with the nil ID. `TestSplitNullableCategoryID_Property` (`testing/quick`) checks the method on any ID and on the nil ID)*
  - **Files:** `internal/transfer/read.go:268, 303`
  - **Issue:** Every uncategorized split-line transfer returns `CategoryID{ID: NilID, Valid: true}` instead of `Valid: false`.

- [x] **HIGH-04: `transfer.Service.LinkExisting` & `transferlink` allow orphaning transfers, linking void/split/closed/mismatched rows, and assigning system categories** *(fixed on `fix/link-existing-guards`: `LinkExisting` reads both rows in its transaction and runs `guardLink` before any write, in a fixed order: neither row has a `transfer_id` or a `transfer_account_id` (a leg of another transfer, whose partner the link orphaned, or the counterpart of a split's transfer line), is void, has splits (`NotLinkableError`, with the row and the reason), has a system category (`transaction.SystemCategoryTransferError`), or is in an investment account (`NotLinkableError`); neither account is closed (`account.AccountClosedError`); the accounts differ; and the amounts are not zero (`InvalidAmountError`) and are equal and opposite (`UnmatchedAmountsError`). Reconciled rows and rows dated before the opening date are still linked: a link moves no money and changes no date. `LinkExisting` lost its `categoryID` parameter and decides the pair's one category from the rows as they are in its transaction (`linkCategory`: the outflow row's, else the inflow row's, the rule `transferlink.linkOne` applied to the rows as the scan read them; from the PR review, that stale choice was written over a row re-categorized after the scan). `transferlink.FindUnlinked` skips a row with a system category: a Value Adjustment in an asset account, paired with a payment of the same amount, was a clean candidate, and the link put the system category on both legs. That was the path a user could reach; the others needed a direct call, or a row that changed after the scan, because `linkOne` checked the candidate's structs as the scan read them. `linkOne` now only calls the Linker, and leaves the candidate's structs as they are (no caller read them after the link); the LOW-04 part in this package went with it: the unused `db` field (`NewService` takes the category repository in its place) and the rollback that wrote back values it had never changed. No migration: the schema does not change. Tests: `TestLinkExisting_RowGuards_Property` (each pair of nine row states, From by To: plain, reconciled, before the opening date, void, a transfer leg, a split-line counterpart, a split parent, an investment account, a closed account; a refusal writes nothing, and a link gives a bank↔bank transfer of the two rows, each with its own date and status, that the other verbs can change unless a leg is reconciled), `TestLinkExisting_AmountsAndCategories_Property` (five pairs of amounts by both rows' categories), `TestFindUnlinked_SkipsSystemCategoryRows`, `TestLink_StaleCandidate_Refused` (a row voided, linked, split, edited or given a system category, or its account closed, after the scan), `TestLink_CategoryFromRowsAtLink`)*
  - **Files:** `internal/transfer/write.go:415-452`, `internal/transferlink/transferlink.go:206-254`
  - **Issue:** Doesn't verify `!fromRow.IsTransfer() && !toRow.IsTransfer()`, `!IsVoid()`, equal-and-opposite non-zero amounts, zero splits, open accounts, or `ValidateTransferCategory`.

- [x] **HIGH-05: Cross-currency transfers and transfer-linking have zero currency validation** *(fixed on `fix/cross-currency-transfers`: one rule, `account.CheckTransferCurrency`, refuses a transfer between two accounts that keep different currencies with `account.CurrencyMismatchError` (codes are compared without case: validation accepts "usd"). tmoney has no exchange rates, and a transfer writes one amount on both sides. Every door that makes a transfer runs it before any write: `transfer.Service.Create`, `ReplaceWithTransfer` and `Update` (new step 5 of `guardSpec`), `LinkExisting` (new step 8 of `guardLink`), a split's transfer line in `transaction.Service.CreateWithSplits` and a line that `ReplaceSplits` adds or moves (`ensureLineCurrencies`), `investment.Service.TransferShares` (the basis moves as one amount), and `scheduled.Service.Create` and `Update`. `transferlink.FindUnlinked` pairs only rows of one currency, so a row in another currency no longer makes a same-currency pair ambiguous either. Found along the way: `account.Service.Update` and `transfer.Service.ChangeAccountType` changed a currency under existing transfers; they now refuse a change that leaves a transfer, a void one, a split line or a schedule between two currencies (`account.Repository.CheckCurrencyChange`, `account.CurrencyChangeError`), and allow one that makes such a transfer right. `TransferShares` rewrote the positions (its heals commit on their own) before it checked the accounts, so a refused share transfer wrote; the heals now run after the checks. A transfer saved between two currencies before the fix can still be deleted, and `Recreate` and `RecreateWithSplits` (the undos of a delete) skip the currency check, so the undo writes it back and does not stay on top of the undo stack; an edit of it is refused, and an edit of a split's other lines keeps its line. `AutoPost` skips such a schedule with a reason, as it skips a closed account: the post was refused, and that aborted the batch. No migration: the schema does not change, and a file that already holds such a transfer keeps it. Tests: `TestTransferCurrency_EveryWritePath_Property` (13 write paths by 6 currency pairs: a write succeeds when the accounts keep one currency, else it is refused, names the From side first and writes nothing), `TestCurrencyChange_Property` (10 kinds of link by each side), `TestChangeAccountType_RefusesCurrencyChange`, `TestLegacyCrossCurrencyTransfer_Property` (four shapes: the edit refused, the delete undone), `TestLegacyCrossCurrencySplitLine`, `TestAutoPost_SkipsCrossCurrencySchedule`, `TestFindUnlinked_OneCurrencyOnly`)*
  - **Files:** `internal/transfer/guards.go:49-94`, `internal/transaction/service_transfer_line.go:32-68`, `internal/transferlink/transferlink.go:131-158`
  - **Issue:** Moving `100` from USD to JPY writes `-$100` and `+¥100` at 1:1; `transferlink.FindUnlinked` matches `-$100 USD` and `+€100 EUR` as a "Clean" auto-link pair.

- [ ] **HIGH-06: `transfer.Service.ReplaceWithTransfer` allows replacing a reconciled investment transaction (and reads outside tx)**
  - **Files:** `internal/transfer/create.go:135-168`

- [ ] **HIGH-07: `transaction.Service.Update` reverse-cascade is non-transactional and violates split/parent invariants**
  - **Files:** `internal/transaction/service_crud.go:51-137`
  - **Issue:** Updates `parentSplit` and `transaction` in separate autocommitted statements; doesn't check parent closed/void; allows setting `CategoryID` on a split transaction (double counting in reports); doesn't propagate date/account edits on a split parent to transfer-line counterparts.
  - **Found while fixing HIGH-05:** an account change of a split parent, or of a transfer line's counterpart, also skips the currency rule (`account.CheckTransferCurrency`), so it can leave a line between two currencies. Refuse the account change of such a row, or check the currency when it moves.

- [ ] **HIGH-08: Split-line counterparts bypass target `OpeningDate` and closed-account freeze; `ValidateTransferCategory` never enforced on splits; `AddSplit` broken for transfer lines**
  - **Files:** `internal/transaction/service_transfer_line.go:32-68, 159-339`, `internal/transaction/service_splits.go:21-131, 285-366`
  - **Issue:** Regular targets skip `ValidateTransactionDate`; edit/delete cascades skip `ensureAccountOpen` and `IsVoid`; `ValidateTransferCategory` is never called in `internal/transaction/`; `CreateWithSplits`/`ReplaceSplits` allow splits on transfers; ~~`AddSplit` skips all transfer-line logic and persists before checking split total mismatch~~ *(`AddSplit` deleted with CRIT-11)*.

- [ ] **HIGH-09: `transaction.Repository.GetByBankReferenceID` swallows all DB errors as not-found**
  - **Files:** `internal/transaction/transaction_repository.go:482-484`
  - **Issue:** Returns `(nil, nil)` on *any* error, not only `sql.ErrNoRows`, risking duplicate OFX imports on DB errors.

- [ ] **HIGH-10: `account.Repository.DeleteBlocker` misses `transaction_splits.transfer_account_id`; `CountLedgerRows` misses `reconciliation_sessions`**
  - **Files:** `internal/account/account_repository.go:413-418, 458-476`, `internal/transfer/ledger_move.go:145-154`
  - **Issue:** Deleting an account can leave dangling `transaction_splits.transfer_account_id`; converting a 0-txn account with an `in_progress` reconciliation session to investment strands that session permanently.

- [ ] **HIGH-11: Nil-pointer panics on nil optional dependencies/inputs**
  - **Files:** `internal/transaction/service_validation.go:24-32` (`s.accountRepo == nil`), `internal/transfer/ledger_move.go:217-220` (`plan == nil`)

### Investments & Prices

- [ ] **HIGH-12: Duplicate `LotID` entries in `lotAllocations` bypass share validation and corrupt lot balances**
  - **Files:** `internal/investment/trades.go:237-285`, `internal/investment/trades_income.go:231-280`, `internal/investment/transfer_shares.go:96-196`
  - **Issue:** Validates each allocation against a fresh `GetByID` copy and writes them sequentially, allowing selling 16 shares from a 10-share lot via `[{L1, 8}, {L1, 8}]`.

- [ ] **HIGH-13: `EnableLots` and `DisableLots` are not atomic (missing `runInTx`)**
  - **Files:** `internal/investment/backfill.go:213-220, 337-360`
  - **Issue:** Mid-operation failure leaves partial lots committed while `TrackLots` stays `false` (blocking retry), or destroys all tax lots before `RebuildPositions` fails.

- [ ] **HIGH-14: Same-day replay ordering breaks after `UpdateBuy` (`CreatedAt` changes)**
  - **Files:** `internal/investment/rebuild.go:82-88, 262-267`, `internal/investment/backfill.go:118-123`, `internal/investment/total_return.go:281-286`, `internal/investment/performance.go:159-166`
  - **Issue:** `UpdateBuy` deletes and inserts a new row with fresh `CreatedAt`. Same-day sorts use `CreatedAt ASC` only, so a same-day sell now replays *before* the edited buy and fails with insufficient shares. Order share-additions before share-removals on the same date.
  - **Share-transfer part fixed in PR #151:** `UpdateTransferShares` keeps the original `CreatedAt` when the date is unchanged, so an edited transfer keeps its place among that day's rows.
  - **Edit part fixed with CRIT-06:** `UpdateBuy`, `UpdateSell`, `UpdateReinvestDividend` and `UpdateFeeLiquidation` also keep the original `CreatedAt` when the date is unchanged (`editPlace`). An edit that moves a row to a new date still goes after that date's rows, so a same-day sell on the new date can still be refused.

- [ ] **HIGH-15: Stale `investment_positions` rows on lot-tracking accounts break `security.Service.Hide`, `SharesBySecurity`, and `Split.adjustPositions`**
  - **Files:** `internal/investment/rebuild.go:90-121`, `internal/security/security_service.go:206-214`, `internal/investment/queries.go:101-181`, `internal/investment/corporate_action_split.go:143-151`
  - **Issue:** `RebuildPositions` populates `investment_positions` even when `TrackLots == true`, but lot sells/transfers/mergers never clear it — leaving phantom shares once all lots are closed.

- [ ] **HIGH-16: Non-lot `Split` miscalculates a 2nd split and back-dated splits after a sell**
  - **Files:** `internal/investment/corporate_action_split.go:148-173`, `internal/investment/queries.go:202-227`
  - **Issue:** `netSharesHeldAsOf` sums raw transactions without earlier splits (two 2:1 splits on 10 shares yield 30 instead of 40); back-dated splits spread remaining cost over post-split shares incorrectly.

- [ ] **HIGH-17: `reverseSpinOff` inflates untouched lot-tracked positions and deletes non-transaction prices; `Merger`/`SpinOff` lack `source != target` & date-scoping**
  - **Files:** `internal/investment/corporate_action_reversal.go:125-205`, `internal/investment/corporate_action_merger.go:25-28, 132-169`, `internal/investment/corporate_action_spinoff.go:21-28, 84-131`

- [ ] **HIGH-18: Cash `Update*` methods do not verify old transaction type (and edit methods reset `Status` to `pending`)**
  - **Files:** `internal/investment/edit.go:65-404`
  - **Issue:** Passing a `buy`/`sell`/`exchange` ID to `UpdateDividend`/`UpdateDeposit`/etc. deletes the row without reversing lots/positions. Also `healInOwnTx` only heals the *new* `(accountID, securityID)` when account/security changes, and every `Update*` resets cleared status to `pending`.

- [ ] **HIGH-19: `performance.go` calculation bugs (post-spinoff buys cut, wrong annualization gate / `+Inf`, `solveXIRR` bracket overflow to `NaN`)**
  - **Files:** `internal/investment/performance.go:124, 137-141, 217-226, 289-315`

- [ ] **HIGH-20: `SmartCompute` accepts `<= 0` total/price and `< 0` commission; `listEverHeldSecurities` omits `TransactionTypeExchange`**
  - **Files:** `internal/investment/computation.go:40-78`, `internal/investment/total_return.go:357-385`, `internal/investment/valuation_service.go:163-174`

- [ ] **HIGH-21: `price.Service.RefreshPrices` checks `GetCurrentPrice(today)` instead of `GetBySecurityAndDate(quote.Date)`**
  - **Files:** `internal/price/refresh.go:140-170`
  - **Issue:** Overwrites yesterday's manual/transaction price with `SourceAPI` whenever today already has a price on file.

### Scheduled, Reconciliation & Reports

- [ ] **HIGH-22: `reconciliation.Service.CalculateClearedTotal` & `FinishReconciliation` do not check `txn.AccountID == accountID`, `status != 'void'`, or closed accounts**
  - **Files:** `internal/reconciliation/reconciliation_service.go:218-222, 238-302, 383-417`
  - **Issue:** Passing another account's transaction ID folds its amount into `clearedTotal` and permanently marks it `reconciled`; `FinishReconciliation` can also mutate a closed account.

- [ ] **HIGH-23: `scheduled` `postOccurrenceSingle` bypasses `transaction.Service.Create`**
  - **Files:** `internal/scheduled/post_occurrence.go:64-85`
  - **Issue:** Writes directly via `txnRepo.Create`, bypassing `opening_date`, zero-amount, and non-investment-account guards.

- [ ] **HIGH-24: Variable-amount estimation includes `void` transactions (`$0`) and writes unrounded sub-cent amounts (`-100.3333`)**
  - **Files:** `internal/scheduled/estimate.go:54-68`, `internal/scheduled/auto_post.go:256-286`
  - **Issue:** Voided `$0` rows drag down the average, and unrounded `Div()` writes 4-decimal amounts so bank reconciliation can never hit `$0.00`.

- [ ] **HIGH-25: `scheduled.Repository.ListDue` uses DuckDB `CURRENT_DATE` (UTC) instead of local `types.Today()`**
  - **Files:** `internal/scheduled/scheduled_repository.go:256`

- [ ] **HIGH-26: `scheduled.Service.AutoPost` drops `AutoPostSummary` on a mid-batch hard error**
  - **Files:** `internal/scheduled/auto_post.go:121-219`
  - **Issue:** Earlier candidates already committed in separate transactions are never reported or pushed onto the undo stack, and remaining candidates are skipped.

- [ ] **HIGH-27: `report.SpendingByCategory*` mixes currencies and binds raw local `time.Time` (dropping boundary days)**
  - **Files:** `internal/report/report_service.go:226-306`, `internal/report/report.go:47-65`
  - **Issue:** Sums USD and JPY together without grouping by `a.currency`; binds raw `time.Time` against `DATE` columns (timezone shift drops start or end boundary day outside UTC).

- [ ] **HIGH-28: `NetWorthReport` double-counts future-dated register↔investment transfers and disagrees with `AccountFigures`**
  - **Files:** `internal/report/report_service.go:92-175`, `internal/report/account_figures.go:52-121`, `internal/investment/queries.go:31-45`
  - **Issue:** With `post_lead_days > 0`, `registerBalancesAsOf(today)` excludes the future register leg while `cashBalanceOf` includes the future investment leg, inflating/deflating Net Worth.

### Import/Export & Undo

- [ ] **HIGH-29: `imexport.ImportService.Preview` mutates the database during dry-run**
  - **Files:** `internal/imexport/import_service.go:186-187, 369-381`, `internal/imexport/adapters.go:62-63`
  - **Issue:** Calls `ResolveOrCreate` during preview, inserting unseen payees into `payees` before confirmation or on Cancel.

- [ ] **HIGH-30: `imexport.WriteCSV` defers `writer.Flush()` after `return writer.Error()`**
  - **Files:** `internal/imexport/csv.go:240-269`
  - **Issue:** Silently discards flush errors on buffers < 4 KiB or final flush failures.

- [ ] **HIGH-31: `imexport.ParseCSV` greedy split folding double-counts splits; exporting transfer-line splits breaks CSV round-trip**
  - **Files:** `internal/imexport/csv.go:114-176, 220-234`, `internal/imexport/export_service.go:251-269`

- [ ] **HIGH-32: `imexport.ParseOFX` slices `content` with `strings.ToUpper` byte offsets (Unicode corruption/panic) and uses 64 KiB `bufio.Scanner` limit**
  - **Files:** `internal/imexport/ofx.go:17-27, 116-192`

- [ ] **HIGH-33: `imexport.ImportService.Execute` bugs (`ImportActionMatch` on transfers/reconciled, wrong `Updated` count, dropped splits, always returns `nil`)**
  - **Files:** `internal/imexport/import_service.go:277-347, 376-389, 428-447`

- [ ] **HIGH-34: `undo.VoidTransferCommand.Execute()` appends to `c.snapshots` without resetting → Undo after Redo always fails**
  - **Files:** `internal/undo/transfer.go:188-205`

- [x] **HIGH-35: `undo.DeleteTransferCommand` fails on voided transfers; `EditTransferCommand` & `DeleteTransferCommand` lose per-leg statuses** *(fixed on `fix/transfer-leg-status-kept`: `transfer.Edit` has `FromStatus` and `ToStatus` in place of one `Status`, and an empty one keeps that leg's status. `Update` wrote the From leg's status over the To leg, so an edit, and the undo of an edit, cleared or un-cleared a side that nobody touched; each side of a transfer clears on its own. `EditTransferCommand.Undo` writes back each leg's own status. The TUI edit dialog shows and sets the status of the leg it was opened from (it showed the From leg's status from either register), `transfer edit --status` sets the leg that `--txn-id` names, and a scheduled post sets both legs, which it has just written. `transfer.Service.Reverse` had the same bug and only test callers, so it was deleted (dead-code policy), as was the CLI's `resolvedTransfer.investmentTxnID`, which nothing read. The voided-transfer part was fixed with HIGH-02: `Delete` refuses a void transfer, so the command never deletes one that its undo cannot write back. No migration: the schema does not change. Tests: `TestUpdate_LegStatus_Property` (the four shapes, each pair of live leg statuses, each pair of statuses asked for, and an invalid status on either side, which writes nothing), `TestEditTransferCommand_LegStatus_Property` (the same space through a `Manager`: the edit, its undo and its redo), `TestTransferEdit_StatusIsTheOpenedLegs` (TUI, from each leg, with and without a status change) and `TestTransferEdit_StatusSetsTheNamedLegOnly` (CLI). `TestCreateUpdate_StatusGuard_Property` of HIGH-02 is now `TestCreate_StatusGuard_Property`)*
  - **Files:** `internal/undo/transfer.go:88-160`
  - **`DeleteTransferCommand` per-leg status part fixed with CRIT-14:** its undo re-creates the transfer with `transfer.Service.Recreate(before)`, which gives each leg back its own status.

- [ ] **HIGH-36: Non-atomic multi-step Undo/Redo commands (`PostScheduledTransfer`, `PostScheduledTransactionWithEdits`, `AutoPost`, `DeletePayee`, `CompoundCommand.Undo`)**
  - **Files:** `internal/undo/scheduled_transaction.go:183-255, 325-335`, `internal/undo/auto_post.go:56-100`, `internal/undo/payee.go:121-135`, `internal/undo/command.go:49-56`
  - **`AutoPost` part fixed with CRIT-14:** `AutoPostCommand.Undo` and its redo each run in one `WithTx`.

### CLI & TUI

- [ ] **HIGH-37: Data races mutating live `*scheduled.Transaction` and `*importDialogState` inside Bubbletea `tea.Cmd` goroutines**
  - **Files:** `internal/tui/scheduled_dialog_app.go:58,64,351,427`, `internal/tui/scheduled_dialog_submit.go:227-274,402-404`, `internal/tui/scheduled_transfer_dialog.go:395-419`, `internal/tui/paycheck_wizard_app.go:283-284`, `internal/tui/loan_wizard_submit.go:428-431`, `internal/tui/import_dialog.go:358-457`
  - **Issue:** Mutates live UI-referenced structs on background goroutines while `View()` reads them; failed saves also corrupt in-memory display state.

- [ ] **HIGH-38: Missing `fileOf` tags and per-view request IDs allow cross-DB state pollution & out-of-order async overwrites**
  - **Files:** `internal/tui/refresh_prices.go:19-22,85-100`, `internal/tui/create_category_dialog.go:135-137,277-327`, `internal/tui/import_dialog.go:78-83`, `internal/tui/link_transfers_dialog.go:22-26`, `internal/tui/account_dialog.go:42-45`, `internal/tui/app.go:606-608`, `internal/tui/reconciliation_view.go:300-317,598`, `internal/tui/portfolio_view.go:93-150,653-666`

- [ ] **HIGH-39: `reloadAfterRestore` fails to close open dialogs; `switchDatabase` & `reloadAfterRestore` leave stale view state**
  - **Files:** `internal/tui/backup_dialog.go:222-250`, `internal/tui/file_dialog.go:536-553`

- [ ] **HIGH-40: Nil-pointer panic in `submitPriceDialog` when background price refresh finishes while dialog is open**
  - **Files:** `internal/tui/price_view.go:299-301`, `internal/tui/price_dialog.go:115,208`

- [ ] **HIGH-41: Unreachable `Esc` handler in `ViewPortfolio` breaks exiting Lot Detail mode**
  - **Files:** `internal/tui/app.go:552-587`, `internal/tui/portfolio_view.go:576-592`

- [ ] **HIGH-42: TUI investment editing bugs (pre-reverse `ListOpenLots` fails edits; cleared status reset to pending; silent corruption on hidden securities, closed accounts, unlisted currencies, `%.2f` truncation)**
  - **Files:** `internal/tui/investment_sell_dialog.go:105,142-166,300-376`, `internal/tui/investment_transfer_shares_dialog.go:148-184,335-352`, `internal/tui/investment_buy_dialog.go:132,162-163`, `internal/tui/investment_dividend_dialog.go:139,162-163`, `internal/tui/investment_fee_liquidation_dialog.go:83,112-113`, `internal/tui/account_dialog.go:255`, `internal/tui/price_dialog.go:75`, `internal/tui/security_view.go:530-538`

- [ ] **HIGH-43: `tmoney reconcile mark` is a no-op that persists nothing**
  - **Files:** `internal/cli/reconcile/mark.go:63-92`, `internal/cli/reconcile/finish.go:71-88`

- [ ] **HIGH-44: `--category "Parent:Subcategory"` is broken in `transaction add/edit` and `scheduled add/edit`**
  - **Files:** `internal/cli/transaction/edit.go:245-260`, `internal/cli/scheduled/edit.go:250-265`

- [ ] **HIGH-45: Tilde (`~/...`) paths broken in `launchTUI`, `tmoney db backup/restore`, and TUI import dialogs**
  - **Files:** `internal/cli/tui.go:56-71,84`, `internal/cli/db/backup.go:50,56`, `internal/cli/db/restore.go:52,60`, `internal/tui/price_import_dialog.go:80`, `internal/tui/import_dialog.go:424`

---

## Medium — Edge-Case Correctness, Precision, and UX Bugs

- [ ] **MED-01: `portfolio_holdings` SQL view returns `NULL` instead of `0` when no `investment_positions` row exists**
  - **Files:** `internal/db/migrations/034_account_type_hsa_investment.sql:270-280` (`COALESCE` is inside scalar subquery rather than wrapping it)
- [ ] **MED-02: `db.DB.SetMetadata` and `db.DB.Reindex` run outside `txMu` / `WithTx`; `db.Create` leaks `conn` if `reconnect()` fails before `old.Close()`**
  - **Files:** `internal/db/connection.go:303-306, 923-945`, `internal/db/reindex.go:37-78`
- [ ] **MED-03: `types` edge cases (`Quantity.Scan` missing `int64`, `Nullable*.Scan` sets `Valid = true` on scan error, `MaxLength`/`MinLength` count bytes instead of runes, `ServiceValidationError` missing `Unwrap()`)**
  - **Files:** `internal/types/types.go:390-427, 662-776`, `internal/types/validation.go:87-100, 303-309`
- [x] **MED-04: `category.Repository.Update` allows self-parent cycles, 3-level hierarchies, parent/child type mismatch; `Service.Update` allows setting `IsSystem = true`; `Delete` misses `scheduled_split_items` & `payees.default_category_id` guard** *(fixed on PR #143 alongside CRIT-01)*
  - **Files:** `internal/category/category_repository.go:288-303, 337-420`, `internal/category/category_service.go:494-509`
- [ ] **MED-05: `payee.Service` auto-create methods skip `validatePayee`**
  - **Files:** `internal/payee/payee_service.go:103-145, 187-204`
- [ ] **MED-06: `transaction.Repository.Search` misses split categories & truncates 4th decimal place via `CAST(? AS DECIMAL)`**
  - **Files:** `internal/transaction/transaction_repository.go:570-606`
- [ ] **MED-07: `transaction.Service.RestoreVoidedTransaction` skips closed-account & amount/status validation; `transfer.Service.Recreate` allows duplicate live legs**
  - **Files:** `internal/transaction/service_status.go:133-153`, `internal/transfer/write.go:369-402`
- [ ] **MED-08: `account.Service` missing `WithTx` on `Update`/`Close`, unguarded `OpeningDate`/`Active`/`ClosedDate` mutations, `GetBalance` wraps `sql.ErrNoRows` instead of `NotFoundError`**
  - **Files:** `internal/account/account_service.go:85-93, 171-217`, `internal/transfer/ledger_move.go:255`
- [ ] **MED-09: Split ratios use `float64` (`NewFromFloat`) and ~15 investment sites use reciprocal-first `a.Mul(1 / b)` instead of `a.Div(b)`**
  - **Files:** `internal/investment/corporate_action_split.go:28-29,239-240`, `internal/investment/corporate_action.go:292-295`, ~~`internal/investment/computation.go:18-19`~~ *(fixed with CRIT-07)*, `internal/investment/position.go:69`, `internal/investment/holdings.go:104-105,227-228`
- [ ] **MED-10: `CorporateActionService.DeleteAction` ignores later corporate actions; `ParseSplitRatio` accepts trailing garbage & 1:1 no-ops; `SetClearedStatus` uses full-row `Update`**
  - **Files:** `internal/investment/corporate_action_reversal.go:219-244`, `internal/investment/corporate_action.go:194-243`, `internal/investment/investment_service.go:143-157`
- [ ] **MED-11: `price` edge cases (`BulkImport` non-transactional, `YahooProvider` unescaped ticker / missing `Regular.End > 0` / intraday leak in `FetchQuoteOn`, timezone `NotFutureDate` rejects Asian/Australian closed quotes, `ListIncomeOnlyTransactionPrices` consecutive fallback, `security.Service.Resolve` swallows DB errors)**
  - **Files:** `internal/price/price_service.go:122-137`, `internal/price/yahoo_provider.go:113,219,252`, `internal/price/refresh.go:161-169`, `internal/investment/price_cleanup.go:58-73`, `internal/security/security_service.go:118-130`
- [ ] **MED-12: `reconciliation.StartReconciliation` deletes active session before validation & outside tx; `ReopenSession` allows two concurrent `in_progress` sessions**
  - **Files:** `internal/reconciliation/reconciliation_service.go:108-126, 363-377`, `internal/undo/reconciliation.go:75-83`
- [ ] **MED-13: `scheduled` validation & tx gaps (`Update` skips `ensureNoClosedAccounts`, `Delete` non-transactional across splits+parent, `Create`/`Update` allow unsupported `inv↔inv` categories & system categories on transfer splits, `Validate` skips `SecondaryDayOfMonth`/`Interval` on semimonthly/zero `EndDate`, `FindLoanSchedule` returns completed schedules)**
  - **Files:** `internal/scheduled/scheduled_service.go:151-233`, `internal/scheduled/validation.go:34-106`, `internal/scheduled/scheduled.go:475-476,530-564,690-712`, `internal/scheduled/loan_projection.go:19-33`
- [ ] **MED-14: `loan.Project` can emit payment #1 before `nextDate` & breaks on `dayOfMonth == 0`; `SplitPayment`/`BuildLoanSnapshot` lack `owed <= 0` / `apr < 0` guards**
  - **Files:** `internal/loan/loan.go:93-115, 163-195, 237-252`, `internal/scheduled/loan_build.go:51-109`
- [ ] **MED-15: `undo` edge cases (transfer Undo/Redo mints new IDs breaking stacked commands; `Merge*` commands wedge `Manager.Undo()`; `DeleteTransactionCommand.Undo()` applies payee default category onto uncategorized txns)**
  - **Files:** `internal/undo/transfer.go:40-55,154-160`, `internal/undo/category.go:148-152`, `internal/undo/payee.go:169-173`, `internal/undo/transaction.go:134-139`
  - **`DeleteTransferCommand` part fixed with CRIT-14:** its undo re-creates both legs under their own row IDs. A redo of `CreateTransferCommand` still mints a new `transfer_id`.
  - **`DeleteTransactionCommand` part fixed with CRIT-15:** its undo writes the row back through `RecreateWithSplits`, so an uncategorized row does not get its payee's default category, and each transfer line's counterpart comes back under its own row ID.
- [ ] **MED-16: `imexport` edge cases (`TransferAccount` ignored on import; UTF-8 BOM breaks CSV headers; `ParseOFX` doesn't unescape XML entities; `ParseQIF` zeroes bad splits & misparses multi-section QIF; `WriteQIF` allows newline injection; `ExportService` uses `Float64()` & loses multi-account QIF ownership; `Matcher` matches void txns & punctuation-only payees)**
  - **Files:** `internal/imexport/import_service.go:393-450`, `internal/imexport/csv.go:42-86`, `internal/imexport/ofx.go:53-54,159-199`, `internal/imexport/qif.go:127-142,247-295,330-382`, `internal/imexport/export_service.go:116-156,215,266`, `internal/imexport/matcher.go:125-129,346-361`
- [ ] **MED-17: `config` & `applog` hardening (`config.Save` uses fixed `.tmp` without `Sync()` and world-readable perms; `config.go` imports `"testing"` with unsynchronized `saveDisabled`; `applog.Append` ignores `Close()` error and allows newline injection)**
  - **Files:** `internal/config/config.go:8,18,126-174`, `internal/applog/applog.go:36-49`
- [ ] **MED-18: `chart` & `termimg` edge cases (`chart.Pie` allocates before checking `w <= 0 || h <= 0` and produces `NaN` on zero-sum slices; `termimg.Placement` can return `cols == 0`; `Probe` busy-spins on PTY EOF)**
  - **Files:** `internal/chart/pie.go:28-31,109-138`, `internal/termimg/termimg.go:165-171`, `internal/termimg/probe_unix.go:38-55`
- [ ] **MED-19: TUI & CLI usability/state bugs (empty dir traps file browser; `applyScheduledDueCount` wipes statusbar notifications; Dashboard `"in 0 days"` UTC-midnight bug; stuck in `ViewReconciliation` on load error; `price_import_dialog` hardcodes `"USD"`; closed-account transfer names vanish in Register/Reconciliation; `portfolio_view.go:495` nil `valuation` deref; `switchDatabase` keeps `prevDB` exclusively locked and skips its quit backup; `cmdutil.OpenServices` writes auto-post to `os.Stdout` and mutates DB on read-only CLI commands)**
  - **Files:** `internal/tui/file_dialog.go:489-502,640-643`, `internal/tui/scheduled_view.go:465-511`, `internal/tui/dashboard_view.go:684,693`, `internal/tui/reconciliation_view.go:233,519-521`, `internal/tui/register_view.go:104`, `internal/tui/price_import_dialog.go:102`, `internal/tui/portfolio_view.go:495`, `internal/cli/cmdutil/services.go:47-53`
- [ ] **MED-20: Per-share amounts are stored at 4 decimal places, so a sub-cent price loses cost basis**
  - **Files:** `internal/db/migrations/034_account_type_hsa_investment.sql` (`price_per_share`, `cost_per_share`, `average_cost_per_share` are `DECIMAL(19, 4)`), `security_prices.price` (`DECIMAL(19, 4)`), `internal/investment/computation.go` (`checkStorableCost`)
  - **Issue:** A buy of 1,000,000 shares for $150 has a price of $0.00015, which is stored as $0.0002, so the lot's basis becomes $200. A price that rounds to $0 is refused since CRIT-16 (`UnstorableCostBasisError`), but any other price with more than 4 places is rounded. Found while fixing CRIT-16. Widen the per-share columns (and `security_prices.price`) with a migration, or keep a lot's total cost and derive the per-share cost from it.

---

## Low — Minor Bugs & Cleanup

- [ ] **LOW-01:** `category.Service.seedCategory` skips children if parent already exists (`internal/category/category_service.go:253-288`).
- [ ] **LOW-02:** `payee.Repository.FindPayeeByPattern` matches in alphabetical `pattern` order instead of specificity (`internal/payee/payee_repository.go:403-438`).
- [ ] **LOW-03:** `transfer.Service.Delete` allows deleting void transfers & `Void` omits `"**VOID**"` memo, diverging from `transaction.Service` (`internal/transfer/write.go:263-264,341-362`).
- [ ] **LOW-04:** `transaction.Split.Validate` doesn't validate `PaycheckSection` enum; ~~`transferlink.Service` has unused `db` field & dead rollback code~~ *(removed with HIGH-04)*.
- [ ] **LOW-05:** `backup.enforceRetention` aborts loop on first `os.Remove` error (`internal/backup/backup.go:550-557`).
- [ ] **LOW-06:** `report.SpendingByCategory` doesn't deterministically sort `Subcategories` (`internal/report/report_service.go:391-403`).
- [ ] **LOW-07:** Swallowed DB errors in `investment/holdings.go:266-280`, `queries.go:71-74`, `auto_price.go:30-38`; unescaped SQL `LIKE` wildcards in `security_service.go:247-257`; stale `UnsupportedReversalError` text; ~~dead `CanHide()`/`CanDelete()` methods~~ *(removed with CRIT-13)*.
- [ ] **LOW-08:** TUI/CLI polish: `menubar.go` uses `len(label)` instead of `lipgloss.Width`; `corporate_action_history.go:390` unclamped `a.height - 10`; `MenuActionDashboard` skips reload; `afterAccountDialogSave` doesn't reload investment views; `ViewSecurities` search resets on reload; `afterLoanWizardSave` always prints `"Loan created."`; `cli/price/import.go` drops `hiddenSkipped` from summary; `cli/export.go` stale error message & deferred `Close()` ignoring error; `cli/report/spending.go` doesn't reject conflicting period flags.

---

## Architectural & Idiomatic Go Improvements

- [ ] **ARCH-01: Thread `context.Context` end-to-end (`db.Queryer`, `WithTx`, repositories, services, `price.Provider`)**
  - Enables cancellation and deadlines for long queries (`transferlink`, reports), HTTP price refreshes (`time.Sleep` + `http.Client`), and TUI background `tea.Cmd`s on view/DB switch or SIGHUP.
- [ ] **ARCH-02: Replace `WHERE CAST(id AS VARCHAR) = ?` with `WHERE id = CAST(? AS UUID)` & fix N+1 queries**
  - Unblocks DuckDB ART index lookups across repositories; batch `transferlink.FindUnlinked` (currently N+1 + O(N²)) and `ValuationService.GetAccountValuation` (currently 10+ scans of `investment_transactions` + duplicate `GetCurrentPrice` per holding).
- [ ] **ARCH-03: Enforce uniform `WithTx` & read-inside-tx discipline across all services and multi-step undo commands**
  - Add `InTx` to `account.Service` (and move raw SQL out of service into `account.Repository`); move pre-write reads inside `runInTx`; execute/undo multi-step undo commands inside a single `WithTx` and remove irreversible `Merge*` operations from `undo.Command`.
- [ ] **ARCH-04: Single source of truth for lot-tracking vs position-tracking + replay-based investment edits**
  - Stop persisting stale `investment_positions` for `TrackLots == true` accounts (or gate every reader/writer uniformly on `acct.TrackLots`); extract shared `validateAndConsumeLots` helper; shift investment edits to mutate-event + replay-from-history inside `WithTx`.
- [ ] **ARCH-05: Finish decomposing `tui.App` and enforce uniform view/async contracts**
  - Add `onKey(msg) (handled bool, cmd tea.Cmd)`, `reset()`, and `onLeave()` to every view in `internal/tui/views.go`; unify `resetForNewDatabase()`; require `fileOf` + per-view `reqID` on async messages; value-copy structs before `tea.Cmd` mutations; wire investment/security/price/corporate-action TUI actions into `undo.Manager`.
- [ ] **ARCH-06: Idiomatic Go error inspection, types, and package hygiene**
  - Replace bare `err == sql.ErrNoRows` and direct type assertions (`err.(*dberrors.NotFoundError)`, etc.) with `errors.Is`/`errors.As`.
  - Remove `"testing"` import from production `internal/config/config.go`; deduplicate XDG path resolution with `filepath.IsAbs` check and `0700`/`0600` permissions.
  - Change `report.Service` date APIs from `time.Time` to `types.Date`.
  - Consolidate the 4 CLI category resolvers onto `internal/cli/category/resolve.go`, deduplicate `addMonths`/`lastDayOf` between `loan` and `scheduled`, and centralize `db.ExpandHome` at CLI/TUI/backup boundaries.
  - Pass explicit `io.Writer`s (Cobra's `cmd.ErrOrStderr()`) into `cmdutil.OpenServices` / `AutoBackupAfterModification` *(positional `INSERT INTO ... SELECT *` in `payee.Service.MergePayees` removed in PR #144)*.

---

## DuckDB `UPDATE` Probe Findings

Verified empirically against the pinned DuckDB version (**DuckDB `v2.0.0`** via `github.com/duckdb/duckdb-go/v2 v2.20000.0`) using TMoney's full migrated schema (probe test run and removed after confirming behavior).

| Scenario on FK-referenced row | Result in DuckDB v2.0.0 | Takeaway |
|---|---|---|
| `UPDATE categories SET updated_at = ...` (non-indexed, non-FK col) | **PASS** | True in-place update works |
| `UPDATE categories SET name = ...` (with `idx_categories_name_parent`) | **FAIL** (FK violation) | Secondary index still forces `DELETE+INSERT` rewrite |
| `UPDATE categories SET parent_id = ...` (with secondary indexes) | **FAIL** (FK violation) | Blocked by both secondary index and outbound FK |
| `DELETE + INSERT` inside `WithTx` on referenced category | **FAIL** (FK violation) | Cannot wrap `DELETE+INSERT` in a tx for referenced rows |
| `UPDATE payees SET notes = ...` (non-indexed, non-FK col) | **PASS** | True in-place update works |
| `UPDATE payees SET name = ...` (with `idx_payees_name`) | **FAIL** (FK violation) | Secondary index still forces `DELETE+INSERT` rewrite |
| `UPDATE payees SET default_category_id = ...` (with `idx_payees_name`) | **FAIL** (FK violation) | Blocked by outbound FK enforcement index |
| **After dropping `idx_categories_*` & `idx_payees_name`:** `UPDATE categories SET name = ...` | **PASS** | Dropping secondary indexes unblocks renaming referenced categories (same as migration 021 for `accounts`) |
| **After dropping `idx_categories_*` & `idx_payees_name`:** `UPDATE payees SET name = ...` | **PASS** | Dropping `idx_payees_name` unblocks renaming referenced payees |
| **After dropping secondary indexes:** `UPDATE categories SET parent_id = ...` | **FAIL** (FK violation) | Outbound FK (`parent_id REFERENCES categories(id)`) still forces `DELETE+INSERT` rewrite |
| **After dropping secondary indexes:** `UPDATE payees SET default_category_id = ...` | **FAIL** (FK violation) | Outbound FK (`default_category_id REFERENCES categories(id)`) still forces `DELETE+INSERT` rewrite |
| Same-tx dereference all child FKs + `DELETE FROM payees` | **FAIL** (FK violation) | Split-tx trailing delete workaround in `MergeCategories`/`MergePayees` is **still required** in DuckDB v2.0.0 |
| `accounts`: `CREATE INDEX` + `UPDATE name` on referenced account (before & after `reconnect()`) | **FAIL** (FK violation) | `reconnect()` does not avoid indexed-column `DELETE+INSERT` FK errors |
| `UPDATE accounts SET interest_rate = 10.0` (`DECIMAL(5, 4)`) | **FAIL** (out of range) | Confirms **HIGH-01** (`DECIMAL(5,4)` overflows at `10.0%`) |

### Recommended Fix Path for CRIT-01 (Given DuckDB v2.0.0 Behavior)

1. Add a schema migration (following the precedent of migrations `010`, `013`, `016`, `021`, `026`) that:
   - Drops the low-value secondary indexes on these small tables: `idx_categories_name_parent`, `idx_categories_parent`, `idx_categories_type`, and `idx_payees_name`.
   - Drops the two outbound FK constraints on parent-referenced tables — `categories.parent_id REFERENCES categories(id)` and `payees.default_category_id REFERENCES categories(id)` — while enforcing referential integrity at the repository/service layer (verifying `default_category_id` exists in `payee.Repository.Create`/`Update` and guarding `payees.default_category_id` in `category.Repository.Delete`).
2. Replace `DELETE + INSERT` in both `category.Repository.Update` and `payee.Repository.Update` with a single true in-place `UPDATE` statement (`SET name = ?, ... WHERE id = CAST(? AS UUID)`).
3. Keep the inbound FKs from child tables (`transactions`, `transaction_splits`, `payee_aliases`, `scheduled_transactions`, `scheduled_split_items`) intact — in-place `UPDATE` on `categories` and `payees` will now pass cleanly even when referenced, and no `Update` failure can ever delete an existing row.
