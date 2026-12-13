// Package sourceguardtest is the machinery the source-scanning guards share:
// TestOnlySealKeyForBuildsSealers (internal/console) and
// TestBoxOpenersUseLoadedKeys (internal/appconfig). It lists and
// type-checks the module as a linux/amd64 build compiles it, and finds the
// identifiers a declaration writes. Each guard keeps its own rules,
// allowlists and fixtures. Only test files may import it;
// TestBoxOpenersUseLoadedKeys holds that.
package sourceguardtest

import (
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"testing"

	"golang.org/x/tools/go/packages"
)

// Env type-checks the files a linux/amd64 build compiles. Each guard checks
// the files build constraints leave out with a walk of its own.
func Env() []string {
	return append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0")
}

// List is every package under root ("./..."): names, imports and files
// only.
func List(t testing.TB, root string) []*packages.Package {
	t.Helper()
	cfg := &packages.Config{Dir: root, Env: Env(),
		Mode: packages.NeedName | packages.NeedImports | packages.NeedFiles}
	pkgs, err := packages.Load(cfg, "./...")
	if err != nil {
		t.Fatal(err)
	}
	if packages.PrintErrors(pkgs) > 0 {
		t.Fatal("listing the module failed")
	}
	return pkgs
}

// Load type-checks the named packages from source, with overlay laid over
// the files on disk (go list's overlay, so a fixture resolves exactly as
// real code would).
func Load(t testing.TB, root string, overlay map[string][]byte, paths []string) []*packages.Package {
	t.Helper()
	cfg := &packages.Config{Dir: root, Env: Env(), Overlay: overlay,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedSyntax |
			packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports}
	pkgs, err := packages.Load(cfg, paths...)
	if err != nil {
		t.Fatal(err)
	}
	if packages.PrintErrors(pkgs) > 0 {
		t.Fatal("type-checking the guarded packages failed")
	}
	return pkgs
}

// IsNamed reports whether typ is the named type pkgPath.name, or a pointer
// to it. The pointer matters for a composite literal: an element literal
// elided inside a []*T or map[K]*T is recorded with type *T.
func IsNamed(typ types.Type, pkgPath, name string) bool {
	typ = types.Unalias(typ)
	if p, ok := typ.(*types.Pointer); ok {
		typ = types.Unalias(p.Elem())
	}
	n, ok := typ.(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == pkgPath && n.Obj().Name() == name
}

// Writes is every identifier in decl that names something being written:
// the selector chain of an assignment's or an increment's target, of a
// range's assigned key and value, and of an operand whose address is taken
// (through the pointer, a write). With literalKeys, a composite literal's
// keys count too: a keyed literal writes each field it names.
func Writes(decl ast.Decl, literalKeys bool) map[*ast.Ident]bool {
	out := map[*ast.Ident]bool{}
	var mark func(e ast.Expr)
	mark = func(e ast.Expr) {
		switch e := e.(type) {
		case *ast.Ident:
			out[e] = true
		case *ast.SelectorExpr:
			out[e.Sel] = true
			mark(e.X)
		case *ast.IndexExpr:
			mark(e.X)
		case *ast.StarExpr:
			mark(e.X)
		case *ast.ParenExpr:
			mark(e.X)
		}
	}
	ast.Inspect(decl, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			if n.Tok != token.DEFINE {
				for _, e := range n.Lhs {
					mark(e)
				}
			}
		case *ast.IncDecStmt:
			mark(n.X)
		case *ast.RangeStmt:
			if n.Tok == token.ASSIGN {
				if n.Key != nil {
					mark(n.Key)
				}
				if n.Value != nil {
					mark(n.Value)
				}
			}
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				mark(n.X)
			}
		case *ast.CompositeLit:
			if !literalKeys {
				return true
			}
			for _, e := range n.Elts {
				if kv, ok := e.(*ast.KeyValueExpr); ok {
					if id, ok := kv.Key.(*ast.Ident); ok {
						out[id] = true
					}
				}
			}
		}
		return true
	})
	return out
}
