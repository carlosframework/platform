package activator

// Rootfs apps Plan 3's invariant guards (plan, "Invariants"). Each passes
// on main and fails on a violation, and every later task keeps it green:
//
//   - INV-1, structural: TestRootfsFilesNameNoBinaryVerb. No rootfs file of
//     this package names a binary verb, the host cgroup's kill or childEnv.
//   - INV-1, behaviour: TestEveryRootfsProofNamesTheRootfsUnit. Each rootfs
//     handle stops, polls and proves its own rootfs unit, through the
//     runtime dispatch in the shared files the structural guard does not
//     read (cmdunit.go, unitproc.go).
//   - INV-2: TestRootfsRemovalOwnersUnchanged. Root's removal allowlists
//     never grow.
//   - INV-4: TestRootfsRefusalsAreNotBuildFailures. Every rootfs refusal is
//     an ownership end, never the build's failure.
//   - INV-5: TestRootfsLaunchFilesCarryOnlyComposedEnv. A rootfs launch
//     file carries the composed environment and nothing of the agent's, and
//     each rootfs composer's variables hold nothing of the agent's either.
//
// The tables only grow. A later task adds its handle, its process or its
// sentinel as a row; it never removes a row, an entry of a refused list or
// a fixture, and never adds an allowance.

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/tools/go/packages"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// ---- INV-1, structural -------------------------------------------------

// rootfsBinaryVerbs are the binary unit's verbs rootfs code never names:
// interface -> its methods. A method selection is refused when its name is
// one of these and either its receiver implements the interface (so an
// alias, an embedding or the concrete *instancectl.Client is caught) or
// its signature is the verb's (so an anonymous interface holding only the
// verb is caught). A func-typed field, variable or parameter with a verb's
// signature is refused too: it can only hold that verb or its double. A
// *unitProc's Stop has neither, and passes.
var rootfsBinaryVerbs = map[string][]string{
	"Control":       {"Start", "Seed", "Cmd", "CmdStatus", "Stop", "Reset"},
	"GenControl":    {"StartGen", "StartGenExe", "StartSidecarExe", "StopGen"},
	"cmdExeStarter": {"CmdExe"},
	// Plan 6 Task 8 (rev 2): the binary tty unit's verbs. A rootfs session
	// starts and polls through TTYRootfs and TTYStatusRootfs alone.
	"TTYControl": {"TTY", "TTYExe", "TTYStatus"},
}

// The names rootfs code never refers to, as a call, a value or a type.
var (
	// rootfsRefusedObjects: this package's childEnv (the agent's
	// environment), the binary host cgroup's interfaces and the binary
	// unit-name builders (unitNameFor is the runtime-aware one).
	rootfsRefusedObjects = []string{"childEnv", "hostKiller", "hostEmptier", "unitName", "runUnitName", "hostCleanup"}
	// rootfsRefusedMethods: every method of these names, whatever its
	// receiver. openHostCgroup is KillHost's and EmptyHost's open of the
	// host cgroup.
	rootfsRefusedMethods = []string{"KillHost", "EmptyHost", "openHostCgroup"}
	// rootfsRefusedFields: type -> field. ExecBackend's openHostCleanup is
	// KillHost's and EmptyHost's open seam.
	rootfsRefusedFields = map[string]string{"ExecBackend": "openHostCleanup"}
	// rootfsRefusedForeign: import path -> a package-level object or a
	// Type.Method. The host cgroup's opens (what a Cgroups field's
	// OpenCleanup and OpenCleanupChild reach) and the binary unit names.
	rootfsRefusedForeign = map[string][]string{
		"github.com/carlosframework/platform/internal/cgroup":      {"Manager.OpenCleanup", "Manager.OpenCleanupChild"},
		"github.com/carlosframework/platform/internal/instancectl": {"UnitName", "GenUnitName"},
	}
)

// What the structural guard reads (rootfsScanTargets): every non-test
// rootfs*.go of this package and backend_rootfs.go whole; and in every
// other file each function or method whose name, or whose receiver's type
// name, matches rootfsNamePattern, and each method named like a method of
// one of rootfsSeamInterfaces, on any receiver. The seam interfaces are
// the rootfs backend seams (RootfsControl, and those Plan 3 adds), so
// SplitBackend's forwarding of each (backend_unit.go) is read as soon as
// the seam exists, whatever the forwarder is called.
var (
	rootfsNamePattern    = regexp.MustCompile(`(?i)rootfs`)
	rootfsSeamInterfaces = []string{"RootfsControl", "rootfsStartable", "rootfsDBPlacer", "ProcessReader", "ReleaseBackend", "RootfsWorkerBackend", "rootfsFirstBootMarker",
		// Plan 6 Task 7a: the lease's one-shot kill, so SplitBackend's
		// KillOneShot is read too.
		"oneShotKiller"}
)

// isRootfsFile is the files the structural guard reads whole.
func isRootfsFile(name string) bool {
	base := filepath.Base(name)
	if strings.HasSuffix(base, "_test.go") || !strings.HasSuffix(base, ".go") {
		return false
	}
	return strings.HasPrefix(base, "rootfs") || base == "backend_rootfs.go"
}

const verbGuardFixtureDir = "testdata/rootfs_verb_guard"

// verbGuardFixturePrefix names a fixture inside the loaded package. It does
// not start with "rootfs", and the real scan skips it, so no fixture is
// read as real code. A fixture is judged under its own name: rootfs_*.go is
// read whole, any other only by the function rules.
const verbGuardFixturePrefix = "zz_verb_guard_fixture_"

// verbGuardFixtureSeam is the fixture forward.go's seam interface, added to
// rootfsSeamInterfaces for the fixtures only.
const verbGuardFixtureSeam = "verbGuardFixtureSeam"

// loadVerbGuardPackage type-checks this package's non-test files once,
// with every fixture of verbGuardFixtureDir laid over it as a file of the
// package (go list's overlay), so a fixture resolves exactly as real code
// would.
var loadVerbGuardPackage = sync.OnceValues(func() (*packages.Package, error) {
	dir, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	fixtures, err := filepath.Glob(filepath.Join(verbGuardFixtureDir, "*.go"))
	if err != nil {
		return nil, err
	}
	overlay := map[string][]byte{}
	for _, f := range fixtures {
		src, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		overlay[filepath.Join(dir, verbGuardFixturePrefix+filepath.Base(f))] = src
	}
	cfg := &packages.Config{Dir: dir, Overlay: overlay,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports}
	pkgs, err := packages.Load(cfg, ".")
	if err != nil {
		return nil, err
	}
	if len(pkgs) != 1 {
		return nil, fmt.Errorf("loaded %d packages, want this one", len(pkgs))
	}
	if len(pkgs[0].Errors) > 0 {
		return nil, fmt.Errorf("type errors: %v", pkgs[0].Errors)
	}
	return pkgs[0], nil
})

// verbGuard is the refused objects and verbs, resolved in the loaded
// package.
type verbGuard struct {
	pkg     *packages.Package
	info    *types.Info
	fset    *token.FileSet
	refused map[types.Object]string
	verbs   []binaryVerb
}

type binaryVerb struct {
	iface  *types.Interface
	name   string // Iface.Method
	method *types.Func
}

func newVerbGuard(t *testing.T, pkg *packages.Package) *verbGuard {
	t.Helper()
	g := &verbGuard{pkg: pkg, info: pkg.TypesInfo, fset: pkg.Fset, refused: map[types.Object]string{}}
	scope := pkg.Types.Scope()
	lookup := func(name string) types.Object {
		obj := scope.Lookup(name)
		if obj == nil {
			t.Fatalf("the guard names %s, which this package no longer declares", name)
		}
		return obj
	}
	for _, name := range rootfsRefusedObjects {
		g.refused[lookup(name)] = name
	}
	for typ, field := range rootfsRefusedFields {
		obj, _, _ := types.LookupFieldOrMethod(lookup(typ).Type(), true, pkg.Types, field)
		if obj == nil {
			t.Fatalf("the guard names %s.%s, which no longer exists", typ, field)
		}
		g.refused[obj] = typ + "." + field
	}
	for path, names := range rootfsRefusedForeign {
		imp := pkg.Imports[path]
		if imp == nil {
			t.Fatalf("the guard names %s, which this package no longer imports", path)
		}
		for _, name := range names {
			typ, method, isMethod := strings.Cut(name, ".")
			obj := imp.Types.Scope().Lookup(typ)
			if obj != nil && isMethod {
				obj, _, _ = types.LookupFieldOrMethod(obj.Type(), true, imp.Types, method)
			}
			if obj == nil {
				t.Fatalf("the guard names %s.%s, which no longer exists", path, name)
			}
			g.refused[obj] = imp.Name + "." + name
		}
	}
	ifaces := make([]string, 0, len(rootfsBinaryVerbs))
	for name := range rootfsBinaryVerbs {
		ifaces = append(ifaces, name)
	}
	sort.Strings(ifaces)
	for _, name := range ifaces {
		iface, ok := lookup(name).Type().Underlying().(*types.Interface)
		if !ok {
			t.Fatalf("%s is no longer an interface", name)
		}
		for _, m := range rootfsBinaryVerbs[name] {
			obj, _, _ := types.LookupFieldOrMethod(iface, false, pkg.Types, m)
			fn, ok := obj.(*types.Func)
			if !ok {
				t.Fatalf("%s has no method %s", name, m)
			}
			g.verbs = append(g.verbs, binaryVerb{iface: iface, name: name + "." + m, method: fn})
		}
	}
	return g
}

// scanTarget is one thing the guard reads: a whole file, or one function
// in another file.
type scanTarget struct {
	name string // "rootfs.go", or "prepare.go:ExecBackend.writeRootfsLaunchFor"
	node ast.Node
}

// rootfsScanTargets is what the guard reads in the file f, named base, with
// seams the seam interfaces' method names.
func rootfsScanTargets(base string, f *ast.File, seams map[string]bool) []scanTarget {
	if isRootfsFile(base) {
		return []scanTarget{{name: base, node: f}}
	}
	var out []scanTarget
	for _, decl := range f.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		name, recv := fd.Name.Name, ""
		if fd.Recv != nil && len(fd.Recv.List) > 0 {
			recv = receiverTypeName(fd.Recv.List[0].Type)
		}
		if rootfsNamePattern.MatchString(name) || rootfsNamePattern.MatchString(recv) || recv != "" && seams[name] {
			if recv != "" {
				name = recv + "." + name
			}
			out = append(out, scanTarget{name: base + ":" + name, node: fd})
		}
	}
	return out
}

func receiverTypeName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.StarExpr:
		return receiverTypeName(x.X)
	case *ast.IndexExpr:
		return receiverTypeName(x.X)
	case *ast.IndexListExpr:
		return receiverTypeName(x.X)
	case *ast.Ident:
		return x.Name
	}
	return ""
}

// seamMethods is the method names of every seam interface the package
// declares; a seam not declared yet names nothing.
func (g *verbGuard) seamMethods(ifaces []string) map[string]bool {
	out := map[string]bool{}
	for _, name := range ifaces {
		obj := g.pkg.Types.Scope().Lookup(name)
		if obj == nil {
			continue
		}
		if iface, ok := obj.Type().Underlying().(*types.Interface); ok {
			for i := 0; i < iface.NumMethods(); i++ {
				out[iface.Method(i).Name()] = true
			}
		}
	}
	return out
}

// verbSignature is the binary verb whose signature t has, if any.
func (g *verbGuard) verbSignature(t types.Type) (string, bool) {
	sig, ok := t.Underlying().(*types.Signature)
	if !ok {
		return "", false
	}
	for _, v := range g.verbs {
		if types.Identical(sig, v.method.Type()) {
			return v.name, true
		}
	}
	return "", false
}

// scan judges one target: every selection of a method or a field and
// every identifier it uses, function bodies, closures and package-level
// values alike.
func (g *verbGuard) scan(node ast.Node) []string {
	var problems []string
	at := func(n ast.Node) string { return g.fset.Position(n.Pos()).String() }
	ast.Inspect(node, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			sel := g.info.Selections[x]
			if sel == nil {
				return true
			}
			if sel.Kind() == types.FieldVal {
				if verb, ok := g.verbSignature(sel.Type()); ok {
					problems = append(problems, at(x)+": a func-typed field with binary verb "+verb+"'s signature in rootfs code")
				}
				return true
			}
			fn, ok := sel.Obj().(*types.Func)
			if !ok {
				return true
			}
			for _, v := range g.verbs {
				if fn.Name() == v.method.Name() && (implements(sel.Recv(), v.iface) || types.Identical(fn.Type(), v.method.Type())) {
					problems = append(problems, at(x)+": binary verb "+v.name+" (on "+sel.Recv().String()+") in rootfs code")
				}
			}
		case *ast.Ident:
			obj := g.info.Uses[x]
			if obj == nil {
				return true
			}
			if name, ok := g.refused[obj]; ok {
				problems = append(problems, at(x)+": "+name+" in rootfs code")
			}
			if fn, ok := obj.(*types.Func); ok && slices.Contains(rootfsRefusedMethods, fn.Name()) {
				if sig, ok := fn.Type().(*types.Signature); ok && sig.Recv() != nil {
					problems = append(problems, at(x)+": "+fn.Name()+" (on "+sig.Recv().Type().String()+") in rootfs code")
				}
			}
			if v, ok := obj.(*types.Var); ok && !v.IsField() {
				if verb, ok := g.verbSignature(v.Type()); ok {
					problems = append(problems, at(x)+": "+v.Name()+", a value with binary verb "+verb+"'s signature, in rootfs code")
				}
			}
		}
		return true
	})
	return problems
}

// implements reports whether t, or a pointer to it, implements iface.
func implements(t types.Type, iface *types.Interface) bool {
	if types.Implements(t, iface) {
		return true
	}
	if _, isPtr := t.(*types.Pointer); !isPtr && !types.IsInterface(t) {
		return types.Implements(types.NewPointer(t), iface)
	}
	return false
}

// verbGuardFixture is what the guard must report on a fixture (substrings
// of its problems), and what it must not: a fixture with neither listed is
// clean.
type verbGuardFixture struct{ want, not []string }

// verbGuardFixtures: fixture -> its expected result. Rows are only added.
var verbGuardFixtures = map[string]verbGuardFixture{
	"rootfs_clean.go":       {},
	"rootfs_direct.go":      {want: []string{"binary verb Control.Stop"}},
	"rootfs_methodvalue.go": {want: []string{"binary verb Control.CmdStatus", "binary verb GenControl.StopGen"}},
	"rootfs_alias.go": {want: []string{"binary verb Control.Stop (on github.com/carlosframework/platform/internal/activator.Control)",
		"binary verb Control.Cmd (on interface{Cmd"}},
	"rootfs_childenv.go": {want: []string{"childEnv in rootfs code"}},
	"rootfs_killhost.go": {want: []string{"KillHost (on *github.com/carlosframework/platform/internal/activator.SplitBackend)"}},
	"rootfs_others.go": {want: []string{"binary verb cmdExeStarter.CmdExe", "binary verb Control.Stop (on *github.com/carlosframework/platform/internal/instancectl.Client)",
		"cgroup.Manager.OpenCleanup in rootfs code", "ExecBackend.openHostCleanup in rootfs code",
		"hostEmptier in rootfs code", "hostKiller in rootfs code", "EmptyHost (on github.com/carlosframework/platform/internal/activator.hostEmptier)"}},
	"rootfs_verbs.go": {want: []string{"binary verb Control.Start", "binary verb Control.Seed", "binary verb Control.Reset",
		"binary verb GenControl.StartGen ", "binary verb GenControl.StartGenExe", "binary verb GenControl.StartSidecarExe"}},
	"rootfs_unitnames.go": {want: []string{"instancectl.UnitName in rootfs code", "instancectl.GenUnitName in rootfs code",
		"unitName in rootfs code", "runUnitName in rootfs code", "cgroup.Manager.OpenCleanupChild in rootfs code"}},
	"rootfs_funcfield.go": {want: []string{"a func-typed field with binary verb Control.Stop's signature",
		"stop, a value with binary verb Control.Stop's signature", "start, a value with binary verb GenControl.StartGenExe's signature"}},
	"named.go": {want: []string{"named.go:ExecBackend.verbGuardRestartRootfs: ", "binary verb Control.Stop", "named.go:verbGuardRootfsState.verbGuardRun: ", "binary verb Control.Cmd"},
		not: []string{"binary verb Control.Seed"}},
	"forward.go": {want: []string{"forward.go:SplitBackend.verbGuardForward", "KillHost (on"},
		not: []string{"EmptyHost (on"}},
}

func TestRootfsFilesNameNoBinaryVerb(t *testing.T) {
	pkg, err := loadVerbGuardPackage()
	if err != nil {
		t.Fatal(err)
	}
	g := newVerbGuard(t, pkg)
	scanned := realScanTargets(t, g)
	for _, target := range scanned {
		for _, p := range g.scan(target.node) {
			t.Errorf("%s: %s", target.name, p)
		}
	}
	// rootfs.go is Plan 2's agent start; a guard that reads nothing proves
	// nothing. The floor test holds every target read at Task 1.
	if !slices.ContainsFunc(scanned, func(s scanTarget) bool { return s.name == "rootfs.go" }) {
		t.Fatalf("the guard did not read rootfs.go")
	}
	fixtureSeams := g.seamMethods(append(slices.Clone(rootfsSeamInterfaces), verbGuardFixtureSeam))
	files := packageFiles(pkg)
	for fixture, want := range verbGuardFixtures {
		t.Run(fixture, func(t *testing.T) {
			f := files[verbGuardFixturePrefix+fixture]
			if f == nil {
				t.Fatalf("fixture %s was not loaded", fixture)
			}
			var got []string
			for _, target := range rootfsScanTargets(fixture, f, fixtureSeams) {
				for _, p := range g.scan(target.node) {
					got = append(got, target.name+": "+p)
				}
			}
			for _, w := range want.want {
				if !slices.ContainsFunc(got, func(p string) bool { return strings.Contains(p, w) }) {
					t.Errorf("the guard did not report %q; it reported:\n%s", w, strings.Join(got, "\n"))
				}
			}
			for _, n := range want.not {
				if slices.ContainsFunc(got, func(p string) bool { return strings.Contains(p, n) }) {
					t.Errorf("the guard reported %q, which this fixture keeps out of its scope:\n%s", n, strings.Join(got, "\n"))
				}
			}
			if len(want.want) == 0 && len(got) > 0 {
				t.Errorf("the guard refused a clean source:\n%s", strings.Join(got, "\n"))
			}
		})
	}
}

// packageFiles is the loaded package's files by base name.
func packageFiles(pkg *packages.Package) map[string]*ast.File {
	out := map[string]*ast.File{}
	for _, f := range pkg.Syntax {
		out[filepath.Base(pkg.Fset.Position(f.Package).Filename)] = f
	}
	return out
}

// realScanTargets is every target the guard reads in the package's own
// files, fixtures left out, in name order.
func realScanTargets(t *testing.T, g *verbGuard) []scanTarget {
	t.Helper()
	seams := g.seamMethods(rootfsSeamInterfaces)
	var out []scanTarget
	for base, f := range packageFiles(g.pkg) {
		if !strings.HasPrefix(base, verbGuardFixturePrefix) {
			out = append(out, rootfsScanTargets(base, f, seams)...)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

// ---- INV-1, behaviour ----------------------------------------------------

// rootfsProofRig is a production-wired rootfs backend (nestedBackend under
// newRootfsBackend, with fakeControl and its generation verbs, so a binary
// stop would be answered and recorded) whose unit evidence is a cgroup
// fixture the test sets. No answer names a binary unit: systemd reports
// none loaded and its cgroup is absent, which reads as empty, so a proof
// of the wrong unit would wrongly succeed. Every rootfs unit's group is
// populated until the test empties it.
type rootfsProofRig struct {
	b    *ExecBackend
	ctl  *fakeControl
	rt   registry.Route
	mu   sync.Mutex
	unit map[string][2]string // rootfs unit -> ActiveState, InvocationID
}

func newRootfsProofRig(t *testing.T) *rootfsProofRig {
	t.Helper()
	b, ctl := newRootfsBackend(t)
	r := &rootfsProofRig{b: b, ctl: ctl, rt: rootfsRoute(b), unit: map[string][2]string{}}
	b.Control = fakeGenControl{ctl}
	b.GenContainment = true
	b.CgroupEvents = nil
	b.CgroupRoot = t.TempDir()
	slice := instancectl.SliceName(r.rt.Host)
	b.ControlGroup = func(_ context.Context, unit string) (string, error) {
		if r.isRootfsUnit(unit) {
			return "/carlos.slice/carlos-instances.slice/" + slice + "/" + unit, nil
		}
		return "", nil
	}
	b.UnitState = func(_ context.Context, unit string) (string, string, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if s, ok := r.unit[unit]; ok {
			return s[0], s[1], nil
		}
		return "inactive", "", nil // not loaded: no binary unit exists
	}
	// Every stop verb leaves the unit inactive with its invocation: only
	// the cgroup proof stands between a stop and its completion.
	ctl.stopHook = func(string, instancectl.Role) {
		r.mu.Lock()
		defer r.mu.Unlock()
		for u, s := range r.unit {
			r.unit[u] = [2]string{"inactive", s[1]}
		}
	}
	for _, u := range []string{instancectl.RootfsUnitName(instancectl.RoleRun, r.rt.Host), instancectl.RootfsGenUnitName(r.rt.Host, 7),
		instancectl.RootfsUnitName(instancectl.RoleCmd, r.rt.Host)} {
		r.unit[u] = [2]string{"active", "inv1"}
		r.setPopulated(t, u, true)
	}
	return r
}

func (r *rootfsProofRig) isRootfsUnit(unit string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.unit[unit]
	return ok
}

func (r *rootfsProofRig) setPopulated(t *testing.T, unit string, populated bool) {
	t.Helper()
	dir := filepath.Join(r.b.CgroupRoot, "carlos.slice", "carlos-instances.slice", instancectl.SliceName(r.rt.Host), unit)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "populated 0\nfrozen 0\n"
	if populated {
		body = "populated 1\nfrozen 0\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// noBinaryVerb fails t if any call so far went to a binary unit's verb.
func (r *rootfsProofRig) noBinaryVerb(t *testing.T) {
	t.Helper()
	noCallStarts(t, r.ctl, "start "+r.rt.Host, "stop "+r.rt.Host, "stopgen", "startgen", "cmd "+r.rt.Host, "cmdstatus "+r.rt.Host,
		// Plan 6 Task 8: the binary tty unit's verbs.
		"tty "+r.rt.Host, "tty-exe "+r.rt.Host, "ttystatus "+r.rt.Host)
}

// rootfsProofHandles: one row per rootfs handle, each asserting its stop,
// poll and kill go to its rootfs unit and stay unproven while that unit's
// group is populated. N1, Task 12, R1 and W1 add their handles' rows.
var rootfsProofHandles = map[string]func(t *testing.T, r *rootfsProofRig){
	"web generation unitProc": func(t *testing.T, r *rootfsProofRig) {
		id := stagedRootfsIdentity(t, r.b, "v2")
		sock := nestedGenSocketIn(r.b.pathsFor(r.rt).runDir, 7)
		r.ctl.onStart = serveHealthy(t, sock)
		p, _, err := r.b.StartGenExe(context.Background(), r.rt, 7, true, id)
		if err != nil {
			t.Fatalf("StartGenExe: %v", err)
		}
		unit := instancectl.RootfsGenUnitName(r.rt.Host, 7)
		t.Cleanup(func() {
			r.setPopulated(t, unit, false)
			waitFor(t, "the generation to exit once its group is empty", p.Exited)
		})
		if up := p.(*unitProc); up.unit != unit {
			t.Fatalf("the handle watches %q, want %q", up.unit, unit)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		if err := p.Stop(ctx); !errors.Is(err, ErrStillRunning) {
			t.Fatalf("Stop with %s's group populated = %v, want ErrStillRunning", unit, err)
		}
		if p.Exited() {
			t.Fatal("the generation read as exited while its rootfs unit's group is populated")
		}
		r.ctl.mustHaveCallPrefix(t, "stop-rootfs "+r.rt.Host+" role=run gen=7 worker= kill=false")
		r.noBinaryVerb(t)
		if _, err := os.Stat(filepath.Join(r.b.pathsFor(r.rt).dataDir, instancectl.GenLaunchFileName(7))); err != nil {
			t.Errorf("the unproven generation's launch file: %v, want it kept", err)
		}
	},
	// N1: a generation StartStaged started (a swap's successor, a hold's
	// pin, a planned wake) is the same rootfs gen unit, stopped and proven
	// through it.
	"staged web generation unitProc": func(t *testing.T, r *rootfsProofRig) {
		id := stagedRootfsIdentity(t, r.b, "v2")
		_, p, err := r.b.StartStaged(context.Background(), r.rt, Gen{N: 7, Build: id.Version, StagedPath: id.StagedPath, Digest: id.Digest})
		if err != nil {
			t.Fatalf("StartStaged: %v", err)
		}
		unit := instancectl.RootfsGenUnitName(r.rt.Host, 7)
		t.Cleanup(func() {
			r.setPopulated(t, unit, false)
			waitFor(t, "the generation to exit once its group is empty", p.Exited)
		})
		if up := p.(*unitProc); up.unit != unit {
			t.Fatalf("the handle watches %q, want %q", up.unit, unit)
		}
		r.ctl.mustHaveCallPrefix(t, "start-rootfs "+r.rt.Host+" gen=7 ")
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		if err := p.Stop(ctx); !errors.Is(err, ErrStillRunning) {
			t.Fatalf("Stop with %s's group populated = %v, want ErrStillRunning", unit, err)
		}
		if p.Exited() {
			t.Fatal("the generation read as exited while its rootfs unit's group is populated")
		}
		r.ctl.mustHaveCallPrefix(t, "stop-rootfs "+r.rt.Host+" role=run gen=7 worker= kill=false")
		r.noBinaryVerb(t)
	},
	// N1, pf 2.2: the host cgroup verbs refuse a rootfs row before they
	// open anything, so the absent binary host cgroup proves nothing.
	"KillHost and EmptyHost": func(t *testing.T, r *rootfsProofRig) {
		opened := 0
		r.b.openHostCleanup = func(string) (hostCleanup, error) { opened++; return nil, errors.New("absent") }
		sb := &SplitBackend{Exec: r.b, Unit: &UnitBackend{}}
		for name, err := range map[string]error{
			"KillHost": r.b.KillHost(context.Background(), r.rt), "EmptyHost": r.b.EmptyHost(context.Background(), r.rt),
			"SplitBackend.KillHost": sb.KillHost(context.Background(), r.rt), "SplitBackend.EmptyHost": sb.EmptyHost(context.Background(), r.rt),
		} {
			if !errors.Is(err, errRootfsKillHost) {
				t.Errorf("%s on a rootfs row = %v, want errRootfsKillHost", name, err)
			}
		}
		if opened != 0 {
			t.Fatalf("the host cgroup was opened %d times for a rootfs row", opened)
		}
		r.noBinaryVerb(t)
	},
	"rootfs cmdUnit": func(t *testing.T, r *rootfsProofRig) {
		setKnob(t, &roleEmptyBound, 100*time.Millisecond)
		r.ctl.cmdStatusRootfs = instancectl.CmdStatus{InvocationID: "inv-r", State: instancectl.CmdRunning}
		r.ctl.cmdStatus = instancectl.CmdStatus{InvocationID: "inv-r", State: instancectl.CmdGone} // the binary unit's answer
		u := &cmdUnit{b: r.b, rt: r.rt, role: instancectl.RoleCmd, inv: "inv-r", io: oneShotIO{out: emptyCmdStream(t), errs: emptyCmdStream(t)}}
		st, err := u.Poll(context.Background())
		if err != nil || st.State != instancectl.CmdRunning {
			t.Fatalf("Poll = %+v, %v; want running, from the rootfs cmd unit", st, err)
		}
		r.ctl.mustHaveCallPrefix(t, "cmdstatus-rootfs "+r.rt.Host+" inv-r")
		unit := instancectl.RootfsUnitName(instancectl.RoleCmd, r.rt.Host)
		if err := u.StopAndSettle(context.Background()); err == nil {
			t.Fatalf("StopAndSettle proved the cmd unit gone while %s's group is populated", unit)
		}
		r.ctl.mustHaveCallPrefix(t, "stop-rootfs "+r.rt.Host+" role=cmd gen=0")
		r.noBinaryVerb(t)
		r.setPopulated(t, unit, false)
		if err := u.StopAndSettle(context.Background()); err != nil {
			t.Fatalf("StopAndSettle once %s's group is empty: %v", unit, err)
		}
		r.noBinaryVerb(t)
	},
	// R1a: the unit StartRelease hands back is the rootfs cmd unit's: its
	// start, poll and stop name it, and its settle stays unproven while
	// that unit's group is populated, whatever the binary unit answers.
	"release cmdUnit (StartRelease)": func(t *testing.T, r *rootfsProofRig) {
		setKnob(t, &roleEmptyBound, 100*time.Millisecond)
		setKnob(t, &cmdAcceptGrace, 20*time.Millisecond)
		id := stagedRootfsIdentity(t, r.b, "v2")
		r.ctl.cmdInv = "inv-rel"
		r.ctl.cmdStatusRootfs = instancectl.CmdStatus{InvocationID: "inv-rel", State: instancectl.CmdRunning}
		r.ctl.cmdStatus = instancectl.CmdStatus{InvocationID: "inv-rel", State: instancectl.CmdGone} // the binary unit's answer
		env, err := r.b.ReleaseEnv(context.Background(), r.rt)
		if err != nil {
			t.Fatalf("ReleaseEnv: %v", err)
		}
		u, err := r.b.StartRelease(context.Background(), r.rt, id, env, io.Discard)
		if err != nil || u == nil || u.Invocation() != "inv-rel" {
			t.Fatalf("StartRelease = %v, %v", u, err)
		}
		r.ctl.mustHaveCallPrefix(t, "cmd-rootfs "+r.rt.Host+" memory_max=")
		if img := r.ctl.lastRootfsImage(); img.Process != release.ProcessRelease || img.Version != "v2" || img.Path != id.StagedPath || img.Digest != id.Digest || img.Argv != nil {
			t.Fatalf("the release named image %+v, want B's release process", img)
		}
		st, err := u.Poll(context.Background())
		if err != nil || st.State != instancectl.CmdRunning {
			t.Fatalf("Poll = %+v, %v; want running, from the rootfs cmd unit", st, err)
		}
		r.ctl.mustHaveCallPrefix(t, "cmdstatus-rootfs "+r.rt.Host+" inv-rel")
		unit := instancectl.RootfsUnitName(instancectl.RoleCmd, r.rt.Host)
		if err := u.StopAndSettle(context.Background()); err == nil {
			t.Fatalf("StopAndSettle proved the release unit gone while %s's group is populated", unit)
		}
		r.ctl.mustHaveCallPrefix(t, "stop-rootfs "+r.rt.Host+" role=cmd gen=0")
		r.noBinaryVerb(t)
		r.setPopulated(t, unit, false)
		if err := u.StopAndSettle(context.Background()); err != nil {
			t.Fatalf("StopAndSettle once %s's group is empty: %v", unit, err)
		}
		r.noBinaryVerb(t)
	},
	// W1a [pf W1.26]: a rootfs worker's handle stops and is proven through
	// the worker unit alone, with no binary unit loaded and that unit's
	// group populated: its Stop and RootfsWorkerGone stay unproven, the
	// launch file stays, and root is never asked to kill a worker. Proven
	// once the group empties.
	"rootfs worker unitProc": func(t *testing.T, r *rootfsProofRig) {
		setKnob(t, &roleEmptyBound, 100*time.Millisecond)
		unit := instancectl.WorkerUnitName(r.rt.Host, "jobs")
		r.mu.Lock()
		r.unit[unit] = [2]string{"active", "inv1"}
		r.mu.Unlock()
		r.setPopulated(t, unit, true)
		id := stagedRootfsIdentity(t, r.b, "v2")
		g := Gen{N: 7, Control: nestedGenSocketIn(r.b.pathsFor(r.rt).runDir, 7) + ".control", Build: id.Version, StagedPath: id.StagedPath, Digest: id.Digest, Tier: r.b.GenTier(r.rt, id.Version)}
		p, err := r.b.LaunchRootfsWorker(context.Background(), r.rt, "jobs", g, &fakeProc{})
		if err != nil {
			t.Fatalf("LaunchRootfsWorker: %v", err)
		}
		t.Cleanup(func() {
			r.setPopulated(t, unit, false)
			waitFor(t, "the worker to exit once its group is empty", p.Exited)
		})
		if up := p.(*unitProc); up.unit != unit {
			t.Fatalf("the handle watches %q, want %q", up.unit, unit)
		}
		r.ctl.mustHaveCallPrefix(t, "start-rootfs-worker "+r.rt.Host+" jobs ")
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		if err := p.Stop(ctx); !errors.Is(err, ErrStillRunning) {
			t.Fatalf("Stop with %s's group populated = %v, want ErrStillRunning", unit, err)
		}
		if p.Exited() {
			t.Fatal("the worker read as exited while its unit's group is populated")
		}
		r.ctl.mustHaveCallPrefix(t, "stop-rootfs "+r.rt.Host+" role=worker gen=0 worker=jobs kill=false")
		if err := r.b.RootfsWorkerGone(context.Background(), r.rt, "jobs"); err == nil {
			t.Fatalf("RootfsWorkerGone proved the worker gone while %s's group is populated", unit)
		}
		for _, c := range r.ctl.callList() {
			if strings.Contains(c, "role=worker") && strings.Contains(c, "kill=true") {
				t.Errorf("root was asked to kill a worker: %q", c)
			}
		}
		r.noBinaryVerb(t)
		if _, err := os.Stat(filepath.Join(r.b.pathsFor(r.rt).dataDir, instancectl.WorkerLaunchFileName("jobs"))); err != nil {
			t.Errorf("the unproven worker's launch file: %v, want it kept", err)
		}
		r.setPopulated(t, unit, false)
		if err := r.b.RootfsWorkerGone(context.Background(), r.rt, "jobs"); err != nil {
			t.Fatalf("RootfsWorkerGone once %s's group is empty: %v", unit, err)
		}
		r.noBinaryVerb(t)
	},
	// Plan 6 Task 7a: a rootfs run's unit (StartCmd), and the lease's kill
	// of it (KillOneShot).
	"rootfs run cmdUnit (StartCmd)": rootfsRunProofRow,
	// Plan 6 Task 8: a rootfs session's unit (StartCmd with a terminal),
	// and the lease's kill of it.
	"rootfs session cmdUnit (StartCmd)": rootfsSessionProofRow,
}

// rootfsSessionProofRow is INV-1's session row (Plan 6 Task 8, PF-7): the
// unit a rootfs session's StartCmd hands back, through the production
// composition, is started, polled, stopped and proven as the rootfs tty
// unit, with no binary unit present and never the cmd unit; its master
// stays open until that proof; and the lease's kill of it names the tty
// unit and stays unproven while its group is populated.
func rootfsSessionProofRow(t *testing.T, r *rootfsProofRig) {
	setKnob(t, &roleEmptyBound, 100*time.Millisecond)
	unit := instancectl.RootfsUnitName(instancectl.RoleTTY, r.rt.Host)
	r.mu.Lock()
	r.unit[unit] = [2]string{"active", "inv-t"}
	r.mu.Unlock()
	r.setPopulated(t, unit, true)
	r.ctl.ttyInv = "inv-t"
	r.ctl.ttyStatusRootfs = instancectl.CmdStatus{InvocationID: "inv-t", State: instancectl.CmdRunning}
	r.ctl.ttyStatus = instancectl.CmdStatus{InvocationID: "inv-t", State: instancectl.CmdGone}       // the binary unit's answer
	r.ctl.cmdStatusRootfs = instancectl.CmdStatus{InvocationID: "inv-t", State: instancectl.CmdGone} // the cmd unit's answer
	id := stagedRootfsIdentity(t, r.b, "v2")
	spec := CmdSpec{RunID: "sess_a", Process: release.ProcessConsole, TTY: &TTYSpec{Term: "xterm", Cols: 80, Rows: 24},
		serving: stagedExeOf(id), genEnv: map[string]string{}}
	pb := productionBackend(t, r.b)
	u, err := pb.StartCmd(context.Background(), r.rt, spec)
	if err != nil {
		t.Fatalf("StartCmd: %v", err)
	}
	r.ctl.mustHaveCallPrefix(t, "tty-rootfs "+r.rt.Host+" ")
	if img := r.ctl.lastRootfsImage(); img.Process != release.ProcessConsole || img.Argv != nil || img.Path != id.StagedPath {
		t.Fatalf("the session named image %+v, want the serving image with process console", img)
	}
	st, err := u.Poll(context.Background())
	if err != nil || st.State != instancectl.CmdRunning {
		t.Fatalf("Poll = %+v, %v; want running, from the rootfs tty unit", st, err)
	}
	r.ctl.mustHaveCallPrefix(t, "ttystatus-rootfs "+r.rt.Host+" inv-t")
	if err := u.StopAndSettle(context.Background()); err == nil {
		t.Fatalf("StopAndSettle proved the tty unit gone while %s's group is populated", unit)
	}
	r.ctl.mustHaveCallPrefix(t, "stop-rootfs "+r.rt.Host+" role=tty gen=0")
	if _, err := u.Terminal().Write([]byte("x")); err != nil {
		t.Fatalf("the master was closed before the proof: %v", err)
	}
	if err := pb.KillOneShot(context.Background(), r.rt, instancectl.RoleTTY); err == nil {
		t.Fatalf("KillOneShot proved the tty unit gone while %s's group is populated", unit)
	}
	r.ctl.mustHaveCallPrefix(t, "stop-rootfs "+r.rt.Host+" role=tty gen=0 worker= kill=true")
	r.noBinaryVerb(t)
	for _, c := range r.ctl.callList() {
		if strings.Contains(c, "role=cmd") || strings.HasPrefix(c, "cmd") {
			t.Errorf("a session named the cmd unit: %q", c)
		}
	}
	r.setPopulated(t, unit, false)
	if err := u.StopAndSettle(context.Background()); err != nil {
		t.Fatalf("StopAndSettle once %s's group is empty: %v", unit, err)
	}
	if _, err := u.Terminal().Write([]byte("x")); !errors.Is(err, os.ErrClosed) {
		t.Errorf("the master after the proof: %v, want it closed", err)
	}
	if err := pb.KillOneShot(context.Background(), r.rt, instancectl.RoleTTY); err != nil {
		t.Fatalf("KillOneShot once %s's group is empty: %v", unit, err)
	}
	r.noBinaryVerb(t)
}

// rootfsRunProofRow is INV-1's run row (Plan 6 Task 7a): the unit a
// rootfs run's StartCmd hands back, through the production composition
// (SplitBackend to StartCmd's rootfs arm), is started, polled, stopped and
// proven as the rootfs cmd unit, with no binary unit present; and the
// lease's kill of it (KillOneShot through SplitBackend) names it too and
// stays unproven while its group is populated.
func rootfsRunProofRow(t *testing.T, r *rootfsProofRig) {
	setKnob(t, &roleEmptyBound, 100*time.Millisecond)
	r.ctl.cmdInv = "inv-r"
	r.ctl.cmdStatusRootfs = instancectl.CmdStatus{InvocationID: "inv-r", State: instancectl.CmdRunning}
	r.ctl.cmdStatus = instancectl.CmdStatus{InvocationID: "inv-r", State: instancectl.CmdGone} // the binary unit's answer
	id := stagedRootfsIdentity(t, r.b, "v2")
	dir := filepath.Join(r.b.pathsFor(r.rt).dataDir, CmdRunDirName, "run_a")
	spec := CmdSpec{RunID: "run_a", RunDir: dir, Args: []string{"true"}, Stdout: &syncBuffer{}, Stderr: &syncBuffer{},
		serving: stagedExeOf(id), genEnv: map[string]string{}}
	pb := productionBackend(t, r.b)
	u, err := pb.StartCmd(context.Background(), r.rt, spec)
	if err != nil {
		t.Fatalf("StartCmd: %v", err)
	}
	r.ctl.mustHaveCallPrefix(t, "cmd-rootfs "+r.rt.Host+" ")
	if img := r.ctl.lastRootfsImage(); img.Process != "" || len(img.Argv) != 1 || img.Argv[0] != "true" || img.Path != id.StagedPath {
		t.Fatalf("the run named image %+v, want the serving image with the run's argv", img)
	}
	st, err := u.Poll(context.Background())
	if err != nil || st.State != instancectl.CmdRunning {
		t.Fatalf("Poll = %+v, %v; want running, from the rootfs cmd unit", st, err)
	}
	r.ctl.mustHaveCallPrefix(t, "cmdstatus-rootfs "+r.rt.Host+" inv-r")
	unit := instancectl.RootfsUnitName(instancectl.RoleCmd, r.rt.Host)
	if err := u.StopAndSettle(context.Background()); err == nil {
		t.Fatalf("StopAndSettle proved the cmd unit gone while %s's group is populated", unit)
	}
	r.ctl.mustHaveCallPrefix(t, "stop-rootfs "+r.rt.Host+" role=cmd gen=0")
	if err := pb.KillOneShot(context.Background(), r.rt, instancectl.RoleCmd); err == nil {
		t.Fatalf("KillOneShot proved the cmd unit gone while %s's group is populated", unit)
	}
	r.ctl.mustHaveCallPrefix(t, "stop-rootfs "+r.rt.Host+" role=cmd gen=0 worker= kill=true")
	r.noBinaryVerb(t)
	r.setPopulated(t, unit, false)
	if err := u.StopAndSettle(context.Background()); err != nil {
		t.Fatalf("StopAndSettle once %s's group is empty: %v", unit, err)
	}
	if err := pb.KillOneShot(context.Background(), r.rt, instancectl.RoleCmd); err != nil {
		t.Fatalf("KillOneShot once %s's group is empty: %v", unit, err)
	}
	r.noBinaryVerb(t)
}

// stagedRootfsIdentity stages acme/shop at ver as root's staging leaves it
// and names it as a recorded build.
func stagedRootfsIdentity(t *testing.T, b *ExecBackend, ver string) release.StagedIdentity {
	t.Helper()
	sum := stageRootfsImage(t, b, ver, release.KindRootfs)
	return release.StagedIdentity{Version: ver, StagedPath: release.VersionPath(b.OptDir, rootfsTestAcct, ver, rootfsTestApp), Digest: sum}
}

// Not parallel: rows shrink package bounds (roleEmptyBound).
func TestEveryRootfsProofNamesTheRootfsUnit(t *testing.T) {
	for name, row := range rootfsProofHandles {
		t.Run(name, func(t *testing.T) { row(t, newRootfsProofRig(t)) })
	}
}

// ---- INV-2 ---------------------------------------------------------------

// The removal guard (internal/instancectl/rootfs_removal_guard_test.go) as
// it stood at Plan 3 Task 1. Plan 3 adds no removal owner on root's side
// and weakens none of its detection, so:
//   - its allowances (removalAllowPins) may shrink, as the claims cleanup
//     may shrink them, and never gain an entry;
//   - its detectors (removalDetectorPins) may grow and never lose one;
//   - its one-look proof is still the function the guard names.
//
// A map entry is its key ("startRootfs"), its key and string value
// ("writeJITDropIn=removeJITDropIn"), or its key and inner key for a map
// of maps ("os.Remove"); a key whose value is false is no entry.
var (
	removalAllowPins = map[string][]string{
		"rootfsRemovalOwners":     {"startRootfs", "startRootfsCmd", "stopRootfs", "cleanCmdExe", "handleSweep", "sweepGenLeftover"},
		"rootfsProofs":            {"removeRootfsUnitFiles", "removeRootfsUnitFilesWith", "removeRootfsUnitFilesOnce"},
		"rootfsRemoverExceptions": {"writeJITDropIn=removeJITDropIn"},
		"preStartCallers":         {"startRootfs", "startRootfsCmd"},
		"rawRemovalOwners": {
			"removeRootfsExe", "removeWorkerFiles", "removeRootfsGenFiles", "removeJITDropIn",
			"removeGenFiles", "removeSharedKeyDir", "removeEntry", "removeTree",
			"removeCmdExe", "ensureExeAs", "replaceLink",
			"writeFileExcl", "BuildProbeImage", "bindControlSocket",
			"prepareExecGate", "clearLaunch",
			// Main's #328 egress policy, merged in before Task 7: the owner of
			// its own due file. Not a Plan 3 addition.
			"persistDueLocked",
			// #405 binary jit, not a Plan 3 addition and no rootfs removal:
			// the binary units' own jit drop-in remover. It refuses every
			// unit binaryJITUnit does not name (every rootfs, worker, gVisor
			// and probe unit; TestClearBinaryJITDropInRefusesRootfsUnits),
			// removes only <unit>.d/50-carlos-jit.conf, strictly, and owes
			// the reload. A rootfs unit's drop-in still goes only through
			// the rootfs proof (removeJITDropIn under rootfsRemovers).
			"clearBinaryJITDropIn",
			// ParseGenUnitName excludes rootfs units. The #2009 helper
			// unlinks only 50-carlos-generation.conf and removes the
			// directory only when empty.
			"removePlainGenDropIn",
		},
	}
	removalDetectorPins = map[string][]string{
		"rootfsRemovers": {"removeRootfsFiles", "removeRootfsExe", "removeWorkerFiles", "removeRootfsGenFiles", "removeJITDropIn"},
		"rawRemovals": {"os.Remove", "os.RemoveAll", "syscall.Unlink", "syscall.Unlinkat", "syscall.Rmdir",
			"golang.org/x/sys/unix.Unlink", "golang.org/x/sys/unix.Unlinkat", "golang.org/x/sys/unix.Rmdir",
			"github.com/carlosframework/platform/internal/safefile.Remove"},
		"localRawRemovals": {"removeEntry", "removeTree", "removePlainGenDropIn"},
	}
	// removalConstPins: const -> the value the guard must still hold.
	removalConstPins = map[string]string{"onceProof": "removeRootfsUnitFilesOnce"}
)

const removalGuardPath = "../instancectl/rootfs_removal_guard_test.go"

// removalGuardFixtures: fixture -> a problem it must report ("" for a
// fixture that must pass). Rows are only added.
var removalGuardFixtures = map[string]string{
	"added.go":              `rawRemovalOwners names "x"`,
	"owner_added.go":        `rootfsRemovalOwners names "x"`,
	"proof_added.go":        `rootfsProofs names "x"`,
	"exception_added.go":    `rootfsRemoverExceptions names "removeRootfsGenFiles=removeRootfsFiles"`,
	"precaller_added.go":    `preStartCallers names "stopRootfs"`,
	"remover_dropped.go":    `rootfsRemovers lost "removeJITDropIn"`,
	"rawremoval_dropped.go": `rawRemovals lost "os.RemoveAll"`,
	"rawremoval_false.go":   `rawRemovals lost "syscall.Rmdir"`,
	"localraw_dropped.go":   `localRawRemovals lost "removeTree"`,
	"once_changed.go":       `onceProof is "removeRootfsUnitFiles"`,
	"missing.go":            "rootfsRemovalOwners not found",
	"shrunk.go":             "",
}

func TestRootfsRemovalOwnersUnchanged(t *testing.T) {
	for _, p := range removalGuardProblems(t, removalGuardPath) {
		t.Error(p)
	}
	for fixture, want := range removalGuardFixtures {
		t.Run(fixture, func(t *testing.T) {
			got := removalGuardProblems(t, filepath.Join("testdata", "rootfs_removal_owners", fixture))
			if want == "" {
				if len(got) > 0 {
					t.Errorf("refused a guard that only tightened:\n%s", strings.Join(got, "\n"))
				}
				return
			}
			if !slices.ContainsFunc(got, func(p string) bool { return strings.Contains(p, want) }) {
				t.Errorf("did not report %q; reported:\n%s", want, strings.Join(got, "\n"))
			}
		})
	}
}

// removalGuardProblems parses path and checks its package-level maps and
// consts against the pins.
func removalGuardProblems(t *testing.T, path string) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	maps, consts := map[string][]string{}, map[string]string{}
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR && gd.Tok != token.CONST {
			continue
		}
		for _, spec := range gd.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, id := range vs.Names {
				if i >= len(vs.Values) {
					continue
				}
				switch v := vs.Values[i].(type) {
				case *ast.CompositeLit:
					maps[id.Name] = mapEntries(v)
				case *ast.BasicLit:
					if v.Kind == token.STRING {
						consts[id.Name] = strings.Trim(v.Value, `"`)
					}
				}
			}
		}
	}
	var problems []string
	for name, pinned := range removalAllowPins {
		entries, ok := maps[name]
		if !ok {
			problems = append(problems, path+": "+name+" not found: the guard cannot vouch for an allowlist it cannot read")
			continue
		}
		for _, e := range entries {
			if !slices.Contains(pinned, e) {
				problems = append(problems, fmt.Sprintf("%s: %s names %q, which Plan 3 Task 1 did not pin: root's removal allowances never grow (INV-2)", path, name, e))
			}
		}
	}
	for name, pinned := range removalDetectorPins {
		entries, ok := maps[name]
		if !ok {
			problems = append(problems, path+": "+name+" not found: the guard cannot vouch for a detector it cannot read")
			continue
		}
		for _, e := range pinned {
			if !slices.Contains(entries, e) {
				problems = append(problems, fmt.Sprintf("%s: %s lost %q: the removal guard's detectors never shrink (INV-2)", path, name, e))
			}
		}
	}
	for name, want := range removalConstPins {
		if got, ok := consts[name]; !ok || got != want {
			problems = append(problems, fmt.Sprintf("%s: %s is %q, want %q", path, name, got, want))
		}
	}
	sort.Strings(problems)
	return problems
}

// mapEntries is a map literal's entries in removalAllowPins' form.
func mapEntries(lit *ast.CompositeLit) []string {
	var out []string
	for _, el := range lit.Elts {
		kv, ok := el.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		bl, ok := kv.Key.(*ast.BasicLit)
		if !ok || bl.Kind != token.STRING {
			continue
		}
		key := strings.Trim(bl.Value, `"`)
		switch v := kv.Value.(type) {
		case *ast.Ident:
			if v.Name == "true" {
				out = append(out, key)
			}
		case *ast.BasicLit:
			if v.Kind == token.STRING {
				out = append(out, key+"="+strings.Trim(v.Value, `"`))
			}
		case *ast.CompositeLit:
			for _, inner := range mapEntries(v) {
				out = append(out, key+"."+inner)
			}
		}
	}
	return out
}

// ---- INV-4 ---------------------------------------------------------------

// rootfsRefusals are today's rootfs refusals, each wrapped as the code
// wraps it. Task 7, Task 12 and Group R add theirs (R1's release results
// through classifyRelease).
var rootfsRefusals = []struct {
	name string
	err  error
}{
	{"refuseRootfs (a gate's refusal)", refuseRootfs(errors.New("x"))},
	{"errRootfsRefused", errRootfsRefused},
	{"errRootfsBinaryLaunch", errRootfsBinaryLaunch},
	{"errNoRootfsControl", errNoRootfsControl},
	{"root's 403 (ErrStagedImage)", fmt.Errorf("%w: x", instancectl.ErrStagedImage)},
	{"root's pre-start refusal (ErrStartRefused, marked)", refuseRootfs(fmt.Errorf("%w: x", instancectl.ErrStartRefused))},
	{"errBuildStateUnwritten", errBuildStateUnwritten},
	// N1: root's pre-start /cmd answers, as CmdRootfs types them and its
	// callers mark them; an unknown runtime and a staged start with a
	// partial identity, as StartStaged refuses them.
	{"root's pre-start /cmd refusal (CmdRootfs's ErrStartRefused, marked)", refuseRootfs(fmt.Errorf("start cmd: %w", fmt.Errorf("%w: x", instancectl.ErrStartRefused)))},
	{"root's /cmd 403 (CmdRootfs's ErrStagedImage, marked)", refuseRootfs(fmt.Errorf("start cmd: %w", fmt.Errorf("%w: x", instancectl.ErrStagedImage)))},
	{"an unknown runtime (errRuntimeUnknown, marked)", refuseRootfs(fmt.Errorf("x: %w", errRuntimeUnknown))},
	{"a staged start with a partial identity (marked)", refuseRootfs(fmt.Errorf("x: %w", errPartialStagedIdentity))},
	// Task 7: the early gate's refusals (rootfsStartRefusal marks every
	// one), the served-never-empty refusal and the placeholder's.
	{"unarmed (errRootfsUnarmed, as the early gate marks it)", notAdmitted(fmt.Errorf("x: %w", errRootfsUnarmed))},
	{"an unknown runtime (errRuntimeUnknown, as the early gate marks it)", notAdmitted(fmt.Errorf("x: %w", errRuntimeUnknown))},
	{"the startup sweep unproven (errRootfsUnswept, as the early gate marks it)", notAdmitted(fmt.Errorf("x: %w", errRootfsUnswept))},
	{"a backend gate's refusal, as the early gate marks it", notAdmitted(refuseRootfs(errors.New("x")))},
	{"a served row with no replica (errRootfsReplicaMissing, marked)", refuseRootfs(fmt.Errorf("x: %w", errRootfsReplicaMissing))},
	{"no placeholder placer (errNoRootfsDB, marked)", refuseRootfs(fmt.Errorf("x: %w", errNoRootfsDB))},
	// Branch review r1 P1-1: the first-boot marker's refusals, as
	// rootfsFirstBoot marks them.
	{"no first-boot marker store (errNoRootfsMarker, marked)", refuseRootfs(fmt.Errorf("x: %w", errNoRootfsMarker))},
	{"a first-boot marker that cannot be read (marked)", refuseRootfs(fmt.Errorf("x: read the first-boot marker: %w", errors.New("x")))},
	{"a first-boot marker that cannot be written (marked)", refuseRootfs(fmt.Errorf("x: write the first-boot marker: %w", errors.New("x")))},
	{"a first-boot marker not confirmed by its read back (errRootfsMarkerUnconfirmed, marked)", refuseRootfs(fmt.Errorf("x: %w", errRootfsMarkerUnconfirmed))},
	// Task 15 round 1: the HA containment refusal of a rootfs row, as
	// StartStaged marks it.
	{"an HA containment refusal of a rootfs row (marked)", refuseRootfs(refusedUncontained(errors.New("x")))},
	// Group R, R1b: a release's own refusals, as runRelease and
	// StartRelease mark them.
	{"a release with no watchable lease (errReleaseNoLease, marked)", refuseRootfs(errReleaseNoLease)},
	{"a release whose declared processes cannot be read (marked)", refuseRootfs(refuseRootfs(fmt.Errorf("x: %w", errNoStagedManifest)))},
	{"root's refusal of a release start (ErrStagedImage, marked)", refuseRootfs(fmt.Errorf("x: start release: %w", instancectl.ErrStagedImage))},
	{"root's pre-start refusal of a release (ErrStartRefused, marked)", refuseRootfs(fmt.Errorf("x: start release: %w", instancectl.ErrStartRefused))},
	// Group R, R2: the overlap swap's release gates, at the admission and
	// at the exec (where a successor's start surfaces them through
	// classifyStep).
	{"an open release record at a swap (errReleaseOpen)", errReleaseOpen},
	{"an open release record at a successor's exec (launchRefused)", launchRefused{errReleaseOpen}},
	{"an overlap without its release pass (errReleaseNotPassed)", errReleaseNotPassed},
	{"a release for a plan-disabled route (errReleaseTurnedOff)", errReleaseTurnedOff},
	// Plan 6 Task 7a: a rootfs run with no image to name, and with a
	// partial one, as startRootfsRun marks them; root's pre-start /cmd
	// answers come through as N1's rows above
	// (TestRootfsRunRefusedByRootIsARefusal sends both through the real
	// client).
	{"a rootfs run with no image (errNoCmdExe, marked)", refuseRootfs(fmt.Errorf("x: %w", errNoCmdExe))},
	{"a rootfs run with a partial image (errPartialStagedIdentity, marked)", refuseRootfs(fmt.Errorf("x: %w", errPartialStagedIdentity))},
}

// rootfsReleaseResults are the release's results that are not the build's
// failure (Group R, R1b), each as runRelease returns it, with the one
// outcome classifyRelease gives it (INV-R3): never failed. R2 and R3 add
// their rows.
var rootfsReleaseResults = []struct {
	name   string
	err    error
	record bool // a record for the host exists when it is classified
	want   releaseOutcome
}{
	{"another release's record (errReleaseOpen)", errReleaseOpen, true, releaseRefused},
	{"errReleaseNoLease (marked)", refuseRootfs(errReleaseNoLease), false, releaseRefused},
	{"root's refusal of the start (marked)", refuseRootfs(fmt.Errorf("x: start release: %w", instancectl.ErrStagedImage)), false, releaseRefused},
	{"the build not published (errStagedBuildNotPublished)", errStagedBuildNotPublished, false, releaseRefused},
	{"the exec gate's refusal (launchRefused)", launchRefused{errSwapSuperseded}, false, releaseRefused},
	{"a run holding the unit (errSwapBusy)", errSwapBusy, false, releaseRefused},
	{"the unit not proven gone (errReleaseUnproven)", fmt.Errorf("%w: x", errReleaseUnproven), true, releaseUnproven},
	{"the unit not proven gone after a lease trip", fmt.Errorf("%w: %w: %w (x)", errSwapLeaseLost, errReleaseLeaseLost, errReleaseUnproven), true, releaseUnproven},
	{"the lease lost (errReleaseLeaseLost)", fmt.Errorf("%w: %w", errSwapLeaseLost, errReleaseLeaseLost), false, releaseCancelled},
	{"the exec gate's refusal over the lease", launchRefused{fmt.Errorf("%w: %w", errSwapLeaseLost, errReleaseLeaseLost)}, false, releaseCancelled},
	{"the unit vanished (errReleaseVanished)", errReleaseVanished, false, releaseCancelled},
	{"no exit recorded (errReleaseNoExit)", errReleaseNoExit, false, releaseCancelled},
	{"the caller's context", context.Canceled, false, releaseCancelled},
	// Group R, R2: the swap's gate refusing a plan-disabled route, before
	// the record and at the release's exec.
	{"a plan-disabled route (errReleaseTurnedOff)", errReleaseTurnedOff, false, releaseRefused},
	{"the exec gate over a plan-disabled route", launchRefused{errReleaseTurnedOff}, false, releaseRefused},
}

func TestRootfsRefusalsAreNotBuildFailures(t *testing.T) {
	t.Parallel()
	for _, c := range rootfsRefusals {
		if v := verdictOf(c.err); v != gateNoOwnership {
			t.Errorf("%s: verdictOf = %d, want gateNoOwnership: %v", c.name, v, c.err)
		}
		if s := classifyStep(context.Background(), c.err); s != stepStale {
			t.Errorf("%s: classifyStep = %d, want stepStale (never stepFailed): %v", c.name, s, c.err)
		}
		// Task 8: a resident's failure count reads the same classification.
		if residentFailure(c.err) {
			t.Errorf("%s: residentFailure = true, want false (never the resident's failure): %v", c.name, c.err)
		}
	}
	// Group R: a release result is the build's failure only as a
	// ReleaseError (INV-R3); every other result has its one other class.
	for _, c := range rootfsReleaseResults {
		if got := classifyRelease(c.err, c.record); got != c.want || got == releaseFailed {
			t.Errorf("%s: classifyRelease = %v, want %v (never failed): %v", c.name, got, c.want, c.err)
		}
	}
}

// ---- INV-5 ---------------------------------------------------------------

// rootfsLaunchRows: process -> a start through the production backend that
// returns the launch file it wrote and the variables the start composed.
// Task 12, R1 and W1 add their processes (run, release, worker).
var rootfsLaunchRows = map[string]func(t *testing.T) (instancectl.Launch, map[string]string){
	"web": func(t *testing.T) (instancectl.Launch, map[string]string) {
		b, ctl := newRootfsBackend(t)
		b.GenContainment = true
		rt := rootfsRoute(b)
		writeInstanceEnv(t, b, rt, "SHOP_MODE=live\n")
		id := stagedRootfsIdentity(t, b, "v2")
		sock := nestedGenSocketIn(b.pathsFor(rt).runDir, 7)
		ctl.onStart = serveHealthy(t, sock)
		p, _, err := b.StartGenExe(context.Background(), rt, 7, true, id)
		if err != nil {
			t.Fatalf("StartGenExe: %v", err)
		}
		t.Cleanup(func() { p.Stop(context.Background()) }) //nolint:errcheck
		l := readLaunchNamed(t, b, rt, instancectl.GenLaunchFileName(7))
		// What startRootfs composed: the file environment the generation
		// launched with (its handle keeps it), the agent-owned variables,
		// then the socket and the database, and the memory limit root was
		// asked for (#892 S1).
		vars := withMemoryVar(rootfsVars(b.agentOwnedVars(rt, sock+".control", p.(*unitProc).LaunchEnv(), true), sock, b.pathsFor(rt).dbPath), webMemoryMaxAsked(t, ctl))
		if vars["SHOP_MODE"] != "live" {
			t.Fatalf("the instance's file did not reach the composed variables: %v", vars)
		}
		return l, vars
	},
	// R1a: the release's launch file, written by StartRelease from the
	// environment ReleaseEnv composed, through the production backend.
	"release": func(t *testing.T) (instancectl.Launch, map[string]string) {
		eb, ctl := newRootfsBackend(t)
		var b Backend = productionBackend(t, eb)
		rb := b.(ReleaseBackend)
		rt := rootfsRoute(eb)
		writeInstanceEnv(t, eb, rt, "SHOP_MODE=live\n")
		id := stagedRootfsIdentity(t, eb, "v2")
		ctl.cmdInv = "inv-rel"
		vars, err := rb.ReleaseEnv(context.Background(), rt)
		if err != nil {
			t.Fatalf("ReleaseEnv: %v", err)
		}
		if vars["SHOP_MODE"] != "live" {
			t.Fatalf("the instance's file did not reach the composed variables: %v", vars)
		}
		u, err := rb.StartRelease(context.Background(), rt, id, vars, io.Discard)
		if err != nil || u == nil {
			t.Fatalf("StartRelease: %v, %v", u, err)
		}
		t.Cleanup(func() { u.(*cmdUnit).io.out.Close(); u.(*cmdUnit).io.errs.Close() })
		return readLaunchFile(t, eb, rt, instancectl.RoleCmd), vars
	},
	// W1a: a worker's launch file, written by LaunchRootfsWorker through
	// the production backend from its web generation's launch environment.
	"worker": func(t *testing.T) (instancectl.Launch, map[string]string) {
		eb, ctl, rt, units := newWorkerBackend(t)
		var b Backend = productionBackend(t, eb)
		web, g := startWorkerWeb(t, eb, ctl, rt, units, "SHOP_MODE=live\n")
		units.set(instancectl.WorkerUnitName(rt.Host, "jobs"), "active", "inv1", true)
		wp, err := b.(RootfsWorkerBackend).LaunchRootfsWorker(context.Background(), rt, "jobs", g, web)
		if err != nil {
			t.Fatalf("LaunchRootfsWorker: %v", err)
		}
		t.Cleanup(func() { wp.Stop(context.Background()) }) //nolint:errcheck
		vars := eb.rootfsWorkerVars(rt, g, eb.pathsFor(rt).dbPath, web.LaunchEnv(), true)
		if vars["SHOP_MODE"] != "live" {
			t.Fatalf("the instance's file did not reach the composed variables: %v", vars)
		}
		return readLaunchNamed(t, eb, rt, instancectl.WorkerLaunchFileName("jobs")), vars
	},
	// Plan 6 Task 7a: a carlos run's launch file, written by the
	// production composition's StartCmd over the environment its
	// generation launched with, under the agent's PATH (the test sets it).
	"run": func(t *testing.T) (instancectl.Launch, map[string]string) {
		b, ctl := newRootfsBackend(t)
		ctl.cmdInv = "inv-r"
		rt := rootfsRoute(b)
		up, _ := startRootfsGen7(t, b, ctl, rt, "SHOP_MODE=live\n")
		id := stagedRootfsIdentity(t, b, "v2")
		p := b.pathsFor(rt)
		dir := filepath.Join(p.dataDir, CmdRunDirName, "r1")
		spec := CmdSpec{RunID: "r1", RunDir: dir, Args: []string{"true"}, Stdout: &syncBuffer{}, Stderr: &syncBuffer{},
			serving: stagedExeOf(id), genEnv: up.LaunchEnv()}
		u, err := productionBackend(t, b).StartCmd(context.Background(), rt, spec)
		if err != nil {
			t.Fatalf("StartCmd: %v", err)
		}
		u.(*cmdUnit).io.out.Close()
		u.(*cmdUnit).io.errs.Close()
		l := readLaunchNamed(t, b, rt, instancectl.LaunchFileName(instancectl.RoleCmd))
		if l.Process != "cmd" {
			t.Fatalf("the run's launch names process %q, want cmd", l.Process)
		}
		vars := b.rootfsCmdVars(rt, up.LaunchEnv(), p.dbPath, "r1", dir)
		if vars["SHOP_MODE"] != "live" {
			t.Fatalf("the instance's file did not reach the composed variables: %v", vars)
		}
		return l, vars
	},
	// Plan 6 Task 8: a session's launch.tty.json, written by the
	// production composition's StartCmd with a terminal over the
	// environment its generation launched with.
	"tty": func(t *testing.T) (instancectl.Launch, map[string]string) {
		b, ctl := newRootfsBackend(t)
		ctl.ttyInv = "inv-t"
		rt := rootfsRoute(b)
		up, _ := startRootfsGen7(t, b, ctl, rt, "SHOP_MODE=live\n")
		id := stagedRootfsIdentity(t, b, "v2")
		spec := CmdSpec{RunID: "s1", Process: release.ProcessConsole, TTY: &TTYSpec{Term: "xterm"},
			serving: stagedExeOf(id), genEnv: up.LaunchEnv()}
		u, err := productionBackend(t, b).StartCmd(context.Background(), rt, spec)
		if err != nil {
			t.Fatalf("StartCmd: %v", err)
		}
		t.Cleanup(func() { u.StopAndSettle(context.Background()) }) //nolint:errcheck
		l := readLaunchFile(t, b, rt, instancectl.RoleTTY)
		if l.Process != release.ProcessConsole {
			t.Fatalf("the session's launch names process %q, want console", l.Process)
		}
		vars := b.rootfsTTYVars(rt, up.LaunchEnv(), b.pathsFor(rt).dbPath, "s1", "xterm")
		if vars["SHOP_MODE"] != "live" {
			t.Fatalf("the instance's file did not reach the composed variables: %v", vars)
		}
		return l, vars
	},
}

// rootfsComposerRows: process -> its composer's variables, production-wired:
// a rootfs generation started with envFile as the tenant's file, and the
// composer run over the file environment that generation launched with, as
// the production caller runs it. A launch file built from them goes through
// rootfsLaunchEnv. Task 6 adds run (rootfsCmdVars); W1 adds worker.
var rootfsComposerRows = map[string]func(t *testing.T, envFile string) map[string]string{
	"run": func(t *testing.T, envFile string) map[string]string {
		b, ctl := newRootfsBackend(t)
		rt := rootfsRoute(b)
		up, _ := startRootfsGen7(t, b, ctl, rt, envFile)
		p := b.pathsFor(rt)
		return b.rootfsCmdVars(rt, up.LaunchEnv(), p.dbPath, "r1", filepath.Join(p.dataDir, CmdRunDirName, "r1"))
	},
	// R1a: the release's composer, over the instance's files as ReleaseEnv
	// reads them for the run role.
	"release": func(t *testing.T, envFile string) map[string]string {
		b, _ := newRootfsBackend(t)
		rt := rootfsRoute(b)
		writeInstanceEnv(t, b, rt, envFile)
		vars, err := b.ReleaseEnv(context.Background(), rt)
		if err != nil {
			t.Fatalf("ReleaseEnv: %v", err)
		}
		return vars
	},
	// W1a: a worker's composer, over the file environment its web
	// generation launched with.
	"worker": func(t *testing.T, envFile string) map[string]string {
		b, ctl, rt, units := newWorkerBackend(t)
		web, g := startWorkerWeb(t, b, ctl, rt, units, envFile)
		return b.rootfsWorkerVars(rt, g, b.pathsFor(rt).dbPath, web.LaunchEnv(), web.ctl != nil)
	},
	// Plan 6 Task 8: a session's composer, over the file environment its
	// generation launched with.
	"tty": func(t *testing.T, envFile string) map[string]string {
		b, ctl := newRootfsBackend(t)
		rt := rootfsRoute(b)
		up, _ := startRootfsGen7(t, b, ctl, rt, envFile)
		return b.rootfsTTYVars(rt, up.LaunchEnv(), b.pathsFor(rt).dbPath, "s1", "xterm")
	},
}

// rootfsAgentOnlyEnv is the agent's own environment for the INV-5 test:
// none of it may reach a rootfs launch file, a CARLOS_ name included
// (childEnv drops those, so only a copy of the agent's environment would
// carry it).
var rootfsAgentOnlyEnv = map[string]string{"PATH": "/agent/bin", "HOME": "/agent", "CARLOS_AGENT_ONLY": "box", "AGENT_ONLY": "box"}

// Not parallel: it sets the agent's own environment.
func TestRootfsLaunchFilesCarryOnlyComposedEnv(t *testing.T) {
	for k, v := range rootfsAgentOnlyEnv {
		t.Setenv(k, v)
	}
	for process, row := range rootfsLaunchRows {
		t.Run(process, func(t *testing.T) {
			l, vars := row(t)
			if l.Schema != instancectl.LaunchSchemaRootfs || len(l.Argv) != 0 {
				t.Errorf("launch schema %d with argv %q, want schema %d and no argv", l.Schema, l.Argv, instancectl.LaunchSchemaRootfs)
			}
			if want := rootfsLaunchEnv(vars); !slices.Equal(l.Env, want) {
				t.Errorf("launch env:\n%s\nwant rootfsLaunchEnv of the composed variables:\n%s", strings.Join(l.Env, "\n"), strings.Join(want, "\n"))
			}
			for _, kv := range l.Env {
				if k, _, _ := strings.Cut(kv, "="); rootfsAgentOnlyEnv[k] != "" {
					t.Errorf("the agent's %s reached the launch file", kv)
				}
			}
		})
	}
	for process, row := range rootfsComposerRows {
		t.Run("composer/"+process, func(t *testing.T) {
			vars := row(t, "SHOP_MODE=live\n")
			if vars["SHOP_MODE"] != "live" {
				t.Fatalf("the instance's file did not reach the composed variables: %v", vars)
			}
			for _, kv := range rootfsLaunchEnv(vars) {
				if k, _, _ := strings.Cut(kv, "="); rootfsAgentOnlyEnv[k] != "" {
					t.Errorf("the agent's %s reached the composed variables", kv)
				}
			}
			// The tenant's own PATH is its choice, and exactly its value
			// is what the process gets.
			var paths []string
			for _, kv := range rootfsLaunchEnv(row(t, "SHOP_MODE=live\nPATH=/app/bin\n")) {
				if k, _, _ := strings.Cut(kv, "="); k == "PATH" {
					paths = append(paths, kv)
				}
			}
			if !slices.Equal(paths, []string{"PATH=/app/bin"}) {
				t.Errorf("PATH entries %q, want exactly the tenant's PATH=/app/bin", paths)
			}
		})
	}
}

// ---- the tables only grow ----------------------------------------------

// What the guards above held at Plan 3 Task 1. A later task adds to the
// tables, scans more code and adds fixtures; it never takes one of these
// away, never changes a fixture's expected result to expect less, and never
// widens a removal allowance. This copy makes any of those a second,
// visible edit.
var (
	rootfsInvariantFloor = map[string][]string{
		"rootfsBinaryVerbs": {"Control.Cmd", "Control.CmdStatus", "Control.Reset", "Control.Seed", "Control.Start", "Control.Stop",
			"GenControl.StartGen", "GenControl.StartGenExe", "GenControl.StartSidecarExe", "GenControl.StopGen", "cmdExeStarter.CmdExe",
			// Plan 6 Task 8 (rev 2): pinned as they are added.
			"TTYControl.TTY", "TTYControl.TTYExe", "TTYControl.TTYStatus"},
		"rootfsRefusedObjects": {"childEnv", "hostCleanup", "hostEmptier", "hostKiller", "runUnitName", "unitName"},
		"rootfsRefusedMethods": {"EmptyHost", "KillHost", "openHostCgroup"},
		"rootfsRefusedFields":  {"ExecBackend.openHostCleanup"},
		"rootfsRefusedForeign": {"github.com/carlosframework/platform/internal/cgroup.Manager.OpenCleanup",
			"github.com/carlosframework/platform/internal/cgroup.Manager.OpenCleanupChild",
			"github.com/carlosframework/platform/internal/instancectl.GenUnitName",
			"github.com/carlosframework/platform/internal/instancectl.UnitName"},
		"rootfsSeamInterfaces": {"ProcessReader", "ReleaseBackend", "RootfsControl", "RootfsWorkerBackend", "rootfsDBPlacer", "rootfsStartable"},
		"rootfsProofHandles":   {"KillHost and EmptyHost", "rootfs cmdUnit", "staged web generation unitProc", "web generation unitProc"},
		"rootfsRefusals": {"a staged start with a partial identity (marked)", "an unknown runtime (errRuntimeUnknown, marked)",
			"errBuildStateUnwritten", "errNoRootfsControl", "errRootfsBinaryLaunch", "errRootfsRefused",
			"refuseRootfs (a gate's refusal)", "root's /cmd 403 (CmdRootfs's ErrStagedImage, marked)", "root's 403 (ErrStagedImage)",
			"root's pre-start /cmd refusal (CmdRootfs's ErrStartRefused, marked)", "root's pre-start refusal (ErrStartRefused, marked)"},
		"rootfsLaunchRows":   {"web"},
		"rootfsComposerRows": {"run"},
		"rootfsAgentOnlyEnv": {"AGENT_ONLY", "CARLOS_AGENT_ONLY", "HOME", "PATH"},
		// The structural guard's targets on main at Task 1.
		"scanned": {"prepare.go:ExecBackend.writeRootfsLaunchFor", "rootfs.go", "rootfsenv.go"},
	}
	verbGuardFixturesFloor = map[string]verbGuardFixture{
		"rootfs_clean.go":       {},
		"rootfs_direct.go":      {want: []string{"binary verb Control.Stop"}},
		"rootfs_methodvalue.go": {want: []string{"binary verb Control.CmdStatus", "binary verb GenControl.StopGen"}},
		"rootfs_alias.go": {want: []string{"binary verb Control.Stop (on github.com/carlosframework/platform/internal/activator.Control)",
			"binary verb Control.Cmd (on interface{Cmd"}},
		"rootfs_childenv.go": {want: []string{"childEnv in rootfs code"}},
		"rootfs_killhost.go": {want: []string{"KillHost (on *github.com/carlosframework/platform/internal/activator.SplitBackend)"}},
		"rootfs_others.go": {want: []string{"binary verb cmdExeStarter.CmdExe", "binary verb Control.Stop (on *github.com/carlosframework/platform/internal/instancectl.Client)",
			"cgroup.Manager.OpenCleanup in rootfs code", "ExecBackend.openHostCleanup in rootfs code",
			"hostEmptier in rootfs code", "hostKiller in rootfs code", "EmptyHost (on github.com/carlosframework/platform/internal/activator.hostEmptier)"}},
		"rootfs_verbs.go": {want: []string{"binary verb Control.Start", "binary verb Control.Seed", "binary verb Control.Reset",
			"binary verb GenControl.StartGen ", "binary verb GenControl.StartGenExe", "binary verb GenControl.StartSidecarExe"}},
		"rootfs_unitnames.go": {want: []string{"instancectl.UnitName in rootfs code", "instancectl.GenUnitName in rootfs code",
			"unitName in rootfs code", "runUnitName in rootfs code", "cgroup.Manager.OpenCleanupChild in rootfs code"}},
		"rootfs_funcfield.go": {want: []string{"a func-typed field with binary verb Control.Stop's signature",
			"stop, a value with binary verb Control.Stop's signature", "start, a value with binary verb GenControl.StartGenExe's signature"}},
		"named.go": {want: []string{"named.go:ExecBackend.verbGuardRestartRootfs: ", "binary verb Control.Stop", "named.go:verbGuardRootfsState.verbGuardRun: ", "binary verb Control.Cmd"},
			not: []string{"binary verb Control.Seed"}},
		"forward.go": {want: []string{"forward.go:SplitBackend.verbGuardForward", "KillHost (on"},
			not: []string{"EmptyHost (on"}},
	}
	removalGuardFixturesFloor = map[string]string{
		"added.go":              `rawRemovalOwners names "x"`,
		"owner_added.go":        `rootfsRemovalOwners names "x"`,
		"proof_added.go":        `rootfsProofs names "x"`,
		"exception_added.go":    `rootfsRemoverExceptions names "removeRootfsGenFiles=removeRootfsFiles"`,
		"precaller_added.go":    `preStartCallers names "stopRootfs"`,
		"remover_dropped.go":    `rootfsRemovers lost "removeJITDropIn"`,
		"rawremoval_dropped.go": `rawRemovals lost "os.RemoveAll"`,
		"rawremoval_false.go":   `rawRemovals lost "syscall.Rmdir"`,
		"localraw_dropped.go":   `localRawRemovals lost "removeTree"`,
		"once_changed.go":       `onceProof is "removeRootfsUnitFiles"`,
		"missing.go":            "rootfsRemovalOwners not found",
		"shrunk.go":             "",
	}
	// The removal pins at Task 1: the allowances are a ceiling (a pin may
	// lose entries, never gain one), the detectors a floor.
	removalAllowCeiling = map[string][]string{
		"rootfsRemovalOwners":     {"startRootfs", "startRootfsCmd", "stopRootfs", "cleanCmdExe", "handleSweep", "sweepGenLeftover"},
		"rootfsProofs":            {"removeRootfsUnitFiles", "removeRootfsUnitFilesWith", "removeRootfsUnitFilesOnce"},
		"rootfsRemoverExceptions": {"writeJITDropIn=removeJITDropIn"},
		"preStartCallers":         {"startRootfs", "startRootfsCmd"},
		"rawRemovalOwners": {
			"removeRootfsExe", "removeWorkerFiles", "removeRootfsGenFiles", "removeJITDropIn",
			"removeGenFiles", "removeSharedKeyDir", "removeEntry", "removeTree",
			"removeCmdExe", "ensureExeAs", "replaceLink",
			"writeFileExcl", "BuildProbeImage", "bindControlSocket",
			"prepareExecGate", "clearLaunch",
			// Main's #328 egress policy, merged in before Task 7: the owner of
			// its own due file. Not a Plan 3 addition.
			"persistDueLocked",
			// #405 binary jit's binary-only remover (see removalAllowPins):
			// raised here once, by the branch that added it, so the ceiling
			// still names every allowance the guard holds and no more.
			"clearBinaryJITDropIn",
			// #2009 binary generation cleanup (see removalAllowPins).
			"removePlainGenDropIn",
		},
	}
	removalDetectorFloor = map[string][]string{
		"rootfsRemovers": {"removeRootfsFiles", "removeRootfsExe", "removeWorkerFiles", "removeRootfsGenFiles", "removeJITDropIn"},
		"rawRemovals": {"os.Remove", "os.RemoveAll", "syscall.Unlink", "syscall.Unlinkat", "syscall.Rmdir",
			"golang.org/x/sys/unix.Unlink", "golang.org/x/sys/unix.Unlinkat", "golang.org/x/sys/unix.Rmdir",
			"github.com/carlosframework/platform/internal/safefile.Remove"},
		"localRawRemovals": {"removeEntry", "removeTree", "removePlainGenDropIn"},
	}
)

func TestRootfsInvariantTablesOnlyGrow(t *testing.T) {
	have := map[string][]string{}
	for iface, methods := range rootfsBinaryVerbs {
		for _, m := range methods {
			have["rootfsBinaryVerbs"] = append(have["rootfsBinaryVerbs"], iface+"."+m)
		}
	}
	have["rootfsRefusedObjects"] = rootfsRefusedObjects
	have["rootfsRefusedMethods"] = rootfsRefusedMethods
	for typ, field := range rootfsRefusedFields {
		have["rootfsRefusedFields"] = append(have["rootfsRefusedFields"], typ+"."+field)
	}
	for path, names := range rootfsRefusedForeign {
		for _, n := range names {
			have["rootfsRefusedForeign"] = append(have["rootfsRefusedForeign"], path+"."+n)
		}
	}
	have["rootfsSeamInterfaces"] = rootfsSeamInterfaces
	for name := range rootfsProofHandles {
		have["rootfsProofHandles"] = append(have["rootfsProofHandles"], name)
	}
	for _, c := range rootfsRefusals {
		have["rootfsRefusals"] = append(have["rootfsRefusals"], c.name)
	}
	for name := range rootfsLaunchRows {
		have["rootfsLaunchRows"] = append(have["rootfsLaunchRows"], name)
	}
	for name := range rootfsComposerRows {
		have["rootfsComposerRows"] = append(have["rootfsComposerRows"], name)
	}
	for name := range rootfsAgentOnlyEnv {
		have["rootfsAgentOnlyEnv"] = append(have["rootfsAgentOnlyEnv"], name)
	}
	pkg, err := loadVerbGuardPackage()
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range realScanTargets(t, newVerbGuard(t, pkg)) {
		have["scanned"] = append(have["scanned"], target.name)
	}
	for table, floor := range rootfsInvariantFloor {
		for _, row := range floor {
			if !slices.Contains(have[table], row) {
				t.Errorf("%s lost %q: the invariant tables only grow", table, row)
			}
		}
	}
	for fixture, floor := range verbGuardFixturesFloor {
		now, ok := verbGuardFixtures[fixture]
		switch {
		case !ok:
			t.Errorf("verb guard fixture %s is gone", fixture)
		case len(floor.want) == 0 && len(now.want) > 0:
			t.Errorf("verb guard fixture %s was clean and now expects refusals: add a new fixture instead", fixture)
		}
		for _, w := range floor.want {
			if !slices.Contains(now.want, w) {
				t.Errorf("verb guard fixture %s no longer expects %q", fixture, w)
			}
		}
		for _, n := range floor.not {
			if !slices.Contains(now.not, n) {
				t.Errorf("verb guard fixture %s no longer keeps %q out of scope", fixture, n)
			}
		}
	}
	for fixture, want := range removalGuardFixturesFloor {
		if now, ok := removalGuardFixtures[fixture]; !ok || now != want {
			t.Errorf("removal guard fixture %s expects %q, at Task 1 %q", fixture, now, want)
		}
	}
	for name, ceiling := range removalAllowCeiling {
		for _, e := range removalAllowPins[name] {
			if !slices.Contains(ceiling, e) {
				t.Errorf("removalAllowPins[%s] gained %q: root's removal allowances never grow", name, e)
			}
		}
	}
	if len(removalAllowPins) < len(removalAllowCeiling) {
		t.Errorf("removalAllowPins checks %d maps, Task 1 checked %d", len(removalAllowPins), len(removalAllowCeiling))
	}
	for name, floor := range removalDetectorFloor {
		for _, e := range floor {
			if !slices.Contains(removalDetectorPins[name], e) {
				t.Errorf("removalDetectorPins[%s] lost %q: the removal guard's detectors never shrink", name, e)
			}
		}
	}
	if removalConstPins["onceProof"] != "removeRootfsUnitFilesOnce" {
		t.Errorf("removalConstPins no longer pins onceProof")
	}
}
