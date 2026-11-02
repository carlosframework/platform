package activator

import (
	"context"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// heldAdmissionClockRead reports, when the calling goroutine is inside a
// held admission (AdmitHeldLeg), the frames that read the Service's clock;
// "" otherwise. A held admission never reads the activity clock, so it can
// never stamp lastActive (edge-held streams I5), whatever entry it joins
// or crosses. The one exception is the stop a dead child or a lost lease
// starts inside the admission loop (beginStopLocked): a stop, not
// activity.
func heldAdmissionClockRead() string {
	buf := make([]byte, 32<<10)
	st := string(buf[:runtime.Stack(buf, false)])
	if !strings.Contains(st, ".(*Service).AdmitHeldLeg(") && !strings.Contains(st, ".(*Service).AdmitHeldLeg.") {
		return ""
	}
	if strings.Contains(st, ".(*Service).beginStopLocked(") {
		return ""
	}
	var frames []string
	for _, line := range strings.Split(st, "\n") {
		if line == "" || strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "goroutine ") {
			continue
		}
		if i := strings.LastIndex(line, "/"); i >= 0 {
			line = line[i+1:]
		}
		if i := strings.Index(line, "("); i > 0 && !strings.HasPrefix(line[i:], "(*") {
			line = line[:i]
		}
		frames = append(frames, line)
		if len(frames) == 8 {
			break
		}
	}
	return strings.Join(frames, " <- ")
}

// A held leg admitted while a hold swap's pinned wake is in flight joins
// that wake, on the entry that replaced the incumbent's, and is admitted
// once it is awake. The admission contributes no activity (#432 review P1,
// I5): it never reads the activity clock (so stamps no lastActive), the
// entry's inflight is 0 when the leg is registered and after, the
// entry's lastActive is the wake's own stamp, and no live-link wake
// starts. Not parallel: it sets the package's registration hook.
func TestHeldAdmissionJoiningAPinnedWakeTouchesNoActivity(t *testing.T) {
	f := newSwapFixture(t)
	var mu sync.Mutex
	var clockReads []string
	now := f.a.now
	f.a.now = func() time.Time {
		if what := heldAdmissionClockRead(); what != "" {
			mu.Lock()
			clockReads = append(clockReads, what)
			mu.Unlock()
		}
		return now()
	}
	type atReg struct {
		e          *actEntry
		inflight   int
		lastActive time.Time
	}
	var reg []atReg
	hook := func(sa *Service, e *actEntry, _ *heldLeg) {
		if sa == f.a {
			mu.Lock()
			reg = append(reg, atReg{e, e.inflight, e.lastActive})
			mu.Unlock()
		}
	}
	heldLegRegistered.Store(&hook)
	t.Cleanup(func() { heldLegRegistered.Store(nil) })

	f.a.mu.Lock()
	incumbent := f.a.entries[f.host]
	f.a.mu.Unlock()
	gate := make(chan struct{})
	f.b.gmu.Lock()
	f.b.genGate = gate // the pinned wake's spawn waits here
	f.b.gmu.Unlock()
	results := make(chan SwapResult, 1)
	go func() { results <- f.a.Swap(context.Background(), f.attempt(ModeHold), f.newest) }()
	var pinned *actEntry
	waitFor(t, "the hold's pinned wake", func() bool {
		f.a.mu.Lock()
		defer f.a.mu.Unlock()
		e := f.a.entries[f.host]
		if e != nil && e != incumbent && e.state == actWaking && e.pin != nil {
			pinned = e
			return true
		}
		return false
	})
	wakesBefore := f.b.startCount()

	type admitted struct {
		leg *heldLeg
		err error
	}
	got := make(chan admitted, 1)
	joining := &doneAskedCtx{Context: context.Background(), asked: make(chan struct{})}
	go func() {
		leg, err := f.a.AdmitHeldLeg(joining, testRoute(f.host))
		l, _ := leg.(*heldLeg)
		got <- admitted{l, err}
	}()
	// The admission has reached its wait on the waking entry (the first
	// place it asks its context's Done).
	select {
	case <-joining.asked:
	case <-time.After(10 * time.Second):
		t.Fatal("the admission never waited on the pinned wake")
	}
	// The wake's stamps land after this, at the new instant.
	f.clk.advance(time.Minute)
	close(gate)

	var res admitted
	select {
	case res = <-got:
	case <-time.After(10 * time.Second):
		t.Fatal("the admission never returned")
	}
	select {
	case sr := <-results:
		if sr.Outcome != SwapDone {
			t.Fatalf("Swap = %+v, want done", sr)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the hold never finished")
	}
	if res.err != nil || res.leg == nil {
		t.Fatalf("AdmitHeldLeg joining the pinned wake = %v, %v; want a leg", res.leg, res.err)
	}
	defer res.leg.Done()

	mu.Lock()
	defer mu.Unlock()
	if len(clockReads) > 0 {
		t.Errorf("the held admission read the activity clock %d time(s) (it may stamp lastActive): %s", len(clockReads), strings.Join(clockReads, "\n"))
	}
	if len(reg) != 1 || reg[0].e != pinned {
		t.Fatalf("legs registered = %+v, want one, on the pinned entry %p", reg, pinned)
	}
	if reg[0].inflight != 0 {
		t.Errorf("inflight at the leg's registration = %d, want 0", reg[0].inflight)
	}
	f.a.mu.Lock()
	e := f.a.entries[f.host]
	inflight, lastActive, spawnedAt := e.inflight, e.lastActive, e.spawnedAt
	f.a.mu.Unlock()
	if e != pinned {
		t.Fatalf("the host's entry changed after the admission")
	}
	if inflight != 0 {
		t.Errorf("inflight after the admission = %d, want 0", inflight)
	}
	if !lastActive.Equal(spawnedAt) || !reg[0].lastActive.Equal(lastActive) {
		t.Errorf("lastActive = %v (at registration %v), want the wake's own stamp %v", lastActive, reg[0].lastActive, spawnedAt)
	}
	if n := f.b.startCount(); n != wakesBefore {
		t.Errorf("live-link wakes = %d, want %d: the held admission started a wake", n, wakesBefore)
	}
}
