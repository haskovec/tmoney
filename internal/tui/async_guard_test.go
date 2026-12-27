package tui

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"slices"
	"strings"
	"testing"
)

// A message of a command comes back when the App can have another file open,
// and when its view can have asked for something newer. So each message
// carries the tag of its file (fileOf), and the result of a load also carries
// its place among the loads of its view (loadOf); Update drops what is late.
// These guards read each message type of the package and each place that makes
// one. A command that changes a record must change a copy of it: the view
// reads its own record while the command runs.

// messagesWithNoFile is each message type that does not embed fileOf, and why
// it needs no drop after a file switch.
var messagesWithNoFile = map[string]string{
	"pieDrawnMsg":             "draws no row; its key is the picture that the screen needs",
	"pieWrittenMsg":           "as pieDrawnMsg",
	"themeReloadFailedMsg":    "the theme is of no file",
	"backupCreatedMsg":        "names the backup, which exists also after a switch",
	"restoreConfirmedMsg":     "carries the handle; afterRestore compares it",
	"restoreFailedMsg":        "carries the handle; the failure always shows",
	"dialogSaveMsg":           "wraps a reply, which carries its own tag",
	"dialogStepFailedMsg":     "shows only in the dialog that waits, and a file switch closes that",
	"fileDialogSavedMsg":      "is the file switch",
	"fileOpFailedMsg":         "names its file; the failure always shows",
	"fileAlreadyOpenMsg":      "carries the handle",
	"fileReleasedMsg":         "is about a file that is no longer open",
	"priceRefreshCompleteMsg": "must end the refresh also after a switch; carries its file by name",
}

// loadsWithNoNumber is each message of a load that does not embed loadOf, and
// what drops it when it is late.
var loadsWithNoNumber = map[string]string{
	"mergerConfirmDataMsg": "comes in a dialogSaveMsg, which has the number",
	"dialogStepFailedMsg":  "comes in a dialogSaveMsg, which has the number",
	"resumeResolvedMsg":    "one for each start of the program; applyResume checks that the user has not moved",
}

// untaggedLiterals is each place, as Func/Type.tag, that makes a message with
// no tag on purpose.
var untaggedLiterals = map[string]string{
	"undoResult/undoResultMsg.fileOf":                                  "an empty undo stack is a note that always shows",
	"App.loadSchedulePreviewData/schedulePreviewLoanBlockedMsg.loadOf": "the schedule was completed, a write, so it always shows",
}

func TestGuard_EveryMessageCarriesItsFile(t *testing.T) {
	src := parsePackage(t)
	types := messageTypes(src)
	if len(types) < 60 {
		t.Fatalf("found only %d message types; the guard no longer sees them", len(types))
	}
	for _, name := range slices.Sorted(maps.Keys(types)) {
		_, exempt := messagesWithNoFile[name]
		if tagged := types[name]["fileOf"]; tagged == exempt {
			t.Errorf("%s embeds fileOf: %v; messagesWithNoFile lists it: %v. Embed fileOf, or list "+
				"the type with the reason why a late one does no harm after a file switch", name, tagged, exempt)
		}
	}
	for name := range messagesWithNoFile {
		if types[name] == nil {
			t.Errorf("messagesWithNoFile lists %s, which is not a message type", name)
		}
	}
}

func TestGuard_EveryMessageSetsItsTags(t *testing.T) {
	src := parsePackage(t)
	used := map[string]bool{}
	for _, p := range untaggedMessages(src, messageTypes(src)) {
		if untaggedLiterals[p.at] != "" {
			used[p.at] = true
			continue
		}
		t.Errorf("%s: %s", p.pos, p.text)
	}
	for at := range untaggedLiterals {
		if !used[at] {
			t.Errorf("untaggedLiterals lists %s, which sets its tag or is gone", at)
		}
	}
}

func TestGuard_WritesChangeOnlyCopies(t *testing.T) {
	src := parsePackage(t)
	seen := 0
	for _, p := range sharedRecordWrites(src, &seen) {
		t.Errorf("%s: %s", p.pos, p.text)
	}
	if seen < 5 {
		t.Errorf("found only %d records from outside that a write changes; the guard no longer sees them", seen)
	}
}

type parsedFiles struct {
	fset  *token.FileSet
	files []*ast.File
}

type guardProblem struct{ pos, at, text string }

func parsePackage(t *testing.T) parsedFiles {
	t.Helper()
	src := parsedFiles{fset: token.NewFileSet()}
	for _, path := range productionGoFiles(t) {
		f, err := parser.ParseFile(src.fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		src.files = append(src.files, f)
	}
	return src
}

// messageTypes returns the embedded types of each struct type that is named
// ...Msg. errMsg is not in it: TestGuard_EveryWriteFailureKnowsItsFile has it.
func messageTypes(src parsedFiles) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for _, f := range src.files {
		ast.Inspect(f, func(n ast.Node) bool {
			ts, ok := n.(*ast.TypeSpec)
			if !ok || !strings.HasSuffix(ts.Name.Name, "Msg") || ts.Name.Name == "errMsg" {
				return true
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok {
				return true
			}
			out[ts.Name.Name] = map[string]bool{}
			for _, field := range st.Fields.List {
				if id, ok := field.Type.(*ast.Ident); ok && len(field.Names) == 0 {
					out[ts.Name.Name][id.Name] = true
				}
			}
			return true
		})
	}
	return out
}

// untaggedMessages returns each message literal that leaves a tag of its type
// empty, and each message of a load whose type has no loadOf.
func untaggedMessages(src parsedFiles, types map[string]map[string]bool) []guardProblem {
	var out []guardProblem
	eachFunc(src, func(fn string, fd *ast.FuncDecl) {
		var stack []ast.Node
		ast.Inspect(fd, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			stack = append(stack, n)
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			id, ok := lit.Type.(*ast.Ident)
			if !ok || types[id.Name] == nil {
				return true
			}
			set := map[string]bool{}
			for _, e := range lit.Elts {
				if kv, ok := e.(*ast.KeyValueExpr); ok {
					if k, ok := kv.Key.(*ast.Ident); ok {
						set[k.Name] = true
					}
				}
			}
			pos := src.fset.Position(lit.Pos()).String()
			for _, tag := range []string{"fileOf", "loadOf"} {
				if types[id.Name][tag] && !set[tag] {
					out = append(out, guardProblem{pos, fn + "/" + id.Name + "." + tag,
						"this " + id.Name + " does not set its " + tag + ", so a late one is not dropped"})
				}
			}
			if !types[id.Name]["loadOf"] && loadsWithNoNumber[id.Name] == "" && inLoad(stack) {
				out = append(out, guardProblem{pos, fn + "/" + id.Name,
					id.Name + " is the result of a load and embeds no loadOf, so an older load can replace a newer one"})
			}
			return true
		})
	})
	return out
}

// eachFunc calls do for each func with a body, named as Type.Method.
func eachFunc(src parsedFiles, do func(name string, fd *ast.FuncDecl)) {
	for _, f := range src.files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			name := fd.Name.Name
			if fd.Recv != nil && len(fd.Recv.List) == 1 {
				name = receiverTypeName(fd.Recv.List[0].Type) + "." + name
			}
			do(name, fd)
		}
	}
}

// inLoad reports whether the innermost command around a node is a load.
func inLoad(stack []ast.Node) bool {
	for _, n := range slices.Backward(stack) {
		switch commandKind(n) {
		case "asLoad", "asFileLoad":
			return true
		case "asWrite":
			return false
		}
	}
	return false
}

// commandKind returns the name of the wrapper that n calls, or "".
func commandKind(n ast.Node) string {
	call, ok := n.(*ast.CallExpr)
	if !ok {
		return ""
	}
	if id, ok := call.Fun.(*ast.Ident); ok && slices.Contains([]string{"asWrite", "asLoad", "asFileLoad"}, id.Name) {
		return id.Name
	}
	return ""
}

// sharedRecordWrites returns each change that a write makes in a record from
// outside its command, when the func around it did not make that record: it
// took it from a view, or from a parameter. seen counts the records from
// outside that a write changes.
func sharedRecordWrites(src parsedFiles, seen *int) []guardProblem {
	var out []guardProblem
	eachFunc(src, func(fn string, fd *ast.FuncDecl) {
		ast.Inspect(fd, func(n ast.Node) bool {
			if commandKind(n) != "asWrite" {
				return true
			}
			for _, arg := range n.(*ast.CallExpr).Args[1:] {
				body, ok := arg.(*ast.FuncLit)
				if !ok {
					continue
				}
				for name, at := range changedRecords(body) {
					// A record that the command got from a name outside it
					// (st := edited, a range over splits) is that record.
					for range 5 {
						from, ok := assignedFrom(body, name).(*ast.Ident)
						if !ok {
							break
						}
						name = from.Name
					}
					if assignedFrom(body, name) != nil || declares(body, name) {
						continue // the command made it
					}
					*seen++
					if !makesItsOwn(assignedFrom(fd, name), fd) {
						out = append(out, guardProblem{src.fset.Position(at).String(), fn,
							"the write changes " + name + ", which this func did not make: change a copy, " +
								"made when Update makes the command, because the view reads the record while the write runs"})
					}
				}
			}
			return true
		})
	})
	return out
}

// changedRecords returns the root name of each x.F = v, x.F++, x.SetF() and
// x.ClearF() in body, and one place where it is.
func changedRecords(body ast.Node) map[string]token.Pos {
	out := map[string]token.Pos{}
	add := func(e ast.Expr) {
		if sel, ok := e.(*ast.SelectorExpr); ok {
			if root := rootName(sel.X); root != "" {
				out[root] = e.Pos()
			}
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range v.Lhs {
				add(lhs)
			}
		case *ast.IncDecStmt:
			add(v.X)
		case *ast.CallExpr:
			if sel, ok := v.Fun.(*ast.SelectorExpr); ok &&
				(strings.HasPrefix(sel.Sel.Name, "Set") || strings.HasPrefix(sel.Sel.Name, "Clear")) {
				// svc.Investment.SetStatus is a call of a service.
				if _, ok := sel.X.(*ast.Ident); ok {
					add(sel)
				}
			}
		}
		return true
	})
	return out
}

func rootName(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.SelectorExpr:
		return rootName(v.X)
	case *ast.IndexExpr:
		return rootName(v.X)
	case *ast.StarExpr:
		return rootName(v.X)
	case *ast.ParenExpr:
		return rootName(v.X)
	}
	return ""
}

// assignedFrom returns what name gets in its first := (or range) in node, or
// nil.
func assignedFrom(node ast.Node, name string) ast.Expr {
	var from ast.Expr
	is := func(e ast.Expr) bool {
		id, ok := e.(*ast.Ident)
		return ok && id.Name == name
	}
	ast.Inspect(node, func(n ast.Node) bool {
		if from != nil {
			return false
		}
		switch v := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range v.Lhs {
				if v.Tok == token.DEFINE && is(lhs) {
					from = v.Rhs[min(i, len(v.Rhs)-1)]
				}
			}
		case *ast.RangeStmt:
			if v.Value != nil && is(v.Value) {
				from = v.X
			}
		}
		return true
	})
	return from
}

// declares reports whether node declares name with var, or as a parameter of
// a func literal.
func declares(node ast.Node, name string) bool {
	found := false
	ast.Inspect(node, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.ValueSpec:
			found = found || slices.ContainsFunc(v.Names, func(id *ast.Ident) bool { return id.Name == name })
		case *ast.Field:
			found = found || slices.ContainsFunc(v.Names, func(id *ast.Ident) bool { return id.Name == name })
		}
		return !found
	})
	return found
}

// makesItsOwn reports whether e gives a record that no view holds: the result
// of a call (Clone, a constructor), a composite literal, a copy (*p), or the
// address of such a local.
func makesItsOwn(e ast.Expr, fd *ast.FuncDecl) bool {
	switch v := e.(type) {
	case *ast.CallExpr, *ast.CompositeLit, *ast.StarExpr:
		return true
	case *ast.UnaryExpr:
		if id, ok := v.X.(*ast.Ident); ok && v.Op == token.AND {
			return makesItsOwn(assignedFrom(fd, id.Name), fd)
		}
		_, ok := v.X.(*ast.CompositeLit)
		return ok
	}
	return false
}

// TestGuard_AsyncSelfTest: the guards find each kind of fault and pass the
// correct forms.
func TestGuard_AsyncSelfTest(t *testing.T) {
	const code = `package tui
type goodMsg struct { fileOf; loadOf }
type writtenMsg struct { fileOf }
type bareMsg struct { id int }
func (a *App) load() tea.Cmd {
	return asLoad(file, func() tea.Msg {
		if x { return goodMsg{fileOf: file} }
		if y { return writtenMsg{fileOf: file} }
		return goodMsg{fileOf: file, loadOf: load}
	})
}
func (a *App) shared() tea.Cmd {
	st := a.view.data.row
	return asWrite(file, func() tea.Msg { st.Name = "x"; return writtenMsg{fileOf: file} })
}
func (a *App) alias() tea.Cmd {
	rows := a.view.data.rows
	return asWrite(file, func() tea.Msg { for _, r := range rows { r.SetName("x") }; return writtenMsg{fileOf: file} })
}
func param(st *row) tea.Cmd {
	return asWrite(file, func() tea.Msg { st.Name = "x"; return nil })
}
func (a *App) copies() tea.Cmd {
	st := a.view.data.row.Clone()
	c := *a.view.data.row
	p := &c
	return asWrite(file, func() tea.Msg {
		mine := st
		mine.Name = "x"
		p.ClearName()
		fresh := *a.view.data.row
		fresh.Name = "x"
		return writtenMsg{fileOf: file}
	})
}
`
	src := parsedFiles{fset: token.NewFileSet()}
	f, err := parser.ParseFile(src.fset, "src.go", code, 0)
	if err != nil {
		t.Fatal(err)
	}
	src.files = []*ast.File{f}

	msgs := messageTypes(src)
	if !msgs["goodMsg"]["fileOf"] || !msgs["goodMsg"]["loadOf"] || msgs["bareMsg"]["fileOf"] {
		t.Errorf("messageTypes = %v", msgs)
	}
	var got []string
	for _, p := range untaggedMessages(src, msgs) {
		got = append(got, p.at)
	}
	if want := []string{"App.load/goodMsg.loadOf", "App.load/writtenMsg"}; !slices.Equal(got, want) {
		t.Errorf("untaggedMessages = %v, want %v", got, want)
	}
	got = nil
	seen := 0
	for _, p := range sharedRecordWrites(src, &seen) {
		got = append(got, p.at)
	}
	if want := []string{"App.shared", "App.alias", "param"}; !slices.Equal(got, want) {
		t.Errorf("sharedRecordWrites = %v, want %v", got, want)
	}
	if seen != 5 {
		t.Errorf("records from outside that a write changes = %d, want 5", seen)
	}
}
