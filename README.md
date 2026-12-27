# Terminal Money

A personal finance management application that runs in the terminal. Terminal Money is designed for users who prefer keyboard-driven interfaces and want full control over their financial data.

## Core Philosophy

1. **Local-first**: Your data stays on your computer in a single file
2. **Keyboard-driven**: No mouse required, fast navigation
3. **Dual interface**: TUI for daily use, CLI for scripting and automation
4. **Simple but complete**: Essential features without bloat

## Installation

### Build from Source

Requires Go 1.27 or later, plus a C compiler — the DuckDB bindings use cgo.
The Go 1.27 toolchain does not run on macOS 12 or earlier, so building on a
Mac needs macOS 13 Ventura or later.

```bash
git clone https://github.com/haskovec/tmoney.git
cd tmoney
make install
```

The resulting `tmoney` binary is self-contained with no runtime dependencies.

To build without installing, `make build` leaves a `tmoney` binary in the
checkout.

### Where `make install` puts the binary

| Platform | Destination |
| --- | --- |
| macOS / Linux | `/usr/local/bin/tmoney` |
| Windows | `%GOBIN%\tmoney.exe`, or `%USERPROFILE%\go\bin\tmoney.exe` when `GOBIN` is unset |

On macOS and Linux the destination is controlled by the usual GNU variables:

```bash
make install PREFIX=$HOME/.local   # user-local install, no sudo required
make install BINDIR=/opt/bin       # choose the bin directory outright
make install DESTDIR=/tmp/stage    # staged install, for building packages
sudo make install                  # system-wide, if /usr/local/bin isn't yours
```

`make uninstall` removes the binary again, and honors the same variables — pass
whichever ones you installed with.

Windows has no `/usr/local`, so `make install` there runs `go install`, which
places the binary in the Go bin directory. That avoids a `Program Files`
location needing administrator elevation, and the official Go installer already
adds `%USERPROFILE%\go\bin` to your user `PATH`. If the `tmoney` command isn't
found afterwards, add that directory to your `PATH` and open a new terminal.

### Development toolchain

[`mise`](https://mise.jdx.dev) pins the Go and golangci-lint versions this
project builds and lints with, so a fresh checkout needs no version hunting:

```bash
mise trust     # mise refuses to read an untrusted config, so this is first
mise install   # fetch the pinned Go and golangci-lint
```

`mise install` only downloads the tools; it does not put them on PATH. Activate
mise in your shell profile with `eval "$(mise activate zsh)"`, or the bash/fish
form. Without that, prefix each command with `mise exec --`, for example
`mise exec -- make test`. Run `mise doctor` if a tool still does not appear.

`mise.toml` is the single place those versions live — keep the `go` entry in
step with the `go` directive in `go.mod` when either moves.

mise does not supply the C compiler cgo needs. Install that from the platform:
`xcode-select --install` on macOS, `build-essential` on Debian/Ubuntu, or the
MSYS2 toolchain on Windows.

mise is a convenience, not a dependency. Nothing in the build reads
`mise.toml`, so installing Go and [golangci-lint](https://golangci-lint.run)
by hand works just as well — check `mise.toml` for the versions to match.

## Quick Start

```bash
# Create a new database file
tmoney db create ~/Documents/TMoney/personal.tdb

# Launch the TUI
tmoney ~/Documents/TMoney/personal.tdb

# Or use the CLI to add data
tmoney -f personal.tdb account add --name "My Checking" --type checking --opening-balance 1000
tmoney -f personal.tdb transaction add --account "My Checking" --amount -45.50 --payee "Grocery Store" --category "Food:Groceries"
tmoney -f personal.tdb account balance
```

## Features

### Accounts
- Multiple account types: checking, savings, credit card, investment, HSA, HSA investment, cash, loan, asset
- Per-account currency setting (USD, EUR, GBP). tmoney has no exchange
  rates, so a transfer of any kind (cash, a split's transfer line, shares, or
  a schedule of one) joins two accounts that keep one currency. An account's
  currency cannot change while it has a transfer with an account in another
  currency
- Credit limit for credit card accounts
- Interest rate (APR) for checking, savings, credit card, investment, HSA, HSA investment, and loan accounts
- Investment and HSA investment accounts are lot-tracked by default (override with
  `account add --track-lots=false`, or a "Track lots" checkbox on the New
  Account dialog); existing accounts gain lot tracking via
  `investment enable-lots`, which backfills lots from history
- A Health Savings Account is two account types. `hsa` is the cash side: a
  register account like checking, with payroll contributions in, categorized
  medical expenses out, and a debit card. `hsa_investment` is the invested
  side: it behaves like an investment account with lot tracking on by
  default. Excess cash moves from one to the other as an ordinary transfer.
  Both sit under "Health Savings" in the sidebar.
- Dynamic account dialog that shows only relevant fields for the selected account type
- Open/close account lifecycle: closing records a (back-datable) close date and
  **freezes** the account — no new transactions, edits, or transfers, and it
  drops out of every account picker (Edit Series still shows a schedule's own
  closed account, so you can redirect the schedule) — while staying viewable. Closed accounts
  collect in a dimmed section at the bottom of the sidebar; **Reopen** from the
  Accounts menu (or `account reopen`) brings one back.

### Transactions
- Standard transactions with payee, category, and memo
- Split transactions across multiple categories. A split line can also move
  money to another account; its other side follows the split: a date edit of
  the split moves it too, and its amount changes only in the split's lines
- Linked transfers between accounts, including between two investment
  accounts (e.g., IRA-to-IRA cash rollovers). A single Transfer dialog
  in the TUI handles every combination — bank↔bank, bank↔investment,
  and investment↔investment — with explicit From / To pickers. A transfer
  can carry an **optional category** — a label for *why* money moved (e.g. a
  credit-card payment tagged `Bills:Credit Card`); it is never required and
  never changes balance math. Investment↔investment transfers cannot carry
  one (neither leg has a place to store it)
- Cleared/pending status tracking
- **Running-balance column** in the register (after Amount), showing the
  account balance after each transaction — Quicken-style — so the newest
  row always matches the account balance in the title bar. Void rows carry
  the balance forward unchanged. Investment-account registers show a running
  **cash** balance after Total (cash-affecting rows only; share-only rows like
  Reinvest Dividend and Transfer Shares carry forward). The column appears when
  the terminal is wide enough and hides automatically when space is tight.
- Full-text search with date, amount, and category filters
- Sticky last-used date across every new-transaction dialog (within a
  session) — batch entry in the regular register and any investment
  register (Buy, Sell, Dividend, Reinvest Dividend, cash ops, transfer
  cash, transfer shares) seeds each open with the date of the last
  saved transaction
- Inline category creation from the Category field — pick
  `[+ Add new category…]` to create a new category (with optional
  new parent) without leaving the transaction, split, scheduled,
  paycheck, or loan flow — and on the Transfer and Edit Transfer
  dialogs, the Scheduled Transfer dialog, the single-line transfer
  post-time preview, and the loan wizard's Principal category field

### Categories
- Two-level hierarchy (parent/subcategory, e.g. "Food:Groceries")
- Income vs expense classification
- A file gets the categories that the paycheck wizard uses (Income, Tax, Insurance) when it opens; you make the others
- **Value Adjustment** — a system category (like `Transfer`) for asset
  revaluations. It is created automatically on file open, excluded from
  spending reports, and protected from rename/delete/merge. Unlike
  `Transfer`, it is offered in the category picker — but only for
  **asset**-type accounts. Use it to record changes in what an asset is
  worth:
  - **Home value update**: add a transaction in the asset account's
    register for the delta (e.g. `+15,000` when the estimate rises),
    category `Value Adjustment`.
  - **Straight-line depreciation** (e.g. a car): a plain monthly
    scheduled transaction on the asset account for a fixed negative
    amount, category `Value Adjustment`.

  Because it is a system category, these revaluations never distort your
  spending-by-category report.

### Payees
- Auto-creation on first use. A payee that you type by name, and a default
  loan category, are created with the row, schedule or loan that names them,
  in one write: a save or a command that is refused (for example, a date
  before the account's opening date, or a closed account) leaves no new
  payee or category
- A new payee's name has at most 255 characters and is stored without the
  spaces around it: `" Shop "` is the payee `Shop`. A longer name, or a
  `--payee` of only spaces, refuses the command, save or import row
- A payee's default category goes on a new row that has no category. Set or
  clear it with `payee edit --default-category`, or in the TUI with
  Transactions → Edit Payee…, which Undo can reverse. Rows on file do not
  change. A system category cannot be a default
- Aliases for imports: a pattern gives a payee for the names that a bank
  writes (`CONTOSO MKT 0042` is `Contoso Market`). `payee alias add`, `list`
  and `delete` manage them. When two or more aliases match a name, the most
  specific one wins: an exact alias, then the longest text to start with or to
  contain, then a regular expression

### Scheduled Transactions
- Multiple frequencies: daily, weekly, fortnightly, semimonthly, monthly, quarterly, yearly
- Fixed or indefinite duration
- Variable amount estimation (single-line schedules only)
- **Scheduled transfers** (`t` on the Scheduled view): a recurring transfer
  between two regular accounts — e.g. a monthly credit-card payment from
  Checking, or a savings sweep. Stored as a single-line transfer (From → To);
  posting creates a clean linked transfer pair, identical to an ad-hoc
  transfer. Put an estimate on the schedule and edit the real amount in the
  post-time preview. The recurring transfer can carry an **optional
  category**, which flows onto both legs of every posted pair.
  Investment-account destinations (401k/HSA) use the paycheck/multi-line
  flow instead.
- Post or skip workflow
- **Multi-line templates** for compound events (paychecks, etc.):
  a single scheduled transaction can carry multiple categorized and/or
  transfer lines whose signed amounts sum to the schedule's parent
  amount. Pressing Enter on a due multi-line schedule opens a
  **post-time preview dialog** pre-filled with the template values so
  you can adjust a single occurrence (FICA-penny shifts, holiday
  payday shifts) without changing the underlying template. Date and
  line edits are one-off — the schedule's next occurrence reopens with
  the original template.
- **Paycheck wizard** (Transactions → New Paycheck Schedule…): a
  guided form that creates a multi-line scheduled paycheck, organized
  into five pay-stub-aligned sections — Earnings (multi-line, for
  base salary plus shift differential, imputed income, etc.),
  Pre-tax Deductions, Taxes, Post-tax Deductions, and Net Pay
  Destinations. The wizard is pure UI sugar — the saved record is a
  standard multi-line scheduled transaction. A paycheck-shaped
  schedule can be reopened in the wizard via the **Edit as
  paycheck →** affordance in the Edit Series dialog. See
  [`specs/multiline-splits-and-paycheck.md`](specs/multiline-splits-and-paycheck.md)
  for the full feature spec.

### Loans
- **Loan wizard** (Accounts → New Loan…, or `tmoney loan add`): a guided,
  one-step setup for an amortized loan — it creates the **loan account**
  (a liability, stored as a negative balance), an optional linked **asset
  account** (the house or car), and a **monthly payment schedule**, all in
  one atomic operation. Works both at origination (give the original
  principal + term and let the payment compute) and mid-life (give what you
  owe today and the P&I payment).
- **Recompute-at-post**: a loan payment's interest/principal split is
  **recomputed from the live balance every time it posts** — on manual post,
  the post-time preview, and auto-post — so extra principal payments and APR
  edits automatically reshape every subsequent payment without regenerating
  anything. The split is one categorized **interest** line (default
  `Loan:Interest`), one **principal** transfer line into the loan account
  (moving its negative balance toward zero, labeled `Loan:Principal` by
  default — overridable, or suppressible with an empty value), and zero or
  more fixed **escrow** lines (property tax, insurance, PMI). The principal
  label is preserved on every recompute-at-post. 0% loans book the whole
  payment as principal (and still label the principal line).
- **Amortization view** (`a` on a loan account's register): a live,
  recomputed projection of the remaining payments — balance owed, APR, P&I
  payment, payments left, payoff date, and total interest remaining, over a
  full `# · Date · Payment · Interest · Principal · Escrow · Balance` table.
- **Payoff handling**: when the balance reaches zero the schedule is marked
  completed (and drops out of the due list); a toast suggests closing the
  account. Edit the P&I payment or adopt a hand-built schedule via **Edit as
  loan →** in the Edit Series dialog.
- **CLI**: `tmoney loan add`, `tmoney loan list`, and `tmoney loan show`
  provide full parity (see the CLI Reference below). Full feature spec:
  [`specs/loan-wizard.md`](specs/loan-wizard.md).

### Reports
- Net worth calculation over signed balances (assets + liabilities).
  Liability accounts (credit card, loan) store what you owe as a
  **negative** balance — a $250,000 mortgage sits at −250,000 — and the
  dashboard/report LIABILITIES sections display the raw **signed**
  balance: a debt shows negative (in red), while an overpaid or
  paid-ahead account (positive balance) shows positive — a credit — so
  it no longer reads as a debt. **Upgrade note:** if you previously entered a loan's
  opening balance as a positive number, flip its sign once (edit the
  account's opening balance); credit cards built from purchase
  transactions are already negative and need no change. Net worth for
  files with credit-card debt is now *corrected* — the old
  assets-minus-liabilities math overstated it.
  Net worth as of a date counts only the rows dated on or before it, in
  register and investment accounts alike, so a transfer or a paycheck that
  is posted ahead of its date (`--lead-days`) counts on its date, on both
  sides. `account list` and `account balance` show each account as of
  today, so they give the same net worth as `report net-worth`; the
  register title bar shows every row, also those dated after today. As of
  a past date, an investment account shows the shares it holds today,
  priced as of that date, and a buy or a sell after that date counts with
  its cash.
- Spending by category with monthly/yearly aggregation and visual bars. By
  default the spending report **excludes transfers** (an explicit guard).
  Fold categorized transfers in on demand with `report spending
  --include-transfers` on the CLI, or `t` on the TUI Reports view — only the
  outflow leg of a pair counts (no double-count), only expense-typed
  categories appear, and the TUI toggle is session-only. A period includes
  its first and its last day. With spending in more than one currency, the
  report has one table per currency, each with its own total, and a
  percentage is of its own currency's total: money in different currencies
  is never added
- Holdings across all investment accounts: each security added up, with its
  percentage of the total and a bar, plus one Cash row, so the total is the
  investment value in net worth. Enter (or `report holdings --ticker`) shows
  how a security splits across the accounts
- Asset allocation: the holdings grouped by asset class (Large, Mid and
  Small Cap Stock, bonds, cash, and more), with each class's percentage and a
  bar in the class color. In a terminal that shows kitty images (tested:
  Ghostty and Rex), a pie of the classes is beside the table, in the TUI and
  in `report allocation`. Enter on a class shows its holdings, and `e` there
  edits a security's class

### Prices
- Manual entry, CSV import, and history per security
- Bulk refresh from an online provider (Yahoo Finance by default) stores the latest closed-session price, so reruns on the same day are idempotent; historical closes can also be fetched for a specific date via `price lookup` or `price add --fetch`

### Import / Export
- Import transactions from CSV, QIF, or OFX/QFX files (Quicken / bank
  downloads). Available from File → Import Transactions… in the TUI or
  via `tmoney import` on the CLI. Quicken Mac users export via File →
  Export → Register Transactions to CSV File…
- Multi-account CSV and QIF files (one file containing every account, as
  Quicken emits) are detected automatically: the importer asks you to pick
  which source account to import this pass and which tmoney account it
  maps to. Re-run once per source account.
- Optional duplicate detection: skip or update matched rows
- Preview-then-confirm flow shows what will be created/updated/skipped
  before any changes are written. The preview writes nothing, so a cancel
  leaves the file as it was. It lists the payees that are not on file; the
  import creates each one with the first row that names it, and a row that
  is refused leaves no new payee. It also lists each row that the import
  will refuse, with the reason
- A transfer in a CSV or QIF file is imported as one transfer, with a leg
  in both accounts, when the other account is on file
- Export to CSV or QIF via `tmoney export` on the CLI
- **Link Transfers** (Transactions → Link Transfers… or
  `tmoney transfer link`): when each side of a transfer is imported as
  a separate transaction (typical when importing one account at a time
  from Quicken), this scans for unlinked transactions across accounts
  whose amounts cancel and whose dates are within a few days, and joins
  the matched pairs into proper transfers. Pairs with multiple possible
  partners are flagged as ambiguous and left untouched for manual
  review.

## TUI Interface

Launch the TUI by running `tmoney` with a database file (or no arguments for the default file):

```bash
tmoney                                    # Default file
tmoney ~/Documents/TMoney/personal.tdb    # Specific file
```

The TUI has several views accessible via number keys or the menu bar:

| Key | View | Description |
|-----|------|-------------|
| `1` | Dashboard | Net worth, account balances, due scheduled transactions |
| `2` | Scheduled | Due and upcoming scheduled transactions |
| `3` | Reports | Net worth, spending by category, holdings, and asset allocation reports |
| `4` | Securities | Security master list with add/edit/hide/delete and `u` to refresh prices |
| `5` | Prices | Latest price per security; Enter or double-click drills into one ticker's full history; `u` to refresh prices |
| - | Register | Transaction list for a selected account (open from Dashboard) |

**Terminal restarts.** In a terminal that supports program resume (OSC 7577, for example Rex), tmoney comes back on the same file and screen after the terminal restarts. The screen and its account or report come back; rows, filters and open dialogs do not. When you quit with Ctrl+Q, tmoney does not come back. When a terminal tab or window closes, tmoney shuts down as on a quit: it closes the database and makes the quit backup.

### Keyboard Shortcuts

Press `?` at any time to show the help overlay.

#### Global

| Key | Action |
|-----|--------|
| `?` | Show/hide keyboard shortcuts help |
| `Ctrl+Q` | Quit application |
| `Esc` | Close dialog / go back |
| `Tab` | Next pane / next field |
| `Shift+Tab` | Previous pane / previous field |
| `/` | Search |
| `1` | Dashboard view |
| `2` | Scheduled view |
| `3` | Reports view |
| `4` | Securities view |
| `5` | Prices view |
| `F10` | Activate menu bar |
| `Alt+F` | File menu (also has Import Transactions…) |
| `Alt+E` | Edit menu |
| `Alt+V` | View menu (Theme switcher, Show closed positions toggle) |
| `Alt+A` | Accounts menu (also has New Loan…) |
| `Alt+T` | Transactions menu (also has Link Transfers…, New Paycheck Schedule… and Edit Payee…) |
| `Alt+S` | Securities menu (also has Stock Split…, Merger…, Spin-Off…, Corporate Action History…) |
| `Alt+R` | Reports menu |
| `Alt+H` | Help menu |

#### Navigation

| Key | Action |
|-----|--------|
| `Up` / `k` | Move up |
| `Down` / `j` | Move down |
| `Left` / `h` | Previous |
| `Right` / `l` | Next |
| `Home` / `g` | Go to first item |
| `End` / `G` | Go to last item |
| `PgUp` | Page up |
| `PgDn` | Page down |

#### Dashboard

| Key | Action |
|-----|--------|
| `Enter` | Open selected account register |
| `n` | New account |
| `Up/Down` | Navigate accounts |
| `Left/Right` (`h`/`l`) | Collapse / expand the selected investment account's holdings |

Investment accounts with holdings start collapsed on the dashboard; use
`Left`/`Right` (or `h`/`l`) on the selected account — or click the account's
`▸`/`▾` header with the mouse — to expand or collapse its holdings. Expanding
only the accounts you care about keeps the dashboard short so the totals and
scheduled sections stay in view. Your choices persist for the session.

#### Register (Account Transactions)

| Key | Action |
|-----|--------|
| `n` | New transaction |
| `Enter` | Edit selected transaction |
| `d` | Delete transaction |
| `c` | Toggle cleared status |
| `t` | New transfer |
| `r` | Reconcile account (start a new session) |
| `a` | Amortization schedule (loan accounts only) |
| `/` | Search transactions (investment accounts: filter by security) |
| `Tab` | Switch between sidebar and table |

In a bank, card or loan register, `/` narrows the list as you type to the rows
whose date, payee, category, amount, memo or check number holds the text.
`Enter` keeps the found rows so the register keys act on them, and `Esc`
shows every row again with the cursor kept on the row you found.

On a **loan** account, `a` drills into a read-only **amortization view**: a
header of live loan stats (balance owed, APR, P&I payment, payments left,
payoff date, total interest remaining) over a full remaining-payment table
(`# · Date · Payment · Interest · Principal · Escrow · Balance`). Every figure
is recomputed from the loan's current balance, the account's APR, and the
loan-shaped schedule's derived P&I payment — nothing is stored — so extra
principal payments and rate edits show up immediately. Very long projections
(a tiny principal that never pays off within 100 years) report payoff date and
interest remaining as `100y+`. If no loan-shaped schedule targets the account,
the view shows the balance and APR it can compute plus a hint to run the loan
wizard or adopt an existing schedule. `Esc` returns to the register.

In an investment account, `n` opens a transaction-type selector (Buy, Sell,
Dividend, …) that also includes **Spin-Off…**. Choosing it launches the
spin-off dialog with the **parent** pre-filled to the security on the selected
register row — a convenience door onto the same engine as the Securities-view
`o` shortcut, which remains available. The dialog takes the **resulting share
count** from your statement (the engine's share ratio is derived from the
parent shares you held on the spin-off date) and offers a **Lookup** button
that fetches the spin-off security's close on or before the date. The date stays
as you typed it; when the close is of an earlier day, the dialog shows that day.

In an investment account, `/` opens a **security filter** for drilling into one
holding — handy for auditing a position or hunting down a data-entry error.
Type a ticker or name substring and the register narrows live (matching on both
ticker and full name, so tickerless holdings like collective trusts work too);
the filter line shows the matched security's ticker and full name, or a
`N securities` count while the query is still ambiguous. Press `Enter` when the
query resolves to a single security to **lock** the filter to it, `Esc` to clear
and return to the full register. While filtered the running-balance column and
the total-return header are hidden, and pressing `n` pre-selects the locked
security in the new-transaction dialog. The filter clears when you leave the
register.

#### Portfolio

The sidebar opens an investment account on its portfolio; `p` in its register opens it too.

| Key | Action |
|-----|--------|
| `Enter` | Show the lots of the selected holding (lot-tracking accounts) |
| `Esc` | In the lots, show the holdings again; on the holdings, go back |
| `s` | Stock split for the selected holding |
| `r` | Switch to the register |
| `Tab` | Switch between sidebar and table |

#### Scheduled Transactions

| Key | Action |
|-----|--------|
| `Enter` | Open the post-time preview dialog (edit one occurrence, then save) |
| `s` | Skip occurrence |
| `e` | Edit series — modify the template (affects all future occurrences) |
| `n` | New scheduled transaction |
| `t` | New scheduled transfer (recurring transfer between two accounts) |
| `d` | Delete scheduled transaction |

#### Reports

| Key | Action |
|-----|--------|
| `Left/Right` | Change period |
| `n` | Net worth report |
| `s` | Spending report |
| `i` | Holdings report |
| `Enter` | Holdings: show how the row splits across the accounts (also double-click) |
| `a` | Asset allocation report |
| `Enter` | Allocation: show the holdings of the class, then a holding's split (also double-click) |
| `e` | Allocation: edit the security under the cursor |
| `Left/Right` | Allocation: change the currency (with more than one) |
| `t` | Toggle including categorized transfers (spending report; session-only) |
| `y` | Yearly view |
| `m` | Monthly view |

#### Securities

| Key | Action |
|-----|--------|
| `n` | New security |
| `Enter` | Edit security |
| `h` | Toggle hidden status |
| `d` | Delete security |
| `f` | Toggle show hidden |
| `/` | Search (`Enter` keeps the found securities; `Esc` shows them all again) |
| `p` | View prices for selected security |
| `u` | Update prices for all visible securities from the default provider |
| `s` | Stock split on selected security |
| `m` | Merger with selected security as source |
| `o` | Spin-off from selected security |
| `a` | Open Corporate Actions view, pre-filtered to the selected security |

#### Corporate Action History

Reached via the Securities-view `a` shortcut or **Securities → Corporate Action History…** (`Alt+S`).

| Key | Action |
|-----|--------|
| `Enter` | View details for the selected corporate action |
| `d` | Delete / reverse the selected corporate action |
| `/` | Filter by ticker or type |
| `Esc` | Close the details; clear the filter (also the one that `a` sets); else go back |

Splits, reverse splits, and **spin-offs** are reversible: `d` confirms, then
unwinds the action — for a spin-off, it removes the spun-off child lots,
positions, and generated transactions (the cash-in-lieu sale too), restores
the parent lots' cost basis, and deletes the seeded child price. If the
spun-off shares have already been sold (other than by the spin-off's own
cash-in-lieu sale), or the parent traded on/after the action date, the
reversal **refuses** and names the blocking transaction; nothing is
cascade-deleted. A split dated before a recorded spin-off or merger of its
security refuses too, because the action applied to the shares that the
split gave: reverse the spin-off first. In the same way, a spin-off refuses
when a later merger or spin-off applied to its parent or to its new security,
and when another merger or spin-off gave shares of the new security on the
same date. A later split does not refuse a reversal. Mergers are not yet
reversible.

#### Prices

The Prices view (`5`) opens on a summary list — one row per security
with prices, showing ticker, name, latest price, and the date of that
latest price. Drill into a ticker to see its full price history; press
Esc to return to the list.

When the prices content area is at least 120 columns wide, a chart
panel renders to the right of the list showing the highlighted
ticker's full price history. No keyboard shortcut — it tracks the
cursor automatically.

| Key | Action |
|-----|--------|
| `Enter` | (List) View history for selected ticker · (History) Edit selected price |
| `Esc` | Return to the prices list |
| `n` | New price (history view) |
| `d` | Delete selected price (history view) |
| `i` | Import prices from CSV (history view) |
| `u` | Update prices for all visible securities from the default provider |
| `/` | Search |

The New/Edit Price dialog has a **Lookup** button next to Save/Cancel: it
fetches the provider's close on or before the dialog's Date from the default
provider and fills the Price field (and snaps the Date to the resolved trading
day). On a failed fetch the value is left for manual entry.

In the Edit Price dialog, a new Date moves the price to that date. If the
security already has a price on that date, the edit is refused, so it never
overwrites another price.

#### Dialogs

| Key | Action |
|-----|--------|
| `Tab` | Next field |
| `Shift+Tab` | Previous field |
| `Enter` | Submit / confirm |
| `Esc` | Cancel / close |
| `Up/Down` | Navigate options |
| `Space` | Type space in text fields / toggle checkbox |

### Mouse Support

TMoney supports mouse interaction for common operations. The general
rule is *single click selects, double click opens* — single-clicking a
list or table row only moves the cursor; a double-click on the same
row drills in (open account register, open ticker price history,
etc.). Buttons, menu items, and other affordances activate on a single
click as you'd expect.

| Action | Effect |
|--------|--------|
| Click menu label | Open/close menu dropdown |
| Click dropdown item | Execute menu action |
| Click account in sidebar | Select account |
| Double-click account in sidebar | Open account register |
| Click group header in sidebar | Select group heading |
| Click a dashboard investment account's `▸`/`▾` header | Collapse/expand its holdings |
| Click row in prices list | Select ticker |
| Double-click row in prices list | View that ticker's price history |
| Click transaction row | Select transaction |
| Click sidebar/table area | Switch focus between panes |
| Scroll wheel | Navigate lists and tables |
| Click dialog field | Focus field (text fields position cursor) |
| Click dialog checkbox | Toggle checkbox |
| Click dialog list item | Select item |
| Click dialog button | Activate button (OK, Cancel, etc.) |
| Click dialog `[x]` | Close dialog |
| Scroll wheel in dialog | Scroll list fields |

## CLI Reference

A command exits 0 on success and 1 on an error. A command whose output cannot be written, for example a report to a full disk, exits 1 too. If the command saved a change before that, the error says `the change is saved`: do not run the command again.

The CLI provides full access to all features for scripting and automation.

A few interactive features are deliberately TUI-only: undo/redo (CLI operations are final), the price history chart (`price list` shows the same data), the paycheck wizard, and editing individual split lines (creation via `transaction add --split` is supported).

Undo (`Ctrl+Z`) and redo (`Ctrl+Y`) work for the current session of the TUI. They cover transactions, transfers, accounts, payee defaults, scheduled transactions, reconciliations, securities, prices, corporate actions, and the trades, dividends, cash operations and share transfers of an investment account. They do not cover the price refresh, the import of transactions and Link Transfers. An undo that is not possible any more, because a later change depends on the action, is refused and changes nothing.

### Global Options

```
-f, --file <path>    Specify database file
-h, --help           Show help message
-v, --version        Show version information
```

### Database

```bash
# Create a new database file
tmoney db create ~/Documents/TMoney/finances.tdb

# Create a manual backup of the database
tmoney -f ~/Documents/TMoney/finances.tdb db backup

# Restore the database from a backup file (a safety backup of the
# current state is created automatically before the swap)
tmoney -f ~/Documents/TMoney/finances.tdb db restore /path/to/backup.tdb

# List backups for the database file
tmoney -f ~/Documents/TMoney/finances.tdb db list-backups

# Rebuild the database indexes (repairs a desynced index)
tmoney -f ~/Documents/TMoney/finances.tdb db reindex
```

`db reindex` drops and recreates every secondary index in the file, rebuilding
each from the table data. Use it when an edit, a void, or posting a scheduled
transaction fails with **`FATAL Error: Invalid Input Error: Failed to delete all
rows from index. Only deleted 0 out of 1 rows`** — a DuckDB storage bug that can
leave an index out of sync with its table on disk. Any UPDATE that rewrites the
affected row (DuckDB turns an UPDATE that touches an indexed or FK-backed column
into an internal DELETE+INSERT) then aborts. Reindexing repairs it; it changes no
financial data. Run `tmoney db backup` first.

**Close the TUI before you run it** — the repair opens the file itself, and
DuckDB's file lock refuses it while tmoney holds the file.

Nothing is written when the error appears: the whole transaction rolls back, so
there is no half-posted entry and no risk of a duplicate when you retry. The
error does invalidate the open database handle, so quit and restart tmoney rather
than continuing in that session.

(Status-only changes — reconcile, clear/unclear — sidestep the bug with a narrow
in-place update, so reconciling never needs a reindex; header/amount/transfer
edits, voids, and the schedule advance that follows a post do.)

### Accounts

```bash
# List all accounts
tmoney account list
tmoney account list --include-closed

# Show account details
tmoney account show Checking

# Show all balances with net worth
tmoney account balance

# Create a new account
tmoney account add --name "Checking" --type checking
tmoney account add --name "Visa" --type credit_card --credit-limit 5000
tmoney account add --name "Mortgage" --type loan --interest-rate 6.5
tmoney account add --name "Savings" --type savings \
  --opening-balance 10000 --opening-date 2024-01-15 \
  --institution "First Bank" --currency USD

# Create a lot-tracked investment account (the default for investment/hsa_investment)
tmoney account add --name "Brokerage" --type investment

# Opt a new investment/hsa_investment account out of lot tracking
tmoney account add --name "401k" --type investment --track-lots=false

# A Health Savings Account: the cash side is a register account, the
# invested side is an investment account
tmoney account add --name "Cedar Bank HSA" --type hsa
tmoney account add --name "Maple Invest HSA" --type hsa_investment

# Close an account (default today; back-date with --date). Requires a zero
# balance; the date must be within [max(opening, last txn), today].
tmoney account close "Old Savings"
tmoney account close "Old Savings" --date 2024-03-14

# Reopen a closed account (clears the close date)
tmoney account reopen "Old Savings"

# Edit an account (only the supplied flags change; empty string clears a
# nullable field). Type and opening balance/date are locked while the account
# is closed.
tmoney account edit --name "Checking" --new-name "Main Checking"
tmoney account edit --name "Checking" --institution "Acme Bank" --notes ""

# Change an account's type across ledgers. Without --confirm this prints the
# plan, with net worth before and after, and changes nothing. With it, a
# manual backup is written first, then cash-only investment rows move into
# the register together with any other flag in the same command. Refused if
# the account holds any security row, or if a register account with rows is
# moved the other way.
tmoney account edit --name "Cedar Bank HSA" --type hsa
tmoney account edit --name "Cedar Bank HSA" --type hsa --confirm

# Delete an account (dry-run preview by default; --confirm to delete). Only
# works with no transactions and no scheduled references — otherwise close it.
tmoney account delete "Old Savings"
tmoney account delete "Old Savings" --confirm
```

Closing an account **freezes** it: no new transactions, edits, deletes, status
toggles, or transfers (a transfer is refused if either leg is closed), and it no
longer appears in any account picker or New Scheduled flow (Edit Series still
shows a schedule's own closed account, so you can redirect the schedule). The account
stays viewable (read-only register/portfolio; `account balance` and
`report net-worth --include-closed` still value it). Zero-balance and
close-date-range violations are hard errors; if scheduled transactions still
reference the account, `account close` prints a warning and proceeds (those
schedules are skipped on auto-post and refused on manual post). `account reopen`
clears the close date and unfreezes the account.

New `investment` and `hsa_investment` accounts are **lot-tracked by default** — each
buy opens a lot and sells are allocated against open lots for exact
cost-basis and realized-gain tracking. Pass `--track-lots=false` to
`account add` to opt a new account out (it then uses the average-cost
path); `--track-lots` (or `--track-lots=true`) is the explicit way to
force it on. The flag is ignored for non-investment account types. To
enable lot tracking on an **existing** investment/hsa_investment account — which
backfills lots from its transaction history — use
[`investment enable-lots`](#investment) rather than `account edit`; the
edit command does not flip this flag.

Account types: `checking`, `savings`, `credit_card`, `investment`, `hsa`, `hsa_investment`, `cash`, `loan`, `asset`

The two ledgers: `investment` and `hsa_investment` accounts keep their rows in
the investment ledger (buys, sells, dividends, cash deposits and withdrawals,
no categories); every other type keeps its rows in the register. A register
row cannot go in an investment account: `transaction add`, an import and a
post of a schedule refuse it, and so does a schedule that is not a transfer
(enter cash in the investment register, or with `investment deposit`). A file
saved before this check can still hold such a row; `transaction list
--account` shows it, and `transaction delete` removes it. A type change
that crosses that line is guarded: `account edit --type` (and the Edit Account
dialog) plan the change, show how many rows would move, and apply only after
confirmation. Investment → regular moves cash-only rows and keeps their
transfer links; it is refused when any security row exists. Regular →
investment is refused when the account has any rows, scheduled transactions,
or a reconciliation in progress (finish or cancel it first).
The move cannot be undone. Both the CLI and the TUI write a manual backup
first, and the TUI clears the undo history after the move commits.

An investment account's opening balance is cash it held when it was opened.
It counts in the account's cash and in net worth, before and after any
security is bought, the same way a bank account's opening balance does.

### Transactions

```bash
# List transactions for an account
tmoney transaction list --account Checking
tmoney transaction list --account Checking --limit 20
tmoney transaction list --account Checking --from 2024-01-01 --to 2024-01-31

# Add a transaction (negative amounts for expenses)
tmoney transaction add --account Checking --amount -50.00 --payee "Coffee Shop"
tmoney transaction add --account Checking --amount -120.00 \
  --payee "Electric Co" --category "Bills:Utilities" \
  --date 2024-03-15 --memo "March electric bill"

# Add income
tmoney transaction add --account Checking --amount 3500.00 \
  --payee "Employer Inc" --category "Income:Salary"

# Add a split transaction: repeat --split "Category=amount[:memo]".
# --category is refused with --split; --amount is optional (derived from
# the line sum when omitted, or checked against it when given). A line
# named Transfer:<Account>=amount moves money to another account. Split
# lines are edited in the TUI; list/search mark the parent as [N splits].
tmoney transaction add --account Checking --payee "Costco" \
  --split "Food:Groceries=-80.00:weekly shop" \
  --split "Household=-20.00:paper towels"
tmoney transaction add --account Checking --amount -100.00 \
  --split "Food=-60.00" --split "Transfer:Savings=-40.00"

# Edit a transaction by UUID (find IDs with `transaction list --show-ids`).
# Only supplied flags take effect; "" clears --payee/--category/--memo.
# --status cleared|uncleared is the scriptable register `c` key.
# Transfer legs route to `transfer edit`; splits are edited in the TUI.
tmoney transaction edit --txn-id <id> --amount -45.50 --status cleared
tmoney transaction edit --txn-id <id> --category "Food:Groceries" --memo ""

# Permanently delete a transaction by ID (splits/transfer legs/reconciled
# rows are refused — prefer `void` to keep an auditable record)
tmoney transaction delete <id>

# Void a transaction by ID (amount 0, memo **VOID**; transfer counterparts too)
tmoney transaction void <id>

# Create a transfer between accounts. Dispatches internally by the
# (from, to) account types: bank↔bank, bank↔investment, and
# investment↔investment (e.g. IRA-to-IRA cash rollovers) all work.
tmoney transfer add --from Checking --to Savings --amount 500.00
tmoney transfer add --from Checking --to Savings --amount 500.00 \
  --date 2024-03-01 --memo "Monthly savings"
tmoney transfer add --from Checking --to Brokerage --amount 1000.00
tmoney transfer add --from "Old IRA" --to "Rollover IRA" --amount 5000.00

# Optionally label a transfer with an existing (non-system) category.
# Unlike `loan add`, this does NOT create the category.
tmoney transfer add --from Checking --to Visa --amount 500.00 \
  --category "Bills:Credit Card"

# Edit or delete a transfer by either leg's UUID (find IDs with
# `transaction list --show-ids`). Both work for every account-type
# combination. Only supplied flags take effect on edit; --status sets
# only the leg that --txn-id names, because each side clears on its own.
tmoney transfer edit --txn-id <id> --amount 600.00 --status cleared
# Set, change, or clear the category (an explicit "" clears both legs)
tmoney transfer edit --txn-id <id> --category "Bills:Credit Card"
tmoney transfer edit --txn-id <id> --category ""
tmoney transfer delete --txn-id <id>

# Search transactions (payee and memo; a split also matches on its lines' memos and categories)
tmoney transaction search "grocery"
tmoney transaction search "electric" --from 2024-01-01 --to 2024-12-31
tmoney transaction search "restaurant" --account Visa --min 20 --max 100
tmoney transaction search "transfer" --category "Transfer"
tmoney transaction search "market" --category "Food:Groceries"   # or --category Groceries, for any parent
```

### Categories

```bash
# List the category tree (system categories are tagged [system])
tmoney category list
tmoney category list --type income
tmoney category list --show-ids

# Add a top-level category (defaults to expense) or a subcategory
# (a subcategory inherits its parent's type)
tmoney category add --name "Side Gig" --type income
tmoney category add --name Groceries --parent Food

# Rename by name or by id
tmoney category rename --name Groceries --to "Food & Groceries"
tmoney category rename --id <id> --to Utilities

# Delete by id, exact name, or Parent:Child path
tmoney category delete Food:Snacks

# Merge one category into another (reassigns everything, then deletes the source)
tmoney category merge --from Dining --to "Dining Out"
```

Categories form a two-level tree. A category reference is the same in every
command that takes one (the `category` commands, `--default-category` of `payee edit`, `--category` and the
`--split` lines of `transaction add`, `--category` of `transaction edit`,
`scheduled add`/`edit` and `transfer add`/`edit`): a UUID, a `Parent:Child`
path (spaces around the `:` are ignored), the name of a top-level category,
or the name of one subcategory. A top-level name wins over a subcategory
name, so `Groceries` names a top-level Groceries, not `Food:Groceries`. A
name that more than one category has (for example `Groceries` under `Food`
and under `Shopping`) is refused, and the error names each path — give the
`Parent:Child` path or the UUID (`category list --show-ids`). When two categories have the same full path (a top-level `Travel:Air` and `Air` under `Travel`, names from before the rule below), the error names their UUIDs: give one, or rename one of the categories. A new name, in `category add`, `category rename` or the TUI's new-category dialog, must not contain `:`, as the `:` separates a parent from a subcategory in a path; a name with a `:` that a file already holds stays, still resolves, and can be renamed. System categories (`Transfer`, `Value Adjustment`)
are shown in `category list` but cannot be renamed, deleted, or merged.
`category delete` refuses a category that has subcategories or is still
referenced by transactions, split lines, or scheduled transactions; when
references block it, use `category merge` to reassign them onto another category
first.

### Payees

```bash
# List the payees with their default categories
tmoney payee list
tmoney payee list --show-ids

# Set the default category of a payee: a new row of the payee that has no
# category gets it. --name takes the payee's name or its UUID.
tmoney payee edit --name "Corner Market" --default-category Food:Groceries

# Clear it
tmoney payee edit --name "Corner Market" --default-category ""
```

### Payee Aliases

```bash
# Give a payee for the names that a bank writes (--match is contains by
# default; also starts-with, exact, or regex)
tmoney payee alias add --payee "Contoso Market" --pattern "CONTOSO MKT"
tmoney payee alias add --payee "Contoso Fuel" --pattern "^CONTOSO (GAS|FUEL)" --match regex

# List the aliases with their IDs, in the order in which an import tries them
tmoney payee alias list
tmoney payee alias list --payee "Contoso Market"

# Delete an alias by ID
tmoney payee alias delete <alias-id>
```

An import looks for a payee of exactly the imported name first, and only then
for an alias. So an exact alias for the name of another payee is refused,
because it would have no effect. Letter case does not matter to an alias, and
the spaces around an imported name are ignored. The spaces in a pattern count
(`"AB "` with `starts-with` does not match `ABC`), except those that would keep
it from ever matching: around an exact pattern, and before a `starts-with`
pattern. A pattern that is blank, a regular expression that is not valid, and a
pattern that an alias with the same match type already has are refused. The
same text with another match type is another alias. An alias changes later
imports only, not the rows on file.

### Scheduled Transactions

```bash
# Add a scheduled transaction (fixed amount)
tmoney scheduled add --account Checking --frequency monthly \
  --amount -1500 --payee Landlord --memo "Monthly rent" --day 1

# Variable-amount schedule (estimate at post time)
tmoney scheduled add --account Checking --frequency monthly --payee "Electric Co"

# Auto-post a few days early
tmoney scheduled add --account Checking --frequency monthly --amount -150 \
  --payee Insurance --auto-post --lead-days 3

# Scheduled transfer between accounts (mutually exclusive with --payee;
# --category is allowed as an optional non-system label). Posting it
# creates a linked transfer pair. Enter --amount as a positive magnitude.
tmoney scheduled add --account Checking --frequency monthly --amount 250 \
  --transfer-to Savings --category "Savings Goal"

# List all scheduled transactions
tmoney scheduled list
tmoney scheduled list --account Checking

# List only due scheduled transactions
tmoney scheduled list --due

# Show full UUIDs (needed for `scheduled post`/`skip`/`edit`/`delete`)
tmoney scheduled list --show-ids

# Edit a scheduled transaction by UUID. Only supplied flags take effect;
# "" clears --amount (variable)/--payee/--category/--memo. Multi-line
# (split/paycheck) templates are edited in the TUI.
tmoney scheduled edit --id <id> --amount -1600
tmoney scheduled edit --id <id> --frequency weekly --auto-post
tmoney scheduled edit --id <id> --account Savings --next-date 2024-06-15

# Delete a scheduled transaction template by ID (posted history is kept)
tmoney scheduled delete <id>

# Post a scheduled transaction (create real transaction from it)
tmoney scheduled post <id>
tmoney scheduled post <id> --amount 150.00    # Override amount
tmoney scheduled post <id> --date 2024-03-20  # Override date

# Skip a scheduled transaction (advance to next occurrence)
tmoney scheduled skip <id>
```

Frequencies: `daily`, `weekly`, `fortnightly`, `semimonthly`, `monthly`, `quarterly`, `yearly`. `--day` accepts `1-31` or `-1` for the last day of month. A `semimonthly` schedule posts on two days of the month: give them with `--day` and `--second-day` (for example `--day 15 --second-day -1`). With `--day` it must have a different second day, and its interval must be 1; with no day it posts each 15 days. `scheduled edit` takes both flags, so it can repair an older schedule that has only one day, which posts one time each month. In the TUI, the schedule dialogs show **First Day** and **Second Day** for a Semi-Monthly frequency, with the same rules; a new schedule starts with 1 and 15. The paycheck wizard has the two common pairs (1st & 15th, 15th & last day) and **Semi-Monthly (other days)**, which shows the two fields. A paycheck on a cadence that the wizard does not list (for example quarterly, or each 2 months) opens on an entry that names it, and a save keeps it. An older schedule with no days opens with both fields empty, and continues to post each 15 days until you give it two days. The first occurrence is on the start date, and the later ones are on the two days. Use `--occurrences <n>` or `--end-date <YYYY-MM-DD>` for fixed-duration schedules; omit both for indefinite. `--lead-days` accepts `0`, `3`, or `7` and requires `--auto-post`.

A schedule's next date cannot be before the opening date of an account that a post of it writes to: its own account, the other side of its transfer, or the target of a transfer line. A row cannot be dated before its account's opening date, so such an occurrence could never post. `scheduled add`, `scheduled edit`, and the TUI schedule dialogs and wizards refuse it. A schedule saved with such a date before this check can still be skipped past it (`scheduled skip`), and auto-post skips it with a reason.

A post of a schedule writes its rows with the rules of a row that you enter: `scheduled post --date` refuses a date before the account's opening date, and `--amount 0` is refused, as no row can be $0. A row with no category gets its payee's default category, as in the post preview. A variable amount whose estimate is $0 has no estimate: `scheduled post` asks for `--amount`, and auto-post skips it. `scheduled add`, `scheduled edit` and the TUI schedule dialogs refuse a fixed amount of $0 (leave the amount empty for a variable amount) and a schedule that is not a transfer in an investment account; auto-post skips such a schedule saved before these checks, with a reason.

`scheduled add`, `scheduled edit` and the TUI refuse a schedule on a closed account, a transfer between two investment accounts that has a category, and an end date of 0001-01-01. A schedule whose account was closed later can still be edited, and can stay on that account; only a move onto a closed account is refused.

Auto-post runs when the TUI opens a file, and when a CLI command that writes data opens it. It posts each auto-post schedule that is due. Each schedule posts on its own: a schedule that fails (an error, not a skip) writes nothing, and auto-post still posts the other schedules. tmoney then shows how many transactions it posted and the error, which names the ID and the due date of each schedule that failed. In the TUI, one undo removes all that the auto-post posted. A CLI command that auto-posts makes one auto-backup at its end, also when the command itself fails or has nothing to change.

A CLI command that only reads (a list, a report, `transaction search`, `export`, or a preview without `--confirm`) does not auto-post. When schedules are due, it prints one line on stderr, for example `2 schedules are due to auto-post`. The figures of that command do not count those schedules yet. A schedule that auto-post would skip is not in that number. The notices of the auto-post also go to stderr, so stdout has only the output of the command.

`scheduled post`, `skip`, `edit` and `delete` act on the occurrence that is due now: the auto-post of that command leaves out the schedule that you name, and posts the others. An auto-post schedule that is still due after the command posts at the next open that auto-posts.

### Reconciliation

```bash
# Start a reconciliation session against a statement
tmoney -f personal.tdb reconcile start --account "Checking" \
  --statement-date 2024-01-31 --statement-balance 850.00

# Mark one or more transactions cleared (the status is saved)
tmoney -f personal.tdb reconcile mark <id> [<id> ...]

# Set marked transactions back to uncleared
tmoney -f personal.tdb reconcile unmark <id> [<id> ...]

# Finish the active session: reconcile the cleared transactions
# (refuses to close with a non-zero diff unless --force is given)
tmoney -f personal.tdb reconcile finish --account "Checking"
tmoney -f personal.tdb reconcile finish --account "Checking" --force

# Show reconciliation status for an account
tmoney -f personal.tdb reconcile status --account "Checking"
```

`reconcile start` records the statement date and balance and reports
the count of unreconciled transactions on or before the statement
date. For liability accounts (credit card, loan), enter the statement
balance **negated**: servicer statements print a positive amount owed,
but liability balances are stored negative — a card statement showing
$850.00 owed is entered as `--statement-balance -850.00`.

The CLI reconciles with the cleared status of each transaction.
`reconcile mark` sets each transaction that you give to cleared, and
the status is saved, so you can mark the rows of a statement in more
than one command; the registers show it too. A transaction that is
already cleared stays cleared, and a reconciled one is left as it is
(the cleared total counts it already). `reconcile unmark` sets cleared
transactions back to uncleared, and refuses a reconciled one. Each
command reports the cleared total and the difference from the
statement balance. They need an active session for the account, and
they refuse a transaction of another account, a void one, or one dated
after the statement date; when one transaction is refused, none is
changed. A leg of a transfer, or the counterpart of a split's transfer
line, clears on its own: the other side does not change.

`reconcile finish` reconciles every cleared transaction dated on or
before the statement date and closes the session. Uncleared
transactions stay uncleared, for a later statement. It refuses to
finish if the cleared total differs from the statement balance, unless
`--force` is supplied. `reconcile status` shows the last completed
reconciliation and any active session for the account, with the count
of cleared transactions, the cleared total and the difference. The TUI
reconcile view keeps its own check marks and reconciles the checked
transactions.

### Securities

```bash
# Add a new security
tmoney -f personal.tdb security add --ticker AAPL --name "Apple Inc." --type stock
tmoney -f personal.tdb security add --ticker VTI --name "Vanguard Total Stock Market" \
  --type etf --asset-class large_cap_stock --exchange NYSE

# Add a security that has NO ticker (e.g. a collective trust held in a 401k).
# The ticker is optional; record an ISIN as a stable identifier if you have one.
tmoney -f personal.tdb security add --name "MFS Mid Cap Value CT" --type other \
  --isin US0378331005

# Reference a tickerless security on any security/price/investment command by
# --isin or exact --name instead of --ticker
tmoney -f personal.tdb security show --isin US0378331005
tmoney -f personal.tdb investment buy --account "Acme 401k" \
  --name "MFS Mid Cap Value CT" --shares 12.34 --price-per-share 25.10

# List securities
tmoney -f personal.tdb security list
tmoney -f personal.tdb security list --include-hidden
tmoney -f personal.tdb security list --type etf
tmoney -f personal.tdb security list --asset-class large_cap_stock

# Show details for one security
tmoney -f personal.tdb security show AAPL

# Edit fields on an existing security (only supplied flags take effect)
tmoney -f personal.tdb security edit AAPL --name "Apple Corporation"
tmoney -f personal.tdb security edit AAPL --ticker AAPL2          # rename
tmoney -f personal.tdb security edit VTI --asset-class total_market

# Hide a security from default listings (data is preserved)
tmoney -f personal.tdb security hide AAPL

# Restore a hidden security to default listings
tmoney -f personal.tdb security unhide AAPL

# Permanently delete a security (refuses if prices or transactions exist)
tmoney -f personal.tdb security delete AAPL
```

Security types: `stock`, `etf`, `mutual_fund`, `other`. `--name` and
`--type` are required for `security add`; `--ticker` is **optional** —
a security may have a name but no ticker (e.g. a collective investment
trust held in a 401k that no price provider quotes). Such securities are
priced only from transaction data and are skipped by the online price
refresh. Record an optional `--isin` (ISO 6166, validated) as a stable,
unique identifier. `--currency` defaults to `USD` and `--asset-class`
defaults to `unclassified`. To reference a tickerless security on the
`security show/hide/unhide/delete`, `price add/list/current`, and
`investment` commands, pass `--isin <ISIN>` or `--name "<exact name>"`
in place of the ticker (exactly one selector; an ambiguous name is
rejected). `security edit` is identified by its positional ticker and
gains an `--isin` flag to set or change the ISIN; edit a tickerless
security from the TUI Securities view. The Currency list of the TUI security
dialog has the common codes, and the edit dialog of a security in another
code also lists that code, so a Save keeps it.
`security list` excludes hidden securities by default; pass
`--include-hidden` to show them, and filter the list with `--type` or
`--asset-class`. `security show <ticker>` prints the full record for a
single security (errors if the ticker is unknown). `security edit
<ticker>` updates only the fields whose flag is supplied; pass
`--ticker` to rename the security to a new symbol. `security hide
<ticker>` marks the security as hidden so it no longer appears in
default listings (use `--include-hidden` on `security list` to see it,
or `security unhide <ticker>` to restore visibility). `security delete
<ticker>` permanently removes a security; it refuses to run if any
prices or transactions still reference it and suggests `security hide`
in that case.

### Reports

```bash
# Net worth report
tmoney report net-worth
tmoney report net-worth --as-of 2024-06-30
tmoney report net-worth --include-closed

# Spending by category - monthly
tmoney report spending --month 2024-03

# Spending by category - yearly
tmoney report spending --year 2024

# Spending by category - custom date range (give one period only: --month,
# --year, or --from/--to)
tmoney report spending --from 2024-01-01 --to 2024-06-30

# Fold categorized transfers into the spending report (works with
# --month, --year, or --from/--to)
tmoney report spending --month 2026-07 --include-transfers

# Holdings across all investment accounts, and one security's split
tmoney report holdings
tmoney report holdings --ticker ACME

# Holdings by asset class, and the holdings in one class
tmoney report allocation
tmoney report allocation --asset-class mid_cap_stock
```

### Prices

```bash
# Manually record a price for a security on a specific date
tmoney -f personal.tdb price add --ticker AAPL --date 2024-01-15 --price 150.00

# Delete the price for a security on a specific date
tmoney -f personal.tdb price delete --ticker AAPL --date 2024-01-15

# List recorded prices for a security
tmoney -f personal.tdb price list AAPL
tmoney -f personal.tdb price list AAPL --from 2024-01-01 --to 2024-06-30

# Show the most recent price for a security
tmoney -f personal.tdb price current AAPL

# Bulk-import prices from a CSV file (Date,Ticker,Price columns)
tmoney -f personal.tdb price import prices.csv
tmoney -f personal.tdb price import prices.csv --overwrite

# Look up the provider's closing price on or before a date (prints, does not store)
tmoney -f personal.tdb price lookup --ticker AAPL --date 2024-01-15
tmoney -f personal.tdb price lookup --ticker AAPL --date 2024-01-15 --provider yahoo

# Record a price by fetching it from the provider instead of passing --price
tmoney -f personal.tdb price add --ticker AAPL --date 2024-01-15 --fetch

# Remove legacy reinvest/fee-liquidation prices (dry-run; add --confirm to apply)
tmoney -f personal.tdb price cleanup
tmoney -f personal.tdb price cleanup --refetch --confirm
```

`price add` requires `--ticker` and `--date`, plus either `--price` or
`--fetch`. With `--price` the value is stored with `source = manual`.
Re-adding a price for a date that already has one returns an error.

`price delete --ticker X --date YYYY-MM-DD` removes the recorded price for
a security on that exact date — the CLI counterpart to deleting a price in
the TUI prices view (both go through the same service). Identify the
security with `--ticker`, `--isin`, or `--name`; it errors if no price
exists on that date.

`price cleanup` removes legacy transaction-sourced prices that are justified
only by a reinvested dividend or fee liquidation (no buy or sell on that
date) — the rows the buy/sell-only auto-price policy no longer creates. It
prints a dry-run plan by default; pass `--confirm` to apply. With `--refetch`,
tickered securities are replaced by the provider's close for that date instead
of deleted (tickerless and hidden securities, fetch failures, and a date
whose session can still close are left in place). The rows are written
together: if one write fails, nothing changes. Limit to one security with
`--ticker` / `--isin` / `--name`. Run `tmoney db backup` first.

`price add --fetch` fetches the closing price for `--date` from the
provider (Yahoo by default; override with `--provider`) instead of
requiring `--price`, and stores it with `source = api`. Exactly one of
`--price` or `--fetch` is given. The provider returns the close *on or
before* `--date`, so a weekend or holiday date resolves to the prior
trading day, and so does today's date while the market is open. The price
is stored on the date of the session that it is from.

`price lookup --ticker X --date YYYY-MM-DD` fetches and prints the
provider's closing price on or before that date — it does **not** store
anything. It prints the resolved value and date so you can copy it into
`price add` or sanity-check it before recording. `--provider` defaults
to `yahoo`.

> **Sanity-check the ticker.** Some symbols are ambiguous on the
> provider. On Yahoo, `BTC` and `ETH` are the Grayscale Bitcoin/Ethereum
> Mini Trust ETFs (closing prices around $5–$6), while spot crypto trades
> under `BTC-USD` / `ETH-USD` (tens of thousands of dollars). Because
> `price lookup` prints the fetched value and date, verify both before
> using the number — a ~$60k print for a `BTC` ETF row means you fetched
> the wrong instrument.

`price list <ticker>` prints the price history for a security.
Optional `--from` and `--to` flags limit the date range
(YYYY-MM-DD, both inclusive).

`price current <ticker>` prints the most recent price on or before
today for a security, including the date and source.

`price import <file>` bulk-loads prices from a CSV file containing
`Date`, `Ticker`, and `Price` columns. An optional `Currency` column picks the security when one ticker is on
file in more than one currency; without it, such a row is not imported
and the import says why. Imported rows are stored with
`source = import`. Existing prices on matching dates are skipped
unless `--overwrite` is passed. The prices are stored together: when one
of them cannot be stored, none is. A row of a hidden security is not
imported, and the summary counts such rows on a line of their own.

### Update Prices

```bash
# Refresh prices for all visible securities with a ticker (default: yahoo)
tmoney -f personal.tdb price update

# Refresh only specific tickers
tmoney -f personal.tdb price update AAPL MSFT

# Choose a different provider (must be registered)
tmoney -f personal.tdb price update --provider yahoo
```

Each run fetches the latest *closed-session* price from the provider and stores it as `source = api`. Hidden securities, securities without a ticker, and securities whose currency does not match the provider's are skipped silently or with a note. If the security already has a price on the date the provider returned, from any source (manual, import, transaction or api), that price is left alone and the ticker shows as up-to-date (so re-running the same day is a no-op). A later price on file, such as a trade today when the quote is yesterday's close, does not change this.

The command prints a per-ticker table followed by a summary like `4 updated, 1 up-to-date, 0 skipped, 0 failed` and exits non-zero if any ticker failed.

### Investment

```bash
# List recorded corporate actions (splits, mergers, spin-offs), newest first
tmoney -f personal.tdb investment actions

# Filter to one security (matched as subject or target) or one action type
tmoney -f personal.tdb investment actions --ticker AAPL
tmoney -f personal.tdb investment actions --type merger --show-ids
```

`investment actions` is a read-only view of the recorded corporate
actions — the CLI counterpart of the TUI's corporate-action history.
It takes no required flags; list everything, or narrow with `--ticker`
/ `--isin` / `--name` (matched as the action's subject *or* target) and
`--type` (`split`, `reverse_split`, `merger`, `spin_off`). Pass
`--show-ids` to print each action's UUID. Record actions with
`investment split`, `investment merge`, and `investment spin-off`.

```bash
# Buy shares with a total amount (cash debited from the account)
tmoney -f personal.tdb investment buy --account Brokerage --ticker AAPL \
  --shares 10 --amount 1500

# Buy shares specifying the price per share
tmoney -f personal.tdb investment buy --account Brokerage --ticker AAPL \
  --shares 10 --price-per-share 150

# Optional commission, custom date, and memo
tmoney -f personal.tdb investment buy --account Brokerage --ticker AAPL \
  --shares 10 --amount 1510 --commission 10 --date 2024-06-15 --memo "AAPL dip"
```

`investment buy` requires `--account`, `--ticker`, and `--shares`. Supply
either `--amount` (total cost), `--price-per-share`, or both. Commission
defaults to `0`; date defaults to today. If lot tracking is enabled on
the account, a new lot is opened. tmoney keeps a cost per share to 4
decimal places, so a buy or reinvest whose price per share is above `$0`
but rounds to `$0.0000` is refused: its shares would have no cost basis.
A price of exactly `$0` is accepted.

Pass `--catch-up-splits` to repair a **back-dated** buy on a lot-tracked
account: after recording the buy at its real (pre-split) shares and
price, it applies any existing split / reverse-split corporate actions
dated on or after the buy to the *new lot only*, exactly as if the buy
had been entered before those splits. Use it when you enter a purchase
that predates a split you've already recorded — enter the raw historical
shares and let the flag scale the lot. It is a no-op on a non-lot
account (those replay splits automatically) or when no later split
exists. A non-lot account cannot replay a security whose transactions do
not agree with a merger or spin-off of it (see below), so there a buy dated
on or before a recorded split is refused.

> **Cash balances may go negative.** Buys, fees, withdrawals, and cash
> transfers never block on the running cash balance. This is by design:
> historical data entry from a brokerage statement frequently lists the
> day's sales after the day's buys, so requiring a positive running
> balance would force the user to reorder same-date transactions. The
> register simply shows a negative cash figure until the offsetting
> deposit/sell is entered.

```bash
# Sell shares at a price per share (cash credited to the account)
tmoney -f personal.tdb investment sell --account Brokerage --ticker AAPL \
  --shares 5 --price-per-share 160

# Sell with total proceeds and a commission
tmoney -f personal.tdb investment sell --account Brokerage --ticker AAPL \
  --shares 5 --amount 800 --commission 10

# For lot-tracked accounts, allocate the sell against a specific open lot
tmoney -f personal.tdb investment sell --account Brokerage --ticker AAPL \
  --shares 5 --price-per-share 160 --lot <lot-id>

# Or take the shares from more than one lot
tmoney -f personal.tdb investment sell --account Brokerage --ticker AAPL \
  --shares 5 --price-per-share 160 --lot <lot-id>:2 --lot <lot-id>:3
```

`investment sell` requires `--account`, `--ticker`, and `--shares`.
Supply either `--amount` (the proceeds after the commission),
`--price-per-share`, or both. The commission comes out of the proceeds:
the cash credited is the shares times the price, less the commission, so
`--shares 5 --amount 800 --commission 10` is a price of $162. With
`--price-per-share`, the commission must be less than the shares times
the price. Commission defaults to `0`; date defaults to today. On an
account that tracks lots, a sell with no `--lot` takes its shares first in,
first out (the oldest lot first) from the lots that are open on its date,
and is refused when those lots hold fewer shares. `--lot <id>` takes all the
shares from one lot. To take from more than one lot, give `--lot` one time
for each lot, as `--lot <id>:<shares>`; the shares must add up to
`--shares`. The same `--lot` rules apply to `investment fee-liquidation`,
`investment transfer` and `investment edit`. A sell, fee liquidation or share
transfer cannot take shares from a lot that was opened after its date. On an account that does not track lots, the account
must hold the shares on the sell date, not only today. A back-dated sell is
refused if a later sell or fee liquidation would then be short of
shares. A back-dated buy, reinvest, sell or fee liquidation changes the
average cost that the later rows use, and tmoney recalculates the
position from the ledger to include this. On one date, the rows that add
shares (buys, reinvests, shares received) come before the rows that
remove shares (sells, fee liquidations, shares sent), in whatever order
you entered them. Thus a sell uses the average cost after all the buys
of its date.

```bash
# List the investment register (newest first)
tmoney -f personal.tdb investment list --account Brokerage

# Filter by security, type, or date range; print UUIDs for scripting
tmoney -f personal.tdb investment list --account Brokerage --ticker AAPL \
  --from 2024-01-01 --show-ids
```

`investment list` requires `--account` and prints the account's
investment transactions — date, type, security, shares, price, amount,
and status. Optional filters: `--ticker`, `--type`, `--from`/`--to`, and
`--limit`. Pass `--show-ids` to prefix each row with the transaction's
UUID for use with `investment edit`.

```bash
# Fix a fat-fingered share count, keeping the dollar amount (price re-derives)
tmoney -f personal.tdb investment edit --txn-id <uuid> --shares 1.587

# Move a buy to the right date and annotate it
tmoney -f personal.tdb investment edit --txn-id <uuid> --date 2024-01-16 \
  --memo "fixed date"

# Mark a transaction cleared (the register `c` key, scriptable)
tmoney -f personal.tdb investment edit --txn-id <uuid> --status cleared
```

`investment edit` requires `--txn-id` (find it with `investment list
--show-ids`) plus at least one editable flag: `--date`, `--shares`,
`--amount`, `--price-per-share`, `--commission`, `--memo`, or
`--status`. Only the supplied flags take effect; the account and
security are not editable.
It routes through the same update paths as the TUI's edit dialogs, so
positions and lots are reversed and re-applied — the re-created row gets
a new UUID. On one date, a row that adds shares always comes before a row
that removes shares, so an edit can move a buy to the date of the sell
that needs it. An edit that keeps the date keeps the row's place among
the rows of its kind on that day. On an account that does not track lots, an edit or a
delete (in the TUI) of a buy, reinvest, sell or fee liquidation
recalculates the position from the ledger. Thus a sell that sold the
whole position comes back at its average cost. An edit or a delete that
a later sell or fee liquidation needs (it would be short of shares) is
refused, and nothing changes. A security whose transactions do not agree
with a merger or spin-off of it (see below) cannot be recalculated from the
ledger, so its stored position is changed instead. An edit or a delete that
would bring back shares with no cost basis, or leave negative shares or
cost, is refused. An edit keeps the row's cleared
status, in the TUI too; only a row that moves to another account starts
pending there. An edit of a row dated on or before a split keeps the split
on its lot: enter the shares and the price of the row's date, and the lot
stays in the units of today. `--status
cleared|pending` sets it explicitly via a narrow status-only update (a
status-only edit keeps the UUID), and `--status reconciled` is rejected.
Reconciled transactions and transfer legs are refused (use `tmoney
reconcile` / `transfer edit`).

On an account that tracks lots, you can edit a buy or a reinvested dividend
after a later row took shares from its lot. The later rows keep that lot,
and their gains get the new cost. A share transfer that sent shares of the
lot on gets the new cost and purchase date, in both accounts. An edit of a
share transfer (in the TUI) keeps the lots that it opened in the receiving
account in the same way. The edit is refused when the lot would have fewer
shares than the later rows took, when a later row would be dated before the
edited one, when the shares went to an account that is now closed, or when
the cost or the date changes and a split, spin-off or merger came after the
row.

On an account that tracks lots, an edit of a sell or a fee liquidation with
no `--lot` keeps the lots that the row took from, as far as they go. It
takes from each of them up to what the row took, the lot with the oldest
purchase first, so an edit that keeps the shares keeps the row's lots, and an
edit to fewer shares gives back the newest lots first. An edit to more
shares takes the rest first in, first out from the lots that are open on
the row's date. Only lots that are open on the row's date count, so an edit
that moves the row before one of its lots was bought takes those shares from
other lots. `--lot` names the lots, as for `investment sell`, and can be
given alone:

```bash
# Take the 8 shares of a sell from two lots
tmoney -f personal.tdb investment edit --txn-id <uuid> --shares 8 \
  --lot <lot-id>:5 --lot <lot-id>:3
```

In the TUI, the type selector of an edit can also change the row's type, for
example a buy that should be a dividend. The edit takes back the shares of
the old row (or gives them back, for a sell), and is refused when a later
sell needs them. A transfer leg and a row that a corporate action made keep
their type, and no other row can change to a share transfer. Share-transfer
edits keep the status of each side. A share transfer whose other account is
closed cannot be edited.

In an account that tracks lots, the TUI edit of a sell or a share transfer
shows a field for each lot that the edit can take shares from, filled with
the shares that the row took from that lot. The lots are as they are when the
edit has given back the row's shares, so a lot that the row closed is there
again, and a Save that changes no lot keeps the row's lots. With every lot
field empty or 0 (in any spelling, such as `0.00`), the edit names no lot and keeps the row's lots as far as they go,
as `investment edit` with no `--lot` does. A new sell or share transfer in
the TUI takes its shares first in, first out from the lots that are open on
its date, as in the CLI. An edit dialog keeps the row's security when the security is
hidden, and shows "(hidden)" after its name. Each money field of an edit
dialog shows all the decimal places that tmoney keeps (4 for an amount, 8
for a price per share), so a Save that changes no field changes no amount.

```bash
# Record a cash dividend (cash credited to the account, share count unchanged)
tmoney -f personal.tdb investment dividend --account Brokerage --ticker AAPL \
  --amount 125.50

# Optional date and memo
tmoney -f personal.tdb investment dividend --account Brokerage --ticker AAPL \
  --amount 125.50 --date 2024-04-15 --memo "Q1 dividend"
```

`investment dividend` requires `--account`, `--ticker`, and `--amount`. The
share count is unchanged; cash is credited to the account. Date defaults
to today.

```bash
# Reinvest a dividend into additional shares (no cash leaves the account)
tmoney -f personal.tdb investment reinvest --account Brokerage --ticker AAPL \
  --shares 2 --price-per-share 150

# Reinvest specifying the total dividend amount
tmoney -f personal.tdb investment reinvest --account Brokerage --ticker AAPL \
  --shares 2 --amount 300

# Optional date and memo
tmoney -f personal.tdb investment reinvest --account Brokerage --ticker AAPL \
  --shares 2 --price-per-share 150 --date 2024-04-15 --memo "DRIP Q1"
```

`investment reinvest` requires `--account`, `--ticker`, and `--shares`.
Supply either `--amount` (total dividend), `--price-per-share`, or both.
Shares are added to the position and no cash leaves the account. Date
defaults to today.

```bash
# Record a fee in an investment account (cash debited; share count unchanged)
tmoney -f personal.tdb investment fee --account Brokerage --amount 25 \
  --memo "Annual fee"

# Optional date
tmoney -f personal.tdb investment fee --account Brokerage --amount 25 \
  --date 2024-04-15
```

`investment fee` requires `--account` and `--amount`. Cash is debited
from the account; share counts are unchanged. Date defaults to today.

```bash
# Pay a fee by liquidating shares (no cash effect; share count drops)
tmoney -f personal.tdb investment fee-liquidation --account "Acme 401k" \
  --ticker FXAIX --shares 0.123 --amount 5.00

# Specify the price per share instead of the fee total
tmoney -f personal.tdb investment fee-liquidation --account "Acme 401k" \
  --ticker FXAIX --shares 0.123 --price-per-share 40.65 \
  --memo "Q2 recordkeeping fee"
```

`investment fee-liquidation` records a fee paid by **selling shares of a
security** rather than debiting cash — the model some retirement plans
(e.g. a 401k) use when there's no cash balance to charge. The
share count drops and the dollar amount is booked as a fee, with **no net
cash effect**. It requires `--account`, `--ticker`, and `--shares`, plus
either `--amount` (the fee total) or `--price-per-share` (the third value
is derived). A commission comes out of the proceeds, so the fee total is
the shares times the price, less the commission, and the fees paid are
the fee total plus the commission. Commission defaults to `0`; date
defaults to today. On a lot-tracked account the shares are drawn FIFO
(oldest lot first) from the lots open on the date by default; `--lot` names
the lots instead, as for `investment sell`. In the TUI, choose **Fee via Liquidation**
from the investment register's `n` transaction-type selector.

```bash
# Deposit cash into an investment account (cash credited; share count unchanged)
tmoney -f personal.tdb investment deposit --account Brokerage --amount 5000 \
  --memo "Initial funding"

# Optional date
tmoney -f personal.tdb investment deposit --account Brokerage --amount 5000 \
  --date 2024-04-15
```

`investment deposit` requires `--account` and `--amount`. Cash is
credited to the account; share counts are unchanged. Date defaults to
today.

```bash
# Withdraw cash from an investment account (cash debited; share count unchanged)
tmoney -f personal.tdb investment withdraw --account Brokerage --amount 500 \
  --memo "Quarterly draw"

# Optional date
tmoney -f personal.tdb investment withdraw --account Brokerage --amount 500 \
  --date 2024-04-15
```

`investment withdraw` requires `--account` and `--amount`. Cash is
debited from the account; share counts are unchanged. Date defaults to
today.

```bash
# Transfer shares between two investment accounts (no cash changes hands)
tmoney -f personal.tdb investment transfer --from "Source IRA" \
  --to "Dest 401k" --ticker AAPL --shares 5

# Optional date, memo, and (for lot-tracked source accounts) --lot
tmoney -f personal.tdb investment transfer --from Brokerage --to RolloverIRA \
  --ticker VTI --shares 100 --date 2024-04-15 --memo "rollover" \
  --lot <lot-id>:60 --lot <lot-id>:40
```

`investment transfer` requires `--from`, `--to`, `--ticker`, and
`--shares`. No cash changes hands; the share count moves from the
source account to the destination account. Date defaults to today.
A source that tracks lots gives the shares first in, first out from the
lots that are open on the date; `--lot` names the lots instead, as for
`investment sell`. `--lot` is refused when the source does not track
lots. Such a source moves the shares at its average cost on the transfer
date, so a back-dated transfer is not repriced by later buys. A change
that moves that average does reprice it: a buy, reinvest, sell or share
transfer dated on or before the transfer, or an edit or a delete of one.
The new cost basis goes on to the destination: an account that does not
track lots recalculates its position (and the transfers it made after),
and in a lot-tracked account the lot the transfer opened, and each sale
and transfer from that lot, take the new cost. The change is refused when
the destination account is closed, when a split, spin-off or merger
changed the lot the shares opened, or when transfers on one date send the
same shares back and forth and the basis does not settle. A transfer whose basis was not the
source's average before the change (one made while the source tracked
lots, for example) keeps its basis. A source that does not track lots
keeps no per-lot purchase dates, so a lot-tracked destination receives one lot at
that average cost, dated the transfer — the lot `enable-lots` builds from
that inbound row (`enable-lots` sees only the row's total, so its cost per
share can differ after the 4th decimal place). A transfer dated before a recorded split gives that
lot the split, as the source's average gets it. A transfer whose cost basis is $0 (at 4 decimal
places) is refused: the ledger records a share transfer's direction by the
sign of its basis.

> **Linked cash transfers involving an investment account** — whether
> bank↔investment or investment↔investment (e.g. IRA-to-IRA cash
> rollovers) — go through the unified `tmoney transfer add` command,
> which dispatches by the `(from.Type, to.Type)` combination. See the
> [Transactions](#transactions) section above for examples.

```bash
# Apply a forward stock split (4-for-1)
tmoney -f personal.tdb investment split --ticker AAPL --ratio 4:1

# Apply a reverse split (1-for-10) on a specific date
tmoney -f personal.tdb investment split --ticker AAPL --ratio 1:10 \
  --date 2024-06-15
```

`investment split` requires `--ticker` and `--ratio`. The ratio is
written as `N:D` — `4:1` means four new shares for every one held
(forward split); `1:10` means one new share for every ten held
(reverse split). Each side is a whole number above 0, and the two sides
must differ: a `1:1` split changes nothing and is refused. The split changes the shares held on its date: the lots
open on that date and, in an account that does not track lots, the
position, which tmoney rebuilds from the ledger with every recorded split.
A row dated after a split is in the units after it. So a split dated
before a later sale (a back-dated split) is allowed in an account that does
not track lots: the sale took the shares at the average after the split,
and a later share transfer takes its cost basis from that average too. The
split is refused, and nothing changes, when a later row would then be short
of shares, when a later sale took shares from a lot that the split changes,
or when an account that does not track lots, whose transactions do not
agree with a merger or spin-off of the security, held shares on the split
date and removed shares after it: delete that row, record the split, then
enter the row again. A split dated before a recorded merger or spin-off of
the security is refused too: the action gave shares of its target or new
security for the shares held on its date, and the split would change those
shares. Reverse the spin-off, record the split, then record the spin-off
again; tmoney cannot reverse a merger later (only Undo in the same
session of the TUI takes it back), so date the split after it. A split
on the date of the action is allowed: it applies after the action. Date
defaults to today.

```bash
# Repair a single lot that an existing split missed (e.g. a buy entered
# after the split was already applied)
tmoney -f personal.tdb investment split-lot \
  --lot 0195b8f0-1c2d-7e3f-8a4b-5c6d7e8f9a0b --ratio 2:1
```

`investment split-lot` applies a split ratio to one lot, identified by
its lot ID (find IDs with `investment portfolio --account NAME
--show-lots`). It is a **repair** for a lot entered *after* a
security-wide `investment split` had already run — so the global split
never scaled it. It scales that lot's shares, original shares, and
per-share cost by the ratio, recording **no** corporate-action history
and leaving every other lot untouched. The lot must not have been sold against, and the
security must already have a recorded split (the per-lot scale is only
durable alongside one). For the common case — a back-dated buy you
forgot to enter — prefer `investment buy --catch-up-splits`, which adds
the raw buy and applies any existing later splits to the new lot in one
step.

```bash
# Apply a merger/acquisition: source becomes target at the given ratio
tmoney -f personal.tdb investment merge --source AAPL --target GOOG \
  --exchange-ratio 0.5

# Merger with cash consideration per source share
tmoney -f personal.tdb investment merge --source AAPL --target GOOG \
  --exchange-ratio 0.5 --cash-per-share 10.50

# Effective on a specific date
tmoney -f personal.tdb investment merge --source AAPL --target GOOG \
  --exchange-ratio 0.5 --date 2024-06-15
```

`investment merge` requires `--source`, `--target`, and
`--exchange-ratio`. Every share of the source security is exchanged
for `--exchange-ratio` shares of the target security. Optional
`--cash-per-share` records cash consideration paid per source share in
addition to the exchanged shares. All open positions in the source
security (and, for lot-tracked accounts, the underlying lots) are
converted to the target. Date defaults to today.

A merger and a spin-off apply to the shares held on their date: a
transaction on that date comes before the action. The source and the
target must be two different securities. tmoney refuses a date that it
cannot give the action, and names what blocks it, so nothing changes:

- a merger dated before a transaction of the source that adds or
  removes shares (a buy, sell, reinvest or share transfer);
- a spin-off dated before a transaction that took shares from a lot
  that was open on the spin-off date, or before any transaction that
  added or removed shares in an average-cost account that held shares
  on that date (lots bought later, and accounts that got their first
  shares later, are left as they are);
- a corporate action of the source dated after the date, or of the
  target dated on or after it;
- in an average-cost account that gets target shares, a sale or other
  removal of the target dated on or after the date, and, when a spin-off
  sells a fraction of a new share for cash in that account, a transaction
  of the new security dated after the date that adds shares (the sale
  would use the average cost after that transaction).

To fix a refusal by a transaction, delete the transaction, record the
action, then enter the transaction again. When the transaction is an
exchange or a cash-in-lieu sale that a later merger or spin-off wrote,
or the blocker is a corporate action, reverse that action, record the
new action, then record the first action again. tmoney cannot reverse a
merger, so date the new action after it. A spin-off gives the new
security its price on the date in place of a price from a trade, but
keeps a manual, imported or downloaded price, and its reversal keeps
such a price too.

After a merger or spin-off is recorded, tmoney cannot give it to a new
transaction, so it refuses these transactions (also when an edit moves
a transaction there), and nothing changes:

- a buy, sell, reinvest or share transfer of a security dated on or
  before a spin-off or merger of that security (enter it before you
  record the action, or reverse the spin-off, enter it, then record the
  spin-off again);
- any such transaction of the source of a merger dated after the
  merger: the source has no shares after it, so enter the transaction
  for the target;
- in an average-cost account whose transactions of the security do not
  agree with a merger or spin-off of it (see below), a transaction dated
  on or before a split of the security, or on or before the merger or
  spin-off that gave the account its shares of the security. tmoney keeps
  such a position in steps, and the position already has the split or
  the shares that came after the transaction.

An edit or a delete of a buy, sell, reinvest or share transfer dated on
or before a spin-off or merger of its security is refused too, in either
kind of account: the action gave shares of the new security, or of the
target, for the shares held with it.

In an account that does not track lots, tmoney rebuilds the position of a
security with a merger or spin-off from the ledger, in date order, as for
any other security: a spin-off keeps the parent's part of the average
cost on its date, a merger ends the position of its source on its date,
and the shares that an action gave the account are its exchange and
cash-in-lieu transactions. So a back-dated transaction, or the
transactions of one date entered in any order, give the average cost of
the date order, and the app corrects such a position when it opens a
database. A merger or spin-off recorded by an older version changed each
position that was there when it ran, whatever its date, and a transaction
dated before it could be entered after it. When the transactions of an
account do not agree with such an action (the action gave the account
shares but a transaction dated before it was entered after it, or a
transaction dated after it was there when it ran, or the account held
shares on its date but got none), tmoney keeps that position as it is
stored and changes it in steps.

```bash
# Apply a corporate spin-off (parent distributes a new child security)
tmoney -f personal.tdb investment spin-off --parent AAPL --spinoff GOOG \
  --share-ratio 0.5 --parent-allocation 80 --spin-off-price 25

# Effective on a specific date
tmoney -f personal.tdb investment spin-off --parent AAPL --spinoff GOOG \
  --share-ratio 0.5 --parent-allocation 80 --spin-off-price 25 \
  --date 2024-06-15
```

`investment spin-off` requires `--parent`, `--spinoff`,
`--share-ratio`, `--parent-allocation`, and `--spin-off-price`. Every
share of the parent security distributes `--share-ratio` shares of the
child (spin-off) security; `--parent-allocation` is the percentage
(0–100) of the parent's cost basis retained by the parent, with the
remainder shifted to the child. `--spin-off-price` is the per-share
price of the child used to record the action. The positions in the
parent held on the date (and, for lot-tracked accounts, the lots open
on the date) are adjusted accordingly. Each account keeps the whole child shares; the
fraction of a share over them is recorded as a **cash-in-lieu sale** at
`--spin-off-price`, which realizes the fraction's part of the cost basis.
Date defaults to today.

```bash
# Recompute positions / lot shares for one or all investment accounts
tmoney -f personal.tdb investment rebuild-positions
tmoney -f personal.tdb investment rebuild-positions --account Brokerage
```

`investment rebuild-positions` recomputes the stored
`investment_positions` rows (or, for lot-tracking accounts, each lot's
`shares` / `closed` fields) from the transaction ledger and lot
junction records. A lot-tracking account has no position rows: its lots
are the record of what it holds. **You normally don't need to run this** — the app
automatically heals desynced positions when it opens a database and
again whenever you save a buy, sell, reinvest, fee-liquidation, or
share transfer. The command is provided as an explicit
recovery/diagnostic tool. In a lot-tracking account, a security that
participates in a corporate action (split, merger, spin-off) is
**skipped per-security**. In an average-cost account, the replay applies
splits, mergers and spin-offs on their dates, and a security is skipped
only when its transactions do not agree with a merger or spin-off of it
(see the merger and spin-off section). Every other security is still
rebuilt — so a clean holding heals even on a database that contains
corporate-action history.

```bash
# Preview enabling lot tracking on an existing account (no changes made)
tmoney -f personal.tdb investment enable-lots --account "Acme IRA"

# Execute the backfill once the previewed plan looks right
tmoney -f personal.tdb investment enable-lots --account "Acme IRA" --confirm

# Enable lots on every investment/HSA account at once
tmoney -f personal.tdb investment enable-lots --all --confirm

# Choose which lots historical sells consume (default fifo)
tmoney -f personal.tdb investment enable-lots --account "Acme IRA" \
  --method hifo --confirm
```

`investment enable-lots` turns on lot tracking for an **existing**
investment or HSA account and backfills its lots by replaying the full
transaction ledger in chronological order. Each `buy` and
`reinvest_dividend` opens a lot; an inbound `transfer_shares` opens a lot
from the cost basis carried on that row's `total_amount`; and each
`sell`, `fee_liquidation`, and outbound `transfer_shares` consumes open
lots. Cash-only types (`dividend`, `interest`, `fee`, `deposit`,
`withdrawal`, `transfer_cash`) have no share effect and are skipped.
`--method fifo|lifo|hifo` (default `fifo`) controls which open lots the
historical sells draw down. Supply either `--account NAME` or `--all`
(every investment/HSA account). By default the command prints the plan —
the lots to create per security, the sells matched against them, and any
insufficient-share shortfalls — and makes no changes; pass `--confirm` to
execute. **Run `tmoney db backup` first**, since the backfill writes lots
and lot junction records across the account's entire history.

`investment enable-lots` refuses to run when the target account is not an
`investment` or `hsa` account, when the account **already has lots**
(re-running would double-create them), or when the account holds a
security that already has a corporate action (split, merger, or
spin-off). A naive ledger replay cannot reconstruct lots across a
corporate action — those accounts need the future action-aware replay —
so the command stops and names the blocking security rather than
producing an incorrect cost basis.

```bash
# Preview disabling lot tracking on an account (no changes made)
tmoney -f personal.tdb investment disable-lots --account "Acme 401k"

# Execute: revert the account to average cost
tmoney -f personal.tdb investment disable-lots --account "Acme 401k" --confirm

# Disable lots on every lot-tracked investment/HSA account at once
tmoney -f personal.tdb investment disable-lots --all --confirm
```

`investment disable-lots` is the inverse of `enable-lots`: it turns lot
tracking **off** on a lot-tracked investment/HSA account and reverts it to
average cost. It deletes the account's lots and lot-junction rows, clears
`track_lots`, and recomputes `investment_positions` from the ledger — so
total return, unrealized/realized gain, dividends, and fees all keep
working on the average-cost path (you lose only the per-lot drill-down and
specific-lot realized gain, which carry no value in a tax-deferred
account). By default it prints the plan and makes no changes; pass
`--confirm` to execute, and supply either `--account NAME` or `--all`.
**Run `tmoney db backup` first.** It refuses when the account is not
lot-tracked. A held security with a **stock split** is fine — the split
replays cleanly into average cost — but a held **merger or spin-off** is
**refused**: those holdings exist only as lots on a lot-tracked account
and their average cost cannot be rebuilt from the ledger, so disabling
lots would destroy the holding.

```bash
# Show the portfolio for an investment account (today's valuation)
tmoney -f personal.tdb investment portfolio --account Brokerage

# Value the portfolio as of a specific date
tmoney -f personal.tdb investment portfolio --account Brokerage --as-of 2024-12-31

# Drill into per-lot detail for a lot-tracking account
tmoney -f personal.tdb investment portfolio --account Brokerage --show-lots

# Include fully-sold ("closed") positions in a separate section
tmoney -f personal.tdb investment portfolio --account Brokerage --include-closed
```

`investment portfolio` requires `--account`. The default valuation
date is today; pass `--as-of YYYY-MM-DD` to value holdings at a
different point in time. `--show-lots` expands each holding into its
underlying open lots (lot ID, purchase date, cost/share, cost basis,
current value). The lot ID is the full ID, ready to give to `--lot`. The
flag is silently ignored on accounts without lot tracking enabled.

#### Total return

Each per-holding row and the account totals block report **total
return** alongside the legacy unrealized gain. Total return sums four
cash-flow components on top of unrealized gain:

```
total_return = unrealized_gain
             + realized_gain          (from sells and fee_liquidation)
             + dividends_received     (cash dividends AND reinvested dividends)
             + interest_received      (account-level cash sweep)
             − fees_paid              (commissions + fee transactions)
```

A **reinvested dividend** is income the fund paid you that you plowed back
into shares, so it counts toward `dividends_received` (and therefore total
return) just like a cash dividend. The shares it bought carry their own
cost basis, so their appreciation shows up in `unrealized_gain`; the
dividend principal is counted once, here — no double-count, and a later
sale of those shares realizes gain against that basis.

`total_return_pct` divides total return by **total cost deployed**
(`Σ buy.total_amount` — *your* contributions only). Reinvested dividends
are income, not deployed capital, so they are excluded from the
denominator; this makes total return equal `market value − your buys`.
Positions received only via `transfer_shares`, or built only from
reinvested dividends, have no deployed cost and render `—` for the
percent.

The per-holding table gains `UNREAL`, `DIV`, `REAL`, `FEES`, `TOTAL
RETURN`, and `RET %` columns. The account totals block prints
`Cost basis (open)`, `Unrealized gain`, `Realized gain`, `Dividends
received`, `Interest received`, `Fees paid`, `Total return`, and
`Total return %`.

Realized gain in non-lot accounts is replayed from the ledger. Splits
are reconstructed correctly — the replay applies each split's dated
ratio, so realized gain stays available across a split. Mergers and
spin-offs, which transform shares across securities and reallocate cost
basis, still cannot be replayed per-security: for a non-lot security
with a merger or spin-off the realized column renders `unavailable`
(the other components are still computed). Lot-tracked accounts compute
realized gain from lot junctions and are unaffected. Enable lot tracking
before a merger/spin-off to get exact realized numbers.

#### Closed positions

`--include-closed` adds a `Closed positions (fully sold, total-return
only)` block after the open holdings table. Each row shows `TICKER`,
`REALIZED`, `DIV`, `FEES`, `TOTAL RETURN`, and `RET %` — no
shares/price/market value, since the position is gone. Without the
flag, the portfolio command prints a one-line footer hint when closed
positions exist:

```
Hint: --include-closed adds 3 closed-position rows.
```

In the TUI, **View → Show closed positions** (`Alt+V`) toggles the
equivalent state. When on, the investment register and dashboard card
include fully-sold securities. The toggle persists across restarts via
`~/.config/tmoney/config.json`. The investment register header
displays a `TR` row with total return $ and %, and the dashboard
per-account card adds a `TR` line below `Total`.

### Loans

```bash
# One-shot setup: loan account + monthly payment schedule (+ optional asset).
# Mid-life loan: give what you owe today and the P&I payment.
tmoney -f personal.tdb loan add --name "Mortgage" \
  --current-balance 312450.22 --rate 6.5 --payment 2401.86 \
  --next-payment-date 2027-01-01 --from-account "Checking" \
  --escrow "Housing:Property Tax=650" --escrow "Housing:Home Insurance=120" \
  --principal-category "Housing:Principal" \
  --payee "Fabrikam Mortgage" --asset-name "123 Main St" --asset-value 450000

# New loan at origination: give the original terms and let the payment compute.
tmoney -f personal.tdb loan add --name "Car Loan" \
  --principal 32000 --rate 5.9 --term-months 60 --open-date 2026-07-01 \
  --next-payment-date 2026-08-01 --from-account "Checking"

# List loans: balance owed, rate, payment, next date, payoff, interest left.
tmoney -f personal.tdb loan list

# Details + amortization projection (--limit N, default 12; --all for everything).
tmoney -f personal.tdb loan show "Mortgage"
tmoney -f personal.tdb loan show "Mortgage" --limit 24
tmoney -f personal.tdb loan show "Mortgage" --all
```

`loan add` creates a **loan account** (a liability, stored as a negative
balance = −current balance), an optional linked **asset account**, and a
**monthly loan-shaped schedule** — all in one atomic operation, reusing the same
shared record assembly as the TUI loan wizard (Accounts → New Loan…). The
schedule's interest/principal split is **recomputed from the live balance every
time it posts** (through the ordinary `scheduled post` / auto-post path), so
extra principal payments and APR edits automatically reshape every subsequent
payment. Provide the monthly **P&I payment** with `--payment` (escrow-exclusive),
or omit it and pass `--principal` and `--term-months` to have it computed from
the amortization formula and printed for comparison against your statement. APR
is required (`--rate`, 0–100); a payment that fails to cover the first month's
interest is refused, and a 0% loan books the whole payment as principal with no
interest line.

`--interest-category` (default `Loan:Interest`), `--principal-category`
(default `Loan:Principal`; pass `""` to leave the principal line unlabeled),
and `--escrow "Category=Amount"` take `Parent` or `Parent:Subcategory` paths
and **create the category if it doesn't exist**, or the ID of a category. The funding account (`--from-account`) must be an active,
non-investment account.

The first payment (`--next-payment-date`) cannot be dated before the loan
account's opening date, or a post of it is refused: a mid-life loan opens
today, and a new loan opens on `--open-date` (used only when `--principal`
equals the balance). It cannot be dated before the funding account's opening
date either. The TUI loan wizard has the same rule.

`loan list` shows every loan's balance owed (the liability rendered as a
positive magnitude), APR, P&I payment, next date, payoff date, and interest
remaining — `—` when no loan-shaped schedule targets the account, `100y+` when
the loan never pays off within 100 years. `loan show <name>` adds the
remaining-payment amortization table (`# · Date · Payment · Interest · Principal
· Escrow · Balance`), capped at `--limit` rows (default 12) unless `--all` is
given.

### Import Transactions

```bash
# Dry-run preview (default — shows what would happen without changing anything)
tmoney -f personal.tdb import statements.qif --account "Checking"

# Execute the import
tmoney -f personal.tdb import statements.qif --account "Checking" --confirm

# Force a format if auto-detection from the extension fails
tmoney -f personal.tdb import data.txt --account "Checking" --format qif

# Skip duplicates (matched rows are not imported)
tmoney -f personal.tdb import file.qif --account "Checking" --confirm --skip-duplicates

# Update duplicates (a matched uncleared row becomes cleared, and a matched row with no FITID gets the file's)
tmoney -f personal.tdb import file.ofx --account "Checking" --confirm --update-duplicates

# Multi-account CSV (e.g. Quicken Mac's "Register Transactions to CSV"):
# the import refuses to run without --source-account when the file
# contains rows for more than one account.
tmoney -f personal.tdb import register.csv --account "BoA Checking" \
  --source-account "Checking" --confirm
```

The dry-run writes nothing to the file. It shows the payees that the import will create (a payee name that matches no payee and no alias; see [Payee Aliases](#payee-aliases)); `--confirm` creates each one in the same database transaction as the first row that names it, so a row that is refused (for example, dated before the account's opening date) leaves no new payee. It also lists each row that the import will refuse under `Refused rows`, with its row number and the reason, and it does not count that row as a row that it will create. The TUI shows the first five of these rows in the confirm step. The checks are those of the import, which makes them again on the file as it is then; only a value that the database itself cannot store shows first with `--confirm`.

`--update-duplicates` changes only the status and the FITID of a matched row. It leaves a reconciled or a void row as it is, and it clears one leg of a transfer on its own, as each side of a transfer clears on its own. The summary counts each row once: created, updated, unchanged (a matched row that needed no change), skipped, or failed. A row names its category by the full path, as an export writes it and as the CLI takes it (`Food:Groceries`, or `Food` for a top-level category; spaces around the `:` are ignored); a bare subcategory name is not a path. A row whose category is not on file is imported with no category; the preview and the result list each such category with the number of its rows under `Categories not on file`, and the TUI shows them in the confirm step and in the notification after the import. A path that two categories have (a top-level `Travel:Air` and the subcategory `Air` of `Travel`) refuses that row alone, a plain row as a split row, and the other rows go in: rename one of the categories. A duplicate that the import skips or matches does not read its category. A split row whose line names a category that is not on file is refused, not written without the line: create the category, then import the file again with `--skip-duplicates`. A split row with a transfer line to an account that is not on file is refused too. Each row is written on its own, so a row that fails does not stop the next rows; when a row fails, the command prints the summary with the header IMPORT INCOMPLETE and then exits with an error. The command takes an auto-backup only when it created or updated a row, or when it auto-posted a schedule.

A row that names a transfer account (the `Transfer Account` column of a CSV, `L[Account]` in a QIF) is imported as a transfer, with a leg in both accounts, when an account of exactly that name is on file. This is also so for a transfer line of a split. To import a file of all accounts, run the import once for each account:

- The import of the second account finds its side of each transfer on file (the same two accounts, amount and date), also with no duplicate option. It writes no second transfer. It gives that side its own payee, memo, check number and status where it has none, and the summary counts it as updated or unchanged. With `--skip-duplicates` or `--update-duplicates`, the row is a duplicate like any other. A transfer to a different account is never its duplicate, also with the same date and amount.
- The new leg in the other account is uncleared, as each side of a transfer clears on its own.
- If the other account already has a plain row with the opposite amount, at most 5 days away, that nearest row becomes the other side. If two rows are as near, if the row is in an investment account, or if the transfer is a line of a split, the import refuses the row, because a new leg could count the money two times.
- If a transfer with the same accounts and amount but another date (at most 5 days away) is on file, the row is refused, because it can be the same transfer.
- Import the account that has the split first. If the other account goes first, its side of a transfer line goes in as a transfer of its own, and the split is refused: delete that transfer, then import again with `--skip-duplicates`.
- A row whose transfer account is not on file goes in as a plain row, and the summary lists the account under `Transfer accounts not on file`. `tmoney transfer link` can join the two sides later.

Supported formats: CSV, QIF (Quicken), and OFX/QFX (bank downloads). The same flow is also available in the TUI via File → Import Transactions… — when the file contains multiple source accounts, the TUI inserts a picker step between the options and confirm dialogs.

An OFX file can be SGML (OFX 1.x) or XML (OFX 2.x), with its tags on many lines or all on one line. A line of a QIF or OFX file has no length limit. A file can be UTF-8 (with or without a byte order mark) or Windows-1252, as Excel and Quicken save it on Windows: a file that is valid UTF-8 is read as UTF-8, and any other file as Windows-1252. The import does not read a character set that the file declares (such as `CHARSET:1252` in an OFX header), because banks often write UTF-8 under that header.

### Export Transactions

```bash
# Export full database as CSV (or QIF with --format qif)
tmoney -f personal.tdb export finances.csv

# Export a single account, date range
tmoney -f personal.tdb export checking_q1.csv --account "Checking" \
  --from 2024-01-01 --to 2024-03-31

# Force a format if the extension is ambiguous (csv or qif; ofx not supported)
tmoney -f personal.tdb export out.txt --format qif
```

A CSV export has a `Split` column: `S` marks each row that is a line of a split transaction, and a line that is a transfer has its account in the `Transfer Account` column (QIF writes it as `S[Account]`). An import of the file folds the marked rows into the row before them, so a split comes back as one transaction. A CSV file with no `Split` column is folded by the shape of its rows.

A QIF export of all accounts has an `!Account` header with the name and the type of the account before the rows of each account, as Quicken writes it. An import of a QIF file with such headers asks for the source account, as for a CSV of many accounts. It does not read category, security and price lists, and it refuses each investment transaction. A line break in a memo becomes a space in a QIF file, because a QIF field is one line. An amount is written exactly, with more than two decimal places when it has them. The rows of an investment account are not exported.

The export writes a new file beside the export file, and gives it the name only when all of the export is on disk. If the export fails (no transactions match the filters, or the disk is full), the command gives an error, and a file that was there before stays as it was. The export cannot write to the database file or to its WAL files.

### Link Transfers

```bash
# Dry-run preview (default)
tmoney -f personal.tdb transfer link

# Widen or narrow the date-tolerance window (default: 5 days)
tmoney -f personal.tdb transfer link --max-days 3

# Execute the linking
tmoney -f personal.tdb transfer link --confirm
```

Useful after importing each account's QIF/OFX separately: it scans for
pairs of unlinked transactions across accounts whose amounts cancel and
whose dates are within `--max-days`, then joins the matched pairs into
real transfers. Pairs with multiple possible counterparts are listed as
"ambiguous" and left alone — you can review and link those by hand. The
preview lists every candidate; `--confirm` only links the unambiguous
ones.

## File Format

TMoney uses `.tdb` files (DuckDB databases) stored in `~/Documents/TMoney/` by default. Each file is self-contained and versioned with automatic schema migrations. A new file always gets the `.tdb` extension: `tmoney ~/finances` makes and opens `~/finances.tdb`, and opens it again on the next start. A file that is there without `.tdb` opens as it is.

A path that starts with `~` (alone, or before a `/`) is in your home folder, in each place where tmoney takes a path: `--file`, the file argument of the TUI start, `import`, `export`, `price import`, `db create` and `db restore`, `theme generate-from-wal --output`, the last file in the config, and each path field of the TUI (File > New, Open and Import Transactions, and Import Prices). The shell expands an unquoted `~` itself, but not a quoted path or `--file=~/finances.tdb`; tmoney expands those too. When the home folder is not known (no `$HOME`), tmoney refuses a `~` path and writes nothing. A path such as `~bob/finances.tdb` is a folder named `~bob` in the working folder, as for any program that is not a shell.

## Configuration

TMoney stores its configuration at `~/.config/tmoney/config.json`, following the [XDG Base Directory Specification](https://specifications.freedesktop.org/basedir-spec/latest/). If `$XDG_CONFIG_HOME` is set to an absolute path, it uses `$XDG_CONFIG_HOME/tmoney/` instead; the specification says to ignore a relative path.

Only your user account can read `config.json` and the log file `log.txt` beside it. If `config.json` is a symbolic link (for example, into a dotfiles folder), tmoney writes the file at the end of the link and keeps the link.

The config file tracks:
- **Last opened file** — automatically reopened when you launch `tmoney` without specifying a file
- **Recent files** — the 5 most recently opened database files (available via File > Open Recent in the TUI). The config keeps the absolute path of each file, so a file opened with a relative path (`tmoney -f personal.tdb ...`) opens again from any folder
- **Chart images** — `"chart_images": "auto"`, `"on"` or `"off"` (View → Chart images in the TUI). It controls the asset allocation pie, which uses the kitty graphics protocol. `auto` (the default) shows the pie when the terminal replies that it shows kitty images and tmoney is not in tmux. `on` skips those two checks, for a terminal that shows the pie but does not reply. `off` never shows it; set it if a terminal shows broken cells in place of the pie. The CLI prints the pie only when its output is a terminal

This means you can simply run `tmoney` after your first session and it will reopen the last file you were working with. Specifying `-f <path>` or a positional argument always takes priority over the saved default.

## Themes

TMoney's TUI is skinnable via a theme system. Three themes ship built in, and users can author their own theme files or generate one from a pywal palette.

### Built-in themes

| ID | Description |
|----|-------------|
| `default` | The original TMoney palette. Transparent backgrounds (terminal shows through), single borders. The fallback used when a user theme is missing slots. |
| `turbo-vision` | Faithful to the Borland Turbo Vision aesthetic — yellow titles on blue, red shortcut letters, double borders, black-on-cyan selected rows. |
| `light` | Designed for light-background terminals; dark text on near-white panels, single borders. |

### Switching themes

In the TUI, open **View → Theme** (or `Alt+V`) and select a theme. The change applies immediately — no restart — and the active theme is persisted to `~/.config/tmoney/config.json` so it's restored on the next launch. The active theme is marked with a `✓` in the submenu.

From the CLI:

```bash
tmoney theme list                # list built-ins and user themes; * marks active
tmoney theme generate-from-wal   # create ~/.config/tmoney/themes/wal.toml from pywal
```

### Authoring a custom theme

Drop a TOML file into `~/.config/tmoney/themes/` (or `$XDG_CONFIG_HOME/tmoney/themes/` if that env var is set). The filename stem becomes the theme ID — e.g., `mine.toml` → ID `mine`. User themes with the same ID as a built-in override it.

```toml
# ~/.config/tmoney/themes/mine.toml
name = "Mine"
description = "My personal palette"
border_style = "rounded"   # one of: single, double, rounded, thick

window.title.fg     = "#ffcc66"
table.selected.bg   = "#264f78"
text.negative       = "#ff6b6b"
# ... any slots you don't set fall back to the default theme
```

Theme files are hand-editable. Missing slots inherit from `default`, so a custom theme can be as small as a single override. The full slot list is documented in [`specs/theming.md`](specs/theming.md).

### Pywal integration

Users running [pywal](https://github.com/dylanaraps/pywal) (Omarchy, etc.) can generate a theme from their current system palette:

```bash
tmoney theme generate-from-wal              # writes ~/.config/tmoney/themes/wal.toml
tmoney theme generate-from-wal --output -   # write to stdout
```

To regenerate automatically when pywal updates, add a one-liner to `~/.config/wal/postrun.sh` (make it executable):

```bash
#!/bin/sh
tmoney theme generate-from-wal
```

The TUI does not auto-pick-up the regenerated file — re-select `wal` in **View → Theme** to apply the new colors.

### Misconfigured themes

If a theme file has malformed values (e.g., `text.negative = "not-a-color"`), the offending slot falls back to its `default` value rather than rejecting the whole theme. A status-bar toast surfaces the issue count, and details are appended to `~/.config/tmoney/log.txt` with the slot name and reason. If the file is unparseable TOML entirely, the app falls back to `default` and shows the error in the toast.

## CLI

The CLI is built on [Cobra](https://github.com/spf13/cobra) and follows a noun-verb structure (`tmoney account add`, `tmoney investment portfolio`, `tmoney report net-worth`). Run `tmoney --help` for the top-level command list, or `tmoney <noun> --help` for the verbs in any group. See [`specs/cli.md`](specs/cli.md) for the full reference.

## Tech Stack

- **Go**: Performance, single binary, cross-platform
- **Bubbletea**: Modern TUI framework
- **DuckDB**: Embedded analytics database
- **alpacadecimal**: Precise decimal arithmetic

## Documentation

- **[Architecture](docs/ARCHITECTURE.md)** — Layered architecture, data flow, design decisions, and package overview
- **[Feature Specifications](specs/)** — Detailed specs for all features (accounts, transactions, categories, reports, security master, and more)

## Design Inspiration

- **lazygit**: Modern TUI aesthetics, keyboard-first
- **Quicken/Microsoft Money**: Feature set and workflows
- **Turbo Vision**: Text-based UI paradigm
- **ledger-cli**: Plain-text accounting philosophy
