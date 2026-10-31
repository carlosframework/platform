package host

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

// TestAgentLeavesTheLeaseIdentityToTheProcess pins the production side of
// the two-box fleet test's seam (activator.ExecBackend.LeaseIdentity and
// LeaseTTL, fleettwobox_e2e_test.go): no ExecBackend this package builds
// outside its tests sets either, and nothing assigns them, so every box's
// instance lease names the process's own identity (lease.SetSelf) and lasts
// lease.LeaseTTL.
func TestAgentLeavesTheLeaseIdentityToTheProcess(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	seam := map[string]bool{"LeaseIdentity": true, "LeaseTTL": true}
	literals := 0
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CompositeLit:
				sel, ok := n.Type.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "ExecBackend" {
					return true
				}
				literals++
				for _, elt := range n.Elts {
					if kv, ok := elt.(*ast.KeyValueExpr); ok {
						if k, ok := kv.Key.(*ast.Ident); ok && seam[k.Name] {
							t.Errorf("%s: an ExecBackend sets %s", fset.Position(kv.Pos()), k.Name)
						}
					}
				}
			case *ast.SelectorExpr:
				// lease.LeaseTTL is the constant itself, not the field.
				if pkg, ok := n.X.(*ast.Ident); ok && pkg.Name == "lease" {
					return true
				}
				if seam[n.Sel.Name] {
					t.Errorf("%s: production code reaches .%s", fset.Position(n.Pos()), n.Sel.Name)
				}
			}
			return true
		})
	}
	if literals == 0 {
		t.Fatal("no ExecBackend literal found in the package: the agent's wiring moved, and this test no longer sees it")
	}
}
