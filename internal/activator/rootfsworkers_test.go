package activator

// Rootfs apps Plan 3, Group W, Task W1b: the Service half of a rootfs
// instance's workers. The Service tests drive the real wake, tick, stop,
// sweep and Shutdown over fakeWorkerBackend (fakeBackend with the worker
// verbs, and the generation kill), on a fake clock; the production-wired
// witnesses drive the real ExecBackend over fakeControl. Not parallel:
// several capture the standard logger or move package vars.

import (
	"context"
	"errors"
	"fmt"
	"os"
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
	"github.com/carlosframework/platform/internal/rolloutwords"
)

// fakeWorkerProc is a worker's handle: alive until it exits, is stopped,
// or root proves its unit gone. Its exit record is what exit set.
type fakeWorkerProc struct {
	mu    sync.Mutex
	name  string
	dead  bool
	rec   instancectl.ExitRecord
	recOK bool
	stops int
	// lingers: its observer has not returned, so neither a stop nor a
	// proof of its unit ends it (a stray's handle, W1.17).
	lingers bool
	// listening: it has ended, but its listeners are not closed yet (a
	// unit handle whose stop timed out closes them only after its observer
	// returns), so it is not Released.
	listening bool
}

// Released is workerReleased's answer: ended, its listeners closed.
func (p *fakeWorkerProc) Released() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.dead && !p.listening
}

func (p *fakeWorkerProc) Stop(context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stops++
	if p.lingers {
		return ErrStillRunning
	}
	p.dead = true
	return nil
}

// end ends a lingering handle: its observer has returned.
func (p *fakeWorkerProc) end() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lingers, p.dead = false, true
}

func (p *fakeWorkerProc) Exited() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.dead
}

func (p *fakeWorkerProc) WorkerExit() (instancectl.ExitRecord, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.dead {
		return instancectl.ExitRecord{}, false
	}
	return p.rec, p.recOK
}

// exit ends the worker on its own with a record of code and status (no
// record when code is "").
func (p *fakeWorkerProc) exit(code, status string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dead = true
	p.rec = instancectl.ExitRecord{Invocation: "inv", Code: code, Status: status}
	p.recOK = code != ""
}

// fakeWorkerBackend is fakeBackend with the generation kill and the worker
// verbs (RootfsWorkerBackend) and their file removal. Starts that pass
// their exec gate are logged "start <name> gen<N>", proofs "gone <name>",
// removals "files <name>", into fakeBackend's order log.
type fakeWorkerBackend struct {
	*killBackend
	wmu    sync.Mutex
	wprocs []*fakeWorkerProc
	// prepare, when set, runs at the start of LaunchRootfsWorker, before the
	// exec gate: the worker's preparation.
	prepare func(name string, g Gen)
	// block, when set, holds a start that passed its gate (root is running
	// it) until it closes; entered gets one value per held start.
	block   chan struct{}
	entered chan string
	// goneErr, when set, is RootfsWorkerGone's answer for a name (nil is
	// the proof).
	goneErr func(name string) error
	// uncertain, when set, makes the next start that passed its gate
	// return its handle with an error (a start that may have run), the
	// handle lingering; it is cleared by that start.
	uncertain bool
	// launches counts LaunchRootfsWorker calls per name: each is a
	// preparation (prepareWorker binds the worker's log socket), gate or no.
	launches map[string]int
	// hang, when set, makes the next start that passed its gate wait for
	// root's answer until its context ends (a start response that never
	// comes in time), then return its handle with the context's error;
	// it is cleared by that start. Its return is logged "returned <name>".
	hang bool
	// failStarts makes that many next starts that passed their gate return
	// their handle with an error (a 502: the start may have run).
	failStarts int
	// goneDelay is how long each RootfsWorkerGone takes (the worker's
	// drain); a proof that succeeds is logged "proven <name>" when it
	// returns, at provenAt.
	goneDelay time.Duration
	provenAt  map[string][]time.Time
	// clock, when set, stamps "start", "gone" and "proven" events into at
	// (the rig's lease clock).
	clock func() time.Time
	at    map[string][]time.Time
}

// stamp records ev into the order log and, with a clock, its time.
func (b *fakeWorkerBackend) stamp(ev string) {
	b.record(ev)
	b.wmu.Lock()
	defer b.wmu.Unlock()
	if b.clock == nil {
		return
	}
	if b.at == nil {
		b.at = map[string][]time.Time{}
	}
	b.at[ev] = append(b.at[ev], b.clock())
}

// stampsOf is every time ev was stamped.
func (b *fakeWorkerBackend) stampsOf(ev string) []time.Time {
	b.wmu.Lock()
	defer b.wmu.Unlock()
	return slices.Clone(b.at[ev])
}

func (b *fakeWorkerBackend) LaunchRootfsWorker(ctx context.Context, _ registry.Route, name string, g Gen, _ Proc) (Proc, error) {
	b.wmu.Lock()
	prep := b.prepare
	if b.launches == nil {
		b.launches = map[string]int{}
	}
	b.launches[name]++
	b.wmu.Unlock()
	if prep != nil {
		prep(name, g)
	}
	if err := runExecGate(ctx); err != nil {
		return nil, err
	}
	b.stamp(fmt.Sprintf("start %s gen%d", name, g.N))
	b.wmu.Lock()
	block, entered := b.block, b.entered
	b.wmu.Unlock()
	if block != nil {
		if entered != nil {
			entered <- name
		}
		<-block
		b.record("returned " + name)
	}
	p := &fakeWorkerProc{name: name}
	b.wmu.Lock()
	b.wprocs = append(b.wprocs, p)
	uncertain, hang, fail := b.uncertain, b.hang, b.failStarts > 0
	b.uncertain, b.hang = false, false
	if fail {
		b.failStarts--
	}
	b.wmu.Unlock()
	if uncertain {
		p.lingers = true
		return p, errors.New("instance control: 502 Bad Gateway")
	}
	if hang {
		<-ctx.Done()
		b.record("returned " + name)
		return p, fmt.Errorf("instance control: start %s: %w", name, ctx.Err())
	}
	if fail {
		return p, errors.New("instance control: 502 Bad Gateway")
	}
	return p, nil
}

func (b *fakeWorkerBackend) launchCount(name string) int {
	b.wmu.Lock()
	defer b.wmu.Unlock()
	return b.launches[name]
}

func (b *fakeWorkerBackend) RootfsWorkerGone(_ context.Context, _ registry.Route, name string) error {
	b.stamp("gone " + name)
	b.wmu.Lock()
	f, delay := b.goneErr, b.goneDelay
	b.wmu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	if f != nil {
		if err := f(name); err != nil {
			return err
		}
	}
	b.stamp("proven " + name)
	b.wmu.Lock()
	defer b.wmu.Unlock()
	if b.provenAt == nil {
		b.provenAt = map[string][]time.Time{}
	}
	b.provenAt[name] = append(b.provenAt[name], time.Now())
	for _, p := range b.wprocs {
		if p.name == name {
			p.mu.Lock()
			if !p.lingers {
				p.dead = true
			}
			p.mu.Unlock()
		}
	}
	return nil
}

func (b *fakeWorkerBackend) removeRootfsWorkerFiles(_ registry.Route, name string) {
	b.record("files " + name)
}

func (b *fakeWorkerBackend) setGone(f func(string) error) {
	b.wmu.Lock()
	b.goneErr = f
	b.wmu.Unlock()
}

func (b *fakeWorkerBackend) setPrepare(f func(string, Gen)) {
	b.wmu.Lock()
	b.prepare = f
	b.wmu.Unlock()
}

// workers is every handle of name started so far, in order.
func (b *fakeWorkerBackend) workers(name string) []*fakeWorkerProc {
	b.wmu.Lock()
	defer b.wmu.Unlock()
	var out []*fakeWorkerProc
	for _, p := range b.wprocs {
		if p.name == name {
			out = append(out, p)
		}
	}
	return out
}

func (b *fakeWorkerBackend) lastWorker(t *testing.T, name string) *fakeWorkerProc {
	t.Helper()
	ws := b.workers(name)
	if len(ws) == 0 {
		t.Fatalf("worker %s never started", name)
	}
	return ws[len(ws)-1]
}

// alive counts the handles still running.
func (b *fakeWorkerBackend) alive() int {
	b.wmu.Lock()
	defer b.wmu.Unlock()
	n := 0
	for _, p := range b.wprocs {
		if !p.Exited() {
			n++
		}
	}
	return n
}

// count is how many order events are ev exactly.
func (b *fakeWorkerBackend) count(ev string) int {
	n := 0
	for _, e := range b.events() {
		if e == ev {
			n++
		}
	}
	return n
}

// stampedSink is a member event sink that stamps each event with the
// Service's clock.
type stampedSink struct {
	mu  sync.Mutex
	clk *fakeClock
	evs []stampedEvent
}

type stampedEvent struct {
	level, msg string
	at         time.Time
}

func (s *stampedSink) App(string, string, string, string) {}
func (s *stampedSink) Event(_, _, _, level, msg string) {
	s.mu.Lock()
	s.evs = append(s.evs, stampedEvent{level, msg, s.clk.now()})
	s.mu.Unlock()
}

// with is every event whose message starts with prefix.
func (s *stampedSink) with(prefix string) []stampedEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []stampedEvent
	for _, e := range s.evs {
		if strings.HasPrefix(e.msg, prefix) {
			out = append(out, e)
		}
	}
	return out
}

// workerRig is a Service over fakeWorkerBackend with generations on, its
// rootfs admission open, a fake clock, a generations file, and a build
// that declares web and the rig's workers.
type workerRig struct {
	a     *Service
	b     *fakeWorkerBackend
	clk   *fakeClock
	lease *leaseClock
	sink  *stampedSink
	rt    registry.Route
	host  string
}

// leaseClock is the clock a rig's worker headroom is read on
// (Service.leaseNow): frozen at the rig's creation and moved only by the
// test, so a deadline comparison never depends on how fast the box runs.
// The lease's own deadline is on the real clock, far enough out (or
// timer-free) that it never fires inside a test that uses this clock.
type leaseClock struct {
	t0     time.Time
	offset atomic.Int64
}

func (l *leaseClock) now() time.Time { return l.t0.Add(time.Duration(l.offset.Load())) }

// set moves the clock to t0 plus d.
func (l *leaseClock) set(d time.Duration) { l.offset.Store(int64(d)) }

func newWorkerRig(t *testing.T, rt registry.Route, workers ...string) *workerRig {
	t.Helper()
	kb := &killBackend{fakeBackend: &fakeBackend{}}
	wb := &fakeWorkerBackend{killBackend: kb}
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	a := newTrackedService(t, Config{Bucket: "test-bucket", Idle: time.Hour}, wb, reg)
	a.now = clk.now
	lc := &leaseClock{t0: time.Now()}
	a.leaseNow = lc.now
	wb.clock = lc.now
	a.gens = true
	armRootfsForTest(a)
	startsFromStagedIdentity(kb.fakeBackend)
	a.residentJitter = func() float64 { return 0 }
	sink := &stampedSink{clk: clk}
	a.Logs = sink
	a.GenerationsFile = filepath.Join(t.TempDir(), "generations.json")
	procs := map[string]release.Process{release.ProcessWeb: {Command: []string{"/app/serve"}}}
	for _, w := range workers {
		procs[w] = release.Process{Command: []string{"/app/" + w}}
	}
	kb.processes = func(registry.Route, release.StagedIdentity) (map[string]release.Process, error) { return procs, nil }
	kb.repWrap = func(r *fakeRep) Rep {
		kb.record("replicate")
		r.setOnClose(func() { kb.record("close") })
		return r
	}
	t.Cleanup(func() {
		wb.setGone(nil)
		wb.wmu.Lock()
		if wb.block != nil {
			select {
			case <-wb.block:
			default:
				close(wb.block)
			}
		}
		wb.wmu.Unlock()
		clk.advance(actStopTimeout + time.Second)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		a.Shutdown(ctx)
		// Shutdown does not join a wake's goroutine or a failed wake's
		// reaper, which still write the generations file; this cleanup
		// runs before the TempDirs go (#897).
		waitBackground(t, a)
	})
	return &workerRig{a: a, b: wb, clk: clk, lease: lc, sink: sink, rt: rt, host: rt.Host}
}

// wakeOnly wakes the rig's host by a request: doWake registers the
// declared workers and starts none.
func (r *workerRig) wakeOnly(t *testing.T) *actEntry {
	t.Helper()
	arrangeAwake(t, r.a, r.rt)
	e := r.a.awakeEntry(r.host)
	if e == nil {
		t.Fatalf("%s is not awake after its wake", r.host)
	}
	return e
}

// wake wakes the rig's host and runs the tick's first pass, which starts
// the declared workers (Paul's ruling, W1 round 2).
func (r *workerRig) wake(t *testing.T) *actEntry {
	t.Helper()
	e := r.wakeOnly(t)
	r.tick(t)
	return e
}

// tick runs one resident tick and waits until no worker start or proof
// it began is in flight.
func (r *workerRig) tick(t *testing.T) {
	t.Helper()
	r.a.rootfsTick()
	waitFor(t, "the tick's worker starts and proofs", r.settled)
}

func (r *workerRig) settled() bool {
	r.a.mu.Lock()
	defer r.a.mu.Unlock()
	e := r.a.entries[r.host]
	if e == nil {
		return true
	}
	for _, wk := range e.rootfsWorkers {
		if wk.starting {
			return false
		}
	}
	return len(e.workerProofs) == 0
}

func (r *workerRig) strays() []string {
	r.a.mu.Lock()
	defer r.a.mu.Unlock()
	e := r.a.entries[r.host]
	if e == nil {
		return nil
	}
	var out []string
	for _, s := range e.strayRootfsWorkers {
		out = append(out, s.name)
	}
	return out
}

func (r *workerRig) pendingStop() bool {
	r.a.mu.Lock()
	defer r.a.mu.Unlock()
	e := r.a.entries[r.host]
	return e != nil && e.pendingStop
}

func (r *workerRig) gen() Gen {
	r.a.mu.Lock()
	defer r.a.mu.Unlock()
	if e := r.a.entries[r.host]; e != nil {
		return e.gen
	}
	return Gen{}
}

// index is the position of ev in the order log after from, or -1.
func index(events []string, ev string, from int) int {
	for i := from; i < len(events); i++ {
		if events[i] == ev {
			return i
		}
	}
	return -1
}

func workerHost() registry.Route { return rootfsGateRoute("shop.example.com") }

// lastWithPrefix is the position of the last event starting with prefix,
// or -1.
func lastWithPrefix(events []string, prefix string) int {
	last := -1
	for i, e := range events {
		if strings.HasPrefix(e, prefix) {
			last = i
		}
	}
	return last
}

// openReleaseRecord plants an open release record for host, as R's
// runRelease holds one while a release runs or is not proven stopped.
func openReleaseRecord(a *Service, host string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.releaseOps == nil {
		a.releaseOps = map[string]*releaseOp{}
	}
	a.releaseOps[host] = &releaseOp{host: host}
}

// Spec §5.4, Paul's ruling (W1 round 2): workers start once web is
// started, healthy and replicating, and only from the tick's first pass on
// the awake entry, never during doWake; in name order, each with RFS-3-C08;
// before that pass they report restarting, with no restart counted. A
// failed web start starts none.
func TestRootfsWorkersStartAfterWebHealthy(t *testing.T) {
	r := newWorkerRig(t, workerHost(), "mailer", "jobs")
	r.wakeOnly(t)
	for _, e := range r.b.events() {
		if strings.HasPrefix(e, "start jobs") || strings.HasPrefix(e, "start mailer") {
			t.Fatalf("a worker started during the wake: %v", r.b.events())
		}
	}
	if n := r.b.launchCount("jobs") + r.b.launchCount("mailer"); n != 0 {
		t.Fatalf("%d worker preparations during the wake", n)
	}
	if got := r.a.RootfsWorkers(r.host); !slices.Equal(got, []WorkerReport{{"jobs", WorkerRestarting, 0}, {"mailer", WorkerRestarting, 0}}) {
		t.Errorf("report before the tick %+v, want both restarting with no restart counted", got)
	}
	r.b.record("tick")
	r.tick(t)
	g := r.gen()
	ev := r.b.events()
	web, rep, tick := index(ev, "start v1", 0), index(ev, "replicate", 0), index(ev, "tick", 0)
	jobs, mailer := index(ev, fmt.Sprintf("start jobs gen%d", g.N), 0), index(ev, fmt.Sprintf("start mailer gen%d", g.N), 0)
	if web < 0 || rep < web || tick < rep || jobs < tick || mailer < tick {
		t.Fatalf("order %v: want web's start, its replica, the tick, then jobs and mailer of generation %d", ev, g.N)
	}
	for _, name := range []string{"jobs", "mailer"} {
		if n := len(r.sink.with(fmt.Sprintf(rolloutwords.EventWorkerStarted, name))); n != 1 {
			t.Errorf("RFS-3-C08 for %s emitted %d times, want once", name, n)
		}
	}
	if got := r.a.RootfsWorkers(r.host); !slices.Equal(got, []WorkerReport{{"jobs", WorkerRunning, 0}, {"mailer", WorkerRunning, 0}}) {
		t.Errorf("report %+v, want both running", got)
	}

	// A web that fails to start starts no worker.
	f := newWorkerRig(t, workerHost(), "jobs")
	f.b.mu.Lock()
	f.b.startErr = errors.New("the image would not start")
	f.b.mu.Unlock()
	if _, err := f.a.beginRequest(context.Background(), f.rt); err == nil {
		t.Fatal("the wake of a web that failed to start succeeded")
	}
	f.a.rootfsTick()
	waitFor(t, "the tick", f.settled)
	for _, e := range f.b.events() {
		if strings.HasPrefix(e, "start jobs") {
			t.Fatalf("a worker started beside a failed web: %v", f.b.events())
		}
	}
	if n := len(f.sink.with("worker ")); n != 0 {
		t.Errorf("%d worker events for a failed web", n)
	}
}

// crashLoop makes jobs exit ten times with code and status and checks the
// restarts' delays, web untouched, and the member's events: RFS-3-C09
// naming want.
func crashLoop(t *testing.T, code, status string, want int) {
	t.Helper()
	crashLoopTelling(t, code, status, func(wait string) string {
		return fmt.Sprintf(rolloutwords.EventWorkerExited, "jobs", want, wait)
	})
}

// crashLoopTelling is crashLoop with the member's exit line given: line
// words one exit from its restart's delay.
func crashLoopTelling(t *testing.T, code, status string, line func(wait string) string) {
	t.Helper()
	r := newWorkerRig(t, workerHost(), "jobs")
	r.wake(t)
	web := r.b.lastProc()
	rep := r.b.lastRep()
	delays := []time.Duration{2, 4, 8, 16, 32, 60, 60, 60, 60, 60}
	for i, d := range delays {
		d *= time.Second
		r.b.lastWorker(t, "jobs").exit(code, status)
		r.tick(t) // the exit is noted
		noted := r.clk.now()
		n := len(r.b.workers("jobs"))
		for len(r.b.workers("jobs")) == n {
			if r.clk.now().Sub(noted) > 2*time.Minute {
				t.Fatalf("exit %d: no restart within 2m", i+1)
			}
			r.clk.advance(time.Second)
			r.tick(t)
		}
		if got := r.clk.now().Sub(noted); got != d {
			t.Errorf("exit %d: restarted after %s, want %s", i+1, got, d)
		}
		if i == 5 {
			if got := r.a.RootfsWorkers(r.host); len(got) != 1 || got[0].State != WorkerRunning || got[0].Restarts != 6 {
				t.Errorf("report after the sixth restart %+v", got)
			}
		}
	}
	if !entryAwake(r.a, r.host) || rep.isClosed() || web.isStopped() || web.Exited() {
		t.Fatalf("a worker's exits touched web: awake %v, replica closed %v, web stopped %v", entryAwake(r.a, r.host), rep.isClosed(), web.isStopped())
	}
	if n := len(r.sink.with(fmt.Sprintf(rolloutwords.EventWorkerCrashLoop, "jobs"))); n != 1 {
		t.Errorf("RFS-3-C10 emitted %d times, want once", n)
	}
	exited := r.sink.with("worker jobs exited")
	if len(exited) != 9 {
		t.Fatalf("the exit line emitted %d times, want 9 (every exit but the one that entered the loop): %+v", len(exited), exited)
	}
	for i, wait := range []string{"2s", "4s", "8s", "16s", "32s", "1m0s", "1m0s", "1m0s", "1m0s"} {
		if w := line(wait); exited[i].msg != w || exited[i].level != "warn" {
			t.Errorf("exit line %d = %q at %q, want %q at warn", i+1, exited[i].msg, exited[i].level, w)
		}
	}
	loop := r.sink.with(fmt.Sprintf(rolloutwords.EventWorkerCrashLoop, "jobs"))[0].at
	last := loop
	for _, e := range exited {
		if e.at.After(loop) {
			if e.at.Sub(last) < time.Minute {
				t.Errorf("C09 at %s, %s after the previous loop event: more than once a minute", e.at, e.at.Sub(last))
			}
			last = e.at
		}
	}
}

// Review Focus 3: a worker's crash never stops web; the backoff doubles
// from 2 s to the 60 s cap.
func TestRootfsWorkerCrashNeverStopsWeb(t *testing.T) { crashLoop(t, "exited", "3", 3) }

// Review Focus 3: a clean exit is a crash too: restarted, never parked.
func TestCleanExitingWorkerIsRestartedNotParked(t *testing.T) { crashLoop(t, "exited", "0", 0) }

// Task 11 end-to-end (#366): an exit with no status to tell (no record, or
// an unknown signal) still tells the member, with RFS-3-C35 in C09's place,
// paced the same way.
func TestWorkerExitWithNoStatusTellsTheMember(t *testing.T) {
	for _, c := range []struct{ code, status string }{{"", ""}, {"killed", "WINCH"}} {
		crashLoopTelling(t, c.code, c.status, func(wait string) string {
			return fmt.Sprintf(rolloutwords.EventWorkerExitedUnknown, "jobs", wait)
		})
	}
}

// In the crash loop RFS-3-C35 is paced as C09 is: at most once a minute,
// with the operator line kept for every exit.
func TestWorkerExitWithNoStatusIsPacedInTheLoop(t *testing.T) {
	sink := &rootfsSink{}
	a := &Service{Logs: sink}
	e := &actEntry{host: "shop.example.com", route: rootfsGateRoute("shop.example.com")}
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		since time.Duration
		tells bool
	}{{10 * time.Second, false}, {61 * time.Second, true}} {
		p := &fakeWorkerProc{}
		p.exit("", "")
		wk := &rootfsWorker{name: "jobs", proc: p, backoff: sidecarRestartMax, crashLoop: true, lastExitEvent: now.Add(-c.since)}
		n := len(sink.msgs())
		a.mu.Lock()
		a.noteWorkerExitLocked(e, wk, now)
		a.mu.Unlock()
		want := fmt.Sprintf(rolloutwords.EventWorkerExitedUnknown, "jobs", "1m0s")
		if got := sink.msgs()[n:]; c.tells != slices.Equal(got, []string{want}) || (!c.tells && len(got) != 0) {
			t.Errorf("%s after the last exit line: told %q, want it told %v", c.since, got, c.tells)
		}
	}
}

// A launch that never ran did not exit (platform-39): a failed start tells
// the member nothing outside the crash loop's C10, as before RFS-3-C35,
// while an ended worker with no status gets C35.
func TestAFailedWorkerStartIsNoExitToTheMember(t *testing.T) {
	sink := &rootfsSink{}
	a := &Service{Logs: sink}
	e := &actEntry{host: "shop.example.com", route: rootfsGateRoute("shop.example.com")}
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	note := func(wk *rootfsWorker) []string {
		n := len(sink.msgs())
		a.mu.Lock()
		a.noteWorkerExitLocked(e, wk, now)
		a.mu.Unlock()
		return sink.msgs()[n:]
	}
	failed := &rootfsWorker{name: "jobs", startFailed: true}
	if got := note(failed); len(got) != 0 {
		t.Errorf("a failed start told the member %q, want nothing", got)
	}
	if !failed.lastExitEvent.IsZero() {
		t.Error("a failed start paced the exit line")
	}
	// Into the crash loop, a failed start still tells C10 once.
	looping := &rootfsWorker{name: "jobs", startFailed: true, backoff: sidecarRestartMax / 2}
	if got := note(looping); !slices.Equal(got, []string{fmt.Sprintf(rolloutwords.EventWorkerCrashLoop, "jobs")}) {
		t.Errorf("a failed start entering the loop told %q, want C10", got)
	}
	p := &fakeWorkerProc{}
	p.exit("", "")
	ended := &rootfsWorker{name: "jobs", proc: p}
	if got := note(ended); !slices.Equal(got, []string{fmt.Sprintf(rolloutwords.EventWorkerExitedUnknown, "jobs", "2s")}) {
		t.Errorf("an ended worker with no record told %q, want C35", got)
	}
}

// [pf W1.16] C09's status: an exit code, 128 plus a known signal's number;
// no record or an unknown signal tells none.
func TestRootfsWorkerExitStatus(t *testing.T) {
	for _, c := range []struct {
		code, status string
		want         int
		ok           bool
	}{
		{"exited", "0", 0, true}, {"exited", "3", 3, true}, {"killed", "KILL", 137, true},
		{"dumped", "SEGV", 139, true}, {"killed", "TERM", 143, true}, {"killed", "SIGINT", 130, true},
		{"killed", "WINCH", 0, false}, {"exited", "three", 0, false}, {"", "", 0, false},
	} {
		p := &fakeWorkerProc{}
		p.exit(c.code, c.status)
		got, ok := workerExitStatus(p)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("%s/%s: %d, %v; want %d, %v", c.code, c.status, got, ok, c.want, c.ok)
		}
	}
	if _, ok := workerExitStatus(&fakeProc{dead: true}); ok {
		t.Error("a handle with no exit record told a status")
	}
}

// [pf W1.8, W1.9] A stop stops and proves the workers first, before web's
// stop and the lease's release; an unproven worker keeps the stop pending,
// its replica open and its lease held, until a sweep proves it.
func TestRootfsWorkersStopFirstAndProven(t *testing.T) {
	r := newWorkerRig(t, workerHost(), "jobs")
	r.wake(t)
	r.a.Bounce(r.host)
	waitFor(t, "the stop", func() bool { return !r.a.hasEntry(r.host) })
	ev := r.b.events()
	gone, web, closed := index(ev, "gone jobs", 0), index(ev, "stop:instance", 0), index(ev, "close", 0)
	if gone < 0 || web < gone || closed < web {
		t.Fatalf("order %v: want the worker proven gone, then web stopped, then the lease released", ev)
	}
	if index(ev, "files jobs", gone) < 0 {
		t.Errorf("the proven worker's files were not removed: %v", ev)
	}

	f := newWorkerRig(t, workerHost(), "jobs")
	f.wake(t)
	rep := f.b.lastRep()
	var fails atomic.Int32
	fails.Store(1)
	f.b.setGone(func(string) error {
		if fails.Add(-1) >= 0 {
			return instancectl.ErrGenUnproven
		}
		return nil
	})
	f.a.Bounce(f.host)
	waitFor(t, "the stop to be kept pending", f.pendingStop)
	for i := 0; i < 3; i++ {
		f.a.sweepOnce()
	}
	time.Sleep(50 * time.Millisecond)
	if !f.pendingStop() || rep.isClosed() || f.b.releaseCount() != 0 {
		t.Fatalf("the stop finished beside an unproven worker: pending %v, replica closed %v, releases %d", f.pendingStop(), rep.isClosed(), f.b.releaseCount())
	}
	if got := f.b.count("gone jobs"); got != 1 {
		t.Fatalf("%d proofs inside actStopTimeout, want 1", got)
	}
	f.clk.advance(actStopTimeout)
	f.a.sweepOnce()
	waitFor(t, "the stop to finish", func() bool { return !f.a.hasEntry(f.host) })
	ev = f.b.events()
	if second, closed := index(ev, "gone jobs", index(ev, "gone jobs", 0)+1), index(ev, "close", 0); second < 0 || closed < second {
		t.Fatalf("order %v: the lease went before the worker's second proof", ev)
	}
	if !rep.isClosed() {
		t.Fatal("the replica was not closed after the proof")
	}
}

// Managed fleets 1b, rule 9: a row the provision pass removed (its record
// now names another fleet box) is retired by the edge reload's
// RetireExcept. A rootfs instance's workers stop with it, proven gone before
// web stops and the lease is released, as on any other stop.
func TestRetiredRowStopsItsWorkers(t *testing.T) {
	r := newWorkerRig(t, workerHost(), "jobs")
	r.wake(t)
	r.a.RetireExcept(map[string]bool{})
	waitFor(t, "the retirement's stop", func() bool { return !r.a.hasEntry(r.host) })
	ev := r.b.events()
	gone, web, closed := index(ev, "gone jobs", 0), index(ev, "stop:instance", 0), index(ev, "close", 0)
	if gone < 0 || web < gone || closed < web {
		t.Fatalf("order %v: want the worker proven gone, then web stopped, then the lease released", ev)
	}
	if r.b.releaseCount() == 0 {
		t.Fatal("the retired instance's lease was not released")
	}
}

// [pf 2.4] The Service half: a worker stop root answers unproven, or a
// 502, leaves a stray that keeps the stop; the next proof forgets it.
func TestRootfsWorkerStopAnswersInTheService(t *testing.T) {
	for name, first := range map[string]error{
		"unproven then proven": instancectl.ErrGenUnproven,
		"a 502":                errors.New("instance control: 502 Bad Gateway"),
	} {
		t.Run(name, func(t *testing.T) {
			r := newWorkerRig(t, workerHost(), "jobs")
			r.wake(t)
			var answered atomic.Bool
			r.b.setGone(func(string) error {
				if answered.CompareAndSwap(false, true) {
					return first
				}
				return nil
			})
			r.a.Bounce(r.host)
			waitFor(t, "the stop to be kept pending", r.pendingStop)
			if got := r.strays(); !slices.Equal(got, []string{"jobs"}) {
				t.Fatalf("strays %v after %v, want jobs", got, first)
			}
			if got := r.a.RootfsWorkers(r.host); !slices.Equal(got, []WorkerReport{{"jobs", WorkerStopped, 0}}) {
				t.Errorf("report of a stopping entry %+v", got)
			}
			if r.b.count("files jobs") != 0 {
				t.Fatal("a stray's files were removed before its proof (INV-2)")
			}
			r.clk.advance(actStopTimeout)
			r.a.sweepOnce()
			waitFor(t, "the stop to finish", func() bool { return !r.a.hasEntry(r.host) })
			if r.b.count("files jobs") != 1 {
				t.Errorf("the proven stray's files: %v", r.b.events())
			}
		})
	}
}

// INV-2 through the real backend: an unproven worker keeps its launch
// file, its exit records and its stray; only the proof removes them.
func TestRootfsWorkerUnprovenKeepsItsFiles(t *testing.T) {
	lb, ctl := newRootfsLaunch(t, &fakeSwapBackend{fakeBackend: &fakeBackend{}})
	next := stageDeclared(t, lb.eb, "v2", map[string]release.Process{
		release.ProcessWeb: {Command: []string{"/app/serve"}}, "jobs": {Command: []string{"/app/jobs"}},
	}, nil)
	ctl.setServe(serveVersions(t, lb.eb, lb.rt, 0, "v2"))
	a, rt, evs := rootfsPlanned(t, lb, WakePlan{Boot: next, Mode: ModeOverlap}, registry.RuntimeRootfsV1)
	rt.GoodVersion, rt.GoodDigest = next.Version, next.Digest
	clk := &fakeClock{t: time.Now()}
	a.now = clk.now
	done, err := a.beginRequest(context.Background(), rt)
	if err != nil {
		t.Fatalf("the wake: %v; calls:\n%s", err, ctl.joined())
	}
	done()
	evs.wait(t, GenHealthy)
	a.rootfsTick() // the first pass starts the declared worker
	waitFor(t, "the worker's start", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		e := a.entries[rt.Host]
		return e != nil && e.rootfsWorkers["jobs"] != nil && !e.rootfsWorkers["jobs"].starting && e.rootfsWorkers["jobs"].proc != nil
	})
	ctl.mustHaveCallPrefix(t, "start-rootfs-worker "+lb.rt.Host+" jobs ")
	p := lb.eb.pathsFor(lb.rt)
	launch := filepath.Join(p.dataDir, instancectl.WorkerLaunchFileName("jobs"))
	record := filepath.Join(p.runDir, instancectl.WorkerExitRecordName("jobs", "earlier"))
	if err := os.WriteFile(record, []byte(`{"code":"exited","status":"1"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(launch); err != nil {
		t.Fatalf("the worker's launch file: %v", err)
	}
	ctl.umu.Lock()
	ctl.workerStopErr = instancectl.ErrGenUnproven
	ctl.umu.Unlock()
	a.Bounce(rt.Host)
	waitFor(t, "the stop to be kept pending", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		e := a.entries[rt.Host]
		return e != nil && e.pendingStop && len(e.strayRootfsWorkers) == 1
	})
	for _, f := range []string{launch, record} {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("%s went with the worker unproven: %v", filepath.Base(f), err)
		}
	}
	ctl.umu.Lock()
	ctl.workerStopErr = nil
	ctl.umu.Unlock()
	// The pending state is visible while the stop's own proof attempt (the
	// reap goroutine) may still be in flight against the error just cleared.
	// A sweep that meets that attempt in flight skips the entry, and the
	// attempt may have read the old error, so one sweep is not enough: each
	// poll is a fresh sweep pass a stop-timeout later, until the proof holds.
	waitFor(t, "the stop to finish", func() bool {
		clk.advance(actStopTimeout)
		a.sweepOnce()
		return !a.hasEntry(rt.Host)
	})
	for _, f := range []string{launch, record} {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Errorf("%s outlived the proof: %v", filepath.Base(f), err)
		}
	}
}

// [race] A restart held inside root's start while Shutdown runs: the
// worker it started is stopped and proven before the lease goes, and no
// worker survives.
func TestRootfsWorkerStartRacesStop(t *testing.T) {
	r := newWorkerRig(t, workerHost(), "jobs")
	r.wake(t)
	r.b.lastWorker(t, "jobs").exit("exited", "1")
	r.tick(t)
	r.clk.advance(sidecarRestartBase)
	block, entered := make(chan struct{}), make(chan string, 1)
	r.b.wmu.Lock()
	r.b.block, r.b.entered = block, entered
	r.b.wmu.Unlock()
	r.a.rootfsTick()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the restart never reached root")
	}
	shut := make(chan struct{})
	go func() {
		defer close(shut)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		r.a.Shutdown(ctx)
	}()
	waitFor(t, "Shutdown to begin the stop", func() bool {
		r.a.mu.Lock()
		defer r.a.mu.Unlock()
		e := r.a.entries[r.host]
		return e != nil && e.state == actStopping
	})
	time.Sleep(50 * time.Millisecond)
	if index(r.b.events(), "close", 0) >= 0 {
		t.Fatal("the lease went with a worker start in flight")
	}
	// The stop waits for the start in flight (its startDone) before it
	// proves the worker: nothing is proven while root is still starting it.
	if ev := r.b.events(); index(ev, "gone jobs", lastWithPrefix(ev, "start jobs")+1) >= 0 {
		t.Fatalf("order %v: the stop proved the worker while its start was still in flight", ev)
	}
	r.b.wmu.Lock()
	close(block)
	r.b.block = nil
	r.b.wmu.Unlock()
	select {
	case <-shut:
	case <-time.After(10 * time.Second):
		t.Fatal("Shutdown did not return")
	}
	ev := r.b.events()
	second := -1
	for i, e := range ev {
		if strings.HasPrefix(e, "start jobs") {
			second = i
		}
	}
	gone, closed := index(ev, "gone jobs", second), index(ev, "close", 0)
	if second < 0 || gone < 0 || closed < gone {
		t.Fatalf("order %v: the raced worker was not proven gone before the lease went", ev)
	}
	if n := r.b.alive(); n != 0 {
		t.Fatalf("%d workers survived Shutdown", n)
	}
}

// [pf W1.11] A restart whose install is refused (the lease lost while
// root started it, the entry still awake) stops and proves what it started
// before its startDone closes; nothing else proves it, and no worker runs.
func TestRootfsWorkerStartThatLostItsLeaseIsProvenGone(t *testing.T) {
	r := newWorkerRig(t, workerHost(), "jobs")
	r.wake(t)
	r.b.lastWorker(t, "jobs").exit("exited", "1")
	r.tick(t)
	r.clk.advance(sidecarRestartBase)
	block, entered := make(chan struct{}), make(chan string, 1)
	r.b.wmu.Lock()
	r.b.block, r.b.entered = block, entered
	r.b.wmu.Unlock()
	r.a.rootfsTick()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the restart never reached root")
	}
	r.b.lastRep().setErr(lease.ErrLost)
	r.b.wmu.Lock()
	close(block)
	r.b.block = nil
	r.b.wmu.Unlock()
	waitFor(t, "the restart to finish", r.settled)
	ev := r.b.events()
	second := -1
	for i, e := range ev {
		if strings.HasPrefix(e, "start jobs") {
			second = i
		}
	}
	if index(ev, "gone jobs", second) < 0 {
		t.Fatalf("order %v: the worker whose install was refused was not proven gone", ev)
	}
	if n := r.b.alive(); n != 0 {
		t.Fatalf("%d workers run after a refused install", n)
	}
	if !r.a.hasEntry(r.host) {
		t.Fatal("the entry went: this case needs no stop to prove the worker")
	}
}

// [pf W1.20] finishStop's own check, beside releasable's: a stray keeps
// replication and the lease, and the stop pending, whatever path reached
// finishStop.
func TestRootfsWorkerStrayKeepsFinishStopPending(t *testing.T) {
	r := newWorkerRig(t, workerHost(), "jobs")
	e := r.wake(t)
	rep := r.b.lastRep()
	r.a.mu.Lock()
	e.strayRootfsWorkers = append(e.strayRootfsWorkers, &rootfsWorker{name: "jobs", gen: e.gen.N, build: fakeIdentity("v1")})
	e.state = actStopping
	e.stopped = make(chan struct{})
	r.a.mu.Unlock()
	r.a.finishStop(e, &stopObservation{})
	if !r.a.hasEntry(r.host) || !r.pendingStop() || rep.isClosed() {
		t.Fatalf("finishStop beside a stray: entry %v, pending %v, replica closed %v", r.a.hasEntry(r.host), r.pendingStop(), rep.isClosed())
	}
}

// [pf W1.21] A worker still unproven when Shutdown's budget runs out is
// named in the exit report, host and worker.
func TestRootfsWorkerStrayNamedAtShutdown(t *testing.T) {
	logs := captureLogLines(t)
	r := newWorkerRig(t, workerHost(), "jobs")
	r.wake(t)
	r.b.setGone(func(string) error { return instancectl.ErrGenUnproven })
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	r.a.Shutdown(ctx)
	if n := logs.matching("shutdown: out of time", "worker(s) not proven stopped", r.host+" (worker jobs)"); n != 1 {
		t.Fatalf("%d exit report lines naming the worker, want 1; logs:\n%s", n, logs)
	}
}

// residentWorkerRig is a workerRig over an awake resident whose replica
// carries the lease's signal (its lease watch runs), with jobs and mailer.
func residentWorkerRig(t *testing.T) (*workerRig, func() *ownedRep) {
	t.Helper()
	r, rep := residentWorkerRigUntil(t, time.Hour)
	if n := len(r.b.workers("jobs")) + len(r.b.workers("mailer")); n != 2 {
		t.Fatalf("%d workers started, want 2", n)
	}
	return r, rep
}

// residentWorkerRigUntil is residentWorkerRig whose replica's safety
// deadline is safe after its creation (on the real clock, as the lease's),
// after the tick's first pass over the awake entry.
func residentWorkerRigUntil(t *testing.T, safe time.Duration) (*workerRig, func() *ownedRep) {
	t.Helper()
	r, rep := residentWokenRig(t, safe)
	r.tick(t) // the first pass starts the declared workers
	return r, rep
}

// residentWokenRig is the resident rig woken by the tick, its workers
// declared and not yet started (no worker tick has run).
func residentWokenRig(t *testing.T, safe time.Duration) (*workerRig, func() *ownedRep) {
	t.Helper()
	shrinkResidentPoll(t, time.Hour) // the test ticks by hand
	rt := residentRoute("shop.example.com")
	r := newWorkerRig(t, rt, "jobs", "mailer")
	r.a.residentLister = &fakeResidents{routes: []registry.Route{rt}}
	var mu sync.Mutex
	var rep *ownedRep
	kb := r.b.killBackend
	kb.mu.Lock()
	kb.repWrap = func(fr *fakeRep) Rep {
		fr.setOnClose(func() { kb.record("close") })
		mu.Lock()
		defer mu.Unlock()
		rep = newOwnedRep(fr, time.Now().Add(safe))
		return rep
	}
	kb.mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		if rep != nil {
			rep.timer.Stop()
		}
	})
	startResident(t, r.a, r.host)
	return r, func() *ownedRep {
		mu.Lock()
		defer mu.Unlock()
		return rep
	}
}

// [pf W1.10] At a resident's lease loss every worker is stopped at once,
// beside the generation kill and before the lease goes; none restarts; an
// unproven one keeps the stop pending until it is proven. And when the
// entry's own stop already ran and left a worker unproven, the loss
// re-proves it at once, without waiting for the sweep's next try.
func TestRootfsWorkersStopAtLeaseLoss(t *testing.T) {
	t.Run("awake at the loss", func(t *testing.T) {
		r, rep := residentWorkerRig(t)
		var stuck atomic.Bool
		stuck.Store(true)
		r.b.setGone(func(name string) error {
			if name == "mailer" && stuck.Load() {
				return instancectl.ErrGenUnproven
			}
			return nil
		})
		rep().lose(lease.ErrLost)
		waitFor(t, "both workers' proofs and the kill", func() bool {
			ev := r.b.events()
			return index(ev, "gone jobs", 0) >= 0 && index(ev, "gone mailer", 0) >= 0 && indexWithPrefix(ev, "kill:") >= 0
		})
		waitFor(t, "the stop to be kept pending", r.pendingStop)
		for i := 0; i < 3; i++ {
			r.a.rootfsTick()
			r.a.sweepOnce()
		}
		time.Sleep(50 * time.Millisecond)
		if index(r.b.events(), "close", 0) >= 0 {
			t.Fatalf("the lease went beside an unproven worker: %v", r.b.events())
		}
		if n := len(r.b.workers("jobs")) + len(r.b.workers("mailer")); n != 2 {
			t.Fatalf("%d worker starts after the loss, want none", n-2)
		}
		if got := r.strays(); !slices.Equal(got, []string{"mailer"}) {
			t.Fatalf("strays %v, want mailer", got)
		}
		stuck.Store(false)
		r.clk.advance(actStopTimeout)
		r.a.sweepOnce()
		waitFor(t, "the stop to finish", func() bool { return !r.a.hasEntry(r.host) })
		ev := r.b.events()
		closed := index(ev, "close", 0)
		for _, w := range []string{"gone jobs", "gone mailer"} {
			if i := index(ev, w, 0); i < 0 || i > closed {
				t.Errorf("order %v: %s not before the lease's release", ev, w)
			}
		}
	})
	t.Run("its stop already pending", func(t *testing.T) {
		r, rep := residentWorkerRig(t)
		var stuck atomic.Bool
		stuck.Store(true)
		r.b.setGone(func(name string) error {
			if name == "mailer" && stuck.Load() {
				return instancectl.ErrGenUnproven
			}
			return nil
		})
		// A stop begun before the loss (a drain that no longer fits, a
		// bounce) leaves mailer unproven: the sweep would try it again only
		// after actStopTimeout.
		r.a.Bounce(r.host)
		waitFor(t, "the stop to be kept pending", r.pendingStop)
		if got := r.strays(); !slices.Equal(got, []string{"mailer"}) {
			t.Fatalf("strays %v, want mailer", got)
		}
		if n := r.b.count("gone mailer"); n != 1 {
			t.Fatalf("%d proofs of mailer before the loss, want 1", n)
		}
		stuck.Store(false)
		rep().lose(lease.ErrLost)
		waitFor(t, "the loss to prove mailer at once", func() bool { return r.b.count("gone mailer") == 2 })
		waitFor(t, "the stray to go", func() bool { return len(r.strays()) == 0 })
		r.a.sweepOnce()
		waitFor(t, "the stop to finish", func() bool { return !r.a.hasEntry(r.host) })
		ev := r.b.events()
		if second, closed := index(ev, "gone mailer", index(ev, "gone mailer", 0)+1), index(ev, "close", 0); second < 0 || closed < second {
			t.Fatalf("order %v: the lease went before the stray's proof", ev)
		}
	})
}

// [pf W1.15] Five workers is more than the ship door allows: none starts,
// web serves, one line says why.
func TestTooManyWorkersStartNone(t *testing.T) {
	logs := captureLogLines(t)
	r := newWorkerRig(t, workerHost(), "a1", "a2", "a3", "a4", "a5")
	r.wake(t)
	for _, e := range r.b.events() {
		if strings.HasPrefix(e, "start a") {
			t.Fatalf("a worker started from an invalid declaration: %v", r.b.events())
		}
	}
	if n := logs.matching(r.host, "declared processes are not valid", "at most 4 worker processes"); n != 1 {
		t.Errorf("%d refusal lines, want 1; logs:\n%s", n, logs)
	}
	if got := r.a.RootfsWorkers(r.host); got != nil {
		t.Errorf("report %+v, want none", got)
	}
	if !entryAwake(r.a, r.host) {
		t.Fatal("web does not serve beside the refused declaration")
	}
	// release.MaxWorkers of them is the ship door's limit, and all start.
	four := newWorkerRig(t, workerHost(), "a1", "a2", "a3", "a4")
	four.wake(t)
	if got := four.a.RootfsWorkers(four.host); len(got) != release.MaxWorkers {
		t.Errorf("four workers: report %+v", got)
	}
}

// A declaration that cannot be read at the worker start (a digest that
// does not match) starts no worker; web serves; one line.
func TestWorkerProcessesRefusalStartsNone(t *testing.T) {
	logs := captureLogLines(t)
	r := newWorkerRig(t, workerHost(), "jobs")
	kb := r.b.killBackend.fakeBackend
	kb.processes = func(registry.Route, release.StagedIdentity) (map[string]release.Process, error) {
		kb.mu.Lock()
		started := kb.starts > 0
		kb.mu.Unlock()
		if started {
			return nil, refuseRootfs(errors.New("build v1: the staged manifest names digest ab, the image is cd"))
		}
		return map[string]release.Process{release.ProcessWeb: {Command: []string{"/app/serve"}}, "jobs": {Command: []string{"/app/jobs"}}}, nil
	}
	r.wake(t)
	if n := len(r.b.workers("jobs")); n != 0 {
		t.Fatalf("%d workers started over a refused read", n)
	}
	if n := logs.matching(r.host, "declared processes cannot be read", "names digest"); n != 1 {
		t.Errorf("%d refusal lines, want 1; logs:\n%s", n, logs)
	}
}

// W1.19: the generations file on disk names a worker's build before root
// is asked, while it runs, after its generation stops being the entry's,
// and while it is a stray; once proven gone it is no longer pinned.
func TestWorkerImagePinnedWhileItRuns(t *testing.T) {
	r := newWorkerRig(t, workerHost(), "jobs")
	// The pin is checked inside the worker's preparation, after
	// publishBeforeExec and before root is asked; the wake's own entries
	// (its plan, its generation) are cleared there, so only the worker's
	// registration can name v1.
	var beforeRoot atomic.Int32
	r.b.setPrepare(func(string, Gen) {
		r.a.mu.Lock()
		e := r.a.entries[r.host]
		saved := e.gen
		e.plan = WakePlan{}
		e.gen = Gen{}
		r.a.mu.Unlock()
		if err := r.a.persistGenerations(); err != nil {
			t.Error(err)
		}
		if pinnedSettled(t, r.a, r.host, "v1") {
			beforeRoot.Add(1)
		}
		r.a.mu.Lock()
		e.gen = saved
		r.a.mu.Unlock()
	})
	e := r.wake(t)
	r.b.setPrepare(nil)
	if beforeRoot.Load() != 1 {
		t.Fatal("the worker's build was not in the generations file before root was asked")
	}
	if !pinnedSettled(t, r.a, r.host, "v1") {
		t.Fatal("the running worker's build is not pinned")
	}
	// A swap's shape: v2 becomes current and v1 retires as an operation
	// member, then dropMember proves it gone and drops it. Only the worker
	// still runs v1.
	v2 := fakeIdentity("v2")
	r.a.mu.Lock()
	e.plan = WakePlan{}
	old, oldProc := e.gen, e.proc
	m := &genMember{gen: old, role: roleRetiring, proc: oldProc, done: make(chan struct{})}
	r.a.addMemberLocked(e, m)
	r.a.installProcLocked(e, nil, &fakeProc{}, Gen{N: old.N + 1, Build: v2.Version, StagedPath: v2.StagedPath, Digest: v2.Digest})
	r.a.mu.Unlock()
	if !r.a.dropMember(e, m) {
		t.Fatal("the retiring generation was not dropped")
	}
	if err := r.a.persistGenerations(); err != nil {
		t.Fatal(err)
	}
	if !pinnedSettled(t, r.a, r.host, "v2") {
		t.Fatal("the current generation is not pinned")
	}
	if !pinnedSettled(t, r.a, r.host, "v1") {
		t.Fatal("the worker's build was dropped with its generation")
	}
	r.b.setGone(func(string) error { return instancectl.ErrGenUnproven })
	r.a.Bounce(r.host)
	waitFor(t, "the stop to be kept pending", r.pendingStop)
	if got := r.strays(); !slices.Equal(got, []string{"jobs"}) {
		t.Fatalf("strays %v, want jobs", got)
	}
	if err := r.a.persistGenerations(); err != nil {
		t.Fatal(err)
	}
	if !pinnedSettled(t, r.a, r.host, "v1") {
		t.Fatal("a stray's build is not pinned")
	}
	r.b.setGone(nil)
	r.clk.advance(actStopTimeout)
	r.a.sweepOnce()
	waitFor(t, "the stop to finish", func() bool { return !r.a.hasEntry(r.host) })
	waitFor(t, "the pin to go", func() bool { return !pinnedSettled(t, r.a, r.host, "v1") })
}

// [pf W1.14, W0.1] A restart's gate is asked at the last moment, after its
// preparation: a lost lease, a fence, an open release record or a moved
// generation each starts nothing, and no worker runs.
func TestWorkerGateRefusesAtTheLastMoment(t *testing.T) {
	for _, c := range []struct {
		name string
		hit  func(r *workerRig, e *actEntry) (undo func())
	}{
		{"the lease lost", func(r *workerRig, _ *actEntry) func() {
			r.b.lastRep().setErr(lease.ErrLost)
			return func() {}
		}},
		{"a fence", func(r *workerRig, _ *actEntry) func() {
			raiseFence(r.a, r.host)
			return func() {
				r.a.mu.Lock()
				r.a.fences[r.host]--
				r.a.mu.Unlock()
			}
		}},
		{"a release record", func(r *workerRig, _ *actEntry) func() {
			openReleaseRecord(r.a, r.host)
			return func() {
				r.a.mu.Lock()
				delete(r.a.releaseOps, r.host)
				r.a.mu.Unlock()
			}
		}},
		{"the generation moved", func(r *workerRig, e *actEntry) func() {
			r.a.mu.Lock()
			g := e.gen
			g.N++
			r.a.installProcLocked(e, nil, e.proc, g)
			r.a.mu.Unlock()
			return func() {}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newWorkerRig(t, workerHost(), "jobs")
			e := r.wake(t)
			r.b.lastWorker(t, "jobs").exit("exited", "1")
			r.tick(t)
			r.clk.advance(sidecarRestartBase)
			var undo func()
			r.b.setPrepare(func(string, Gen) { undo = c.hit(r, e) })
			r.tick(t)
			if undo == nil {
				t.Fatal("the restart never reached its preparation")
			}
			undo()
			if n := len(r.b.workers("jobs")); n != 1 {
				t.Fatalf("root was asked for %d more starts", n-1)
			}
			if r.b.alive() != 0 {
				t.Fatal("a worker runs")
			}
			if got := r.a.RootfsWorkers(r.host); len(got) == 1 && got[0].State == WorkerRunning {
				t.Fatalf("report %+v", got)
			}
		})
	}
}

// Paul's ruling (W1 round 2), through the real wake(): (a) during a cold
// wake root is asked for no worker; once wake() has installed e.gen and
// the resident's lease watch, the tick's first pass starts it, of that
// generation, through workerGate; (b) a lease lost before that tick, with
// or without the lease's signal, starts none.
func TestColdWakeWorkerGate(t *testing.T) {
	t.Run("the tick after the wake starts it", func(t *testing.T) {
		r, _ := residentWokenRig(t, time.Hour)
		if n := r.b.launchCount("jobs") + r.b.launchCount("mailer"); n != 0 {
			t.Fatalf("root was asked for %d worker starts by the cold wake", n)
		}
		type seen struct {
			state   actState
			watched bool
			gen     uint64
			asked   uint64
		}
		var mu sync.Mutex
		var prepared []seen
		r.b.setPrepare(func(_ string, g Gen) {
			r.a.mu.Lock()
			e := r.a.entries[r.host]
			sn := seen{state: e.state, watched: e.ownerDone != nil, gen: e.gen.N, asked: g.N}
			r.a.mu.Unlock()
			mu.Lock()
			prepared = append(prepared, sn)
			mu.Unlock()
		})
		r.tick(t)
		g := r.gen()
		mu.Lock()
		defer mu.Unlock()
		if len(prepared) != 2 {
			t.Fatalf("%d worker starts on the first tick, want jobs and mailer", len(prepared))
		}
		for _, sn := range prepared {
			if sn.state != actAwake || !sn.watched || sn.asked != g.N || sn.gen != g.N || g.N == 0 {
				t.Fatalf("a worker was started in %+v; want awake, under the lease watch, with the installed generation %d", sn, g.N)
			}
		}
		for _, w := range []string{"jobs", "mailer"} {
			if n := r.b.count(fmt.Sprintf("start %s gen%d", w, g.N)); n != 1 {
				t.Fatalf("%s started %d times, want once", w, n)
			}
		}
	})
	t.Run("a lease lost before the tick, no lease signal", func(t *testing.T) {
		r := newWorkerRig(t, workerHost(), "jobs")
		r.wakeOnly(t)
		r.b.lastRep().setErr(lease.ErrLost)
		r.a.rootfsTick()
		waitFor(t, "the tick", r.settled)
		if n := len(r.b.workers("jobs")); n != 0 {
			t.Fatalf("root was asked for %d worker starts after the lease was lost", n)
		}
	})
	t.Run("a lease lost before the tick, its watch running", func(t *testing.T) {
		r, rep := residentWokenRig(t, time.Hour)
		rep().lose(lease.ErrLost)
		waitFor(t, "the loss's stop", func() bool {
			r.a.mu.Lock()
			defer r.a.mu.Unlock()
			e := r.a.entries[r.host]
			return e == nil || e.state != actAwake
		})
		r.a.rootfsTick()
		waitFor(t, "the tick", r.settled)
		if n := len(r.b.workers("jobs")) + len(r.b.workers("mailer")); n != 0 {
			t.Fatalf("root was asked for %d worker starts after the lease was lost", n)
		}
	})
}

// [pf W1.23] A wake and its workers' first starts (now from the tick,
// never under the wake's context: Paul's ruling, W1 round 2) write one
// pending record, web's.
func TestWorkerStartWritesNoPendingRecord(t *testing.T) {
	r := newWorkerRig(t, workerHost(), "jobs", "mailer")
	var records atomic.Int32
	r.a.BeforeExec = func(context.Context, string, string) error {
		records.Add(1)
		return nil
	}
	r.wake(t)
	if n := len(r.b.workers("jobs")) + len(r.b.workers("mailer")); n != 2 {
		t.Fatalf("%d workers started, want 2", n)
	}
	if n := records.Load(); n != 1 {
		t.Fatalf("%d build records for one wake, want 1", n)
	}
}

// W1.25: no entry and a binary host report nothing; a stopping entry's
// workers are stopped; awake, running, restarting and crash-loop.
func TestRootfsWorkersReport(t *testing.T) {
	r := newWorkerRig(t, workerHost(), "jobs")
	if got := r.a.RootfsWorkers(r.host); got != nil {
		t.Fatalf("no entry: %+v", got)
	}
	// Woken, its workers declared and not yet started by the tick: about
	// to start, so restarting, with no restart counted.
	e := r.wakeOnly(t)
	if got := r.a.RootfsWorkers(r.host); !slices.Equal(got, []WorkerReport{{"jobs", WorkerRestarting, 0}}) {
		t.Errorf("awake before the first tick: %+v", got)
	}
	// A waking entry (doWake registers its workers before wake() makes it
	// awake): every known name stopped.
	r.a.mu.Lock()
	e.state = actWaking
	r.a.mu.Unlock()
	waking := r.a.RootfsWorkers(r.host)
	r.a.mu.Lock()
	e.state = actAwake
	r.a.mu.Unlock()
	if !slices.Equal(waking, []WorkerReport{{"jobs", WorkerStopped, 0}}) {
		t.Errorf("waking: %+v", waking)
	}
	r.tick(t)
	if got := r.a.RootfsWorkers(r.host); !slices.Equal(got, []WorkerReport{{"jobs", WorkerRunning, 0}}) {
		t.Errorf("awake: %+v", got)
	}
	for i := 1; i <= 6; i++ {
		r.b.lastWorker(t, "jobs").exit("exited", "1")
		r.tick(t)
		want := WorkerRestarting
		if i == 6 {
			want = WorkerCrashLoop
		}
		if got := r.a.RootfsWorkers(r.host); !slices.Equal(got, []WorkerReport{{"jobs", want, i}}) {
			t.Errorf("after exit %d: %+v, want %s", i, got, want)
		}
		r.clk.advance(sidecarRestartMax)
		r.tick(t)
	}

	bin := newWorkerRig(t, testRoute("plain.example.com"), "jobs")
	bin.wake(t)
	if got := bin.a.RootfsWorkers(bin.host); got != nil {
		t.Errorf("a binary host: %+v", got)
	}
}

// The workers start and are proven gone through productionBackend: the
// entry's declaration registered as doWake does, the tick's first pass
// starts the worker through the real backend over the staged control
// fake, and the stop proves it and removes its launch file.
func TestWorkersThroughTheProductionBackendInTheService(t *testing.T) {
	b, ctl, rt, units := newWorkerBackend(t)
	pb := productionBackend(t, b)
	a := newTrackedService(t, Config{Bucket: "test-bucket"}, pb, nil)
	armRootfsForTest(a)
	t.Cleanup(func() { a.Shutdown(context.Background()) })
	web, g := startWorkerWeb(t, b, ctl, rt, units, "SHOP_MODE=live\n")
	writeDeclaredManifest(t, b, g.Build, g.Digest, map[string]release.Process{
		release.ProcessWeb: {Command: []string{"/app/serve"}}, "jobs": {Command: []string{"/app/jobs"}},
	}, nil)
	units.set(instancectl.WorkerUnitName(rt.Host, "jobs"), "active", "winv", true)
	ctl.inv = "winv"
	e := &actEntry{host: rt.Host, route: rt, state: actWaking}
	a.mu.Lock()
	a.entries[rt.Host] = e
	a.mu.Unlock()
	a.declareRootfsWorkers(e, rt, &wokenInstance{gen: g, proc: web, rep: &fakeRep{}})
	noCallStarts(t, ctl, "start-rootfs-worker")
	a.mu.Lock()
	e.state, e.gen, e.proc, e.rep = actAwake, g, web, &fakeRep{}
	a.superviseRootfsLocked(e)
	a.mu.Unlock()
	waitFor(t, "the first start", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		wk := e.rootfsWorkers["jobs"]
		return wk != nil && !wk.starting && wk.proc != nil
	})
	ctl.mustHaveCallPrefix(t, "start-rootfs-worker "+rt.Host+" jobs ")
	launch := workerLaunchPath(b, rt, "jobs")
	if _, err := os.Stat(launch); err != nil {
		t.Fatalf("the worker's launch file: %v", err)
	}
	a.mu.Lock()
	e.state = actStopping
	a.mu.Unlock()
	if !a.stopRootfsWorkers(e) {
		t.Fatal("the worker was not proven gone through the production backend")
	}
	ctl.mustHaveCallPrefix(t, "stop-rootfs "+rt.Host+" role=worker gen=0 worker=jobs kill=false")
	if _, err := os.Stat(launch); !os.IsNotExist(err) {
		t.Fatalf("the proven worker's launch file: %v", err)
	}
	a.mu.Lock()
	delete(a.entries, rt.Host)
	a.mu.Unlock()
}

// [pf W1.17] A worker is restarted only once every earlier handle of its
// name has ended (its observer returned, its listeners closed), even after
// root proved the unit gone: no preparation binds the log socket beside a
// handle still holding it, neither the restart's own proof nor the tick's
// re-proof of the stray lets one through, and once the handle ends the
// worker starts again.
func TestRootfsWorkerRestartWaitsForItsOldHandle(t *testing.T) {
	for _, c := range []struct {
		name     string
		unproven bool
	}{
		{"its proof not given", true},
		{"proven, its handle lingering", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newWorkerRig(t, workerHost(), "jobs")
			r.wake(t)
			r.b.lastWorker(t, "jobs").exit("exited", "1")
			r.tick(t)
			r.clk.advance(sidecarRestartBase)
			// The restart proves the old handle gone, then its start may
			// have run (a 502 with a handle back, which lingers), and that
			// start's proof is given or not.
			r.b.wmu.Lock()
			r.b.uncertain = true
			r.b.wmu.Unlock()
			var calls atomic.Int32
			r.b.setGone(func(string) error {
				if calls.Add(1) == 2 && c.unproven {
					return instancectl.ErrGenUnproven
				}
				return nil
			})
			r.tick(t)
			if got := r.strays(); !slices.Equal(got, []string{"jobs"}) {
				t.Fatalf("strays %v, want jobs", got)
			}
			stray := r.b.lastWorker(t, "jobs")
			launches := r.b.launchCount("jobs")
			if launches != 2 {
				t.Fatalf("%d preparations, want the wake's and the restart's", launches)
			}

			// The restart's own proof: the unit is gone, the handle is not.
			r.clk.advance(sidecarRestartBase)
			r.tick(t)
			if n := r.b.launchCount("jobs"); n != launches {
				t.Fatalf("the worker was prepared %d times beside its lingering handle", n-launches)
			}
			if got := r.strays(); !slices.Equal(got, []string{"jobs"}) {
				t.Fatalf("strays %v after a proof with the handle lingering, want jobs kept", got)
			}
			// The tick's re-proof of the stray, twice.
			r.clk.advance(actStopTimeout)
			r.tick(t)
			r.tick(t)
			if n := r.b.launchCount("jobs"); n != launches {
				t.Fatalf("the worker was prepared %d times beside its lingering handle", n-launches)
			}
			if got := r.strays(); !slices.Equal(got, []string{"jobs"}) {
				t.Fatalf("strays %v after re-proofs with the handle lingering, want jobs kept", got)
			}

			stray.end()
			for i := 0; i < 4 && r.b.launchCount("jobs") == launches; i++ {
				r.clk.advance(sidecarRestartMax)
				r.tick(t)
			}
			if n := r.b.launchCount("jobs"); n != launches+1 {
				t.Fatalf("%d starts once the handle ended, want 1", n-launches)
			}
			if len(r.strays()) != 0 || r.b.alive() != 1 {
				t.Fatalf("strays %v, %d alive; want none and the new worker", r.strays(), r.b.alive())
			}
		})
	}
}

// [pf W1.10] The tick's arm for a resident whose replica has no lease
// signal (no watch runs): a loss found while its stop is already pending
// with a worker unproven re-proves that worker at once.
func TestRootfsWorkersStopAtLeaseLossUnwatched(t *testing.T) {
	shrinkResidentPoll(t, time.Hour)
	rt := residentRoute("shop.example.com")
	r := newWorkerRig(t, rt, "jobs", "mailer")
	r.a.residentLister = &fakeResidents{routes: []registry.Route{rt}}
	startResident(t, r.a, r.host)
	r.tick(t) // the first pass starts the declared workers
	if n := len(r.b.workers("jobs")) + len(r.b.workers("mailer")); n != 2 {
		t.Fatalf("%d workers started, want 2", n)
	}
	r.a.mu.Lock()
	watched := r.a.entries[r.host].ownerDone != nil
	r.a.mu.Unlock()
	if watched {
		t.Fatal("the rig's replica has a lease watch; this case needs none")
	}
	var stuck atomic.Bool
	stuck.Store(true)
	r.b.setGone(func(name string) error {
		if name == "mailer" && stuck.Load() {
			return instancectl.ErrGenUnproven
		}
		return nil
	})
	r.a.Bounce(r.host)
	waitFor(t, "the stop to be kept pending", r.pendingStop)
	if n := r.b.count("gone mailer"); n != 1 {
		t.Fatalf("%d proofs of mailer before the loss, want 1", n)
	}
	stuck.Store(false)
	r.b.lastRep().setErr(lease.ErrLost)
	r.a.rootfsTick()
	waitFor(t, "the tick to prove mailer at once", func() bool { return r.b.count("gone mailer") == 2 })
	waitFor(t, "the stray to go", func() bool { return len(r.strays()) == 0 })
	r.a.sweepOnce()
	waitFor(t, "the stop to finish", func() bool { return !r.a.hasEntry(r.host) })
	ev := r.b.events()
	if second, closed := index(ev, "gone mailer", index(ev, "gone mailer", 0)+1), index(ev, "close", 0); second < 0 || closed < second {
		t.Fatalf("order %v: the lease went before the stray's proof", ev)
	}
}

// [pf W1.14] The stray rule: a start of worker n of generation G is
// refused while any stray is of another generation or is named n; a stray
// of G with another name does not block it.
func TestWorkerGateStrayRule(t *testing.T) {
	stray := func(name string, gen uint64) *rootfsWorker { return &rootfsWorker{name: name, gen: gen} }
	for _, c := range []struct {
		strays []*rootfsWorker
		name   string
		gen    uint64
		refuse bool
	}{
		{nil, "jobs", 2, false},
		{[]*rootfsWorker{stray("mailer", 2)}, "jobs", 2, false},
		{[]*rootfsWorker{stray("jobs", 2)}, "jobs", 2, true},
		{[]*rootfsWorker{stray("mailer", 1)}, "jobs", 2, true},
		{[]*rootfsWorker{stray("jobs", 1)}, "jobs", 2, true},
		{[]*rootfsWorker{stray("mailer", 2), stray("cron", 1)}, "jobs", 2, true},
	} {
		e := &actEntry{strayRootfsWorkers: c.strays}
		err := workerStrayRuleLocked(e, c.gen, c.name)
		if (err != nil) != c.refuse || (err != nil && !errors.Is(err, errWorkerStray)) {
			var have []string
			for _, s := range c.strays {
				have = append(have, fmt.Sprintf("%s/%d", s.name, s.gen))
			}
			t.Errorf("start %s/%d beside strays %v: %v, want refused %v", c.name, c.gen, have, err, c.refuse)
		}
	}
}

// [pf W1.11] The one install point installs only on the host's own entry,
// for a worker still the entry's, while it is awake and owned (never
// waking: Paul's ruling, W1 round 2), and a resident only under its lease
// watch (or with a replica that has no lease signal, which the tick
// watches).
func TestRootfsWorkerInstallNeedsTheLeaseWatch(t *testing.T) {
	a := newTrackedService(t, Config{Bucket: "test-bucket"}, &fakeBackend{}, nil)
	signal := newOwnedRep(&fakeRep{}, time.Now().Add(time.Hour))
	t.Cleanup(func() { signal.timer.Stop() })
	lost := &fakeRep{}
	lost.setErr(lease.ErrLost)
	for _, c := range []struct {
		name    string
		rt      registry.Route
		state   actState
		rep     Rep
		watched bool
		other   bool // another entry is the host's
		install bool
	}{
		{"waking (no start inside doWake)", residentRoute("shop.example.com"), actWaking, signal, true, false, false},
		{"awake on demand", workerHost(), actAwake, &fakeRep{}, false, false, true},
		{"awake resident, watched", residentRoute("shop.example.com"), actAwake, signal, true, false, true},
		{"awake resident, no lease signal", residentRoute("shop.example.com"), actAwake, &fakeRep{}, false, false, true},
		{"awake resident, its watch not running", residentRoute("shop.example.com"), actAwake, signal, false, false, false},
		{"awake, the lease lost", workerHost(), actAwake, lost, false, false, false},
		{"stopping", workerHost(), actStopping, &fakeRep{}, false, false, false},
		{"not the host's entry", workerHost(), actAwake, &fakeRep{}, false, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := &actEntry{host: c.rt.Host, route: c.rt, state: c.state, rep: c.rep}
			if c.watched {
				e.ownerDone = make(chan struct{})
			}
			wk := &rootfsWorker{name: "jobs"}
			e.rootfsWorkers = map[string]*rootfsWorker{"jobs": wk}
			a.mu.Lock()
			a.entries[c.rt.Host] = e
			if c.other {
				a.entries[c.rt.Host] = &actEntry{host: c.rt.Host, route: c.rt, state: actAwake}
			}
			got := a.installRootfsWorkerLocked(e, wk, &fakeWorkerProc{name: "jobs"})
			delete(a.entries, c.rt.Host)
			a.mu.Unlock()
			if got != c.install || (wk.proc != nil) != c.install {
				t.Fatalf("installed %v (handle %v), want %v", got, wk.proc != nil, c.install)
			}
		})
	}
}

// shrinkWorkerBounds shrinks a worker start's bound and its proof's bound,
// and so workerStartLead. Not parallel: they are package vars.
func shrinkWorkerBounds(t *testing.T, start, proof time.Duration) {
	t.Helper()
	setKnob(t, &workerStartBound, start)
	setKnob(t, &workerProofBound, proof)
}

// [C7; Astra W1 r1 P1, r2 P2] Every worker is stopped and proven before
// the lease's safety deadline, a worker whose start is in flight included,
// and no worker start is admitted without the headroom to end on its bound
// and then be stopped and proven first: workerStartLead (start 30 s, proof
// 52 s, production values), read against the lease's SafeUntil as a
// release's is. Deterministic: the headroom is read on the rig's lease
// clock, which moves only when the test moves it; the drain and the start's
// answer happen when the test makes them, synchronised on channels; the
// lease's own deadline (100 s out on the real clock) and its timers never
// fire inside the test.
func TestRootfsWorkerStartsFitBeforeTheLeaseDeadline(t *testing.T) {
	const safe = 100 * time.Second

	// A restart admitted with 83 s left (the lead is 82 s), whose answer
	// takes its whole 30 s bound. A stop of the instance begins while it
	// is in flight. The other worker is proven at once, not behind the
	// start; the started one when its start ends; every proof begins early
	// enough to end, on its bound, before the deadline.
	t.Run("a delayed start in flight when the stop begins", func(t *testing.T) {
		r, rep := residentWorkerRigUntil(t, safe)
		until, err := rep().SafeUntil()
		if err != nil {
			t.Fatal(err)
		}
		if n := len(r.b.workers("jobs")) + len(r.b.workers("mailer")); n != 2 {
			t.Fatalf("%d workers started, want 2", n)
		}
		g := r.gen()
		r.b.lastWorker(t, "jobs").exit("exited", "1")
		r.tick(t)
		r.clk.advance(sidecarRestartBase)
		admitted := until.Add(-(workerStartLead() + time.Second))
		r.lease.set(admitted.Sub(r.lease.t0))
		block, entered := make(chan struct{}), make(chan string, 1)
		r.b.wmu.Lock()
		r.b.block, r.b.entered = block, entered
		r.b.wmu.Unlock()
		r.a.rootfsTick()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("the restart never reached root")
		}
		// The stop begins 8 s later, the start still in root.
		r.lease.set(admitted.Add(8 * time.Second).Sub(r.lease.t0))
		e := r.a.awakeEntry(r.host)
		if e == nil {
			t.Fatal("the instance is not awake")
		}
		r.a.residentLeaseShort(e, until.Sub(r.lease.now()))
		waitFor(t, "mailer's proof while jobs' start is still in root", func() bool { return r.b.count("proven mailer") == 1 })
		if index(r.b.events(), "returned jobs", 0) >= 0 {
			t.Fatal("jobs' start returned before the test let it")
		}
		// The start answers at its bound.
		r.lease.set(admitted.Add(workerStartBound).Sub(r.lease.t0))
		r.b.wmu.Lock()
		close(block)
		r.b.block = nil
		r.b.wmu.Unlock()
		waitFor(t, "the stop to finish", func() bool { return !r.a.hasEntry(r.host) })
		ev := r.b.events()
		returned := index(ev, "returned jobs", 0)
		if index(ev, "proven jobs", returned) < 0 {
			t.Fatalf("order %v: the started worker was not proven after its start ended", ev)
		}
		for _, name := range []string{"jobs", "mailer"} {
			for _, began := range r.b.stampsOf("gone " + name) {
				if began.Add(workerProofBound).After(until) {
					t.Errorf("a proof of %s began %s before the deadline, less than its %s bound", name, until.Sub(began), workerProofBound)
				}
			}
		}
		for _, at := range r.b.stampsOf(fmt.Sprintf("start jobs gen%d", g.N)) {
			if at.Add(workerStartLead()).After(until) {
				t.Errorf("a start of jobs was admitted %s before the deadline, inside the %s lead", until.Sub(at), workerStartLead())
			}
		}
		for _, p := range r.b.workers("jobs") {
			if !p.Exited() {
				t.Error("a jobs worker runs after the stop")
			}
		}
	})

	// A restart due with 80 s left (inside the 82 s lead) is not admitted:
	// root is asked nothing.
	t.Run("a restart without the headroom", func(t *testing.T) {
		r, rep := residentWorkerRigUntil(t, safe)
		until, err := rep().SafeUntil()
		if err != nil {
			t.Fatal(err)
		}
		r.b.lastWorker(t, "jobs").exit("exited", "1")
		r.tick(t)
		r.clk.advance(sidecarRestartBase)
		r.lease.set(until.Add(-(workerStartLead() - 2*time.Second)).Sub(r.lease.t0))
		r.tick(t)
		if n := len(r.b.workers("jobs")); n != 1 {
			t.Fatalf("root was asked for %d worker starts inside the lead", n-1)
		}
	})

	// The first start of a freshly woken instance asks the same.
	t.Run("a first start without the headroom", func(t *testing.T) {
		r, rep := residentWokenRig(t, safe)
		until, err := rep().SafeUntil()
		if err != nil {
			t.Fatal(err)
		}
		r.lease.set(until.Add(-(workerStartLead() - 2*time.Second)).Sub(r.lease.t0))
		r.tick(t)
		if n := len(r.b.workers("jobs")) + len(r.b.workers("mailer")); n != 0 {
			t.Fatalf("root was asked for %d worker starts inside the lead", n)
		}
	})

	// A start whose answer never comes ends on workerStartBound (shrunk to
	// 200 ms here, generous against the 5 s wait) and is proven gone.
	t.Run("a start response that never comes is bounded", func(t *testing.T) {
		shrinkWorkerBounds(t, 200*time.Millisecond, workerProofBound)
		r := newWorkerRig(t, workerHost(), "jobs")
		r.wake(t)
		r.b.lastWorker(t, "jobs").exit("exited", "1")
		r.tick(t)
		r.clk.advance(sidecarRestartBase)
		r.b.wmu.Lock()
		r.b.hang = true
		r.b.wmu.Unlock()
		r.a.rootfsTick()
		waitFor(t, "the bounded start to end and be proven", func() bool {
			ev := r.b.events()
			returned := index(ev, "returned jobs", 0)
			return returned >= 0 && index(ev, "proven jobs", returned) >= 0
		})
		if !entryAwake(r.a, r.host) {
			t.Fatal("web does not serve after its worker's start timed out")
		}
	})
}

// [Astra W1 r1 P2] A failed proof before a restart never adds a stray:
// the first one makes the exited worker's own handle a stray, once, and
// every later failure keeps that one stray and reschedules, counting no
// crash.
func TestRootfsWorkerFailedProofsKeepOneStray(t *testing.T) {
	r := newWorkerRig(t, workerHost(), "jobs")
	r.wake(t)
	r.b.lastWorker(t, "jobs").exit("exited", "1")
	r.tick(t)
	r.b.setGone(func(string) error { return instancectl.ErrGenUnproven })
	// Each round is past the restart's 2 s backoff and inside the stray's
	// actStopTimeout, so every failed proof is the restart's own.
	for i := 0; i < 8; i++ {
		r.clk.advance(3 * time.Second)
		r.tick(t)
		if got := r.strays(); len(got) != 1 {
			t.Fatalf("after %d failed proofs: strays %v, want the one", i+1, got)
		}
	}
	if n := r.b.launchCount("jobs"); n != 1 {
		t.Fatalf("%d starts beside an unproven worker", n-1)
	}
	if got := r.a.RootfsWorkers(r.host); len(got) != 1 || got[0].Restarts != 1 {
		t.Fatalf("report %+v: proof retries counted as crashes", got)
	}
	r.b.setGone(nil)
	for i := 0; i < 3 && r.b.launchCount("jobs") == 1; i++ {
		r.clk.advance(sidecarRestartMax)
		r.tick(t)
	}
	if n := r.b.launchCount("jobs"); n != 2 || len(r.strays()) != 0 {
		t.Fatalf("after the proof: %d starts, strays %v; want 1 and none", n-1, r.strays())
	}
}

// [Astra W1 r1 P2] Each launch that fails (not a refusal) is one crash:
// the backoff doubles and the count rises once per failure, C10 is
// reached, whether its proof is given at once or the failure leaves a
// stray, and the stray's proof retries count no more.
func TestRootfsWorkerFailedStartsCountOnce(t *testing.T) {
	// restartAfter ticks second by second until jobs is asked again and
	// answers the wait.
	restartAfter := func(t *testing.T, r *workerRig) time.Duration {
		t.Helper()
		from, n := r.clk.now(), r.b.launchCount("jobs")
		for r.b.launchCount("jobs") == n {
			if r.clk.now().Sub(from) > 3*time.Minute {
				t.Fatal("no restart within 3m")
			}
			r.clk.advance(time.Second)
			r.tick(t)
		}
		return r.clk.now().Sub(from)
	}
	t.Run("proven at once", func(t *testing.T) {
		r := newWorkerRig(t, workerHost(), "jobs")
		r.wake(t)
		r.b.wmu.Lock()
		r.b.failStarts = 6
		r.b.wmu.Unlock()
		r.b.lastWorker(t, "jobs").exit("exited", "1")
		r.tick(t) // the exit: one crash, 2 s
		for i, want := range []time.Duration{2, 4, 8, 16, 32, 60} {
			if got := restartAfter(t, r); got != want*time.Second {
				t.Errorf("start %d: asked after %s, want %s", i+1, got, want*time.Second)
			}
			if got := r.a.RootfsWorkers(r.host); len(got) != 1 || got[0].Restarts != i+2 {
				t.Errorf("after failed start %d: report %+v, want %d restarts", i+1, got, i+2)
			}
		}
		if n := len(r.sink.with(fmt.Sprintf(rolloutwords.EventWorkerCrashLoop, "jobs"))); n != 1 {
			t.Errorf("RFS-3-C10 emitted %d times, want once", n)
		}
		if len(r.strays()) != 0 {
			t.Errorf("strays %v for failures proven at once", r.strays())
		}
	})
	t.Run("left as a stray", func(t *testing.T) {
		r := newWorkerRig(t, workerHost(), "jobs")
		r.wake(t)
		r.b.lastWorker(t, "jobs").exit("exited", "1")
		r.tick(t)
		// The restart's own proof of the exited handle passes; its start
		// fails with a handle whose proof does not, and stays failing.
		var calls atomic.Int32
		r.b.setGone(func(string) error {
			if calls.Add(1) >= 2 {
				return instancectl.ErrGenUnproven
			}
			return nil
		})
		r.b.wmu.Lock()
		r.b.failStarts = 1
		r.b.wmu.Unlock()
		if got := restartAfter(t, r); got != 2*time.Second {
			t.Errorf("first restart after %s, want 2s", got)
		}
		if got := r.a.RootfsWorkers(r.host); len(got) != 1 || got[0].Restarts != 2 {
			t.Fatalf("after the failed start: report %+v, want 2 restarts", got)
		}
		// The restart's own proofs fail (each round past its backoff,
		// inside the stray's actStopTimeout), then the tick's re-proofs.
		for i := 0; i < 4; i++ {
			r.clk.advance(5 * time.Second)
			r.tick(t)
		}
		for i := 0; i < 2; i++ {
			r.clk.advance(sidecarRestartMax)
			r.tick(t)
		}
		if got := r.a.RootfsWorkers(r.host); len(got) != 1 || got[0].Restarts != 2 {
			t.Fatalf("proof retries counted as crashes: report %+v", got)
		}
		if got := r.strays(); len(got) != 1 {
			t.Fatalf("strays %v, want the one failed start", got)
		}
		// Proven: the next start comes after the backoff the failure set
		// (4 s), not the first exit's.
		r.b.setGone(nil)
		r.clk.advance(sidecarRestartMax)
		r.tick(t) // the stray's proof
		if got := restartAfter(t, r); got > 4*time.Second {
			t.Errorf("restart after the proof took %s", got)
		}
	})
}

// [Astra W1 r3 P2] A declaration the tick has not started yet cannot be
// running: a stop, Shutdown or a lost lease before the first tick forgets
// it with no request to root, makes no stray, holds nothing pending, and
// the lease is released, though every worker stop root would answer fails.
// A worker that did start still needs its proof.
func TestRootfsWorkerPendingNeedsNoProof(t *testing.T) {
	failAll := func(string) error { return instancectl.ErrGenUnproven }
	noWorkerAsked := func(t *testing.T, r *workerRig) {
		t.Helper()
		for _, ev := range r.b.events() {
			if strings.HasPrefix(ev, "gone ") || strings.HasPrefix(ev, "start jobs") || strings.HasPrefix(ev, "start mailer") {
				t.Fatalf("root was asked about a worker never started: %v", r.b.events())
			}
		}
		if index(r.b.events(), "close", 0) < 0 {
			t.Fatalf("the lease was not released: %v", r.b.events())
		}
	}
	t.Run("a bounce", func(t *testing.T) {
		r := newWorkerRig(t, workerHost(), "jobs", "mailer")
		r.wakeOnly(t)
		r.b.setGone(failAll)
		r.a.Bounce(r.host)
		waitFor(t, "the stop to finish", func() bool { return !r.a.hasEntry(r.host) })
		noWorkerAsked(t, r)
	})
	t.Run("Shutdown", func(t *testing.T) {
		logs := captureLogLines(t)
		r := newWorkerRig(t, workerHost(), "jobs", "mailer")
		r.wakeOnly(t)
		r.b.setGone(failAll)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		r.a.Shutdown(ctx)
		if r.a.hasEntry(r.host) {
			t.Fatal("Shutdown kept the entry")
		}
		noWorkerAsked(t, r)
		if n := logs.matching("worker(s) not proven stopped"); n != 0 {
			t.Fatalf("the exit report names %d never-started workers; logs:\n%s", n, logs)
		}
	})
	t.Run("the lease lost", func(t *testing.T) {
		r, rep := residentWokenRig(t, time.Hour)
		r.b.setGone(failAll)
		rep().lose(lease.ErrLost)
		waitFor(t, "the loss's stop to finish", func() bool { return !r.a.hasEntry(r.host) })
		noWorkerAsked(t, r)
	})
	t.Run("a started worker keeps its proof", func(t *testing.T) {
		r := newWorkerRig(t, workerHost(), "jobs")
		r.wake(t)
		r.b.setGone(failAll)
		r.a.Bounce(r.host)
		waitFor(t, "the stop to be kept pending", r.pendingStop)
		if got := r.strays(); !slices.Equal(got, []string{"jobs"}) {
			t.Fatalf("strays %v, want the started jobs", got)
		}
		r.b.setGone(nil)
	})
}

// The rootfs launch fixture's worker seams: the real backend's, over the
// rig's own row, as its other seams are.
func (b *rootfsLaunch) LaunchRootfsWorker(ctx context.Context, _ registry.Route, name string, g Gen, web Proc) (Proc, error) {
	return b.eb.LaunchRootfsWorker(ctx, b.rt, name, g, web)
}

func (b *rootfsLaunch) RootfsWorkerGone(ctx context.Context, _ registry.Route, name string) error {
	return b.eb.RootfsWorkerGone(ctx, b.rt, name)
}

func (b *rootfsLaunch) removeRootfsWorkerFiles(_ registry.Route, name string) {
	b.eb.removeRootfsWorkerFiles(b.rt, name)
}

// StartRootfsWorker makes the worker's unit active and populated, as root
// starting it would; its stop (StopRootfs) empties it.
func (c *stagedRootfsCtl) StartRootfsWorker(ctx context.Context, host, name string, max int64, img instancectl.StagedImage) (instancectl.StartResponse, error) {
	if _, err := c.fakeControl.StartRootfsWorker(ctx, host, name, max, img); err != nil {
		return instancectl.StartResponse{Unit: instancectl.WorkerUnitName(host, name), Sandbox: "systemd", InvocationID: ""}, err
	}
	c.umu.Lock()
	defer c.umu.Unlock()
	c.workerStarts++
	inv := fmt.Sprintf("winv-%s-%d", name, c.workerStarts)
	c.units[instancectl.WorkerUnitName(host, name)] = [3]string{"active", inv, "populated"}
	return instancectl.StartResponse{Unit: instancectl.WorkerUnitName(host, name), Sandbox: "systemd", InvocationID: inv}, nil
}
