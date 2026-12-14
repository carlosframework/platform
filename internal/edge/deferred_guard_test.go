package edge

// Every deferred delivery asks deferredDeliveryAllowed first (#1689 R3 I1).
// A deferred delivery serves a visitor after the request's own admission,
// from something that admission did not see: a held stream's leg, opened
// from the request admitted at the stream's start, or an entry in the far
// asset cache, which serves another box's app. The one helper decides
// whether either may serve: the admitted route and app still published for
// the host, and that app's rules confirmed and empty.
//
// This test scans the package's own code (not tests) for every call of a
// delivery primitive:
//
//   - serveAssetEntry, which answers from a stored entry;
//   - a local closure that wraps serveAssetEntry (its calls stand for it);
//   - openLeg, which runs a held leg's proxy;
//   - a heldTask literal, which starts a held stream.
//
// Every call must be listed below, by function and primitive, numbered in
// source order: a new one fails until it is named. A deferred site must be
// guarded by a positive decision of deferredDeliveryAllowed that dominates
// it: a guard `if !deferredDeliveryAllowed(...) { ...; return }` earlier in
// an enclosing block, or the helper in a conjunct to the left of the site in
// the same condition. Positive means the site is reached only when the
// helper was called and answered true (#1689 R4 P2): a negated call, a
// guard that skips or inverts the helper, or a disjunction one of whose
// alternatives does not need the helper, is refused. The one exception is a
// site's declared local path (localWhenNil): leadAssetFill's
// `farOwner == nil` alternative, sound because every caller of
// leadAssetFill is inventoried below, and only the local ones pass nil.
// A site marked adjacent (one that follows a wait) takes the guard in its
// own condition or in the statement just before it, with nothing in
// between. Every other site says why it is not deferred.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

const deferredHelper = "deferredDeliveryAllowed"

// deferredSite is how one delivery site must be guarded.
type deferredSite struct {
	// adjacent: the helper in the site's own condition, or in the
	// statement just before it.
	adjacent bool
	// exempt is why the site is not a deferred delivery; "" for one that
	// is, and must be guarded.
	exempt string
	// localWhenNil names a parameter of the site's function whose
	// `<name> == nil` alternative is the local path: it may stand beside
	// the helper in a disjunction. Only leadAssetFill has one, and its
	// callers are inventoried (leadAssetFillCallers).
	localWhenNil string
}

// deferredSites names every delivery site in the package.
var deferredSites = map[string]deferredSite{
	// The held stream's start, right after its registration: a sleeping
	// app that gained rules is never held (R3 P2).
	"Edge.serveHeld heldTask#1": {adjacent: true},
	// Every held leg's open, the first included (R3 P1-2).
	"heldTask.run openLeg#1": {adjacent: true},
	// A far store hit: the entry check dominates it. Protection, the store
	// lookup and the throttle run between them (R4 P1-3, an accepted
	// limit), but no wait.
	"Edge.serveAssetFar hit#1": {},
	// A joined far waiter, after its wait (R2 P1-5).
	"Edge.serveAssetFar hit#2": {adjacent: true},
	// A buffered fill leader, after its fill (R3 P1-1): the far catch
	// passes its owner, and the helper must allow it; a home's own leader
	// passes none (leadAssetFillCallers).
	"Edge.leadAssetFill serveAssetEntry#1": {adjacent: true, localWhenNil: "farOwner"},

	"Edge.serveAssetFar serveAssetEntry#1":        {exempt: "the hit closure's body: its calls are the far sites above"},
	"Edge.serveAssetLocal serveAssetEntry#1":      {exempt: "a hit for this box's own route, after this request's edgeRulesAdmit"},
	"Edge.serveAssetLocal serveAssetEntry#2":      {exempt: "a waiter for this box's own route, admitted by this request's edgeRulesAdmit like any request in flight"},
	"Edge.serveAssetFillForHop serveAssetEntry#1": {exempt: "the serveHit closure's body: its calls are listed"},
	"Edge.serveAssetFillForHop serveHit#1":        {exempt: "a home answering a fill hop for its own route, after this request's edgeRulesAdmit"},
	"Edge.serveAssetFillForHop serveHit#2":        {exempt: "a home's waiter for its own route, admitted by this request's edgeRulesAdmit"},
	"Edge.servePage serveAssetEntry#1":            {exempt: "a page cache hit for this box's own route, after this request's edgeRulesAdmit"},
	"Edge.serveImageEntry serveAssetEntry#1":      {exempt: "an image variant or its source, for this box's own route, after this request's edgeRulesAdmit and the same check of the source path (serveImageLocal)"},
}

// leadAssetFillCaller is one call of leadAssetFill: far for the far catch,
// which must pass its owner as &route; local for a home's own fill, which
// must pass nil. why says which it is.
type leadAssetFillCaller struct {
	far bool
	why string
}

// leadAssetFillCallers names every call of leadAssetFill (#1689 R4 P2). A
// nil farOwner selects leadAssetFill's local path, which delivers without
// the helper, so a new caller fails until it is named here, and a far
// caller passing nil fails.
var leadAssetFillCallers = map[string]leadAssetFillCaller{
	"Edge.serveAssetLocal leadAssetFill#1":      {why: "this box's own route, after this request's edgeRulesAdmit (ServeHTTP admits the selected upstream first)"},
	"Edge.serveAssetFillForHop leadAssetFill#1": {why: "a home filling for its own route, after this request's edgeRulesAdmit"},
	"Edge.serveAssetFar leadAssetFill#1":        {far: true, why: "the far catch: another box's app, served from this box's store"},
}

// deferredScanSite is one delivery primitive call found in the source.
type deferredScanSite struct {
	name  string
	pos   token.Position
	stack []ast.Node // the FuncDecl down to the call, inclusive
}

func TestDeferredDeliverySitesAskTheHelper(t *testing.T) {
	sites := scanDeferredSites(t, ".")
	found := map[string]bool{}
	for _, s := range sites {
		found[s.name] = true
		want, ok := deferredSites[s.name]
		if !ok {
			t.Errorf("%s: delivery site %q is not listed in deferredSites: name it, and guard it with %s if it is deferred", s.pos, s.name, deferredHelper)
			continue
		}
		if want.exempt != "" {
			continue
		}
		if want.localWhenNil != "" && !strings.HasPrefix(s.name, "Edge.leadAssetFill ") {
			t.Errorf("%s: %q declares a local path, but only leadAssetFill's callers are inventoried", s.pos, s.name)
		}
		if err := deferredGuarded(s.stack, want); err != nil {
			t.Errorf("%s: deferred delivery site %q: %v", s.pos, s.name, err)
		}
	}
	var missing []string
	for name := range deferredSites {
		if !found[name] {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	for _, name := range missing {
		t.Errorf("listed delivery site %q was not found: update deferredSites", name)
	}
}

// TestDeferredLeadAssetFillCallers: every call of leadAssetFill is named in
// leadAssetFillCallers, and passes the owner its status says (#1689 R4 P2).
func TestDeferredLeadAssetFillCallers(t *testing.T) {
	for _, p := range leadAssetFillCallerProblems(t, ".", leadAssetFillCallers) {
		t.Error(p)
	}
}

// The inventory refuses a new caller, a far caller passing nil, a local
// caller passing an owner, a far owner that is not &route, a listed caller
// that is gone, and leadAssetFill taken as a value.
func TestDeferredLeadAssetFillCallerFixtures(t *testing.T) {
	dir := t.TempDir()
	src := `package fixture

type E struct{}

func (E) leadAssetFill(w int, farOwner *int, done func()) {}

func local(e E) { e.leadAssetFill(1, nil, nil) }
func far(e E, rt int) { e.leadAssetFill(1, &rt, nil) }
func farNil(e E) { e.leadAssetFill(1, nil, nil) }
func farVar(e E, rt *int) { e.leadAssetFill(1, rt, nil) }
func localOwner(e E, rt int) { e.leadAssetFill(1, &rt, nil) }
func unlisted(e E) { e.leadAssetFill(1, nil, nil) }
func value(e E) { f := e.leadAssetFill; f(1, nil, nil) }
`
	if err := os.WriteFile(filepath.Join(dir, "fixture.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	inv := map[string]leadAssetFillCaller{
		"local leadAssetFill#1":      {},
		"far leadAssetFill#1":        {far: true},
		"farNil leadAssetFill#1":     {far: true},
		"farVar leadAssetFill#1":     {far: true},
		"localOwner leadAssetFill#1": {},
		"gone leadAssetFill#1":       {},
	}
	got := leadAssetFillCallerProblems(t, dir, inv)
	want := []string{"farNil leadAssetFill#1", "farVar leadAssetFill#1", "localOwner leadAssetFill#1", "unlisted leadAssetFill#1", "gone leadAssetFill#1", "value"}
	if len(got) != len(want) {
		t.Errorf("problems %q, want one for each of %q", got, want)
	}
	for _, w := range want {
		hit := false
		for _, p := range got {
			hit = hit || strings.Contains(p, w)
		}
		if !hit {
			t.Errorf("no problem names %q: %q", w, got)
		}
	}
	for _, ok := range []string{"\"local leadAssetFill#1\"", "\"far leadAssetFill#1\""} {
		for _, p := range got {
			if strings.Contains(p, ok) {
				t.Errorf("a sound caller was refused: %s", p)
			}
		}
	}
}

// The scan reports an unguarded or unlisted site, and accepts both guard
// forms.
func TestDeferredGuardScanFixtures(t *testing.T) {
	dir := t.TempDir()
	src := `package fixture

func serveAssetEntry() error { return nil }
func deferredDeliveryAllowed() bool { return true }
func wait() bool { return true }

func guarded() {
	if !deferredDeliveryAllowed() {
		return
	}
	_ = serveAssetEntry()
}

func conjunct() {
	if wait() && deferredDeliveryAllowed() && serveAssetEntry() == nil {
		return
	}
}

func late() {
	if !deferredDeliveryAllowed() {
		return
	}
	wait()
	_ = serveAssetEntry()
}

func bare() {
	_ = serveAssetEntry()
}

func rightSide() {
	if serveAssetEntry() == nil && deferredDeliveryAllowed() {
		return
	}
}

func skipped() {
	if wait() {
		return
	}
	_ = serveAssetEntry()
}

func inverted() {
	if deferredDeliveryAllowed() {
		return
	}
	_ = serveAssetEntry()
}

func negatedConjunct() {
	if !deferredDeliveryAllowed() && serveAssetEntry() == nil {
		return
	}
}

func disjunctConjunct() {
	if (wait() || deferredDeliveryAllowed()) && serveAssetEntry() == nil {
		return
	}
}

func negatedDisjunctGuard() {
	if !(wait() || deferredDeliveryAllowed()) {
		return
	}
	_ = serveAssetEntry()
}

func orGuard() {
	if wait() || !deferredDeliveryAllowed() {
		return
	}
	_ = serveAssetEntry()
}

func nilOwner(owner, other *int) {
	if (owner == nil || deferredDeliveryAllowed()) && serveAssetEntry() == nil {
		return
	}
}

func nilOther(owner, other *int) {
	if (other == nil || deferredDeliveryAllowed()) && serveAssetEntry() == nil {
		return
	}
}
`
	if err := os.WriteFile(filepath.Join(dir, "fixture.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, s := range scanDeferredSites(t, dir) {
		for _, adjacent := range []bool{false, true} {
			verdict := "ok"
			if err := deferredGuarded(s.stack, deferredSite{adjacent: adjacent}); err != nil {
				verdict = "refused"
			}
			got[fmt.Sprintf("%s adjacent=%v", s.name, adjacent)] = verdict
		}
		if strings.HasPrefix(s.name, "nil") {
			verdict := "ok"
			if err := deferredGuarded(s.stack, deferredSite{adjacent: true, localWhenNil: "owner"}); err != nil {
				verdict = "refused"
			}
			got[s.name+" local=owner"] = verdict
		}
	}
	want := map[string]string{
		"guarded serveAssetEntry#1 adjacent=false":   "ok",
		"guarded serveAssetEntry#1 adjacent=true":    "ok",
		"conjunct serveAssetEntry#1 adjacent=false":  "ok",
		"conjunct serveAssetEntry#1 adjacent=true":   "ok",
		"late serveAssetEntry#1 adjacent=false":      "ok",
		"late serveAssetEntry#1 adjacent=true":       "refused",
		"bare serveAssetEntry#1 adjacent=false":      "refused",
		"bare serveAssetEntry#1 adjacent=true":       "refused",
		"rightSide serveAssetEntry#1 adjacent=false": "refused",
		"rightSide serveAssetEntry#1 adjacent=true":  "refused",
		// A guard that skips the helper, or inverts it, is no guard.
		"skipped serveAssetEntry#1 adjacent=false":  "refused",
		"skipped serveAssetEntry#1 adjacent=true":   "refused",
		"inverted serveAssetEntry#1 adjacent=false": "refused",
		"inverted serveAssetEntry#1 adjacent=true":  "refused",
		// A negated helper call in the conjunct, or a disjunction that can
		// be true without the helper, is not a positive decision.
		"negatedConjunct serveAssetEntry#1 adjacent=false":      "refused",
		"negatedConjunct serveAssetEntry#1 adjacent=true":       "refused",
		"disjunctConjunct serveAssetEntry#1 adjacent=false":     "refused",
		"disjunctConjunct serveAssetEntry#1 adjacent=true":      "refused",
		"negatedDisjunctGuard serveAssetEntry#1 adjacent=false": "refused",
		"negatedDisjunctGuard serveAssetEntry#1 adjacent=true":  "refused",
		// Passing `if a || !helper() { return }` needs the helper true.
		"orGuard serveAssetEntry#1 adjacent=false": "ok",
		"orGuard serveAssetEntry#1 adjacent=true":  "ok",
		// `owner == nil || helper()` passes only where owner == nil is the
		// site's declared local path, and only for that parameter.
		"nilOwner serveAssetEntry#1 adjacent=false": "refused",
		"nilOwner serveAssetEntry#1 adjacent=true":  "refused",
		"nilOwner serveAssetEntry#1 local=owner":    "ok",
		"nilOther serveAssetEntry#1 adjacent=false": "refused",
		"nilOther serveAssetEntry#1 adjacent=true":  "refused",
		"nilOther serveAssetEntry#1 local=owner":    "refused",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %q, want %q", k, got[k], v)
		}
	}
	if len(got) != len(want) {
		t.Errorf("scanned %v, want %v", got, want)
	}
}

// scanDeferredSites parses dir's non-test Go files and returns every
// delivery primitive call, named "Func primitive#n".
func scanDeferredSites(t *testing.T, dir string) []deferredScanSite {
	t.Helper()
	fset, fds := parseDeferredFuncs(t, dir)
	var out []deferredScanSite
	for _, fd := range fds {
		out = append(out, deferredSitesIn(fset, fd)...)
	}
	return out
}

// parseDeferredFuncs parses dir's non-test Go files, in name order, and
// returns every function declaration with a body.
func parseDeferredFuncs(t *testing.T, dir string) (*token.FileSet, []*ast.FuncDecl) {
	t.Helper()
	fset := token.NewFileSet()
	names, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(names)
	var out []*ast.FuncDecl
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
				out = append(out, fd)
			}
		}
	}
	return fset, out
}

// leadAssetFillCallerProblems checks every call of leadAssetFill in dir
// against inv: each is listed; a far one passes &route as farOwner and a
// local one passes nil; every listed call exists. leadAssetFill taken as a
// value (not called) is a problem too, since its calls could not be seen.
func leadAssetFillCallerProblems(t *testing.T, dir string, inv map[string]leadAssetFillCaller) []string {
	t.Helper()
	const fill, param = "leadAssetFill", "farOwner"
	fset, fds := parseDeferredFuncs(t, dir)
	var probs []string
	ownerAt := -1
	for _, fd := range fds {
		if fd.Name.Name != fill {
			continue
		}
		i := 0
		for _, f := range fd.Type.Params.List {
			for _, n := range f.Names {
				if n.Name == param {
					ownerAt = i
				}
				i++
			}
		}
	}
	if ownerAt < 0 {
		return []string{fmt.Sprintf("%s has no %s parameter", fill, param)}
	}
	found := map[string]bool{}
	for _, fd := range fds {
		fn := unavailableFuncName(fd)
		n := 0
		called := map[ast.Expr]bool{}
		ast.Inspect(fd.Body, func(node ast.Node) bool {
			c, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			fun := ast.Unparen(c.Fun)
			if !isNamed(fun, fill) {
				return true
			}
			called[fun] = true
			n++
			name := fmt.Sprintf("%s %s#%d", fn, fill, n)
			found[name] = true
			pos := fset.Position(c.Pos())
			want, listed := inv[name]
			switch {
			case !listed:
				probs = append(probs, fmt.Sprintf("%s: %q is not listed in leadAssetFillCallers: name it, local or far", pos, name))
			case len(c.Args) <= ownerAt:
				probs = append(probs, fmt.Sprintf("%s: %q passes no %s", pos, name, param))
			case want.far && !isAddrOf(c.Args[ownerAt]):
				probs = append(probs, fmt.Sprintf("%s: far caller %q must pass its owner as &route, not a value that can be nil", pos, name))
			case !want.far && !isNilIdent(c.Args[ownerAt]):
				probs = append(probs, fmt.Sprintf("%s: local caller %q passes an owner: list it as far", pos, name))
			}
			return true
		})
		ast.Inspect(fd.Body, func(node ast.Node) bool {
			e, ok := node.(ast.Expr)
			if !ok || !isNamed(e, fill) {
				return true
			}
			if !called[e] {
				probs = append(probs, fmt.Sprintf("%s: %s %s is taken as a value; its calls cannot be inventoried", fset.Position(e.Pos()), fn, fill))
			}
			return false // a selector's own .leadAssetFill is the same use
		})
	}
	var missing []string
	for name := range inv {
		if !found[name] {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	for _, name := range missing {
		probs = append(probs, fmt.Sprintf("listed caller %q was not found: update leadAssetFillCallers", name))
	}
	return probs
}

// isNamed reports whether e is the identifier name or a selector .name.
func isNamed(e ast.Expr, name string) bool {
	switch f := e.(type) {
	case *ast.Ident:
		return f.Name == name
	case *ast.SelectorExpr:
		return f.Sel.Name == name
	}
	return false
}

func isNilIdent(e ast.Expr) bool {
	id, ok := ast.Unparen(e).(*ast.Ident)
	return ok && id.Name == "nil"
}

func isAddrOf(e ast.Expr) bool {
	u, ok := ast.Unparen(e).(*ast.UnaryExpr)
	return ok && u.Op == token.AND
}

// deferredSitesIn finds fd's delivery primitive calls. A closure assigned
// to a local name whose body calls serveAssetEntry makes that name a
// primitive in fd too.
func deferredSitesIn(fset *token.FileSet, fd *ast.FuncDecl) []deferredScanSite {
	fn := unavailableFuncName(fd)
	wrappers := map[string]bool{}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok || len(as.Lhs) != 1 || len(as.Rhs) != 1 {
			return true
		}
		id, ok1 := as.Lhs[0].(*ast.Ident)
		lit, ok2 := as.Rhs[0].(*ast.FuncLit)
		if ok1 && ok2 && callsName(lit.Body, "serveAssetEntry") {
			wrappers[id.Name] = true
		}
		return true
	})
	count := map[string]int{}
	var out []deferredScanSite
	var stack []ast.Node
	ast.Inspect(fd, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		var prim string
		switch x := n.(type) {
		case *ast.CallExpr:
			switch f := ast.Unparen(x.Fun).(type) {
			case *ast.Ident:
				if f.Name == "serveAssetEntry" || wrappers[f.Name] {
					prim = f.Name
				}
			case *ast.SelectorExpr:
				if f.Sel.Name == "openLeg" {
					prim = "openLeg"
				}
			}
		case *ast.CompositeLit:
			if id, ok := x.Type.(*ast.Ident); ok && id.Name == "heldTask" {
				prim = "heldTask"
			}
		}
		if prim != "" {
			count[prim]++
			out = append(out, deferredScanSite{
				name:  fmt.Sprintf("%s %s#%d", fn, prim, count[prim]),
				pos:   fset.Position(n.Pos()),
				stack: append([]ast.Node(nil), stack...),
			})
		}
		return true
	})
	return out
}

// callsName reports whether n contains a call of a function or method
// named name.
func callsName(n ast.Node, name string) bool {
	found := false
	ast.Inspect(n, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			switch f := ast.Unparen(c.Fun).(type) {
			case *ast.Ident:
				found = found || f.Name == name
			case *ast.SelectorExpr:
				found = found || f.Sel.Name == name
			}
		}
		return !found
	})
	return found
}

// helperGuard reports whether s is `if <cond> { ...; return ... }` where
// cond is false only when the helper was called and answered true
// (helperFalse): `if !<helper>(...) { return }`, the negation possibly one
// of several `||` alternatives.
func helperGuard(s ast.Stmt) bool {
	is, ok := s.(*ast.IfStmt)
	if !ok || is.Else != nil || len(is.Body.List) == 0 {
		return false
	}
	if _, ok := is.Body.List[len(is.Body.List)-1].(*ast.ReturnStmt); !ok {
		return false
	}
	return helperFalse(is.Cond)
}

// helperTrue reports whether e is true only when the helper was called and
// answered true: the helper's own call; a conjunction with such a conjunct;
// a disjunction each of whose alternatives is such, or is the site's
// declared local path (`local == nil`, local not ""), as long as one is the
// helper's; or the negation of a helperFalse expression. Anything else, a
// negated call among them, is not.
func helperTrue(e ast.Expr, local string) bool {
	switch x := ast.Unparen(e).(type) {
	case *ast.CallExpr:
		return isNamed(ast.Unparen(x.Fun), deferredHelper)
	case *ast.UnaryExpr:
		return x.Op == token.NOT && helperFalse(x.X)
	case *ast.BinaryExpr:
		switch x.Op {
		case token.LAND:
			return helperTrue(x.X, local) || helperTrue(x.Y, local)
		case token.LOR:
			lx, ly := localNil(x.X, local), localNil(x.Y, local)
			tx, ty := helperTrue(x.X, local), helperTrue(x.Y, local)
			return (tx || lx) && (ty || ly) && (tx || ty)
		}
	}
	return false
}

// helperFalse reports whether e is false only when the helper was called
// and answered true.
func helperFalse(e ast.Expr) bool {
	switch x := ast.Unparen(e).(type) {
	case *ast.UnaryExpr:
		return x.Op == token.NOT && helperTrue(x.X, "")
	case *ast.BinaryExpr:
		switch x.Op {
		case token.LOR:
			return helperFalse(x.X) || helperFalse(x.Y)
		case token.LAND:
			return helperFalse(x.X) && helperFalse(x.Y)
		}
	}
	return false
}

// localNil reports whether e is `local == nil`.
func localNil(e ast.Expr, local string) bool {
	be, ok := ast.Unparen(e).(*ast.BinaryExpr)
	if !ok || local == "" || be.Op != token.EQL {
		return false
	}
	id, ok := ast.Unparen(be.X).(*ast.Ident)
	return ok && id.Name == local && isNilIdent(be.Y)
}

// deferredGuarded checks that a positive decision of the helper dominates
// the call at the end of stack. want.adjacent narrows it to the site's own
// condition or the statement just before the site's; want.localWhenNil is
// the site's local path, if it has one.
func deferredGuarded(stack []ast.Node, want deferredSite) error {
	adjacent := want.adjacent
	// The helper in a conjunct to the left of the site.
	for i := len(stack) - 2; i >= 0; i-- {
		if be, ok := stack[i].(*ast.BinaryExpr); ok && be.Op == token.LAND && stack[i+1] == be.Y && helperTrue(be.X, want.localWhenNil) {
			return nil
		}
		if _, ok := stack[i].(ast.Stmt); ok {
			break // the conjunct search ends at the site's statement
		}
	}
	// A guard statement earlier in an enclosing block.
	for i := len(stack) - 2; i >= 0; i-- {
		var list []ast.Stmt
		switch b := stack[i].(type) {
		case *ast.BlockStmt:
			list = b.List
		case *ast.CaseClause:
			list = b.Body
		case *ast.CommClause:
			list = b.Body
		default:
			continue
		}
		child, _ := stack[i+1].(ast.Stmt)
		idx := -1
		for j, s := range list {
			if s == child {
				idx = j
			}
		}
		if idx < 0 {
			continue
		}
		for j := idx - 1; j >= 0; j-- {
			if helperGuard(list[j]) {
				return nil
			}
			if adjacent {
				break
			}
		}
		if adjacent {
			return fmt.Errorf("no positive decision of %s in the site's condition or the statement just before it", deferredHelper)
		}
		if _, ok := stack[i].(*ast.BlockStmt); ok {
			if _, lit := stack[i-1].(*ast.FuncLit); lit {
				break // a closure's body: its caller's guards do not dominate it
			}
		}
	}
	return fmt.Errorf("no positive decision of %s dominates it", deferredHelper)
}
