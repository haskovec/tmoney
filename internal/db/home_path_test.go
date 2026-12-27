package db

import (
	"errors"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/quick"
)

// TestHomePath: DuckDB expands a leading "~" to the home folder, but the os
// calls on the path (the checks of Open, Create and the reopen, and every
// backup) do not. A handle on "~/x.tdb" must therefore hold the expanded path,
// or Create failed at its reopen and left the new file in the home folder.
func TestHomePath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	want := filepath.Join(home, "fictional-home.tdb")

	database, err := Create(t.Context(), "~/fictional-home.tdb")
	if err != nil {
		t.Fatalf("Create(~/...) error = %v", err)
	}
	if got := database.Path(); got != want {
		t.Errorf("Path() = %q, want %q", got, want)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("no database at %s: %v", want, err)
	}

	database, err = Open(t.Context(), "~/fictional-home.tdb")
	if err != nil {
		t.Fatalf("Open(~/...) error = %v", err)
	}
	defer func() { _ = database.Close() }()
	if got := database.Path(); got != want {
		t.Errorf("Path() after Open = %q, want %q", got, want)
	}
}

// TestTildeUserPath: DuckDB expands any leading "~", also in "~user/x", but the
// os reads "~user" as a folder in the working folder. Create must make the file
// there, where every os call on the path looks, and nothing in the home folder.
func TestTildeUserPath(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Chdir(work)
	if err := os.Mkdir("~fictional", 0o755); err != nil {
		t.Fatal(err)
	}

	database, err := Create(t.Context(), "~fictional/new.tdb")
	if err != nil {
		t.Fatalf("Create(~fictional/new.tdb) error = %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(work, "~fictional", "new.tdb")); err != nil {
		t.Errorf("no database in the working folder's ~fictional: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Dir(home)); len(entries) > 0 {
		for _, e := range entries {
			if e.Name() == filepath.Base(home)+"fictional" {
				t.Errorf("Create wrote %s next to the home folder", e.Name())
			}
		}
	}
}

// homePathCase is a path for TestExpandHome_Property: a prefix that tests
// each branch of the rule, then segments, with the home folder known or not.
type homePathCase struct {
	Path      string
	HomeKnown bool
}

// Generate makes a path from a prefix and up to four segments. The segments
// can hold "~", "." and "..", so a "~" in the middle of a path and a home
// folder left by ".." come up.
func (homePathCase) Generate(r *rand.Rand, _ int) reflect.Value {
	sep := string(filepath.Separator)
	prefixes := []string{"", "~", "~/", "~" + sep, "~fictional/", "~~/", "~.", "./~/", "a~/", sep + "abs" + sep + "~" + sep, ".", ".."}
	segments := []string{"x.tdb", "~", "~y", ".", "..", "a b", "data", "statement.qif"}
	path := prefixes[r.Intn(len(prefixes))]
	for range r.Intn(5) {
		if path != "" && !strings.HasSuffix(path, "/") && !strings.HasSuffix(path, sep) {
			path += sep
		}
		path += segments[r.Intn(len(segments))]
	}
	return reflect.ValueOf(homePathCase{Path: path, HomeKnown: r.Intn(4) != 0})
}

// TestExpandHome_Property checks ExpandHome against its rule, for random
// paths with the home folder known or not:
//   - a path that does not start with "~" is not changed;
//   - "~" alone or before a separator is the home folder; with no home
//     folder it is refused with a *HomeUnknownError that names the path;
//   - any other "~..." gets "./" in front, so it names the same file for
//     the os (the same path after filepath.Clean);
//   - a result never starts with "~", and a second expand does not change it.
func TestExpandHome_Property(t *testing.T) {
	home := filepath.Join(t.TempDir(), "fictional-home")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	check := func(c homePathCase) bool {
		if c.HomeKnown {
			_ = os.Setenv("HOME", home)
			_ = os.Setenv("USERPROFILE", home)
		} else {
			_ = os.Setenv("HOME", "")
			_ = os.Setenv("USERPROFILE", "")
		}
		got, err := ExpandHome(c.Path)

		rest, tilde := strings.CutPrefix(c.Path, "~")
		atHome := tilde && (rest == "" || rest[0] == '/' || rest[0] == filepath.Separator)
		switch {
		case !tilde:
			if err != nil || got != c.Path {
				t.Errorf("ExpandHome(%q) = %q, %v; want the path as it is", c.Path, got, err)
				return false
			}
		case atHome && !c.HomeKnown:
			unknown, ok := errors.AsType[*HomeUnknownError](err)
			if !ok || unknown.Path != c.Path || got != "" {
				t.Errorf("ExpandHome(%q) with no home = %q, %v; want a *HomeUnknownError for the path", c.Path, got, err)
				return false
			}
			return true
		case atHome:
			if err != nil || got != filepath.Join(home, rest) {
				t.Errorf("ExpandHome(%q) = %q, %v; want %q", c.Path, got, err, filepath.Join(home, rest))
				return false
			}
		default:
			if err != nil || got != "."+string(filepath.Separator)+c.Path || filepath.Clean(got) != filepath.Clean(c.Path) {
				t.Errorf("ExpandHome(%q) = %q, %v; want ./ in front", c.Path, got, err)
				return false
			}
		}
		if strings.HasPrefix(got, "~") {
			t.Errorf("ExpandHome(%q) = %q starts with ~", c.Path, got)
			return false
		}
		again, err := ExpandHome(got)
		if err != nil || again != got {
			t.Errorf("ExpandHome(ExpandHome(%q)) = %q, %v; want %q", c.Path, again, err, got)
			return false
		}
		return true
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 2000}); err != nil {
		t.Fatal(err)
	}
}

// TestHomeUnknown_MakesNoTildeFolder: with no home folder, a "~" path is
// refused before any write. Before, ExpandHome gave "./~/x.tdb", and Create
// made a folder "~" in the working folder and a new database in it.
func TestHomeUnknown_MakesNoTildeFolder(t *testing.T) {
	work := t.TempDir()
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
	t.Chdir(work)

	_, createErr := Create(t.Context(), "~/fictional.tdb")
	_, openErr := Open(t.Context(), "~/fictional.tdb")
	_, gateErr := HoldGate(t.Context(), "~/fictional.tdb", 0, nil)
	for name, err := range map[string]error{"Create": createErr, "Open": openErr, "HoldGate": gateErr} {
		if _, ok := errors.AsType[*HomeUnknownError](err); !ok {
			t.Errorf("%s(~/fictional.tdb) with no home: err = %v, want a *HomeUnknownError", name, err)
		}
	}
	entries, err := os.ReadDir(work)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		t.Errorf("the working folder has %s; want nothing", e.Name())
	}
}
