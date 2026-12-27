//go:build unix

package cli

import (
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/db"
)

// waitForText waits until the child wrote text.
func waitForText(t *testing.T, out *syncBuffer, text string) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !strings.Contains(out.String(), text); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no %q in 20 s; output:\n%s", text, out)
		}
	}
}

func startChild(t *testing.T, cmd *exec.Cmd) *syncBuffer {
	t.Helper()
	out := &syncBuffer{}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return out
}

// Ctrl-C ends a command that waits for another tmoney, with a message and the
// exit code of an interrupt. A command that a script started in the background
// ignores Ctrl-C, and goes on.
func TestCtrlC_EndsACommand(t *testing.T) {
	path := closedDBFile(t)
	release, err := db.HoldGate(t.Context(), path, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	cmd := cliChild(t, "-f", path, "account", "list")
	ignoring := cliChild(t)
	ignoring.Path = "/bin/sh"
	ignoring.Args = []string{"sh", "-c", `trap "" INT; exec "$0" "$@"`, cmd.Path, "-f", path, "account", "list"}
	out, ignoringOut := startChild(t, cmd), startChild(t, ignoring)
	waitForText(t, out, "Waiting for another tmoney")
	waitForText(t, ignoringOut, "Waiting for another tmoney")

	start := time.Now()
	for _, c := range []*exec.Cmd{ignoring, cmd} {
		if err := c.Process.Signal(syscall.SIGINT); err != nil {
			t.Fatal(err)
		}
	}
	_ = cmd.Wait()
	if code := cmd.ProcessState.ExitCode(); code != 130 || !strings.HasSuffix(out.String(), "Error: interrupted: failed to open database: context canceled\n") {
		t.Errorf("exit %d, output %q; want 130 and that it was interrupted", code, out)
	}
	if took := time.Since(start); took > db.GateWait/2 {
		t.Errorf("the command ended %v after Ctrl-C", took)
	}
	release()
	if err := ignoring.Wait(); err != nil {
		t.Errorf("the command that ignores Ctrl-C: %v, output:\n%s", err, ignoringOut)
	}
}

// The second Ctrl-C ends a command that does not stop at the first.
func TestCtrlC_TwiceEndsTheProcess(t *testing.T) {
	cmd := cliChild(t)
	cmd.Env = append(cmd.Env, runAsCLIEnv+"="+runHanging)
	out := startChild(t, cmd)
	waitForText(t, out, "ready")
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	waitForText(t, out, "cancelled")
	// The process stops its handler just after the cancel.
	time.Sleep(200 * time.Millisecond)
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || status.Signal() != syscall.SIGINT {
		t.Errorf("the process ended with %v, want by the interrupt", cmd.ProcessState)
	}
}
