// Package applog provides an append-only plain-text log file used to
// surface non-fatal issues (theme parse warnings, etc.) for the user
// to inspect after the fact. Each entry is a single line prefixed with
// an RFC3339 timestamp and a category tag.
//
// The file lives at $XDG_CONFIG_HOME/tmoney/log.txt (or
// $HOME/.config/tmoney/log.txt) so it sits alongside config.json.
package applog

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// LogPath returns the absolute path of the tmoney log file. It mirrors
// the XDG resolution used by config.Path so both files live in the same
// directory.
func LogPath() (string, error) {
	dir, err := configDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "log.txt"), nil
}

// Append writes one line to the log file: "<timestamp> [<category>] <message>\n".
// The parent directory is created on demand. The file is opened in
// append-only mode so concurrent writers don't truncate each other.
//
// The entry is always one line of printable text (see oneLine). Only the user
// can read the file, and a folder that Append makes: a message can name the
// user's files and accounts.
func Append(category, message string) error {
	path, err := LogPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}

	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	// An older tmoney made the log with mode 0644. Best effort: a network
	// share can refuse a chmod, and the entry is still worth the write.
	if info, err := f.Stat(); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o077 != 0 {
		_ = f.Chmod(0o600)
	}
	line := fmt.Sprintf("%s [%s] %s\n", time.Now().UTC().Format(time.RFC3339), oneLine(category), oneLine(message))
	return writeLine(f, line)
}

// oneLine returns s with each character that is not printable, and each byte
// that is not UTF-8, as its Go escape: a line break becomes \n, an escape
// character \x1b. A message can hold text from a theme file or a database, and
// a raw line break there could make a false entry, and a raw escape sequence
// could control the terminal that shows the log.
func oneLine(s string) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&b, `\x%02x`, s[0])
		case strconv.IsPrint(r):
			b.WriteRune(r)
		default:
			b.WriteString(strings.Trim(strconv.QuoteRune(r), "'"))
		}
		s = s[size:]
	}
	return b.String()
}

// writeLine writes line to f and closes f. It returns the error of the write,
// else the error of the close: a file system can report a failed write only
// at the close.
func writeLine(f io.WriteCloser, line string) error {
	_, err := io.WriteString(f, line)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// configDir resolves the tmoney config directory the same way
// config.Dir does. Duplicated here to avoid an import cycle: the log
// package is meant to be importable from anywhere, including config.
func configDir() (string, error) {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "tmoney"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "tmoney"), nil
}
