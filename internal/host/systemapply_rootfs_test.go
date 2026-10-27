package host

// The rootfs floor (rootfs apps Plan 3, Task 15; spec §5.6; Paul's ruling,
// round 3): a box whose installed release runs rootfs instances
// (release.RootfsLifecycleFloor or later) never installs a release that
// cannot, whatever rows it has, unless the operator overrides it. No
// t.Parallel(): the floor's tests share the applier's seams with the
// layout floor's.

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// captureLogs collects the applier's log lines.
func (f *applyFixture) captureLogs() *[]string {
	var lines []string
	logf := f.a.ops.logf
	f.a.ops.logf = func(format string, args ...any) {
		lines = append(lines, fmt.Sprintf(format, args...))
		logf(format, args...)
	}
	return &lines
}

// stagedNeverRan fails the test if the candidate is ever run: a refusal by
// version comes before anything is staged.
func (f *applyFixture) stagedNeverRan() {
	staged := filepath.Join(f.a.stagingDir(), "carlos")
	run := f.a.ops.run
	f.a.ops.run = func(ctx context.Context, d time.Duration, name string, args ...string) (string, error) {
		if name == staged {
			f.t.Errorf("a refused candidate was staged and run: %s %v", name, args)
		}
		return run(ctx, d, name, args...)
	}
}

func handRunRefusalFor(installed, candidate string) string {
	return "this box runs " + installed + ", so carlos system apply installs only v0.29.0 or later here, the releases that run rootfs instances. " +
		candidate + " is not one. to install it anyway, pass --allow-below-rootfs-floor"
}

// The one place the two paths split: systemd sets INVOCATION_ID for every
// unit, so the agent's update unit and the recover unit are never a hand run.
func TestSystemApplyHandRunIsOutsideSystemd(t *testing.T) {
	if systemApplyHandRun(func(string) string { return "" }) != true {
		t.Error("a shell without INVOCATION_ID is not a hand run")
	}
	if systemApplyHandRun(func(k string) string {
		if k == "INVOCATION_ID" {
			return "0123abcd"
		}
		return ""
	}) {
		t.Error("a systemd unit is a hand run")
	}
}

// [Task 15 round 4] The agent's path never refuses a published pointer for
// the rootfs floor: the console judged the promotion before it reserved or
// published it. A floor box installs what it was handed, below the floor
// or unparseable alike, so no activation is left unsettled by the floor.
func TestAgentPathNeverRefusesForTheRootfsFloor(t *testing.T) {
	for _, candidate := range []string{"v0.28.25", "4f3c2a1"} {
		t.Run(candidate, func(t *testing.T) {
			f, req := floorFixture(t, "v0.29.0", candidate)
			if f.a.handRun {
				t.Fatal("the fixture's applier is a hand run")
			}
			if err := f.a.Run(context.Background(), false); err != nil {
				t.Fatal(err)
			}
			if r := f.result(); r == nil || r.Outcome != systemOutcomeApplied || !r.matches("stable", candidate, req.PromotedAt) {
				t.Fatalf("result = %+v, want applied", r)
			}
		})
	}
}

// An apply run by hand on a floor box refuses a candidate below the floor
// and one whose version does not parse, before anything is begun or
// staged, by version alone. The refusal is the operator's error: no
// result is recorded and the request stays for the agent's path.
func TestHandRunApplyRefusesBelowTheRootfsFloor(t *testing.T) {
	for _, candidate := range []string{"v0.28.25", "v0.28.99", "4f3c2a1"} {
		t.Run(candidate, func(t *testing.T) {
			f, _ := floorFixture(t, "v0.29.0", candidate)
			f.a.handRun = true
			f.seedRoutes(flatRow(f.a.dataDir, "flat.example.com"))
			f.stagedNeverRan()
			err := f.a.Run(context.Background(), false)
			if err == nil || err.Error() != handRunRefusalFor("v0.29.0", candidate) {
				t.Fatalf("Run = %v\nwant %q", err, handRunRefusalFor("v0.29.0", candidate))
			}
			if r := f.result(); r != nil && r.Version == candidate {
				t.Fatalf("a hand-run refusal recorded a result: %+v", r)
			}
			if _, err := os.Stat(systemRequestPath(f.a.dataDir)); err != nil {
				t.Fatalf("the request is gone: %v", err)
			}
			if f.onDisk() != "v0.29.0" {
				t.Fatalf("on disk %q, want v0.29.0", f.onDisk())
			}
			if j, _ := readSystemJournal(f.a.optDir); j != nil {
				t.Fatalf("a refused apply wrote a journal: %+v", j)
			}
			if f.called("systemctl stop") || f.called("systemctl restart") {
				t.Fatalf("a refused apply touched systemd: %v", f.calls)
			}
		})
	}
}

// The hand run's --allow-below-rootfs-floor lets a deliberate downgrade
// through, with a warning in the log.
func TestHandRunApplyOverrideLetsADowngradeThrough(t *testing.T) {
	f, req := floorFixture(t, "v0.29.0", "v0.28.25")
	f.a.handRun, f.a.allowBelowRootfsFloor = true, true
	logs := f.captureLogs()
	if err := f.a.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if r := f.result(); r == nil || r.Outcome != systemOutcomeApplied || !r.matches("stable", "v0.28.25", req.PromotedAt) {
		t.Fatalf("result = %+v, want applied", r)
	}
	if f.onDisk() != "v0.28.25" {
		t.Fatalf("on disk %q, want v0.28.25", f.onDisk())
	}
	warn := "installing v0.28.25 below v0.29.0 with --allow-below-rootfs-floor: this box may have rootfs instances that v0.28.25 cannot run"
	if !slicesContainsSubstr(*logs, warn) {
		t.Errorf("no warning in the log: %v", *logs)
	}
}

// A hand run on a box below the floor installs as on main, Plan 2's
// release included, and so does one whose own version does not parse. A
// box on the floor installs any release at or above it, older ones
// included.
func TestHandRunApplyAllowsAsOnMain(t *testing.T) {
	for _, tc := range []struct{ installed, candidate string }{
		{"v0.28.24", "v0.28.25"},
		{"v0.28.26", "v0.28.25"},
		{"v0.28.25", "4f3c2a1"},
		{"v0.29.0", "v0.29.1"},
		{"v0.30.0", "v0.29.0"},
	} {
		t.Run(tc.installed+"->"+tc.candidate, func(t *testing.T) {
			f, req := floorFixture(t, tc.installed, tc.candidate)
			f.a.handRun = true
			if err := f.a.Run(context.Background(), false); err != nil {
				t.Fatal(err)
			}
			if r := f.result(); r == nil || r.Outcome != systemOutcomeApplied || !r.matches("stable", tc.candidate, req.PromotedAt) {
				t.Fatalf("result = %+v, want applied", r)
			}
		})
	}
	f, req := applyHappyVersion(t, "v0.28.25")
	f.a.handRun = true
	if err := f.a.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if r := f.result(); r == nil || r.Outcome != systemOutcomeApplied || !r.matches("stable", "v0.28.25", req.PromotedAt) {
		t.Fatalf("a local build installing v0.28.25 = %+v, want applied", r)
	}
}

// When the installed binary cannot be asked its version, this process's
// own build (the installed binary runs the apply) stands in.
func TestHandRunApplyRootfsFloorFallsBackToThisBuild(t *testing.T) {
	f, _ := floorFixture(t, "v0.29.0", "v0.28.25")
	f.a.handRun = true
	os.WriteFile(systemBinaryPath(f.a.optDir), []byte("#!/bin/sh\nexit 1\n"), 0o755)
	f.a.build = "v0.29.0"
	if err := f.a.Run(context.Background(), false); err == nil || err.Error() != handRunRefusalFor("v0.29.0", "v0.28.25") {
		t.Fatalf("Run = %v, want the hand run's refusal", err)
	}
}

// The gate's automatic rollback and --recover never meet the floor, on
// either path: a floor box whose install fails its gate goes back to
// .prev, and a rollback whose .prev is below the floor restores it all the
// same (rollback and restoreFiles do not pass through handRunRootfsFloor).
func TestRootfsFloorLeavesTheAutomaticRollbackAlone(t *testing.T) {
	for _, handRun := range []bool{false, true} {
		f, req := floorFixture(t, "v0.29.0", "v0.29.1")
		f.a.handRun = handRun
		// v0.29.1 never comes up; v0.29.0 does once it is back on disk.
		f.edgeUp = false
		orig := f.a.ops.systemctl
		f.a.ops.systemctl = func(args ...string) (string, error) {
			if args[0] == "restart" {
				if b, _ := os.ReadFile(systemBinaryPath(f.a.optDir)); strings.Contains(string(b), "carlos v0.29.0\n") {
					f.edgeUp = true
				}
			}
			return orig(args...)
		}
		if err := f.a.Run(context.Background(), false); err == nil {
			t.Fatal("a failed gate must exit non-zero")
		}
		if r := f.result(); r == nil || r.Outcome != systemOutcomeRolledBack || !r.matches("stable", "v0.29.1", req.PromotedAt) {
			t.Fatalf("handRun=%v: result = %+v, want rolled back", handRun, r)
		}
		if f.onDisk() != "v0.29.0" {
			t.Fatalf("handRun=%v: on disk %q after the rollback, want v0.29.0", handRun, f.onDisk())
		}

		f, req = floorFixture(t, "v0.29.0", "v0.29.1")
		f.a.handRun = handRun
		j := f.brokenBox("v0.29.1", "v0.28.25", "")
		f.a.rollback(context.Background(), req, "gate: test", &j)
		if r := f.result(); r == nil || r.Outcome != systemOutcomeRolledBack || f.onDisk() != "v0.28.25" {
			t.Fatalf("handRun=%v: rollback to a below-floor .prev: result %+v, on disk %q", handRun, r, f.onDisk())
		}
		// --recover: a broken install with its journal open goes back to a
		// below-floor .prev.
		f, _ = floorFixture(t, "v0.29.0", "v0.29.1")
		f.a.handRun = handRun
		f.brokenBox("v0.29.1", "v0.28.25", "")
		f.edgeStartedThisBoot = false
		_ = f.a.Run(context.Background(), true)
		if f.onDisk() != "v0.28.25" {
			t.Fatalf("handRun=%v: --recover left %q on disk, want v0.28.25", handRun, f.onDisk())
		}
	}
}

func slicesContainsSubstr(lines []string, s string) bool {
	for _, l := range lines {
		if strings.Contains(l, s) {
			return true
		}
	}
	return false
}

// [pf 4.2] Root reads SQLite only through the service-user child. The
// census stood in for that rule; this test does now: systemapply.go names
// no registry opener of its own (registry.Open or OpenReadOnly, called or
// passed as a value, under any import name).
func TestSystemApplyOpensNoRegistryItself(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "systemapply.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if problems := registryOpeners(fset, f); len(problems) > 0 {
		t.Fatalf("systemapply.go:\n%s", strings.Join(problems, "\n"))
	}
	for name, src := range map[string]string{
		"a direct open": `package host
import "github.com/carlosframework/platform/internal/registry"
func x() { registry.Open("p") }`,
		"a renamed import, as a value": `package host
import reg "github.com/carlosframework/platform/internal/registry"
var o = reg.OpenReadOnly`,
	} {
		fx, err := parser.ParseFile(fset, name+".go", src, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(registryOpeners(fset, fx)) == 0 {
			t.Errorf("%s: the guard reported nothing", name)
		}
	}
}

// registryOpeners names every registry.Open* selector in f.
func registryOpeners(fset *token.FileSet, f *ast.File) []string {
	const regPath = "github.com/carlosframework/platform/internal/registry"
	regName := ""
	for _, imp := range f.Imports {
		if p, _ := strconv.Unquote(imp.Path.Value); p == regPath {
			regName = "registry"
			if imp.Name != nil {
				regName = imp.Name.Name
			}
		}
	}
	var problems []string
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if x, ok := sel.X.(*ast.Ident); ok && regName != "" && x.Name == regName && strings.HasPrefix(sel.Sel.Name, "Open") {
			problems = append(problems, fset.Position(sel.Pos()).String()+": "+regName+"."+sel.Sel.Name)
		}
		return true
	})
	return problems
}

// [Task 15 round 4] The agent's path cannot reach the refusal: the one
// call of handRunRootfsFloor in systemapply.go is inside `if a.handRun`,
// and handRun is set only from systemApplyHandRun.
func TestHandRunRootfsFloorIsOnlyBehindHandRun(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "systemapply.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	calls, guarded := 0, 0
	var stack []ast.Node
	ast.Inspect(f, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return false
		}
		stack = append(stack, n)
		if call, ok := n.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "handRunRootfsFloor" {
				calls++
				for _, outer := range stack {
					if ifs, ok := outer.(*ast.IfStmt); ok {
						if c, ok := ifs.Cond.(*ast.SelectorExpr); ok && c.Sel.Name == "handRun" {
							guarded++
							break
						}
					}
				}
			}
		}
		if kv, ok := n.(*ast.KeyValueExpr); ok {
			if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "handRun" {
				if c, ok := kv.Value.(*ast.CallExpr); !ok || fmt.Sprint(c.Fun) != "systemApplyHandRun" {
					t.Errorf("%s: handRun is set from something other than systemApplyHandRun", fset.Position(kv.Pos()))
				}
			}
		}
		if as, ok := n.(*ast.AssignStmt); ok {
			for _, l := range as.Lhs {
				if sel, ok := l.(*ast.SelectorExpr); ok && sel.Sel.Name == "handRun" {
					t.Errorf("%s: handRun is assigned outside the applier's construction", fset.Position(as.Pos()))
				}
			}
		}
		return true
	})
	if calls != 1 || guarded != 1 {
		t.Fatalf("handRunRootfsFloor: %d calls, %d behind `if a.handRun`; want 1 and 1", calls, guarded)
	}
}
