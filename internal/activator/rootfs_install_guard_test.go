package activator

// Rootfs apps Plan 3 Task 8, round 3 (stopping rule 2, Paul's ruling): one
// invariant in one place. A process is installed on an entry only through
// installProcLocked, which puts a resident under its lease watch before any
// later transition (a fence, a shutdown, a queued restart) can stop it. The
// guard refuses every other write of an entry's process, generation or
// lease replica: an assignment to actEntry.proc, .gen or .rep (or into any
// of their fields), their address taken, or an actEntry literal that sets
// one. Resolution is by type (go/types), so a member's or a wake's fields
// of the same names are not an entry's.
//
// Group W (W1.11) adds a second guarded field with one owner: a rootfs
// worker's handle, rootfsWorker.proc, is written only by
// installRootfsWorkerLocked, which installs it only under the lease watch.

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// installGuardFields are the entry fields only installProcLocked writes.
var installGuardFields = []string{"proc", "gen", "rep"}

// installGuardOwner is the one function that may write them.
const installGuardOwner = "installProcLocked"

// installGuard is one guarded type: its fields only owner (a Service
// method) writes. tierOwner, for actEntry alone, may write exactly
// X.gen.Tier. Rows are only added.
type installGuard struct {
	typ       string
	fields    []string
	owner     string
	tierOwner string
}

// installGuards: actEntry's process, generation and replica (Plan 3 Task
// 8), and a rootfs worker's handle (Group W, W1.11).
var installGuards = []installGuard{
	{typ: "actEntry", fields: installGuardFields, owner: installGuardOwner, tierOwner: installGuardTierOwner},
	{typ: "rootfsWorker", fields: []string{"proc"}, owner: "installRootfsWorkerLocked"},
}

// installGuardTierOwner may write exactly X.gen.Tier and nothing else of
// the three: a swap's captured tier for the current generation, which
// installs nothing (recordCurrentTierLocked).
const installGuardTierOwner = "recordCurrentTierLocked"

// isGenTier reports whether x is exactly <entry>.gen.Tier.
func isGenTier(info *types.Info, x ast.Expr) bool {
	se, ok := x.(*ast.SelectorExpr)
	if !ok || se.Sel.Name != "Tier" {
		return false
	}
	inner, ok := se.X.(*ast.SelectorExpr)
	return ok && entryField(info, inner, installGuards[0]) == "gen"
}

// entryField reports the field of g's type a selector names, when g
// guards it, or "".
func entryField(info *types.Info, se *ast.SelectorExpr, g installGuard) string {
	sel := info.Selections[se]
	if sel == nil || sel.Kind() != types.FieldVal || !slices.Contains(g.fields, se.Sel.Name) {
		return ""
	}
	t := sel.Recv()
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	if n, ok := t.(*types.Named); ok && n.Obj().Name() == g.typ {
		return se.Sel.Name
	}
	return ""
}

// guardedField is the guarded field of g's type x writes through: x
// itself, or any selector, index or star on the way down to it
// (e.gen.StagedPath).
func guardedField(info *types.Info, x ast.Expr, g installGuard) string {
	for {
		switch v := x.(type) {
		case *ast.SelectorExpr:
			if f := entryField(info, v, g); f != "" {
				return f
			}
			x = v.X
		case *ast.IndexExpr:
			x = v.X
		case *ast.StarExpr:
			x = v.X
		case *ast.ParenExpr:
			x = v.X
		default:
			return ""
		}
	}
}

// installGuardViolations is every guarded write in f outside its owner,
// for every installGuards row, as "<func>: <what>"; owned counts, per
// owner, the writes inside it.
func installGuardViolations(pkg *packages.Package, f *ast.File) (violations []string, owned map[string]int) {
	owned = map[string]int{}
	for _, g := range installGuards {
		v, n := installGuardViolationsOf(pkg, f, g)
		violations = append(violations, v...)
		owned[g.owner] += n
	}
	return violations, owned
}

// installGuardViolationsOf is every write in f of a field g guards outside
// g's owner, as "<func>: <what>"; owned counts the writes inside it.
// Every declaration is read: a function's or method's body, and every
// package-level declaration whole (a var initialised with a function
// literal or a literal of the type), with no owner exemption for the
// latter.
func installGuardViolationsOf(pkg *packages.Package, f *ast.File, g installGuard) (violations []string, owned int) {
	info := pkg.TypesInfo
	typ := g.typ
	for _, decl := range f.Decls {
		var name string
		var body ast.Node
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body == nil {
				continue
			}
			name, body = d.Name.Name, d.Body
			if d.Recv != nil && len(d.Recv.List) == 1 {
				name = receiverTypeName(d.Recv.List[0].Type) + "." + name
			}
		case *ast.GenDecl:
			var names []string
			for _, spec := range d.Specs {
				if vs, ok := spec.(*ast.ValueSpec); ok {
					for _, id := range vs.Names {
						names = append(names, id.Name)
					}
				}
			}
			// A package-level name never owns: "package-level" keeps it
			// apart from any function of the same name.
			name, body = "package-level "+strings.Join(names, ","), d
		default:
			continue
		}
		report := func(what string, x ast.Expr) {
			if name == "Service."+g.owner {
				owned++
				return
			}
			if g.tierOwner != "" && name == g.tierOwner && x != nil && isGenTier(info, x) {
				return
			}
			violations = append(violations, name+": "+what+" outside "+g.owner)
		}
		ast.Inspect(body, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.AssignStmt:
				if v.Tok == token.DEFINE {
					return true
				}
				for _, lhs := range v.Lhs {
					if field := guardedField(info, lhs, g); field != "" {
						report("sets "+typ+"."+field, lhs)
					}
				}
			case *ast.IncDecStmt:
				if field := guardedField(info, v.X, g); field != "" {
					report("sets "+typ+"."+field, nil)
				}
			case *ast.UnaryExpr:
				if v.Op == token.AND {
					if field := guardedField(info, v.X, g); field != "" {
						report("takes the address of "+typ+"."+field, nil)
					}
				}
			case *ast.CompositeLit:
				if n, ok := info.TypeOf(v).(*types.Named); ok && n.Obj().Name() == typ {
					for _, elt := range v.Elts {
						if kv, ok := elt.(*ast.KeyValueExpr); ok {
							if id, ok := kv.Key.(*ast.Ident); ok && slices.Contains(g.fields, id.Name) {
								report("builds an "+typ+" with "+id.Name, nil)
							}
						}
					}
				}
			}
			return true
		})
	}
	return violations, owned
}

// installGuardFixtures: fixture -> the violations it must report (none for
// the clean one). Rows are only added.
var installGuardFixtures = map[string][]string{
	"install_clean.go":    nil,
	"install_direct.go":   {"Service.installGuardDirect: sets actEntry.proc outside installProcLocked"},
	"install_tuple.go":    {"Service.installGuardTuple: sets actEntry.rep outside", "Service.installGuardTuple: sets actEntry.proc outside"},
	"install_genfield.go": {"Service.installGuardGenField: sets actEntry.gen outside"},
	"install_literal.go":  {"Service.installGuardLiteral: builds an actEntry with proc", "Service.installGuardLiteral: builds an actEntry with gen"},
	"install_addr.go":     {"Service.installGuardAddr: takes the address of actEntry.proc"},
	"install_tier.go": {"Service.installGuardTier: sets actEntry.gen outside",
		"genMember.recordCurrentTierLocked: sets actEntry.gen outside", "genMember.recordCurrentTierLocked: sets actEntry.proc outside",
		"shedChild.installProcLocked: sets actEntry.proc outside"},
	"install_pkgfunc.go": {"package-level installResident: sets actEntry.proc outside",
		"package-level installResidentGen: sets actEntry.gen outside"},
	"install_pkglit.go": {"package-level residentEntry: builds an actEntry with proc",
		"package-level residentEntries: builds an actEntry with gen"},
	// Group W, W1.11: a rootfs worker's handle written around its owner,
	// in each shape, and the owner's namesake on another receiver.
	"install_worker.go": {"Service.installGuardWorker: sets rootfsWorker.proc outside installRootfsWorkerLocked",
		"Service.installGuardWorkerTuple: sets rootfsWorker.proc outside",
		"Service.installGuardWorkerAddr: takes the address of rootfsWorker.proc outside",
		"Service.installGuardWorkerLiteral: builds an rootfsWorker with proc",
		"shedChild.installRootfsWorkerLocked: sets rootfsWorker.proc outside"},
	"install_worker_clean.go": nil,
}

func TestResidentProcessInstallsGoThroughOnePlace(t *testing.T) {
	pkg, err := loadVerbGuardPackage()
	if err != nil {
		t.Fatal(err)
	}
	files := packageFiles(pkg)
	owned := map[string]int{}
	for base, f := range files {
		if strings.HasPrefix(base, verbGuardFixturePrefix) || strings.HasSuffix(base, "_test.go") {
			continue
		}
		v, n := installGuardViolations(pkg, f)
		for o, c := range n {
			owned[o] += c
		}
		for _, p := range v {
			t.Errorf("%s: %s", base, p)
		}
	}
	// A guard that resolved nothing proves nothing: installProcLocked's own
	// three writes (rep, proc, gen) must be seen, and
	// installRootfsWorkerLocked's one.
	if owned[installGuardOwner] < 3 {
		t.Fatalf("the guard saw %d writes inside %s, want its 3: it resolves nothing", owned[installGuardOwner], installGuardOwner)
	}
	if owned["installRootfsWorkerLocked"] < 1 {
		t.Fatalf("the guard saw %d writes inside installRootfsWorkerLocked, want its 1: it resolves nothing", owned["installRootfsWorkerLocked"])
	}
	for fixture, want := range installGuardFixtures {
		t.Run(fixture, func(t *testing.T) {
			f := files[verbGuardFixturePrefix+fixture]
			if f == nil {
				t.Fatalf("fixture %s was not loaded", fixture)
			}
			got, _ := installGuardViolations(pkg, f)
			for _, w := range want {
				if !slices.ContainsFunc(got, func(p string) bool { return strings.Contains(p, w) }) {
					t.Errorf("the guard did not report %q; it reported:\n%s", w, strings.Join(got, "\n"))
				}
			}
			if len(want) == 0 && len(got) > 0 {
				t.Errorf("the guard refused a clean source:\n%s", strings.Join(got, "\n"))
			}
		})
	}
}

// workerStartFuncs is every function through which a rootfs worker is
// started or installed: none may be reachable from doWake (Paul's ruling,
// W1 round 2: no worker starts inside doWake; the tick starts them).
// StartRootfsWorker is the control-level launch (RootfsControl's, root's
// own door), so a launch that skips LaunchRootfsWorker is refused too.
var workerStartFuncs = []string{"superviseRootfsLocked", "restartRootfsWorkerLocked", "runWorkerStart",
	"installRootfsWorkerLocked", "LaunchRootfsWorker", "StartRootfsWorker", "StartRootfsWorkerSized", "rootfsTick"}

// funcGraph is the package's static reference graph over the files it
// reads (the package's own non-test files; its guard fixtures too when
// withFixtures): for each function or method declared there, every
// package function or method its body names, called or not, function
// literals and goroutines included. An interface method it names is
// joined to every implementation declared in those files (each named type
// T or *T that implements the interface), so a call routed through
// Backend, ProcessReader, RootfsWorkerBackend or RootfsControl reaches the
// package's own implementations.
//
// It under-approximates in three ways: an implementation outside this
// package (instancectl's control client, for one) is not followed, so the
// control-level launch is refused by its interface method's name
// (StartRootfsWorker); a function value reached through a variable, a
// field or a parameter is followed only where some reached body names
// that function; and reflection is not followed.
func funcGraph(pkg *packages.Package, withFixtures bool) (edges map[*types.Func][]*types.Func, byName map[string]*types.Func) {
	edges, byName = map[*types.Func][]*types.Func{}, map[string]*types.Func{}
	declared := map[*types.Func]bool{}
	var ifaceUses []*types.Func
	for base, f := range packageFiles(pkg) {
		if strings.HasSuffix(base, "_test.go") || (!withFixtures && strings.HasPrefix(base, verbGuardFixturePrefix)) {
			continue
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			fn, ok := pkg.TypesInfo.Defs[fd.Name].(*types.Func)
			if !ok {
				continue
			}
			declared[fn] = true
			byName[fn.FullName()] = fn
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok {
					if callee, ok := pkg.TypesInfo.Uses[id].(*types.Func); ok && callee.Pkg() == pkg.Types {
						edges[fn] = append(edges[fn], callee)
						if interfaceMethod(callee) != nil {
							ifaceUses = append(ifaceUses, callee)
						}
					}
				}
				return true
			})
		}
	}
	// Each interface method named is joined to its implementations.
	scope := pkg.Types.Scope()
	done := map[*types.Func]bool{}
	for _, m := range ifaceUses {
		if done[m] {
			continue
		}
		done[m] = true
		iface := interfaceMethod(m)
		for _, name := range scope.Names() {
			tn, ok := scope.Lookup(name).(*types.TypeName)
			if !ok {
				continue
			}
			named, ok := tn.Type().(*types.Named)
			if !ok || named.TypeParams().Len() > 0 || types.IsInterface(named) {
				continue
			}
			for _, typ := range []types.Type{named, types.NewPointer(named)} {
				if !types.Implements(typ, iface) {
					continue
				}
				obj, _, _ := types.LookupFieldOrMethod(typ, true, pkg.Types, m.Name())
				if impl, ok := obj.(*types.Func); ok && declared[impl] && !slices.Contains(edges[m], impl) {
					edges[m] = append(edges[m], impl)
				}
			}
		}
	}
	return edges, byName
}

// interfaceMethod is the interface fn is a method of, or nil for a
// concrete function or method.
func interfaceMethod(fn *types.Func) *types.Interface {
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Recv() == nil {
		return nil
	}
	iface, _ := sig.Recv().Type().Underlying().(*types.Interface)
	return iface
}

// reachable is every function reachable from root in g, each with the
// path that first reached it.
func reachable(g map[*types.Func][]*types.Func, root *types.Func) map[*types.Func][]string {
	seen := map[*types.Func][]string{root: {root.Name()}}
	queue := []*types.Func{root}
	for len(queue) > 0 {
		fn := queue[0]
		queue = queue[1:]
		for _, c := range g[fn] {
			if _, ok := seen[c]; ok {
				continue
			}
			seen[c] = append(slices.Clone(seen[fn]), c.Name())
			queue = append(queue, c)
		}
	}
	return seen
}

// reachedNamed is the path to a function named name in m, or nil.
func reachedNamed(m map[*types.Func][]string, name string) []string {
	for fn, path := range m {
		if fn.Name() == name {
			return path
		}
	}
	return nil
}

// wakeStartViolations is every worker start reachable from root in g, as
// "<name>: <path>", sorted.
func wakeStartViolations(g map[*types.Func][]*types.Func, root *types.Func) []string {
	from := reachable(g, root)
	var out []string
	for _, name := range workerStartFuncs {
		if path := reachedNamed(from, name); path != nil {
			out = append(out, name+": "+strings.Join(path, " -> "))
		}
	}
	slices.Sort(out)
	return out
}

// wakeGuardFixtures are the doWake guard's negative fixtures: each root
// starts a worker by a route the guard must follow, with the start it
// must report.
var wakeGuardFixtures = map[string]string{
	// a launch behind an interface: only the interface's method is named
	"(*github.com/carlosframework/platform/internal/activator.Service).wakeGuardInterfaceRoot": "LaunchRootfsWorker",
	// the control-level launch, with no LaunchRootfsWorker on the path
	"(*github.com/carlosframework/platform/internal/activator.Service).wakeGuardControlRoot": "StartRootfsWorker",
}

// Paul's ruling (W1 round 2): nothing doWake reaches starts or installs a
// worker. Its controls: the walk reaches doWake's own worker step
// (declareRootfsWorkers) and, through ProcessReader, the backends' own
// Processes; from the resident tick it does reach a worker start; and
// each negative fixture's route is refused. A guard that resolved nothing
// cannot pass.
func TestRootfsWorkerNeverStartsInsideDoWake(t *testing.T) {
	pkg, err := loadVerbGuardPackage()
	if err != nil {
		t.Fatal(err)
	}
	g, byName := funcGraph(pkg, false)
	root := byName["(*github.com/carlosframework/platform/internal/activator.Service).doWake"]
	tick := byName["(*github.com/carlosframework/platform/internal/activator.Service).rootfsTick"]
	if root == nil || tick == nil {
		t.Fatal("doWake or rootfsTick not resolved: the guard proves nothing")
	}
	fromWake := reachable(g, root)
	if reachedNamed(fromWake, "declareRootfsWorkers") == nil {
		t.Fatal("doWake does not reach declareRootfsWorkers: the walk resolves nothing")
	}
	execProcesses := byName["(*github.com/carlosframework/platform/internal/activator.ExecBackend).Processes"]
	if _, ok := fromWake[execProcesses]; execProcesses == nil || !ok {
		t.Error("doWake does not reach ExecBackend.Processes through ProcessReader: interface calls are not resolved")
	}
	if reachedNamed(reachable(g, tick), "runWorkerStart") == nil {
		t.Fatal("the tick does not reach runWorkerStart: the walk resolves nothing")
	}
	for _, v := range wakeStartViolations(g, root) {
		t.Errorf("doWake reaches a worker start, %s", v)
	}

	fg, fbyName := funcGraph(pkg, true)
	for name, want := range wakeGuardFixtures {
		t.Run(name, func(t *testing.T) {
			froot := fbyName[name]
			if froot == nil {
				t.Fatalf("fixture root %s was not loaded", name)
			}
			got := wakeStartViolations(fg, froot)
			if !slices.ContainsFunc(got, func(v string) bool { return strings.HasPrefix(v, want+":") }) {
				t.Fatalf("the guard did not refuse %s's start of %s; it reported %v", name, want, got)
			}
		})
	}
}

// Paul's ruling, as the W2 addendum applies it: nothing an overlap swap
// reaches launches or installs a worker, its step 8 handover included
// (it stops the old set and only registers the new one; the tick starts
// it). The walk is from swapOverlap, the whole overlap, over the same
// graph and forbidden list as doWake's guard (interfaces resolved,
// StartRootfsWorker named). Its controls: the walk reaches the handover,
// its stop and its registration, so a walk that resolves nothing cannot
// pass.
func TestRootfsWorkerNeverStartsInsideTheSwapHandover(t *testing.T) {
	pkg, err := loadVerbGuardPackage()
	if err != nil {
		t.Fatal(err)
	}
	g, byName := funcGraph(pkg, false)
	for _, root := range []string{"swapOverlap", "handOverRootfsWorkers"} {
		t.Run(root, func(t *testing.T) {
			fn := byName["(*github.com/carlosframework/platform/internal/activator.Service)."+root]
			if fn == nil {
				t.Fatalf("%s not resolved: the guard proves nothing", root)
			}
			from := reachable(g, fn)
			for _, want := range []string{"handOverRootfsWorkers", "stopRootfsWorkersWhere", "proveWorkerGone", "registerRootfsWorkers"} {
				if reachedNamed(from, want) == nil {
					t.Fatalf("%s does not reach %s: the walk resolves nothing", root, want)
				}
			}
			for _, v := range wakeStartViolations(g, fn) {
				t.Errorf("%s reaches a worker start, %s", root, v)
			}
		})
	}
}
