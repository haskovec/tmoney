// Package configtest helps the tests of other packages to use the config file.
package configtest

import (
	"testing"

	"github.com/haskovec/tmoney/internal/config"
)

// EnableSave lets config.Save write to disk until the test ends. Use it only
// in a test that needs the file, and set XDG_CONFIG_HOME to a temp folder
// first: without that, the test writes to the user's real config.
func EnableSave(t testing.TB) {
	t.Helper()
	previous := config.SetSaveEnabled(true)
	t.Cleanup(func() { config.SetSaveEnabled(previous) })
}
