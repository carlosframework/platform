package edge

// Tunnel WebSockets (#471) Task 4, spec §8.2 case 19: Reload is the only
// publisher of the hub's map, it publishes under e.reloadMu, and the sweep
// follows its swap. A source check over this package's non-test files, so
// a future publisher, an early registry read or a sweep moved elsewhere
// fails here by name.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// funcName is fd's name as "(*Recv).Name" or "Name".
func funcName(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return fd.Name.Name
	}
	switch t := fd.Recv.List[0].Type.(type) {
	case *ast.StarExpr:
		if id, ok := t.X.(*ast.Ident); ok {
			return "(*" + id.Name + ")." + fd.Name.Name
		}
	case *ast.Ident:
		return "(" + t.Name + ")." + fd.Name.Name
	}
	return fd.Name.Name
}

// selChain is a selector chain as text ("e.upstreams.Store"), or "".
func selChain(x ast.Expr) string {
	switch v := x.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.SelectorExpr:
		if base := selChain(v.X); base != "" {
			return base + "." + v.Sel.Name
		}
	}
	return ""
}

// callSel is the selector chain a statement calls, or "".
func callSel(s ast.Stmt) string {
	var call *ast.CallExpr
	switch v := s.(type) {
	case *ast.ExprStmt:
		call, _ = v.X.(*ast.CallExpr)
	case *ast.DeferStmt:
		call = v.Call
	}
	if call == nil {
		return ""
	}
	return selChain(call.Fun)
}

// isHookIf reports whether s is one of Reload's test-hook guards:
// `if h := e.hooks; h != nil ...`.
func isHookIf(s ast.Stmt) bool {
	is, ok := s.(*ast.IfStmt)
	if !ok {
		return false
	}
	as, ok := is.Init.(*ast.AssignStmt)
	return ok && len(as.Rhs) == 1 && selChain(as.Rhs[0]) == "e.hooks" &&
		strings.HasPrefix(condText(is.Cond), "h != nil")
}

// condText renders a condition crudely enough to recognise its first clause.
func condText(x ast.Expr) string {
	switch v := x.(type) {
	case *ast.BinaryExpr:
		l, r := condText(v.X), condText(v.Y)
		return l + " " + v.Op.String() + " " + r
	case *ast.Ident:
		return v.Name
	case *ast.SelectorExpr:
		return selChain(v)
	}
	return "?"
}

func TestReloadIsTheOnlyPublisher(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	type site struct {
		fn  string
		pos token.Position
	}
	var stores, dynAuth, sweeps, reloadMu []site
	var reload *ast.FuncDecl
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range af.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			name := funcName(fd)
			if name == "(*Edge).Reload" {
				reload = fd
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				switch v := n.(type) {
				case *ast.CallExpr:
					sel, ok := v.Fun.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					at := site{name, fset.Position(v.Pos())}
					switch {
					case sel.Sel.Name == "Store" && strings.HasSuffix(selChain(sel.X), ".upstreams"):
						stores = append(stores, at)
					case sel.Sel.Name == "SetDynamicAuth" || sel.Sel.Name == "SetLinkAuth":
						dynAuth = append(dynAuth, at)
					case sel.Sel.Name == "sweepUpgrades":
						sweeps = append(sweeps, at)
					}
				case *ast.SelectorExpr:
					if v.Sel.Name == "reloadMu" {
						reloadMu = append(reloadMu, site{name, fset.Position(v.Pos())})
					}
				}
				return true
			})
		}
	}
	if reload == nil {
		t.Fatal("no (*Edge).Reload in the package")
	}
	only := func(what string, sites []site, n int) {
		t.Helper()
		for _, s := range sites {
			if s.fn != "(*Edge).Reload" {
				t.Errorf("%s called in %s (%s), want only in (*Edge).Reload", what, s.fn, s.pos)
			}
		}
		if n > 0 && len(sites) != n {
			t.Errorf("%s: %d call sites, want %d", what, len(sites), n)
		}
	}
	only("e.upstreams.Store", stores, 1)
	only("SetDynamicAuth or SetLinkAuth", dynAuth, 0)
	// The sweep's other triggers (ArmHomeMap's, and the home map's wake
	// through the hook newHomeMap sets) are TestUpgradeInputsHaveSweepTriggers'.
	var reloadSweeps []site
	for _, s := range sweeps {
		if s.fn != "(*Edge).ArmHomeMap" {
			reloadSweeps = append(reloadSweeps, s)
		}
	}
	only("sweepUpgrades", reloadSweeps, 1)
	only("reloadMu", reloadMu, 0)
	if t.Failed() {
		return
	}

	// Reload's own body: before the lock only the enter hook's guarded
	// call; the lock, then at once its deferred unlock; the Store and the
	// sweep as statements of the body itself (not in a closure or a
	// branch), the sweep after the Store with only test hooks between.
	body := reload.Body.List
	lock, store, sweep := -1, -1, -1
	for i, s := range body {
		switch callSel(s) {
		case "e.reloadMu.Lock":
			if lock < 0 {
				lock = i
			}
		case "e.upstreams.Store":
			store = i
		case "e.sweepUpgrades":
			sweep = i
		}
	}
	if lock < 0 {
		t.Fatal("Reload does not call e.reloadMu.Lock() as a statement of its body")
	}
	pre := body[:lock]
	okPre := len(pre) == 2
	if okPre {
		ds, isDecl := pre[0].(*ast.DeclStmt)
		okPre = isDecl
		if okPre {
			gd := ds.Decl.(*ast.GenDecl)
			vs, isVal := gd.Specs[0].(*ast.ValueSpec)
			okPre = gd.Tok == token.VAR && len(gd.Specs) == 1 && isVal && len(vs.Names) == 1 && vs.Names[0].Name == "id" && len(vs.Values) == 0
		}
		okPre = okPre && isHookIf(pre[1])
	}
	if !okPre {
		t.Fatalf("Reload's statements before e.reloadMu.Lock() must be `var id uint64` and the enter hook's `if h := e.hooks; h != nil {...}`; found %d statement(s) starting at %s",
			len(pre), fset.Position(reload.Body.Lbrace))
	}
	// Inside the enter guard: no registry read, no map use, and no call but
	// the counter and the hook.
	ast.Inspect(pre[1], func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.SelectorExpr:
			if c := selChain(v); c == "e.reg" || c == "e.upstreams" {
				t.Errorf("Reload uses %s before taking reloadMu (%s)", c, fset.Position(v.Pos()))
			}
		case *ast.CallExpr:
			if c := selChain(v.Fun); c != "e.reloadSeq.Add" && c != "h.enter" {
				t.Errorf("Reload calls %s before taking reloadMu (%s)", c, fset.Position(v.Pos()))
			}
		}
		return true
	})
	if lock+1 >= len(body) || callSel(body[lock+1]) != "e.reloadMu.Unlock" {
		t.Fatal("e.reloadMu.Lock() in Reload is not followed at once by defer e.reloadMu.Unlock()")
	}
	if _, isDefer := body[lock+1].(*ast.DeferStmt); !isDefer {
		t.Fatal("the unlock after e.reloadMu.Lock() in Reload is not deferred")
	}
	if store < 0 {
		t.Fatal("e.upstreams.Store is not a statement of Reload's body")
	}
	if sweep < 0 {
		t.Fatal("e.sweepUpgrades() is not a statement of Reload's body")
	}
	if store < lock || sweep < store {
		t.Fatalf("Reload's order is lock %d, Store %d, sweep %d; want lock, then Store, then sweep", lock, store, sweep)
	}
	for _, s := range body[store+1 : sweep] {
		if !isHookIf(s) {
			t.Fatalf("Reload runs something other than a test hook between its Store and its sweep, at %s", fset.Position(s.Pos()))
		}
	}
}

// TestReloadAppliesLinkAuthFirst pins the order linked deployments Task 11
// needs: Reload reads the link credentials (LinkChannelAuth) and applies
// them (TunnelHub.SetLinkAuth) before every other registry read, List and
// ListPaths included, so a reload that fails at any later read or hook
// has already closed a revoked or rotated-away link's connection. Each
// call appears once in Reload.
func TestReloadAppliesLinkAuthFirst(t *testing.T) {
	fset := token.NewFileSet()
	af, err := parser.ParseFile(fset, "edge.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var reload *ast.FuncDecl
	for _, d := range af.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil && funcName(fd) == "(*Edge).Reload" {
			reload = fd
		}
	}
	if reload == nil {
		t.Fatal("no (*Edge).Reload in edge.go")
	}
	var linkRead, linkApply []token.Pos
	type read struct {
		call string
		pos  token.Pos
	}
	var reads []read
	ast.Inspect(reload.Body, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch call := selChain(c.Fun); {
		case call == "e.reg.LinkChannelAuth":
			linkRead = append(linkRead, c.Pos())
		case call == "e.tunnels.SetLinkAuth":
			linkApply = append(linkApply, c.Pos())
		case strings.HasPrefix(call, "e.reg."):
			reads = append(reads, read{call, c.Pos()})
		}
		return true
	})
	if len(linkRead) != 1 || len(linkApply) != 1 {
		t.Fatalf("Reload calls e.reg.LinkChannelAuth %d times and e.tunnels.SetLinkAuth %d times, want once each", len(linkRead), len(linkApply))
	}
	if linkApply[0] < linkRead[0] {
		t.Fatalf("SetLinkAuth (%s) comes before the LinkChannelAuth read (%s)", fset.Position(linkApply[0]), fset.Position(linkRead[0]))
	}
	saw := map[string]bool{}
	for _, r := range reads {
		saw[r.call] = true
		if r.pos < linkApply[0] {
			t.Errorf("Reload reads %s (%s) before it applies the link credentials (%s)", r.call, fset.Position(r.pos), fset.Position(linkApply[0]))
		}
	}
	for _, want := range []string{"e.reg.List", "e.reg.ListPaths"} {
		if !saw[want] {
			t.Errorf("Reload no longer calls %s; this check would pass vacuously", want)
		}
	}
}
