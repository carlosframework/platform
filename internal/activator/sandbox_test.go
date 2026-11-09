package activator

import (
	"context"
	"errors"
	"fmt"
	"github.com/carlosframework/platform/internal/provision"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

type sandboxAnswerControl struct {
	*fakeControl
	answer instancectl.StartResponse
}

func (c sandboxAnswerControl) Start(context.Context, string, instancectl.Role, int64) (instancectl.StartResponse, error) {
	return c.answer, nil
}

func TestSandboxStartResponseBinding(t *testing.T) {
	for _, bad := range []string{"", "native", "wrong-host", "malformed", "wrong-mode"} {
		t.Run(bad, func(t *testing.T) {
			b, rt := nestedBackend(t, &fakeControl{}, &fakeUnit{})
			rt.Host = "bright-otter-42.ex.co"
			rt.Account, rt.App = "bab", "tmp-demo-bright-otter-42"
			rt.Provisioned, rt.Region, rt.Assigned = true, "fleet/demo", "demo-1"
			rt.DemoID, rt.DemoHost, rt.DemoLifetime = "AAAAAAAAAAAAAAAAAAAAAA", rt.Host, "life-1"
			rt.DemoExpiresAt = time.Now().Add(time.Hour).Unix()
			rt.DBPath = provision.NestedDBPath(b.DataDir, rt.Host)
			rt.Socket = filepath.Join(b.RunDirOverride, "instances", rt.Host, "app.sock")
			stageLive(t, b, rt.Host, "v1")
			b.SandboxEffective = execsandbox.EffectiveGVisor
			answer := instancectl.StartResponse{Unit: instancectl.GVisorUnitName(rt.Host), Sandbox: execsandbox.EffectiveGVisor, InvocationID: "started"}
			switch bad {
			case "":
				answer.Unit = ""
			case "native":
				answer.Unit = instancectl.UnitName(instancectl.RoleRun, rt.Host)
			case "wrong-host":
				answer.Unit = instancectl.GVisorUnitName("other.example")
			case "malformed":
				answer.Unit += "/../../other"
			case "wrong-mode":
				answer.Sandbox = execsandbox.EffectiveSystemd
			}
			b.Control = sandboxAnswerControl{fakeControl: &fakeControl{}, answer: answer}
			if p, err := b.newUnitProcFor(rt, instancectl.RoleRun, 0, b.pathsFor(rt), answer, nil, nil); err == nil || p != nil {
				t.Fatal("constructed a guessed handle")
			}
			p, _, err := b.spawnUnitFrom(context.Background(), rt, rt.Socket, 0, nil, cgroup.Limit{})
			if p != nil || !errors.Is(err, execsandbox.ErrMismatch) || !legacyStartMayRun(err) {
				t.Fatalf("start: %v, %v", p, err)
			}
			// Exercise the real wake cleanup with this exact start error. A
			// successful fence clears the queued writer before lease release.
			for _, proofFails := range []bool{false, true} {
				a, backend, _, reg := testActivator(t, time.Minute)
				defer reg.Close()
				backend.startErr, backend.queuedJobs = err, 1
				if proofFails {
					backend.legacyStopErr = errors.New("proof unavailable")
				}
				_, _ = a.beginRequest(context.Background(), testRoute("binding.example"))
				backend.mu.Lock()
				stops, released := backend.legacyStops, backend.releases
				for _, queued := range backend.queuedAtRelease {
					if queued != 0 {
						t.Error("lease released before fenced cleanup")
					}
				}
				backend.mu.Unlock()
				if stops == 0 || proofFails && released != 0 || !proofFails && released == 0 {
					t.Fatalf("cleanup: stops=%d releases=%d proofFails=%v", stops, released, proofFails)
				}
			}
		})
	}
}

func TestAgentSandboxNoNativeSpawn(t *testing.T) {
	ctx := context.Background()
	b := testExecBackend(t)
	b.SandboxEffective = execsandbox.EffectiveGVisor
	rt := registry.Route{Host: "demo.example", DemoID: "demo", Kind: "instance"}
	calls := 0
	build := func() *exec.Cmd { calls++; return exec.Command("must-not-run") }
	u := &UnitBackend{SandboxEffective: execsandbox.EffectiveGVisor, Systemctl: func(context.Context, string, string) error { calls++; return nil }}
	split := &SplitBackend{Exec: b, Unit: u}
	unitRow := rt
	unitRow.Backing = registry.BackingUnit
	checks := map[string]func() error{
		"Start":          func() error { _, _, e := b.Start(ctx, rt); return e },
		"StartGen":       func() error { _, _, e := b.StartGen(ctx, rt, 1, true); return e },
		"StartGenExe":    func() error { _, _, e := b.StartGenExe(ctx, rt, 1, true, release.StagedIdentity{}); return e },
		"StartStaged":    func() error { _, _, e := b.StartStaged(ctx, rt, Gen{N: 1}); return e },
		"startChildAt":   func() error { _, _, e := b.startChildAt(ctx, rt, "", 0, "", "", cgroup.Limit{}); return e },
		"spawnChildFrom": func() error { _, _, e := b.spawnChildFrom(ctx, rt, "", 0, "", "", cgroup.Limit{}); return e },
		"Seed":           func() error { return b.Seed(ctx, rt) },
		"SeedExe":        func() error { return b.SeedExe(ctx, rt, release.StagedIdentity{}) },
		"seedChild":      func() error { return b.seedChild(ctx, rt, "", cgroup.Limit{}) },
		"Sidecar":        func() error { _, e := b.StartSidecar(ctx, rt); return e },
		"sidecar child":  func() error { _, e := b.startSidecarChildFrom(ctx, rt, "bad"); return e },
		"Cmd":            func() error { _, e := b.StartCmd(ctx, rt, CmdSpec{}); return e },
		"TTY":            func() error { _, e := b.StartCmd(ctx, rt, CmdSpec{TTY: &TTYSpec{}}); return e },
		"primitive":      func() error { _, _, e := b.spawnInCgroupGated(rt, cgroup.Limit{}, build, nil); return e },
		"child primitive": func() error {
			_, _, e := b.spawnInCgroupAtTier(rt, "gen-1", true, cgroup.Limit{}, build, nil)
			return e
		},
		"unit":             func() error { _, _, e := u.Start(ctx, unitRow); return e },
		"unit primitive":   func() error { return u.systemctl(ctx, "start", UnitName(rt.Host)) },
		"unit restart":     func() error { return u.systemctl(ctx, "restart", UnitName(rt.Host)) },
		"split":            func() error { _, _, e := split.Start(ctx, unitRow); return e },
		"split generation": func() error { _, _, e := split.StartGen(ctx, unitRow, 1, true); return e },
	}
	for name, check := range checks {
		t.Run(name, func(t *testing.T) {
			if e := check(); !errors.Is(e, execsandbox.ErrUnsupported) && !errors.Is(e, execsandbox.ErrRole) {
				t.Fatalf("gate: %v", e)
			}
			if calls != 0 {
				t.Fatalf("spawned %d", calls)
			}
		})
	}
	b.SandboxConfigErr = execsandbox.ErrConfig
	if _, _, err := b.spawnInCgroupGated(rt, cgroup.Limit{}, build, nil); !errors.Is(err, execsandbox.ErrConfig) {
		t.Fatal(err)
	}
}

func TestAgentSandboxRetainsRootIdentity(t *testing.T) {
	u := &fakeUnit{}
	u.set("active", "inv", true, true)
	ctl := &fakeControl{stopHook: func(string, instancectl.Role) { u.set("inactive", "inv", false, false) }}
	b, rt := nestedBackend(t, ctl, u)
	b.SandboxEffective = execsandbox.EffectiveGVisor
	got := instancectl.StartResponse{Unit: instancectl.GVisorUnitName(rt.Host), Sandbox: execsandbox.EffectiveGVisor, InvocationID: "inv"}
	b.UnitState = func(ctx context.Context, unit string) (string, string, error) {
		if unit != got.Unit {
			t.Errorf("observed %s", unit)
		}
		return u.state(ctx, unit)
	}
	b.CgroupEvents = func(slice, unit string) (bool, bool, error) {
		if unit != got.Unit {
			t.Errorf("read %s", unit)
		}
		return u.events(slice, unit)
	}
	p, err := b.newUnitProcFor(rt, instancectl.RoleRun, 0, b.pathsFor(rt), got, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	name, family := p.UnitIdentity()
	if name != got.Unit || family != execsandbox.FamilyGVisor {
		t.Fatalf("identity: %s %s", name, family)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := p.Stop(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestAgentSandboxStagedZeroRefused(t *testing.T) {
	b, rt := nestedBackend(t, &fakeControl{}, &fakeUnit{})
	rt.DemoID = "marked"
	b.SandboxEffective = execsandbox.EffectiveGVisor
	if _, _, err := b.StartStaged(context.Background(), rt, Gen{}); !errors.Is(err, execsandbox.ErrRole) {
		t.Fatalf("staged zero: %v", err)
	}
}

func TestAgentSandboxNestedDemoStillRefusesDirectPrimitives(t *testing.T) {
	b, rt := nestedBackend(t, &fakeControl{}, &fakeUnit{})
	b.SandboxEffective = execsandbox.EffectiveGVisor
	rt.DemoID = "AAAAAAAAAAAAAAAAAAAAAA"
	if err := b.sandboxLaunch(rt, "run", 0, true); err != nil {
		t.Fatal("outer launch did not pass", err)
	}
	calls := 0
	build := func() *exec.Cmd { calls++; return exec.Command("must-not-run") }
	_, _, a := b.spawnChildFrom(context.Background(), rt, rt.Socket, 0, "", "", cgroup.Limit{})
	_, _, d := b.spawnInCgroupGated(rt, cgroup.Limit{}, build, nil)
	_, _, c := b.spawnInCgroupAtTier(rt, "role-run", true, cgroup.Limit{}, build, nil)
	for _, err := range []error{a, d, c} {
		if !errors.Is(err, execsandbox.ErrUnsupported) {
			t.Fatal(err)
		}
	}
	if calls != 0 {
		t.Fatal("direct spawn reached", calls)
	}
}

type missingWorkerIdentityControl struct{ *fakeControl }

func (c missingWorkerIdentityControl) StartRootfsWorker(context.Context, string, string, int64, instancectl.StagedImage) (instancectl.StartResponse, error) {
	return instancectl.StartResponse{}, errors.New("lost response")
}

func TestSandboxStartResponseBindingRootfsWorker(t *testing.T) {
	b, ctl, rt, _ := newWorkerBackend(t)
	b.Control = missingWorkerIdentityControl{ctl}
	p, err := b.LaunchRootfsWorker(context.Background(), rt, "jobs", stagedWorkerGen(t, b, rt), &fakeProc{})
	if err == nil || p == nil {
		t.Fatalf("uncertain worker: %T %v", p, err)
	}
	if _, ok := p.(*unitProc); ok {
		t.Fatal("made an observed handle without root identity")
	}
	ctl.setStopRootfsErr(errors.New("proof unavailable"))
	if err := p.Stop(context.Background()); err == nil || p.Exited() {
		t.Fatal("lost the unproven worker cleanup")
	}
	ctl.setStopRootfsErr(nil)
	if err := p.Stop(context.Background()); err != nil || !p.Exited() {
		t.Fatalf("worker cleanup %v", err)
	}
}

func TestGVisorStopProofFailureKeepsObservedHandleUnproven(t *testing.T) {
	u := &fakeUnit{}
	u.set("inactive", "inv", false, false)
	ctl := &fakeControl{stopErr: errors.New("sibling proof unavailable")}
	b, rt := nestedBackend(t, ctl, u)
	b.SandboxEffective = execsandbox.EffectiveGVisor
	p, err := b.newUnitProcFor(rt, instancectl.RoleRun, 0, b.pathsFor(rt), instancectl.StartResponse{Unit: instancectl.GVisorUnitName(rt.Host), Sandbox: execsandbox.EffectiveGVisor, InvocationID: "inv"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.done:
	case <-time.After(time.Second):
		t.Fatal("observer did not finish")
	}
	if err = p.Stop(context.Background()); err == nil {
		t.Fatal("missing sibling proof accepted")
	}
	if p.Exited() {
		t.Fatal("observer exit erased the failed root proof; lease could be released")
	}
	ctl.mu.Lock()
	ctl.stopErr = nil
	ctl.mu.Unlock()
	if err = p.Stop(context.Background()); err != nil || !p.Exited() {
		t.Fatalf("retry %v, exited=%v", err, p.Exited())
	}
}

type sandboxLifecycleControl struct {
	fakeGenControl
	start func() (instancectl.StartResponse, error)
}

func (c sandboxLifecycleControl) Start(context.Context, string, instancectl.Role, int64) (instancectl.StartResponse, error) {
	return c.start()
}

func TestGVisorSwapUsesOriginalRun(t *testing.T) {
	t.Setenv("CARLOS_SWAP", "overlap")
	u := &fakeUnit{}
	ctl := &fakeControl{}
	b, rt := nestedBackend(t, ctl, u)
	rt.Host = "bright-otter-42.ex.co"
	rt.Account, rt.App = "bab", "tmp-demo-bright-otter-42"
	rt.Provisioned, rt.Region, rt.Assigned = true, "fleet/demo", "demo-1"
	rt.DemoID, rt.DemoHost, rt.DemoLifetime = "AAAAAAAAAAAAAAAAAAAAAA", rt.Host, "life-1"
	rt.DemoExpiresAt = time.Now().Add(time.Hour).Unix()
	rt.DBPath = provision.NestedDBPath(b.DataDir, rt.Host)
	rt.Socket = filepath.Join(b.RunDirOverride, "instances", rt.Host, "app.sock")
	b.SandboxEffective = execsandbox.EffectiveGVisor
	// host.TestGVisorSwapUsesOriginalRun proves swapArming keeps both switches
	// off even with CARLOS_SWAP=overlap. Exercise the resulting backend path.
	b.GenContainment = false
	stageLive(t, b, rt.Host, "v1")
	var events []string
	var closeServer func()
	running, starts := false, 0
	b.Control = sandboxLifecycleControl{fakeGenControl: fakeGenControl{ctl}, start: func() (instancectl.StartResponse, error) {
		if running {
			return instancectl.StartResponse{}, execsandbox.ErrOverlap
		}
		starts++
		inv := fmt.Sprintf("inv%d", starts)
		events = append(events, "bundle "+inv, "start "+inv)
		running = true
		u.set("active", inv, true, true)
		closeServer = serveOK(t, rt.Socket)
		return instancectl.StartResponse{Unit: instancectl.GVisorUnitName(rt.Host), Sandbox: execsandbox.EffectiveGVisor, InvocationID: inv}, nil
	}}
	ctl.stopHook = func(string, instancectl.Role) {
		if closeServer != nil {
			closeServer()
			closeServer = nil
		}
		running = false
		u.set("inactive", fmt.Sprintf("inv%d", starts), false, false)
		events = append(events, "stop proof")
	}
	t.Cleanup(func() {
		if closeServer != nil {
			closeServer()
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p, first, err := b.StartGen(ctx, rt, 11, false)
	if err != nil || first.N != 0 {
		t.Fatalf("first start: %+v %v", first, err)
	}
	old := p.(*unitProc)
	if err = p.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	stageLive(t, b, rt.Host, "v2")
	p, second, err := b.StartGen(ctx, rt, 12, false)
	if err != nil || second.N != 0 {
		t.Fatalf("second start: %+v %v", second, err)
	}
	if old.invocation != "inv1" || p.(*unitProc).invocation != "inv2" {
		t.Fatal("retained invocation changed before successful replacement")
	}
	if got := fmt.Sprint(events); got != "[bundle inv1 start inv1 stop proof bundle inv2 start inv2]" {
		t.Fatal(got)
	}
	for _, call := range ctl.callList() {
		if len(call) >= 8 && call[:8] == "startgen" {
			t.Fatal("generation submitted", call)
		}
	}
	if err = p.Stop(ctx); err != nil {
		t.Fatal(err)
	}
}

type unreachableStopControl struct {
	*fakeControl
	onFailure func()
}

func (c *unreachableStopControl) Stop(ctx context.Context, host string, role instancectl.Role) error {
	err := c.fakeControl.Stop(ctx, host, role)
	if c.onFailure != nil {
		c.onFailure()
	}
	return err
}

func TestUnitProcStopUnreachableControlByFamily(t *testing.T) {
	for _, family := range []string{"native", "handle-gvisor", "backend-gvisor"} {
		for _, exited := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/exited=%v", family, exited), func(t *testing.T) {
				ctl := &unreachableStopControl{fakeControl: &fakeControl{stopErr: errors.New("control unreachable")}}
				b := &ExecBackend{Control: ctl}
				p := &unitProc{b: b, rt: registry.Route{Host: "demo.example"}, role: instancectl.RoleRun, done: make(chan struct{})}
				if family == "handle-gvisor" {
					p.sandbox = execsandbox.EffectiveGVisor
				}
				if family == "backend-gvisor" {
					b.SandboxEffective = execsandbox.EffectiveGVisor
				}
				p.exited.Store(exited)
				if exited {
					close(p.done)
				} else {
					// The observer sees exit while control is unreachable. Native
					// Stop must still wait for done after its failed request.
					ctl.onFailure = func() { p.exited.Store(true); close(p.done) }
				}
				err := p.Stop(context.Background())
				if family == "native" {
					if err != nil || p.stopUnproven.Load() {
						t.Fatalf("native Stop=%v unproven=%v", err, p.stopUnproven.Load())
					}
					want := 1
					if exited {
						want = 0
					}
					if len(ctl.calls) != want {
						t.Fatalf("calls=%v want %d", ctl.calls, want)
					}
					if !p.Exited() {
						t.Fatal("native observed exit changed")
					}
				} else if !errors.Is(err, ErrStillRunning) || p.Exited() || len(ctl.calls) != 1 {
					t.Fatalf("gvisor Stop=%v exited=%v calls=%v", err, p.Exited(), ctl.calls)
				}
			})
		}
	}
}
