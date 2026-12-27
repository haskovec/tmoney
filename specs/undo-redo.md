# Undo/Redo Specification (v1.5)

## Overview

Undo/redo allows users to reverse and re-apply data operations in the TUI, providing a safety net for accidental changes. The system uses a session-based stack.

## Scope

Undo/redo covers these operations of the TUI:

| Operation Type | Examples |
|----------------|----------|
| Transactions | Create, edit, delete, void |
| Accounts | Create, edit, delete, close, reopen |
| Categories | Create, edit, delete, merge |
| Payees | Create, edit, delete, merge |
| Scheduled transactions | Create, edit, delete, post, skip |
| Reconciliation | Complete reconciliation (un-reconcile reverts status) |
| Transfers | Create, edit, delete, void (both sides as one operation) |
| Securities | Create, edit, delete, hide, unhide |
| Prices | Add, edit, delete, import from CSV (as a batch) |
| Investment rows | Create, edit and delete a buy, sell, dividend, reinvested dividend, fee liquidation, cash operation or share transfer; clear and unclear a row; change a deposit or withdrawal to a transfer |
| Corporate actions | Split, merger, spin-off, and the reversal of a split or a spin-off |

These are **not** in undo:

- The price refresh from the network. It stores what the provider gave, and an undo of it gives nothing that a delete or a new refresh does not.
- The import of transactions (File → Import).
- Link Transfers, which links rows that are on file.

## Undo Stack

### Session-based

- Undo history is maintained **for the current TUI session only**
- History is **cleared on app restart** — it is not persisted to the database
- This keeps the implementation simple and avoids database bloat

### Stack Behavior

- Standard undo/redo semantics:
  - Each operation pushes onto the undo stack
  - Undo pops from undo stack and pushes onto redo stack
  - Redo pops from redo stack and pushes onto undo stack
  - **Performing a new operation clears the redo stack**
- Stack depth: **unlimited** within a session

### Compound Operations

Some user actions involve multiple database operations. These are grouped as a **single undo step**:

| User Action | Grouped Operations |
|-------------|-------------------|
| Void a transfer | Void transaction A + void transaction B |
| Delete a transfer | Delete transaction A + delete transaction B |
| Edit a transfer amount | Update transaction A + update transaction B |
| Post scheduled transaction | Create transaction + advance schedule |
| Import prices | Create/update N prices |
| Merge categories | Update N transactions + delete source category |
| Merge payees | Update N transactions + delete source payee |
| Complete reconciliation | Update N transaction statuses |

## Command Pattern

### Interface

```go
type UndoableCommand interface {
    // Execute performs the operation
    Execute() error
    // Undo reverses the operation
    Undo() error
    // Description returns a human-readable description
    Description() string
}
```

### Example Commands

```go
// CreateTransactionCommand
type CreateTransactionCommand struct {
    service     *TransactionService
    transaction models.Transaction
    createdID   models.ID  // populated after Execute
}

func (c *CreateTransactionCommand) Execute() error {
    id, err := c.service.Create(c.transaction)
    c.createdID = id
    return err
}

func (c *CreateTransactionCommand) Undo() error {
    return c.service.Delete(c.createdID)
}

func (c *CreateTransactionCommand) Description() string {
    return "Create transaction"
}
```

### Compound Command

```go
type CompoundCommand struct {
    commands    []UndoableCommand
    description string
}

func (c *CompoundCommand) Execute() error {
    for i, cmd := range c.commands {
        if err := cmd.Execute(); err != nil {
            // Undo previously executed commands in reverse
            for j := i - 1; j >= 0; j-- {
                c.commands[j].Undo()
            }
            return err
        }
    }
    return nil
}

func (c *CompoundCommand) Undo() error {
    // Undo in reverse order
    for i := len(c.commands) - 1; i >= 0; i-- {
        if err := c.commands[i].Undo(); err != nil {
            return err
        }
    }
    return nil
}
```

### Undo Manager

```go
type UndoManager struct {
    undoStack []UndoableCommand
    redoStack []UndoableCommand
}

func (m *UndoManager) Execute(cmd UndoableCommand) error {
    if err := cmd.Execute(); err != nil {
        return err
    }
    m.undoStack = append(m.undoStack, cmd)
    m.redoStack = nil // Clear redo stack
    return nil
}

func (m *UndoManager) Undo() (string, error) {
    if len(m.undoStack) == 0 {
        return "", ErrNothingToUndo
    }
    cmd := m.undoStack[len(m.undoStack)-1]
    m.undoStack = m.undoStack[:len(m.undoStack)-1]
    if err := cmd.Undo(); err != nil {
        return "", err
    }
    m.redoStack = append(m.redoStack, cmd)
    return cmd.Description(), nil
}

func (m *UndoManager) Redo() (string, error) {
    if len(m.redoStack) == 0 {
        return "", ErrNothingToRedo
    }
    cmd := m.redoStack[len(m.redoStack)-1]
    m.redoStack = m.redoStack[:len(m.redoStack)-1]
    if err := cmd.Execute(); err != nil {
        return "", err
    }
    m.undoStack = append(m.undoStack, cmd)
    return cmd.Description(), nil
}
```

## TUI Keybindings

| Platform | Undo | Redo |
|----------|------|------|
| All | `Ctrl+Z` | `Ctrl+Y` |

On macOS the default Terminal.app does not forward `Cmd+Z` to TUIs, and `Cmd+Z` is not reliably distinguishable from `Ctrl+Z` across terminals. To keep the label honest with what the user must actually press, the binding is `Ctrl+Z` everywhere.

### Status Bar Feedback

| Action | Status Bar Message |
|--------|-------------------|
| Successful undo | `"Undo: Create transaction"` (shows command description) |
| Successful redo | `"Redo: Create transaction"` |
| Nothing to undo | `"Nothing to undo"` |
| Nothing to redo | `"Nothing to redo"` |

Messages fade after 3 seconds or on next action.

## CLI

- **No CLI undo** — CLI operations are final and do not participate in the undo system
- CLI operations do not push onto the undo stack
- The undo stack only exists within the TUI process

## Data Integrity

### Before/After State

Each command stores enough state to reverse the operation:

| Operation | Stored State |
|-----------|-------------|
| Create | The created entity's ID (for deletion on undo) |
| Edit | The entity's state before editing (for restoration on undo) |
| Delete | The full entity data (for recreation on undo) |
| Void | The original amount, memo, and status (for restoration on undo) |
| Merge | All affected entity IDs and their original values |

### Recorded Commands

Securities, prices, investment rows and corporate actions use one command, `undo.RecordedCommand`, in place of one command type for each action. Its first Execute runs the action of the service and records each row that the action added, changed or deleted, in the same transaction (`db.AroundTx`). Undo writes back the rows as they were before, with the same IDs and all their values. Redo writes the rows as they were after.

Undo and redo are refused, and change nothing, when the result is not there any more or a later row needs it:

- a row of the action was changed later, for example a price that a refresh wrote again;
- the undo of a create would delete a security that has prices or other rows now;
- the undo of a delete would give back a price on a date that has another price now;
- a row of the investment ledger of the same security was added, changed or deleted later, in any account. The lots, the average cost and the realized gains of a row depend on the rows around it, so the ledger of the security must be the same as just after the action;
- an account of the action was closed later. The undo of the close opens it again.

A trade also stores the price of its date. When a later write, such as a refresh, changed that price, undo and redo of the trade keep the later price and go on.

A split changes each price up to its date. A price in that range that is written after the split has the units after the split, so it refuses the undo of the split. Prices after the date have no part in this. The Reverse action of the Corporate Actions view stays: it reverses an action of an earlier session, and it computes the state before in place of writing back the recorded rows. A merger has no such reversal, but its undo in the same session is exact.

A write can first repair old rows in a transaction of its own (`healInOwnTx`). Undo of the write also takes back this repair, so the file is as it was before the action.

When an action saves one transaction and then fails, the user sees its error, and the part that was saved goes on the stack with the name "… (the part that was saved)". So the next undo does not take back the action before it.

The message names the reason, and the command stays on the stack. An action that changed no row, such as an import that skipped each price, does not go on the stack.

### Error Handling

- If an undo operation fails, show an error message but don't corrupt the stack
- If a redo operation fails, show an error message
- Failed undo/redo does not modify the stacks

### Concurrent Modifications

The undo system assumes single-user, single-session access (which is the TMoney model). No conflict resolution is needed.

## Menu Integration

### Edit Menu (New)

Add an Edit menu to the TUI menu bar:

| Menu Item | Shortcut | Action |
|-----------|----------|--------|
| Undo | Ctrl+Z | Undo last operation |
| Redo | Ctrl+Y | Redo last undone operation |

The Edit menu shows the specific action that would be undone/redone:
- "Undo Create transaction"
- "Redo Delete account"
- "Undo (nothing)" when stack is empty (grayed out)
