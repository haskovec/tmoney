//go:build unix

package config

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestSave_KeepsAFileThatIsNotRegular: Save gives an error for a config path
// that is a pipe or a device, and does not replace it with a file.
func TestSave_KeepsAFileThatIsNotRegular(t *testing.T) {
	enableSave(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Skipf("no named pipes here: %v", err)
	}
	if err := (&Config{path: path}).Save(); err == nil {
		t.Error("Save gave no error")
	}
	if info, err := os.Lstat(path); err != nil || info.Mode()&fs.ModeNamedPipe == 0 {
		t.Errorf("the pipe is now %v (%v)", info, err)
	}
	checkOnlyFiles(t, dir, "config.json")
}
