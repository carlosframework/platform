package host

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"testing"
)

func TestExecSandboxResolverCallers(t *testing.T) {
	// The decisions themselves are TestDemoBoxSandboxMustBeExplicit's
	// table; this binds the tested helpers to their production callers.
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, binding := range []struct{ file, caller, callee string }{
		{"internal/host/agent.go", "runAgent", "execSandboxConfig"},
		{"internal/host/claimstop_run.go", "RunInstanceControl", "execSandboxConfig"},
		{"internal/host/execsandbox.go", "execSandboxConfig", "Configure"},
		{"internal/instancectl/sandbox.go", "SandboxSettingsFromEnvironment", "Configure"},
		{"internal/execsandbox/config.go", "Configure", "ResolveFromEnv"},
		{"internal/host/execsandboxfloor.go", "sandboxMode", "ResolveFromEnv"},
		{"internal/host/execsandboxfloor.go", "RunSystemExecSandboxAllowsPrev", "sandboxAllowsPrev"},
		{"internal/host/execsandboxfloor.go", "sandboxAllowsPrev", "sandboxAllows"},
		{"internal/host/execsandboxfloor.go", "sandboxAllows", "sandboxMode"},
		{"internal/host/runscensure.go", "ensureRunsc", "runscRequired"},
		{"internal/host/runscensure.go", "runscRequired", "ResolveFromEnv"},
	} {
		tree, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, binding.file), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, decl := range tree.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != binding.caller {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				name := ""
				switch f := call.Fun.(type) {
				case *ast.Ident:
					name = f.Name
				case *ast.SelectorExpr:
					name = f.Sel.Name
				}
				if name == binding.callee {
					found = true
				}
				return true
			})
		}
		if !found {
			t.Fatalf("%s: %s no longer calls %s", binding.file, binding.caller, binding.callee)
		}
	}
}
