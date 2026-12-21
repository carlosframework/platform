// Package sourceguardtest is the machinery the source-scanning guards share:
// TestOnlySealKeyForBuildsSealers (internal/console),
// TestBoxOpenersUseLoadedKeys (internal/appconfig) and
// TestTLSKeyExchangeStaysHybrid (internal/edge). It lists and type-checks
// the module as a linux/amd64 build compiles it, or as any shipped target
// does (LoadFor, ShippedTargets), and finds the identifiers a declaration
// writes. Each guard keeps its own rules, allowlists and fixtures. Only test
// files may import it; TestBoxOpenersUseLoadedKeys holds that.
package sourceguardtest

import (
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// Env type-checks the files a linux/amd64 build compiles. Each guard checks
// the files build constraints leave out with a walk of its own.
func Env() []string { return EnvFor("linux", "amd64") }

// EnvFor is the go command's environment for one target, built as releases
// build it: no cgo, and no enclosing go.work.
func EnvFor(goos, goarch string) []string {
	return append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0", "GOWORK=off")
}

// crossTarget is one GOOS=... GOARCH=... pair in .amadan/checks/cross.
var crossTarget = regexp.MustCompile(`GOOS=([a-z0-9]+) GOARCH=([a-z0-9]+)`)

// ShippedTargets is every GOOS/GOARCH the module ships for: the targets
// .amadan/checks/cross cross-compiles, plus linux/amd64, which the gate
// builds. It reads them from the script, so a target added there is
// guarded too, and fails if it finds fewer than six: a script that no
// longer spells them GOOS=x GOARCH=y would otherwise shrink every
// per-target guard without a word. The order is sorted, goos then goarch.
func ShippedTargets(t testing.TB, root string) [][2]string {
	t.Helper()
	src, err := os.ReadFile(filepath.Join(root, ".amadan", "checks", "cross"))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[[2]string]bool{{"linux", "amd64"}: true}
	for i, line := range strings.Split(string(src), "\n") {
		n := strings.Count(line, "GOOS=")
		if n == 0 {
			continue
		}
		pairs := crossTarget.FindAllStringSubmatch(line, -1)
		for _, m := range pairs {
			seen[[2]string{m[1], m[2]}] = true
		}
		// GOOS="$GOOS" passes on the target a case arm chose; it names none.
		if len(pairs)+strings.Count(line, `GOOS="$`) != n {
			t.Fatalf(".amadan/checks/cross:%d sets GOOS in a form ShippedTargets cannot read (want GOOS=x GOARCH=y): %s", i+1, strings.TrimSpace(line))
		}
	}
	var out [][2]string
	for target := range seen {
		out = append(out, target)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i][0] != out[j][0] {
			return out[i][0] < out[j][0]
		}
		return out[i][1] < out[j][1]
	})
	if len(out) < 6 {
		t.Fatalf("found %d shipped targets in .amadan/checks/cross plus linux/amd64 (%v), want at least 6", len(out), out)
	}
	return out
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

// Load type-checks the named packages from source as linux/amd64 compiles
// them, with overlay laid over the files on disk (go list's overlay, so a
// fixture resolves exactly as real code would).
func Load(t testing.TB, root string, overlay map[string][]byte, paths []string) []*packages.Package {
	t.Helper()
	return LoadFor(t, root, "linux", "amd64", overlay, paths)
}

// LoadFor is Load for the target goos/goarch.
func LoadFor(t testing.TB, root, goos, goarch string, overlay map[string][]byte, paths []string) []*packages.Package {
	t.Helper()
	cfg := &packages.Config{Dir: root, Env: EnvFor(goos, goarch), Overlay: overlay,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedSyntax |
			packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports}
	pkgs, err := packages.Load(cfg, paths...)
	if err != nil {
		t.Fatal(err)
	}
	if packages.PrintErrors(pkgs) > 0 {
		t.Fatalf("type-checking the guarded packages for %s/%s failed", goos, goarch)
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
