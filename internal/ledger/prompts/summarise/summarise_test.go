package summarise

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"testing"
)

// networkTouchExemptions names the only test function allowed to call
// NewHaiku(): the one whose whole point IS the no-key contract. It
// establishes safety by clearing ANTHROPIC_API_KEY via t.Setenv before the
// call, which the AST check below cannot verify semantically — so the
// exemption is by name, narrow, and explained here rather than silently
// widened. Any other NewHaiku() call in a test is exactly the hole this
// check exists to close: a test that sets a real key and forgets to
// override Do would wire straight to the real network.
var networkTouchExemptions = map[string]bool{
	"TestNoKeyMeansNilSummariser": true,
}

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
		for _, decl := range src.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			checkFuncForNetworkTouches(t, f, fn)
		}
	}
}

func checkFuncForNetworkTouches(t *testing.T, file string, fn *ast.FuncDecl) {
	t.Helper()
	exempt := networkTouchExemptions[fn.Name.Name]

	ast.Inspect(fn, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CompositeLit:
			if id, ok := x.Type.(*ast.Ident); ok && id.Name == "Haiku" {
				if !haikuLiteralHasDo(x) {
					t.Errorf("%s: %s: a Haiku{} literal with no Do field would fall through to the real network", file, fn.Name.Name)
				}
			}
		case *ast.CallExpr:
			if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "NewHaiku" && !exempt {
				t.Errorf("%s: %s: calls NewHaiku(), which wires Do to the real network whenever a key happens to be set — construct a Haiku{Do: ...} literal instead, or add this test to networkTouchExemptions with a reason", file, fn.Name.Name)
			}
		case *ast.SelectorExpr:
			pkg, ok := x.X.(*ast.Ident)
			if !ok {
				return true
			}
			switch pkg.Name {
			case "http":
				switch x.Sel.Name {
				case "DefaultClient", "DefaultTransport", "Get", "Post", "PostForm", "Head":
					t.Errorf("%s: %s: references http.%s — every test must supply Do instead of a real client or transport", file, fn.Name.Name, x.Sel.Name)
				}
			case "net":
				switch x.Sel.Name {
				case "Dial", "DialTimeout":
					t.Errorf("%s: %s: references net.%s — no test in this package may open a real connection", file, fn.Name.Name, x.Sel.Name)
				}
			case "httptest":
				switch x.Sel.Name {
				case "NewServer", "NewTLSServer":
					t.Errorf("%s: %s: references httptest.%s — this package fakes Do directly and should never need a real listener", file, fn.Name.Name, x.Sel.Name)
				}
			}
		}
		return true
	})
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
