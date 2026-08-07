package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const modulePath = "github.com/carlosframework/platform"

// The sub-verbs a command declares must be the ones its run func actually
// dispatches — read out of the source, not out of a second hand-written
// list. Without this, `carlos ledger <TAB>` would keep offering a sub-verb
// someone deleted, and stay silent about one they added; the completion
// table would rot exactly the way the help text did before it became data.
//
// It reads both directions, so adding a case to a dispatch switch fails
// here until the table lists it.
func TestDeclaredSubVerbsMatchDispatch(t *testing.T) {
	for _, c := range commands {
		if c.run == nil || c.hidden {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			got := dispatchedSubVerbs(t, c.run)
			want := slices.Clone(c.subs)
			slices.Sort(got)
			slices.Sort(want)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s dispatches %v, table declares %v", c.name, got, want)
			}
		})
	}
}

// dispatchedSubVerbs reads the string cases of the sub-verb switch inside
// fn. A command with no such switch (ship, route, edge) yields none.
func dispatchedSubVerbs(t *testing.T, fn func([]string)) []string {
	t.Helper()
	pkg, name := splitFuncName(t, runtime.FuncForPC(reflect.ValueOf(fn).Pointer()).Name())
	decl := findFunc(t, packageDir(t, pkg), name)

	var subs []string
	ast.Inspect(decl, func(n ast.Node) bool {
		sw, ok := n.(*ast.SwitchStmt)
		if !ok || !isSubVerbSwitch(sw.Tag) {
			return true
		}
		for _, stmt := range sw.Body.List {
			clause, ok := stmt.(*ast.CaseClause)
			if !ok {
				continue
			}
			for _, expr := range clause.List {
				lit, ok := expr.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				v, err := strconv.Unquote(lit.Value)
				if err != nil {
					continue
				}
				// The usage arm — `case "", "-h", "--help", "help":` in
				// internal/ops — is how a family answers "no sub-verb given",
				// not a verb of its own. Nothing to complete there.
				if v == "" || v == "help" || strings.HasPrefix(v, "-") {
					continue
				}
				subs = append(subs, v)
			}
		}
		return true
	})
	return subs
}

// isSubVerbSwitch recognizes the two shapes the families dispatch with:
// `switch args[0]` everywhere in package main, and `switch verb` in
// internal/ops, which pops the verb off args first.
func isSubVerbSwitch(tag ast.Expr) bool {
	switch tag := tag.(type) {
	case *ast.Ident:
		return tag.Name == "verb"
	case *ast.IndexExpr:
		x, ok := tag.X.(*ast.Ident)
		if !ok || x.Name != "args" {
			return false
		}
		i, ok := tag.Index.(*ast.BasicLit)
		return ok && i.Value == "0"
	}
	return false
}

// splitFuncName turns "github.com/…/internal/ops.Run" into its package path
// and function name. A run func that is a closure or a method would not
// split this way, and the table has none — if that changes, this fails loudly
// rather than silently skipping the check.
func splitFuncName(t *testing.T, full string) (pkg, name string) {
	t.Helper()
	i := strings.LastIndex(full, ".")
	if i < 0 {
		t.Fatalf("cannot read a package out of func name %q", full)
	}
	pkg, name = full[:i], full[i+1:]
	if strings.Contains(name, "func") && strings.Contains(name, ".") {
		t.Fatalf("%q is not a plain top-level func; the sub-verb check cannot read it", full)
	}
	return pkg, name
}

func packageDir(t *testing.T, pkg string) string {
	t.Helper()
	rest, ok := strings.CutPrefix(pkg, modulePath)
	if !ok {
		t.Fatalf("package %q is outside this module", pkg)
	}
	if rest == "" {
		return "."
	}
	return "." + rest
}

// findFunc parses every non-test file in dir and returns the declaration of
// the named top-level func.
func findFunc(t *testing.T, dir, name string) *ast.FuncDecl {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	fset := token.NewFileSet()
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if ok && fn.Recv == nil && fn.Name.Name == name {
				return fn
			}
		}
	}
	t.Fatalf("no func %s in %s", name, dir)
	return nil
}
