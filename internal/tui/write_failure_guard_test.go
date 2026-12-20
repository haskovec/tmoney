package tui

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// The failure of a load carries its file (errMsg's fileOf), and Update drops
// it after a File > Open. The failure of a write must never be dropped, and
// when its file is no longer open it must name that file (see asWrite). An
// errMsg with no fileOf is the failure of a write, so it must come from a
// command that asWrite wraps, which gives it its file, or set wrote itself.
//
// TestGuard_EveryWriteFailureKnowsItsFile pins that rule.

// TestGuard_EveryWriteFailureKnowsItsFile: every errMsg literal that sets
// neither fileOf nor wrote is inside a func literal that is passed to asWrite.
func TestGuard_EveryWriteFailureKnowsItsFile(t *testing.T) {
	for _, path := range productionGoFiles(t) {
		for _, at := range writeFailuresOutsideAsWrite(t, readSourceFile(t, path)) {
			t.Errorf("%s:%s: an errMsg with no fileOf is the failure of a write; wrap its command "+
				"in asWrite(file, ...) so that the failure names its file after a File > Open, "+
				"or tag it with fileOf when it is the failure of a load", path, at)
		}
	}
}

// writeFailuresOutsideAsWrite returns the line of each errMsg literal with no
// fileOf key that is not inside a func literal passed to asWrite.
func writeFailuresOutsideAsWrite(t *testing.T, src string) []string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "src.go", src, 0)
	if err != nil {
		t.Fatalf("parse source: %v", err)
	}
	wrapped := map[*ast.FuncLit]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "asWrite" {
				for _, arg := range call.Args {
					if fl, ok := arg.(*ast.FuncLit); ok {
						wrapped[fl] = true
					}
				}
			}
		}
		return true
	})
	var out []string
	var stack []ast.Node
	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		if id, ok := lit.Type.(*ast.Ident); !ok || id.Name != "errMsg" {
			return true
		}
		for _, e := range lit.Elts {
			if kv, ok := e.(*ast.KeyValueExpr); ok {
				if k, ok := kv.Key.(*ast.Ident); ok && (k.Name == "fileOf" || k.Name == "wrote") {
					return true
				}
			}
		}
		for _, outer := range stack {
			if fl, ok := outer.(*ast.FuncLit); ok && wrapped[fl] {
				return true
			}
		}
		out = append(out, fmt.Sprint(fset.Position(lit.Pos()).Line))
		return true
	})
	return out
}

// TestGuard_WriteFailureGuardSelfTest: the guard finds an untagged errMsg
// outside asWrite, and passes one inside it and a tagged one.
func TestGuard_WriteFailureGuardSelfTest(t *testing.T) {
	src := `package tui
func (a *App) bad() tea.Cmd {
	return func() tea.Msg { return errMsg{err: nil} }
}
func (a *App) good() tea.Cmd {
	return asWrite(a.fileOfOpen(), func() tea.Msg { return errMsg{err: nil} })
}
func (a *App) load() tea.Cmd {
	file := a.fileOfOpen()
	return func() tea.Msg { return errMsg{err: nil, fileOf: file} }
}
`
	got := writeFailuresOutsideAsWrite(t, src)
	if len(got) != 1 || got[0] != "3" {
		t.Errorf("guard found %v, want only line 3", got)
	}
}
