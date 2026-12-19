# Investment Total Return Specification

> **Status: v1 implemented.** The total-return model defined here is live in
> the valuation service, the `investment portfolio` CLI, and the TUI
> (investment register header, dashboard card, `View → Show closed
> positions` toggle). See
> [`implementation-plan-investment-total-return.md`](implementation-plan-investment-total-return.md)
> for the per-task history. Money-weighted (IRR) and time-weighted (TWR)
> return are implemented at the account level (see **Money- and
> time-weighted return** below). Realized gain in non-lot accounts with
> corporate actions remains in **Follow-up (not in this spec)**.

## Overview

The current `investment portfolio` view reports only **unrealized gain on
currently-held positions**: `market_value − cost_basis` summed across rows
with shares > 0. This understates real performance because it ignores three
material cash flows:

1. **Realized gains** on positions that have been sold (in part or in full)
2. **Cash dividends** received from securities (still held or already sold)
3. **Interest** received on cash sweep and **fees / commissions** paid

This spec adds a *total-return* model that includes all four components,
exposes the breakdown on each per-security holding and at the account level,
and surfaces closed (fully-sold) positions when explicitly requested.

A time-weighted / money-weighted return (XIRR) is **not** in scope for this
spec — it is filed as a follow-up. The numbers introduced here are absolute
dollars plus a simple percent against deployed cost.

## Definitions

### Total return — account level

```
total_return = unrealized_gain
             + realized_gain
             + dividends_received
             + interest_received
             − fees_paid
```

Each component is a `types.Money` value summed across every security in the
account (plus the cash component for `interest_received` and account-level
`Fee` transactions). Cash dividends, interest, and fees are recorded directly
in the ledger; unrealized and realized gains are derived (see Computation).

### Total return — per security

For a single (account, security) pair:

```
security_total_return = unrealized_gain_on_open_shares
                      + realized_gain_on_closed_shares
                      + cash_dividends_received_for_security
                      − fees_attributed_to_security
```

`interest_received` is **not** per-security — it is account-level only.

### Total return percent

`total_return_pct` is computed against **total cost deployed** rather than
current cost basis, so that a fully-closed position still has a meaningful
denominator:

```
total_cost_deployed_for_security
    = Σ (buy.total_amount)                    -- YOUR capital; includes commission paid on entry
    − Σ (return_of_capital.amount)            -- not yet a TMoney action; future-proofing

total_return_pct = total_return / total_cost_deployed × 100
```

Same formula at the account level, summed across securities. If
`total_cost_deployed` is zero (no buys ever — e.g., shares received only via
transfer-in, or a position built only from reinvested dividends),
`total_return_pct` is `nil` and the UI displays `—`.

Reinvested dividends are **excluded** from the denominator: they are income
the fund paid you (counted in `dividends_received`), not capital you
deployed. Excluding them makes `total_return = market value − your buys`, so
the percent measures earnings against your own contributions.

### Sign conventions

All components are signed:

- `realized_gain` can be negative (sold at a loss)
- `dividends_received` is positive and includes both cash dividends and
  reinvested dividends (a reinvested dividend is income; the shares it bought
  carry their own cost basis, so their appreciation is captured separately in
  `unrealized_gain` — the dividend principal is counted once, here)
- `fees_paid` is stored as a **positive** number representing the magnitude;
  it is subtracted in the total
- `interest_received` is positive

## Component computation

### 1. Unrealized gain

Unchanged from today (`internal/investment/valuation_service.go:151, 191,
268`). Holdings with `shares == 0` continue to be excluded from the open
holdings list, so they contribute zero to this component.

### 2. Realized gain

Computed once per `(account, security)` from the transaction ledger.

**Lot-tracking accounts** — authoritative via the `transaction_lots`
junction table. For every `sell` or `fee_liquidation` transaction:

```
realized_gain += Σ over junction rows of:
    (txn.price_per_share − lot.cost_per_share) × junction.shares
```

`txn.price_per_share` is the execution price, before the commission
(`SmartCompute` in `internal/investment/computation.go`): a buy pays
shares × price + commission, and a sell gets shares × price − commission.
Commission itself is treated as a fee on the security, **not** netted into
realized gain — see Component 5.

**Non-lot-tracking accounts** — replayed from the ledger using the existing
`replayPosition` machinery (`internal/investment/rebuild.go:77`). The
replay tracks running average cost per share. On each disposition — a `sell`
**or** a `fee_liquidation` (both move shares out of the position at their
market price) — exactly as the lot-tracked path walks both types:

```
avg_cost_at_disposition = position.average_cost_per_share (immediately before)
realized_gain += (txn.price_per_share − avg_cost_at_disposition) × txn.shares
```

A new helper `replayRealizedGain(accountID, secID, txns)` performs the
walk; it shares the ledger order of `replayPosition` (`sortLedger`: date
asc, then the rows that add shares before the rows that remove shares,
then `created_at` asc; see HIGH-14 in `specs/code-review-2026-11.md`).

**Transfers, splits, mergers, spin-offs** do not produce realized gain in
TMoney. `transfer_shares` moves cost basis with the shares (no taxable
event modeled). Corporate actions adjust cost basis externally to the
ledger; see "Corporate actions" below.

### 3. Dividends received

Sum of `dividend` **and** `reinvest_dividend` transactions, grouped by
`security_id`:

```
dividends_received[secID] = Σ txn.total_amount
    where txn.type IN ('dividend', 'reinvest_dividend') and txn.security_id = secID
```

A reinvested dividend is income (the fund paid it; you reinvested it), so it
belongs in `dividends_received` and therefore in total return. No
double-count occurs: the shares it bought carry their own cost basis, so
their appreciation flows through `unrealized_gain` while the dividend
principal is counted once here — and because reinvested dividends are
excluded from `total_cost_deployed` (they are not capital *you* deployed),
total return resolves to `market value − your buys`. A later sale of those
shares realizes gain against the same basis (proceeds = realized + the
dividend already booked), so it still doesn't double-count.

### 4. Interest received

Sum of `interest` transactions on the account. No `security_id`
attribution. Account-level only.

```
interest_received = Σ txn.total_amount
    where txn.type = 'interest' and txn.account_id = acctID
```

### 5. Fees paid

```
fees_paid[secID] = Σ (buy.commission)
                 + Σ (sell.commission)
                 + Σ (reinvest_dividend.commission)
                 + Σ (fee_liquidation.total_amount    -- whole txn is a fee paid in shares
                      + fee_liquidation.commission)
    where security_id = secID

fees_paid[account] = Σ fees_paid[secID]
                   + Σ (account-level fee.total_amount)   -- no security_id
```

Buy commission has been observed (`computation.go:13–17`) to be excluded
from the cost basis stored on the position/lot; it sits in the cash
outlay (`total_amount`) but not in `cost_per_share`. Subtracting it as a
fee here closes that gap so total return reflects every dollar that left
the trade.

`fee_liquidation` (a fee paid by selling shares) has two independent
effects on total return. Its full `total_amount` is counted as a fee here,
with its commission (Component 5): the commission comes out of the
proceeds, so the two together are the value of the shares sold. Separately, it is a **disposition**: the shares leave the
position at their market price, so it realizes gain against cost basis
just like a sell — see Component 2. These are different dollars (the fee
is what you spent; the realized gain is the appreciation on the shares
sold to pay it), so counting both is not a double-count. Both the
lot-tracked path (`realizedGainLotTracked`) and the non-lot replay
(`replayRealizedGain`) treat `fee_liquidation` as realized, so the two
paths agree.

## Data model

### `Holding` (extended)

```go
type Holding struct {
    // existing
    SecurityID   types.ID
    Shares       types.Quantity
    AvgCost      types.Money
    CurrentPrice types.Money
    PriceDate    types.Date
    MarketValue  types.Money
    CostBasis    types.Money
    GainLoss     types.Money     // unrealized only; kept for back-compat
    GainPct      float64         // unrealized only; kept for back-compat
    HasPricing   bool

    // new — total-return breakdown
    RealizedGain        types.Money
    DividendsReceived   types.Money
    FeesPaid            types.Money     // positive magnitude
    TotalCostDeployed   types.Money     // denominator for TotalReturnPct
    TotalReturn         types.Money     // sum of components above + unrealized
    TotalReturnPct      *float64        // nil if TotalCostDeployed == 0
    IsClosed            bool            // true when Shares == 0 and never re-opened
}
```

`IsClosed == true` rows are produced **only** when the caller passes
`include_closed = true` (CLI: `--include-closed`, TUI: a menu toggle).
Otherwise they remain filtered out of `Holdings` exactly as today.

### `AccountValuation` (extended)

```go
type AccountValuation struct {
    // existing
    AccountID      types.ID
    CashBalance    types.Money
    MarketValue    types.Money
    TotalValue     types.Money
    TotalCostBasis types.Money
    TotalGainLoss  types.Money     // unrealized only
    TotalGainPct   float64         // unrealized only
    Holdings       []Holding

    // new
    RealizedGain        types.Money
    DividendsReceived   types.Money
    InterestReceived    types.Money
    FeesPaid            types.Money     // positive magnitude
    TotalCostDeployed   types.Money
    TotalReturn         types.Money     // unrealized + realized + dividends + interest − fees
    TotalReturnPct      *float64
    HasClosedPositions  bool             // hint to UI to advertise --include-closed
}
```

The existing `TotalGainLoss` / `TotalGainPct` retain their unrealized-only
meaning. Total-return numbers are additive fields, not replacements. This
preserves all existing callers and tests.

### No new tables, no migration

All required data already exists in `investment_transactions`,
`investment_lots`, and `transaction_lots`. The new fields are computed on
demand by the valuation service.

## Service surface

```go
// New flag parameter on existing entry points.
func (s *Service) GetAccountValuation(
    accountID types.ID,
    asOf      types.Date,
    opts      ValuationOptions,
) (*AccountValuation, error)

func (s *Service) GetHoldings(
    accountID types.ID,
    asOf      types.Date,
    opts      ValuationOptions,
) ([]Holding, error)

type ValuationOptions struct {
    IncludeClosed bool   // when true, Holdings includes rows where Shares == 0
}
```

The current zero-arg form stays available by passing `ValuationOptions{}`
(behavior unchanged from today aside from the new total-return fields,
which are always populated).

### Helpers

- `computeRealizedGainAndFees(ctx, accountID, secID, txns) → (realized, fees Money)`
  — shared by lot-tracked and non-lot paths
- `replayRealizedGain(accountID, secID, txns) → Money` — used by the
  non-lot path; builds on `replayPosition`
- `sumDividendsForSecurity(accountID, secID) → Money`
- `sumInterestForAccount(accountID) → Money`
- `totalCostDeployed(accountID, secID) → Money`
- `listAllHeldSecurities(accountID) → []SecurityID` — open + ever-closed,
  used when `IncludeClosed == true` to surface fully-sold tickers

## Corporate actions

`RebuildPositions` and the non-lot realized-gain replay handle corporate
actions **per-security**, not all-or-nothing. A security touched only by
stock splits is replayed normally — each split's dated ratio is interleaved
into the position replay (`replayPosition`) and the realized-gain replay
(`replayRealizedGain`) — so a clean holding heals and reports realized gain
across splits even on a database that contains corporate-action history.
Only securities with a **merger or spin-off** (cross-security transforms /
cost-basis reallocation a per-security replay can't reconstruct) are skipped.

When a security contains corporate-action records:

- **Lot-tracked accounts** — realized-gain calculation works unchanged for
  every action type. Lots are mutated in-place by the corporate-action
  service (a split scales `shares` / `original_shares` / `cost_per_share`;
  mergers and spin-offs reallocate cost basis), and `transaction_lots` rows
  reference those lots. So the lot path is robust to splits, mergers, and
  spin-offs; numbers come out correct.
- **Non-lot accounts** — splits are reconstructed by the split-aware replay,
  so realized gain stays available across a split. For a security with a
  **merger or spin-off**, the replay can't reconstruct the cross-security
  transform, so the valuation service sets `RealizedGain = ZeroMoney` and
  emits a warning marker: `Holding.RealizedGainUnavailable = true`. The
  TUI/CLI render this as `(unavailable)` and a footnote explaining why; the
  other total-return components are still computed.

For exact non-lot realized gain across a merger or spin-off, enable lot
tracking on the account before running the action.

## CLI

### `investment portfolio` (extended)

New flag:

```
--include-closed     Include securities you no longer hold (fully sold).
                     They appear in a separate "Closed positions" section
                     after open holdings.
```

Default output adds total-return columns to the existing table:

```
TICKER  SHARES   PRICE     VALUE       BASIS       UNREAL       DIV       REAL        FEES     TOTAL RETURN    RET %
AAPL    100      150.00    15,000.00   12,000.00   +3,000.00    +450.00   —           −10.00   +3,440.00       +28.67%
VTI     50       240.00    12,000.00   10,500.00   +1,500.00    +120.00   +200.00     −5.00    +1,815.00       +16.50%

Account totals
  Market value          27,000.00
  Cash                   1,200.00
  Total value           28,200.00
  Cost basis (open)     22,500.00
  Unrealized gain       +4,500.00
  Realized gain           +200.00
  Dividends received      +570.00
  Interest received        +12.50
  Fees paid               −15.00
  Total return          +5,267.50
  Total return %         +22.51%
```

With `--include-closed`, a `Closed positions` block appears beneath open
holdings. A closed position is a security that a row of the account moved
shares of (`buy`, `sell`, `reinvest_dividend`, `fee_liquidation`,
`transfer_shares` or `exchange`) and that the account no longer holds. So a
security that came in by a merger or a spin-off and was later merged away
is listed too (`listEverHeldSecurities`, HIGH-20):

```
Closed positions (fully sold, total-return only)
TICKER  REALIZED    DIV        FEES      TOTAL RETURN    RET %
TSLA    +1,250.00   +30.00     −7.50     +1,272.50       +35.45%
```

### `investment portfolio --show-lots`

Unchanged. Lot detail rows are unrealized-only; total-return columns are
already aggregated at the holding level.

### CSV output

`tmoney investment portfolio --account X --csv` (existing flag, if
present) includes the new columns. Closed positions are appended after
open ones only when `--include-closed` is set. A `position_status` column
(`open` | `closed`) distinguishes them.

## TUI

The Securities and Prices views are unchanged. The **Account register
header** for investment accounts gains a one-line total-return summary
above today's "Cash / Market value / Total" panel:

```
Cash $1,200.00   Mkt $27,000.00   Tot $28,200.00
Unrealized +$4,500 · Realized +$200 · Div +$570 · Int +$13 · Fees −$15
Total return +$5,267.50  (+22.51%)
```

`Account → Show closed positions` menu item (toggle) flips
`IncludeClosed`. When on, the holdings list at the top of the register
gains a "Closed" section with closed tickers rendered in muted color.

The dashboard's per-account valuation card gains a `TR` row showing total
return $ and %. No new keystrokes.

## Validation and edge cases

| Case | Behavior |
|---|---|
| Position with no buys (received only via `transfer_shares`) | `TotalCostDeployed = 0`; `TotalReturnPct = nil`; displayed as `—`. Unrealized + realized + dividends still summed. |
| Closed position that paid dividends after sale (rare; e.g., last record date before sale clears) | Dividend included in `dividends_received`. Position still considered closed (`Shares == 0`). |
| `fee_liquidation` reduces shares to zero | The position closes. The fee_liquidation contributes its full `total_amount` to `fees_paid` **and** realizes gain on the disposed shares (`(price − avg_cost) × shares`), the same as a sell. |
| Non-lot account with corporate actions | `RealizedGain` shown as `unavailable`; other components still computed. |
| Reinvest after position has been fully sold (data-entry error) | Treated as a re-open: new lot/position is created, fresh cost basis. The reinvest counts as income (`dividends_received`), not as deployed capital. |
| Account with `cash` type or `loan` type | Out of scope; total return is investment-account-only. |
| `asOf` date in the past | Realized gain, dividends, interest, fees are summed only for transactions on or before `asOf`. Unrealized uses the price as of that date. |

## Test plan

Unit tests in `internal/investment/valuation_service_test.go`:

- Holding with only buys → total return = unrealized
- Holding with buys + cash dividends → total return = unrealized + dividends
- Holding with buys + reinvested dividends → reinvest DOES add to
  dividends_received (income), is excluded from total_cost_deployed, and its
  share appreciation flows through unrealized; total return = value − buys
- Lot-tracked sell at gain → realized gain = (sell_price − lot_cost) × shares
- Lot-tracked sell at loss → realized gain negative
- Non-lot sell at gain → replayRealizedGain produces same number as
  lot-tracked equivalent
- `fee_liquidation` → contributes its full amount to fees **and** realizes
  gain on the disposed shares; non-lot replay agrees with the lot-tracked
  path for identical economics (e.g. 0.1 sh @ $200 from $100 basis → $10)
- Buy commission → counted in fees, not in cost basis
- Closed position with `IncludeClosed = false` → not in holdings
- Closed position with `IncludeClosed = true` → present with
  `IsClosed = true`, zero shares, populated total-return fields
- Corporate action exists + non-lot account → `RealizedGainUnavailable`
  is true; other fields populated
- `TotalCostDeployed = 0` → `TotalReturnPct == nil`

CLI tests in `internal/cli/investment_test.go`:

- `investment portfolio` default output has new columns
- `investment portfolio --include-closed` adds Closed section
- Account totals row matches the sum of per-security values

## Money- and time-weighted return

`total_return_pct` divides by the sum of buys, so turning idle cash into
shares raises the denominator and dilutes the percent even though the
account is worth exactly what it was a moment before. Two figures that
measure against the money that crossed the account boundary instead are
carried on `AccountValuation` (`internal/investment/performance.go`):

| Field | Meaning |
|---|---|
| `MoneyWeightedReturnPct` | Holding-period IRR (XIRR) of the external flows plus the closing value, compounded over the flows' span, from the first flow to the last. The closing value is the last flow, except a closing value of 0 after money has come out: it adds nothing to the IRR, so the days after an account was emptied are not compounded. A closing 0 with no money out is a total loss and stays. The investor's own return: it rewards adding money before a rise and removing it before a fall. |
| `MoneyWeightedReturnAnnualizedPct` | The IRR per year. Set only when the flows span at least 365 days, so a move of a few days is never printed as an absurd annual rate. The first ledger row can be years before the first flow, and the as-of date years after the last. |
| `TimeWeightedReturnPct` | Cumulative growth chained across the sub-periods between external flows. The holdings' return, independent of contribution size and timing, comparable to a fund's published figure. |
| `TimeWeightedReturnAnnualizedPct` | The cumulative TWR per year, over the days of the chained sub-periods. Set only when those days are at least 365. |

**External flows** are `deposit`, `withdrawal`, `transfer_cash` (signed
`total_amount`) and `transfer_shares` (the cost basis that moved; the ledger
stores no market value for it). Buys, sells, dividends, interest, fees and
corporate-action `exchange` rows are internal and are not flows. The
`deposit` rows a merger (cash consideration) or an older spin-off
(cash-in-lieu) posts are proceeds of a holding, not contributions: they are
recognised by their memo (`MemoMergerCashConsideration`,
`MemoSpinOffCashInLieu`) and treated as internal. A spin-off recorded after
CRIT-09 posts cash-in-lieu as the `sell` of the fraction, which is internal
like any sell.

**Historical value.** Both need the account's value on every flow date. A
single ascending pass over the ledger rebuilds cash from the cash-affecting
types and shares from a per-security replay that applies the corporate
actions of `replayPosition` (`replayEventsFor`) in the same order: a split,
a spin-off that scales the parent's running cost by its
`parent_allocation_pct`, and a merger that zeroes its source security. Each
applies on its date, after the rows of that date and before the rows dated
after it, so a buy after a spin-off keeps its full cost. Each position is
priced from the stored history on or before that date. Split processing
rewrites stored prices on or before the split day into post-split units, so
when a checkpoint falls before a split the stored price is scaled back up
by every split dated after the checkpoint. With no price yet the position
is carried at its running cost basis, the same fallback the live valuation
uses. A share removal larger than the running position clamps to zero
rather than failing the valuation.

**TWR chain.** Checkpoints are the first ledger date plus every date with a
net external flow `F`. For each checkpoint with value `V` (end of day, flow
included) the sub-period factor is `(V − F) / V_prev`, taken only when
`V_prev > 0`; a final factor `V_asOf / V_last` closes the chain. The result
is `∏ factor − 1`. A sub-period with `V_prev ≤ 0` is not chained, and its
days do not count toward the year that the annual figure needs. **IRR**
solves `Σ −F_i · e^(−x · years_i) + V_asOf · e^(−x · years) = 0` for
`x = ln(1+r)`, bracketing outward from 0 and bisecting; solving in log
space lets a large one-day gain or loss find its root. The bracket stops at
`|x · span| = 700`, so `e^(x · span)` stays finite, and each term is
divided by the largest `e^(−x · years_i)`, so no term overflows and the sum
is never `NaN`. A ledger whose flows never return anything positive is a
total loss and reports −100 %. The holding-period figure is
`e^(x · span) − 1`.

Each field is `nil` — rendered `—` — when the ledger cannot define it: no
external flows, no sub-period with a positive opening value, or no root.

**As-of.** IRR and TWR replay the ledger up to `asOf`. The other totals do
not: cash and holdings are the current book priced on or before `asOf`. On
`investment portfolio --as-of` in the past the two groups can therefore
describe different books; full as-of holdings are out of scope here.

The TUI investment register shows `IRR x% · TWR y%` between total return
and value; each is the annualized figure when present, else the
holding-period figure marked `(cum.)`. The CLI `investment portfolio`
account totals end with `IRR` and `TWR` rows using the same rule, marked
`(annual)` or `(cumulative)`.

## Follow-up (not in this spec)

- **Per-security IRR / TWR** and a **user-selected date range** for both.
- **Share transfers at market value** — a transfer-in currently enters the
  IRR/TWR flow series at its cost basis, so a transferred position with an
  embedded gain understates the flow and overstates the return.
- **Realized gain in non-lot accounts with corporate actions** — would
  require either an action-aware ledger replay or persisting realized
  gain on each sell at sell time.
- **Return-of-capital action type** — currently not modeled; would reduce
  cost basis without being a sale, and would subtract from
  `total_cost_deployed`.
- **1099-B-style realized gains report** — short vs. long term broken
  out, exportable as CSV for tax prep.

## Resolved design decisions

1. **Denominator for `total_return_pct`** — sum of `buy.total_amount` only
   (your own contributions). Reinvested dividends are treated as income
   (counted in `dividends_received`), not deployed capital, so total return
   measures earnings against the money you actually put in
   (`total_return = market value − your buys`). *(Revised: reinvested
   dividends were originally counted as deployed capital and excluded from
   dividends, which understated total return by the reinvested amount.)*
2. **`fee` transactions (no `security_id`)** — recorded at the account
   level only. They contribute to `AccountValuation.FeesPaid` but never
   to any per-security `Holding.FeesPaid`.
3. **Sign convention for `FeesPaid`** — stored as a positive magnitude
   on the struct and subtracted in the total formula. UI renders the
   column with a leading `−` so the subtraction is visually obvious.
