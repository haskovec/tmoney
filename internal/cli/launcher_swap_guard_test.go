package cli

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// SwapTUILauncher changes a global. Tests that call it at the same time race
// on it (go test -race found it in internal/cli/investment, where the help
// tests ran in parallel), and the restore of one test can put back the real
// launcher while another test still needs its stub. Go runs a test that does
// not call t.Parallel only when no parallel test runs, so a test that swaps
// the launcher must not call t.Parallel.
//
// TestGuard_LauncherSwapsAreNotParallel pins that rule for each test function
// under internal/cli: it must not call t.Parallel and also call
// SwapTUILauncher, directly or through a helper of its package that calls it.
func TestGuard_LauncherSwapsAreNotParallel(t *testing.T) {
	fset := token.NewFileSet()
	files := map[string][]*ast.File{} // by directory: one package each
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		files[filepath.Dir(path)] = append(files[filepath.Dir(path)], f)
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}

	var swappers, bad []string
	for _, pkg := range files {
		// The functions of the package that swap the launcher: SwapTUILauncher,
		// and each helper that calls one of them, to a fixed point.
		swaps := map[string]bool{"SwapTUILauncher": true}
		for changed := true; changed; {
			changed = false
			for _, f := range pkg {
				for _, decl := range f.Decls {
					fn, ok := decl.(*ast.FuncDecl)
					if ok && fn.Body != nil && !swaps[fn.Name.Name] && callsAny(fn.Body, swaps) {
						swaps[fn.Name.Name] = true
						changed = true
					}
				}
			}
		}
		for _, f := range pkg {
			for _, decl := range f.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil || !strings.HasPrefix(fn.Name.Name, "Test") || !callsAny(fn.Body, swaps) {
					continue
				}
				name := fset.Position(fn.Pos()).Filename + ": " + fn.Name.Name
				swappers = append(swappers, name)
				if callsAny(fn.Body, map[string]bool{"Parallel": true}) {
					bad = append(bad, name)
				}
			}
		}
	}
	if len(swappers) < 20 {
		t.Fatalf("found %d tests that swap the TUI launcher; the walk is broken", len(swappers))
	}
	slices.Sort(bad)
	for _, b := range bad {
		t.Errorf("%s swaps the TUI launcher and calls t.Parallel", b)
	}
}

// callsAny reports whether body calls a function or method with one of the
// names, as a bare name or as a selector (pkg.Name, t.Name).
func callsAny(body ast.Node, names map[string]bool) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || found {
			return !found
		}
		switch fun := call.Fun.(type) {
		case *ast.Ident:
			found = names[fun.Name]
		case *ast.SelectorExpr:
			found = names[fun.Sel.Name]
		}
		return !found
	})
	return found
}
