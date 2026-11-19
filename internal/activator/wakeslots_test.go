package activator

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// testActivatorSlots is testActivator with a wake-slot count of its own.
func testActivatorSlots(t *testing.T, slots int) (*Service, *fakeBackend) {
	t.Helper()
	b := &fakeBackend{}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	return newTrackedService(t, Config{Bucket: "test-bucket", Idle: time.Minute, WakeSlots: slots}, b, reg), b
}

// A burst of first requests to different hosts (#524) wakes at most
// WakeSlots of them at once; the rest queue for a slot and every request is
// still served once the running wakes finish.
func TestWakeSlotsBoundConcurrentWakes(t *testing.T) {
	t.Parallel()
	a, b := testActivatorSlots(t, 2)
	b.startGate = make(chan struct{})

	const n = 5
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			release, err := a.beginRequest(context.Background(), testRoute(fmt.Sprintf("h%d.example.com", i)))
			if err != nil {
				errs <- err
				return
			}
			release()
		}(i)
	}
	waitFor(t, "two wakes to reach the spawn", func() bool { _, _, s := b.counts(); return s == 2 })
	time.Sleep(100 * time.Millisecond)
	if acquires, _, starts := b.counts(); acquires != 2 || starts != 2 {
		t.Fatalf("with 2 slots: acquires=%d starts=%d, want 2 each (queued wakes must take nothing)", acquires, starts)
	}
	close(b.startGate)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("beginRequest: %v", err)
	}
	if _, _, starts := b.counts(); starts != n {
		t.Fatalf("starts=%d after the gate opened, want %d", starts, n)
	}
}

// A wake whose context ends while it queues gets no slot, and leaves the
// slots it found exactly as full as they were.
func TestWakeSlotCancelledWhileQueuedTakesNone(t *testing.T) {
	t.Parallel()
	a, _ := testActivatorSlots(t, 1)
	hold := a.acquireWakeSlot(context.Background(), "a.example.com")
	if hold == nil {
		t.Fatal("first slot refused")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if got := a.acquireWakeSlot(ctx, "b.example.com"); got != nil {
		t.Fatal("a queued wake whose context ended was given a slot")
	}
	if len(a.wakeSlots) != 1 {
		t.Fatalf("slots in use = %d, want 1", len(a.wakeSlots))
	}
	hold()
	if len(a.wakeSlots) != 0 {
		t.Fatalf("slots in use after release = %d, want 0", len(a.wakeSlots))
	}
}

func TestWakeSlotCountDefault(t *testing.T) {
	for _, n := range []int{0, -3} {
		if got := wakeSlotCount(n); got != defaultWakeSlots {
			t.Errorf("wakeSlotCount(%d) = %d, want %d", n, got, defaultWakeSlots)
		}
	}
	if got := wakeSlotCount(6); got != 6 {
		t.Errorf("wakeSlotCount(6) = %d", got)
	}
}

// queuedBehindOne fills a one-slot service with a gated wake of
// a.example.com, then starts a wake of b.example.com that queues behind it.
// It returns the second request's outcome channel.
func queuedBehindOne(t *testing.T, a *Service, b *fakeBackend) <-chan error {
	t.Helper()
	b.startGate = make(chan struct{})
	go func() {
		if release, err := a.beginRequest(context.Background(), testRoute("a.example.com")); err == nil {
			release()
		}
	}()
	waitFor(t, "a.example.com to hold the slot", func() bool { _, _, s := b.counts(); return s == 1 })
	out := make(chan error, 1)
	go func() {
		release, err := a.beginRequest(context.Background(), testRoute("b.example.com"))
		if err == nil {
			release()
		}
		out <- err
	}()
	waitFor(t, "b.example.com to queue", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		e := a.entries["b.example.com"]
		return e != nil && e.wakeCancel != nil
	})
	return out
}

func startedHost(b *fakeBackend, host string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, rt := range b.startedRoutes {
		if rt.Host == host {
			return true
		}
	}
	return false
}

// A route turned off while its wake queues for a slot takes nothing once
// it is admitted: no lease, no start (Astra R1 P2).
func TestWakeSlotDisabledWhileQueuedStartsNothing(t *testing.T) {
	t.Parallel()
	a, b := testActivatorSlots(t, 1)
	out := queuedBehindOne(t, a, b)
	a.SetDisabledFor(disabledFor("b.example.com"))
	close(b.startGate)
	if err := <-out; err == nil {
		t.Fatal("the disabled route's request was served")
	}
	if acquires, _, _ := b.counts(); acquires != 1 {
		t.Fatalf("acquires = %d, want 1 (a.example.com only)", acquires)
	}
	if startedHost(b, "b.example.com") {
		t.Fatal("b.example.com was started after it was turned off")
	}
}

// Retiring a host whose wake is still queued ends that wake straight away,
// while every slot is still held, and it takes nothing (Astra R1 P2).
func TestWakeSlotRetiredWhileQueuedEndsNow(t *testing.T) {
	t.Parallel()
	a, b := testActivatorSlots(t, 1)
	out := queuedBehindOne(t, a, b)
	a.RetireExcept(map[string]bool{"a.example.com": true})
	select {
	case err := <-out:
		if err == nil {
			t.Fatal("the retired host's request was served")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the retired queued wake still waits for a slot")
	}
	close(b.startGate)
	if acquires, _, _ := b.counts(); acquires != 1 {
		t.Fatalf("acquires = %d, want 1 (a.example.com only)", acquires)
	}
	if startedHost(b, "b.example.com") {
		t.Fatal("b.example.com was started after it was retired")
	}
}

// A queued wake's health window starts when it is admitted, not when it
// was asked for: time in the queue never shortens it (Astra R1 P2).
func TestWakeSlotHealthWindowStartsAtAdmission(t *testing.T) {
	t.Parallel()
	a, b := testActivatorSlots(t, 1)
	out := queuedBehindOne(t, a, b)
	time.Sleep(100 * time.Millisecond)
	admittedAfter := time.Now()
	close(b.startGate)
	if err := <-out; err != nil {
		t.Fatalf("b.example.com: %v", err)
	}
	a.mu.Lock()
	got := a.entries["b.example.com"].wakeStart
	a.mu.Unlock()
	if got.Before(admittedAfter) {
		t.Fatalf("wakeStart %v is before admission %v: the queue ate the health window", got, admittedAfter)
	}
}

// A planned first wake that queues for a slot longer than B's whole health
// window still execs B once admitted: the window is counted from admission,
// so the queue never decides which build boots (Astra R2 P2). Counted from
// the request, 2.5 s queued against a 2 s window would leave B under the
// 1 s verdict floor and boot the good build instead.
func TestWakeSlotQueuedFirstWakeStillExecsTheCandidate(t *testing.T) {
	shrinkFirstWake(t, 3*time.Second, time.Second, 50*time.Millisecond)
	shrinkVerdictFloor(t, time.Second)
	dir := t.TempDir()
	good, next := stagedID(t, dir, "v1"), stagedID(t, dir, "v2")
	a, b, evs := planActivator(t, WakePlan{Boot: next, Mode: ModeOverlap, FirstWake: true, Fallback: &good, Check: slowFirstCheck(0)})
	a.wakeSlots = make(chan struct{}, 1)
	hold := a.acquireWakeSlot(context.Background(), "other.example.com")
	out := make(chan error, 1)
	goTracked(func() {
		done, err := a.beginRequest(context.Background(), testRoute("one.example.com"))
		if err == nil {
			done()
		}
		out <- err
	})
	time.Sleep(2500 * time.Millisecond)
	if gens := b.started(); len(gens) != 0 {
		t.Fatalf("spawned %+v while every slot was held", gens)
	}
	hold()
	if err := <-out; err != nil {
		t.Fatalf("the queued first wake: %v", err)
	}
	if gens := b.started(); len(gens) != 1 || gens[0].Build != "v2" {
		t.Fatalf("spawned %+v, want the candidate v2: queue time must not spend its health window", gens)
	}
	if ev := evs.wait(t, GenHealthy); !ev.FirstWake || ev.Gen.Build != "v2" {
		t.Fatalf("healthy event = %+v, want v2's first wake", ev)
	}
}
