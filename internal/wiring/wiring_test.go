package wiring

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/quick"
)

type repo struct{}

// TestRequire_Property gives Require a random set of named dependencies, each
// set or nil in one of the forms a constructor can get it (an untyped nil, a
// typed nil pointer, a nil interface holding a typed nil pointer), and checks
// that it panics exactly when one is nil, with a message that names the
// constructor and every nil dependency in name order.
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
			var f uint8
			if i < len(form) {
				f = form[i] % 3
			}
			switch f {
			case 0:
				deps[name] = nil
			case 1:
				deps[name] = (*repo)(nil)
			default:
				var iface fmt.Stringer
				deps[name] = iface
			}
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
