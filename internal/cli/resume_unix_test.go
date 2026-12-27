//go:build unix

package cli

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/types"
)

// testResumeToken stands in for the token that a terminal with OSC 7577
// support sets in OSC7577_TOKEN.
const testResumeToken = "tmoneyTestToken_0123456789abcdef"

// resumeReport is one OSC 7577 report from the child's output.
type resumeReport struct {
	argv  []string
	clear bool
}

// resumeReports returns the OSC 7577 reports in out, in order. It fails the
// test on a report whose mac does not match testResumeToken.
func resumeReports(t *testing.T, out string) []resumeReport {
	t.Helper()
	var reports []resumeReport
	for rest := out; ; {
		i := strings.Index(rest, "\x1b]7577;")
		if i < 0 {
			return reports
		}
		rest = rest[i+len("\x1b]7577;"):]
		end := strings.IndexAny(rest, "\x07\x1b")
		if end < 0 {
			return reports // cut off; the next read has the rest
		}
		body := rest[:end]
		rest = rest[end:]

		signed, mac, ok := strings.Cut(body, ":mac=")
		if !ok {
			t.Fatalf("OSC 7577 report with no mac: %q", body)
		}
		sum := sha256.Sum256([]byte(signed + ":" + testResumeToken))
		if mac != hex.EncodeToString(sum[:]) {
			t.Fatalf("OSC 7577 report with a wrong mac: %q", body)
		}
		var r resumeReport
		for kv := range strings.SplitSeq(signed, ":") {
			k, v, _ := strings.Cut(kv, "=")
			switch k {
			case "clear":
				r.clear = v == "1"
			case "argv":
				for enc := range strings.SplitSeq(v, ",") {
					arg, err := base64.StdEncoding.DecodeString(enc)
					if err != nil {
						t.Fatalf("OSC 7577 argv element %q: %v", enc, err)
					}
					r.argv = append(r.argv, string(arg))
				}
			}
		}
		reports = append(reports, r)
	}
}

// linkTestBinary puts the test binary in a new folder, out of its go-build
// folder, which tmoney does not report (see tui.resumeExecutable), and
// returns its path there.
//
// It makes a hard link where it can (see linkOrCopy). On macOS, Gatekeeper
// scans each new executable before its first launch, one file at a time. A
// copy is a new file, so in a full `go test ./...` it waits behind the scans
// of every new test binary, and the TUI did not draw within startTUIOnPTY's
// 30s. A hard link is the binary that already runs, which Gatekeeper has
// already scanned.
func linkTestBinary(t *testing.T) string {
	t.Helper()
	// os.Executable resolves symlinks on Linux (/proc/self/exe), and gives
	// the path that ran on macOS. A folder with no symlink gives the same
	// path on both, so the report can be compared as text.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "tmoney")
	if err := linkOrCopy(os.Link, os.Args[0], bin); err != nil {
		t.Fatal(err)
	}
	return bin
}

// linkOrCopy makes dst a hard link to src with link. It copies src only when
// the file systems cannot hard-link it: across file systems (EXDEV), or on a
// file system with no hard links, as some FUSE, 9p and container mounts are
// (EPERM, EOPNOTSUPP, ENOTSUP). It returns any other link error, so that a
// fault does not hide behind a slower copy.
func linkOrCopy(link func(oldname, newname string) error, src, dst string) error {
	switch err := link(src, dst); {
	case err == nil:
		return nil
	case errors.Is(err, syscall.EXDEV), errors.Is(err, syscall.EPERM),
		errors.Is(err, syscall.EOPNOTSUPP), errors.Is(err, syscall.ENOTSUP):
	default:
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// TestLinkOrCopy_CopiesOnlyWhereNoHardLink: linkOrCopy hard-links where it
// can, copies where the file system cannot hard-link, and returns any other
// link error without a copy.
func TestLinkOrCopy_CopiesOnlyWhereNoHardLink(t *testing.T) {
	src := filepath.Join(t.TempDir(), "binary")
	if err := os.WriteFile(src, []byte("test binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	failWith := func(errno syscall.Errno) func(string, string) error {
		return func(oldname, newname string) error {
			return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: errno}
		}
	}

	t.Run("hard link", func(t *testing.T) {
		dst := filepath.Join(t.TempDir(), "tmoney")
		if err := linkOrCopy(os.Link, src, dst); err != nil {
			t.Fatalf("linkOrCopy: %v", err)
		}
		srcInfo, err := os.Stat(src)
		if err != nil {
			t.Fatal(err)
		}
		dstInfo, err := os.Stat(dst)
		if err != nil {
			t.Fatal(err)
		}
		if !os.SameFile(srcInfo, dstInfo) {
			t.Error("dst is not a hard link to src")
		}
	})

	for _, errno := range []syscall.Errno{syscall.EXDEV, syscall.EPERM, syscall.EOPNOTSUPP, syscall.ENOTSUP} {
		t.Run("copy on "+errno.Error(), func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "tmoney")
			if err := linkOrCopy(failWith(errno), src, dst); err != nil {
				t.Fatalf("linkOrCopy: %v", err)
			}
			got, err := os.ReadFile(dst)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != "test binary" {
				t.Errorf("copy = %q, want %q", got, "test binary")
			}
			info, err := os.Stat(dst)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm()&0o100 == 0 {
				t.Errorf("copy mode = %v, want it executable", info.Mode())
			}
		})
	}

	t.Run("other link error fails", func(t *testing.T) {
		dst := filepath.Join(t.TempDir(), "tmoney")
		err := linkOrCopy(failWith(syscall.EACCES), src, dst)
		if !errors.Is(err, syscall.EACCES) {
			t.Fatalf("linkOrCopy = %v, want EACCES", err)
		}
		if _, err := os.Stat(dst); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("dst after a failed link: stat err = %v, want it not to exist", err)
		}
	})
}

// In a terminal that supports OSC 7577, a resume opens the screen that its
// --resume value names, and tmoney reports the command that opens that file
// on that screen again. When the user quits, tmoney clears the record, so the
// terminal does not bring it back.
func TestTUI_ResumeReportsItsScreenAndClearsOnQuit(t *testing.T) {
	database, dbPath := dbtest.NewFile(t, "resume.tdb")
	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.ZeroMoney, types.MustParseDate("2020-01-01"))
	if err := account.NewService(account.NewRepository(database), database).Create(t.Context(), acct); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	file, err := filepath.Abs(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	bin := linkTestBinary(t)
	screen := "register/" + acct.ID.String()

	tui := startTUIOnPTY(t, dbPath, ptyOptions{
		bin:  bin,
		args: []string{"--resume", screen},
		env:  []string{"OSC7577_TOKEN=" + testResumeToken},
	})

	want := []string{bin, "-f", file, "--resume", screen}
	deadline := time.Now().Add(20 * time.Second)
	for {
		reports := resumeReports(t, tui.out.String())
		if n := len(reports); n > 0 && !reports[n-1].clear && strings.Join(reports[n-1].argv, "\x00") == strings.Join(want, "\x00") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no OSC 7577 report of %q within 20s; reports: %+v; stderr:\n%s", want, reports, tui.stderr)
		}
		time.Sleep(20 * time.Millisecond)
	}

	tui.send(t, "\x11") // ctrl+q: the user quits
	deadline = time.Now().Add(20 * time.Second)
	for {
		reports := resumeReports(t, tui.out.String())
		if n := len(reports); n > 0 && reports[n-1].clear {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no OSC 7577 clear within 20s of the quit; reports: %+v; stderr:\n%s", reports, tui.stderr)
		}
		time.Sleep(20 * time.Millisecond)
	}
	tui.waitExit(t, 20*time.Second)
	if code := tui.cmd.ProcessState.ExitCode(); code != 0 {
		t.Errorf("tmoney exited with code %d after a quit, want 0; stderr:\n%s", code, tui.stderr)
	}
}
