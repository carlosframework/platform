package activator

// Rootfs apps Plan 3, Group W, Task W2: a rootfs row's workers handed over
// at an overlap swap's step 8 (spec §5.2, §5.4), under Paul's ruling that
// only the tick starts a worker: the retiring generation's workers are
// stopped and proven gone, then the switched generation's set is
// registered as pending, and the tick starts it through workerGate. Two
// generations' workers never run at once. The ordering tests drive the
// real Service.Swap over the swap fake with W1b's fake worker verbs
// sharing its order log, on a fake clock; the production-wired witnesses
// drive the real ExecBackend over fakeControl. Not parallel: several
// capture the standard logger.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// relWorkerBackend is relSwapBackend with W1b's fake worker verbs; the
// verbs record into the same order log ("start <name> gen<N>" once a
// start passed its gate, "gone <name>", "proven <name>", "files <name>").
type relWorkerBackend struct {
	*relSwapBackend
	w *fakeWorkerBackend
}

func (b *relWorkerBackend) LaunchRootfsWorker(ctx context.Context, rt registry.Route, name string, g Gen, web Proc) (Proc, error) {
	return b.w.LaunchRootfsWorker(ctx, rt, name, g, web)
}

func (b *relWorkerBackend) RootfsWorkerGone(ctx context.Context, rt registry.Route, name string) error {
	return b.w.RootfsWorkerGone(ctx, rt, name)
}

func (b *relWorkerBackend) removeRootfsWorkerFiles(rt registry.Route, name string) {
	b.w.removeRootfsWorkerFiles(rt, name)
}

var (
	_ RootfsWorkerBackend = (*relWorkerBackend)(nil)
	_ SwapBackend         = (*relWorkerBackend)(nil)
	_ ReleaseBackend      = (*relWorkerBackend)(nil)
)

// handoverFixture is relSwapFixture over relWorkerBackend: the rootfs
// incumbent (v1) runs gen 1's workers, registered as a handover registers
// a set and started by the tick; v2 declares the same workers and no
// release unless the test says otherwise.
type handoverFixture struct {
	*relSwapFixture
	w       *fakeWorkerBackend
	workers []string
}

// workerProcs is a build declaring web and workers.
func workerProcs(workers ...string) map[string]release.Process {
	procs := map[string]release.Process{release.ProcessWeb: {Command: []string{"/app/serve"}}}
	for _, w := range workers {
		procs[w] = release.Process{Command: []string{"/app/" + w}}
	}
	return procs
}

func newHandoverFixture(t *testing.T, workers ...string) *handoverFixture {
	t.Helper()
	h := newHandoverFixtureDeclared(t, workers...)
	h.tick(t)
	for _, n := range workers {
		if got := h.w.count(fmt.Sprintf("start %s gen%d", n, h.incumbent.N)); got != 1 {
			t.Fatalf("gen 1's %s started %d times, want once; order %v", n, got, h.b.events())
		}
	}
	return h
}

// newHandoverFixtureDeclared is newHandoverFixture before the tick: gen
// 1's set is registered and none of it has started.
func newHandoverFixtureDeclared(t *testing.T, workers ...string) *handoverFixture {
	t.Helper()
	f := newRelSwapFixture(t, true)
	armRootfsForTest(f.a)
	w := &fakeWorkerBackend{killBackend: &killBackend{fakeBackend: f.rb.fakeBackend}}
	f.a.backend = &relWorkerBackend{relSwapBackend: f.rb, w: w}
	f.a.genHealth = func(_ context.Context, g Gen) error {
		f.b.record(fmt.Sprintf("health:%d", g.N))
		return nil
	}
	f.rb.rmu.Lock()
	f.rb.procs["v1"], f.rb.procs["v2"] = workerProcs(workers...), workerProcs(workers...)
	f.rb.rmu.Unlock()
	// The incumbent names a whole staged build, as a rootfs generation does.
	f.a.mu.Lock()
	e := f.a.entries[f.host]
	e.gen.Digest = "aa11"
	f.incumbent = e.gen
	f.a.mu.Unlock()
	h := &handoverFixture{relSwapFixture: f, w: w, workers: workers}
	t.Cleanup(func() {
		w.setGone(nil)
		f.clk.advance(actStopTimeout + time.Second)
	})
	// Gen 1's set: registered as a handover registers one (nothing old
	// to stop); the tick starts it.
	f.a.handOverRootfsWorkers(e)
	return h
}

// tick runs one resident tick and waits until no worker start or proof is
// in flight.
func (h *handoverFixture) tick(t *testing.T) {
	t.Helper()
	tickWorkers(t, h.a, h.host)
}

func tickWorkers(t *testing.T, a *Service, host string) {
	t.Helper()
	a.rootfsTick()
	waitFor(t, "the tick's worker starts and proofs", func() bool { return workersSettled(a, host) })
}

func workersSettled(a *Service, host string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	e := a.entries[host]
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

// strayNames is host's strays by name and generation.
func strayNames(a *Service, host string) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []string
	if e := a.entries[host]; e != nil {
		for _, s := range e.strayRootfsWorkers {
			out = append(out, fmt.Sprintf("%s gen%d", s.name, s.gen))
		}
	}
	return out
}

// registered is host's workers as "<name> gen<N> pending|started".
func registered(a *Service, host string) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []string
	if e := a.entries[host]; e != nil {
		for _, n := range sortedWorkerNames(e.rootfsWorkers) {
			wk := e.rootfsWorkers[n]
			state := "started"
			if wk.pending {
				state = "pending"
			}
			out = append(out, fmt.Sprintf("%s gen%d %s", n, wk.gen, state))
		}
	}
	return out
}

// startsOf is the positions of every worker start of generation n.
func startsOf(ev []string, n uint64) []int {
	var out []int
	suffix := fmt.Sprintf(" gen%d", n)
	for i, e := range ev {
		if strings.HasPrefix(e, "start ") && strings.HasSuffix(e, suffix) {
			out = append(out, i)
		}
	}
	return out
}

// neverTwoSets fails t unless, in the order log ev, every start of
// generation g2's workers follows the successor's health check and the
// switch to it, and the proof of every gen-1 worker's last start: no
// gen-2 worker ran beside a gen-1 one. It answers the first gen-2 start.
func neverTwoSets(t *testing.T, ev []string, g1, g2 uint64, workers []string) int {
	t.Helper()
	g2s := startsOf(ev, g2)
	if len(g2s) == 0 {
		t.Fatalf("no worker of generation %d started; order %v", g2, ev)
	}
	first := g2s[0]
	health, sw := index(ev, fmt.Sprintf("health:%d", g2), 0), index(ev, fmt.Sprintf("switch:%d", g2), 0)
	if health < 0 || sw < health || first < sw {
		t.Errorf("generation %d's first worker start (%d) does not follow its health (%d) and switch (%d); order %v", g2, first, health, sw, ev)
	}
	for _, n := range workers {
		last := lastWithPrefix(ev, fmt.Sprintf("start %s gen%d", n, g1))
		if last < 0 {
			t.Fatalf("gen 1's %s never started; order %v", n, ev)
		}
		proven := index(ev, "proven "+n, last)
		if proven < 0 || proven > first {
			t.Errorf("generation %d's first worker start (%d) precedes the proof of gen 1's %s (%d): two worker sets ran at once; order %v", g2, first, n, proven, ev)
		}
	}
	return first
}

// W2 rules 1 and 2 [pf W1.14, W2.4], with Paul's ruling (addendum): the
// handover stops and proves gen 1's set, registers gen 2's and launches
// nothing; the tick starts gen 2's after the successor's health and every
// gen-1 proof; with a gen-1 worker unproven, no gen-2 worker starts by any
// path until a tick proves it, and then the tick starts the set. Ticks
// race the swap in the last two cases (run under -race).
func TestOverlapHandsOverWorkersNeverTwoSets(t *testing.T) {
	t.Run("the handover registers, the tick starts", func(t *testing.T) {
		h := newHandoverFixture(t, "jobs", "mailer")
		g1 := h.incumbent.N
		res := h.a.Swap(context.Background(), h.attempt(ModeOverlap), h.newest)
		if res.Outcome != SwapDone {
			t.Fatalf("Swap = %+v", res)
		}
		g2 := res.Gen.N
		ev := h.b.events()
		if n := len(startsOf(ev, g2)); n != 0 {
			t.Fatalf("the swap started %d gen-2 workers; the tick alone starts them; order %v", n, ev)
		}
		for _, n := range h.workers {
			if c := h.w.launchCount(n); c != 1 {
				t.Errorf("%s was prepared %d times by the swap (gen 1's once); the handover launches nothing", n, c)
			}
			if !h.w.lastWorker(t, n).Exited() {
				t.Errorf("gen 1's %s still runs after the handover", n)
			}
		}
		want := []string{fmt.Sprintf("jobs gen%d pending", g2), fmt.Sprintf("mailer gen%d pending", g2)}
		if got := registered(h.a, h.host); !slices.Equal(got, want) {
			t.Fatalf("registered %v after the swap, want %v", got, want)
		}
		if s := strayNames(h.a, h.host); len(s) != 0 {
			t.Fatalf("strays %v after a proven handover", s)
		}
		h.tick(t)
		ev = h.b.events()
		neverTwoSets(t, ev, g1, g2, h.workers)
		want = []string{fmt.Sprintf("jobs gen%d started", g2), fmt.Sprintf("mailer gen%d started", g2)}
		if got := registered(h.a, h.host); !slices.Equal(got, want) {
			t.Fatalf("registered %v after the tick, want %v", got, want)
		}
		if n := h.w.alive(); n != 2 {
			t.Fatalf("%d workers alive, want gen 2's two", n)
		}
	})
	t.Run("ticks racing the swap", func(t *testing.T) {
		h := newHandoverFixture(t, "jobs", "mailer")
		g1 := h.incumbent.N
		stop := raceTicks(h.a)
		res := h.a.Swap(context.Background(), h.attempt(ModeOverlap), h.newest)
		stop()
		if res.Outcome != SwapDone {
			t.Fatalf("Swap = %+v", res)
		}
		h.tick(t)
		neverTwoSets(t, h.b.events(), g1, res.Gen.N, h.workers)
		if n := h.w.alive(); n != 2 {
			t.Fatalf("%d workers alive, want gen 2's two", n)
		}
	})
	t.Run("one gen-1 worker unproven", func(t *testing.T) {
		h := newHandoverFixture(t, "jobs", "mailer")
		g1 := h.incumbent.N
		h.w.setGone(func(name string) error {
			if name == "mailer" {
				return errors.New("instance control: 502: stop: termination unproven")
			}
			return nil
		})
		stop := raceTicks(h.a)
		res := h.a.Swap(context.Background(), h.attempt(ModeOverlap), h.newest)
		stop()
		if res.Outcome != SwapDone {
			t.Fatalf("Swap = %+v", res)
		}
		g2 := res.Gen.N
		if s := strayNames(h.a, h.host); !slices.Equal(s, []string{fmt.Sprintf("mailer gen%d", g1)}) {
			t.Fatalf("strays %v, want gen 1's mailer", s)
		}
		// Ticks inside the stray's retry pace: still no gen-2 worker, by
		// any path.
		for range 3 {
			h.clk.advance(time.Second)
			h.tick(t)
		}
		if n := len(startsOf(h.b.events(), g2)); n != 0 {
			t.Fatalf("%d gen-2 workers started beside gen 1's unproven mailer; order %v", n, h.b.events())
		}
		// The stray's proof, by the tick; then the tick starts gen 2's set.
		h.w.setGone(nil)
		h.clk.advance(actStopTimeout)
		for i := 0; len(startsOf(h.b.events(), g2)) < 2; i++ {
			if i == 5 {
				t.Fatalf("gen 2's set did not start after the stray's proof; order %v", h.b.events())
			}
			h.clk.advance(sidecarRestartBase)
			h.tick(t)
		}
		ev := h.b.events()
		first := neverTwoSets(t, ev, g1, g2, h.workers)
		if last := lastWithPrefix(ev, "proven mailer"); last > first {
			t.Errorf("a gen-2 start (%d) preceded the stray's last proof (%d); order %v", first, last, ev)
		}
		if s := strayNames(h.a, h.host); len(s) != 0 {
			t.Fatalf("strays %v after the proof", s)
		}
	})
}

// A retiring worker is the handover's alone: one that exits after the
// switch, before step 8 (here while the retiring generation drains), is
// neither noted as a crash (no RFS-3-C09) nor restarted by the tick.
func TestRetiringWorkerIsNotSupervised(t *testing.T) {
	h := newHandoverFixture(t, "jobs")
	jobs := h.w.lastWorker(t, "jobs")
	incumbent := h.b.lastProc()
	incumbent.mu.Lock()
	incumbent.onStopEnter = func() {
		jobs.exit("exited", "1")
		h.clk.advance(sidecarRestartMax)
		tickWorkers(t, h.a, h.host)
		h.clk.advance(sidecarRestartMax)
		tickWorkers(t, h.a, h.host)
	}
	incumbent.mu.Unlock()
	res := h.a.Swap(context.Background(), h.attempt(ModeOverlap), h.newest)
	if res.Outcome != SwapDone {
		t.Fatalf("Swap = %+v", res)
	}
	if !incumbent.isStopped() {
		t.Fatal("the retiring generation was not stopped: the hook never ran")
	}
	if n := h.w.launchCount("jobs"); n != 1 {
		t.Fatalf("jobs was prepared %d times by the swap; the retiring one must not be restarted", n)
	}
	if n := eventsLike(h.sink.msgs(), "worker jobs exited"); n != 0 {
		t.Fatalf("a retiring worker's exit was reported %d times: %q", n, h.sink.msgs())
	}
	h.tick(t)
	if n := len(startsOf(h.b.events(), res.Gen.N)); n != 1 {
		t.Fatalf("gen 2's jobs started %d times, want once; order %v", n, h.b.events())
	}
}

// A gen-1 set registered but never started (the swap came before the
// tick's first pass) ran nothing, so the handover forgets it without
// asking root (W1's pending rule, on an awake entry), even when every
// proof would fail, and registers gen 2's set.
func TestHandoverOfANeverStartedSet(t *testing.T) {
	h := newHandoverFixtureDeclared(t, "jobs", "mailer")
	h.w.setGone(func(string) error { return errors.New("instance control: 502: stop: termination unproven") })
	res := h.a.Swap(context.Background(), h.attempt(ModeOverlap), h.newest)
	if res.Outcome != SwapDone {
		t.Fatalf("Swap = %+v", res)
	}
	for _, ev := range h.b.events() {
		if strings.HasPrefix(ev, "gone ") || strings.HasPrefix(ev, "start ") {
			t.Fatalf("root was asked %q for a set that never started; order %v", ev, h.b.events())
		}
	}
	if s := strayNames(h.a, h.host); len(s) != 0 {
		t.Fatalf("strays %v from a set that never started", s)
	}
	want := []string{fmt.Sprintf("jobs gen%d pending", res.Gen.N), fmt.Sprintf("mailer gen%d pending", res.Gen.N)}
	if got := registered(h.a, h.host); !slices.Equal(got, want) {
		t.Fatalf("registered %v, want %v", got, want)
	}
	h.tick(t)
	if n := len(startsOf(h.b.events(), res.Gen.N)); n != 2 {
		t.Fatalf("gen 2's set started %d workers, want 2; order %v", n, h.b.events())
	}
}

// W2 rule 4 (addendum): an old worker's start in flight when step 8 runs
// is waited for (startDone), then proven gone, before the new set is
// registered; root's answer to the start never lands after the proof.
func TestHandoverWaitsForAnOldStart(t *testing.T) {
	h := newHandoverFixture(t, "jobs")
	g1 := h.incumbent.N
	// Gen 1's jobs exits; the tick notes it, and its restart is held in
	// root once it passed its gate.
	h.w.lastWorker(t, "jobs").exit("exited", "1")
	h.tick(t)
	block, entered := make(chan struct{}), make(chan string, 1)
	h.w.wmu.Lock()
	h.w.block, h.w.entered = block, entered
	h.w.wmu.Unlock()
	h.clk.advance(sidecarRestartMax)
	h.a.rootfsTick()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("gen 1's restart never reached root")
	}
	h.w.wmu.Lock()
	h.w.block, h.w.entered = nil, nil
	h.w.wmu.Unlock()
	ch := h.swapAsync(h.attempt(ModeOverlap))
	waitFor(t, "the switch", func() bool { return lastWithPrefix(h.b.events(), "switch:") >= 0 })
	time.Sleep(50 * time.Millisecond)
	if p, sw := lastWithPrefix(h.b.events(), "gone jobs"), lastWithPrefix(h.b.events(), "switch:"); p > sw {
		t.Fatalf("the handover asked root to prove jobs (%d) while its start was in flight; order %v", p, h.b.events())
	}
	close(block)
	res := waitSwap(t, ch)
	if res.Outcome != SwapDone {
		t.Fatalf("Swap = %+v", res)
	}
	h.tick(t)
	ev := h.b.events()
	returned := index(ev, "returned jobs", lastWithPrefix(ev, "switch:"))
	proven := index(ev, "proven jobs", returned)
	if returned < 0 || proven < 0 {
		t.Fatalf("the held start's return (%d) and a later proof (%d); order %v", returned, proven, ev)
	}
	neverTwoSets(t, ev, g1, res.Gen.N, h.workers)
	if n := h.w.alive(); n != 1 {
		t.Fatalf("%d workers alive, want gen 2's jobs alone", n)
	}
}

// raceTicks runs the resident tick in a loop until the returned stop is
// called, as the 2 s ticker would, far faster.
func raceTicks(a *Service) (stop func()) {
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-done:
				return
			default:
			}
			a.rootfsTick()
			time.Sleep(200 * time.Microsecond)
		}
	}()
	return func() { close(done); wg.Wait() }
}

// [pf W1.19] The retiring set's pins are the workers' own builds: after
// dropMember of gen 1, the generations file on disk still names v1 while
// gen 1's mailer is a stray, and stops naming it once the stray is proven
// (published by the next start).
func TestRetiringWorkersStayPinnedAfterDropMember(t *testing.T) {
	h := newHandoverFixture(t, "jobs", "mailer")
	h.w.setGone(func(name string) error {
		if name == "mailer" {
			return errors.New("instance control: 502: stop: termination unproven")
		}
		return nil
	})
	res := h.a.Swap(context.Background(), h.attempt(ModeOverlap), h.newest)
	if res.Outcome != SwapDone {
		t.Fatalf("Swap = %+v", res)
	}
	if _, members := h.a.genStateForTest(h.host); len(members) != 0 {
		t.Fatalf("members %v: the retiring generation was not dropped", members)
	}
	if !pinnedSettled(t, h.a, h.host, "v1") {
		t.Fatal("the generations file stopped naming v1 while gen 1's mailer is a stray")
	}
	h.w.setGone(nil)
	h.clk.advance(actStopTimeout)
	for i := 0; len(startsOf(h.b.events(), res.Gen.N)) < 2; i++ {
		if i == 5 {
			t.Fatalf("gen 2's set did not start; order %v", h.b.events())
		}
		h.clk.advance(sidecarRestartBase)
		h.tick(t)
	}
	if pinnedSettled(t, h.a, h.host, "v1") {
		t.Fatal("the generations file still names v1 after gen 1's last worker was proven")
	}
	if !pinnedSettled(t, h.a, h.host, "v2") {
		t.Fatal("the generations file does not name v2")
	}
}

// [pf W2.3] A hold swap stops the entry, which stops and proves gen 1's
// workers first (W1b's stop-first), and its pinned wake registers gen 2's,
// which the tick starts: never both.
func TestHoldSwapStopsThenStartsWorkers(t *testing.T) {
	h := newHandoverFixture(t, "jobs", "mailer")
	ownedWakeLeases(h.b.fakeBackend)
	g1 := h.incumbent.N
	res := waitSwap(t, h.swapAsync(h.attempt(ModeHold)))
	if res.Outcome != SwapDone {
		t.Fatalf("the hold = %+v", res)
	}
	g2 := res.Gen.N
	ev := h.b.events()
	web := lastWithPrefix(ev, "startGen:")
	for _, n := range h.workers {
		last := lastWithPrefix(ev, fmt.Sprintf("start %s gen%d", n, g1))
		if p := index(ev, "proven "+n, last); p < 0 || web < 0 || p > web {
			t.Errorf("gen 1's %s proven at %d, the pinned wake's web started at %d; want the proof first; order %v", n, p, web, ev)
		}
	}
	if n := len(startsOf(ev, g2)); n != 0 {
		t.Fatalf("%d gen-2 workers started inside the pinned wake; order %v", n, ev)
	}
	tickWorkers(t, h.a, h.host)
	ev = h.b.events()
	first := startsOf(ev, g2)
	if len(first) != 2 {
		t.Fatalf("gen 2's workers started %d times after the tick, want 2; order %v", len(first), ev)
	}
	for _, n := range h.workers {
		last := lastWithPrefix(ev, fmt.Sprintf("start %s gen%d", n, g1))
		if p := index(ev, "proven "+n, last); p < 0 || p > first[0] {
			t.Errorf("a gen-2 worker started (%d) before gen 1's %s was proven (%d); order %v", first[0], n, p, ev)
		}
	}
	if n := h.w.alive(); n != 2 {
		t.Fatalf("%d workers alive, want gen 2's two", n)
	}
}

// R3's conditional test, written by W as the group that landed second [pf
// W0.1, W2.2]: a cold wake whose release ends in lease loss, refusal or
// failure starts no worker of B (it never reaches an awake entry of B, so
// the tick never starts B's set), and an overlap whose release fails is
// never admitted, so step 8 never runs and gen 1's workers are untouched.
func TestNoWorkerAfterAFailedRelease(t *testing.T) {
	// coldWorkers is the wake release rig with the worker verbs: B (v2)
	// declares a release and jobs, A (v1) declares mailer.
	coldWorkers := func(t *testing.T) (*wakeRelRig, *fakeWorkerBackend) {
		r := newWakeRelRig(t)
		w := &fakeWorkerBackend{killBackend: &killBackend{fakeBackend: r.b.fakeBackend}}
		r.a.backend = &wakeWorkerBackend{wakeRelBackend: r.b, w: w}
		procs := releaseDeclared()
		procs["jobs"] = release.Process{Command: []string{"/app/jobs"}}
		r.b.rmu.Lock()
		r.b.procs["v2"], r.b.procs["v1"] = procs, workerProcs("mailer")
		r.b.rmu.Unlock()
		return r, w
	}
	noneOfB := func(t *testing.T, r *wakeRelRig, w *fakeWorkerBackend) {
		t.Helper()
		for range 3 {
			r.clk.advance(sidecarRestartBase)
			tickWorkers(t, r.a, r.rt.Host)
		}
		if n := w.launchCount("jobs"); n != 0 {
			t.Fatalf("B's jobs was prepared %d times after its release ended badly", n)
		}
		r.a.mu.Lock()
		defer r.a.mu.Unlock()
		if e := r.a.entries[r.rt.Host]; e != nil && e.rootfsWorkers["jobs"] != nil {
			t.Fatal("B's jobs is registered after its release ended badly")
		}
	}
	t.Run("a cold wake's lease lost", func(t *testing.T) {
		r, w := coldWorkers(t)
		ch := r.wake(r.a)
		u := r.nextUnit(t)
		l := r.b.lastLease()
		until, _ := l.SafeUntil()
		l.lose(lease.ErrLost)
		coldReleaseCancelled(t, r, u, until, waitErr(t, ch))
		noneOfB(t, r, w)
	})
	t.Run("a cold wake's release refused", func(t *testing.T) {
		r, w := coldWorkers(t)
		r.b.rmu.Lock()
		r.b.onRead = func(release.StagedIdentity) {
			if r.b.acquireCount() > 0 {
				raiseFence(r.a, r.rt.Host)
			}
		}
		r.b.rmu.Unlock()
		if err := waitErr(t, r.wake(r.a)); err == nil || verdictOf(err) != gateNoOwnership {
			t.Fatalf("the wake = %v, want a NoOwnership refusal", err)
		}
		r.noUnit(t, "a fenced wake")
		noneOfB(t, r, w)
	})
	t.Run("a cold wake's release failed", func(t *testing.T) {
		r, w := coldWorkers(t)
		ch := r.wake(r.a)
		r.nextUnit(t).done("exited", "1", "exit-code")
		if err := waitErr(t, ch); err != nil {
			t.Fatalf("the waiting request was not served by the good build: %v", err)
		}
		if g, ok := r.a.Current(r.rt.Host); !ok || g.Build != "v1" {
			t.Fatalf("Current = %+v %v, want A serving", g, ok)
		}
		noneOfB(t, r, w)
		// The tick does start A's own set: B's absence is not a dead tick.
		if n := w.launchCount("mailer"); n != 1 {
			t.Fatalf("A's mailer was prepared %d times, want once by the tick", n)
		}
	})
	t.Run("an overlap's release failed", func(t *testing.T) {
		h := newHandoverFixture(t, "jobs")
		procs := releaseDeclared()
		procs["jobs"] = release.Process{Command: []string{"/app/jobs"}}
		h.rb.rmu.Lock()
		h.rb.procs["v2"] = procs
		h.rb.rmu.Unlock()
		before := len(h.b.events())
		g1 := h.w.lastWorker(t, "jobs")
		ch := h.swapAsync(h.attempt(ModeOverlap))
		h.nextUnit(t).done("1", "1", "exit-code")
		if res := waitSwap(t, ch); res.Outcome != SwapFailed {
			t.Fatalf("Swap = %+v, want failed", res)
		}
		for range 3 {
			h.clk.advance(sidecarRestartBase)
			h.tick(t)
		}
		for _, ev := range h.b.events()[before:] {
			if strings.HasPrefix(ev, "start jobs") || strings.HasPrefix(ev, "gone jobs") || strings.HasPrefix(ev, "switch:") {
				t.Fatalf("after a failed release: %q; order %v", ev, h.b.events()[before:])
			}
		}
		if g1.Exited() || h.w.launchCount("jobs") != 1 {
			t.Fatalf("gen 1's jobs was touched (exited %v, prepared %d times)", g1.Exited(), h.w.launchCount("jobs"))
		}
		if got, want := registered(h.a, h.host), []string{fmt.Sprintf("jobs gen%d started", h.incumbent.N)}; !slices.Equal(got, want) {
			t.Fatalf("registered %v, want %v", got, want)
		}
	})
}

// wakeWorkerBackend is wakeRelBackend with W1b's fake worker verbs, sharing
// its order log.
type wakeWorkerBackend struct {
	*wakeRelBackend
	w *fakeWorkerBackend
}

func (b *wakeWorkerBackend) LaunchRootfsWorker(ctx context.Context, rt registry.Route, name string, g Gen, web Proc) (Proc, error) {
	return b.w.LaunchRootfsWorker(ctx, rt, name, g, web)
}

func (b *wakeWorkerBackend) RootfsWorkerGone(ctx context.Context, rt registry.Route, name string) error {
	return b.w.RootfsWorkerGone(ctx, rt, name)
}

func (b *wakeWorkerBackend) removeRootfsWorkerFiles(rt registry.Route, name string) {
	b.w.removeRootfsWorkerFiles(rt, name)
}

var _ RootfsWorkerBackend = (*wakeWorkerBackend)(nil)

// rootfsWorkerFixture is the rootfs swap fixture (the real ExecBackend over
// fakeControl) whose incumbent is a staged rootfs v1 declaring procs1 and
// whose attempt's v2 declares procs2, gen 1's workers registered and
// started by the tick through the real backend.
func rootfsWorkerFixture(t *testing.T, procs1, procs2 map[string]release.Process) (*swapFixture, *rootfsLaunch, *stagedRootfsCtl, Attempt) {
	t.Helper()
	f, lb, ctl, at := rootfsSwapFixture(t, ModeOverlap)
	v1 := stagedRootfsIdentity(t, lb.eb, "v1")
	writeDeclaredManifest(t, lb.eb, "v1", v1.Digest, procs1, nil)
	writeDeclaredManifest(t, lb.eb, "v2", at.Digest, procs2, nil)
	ctl.setServe(serveVersions(t, lb.eb, lb.rt, 0, "v2"))
	f.a.mu.Lock()
	e := f.a.entries[f.host]
	e.gen.Build, e.gen.StagedPath, e.gen.Digest = v1.Version, v1.StagedPath, v1.Digest
	f.incumbent = e.gen
	// v2 is the row's good build: its release, if declared, is not due.
	e.route.GoodVersion, e.route.GoodDigest = "v2", at.Digest
	f.a.mu.Unlock()
	f.a.handOverRootfsWorkers(e)
	tickWorkers(t, f.a, f.host)
	for n := range procs1 {
		if release.ValidWorkerName(n) {
			ctl.mustHaveCallPrefix(t, "start-rootfs-worker "+lb.rt.Host+" "+n+" ")
		}
	}
	return f, lb, ctl, at
}

// W2 rule 6: a config attempt onto the same build reaches step 8 and hands
// over the same way, so the new set runs the new generation's environment:
// each worker's launch file carries the value the config attempt's web
// launched with. Through the real ExecBackend over fakeControl.
func TestConfigAttemptHandsOverWorkers(t *testing.T) {
	procs := workerProcs("jobs")
	f, lb, ctl, at := rootfsWorkerFixture(t, workerProcs(), procs)
	writeInstanceEnv(t, lb.eb, lb.rt, "SHOP_MODE=one\n")
	res := f.a.Swap(context.Background(), at, f.newest)
	if res.Outcome != SwapDone {
		t.Fatalf("v1 to v2 = %+v; calls:\n%s", res, ctl.joined())
	}
	tickWorkers(t, f.a, f.host)
	jobsMode := func() string {
		l := readLaunchNamed(t, lb.eb, lb.rt, instancectl.WorkerLaunchFileName("jobs"))
		return envMap(t, l.Env)["SHOP_MODE"]
	}
	if m := jobsMode(); m != "one" {
		t.Fatalf("jobs launched with SHOP_MODE=%q, want one", m)
	}
	before := len(ctl.callList())

	// The configuration changes; the secrets the first launch minted (and
	// escrowed) stay in the file, as a config sync leaves them.
	own, err := os.ReadFile(lb.eb.pathsFor(lb.rt).envFile)
	if err != nil {
		t.Fatal(err)
	}
	writeInstanceEnv(t, lb.eb, lb.rt, strings.Replace(string(own), "SHOP_MODE=one\n", "SHOP_MODE=two\n", 1))
	f.rev.Add(1)
	config := f.attempt(ModeOverlap)
	config.StagedPath, config.Digest = at.StagedPath, at.Digest
	config.Cause, config.ConfigRev = CauseConfig, "cfg-2"
	res2 := f.a.Swap(context.Background(), config, f.newest)
	if res2.Outcome != SwapDone || res2.Gen.Build != "v2" || res2.Gen.N == res.Gen.N {
		t.Fatalf("the config attempt = %+v (first %+v); calls:\n%s", res2, res, ctl.joined())
	}
	if got, want := registered(f.a, f.host), []string{fmt.Sprintf("jobs gen%d pending", res2.Gen.N)}; !slices.Equal(got, want) {
		t.Fatalf("registered %v after the config swap, want %v", got, want)
	}
	tickWorkers(t, f.a, f.host)
	calls := ctl.callList()[before:]
	stopAt := slices.IndexFunc(calls, func(c string) bool {
		return strings.HasPrefix(c, "stop-rootfs "+lb.rt.Host+" role=worker gen=0 worker=jobs kill=false")
	})
	startAt := slices.IndexFunc(calls, func(c string) bool { return strings.HasPrefix(c, "start-rootfs-worker "+lb.rt.Host+" jobs ") })
	if stopAt < 0 || startAt < stopAt {
		t.Fatalf("the old jobs' stop (%d) and the new one's start (%d): want the stop first; calls:\n%s", stopAt, startAt, strings.Join(calls, "\n"))
	}
	if m := jobsMode(); m != "two" {
		t.Fatalf("after the config attempt jobs launched with SHOP_MODE=%q, want two (the new generation's)", m)
	}
}

// The one registration path never drops a handle: a worker still holding
// one where a set is registered (none should be left by then) becomes a
// stray, re-proven at once, and the registered worker starts only after
// that proof. Otherwise its handle would be lost and a second worker of
// the name would start beside it.
func TestRegistrationNeverDropsAHandle(t *testing.T) {
	r := newWorkerRig(t, workerHost(), "jobs")
	e := r.wake(t)
	old := r.b.lastWorker(t, "jobs")
	g := r.gen()
	r.a.registerRootfsWorkers(e, r.rt, g, func() bool { return true })
	if s := r.strays(); !slices.Equal(s, []string{"jobs"}) {
		t.Fatalf("strays %v after registering over a live handle, want jobs", s)
	}
	from := len(r.b.events())
	for i := 0; r.b.count(fmt.Sprintf("start jobs gen%d", g.N)) < 2; i++ {
		if i == 5 {
			t.Fatalf("the registered jobs never started; order %v", r.b.events())
		}
		r.clk.advance(sidecarRestartBase)
		r.tick(t)
	}
	ev := r.b.events()
	start := index(ev, fmt.Sprintf("start jobs gen%d", g.N), from)
	if p := index(ev, "proven jobs", from); p < 0 || p > start {
		t.Fatalf("the new jobs started (%d) before the old handle's proof (%d); order %v", start, p, ev[from:])
	}
	if !old.Exited() || r.b.alive() != 1 {
		t.Fatalf("the old handle exited %v, %d alive; want it gone and one jobs", old.Exited(), r.b.alive())
	}
}

// Astra W2 r1 (P1, fault family W1.17): root proves gen 1's jobs gone
// while its handle lingers (its observer, and with it the listener's
// close that unlinks the log socket, has not finished). The handover
// keeps that handle as a stray, and gen 2's jobs is not prepared (its log
// socket is not bound) until the old handle has ended.
func TestHandoverKeepsALingeringOldHandle(t *testing.T) {
	h := newHandoverFixture(t, "jobs")
	old := h.w.lastWorker(t, "jobs")
	old.mu.Lock()
	old.lingers = true
	old.mu.Unlock()
	res := h.a.Swap(context.Background(), h.attempt(ModeOverlap), h.newest)
	if res.Outcome != SwapDone {
		t.Fatalf("Swap = %+v", res)
	}
	g1, g2 := h.incumbent.N, res.Gen.N
	ev := h.b.events()
	if p := index(ev, "proven jobs", lastWithPrefix(ev, "switch:")); p < 0 {
		t.Fatalf("root did not prove gen 1's jobs gone; order %v", ev)
	}
	if s := strayNames(h.a, h.host); !slices.Equal(s, []string{fmt.Sprintf("jobs gen%d", g1)}) {
		t.Fatalf("strays %v: the lingering handle was let go", s)
	}
	for range 3 {
		h.clk.advance(sidecarRestartBase)
		h.tick(t)
	}
	if n := h.w.launchCount("jobs"); n != 1 {
		t.Fatalf("gen 2's jobs was prepared (%d preparations) while gen 1's handle lingers; order %v", n, h.b.events())
	}
	h.b.record("ended jobs")
	old.end()
	for i := 0; len(startsOf(h.b.events(), g2)) == 0; i++ {
		if i == 5 {
			t.Fatalf("gen 2's jobs never started after the old handle ended; order %v", h.b.events())
		}
		h.clk.advance(sidecarRestartBase)
		h.tick(t)
	}
	ev = h.b.events()
	if ended, start := index(ev, "ended jobs", 0), startsOf(ev, g2)[0]; start < ended {
		t.Fatalf("gen 2's jobs started (%d) before gen 1's handle ended (%d); order %v", start, ended, ev)
	}
	if n := h.w.launchCount("jobs"); n != 2 {
		t.Fatalf("jobs prepared %d times, want gen 1's and gen 2's", n)
	}
	if s := strayNames(h.a, h.host); len(s) != 0 {
		t.Fatalf("strays %v after the old handle ended", s)
	}
}

// The same rule on a stop (the one place, dropProvenStraysLocked): a
// worker proven gone whose handle lingers is kept as a stray, so the stop,
// and with it the lease, waits for the handle; a later wake's worker of
// the name cannot be prepared beside it. Both the running worker's handle
// and a start's own (a start that may have run, proven gone) are kept.
func TestRootfsWorkerStopKeepsALingeringHandle(t *testing.T) {
	held := func(t *testing.T, r *workerRig, p *fakeWorkerProc) {
		t.Helper()
		waitFor(t, "the stop to be kept pending", r.pendingStop)
		for range 3 {
			r.clk.advance(actStopTimeout)
			r.a.sweepOnce()
		}
		time.Sleep(50 * time.Millisecond)
		if !r.pendingStop() || r.b.releaseCount() != 0 {
			t.Fatalf("the stop finished beside a lingering handle: pending %v, releases %d; order %v", r.pendingStop(), r.b.releaseCount(), r.b.events())
		}
		if s := r.strays(); !slices.Equal(s, []string{"jobs"}) {
			t.Fatalf("strays %v, want the lingering jobs", s)
		}
		r.a.mu.Lock()
		stopped := r.a.entries[r.host].stopped
		r.a.mu.Unlock()
		p.end()
		r.clk.advance(actStopTimeout)
		r.a.sweepOnce()
		waitFor(t, "the stop to finish", func() bool { return !r.a.hasEntry(r.host) })
		// Entry removal precedes the final generations write. Join that write
		// before TempDir cleanup removes the publication directory.
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			t.Fatal("stop publication did not finish")
		}

	}
	t.Run("the running worker's handle", func(t *testing.T) {
		r := newWorkerRig(t, workerHost(), "jobs")
		r.wake(t)
		p := r.b.lastWorker(t, "jobs")
		p.mu.Lock()
		p.lingers = true
		p.mu.Unlock()
		r.a.Bounce(r.host)
		held(t, r, p)
	})
	t.Run("a start's own handle", func(t *testing.T) {
		r := newWorkerRig(t, workerHost(), "jobs")
		r.wake(t)
		r.b.lastWorker(t, "jobs").exit("exited", "1")
		r.tick(t)
		block, entered := make(chan struct{}), make(chan string, 1)
		r.b.wmu.Lock()
		r.b.block, r.b.entered, r.b.uncertain = block, entered, true
		r.b.wmu.Unlock()
		r.clk.advance(sidecarRestartMax)
		r.a.rootfsTick()
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatal("the restart never reached root")
		}
		r.a.Bounce(r.host)
		r.b.wmu.Lock()
		r.b.block, r.b.entered = nil, nil
		r.b.wmu.Unlock()
		close(block)
		waitFor(t, "the start's handle", func() bool { return len(r.b.workers("jobs")) == 2 })
		held(t, r, r.b.lastWorker(t, "jobs"))
	})
}

// workerReleased waits for a unit handle's listener cleanup, not only its
// observer: a stop that timed out closes the listeners after done.
func TestWorkerReleasedWaitsForTheListeners(t *testing.T) {
	up := &unitProc{done: make(chan struct{})}
	if workerReleased(up) {
		t.Fatal("a running handle reads as released")
	}
	close(up.done)
	if !workerEnded(up) || workerReleased(up) {
		t.Fatalf("observer done, listeners open: ended %v, released %v; want ended and not released", workerEnded(up), workerReleased(up))
	}
	up.closeListeners()
	if !workerReleased(up) {
		t.Fatal("observer done and listeners closed, still not released")
	}
}

// A restart waits for the old handle's release, not only its end: a
// worker that exited but whose listeners are still open (its observer
// returned, the listener close still to come) is proven gone, and the
// restart prepares nothing until the listeners are closed [pf W1.17].
func TestRootfsWorkerRestartWaitsForTheListeners(t *testing.T) {
	r := newWorkerRig(t, workerHost(), "jobs")
	r.wake(t)
	old := r.b.lastWorker(t, "jobs")
	old.mu.Lock()
	old.listening = true
	old.mu.Unlock()
	old.exit("exited", "1")
	r.tick(t) // the exit is noted
	for range 3 {
		r.clk.advance(sidecarRestartMax)
		r.tick(t)
	}
	if n := r.b.launchCount("jobs"); n != 1 {
		t.Fatalf("jobs was prepared again (%d preparations) while its old handle's listeners are open", n)
	}
	old.mu.Lock()
	old.listening = false
	old.mu.Unlock()
	for i := 0; r.b.launchCount("jobs") < 2; i++ {
		if i == 5 {
			t.Fatal("jobs never restarted after its old handle was released")
		}
		r.clk.advance(sidecarRestartMax)
		r.tick(t)
	}
}
