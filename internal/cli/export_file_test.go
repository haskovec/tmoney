package cli

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

var (
	errWriteFault = errors.New("no space left on device")
	errSyncFault  = errors.New("sync: input/output error")
	errCloseFault = errors.New("close: input/output error")
)

// exportFault names the step of an export file that faultyFile makes fail.
type exportFault int

const (
	faultNone exportFault = iota
	faultWrite
	faultSync
	faultClose
)

// faultyFile is an open file that fails at one step: a write after limit
// bytes, the sync, or the close. The close still closes the file.
type faultyFile struct {
	f       *os.File
	fault   exportFault
	limit   int
	written int
}

func (ff *faultyFile) Write(p []byte) (int, error) {
	if ff.fault == faultWrite && ff.written+len(p) > ff.limit {
		n, _ := ff.f.Write(p[:ff.limit-ff.written])
		ff.written += n
		return n, errWriteFault
	}
	n, err := ff.f.Write(p)
	ff.written += n
	return n, err
}

func (ff *faultyFile) Sync() error {
	if ff.fault == faultSync {
		return errSyncFault
	}
	return ff.f.Sync()
}

func (ff *faultyFile) Close() error {
	err := ff.f.Close()
	if ff.fault == faultClose {
		return errCloseFault
	}
	return err
}

// swapOpenExportFile makes each file that writeExportFile opens fail at
// fault, until the test ends.
func swapOpenExportFile(t *testing.T, fault exportFault, limit int) {
	t.Helper()
	orig := openExportFile
	openExportFile = func(name string, flag int, perm fs.FileMode) (exportFile, error) {
		f, err := os.OpenFile(name, flag, perm)
		if err != nil {
			return nil, err
		}
		return &faultyFile{f: f, fault: fault, limit: limit}, nil
	}
	t.Cleanup(func() { openExportFile = orig })
}

// writeInChunks gives a write func that writes content in random chunks, as
// an export writes its rows, and returns the first error.
func writeInChunks(rng *rand.Rand, content []byte) func(io.Writer) error {
	return func(w io.Writer) error {
		for rest := content; len(rest) > 0; {
			n := min(len(rest), 1+rng.IntN(700))
			if _, err := w.Write(rest[:n]); err != nil {
				return err
			}
			rest = rest[n:]
		}
		return nil
	}
}

// partialFiles lists the files in dir that an export is still writing.
func partialFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if strings.Contains(e.Name(), exportPartialInfix) {
			names = append(names, e.Name())
		}
	}
	return names
}

// TestWriteExportFile_Property writes random exports, from 0 bytes to more
// than the 4 KiB buffer of an export writer, to a new file, over a file with
// other content and permissions, and through a symbolic link to such a file,
// and makes one step fail: a write at a random byte, the sync to disk, the
// close, or none. A failure returns an error that wraps it, leaves the file
// at the path as it was (or no file), and leaves no partial file. A success
// gives the file exactly the export and the permissions of the file that it
// replaced, and keeps the link. Before HIGH-30, the export command ignored
// the close of its file, so it could report success for an export that was
// not written, and a failed export deleted the file that was at the path.
func TestWriteExportFile_Property(t *testing.T) {
	seen := map[string]bool{}
	for c := range 80 {
		rng := rand.New(rand.NewPCG(uint64(c), 30))
		dir := t.TempDir()
		realDir := filepath.Join(dir, "real")
		if err := os.Mkdir(realDir, 0o755); err != nil {
			t.Fatal(err)
		}

		content := make([]byte, rng.IntN(300))
		if rng.IntN(2) == 0 {
			content = make([]byte, 4096+rng.IntN(8000))
		}
		for i := range content {
			content[i] = byte('a' + rng.IntN(26))
		}

		existing := rng.IntN(3) > 0
		link := existing && rng.IntN(2) == 0 && runtime.GOOS != "windows"
		path := filepath.Join(dir, "export.csv")
		file := path
		if link {
			file = filepath.Join(realDir, "export.csv")
		}
		old := []byte("old export, line 1\nline 2\n")
		oldMode := []fs.FileMode{0o600, 0o640, 0o644}[rng.IntN(3)]
		if existing {
			if err := os.WriteFile(file, old, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(file, oldMode); err != nil {
				t.Fatal(err)
			}
			if link {
				if err := os.Symlink(file, path); err != nil {
					t.Fatal(err)
				}
			}
		}

		fault := exportFault(rng.IntN(4))
		if fault == faultWrite && len(content) == 0 {
			fault = faultNone
		}
		limit := 0
		if fault == faultWrite {
			limit = rng.IntN(len(content))
		}
		swapOpenExportFile(t, fault, limit)
		seen[[]string{"none", "write", "sync", "close"}[fault]] = true

		err := writeExportFile(path, writeInChunks(rng, content))

		wantErr := map[exportFault]error{faultWrite: errWriteFault, faultSync: errSyncFault, faultClose: errCloseFault}[fault]
		if wantErr == nil && err != nil {
			t.Fatalf("case %d: error %v, want none", c, err)
		}
		if wantErr != nil && !errors.Is(err, wantErr) {
			t.Fatalf("case %d (fault %d): error %v, want one that wraps %v", c, fault, err, wantErr)
		}
		for _, d := range []string{dir, realDir} {
			if names := partialFiles(t, d); len(names) > 0 {
				t.Fatalf("case %d: partial files left in %s: %v", c, d, names)
			}
		}

		want, wantMode := content, oldMode
		if err != nil {
			want = old
		}
		if !existing && runtime.GOOS != "windows" {
			wantMode = 0o666 &^ umask(t)
		}
		got, readErr := os.ReadFile(file)
		switch {
		case err != nil && !existing:
			if !errors.Is(readErr, fs.ErrNotExist) {
				t.Fatalf("case %d: a failed export to a new file left a file (read error %v)", c, readErr)
			}
			continue
		case readErr != nil:
			t.Fatalf("case %d: read %s: %v", c, file, readErr)
		case !bytes.Equal(got, want):
			t.Fatalf("case %d (fault %d, existing %v): the file has %d bytes, want %d", c, fault, existing, len(got), len(want))
		}
		if runtime.GOOS != "windows" {
			info, err := os.Stat(file)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != wantMode {
				t.Fatalf("case %d (existing %v): mode %v, want %v", c, existing, info.Mode().Perm(), wantMode)
			}
		}
		if link {
			info, err := os.Lstat(path)
			if err != nil || info.Mode()&fs.ModeSymlink == 0 {
				t.Fatalf("case %d: the link at %s is gone (mode %v, error %v)", c, path, info.Mode(), err)
			}
		}
	}
	for _, f := range []string{"none", "write", "sync", "close"} {
		if !seen[f] {
			t.Fatalf("no case had the fault %q", f)
		}
	}
}

// umask gives the process umask: the permissions that a file made with mode
// 0666 does not get.
func umask(t *testing.T) fs.FileMode {
	t.Helper()
	name := filepath.Join(t.TempDir(), "probe")
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	info, err := os.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	return 0o666 &^ info.Mode().Perm()
}

// newExportDB makes a database with one checking account and two rows, and
// returns its path.
func newExportDB(t *testing.T, dir string) string {
	t.Helper()
	database, dbPath := dbtest.NewFileIn(t, dir, "test.tdb")
	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.MustNewMoney("1000"), types.MustParseDate("2024-01-01"))
	if err := account.NewRepository(database).Create(acct); err != nil {
		t.Fatal(err)
	}
	txnRepo := transaction.NewRepository(database)
	for _, d := range []string{"2024-03-01", "2024-03-15"} {
		if err := txnRepo.Create(transaction.NewTransaction(acct.ID, types.MustParseDate(d), types.MustNewMoney("-50.00"))); err != nil {
			t.Fatal(err)
		}
	}
	database.Close()
	return dbPath
}

// TestExport_FailedExportKeepsTheOldFile runs exports that fail over a file
// that is there: one whose filters find no rows, and one whose file fails to
// close. Each returns an error, prints no summary, and leaves the old file
// as it was. Before HIGH-30 the command cleared the file before the export
// and deleted it when the export failed, and it reported success for an
// export whose close failed.
func TestExport_FailedExportKeepsTheOldFile(t *testing.T) {
	cases := []struct {
		name  string
		args  []string
		fault exportFault
	}{
		{name: "no rows", args: []string{"--from", "2030-01-01"}},
		{name: "close fails", fault: faultClose},
		{name: "sync fails", fault: faultSync},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			dbPath := newExportDB(t, dir)
			exportPath := filepath.Join(dir, "q1.csv")
			old := []byte("Date,Amount\n2023-01-01,-1.00\n")
			if err := os.WriteFile(exportPath, old, 0o644); err != nil {
				t.Fatal(err)
			}
			swapOpenExportFile(t, tc.fault, 0)

			stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
			args := append([]string{"export", exportPath, "--file", dbPath}, tc.args...)
			if err := ExecuteWith(args, stdout, stderr); err == nil {
				t.Fatal("the export did not fail")
			}
			if strings.Contains(stdout.String(), "EXPORT COMPLETE") {
				t.Errorf("a failed export printed a summary:\n%s", stdout)
			}
			if got, err := os.ReadFile(exportPath); err != nil || !bytes.Equal(got, old) {
				t.Errorf("the old file is %q (error %v), want %q", got, err, old)
			}
			if names := partialFiles(t, dir); len(names) > 0 {
				t.Errorf("partial files left: %v", names)
			}
		})
	}
}

// TestExport_RefusesTheDatabaseFile asks for an export to the database file
// of the command, by its path and through a link. The export is refused and
// the database does not change: the export cleared the file that it reads.
func TestExport_RefusesTheDatabaseFile(t *testing.T) {
	dir := t.TempDir()
	dbPath := newExportDB(t, dir)
	before, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	targets := []string{dbPath}
	if runtime.GOOS != "windows" {
		link := filepath.Join(dir, "link.csv")
		if err := os.Symlink(dbPath, link); err != nil {
			t.Fatal(err)
		}
		targets = append(targets, link)
	}
	for _, target := range targets {
		stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
		err := ExecuteWith([]string{"export", target, "--file", dbPath, "--format", "csv"}, stdout, stderr)
		if err == nil || !strings.Contains(err.Error(), "is the database file") {
			t.Fatalf("export to %s: error %v, want a refusal", target, err)
		}
		if after, err := os.ReadFile(dbPath); err != nil || !bytes.Equal(after, before) {
			t.Fatalf("export to %s changed the database file (error %v)", target, err)
		}
	}
}

// TestCheckExportTarget_WALFiles refuses an export to a WAL file of the
// database: the file holds committed rows that the database file does not.
func TestCheckExportTarget_WALFiles(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "fin.tdb")
	for _, name := range []string{dbPath, dbPath + ".wal", dbPath + ".wal.checkpoint", dbPath + ".wal.recovery", filepath.Join(dir, "other.csv")} {
		if err := os.WriteFile(name, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, target := range []string{dbPath, dbPath + ".wal", dbPath + ".wal.checkpoint", dbPath + ".wal.recovery"} {
		if err := checkExportTarget(target, dbPath); err == nil {
			t.Errorf("checkExportTarget(%s) = nil, want a refusal", target)
		}
	}
	for _, target := range []string{filepath.Join(dir, "other.csv"), filepath.Join(dir, "new.csv")} {
		if err := checkExportTarget(target, dbPath); err != nil {
			t.Errorf("checkExportTarget(%s) = %v, want nil", target, err)
		}
	}
}
