package host

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every activator.ExecBackend this package builds to wake instances must
// carry RawInstanceDir, or the start rule's set-aside renames through the
// nested bind mount and every wake of an unmarked fleet copy is refused
// with EXDEV (v0.33.0 on a dev fleet box). rawDirExempt lists the
// literals that never wake anything, with the reason.
var rawDirExempt = map[string]string{
	"movesheldenv.go": "renders a held instance's env into a temporary directory; never restores or starts",
}

func TestExecBackendsCarryTheRawInstanceDir(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			sel, ok := lit.Type.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "ExecBackend" {
				return true
			}
			if x, ok := sel.X.(*ast.Ident); !ok || x.Name != "activator" {
				return true
			}
			found++
			if _, ok := rawDirExempt[path]; ok {
				return true
			}
			for _, el := range lit.Elts {
				kv, ok := el.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "RawInstanceDir" {
					if v, ok := kv.Value.(*ast.SelectorExpr); ok && v.Sel.Name == "RawInstanceDir" {
						if x, ok := v.X.(*ast.Ident); ok && x.Name == "layout" {
							return true
						}
					}
				}
			}
			t.Errorf("%s: an activator.ExecBackend without RawInstanceDir: layout.RawInstanceDir", path)
			return true
		})
	}
	if found < 2 {
		t.Fatalf("found %d ExecBackend literals; the scan is looking in the wrong place", found)
	}
}
