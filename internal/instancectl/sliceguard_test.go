package instancectl

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// The slice-use guard (spec §6.5, ruling 7; plan rulings C1, C3, C17,
// C22). A capped worker runs in a sibling of its copy's slice, so any
// function that names a host slice by hand sees one copy's slice and not
// its workers'. Every such function is classified here, in one place, and
// a new one fails this test until someone has decided which it is.
//
// Three classes are scanned, by function, over every non-test Go file of
// the module (testdata and vendor skipped, as go list does; the build-tag
// variants of one function are one function). A class is shown by a name
// in sliceTriggers, by a string literal, or by a package-level const or
// var whose value shows it:
//
//   - construct: it names a host slice by hand (or a literal holding
//     "carlos-instances-"). Its entry says why the copy's slice alone is
//     right (copyOnly), or names the task that classifies it (pending); a
//     construct that also calls a wrapper needs neither.
//   - wrapper: it calls a reviewed wrapper, HostSlices or a helper built
//     on it. A wrapper alone needs no entry.
//   - parent: it names carlos-instances.slice itself. Its entry says how:
//     a walk of every child, a path test that holds for siblings too, or
//     a property of the parent (or of a caller's slice joined under it).
//
// The fourth class, a consumer of a slice it did not build, is the fixed
// list sliceConsumers, not a scan.
type sliceClass uint8

const (
	classConstruct sliceClass = 1 << iota
	classWrapper
	classParent
)

func (c sliceClass) String() string {
	var parts []string
	for _, n := range []struct {
		c    sliceClass
		name string
	}{{classConstruct, "construct"}, {classWrapper, "wrapper"}, {classParent, "parent"}} {
		if c&n.c != 0 {
			parts = append(parts, n.name)
		}
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, "+")
}

// sliceTriggers are the names whose use is a class, matched by name
// wherever they appear. WorkerSliceName and WorkerSliceNameOf are
// construct triggers (C1), as are CopySliceOf and workerUnitGroups, which
// also build a host slice name or path. The wrappers are the spec's set
// only (C1): HostSlices and the helpers built on it.
var sliceTriggers = map[string]sliceClass{
	"SliceName": classConstruct, "SliceControlGroup": classConstruct, "RunUnitControlGroup": classConstruct,
	"ClaimUnitControlGroup": classConstruct, "BoundClaimUnitControlGroup": classConstruct, "hostSlicePrefix": classConstruct,
	"WorkerSliceName": classConstruct, "WorkerSliceNameOf": classConstruct, "CopySliceOf": classConstruct, "workerUnitGroups": classConstruct,

	"HostSlices": classWrapper, "HostSlicesEmpty": classWrapper, "hostSlicesEvents": classWrapper, "hostSliceCgroups": classWrapper,

	"InstancesSlice": classParent, "parentSlices": classParent,
}

// The literals whose presence is a class.
const (
	sliceConstructLiteral = "carlos-instances-"
	sliceParentLiteral    = "carlos-instances.slice"
)

// The parent dispositions.
const (
	walksAll       = "walks-all"       // it walks every child of the parent
	containment    = "containment"     // a path test that holds for siblings too
	parentProperty = "parent-property" // a property of the parent, or a caller's slice joined under it
)

// sliceUse is one function's entry: the classes it shows and its
// dispositions.
type sliceUse struct {
	classes  sliceClass
	copyOnly string // construct: why the copy's slice alone (or the copy and one worker) is right
	pending  int    // construct: the task of #1743 that classifies it
	parent   string // parent: walksAll, containment or parentProperty
}

// sliceScan is what the scanner saw: the classes of every function that
// shows one, and the directory of every function, by key.
type sliceScan struct {
	classes map[string]sliceClass
	funcs   map[string]string
}

// sliceKey is package.Receiver.Function, or package.Function.
func sliceKey(pkg string, fn *ast.FuncDecl) string {
	if fn.Recv != nil && len(fn.Recv.List) == 1 {
		t := fn.Recv.List[0].Type
		if s, ok := t.(*ast.StarExpr); ok {
			t = s.X
		}
		if ix, ok := t.(*ast.IndexExpr); ok {
			t = ix.X
		}
		if ix, ok := t.(*ast.IndexListExpr); ok {
			t = ix.X
		}
		if id, ok := t.(*ast.Ident); ok {
			return pkg + "." + id.Name + "." + fn.Name.Name
		}
	}
	return pkg + "." + fn.Name.Name
}

// sliceFile is one parsed file, with its package and its imports (local
// name to package name).
type sliceFile struct {
	dir, pkg string
	imports  map[string]string
	f        *ast.File
}

// classesOf is the one classification: the classes node shows, read in
// file's scope. derived holds package-level names ("pkg.Name") whose
// value names a slice or the parent: a const or var holding the literal
// is as much a trigger as the literal itself.
func classesOf(file sliceFile, derived map[string]sliceClass, node ast.Node) sliceClass {
	var c sliceClass
	ast.Inspect(node, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			// A wrapper counts only where it is called: a reference kept
			// after its call was removed enumerates nothing (review A P2).
			switch fun := x.Fun.(type) {
			case *ast.Ident:
				c |= sliceTriggers[fun.Name] & classWrapper
			case *ast.SelectorExpr: // pkg.HostSlices(...), b.hostSlicesEvents(...)
				c |= sliceTriggers[fun.Sel.Name] & classWrapper
			}
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok {
				if pkg, ok := file.imports[id.Name]; ok {
					c |= (sliceTriggers[x.Sel.Name] | derived[pkg+"."+x.Sel.Name]) &^ classWrapper
					return false
				}
			}
		case *ast.Ident:
			c |= (sliceTriggers[x.Name] | derived[file.pkg+"."+x.Name]) &^ classWrapper
		case *ast.BasicLit:
			if x.Kind != token.STRING {
				break
			}
			s, err := strconv.Unquote(x.Value)
			if err != nil {
				s = x.Value
			}
			if strings.Contains(s, sliceConstructLiteral) {
				c |= classConstruct
			}
			if strings.Contains(s, sliceParentLiteral) {
				c |= classParent
			}
		}
		return true
	})
	return c
}

// parseSliceFiles parses every non-test Go file under root, skipping
// testdata, vendor and dot or underscore directories below it, as go list
// does. An import of this module is named by its directory's package.
func parseSliceFiles(root string) ([]sliceFile, error) {
	module := ""
	if b, err := os.ReadFile(filepath.Join(root, "go.mod")); err == nil {
		module = modfileModule(string(b))
	}
	fset := token.NewFileSet()
	var files []sliceFile
	pkgOfDir := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != root && (name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		dir := filepath.Dir(path)
		pkgOfDir[dir] = f.Name.Name
		files = append(files, sliceFile{dir: dir, pkg: f.Name.Name, f: f})
		return nil
	})
	if err != nil {
		return nil, err
	}
	for i := range files {
		files[i].imports = map[string]string{}
		for _, imp := range files[i].f.Imports {
			p, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return nil, err
			}
			pkg := p[strings.LastIndexByte(p, '/')+1:]
			if rel, ok := strings.CutPrefix(p, module+"/"); ok && module != "" {
				if name, ok := pkgOfDir[filepath.Join(root, filepath.FromSlash(rel))]; ok {
					pkg = name
				}
			}
			local := pkg
			if imp.Name != nil {
				local = imp.Name.Name
			}
			files[i].imports[local] = pkg
		}
	}
	return files, nil
}

func modfileModule(gomod string) string {
	for _, line := range strings.Split(gomod, "\n") {
		if m, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
			return strings.Trim(strings.TrimSpace(m), `"`)
		}
	}
	return ""
}

// classifySliceUse classifies every function under root. Package-level
// consts and vars are not entries; a name whose value shows a class
// passes it to every function that uses the name (to a fixed point). A
// key two directories both define is an error when it shows a class: an
// entry could not say which it means.
func classifySliceUse(root string) (sliceScan, error) {
	files, err := parseSliceFiles(root)
	if err != nil {
		return sliceScan{}, err
	}
	derived := map[string]sliceClass{}
	for changed := true; changed; {
		changed = false
		for _, file := range files {
			for _, d := range file.f.Decls {
				g, ok := d.(*ast.GenDecl)
				if !ok || (g.Tok != token.CONST && g.Tok != token.VAR) {
					continue
				}
				for _, spec := range g.Specs {
					v := spec.(*ast.ValueSpec)
					for i, name := range v.Names {
						var c sliceClass
						if i < len(v.Values) {
							c = classesOf(file, derived, v.Values[i])
						} else if len(v.Values) == 1 {
							c = classesOf(file, derived, v.Values[0])
						}
						key := file.pkg + "." + name.Name
						if c|derived[key] != derived[key] {
							derived[key] |= c
							changed = true
						}
					}
				}
			}
		}
	}
	scan := sliceScan{classes: map[string]sliceClass{}, funcs: map[string]string{}}
	for _, file := range files {
		for _, d := range file.f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			key := sliceKey(file.pkg, fn)
			var c sliceClass
			if fn.Body != nil {
				c = classesOf(file, derived, fn.Body)
			}
			if prev, seen := scan.funcs[key]; seen && prev != file.dir && (c != 0 || scan.classes[key] != 0) {
				return sliceScan{}, fmt.Errorf("%s is defined in both %s and %s", key, prev, file.dir)
			}
			scan.funcs[key] = file.dir
			if c != 0 {
				scan.classes[key] |= c // build-tag variants: the union
			}
		}
	}
	return scan, nil
}

// checkSliceUse is every way scan and allow disagree, one line each,
// sorted: a construct or parent function with no entry, an entry naming
// no function, observed classes that differ from the entry's, and a
// disposition its classes do not allow.
func checkSliceUse(scan sliceScan, allow map[string]sliceUse) []string {
	var bad []string
	for key, c := range scan.classes {
		if _, ok := allow[key]; !ok && c&(classConstruct|classParent) != 0 {
			bad = append(bad, fmt.Sprintf("%s: shows %s and has no entry", key, c))
		}
	}
	for key, u := range allow {
		if _, ok := scan.funcs[key]; !ok {
			bad = append(bad, fmt.Sprintf("%s: the entry names no function", key))
			continue
		}
		if c := scan.classes[key]; c != u.classes {
			bad = append(bad, fmt.Sprintf("%s: shows %s, the entry says %s", key, c, u.classes))
		}
		bad = append(bad, sliceDispositionProblems(key, u)...)
	}
	sort.Strings(bad)
	return bad
}

func sliceDispositionProblems(key string, u sliceUse) []string {
	var bad []string
	if u.classes&(classConstruct|classParent) == 0 {
		bad = append(bad, fmt.Sprintf("%s: shows neither construct nor parent and needs no entry", key))
	}
	switch {
	case u.classes&classConstruct == 0 && (u.copyOnly != "" || u.pending != 0):
		bad = append(bad, fmt.Sprintf("%s: copy-only or pending on a function that constructs nothing", key))
	case u.copyOnly != "" && u.pending != 0:
		bad = append(bad, fmt.Sprintf("%s: both copy-only and pending", key))
	case u.classes&classConstruct != 0 && u.classes&classWrapper == 0 && u.copyOnly == "" && u.pending == 0:
		bad = append(bad, fmt.Sprintf("%s: construct with no wrapper needs copy-only: <reason> or pending: task N", key))
	}
	switch {
	case u.classes&classParent == 0 && u.parent != "":
		bad = append(bad, fmt.Sprintf("%s: a parent disposition on a function that names no parent", key))
	case u.classes&classParent != 0 && u.parent != walksAll && u.parent != containment && u.parent != parentProperty:
		bad = append(bad, fmt.Sprintf("%s: parent disposition %q is none of %s, %s, %s", key, u.parent, walksAll, containment, parentProperty))
	}
	return bad
}

// sliceConsumer is a function that takes a slice it did not build, the
// callers that supply it, and the test that covers it (spec §6.5).
type sliceConsumer struct {
	callers []string
	test    string
}

// sliceConsumers is the fixed list of four. Rootfs units bypass the
// unitProc's p.slice: their events go through unitEvents, which builds
// the paths itself (C3).
var sliceConsumers = map[string]sliceConsumer{
	"instancectl.Server.rootfsView": {
		callers: []string{"instancectl.Server.startRootfs"},
		test:    "TestCappedWorkerStartOrder",
	},
	"instancectl.Server.rootfsPlaced": {
		callers: []string{"instancectl.Server.startRootfs", "instancectl.Server.startRootfsCmd"},
		test:    "TestCappedWorkerPlacementRefusedElsewhere",
	},
	"instancectl.Server.rootfsUnitProven": {
		callers: []string{
			"instancectl.Server.removeRootfsUnitFilesWith", // reached from these four
			"instancectl.Server.removeRootfsUnitFiles",
			"instancectl.Server.removeRootfsUnitFilesOnce",
			"instancectl.Server.handleSweep",      // builds its own slice (C22)
			"instancectl.Server.sweepGenLeftover", // builds its own slice (C22)
		},
		test: "TestStopCappedWorkerProvesTheWorkerSlicePath",
	},
	"activator.ExecBackend.observe": { // its evidence closure calls events(p.slice, p.unit)
		callers: []string{"activator.ExecBackend.newUnitProcFor", "activator.ExecBackend.newRootfsWorkerProc"},
		test:    "TestUnitEventsReadsBothSlicePathsForAWorker",
	},
}

func checkSliceConsumers(scan sliceScan) []string {
	var bad []string
	for key, c := range sliceConsumers {
		if _, ok := scan.funcs[key]; !ok {
			bad = append(bad, fmt.Sprintf("consumer %s: no such function", key))
		}
		for _, caller := range c.callers {
			if _, ok := scan.funcs[caller]; !ok {
				bad = append(bad, fmt.Sprintf("consumer %s: caller %s: no such function", key, caller))
			}
		}
	}
	sort.Strings(bad)
	return bad
}

var (
	productionSliceScanOnce sync.Once
	productionSliceScan     sliceScan
	productionSliceScanErr  error
)

// productionSliceUse is the scan of the whole module, from this
// package's directory, once per process.
func productionSliceUse(t *testing.T) sliceScan {
	t.Helper()
	productionSliceScanOnce.Do(func() {
		root := filepath.Join("..", "..")
		if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
			productionSliceScanErr = fmt.Errorf("the scan's root is not the module root: %w", err)
			return
		}
		productionSliceScan, productionSliceScanErr = classifySliceUse(root)
	})
	if productionSliceScanErr != nil {
		t.Fatal(productionSliceScanErr)
	}
	return productionSliceScan
}

func TestSliceGuard(t *testing.T) {
	scan := productionSliceUse(t)
	bad := append(checkSliceUse(scan, sliceUses), checkSliceConsumers(scan)...)
	if len(bad) > 0 {
		t.Fatalf("the slice-use guard disagrees with the code (spec §6.5):\n  %s", strings.Join(bad, "\n  "))
	}
}

// The guard is proven against real sites, not only a fixture.
func TestSliceGuardClassifiesRealSites(t *testing.T) {
	scan := productionSliceUse(t)
	for key, want := range map[string]sliceUse{
		"host.productionRetiredGenerationKernelCensus": {classes: classParent, parent: walksAll},    // rootgeneration_retired_linux.go:232
		"host.generationServiceEnv.reader":             {classes: classParent, parent: containment}, // rootgeneration_services_linux.go:189
		// A capped start (task 2): the start builds the slice, one copy's
		// and one worker's; the placement check joins it under the parent.
		"instancectl.Server.startRootfs":  {classes: classConstruct, copyOnly: workerReason},
		"instancectl.Server.rootfsPlaced": {classes: classParent, parent: parentProperty},
		// Egress (task 3): assert covers every slice through HostSlices;
		// hostOf names one physical slice, a copy's or a worker's.
		"instancectl.EgressAsserter.assertCopyLocked": {classes: classConstruct | classWrapper},
		"instancectl.EgressAsserter.hostOf":           {classes: classConstruct, copyOnly: egressSliceReason},
		"instancectl.isHostSliceName":                 {classes: classConstruct, copyOnly: egressSliceReason},
		"instancectl.populatedHostSlices":             {classes: classConstruct | classParent, copyOnly: egressSliceReason, parent: walksAll},
		// The host-empty proofs (task 6). Stop waits on its unit's group
		// in the copy's slice and on every worker slice HostSlices lists;
		// the moves count builds the copy's directory and lists the rest.
		"instancectl.ClaimUnits.Stop": {classes: classConstruct | classWrapper},
		"host.hostSliceCgroups":       {classes: classConstruct | classWrapper},
		// The agent's unit events read both of a worker's paths (C3).
		"activator.ExecBackend.unitEvents":     {classes: classConstruct | classParent, copyOnly: proofReason, parent: parentProperty},
		"activator.workerProcSlice":            {classes: classConstruct, copyOnly: workerReason},
		"activator.ExecBackend.newUnitProcFor": {classes: classConstruct, copyOnly: roleReason},
		"instancectl.ClaimUnits.Placement":     {classes: classConstruct, copyOnly: refuseReason},
		// Through a package-level const holding the parent's literal.
		"edgefence.Rules": {classes: classParent, parent: parentProperty},
		"host.runAgent":   {classes: classParent, parent: walksAll},
	} {
		if got := scan.classes[key]; got != want.classes {
			t.Errorf("%s: the scanner sees %s, want %s", key, got, want.classes)
		}
		if got := sliceUses[key]; got.classes != want.classes || got.parent != want.parent || got.pending != want.pending || (got.copyOnly != "") != (want.copyOnly != "") {
			t.Errorf("%s: the entry is %+v, want %+v", key, got, want)
		}
	}
	// A host-empty proof builds no slice name (task 6): it calls a
	// reviewed wrapper and nothing else, so it shows wrapper alone and has
	// no entry. HA release, replica retirement and pool withdrawal read
	// hostSlicesEvents; the claim-stop witness and the moves count read
	// hostSliceCgroups; the claim unit's idle proof lists HostSlices.
	for _, proof := range []string{
		"activator.ExecBackend.hostSliceEmpty",
		"activator.ExecBackend.ReplicaRetirementEmpty",
		"activator.ExecBackend.poolWithdrawalEmpty",
		"host.noProcessGroups",
		"host.hostProcsEverySlice",
		"instancectl.ClaimUnits.cgroupEmpty",
	} {
		if got := scan.classes[proof]; got != classWrapper {
			t.Errorf("%s: the scanner sees %s, want wrapper alone", proof, got)
		}
		if _, ok := sliceUses[proof]; ok {
			t.Errorf("%s has an entry; a proof that only calls a wrapper needs none", proof)
		}
	}
	// The unitProc proof and the start's view of its drop-in are
	// consumers: each takes its slice from its caller, shows no scanned
	// class, has no entry, and is on the fixed list.
	for _, consumer := range []string{"activator.ExecBackend.observe", "instancectl.Server.rootfsView"} {
		if _, ok := scan.funcs[consumer]; !ok {
			t.Errorf("%s: no such function", consumer)
		}
		if c := scan.classes[consumer]; c != 0 {
			t.Errorf("%s: the scanner sees %s, want none", consumer, c)
		}
		if _, ok := sliceUses[consumer]; ok {
			t.Errorf("%s has an entry; a consumer builds no slice", consumer)
		}
		if _, ok := sliceConsumers[consumer]; !ok {
			t.Errorf("%s is not in sliceConsumers", consumer)
		}
	}
	// The placement check builds no slice either: its entry is for the
	// parent it joins its caller's slice under.
	if _, ok := sliceConsumers["instancectl.Server.rootfsPlaced"]; !ok {
		t.Error("instancectl.Server.rootfsPlaced is not in sliceConsumers")
	}
}

// No slice use is still waiting for its task: task 9 classified the last
// three (size read-back, status and metrics), so every row now carries its
// final disposition and none may be pending.
func TestSliceGuardHasNoPending(t *testing.T) {
	var bad []string
	for key, u := range sliceUses {
		if u.pending != 0 {
			bad = append(bad, fmt.Sprintf("%s: pending: task %d", key, u.pending))
		}
	}
	sort.Strings(bad)
	if len(bad) > 0 {
		t.Fatalf("slice uses still pending a task (none may be):\n  %s", strings.Join(bad, "\n  "))
	}
	// Task 9's three rows, as the scanner sees them. The read-back and
	// the status cell's worker half call a wrapper alone and have no entry.
	scan := productionSliceUse(t)
	for _, key := range []string{"instancectl.Server.writeSizeReadBack", "host.workerSizes"} {
		if got := scan.classes[key]; got != classWrapper {
			t.Errorf("%s: the scanner sees %s, want wrapper alone", key, got)
		}
		if _, ok := sliceUses[key]; ok {
			t.Errorf("%s has an entry; a function that only calls a wrapper needs none", key)
		}
	}
	for _, key := range []string{"host.readSizeInForce", "host.nestedUnitReadings"} {
		if got := scan.classes[key]; got != classConstruct {
			t.Errorf("%s: the scanner sees %s, want construct", key, got)
		}
		if sliceUses[key].copyOnly == "" {
			t.Errorf("%s: no copy-only reason", key)
		}
	}
}

// A new proof that reads the copy's slice alone, with no entry, fails the
// guard. This scans the fixture alone and never the production census.
func TestSliceGuardCatchesANewCopyOnlyProof(t *testing.T) {
	scan, err := classifySliceUse(filepath.Join("testdata", "sliceguard"))
	if err != nil {
		t.Fatal(err)
	}
	const key = "sliceguard.hostStopped"
	if c := scan.classes[key]; c != classConstruct {
		t.Fatalf("%s: the scanner sees %s, want construct", key, c)
	}
	bad := checkSliceUse(scan, map[string]sliceUse{})
	want := key + ": shows construct and has no entry"
	if len(bad) != 1 || bad[0] != want {
		t.Fatalf("the guard reported %q, want [%q]", bad, want)
	}
}

// A wrapper is credited only where it is called (review A P2). A proof
// that builds the copy's slice and keeps a reference to HostSlices, its
// call gone, shows construct alone, so an entry that still says it calls
// a wrapper fails; the same proof with the call shows both.
func TestSliceGuardCreditsAWrapperOnlyWhenCalled(t *testing.T) {
	scan, err := classifySliceUse(filepath.Join("testdata", "sliceguard_ref"))
	if err != nil {
		t.Fatal(err)
	}
	const ref, called = "sliceguardref.hostStoppedByReference", "sliceguardref.hostStoppedByCall"
	if c := scan.classes[ref]; c != classConstruct {
		t.Errorf("%s: the scanner sees %s, want construct alone", ref, c)
	}
	if c := scan.classes[called]; c != classConstruct|classWrapper {
		t.Errorf("%s: the scanner sees %s, want construct+wrapper", called, c)
	}
	entry := sliceUse{classes: classConstruct | classWrapper}
	bad := checkSliceUse(scan, map[string]sliceUse{ref: entry, called: entry})
	want := ref + ": shows construct, the entry says construct+wrapper"
	if len(bad) != 1 || bad[0] != want {
		t.Fatalf("the guard reported %q, want [%q]", bad, want)
	}
}

// Each disposition rule refuses what it should.
func TestSliceGuardDispositions(t *testing.T) {
	scan := sliceScan{
		classes: map[string]sliceClass{"p.a": classConstruct, "p.b": classParent, "p.c": classConstruct | classWrapper, "p.d": classWrapper},
		funcs:   map[string]string{"p.a": ".", "p.b": ".", "p.c": ".", "p.d": ".", "p.e": "."},
	}
	for name, tc := range map[string]struct {
		allow map[string]sliceUse
		want  string
	}{
		"construct with no reason":              {map[string]sliceUse{"p.a": {classes: classConstruct}}, "p.a: construct with no wrapper needs"},
		"both copy-only and pending":            {map[string]sliceUse{"p.a": {classes: classConstruct, copyOnly: "x", pending: 2}}, "p.a: both copy-only and pending"},
		"an unknown parent disposition":         {map[string]sliceUse{"p.b": {classes: classParent, parent: "fine"}}, `p.b: parent disposition "fine"`},
		"a parent with no disposition":          {map[string]sliceUse{"p.b": {classes: classParent}}, `p.b: parent disposition ""`},
		"copy-only on a parent":                 {map[string]sliceUse{"p.b": {classes: classParent, parent: walksAll, copyOnly: "x"}}, "p.b: copy-only or pending on a function that constructs nothing"},
		"a parent disposition on a construct":   {map[string]sliceUse{"p.a": {classes: classConstruct, copyOnly: "x", parent: walksAll}}, "p.a: a parent disposition on a function that names no parent"},
		"classes that differ":                   {map[string]sliceUse{"p.c": {classes: classConstruct, copyOnly: "x"}}, "p.c: shows construct+wrapper, the entry says construct"},
		"an entry naming no function":           {map[string]sliceUse{"p.z": {classes: classConstruct, copyOnly: "x"}}, "p.z: the entry names no function"},
		"an entry for a wrapper alone":          {map[string]sliceUse{"p.d": {classes: classWrapper}}, "p.d: shows neither construct nor parent"},
		"an entry for a function with no class": {map[string]sliceUse{"p.e": {classes: classConstruct, copyOnly: "x"}}, "p.e: shows none, the entry says construct"},
	} {
		t.Run(name, func(t *testing.T) {
			allow := map[string]sliceUse{"p.a": {classes: classConstruct, copyOnly: "x"}, "p.b": {classes: classParent, parent: walksAll}, "p.c": {classes: classConstruct | classWrapper}}
			for k, v := range tc.allow {
				allow[k] = v
			}
			bad := checkSliceUse(scan, allow)
			for _, b := range bad {
				if strings.HasPrefix(b, tc.want) {
					return
				}
			}
			t.Fatalf("the guard reported %q, want a line starting %q", bad, tc.want)
		})
	}
	// And the base list is clean, so each case above is its own finding.
	if bad := checkSliceUse(scan, map[string]sliceUse{"p.a": {classes: classConstruct, copyOnly: "x"}, "p.b": {classes: classParent, parent: walksAll}, "p.c": {classes: classConstruct | classWrapper}}); len(bad) > 0 {
		t.Fatalf("the base list is not clean: %q", bad)
	}
}

// The copy-only reasons.
const (
	namesReason  = "defines the names"
	webReason    = "web's tier and placement (spec §6.3)"
	refuseReason = "gVisor, demo, probe and claim-unit paths refuse workers (spec §3)"
	roleReason   = "a binary role, a seed or a generation runs in the copy's slice; only a capped worker leaves it (spec §6.3)"
	// A capped worker's start (task 2) acts on one copy and one worker:
	// the copy's slice, or that worker's own, each built from the request.
	workerReason = "one copy and one worker: a start is of one unit, in the copy's slice or in its capped worker's own (spec §6.3)"
	// A termination proof (task 5) is of one unit: the copy's slice path,
	// and for a worker unit its canonical worker-slice path as well.
	proofReason = "one unit: the copy's slice, and for a worker unit its group in its own slice too (workerUnitGroups), so the proof reads both paths (spec §6.5)"
	// The egress sweep (task 3) is handed physical slices one at a time,
	// each a copy's own or a worker's, from its walk of the parent.
	egressSliceReason = "one physical slice, a copy's or a worker's, from the sweep's walk of every slice"
)

// sliceUses is the allow-list, keyed package.Receiver.Function. A row
// pending a later task of #1743 is classified by that task, which
// replaces pending with its final disposition.
var sliceUses = map[string]sliceUse{
	// The name helpers, HostSlices among them.
	"instancectl.SliceName":                  {classes: classConstruct, copyOnly: namesReason},
	"instancectl.SliceControlGroup":          {classes: classConstruct | classParent, copyOnly: namesReason, parent: parentProperty},
	"instancectl.RunUnitControlGroup":        {classes: classConstruct | classParent, copyOnly: namesReason, parent: parentProperty},
	"instancectl.ClaimUnitControlGroup":      {classes: classConstruct, copyOnly: namesReason},
	"instancectl.BoundClaimUnitControlGroup": {classes: classConstruct | classParent, copyOnly: namesReason, parent: parentProperty},
	"instancectl.WorkerSliceName":            {classes: classConstruct, copyOnly: namesReason},
	"instancectl.WorkerSliceNameOf":          {classes: classConstruct, copyOnly: namesReason},
	"instancectl.ParseWorkerSliceName":       {classes: classConstruct, copyOnly: namesReason},
	"instancectl.CopySliceOf":                {classes: classConstruct, copyOnly: namesReason},
	"instancectl.workerUnitGroups":           {classes: classConstruct | classParent, copyOnly: namesReason, parent: parentProperty},
	"instancectl.HostSlices":                 {classes: classConstruct | classParent, copyOnly: namesReason + ": the copy's slice and every worker slice present", parent: walksAll},
	"instancectl.HostSlicesEmpty":            {classes: classWrapper | classParent, parent: parentProperty},
	"instancectl.slicesIdle":                 {classes: classParent, parent: parentProperty},

	// Web's tier and placement.
	"instancectl.Server.lockSliceWrites": {classes: classConstruct, copyOnly: webReason},
	"instancectl.sliceTierFor":           {classes: classConstruct, copyOnly: webReason},
	"instancectl.hostMountLines":         {classes: classConstruct, copyOnly: webReason},
	"instancectl.Server.slicePopulated":  {classes: classConstruct | classParent, copyOnly: webReason, parent: parentProperty},
	"instancectl.Server.genView":         {classes: classConstruct, copyOnly: webReason},
	"instancectl.Server.handleParent":    {classes: classConstruct, copyOnly: webReason},
	"instancectl.Server.handleSize":      {classes: classConstruct, copyOnly: webReason},

	// Units that never run in a worker slice.
	"instancectl.Server.killGen":           {classes: classConstruct, copyOnly: roleReason},
	"instancectl.Server.stopSeed":          {classes: classConstruct, copyOnly: roleReason + ": handleSeed's cgroup wait, moved here whole (binary jit #405)"},
	"activator.ExecBackend.newUnitProcFor": {classes: classConstruct, copyOnly: roleReason + "; a rootfs unit's events bypass p.slice through unitEvents (C3)"},

	// gVisor, demo, probe and claim-unit paths.
	"instancectl.gvisorUnitProperties":              {classes: classConstruct | classParent, copyOnly: refuseReason, parent: parentProperty},
	"instancectl.Server.assertGVisorUnit":           {classes: classConstruct | classParent, copyOnly: refuseReason, parent: parentProperty},
	"instancectl.Server.assertGVisorIdle":           {classes: classConstruct | classParent, copyOnly: refuseReason, parent: parentProperty},
	"instancectl.Server.clearGVisorAllows":          {classes: classConstruct | classParent, copyOnly: refuseReason, parent: parentProperty},
	"instancectl.Server.gvisorUnitNeverLoaded":      {classes: classConstruct | classParent, copyOnly: refuseReason, parent: parentProperty},
	"instancectl.Server.assertSandboxDrain":         {classes: classConstruct | classParent, copyOnly: refuseReason, parent: parentProperty},
	"instancectl.Server.assertGVisorProbeProcesses": {classes: classParent, parent: parentProperty},
	"instancectl.Server.gvisorProbeKernelLimits":    {classes: classParent, parent: parentProperty},
	"instancectl.Server.gvisorProbeNeverLoaded":     {classes: classParent, parent: parentProperty},
	"instancectl.Server.proveGVisorProbeGone":       {classes: classParent, parent: parentProperty},
	"instancectl.Server.proveRunGone":               {classes: classConstruct | classParent, copyOnly: refuseReason, parent: parentProperty},
	"instancectl.Server.assertDemoUnit":             {classes: classConstruct, copyOnly: refuseReason},
	"instancectl.Server.demoCgroupReadback":         {classes: classConstruct | classParent, copyOnly: refuseReason, parent: parentProperty},
	"instancectl.Server.freezeDemoLocal":            {classes: classParent, parent: parentProperty},
	"instancectl.Server.stopDemoUnits":              {classes: classConstruct, copyOnly: refuseReason},
	"instancectl.ClaimUnits.Placement":              {classes: classConstruct, copyOnly: refuseReason + ": the claim run unit and its group in the copy's slice, the one unit a claim host runs. The idle proofs it feeds, ClaimUnits.cgroupEmpty and ClaimUnits.Stop, read every worker slice too, through HostSlices (task 6)"},
	"host.claimLaunchPlacement":                     {classes: classConstruct, copyOnly: refuseReason},
	"host.generationBindingGroup":                   {classes: classConstruct, copyOnly: refuseReason},
	"host.claimEffectiveUnit":                       {classes: classConstruct, copyOnly: refuseReason},
	"host.claimBoundUnitDefinition":                 {classes: classConstruct, copyOnly: refuseReason},
	"host.validateClaimContainment":                 {classes: classConstruct, copyOnly: refuseReason},
	"activator.RoleLaunch.startIsolated":            {classes: classConstruct, copyOnly: refuseReason},

	// Properties of the parent, and a caller's slice joined under it.
	"instancectl.Server.allowResolvers":        {classes: classParent, parent: parentProperty},
	"instancectl.Server.applyLocalDeny":        {classes: classParent, parent: parentProperty},
	"instancectl.Server.edgeFenceDeny":         {classes: classParent, parent: parentProperty},
	"instancectl.Server.fenceWithoutAddresses": {classes: classParent, parent: parentProperty},
	"instancectl.EgressAsserter.reach":         {classes: classParent, parent: parentProperty},
	"edgefence.Rules":                          {classes: classParent, parent: parentProperty},
	"managedboot.GatedUnits":                   {classes: classParent, parent: parentProperty},
	"managedboot.reachesMaintenance":           {classes: classParent, parent: parentProperty},
	"instancectl.WaitCgroupEmpty":              {classes: classParent, parent: parentProperty},
	"instancectl.sliceRunningServices":         {classes: classParent, parent: parentProperty},
	"instancectl.Server.rootfsUnitProven":      {classes: classParent, parent: parentProperty},
	"activator.cgroupEventsUnder":              {classes: classParent, parent: parentProperty},

	// Walks of every child, and a path test that holds for siblings.
	"host.productionRetiredGenerationKernelCensus": {classes: classParent, parent: walksAll},
	"host.runAgent":                    {classes: classParent, parent: walksAll},
	"host.generationServiceEnv.reader": {classes: classParent, parent: containment},

	// The egress sweep and assert (task 3). assert lists every slice of
	// the copy through HostSlices and needs no reason. The sweep walks
	// every child of the parent, worker slices among them, and each of
	// the rest takes one physical slice and maps it to its copy: its host
	// (hostOf), or its lock (CopySliceOf).
	"instancectl.EgressAsserter.assertCopyLocked": {classes: classConstruct | classWrapper},
	"instancectl.populatedHostSlices":             {classes: classConstruct | classParent, copyOnly: egressSliceReason + ": the prefix test admits a worker slice as it does a copy's, and the sweep names each by its host", parent: walksAll},
	"instancectl.EgressAsserter.hostOf":           {classes: classConstruct, copyOnly: egressSliceReason + ": a copy's slice or a worker's is named by the copy's host, and must give itself back from that host"},
	"instancectl.isHostSliceName":                 {classes: classConstruct, copyOnly: egressSliceReason + ": a name test that admits worker slices; due files are one per physical slice (spec §6.5)"},
	"instancectl.EgressAsserter.dischargeIdle":    {classes: classConstruct, copyOnly: egressSliceReason + ": what that slice owes, under its copy's lock (spec §6.5)"},
	"instancectl.EgressAsserter.closeUnnamed":     {classes: classConstruct, copyOnly: egressSliceReason + ": a slice no host is known for is closed, under its copy's lock (spec §6.5)"},
	// Binary jit's egress gate (#405 decision 5): restartGate keys its
	// owner registration by the instance ID of the slice reach hands it.
	"instancectl.sliceInstanceID": {classes: classConstruct, copyOnly: "one physical slice, a copy's or a worker's, as reach hands it to restartGate (from assert's HostSlices or the sweep's walk): CopySliceOf maps a worker's slice to its copy's, so either names the copy's one instance ID, the key every owner registration of that copy uses (spec §6.5, one identity per copy)"},

	// A capped worker's start (task 2). The start builds the slice and
	// hands it to rootfsView and rootfsPlaced, which are consumers
	// (sliceConsumers): rootfsView shows no class and has no entry, and
	// rootfsPlaced only joins its caller's slice under the parent.
	"instancectl.Server.startRootfs":                {classes: classConstruct, copyOnly: workerReason},
	"instancectl.Server.startRootfsCmd":             {classes: classConstruct, copyOnly: "one-shot units stay in the copy's slice (spec §6.3)"},
	"instancectl.Server.rootfsPlaced":               {classes: classParent, parent: parentProperty},
	"instancectl.CappedWorkerDropIn":                {classes: classConstruct, copyOnly: workerReason + ": the drop-in's one Slice= line"},
	"instancectl.Server.prepareWorkerSlice":         {classes: classConstruct, copyOnly: workerReason + ": the slice being made ready"},
	"instancectl.Server.applyWorkerSliceProperties": {classes: classConstruct, copyOnly: workerReason + ": the size is that worker slice's alone"},
	"instancectl.Server.workerSlicePopulated":       {classes: classConstruct | classParent, copyOnly: workerReason + ": the stray check of the slice about to be written", parent: parentProperty},
	"instancectl.EgressAsserter.AssertWorkerStart":  {classes: classConstruct, copyOnly: workerReason + ": it names the slice about to be started in and hands it to assertCopyLocked, which asserts it with every slice of the copy"},
	"instancectl.EgressAsserter.LockCopy":           {classes: classConstruct, copyOnly: "one copy: its lock is keyed by the copy's slice and serialises every slice of the copy (spec §6.5)"},

	// Termination proofs, the leftover sweeps and teardown (task 5). Each
	// proof of a unit is given the copy's slice and, for a worker unit,
	// its group in its own slice too (workerUnitGroups), whatever the
	// setting says: rootfsUnitProven, the consumer, reads both. The
	// wrappers are the spec's set only (C1), so these are construct with
	// a reason, not construct with a wrapper. Teardown acts on the one
	// worker slice of the unit just proven gone.
	"instancectl.Server.removeRootfsUnitFiles":     {classes: classConstruct, copyOnly: proofReason},
	"instancectl.Server.removeRootfsUnitFilesOnce": {classes: classConstruct, copyOnly: proofReason},
	"instancectl.Server.handleSweep":               {classes: classConstruct, copyOnly: proofReason + "; the sweep takes each unit systemd lists, a worker in either slice among them"},
	"instancectl.Server.sweepGenLeftover":          {classes: classConstruct, copyOnly: proofReason + "; the copy's slice comes from the unit's name, which a drop-in could only repeat or replace with the worker's own (C23)"},
	"instancectl.Server.workerSliceResidue":        {classes: classConstruct | classParent, copyOnly: workerReason + ": what that worker's own slice left behind (spec §6.6)", parent: parentProperty},
	"instancectl.Server.revertWorkerSliceLocked":   {classes: classConstruct, copyOnly: workerReason + ": the proven-empty slice of the worker whose unit the caller holds (spec §6.6)"},

	// Host-empty proofs and the agent's unit events (task 6). HA release,
	// replica retirement and pool withdrawal (hostSlicesEvents), the
	// claim-stop witness and the moves count (hostSliceCgroups) and the
	// claim unit's idle proof (HostSlices) build no slice name: each calls
	// a wrapper alone and has no entry. The rest build one. Stop names
	// its unit's group in the copy's slice and lists every worker slice;
	// hostSliceCgroups builds the copy's directory and lists the rest.
	// unitEvents is a proof of one unit and reads both of a worker's
	// paths itself, from the unit's decoded ID (C3); a worker's handle
	// records the slice root reported, the copy's or that worker's own.
	"instancectl.ClaimUnits.Stop":      {classes: classConstruct | classWrapper},
	"host.hostSliceCgroups":            {classes: classConstruct | classWrapper},
	"activator.ExecBackend.unitEvents": {classes: classConstruct | classParent, copyOnly: proofReason + ": the agent's proof, with the canonical worker-slice path built by WorkerSliceNameOf from the unit's decoded ID, whatever slice a handle recorded (C3)", parent: parentProperty},
	"activator.workerProcSlice":        {classes: classConstruct, copyOnly: workerReason + ": the slice a worker's handle records, validated to be one of those two; no proof reads it (C3)"},

	// Size read-back, status and metrics (task 9). The read-back lists
	// every slice of the copy through HostSlices and the status cell's
	// worker half through hostSliceCgroups: each calls a wrapper alone and
	// has no entry. Web's own cell reads the copy's slice, and the metrics
	// read each host's worker slices from one walk of every child.
	"host.readSizeInForce":    {classes: classConstruct, copyOnly: webReason + ": web's size, its run or generation unit in the copy's slice; each worker slice is read beside it by workerSizes, through hostSliceCgroups (spec §6.7)"},
	"host.nestedUnitReadings": {classes: classConstruct, copyOnly: "the copy's slice by name, and each of its worker slices from one listing of every child of the parent (nestedWorkerSlices, ParseWorkerSliceName), so a worker's use is its host's (spec §6.5)"},
}
