package summarise

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"testing"
)

// TestNoTestTouchesTheNetwork is the package's own fail-closed check: every
// test in this package must supply Do and never fall through to a real HTTP
// client. It parses this package's own test sources rather than trusting a
// comment — the same reason leakscan's independence test shells out to
// `go list -deps` instead of asserting an import graph in prose.
func TestNoTestTouchesTheNetwork(t *testing.T) {
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatalf("globbing test files: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("no test files found — the check would pass vacuously")
	}

	fset := token.NewFileSet()
	for _, f := range files {
		src, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatalf("parsing %s: %v", f, err)
		}
		ast.Inspect(src, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CompositeLit:
				if id, ok := x.Type.(*ast.Ident); ok && id.Name == "Haiku" {
					if !haikuLiteralHasDo(x) {
						t.Errorf("%s: a Haiku{} literal with no Do field would fall through to the real network", f)
					}
				}
			case *ast.SelectorExpr:
				if pkg, ok := x.X.(*ast.Ident); ok && pkg.Name == "http" {
					switch x.Sel.Name {
					case "DefaultClient", "Get", "Post", "PostForm", "Head":
						t.Errorf("%s: references http.%s — every test must supply Do instead of a real client", f, x.Sel.Name)
					}
				}
			}
			return true
		})
	}
}

func haikuLiteralHasDo(x *ast.CompositeLit) bool {
	for _, elt := range x.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "Do" {
			return true
		}
	}
	return false
}
