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
	var missing []string
	for name, v := range deps {
		if isNil(v) {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return
	}
	slices.Sort(missing)
	panic(fmt.Sprintf("%s: nil %s; every dependency is required", ctor, strings.Join(missing, ", nil ")))
}

func isNil(v any) bool {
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
