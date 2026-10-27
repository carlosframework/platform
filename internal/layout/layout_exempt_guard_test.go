package layout

// The layout machinery's runtime invariant (task 5, round 3, Paul's ruling
// under stopping rule 2): the layout machinery never applies to a row with
// a runtime. One predicate, activator.LayoutExempt, asked first: before a
// journal is parsed and before a fence is honoured. This guard holds every
// reader to it, in the style of the activator's Plan 3 invariant guards: a
// structural check over the package's own source, with fixtures that prove
// it fails on each kind of violation.
//
// Its tables only grow. A function that comes to read a journal or hold a
// fence is added to layoutGuarded (it asks the predicate first) or to
// layoutInternal (every call of it is reached from a guarded function,
// after the predicate); the completeness check fails until it is.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// layoutPrimitiveFuncs are the package functions that read, write or act
// on a journal, or move a host's files.
var layoutPrimitiveFuncs = map[string]bool{
	"ReadJournal": true, "JournalPresent": true, "ReplaceJournal": true, "UpdatePhase": true,
	"WriteJournal": true, "RemoveJournal": true, "Validate": true, "applyJournal": true, "EnsureDirs": true,
}

// layoutPrimitiveMethods are the pass's methods that honour, keep or lift
// a fence, classify through a journal, or move a host.
var layoutPrimitiveMethods = map[string]bool{
	"quiesce": true, "keep": true, "keptFence": true, "release": true, "releaseHeld": true,
	"migrateHost": true, "commit": true, "commitWritten": true, "complete": true, "moveFiles": true,
	"Classify": true, "layoutInputs": true,
}

// layoutGuarded are the entry points that have a row: each asks the
// predicate (activator.LayoutExempt, or the pass's exempt) before its first
// primitive.
var layoutGuarded = []string{"exempt", "convergeHost", "restoreHold", "recheck", "shift", "recoverHost", "Held"}

// layoutInternal are the primitives' helpers that have no row: every call
// of each is inside a guarded function, after its predicate, or inside
// another internal helper.
var layoutInternal = []string{"migrateHost", "releaseHeld", "quiesce", "keep", "keptFence", "release", "commit", "commitWritten", "complete", "moveFiles"}

// layoutSeams hand a journal seam to activator.Classify, which asks the
// predicate itself (checked by activatorFenceViolations): each may call
// only the primitives listed for it.
var layoutSeams = map[string][]string{
	"Classify":     {"layoutInputs", "activator.Classify"},
	"layoutInputs": {"JournalPresent"},
}

// layoutLibraryFiles are the journal's own file operations, the primitives
// themselves.
var layoutLibraryFiles = []string{"journal.go", "journal_linux.go", "journal_other.go"}

type guardConfig struct {
	guarded, internal []string
	seams             map[string][]string
	library           []string
}

func layoutConfig() guardConfig {
	return guardConfig{guarded: layoutGuarded, internal: layoutInternal, seams: layoutSeams, library: layoutLibraryFiles}
}

// isPassType reports whether expr is the type Pass or *Pass.
func isPassType(expr ast.Expr) bool {
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	id, ok := expr.(*ast.Ident)
	return ok && id.Name == "Pass"
}

// isPassValue reports whether expr builds a Pass: Pass{...} or &Pass{...}.
func isPassValue(expr ast.Expr) bool {
	if u, ok := expr.(*ast.UnaryExpr); ok && u.Op == token.AND {
		expr = u.X
	}
	cl, ok := expr.(*ast.CompositeLit)
	return ok && cl.Type != nil && isPassType(cl.Type)
}

// passIdents are the names fd binds to a Pass or *Pass, whatever they are
// called: its receiver, its parameters, and its locals declared with the
// type (var q *Pass) or from a Pass literal (q := &Pass{...}). A method
// call on any of them is a Pass method call.
func passIdents(fd *ast.FuncDecl) map[string]bool {
	out := map[string]bool{}
	fields := func(fl *ast.FieldList) {
		if fl == nil {
			return
		}
		for _, f := range fl.List {
			if isPassType(f.Type) {
				for _, n := range f.Names {
					out[n.Name] = true
				}
			}
		}
	}
	fields(fd.Recv)
	fields(fd.Type.Params)
	if fd.Body == nil {
		return out
	}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ValueSpec:
			typed := n.Type != nil && isPassType(n.Type)
			for i, name := range n.Names {
				if typed || (i < len(n.Values) && isPassValue(n.Values[i])) {
					out[name.Name] = true
				}
			}
		case *ast.AssignStmt:
			for i, lhs := range n.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && i < len(n.Rhs) && isPassValue(n.Rhs[i]) {
					out[id.Name] = true
				}
			}
		case *ast.FuncLit:
			fields(n.Type.Params)
		}
		return true
	})
	return out
}

// passMethod is the Pass method c calls on one of passes, or "".
func passMethod(c *ast.CallExpr, passes map[string]bool) string {
	if sel, ok := c.Fun.(*ast.SelectorExpr); ok {
		if x, ok := sel.X.(*ast.Ident); ok && passes[x.Name] {
			return sel.Sel.Name
		}
	}
	return ""
}

// primitiveName names call c if it is a primitive, else "". passes are
// the names bound to a Pass in the enclosing function (passIdents).
func primitiveName(c *ast.CallExpr, passes map[string]bool) string {
	if m := passMethod(c, passes); layoutPrimitiveMethods[m] {
		return m
	}
	switch fn := c.Fun.(type) {
	case *ast.Ident:
		if layoutPrimitiveFuncs[fn.Name] {
			return fn.Name
		}
	case *ast.SelectorExpr:
		if x, ok := fn.X.(*ast.Ident); ok {
			if x.Name == "activator" && fn.Sel.Name == "Classify" {
				return "activator.Classify"
			}
		}
		if inner, ok := fn.X.(*ast.SelectorExpr); ok && inner.Sel.Name == "Fence" {
			return "Fence." + fn.Sel.Name
		}
	}
	return ""
}

// isPredicate reports whether c asks the invariant's predicate:
// activator.LayoutExempt, or the exempt method of a Pass.
func isPredicate(c *ast.CallExpr, passes map[string]bool) bool {
	if passMethod(c, passes) == "exempt" {
		return true
	}
	sel, ok := c.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && x.Name == "activator" && sel.Sel.Name == "LayoutExempt"
}

// calleeName is the package function or Pass method c calls, or "".
func calleeName(c *ast.CallExpr, passes map[string]bool) string {
	if id, ok := c.Fun.(*ast.Ident); ok {
		return id.Name
	}
	return passMethod(c, passes)
}

type funcFacts struct {
	file       string
	predicate  token.Pos   // first predicate call, NoPos if none
	primitives []token.Pos // every primitive call, in order
	primNames  []string
	calls      map[string][]token.Pos // callee -> call positions
}

func collectFacts(files map[string]*ast.File) map[string]*funcFacts {
	out := map[string]*funcFacts{}
	for name, f := range files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			ff := &funcFacts{file: name, calls: map[string][]token.Pos{}}
			passes := passIdents(fd)
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				c, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if isPredicate(c, passes) && ff.predicate == token.NoPos {
					ff.predicate = c.Pos()
				}
				if pn := primitiveName(c, passes); pn != "" {
					ff.primitives = append(ff.primitives, c.Pos())
					ff.primNames = append(ff.primNames, pn)
				}
				if cn := calleeName(c, passes); cn != "" {
					ff.calls[cn] = append(ff.calls[cn], c.Pos())
				}
				return true
			})
			out[fd.Name.Name] = ff
		}
	}
	return out
}

// layoutGuardViolations checks files (name -> parsed file) against cfg.
func layoutGuardViolations(files map[string]*ast.File, cfg guardConfig) []string {
	facts := collectFacts(files)
	var out []string
	in := func(list []string, s string) bool {
		for _, x := range list {
			if x == s {
				return true
			}
		}
		return false
	}
	// Each guarded function asks the predicate before its first primitive.
	for _, g := range cfg.guarded {
		ff, ok := facts[g]
		if !ok {
			out = append(out, g+": guarded entry point not found")
			continue
		}
		if ff.predicate == token.NoPos {
			out = append(out, g+": never asks activator.LayoutExempt (or the pass's exempt)")
			continue
		}
		for i, pos := range ff.primitives {
			if pos < ff.predicate {
				out = append(out, g+": calls "+ff.primNames[i]+" before it asks the predicate")
			}
		}
	}
	// Every call of an internal helper is inside a guarded function after
	// its predicate, or inside another internal helper.
	for _, h := range cfg.internal {
		if _, ok := facts[h]; !ok {
			out = append(out, h+": internal helper not found")
			continue
		}
		for caller, ff := range facts {
			for _, pos := range ff.calls[h] {
				switch {
				case in(cfg.internal, caller):
				case in(cfg.guarded, caller) && ff.predicate != token.NoPos && pos > ff.predicate:
				case in(cfg.guarded, caller):
					out = append(out, caller+": calls "+h+" before it asks the predicate")
				default:
					out = append(out, caller+": calls the internal helper "+h+" without asking the predicate")
				}
			}
		}
	}
	// Seams call only their listed primitives.
	for s, allowed := range cfg.seams {
		ff, ok := facts[s]
		if !ok {
			out = append(out, s+": seam not found")
			continue
		}
		for _, pn := range ff.primNames {
			if !in(allowed, pn) {
				out = append(out, s+": seam calls "+pn)
			}
		}
	}
	// Completeness: every function that calls a primitive is classified.
	for name, ff := range facts {
		if len(ff.primitives) == 0 || in(cfg.guarded, name) || in(cfg.internal, name) || in(cfg.library, ff.file) {
			continue
		}
		if _, seam := cfg.seams[name]; seam {
			continue
		}
		out = append(out, name+": calls "+strings.Join(ff.primNames, ", ")+" and is in no table (guard it, or list it internal)")
	}
	sort.Strings(out)
	return out
}

// activatorFenceViolations checks the activator's layout fence path: every
// function that calls a LayoutInputs Journal seam, or returns LayoutFenced,
// asks LayoutExempt first. found counts the functions it checked.
func activatorFenceViolations(files map[string]*ast.File) (out []string, found int) {
	for _, f := range files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			pred := token.NoPos
			var reads []token.Pos
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CallExpr:
					if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "LayoutExempt" && pred == token.NoPos {
						pred = n.Pos()
					}
					if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Journal" {
						reads = append(reads, n.Pos())
					}
				case *ast.ReturnStmt:
					for _, r := range n.Results {
						if id, ok := r.(*ast.Ident); ok && id.Name == "LayoutFenced" {
							reads = append(reads, n.Pos())
						}
					}
				}
				return true
			})
			if len(reads) == 0 {
				continue
			}
			found++
			for _, pos := range reads {
				if pred == token.NoPos || pos < pred {
					out = append(out, fd.Name.Name+": reads a layout journal or answers LayoutFenced before it asks LayoutExempt")
					break
				}
			}
		}
	}
	sort.Strings(out)
	return out, found
}

func parseDir(t *testing.T, dir string) map[string]*ast.File {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	out := map[string]*ast.File{}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		out[filepath.Base(path)] = f
	}
	return out
}

func parseSources(t *testing.T, srcs map[string]string) map[string]*ast.File {
	t.Helper()
	fset := token.NewFileSet()
	out := map[string]*ast.File{}
	for name, src := range srcs {
		f, err := parser.ParseFile(fset, name, "package layout\n"+src, 0)
		if err != nil {
			t.Fatal(err)
		}
		out[name] = f
	}
	return out
}

// TestLayoutMachineryAsksLayoutExemptFirst is the guard over the real
// source of internal/layout and the activator's layout fence path.
func TestLayoutMachineryAsksLayoutExemptFirst(t *testing.T) {
	if v := layoutGuardViolations(parseDir(t, "."), layoutConfig()); len(v) != 0 {
		t.Errorf("internal/layout:\n  %s", strings.Join(v, "\n  "))
	}
	v, found := activatorFenceViolations(parseDir(t, filepath.Join("..", "activator")))
	if found == 0 {
		t.Error("internal/activator: no layout fence path found (Classify reads the journal seam); the guard reads nothing")
	}
	if len(v) != 0 {
		t.Errorf("internal/activator:\n  %s", strings.Join(v, "\n  "))
	}
}

// TestLayoutExemptGuardCatchesEachViolation proves the guard fails on each
// kind of violation, on fixtures, and passes a compliant one.
func TestLayoutExemptGuardCatchesEachViolation(t *testing.T) {
	cfg := guardConfig{guarded: []string{"entry"}, internal: []string{"quiesce"}, seams: map[string][]string{}, library: []string{"journal.go"}}
	compliant := map[string]string{
		"pass.go": `
func (p *Pass) entry(rt Route) {
	if p.exempt(rt) { return }
	ReadJournal("d", rt.Host)
	p.quiesce()
}
func (p *Pass) quiesce() { p.Fence.LiftFence("h", 1) }
func (p *Pass) other() { p.entry(Route{}) }`,
		"journal.go": `func ReplaceJournal() { ReadJournal("d", "h") }`,
	}
	if v := layoutGuardViolations(parseSources(t, compliant), cfg); len(v) != 0 {
		t.Fatalf("compliant fixture: %v", v)
	}
	for name, c := range map[string]struct {
		src  string
		want string
	}{
		"primitive before the predicate": {`
func (p *Pass) entry(rt Route) {
	ReadJournal("d", rt.Host)
	if p.exempt(rt) { return }
}
func (p *Pass) quiesce() {}`, "entry: calls ReadJournal before it asks the predicate"},
		"fence before the predicate": {`
func (p *Pass) entry(rt Route) {
	p.Fence.FenceAndStopIfUnfenced(nil, rt.Host, 1)
	if activator.LayoutExempt(rt) { return }
}
func (p *Pass) quiesce() {}`, "entry: calls Fence.FenceAndStopIfUnfenced before it asks the predicate"},
		"no predicate": {`
func (p *Pass) entry(rt Route) { JournalPresent("d", rt.Host) }
func (p *Pass) quiesce() {}`, "entry: never asks activator.LayoutExempt (or the pass's exempt)"},
		"unclassified reader": {`
func (p *Pass) entry(rt Route) { if p.exempt(rt) { return } }
func (p *Pass) quiesce() {}
func (p *Pass) sneak(host string) { ReadJournal("d", host) }`, "sneak: calls ReadJournal and is in no table (guard it, or list it internal)"},
		"internal helper from an unguarded function": {`
func (p *Pass) entry(rt Route) { if p.exempt(rt) { return } }
func (p *Pass) quiesce() { p.Fence.LiftFence("h", 1) }
func (p *Pass) sneak(host string) { p.quiesce() }`, "sneak: calls the internal helper quiesce without asking the predicate"},
		"internal helper through another receiver name": {`
func (p *Pass) entry(rt Route) { if p.exempt(rt) { return } }
func (p *Pass) quiesce() { p.Fence.LiftFence("h", 1) }
func (q *Pass) sneak(host string) { q.quiesce() }`, "sneak: calls the internal helper quiesce without asking the predicate"},
		"primitive through a local Pass": {`
func (p *Pass) entry(rt Route) { if p.exempt(rt) { return } }
func (p *Pass) quiesce() {}
func sneak(host string) {
	other := &Pass{}
	other.keptFence(host)
}`, "sneak: calls keptFence and is in no table (guard it, or list it internal)"},
		"predicate under another receiver name, primitive first": {`
func (q *Pass) entry(rt Route) {
	q.keep("h", 1)
	if q.exempt(rt) { return }
}
func (p *Pass) quiesce() {}`, "entry: calls keep before it asks the predicate"},
		"internal helper before the predicate": {`
func (p *Pass) entry(rt Route) {
	p.quiesce()
	if p.exempt(rt) { return }
}
func (p *Pass) quiesce() { p.Fence.LiftFence("h", 1) }`, "entry: calls quiesce before it asks the predicate"},
	} {
		v := layoutGuardViolations(parseSources(t, map[string]string{"pass.go": c.src}), cfg)
		ok := false
		for _, s := range v {
			ok = ok || s == c.want
		}
		if !ok {
			t.Errorf("%s: violations %v, want %q among them", name, v, c.want)
		}
	}

	act := func(src string) []string {
		v, _ := activatorFenceViolations(parseSources(t, map[string]string{"layout.go": src}))
		return v
	}
	if v := act(`func Classify(rt Route, in LayoutInputs) (Layout, string) {
	if !LayoutExempt(rt) && in.Journal != nil && in.Journal(rt.Host) { return LayoutFenced, "" }
	return LayoutFlat, ""
}`); len(v) != 0 {
		t.Errorf("compliant activator fixture: %v", v)
	}
	if v := act(`func Classify(rt Route, in LayoutInputs) (Layout, string) {
	if in.Journal != nil && in.Journal(rt.Host) { return LayoutFenced, "" }
	return LayoutFlat, ""
}`); len(v) == 0 {
		t.Error("an activator journal read with no LayoutExempt passed")
	}
	if v := act(`func held(rt Route) Layout { return LayoutFenced }`); len(v) == 0 {
		t.Error("an activator LayoutFenced answer with no LayoutExempt passed")
	}
}
