package activator

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// The take request's receiver (hatake.go; region HA §25.7). The scene is
// haService: a real Service over the production exec backend and the real
// HA lease against the lock fixture. This box is "a" (i-a); the draining
// box that released the host is "x".

// takeMarker is x's clean release marker at generation gen, for lifetime.
func takeMarker(t *testing.T, lifetime string, gen int64) []byte {
	t.Helper()
	body, err := hafresh.MarkerBody(gen, hafresh.Marker{V: 1, Box: "x", IID: "i-x", Lifetime: lifetime, TXID: 3, Clean: true})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// heldLock is owner's HA lease at gen, expiring at expires.
func heldLock(t *testing.T, owner string, gen int64, expires time.Time) []byte {
	t.Helper()
	body, err := json.Marshal(hafresh.Lock{Generation: gen, ExpiresAt: expires.UTC(), Owner: owner})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// lockReqs is every fixture request about s's host's lock, in order: its
// reads and writes and any listing of the host's prefix, but not the
// replica's level listings, which are replication's requests and land
// whenever the store's monitors are scheduled (wakePathRequests).
func (s *haSvc) lockReqs() []string {
	var out []string
	for _, r := range s.wakePathRequests(s.fx.Requests()) {
		if strings.HasSuffix(r, " "+lockKeyOf(s.b, s.rt)) || strings.HasPrefix(r, "LIST "+s.b.Cfg.hibernatePrefix(s.rt.Host)) {
			out = append(out, r)
		}
	}
	return out
}

func (s *haSvc) lockNow(t *testing.T) hafresh.Lock {
	t.Helper()
	v, err := hafresh.DecodeLock(lockBodyOf(s.b, s.rt), "x")
	if err != nil {
		t.Fatal(err)
	}
	return v.Lock
}

func (s *haSvc) awake() bool {
	s.a.mu.Lock()
	defer s.a.mu.Unlock()
	e := s.a.entries[s.rt.Host]
	return e != nil && e.state == actAwake
}

func (s *haSvc) lifetime() string { return haFixOf(s.b).lifetime }

// The marker the take names: this box acquires it through the HA acquire,
// wakes the host, and names itself at the generation it wrote. One take
// costs exactly one lock GET and one conditional PUT, and no record read
// (§25.10); the woken replica's own level listings are replication's.
func TestTakeTheNamedMarker(t *testing.T) {
	s := haService(t, "shop.example.com")
	putLockFor(t, s.b, s.rt, takeMarker(t, s.lifetime(), 6))
	recordsBefore := recordGets(s.b)
	logs := captureLog(t)
	ans := s.a.TakeHost(context.Background(), s.rt, s.lifetime(), 6)
	if ans != (edge.TakeAnswer{Holder: "a", Gen: 7}) {
		t.Fatalf("take: %+v, want a at generation 7", ans)
	}
	if !s.awake() {
		t.Fatal("the host is not awake after the take")
	}
	l := s.lockNow(t)
	if o, ok := hafresh.ParseOwner(l.Owner); !ok || o.Ref != "a" || !o.HA || l.Generation != 7 || l.Release != nil {
		t.Fatalf("the lock is %+v, want a's HA lease at generation 7", l)
	}
	if got := s.lockReqs(); len(got) != 2 || !strings.HasPrefix(got[0], "GET ") || !strings.HasPrefix(got[1], "PUT ") {
		t.Fatalf("lock requests %v, want exactly one GET and one PUT", got)
	}
	if n := recordGets(s.b) - recordsBefore; n != 0 {
		t.Fatalf("the take read the record %d times, want 0 (the lifetime index answers)", n)
	}
	if spawns(s.b) == 0 {
		t.Fatal("nothing was started")
	}
	if !strings.Contains(logs.String(), "(clean marker)") {
		t.Fatalf("the acquire did not take the marker:\n%s", logs)
	}
	// Activity: a take is no visitor's request.
	s.a.mu.Lock()
	e := s.a.entries[s.rt.Host]
	inflight := e.inflight
	s.a.mu.Unlock()
	if inflight != 0 {
		t.Fatalf("in flight after the take = %d, want 0", inflight)
	}
	// A second take of a host awake here answers at once, from memory, and
	// is not activity: the idle clock is not reset.
	s.a.mu.Lock()
	active := e.lastActive
	s.a.mu.Unlock()
	clk := &fakeClock{t: time.Now().Add(time.Hour)}
	s.a.now = clk.now
	// The replica's level listings may land in this window too: they are
	// replication's, not the take's (wakePathRequests).
	before := len(s.wakePathRequests(s.fx.Requests()))
	if again := s.a.TakeHost(context.Background(), s.rt, s.lifetime(), 6); again != ans {
		t.Fatalf("a second take: %+v, want %+v", again, ans)
	}
	if got := s.wakePathRequests(s.fx.Requests())[before:]; len(got) != 0 {
		t.Fatalf("a second take made store requests %v, want none", got)
	}
	s.a.mu.Lock()
	after := e.lastActive
	s.a.mu.Unlock()
	if !after.Equal(active) {
		t.Fatalf("a take reset the idle clock: %s, then %s", active, after)
	}
}

// Every lock state other than the named marker gets the normal acquire
// decision (hafresh.DecideAcquire): the take authorizes nothing more.
func TestTakeOtherLockStatesGetTheAcquireTable(t *testing.T) {
	future, past := time.Now().Add(time.Minute), time.Now().Add(-time.Minute)
	for name, tc := range map[string]struct {
		lock      func(s *haSvc) []byte // nil: absent
		markerGen int64
		want      edge.TakeAnswer
		wantWrite bool
		reason    string
	}{
		"another marker generation": {
			lock:      func(s *haSvc) []byte { return takeMarker(t, s.lifetime(), 11) },
			markerGen: 6, want: edge.TakeAnswer{Holder: "a", Gen: 12}, wantWrite: true,
		},
		"no marker, absent": {
			lock: nil, markerGen: 6, want: edge.TakeAnswer{Holder: "a", Gen: 1}, wantWrite: true,
		},
		"held by a third box": {
			lock:      func(*haSvc) []byte { return heldLock(t, "box/v1;ref=c;iid=i-c;pid=7;ha=1", 7, future) },
			markerGen: 6, want: edge.TakeAnswer{Holder: "c", Gen: 7},
		},
		"held by the draining box, unreleased": {
			lock:      func(*haSvc) []byte { return heldLock(t, "box/v1;ref=x;iid=i-x;pid=7;ha=1", 6, future) },
			markerGen: 6, want: edge.TakeAnswer{Holder: "x", Gen: 6},
		},
		// This box's earlier process: not a holder the take can confirm.
		"held by this box's earlier process": {
			lock:      func(*haSvc) []byte { return heldLock(t, "box/v1;ref=a;iid=i-a;pid=1;ha=1", 6, future) },
			markerGen: 6, reason: "lease held",
		},
		// The named generation, but not a marker: expiry alone never lets
		// another box acquire, whatever the take says.
		"another box's expired lease at the named generation": {
			lock:      func(*haSvc) []byte { return heldLock(t, "box/v1;ref=x;iid=i-x;pid=7;ha=1", 6, past) },
			markerGen: 6, reason: hafresh.ReasonOtherExpired,
		},
		"a leftover legacy lock": {
			lock:      func(*haSvc) []byte { return heldLock(t, "x/123", 6, past) },
			markerGen: 6, reason: hafresh.ReasonLeftoverLock,
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := haService(t, "shop.example.com")
			var before []byte
			if tc.lock != nil {
				before = tc.lock(s)
				putLockFor(t, s.b, s.rt, before)
			}
			ans := s.a.TakeHost(context.Background(), s.rt, s.lifetime(), tc.markerGen)
			if tc.reason != "" {
				if ans.Holder != "" || ans.Refused != "" || !strings.Contains(ans.Reason, tc.reason) {
					t.Fatalf("take: %+v, want no holder for %q", ans, tc.reason)
				}
			} else if ans != tc.want {
				t.Fatalf("take: %+v, want %+v", ans, tc.want)
			}
			wrote := false
			for _, r := range s.lockReqs() {
				if strings.HasPrefix(r, "PUT ") || strings.HasPrefix(r, "DELETE ") {
					wrote = true
				}
			}
			if wrote != tc.wantWrite {
				t.Fatalf("lock writes %v (%v), want writes %v", s.lockReqs(), wrote, tc.wantWrite)
			}
			if !tc.wantWrite && string(lockBodyOf(s.b, s.rt)) != string(before) {
				t.Fatalf("the lock changed: %s", lockBodyOf(s.b, s.rt))
			}
			if s.awake() != tc.wantWrite {
				t.Fatalf("awake %v, want %v", s.awake(), tc.wantWrite)
			}
		})
	}
}

// A third box wins the marker between this box's read and its write: the
// conditional PUT fails, the re-read finds the winner's lease, and the
// answer names the winner at its generation.
func TestTakeThirdBoxWinsTheRace(t *testing.T) {
	s := haService(t, "shop.example.com")
	putLockFor(t, s.b, s.rt, takeMarker(t, s.lifetime(), 6))
	winner := heldLock(t, "box/v1;ref=c;iid=i-c;pid=9;ha=1", 7, time.Now().Add(time.Minute))
	var once sync.Once
	key := lockKeyOf(s.b, s.rt)
	s.fx.BeforeWrite(func(_, k string) {
		if k == key {
			once.Do(func() { putLockFor(t, s.b, s.rt, winner) })
		}
	})
	ans := s.a.TakeHost(context.Background(), s.rt, s.lifetime(), 6)
	if ans != (edge.TakeAnswer{Holder: "c", Gen: 7}) {
		t.Fatalf("take: %+v, want c at generation 7", ans)
	}
	if string(lockBodyOf(s.b, s.rt)) != string(winner) {
		t.Fatalf("the winner's lease was overwritten: %s", lockBodyOf(s.b, s.rt))
	}
	if s.awake() {
		t.Fatal("the losing box woke the host")
	}
	// GET, the PUT that lost, the re-read: no second write.
	if got := s.lockReqs(); len(got) != 3 {
		t.Fatalf("lock requests %v, want GET, PUT, GET", got)
	}
}

// Each refusal is made before any lock request, and nothing wakes.
func TestTakeRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		set      func(s *haSvc)
		lifetime func(s *haSvc) string
		want     string
	}{
		"not in the host's pool": {
			set: func(s *haSvc) {
				s.b.ServedPools = func() edgesfile.PoolEvidence { return edgesfile.PoolEvidence(`[]`) }
			},
			want: edge.TakeRefusedPool,
		},
		"not admitted": {
			set:  func(s *haSvc) { s.a.TenantAdmittedFunc = func() bool { return false } },
			want: edge.TakeRefusedAdmission,
		},
		"admission exempt is still not admitted": {
			set: func(s *haSvc) {
				s.a.TenantAdmittedFunc = func() bool { return false }
				s.a.TenantExempt = func(registry.Route) bool { return true }
			},
			want: edge.TakeRefusedAdmission,
		},
		"draining": {
			set:  func(s *haSvc) { s.a.SetDrainingSource(func() bool { return true }) },
			want: edge.TakeRefusedDraining,
		},
		"another lifetime": {
			lifetime: func(*haSvc) string { return "L-other" },
			want:     edge.TakeRefusedRecord,
		},
		"no record": {
			set: func(s *haSvc) {
				s.b.Lifetimes = &provision.LifetimeIndex{}
				h := haFixOf(s.b)
				h.mu.Lock()
				delete(h.records, s.rt.Host)
				h.mu.Unlock()
			},
			want: edge.TakeRefusedRecord,
		},
		"the record cannot be read": {
			set: func(s *haSvc) {
				s.b.Lifetimes = &provision.LifetimeIndex{}
				failRecordReads(s.b)
			},
			want: edge.TakeRefusedRecord,
		},
		"a legacy route": {
			set:  func(s *haSvc) { s.rt.Provisioned = false },
			want: edge.TakeRefusedRecord,
		},
		"a record that is not HA": {
			set: func(s *haSvc) {
				s.b.Lifetimes = &provision.LifetimeIndex{}
				h := haFixOf(s.b)
				h.mu.Lock()
				h.records[s.rt.Host] = haRecord(s.rt.Host, false)
				h.mu.Unlock()
			},
			want: edge.TakeRefusedRecord,
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := haService(t, "shop.example.com")
			putLockFor(t, s.b, s.rt, takeMarker(t, s.lifetime(), 6))
			lifetime := s.lifetime()
			if tc.set != nil {
				tc.set(s)
			}
			if tc.lifetime != nil {
				lifetime = tc.lifetime(s)
			}
			ans := s.a.TakeHost(context.Background(), s.rt, lifetime, 6)
			if ans.Refused != tc.want || ans.Holder != "" {
				t.Fatalf("take: %+v, want refused %q", ans, tc.want)
			}
			if got := s.lockReqs(); len(got) != 0 {
				t.Fatalf("a refused take made lock requests %v", got)
			}
			if s.awake() || spawns(s.b) != 0 {
				t.Fatal("a refused take woke the host")
			}
		})
	}
}

// A wake that fails names no holder, and the answer comes within the wake
// wait bound.
func TestTakeWithinTheWakeBound(t *testing.T) {
	s := haService(t, "shop.example.com")
	putLockFor(t, s.b, s.rt, takeMarker(t, s.lifetime(), 6))
	old := wakeWaitBound
	wakeWaitBound = 200 * time.Millisecond
	t.Cleanup(func() { wakeWaitBound = old })
	// The take's wake runs on, detached, after the take answers, holding
	// the lease it acquired; ended, it gives the lease back (a release
	// marker). It must end inside this test. Left running, it wrote that
	// marker through whichever fixture CARLOS_S3_ENDPOINT named by then: a
	// later test's (TestTakeoverLiveOwnerDiagnostic/proof_cache, 22 of 90
	// under load). Cleanups run last registered first: the start is
	// released, then Shutdown cancels the wake and joins it, then haService
	// abandons and the fixture closes.
	ended := make(chan struct{})
	var endOnce sync.Once
	s.a.wakeEnded = func(string) { endOnce.Do(func() { close(ended) }) }
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		s.a.Shutdown(ctx)
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
			t.Error("the take's detached wake outlived the service's shutdown")
		}
		// The wake's end is not its release: the marker PUT that gives the
		// lease back can land after it. Wait for it here, while this test's
		// fixture still serves, so it is never owed into a later test's
		// (CI 82997fbf: TestTakeoverLiveOwnerDiagnostic and five more).
		prefix := s.b.Cfg.hibernatePrefix(s.rt.Host)
		deadline := time.Now().Add(10 * time.Second)
		for !strings.HasPrefix(haFixOf(s.b).fx.LockOwner(prefix), "released/") {
			if time.Now().After(deadline) {
				t.Errorf("the take's wake never gave its lease back: owner %q", haFixOf(s.b).fx.LockOwner(prefix))
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	s.ctl.onStart = func() { <-release }
	began := time.Now()
	ans := s.a.TakeHost(context.Background(), s.rt, s.lifetime(), 6)
	if took := time.Since(began); took > 2*time.Second {
		t.Fatalf("the take answered after %s", took)
	}
	if ans.Holder != "" || ans.Refused != "" || !strings.Contains(ans.Reason, errWakeTimeout.Error()) || !ans.WakeTimeout {
		t.Fatalf("take: %+v, want no holder: the wake timed out", ans)
	}
}

// An always-on worker (a sidecar row) is taken through the worker wake,
// on the real HA lease, and so under the duty rule (§7.1) as well as the
// HA acquire. A marker this box released: the worker wake acquires it,
// the worker runs, and the answer names this box at the generation it
// wrote, for one lock GET and one conditional PUT. A marker another box
// released: the duty rule drops the duty, so the take names no holder and
// writes nothing (see the fix report: a planned handover of a worker
// needs a ruling on §7.1).
func TestTakeAlwaysOnWorker(t *testing.T) {
	for name, tc := range map[string]struct {
		box, iid string
		want     edge.TakeAnswer
		reason   string
	}{
		"a marker this box released":    {"a", "i-a", edge.TakeAnswer{Holder: "a", Gen: 7}, ""},
		"a marker another box released": {"x", "i-x", edge.TakeAnswer{}, "ha_duty"},
	} {
		t.Run(name, func(t *testing.T) {
			s := haSidecarService(t)
			if !s.rt.IsSidecar() || !s.rt.HA {
				t.Fatalf("not a born HA worker: %+v", s.rt)
			}
			e, ok := s.b.Lifetimes.Lookup(s.rt.Host)
			if !ok || e.ID == "" {
				t.Fatalf("no lifetime for the worker: %+v", e)
			}
			body, err := hafresh.MarkerBody(6, hafresh.Marker{V: 1, Box: tc.box, IID: tc.iid, Lifetime: e.ID, TXID: 3, Clean: true})
			if err != nil {
				t.Fatal(err)
			}
			putLockFor(t, s.b, s.rt, body)
			before := len(s.lockReqs())
			ans := s.a.TakeHost(context.Background(), s.rt, e.ID, 6)
			if tc.reason != "" {
				if ans.Holder != "" || ans.Refused != "" || !strings.Contains(ans.Reason, tc.reason) {
					t.Fatalf("worker take: %+v, want no holder for %q", ans, tc.reason)
				}
				if string(lockBodyOf(s.b, s.rt)) != string(body) || s.a.HoldsAwake(s.rt.Host) {
					t.Fatal("a deferred worker take wrote the lock or started the worker")
				}
				for _, r := range s.lockReqs()[before:] {
					if !strings.HasPrefix(r, "GET ") {
						t.Fatalf("a deferred worker take wrote: %v", s.lockReqs()[before:])
					}
				}
				return
			}
			if ans != tc.want {
				t.Fatalf("worker take: %+v, want %+v", ans, tc.want)
			}
			if !s.a.HoldsAwake(s.rt.Host) {
				t.Fatal("the worker is not running after the take")
			}
			s.a.mu.Lock()
			worker := s.a.entries[s.rt.Host].worker
			s.a.mu.Unlock()
			if !worker {
				t.Fatal("the worker was woken through the instance path")
			}
			l := s.lockNow(t)
			if o, ok := hafresh.ParseOwner(l.Owner); !ok || o.Ref != "a" || !o.HA || l.Generation != 7 || l.Release != nil {
				t.Fatalf("the lock is %+v, want a's HA lease at generation 7", l)
			}
			if got := s.lockReqs()[before:]; len(got) != 2 || !strings.HasPrefix(got[0], "GET ") || !strings.HasPrefix(got[1], "PUT ") {
				t.Fatalf("lock requests %v, want exactly one GET and one PUT", got)
			}
			n := len(s.lockReqs())
			if got := s.a.TakeHost(context.Background(), s.rt, "L-other", 6); got.Refused != edge.TakeRefusedRecord {
				t.Fatalf("another lifetime: %+v", got)
			}
			if len(s.lockReqs()) != n {
				t.Fatal("a refused worker take made lock requests")
			}
		})
	}
}

// A take's wait is held to wakeWaitBound even on a first wake, whose
// waiters awaitWake gives an extended budget; ordinary waiters on the same
// wake still get the extension, and the wake itself is not cancelled.
func TestTakeBoundOnAFirstWake(t *testing.T) {
	for name, worker := range map[string]bool{"an instance": false, "a worker": true} {
		t.Run(name, func(t *testing.T) {
			var s *haSvc
			if worker {
				s = haSidecarService(t)
			} else {
				s = haService(t, "shop.example.com")
			}
			lifetime := haFixOf(s.b).lifetime
			if worker {
				e, _ := s.b.Lifetimes.Lookup(s.rt.Host)
				lifetime = e.ID
			}
			old := wakeWaitBound
			wakeWaitBound = 200 * time.Millisecond
			t.Cleanup(func() { wakeWaitBound = old })
			extendedCh := make(chan struct{}, 4)
			oldHook := wakeBoundExtended
			wakeBoundExtended = func() { extendedCh <- struct{}{} }
			t.Cleanup(func() { wakeBoundExtended = oldHook })
			// A first wake under way: never ready until the test ends it.
			var e *actEntry
			s.a.mu.Lock()
			if worker {
				e = s.a.newWorkerEntry(s.rt)
			} else {
				e = &actEntry{host: s.rt.Host, route: s.rt, state: actWaking, ready: make(chan struct{})}
			}
			e.firstWake = true
			s.a.putEntryLocked(s.rt.Host, e)
			s.a.mu.Unlock()
			t.Cleanup(func() {
				s.a.mu.Lock()
				e.err = errors.New("test over")
				close(e.ready)
				delete(s.a.entries, s.rt.Host)
				s.a.mu.Unlock()
			})
			// An ordinary waiter: extended past the bound.
			ordinary := make(chan error, 1)
			go func() {
				if worker {
					ordinary <- s.a.WakeWorker(s.rt)
				} else {
					_, err := s.a.beginRequest(context.Background(), s.rt)
					ordinary <- err
				}
			}()
			took := make(chan edge.TakeAnswer, 1)
			began := time.Now()
			go func() { took <- s.a.TakeHost(context.Background(), s.rt, lifetime, 6) }()
			select {
			case ans := <-took:
				if d := time.Since(began); d > 2*time.Second {
					t.Fatalf("the take answered after %s", d)
				}
				if ans.Holder != "" || !strings.Contains(ans.Reason, errWakeTimeout.Error()) {
					t.Fatalf("take: %+v, want the wake timeout", ans)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the take's wait was extended past the wake wait bound")
			}
			select {
			case <-extendedCh:
			case <-time.After(2 * time.Second):
				t.Fatal("no waiter's bound was extended: not a first wake")
			}
			select {
			case err := <-ordinary:
				t.Fatalf("the ordinary waiter lost its first-wake extension: %v", err)
			case <-time.After(300 * time.Millisecond):
			}
			s.a.mu.Lock()
			still := s.a.entries[s.rt.Host] == e && e.state == actWaking
			s.a.mu.Unlock()
			if !still {
				t.Fatal("the take ended the wake it waited on")
			}
		})
	}
}
