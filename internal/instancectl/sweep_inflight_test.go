package instancectl

import (
	"encoding/json"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

// sweepNow posts /sweep and decodes its answer.
func (f *rootfsBox) sweepNow(t *testing.T) (int, SweepResponse) {
	t.Helper()
	status, body := f.postWithin(t, "/sweep", nil)
	var out SweepResponse
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("POST /sweep answered %d %q: %v", status, body, err)
	}
	return status, out
}

// failedStart reports whether a sweep's answer names a start in flight.
func failedStart(out SweepResponse) bool {
	for k := range out.Failed {
		if strings.HasPrefix(k, "start in flight: ") {
			return true
		}
	}
	return false
}

// parkStart posts a start and holds it inside root at systemctl start:
// it has passed every check, holds its unit's lock, and nothing of it is
// in any cgroup yet. That is where a start is when its agent is replaced.
// release lets systemd answer; done yields the start's status.
func (f *rootfsBox) parkStart(t *testing.T, verb string, post func() (int, string)) (release func(), done chan int) {
	t.Helper()
	parked, gate := make(chan struct{}), make(chan struct{})
	f.ctl.mu.Lock()
	if f.ctl.before == nil {
		f.ctl.before = map[string]func(){}
	}
	f.ctl.before[verb] = func() { close(parked); <-gate }
	f.ctl.mu.Unlock()
	done = make(chan int, 1)
	go func() {
		status, _ := post()
		done <- status
	}()
	<-parked
	released := false
	release = func() {
		if !released {
			released = true
			close(gate)
		}
	}
	t.Cleanup(release)
	return release, done
}

// Review B round 2 P1 (Paul's ruling): one invariant. A startup sweep
// that meets a held unit lock, or a start root is still serving, does not
// report success: the new agent marks nothing swept and sweeps again, and
// everything that needs a clean sweep waits. It holds for a worker in its
// own slice and for the copy's own units alike, because it lives in the
// sweep and not in any one start path.
func TestSweepDoesNotSucceedOverAStartInFlight(t *testing.T) {
	for _, tc := range []struct {
		name string
		box  func(t *testing.T) *rootfsBox
		unit func(f *rootfsBox) string
		post func(t *testing.T, f *rootfsBox) (int, string)
	}{
		{
			name: "a capped worker, in its own slice",
			box:  func(t *testing.T) *rootfsBox { f, _ := cappedWorkerBox(t, allowOneSource); return f },
			unit: func(f *rootfsBox) string { return WorkerUnitName(f.host, "sidekiq") },
			post: func(t *testing.T, f *rootfsBox) (int, string) {
				f.answerCappedStart(t, "sidekiq")
				return f.post(t, "/start", f.cappedQuery("sidekiq"))
			},
		},
		{
			name: "a worker in the copy's slice",
			box:  func(t *testing.T) *rootfsBox { return rootfsFixture(t) },
			unit: func(f *rootfsBox) string { return f.unitFor("worker") },
			post: func(t *testing.T, f *rootfsBox) (int, string) { return f.startRole(t, "worker") },
		},
		{
			name: "web, the copy's run unit",
			box:  func(t *testing.T) *rootfsBox { return rootfsFixture(t) },
			unit: func(f *rootfsBox) string { return f.unitFor("run") },
			post: func(t *testing.T, f *rootfsBox) (int, string) { return f.startRole(t, "run") },
		},
		{
			name: "web, a generation",
			box:  func(t *testing.T) *rootfsBox { return rootfsFixture(t) },
			unit: func(f *rootfsBox) string { return f.unitFor("gen") },
			post: func(t *testing.T, f *rootfsBox) (int, string) { return f.startRole(t, "gen") },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.box(t)
			unit := tc.unit(f)
			// A clean box sweeps clean.
			if status, out := f.sweepNow(t); status != 200 || len(out.Failed) != 0 {
				t.Fatalf("a clean box: sweep answered %d, failed %v", status, out.Failed)
			}
			release, done := f.parkStart(t, "start", func() (int, string) { return tc.post(t, f) })

			// The agent is replaced here. systemd lists no such unit and
			// no job, and the unit's cgroup does not exist: the tree
			// reads empty. The sweep still does not succeed.
			for range 2 {
				status, out := f.sweepNow(t)
				if status != 502 {
					t.Fatalf("a sweep with the start of %s parked answered %d (failed %v), want 502", unit, status, out.Failed)
				}
				if out.Failed[unit] == "" || !strings.Contains(out.Failed[unit], "in flight") {
					t.Errorf("the sweep does not name %s's held lock: %v", unit, out.Failed)
				}
				if !failedStart(out) {
					t.Errorf("the sweep does not name the start in flight: %v", out.Failed)
				}
			}
			if strings.Contains(f.ctl.joined(), "stop "+unit) {
				t.Errorf("the sweep stopped %s under its start's lock", unit)
			}

			// The start settles. What it started is running now, so
			// systemd lists it and a later sweep stops it and succeeds.
			release()
			if status := <-done; status != 200 {
				t.Fatalf("the parked start answered %d", status)
			}
			f.ctl.set("list-units", unit+" loaded active running "+unit+"\n")
			status, out := f.sweepNow(t)
			if status != 200 || len(out.Failed) != 0 {
				t.Fatalf("a sweep after the start settled answered %d, failed %v", status, out.Failed)
			}
			if !strings.Contains(strings.Join(out.Units, " "), unit) || !strings.Contains(f.ctl.joined(), "stop "+unit) {
				t.Errorf("the later sweep did not stop %s: units %v", unit, out.Units)
			}
		})
	}
}

// A start in flight when the sweep began and settled before it ended may
// have started its unit after the sweep's snapshots: the sweep did not
// stop it and does not succeed.
func TestSweepDoesNotSucceedOverAStartThatSettledDuringIt(t *testing.T) {
	f := rootfsFixture(t)
	unit := f.unitFor("worker")
	release, done := f.parkStart(t, "start", func() (int, string) { return f.startRole(t, "worker") })
	// The sweep parks at its first snapshot, after it noted the start.
	atList, goOn := make(chan struct{}), make(chan struct{})
	f.ctl.mu.Lock()
	f.ctl.before["list-units"] = func() { close(atList); <-goOn }
	f.ctl.mu.Unlock()
	type answer struct {
		status int
		out    SweepResponse
	}
	swept := make(chan answer, 1)
	go func() {
		status, out := f.sweepNow(t)
		swept <- answer{status, out}
	}()
	<-atList
	release()
	if status := <-done; status != 200 {
		t.Fatalf("the parked start answered %d", status)
	}
	close(goOn)
	a := <-swept
	if a.status != 502 || !failedStart(a.out) {
		t.Fatalf("a sweep over a start that settled during it answered %d, failed %v; want 502 naming the start", a.status, a.out.Failed)
	}
	if a.out.Failed[unit] != "" {
		t.Errorf("the lock of %s was free by the end and is still reported: %v", unit, a.out.Failed)
	}
	// Nothing in flight any more: the next sweep succeeds.
	if status, out := f.sweepNow(t); status != 200 || len(out.Failed) != 0 {
		t.Fatalf("the next sweep answered %d, failed %v", status, out.Failed)
	}
}

// Census R1 (Server.trackStart): a start that begins after the sweep's
// first snapshot and ends before its last is in neither snapshot, and its
// unit lock is free again by the end. The tracker's counter, read with
// the starts in flight under the same mutex, still shows it began: the
// sweep does not succeed, and names it as ended during the sweep.
func TestSweepDoesNotSucceedOverAStartThatBeganAndEndedDuringIt(t *testing.T) {
	f := rootfsFixture(t)
	unit := f.unitFor("worker")
	// The sweep parks at its first systemd call, after its first snapshot.
	atList, goOn := make(chan struct{}), make(chan struct{})
	var parked atomic.Bool
	f.ctl.mu.Lock()
	if f.ctl.before == nil {
		f.ctl.before = map[string]func(){}
	}
	f.ctl.before["list-units"] = func() {
		if parked.CompareAndSwap(false, true) {
			close(atList)
			<-goOn
		}
	}
	f.ctl.mu.Unlock()
	type answer struct {
		status int
		out    SweepResponse
	}
	swept := make(chan answer, 1)
	go func() {
		status, out := f.sweepNow(t)
		swept <- answer{status, out}
	}()
	<-atList
	// A whole start, from its handler's entry to its return.
	if status, body := f.startRole(t, "worker"); status != 200 {
		t.Fatalf("the start during the sweep answered %d %s", status, body)
	}
	close(goOn)
	a := <-swept
	if a.status != 502 || !failedStart(a.out) {
		t.Fatalf("a sweep over a start that began and ended during it answered %d, failed %v; want 502 naming the start", a.status, a.out.Failed)
	}
	var named bool
	for k := range a.out.Failed {
		named = named || strings.HasPrefix(k, "start in flight: ") && strings.Contains(k, "role=worker") && strings.HasSuffix(k, " (ended during the sweep)")
	}
	if !named {
		t.Errorf("the sweep does not name the worker's start as ended during it: %v", a.out.Failed)
	}
	if a.out.Failed[unit] != "" {
		t.Errorf("the lock of %s was free by the end and is still reported: %v", unit, a.out.Failed)
	}
	// Nothing began since: the next sweep succeeds.
	if status, out := f.sweepNow(t); status != 200 || len(out.Failed) != 0 {
		t.Fatalf("the next sweep answered %d, failed %v", status, out.Failed)
	}
}

// The leftover pass does not pass over a held lock in silence: a unit
// whose files it finds while a removal (or a start) holds its lock fails
// the sweep, whoever holds it.
func TestSweepLeftoverReportsAHeldLock(t *testing.T) {
	f := rootfsFixture(t)
	if status, body := f.startRole(t, "worker"); status != 200 {
		t.Fatalf("start: %d %s", status, body)
	}
	if status, body := f.post(t, "/stop", url.Values{"host": {f.host}, "runtime": {"rootfs"}, "role": {string(RoleWorker)}, "worker": {"jobs"}}); status != 204 {
		// The worker's files may stay; what matters is the lock below.
		t.Logf("stop answered %d %s", status, body)
	}
	if status, body := f.startRole(t, "worker"); status != 200 {
		t.Fatalf("second start: %d %s", status, body)
	}
	unit := f.unitFor("worker")
	hold, ok := f.srv.tryHoldRootfsUnit(unit)
	if !ok {
		t.Fatal("the unit's lock is not free")
	}
	if err := f.srv.sweepGenLeftover(t.Context(), unit); err == nil || !strings.Contains(err.Error(), "in flight") {
		t.Fatalf("sweepGenLeftover under a held lock = %v, want an in-flight error", err)
	}
	status, out := f.sweepNow(t)
	if status != 502 || out.Failed[unit] == "" {
		t.Fatalf("a sweep over a held lock answered %d, failed %v", status, out.Failed)
	}
	hold.release()
	if err := f.srv.sweepGenLeftover(t.Context(), unit); err != nil {
		t.Fatalf("sweepGenLeftover with the lock free: %v", err)
	}
	if status, out := f.sweepNow(t); status != 200 || len(out.Failed) != 0 {
		t.Fatalf("a sweep with the lock free answered %d, failed %v", status, out.Failed)
	}
}

// A binary generation start in flight fails the sweep in the same way.
func TestSweepReportsABinaryGenerationStartInFlight(t *testing.T) {
	f := rootfsFixture(t)
	const unit = "carlos-instance-gen@shop.example.com:2.service"
	f.srv.markGenStarting(unit, true)
	if status, out := f.sweepNow(t); status != 502 || out.Failed[unit] == "" {
		t.Fatalf("a sweep over a generation start answered %d, failed %v", status, out.Failed)
	}
	f.srv.markGenStarting(unit, false)
	if status, out := f.sweepNow(t); status != 200 || len(out.Failed) != 0 {
		t.Fatalf("the next sweep answered %d, failed %v", status, out.Failed)
	}
}

// startsFailed is what sweepUnsettled reports for a sweep that took before:
// the failed keys that name a start.
func startsFailed(t *testing.T, s *Server, before startsSeen) []string {
	t.Helper()
	failed := map[string]string{}
	s.sweepUnsettled(before, failed)
	var keys []string
	for k := range failed {
		if strings.HasPrefix(k, "start in flight: ") {
			keys = append(keys, k)
		}
	}
	return keys
}

// Astra branch R2 P2 (root process memory): overlapping sweeps keep the
// label of an ended start only while a live sweep began before it, and
// only up to endedLabelsMax. A sweep still fails when more starts
// overlapped it than it can name: that answer comes from the next
// counter, not from the labels.
func TestSweepStartLabelsAreBoundedAcrossOverlappingSweeps(t *testing.T) {
	s := &Server{}
	f := &s.starts
	whole := func(label string) { f.begin(label)() }

	// Sweep A watches; a start ends; sweep B watches after it.
	_, doneA := f.watch()
	whole("/start host=one")
	seenB, doneB := f.watch()
	if got := len(f.ended); got != 1 {
		t.Fatalf("with A watching, ended holds %d labels, want 1", got)
	}
	// A exits. No live sweep began before start 1: its label goes, though
	// B still watches.
	doneA()
	if got := len(f.ended); got != 0 {
		t.Errorf("after A exits, ended still holds %d labels older than every live sweep: %v", got, f.ended)
	}
	// B names what overlapped it, and nothing older.
	whole("/start host=two")
	keys := startsFailed(t, s, seenB)
	if len(keys) != 1 || !strings.Contains(keys[0], "host=two") {
		t.Errorf("sweep B reports %v, want only host=two's start", keys)
	}

	// Many more starts than the cap overlap B, while a newer sweep C also
	// watches. The labels kept stay bounded.
	seenC, doneC := f.watch()
	for range endedLabelsMax + 10 {
		whole("/start host=many")
	}
	if got := len(f.ended); got > endedLabelsMax {
		t.Errorf("ended holds %d labels, want at most %d", got, endedLabelsMax)
	}
	// Both sweeps still fail: the counter shows starts they cannot name.
	if keys := startsFailed(t, s, seenB); len(keys) == 0 {
		t.Error("sweep B, overlapped by more starts than it can name, reports none")
	}
	if keys := startsFailed(t, s, seenC); len(keys) == 0 {
		t.Error("sweep C, overlapped by more starts than it can name, reports none")
	}
	if out := f.since(seenC); len(out) > endedLabelsMax+1 {
		t.Errorf("since answers %d entries, want at most %d", len(out), endedLabelsMax+1)
	}
	// Overflow alone, with no label kept at all, still fails a sweep.
	f.mu.Lock()
	f.ended = nil
	f.mu.Unlock()
	if keys := startsFailed(t, s, seenC); len(keys) == 0 {
		t.Error("with every label dropped, sweep C reports no start")
	}

	// B exits: only what began after C's first look may stay. C exits:
	// nothing stays.
	whole("/start host=late")
	doneB()
	f.mu.Lock()
	for id := range f.ended {
		if id <= seenC.next {
			t.Errorf("after B exits, ended keeps start %d, older than C (%d)", id, seenC.next)
		}
	}
	f.mu.Unlock()
	doneC()
	if f.ended != nil || len(f.sweeps) != 0 {
		t.Errorf("with no sweep watching, the tracker keeps %d labels and %d sweeps", len(f.ended), len(f.sweeps))
	}
	// A start with no sweep watching keeps nothing.
	whole("/start host=after")
	if len(f.ended) != 0 {
		t.Errorf("a start with no sweep watching left its label: %v", f.ended)
	}
}
