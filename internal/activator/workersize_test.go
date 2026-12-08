package activator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Process sizes, the agent's half (#1743, spec §6.3): a worker whose row
// names a size starts in its own slice at that size when root can do it,
// shared otherwise, and an awake copy takes a changed column at each
// worker's next start.

const (
	sizedHost   = "shop-a.example.com"
	sizedWorker = "sidekiq"
	size12g     = int64(12884901888)
	size8g      = int64(8589934592)
)

// sizedControl is the fake control with the process sizes half
// (WorkerSliceControl) and root's /size verb, every call recorded. Each
// worker start makes the worker's unit active under a fresh invocation, as
// root's start would. held is the worker slices that hold something.
type sizedControl struct {
	*fakeControl
	units *workerUnits

	smu       sync.Mutex
	slices    bool
	slicesErr error
	sizedErr  error
	// sizedSlice and plainSlice, when set, are the Slice a sized and a
	// plain start answer in place of the right one.
	sizedSlice, plainSlice *string
	starts                 int
	lastInv                string
	held                   map[string]bool
}

func (c *sizedControl) set(f func(c *sizedControl)) {
	c.smu.Lock()
	defer c.smu.Unlock()
	f(c)
}

// began is one worker start that root answered: the unit is active and
// populated under the invocation it returns.
func (c *sizedControl) began(host, name string) string {
	c.smu.Lock()
	c.starts++
	inv := fmt.Sprintf("winv-%d", c.starts)
	c.lastInv = inv
	c.smu.Unlock()
	c.units.set(instancectl.WorkerUnitName(host, name), "active", inv, true)
	return inv
}

func (c *sizedControl) RootfsWorkerSlices(context.Context) (bool, error) {
	c.rec("worker-slices")
	c.smu.Lock()
	defer c.smu.Unlock()
	return c.slices, c.slicesErr
}

func (c *sizedControl) StartRootfsWorkerSized(_ context.Context, host, name string, max, workerMax int64, img instancectl.StagedImage) (instancectl.StartResponse, error) {
	c.rec(fmt.Sprintf("start-rootfs-worker-sized %s %s memory_max=%d worker_memory_max=%d process=%s version=%s", host, name, max, workerMax, img.Process, img.Version))
	c.recImage(img)
	c.smu.Lock()
	err, slice := c.sizedErr, c.sizedSlice
	c.smu.Unlock()
	if err != nil {
		return instancectl.StartResponse{}, err
	}
	resp := instancectl.StartResponse{Unit: instancectl.WorkerUnitName(host, name), Sandbox: "systemd", InvocationID: c.began(host, name), Slice: instancectl.WorkerSliceName(host, name)}
	if slice != nil {
		resp.Slice = *slice
	}
	return resp, nil
}

func (c *sizedControl) StartRootfsWorker(ctx context.Context, host, name string, max int64, img instancectl.StagedImage) (instancectl.StartResponse, error) {
	resp, err := c.fakeControl.StartRootfsWorker(ctx, host, name, max, img)
	if err != nil {
		return instancectl.StartResponse{}, err
	}
	resp.InvocationID = c.began(host, name)
	c.smu.Lock()
	defer c.smu.Unlock()
	if c.plainSlice != nil {
		resp.Slice = *c.plainSlice
	}
	return resp, nil
}

func (c *sizedControl) Size(_ context.Context, host, size string) (instancectl.SizeReadBack, error) {
	c.rec("size " + host + " " + size)
	return instancectl.SizeReadBack{}, nil
}

// hostSlices and events are the backend's view of the copy's slices: the
// copy's own, and each held worker slice, populated.
func (c *sizedControl) hostSlices(host string) ([]string, error) {
	c.smu.Lock()
	defer c.smu.Unlock()
	out := []string{instancectl.SliceName(host)}
	for s := range c.held {
		out = append(out, s)
	}
	slices.Sort(out[1:])
	return out, nil
}

func (c *sizedControl) events(slice, unit string) (bool, bool, error) {
	if unit != "" {
		return c.units.events(slice, unit)
	}
	c.smu.Lock()
	defer c.smu.Unlock()
	return c.held[slice], c.held[slice], nil
}

// workerCalls is the calls since mark that ask root about a worker's start
// or its capability, or for a live size.
func (c *sizedControl) workerCalls(mark int) []string {
	var out []string
	for _, call := range c.callList()[mark:] {
		if strings.HasPrefix(call, "start-rootfs-worker") || call == "worker-slices" || strings.HasPrefix(call, "size ") {
			out = append(out, call)
		}
	}
	return out
}

func (c *sizedControl) mark() int { return len(c.callList()) }

var (
	_ WorkerSliceControl = (*sizedControl)(nil)
	_ RootfsControl      = (*sizedControl)(nil)
	_ SizeControl        = (*sizedControl)(nil)
)

// newSizedBackend is newWorkerBackend behind a sizedControl that
// advertises worker slices, with shop-a.example.com's rootfs row carrying
// column as its process sizes, and its web generation 7 started.
func newSizedBackend(t *testing.T, column string) (*ExecBackend, *sizedControl, registry.Route, *unitProc, Gen) {
	t.Helper()
	b, fc, _, units := newWorkerBackend(t)
	sc := &sizedControl{fakeControl: fc, units: units, slices: true, held: map[string]bool{}}
	b.Control = sc
	b.HostSlices, b.CgroupEvents = sc.hostSlices, sc.events
	rt := nestedRoute(b, sizedHost)
	rt.Runtime = registry.RuntimeRootfsV1
	rt.App, rt.Account, rt.Version = rootfsTestApp, rootfsTestAcct, "v1"
	rt.ProcessSizes = column
	if column != "" {
		// The agent's converge writes no process size without its signed
		// policy's expiry (policyColsFor).
		rt.PolicyExpiresAt = farPolicyExpiry
	}
	pointLive(t, b, sizedHost, release.VersionPath(b.OptDir, rootfsTestAcct, "v1", rootfsTestApp))
	web, g := startWorkerWeb(t, b, fc, rt, units, "SHOP_MODE=live\n")
	return b, sc, rt, web, g
}

// farPolicyExpiry is a signed policy's expiry no test clock reaches: the
// year 2100, as the registry column holds it.
const farPolicyExpiry = "4102444800"

// sizedClockStart is where a sizedCopy's clock starts, the Service's and
// the backend's alike.
const sizedClockStart = 1_700_000_000

// expiresAt is the policy_expires_at column for d after sizedClockStart.
func expiresAt(d time.Duration) string {
	return fmt.Sprint(time.Unix(sizedClockStart, 0).Add(d).Unix())
}

func sizedStart(rt registry.Route, g Gen, workerMax int64) string {
	return fmt.Sprintf("start-rootfs-worker-sized %s %s memory_max=%d worker_memory_max=%d process=%s version=%s", rt.Host, sizedWorker, g.Tier.MemoryMax, workerMax, sizedWorker, g.Build)
}

func plainStart(rt registry.Route, g Gen) string {
	return fmt.Sprintf("start-rootfs-worker %s %s memory_max=%d process=%s version=%s", rt.Host, sizedWorker, g.Tier.MemoryMax, sizedWorker, g.Build)
}

func workerMemoryVar(t *testing.T, b *ExecBackend, rt registry.Route) string {
	t.Helper()
	return envMap(t, readLaunchNamed(t, b, rt, instancectl.WorkerLaunchFileName(sizedWorker)).Env)[memoryVar]
}

func mib(memoryMax int64) string { return fmt.Sprint(memoryMax >> 20) }

// A worker whose row names a fleet size, on a root that starts worker
// slices: the capability is asked, then the sized start carries the
// worker's own limit beside web's, the worker's CARLOS_MEMORY_MIB is its
// own, and its handle records its own slice.
func TestLaunchWorkerSendsItsSize(t *testing.T) {
	t.Parallel()
	b, ctl, rt, web, g := newSizedBackend(t, "mail-jobs=8g,sidekiq=12g")
	mark := ctl.mark()
	wp, err := b.LaunchRootfsWorker(context.Background(), rt, sizedWorker, g, web)
	if err != nil {
		t.Fatalf("LaunchRootfsWorker: %v", err)
	}
	t.Cleanup(func() { stopWorker(t, wp) })
	if got, want := ctl.workerCalls(mark), []string{"worker-slices", sizedStart(rt, g, size12g)}; !slices.Equal(got, want) {
		t.Fatalf("root was asked %q, want %q", got, want)
	}
	if got := workerMemoryVar(t, b, rt); got != "12288" {
		t.Errorf("%s = %q, want 12288", memoryVar, got)
	}
	if got, want := wp.(*unitProc).WorkerSlice(), instancectl.WorkerSliceName(rt.Host, sizedWorker); got != want {
		t.Errorf("the handle's slice %q, want the worker's own %q", got, want)
	}
	// Everything but the limit is the shared launch's.
	p := b.pathsFor(rt)
	want := b.rootfsWorkerVars(rt, g, p.dbPath, web.LaunchEnv(), web.ctl != nil)
	want[memoryVar] = "12288"
	if got := envMap(t, readLaunchNamed(t, b, rt, instancectl.WorkerLaunchFileName(sizedWorker)).Env); !mapsEqual(got, want) {
		t.Errorf("worker env:\n%v\nwant the shared launch's with its own limit:\n%v", got, want)
	}
}

// A copy with no size for the worker asks root nothing new: no capability
// read, the same one start as before, web's limit in the environment.
func TestLaunchWorkerPlainAsksNothingNew(t *testing.T) {
	t.Parallel()
	for name, column := range map[string]string{"no column": "", "another worker's size": "mail-jobs=12g"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, ctl, rt, web, g := newSizedBackend(t, column)
			logSlices := 0
			b.HostSlices = func(host string) ([]string, error) { logSlices++; return ctl.hostSlices(host) }
			mark := ctl.mark()
			wp, err := b.LaunchRootfsWorker(context.Background(), rt, sizedWorker, g, web)
			if err != nil {
				t.Fatalf("LaunchRootfsWorker: %v", err)
			}
			t.Cleanup(func() { stopWorker(t, wp) })
			if got, want := ctl.callList()[mark:], []string{plainStart(rt, g)}; !slices.Equal(got, want) {
				t.Fatalf("root was asked %q, want exactly %q", got, want)
			}
			if logSlices != 0 {
				t.Errorf("a start that was not refused listed the copy's slices %d times", logSlices)
			}
			if got, want := workerMemoryVar(t, b, rt), mib(g.Tier.MemoryMax); got != want {
				t.Errorf("%s = %q, want web's %q", memoryVar, got, want)
			}
			p := b.pathsFor(rt)
			if got, want := readLaunchNamed(t, b, rt, instancectl.WorkerLaunchFileName(sizedWorker)).Env, rootfsLaunchEnv(b.rootfsWorkerVars(rt, g, p.dbPath, web.LaunchEnv(), web.ctl != nil)); !slices.Equal(got, want) {
				t.Errorf("worker env:\n%v\nwant rootfsWorkerVars exactly:\n%v", got, want)
			}
			if got, want := wp.(*unitProc).WorkerSlice(), instancectl.SliceName(rt.Host); got != want {
				t.Errorf("the handle's slice %q, want the copy's %q", got, want)
			}
		})
	}
}

// A size this box does not know as a fleet size (the registry checks only
// the column's shape) starts the worker shared, said once, and asks root
// for no capability: there is nothing to send.
func TestLaunchWorkerUnknownSizeStartsShared(t *testing.T) {
	for _, size := range []string{"10g", "xlarge", "12G"} {
		t.Run(size, func(t *testing.T) {
			c := newSizedCopy(t, "sidekiq="+size, true, false)
			logs := captureLogLines(t)
			mark := c.ctl.mark()
			c.firstStart(t)
			if got, want := c.ctl.workerCalls(mark), []string{plainStart(c.rt, c.g)}; !slices.Equal(got, want) {
				t.Fatalf("root was asked %q, want %q", got, want)
			}
			if got, want := workerMemoryVar(t, c.b, c.rt), mib(c.g.Tier.MemoryMax); got != want {
				t.Errorf("%s = %q, want web's %q", memoryVar, got, want)
			}
			if !c.a.WorkerShared(c.rt.Host, sizedWorker) {
				t.Error("WorkerShared is false for a worker started shared under a named size")
			}
			if n := logs.matching(c.rt.Host, "worker sidekiq", "is not a fleet size known to this box"); n != 1 {
				t.Errorf("%d lines say the size is unknown, want 1:\n%s", n, logs)
			}
		})
	}
}

// Root without the capability (an older root beside a newer agent, spec
// §6.8), whether it answers false or its channel lacks the verb: the
// plain start, web's limit in the environment, WorkerShared true, and one
// line saying so.
func TestLaunchWorkerCapabilityFallback(t *testing.T) {
	for _, tc := range []struct {
		name    string
		hasVerb bool
		asked   []string
	}{
		{"root answers no worker slices", true, []string{"worker-slices"}},
		{"the channel has no such verb", false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newSizedCopy(t, "sidekiq=12g", false, !tc.hasVerb)
			logs := captureLogLines(t)
			mark := c.ctl.mark()
			c.firstStart(t)
			if got, want := c.ctl.workerCalls(mark), append(slices.Clone(tc.asked), plainStart(c.rt, c.g)); !slices.Equal(got, want) {
				t.Fatalf("root was asked %q, want %q", got, want)
			}
			if got, want := workerMemoryVar(t, c.b, c.rt), mib(c.g.Tier.MemoryMax); got != want {
				t.Errorf("%s = %q, want web's %q", memoryVar, got, want)
			}
			if !c.a.WorkerShared(c.rt.Host, sizedWorker) {
				t.Error("WorkerShared is false for a worker root started in the copy's slice under a named size")
			}
			if c.a.WorkerShared(c.rt.Host, "mail-jobs") {
				t.Error("WorkerShared is true for a worker the row names no size for")
			}
			if n := logs.matching(c.rt.Host, "worker sidekiq", "does not yet start a worker in its own slice"); n != 1 {
				t.Errorf("%d lines say the worker starts shared, want 1:\n%s", n, logs)
			}
		})
	}
}

// A capability that cannot be read is no fallback: the launch is refused
// with nothing written, bound or started, and the next one asks again.
func TestLaunchWorkerCapabilityUnreadRefuses(t *testing.T) {
	t.Parallel()
	b, ctl, rt, web, g := newSizedBackend(t, "sidekiq=12g")
	ctl.set(func(c *sizedControl) { c.slicesErr = errors.New("instance control socket: connection refused") })
	mark := ctl.mark()
	p, err := b.LaunchRootfsWorker(context.Background(), rt, sizedWorker, g, web)
	if p != nil || !errors.Is(err, errRootfsRefused) || startMayHaveRun(p, err) {
		t.Fatalf("LaunchRootfsWorker = %v, %v; want a refusal that started nothing", p, err)
	}
	if got, want := ctl.workerCalls(mark), []string{"worker-slices"}; !slices.Equal(got, want) {
		t.Fatalf("root was asked %q, want %q", got, want)
	}
	if _, err := os.Stat(workerLaunchPath(b, rt, sizedWorker)); !os.IsNotExist(err) {
		t.Errorf("a launch file was left: %v", err)
	}
	if socketBound(b.workerLogSocket(rt.Host, sizedWorker)) {
		t.Error("the worker's log listener was left bound")
	}
}

// Carries (a) and (b): root refuses, before systemctl start, a capped
// start whose slice is not empty (a start asked again after a lost
// answer, or a stray) and an uncapped start whose old slice is not. With
// the worker's own slice holding something the refusal is not "nothing
// ran": the launch comes back uncertain with a handle that keeps the files
// and the listener, and whose stop asks root to stop the worker by name.
// With the slice empty, or only another worker's held, it is the plain
// refusal it always was.
func TestLaunchWorkerRefusedOverAHeldSlice(t *testing.T) {
	t.Parallel()
	refused := fmt.Errorf("%w: instance control /start: 409: not starting: its slice is not empty", instancectl.ErrStartRefused)
	for _, tc := range []struct {
		name, column, held string
		uncertain          bool
	}{
		{"a capped start, its slice held", "sidekiq=12g", sizedWorker, true},
		{"an uncapped start, its old slice held", "", sizedWorker, true},
		{"a capped start, its slice empty", "sidekiq=12g", "", false},
		{"an uncapped start, no slice", "", "", false},
		{"a capped start, another worker's slice held", "sidekiq=12g", "mail-jobs", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, ctl, rt, web, g := newSizedBackend(t, tc.column)
			ctl.set(func(c *sizedControl) {
				c.sizedErr = refused
				if tc.held != "" {
					c.held[instancectl.WorkerSliceName(rt.Host, tc.held)] = true
				}
			})
			ctl.fakeControl.startErr = refused
			mark := ctl.mark()
			p, err := b.LaunchRootfsWorker(context.Background(), rt, sizedWorker, g, web)
			if !errors.Is(err, instancectl.ErrStartRefused) {
				t.Fatalf("LaunchRootfsWorker = %v, %v; want root's refusal", p, err)
			}
			launch := workerLaunchPath(b, rt, sizedWorker)
			if !tc.uncertain {
				if p != nil || !errors.Is(err, errRootfsRefused) || startMayHaveRun(p, err) {
					t.Fatalf("LaunchRootfsWorker = %v, %v; want a refusal that started nothing", p, err)
				}
				if _, err := os.Stat(launch); !os.IsNotExist(err) {
					t.Errorf("a refused start's launch file: %v", err)
				}
				return
			}
			if p == nil || !startMayHaveRun(nil, err) || errors.Is(err, errRootfsRefused) {
				t.Fatalf("LaunchRootfsWorker = %v, %v; want a handle and an uncertain start", p, err)
			}
			if _, err := os.Stat(launch); err != nil {
				t.Errorf("the launch file of a worker that may run: %v", err)
			}
			if !socketBound(b.workerLogSocket(rt.Host, sizedWorker)) {
				t.Error("the log listener of a worker that may run was closed")
			}
			if p.Exited() {
				t.Error("the handle reads exited before anything proved the worker gone")
			}
			if stops := len(ctl.workerStops(mark)); stops != 0 {
				t.Fatalf("the launch itself stopped the worker %d times", stops)
			}
			// The caller's proof: root stops the worker by name, the
			// handle lets its listener go.
			stopWorker(t, p)
			if stops := ctl.workerStops(mark); len(stops) != 1 {
				t.Fatalf("stops %q, want one stop of the worker by name", stops)
			}
			if !p.Exited() || socketBound(b.workerLogSocket(rt.Host, sizedWorker)) {
				t.Error("after its stop the handle still holds the worker's listener")
			}
		})
	}
}

func (c *sizedControl) workerStops(mark int) []string {
	var out []string
	for _, call := range c.callList()[mark:] {
		if strings.HasPrefix(call, "stop-rootfs ") && strings.Contains(call, "role=worker") && strings.Contains(call, "worker="+sizedWorker) {
			out = append(out, call)
		}
	}
	return out
}

// Carry (c): the slice root reports is checked against the start that was
// asked, beside the start's identity. A start in the other of the two
// slices, or in one that is neither, may run: it comes back uncertain
// with a handle, so the caller's proof stops it and the listener is let
// go, never leaked with a nil handle.
func TestLaunchWorkerChecksTheSliceRootReports(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, column string
		reported     func(rt registry.Route) string
	}{
		{"asked capped, started in the copy's slice", "sidekiq=12g", func(rt registry.Route) string { return instancectl.SliceName(rt.Host) }},
		{"asked capped, no slice reported", "sidekiq=12g", func(registry.Route) string { return "" }},
		{"asked capped, another worker's slice", "sidekiq=12g", func(rt registry.Route) string { return instancectl.WorkerSliceName(rt.Host, "mail-jobs") }},
		{"asked capped, another copy's worker slice", "sidekiq=12g", func(registry.Route) string { return instancectl.WorkerSliceName("shop-b.example.com", sizedWorker) }},
		{"asked shared, started in its own slice", "", func(rt registry.Route) string { return instancectl.WorkerSliceName(rt.Host, sizedWorker) }},
		{"asked shared, a slice that is neither", "", func(registry.Route) string { return "system.slice" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, ctl, rt, web, g := newSizedBackend(t, tc.column)
			reported := tc.reported(rt)
			ctl.set(func(c *sizedControl) { c.sizedSlice, c.plainSlice = &reported, &reported })
			mark := ctl.mark()
			p, err := b.LaunchRootfsWorker(context.Background(), rt, sizedWorker, g, web)
			if p == nil || err == nil || !startMayHaveRun(nil, err) {
				t.Fatalf("LaunchRootfsWorker = %v, %v; want a handle and an uncertain start", p, err)
			}
			if _, err := os.Stat(workerLaunchPath(b, rt, sizedWorker)); err != nil {
				t.Errorf("the launch file of a worker that runs: %v", err)
			}
			stopWorker(t, p)
			if stops := ctl.workerStops(mark); len(stops) == 0 {
				t.Fatal("the handle's stop did not ask root to stop the worker")
			}
			waitFor(t, "the handle to let the listener go", func() bool {
				return workerReleased(p) && !socketBound(b.workerLogSocket(rt.Host, sizedWorker))
			})
		})
	}
}

// resizeSpy is the production backend with every live size call counted.
type resizeSpy struct {
	*SplitBackend
	calls atomic.Int32
}

func (s *resizeSpy) ResizeLive(ctx context.Context, rt registry.Route, size cgroup.Size) (instancectl.SizeReadBack, error) {
	s.calls.Add(1)
	return s.SplitBackend.ResizeLive(ctx, rt, size)
}

// sizedCopy is shop-a.example.com awake in a Service over the production
// backend and a sizedControl: its web generation runs, sidekiq is declared
// and pending, and the local registry (a.Routes) holds its row.
type sizedCopy struct {
	a      *Service
	b      *ExecBackend
	ctl    *sizedControl
	spy    *resizeSpy
	routes *liveRoutes
	clk    *fakeClock
	rt     registry.Route
	g      Gen
	e      *actEntry
}

// newSizedCopy wakes the copy with column on its row. slices is whether
// root advertises worker slices; noVerb gives the backend a channel with
// no process sizes half at all.
func newSizedCopy(t *testing.T, column string, slices, noVerb bool) *sizedCopy {
	t.Helper()
	expires := ""
	if column != "" {
		expires = farPolicyExpiry
	}
	return newSizedCopyUntil(t, column, expires, slices, noVerb)
}

// newSizedCopyUntil is newSizedCopy with the row's policy_expires_at as
// given: the signed policy's expiry the wake's row recorded.
func newSizedCopyUntil(t *testing.T, column, expires string, slices, noVerb bool) *sizedCopy {
	t.Helper()
	b, ctl, rt, web, g := newSizedBackend(t, column)
	rt.PolicyExpiresAt = expires
	ctl.set(func(c *sizedControl) { c.slices = slices })
	if noVerb {
		b.Control = noWorkerSlices{ctl}
	}
	spy := &resizeSpy{SplitBackend: productionBackend(t, b)}
	a := newTrackedService(t, Config{Bucket: "test-bucket"}, spy, nil)
	armRootfsForTest(a)
	clk := &fakeClock{t: time.Unix(sizedClockStart, 0)}
	a.now, b.now = clk.now, clk.now
	routes := &liveRoutes{rows: map[string]registry.Route{rt.Host: rt}}
	a.Routes = routes
	t.Cleanup(func() { a.Shutdown(context.Background()) })
	writeDeclaredManifest(t, b, g.Build, g.Digest, map[string]release.Process{
		release.ProcessWeb: {Command: []string{"/app/serve"}}, sizedWorker: {Command: []string{"/app/sidekiq"}},
	}, nil)
	e := &actEntry{host: rt.Host, route: rt, state: actWaking}
	a.mu.Lock()
	a.entries[rt.Host] = e
	a.mu.Unlock()
	a.declareRootfsWorkers(e, rt, &wokenInstance{gen: g, proc: web, rep: &fakeRep{}})
	a.mu.Lock()
	e.state, e.gen, e.proc, e.rep = actAwake, g, web, &fakeRep{}
	a.mu.Unlock()
	c := &sizedCopy{a: a, b: b, ctl: ctl, spy: spy, routes: routes, clk: clk, rt: rt, g: g, e: e}
	t.Cleanup(func() {
		a.mu.Lock()
		e.state = actStopping
		a.mu.Unlock()
		if !a.stopRootfsWorkers(e) {
			t.Error("the copy's workers were not proven gone at the test's end")
		}
		a.mu.Lock()
		delete(a.entries, rt.Host)
		a.mu.Unlock()
	})
	return c
}

// noWorkerSlices is a rootfs channel from before process sizes: every verb
// of the fake but the two of WorkerSliceControl.
type noWorkerSlices struct{ c *sizedControl }

func (n noWorkerSlices) Start(ctx context.Context, host string, role instancectl.Role, max int64) (instancectl.StartResponse, error) {
	return n.c.Start(ctx, host, role, max)
}
func (n noWorkerSlices) Seed(ctx context.Context, host string, max int64) (instancectl.SeedResponse, error) {
	return n.c.Seed(ctx, host, max)
}
func (n noWorkerSlices) Cmd(ctx context.Context, host string, max int64) (instancectl.StartResponse, error) {
	return n.c.Cmd(ctx, host, max)
}
func (n noWorkerSlices) CmdStatus(ctx context.Context, host, inv string) (instancectl.CmdStatus, error) {
	return n.c.CmdStatus(ctx, host, inv)
}
func (n noWorkerSlices) Stop(ctx context.Context, host string, role instancectl.Role) error {
	return n.c.Stop(ctx, host, role)
}
func (n noWorkerSlices) Reset(ctx context.Context, host string, role instancectl.Role) error {
	return n.c.Reset(ctx, host, role)
}
func (n noWorkerSlices) Sweep(ctx context.Context) (instancectl.SweepResponse, error) {
	return n.c.Sweep(ctx)
}
func (n noWorkerSlices) Ready(ctx context.Context) error { return n.c.Ready(ctx) }
func (n noWorkerSlices) StartRootfs(ctx context.Context, host string, gen uint64, max int64, img instancectl.StagedImage) (instancectl.StartResponse, error) {
	return n.c.StartRootfs(ctx, host, gen, max, img)
}
func (n noWorkerSlices) StartRootfsWorker(ctx context.Context, host, name string, max int64, img instancectl.StagedImage) (instancectl.StartResponse, error) {
	return n.c.StartRootfsWorker(ctx, host, name, max, img)
}
func (n noWorkerSlices) StopRootfs(ctx context.Context, host string, role instancectl.Role, gen uint64, worker string, kill bool) error {
	return n.c.StopRootfs(ctx, host, role, gen, worker, kill)
}
func (n noWorkerSlices) CmdRootfs(ctx context.Context, host string, max int64, img instancectl.StagedImage) (instancectl.StartResponse, error) {
	return n.c.CmdRootfs(ctx, host, max, img)
}
func (n noWorkerSlices) CmdStatusRootfs(ctx context.Context, host, inv string) (instancectl.CmdStatus, error) {
	return n.c.CmdStatusRootfs(ctx, host, inv)
}
func (n noWorkerSlices) ReadyRootfs(ctx context.Context) error { return n.c.ReadyRootfs(ctx) }

var _ RootfsControl = noWorkerSlices{}

// A channel without the two verbs is still a rootfs channel, and has no
// worker slices (pre-flight C5): widening RootfsControl itself would have
// turned every such channel into errNoRootfsControl.
func TestAChannelWithoutWorkerSlicesIsStillARootfsChannel(t *testing.T) {
	t.Parallel()
	var c Control = noWorkerSlices{&sizedControl{fakeControl: &fakeControl{}}}
	if _, ok := c.(WorkerSliceControl); ok {
		t.Fatal("the fixture has the process sizes verbs; it proves nothing")
	}
	b := &ExecBackend{Control: c}
	if _, err := b.rootfsControl(); err != nil {
		t.Fatalf("rootfsControl: %v", err)
	}
}

// tick runs the supervisor once and waits for the starts and proofs it
// began.
func (c *sizedCopy) tick(t *testing.T) {
	t.Helper()
	c.a.mu.Lock()
	c.a.superviseRootfsLocked(c.e)
	c.a.mu.Unlock()
	waitFor(t, "the tick's worker starts and proofs", func() bool {
		c.a.mu.Lock()
		defer c.a.mu.Unlock()
		for _, wk := range c.e.rootfsWorkers {
			if wk.starting {
				return false
			}
		}
		return len(c.e.workerProofs) == 0
	})
}

func (c *sizedCopy) running() bool {
	c.a.mu.Lock()
	defer c.a.mu.Unlock()
	wk := c.e.rootfsWorkers[sizedWorker]
	return wk != nil && !wk.starting && wk.proc != nil && !wk.startFailed && !workerEnded(wk.proc)
}

// firstStart is the tick's first pass: the pending worker starts.
func (c *sizedCopy) firstStart(t *testing.T) {
	t.Helper()
	c.tick(t)
	if !c.running() {
		t.Fatalf("sidekiq is not running after the first tick; calls:\n%s", c.ctl.joined())
	}
}

// setColumn is the agent's converge of a new process_sizes column, then
// the sweep's size pass: the registry row changes, PolicyChanged says so
// (NoteSize), and the pass runs to its end. Whatever the column, the pass
// makes no live size call and never takes the resize mark.
func (c *sizedCopy) setColumn(t *testing.T, column string) {
	t.Helper()
	expires := ""
	if column != "" {
		expires = farPolicyExpiry
	}
	c.setColumnUntil(t, column, expires)
}

// setColumnUntil is setColumn with the policy_expires_at the converge
// writes beside the column.
func (c *sizedCopy) setColumnUntil(t *testing.T, column, expires string) {
	t.Helper()
	rt := c.rt
	rt.ProcessSizes, rt.PolicyExpiresAt = column, expires
	c.routes.put(rt)
	c.a.NoteSize(c.rt.Host)
	c.a.mu.Lock()
	c.a.retrySizeLocked(c.e)
	checking := c.e.sizeChecking
	c.a.mu.Unlock()
	if !checking {
		t.Fatal("no size pass began for a noted column")
	}
	waitFor(t, "the size pass to finish", func() bool { return c.a.sizeIdleForTest(c.rt.Host) })
	c.a.mu.Lock()
	defer c.a.mu.Unlock()
	if c.e.ops.resizing || c.e.ops.resizeDone != nil || c.e.sizeOwed {
		t.Fatalf("after a workers-only change: resizing %v, owed %v", c.e.ops.resizing, c.e.sizeOwed)
	}
	if got := c.spy.calls.Load(); got != 0 {
		t.Fatalf("a workers-only change made %d live size calls (the resize mark is taken only for one)", got)
	}
	if c.e.route.ProcessSizes != c.rt.ProcessSizes {
		t.Fatalf("the awake entry's route was rewritten to %q", c.e.route.ProcessSizes)
	}
	if !c.e.pendingProcessSizesSet || c.e.pendingProcessSizes != column || c.e.processSizesSeen != column {
		t.Fatalf("pending %q (set %v), seen %q; want %q", c.e.pendingProcessSizes, c.e.pendingProcessSizesSet, c.e.processSizesSeen, column)
	}
	if c.e.pendingPolicyExpiresAt != expires {
		t.Fatalf("pending policy expiry %q, want %q: the size is read with the expiry it was signed with", c.e.pendingPolicyExpiresAt, expires)
	}
}

// handOver is an overlap swap's step 8 as the worker set sees it: the
// entry's generation moves on, the old set is stopped and proven, the new
// one registered, and the tick starts it.
func (c *sizedCopy) handOver(t *testing.T) {
	t.Helper()
	c.a.mu.Lock()
	c.e.gen.N++
	c.g = c.e.gen
	c.a.mu.Unlock()
	c.a.handOverRootfsWorkers(c.e)
	c.tick(t)
	if !c.running() {
		t.Fatalf("sidekiq is not running after the handover; calls:\n%s", c.ctl.joined())
	}
}

// crashRestart ends the running worker as a crash and runs the ticks that
// note the exit and, past its backoff, start it again.
func (c *sizedCopy) crashRestart(t *testing.T) {
	t.Helper()
	c.ctl.smu.Lock()
	inv := c.ctl.lastInv
	c.ctl.smu.Unlock()
	c.ctl.units.set(instancectl.WorkerUnitName(c.rt.Host, sizedWorker), "inactive", inv, false)
	waitFor(t, "the worker's handle to end", func() bool { return !c.running() })
	c.tick(t) // notes the exit
	c.clk.advance(sidecarRestartMax + time.Second)
	c.tick(t) // restarts it
	if !c.running() {
		t.Fatalf("sidekiq is not running after its restart; calls:\n%s", c.ctl.joined())
	}
}

// starts is the worker starts root was asked for since mark.
func (c *sizedCopy) starts(mark int) []string {
	var out []string
	for _, call := range c.ctl.callList()[mark:] {
		if strings.HasPrefix(call, "start-rootfs-worker") {
			out = append(out, call)
		}
	}
	return out
}

// Ruling 12: an awake copy takes a changed process_sizes column beside
// pendingSize. Woken with no column, the row gains sidekiq=12g: the next
// worker start, a handover's, is the sized one at 12g. The column moves to
// 8g: a crash restart sends 8g. The column is cleared: the next start is
// the plain one. No pass makes a /size call or takes the resize mark, the
// entry's route is never written, and nothing restarts a running worker
// for a column change.
func TestAwakeCopyTakesAChangedProcessSize(t *testing.T) {
	c := newSizedCopy(t, "", true, false)
	mark := c.ctl.mark()
	c.firstStart(t)
	if got, want := c.ctl.workerCalls(mark), []string{plainStart(c.rt, c.g)}; !slices.Equal(got, want) {
		t.Fatalf("the woken copy's first start asked %q, want %q", got, want)
	}
	if c.a.WorkerShared(c.rt.Host, sizedWorker) {
		t.Fatal("WorkerShared with no size named")
	}

	// The column gains sidekiq=12g while the copy is awake.
	mark = c.ctl.mark()
	c.setColumn(t, "sidekiq=12g")
	if got := c.ctl.workerCalls(mark); len(got) != 0 {
		t.Fatalf("a column change asked root %q; the running worker is left alone", got)
	}
	if !c.a.WorkerShared(c.rt.Host, sizedWorker) {
		t.Error("WorkerShared is false while the running worker waits for its next start to take its size")
	}
	c.handOver(t)
	if got, want := c.starts(mark), []string{sizedStart(c.rt, c.g, size12g)}; !slices.Equal(got, want) {
		t.Fatalf("the handed-over start asked %q, want %q", got, want)
	}
	if got := workerMemoryVar(t, c.b, c.rt); got != "12288" {
		t.Errorf("%s = %q after the handover, want 12288", memoryVar, got)
	}
	if c.a.WorkerShared(c.rt.Host, sizedWorker) {
		t.Error("WorkerShared for a worker running in its own slice")
	}

	// 12g to 8g: a crash restart sends 8g.
	mark = c.ctl.mark()
	c.setColumn(t, "sidekiq=8g")
	if got := c.ctl.workerCalls(mark); len(got) != 0 {
		t.Fatalf("a column change asked root %q", got)
	}
	c.crashRestart(t)
	if got, want := c.starts(mark), []string{sizedStart(c.rt, c.g, size8g)}; !slices.Equal(got, want) {
		t.Fatalf("the crash restart asked %q, want %q", got, want)
	}
	if got := workerMemoryVar(t, c.b, c.rt); got != "8192" {
		t.Errorf("%s = %q after the restart, want 8192", memoryVar, got)
	}

	// Cleared: the next start is the plain one, with no capability read.
	mark = c.ctl.mark()
	c.setColumn(t, "")
	c.crashRestart(t)
	if got, want := c.ctl.workerCalls(mark), []string{plainStart(c.rt, c.g)}; !slices.Equal(got, want) {
		t.Fatalf("after the column was cleared root was asked %q, want %q", got, want)
	}
	if got, want := workerMemoryVar(t, c.b, c.rt), mib(c.g.Tier.MemoryMax); got != want {
		t.Errorf("%s = %q after the clear, want web's %q", memoryVar, got, want)
	}
	if c.a.WorkerShared(c.rt.Host, sizedWorker) {
		t.Error("WorkerShared after the size was cleared")
	}
	for _, call := range c.ctl.callList() {
		if strings.HasPrefix(call, "size ") {
			t.Errorf("root's /size was called: %q", call)
		}
	}
}

// Size and process_sizes change together: the web resize runs and is
// retried exactly as with Size alone, and the workers' column is recorded
// on the first pass even though that pass's web write failed.
func TestSizePassWithWebAndWorkerChange(t *testing.T) {
	t.Parallel()
	f := newSizeFixture(t, "", half)
	var failing atomic.Bool
	failing.Store(true)
	f.b.setSizeHook(func(size cgroup.Size) (instancectl.SizeReadBack, error) {
		if failing.Load() {
			return instancectl.SizeReadBack{}, errSize502
		}
		return sizeApplied(size, half), nil
	})
	pending := func() (col string, set bool, seen string, owed bool) {
		f.a.mu.Lock()
		defer f.a.mu.Unlock()
		e := f.a.entries[f.host]
		return e.pendingProcessSizes, e.pendingProcessSizesSet, e.processSizesSeen, e.sizeOwed
	}
	f.routes.mu.Lock()
	rt := f.routes.rows[f.host]
	rt.Size, rt.ProcessSizes = "xlarge", "sidekiq=12g"
	f.routes.rows[f.host] = rt
	f.routes.mu.Unlock()
	f.a.NoteSize(f.host)

	f.sweep(t) // the web write fails
	if col, set, seen, owed := pending(); !set || col != "sidekiq=12g" || seen != "sidekiq=12g" || !owed {
		t.Fatalf("after the first pass: pending %q (set %v), seen %q, web write owed %v; want the column recorded and the write owed", col, set, seen, owed)
	}
	if st := f.state(t); st.Want.Name != "xlarge" {
		t.Fatalf("SizeState = %+v, want xlarge pending for the next swap", st)
	}
	f.sweep(t) // still failing: owed again
	failing.Store(false)
	f.sweep(t) // applied
	f.sweep(t) // nothing left to do
	if got, want := f.sizeEvents(), []string{sizeEv("xlarge"), sizeEv("xlarge"), sizeEv("xlarge")}; !slices.Equal(got, want) {
		t.Fatalf("size calls %v, want %v: one per pass until applied, as with Size alone", got, want)
	}
	if col, set, seen, owed := pending(); !set || col != "sidekiq=12g" || seen != "sidekiq=12g" || owed {
		t.Fatalf("at the end: pending %q (set %v), seen %q, owed %v", col, set, seen, owed)
	}
	f.a.mu.Lock()
	e := f.a.entries[f.host]
	routeCol, workerCol := e.route.ProcessSizes, f.a.workerRouteLocked(e).ProcessSizes
	sized := f.a.sizedRouteLocked(e)
	f.a.mu.Unlock()
	if routeCol != "" || workerCol != "sidekiq=12g" {
		t.Errorf("the entry's route carries %q and a worker start reads %q; want the route untouched and the start reading the new column", routeCol, workerCol)
	}
	if sized.Size != "xlarge" || sized.ProcessSizes != "" {
		t.Errorf("sizedRouteLocked = size %q, process sizes %q; want only Size swapped", sized.Size, sized.ProcessSizes)
	}

	// A workers-only change after that: recorded, and no size call.
	f.routes.mu.Lock()
	rt = f.routes.rows[f.host]
	rt.ProcessSizes = "sidekiq=8g"
	f.routes.rows[f.host] = rt
	f.routes.mu.Unlock()
	f.a.NoteSize(f.host)
	f.sweep(t)
	if col, _, _, owed := pending(); col != "sidekiq=8g" || owed {
		t.Fatalf("after a workers-only change: pending %q, owed %v", col, owed)
	}
	if got := f.sizeEvents(); len(got) != 3 {
		t.Fatalf("a workers-only change made a size call: %v", got)
	}
}

// backstopPass runs the size pass the slow backstop starts, with no
// NoteSize: the converge writes an expiry-only change silently (a re-sign
// that leaves every column as it was), so the backstop is what reads it.
func (c *sizedCopy) backstopPass(t *testing.T) {
	t.Helper()
	c.a.mu.Lock()
	c.a.retrySizeLocked(c.e) // the wake's row is recorded, and the backstop clock starts
	c.a.mu.Unlock()
	c.clk.advance(sizeBackstop)
	c.a.mu.Lock()
	c.a.retrySizeLocked(c.e)
	checking := c.e.sizeChecking
	c.a.mu.Unlock()
	if !checking {
		t.Fatal("no backstop size pass began")
	}
	waitFor(t, "the size pass to finish", func() bool { return c.a.sizeIdleForTest(c.rt.Host) })
	if got := c.spy.calls.Load(); got != 0 {
		t.Fatalf("the backstop pass made %d live size calls", got)
	}
}

// Review C round 1, P1: a cached process size expires at the point of use.
// The copy woke on a signed policy that expires an hour later, and its
// worker started capped. The policy expires and reconcile has not run
// since (the row still names the size): the worker's next start is the
// shared one, as for a row with no size, with no capability read, and the
// copy reports it shared. It is what an expired policy means for the
// egress allow (closed at expiry, whatever the row says) and for web's
// size (the build's tier once reconcile clears the column).
func TestWorkerRestartAfterPolicyExpiryStartsShared(t *testing.T) {
	c := newSizedCopyUntil(t, "sidekiq=12g", expiresAt(time.Hour), true, false)
	mark := c.ctl.mark()
	c.firstStart(t)
	if got, want := c.ctl.workerCalls(mark), []string{"worker-slices", sizedStart(c.rt, c.g, size12g)}; !slices.Equal(got, want) {
		t.Fatalf("the first start, an hour before expiry, asked %q, want %q", got, want)
	}

	// The expiry is reached; no reconcile or size pass runs.
	c.clk.advance(time.Hour)
	mark = c.ctl.mark()
	c.crashRestart(t)
	if got, want := c.ctl.workerCalls(mark), []string{plainStart(c.rt, c.g)}; !slices.Equal(got, want) {
		t.Fatalf("a restart after the policy expired asked root %q, want exactly %q", got, want)
	}
	if got, want := workerMemoryVar(t, c.b, c.rt), mib(c.g.Tier.MemoryMax); got != want {
		t.Errorf("%s = %q after expiry, want web's %q", memoryVar, got, want)
	}
	if !c.a.WorkerShared(c.rt.Host, sizedWorker) {
		t.Error("the row still names a size and the worker runs in the copy's slice: WorkerShared is false")
	}
	if got, _ := c.routes.Get(c.rt.Host); got == nil || got.ProcessSizes != "sidekiq=12g" {
		t.Fatalf("the fixture's row changed: %+v; reconcile was meant to be paused", got)
	}
}

// Review C round 1, P1: a same-size renewal before expiry keeps capped
// starts working. A re-sign leaves process_sizes as it was and moves only
// the expiry, which the converge writes with no PolicyChanged; the
// backstop size pass records the new expiry with the unchanged column. A
// restart past the first expiry, before the renewal's, is still capped.
func TestSameSizeRenewalKeepsCappedStarts(t *testing.T) {
	c := newSizedCopyUntil(t, "sidekiq=12g", expiresAt(time.Hour), true, false)
	c.firstStart(t)

	renewed := c.rt
	renewed.PolicyExpiresAt = expiresAt(73 * time.Hour)
	c.routes.put(renewed)
	mark := c.ctl.mark()
	c.backstopPass(t)
	if got := c.ctl.workerCalls(mark); len(got) != 0 {
		t.Fatalf("a renewal asked root %q", got)
	}
	c.a.mu.Lock()
	routeExp, pendingExp, pendingCol := c.e.route.PolicyExpiresAt, c.e.pendingPolicyExpiresAt, c.e.pendingProcessSizes
	c.a.mu.Unlock()
	if routeExp != c.rt.PolicyExpiresAt || pendingExp != renewed.PolicyExpiresAt || pendingCol != "sidekiq=12g" {
		t.Fatalf("after the renewal: route expiry %q, pending %q with column %q; want the route untouched and the renewal pending with the same column", routeExp, pendingExp, pendingCol)
	}

	// Past the first expiry, well before the renewal's.
	c.clk.advance(time.Hour)
	mark = c.ctl.mark()
	c.crashRestart(t)
	if got, want := c.ctl.workerCalls(mark), []string{"worker-slices", sizedStart(c.rt, c.g, size12g)}; !slices.Equal(got, want) {
		t.Fatalf("a restart after a same-size renewal asked %q, want %q", got, want)
	}
	if c.a.WorkerShared(c.rt.Host, sizedWorker) {
		t.Error("WorkerShared for a worker running capped on a renewed policy")
	}
}

// The plain case: a copy with no process size whose policy is renewed
// (an egress allow, say) records nothing for its workers, and its pass is
// today's: the registry read, no root call.
func TestPlainCopyRenewalRecordsNothingForWorkers(t *testing.T) {
	c := newSizedCopyUntil(t, "", expiresAt(time.Hour), true, false)
	c.firstStart(t)
	renewed := c.rt
	renewed.PolicyExpiresAt = expiresAt(73 * time.Hour)
	c.routes.put(renewed)
	mark := c.ctl.mark()
	c.backstopPass(t)
	if got := c.ctl.callList()[mark:]; len(got) != 0 {
		t.Fatalf("a plain copy's renewal asked root %q", got)
	}
	c.a.mu.Lock()
	set, exp := c.e.pendingProcessSizesSet, c.e.pendingPolicyExpiresAt
	c.a.mu.Unlock()
	if set || exp != "" {
		t.Fatalf("a plain copy's renewal recorded process sizes (set %v, expiry %q)", set, exp)
	}
}

// At the backend, the point of use: a row naming a size whose signed
// policy is not in force starts the worker shared, as for a row with no
// size, and asks root nothing new. The rule is the egress allow's
// (internal/host/egress_source.go): an expiry that is not a positive Unix
// time is none, and the policy is in force only strictly before it.
func TestLaunchWorkerPolicyNotInForceStartsShared(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	for name, tc := range map[string]struct {
		expires string
		capped  bool
	}{
		"no expiry recorded": {"", false},
		"zero":               {"0", false},
		"not a time":         {"soon", false},
		"expired":            {"1799999999", false},
		"expiring now":       {"1800000000", false},
		"in force":           {"1800000001", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, ctl, rt, web, g := newSizedBackend(t, "sidekiq=12g")
			b.now = func() time.Time { return now }
			rt.PolicyExpiresAt = tc.expires
			mark := ctl.mark()
			wp, err := b.LaunchRootfsWorker(context.Background(), rt, sizedWorker, g, web)
			if err != nil {
				t.Fatalf("LaunchRootfsWorker: %v", err)
			}
			t.Cleanup(func() { stopWorker(t, wp) })
			want := []string{plainStart(rt, g)}
			if tc.capped {
				want = []string{"worker-slices", sizedStart(rt, g, size12g)}
			}
			if got := ctl.workerCalls(mark); !slices.Equal(got, want) {
				t.Fatalf("root was asked %q, want exactly %q", got, want)
			}
		})
	}
}
