package cli

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// A lookup in a command can fail in two ways: no row matches (a
// dberrors.NotFoundError), or the read fails (for example, the file is locked
// or damaged). Only the first is "not found", and cmdutil.LookupError tells
// the two apart. A command that says "not found" for any error makes a failed
// read look like a typo in the name. A command that drops the error of a read
// with _ shows wrong or empty data and does not say why.
//
// TestGuard_CommandsDoNotHideReadErrors pins that rule for every command.

// TestGuard_CommandsDoNotHideReadErrors: no command says "not found" in an
// error branch unless it checks for a missing row or file, and no command drops the
// error of a read through svc with _.
func TestGuard_CommandsDoNotHideReadErrors(t *testing.T) {
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, v := range hiddenReadErrors(t, string(src)) {
			t.Errorf("%s:%s", path, v)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk the command sources: %v", err)
	}
}

// hiddenReadErrors returns each place in src that hides a read error, as
// "line: reason".
func hiddenReadErrors(t *testing.T, src string) []string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "src.go", src, 0)
	if err != nil {
		t.Fatalf("parse source: %v", err)
	}
	var found []string
	report := func(n ast.Node, format string, args ...any) {
		found = append(found, fmt.Sprintf("%d: %s", fset.Position(n.Pos()).Line, fmt.Sprintf(format, args...)))
	}
	inspectOutsideNotFound(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.IfStmt:
			if isErrorCheck(x.Cond) {
				for _, call := range notFoundMessages(x.Body) {
					report(call, `says "not found" for any error; use cmdutil.LookupError`)
				}
			}
		case *ast.AssignStmt:
			if name := blankReadError(x); name != "" {
				report(x, "drops the error of %s with _; return it", name)
			}
		}
		return true
	})
	slices.Sort(found)
	return slices.Compact(found)
}

// isErrorCheck reports whether cond is `x != nil` for a variable whose name
// ends in "err" (err, listErr, rerr).
func isErrorCheck(cond ast.Expr) bool {
	be, ok := cond.(*ast.BinaryExpr)
	if !ok || be.Op != token.NEQ {
		return false
	}
	id, ok := be.X.(*ast.Ident)
	nilID, nilOK := be.Y.(*ast.Ident)
	return ok && nilOK && nilID.Name == "nil" && strings.HasSuffix(strings.ToLower(id.Name), "err")
}

// inspectOutsideNotFound walks root like ast.Inspect, but skips each branch
// that runs only for a missing row or file. There, "not found" is correct.
func inspectOutsideNotFound(root ast.Node, f func(ast.Node) bool) {
	skip := map[ast.Node]bool{}
	ast.Inspect(root, func(n ast.Node) bool {
		if skip[n] {
			return false
		}
		if x, ok := n.(*ast.IfStmt); ok {
			if branch := notFoundBranch(x); branch != nil {
				skip[branch] = true
			}
		}
		return f(n)
	})
}

// notFoundBranch returns the branch of x that runs only for a missing row or
// file, or nil when x does not check for one. The check can be in the
// condition, as in `if errors.Is(err, fs.ErrNotExist)`, or in the init
// statement, as in `if _, ok := errors.AsType[*dberrors.NotFoundError](err); ok`.
// When the condition is negated (`!ok`), the else branch is the one for the
// missing row, and it can be nil.
func notFoundBranch(x *ast.IfStmt) ast.Node {
	if !namesNotFound(x.Init) && !namesNotFound(x.Cond) {
		return nil
	}
	if u, ok := x.Cond.(*ast.UnaryExpr); ok && u.Op == token.NOT {
		return x.Else
	}
	return x.Body
}

// namesNotFound reports whether n names dberrors.NotFoundError or
// fs.ErrNotExist. n can be nil (an if with no init statement).
func namesNotFound(n ast.Node) bool {
	if n == nil {
		return false
	}
	found := false
	ast.Inspect(n, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && (id.Name == "NotFoundError" || id.Name == "ErrNotExist") {
			found = true
		}
		return !found
	})
	return found
}

// notFoundMessages returns each fmt.Errorf or errors.New call in body whose
// message says "not found", outside a branch for a missing row or file.
func notFoundMessages(body *ast.BlockStmt) []*ast.CallExpr {
	var calls []*ast.CallExpr
	inspectOutsideNotFound(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			if isErrorConstructor(x) && len(x.Args) > 0 {
				if lit, ok := x.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if msg, err := strconv.Unquote(lit.Value); err == nil && strings.Contains(msg, "not found") {
						calls = append(calls, x)
					}
				}
			}
		}
		return true
	})
	return calls
}

// isErrorConstructor reports whether call is fmt.Errorf or errors.New.
func isErrorConstructor(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	return (pkg.Name == "fmt" && sel.Sel.Name == "Errorf") || (pkg.Name == "errors" && sel.Sel.Name == "New")
}

// blankReadError returns the name of the call when as assigns the last result
// of a call on svc (the services of the open file) to _, as in
// `payees, _ := svc.Payee.List()`; otherwise "".
func blankReadError(as *ast.AssignStmt) string {
	if len(as.Lhs) < 2 || len(as.Rhs) != 1 {
		return ""
	}
	if id, ok := as.Lhs[len(as.Lhs)-1].(*ast.Ident); !ok || id.Name != "_" {
		return ""
	}
	call, ok := as.Rhs[0].(*ast.CallExpr)
	if !ok {
		return ""
	}
	var parts []string
	expr := call.Fun
	for {
		sel, ok := expr.(*ast.SelectorExpr)
		if !ok {
			break
		}
		parts = append([]string{sel.Sel.Name}, parts...)
		expr = sel.X
	}
	if root, ok := expr.(*ast.Ident); !ok || root.Name != "svc" {
		return ""
	}
	return "svc." + strings.Join(parts, ".")
}

// TestGuard_HiddenReadErrorsSelfTest proves that the finder sees each kind of
// hidden error, and passes a check for a NotFoundError (in the condition or
// in the init statement), a wrapped error and a "not found" that is not in an
// error branch. A negated check (`!ok`) passes only its else branch.
func TestGuard_HiddenReadErrorsSelfTest(t *testing.T) {
	got := hiddenReadErrors(t, `package x

func bad1() error {
	acct, err := svc.Account.GetByName(name)
	if err != nil {
		return fmt.Errorf("account %q not found", name)
	}
	return nil
}
func bad2() error {
	txn, err := svc.Transaction.GetByID(id)
	if err != nil {
		return fmt.Errorf("transaction not found: %w", err)
	}
	return nil
}
func bad3() (*Category, error) {
	cats, listErr := svc.Category.List()
	if listErr != nil {
		return nil, errors.New("category not found")
	}
	return nil, nil
}
func bad4() {
	payees, _ := svc.Payee.List()
	use(payees)
}
func bad5() error {
	acct, err := svc.Account.GetByName(name)
	if err != nil {
		if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
			return fmt.Errorf("account not found: %w", err)
		} else {
			return fmt.Errorf("account %q not found", name)
		}
	}
	return nil
}
func good1() error {
	acct, err := svc.Account.GetByName(name)
	if err != nil {
		return cmdutil.LookupError(err, "account %q", name)
	}
	return nil
}
func good2() error {
	p, err := svc.Price.GetCurrentPrice(id, asOf)
	if err != nil {
		if _, notFound := errors.AsType[*dberrors.NotFoundError](err); notFound {
			return fmt.Errorf("price not found")
		}
		return fmt.Errorf("failed to look up the price: %w", err)
	}
	return nil
}
func good3() error {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return fmt.Errorf("no access to %s", path)
		} else if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("file %s not found", path)
		}
		return fmt.Errorf("read %s: %w", path, err)
	}
	return nil
}
func good4() error {
	switch len(matches) {
	case 0:
		return fmt.Errorf("category %q not found", ref)
	}
	return nil
}
func good6() error {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("cache not found at %s", path)
		}
		return fmt.Errorf("read %s: %w", path, err)
	}
	return nil
}
func good5() {
	n, _ := strconv.Atoi(s)
	v, _ := cache.Lookup(id)
	use(n, v)
}
`)
	want := []string{
		`13: says "not found" for any error; use cmdutil.LookupError`,
		`20: says "not found" for any error; use cmdutil.LookupError`,
		"25: drops the error of svc.Payee.List with _; return it",
		`32: says "not found" for any error; use cmdutil.LookupError`,
		`6: says "not found" for any error; use cmdutil.LookupError`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("hiddenReadErrors =\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}
