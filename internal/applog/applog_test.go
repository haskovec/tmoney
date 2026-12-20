package applog

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestLogPath_XDGConfigHome verifies the log path follows XDG when
// $XDG_CONFIG_HOME is set, mirroring config.Dir().
func TestLogPath_XDGConfigHome(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmp)

	got, err := LogPath()
	if err != nil {
		t.Fatalf("LogPath() error: %v", err)
	}
	want := filepath.Join(tmp, "tmoney", "log.txt")
	if got != want {
		t.Errorf("LogPath() = %q, want %q", got, want)
	}
}

// TestLogPath_Default verifies the fallback to $HOME/.config/tmoney/log.txt
// when XDG_CONFIG_HOME is unset.
func TestLogPath_Default(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "")
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir() error: %v", err)
	}

	got, err := LogPath()
	if err != nil {
		t.Fatalf("LogPath() error: %v", err)
	}
	want := filepath.Join(home, ".config", "tmoney", "log.txt")
	if got != want {
		t.Errorf("LogPath() = %q, want %q", got, want)
	}
}

// TestLogTheme_AppendsEntries — TH-030 acceptance test. Two issues
// written in sequence both end up on disk with timestamped lines.
func TestLogTheme_AppendsEntries(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmp)

	if err := Append("theme", "first issue"); err != nil {
		t.Fatalf("Append() #1 error: %v", err)
	}
	if err := Append("theme", "second issue"); err != nil {
		t.Fatalf("Append() #2 error: %v", err)
	}

	path, err := LogPath()
	if err != nil {
		t.Fatalf("LogPath() error: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%q) error: %v", path, err)
	}

	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2; content:\n%s", len(lines), data)
	}

	for i, want := range []string{"first issue", "second issue"} {
		if !strings.Contains(lines[i], want) {
			t.Errorf("line %d = %q, missing %q", i, lines[i], want)
		}
		if !strings.Contains(lines[i], "[theme]") {
			t.Errorf("line %d = %q, missing [theme] category", i, lines[i])
		}
		// Timestamp at start of line must parse as RFC3339.
		ts, _, _ := strings.Cut(lines[i], " ")
		if _, err := time.Parse(time.RFC3339, ts); err != nil {
			t.Errorf("line %d timestamp %q not RFC3339: %v", i, ts, err)
		}
	}
}

// TestAppend_CreatesParentDir ensures Append() creates the tmoney
// config directory when it doesn't already exist (first-run case).
func TestAppend_CreatesParentDir(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmp)

	if err := Append("theme", "hello"); err != nil {
		t.Fatalf("Append() error: %v", err)
	}

	dir := filepath.Join(tmp, "tmoney")
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("tmoney dir not created: %v", err)
	}
}

// faultyLogFile records what is written to it, and fails the write or the
// close with its errors.
type faultyLogFile struct {
	got      strings.Builder
	writeErr error
	closeErr error
	closed   bool
}

func (f *faultyLogFile) Write(p []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return f.got.Write(p)
}

func (f *faultyLogFile) Close() error {
	f.closed = true
	return f.closeErr
}

// TestWriteLine_ReturnsWriteAndCloseErrors checks that a line whose write or
// close fails gives that error, the write error first, and that the file is
// closed in each case. Append ignored the error of its close before HIGH-30.
func TestWriteLine_ReturnsWriteAndCloseErrors(t *testing.T) {
	errWrite := errors.New("write: no space left on device")
	errClose := errors.New("close: input/output error")
	cases := []struct {
		writeErr, closeErr, want error
	}{
		{nil, nil, nil},
		{errWrite, nil, errWrite},
		{nil, errClose, errClose},
		{errWrite, errClose, errWrite},
	}
	for _, tc := range cases {
		f := &faultyLogFile{writeErr: tc.writeErr, closeErr: tc.closeErr}
		err := writeLine(f, "2026-01-01T00:00:00Z [test] line\n")
		if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
			t.Errorf("write %v, close %v: error %v, want %v", tc.writeErr, tc.closeErr, err, tc.want)
		}
		if !f.closed {
			t.Errorf("write %v, close %v: the file was not closed", tc.writeErr, tc.closeErr)
		}
		if tc.writeErr == nil && f.got.String() != "2026-01-01T00:00:00Z [test] line\n" {
			t.Errorf("the file got %q", f.got.String())
		}
	}
}
