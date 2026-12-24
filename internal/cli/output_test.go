package cli

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/haskovec/tmoney/internal/backup"
	"github.com/haskovec/tmoney/internal/cli/cmdutil"
)

// A command dropped the errors of its prints, so a report to a full disk
// ended with exit 0 and a file that was cut off (MED-23).

// cutWriter takes room bytes, and then fails as a full disk does.
type cutWriter struct {
	bytes.Buffer
	room int
}

func (c *cutWriter) Write(p []byte) (int, error) {
	n := min(len(p), c.room-c.Len())
	c.Buffer.Write(p[:n])
	if n < len(p) {
		return n, syscall.ENOSPC
	}
	return n, nil
}

// postedFile is an autoPostFile whose due schedules are posted.
func postedFile(t *testing.T) string {
	t.Helper()
	path, _ := autoPostFile(t)
	if _, stderr, err := runCommand(t, "-f", path, "transfer", "link", "--confirm"); err != nil || stderr != postNotice {
		t.Fatalf("error = %v, stderr = %q; want the auto-post", err, stderr)
	}
	return path
}

// Each command that only reads fails when its output is cut off, at its start
// or at its last byte, and not when the output just fits.
func TestReadCommands_FailOnACutOutput(t *testing.T) {
	path := postedFile(t)
	for _, args := range [][]string{
		{"version"},
		{"theme", "list"},
		{"account", "list"},
		{"account", "show", "Cedar Checking"},
		{"category", "list"},
		{"transaction", "list", "--account", "Cedar Checking"},
		{"scheduled", "list"},
		{"security", "list"},
		{"price", "list", "ACME"},
		{"price", "cleanup"},
		{"investment", "list", "--account", "Cedar HSA"},
		{"investment", "actions"},
		{"report", "net-worth"},
		{"report", "holdings"},
		{"report", "allocation"},
		{"account", "delete", "Birch Brokerage"}, // a preview
		{"db", "list-backups"},
		{"account", "--help"},
	} {
		t.Run(strings.Join(args[:min(2, len(args))], " "), func(t *testing.T) {
			run := func(room int) (string, error) {
				out := &cutWriter{room: room}
				err := ExecuteWith(append([]string{"-f", path}, args...), out, io.Discard)
				return out.String(), err
			}
			full, err := run(1 << 20)
			if err != nil || full == "" {
				t.Fatalf("error = %v, output = %q; want an output", err, full)
			}
			for _, room := range []int{0, len(full) - 1} {
				got, err := run(room)
				outErr, ok := errors.AsType[*cmdutil.OutputError](err)
				if !ok || outErr.Saved || !errors.Is(err, syscall.ENOSPC) {
					t.Errorf("with room for %d of %d bytes: error = %v, want an output that is not complete", room, len(full), err)
				}
				if len(got) != room {
					t.Errorf("with room for %d bytes: %d bytes written", room, len(got))
				}
			}
			if _, err := run(len(full)); err != nil {
				t.Errorf("an output that just fits: error = %v", err)
			}
		})
	}
}

// A command that writes data does its work also when its output fails. It
// fails, and says that the change is saved. The count of a case is of what the
// change adds to, so it must grow by one; a reindex adds nothing.
func TestWriteCommands_SayThatTheChangeIsSaved(t *testing.T) {
	rows := func(table string) func(*testing.T, string) int {
		return func(t *testing.T, path string) int { return len(fileRows(t, path)[table]) }
	}
	files := func(pattern string) func(*testing.T, string) int {
		return func(_ *testing.T, path string) int {
			found, _ := filepath.Glob(filepath.Join(filepath.Dir(path), pattern))
			return len(found)
		}
	}
	for _, tc := range []struct {
		args  []string
		count func(*testing.T, string) int
	}{
		{[]string{"transaction", "add", "--account", "Cedar Checking", "--amount=-7.50", "--date", "2024-01-02"}, rows("transactions")},
		{[]string{"category", "add", "--name", "Fictional Snacks", "--type", "expense"}, rows("categories")},
		{[]string{"investment", "deposit", "--account", "Cedar HSA", "--amount", "25", "--date", "2024-01-02"}, rows("investment_transactions")},
		{[]string{"export", "DIR/out.csv"}, files("out.csv")},
		{[]string{"db", "create", "DIR/new.tdb"}, files("new.tdb")},
		{[]string{"db", "backup"}, files("*" + backup.ManualBackupInfix + "*")},
		{[]string{"db", "restore", "DIR/good.tdb"}, files("*backup*")}, // the safety backup
		{[]string{"db", "reindex"}, nil},
	} {
		t.Run(strings.Join(tc.args[:2], " "), func(t *testing.T) {
			path := postedFile(t)
			args := []string{"-f", path}
			for _, arg := range tc.args {
				args = append(args, strings.Replace(arg, "DIR", filepath.Dir(path), 1))
			}
			content, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(filepath.Dir(path), "good.tdb"), content, 0o600); err != nil {
				t.Fatal(err)
			}
			before := 0
			if tc.count != nil {
				before = tc.count(t, path)
			}
			err = ExecuteWith(args, &cutWriter{}, io.Discard)
			if outErr, ok := errors.AsType[*cmdutil.OutputError](err); !ok || !outErr.Saved {
				t.Errorf("error = %v, want one that says that the change is saved", err)
			}
			if tc.count == nil {
				return
			}
			if after := tc.count(t, path); after != before+1 {
				t.Errorf("the count went from %d to %d, want one more", before, after)
			}
		})
	}
}

// A command that saves nothing does not say that a change is saved, also when
// its open auto-posted.
func TestWriteCommand_ThatSavedNothingDoesNotSaySaved(t *testing.T) {
	path, _ := autoPostFile(t)
	err := ExecuteWith([]string{"-f", path, "transfer", "link", "--confirm"}, &cutWriter{}, io.Discard)
	if outErr, ok := errors.AsType[*cmdutil.OutputError](err); !ok || outErr.Saved {
		t.Errorf("error = %v, want only an output that is not complete", err)
	}
}

func TestExit(t *testing.T) {
	broken := &os.PathError{Op: "write", Path: "/dev/stdout", Err: syscall.EPIPE}
	for _, tc := range []struct {
		name   string
		err    error
		code   int
		stderr string
	}{
		{"success", nil, 0, ""},
		{"a failure", errors.New("no such account"), 1, "Error: no such account\n"},
		{"a full disk", &cmdutil.OutputError{Err: syscall.ENOSPC}, 1, "Error: the output is not complete: " + syscall.ENOSPC.Error() + "\n"},
		{"the reader went away", &cmdutil.OutputError{Err: broken}, 141, ""},
		{"the reader went away after a save", &cmdutil.OutputError{Saved: true, Err: broken}, 1,
			"Error: the change is saved, but the output is not complete: " + broken.Error() + ". Do not run the command again\n"},
	} {
		var stderr bytes.Buffer
		if code := Exit(tc.err, &stderr); code != tc.code || stderr.String() != tc.stderr {
			t.Errorf("%s: Exit = %d, stderr %q; want %d, %q", tc.name, code, stderr.String(), tc.code, tc.stderr)
		}
	}
}

// The reader of the output goes away before the command prints. SIGPIPE ended
// the process at its first print: a command that wrote data then made no
// auto-backup and gave no message.
func TestBrokenPipe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no SIGPIPE on Windows")
	}
	path, _ := autoPostFile(t)
	backups := func(path string) int {
		found, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "*"+backup.AutoBackupInfix+"*"))
		return len(found)
	}
	run := func(args ...string) (code int, stderr string) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		_ = r.Close()
		defer w.Close()
		var errOut bytes.Buffer
		cmd := cliChild(t, append([]string{"-f", path}, args...)...)
		cmd.Stdout, cmd.Stderr = w, &errOut
		_ = cmd.Run()
		return cmd.ProcessState.ExitCode(), errOut.String()
	}
	if code, stderr := run("account", "list"); code != 141 || stderr != dueNotice {
		t.Errorf("account list: exit %d, stderr %q; want 141 and only the due notice", code, stderr)
	}
	code, stderr := run("category", "add", "--name", "Fictional Snacks", "--type", "expense")
	if code != 1 || !strings.Contains(stderr, "Error: the change is saved, but the output is not complete: ") {
		t.Errorf("category add: exit %d, stderr %q; want 1 and that the change is saved", code, stderr)
	}
	if n := backups(path); n != 1 {
		t.Errorf("%d auto-backups, want one", n)
	}

	// `2>&1 | true`: the notice of the auto-post is the first write, before
	// the command writes its data.
	path, _ = autoPostFile(t)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	defer w.Close()
	cmd := cliChild(t, "-f", path, "category", "add", "--name", "Fictional Snacks", "--type", "expense")
	cmd.Stdout, cmd.Stderr = w, w
	_ = cmd.Run()
	if code := cmd.ProcessState.ExitCode(); code != 1 {
		t.Errorf("stderr gone too: exit %d (%s), want 1", code, cmd.ProcessState)
	}
	if n := backups(path); n != 1 {
		t.Errorf("stderr gone too: %d auto-backups, want one", n)
	}
	if !slices.ContainsFunc(fileRows(t, path)["categories"], func(row string) bool { return strings.Contains(row, "Fictional Snacks") }) {
		t.Error("stderr gone too: the category is not on file")
	}
}
