package applog

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"testing/quick"
	"unicode/utf8"
)

// TestAppend_OneLineForAnyText: any category and message, with line breaks,
// escape sequences or bytes that are not UTF-8, give one line of printable
// text.
func TestAppend_OneLineForAnyText(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	path, err := LogPath()
	if err != nil {
		t.Fatal(err)
	}
	check := func(category, message string) bool {
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
		if err := Append(category, message); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		line, ok := strings.CutSuffix(string(data), "\n")
		return ok && utf8.ValidString(line) && !strings.ContainsFunc(line, func(r rune) bool { return !strconv.IsPrint(r) })
	}
	raw := func(category, message []byte) bool { return check(string(category), string(message)) }
	for _, f := range []any{check, raw} {
		if err := quick.Check(f, &quick.Config{MaxCount: 300}); err != nil {
			t.Error(err)
		}
	}
	if !check("a\nb", "x\r\n2026-01-01T00:00:00Z [theme] false entry\x1b[2J\u2028\u202e\xff") {
		t.Error("the entry is not one line of printable text")
	}
}

// TestOneLine: printable text stays as it is, and the rest becomes an escape.
func TestOneLine(t *testing.T) {
	for in, want := range map[string]string{
		"":                           "",
		`C:\data\it's "é" 日本 ✓.toml`: `C:\data\it's "é" 日本 ✓.toml`,
		"a\r\nb\tc":                  `a\r\nb\tc`,
		"\x1b[31m\x00\u0085":         `\x1b[31m\x00\u0085`,
		"\u2028\u202e":               `\u2028\u202e`,
		"\xff\ufffd":                 `\xff` + "\ufffd",
	} {
		if got := oneLine(in); got != want {
			t.Errorf("oneLine(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestAppend_IsPrivate: only the user can read a new log and its new folder,
// and a log that others could read becomes private and keeps its entries.
func TestAppend_IsPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no such permissions")
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	path, err := LogPath()
	if err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Errorf("the mode of the log = %o, want 600", got)
		}
	}
	if err := Append("test", "first"); err != nil {
		t.Fatal(err)
	}
	check()
	if info, err := os.Stat(filepath.Dir(path)); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the folder of the log: %v, %v; want mode 700", info, err)
	}

	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Append("test", "second"); err != nil {
		t.Fatal(err)
	}
	check()
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "first") || !strings.Contains(string(data), "second") {
		t.Errorf("the log = %q (%v), want both entries", data, err)
	}
}
