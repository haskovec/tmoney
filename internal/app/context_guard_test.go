package app_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// rootContexts are the production files that may make a root context: the
// entry points (the CLI and the TUI), the work of the db package that must run
// to its end, and the helpers of the tests.
var rootContexts = []string{
	"internal/cli/root.go",
	"internal/tui/load_scope.go",
	"internal/db/detached.go",
	"internal/dbtest/dbtest.go",
	"internal/dbtest/child.go",
}

// TestGuard_ContextsComeFromTheCaller: below the entry points a function gets
// its context from its caller, as its first parameter. A context.Background()
// or context.TODO() there, or a context that a struct keeps, would run without
// the cancel of the caller. A func that must run to its end uses
// context.WithoutCancel(ctx).
func TestGuard_ContextsComeFromTheCaller(t *testing.T) {
	root := filepath.Join("..", "..")
	checked, roots := 0, map[string]bool{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); path != root && strings.HasPrefix(name, ".") {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		checked++
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		for _, f := range contextFaults(fset, file) {
			if f.root && slices.Contains(rootContexts, rel) {
				roots[rel] = true
				continue
			}
			if f.kept && rel == "internal/ctxtest/ctxtest.go" { // it is a context
				continue
			}
			t.Errorf("%s:%d: %s", rel, f.line, f.what)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 200 {
		t.Errorf("the guard read %d files; the walk is broken", checked)
	}
	for _, f := range rootContexts {
		if !roots[f] {
			t.Errorf("%s makes no root context any more: remove it from rootContexts", f)
		}
	}
}

type contextFault struct {
	line       int
	what       string
	root, kept bool
}

func contextFaults(fset *token.FileSet, file *ast.File) []contextFault {
	var out []contextFault
	add := func(n ast.Node, f contextFault, format string, args ...any) {
		f.line, f.what = fset.Position(n.Pos()).Line, fmt.Sprintf(format, args...)
		out = append(out, f)
	}
	inContext := func(e ast.Expr) (string, bool) {
		sel, ok := e.(*ast.SelectorExpr)
		if !ok {
			return "", false
		}
		pkg, ok := sel.X.(*ast.Ident)
		return sel.Sel.Name, ok && pkg.Name == "context"
	}
	isContext := func(e ast.Expr) bool { name, ok := inContext(e); return ok && name == "Context" }
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if name, ok := inContext(n); ok && (name == "Background" || name == "TODO") {
				add(n, contextFault{root: true}, "context.%s() below the entry points: take ctx from the caller", name)
			}
		case *ast.StructType:
			for _, f := range n.Fields.List {
				if isContext(f.Type) {
					add(f, contextFault{kept: true}, "a struct keeps a context: give it to each call")
				}
			}
		case *ast.FuncType:
			for i, f := range n.Params.List {
				if isContext(f.Type) && (i > 0 || len(f.Names) > 1) {
					add(f, contextFault{}, "the context is not the first parameter")
				}
			}
		}
		return true
	})
	return out
}

func TestGuard_ContextGuardSelfTest(t *testing.T) {
	const src = `package p
import "context"
type kept struct { ctx context.Context }
func root() { f(context.Background(), 1); f(context.TODO(), 1) }
func second(n int, ctx context.Context) {}
func f(ctx context.Context, n int) { f(context.WithoutCancel(ctx), n) }
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "src.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var lines []int
	for _, f := range contextFaults(fset, file) {
		lines = append(lines, f.line)
	}
	if want := []int{3, 4, 4, 5}; !slices.Equal(lines, want) {
		t.Errorf("faults on lines %v, want %v", lines, want)
	}
}
