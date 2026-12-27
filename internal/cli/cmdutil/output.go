package cmdutil

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"
)

// Output is the stdout of a command. It keeps the first error of its writes,
// so a command need not check each print: Finish gives that error when the
// command ends. After an error it writes nothing more, so the output has no
// hole in it.
type Output struct {
	w     io.Writer
	err   error
	saved bool
}

// NewOutput returns the Output that writes to w.
func NewOutput(w io.Writer) *Output { return &Output{w: w} }

// Write writes p, or returns the first error of this Output.
func (o *Output) Write(p []byte) (int, error) {
	if o.err != nil {
		return 0, o.err
	}
	n, err := o.w.Write(p)
	if err == nil && n < len(p) {
		err = io.ErrShortWrite
	}
	o.err = err
	return n, err
}

// KeepRunningOnBrokenPipe makes a write to a stdout or stderr that nobody
// reads any more (`tmoney ... | head -1`) fail with EPIPE, when w is the
// output to os.Stdout. By default Go ends the process there, so a command that
// wrote data would make no auto-backup and would not say that the data is
// saved. Call it before the command runs: the open of the file can write to
// stderr after an auto-post.
func KeepRunningOnBrokenPipe(w io.Writer) {
	if f, ok := OutputFile(w); ok && f == os.Stdout {
		notifyBrokenPipe()
	}
}

// notifyBrokenPipe uses a Notify, not an Ignore: a child process would inherit
// an ignored signal.
var notifyBrokenPipe = sync.OnceFunc(func() {
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
})

// OutputFile returns the file that w writes to, for a check of the terminal.
func OutputFile(w io.Writer) (*os.File, bool) {
	if o, ok := w.(*Output); ok {
		w = o.w
	}
	f, ok := w.(*os.File)
	return f, ok
}

// MarkSaved records that the command of the output w saved its change.
// AutoBackupAfterModification calls it. A command that saves a change without
// an auto-backup (a new database, a backup, an export) calls it itself.
func MarkSaved(w io.Writer) {
	if o, ok := w.(*Output); ok {
		o.saved = true
	}
}

// Saved reports whether the command saved a change (MarkSaved).
func (o *Output) Saved() bool { return o.saved }

// OutputError says that the output of a command is not complete.
type OutputError struct {
	Saved bool  // the command saved its change
	Err   error // the first error of the output
}

func (e *OutputError) Error() string {
	if e.Saved {
		return fmt.Sprintf("the change is saved, but the output is not complete: %v. Do not run the command again", e.Err)
	}
	return fmt.Sprintf("the output is not complete: %v", e.Err)
}

func (e *OutputError) Unwrap() error { return e.Err }

// Finish returns the error of a command that ended with err: an *OutputError
// when only its output failed. When the command failed too, its own error
// comes first.
func (o *Output) Finish(err error) error {
	if o.err == nil {
		return err
	}
	outErr := &OutputError{Saved: o.saved, Err: o.err}
	// A command that checks a print returns the same error.
	if err == nil || errors.Is(err, o.err) {
		return outErr
	}
	return fmt.Errorf("%w (and the output is not complete: %w)", err, o.err)
}
