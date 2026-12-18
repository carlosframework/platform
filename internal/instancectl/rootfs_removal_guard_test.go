package instancectl

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The structural half of task 11 fix E2 (fixes G1, rounds 3 to 5): root
// removes a rootfs unit's files only through removeRootfsUnitFiles's
// proof, under the unit's lock. The control is the runtime check: every
// proof function refuses a hold that is not the unit's live one (fix L4,
// rootfs_unitlock.go), so no path reaches a raw removal without the lock.
// This guard is defence in depth behind it: it reads every non-test source
// in this package, function bodies and every package-level value alike,
// and fails when:
//
//   - a rootfs remover (rootfsRemovers) is referenced anywhere but inside
//     another remover, in a named exception, or inside a func literal in
//     one of the removal owners (rootfsRemovalOwners) that is either handed
//     straight to a proof function (rootfsProofs) or bound to a local
//     variable; a package-level value naming one (a method expression, a
//     map or slice of literals) fails the same way;
//   - such a variable, whatever its name, is used in any way but as an
//     argument of a proof call, or called inside a func literal handed to
//     a proof call: an alias (run := files, var run = files), an argument
//     to any other function, a store into a field, struct or variable, a
//     call anywhere else, all fail;
//   - removeRootfsUnitFilesOnce (the one-look proof, fix W1) is referenced
//     outside the two start paths (preStartCallers), or there after the
//     path's systemctl start, directly, as a method value, or through a
//     variable bound (:=, =, var) to anything that reaches it (fail,
//     removeOnce, an alias of either);
//   - a go statement sits in a removal owner or inside a proof literal,
//     or a proof function or removal variable is called after a release
//     of the hold in the same function: the proof and the removal run
//     synchronously under the hold;
//   - a raw removal appears in a function not on rawRemovalOwners: os.Remove
//     and os.RemoveAll, Unlink, Unlinkat and Rmdir from syscall or
//     golang.org/x/sys/unix, safefile.Remove, each resolved by import path
//     (a renamed import does not hide it; a dot import of one of those
//     packages is refused outright), and this package's own removeEntry
//     and removeTree;
//   - an owner no longer makes a raw removal (a stale allowance).
//
// What it does not see: a removal reached through an interface value or a
// reflective call, or a function whose name happens to match a remover
// in another package. Those are why the runtime hold check is the
// control and this is the guard. The lists are short and named on
// purpose: growing one needs a reason in review. Fixtures under
// testdata/removal_guard prove each rejection.
var (
	rootfsRemovers = map[string]bool{
		"removeRootfsFiles": true, "removeRootfsExe": true, "removeWorkerFiles": true,
		"removeRootfsGenFiles": true, "removeJITDropIn": true,
	}
	rootfsProofs = map[string]bool{
		"removeRootfsUnitFiles": true, "removeRootfsUnitFilesWith": true, "removeRootfsUnitFilesOnce": true,
	}
	// rootfsRemovalOwners: the functions in which a func literal may name
	// a rootfs remover, each handing it to a proof function: the two start
	// paths, the stop, the cmd cleanup and both sweeps.
	rootfsRemovalOwners = map[string]bool{
		"startRootfs": true, "startRootfsCmd": true, "stopRootfs": true, "cleanCmdExe": true,
		"handleSweep": true, "sweepGenLeftover": true,
	}
	// rootfsRemoverExceptions: function -> remover it may call outside a
	// proof. writeJITDropIn removes the jit drop-in before a start of a
	// release without jit: a configuration change for the next load, not
	// a termination cleanup.
	rootfsRemoverExceptions = map[string]string{
		"writeJITDropIn": "removeJITDropIn",
	}
	// preStartCallers: the only functions that may reach
	// removeRootfsUnitFilesOnce, and only before their systemctl start.
	preStartCallers = map[string]bool{"startRootfs": true, "startRootfsCmd": true}
	// rawRemovalOwners: the functions that may call a raw removal, each
	// for its own files: the rootfs removers (called only behind the
	// proof), the binary layout's owners (removeGenFiles and its
	// removePlainGenDropIn, removeSharedKeyDir, removeCmdExe, ensureExeAs, replaceLink), the two
	// removal helpers that report what they removed (removeEntry,
	// removeTree), the writers that clean up their own temp files
	// (writeFileExcl, BuildProbeImage, bindControlSocket's stale socket),
	// and the claim launch path's owners of its own files (prepareExecGate:
	// the old exec socket once the old unit is proven stopped; clearLaunch:
	// the claim launch drop-in, launch.json, permit.json and exec.sock once
	// the unit is proven empty), which the safefile rule reaches, the
	// egress policy's owner of its own files (#328: persistDueLocked, a host
	// slice's egress due file and its empty directory), and the binary
	// units' jit drop-in remover (#405: clearBinaryJITDropIn, strict, which
	// refuses every rootfs unit name).
	rawRemovalOwners = map[string]bool{
		"removeRootfsExe": true, "removeWorkerFiles": true, "removeRootfsGenFiles": true, "removeJITDropIn": true,
		"removeGenFiles": true, "removePlainGenDropIn": true, "removeSharedKeyDir": true, "removeEntry": true, "removeTree": true,
		"removeCmdExe": true, "ensureExeAs": true, "replaceLink": true,
		"writeFileExcl": true, "BuildProbeImage": true, "bindControlSocket": true,
		"prepareExecGate": true, "clearLaunch": true,
		"persistDueLocked": true, "clearBinaryJITDropIn": true,
	}
	// rawRemovals: import path -> the functions of that package that remove.
	rawRemovals = map[string]map[string]bool{
		"os":                    {"Remove": true, "RemoveAll": true},
		"syscall":               {"Unlink": true, "Unlinkat": true, "Rmdir": true},
		"golang.org/x/sys/unix": {"Unlink": true, "Unlinkat": true, "Rmdir": true},
		"github.com/carlosframework/platform/internal/safefile": {"Remove": true},
	}
	// localRawRemovals: this package's own removing helpers, counted as raw.
	localRawRemovals = map[string]bool{"removeEntry": true, "removeTree": true, "removePlainGenDropIn": true}
)

const onceProof = "removeRootfsUnitFilesOnce"

func TestRootfsFilesAreRemovedOnlyBehindTheProof(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var problems []string
	seenOwners := map[string]bool{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		problems = append(problems, scanRemovalGuard(t, name, seenOwners)...)
	}
	sort.Strings(problems)
	for _, p := range problems {
		t.Error(p)
	}
	// An owner that no longer removes anything is a stale allowance.
	for owner := range rawRemovalOwners {
		if !seenOwners[owner] {
			t.Errorf("rawRemovalOwners lists %s, which no longer makes a raw removal: drop it", owner)
		}
	}
}

// Each fixture is a source the guard must reject for the reasons listed
// (substrings of its problems), or accept (none listed).
func TestRootfsRemovalGuardFixtures(t *testing.T) {
	for file, want := range map[string][]string{
		"clean.go":       nil,
		"alias.go":       {"files escapes the proof: aliased"},
		"varalias.go":    {"files escapes the proof: aliased (var run = files)"},
		"helper.go":      {"files escapes the proof: passed to rootfsPlaced"},
		"stored.go":      {"files escapes the proof: stored", "cleanup escapes the proof: stored"},
		"called.go":      {"cleanup escapes the proof: called outside a proof literal"},
		"nonowner.go":    {"removeRootfsFiles outside the removal owners"},
		"direct.go":      {"removeRootfsExe outside the proof"},
		"literalaway.go": {"removeWorkerFiles in a removal literal that is neither a proof argument nor bound to a variable"},
		"safefile.go":    {"raw github.com/carlosframework/platform/internal/safefile.Remove outside rawRemovalOwners"},
		"renamed.go":     {"raw golang.org/x/sys/unix.Unlinkat outside rawRemovalOwners", "raw syscall.Rmdir outside rawRemovalOwners"},
		"dotimport.go":   {"dot import of os"},
		"localraw.go":    {"raw removeTree outside rawRemovalOwners"},
		"pkgvar.go":      {"(sweepAll): removeRootfsFiles outside the removal owners"},
		"pkgvalues.go":   {"(del): raw os.RemoveAll outside rawRemovalOwners", "(take): removeWorkerFiles outside the removal owners", "(sweeps): removeRootfsFiles outside the removal owners"},
		"postonce.go":    {"removeRootfsUnitFilesOnce outside the pre-start paths", "removeRootfsUnitFilesOnce after systemctl start", "fail after systemctl start"},
		"varonce.go":     {"fail after systemctl start", "cleanup after systemctl start", "later after systemctl start"},
		"nostartonce.go": {"calls removeRootfsUnitFilesOnce but has no systemctl start"},
		"gostmt.go":      {"go statement inside a proof literal", "go statement in a removal owner", "removeRootfsUnitFiles after a release of the hold"},
		"binaryjit.go":   {"removeJITDropIn outside the removal owners"},
	} {
		t.Run(file, func(t *testing.T) {
			got := scanRemovalGuard(t, filepath.Join("testdata", "removal_guard", file), map[string]bool{})
			for _, w := range want {
				found := false
				for _, g := range got {
					if strings.Contains(g, w) {
						found = true
					}
				}
				if !found {
					t.Errorf("the guard did not report %q; it reported:\n%s", w, strings.Join(got, "\n"))
				}
			}
			if want == nil && len(got) > 0 {
				t.Errorf("the guard rejected a clean source:\n%s", strings.Join(got, "\n"))
			}
		})
	}
}

// scanRemovalGuard parses one source and judges every function body and
// every package-level value in it.
func scanRemovalGuard(t *testing.T, name string, seenOwners map[string]bool) []string {
	t.Helper()
	src, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var problems []string
	imports := map[string]string{}
	for _, imp := range f.Imports {
		path := strings.Trim(imp.Path.Value, `"`)
		local := path[strings.LastIndex(path, "/")+1:]
		if imp.Name != nil {
			local = imp.Name.Name
		}
		if local == "." && rawRemovals[path] != nil {
			problems = append(problems, fset.Position(imp.Pos()).String()+": dot import of "+path+": a removal must be named by its package")
			continue
		}
		if local != "_" && local != "." {
			imports[local] = path
		}
	}
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body != nil {
				problems = append(problems, scanRemovals(fset, d.Name.Name, d.Body, imports, seenOwners)...)
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, v := range vs.Values {
					name := vs.Names[0].Name
					if i < len(vs.Names) {
						name = vs.Names[i].Name
					}
					problems = append(problems, scanRemovals(fset, name, v, imports, seenOwners)...)
				}
			}
		}
	}
	return problems
}

// scanRemovals walks body (a function's block, or a package-level value)
// keeping the stack of enclosing nodes, so each reference can be judged by
// where it sits; then judges every use of each variable bound to a
// removal literal, every reach of the one-look proof, and the go and
// after-release rules.
func scanRemovals(fset *token.FileSet, name string, body ast.Node, imports map[string]string, seenOwners map[string]bool) []string {
	var problems []string
	var stack []ast.Node
	// tracked: local variables bound to a func literal that names a rootfs
	// remover, with the literal they are bound to.
	tracked := map[string]*ast.FuncLit{}
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		at := func() string { return fset.Position(n.Pos()).String() + " (" + name + ")" }
		switch x := n.(type) {
		case *ast.SelectorExpr:
			sel := x.Sel.Name
			if pkg, ok := x.X.(*ast.Ident); ok {
				if path, imported := imports[pkg.Name]; imported && rawRemovals[path][sel] {
					if !rawRemovalOwners[name] {
						problems = append(problems, at()+": raw "+path+"."+sel+" outside rawRemovalOwners")
					}
					seenOwners[name] = true
				}
			}
			if rootfsRemovers[sel] {
				problems = append(problems, judgeRemoverReference(at(), name, sel, stack, tracked)...)
			}
			if sel == onceProof && !preStartCallers[name] {
				problems = append(problems, at()+": "+onceProof+" outside the pre-start paths (preStartCallers)")
			}
		case *ast.Ident:
			if localRawRemovals[x.Name] && !isSelectorSel(stack, x) {
				if !rawRemovalOwners[name] {
					problems = append(problems, at()+": raw "+x.Name+" outside rawRemovalOwners")
				}
				seenOwners[name] = true
			}
		case *ast.GoStmt:
			if rootfsRemovalOwners[name] {
				problems = append(problems, at()+": go statement in a removal owner: the proof and the removal run synchronously under the hold")
			} else if isInsideProofLiteral(stack) {
				problems = append(problems, at()+": go statement inside a proof literal: the proof and the removal run synchronously under the hold")
			}
		}
		return true
	})
	problems = append(problems, judgeTrackedUses(fset, name, body, tracked)...)
	if preStartCallers[name] {
		problems = append(problems, judgeOnceBeforeStart(fset, name, body)...)
	}
	if rootfsRemovalOwners[name] {
		problems = append(problems, judgeAfterRelease(fset, name, body, tracked)...)
	}
	return problems
}

// isSelectorSel reports whether id is the Sel of the selector just above it
// on the stack (a method or field named like a helper is not the helper).
func isSelectorSel(stack []ast.Node, id *ast.Ident) bool {
	if len(stack) < 2 {
		return false
	}
	sel, ok := stack[len(stack)-2].(*ast.SelectorExpr)
	return ok && sel.Sel == id
}

// judgeRemoverReference judges one reference to a rootfs remover (sel) in
// function name, by the stack above it. Allowed inside another remover, in
// the named exception, or inside a func literal in a removal owner that is
// handed straight to a proof function or bound to a local variable (which
// judgeTrackedUses then follows).
func judgeRemoverReference(at, name, sel string, stack []ast.Node, tracked map[string]*ast.FuncLit) []string {
	if rootfsRemovers[name] || rootfsRemoverExceptions[name] == sel {
		return nil
	}
	if !rootfsRemovalOwners[name] {
		return []string{at + ": " + sel + " outside the removal owners (rootfsRemovalOwners)"}
	}
	lit, i := innermostFuncLit(stack)
	if lit == nil {
		return []string{at + ": " + sel + " outside the proof (removeRootfsUnitFiles): not inside a func literal"}
	}
	if isProofArgument(stack, i) {
		return nil
	}
	if v, ok := boundVariable(stack, i); ok {
		tracked[v] = lit
		return nil
	}
	return []string{at + ": " + sel + " in a removal literal that is neither a proof argument nor bound to a variable"}
}

// innermostFuncLit is the innermost func literal on the stack and its index.
func innermostFuncLit(stack []ast.Node) (*ast.FuncLit, int) {
	for i := len(stack) - 1; i >= 0; i-- {
		if lit, ok := stack[i].(*ast.FuncLit); ok {
			return lit, i
		}
	}
	return nil, -1
}

// isProofArgument reports whether the func literal at stack[i] is a direct
// argument of a call to a proof function.
func isProofArgument(stack []ast.Node, i int) bool {
	if i < 1 {
		return false
	}
	call, ok := stack[i-1].(*ast.CallExpr)
	if !ok || !rootfsProofs[calleeName(call)] {
		return false
	}
	for _, a := range call.Args {
		if a == stack[i] {
			return true
		}
	}
	return false
}

// boundVariable is the local variable the func literal at stack[i] is
// bound to (v := func..., v = func..., var v = func...), if any. A literal
// stored anywhere else (a field, a struct, a map) is not bound.
func boundVariable(stack []ast.Node, i int) (string, bool) {
	if i < 1 {
		return "", false
	}
	switch p := stack[i-1].(type) {
	case *ast.AssignStmt:
		if len(p.Lhs) != len(p.Rhs) {
			return "", false
		}
		for j, r := range p.Rhs {
			if r == stack[i] {
				id, ok := p.Lhs[j].(*ast.Ident)
				if !ok {
					return "", false
				}
				return id.Name, true
			}
		}
	case *ast.ValueSpec:
		for j, v := range p.Values {
			if v == stack[i] && j < len(p.Names) {
				return p.Names[j].Name, true
			}
		}
	}
	return "", false
}

// judgeTrackedUses follows every use of each variable bound to a removal
// literal: it may only be an argument of a proof call, or called inside a
// func literal that is itself a proof argument. Its binding (the left side
// of the assignment or var that binds it, and a var declaration's name) is
// not a use; a var's initializer reading it (var run = files) is.
func judgeTrackedUses(fset *token.FileSet, name string, body ast.Node, tracked map[string]*ast.FuncLit) []string {
	if len(tracked) == 0 {
		return nil
	}
	var problems []string
	var stack []ast.Node
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		id, ok := n.(*ast.Ident)
		if !ok {
			return true
		}
		lit, isTracked := tracked[id.Name]
		if !isTracked || isSelectorSel(stack, id) {
			return true
		}
		parent := stack[len(stack)-2]
		at := fset.Position(id.Pos()).String() + " (" + name + "): " + id.Name + " escapes the proof: "
		switch p := parent.(type) {
		case *ast.ValueSpec:
			for _, declared := range p.Names {
				if declared == id {
					return true // var files func(), or the binding of its literal
				}
			}
			if len(p.Names) == 1 {
				problems = append(problems, at+"aliased (var "+p.Names[0].Name+" = "+id.Name+")")
			} else {
				problems = append(problems, at+"stored")
			}
		case *ast.AssignStmt:
			for j, l := range p.Lhs {
				if l == id {
					if j < len(p.Rhs) && p.Rhs[j] == lit || len(p.Lhs) == len(p.Rhs) && isFuncLit(p.Rhs[j]) {
						return true // the binding itself
					}
					problems = append(problems, at+"stored")
					return true
				}
			}
			// On the right side: an alias or a store.
			if len(p.Lhs) == 1 {
				if _, isIdent := p.Lhs[0].(*ast.Ident); isIdent {
					problems = append(problems, at+"aliased ("+exprString(p.Lhs[0])+" = "+id.Name+")")
					return true
				}
			}
			problems = append(problems, at+"stored")
		case *ast.CallExpr:
			if p.Fun == id {
				if !isInsideProofLiteral(stack) {
					problems = append(problems, at+"called outside a proof literal")
				}
				return true
			}
			if callee := calleeName(p); rootfsProofs[callee] {
				return true
			} else {
				problems = append(problems, at+"passed to "+callee)
			}
		default:
			problems = append(problems, at+"stored")
		}
		return true
	})
	return problems
}

// isInsideProofLiteral reports whether the innermost func literal on the
// stack is a direct argument of a proof call.
func isInsideProofLiteral(stack []ast.Node) bool {
	_, i := innermostFuncLit(stack)
	return i >= 0 && isProofArgument(stack, i)
}

func isFuncLit(e ast.Expr) bool {
	_, ok := e.(*ast.FuncLit)
	return ok
}

func exprString(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return exprString(x.X) + "." + x.Sel.Name
	}
	return "?"
}

// bindings collects every local binding in body (v := e, v = e, var v = e)
// as name -> the expressions bound to it, and the identifiers that are
// binding targets (not uses).
func bindings(body ast.Node) (bound map[string][]ast.Expr, targets map[*ast.Ident]bool) {
	bound, targets = map[string][]ast.Expr{}, map[*ast.Ident]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			if len(x.Lhs) == len(x.Rhs) {
				for j, r := range x.Rhs {
					if id, ok := x.Lhs[j].(*ast.Ident); ok && id.Name != "_" {
						bound[id.Name] = append(bound[id.Name], r)
						targets[id] = true
					}
				}
			}
		case *ast.ValueSpec:
			for j, id := range x.Names {
				if id.Name == "_" {
					continue // the blank identifier binds nothing
				}
				targets[id] = true
				if j < len(x.Values) {
					bound[id.Name] = append(bound[id.Name], x.Values[j])
				}
			}
		}
		return true
	})
	return bound, targets
}

// mentions reports whether e names the one-look proof or a tainted
// variable, anywhere inside it.
func mentions(e ast.Expr, tainted map[string]bool) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			if x.Sel.Name == onceProof {
				found = true
			}
		case *ast.Ident:
			if x.Name == onceProof || tainted[x.Name] {
				found = true
			}
		}
		return !found
	})
	return found
}

// judgeOnceBeforeStart holds a pre-start caller to its name: every reach
// of removeRootfsUnitFilesOnce (a call, a method value) and every use of
// a local variable bound to anything that reaches it (fail, removeOnce,
// an alias of either, whether bound by :=, = or var), to a fixpoint, sits
// before the function's systemctl start. A pre-start caller with no
// systemctl start is itself a problem: the allowance is for a start path.
func judgeOnceBeforeStart(fset *token.FileSet, name string, body ast.Node) []string {
	var startPos token.Pos
	ast.Inspect(body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && startPos == 0 && calleeName(call) == "Systemctl" && len(call.Args) > 1 {
			if lit, ok := call.Args[1].(*ast.BasicLit); ok && lit.Value == `"start"` {
				startPos = call.Pos()
			}
		}
		return true
	})
	bound, targets := bindings(body)
	tainted := map[string]bool{}
	for changed := true; changed; {
		changed = false
		for v, exprs := range bound {
			if tainted[v] {
				continue
			}
			for _, e := range exprs {
				if mentions(e, tainted) {
					tainted[v], changed = true, true
					break
				}
			}
		}
	}
	var problems []string
	hasOnce := false
	var stack []ast.Node
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		id, ok := n.(*ast.Ident)
		if !ok || targets[id] {
			return true
		}
		// The proof's own name, as a selector or bare; or a tainted
		// variable, where it is not some other selector's field.
		if id.Name != onceProof && (!tainted[id.Name] || isSelectorSel(stack, id)) {
			return true
		}
		hasOnce = true
		if startPos != 0 && id.Pos() > startPos {
			problems = append(problems, fset.Position(id.Pos()).String()+" ("+name+"): "+id.Name+" after systemctl start (removeRootfsUnitFilesOnce is for a start that failed before it)")
		}
		return true
	})
	if hasOnce && startPos == 0 {
		problems = append(problems, name+" calls removeRootfsUnitFilesOnce but has no systemctl start: it is not a start path")
	}
	return problems
}

// judgeAfterRelease fails a proof call, or a call of a removal variable,
// positioned after a non-deferred release of a hold in the same owner:
// the removal runs only under the hold.
func judgeAfterRelease(fset *token.FileSet, name string, body ast.Node, tracked map[string]*ast.FuncLit) []string {
	var released token.Pos
	deferred := map[*ast.CallExpr]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.DeferStmt:
			deferred[x.Call] = true
		case *ast.CallExpr:
			if calleeName(x) == "release" && !deferred[x] && (released == 0 || x.Pos() < released) {
				released = x.Pos()
			}
		}
		return true
	})
	if released == 0 {
		return nil
	}
	var problems []string
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || call.Pos() < released {
			return true
		}
		c := calleeName(call)
		if _, isTracked := tracked[c]; rootfsProofs[c] || isTracked {
			problems = append(problems, fset.Position(call.Pos()).String()+" ("+name+"): "+c+" after a release of the hold")
		}
		return true
	})
	return problems
}

func calleeName(call *ast.CallExpr) string {
	switch f := call.Fun.(type) {
	case *ast.SelectorExpr:
		return f.Sel.Name
	case *ast.Ident:
		return f.Name
	}
	return ""
}
