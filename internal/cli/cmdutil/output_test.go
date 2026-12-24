package cmdutil

import (
	"bytes"
	"errors"
	"io"
	"math/rand/v2"
	"os"
	"strings"
	"testing"
)

var errDiskFull = errors.New("fictional disk full")

// fullDisk takes room bytes, and then fails as a full disk does.
type fullDisk struct {
	bytes.Buffer
	room  int
	quiet bool // give no error for a short write, against the rule of io.Writer
}

func (d *fullDisk) Write(p []byte) (int, error) {
	n := min(len(p), d.room-d.Len())
	d.Buffer.Write(p[:n])
	if n < len(p) && !d.quiet {
		return n, errDiskFull
	}
	return n, nil
}

// Random prints to a disk with random room: the disk gets the start of the
// text with no hole, and Finish gives an error exactly when the text is longer
// than the room.
func TestOutput_Property(t *testing.T) {
	rng := rand.New(rand.NewPCG(23, 23))
	complete, cut := 0, 0
	for range 2000 {
		disk := &fullDisk{room: rng.IntN(60), quiet: rng.IntN(4) == 0}
		out := NewOutput(disk)
		var text strings.Builder
		for range rng.IntN(8) {
			part := strings.Repeat(string(rune('a'+rng.IntN(26))), rng.IntN(15))
			text.WriteString(part)
			_, _ = io.WriteString(out, part)
		}
		want := text.String()[:min(text.Len(), disk.room)]
		if disk.String() != want {
			t.Fatalf("the disk has %q, want %q", disk.String(), want)
		}
		wantErr := errDiskFull
		if disk.quiet {
			wantErr = io.ErrShortWrite
		}
		err := out.Finish(nil)
		if text.Len() <= disk.room {
			complete++
			if err != nil {
				t.Fatalf("Finish = %v for a complete output", err)
			}
		} else {
			cut++
			if _, ok := errors.AsType[*OutputError](err); !ok || !errors.Is(err, wantErr) {
				t.Fatalf("Finish = %v, want an OutputError of %v", err, wantErr)
			}
		}
	}
	if complete == 0 || cut == 0 {
		t.Errorf("%d complete and %d cut outputs, want some of each", complete, cut)
	}
}

func TestOutput_Finish(t *testing.T) {
	failure := errors.New("one or more tickers failed to update")
	for _, tc := range []struct {
		name     string
		saved    bool
		full     bool
		err      error
		want     string
		isOutput bool
	}{
		{name: "all good", want: ""},
		{name: "saved", saved: true, want: ""},
		{name: "the command failed", err: failure, want: failure.Error()},
		{name: "output failed", full: true, isOutput: true, want: "the output is not complete: fictional disk full"},
		{name: "output failed after a save", full: true, saved: true, isOutput: true,
			want: "the change is saved, but the output is not complete: fictional disk full. Do not run the command again"},
		{name: "the command returned the output error", full: true, err: errDiskFull, isOutput: true,
			want: "the output is not complete: fictional disk full"},
		{name: "both failed", full: true, saved: true, err: failure,
			want: "one or more tickers failed to update (and the output is not complete: fictional disk full)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			disk := &fullDisk{room: 100}
			if tc.full {
				disk.room = 2
			}
			out := NewOutput(disk)
			_, _ = io.WriteString(out, "a fictional line\n")
			if tc.saved {
				MarkSaved(out)
			}
			err := out.Finish(tc.err)
			got := ""
			if err != nil {
				got = err.Error()
			}
			if got != tc.want {
				t.Errorf("Finish = %q, want %q", got, tc.want)
			}
			if tc.err != nil && !errors.Is(err, tc.err) {
				t.Errorf("Finish = %v lost the error of the command", err)
			}
			if _, ok := errors.AsType[*OutputError](err); ok != tc.isOutput {
				t.Errorf("Finish = %T, want an OutputError: %v", err, tc.isOutput)
			}
		})
	}
}

// The pies of `report allocation` look for a terminal behind the output.
func TestOutputFile(t *testing.T) {
	for name, tc := range map[string]struct {
		w    io.Writer
		want *os.File
	}{
		"a file":                 {os.Stderr, os.Stderr},
		"the output of a file":   {NewOutput(os.Stderr), os.Stderr},
		"a buffer":               {&bytes.Buffer{}, nil},
		"the output of a buffer": {NewOutput(&bytes.Buffer{}), nil},
	} {
		if got, ok := OutputFile(tc.w); got != tc.want || ok != (tc.want != nil) {
			t.Errorf("%s: OutputFile = %v, %v", name, got, ok)
		}
	}
}
