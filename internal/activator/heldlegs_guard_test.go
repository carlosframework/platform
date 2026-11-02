package activator

// Edge-held streams spec §3.2 (plan Task 2): a held leg is registered only
// on the current generation of an awake entry (heldAdmissibleLocked), so a
// process a leg is connected to can only be told to stop after one of
// these transitions, and each cancels the legs first, under a.mu:
//
//   - the entry leaves actAwake: only beginStopLocked assigns actStopping,
//     and its first statement cancels every leg;
//   - the entry's current process changes: only installProcLocked assigns
//     actEntry.proc, and it cancels the outgoing generation's legs before
//     the assignment;
//   - the entry is removed: every delete(a.entries, …) is immediately
//     preceded, in the same block, by cancelHeldLegsLocked(…, 0);
//   - a claim start's producer cleanup stops its process directly: the
//     goroutine bindProducer starts runs its beforeStop before the first
//     Stop, and the package's only binding (bindClaimProducer) passes the
//     pre-stop that cancels the entry's legs (refuseHeldLegsOn).
//
// Cancellation counts only as a synchronous statement in an approved
// shape: never deferred, started as a goroutine, wrapped in a function
// literal, or under a condition other than the approved one. Aliases are
// refused: actStopping appears only in comparisons, case clauses and
// beginStopLocked's one assignment; actEntry.state is only ever assigned a
// constant; a.entries is used only by key, range, len, a nil check, its
// make, or the guarded delete.
//
// TestHeldLegTransitionSites pins those facts over the package's non-test
// files, by type (go/types through loadVerbGuardPackage), so a wake's,
// a member's or a rootfs worker's proc field is not an entry's, and
// checks that each refused shape (heldGuardFixtures) is refused.
// TestHeldAdmissionTouchesNoActivity pins that the held admission path
// reaches no activity. The swap simulation (TestSwapInvariants, I4 and I5)
// checks the properties themselves.

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"go/types"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

const heldGuardSpec = "edge-held streams spec §3.2"

// heldGuardTargets names the functions the guard's per-function rules
// apply to. The real package uses heldGuardReal; a fixture names its own
// function in the slot it exercises.
type heldGuardTargets struct {
	beginStop, install, bindProducer, bindClaim, refuse string
}

var heldGuardReal = heldGuardTargets{
	beginStop:    "Service.beginStopLocked",
	install:      "Service.installProcLocked",
	bindProducer: "claimProcess.bindProducer",
	bindClaim:    "Service.bindClaimProducer",
	refuse:       "Service.refuseHeldLegsOn",
}

// The approved control-flow shapes, as go/printer renders them with
// whitespace collapsed. Any other shape is not cancellation evidence.
const (
	// installProcLocked's generation-change cancel (Task 1).
	heldShapeInstall = "if e.gen.N != g.N { a.cancelHeldLegsLocked(e, e.gen.N) }"
	// bindClaimProducer's beforeStop argument.
	heldShapeBindClaimArg = "func() { a.refuseHeldLegsOn(e, p) }"
	// refuseHeldLegsOn's cancel of the entries p serves.
	heldShapeRefuse = "for _, x := range []*actEntry{e, a.entries[e.host]} { if x != nil && x.proc == Proc(p) { a.cancelHeldLegsLocked(x, 0) } }"
)

// heldShapePreStop are the statements that run bindProducer's pre-stop.
var heldShapePreStop = []string{"beforeStop()", "if beforeStop != nil { beforeStop() }"}

// heldGuardFunc is one function declaration the guard reads: its name as
// "Recv.Name" (or "Name"), and its body.
type heldGuardFunc struct {
	file string
	name string
	decl *ast.FuncDecl
}

func heldGuardFuncs(fset *token.FileSet, files map[string]*ast.File) []heldGuardFunc {
	var funcs []heldGuardFunc
	for base, f := range files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			name := fd.Name.Name
			if fd.Recv != nil && len(fd.Recv.List) == 1 {
				name = receiverTypeName(fd.Recv.List[0].Type) + "." + name
			}
			funcs = append(funcs, heldGuardFunc{file: base, name: name, decl: fd})
		}
	}
	slices.SortFunc(funcs, func(x, y heldGuardFunc) int { return strings.Compare(x.file+x.name, y.file+y.name) })
	return funcs
}

// heldGuardRender is n as go/printer prints it, whitespace collapsed.
func heldGuardRender(fset *token.FileSet, n ast.Node) string {
	var b bytes.Buffer
	if err := printer.Fprint(&b, fset, n); err != nil {
		return "<unprintable>"
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// heldGuardCalls reports whether call is a call of a method or function
// named name (x.name(…) or name(…)).
func heldGuardCalls(call *ast.CallExpr, name string) bool {
	switch f := call.Fun.(type) {
	case *ast.SelectorExpr:
		return f.Sel.Name == name
	case *ast.Ident:
		return f.Name == name
	}
	return false
}

// heldGuardCancelAll reports whether stmt is exactly the synchronous
// statement x.cancelHeldLegsLocked(…, 0): not deferred, not a goroutine,
// not inside a literal or a branch.
func heldGuardCancelAll(stmt ast.Stmt) bool {
	es, ok := stmt.(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := es.X.(*ast.CallExpr)
	if !ok || !heldGuardCalls(call, "cancelHeldLegsLocked") || len(call.Args) != 2 {
		return false
	}
	lit, ok := call.Args[1].(*ast.BasicLit)
	return ok && lit.Kind == token.INT && lit.Value == "0"
}

// heldGuardContainsCall reports whether n contains a call named name.
func heldGuardContainsCall(n ast.Node, name string) bool {
	found := false
	ast.Inspect(n, func(m ast.Node) bool {
		if c, ok := m.(*ast.CallExpr); ok && heldGuardCalls(c, name) {
			found = true
		}
		return !found
	})
	return found
}

// heldGuardNamed reports whether t (or what it points to) is the package's
// named type name.
func heldGuardNamed(t types.Type, name string) bool {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := t.(*types.Named)
	return ok && n.Obj().Name() == name && n.Obj().Pkg() != nil && n.Obj().Pkg().Name() == "activator"
}

// heldGuardField reports whether se selects field of the package's type.
func heldGuardField(info *types.Info, se *ast.SelectorExpr, typ, field string) bool {
	if se.Sel.Name != field {
		return false
	}
	sel := info.Selections[se]
	return sel != nil && sel.Kind() == types.FieldVal && heldGuardNamed(sel.Recv(), typ)
}

// heldGuardInspect is ast.Inspect with each node's ancestors (innermost
// last).
func heldGuardInspect(root ast.Node, f func(n ast.Node, stack []ast.Node)) {
	var stack []ast.Node
	ast.Inspect(root, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return false
		}
		f(n, stack)
		stack = append(stack, n)
		return true
	})
}

// heldGuardStmtLists is every statement list in body (blocks, case and
// select clauses), so a delete's predecessor is read in its own block.
func heldGuardStmtLists(body ast.Node) [][]ast.Stmt {
	var out [][]ast.Stmt
	ast.Inspect(body, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.BlockStmt:
			out = append(out, v.List)
		case *ast.CaseClause:
			out = append(out, v.Body)
		case *ast.CommClause:
			out = append(out, v.Body)
		}
		return true
	})
	return out
}

// heldGuardIsDelete reports whether call is the builtin delete.
func heldGuardIsDelete(info *types.Info, call *ast.CallExpr) bool {
	id, ok := call.Fun.(*ast.Ident)
	if !ok || id.Name != "delete" {
		return false
	}
	_, builtin := info.Uses[id].(*types.Builtin)
	return builtin
}

// heldGuardIsBuiltin reports whether call is the builtin name.
func heldGuardIsBuiltin(info *types.Info, call *ast.CallExpr, name string) bool {
	id, ok := call.Fun.(*ast.Ident)
	if !ok || id.Name != name {
		return false
	}
	_, builtin := info.Uses[id].(*types.Builtin)
	return builtin
}

// heldGuardReport is the guard's result over a set of functions.
type heldGuardReport struct {
	violations []string
	// controls, so a guard that resolves nothing cannot pass.
	stoppingSites, procSites, deleteSites, otherProcSites int
	otherProcs                                            []string
	beginStopFirst, installCancelsFirst, producerPreStop  bool
	bindClaimSeen, refuseSeen                             bool
}

func heldGuardRun(fset *token.FileSet, info *types.Info, funcs []heldGuardFunc, tg heldGuardTargets, canon map[*types.Const]bool) heldGuardReport {
	var r heldGuardReport
	if len(canon) == 0 {
		r.violations = append(r.violations, "the state type's own constants (actState's const block) were not resolved; see "+heldGuardSpec)
	}
	// isCanon: x is exactly one of the state type's own constants.
	isCanon := func(x ast.Expr) bool {
		id, ok := x.(*ast.Ident)
		if !ok {
			return false
		}
		c, ok := info.Uses[id].(*types.Const)
		return ok && canon[c]
	}
	at := func(fn heldGuardFunc, pos token.Pos, what string) {
		p := fset.Position(pos)
		r.violations = append(r.violations, fmt.Sprintf("%s:%d (%s): %s; see %s", fn.file, p.Line, fn.name, what, heldGuardSpec))
	}
	for _, fn := range funcs {
		body := fn.decl.Body
		topLevel := func(s ast.Stmt) bool { return slices.Contains(body.List, s) }
		heldGuardInspect(body, func(n ast.Node, stack []ast.Node) {
			var parent ast.Node
			if len(stack) > 0 {
				parent = stack[len(stack)-1]
			}
			switch v := n.(type) {
			case *ast.Ident:
				// actStopping: a comparison operand, a case label, or
				// beginStopLocked's one assignment. Any other use (an
				// alias, a helper's argument, a literal) could move an
				// entry to stopping without the cancel.
				c, ok := info.Uses[v].(*types.Const)
				if !ok || !canon[c] || c.Name() != "actStopping" {
					return
				}
				switch p := parent.(type) {
				case *ast.BinaryExpr:
					if p.Op == token.EQL || p.Op == token.NEQ {
						return
					}
				case *ast.CaseClause:
					return
				case *ast.AssignStmt:
					if fn.name == tg.beginStop && topLevel(p) && p.Tok == token.ASSIGN && len(p.Lhs) == 1 && len(p.Rhs) == 1 && p.Rhs[0] == v {
						if se, ok := p.Lhs[0].(*ast.SelectorExpr); ok && heldGuardField(info, se, "actEntry", "state") {
							r.stoppingSites++
							return
						}
					}
				}
				r.stoppingSites++
				at(fn, v.Pos(), "uses actStopping outside a comparison, a case label or beginStopLocked's assignment (an alias or a helper skips the cancel)")
			case *ast.AssignStmt:
				for i, lhs := range v.Lhs {
					se, ok := lhs.(*ast.SelectorExpr)
					if !ok {
						continue
					}
					// actEntry.state takes only a named constant, so a
					// variable cannot carry actStopping in.
					if heldGuardField(info, se, "actEntry", "state") {
						if len(v.Rhs) != len(v.Lhs) {
							at(fn, v.Pos(), "assigns actEntry.state from a multi-value expression")
						} else if !isCanon(v.Rhs[i]) {
							at(fn, v.Pos(), "assigns actEntry.state something other than one of the state type's own constants")
						}
					}
					// The proc field of an actEntry; other types' proc
					// fields (a wake's, a member's, a rootfs worker's) are
					// not an entry's.
					if se.Sel.Name != "proc" || v.Tok == token.DEFINE {
						continue
					}
					sel := info.Selections[se]
					if sel == nil || sel.Kind() != types.FieldVal {
						at(fn, v.Pos(), "assigns a .proc the guard cannot resolve by type")
						continue
					}
					if !heldGuardNamed(sel.Recv(), "actEntry") {
						r.otherProcSites++
						r.otherProcs = append(r.otherProcs, fmt.Sprintf("%s:%d %s (%s)", fn.file, fset.Position(v.Pos()).Line, fn.name, sel.Recv()))
						continue
					}
					r.procSites++
					if fn.name != tg.install {
						at(fn, v.Pos(), "assigns actEntry.proc outside installProcLocked")
						continue
					}
					// installProcLocked: the write is a top-level statement,
					// and an earlier top-level statement is exactly the
					// approved generation-change cancel.
					idx := slices.Index(body.List, ast.Stmt(v))
					ok = false
					for _, s := range body.List[:max(idx, 0)] {
						if heldGuardRender(fset, s) == heldShapeInstall {
							ok = true
						}
					}
					if idx >= 0 && ok {
						r.installCancelsFirst = true
					} else {
						at(fn, v.Pos(), "installProcLocked writes actEntry.proc without the approved cancel ("+heldShapeInstall+") as an earlier top-level statement")
					}
				}
			case *ast.CompositeLit:
				if heldGuardNamed(info.TypeOf(v), "actEntry") {
					for _, elt := range v.Elts {
						kv, ok := elt.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "state" {
							if !isCanon(kv.Value) {
								at(fn, v.Pos(), "builds an actEntry whose state is not one of the state type's own constants")
							}
						}
					}
				}
			case *ast.SelectorExpr:
				// a.entries: by key, range, len, a nil check, its make, or
				// the guarded delete. Any other use (an alias, a helper's
				// argument) can remove an entry without cancelling its legs.
				if !heldGuardField(info, v, "Service", "entries") {
					return
				}
				switch p := parent.(type) {
				case *ast.IndexExpr:
					if p.X == v {
						return
					}
				case *ast.RangeStmt:
					if p.X == v {
						return
					}
				case *ast.BinaryExpr:
					if p.Op == token.EQL || p.Op == token.NEQ {
						other := p.X
						if other == v {
							other = p.Y
						}
						if id, ok := other.(*ast.Ident); ok && id.Name == "nil" {
							return
						}
					}
				case *ast.AssignStmt:
					for i, lhs := range p.Lhs {
						if lhs == v && len(p.Rhs) == len(p.Lhs) {
							if c, ok := p.Rhs[i].(*ast.CallExpr); ok && heldGuardIsBuiltin(info, c, "make") {
								return
							}
						}
					}
				case *ast.CallExpr:
					if heldGuardIsBuiltin(info, p, "len") {
						return
					}
					if heldGuardIsDelete(info, p) && len(p.Args) == 2 && p.Args[0] == v {
						r.deleteSites++
						// The delete is checked below as a statement; one
						// that is not a plain statement has no predecessor.
						if len(stack) < 2 {
							at(fn, p.Pos(), "delete(a.entries, …) is not a plain statement")
							return
						}
						if _, ok := stack[len(stack)-2].(*ast.ExprStmt); !ok {
							at(fn, p.Pos(), "delete(a.entries, …) is not a plain statement (deferred or started as a goroutine)")
						}
						return
					}
				}
				at(fn, v.Pos(), "uses a.entries other than by key, range, len, a nil check, its make or the guarded delete (an alias or a helper can remove an entry without cancelling its legs)")
			}
		})
		// Every delete(a.entries, …) statement is immediately preceded in
		// its own block by the synchronous cancelHeldLegsLocked(…, 0).
		for _, list := range heldGuardStmtLists(body) {
			for i, s := range list {
				es, ok := s.(*ast.ExprStmt)
				if !ok {
					continue
				}
				call, ok := es.X.(*ast.CallExpr)
				if !ok || !heldGuardIsDelete(info, call) || len(call.Args) != 2 {
					continue
				}
				se, ok := call.Args[0].(*ast.SelectorExpr)
				if !ok || !heldGuardField(info, se, "Service", "entries") {
					continue
				}
				if i == 0 || !heldGuardCancelAll(list[i-1]) {
					at(fn, s.Pos(), "delete(a.entries, …) not immediately preceded by a synchronous cancelHeldLegsLocked(…, 0) in the same block")
				}
			}
		}
		// beginStopLocked's first statement cancels every leg.
		if fn.name == tg.beginStop {
			if len(body.List) == 0 || !heldGuardCancelAll(body.List[0]) {
				at(fn, fn.decl.Pos(), "beginStopLocked's first statement is not cancelHeldLegsLocked(e, 0)")
			} else {
				r.beginStopFirst = true
			}
		}
		// The claim producer's cleanup: in bindProducer's goroutine, a
		// top-level statement that runs beforeStop comes before the first
		// top-level statement holding a Stop.
		if fn.name == tg.bindProducer {
			var goLit *ast.FuncLit
			ast.Inspect(body, func(n ast.Node) bool {
				if g, ok := n.(*ast.GoStmt); ok {
					if lit, ok := g.Call.Fun.(*ast.FuncLit); ok {
						goLit = lit
					}
				}
				return goLit == nil
			})
			if goLit == nil {
				at(fn, fn.decl.Pos(), "bindProducer starts no cleanup goroutine the guard can read")
			} else {
				pre, stop := -1, -1
				for i, s := range goLit.Body.List {
					if stop < 0 && heldGuardContainsCall(s, "Stop") {
						stop = i
					}
					if pre < 0 && slices.Contains(heldShapePreStop, heldGuardRender(fset, s)) {
						pre = i
					}
				}
				switch {
				case stop < 0:
					at(fn, goLit.Pos(), "bindProducer's cleanup goroutine has no Stop the guard can find")
				case pre < 0 || pre > stop:
					at(fn, goLit.Body.List[stop].Pos(), "bindProducer's cleanup goroutine reaches Stop with no synchronous beforeStop statement ahead of it")
				default:
					r.producerPreStop = true
				}
			}
		}
		// Every binding of a claim producer goes through bindClaimProducer,
		// whose beforeStop is exactly the refuseHeldLegsOn literal.
		ast.Inspect(body, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok || !heldGuardCalls(c, "bindProducer") {
				return true
			}
			if fn.name != tg.bindClaim {
				at(fn, c.Pos(), "binds a claim producer outside bindClaimProducer (no held-leg pre-stop)")
			} else if len(c.Args) != 2 || heldGuardRender(fset, c.Args[1]) != heldShapeBindClaimArg {
				at(fn, c.Pos(), "bindClaimProducer's beforeStop is not exactly "+heldShapeBindClaimArg)
			} else {
				r.bindClaimSeen = true
			}
			return true
		})
		// refuseHeldLegsOn cancels in the approved loop, as a top-level
		// statement.
		if fn.name == tg.refuse {
			found := false
			for _, s := range body.List {
				if heldGuardRender(fset, s) == heldShapeRefuse {
					found = true
				}
			}
			if found {
				r.refuseSeen = true
			} else {
				at(fn, fn.decl.Pos(), "refuseHeldLegsOn does not cancel in the approved shape ("+heldShapeRefuse+")")
			}
		}
	}
	return r
}

// heldGuardCanonStates is the state type's own constants: those declared
// in the const block that declares actStopping and whose type is actState
// (actWaking, actAwake, actStopping), resolved in info.
func heldGuardCanonStates(info *types.Info, files map[string]*ast.File) map[*types.Const]bool {
	canon := map[*types.Const]bool{}
	for _, f := range files {
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			var block []*types.Const
			hasStopping := false
			for _, spec := range gd.Specs {
				for _, id := range spec.(*ast.ValueSpec).Names {
					c, ok := info.Defs[id].(*types.Const)
					if !ok || !heldGuardNamed(c.Type(), "actState") {
						continue
					}
					block = append(block, c)
					hasStopping = hasStopping || c.Name() == "actStopping"
				}
			}
			if hasStopping {
				for _, c := range block {
					canon[c] = true
				}
			}
		}
	}
	return canon
}

// heldGuardStrayStateConsts refuses every package-level constant of the
// state type outside its own const block: an alias (const x =
// actStopping) could carry an entry to stopping past the guard.
func heldGuardStrayStateConsts(fset *token.FileSet, info *types.Info, files map[string]*ast.File, canon map[*types.Const]bool) []string {
	var out []string
	for base, f := range files {
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, spec := range gd.Specs {
				for _, id := range spec.(*ast.ValueSpec).Names {
					c, ok := info.Defs[id].(*types.Const)
					if ok && heldGuardNamed(c.Type(), "actState") && !canon[c] {
						out = append(out, fmt.Sprintf("%s:%d: declares %s, a constant of the state type outside its own const block; see %s", base, fset.Position(id.Pos()).Line, id.Name, heldGuardSpec))
					}
				}
			}
		}
	}
	slices.Sort(out)
	return out
}

// heldGuardRealFiles is the package's own non-test files, guard fixtures
// left out.
func heldGuardRealFiles(pkg *packages.Package) map[string]*ast.File {
	out := map[string]*ast.File{}
	for base, f := range packageFiles(pkg) {
		if strings.HasPrefix(base, verbGuardFixturePrefix) || strings.HasSuffix(base, "_test.go") {
			continue
		}
		out[base] = f
	}
	return out
}

func TestHeldLegTransitionSites(t *testing.T) {
	pkg, err := loadVerbGuardPackage()
	if err != nil {
		t.Fatal(err)
	}
	realFiles := heldGuardRealFiles(pkg)
	canon := heldGuardCanonStates(pkg.TypesInfo, realFiles)
	r := heldGuardRun(pkg.Fset, pkg.TypesInfo, heldGuardFuncs(pkg.Fset, realFiles), heldGuardReal, canon)
	r.violations = append(r.violations, heldGuardStrayStateConsts(pkg.Fset, pkg.TypesInfo, realFiles, canon)...)
	for _, v := range r.violations {
		t.Error(v)
	}
	if len(canon) != 3 {
		t.Errorf("the state type's own constants resolved to %d, want actWaking, actAwake, actStopping", len(canon))
	}
	// A guard that resolved nothing proves nothing.
	if r.stoppingSites < 1 || !r.beginStopFirst {
		t.Errorf("the guard saw %d actStopping assignments (beginStopLocked first-statement cancel: %v): it resolves nothing", r.stoppingSites, r.beginStopFirst)
	}
	if r.procSites < 1 || !r.installCancelsFirst {
		t.Errorf("the guard saw %d actEntry.proc assignments (installProcLocked cancels first: %v): it resolves nothing", r.procSites, r.installCancelsFirst)
	}
	if r.deleteSites < 4 {
		t.Errorf("the guard saw %d delete(a.entries, …) sites, want at least the 4 known: it resolves nothing", r.deleteSites)
	}
	if !r.producerPreStop || !r.bindClaimSeen || !r.refuseSeen {
		t.Errorf("the guard did not find the claim producer's pre-stop (goroutine %v, binding %v, refuse %v): it resolves nothing", r.producerPreStop, r.bindClaimSeen, r.refuseSeen)
	}
	// Receiver-awareness control: other types' proc fields exist and were
	// told apart from an entry's.
	if r.otherProcSites < 1 {
		t.Errorf("the guard saw no proc assignment of another type (wake, member, rootfs worker): its type check is not exercised")
	}
	slices.Sort(r.otherProcs)
	t.Logf("held-leg transition sites: %d actStopping, %d actEntry.proc, %d delete(a.entries); other types' proc writes left alone: %s",
		r.stoppingSites, r.procSites, r.deleteSites, strings.Join(r.otherProcs, "; "))

	// The refused shapes: each fixture function, read as the target its
	// row names, must be refused with the given text; the clean ones must
	// pass.
	info, files := heldGuardFixturePackage(t, pkg)
	fixCanon := heldGuardCanonStates(info, realFiles)
	// A package-level constant of the state type outside its own const
	// block is refused where it is declared.
	stray := heldGuardStrayStateConsts(pkg.Fset, info, files, fixCanon)
	if !slices.ContainsFunc(stray, func(v string) bool { return strings.Contains(v, "heldFixStoppingConst") }) {
		t.Errorf("the guard did not refuse the package-level alias heldFixStoppingConst; it reported:\n%s", strings.Join(stray, "\n"))
	}
	byName := map[string]heldGuardFunc{}
	for _, fn := range heldGuardFuncs(pkg.Fset, files) {
		byName[fn.name] = fn
	}
	for _, fx := range heldGuardFixtures {
		t.Run(fx.fn, func(t *testing.T) {
			fn, ok := byName[fx.fn]
			if !ok {
				t.Fatalf("fixture function %s not found", fx.fn)
			}
			got := heldGuardRun(pkg.Fset, info, []heldGuardFunc{fn}, fx.tg, fixCanon).violations
			if fx.want == "" {
				if len(got) > 0 {
					t.Fatalf("the guard refused a clean shape:\n%s", strings.Join(got, "\n"))
				}
				return
			}
			if !slices.ContainsFunc(got, func(v string) bool { return strings.Contains(v, fx.want) }) {
				t.Fatalf("the guard did not refuse %s with %q; it reported:\n%s", fx.fn, fx.want, strings.Join(got, "\n"))
			}
		})
	}
}

// heldGuardFixture is one refused (or, with want "", accepted) shape: the
// fixture function, the target slot it is read as, and the text its
// violation must carry.
type heldGuardFixture struct {
	fn   string
	tg   heldGuardTargets
	want string
}

func heldGuardAs(slot, name string) heldGuardTargets {
	tg := heldGuardReal
	switch slot {
	case "install":
		tg.install = name
	case "bindProducer":
		tg.bindProducer = name
	case "bindClaim":
		tg.bindClaim = name
	case "beginStop":
		tg.beginStop = name
	}
	return tg
}

var heldGuardFixtures = []heldGuardFixture{
	// bindProducer's pre-stop: deferred, as a goroutine, in an uncalled
	// literal, under a false branch; and the approved shape.
	{"claimProcess.heldFixPreStopDefer", heldGuardAs("bindProducer", "claimProcess.heldFixPreStopDefer"), "reaches Stop with no synchronous beforeStop"},
	{"claimProcess.heldFixPreStopGo", heldGuardAs("bindProducer", "claimProcess.heldFixPreStopGo"), "reaches Stop with no synchronous beforeStop"},
	{"claimProcess.heldFixPreStopClosure", heldGuardAs("bindProducer", "claimProcess.heldFixPreStopClosure"), "reaches Stop with no synchronous beforeStop"},
	{"claimProcess.heldFixPreStopFalse", heldGuardAs("bindProducer", "claimProcess.heldFixPreStopFalse"), "reaches Stop with no synchronous beforeStop"},
	{"claimProcess.heldFixPreStopClean", heldGuardAs("bindProducer", "claimProcess.heldFixPreStopClean"), ""},
	// bindClaimProducer's argument: the pre-stop started as a goroutine.
	{"Service.heldFixBindGo", heldGuardAs("bindClaim", "Service.heldFixBindGo"), "beforeStop is not exactly"},
	// installProcLocked's cancel: deferred, as a goroutine, in a literal,
	// under a false branch, nested with the write; and the approved shape.
	{"Service.heldFixInstallDefer", heldGuardAs("install", "Service.heldFixInstallDefer"), "without the approved cancel"},
	{"Service.heldFixInstallGo", heldGuardAs("install", "Service.heldFixInstallGo"), "without the approved cancel"},
	{"Service.heldFixInstallClosure", heldGuardAs("install", "Service.heldFixInstallClosure"), "without the approved cancel"},
	{"Service.heldFixInstallFalse", heldGuardAs("install", "Service.heldFixInstallFalse"), "without the approved cancel"},
	{"Service.heldFixInstallNested", heldGuardAs("install", "Service.heldFixInstallNested"), "without the approved cancel"},
	{"Service.heldFixInstallClean", heldGuardAs("install", "Service.heldFixInstallClean"), ""},
	// Entry removal: the cancel deferred, as a goroutine, in a literal,
	// under a false branch; the delete deferred; and the approved shape.
	{"Service.heldFixDeleteDefer", heldGuardReal, "not immediately preceded"},
	{"Service.heldFixDeleteGo", heldGuardReal, "not immediately preceded"},
	{"Service.heldFixDeleteClosure", heldGuardReal, "not immediately preceded"},
	{"Service.heldFixDeleteFalse", heldGuardReal, "not immediately preceded"},
	{"Service.heldFixDeleteDeferred", heldGuardReal, "is not a plain statement"},
	{"Service.heldFixDeleteClean", heldGuardReal, ""},
	// Aliases: actStopping through a local, through a helper's argument,
	// and a non-constant state write (the helper's body); a.entries
	// through a local and through a helper's argument.
	{"Service.heldFixStoppingAlias", heldGuardAs("beginStop", "Service.heldFixStoppingAlias"), "uses actStopping outside"},
	{"Service.heldFixStoppingHelper", heldGuardReal, "uses actStopping outside"},
	{"heldFixSetState", heldGuardReal, "assigns actEntry.state something other than one of the state type's own constants"},
	// A package-level alias of actStopping (refused where it is declared,
	// heldGuardStrayStateConsts) and its use.
	{"Service.heldFixStoppingConstAlias", heldGuardReal, "assigns actEntry.state something other than one of the state type's own constants"},
	// Another constant of the same value, and a conversion.
	{"Service.heldFixStoppingConversion", heldGuardReal, "assigns actEntry.state something other than one of the state type's own constants"},
	{"Service.heldFixEntriesAlias", heldGuardReal, "uses a.entries other than"},
	{"Service.heldFixEntriesHelper", heldGuardReal, "uses a.entries other than"},
}

// heldGuardFixtureSrc is the fixtures' source, type-checked as a file of
// this package beside its real files.
const heldGuardFixtureSrc = `package activator

import "context"

func (p *claimProcess) heldFixPreStopDefer(beforeStop func()) {
	go func() {
		defer beforeStop()
		_ = p.Stop(context.Background())
	}()
}

func (p *claimProcess) heldFixPreStopGo(beforeStop func()) {
	go func() {
		go beforeStop()
		_ = p.Stop(context.Background())
	}()
}

func (p *claimProcess) heldFixPreStopClosure(beforeStop func()) {
	go func() {
		pre := func() { beforeStop() }
		_ = pre
		_ = p.Stop(context.Background())
	}()
}

func (p *claimProcess) heldFixPreStopFalse(beforeStop func()) {
	go func() {
		if false {
			beforeStop()
		}
		_ = p.Stop(context.Background())
	}()
}

func (p *claimProcess) heldFixPreStopClean(beforeStop func()) {
	go func() {
		if beforeStop != nil {
			beforeStop()
		}
		_ = p.Stop(context.Background())
	}()
}

func (a *Service) heldFixBindGo(e *actEntry, p *claimProcess, producer RoleProducer) {
	p.bindProducer(producer, func() { go a.refuseHeldLegsOn(e, p) })
}

func (a *Service) heldFixInstallDefer(e *actEntry, proc Proc, g Gen) {
	defer a.cancelHeldLegsLocked(e, e.gen.N)
	e.proc = proc
}

func (a *Service) heldFixInstallGo(e *actEntry, proc Proc, g Gen) {
	go a.cancelHeldLegsLocked(e, e.gen.N)
	e.proc = proc
}

func (a *Service) heldFixInstallClosure(e *actEntry, proc Proc, g Gen) {
	cancel := func() { a.cancelHeldLegsLocked(e, e.gen.N) }
	_ = cancel
	e.proc = proc
}

func (a *Service) heldFixInstallFalse(e *actEntry, proc Proc, g Gen) {
	if false {
		a.cancelHeldLegsLocked(e, e.gen.N)
	}
	e.proc = proc
}

func (a *Service) heldFixInstallNested(e *actEntry, proc Proc, g Gen) {
	if e.gen.N != g.N {
		a.cancelHeldLegsLocked(e, e.gen.N)
		e.proc = proc
	}
}

func (a *Service) heldFixInstallClean(e *actEntry, proc Proc, g Gen) {
	if e.gen.N != g.N {
		a.cancelHeldLegsLocked(e, e.gen.N)
	}
	e.proc = proc
}

func (a *Service) heldFixDeleteDefer(e *actEntry) {
	defer a.cancelHeldLegsLocked(e, 0)
	delete(a.entries, e.host)
}

func (a *Service) heldFixDeleteGo(e *actEntry) {
	go a.cancelHeldLegsLocked(e, 0)
	delete(a.entries, e.host)
}

func (a *Service) heldFixDeleteClosure(e *actEntry) {
	cancel := func() { a.cancelHeldLegsLocked(e, 0) }
	_ = cancel
	delete(a.entries, e.host)
}

func (a *Service) heldFixDeleteFalse(e *actEntry) {
	if false {
		a.cancelHeldLegsLocked(e, 0)
	}
	delete(a.entries, e.host)
}

func (a *Service) heldFixDeleteDeferred(e *actEntry) {
	a.cancelHeldLegsLocked(e, 0)
	defer delete(a.entries, e.host)
}

func (a *Service) heldFixDeleteClean(e *actEntry) {
	a.cancelHeldLegsLocked(e, 0)
	delete(a.entries, e.host)
}

func (a *Service) heldFixStoppingAlias(e *actEntry) {
	state := actStopping
	e.state = state
}

func (a *Service) heldFixStoppingHelper(e *actEntry) {
	heldFixSetState(e, actStopping)
}

func heldFixSetState(e *actEntry, s actState) {
	e.state = s
}

const heldFixStoppingConst = actStopping

func (a *Service) heldFixStoppingConstAlias(e *actEntry) {
	e.state = heldFixStoppingConst
}

func (a *Service) heldFixStoppingConversion(e *actEntry) {
	e.state = actState(2)
}

func (a *Service) heldFixEntriesAlias(host string) {
	entries := a.entries
	delete(entries, host)
}

func (a *Service) heldFixEntriesHelper(host string) {
	heldFixDrop(a.entries, host)
}

func heldFixDrop(m map[string]*actEntry, host string) {
	delete(m, host)
}
`

// heldGuardFixturePackage type-checks heldGuardFixtureSrc as a file of
// this package beside its real files, so a fixture resolves exactly as
// real code would. It returns the fixture file alone.
func heldGuardFixturePackage(t *testing.T, pkg *packages.Package) (*types.Info, map[string]*ast.File) {
	t.Helper()
	fix, err := parser.ParseFile(pkg.Fset, "heldlegs_guard_fixture.go", heldGuardFixtureSrc, 0)
	if err != nil {
		t.Fatal(err)
	}
	var files []*ast.File
	for _, f := range heldGuardRealFiles(pkg) {
		files = append(files, f)
	}
	files = append(files, fix)
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
	conf := types.Config{Importer: heldGuardImporter(pkg.Imports)}
	if _, err := conf.Check(pkg.PkgPath, pkg.Fset, files, info); err != nil {
		t.Fatalf("type-check the fixtures with the package: %v", err)
	}
	return info, map[string]*ast.File{"heldlegs_guard_fixture.go": fix}
}

// heldGuardImporter resolves the package's imports from what go/packages
// already loaded.
type heldGuardImporter map[string]*packages.Package

func (m heldGuardImporter) Import(path string) (*types.Package, error) {
	if p := m[path]; p != nil && p.Types != nil {
		return p.Types, nil
	}
	return nil, fmt.Errorf("import %q not loaded", path)
}

// heldActivityForbidden are the package's activity functions: a request's
// begin and release (inflight, lastActive), a wake's start and an entry's
// creation, and a worker's activity stamps. The held admission path
// reaches none of them.
var heldActivityForbidden = []string{"begin", "beginRequest", "releaseFunc", "wake", "doWake", "putEntryLocked", "NoteWorkerContact", "NoteWorkerReady"}

// heldActivityRoots are the held admission path's entry points: the held
// admission and predicate, a leg's end, and the admission loop shared with
// sidecar-marked requests (which must not begin either).
var heldActivityRoots = []string{
	"(*github.com/carlosframework/platform/internal/activator.Service).AdmitHeldLeg",
	"(*github.com/carlosframework/platform/internal/activator.Service).HeldAdmissible",
	"(*github.com/carlosframework/platform/internal/activator.Service).heldAdmissibleLocked",
	"(*github.com/carlosframework/platform/internal/activator.Service).admitPassThrough",
	"(*github.com/carlosframework/platform/internal/activator.Service).BeginSidecarRequest",
	"(*github.com/carlosframework/platform/internal/activator.heldLeg).Done",
}

// heldActivityBoundary is not walked into: the stop a dead child or a lost
// lease starts inside the admission loop (spec §3.2: that side effect stays
// in AdmitHeldLeg, outside the predicate). A stop is not activity, and its
// own cancel is pinned by TestHeldLegTransitionSites.
var heldActivityBoundary = []string{"beginStopLocked"}

// TestHeldAdmissionTouchesNoActivity (#432 review P1): everything the held
// admission path reaches in this package (the package call graph, function
// literals and interface implementations included, through funcGraph)
// calls no activity function and writes no actEntry.inflight or
// actEntry.lastActive.
func TestHeldAdmissionTouchesNoActivity(t *testing.T) {
	pkg, err := loadVerbGuardPackage()
	if err != nil {
		t.Fatal(err)
	}
	g, byName := funcGraph(pkg, false)
	decls := map[*types.Func]*ast.FuncDecl{}
	for _, f := range heldGuardRealFiles(pkg) {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
				if fn, ok := pkg.TypesInfo.Defs[fd.Name].(*types.Func); ok {
					decls[fn] = fd
				}
			}
		}
	}
	path := map[*types.Func][]string{}
	var queue []*types.Func
	for _, name := range heldActivityRoots {
		fn := byName[name]
		if fn == nil {
			t.Fatalf("root %s not resolved: the guard proves nothing", name)
		}
		path[fn] = []string{fn.Name()}
		queue = append(queue, fn)
	}
	for len(queue) > 0 {
		fn := queue[0]
		queue = queue[1:]
		for _, c := range g[fn] {
			if _, seen := path[c]; seen {
				continue
			}
			path[c] = append(slices.Clone(path[fn]), c.Name())
			if slices.Contains(heldActivityBoundary, c.Name()) {
				continue
			}
			queue = append(queue, c)
		}
	}
	var reached []string
	for fn, p := range path {
		if slices.Contains(heldActivityBoundary, fn.Name()) && len(p) > 1 {
			continue // named, not walked
		}
		reached = append(reached, fn.Name())
		if slices.Contains(heldActivityForbidden, fn.Name()) {
			t.Errorf("the held admission path reaches %s: %s; see %s (a held leg is never activity)", fn.Name(), strings.Join(p, " -> "), heldGuardSpec)
		}
		fd := decls[fn]
		if fd == nil {
			continue
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			var x ast.Expr
			switch v := n.(type) {
			case *ast.AssignStmt:
				for _, lhs := range v.Lhs {
					if se, ok := lhs.(*ast.SelectorExpr); ok && (heldGuardField(pkg.TypesInfo, se, "actEntry", "inflight") || heldGuardField(pkg.TypesInfo, se, "actEntry", "lastActive")) {
						x = se
					}
				}
			case *ast.IncDecStmt:
				if se, ok := v.X.(*ast.SelectorExpr); ok && heldGuardField(pkg.TypesInfo, se, "actEntry", "inflight") {
					x = se
				}
			}
			if x != nil {
				pos := pkg.Fset.Position(x.Pos())
				t.Errorf("%s:%d: %s, reached by the held admission path (%s), writes %s; see %s", pos.Filename, pos.Line, fn.Name(), strings.Join(path[fn], " -> "), heldGuardRender(pkg.Fset, x), heldGuardSpec)
			}
			return true
		})
	}
	// Control: the walk reached the predicate and the registration.
	for _, want := range []string{"passThroughAdmissibleLocked", "registerHeldLegLocked", "startupDone"} {
		if !slices.Contains(reached, want) {
			t.Fatalf("the walk did not reach %s: it resolves nothing", want)
		}
	}
	boundary := false
	for fn := range path {
		boundary = boundary || slices.Contains(heldActivityBoundary, fn.Name())
	}
	if !boundary {
		t.Fatal("the walk never met the admission loop's stop (beginStopLocked): the boundary is stale")
	}
	slices.Sort(reached)
	t.Logf("held admission path reaches %d functions: %s", len(reached), strings.Join(reached, ", "))
}
