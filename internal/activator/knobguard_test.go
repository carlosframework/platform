package activator

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// untrackedStarterExemptions are the functions whose goroutine starts the
// guard accepts, with the reason. Each runs no code of this package on the
// goroutine it starts, or is the join's own machinery.
var untrackedStarterExemptions = map[string]string{
	"goTracked":       "the helper itself",
	"afterTracked":    "the helper itself",
	"trySetKnob":      "runs setKnob, no production code, and waits for the goroutine before it returns",
	"endLeaseWatches": "the join's own wait on Service.leaseWork; reads no setting",
	"newOwnedRep":     "its timer only marks a fake lease lost; the watch that reacts is production's, which endLeaseWatches ends",
	"newOwnedLease":   "its timer only marks a fake lease lost; the watch that reacts is production's, which endLeaseWatches ends",
	"admitHeld":       "its bound timer only cancels a context, and is stopped once the admission returns",
	"serveAfter":      "serves a fixed status on a socket; runs no code of this package",
	"serveOn":         "serves a fixed body on a socket; runs no code of this package",
	"serveOK":         "serves a fixed status on a socket; runs no code of this package",
}

// TestKnobTestsStartNoUntrackedGoroutine keeps setKnob's join complete. A
// goroutine a test starts can read a setting in production code it calls,
// and only goTracked orders its reads before the restore (#1249). So test
// code a test that changes a setting can reach starts goroutines with
// goTracked, and timers with afterTracked: no go statement, and no
// reference at all, called or used as a value, to time.AfterFunc,
// context.AfterFunc (under any import name) or a Go method (sync.WaitGroup,
// errgroup). Methods of test types are checked too, whoever reaches them:
// production calls them, from any test.
func TestKnobTestsStartNoUntrackedGoroutine(t *testing.T) {
	paths, err := filepath.Glob("*_test.go")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no test files: %v", err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, p := range paths {
		f, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		if f.Name.Name == "activator" {
			files = append(files, f)
		}
	}
	var bad []string
	used := map[string]bool{}
	for _, s := range untrackedStarters(fset, files) {
		if _, ok := untrackedStarterExemptions[s.fn]; ok {
			used[s.fn] = true
			continue
		}
		bad = append(bad, s.String())
	}
	if len(bad) > 0 {
		t.Errorf("test code a test that changes a setting can reach starts a goroutine without goTracked, "+
			"so the test's restore is not ordered after its reads (#1249). Use goTracked(func() { ... }):\n%s",
			strings.Join(bad, "\n"))
	}
	for fn := range untrackedStarterExemptions {
		if !used[fn] {
			t.Errorf("untrackedStarterExemptions names %s, which starts no untracked goroutine: remove it", fn)
		}
	}
}

// The guard finds a goroutine started directly by a test that changes a
// setting, one started by a helper it calls, one a test reaches through a
// rig that changes the setting, and one in a test type's method. It finds
// a starter used as a value as well as one called: time.AfterFunc held in
// a local or a package-level variable, a WaitGroup's Go as a method value,
// time under another import name or dot-imported, and context.AfterFunc.
// It passes goTracked, a test that changes no setting, and an AfterFunc
// that is not time's or context's.
func TestKnobGoroutineGuardFindsUntrackedStarts(t *testing.T) {
	srcs := map[string]string{
		"guard_test.go": `package activator

import (
	"context"
	"sync"
	"time"
)

func rig(t *testing.T) { setKnob(t, &wakeWaitBound, 1) }
func helper() { go work() }
func TestDirect(t *testing.T) { setKnob(t, &wakeWaitBound, 1); go func() {}() }
func TestViaRig(t *testing.T) { rig(t); helper() }
func TestTracked(t *testing.T) { rig(t); goTracked(func() {}) }
func TestTimer(t *testing.T) { rig(t); time.AfterFunc(d, func() {}) }
func TestGroup(t *testing.T) { rig(t); var wg sync.WaitGroup; wg.Go(func() {}) }
func TestNoSetting(t *testing.T) { go func() {}() }
func (f *fake) Start() { go f.run() }
func TestTimerValue(t *testing.T) { rig(t); start := time.AfterFunc; start(d, func() {}) }
var startLater = time.AfterFunc
func TestPackageVar(t *testing.T) { rig(t); startLater(d, func() {}) }
func TestGroupValue(t *testing.T) { rig(t); var wg sync.WaitGroup; g := wg.Go; g(func() {}) }
func TestContextAfterFunc(t *testing.T) { rig(t); context.AfterFunc(ctx, func() {}) }
func TestOtherAfterFunc(t *testing.T) { rig(t); clock.AfterFunc(d, func() {}) }
`,
		"guard_alias_test.go": `package activator

import tm "time"

func TestAliasedTime(t *testing.T) { rig(t); tm.AfterFunc(d, func() {}) }
`,
		"guard_dot_test.go": `package activator

import . "time"

func TestDotTime(t *testing.T) { rig(t); AfterFunc(d, func() {}) }
`,
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for name, src := range srcs {
		f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	var got []string
	for _, s := range untrackedStarters(fset, files) {
		got = append(got, s.fn+": "+s.kind)
	}
	slices.Sort(got)
	want := []string{
		"Start: go statement",
		"TestAliasedTime: time.AfterFunc",
		"TestContextAfterFunc: context.AfterFunc",
		"TestDirect: go statement",
		"TestDotTime: time.AfterFunc",
		"TestGroup: Go method",
		"TestGroupValue: Go method",
		"TestTimer: time.AfterFunc",
		"TestTimerValue: time.AfterFunc",
		"helper: go statement",
		"startLater: time.AfterFunc",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the guard found:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// afterFuncPackages are the standard packages whose AfterFunc runs a
// callback on a goroutine of its own.
var afterFuncPackages = map[string]bool{"time": true, "context": true}

// fileImports is how one file names its imports.
type fileImports struct {
	// byName maps the name the file uses for an import to its path.
	byName map[string]string
	// dotAfterFunc is the path of a dot-imported afterFuncPackages
	// package, whose AfterFunc the file names bare, or "".
	dotAfterFunc string
}

func importsOf(f *ast.File) fileImports {
	imports := fileImports{byName: map[string]string{}}
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		name := pathpkg.Base(path)
		if imp.Name != nil {
			name = imp.Name.Name
		}
		switch {
		case name == "." && afterFuncPackages[path]:
			imports.dotAfterFunc = path
		case name != "." && name != "_":
			imports.byName[name] = path
		}
	}
	return imports
}

// goroutineStart is a goroutine start the guard found.
type goroutineStart struct {
	fn, kind string
	pos      token.Position
}

func (s goroutineStart) String() string {
	return fmt.Sprintf("%s:%d: %s in %s", s.pos.Filename, s.pos.Line, s.kind, s.fn)
}

// guardFunc is a function or method of the test files, or a package-level
// variable's initialiser, as the guard sees it.
type guardFunc struct {
	name   string
	method bool
	// refs are the names it mentions: calls, function values, selectors.
	refs   map[string]bool
	starts []goroutineStart
}

// untrackedStarters returns the goroutine starts in the test code that a
// test that changes a setting can reach, and in every method. Reach is by
// name: a function reaches every function or method named by an identifier
// in its body, so a function value, an interface call or a shared method
// name counts. That over-counts, which only makes the guard stricter.
func untrackedStarters(fset *token.FileSet, files []*ast.File) []goroutineStart {
	byName := map[string][]*guardFunc{}
	var all []*guardFunc
	add := func(name string, method bool, body ast.Node, imports fileImports) {
		g := &guardFunc{name: name, method: method, refs: map[string]bool{}}
		seen := map[token.Pos]bool{}
		start := func(n ast.Node, kind string) {
			if !seen[n.Pos()] {
				seen[n.Pos()] = true
				g.starts = append(g.starts, goroutineStart{fn: name, kind: kind, pos: fset.Position(n.Pos())})
			}
		}
		ast.Inspect(body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.Ident:
				g.refs[n.Name] = true
				if path := imports.dotAfterFunc; path != "" && n.Name == "AfterFunc" {
					start(n, path+".AfterFunc")
				}
			case *ast.GoStmt:
				start(n, "go statement")
			case *ast.SelectorExpr:
				// A reference, called or not: a function value, a
				// package-level variable's initialiser or an argument
				// starts the goroutine wherever it is called.
				if x, ok := n.X.(*ast.Ident); ok && n.Sel.Name == "AfterFunc" && afterFuncPackages[imports.byName[x.Name]] {
					start(n, imports.byName[x.Name]+".AfterFunc")
				} else if n.Sel.Name == "Go" {
					start(n, "Go method")
				}
			}
			return true
		})
		byName[name] = append(byName[name], g)
		all = append(all, g)
	}
	for _, f := range files {
		imports := importsOf(f)
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Body != nil {
					add(d.Name.Name, d.Recv != nil, d.Body, imports)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					if vs, ok := spec.(*ast.ValueSpec); ok {
						for _, v := range vs.Values {
							for _, n := range vs.Names {
								add(n.Name, false, v, imports)
							}
						}
					}
				}
			}
		}
	}
	// changes holds the functions that change a setting: they mention
	// setKnob, or a function that does.
	changes := map[*guardFunc]bool{}
	for grew := true; grew; {
		grew = false
		for _, g := range all {
			if changes[g] {
				continue
			}
			for ref := range g.refs {
				if ref == "setKnob" || slices.ContainsFunc(byName[ref], func(h *guardFunc) bool { return changes[h] }) {
					changes[g], grew = true, true
					break
				}
			}
		}
	}
	// reached holds what those functions reach, and every method.
	reached := map[*guardFunc]bool{}
	var queue []*guardFunc
	for _, g := range all {
		if changes[g] || g.method {
			reached[g] = true
			queue = append(queue, g)
		}
	}
	for len(queue) > 0 {
		g := queue[0]
		queue = queue[1:]
		for ref := range g.refs {
			for _, h := range byName[ref] {
				if !reached[h] {
					reached[h] = true
					queue = append(queue, h)
				}
			}
		}
	}
	var starts []goroutineStart
	for _, g := range all {
		if reached[g] {
			starts = append(starts, g.starts...)
		}
	}
	slices.SortFunc(starts, func(a, b goroutineStart) int {
		if c := strings.Compare(a.pos.Filename, b.pos.Filename); c != 0 {
			return c
		}
		return a.pos.Line - b.pos.Line
	})
	return starts
}
