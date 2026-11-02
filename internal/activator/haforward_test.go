package activator

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/registry"
)

// Region HA P1b-2: the activator names the box the edge forwards a born-HA
// host's request to, follows each forward's outcome, and answers a
// forwarded request it cannot serve with the holder's diagnostic.

// asForwarded makes every request in the test a verified hop.
func asForwarded(t *testing.T) {
	t.Helper()
	old := forwardedHop
	forwardedHop = func(*http.Request) bool { return true }
	t.Cleanup(func() { forwardedHop = old })
}

// lockGets counts the GETs of rt's lock.json.
func lockGets(b *ExecBackend, rt registry.Route) int {
	n := 0
	for _, r := range haFixOf(b).fx.Requests() {
		if r == "GET "+lockKeyOf(b, rt) {
			n++
		}
	}
	return n
}

// haHeldByB is an HA service whose host's lock is b's unexpired HA lease,
// with its route marked born HA.
func haHeldByB(t *testing.T) *haSvc {
	t.Helper()
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	putLockFor(t, s.b, s.rt, leaseBody(t, heldByB, time.Now().Add(10*time.Minute)))
	return s
}

func TestForwardTargetNamesTheHolder(t *testing.T) {
	s := haHeldByB(t)
	d := s.a.ForwardTarget(context.Background(), s.rt, nil)
	if d.Ref != "b" {
		t.Fatalf("ForwardTarget = %+v, want b", d)
	}
	if n := lockGets(s.b, s.rt); n != 1 {
		t.Fatalf("%d lock reads on a miss, want 1", n)
	}
	if got := s.a.ForwardTarget(context.Background(), s.rt, nil).Ref; got != "b" {
		t.Fatalf("ForwardTarget on a hit = %q, want b", got)
	}
	if n := lockGets(s.b, s.rt); n != 1 {
		t.Fatalf("a hit read the lock: %d reads", n)
	}
}

func TestForwardTargetServesHere(t *testing.T) {
	t.Run("awake here", func(t *testing.T) {
		s, _ := haServiceEntry(t, "shop.example.com")
		s.rt.HA = true
		before := lockGets(s.b, s.rt)
		if got := s.a.ForwardTarget(context.Background(), s.rt, nil).Ref; got != "" {
			t.Fatalf("ForwardTarget for a host awake here = %q", got)
		}
		if n := lockGets(s.b, s.rt) - before; n != 0 {
			t.Fatalf("a host awake here read the lock %d times", n)
		}
	})
	t.Run("release marker", func(t *testing.T) {
		s := haService(t, "shop.example.com")
		s.rt.HA = true
		clk := &fakeClock{t: time.Now()}
		s.a.holders.now = clk.now
		putLockFor(t, s.b, s.rt, markerBody(t, "b", "i-b", haFixOf(s.b).lifetime, 5, true))
		if got := s.a.ForwardTarget(context.Background(), s.rt, nil).Ref; got != "" {
			t.Fatalf("ForwardTarget over a release marker = %q", got)
		}
		if _, positive, found := s.a.holders.get(s.rt.Host); !found || positive {
			t.Fatalf("no negative entry: found %v, positive %v", found, positive)
		}
		clk.advance(9 * time.Second)
		if got := s.a.ForwardTarget(context.Background(), s.rt, nil).Ref; got != "" || lockGets(s.b, s.rt) != 1 {
			t.Fatalf("within 10 s: %q, %d reads, want \"\" and 1", got, lockGets(s.b, s.rt))
		}
		clk.advance(2 * time.Second)
		if got := s.a.ForwardTarget(context.Background(), s.rt, nil).Ref; got != "" || lockGets(s.b, s.rt) != 2 {
			t.Fatalf("at 11 s: %q, %d reads, want \"\" and 2", got, lockGets(s.b, s.rt))
		}
	})
	t.Run("own lease", func(t *testing.T) {
		s := haService(t, "shop.example.com")
		s.rt.HA = true
		putLockFor(t, s.b, s.rt, leaseBody(t, "box/v1;ref=a;iid=i-a;pid=99;ha=1", time.Now().Add(10*time.Minute)))
		if got := s.a.ForwardTarget(context.Background(), s.rt, nil).Ref; got != "" {
			t.Fatalf("ForwardTarget over this box's own lease = %q", got)
		}
	})
	t.Run("expired lease", func(t *testing.T) {
		s := haService(t, "shop.example.com")
		s.rt.HA = true
		putLockFor(t, s.b, s.rt, leaseBody(t, heldByB, time.Now().Add(-time.Minute)))
		if got := s.a.ForwardTarget(context.Background(), s.rt, nil).Ref; got != "" {
			t.Fatalf("ForwardTarget over an expired lease = %q", got)
		}
	})
	t.Run("legacy route", func(t *testing.T) {
		s := haHeldByB(t)
		s.rt.HA = false
		if got := s.a.ForwardTarget(context.Background(), s.rt, nil).Ref; got != "" || lockGets(s.b, s.rt) != 0 {
			t.Fatalf("legacy route: %q, %d reads", got, lockGets(s.b, s.rt))
		}
	})
	t.Run("read error", func(t *testing.T) {
		s := haHeldByB(t)
		s.fx.FailNext("GET", http.StatusForbidden)
		if got := s.a.ForwardTarget(context.Background(), s.rt, nil).Ref; got != "" {
			t.Fatalf("a failed read = %q", got)
		}
		if _, _, found := s.a.holders.get(s.rt.Host); found {
			t.Fatal("a failed read cached an entry")
		}
	})
}

func TestForwardTargetSingleFlight(t *testing.T) {
	s := haHeldByB(t)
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
	waitFor(t, "the first read", func() bool { return reads.Load() == 1 })
	time.Sleep(50 * time.Millisecond) // the other 19 queue on it
	close(gate)
	for i := range 20 {
		if d := recv(t, got); d.Ref != "b" || d.Refuse {
			t.Fatalf("caller %d got %+v, want b", i, d)
		}
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("%d lock reads for 20 concurrent misses, want 1", n)
	}
	if n := lockGets(s.b, s.rt); n != 1 {
		t.Fatalf("%d lock GETs, want 1", n)
	}
}

// A box out of view drops the entry. (An unreachable one is suspect:
// hasuspect_test.go.)
func TestHolderCacheDroppedOutOfView(t *testing.T) {
	s := haHeldByB(t)
	if got := s.a.ForwardTarget(context.Background(), s.rt, nil).Ref; got != "b" {
		t.Fatalf("ForwardTarget = %q, want b", got)
	}
	s.a.NoteForward(s.rt.Host, edge.ForwardResult{Outcome: edge.ForwardNotInView, Ref: "b"})
	if _, _, found := s.a.holders.get(s.rt.Host); found {
		t.Fatal("a box out of view kept the entry")
	}
}

func TestHolderCacheFollowsHolderHeader(t *testing.T) {
	s := haHeldByB(t)
	host := s.rt.Host
	s.a.holders.set(host, "b")
	s.a.NoteForward(host, edge.ForwardResult{Outcome: edge.ForwardDone, Status: 503, Holder: "c"})
	if ref, positive, _ := s.a.holders.get(host); ref != "c" || !positive {
		t.Fatalf("after X-Carlos-Holder: c the entry is %q", ref)
	}
	if got := s.a.ForwardTarget(context.Background(), s.rt, nil).Ref; got != "c" || lockGets(s.b, s.rt) != 0 {
		t.Fatalf("ForwardTarget = %q with %d reads, want c and none", got, lockGets(s.b, s.rt))
	}
	s.a.NoteForward(host, edge.ForwardResult{Outcome: edge.ForwardDone, Status: 503, Holder: "none"})
	if _, _, found := s.a.holders.get(host); found {
		t.Fatal("X-Carlos-Holder: none kept the entry")
	}
	// A holder naming this box itself is never forwarded to.
	s.a.holders.set(host, "b")
	s.a.NoteForward(host, edge.ForwardResult{Outcome: edge.ForwardDone, Status: 503, Holder: "a"})
	if _, _, found := s.a.holders.get(host); found {
		t.Fatal("X-Carlos-Holder naming this box set an entry")
	}
}

func TestHolderCacheBounds(t *testing.T) {
	clk := &fakeClock{t: time.Now()}
	c := &holderCache{now: clk.now}
	for i := range holderCacheMax + 1 {
		c.set(fmt.Sprintf("h%d.example.com", i), "b")
	}
	if n := len(c.holders); n != holderCacheMax {
		t.Fatalf("%d entries, want %d", n, holderCacheMax)
	}
	if _, _, found := c.get("h0.example.com"); found {
		t.Fatal("the oldest entry was not evicted")
	}
	if ref, _, found := c.get(fmt.Sprintf("h%d.example.com", holderCacheMax)); !found || ref != "b" {
		t.Fatal("the newest entry is missing")
	}
	clk.advance(59 * time.Minute)
	if _, _, found := c.get("h1.example.com"); !found {
		t.Fatal("an entry is gone before its hour")
	}
	clk.advance(2 * time.Minute)
	if _, _, found := c.get("h1.example.com"); found {
		t.Fatal("an entry outlived its hour")
	}
	c.setNegative("n.example.com")
	clk.advance(10 * time.Second)
	if _, _, found := c.get("n.example.com"); found {
		t.Fatal("a negative entry outlived 10 s")
	}
}

func TestTakingTheLeaseDropsTheEntry(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.a.holders.set(s.rt.Host, "b")
	if _, err := s.wakeForTest(context.Background()); err != nil {
		t.Fatalf("wake: %v", err)
	}
	if _, _, found := s.a.holders.get(s.rt.Host); found {
		t.Fatal("the entry survived this box taking the lease")
	}
}

// mustNotProxy is the proxy of a request that must be refused.
func mustNotProxy(t *testing.T) http.Handler {
	return http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the refused request was proxied")
	})
}

func TestHoppedHeldAnswersWithTheHolder(t *testing.T) {
	asForwarded(t)
	t.Run("another box", func(t *testing.T) {
		s := haHeldByB(t)
		rec := httptest.NewRecorder()
		s.a.ServeHTTP(rec, httptest.NewRequest("GET", "http://shop.example.com/", nil), s.rt, mustNotProxy(t))
		if rec.Code != 503 || rec.Header().Get("Retry-After") != "1" || rec.Header().Get(holderHeader) != "b" ||
			rec.Body.String() != "instance is waking elsewhere; retry shortly\n" {
			t.Fatalf("answer %d, Retry-After %q, holder %q, body %q", rec.Code, rec.Header().Get("Retry-After"), rec.Header().Get(holderHeader), rec.Body)
		}
	})
	t.Run("this box's previous process", func(t *testing.T) {
		a, b, _, _ := testActivator(t, time.Minute)
		b.acquireErr = &errLeaseHeld{holder: "box/v1;ref=a;iid=i-a;pid=99;ha=1", retryAfter: 7 * time.Minute}
		rt := testRoute("shop.example.com")
		rt.HA = true
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, httptest.NewRequest("GET", "http://shop.example.com/", nil), rt, mustNotProxy(t))
		if rec.Code != 503 || rec.Header().Get("Retry-After") != "1" || rec.Header().Get(holderHeader) != "a" {
			t.Fatalf("answer %d, Retry-After %q, holder %q", rec.Code, rec.Header().Get("Retry-After"), rec.Header().Get(holderHeader))
		}
	})
}

// refusal is the answer to one request for shop.example.com, born HA or
// not, on a fresh activator that setup arranges to refuse it.
func refusal(t *testing.T, ha bool, setup func(*Service, *fakeBackend)) *httptest.ResponseRecorder {
	t.Helper()
	a, b, _, _ := testActivator(t, time.Minute)
	setup(a, b)
	rt := testRoute("shop.example.com")
	rt.HA = ha
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, httptest.NewRequest("GET", "http://shop.example.com/", nil), rt, mustNotProxy(t))
	return rec
}

func TestHoppedOtherRefusalsSayNone(t *testing.T) {
	asForwarded(t)
	old := wakeWaitBound
	wakeWaitBound = 100 * time.Millisecond
	t.Cleanup(func() { wakeWaitBound = old })
	cases := []struct {
		name  string
		retry string
		setup func(*Service, *fakeBackend)
	}{
		{"config refusal", "30", func(_ *Service, b *fakeBackend) { b.acquireErr = &errConfigRefused{err: errors.New("no key")} }},
		{"lease refusal", "10", func(_ *Service, b *fakeBackend) { b.acquireErr = &errLeaseRefused{reason: "outside the nested layout"} }},
		{"wake timeout", "5", func(_ *Service, b *fakeBackend) {
			gate := make(chan struct{})
			b.startGate = gate
			t.Cleanup(func() { close(gate) })
		}},
		{"fence", "5", func(a *Service, _ *fakeBackend) {
			a.mu.Lock()
			a.fences = map[string]uint64{"shop.example.com": 1}
			a.mu.Unlock()
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			today := refusal(t, false, c.setup)
			got := refusal(t, true, c.setup)
			if got.Code != 503 || got.Code != today.Code || got.Header().Get("Retry-After") != c.retry ||
				today.Header().Get("Retry-After") != c.retry || got.Body.String() != today.Body.String() {
				t.Fatalf("HA %d %q %q, today %d %q %q", got.Code, got.Header().Get("Retry-After"), got.Body,
					today.Code, today.Header().Get("Retry-After"), today.Body)
			}
			if h := got.Header().Get(holderHeader); h != "none" {
				t.Fatalf("X-Carlos-Holder %q, want none", h)
			}
			if h := today.Header().Get(holderHeader); h != "" {
				t.Fatalf("a legacy route's refusal names a holder: %q", h)
			}
		})
	}
	t.Run("cancelled", func(t *testing.T) {
		a, b, _, _ := testActivator(t, time.Minute)
		b.acquireErr = context.Canceled
		rt := testRoute("shop.example.com")
		rt.HA = true
		rec := httptest.NewRecorder()
		a.serveWakeError(rec, httptest.NewRequest("GET", "http://shop.example.com/", nil), rt, context.Canceled)
		if len(rec.Header()) != 0 || rec.Body.Len() != 0 {
			t.Fatalf("a cancelled request was answered: %v %q", rec.Header(), rec.Body)
		}
	})
}

func TestLegacyHopUnchanged(t *testing.T) {
	asForwarded(t)
	rec := refusal(t, false, func(_ *Service, b *fakeBackend) {
		b.acquireErr = &errLeaseHeld{holder: heldByB, retryAfter: 7 * time.Second}
	})
	if rec.Code != 503 || rec.Header().Get("Retry-After") != "8" {
		t.Fatalf("answer %d, Retry-After %q, want 503 and 8", rec.Code, rec.Header().Get("Retry-After"))
	}
	if _, ok := rec.Header()[holderHeader]; ok {
		t.Fatalf("a legacy hop's answer names a holder: %q", rec.Header().Get(holderHeader))
	}
}

func TestHolderCacheDroppedOnHeaderless503(t *testing.T) {
	s := haHeldByB(t)
	host := s.rt.Host
	s.a.holders.set(host, "b")
	s.a.NoteForward(host, edge.ForwardResult{Outcome: edge.ForwardDone, Status: 200})
	if ref, _, _ := s.a.holders.get(host); ref != "b" {
		t.Fatalf("a 200 changed the entry to %q", ref)
	}
	s.a.NoteForward(host, edge.ForwardResult{Outcome: edge.ForwardDone, Status: 503})
	if _, _, found := s.a.holders.get(host); found {
		t.Fatal("a 503 naming nobody kept the entry")
	}
}

func TestScheduledTickNeverForwards(t *testing.T) {
	s := haHeldByB(t)
	var reads atomic.Int32
	old := readHolderLock
	readHolderLock = func(ctx context.Context, bucket, prefix, region string) (hafresh.View, error) {
		reads.Add(1)
		return old(ctx, bucket, prefix, region)
	}
	t.Cleanup(func() { readHolderLock = old })
	rec := httptest.NewRecorder()
	s.a.ServeScheduled(rec, httptest.NewRequest("POST", "http://shop.example.com/", nil), s.rt, mustNotProxy(t))
	if rec.Code != 503 || rec.Header().Get("Retry-After") == "" || rec.Header().Get("Retry-After") == "1" ||
		rec.Body.String() != "instance is waking elsewhere; retry shortly\n" {
		t.Fatalf("answer %d, Retry-After %q, body %q", rec.Code, rec.Header().Get("Retry-After"), rec.Body)
	}
	if _, ok := rec.Header()[holderHeader]; ok {
		t.Fatal("a scheduled tick's answer names a holder")
	}
	if reads.Load() != 0 {
		t.Fatal("the tick asked for a forward target")
	}
	if _, _, found := s.a.holders.get(s.rt.Host); found {
		t.Fatal("the tick set a holder entry")
	}
}

// The production backend is a SplitBackend over the exec backend
// (host/agent.go): holder discovery goes through it to the exec half, and a
// unit-backed row, which cannot be born HA here, reads nothing.
func TestForwardTargetThroughSplitBackend(t *testing.T) {
	s := haHeldByB(t)
	a := New(Config{Bucket: s.b.Cfg.Bucket, Idle: time.Hour}, &SplitBackend{Exec: s.b, Unit: &UnitBackend{}}, s.b.Registry)
	d := a.ForwardTarget(context.Background(), s.rt, nil)
	if d.Ref != "b" {
		t.Fatalf("ForwardTarget through the split backend = %+v, want b", d)
	}
	if n := lockGets(s.b, s.rt); n != 1 {
		t.Fatalf("%d lock reads on a miss, want 1", n)
	}
	if got := a.ForwardTarget(context.Background(), s.rt, nil).Ref; got != "b" || lockGets(s.b, s.rt) != 1 {
		t.Fatalf("a hit: %q with %d reads, want b and 1", got, lockGets(s.b, s.rt))
	}
	// This box's identity is the exec half's: an answer naming it drops.
	a.NoteForward(s.rt.Host, edge.ForwardResult{Outcome: edge.ForwardDone, Status: 503, Holder: "a"})
	if _, _, found := a.holders.get(s.rt.Host); found {
		t.Fatal("X-Carlos-Holder naming this box set an entry through the split backend")
	}
	unit := s.rt
	unit.Host, unit.Backing = "unit.example.com", registry.BackingUnit
	if got := a.ForwardTarget(context.Background(), unit, nil).Ref; got != "" {
		t.Fatalf("a unit-backed row = %q", got)
	}
}

// A forwarded sidecar request on an HA route is refused as today, asleep or
// fenced, and says none; a legacy route's says nothing.
func TestHoppedSidecarRefusalsSayNone(t *testing.T) {
	asForwarded(t)
	cases := []struct {
		name  string
		setup func(*Service, *fakeBackend)
	}{
		{"asleep", func(*Service, *fakeBackend) {}},
		// BeginSidecarRequest's own fence, past serve's: a held recovery
		// probe's entry.
		{"fenced", func(a *Service, _ *fakeBackend) {
			a.mu.Lock()
			a.entries["shop.example.com"] = &actEntry{host: "shop.example.com", state: actWaking, ready: make(chan struct{}), probeHeld: true}
			a.mu.Unlock()
		}},
	}
	sidecar := func(t *testing.T, ha bool, setup func(*Service, *fakeBackend)) *httptest.ResponseRecorder {
		a, b, _, _ := testActivator(t, time.Minute)
		setup(a, b)
		rt := testRoute("shop.example.com")
		rt.HA = ha
		req := httptest.NewRequest("GET", "http://shop.example.com/", nil)
		req.Header.Set(SidecarHeader, "1")
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, req, rt, mustNotProxy(t))
		return rec
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			today := sidecar(t, false, c.setup)
			got := sidecar(t, true, c.setup)
			if got.Code != 503 || got.Code != today.Code || got.Header().Get("Retry-After") != "5" ||
				today.Header().Get("Retry-After") != "5" || got.Body.String() != today.Body.String() {
				t.Fatalf("HA %d %q %q, today %d %q %q", got.Code, got.Header().Get("Retry-After"), got.Body,
					today.Code, today.Header().Get("Retry-After"), today.Body)
			}
			if h := got.Header().Get(holderHeader); h != "none" {
				t.Fatalf("X-Carlos-Holder %q, want none", h)
			}
			if _, ok := today.Header()[holderHeader]; ok {
				t.Fatal("a legacy route's sidecar refusal names a holder")
			}
		})
	}
}

// A store that takes the connection and never answers holds no request past
// holderReadTimeout: the read's initiator and every caller queued on it
// return "", nothing is cached, the flight is gone, and the next lookup
// reads afresh.
func TestForwardTargetStalledReadIsBounded(t *testing.T) {
	s := haHeldByB(t)
	release := make(chan struct{})
	stall := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(stall.Close)
	t.Cleanup(func() { close(release) }) // before stall.Close, which waits on the handlers
	t.Setenv("CARLOS_S3_ENDPOINT", stall.URL)
	start := time.Now()
	got := make(chan string, 10)
	for range cap(got) {
		go func() { got <- s.a.ForwardTarget(context.Background(), s.rt, nil).Ref }()
	}
	bound := time.After(holderReadTimeout + 2*time.Second)
	for range cap(got) {
		select {
		case ref := <-got:
			if ref != "" {
				t.Fatalf("a stalled read answered %q", ref)
			}
		case <-bound:
			t.Fatalf("lookups still waiting %s after a stalled read began", time.Since(start))
		}
	}
	if _, _, found := s.a.holders.get(s.rt.Host); found {
		t.Fatal("a stalled read cached an entry")
	}
	s.a.holders.mu.Lock()
	flights := len(s.a.holders.flights)
	s.a.holders.mu.Unlock()
	if flights != 0 {
		t.Fatalf("%d flights left after the stalled read", flights)
	}
	t.Setenv("CARLOS_S3_ENDPOINT", s.fx.URL)
	if ref := s.a.ForwardTarget(context.Background(), s.rt, nil).Ref; ref != "b" || lockGets(s.b, s.rt) != 1 {
		t.Fatalf("the lookup after the stall: %q with %d reads, want b and 1", ref, lockGets(s.b, s.rt))
	}
}

// ForwardTargetFromMemory (edge-held streams, T6 review finding 4) never
// reads the lock: a holder-cache miss answers ok false with no read, and
// once the cache knows the holder it answers as ForwardTarget does.
func TestForwardTargetFromMemoryNeverReadsTheLock(t *testing.T) {
	s := haHeldByB(t)
	if d, ok := s.a.ForwardTargetFromMemory(s.rt, nil); ok {
		t.Fatalf("ForwardTargetFromMemory on a miss = %+v, ok; want not ok", d)
	}
	if n := lockGets(s.b, s.rt); n != 0 {
		t.Fatalf("%d lock reads on a memory-only miss, want 0", n)
	}
	if got := s.a.ForwardTarget(context.Background(), s.rt, nil).Ref; got != "b" {
		t.Fatalf("ForwardTarget = %q, want b", got)
	}
	d, ok := s.a.ForwardTargetFromMemory(s.rt, nil)
	if !ok || d.Ref != "b" {
		t.Fatalf("ForwardTargetFromMemory on a hit = %+v, %v; want b", d, ok)
	}
	if n := lockGets(s.b, s.rt); n != 1 {
		t.Fatalf("%d lock reads, want only ForwardTarget's 1", n)
	}
}
