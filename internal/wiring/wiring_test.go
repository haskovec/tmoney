package wiring

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/quick"
)

type repo struct{}

func (*repo) String() string { return "repo" }

// nilForms are the nil values that a constructor can give Require: the nil
// literal; a nil interface value (boxed into any, it is the same as the nil
// literal); a typed nil pointer; a non-nil interface that holds a typed nil
// pointer (a nil concrete repository passed as an interface parameter); and a
// nil map, slice, func and chan.
var nilForms = []func() any{
	func() any { return nil },
	func() any { var iface fmt.Stringer; return iface },
	func() any { return (*repo)(nil) },
	func() any { var iface fmt.Stringer = (*repo)(nil); return iface },
	func() any { return map[string]int(nil) },
	func() any { return []int(nil) },
	func() any { return (func())(nil) },
	func() any { return (chan int)(nil) },
}

// TestRequire_Property gives Require a random set of named dependencies, each
// set or nil in one of nilForms, and checks that it panics exactly when one is
// nil, with a message that names the constructor and every nil dependency in
// name order.
func TestRequire_Property(t *testing.T) {
	f := func(set []bool, form []uint8) bool {
		if len(set) > 8 {
			set = set[:8]
		}
		deps := make(map[string]any, len(set))
		var want []string
		for i, ok := range set {
			name := fmt.Sprintf("dep%d", i)
			if ok {
				deps[name] = &repo{}
				continue
			}
			want = append(want, name)
			var f int
			if i < len(form) {
				f = int(form[i]) % len(nilForms)
			}
			deps[name] = nilForms[f]()
		}
		slices.Sort(want)

		msg, panicked := requirePanic("pkg.NewService", deps)
		if len(want) == 0 {
			return !panicked
		}
		if !panicked || !strings.HasPrefix(msg, "pkg.NewService: ") {
			return false
		}
		return strings.Contains(msg, "nil "+strings.Join(want, ", nil ")+";")
	}
	if err := quick.Check(f, nil); err != nil {
		t.Fatal(err)
	}
}

// TestRequire_EachNilForm checks that Require refuses each of nilForms when it
// is the only dependency, so that no form depends on what quick.Check draws.
func TestRequire_EachNilForm(t *testing.T) {
	for i, form := range nilForms {
		msg, panicked := requirePanic("pkg.NewService", map[string]any{"dep": form()})
		if !panicked || msg != "pkg.NewService: nil dep; every dependency is required" {
			t.Errorf("form %d (%T): panicked=%v msg=%q", i, form(), panicked, msg)
		}
	}
}

// TestRequire_ValuesThatAreNotNil checks that a value whose kind cannot be nil,
// or that is a set map, slice or func, passes.
func TestRequire_ValuesThatAreNotNil(t *testing.T) {
	deps := map[string]any{
		"int":    0,
		"string": "",
		"struct": repo{},
		"map":    map[string]int{},
		"slice":  []int{},
		"func":   func() {},
	}
	if msg, panicked := requirePanic("pkg.NewService", deps); panicked {
		t.Fatalf("Require panicked on set values: %s", msg)
	}
}

func requirePanic(ctor string, deps map[string]any) (msg string, panicked bool) {
	defer func() {
		if r := recover(); r != nil {
			msg, panicked = fmt.Sprint(r), true
		}
	}()
	Require(ctor, deps)
	return "", false
}

// TestCheck_Property gives Check a random set of named values, each set or nil
// in one of nilForms, and checks that it returns an error exactly when one is
// nil, with a message that names the function and every nil value in name
// order, and that Require panics with the same text and its own end.
func TestCheck_Property(t *testing.T) {
	f := func(set []bool, form []uint8) bool {
		if len(set) > 8 {
			set = set[:8]
		}
		values := make(map[string]any, len(set))
		var want []string
		for i, ok := range set {
			name := fmt.Sprintf("in%d", i)
			if ok {
				values[name] = &repo{}
				continue
			}
			want = append(want, name)
			var f int
			if i < len(form) {
				f = int(form[i]) % len(nilForms)
			}
			values[name] = nilForms[f]()
		}
		slices.Sort(want)

		err := Check("pkg.write", values)
		msg, panicked := requirePanic("pkg.write", values)
		if len(want) == 0 {
			return err == nil && !panicked
		}
		wantMsg := "pkg.write: nil " + strings.Join(want, ", nil ")
		return err != nil && err.Error() == wantMsg && panicked && msg == wantMsg+"; every dependency is required"
	}
	if err := quick.Check(f, nil); err != nil {
		t.Fatal(err)
	}
}
