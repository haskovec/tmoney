# Design sketch: TUI decomposition — one modal registry, and the god struct's other half

**Date:** 2026-08-08 (revised 2026-08-09 after design review)
**Status:** BUILT, phases 0–5 — **covers item 4a only.** 4d is built for the
five files item 4 named — paycheck, loan, split, scheduled, scheduled-preview —
and no `internal/tui` production file over 1,000 lines remains except the two
4b views (see the note at the end of §4). 4b is untouched; 4c is built for the five
surfaces §4 ordered (transfer, paycheck, split, loan, create-category) and not
for the rest. See the closeout table below.

**Addresses:** `specs/code-quality-review.md` item 4 (TUI god-objects: dialog
state on `App`, wizards past 1k–1.8k lines) — **partially**.

### Item 4 is four jobs, not one

Item 4 names two symptoms in one paragraph: `App` field sprawl, and 1k–1.8k-line
surface files. They have different causes and different fixes, and conflating
them is how this work would acquire a permanent, wrong TODO. Split explicitly:

| Slice | What it is | Covered here? |
|---|---|---|
| **4a** | The modal layer has no single concept: 81 loose fields, four hand-maintained lists, two invisible dialogs | **Yes** — phases 0–4 |
| **4b** | View-layer god files (`price_view.go` 1,116, `investment_register_view.go` 1,032) | No — separate design (§8) |
| **4c** | Controller boundary: `Open`/`Submit`/`Close` move off `*App` onto the surface type | **Yes, for the five surfaces §4 ordered** — transfer (phase 5), then paycheck, split, loan and create-category on 2026-09-13 (see the notes after phase 5). The other modal surfaces have not been through the motion |
| **4d** | Surface **file** size: `paycheck_wizard.go` 1,886, `loan_wizard.go` 1,288, `split_dialog.go` 1,172 | **Yes** — paycheck, loan, split, scheduled and scheduled-preview split 2026-09-13, each into files of 135–480 lines. Other modal surfaces were not in the table and were not split: `transfer_dialog.go` is 895 lines, `transaction_dialog.go` 750, `account_dialog.go` 507, `import_dialog.go` 505. The note at the end of §4 has the numbers |

**4d is the slice that actually closes the review's line table, and it does not
depend on 4a or 4c.** Measured: 1,462 of `paycheck_wizard.go`'s 1,886 lines are
*already* off `App` (70 of its 77 functions are on the wizard type or free).
A full 4c controller extraction would remove ~424 lines and leave a 1,462-line
file. `split_dialog.go`'s `App` region is 199 lines of 1,172. The wizards are god
files in their **non-`App` half**, so making them controllers barely dents their
size. See the note at the end of §4.

Nothing here should be read as closing item 4. It closes 4a, pilots 4c, and
names 4b and 4d with the measurement that sizes them.

| Phase | Shipped | What it does |
|---|---|---|
| 0 | **yes** | Render the two dialogs that no code paints today (a live bug, §1.3) |
| 1 | **yes** | Declare `Modal`; give three types the methods they lack; one registry replaces the key and paint cascades |
| 2 | **yes** | Move the mouse cascade onto the registry; close the mouse/keyboard gap that `specs/tui.md` forbids |
| 3 | **yes** | Group each surface's loose fields into one struct; `App` sheds ~65 fields |
| 4 | **yes** | Move `app_update.go`'s message bodies onto those structs — **off** `App`, not into another `App` method |
| 5 | **yes** | One pilot controller: `open`/`submit`/`close` off `*App` for a single surface, proving 4c is reachable |

Read §1 first for the measurement, then §3 for the one prescription in the
review that this design rejects, then the phases.

---

## Goal

Make the TUI's modal layer one concept instead of four copies of a list.
Concretely, and measured:

1. The set of modal surfaces is declared **once**. Today it is written out four
   times, in four files, by hand (§1.2).
2. Every modal surface is reachable, paintable and clickable. Two are not
   today (§1.3).
3. Each dialog family owns its state in **one struct**. Today 81 of `App`'s 160
   fields are loose modal state (§1.1).
4. `app_update.go` stops reading other surfaces' private fields. It is 1,002
   lines and touches 94 of the 160 fields.
5. The review's instruction to make the wizards "packages under `tui/`" is
   **rejected in writing** (§3), so the next reader does not re-derive it from
   the old review.

Target numbers at the end of phase 5:

| Measure | Now | Target |
|---|---|---|
| `App` fields | 160 | ~95 |
| Methods on `*App` | 357 | **~398, and stated honestly** — see below |
| Copies of the modal list | 4 (31 + 29 + 32 + 30 entries) | 1 |
| `app_update.go` lines | 1,002 | ~300 |
| Modal surfaces that never render | 2 | 0 |
| New packages | — | 0 |
| Surface-file line counts | 1,886 / 1,288 / 1,172 | **unchanged — that is 4d** |

The `*App` method-count row is the one the first draft of this design got wrong,
and the corrected number is still not flattering. It is stated anyway.

`app_update.go` has 89 case arms. **61 have four or more code lines** and would
need a name if moved; 28 are short enough to stay inline. The first draft's
phase 3 said "move each arm's body into its surface's file as an `App` method",
which lands `*App` at **~418 methods** — the wrong direction for a design whose
complaint is that everything is an `App` method.

Reordering structs-first helps, and it does not fix it. Measured, only **20 of
those 61 arms can become surface-struct methods**. The other 41 are pinned to
`*App` by what they touch: **53 of the 89 arms** touch the status bar, return a
`load*`/`reload*` command, call a service, read the sidebar, call `switchView`,
set `a.err`, or coordinate two surfaces. §5.5 forbids putting services on a
surface struct, so those arms cannot move without breaking a rule this design
relies on elsewhere.

So the honest projection is **357 → ~398** (+41), against ~418 for the naive
ordering. The reorder is worth doing — it is 20 methods and it puts the message
body next to the state it mutates — but **this design does not reduce `App`'s
method surface, and phases 0–5 are not the thing that will.**

That is 4c at full scope, and it is worth pricing here so phase 5 has a target
to argue about. Of today's 357 `*App` methods, **130 reference exactly one
surface family and touch no service, no chrome field and no second surface** —
they are relocatable in principle. The other 227 are pinned. So a complete 4c
would land `App` somewhere near **270 methods**, a ~30% cut. That figure is the
prize phase 5 exists to price — it is **not** a commitment this design makes,
and it must not be read into the status line. Phases 0–5 claim none of it.

## Non-goals

- **No new packages.** §3 gives the measurement that decides this. It is the
  same decision `design-service-decomposition.md` made for item 3, for the same
  reason, with a blast radius roughly 50× larger here.
- **No view-layer work.** `price_view.go` (1,116 lines, 33 `App` methods) and
  `investment_register_view.go` (1,032 / 20) are god files, but they are feature
  slices, not modal state. A `View` interface would also collapse the 11-arm
  focus switch in `switchView` (`app_menu.go:296`). That is a separate design.
  Mixing the two produces one change nobody can review.
- **No bubbletea sub-models.** A controller must not implement `tea.Model`.
  In bubbletea v2 `Update` returns the **root** model, so returning a controller
  from any `Update` path replaces the whole application. `tea.Model.View()` also
  returns `tea.View`, not `string`, while every overlay today returns a string
  that `App` composites. The registry keeps `Render(styles) string`.
- **No move of the sticky date.** `specs/tui.md:172-178` pins
  `txnDialogLastSavedDate` as session state shared across the transaction,
  investment and corporate-action dialogs, with "Cancel does not update it".
  It is a property of the session, not of any one dialog. It stays on `App`.
- **No work on review items 5 or 6.** `app.Services` keeps exposing
  repositories, and `NewServices` keeps its heal-on-open side effects. Phases 3
  and 5 touch code near both. Neither is in scope; §8 records what belongs to
  which item so it is not rediscovered.
- **No generic component framework.** The registry is one interface and one
  slice. If per-surface glue still hurts after phase 5, that is the moment to
  consider more — not before.
- **No surface file splits (4d) inside these phases.** Cheap, mechanical and
  independent — see the note at the end of §4. Excluded to keep one change
  reviewable, not because it is hard or unwanted. It may run in parallel under
  the rule in §8; it is a non-goal *of these commits*, not of the quarter.

---

## 1. The problem, measured

### 1.1 Half of `App` is modal state

`App` declares **160 fields** across 337 lines (`app.go:90-429`). **81** of them
are dialog, wizard or overlay state. 357 methods hang off `*App` across the 56
non-test files.

No dialog owns a struct. Each family spreads its handle, its form data and its
parallel ID slices across separate flat fields. The Sell dialog is typical:

```go
// internal/tui/app.go
sellDialog            *dialog.Dialog
sellDialogData        *sellDialogData
sellDialogSecurityIDs []types.ID
sellDialogLots        []*investment.Lot
```

Four fields, one concept, and nothing in the type system ties them together.
The Transfer Shares dialog uses five. The three corporate-action dialogs use
four each.

### 1.2 The same list is written four times

There are **32 distinct modal surfaces**. The list of them appears in four
places, in four files, maintained by hand — and no list holds all 32:

| File | Function | Surfaces | Orders by |
|---|---|---|---|
| `app.go:539` | `handleKeyPress` | 31 | input priority (first match wins) |
| `app_view.go:39` | `renderLayout` | 29 | paint order (last painted is on top) |
| `app_mouse.go:11, 232` | `handleMouseEvent` / `handleDialogMouse` | 32 | its own third order |
| `app_helpers.go:130` | `isDialogVisible` | 30 | none (an `\|\|` chain) |

`app_mouse.go:249` documents the duplication in a comment:
`// dialog.Dialog cascade (same order as handleKeyPress)`.

Adding a dialog therefore costs four edits in four files, and nothing detects a
missed one. §1.3 is what happens when an edit is missed.

### 1.3 Two dialogs take keystrokes and never render — a live bug

Of the 32 surfaces, exactly **three** are absent from at least one list:

| Surface | key | paint | mouse | isDialogVisible |
|---|:---:|:---:|:---:|:---:|
| `importDialog` | Y | **N** | Y | **N** |
| `linkTransfersDialog` | Y | **N** | Y | **N** |
| `corporateActionDetail` | **N** | **N** | Y | Y |

`importDialog` and `linkTransfersDialog` are built (`app_update.go:900, 911,
919, 943`), key-routed (`app.go:575, 580`) and mouse-armed (`app_mouse.go:320,
331`). They appear in **neither** `renderLayout` nor `isDialogVisible`.

Both are reachable from the menu bar:
- File → "Import Transactions..." (`widget/menubar.go:130` → `app_menu.go:76`)
- Transactions → "Link Transfers..." (`widget/menubar.go:174`)

Proven by probe, not by reading. A scratch test set each dialog on an otherwise
default `App` and called `viewContent()`:

```
TestProbe_ImportDialogNeverRenders
    NOT RENDERED: title "Pick Source Account" absent from renderLayout output
TestProbe_LinkTransfersDialogNeverRenders
    NOT RENDERED: title "Link Transfers" absent from renderLayout output
TestProbe_ControlAboutDialogDoesRender
    control OK: About renders
```

The control case rules out a broken probe. `git log -S 'importDialog' --
internal/tui/app_view.go` returns nothing: the import dialog has never been
painted in the history of the repository.

The user-visible effect: choosing File → Import blanks nothing and shows
nothing, but the next keystrokes go to an invisible form. Because
`handleMouseEvent` gates on `isDialogVisible()` (`app_mouse.go:26`), which also
omits both dialogs, their mouse arms are dead too.

The mirror case: `corporateActionDetail` is in `isDialogVisible` and the mouse
gate but has **no** key arm, and a second compositor inside the view body paints
it (`corporate_action_history.go:232-235`) rather than `renderLayout`. That one
is arguably correct — it is a view-embedded panel, not a floating modal — but
nothing in the code says so, which is why it reads as a fourth inconsistency.
Phase 0 makes that call explicitly, either way.

This is the same finding shape as item 3's §11.3: *a duplicated concept is a
place where two answers disagree, and enumerating the disagreements finds bugs.*
Here the concept is duplicated four times and three answers disagree.

### 1.4 The interface already exists; three types do not implement it

`*dialog.Dialog` — 26 of the 31 surfaces — already provides the whole set:

```go
IsVisible() bool                                        // dialog/dialog.go:90
SetVisible(bool)                                        // dialog/dialog.go:95
HandleKey(tea.KeyPressMsg) DialogAction                 // dialog/input.go:8
HandleMouse(tea.MouseMsg, int, int) DialogAction        // dialog/mouse.go:274
Render(widget.Styles) string                            // dialog/render.go:18
```

`Render` and `HandleKey` take styles as a **parameter**, not off `App`. That is
the property that makes a registry possible at all.

Three bespoke types diverge, and each divergence is small and known:

| Type | Has | Lacks |
|---|---|---|
| `PaycheckWizard` | all five | `HandleMouse` takes an extra `styles` parameter (`paycheck_wizard.go:1358`) |
| `SplitDialog` | four | only `HandleMouseLocal(x, y)` (`split_dialog.go:834`); hard-blocked from the mouse path by an early return (`app_mouse.go:245`) |
| `SchedulePreviewDialog` | `IsVisible` only | `SetVisible`, `HandleKey`, `HandleMouse`, `Render` — all four live as `App` methods |

So the interface cannot be declared today. Phase 1 fixes three types first.
That is a small, bounded, compiler-checked job, not a rewrite.

### 1.5 Two modals are visible together in exactly one case

A registry must reproduce today's behavior. The four lists order the surfaces
differently, so the safety question is: **which pairs can be visible at the same
time?** For any pair that cannot co-occur, the orders cannot disagree
observably.

Enumerated from the code, the answer is short.

**Case A — the create-category divert is a swap, not a stack.** All eight
originating surfaces hide themselves before showing the sub-dialog. Verified in
all eight:

| Surface | Hides itself at |
|---|---|
| Transaction | `transaction_dialog.go:510` |
| Transfer | `transfer_dialog.go:440` |
| Scheduled | `scheduled_dialog.go:612` |
| Scheduled transfer | `scheduled_transfer_dialog.go:445` |
| Scheduled preview | `scheduled_preview_dialog.go:805` (hides the header) |
| Split | `split_dialog.go:1017` |
| Paycheck wizard | `paycheck_wizard.go:1619` |
| Loan wizard | `loan_wizard.go:625` |

The preview case is subtle and load-bearing:
`SchedulePreviewDialog.IsVisible()` **delegates** to its header dialog
(`scheduled_preview_dialog.go:457`), and the divert hides that header. So the
preview leaves all four lists at once. Any registry must keep that aliasing, or
the preview will paint under the sub-dialog.

**Case B — the merger confirmation is also a swap.** `submitMergerDialog` calls
`closeMergerDialog()` before it loads the confirmation
(`corporate_action_merger_dialog.go:208`).

**Case C — `showConfirmDialog` is the one true stack.** It leaves the surface
underneath visible (`scheduled_dialog.go:935`, `:1027`). It also parks a
continuation on `App`:

```go
confirmAction func() tea.Msg    // app.go:405
```

Nine call sites across seven files. Here the orders agree: confirm has the
highest key priority (rank 2) and paints second from the top (rank 28).

**Conclusion.** The four lists agree on every pair that can co-occur. They
disagree only on pairs that cannot. Collapsing them is therefore safe — but the
proof is this enumeration, not an assumption, and phase 1 must land it as
tests-as-spec. The one behavior change the collapse forces is the §1.3 fix, and
phase 0 lands that separately so it is reviewed as a bug fix rather than hidden
inside a refactor.

---

## 2. The shape

### 2.1 One interface

```go
// Modal is a surface that takes input away from the view underneath while it
// is visible. Every dialog, wizard and overlay in the TUI is one.
type Modal interface {
	IsVisible() bool
	SetVisible(bool)
	HandleKey(tea.KeyPressMsg) dialog.DialogAction
	HandleMouse(msg tea.MouseMsg, styles widget.Styles, w, h int) dialog.DialogAction
	Render(styles widget.Styles) string
}
```

`*dialog.Dialog` needs a two-line adapter for the wider `HandleMouse`; it
already has the rest.

Styles stay a **per-call parameter**. `App.styles` is a value field mutated in
place by `Resize` (`app_update.go:21`) and `ApplyTheme` (`app.go:503`). A
controller that captured styles at open time would keep the pre-resize width and
the old palette for its whole life.

### 2.2 One registry

The glue that `App` supplies per surface — what to do on submit, what to do on
cancel — becomes data:

```go
type modalEntry struct {
	modal    Modal
	onSubmit func(*App) (tea.Model, tea.Cmd)
	onCancel func(*App) (tea.Model, tea.Cmd)
}

// modals returns every modal surface in priority order: index 0 receives keys
// first and paints last (on top). The single source of the order that
// handleKeyPress, renderLayout, handleMouseEvent and isDialogVisible each
// spelled out by hand.
func (a *App) modals() []modalEntry
```

Keys walk the slice forward and stop at the first visible entry. Paint walks it
backward. `isDialogVisible` becomes "any entry is visible". The mouse path walks
it forward like keys.

`renderLayout` keeps its explicit `SetMaxHeight` step, because that write is
load-bearing — see §5.1.

**Where the glue ends up.** Through phase 2, `onSubmit`/`onCancel` are closures
over `*App` calling today's `submitXDialog`/`closeXDialog` — that is what makes
phases 1–2 pure routing changes. Phase 5 moves the *bodies*, and the entry must
then be a thin wrapper, not a second implementation:

```go
// After phase 5, for the piloted surface. The entry stays one line; the
// behavior lives on the surface. The failure mode this forbids is a 200-line
// onSubmit closure on App coexisting with surface methods — two paths for one
// action, which is the thing this design exists to remove.
{
	modal:    a.transfer,
	onSubmit: func(a *App) (tea.Model, tea.Cmd) { return a.transfer.submit(a) },
	onCancel: func(a *App) (tea.Model, tea.Cmd) { a.transfer.close(); return a, nil },
}
```

Surfaces that have not been through 4c keep the closure-over-`App` form. Both
shapes are legal at once; what is not legal is one surface having both.

### 2.3 What the registry cannot do

Item 3's §11.3 found that every extracted type was defined by what it *cannot*
do. Stating that up front here:

- The registry **cannot own services**. It is a list of surfaces and their glue.
- The registry **cannot handle messages**. Saved messages arrive after their
  dialog is closed (§5.2), so message routing stays on `App`.
- The registry **cannot decide modality**. Each surface answers `IsVisible()`
  for itself, including `SchedulePreviewDialog`'s delegation to its header.
- The registry **cannot express two orders**. It is one slice. §1.5 is the proof
  that one order is enough; if a future surface needs key priority and paint
  order to differ, that surface is wrong, not the registry.

---

## 3. Why not packages — the review's item 4 prescription, rejected

The review says the wizards "should be packages under `tui/`". This design does
not do that, and the reason is a constraint the repository already wrote down.

Commit `01aa7b7`, which created `tui/widget` and `tui/dialog`, recorded it:

> Go requires methods to be defined in their type's declaring package, so the
> App-behavior files are pinned to `internal/tui/`. The widget and dialog files
> were the subset with zero App-method definitions.

So a package can only take code that is **already off `App`**. Packages are the
*result* of decomposition, not the *method*. Moving `paycheck_wizard.go` to
`internal/tui/paycheck` today would move a file whose last 430 lines are `App`
methods — they would have to stay behind, and the package would hold a type that
`App` still drives. That is a rename, not a decomposition.

The costs are measurable, and they are all paid before any structural gain:

1. **Tests.** All 66 test files declare `package tui`. There is no
   `package tui_test`. Grep finds **2,084** `app.<unexported>` references and
   **688** `&App{...}` literals, each naming three to ten unexported fields.
   `design-service-decomposition.md` refused a package split over **41** such
   tests. This is 50× that.
2. **`errMsg`.** `type errMsg struct{ err error }` (`app.go:864`) is the only
   error channel out of a `tea.Cmd`, with 246 references in 38 non-test files.
   A subpackage cannot construct it, and it cannot be imported back from `tui`
   without a cycle — `tui` already imports `tui/dialog` and `tui/widget`.
3. **The return type.** Every `handleXKey` and `submitX` returns
   `(tea.Model, tea.Cmd)` and returns `a`. A subpackage cannot name `*App`, so
   ~90 signatures change before one behavior does.
4. **Shared helpers.** The wizards' `App`-free regions call `parseAmountInput`,
   `parseDateInput`, `buildCategoryOptions` and `formatDashboardMoney`, all
   declared in `package tui`. `keyMap` is unexported with 103 `a.keys.*`
   references across 15 files.
5. **Naming.** `internal/loan` already exists and `loan_wizard.go` imports it,
   so `internal/tui/loan` needs an alias on day one. The CLI split hit this on 9
   of 11 nouns (`specs/cli-package-split.md`, R1).
6. **Precedent against.** `specs/cli-package-split.md` D1 states that per-noun
   vertical slices work for the CLI *because* "CLI commands share no mutable
   state (unlike `tui` views, which share one Bubbletea model), so per-noun
   vertical slices are clean here when per-view was not in `tui`." The CLI
   coupling was a star. The TUI's is a web: eight create-category surfaces,
   three owners of `SplitDialog`, twelve files touching `createCatDialog`.

**The decision.** Phases 1–4 stay in `package tui` and cost zero test rewrites
in phases 0–3. If, after phase 4, a surface's state and behavior live entirely
in one struct with no `App` methods left, that surface has become a package
candidate on its own merits. Re-open the question then, with that surface's
numbers. Do not re-open it from the old review.

**Re-opened (2026-10-05), after phase 4 of the view layer.** The numbers
and the decision are in `specs/design-tui-subpackages.md`: the chart panel
and the Sidebar become packages; the wizards, the views and `errMsg` stay.

---

## 4. Phases

### Phase 0 — paint the two invisible dialogs

Add `importDialog` and `linkTransfersDialog` to `renderLayout` and
`isDialogVisible`. Give `corporateActionDetail` a key arm or record why it does
not need one.

This is a bug fix, not a refactor. It ships first and alone so review can judge
it as one. It also removes the only user-visible change the registry would
otherwise smuggle in.

Tests: one render assertion per dialog, of the shape the §1.3 probe used.

**Record a decision for `corporateActionDetail` in this phase**, do not leave it
observed. It is painted by the view body (`corporate_action_history.go:232-235`),
sits in the mouse gate and `isDialogVisible`, and has no key arm. Either it is a
modal (give it a key arm and move it into the registry) or it is a view-embedded
panel (leave it out of `modals()` and say so in a comment). Both are defensible;
silence is not, because the next reader will re-derive the question.

#### Phase 0 is not a "pure bug fix" — say so

Painting these dialogs promotes two paths from unreachable to usable, and their
wiring has a known defect. `runImportPreview` (`import_dialog.go:373`),
`runImportExecute` (`:425`) and both link-transfer commands
(`link_transfers_dialog.go:31, 45`) each call `app.NewServices(a.db)` on a
command goroutine. `NewServices` writes on construction — `EnsurePaycheckCategories`
(`registry.go:101`), `EnsureValueAdjustmentCategory` (`:105`), `HealAllAccounts`
(`:131`) and `HealNextDates` (`:148`). So **opening the import preview silently
heals scheduled dates and investment accounts**, and it reads `a.db` at goroutine
time rather than capture time (§5.6).

Two things follow, and neither is optional:

1. **Phase 0's exit criteria include a manual smoke of File → Import and
   Transactions → Link Transfers end to end** — not merely "the title appears in
   the rendered output". A render assertion proves the paint fix; it does not
   prove the feature works.
2. **File the four call sites against review item 6 before phase 0 merges** (§8).
   They are item 6's territory, not this design's, but phase 0 is what makes
   them reachable, so phase 0 is what owes the follow-up.

Worth stating plainly, because it cuts the other way: this is **not** a
regression phase 0 introduces. The dialogs already take keystrokes today
(`app.go:575, 580`) and Enter already submits, so a user can drive an invisible
import right now. Painting them strictly reduces risk. The point is only that
"nobody could use it" stops being the mitigation.

### Phase 1 — declare `Modal`; collapse the key and paint cascades

1. Normalize the three bespoke types (§1.4). `SchedulePreviewDialog` gains
   `SetVisible`, `HandleKey`, `HandleMouse` and `Render` by moving the existing
   `App` method bodies onto it. `SplitDialog` gains `HandleMouse`.
   `PaycheckWizard.HandleMouse` already has the target signature.
2. Declare `Modal` and `modals()`.
3. Replace `handleKeyPress`'s 31 entries and `renderLayout`'s 29 with walks over
   the registry. Derive `isDialogVisible` from it.
4. Land §1.5 as tests: one test that pins the registry order, and one per
   co-occurring pair (create-category over each of its 8 originators; confirm
   over scheduled and over split) asserting which surface takes a key and which
   paints on top.
5. Record the §5.0 nil decision in writing, and land guard 1.

`app_view.go` keeps its explicit `SetMaxHeight` call (§5.1).

#### Built: the interface is narrower than §2.1, and the reason is measured

§2.1 declares five methods. What shipped is two:

```go
type Modal interface {
	IsVisible() bool
	Render(styles widget.Styles) string
}
```

`HandleMouse` is deferred to phase 2, which is the phase that calls it — and
that is a better split than §1.4 implied, because `SplitDialog`'s missing
`HandleMouse` is a *mouse* problem, blocked behind a mouse early return.

`HandleKey` is the interesting one, and it is **not deferred — it is rejected**.
Measured across the 31 key arms: **30 already call `X.HandleKey(msg)` exactly
once.** So the method exists nearly everywhere and looks like an easy win. But
what follows the call is a switch on the returned `DialogAction`, and *that* is
what varies — four distinct action sets across the arms (`Submit`, `Cancel`,
`AddNew`, `Alternate`) — and **every arm of every switch needs `*App`**: to call
a service, to close a sibling surface, or to divert into create-category. A
registry walk cannot dispatch it.

Putting `HandleKey` in the interface would therefore add a member that 31 types
satisfy and no walk calls, and it would force the one type that lacks it,
`SchedulePreviewDialog`, into a restructure to produce a method nothing invokes.
Its multi-line path interleaves `maybeReseedLoanPreview` and
`freezeLoanSeedIfEdited` — both needing `a.scheduledTxnSvc` — between the inner
`HandleKey` and the action switch, and §5.5 forbids a surface holding a service.

So key dispatch is per-surface glue and lives on `modalEntry.onKey`, holding
today's `handleXKey` method unchanged. That is what makes the collapse a pure
routing change. `SetVisible` is out for the same class of reason: only the
create-category divert calls it, and it calls it from the originating surface,
never from the registry.

**The rule this sets: add a member when a walk needs it, not before.** §2.3
listed what the registry cannot do; this adds a fourth entry to that list — *the
registry cannot own input dispatch*, because every dispatch needs `*App`. That
is the same finding shape as §5.2 (it cannot route messages).

Three surfaces have no modal-typed field and needed adapters: the help overlay
(a bare `bool`), the merger confirmation (visibility is the presence of its
data), and the backup dialog (its dialog is one level in). Each is named in the
guard's `registryOnlySurfaces` with its reason, so a fourth cannot appear
silently.

#### Built: §1.5 verified by differential, and the paint order was wrong

§1.5 argues the collapse is safe because the four lists agree on every pair
that can co-occur. That argument was checked, not taken. With the old cascades
kept alongside the new walks, a differential ran every surface and every pair:

| Check | Result |
|---|---|
| `isDialogVisible`, per surface | identical |
| Paint, single surface | identical |
| **Key routing, all 496 pairs** | **identical** |
| Paint, all 496 pairs | **352 change which surface ends up on top** |

Key routing is identical by construction — the registry order is
`handleKeyPress`'s order — and the differential proves it rather than assuming
it. Paint is where the old lists disagreed, and 352 of 496 is far too large a
number to wave through with "they cannot co-occur". So the differential was
narrowed to the question that matters: **does any pair that can be visible at
once change?**

By §1.5's own classification the co-occurring set is small. Cases A and B are
*swaps*, not stacks — all eight create-category originators hide themselves, and
`submitMergerDialog` closes the merger dialog before its confirmation loads — so
neither belongs in the set. Only Case C, `showConfirmDialog`, is a true stack.
One correction to §1.5's supporting detail: `backup_dialog.go:118` nils
`a.backupDialog` *before* calling `showConfirmDialog`, so restore-from-backup is
a swap too, leaving confirm-over-scheduled and confirm-over-split.

**Neither changed.** The 352 are all pairs that cannot co-occur.

And the first pass got this wrong in an instructive way. A differential run
against a 4-character base layout reported **0 of 992 pairs differing** — a
false pass, because no overlay could be distinguished on a layout that small. A
self-test asking "can this comparison see *any* difference?" caught it. A
differential that cannot fail is worth less than no differential, because it
reads as proof.

**The new order also fixes a latent bug.** Five of the 352 are create-category
against its originators, and there the *old* order was wrong: create-category
was painted second from the bottom, so `transfer`, `scheduled`,
`schedulePreview`, `paycheckWizard` and `loanWizard` all painted **over** the
sub-dialog they had just opened. Invisible today only because each originator
hides itself first. Deriving paint from key priority makes the surface that owns
the keyboard also the surface on top — correct by construction rather than by
eight cooperating call sites. `TestModals_CreateCategoryOutranksItsOriginators`
pins it.

**Phase 1 does not touch the mouse.** `handleDialogMouse` keeps its 30 hand-written
entries until phase 2, so for one phase the registry is the source of truth for
two of the four lists and not the third. That is deliberate — the mouse path
carries the Cancel-semantics change (§ phase 2), which is a behavior change and
must be reviewed on its own. Do not let phase 1's exit criteria imply the
cascade is gone.

### Phase 2 — the mouse cascade

Move the mouse cascade's 32 entries (`handleMouseEvent` plus
`handleDialogMouse`) onto the same registry.

This closes a gap that `specs/tui.md:687-695` forbids: "Clicking a dialog button
is exactly equivalent to the keyboard action (Enter on Save, Esc on Cancel):
both input paths route through the same submit/cancel handler."

`handleMouseEvent` has **27** Cancel arms. Eight call the surface's close
helper. **Nineteen inline `X.SetVisible(false); X = nil`** and leak whatever
else that surface owns. The keyboard path calls the helper in every case, so
the two input paths leave different state behind. Measured, for the arms where
a helper exists:

| Surface | Helper nils | Mouse arm nils | Leaked |
|---|---|---|---|
| Transfer shares (`:558`) | 5 | 1 | 4 |
| Scheduled (`:389`) | 5 | 1 | 4 |
| Transfer (`:372`) | 4 | 1 | 3 |
| Sell (`:524`) | 4 | 1 | 3 |
| Transaction (`:358`) | 3 | 1 | 2 |
| Buy (`:512`) | 3 | 1 | 2 |
| Stock split (`:570`) | 3 | 1 | 2 |
| Merger (`:582`) | 3 | 1 | 2 |
| Spin-off (`:596`) | 3 | 1 | 2 |
| Account (`:438`) | 2 | 1 | 1 |
| Cash operation (`:608`) | 1 | 1 | 0 |

Routing both input paths through one `onCancel` fixes all of them at once.

That changes observable post-cancel state, and some of the 688 test literals may
assert on the leftovers. Audit those assertions **before** the change, not
during. Note also that `securityDialog` and `priceDialog` have **no** close
helper at all — give them one in this phase rather than teaching the registry an
exception.

`SplitDialog`'s mouse early-return (`app_mouse.go:245`) is a deliberate block
today. Keep it as an explicit registry flag, or delete it and give the split
dialog working mouse support as a separate, stated change. Do not let it
disappear by accident.

#### Built: the asymmetry is wider than Cancel, and the shape follows from it

Before changing anything, each surface's keyboard switch was diffed against its
mouse switch. The result decided the design:

> **Every Submit, AddNew and Alternate body is byte-identical between the two
> paths. Only Cancel differs — and four surfaces have a post-switch tail the
> mouse path never had.**

That rules out the shape phase 2 was sketched with (`onSubmit`/`onCancel` on the
entry). If the two switches are already the same code written twice, the fix is
not to lift two of its arms into the registry — it is to have **one dispatcher
per surface that both paths call**. So each `handleXKey` was split in two:

```go
func (a *App) handleSellDialogKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if a.sellDialog == nil {
		return a, nil
	}
	return a.sellDialogAction(a.sellDialog.HandleKey(msg))
}

func (a *App) sellDialogAction(action dialog.DialogAction) (tea.Model, tea.Cmd) { … }
```

29 surfaces, mechanically. `modalEntry` gains `onAction`, and the mouse walk is
`e.onAction(a, HandleMouse(...))`. `specs/tui.md:687-695` stops being a rule
somebody has to maintain and becomes a fact about the code.

**The four tails, none of which the design predicted.** Each ran after the
keyboard switch and nowhere on the mouse path, so the derived state went stale
when the user clicked rather than typed:

| Surface | Tail | Effect of clicking instead of typing |
|---|---|---|
| `txnDialog` | `checkPayeeAutoFill` | no category auto-fill from the payee |
| `schedDialog` | `refreshSchedCategoryOptionsForAccount` | Value Adjustment does not appear/disappear when the account changes |
| `acctDialog` | `updateAccountFieldVisibility` | fields do not follow the account type |
| `stockSplitDialog` | `refreshStockSplitDialogMessage` | the ratio preview does not update |

`loanWizard` was the near-miss that proves the reading: it has the same shape,
and the mouse arm *did* carry it, as a `default:` case. One of five kept in
step by hand.

**One latent gap closed.** The paycheck wizard's mouse arm had no `AddNew` case
at all. Unreachable today — `PaycheckWizard.HandleMouse` only ever returns
`None`, `Submit` or `Cancel` — so it is not scored as a bug, but the moment the
wizard grows a clickable "add new category" the old shape would have dropped it
silently. The shared dispatcher cannot.

**`HandleMouse` stays out of `Modal`.** The base dialog's hit-testing takes no
styles and the paycheck wizard's does. Widening `dialog.Dialog.HandleMouse` to
accept a parameter it ignores would churn **18 call sites in the dialog
package's own tests** to satisfy an interface — the same trade phase 1 refused
for `HandleKey`. The divergence is instead stated once, in `modalMouseAction`'s
two-case type switch. Same rule as phase 1: **add a member when a walk needs it,
and only if the surfaces agree on its signature.**

**Every exception is named, not implied.** The original phase 2 marked the
split dialog and the merger confirmation `mouseBlocked`. By the time it landed
on `main`, both had gained real hit tests there (the split editor's
`HandleMouseLocal`, the merger confirmation's `[x]`/Cancel/Merge row), so the
flag was never needed: each is an `onMouse` override in the registry, stating
why it is not the default `HandleMouse`-then-`onAction` shape. The split
editor's override feeds its hit-test result through the same `splitDialogAction`
the keyboard uses. The corporate-action details panel stays outside the
registry and is reached by `handleDialogMouse`'s fallback when no registry
surface is frontmost.

#### Built: two tests that did not test anything, and how they were caught

The pre-change audit the design asked for found **no test asserting on
post-cancel leftovers** — 2 of 688 literals combine a mouse event with companion
state, and both are the file dialog's double-click tracker. So the fix shipped
with no existing coverage, and the new tests had to carry it. Two of them were
worthless on the first attempt:

1. **A tautology.** The first cancel-equivalence test called `onAction(Cancel)`
   twice and compared the results — the same function against itself, which
   passes whatever the code does. Rewritten to drive both real routes:
   `handleKeyPress(Esc)` against `handleMouseEvent(click on the Cancel button)`.

2. **A blind fixture.** Even then it passed against a deliberately reintroduced
   partial cancel, because the fixtures set only the dialog handle. With nothing
   in `sellDialogData`, `sellDialogSecurityIDs` or `sellDialogLots`, a close that
   leaks all three is indistinguishable from a complete one. The fixtures now
   populate companion state, and the mutation is caught:

   ```
   Esc cleared [sellDialog sellDialogLots sellDialogSecurityIDs sellDialogData],
   clicking Cancel cleared [sellDialog]
   ```

Both were found by **mutating the code and checking the test fails** — the same
discipline that caught phase 1's false 0-of-992 differential. The pattern is now
three for three across phases 0–2: *a test written for a refactor is not
evidence until it has been seen to fail.* Note also what caught the fixture bug
and not the test itself — the assertion compares a **reflected snapshot of every
pointer field on `App`**, not a hand-listed set per surface. A hand-listed set
would have omitted exactly the fields the inlined arms omitted.

### Phase 3 — per-surface state structs

Collapse each family's loose fields into one struct held by one `App` field:

```go
// before: 4 fields
sellDialog            *dialog.Dialog
sellDialogData        *sellDialogData
sellDialogSecurityIDs []types.ID
sellDialogLots        []*investment.Lot

// after: 1
sell *sellSurface
```

This is the first phase that changes tests, because the 688 literals name the
old fields. Do it one family at a time, smallest first, so each commit is
reviewable and revertible. Suggested order by test coupling, cheapest first:
transfer shares, fee liquidation, spin-off, merger, stock split, buy, dividend,
sell, then the create-category cluster.

It also touches `app_update.go`: **107 references to the 79 modal fields live
there**, and every one is a compiler-proven rename. That is why this phase comes
before the message move and not after — see phase 4.

The create-category scratch fields are the deliberate last commit, and their end
state is first-class, not an afterthought. Today five fields encode one idea —
"which surface do I return to, and where in it":

```go
createCatDialog       *dialog.Dialog
createCatSource       createCategorySource   // 8-value enum
createCatSplitRow     int                    // -1 sentinel
createCatPaycheckLine *PaycheckLine          // nil sentinel
createCatLoanField    int                    // -1 sentinel
```

Three of the five are sentinel-carrying scratch slots for three *different*
originator shapes. They become one value:

```go
// createCatOrigin records which surface opened the create-category sub-dialog
// and where inside that surface the new category must land. A nil pointer
// means no sub-dialog is in flight, which replaces the three separate
// -1 / nil sentinels.
//
// Go has no sum type, so the invariant is stated rather than enforced:
// `surface` selects which of the three slots is meaningful, and the other two
// are undefined, not zero. Read them only through the switch that dispatches
// on `surface`, and add a test asserting each surface enum reads exactly the
// slot it owns — that test is the sum type.
type createCatOrigin struct {
	surface  createCategorySource
	splitRow int           // valid when surface == createCatSourceSplitDialog
	line     *PaycheckLine // valid when surface == createCatSourcePaycheckWizard
	loanField int          // valid when surface == createCatSourceLoanWizard
}
```

This is the tangle item 4 named first ("category-create routing:
`createCatSource`, split row, paycheck line, loan field"). It is scheduled last
because it touches eight surfaces (16 functions across 8 files, see the note below), not
because it is optional.

#### Built (instalment 1 of 2): the shape, and the nil trap one level down

Six families converted: `closeAcct`, `security`, `price`, `loan`, `importer`,
`linkTransfers`. `App` 160 → 152 fields.

Every surface embeds a shared `modalSurface`, which carries the dialog handle
and with it all of `Modal` **except `IsVisible`**. That omission is the whole
design, and the reason was measured, not assumed:

```
offset-0 embed on nil outer:         PANIC
non-zero-offset embed on nil outer:  PANIC
via interface holding nil *outer:    PANIC
```

A promoted method cannot guard its own outer pointer — Go nil-checks the
selector regardless of the embedded field's offset. §5.0 warned this trap
returns in phase 3, and it is *sharper* here than in phase 1: the registry now
holds surfaces, and `App` builds them lazily, so a nil surface is the common
case rather than the edge one. Each surface therefore declares its own
`IsVisible` with the nil check, and the other methods promote safely because
every walk gates on `IsVisible` first.

Leaving `IsVisible` off the base has a second payoff the design did not
anticipate: **presence becomes a compile error.** A surface that forgets it does
not implement `Modal` and cannot enter the registry. Only the *content* of the
guard needs a test.

**Guard 2's filter was replaced, not patched.** §6.1 predicted phase 3 would
break it and said to update it in the same commit as the first surface struct.
It broke exactly there, and the anti-vacuity check is what reported it rather
than a silent pass. The fix was not to extend the type-name list but to delete
it: the filter is now *"the field's type implements `Modal`"*, which is §6.1's
option 2, needs no maintenance, and followed the six conversions on its own.

**Two new guards, both with self-tests that earned their keep.** The §5.5
service-pointer guard is the important one, because `switch_database_test.go`
provably cannot see the violation — it walks `App`'s top level and does not
recurse. Of the design's two options it takes the second (forbid the field
outright), for the stated reason: it cannot rot into a partially-covering walk.

The nil-safety guard's first draft compared promoted-versus-declared method
pointers, and its self-test showed it reported "correct" for a type with no
`IsVisible` at all. Calling the method on a nil pointer is the honest check and
is simpler. That is the fourth time in phases 0–3 that mutating the code was the
only thing that showed a new test was worthless.

#### Built (instalment 2 of 2): the remaining 17 families, and surfaces became values

All 23 surfaces are now one field each. `App` 152 → 107 fields, against the
"under ~100" criterion; the remainder is services, views, tables and the
per-view scratch that phases 4 and 5 own.

**Surfaces are values, not pointers.** Instalment 1 built `a.loan *loanSurface`
and closed with `a.loan = nil`. Two panics in the original phase 3 branch came
from exactly that shape: a submit path read `a.security.mode` one line after
`a.security = nil`, and an applier dereferenced a nil `a.loan`. A pointer
surface adds a second "closed" state (`a.x == nil`) on top of the one the
dialog already has (`a.x.dlg == nil`), and every reader must guard both. So
every surface is a **value field whose zero value is closed**:

```go
sell sellSurface            // on App
a.sell = sellSurface{}      // close: one assignment resets the whole family
modal: &a.sell,             // registry holds the address, taken once per modals()
```

`IsVisible` keeps its `s != nil &&` clause. It costs nothing on a value and
keeps the §5.0 guard honest for the pointer the registry still hands out. The
six instalment-1 surfaces were converted to the same shape in one commit so
the package has one style, and their fixtures shed their `&`.

**Two surfaces do not embed `modalSurface`.** The split editor is a
`*SplitDialog`, not a `*dialog.Dialog`, so `splitSurface` forwards `IsVisible`
and `Render` to it and keeps the pending transaction and pending scheduled
item beside it. The merger confirmation has no dialog at all; its
`mergerConfirmSurface` is plain state and `mergerConfirmModal` still adapts it
for the registry, as phase 1 left it.

**`createCatOrigin` kept its sentinels.** The design sketched a nil pointer as
"no sub-dialog in flight". The origin is a value inside the value surface, so
the -1 / nil idle values stay, built by one `newCreateCatOrigin()` in `New` and
in the split fixture, and each applier still resets only the slot it owns. The
five scratch fields are gone from `App`; the invariant the design asked for
("read a slot only through the switch on `surface`") is now visible in one
struct instead of spread across five fields and four files.

**The conversion was mechanical.** A throwaway go/ast rewriter did the
selector renames and grouped `App{...}` literals in the tests; the hand edits
per family were the struct declaration, the `App` field, the close helper and
the registry entry. Two things it got wrong are worth recording for phase 4:

- `SchedulePreviewDialog` has its own `splitDialog` field. A name-based
  rewrite turned `p.splitDialog` into `p.split.editor`; the compiler caught it.
  Any later rename of a surface field must check for same-named fields on
  other types first.
- `TestMouseOverride_CallsTheSharedDispatcher` scrapes method bodies by
  finding the next `\n}\n`. A one-line close helper has no such terminator, so
  the scraper swallowed the next method and reported it missing. The helpers
  are three lines for that reason; the scraper should move to go/ast when
  phase 4 touches that test.
### Phase 4 — messages onto the surfaces, off `App`

`app_update.go` is 1,002 lines, 89 case arms, and it reads or writes 94 of the
160 fields. Most arms are one surface's `*DataMsg` or `*SavedMsg` handler poking
that surface's private fields from another file.

**The obvious move is the wrong one.** Moving each arm into its surface's file
as `func (a *App) handleXMsg(...)` is pure motion the compiler proves — and it
takes `*App` from 357 methods to ~418 (61 arms have four or more code lines). It relocates the sprawl instead of removing it. That is file locality,
not a boundary.

Because phase 3 has already run, the bodies have somewhere better to go. Take
the largest arm, `transferDialogDataMsg` at 34 lines (`app_update.go:453`). It
touches four fields of one surface, plus exactly two `App`-owned values —
`a.sidebar.SelectedAccountID()` and `a.txnDialogLastSavedDate`. So:

```go
case transferDialogDataMsg:
	a.transfer.applyData(msg.data, a.sidebar.SelectedAccountID(), a.txnDialogLastSavedDate)
	return a, nil
```

`applyData` is a method on `*transferSurface`. The two `App`-owned inputs pass
in as values, which is also the §5.6 discipline.

Arms that genuinely belong to `App` stay on `App`: anything touching the status
bar, the undo manager, a view reload, more than one surface, or `switchView`.
Do not force those onto a surface struct to make a number look better — record
how many stayed and why.

Exit measure for this phase is the method count, not the line count. The bar is
**bounded growth, not zero growth**: `*App` may gain the pinned arms and nothing
else. If the count lands near 418 rather than 398, the reorder did not do its
job and the phase is not done.

#### Built: the pinned arms cluster, and the line target was the wrong measure

`app_update.go` 1,009 -> 399 lines, 89 arms -> 88. `*App` 400 -> 432 methods
(+32); 19 new methods landed on 16 surface structs. Tests changed: none.

**The `*App` baseline was 400, not 357.** The design wrote its target against
the pre-phase-1 count. Phases 1-3 added the action dispatchers, the close
helpers and the registry glue, so the honest bar for this phase is its own
bound — "the pinned arms and nothing else" — not the absolute 398.

**42 arms were pinned, and they needed only 32 methods.** The design priced
one method per pinned arm. Six clusters of arms turned out to differ only in a
string, so each collapsed to one method:

| Method | Arms | What they shared |
|---|---|---|
| `afterInvestmentSave` | 6 | sticky date, end-of-edit, pending select, note, register reload |
| `afterCorporateActionSaved` | 3 | sticky date, note, `refreshAfterCorporateAction` |
| `afterPriceChange` | 4 | note, history-cache eviction, mode-preserving reload |
| `afterSecurityChange` | 4 | note, securities reload |
| `afterRegisterSave` | 2 | pending select, register + sidebar reload |
| `reloadAfterBulkWrite` | 2 | sidebar + dashboard + open register |

That is the phase's real deletion. The design expected the message bodies to
move; what they mostly did was **merge**. `if !msg.savedDate.IsZero()` was
written out nine times and is now `rememberSavedDate` once;
`if a.investmentRegister != nil && a.investmentRegister.account != nil` was
written out eight times and is now `reloadInvestmentRegisterCmd`.

**19 arms moved onto a surface, against the 20 the design measured.** The
security-bearing investment dialogs (buy, sell, fee-via-liquidation, dividend,
transfer shares) all take one `investmentDialogSeed` — the transaction being
edited, the sticky date, and the one-shot pre-selected security — because all
three belong to `App` and all three travel together. `takeInvestmentDialogSeed`
consumes the pre-select, so no later dialog inherits it; that consume used to
be a bare `a.investmentNewTxnSecurityID = types.NilID` repeated in five arms.

`schedSurface.applyData` is the one surface method that reports back: it
returns whether it built the regular edit form, because only that form can
carry the "Edit as loan ->" button and only `App` can decide on it (the
decision needs `scheduledTxnSvc`). §5.5 forbids the service on the surface, so
the category list arrives as a value from `categoriesOrNil()` instead.

**The `~300` line target was missed, at 399, and the target was wrong.** 88
arms cost 3 lines each at the absolute floor — `case`, one dispatch line, a
blank — which is 264 before the file header, the `errMsg` fallthrough, or a
single comment. The remaining 135 lines are 29 arms that are already one or
two statements against a component (`a.register = msg.data` then
`a.buildRegisterTable()`), and the load-bearing comments on `ToastClearMsg`
and `dashboardLoadedMsg` that explain what those arms deliberately do *not*
do. Nothing was squeezed to approach 300; §4 already said the exit measure is
the method count, and that one is met.

**29 arms stayed inline, and every one is a dispatch already.** Nine are an
assignment plus a table build (`registerLoadedMsg` and its seven siblings,
`reconciliationLoadedMsg`); five already delegated before this phase
(`handleKeyPress`, `handleMouseEvent`, `handleSpinOffPriceLookupResult`,
`handlePriceLookupResult`, `switchDatabase`); the rest are a single
assignment, a single constructor call, or a `tea.Batch` of two or three loads.
Giving any of them a name would be the "pure motion the compiler proves" this
phase exists to avoid.

**One pair of arms merged.** `scheduledSkippedMsg` and `scheduledDeletedMsg`
had byte-identical bodies and are now one `case`. That is the only change to
the arm set; the other 88 dispatch exactly what they dispatched before.

**One behaviour change, found by the PR review, not by the move.** Extracting
`savedNote()` onto the cash-operation and dividend surfaces made two dead
branches look live: `submitCashOperationDialog` and `submitDividendDialog`
both close the dialog *before* the async save, so the saved arm read an
already-zeroed `opType` / `reinvest`. Every deposit, withdrawal, fee and
interest notified "Cash operation transaction saved", and every reinvest
notified "Dividend transaction saved". The old arms read the same zeroed
fields, so this is pre-existing, but the extraction is what made it visible.
The note now travels on the message, captured in submit before the close, and
two tests pin it — both verified to fail against the old reads.

This is the general hazard in a phase that moves `*SavedMsg` bodies onto
surface structs: **a saved arm must not read its own surface**, because every
submit path closes before it saves. The other saved arms take their note from
a literal, so only these two were affected.

**Two name collisions worth recording for phase 5.** `finishReconciliation`
and `cancelReconciliation` were already taken — by the methods that *start*
those operations from a keystroke. The message handlers are
`afterReconciliationFinished` / `afterReconciliationCancelled`. A phase-5
controller extracting a surface will hit the same shape, because the verb pair
"do it" / "the result arrived" is the whole message loop.

### Phase 5 — one pilot controller

Phases 0–4 give every surface one state struct and one registry entry. They do
**not** give it `Open`/`Submit`/`Close`. Those stay `*App` methods, so no surface
could yet leave `package tui`. Phase 5 proves the door is real by walking one
surface through it.

Pick **the transfer dialog**, measured:

| | |
|---|---|
| File | 754 lines, 11 `App` methods |
| `App`-method bodies | **502 lines** — the part that would move |
| Free functions and type declarations | 252 lines — already take data, not `*App`; untouched |
| Services touched | 4 (`accountSvc`, `categorySvc`, `transferSvc`, `undoManager`) |
| `App` state touched that is **not** its own | **5 references total** — `createCatDialog` ×2, `createCatSource` ×1, `currentRegisterAccountID` ×2 |
| `statusbar` / `sidebar` / `currentView` / sticky date | **zero references** |
| Own fields | 4 → 1 |

That last row is why it is the right pilot: every piece of `App` that the
transfer dialog reaches for is either a service or the create-category divert.
There is no hidden coupling to the chrome. All the chrome-touching work lives in
the two message arms in `app_update.go:453-508`, and `transferDialogSavedMsg`
(18 lines) is the part that provably cannot move — which is a useful result to
get from a pilot rather than from an argument.

Two candidates to rule out explicitly, because both look cheap and are not:

- **Create-category.** Its own file holds 2 of the cluster's 22 `*App` methods
  (see the note below); the rest are spread over 9 files, and three of its five
  fields are typed handles into `PaycheckWizard`, `SplitDialog` and the loan
  wizard. Piloting it would mean defining the controller contract for all eight
  originating surfaces *first*. It is the terminal step, not the first one.
- **Paycheck.** 1,886 lines, a hand-rolled field system that re-implements
  `dialog/input.go`, and only 3 `&App{}` literals across its tests. It would
  prove nothing about the common case. (It also carries one misfiled method,
  `relaunchAsPaycheckWizard` at `paycheck_wizard.go:1869`, which is the sole
  source of its coupling to the scheduled dialog's internals — move that first
  and paycheck's real dependency set is 3 services.)

The full ordering, easiest to hardest true controller extraction:
**transfer → paycheck → loan → split → create-category.**

> **Changed 2026-10-24.** Deps now bind the services of the file that is open
> when `Update` makes them, and no command reads `App` while it runs
> (`TestGuard_CommandsTouchNoAppWhileTheyRun`). The use-after-close argument
> below no longer holds: `switchDatabase` keeps the previous handle open for
> one switch, and a closed handle returns an error ("sql: database is
> closed"), not a nil pool. A live dep sent a command made for one file to the
> next file: a write of A went to B, and a load of A showed B's data or B's
> "not found". The result of a load, or of a successful write, of an earlier
> file is dropped (`fileOf`), and each file gets its own undo manager.
> `TestControllerDeps_FollowADatabaseSwitch` is now
> `TestControllerDeps_KeepTheirFileAcrossASwitch`, and
> `TestGuard_ControllerDepsAreLiveIndirections` is
> `TestGuard_ControllerDepsAreFuncs`.

Deps must be a **live indirection**, not captured pointers. `switchDatabase`
re-points 18 service fields at runtime (`file_dialog.go:230-247`) and closes the
previous `*db.DB`, so a surface holding a captured `*transfer.Service` would be
a use-after-close — the exact class commit `6dede4d` fixed, and one the existing
guard would no longer catch (§5.5). Concretely, every dep is a function, never a
pointer:

```go
// Every service is reached through a FUNCTION, never a captured pointer.
// switchDatabase replaces these on the App when the user opens another file;
// a closure re-reads the field at call time, so it is correct by construction
// and switchDatabase needs no new line.
type transferDeps struct {
	accounts   func() *account.Service
	categories func() *category.Service
	transfers  func() *transfer.Service
	undo       func() *undo.Manager
}
```

Keep the existing nil guards: these may legitimately return nil in tests.

**Written this way, item 5 costs the pilot nothing.** When item 5 collapses
`App`'s 17 service fields into one `*app.Services`, each closure changes to read
one field and no signature moves:

```go
transfers: func() *transfer.Service { return a.services.Transfer },
```

That is the whole migration for the pilot, which is the point of choosing
closures over a captured struct.

**The pilot inherits one known bug; do not score it as a regression.**
`undoManager` is assigned once in `NewApp` and `switchDatabase` never re-points
or clears it (§5.5), so the undo stack outlives the database its commands were
built against. A `func() *undo.Manager` dep faithfully reproduces that: it
returns the same manager before and after a file switch, because that is what
`App` holds. Post-switch undo misbehaviour in the pilot is the **pre-existing**
item-5 bug surfacing, not something phase 5 introduced. Say so in the phase 5
commit message so the next person does not bisect to it.

If the pilot lands cleanly, 4c becomes a per-surface decision with a known cost.
If it does not, that is the answer, and it is cheaper to learn on one 753-line
file than on eight.

#### Built: the first phase that shrinks `App`, and the file was not the boundary

`*App` 432 -> **425 methods (-7)**. Eight methods left `App`; one arrived
(`transferDeps`). Every earlier phase in this design added methods; this is the
first that removes them, which is the result the pilot existed to produce.

`transfer_dialog.go` 825 -> 902 lines, of which **+23 are code and +54 are
comment**. The design priced phase 5 at "~0 net" production lines and that was
right about the motion: the growth is the deps type's rationale and the two
guards' preambles. §7 already recorded this from item 3 — a decomposition is
mostly an opportunity to write down why each boundary is a boundary.

**Thirteen methods now hang off `*transferSurface`**, none of which names `App`:
`handleKey`, `open`, `openForEdit`, `applyData`, `close`, `submit`,
`submitEdit`, `categoryFieldIndex`, `beginCreateCategory`,
`parentCategoryNames`, `applyCreatedCategory`, `reshow`, `IsVisible`.

**Six stayed on `App`, and each names something that is not the surface:**

| Method | Why it cannot move |
|---|---|
| `transferDeps` | it *is* the binding — it reads `App`'s service fields |
| `handleTransferDialogKey` | `modalEntry.onKey`'s signature is `func(*App, …)` |
| `transferDialogAction` | same, for `onAction`; 8 lines, one line per arm |
| `openCreateCategorySubDialogForTransfer` | writes `createCat` — a sibling surface |
| `applyCreatedCategoryToTransfer` | closes `createCat` after the surface applies |
| `afterTransferSave` | status bar, sticky date, pending select, `reloadCurrentView` |

The last row is the one the design predicted would not move, and it did not.
The two create-category rows are the divert, and they are the whole of what a
surface cannot own: `AddNew` is the only `DialogAction` arm still on `App`.

**The deps are a call parameter, not a field, and the reason is phase 3's
contract.** The design sketched `transferDeps` as though the surface would hold
one. It cannot: `close()` is `*s = transferSurface{}` because a surface's zero
value is its closed state, so a stored dep would have to survive that reset and
the first `close` that forgot would leave a live-looking surface with nil
services. Passing them in also keeps the §5.3 rule — nothing about the outside
world is cached on a surface — true of deps as well as of styles.

**Two methods the design did not predict, because the pilot's own file was not
the boundary.** The create-category router in `transaction_dialog.go` was
reading `a.transfer.dlg` and `a.transfer.data.categories` from another file —
exactly the reads that a package move would break, and the ones a pilot
measured only by its own file would miss. They are now `reshow()` and
`parentCategoryNames()`. The second returns `(names, ok)` rather than a slice:
`topLevelParentNames` returns nil for "loaded, and no parents", the router falls
back to a live `categorySvc.List()` only for "loaded nothing", and collapsing
the two answers into one nil would have changed behaviour silently.

**Two deletions the design did not price.** `loadEditTransferDialogData` and
`loadEditInvestmentTransferDialogData` were two names for one call, kept
"because the two registers call them by different names"; both callers now say
`openForEdit`. And the two loaders' identical 20-line preamble — accounts,
categories, the parallel ID slice — is `loadTransferAccountsAndCategories` once.

**Four guards, each mutation-verified rather than assumed** — the first three
in `transfer_controller_guard_test.go`, the fourth alongside the phase 3 surface
guards:

1. **No method on `*transferSurface` names `App`.** Parsed with `go/ast`, not
   grepped, so `App` in a comment is not a hit. Walks **every** production file,
   because Go lets a method live in any file of the package. Verified by adding
   `func (s *transferSurface) mutantElsewhere(a *App) {}` to `app_menu.go`.
2. **No production file reads a `transferSurface` field through `App`.** Both
   sides are mechanical: the field set comes from reflection over the struct
   (following the embedded `modalSurface`, so `dlg` counts), the reads come from
   the syntax tree. Verified by adding `_ = a.transfer.dlg` to `app_menu.go`.
   It is what forced `handleKey` onto the surface — `handleTransferDialogKey`
   still read `a.transfer.dlg` for its nil check.
3. **Every dep is a func, and `App.transferDeps` populates all of them.** Plus
   `TestTransferDeps_FollowADatabaseSwitch` (since the paycheck controller, the
   table-driven `TestControllerDeps_FollowADatabaseSwitch`), which takes a deps struct, re-points
   all four fields the closures read, and asserts the deps see the new ones.
   That one is the behaviour; the guard is the shape. Note that `switchDatabase`
   re-points the three services and **not** `undoManager`, so the test proves
   the closure re-reads its field — it does not claim undo follows a file switch.
   (Since 2026-10-24 the test is `TestControllerDeps_KeepTheirFileAcrossASwitch`
   and asserts the opposite: see the note in the deps section above.)
4. **No surface struct holds a dependency bag.** `close()` is
   `*s = surface{}` for every surface, so a stored deps struct would be zeroed
   and the next call through it would panic on a nil func. The rule is narrow by
   necessity: `confirmSurface.action` is a single func field and is legitimate
   per-open state that `close()` *should* clear, so the predicate rejects only a
   struct whose **every** field is a func. Verified by adding
   `deps transferDeps` to `transferSurface`.

Test files are outside guard 2 deliberately, and saying so is the honest
measure: §3 counts 2,084 `app.<unexported>` references across the 66 test files
as the reason a package split is expensive, and phase 5 does not change that
number. The production code no longer reaches in. The tests still do.

**The PR review found no bugs and four places where a guard or a comment
claimed more than it enforced.** That is the failure mode worth recording,
because it is the one a green suite hides: guard 1 parsed a single file while
advertising a package-wide rule; nothing stopped a later surface from storing
its deps, which is the exact trap the `transferDeps` comment describes; and the
`(names, ok)` split in `parentCategoryNames` was load-bearing with no test on
either arm — collapsing it compiled, passed every guard, and would have started
offering the create-category combo parents the open dialog does not know about.
Three tests now pin that split, one of them at the signature so the collapse is
a compile error. The lesson generalises to the surfaces after this one: **a
guard that names an invariant it only partly checks is worse than no guard**,
because the next reader trusts it.

**What the pilot does not prove.** `transferSurface` still names `errMsg`,
`parseAmountInput`, `parseDateInput`, `buildCategoryOptions`,
`topLevelParentNames`, `openingDateFieldError` and `buildAccountOptions`, all
declared in `package tui`. The `*App` boundary is closed; the **package**
boundary is not, and §3's six costs are unchanged. Do not read "the transfer
surface owns its behaviour" as "the transfer surface can move to
`internal/tui/transfer`".

**The inherited undo/database mismatch is present and is not a regression.**
`undoManager` is assigned once in `NewApp` and `switchDatabase` never re-points
it, so the undo stack outlives the database its commands were built against.
`deps.undo` reproduces that faithfully, because it returns what `App` holds.
Post-switch undo misbehaviour in the transfer dialog bisects to `NewApp`, not to
this phase. It belongs with review item 5 (§8).

**The pilot landed cleanly, so 4c is a per-surface decision with a known cost.**
The next surface is paycheck, per §4's ordering, and its price is now
legible: one deps struct, one guard pair, and a count of the methods that touch
the chrome. Create-category stays last — it is the surface every other one
diverts into, and the two methods this phase added to reach it are a preview of
what defining its contract will cost.

#### Built (second surface, 2026-09-13): paycheck, and the guards became a table

`*App` 425 -> **423 methods (-2)**. Three left (`loadPaycheckWizardData`,
`closePaycheckWizard`, `submitPaycheckWizard`), one arrived (`paycheckDeps`).
**Twelve methods hang off `*paycheckSurface`**, none of which names `App`:
`IsVisible`, `Render`, `open`, `applyData`, `openFromSchedule`, `handleKey`,
`handleMouse`, `close`, `submit`, `beginCreateCategory`, `applyCreatedCategory`,
`reshow`. Five stayed on `App`, for the pilot's reasons: `paycheckDeps` is the
binding; `handlePaycheckWizardKey` and `paycheckWizardAction` have the
registry's `func(*App, …)` signature; the two create-category methods write
`createCat`, a sibling surface. Nothing paycheck-specific touches the chrome:
the save emits `scheduledDialogSavedMsg`, whose arm already belonged to App.

**The wizard became a surface struct.** `App.paycheckWizard *PaycheckWizard`
was the last bare pointer in the registry; it is now `paycheck paycheckSurface`,
a value whose zero state is closed, like every phase 3 surface. It does not
embed `modalSurface`, because the wizard is its own widget with its own `Render`
and style-dependent hit-testing. That exposed a gap in the phase 3 guards:
`surfaceStructTypes` found surfaces by "embeds `modalSurface`", so `splitSurface`
had been invisible to the nil-safety and stored-deps guards since phase 3. The
finder is now "a struct on `App` whose pointer implements `Modal`", and the
self-test names both previously unseen surfaces.

**The guard pair generalised.** `transfer_controller_guard_test.go` became
`controller_guard_test.go`, a table with one row per controller surface. The
three structural guards and the database-switch behaviour test run over the
table. Two additions keep the table from becoming a fifth list:
`TestGuard_ControllerTableMatchesApp` fails when a `<name>Deps` struct exists
with no row, so a third surface cannot skip the guards; and each row carries an
explicit probe per dep, because `reflect` cannot call an unexported func field,
with the test refusing a probe count that differs from the struct's field count.
All six guards were mutation-verified: a surface method taking `*App` in another
file, a production read of `a.paycheck.wizard`, a `deps` field on the surface, a
captured service pointer in the binding, a deps struct with no table row, and an
`IsVisible` without its nil check each fail exactly one named test.

**Test churn was 28 lines in five files**, all `app.paycheckWizard` ->
`app.paycheck.wizard` plus four `submitPaycheckWizard()` calls that now go
through `paycheckWizardAction(dialog.DialogActionSubmit)`, the same path the
registry uses. No test assertion changed.

~~**Next: loan**, per §4's ordering.~~ **Split went before loan, on measurement**:
seven `*App` methods touching only the undo manager and the divert, against
loan's seventeen touching the scheduled dialog and the status bar. §4's order
was an estimate; the two later surfaces were measured before choosing.

#### Built (third surface, 2026-09-13): split, and the first save a parent keeps

`*App` 423 -> **422 methods (-1)**. Two left (`closeSplitDialog`,
`submitSplitDialog`), one arrived (`splitDeps`). **Thirteen methods hang off
`*splitSurface`**, none naming `App`: `IsVisible`, `Render`, `openForTransaction`,
`openForSchedule`, `editsSchedule`, `handleKey`, `handleMouse`, `close`,
`submit`, `scheduledSplits`, `beginCreateCategory`, `applyCreatedCategory`,
`reshow`. Six stayed on `App`: the binding, the three registry dispatchers
(key, action, mouse — the mouse one now only supplies styles and screen size;
the coordinate transform moved onto the surface), and the two create-category
methods.

**Two parents open this surface, and one of them keeps its save.** The
transaction dialog and the scheduled dialog both used to build the editor by
hand, in two near-identical blocks that set `a.split.editor` and one of two
pending fields. Both now call an `openFor*` method with a `splitOpen` value —
the amount, the pickers, the transfer targets, and the seed rows when editing
— so the two openers cannot drift. The scheduled save stays where it was:
`submitScheduledSplitDialog` is the scheduled dialog's method, because it may
show a demotion confirm before saving and then saves a *schedule*. It used to
read three split fields directly; it now calls `scheduledSplits`, which
validates and hands back the pending schedule and the built rows. (Since MED-24
it does not close the surface: the editor stays open until its save has a
result.) `splitDialogAction`'s Submit arm therefore has two branches, and the
scheduled one stays on `App` for the same reason AddNew does: it is another
surface's work.

**Guards: one table row, four mutations.** Adding the row was the whole cost on
the test side. Verified: a production read of `a.split.editor`, a split method
taking `*App`, a captured pointer in `splitDeps`, and deleting the row itself
each fail exactly one named test. The last is the new guard from the paycheck
round doing its job on the first surface after it.

**Test churn: zero lines.** Tests reach `app.split.editor` directly (allowed;
tests are outside the reach guard) and call `handleSplitDialogKey`,
`submitScheduledSplitDialog` and `openCreateCategorySubDialogFromSplit`, all of
which stayed on `App`.

#### Built (fourth surface, 2026-09-13): loan, and what a coupled surface leaves behind

`*App` 422 -> **415 methods (-7)**, the largest drop of the four. Eight left
(`loadLoanWizardData`, `loadLoanWizardEditData`, `closeLoanWizard`,
`submitLoanWizard`, `submitNewLoanWizard`, `submitEditLoanWizard`,
`refreshLoanWizardDerived`, `updateLoanPaymentPrefill`), one arrived
(`loanDeps`). **Fourteen methods hang off `*loanSurface`**, none naming `App`:
`IsVisible`, `applyData`, `open`, `openForEdit`, `handleKey`, `close`, `submit`,
`submitNew`, `submitEdit`, `refreshDerived`, `updatePaymentPrefill`,
`beginCreateCategory`, `applyCreatedCategory`, `reshow`. The two save paths
moved whole, closures included; the only edit inside them is that the
services are read through the deps at the top of the goroutine, where the
`a.services.X` reads were.

**What stayed, measured.** The prediction was that loan would leave more on
`App` than any surface so far, and it did — but not in the loan files:

| Stayed on `App` | Where | Why |
|---|---|---|
| `loanDeps` | `loan_wizard_app.go` | the binding |
| `handleLoanWizardKey`, `loanWizardAction` | `loan_wizard_app.go` | registry signatures |
| `openCreateCategorySubDialogFromLoan`, `applyCreatedCategoryToLoan` | `loan_wizard_app.go` | write `createCat` |
| `afterLoanWizardSave` | `loan_wizard_submit.go` | toast and four view reloads |
| `scheduleWantsLoanEdit`, `maybeAddEditAsLoanButton`, `relaunchScheduledAlternate`, `relaunchAsLoanWizard` | **`scheduled_dialog_app.go`** | read and write `a.sched` |

The last row is the nine scheduled-dialog reads the earlier note counted.
They were never the loan surface's coupling — they are the scheduled dialog's
Edit-as-loan affordance, which happened to live in the loan file. Moved beside
`relaunchAsPaycheckWizard`, which the 4d split had already moved for the same
reason, they leave **no `loan_wizard*.go` file reading `a.sched`**, and the
only chrome the loan surface touches is `afterLoanWizardSave`, which the
transfer pilot had already shown is the shape of what cannot move.

**Guards: one row, four mutations.** A production read of `a.loan.state`, a
loan method taking `*App`, a captured pointer in `loanDeps`, and deleting the
row each fail exactly one named test.

**Test churn: 12 lines in two files.** Eight `refreshLoanWizardDerived()` calls
became `loan.refreshDerived()`, two `submitLoanWizard()` calls now go through
`loanWizardAction(dialog.DialogActionSubmit)`, and the nil-surface submit table
calls the three surface methods with the App's deps. No assertion changed.

#### Built (fifth and last surface, 2026-09-13): create-category, and what "terminal" meant

`*App` 415 -> **416 methods (+1)**. Nothing left; `createCatParentsFor` arrived.
That is the honest measure of the terminal step, and it is the right one: this
surface's `App` methods are the router, and the router coordinates eight
sibling surfaces and a service, so none of it could ever move. What the step
closes is the **reach**. Before it, eight production files wrote
`a.createCat.dlg` and `a.createCat.origin.*` directly — 30-odd sites. After it,
none does; the guard that forbids reading a controller surface's fields
through `App` now runs over `createCat` and passes.

**Seven methods on `*createCatSurface`**, none naming `App`: `IsVisible`,
`open`, `source`, `openedFrom`, `handleKey`, `submit`, `close`. `open` takes the
origin, the seed text, the parent list and the default type and builds the
dialog; every opener became one call to it. `close` resets to the **idle**
origin rather than the bare zero value, because the positional handles use -1
for "none" and 0 would name a real row or field. It is the one surface whose
closed state is not its zero value, and the comment on `close` says why.

**What stayed on `App`, and why each is App's:**

| Method | Why |
|---|---|
| `handleCreateCatDialogKey`, `createCatDialogAction` | registry signatures |
| `submitCreateCatDialog` | hands `submit` the parent list, which comes from a sibling |
| `cancelCreateCatDialog` | re-shows one of eight sibling surfaces |
| `applyCreatedCategory` (the router) | persists through a service, then dispatches to one of eight sibling appliers |
| `persistCategory` | a service operation |
| `parentsForCreateCatDialog`, `createCatParentsFor` | read `txn.data`, the transfer surface, or a service |

`createCatParentsFor(src)` exists because the openers used to write the source
field *first* so that the no-arg lookup could read it back; with the field
private, the opener names the source and gets the list before it opens. The
no-arg form stays for the submit path and for the two tests that call it.

**No deps struct, and the guard table had to learn that.** The sub-dialog
emits a message and touches no service, so a `createCatDeps` would have been
an empty ritual. The row has nil deps; the two deps guards skip it and the two
state guards run. That exposed a gap in `TestGuard_ControllerTableMatchesApp`:
its only detector for an unlisted surface was "a `<name>Deps` struct exists",
which a deps-free surface never trips. It now has a second detector — a
`func (s *T) close()` declaration — and exactly the five controller surfaces
declare one. Deleting the `createCat` row fails the guard by that route.

**Test churn: zero lines.** Tests reach `createCat.dlg` and `createCat.origin`
directly (allowed), and every App method they call stayed.

**4c is complete for the five surfaces §4 ordered.** Transfer, paycheck, split,
loan and create-category own open, submit and close; `*App` went 425 -> 416
across the five, against the ~270 that §1 priced for a *full* 4c over all 357
original methods. The remaining modal surfaces (transaction, scheduled,
scheduled-transfer, schedule-preview, account, security, price, import,
link-transfers, and the investment dialogs) have not been through the motion.
Each is now a per-surface decision with a known cost — one deps struct, one
table row, and a count of what touches the chrome — and the table's two
detectors mean none can be half-done silently.

### Note — the create-category divert is the most coupled surface, not the least

**As measured when this design was written (2026-08-08).** It is kept because
it is why create-category was ordered last, and because the Built note above
is the record of how the numbers changed. Its small own-file footprint was
misleading:

| File | Openers + appliers |
|---|---|
| `transfer_dialog.go` | 2 |
| `scheduled_dialog.go` | 2 |
| `scheduled_transfer_dialog.go` | 2 |
| `scheduled_preview_dialog.go` | 2 |
| `split_dialog.go` | 2 |
| `paycheck_wizard.go` | 2 |
| `loan_wizard.go` | 2 |
| `transaction_dialog.go` | 1 (+ the router) |

**16 functions across 8 files**, plus the 8-arm router. Counting the router
and its helpers, the whole cluster was **22 `*App` methods across 9 files**.
Two details made it worse than the file layout suggested:

- **The router did not live in its own file.** The key handler, cancel,
  submit and the parent lookup were in `transaction_dialog.go`, so the
  create-category file held 2 of the cluster's 22 methods. *Fixed in the 4d
  pull request (#32): all five router methods are in
  `create_category_dialog.go`.*
- **Three of its five fields were typed handles into other surfaces' guts.**
  A `*PaycheckLine`, a split-editor row index, and a loan-wizard field index.
  *Still true by design, and now the contract's shape: they are
  `createCatOrigin.line`, `.splitRow` and `.loanField`, set by the originating
  surface's opener through `open` and handed back to its applier through
  `openedFrom`. The surface reaches inside no one; each originator reaches into
  its own state with the handle it recorded.*

Anything that touches this touches every transaction-entry surface at once.
That is why it was last in phase 3, never the pilot, and the fifth of five in
4c — and why, when its turn came, nothing was left to move but the reach.

### Note — surface **file** size is 4d, and it is the cheap one

Nothing in phases 0–5 makes `paycheck_wizard.go` smaller. Saying so plainly
matters, because item 4 named that file first and a reader will check.

The reason is measurable. These files are god files in the half that has nothing
to do with `App`:

| File | Lines | Funcs | On `*App` | On the type / free |
|---|---|---|---|---|
| `paycheck_wizard.go` | 1,886 | 77 | 7 | **70** |
| `loan_wizard.go` | 1,288 | 31 | 15 | 16 |
| `split_dialog.go` | 1,172 | 38 | 5 | **33** |
| `scheduled_preview_dialog.go` | 1,150 | 27 | 11 | 16 |

A complete 4c extraction of `paycheck_wizard.go` moves its `App` region (line
1,463 onward, ~424 lines) and leaves **1,462 lines**. Still a god file.

The fix for that is a **file split** — the same compiler-proven motion item 3
used in its phases 1b and 2, where `transaction` and `corporate_action` went
from 2 files to 12 with byte-identical bodies. `paycheck_wizard.go` already
clusters cleanly for it:

| Cluster | Lines | Funcs |
|---|---|---|
| declarations + misc | 405 | 26 |
| render | 389 | 6 |
| model / rows | 297 | 21 |
| input / focus | 289 | 12 |
| `App` glue | 270 | 7 |
| build / derive | 112 | 5 |

Five or six files of 270–405 lines. No design risk, no test churn, no dependency
on 4a or 4c. **4d could ship before this design does.** It is listed as a
non-goal here only to keep one change reviewable — not because it is hard.

#### Built (paycheck only): six files, 92 declarations moved verbatim

`paycheck_wizard.go` 1,996 -> **373 lines**, in six files:

| File | Lines | Holds |
|---|---|---|
| `paycheck_wizard.go` | 373 | wizard and section types, frequency table, constructor, accessors |
| `paycheck_wizard_rows.go` | 233 | `PaycheckLine`; add and remove rows |
| `paycheck_wizard_schedule.go` | 311 | `BuildSplits`, `computeTotal`, `looksLikePaycheck`, `NewPaycheckWizardFromSchedule` |
| `paycheck_wizard_focus.go` | 350 | focus model, `HandleKey`, `HandleMouse` |
| `paycheck_wizard_render.go` | 410 | `Render` and its pieces |
| `paycheck_wizard_app.go` | 342 | the 7 `*App` methods and the data message |

The clusters match the table above to within a few lines; the row model and the
schedule mapping were split apart where the table had them under "declarations"
and "build / derive". `relaunchAsPaycheckWizard` — the misfiled method the phase
5 section names as paycheck's only coupling to the scheduled dialog's internals —
went to `scheduled_dialog.go`, so no `paycheck_wizard*.go` file now reads
`a.sched`. That is the "move that first" step 4c on paycheck was told to take.

Verified by a throwaway `go/ast` comparer: every one of the 92 top-level
declarations, doc comment included, is byte-identical to the original; none is
missing or duplicated. No field renamed, no signature changed, no test edited.
The only text that is not a verbatim move is one file-scope comment per new
file and the two section banners that would have repeated it.

#### Built (the rest): four more files split, and the router moved

The same motion, the same day, by a small `go/ast` tool that moves
declarations by name rather than by line range and reports any comment it
would orphan (it reported none). One commit per file:

| File | Before | After (main file + siblings) |
|---|---|---|
| `loan_wizard.go` | 1,346 | 456 + `_derive` 135, `_submit` 480, `_app` 316 |
| `split_dialog.go` | 1,241 | 371 + `_rows` 159, `_input` 313, `_render` 189, `_app` 251 |
| `scheduled_dialog.go` | 1,194 | 315 + `_build` 177, `_submit` 425, `_app` 316 |
| `scheduled_preview_dialog.go` | 1,189 | 301 + `_build` 228, `_submit` 279, `_app` 423 |

172 declarations verified byte-identical across the four; no signature, field
or test changed. Every `*App` method of each surface now sits in its `_app.go`
or `_submit.go` file, with one deliberate exception: `refreshLoanWizardDerived`
and `updateLoanPaymentPrefill` are in `loan_wizard_derive.go`, beside the free
functions they call, because they recompute derived state rather than glue the
wizard to `App`. A 4c pass on loan must read all three files, not two.

**The create-category router moved too.** `handleCreateCatDialogKey`,
`createCatDialogAction`, `cancelCreateCatDialog`, `submitCreateCatDialog` and
`parentsForCreateCatDialog` left `transaction_dialog.go` (750 lines now) for
`create_category_dialog.go` (448). That is the "free, compiler-proven first
step" the note above asked for, and the file that was misleading by an order of
magnitude now holds the router it was named for.

**Item 4's line table is closed for surface files.** The only production files
in `internal/tui` over 1,000 lines are `price_view.go` (1,231) and
`investment_register_view.go` (1,055) — the two 4b files, where 40 of 46 and
21 of 28 functions are `*App` methods. A split would only spread `App` glue
across files; that is the view-layer design §8 defers to.

---

## 5. Risks the phases must handle

Each of these is a real property of the current code, verified. None is a reason
not to proceed; each is a reason a specific phase needs a specific test.

### 5.0 The typed-nil trap — the crash phase 1 would introduce

This is the sharpest hazard in the design, and it is one the current code is
accidentally immune to.

A nil `*dialog.Dialog` stored in a `Modal` interface value is **not a nil
interface**. Calling through it dereferences the nil receiver. Three of the four
`IsVisible` implementations do exactly that:

| Type | `IsVisible` body | Nil-safe? |
|---|---|---|
| `*dialog.Dialog` (`dialog/dialog.go:90`) | `return d.visible` | **No** |
| `*SplitDialog` (`split_dialog.go:207`) | `return sd.visible` | **No** |
| `*SchedulePreviewDialog` (`:457`) | `return p.headerDialog != nil && …` | **No** (nil `p`) |
| `*PaycheckWizard` (`:437`) | `return w != nil && w.visible` | **Yes** |

Today the **31 hand-written `X != nil && X.IsVisible()` gates are the nil
guard.** A registry deletes all of them. And `NewApp` initializes only 29 of
`App`'s 160 fields — every modal handle starts nil — so a naive registry would
panic on the first keypress after start-up, before the user has opened anything.

Verified empirically, not reasoned about. A scratch test stored a nil
`*SplitDialog` in an interface:

```
interface holding a nil *SplitDialog is NOT nil, as expected
PANIC as predicted: runtime error: invalid memory address or nil pointer dereference
PaycheckWizard.IsVisible survives a nil receiver
```

Two fixes, and phase 1 must pick one **in writing**:

1. `modals()` skips entries whose handle is nil — the nil check moves from 31
   sites to one; or
2. every `Modal` implementation is made nil-safe, as `PaycheckWizard` already
   is (`w != nil && w.visible`).

Option 2 is preferable: it makes the interface safe by construction rather than
relying on one correct call site, and it is a three-line change to three types
that phase 1 is already editing.

Either way phase 1 owes the guard: **`modals()` must be walkable on a zero
`App`.** That test is ~15 lines and it protects against a crash, not a style
violation, which makes it the highest-value test in §6.1.

**The rule outlives phase 1, and phase 3 is where it is most likely to be
forgotten.** After phase 3 the registry holds `*sellSurface`, `*transferSurface`
and friends, not bare `*dialog.Dialog`. That reintroduces the trap in two new
shapes:

- a **nil `*sellSurface`** stored in a `Modal` interface, and
- a **non-nil surface whose inner `*dialog.Dialog` is nil** — the common case,
  since a surface struct will exist before its dialog is built.

So the nil-safety obligation applies to every surface struct's `IsVisible`,
`HandleKey`, `HandleMouse` and `Render`, not only to the three pre-registry
types. The idiom is `PaycheckWizard`'s:

```go
func (s *sellSurface) IsVisible() bool { return s != nil && s.dlg.IsVisible() }
```

— which needs `*dialog.Dialog.IsVisible` to be nil-safe too, i.e. option 2 taken
at the `dialog` package level. Phase 3's exit criteria carry this; guard 1 is
re-run against the post-phase-3 registry, not retired after phase 1.

### 5.1 Rendering writes state that mouse hit-testing reads

`overlayDialog` calls `d.SetMaxHeight(a.dialogMaxHeight())` as a side effect of
painting (`app_view.go:246`). `HandleMouse` then computes geometry through
`DialogBounds` → `RenderedHeight()`, which reads that same `maxHeight`
(`dialog/mouse.go:275`, `dialog/render.go:893`).

So a tall dialog's click coordinates are correct **only because** the paint pass
ran first. Phase 1 must keep the write in the paint walk; phase 2 must not
assume `HandleMouse` is independent of it. A regression here misplaces clicks in
a Sell dialog with many lots, and no test would catch it today.

### 5.2 Saved messages arrive after the dialog is gone

Every submit closes its dialog **synchronously**, then returns the async
command. `submitStockSplitDialog` calls `closeStockSplitDialog()`
(`corporate_action_split_dialog.go:274`), which nils three fields, and only then
returns the goroutine that emits `stockSplitDialogSavedMsg`
(`app_update.go:328`). Sixteen arms share this shape.

Therefore: **the registry must not route messages.** "Send the message to the
active modal" would silently drop every saved message, because by then there is
no active modal. Message handling stays a switch on `App`. §2.3 states this as a
property of the design, not an omission.

### 5.3 Styles is a value, mutated in place

`styles widget.Styles` (`app.go:109`) is mutated through pointer-receiver
methods on the addressable field: `a.styles.Resize` on every `WindowSizeMsg`
(`app_update.go:21`) and `a.styles.ApplyTheme` on theme load (`app.go:503`,
`app_theme.go:49`). Passing styles per call is what keeps this correct. Do not
cache styles in a surface struct in phase 3.

Related: `widget/styles.go:45-122` declares ~22 package-level mutable colour
vars that `ApplyTheme` reassigns. `internal/tui/test_helpers_test.go` exists
only to undo that leak between tests. There are zero `t.Parallel()` calls in
the TUI tree. Keep it that way.

### 5.4 `showConfirmDialog` carries a continuation

`confirmAction func() tea.Msg` (`app.go:405`) holds a closure over `*App` and
its services, from nine call sites. It is the destructive-action gate for void,
delete, restore-from-backup, corporate-action reversal, security delete, price
delete and the loan-demotion warning.

It is also the only existing example of the shape a decomposed TUI wants: a
surface *asks* for something and `App` executes it. Treat it as the seed to
generalize, not as an obstacle. It stays as-is through phase 4; phase 5's pilot is where the shape gets
generalized, if it does.

### 5.5 `switchDatabase` re-points services; nothing else is notified

> **Changed 2026-10-24.** `switchDatabase` also closes every modal of the file
> that it leaves. A File > Open runs as a command, so a dialog that the user
> opened while it ran stayed open on the new file: its Save read view data that
> the switch cleared (Add Price crashed on a nil pointer), or acted on the new
> file with the IDs of the old one. Each `modalEntry` declares `close`; only
> Help and About have none, and they stay open. `TestEveryModalOfAFileHasAClose`
> fails for a new surface that declares no `close`, and
> `TestASwitchClosesEveryDialogOfTheOldFile` opens each surface and checks that
> the switch leaves none of its state.

`file_dialog.go:230-247` reassigns 18 service and repository fields when the
user opens another file, and `backup_dialog.go:126-140` reaches
`switchDatabase` by a second route after a restore. The previous `*db.DB` is
kept as `prevDB` and closed on the next switch (`file_dialog.go:222`).

Commit `6dede4d` ("re-point every service when a file is opened") fixed exactly
this class of bug. A surface struct that captures service pointers at open time
would reintroduce it, and the stale pointer would be a use-after-close, not just
stale data. **Phase 3 surface structs must not hold services.** They hold form
state. `App` keeps the services and passes them in at call time.

**And the existing regression test will not tell you if you get this wrong.**
`6dede4d` shipped a structural guard, `internal/tui/switch_database_test.go`,
which reflects over `app.Services` to learn the service pointer types and then
walks `App` looking for stale ones. It walks `appT.NumField()` — **`App`'s
top-level fields only.** It does not recurse into struct-typed fields. So the
moment phase 3 moves a service pointer inside `sellSurface`, that pointer
silently leaves the guard's coverage and the test still passes.

The guard has an anti-vacuity check (`t.Fatal` if it matched zero fields), which
is good, but that only proves *some* fields matched — not that the ones you just
moved are still among them. So phase 3 owes one of two things, and must say
which it chose:

1. Extend the guard to recurse one level into struct-typed `App` fields; or
2. Add a guard asserting **no surface struct has a service-typed field at all**,
   which is the stronger rule and matches the exit criterion above.

Option 2 is preferable: it is the invariant this design actually wants, and it
cannot rot into a partially-covering walk.

`undoManager` is a related hazard: it is assigned once in `NewApp` (`app.go:454`)
and `switchDatabase` never re-points or clears it, so the undo stack outlives
the database its commands were built against. That is a pre-existing bug, out of
scope here, and it belongs with review item 5 (§8).

### 5.6 Command closures read mutable `App` state on another goroutine

`loadSellDialogData` returns a closure that reads `a.investmentEditTxnID` and
`a.investmentRegister.account` (`investment_sell_dialog.go:146, 137`) while
`Update` writes `a.investmentEditTxnID` on the bubbletea goroutine
(`app_update.go:158, 188, 217, 250, 270, 311, 495`). The same file already shows
the correct pattern 200 lines later — `editTxnID := a.investmentEditTxnID`
captured synchronously at `:355`.

64 `return func() tea.Msg` closures capture `a`. This refactor does not create
the race and does not have to fix it, but phase 4 should not make it harder to
see. Where a phase touches one of these closures, capture the values
synchronously.

### 5.7 Nothing detects a visual regression

There are no golden or snapshot files anywhere under `internal/tui` — the only
`testdata` directory is `theme/testdata`. Render coverage is substring
assertions against unexported `render*` methods. A pure code-motion refactor can
break spacing, centring, scrollbars or z-order with a fully green
`go test ./...`.

The repository's answer to this is a manual visual smoke check as a first-class
milestone: `MS-014`, `MS-023`, `MS-030` and `PW2-010` are the only unchecked
items in the whole `specs/` tree. Schedule one per phase, and make it a named
checklist rather than "look at it", because a vague smoke step is one nobody
can fail:

| Phase | Smoke checklist |
|---|---|
| 0 | File → Import runs end to end; Transactions → Link Transfers previews and confirms |
| 1 | Create-category opens from each of its 8 originators and returns to the right field; confirm-over-scheduled stacks correctly; help overlay still paints on top |
| 2 | Click Cancel and press Esc on the same dialog and compare the resulting state; click a row in a Sell dialog with enough lots to scroll (the §5.1 hit-test path) |
| 3 | Every dialog still opens, saves and cancels after its fields move into a struct |
| 4 | Every `*SavedMsg` still produces its status-bar notification and view reload |
| 5 | The transfer dialog: new, edit, cancel, undo; then File → Open another file and repeat |

### 5.8 The transfer arch guard scans `internal/tui`

`internal/transfer/arch_test.go:41-68` walks every non-test `.go` file under
`internal/` and `cmd/`, skipping only `internal/transfer/**` and
`internal/scheduled/transfer_port.go`. It fails on any line matching a regex of
banned method names, including `CreateTransfer`, `UpdateTransfer`,
`DeleteTransfer` and `TransferPair`.

A transfer surface struct with a natural method name fails that guard, and the
failure reads as unrelated. Name around it.

---

## 6. Exit criteria

Per phase, checkable:

| Phase | Exit criteria |
|---|---|
| 0 | Both dialogs render in a test; **manual smoke of File → Import and Transactions → Link Transfers end to end**; the four `NewServices`-in-a-goroutine sites filed against item 6; a recorded decision for `corporateActionDetail`; every modal name appears in all four lists |
| 1 | `Modal` declared and the §5.0 nil decision recorded; `handleKeyPress` and `renderLayout` contain no per-dialog `if` — **the mouse cascade is untouched until phase 2**; the §1.5 co-occurrence tests pass; §6.1 guards 1–3 land with this phase; smoke checklist |
| 2 | `handleDialogMouse` contains no per-dialog `if`; every mouse Cancel routes through the same `onCancel` as Esc; the pre-audited test assertions updated deliberately; visual smoke check |
| 3 | **Met at 107 fields**: `App` under ~100 fields; each surface's state is one field; **no surface struct holds a service pointer** (§5.5); every surface struct is nil-safe and guard 1 is re-run against the new registry (§5.0); guard 2's filter updated in the same commit as the first surface struct (§6.1); `createCatOrigin` replaces the five scratch fields |
| 4 | **Met on the method measure, missed on lines**: `app_update.go` 1,009 -> 399, not under ~300 (the floor is ~264 for 88 arms — see the phase 4 notes); `*App` +32 for 42 pinned arms, against a bound of ≤ 41; the 29 arms that stayed are listed with their reason |
| 5 | **Met, and `*App` fell for the first time**: 432 -> 425 methods; the transfer surface owns `open`/`submit`/`close` and 10 more; the dispatcher is 8 lines; `App` supplies the services, the on-screen register account and the create-category divert — the last of those is the one arm a surface cannot own; the deps are closures, pinned by a guard and by a switch test; the inherited undo/DB mismatch is recorded below |

**What these criteria deliberately do not claim.** No phase reduces
`paycheck_wizard.go`, `loan_wizard.go`, `split_dialog.go` or
`scheduled_preview_dialog.go` below 1,000 lines. Those counts are unchanged at
the end of phase 5, and the note at the end of §4 explains why: they are 4d, they are cheap, and they
are independent. A closeout that quietly implied otherwise would be the kind of
thing item 3's §11.1 refused to do when it named `backfill.go` at 562 lines
rather than redefining its own ceiling.

### 6.1 Guards against a fifth list

The failure mode this design most needs to prevent is its own regression: a
future dialog added to `modals()` *and* to a new bespoke `if` somewhere.
`go test -p 8 ./...` is the entire gate — `.golangci.yml` is 18 lines of
`errcheck` exclusions, the `Makefile` has no lint target, and `.github/` holds
only `dependabot.yml`. So the guard has to be a test.

The in-repo pattern is `internal/transfer/arch_test.go`, including its
convention of a self-test that proves the guard fires. Three guards are worth
writing, in this order:

**Guard 1 — `modals()` survives a zero `App` (~15 lines).** Write this first.
It protects against the §5.0 crash, not a style rule, and it is the cheapest
test in the set. Construct an `App` with no dialogs built and walk the registry
calling `IsVisible` on every entry. A panic fails the test with a message
naming the two acceptable fixes.

**Guard 2 — every modal field is in the registry, exactly once.** This is the
one that would have caught §1.3. It must not be written against a
hand-maintained list of expected names; that is a fifth list. Build both sides
mechanically:

- The **must-be-registered** set from `reflect.TypeFor[App]()`, filtering fields
  whose type is `*dialog.Dialog` or one of the bespoke surface types. Reflection
  over a struct's unexported field *names and types* is fine from inside the
  package — the restriction is on `Set` and `Interface()`, which panic even
  in-package, so do not try to populate `App` reflectively and compare pointer
  identity.
- The **is-registered** set by parsing `modals()` with `go/ast`.

There are **26 `*dialog.Dialog` fields on `App`, all of them modal**, so the
type filter needs no exception list.

**Guard 2's filter must change in the same commit as the first surface struct.**
Written for phase 1, the must-register set is "fields of type `*dialog.Dialog`
or one of the bespoke types". After phase 3 those fields are gone — they live
inside `*sellSurface` and friends — so a filter frozen at the phase-1 shape
matches nothing and passes vacuously on day one of phase 3. Two ways out:

1. Land guard 2 only after phase 3, keyed to the final shape; or
2. Land it in phase 1 keyed to "fields whose type implements `Modal`", and
   update the filter in the same commit that introduces the first surface
   struct.

Option 2 is better — the guard earns its keep during phases 1–2, which is when
the four lists are being merged — but it only works if the anti-vacuity check
is real: **fail the test when the filter matches zero fields**, exactly as
`switch_database_test.go` already does (`t.Fatal` on an empty set). Without
that, the filter's own obsolescence is invisible.

**Guard 3 — the self-tests.** The precedent teaches a sharper lesson than "write
a self-test". `internal/transfer/arch_test.go:187` proves a *copy* of the guard
fires, and that copy has drifted: it exercises 9 of the 15 banned names. So
factor each guard into a **pure function over source text**, with the file walk
as a thin wrapper, and have the self-test call the same function with fabricated
input. That is the precedent's "the regex is a value" trick, one level up.

**Two guards to skip.** "The key walk and the paint walk use the same slice" is
theatre as stated — a fresh slice per call is unobservable from outside. Its
non-theatre replacement is a pairwise order assertion generated from `modals()`
itself, which is worth having and is really part of the §1.5 co-occurrence
tests. And "no per-dialog `if` in `handleKeyPress`" adds nothing that guard 2
does not already prove. (Note for whoever writes it: `handleMouseEvent` has zero
per-dialog `if`s today — all 30 are in `handleDialogMouse`.)

---

## 7. Cost

Item 3's §11.2 recorded that its +100-line estimate came in at +432, because a
decomposition is mostly an opportunity to write down why each cluster is a
cluster. That lesson is applied here rather than repeated.

| Phase | Production lines | Test lines | Note |
|---|---|---|---|
| 0 | +10 | +60 | bug fix |
| 1 | −250 net, +300 comments | +250 | the three type fixes are moves; §6.1 guards |
| 2 | −180 net | +100 | plus edits to existing assertions |
| 3 | +150 | churn in ~40 test files | struct declarations and their doc comments |
| 4 | −400 out of `app_update.go` | 0 | bodies land on the surface structs |
| 5 | ~0 net | ~24 literals in the transfer tests | one surface only |

Expect the totals to land above these. The deletion that is real and predictable
is the cascade collapse: 122 hand-written entries across four files become three
loops and one ordered slice.

The full TUI suite runs in 25.7s uncached, so the feedback loop is not a
constraint on phase size.

---

## 8. Deferred, with a decision

- **Packages under `tui/`.** Decided against for now (§3). Phase 5 is the
  precondition, not the decision: a surface with no `*App` methods left is a
  package candidate on its own numbers. Re-open it then — not from the old
  review.
- **Surface file splits (4d).** Not in these phases, and cheap (see the note at
  the end of §4). It can run in parallel, under one rule:

  > **4d may move functions between files inside `package tui`. It may not
  > rename a field, change a signature, or touch a surface that a live phase is
  > editing.**

  Under that rule `paycheck_wizard.go`, `loan_wizard.go` and `split_dialog.go`
  are free to split at any time — phases 0–2 do not touch their fields, and
  phase 3 renames fields rather than moving functions, so the two changes hit
  different lines. The exception is **transfer during phase 5**: that surface is
  being restructured, so do not split its file concurrently. Same for whichever
  surface phase 3 is mid-conversion on.
- **The view layer (4b).** Out of scope, and a real second design. `price_view.go`
  and `investment_register_view.go` are the two files that most deserve it, and
  `switchView`'s 11-arm focus switch is the seam. **Written 2026-09-14:
  `specs/design-tui-view-layer.md`**, status PROPOSED. It measures 98 per-view
  switch arms across 12 switches, 41 loose view fields, and one view with no
  help section, and proposes a view table, per-view state structs, and the 4d
  split of the two files — with the controller step priced and not committed.
- ~~**`undoManager` is never re-pointed on a database switch** (§5.5). A
  pre-existing bug found while planning this. It belongs with
  **review item 5** (boundary leaks / `app.Services`), whose owner will already
  be touching the composition root — not here.~~ **Fixed 2026-09-13, after
  phase 5.** Re-pointing was the wrong fix: every undo command captures the
  service it was built against, so the commands already on the stacks would
  have run against the closed file whichever manager held them.
  `switchDatabase` now calls `undoManager.Clear()`, as `reloadAfterRestore`
  already did. `TestSwitchDatabase_ClearsUndoHistory` pins it and fails
  without the call.
- **`app.NewServices` called inside four `tea.Cmd` goroutines**
  (`import_dialog.go:373, 425`; `link_transfers_dialog.go:31, 45`). Each builds
  a second registry and re-runs the write side effects — `EnsurePaycheckCategories`
  (`registry.go:101`), `EnsureValueAdjustmentCategory` (`:105`),
  `HealAllAccounts` (`:131`), `HealNextDates` (`:148`) — so opening the import
  preview silently heals scheduled dates and investment accounts. Each also
  reads `a.db` at goroutine time rather than capture time (§5.6). This is
  **review item 6** ("`NewServices` mutates the database as a constructor side
  effect") reaching into the TUI.

  These four sites bypass `newTUIServices` and so lack the Yahoo price provider,
  but that is harmless here — neither import nor transfer-linking fetches
  prices. The heal-on-open re-run and the `a.db` read are the real defects.

  Out of scope for this design, but **phase 0 is what makes these paths
  reachable**, so phase 0 owes the item-6 follow-up before it merges (see
  phase 0).

  **Fixed 2026-09-13, on its own branch.** All four commands now use the
  services `App` already holds, copied on the main goroutine before the
  command closure is built. That closes both defects at once: no second
  registry, so no re-run of the heal side effects; and the capture happens at
  construction, so a command built before a file switch cannot read the new
  `a.db`. A bare `App` gets an `errMsg` instead of a panic or a registry.
  `TestGuard_OnlyNewTUIServicesBuildsAServiceRegistry` scans every production
  file and allows the call only in `newTUIServices`; mutation-verified. Item 6
  proper — `NewServices` healing on construction — is untouched and still
  belongs to the composition root.
- ~~**`App` holds 17 service fields rather than one `*app.Services`.** Collapsing
  them would make `switchDatabase`'s 18-line re-point block one assignment and
  the `6dede4d` bug class structurally impossible. This is **review item 5**'s
  territory. Attractive, orthogonal, and not part of item 4 — but phase 5's
  deps design should be written so it does not have to change if item 5 later
  collapses those 17 fields into one.~~ **Done 2026-09-13, in the same change
  as the undo fix.** `App` holds one `services app.Services` and `switchDatabase`
  is `a.services = *newTUIServices(newDB)`. `App` 107 -> **91 fields**. Three
  things the collapse settled:
  - **Held by value, not by pointer.** ~700 `&App{…}` literals in tests build
    an `App` with no services and rely on `a.<svc> != nil` guards. A pointer
    field would turn each of those into a nil dereference; a value field keeps
    the zero `App` handing out nil services.
  - **The phase 5 prediction held.** The four `transferDeps` closures changed
    to read `a.services.X` and no signature moved — the migration §4 phase 5
    sketched, verbatim.
  - **`TestSwitchDatabase_RepointsEveryService` was rewritten, not deleted.**
    It now walks every pointer field of `a.services` and requires a different
    pointer after the switch. Mutation-verified: dropping the assignment
    names all 29 services as stale. A return to per-field assignment that
    misses one would fail the same way.
- ~~**`themeReloadFailedMsg` is emitted (`app_theme.go:44`) with no case arm**, so
  the error is dropped. One-line fix; belongs with phase 3, which touches the
  switch.~~ **Wrong — checked in phase 3, no change made.** The error is not
  dropped. `reloadTheme` calls `surfaceThemeFailure`, which appends to the
  applog and sets a status-bar toast naming the log path, and the type's own
  doc comment says the message is emitted *in addition* so "downstream consumers
  can ignore" it. `app_theme_test.go:96` asserts on it. Adding a case arm that
  set `a.err` would double-report: a toast **and** a blocking full-screen error
  page. Left alone.
