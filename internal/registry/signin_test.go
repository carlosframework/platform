package registry

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// The sign-in gate's registry half (#852; spec
// docs/superpowers/specs/2026-12-07-signin-gate-design.md §5.2): the signin
// column, kept as a pair with gate.

const (
	signinTestCol  = "https://console.example.com 0123456789abcdef0123456789abcdef"
	signinTestCol2 = "https://console.example.com fedcba9876543210fedcba9876543210"
)

func signinPair(t *testing.T, reg *Registry, host string) [2]string {
	t.Helper()
	rt := mustRoute(t, reg, host)
	return [2]string{rt.Gate, rt.SignIn}
}

// The pair rule from #1750: an incoming empty gate keeps the stored gate
// AND signin, whatever signin it carries; any other gate replaces both.
func TestSigninUpsertKeepsGatePair(t *testing.T) {
	reg := openTestRegistry(t)
	const host = "shop.bab.apps.example.com"
	row := func(gate, signin string) Route {
		return Route{Host: host, Kind: "static", Status: "ready", Gate: gate, SignIn: signin}
	}
	steps := []struct {
		name string
		in   Route
		want [2]string
	}{
		{"insert", row("$2a$10$one", signinTestCol), [2]string{"$2a$10$one", signinTestCol}},
		{"a writer that predates both columns", row("", ""), [2]string{"$2a$10$one", signinTestCol}},
		{"an empty gate with a signin keeps the pair", row("", signinTestCol2), [2]string{"$2a$10$one", signinTestCol}},
		{"a gate with no signin replaces both", row("$2a$10$two", ""), [2]string{"$2a$10$two", ""}},
		{"a gate with a signin replaces both", row("$2a$10$three", signinTestCol2), [2]string{"$2a$10$three", signinTestCol2}},
		{"an empty gate keeps the new pair", row("", ""), [2]string{"$2a$10$three", signinTestCol2}},
	}
	for _, s := range steps {
		if err := reg.Upsert(s.in); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		if got := signinPair(t, reg, host); got != s.want {
			t.Fatalf("%s: (gate, signin) = %q, want %q", s.name, got, s.want)
		}
	}
}

// SetGate writes the pair in one UPDATE, locally and through the remote
// dispatcher, both ways; an unmatched host and a forward row are errors.
func TestSigninSetGateWritesPair(t *testing.T) {
	local := openTestRegistry(t)
	remote, _ := remoteTestRegistry(t)
	for name, reg := range map[string]*Registry{"local": local, "remote": remote} {
		t.Run(name, func(t *testing.T) {
			const host = "shop.bab.apps.example.com"
			if err := reg.Upsert(Route{Host: host, Kind: "static", Status: "ready", Gate: "$2a$10$pw"}); err != nil {
				t.Fatal(err)
			}
			for _, want := range [][2]string{
				{"$2a$10$unknowable", signinTestCol},
				{"$2a$10$next", signinTestCol2},
				{"$2a$10$pw", ""},
				{"", ""},
			} {
				if err := reg.SetGate(host, want[0], want[1]); err != nil {
					t.Fatal(err)
				}
				if got := signinPair(t, reg, host); got != want {
					t.Fatalf("after SetGate%q: (gate, signin) = %q", want, got)
				}
			}
			if err := reg.SetGate("nobody.example.com", "$2a$10$x", signinTestCol); err == nil {
				t.Fatal("SetGate on an unmatched host: want an error")
			}
			fwd := validForward("fwd.example.com", "home")
			if err := reg.PutForward(fwd); err != nil {
				t.Fatal(err)
			}
			if err := reg.SetGate(fwd.Host, "$2a$10$x", signinTestCol); err == nil {
				t.Fatal("SetGate on a forward row: want an error")
			}
			if got := mustRoute(t, reg, fwd.Host); got.Gate != "" || got.SignIn != "" {
				t.Fatalf("forward row after a refused SetGate: gate %q signin %q", got.Gate, got.SignIn)
			}
		})
	}
}

// Gated is the one answer to "is this route gated": a password gate, a
// sign-in gate, or a row carrying signin alone (never written by the
// converge, refused closed if it ever is).
func TestSigninRouteGated(t *testing.T) {
	for _, c := range []struct {
		gate, signin string
		want         bool
	}{
		{"", "", false},
		{"$2a$10$pw", "", true},
		{"$2a$10$unknowable", signinTestCol, true},
		{"", signinTestCol, true},
	} {
		if got := (Route{Gate: c.gate, SignIn: c.signin}).Gated(); got != c.want {
			t.Errorf("Route{Gate: %q, SignIn: %q}.Gated() = %v, want %v", c.gate, c.signin, got, c.want)
		}
	}
}

// A signin set, changed or cleared moves both digests (the edge reloads; a
// restore reproduces it), and a registry that never set one digests as it
// did before the column existed.
func TestSigninFingerprint(t *testing.T) {
	reg := openTestRegistry(t)
	const host = "shop.bab.apps.example.com"
	if err := reg.Upsert(Route{Host: host, Kind: "static", Status: "ready", Gate: "$2a$10$pw"}); err != nil {
		t.Fatal(err)
	}
	fp := func() [2]string {
		t.Helper()
		f, err := reg.Fingerprint()
		if err != nil {
			t.Fatal(err)
		}
		s, err := reg.SnapshotFingerprint()
		if err != nil {
			t.Fatal(err)
		}
		return [2]string{f, s}
	}
	base := fp()
	seen := map[string]string{base[0]: "password gate"}
	for _, step := range []struct{ name, signin string }{{"signin set", signinTestCol}, {"signin changed", signinTestCol2}} {
		if err := reg.SetGate(host, "$2a$10$pw", step.signin); err != nil {
			t.Fatal(err)
		}
		got := fp()
		if prev, dup := seen[got[0]]; dup {
			t.Fatalf("%s: Fingerprint matches %s: the edge would keep its old map", step.name, prev)
		}
		if got[1] == base[1] {
			t.Fatalf("%s: SnapshotFingerprint did not move", step.name)
		}
		seen[got[0]] = step.name
	}
	if err := reg.SetGate(host, "$2a$10$pw", ""); err != nil {
		t.Fatal(err)
	}
	if got := fp(); got != base {
		t.Fatalf("digests after clearing signin = %q, want the originals %q", got, base)
	}
}

// An older registry gains the column on open, every row reading ""; a
// read-only reader (root's) over a table the agent has not migrated yet
// reads "" too.
func TestSigninRegistryMigratesColumn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.db")
	w, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	const host = "shop.bab.apps.example.com"
	if err := w.Upsert(Route{Host: host, Kind: "static", Status: "ready", Gate: "$2a$10$pw"}); err != nil {
		t.Fatal(err)
	}
	w.Close()
	dropRouteColumns(t, path, "signin")

	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ro.Get(host)
	ro.Close()
	if err != nil || got == nil || got.SignIn != "" || got.Gate != "$2a$10$pw" {
		t.Fatalf("read-only Get without the column = %+v, %v", got, err)
	}

	reg, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	var typ, dflt string
	var notnull int
	if err := reg.sql.QueryRow(`SELECT type, "notnull", dflt_value FROM pragma_table_info('routes') WHERE name = 'signin'`).Scan(&typ, &notnull, &dflt); err != nil {
		t.Fatalf("routes.signin after open: %v", err)
	}
	if typ != "TEXT" || notnull != 1 || dflt != "''" {
		t.Fatalf("routes.signin = %s notnull=%d default %s, want TEXT NOT NULL DEFAULT ''", typ, notnull, dflt)
	}
	if got := signinPair(t, reg, host); got != [2]string{"$2a$10$pw", ""} {
		t.Fatalf("(gate, signin) after migration = %q", got)
	}
	if err := reg.SetGate(host, "$2a$10$unknowable", signinTestCol); err != nil {
		t.Fatal(err)
	}
	if got := signinPair(t, reg, host); got != [2]string{"$2a$10$unknowable", signinTestCol} {
		t.Fatalf("(gate, signin) after SetGate = %q", got)
	}
}

// signinGateTestAllowlist is every function in internal/edge, internal/host
// and internal/provision that may compare a registry.Route's Gate with ""
// itself, and how many times: each must tell a password gate from a
// sign-in gate, so it tests SignIn first and keeps its Gate test. Every
// other "is this route gated" question is Route.Gated(). A site that moves
// (Task 6 extracts the login-POST block from ServeHTTP) moves its entry in
// the same commit.
var signinGateTestAllowlist = map[string]int{
	// The gate step: a sign-in target, then a password gate.
	"edge.(*Edge).admitGate": 1,
	// The login POST: the tunnel body kept only for an ungated -tunnel row
	// (edge.go, settleLoginPost, readLoginBody's caller), and the 404 for a
	// login POST on an ungated route (ServeHTTP).
	"edge.(*Edge).settleLoginPost": 1,
	"edge.(*Edge).ServeHTTP":       1,
}

// TestSigninGateTestsUseGated walks the production sources of the three
// packages that ask whether a route is gated, type-checked from the module
// root, and refuses a comparison of registry.Route's Gate field with ""
// anywhere but the allowlist (spec §5.2: "Route.Gated() ... used at every
// gate test. A guard test pins that."). The counts are exact, so the
// allowlist is also this guard's positive control: a walk that stopped
// seeing compares would fail on it.
func TestSigninGateTestsUseGated(t *testing.T) {
	if testing.Short() {
		t.Skip("type-checks three packages")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("module root %s: %v", root, err)
	}
	cfg := &packages.Config{Dir: root,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports}
	pkgs, err := packages.Load(cfg, "./internal/edge", "./internal/host", "./internal/provision")
	if err != nil {
		t.Fatal(err)
	}
	if len(pkgs) != 3 {
		t.Fatalf("loaded %d packages, want 3", len(pkgs))
	}
	got := map[string]int{}
	var where []string
	for _, p := range pkgs {
		if len(p.Errors) > 0 {
			t.Fatalf("%s: %v", p.PkgPath, p.Errors)
		}
		gateField := routeGateField(p)
		if gateField == nil {
			t.Fatalf("%s: registry.Route's Gate field not found", p.PkgPath)
		}
		for _, f := range p.Syntax {
			name := p.Fset.Position(f.Pos()).Filename
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			for _, d := range f.Decls {
				fn := declName(p.Name, d)
				ast.Inspect(d, func(n ast.Node) bool {
					b, ok := n.(*ast.BinaryExpr)
					if !ok || (b.Op != token.EQL && b.Op != token.NEQ) {
						return true
					}
					if isGateSel(p.TypesInfo, gateField, b.X) && isEmptyString(b.Y) ||
						isGateSel(p.TypesInfo, gateField, b.Y) && isEmptyString(b.X) {
						got[fn]++
						where = append(where, fmt.Sprintf("%s (%s)", p.Fset.Position(b.Pos()), fn))
					}
					return true
				})
			}
		}
	}
	sort.Strings(where)
	for fn, n := range got {
		if want, ok := signinGateTestAllowlist[fn]; !ok {
			t.Errorf("%s compares Route.Gate with \"\" %d time(s): use Route.Gated(), or name it in signinGateTestAllowlist if it must tell a password gate from a sign-in gate", fn, n)
		} else if n != want {
			t.Errorf("%s compares Route.Gate with \"\" %d time(s), allowlisted %d", fn, n, want)
		}
	}
	for fn, want := range signinGateTestAllowlist {
		if _, ok := got[fn]; !ok {
			t.Errorf("allowlisted %s (%d) compares Route.Gate with \"\" nowhere: a moved site moves its entry", fn, want)
		}
	}
	if t.Failed() {
		t.Logf("every Route.Gate compare with \"\":\n  %s", strings.Join(where, "\n  "))
	}
}

// routeGateField is registry.Route's Gate field as p's imports see it.
func routeGateField(p *packages.Package) *types.Var {
	reg, ok := p.Imports["github.com/carlosframework/platform/internal/registry"]
	if !ok || reg.Types == nil {
		return nil
	}
	obj := reg.Types.Scope().Lookup("Route")
	if obj == nil {
		return nil
	}
	st, ok := obj.Type().Underlying().(*types.Struct)
	if !ok {
		return nil
	}
	for i := 0; i < st.NumFields(); i++ {
		if st.Field(i).Name() == "Gate" {
			return st.Field(i)
		}
	}
	return nil
}

func isGateSel(info *types.Info, field *types.Var, e ast.Expr) bool {
	sel, ok := ast.Unparen(e).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	s, ok := info.Selections[sel]
	return ok && s.Kind() == types.FieldVal && s.Obj() == field
}

func isEmptyString(e ast.Expr) bool {
	lit, ok := ast.Unparen(e).(*ast.BasicLit)
	return ok && lit.Kind == token.STRING && (lit.Value == `""` || lit.Value == "``")
}

// declName is "pkg.Func", "pkg.(*T).Method" or "pkg.T.Method" for a function
// declaration, and "pkg.<var>" for anything else.
func declName(pkg string, d ast.Decl) string {
	fd, ok := d.(*ast.FuncDecl)
	if !ok {
		return pkg + ".<var>"
	}
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return pkg + "." + fd.Name.Name
	}
	recv := fd.Recv.List[0].Type
	if ix, ok := recv.(*ast.IndexExpr); ok {
		recv = ix.X
	}
	switch r := recv.(type) {
	case *ast.StarExpr:
		x := r.X
		if ix, ok := x.(*ast.IndexExpr); ok {
			x = ix.X
		}
		if id, ok := x.(*ast.Ident); ok {
			return pkg + ".(*" + id.Name + ")." + fd.Name.Name
		}
	case *ast.Ident:
		return pkg + "." + r.Name + "." + fd.Name.Name
	}
	return pkg + ".?." + fd.Name.Name
}
