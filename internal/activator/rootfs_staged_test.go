package activator

// Rootfs apps Plan 3 Task N1: a rootfs row swaps, holds and takes a
// planned wake. The Service tests drive the real Service.Swap and
// spawnPlanned over the real ExecBackend's StartStaged and KillGen (the
// swap fixture's fakes stand in only for the lease, the restore, the
// parent raise and the switch), with root played by fakeControl through
// its RootfsControl half.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// stagedRootfsCtl is fakeControl with each rootfs generation a unit of its
// own: StartRootfs makes generation n's unit active and populated
// (invocation inv-<n>) and then runs serve, where the web process would
// bind its socket; StopRootfs leaves the unit it stops inactive and empty.
// No binary unit exists in any answer.
type stagedRootfsCtl struct {
	*fakeControl
	umu    sync.Mutex
	units  map[string][3]string // unit -> ActiveState, InvocationID, "populated" or ""
	starts []stagedRootfsStart
	serve  func(gen uint64, img instancectl.StagedImage)
	// workerStopErr, when set, is what a worker's StopRootfs answers (a
	// stop root could not prove), leaving its unit as it was; every other
	// stop is unaffected (Group W).
	workerStopErr error
	workerStarts  int
}

type stagedRootfsStart struct {
	gen       uint64
	memoryMax int64
	img       instancectl.StagedImage
}

func (c *stagedRootfsCtl) StartRootfs(ctx context.Context, host string, gen uint64, max int64, img instancectl.StagedImage) (instancectl.StartResponse, error) {
	if _, err := c.fakeControl.StartRootfs(ctx, host, gen, max, img); err != nil {
		return instancectl.StartResponse{Unit: rootfsTestUnit(host, gen), Sandbox: "systemd", InvocationID: ""}, err
	}
	inv := fmt.Sprintf("inv-%d", gen)
	c.umu.Lock()
	c.units[instancectl.RootfsGenUnitName(host, gen)] = [3]string{"active", inv, "populated"}
	c.starts = append(c.starts, stagedRootfsStart{gen: gen, memoryMax: max, img: img})
	serve := c.serve
	c.umu.Unlock()
	if serve != nil {
		serve(gen, img)
	}
	return instancectl.StartResponse{Unit: rootfsTestUnit(host, gen), Sandbox: "systemd", InvocationID: inv}, nil
}

func (c *stagedRootfsCtl) StopRootfs(ctx context.Context, host string, role instancectl.Role, gen uint64, worker string, kill bool) error {
	if err := c.fakeControl.StopRootfs(ctx, host, role, gen, worker, kill); err != nil {
		return err
	}
	c.umu.Lock()
	werr := c.workerStopErr
	c.umu.Unlock()
	if role == instancectl.RoleWorker && werr != nil {
		return werr
	}
	unit := instancectl.RootfsUnitName(role, host)
	switch {
	case gen != 0:
		unit = instancectl.RootfsGenUnitName(host, gen)
	case role == instancectl.RoleWorker:
		unit = instancectl.WorkerUnitName(host, worker)
	}
	c.umu.Lock()
	if u, ok := c.units[unit]; ok {
		c.units[unit] = [3]string{"inactive", u[1], ""}
	}
	c.umu.Unlock()
	return nil
}

func (c *stagedRootfsCtl) state(_ context.Context, unit string) (string, string, error) {
	c.umu.Lock()
	defer c.umu.Unlock()
	if u, ok := c.units[unit]; ok {
		return u[0], u[1], nil
	}
	return "inactive", "", nil
}

func (c *stagedRootfsCtl) events(_ string, unit string) (bool, bool, error) {
	c.umu.Lock()
	defer c.umu.Unlock()
	u, ok := c.units[unit]
	return ok, ok && u[2] == "populated", nil
}

func (c *stagedRootfsCtl) setServe(f func(gen uint64, img instancectl.StagedImage)) {
	c.umu.Lock()
	c.serve = f
	c.umu.Unlock()
}

func (c *stagedRootfsCtl) started() []stagedRootfsStart {
	c.umu.Lock()
	defer c.umu.Unlock()
	return append([]stagedRootfsStart(nil), c.starts...)
}

// unitOf is generation gen's unit as the fake last left it.
func (c *stagedRootfsCtl) unitOf(host string, gen uint64) [3]string {
	c.umu.Lock()
	defer c.umu.Unlock()
	return c.units[instancectl.RootfsGenUnitName(host, gen)]
}

// newStagedRootfsRig is newRootfsBackend with generations contained and
// root played by stagedRootfsCtl, and the rootfs row.
func newStagedRootfsRig(t *testing.T) (*ExecBackend, *stagedRootfsCtl, registry.Route) {
	t.Helper()
	eb, fc := newRootfsBackend(t)
	eb.GenContainment = true
	c := &stagedRootfsCtl{fakeControl: fc, units: map[string][3]string{}}
	eb.Control = c
	eb.UnitState = c.state
	eb.CgroupEvents = c.events
	return eb, c, rootfsRoute(eb)
}

// serveVersions binds each started generation's socket when its image is
// one of versions, after delay; any other generation never answers.
func serveVersions(t *testing.T, eb *ExecBackend, rt registry.Route, delay time.Duration, versions ...string) func(uint64, instancectl.StagedImage) {
	return func(gen uint64, img instancectl.StagedImage) {
		for _, v := range versions {
			if img.Version == v {
				serveAfter(t, nestedGenSocketIn(eb.pathsFor(rt).runDir, gen), delay)
			}
		}
	}
}

// rootfsLaunch is launchBackend over the rootfs row, with KillGen the real
// backend's for every generation it started: the rootfs gen unit's kill
// and its cgroup proof (killFailedRootfsGen).
type rootfsLaunch struct{ *launchBackend }

func (b *rootfsLaunch) KillGen(ctx context.Context, _ registry.Route, n uint64) error {
	b.lmu.Lock()
	_, ours := b.procs[n]
	b.lmu.Unlock()
	if !ours {
		return nil // the fixture's fake incumbent
	}
	return b.eb.KillGen(ctx, b.rt, n)
}

// rootfsStartable is the real backend's early gates (Plan 3 Task 7), over
// the rig's own row, as KillGen is.
func (b *rootfsLaunch) rootfsStartable(ctx context.Context, _ registry.Route) error {
	return b.eb.rootfsStartable(ctx, b.rt)
}

func newRootfsLaunch(t *testing.T, fb *fakeSwapBackend) (*rootfsLaunch, *stagedRootfsCtl) {
	t.Helper()
	eb, ctl, rt := newStagedRootfsRig(t)
	lb := &rootfsLaunch{&launchBackend{fakeSwapBackend: fb, procs: map[uint64]Proc{}, eb: eb, rt: rt}}
	t.Cleanup(lb.stopAll)
	return lb, ctl
}

// rootfsSwapFixture is the swap fixture on a rootfs row: the activator's
// row has the runtime, StartStaged and KillGen are the real backend's, the
// attempt's build is v2 staged as root stages an image, and every health
// check is the real one.
func rootfsSwapFixture(t *testing.T, mode SwapMode) (*swapFixture, *rootfsLaunch, *stagedRootfsCtl, Attempt) {
	t.Helper()
	f := newSwapFixture(t)
	lb, ctl := newRootfsLaunch(t, f.b)
	f.a.backend = lb
	f.a.genHealth = nil
	f.a.mu.Lock()
	f.a.entries[f.host].route.Runtime = registry.RuntimeRootfsV1
	f.a.mu.Unlock()
	armRootfsForTest(f.a)
	id := stagedRootfsIdentity(t, lb.eb, "v2")
	at := f.attempt(mode)
	at.StagedPath, at.Digest = id.StagedPath, id.Digest
	return f, lb, ctl, at
}

// rootfsPlanned is a Service whose every wake is plan, over b, on a rootfs
// row whose socket and database are the test's own; every health check is
// the real one.
func rootfsPlanned(t *testing.T, b Backend, plan WakePlan, runtime string) (*Service, registry.Route, *genLog) {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	a := New(Config{Bucket: "test-bucket", Idle: time.Hour}, b, reg)
	a.gens = true
	armRootfsForTest(a)
	evs := &genLog{}
	a.OnGen = evs.add
	a.Planner = func(context.Context, registry.Route) WakePlan { return plan }
	t.Cleanup(func() { a.Shutdown(context.Background()) })
	dir := t.TempDir()
	rt := testRoute("one.example.com")
	rt.Socket, rt.DBPath, rt.Runtime = filepath.Join(dir, "app.sock"), filepath.Join(dir, "app.db"), runtime
	return a, rt, evs
}

func shrinkHealthBounds(t *testing.T, binary, rootfs, floor time.Duration) {
	t.Helper()
	b, r, f := spawnHealthTimeout, rootfsHealthTimeout, firstWakeMinVerdict
	spawnHealthTimeout, rootfsHealthTimeout, firstWakeMinVerdict = binary, rootfs, floor
	t.Cleanup(func() { spawnHealthTimeout, rootfsHealthTimeout, firstWakeMinVerdict = b, r, f })
}

// noBinaryStart fails t if root was asked for any binary unit's start.
func noBinaryStart(t *testing.T, ctl *stagedRootfsCtl) {
	t.Helper()
	noCallStarts(t, ctl.fakeControl, "start ", "startgen", "startexe", "cmd ", "seed ")
}

// onlyStart is the one rootfs start root was asked for, which must name
// id's image with web.
func onlyStart(t *testing.T, ctl *stagedRootfsCtl, id release.StagedIdentity) stagedRootfsStart {
	t.Helper()
	starts := ctl.started()
	if len(starts) != 1 {
		t.Fatalf("root was asked for %d rootfs starts (%+v), want 1; calls:\n%s", len(starts), starts, ctl.joined())
	}
	s := starts[0]
	if s.img.Path != id.StagedPath || s.img.Digest != id.Digest || s.img.Version != id.Version || s.img.Process != release.ProcessWeb || len(s.img.Argv) != 0 {
		t.Fatalf("root was asked for %+v, want %s's image %s (digest %s) with web", s.img, id.Version, id.StagedPath, id.Digest)
	}
	return s
}

func TestOverlapSwapStartsTheRootfsGeneration(t *testing.T) {
	f, lb, ctl, at := rootfsSwapFixture(t, ModeOverlap)
	ctl.setServe(serveVersions(t, lb.eb, lb.rt, 0, "v2"))
	res := f.a.Swap(context.Background(), at, f.newest)
	if res.Outcome != SwapDone {
		t.Fatalf("Swap = %+v, want done; calls:\n%s", res, ctl.joined())
	}
	s := onlyStart(t, ctl, release.StagedIdentity{Version: "v2", StagedPath: at.StagedPath, Digest: at.Digest})
	noBinaryStart(t, ctl)
	g, members := f.a.genStateForTest(f.host)
	if g.N != s.gen || g.N == f.incumbent.N || g.Build != "v2" || g.StagedPath != at.StagedPath || g.Digest != at.Digest || len(members) != 0 {
		t.Fatalf("current %+v, members %v: want generation %d of v2 serving", g, members, s.gen)
	}
	if want := nestedGenSocketIn(lb.eb.pathsFor(lb.rt).runDir, s.gen); g.Socket != want {
		t.Fatalf("the generation's socket is %q, want %q", g.Socket, want)
	}
}

func TestHoldSwapStartsTheRootfsGeneration(t *testing.T) {
	f, lb, ctl, at := rootfsSwapFixture(t, ModeHold)
	ctl.setServe(serveVersions(t, lb.eb, lb.rt, 0, "v2"))
	res := f.a.Swap(context.Background(), at, f.newest)
	if res.Outcome != SwapDone || !res.Executed {
		t.Fatalf("Swap = %+v, want done and executed; calls:\n%s", res, ctl.joined())
	}
	s := onlyStart(t, ctl, release.StagedIdentity{Version: "v2", StagedPath: at.StagedPath, Digest: at.Digest})
	noBinaryStart(t, ctl)
	if g, _ := f.a.genStateForTest(f.host); g.N != s.gen || g.Build != "v2" || g.StagedPath != at.StagedPath {
		t.Fatalf("current %+v, want the pinned generation %d of v2", g, s.gen)
	}
}

func TestPlannedWakeStartsTheRootfsGeneration(t *testing.T) {
	lb, ctl := newRootfsLaunch(t, &fakeSwapBackend{fakeBackend: &fakeBackend{}})
	next, good := stagedRootfsIdentity(t, lb.eb, "v2"), stagedRootfsIdentity(t, lb.eb, "v3")
	ctl.setServe(serveVersions(t, lb.eb, lb.rt, 0, "v2"))
	a, rt, evs := rootfsPlanned(t, lb, WakePlan{Boot: next, Mode: ModeOverlap, FirstWake: true, Fallback: &good}, registry.RuntimeRootfsV1)
	done, err := a.beginRequest(context.Background(), rt)
	if err != nil {
		t.Fatalf("the planned wake: %v; calls:\n%s", err, ctl.joined())
	}
	done()
	s := onlyStart(t, ctl, next)
	noBinaryStart(t, ctl)
	// Current hides a first wake under observation; the entry's own
	// generation is what serves.
	if g, _ := a.genStateForTest(rt.Host); g.N != s.gen || g.Build != "v2" || g.StagedPath != next.StagedPath || g.Digest != next.Digest {
		t.Fatalf("serving %+v, want generation %d of v2", g, s.gen)
	}
	evs.wait(t, GenHealthy)
}

func TestStartStagedRefusesARootfsLiveLink(t *testing.T) {
	t.Parallel()
	eb, ctl, rt := newStagedRootfsRig(t)
	id := stagedRootfsIdentity(t, eb, "v2")
	for name, g := range map[string]Gen{
		"no staged path": {N: 7, Build: "v2"},
		"no digest":      {N: 7, Build: "v2", StagedPath: id.StagedPath},
		"no build":       {N: 7, StagedPath: id.StagedPath, Digest: id.Digest},
	} {
		_, p, err := eb.StartStaged(context.Background(), rt, g)
		if !errors.Is(err, errRootfsRefused) || p != nil {
			t.Errorf("%s: StartStaged = %v, %v; want a refusal and no process", name, p, err)
		}
		if v := verdictOf(err); v != gateNoOwnership {
			t.Errorf("%s: verdictOf = %d, want gateNoOwnership", name, v)
		}
	}
	if calls := ctl.callList(); len(calls) != 0 {
		t.Fatalf("root was asked %v for a staged start with no full identity", calls)
	}
}

// [Task 15 R1 3, INV-4] An HA-acquired rootfs row whose containment check
// refuses is a rootfs refusal: the swap abandons the attempt and nothing
// counts it against the build. A binary row keeps main's lease refusal.
func TestStartStagedHARefusalOfARootfsRowIsARootfsRefusal(t *testing.T) {
	t.Parallel()
	eb, ctl, rt := newStagedRootfsRig(t)
	id := stagedRootfsIdentity(t, eb, "v2")
	rt.Backing = registry.BackingUnit // haContained refuses a unit-backed row
	eb.haWakes.set(rt.Host, haWake{ha: true})
	_, p, err := eb.StartStaged(context.Background(), rt, Gen{N: 7, Build: "v2", StagedPath: id.StagedPath, Digest: id.Digest})
	if err == nil || p != nil {
		t.Fatalf("StartStaged = %v, %v; want a refusal and no process", p, err)
	}
	if !errors.Is(err, errRootfsRefused) {
		t.Fatalf("the HA refusal of a rootfs row is not a rootfs refusal: %v", err)
	}
	if v := verdictOf(err); v != gateNoOwnership {
		t.Errorf("verdictOf = %d, want gateNoOwnership", v)
	}
	if s := classifyStep(context.Background(), err); s != stepStale {
		t.Errorf("classifyStep = %d, want stepStale (abandoned, never a build failure)", s)
	}
	if residentFailure(err) {
		t.Error("residentFailure = true: the refusal counted against the resident")
	}
	if calls := ctl.callList(); len(calls) != 0 {
		t.Fatalf("root was asked %v for a start the HA gate refused", calls)
	}

	bin := rt
	bin.Runtime = ""
	_, _, err = eb.StartStaged(context.Background(), bin, Gen{N: 8, Build: "v2", StagedPath: id.StagedPath, Digest: id.Digest})
	var leaseRefused *errLeaseRefused
	if !errors.As(err, &leaseRefused) || errors.Is(err, errRootfsRefused) {
		t.Fatalf("a binary row's HA refusal = %v, want main's lease refusal, unmarked", err)
	}
}

func TestStartStagedKeepsTheGenerationsTier(t *testing.T) {
	t.Parallel()
	eb, ctl, rt := newStagedRootfsRig(t)
	id := stagedRootfsIdentity(t, eb, "v2")
	g, p, err := eb.StartStaged(context.Background(), rt, Gen{N: 7, Build: "v2", StagedPath: id.StagedPath, Digest: id.Digest})
	if err != nil {
		t.Fatalf("StartStaged: %v", err)
	}
	t.Cleanup(func() { p.Stop(context.Background()) }) //nolint:errcheck
	want := eb.GenTier(rt, "v2")
	if g.Tier != want || want.MemoryMax == 0 {
		t.Fatalf("the generation's tier is %+v, want GenTier's %+v", g.Tier, want)
	}
	if s := onlyStart(t, ctl, id); s.memoryMax != want.MemoryMax || s.gen != 7 {
		t.Fatalf("root was asked for generation %d memory_max=%d, want 7 at %d", s.gen, s.memoryMax, want.MemoryMax)
	}
}

// [census P1-1] A tier the caller chose is the one root is asked for: a
// swap that keeps the incumbent's larger tier (swapOverlap, while a shrink
// waits for a cold start) must not see its successor started at the
// smaller route-derived limit, and the generation records what root ran.
func TestStartStagedRootfsKeepsASuppliedTier(t *testing.T) {
	t.Parallel()
	eb, ctl, rt := newStagedRootfsRig(t)
	id := stagedRootfsIdentity(t, eb, "v2")
	derived := eb.GenTier(rt, "v2")
	chosen := cgroup.Limit{MemoryMax: derived.MemoryMax * 4}
	if derived.MemoryMax == 0 || chosen.MemoryMax <= derived.MemoryMax {
		t.Fatalf("rig: derived tier %+v, chosen %+v; want chosen larger", derived, chosen)
	}
	g, p, err := eb.StartStaged(context.Background(), rt, Gen{N: 7, Build: "v2", StagedPath: id.StagedPath, Digest: id.Digest, Tier: chosen})
	if err != nil {
		t.Fatalf("StartStaged: %v", err)
	}
	t.Cleanup(func() { p.Stop(context.Background()) }) //nolint:errcheck
	if g.Tier != chosen {
		t.Fatalf("the generation's tier is %+v, want the supplied %+v", g.Tier, chosen)
	}
	if s := onlyStart(t, ctl, id); s.memoryMax != chosen.MemoryMax || s.gen != 7 {
		t.Fatalf("root was asked for generation %d memory_max=%d, want 7 at the supplied %d (route-derived %d)", s.gen, s.memoryMax, chosen.MemoryMax, derived.MemoryMax)
	}
}

// [Astra R1 2] StartStaged's contract: the process comes back as soon as
// it runs, with the full identity on the Gen, and the caller does the one
// bounded health check. The 120 s bound is left as it is and the web never
// answers.
func TestStagedRootfsStartReturnsBeforeHealth(t *testing.T) {
	t.Parallel()
	eb, ctl, rt := newStagedRootfsRig(t)
	id := stagedRootfsIdentity(t, eb, "v2")
	id.Demand = "hold"
	began := time.Now()
	g, p, err := eb.StartStaged(context.Background(), rt, Gen{N: 9, Build: "v2", StagedPath: id.StagedPath, Digest: id.Digest, Demand: id.Demand})
	if err != nil || p == nil {
		t.Fatalf("StartStaged = %v, %v; want the running generation", p, err)
	}
	t.Cleanup(func() { p.Stop(context.Background()) }) //nolint:errcheck
	if took := time.Since(began); took > 5*time.Second {
		t.Fatalf("StartStaged took %v: it waited for health", took)
	}
	sock := nestedGenSocketIn(eb.pathsFor(rt).runDir, 9)
	if g.N != 9 || g.Socket != sock || g.Control != sock+".control" || g.Build != "v2" {
		t.Fatalf("Gen = %+v, want generation 9 on %s", g, sock)
	}
	got, err := stagedIdentityOf(g)
	if err != nil || got != id {
		t.Fatalf("stagedIdentityOf = %+v, %v; want %+v", got, err, id)
	}
	if up := p.(*unitProc); up.unit != instancectl.RootfsGenUnitName(rt.Host, 9) || p.Exited() {
		t.Fatalf("the handle watches %q (exited %v), want the running rootfs gen unit", up.unit, p.Exited())
	}
	onlyStart(t, ctl, id)
}

// [Astra R1 2] Through the real planned-wake wiring: B's web never
// answers, so the caller's health check fails it inside the rootfs bound;
// B's failure is recorded, its unit is killed and proven empty, and the
// good build boots in its place.
func TestUnhealthyRootfsPlannedWakeFailsB(t *testing.T) {
	shrinkHealthBounds(t, 30*time.Second, 300*time.Millisecond, 50*time.Millisecond)
	lb, ctl := newRootfsLaunch(t, &fakeSwapBackend{fakeBackend: &fakeBackend{}})
	next, good := stagedRootfsIdentity(t, lb.eb, "v2"), stagedRootfsIdentity(t, lb.eb, "v3")
	ctl.setServe(serveVersions(t, lb.eb, lb.rt, 0, "v3"))
	a, rt, evs := rootfsPlanned(t, lb, WakePlan{Boot: next, Mode: ModeOverlap, FirstWake: true, Fallback: &good}, registry.RuntimeRootfsV1)
	done, err := a.beginRequest(context.Background(), rt)
	if err != nil {
		t.Fatalf("the waiting request was not served by the good build: %v; calls:\n%s", err, ctl.joined())
	}
	done()
	ev := evs.wait(t, GenFellBack)
	if ev.Failed.Version != "v2" || ev.Gen.Build != "v3" {
		t.Fatalf("fallback event = %+v, want v2 failed and v3 serving", ev)
	}
	starts := ctl.started()
	if len(starts) != 2 || starts[0].img.Version != "v2" || starts[1].img.Version != "v3" {
		t.Fatalf("rootfs starts %+v, want v2 then v3", starts)
	}
	b := starts[0].gen
	ctl.mustHaveCallPrefix(t, fmt.Sprintf("stop-rootfs %s role=run gen=%d worker= kill=true", lb.rt.Host, b))
	if u := ctl.unitOf(lb.rt.Host, b); u[0] != "inactive" || u[2] != "" {
		t.Fatalf("B's unit is %v, want stopped and empty", u)
	}
	calls := ctl.callList()
	kill, second := -1, -1
	for i, c := range calls {
		if strings.HasPrefix(c, fmt.Sprintf("stop-rootfs %s role=run gen=%d", lb.rt.Host, b)) && kill < 0 {
			kill = i
		}
		if strings.HasPrefix(c, "start-rootfs") && strings.Contains(c, "version=v3") {
			second = i
		}
	}
	if kill < 0 || second < kill {
		t.Fatalf("the good build started before B's kill:\n%s", ctl.joined())
	}
	noBinaryStart(t, ctl)
	if g, ok := a.Current(rt.Host); !ok || g.Build != "v3" {
		t.Fatalf("Current = %+v %v, want the good build serving", g, ok)
	}
}

// [Astra R1 2] Through the real hold wiring: the pinned build's web never
// answers. The hold is down with execution evidence (the build ran), never
// a cancelled no-run, and its unit is stopped.
func TestUnhealthyRootfsHoldReportsDown(t *testing.T) {
	shrinkHealthBounds(t, 30*time.Second, 300*time.Millisecond, 50*time.Millisecond)
	f, lb, ctl, at := rootfsSwapFixture(t, ModeHold)
	began := time.Now()
	res := f.a.Swap(context.Background(), at, f.newest)
	if res.Outcome != SwapDown || !res.Executed {
		t.Fatalf("Swap = %+v, want down with execution evidence; calls:\n%s", res, ctl.joined())
	}
	if took := time.Since(began); took > 10*time.Second {
		t.Fatalf("the hold took %v: its health check was not the rootfs bound", took)
	}
	s := onlyStart(t, ctl, release.StagedIdentity{Version: "v2", StagedPath: at.StagedPath, Digest: at.Digest})
	waitFor(t, "the failed pinned generation's stop", func() bool {
		return strings.Contains(ctl.joined(), fmt.Sprintf("stop-rootfs %s role=run gen=%d", lb.rt.Host, s.gen))
	})
	noBinaryStart(t, ctl)
}

// [Astra R1 3] Every rootfs Gen carries the image root was asked for:
// the live-link start (StartGen) and the recorded image (StartGenExe).
func TestEveryRootfsGenCarriesItsIdentity(t *testing.T) {
	t.Parallel()
	t.Run("live link", func(t *testing.T) {
		eb, ctl, rt := newStagedRootfsRig(t)
		ctl.setServe(serveVersions(t, eb, rt, 0, "v1"))
		p, g, err := eb.StartGen(context.Background(), rt, 7, true)
		if err != nil {
			t.Fatalf("StartGen: %v", err)
		}
		t.Cleanup(func() { p.Stop(context.Background()) }) //nolint:errcheck
		img := ctl.started()[0].img
		if img.Version != "v1" || img.Path == "" || img.Digest == "" {
			t.Fatalf("root was asked for %+v", img)
		}
		want := release.StagedIdentity{Version: img.Version, StagedPath: img.Path, Digest: img.Digest}
		got, err := stagedIdentityOf(g)
		if err != nil || got != want || g.Tier != eb.GenTier(rt, "v1") {
			t.Fatalf("Gen %+v: stagedIdentityOf = %+v, %v; want %+v at GenTier", g, got, err, want)
		}
	})
	t.Run("recorded image", func(t *testing.T) {
		eb, ctl, rt := newStagedRootfsRig(t)
		ctl.setServe(serveVersions(t, eb, rt, 0, "v2"))
		id := stagedRootfsIdentity(t, eb, "v2")
		id.Demand = "hold"
		p, g, err := eb.StartGenExe(context.Background(), rt, 8, true, id)
		if err != nil {
			t.Fatalf("StartGenExe: %v", err)
		}
		t.Cleanup(func() { p.Stop(context.Background()) }) //nolint:errcheck
		if got, err := stagedIdentityOf(g); err != nil || got != id {
			t.Fatalf("stagedIdentityOf = %+v, %v; want %+v", got, err, id)
		}
	})
	t.Run("partial", func(t *testing.T) {
		if _, err := stagedIdentityOf(Gen{N: 3, Build: "v2", StagedPath: "/opt/carlos/versions/acme/shop/v2/rootfs.img"}); err == nil {
			t.Fatal("stagedIdentityOf accepted a Gen with no digest")
		}
	})
}

// [Astra R1 11] The caller's health window is the rootfs bound for a rootfs
// row and the binary bound for a binary row, through the real planned-wake
// and overlap wiring. The web first answers at 900 ms; the binary bound is
// 300 ms, the rootfs bound 2 s. healthBy is 30 s out and the verdict floor
// 100 ms, so the floor never decides.
func TestRootfsHealthWindowIsTheRootfsBound(t *testing.T) {
	shrinkHealthBounds(t, 300*time.Millisecond, 2*time.Second, 100*time.Millisecond)
	const answersAt = 900 * time.Millisecond
	t.Run("rootfs planned wake", func(t *testing.T) {
		lb, ctl := newRootfsLaunch(t, &fakeSwapBackend{fakeBackend: &fakeBackend{}})
		next, good := stagedRootfsIdentity(t, lb.eb, "v2"), stagedRootfsIdentity(t, lb.eb, "v3")
		ctl.setServe(serveVersions(t, lb.eb, lb.rt, answersAt, "v2", "v3"))
		a, rt, evs := rootfsPlanned(t, lb, WakePlan{Boot: next, Mode: ModeOverlap, FirstWake: true, Fallback: &good}, registry.RuntimeRootfsV1)
		done, err := a.beginRequest(context.Background(), rt)
		if err != nil {
			t.Fatalf("the planned wake: %v", err)
		}
		done()
		if g, _ := a.genStateForTest(rt.Host); g.Build != "v2" {
			t.Fatalf("serving %+v, want B", g)
		}
		evs.wait(t, GenHealthy)
		if k := evs.kinds(); len(k) != 1 {
			t.Fatalf("events %v, want B healthy alone", k)
		}
	})
	t.Run("rootfs overlap", func(t *testing.T) {
		f, lb, ctl, at := rootfsSwapFixture(t, ModeOverlap)
		ctl.setServe(serveVersions(t, lb.eb, lb.rt, answersAt, "v2"))
		if res := f.a.Swap(context.Background(), at, f.newest); res.Outcome != SwapDone {
			t.Fatalf("Swap = %+v, want done", res)
		}
	})
	t.Run("binary overlap", func(t *testing.T) {
		f := newSwapFixture(t)
		f.a.genHealth = nil
		f.b.genServe = func(g Gen) func() {
			serveAfter(t, g.Socket, answersAt)
			return func() {}
		}
		if res := f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest); res.Outcome != SwapFailed || !strings.Contains(res.Reason, "health") {
			t.Fatalf("Swap = %+v, want failed on health", res)
		}
	})
	t.Run("binary planned wake", func(t *testing.T) {
		fb := &fakeSwapBackend{fakeBackend: &fakeBackend{}, genSocketDir: t.TempDir()}
		fb.genServe = func(g Gen) func() {
			serveAfter(t, g.Socket, answersAt)
			return func() {}
		}
		next := stagedScript(t, t.TempDir(), "v2", "#!/bin/sh\nexec sleep 30\n")
		a, rt, evs := rootfsPlanned(t, fb, WakePlan{Boot: next, Mode: ModeOverlap, FirstWake: true}, "")
		if _, err := a.beginRequest(context.Background(), rt); err == nil {
			t.Fatal("a binary B that answers after its bound was served")
		}
		if ev := evs.wait(t, GenFailed); ev.Failed.Version != "v2" {
			t.Fatalf("failure event = %+v", ev)
		}
	})
}

// verdictFloorGate's window is the bound it is given, so a rootfs B's
// first wake is judged on the rootfs bound, never refused for time a
// binary bound would not have.
func TestVerdictFloorGateTakesTheBound(t *testing.T) {
	t.Parallel()
	for _, bound := range []time.Duration{spawnHealthTimeout, rootfsHealthTimeout} {
		var left time.Duration
		if err := verdictFloorGate(func() error { return nil }, time.Now().Add(time.Hour), bound, &left)(); err != nil {
			t.Fatalf("bound %v: %v", bound, err)
		}
		if left > bound || left < bound-time.Second {
			t.Fatalf("bound %v: window %v", bound, left)
		}
	}
	if healthBoundFor(registry.Route{Runtime: registry.RuntimeRootfsV1}) != rootfsHealthTimeout ||
		healthBoundFor(registry.Route{}) != spawnHealthTimeout || healthBoundFor(registry.Route{Runtime: "rootfs-v9"}) != spawnHealthTimeout {
		t.Fatal("healthBoundFor: want the rootfs bound for rootfs-v1 alone")
	}
	if rootfsHealthTimeout != 120*time.Second {
		t.Fatalf("rootfsHealthTimeout = %v, want 120 s", rootfsHealthTimeout)
	}
}

// [pf 1.7] Root's pre-start /cmd answers come back typed, through the real
// client over a unix socket: 403 is ErrStagedImage; 400, 409, 501, 503 and
// 507 are ErrStartRefused; 502 is neither (it may follow a start).
func TestCmdRootfsRefusalsAreTyped(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("", "cr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "c.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("cannot bind here (%v)", err)
	}
	var mu sync.Mutex
	status := 0
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		s := status
		mu.Unlock()
		if r.URL.Path != "/cmd" {
			http.NotFound(w, r)
			return
		}
		if s == http.StatusOK {
			json.NewEncoder(w).Encode(instancectl.StartResponse{InvocationID: "inv-c"}) //nolint:errcheck
			return
		}
		http.Error(w, "refused", s)
	})}
	go srv.Serve(ln) //nolint:errcheck
	t.Cleanup(func() { srv.Close() })
	c := instancectl.NewClient(sock)
	img := instancectl.StagedImage{Path: "/opt/carlos/versions/acme/shop/v2/rootfs.img", Version: "v2", Digest: strings.Repeat("a", 64), Process: "release"}
	for _, c2 := range []struct {
		status          int
		staged, refused bool
	}{
		{http.StatusOK, false, false},
		{http.StatusForbidden, true, false},
		{http.StatusBadRequest, false, true},
		{http.StatusConflict, false, true},
		{http.StatusNotImplemented, false, true},
		{http.StatusServiceUnavailable, false, true},
		{http.StatusInsufficientStorage, false, true},
		{http.StatusBadGateway, false, false},
	} {
		mu.Lock()
		status = c2.status
		mu.Unlock()
		inv, err := c.CmdRootfs(context.Background(), rootfsTestHost, 1<<20, img)
		if c2.status == http.StatusOK {
			if err != nil || inv.InvocationID != "inv-c" {
				t.Fatalf("200: %q, %v", inv, err)
			}
			continue
		}
		if err == nil {
			t.Fatalf("%d: no error", c2.status)
		}
		if got := errors.Is(err, instancectl.ErrStagedImage); got != c2.staged {
			t.Errorf("%d: ErrStagedImage %v, want %v: %v", c2.status, got, c2.staged, err)
		}
		if got := errors.Is(err, instancectl.ErrStartRefused); got != c2.refused {
			t.Errorf("%d: ErrStartRefused %v, want %v: %v", c2.status, got, c2.refused, err)
		}
		// The callers mark both with refuseRootfs (Tasks 10 and 12):
		// verdictOf reads the marked error as a refusal.
		if c2.staged || c2.refused {
			if v := verdictOf(refuseRootfs(err)); v != gateNoOwnership {
				t.Errorf("%d: verdictOf(marked) = %d, want gateNoOwnership", c2.status, v)
			}
		}
	}
}

// [pf 2.2] KillHost and EmptyHost read carlos-exec@<host>, where an absent
// cgroup counts as proven and a rootfs process never lives: a rootfs row,
// or any row with a runtime, is refused before the cgroup is opened, on the
// exec backend and through the split one.
func TestKillHostAndEmptyHostRefuseRootfs(t *testing.T) {
	t.Parallel()
	for _, runtime := range []string{registry.RuntimeRootfsV1, "rootfs-v9"} {
		eb := testExecBackend(t)
		opened := 0
		eb.openHostCleanup = func(string) (hostCleanup, error) {
			opened++
			return nil, errors.New("the host cgroup is absent") // read as proven if asked
		}
		rt := registry.Route{Host: rootfsTestHost, Kind: "instance", Runtime: runtime}
		sb := &SplitBackend{Exec: eb, Unit: &UnitBackend{}}
		for name, verb := range map[string]func() error{
			"ExecBackend.KillHost":   func() error { return eb.KillHost(context.Background(), rt) },
			"ExecBackend.EmptyHost":  func() error { return eb.EmptyHost(context.Background(), rt) },
			"SplitBackend.KillHost":  func() error { return sb.KillHost(context.Background(), rt) },
			"SplitBackend.EmptyHost": func() error { return sb.EmptyHost(context.Background(), rt) },
		} {
			if err := verb(); !errors.Is(err, errRootfsKillHost) {
				t.Errorf("%s, runtime %q: %v, want errRootfsKillHost", name, runtime, err)
			}
		}
		if opened != 0 {
			t.Errorf("runtime %q: the host cgroup was opened %d times", runtime, opened)
		}
	}
}

// [pf 1.14] A planted <host>-sidecar.env names no sidecar for a rootfs row
// (or any row with a runtime), and StartSidecar still refuses one, on any
// layout, before root is asked or anything execs.
func TestHasSidecarFalseForRootfs(t *testing.T) {
	t.Parallel()
	eb, ctl, rt := newStagedRootfsRig(t)
	dir := eb.pathsFor(rt).dataDir
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, rt.Host+"-sidecar.env"), []byte("CARLOS_BASE=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, runtime := range []string{registry.RuntimeRootfsV1, "rootfs-v9"} {
		r := rt
		r.Runtime = runtime
		if eb.HasSidecar(r) {
			t.Errorf("runtime %q: HasSidecar answered true for a planted sidecar file", runtime)
		}
		if p, err := eb.StartSidecar(context.Background(), r); !errors.Is(err, errRootfsRefused) || p != nil {
			t.Errorf("runtime %q: StartSidecar = %v, %v; want a refusal", runtime, p, err)
		}
	}
	// A flat rootfs row: the binary co-spawn would exec the live link.
	flat := rt
	flat.DBPath, flat.Socket = provision.DefaultDBPath(eb.DataDir, flat.Host), filepath.Join(eb.RunDirOverride, flat.Host+".sock")
	if l, _ := eb.Layout(flat); l != LayoutFlat {
		t.Fatalf("fixture layout %v, want flat", l)
	}
	if p, err := eb.StartSidecar(context.Background(), flat); !errors.Is(err, errRootfsRefused) || p != nil {
		t.Errorf("flat rootfs row: StartSidecar = %v, %v; want a refusal", p, err)
	}
	if calls := ctl.callList(); len(calls) != 0 {
		t.Fatalf("root was asked %v", calls)
	}
}

// Task 10 finding F2: a flat rootfs row reached StartStaged's binary arm
// and exec'd its image as a program. The runtime is asked first: a rootfs
// row on any layout but nested, and a row with a runtime this binary does
// not know on any layout, is refused before anything execs or root is
// asked.
func TestStartStagedNeverExecsARuntimeRowOffItsPath(t *testing.T) {
	t.Parallel()
	nested, nctl, nrt := newStagedRootfsRig(t)
	flat := testExecBackend(t)
	flat.RunDirOverride = t.TempDir()
	host := "flat.example.com"
	stageLive(t, flat, host, "v1")
	frt := registry.Route{Host: host, Kind: "instance", DBPath: filepath.Join(flat.DataDir, host+".db"), Socket: filepath.Join(flat.RunDirOverride, host+".sock")}
	foreign := frt
	foreign.Socket = filepath.Join(t.TempDir(), "elsewhere.sock")
	mark := filepath.Join(t.TempDir(), "ran")
	id := markerScript(t, t.TempDir(), "v2", mark)
	for _, c := range []struct {
		name    string
		b       *ExecBackend
		rt      registry.Route
		runtime string
		want    error
	}{
		{"flat rootfs", flat, frt, registry.RuntimeRootfsV1, errRootfsRefused},
		{"foreign rootfs", flat, foreign, registry.RuntimeRootfsV1, errRootfsRefused},
		{"flat unknown runtime", flat, frt, "rootfs-v9", errRuntimeUnknown},
		{"foreign unknown runtime", flat, foreign, "rootfs-v9", errRuntimeUnknown},
		{"nested unknown runtime", nested, nrt, "rootfs-v9", errRuntimeUnknown},
	} {
		rt := c.rt
		rt.Runtime = c.runtime
		_, p, err := c.b.StartStaged(context.Background(), rt, Gen{N: 5, Build: "v2", StagedPath: id.StagedPath, Digest: id.Digest})
		if !errors.Is(err, c.want) || !errors.Is(err, errRootfsRefused) || p != nil {
			t.Errorf("%s: StartStaged = %v, %v; want a refusal (%v)", c.name, p, err, c.want)
		}
		if v := verdictOf(err); v != gateNoOwnership {
			t.Errorf("%s: verdictOf = %d, want gateNoOwnership", c.name, v)
		}
	}
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("a runtime row's staged path was exec'd as a binary")
	}
	if calls := nctl.callList(); len(calls) != 0 {
		t.Fatalf("root was asked %v", calls)
	}
}

// The two binary launch funnels, a nested unit's (nestedGate) and a flat
// child's (spawnInCgroupGated), refuse a row with any runtime before
// anything is built or root is asked: rootfs-v1 as before, and a runtime
// this agent does not know (Plan 3 N1, Task 2's carry).
func TestBinaryLaunchFunnelsRefuseEveryRuntime(t *testing.T) {
	t.Parallel()
	b, ctl, rt := newStagedRootfsRig(t)
	for _, c := range []struct {
		runtime string
		want    error
	}{{registry.RuntimeRootfsV1, errRootfsBinaryLaunch}, {"rootfs-v9", errRuntimeUnknown}} {
		r := rt
		r.Runtime = c.runtime
		if err := b.nestedGate(r); !errors.Is(err, c.want) || !errors.Is(err, errRootfsRefused) {
			t.Errorf("nestedGate, runtime %q: %v, want a refusal (%v)", c.runtime, err, c.want)
		}
		built := false
		if _, _, err := b.spawnInCgroupGated(r, cgroup.Limit{}, func() *exec.Cmd { built = true; return exec.Command("true") }, nil); !errors.Is(err, errRootfsRefused) || built {
			t.Errorf("spawnInCgroupGated, runtime %q: %v (built %v), want a refusal before the build", c.runtime, err, built)
		}
	}
	if calls := ctl.callList(); len(calls) != 0 {
		t.Fatalf("root was asked %v", calls)
	}
}

// N1 round 1 (Astra P1, the INV-1/F2 family): a placed child is a binary
// launch too. With generations contained, a flat or foreign row's seed runs
// in role-seed and its legacy sidecar in role-sidecar, both through
// spawnInCgroupAtTier's child branch. A rootfs row and a row with an
// unknown runtime are refused there, and at SeedExe, Seed and
// StartSidecarGen before anything is written: no executable runs, and no
// seed obligation is left that a host-cgroup proof could never discharge.
func TestPlacedChildLaunchesRefuseEveryRuntime(t *testing.T) {
	t.Parallel()
	for _, layout := range []string{"flat", "foreign"} {
		b := testExecBackend(t)
		b.RunDirOverride = t.TempDir()
		b.GenContainment = true
		host := layout + ".example.com"
		stageLive(t, b, host, "v1")
		rt := registry.Route{Host: host, Kind: "instance", Hibernate: true, Seed: `["seed"]`,
			DBPath: filepath.Join(b.DataDir, host+".db"), Socket: filepath.Join(b.RunDirOverride, host+".sock")}
		want := LayoutFlat
		if layout == "foreign" {
			rt.Socket, want = filepath.Join(t.TempDir(), "elsewhere.sock"), LayoutForeign
		}
		if l, _ := b.Layout(rt); l != want {
			t.Fatalf("%s: fixture layout %v", layout, l)
		}
		mark := filepath.Join(t.TempDir(), "ran")
		id := markerScript(t, t.TempDir(), "v2", mark)
		for _, runtime := range []string{registry.RuntimeRootfsV1, "rootfs-v9"} {
			r := rt
			r.Runtime = runtime
			name := layout + "/" + runtime
			if err := b.SeedExe(context.Background(), r, id); !errors.Is(err, errRootfsRefused) {
				t.Errorf("%s: SeedExe = %v, want a refusal", name, err)
			}
			if err := b.Seed(context.Background(), r); !errors.Is(err, errRootfsRefused) {
				t.Errorf("%s: Seed = %v, want a refusal", name, err)
			}
			if p, err := b.StartSidecarGen(context.Background(), r, Gen{N: 3, Build: "v2", StagedPath: id.StagedPath, Digest: id.Digest}); !errors.Is(err, errRootfsRefused) || p != nil {
				t.Errorf("%s: StartSidecarGen = %v, %v; want a refusal", name, p, err)
			}
			for _, child := range []string{"role-seed", "role-sidecar", "g3"} {
				built := false
				_, _, err := b.spawnInCgroupAtTier(r, child, false, cgroup.Limit{}, func() *exec.Cmd { built = true; return exec.Command(id.StagedPath) }, nil)
				if !errors.Is(err, errRootfsRefused) || built {
					t.Errorf("%s: spawnInCgroupAtTier(%s) = %v (built %v), want a refusal before the build", name, child, err, built)
				}
			}
			// Nothing of the seed is written: not its obligation, not even
			// the admin token it mints first.
			for _, f := range []string{b.pathsFor(r).dbPath + seedUnprovenSuffix, b.pathsFor(r).envFile} {
				if _, err := os.Stat(f); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s: a refused seed wrote %s: %v", name, f, err)
				}
			}
		}
		time.Sleep(200 * time.Millisecond)
		if _, err := os.Stat(mark); err == nil {
			t.Fatalf("%s: a runtime row's staged artifact ran", layout)
		}
	}
}
