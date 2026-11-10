package edge

// Every 503 the edge and the activator write carries Retry-After and names
// its site and box (#421 finding 1). The invariant is checked here over
// both packages' own code (not tests), with go/types:
//
//   - W1, a status write (http.Error's code, or the argument of any method
//     named WriteHeader) whose code is a constant must not be 503, except in
//     unavailable.go, which is the helper;
//   - W2, a status write whose code is not a constant is allowed only in a
//     method named WriteHeader (a wrapper passing its own caller's code on;
//     that caller's write is checked here like any other) or in a relay
//     listed in statusRelays, each with the reason it cannot be the
//     platform's own 503 or the way it routes one through the helper;
//   - W3, a constant 503 handed to any call as an argument is refused,
//     except to the relays that route a 503 through the helper
//     (unavailableRelays): so a relay or a local closure that writes its
//     code verbatim cannot be handed one;
//   - W4, every Unavailable and UnavailableHeader call names its site with
//     a constant matching answerSite, except in a site forwarder
//     (siteForwarders), whose own callers must pass a constant; and no two
//     call sites share a name;
//   - W5, a status writer (a WriteHeader method or http.Error) taken as a
//     value rather than called, outside the helper, is refused: W1-W3 see
//     calls only, so `write := w.WriteHeader; write(code)` would escape.
//
// Residual, by design: a 503 carried in a variable or a return value into
// a relay that writes its code verbatim. The relays listed are an upstream
// response's replay (the app's or a peer's), a static file's status and a
// held stream's upstream head: none is a platform answer.
//
// Fixtures under testdata/unavailable_guard are laid over this package and
// each must be reported for what it does.

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// statusRelays: function (Type.Method or Func) -> why its variable-code
// write is not a bare platform 503.
var statusRelays = map[string]string{
	"serveDemoPlain":                       "routes 503 through UnavailableHeader",
	"serveDemoHTML":                        "routes 503 through UnavailableHeader",
	"writeCached":                          "replays a cached upstream response",
	"heldTask.writeHeadAndBody":            "writes a held stream's upstream head",
	"staticSite.serveFile":                 "writes a static file's own status; its callers' constants are checked (W3)",
	"ExecBackend.MountInstanceKeyAdoption": "its fail closure writes the constant code it is handed; W3 refuses a 503",
	"demoTrafficWriter.commit":             "a buffering wrapper: commits the status its own WriteHeader was handed, and those writes are checked like any other",
}

// unavailableRelays may be handed a constant 503 (W3): each routes it
// through the helper.
var unavailableRelays = []string{"serveDemoPlain", "serveDemoHTML", "demoRefusalWriter.WriteHeader"}

// siteForwarders pass their site parameter on to the helper; argument
// index of the site in their own signature.
var siteForwarders = map[string]int{"admissionResponse": 2}

const unavailableGuardFixtureDir = "testdata/unavailable_guard"
const unavailableGuardFixturePrefix = "zz_unavailable_guard_fixture_"

// unavailableGuardFixtures: fixture -> what it must be reported for.
var unavailableGuardFixtures = map[string][]string{
	"clean.go":    nil,
	"bare.go":     {"zzBare: 503 written without the helper (http.Error)", "zzBareHeader: 503 written without the helper (WriteHeader)"},
	"named.go":    {"zzNamedConst: 503 written without the helper (WriteHeader)"},
	"variable.go": {"zzVariable: status written from a variable outside a relay"},
	"handed.go":   {"zzHanded: constant 503 handed to zzWriteCode", "zzWriteCode: status written from a variable outside a relay"},
	"closure.go":  {"zzClosureHandler: 503 written without the helper (WriteHeader)", "zzClosureError: 503 written without the helper (http.Error)"},
	"indirect.go": {"zzIndirect: WriteHeader taken as a value", "zzIndirectError: http.Error taken as a value", "zzIndirectError: constant 503 handed to fail", "zzParenCall: 503 written without the helper (WriteHeader)", "zzMethodExpr: WriteHeader taken as a value"},
	"site.go":     {"zzSiteVar: Unavailable site is not a constant", "zzSiteBad: Unavailable site \"Bad Site\" does not match answerSite", "zzSiteDup: Unavailable site \"wake-failed\" named twice"},
}

func loadUnavailablePackages(t *testing.T, fixtures ...string) []*packages.Package {
	t.Helper()
	dir, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	overlay := map[string][]byte{}
	for _, f := range fixtures {
		src, err := os.ReadFile(filepath.Join(unavailableGuardFixtureDir, f))
		if err != nil {
			t.Fatal(err)
		}
		overlay[filepath.Join(dir, unavailableGuardFixturePrefix+f)] = src
	}
	cfg := &packages.Config{Dir: dir, Overlay: overlay,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports}
	pkgs, err := packages.Load(cfg, ".", "../activator")
	if err != nil {
		t.Fatal(err)
	}
	if len(pkgs) != 2 {
		t.Fatalf("loaded %d packages, want edge and activator", len(pkgs))
	}
	for _, p := range pkgs {
		if len(p.Errors) > 0 {
			t.Fatalf("%s: %v", p.PkgPath, p.Errors)
		}
	}
	return pkgs
}

// unavailableFuncName is fd's name as statusRelays keys it.
func unavailableFuncName(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return fd.Name.Name
	}
	t := fd.Recv.List[0].Type
	if s, ok := t.(*ast.StarExpr); ok {
		t = s.X
	}
	if ix, ok := t.(*ast.IndexExpr); ok {
		t = ix.X
	}
	if id, ok := t.(*ast.Ident); ok {
		return id.Name + "." + fd.Name.Name
	}
	return fd.Name.Name
}

func is503(info *types.Info, e ast.Expr) bool {
	tv, ok := info.Types[e]
	if !ok || tv.Value == nil || tv.Value.Kind() != constant.Int {
		return false
	}
	v, exact := constant.Int64Val(tv.Value)
	return exact && v == 503
}

// calleeObj is the function or method a call names, or nil.
func calleeObj(info *types.Info, call *ast.CallExpr) types.Object {
	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		return info.Uses[f]
	case *ast.SelectorExpr:
		if sel, ok := info.Selections[f]; ok {
			return sel.Obj()
		}
		return info.Uses[f.Sel]
	}
	return nil
}

// objName is obj's name as statusRelays keys it (Type.Method or Func).
func objName(obj types.Object) string {
	fn, ok := obj.(*types.Func)
	if !ok {
		return obj.Name()
	}
	recv := fn.Type().(*types.Signature).Recv()
	if recv == nil {
		return fn.Name()
	}
	t := recv.Type()
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	if n, ok := t.(*types.Named); ok {
		return n.Obj().Name() + "." + fn.Name()
	}
	return fn.Name()
}

func isPkgFunc(obj types.Object, pkg, name string) bool {
	fn, ok := obj.(*types.Func)
	return ok && fn.Pkg() != nil && fn.Pkg().Path() == pkg && fn.Name() == name && fn.Type().(*types.Signature).Recv() == nil
}

const edgePkg = "github.com/carlosframework/platform/internal/edge"

type siteUse struct{ site, where string }

// unavailableProblems checks one file. Sites are collected into sites for
// the uniqueness check.
func unavailableProblems(info *types.Info, f *ast.File, helperFile bool, sites *[]siteUse) []string {
	var out []string
	for _, d := range f.Decls {
		var body ast.Node
		var name string
		var relay, wrapper bool
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Body == nil {
				continue
			}
			body, name = d.Body, unavailableFuncName(d)
			_, relay = statusRelays[name]
			wrapper = d.Recv != nil && d.Name.Name == "WriteHeader"
		case *ast.GenDecl:
			// A package-level var or const initializer (a handler
			// closure, say) is checked like a function body, with no
			// relay or wrapper excuse; it is named by its first name.
			body, name = d, genDeclName(d)
		default:
			continue
		}
		callFuns := map[ast.Expr]bool{}
		selNames := map[*ast.Ident]bool{}
		ast.Inspect(body, func(n ast.Node) bool {
			// W5: a status writer taken as a value (write := w.WriteHeader,
			// or http.Error passed on) escapes W1-W3, which see only calls.
			if sel, ok := n.(*ast.SelectorExpr); ok {
				selNames[sel.Sel] = true // judged as the selector, not again
			}
			if id, ok := n.(*ast.Ident); ok && selNames[id] {
				return true
			}
			// A method expression (http.ResponseWriter.WriteHeader(w,
			// code)) moves the code to the second argument; refuse it even
			// when called rather than follow it.
			if ref := statusWriterRef(info, n); ref != "" && (!callFuns[n.(ast.Expr)] || isMethodExpr(info, n)) && !helperFile {
				out = append(out, fmt.Sprintf("%s: %s taken as a value", name, ref))
			}
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			callFuns[ast.Unparen(call.Fun)] = true
			obj := calleeObj(info, call)
			var code ast.Expr
			kind := ""
			switch {
			case isPkgFunc(obj, "net/http", "Error") && len(call.Args) == 3:
				code, kind = call.Args[2], "http.Error"
			case obj != nil && obj.Name() == "WriteHeader" && len(call.Args) == 1:
				if b, ok := info.TypeOf(call.Args[0]).Underlying().(*types.Basic); ok && b.Info()&types.IsInteger != 0 {
					code, kind = call.Args[0], "WriteHeader"
				}
			}
			if code != nil && !helperFile {
				if tv := info.Types[code]; tv.Value != nil {
					if is503(info, code) && (obj == nil || !slices.Contains(unavailableRelays, objName(obj))) {
						out = append(out, fmt.Sprintf("%s: 503 written without the helper (%s)", name, kind))
					}
				} else if !wrapper && !relay {
					out = append(out, fmt.Sprintf("%s: status written from a variable outside a relay", name))
				}
			}
			// W3: a constant 503 as an argument.
			if code == nil && !helperFile {
				for _, a := range call.Args {
					if is503(info, a) {
						callee := "a call"
						if obj != nil {
							callee = objName(obj)
						}
						if !slices.Contains(unavailableRelays, callee) {
							out = append(out, fmt.Sprintf("%s: constant 503 handed to %s", name, callee))
						}
					}
				}
			}
			// W4: sites.
			if obj != nil && (isPkgFunc(obj, edgePkg, "Unavailable") || isPkgFunc(obj, edgePkg, "UnavailableHeader") || isPkgFunc(obj, edgePkg, "UnavailableNoRetry")) && len(call.Args) >= 2 && !helperFile {
				if _, fwd := siteForwarders[name]; fwd {
					return true
				}
				out = append(out, siteProblem(info, call.Args[1], name, sites)...)
			}
			if obj != nil {
				if i, fwd := siteForwarders[obj.Name()]; fwd && obj.Pkg() != nil && obj.Pkg().Path() == edgePkg && len(call.Args) > i {
					out = append(out, siteProblem(info, call.Args[i], name, sites)...)
				}
			}
			return true
		})
	}
	return out
}

// statusWriterRef names n if it refers to a status writer (a WriteHeader
// method or net/http.Error), whatever position it is in.
func statusWriterRef(info *types.Info, n ast.Node) string {
	var obj types.Object
	switch x := n.(type) {
	case *ast.SelectorExpr:
		if sel, ok := info.Selections[x]; ok {
			obj = sel.Obj()
		} else {
			obj = info.Uses[x.Sel]
		}
	case *ast.Ident:
		obj = info.Uses[x]
	default:
		return ""
	}
	if isPkgFunc(obj, "net/http", "Error") {
		return "http.Error"
	}
	if fn, ok := obj.(*types.Func); ok && fn.Name() == "WriteHeader" && fn.Type().(*types.Signature).Recv() != nil {
		return "WriteHeader"
	}
	return ""
}

func isMethodExpr(info *types.Info, n ast.Node) bool {
	sel, ok := n.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	s, ok := info.Selections[sel]
	return ok && s.Kind() == types.MethodExpr
}

// genDeclName is the first name a var or const declaration declares, for
// the guard's report.
func genDeclName(d *ast.GenDecl) string {
	for _, sp := range d.Specs {
		if vs, ok := sp.(*ast.ValueSpec); ok && len(vs.Names) > 0 {
			return vs.Names[0].Name
		}
	}
	return "declaration"
}

func siteProblem(info *types.Info, e ast.Expr, name string, sites *[]siteUse) []string {
	tv := info.Types[e]
	if tv.Value == nil || tv.Value.Kind() != constant.String {
		return []string{fmt.Sprintf("%s: Unavailable site is not a constant", name)}
	}
	s := constant.StringVal(tv.Value)
	if !answerSite.MatchString(s) {
		return []string{fmt.Sprintf("%s: Unavailable site %q does not match answerSite", name, s)}
	}
	*sites = append(*sites, siteUse{s, name})
	return nil
}

// duplicateSites reports every use of a site named more than once.
func duplicateSites(sites []siteUse) []string {
	count := map[string]int{}
	for _, u := range sites {
		count[u.site]++
	}
	var out []string
	for _, u := range sites {
		if count[u.site] > 1 {
			out = append(out, fmt.Sprintf("%s: Unavailable site %q named twice", u.where, u.site))
		}
	}
	return out
}

func checkUnavailable(pkgs []*packages.Package, only func(string) bool) []string {
	var out []string
	var sites []siteUse
	for _, p := range pkgs {
		for i, f := range p.Syntax {
			path := p.CompiledGoFiles[i]
			base := filepath.Base(path)
			if strings.HasSuffix(base, "_test.go") {
				continue
			}
			helper := p.PkgPath == edgePkg && base == "unavailable.go"
			var fs []siteUse
			probs := unavailableProblems(p.TypesInfo, f, helper, &fs)
			if only == nil || only(base) {
				out = append(out, probs...)
			}
			sites = append(sites, fs...)
		}
	}
	dups := duplicateSites(sites)
	for _, d := range dups {
		if only == nil || strings.HasPrefix(d, "zz") {
			out = append(out, d)
		}
	}
	sort.Strings(out)
	return out
}

// TestEvery503GoesThroughUnavailable is the invariant over the real code.
func TestEvery503GoesThroughUnavailable(t *testing.T) {
	pkgs := loadUnavailablePackages(t)
	if probs := checkUnavailable(pkgs, nil); len(probs) > 0 {
		t.Fatalf("503s outside the helper (#421 finding 1):\n  %s", strings.Join(probs, "\n  "))
	}
	// Every listed relay and forwarder still exists: a stale row would
	// excuse a later function of the same name.
	have := map[string]bool{}
	for _, p := range pkgs {
		for _, f := range p.Syntax {
			for _, d := range f.Decls {
				if fd, ok := d.(*ast.FuncDecl); ok {
					have[unavailableFuncName(fd)] = true
				}
			}
		}
	}
	for name := range statusRelays {
		if !have[name] {
			t.Errorf("statusRelays names %s, which no longer exists", name)
		}
	}
	for _, name := range append(slices.Clone(unavailableRelays), "admissionResponse") {
		if !have[name] {
			t.Errorf("%s is listed but no longer exists", name)
		}
	}
}

// TestUnavailableGuardFixtures proves the guard reports each shape.
func TestUnavailableGuardFixtures(t *testing.T) {
	names := make([]string, 0, len(unavailableGuardFixtures))
	for f := range unavailableGuardFixtures {
		names = append(names, f)
	}
	sort.Strings(names)
	for _, f := range names {
		t.Run(f, func(t *testing.T) {
			pkgs := loadUnavailablePackages(t, f)
			got := checkUnavailable(pkgs, func(base string) bool { return base == unavailableGuardFixturePrefix+f })
			want := slices.Clone(unavailableGuardFixtures[f])
			sort.Strings(want)
			if !slices.Equal(got, want) {
				t.Fatalf("fixture %s:\n got  %q\n want %q", f, got, want)
			}
		})
	}
}
