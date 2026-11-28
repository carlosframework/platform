package host

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// holdOnApply holds fleet-a/box-1 on f's stable pointer from f.now for d,
// as a holds-only rewrite (the request's tuple still matches).
func holdOnApply(t *testing.T, f *applyFixture, d time.Duration) {
	t.Helper()
	if _, err := release.SetSystemHolds(context.Background(), f.store, release.RootSigner(f.priv), release.SystemComponentRouter, "stable", f.now,
		func(h []release.SystemHold) ([]release.SystemHold, error) {
			return append(h, release.SystemHold{Fleet: "fleet-a", Label: "box-1", SetBy: "ops@example.com", SetAt: f.now, Until: f.now.Add(d)}), nil
		}); err != nil {
		t.Fatal(err)
	}
}

// TestRootDefersAHeldBoxAndAppliesOnceReleased: root, not the agent, is
// what keeps a held box on its release. A request for a pointer that holds
// this box is answered "held": no staging, no install, no restart. Once the
// hold is gone the same request applies (#1442 round 3, ruling 1).
func TestRootDefersAHeldBoxAndAppliesOnceReleased(t *testing.T) {
	f, req := applyHappy(t)
	f.a.holdFleet, f.a.holdLabel = "fleet-a", "box-1"
	holdOnApply(t, f, time.Hour)
	if err := f.a.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	r := f.result()
	if r == nil || r.Outcome != systemOutcomeHeld || !r.matches("stable", "v2", req.PromotedAt) || !strings.Contains(r.Reason, "held until") {
		t.Fatalf("result = %+v, want held for this tuple", r)
	}
	if r.terminal() {
		t.Fatal("a hold is terminal: the box would never take the release")
	}
	for _, c := range f.calls {
		if strings.Contains(c, "restart") || strings.HasPrefix(c, "systemctl stop") || strings.Contains(c, "bootstrap") {
			t.Fatalf("a held apply touched the box: %s", c)
		}
	}
	if bin, _ := os.ReadFile(systemBinaryPath(f.a.optDir)); !strings.Contains(string(bin), "carlos v1") {
		t.Fatal("a held apply swapped the binary")
	}
	// Another box's hold, or this box's expired hold, is no hold here.
	f.now = f.now.Add(time.Hour + time.Second)
	if err := f.a.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if r := f.result(); r == nil || r.Outcome != systemOutcomeApplied {
		t.Fatalf("after the hold ended: result = %+v, want applied", r)
	}
}

// TestRootHoldNeedsThisBoxsIdentity: a hold on another box, or a box root
// cannot name, never defers.
func TestRootHoldNeedsThisBoxsIdentity(t *testing.T) {
	for name, id := range map[string][2]string{"other box": {"fleet-a", "box-2"}, "platform box": {"", "box-1"}, "no identity": {"", ""}} {
		t.Run(name, func(t *testing.T) {
			f, _ := applyHappy(t)
			f.a.holdFleet, f.a.holdLabel = id[0], id[1]
			holdOnApply(t, f, time.Hour)
			if err := f.a.Run(context.Background(), false); err != nil {
				t.Fatal(err)
			}
			if r := f.result(); r == nil || r.Outcome != systemOutcomeApplied {
				t.Fatalf("result = %+v, want applied", r)
			}
		})
	}
}

// TestRootHoldCheckGuardsEveryPromoteRestart is the guard: the only root
// code that stops the agent for a promote is install, install has one
// caller, and that caller runs the hold check before it and before any
// guard, staging or install step. The edge and instance-control restarts
// live only in install (the promote), rollback (the failed gate's way back,
// called from install) and recoverIfNeeded (an interrupted install put back
// together): a new caller fails here until it passes the hold check too.
func TestRootHoldCheckGuardsEveryPromoteRestart(t *testing.T) {
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	callers := map[string][]string{} // callee -> enclosing functions
	var runLocked *ast.FuncDecl
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			if fn.Name.Name == "runLocked" {
				runLocked = fn
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
					if id, ok := sel.X.(*ast.Ident); ok && id.Name == "a" {
						callers[sel.Sel.Name] = append(callers[sel.Sel.Name], fn.Name.Name)
					}
				}
				return true
			})
		}
	}
	want := map[string][]string{
		"install": {"runLocked"},
		// rollbackCompletedApply is the operator's attended rollback to
		// carlos.prev: a way back, never a promote.
		"rollback":               {"install", "rollbackCompletedApply"},
		"restartEdge":            {"install", "rollback"},
		"restartInstanceControl": {"install", "rollback", "recoverIfNeeded"},
		"holdDefers":             {"runLocked"},
	}
	for callee, allowed := range want {
		for _, c := range callers[callee] {
			ok := false
			for _, a := range allowed {
				ok = ok || a == c
			}
			if !ok {
				t.Errorf("%s calls a.%s: a root path that can stop the agent must pass the hold check (holdDefers) first", c, callee)
			}
		}
		if len(callers[callee]) == 0 {
			t.Errorf("no caller of a.%s found; the guard is reading the wrong thing", callee)
		}
	}
	if runLocked == nil {
		t.Fatal("runLocked not found")
	}
	// In runLocked, the hold check comes before every step that changes
	// the box for this request.
	pos := map[string]token.Pos{}
	ast.Inspect(runLocked.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "a" {
					if _, seen := pos[sel.Sel.Name]; !seen {
						pos[sel.Sel.Name] = call.Pos()
					}
				}
			}
		}
		return true
	})
	for _, step := range []string{"beginGuard", "stageCandidate", "install", "migrateSandboxDirectories"} {
		if pos[step] == 0 || pos["holdDefers"] == 0 || pos[step] < pos["holdDefers"] {
			t.Errorf("runLocked: a.%s is not after the hold check", step)
		}
	}
}

// TestAgentAsksAgainAtTheNormalCadenceAfterAHold: root's "held" is not a
// failure. The agent grows no backoff, keeps its deadline and its request,
// and re-touches the marker on the minute (#1442 round 3, ruling 2).
func TestAgentAsksAgainAtTheNormalCadenceAfterAHold(t *testing.T) {
	h := newHoldLegFixture(t, "box-1")
	ctx := context.Background()
	h.promoteAt(t, time.Date(2026, 9, 6, 9, 0, 0, 0, time.UTC), 0)
	h.leg.observe(ctx)
	h.leg.tick(ctx, h.now)
	h.leg.tick(ctx, h.now.Add(2*time.Second))
	r := h.request()
	if r == nil {
		t.Fatal("no request")
	}
	deadline := h.leg.pending.deadline
	os.MkdirAll(systemRootDir(h.opt), 0o755)
	writeJSONDurable(filepath.Join(systemRootDir(h.opt), "result.json"),
		systemResult{Channel: "stable", Version: "v2", PromotedAt: r.PromotedAt, Outcome: systemOutcomeHeld, Reason: "held until later", At: h.now.Add(3 * time.Second)}, 0o644)
	marker := filepath.Join(h.dd, systemRequestMarker)
	first, _ := os.ReadFile(marker) // the touch writes its own time into the marker
	h.leg.tick(ctx, h.now.Add(5*time.Second))
	h.leg.tick(ctx, h.now.Add(70*time.Second))
	if h.leg.backoff != 0 || !h.leg.backoffUntil.IsZero() || !h.leg.pending.deadline.Equal(deadline) || !h.leg.pending.requested {
		t.Fatalf("after held: backoff %v until %v, deadline %v (was %v), requested %v: a hold is not a failure",
			h.leg.backoff, h.leg.backoffUntil, h.leg.pending.deadline, deadline, h.leg.pending.requested)
	}
	later, _ := os.ReadFile(marker)
	if len(first) == 0 || string(later) == string(first) {
		t.Fatal("did not ask root again on the minute after a held answer")
	}
}

// TestHoldDuringTheDownloadIsStoppedByRootOnTheProductionTick drives the
// real fast tick: a hold lands and the serial moves while the box
// downloads, the next tick falls inside the full-pass clamp (so no observe
// runs) and the agent asks root on its stale view. Root, reading the
// pointer itself, holds the box: nothing is installed. The same with the
// agent's pointer read failing past the clamp (#1442 round 3, ruling 5).
func TestHoldDuringTheDownloadIsStoppedByRootOnTheProductionTick(t *testing.T) {
	for _, failRead := range []bool{false, true} {
		name := "clamp deferral"
		if failRead {
			name = "failed pointer read"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			f, _ := applyHappy(t)
			f.a.holdFleet, f.a.holdLabel = "fleet-a", "box-1"
			// The agent has not asked yet: applyHappy's request and cache go.
			os.Remove(systemRequestPath(f.a.dataDir))
			os.RemoveAll(filepath.Dir(systemCachePath(f.a.dataDir, "v2")))
			fx := newFastFixture(t)
			fx.store, fx.pub, fx.priv = f.store, f.pub, f.priv
			fx.optDir = f.a.optDir
			agentStore := &flakyPointerStore{Store: f.store}
			getenv := func(k string) string {
				switch k {
				case systemChannelEnv:
					return "stable"
				case "CARLOS_FLEET":
					return "fleet-a"
				case "CARLOS_FLEET_BOX":
					return "box-1"
				}
				return ""
			}
			leg := systemLegForPreparation(agentStore, f.pub, getenv, f.a.dataDir, f.a.optDir)
			leg.build, leg.platform = "v1", "linux-arm64"
			leg.logf = t.Logf
			clock := f.now
			leg.now = func() time.Time { return clock }
			real := leg.fetchTo
			leg.fetchTo = func(ctx context.Context, key, dst, sha string) error {
				holdOnApply(t, f, time.Hour) // the operator's hold, mid-download
				release.BumpSerial(ctx, f.store, f.now)
				return real(ctx, key, dst, sha)
			}
			d := fx.deps(nil)
			d.systemLeg = leg
			t0 := f.now
			fastTick(ctx, d, t0) // boot seed
			release.BumpSerial(ctx, f.store, t0)
			clock = t0.Add(10 * time.Second)
			fastTick(ctx, d, clock)          // the promote's serial move: observe, then the download
			next := t0.Add(12 * time.Second) // inside the clamp: the hold's serial move waits
			if failRead {
				agentStore.fail = true
				next = t0.Add(16 * time.Second) // past the clamp, but the pointer read fails
			}
			clock = next
			fastTick(ctx, d, next)
			clock = next.Add(2 * time.Second)
			fastTick(ctx, d, clock)
			if readJSONFile(systemRequestPath(f.a.dataDir), &systemRequest{}) != nil {
				t.Fatal("the agent did not ask root: this test no longer reaches the case it is for")
			}
			if err := f.a.Run(ctx, false); err != nil {
				t.Fatal(err)
			}
			if r := f.result(); r == nil || r.Outcome != systemOutcomeHeld {
				t.Fatalf("root's answer = %+v, want held", r)
			}
			if bin, _ := os.ReadFile(systemBinaryPath(f.a.optDir)); !strings.Contains(string(bin), "carlos v1") {
				t.Fatal("a held box was installed")
			}
		})
	}
}

// flakyPointerStore fails the system pointer's reads while fail is set.
type flakyPointerStore struct {
	release.Store
	fail bool
}

func (s *flakyPointerStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if s.fail && strings.HasPrefix(key, "control/system/") {
		return nil, "", context.DeadlineExceeded
	}
	return s.Store.Get(ctx, key)
}
