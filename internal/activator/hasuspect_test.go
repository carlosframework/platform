package activator

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hafresh"
)

// Region HA P1b-2 follow-up: a holder that did not answer a forward is
// suspect for holderSuspectTTL. While it is, a visitor's request for the
// host shares one N-HA15 re-read, then refuses with no further read, dial
// or local wake if still held. Discovery plus revalidation costs two lock
// reads and one failed dial per window per host per box.

// frontDoor is one visitor request for s's host at the edge's front door
// (edge.frontForwardHA), over a forward that never connects. It asks
// ForwardTarget and says what the edge does: "refused" (the front door's
// 503, Retry-After: 10, TestFrontForwardSuspectRefusalRunsNoLocalStep),
// "unreachable" (a forward to the named box that could not connect, counted
// in forwards and noted as ForwardUnreachable: the same 503,
// TestForwardHADialFailureIs503RetryTen), or "here" (served on this box).
func (s *haSvc) frontDoor(t *testing.T, forwards *int) string {
	t.Helper()
	d := s.a.ForwardTarget(context.Background(), s.rt, nil)
	switch {
	case d.Refuse:
		if d.Ref != "" {
			t.Fatalf("a refusal names %q", d.Ref)
		}
		return "refused"
	case d.Ref == "":
		return "here"
	}
	*forwards++
	s.a.NoteForward(s.rt.Host, edge.ForwardResult{Outcome: edge.ForwardUnreachable, Ref: d.Ref, Gen: d.Gen})
	return "unreachable"
}

// decide is one ForwardTarget for s's route.
func (s *haSvc) decide() edge.ForwardDecision {
	return s.a.ForwardTarget(context.Background(), s.rt, nil)
}

// note is NoteForward for s's host of a forward decided as d.
func (s *haSvc) note(d edge.ForwardDecision, res edge.ForwardResult) {
	res.Ref, res.Gen = d.Ref, d.Gen
	s.a.NoteForward(s.rt.Host, res)
}

// concurrently runs n ForwardTargets for s's route at once and returns a
// channel of their decisions, in the order they return.
func (s *haSvc) concurrently(n int) <-chan edge.ForwardDecision {
	out := make(chan edge.ForwardDecision, n)
	for range n {
		go func() { out <- s.decide() }()
	}
	return out
}

// recv is the next decision on ch, within 10 s.
func recv(t *testing.T, ch <-chan edge.ForwardDecision) edge.ForwardDecision {
	t.Helper()
	select {
	case d := <-ch:
		return d
	case <-time.After(10 * time.Second):
		t.Fatal("a request is still waiting")
	}
	return edge.ForwardDecision{}
}

// wokeHere is whether the host has an entry on this box: awake or waking.
func (s *haSvc) wokeHere() bool {
	s.a.mu.Lock()
	defer s.a.mu.Unlock()
	return s.a.entries[s.rt.Host] != nil
}

// suspectB is haHeldByB on a fake cache clock, after one request that
// forwarded to b and could not connect: b is suspect.
func suspectB(t *testing.T) (*haSvc, *fakeClock) {
	t.Helper()
	s := haHeldByB(t)
	clk := &fakeClock{t: time.Now()}
	s.a.holders.now = clk.now
	forwards := 0
	if got := s.frontDoor(t, &forwards); got != "unreachable" || forwards != 1 || lockGets(s.b, s.rt) != 1 {
		t.Fatalf("the first request: %s, %d forwards, %d reads; want unreachable, 1 and 1", got, forwards, lockGets(s.b, s.rt))
	}
	if got := s.frontDoor(t, &forwards); got != "refused" {
		t.Fatalf("the request after an unreachable forward: %s, want refused", got)
	}
	return s, clk
}

func TestDeadHolderCostsOneReadAndDialPerWindow(t *testing.T) {
	s := haHeldByB(t)
	clk := &fakeClock{t: time.Now()}
	s.a.holders.now = clk.now
	start := clk.now()
	forwards := 0
	for i := range 50 {
		want := "refused"
		if i == 0 {
			want = "unreachable"
		}
		if got := s.frontDoor(t, &forwards); got != want {
			t.Fatalf("request %d at %v: %s, want %s", i, clk.now().Sub(start), got, want)
		}
		clk.advance(190 * time.Millisecond) // 50 requests in 9.5 s
	}
	if n := lockGets(s.b, s.rt); n != 2 || forwards != 1 {
		t.Fatalf("50 requests within the window: %d lock reads and %d forwards, want 2 and 1", n, forwards)
	}
	if s.wokeHere() {
		t.Fatal("a refused request woke the host here")
	}

	// The window is over: the next request reads the lock once, finds b's
	// lease still unexpired, forwards once more, and b is suspect again.
	clk.t = start.Add(holderSuspectTTL + time.Millisecond)
	if got := s.frontDoor(t, &forwards); got != "unreachable" {
		t.Fatalf("the request after the window: %s, want unreachable", got)
	}
	if n := lockGets(s.b, s.rt); n != 3 || forwards != 2 {
		t.Fatalf("after the window: %d lock reads and %d forwards, want 3 and 2", n, forwards)
	}
	for i := range 10 {
		clk.advance(500 * time.Millisecond)
		if got := s.frontDoor(t, &forwards); got != "refused" {
			t.Fatalf("request %d of the second window: %s, want refused", i, got)
		}
	}
	if n := lockGets(s.b, s.rt); n != 4 || forwards != 2 {
		t.Fatalf("the second window: %d lock reads and %d forwards, want 4 and 2", n, forwards)
	}
}

// Concurrent requests after the window: one lock read, and all of them
// forward to b under one generation (the edge's dial gate makes that one
// dial). Of their twenty failures one lands: b is suspect once.
func TestSuspectWindowEndReadsOnce(t *testing.T) {
	s, clk := suspectB(t)
	clk.advance(holderSuspectTTL + time.Millisecond)
	gate := make(chan struct{})
	var reads atomic.Int32
	old := readHolderLock
	readHolderLock = func(ctx context.Context, bucket, prefix, region string) (hafresh.View, error) {
		reads.Add(1)
		<-gate
		return old(ctx, bucket, prefix, region)
	}
	t.Cleanup(func() { readHolderLock = old })
	got := s.concurrently(20)
	waitFor(t, "the read", func() bool { return reads.Load() == 1 })
	time.Sleep(50 * time.Millisecond) // the others queue on it
	close(gate)
	ds := make([]edge.ForwardDecision, 20)
	for i := range ds {
		ds[i] = recv(t, got)
		if ds[i].Ref != "b" || ds[i].Refuse || ds[i].Gen != ds[0].Gen {
			t.Fatalf("caller %d: %+v, want b under the first caller's gen %d", i, ds[i], ds[0].Gen)
		}
	}
	s.a.holders.mu.Lock()
	seq := s.a.holders.seq
	s.a.holders.mu.Unlock()
	for _, d := range ds {
		s.note(d, edge.ForwardResult{Outcome: edge.ForwardUnreachable})
	}
	s.a.holders.mu.Lock()
	landed := s.a.holders.seq - seq
	s.a.holders.mu.Unlock()
	if landed != 1 || reads.Load() != 1 {
		t.Fatalf("20 failures under one gen changed the entry %d times with %d reads, want 1 and 1", landed, reads.Load())
	}
	if d := s.decide(); !d.Refuse {
		t.Fatalf("after the failures: %+v, want a refusal", d)
	}
}

// A read that revalidates an expired suspect and fails proves nothing: the
// window is renewed for the same box and every caller on that read is
// refused, unless newer news arrived while it ran.
func TestSuspectRevalidationFailureRenewsTheWindow(t *testing.T) {
	t.Run("error", func(t *testing.T) {
		s, clk := suspectB(t)
		clk.advance(holderSuspectTTL + time.Millisecond)
		s.fx.FailNext("GET", http.StatusForbidden)
		forwards := 0
		if got := s.frontDoor(t, &forwards); got != "refused" {
			t.Fatalf("a failed revalidation: %s, want refused", got)
		}
		reads := lockGets(s.b, s.rt)
		for i := range 5 {
			clk.advance(time.Second)
			if got := s.frontDoor(t, &forwards); got != "refused" {
				t.Fatalf("request %d of the renewed window: %s, want refused", i, got)
			}
		}
		if n := lockGets(s.b, s.rt); n != reads || forwards != 0 || s.wokeHere() {
			t.Fatalf("the renewed window: %d more reads, %d forwards, woke here %v; want none", n-reads, forwards, s.wokeHere())
		}
		clk.advance(holderSuspectTTL)
		if got := s.frontDoor(t, &forwards); got != "unreachable" || lockGets(s.b, s.rt) != reads+1 {
			t.Fatalf("after the renewed window: %s with %d more reads, want unreachable and 1", got, lockGets(s.b, s.rt)-reads)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		s, clk := suspectB(t)
		clk.advance(holderSuspectTTL + time.Millisecond)
		var reads atomic.Int32
		old := readHolderLock
		readHolderLock = func(ctx context.Context, _, _, _ string) (hafresh.View, error) {
			reads.Add(1)
			<-ctx.Done()
			return hafresh.View{}, ctx.Err()
		}
		t.Cleanup(func() { readHolderLock = old })
		got := s.concurrently(5)
		for i := range 5 {
			if d := recv(t, got); !d.Refuse {
				t.Fatalf("caller %d on a timed-out revalidation: %+v, want a refusal", i, d)
			}
		}
		if d := s.decide(); !d.Refuse || reads.Load() != 1 {
			t.Fatalf("within the renewed window: %+v with %d reads, want a refusal and 1", d, reads.Load())
		}
	})
	t.Run("newer news", func(t *testing.T) {
		s, clk := suspectB(t)
		clk.advance(holderSuspectTTL + time.Millisecond)
		gate := make(chan struct{})
		var reads atomic.Int32
		old := readHolderLock
		readHolderLock = func(ctx context.Context, _, _, _ string) (hafresh.View, error) {
			reads.Add(1)
			<-gate
			return hafresh.View{}, context.DeadlineExceeded
		}
		t.Cleanup(func() { readHolderLock = old })
		got := s.concurrently(1)
		waitFor(t, "the read", func() bool { return reads.Load() == 1 })
		s.a.NoteForward(s.rt.Host, edge.ForwardResult{Outcome: edge.ForwardDone, Ref: "c", Status: 503, Holder: "c"})
		close(gate)
		if d := recv(t, got); d.Refuse || d.Ref != "c" {
			t.Fatalf("a failed read overtaken by X-Carlos-Holder: c: %+v, want a forward to c", d)
		}
	})
}

// A forward that answers while a suspect's revalidation read runs is
// newer news: the read's failure no longer renews the suspicion, and the
// box that answered is the holder. It never recreates an entry that this
// box taking the lease removed meanwhile.
func TestSuccessDuringRevalidationWins(t *testing.T) {
	holdRead := func(t *testing.T) (started func() bool, release func()) {
		t.Helper()
		gate := make(chan struct{})
		var reads atomic.Int32
		old := readHolderLock
		readHolderLock = func(ctx context.Context, _, _, _ string) (hafresh.View, error) {
			reads.Add(1)
			<-gate
			return hafresh.View{}, context.DeadlineExceeded
		}
		t.Cleanup(func() { readHolderLock = old })
		return func() bool { return reads.Load() == 1 }, func() { close(gate) }
	}
	t.Run("success", func(t *testing.T) {
		s := haHeldByB(t)
		clk := &fakeClock{t: time.Now()}
		s.a.holders.now = clk.now
		d := s.decide()
		if d.Gen == 0 {
			t.Fatal("production forward must have a generation")
		}
		s.note(d, edge.ForwardResult{Outcome: edge.ForwardUnreachable})
		clk.advance(holderSuspectTTL + time.Millisecond)
		started, release := holdRead(t)
		got := s.concurrently(1)
		waitFor(t, "the revalidation read", started)
		s.note(d, edge.ForwardResult{Outcome: edge.ForwardDone, Status: http.StatusOK})
		release()
		if d := recv(t, got); d.Refuse || d.Ref != "b" {
			t.Fatalf("the revalidating request after b answered and the read failed: %+v, want a forward to b", d)
		}
		if ref, positive, _ := s.a.holders.get(s.rt.Host); ref != "b" || !positive {
			t.Fatalf("the entry is %q (positive %v), want b", ref, positive)
		}
	})
	t.Run("lease acquisition first", func(t *testing.T) {
		s := haService(t, "shop.example.com")
		s.rt.HA = true
		clk := &fakeClock{t: time.Now()}
		s.a.holders.now = clk.now
		s.a.holders.set(s.rt.Host, "b")
		d := s.decide()
		s.note(d, edge.ForwardResult{Outcome: edge.ForwardUnreachable})
		clk.advance(holderSuspectTTL + time.Millisecond)
		started, release := holdRead(t)
		got := s.concurrently(1)
		waitFor(t, "the revalidation read", started)
		if _, err := s.wakeForTest(context.Background()); err != nil {
			t.Fatalf("wake: %v", err)
		}
		s.note(d, edge.ForwardResult{Outcome: edge.ForwardDone, Status: http.StatusOK})
		release()
		recv(t, got)
		if _, _, found := s.a.holders.get(s.rt.Host); found {
			t.Fatal("an entry came back after this box took the lease")
		}
	})
}

// An unreachable outcome older than the cache's news is ignored: it cannot
// make a holder suspect again after a success, a holder header, or this box
// taking the lease cleared it.
func TestStaleUnreachableIsIgnored(t *testing.T) {
	// three forwards to b outstanding under one generation.
	outstanding := func(t *testing.T, s *haSvc) (d1, d2, d3 edge.ForwardDecision) {
		t.Helper()
		d1, d2, d3 = s.decide(), s.decide(), s.decide()
		if d1.Ref != "b" || d2 != d1 || d3 != d1 {
			t.Fatalf("decisions %+v %+v %+v, want three to b on one gen", d1, d2, d3)
		}
		s.note(d2, edge.ForwardResult{Outcome: edge.ForwardUnreachable})
		if d := s.decide(); !d.Refuse {
			t.Fatalf("after d2 failed: %+v, want a refusal", d)
		}
		return d1, d2, d3
	}
	t.Run("same-ref success", func(t *testing.T) {
		s := haHeldByB(t)
		d1, _, d3 := outstanding(t, s)
		s.note(d1, edge.ForwardResult{Outcome: edge.ForwardDone, Status: http.StatusOK})
		s.note(d3, edge.ForwardResult{Outcome: edge.ForwardUnreachable})
		if d := s.decide(); d.Refuse || d.Ref != "b" {
			t.Fatalf("an older failure after b answered: %+v, want a forward to b", d)
		}
	})
	t.Run("holder header", func(t *testing.T) {
		s := haHeldByB(t)
		d1, _, d3 := outstanding(t, s)
		s.note(d1, edge.ForwardResult{Outcome: edge.ForwardDone, Status: 503, Holder: "b"})
		s.note(d3, edge.ForwardResult{Outcome: edge.ForwardUnreachable})
		if d := s.decide(); d.Refuse || d.Ref != "b" {
			t.Fatalf("an older failure after X-Carlos-Holder: b: %+v, want a forward to b", d)
		}
	})
	t.Run("lease acquisition", func(t *testing.T) {
		s := haService(t, "shop.example.com")
		s.rt.HA = true
		s.a.holders.set(s.rt.Host, "b")
		d := s.decide()
		if d.Ref != "b" {
			t.Fatalf("decision %+v, want b", d)
		}
		if _, err := s.wakeForTest(context.Background()); err != nil {
			t.Fatalf("wake: %v", err)
		}
		s.note(d, edge.ForwardResult{Outcome: edge.ForwardUnreachable})
		if _, _, found := s.a.holders.get(s.rt.Host); found {
			t.Fatal("an older failure made b suspect after this box took the lease")
		}
	})
}

func TestSuspectClearedByTakingTheLease(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	putLockFor(t, s.b, s.rt, leaseBody(t, heldByB, time.Now().Add(time.Minute)))
	s.a.holders.set(s.rt.Host, "b")
	s.note(s.decide(), edge.ForwardResult{Outcome: edge.ForwardUnreachable})
	if d := s.decide(); !d.Refuse {
		t.Fatalf("a suspect holder: %+v, want a refusal", d)
	}
	putLockFor(t, s.b, s.rt, markerBody(t, "b", "i-b", haFixOf(s.b).lifetime, 5, true))
	e, err := s.wakeForTest(context.Background())
	if err != nil || e == nil {
		t.Fatalf("wake: %v", err)
	}
	if _, _, found := s.a.holders.get(s.rt.Host); found {
		t.Fatal("the suspect entry survived this box taking the lease")
	}
	if d := s.a.ForwardTarget(context.Background(), s.rt, nil); d != (edge.ForwardDecision{}) {
		t.Fatalf("awake here: %+v, want served here", d)
	}
}

func TestSuspectClearedByAHolderHeader(t *testing.T) {
	s, _ := suspectB(t)
	host := s.rt.Host
	// Another box's answer names c: c is the holder, no read needed.
	s.a.NoteForward(host, edge.ForwardResult{Outcome: edge.ForwardDone, Ref: "c", Status: 503, Holder: "c"})
	if d := s.decide(); d.Ref != "c" || d.Refuse || lockGets(s.b, s.rt) != 2 {
		t.Fatalf("after X-Carlos-Holder: c: %+v with %d reads, want c and 2", d, lockGets(s.b, s.rt))
	}

	// Naming this box drops the entry: the next request reads the lock.
	s, _ = suspectB(t)
	s.a.NoteForward(s.rt.Host, edge.ForwardResult{Outcome: edge.ForwardDone, Ref: "c", Status: 503, Holder: "a"})
	if _, _, found := s.a.holders.get(s.rt.Host); found {
		t.Fatal("X-Carlos-Holder naming this box kept the suspect entry")
	}
}

func TestSuspectClearedByASuccessfulForward(t *testing.T) {
	for _, ref := range []string{"b", "c"} {
		s, _ := suspectB(t)
		// A forward begun before b went suspect comes back answered.
		s.a.NoteForward(s.rt.Host, edge.ForwardResult{Outcome: edge.ForwardDone, Ref: ref, Status: http.StatusOK})
		if d := s.decide(); d.Ref != ref || d.Refuse || lockGets(s.b, s.rt) != 2 {
			t.Fatalf("after %s answered: %+v with %d reads, want %s and 2", ref, d, lockGets(s.b, s.rt), ref)
		}
	}
	// A forward that came back with no answer (Status 0) proves nothing.
	s, _ := suspectB(t)
	s.a.NoteForward(s.rt.Host, edge.ForwardResult{Outcome: edge.ForwardDone, Ref: "b"})
	if d := s.a.ForwardTarget(context.Background(), s.rt, nil); !d.Refuse {
		t.Fatalf("after a forward with no answer: %+v, want still refused", d)
	}
}

// An unreachable forward that began before newer news does not undo it: a
// holder named since, or a lock read that found no holder, stands.
func TestUnreachableKeepsNewerNews(t *testing.T) {
	s := haHeldByB(t)
	s.a.holders.set(s.rt.Host, "c")
	s.a.NoteForward(s.rt.Host, edge.ForwardResult{Outcome: edge.ForwardUnreachable, Ref: "b"})
	if d := s.decide(); d.Ref != "c" || d.Refuse {
		t.Fatalf("an old forward to b failed after c was named: %+v, want c", d)
	}
	s.a.holders.setNegative(s.rt.Host)
	s.a.NoteForward(s.rt.Host, edge.ForwardResult{Outcome: edge.ForwardUnreachable, Ref: "b"})
	if d := s.a.ForwardTarget(context.Background(), s.rt, nil); d != (edge.ForwardDecision{}) {
		t.Fatalf("an old forward to b failed after a read found no holder: %+v, want served here", d)
	}
}

// P1b-1's takeover is still reached: once b's lease has expired and EC2
// says b is terminated, the first request after the suspect window reads
// the lock, finds no live holder, and is served here, taking the host over.
func TestSuspectThenExpiredLeaseTakesOver(t *testing.T) {
	s, clk := suspectB(t)
	oracle := &terminatedOracle{yes: map[string]bool{"i-b": true}}
	s.b.OwnerTerminated = oracle.terminated
	// b is gone and renews nothing: its lease runs out.
	putLockFor(t, s.b, s.rt, leaseBody(t, heldByB, time.Now().Add(-time.Minute)))
	forwards := 0
	if got := s.frontDoor(t, &forwards); got != "refused" {
		t.Fatalf("within the window: %s, want refused", got)
	}
	if len(oracle.calls()) != 0 || s.wokeHere() {
		t.Fatal("a refused request tried a wake here")
	}

	clk.advance(holderSuspectTTL + time.Millisecond)
	if got := s.frontDoor(t, &forwards); got != "here" || forwards != 0 {
		t.Fatalf("after the window: %s with %d forwards, want here and none", got, forwards)
	}
	served := false
	rec := httptest.NewRecorder()
	s.a.ServeHTTP(rec, httptest.NewRequest("GET", "http://shop.example.com/", nil), s.rt, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		served = true
		w.WriteHeader(http.StatusOK)
	}))
	if !served || rec.Code != http.StatusOK {
		t.Fatalf("the request after the window: %d, proxied %v; want served here", rec.Code, served)
	}
	if got := oracle.calls(); len(got) != 1 || got[0] != "i-b" {
		t.Fatalf("OwnerTerminated asked about %v, want [i-b]", got)
	}
	v, err := hafresh.DecodeLock(lockBodyOf(s.b, s.rt), "x")
	if err != nil {
		t.Fatal(err)
	}
	if o, ok := hafresh.ParseOwner(v.Lock.Owner); !ok || !o.HA || o.Ref != "a" {
		t.Fatalf("the lock is %+v, want this box's HA lease", v.Lock)
	}
	if d := s.a.ForwardTarget(context.Background(), s.rt, nil); d != (edge.ForwardDecision{}) {
		t.Fatalf("awake here after the takeover: %+v, want served here", d)
	}
}

func TestDepartureFailedHolderObservation(t *testing.T) {
	s := haHeldByB(t)
	calls := 0
	s.a.OnDepartureSuspect = func(ref string) {
		calls++
		s.a.mu.Lock()
		//lint:ignore SA2001 taking and releasing a.mu proves the callback runs off the lock
		s.a.mu.Unlock()
		if ref != "b" {
			t.Fatalf("suspect %q", ref)
		}
	}
	s.a.NoteForward(s.rt.Host, edge.ForwardResult{Outcome: edge.ForwardUnreachable, Ref: "b", Gen: 999})
	if calls != 0 {
		t.Fatal("stale forward accepted")
	}
	d := s.decide()
	s.note(d, edge.ForwardResult{Outcome: edge.ForwardUnreachable})
	if calls != 1 {
		t.Fatal("accepted failure not queued", calls)
	}
}

func TestSuspectWindowSharesRevalidation(t *testing.T) {
	body, err := hafresh.MarkerBody(145, hafresh.Marker{V: 1, Box: "b", IID: "i-b", Clean: true})
	if err != nil {
		t.Fatal(err)
	}
	released, err := hafresh.DecodeLock(body, "released")
	if err != nil {
		t.Fatal(err)
	}
	// Storage generations: the same release, and a held lock, in the
	// generations formats end the backoff exactly as the ordinary ones do.
	releasedGen := genView(t, formatMarker(t, true, hafresh.Marker{V: 1, Box: "b", IID: "i-b", Clean: true}))
	heldGen := genView(t, formatHeld(t, true, heldByB, time.Now().Add(time.Hour)))
	for _, tc := range []struct {
		name string
		read holderRead
		free bool
	}{
		{"released", holderRead{View: &released}, true},
		{"released, generations marker", holderRead{View: &releasedGen}, true},
		{"held, generations lock", holderRead{Ref: "b", View: &heldGen}, false},
		{"absent", holderRead{View: &hafresh.View{Absent: true}}, true},
		{"held", holderRead{Ref: "b", View: &hafresh.View{Lock: hafresh.Lock{ExpiresAt: time.Now().Add(time.Hour)}}}, false},
		{"different holder", holderRead{Ref: "c", View: &hafresh.View{Lock: hafresh.Lock{ExpiresAt: time.Now().Add(time.Hour)}}}, false},
		{"unclassified", holderRead{View: &hafresh.View{}}, false},
		{"error", holderRead{Err: context.DeadlineExceeded}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clk := &fakeClock{t: time.Now()}
			c := holderCache{now: clk.now}
			c.set("host", "b")
			d, _ := c.peek("host")
			c.unreachable("host", d.Gen)
			clk.advance(9 * time.Second)
			var reads atomic.Int32
			gate := make(chan struct{})
			read := func() holderRead {
				reads.Add(1)
				<-gate
				return tc.read
			}
			out := make(chan holderResolution, 20)
			for range cap(out) {
				go func() { out <- c.resolve(t.Context(), "host", read) }()
			}
			waitFor(t, "shared suspect read", func() bool { return reads.Load() == 1 })
			close(gate)
			for range cap(out) {
				select {
				case got := <-out:
					if got.Refuse == tc.free || got.Ref != "" {
						t.Fatalf("revalidation: %+v, free=%v", got, tc.free)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("revalidation waiter stuck")
				}
			}
			for range 20 {
				got := c.resolve(t.Context(), "host", read)
				if got.Refuse == tc.free || got.Ref != "" {
					t.Fatalf("cached revalidation: %+v, free=%v", got, tc.free)
				}
			}
			if n := reads.Load(); n != 1 {
				t.Fatalf("N-HA15 window read budget: %d, want 1", n)
			}
			if !tc.free {
				clk.advance(time.Second)
				if _, hit := c.peek("host"); hit {
					t.Fatal("revalidation extended the original suspect deadline")
				}
			}
		})
	}
}

func TestSuspectRevalidationAtFlightLimit(t *testing.T) {
	c := holderCache{}
	c.set("host", "b")
	d, _ := c.peek("host")
	c.unreachable("host", d.Gen)
	c.flights = make(map[string]*holderFlight, holderCacheMax)
	for i := range holderCacheMax {
		c.flights[string(rune(i))] = &holderFlight{}
	}
	for range 2 {
		d := c.resolve(t.Context(), "host", func() holderRead {
			t.Error("read admitted beyond the flight limit")
			return holderRead{}
		})
		if !d.Refuse {
			t.Fatalf("flight limit lost suspect refusal: %+v", d)
		}
	}
	if d, hit := c.peek("host"); !hit || !d.Refuse {
		t.Fatalf("flight limit lost suspect entry: %+v, hit=%v", d, hit)
	}
}

func TestSuspectWindowRevalidationTimeout(t *testing.T) {
	s := haHeldByB(t)
	s.note(s.decide(), edge.ForwardResult{Outcome: edge.ForwardUnreachable})
	var reads atomic.Int32
	old := readHolderLock
	readHolderLock = func(ctx context.Context, _, _, _ string) (hafresh.View, error) {
		reads.Add(1)
		<-ctx.Done()
		return hafresh.View{}, ctx.Err()
	}
	t.Cleanup(func() { readHolderLock = old })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first := make(chan edge.ForwardDecision, 1)
	start := time.Now()
	go func() { first <- s.a.ForwardTarget(ctx, s.rt, nil) }()
	waitFor(t, "suspect read", func() bool { return reads.Load() == 1 })
	cancel()
	recv(t, first)
	got := s.concurrently(20)
	for range 20 {
		if d := recv(t, got); !d.Refuse {
			t.Fatalf("timed-out suspect read: %+v, want refusal", d)
		}
	}
	if elapsed := time.Since(start); elapsed < 1900*time.Millisecond || elapsed > 4*time.Second {
		t.Fatalf("suspect read bound: %v", elapsed)
	}
	if d := s.decide(); !d.Refuse || reads.Load() != 1 || s.wokeHere() {
		t.Fatalf("after timeout: %+v, reads=%d, local wake=%v", d, reads.Load(), s.wokeHere())
	}
}

func TestCanceledHolderDoesNotConfirm(t *testing.T) {
	s := haHeldByB(t)
	d := s.decide()
	s.note(d, edge.ForwardResult{Outcome: edge.ForwardUnreachable})
	s.a.holders.mu.Lock()
	before := *s.a.holders.holders[s.rt.Host].Value.(*holderEntry)
	s.a.holders.mu.Unlock()
	var departures atomic.Int32
	s.a.OnDepartureSuspect = func(string) { departures.Add(1) }
	for _, gen := range []uint64{d.Gen, before.gen} {
		for _, result := range []edge.ForwardResult{
			{Outcome: edge.ForwardCanceled, Ref: d.Ref, Gen: gen},
			{Outcome: edge.ForwardCanceled, Ref: d.Ref, Gen: gen, Status: 200, Holder: d.Ref},
		} {
			s.a.NoteForward(s.rt.Host, result)
		}
	}
	s.a.holders.mu.Lock()
	after := *s.a.holders.holders[s.rt.Host].Value.(*holderEntry)
	s.a.holders.mu.Unlock()
	if before != after || departures.Load() != 0 || s.wokeHere() {
		t.Fatalf("cancellation changed suspect: before=%+v after=%+v departures=%d", before, after, departures.Load())
	}
	s.a.holders.set(s.rt.Host, "c")
	s.note(d, edge.ForwardResult{Outcome: edge.ForwardCanceled})
	if ref, positive, _ := s.a.holders.get(s.rt.Host); ref != "c" || !positive {
		t.Fatal("cancellation replaced newer holder")
	}
}

func TestSilentHolderRevalidatesOnce(t *testing.T) {
	for _, answer := range []string{"held", "absent", "released", "expired", "error", "new owner"} {
		t.Run(answer, func(t *testing.T) {
			s := haHeldByB(t)
			d := s.decide()
			var departures atomic.Int32
			s.a.OnDepartureSuspect = func(string) { departures.Add(1) }
			s.a.NoteForward(s.rt.Host, edge.ForwardResult{Outcome: edge.ForwardSilent, Ref: d.Ref, Gen: d.Gen, PeerGen: d.PeerGen})
			if got, hit := s.a.holders.peek(s.rt.Host); !hit || got.Refuse || got.Ref != d.Ref {
				t.Fatalf("silence alone changed routing: %+v", got)
			}
			if !s.a.peers.snapshot(time.Now()).Suspect[d.Ref] || departures.Load() != 0 {
				t.Fatal("silence must exclude placement without departure evidence")
			}
			old := readHolderLock
			var reads atomic.Int32
			readHolderLock = func(ctx context.Context, bucket, prefix, region string) (hafresh.View, error) {
				reads.Add(1)
				if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > holderReadTimeout {
					t.Error("unbounded suspect read")
				}
				switch answer {
				case "new owner":
					return hafresh.DecodeLock(leaseBody(t, hafresh.OwnerFor(hafresh.Self{Ref: "c", IID: "i-c"}, 2, true), time.Now().Add(time.Hour)), "new")
				case "absent":
					return hafresh.View{Absent: true}, nil
				case "released":
					return hafresh.DecodeLock(markerBody(t, "b", "i-b", haFixOf(s.b).lifetime, 5, true), "released")
				case "expired":
					return hafresh.DecodeLock(leaseBody(t, heldByB, time.Now().Add(-time.Minute)), "expired")
				case "error":
					<-ctx.Done()
					return hafresh.View{}, ctx.Err()
				default:
					return old(ctx, bucket, prefix, region)
				}
			}
			t.Cleanup(func() { readHolderLock = old })
			out := s.concurrently(50)
			free := answer == "absent" || answer == "released"
			for range 50 {
				got := recv(t, out)
				want := ""
				if answer == "held" || answer == "error" {
					want = d.Ref
				}
				if answer == "new owner" {
					want = "c"
				}
				if got.Refuse || got.Ref != want {
					t.Fatalf("after silence: %+v, want %s", got, want)
				}
			}
			if reads.Load() != 1 || s.wokeHere() {
				t.Fatalf("reads=%d local wake=%v", reads.Load(), s.wokeHere())
			}
			if free {
				got := s.a.ForwardTarget(t.Context(), s.rt, func() boxchoice.WakeSnapshot { return placementSnapshot(time.Now()) })
				if got.Ref != "" || got.Refuse || got.Unavailable {
					t.Fatalf("eligible local placement not available: %+v", got)
				}
			}
		})
	}
}

func TestSlowHolderResponseIsNotAbortedCacheGeneration(t *testing.T) {
	for _, change := range []string{"same holder", "new holder", "acquire", "revalidation"} {
		t.Run(change, func(t *testing.T) {
			s := haHeldByB(t)
			d := s.decide()
			s.note(d, edge.ForwardResult{Outcome: edge.ForwardSilent})
			if change == "new holder" {
				s.a.holders.set(s.rt.Host, "c")
			}
			if change == "acquire" {
				s.a.holders.drop(s.rt.Host)
			}
			if change == "revalidation" {
				s.a.holders.mu.Lock()
				s.a.holders.removeLocked(s.a.holders.holders[s.rt.Host])
				s.a.holders.flights[s.rt.Host] = &holderFlight{suspect: d.Ref}
				s.a.holders.mu.Unlock()
			}
			s.note(d, edge.ForwardResult{Outcome: edge.ForwardDone, Status: 201})
			ref, positive, found := s.a.holders.get(s.rt.Host)
			switch change {
			case "same holder", "revalidation":
				if !positive || ref != d.Ref {
					t.Fatalf("valid headers did not clear own suspicion: %q", ref)
				}
			case "new holder":
				if !positive || ref != "c" {
					t.Fatal("old response replaced new holder")
				}
			case "acquire":
				if found {
					t.Fatal("old response resurrected acquired host")
				}
			}
		})
	}
}

func TestSilentHolderExpiredLeaseStillRequiresProof(t *testing.T) {
	for _, terminated := range []bool{false, true} {
		t.Run(fmt.Sprint(terminated), func(t *testing.T) {
			s := haHeldByB(t)
			clk := &fakeClock{t: time.Now()}
			s.a.holders.now = clk.now
			d := s.decide()
			s.note(d, edge.ForwardResult{Outcome: edge.ForwardSilent})
			oracle := &terminatedOracle{yes: map[string]bool{"i-b": terminated}}
			s.b.OwnerTerminated = oracle.terminated
			putLockFor(t, s.b, s.rt, leaseBody(t, heldByB, time.Now().Add(-time.Minute)))
			if d := s.decide(); d.Refuse || d.Ref != "" || s.wokeHere() || len(oracle.calls()) != 0 {
				t.Fatal("silence granted takeover")
			}
			clk.advance(holderSuspectTTL + time.Millisecond)
			if d := s.decide(); d.Refuse || d.Ref != "" {
				t.Fatalf("expired window: %+v", d)
			}
			served := false
			rec := httptest.NewRecorder()
			s.a.ServeHTTP(rec, httptest.NewRequest("GET", "http://"+s.rt.Host+"/", nil), s.rt, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { served = true; w.WriteHeader(http.StatusOK) }))
			if served != terminated || (!terminated && rec.Code != http.StatusServiceUnavailable) {
				t.Fatalf("terminated=%v served=%v status=%d", terminated, served, rec.Code)
			}
			if got := oracle.calls(); len(got) != 1 || got[0] != "i-b" {
				t.Fatalf("termination proof calls: %v", got)
			}
			v, err := hafresh.DecodeLock(lockBodyOf(s.b, s.rt), "x")
			if err != nil {
				t.Fatal(err)
			}
			owner, ok := hafresh.ParseOwner(v.Lock.Owner)
			want := "b"
			if terminated {
				want = "a"
			}
			if !ok || owner.Ref != want {
				t.Fatalf("lock owner %q, want %s", owner.Ref, want)
			}
		})
	}
}

func TestSilentHolderOneReadPerWindowWhileForwarding(t *testing.T) {
	s := haHeldByB(t)
	clk := &fakeClock{t: time.Now()}
	s.a.holders.now = clk.now
	d := s.decide()
	before := lockGets(s.b, s.rt)
	for window := range 2 {
		for range 20 {
			s.note(d, edge.ForwardResult{Outcome: edge.ForwardSilent})
			d = s.decide()
			if d.Refuse || d.Ref != "b" {
				t.Fatalf("slow healthy holder refused: %+v", d)
			}
		}
		if got := lockGets(s.b, s.rt) - before; got != window+1 {
			t.Fatalf("window %d: reads=%d", window, got)
		}
		clk.advance(holderSuspectTTL + time.Millisecond)
	}
	s.note(d, edge.ForwardResult{Outcome: edge.ForwardUnreachable})
	if d := s.decide(); !d.Refuse {
		t.Fatalf("dial failure did not refuse: %+v", d)
	}
}

func TestSilentHolderReadErrorDoesNotConfirmHolder(t *testing.T) {
	s := haHeldByB(t)
	clk := &fakeClock{t: time.Now()}
	s.a.holders.now = clk.now
	d := s.decide()
	s.a.holders.mu.Lock()
	expires := s.a.holders.holders[s.rt.Host].Value.(*holderEntry).expires
	s.a.holders.mu.Unlock()
	clk.advance(time.Minute)
	s.note(d, edge.ForwardResult{Outcome: edge.ForwardSilent})
	got := s.a.holders.resolve(t.Context(), s.rt.Host, func() holderRead { return holderRead{Err: context.DeadlineExceeded} })
	if got.Refuse || got.Ref != "b" {
		t.Fatalf("read error changed routing: %+v", got)
	}
	s.a.holders.mu.Lock()
	after := s.a.holders.holders[s.rt.Host].Value.(*holderEntry).expires
	s.a.holders.mu.Unlock()
	if !after.Equal(expires) {
		t.Fatalf("failed read refreshed expiry by %s", after.Sub(expires))
	}
}
