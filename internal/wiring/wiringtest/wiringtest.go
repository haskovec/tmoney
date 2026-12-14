// Package wiringtest checks that a service constructor requires its
// dependencies (see wiring.Require).
package wiringtest

import (
	"fmt"
	"strings"
	"testing"
)

// AssertRequires checks the constructor ctor. build makes the service with
// every dependency set, except the one named omit, which it passes as nil;
// omit is "" for none. For each name in names, build must panic with a
// message that names ctor and that dependency. With none omitted, it must not
// panic.
func AssertRequires(t *testing.T, ctor string, names []string, build func(omit string)) {
	t.Helper()
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			msg := panicOf(func() { build(name) })
			want := ctor + ": nil " + name + ";"
			if !strings.Contains(msg, want) {
				t.Fatalf("panic = %q, want it to contain %q", msg, want)
			}
		})
	}
	t.Run("all set", func(t *testing.T) {
		if msg := panicOf(func() { build("") }); msg != "" {
			t.Fatalf("%s panicked with every dependency set: %s", ctor, msg)
		}
	})
}

// panicOf runs f and returns what it panicked with, or "".
func panicOf(f func()) (msg string) {
	defer func() {
		if r := recover(); r != nil {
			msg = fmt.Sprint(r)
		}
	}()
	f()
	return ""
}
