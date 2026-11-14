package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// moduleGoFiles parses every non-test .go file of the module, testdata,
// vendored and hidden trees aside.
func moduleGoFiles(t *testing.T) map[string]*ast.File {
	t.Helper()
	fset := token.NewFileSet()
	out := map[string]*ast.File{}
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != "." && (strings.HasPrefix(d.Name(), ".") || d.Name() == "testdata" || d.Name() == "vendor") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(path)] = f
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// isSel reports whether e is pkg.name.
func isSel(e ast.Expr, pkg, name string) bool {
	s, ok := e.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := s.X.(*ast.Ident)
	return ok && id.Name == pkg && s.Sel.Name == name
}

// The mailer's peer rule (design decision 3) is decided in one place: every
// mailer.Config built outside internal/mailer's own tests sets PeerOK to
// exactly instancectl.EdgeMainPIDPeer(). The rule itself is tested in
// internal/mailer and internal/instancectl; this pins that the production
// server is given it (Task 3 review P2-1: an admit-all rule there passed
// every other test). It needs no carlos user, which EdgeMainPIDPeer's
// construction does.
func TestMailerServeIsGivenTheEdgePeerRule(t *testing.T) {
	files := moduleGoFiles(t)
	configs := 0
	for path, f := range files {
		if strings.HasPrefix(path, "internal/mailer/") {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok || !isSel(lit.Type, "mailer", "Config") {
				return true
			}
			configs++
			var peer ast.Expr
			for _, el := range lit.Elts {
				if kv, ok := el.(*ast.KeyValueExpr); ok {
					if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "PeerOK" {
						peer = kv.Value
					}
				}
			}
			call, ok := peer.(*ast.CallExpr)
			if !ok || !isSel(call.Fun, "instancectl", "EdgeMainPIDPeer") || len(call.Args) != 0 {
				t.Errorf("%s: a mailer.Config whose PeerOK is not instancectl.EdgeMainPIDPeer()", path)
			}
			return true
		})
	}
	if configs != 1 {
		t.Fatalf("found %d mailer.Config literals outside internal/mailer, want exactly the one in mailer_cli.go", configs)
	}
}

// EdgePeerRuleFor is a test seam (Task 3 review P3): no production code may
// call it, since it takes the uid and the main pid from its caller.
func TestEdgePeerRuleForHasNoProductionCaller(t *testing.T) {
	for path, f := range moduleGoFiles(t) {
		ast.Inspect(f, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if isSel(call.Fun, "instancectl", "EdgePeerRuleFor") {
					t.Errorf("%s calls instancectl.EdgePeerRuleFor", path)
				}
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "EdgePeerRuleFor" {
					t.Errorf("%s calls EdgePeerRuleFor", path)
				}
			}
			return true
		})
	}
}
