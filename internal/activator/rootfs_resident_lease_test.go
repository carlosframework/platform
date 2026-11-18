package activator

// Rootfs apps Plan 3 Task 8, Astra round 1: a resident's lease watched on
// the lease's own signal (P1 1, C7), fairness across ticks (P1 2), a
// retirement ending a pending admission (P1 3), the backoff re-checked
// before publishing (P2 4) and ownership refusals paced apart from the
// build's failures (P2 5). Not parallel: residentPoll and
// residentDrainBudget are package vars.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
)

// ownedRep is a replica with the lease's own signal (*lease.Replicator's
// Lost and SafeUntil): until is the safety deadline the last renewal set;
// at it, or at lose, Lost closes and every read answers the loss. Err is
// the embedded fakeRep's, which lose sets too.
type ownedRep struct {
	*fakeRep
	mu    sync.Mutex
	until time.Time
	err   error
	lost  chan struct{}
	timer *time.Timer
}

func newOwnedRep(r *fakeRep, until time.Time) *ownedRep {
	o := &ownedRep{fakeRep: r, until: until, lost: make(chan struct{})}
	o.timer = time.AfterFunc(time.Until(until), func() { o.lose(lease.ErrLost) })
	return o
}

func (o *ownedRep) Lost() <-chan struct{} { return o.lost }

func (o *ownedRep) SafeUntil() (time.Time, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.err != nil {
		return time.Time{}, o.err
	}
	return o.until, nil
}

// lose latches the loss once, as the renewer does.
func (o *ownedRep) lose(err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.err != nil {
		return
	}
	o.err = err
	o.fakeRep.setErr(err)
	close(o.lost)
}

// killBackend is fakeBackend with the generation kill (genKiller): each
// call is counted with its time, and onKill models what a kill does to the
// process.
type killBackend struct {
	*fakeBackend
	kmu    sync.Mutex
	kills  []time.Time
	onKill func(n uint64)
}

func (k *killBackend) KillGen(_ context.Context, _ registry.Route, n uint64) error {
	k.kmu.Lock()
	k.kills = append(k.kills, time.Now())
	hook := k.onKill
	k.kmu.Unlock()
	k.record(fmt.Sprintf("kill:%d", n))
	if hook != nil {
		hook(n)
	}
	return nil
}

func (k *killBackend) killTimes() []time.Time {
	k.kmu.Lock()
	defer k.kmu.Unlock()
	return append([]time.Time(nil), k.kills...)
}

// residentKillService is residentService over a killBackend.
func residentKillService(t *testing.T, routes ...registry.Route) (*Service, *killBackend, *fakeClock, *fakeResidents) {
	t.Helper()
	kb := &killBackend{fakeBackend: &fakeBackend{}}
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	a := New(Config{Bucket: "test-bucket", Idle: time.Hour}, kb, reg)
	a.now = clk.now
	a.gens = true
	armRootfsForTest(a)
	startsFromStagedIdentity(kb.fakeBackend)
	a.residentJitter = func() float64 { return 0 }
	l := &fakeResidents{routes: routes}
	a.residentLister = l
	t.Cleanup(func() { a.Shutdown(context.Background()) })
	return a, kb, clk, l
}

func shrinkDrainBudget(t *testing.T, d time.Duration) {
	t.Helper()
	old := residentDrainBudget
	residentDrainBudget = d
	t.Cleanup(func() { residentDrainBudget = old })
}

func indexWithPrefix(events []string, prefix string) int {
	for i, ev := range events {
		if len(ev) >= len(prefix) && ev[:len(prefix)] == prefix {
			return i
		}
	}
	return -1
}

// [Astra R1 1, C7] A renewal that hangs: the safety deadline the last
// renewal set comes 600 ms later, and the idle sweep (every 30 s at this
// idle window) will not run before it. The watch begins a graceful stop
// while the drain budget still fits; the drain hangs; at the deadline the
// generation is killed and proven gone, and only then is the lease given
// back. Nothing waited for the sweep.
func TestResidentLeaseHangStopsBeforeTheDeadline(t *testing.T) {
	shrinkResidentPoll(t, 10*time.Millisecond)
	shrinkDrainBudget(t, 200*time.Millisecond)
	host := "shop.example.com"
	a, kb, _, _ := residentKillService(t, residentRoute(host))
	deadline := time.Now().Add(600 * time.Millisecond)
	var rep *ownedRep
	kb.mu.Lock()
	kb.repWrap = func(r *fakeRep) Rep {
		r.setOnClose(func() { kb.record("close") })
		rep = newOwnedRep(r, deadline)
		return rep
	}
	kb.mu.Unlock()
	a.Start()
	waitFor(t, "the boot start", func() bool { return a.awakeEntry(host) != nil })
	e := a.awakeEntry(host)
	proc := kb.lastProc()
	drain := make(chan struct{}) // a SIGTERM drain that never finishes on its own
	stopBegan := make(chan time.Time, 1)
	proc.mu.Lock()
	proc.stopGate = drain
	proc.onStopEnter = func() { stopBegan <- time.Now() }
	proc.mu.Unlock()
	var killOnce sync.Once
	endDrain := func() { killOnce.Do(func() { proc.exit(); close(drain) }) }
	t.Cleanup(endDrain) // a failure below must not leave Shutdown waiting on the drain
	kb.kmu.Lock()
	kb.onKill = func(uint64) { endDrain() } // SIGKILL ends the drain
	kb.kmu.Unlock()

	var began time.Time
	select {
	case began = <-stopBegan:
	case <-time.After(2 * time.Second):
		t.Fatal("no stop began before the lease's safety deadline")
	}
	if !began.Before(deadline) {
		t.Fatalf("the stop began %s after the safety deadline", began.Sub(deadline))
	}
	waitFor(t, "the kill", func() bool { return len(kb.killTimes()) > 0 })
	killed := kb.killTimes()[0]
	if killed.Before(deadline.Add(-50*time.Millisecond)) || killed.After(deadline.Add(time.Second)) {
		t.Fatalf("killed %s from the deadline; want at the loss, well inside the 5 s margin", killed.Sub(deadline))
	}
	waitFor(t, "the stop to finish", func() bool { return !a.hasEntry(host) })
	ev := kb.events()
	if k, c := indexWithPrefix(ev, "kill:"), indexWithPrefix(ev, "close"); k < 0 || c < 0 || c < k {
		t.Fatalf("order %v: the lease was given back before the kill proved the generation gone", ev)
	}
	a.mu.Lock()
	why := e.stopWhy
	a.mu.Unlock()
	if why != StopLeaseLost {
		t.Fatalf("stopped for %q, want StopLeaseLost", why)
	}
	if !rep.isClosed() {
		t.Fatal("the replica was never closed")
	}
}

// A renewal that fails outright (another box took the lock) with time left
// on the deadline: the generation is killed at once, without waiting for a
// drain.
func TestResidentLeaseLossKillsAtOnce(t *testing.T) {
	host := "shop.example.com"
	a, kb, _, _ := residentKillService(t, residentRoute(host))
	var rep *ownedRep
	kb.mu.Lock()
	kb.repWrap = func(r *fakeRep) Rep { rep = newOwnedRep(r, time.Now().Add(time.Hour)); return rep }
	kb.mu.Unlock()
	startResident(t, a, host)
	proc := kb.lastProc()
	drain := make(chan struct{})
	proc.setStopGate(drain)
	var drained sync.Once
	endDrain := func() { drained.Do(func() { close(drain) }) }
	t.Cleanup(func() { proc.exit(); endDrain() }) // a failure below must not leave Shutdown waiting
	kb.kmu.Lock()
	kb.onKill = func(uint64) { proc.exit() }
	kb.kmu.Unlock()
	lostAt := time.Now()
	rep.lose(errors.New("renew: the lock was taken"))
	waitFor(t, "the kill", func() bool { return len(kb.killTimes()) > 0 })
	if d := kb.killTimes()[0].Sub(lostAt); d > time.Second {
		t.Fatalf("killed %s after the loss", d)
	}
	if proc.stopCalls() != 0 {
		t.Fatal("the drain finished before the kill: the kill did not wait for nothing")
	}
	endDrain()
	waitFor(t, "the stop to finish", func() bool { return !a.hasEntry(host) })
	if st, _ := a.residentOf(host); st.failures != 1 {
		t.Fatalf("a lost lease: %+v, want one failure", st)
	}
}

// A replica without the lease's signal: the tick's own rep.Err check stops
// the resident and kills its generation within one tick.
func TestResidentTickCatchesALostLease(t *testing.T) {
	host := "shop.example.com"
	a, kb, _, _ := residentKillService(t, residentRoute(host))
	e := startResident(t, a, host)
	e.rep.(*fakeRep).setErr(errors.New("lease renewal failed"))
	a.rootfsTick()
	waitFor(t, "the kill", func() bool { return len(kb.killTimes()) > 0 })
	waitFor(t, "the stop", func() bool { return !a.hasEntry(host) })
	a.mu.Lock()
	why := e.stopWhy
	a.mu.Unlock()
	if why != StopLeaseLost {
		t.Fatalf("stopped for %q", why)
	}
}

// [Astra R1 2] Four residents refused every time ahead of an admissible
// fifth: the fifth starts within a few ticks.
func TestResidentRefusalsDoNotStarveLaterHosts(t *testing.T) {
	var routes []registry.Route
	for i := 0; i < 5; i++ {
		routes = append(routes, residentRoute(fmt.Sprintf("r%d.example.com", i)))
	}
	a, b, _, _, _, _ := residentService(t, time.Hour, routes...)
	b.mu.Lock()
	b.startable = func(_ context.Context, rt registry.Route) error {
		if rt.Host != "r4.example.com" {
			return refuseRootfs(errors.New("this box is shared"))
		}
		return nil
	}
	b.mu.Unlock()
	for i := 0; i < 3; i++ {
		tickSettled(t, a)
	}
	if a.awakeEntry("r4.example.com") == nil {
		t.Fatal("four refused residents starved the fifth")
	}
	for i := 0; i < 4; i++ {
		if st, _ := a.residentOf(fmt.Sprintf("r%d.example.com", i)); st.failures != 0 || st.refused == "" {
			t.Fatalf("r%d: %+v, want a refusal and no failure", i, st)
		}
	}
}

// [Astra R1 3] A retirement while a resident's gate is blocked: the job
// finds its reservation gone and starts nothing.
func TestRetirementEndsAPendingResidentAdmission(t *testing.T) {
	host := "shop.example.com"
	a, b, _, _, _, _ := residentService(t, time.Hour, residentRoute(host))
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	b.mu.Lock()
	b.startable = func(context.Context, registry.Route) error {
		once.Do(func() { close(entered) })
		<-release
		return nil
	}
	b.mu.Unlock()
	a.rootfsTick()
	<-entered
	a.RetireExcept(map[string]bool{})
	close(release)
	waitFor(t, "the job to give back its reservation", func() bool { return a.startingNow() == 0 })
	if a.hasEntry(host) || b.acquireCount() != 0 || b.startCount() != 0 {
		t.Fatalf("a retired resident's pending admission started it (acquires %d)", b.acquireCount())
	}
}

// [Astra R1 3] The wake reads the row again before the lease: a row no
// longer runnable (a move holds it) takes nothing and counts nothing.
func TestResidentWakeRereadsTheRowBeforeTheLease(t *testing.T) {
	host := "shop.example.com"
	rt := residentRoute(host)
	a, b, _, _, _, _ := residentService(t, time.Hour, rt)
	moving := rt
	moving.Status = "moving"
	a.Routes = &routeTable{rows: map[string]registry.Route{host: moving}}
	tickSettled(t, a)
	if a.hasEntry(host) || b.acquireCount() != 0 {
		t.Fatalf("a row no longer runnable was woken (acquires %d)", b.acquireCount())
	}
	if st, _ := a.residentOf(host); st.failures != 0 {
		t.Fatalf("a row no longer runnable counted a failure: %+v", st)
	}
	if err := residentRunnable(rt); err != nil {
		t.Fatalf("the listing's row: %v", err)
	}
}

// [Astra R1 4] A request's wake fails while a reserved job is past its
// gates: the backoff it set holds the job back.
func TestResidentJobHonoursABackoffSetMeanwhile(t *testing.T) {
	host := "shop.example.com"
	rt := residentRoute(host)
	a, b, clk, _, _, _ := residentService(t, time.Hour, rt)
	passed := make(chan struct{})
	resume := make(chan struct{})
	var once sync.Once
	a.residentGatesPassed = func(string) {
		once.Do(func() { close(passed); <-resume })
	}
	b.mu.Lock()
	b.startErr = errors.New("health: socket never accepted")
	b.mu.Unlock()
	a.rootfsTick()
	<-passed
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://shop.example.com/", nil), rt, okHandler())
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("the failing request: %d", rec.Code)
	}
	if st, _ := a.residentOf(host); st.failures != 1 || !st.retryAt.After(clk.now()) {
		t.Fatalf("after the failed request %+v, want a backoff", st)
	}
	close(resume)
	waitFor(t, "the job to give back its reservation", func() bool { return a.startingNow() == 0 })
	if n := b.startCount(); n != 1 || a.hasEntry(host) {
		t.Fatalf("starts = %d: the reserved job ignored the backoff the request's failure set", n)
	}
}

// [Astra R1 5] A held lease and refused config are refusals (verdictOf,
// residentFailure); a held lease paces the tick by its own retry-after and
// counts nothing, and a request is not held back by that pacing.
func TestResidentOwnershipRefusalsArePacedNotCounted(t *testing.T) {
	for _, err := range []error{&errLeaseHeld{holder: "box-b", retryAfter: 10 * time.Second}, &errConfigRefused{err: errors.New("no key")}} {
		marked := markOwnershipRefusal(residentRoute("shop.example.com"), err)
		if v := verdictOf(fmt.Errorf("x: %w", marked)); v != gateNoOwnership {
			t.Errorf("%T on a rootfs row: verdictOf = %d, want gateNoOwnership", err, v)
		}
		if residentFailure(fmt.Errorf("x: %w", marked)) {
			t.Errorf("%T on a rootfs row: residentFailure = true", err)
		}
	}
	host := "shop.example.com"
	a, b, clk, _, _, _ := residentService(t, time.Hour, residentRoute(host))
	b.mu.Lock()
	b.acquireErr = &errLeaseHeld{holder: "box-b", retryAfter: 10 * time.Second}
	b.mu.Unlock()
	tickSettled(t, a)
	tickSettled(t, a)
	if st, _ := a.residentOf(host); st.failures != 0 || b.acquireCount() != 1 {
		t.Fatalf("a held lease: %+v, acquires %d; want no failure and one ask", st, b.acquireCount())
	}
	if _, err := a.beginRequest(context.Background(), residentRoute(host)); err == nil || errors.As(err, new(*errResidentBackoff)) {
		t.Fatalf("a request under ownership pacing: %v, want the lease's own answer", err)
	}
	clk.advance(10 * time.Second)
	b.mu.Lock()
	b.acquireErr = nil
	b.mu.Unlock()
	startResident(t, a, host)
}

// [Astra R2 2, INV-6] The ownership reclassification is a runtime row's
// only: on a binary row a held lease and refused config keep main's
// classification (verdictOf gateProceed, classifyStep stepFailed), through
// doWake's own Acquire and directly; on a rootfs row they are refusals.
func TestOwnershipRefusalIsARuntimeRowsOnly(t *testing.T) {
	for _, cause := range []error{&errLeaseHeld{holder: "box-b", retryAfter: time.Minute}, &errConfigRefused{err: errors.New("no key")}} {
		binary := testRoute("blog.example.com")
		if got := markOwnershipRefusal(binary, cause); got != cause {
			t.Errorf("%T: a binary row's error was marked: %v", cause, got)
		}
		if v, s := verdictOf(cause), classifyStep(context.Background(), cause); v != gateProceed || s != stepFailed {
			t.Errorf("%T unmarked: verdictOf %d, classifyStep %d; want main's gateProceed and stepFailed", cause, v, s)
		}
		for _, row := range []struct {
			name string
			rt   registry.Route
			want gateVerdict
		}{{"binary", binary, gateProceed}, {"rootfs", rootfsGateRoute("shop.example.com"), gateNoOwnership}} {
			t.Run(fmt.Sprintf("%T/%s", cause, row.name), func(t *testing.T) {
				a, b, _, _ := gateService(t)
				b.mu.Lock()
				b.acquireErr = cause
				b.mu.Unlock()
				err := dueWake(a, row.rt)
				if !errors.As(err, new(*errLeaseHeld)) && !errors.As(err, new(*errConfigRefused)) {
					t.Fatalf("the wake's error %v lost its typed cause", err)
				}
				if v := verdictOf(err); v != row.want {
					t.Fatalf("verdictOf = %d, want %d", v, row.want)
				}
			})
		}
	}
}

// [Astra R2 1, round 3's ruling] A `carlos restart` queued while the wake
// was under way stops the resident the instant its wake installs it. The
// lease watch is installed by the install itself (installProcLocked), so
// the stopping entry is watched: its drain hangs, the lease is lost, the
// generation is killed at once, and the entry and its lease are held until
// that kill's proof has returned.
func TestResidentQueuedRestartDuringWakeIsWatched(t *testing.T) {
	host := "shop.example.com"
	a, kb, _, _ := residentKillService(t, residentRoute(host))
	var rep *ownedRep
	kb.mu.Lock()
	kb.repWrap = func(r *fakeRep) Rep {
		r.setOnClose(func() { kb.record("close") })
		rep = newOwnedRep(r, time.Now().Add(time.Hour))
		return rep
	}
	gate := make(chan struct{})
	kb.startGate = gate
	kb.mu.Unlock()
	a.rootfsTick()
	waitFor(t, "the wake's start", func() bool { return kb.startCount() == 1 })
	if a.Bounce(host) {
		t.Fatal("Bounce stopped a waking entry; it must queue")
	}
	proc := kb.lastProc()
	drain := make(chan struct{})
	proc.setStopGate(drain) // the bounce's SIGTERM drain hangs
	proved := make(chan struct{})
	var provedOnce sync.Once
	releaseProof := func() { provedOnce.Do(func() { close(proved) }) }
	var killed sync.Once
	endAll := func() { killed.Do(func() { proc.exit(); close(drain) }) }
	// The proof first: the kill callback may be inside killed.Do waiting on
	// it, and endAll's Do would wait for that callback. Then the drain.
	t.Cleanup(func() { releaseProof(); endAll() })
	var heldAtKill, closedAtKill bool
	kb.kmu.Lock()
	kb.onKill = func(uint64) {
		killed.Do(func() {
			heldAtKill, closedAtKill = a.hasEntry(host), rep.isClosed()
			<-proved // the kill's proof is still outstanding
			proc.exit()
			close(drain)
		})
	}
	kb.kmu.Unlock()
	close(gate)
	waitFor(t, "the queued restart's stop to begin", func() bool { return proc.stopEntered() == 1 })
	a.mu.Lock()
	e := a.entries[host]
	watched := e != nil && e.ownerDone != nil && e.state == actStopping
	a.mu.Unlock()
	if !watched {
		t.Fatal("the resident went into stopping without its lease watch")
	}
	rep.lose(errors.New("renew: the lock was taken"))
	waitFor(t, "the kill at loss", func() bool { return len(kb.killTimes()) > 0 })
	time.Sleep(50 * time.Millisecond)
	if !a.hasEntry(host) || rep.isClosed() {
		t.Fatal("the entry or the lease was released while the kill's proof was outstanding")
	}
	releaseProof()
	waitFor(t, "the stop to finish", func() bool { return !a.hasEntry(host) })
	if !heldAtKill || closedAtKill {
		t.Fatalf("at the kill: entry held %v, lease closed %v; want held and not closed", heldAtKill, closedAtKill)
	}
	ev := kb.events()
	if k, c := indexWithPrefix(ev, "kill:"), indexWithPrefix(ev, "close"); k < 0 || c < k {
		t.Fatalf("order %v: the lease went before the kill", ev)
	}
}
