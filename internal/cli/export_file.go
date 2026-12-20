package cli

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"strconv"

	"github.com/haskovec/tmoney/internal/db"
)

// exportPartialInfix marks a file that an export is still writing:
// <export file>.tmoney-export-<digits>. writeExportFile renames it to the
// export file only when it is complete and on disk, and deletes it when the
// export fails. A process that is killed during an export can leave one.
const exportPartialInfix = ".tmoney-export-"

// exportFile is the part of an open file that writeExportFile uses.
type exportFile interface {
	io.Writer
	Sync() error
	Close() error
}

// openExportFile opens each file that writeExportFile writes. A var so that
// tests can make a write, the sync or the close fail.
var openExportFile = func(name string, flag int, perm fs.FileMode) (exportFile, error) {
	f, err := os.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	return f, nil
}

// writeExportFile writes an export to the file at path through write. It
// returns an error when a step fails: a write, the sync to disk, the close,
// or the rename. Thus an export that did not get to the disk is never
// reported as complete.
//
// The export goes to a new file beside the file first, which gets the name
// only when it is complete and on disk. So a failed export leaves no part of
// a file, and a file that was at path stays as it was. The new file gets the
// permissions of the file that it replaces, as os.Create kept them, or 0666
// less the umask for a new file, as os.Create gives.
//
// A symbolic link at path is followed (db.FilePath), so the file at its end
// gets the export and the link stays. A path to something other than a
// regular file, such as /dev/stdout or a named pipe, cannot take a rename:
// the export is written to it in place, and each error is returned the same
// way.
func writeExportFile(path string, write func(io.Writer) error) error {
	target := db.FilePath(path)
	info, err := os.Stat(target) // nil when there is no file
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if info != nil && !info.Mode().IsRegular() {
		return writeInPlace(target, write)
	}

	partial, f, err := createPartial(target)
	if err != nil {
		return err
	}
	if info != nil {
		// Best effort, as in the backup package: a network share can
		// refuse a chmod, and the export is still complete.
		_ = os.Chmod(partial, info.Mode().Perm())
	}
	err = write(f)
	if err == nil {
		// The data must be on disk before the rename gives it the name,
		// or a power loss can leave that name on a file with holes. A
		// delayed write error can also show only here or at the close.
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(partial, target)
	}
	if err != nil {
		_ = os.Remove(partial)
		return err
	}
	return nil
}

// writeInPlace writes an export through write to the file at path, which is
// not a regular file, and returns the first error of the write and the
// close. It does not sync: a terminal or a pipe refuses a sync.
func writeInPlace(path string, write func(io.Writer) error) error {
	f, err := openExportFile(path, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	err = write(f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// createPartial creates a new, empty file beside target for an export to
// write (see exportPartialInfix), and returns its path. It gives the file
// the mode 0666 less the umask, as os.Create does; os.CreateTemp gives 0600.
func createPartial(target string) (string, exportFile, error) {
	for range 100 {
		name := target + exportPartialInfix + strconv.FormatUint(rand.Uint64(), 10)
		f, err := openExportFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return name, f, err
	}
	return "", nil, fmt.Errorf("cannot make a new file beside %s for the export", target)
}

// checkExportTarget refuses an export to the database file at dbPath, or to
// one of its WAL files (db.WALSuffixes), by its path or through a link: the
// export would write over the data that it reads. A path to no file names
// none of them.
func checkExportTarget(exportPath, dbPath string) error {
	out, err := os.Stat(exportPath)
	if err != nil {
		return nil
	}
	base := db.FilePath(dbPath)
	for _, name := range append([]string{dbPath}, walPaths(base)...) {
		if in, err := os.Stat(name); err == nil && os.SameFile(out, in) {
			return fmt.Errorf("the export file %s is the database file %s: give another export file", exportPath, name)
		}
	}
	return nil
}

// walPaths gives the paths of the WAL files of the database file at base.
func walPaths(base string) []string {
	paths := make([]string, len(db.WALSuffixes))
	for i, suffix := range db.WALSuffixes {
		paths[i] = base + suffix
	}
	return paths
}
