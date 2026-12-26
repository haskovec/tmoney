# Payees Specification

## Overview

Payees represent entities you pay money to or receive money from. They enable quick transaction entry through auto-completion and default category assignment.

## Payee Properties

| Property | Type | Required | Description |
|----------|------|----------|-------------|
| `id` | UUID | Yes | Unique identifier |
| `name` | string | Yes | Display name (e.g., "Amazon") |
| `default_category_id` | UUID | No | Category for a new row that has none |
| `notes` | string | No | User notes about this payee |
| `created_at` | timestamp | Yes | When record was created |
| `updated_at` | timestamp | Yes | When record was last updated |

## Payee Aliases

An alias is a pattern that gives a payee for a name in an imported file, where the descriptions of a bank vary. Only an import reads the aliases: a payee that a user types is found by its name. The user adds each alias; the program makes none by itself.

### Alias Properties

| Property | Type | Required | Description |
|----------|------|----------|-------------|
| `id` | UUID | Yes | Unique identifier |
| `payee_id` | UUID | Yes | Parent payee |
| `pattern` | string | Yes | Match pattern |
| `match_type` | enum | Yes | `exact`, `contains`, `starts_with`, `regex` |
| `created_at` | timestamp | Yes | When record was created |

### Alias Match Types

Letter case does not matter to any type, and the spaces around the imported name are ignored.

| Type | Description | Example Pattern | Matches |
|------|-------------|-----------------|---------|
| `exact` | The whole name | "CONTOSO.COM" | "CONTOSO.COM", "contoso.com" |
| `contains` | Text in the name | "CTSO" | "CTSO*1234", "POS CTSO MKT" |
| `starts_with` | Text at the start | "FABRIKAM" | "FABRIKAM #123", "FABRIKAM FUEL" |
| `regex` | Go regular expression | `^CTSO.*MKT` | "CTSO MKT US", "CTSO*MKT" |

### Alias Matching Order

An import looks for the payee of an imported name in this order:
1. The payee that has exactly this name (letter case matters)
2. An `exact` alias
3. The longest `starts_with` or `contains` pattern; for the same length, `starts_with` first
4. The longest `regex` pattern

## Auto-Creation

When a user or an imported row names a payee that does not exist, the payee is created with that name, in the same write as the row. It gets no default category and no alias.

## Default Category Behavior

1. A new row of the payee that has no category gets the default category
2. In the TUI transaction dialog, the payee's default category shows in the Category field when the payee is entered; the user can choose another
3. The default category changes only when the user sets or clears it (`payee edit`, or Transactions → Edit Payee… in the TUI), or when `category merge` moves it to the target category. The program does not learn it from rows
4. A system category cannot be a default

## Validation Rules

1. `name` must be unique
2. `name` cannot be empty
3. Alias `pattern` cannot be blank, and has at most 255 characters
4. Two aliases cannot have the same match type and the same pattern. Text is compared without letter case; a regex must be equal as written, because case can change what it means (`\d` and `\D`)
5. Regex patterns must be valid
6. An `exact` pattern cannot be the name of another payee: the name comes before an alias, so the alias would have no effect
7. The spaces of a pattern count, but those that would keep it from ever matching are removed: around an `exact` pattern, and before a `starts_with` pattern

## Operations

- **List payees:** `payee list`
- **Set or clear the default category:** `payee edit`, or Edit Payee… in the TUI
- **Add, list or delete an alias:** `payee alias add`, `payee alias list`, `payee alias delete`. To change an alias, delete it and add a new one. An alias changes later imports only, not the rows on file

No command renames, deletes or merges payees.

## Usage in Transaction Entry

### TUI Flow

1. User starts typing payee name
2. Autocomplete shows matching payees
3. User selects payee (or types new name)
4. If the payee has a default category: the Category field shows it
5. If new payee: created after transaction is saved

### CLI Flow

```
tmoney transaction add --account "Checking" --date 2024-01-15 \
       --amount -50.00 --payee "Fabrikam" --category "Food:Groceries"
```

If "Fabrikam" doesn't exist, it is created with no default category.

## Import Matching

For each imported row:
1. Look for the payee by name, then by alias
2. If a payee is found: assign it, and its default category if the row has no category
3. If none is found: the preview shows the name as a new payee, and the import creates it

## Suggested Payee Improvements (v1.5+)

- Payee address/contact information
- Payee website
- Payee icon/logo
- Payee spending statistics
