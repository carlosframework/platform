package activator

import (
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/lease"
)

// knobJoinBound is how long a test's end waits for the production goroutines
// it started. Like waitBackground's bound, it is only reached by a leak.
const knobJoinBound = 10 * time.Second

// knobRestores holds each running test's restores until the test ends.
var knobRestores = struct {
	sync.Mutex
	// byTest holds a test's restores, by test name, from its first setKnob.
	byTest map[string][]func()
	// abandoned names goroutines a test already reported as never ending,
	// so that one leak fails one test and not every test after it.
	abandoned map[string]bool
	// services are the Services built since a test last restored a setting.
	services []*trackedService
	// goroutines are the goroutines goTracked started that have not
	// finished. Each removes itself, under this lock, as its last act.
	goroutines map[*testGoroutine]bool
}{byTest: map[string][]func(){}, abandoned: map[string]bool{}, goroutines: map[*testGoroutine]bool{}}

// testGoroutine is a goroutine a test started with goTracked.
type testGoroutine struct {
	// site is the file and line of the goTracked call.
	site string
	// abandoned is set once a test's end reported it as never finishing.
	// Under knobRestores.
	abandoned bool
}

// goTracked runs f on a goroutine of its own, which every test's settings
// restore waits for. A test that starts a goroutine uses it instead of a go
// statement (TestKnobTestsStartNoUntrackedGoroutine enforces this).
//
// A goroutine a test starts can run production code that reads a setting,
// as TestTakeBoundOnAFirstWake's waiters run beginRequest and its wait
// bound. Seeing it gone from the stacks shows that it ended, not that its
// reads came before the restore: only a synchronisation shows that to the
// race detector. The goroutine's last act is to leave knobRestores.goroutines
// under knobRestores' lock, and the join reads that set under the same lock,
// so everything the goroutine did happens before the restores that follow.
//
// The join runs where setKnob's restores run, after the cleanups registered
// after the test's first setKnob. A goroutine that only ends when a cleanup
// releases it needs that cleanup registered after the first setKnob.
func goTracked(f func()) {
	g := trackGoroutine()
	go func() {
		defer g.finish()
		f()
	}()
}

// afterTracked runs f after d on a goroutine of its own, as time.AfterFunc
// does, and the join waits for it as for goTracked: from the call, so a
// timer still pending at the test's end is waited for too.
func afterTracked(d time.Duration, f func()) {
	g := trackGoroutine()
	time.AfterFunc(d, func() {
		defer g.finish()
		f()
	})
}

// trackGoroutine records a goroutine its caller's caller is starting.
func trackGoroutine() *testGoroutine {
	_, file, line, _ := runtime.Caller(2)
	g := &testGoroutine{site: fmt.Sprintf("%s:%d", filepath.Base(file), line)}
	knobRestores.Lock()
	knobRestores.goroutines[g] = true
	knobRestores.Unlock()
	return g
}

// finish is a tracked goroutine's last act: it leaves the set under
// knobRestores' lock.
func (g *testGoroutine) finish() {
	knobRestores.Lock()
	delete(knobRestores.goroutines, g)
	knobRestores.Unlock()
}

// runningTestGoroutines returns the goTracked goroutines still running,
// apart from abandoned ones. Taking knobRestores' lock orders everything
// each goroutine that has left the set did before the caller's next step.
func runningTestGoroutines() []*testGoroutine {
	knobRestores.Lock()
	defer knobRestores.Unlock()
	var running []*testGoroutine
	for g := range knobRestores.goroutines {
		if !g.abandoned {
			running = append(running, g)
		}
	}
	return running
}

// trackedService is a Service built by newTrackedService.
type trackedService struct {
	a *Service
	// builtBy is the name of the test that built it.
	builtBy string
	// afterKnob is whether builtBy had already changed a setting.
	afterKnob bool
	// ended is set as builtBy ends. Under knobRestores.
	ended bool
	// stopWatches closes a.leaseWatchStop once.
	stopWatches sync.Once
}

// newTrackedService is New for tests. setKnob refuses a subtest while a
// Service it does not own runs, and the join at a test's end ends every
// tracked Service's lease watches and synchronises with it.
func newTrackedService(t testing.TB, cfg Config, backend Backend, due DueStore) *Service {
	t.Helper()
	a := New(cfg, backend, due)
	a.leaseWatchStop = make(chan struct{})
	knobRestores.Lock()
	defer knobRestores.Unlock()
	s := &trackedService{a: a, builtBy: t.Name(), afterKnob: knobRestores.byTest[t.Name()] != nil}
	knobRestores.services = append(knobRestores.services, s)
	t.Cleanup(func() {
		// A test that changed a setting joins production's goroutines
		// at its end (runKnobRestores), its first-wake observations
		// among them. One that did not joins nothing, so an observation
		// it leaves running is met by whichever later test's join comes
		// first.
		knobRestores.Lock()
		joins := knobRestores.byTest[t.Name()] != nil
		knobRestores.Unlock()
		if !joins {
			if host := firstWatchStillRunning(a); host != "" {
				t.Errorf("%s's first-wake observation (watchFirstWake) was still running %s after the test ended, "+
					"and this test changed no setting, so nothing joins it. It runs for firstWakeSettle after the "+
					"wake becomes healthy, outlives the test, and a later test's setKnob join then waits on it. "+
					"Shrink it (shrinkFirstWake) and wait for its GenSettled, or stop the instance, before the test ends.",
					host, firstWatchEndBound)
			}
		}
		knobRestores.Lock()
		s.ended = true
		knobRestores.Unlock()
	})
	return a
}

// firstWatchEndBound is how long a test's end waits for its Services'
// first-wake observations to close. One that has reached its verdict
// closes within moments; a real firstWakeSettle (10 s) does not.
const firstWatchEndBound = 2 * time.Second

// firstWatchStillRunning returns the host of an entry of a whose first-wake
// observation is still armed firstWatchEndBound from now, or "".
func firstWatchStillRunning(a *Service) string {
	deadline := time.After(firstWatchEndBound)
	for {
		if !lockService(a, deadline) {
			return "a Service" // a.mu held past the bound; the knob join reports what holds it
		}
		host := ""
		for h, e := range a.entries {
			if e.firstWatch != nil {
				host = h
				break
			}
		}
		a.mu.Unlock()
		if host == "" {
			return ""
		}
		select {
		case <-deadline:
			return host
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// setKnob sets the package-level setting *p to v for the rest of t, and puts
// it back when t ends, once the goroutines t started, its own (goTracked)
// and production's, have finished. A wake outlives the request that began it, so restoring a timing
// setting in a plain t.Cleanup writes it while that wake may still read it: a
// data race under -race, though production never changes these settings
// (#1249).
//
// The rule: a subtest changes a setting only while no Service it does not own
// is running. It owns the Services it built after its first setKnob. Its
// parent's Services, and any it built before, may still be running when it
// restores the setting, and nothing its end joins would stop them reading
// the setting then. setKnob checks the rule before it writes and fails the
// test if it is broken: change the setting in the parent instead, before the
// parent builds anything.
//
// Every restore of a test runs together, last first, at the point of the
// test's first setKnob. Cleanups registered after that point run before the
// join, so a rig's cleanup can release a wake the join then waits for. Set a
// setting before building the rig whose cleanup ends the wake.
func setKnob[T any](t testing.TB, p *T, v T) {
	t.Helper()
	knobRestores.Lock()
	if s := unownedServiceLocked(t); s != nil {
		knobRestores.Unlock()
		t.Fatalf("setKnob: a subtest may not change a package setting while a Service it does not own is running "+
			"(one built by %s before this subtest's first setKnob): that Service could read the setting as it is "+
			"written or restored (#1249). Change the setting in the parent test, before it builds anything.", s.builtBy)
	}
	name := t.Name()
	if _, ok := knobRestores.byTest[name]; !ok {
		t.Cleanup(func() { runKnobRestores(t) })
	}
	old := *p
	knobRestores.byTest[name] = append(knobRestores.byTest[name], func() { *p = old })
	knobRestores.Unlock()
	*p = v
}

// unownedServiceLocked returns a running Service that subtest t does not own,
// or nil. A top-level test is not checked: its restores join every tracked
// Service. The caller holds knobRestores.
func unownedServiceLocked(t testing.TB) *trackedService {
	if !strings.Contains(t.Name(), "/") {
		return nil
	}
	for _, s := range knobRestores.services {
		if !s.ended && (s.builtBy != t.Name() || !s.afterKnob) {
			return s
		}
	}
	return nil
}

// runKnobRestores runs t's restores once nothing can still read a setting.
// The rule it keeps: every goroutine that may read a setting has finished,
// and something orders its reads before the restore, a synchronisation the
// race detector sees and not just its absence from the stacks. Each kind of
// goroutine has its own ordering:
//
//   - a goroutine a test started: goTracked's exit under knobRestores' lock,
//     which joinGoroutines reads under the same lock;
//   - a lease watch, and the kills a loss starts: Service.leaseWork, which
//     endLeaseWatches waits on;
//   - a wake: its Service.background decrement, its last act;
//   - any other goroutine production starts: a last critical section under
//     its Service's a.mu after its last read of a setting.
//
// syncWithServices loads the counter and takes a.mu. The last two hold only
// for goroutines production starts. A test's goroutine that calls into
// production, as beginRequest, has no such last act: its last read of a
// setting can follow its last a.mu section (awaitWake's wait bound does), so
// it must be started with goTracked.
func runKnobRestores(t testing.TB) {
	t.Helper()
	joinGoroutines(t)
	endLeaseWatches(t)
	// A watch that was handling a loss may have begun a stop.
	joinGoroutines(t)
	syncWithServices(t)
	knobRestores.Lock()
	restores := knobRestores.byTest[t.Name()]
	delete(knobRestores.byTest, t.Name())
	knobRestores.services = slices.DeleteFunc(knobRestores.services, func(s *trackedService) bool { return s.ended })
	knobRestores.Unlock()
	for i := len(restores) - 1; i >= 0; i-- {
		restores[i]()
	}
}

// joinGoroutines waits until every goroutine a test started with goTracked
// has finished, and no goroutine is running this package's production code,
// apart from the idle ones idleGoroutineRoots names. It waits for both
// together, since either may be waiting for the other. It polls the stacks
// because production has no signal for "every goroutine has ended", and the
// goroutines that matter are not all counted in Service.background: the
// first-wake watch (watchFirstWake) is one that is not.
func joinGoroutines(t testing.TB) {
	t.Helper()
	live, tracked := productionGoroutines(), runningTestGoroutines()
	if len(live) == 0 && len(tracked) == 0 {
		return
	}
	deadline := time.After(knobJoinBound)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for len(live) > 0 || len(tracked) > 0 {
		select {
		case <-tick.C:
			live, tracked = productionGoroutines(), runningTestGoroutines()
		case <-deadline:
			var sites []string
			knobRestores.Lock()
			for _, g := range live {
				knobRestores.abandoned[goroutineHeader(g)] = true
			}
			for _, g := range tracked {
				g.abandoned = true
				sites = append(sites, g.site)
			}
			knobRestores.Unlock()
			if len(tracked) > 0 {
				t.Errorf("%d goroutines a test started (goTracked) still running %s after the test ended, started at: %s",
					len(tracked), knobJoinBound, strings.Join(sites, ", "))
			}
			if len(live) > 0 {
				t.Errorf("%d production goroutines still running %s after the test ended:\n%s",
					len(live), knobJoinBound, strings.Join(live, "\n\n"))
			}
			return
		}
	}
}

// trackedServices returns the Services built since a test last restored a
// setting. Under setKnob's rule, any of them still running as a test
// restores is that test's own.
func trackedServices() []*trackedService {
	knobRestores.Lock()
	defer knobRestores.Unlock()
	return slices.Clone(knobRestores.services)
}

// lockService takes a.mu, giving up when deadline fires.
func lockService(a *Service, deadline <-chan time.Time) bool {
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for !a.mu.TryLock() {
		select {
		case <-tick.C:
		case <-deadline:
			return false
		}
	}
	return true
}

// endLeaseWatches ends the lease watches of the tracked Services and waits
// for them. A parked watch reads no setting, but a lease that runs out later
// would wake it, and the loss it then handles does. It closes each Service's
// leaseWatchStop, which every watch of that Service selects on, so it reaches
// a watch whose entry has left a.entries without closing ownerDone (a test's
// cleanup that drops the entry does that). Waiting on Service.leaseWork also
// orders the reads of the kills a loss started before the restores.
func endLeaseWatches(t testing.TB) {
	t.Helper()
	deadline := time.After(knobJoinBound)
	for _, s := range trackedServices() {
		s.stopWatches.Do(func() { close(s.a.leaseWatchStop) })
		ended := make(chan struct{})
		go func() {
			s.a.leaseWork.Wait()
			close(ended)
		}()
		select {
		case <-ended:
		case <-deadline:
			t.Errorf("a Service's lease watch was still running %s after the test ended", knobJoinBound)
			return
		}
	}
}

// syncWithServices orders what the finished production goroutines did before
// the restores that follow. Seeing a goroutine gone from the stacks shows that
// it ended, but the race detector only believes a synchronisation: without one
// it still reports the goroutine's last read against the restore. A wake's
// last act is its Service.background decrement, and the other goroutines
// production starts finish their reads of settings before a last critical
// section under a.mu, so loading the one and taking the other is that
// synchronisation for them. It is not one for a goroutine a test started:
// production code run on it need not end under a.mu, and goTracked orders
// those instead (see runKnobRestores).
func syncWithServices(t testing.TB) {
	t.Helper()
	deadline := time.After(knobJoinBound)
	for _, s := range trackedServices() {
		s.a.background.Load()
		if !lockService(s.a, deadline) {
			t.Errorf("a Service's lock was still held %s after the test ended", knobJoinBound)
			return
		}
		s.a.mu.Unlock()
	}
}

// idleGoroutineRoots are goroutines that outlive their tests by design and
// read no knob a test restores: each is parked on a listener, a unit or a
// lease until its owner goes, and takes its timings from fields or arguments.
// The agent's journal writer (logJournal.run) is parked on its queue for the
// life of the process.
var idleGoroutineRoots = []string{
	"activator.(*logListener).accept(",
	"activator.(*logListener).tee(",
	"activator.(*logJournal).run(",
	"activator.(*ExecBackend).observe(",
	"activator.(*ExecBackend).retryStrictCleanup(",
	"activator.(*unitProc).Stop.func1(",
	"activator.(*Service).superviseRelease(",
}

// productionGoroutines returns the stacks of the other goroutines that are
// running this package's production code and are worth waiting for.
func productionGoroutines() []string {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	knobRestores.Lock()
	defer knobRestores.Unlock()
	var live []string
	// The first stack is this goroutine's own.
	for _, g := range strings.Split(string(buf), "\n\n")[1:] {
		if runsProductionCode(g) && !isIdleGoroutine(g) && !knobRestores.abandoned[goroutineHeader(g)] {
			live = append(live, g)
		}
	}
	return live
}

// goroutineHeader is a stack's goroutine number, without the state that
// changes as it runs ("goroutine 12 [select]:" gives "goroutine 12").
func goroutineHeader(g string) string {
	header, _, _ := strings.Cut(g, " [")
	return header
}

// stackFrames returns a stack's frames as function and file lines, without
// its header or the "created by" lines that name the goroutine's parent.
func stackFrames(g string) []string {
	lines := strings.Split(g, "\n")[1:]
	for i, line := range lines {
		if strings.HasPrefix(line, "created by ") {
			return lines[:i]
		}
	}
	return lines
}

func runsProductionCode(g string) bool {
	for _, line := range stackFrames(g) {
		if !strings.HasPrefix(line, "\t") {
			continue
		}
		file, _, _ := strings.Cut(strings.TrimSpace(line), ":")
		if strings.Contains(file, "internal/activator/") && !strings.HasSuffix(file, "_test.go") {
			return true
		}
	}
	return false
}

// parkedLeaseWatch reports whether g, a lease watch, is waiting for its lease.
// One handling a short or lost lease is working, and is waited for.
func parkedLeaseWatch(g string) bool {
	return strings.Contains(g, " [select") &&
		!strings.Contains(g, "residentLeaseLost(") && !strings.Contains(g, "residentLeaseShort(")
}

// isIdleGoroutine reports whether g's outermost function is an idle root, or
// g is a parked lease watch, which endLeaseWatches ends.
func isIdleGoroutine(g string) bool {
	root := ""
	for _, line := range stackFrames(g) {
		if line != "" && !strings.HasPrefix(line, "\t") {
			root = line
		}
	}
	if strings.Contains(root, "activator.(*Service).watchResidentLease(") {
		return parkedLeaseWatch(g)
	}
	for _, idle := range idleGoroutineRoots {
		if strings.Contains(root, idle) {
			return true
		}
	}
	return false
}

// leaseWatchIsLive reports whether the join is waiting for a lease watch.
func leaseWatchIsLive() bool {
	for _, g := range productionGoroutines() {
		if strings.Contains(g, "activator.(*Service).watchResidentLease(") {
			return true
		}
	}
	return false
}

// A lease watch handling a loss launches kills that read restored settings,
// so the join waits for it. Once parked again it is only ended, not awaited.
func TestKnobJoinWaitsForALeaseWatchHandlingALoss(t *testing.T) {
	host := "shop.example.com"
	a, kb, _, _ := residentKillService(t, residentRoute(host))
	var rep *ownedRep
	kb.mu.Lock()
	kb.repWrap = func(r *fakeRep) Rep { rep = newOwnedRep(r, time.Now().Add(time.Hour)); return rep }
	kb.mu.Unlock()
	startResident(t, a, host)
	proc := kb.lastProc()
	waitFor(t, "the watch to park", func() bool { return !leaseWatchIsLive() })

	killing, release := make(chan struct{}), make(chan struct{})
	var once, killedOnce sync.Once
	finish := func() { once.Do(func() { close(release) }) }
	t.Cleanup(finish)
	kb.kmu.Lock()
	kb.onKill = func(uint64) { // the loss and the stop's proof both kill
		killedOnce.Do(func() { close(killing) })
		<-release
		proc.exit()
	}
	kb.kmu.Unlock()
	rep.lose(lease.ErrLost)
	select {
	case <-killing:
	case <-time.After(5 * time.Second):
		t.Fatal("the lost lease never reached its kill")
	}
	if !leaseWatchIsLive() {
		t.Fatal("the join would not wait for a lease watch handling a loss")
	}
	finish()
	waitFor(t, "the stop to finish", func() bool { return !a.hasEntry(host) })
}

// endLeaseWatches ends a parked watch, so that a lease running out after the
// test cannot wake it while settings are being restored.
func TestEndLeaseWatchesEndsAParkedWatch(t *testing.T) {
	host := "shop.example.com"
	a, kb, _, _ := residentKillService(t, residentRoute(host))
	kb.mu.Lock()
	kb.repWrap = func(r *fakeRep) Rep { return newOwnedRep(r, time.Now().Add(time.Hour)) }
	kb.mu.Unlock()
	startResident(t, a, host)
	waitFor(t, "the watch to park", func() bool { return !leaseWatchIsLive() })
	kb.lastProc().exit()

	endLeaseWatches(t)
	requireNoLeaseWatch(t)
}

// endLeaseWatches ends a watch whose entry left a.entries without closing
// ownerDone, as TestSwapReleaseRefusedByRootAbandons's cleanup drops its
// hand-installed entry. Reaching watches only through a.entries left that
// one running, and the test's end waited for it until its bound.
func TestEndLeaseWatchesEndsAWatchWhoseEntryWasDropped(t *testing.T) {
	host := "shop.example.com"
	a, kb, _, _ := residentKillService(t, residentRoute(host))
	kb.mu.Lock()
	kb.repWrap = func(r *fakeRep) Rep { return newOwnedRep(r, time.Now().Add(time.Hour)) }
	kb.mu.Unlock()
	startResident(t, a, host)
	waitFor(t, "the watch to park", func() bool { return !leaseWatchIsLive() })
	kb.lastProc().exit()
	a.mu.Lock()
	delete(a.entries, host)
	a.mu.Unlock()

	endLeaseWatches(t)
	requireNoLeaseWatch(t)
}

// requireNoLeaseWatch fails t if endLeaseWatches failed or a lease watch is
// still running.
func requireNoLeaseWatch(t *testing.T) {
	t.Helper()
	if t.Failed() {
		t.Fatal("the lease watch did not end")
	}
	stacks := make([]byte, 1<<20)
	if s := string(stacks[:runtime.Stack(stacks, true)]); strings.Contains(s, "activator.(*Service).watchResidentLease(") {
		t.Fatalf("a lease watch is still running:\n%s", s)
	}
}

// knobProbe is a setting for TestSetKnobRefusesASubtestWhileAServiceItDoesNotOwnRuns.
// No production code reads it.
var knobProbe int

// refusingTB is a test's testing.TB whose Fatalf records the message and
// ends only the goroutine it runs on, so a refusal does not fail the test.
type refusingTB struct {
	testing.TB
	refusal string
}

func (r *refusingTB) Fatalf(format string, args ...any) {
	r.refusal = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// trySetKnob calls setKnob(t, &knobProbe, v) on a goroutine of its own and
// returns the refusal, or "" if setKnob made the change.
func trySetKnob(t testing.TB, v int) string {
	r := &refusingTB{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		setKnob(r, &knobProbe, v)
	}()
	<-done
	return r.refusal
}

// setKnob refuses a subtest while a Service it does not own is running: its
// parent's, or one the subtest built before its first setKnob. It refuses
// before it writes. A Service the subtest built after its first setKnob is
// its own and does not stop a later one.
func TestSetKnobRefusesASubtestWhileAServiceItDoesNotOwnRuns(t *testing.T) {
	refused := func(t *testing.T, refusal, builtBy string) {
		t.Helper()
		if !strings.Contains(refusal, "a subtest may not change a package setting while a Service it does not own is running") ||
			!strings.Contains(refusal, "built by "+builtBy+" before") {
			t.Fatalf("setKnob's refusal = %q, want the rule, naming %s", refusal, builtBy)
		}
		if knobProbe != 0 {
			t.Fatalf("knobProbe = %d after a refusal: setKnob wrote before it checked", knobProbe)
		}
	}
	t.Run("its own Service, built after its first setKnob", func(t *testing.T) {
		setKnob(t, &knobProbe, 1)
		newTrackedService(t, Config{}, &fakeBackend{}, nil)
		if r := trySetKnob(t, 2); r != "" || knobProbe != 2 {
			t.Fatalf("setKnob after the subtest's own Service: refusal %q, knobProbe %d; want none and 2", r, knobProbe)
		}
	})
	if knobProbe != 0 {
		t.Fatalf("knobProbe = %d after the subtest ended, want it restored to 0", knobProbe)
	}
	t.Run("a Service it built first", func(t *testing.T) {
		newTrackedService(t, Config{}, &fakeBackend{}, nil)
		refused(t, trySetKnob(t, 3), t.Name())
	})
	newTrackedService(t, Config{}, &fakeBackend{}, nil)
	t.Run("its parent's Service", func(t *testing.T) {
		refused(t, trySetKnob(t, 4), "TestSetKnobRefusesASubtestWhileAServiceItDoesNotOwnRuns")
	})
}
