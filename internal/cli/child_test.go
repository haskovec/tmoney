package cli

import (
	"context"
	"os"
	"testing"
	"time"
)

// runAsCLIEnv, when set to "1" in the environment of the test binary, makes
// TestMain run the tmoney CLI with the binary's arguments instead of the
// tests, as main.go does. A test starts its own binary with it to run tmoney
// in a child process, for example on a pseudo-terminal that it then closes
// (see hangup_unix_test.go), without a separate `go build`.
const runAsCLIEnv = "TMONEY_TEST_RUN_CLI"

// runHanging is the value of runAsCLIEnv for a child that does not stop at the
// first Ctrl-C.
const runHanging = "hang"

func TestMain(m *testing.M) {
	if os.Getenv(runAsCLIEnv) == "1" {
		os.Exit(Exit(Execute(), os.Stderr))
	}
	if os.Getenv(runAsCLIEnv) == runHanging {
		hang()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// hang is a command that does not stop at a cancel.
func hang() {
	ctx, stop := cancelOnInterrupt(context.Background())
	defer stop()
	println("ready")
	<-ctx.Done()
	println("cancelled")
	time.Sleep(20 * time.Second)
}
