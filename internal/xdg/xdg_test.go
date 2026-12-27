package xdg

import (
	"path/filepath"
	"testing"
)

// Each folder comes from its variable when that is an absolute path, and else
// from the home folder: a relative path is ignored, also a "~" that no shell
// expanded.
func TestFolders(t *testing.T) {
	home, set := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Chdir(t.TempDir())

	for _, folder := range []struct {
		name, env   string
		get         func() (string, error)
		sub, atHome string
	}{
		{"ConfigDir", "XDG_CONFIG_HOME", ConfigDir, "tmoney", filepath.Join(home, ".config", "tmoney")},
		{"CacheHome", "XDG_CACHE_HOME", CacheHome, "", filepath.Join(home, ".cache")},
	} {
		for value, want := range map[string]string{
			set:         filepath.Join(set, folder.sub),
			"":          folder.atHome,
			"config":    folder.atHome,
			"./config":  folder.atHome,
			"~/.config": folder.atHome,
		} {
			t.Run(folder.name+" "+value, func(t *testing.T) {
				t.Setenv(folder.env, value)
				if got, err := folder.get(); err != nil || got != want {
					t.Errorf("%s=%q: %q, %v; want %q", folder.env, value, got, err, want)
				}
			})
		}
	}
}

// With no home folder, only an absolute variable gives a folder.
func TestFolders_NoHome(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
	t.Setenv("XDG_CONFIG_HOME", "config")
	if got, err := ConfigDir(); err == nil {
		t.Errorf("ConfigDir() = %q, want an error", got)
	}
	set := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", set)
	if got, err := ConfigDir(); err != nil || got != filepath.Join(set, "tmoney") {
		t.Errorf("ConfigDir() = %q, %v; want the folder in %q", got, err, set)
	}
}
