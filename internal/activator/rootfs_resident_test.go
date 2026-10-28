package activator

// Rootfs apps Plan 3 Task 8: residency, the always-on rootfs instance
// (spec §5.6). Started at boot with no request, restarted after a crash or
// a lost lease with a backoff a request cannot bypass, never stopped for
// idleness, at most four starts in flight, and every start through the
// same admission and wake as a request's (INV-3, INV-4). Not parallel:
// several tests shrink residentPoll or capture the log.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/rolloutwords"
)

// fakeResidents is a ResidentLister a test drives: the rows it lists, or an
// error, and how often it was asked.
type fakeResidents struct {
	mu     sync.Mutex
	routes []registry.Route
	err    error
	calls  int
}

func (f *fakeResidents) ResidentInstances() ([]registry.Route, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return append([]registry.Route(nil), f.routes...), nil
}

func (f *fakeResidents) set(routes ...registry.Route) {
	f.mu.Lock()
	f.routes, f.err = routes, nil
	f.mu.Unlock()
}

func (f *fakeResidents) fail(err error) {
	f.mu.Lock()
	f.err = err
	f.mu.Unlock()
}

func (f *fakeResidents) asked() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// residentRoute is a resident row of host: a rootfs instance that does not
// hibernate.
func residentRoute(host string) registry.Route {
	rt := rootfsGateRoute(host)
	rt.Hibernate = false
	rt.Status = "ready"
	return rt
}

// residentService is a Service over fakeBackend with generations on, its
// rootfs admission open, no backoff jitter, a sink for member events and a
// fake lister of routes. shut is its one Shutdown (the cleanup's too).
func residentService(t *testing.T, idle time.Duration, routes ...registry.Route) (a *Service, b *fakeBackend, clk *fakeClock, l *fakeResidents, sink *rootfsSink, shut func(context.Context)) {
	t.Helper()
	a, b, clk, _ = testActivator(t, idle)
	a.gens = true
	armRootfsForTest(a)
	startsFromStagedIdentity(b)
	a.residentJitter = func() float64 { return 0 }
	l = &fakeResidents{routes: routes}
	a.residentLister = l
	sink = &rootfsSink{}
	a.Logs = sink
	var once sync.Once
	shut = func(ctx context.Context) { once.Do(func() { a.Shutdown(ctx) }) }
	t.Cleanup(func() { shut(context.Background()) })
	return a, b, clk, l, sink, shut
}

// startsFromStagedIdentity has b start a rootfs row from a staged
// identity (live/<host> resolving to v1's), as every production rootfs
// image sits at its version's path: with none, a rootfs wake refuses
// (Group R [pf R3.6]).
func startsFromStagedIdentity(b *fakeBackend) {
	b.mu.Lock()
	b.ident.on, b.ident.materializeTo = true, "v1"
	b.mu.Unlock()
}

// shrinkResidentPoll sets residentPoll for one test. Start reads it once.
func shrinkResidentPoll(t *testing.T, d time.Duration) {
	t.Helper()
	old := residentPoll
	residentPoll = d
	t.Cleanup(func() { residentPoll = old })
}

// residentOf is a copy of host's residency state (zero when none).
func (a *Service) residentOf(host string) (residentState, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	st := a.residents[host]
	if st == nil {
		return residentState{}, false
	}
	return *st, true
}

func (a *Service) startingNow() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.residentStarting
}

func (a *Service) awakeEntry(host string) *actEntry {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.entries[host]; e != nil && e.state == actAwake {
		return e
	}
	return nil
}

func (a *Service) hasEntry(host string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.entries[host] != nil
}

func (b *fakeBackend) acquireCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.acquires
}

// tickSettled runs one resident tick and waits until every job and
// proactive wake it reserved has given its reservation back.
func tickSettled(t *testing.T, a *Service) {
	t.Helper()
	a.rootfsTick()
	waitFor(t, "the tick's jobs to settle", func() bool { return a.startingNow() == 0 })
}

// startResident ticks host awake and returns its entry.
func startResident(t *testing.T, a *Service, host string) *actEntry {
	t.Helper()
	tickSettled(t, a)
	e := a.awakeEntry(host)
	if e == nil {
		t.Fatalf("%s is not awake after a tick", host)
	}
	return e
}

// crashResident makes host's process exit and lets the tick stop it.
func crashResident(t *testing.T, a *Service, b *fakeBackend, host string) {
	t.Helper()
	b.lastProc().exit()
	a.rootfsTick()
	waitFor(t, host+"'s stop", func() bool { return !a.hasEntry(host) })
}

// retryIn is how far host's retry time is from now.
func retryIn(a *Service, clk *fakeClock, host string) time.Duration {
	st, _ := a.residentOf(host)
	return st.retryAt.Sub(clk.now())
}

// The resident starts at boot: Service.Start through the registry's own
// ResidentInstances (New reads it from the DueStore), with no request.
func TestResidentStartsAtBootWithNoRequest(t *testing.T) {
	shrinkResidentPoll(t, 10*time.Millisecond)
	a, b, _, reg := testActivator(t, time.Hour)
	if a.residentLister == nil {
		t.Fatal("New did not read the registry as the resident lister")
	}
	a.gens = true
	armRootfsForTest(a)
	startsFromStagedIdentity(b)
	rt := residentRoute("shop.example.com")
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	startup := make(chan struct{})
	a.Startup = startup
	t.Cleanup(func() { a.Shutdown(context.Background()) })
	a.Start()
	time.Sleep(50 * time.Millisecond)
	if n := b.startCount(); n != 0 {
		t.Fatalf("%d starts before Startup closed", n)
	}
	close(startup)
	deadline := time.Now().Add(time.Second)
	for b.startCount() != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("starts = %d one second after Startup, want 1", b.startCount())
		}
		time.Sleep(5 * time.Millisecond)
	}
	waitFor(t, "the resident to be awake", func() bool { return a.awakeEntry(rt.Host) != nil })
}

// A resident is never stopped for idleness, whatever the plans idle hook
// says; a hibernating rootfs row in the same service sleeps.
func TestResidentNeverIdles(t *testing.T) {
	a, b, clk, _, _, _ := residentService(t, time.Minute, residentRoute("shop.example.com"))
	a.SetIdleFor(func(registry.Route) time.Duration { return time.Second })
	startResident(t, a, "shop.example.com")
	sleeper := rootfsGateRoute("blog.example.com")
	done, err := a.beginRequest(context.Background(), sleeper)
	if err != nil {
		t.Fatal(err)
	}
	done()
	clk.advance(10 * time.Minute)
	a.sweepOnce()
	waitFor(t, "the hibernating row to sleep", func() bool { return !a.hasEntry(sleeper.Host) })
	a.sweepOnce()
	if a.awakeEntry("shop.example.com") == nil {
		t.Fatal("the resident was stopped by the idle sweep")
	}
	if n := b.startCount(); n != 2 {
		t.Fatalf("starts = %d, want 2", n)
	}
}

// Seven crashes in a row, each in the process's first second: the next
// start is held for 1, 2, 4, 8, 16, 32, then 60 s of fake time, and never
// begins a nanosecond earlier.
func TestResidentCrashBacksOff(t *testing.T) {
	host := "shop.example.com"
	a, b, clk, _, sink, _ := residentService(t, time.Hour, residentRoute(host))
	startResident(t, a, host)
	for i, want := range []time.Duration{1, 2, 4, 8, 16, 32, 60} {
		want *= time.Second
		crashResident(t, a, b, host)
		if got := retryIn(a, clk, host); got != want {
			t.Fatalf("crash %d: retry in %s, want %s", i+1, got, want)
		}
		msgs := sink.msgs()
		if last := msgs[len(msgs)-1]; last != fmt.Sprintf(rolloutwords.EventResidentExited, want.String()) {
			t.Fatalf("crash %d: event %q", i+1, last)
		}
		starts := b.startCount()
		clk.advance(want - time.Nanosecond)
		tickSettled(t, a)
		if a.hasEntry(host) || b.startCount() != starts {
			t.Fatalf("crash %d: started %s into a %s backoff", i+1, want-time.Nanosecond, want)
		}
		clk.advance(time.Nanosecond)
		startResident(t, a, host)
		if b.startCount() != starts+1 {
			t.Fatalf("crash %d: starts %d, want %d", i+1, b.startCount(), starts+1)
		}
	}
	if st, _ := a.residentOf(host); st.failures != 7 || st.restarts != 7 {
		t.Fatalf("state %+v, want 7 failures and 7 restarts", st)
	}
	if got := fmt.Sprintf(rolloutwords.EventResidentExited, "1s"); got != "instance exited. starting it again in 1s" {
		t.Fatalf("RFS-3-C11 = %q", got)
	}
}

// A run of 61 s resets the count: after three quick crashes (1, 2, 4 s),
// the exit of a long run is held for 1 s again.
func TestResidentHealthyRunResetsBackoff(t *testing.T) {
	host := "shop.example.com"
	a, b, clk, _, _, _ := residentService(t, time.Hour, residentRoute(host))
	startResident(t, a, host)
	for _, d := range []time.Duration{1, 2, 4} {
		crashResident(t, a, b, host)
		clk.advance(d * time.Second)
		startResident(t, a, host)
	}
	clk.advance(61 * time.Second)
	crashResident(t, a, b, host)
	if got := retryIn(a, clk, host); got != time.Second {
		t.Fatalf("after a healthy run: retry in %s, want 1s", got)
	}
	if st, _ := a.residentOf(host); st.failures != 1 || st.restarts != 4 {
		t.Fatalf("state %+v, want 1 failure and 4 restarts", st)
	}
}

// Inside the backoff a request gets 503, Retry-After of at least the
// remaining whole seconds and RFS-3-C16, and starts nothing.
func TestResidentRequestsCannotBypassBackoff(t *testing.T) {
	host := "shop.example.com"
	rt := residentRoute(host)
	a, b, clk, _, _, _ := residentService(t, time.Hour, rt)
	startResident(t, a, host)
	for _, d := range []time.Duration{1, 2} {
		crashResident(t, a, b, host)
		clk.advance(d * time.Second)
		startResident(t, a, host)
	}
	crashResident(t, a, b, host) // a 4 s backoff
	clk.advance(1500 * time.Millisecond)
	starts, acquires := b.startCount(), b.acquireCount()
	for i := 0; i < 5; i++ {
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://shop.example.com/", nil), rt, okHandler())
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("request %d: %d, want 503", i, rec.Code)
		}
		if body := strings.TrimSpace(rec.Body.String()); body != "instance is restarting; retry shortly" {
			t.Fatalf("request %d: body %q, want RFS-3-C16", i, body)
		}
		ra, err := strconv.Atoi(rec.Header().Get("Retry-After"))
		if err != nil || ra < 3 {
			t.Fatalf("request %d: Retry-After %q, want at least 3 (2.5 s left, rounded up)", i, rec.Header().Get("Retry-After"))
		}
	}
	if b.startCount() != starts || b.acquireCount() != acquires || a.hasEntry(host) {
		t.Fatal("a request inside the backoff started the resident")
	}
	clk.advance(2500 * time.Millisecond)
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://shop.example.com/", nil), rt, okHandler())
	if rec.Code != http.StatusOK {
		t.Fatalf("after the backoff: %d, want 200", rec.Code)
	}
}

// Ten residents with their starts held: exactly four wakes in flight; once
// released the rest start on later ticks, and no sample ever sees more
// than four reserved.
func TestResidentStartCeilingIsFour(t *testing.T) {
	var routes []registry.Route
	for i := 0; i < 10; i++ {
		routes = append(routes, residentRoute(fmt.Sprintf("r%d.example.com", i)))
	}
	a, b, _, _, _, _ := residentService(t, time.Hour, routes...)
	gate := make(chan struct{})
	b.mu.Lock()
	b.startGate = gate
	b.mu.Unlock()
	var maxSeen atomic.Int64
	stop := make(chan struct{})
	sampled := make(chan struct{})
	// A failure below still opens the gate and ends the sampler before the
	// cleanup's Shutdown waits on the held wakes (cleanups run last first).
	var openGate, endSampler sync.Once
	t.Cleanup(func() {
		openGate.Do(func() { close(gate) })
		endSampler.Do(func() { close(stop) })
	})
	go func() {
		defer close(sampled)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if n := int64(a.startingNow()); n > maxSeen.Load() {
				maxSeen.Store(n)
			}
			time.Sleep(100 * time.Microsecond)
		}
	}()
	a.rootfsTick()
	waitFor(t, "four starts", func() bool { return b.startCount() == 4 })
	for i := 0; i < 5; i++ {
		a.rootfsTick()
	}
	time.Sleep(50 * time.Millisecond)
	if n, s := b.startCount(), a.startingNow(); n != 4 || s != 4 {
		t.Fatalf("with starts held: %d starts, %d reserved; want 4 and 4", n, s)
	}
	openGate.Do(func() { close(gate) })
	for i := 0; i < 50 && b.startCount() < 10; i++ {
		a.rootfsTick()
		if s := a.startingNow(); s > residentStartCeiling {
			t.Fatalf("%d reserved after a tick", s)
		}
		time.Sleep(5 * time.Millisecond)
	}
	waitFor(t, "every resident awake", func() bool {
		for _, rt := range routes {
			if a.awakeEntry(rt.Host) == nil {
				return false
			}
		}
		return true
	})
	endSampler.Do(func() { close(stop) })
	<-sampled
	if n := b.startCount(); n != 10 {
		t.Fatalf("starts = %d, want 10", n)
	}
	if m := maxSeen.Load(); m > residentStartCeiling {
		t.Fatalf("saw %d starts reserved at once, want at most %d", m, residentStartCeiling)
	}
}

// An adoption's cycle (ConvergeAdopted) stops the resident; the next tick
// starts it again with no backoff and no failure counted.
func TestResidentRestartsAfterAdoptionAtOnce(t *testing.T) {
	host := "shop.example.com"
	a, b, _, _, sink, _ := residentService(t, time.Hour, residentRoute(host))
	var cur atomic.Value
	cur.Store("v1")
	b.mu.Lock()
	b.execVerFn = func() string { return cur.Load().(string) }
	b.ident.onLiveIdentity = func(f *identityFake) { f.live = cur.Load().(string) }
	b.mu.Unlock()
	a.liveVer = func(string) (string, error) { return cur.Load().(string), nil }
	startResident(t, a, host)
	cur.Store("v2")
	if !a.ConvergeAdopted(host, "v2") {
		t.Fatal("ConvergeAdopted did not cycle the resident")
	}
	waitFor(t, "the cycle's stop", func() bool { return !a.hasEntry(host) })
	if st, _ := a.residentOf(host); st.failures != 0 || st.restarts != 0 {
		t.Fatalf("an adoption counted as a failure: %+v", st)
	}
	e := startResident(t, a, host)
	if b.startCount() != 2 || e.spawnVersion != "v2" {
		t.Fatalf("starts %d on %q, want 2 on v2", b.startCount(), e.spawnVersion)
	}
	for _, m := range sink.msgs() {
		if strings.HasPrefix(m, "instance exited") {
			t.Fatalf("an adoption sent %q", m)
		}
	}
}

// What stops a resident for good: its row going away, a fence (until it is
// lifted) and the agent's shutdown, after which the tick has stopped too.
func TestResidentNotRestartedWhenRetiredFencedOrShutDown(t *testing.T) {
	host := "shop.example.com"
	t.Run("retired", func(t *testing.T) {
		a, b, _, l, _, _ := residentService(t, time.Hour, residentRoute(host))
		startResident(t, a, host)
		l.set()
		a.RetireExcept(map[string]bool{})
		waitFor(t, "the retirement's stop", func() bool { return !a.hasEntry(host) })
		for i := 0; i < 5; i++ {
			tickSettled(t, a)
		}
		if _, ok := a.residentOf(host); ok || b.startCount() != 1 || a.hasEntry(host) {
			t.Fatalf("a retired resident was started again (starts %d)", b.startCount())
		}
	})
	t.Run("fenced", func(t *testing.T) {
		a, b, _, _, _, _ := residentService(t, time.Hour, residentRoute(host))
		startResident(t, a, host)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := a.FenceAndStop(ctx, host, 1); err != nil {
			t.Fatal(err)
		}
		if st, _ := a.residentOf(host); st.failures != 0 {
			t.Fatalf("a fence's stop counted as a failure: %+v", st)
		}
		for i := 0; i < 5; i++ {
			tickSettled(t, a)
		}
		if b.startCount() != 1 || a.hasEntry(host) {
			t.Fatalf("a fenced resident was started (starts %d)", b.startCount())
		}
		if !a.LiftFence(host, 1) {
			t.Fatal("LiftFence")
		}
		startResident(t, a, host)
		if b.startCount() != 2 {
			t.Fatalf("starts %d after the fence lifted, want 2", b.startCount())
		}
	})
	t.Run("shutdown", func(t *testing.T) {
		shrinkResidentPoll(t, 10*time.Millisecond)
		a, b, _, l, _, shut := residentService(t, time.Hour, residentRoute(host))
		a.Start()
		waitFor(t, "the boot start", func() bool { return a.awakeEntry(host) != nil })
		shut(context.Background())
		select {
		case <-a.sweepDone:
		default:
			t.Fatal("the sweeper, and with it the tick, is still running after Shutdown")
		}
		asked := l.asked()
		time.Sleep(100 * time.Millisecond)
		if b.startCount() != 1 || a.hasEntry(host) || l.asked() != asked {
			t.Fatalf("after Shutdown: starts %d, entry %v, lister asked %d more times", b.startCount(), a.hasEntry(host), l.asked()-asked)
		}
	})
}

// Twenty failed listings stop and forget nothing: the awake resident keeps
// its entry, its replica and its state.
func TestResidentListingFailureStopsNothing(t *testing.T) {
	host := "shop.example.com"
	a, _, _, l, _, _ := residentService(t, time.Hour, residentRoute(host))
	e := startResident(t, a, host)
	rep := e.rep.(*fakeRep)
	l.fail(errors.New("registry: database is locked"))
	for i := 0; i < 20; i++ {
		tickSettled(t, a)
	}
	if a.awakeEntry(host) != e || rep.isClosed() {
		t.Fatal("a failed listing stopped the resident")
	}
	if _, ok := a.residentOf(host); !ok {
		t.Fatal("a failed listing forgot the resident")
	}
}

// The awake resident's replication is the activator's: the replica the
// fake lease's Replicate handed the wake, under the lease it took.
func TestResidentReplicationIsTheActivators(t *testing.T) {
	host := "shop.example.com"
	a, b, _, _, _, _ := residentService(t, time.Hour, residentRoute(host))
	e := startResident(t, a, host)
	if !e.route.ActivatorLeased() {
		t.Fatal("a resident row is not activator-leased")
	}
	if e.rep != Rep(b.lastRep()) || b.acquireCount() != 1 {
		t.Fatalf("the resident's replica %p is not its lease's %p (acquires %d)", e.rep, b.lastRep(), b.acquireCount())
	}
}

// A refusal of the backend's gates for 20 ticks counts no failure, takes no
// lease and logs once; once it clears, the next tick starts the resident
// with no backoff.
func TestResidentRefusalCountsNoFailure(t *testing.T) {
	host := "shop.example.com"
	a, b, clk, _, _, _ := residentService(t, time.Hour, residentRoute(host))
	var buf syncBuffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	b.mu.Lock()
	b.startable = func(context.Context, registry.Route) error {
		return refuseRootfs(errors.New("this box is shared"))
	}
	b.mu.Unlock()
	for i := 0; i < 20; i++ {
		tickSettled(t, a)
	}
	st, _ := a.residentOf(host)
	if st.failures != 0 || !st.retryAt.IsZero() || !strings.Contains(st.refused, "this box is shared") {
		t.Fatalf("state after refusals %+v", st)
	}
	if got := b.gateCounts(); got != (gateCounts{}) {
		t.Fatalf("a refused resident touched %+v", got)
	}
	if n := strings.Count(buf.String(), "refused before the lease"); n != 1 {
		t.Fatalf("%d refusal log lines, want 1:\n%s", n, buf.String())
	}
	b.mu.Lock()
	b.startable = nil
	b.mu.Unlock()
	startResident(t, a, host)
	if st, _ := a.residentOf(host); st.refused != "" || st.failures != 0 || st.retryAt.After(clk.now()) {
		t.Fatalf("state after the refusal cleared %+v", st)
	}
}

// [Astra R1 11] residentFailure over every INV-4 case (false) and the
// build's own failures (true); then through the tick: a wake failing with
// each false case leaves failures at 0, and an Acquire failing on a store
// outage backs off.
func TestResidentFailureClassification(t *testing.T) {
	notCounted := []struct {
		name string
		err  error
	}{
		{"a refusal before the lease", notAdmitted(refuseRootfs(errors.New("this box is shared")))},
		{"a refusal inside the start", refuseRootfs(errors.New("root refused the start"))},
		{"a served row with no replica", refuseRootfs(fmt.Errorf("x: %w", errRootfsReplicaMissing))},
		{"errSwapLeaseLost", fmt.Errorf("x: %w", errSwapLeaseLost)},
		{"errSwapBusy", fmt.Errorf("x: %w", errSwapBusy)},
		{"errWakeUnproven", fmt.Errorf("x: refusing to wake: %w", errWakeUnproven)},
		{"ErrFenced", ErrFenced},
		{"shutdown", errShuttingDown},
		{"cancelled", fmt.Errorf("x: %w", context.Canceled)},
		{"superseded", fmt.Errorf("x: %w", errSwapSuperseded)},
	}
	counted := []struct {
		name string
		err  error
	}{
		{"a health failure", errors.New("start shop.example.com: health: socket never accepted")},
		{"a crash at start", errors.New("start shop.example.com: process exited during startup")},
		{"an Acquire store error", errors.New("acquire: s3: 503 SlowDown")},
	}
	for _, c := range notCounted {
		if residentFailure(c.err) {
			t.Errorf("%s: residentFailure = true, want false (INV-4)", c.name)
		}
	}
	for _, c := range counted {
		if !residentFailure(c.err) {
			t.Errorf("%s: residentFailure = false, want true", c.name)
		}
	}
	host := "shop.example.com"
	for _, c := range notCounted {
		t.Run(c.name, func(t *testing.T) {
			a, b, clk, _, _, _ := residentService(t, time.Hour, residentRoute(host))
			b.mu.Lock()
			b.startErr = c.err
			b.mu.Unlock()
			tickSettled(t, a)
			if st, _ := a.residentOf(host); st.failures != 0 || st.retryAt.After(clk.now()) {
				t.Fatalf("a wake failing with %v: %+v, want no failure and no backoff", c.err, st)
			}
		})
	}
	t.Run("an Acquire store error", func(t *testing.T) {
		a, b, clk, _, _, _ := residentService(t, time.Hour, residentRoute(host))
		b.mu.Lock()
		b.acquireErr = errors.New("s3: 503 SlowDown")
		b.mu.Unlock()
		tickSettled(t, a)
		if st, _ := a.residentOf(host); st.failures != 1 || retryIn(a, clk, host) != time.Second {
			t.Fatalf("a store outage: %+v, want one failure and a 1 s backoff", st)
		}
		tickSettled(t, a)
		if n := b.acquireCount(); n != 1 {
			t.Fatalf("acquires %d inside the backoff, want 1", n)
		}
	})
}

// [Astra R3 1] Through the real Start: ten residents whose gates block
// never put more than four jobs in flight, and the sweeper still stops
// another entry whose lease is lost on its next sweep. Shutdown with a
// 200 ms deadline returns within it, cancels the blocked gates, and nothing
// starts after.
func TestSlowResidentGateNeverStallsTheSweeper(t *testing.T) {
	shrinkResidentPoll(t, 10*time.Millisecond)
	a, b, _, _ := testActivator(t, 400*time.Millisecond)
	a.gens = true
	armRootfsForTest(a)
	a.residentJitter = func() float64 { return 0 }
	var routes []registry.Route
	for i := 0; i < 10; i++ {
		routes = append(routes, residentRoute(fmt.Sprintf("r%d.example.com", i)))
	}
	a.residentLister = &fakeResidents{routes: routes}
	var inFlight, maxInFlight, ended atomic.Int64
	b.startable = func(ctx context.Context, rt registry.Route) error {
		n := inFlight.Add(1)
		for {
			m := maxInFlight.Load()
			if n <= m || maxInFlight.CompareAndSwap(m, n) {
				break
			}
		}
		<-ctx.Done()
		inFlight.Add(-1)
		ended.Add(1)
		return ctx.Err()
	}
	blog := testRoute("blog.example.com")
	done, err := a.beginRequest(context.Background(), blog)
	if err != nil {
		t.Fatal(err)
	}
	done()
	other := a.awakeEntry(blog.Host)
	a.Start()
	waitFor(t, "four blocked gates", func() bool { return inFlight.Load() == 4 })
	lost := time.Now()
	other.rep.(*fakeRep).setErr(errors.New("lease renewal failed"))
	waitFor(t, "the lease-lost entry's stop", func() bool { return !a.hasEntry(blog.Host) })
	if took := time.Since(lost); took > time.Second {
		t.Fatalf("the sweeper took %s to stop a lost lease behind blocked resident gates", took)
	}
	a.mu.Lock()
	why := other.stopWhy
	a.mu.Unlock()
	if why != StopLeaseLost {
		t.Fatalf("stopped for %q, want StopLeaseLost", why)
	}
	time.Sleep(100 * time.Millisecond)
	if m, s := maxInFlight.Load(), a.startingNow(); m > residentStartCeiling || s > residentStartCeiling {
		t.Fatalf("%d gates in flight at most, %d reserved; want at most %d", m, s, residentStartCeiling)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	began := time.Now()
	a.Shutdown(ctx)
	if took := time.Since(began); took > 300*time.Millisecond {
		t.Fatalf("Shutdown took %s with a 200 ms deadline", took)
	}
	waitFor(t, "the blocked gates to end", func() bool { return inFlight.Load() == 0 && ended.Load() >= 4 })
	waitFor(t, "the jobs to give back their reservations", func() bool { return a.startingNow() == 0 })
	time.Sleep(50 * time.Millisecond)
	if n := b.startCount(); n != 1 {
		t.Fatalf("starts = %d, want only the binary request's", n)
	}
	for _, rt := range routes {
		if a.hasEntry(rt.Host) {
			t.Fatalf("%s has an entry after Shutdown", rt.Host)
		}
	}
}

// RACE: fifty requests for a cold resident while the tick runs every
// millisecond: one lease, one start.
func TestResidentRequestAndTickRaceOneWake(t *testing.T) {
	shrinkResidentPoll(t, time.Millisecond)
	host := "shop.example.com"
	rt := residentRoute(host)
	a, b, _, _, _, _ := residentService(t, time.Hour, rt)
	a.Start()
	var wg sync.WaitGroup
	codes := make(chan int, 50)
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			a.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://shop.example.com/", nil), rt, okHandler())
			codes <- rec.Code
		}()
	}
	wg.Wait()
	close(codes)
	for c := range codes {
		if c != http.StatusOK {
			t.Fatalf("a request answered %d", c)
		}
	}
	time.Sleep(50 * time.Millisecond)
	if a.awakeEntry(host) == nil {
		t.Fatal("the resident is not awake")
	}
	if acq, st := b.acquireCount(), b.startCount(); acq != 1 || st != 1 {
		t.Fatalf("acquires %d, starts %d; want one of each", acq, st)
	}
}

// RACE: the process exits while a Bounce is stopping the entry: one stop,
// counted as the bounce's (no failure), and one restart.
func TestResidentCrashDuringStopIsOneStop(t *testing.T) {
	host := "shop.example.com"
	a, b, _, _, _, _ := residentService(t, time.Hour, residentRoute(host))
	startResident(t, a, host)
	proc := b.lastProc()
	gate := make(chan struct{})
	proc.setStopGate(gate)
	if !a.Bounce(host) {
		t.Fatal("Bounce did not stop the awake resident")
	}
	waitFor(t, "the bounce's Stop to begin", func() bool { return proc.stopEntered() == 1 })
	var wg sync.WaitGroup
	wg.Add(3)
	go func() { defer wg.Done(); proc.exit() }()
	for g := 0; g < 2; g++ {
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				a.rootfsTick()
			}
		}()
	}
	wg.Wait()
	close(gate)
	waitFor(t, "the stop", func() bool { return !a.hasEntry(host) })
	if n := proc.stopEntered(); n != 1 {
		t.Fatalf("the process was stopped %d times, want once", n)
	}
	if st, _ := a.residentOf(host); st.failures != 0 || st.restarts != 0 {
		t.Fatalf("the exit during the bounce's stop counted: %+v", st)
	}
	startResident(t, a, host)
	for i := 0; i < 5; i++ {
		tickSettled(t, a)
	}
	if n := b.startCount(); n != 2 {
		t.Fatalf("starts = %d, want 2 (one restart)", n)
	}
}
