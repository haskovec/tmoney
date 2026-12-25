package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// checkOnlyFiles fails the test when dir holds other entries than names: a
// save must not leave its temporary file.
func checkOnlyFiles(t *testing.T, dir string, names ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if strings.Join(got, "|") != strings.Join(names, "|") {
		t.Errorf("%s holds %q, want %q", dir, got, names)
	}
}

// checkLastFile fails the test when the config at path does not have want as
// its last file.
func checkLastFile(t *testing.T, path, want string) {
	t.Helper()
	cfg, err := LoadFrom(path)
	if err != nil {
		t.Fatalf("LoadFrom(%s): %v", path, err)
	}
	if cfg.LastFile != want {
		t.Errorf("the last file in %s = %q, want %q", path, cfg.LastFile, want)
	}
}

// checkMode fails the test when the permissions of path are not want. Windows
// has no such permissions.
func checkMode(t *testing.T, path string, want fs.FileMode) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("the mode of %s = %o, want %o", path, got, want)
	}
}

// TestSave_IsPrivate: only the user can read a new config file and its new
// folder, and a file that others could read becomes private.
func TestSave_IsPrivate(t *testing.T) {
	enableSave(t)
	path := filepath.Join(t.TempDir(), "tmoney", "config.json")
	cfg := &Config{LastFile: "/data/a.tdb", path: path}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	checkMode(t, filepath.Dir(path), 0o700)
	checkMode(t, path, 0o600)

	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	checkMode(t, path, 0o600)
}

// TestSave_AtTheSameTime: saves that run at the same time, as in two tmoney
// processes, each succeed, and the file is always one complete config. With
// one fixed temporary name, a rename could find the file gone, or give the
// name to a mix of two configs.
func TestSave_AtTheSameTime(t *testing.T) {
	enableSave(t)
	path := filepath.Join(t.TempDir(), "config.json")
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			// Lengths differ, so a mix of two configs does not parse.
			cfg := &Config{LastFile: strings.Repeat(fmt.Sprint(i), 1+i*500), path: path}
			for range 25 {
				if err := cfg.Save(); err != nil {
					t.Errorf("Save: %v", err)
				}
				if _, err := LoadFrom(path); err != nil {
					t.Errorf("LoadFrom: %v", err)
				}
			}
		})
	}
	wg.Wait()
	checkOnlyFiles(t, filepath.Dir(path), "config.json")
}

// faultyTemp is a temporary file whose steps fail with the errors that are
// set. It records the steps.
type faultyTemp struct {
	*os.File
	writeErr, syncErr, closeErr error
	steps                       []string
}

func (f *faultyTemp) Write(p []byte) (int, error) {
	f.steps = append(f.steps, "write")
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return f.File.Write(p)
}

func (f *faultyTemp) Sync() error {
	f.steps = append(f.steps, "sync")
	return f.syncErr
}

func (f *faultyTemp) Close() error {
	f.steps = append(f.steps, "close")
	return errors.Join(f.File.Close(), f.closeErr)
}

// TestSave_FailedStepKeepsTheOldFile: when the write, the sync or the close
// fails, Save returns the error, the old config stays, and no temporary file
// is left. With no failure, the data is synced before the close.
func TestSave_FailedStepKeepsTheOldFile(t *testing.T) {
	enableSave(t)
	errDisk := errors.New("no space left on device")
	for _, tc := range []struct {
		name  string
		fault faultyTemp
		want  error
		steps string
	}{
		{"none", faultyTemp{}, nil, "write sync close"},
		{"write", faultyTemp{writeErr: errDisk}, errDisk, "write close"},
		{"sync", faultyTemp{syncErr: errDisk}, errDisk, "write sync close"},
		{"close", faultyTemp{closeErr: errDisk}, errDisk, "write sync close"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			if err := (&Config{LastFile: "/data/old.tdb", path: path}).Save(); err != nil {
				t.Fatal(err)
			}
			original := createTemp
			t.Cleanup(func() { createTemp = original })
			createTemp = func(dir, pattern string) (tempFile, error) {
				f, err := os.CreateTemp(dir, pattern)
				tc.fault.File = f
				return &tc.fault, err
			}

			err := (&Config{LastFile: "/data/new.tdb", path: path}).Save()
			if !errors.Is(err, tc.want) {
				t.Errorf("Save: %v, want %v", err, tc.want)
			}
			if got := strings.Join(tc.fault.steps, " "); got != tc.steps {
				t.Errorf("steps = %q, want %q", got, tc.steps)
			}
			want := "/data/old.tdb"
			if tc.want == nil {
				want = "/data/new.tdb"
			}
			checkLastFile(t, path, want)
			checkOnlyFiles(t, filepath.Dir(path), "config.json")
		})
	}
}

// symlink makes a link, or skips the test where the system refuses one.
func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
}

// TestSave_KeepsALink: a config.json that is a link to a file in another
// folder stays a link, and the file at its end gets the config, also when
// that file does not exist yet.
func TestSave_KeepsALink(t *testing.T) {
	enableSave(t)
	for _, tc := range []struct {
		name     string
		target   string // relative to the folder "tmoney"
		absolute bool
		exists   bool
	}{
		{name: "relative", target: "../dotfiles/tmoney.json", exists: true},
		{name: "absolute", target: "../dotfiles/tmoney.json", absolute: true, exists: true},
		{name: "relative, no file yet", target: "../dotfiles/tmoney.json"},
		{name: "absolute, no file yet", target: "../dotfiles/tmoney.json", absolute: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			dir, dotfiles := filepath.Join(root, "tmoney"), filepath.Join(root, "dotfiles")
			for _, d := range []string{dir, dotfiles} {
				if err := os.Mkdir(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			real := filepath.Join(dotfiles, "tmoney.json")
			if tc.exists {
				if err := os.WriteFile(real, []byte("{}"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			target := tc.target
			if tc.absolute {
				target = real
			}
			link := filepath.Join(dir, "config.json")
			symlink(t, target, link)

			if err := (&Config{LastFile: "/data/a.tdb", path: link}).Save(); err != nil {
				t.Fatalf("Save: %v", err)
			}
			if got, err := os.Readlink(link); err != nil || got != target {
				t.Errorf("the link points at %q (%v), want %q", got, err, target)
			}
			checkLastFile(t, real, "/data/a.tdb")
			checkMode(t, real, 0o600)
			checkOnlyFiles(t, dir, "config.json")
			checkOnlyFiles(t, dotfiles, "tmoney.json")
		})
	}
}

// TestSave_BadLinkIsAnError: a link that has no file at its end that Save can
// write (links in a loop, a missing folder, a folder) gives an error, and
// stays.
func TestSave_BadLinkIsAnError(t *testing.T) {
	enableSave(t)
	for _, target := range []string{"config.json", filepath.Join("gone", "x.json"), "."} {
		t.Run(target, func(t *testing.T) {
			dir := t.TempDir()
			link := filepath.Join(dir, "config.json")
			symlink(t, target, link)
			if err := (&Config{path: link}).Save(); err == nil {
				t.Error("Save gave no error")
			}
			if got, err := os.Readlink(link); err != nil || got != target {
				t.Errorf("the link points at %q (%v), want %q", got, err, target)
			}
			checkOnlyFiles(t, dir, "config.json")
		})
	}
}
