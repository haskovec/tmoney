# CLI Interface Specification

## Overview

TMoney supports two interface modes:

1. **TUI Mode** (default): Interactive terminal user interface — launched when `tmoney` is run with no subcommand
2. **CLI Mode**: A Cobra-based noun-verb command tree for scripting and automation

This document specifies the CLI mode. The migration from the original flag-style CLI to Cobra noun-verb subcommands is complete; see [`cli-router.md`](cli-router.md) for the router's design and historical migration plan.

## Deliberately TUI-only

A few interactive features have no CLI counterpart by design — parity audits should not re-flag them:

- **Undo/redo** — session-based TUI safety net; CLI operations are final and do not participate in the undo stack ([`undo-redo.md`](undo-redo.md)).
- **Price chart** — a passive visual aid on the TUI Prices view; `price list` is the CLI's view of the same data ([`prices-chart.md`](prices-chart.md)).
- **Paycheck wizard** — a guided template builder over the split machinery; multi-line scheduled templates remain TUI-only ([`multiline-splits-and-paycheck.md`](multiline-splits-and-paycheck.md)).
- **Split-line editing** — `transaction add --split` creates split transactions, but editing or deleting individual split lines stays in the TUI split dialog (revisit after real usage).

## Invocation

```bash
# Launch the TUI with the last-used (or default) file
tmoney

# Launch the TUI with a specific file
tmoney ~/Documents/TMoney/personal.tdb
tmoney --file ~/Documents/TMoney/personal.tdb

# Run a CLI subcommand
tmoney account list --file personal.tdb
tmoney report net-worth --file personal.tdb
```

## Global Flags

| Flag | Short | Description |
|------|-------|-------------|
| `--file <path>` | `-f` | Database file path (persistent — accepted by every subcommand) |
| `--help` | `-h` | Show help for a command |
| `--version` | (none) | Use `tmoney version` to print version information |

`--file`/`-f` is a persistent flag on the root command, so every CLI subcommand inherits it without re-declaring it. CLI subcommands that need a database (i.e., almost all of them) require either `--file` to be set or a positional file argument; they do not fall back to the last-used file in config.

The root command also has a hidden flag, `--resume <value>`, that `--help` does not list. A terminal that supports program resume (OSC 7577) sets it when it runs tmoney again after a restart; see [tui.md](tui.md#program-resume-osc-7577) for the values. It must stay in every later tmoney: a terminal can run the command of an older tmoney after an upgrade, and an unknown flag would fail it.

## Database File Handling

1. If `--file` is supplied, use that file
2. Otherwise, if a positional file argument is supplied at the root, use it (TUI invocation)
3. Otherwise, fall back to the last opened file (stored in `~/.config/tmoney/config.json`)
4. If no last file is recorded, the TUI prompts to create or open one

CLI subcommands always require step 1 — they don't fall back to the last-used file.

Another tmoney holds the gate of the file while it closes the file, or makes or restores a backup of it (see [database.md](database.md#the-file-gate)). Every open waits for the gate for up to 10 seconds. The TUI start says so once on stderr with `Waiting for another tmoney to close <file>...`, and a CLI command that works on the data (also `db backup`, `db restore` and `db reindex`) with `Waiting for another tmoney to finish with <file>...`. After 10 seconds the open fails with `<name> is busy: another tmoney is closing it, or is making or restoring a backup of it. Try again in a moment`. A tmoney that only has the file open does not hold the gate, so an open of that file fails at once with DuckDB's lock error.

A command that writes data auto-posts the due auto-post schedules when it opens the file, and prints `Auto-posted N scheduled transaction(s)` on stderr. A command that only reads, also a preview without `--confirm`, does not auto-post: when schedules are due, it prints `N schedules are due to auto-post` on stderr. `scheduled post`, `skip`, `edit` and `delete` leave the schedule that they name out of the auto-post. A command that auto-posted and then fails, or changes nothing, still makes one auto-backup, and keeps its own error and exit code. See [auto-post.md](auto-post.md#cli-integration).

A start with `--resume` (a program resume) differs in two ways:

- It never creates a file. A file that does not exist (moved, renamed, deleted, or on a volume that is not mounted) is the error `cannot resume: <file> does not exist`.
- While another process has the file open (at a terminal restart, the tmoney that the terminal closed can still be in its shutdown), it prints `Waiting for another tmoney to close <file>...` and tries again for up to 10 seconds. Then it gives the usual open error. Each try can also wait up to 10 seconds for the gate, so the worst case is about 20 seconds. The wait line shows once for both waits.

```bash
tmoney personal.tdb                    # Relative path (TUI)
tmoney ~/Documents/TMoney/personal.tdb # Absolute path (TUI)
tmoney -f /path/to/file.tdb            # Persistent flag (CLI or TUI)
```

---

## Subcommands

Subcommands are listed alphabetically by noun, then alphabetically by verb. The persistent `--file`/`-f` flag is inherited by every subcommand and is not repeated below.

**Security selectors.** Each command that takes a security ticker (`--ticker`,
`--source`, `--target`, `--parent`, `--spinoff`, or an argument as in
`security edit`) also takes the security ID. The ID is necessary when the ticker
is on file in more than one currency: the command then refuses the ticker, and
the error gives the ID for each currency.

## `account`

Manage accounts. Account types: `checking`, `savings`, `credit_card`, `investment`, `cash`, `loan`, `asset`.

### `account add`

`Use: account add` · `Args: NoArgs`

Create a new account. `--name` and `--type` are required; other fields take sensible defaults.

**Required flags:** `--name`, `--type`

**Optional flags:**
- `--currency string` — Currency code (default `USD`)
- `--opening-balance string` — Opening balance (default `0`)
- `--opening-date string` — Opening date `YYYY-MM-DD` (default today)
- `--institution string` — Institution name
- `--account-number string` — Account number
- `--notes string` — Free-form notes
- `--credit-limit string` — Credit limit (credit-card accounts only)
- `--interest-rate string` — Interest rate / APR (loan accounts only)
- `--track-lots` — Track individual tax lots (`investment`/`hsa_investment` accounts only; default on for those types). Pass `--track-lots=false` to opt out and use the average-cost path instead. To enable lots on an *existing* account (with a historical backfill), use `investment enable-lots`, not `account edit`.

```bash
tmoney account add --name "Cedar Checking" --type checking \
  --currency USD --opening-balance 1000.00 --opening-date 2024-01-15 \
  --institution "Cedar Bank" --account-number 1234567890 \
  --notes "Primary checking account"
tmoney account add --name "Acme IRA" --type investment --track-lots=false
```

```
Account created successfully!
  Name:            Cedar Checking
  Type:            Checking
  Currency:        USD
  Opening Balance: $1,000.00
  Opening Date:    2024-01-15
  Institution:     Cedar Bank
  Account Number:  1234567890
  Notes:           Primary checking account
```

---

### `account balance`

`Use: account balance` · `Args: NoArgs`

Show balances for every active account along with overall net worth.

```bash
tmoney account balance
```

```
BALANCES
========
Cedar Checking:     $5,234.56
Savings:           $12,000.00
Visa Card:         -$1,234.56
Investment:        $45,678.90
------------------------
Net Worth:         $61,678.90
```

---

### `account close`

`Use: account close <name>` · `Args: ExactArgs(1)`

Close an account as of a date.

**Flags**

- `--date` — Close date `YYYY-MM-DD` (default today)

```bash
tmoney account close "Old Savings"
tmoney account close "Old Savings" --date 2024-03-14
```

The account must have a **zero balance**, and the close date must fall on or
after the account's opening date and its latest transaction, and not in the
future. Violations are hard errors and abort with a non-zero exit. A closed
account is **frozen** — no new transactions, edits, deletes, status toggles, or
transfers (a transfer is blocked if either leg is closed) — and it no longer
appears in account pickers (except as a schedule's own account in the TUI Edit
Series form) or in the New Scheduled flows. If any scheduled
transactions still reference the account, the command prints a warning and
proceeds (those schedules are skipped on auto-post and refused on manual post
until redirected or deleted).

---

### `account delete`

`Use: account delete <name>` · `Args: ExactArgs(1)`

Permanently delete an account. Prints a dry-run preview by default (name, type,
current balance, and any scheduled-reference warning); pass `--confirm` to
actually delete.

**Flags**

- `--confirm` — Actually delete the account (default: dry-run preview only)

```bash
tmoney account delete "Old Savings"
tmoney account delete "Old Savings" --confirm
```

Delete only works on an account with **no transactions** and **no scheduled
transactions** referencing it. An account with transactions is refused with a
hint to use `account close` instead (which freezes the account while preserving
its history); an account referenced by a scheduled transaction is refused with a
hint to redirect (`scheduled edit --account`) or remove (`scheduled delete`) the
schedule first. For most accounts with history, **`account close` is the better
option**.

---

### `account edit`

`Use: account edit` · `Args: NoArgs`

Edit an existing account selected by `--name`. Only the supplied flags take
effect (delta semantics); at least one editable flag is required.

**Required flags:** `--name`

**Optional flags:**
- `--new-name string` — Rename the account (cannot be empty; a name collision is a hard error)
- `--type string` — New account type. A change that crosses ledgers (investment type ⇄ regular type) is planned first, see below.
- `--currency string` — New currency code (cannot be empty)
- `--opening-balance string` — New opening balance
- `--opening-date string` — New opening date `YYYY-MM-DD`
- `--institution string` — Institution name (pass an empty string to clear)
- `--account-number string` — Account number (pass an empty string to clear)
- `--notes string` — Free-form notes (pass an empty string to clear)
- `--credit-limit string` — Credit limit, `credit_card` only (pass an empty string to clear)
- `--interest-rate string` — Interest rate / APR (pass an empty string to clear)
- `--confirm` — Apply a type change that moves rows between ledgers. Without it the plan is printed and nothing changes.

```bash
tmoney account edit --name "Cedar Checking" --new-name "Main Checking"
tmoney account edit --name "Cedar Checking" --institution "Acme Bank" --notes ""
tmoney account edit --name "Cedar Bank HSA" --type hsa            # prints the plan
tmoney account edit --name "Cedar Bank HSA" --type hsa --confirm  # moves the rows
```

**Cross-ledger type change.** `transfer.Service.PlanAccountTypeChange` decides
what a `--type` change does (`specs/design-hsa-split.md` §5). Every flag is
parsed and the edited account is validated first, so a bad value exits 1
with nothing written. Same ledger: ordinary update. Investment → regular:
allowed when every row is cash-kind (`deposit`, `withdrawal`, `interest`,
`fee`, `transfer_cash`) and the account has no positions or lots. The plan
lists the row counts by kind and today's net worth before and after. With
`--confirm` a manual backup is written and its path printed; then the rows
are rewritten into `transactions` with the same id, date, amount, memo,
status (`pending` → `uncleared`) and transfer link, and the type and every
other edited field are written, all in one transaction. Any security row
refuses the change (exit 1, nothing written). Regular → investment: refused
when the account has any transaction or scheduled transaction.
`account.Service.Update` independently refuses a cross-ledger change while
the departing ledger has rows, positions or lots, so no other path can
strand them.

Passing an empty string to `--institution`, `--account-number`, `--notes`,
`--credit-limit`, or `--interest-rate` **clears** that field. Type, opening
balance and opening date are **locked while the account is closed** — reopen it
first (`account reopen`); metadata edits are still allowed on a closed account.
Changing `--type` clears fields the new type doesn't support: credit limit
outside `credit_card`; interest rate outside
`checking`/`savings`/`credit_card`/`investment`/`hsa`/`loan`; and lot tracking
outside `investment`/`hsa`. Supplying `--credit-limit` or `--interest-rate` with
a value for a final type that doesn't support it is a hard error. **Lot tracking
is not editable here** — use `investment enable-lots` / `disable-lots` (which
also backfill the historical lots).

---

### `account list`

`Use: account list` · `Args: NoArgs`

List accounts. By default only active accounts are shown.

**Optional flags:**
- `--include-closed` — Include closed accounts in the listing. Closed rows are
  annotated with their close date (e.g. `Old Savings (closed 2024-03-14)`, or
  `(closed)` when the date is unknown).

```bash
tmoney account list
tmoney account list --include-closed
```

```
ACCOUNTS
========
Name                          Type          Balance      Currency
Cedar Checking                checking      $5,234.56    USD
Savings                       savings       $12,000.00   USD
Visa Card                     credit_card   -$1,234.56   USD
Investment                    investment    $45,678.90   USD
Old Savings (closed 2024-03-14)  savings    $0.00        USD
```

---

### `account reopen`

`Use: account reopen <name>` · `Args: ExactArgs(1)`

Reopen a closed account, clearing its close date and allowing transactions
again.

```bash
tmoney account reopen "Old Savings"
```

---

### `account show`

`Use: account show <name>` · `Args: ExactArgs(1)`

Show full details and current balance for the named account.

```bash
tmoney account show "Cedar Checking"
```

```
ACCOUNT: Cedar Checking
=======================
Type:            checking
Currency:        USD
Institution:     Cedar Bank
Account Number:  ****1234
Opening Date:    2020-01-15
Opening Balance: $1,000.00
Current Balance: $5,234.56
Cleared Balance: $5,134.56
Status:          Active
```

For a closed account the `Status` line shows the close date, e.g.
`Status:          Closed (2024-03-14)`. An account closed before the close-date
column existed shows `Status:          Closed (date unknown)`.

---

## `category`

Manage categories. Category types: `income`, `expense`. Categories form a
two-level tree (top-level categories with optional subcategories). System
categories (`Transfer`, `Value Adjustment`) are engine-managed: they appear in
listings tagged `[system]` but cannot be renamed, deleted, or merged.

A category may be referenced by UUID, by exact name, or by a `Parent:Child`
path. A bare name is resolved to an exact top-level match first; failing that,
it must match exactly one category anywhere in the tree — an ambiguous bare name
is an error that asks you to use `Parent:Child` or `--id` (find IDs with
`category list --show-ids`).

### `category add`

`Use: category add` · `Args: NoArgs`

Create a new category. `--name` is required. With `--parent` the new category is
a subcategory of an existing top-level category and inherits its parent's type
unless `--type` is given (a `--type` that disagrees with the parent is refused).
Without `--parent`, `--type` defaults to `expense`.

**Required flags:** `--name`

**Optional flags:**
- `--parent string` — Parent category name, id, or `Parent:Child` path (creates a subcategory; must be a non-system top-level category)
- `--type string` — Category type: `income` or `expense` (default `expense`; inherited from `--parent` when omitted)

```bash
tmoney category add --name "Side Gig" --type income
tmoney category add --name Groceries --parent Food
```

```
Category created successfully!
  Name: Groceries
  Type: Expense
  Parent: Food
```

---

### `category delete`

`Use: category delete <id-or-name>` · `Args: ExactArgs(1)`

Delete a category identified by its UUID, exact name, or `Parent:Child` path.
The deletion is refused when the category is a system category, has
subcategories, or is still referenced by transactions, split lines, or scheduled
transactions. When references (transactions/splits/scheduled) block the delete,
the error suggests reassigning them first with `category merge`.

```bash
tmoney category delete Groceries
tmoney category delete Food:Snacks
tmoney category delete 0d9f7c2a-1b3e-7a9c-8d4f-2e6b1a5c9f70
```

```
Deleted category "Groceries"
```

---

### `category list`

`Use: category list` · `Args: NoArgs`

List categories as an indented tree: top-level categories alphabetically, each
followed by its subcategories indented two spaces (also alphabetical). Unlike
the TUI picker this is a management listing, so system categories are included
and tagged `[system]`.

**Optional flags:**
- `--type string` — Filter by type: `income` or `expense`
- `--show-ids` — Prefix each row with the category's full UUID (for use with `category rename --id` / `category delete`)

```bash
tmoney category list
tmoney category list --type income
tmoney category list --show-ids
```

```
CATEGORIES
==========
Name                       Type
----                       ----
Food                       Expense
  Dining Out               Expense
  Groceries                Expense
Value Adjustment [system]  Expense

Showing 4 categories
```

---

### `category merge`

`Use: category merge` · `Args: NoArgs`

Reassign every transaction, split line, payee default, and scheduled transaction
from the `--from` category to the `--to` category, move any subcategories of
`--from` under `--to`, then delete `--from`. Both categories must be the same
type; system categories cannot be merged. This is the way to retire a category
that still has references blocking `category delete`.

**Required flags:** `--from`, `--to`

```bash
tmoney category merge --from Dining --to "Dining Out"
tmoney category merge --from Food:Snacks --to Food:Groceries
```

```
Merged category "Dining" into "Dining Out"
```

---

### `category rename`

`Use: category rename` · `Args: NoArgs`

Rename a category identified by exactly one of `--id` or `--name`, setting its
name to `--to`. System categories cannot be renamed.

**Required flags:** exactly one of `--id` / `--name`, plus `--to`

```bash
tmoney category rename --name Groceries --to "Food & Groceries"
tmoney category rename --id 0d9f7c2a-1b3e-7a9c-8d4f-2e6b1a5c9f70 --to Utilities
```

```
Renamed category "Groceries" to "Food & Groceries"
```

---

## `payee`

Payees are created by the first transaction, schedule or import that names
them, so there is no `payee add`.

### `payee alias add`

`Use: payee alias add` · `Args: NoArgs`

Add an alias to a payee that is on file. An import gives the payee to a name
that the pattern matches, when no payee has exactly that name. Rows on file do
not change. Letter case does not matter.

**Required flags:** `--payee` (the name of the payee, or its UUID), `--pattern`

**Optional flags:**
- `--match string` — `contains` (default), `starts-with`, `exact`, or `regex`

Refused: a blank pattern or one of more than 255 characters, a regular
expression that is not valid, a pattern that an alias with the same match type
already has, and an `exact` pattern that is the name of another payee (the name
comes before an alias).

```bash
tmoney payee alias add --payee "Contoso Market" --pattern "CONTOSO MKT"
tmoney payee alias add --payee "Contoso Fuel" --pattern "^CONTOSO (GAS|FUEL)" --match regex
```

```
Alias added successfully!
  ID: 0197…
  Payee: Contoso Market
  Pattern: "CONTOSO MKT"
  Match: contains
```

### `payee alias delete`

`Use: payee alias delete <id>` · `Args: ExactArgs(1)`

Delete the alias with this UUID. The payee and the rows on file stay as they are.

### `payee alias list`

`Use: payee alias list` · `Args: NoArgs`

List the aliases with their UUIDs, in the order in which an import tries them:
the first one that matches a name gives the payee.

**Optional flags:**
- `--payee string` — Show only the aliases of this payee (name or UUID)

### `payee edit`

`Use: payee edit` · `Args: NoArgs`

Set or clear the default category of a payee: the category that a new row of
the payee gets when it has none. Rows on file do not change. A system category
cannot be a default.

**Required flags:** `--name` (the name of the payee, or its UUID)

**Optional flags** (at least one):
- `--default-category string` — Category name, UUID, or `Parent:Child` path; pass an empty string to clear

```bash
tmoney payee edit --name "Corner Market" --default-category Food:Groceries
tmoney payee edit --name "Corner Market" --default-category ""
```

```
Payee updated successfully!
  Name: Corner Market
  Default category: Food:Groceries
```

### `payee list`

`Use: payee list` · `Args: NoArgs`

List every payee by name, with its default category (`-` for none).

**Optional flags:**
- `--show-ids` — Prefix each row with the payee's full UUID

---

## `db`

Database file management.

### `db backup`

`Use: db backup` · `Args: NoArgs`

Create a manual backup of the database file. Manual backups are never auto-deleted by rolling retention.

```bash
tmoney -f personal.tdb db backup
```

The command holds the gate of the file during the copy. It refuses a file that another program has open, such as a tmoney TUI: `Error: failed to create backup: <file> is open in another program; close it, or use File > Create Backup in that tmoney`.

### `db create`

`Use: db create <path>` · `Args: ExactArgs(1)`

Create a new database file at `<path>` with default categories initialized. The `.tdb` extension is appended automatically if absent. Refuses to overwrite an existing file.

```bash
tmoney db create ~/Documents/TMoney/finances.tdb
```

```
Created database: /Users/you/Documents/TMoney/finances.tdb
```

### `db list-backups`

`Use: db list-backups` · `Args: NoArgs`

List every backup found alongside the database, newest first, with timestamp, size, and type (auto or manual).

```bash
tmoney -f personal.tdb db list-backups
```

### `db reindex`

`Use: db reindex` · `Args: NoArgs`

Drop and recreate every secondary index in the database, rebuilding each from the table data. Use it when an edit, a void, or posting a scheduled transaction fails with `FATAL Error: Invalid Input Error: Failed to delete all rows from index. Only deleted 0 out of 1 rows` — a DuckDB storage bug that can leave an index out of sync with its table on disk, so the next UPDATE that rewrites the affected row aborts at commit. Reindexing repairs it and changes no financial data. Prints the number of indexes rebuilt. Run `tmoney db backup` first.

Close the TUI first: the command opens the file itself and DuckDB's file lock refuses it while tmoney holds the file. The failed operation wrote nothing, so retrying after the repair cannot duplicate it.

It cannot repair a desync in an ART backing a `PRIMARY KEY`, `FOREIGN KEY` or `UNIQUE` constraint — those do not appear in `duckdb_indexes()` and no SQL reaches them. If the error survives a reindex, the file needs a table rebuild instead.

(Status-only changes — reconcile, clear/unclear — sidestep the bug with a narrow in-place update, so reconciling never needs a reindex; header/amount/transfer edits, voids, and the schedule advance that follows a post do.)

```bash
tmoney -f personal.tdb db reindex
```

```
Rebuilt 23 database indexes.
```

### `db restore`

`Use: db restore <backup-path>` · `Args: ExactArgs(1)`

Restore the database from the specified backup file. A safety backup of the current state is created first so the restore can be undone.

```bash
tmoney -f personal.tdb db restore /path/to/backup.tdb
```

The command holds the gate of the file during the restore. It refuses at once a file that another program has open: `Error: failed to restore: the database is open in another program; close it and try again`.

---

## `export`

`Use: export <file>` · `Args: ExactArgs(1)`

Export transactions to a CSV or QIF file. Format is auto-detected from the output extension unless `--format` is supplied.

**Optional flags:**
- `--account string` — Limit export to a single account
- `--from string` — Earliest transaction date (`YYYY-MM-DD`)
- `--to string` — Latest transaction date (`YYYY-MM-DD`)
- `--format string` — Override format detection (`csv` or `qif`)

```bash
tmoney -f personal.tdb export finances.csv
tmoney -f personal.tdb export checking_q1.csv --account Checking \
  --from 2024-01-01 --to 2024-03-31
tmoney -f personal.tdb export out.txt --format qif
```

---

## `import`

`Use: import <file>` · `Args: ExactArgs(1)`

Import transactions from a CSV, QIF, or OFX/QFX file into a target account. By default the command runs as a dry-run preview; pass `--confirm` to write changes.

**Required flags:** `--account`

**Optional flags:**
- `--source-account string` — Source account name (required when the file covers multiple accounts, e.g. Quicken Mac's Register Transactions export)
- `--format string` — Override format detection (`csv`, `qif`, or `ofx`)
- `--confirm` — Execute the import (default is dry-run preview)
- `--skip-duplicates` — Skip rows that match existing transactions
- `--update-duplicates` — Update existing transactions when matched

```bash
tmoney -f personal.tdb import statements.qif --account Checking
tmoney -f personal.tdb import bank.csv --account Checking --confirm
tmoney -f personal.tdb import register.csv --account "BoA Checking" \
  --source-account "Checking" --confirm
```

---

## `investment`

Investment-account operations: trades, cash flow, corporate actions, and portfolio reporting.

> **Note**: `investment deposit` and `investment withdraw` are
> one-sided cash flows (no linked counterpart in another account).
> Linked cash transfers involving an investment account — whether
> bank↔investment or investment↔investment (e.g. IRA-to-IRA cash
> rollovers) — go through the unified `tmoney transfer add` command,
> which dispatches by the (from, to) account types. See
> [`transfer add`](#transfer-add) below.
> The existing `investment transfer` (no `-cash` suffix) moves
> **shares** between two investment accounts, not cash.

### `investment actions`

`Use: investment actions` · `Args: NoArgs`

List recorded corporate actions (stock splits, reverse splits, mergers,
and spin-offs), newest first — the CLI counterpart of the TUI's
corporate-action history view. This is a **read-only** view; record
actions with [`investment split`](#investment-split),
[`investment merge`](#investment-merge), and
[`investment spin-off`](#investment-spin-off).

**Required flags:** none

**Optional flags:**
- `--ticker string` — Filter to one security by ticker (or use `--isin` /
  `--name`). Matches the security as the action's subject *or* target
  (e.g. a merger's target security).
- `--isin string` — Identify the security by ISIN instead of ticker
- `--name string` — Identify the security by exact name instead of ticker
- `--type string` — Filter by action type (`split`, `reverse_split`,
  `merger`, `spin_off`)
- `--show-ids` — Prefix each row with the action's UUID

The `Details` column summarizes each action's parameters: `Ratio N:D` for
splits, `→ TARGET, ratio R` (plus `, cash $X/sh` when there is cash
consideration) for mergers, and `→ TARGET, ratio R, parent P%` for
spin-offs.

```bash
tmoney -f personal.tdb investment actions
tmoney -f personal.tdb investment actions --ticker AAPL
tmoney -f personal.tdb investment actions --type merger --show-ids
```

```
CORPORATE ACTIONS
=================
Date        Ticker  Type         Details
2024-06-01  AAPL    Merger       → GOOG, ratio 0.50
2024-01-15  AAPL    Stock Split  Ratio 4:1
```

### `investment buy`

`Use: investment buy` · `Args: NoArgs`

Buy shares of a security in an investment account. Supply either `--amount` (total cost) or `--price-per-share`, or both. Cash is debited from the account; if lot tracking is enabled, a new lot is opened.

**Required flags:** `--account`, `--ticker`, `--shares`

**Optional flags:** `--amount`, `--price-per-share`, `--commission` (default 0), `--date` (default today), `--memo`, `--catch-up-splits`

`--catch-up-splits` repairs a back-dated buy on a lot-tracked account: after recording the buy at its real (pre-split) shares and price, it applies any split / reverse-split dated on or after the buy to the new lot only — as if the buy had preceded those splits. No-op on a non-lot account or when no later split exists.

```bash
tmoney investment buy --account Brokerage --ticker AAPL --shares 10 --amount 1500
tmoney investment buy --account Brokerage --ticker AAPL --shares 10 --price-per-share 150
# Repair a buy entered after a split was already recorded (enter raw pre-split shares):
tmoney investment buy --account Brokerage --ticker AAPL --shares 20 --amount 6010 \
  --commission 10 --date 2020-03-02 --catch-up-splits
```

### `investment deposit`

`Use: investment deposit` · `Args: NoArgs`

Deposit cash into an investment account. Cash is credited; share counts are unchanged.

**Required flags:** `--account`, `--amount`

**Optional flags:** `--date` (default today), `--memo`

```bash
tmoney investment deposit --account Brokerage --amount 5000 --memo "Initial funding"
```

### `investment disable-lots`

`Use: investment disable-lots` · `Args: NoArgs`

Disable lot tracking on an existing lot-tracked investment (or HSA)
account and revert it to average cost: the account's lots and
lot-junction rows are deleted and its positions are recomputed from the
transaction ledger. This is the inverse of
[`investment enable-lots`](#investment-enable-lots). By default the
command prints the plan and makes no changes; pass `--confirm` to
execute. Run `db backup` first.

The command refuses when the target account is not lot-tracked. A held
security with a recorded stock split is fine — the split replays into
the average cost — but a held merger or spin-off is refused, since
those holdings exist only in lots and their average cost cannot be
rebuilt from the ledger.

**Optional flags:**
- `--account string` — Lot-tracked investment/HSA account to disable (required unless `--all`)
- `--all` — Disable lots on every lot-tracked investment/HSA account
- `--confirm` — Execute the change (default prints the plan only)

Exactly one of `--account` or `--all` is required.

```bash
tmoney -f personal.tdb investment disable-lots --account "Acme 401k"
tmoney -f personal.tdb investment disable-lots --account "Acme 401k" --confirm
tmoney -f personal.tdb investment disable-lots --all --confirm
```

### `investment dividend`

`Use: investment dividend` · `Args: NoArgs`

Record a cash dividend received for a security. Cash is credited; share count is unchanged.

**Required flags:** `--account`, `--ticker`, `--amount`

**Optional flags:** `--date` (default today), `--memo`

```bash
tmoney investment dividend --account Brokerage --ticker AAPL --amount 125.50
```

### `investment edit`

`Use: investment edit` · `Args: NoArgs`

Edit an existing investment transaction identified by its UUID
(`--txn-id`). Use [`investment list`](#investment-list) with
`--show-ids` to find the ID. Only the supplied flags take effect
(matching `transfer edit` / `security edit`); at least one editable
flag is required. The account and security are not editable — delete
and re-enter to move a transaction.

Editing dispatches on the stored transaction type to the same
`Update*` service methods the TUI edit dialogs use: share-bearing
types (buy, sell, reinvest, fee-liquidation) reverse the old
position/lot effect, delete the record, and re-create it with the
merged values. In an account that tracks lots, a buy or reinvest keeps
its lot, and the later rows that took shares from the lot keep them at
the new cost; cash types (dividend, deposit, withdrawal, fee,
interest) are a simple delete + re-create. The re-created row gets a
**new UUID** (printed on success). A cleared status is carried over
by default; pass `--status cleared|pending` — the scriptable register
`c` key — to set it explicitly instead. A status change routes
through the narrow `SetClearedStatus` status-only update, so a
status-only edit does **not** re-create the row (the UUID is
unchanged). `--status reconciled` is rejected, and a reconciled
transaction is refused entirely (unreconcile first — reconciling is
owned by `tmoney reconcile`). Transfer legs are refused with a
pointer to [`transfer edit`](#transfer-edit) (cash) or the TUI (share
transfers); `exchange` rows come from corporate actions and are not
editable.

Amount/price interplay for share-bearing types follows the add
commands' smart compute: supplying only `--amount` (or neither)
keeps the total and re-derives the price; supplying only
`--price-per-share` re-derives the total from shares × price.

**Required flags:** `--txn-id`

**Editable flags (at least one required):**
- `--date string` — New transaction date `YYYY-MM-DD`
- `--shares string` — New share count (share-bearing types only)
- `--amount string` — New total amount (positive magnitude, like the add commands)
- `--price-per-share string` — New price per share (share-bearing types only)
- `--commission string` — New commission (buy, sell, fee-liquidation only)
- `--memo string` — New memo (explicit `--memo ""` clears it)
- `--status string` — `cleared` or `pending`; `reconciled` is rejected
  (reconciling is owned by `tmoney reconcile`)

**Optional flags:**
- `--lot string` — Lot to take the shares of a sell/fee-liquidation from, as
  `<lot-id>` or `<lot-id>:<shares>`; repeatable (find IDs with
  `investment portfolio --show-lots`). With no `--lot`, the edit keeps the
  row's own lots as far as they go

```bash
# Fix a fat-fingered share count, keeping the dollar amount (price re-derives)
tmoney -f personal.tdb investment edit --txn-id <uuid> --shares 1.587

# Move a buy to the right date and annotate it
tmoney -f personal.tdb investment edit --txn-id <uuid> --date 2024-01-16 --memo "fixed date"

# Reprice a sell on a lot-tracked account
tmoney -f personal.tdb investment edit --txn-id <uuid> --price-per-share 160 --lot <lot-uuid>

# Mark a transaction cleared (the register `c` key, scriptable)
tmoney -f personal.tdb investment edit --txn-id <uuid> --status cleared
```

### `investment enable-lots`

`Use: investment enable-lots` · `Args: NoArgs`

Enable lot tracking on an existing investment (or HSA) account and backfill its lots from the transaction ledger. Buys, reinvested dividends, and inbound share transfers open lots; sells, liquidating fees, and outbound transfers consume open lots by the chosen method, writing the junction rows that realized-gain math reads. Once enabled, every security in the account routes through the lot path. This is a heavy, near-irreversible operation — run `db backup` first.

By default the command prints the planned summary and makes no changes; pass `--confirm` to execute the backfill.

**Optional flags:**
- `--account string` — Limit to a single investment account by name
- `--all` — Enable lots on every investment/HSA account that isn't already lot-tracked
- `--method string` — Sell-allocation method: `fifo`, `lifo`, or `hifo` (default `fifo`)
- `--confirm` — Execute the backfill (default is a planned-summary preview)

Exactly one of `--account` or `--all` is required.

The command refuses to run when the target account is not an investment/HSA account, or when it already has lots (lots are never double-created). It also refuses, per account, any account that holds a security with recorded corporate actions (splits, mergers, spin-offs), since the naive replay cannot reproduce those — a corporate action on a security held in an *unrelated* account does not block accounts that don't hold it. A sell that open lots can't fully cover is reported as a shortfall in the summary rather than aborting the run.

```bash
tmoney -f personal.tdb investment enable-lots --account "Acme IRA"
tmoney -f personal.tdb investment enable-lots --account "Acme IRA" --confirm
tmoney -f personal.tdb investment enable-lots --account Brokerage --method hifo --confirm
tmoney -f personal.tdb investment enable-lots --all --confirm
```

The summary reports lots created per security, sells matched, any uncovered-share shortfalls, and a reminder that realized gain on past sells is now lot-exact for the chosen method.

### `investment fee`

`Use: investment fee` · `Args: NoArgs`

Record a fee in an investment account. Cash is debited; share counts are unchanged.

**Required flags:** `--account`, `--amount`

**Optional flags:** `--date` (default today), `--memo`

```bash
tmoney investment fee --account Brokerage --amount 25 --memo "Annual fee"
```

### `investment fee-liquidation`

`Use: investment fee-liquidation` · `Args: NoArgs`

Record a fee paid by liquidating shares of a security: shares are sold
and the proceeds pay the fee, so there is **no net cash effect** — the
share count drops and cash is unchanged. This is how some retirement
plans (e.g. a 401k's recordkeeping fee) charge against a fund instead
of a cash balance.

Supply either `--amount` (the fee total) or `--price-per-share`, or
both; the third value is derived. A commission comes out of the
proceeds: the fee total is shares × price − commission. For lot-tracked
accounts pass `--lot` to allocate against a specific open lot.

**Required flags:** `--account`, `--shares`, and a security selector
(`--ticker`, `--isin`, or `--name`)

**Optional flags:**
- `--amount string` — Fee total (alternative or in addition to `--price-per-share`)
- `--price-per-share string` — Price per share
- `--commission string` — Commission amount (default `0`)
- `--date string` — Transaction date `YYYY-MM-DD` (default today)
- `--memo string` — Free-form memo
- `--lot string` — Lot to take the shares from, as `<lot-id>` or `<lot-id>:<shares>` (lot-tracked accounts); repeatable. Find IDs with `investment portfolio --show-lots`

```bash
tmoney investment fee-liquidation --account "Acme 401k" --ticker FXAIX \
  --shares 0.123 --amount 5.00
tmoney investment fee-liquidation --account "Acme 401k" --ticker FXAIX \
  --shares 0.123 --price-per-share 40.65 --memo "Q2 recordkeeping fee"
```

### `investment list`

`Use: investment list` · `Args: NoArgs`

List the investment register for an account (the investment-side
counterpart of [`transaction list`](#transaction-list), which only
reads the regular-transaction table). Rows print newest-first: date,
type, security, shares, price, amount, and status.

**Required flags:** `--account`

**Optional flags:**
- `--ticker string` — Filter by security ticker
- `--type string` — Filter by transaction type (`buy`, `sell`, `dividend`,
  `reinvest_dividend`, `fee`, `fee_liquidation`, `deposit`, `withdrawal`,
  `interest`, `transfer_cash`, `transfer_shares`, `exchange`)
- `--from string` — Earliest date (`YYYY-MM-DD`)
- `--to string` — Latest date (`YYYY-MM-DD`)
- `--limit int` — Maximum number of rows (`0` = no limit)
- `--show-ids` — Prefix each row with the transaction's UUID, for scripting
  [`investment edit`](#investment-edit)

```bash
tmoney -f personal.tdb investment list --account Brokerage
tmoney -f personal.tdb investment list --account Brokerage --ticker AAPL --from 2024-01-01
tmoney -f personal.tdb investment list --account Brokerage --show-ids
```

```
INVESTMENT TRANSACTIONS: Brokerage
==================================
Date        Type      Security  Shares  Price    Amount     Status
2024-02-20  Dividend  AAPL                       $25.50     pending
2024-01-15  Buy       AAPL      10      $150.00  -$1500.00  pending
2024-01-01  Deposit                              $50000.00  pending
```

### `investment merge`

`Use: investment merge` · `Args: NoArgs`

Apply a merger or acquisition: every share of the source security is exchanged for `--exchange-ratio` shares of the target, optionally with cash consideration.

**Required flags:** `--source`, `--target`, `--exchange-ratio`

**Optional flags:** `--cash-per-share`, `--date` (default today)

```bash
tmoney investment merge --source AAPL --target GOOG --exchange-ratio 0.5
tmoney investment merge --source AAPL --target GOOG --exchange-ratio 0.5 \
  --cash-per-share 10.50
```

### `investment portfolio`

`Use: investment portfolio` · `Args: NoArgs`

Show holdings, market value, cost basis, and gain/loss for an investment account.

**Required flags:** `--account`

**Optional flags:**
- `--as-of string` — Valuation date `YYYY-MM-DD` (default today)
- `--show-lots` — Show per-lot detail of the open lots (lot-tracking accounts only). Each row starts with the full lot ID, for use with `--lot`
- `--include-closed` — Include fully-sold positions in a separate section

```bash
tmoney investment portfolio --account Brokerage
tmoney investment portfolio --account Brokerage --as-of 2024-12-31
tmoney investment portfolio --account Brokerage --show-lots
```

### `investment rebuild-positions`

`Use: investment rebuild-positions` · `Args: NoArgs`

Recompute the stored `investment_positions` rows (or, for lot-tracking accounts, each lot's `shares` / `closed` fields) from the transaction ledger and lot junction records. A lot-tracking account has no position rows; the command deletes any that it finds. Use this to recover from a desynced state after an aborted edit. Corporate actions are handled **per-security**, not all-or-nothing: a security touched only by stock splits is replayed normally (the split's dated ratio is interleaved into the replay), so a clean holding heals even on a database that contains corporate-action history. Only securities with a **merger or spin-off** (cross-security transforms a per-security replay can't reconstruct) are skipped, as are lot-tracked securities with a split (left to their lots so per-lot repairs survive). See [`transactions.md`](transactions.md#investment-transactions).

**Required flags:** none

**Optional flags:**
- `--account string` — Limit rebuild to a single investment account (default: all)

```bash
tmoney -f personal.tdb investment rebuild-positions
tmoney -f personal.tdb investment rebuild-positions --account Brokerage
```

### `investment reinvest`

`Use: investment reinvest` · `Args: NoArgs`

Reinvest a dividend into additional shares: shares are added to the position and no cash leaves the account. Supply either `--amount` (total) or `--price-per-share`, or both.

**Required flags:** `--account`, `--ticker`, `--shares`

**Optional flags:** `--amount`, `--price-per-share`, `--date` (default today), `--memo`

```bash
tmoney investment reinvest --account Brokerage --ticker AAPL \
  --shares 2 --price-per-share 150
tmoney investment reinvest --account Brokerage --ticker AAPL \
  --shares 2 --amount 300
```

### `investment sell`

`Use: investment sell` · `Args: NoArgs`

Sell shares of a security in an investment account. Supply either `--amount` (the proceeds after the commission, shares × price − commission) or `--price-per-share`, or both. For lot-tracked accounts, pass `--lot` to allocate against a specific open lot. The lot must have been opened on or before the date of the sell (`LotOpenedLaterError`); the same rule applies to a fee liquidation and a share transfer.

**Required flags:** `--account`, `--ticker`, `--shares`

**Optional flags:** `--amount`, `--price-per-share`, `--commission` (default 0), `--date` (default today), `--memo`, `--lot`

```bash
tmoney investment sell --account Brokerage --ticker AAPL \
  --shares 5 --price-per-share 160
tmoney investment sell --account Brokerage --ticker AAPL \
  --shares 5 --amount 800 --commission 10
```

### `investment spin-off`

`Use: investment spin-off` · `Args: NoArgs`

Apply a corporate spin-off: a parent security distributes a new child security to existing holders, with the parent's cost basis split between the two by the parent-allocation percentage.

**Required flags:** `--parent`, `--spinoff`, `--share-ratio`, `--parent-allocation`, `--spin-off-price`

**Optional flags:** `--date` (default today)

```bash
tmoney investment spin-off --parent AAPL --spinoff GOOG \
  --share-ratio 0.5 --parent-allocation 80 --spin-off-price 25
```

### `investment split`

`Use: investment split` · `Args: NoArgs`

Apply a stock split (`4:1` forward) or reverse split (`1:10`) to a security. Each side of the ratio is a whole number above 0, and the two sides must differ. It changes the shares held on its date: the lots open on that date and, in an account that does not track lots, the position, which tmoney rebuilds from the ledger with every recorded split. A row dated after a split is in the units after it, so a back-dated split moves the average that a later sale or share transfer took the shares at, and the basis of that transfer. It is refused, and nothing changes, when a later row would be short of shares, when a later sale took shares from a lot that the split changes, or when the security also has a merger or spin-off and an account that held shares on the split date removed shares after it (`SplitBeforeLaterRowError`).

**Required flags:** `--ticker`, `--ratio`

**Optional flags:** `--date` (default today)

```bash
tmoney investment split --ticker AAPL --ratio 4:1
tmoney investment split --ticker AAPL --ratio 1:10 --date 2025-01-15
```

### `investment split-lot`

`Use: investment split-lot` · `Args: NoArgs`

Apply a split ratio to a **single** lot, identified by its lot ID — a repair for a lot entered after a security-wide `investment split` had already run (so the global split never scaled it). Scales that lot's `shares`, `original_shares`, and `cost_per_share`, and records no corporate action. The lot must not have been sold against, and the security must already have a recorded split. Find lot IDs with `investment portfolio --account NAME --show-lots`. For the common back-dated-buy case, prefer `investment buy --catch-up-splits`.

**Required flags:** `--lot`, `--ratio`

```bash
tmoney investment split-lot --lot 0195b8f0-1c2d-7e3f-8a4b-5c6d7e8f9a0b --ratio 2:1
```

### `investment transfer`

`Use: investment transfer` · `Args: NoArgs`

Transfer shares of a security from one investment account to another. No cash changes hands. For lot-tracked source accounts, pass `--lot` to allocate against a specific open lot.

**Required flags:** `--from`, `--to`, `--ticker`, `--shares`

**Optional flags:** `--date` (default today), `--memo`, `--lot`

```bash
tmoney investment transfer --from "Source IRA" --to "Dest 401k" \
  --ticker AAPL --shares 5
tmoney investment transfer --from Brokerage --to RolloverIRA \
  --ticker VTI --shares 100 --date 2025-04-15
```

### `investment withdraw`

`Use: investment withdraw` · `Args: NoArgs`

Withdraw cash from an investment account. Cash is debited; share counts are unchanged.

**Required flags:** `--account`, `--amount`

**Optional flags:** `--date` (default today), `--memo`

```bash
tmoney investment withdraw --account Brokerage --amount 500 --memo "Quarterly draw"
```

---

## `loan`

Set up and inspect amortized loans. `loan add` creates the loan account, an
optional linked asset account, and a monthly loan-shaped payment schedule in one
atomic operation — reusing the same shared record assembly as the TUI loan
wizard, so a loan created from the CLI is identical to one created in the TUI.
The schedule's interest/principal split is recomputed from the live balance
every time it posts (via the shared `scheduled post` path); no new posting
command is needed.

### `loan add`

`Use: loan add` · `Args: NoArgs`

Create a loan: a loan account (a liability, stored as a negative balance), an
optional asset account, and a monthly payment schedule. Provide the monthly P&I
payment with `--payment` (escrow-exclusive), or omit it and pass `--principal`
and `--term-months` to have the payment computed from the amortization formula
and printed for comparison against your statement. A payment that fails to cover
the first month's interest (negative amortization) is refused. A 0% loan books
the whole payment as principal and creates no interest line.

**Required flags:** `--name`, `--rate` (APR, 0–100), `--from-account` (an active,
non-investment account), `--next-payment-date`, and a balance — `--current-balance`
(what you owe today), or `--principal` when only that is given (new loan at
origination).

**Optional flags:**
- `--payment` — Monthly P&I payment, escrow-exclusive. Required unless
  `--principal` and `--term-months` are both given (then it is computed).
- `--principal`, `--term-months`, `--open-date` — Prefill-only origination
  inputs. They are not stored; `--open-date` is recorded as the loan account's
  opening date only for a new loan at origination (balance equals the principal).
- `--interest-category` — Interest category path (`Parent` or
  `Parent:Subcategory`), created if it doesn't exist, or the ID of a category;
  defaults to `Loan:Interest`. Ignored for a 0% loan.
- `--principal-category` — Principal category path (`Parent` or
  `Parent:Subcategory`) labeling the principal transfer line; defaults to
  `Loan:Principal`. Created if it doesn't exist (like `--interest-category`).
  Explicit `--principal-category ""` disables the label. Still applied to a 0%
  loan (which has only a principal line). See
  [`transfer-categories.md`](transfer-categories.md).
- `--escrow "Category=Amount"` — Repeatable fixed escrow pass-through line
  (property tax, insurance, PMI). Categories are created if they don't exist.
- `--payee` — Servicer name (auto-created).
- `--institution` — Lender name.
- `--asset-name`, `--asset-value` — Create a linked asset account (the house or
  car). `--asset-value` is required when `--asset-name` is given.
- `--auto-post` (default off), `--lead-days` (0, 3, or 7; requires `--auto-post`).

```bash
tmoney loan add --name "Mortgage" \
  --current-balance 312450.22 --rate 6.5 --payment 2401.86 \
  --next-payment-date 2026-08-01 --from-account "Checking" \
  --escrow "Housing:Property Tax=650" --escrow "Housing:Home Insurance=120" \
  --payee "Fabrikam Mortgage" --asset-name "123 Main St" --asset-value 450000

tmoney loan add --name "Car Loan" \
  --principal 32000 --rate 5.9 --term-months 60 --open-date 2026-07-01 \
  --next-payment-date 2026-08-01 --from-account "Checking"
```

### `loan list`

`Use: loan list` · `Args: NoArgs`

List every loan account with its balance owed (the liability shown as a positive
magnitude), APR, monthly P&I payment, next payment date, payoff date, and
interest remaining. A loan with no loan-shaped payment schedule shows `—` for the
schedule-derived columns; a loan that never pays off within 100 years shows
`100y+`.

```bash
tmoney loan list
```

### `loan show`

`Use: loan show <name>` · `Args: ExactArgs(1)`

Show a loan's details (balance, APR, P&I payment, escrow, payments left, payoff
date, interest remaining) followed by its remaining-payment amortization table
(`# · Date · Payment · Interest · Principal · Escrow · Balance`). Errors if the
named account is not a loan. Graceful partial states are shown when there is no
live loan-shaped schedule (a completed one does not count), no APR set, negative amortization, or the loan is paid off.

**Optional flags:** `--limit N` (projection rows, default 12), `--all` (show every
remaining payment)

```bash
tmoney loan show "Mortgage"
tmoney loan show "Mortgage" --limit 24
tmoney loan show "Mortgage" --all
```

---

## `price`

Manage and refresh security prices.

### `price add`

`Use: price add` · `Args: NoArgs`

Record a price for a security on a specific date. The source is set to `manual`. Pass `--fetch` to look the price up from a provider for the given date instead of supplying it by hand (stored with `source = api`, on the date of the session that the price is from: the last closed session on or before `--date`).

**Required flags:** `--ticker`, `--date`, and `--price` (omit `--price` when using `--fetch`)

**Optional flags:**
- `--fetch` — Fetch the closing price for `--date` from a provider instead of passing `--price`
- `--provider string` — Price provider name (default `yahoo`; used with `--fetch`)

```bash
tmoney price add --ticker AAPL --date 2024-01-15 --price 150.00
tmoney price add --ticker AAPL --date 2024-01-15 --fetch
```

### `price cleanup`

`Use: price cleanup` · `Args: NoArgs`

Remove transaction-sourced prices justified only by a reinvested dividend or fee liquidation (no buy or sell on that date) — the rows the buy/sell-only auto-price policy no longer creates. Prints a dry-run plan by default; pass `--confirm` to apply. With `--refetch`, tickered securities are replaced by the provider's close for that date instead of deleted (tickerless and hidden securities, fetch failures, and a date whose session can still close are left in place). The rows are written in one transaction: if one write fails, nothing changes. Run `tmoney db backup` first.

**Optional flags:**
- `--confirm` — Apply the cleanup (default: dry-run preview only)
- `--refetch` — Replace tickered prices with the provider's close for that date instead of deleting
- `--provider string` — Price provider for `--refetch` (default `yahoo`)
- `--ticker` / `--isin` / `--name` — Limit to one security (default: all securities)

```bash
tmoney price cleanup
tmoney price cleanup --confirm
tmoney price cleanup --refetch --confirm
```

### `price current`

`Use: price current <ticker>` · `Args: ExactArgs(1)`

Show the most recent price recorded for the security.

```bash
tmoney price current AAPL
```

### `price delete`

`Use: price delete` · `Args: NoArgs`

Remove the recorded price for a security on a specific date — the CLI counterpart to deleting a price in the TUI prices view (both call `price.Service.DeletePrice`). Identify the security with `--ticker`, `--isin`, or `--name`. Errors if no price exists for that date.

**Required flags:** `--date`, plus a security selector (`--ticker`, `--isin`, or `--name`)

```bash
tmoney price delete --ticker AAPL --date 2024-01-15
tmoney price delete --name "MFS Mid Cap Value CT" --date 2024-01-15
```

### `price import`

`Use: price import <file>` · `Args: ExactArgs(1)`

Bulk-import prices from a CSV file. The CSV must have `Date`, `Ticker`, and `Price` columns. An optional `Currency` column picks the security when one ticker is on file in more than one currency; without it, such a row is not imported, and a warning gives the reason. The prices are stored in one transaction: when one of them cannot be stored, none is.

**Optional flags:**
- `--overwrite` — Overwrite existing prices on matching dates

```bash
tmoney price import prices.csv
tmoney price import prices.csv --overwrite
```

### `price list`

`Use: price list <ticker>` · `Args: ExactArgs(1)`

List the price history for a security, optionally filtered by date range.

**Optional flags:**
- `--from string` — Earliest date `YYYY-MM-DD` (inclusive)
- `--to string` — Latest date `YYYY-MM-DD` (inclusive)

```bash
tmoney price list AAPL
tmoney price list AAPL --from 2024-01-01 --to 2024-06-30
```

### `price lookup`

`Use: price lookup` · `Args: NoArgs`

Fetch the closing price for a security on a specific date from a provider and print it, without recording anything. The provider returns the close on or before the requested date, so weekends, holidays, and today while the market is open resolve to the prior trading day. Use this to sanity-check a value before recording it with `price add --fetch`.

**Required flags:** `--ticker`, `--date`

**Optional flags:**
- `--provider string` — Price provider name (default `yahoo`)

```bash
tmoney price lookup --ticker AAPL --date 2024-01-15
tmoney price lookup --ticker GBTC --date 2024-07-31 --provider yahoo
```

### `price update`

`Use: price update [tickers...]` · `Args: ArbitraryArgs`

Refresh closed-session prices from a provider for every visible security with a ticker, or only the supplied tickers. Re-running the same day is a no-op.

**Optional flags:**
- `--provider string` — Price provider name (default `yahoo`)

```bash
tmoney price update
tmoney price update AAPL MSFT
tmoney price update --provider yahoo
```

---

## `reconcile`

Statement reconciliation against an account.

### `reconcile finish`

`Use: reconcile finish` · `Args: NoArgs`

Complete the active reconciliation session. Refuses to finish when the cleared total does not match the statement balance unless `--force` is supplied.

**Required flags:** `--account`

**Optional flags:**
- `--force` — Finish even if the cleared total differs from the statement balance

```bash
tmoney -f personal.tdb reconcile finish --account Checking
tmoney -f personal.tdb reconcile finish --account Checking --force
```

### `reconcile mark`

`Use: reconcile mark <id>...` · `Args: MinimumNArgs(1)`

Mark one or more transactions as part of the active reconciliation session. Reports the running difference between the cleared total and the statement balance.

```bash
tmoney -f personal.tdb reconcile mark <id1> <id2>
```

### `reconcile start`

`Use: reconcile start` · `Args: NoArgs`

Start a reconciliation session against a statement: records the statement date and balance and reports how many unreconciled transactions are eligible to be marked.

**Required flags:** `--account`, `--statement-date`, `--statement-balance`

```bash
tmoney -f personal.tdb reconcile start --account Checking \
  --statement-date 2024-01-31 --statement-balance 850.00
```

For liability accounts (credit card, loan), enter the statement balance
**negated** — servicer statements print a positive amount owed, but
liability balances are stored negative (see `specs/accounts.md`):

```bash
tmoney -f personal.tdb reconcile start --account Visa \
  --statement-date 2024-01-31 --statement-balance -850.00
```

### `reconcile status`

`Use: reconcile status` · `Args: NoArgs`

Show the last completed reconciliation and any active session for the named account.

**Required flags:** `--account`

```bash
tmoney -f personal.tdb reconcile status --account Checking
```

---

## `report`

Reports.

### `report net-worth`

`Use: report net-worth` · `Args: NoArgs`

Generate a net-worth report summarizing total assets, total liabilities, and net worth.

**Optional flags:**
- `--as-of string` — Valuation date `YYYY-MM-DD` (default today)
- `--include-closed` — Include closed accounts in the report

```bash
tmoney report net-worth
tmoney report net-worth --as-of 2024-06-30
tmoney report net-worth --include-closed
```

```
NET WORTH REPORT
================
As of: 2024-01-15

ASSETS
------
Cedar Checking:     $5,234.56
Savings:           $12,000.00
Investment:        $45,678.90
------------------------
Total Assets:      $62,913.46

LIABILITIES
-----------
Visa Card:          $1,234.56
------------------------
Total Liabilities:  $1,234.56

NET WORTH:         $61,678.90
```

### `report spending`

`Use: report spending` · `Args: NoArgs`

Generate a spending-by-category report for a given period. Specify the period with exactly one of `--month`, `--year`, or `--from`/`--to`.

**Optional flags:**
- `--month string` — Period as `YYYY-MM` (e.g. `2024-03`)
- `--year int` — Period as `YYYY` (e.g. `2024`)
- `--from string` — Start of custom date range (`YYYY-MM-DD`)
- `--to string` — End of custom date range (`YYYY-MM-DD`); defaults to today
- `--include-transfers` — Fold categorized transfers into the report (default off,
  preserving the report's transfer-free semantics). Only the outflow leg of a
  categorized transfer counts (no double-count within a pair) and only
  expense-typed categories appear. Works with `--month`, `--year`, or
  `--from`/`--to`. See [`transfer-categories.md`](transfer-categories.md).

```bash
tmoney report spending --month 2024-03
tmoney report spending --year 2024
tmoney report spending --from 2024-01-01 --to 2024-06-30
```

```
SPENDING BY CATEGORY: January 2024
==================================

Category              Amount      % of Total
--------              ------      ----------
Housing               $1,500.00   45.2%
  Rent                $1,500.00
Food                    $523.45   15.8%
  Groceries             $423.45
  Restaurants           $100.00
Transportation          $345.67   10.4%
  Gas                   $245.67
  Maintenance           $100.00
------------------------
Total Spending (USD):  $3,320.12
```

With spending in more than one currency there is one table per currency,
sorted by currency code, each with its own `Total Spending (CUR)` line; a
percentage is of its own currency's total.

### `report holdings`

`Use: report holdings` · `Args: NoArgs`

Show each security held in the active investment accounts, added up across
the accounts, with its percentage of the total and a bar. One Cash row holds
the accounts' uninvested cash, so the total is the investment value in net
worth. A security with no price is valued at its cost basis and marked `~`.
Each currency has its own table and total. When an account cannot be valued,
its currency's total prints `not available` and the command exits non-zero.
See [`design-holdings-report.md`](design-holdings-report.md).

**Optional flags** (at most one; each prints how that security splits across
the accounts; a security with no price has `~` on each value in its split):
- `--ticker string` — The security's ticker
- `--isin string` — The security's ISIN, for a security with no ticker
- `--name string` — The security's exact name, for a security with no ticker

```bash
tmoney report holdings
tmoney report holdings --ticker ACME
tmoney report holdings --name "Cedar 2045 Target Fund"
```

```
HOLDINGS REPORT
===============
As of: January 15, 2024

Security                Name                        Shares    Price    Value        % Total  Cost Basis  Gain
ACME                    Acme Total Market Index     412.5     $245.10  $101103.75   40.0%    $78400.00   $22703.75  ████████████████████
Cedar 2045 Target Fund  Cedar 2045 Target Fund      1850.221  $31.47   $58226.45    23.0%    $49900.00   $8326.45   ███████████▌
GLBX                    Globex International Index  690       $58.32   $40240.80    15.9%    $38100.00   $2140.80   ███████▉
UMBR                    Umbrella Total Bond         410       $72.15   $29581.50    11.7%    $31200.00   -$1618.50  █████▊
Cash                    Uninvested cash                                $12345.67    4.9%     $12345.67              ██▍
INIT                    Initech Corp                60        $151.20  $9072.00     3.6%     $5400.00    $3672.00   █▊
~STRK                   Stark Industries            25        N/A      $2500.00     1.0%     $2500.00    N/A        ▍
TOTAL (USD)                                                            ~$253070.17  100.0%   $217845.67  $35224.50

~ No price on file: the value is the cost basis.
```

```
HOLDING: ACME (Acme Total Market Index)
=======================================
As of: January 15, 2024

Account                 Shares  Value       % of Holding
Maple Invest Brokerage  250     $61275.00   60.6%
Maple Invest Roth IRA   100     $24510.00   24.2%
Cedar HSA Investment    62.5    $15318.75   15.2%
Total                   412.5   $101103.75  100.0%

ACME is 40.0% of all holdings (~$253070.17).
```

### `report allocation`

`Use: report allocation` · `Args: NoArgs`

Show the holdings of the active investment accounts grouped by the asset
class of each security, with each class's number of holdings, value,
percentage of the total, and a bar. The Cash class holds the accounts'
uninvested cash and each security of class `cash`. A holding with no price
is left out of every value and percentage, and a note names it; so the total
is the holdings total less those holdings. Unclassified is always the last
row, and a note tells how to set a class. Each currency has its own table,
total and notes. When an account cannot be valued, its currency's total
prints `not available` and the command exits non-zero. See
[`design-asset-allocation-report.md`](design-asset-allocation-report.md).

**Optional flags:**
- `--asset-class string` — Show the holdings in one class (the values of
  `security list --asset-class`). A class with no holding is an error.

For the split of one security across the accounts, use
`tmoney report holdings --ticker`.

```bash
tmoney report allocation
tmoney report allocation --asset-class mid_cap_stock
```

```
ASSET ALLOCATION
================
As of: January 15, 2024

Asset Class          Holdings  Value       % Total
Large Cap Stock      2         $110175.75  33.6%    ████████████████████
Asset Mixture        1         $58226.45   17.7%    ██████████▌
Mid Cap Stock        2         $45000.00   13.7%    ████████▏
International Stock  1         $40240.80   12.3%    ███████▎
Domestic Bond        1         $29581.50   9.0%     █████▎
Cash                 1         $17345.67   5.3%     ███▏
Real Estate          1         $12500.00   3.8%     ██▎
Small Cap Stock      1         $8000.00    2.4%     █▍
Crypto               1         $6000.00    1.8%     █
Unclassified         1         $1200.00    0.4%     ▏
TOTAL (USD)          12        $328270.17  100.0%

Not included (no price): STRK (Large Cap Stock). Add a price to include it.
1 holding has no asset class. Set one with: tmoney security edit <ticker> --asset-class <class>
```

```
ASSET CLASS: Large Cap Stock
============================
As of: January 15, 2024

Security  Name                     Value       % of Class  % Total
ACME      Acme Total Market Index  $101103.75  91.8%       30.8%
INIT      Initech Corp             $9072.00    8.2%        2.8%
STRK      Stark Industries         no price
Total                              $110175.75  100.0%      33.6%

Not included (no price): STRK. Add a price to include it.
```

---

## `scheduled`

Scheduled (recurring) transactions.

### `scheduled add`

`Use: scheduled add` · `Args: NoArgs`

Create a new scheduled transaction. Frequencies: `daily`, `weekly`, `fortnightly`, `semimonthly`, `monthly`, `quarterly`, `yearly`. Omit `--amount` for a variable-amount schedule.

**Required flags:** `--account`, `--frequency`

**Optional flags:**
- `--amount string` — Scheduled amount; omit for a variable-amount schedule
- `--payee string` — Payee name (auto-created if it doesn't exist)
- `--category string` — Category (`Parent` or `Parent:Subcategory`)
- `--transfer-to string` — Destination account name; makes this a scheduled transfer. Mutually exclusive with `--payee`. `--category` is allowed as an optional non-system label. `--amount` is stored as the negative signed effect on the source account (enter a positive magnitude). Posting the schedule creates a linked transfer pair.
- `--date string` — Start date `YYYY-MM-DD` (default today)
- `--memo string` — Free-form memo
- `--day int` — Day of month (1–31, or `-1` for last day of month)
- `--second-day int` — Second day of month of a `semimonthly` schedule (1–31, or `-1` for last day of month). A `semimonthly` schedule with `--day` needs it, and it must be a different day
- `--occurrences int` — Number of occurrences (omit for indefinite)
- `--end-date string` — End date `YYYY-MM-DD` (omit for indefinite)
- `--auto-post` — Post automatically when due
- `--lead-days int` — Auto-post lead days: `0`, `3`, or `7` (requires `--auto-post`)

```bash
tmoney scheduled add --account Checking --frequency monthly \
  --amount -1500 --payee Landlord --memo "Monthly rent" --day 1
tmoney scheduled add --account Checking --frequency monthly --payee "Electric Co"
tmoney scheduled add --account Checking --frequency monthly --amount -150 \
  --payee Insurance --auto-post --lead-days 3
tmoney scheduled add --account Checking --frequency monthly --amount 250 \
  --transfer-to Savings --category "Savings Goal"
```

### `scheduled delete`

`Use: scheduled delete <id>` · `Args: ExactArgs(1)`

Permanently delete a scheduled transaction template identified by its UUID (find it with `scheduled list --show-ids`). This removes the template only — any transactions already posted from it remain untouched. Multi-line (split/paycheck) templates are deleted here too; their child lines are removed with the template.

```bash
tmoney scheduled delete 0d9f7c2a-…
```

### `scheduled edit`

`Use: scheduled edit` · `Args: NoArgs`

Edit a single-line scheduled transaction identified by its UUID (find it with `scheduled list --show-ids`). Only the supplied flags take effect; at least one editable flag is required. Multi-line (split/paycheck) templates are edited in the TUI.

**Required flags:** `--id`

**Optional flags (at least one required):**
- `--amount string` — New amount; pass an empty string (`--amount ""`) to clear it (variable-amount schedule)
- `--payee string` — New payee name, auto-created if it doesn't exist; `""` clears it. Refused on a transfer schedule (a transfer has no payee).
- `--category string` — New category (`Parent` or `Parent:Subcategory`); `""` clears it. On a transfer schedule it must be a non-system label.
- `--frequency string` — New frequency (`daily`, `weekly`, `fortnightly`, `semimonthly`, `monthly`, `quarterly`, `yearly`)
- `--day int` — New day of month (1–31, or `-1` for last day of month)
- `--second-day int` — New second day of month of a `semimonthly` schedule (1–31, or `-1` for last day of month)
- `--next-date string` — New next occurrence date `YYYY-MM-DD`
- `--account string` — Move the schedule to a different account (by name)
- `--memo string` — New memo; `""` clears it
- `--auto-post` — Post automatically when due (`--auto-post=false` disables)

```bash
tmoney scheduled edit --id <uuid> --amount -1600
tmoney scheduled edit --id <uuid> --frequency weekly --auto-post
tmoney scheduled edit --id <uuid> --payee "" --memo "paused"
```

### `scheduled list`

`Use: scheduled list` · `Args: NoArgs`

List scheduled transactions on the database.

**Optional flags:**
- `--account string` — Filter by account name
- `--due` — Only show occurrences due today or earlier
- `--show-ids` — Show each row's full UUID (for use with `scheduled post`/`skip`/`edit`/`delete`)

```bash
tmoney scheduled list
tmoney scheduled list --account Checking
tmoney scheduled list --due
tmoney scheduled list --show-ids
```

```
SCHEDULED TRANSACTIONS
======================
ID       Next Date   Payee           Account         Amount      Frequency
abc123   2024-01-15  Landlord        Checking        -$1,500.00  Monthly
def456   2024-01-20  Electric Co     Checking        ~$120.00    Monthly
ghi789   2024-01-31  Auto Finance    Checking        -$450.00    Monthly (48 left)

[DUE] 1 scheduled transaction is due
```

### `scheduled post`

`Use: scheduled post <id>` · `Args: ExactArgs(1)`

Post a scheduled transaction (creates a real transaction from it and advances the schedule). `--amount` overrides a variable schedule's posted amount; `--date` overrides the posted date.

**Optional flags:**
- `--amount string` — Override the posted amount (e.g. `-150.00`)
- `--date string` — Override the posted date (`YYYY-MM-DD`)

```bash
tmoney scheduled post <id>
tmoney scheduled post <id> --amount 150.00
tmoney scheduled post <id> --date 2024-03-20
```

### `scheduled skip`

`Use: scheduled skip <id>` · `Args: ExactArgs(1)`

Advance a scheduled transaction to its next occurrence without creating a real transaction.

```bash
tmoney scheduled skip <id>
```

---

## `security`

Manage securities (stocks, ETFs, mutual funds). Security types: `stock`, `etf`, `mutual_fund`, `other`.

### `security add`

`Use: security add` · `Args: NoArgs`

Create a new security. `--ticker`, `--name`, and `--type` are required.

**Required flags:** `--ticker`, `--name`, `--type`

**Optional flags:**
- `--asset-class string` — Asset class (default `unclassified`)
- `--currency string` — Currency code (default `USD`)
- `--exchange string` — Exchange (e.g. `NASDAQ`, `NYSE`)

```bash
tmoney security add --ticker AAPL --name "Apple Inc." --type stock
tmoney security add --ticker VTI --name "Vanguard Total Stock Market" \
  --type etf --asset-class large_cap_stock --exchange NYSE
```

### `security delete`

`Use: security delete <ticker>` · `Args: ExactArgs(1)`

Delete a security. Refuses to delete securities with dependent prices or transactions; use `security hide` instead.

```bash
tmoney security delete AAPL
```

### `security edit`

`Use: security edit <ticker>` · `Args: ExactArgs(1)`

Edit fields on an existing security. Only flags that are supplied take effect. Pass `--ticker` to rename to a new symbol.

**Optional flags:** `--ticker`, `--name`, `--type`, `--asset-class`, `--currency`, `--exchange`

```bash
tmoney security edit AAPL --name "Apple Corporation"
tmoney security edit AAPL --ticker AAPL2
tmoney security edit VTI --asset-class large_cap_stock
```

### `security hide`

`Use: security hide <ticker>` · `Args: ExactArgs(1)`

Mark a security hidden so it no longer appears in default listings. Data is preserved; restore with `security unhide`.

```bash
tmoney security hide AAPL
```

### `security list`

`Use: security list` · `Args: NoArgs`

List securities. Hidden securities are excluded by default.

**Optional flags:**
- `--include-hidden` — Include hidden securities
- `--type string` — Filter by type (`stock`, `etf`, `mutual_fund`, `other`)
- `--asset-class string` — Filter by asset class

```bash
tmoney security list
tmoney security list --include-hidden
tmoney security list --type etf --asset-class large_cap_stock
```

### `security show`

`Use: security show <ticker>` · `Args: ExactArgs(1)`

Show full details for the security.

```bash
tmoney security show AAPL
```

### `security unhide`

`Use: security unhide <ticker>` · `Args: ExactArgs(1)`

Restore a hidden security to default listings.

```bash
tmoney security unhide AAPL
```

---

## `theme`

Manage TUI themes.

### `theme generate-from-wal`

`Use: theme generate-from-wal` · `Args: NoArgs`

Generate a theme TOML from the active pywal palette (`~/.cache/wal/colors.json`, XDG_CACHE_HOME aware). Default output is `$XDG_CONFIG_HOME/tmoney/themes/wal.toml`, which only your user account can read.

**Optional flags:**
- `-o`, `--output string` — Output path (`-` for stdout)

```bash
tmoney theme generate-from-wal
tmoney theme generate-from-wal --output -
tmoney theme generate-from-wal --output /tmp/wal.toml
```

### `theme list`

`Use: theme list` · `Args: NoArgs`

List built-in and user themes. The active theme (per config) is marked with `*`.

```bash
tmoney theme list
```

---

## `transaction`

Per-account transaction management.

### `transaction add`

`Use: transaction add` · `Args: NoArgs`

Create a new transaction. Use a negative amount for an expense, positive for income.

**Required flags:** `--account`; `--amount` (required unless `--split` is used)

**Optional flags:**
- `--payee string` — Payee name (auto-created if it doesn't exist)
- `--category string` — Category (`Parent` or `Parent:Subcategory`).
  Not allowed with `--split` — split lines carry the categories.
- `--date string` — Transaction date `YYYY-MM-DD` (default today)
- `--memo string` — Free-form memo
- `--split string` — Repeatable. Adds a split line and makes the
  transaction a split (multi-line) transaction. See below.

**Splits (`--split`):** each `--split` flag is one line in the form
`Category=amount[:memo]`:

- The name runs up to the first `=`; the amount runs up to the first `:`;
  anything after that first `:` is the line memo (it may itself contain
  `:`). Whitespace around each part is trimmed.
- Amounts are signed and parsed like `--amount`; a zero amount is rejected.
- A line named `Transfer:<Account>=amount[:memo]` is a **transfer line**:
  the amount moves to `<Account>` and a linked counterpart with the negated
  amount is created there. Transferring to the transaction's own account is
  refused.
- Otherwise the name is a category, which must already exist.
- When one or more `--split` flags are given, `--category` is refused and
  `--amount` becomes optional: if given, the signed line sum must equal it
  (a mismatch is an error showing both numbers); if omitted, the parent
  amount is derived from the line sum.

Split parents are shown with a `[N splits]` marker in the Category column of
[`transaction list`](#transaction-list) and
[`transaction search`](#transaction-search). Editing or deleting individual
split lines is done in the TUI.

```bash
tmoney transaction add --account Checking --amount -50.00 --payee "Coffee Shop"
tmoney transaction add --account Checking --amount -120.00 \
  --payee "Electric Co" --category "Bills:Utilities" \
  --date 2024-03-15 --memo "March electric bill"

# Split a grocery run across two categories (parent amount derived from lines):
tmoney transaction add --account Checking --payee "Costco" \
  --split "Food:Groceries=-80.00:weekly shop" \
  --split "Household=-20.00:paper towels"

# Split with a transfer line: $60 expense + $40 moved to Savings:
tmoney transaction add --account Checking --amount -100.00 \
  --split "Food=-60.00" --split "Transfer:Savings=-40.00"
```

### `transaction delete`

`Use: transaction delete <id>` · `Args: ExactArgs(1)`

Permanently delete a transaction by its UUID (find it with
`transaction list --show-ids`). Prints what was deleted. To keep an
auditable record instead, prefer [`transaction void`](#transaction-void).

Refused with a pointer to the right surface:

- a transfer leg → `tmoney transfer delete`
- a split (multi-line) transaction → the TUI
- a void or reconciled row → `transaction void` rows stay as the audit
  record; reconciled rows belong to `tmoney reconcile` (unreconcile first)

```bash
tmoney transaction delete 0d9f7c2a-3f6e-4b1a-9c2d-8e5f6a7b8c9d
```

### `transaction edit`

`Use: transaction edit` · `Args: NoArgs`

Edit a transaction identified by `--txn-id` (find it with
`transaction list --show-ids`). Delta semantics: only the supplied flags
take effect; at least one editable flag is required. Edits dispatch to
the same `transaction.Service.Update` path the TUI edit dialog uses; a
status change uses the narrow status-only update (see
[`transaction-status.md`](transaction-status.md)).

**Required flags:** `--txn-id`

**Optional (editable) flags:**
- `--amount string` — New amount; negative for expenses
- `--date string` — New transaction date `YYYY-MM-DD`
- `--payee string` — New payee name, auto-created if it doesn't exist
  (pass an empty string to clear)
- `--category string` — New category (`Parent` or `Parent:Subcategory`;
  must exist; pass an empty string to clear)
- `--memo string` — New memo (pass an empty string to clear)
- `--status string` — `cleared` or `uncleared` — the scriptable
  equivalent of the register's `c` key. `reconciled` is rejected with a
  pointer to `tmoney reconcile`; `void` with a pointer to
  `transaction void`.

Refused with a pointer to the right surface: transfer legs
(→ `tmoney transfer edit`), split (multi-line) transactions (→ the TUI),
and void or reconciled rows.

```bash
tmoney transaction edit --txn-id <uuid> --amount -45.50
tmoney transaction edit --txn-id <uuid> --category "Food:Groceries" --status cleared
tmoney transaction edit --txn-id <uuid> --memo ""   # clears the memo
```

### `transaction list`

`Use: transaction list` · `Args: NoArgs`

List transactions for an account.

**Required flags:** `--account`

**Optional flags:**
- `--limit int` — Maximum number of transactions to display (`0` = no limit)
- `--from string` — Earliest date (`YYYY-MM-DD`)
- `--to string` — Latest date (`YYYY-MM-DD`)
- `--status string` — Filter by status: `uncleared`, `cleared`, `reconciled`, `void`
- `--show-ids` — Prefix each row with the transaction's UUID (off by default). Useful for scripting `transaction edit` / `transaction delete` / `transfer edit` / `transfer delete` against discovered transaction IDs.

```bash
tmoney transaction list --account Checking
tmoney transaction list --account Checking --limit 20
tmoney transaction list --account Checking --from 2024-01-01 --to 2024-01-31
tmoney transaction list --account Checking --show-ids
```

```
TRANSACTIONS: Cedar Checking
============================
Date        Payee              Category            Amount      Balance
2024-01-15  Kroger             Food:Groceries      -$125.43    $5,234.56
2024-01-14  Employer Inc       Income:Salary      $2,500.00    $5,359.99
2024-01-12  Amazon             Shopping:General    -$45.99     $2,859.99
```

A transfer leg shows `[Transfer]` in the Payee column; when the transfer carries a
category (see [`transfer-categories.md`](transfer-categories.md)), that category is
also shown in the Category column rather than being discarded. A split
(multi-line) transaction shows `[N splits]` in the Category column, where `N`
is the number of split lines.

### `transaction search`

`Use: transaction search <term>` · `Args: ExactArgs(1)`

Search transactions whose payee or memo contains `<term>` (in upper or lower
case). A split transaction also matches when the memo of one of its lines
contains `<term>`; it is listed once, with its total amount. The newest
transaction is first.

**Optional flags:**
- `--account string` — Limit to this account
- `--category string` — Limit to a category: a part of its own name, or its full `Parent:Subcategory` path, in upper or lower case. `Groceries` finds the Groceries of each parent, and `Food:Groceries` only the one under Food. A split transaction matches when one of its lines has such a category. A category that does not exist gives an empty list
- `--from string` — Earliest date (`YYYY-MM-DD`)
- `--to string` — Latest date (`YYYY-MM-DD`)
- `--min string` — Minimum amount (of the total, for a split transaction)
- `--max string` — Maximum amount (of the total, for a split transaction)
- `--show-ids` — Prefix each row with the transaction's UUID (off by default). Useful for scripting `transaction edit` / `transaction delete` / `transfer edit` / `transfer delete` against discovered transaction IDs.

```bash
tmoney transaction search "grocery"
tmoney transaction search "electric" --from 2024-01-01 --to 2024-12-31
tmoney transaction search "restaurant" --account Visa --min 20 --max 100
tmoney transaction search "amazon" --show-ids
tmoney transaction search "market" --category "Food:Groceries"
```

```
SEARCH RESULTS: "amazon"
========================
Account          Date        Payee    Category          Amount
Cedar Checking   2024-01-12  Amazon   Shopping:General  -$45.99
Cedar Checking   2024-01-05  Amazon   Shopping:General  -$23.45
Visa Card        2023-12-28  Amazon   Shopping:General  -$156.78
```

As in `transaction list`, a categorized transfer keeps `[Transfer]` in the Payee
column while its category is shown in the Category column, and a split
(multi-line) transaction shows `[N splits]` in the Category column.

### `transaction void`

`Use: transaction void <id>` · `Args: ExactArgs(1)`

Void a transaction by ID: its amount becomes 0 and its memo becomes `**VOID**`. If the transaction is part of a transfer, the counterpart is voided as well, in the same way.

```bash
tmoney transaction void <id>
```

---

## `transfer`

Transfers between two accounts.

### `transfer add`

`Use: transfer add` · `Args: NoArgs`

Create a transfer between two accounts. The command dispatches
internally by the `(from.Type, to.Type)` combination so any pairing
works — bank↔bank, bank↔investment, investment↔bank, and
investment↔investment. HSA accounts count as investment on either
leg.

| From → To | Service method |
|---|---|
| reg → reg | `transaction.Service.CreateTransfer` |
| reg → inv | `investment.Service.DepositFromAccount` |
| inv → reg | `investment.Service.TransferCash` |
| inv → inv | `investment.Service.TransferCashBetweenInvestments` |

**Required flags:** `--from`, `--to`, `--amount` (must be positive)

**Optional flags:**
- `--date string` — Transfer date `YYYY-MM-DD` (default today)
- `--memo string` — Free-form memo
- `--category string` — Optional category label (`Parent` or `Parent:Subcategory`).
  Must resolve to an **existing** non-system category — unlike `loan add`, it does
  not auto-create the category. Not supported for `investment → investment`
  transfers (neither leg can store a category). See
  [`transfer-categories.md`](transfer-categories.md).

```bash
# Bank → bank
tmoney transfer add --from Checking --to Savings --amount 500.00
tmoney transfer add --from Checking --to Savings --amount 500.00 \
  --date 2024-03-01 --memo "Monthly savings"

# Bank → investment (e.g. 401k contribution)
tmoney transfer add --from Checking --to "Brokerage" --amount 1000.00

# Investment → bank (e.g. brokerage withdrawal)
tmoney transfer add --from "Brokerage" --to Checking --amount 250.00

# Investment → investment (e.g. IRA-to-IRA rollover)
tmoney transfer add --from "Old IRA" --to "Rollover IRA" --amount 5000.00
```

The success confirmation always prints the new transfer-id and both
leg transaction-ids so scripts composing follow-up edits/deletes have
the IDs ready to use.

### `transfer edit`

`Use: transfer edit` · `Args: NoArgs`

Edit a whole-transaction transfer identified by the UUID of either leg
(`--txn-id`). Use `tmoney transaction list --show-ids` to find the ID.
Only the supplied flags take effect (matching `security edit`); at
least one editable flag is required. From/To accounts are not editable
— delete and re-add to move a transfer between accounts. Dispatches by
account type the same way `transfer add` does, so every combination
(bank↔bank, bank↔investment, investment↔investment) is supported.

**Required flags:** `--txn-id`

**Editable flags (at least one required):**
- `--amount string` — New transfer amount (must be positive)
- `--date string` — New transfer date `YYYY-MM-DD`
- `--memo string` — New memo
- `--category string` — New category (`Parent` or `Parent:Subcategory`, existing
  non-system only), mirrored onto both legs; explicit `--category ""` clears the
  category from both legs. Rejected for `investment → investment` transfers.
- `--status string` — New status of the leg that `--txn-id` names: `cleared` or
  `uncleared`. The other leg keeps its own status, because each side of a
  transfer clears on its own; without `--status`, both legs keep theirs.

`--status reconciled` is rejected — reconciling is owned by `tmoney
reconcile`. Reconciled transfers cannot be edited. Transfer-line
splits (e.g. a paycheck's 401k contribution line) are refused with a
pointer to the TUI.

```bash
tmoney -f personal.tdb transfer edit --txn-id <uuid> --amount 600.00
tmoney -f personal.tdb transfer edit --txn-id <uuid> --date 2024-04-01 --memo "fixed date"
tmoney -f personal.tdb transfer edit --txn-id <uuid> --status cleared
```

### `transfer delete`

`Use: transfer delete` · `Args: NoArgs`

Delete both legs of a whole-transaction transfer identified by the
UUID of either leg (`--txn-id`). Use `tmoney transaction list
--show-ids` to find the ID. Dispatches by account type, so every
combination is supported. Reconciled transfers are refused; so are
transfer-line splits (edit/delete those in the TUI).

**Required flags:** `--txn-id`

```bash
tmoney -f personal.tdb transfer delete --txn-id <uuid>
```

### `transfer link`

`Use: transfer link` · `Args: NoArgs`

Scan for pairs of unlinked transactions across accounts whose amounts cancel and whose dates are within `--max-days`, then join the matched pairs into proper transfers. Default is dry-run preview.

**Optional flags:**
- `--confirm` — Execute the linking (default is dry-run preview)
- `--max-days int` — Maximum days between the two postings of a candidate pair (default 5)

```bash
tmoney -f personal.tdb transfer link
tmoney -f personal.tdb transfer link --max-days 3
tmoney -f personal.tdb transfer link --confirm
```

---

## `version`

`Use: version` · `Args: NoArgs`

Print version, build time, and git commit.

```bash
tmoney version
```

---

## Error Handling

### Exit Codes

| Code | Meaning |
|------|---------|
| 0 | Success |
| 1 | Error: the command failed, or its output is not complete |
| 141 | The command only read data, and the reader of its output went away (`tmoney report net-worth \| head -1`). There is no message. Other programs give this code too (128 + SIGPIPE) |

A command whose output to stdout fails, for example on a full disk, exits 1. When it only read data, the message is `the output is not complete: <reason>`. When it saved a change, it still makes its auto-backup, and the message is `the change is saved, but the output is not complete: <reason>. Do not run the command again`. This is also the result when the reader of the output of such a command goes away. When the command itself failed too, its own error comes first.

### Error Output

Errors are written to stderr:

```
Error: Account "Checking" not found
```

Cobra also produces standard error messages for argument-parsing failures (unknown subcommand, missing required flag, wrong number of positional args). Examples:

```
Error: required flag(s) "account" not set
Error: accepts 1 arg(s), received 0
```

## Date Formats

Accepted date formats:

- `YYYY-MM-DD` (preferred): `2024-01-15`
- `MM/DD/YYYY`: `01/15/2024`
- `today`: Current date
- `yesterday`: Previous date

## Amount Formats

Accepted amount formats:

- Plain number: `123.45`
- With sign: `-123.45` or `+123.45`
- With currency: `$123.45` or `USD 123.45`
- Negative expense: `-50` (money out)
- Positive income: `50` or `+50` (money in)

## Configuration

TMoney stores its configuration following the [XDG Base Directory Specification](https://specifications.freedesktop.org/basedir-spec/latest/):

- macOS / Linux: `$XDG_CONFIG_HOME/tmoney/config.json` (defaults to `~/.config/tmoney/config.json`)
- Windows: `%APPDATA%\tmoney\config.json`

Tracked options:

```json
{
  "default_file": "~/Documents/TMoney/personal.tdb",
  "recent_files": [
    "~/Documents/TMoney/personal.tdb",
    "~/Documents/TMoney/business.tdb"
  ],
  "last_file": "~/Documents/TMoney/personal.tdb",
  "theme": "default"
}
```
