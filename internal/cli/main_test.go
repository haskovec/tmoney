package cli

import (
	"bytes"
	"path/filepath"
	"slices"
	"testing"
)

// A run with no arguments starts the TUI on the default file in the home
// folder. The test has its own home and config folder and does not run the
// TUI (stubRunProgram). Before, it ran the real launch when stdin was not a
// terminal: the launch read the user's config, so it opened the user's last
// file (or made one in the real home folder) and ran the TUI on it.
func TestRun_NoArgs(t *testing.T) {
	home, work := isolateHome(t)
	opened := stubRunProgram(t)

	if err := ExecuteWith([]string{}, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatalf("ExecuteWith(): %v", err)
	}
	if want := filepath.Join(home, "Documents", "TMoney", "default.tdb"); !slices.Equal(*opened, []string{want}) {
		t.Errorf("the TUI opened %q, want [%q]", *opened, want)
	}
	assertEmptyFolder(t, work)
}

// A file argument starts the TUI on that file, made when it is not there.
// Before, the test made some-file.tdb in the package folder when stdin was
// not a terminal.
func TestRun_UnknownArgs(t *testing.T) {
	_, work := isolateHome(t)
	opened := stubRunProgram(t)

	if err := ExecuteWith([]string{"some-file.tdb"}, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatalf("ExecuteWith(some-file.tdb): %v", err)
	}
	if want := filepath.Join(work, "some-file.tdb"); !slices.Equal(*opened, []string{want}) {
		t.Errorf("the TUI opened %q, want [%q]", *opened, want)
	}
}
