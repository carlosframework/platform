package edge

// TestUpgradeInputsHaveSweepTriggers (whole-branch review R1 P2-3; Paul,
// rule 2, 2026-11-21): every input an open upgrade's re-check reads has a
// trigger that re-runs it (upgradetriggers.go). A typed source check over
// this package's non-test files: it walks the static call graph from
// upgradeSelection (selectUpstream, nameOwnerVerdict and everything they
// call here), collects every field of Edge and homeMap read on the way,
// and fails when one has no row below. For an input row, every function
// that writes the field must be one of the row's writers, and each writer
// must call its trigger. A new input, or a new writer of an existing one,
// fails here by name until it is connected.

import (
	"go/ast"
	"go/types"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// upgradeInput is one field the re-check reads. writers maps each function
// allowed to write it (objName: "Edge.Reload") to the trigger it must call
// ("Edge.sweepUpgrades", "homeMap.wakeUpgrades"), or "" with why that write
// needs none. fixed, instead, says why the field is no input at all; a
// fixed row with writers (empty: only the struct literal that builds it)
// still has its writes checked, a fixed row without (a lock, the log's
// counters) does not.
type upgradeInput struct {
	writers map[string]string
	fixed   string
}

var upgradeInputs = map[string]upgradeInput{
	// The inputs.
	"Edge.upstreams": {writers: map[string]string{"Edge.Reload": "Edge.sweepUpgrades"}},
	"Edge.homes":     {writers: map[string]string{"Edge.ArmHomeMap": "Edge.sweepUpgrades"}},
	"homeMap.snap": {writers: map[string]string{
		"homeMap.refreshHosts":       "homeMap.wakeUpgrades",
		"homeMap.stampReader":        "", // copies the published snapshot, changing only the reader gate's fields (readerComplete, readerCheckedAt); refresh and missPoll call it
		"homeMap.noteGroupPublisher": "", // copies it, changing only groupObserved and readerComplete
	}},
	"homeMap.keyCurrent": {writers: map[string]string{"homeMap.refreshKeys": "homeMap.wakeUpgrades"}},
	"homeMap.keyNext":    {writers: map[string]string{"homeMap.refreshKeys": "homeMap.wakeUpgrades"}},
	// Not inputs.
	"Edge.box":      {fixed: "this box's label, set when the edge is built", writers: map[string]string{"WithBoxLabel": ""}},
	"Edge.demo":     {fixed: "the demo configuration, set when the edge is built", writers: map[string]string{}},
	"Edge.logMu":    {fixed: "the throttled log's lock (pathSkip)"},
	"Edge.logN":     {fixed: "the throttled log's counters (pathSkip)"},
	"homeMap.self":  {fixed: "this box's label, set when the map is built", writers: map[string]string{}},
	"homeMap.mu":    {fixed: "the snapshot's lock"},
	"homeMap.keyMu": {fixed: "the mesh keys' lock"},
}

func TestUpgradeInputsHaveSweepTriggers(t *testing.T) {
	dir, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	pkgs, err := packages.Load(&packages.Config{Dir: dir,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo}, ".")
	if err != nil {
		t.Fatal(err)
	}
	if len(pkgs) != 1 || len(pkgs[0].Errors) > 0 {
		t.Fatalf("load: %d packages, errors %v", len(pkgs), pkgs[0].Errors)
	}
	pkg := pkgs[0]
	info := pkg.TypesInfo
	decls := map[types.Object]*ast.FuncDecl{}
	for _, f := range pkg.Syntax {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
				decls[info.Defs[fd.Name]] = fd
			}
		}
	}
	// fieldOf names the Edge or homeMap field sel selects, or "".
	fieldOf := func(sel *ast.SelectorExpr) string {
		s, ok := info.Selections[sel]
		if !ok || s.Kind() != types.FieldVal {
			return ""
		}
		recv := s.Recv()
		if p, ok := recv.(*types.Pointer); ok {
			recv = p.Elem()
		}
		n, ok := recv.(*types.Named)
		if !ok || n.Obj().Pkg() != pkg.Types || (n.Obj().Name() != "Edge" && n.Obj().Name() != "homeMap") {
			return ""
		}
		return n.Obj().Name() + "." + sel.Sel.Name
	}

	// The re-check's reads.
	root := pkg.Types.Scope().Lookup("Edge").Type().(*types.Named)
	var start types.Object
	for i := 0; i < root.NumMethods(); i++ {
		if root.Method(i).Name() == "upgradeSelection" {
			start = root.Method(i)
		}
	}
	if start == nil || decls[start] == nil {
		t.Fatal("no (*Edge).upgradeSelection to walk from")
	}
	reads := map[string]string{} // field -> first function seen reading it
	seen := map[types.Object]bool{}
	var walk func(obj types.Object)
	walk = func(obj types.Object) {
		fd := decls[obj]
		if fd == nil || seen[obj] {
			return
		}
		seen[obj] = true
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.CallExpr:
				if c := calleeObj(info, v); c != nil {
					walk(c)
				}
			case *ast.SelectorExpr:
				if f := fieldOf(v); f != "" && reads[f] == "" {
					reads[f] = objName(obj)
				}
			}
			return true
		})
	}
	walk(start)
	walked := map[string]bool{}
	for o := range seen {
		walked[objName(o)] = true
	}
	for _, must := range []string{"Edge.nameOwnerVerdict", "Edge.selectUpstream", "homeMap.exactPathRoute", "homeMap.resolveName", "homeMap.meshKeys"} {
		if !walked[must] {
			t.Errorf("the walk from upgradeSelection never reached %s: the scan has nothing to anchor on", must)
		}
	}
	for f, by := range reads {
		if _, ok := upgradeInputs[f]; !ok {
			t.Errorf("the upgrade re-check reads %s (in %s), which has no row in upgradeInputs: connect a sweep trigger to its writers, or say why it is no input", f, by)
		}
	}

	// Every write of an input, and every trigger call.
	writes := map[string]map[string]bool{} // field -> writer -> true
	calls := map[string]map[string]bool{}  // function -> callee -> true
	noteWrite := func(x ast.Expr, fn string) {
		if sel, ok := ast.Unparen(x).(*ast.SelectorExpr); ok {
			if f := fieldOf(sel); f != "" {
				if writes[f] == nil {
					writes[f] = map[string]bool{}
				}
				writes[f][fn] = true
			}
		}
	}
	for obj, fd := range decls {
		fn := objName(obj)
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.AssignStmt:
				for _, l := range v.Lhs {
					noteWrite(l, fn)
				}
			case *ast.UnaryExpr:
				// &e.field handed on can be written through.
				noteWrite(v.X, fn)
			case *ast.CallExpr:
				c := calleeObj(info, v)
				if c == nil {
					return true
				}
				if calls[fn] == nil {
					calls[fn] = map[string]bool{}
				}
				calls[fn][objName(c)] = true
				// e.homes.Store(hm): a write through an atomic field.
				if se, ok := ast.Unparen(v.Fun).(*ast.SelectorExpr); ok && slices.Contains([]string{"Store", "Swap", "CompareAndSwap"}, se.Sel.Name) {
					noteWrite(se.X, fn)
				}
			}
			return true
		})
	}
	for f, in := range upgradeInputs {
		if in.writers == nil {
			continue
		}
		if in.fixed == "" && len(writes[f]) == 0 {
			t.Errorf("%s: no writer found; the scan has nothing to anchor on", f)
		}
		for w := range writes[f] {
			trig, ok := in.writers[w]
			if !ok {
				t.Errorf("%s is written in %s, which is not one of its writers: run its sweep trigger there and add it to upgradeInputs", f, w)
				continue
			}
			if trig != "" && !calls[w][trig] {
				t.Errorf("%s is written in %s, which does not call its trigger %s", f, w, trig)
			}
		}
	}

	// The home map's trigger reaches the sweep: wakeUpgrades calls the
	// upgradeWake hook, which only newHomeMap (the edge's own map) sets,
	// to the edge's sweepUpgrades.
	if !strings.Contains(callsOf(t, decls, "homeMap.wakeUpgrades"), "upgradeWake") {
		t.Error("homeMap.wakeUpgrades does not call the upgradeWake hook")
	}
	for w := range writes["homeMap.upgradeWake"] {
		if w != "Edge.newHomeMap" {
			t.Errorf("homeMap.upgradeWake is set in %s; only Edge.newHomeMap may set it", w)
		}
	}
	var wired bool
	for obj, fd := range decls {
		if objName(obj) != "Edge.newHomeMap" {
			continue
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			as, ok := n.(*ast.AssignStmt)
			if !ok || len(as.Lhs) != 1 || len(as.Rhs) != 1 {
				return true
			}
			l, ok := as.Lhs[0].(*ast.SelectorExpr)
			r, rok := as.Rhs[0].(*ast.SelectorExpr)
			if ok && rok && fieldOf(l) == "homeMap.upgradeWake" {
				if s, ok := info.Selections[r]; ok && s.Kind() == types.MethodVal && objName(s.Obj()) == "Edge.sweepUpgrades" {
					wired = true
				}
			}
			return true
		})
	}
	if !wired {
		t.Error("Edge.newHomeMap does not set the map's upgradeWake to the edge's sweepUpgrades")
	}
}

// callsOf is the source text of the named function's body, for a crude
// containment check.
func callsOf(t *testing.T, decls map[types.Object]*ast.FuncDecl, name string) string {
	t.Helper()
	var out []string
	for obj, fd := range decls {
		if objName(obj) != name {
			continue
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			if se, ok := n.(*ast.SelectorExpr); ok {
				out = append(out, se.Sel.Name)
			}
			return true
		})
	}
	if out == nil {
		t.Errorf("no %s in the package", name)
	}
	return strings.Join(out, " ")
}
