# Backup/Restore Specification (v1.5)

## Overview

Backup/Restore provides automatic and manual data protection for TMoney database files. Auto-backups run when a file closes, with rolling retention, and users can restore from any available backup.

## Auto-backup

### Trigger

Auto-backup runs **when a file closes**:
- TUI: when the user quits the application (Ctrl+Q or File → Exit)
- TUI: when the user leaves a file with File > New, Open or Open Recent. The TUI closes the old file in the background, as soon as no write of it runs, and then makes the backup. After that, another tmoney can open the file. When the user quits first, the quit makes this backup
- CLI: when a CLI command that modifies data completes successfully
- CLI: when a command auto-posted schedules as it opened the file, also when it then fails or changes nothing. A command never makes more than one auto-backup

The auto-backup holds the gate of the file (see [Other tmoney processes](#other-tmoney-processes)) from before the close to the end of the copy. A CLI command reports a backup that did not run as `warning: auto-backup skipped: <reason>`, and one that failed as `warning: auto-backup failed: <reason>`. The result of the command does not change. The TUI shows a failed backup of a file that the user left as an error page with the name of the file. It does not try that backup again.

A file that a restore replaced gets no auto-backup when the TUI opens it again, or lets it go: it is a copy of a backup, and the restore made a safety backup before.

File > Open of a file whose backup still runs waits for the backup, for up to 5 seconds. After that it says that the file is still busy.

### Backup File Naming

Pattern: `<filename>.tdb.backup.<ISO-timestamp>`

Example:
```
personal.tdb.backup.2024-03-15T14-30-00
personal.tdb.backup.2024-03-14T09-15-23
personal.tdb.backup.2024-03-13T18-45-12
```

Timestamp format: `YYYY-MM-DDTHH-MM-SS` (using hyphens instead of colons for filesystem compatibility).
A new backup is always the newest of its kind, and it never replaces another
one: it takes the time now, or one second after the newest backup of its kind
if that is later. More than one backup per second therefore gives names ahead
of the clock. The names hold the local wall clock, and retention deletes by
name order, so a new backup is never the one it deletes, also in the hour that
the end of daylight saving time repeats.

A name that is ahead of the clock makes the new names of its kind follow it
until the clock passes it: a clock that was ahead and went back, a move to a
time zone to the west, or a backup copied in from another machine. Only the
times in the list are wrong. To make them right again, rename or delete the
backups of that kind whose names are ahead of the clock.

### Backup Location

Same directory as the database file.

Example: if the database is at `~/Documents/TMoney/personal.tdb`, backups are stored in `~/Documents/TMoney/`.

If the database path is a symbolic link to the real file (for example, a file in
a synced folder), the backups go beside the link, where the restore list looks.
A restore through the link replaces the file at the end of the link, and the
link stays. DuckDB keeps the write-ahead log files beside the real file, so the
backup and the restore read them there.

### Rolling Retention

- **Keep the last 5 backups**
- When creating the 6th backup, the oldest backup is deleted
- Only auto-backups participate in rolling retention — manual backups do not count against the limit

### Backup Process

1. Create a copy of the `.tdb` file with the timestamped name
2. Check how many auto-backups exist for this database
3. If more than 5, delete the oldest one(s)

### Performance

- Backup is a simple file copy — fast for typical database sizes
- Backup runs synchronously before the app exits
- For very large databases, a progress indicator is shown

## Manual Backup

Users can create a backup at any time via:

### TUI

File menu → Create Backup

Status bar shows: `"Backup created: personal.tdb.backup.2024-03-15T14-30-00"`

### CLI

```bash
tmoney --backup
```

Output:
```
Backup created: /Users/you/Documents/TMoney/personal.tdb.backup.2024-03-15T14-30-00
```

Manual backups:
- Use the same naming convention as auto-backups
- Are stored in the same location
- **Do not** count against the 5-backup rolling limit (they are never auto-deleted)
- Can be distinguished by a metadata marker (or simply: manual backups are never auto-rotated because only the rotation logic tracks which backups it created)

### Implementation Note

To distinguish manual from auto backups for rotation purposes, either:
1. Use a slightly different naming pattern (e.g., `personal.tdb.manual-backup.<timestamp>`)
2. Or track auto-backup filenames in a small metadata file

Option 1 is simpler and recommended.

## Restore

### TUI Workflow

1. File menu → Restore from Backup...
2. **Backup selection dialog** showing available backups:

```
┌──────────────────────────────────────────────────────┐
│  RESTORE FROM BACKUP                             [×]  │
├──────────────────────────────────────────────────────┤
│                                                        │
│  Available backups for personal.tdb:                  │
│                                                        │
│  Date                    Size                          │
│  ──────────────────────────────────────────────────   │
│▸ 2024-03-15 14:30:00    2.4 MB                        │
│  2024-03-14 09:15:23    2.3 MB                        │
│  2024-03-13 18:45:12    2.3 MB                        │
│  2024-03-12 11:00:05    2.2 MB                        │
│  2024-03-11 16:30:45    2.1 MB                        │
│                                                        │
├──────────────────────────────────────────────────────┤
│           [Cancel]                 [Restore]           │
└──────────────────────────────────────────────────────┘
```

3. User selects a backup and clicks Restore
4. **Confirmation dialog**:
   ```
   Restore from backup dated 2024-03-15 14:30:00?
   Current data will be overwritten.
   A backup of the current state will be created first.

   [Cancel]  [Restore]
   ```
   Cancel returns to the list of backups. A restore that fails shows its
   error in the list, so the user can pick another backup.
5. On confirm:
   a. Create an auto-backup of the current database state (safety net)
   b. Replace the current database file with the selected backup
   c. Reload the database connection
   d. Status bar: `"Restored from backup: 2024-03-15 14:30:00"`

### CLI Workflow

#### List Backups

```bash
tmoney --list-backups
```

Output:
```
BACKUPS: personal.tdb
=====================
Date                    Size      Type
----                    ----      ----
2024-03-15 14:30:00    2.4 MB    Auto
2024-03-14 09:15:23    2.3 MB    Auto
2024-03-13 18:45:12    2.3 MB    Auto
2024-03-12 11:00:05    2.2 MB    Auto
2024-03-11 16:30:45    2.1 MB    Auto
2024-03-10 20:00:00    2.0 MB    Manual

6 backups found
```

#### Restore

```bash
tmoney --restore personal.tdb.backup.2024-03-15T14-30-00
```

Output:
```
Creating backup of current state...
Backup created: personal.tdb.backup.2024-03-15T16-45-00

Restoring from: personal.tdb.backup.2024-03-15T14-30-00
Restore complete.
```

Safety: the current state is always backed up before restoring.

## Error Handling

| Error | Handling |
|-------|----------|
| Backup file not found | `"Error: Backup file not found: <path>"` |
| Database file not found | `"Error: failed to restore: cannot read database file <path>: stat <path>: no such file or directory"` (nothing changes) |
| Backup file corrupted | `"Error: failed to restore: backup file <path> is not a valid TMoney database: <reason>"` |
| Backup of a newer TMoney | `"Error: failed to restore: cannot restore backup file <path>: file was created with a newer version of TMoney (file: v<n>, app: v<m>)"` |
| Backup file cannot be read | `"Error: failed to restore: cannot read backup file <path>: open <path>: permission denied"` (also for a log beside it: `open <resolved path>.wal: ...`, with the absolute path of the file at the end of any link) |
| Backup file open in another program | `"Error: failed to restore: backup file <path> is open in another program; close it and try again: <reason>"` |
| Database open in another program (restore) | `"Error: failed to restore: the database is open in another program; close it and try again"` (nothing changes) |
| Database open in another program (`db backup`) | `"Error: failed to create backup: <path> is open in another program; close it, or use File > Create Backup in that tmoney"` (no backup) |
| Another tmoney holds the gate for 10 s | `"Error: failed to create backup: <name> is busy: another tmoney is closing it, or is making or restoring a backup of it. Try again in a moment"` (also `failed to restore: ...`) |
| Disk full during backup | `"Error: Not enough disk space to create backup"` |
| Permission denied | `"Error: Cannot write to backup location"` |
| Restore fails mid-copy | Original file is preserved (copy to temp first, then rename) |

### Safe Restore Process

To prevent data loss if restore fails:

0. Stop if the database file is not there: the open in step 4 would create
   an empty database, and its safety backup would count toward retention.
   Then stop at once if another process holds the lock of the file, with
   `"Error: failed to restore: the database is open in another program;
   close it and try again"`: the gate is held during the restore, and a
   tmoney that closes the file waits for it.
1. Verify the backup is a valid TMoney database (open it and the write-ahead
   log files beside it for reading, attach it read-only, check the metadata,
   refuse a newer schema version). A backup that this user cannot read, or
   that another program has open, is refused with that reason: it is not
   called invalid.
2. Copy the backup to a temporary file (`<db>.tmoney-partial-<n>`) in the
   directory of the database file (for a link, the directory of the file at
   the end of the link, named after that file), with the permissions of the
   current database. If the backup has write-ahead log files beside it, apply
   them to the copy.
3. Verify the temp file the same way: it is what goes in place
4. Apply the write-ahead log files of the current database (`<db>.wal`,
   `<db>.wal.checkpoint`, `<db>.wal.recovery`) to it, in place, so that the
   file alone holds every committed row. This open also shows another program
   that has the database open (DuckDB locks the file): then stop with
   `"Error: failed to restore: the database is open in another program; close
   it and try again: ..."`, before anything changes. If the open fails for
   another reason, ask the operating system whether another process holds the
   lock of the file (`fcntl F_GETLK`; an open with no sharing on Windows), and
   stop the same way if one does. If that check fails, stop with `"Error:
   failed to restore: cannot check whether another program has the database
   open (...), and the database cannot be opened for writing: ..."`.
5. Create the safety backup of the current state. If the database file or a
   log changed during it (a program opened the database after step 4 and
   wrote to it), stop with `"Error: failed to restore: the database changed
   during the restore, so another program has it open; close it and try
   again"`. A change during the copy drops the copy (as for every backup), so
   no safety backup stays; a change after the copy, while the safety backup
   gets its name and the retention pass runs, keeps the safety backup. Then
   ask the operating system again whether another process holds the lock of
   the file, and stop the same way if one does: a program that only opened
   the database changed nothing yet.
6. Rename the temp file over the database name in one step. If the process
   dies before the rename, the database is as it was; after it, the database
   is the complete copy.

If the log files cannot be applied in place (a damaged log, which DuckDB cannot
open the database with either, a damaged database file, or a read-only database
file), and no other process has the file, or a log is still there after step 4
(DuckDB ignored it as torn, but its bytes can hold committed rows), the safety
backup is the file alone with raw copies of the logs beside it (`<safety
backup>.wal`), and the logs move aside before the rename (and back if the
rename fails), because DuckDB would replay them onto the restored file. A
restore of such a safety backup applies a good log; it refuses a damaged one
and says to move the logs beside it away to restore the file alone. DuckDB has
no check that a log belongs to its file: it replays the log of another file at
any open, so step 4 applies it too.

Known limits:

- The checks for another program do not keep DuckDB's lock. A program that
  opens the database in the moment between the last check in step 5 and the
  rename is not seen. On macOS and Linux, what it writes after the rename goes
  to the old file, and its log goes beside the restored file, where the next
  open replays it.
- DuckDB looks for the log of a path with a `?` in another place, so such a
  file cannot be folded: a backup or restore with a log there stops with an
  error.
- DuckDB replays the readable start of a log and drops the rest, also
  committed rows after a damaged entry, and its checkpoint then deletes the
  log. No copy keeps those bytes.
- If the log files cannot be applied in place, and the process is killed
  after the logs move aside and before the rename, the database is without
  the rows of those logs. They are in the raw copies beside the safety
  backup.

Every backup is written the same way: a temp file beside the final name, with
the write-ahead log files of the source applied to it (for a raw safety backup,
raw copies of them beside it), flushed to disk, then renamed. A crash during a
backup leaves only a `.tmoney-partial-<n>` file, which no listing shows. The
next auto-backup deletes such a file when it is more than an hour old. The
sweep finds these files by name only, so the name has "tmoney" in it: a file of
the user is not likely to have such a name.

Before the copy, a backup refuses a database that another process has open.
After the copy, it drops the copy when the database file or a log changed, or
when another process opened the database meanwhile: `the database changed
during the backup, so another program has it open; the backup was not kept`.

## Other tmoney processes

A backup or restore copies the database file while no DuckDB has it open. So
another tmoney must not open the file then. Each tmoney takes a lock, the
"gate", on an empty file beside the database (`.<name>.tmoney-lock`) for each
moment when DuckDB's own lock on the file is down: during an open, from before
the close to the end of the auto-backup, and during a
File > Create Backup, a restore, `db backup` and `db restore`. A tmoney that
only has the file open does not hold the gate. See
[database.md](database.md#the-file-gate).

- An open while another tmoney holds the gate waits for it, for up to 10
  seconds, and then opens the file. A resumed TUI thus opens after the quit
  backup of the tmoney that the terminal closed.
- `db backup` and `db restore` refuse a database that another program has
  open. In the TUI of that tmoney, use File > Create Backup or File > Restore
  from Backup.

Known limits: other DuckDB clients and older tmoney versions do not take the
gate. The check after the copy drops a copy of a file that they changed or
still have open, but it does not keep them out. A copy that takes more than 10
seconds makes the opens that wait for it fail with the busy error.

## Validation Rules

1. Backup destination directory must be writable
2. Backup file must be a valid TMoney database before restore
3. Cannot restore while a reconciliation is in progress
4. Restore creates a safety backup of current state first
5. Manual backups are never auto-deleted

## Config Changes

No config changes needed — backup behavior is automatic and uses the database file's directory.
