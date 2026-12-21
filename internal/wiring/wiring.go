// Package wiring checks the dependencies that a service constructor is given.
//
// A service that takes a repository or another service uses it on its write
// paths: to read the account that a closed-account, opening-date or currency
// guard checks, to apply a payee's default category, to post a schedule. A
// nil dependency there either panics in the middle of a user's write or, where
// the code once let a nil through, skips the guard and writes what the guard
// refuses. The production wiring (internal/app/registry.go) gives every
// dependency, so a nil one is a programming error. Require finds it when the
// service is built, before it can touch a file.
package wiring

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// Require panics when a dependency in deps is nil. deps maps each parameter
// name of the constructor ctor to the value it was given. A typed nil pointer,
// map, slice, func or chan counts as nil, also when an interface holds it. The
// message names ctor and every nil dependency, in name order, so that it is the
// same on each run.
func Require(ctor string, deps map[string]any) {
	if err := Check(ctor, deps); err != nil {
		panic(err.Error() + "; every dependency is required")
	}
}

// Check returns an error when a value in values is nil, and nil when none is.
// values maps each input name of fn to the value it was given, and nil has the
// meaning of IsNil. The error names fn and every nil input, in name order. A
// function that takes its inputs at each call, and not when it is built,
// returns this error where a constructor uses Require.
func Check(fn string, values map[string]any) error {
	var missing []string
	for name, v := range values {
		if IsNil(v) {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	slices.Sort(missing)
	return fmt.Errorf("%s: nil %s", fn, strings.Join(missing, ", nil "))
}

// IsNil reports whether v is nil: a nil interface, or a nil pointer, map,
// slice, func or chan, also when an interface holds it.
func IsNil(v any) bool {
	if v == nil {
		return true
	}
	switch rv := reflect.ValueOf(v); rv.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		return rv.IsNil()
	default:
		return false
	}
}
