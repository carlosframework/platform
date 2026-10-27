package activator

// INV-1, the binary-launch half (rootfs apps Plan 3 N1, round 1; Task 10's
// finding F2 and Astra's N1 P1, two rounds of one fault family): every
// binary launch rejects a row with a runtime, and it does so in one place.
//
// The launch primitives are the cgroup manager's starts (Start,
// StartGated, StartChild, StartChildGated), a strict group's start
// (cgroup.Prepared.Start, strictProc.Start, and any method named Start
// that takes an *exec.Cmd), a process start on an exec.Cmd (Start, Run,
// Output, CombinedOutput) and the raw process starts of os, syscall and
// x/sys/unix. In this package's own code, function bodies and package-level
// initializers alike (Astra N1 r2 P2 2):
//
//   - the cgroup and strict starts appear only in the launch funnels
//     (launchFunnels), and each funnel refuses before its first statement
//     that names one: `if err := refuseRuntimeBinaryLaunch(<its route
//     parameter>); err != nil { return ..., err }`, the condition, the
//     route and the propagation all checked (Astra N1 r2 P2 3);
//   - an exec.Cmd is started directly only for systemctl (a literal
//     "systemctl" command name), never for anything a row supplies;
//   - an exec.Cmd naming anything but systemctl is only built inside a
//     function literal handed to a funnel or one of its wrappers
//     (launchFunnelCallers), which is where the funnel starts it;
//   - the raw process starts are not used at all.
//
// Fixtures under testdata/binary_launch_guard are laid over the package
// (as the INV-1 verb guard's are) and each must be reported for what it
// does; in a fixture, a function named zzLaunchFunnel* stands for a funnel.

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"golang.org/x/tools/go/packages"
)

// launchFunnels are the only functions that may name the cgroup manager's
// starts. Rows are only added, each with its refusal first.
var launchFunnels = []string{"spawnInCgroupAtTier", "spawnInCgroupGated"}

// launchFunnelCallers are the funnels and their thin wrappers, whose build
// closure is where a non-systemctl exec.Cmd may be made.
var launchFunnelCallers = []string{"spawnInCgroup", "spawnInCgroupAt", "spawnInCgroupAtTier", "spawnInCgroupGated"}

// launchRefusal is what each funnel asks first.
const launchRefusal = "refuseRuntimeBinaryLaunch"

// launchPrimitives: package path -> the functions, or Type.Method names,
// that start a process.
var launchPrimitives = map[string][]string{
	"github.com/carlosframework/platform/internal/cgroup": {"Manager.Start", "Manager.StartGated", "Manager.StartChild", "Manager.StartChildGated", "Prepared.Start"},
	"os/exec":               {"Cmd.Start", "Cmd.Run", "Cmd.Output", "Cmd.CombinedOutput"},
	"os":                    {"StartProcess"},
	"syscall":               {"ForkExec", "Exec", "StartProcess"},
	"golang.org/x/sys/unix": {"Exec"},
}

const launchGuardFixtureDir = "testdata/binary_launch_guard"
const launchGuardFixturePrefix = "zz_launch_guard_fixture_"

// launchGuardFixtures: fixture -> what it must be reported for ("" for a
// fixture that must pass). Rows are only added.
var launchGuardFixtures = map[string][]string{
	"clean.go":       nil,
	"direct.go":      {"zzDirectChild: launch primitive cgroup.Manager.StartChildGated outside the launch funnels"},
	"methodvalue.go": {"zzMethodValue: launch primitive cgroup.Manager.StartGated outside the launch funnels"},
	"raw.go":         {"zzRaw: launch primitive os.StartProcess", "zzRaw: launch primitive syscall.ForkExec"},
	"cmdstart.go":    {"zzCmdStart: launch primitive exec.Cmd.Start on something other than systemctl", "zzCmdStart: exec.Command builds a process outside a launch funnel's build closure"},
	"loosecmd.go":    {"zzLooseCmd: exec.CommandContext builds a process outside a launch funnel's build closure"},
	"funnels.go":     {"zzLaunchFunnelLate: reaches a launch primitive before refuseRuntimeBinaryLaunch", "zzLaunchFunnelNone: reaches a launch primitive before refuseRuntimeBinaryLaunch"},
	// Astra N1 round 2, P2 1: the strict starts.
	"strict.go": {"zzStrictOutside: launch primitive activator.strictProc.Start outside the launch funnels",
		"zzPreparedOutside: launch primitive cgroup.Prepared.Start outside the launch funnels",
		"zzLaunchFunnelStrictLate: reaches a launch primitive before refuseRuntimeBinaryLaunch"},
	// P2 2: package-level initializers.
	"pkgvar.go": {"var zzLaunchVar: launch primitive exec.Cmd.Start on something other than systemctl",
		"var zzStartChildValue: launch primitive cgroup.Manager.StartChildGated outside the launch funnels"},
	// P2 3: a refusal that does not refuse the row being launched.
	"refusals.go": {"zzLaunchFunnelInverted: reaches a launch primitive before refuseRuntimeBinaryLaunch",
		"zzLaunchFunnelWrongRoute: reaches a launch primitive before refuseRuntimeBinaryLaunch",
		"zzLaunchFunnelSwallowed: reaches a launch primitive before refuseRuntimeBinaryLaunch"},
}

var loadLaunchGuardPackage = sync.OnceValues(func() (*packages.Package, error) {
	dir, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	fixtures, err := filepath.Glob(filepath.Join(launchGuardFixtureDir, "*.go"))
	if err != nil {
		return nil, err
	}
	overlay := map[string][]byte{}
	for _, f := range fixtures {
		src, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		overlay[filepath.Join(dir, launchGuardFixturePrefix+filepath.Base(f))] = src
	}
	cfg := &packages.Config{Dir: dir, Overlay: overlay,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports}
	pkgs, err := packages.Load(cfg, ".")
	if err != nil {
		return nil, err
	}
	if len(pkgs) != 1 || len(pkgs[0].Errors) > 0 {
		return nil, packagesErr(pkgs)
	}
	return pkgs[0], nil
})

func packagesErr(pkgs []*packages.Package) error {
	var msgs []string
	for _, p := range pkgs {
		for _, e := range p.Errors {
			msgs = append(msgs, e.Error())
		}
	}
	return fmt.Errorf("loaded %d packages, want this one without errors: %s", len(pkgs), strings.Join(msgs, "; "))
}

// launchPrimitiveName is obj's launch primitive name ("cgroup.Manager.Start",
// "os.StartProcess", "activator.strictProc.Start"), or "". Besides the
// listed names, any method named Start whose parameters include an
// *exec.Cmd is a strict start, whatever its receiver (a named or an
// anonymous interface, or a concrete type).
func launchPrimitiveName(obj types.Object) string {
	fn, ok := obj.(*types.Func)
	if !ok || fn.Pkg() == nil {
		return ""
	}
	sig, _ := fn.Type().(*types.Signature)
	name := fn.Name()
	if sig != nil && sig.Recv() != nil {
		t := sig.Recv().Type()
		if p, ok := t.(*types.Pointer); ok {
			t = p.Elem()
		}
		recv := "(interface)"
		if n, ok := t.(*types.Named); ok {
			recv = n.Obj().Name()
		}
		name = recv + "." + name
		if fn.Name() == "Start" && fn.Pkg().Path() != "os/exec" && takesExecCmd(sig) {
			return fn.Pkg().Name() + "." + name
		}
	}
	if !slices.Contains(launchPrimitives[fn.Pkg().Path()], name) {
		return ""
	}
	return fn.Pkg().Name() + "." + name
}

func takesExecCmd(sig *types.Signature) bool {
	for i := 0; i < sig.Params().Len(); i++ {
		if types.TypeString(sig.Params().At(i).Type(), nil) == "*os/exec.Cmd" {
			return true
		}
	}
	return false
}

// funnelOnly reports whether primitive p may appear in a launch funnel:
// the cgroup and strict starts. An exec.Cmd start is for systemctl alone,
// and a raw start is never used.
func funnelOnly(p string) bool {
	return p != "" && !strings.HasPrefix(p, "exec.Cmd.") && !strings.HasPrefix(p, "os.") &&
		!strings.HasPrefix(p, "syscall.") && !strings.HasPrefix(p, "unix.")
}

// isExecCommand reports whether call is exec.Command or exec.CommandContext,
// and its command-name argument.
func isExecCommand(info *types.Info, call *ast.CallExpr) (string, ast.Expr, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", nil, false
	}
	fn, ok := info.Uses[sel.Sel].(*types.Func)
	if !ok || fn.Pkg() == nil || fn.Pkg().Path() != "os/exec" {
		return "", nil, false
	}
	switch fn.Name() {
	case "Command":
		if len(call.Args) > 0 {
			return fn.Name(), call.Args[0], true
		}
	case "CommandContext":
		if len(call.Args) > 1 {
			return fn.Name(), call.Args[1], true
		}
	}
	return "", nil, false
}

func isSystemctl(e ast.Expr) bool {
	lit, ok := e.(*ast.BasicLit)
	return ok && lit.Kind == token.STRING && lit.Value == `"systemctl"`
}

// calleeName is the name of the function or method call invokes in this
// package, or "".
func calleeName(info *types.Info, call *ast.CallExpr) string {
	var id *ast.Ident
	switch f := call.Fun.(type) {
	case *ast.Ident:
		id = f
	case *ast.SelectorExpr:
		id = f.Sel
	default:
		return ""
	}
	if fn, ok := info.Uses[id].(*types.Func); ok {
		return fn.Name()
	}
	return ""
}

// launchGuardProblems is every rule broken in f: in each function body,
// and in each package-level initializer (a function literal or a method
// value stored in a var or const). isFunnel names a funnel.
func launchGuardProblems(info *types.Info, f *ast.File, isFunnel func(string) bool) []string {
	var out []string
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body == nil {
				continue
			}
			funnel := isFunnel(d.Name.Name)
			out = append(out, launchSiteProblems(info, d.Name.Name, d.Body, funnel)...)
			if funnel {
				if p := funnelOrderProblem(info, d); p != "" {
					out = append(out, d.Name.Name+": "+p)
				}
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, v := range vs.Values {
					name := "var"
					if i < len(vs.Names) {
						name += " " + vs.Names[i].Name
					}
					out = append(out, launchSiteProblems(info, name, v, false)...)
				}
			}
		}
	}
	return out
}

// launchSiteProblems is the launch-site rules over node, reported under
// name; funnel says node is a launch funnel's body.
func launchSiteProblems(info *types.Info, name string, node ast.Node, funnel bool) []string {
	var out []string
	var stack []ast.Node
	ast.Inspect(node, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		switch x := n.(type) {
		case *ast.Ident:
			p := launchPrimitiveName(info.Uses[x])
			if p == "" {
				return true
			}
			if strings.HasPrefix(p, "exec.Cmd.") {
				// x is the Sel of a selector; its receiver must be a
				// direct exec.Command("systemctl", ...).
				if len(stack) >= 2 {
					if sel, ok := stack[len(stack)-2].(*ast.SelectorExpr); ok && sel.Sel == x {
						if call, ok := sel.X.(*ast.CallExpr); ok {
							if _, arg, ok := isExecCommand(info, call); ok && isSystemctl(arg) {
								return true
							}
						}
					}
				}
				out = append(out, name+": launch primitive "+p+" on something other than systemctl")
				return true
			}
			if !funnel || !funnelOnly(p) {
				out = append(out, name+": launch primitive "+p+" outside the launch funnels")
			}
		case *ast.CallExpr:
			fn, arg, ok := isExecCommand(info, x)
			if !ok || isSystemctl(arg) {
				return true
			}
			// Inside a function literal that is an argument of a call
			// to a funnel or a wrapper?
			inside := false
			for i := len(stack) - 2; i >= 1 && !inside; i-- {
				lit, ok := stack[i].(*ast.FuncLit)
				if !ok {
					continue
				}
				if call, ok := stack[i-1].(*ast.CallExpr); ok && slices.Contains(launchFunnelCallers, calleeName(info, call)) && slices.ContainsFunc(call.Args, func(a ast.Expr) bool { return a == lit }) {
					inside = true
				}
			}
			if !inside {
				out = append(out, name+": exec."+fn+" builds a process outside a launch funnel's build closure")
			}
		}
		return true
	})
	return out
}

// funnelOrderProblem checks that fd refuses (isRefusalStmt) in a
// top-level statement before its first top-level statement naming a
// funnel-only primitive. A funnel that names none is reported too: a guard
// row with nothing to guard is stale.
func funnelOrderProblem(info *types.Info, fd *ast.FuncDecl) string {
	route := routeParam(info, fd)
	if route == nil {
		return "has no registry.Route parameter to refuse"
	}
	refused := false
	for _, st := range fd.Body.List {
		if !refused && isRefusalStmt(info, st, route) {
			refused = true
			continue
		}
		names := false
		ast.Inspect(st, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && funnelOnly(launchPrimitiveName(info.Uses[id])) {
				names = true
			}
			return !names
		})
		if names {
			if !refused {
				return "reaches a launch primitive before " + launchRefusal + " refuses its route"
			}
			return ""
		}
	}
	return "names no launch primitive (a stale funnel row)"
}

// routeParam is fd's registry.Route parameter: the row being launched.
func routeParam(info *types.Info, fd *ast.FuncDecl) types.Object {
	for _, field := range fd.Type.Params.List {
		if types.TypeString(info.TypeOf(field.Type), nil) != "github.com/carlosframework/platform/internal/registry.Route" || len(field.Names) == 0 {
			continue
		}
		return info.Defs[field.Names[0]]
	}
	return nil
}

// isRefusalStmt is exactly a refusal of route (Astra N1 r2 P2 3):
//
//	if err := refuseRuntimeBinaryLaunch(route); err != nil {
//		return ..., err, ...
//	}
//
// The call's one argument is the funnel's own route parameter, the
// condition is err != nil on the error the call returned, and the body's
// first statement returns that same error.
func isRefusalStmt(info *types.Info, st ast.Stmt, route types.Object) bool {
	ifs, ok := st.(*ast.IfStmt)
	if !ok || ifs.Init == nil || len(ifs.Body.List) == 0 {
		return false
	}
	as, ok := ifs.Init.(*ast.AssignStmt)
	if !ok || as.Tok != token.DEFINE || len(as.Lhs) != 1 || len(as.Rhs) != 1 {
		return false
	}
	errID, ok := as.Lhs[0].(*ast.Ident)
	if !ok {
		return false
	}
	errObj := info.Defs[errID]
	call, ok := as.Rhs[0].(*ast.CallExpr)
	if !ok || errObj == nil || calleeName(info, call) != launchRefusal || len(call.Args) != 1 {
		return false
	}
	if arg, ok := call.Args[0].(*ast.Ident); !ok || info.Uses[arg] != route {
		return false
	}
	cond, ok := ifs.Cond.(*ast.BinaryExpr)
	if !ok || cond.Op != token.NEQ {
		return false
	}
	x, xok := cond.X.(*ast.Ident)
	y, yok := cond.Y.(*ast.Ident)
	if !xok || !yok || info.Uses[x] != errObj {
		return false
	}
	if _, isNil := info.Uses[y].(*types.Nil); !isNil {
		return false
	}
	ret, ok := ifs.Body.List[0].(*ast.ReturnStmt)
	if !ok {
		return false
	}
	return slices.ContainsFunc(ret.Results, func(e ast.Expr) bool {
		id, ok := e.(*ast.Ident)
		return ok && info.Uses[id] == errObj
	})
}

func TestBinaryLaunchesAskTheRuntimeFirst(t *testing.T) {
	pkg, err := loadLaunchGuardPackage()
	if err != nil {
		t.Fatal(err)
	}
	isFunnel := func(name string) bool { return slices.Contains(launchFunnels, name) }
	seen := map[string]bool{}
	for _, f := range pkg.Syntax {
		base := filepath.Base(pkg.Fset.Position(f.Package).Filename)
		if strings.HasPrefix(base, launchGuardFixturePrefix) || strings.HasSuffix(base, "_test.go") {
			continue
		}
		for _, p := range launchGuardProblems(pkg.TypesInfo, f, isFunnel) {
			t.Errorf("%s: %s", base, p)
		}
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && isFunnel(fd.Name.Name) {
				seen[fd.Name.Name] = true
			}
		}
	}
	for _, name := range launchFunnels {
		if !seen[name] {
			t.Errorf("the funnel %s is no longer declared", name)
		}
	}
	files := map[string]*ast.File{}
	for _, f := range pkg.Syntax {
		files[filepath.Base(pkg.Fset.Position(f.Package).Filename)] = f
	}
	fixtureFunnel := func(name string) bool { return strings.HasPrefix(name, "zzLaunchFunnel") }
	for fixture, want := range launchGuardFixtures {
		t.Run(fixture, func(t *testing.T) {
			f := files[launchGuardFixturePrefix+fixture]
			if f == nil {
				t.Fatalf("fixture %s was not loaded", fixture)
			}
			got := launchGuardProblems(pkg.TypesInfo, f, fixtureFunnel)
			if len(want) == 0 && len(got) > 0 {
				t.Errorf("a clean fixture was reported:\n%s", strings.Join(got, "\n"))
			}
			for _, w := range want {
				if !slices.ContainsFunc(got, func(p string) bool { return strings.Contains(p, w) }) {
					t.Errorf("the guard did not report %q; it reported:\n%s", w, strings.Join(got, "\n"))
				}
			}
		})
	}
}
