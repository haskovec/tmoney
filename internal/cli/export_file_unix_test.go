//go:build unix

package cli

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestWriteExportFile_InPlace writes an export to a named pipe, which cannot
// take a rename: the export goes to the pipe itself, the pipe stays a pipe,
// and a close that fails returns its error.
func TestWriteExportFile_InPlace(t *testing.T) {
	for _, fault := range []exportFault{faultNone, faultClose} {
		dir := t.TempDir()
		fifo := filepath.Join(dir, "out.csv")
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Skipf("mkfifo: %v", err)
		}
		swapOpenExportFile(t, fault, 0)

		read := make(chan []byte)
		go func() {
			f, err := os.Open(fifo)
			if err != nil {
				read <- nil
				return
			}
			defer f.Close()
			b, _ := io.ReadAll(f)
			read <- b
		}()

		content := []byte(strings.Repeat("2024-03-01,Checking,-50.00\n", 400))
		err := writeExportFile(fifo, func(w io.Writer) error {
			_, err := w.Write(content)
			return err
		})
		var got []byte
		select {
		case got = <-read:
		case <-time.After(10 * time.Second):
			t.Fatal("the export did not write to the pipe")
		}

		if fault == faultClose {
			if !errors.Is(err, errCloseFault) {
				t.Fatalf("error %v, want one that wraps %v", err, errCloseFault)
			}
		} else if err != nil {
			t.Fatalf("error %v, want none", err)
		}
		if !bytes.Equal(got, content) {
			t.Fatalf("the pipe got %d bytes, want %d", len(got), len(content))
		}
		info, err := os.Lstat(fifo)
		if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
			t.Fatalf("the pipe is gone (error %v)", err)
		}
		if names := partialFiles(t, dir); len(names) > 0 {
			t.Fatalf("partial files left: %v", names)
		}
	}
}

// TestExport_DeviceFullIsAnError exports to /dev/full, which refuses each
// write with ENOSPC. The CSV export fits in the 4 KiB buffer of the CSV
// writer, so before HIGH-30 the error came only with the flush that WriteCSV
// ran after it returned: the export printed EXPORT COMPLETE and returned no
// error. It must fail, and must not delete the device.
func TestExport_DeviceFullIsAnError(t *testing.T) {
	const full = "/dev/full"
	if _, err := os.Stat(full); err != nil {
		t.Skipf("%s: %v", full, err)
	}
	dbPath := newExportDB(t, t.TempDir())
	for _, format := range []string{"csv", "qif"} {
		stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
		err := ExecuteWith([]string{"export", full, "--file", dbPath, "--format", format}, stdout, stderr)
		if !errors.Is(err, syscall.ENOSPC) {
			t.Errorf("%s: error %v, want one that wraps ENOSPC", format, err)
		}
		if strings.Contains(stdout.String(), "EXPORT COMPLETE") {
			t.Errorf("%s: a failed export printed a summary:\n%s", format, stdout)
		}
		if _, err := os.Stat(full); err != nil {
			t.Fatalf("%s: %v", full, err)
		}
	}
}
