package cmdutil

import (
	"io"
	"path/filepath"
	"testing"

	"github.com/haskovec/tmoney/internal/config"
	"github.com/haskovec/tmoney/internal/config/configtest"
	"github.com/haskovec/tmoney/internal/dbtest"
)

// TestOpenForRead_RecordsThePathOfTheOpenFile: OpenForRead keeps the path
// of the file that it opened as the last file, so a "~" path that reaches it
// as typed is kept expanded, as db.OpenWaiting reads it. The root command
// expands --file first; this pins the rule for a caller that does not.
func TestOpenForRead_RecordsThePathOfTheOpenFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Chdir(t.TempDir())
	configtest.EnableSave(t)
	database, path := dbtest.NewFileIn(t, home, "fin.tdb")
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	opened, _, err := OpenForRead(t.Context(), "~/fin.tdb", io.Discard)
	if err != nil {
		t.Fatalf("OpenForRead(~/fin.tdb): %v", err)
	}
	if err := opened.Close(); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LastFile != path {
		t.Errorf("the config's last file = %q, want %q", cfg.LastFile, path)
	}
}
