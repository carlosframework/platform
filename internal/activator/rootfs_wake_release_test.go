package activator

// Rootfs apps Plan 3, Group R, R3: the release inside a wake. A rootfs
// build that declares `release` runs it under the wake's own lease and the
// site's ownership gate, after the restore and before web, at the three
// wake sites (a hold swap's pinned wake, a planned wake, an ordinary wake
// with a staged identity). An unproven release keeps the failed wake's
// lease in its record, which outlives the entry (INV-R1); only a proven
// failure is the build's (INV-R3). Not parallel: some tests shrink the
// release's package vars.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/runs"
)

// wakeRelBackend is planGenBackend (a planned wake's staged spawn and the
// generation kill over fakeBackend) with the release seam and a wake's
// watchable lease. Processes answers procs by build version (a build not
// there declares web alone, procErr refuses it) and records
// processes:<build>; StartRelease asks the exec gate, records
// release:start:<build> and hands out a fresh releaseUnit on units, whose
// settle fails while stuck and records release:proven:<build> once it
// proves the unit gone. Every Acquire hands out an ownedLease (until from
// leaseUntil) whose Release records release-lease. A web start records
// start:<build>.
type wakeRelBackend struct {
	*planGenBackend
	rmu        sync.Mutex
	procs      map[string]map[string]release.Process
	procErr    map[string]error
	onRead     func(id release.StagedIdentity)
	units      chan *releaseUnit
	relStarts  []string
	stuck      bool
	cmdStarts  int
	leases     []*orderedLease
	leaseUntil func() time.Time
	// onProven, when set, runs once a release's unit is proven gone, before
	// runRelease returns: a test's moment between the release and the web.
	onProven func()
}

// orderedLease is a wake's ownedLease whose Release is in the order log.
type orderedLease struct {
	*ownedLease
}

func (l *orderedLease) Release(ctx context.Context) error {
	if l.fakeLease.b != nil {
		l.fakeLease.b.record("release-lease")
	}
	return l.fakeLease.Release(ctx)
}

func newWakeRelBackend() *wakeRelBackend {
	b := &wakeRelBackend{planGenBackend: newPlanGenBackend(), units: make(chan *releaseUnit, 16),
		procs: map[string]map[string]release.Process{}, procErr: map[string]error{},
		leaseUntil: func() time.Time { return time.Now().Add(time.Hour) }}
	b.fakeBackend.layoutFn = func(registry.Route) (Layout, string) { return LayoutNested, "" }
	b.fakeBackend.leaseWrap = func(fl *fakeLease) Lease {
		b.rmu.Lock()
		until := b.leaseUntil
		b.rmu.Unlock()
		o := newOwnedLease(until(), false)
		o.fakeLease = fl
		l := &orderedLease{ownedLease: o}
		b.rmu.Lock()
		b.leases = append(b.leases, l)
		b.rmu.Unlock()
		return l
	}
	return b
}

func (b *wakeRelBackend) Processes(_ registry.Route, id release.StagedIdentity) (map[string]release.Process, error) {
	b.record("processes:" + id.Version)
	b.rmu.Lock()
	hook := b.onRead
	p, ok := b.procs[id.Version]
	err := b.procErr[id.Version]
	b.rmu.Unlock()
	if hook != nil {
		hook(id)
	}
	if err != nil {
		return nil, err
	}
	if !ok {
		return map[string]release.Process{release.ProcessWeb: {Command: []string{"/app/serve"}}}, nil
	}
	return p, nil
}

func (b *wakeRelBackend) ReleaseEnv(_ context.Context, rt registry.Route) (map[string]string, error) {
	return map[string]string{"CARLOS_SOCKET": rt.Socket}, nil
}

func (b *wakeRelBackend) StartRelease(ctx context.Context, _ registry.Route, id release.StagedIdentity, _ map[string]string, _ io.Writer) (CmdUnit, error) {
	// The exec gate, as startRootfsCmd asks it right before root.
	if err := runExecGate(ctx); err != nil {
		return nil, err
	}
	b.record("release:start:" + id.Version)
	ver := id.Version
	u := newReleaseUnit()
	u.settle = func(int) error {
		b.rmu.Lock()
		stuck := b.stuck
		b.rmu.Unlock()
		if stuck {
			return errors.New("processes remained in carlos-instance-rootfs-cmd@shop.example.com's cgroup")
		}
		b.record("release:proven:" + ver)
		b.rmu.Lock()
		hook := b.onProven
		b.rmu.Unlock()
		if hook != nil {
			hook()
		}
		return nil
	}
	b.rmu.Lock()
	b.relStarts = append(b.relStarts, ver)
	b.rmu.Unlock()
	b.units <- u
	return u, nil
}

// StartStaged is the planned spawn, recorded once it started.
func (b *wakeRelBackend) StartStaged(ctx context.Context, rt registry.Route, g Gen) (Gen, Proc, error) {
	got, p, err := b.planGenBackend.StartStaged(ctx, rt, g)
	if p != nil {
		b.record("start:" + g.Build)
	}
	return got, p, err
}

// StartCmd counts a member's run; the fake runs none.
func (b *wakeRelBackend) StartCmd(context.Context, registry.Route, CmdSpec) (CmdUnit, error) {
	b.rmu.Lock()
	b.cmdStarts++
	b.rmu.Unlock()
	return nil, errors.New("the fake runs no command")
}

func (b *wakeRelBackend) setStuck(stuck bool) {
	b.rmu.Lock()
	b.stuck = stuck
	b.rmu.Unlock()
}

func (b *wakeRelBackend) releaseStarts() []string {
	b.rmu.Lock()
	defer b.rmu.Unlock()
	return slices.Clone(b.relStarts)
}

func (b *wakeRelBackend) lastLease() *orderedLease {
	b.rmu.Lock()
	defer b.rmu.Unlock()
	if len(b.leases) == 0 {
		return nil
	}
	return b.leases[len(b.leases)-1]
}

func (b *wakeRelBackend) leaseReleases() int {
	b.fakeBackend.mu.Lock()
	defer b.fakeBackend.mu.Unlock()
	return b.fakeBackend.releases
}

var (
	_ ReleaseBackend = (*wakeRelBackend)(nil)
	_ ProcessReader  = (*wakeRelBackend)(nil)
	_ SwapBackend    = (*wakeRelBackend)(nil)
	_ CmdBackend     = (*wakeRelBackend)(nil)
)

// routeRows is a RouteLookup over rows the test sets: the registry's
// committed row, which a wake re-reads at step 0.
type routeRows struct {
	mu   sync.Mutex
	rows map[string]registry.Route
}

func (r *routeRows) Get(host string) (*registry.Route, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rt, ok := r.rows[host]
	if !ok {
		return nil, nil
	}
	return &rt, nil
}

func (r *routeRows) set(rt registry.Route) {
	r.mu.Lock()
	r.rows[rt.Host] = rt
	r.mu.Unlock()
}

func (r *routeRows) get(host string) registry.Route {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rows[host]
}

// wakeRelRig is a Service over wakeRelBackend whose every wake is plan:
// shop.example.com, a hibernating rootfs row of acme/shop good on v1,
// planned onto v2 (staged, declaring a release) as an overlap first wake
// with v1 as its fallback. The registry's row is routes'; the generations
// file is on disk; the clock is fake (the reaper's pace).
type wakeRelRig struct {
	requests   atomic.Int64
	b          *wakeRelBackend
	a          *Service
	clk        *fakeClock
	evs        *genLog
	sink       *rootfsSink
	routes     *routeRows
	rt         registry.Route
	good, next release.StagedIdentity
	gensFile   string
	pmu        sync.Mutex
	plan       WakePlan
	planner    bool
}

func newWakeRelRig(t *testing.T) *wakeRelRig {
	t.Helper()
	dir := t.TempDir()
	good, next := stagedID(t, dir, "v1"), stagedID(t, dir, "v2")
	b := newWakeRelBackend()
	b.procs["v2"] = releaseDeclared()
	rt := testRoute("shop.example.com")
	rdir := t.TempDir()
	rt.Socket, rt.DBPath = filepath.Join(rdir, "app.sock"), filepath.Join(rdir, "app.db")
	rt.Runtime, rt.App, rt.Account = registry.RuntimeRootfsV1, "shop", "acme"
	rt.GoodVersion, rt.GoodDigest = good.Version, good.Digest
	r := &wakeRelRig{b: b, clk: &fakeClock{t: time.Unix(1_700_000_000, 0)}, evs: &genLog{}, sink: &rootfsSink{},
		routes: &routeRows{rows: map[string]registry.Route{}}, rt: rt, good: good, next: next,
		gensFile: filepath.Join(t.TempDir(), "generations.json"), planner: true,
		plan: WakePlan{Boot: next, Mode: ModeOverlap, FirstWake: true, Fallback: &good, Token: 1}}
	r.routes.set(rt)
	r.a = r.service(t)
	return r
}

// service is a new Service over the rig's backend, routes and generations
// file (an agent restart is a second one). Its cleanup unsticks any
// release unit and has the reaper's pace pass first, so Shutdown's drain
// proves what is left.
func (r *wakeRelRig) service(t *testing.T) *Service {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	a := newTrackedService(t, Config{Bucket: "test-bucket", Idle: time.Hour}, r.b, reg)
	a.now = r.clk.now
	a.gens = true
	armRootfsForTest(a)
	a.OnGen = r.evs.add
	if r.planner {
		a.Planner = func(context.Context, registry.Route) WakePlan {
			r.pmu.Lock()
			defer r.pmu.Unlock()
			return r.plan
		}
	}
	a.genHealth = func(context.Context, Gen) error { return nil }
	a.Logs = r.sink
	a.GenerationsFile = r.gensFile
	a.Routes = r.routes
	t.Cleanup(func() {
		r.b.setStuck(false)
		r.clk.advance(actStopTimeout + time.Second)
		a.Shutdown(context.Background())
		waitBackground(t, a)
	})
	return a
}

func (r *wakeRelRig) setPlan(p WakePlan) {
	r.pmu.Lock()
	r.plan = p
	r.pmu.Unlock()
}

// wake begins a request for the host in the background; its error arrives
// on the channel (nil once the wake served it).
func (r *wakeRelRig) wake(a *Service) <-chan error {
	r.requests.Add(1)
	ch := make(chan error, 1)
	goTracked(func() {
		done, err := a.beginRequest(context.Background(), r.rt)
		if err == nil {
			done()
		}
		ch <- err
	})
	return ch
}

func waitErr(t *testing.T, ch <-chan error) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(30 * time.Second):
		t.Fatal("the wake did not return")
	}
	return nil
}

func (r *wakeRelRig) nextUnit(t *testing.T) *releaseUnit {
	t.Helper()
	select {
	case u := <-r.b.units:
		return u
	case <-time.After(10 * time.Second):
		t.Fatal("no release started")
	}
	return nil
}

func (r *wakeRelRig) noUnit(t *testing.T, when string) {
	t.Helper()
	if s := r.b.releaseStarts(); len(s) != 0 {
		t.Fatalf("%s: releases started %v", when, s)
	}
}

func (r *wakeRelRig) record() *releaseOp {
	r.a.mu.Lock()
	defer r.a.mu.Unlock()
	return r.a.releaseOps[r.rt.Host]
}

// index is ev's first position in the backend's order log, -1 if absent.
func (r *wakeRelRig) index(ev string) int {
	return slices.Index(r.b.events(), ev)
}

// webStarts is how many web generations started (planned or not).
func (r *wakeRelRig) webStarts() int {
	return len(r.b.started()) + r.b.fakeBackend.startCount()
}

// noBuildFailure fails t if any GenEvent recorded a failure of a build.
func noBuildFailure(t *testing.T, evs *genLog) {
	t.Helper()
	for _, k := range evs.kinds() {
		if k == GenFailed || k == GenFellBack {
			t.Fatalf("a %s event was emitted: %v", k, evs.kinds())
		}
	}
}

// pinnedSettled is pinned read past a write in flight: the failed wake's
// republish (wake(), after its entry goes) and the reaper's run in the
// background, and the generations file's reader refuses the file while a
// write holds its second link. It answers the first read that succeeds.
func pinnedSettled(t *testing.T, a *Service, host, v string) bool {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		g, err := release.ReadGenerations(a.GenerationsFile)
		if err == nil {
			return g != nil && slices.Contains(g.Hosts[host], v)
		}
		if time.Now().After(deadline) {
			t.Fatalf("the generations file: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// raiseFence fences host as a maintenance operation would.
func raiseFence(a *Service, host string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fences == nil {
		a.fences = map[string]uint64{}
	}
	a.fences[host]++
}

// ---- the planned wake --------------------------------------------------

func TestAsleepRowRunsReleaseBeforeServing(t *testing.T) {
	r := newWakeRelRig(t)
	var proxied []string
	var pmu sync.Mutex
	served := make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		r.a.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://"+r.rt.Host+"/", nil), r.rt,
			http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				pmu.Lock()
				proxied = slices.Clone(r.b.events())
				pmu.Unlock()
				w.WriteHeader(http.StatusOK)
			}))
		served <- w.Code
	}()
	u := r.nextUnit(t)
	time.Sleep(100 * time.Millisecond)
	if n := r.webStarts(); n != 0 {
		t.Fatalf("%d web starts while the release runs", n)
	}
	select {
	case code := <-served:
		t.Fatalf("the request was answered %d while the release ran", code)
	default:
	}
	u.done("exited", "0", "success")
	select {
	case code := <-served:
		if code != http.StatusOK {
			t.Fatalf("the waiting request answered %d", code)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the waiting request was never served")
	}
	rs, rp, st := r.index("release:start:v2"), r.index("release:proven:v2"), r.index("start:v2")
	if rs < 0 || rp < rs || st < rp {
		t.Fatalf("order %v: want release:start:v2, release:proven:v2, then start:v2", r.b.events())
	}
	pmu.Lock()
	defer pmu.Unlock()
	if !slices.Contains(proxied, "start:v2") {
		t.Fatalf("the request was proxied before web started: %v", proxied)
	}
	if g := r.b.started(); len(g) != 1 || g[0].Build != "v2" {
		t.Fatalf("started %+v, want v2 alone", g)
	}
	r.evs.wait(t, GenHealthy)
}

// The third site: an ordinary wake of a rootfs row with a staged identity
// (no plan, no pin) runs that identity's release under its lease, then
// web on the same identity.
func TestStagedIdentityWakeRunsReleaseFirst(t *testing.T) {
	r := newWakeRelRig(t)
	r.planner = false
	a := r.service(t)
	r.b.fakeBackend.mu.Lock()
	r.b.fakeBackend.ident.on, r.b.fakeBackend.ident.live = true, "v2"
	r.b.fakeBackend.mu.Unlock()
	ch := r.wake(a)
	u := r.nextUnit(t)
	time.Sleep(50 * time.Millisecond)
	if n := r.webStarts(); n != 0 {
		t.Fatalf("%d web starts while the release runs", n)
	}
	u.done("exited", "0", "success")
	if err := waitErr(t, ch); err != nil {
		t.Fatalf("the wake: %v", err)
	}
	if rp, st := r.index("release:proven:v2"), r.index("start v2"); rp < 0 || st < rp {
		t.Fatalf("order %v: want v2's release proven, then web on v2", r.b.events())
	}
}

// [pf R3.4] A first wake's health window for B starts once B's release
// has passed: a release longer than the whole window still leaves B its
// verdict, rather than booting the good build untried.
func TestFirstWakeWindowStartsAfterTheRelease(t *testing.T) {
	shrinkHealthBounds(t, spawnHealthTimeout, 400*time.Millisecond, 200*time.Millisecond)
	shrinkFirstWake(t, firstWakeBudget, 100*time.Millisecond, 10*time.Millisecond)
	r := newWakeRelRig(t)
	ch := r.wake(r.a)
	u := r.nextUnit(t)
	time.Sleep(700 * time.Millisecond) // past B's whole window, counted from the wake's start
	u.done("exited", "0", "success")
	if err := waitErr(t, ch); err != nil {
		t.Fatalf("the wake: %v", err)
	}
	if g := r.b.started(); len(g) != 1 || g[0].Build != "v2" {
		t.Fatalf("started %+v, want B (v2) judged, not the good build booted untried", g)
	}
	if ev := r.evs.wait(t, GenHealthy); ev.Gen.Build != "v2" || !ev.FirstWake {
		t.Fatalf("the wake's verdict = %+v, want B's first wake healthy", ev)
	}
}

// Release(B) fails, its unit proven gone: B is the failed build, and the
// good build A boots in its place, with nothing of B's web ever started.
func TestFirstWakeReleaseFailureFallsBack(t *testing.T) {
	r := newWakeRelRig(t)
	ch := r.wake(r.a)
	r.nextUnit(t).done("exited", "1", "exit-code")
	if err := waitErr(t, ch); err != nil {
		t.Fatalf("the waiting request was not served by the good build: %v", err)
	}
	if g := r.b.started(); len(g) != 1 || g[0].Build != "v1" {
		t.Fatalf("started %+v, want the good v1 alone (no web of v2)", g)
	}
	if k := r.b.kills(); len(k) != 0 {
		t.Fatalf("killed %v: nothing of v2's web ran", k)
	}
	ev := r.evs.wait(t, GenFellBack)
	want := (&ReleaseError{Build: "v2", Exit: 1}).Error()
	if ev.Failed.Version != "v2" || ev.Gen.Build != "v1" || !strings.Contains(ev.Reason, want) {
		t.Fatalf("fallback event = %+v, want v2 failed (%q) and v1 serving", ev, want)
	}
	if g, ok := r.a.Current(r.rt.Host); !ok || g.Build != "v1" {
		t.Fatalf("Current = %+v %v, want the good build serving", g, ok)
	}
}

// D3 [pf R3.11]: the build the row already counts as good is not migrated
// again. The wake reads the row it refreshed (step 0), not the edge's
// copy: here the scheduler recorded v2 good after the edge cached v1. And
// a hold restart onto the good build re-runs it with no release. Neither
// reads the declared processes between its lease and web's start.
func TestRestartDoesNotRerunRelease(t *testing.T) {
	t.Run("a planned wake onto the good build", func(t *testing.T) {
		r := newWakeRelRig(t)
		fresh := r.rt
		fresh.GoodVersion, fresh.GoodDigest = r.next.Version, r.next.Digest
		r.routes.set(fresh)
		r.setPlan(WakePlan{Boot: r.next, Mode: ModeOverlap, Token: 1})
		var underLease int
		r.b.rmu.Lock()
		r.b.onRead = func(release.StagedIdentity) {
			if r.b.acquireCount() > 0 && r.webStarts() == 0 {
				underLease++
			}
		}
		r.b.rmu.Unlock()
		if err := waitErr(t, r.wake(r.a)); err != nil {
			t.Fatalf("the wake: %v", err)
		}
		r.noUnit(t, "a wake onto the good build")
		r.b.rmu.Lock()
		n := underLease
		r.b.rmu.Unlock()
		if n != 0 {
			t.Fatalf("%d process reads under the lease before web", n)
		}
		if g := r.b.started(); len(g) != 1 || g[0].Build != "v2" {
			t.Fatalf("started %+v, want v2", g)
		}
	})
	t.Run("a hold restart", func(t *testing.T) {
		f := newRelSwapFixture(t, true)
		armRootfsForTest(f.a)
		ownedWakeLeases(f.b.fakeBackend)
		path, digest := stageTestBuild(t, "v1")
		f.a.mu.Lock()
		f.a.entries[f.host].route.GoodDigest = digest
		f.a.mu.Unlock()
		// The incumbent's own wake took a lease already: the pinned wake's
		// is the next one.
		base := f.b.acquireCount()
		f.rb.rmu.Lock()
		f.rb.procs["v1"] = releaseDeclared()
		var underLease int
		f.rb.onProcesses = func(release.StagedIdentity) {
			if gens, _, _ := f.b.calls(); f.b.acquireCount() > base && gens == 0 {
				underLease++
			}
		}
		f.rb.rmu.Unlock()
		at := Attempt{Host: f.host, Cause: CauseRestart, Build: "v1", StagedPath: path, Digest: digest, Mode: ModeHold, SchedRev: f.rev.Load()}
		res := waitSwap(t, f.swapAsync(at))
		if res.Outcome != SwapDone {
			t.Fatalf("the hold restart = %+v, want done", res)
		}
		f.noUnit(t, "a hold restart onto the good build")
		f.rb.rmu.Lock()
		n := underLease
		f.rb.rmu.Unlock()
		if n != 0 {
			t.Fatalf("%d process reads under the lease before web", n)
		}
	})
}

// ownedWakeLeases has b hand out a wake's lease with the lease's own
// signal (an hour ahead) on every Acquire.
func ownedWakeLeases(b *fakeBackend) {
	b.mu.Lock()
	b.leaseWrap = func(fl *fakeLease) Lease {
		o := newOwnedLease(time.Now().Add(time.Hour), false)
		o.fakeLease = fl
		return o
	}
	b.mu.Unlock()
}

// The wake is cancelled (Shutdown) while its release polls: the unit is
// settled and proven, nothing records v2 good, and after an agent restart
// the next wake runs v2's release again before web.
func TestReleaseRerunsAfterInterruptedWake(t *testing.T) {
	r := newWakeRelRig(t)
	ch := r.wake(r.a)
	u := r.nextUnit(t)
	shut := make(chan struct{})
	go func() {
		r.a.Shutdown(context.Background())
		close(shut)
	}()
	if err := waitErr(t, ch); err == nil {
		t.Fatal("a wake cancelled by Shutdown served")
	}
	select {
	case <-shut:
	case <-time.After(30 * time.Second):
		t.Fatal("Shutdown did not return")
	}
	if len(u.stopTimes()) == 0 || !u.isProven() {
		t.Fatal("the interrupted release's unit was not settled")
	}
	if op := r.record(); op != nil {
		t.Fatal("the interrupted release's record outlived its proof")
	}
	if row := r.routes.get(r.rt.Host); row.GoodVersion != "v1" {
		t.Fatalf("the row's good build is %q after an interrupted release, want v1", row.GoodVersion)
	}
	if n := r.webStarts(); n != 0 {
		t.Fatalf("%d web starts after an interrupted release", n)
	}
	noBuildFailure(t, r.evs)

	b := r.service(t)
	ch = r.wake(b)
	r.nextUnit(t).done("exited", "0", "success")
	if err := waitErr(t, ch); err != nil {
		t.Fatalf("the wake after the restart: %v", err)
	}
	if s := r.b.releaseStarts(); len(s) != 2 || s[0] != "v2" || s[1] != "v2" {
		t.Fatalf("release starts %v, want v2's twice", s)
	}
	ev := r.b.events()
	second := slices.Index(ev[r.index("release:start:v2")+1:], "release:start:v2") + r.index("release:start:v2") + 1
	if st := r.index("start:v2"); st < second {
		t.Fatalf("order %v: web started before the second release", ev)
	}
}

// [pf R3.5] A rootfs wake's ceiling is room for a release inside it; a
// binary wake keeps 5 minutes.
func TestRootfsWakeCeiling(t *testing.T) {
	t.Run("rootfs", func(t *testing.T) {
		r := newWakeRelRig(t)
		delete(r.b.procs, "v2") // web alone: the wake is quick
		var mu sync.Mutex
		var dl time.Time
		var ok bool
		r.b.fakeBackend.mu.Lock()
		r.b.fakeBackend.acquireCtx = func(ctx context.Context) {
			mu.Lock()
			dl, ok = ctx.Deadline()
			mu.Unlock()
		}
		r.b.fakeBackend.mu.Unlock()
		began := time.Now()
		if err := waitErr(t, r.wake(r.a)); err != nil {
			t.Fatalf("the wake: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if !ok || dl.Before(began.Add(5*time.Minute+runs.MaxTimeout)) {
			t.Fatalf("the rootfs wake's deadline is %v (set %v) after it began, want at least 5m + %v", dl.Sub(began), ok, runs.MaxTimeout)
		}
	})
	t.Run("binary", func(t *testing.T) {
		a, b, _, _ := testActivator(t, time.Hour)
		var mu sync.Mutex
		var dl time.Time
		var ok bool
		b.mu.Lock()
		b.acquireCtx = func(ctx context.Context) {
			mu.Lock()
			dl, ok = ctx.Deadline()
			mu.Unlock()
		}
		b.mu.Unlock()
		done, err := a.beginRequest(context.Background(), testRoute("blog.example.com"))
		if err != nil {
			t.Fatalf("the wake: %v", err)
		}
		done()
		mu.Lock()
		defer mu.Unlock()
		if !ok || dl.After(time.Now().Add(5*time.Minute+time.Second)) {
			t.Fatalf("the binary wake's deadline is %v away (set %v), want at most 5m", time.Until(dl), ok)
		}
	})
}

// coldReleaseCancelled checks a cold wake whose release the lease ended:
// the unit stopped and proven before until; the wake failed for the lease,
// with no build failure; no web and no fallback; the lease went back only
// after the unit's proof; the row's good build unchanged.
func coldReleaseCancelled(t *testing.T, r *wakeRelRig, u *releaseUnit, until time.Time, err error) {
	t.Helper()
	if !errors.Is(err, errSwapLeaseLost) {
		t.Fatalf("the wake = %v, want errSwapLeaseLost", err)
	}
	var rerr *ReleaseError
	if errors.As(err, &rerr) {
		t.Fatalf("a lease end read as the build's failure: %v", err)
	}
	stops := u.stopTimes()
	if len(stops) == 0 || !u.isProven() || !stops[len(stops)-1].Before(until) {
		t.Fatalf("the release's unit: stops %v, proven %v; want proven before %v", stops, u.isProven(), until)
	}
	if n := r.webStarts(); n != 0 {
		t.Fatalf("%d web starts (B or the fallback A) after the lease ended", n)
	}
	r.evs.wait(t, GenCancelled)
	noBuildFailure(t, r.evs)
	if p, l := r.index("release:proven:v2"), r.index("release-lease"); p < 0 || l < p {
		t.Fatalf("order %v: the lease went back before the release's proof", r.b.events())
	}
	if op := r.record(); op != nil {
		t.Fatal("a proven release left its record")
	}
	if row := r.routes.get(r.rt.Host); row.GoodVersion != "v1" {
		t.Fatalf("the row's good build is %q, want v1", row.GoodVersion)
	}
}

// Review Focus 6. A cold wake's entry is actWaking, so the sweep's lease
// check never visits it: the release's own supervisor is the only watch.
// The lease's loss closes while release(B) polls.
func TestColdWakeReleaseStopsOnLeaseLoss(t *testing.T) {
	r := newWakeRelRig(t)
	ch := r.wake(r.a)
	u := r.nextUnit(t)
	l := r.b.lastLease()
	until, _ := l.SafeUntil()
	l.lose(lease.ErrLost)
	coldReleaseCancelled(t, r, u, until, waitErr(t, ch))
}

// The same row, the renewals stalled: until is frozen, Lost never closes,
// and the supervisor stops the release releaseStopLead before until.
func TestColdWakeReleaseStallsBeforeTheDeadline(t *testing.T) {
	shrinkRelease(t, 500*time.Millisecond, 20*time.Millisecond)
	r := newWakeRelRig(t)
	until := time.Now().Add(1500 * time.Millisecond)
	r.b.rmu.Lock()
	r.b.leaseUntil = func() time.Time { return until }
	r.b.rmu.Unlock()
	ch := r.wake(r.a)
	u := r.nextUnit(t)
	coldReleaseCancelled(t, r, u, until, waitErr(t, ch))
	select {
	case <-r.b.lastLease().Lost():
		t.Fatal("the lease's loss closed: this case is a stall")
	default:
	}
}

// Each wake site asks its ownership gate at the release's admission: a
// fence raised after the lease, just before runRelease's gate, starts no
// release, and the site answers its NoOwnership outcome.
func TestReleaseRefusedWhenOwnershipEndsBeforeItStarts(t *testing.T) {
	fenceUnderLease := func(r *wakeRelRig, a *Service) {
		r.b.rmu.Lock()
		r.b.onRead = func(release.StagedIdentity) {
			if r.b.acquireCount() > 0 {
				raiseFence(a, r.rt.Host)
			}
		}
		r.b.rmu.Unlock()
	}
	t.Run("a planned wake", func(t *testing.T) {
		r := newWakeRelRig(t)
		fenceUnderLease(r, r.a)
		err := waitErr(t, r.wake(r.a))
		if err == nil || verdictOf(err) != gateNoOwnership {
			t.Fatalf("the wake = %v, want a NoOwnership refusal", err)
		}
		r.noUnit(t, "a fenced planned wake")
		if n := r.webStarts(); n != 0 {
			t.Fatalf("%d web starts", n)
		}
		if ev := r.evs.wait(t, GenCancelled); ev.Executed {
			t.Fatalf("the planned wake's end = %+v, want nothing executed", ev)
		}
		noBuildFailure(t, r.evs)
	})
	t.Run("an ordinary wake with a staged identity", func(t *testing.T) {
		r := newWakeRelRig(t)
		r.planner = false
		r.a = r.service(t)
		r.b.fakeBackend.mu.Lock()
		r.b.fakeBackend.ident.on, r.b.fakeBackend.ident.live = true, "v2"
		r.b.fakeBackend.mu.Unlock()
		fenceUnderLease(r, r.a)
		err := waitErr(t, r.wake(r.a))
		if err == nil || verdictOf(err) != gateNoOwnership {
			t.Fatalf("the wake = %v, want a NoOwnership refusal", err)
		}
		r.noUnit(t, "a fenced ordinary wake")
		if n := r.webStarts(); n != 0 {
			t.Fatalf("%d web starts", n)
		}
	})
	t.Run("a hold's pinned wake", func(t *testing.T) {
		f := newRelSwapFixture(t, true)
		armRootfsForTest(f.a)
		ownedWakeLeases(f.b.fakeBackend)
		base := f.b.acquireCount() // the incumbent's own wake's lease
		f.rb.rmu.Lock()
		f.rb.onProcesses = func(release.StagedIdentity) {
			if f.b.acquireCount() > base {
				raiseFence(f.a, f.host)
			}
		}
		f.rb.rmu.Unlock()
		res := waitSwap(t, f.swapAsync(f.attempt(ModeHold)))
		if res.Outcome != SwapAbandoned || res.Executed {
			t.Fatalf("the hold = %+v, want abandoned with nothing executed", res)
		}
		f.noUnit(t, "a fenced hold")
		if gens, _, _ := f.b.calls(); gens != 0 {
			t.Fatalf("%d web starts", gens)
		}
	})
}

// ---- the hold's pinned wake --------------------------------------------

// ModeHold: the incumbent is stopped, the pinned wake's release fails, its
// unit proven gone: the hold is down, executed. Executed can only come
// from the pinned wake's pinExec here (the error says nothing of a start
// that may have run), so the release marked it.
func TestHoldReleaseFailureIsDown(t *testing.T) {
	f := newRelSwapFixture(t, true)
	armRootfsForTest(f.a)
	ownedWakeLeases(f.b.fakeBackend)
	incumbent := f.b.lastProc()
	ch := f.swapAsync(f.attempt(ModeHold))
	f.nextUnit(t).done("1", "1", "exit-code")
	res := waitSwap(t, ch)
	want := (&ReleaseError{Build: "v2", Exit: 1}).Error()
	if res.Outcome != SwapDown || !res.Executed || res.Mode != ModeHold || !strings.Contains(res.Reason, want) {
		t.Fatalf("the hold = %+v; want down, executed, hold, reason carrying %q", res, want)
	}
	if !incumbent.isStopped() {
		t.Fatal("the hold did not stop the incumbent first")
	}
	if gens, _, _ := f.b.calls(); gens != 0 {
		t.Fatalf("%d web starts after the release failed", gens)
	}
	if startMayHaveRun(nil, errors.New(res.Reason)) {
		t.Fatal("the reason alone reads as a start that may have run")
	}
}

// For R2's overlap and R3's hold, each release outcome is exactly its
// SwapResult (Outcome and Executed). Only a failure (a ReleaseError, its
// unit proven gone) answers SwapFailed (overlap) or SwapDown (hold).
func TestReleaseSwapResultsAreTheContract(t *testing.T) {
	failed := &ReleaseError{Build: "v2", Exit: 3}
	timedOut := &ReleaseError{Build: "v2", TimedOut: true, Took: time.Minute}
	unknown := errors.New("start release: unexpected EOF")
	for _, tc := range []struct {
		name     string
		err      error
		executed bool
		open     bool
		overlap  SwapOutcome
		hold     SwapOutcome
		exec     bool
	}{
		{"failed", failed, true, false, SwapFailed, SwapDown, true},
		{"timed out", timedOut, true, false, SwapFailed, SwapDown, true},
		{"unproven", fmt.Errorf("%w: processes remained", errReleaseUnproven), true, true, SwapAbandoned, SwapAbandoned, true},
		{"unproven after a lease trip", fmt.Errorf("%w: %w: %w (x)", errSwapLeaseLost, errReleaseLeaseLost, errReleaseUnproven), true, true, SwapAbandoned, SwapAbandoned, true},
		{"cancelled, the lease", fmt.Errorf("%w: %w", errSwapLeaseLost, errReleaseLeaseLost), true, false, SwapAbandoned, SwapAbandoned, true},
		{"cancelled, the caller's context", context.Canceled, true, false, SwapAbandoned, SwapAbandoned, true},
		{"cancelled, a stop of the owner", fmt.Errorf("%w: %v", context.Canceled, errSwapStopped), true, false, SwapAbandoned, SwapAbandoned, true},
		{"cancelled, a fence", ErrFenced, true, false, SwapAbandoned, SwapAbandoned, true},
		{"cancelled, the unit vanished", errReleaseVanished, true, false, SwapAbandoned, SwapAbandoned, true},
		{"cancelled, no exit recorded", errReleaseNoExit, true, false, SwapAbandoned, SwapAbandoned, true},
		{"refused, a record open", errReleaseOpen, false, true, SwapAbandoned, SwapAbandoned, false},
		{"refused, no watchable lease", refuseRootfs(errReleaseNoLease), false, false, SwapAbandoned, SwapAbandoned, false},
		{"refused by root", refuseRootfs(fmt.Errorf("start release: %w", instancectl.ErrStagedImage)), false, false, SwapAbandoned, SwapAbandoned, false},
		{"refused, the manifest", refuseRootfs(errNoStagedManifest), false, false, SwapAbandoned, SwapAbandoned, false},
		{"refused, not published", errStagedBuildNotPublished, false, false, SwapAbandoned, SwapAbandoned, false},
		{"refused, the exec gate", launchRefused{errSwapFenced}, false, false, SwapAbandoned, SwapAbandoned, false},
		{"refused, the lease at admission", fmt.Errorf("%w: %w", errSwapLeaseLost, errReleaseLeaseLost), false, false, SwapAbandoned, SwapAbandoned, false},
		{"a start error that came with a unit, proven", unknown, true, false, SwapAbandoned, SwapAbandoned, true},
		{"a start error that came with a unit, unproven", unknown, true, true, SwapAbandoned, SwapAbandoned, true},
	} {
		ov := releaseSwapResult(tc.err, tc.executed, tc.open)
		if ov.Outcome != tc.overlap || ov.Executed != tc.exec {
			t.Errorf("%s, overlap: %+v; want %s, executed %v", tc.name, ov, tc.overlap, tc.exec)
		}
		ho := holdOf(tc.err, tc.executed, tc.open)
		if ho.Outcome != tc.hold || ho.Executed != tc.exec {
			t.Errorf("%s, hold: %+v; want %s, executed %v", tc.name, ho, tc.hold, tc.exec)
		}
		isFailure := classifyRelease(tc.err, tc.open) == releaseFailed
		for col, out := range map[string]SwapOutcome{"overlap": ov.Outcome, "hold": ho.Outcome} {
			if (out == SwapFailed || out == SwapDown) != isFailure {
				t.Errorf("%s, %s: %s, but the release's class is %v", tc.name, col, out, classifyRelease(tc.err, tc.open))
			}
		}
	}
}

// holdOf is holdResult for a hold's pinned wake whose release returned err
// (executed: its unit started), as startPinnedChecked hands it back.
func holdOf(err error, executed, open bool) SwapResult {
	ready := make(chan struct{})
	close(ready)
	next := &actEntry{ready: ready, err: holdReleaseResult(err, open), pinExec: executed}
	return (&Service{}).holdResult(context.Background(), Attempt{}, nil, holdWoke{next: next}, 0)
}

// ---- the failed wake's obligation (INV-R1) ------------------------------

// unprovenColdWake runs a planned cold wake whose release(B) exits 1 and
// whose unit's group stays populated: the wake fails unproven.
func unprovenColdWake(t *testing.T) (*wakeRelRig, *releaseUnit) {
	t.Helper()
	r := newWakeRelRig(t)
	r.b.setStuck(true)
	ch := r.wake(r.a)
	u := r.nextUnit(t)
	u.done("exited", "1", "exit-code")
	err := waitErr(t, ch)
	if !errors.Is(err, errReleaseUnproven) {
		t.Fatalf("the wake = %v, want errReleaseUnproven", err)
	}
	waitFor(t, "the failed wake's entry to go", func() bool { return !r.a.hasEntry(r.rt.Host) })
	return r, u
}

func TestReleaseObligationOutlivesTheWake(t *testing.T) {
	r, _ := unprovenColdWake(t)
	host := r.rt.Host
	op := r.record()
	if op == nil {
		t.Fatal("the unproven release's record went with the entry")
	}
	r.a.mu.Lock()
	owner, owed := op.owner, op.owed
	r.a.mu.Unlock()
	if l := r.b.lastLease(); owner != nil || owed != Lease(l) {
		t.Fatalf("the record's owner %p, owed %v; want ownerless, owing the wake's lease %p", owner, owed, l)
	}
	if n := r.b.leaseReleases(); n != 0 || r.index("release-lease") >= 0 {
		t.Fatalf("the wake's lease was released (%d) while the release's unit may still write", n)
	}
	if !pinnedSettled(t, r.a, host, "v2") {
		t.Fatal("the generations file no longer names v2 while its release is unproven")
	}
	if n := r.webStarts(); n != 0 {
		t.Fatalf("%d web starts (no fallback beside an unproven unit)", n)
	}
	acquires := r.b.acquireCount()

	w := httptest.NewRecorder()
	r.a.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://"+host+"/", nil), r.rt, okHandler())
	if w.Code == http.StatusOK {
		t.Fatal("a second request woke the host over the open record")
	}
	if _, err := r.a.beginRequest(context.Background(), r.rt); !errors.Is(err, errWakeUnproven) {
		t.Fatalf("a second wake = %v, want errWakeUnproven", err)
	}
	res := r.rt
	res.Hibernate, res.Status = false, "ready"
	r.a.residentJitter = func() float64 { return 0 }
	r.a.residentLister = &fakeResidents{routes: []registry.Route{res}}
	tickSettled(t, r.a)
	if r.a.hasEntry(host) {
		t.Fatal("the resident tick started the host over the open record")
	}
	_, err := r.a.RunCmd(context.Background(), r.rt, CmdSpec{RunID: "r1", Args: []string{"true"}})
	var we *CmdWakeError
	if !errors.As(err, &we) || !errors.Is(err, errWakeUnproven) {
		t.Fatalf("RunCmd = %v, want a wake error carrying errWakeUnproven", err)
	}
	r.b.rmu.Lock()
	cmds := r.b.cmdStarts
	r.b.rmu.Unlock()
	if cmds != 0 {
		t.Fatalf("%d runs started over the open record", cmds)
	}
	if got := r.b.acquireCount(); got != acquires {
		t.Fatalf("%d lease acquires over the open record", got-acquires)
	}
	// INV-R3: the unproven release is not B's failure.
	if ev := r.evs.wait(t, GenCancelled); !ev.Executed {
		t.Fatalf("the wake's end = %+v, want executed (B's release ran)", ev)
	}
	noBuildFailure(t, r.evs)
}

func TestReleaseObligationRetriedUntilProven(t *testing.T) {
	r, u := unprovenColdWake(t)
	host := r.rt.Host
	tries := len(u.stopTimes())
	r.b.setStuck(false)
	r.clk.advance(actStopTimeout + time.Second)
	r.a.mu.Lock()
	r.a.finishPendingStops()
	r.a.mu.Unlock()
	waitFor(t, "the reaper's proof", func() bool { return r.record() == nil })
	if n := len(u.stopTimes()); n <= tries || !u.isProven() {
		t.Fatalf("the release unit's settles: %d after %d, proven %v; want one more, proven", n, tries, u.isProven())
	}
	if k := r.b.kills(); len(k) != 0 {
		t.Fatalf("a generation was killed (%v): the proof is the release's cmd unit's alone", k)
	}
	r.b.fakeBackend.mu.Lock()
	legacy := r.b.fakeBackend.legacyStops
	r.b.fakeBackend.mu.Unlock()
	if legacy != 0 {
		t.Fatalf("the binary run unit was asked to stop %d times", legacy)
	}
	waitFor(t, "the owed lease to go back", func() bool { return r.b.leaseReleases() == 1 })
	if p, l := r.index("release:proven:v2"), r.index("release-lease"); p < 0 || l < p {
		t.Fatalf("order %v: the lease went back before the proof", r.b.events())
	}
	// The pin leaves the file after the record goes (releaseProven persists
	// the generations once the record is deleted), so wait for it.
	waitFor(t, "the pin to leave the generations file", func() bool { return !pinnedSettled(t, r.a, host, "v2") })
	ch := r.wake(r.a)
	r.nextUnit(t).done("exited", "0", "success")
	if err := waitErr(t, ch); err != nil {
		t.Fatalf("the next request's wake: %v", err)
	}
	if g := r.b.started(); len(g) != 1 || g[0].Build != "v2" {
		t.Fatalf("started %+v, want v2 after its release passed", g)
	}
}

// INV-R3. A planned first wake: release(B) exits 1 and its settle fails.
// Unproven is never B's failure: nothing is recorded, nothing falls back
// beside the unproven unit, and the wake reports that B ran.
func TestUnprovenWakeReleaseIsNotABuildFailure(t *testing.T) {
	r, _ := unprovenColdWake(t)
	ev := r.evs.wait(t, GenCancelled)
	if !ev.Executed || ev.Gen.Build != "v2" {
		t.Fatalf("the wake's end = %+v, want B executed (w.bootRan)", ev)
	}
	noBuildFailure(t, r.evs)
	if n := r.webStarts(); n != 0 {
		t.Fatalf("%d web starts: the good build started beside an unproven release", n)
	}
	for _, m := range r.sink.msgs() {
		if strings.Contains(m, "exited with status 1") {
			t.Fatalf("an unproven release emitted its failure: %q", m)
		}
	}
}

// ---- refusals ----------------------------------------------------------

// [pf R3.6] A rootfs wake that reaches the start with no plan, no pin and
// no staged identity refuses: no web starts without the release decision.
func TestRootfsWakeWithoutIdentityRefuses(t *testing.T) {
	a, b, _, _ := gateService(t)
	b.mu.Lock()
	b.ident.on = false
	b.mu.Unlock()
	_, err := a.beginRequest(context.Background(), rootfsGateRoute("shop.example.com"))
	if !errors.Is(err, errRootfsRefused) || !errors.Is(err, errPartialStagedIdentity) {
		t.Fatalf("the wake = %v, want the partial identity's rootfs refusal", err)
	}
	if verdictOf(err) != gateNoOwnership {
		t.Fatalf("the refusal reads as %d, want gateNoOwnership", verdictOf(err))
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.starts != 0 || b.acquires != 1 || b.releases != 1 {
		t.Fatalf("starts %d, acquires %d, releases %d; want 0, 1, 1", b.starts, b.acquires, b.releases)
	}
}

// [pf R3.7] A planned rootfs wake whose staged manifest is not the image
// is refused before the lease, never as a resident's failure.
func TestBrokenManifestRefusedBeforeTheLease(t *testing.T) {
	r := newWakeRelRig(t)
	r.b.rmu.Lock()
	r.b.procErr["v2"] = refuseRootfs(fmt.Errorf("%s: build v2: the staged manifest names digest %s, the image is %s",
		r.rt.Host, strings.Repeat("ef", 32), r.next.Digest))
	r.b.rmu.Unlock()
	err := waitErr(t, r.wake(r.a))
	if !errors.Is(err, errRootfsNotAdmitted) || !strings.Contains(err.Error(), "the staged manifest names digest") {
		t.Fatalf("the wake = %v, want the manifest's refusal, not admitted", err)
	}
	if n := r.b.acquireCount(); n != 0 {
		t.Fatalf("%d lease acquires for a refused manifest", n)
	}
	if residentFailure(err) {
		t.Fatal("the refusal counts as a resident's failure")
	}
	res := r.rt
	res.Hibernate, res.Status = false, "ready"
	r.a.residentJitter = func() float64 { return 0 }
	r.a.residentLister = &fakeResidents{routes: []registry.Route{res}}
	tickSettled(t, r.a)
	if st, _ := r.a.residentOf(res.Host); st.failures != 0 {
		t.Fatalf("the resident counted %d failures for a refused manifest", st.failures)
	}
	if n := r.b.acquireCount(); n != 0 {
		t.Fatalf("%d lease acquires for the resident's refused manifest", n)
	}
	r.noUnit(t, "a refused manifest")
}

// [pf R3.10] The claim path runs no release: with HostWrites on, Plan 2's
// gates refuse every rootfs row before the lease (the real gate, here
// behind the fake's early ask), so no release and no web start.
func TestNoReleaseOnTheClaimPath(t *testing.T) {
	eb, _ := newRootfsBackend(t)
	eb.Cfg.HostWrites.Enabled = true
	ebRow := rootfsRoute(eb)
	r := newWakeRelRig(t)
	r.a.cfg.HostWrites.Enabled = true
	r.b.fakeBackend.mu.Lock()
	r.b.fakeBackend.startable = func(ctx context.Context, _ registry.Route) error { return eb.rootfsStartable(ctx, ebRow) }
	r.b.fakeBackend.mu.Unlock()
	err := waitErr(t, r.wake(r.a))
	if !errors.Is(err, ErrClaimIsolationUnavailable) || !errors.Is(err, errRootfsRefused) {
		t.Fatalf("the wake = %v, want Plan 2's claims refusal", err)
	}
	r.noUnit(t, "a rootfs row with claims on")
	if n, acq := r.webStarts(), r.b.acquireCount(); n != 0 || acq != 0 {
		t.Fatalf("web starts %d, acquires %d; want neither", n, acq)
	}
}

// ---- R3 fix round 1 (Astra R3 round 1, P1 1 and P1 2) -------------------

// P1 1: a planned first wake whose release passed and whose web is then
// refused before its exec (a fence raised between the two) reports that
// B ran (GenCancelled with Executed), so a hold leaves the hold-ran
// marker; nothing is recorded against B and no web starts.
func TestPlannedReleaseCountsWhenTheWebIsRefused(t *testing.T) {
	for _, mode := range []SwapMode{ModeHold, ModeOverlap} {
		t.Run(string(mode), func(t *testing.T) {
			r := newWakeRelRig(t)
			p := WakePlan{Boot: r.next, Mode: mode, FirstWake: true, Token: 1}
			if mode == ModeOverlap {
				p.Fallback = &r.good
			}
			r.setPlan(p)
			r.b.rmu.Lock()
			r.b.onProven = func() { raiseFence(r.a, r.rt.Host) }
			r.b.rmu.Unlock()
			ch := r.wake(r.a)
			r.nextUnit(t).done("exited", "0", "success")
			err := waitErr(t, ch)
			if err == nil || verdictOf(err) != gateNoOwnership {
				t.Fatalf("the wake = %v, want the web refused (NoOwnership)", err)
			}
			if n := r.webStarts(); n != 0 {
				t.Fatalf("%d web starts after the fence", n)
			}
			ev := r.evs.wait(t, GenCancelled)
			if !ev.Executed || ev.Gen.Build != "v2" || ev.Mode != mode || !ev.FirstWake {
				t.Fatalf("the wake's end = %+v, want v2's first wake executed (its release ran)", ev)
			}
			noBuildFailure(t, r.evs)
		})
	}
}

// P1 2: on a hold, a release that passed is execution evidence for the
// attempt, not for the web. A web error before its exec (here the staged
// start's preparation) abandons the hold with Executed, never SwapDown,
// and tells the member nothing; a web that ran and failed is still down.
func TestHoldWebErrorBeforeExecIsNotABuildFailure(t *testing.T) {
	t.Run("the web's preparation fails", func(t *testing.T) {
		f := newRelSwapFixture(t, true)
		armRootfsForTest(f.a)
		ownedWakeLeases(f.b.fakeBackend)
		f.b.gmu.Lock()
		f.b.genErr = errors.New("write the launch file: no space left on device")
		f.b.gmu.Unlock()
		ch := f.swapAsync(f.attempt(ModeHold))
		f.nextUnit(t).done("1", "0", "success")
		res := waitSwap(t, ch)
		if res.Outcome != SwapAbandoned || !res.Executed || res.Mode != ModeHold {
			t.Fatalf("the hold = %+v; want abandoned, executed (the release ran), hold", res)
		}
		for _, m := range f.sink.msgs() {
			if strings.HasPrefix(m, "wake failed") {
				t.Fatalf("the member was told the build failed: %q", m)
			}
		}
	})
	t.Run("the web ran and failed", func(t *testing.T) {
		f := newRelSwapFixture(t, true)
		armRootfsForTest(f.a)
		ownedWakeLeases(f.b.fakeBackend)
		f.a.genHealth = func(context.Context, Gen) error { return errors.New("GET / answered 500") }
		ch := f.swapAsync(f.attempt(ModeHold))
		f.nextUnit(t).done("1", "0", "success")
		if res := waitSwap(t, ch); res.Outcome != SwapDown || !res.Executed {
			t.Fatalf("the hold = %+v; want down, executed (the web ran and failed)", res)
		}
	})
}

// ---- whole-branch review round 1, P2 ------------------------------------

// A proven release failure carries the same reason at every result
// boundary: "release: " or "release timed out: " before the release's own
// text, as an overlap's SwapFailed does, so the rollout words it as the
// release's (status.ReasonRelease, ReasonReleaseTimeout) and never as an
// exit or a failed health check. Here a hold's SwapDown and a planned
// first wake's GenFailed and GenFellBack.
func TestReleaseFailureReasonsAtEveryBoundary(t *testing.T) {
	timed := map[string]release.Process{
		release.ProcessWeb:     {Command: []string{"/app/serve"}},
		release.ProcessRelease: {Command: []string{"/app/bin/rails", "db:migrate"}, TimeoutSec: 1},
	}
	for _, tc := range []struct {
		name                 string
		code, status, result string // the unit's end; "" waits for the timeout
		want                 string
	}{
		{"an exit", "exited", "1", "exit-code", "release: " + (&ReleaseError{Build: "v2", Exit: 1}).Error()},
		{"a signal", "killed", "9", "signal", "release: " + (&ReleaseError{Build: "v2", Signal: "9"}).Error()},
		{"a timeout", "", "", "", "release timed out: " + (&ReleaseError{Build: "v2", TimedOut: true, Took: time.Second}).Error()},
	} {
		t.Run("a hold, "+tc.name, func(t *testing.T) {
			f := newRelSwapFixture(t, true)
			armRootfsForTest(f.a)
			ownedWakeLeases(f.b.fakeBackend)
			if tc.code == "" {
				f.rb.rmu.Lock()
				f.rb.procs["v2"] = timed
				f.rb.rmu.Unlock()
			}
			ch := f.swapAsync(f.attempt(ModeHold))
			u := f.nextUnit(t)
			if tc.code != "" {
				u.done(tc.code, tc.status, tc.result)
			}
			if res := waitSwap(t, ch); res.Outcome != SwapDown || res.Reason != tc.want {
				t.Fatalf("the hold = %+v; want down with reason %q", res, tc.want)
			}
		})
		for _, fallback := range []bool{false, true} {
			name := "a planned first wake, " + tc.name
			if fallback {
				name += ", falling back"
			}
			t.Run(name, func(t *testing.T) {
				r := newWakeRelRig(t)
				p := WakePlan{Boot: r.next, Mode: ModeOverlap, FirstWake: true, Token: 1}
				if fallback {
					p.Fallback = &r.good
				}
				r.setPlan(p)
				if tc.code == "" {
					r.b.rmu.Lock()
					r.b.procs["v2"] = timed
					r.b.rmu.Unlock()
				}
				ch := r.wake(r.a)
				u := r.nextUnit(t)
				if tc.code != "" {
					u.done(tc.code, tc.status, tc.result)
				}
				waitErr(t, ch)
				kind := GenFailed
				if fallback {
					kind = GenFellBack
				}
				if ev := r.evs.wait(t, kind); ev.Reason != tc.want || ev.Failed.Version != "v2" {
					t.Fatalf("the wake's %s = %+v; want v2 with reason %q", kind, ev, tc.want)
				}
			})
		}
	}
}
