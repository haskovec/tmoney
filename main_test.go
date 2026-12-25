package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/haskovec/tmoney/internal/config"
	"github.com/haskovec/tmoney/internal/dbtest"
)

// runMainEnv, when set to "1" in the environment of the test binary, makes
// TestMain run main with the binary's arguments instead of the tests.
const runMainEnv = "TMONEY_TEST_RUN_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(runMainEnv) == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

// TestMain_SavesTheConfig: config.Save does nothing until main turns it on,
// so a main that does not would lose the last file and each setting, and no
// other test would see it.
func TestMain_SavesTheConfig(t *testing.T) {
	database, path := dbtest.NewFile(t, "fin.tdb")
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	cmd := exec.Command(os.Args[0], "-f", path, "account", "list")
	cmd.Env = append(os.Environ(),
		runMainEnv+"=1",
		"HOME="+home,
		"USERPROFILE="+home,
		"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("tmoney account list: %v\n%s", err, out)
	}
	cfg, err := config.LoadFrom(filepath.Join(home, ".config", "tmoney", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LastFile != path {
		t.Errorf("the last file in the config = %q, want %q", cfg.LastFile, path)
	}
}
