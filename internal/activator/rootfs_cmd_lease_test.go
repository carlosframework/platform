package activator

// Rootfs apps Plan 6 Task 7a (Call A1; C7): a carlos run on a rootfs row is
// under the instance's lease watch, hibernating or resident. When the watch
// begins the lease's drain (residentLeaseShort) the run is stopped, whatever
// the entry's state; at the loss itself its unit is killed outright by root
// (KillOneShot), at once and again when a start in flight returns, beside a
// resident's generation kills; and the lease is released only after the
// run's hold is proven. Not parallel: residentPoll and residentDrainBudget
// are package vars.

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
)

// leaseCmdUnit is a run's unit whose settles are recorded among the
// backend's events ("settle", or event when set: a session's unit records
// "settle:tty"), failing while settleErr is set.
type leaseCmdUnit struct {
	b         *fakeBackend
	event     string
	term      Terminal // a session's unit's; nil for a run's
	mu        sync.Mutex
	settles   int
	settleErr error
	settledAt time.Time // when a settle last succeeded
}

func (u *leaseCmdUnit) Invocation() string { return "inv1" }
func (u *leaseCmdUnit) Poll(ctx context.Context) (instancectl.CmdStatus, error) {
	<-ctx.Done()
	return instancectl.CmdStatus{}, ctx.Err()
}
func (u *leaseCmdUnit) Terminal() Terminal { return u.term }
func (u *leaseCmdUnit) StopAndSettle(context.Context) error {
	if u.event != "" {
		u.b.record(u.event)
	} else {
		u.b.record("settle")
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.settles++
	if u.settleErr == nil {
		u.settledAt = time.Now()
	}
	return u.settleErr
}
func (u *leaseCmdUnit) setSettleErr(err error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.settleErr = err
}
func (u *leaseCmdUnit) settleCount() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.settles
}

// runLeaseBackend is killBackend (KillGen recorded "kill:<n>") with the run
// capability on the nested layout and the one-shot kill (oneShotKiller),
// recorded "killoneshot:<role>" with its time. A run's StartCmd blocks on
// startGate when it is set, after closing startEntered; a session's
// (spec.TTY set, recorded "starttty:<id>") on ttyGate after ttyEntered,
// and returns ttyUnit.
type runLeaseBackend struct {
	*killBackend
	unit    *leaseCmdUnit
	ttyUnit *leaseCmdUnit

	omu          sync.Mutex
	oneShots     []time.Time
	oneShotRoles []instancectl.Role     // beside oneShots
	onOneShotOf  func(instancectl.Role) // a test's seam, as onOneShot, told the role
	ttyGate      chan struct{}
	ttyEntered   chan struct{}
	ttyStarts    int
	onOneShot    func()
	startGate    chan struct{}
	startEntered chan struct{}
	cmdStarts    int
	// killVia, when set, is the kill itself: a real ExecBackend's.
	killVia oneShotKiller
}

func (b *runLeaseBackend) StartCmd(_ context.Context, _ registry.Route, spec CmdSpec) (CmdUnit, error) {
	if spec.TTY != nil {
		b.omu.Lock()
		gate, entered := b.ttyGate, b.ttyEntered
		b.ttyStarts++
		b.omu.Unlock()
		b.record("starttty:" + spec.RunID)
		if entered != nil {
			close(entered)
		}
		if gate != nil {
			<-gate
		}
		return b.ttyUnit, nil
	}
	b.omu.Lock()
	gate, entered := b.startGate, b.startEntered
	b.cmdStarts++
	b.omu.Unlock()
	b.record("startcmd:" + spec.RunID)
	if entered != nil {
		close(entered)
	}
	if gate != nil {
		<-gate
	}
	return b.unit, nil
}

func (b *runLeaseBackend) KillOneShot(_ context.Context, rt registry.Route, role instancectl.Role) error {
	b.omu.Lock()
	b.oneShots = append(b.oneShots, time.Now())
	b.oneShotRoles = append(b.oneShotRoles, role)
	hook, hookOf := b.onOneShot, b.onOneShotOf
	b.omu.Unlock()
	if hook != nil {
		hook() // a test's seam: the kill's way to root, delayed
	}
	if hookOf != nil {
		hookOf(role)
	}
	// Recorded when the kill reaches root, after any delay.
	b.record(fmt.Sprintf("killoneshot:%s", role))
	if b.killVia != nil {
		return b.killVia.KillOneShot(context.Background(), rt, role)
	}
	return nil
}

func (b *runLeaseBackend) oneShotKills() []time.Time {
	b.omu.Lock()
	defer b.omu.Unlock()
	return append([]time.Time(nil), b.oneShots...)
}

// killsOf is when each KillOneShot of role was asked.
func (b *runLeaseBackend) killsOf(role instancectl.Role) []time.Time {
	b.omu.Lock()
	defer b.omu.Unlock()
	var out []time.Time
	for i, r := range b.oneShotRoles {
		if r == role {
			out = append(out, b.oneShots[i])
		}
	}
	return out
}

func (b *runLeaseBackend) ttyStartCount() int {
	b.omu.Lock()
	defer b.omu.Unlock()
	return b.ttyStarts
}

func (b *runLeaseBackend) starts() int {
	b.omu.Lock()
	defer b.omu.Unlock()
	return b.cmdStarts
}

// runLeaseService is residentKillService over a runLeaseBackend. Its
// leaseNow puts every rootfs run's headroom check an hour before the
// lease's safety deadline, so a short test lease still admits a run; the
// test that checks the headroom sets its own.
func runLeaseService(t *testing.T, routes ...registry.Route) (*Service, *runLeaseBackend, *fakeClock) {
	t.Helper()
	fb := &fakeBackend{layoutFn: func(registry.Route) (Layout, string) { return LayoutNested, "" }}
	b := &runLeaseBackend{killBackend: &killBackend{fakeBackend: fb}}
	b.unit = &leaseCmdUnit{b: fb}
	b.ttyUnit = &leaseCmdUnit{b: fb, event: "settle:tty", term: &fakeTerminal{}}
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	a := newTrackedService(t, Config{Bucket: "test-bucket", Idle: time.Hour}, b, reg)
	a.now = clk.now
	a.gens = true
	armRootfsForTest(a)
	startsFromStagedIdentity(fb)
	a.residentJitter = func() float64 { return 0 }
	a.residentLister = &fakeResidents{routes: routes}
	a.leaseNow = func() time.Time { return time.Now().Add(-time.Hour) }
	t.Cleanup(func() {
		// A test that failed with a run unproven leaves a stop pending:
		// prove it, and let the sweep finish it, before the Shutdown.
		b.unit.setSettleErr(nil)
		b.ttyUnit.setSettleErr(nil)
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && a.stopsPending(); {
			clk.advance(time.Minute)
			a.sweepOnce()
			time.Sleep(10 * time.Millisecond)
		}
		a.Shutdown(context.Background())
	})
	return a, b, clk
}

// stopsPending reports whether any entry is stopping.
func (a *Service) stopsPending() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, e := range a.entries {
		if e.state == actStopping {
			return true
		}
	}
	return false
}

// ownedRepUntil has b's next replica carry the lease's own signal with
// until as its safety deadline, recording "close" when it is given back,
// and returns where the replica will be.
func ownedRepUntil(b *runLeaseBackend, until func() time.Time) *atomic.Pointer[ownedRep] {
	var p atomic.Pointer[ownedRep]
	b.mu.Lock()
	b.repWrap = func(r *fakeRep) Rep {
		r.setOnClose(func() { b.record("close") })
		o := newOwnedRep(r, until())
		p.Store(o)
		return o
	}
	b.mu.Unlock()
	return &p
}

func lastIndexOf(events []string, ev string) int {
	for i := len(events) - 1; i >= 0; i-- {
		if events[i] == ev {
			return i
		}
	}
	return -1
}

// stallDrain holds proc's SIGTERM drain until the returned end is called;
// a generation kill (KillGen) ends it too. end is safe to call twice and
// runs at cleanup.
func stallDrain(t *testing.T, b *runLeaseBackend, proc *fakeProc) (end func()) {
	t.Helper()
	drain := make(chan struct{})
	proc.setStopGate(drain)
	var once sync.Once
	end = func() { once.Do(func() { proc.exit(); close(drain) }) }
	t.Cleanup(end)
	b.kmu.Lock()
	b.onKill = func(uint64) { end() }
	b.kmu.Unlock()
	return end
}

// finishStop advances the clock and sweeps until host's stop is finished.
func finishStopOf(t *testing.T, a *Service, clk *fakeClock, host string) {
	t.Helper()
	waitFor(t, "the stop to finish", func() bool {
		clk.advance(time.Minute)
		a.sweepOnce()
		return !a.hasEntry(host)
	})
}

// An awake resident with a run attached and its web drain stalled: the
// loss asks root to kill the run's unit at once (KillOneShot cmd), beside
// the generation kill, before anything of the entry's stop has settled the
// run; the run reads as interrupted by the lost lease at the loss; the
// lease is given back only after the run's hold is proven.
func TestResidentLeaseLossKillsAnAttachedRun(t *testing.T) {
	host := "shop.example.com"
	a, b, clk := runLeaseService(t, residentRoute(host))
	rep := ownedRepUntil(b, func() time.Time { return time.Now().Add(time.Hour) })
	startResident(t, a, host)
	var settled atomic.Int32
	run, err := a.RunCmd(context.Background(), residentRoute(host), CmdSpec{RunID: "run_a", AfterSettled: func() { settled.Add(1) }})
	if err != nil {
		t.Fatalf("RunCmd: %v", err)
	}
	end := stallDrain(t, b, b.lastProc())
	b.kmu.Lock()
	b.onKill = nil // the drain stays stalled until the test ends it
	b.kmu.Unlock()
	b.unit.setSettleErr(errors.New("processes remained"))
	lostAt := time.Now()
	rep.Load().lose(errors.New("renew: the lock was taken"))
	waitFor(t, "the run's kill at the loss", func() bool { return len(b.oneShotKills()) > 0 })
	if d := b.oneShotKills()[0].Sub(lostAt); d > time.Second {
		t.Fatalf("the run was killed %s after the loss", d)
	}
	waitFor(t, "the generation's kill", func() bool { return len(b.killTimes()) > 0 })
	ev := b.events()
	if k, s := indexWithPrefix(ev, "killoneshot:cmd"), indexWithPrefix(ev, "settle"); k < 0 || s >= 0 && s < k {
		t.Fatalf("events %v: the run was not killed before anything settled it", ev)
	}
	if why, at := run.Interrupted(); why != StopLeaseLost || !at.Equal(clk.now()) {
		t.Fatalf("Interrupted() = %q at %v, want %q at the loss (%v)", why, at, StopLeaseLost, clk.now())
	}
	// The drain ends; the run's settle still fails, so the stop keeps the
	// lease.
	end()
	waitFor(t, "the entry's stop to keep its unproven run", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		e := a.entries[host]
		return e != nil && e.pendingStop
	})
	if rep.Load().isClosed() || settled.Load() != 0 {
		t.Fatalf("while the run was unproven: lease closed %v, AfterSettled %d", rep.Load().isClosed(), settled.Load())
	}
	b.unit.setSettleErr(nil)
	finishStopOf(t, a, clk, host)
	ev = b.events()
	if s, c := lastIndexOf(ev, "settle"), indexWithPrefix(ev, "close"); c < 0 || c < s {
		t.Fatalf("events %v: the lease was given back before the run's hold was proven", ev)
	}
	run.Release()
	waitFor(t, "AfterSettled after the proof", func() bool { return settled.Load() >= 1 })
	time.Sleep(20 * time.Millisecond)
	if n := settled.Load(); n != 1 {
		t.Fatalf("AfterSettled ran %d times, want once", n)
	}
}

// P1 #1's scenario: the entry is already stopping (a restart, its drain
// stalled) when the lease runs short and then is lost. residentLeaseShort
// stops the run anyway, before the safety deadline, and the loss kills it.
func TestResidentLeaseLossKillsTheRunOfAnAlreadyStoppingEntry(t *testing.T) {
	shrinkDrainBudget(t, 400*time.Millisecond)
	host := "shop.example.com"
	a, b, clk := runLeaseService(t, residentRoute(host))
	deadline := time.Now().Add(1200 * time.Millisecond)
	ownedRepUntil(b, func() time.Time { return deadline })
	startResident(t, a, host)
	run, err := a.RunCmd(context.Background(), residentRoute(host), CmdSpec{RunID: "run_a"})
	if err != nil {
		t.Fatalf("RunCmd: %v", err)
	}
	stallDrain(t, b, b.lastProc())
	b.unit.setSettleErr(errors.New("processes remained"))
	if !a.Bounce(host) {
		t.Fatal("Bounce found no awake entry")
	}
	waitFor(t, "the run's stop at the short lease", func() bool { return b.unit.settleCount() > 0 })
	if !time.Now().Before(deadline) {
		t.Fatalf("the run's stop began %s after the safety deadline", time.Since(deadline))
	}
	waitFor(t, "the run's kill at the loss", func() bool { return len(b.oneShotKills()) > 0 })
	if k := b.oneShotKills()[0]; k.Before(deadline.Add(-50 * time.Millisecond)) {
		t.Fatalf("the kill came %s before the loss", deadline.Sub(k))
	}
	if why, _ := run.Interrupted(); why != StopLeaseLost {
		t.Fatalf("Interrupted() = %q, want %q", why, StopLeaseLost)
	}
	b.unit.setSettleErr(nil)
	finishStopOf(t, a, clk, host)
	run.Release()
}

// A start in flight at the loss: the kill is asked at once, and again once
// the start returns a unit; the hold then settles and AfterSettled runs
// once.
func TestResidentLeaseLossKillsARunWhoseStartIsInFlight(t *testing.T) {
	host := "shop.example.com"
	a, b, clk := runLeaseService(t, residentRoute(host))
	rep := ownedRepUntil(b, func() time.Time { return time.Now().Add(time.Hour) })
	startResident(t, a, host)
	b.kmu.Lock()
	b.onKill = func(uint64) { b.lastProc().exit() }
	b.kmu.Unlock()
	gate, entered := make(chan struct{}), make(chan struct{})
	b.omu.Lock()
	b.startGate, b.startEntered = gate, entered
	b.omu.Unlock()
	var opened sync.Once
	open := func() { opened.Do(func() { close(gate) }) }
	t.Cleanup(open)
	var settled atomic.Int32
	type result struct {
		run CmdHandle
		err error
	}
	ran := make(chan result, 1)
	go func() {
		run, err := a.RunCmd(context.Background(), residentRoute(host), CmdSpec{RunID: "run_a", AfterSettled: func() { settled.Add(1) }})
		ran <- result{run, err}
	}()
	<-entered
	rep.Load().lose(errors.New("renew: the lock was taken"))
	waitFor(t, "the kill at the loss", func() bool { return len(b.oneShotKills()) == 1 })
	time.Sleep(50 * time.Millisecond)
	if n := len(b.oneShotKills()); n != 1 {
		t.Fatalf("%d kills while the start is blocked, want one", n)
	}
	open()
	waitFor(t, "the kill again once the start returned its unit", func() bool { return len(b.oneShotKills()) == 2 })
	r := <-ran
	if r.err != nil {
		t.Fatalf("RunCmd: %v", r.err)
	}
	waitFor(t, "the hold to settle", func() bool { return settled.Load() == 1 })
	if why, _ := r.run.Interrupted(); why != StopLeaseLost {
		t.Fatalf("Interrupted() = %q, want %q", why, StopLeaseLost)
	}
	r.run.Release()
	finishStopOf(t, a, clk, host)
	if n := settled.Load(); n != 1 {
		t.Fatalf("AfterSettled ran %d times, want once", n)
	}
}

// A renewal that hangs: the run's stop begins at residentLeaseShort, not
// after the stalled web drain, and is proven before the safety deadline.
func TestResidentLeaseShortStopsTheRunBeforeTheDrain(t *testing.T) {
	shrinkDrainBudget(t, 800*time.Millisecond)
	host := "shop.example.com"
	a, b, clk := runLeaseService(t, residentRoute(host))
	deadline := time.Now().Add(1500 * time.Millisecond)
	ownedRepUntil(b, func() time.Time { return deadline })
	startResident(t, a, host)
	var settled atomic.Int32
	run, err := a.RunCmd(context.Background(), residentRoute(host), CmdSpec{RunID: "run_a", AfterSettled: func() { settled.Add(1) }})
	if err != nil {
		t.Fatalf("RunCmd: %v", err)
	}
	proc := b.lastProc()
	stallDrain(t, b, proc)
	waitFor(t, "the run proven stopped at the short lease", func() bool { return settled.Load() == 1 })
	if !time.Now().Before(deadline) {
		t.Fatalf("the run was proven stopped %s after the safety deadline", time.Since(deadline))
	}
	if proc.stopCalls() != 0 {
		t.Fatal("the generation's drain finished first: the run waited for it")
	}
	if why, _ := run.Interrupted(); why != StopLeaseLost {
		t.Fatalf("Interrupted() = %q, want %q", why, StopLeaseLost)
	}
	finishStopOf(t, a, clk, host)
	run.Release()
}

// The run's headroom: with less than oneShotStartLead left before the
// lease's safety deadline at the last check, a rootfs run is refused as a
// lost lease, StartCmd is never called, and AfterSettled runs once.
func TestRootfsRunRefusedWithoutLeaseHeadroom(t *testing.T) {
	host := "shop.example.com"
	a, b, _ := runLeaseService(t, residentRoute(host))
	until := time.Now().Add(time.Hour)
	ownedRepUntil(b, func() time.Time { return until })
	startResident(t, a, host)
	a.leaseNow = func() time.Time { return until.Add(-oneShotStartLead()).Add(time.Millisecond) }
	var settled atomic.Int32
	_, err := a.RunCmd(context.Background(), residentRoute(host), CmdSpec{RunID: "run_a", AfterSettled: func() { settled.Add(1) }})
	var se *CmdStoppedError
	if !errors.As(err, &se) || se.Reason != StopLeaseLost {
		t.Fatalf("RunCmd = %v, want CmdStoppedError{StopLeaseLost}", err)
	}
	if b.starts() != 0 || settled.Load() != 1 {
		t.Fatalf("starts %d, AfterSettled %d; want none and once", b.starts(), settled.Load())
	}
	// With the lead and a second more, the run starts.
	a.leaseNow = func() time.Time { return until.Add(-oneShotStartLead()).Add(-time.Second) }
	run, err := a.RunCmd(context.Background(), residentRoute(host), CmdSpec{RunID: "run_b"})
	if err != nil {
		t.Fatalf("RunCmd with headroom: %v", err)
	}
	if err := run.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	run.Release()
}

// A binary always-on row's run is never killed through the lease: no
// KillOneShot is asked when its lease is lost, at the tick, or at its stop.
func TestBinaryRunsNeverAskTheLeaseKill(t *testing.T) {
	host := "blog.example.com"
	a, b, clk := runLeaseService(t)
	rep := ownedRepUntil(b, func() time.Time { return time.Now().Add(time.Hour) })
	rt := testRoute(host)
	rt.Hibernate = false
	run, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_a"})
	if err != nil {
		t.Fatalf("RunCmd: %v", err)
	}
	a.mu.Lock()
	e := a.entries[host]
	fs := a.stopOneShotsAtLeaseLocked(e, e.route, true)
	a.mu.Unlock()
	if len(fs) != 0 {
		t.Fatalf("a binary row's lease stop has %d one-shot funcs", len(fs))
	}
	rep.Load().lose(errors.New("renew: the lock was taken"))
	a.rootfsTick()
	a.Bounce(host)
	finishStopOf(t, a, clk, host)
	run.Release()
	if n := len(b.oneShotKills()); n != 0 {
		t.Fatalf("a binary row's run was killed through the lease %d times", n)
	}
}

// Astra R1 P1-1: a hibernating rootfs row woken by RunCmd is under the
// lease watch from its wake's install. At short its run's stop starts; at
// the loss root kills the run's unit at once; no generation kill and no
// worker stop are asked (its web stays the sweep's). An entry already
// stopping (an idle stop, its drain stalled) gets the same kill.
func TestHibernatingRootfsLeaseLossKillsItsRun(t *testing.T) {
	for _, stopping := range []bool{false, true} {
		t.Run(map[bool]string{false: "awake", true: "already stopping"}[stopping], func(t *testing.T) {
			shrinkDrainBudget(t, 400*time.Millisecond)
			host := "shop.example.com"
			a, b, clk := runLeaseService(t)
			deadline := time.Now().Add(1500 * time.Millisecond)
			ownedRepUntil(b, func() time.Time { return deadline })
			rt := rootfsGateRoute(host)
			run, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_a"})
			if err != nil {
				t.Fatalf("RunCmd: %v", err)
			}
			a.mu.Lock()
			watched := a.entries[host] != nil && a.entries[host].ownerDone != nil
			a.mu.Unlock()
			if !watched {
				t.Fatal("the wake's install left the hibernating rootfs entry unwatched")
			}
			proc := b.lastProc()
			end := stallDrain(t, b, proc)
			b.unit.setSettleErr(errors.New("processes remained"))
			if stopping {
				if err := run.Stop(context.Background()); err == nil {
					t.Fatal("the run's Stop succeeded with its settle failing")
				}
				run.Release()
				clk.advance(2 * time.Hour)
				a.sweepOnce()
				if why := a.stopWhyOf(host); why != StopIdle {
					t.Fatalf("the idle sweep did not stop the entry: %q", why)
				}
			}
			before := b.unit.settleCount()
			waitFor(t, "the run's stop at the short lease", func() bool { return b.unit.settleCount() > before })
			if !time.Now().Before(deadline) {
				t.Fatalf("the run's stop began %s after the safety deadline", time.Since(deadline))
			}
			waitFor(t, "the run's kill at the loss", func() bool { return len(b.oneShotKills()) > 0 })
			time.Sleep(50 * time.Millisecond)
			if n := len(b.killTimes()); n != 0 {
				t.Fatalf("a hibernating row's generation was killed %d times at the loss", n)
			}
			if !stopping {
				if why := a.stopWhyOf(host); why != "" {
					t.Fatalf("the watch began a hibernating entry's stop (%q): its web is the sweep's", why)
				}
				if why, _ := run.Interrupted(); why != StopLeaseLost {
					t.Fatalf("Interrupted() = %q, want %q", why, StopLeaseLost)
				}
				run.Release()
			}
			end()
			b.unit.setSettleErr(nil)
			finishStopOf(t, a, clk, host)
		})
	}
}

// A hibernating rootfs row whose replica has no lease signal: one tick,
// with its replica's Err set, asks KillOneShot once (latched), off a.mu;
// a later tick asks nothing more, and no generation is killed.
func TestHibernatingRootfsTickFallbackKillsItsRun(t *testing.T) {
	host := "shop.example.com"
	a, b, clk := runLeaseService(t)
	rt := rootfsGateRoute(host)
	run, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_a"})
	if err != nil {
		t.Fatalf("RunCmd: %v", err)
	}
	asked := make(chan struct{}, 4)
	hold := make(chan struct{})
	var released sync.Once
	letGo := func() { released.Do(func() { close(hold) }) }
	t.Cleanup(letGo)
	b.omu.Lock()
	b.onOneShot = func() { asked <- struct{}{}; <-hold }
	b.omu.Unlock()
	b.lastRep().setErr(errors.New("lease renewal failed"))
	a.rootfsTick() // returns with the kill held: it runs off the tick
	select {
	case <-asked:
	case <-time.After(5 * time.Second):
		t.Fatal("the tick asked no kill")
	}
	a.mu.Lock()
	//lint:ignore SA2001 a barrier: taking a.mu proves the kill runs off it
	a.mu.Unlock()
	letGo()
	a.rootfsTick()
	time.Sleep(50 * time.Millisecond)
	if n := len(b.oneShotKills()); n != 1 {
		t.Fatalf("%d kills over two ticks, want one (latched)", n)
	}
	if n := len(b.killTimes()); n != 0 {
		t.Fatalf("a hibernating row's generation was killed %d times", n)
	}
	waitFor(t, "the run's stop after the kill", func() bool { return b.unit.settleCount() > 0 })
	run.Release()
	a.Bounce(host)
	finishStopOf(t, a, clk, host)
}

// The worker rule for a run: an awake rootfs entry whose replica has the
// lease's signal but no watch running refuses a run as a lost lease;
// StartCmd is never called and AfterSettled runs once.
func TestRootfsRunRefusedWhenUnwatched(t *testing.T) {
	host := "shop.example.com"
	a, b, _ := runLeaseService(t, residentRoute(host))
	ownedRepUntil(b, func() time.Time { return time.Now().Add(time.Hour) })
	e := startResident(t, a, host)
	a.mu.Lock()
	close(e.ownerDone)
	e.ownerDone = nil
	a.mu.Unlock()
	var settled atomic.Int32
	_, err := a.RunCmd(context.Background(), residentRoute(host), CmdSpec{RunID: "run_a", AfterSettled: func() { settled.Add(1) }})
	var se *CmdStoppedError
	if !errors.As(err, &se) || se.Reason != StopLeaseLost {
		t.Fatalf("RunCmd = %v, want CmdStoppedError{StopLeaseLost}", err)
	}
	if b.starts() != 0 || settled.Load() != 1 {
		t.Fatalf("starts %d, AfterSettled %d; want none and once", b.starts(), settled.Load())
	}
}

// With no run attached, a resident's watch is what it was: a hanging
// renewal begins the stop before the deadline and the loss kills the
// generation; an outright loss kills it at once. No one-shot kill is asked.
func TestResidentLeaseWatchUnchangedForResidents(t *testing.T) {
	t.Run("hang", func(t *testing.T) {
		shrinkDrainBudget(t, 300*time.Millisecond)
		host := "shop.example.com"
		a, b, clk := runLeaseService(t, residentRoute(host))
		deadline := time.Now().Add(900 * time.Millisecond)
		ownedRepUntil(b, func() time.Time { return deadline })
		startResident(t, a, host)
		proc := b.lastProc()
		stallDrain(t, b, proc)
		waitFor(t, "the stop at the short lease", func() bool { return a.stopWhyOf(host) == StopLeaseLost })
		if !time.Now().Before(deadline) {
			t.Fatalf("the stop began %s after the deadline", time.Since(deadline))
		}
		waitFor(t, "the kill at the loss", func() bool { return len(b.killTimes()) > 0 })
		finishStopOf(t, a, clk, host)
		if n := len(b.oneShotKills()); n != 0 {
			t.Fatalf("%d one-shot kills with no run attached", n)
		}
	})
	t.Run("loss", func(t *testing.T) {
		host := "shop.example.com"
		a, b, clk := runLeaseService(t, residentRoute(host))
		rep := ownedRepUntil(b, func() time.Time { return time.Now().Add(time.Hour) })
		e := startResident(t, a, host)
		proc := b.lastProc()
		stallDrain(t, b, proc)
		lostAt := time.Now()
		rep.Load().lose(errors.New("renew: the lock was taken"))
		waitFor(t, "the kill", func() bool { return len(b.killTimes()) > 0 })
		if d := b.killTimes()[0].Sub(lostAt); d > time.Second {
			t.Fatalf("killed %s after the loss", d)
		}
		a.mu.Lock()
		why := e.stopWhy
		a.mu.Unlock()
		if why != StopLeaseLost {
			t.Fatalf("stopped for %q, want %q", why, StopLeaseLost)
		}
		finishStopOf(t, a, clk, host)
		if n := len(b.oneShotKills()); n != 0 {
			t.Fatalf("%d one-shot kills with no run attached", n)
		}
	})
}

// Astra R1 P1 (fix round 1): a kill issued at a lease's loss only ever hits
// the command it was issued for. The old kill is held on its way to root
// (the seam) while the run it was issued for is proven gone by its own
// Stop, the entry is stopped, and a new run on the host is asked for under
// a new lease. The entry is not released, and the new run does not start,
// until the old kill has returned: the new run starts after it, and
// survives.
func TestALateLeaseKillNeverReachesTheNextRun(t *testing.T) {
	host := "shop.example.com"
	a, b, clk := runLeaseService(t)
	rep := ownedRepUntil(b, func() time.Time { return time.Now().Add(time.Hour) })
	rt := rootfsGateRoute(host)
	runA, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_a"})
	if err != nil {
		t.Fatalf("RunCmd A: %v", err)
	}
	repA := rep.Load()
	held, letGo := make(chan struct{}), make(chan struct{})
	var once, released sync.Once
	release := func() { released.Do(func() { close(letGo) }) }
	t.Cleanup(release)
	b.omu.Lock()
	b.onOneShot = func() { once.Do(func() { close(held) }); <-letGo }
	b.omu.Unlock()
	repA.lose(errors.New("renew: the lock was taken"))
	select {
	case <-held:
	case <-time.After(5 * time.Second):
		t.Fatal("no kill was issued at the loss")
	}
	// A's own Stop proves it gone while the kill is held; the entry stops.
	if err := runA.Stop(context.Background()); err != nil {
		t.Fatalf("A's Stop: %v", err)
	}
	runA.Release()
	a.Bounce(host)
	type result struct {
		run CmdHandle
		err error
	}
	ranB := make(chan result, 1)
	go func() {
		run, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_b"})
		ranB <- result{run, err}
	}()
	// Sweeps while the old kill is held: the stop stays pending, the lease
	// held, and B does not start.
	for i := 0; i < 10; i++ {
		clk.advance(time.Minute)
		a.sweepOnce()
		time.Sleep(20 * time.Millisecond)
	}
	if indexWithPrefix(b.events(), "startcmd:run_b") >= 0 {
		t.Fatalf("events %v: the next run started while the old kill was still on its way", b.events())
	}
	if repA.isClosed() {
		t.Fatal("the old lease was given back while its kill was still on its way")
	}
	release()
	var rB result
	waitFor(t, "the next run to start once the old kill returned", func() bool {
		clk.advance(time.Minute)
		a.sweepOnce()
		select {
		case rB = <-ranB:
			return true
		default:
			return false
		}
	})
	if rB.err != nil {
		t.Fatalf("RunCmd B: %v", rB.err)
	}
	ev := b.events()
	if k, s := lastIndexOf(ev, "killoneshot:cmd"), indexWithPrefix(ev, "startcmd:run_b"); k < 0 || s < k {
		t.Fatalf("events %v: the old kill reached root after the next run started", ev)
	}
	time.Sleep(50 * time.Millisecond)
	if ev2 := b.events(); lastIndexOf(ev2, "killoneshot:cmd") != lastIndexOf(ev, "killoneshot:cmd") {
		t.Fatalf("events %v: a kill reached root after the next run started", ev2)
	}
	if err := rB.run.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	rB.run.Release()
}

// While a lease stop captured for an entry is outstanding, that entry
// takes no new run (ErrCmdBusy) and admits no release command: nothing new
// may use the unit the stop names.
func TestAnOutstandingLeaseStopKeepsTheUnitFree(t *testing.T) {
	host := "shop.example.com"
	a, _, _ := runLeaseService(t)
	rt := rootfsGateRoute(host)
	run, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_a"})
	if err != nil {
		t.Fatalf("RunCmd: %v", err)
	}
	if err := run.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	run.Release()
	a.mu.Lock()
	e := a.entries[host]
	e.addLeaseStop(instancectl.RoleCmd, 1)
	admit := a.releaseAdmitLocked(e)
	a.mu.Unlock()
	returned := false
	t.Cleanup(func() { // a failure below must not leave the stop held pending
		if !returned {
			a.mu.Lock()
			e.addLeaseStop(instancectl.RoleCmd, -1)
			a.mu.Unlock()
		}
	})
	if !errors.Is(admit, errSwapBusy) {
		t.Fatalf("a release admitted with a lease stop outstanding: %v", admit)
	}
	if _, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_b"}); !errors.Is(err, ErrCmdBusy) {
		t.Fatalf("RunCmd with a lease stop outstanding = %v, want ErrCmdBusy", err)
	}
	a.mu.Lock()
	e.addLeaseStop(instancectl.RoleCmd, -1)
	returned = true
	a.mu.Unlock()
	run, err = a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_c"})
	if err != nil {
		t.Fatalf("RunCmd once the lease stop returned: %v", err)
	}
	if err := run.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	run.Release()
}

// hangingRootfsCtl is fakeControl whose rootfs stop (root's kill) never
// answers: it returns only when its context ends.
type hangingRootfsCtl struct {
	*fakeControl
	mu    sync.Mutex
	asked int
}

func (c *hangingRootfsCtl) StopRootfs(ctx context.Context, _ string, _ instancectl.Role, _ uint64, _ string, _ bool) error {
	c.mu.Lock()
	c.asked++
	c.mu.Unlock()
	<-ctx.Done()
	return ctx.Err()
}

func (c *hangingRootfsCtl) askedCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.asked
}

// Fix round 2 (Astra P2 3): how long a lease stop's count can hold an
// entry is ExecBackend.KillOneShot's own budgets, whatever its caller's
// context: root's kill on oneShotKillControlBound, then the cgroup proof
// on roleEmptyBound (shortened here to 200 ms each). A control service
// that never answers, and a cgroup that never empties, each end in an
// error within its budget; and a lease stop whose kill goes through that
// backend returns, so the entry's count drops back, without any timer
// clearing it.
func TestALeaseKillIsBoundedByKillOneShotsBudgets(t *testing.T) {
	setKnob(t, &oneShotKillControlBound, 200*time.Millisecond)
	setKnob(t, &roleEmptyBound, 200*time.Millisecond)
	const slack = 2 * time.Second

	t.Run("the control service hangs", func(t *testing.T) {
		eb, ctl := newRootfsBackend(t)
		hang := &hangingRootfsCtl{fakeControl: ctl}
		eb.Control = hang
		began := time.Now()
		err := eb.KillOneShot(context.Background(), rootfsRoute(eb), instancectl.RoleCmd)
		took := time.Since(began)
		if err == nil || hang.askedCount() != 1 {
			t.Fatalf("KillOneShot = %v with root asked %d times; want an error after one ask", err, hang.askedCount())
		}
		if took < oneShotKillControlBound || took > oneShotKillControlBound+slack {
			t.Fatalf("KillOneShot returned after %s; want its control budget, %s", took, oneShotKillControlBound)
		}
	})
	t.Run("the cgroup never empties", func(t *testing.T) {
		eb, _ := newRootfsBackend(t)
		eb.ObservePoll = 20 * time.Millisecond
		eb.CgroupEvents = func(string, string) (bool, bool, error) { return true, true, nil }
		began := time.Now()
		err := eb.KillOneShot(context.Background(), rootfsRoute(eb), instancectl.RoleCmd)
		took := time.Since(began)
		if err == nil {
			t.Fatal("KillOneShot proved a unit gone whose cgroup is populated")
		}
		if took < roleEmptyBound || took > roleEmptyBound+slack {
			t.Fatalf("KillOneShot returned after %s; want its proof budget, %s", took, roleEmptyBound)
		}
	})
	t.Run("the lease stop's count drops", func(t *testing.T) {
		host := "shop.example.com"
		a, b, clk := runLeaseService(t)
		eb, ctl := newRootfsBackend(t)
		hang := &hangingRootfsCtl{fakeControl: ctl}
		eb.Control = hang
		b.killVia = eb
		rep := ownedRepUntil(b, func() time.Time { return time.Now().Add(time.Hour) })
		run, err := a.RunCmd(context.Background(), rootfsGateRoute(host), CmdSpec{RunID: "run_a"})
		if err != nil {
			t.Fatalf("RunCmd: %v", err)
		}
		a.mu.Lock()
		e := a.entries[host]
		a.mu.Unlock()
		counted := make(chan int, 1)
		b.omu.Lock()
		b.onOneShot = func() { // off a.mu: the count while the kill is on its way
			a.mu.Lock()
			n := e.leaseStops[instancectl.RoleCmd]
			a.mu.Unlock()
			select {
			case counted <- n:
			default:
			}
		}
		b.omu.Unlock()
		lostAt := time.Now()
		rep.Load().lose(errors.New("renew: the lock was taken"))
		select {
		case n := <-counted:
			if n != 1 {
				t.Fatalf("the entry counted %d lease stops while the kill was on its way, want 1", n)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no kill was issued at the loss")
		}
		waitFor(t, "the count to drop once the hung kill returned", func() bool {
			a.mu.Lock()
			defer a.mu.Unlock()
			return pendingLeaseStopsLocked(e) == 0
		})
		if took := time.Since(lostAt); took < oneShotKillControlBound || took > oneShotKillControlBound+slack {
			t.Fatalf("the count dropped %s after the loss; want KillOneShot's control budget, %s", took, oneShotKillControlBound)
		}
		if hang.askedCount() != 1 {
			t.Fatalf("root was asked to kill %d times, want once", hang.askedCount())
		}
		run.Release()
		a.Bounce(host)
		finishStopOf(t, a, clk, host)
	})
}

// Rootfs apps Plan 6 Task 9 (PF-3): a session's tty unit is under the
// instance's lease as a run's cmd unit is, beside it. Each hold's stop and
// kill names its own role's unit and nothing of the other's.

// sessionWithFiles is a session's spec whose AfterSettled counts on n.
func sessionWithFiles(id string, n *atomic.Int32) CmdSpec {
	s := sessionSpec(id)
	s.AfterSettled = func() { n.Add(1) }
	return s
}

// An awake resident with a run and a session attached, its web drain
// stalled: the loss asks root to kill the cmd unit and the tty unit, each
// once and at once, beside the generation kill, before anything settles
// either; both read as interrupted by the lost lease. Each hold is proven
// on its own: the run's proof runs the run's AfterSettled and nothing of
// the session's, and the lease is given back only once both are proven.
func TestResidentLeaseLossKillsTheSessionBesideTheRun(t *testing.T) {
	host := "shop.example.com"
	a, b, clk := runLeaseService(t, residentRoute(host))
	rep := ownedRepUntil(b, func() time.Time { return time.Now().Add(time.Hour) })
	startResident(t, a, host)
	var runFiles, sesFiles atomic.Int32
	run, err := a.RunCmd(context.Background(), residentRoute(host), CmdSpec{RunID: "run_a", AfterSettled: func() { runFiles.Add(1) }})
	if err != nil {
		t.Fatalf("RunCmd run: %v", err)
	}
	ses, err := a.RunCmd(context.Background(), residentRoute(host), sessionWithFiles("ses_a", &sesFiles))
	if err != nil {
		t.Fatalf("RunCmd session: %v", err)
	}
	end := stallDrain(t, b, b.lastProc())
	b.kmu.Lock()
	b.onKill = nil // the drain stays stalled until the test ends it
	b.kmu.Unlock()
	b.unit.setSettleErr(errors.New("processes remained"))
	b.ttyUnit.setSettleErr(errors.New("processes remained"))
	lostAt := time.Now()
	rep.Load().lose(errors.New("renew: the lock was taken"))
	waitFor(t, "both kills at the loss", func() bool {
		return len(b.killsOf(instancectl.RoleCmd)) > 0 && len(b.killsOf(instancectl.RoleTTY)) > 0
	})
	for _, role := range []instancectl.Role{instancectl.RoleCmd, instancectl.RoleTTY} {
		if d := b.killsOf(role)[0].Sub(lostAt); d > time.Second {
			t.Fatalf("the %s unit was killed %s after the loss", role, d)
		}
	}
	waitFor(t, "the generation's kill", func() bool { return len(b.killTimes()) > 0 })
	// killsOf is published as a kill is asked, before its event is
	// recorded, and each hold's stop records its reason after its kill
	// returns (fix round 1, Astra P2 2): wait for both holds to read as
	// interrupted and for each one's first settle attempt to have ended.
	waitFor(t, "both holds interrupted and their first settles over", func() bool {
		for _, c := range []struct {
			h    CmdHandle
			unit *leaseCmdUnit
		}{{run, b.unit}, {ses, b.ttyUnit}} {
			if why, _ := c.h.Interrupted(); why == "" || c.unit.settleCount() < 1 || !c.h.(*cmdRun).h.settlingDone() {
				return false
			}
		}
		return true
	})
	// Each lease stop kills its own unit before it settles it; the two
	// run at once, so one's settle may come before the other's kill.
	ev := b.events()
	for kill, settle := range map[string]string{"killoneshot:cmd": "settle", "killoneshot:tty": "settle:tty"} {
		if k, s := slices.Index(ev, kill), slices.Index(ev, settle); k < 0 || s >= 0 && s < k {
			t.Fatalf("events %v: %s did not come before %s", ev, kill, settle)
		}
	}
	for name, h := range map[string]CmdHandle{"run": run, "session": ses} {
		if why, at := h.Interrupted(); why != StopLeaseLost || !at.Equal(clk.now()) {
			t.Fatalf("the %s's Interrupted() = %q at %v, want %q at the loss", name, why, at, StopLeaseLost)
		}
	}
	end()
	waitFor(t, "the entry's stop to keep its unproven holds", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		e := a.entries[host]
		return e != nil && e.pendingStop
	})
	if rep.Load().isClosed() || runFiles.Load() != 0 || sesFiles.Load() != 0 {
		t.Fatalf("while both were unproven: lease closed %v, run files %d, session files %d", rep.Load().isClosed(), runFiles.Load(), sesFiles.Load())
	}
	// The run is proven; the session is not. The run's files go, the
	// session's stay, and the lease stays.
	b.unit.setSettleErr(nil)
	waitFor(t, "the run's proof", func() bool {
		clk.advance(time.Minute)
		a.sweepOnce()
		return runFiles.Load() == 1
	})
	if rep.Load().isClosed() || sesFiles.Load() != 0 || !a.hasEntry(host) {
		t.Fatalf("with the session unproven: lease closed %v, session files %d, entry %v", rep.Load().isClosed(), sesFiles.Load(), a.hasEntry(host))
	}
	b.ttyUnit.setSettleErr(nil)
	finishStopOf(t, a, clk, host)
	ev = b.events()
	c := indexWithPrefix(ev, "close")
	if c < 0 || c < lastIndexOf(ev, "settle") || c < lastIndexOf(ev, "settle:tty") {
		t.Fatalf("events %v: the lease was given back before both holds were proven", ev)
	}
	if n, m := len(b.killsOf(instancectl.RoleCmd)), len(b.killsOf(instancectl.RoleTTY)); n != 1 || m != 1 {
		t.Fatalf("kills: cmd %d, tty %d; want one each", n, m)
	}
	run.Release()
	ses.Release()
	waitFor(t, "the session's files after its proof", func() bool { return sesFiles.Load() == 1 })
	time.Sleep(20 * time.Millisecond)
	if r, s := runFiles.Load(), sesFiles.Load(); r != 1 || s != 1 {
		t.Fatalf("AfterSettled ran %d times for the run and %d for the session, want once each", r, s)
	}
}

// The entry is already stopping (a restart, its drain stalled) when the
// lease runs short and then is lost: residentLeaseShort stops the
// session, and the loss kills its tty unit.
func TestResidentLeaseLossKillsTheSessionOfAnAlreadyStoppingEntry(t *testing.T) {
	shrinkDrainBudget(t, 400*time.Millisecond)
	host := "shop.example.com"
	a, b, clk := runLeaseService(t, residentRoute(host))
	deadline := time.Now().Add(1200 * time.Millisecond)
	ownedRepUntil(b, func() time.Time { return deadline })
	startResident(t, a, host)
	ses, err := a.RunCmd(context.Background(), residentRoute(host), sessionSpec("ses_a"))
	if err != nil {
		t.Fatalf("RunCmd: %v", err)
	}
	stallDrain(t, b, b.lastProc())
	b.ttyUnit.setSettleErr(errors.New("processes remained"))
	if !a.Bounce(host) {
		t.Fatal("Bounce found no awake entry")
	}
	waitFor(t, "the session's stop at the short lease", func() bool { return b.ttyUnit.settleCount() > 0 })
	if !time.Now().Before(deadline) {
		t.Fatalf("the session's stop began %s after the safety deadline", time.Since(deadline))
	}
	waitFor(t, "the session's kill at the loss", func() bool { return len(b.killsOf(instancectl.RoleTTY)) > 0 })
	if k := b.killsOf(instancectl.RoleTTY)[0]; k.Before(deadline.Add(-50 * time.Millisecond)) {
		t.Fatalf("the kill came %s before the loss", deadline.Sub(k))
	}
	if n := len(b.killsOf(instancectl.RoleCmd)); n != 0 {
		t.Fatalf("a session's lease kill asked root to kill the cmd unit %d times", n)
	}
	if why, _ := ses.Interrupted(); why != StopLeaseLost {
		t.Fatalf("Interrupted() = %q, want %q", why, StopLeaseLost)
	}
	b.ttyUnit.setSettleErr(nil)
	finishStopOf(t, a, clk, host)
	ses.Release()
}

// A session's start in flight at the loss: the tty kill is asked at once,
// and again once the start returns a unit; the hold is then proven.
func TestResidentLeaseLossKillsASessionWhoseStartIsInFlight(t *testing.T) {
	host := "shop.example.com"
	a, b, clk := runLeaseService(t, residentRoute(host))
	rep := ownedRepUntil(b, func() time.Time { return time.Now().Add(time.Hour) })
	startResident(t, a, host)
	b.kmu.Lock()
	b.onKill = func(uint64) { b.lastProc().exit() }
	b.kmu.Unlock()
	gate, entered := make(chan struct{}), make(chan struct{})
	b.omu.Lock()
	b.ttyGate, b.ttyEntered = gate, entered
	b.omu.Unlock()
	var opened sync.Once
	open := func() { opened.Do(func() { close(gate) }) }
	t.Cleanup(open)
	var settled atomic.Int32
	type result struct {
		h   CmdHandle
		err error
	}
	ran := make(chan result, 1)
	go func() {
		h, err := a.RunCmd(context.Background(), residentRoute(host), sessionWithFiles("ses_a", &settled))
		ran <- result{h, err}
	}()
	<-entered
	rep.Load().lose(errors.New("renew: the lock was taken"))
	waitFor(t, "the tty kill at the loss", func() bool { return len(b.killsOf(instancectl.RoleTTY)) == 1 })
	time.Sleep(50 * time.Millisecond)
	if n := len(b.killsOf(instancectl.RoleTTY)); n != 1 {
		t.Fatalf("%d tty kills while the start is blocked, want one", n)
	}
	open()
	waitFor(t, "the tty kill again once the start returned its unit", func() bool { return len(b.killsOf(instancectl.RoleTTY)) == 2 })
	r := <-ran
	if r.err != nil {
		t.Fatalf("RunCmd: %v", r.err)
	}
	waitFor(t, "the session's hold to be proven", func() bool { return settled.Load() == 1 })
	if why, _ := r.h.Interrupted(); why != StopLeaseLost {
		t.Fatalf("Interrupted() = %q, want %q", why, StopLeaseLost)
	}
	if n := len(b.killsOf(instancectl.RoleCmd)); n != 0 {
		t.Fatalf("a session's lease kill asked root to kill the cmd unit %d times", n)
	}
	r.h.Release()
	finishStopOf(t, a, clk, host)
}

// The session's headroom: with less than oneShotStartLead left before the
// lease's safety deadline, a rootfs session is refused as a lost lease and
// no tty unit starts.
func TestRootfsSessionRefusedWithoutLeaseHeadroom(t *testing.T) {
	host := "shop.example.com"
	a, b, _ := runLeaseService(t, residentRoute(host))
	until := time.Now().Add(time.Hour)
	ownedRepUntil(b, func() time.Time { return until })
	startResident(t, a, host)
	a.leaseNow = func() time.Time { return until.Add(-oneShotStartLead()).Add(time.Millisecond) }
	_, err := a.RunCmd(context.Background(), residentRoute(host), sessionSpec("ses_a"))
	var se *CmdStoppedError
	if !errors.As(err, &se) || se.Reason != StopLeaseLost {
		t.Fatalf("RunCmd = %v, want CmdStoppedError{StopLeaseLost}", err)
	}
	if n := b.ttyStartCount(); n != 0 {
		t.Fatalf("%d tty starts without headroom, want none", n)
	}
	a.leaseNow = func() time.Time { return until.Add(-oneShotStartLead()).Add(-time.Second) }
	ses, err := a.RunCmd(context.Background(), residentRoute(host), sessionSpec("ses_b"))
	if err != nil {
		t.Fatalf("RunCmd with headroom: %v", err)
	}
	if err := ses.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	ses.Release()
}

// Astra R1 P1-1 for a session: a hibernating rootfs row woken by a
// session, with a run beside it, is under the lease watch. At the loss
// root kills the tty unit and the cmd unit, both at once, and no
// generation. The tick's fallback (no lease signal) reaches the session
// too. An unwatched entry refuses the session before any tty start.
func TestHibernatingRootfsLeaseLossKillsItsSession(t *testing.T) {
	t.Run("watched", func(t *testing.T) {
		host := "shop.example.com"
		a, b, clk := runLeaseService(t)
		rep := ownedRepUntil(b, func() time.Time { return time.Now().Add(time.Hour) })
		rt := rootfsGateRoute(host)
		ses, err := a.RunCmd(context.Background(), rt, sessionSpec("ses_a"))
		if err != nil {
			t.Fatalf("RunCmd session: %v", err)
		}
		run, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_a"})
		if err != nil {
			t.Fatalf("RunCmd run: %v", err)
		}
		a.mu.Lock()
		watched := a.entries[host] != nil && a.entries[host].ownerDone != nil
		a.mu.Unlock()
		if !watched {
			t.Fatal("the session's wake left the hibernating rootfs entry unwatched")
		}
		lostAt := time.Now()
		rep.Load().lose(errors.New("renew: the lock was taken"))
		waitFor(t, "both kills at the loss", func() bool {
			return len(b.killsOf(instancectl.RoleTTY)) > 0 && len(b.killsOf(instancectl.RoleCmd)) > 0
		})
		for _, role := range []instancectl.Role{instancectl.RoleTTY, instancectl.RoleCmd} {
			if d := b.killsOf(role)[0].Sub(lostAt); d > time.Second {
				t.Fatalf("the %s unit was killed %s after the loss", role, d)
			}
		}
		waitFor(t, "both holds interrupted", func() bool {
			r, _ := run.Interrupted()
			s, _ := ses.Interrupted()
			return r != "" && s != ""
		})
		time.Sleep(50 * time.Millisecond)
		if n := len(b.killTimes()); n != 0 {
			t.Fatalf("a hibernating row's generation was killed %d times at the loss", n)
		}
		for name, h := range map[string]CmdHandle{"run": run, "session": ses} {
			if why, _ := h.Interrupted(); why != StopLeaseLost {
				t.Fatalf("the %s's Interrupted() = %q, want %q", name, why, StopLeaseLost)
			}
			h.Release()
		}
		a.Bounce(host)
		finishStopOf(t, a, clk, host)
	})
	t.Run("tick fallback", func(t *testing.T) {
		host := "shop.example.com"
		a, b, clk := runLeaseService(t)
		rt := rootfsGateRoute(host)
		ses, err := a.RunCmd(context.Background(), rt, sessionSpec("ses_a"))
		if err != nil {
			t.Fatalf("RunCmd: %v", err)
		}
		b.lastRep().setErr(errors.New("lease renewal failed"))
		a.rootfsTick()
		waitFor(t, "the tick's tty kill", func() bool { return len(b.killsOf(instancectl.RoleTTY)) == 1 })
		a.rootfsTick()
		time.Sleep(50 * time.Millisecond)
		if n := len(b.killsOf(instancectl.RoleTTY)); n != 1 {
			t.Fatalf("%d tty kills over two ticks, want one (latched)", n)
		}
		if n := len(b.killTimes()); n != 0 {
			t.Fatalf("a hibernating row's generation was killed %d times", n)
		}
		waitFor(t, "the session's stop after the kill", func() bool { return b.ttyUnit.settleCount() > 0 })
		if why, _ := ses.Interrupted(); why != StopLeaseLost {
			t.Fatalf("Interrupted() = %q, want %q", why, StopLeaseLost)
		}
		ses.Release()
		a.Bounce(host)
		finishStopOf(t, a, clk, host)
	})
	t.Run("unwatched", func(t *testing.T) {
		host := "shop.example.com"
		a, b, clk := runLeaseService(t)
		ownedRepUntil(b, func() time.Time { return time.Now().Add(time.Hour) })
		rt := rootfsGateRoute(host)
		run, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_a"})
		if err != nil {
			t.Fatalf("RunCmd run: %v", err)
		}
		a.mu.Lock()
		e := a.entries[host]
		close(e.ownerDone)
		e.ownerDone = nil
		a.mu.Unlock()
		var settled atomic.Int32
		_, err = a.RunCmd(context.Background(), rt, sessionWithFiles("ses_a", &settled))
		var se *CmdStoppedError
		if !errors.As(err, &se) || se.Reason != StopLeaseLost {
			t.Fatalf("RunCmd = %v, want CmdStoppedError{StopLeaseLost}", err)
		}
		if n := b.ttyStartCount(); n != 0 || settled.Load() != 1 {
			t.Fatalf("tty starts %d, AfterSettled %d; want none and once", n, settled.Load())
		}
		if err := run.Stop(context.Background()); err != nil {
			t.Fatal(err)
		}
		run.Release()
		a.Bounce(host)
		finishStopOf(t, a, clk, host)
	})
}

// Each lease stop is joined to its own role's unit (Task 7a's join, per
// role): while one for the tty unit is outstanding no session starts, and
// a run and a release command (the cmd unit) are admitted; while one for
// the cmd unit is outstanding no run and no release start, and a session
// is admitted. The entry's stop waits for either.
func TestAnOutstandingLeaseStopKeepsOnlyItsRolesUnitFree(t *testing.T) {
	for _, role := range []instancectl.Role{instancectl.RoleCmd, instancectl.RoleTTY} {
		t.Run(string(role), func(t *testing.T) {
			host := "shop.example.com"
			a, _, _ := runLeaseService(t)
			rt := rootfsGateRoute(host)
			first, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_a"})
			if err != nil {
				t.Fatalf("RunCmd: %v", err)
			}
			if err := first.Stop(context.Background()); err != nil {
				t.Fatal(err)
			}
			first.Release()
			a.mu.Lock()
			e := a.entries[host]
			e.addLeaseStop(role, 1)
			admit := a.releaseAdmitLocked(e)
			a.mu.Unlock()
			returned := false
			t.Cleanup(func() {
				if !returned {
					a.mu.Lock()
					e.addLeaseStop(role, -1)
					a.mu.Unlock()
				}
			})
			run, runErr := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_b"})
			ses, sesErr := a.RunCmd(context.Background(), rt, sessionSpec("ses_a"))
			if role == instancectl.RoleCmd {
				if !errors.Is(admit, errSwapBusy) || !errors.Is(runErr, ErrCmdBusy) || sesErr != nil {
					t.Fatalf("a cmd lease stop outstanding: release %v, run %v, session %v; want busy, ErrCmdBusy, admitted", admit, runErr, sesErr)
				}
			} else {
				if admit != nil || runErr != nil || !errors.Is(sesErr, ErrTTYBusy) {
					t.Fatalf("a tty lease stop outstanding: release %v, run %v, session %v; want admitted, admitted, ErrTTYBusy", admit, runErr, sesErr)
				}
			}
			for _, h := range []CmdHandle{run, ses} {
				if h != nil {
					if err := h.Stop(context.Background()); err != nil {
						t.Fatal(err)
					}
					h.Release()
				}
			}
			a.mu.Lock()
			e.addLeaseStop(role, -1)
			returned = true
			a.mu.Unlock()
		})
	}
}

// Task 7a's join for the tty unit: a session's lease kill, held on its way
// to root, is counted under the tty role only (the run's, beside it,
// returns and leaves the cmd role's count at zero), so it keeps the tty
// unit from a new session and not the cmd unit from a run
// (TestAnOutstandingLeaseStopKeepsOnlyItsRolesUnitFree), and the entry's
// stop keeps the lease while it is out. Once the kill returns the stop
// finishes, after it.
func TestASessionLeaseKillHoldsOnlyTheTTYUnit(t *testing.T) {
	host := "shop.example.com"
	a, b, clk := runLeaseService(t)
	rep := ownedRepUntil(b, func() time.Time { return time.Now().Add(time.Hour) })
	rt := rootfsGateRoute(host)
	ses, err := a.RunCmd(context.Background(), rt, sessionSpec("ses_a"))
	if err != nil {
		t.Fatalf("RunCmd session: %v", err)
	}
	run, err := a.RunCmd(context.Background(), rt, CmdSpec{RunID: "run_a"})
	if err != nil {
		t.Fatalf("RunCmd run: %v", err)
	}
	repA := rep.Load()
	held, letGo := make(chan struct{}), make(chan struct{})
	var once, released sync.Once
	release := func() { released.Do(func() { close(letGo) }) }
	t.Cleanup(release)
	b.omu.Lock()
	b.onOneShotOf = func(role instancectl.Role) {
		if role == instancectl.RoleTTY {
			once.Do(func() { close(held) })
			<-letGo
		}
	}
	b.omu.Unlock()
	repA.lose(errors.New("renew: the lock was taken"))
	select {
	case <-held:
	case <-time.After(5 * time.Second):
		t.Fatal("no tty kill was issued at the loss")
	}
	a.mu.Lock()
	e := a.entries[host]
	a.mu.Unlock()
	waitFor(t, "the run's lease stop to return", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return e.leaseStops[instancectl.RoleCmd] == 0
	})
	a.mu.Lock()
	ttyStops := e.leaseStops[instancectl.RoleTTY]
	a.mu.Unlock()
	if ttyStops != 1 {
		t.Fatalf("the entry counts %d tty lease stops while the session's kill is on its way, want 1", ttyStops)
	}
	for _, h := range []CmdHandle{ses, run} {
		if err := h.Stop(context.Background()); err != nil {
			t.Fatal(err)
		}
		h.Release()
	}
	a.mu.Lock()
	ttyBusy, cmdBusy := holdBusyLocked(e, instancectl.RoleTTY), holdBusyLocked(e, instancectl.RoleCmd)
	a.mu.Unlock()
	if !ttyBusy || cmdBusy {
		t.Fatalf("with only the tty kill out: tty unit busy %v, cmd unit busy %v; want true, false", ttyBusy, cmdBusy)
	}
	a.Bounce(host)
	for i := 0; i < 10; i++ {
		clk.advance(time.Minute)
		a.sweepOnce()
		time.Sleep(20 * time.Millisecond)
	}
	if repA.isClosed() || !a.hasEntry(host) {
		t.Fatalf("the lease was given back (%v) or the entry let go while the tty kill was on its way", repA.isClosed())
	}
	release()
	finishStopOf(t, a, clk, host)
	ev := b.events()
	if k, c := lastIndexOf(ev, "killoneshot:tty"), indexWithPrefix(ev, "close"); k < 0 || c < k {
		t.Fatalf("events %v: the lease was given back before the tty kill returned", ev)
	}
}

// A run that kept its build through a switch (#2090) is still the lease's:
// with the entry already on a newer generation, the loss kills the run's
// unit and the run reads as interrupted by the lost lease (C7).
func TestResidentLeaseLossKillsARunOnAnOlderGeneration(t *testing.T) {
	host := "shop.example.com"
	a, b, _ := runLeaseService(t, residentRoute(host))
	rep := ownedRepUntil(b, func() time.Time { return time.Now().Add(time.Hour) })
	startResident(t, a, host)
	run, err := a.RunCmd(context.Background(), residentRoute(host), CmdSpec{RunID: "run_a"})
	if err != nil {
		t.Fatalf("RunCmd: %v", err)
	}
	// What a switch leaves: the entry serves a newer generation, and the
	// run's hold still names the one it was admitted against.
	a.mu.Lock()
	e := a.entries[host]
	old := e.gen.N
	e.gen.N++
	a.mu.Unlock()
	if g := a.runGenOf(run); g.N != old {
		t.Fatalf("the run's generation is %d, want %d", g.N, old)
	}
	rep.Load().lose(errors.New("renew: the lock was taken"))
	waitFor(t, "the run's kill at the loss", func() bool { return len(b.oneShotKills()) > 0 })
	waitFor(t, "the run interrupted", func() bool {
		why, _ := run.Interrupted()
		return why == StopLeaseLost
	})
	run.Release()
}
