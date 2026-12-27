// Package ctxtest has contexts for the tests of a cancel.
package ctxtest

import (
	"context"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// cancelAtCheck is the context of CancelAtCheck and CancelAtAnyCheck.
type cancelAtCheck struct {
	context.Context
	cancel context.CancelFunc
	any    bool

	mu   sync.Mutex
	left int
}

// CancelAtCheck returns a context that is cancelled just after check n of its
// Err by a package of tmoney. Check n still gives nil, so the cancel comes
// after the code decided to go on. A test that runs an operation with n = 1,
// 2, 3 and so on puts the cancel after each check that the operation makes.
func CancelAtCheck(t testing.TB, n int) context.Context { return newCancelAtCheck(t, n, false) }

// CancelAtAnyCheck is CancelAtCheck, but it also counts the checks that the
// database driver makes in a statement, so that a cancel hits the statement.
func CancelAtAnyCheck(t testing.TB, n int) context.Context { return newCancelAtCheck(t, n, true) }

func newCancelAtCheck(t testing.TB, n int, any bool) context.Context {
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	return &cancelAtCheck{Context: ctx, cancel: cancel, any: any, left: n}
}

func (c *cancelAtCheck) Err() error {
	if !c.any && !calledByTMoney() {
		return c.Context.Err()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.left--
	if c.left == 0 {
		c.cancel()
		return nil
	}
	return c.Context.Err()
}

// calledByTMoney reports whether a package of this module called Err.
func calledByTMoney() bool {
	pc, _, _, ok := runtime.Caller(2)
	return ok && strings.HasPrefix(runtime.FuncForPC(pc).Name(), "github.com/haskovec/tmoney/")
}
